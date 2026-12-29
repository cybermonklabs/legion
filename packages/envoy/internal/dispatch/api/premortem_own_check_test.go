package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

// If this test fails because it is brittle, delete it.
func TestAConversionMapNamingACheckOfTheDocumentItRetiresWritesNothing(t *testing.T) {
	t.Parallel()
	rig := newPremortemRig(t)
	held := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue, "premortem-with-a-check.md",
		rig.capture.Document.Markdown+"\n## The check this pre-mortem asks for\n\n:::check{#pm9}\nA check the pre-mortem document holds.\n:::\n")
	own := refs.BlockRef("dispatch://"+rig.issue+"/artifact/"+held.Artifact.Slug, "pm9")
	entries := rig.premortemMap()
	entries[0].Checks, entries[0].Reason = []string{own}, "The check the pre-mortem document holds."
	path := "/api/v1/issues/" + rig.issue + "/artifacts/" + held.Artifact.Slug + "/premortem-convert"
	before := rig.storeCounts()

	for _, dryRun := range []bool{true, false} {
		response := dispatchRequest(t, rig.handler, http.MethodPost, path,
			map[string]any{"prevented_by": entries, "dry_run": dryRun}, "alice")
		t.Logf("dry_run=%t: status=%d body=%s", dryRun, response.Code, response.Body.String())
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "INVALID_POINTER") ||
			!strings.Contains(response.Body.String(), own) {
			t.Errorf("a conversion with dry_run=%t whose map names %s, a check of the document it retires, answers %d %s; "+
				"want 400 INVALID_POINTER naming the check", dryRun, own, response.Code, response.Body.String())
		}
		if after := rig.storeCounts(); after != before {
			t.Errorf("a conversion with dry_run=%t whose map names %s left %v nodes and tuples, want the %v it found",
				dryRun, own, after, before)
		}
	}
}
