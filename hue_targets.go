// SPDX-License-Identifier: AGPL-3.0-only
package service

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

type targetRecord struct {
	ID, Type string
	Owner    struct{ RID, RType string }
	ScriptID string `json:"script_id"`
	Metadata struct{ Name string }
}

// Use the pinned connection and the caller's deadline. Never forward the
// pending write body or trust partial data from a failed bridge response.
func (t *animationTransport) lookupTargets(r *http.Request, path string) ([]targetRecord, error) {
	req := r.Clone(r.Context())
	req.Method, req.Body, req.GetBody, req.ContentLength = "GET", nil, nil, 0
	req.URL.Path, req.URL.RawPath, req.URL.RawQuery = hueRoot+path, "", ""
	req.Header.Del("Content-Type")
	req.Header.Set("Accept", "application/json")
	failure := errors.New("cannot verify Hue target; no change sent")
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, failure
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, failure
	}
	var result struct {
		Data   []targetRecord
		Errors []json.RawMessage
	}
	const limit = 4 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit || json.Unmarshal(body, &result) != nil ||
		result.Errors == nil || len(result.Errors) != 0 {
		return nil, failure
	}
	return result.Data, nil
}

// Called under the manual write lock. Check current resources, not cached
// tool results or the user-editable name of an automation.
func (t *animationTransport) verifyTarget(r *http.Request, resource, id string) error {
	switch resource {
	case "_bridge_name":
		bridges, err := t.lookupTargets(r, "bridge")
		if err != nil {
			return err
		}
		if len(bridges) != 1 || bridges[0].Type != "bridge" ||
			bridges[0].Owner.RType != "device" || bridges[0].Owner.RID != id {
			return errors.New("owner_id must match the bridge owner.rid from get_bridge")
		}
	case "_switch":
		instances, err := t.lookupTargets(r, "behavior_instance/"+id)
		if err != nil {
			return err
		}
		if len(instances) != 1 || instances[0].Type != "behavior_instance" ||
			instances[0].ID != id || instances[0].ScriptID == "" {
			return errors.New("cannot identify switch behavior instance")
		}
		scripts, err := t.lookupTargets(r, "behavior_script")
		if err != nil {
			return err
		}
		for _, script := range scripts {
			if script.Type == "behavior_script" && script.ID == instances[0].ScriptID {
				switch script.Metadata.Name {
				case "Hue Accessories", "Tap Switch", "Motion Sensor", "Contact Sensor":
					return nil
				}
			}
		}
		return errors.New("behavior instance does not use a recognized switch or sensor script")
	}
	return nil
}
