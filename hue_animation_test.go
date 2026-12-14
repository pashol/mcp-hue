package service

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

type groupBridge struct {
	lights map[string]map[string]any
	mode   string
	writes []string
	times  []time.Time
}

func (b *groupBridge) RoundTrip(r *http.Request) (*http.Response, error) {
	path := strings.TrimPrefix(r.URL.Path, hueRoot)
	var item any
	if r.Method == "GET" {
		switch path {
		case "grouped_light/g":
			item = json.RawMessage(`{"id":"g","owner":{"rtype":"room","rid":"r"}}`)
		case "room/r":
			item = json.RawMessage(`{"id":"r","children":[{"rtype":"device","rid":"d"}]}`)
			if b.mode == "unknown" {
				item = json.RawMessage(`{"id":"r","children":[{"rtype":"unknown","rid":"d"}]}`)
			}
		case "device/d":
			refs := []map[string]string{}
			for _, id := range strings.Split("ab", "") {
				refs = append(refs, map[string]string{"rtype": "light", "rid": id})
			}
			if b.mode == "large" {
				for _, id := range strings.Split("cdefghi", "") {
					refs = append(refs, map[string]string{"rtype": "light", "rid": id})
				}
			}
			item = map[string]any{"id": "d", "services": refs}
		default:
			item = b.lights[path]
		}
	} else {
		defer r.Body.Close()
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		b.writes = append(b.writes, path)
		b.times = append(b.times, time.Now())
		if b.mode == "partial" && len(b.writes) == 1 {
			b.lights["light/a"]["on"] = body["on"]
			b.lights["light/a"]["dimming"] = body["dimming"]
			return hueLocalResult(r, nil, io.ErrUnexpectedEOF)
		}
		if b.mode == "failure" && len(b.writes) == 2 {
			return hueLocalResult(r, nil, io.ErrUnexpectedEOF)
		}
		for p, l := range b.lights {
			if p == path || path == "grouped_light/g" {
				for k, v := range body {
					if k != "dynamics" {
						l[k] = v
					}
				}
			}
		}
	}
	data, _ := json.Marshal(map[string]any{"errors": []any{}, "data": []any{item}})
	return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data))}, nil
}

func TestHueAnimationGroup(t *testing.T) {
	t.Setenv("HUE_HOST", "bridge")
	for _, mode := range []string{"normal", "stop", "manual", "failure", "partial", "keep", "unknown", "large", "short", "zero", "overflow"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a := map[string]any{"id": "a", "on": map[string]any{"on": false}, "dimming": map[string]any{"brightness": 30.0}}
				b := map[string]any{"id": "b", "on": map[string]any{"on": true}, "dimming": map[string]any{"brightness": 50.0}}
				f := &groupBridge{mode: mode, lights: map[string]map[string]any{"light/a": a, "light/b": b}}
				tr := newAnimationTransport(f).(*animationTransport)
				body := `{"grouped_light_id":"g","repeat":2,"steps":[{"on":true,"brightness":80,"duration_ms":300},{"on":false,"duration_ms":900}]}`
				switch mode {
				case "short":
					body = strings.Replace(body, "300", "199", 1)
				case "zero":
					body = strings.Replace(body, ":2", ":0", 1)
				case "overflow":
					body = strings.Replace(body, ":2", ":9223372036854775807", 1)
				case "keep":
					body = `{"restore":false,` + body[1:]
				case "stop":
					body = strings.Replace(body, "300", "30000", 1)
				}
				var args animationArgs
				if err := json.Unmarshal([]byte(body), &args); err != nil {
					t.Fatal(err)
				}
				job, err := tr.command("play_group_animation", args)
				switch mode {
				case "short", "zero", "overflow", "unknown", "large":
					if err == nil || len(f.writes) != 0 {
						t.Fatal("invalid job accepted")
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				ref := animationArgs{JobID: job.(map[string]any)["job_id"].(string)}
				synctest.Wait()
				if mode == "partial" {
					time.Sleep(time.Second)
					synctest.Wait()
					status, _ := tr.command("effect_status", ref)
					if status.(map[string]any)["status"] != "failed" || a["on"].(map[string]any)["on"] != false || a["dimming"].(map[string]any)["brightness"] != 30.0 || len(f.writes) != 2 {
						t.Fatal(status, a, f.writes)
					}
					return
				}
				tr.writes.Lock()
				firstOK := len(f.writes) == 1 && a["on"].(map[string]any)["on"] == true && a["dimming"].(map[string]any)["brightness"] == 80.0
				if mode == "manual" {
					a["dimming"] = map[string]any{"brightness": 44.0}
				}
				tr.writes.Unlock()
				if !firstOK {
					t.Fatal("first pulse")
				}
				want := "finished"
				switch mode {
				case "manual":
					want = "stopped"
				case "stop":
					if _, err := tr.command("flash", animationArgs{IDs: []string{"b"}}); err == nil {
						t.Fatal("overlap")
					}
					tr.command("stop_effect", ref)
					want = "stopped"
				case "failure":
					want = "failed"
				}
				time.Sleep(3 * time.Second)
				synctest.Wait()
				status, _ := tr.command("effect_status", ref)
				if status.(map[string]any)["status"] != want {
					t.Fatal(status)
				}
				if mode == "keep" {
					if len(f.writes) != 4 || b["on"].(map[string]any)["on"] != false {
						t.Fatal(f.writes, b)
					}
					return
				}
				if mode == "normal" {
					if len(f.times) != 6 {
						t.Fatal(f.writes)
					}
					for i, ms := range []int64{300, 900, 300, 900} {
						if f.writes[i] != "grouped_light/g" || f.times[i+1].Sub(f.times[i]).Milliseconds() != ms {
							t.Fatal(f.writes, f.times)
						}
					}
				}
				if b["on"].(map[string]any)["on"] != true || b["dimming"].(map[string]any)["brightness"] != 50.0 {
					t.Fatal(b)
				}
				if mode == "manual" {
					if a["dimming"].(map[string]any)["brightness"] != 44.0 {
						t.Fatal(a)
					}
				} else if a["on"].(map[string]any)["on"] != false || a["dimming"].(map[string]any)["brightness"] != 30.0 {
					t.Fatal(a)
				}
			})
		})
	}
}

type fakeHue struct {
	mu     sync.Mutex
	level  float64
	puts   int
	fail   bool
	reads  int
	change string
	block  chan struct{}
}

func (b *fakeHue) snapshot() (int, float64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.puts, b.level
}

func (b *fakeHue) RoundTrip(r *http.Request) (*http.Response, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	answer := `{"data":[],"errors":[]}`
	if r.Method == "GET" {
		b.reads++
		if b.reads == 2 && b.change == "BeforeFirst" {
			b.level = 33
		}
		body, _ := json.Marshal(b.level)
		extra := ""
		if b.change == "NativeOverride" && b.reads >= 3 {
			extra = `,"effects":{"status":"candle"}`
		}
		if b.change == "Mixed" {
			extra = `,"color":{"xy":{"x":0.2,"y":0.2}}`
		}
		answer = `{"data":[{"id":"a","on":{"on":true},"dimming":{"brightness":` + string(body) + `}` + extra + `}],"errors":[]}`
		if strings.HasSuffix(r.URL.Path, "/b") {
			answer = `{"data":[{"id":"b","on":{"on":true}}],"errors":[]}`
		}
	} else {
		if b.block != nil {
			<-b.block
		}
		b.puts++
		var v struct{ Dimming struct{ Brightness float64 } }
		json.NewDecoder(r.Body).Decode(&v)
		r.Body.Close()
		b.level = v.Dimming.Brightness
		if b.fail {
			answer = `{"errors":[{"description":"failed"}],"data":[]}`
		}
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(answer))}, nil
}

func TestHueAnimation(t *testing.T) {
	t.Setenv("HUE_HOST", "bridge")
	t.Setenv("HUE_KEY", "test")
	for _, name := range []string{"Capabilities", "Stop", "ManualOverride", "HueError", "Restart", "Restore", "Transition", "Rate", "Conflict", "BeforeFirst", "NativeOverride", "StopBarrier", "Mixed"} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				b := &fakeHue{level: 50, change: name}
				tr := newAnimationTransport(b)
				call := func(path, body string) map[string]any {
					r, _ := http.NewRequest("POST", "https://bridge/clip/v2/resource/_effects/"+path, strings.NewReader(body))
					res, err := tr.RoundTrip(r)
					if err != nil {
						t.Fatal(err)
					}
					defer res.Body.Close()
					var v struct {
						Data   []map[string]any
						Errors []any
					}
					if err := json.NewDecoder(res.Body).Decode(&v); err != nil {
						t.Fatal(err)
					}
					if len(v.Errors) > 0 {
						return nil
					}
					return v.Data[0]
				}
				const args = `{"light_ids":["a"],"duration":2,"steps":[{"brightness":20},{"brightness":80}],"interval_ms":200}`
				if name == "Capabilities" {
					if call("start_effect", `{"light_ids":["a"],"effect":"candle"}`) != nil {
						t.Fatal("unsupported native effect")
					}
					if call("color_loop", `{"light_ids":["a"]}`) != nil || b.puts != 0 {
						t.Fatal("unsupported color accepted")
					}
					return
				}
				if name == "Mixed" {
					if call("color_loop", `{"light_ids":["a","b"]}`) != nil || b.puts != 0 {
						t.Fatal("partial start")
					}
					return
				}
				if name == "StopBarrier" {
					b.block = make(chan struct{})
				}
				if name == "Transition" {
					call("transition", `{"light_ids":["a"],"duration":1,"brightness":80}`)
					time.Sleep(2 * time.Second)
					if _, level := b.snapshot(); level != 80 {
						t.Fatal(level)
					}
					return
				}
				b.fail = name == "HueError"
				job := call("play_animation", args)
				if job == nil {
					t.Fatal("start failed")
				}
				id := `{"job_id":"` + job["job_id"].(string) + `"}`
				synctest.Wait()
				if name == "StopBarrier" {
					done := make(chan struct{})
					go func() { call("stop_effect", id); close(done) }()
					time.Sleep(time.Millisecond)
					select {
					case <-done:
						t.Error("stop returned during frame dispatch")
					default:
					}
					close(b.block)
					<-done
					time.Sleep(time.Second)
					if n, level := b.snapshot(); n != 2 || level != 50 {
						t.Fatal("expected one frame and restore")
					}
					return
				}
				if name == "BeforeFirst" || name == "NativeOverride" {
					time.Sleep(3 * time.Second)
					n, _ := b.snapshot()
					if (name == "BeforeFirst" && n != 0) || (name == "NativeOverride" && n != 1) {
						t.Fatal("manual changes overwritten", n)
					}
					return
				}
				if n, _ := b.snapshot(); n == 0 {
					t.Fatal("no frames")
				}
				switch name {
				case "Stop":
					call("stop_effect", id)
					synctest.Wait()
					n, _ := b.snapshot()
					time.Sleep(3 * time.Second)
					puts, level := b.snapshot()
					if puts > n+1 || level != 50 || call("effect_status", id)["status"] != "stopped" {
						t.Fatal("late frames or missing restore")
					}
				case "ManualOverride":
					b.mu.Lock()
					b.level = 33
					b.mu.Unlock()
					time.Sleep(3 * time.Second)
					if _, level := b.snapshot(); level != 33 || call("effect_status", id)["status"] != "stopped" {
						t.Fatal("override lost")
					}
				case "HueError":
					if call("effect_status", id)["status"] != "failed" {
						t.Fatal("ignored Hue error")
					}
				case "Restart":
					old := tr
					fresh := &fakeHue{level: 50}
					tr = newAnimationTransport(fresh)
					if call("effect_status", id) != nil {
						t.Fatal("resumed")
					}
					time.Sleep(3 * time.Second)
					if n, _ := fresh.snapshot(); n != 0 {
						t.Fatal("restart emitted frames")
					}
					tr = old
				case "Restore":
					time.Sleep(3 * time.Second)
					if _, level := b.snapshot(); level != 50 || call("effect_status", id)["status"] != "finished" {
						t.Fatal("restore")
					}
				case "Conflict":
					if call("play_animation", args) != nil {
						t.Fatal("concurrent job")
					}
				case "Rate":
					time.Sleep(999 * time.Millisecond)
					if puts, _ := b.snapshot(); puts > 5 {
						t.Fatal("write rate")
					}
				}
				time.Sleep(4 * time.Second)
			})
		})
	}
}
