package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/creationhold"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheLandingLineIsAJSONObjectOnStderr: the built server writes a document's first widened
// content's landing line to its stderr as one JSON object whose schema field names
// dispatch-first-widened-content/v1, which is what c-daemons-first's reading filters the
// deployment's log by (jsonPayload.schema), while its other lines stay text: the process's
// listening line, which waitHealthy reads, is still the default logger's text form. An issue whose
// spec holds a list inside a requirement is created through the API, so its seed is the
// document's first widened content and the creation hold, which nothing holds, allows it.
func TestTheLandingLineIsAJSONObjectOnStderr(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := startDispatchProcess(t, database.Pool.Config().ConnString())
	process.waitHealthy(t)
	process.call(t, http.MethodPost, "/api/v1/projects", `{"key":"LAND","name":"Landing"}`, http.StatusCreated)
	process.call(t, http.MethodPost, "/api/v1/issues", censusBody(t, map[string]any{
		"project": "LAND", "title": "A list in a requirement",
		"spec": ":::requirement{#r1}\nThe read succeeds.\n\n- one\n- two\n:::\n",
	}), http.StatusCreated)

	// Written once the seed commits, before the answer; the wait is for the pipe to bring it.
	process.WaitForOutput(t, creationhold.LandingSchema)
	var landed []map[string]any
	for line := range strings.SplitSeq(process.Output.String(), "\n") {
		if !strings.Contains(line, creationhold.LandingSchema) {
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			t.Fatalf("the landing line is not one JSON object (%v): %s", err, line)
		}
		landed = append(landed, fields)
	}
	if len(landed) != 1 || landed[0]["schema"] != creationhold.LandingSchema {
		t.Fatalf("the process's stderr holds the landing lines %v, want one whose schema is %s", landed, creationhold.LandingSchema)
	}
	t.Logf("the landing line: %v", landed[0])
}
