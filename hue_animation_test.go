package service

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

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
