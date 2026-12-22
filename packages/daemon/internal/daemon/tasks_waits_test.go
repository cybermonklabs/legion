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

func TestALaterPlanCannotSelectAWaitCycle(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	text := r.planText(tasksPlan{
		order:   []string{"a", "b", "t"},
		needs:   map[string][]string{"b": {"a"}, "t": {"a", "b"}},
		attests: map[string][]string{"t": {"a"}},
		steps:   map[string]string{"a": "implementer reviewer acceptance:owner", "b": "implementer reviewer", "t": "tester acceptance:owner"},
	})
	artifact := r.document("plan.md", text)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan of the plan without the wait cycle = %d %s, want 200", status, body)
	}
	before := r.taskRows()
	if len(before) != 3 {
		t.Fatalf("the accepted plan recorded %d tasks, want 3: %+v", len(before), before)
	}
	if later := r.document("plan.md", strings.Replace(text, "{#a ", "{#a merges=\"true\" ", 1)); later != artifact {
		t.Fatalf("the later upload made another plan document %s, want %s", later, artifact)
	}
	status, body := r.registerPlan(artifact, 2)
	if status != http.StatusConflict {
		t.Fatalf("register_plan of version 2 with a wait cycle = %d %s, want 409", status, body)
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
		t.Fatalf("register_plan of version 2 = %s, want PLAN_REFUSED naming both the attester's wait for the merge and the cycle of waits", body)
	}
	var version int
	if err := r.st.Pool().QueryRow(context.Background(), "select version from issue_plans where issue = $1 and generation = 1", r.key).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if after := r.taskRows(); version != 1 || !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused version left plan %d and tasks %+v, want plan 1 and unchanged tasks %+v", version, after, before)
	}
}
