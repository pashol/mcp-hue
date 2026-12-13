// SPDX-License-Identifier: AGPL-3.0-only
// Hue-specific addition to SesaMCP's OpenAPI response handling.
package openapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
)

func hueFailure(r *Read) *Result {
	if !r.success() {
		return TextResult(fmt.Sprintf("Hue HTTP %d", r.Status), true)
	}
	var envelope struct {
		Errors []json.RawMessage `json:"errors"`
	}
	if json.Unmarshal(r.Body, &envelope) != nil || envelope.Errors == nil {
		return TextResult("Invalid Hue response", true)
	}
	// Check decoded JSON too, in case the bridge used Unicode escapes.
	var decoded any
	if err := json.Unmarshal(r.Body, &decoded); err != nil {
		return TextResult("Invalid Hue JSON", true)
	}
	canonical, err := json.Marshal(decoded)
	if err != nil || bytes.Contains(canonical, []byte(os.Getenv("HUE_KEY"))) {
		return TextResult("Withheld sensitive Hue response", true)
	}
	if len(envelope.Errors) > 0 {
		return TextResult(string(canonical), true)
	}
	return nil
}
