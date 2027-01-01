package going

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingplan"
)

// A plan call's refusal repeats a plan's own words, and no word of another error, also where that
// error holds a plan's refusal: the text around it can be an upstream's.
func TestAPlanCallsRefusalRepeatsOnlyThePlansOwnWords(t *testing.T) {
	t.Parallel()
	agent := &AgentListener{S: &core.Server{}}
	own := goingplan.Refusal{Reason: "the issue's claim changed while the plan was checked"}
	named := apirefusal.AgentError(apicode.AgentRowSkipped, "a required change did not land", "")
	for _, row := range []struct {
		name string
		err  error
		code apicode.Code
		text string
	}{
		{"a plan's refusal", own, apicode.AgentCallRefused, own.Reason},
		{"an agent refusal under another error", fmt.Errorf("store the plan: %w", named), apicode.AgentRowSkipped, "a required change did not land"},
		{"a plan's refusal under another error", fmt.Errorf("https://user:planted-secret@upstream.example: %w", own), apicode.AgentCallFailed, "the server could not complete the agent request"},
	} {
		refused := agent.planCallRefusal("run", row.err)
		if !refused.HasCode(row.code) || refused.Message != row.text {
			t.Errorf("%s: answered %q, want %q", row.name, refused, apirefusal.AgentError(row.code, row.text, ""))
		}
	}
}

func TestARowThatItsRouteRefusedNotesEachProject(t *testing.T) {
	t.Parallel()
	row := agentwire.CallRequest{Kind: agentwire.KindRoute, Row: &agentwire.PlanRow{}}
	for status, every := range map[int]bool{http.StatusConflict: true, http.StatusOK: false} {
		if noted := goingSources(row, "", agentwire.CallAnswer{Status: status}, nil); noted.Every != every {
			t.Errorf("a row whose route answered %d notes %+v, want each project that the caller sees: %t", status, noted, every)
		}
	}
}
