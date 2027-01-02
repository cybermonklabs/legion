package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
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
// work; an implementer of another pull request, running or bound there in the plan, does not take it; a delivery on
// another pull request leaves the notice to this one's tester; work that reaches the merging tester through an unmerged
// joiner, or through a joiner that needs its replacement's key, has no implementer either, while a joiner that merges
// itself is the head's implementer before the input it carries, and unrelated work keeps the plan's order behind a
// running fix; the open repair of this check's failure that Dispatch started on this pull request comes before a
// reported input while a live session holds its launch, even before Dispatch shows that session, and a fix of the same
// head on another pull request, a fix of another check or of a finished round, and a fix whose launch no live session
// holds keep the evidence order, as the daemon's launch record and Envoy's holder show; work that a merging tester
// needs but does not attest keeps its implementer; delegated work that names no merge choice is delivered by the
// reviewer that merges it; a merging acceptance hears through its launch; shared carriers name each checker once; and
// a merger holds the notice back only while its latest launch has a session, is not retired and is placed on this pull
// request, and Dispatch names work that it holds (held_work) that is on this pull request: by the pull request that the
// work's report names, else its latest launch's placement, else its plan binding. Work that names no pull request holds
// back nothing. Dispatch alone decides when the hold ends, so a merger still holds after a release closed its task,
// after its pass, or after the recorded end of its launch, while Dispatch names the work. A merger from a Dispatch that
// names no held work holds as before held_work: while its current attempt has no report.
func TestTheCIFailureRecipientIsTheTaskThatDeliversThePullRequest(t *testing.T) {
	t.Parallel()
	pull := dispatch.WorkflowPull{Repository: liveRepo, Number: reloadFailurePull, Head: reloadFailureHead, State: "open"}
	// fix is the failure Dispatch recorded with the task's attempt as its fix: by default this check's failure on this
	// pull request, in an open round, with a fix whose launch a live session holds, that Dispatch shows with its session,
	// and that names no pull request yet. ended is a launch no live session holds while Dispatch still shows its session;
	// unbound is one a live session holds before Dispatch shows its session.
	type fix struct {
		pull       int
		check      string
		finished   bool
		unlaunched bool
		ended      bool
		unbound    bool
	}
	type task struct {
		definition     dispatch.WorkflowTask
		heldAttests    *[]string
		launchRoleType string
		commit         string
		onPull         int
		replaced       bool
		fixing         *fix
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
		{name: "only_work_when_the_attester_reported_the_same_head", role: "implementer", slots: []string{"work"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "work", Role: "implementer", Merges: merges(true)}, commit: reloadFailureHead},
			{definition: dispatch.WorkflowTask{ID: "check", Role: "implementer", Needs: []string{"work"}, Attests: []string{"work"}}, commit: reloadFailureHead}}},
		{name: "only_work_when_the_running_attester_changed_in_the_plan", role: "implementer", slots: []string{"work"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "check", Role: "implementer", Needs: []string{"work"}}, heldAttests: new([]string{"work"}), launchRoleType: "review", onPull: reloadFailurePull},
			{definition: dispatch.WorkflowTask{ID: "work", Role: "implementer", Merges: merges(true)}, onPull: reloadFailurePull}}},
		{name: "only_work_when_the_attester_is_untaken", role: "implementer", slots: []string{"work"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "work", Role: "implementer", Merges: merges(true)}, onPull: reloadFailurePull},
			{definition: dispatch.WorkflowTask{ID: "check", Role: "implementer", Needs: []string{"work"}, Attests: []string{"work"}}}}},
		{name: "a_held_writer_keeps_its_failure_after_the_plan_assigns_attestation", role: "implementer", slots: []string{"work"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "work", Role: "implementer", Attests: []string{"other"}}, heldAttests: new([]string(nil)), onPull: reloadFailurePull},
			{definition: dispatch.WorkflowTask{ID: "other", Role: "tester"}}}},
		{name: "a running implementer of another pull request", role: "tester", slots: []string{"deliver"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "elsewhere", Role: "implementer", Merges: merges(true)}, onPull: reloadFailurePull + 1},
			{definition: dispatch.WorkflowTask{ID: "work", Role: "implementer", Merges: merges(false)}, commit: reloadFailureOtherHead},
			{definition: dispatch.WorkflowTask{ID: "deliver", Role: "tester", Attests: []string{"work"}, Merges: merges(true)}}}},
		{name: "an unstarted implementer bound to another pull request", role: "tester", slots: []string{"deliver"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "elsewhere", Role: "implementer", Merges: merges(true), Repository: liveRepo, PullRequest: reloadFailurePull + 1}},
			{definition: dispatch.WorkflowTask{ID: "work", Role: "implementer", Merges: merges(false)}, commit: reloadFailureOtherHead},
			{definition: dispatch.WorkflowTask{ID: "deliver", Role: "tester", Attests: []string{"work"}, Merges: merges(true)}}}},
		{name: "a delivery on another pull request", role: "tester", slots: []string{"check"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "work", Role: "implementer", Merges: merges(false)}, commit: reloadFailureOtherHead},
			{definition: dispatch.WorkflowTask{ID: "deliver", Role: "tester", Attests: []string{"work"}, Merges: merges(true)}, onPull: reloadFailurePull + 1},
			{definition: dispatch.WorkflowTask{ID: "check", Role: "tester"}}}},
		{name: "work an unmerged joiner carries to the merging tester", role: "tester", slots: []string{"deliver"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "work", Role: "implementer", Merges: merges(false)}, commit: reloadFailureHead},
			{definition: dispatch.WorkflowTask{ID: "join", Role: "joiner", Needs: []string{"work"}, Merges: merges(false)}, commit: reloadFailureHead},
			{definition: dispatch.WorkflowTask{ID: "deliver", Role: "tester", Attests: []string{"join"}, Merges: merges(true)}}}},
		{name: "the control: a joiner that merges itself", role: "implementer", slots: []string{"join", "work"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "work", Role: "implementer", Merges: merges(false)}, commit: reloadFailureHead},
			{definition: dispatch.WorkflowTask{ID: "join", Role: "joiner", Needs: []string{"work"}, Merges: merges(true)}, commit: reloadFailureHead},
			{definition: dispatch.WorkflowTask{ID: "deliver", Role: "tester", Attests: []string{"join"}}}}},
		{name: "a running fix before unrelated work that merges itself", role: "implementer", slots: []string{"a-fix", "z-other"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "a-fix", Role: "implementer", Merges: merges(false)}, onPull: reloadFailurePull},
			{definition: dispatch.WorkflowTask{ID: "z-join", Role: "joiner", Needs: []string{"a-fix"}, Merges: merges(true), Repository: liveRepo, PullRequest: reloadFailurePull + 1}},
			{definition: dispatch.WorkflowTask{ID: "z-other", Role: "implementer", Merges: merges(true)}, onPull: reloadFailurePull}}},
		{name: "a running fix before a task that waits for its merge", role: "implementer", slots: []string{"a-fix", "m-other", "z-next"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "a-fix", Role: "implementer", Merges: merges(true)}, onPull: reloadFailurePull},
			{definition: dispatch.WorkflowTask{ID: "m-other", Role: "implementer"}, onPull: reloadFailurePull},
			{definition: dispatch.WorkflowTask{ID: "z-next", Role: "implementer", Needs: []string{"a-fix"}}}}},
		{name: "a joiner that reported the head before its released source", role: "implementer", slots: []string{"z-join", "a-source"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "a-source", Role: "implementer", Merges: merges(true)}},
			{definition: dispatch.WorkflowTask{ID: "z-join", Role: "joiner", Needs: []string{"a-source"}, Merges: merges(true)}, commit: reloadFailureHead}}},
		{name: "the fix Dispatch started before a reported input", role: "implementer", slots: []string{"z-join", "a-source"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "a-source", Role: "implementer", Merges: merges(false)}, commit: reloadFailureHead},
			{definition: dispatch.WorkflowTask{ID: "z-join", Role: "joiner", Needs: []string{"a-source"}, Merges: merges(true)}, fixing: &fix{}}}},
		{name: "a fix of the same head on another pull request is excluded", role: "implementer", slots: []string{"z-report"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "a-fix", Role: "implementer", Merges: merges(true)}, fixing: &fix{pull: reloadFailurePull + 1}},
			{definition: dispatch.WorkflowTask{ID: "z-report", Role: "implementer", Merges: merges(true)}, commit: reloadFailureHead}}},
		{name: "the open repair of this check before fixes of another check or a finished round", role: "implementer", slots: []string{"z-build", "a-compile", "b-done"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "a-compile", Role: "implementer", Merges: merges(true)}, commit: reloadFailureHead, fixing: &fix{check: "compile"}},
			{definition: dispatch.WorkflowTask{ID: "b-done", Role: "implementer", Merges: merges(true)}, commit: reloadFailureHead, fixing: &fix{finished: true}},
			{definition: dispatch.WorkflowTask{ID: "z-build", Role: "implementer", Merges: merges(true)}, fixing: &fix{}}}},
		{name: "a fix a live session holds before the reporter, and fixes none holds after", role: "implementer",
			slots: []string{"c-unbound", "z-report", "a-unlaunched", "b-ended"}, tasks: []task{
				{definition: dispatch.WorkflowTask{ID: "a-unlaunched", Role: "implementer", Merges: merges(true)}, fixing: &fix{unlaunched: true}},
				{definition: dispatch.WorkflowTask{ID: "b-ended", Role: "implementer", Merges: merges(true)}, fixing: &fix{ended: true}},
				{definition: dispatch.WorkflowTask{ID: "c-unbound", Role: "implementer", Merges: merges(true)}, fixing: &fix{unbound: true}},
				{definition: dispatch.WorkflowTask{ID: "z-report", Role: "implementer", Merges: merges(true)}, commit: reloadFailureHead}}},
		{name: "the control: a merging tester that only needs the work", role: "implementer", slots: []string{"work"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "work", Role: "implementer", Merges: merges(false)}, commit: reloadFailureHead},
			{definition: dispatch.WorkflowTask{ID: "deliver", Role: "tester", Needs: []string{"work"}, Merges: merges(true)}}}},
		{name: "a joiner that needs the replaced work's key", role: "tester", slots: []string{"deliver"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "work", Role: "implementer"}, commit: reloadFailureHead, replaced: true},
			{definition: dispatch.WorkflowTask{ID: "join", Role: "joiner", Merges: merges(false),
				QualifiedNeeds: []dispatch.WorkflowQualifiedNeed{{Reference: custodyTestIssue + "/work", Issue: custodyTestIssue, TaskKey: "work"}}}},
			{definition: dispatch.WorkflowTask{ID: "deliver", Role: "tester", Attests: []string{"join"}, Merges: merges(true)}}}},
		{name: "delegated work with no merge choice", role: "reviewer", slots: []string{"deliver"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "work", Role: "implementer", ChildIssue: "LEG-2"}},
			{definition: dispatch.WorkflowTask{ID: "deliver", Role: "reviewer", Attests: []string{"work"}, Merges: merges(true)}}}},
		{name: "a merging acceptance", role: "architect", slots: []string{"accept"}, tasks: []task{
			{definition: dispatch.WorkflowTask{ID: "work", Role: "implementer", Merges: merges(false)}, commit: reloadFailureHead},
			{definition: dispatch.WorkflowTask{ID: "accept", Role: "acceptance", Agent: "release-checker", Attests: []string{"work"}, Merges: merges(true)}}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Open: true, Plan: &dispatch.WorkflowPlan{}}
			live := map[string]bool{}
			for i, spec := range row.tasks {
				slot := dispatch.WorkflowTaskSlot{ID: spec.definition.ID, Key: spec.definition.ID, Role: spec.definition.Role}
				if spec.replaced {
					snapshot.Tasks = append(snapshot.Tasks, dispatch.WorkflowTaskSlot{ID: slot.ID, Key: slot.Key + "@replaced", Role: slot.Role, Cancelled: true})
				}
				snapshot.Plan.Tasks = append(snapshot.Plan.Tasks, spec.definition)
				if spec.commit != "" || spec.onPull != 0 || spec.fixing != nil {
					attempt := dispatch.WorkflowAttempt{ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1), Task: slot.ID, TaskKey: slot.Key,
						Current: true, Definition: spec.definition, Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: "session-" + slot.ID, RoleType: spec.launchRoleType,
							Placement: &report.Placement{Repository: liveRepo, PullRequest: cmp.Or(spec.onPull, reloadFailurePull)}}}}
					if spec.heldAttests != nil {
						attempt.Definition.Attests = *spec.heldAttests
					}
					if spec.commit != "" {
						attempt.Report = &report.Receipt{Facts: report.Facts{Summary: "Reported " + slot.ID, Commit: spec.commit}}
					}
					if fix := spec.fixing; fix != nil {
						attempt.Launches[0].Placement.PullRequest = 0
						if fix.unbound {
							attempt.Launches[0].Session = ""
						}
						if fix.unlaunched {
							attempt.Launches = nil
						}
						live[attempt.ID] = !fix.unlaunched && !fix.ended
						source := dispatch.WorkflowAttempt{ID: "source-" + slot.ID, Task: slot.ID, TaskKey: slot.Key, Definition: spec.definition,
							Report: &report.Receipt{Facts: report.Facts{Summary: "Reported " + slot.ID, Commit: reloadFailureHead,
								PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: cmp.Or(fix.pull, reloadFailurePull)}}}}
						snapshot.Attempts = append(snapshot.Attempts, source)
						if !fix.finished {
							snapshot.FailureRounds = append(snapshot.FailureRounds, dispatch.WorkflowFailureRound{ID: "round-" + slot.ID})
						}
						snapshot.CIFailures = append(snapshot.CIFailures, dispatch.WorkflowCIFailure{Source: source.ID, Fix: attempt.ID,
							Round: "round-" + slot.ID, Repository: liveRepo, Head: reloadFailureHead, Check: cmp.Or(fix.check, reloadFailureCheck)})
					}
					slot.Attempt = attempt.ID
					snapshot.Attempts = append(snapshot.Attempts, attempt)
				}
				snapshot.Tasks = append(snapshot.Tasks, slot)
			}
			role, slots := taskCheckFailureRecipient(snapshot, pull, reloadFailureCheck, live)
			var got []string
			for _, slot := range slots {
				got = append(got, slot.ID)
			}
			if string(role) != row.role || !slices.Equal(got, row.slots) {
				t.Fatalf("the failure goes to %s %v, want %s %v", role, got, row.role, row.slots)
			}
		})
	}
	t.Run("shared carriers name each checker once", func(t *testing.T) {
		plan := &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{{ID: "root", Role: "implementer", Merges: merges(false)}}}
		previous := []string{"root"}
		for pair := range 20 {
			next := []string{fmt.Sprintf("a%d", pair), fmt.Sprintf("b%d", pair)}
			for _, id := range next {
				plan.Tasks = append(plan.Tasks, dispatch.WorkflowTask{ID: id, Role: "implementer", Needs: previous, Merges: merges(false)})
			}
			previous = next
		}
		plan.Tasks = append(plan.Tasks, dispatch.WorkflowTask{ID: "deliver", Role: "tester", Attests: previous, Merges: merges(true)})
		if checkers, delivered := taskCheckerDelivery(dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Plan: plan}, "root"); !delivered ||
			!slices.Equal(checkers, []string{"deliver"}) {
			t.Fatalf("the root's work is delivered %t by %d checkers, want once by deliver", delivered, len(checkers))
		}
	})
	t.Run("a merger that holds work on this pull request", func(t *testing.T) {
		held := func(id string) *string { return &id }
		// work is the attempt a merger holds. Its pull request is the one its report names, else the
		// one its latest launch is placed on, else the one the plan binds its task to; 0 names none.
		work := func(reported, placed, bound int) dispatch.WorkflowAttempt {
			a := dispatch.WorkflowAttempt{ID: "work", Definition: dispatch.WorkflowTask{ID: "work", Role: "implementer", Repository: liveRepo, PullRequest: bound}}
			if placed != 0 {
				a.Launches = []dispatch.WorkflowLaunch{{Number: 1, Session: "session-work", Retired: true,
					Placement: &report.Placement{Repository: liveRepo, PullRequest: placed}}}
			}
			if reported != 0 {
				a.Report = &report.Receipt{Facts: report.Facts{Summary: "Built the work.",
					PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: reported}}}
			}
			return a
		}
		merger := func(onPull int, session string, retired bool, holds *string) dispatch.WorkflowSnapshot {
			return dispatch.WorkflowSnapshot{Attempts: []dispatch.WorkflowAttempt{work(reloadFailurePull, 0, 0), {ID: "merger", Current: true, HeldWork: holds,
				Definition: dispatch.WorkflowTask{ID: "merger", Role: "merger"},
				Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: session, Retired: retired,
					Placement: &report.Placement{Repository: liveRepo, PullRequest: onPull}}}}}}
		}
		changed := func(holds *string, change func(*dispatch.WorkflowSnapshot)) dispatch.WorkflowSnapshot {
			snapshot := merger(reloadFailurePull, "session-merger", false, holds)
			change(&snapshot)
			return snapshot
		}
		placeless := func(of dispatch.WorkflowAttempt) dispatch.WorkflowSnapshot {
			snapshot := merger(0, "session-merger", false, held("work"))
			snapshot.Attempts[0] = of
			return snapshot
		}
		for _, c := range []struct {
			name    string
			snap    dispatch.WorkflowSnapshot
			holding bool
		}{
			{"of another pull request", merger(reloadFailurePull+1, "session-merger", false, held("work")), false},
			{"retired", merger(reloadFailurePull, "session-merger", true, held("work")), false},
			{"with no session", merger(reloadFailurePull, "", false, held("work")), false},
			{"that holds work on this pull request", merger(reloadFailurePull, "session-merger", false, held("work")), true},
			{"that Dispatch says holds no work", merger(reloadFailurePull, "session-merger", false, held("")), false},
			{"that holds work Dispatch does not show", merger(reloadFailurePull, "session-merger", false, held("gone")), false},
			{"whose task a release closed, while Dispatch names the work it holds", changed(held("work"), func(s *dispatch.WorkflowSnapshot) {
				s.Attempts[1].Current = false
			}), true},
			{"whose pass stands, while Dispatch names the work it holds", changed(held("work"), func(s *dispatch.WorkflowSnapshot) {
				s.Attempts[1].Report = &report.Receipt{Facts: report.Facts{Summary: "The converted merger finished its work."}}
			}), true},
			{"whose launch has a recorded end, while Dispatch names the work it holds", changed(held("work"), func(s *dispatch.WorkflowSnapshot) {
				s.Attempts[1].Launches[0].EndedAt = new(time.Date(2026, 12, 31, 20, 0, 0, 0, time.UTC))
			}), true},
			{"with no placement, whose work is on this pull request", placeless(work(reloadFailurePull, 0, 0)), true},
			{"with no placement, whose work is on another pull request", placeless(work(reloadFailurePull+1, 0, 0)), false},
			{"with no placement, whose work names no pull request", placeless(work(0, 0, 0)), false},
			{"whose work's latest launch is placed on this pull request, bound to another", placeless(work(0, reloadFailurePull, reloadFailurePull+1)), true},
			{"whose work the plan binds to this pull request", placeless(work(0, 0, reloadFailurePull)), true},
			{"whose work's report names another pull request than its launch", placeless(work(reloadFailurePull+1, reloadFailurePull, 0)), false},
			{"from a Dispatch that names no held work, with no report", merger(reloadFailurePull, "session-merger", false, nil), true},
			{"from a Dispatch that names no held work, on another pull request", merger(reloadFailurePull+1, "session-merger", false, nil), false},
			{"from a Dispatch that names no held work, whose task a release closed", changed(nil, func(s *dispatch.WorkflowSnapshot) {
				s.Attempts[1].Current = false
			}), false},
			{"from a Dispatch that names no held work, whose pass stands", changed(nil, func(s *dispatch.WorkflowSnapshot) {
				s.Attempts[1].Report = &report.Receipt{Facts: report.Facts{Summary: "The converted merger finished its work."}}
			}), false},
		} {
			if taskMergerRuns(c.snap, pull) != c.holding {
				t.Errorf("a merger %s holds the notice %t, want %t", c.name, !c.holding, c.holding)
			}
		}
	})
	t.Run("a fix's launch is live while the daemon runs it and its own session holds its claim", func(t *testing.T) {
		ctx := t.Context()
		st := taskCustodyTestStore(t)
		holders := &outboxPublisher{}
		other, err := claim.AgentToken("legion", custodyTestIssue, claim.Agent("fix-other"))
		if err != nil {
			t.Fatal(err)
		}
		notices := unreadableHolder{holders, string(other)}
		take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "held", 1)
		if err != nil {
			t.Fatal(err)
		}
		source := dispatch.WorkflowAttempt{ID: "source", Report: &report.Receipt{Facts: report.Facts{Summary: "Reported the head", Commit: reloadFailureHead,
			PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: reloadFailurePull}}}}
		snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Attempts: []dispatch.WorkflowAttempt{source},
			FailureRounds: []dispatch.WorkflowFailureRound{{ID: "round"}}}
		want := map[string]bool{}
		// Each launch records session ses-<key> unless unbound; holder is the session Envoy names for the launch's claim.
		for i, fix := range []struct {
			key, holder, check         string
			unlaunched, unbound, ended bool
		}{
			{key: "held", holder: "ses-held"},
			{key: "unheld"},
			{key: "unbound", holder: "ses-earlier", unbound: true},
			{key: "shared", holder: "ses-earlier"},
			{key: "ended", holder: "ses-ended", ended: true},
			{key: "unlaunched", unlaunched: true},
			{key: "other", holder: "ses-other", check: "compile"},
		} {
			attempt := fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
			snapshot.Tasks = append(snapshot.Tasks, dispatch.WorkflowTaskSlot{ID: fix.key, Key: fix.key, Attempt: attempt})
			snapshot.CIFailures = append(snapshot.CIFailures, dispatch.WorkflowCIFailure{Source: source.ID, Fix: attempt, Round: "round",
				Repository: liveRepo, Head: reloadFailureHead, Check: cmp.Or(fix.check, reloadFailureCheck)})
			if fix.check == "" {
				want[attempt] = fix.key == "held"
			}
			if i == 0 {
				if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
					t.Fatal(err)
				}
			}
			if fix.unlaunched {
				continue
			}
			token, err := claim.AgentToken("legion", custodyTestIssue, claim.Agent("fix-"+fix.key))
			if err != nil {
				t.Fatal(err)
			}
			if fix.holder != "" {
				holders.holds(string(token), fix.holder)
			}
			launch, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: fix.key, Attempt: attempt, Launch: 1}, take.TeamRun, token)
			if err != nil {
				t.Fatal(err)
			}
			if !fix.unbound {
				if err := st.RecordTaskSession(ctx, launch, "ses-"+fix.key); err != nil {
					t.Fatal(err)
				}
			}
			if fix.ended {
				if err := st.EndUnstartedTaskLaunch(ctx, launch); err != nil {
					t.Fatal(err)
				}
			}
		}
		if live, err := taskLiveLaunches(ctx, st.Pool(), notices, snapshot, pull, reloadFailureCheck); err != nil || !maps.Equal(live, want) {
			t.Fatalf("the daemon reads its fixes' launches as live %v (%v), want %v", live, err, want)
		}
	})
}

// unreadableHolder answers as the publisher does, except that it cannot read the holder of one role.
type unreadableHolder struct {
	*outboxPublisher
	role string
}

func (h unreadableHolder) RoleHolder(ctx context.Context, role string) (notify.Holder, error) {
	if role == h.role {
		return notify.Holder{}, errors.New("the holder of this role cannot be read")
	}
	return h.outboxPublisher.RoleHolder(ctx, role)
}

func TestAnUnplacedFixOnAnotherPullDoesNotTakeTheCheckerNotice(t *testing.T) {
	t.Parallel()
	natsURL := workflowNATS(t)
	sessions := &idleWakeRig{t: t, natsURL: natsURL, listener: startIdleRigListener(t, natsURL, "ci-other-pull-"+randomSuffix(t))}
	pull := dispatch.WorkflowPull{Repository: liveRepo, Number: reloadFailurePull, Head: reloadFailureHead, State: "open"}
	other := dispatch.WorkflowPull{Repository: liveRepo, Number: reloadFailurePull + 1, Head: reloadFailureOtherHead, State: "open"}
	separately, together := true, false
	work := dispatch.WorkflowTask{ID: "work", Role: "implementer", Merges: &together}
	deliver := dispatch.WorkflowTask{ID: "deliver", Role: "tester", Attests: []string{"work"}, Merges: &separately}
	foreign := dispatch.WorkflowTask{ID: "foreign", Role: "implementer", Merges: &separately}
	source := checkFailureReport(foreign, "00000000-0000-4000-8000-000000000001", other)
	fix := dispatch.WorkflowAttempt{ID: "00000000-0000-4000-8000-000000000002", Task: foreign.ID,
		TaskKey: foreign.ID, Current: true, Definition: foreign}
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprintf("reverse plan order=%t", reverse), func(t *testing.T) {
			st := taskCustodyTestStore(t)
			runner := &outbox{pool: st.Pool(), records: record.NewStore(), notices: notify.New(sessions.listener.url, ""),
				now: time.Now, log: quietLogger(), project: "legion", dispatchProject: "LEGION"}
			w := &workflowRuntime{pool: st.Pool(), records: runner.records, bootStore: st, log: quietLogger(), outbox: runner}
			snapshot := checkFailureSnapshot(pull, reloadFailureCheck)
			runner.dispatch = nativeScopeSnapshotClient{snapshot: &snapshot}
			snapshot.PullRequests = append(snapshot.PullRequests, other)
			snapshot.Plan.Tasks = []dispatch.WorkflowTask{foreign, work, deliver}
			snapshot.Tasks = []dispatch.WorkflowTaskSlot{
				{ID: foreign.ID, Key: foreign.ID, Role: foreign.Role, Attempt: fix.ID},
				{ID: work.ID, Key: work.ID, Role: work.Role},
				{ID: deliver.ID, Key: deliver.ID, Role: deliver.Role},
			}
			if reverse {
				slices.Reverse(snapshot.Plan.Tasks)
				slices.Reverse(snapshot.Tasks)
			}
			snapshot.Attempts = []dispatch.WorkflowAttempt{source, fix}
			snapshot.FailureRounds = []dispatch.WorkflowFailureRound{{ID: "foreign-round"}}
			snapshot.CIFailures = []dispatch.WorkflowCIFailure{{Check: reloadFailureCheck, Repository: other.Repository,
				Head: other.Head, Round: "foreign-round", Source: source.ID, Fix: fix.ID}}
			session := "ci-foreign-" + randomSuffix(t)
			foreignClaim := recordCheckFailureTestLaunch(t, st, source, session)
			worker := sessions.startController(session, true)
			registerCheckFailureSession(t, sessions.listener, worker, string(foreignClaim))
			checker := checkFailureSession(t, sessions, "ci-deliver-"+randomSuffix(t), custodyTestIssue, "tester")
			t.Cleanup(func() {
				for _, recipient := range []*idleRigController{worker, checker} {
					recipient.silence()
					sessions.listener.freeClaims(recipient.session)
				}
			})

			if err := w.tellTaskCheckFailures(t.Context(), snapshot); err != nil {
				t.Fatal(err)
			}
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			message, _, _ := strings.Cut(workflow.CheckFailureMessage(snapshot.Issue, liveRepo, reloadFailurePull, reloadFailureCheck, reloadFailureHead), "\n")
			if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
				return worker.framesOf(message)+checker.framesOf(message) > 0
			}) {
				t.Fatalf("neither worker received the notice: checker=%q, other worker=%q", checker.summaries(), worker.summaries())
			}
			if delivered, foreign := checker.framesOf(message), worker.framesOf(message); delivered != 1 || foreign != 0 {
				t.Fatalf("the failure on pull %d reached its checker %d times and pull %d's worker %d times, want 1 and 0",
					pull.Number, delivered, other.Number, foreign)
			}
		})
	}
}

func TestTaskCheckFailureUsesTheLaunchThatOwnsTheFailure(t *testing.T) {
	t.Parallel()
	natsURL := workflowNATS(t)
	sessions := &idleWakeRig{t: t, natsURL: natsURL, listener: startIdleRigListener(t, natsURL, "ci-producer-"+randomSuffix(t))}
	pull := dispatch.WorkflowPull{Repository: liveRepo, Number: reloadFailurePull, Head: reloadFailureHead, State: "open"}
	for _, row := range []struct {
		name                    string
		legacy                  bool
		wantAuthor, wantChecker int
	}{
		{name: "legacy_author", legacy: true, wantAuthor: 1},
		{name: "merging_implementation_checker", wantChecker: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			notices := notify.New(sessions.listener.url, "")
			runner := &outbox{pool: st.Pool(), records: record.NewStore(), notices: notices,
				now: time.Now, log: quietLogger(), project: "legion", dispatchProject: "LEGION"}
			w := &workflowRuntime{pool: st.Pool(), records: runner.records, bootStore: st, log: quietLogger(), outbox: runner}
			snapshot := checkFailureSnapshot(pull, reloadFailureCheck)
			runner.dispatch = nativeScopeSnapshotClient{snapshot: &snapshot}
			author := dispatch.WorkflowTask{ID: "author", Role: "implementer", Merges: new(row.legacy)}
			checker := dispatch.WorkflowTask{ID: "checker", Role: "implementer", Attests: []string{author.ID}, Merges: new(!row.legacy)}
			authorType := "implementation"
			if row.legacy {
				authorType = ""
				author.Attests = []string{"earlier"}
				earlier := dispatch.WorkflowTask{ID: "earlier", Role: "implementer", Repository: pull.Repository, PullRequest: pull.Number + 1}
				snapshot.Plan.Tasks = append(snapshot.Plan.Tasks, earlier)
				snapshot.Tasks = append(snapshot.Tasks, dispatch.WorkflowTaskSlot{ID: earlier.ID, Key: earlier.ID, Role: earlier.Role})
			}
			launch := func(task dispatch.WorkflowTask, roleType string, reported bool) *idleRigController {
				session := "ci-" + task.ID + "-" + randomSuffix(t)
				id := fmt.Sprintf("00000000-0000-4000-8000-%012d", len(snapshot.Attempts)+1)
				attempt := checkFailureReport(task, id, pull)
				attempt.Current = true
				attempt.Launches = []dispatch.WorkflowLaunch{{Number: 1, Session: session, RoleType: roleType,
					Placement: &report.Placement{Repository: pull.Repository, PullRequest: pull.Number, Revision: pull.Head}}}
				if reported {
					attempt.Report.Issue, attempt.Report.Run = snapshot.Issue, id
					attempt.Report.Launch, attempt.Report.Session, attempt.Report.Status = 1, session, report.Accepted
				} else {
					attempt.Report = nil
				}
				snapshot.Plan.Tasks = append(snapshot.Plan.Tasks, task)
				snapshot.Tasks = append(snapshot.Tasks, dispatch.WorkflowTaskSlot{ID: task.ID, Key: task.ID, Role: task.Role, Attempt: id})
				snapshot.Attempts = append(snapshot.Attempts, attempt)
				token := recordCheckFailureTestLaunch(t, st, attempt, session)
				worker := sessions.startController(session, true)
				registerCheckFailureSession(t, sessions.listener, worker, string(token))
				return worker
			}
			reporter := launch(author, authorType, true)
			attester := launch(checker, "review", row.legacy)
			architect := checkFailureSession(t, sessions, "ci-architect-"+randomSuffix(t), snapshot.Issue, "architect")
			t.Cleanup(func() {
				for _, worker := range []*idleRigController{reporter, attester, architect} {
					worker.silence()
					sessions.listener.freeClaims(worker.session)
				}
			})
			for range 2 {
				if err := w.tellTaskCheckFailures(ctx, snapshot); err != nil {
					t.Fatal(err)
				}
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
			}
			message, _, _ := strings.Cut(workflow.CheckFailureMessage(snapshot.Issue, pull.Repository, pull.Number, reloadFailureCheck, pull.Head), "\n")
			for _, worker := range []*idleRigController{reporter, attester, architect} {
				marker := "CI notice observation " + randomSuffix(t)
				if err := notices.Send(ctx, notify.Message{Target: worker.session, SourceSession: dispatch.DaemonSession(runner.project),
					Text: marker, IdempotencyKey: marker, ConnectedOnly: true}); err != nil {
					t.Fatal(err)
				}
				testwait.WithinPolling(t, 8*time.Second, testwait.Poll, "the worker to receive its observation marker", func() bool {
					return worker.framesOf(marker) == 1
				})
			}
			if toAuthor, toChecker, toArchitect := reporter.framesOf(message), attester.framesOf(message), architect.framesOf(message); toAuthor != row.wantAuthor || toChecker != row.wantChecker || toArchitect != 0 {
				t.Fatalf("the failure reached author %d, checker %d, architect %d times, want %d, %d, 0",
					toAuthor, toChecker, toArchitect, row.wantAuthor, row.wantChecker)
			}
		})
	}
}

func TestAnUnreadableHolderDoesNotDelayOtherCheckFailures(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	pull := dispatch.WorkflowPull{Repository: liveRepo, Number: reloadFailurePull, Head: reloadFailureHead, State: "open"}
	task := dispatch.WorkflowTask{ID: "fix", Role: "implementer"}
	source := checkFailureReport(task, "00000000-0000-4000-8000-000000000001", pull)
	fix := dispatch.WorkflowAttempt{ID: "00000000-0000-4000-8000-000000000002", Task: task.ID,
		TaskKey: task.ID, Current: true, Definition: task}
	token := recordCheckFailureTestLaunch(t, st, fix, "session-fix")
	holders := &outboxPublisher{}
	holders.holds(string(token), "session-fix")
	runner := &outbox{pool: st.Pool(), records: record.NewStore(), notices: unreadableHolder{holders, string(token)},
		now: time.Now, log: quietLogger(), project: "legion", dispatchProject: "LEGION"}
	w := &workflowRuntime{pool: st.Pool(), records: runner.records, bootStore: st, log: quietLogger(), outbox: runner}
	snapshot := checkFailureSnapshot(pull, "a-build", "b-test")
	snapshot.Plan.Tasks = []dispatch.WorkflowTask{task}
	snapshot.Tasks = []dispatch.WorkflowTaskSlot{{ID: task.ID, Key: task.ID, Role: task.Role, Attempt: fix.ID}}
	snapshot.Attempts = []dispatch.WorkflowAttempt{source, fix}
	snapshot.FailureRounds = []dispatch.WorkflowFailureRound{{ID: "round"}}
	snapshot.CIFailures = []dispatch.WorkflowCIFailure{{Check: "a-build", Repository: liveRepo, Head: pull.Head,
		Round: "round", Source: source.ID, Fix: fix.ID}}
	runner.dispatch = nativeScopeSnapshotClient{snapshot: &snapshot}

	ctx := t.Context()
	err := w.tellTaskCheckFailures(ctx, snapshot)
	if err == nil || !strings.Contains(err.Error(), "the holder of this role cannot be read") {
		t.Fatalf("failed holder lookup should still be returned, got %v", err)
	}
	runner.notices = holders
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	sent := func() []string {
		var checks []string
		for _, published := range holders.publishes() {
			checks = append(checks, published.message)
		}
		return checks
	}
	first := workflow.CheckFailureMessage(snapshot.Issue, liveRepo, pull.Number, "a-build", pull.Head)
	second := workflow.CheckFailureMessage(snapshot.Issue, liveRepo, pull.Number, "b-test", pull.Head)
	if got := sent(); !slices.Equal(got, []string{second}) {
		t.Fatalf("before rechecking a-build after the unreadable lookup, sent %q, want only b-test", got)
	}
	if err := w.tellTaskCheckFailures(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := sent(); !slices.Equal(got, []string{second, first}) {
		t.Fatalf("after recovery, sent %q, want b-test followed by a-build exactly once each", got)
	}
}

func checkFailureSnapshot(pull dispatch.WorkflowPull, checks ...string) dispatch.WorkflowSnapshot {
	set := dispatch.WorkflowCheckSet{Repository: pull.Repository, Head: pull.Head, Current: true, Serial: 2}
	for _, check := range checks {
		set.Checks = append(set.Checks, dispatch.WorkflowCheck{ID: check, State: "no", Reason: "fail", CI: "failure", Cursor: 2})
	}
	return dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Open: true, Plan: &dispatch.WorkflowPlan{},
		PullRequests: []dispatch.WorkflowPull{pull}, Checks: []dispatch.WorkflowCheckSet{set}}
}

func checkFailureReport(task dispatch.WorkflowTask, id string, pull dispatch.WorkflowPull) dispatch.WorkflowAttempt {
	return dispatch.WorkflowAttempt{ID: id, Task: task.ID, TaskKey: task.ID, Definition: task,
		Report: &report.Receipt{Facts: report.Facts{Summary: "Reported " + task.ID, Commit: pull.Head,
			PullRequest: &report.ResultPullRequest{Repository: pull.Repository, Number: pull.Number}}}}
}

func recordCheckFailureTestLaunch(t *testing.T, st *store.Store, attempt dispatch.WorkflowAttempt, session string) claim.Token {
	t.Helper()
	ctx := t.Context()
	token, err := claim.AgentToken("legion", custodyTestIssue, claim.Agent(attempt.Task))
	if err != nil {
		t.Fatal(err)
	}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, attempt.TaskKey, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, attempt.ID); err != nil {
		t.Fatal(err)
	}
	launch, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: attempt.TaskKey, Attempt: attempt.ID, Launch: 1},
		take.TeamRun, token)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskSession(ctx, launch, session); err != nil {
		t.Fatal(err)
	}
	return token
}
