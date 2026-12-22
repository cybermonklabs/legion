package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
)

func TestALaterPlanRefusesOnlyALiveWaitCycle(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		attests map[string][]string
	}{
		{"needs alone do not attest", nil},
		{"explicit attester waits for the merge it holds", map[string][]string{"t": {"a"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTasksRig(t, false)
			p := tasksPlan{
				order:   []string{"a", "b", "t"},
				needs:   map[string][]string{"b": {"a"}, "t": {"a", "b"}},
				attests: tc.attests,
				steps:   map[string]string{"a": "implementer reviewer acceptance:owner", "b": "implementer reviewer", "t": "tester acceptance:owner"},
			}
			artifact := r.document("plan.md", r.planText(p))
			if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
				t.Fatalf("register plan version 1 = %d %s, want 200", status, body)
			}
			before := r.taskRows()
			if len(before) != 3 {
				t.Fatalf("version 1 recorded %d tasks, want 3: %+v", len(before), before)
			}
			p.merges = []string{"a"}
			if later := r.document("plan.md", r.planText(p)); later != artifact {
				t.Fatalf("the later upload made another plan document %s, want %s", later, artifact)
			}
			status, body := r.registerPlan(artifact, 2)
			var version int
			if err := r.st.Pool().QueryRow(context.Background(), "select version from issue_plans where issue = $1 and generation = 1 order by version desc limit 1", r.key).Scan(&version); err != nil {
				t.Fatal(err)
			}
			if tc.attests == nil {
				if status != http.StatusOK || version != 2 {
					t.Fatalf("register plan without an attester = %d %s, stored version %d; want 200 and version 2", status, body, version)
				}
				return
			}
			if status != http.StatusConflict {
				t.Fatalf("register plan with a live wait cycle = %d %s, want 409", status, body)
			}
			var refusal api.PlanRefusal
			if err := json.Unmarshal([]byte(body), &refusal); err != nil {
				t.Fatalf("decode the wait-cycle refusal %q: %v", body, err)
			}
			var direct, cycle bool
			for _, reason := range refusal.Reasons {
				direct = direct || strings.Contains(reason.Reason, "step 1 of task t attests task a") && strings.Contains(reason.Reason, "task b") && strings.Contains(reason.Reason, "waits for the merge")
				cycle = cycle || strings.Contains(reason.Reason, "the waits of the plan form a cycle")
			}
			if refusal.Code != "PLAN_REFUSED" || !direct || !cycle {
				t.Fatalf("register plan version 2 = %s, want PLAN_REFUSED naming the attester's wait and the cycle", body)
			}
			if after := r.taskRows(); version != 1 || !reflect.DeepEqual(after, before) {
				t.Fatalf("the refused version left plan %d and tasks %+v, want plan 1 and unchanged tasks %+v", version, after, before)
			}
		})
	}
}
