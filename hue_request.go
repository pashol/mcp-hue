// SPDX-License-Identifier: AGPL-3.0-only
package openapi

import (
	"encoding/json"
	"regexp"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/marceltov/sesamcp/go/internal/jsonv"
)

var hueID = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// SesaMCP advertises the schema but can forward an empty update. Validate
// the actual JSON, separately from path arguments such as the scene ID.
func validateHueRequest(op *Operation, args *jsonv.Object, out *Outgoing) (*Outgoing, error) {
	for _, name := range op.PathArgs {
		id, _ := args.Get(name).(string)
		if !hueID.MatchString(id) {
			return nil, toolErr("Invalid Hue resource ID")
		}
	}
	if op.Body == nil || (!op.Body.Required && len(out.Body) == 0) {
		return out, nil
	}
	var schema jsonschema.Schema
	if err := json.Unmarshal(jsonv.Marshal(op.Body.Schema), &schema); err != nil {
		return nil, toolErr("Invalid Hue request schema")
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return nil, toolErr("Cannot resolve Hue request schema")
	}
	var body any
	if json.Unmarshal(out.Body, &body) != nil || resolved.Validate(body) != nil {
		return nil, toolErr("Invalid arguments for %s; check required fields and supported values", op.Name)
	}
	return out, nil
}
