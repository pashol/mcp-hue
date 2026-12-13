// SPDX-License-Identifier: AGPL-3.0-only
package service

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const hueRoot = "/clip/v2/resource/"

type xyPoint struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}
type frame struct {
	Brightness *float64 `json:"brightness"`
	XY         *xyPoint `json:"xy"`
}
type animationArgs struct {
	IDs      []string `json:"light_ids"`
	Duration int      `json:"duration"`
	Interval int      `json:"interval_ms"`
	Effect   string   `json:"effect"`
	Steps    []frame  `json:"steps"`
	JobID    string   `json:"job_id"`
	frame
}
type hueLight struct {
	ID          string
	On          struct{ On bool }
	Dimming     *struct{ Brightness float64 }
	Color       *struct{ XY xyPoint }
	Temperature *struct {
		Mirek int
		Valid bool `json:"mirek_valid"`
	} `json:"color_temperature"`
	Effects *struct {
		Status string
		Values []string `json:"effect_values"`
	}
}
type animation struct {
	id, kind, status, message string
	args                      animationArgs
	original                  []hueLight
	stop                      chan struct{}
	dispatch                  chan struct{}
}
type animationTransport struct {
	base   http.RoundTripper
	mu     sync.Mutex // protects jobs and lifecycle
	jobs   map[string]*animation
	writes sync.Mutex // serializes manual writes and read/compare/write
	next   time.Time
}

func newAnimationTransport(base http.RoundTripper) http.RoundTripper {
	return &animationTransport{base: base, jobs: make(map[string]*animation)}
}

func (t *animationTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == hueRoot+"_events" || r.URL.Path == hueRoot+"_events/wait" {
		return t.readEvents(r)
	}
	// OpenAPI allows only one PUT per path. Map alternate tool schemas
	// onto the same bridge endpoint without changing the caller's request.
	if r.Method == "PUT" {
		t.writes.Lock()
		defer t.writes.Unlock()
		resource, id, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, hueRoot), "/")
		if target := hueAliases[resource]; target != "" && ok {
			if id == "" || id == "." || id == ".." || strings.Contains(id, "/") {
				if r.Body != nil {
					r.Body.Close()
				}
				return nil, errors.New("invalid Hue ID")
			}
			if err := t.verifyTarget(r, resource, id); err != nil {
				if r.Body != nil {
					r.Body.Close()
				}
				return hueLocalResult(r, nil, err)
			}
			r = r.Clone(r.Context())
			r.URL.Path, r.URL.RawPath = hueRoot+target+"/"+id, ""
			if resource == "_kelvin" {
				var input struct{ Kelvin int }
				if r.Body == nil {
					return nil, errors.New("missing kelvin")
				}
				defer r.Body.Close()
				if json.NewDecoder(r.Body).Decode(&input) != nil || input.Kelvin < 2000 || input.Kelvin > 6535 {
					return nil, errors.New("invalid kelvin")
				}
				mirek := math.Round(1e6 / float64(input.Kelvin))
				body := fmt.Sprintf(`{"color_temperature":{"mirek":%.0f}}`, mirek)
				r.Body = io.NopCloser(strings.NewReader(body))
				r.ContentLength, r.GetBody = int64(len(body)), nil
			}
		}
	}
	const prefix = hueRoot + "_effects/"
	if !strings.HasPrefix(r.URL.Path, prefix) {
		return t.base.RoundTrip(r)
	}
	if r.Body != nil {
		defer r.Body.Close()
	}
	var args animationArgs
	var result any
	err := errors.New("invalid animation request")
	if r.Method == "POST" && r.Body != nil && json.NewDecoder(io.LimitReader(r.Body, 65536)).Decode(&args) == nil {
		result, err = t.command(strings.TrimPrefix(r.URL.Path, prefix), args)
	}
	return hueLocalResult(r, result, err)
}

func hueLocalResult(r *http.Request, result any, err error) (*http.Response, error) {
	data, failures := []any{}, []any{}
	if err != nil {
		failures = append(failures, map[string]string{"description": err.Error()})
	} else {
		data = append(data, result)
	}
	b, _ := json.Marshal(map[string]any{"data": data, "errors": failures})
	return &http.Response{StatusCode: 200, Status: "200 OK", Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(bytes.NewReader(b)), ContentLength: int64(len(b)), Request: r}, nil
}

var hueAliases = map[string]string{
	"_edit_scene":  "scene",
	"_kelvin":      "light",
	"_powerup":     "light",
	"_bridge_name": "device",
	"_switch":      "behavior_instance",
}

// Background calls use the same pinned transport, never a URL or token from tool arguments.
func (t *animationTransport) bridge(id string, state map[string]any) (hueLight, error) {
	var empty hueLight
	method := "GET"
	var payload []byte
	if state != nil {
		method = "PUT"
		payload, _ = json.Marshal(state)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "https://"+os.Getenv("HUE_HOST")+hueRoot+"light/"+url.PathEscape(id), bytes.NewReader(payload))
	if err != nil {
		return empty, errors.New("invalid Hue host")
	}
	req.Header.Set("hue-application-key", os.Getenv("HUE_KEY"))
	req.Header.Set("Content-Type", "application/json")
	res, err := t.base.RoundTrip(req)
	if err != nil {
		return empty, errors.New("Hue connection failed")
	}
	defer res.Body.Close()
	var reply struct {
		Data   []hueLight
		Errors []json.RawMessage
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&reply) != nil || reply.Errors == nil || len(reply.Errors) > 0 {
		return empty, fmt.Errorf("Hue rejected %s for %s (HTTP %d)", method, id, res.StatusCode)
	}
	if state != nil {
		return empty, nil
	}
	if len(reply.Data) != 1 || reply.Data[0].ID != id {
		return empty, errors.New("unknown light")
	}
	return reply.Data[0], nil
}

func (j *animation) summary() any {
	return map[string]any{"job_id": j.id, "status": j.status, "type": j.kind, "light_ids": j.args.IDs, "message": j.message}
}
func (t *animationTransport) command(kind string, a animationArgs) (any, error) {
	if kind == "stop_effect" || kind == "effect_status" {
		t.mu.Lock()
		defer t.mu.Unlock()
		j := t.jobs[a.JobID]
		if j == nil {
			return nil, errors.New("unknown job")
		}
		if kind == "stop_effect" && j.status == "running" {
			select {
			case <-j.stop:
			default:
				close(j.stop)
			}
			// Wait for an already dispatched frame. No later frame can pass
			// the cancellation check inside this same critical section.
			t.mu.Unlock()
			j.dispatch <- struct{}{}
			<-j.dispatch
			t.mu.Lock()
		}
		return j.summary(), nil
	}
	if a.Duration == 0 {
		a.Duration = 60
		if kind == "flash" {
			a.Duration = 2
		}
	}
	if a.Interval == 0 {
		a.Interval = 800
		if kind == "flash" {
			a.Interval = 400
		}
	}
	if len(a.IDs) < 1 || len(a.IDs) > 8 || a.Duration < 1 || a.Duration > 3600 || a.Interval < 200 || a.Interval > 10000 {
		return nil, errors.New("expected 1–8 lights, 1–3600 seconds, interval 200–10000 ms")
	}
	switch kind {
	case "color_loop":
		for _, xy := range []xyPoint{{.65, .31}, {.56, .4}, {.43, .49}, {.22, .6}, {.16, .32}, {.15, .12}, {.29, .16}, {.45, .23}} {
			a.Steps = append(a.Steps, frame{XY: &xy})
		}
	case "flash":
		hi, lo := 100.0, 10.0
		a.Steps = []frame{{Brightness: &hi}, {Brightness: &lo}}
	case "transition":
		a.Steps = []frame{a.frame}
	case "play_animation":
		if len(a.Steps) < 1 || len(a.Steps) > 32 {
			return nil, errors.New("provide 1–32 steps")
		}
	case "start_effect":
		if a.Effect != "candle" && a.Effect != "sparkle" && a.Effect != "glisten" {
			return nil, errors.New("unsupported effect")
		}
	default:
		return nil, errors.New("unknown action")
	}
	j := &animation{kind: kind, args: a, status: "running", stop: make(chan struct{}), dispatch: make(chan struct{}, 1)}
	seen := map[string]bool{}
	for _, id := range a.IDs {
		if id == "" || len(id) > 64 || strings.ContainsAny(id, "./\\?#%") || seen[id] {
			return nil, errors.New("invalid or duplicate light ID")
		}
		seen[id] = true
		l, err := t.bridge(id, nil)
		if err != nil {
			return nil, err
		}
		if !l.On.On {
			return nil, errors.New("turn on selected lights first")
		}
		if l.Effects != nil && l.Effects.Status != "" && l.Effects.Status != "no_effect" {
			return nil, errors.New("another native effect is active")
		}
		if kind == "start_effect" {
			ok := false
			if l.Effects != nil {
				for _, v := range l.Effects.Values {
					if v == a.Effect {
						ok = true
					}
				}
			}
			if !ok {
				return nil, errors.New("light does not support this effect")
			}
		}
		for _, s := range a.Steps {
			if s.Brightness == nil && s.XY == nil {
				return nil, errors.New("empty frame")
			}
			if b := s.Brightness; b != nil && (l.Dimming == nil || *b < 1 || *b > 100) {
				return nil, errors.New("requires dimming and brightness 1–100")
			}
			if p := s.XY; p != nil && (l.Color == nil || p.X < 0 || p.Y <= 0 || p.X+p.Y > 1) {
				return nil, errors.New("requires color and valid xy")
			}
		}
		j.original = append(j.original, l)
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for id, old := range t.jobs {
		if old.status != "running" {
			if len(t.jobs) >= 128 {
				delete(t.jobs, id)
			}
			continue
		}
		for _, target := range old.args.IDs {
			if seen[target] {
				return nil, errors.New("light busy: stop job " + old.id + " first")
			}
		}
	}
	if len(t.jobs) >= 128 {
		return nil, errors.New("too many jobs")
	}
	var token [12]byte
	if _, err := rand.Read(token[:]); err != nil {
		return nil, err
	}
	j.id = hex.EncodeToString(token[:])
	t.jobs[j.id] = j
	go t.run(j)
	return j.summary(), nil
}

type expectedState struct {
	frame
	effect string
}

func (s expectedState) matches(l hueLight) bool {
	if !l.On.On {
		return false
	}
	if s.effect != "" && (l.Effects == nil || l.Effects.Status != s.effect) {
		return false
	}
	if s.effect == "" && l.Effects != nil && l.Effects.Status != "" && l.Effects.Status != "no_effect" {
		return false
	}
	if s.Brightness != nil && (l.Dimming == nil || math.Abs(*s.Brightness-l.Dimming.Brightness) > .6) {
		return false
	}
	if s.XY != nil && (l.Color == nil || math.Hypot(s.XY.X-l.Color.XY.X, s.XY.Y-l.Color.XY.Y) > .005) {
		return false
	}
	return true
}
func (s expectedState) restore(l hueLight) map[string]any {
	m := map[string]any{}
	if s.effect != "" {
		m["effects"] = map[string]string{"effect": "no_effect"}
	}
	if s.Brightness != nil {
		m["dimming"] = map[string]float64{"brightness": l.Dimming.Brightness}
	}
	if s.XY != nil {
		if l.Temperature != nil && l.Temperature.Valid {
			m["color_temperature"] = map[string]int{"mirek": l.Temperature.Mirek}
		} else {
			m["color"] = map[string]any{"xy": l.Color.XY}
		}
	}
	return m
}
func (j *animation) render(index, step int, fraction float64, s *expectedState) map[string]any {
	if j.kind == "start_effect" {
		s.effect = j.args.Effect
		return map[string]any{"effects": map[string]string{"effect": s.effect}}
	}
	l := j.original[index]
	if j.kind == "play_animation" {
		step += index
	}
	f := j.args.Steps[step%len(j.args.Steps)]
	m := map[string]any{"dynamics": map[string]int{"duration": 0}}
	if f.Brightness != nil {
		v := l.Dimming.Brightness + (*f.Brightness-l.Dimming.Brightness)*fraction
		s.Brightness = &v
		m["dimming"] = map[string]float64{"brightness": v}
	}
	if f.XY != nil {
		p := l.Color.XY
		p.X += (f.XY.X - p.X) * fraction
		p.Y += (f.XY.Y - p.Y) * fraction
		s.XY = &p
		m["color"] = map[string]any{"xy": p}
	}
	return m
}

var manualChange = errors.New("manual change or stop")

func (t *animationTransport) update(j *animation, i, step int, frac float64, s *expectedState, restore bool) error {
	t.writes.Lock()
	defer t.writes.Unlock()
	l := j.original[i]
	if delay := time.Until(t.next); delay > 0 {
		time.Sleep(delay)
	}
	current, err := t.bridge(l.ID, nil)
	if err != nil {
		return err
	}
	if !s.matches(current) {
		return manualChange
	}
	next := *s
	var state map[string]any
	if restore {
		state = s.restore(l)
	} else {
		state = j.render(i, step, frac, &next)
		// Guard a property against manual changes before its first write,
		// including when a later step introduces it for the first time.
		expected := *s
		if next.Brightness != nil && expected.Brightness == nil {
			expected.Brightness = &l.Dimming.Brightness
		}
		if next.XY != nil && expected.XY == nil {
			expected.XY = &l.Color.XY
		}
		if !expected.matches(current) {
			return manualChange
		}
		j.dispatch <- struct{}{}
		defer func() { <-j.dispatch }()
		select {
		case <-j.stop:
			return manualChange
		default:
		}
	}
	t.next = time.Now().Add(200 * time.Millisecond)
	_, err = t.bridge(l.ID, state)
	if err == nil {
		*s = next
	}
	return err
}

func (t *animationTransport) run(j *animation) {
	start := time.Now()
	duration := time.Duration(j.args.Duration) * time.Second
	interval := time.Duration(j.args.Interval) * time.Millisecond
	if j.kind == "transition" {
		interval = max(200*time.Millisecond, duration/100)
	}
	states := make([]expectedState, len(j.original))
	status, message := "finished", ""
loop:
	for step := 0; ; step++ {
		frameStart := time.Now()
		fraction := 1.0
		if j.kind == "transition" {
			fraction = min(1, float64(frameStart.Sub(start))/float64(duration))
		}
		for i := range states {
			err := t.update(j, i, step, fraction, &states[i], false)
			if err != nil {
				status, message = "failed", err.Error()
				if err == manualChange {
					status = "stopped"
				}
				break loop
			}
		}
		remaining := time.Until(start.Add(duration))
		if j.kind == "transition" && fraction == 1 {
			break
		}
		wait := min(remaining, time.Until(frameStart.Add(interval)))
		if j.kind == "start_effect" {
			wait = remaining
		}
		select {
		case <-j.stop:
			status = "stopped"
			break loop
		case <-time.After(wait):
		}
		if j.kind != "transition" && time.Since(start) >= duration {
			break
		}
	}
	if j.kind != "transition" || status != "finished" {
		for i, s := range states {
			if s == (expectedState{}) {
				continue
			}
			err := t.update(j, i, 0, 0, &states[i], true)
			if err != nil && err != manualChange {
				status, message = "failed", err.Error()
			}
		}
	}
	t.mu.Lock()
	j.status, j.message = status, message
	t.mu.Unlock()
}
