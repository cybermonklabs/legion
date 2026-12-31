package daemon

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestACIFailureAtACheckerDeliveredHeadTellsItsTesterAlone reads plans whose implementers reported
// unmerged work that a tester attests and merges itself. That work has no implementer of its own,
// so a required job that fails at the tester's edit, or at the head the unmerged work reported,
// tells the tester alone, and neither the implementers whose work the tester holds nor the
// architect. The control fails the job at the head of work that merges itself, which is its
// implementer's to fix, and a joiner that reported the failing head is that head's implementer.
func TestACIFailureAtACheckerDeliveredHeadTellsItsTesterAlone(t *testing.T) {
	t.Parallel()
	type task struct {
		id, role, commit string
		merges           bool
		attests          []string
	}
	for _, row := range []struct {
		name, head, recipient string
		tasks                 []task
	}{
		{name: "a failure at the tester's edit", head: reloadFailureOtherHead, recipient: "tester",
			tasks: []task{{"work", "implementer", reloadFailureHead, false, nil}, {"deliver", "tester", "", true, []string{"work"}}}},
		{name: "a failure at the head of unmerged work only the tester delivers", head: reloadFailureHead, recipient: "tester",
			tasks: []task{{"named", "implementer", reloadFailureHead, false, nil}, {"unnamed", "implementer", reloadFailureHead, false, nil},
				{"deliver", "tester", "", true, []string{"named", "unnamed"}}}},
		{name: "the control: a failure at the head of work that merges itself", head: reloadFailureHead, recipient: "implementer",
			tasks: []task{{"work", "implementer", reloadFailureHead, true, nil}, {"test", "tester", "", false, []string{"work"}}}},
		{name: "a failure at the head a joiner reported", head: reloadFailureOtherHead, recipient: "implementer",
			tasks: []task{{"work", "implementer", reloadFailureHead, false, nil}, {"join", "joiner", reloadFailureOtherHead, true, nil},
				{"deliver", "tester", "", false, []string{"join"}}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			w := &workflowRuntime{pool: st.Pool(), records: record.NewStore(), bootStore: st, log: quietLogger()}
			pull := dispatch.WorkflowPull{Repository: liveRepo, Number: reloadFailurePull, Head: row.head, State: "open"}
			snapshot := dispatch.WorkflowSnapshot{
				Issue: custodyTestIssue, Open: true, Plan: &dispatch.WorkflowPlan{}, PullRequests: []dispatch.WorkflowPull{pull},
				Checks: []dispatch.WorkflowCheckSet{{Repository: pull.Repository, Head: pull.Head, Current: true, Serial: 2,
					Checks: []dispatch.WorkflowCheck{{ID: reloadFailureCheck, State: "no", Reason: "fail", CI: "failure", Cursor: 2}}}},
			}
			attempts := map[string]string{}
			for i, spec := range row.tasks {
				definition := dispatch.WorkflowTask{ID: spec.id, Role: spec.role, Merges: &spec.merges, Attests: spec.attests}
				attempt := dispatch.WorkflowAttempt{ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1), Task: spec.id, TaskKey: spec.id,
					Current: true, Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: "session-" + spec.id}}}
				for _, attested := range spec.attests {
					attempt.Inputs = append(attempt.Inputs, dispatch.WorkflowInput{Attempt: attempts[attested], Attests: true})
				}
				if spec.commit != "" {
					attempt.Report = &report.Receipt{ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", 100+i), Issue: custodyTestIssue, Run: attempt.ID,
						Launch: 1, Session: "session-" + spec.id, Status: report.Accepted, Facts: report.Facts{Summary: "Reported " + spec.id, Commit: spec.commit}}
					attempt.Decision, attempt.PassStands = "pass", true
				}
				attempt.Definition = definition
				attempts[spec.id] = attempt.ID
				snapshot.Plan.Tasks = append(snapshot.Plan.Tasks, definition)
				snapshot.Tasks = append(snapshot.Tasks, dispatch.WorkflowTaskSlot{ID: spec.id, Key: spec.id, Role: spec.role, Attempt: attempt.ID})
				snapshot.Attempts = append(snapshot.Attempts, attempt)
			}
			if err := w.tellTaskCheckFailures(ctx, snapshot); err != nil {
				t.Fatal(err)
			}
			var told []record.RoleMessage
			rows, err := st.Pool().Query(ctx, `select payload->>'role', payload->>'body' from outbox where issue = $1 and kind = $2 order by id`,
				snapshot.Issue, string(record.OutboxKindRoleMessage))
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var message record.RoleMessage
				if err := rows.Scan(&message.Role, &message.Body); err != nil {
					t.Fatal(err)
				}
				told = append(told, message)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			want := fmt.Sprintf("The CI job for check %q failed for %s#%d at %s.", reloadFailureCheck, pull.Repository, pull.Number, pull.Head)
			if len(told) != 1 || !strings.HasPrefix(told[0].Body, want) || !strings.HasSuffix(told[0].Role, "-"+row.recipient) {
				t.Fatalf("the failure told %+v, want only the %s told %q", told, row.recipient, want)
			}
		})
	}
}
