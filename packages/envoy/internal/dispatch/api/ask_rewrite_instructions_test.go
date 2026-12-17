package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// rewriteWith is alice's Rewrite of the ask id with body, answered as the route answers it.
func (rig *rewriteRig) rewriteWith(id string, body any) *httptest.ResponseRecorder {
	rig.t.Helper()
	return dispatchRequest(rig.t, rig.handler, http.MethodPost, "/api/v1/asks/"+id+"/rewrites", body, "alice")
}

// A Rewrite's instructions hold at most 2,000 characters, counted as code points once the white
// space at both ends is trimmed: 2,001 are refused before any run starts, and 2,000 start one.
func TestInstructionsOverTheirBoundAreRefused(t *testing.T) {
	t.Parallel()
	rig := newRewriteRig(t, []string{"steer"})
	id := rig.ask(rewriteQuestion)
	// Code points of two and four bytes, so a bound counted in bytes or UTF-16 units refuses 2,000.
	over := " " + strings.Repeat("é", 1_000) + strings.Repeat("😀", 1_001) + "\n"
	refused := rig.rewriteWith(id, map[string]any{"instructions": over})
	if refused.Code != http.StatusBadRequest {
		t.Fatalf("2,001 characters: %d %s, want 400", refused.Code, refused.Body.String())
	}
	wantCode(t, refused, "REWRITE_INSTRUCTIONS_TOO_LONG")
	if runs := countRows(t, rig.database, `select count(*) from ask_rewrites where ask_id = $1::uuid`, id); runs != 0 {
		t.Fatalf("%d runs after the refused Rewrite, want none", runs)
	}

	bound := "  " + strings.Repeat("é", 1_000) + strings.Repeat("😀", 1_000) + "  "
	started := rig.rewriteWith(id, map[string]any{"instructions": bound})
	if started.Code != http.StatusAccepted {
		t.Fatalf("2,000 characters: %d %s, want 202", started.Code, started.Body.String())
	}
	if answer := decodeBody[askRewriteAnswer](t, started); !answer.Started {
		t.Fatalf("2,000 characters answered %+v, want a run started", answer)
	}
	rig.waitRewrite(id, model.RewriteRewritten)
}
