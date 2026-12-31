package daemon

import (
	"cmp"
	"fmt"
	"slices"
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

// TestTheCIFailureRecipientIsTheTaskThatDeliversThePullRequest reads the recipient of a failure at a head of pull
// request reloadFailurePull. The tester that merges unmerged work hears of it rather than another tester of the same
// work; a running implementer of another pull request does not take it; work that reaches the merging tester through
// an unmerged joiner has no implementer either, while a joiner that merges itself is the head's implementer; delegated
// work that names no merge choice is delivered by the reviewer that merges it; and a merger of another pull request
// holds no notice back.
func TestTheCIFailureRecipientIsTheTaskThatDeliversThePullRequest(t *testing.T) {
	t.Parallel()
	pull := dispatch.WorkflowPull{Repository: liveRepo, Number: reloadFailurePull, Head: reloadFailureHead, State: "open"}
	type task struct {
		definition dispatch.WorkflowTask
		commit     string
		onPull     int
	}
	merges := func(merges bool) *bool { return &merges }
	for _, row := range []struct {
		name  string
		tasks []task
		role  string
		slots []string
	}{
		{name: "the tester that merges the work, not another tester of it", role: "tester", slots: []string{"deliver"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "work", Role: "implementer", Merges: merges(false)}, commit: reloadFailureHead},
			{definition: dispatch.WorkflowTask{ID: "check", Role: "tester", Attests: []string{"work"}, Merges: merges(false)}},
			{definition: dispatch.WorkflowTask{ID: "deliver", Role: "tester", Attests: []string{"work"}, Merges: merges(true)}}}},
		{name: "a running implementer of another pull request", role: "tester", slots: []string{"deliver"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "elsewhere", Role: "implementer", Merges: merges(true)}, onPull: reloadFailurePull + 1},
			{definition: dispatch.WorkflowTask{ID: "work", Role: "implementer", Merges: merges(false)}, commit: reloadFailureOtherHead},
			{definition: dispatch.WorkflowTask{ID: "deliver", Role: "tester", Attests: []string{"work"}, Merges: merges(true)}}}},
		{name: "work an unmerged joiner carries to the merging tester", role: "tester", slots: []string{"deliver"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "work", Role: "implementer", Merges: merges(false)}, commit: reloadFailureHead},
			{definition: dispatch.WorkflowTask{ID: "join", Role: "joiner", Needs: []string{"work"}, Merges: merges(false)}, commit: reloadFailureHead},
			{definition: dispatch.WorkflowTask{ID: "deliver", Role: "tester", Attests: []string{"join"}, Merges: merges(true)}}}},
		{name: "the control: a joiner that merges itself", role: "implementer", slots: []string{"work", "join"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "work", Role: "implementer", Merges: merges(false)}, commit: reloadFailureHead},
			{definition: dispatch.WorkflowTask{ID: "join", Role: "joiner", Needs: []string{"work"}, Merges: merges(true)}, commit: reloadFailureHead},
			{definition: dispatch.WorkflowTask{ID: "deliver", Role: "tester", Attests: []string{"join"}}}}},
		{name: "delegated work with no merge choice", role: "reviewer", slots: []string{"deliver"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "work", Role: "implementer", ChildIssue: "LEG-2"}},
			{definition: dispatch.WorkflowTask{ID: "deliver", Role: "reviewer", Attests: []string{"work"}, Merges: merges(true)}}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Open: true, Plan: &dispatch.WorkflowPlan{}}
			for i, spec := range row.tasks {
				slot := dispatch.WorkflowTaskSlot{ID: spec.definition.ID, Key: spec.definition.ID, Role: spec.definition.Role}
				snapshot.Plan.Tasks = append(snapshot.Plan.Tasks, spec.definition)
				if spec.commit != "" || spec.onPull != 0 {
					attempt := dispatch.WorkflowAttempt{ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1), Task: slot.ID, TaskKey: slot.Key,
						Current: true, Definition: spec.definition, Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: "session-" + slot.ID,
							Placement: &report.Placement{Repository: liveRepo, PullRequest: cmp.Or(spec.onPull, reloadFailurePull)}}}}
					if spec.commit != "" {
						attempt.Report = &report.Receipt{Facts: report.Facts{Summary: "Reported " + slot.ID, Commit: spec.commit}}
					}
					slot.Attempt = attempt.ID
					snapshot.Attempts = append(snapshot.Attempts, attempt)
				}
				snapshot.Tasks = append(snapshot.Tasks, slot)
			}
			role, slots := taskCheckFailureRecipient(snapshot, pull)
			var got []string
			for _, slot := range slots {
				got = append(got, slot.ID)
			}
			if string(role) != row.role || !slices.Equal(got, row.slots) {
				t.Fatalf("the failure goes to %s %v, want %s %v", role, got, row.role, row.slots)
			}
		})
	}
	t.Run("a merger of another pull request", func(t *testing.T) {
		merger := func(onPull int) dispatch.WorkflowSnapshot {
			return dispatch.WorkflowSnapshot{Attempts: []dispatch.WorkflowAttempt{{ID: "merger", Current: true,
				Definition: dispatch.WorkflowTask{ID: "merger", Role: "merger"},
				Launches:   []dispatch.WorkflowLaunch{{Number: 1, Placement: &report.Placement{Repository: liveRepo, PullRequest: onPull}}}}}}
		}
		if taskMergeOrRetroRuns(merger(reloadFailurePull+1), pull) || !taskMergeOrRetroRuns(merger(reloadFailurePull), pull) || !taskMergeOrRetroRuns(merger(0), pull) {
			t.Fatal("a merger held a notice for a pull request it does not merge, or released one for its own")
		}
	})
}
