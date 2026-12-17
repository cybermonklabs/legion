package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// heldAttemptReasons are the four reasons an attempt's held report takes (validHeldReason).
var heldAttemptReasons = []string{"awaiting_take", "record_unsaved", "behind_undecided", "undecided_input"}

// The attempt held-report route's description, in the route table and in both committed OpenAPI
// documents' path entries for it, names every reason the route takes: awaiting_take beside
// record_unsaved, behind_undecided and undecided_input (Route-doc). The committed entries are what
// a regeneration writes (TestTheCommittedOpenAPIDocumentIsWhatTheEmitterWrites), so a description
// that dropped a reason would stay dropped through a regeneration.
func TestTheAttemptHeldReportRouteNamesEveryReasonItTakes(t *testing.T) {
	t.Parallel()
	const suffix = "/messages/{id}/deliveries/{attempt}/held-reports"
	found := map[apiVersion]bool{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		if route.Method != http.MethodPost || !strings.HasSuffix(route.Pattern, suffix) {
			continue
		}
		found[route.Version] = true
		for _, reason := range heldAttemptReasons {
			if !strings.Contains(route.Description, reason) {
				t.Errorf("the route table's description of POST %s does not name %s: %q", route.Pattern, reason, route.Description)
			}
		}
	}
	eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
		if !found[version] {
			t.Fatalf("the route table mounts no POST ...%s under /api/v%d", suffix, version)
		}
		var document struct {
			Paths map[string]map[string]struct {
				Description string `json:"description"`
			} `json:"paths"`
		}
		if err := json.Unmarshal(committedOpenAPIOf(t, version), &document); err != nil {
			t.Fatalf("read the committed /api/v%d document: %v", version, err)
		}
		path := fmt.Sprintf("/api/v%d%s", version, suffix)
		description := document.Paths[path]["post"].Description
		if description == "" {
			t.Fatalf("the committed /api/v%d document describes no POST %s", version, path)
		}
		for _, reason := range heldAttemptReasons {
			if !strings.Contains(description, reason) {
				t.Errorf("the committed description of POST %s does not name %s: %q", path, reason, description)
			}
		}
	})
}
