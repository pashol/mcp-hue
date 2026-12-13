// SPDX-License-Identifier: AGPL-3.0-only
package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"
)

// Each call owns one bounded subscription; no shared history or background reader.
func (t *animationTransport) readEvents(r *http.Request) (*http.Response, error) {
	wait := r.URL.Path == hueRoot+"_events/wait"
	args := struct {
		Seconds int `json:"timeout_seconds"`
	}{10}
	if r.Body != nil {
		defer r.Body.Close()
		if wait {
			err := json.NewDecoder(r.Body).Decode(&args)
			if err != nil && err != io.EOF {
				return nil, errors.New("invalid event request")
			}
		}
	}
	if !wait {
		args.Seconds = 1
	}
	if args.Seconds < 1 || args.Seconds > 25 {
		return nil, errors.New("invalid event timeout")
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(args.Seconds)*time.Second)
	defer cancel()
	req := r.Clone(ctx)
	req.Method, req.Body, req.GetBody, req.ContentLength = "GET", nil, nil, 0
	req.URL.Path, req.URL.RawPath, req.URL.RawQuery = "/eventstream/clip/v2", "", ""
	req.Header.Del("Content-Type")
	req.Header.Set("Accept", "text/event-stream")
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	contentType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK || contentType != "text/event-stream" {
		return nil, errors.New("Hue event stream unavailable")
	}
	events, err := scanEvents(resp.Body, wait)
	if err != nil && !(errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil && r.Context().Err() == nil) {
		return nil, err
	}
	body, err := json.Marshal(map[string]any{"data": events, "errors": []any{}})
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: 200, Status: "200 OK", Request: r,
		Header: http.Header{"Content-Type": {"application/json"}},
		Body:   io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body))}, nil
}

func scanEvents(body io.Reader, first bool) ([]json.RawMessage, error) {
	const maxBytes = 1 << 20
	reader := &io.LimitedReader{R: body, N: maxBytes + 1}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(nil, maxBytes)
	events := []json.RawMessage{}
	var data strings.Builder
	for scanner.Scan() {
		if reader.N == 0 {
			return nil, errors.New("Hue event stream exceeds limit")
		}
		line := scanner.Text()
		if value, ok := strings.CutPrefix(line, "data:"); ok {
			data.WriteString(strings.TrimPrefix(value, " "))
			data.WriteByte('\n')
		}
		if line != "" || data.Len() == 0 {
			continue
		}
		var batch []json.RawMessage
		if json.Unmarshal([]byte(data.String()), &batch) != nil || batch == nil {
			return nil, errors.New("invalid Hue event batch")
		}
		data.Reset()
		events = append(events, batch...)
		if first && len(events) > 0 {
			return events, nil
		}
	}
	if scanner.Err() != nil {
		return events, scanner.Err()
	}
	if data.Len() != 0 || len(events) == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	return events, nil
}
