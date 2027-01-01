package going

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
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
		{"a plan's refusal under another error", fmt.Errorf("https://user:planted-secret@upstream.example: %w", own), apicode.AgentCallFailed, "the server could not answer the agent's call request; its log names the fault"},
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
		if noted := notedSources(row, "", agentwire.CallAnswer{Status: status}, nil); noted.Every != every {
			t.Errorf("a row whose route answered %d notes %+v, want each project that the caller sees: %t", status, noted, every)
		}
	}
}

// A run notes the same projects of an answer as the project key expression finds in the whole
// answer, where keys stand beside each other, in longer runs of capitals and digits, in prose, and
// in random texts of the bytes around keys (a fixed seed, so a failure repeats).
func TestANotedAnswerNamesTheProjectsTheKeyExpressionFinds(t *testing.T) {
	t.Parallel()
	texts := []string{
		"",
		"A",
		"AB",
		"see INFRA-12 and BET-3, then GO9",
		"ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789",
		"9AB A1 aBC Ab x",
		"INFRA-1INFRA-2_OPS.DOCS:A\nZZ",
		`{"key":"OPS-1","title":"The NEW plan","project":"OPS","blocks":["QA-7"]}`,
	}
	random := rand.New(rand.NewPCG(1588, 29))
	const around = `ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcdefghijklmnopqrstuvwxyz-"{`
	for range 2000 {
		text := make([]byte, random.IntN(64))
		for i := range text {
			text[i] = around[random.IntN(len(around))]
		}
		texts = append(texts, string(text))
	}
	for _, text := range texts {
		want := map[string]bool{}
		for _, key := range projectKeyInText.FindAll([]byte(text), -1) {
			want[string(key)] = true
		}
		got := map[string]bool{}
		for _, key := range projectsNamedIn([]byte(text)) {
			got[key] = true
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("projectsNamedIn(%q) = %v, want the expression's %v", text, got, want)
		}
	}
}
