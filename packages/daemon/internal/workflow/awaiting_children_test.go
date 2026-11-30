package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The parent and the open child most of these tests stand up (dispatch://INFRA-3320 R9 to R12):
// LEGION-208, a root of its own at work on its open pull request #42, and LEGION-209, a Dispatch
// child of it that its architect filed and has not released, which is open (record.ChildOpen).
const (
	cwParent = "LEGION-208"
	cwChild  = "LEGION-209"
)

// cwAt is the test engine's clock (testEngine), which stamps every move these tests make.
var cwAt = time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)

// cwSeedParent records key as a root of its own standing in at, at generation 1, on its open pull
// request number at head, and answers the record. A parent held from a phase shows the status of
// the phase it was held from, as a hold leaves it.
func cwSeedParent(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, number int, change ...func(*record.Issue)) record.Issue {
	t.Helper()
	status := PhaseStatus(at)
	if status == "" {
		status = "todo"
	}
	issue := record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: key,
		Project: "LEGION", Title: "parent", Phase: at, Generation: 1, Status: status, Rank: "U", LastDispatchSeq: 1}
	for _, apply := range change {
		apply(&issue)
	}
	seedIssue(t, pool, issue)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: number,
		Branch: "legion/" + key, HeadSHA: "head", Failing: []string{}})
	return issue
}

// cwSeedWaiting records key already in awaiting_children, holding the start of start, and the
// moment of the wait, as the move leaves a parent.
func cwSeedWaiting(t *testing.T, pool *pgxpool.Pool, key string, start phase.Phase) record.Issue {
	t.Helper()
	waited := cwAt.Add(-time.Hour)
	return cwSeedParent(t, pool, key, phase.AwaitingChildren, 42, func(issue *record.Issue) {
		issue.Status = "in_progress"
		issue.ChildrenWait = &record.ChildrenWait{Start: start, Task: "Continue parent. Issue: " + key + ". Phase: " + string(start) + ".",
			Reason: "the tester completed testing, while these Dispatch children of " + key + " were open: " + cwChild + " (todo)", Since: waited}
		issue.ChildrenWaitedAt = &waited
	})
}

// cwTransition applies one transition of key on trigger toward target, with handoff the row the
// move carries and reason its words, as the handler that raises it would, inside a fact's own
// commit scope. The move names target by its first place on the issue's walk (Walk.PlaceOf), and
// names no place where target is "".
func cwTransition(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, trigger TriggerKind, target phase.Phase, handoff record.PhaseRow, reason string) {
	t.Helper()
	if err := store.Transact(engine.OpenFact(t.Context()), pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v", key, err)
		}
		pr, err := engine.store.PullRequest(ctx, tx, key)
		if err != nil {
			return err
		}
		s, err := firstScope(ctx, tx, engine, *issue)
		if err != nil {
			return err
		}
		var place record.TaskPlace
		if target != "" {
			if place, _ = s.walk.PlaceOf(target); place == (record.TaskPlace{}) {
				return fmt.Errorf("the walk of %s holds no place of %s", key, target)
			}
		}
		if err := engine.transition(ctx, tx, s, trigger, place, handoff, pr, reason); err != nil {
			return err
		}
		return engine.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("the %s transition of %s: %v", trigger, key, err)
	}
}

// cwPhaseEnded is every phase-ended message queued for key, oldest first.
func cwPhaseEnded(t *testing.T, pool *pgxpool.Pool, key string) []record.PhaseEnded {
	t.Helper()
	var ended []record.PhaseEnded
	for _, row := range issueOutboxOf(t, pool, key, string(record.OutboxKindPhaseEnded)) {
		var message record.PhaseEnded
		if err := json.Unmarshal(row.payload, &message); err != nil {
			t.Fatalf("decode phase-ended row %d: %v", row.id, err)
		}
		ended = append(ended, message)
	}
	return ended
}

// cwVerdict is the verdict a tester's completion carries for trigger, and "" for every other.
func cwVerdict(trigger TriggerKind) string {
	switch trigger {
	case TriggerTesterPassed:
		return "pass"
	case TriggerTesterFailed:
		return "fail"
	}
	return ""
}

// Every start of planning, implementing, testing, reviewing or accepting of a parent standing in
// one of those phases is held while a Dispatch child of it is open, whatever the move is — a
// completion, a review, or a worker's or the architect's move back — and the parent waits in
// awaiting_children holding that start, with no worker started and the one awaiting-children
// notice in place of the phase-finished the start would have sent. The rule holds step too, the
// phase of a role the deployment defines. Today's line has no step, so the table this test walks
// holds no row of it: TestAnOpenChildHoldsTheStartOfADeploymentStep and
// TestAParentAtADeploymentStepWaitsForAnOpenChild hold step on a plan that names such a role.
func TestAnOpenChildHoldsEveryPhaseStartFromPlanningThroughAccepting(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	held := map[phase.Phase]bool{}
	n := 0
	for _, row := range Table {
		if !record.OpenChildHolds(row.From) || !record.OpenChildHolds(row.To) {
			continue
		}
		n++
		key, child, number := fmt.Sprintf("LEGION-%d", 400+n), fmt.Sprintf("LEGION-%d", 700+n), 400+n
		held[row.From] = true
		t.Run(fmt.Sprintf("%s on %s to %s", row.From, row.Trigger, row.To), func(t *testing.T) {
			cwSeedParent(t, pool, key, row.From, number)
			seedMirrorChild(t, pool, child, "todo", key)
			handoff := record.PhaseRow{Issue: key, Role: phase.RoleFor(row.From), Summary: "the work of " + string(row.From), Verdict: cwVerdict(row.Trigger)}

			cwTransition(t, pool, engine, key, row.Trigger, row.To, handoff, "the words of the move")

			got := storedIssue(t, pool, key)
			if got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil || got.ChildrenWait.Start != row.To {
				t.Fatalf("%s after the move = phase %s, held start %+v; want awaiting_children holding the start of %s", key, got.Phase, got.ChildrenWait, row.To)
			}
			if !strings.Contains(got.ChildrenWait.Reason, child+" (todo)") {
				t.Fatalf("the held start's reason %q names no open child %s", got.ChildrenWait.Reason, child)
			}
			if starts := superviseRowsOf(t, pool, key, "start"); len(starts) != 0 {
				t.Fatalf("start rows = %+v, want none: no worker of a waiting parent starts", starts)
			}
			if kinds := noticeKinds(t, pool, key); len(kinds) != 1 || kinds[0] != AwaitingChildrenNoticeKind {
				t.Fatalf("notices = %v, want the one awaiting-children notice in place of the start's", kinds)
			}
		})
	}
	for _, at := range []phase.Phase{phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting} {
		if !held[at] {
			t.Errorf("no start out of %s was tried, want every phase the rule covers", at)
		}
	}
}

// The rule reaches no start outside it, open child or not: the issue's first phase, which the
// admission line holds instead; a role's move back from retro or merging, past the daemon's
// acceptance; the architect's sign-off into retro; and any start of an issue whose pull request
// has merged.
func TestAnOpenChildHoldsNoStartOutsideTheRule(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	for i, tc := range []struct {
		name    string
		from    phase.Phase
		trigger TriggerKind
		want    phase.Phase
		merged  bool
	}{
		{name: "the first phase", from: phase.Admitted, trigger: TriggerGateOpened, want: phase.Planning},
		{name: "the implementer's move back from retro", from: phase.Retro, trigger: TriggerBackward, want: phase.Implementing},
		{name: "the merger's move back from merging", from: phase.Merging, trigger: TriggerBackward, want: phase.Implementing},
		{name: "the architect's sign-off", from: phase.Accepting, trigger: TriggerSignOff, want: phase.Retro},
		{name: "a merged pull request", from: phase.Testing, trigger: TriggerTesterPassed, want: phase.Reviewing, merged: true},
	} {
		key, child, number := fmt.Sprintf("LEGION-%d", 500+i), fmt.Sprintf("LEGION-%d", 800+i), 500+i
		t.Run(tc.name, func(t *testing.T) {
			cwSeedParent(t, pool, key, tc.from, number)
			if tc.merged {
				seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: key, Repo: "sjawhar/legion", Number: number,
					Branch: "legion/" + key, HeadSHA: "head", MergeSHA: "merge", Failing: []string{}})
			}
			seedMirrorChild(t, pool, child, "todo", key)

			cwTransition(t, pool, engine, key, tc.trigger, tc.want, record.PhaseRow{Issue: key, Role: phase.RoleFor(tc.from), Verdict: cwVerdict(tc.trigger)}, "redo")

			if got := storedIssue(t, pool, key); got.Phase != tc.want || got.ChildrenWait != nil {
				t.Fatalf("%s after the move = phase %s, held start %+v; want %s and nothing held", key, got.Phase, got.ChildrenWait, tc.want)
			}
			if told := noticesOfKind(t, pool, key, AwaitingChildrenNoticeKind); len(told) != 0 {
				t.Fatalf("awaiting-children notices = %+v, want none outside the rule", told)
			}
		})
	}
}

// The notice that replaces the start's own names the parent, the start it holds, each open child
// with its Dispatch status, a child whose own blocked_by link names the parent above it, and what
// ends the wait, and carries what the notice it replaces carried: the worker's summary and the
// tester's verdict, or the words of a move back.
func TestTheAwaitingChildrenNoticeNamesTheWaitAndCarriesWhatItReplaces(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		from    phase.Phase
		trigger TriggerKind
		to      phase.Phase
		handoff record.PhaseRow
		reason  string
		carries []string
	}{
		{name: "a tester's pass", from: phase.Testing, trigger: TriggerTesterPassed, to: phase.Reviewing,
			handoff: record.PhaseRow{Role: claim.RoleTester, Summary: "every check passed", Verdict: "pass"},
			carries: []string{"holding the start of reviewing: the tester completed testing."}},
		{name: "a worker's move back", from: phase.Testing, trigger: TriggerBackward, to: phase.Implementing,
			handoff: record.PhaseRow{Role: claim.RoleTester}, reason: "the build is red",
			carries: []string{"holding the start of implementing: moved back to implementing by the tester: the build is red."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			cwSeedParent(t, pool, cwParent, tc.from, 42)
			mirrorChild(t, pool, cwChild, cwParent, "todo", 1, cwParent)
			seedMirrorChild(t, pool, "LEGION-210", "backlog", cwParent)
			tc.handoff.Issue = cwParent

			cwTransition(t, pool, testEngine(config.DesignGateRootIssues, nil), cwParent, tc.trigger, tc.to, tc.handoff, tc.reason)

			told := noticesOfKind(t, pool, cwParent, AwaitingChildrenNoticeKind)
			if len(told) != 1 {
				t.Fatalf("awaiting-children notices = %+v, want one", told)
			}
			notice := told[0]
			if notice.Role != claim.RoleArchitect || notice.Phase != tc.from || notice.Summary != tc.handoff.Summary || notice.Verdict != tc.handoff.Verdict {
				t.Fatalf("the notice = %+v, want it to the architect, of %s, carrying summary %q and verdict %q", notice, tc.from, tc.handoff.Summary, tc.handoff.Verdict)
			}
			for _, want := range append([]string{
				cwParent + " is in awaiting_children",
				"open child under it: " + cwChild + " (todo), LEGION-210 (backlog).",
				ChildCycleReason(cwChild, cwParent) + ".",
				"The wait ends when no child under " + cwParent + " is open",
				"goes back to the start it held by itself",
				"(" + waitingOnChildren + ")",
				"A child you released and a child you did not release leave by the same status write. " + record.EndChildRule,
			}, tc.carries...) {
				if !strings.Contains(notice.Reason, want) {
					t.Fatalf("the notice's reason %q does not say %q", notice.Reason, want)
				}
			}
			if got := noticesOfKind(t, pool, cwParent, "phase-finished"); len(got) != 0 {
				t.Fatalf("phase-finished notices = %+v, want none: the awaiting-children notice replaces it", got)
			}
		})
	}
}

// Each child whose own blocked_by link names an issue above it is named in a sentence of its own,
// ended by a full stop, in the children-first notice and in the awaiting_children notice alike:
// two such children are two sentences, never one run together.
func TestTheChildrenNoticesEndEachCycleSentenceWithAFullStop(t *testing.T) {
	t.Parallel()
	open := []record.OpenChild{{Key: cwChild, Status: "todo", Cycle: cwParent}, {Key: "LEGION-210", Status: "backlog"},
		{Key: "LEGION-211", Status: "todo", Cycle: cwParent}}
	want := " " + ChildCycleReason(cwChild, cwParent) + ". " + ChildCycleReason("LEGION-211", cwParent) + "."
	for name, reason := range map[string]string{
		"children-first": ChildrenFirstNotice(record.ChildWait{Parent: cwParent, Open: open}).Reason,
		"awaiting_children": awaitingChildrenNotice(cwParent, phase.Testing, childrenHold{Start: phase.Reviewing, Cause: "the tester completed testing", Open: open},
			todaysWalk().childrenReturn(phase.Reviewing)).Reason,
	} {
		if !strings.Contains(reason, want) {
			t.Errorf("the %s notice's reason %q does not say %q", name, reason, want)
		}
	}
}

// The children-first notice suggests no move of a child under another issue of the parent's tree,
// since an open child holds every phase start of the issue it stands under, so that issue would
// wait too (dispatch://INFRA-3320 R11, "so the texts stop suggesting it"): the one move it names
// takes a child out from under the parent to an issue outside its tree or to no parent, and it
// says the child goes never under another issue of this tree, with the reason.
func TestTheChildrenFirstNoticeNamesNoMoveUnderAnotherIssueOfTheTree(t *testing.T) {
	t.Parallel()
	reason := ChildrenFirstNotice(record.ChildWait{Parent: cwParent, Open: []record.OpenChild{{Key: cwChild, Status: "todo"}}}).Reason
	for _, want := range []string{
		"moved out from under " + cwParent + " to an issue outside its tree or to no parent;",
		"Move out from under " + cwParent + ", to no parent, only a child you have not released and that should not run now, and never under another issue of this tree: an open child holds every phase start of the issue it stands under.",
	} {
		if !strings.Contains(reason, want) {
			t.Errorf("the children-first notice's reason %q does not say %q", reason, want)
		}
	}
}

// The move writes what the return reads: the held start with the task the start would have given
// its worker, its reason and the moment the wait began; the moment of the move, which outlives the
// phase; and the status in_progress, written to Dispatch from the status the record held.
func TestTheMoveKeepsTheHeldStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cwSeedParent(t, pool, cwParent, phase.Implementing, 42)
	seedMirrorChild(t, pool, cwChild, "in_progress", cwParent)

	cwTransition(t, pool, testEngine(config.DesignGateRootIssues, nil), cwParent, TriggerImplementationReady, phase.Testing,
		record.PhaseRow{Issue: cwParent, Role: claim.RoleImplementer, HandoffCommit: "head", Summary: "implemented"}, "")

	got := storedIssue(t, pool, cwParent)
	wait := got.ChildrenWait
	if got.Phase != phase.AwaitingChildren || wait == nil || wait.Start != phase.Testing || !wait.Since.Equal(cwAt) {
		t.Fatalf("the parent = phase %s, held start %+v; want awaiting_children holding testing since %s", got.Phase, wait, cwAt)
	}
	if !strings.Contains(wait.Task, "Phase: testing.") || !strings.Contains(wait.Task, "Handoff commit: head.") {
		t.Fatalf("the held task = %q, want the testing task the start would have given", wait.Task)
	}
	if want := "the implementer completed implementing, while these Dispatch children of " + cwParent + " were open: " + cwChild + " (in_progress)"; wait.Reason != want {
		t.Fatalf("the held reason = %q, want %q", wait.Reason, want)
	}
	if got.ChildrenWaitedAt == nil || !got.ChildrenWaitedAt.Equal(cwAt) || got.Status != "in_progress" {
		t.Fatalf("the parent = waited at %v, status %s; want %s and in_progress", got.ChildrenWaitedAt, got.Status, cwAt)
	}
	// Implementing already shows in_progress, which the record holds, so no status is written.
	if writes := statusWrites(t, pool, cwParent); len(writes) != 0 {
		t.Fatalf("status writes = %+v, want none: the record already shows in_progress", writes)
	}
}

// A parent that leaves a phase showing another status is written in_progress (R11).
func TestTheMoveWritesInProgressOverAnotherStatus(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cwSeedParent(t, pool, cwParent, phase.Testing, 42)
	seedMirrorChild(t, pool, cwChild, "todo", cwParent)

	cwTransition(t, pool, testEngine(config.DesignGateRootIssues, nil), cwParent, TriggerTesterPassed, phase.Reviewing,
		record.PhaseRow{Issue: cwParent, Role: claim.RoleTester, Verdict: "pass"}, "")

	if want := []record.StatusWrite{record.OrdinaryStatusWrite("in_progress", "testing", "")}; !slices.Equal(statusWrites(t, pool, cwParent), want) {
		t.Fatalf("status writes = %+v, want %+v", statusWrites(t, pool, cwParent), want)
	}
}

// sameChildrenWait says whether a and b are one held start, its moment compared as an instant.
func sameChildrenWait(a, b *record.ChildrenWait) bool {
	return a != nil && b != nil && a.Start == b.Start && a.Task == b.Task && a.Reason == b.Reason && a.Since.Equal(b.Since)
}

// A second move of a parent already waiting writes nothing and sends nothing again: the admission
// pass reads every parent on every pass, and the architect was told once.
func TestASecondMoveOfAWaitingParentSendsNothingAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	cwSeedParent(t, pool, cwParent, phase.Testing, 42)
	seedMirrorChild(t, pool, cwChild, "todo", cwParent)
	cwTransition(t, pool, engine, cwParent, TriggerTesterPassed, phase.Reviewing, record.PhaseRow{Issue: cwParent, Role: claim.RoleTester, Verdict: "pass"}, "")
	first := storedIssue(t, pool, cwParent)
	rows := outboxRows(t, pool)

	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		s, err := firstScope(ctx, tx, engine, first)
		if err != nil {
			return err
		}
		return engine.awaitChildren(ctx, tx, s, childrenHold{Start: phase.Implementing, Task: "another task", Cause: "a later pass",
			Open: []record.OpenChild{{Key: cwChild, Status: "todo"}}, Ended: claim.RoleTester})
	}); err != nil {
		t.Fatalf("the second move: %v", err)
	}

	if got := outboxRows(t, pool); got != rows {
		t.Fatalf("outbox rows after the second move = %d, want the %d the first left", got, rows)
	}
	if told := noticesOfKind(t, pool, cwParent, AwaitingChildrenNoticeKind); len(told) != 1 {
		t.Fatalf("awaiting-children notices = %+v, want still one", told)
	}
	if again := storedIssue(t, pool, cwParent); !sameChildrenWait(again.ChildrenWait, first.ChildrenWait) {
		t.Fatalf("the held start after the second move = %+v, want the first's %+v", again.ChildrenWait, first.ChildrenWait)
	}
}

// The counts of a held move run as they run today (R10): a move back counts the implementer's pass
// and its pair, while no hook of the deployment fires, since no role of the parent has a phase to
// hear it; the same move with no child open fires the hook. A request for changes counts its
// round, and the cap's message names the parent as waiting on its children.
func TestAHeldMoveCountsAsTodayAndFiresNoHook(t *testing.T) {
	t.Parallel()
	hooked := New(record.NewStore(), Config{
		Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), ReviewRoundCap: 3, Linger: time.Hour, ProductionCheckRole: claim.RoleTester,
		ReviewAppLogin: testReviewApp, Repositories: testRepositories, Clock: func() time.Time { return cwAt },
		Hooks: []Hook{{Name: "back", On: HookEventWorkBack, Every: 1, Roles: []claim.Role{claim.RoleImplementer}, Prompt: "Read the failing check first."}},
	}, nil)
	for _, tc := range []struct {
		name  string
		child bool
		hooks int
	}{
		{name: "an open child", child: true},
		{name: "no open child", hooks: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			cwSeedParent(t, pool, cwParent, phase.Testing, 42)
			if tc.child {
				seedMirrorChild(t, pool, cwChild, "todo", cwParent)
			}

			cwTransition(t, pool, hooked, cwParent, TriggerTesterFailed, phase.Implementing, record.PhaseRow{Issue: cwParent, Role: claim.RoleTester, Verdict: "fail"}, "")

			implementer := phaseRowOf(t, pool, claim.RoleImplementer)
			if implementer.Pass != 1 || implementer.BackwardMoves["testing-implementing"] != 1 {
				t.Fatalf("the implementer's counts = pass %d, moves %v; want one pass and one testing-implementing", implementer.Pass, implementer.BackwardMoves)
			}
			if prompts := issueOutboxOf(t, pool, cwParent, string(record.OutboxKindHookPrompt)); len(prompts) != tc.hooks {
				t.Fatalf("hook prompts = %d, want %d", len(prompts), tc.hooks)
			}
		})
	}

	t.Run("a request for changes at the cap", func(t *testing.T) {
		pool := migratedPool(t)
		cwSeedParent(t, pool, cwParent, phase.Reviewing, 42)
		seedMirrorChild(t, pool, cwChild, "todo", cwParent)
		seedPhase(t, pool, record.PhaseRow{Issue: cwParent, Role: claim.RoleImplementer, Rounds: 2})

		cwTransition(t, pool, testEngine(config.DesignGateRootIssues, nil), cwParent, TriggerReviewRejected, "", record.PhaseRow{Issue: cwParent, Role: claim.RoleReviewer}, "rename the widget")

		if got := storedIssue(t, pool, cwParent); got.Phase != phase.AwaitingChildren {
			t.Fatalf("the parent = %s, want awaiting_children", got.Phase)
		}
		implementer := phaseRowOf(t, pool, claim.RoleImplementer)
		if implementer.Rounds != 3 {
			t.Fatalf("rounds = %d, want the request for changes counted", implementer.Rounds)
		}
		want := "Issue reached review_round_cap=3: 3 rounds counted, 0 conflict rounds not counted. " + cwParent +
			" waits on its open Dispatch children in awaiting_children, so no implementing round started: " + cwChild + " (todo)."
		if bodies := messageBodies(t, pool); len(bodies) != 1 || bodies[0] != want {
			t.Fatalf("messages = %q, want the cap's %q", bodies, want)
		}
		if told := noticesOfKind(t, pool, cwParent, "pr-blocked"); len(told) != 1 || told[0].Reason != want {
			t.Fatalf("pr-blocked notices = %+v, want one carrying %q", told, want)
		}
		if held := storedIssue(t, pool, cwParent).ChildrenWait; held == nil || !strings.Contains(held.Reason, "a review asked for changes: rename the widget") {
			t.Fatalf("the held start = %+v, want its reason to carry the review's words", held)
		}
	})
}

// The move cancels every open backstop of the parent's pod in its own transaction, through the
// engine's pod tables; an engine built without them moves the parent all the same and cancels
// nothing.
func TestTheMoveCancelsThePodsOpenBackstops(t *testing.T) {
	t.Parallel()
	openBackstops := func(t *testing.T, pool *pgxpool.Pool) int {
		t.Helper()
		var open int
		if err := pool.QueryRow(t.Context(), "select count(*) from pod_wake_backstops where issue = $1 and not fired", cwParent).Scan(&open); err != nil {
			t.Fatalf("count the open backstops: %v", err)
		}
		return open
	}
	back := intake.BackwardMove{Issue: cwParent, Requester: claim.RoleImplementer, To: phase.Planning, Reason: "the plan missed a case"}

	t.Run("with the pod tables", func(t *testing.T) {
		rig := newWakeRig(t)
		seedMirrorChild(t, rig.pool, cwChild, "todo", cwParent)
		armBackstop(t, rig.pool, wakeToken(t, claim.RoleImplementer), claim.RoleImplementer, wakeAt.Add(time.Hour))
		armBackstop(t, rig.pool, wakeToken(t, claim.RoleTester), claim.RoleTester, wakeAt.Add(2*time.Hour))

		rig.apply("back", back)

		if got := storedIssue(t, rig.pool, cwParent).Phase; got != phase.AwaitingChildren {
			t.Fatalf("the parent = %s, want awaiting_children", got)
		}
		if open := openBackstops(t, rig.pool); open != 0 {
			t.Fatalf("open backstops after the move = %d, want none", open)
		}
	})

	t.Run("without them", func(t *testing.T) {
		pool := migratedPool(t)
		cwSeedParent(t, pool, cwParent, phase.Implementing, 42)
		seedMirrorChild(t, pool, cwChild, "todo", cwParent)
		armBackstop(t, pool, wakeToken(t, claim.RoleImplementer), claim.RoleImplementer, wakeAt.Add(time.Hour))

		applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))("back", back)

		if got := storedIssue(t, pool, cwParent).Phase; got != phase.AwaitingChildren {
			t.Fatalf("the parent = %s, want awaiting_children", got)
		}
		if open := openBackstops(t, pool); open != 1 {
			t.Fatalf("open backstops after the move = %d, want the one armed: an engine with no pod tables cancels nothing", open)
		}
	})
}

// Facts that would move a phase start nothing while the parent waits (no row of the table leaves
// awaiting_children): a conflicting head moves nothing, and a merge is recorded on the pull
// request and leaves the held start for the return.
func TestFactsDuringTheWaitStartNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	waiting := cwSeedWaiting(t, pool, cwParent, phase.Testing)
	seedMirrorChild(t, pool, cwChild, "todo", cwParent)
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))

	apply("conflict", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: "head",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty})
	if got := storedIssue(t, pool, cwParent); got.Phase != phase.AwaitingChildren {
		t.Fatalf("the parent after a conflict = phase %s; want it waiting still", got.Phase)
	}

	apply("merged", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge"})
	got := storedIssue(t, pool, cwParent)
	if got.Phase != phase.AwaitingChildren || !sameChildrenWait(got.ChildrenWait, waiting.ChildrenWait) {
		t.Fatalf("the parent after the merge = phase %s, held start %+v; want it waiting still, the held start as it was",
			got.Phase, got.ChildrenWait)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		pr, err := record.NewStore().PullRequest(t.Context(), tx, cwParent)
		if err != nil || pr == nil {
			return fmt.Errorf("read the pull request of %s: %v", cwParent, err)
		}
		if pr.State != record.PullRequestMerged {
			t.Errorf("pull request #%d of %s = %s after the merge, want it recorded merged", pr.Number, cwParent, pr.State)
		}
		return nil
	})
	if starts := superviseRowsOf(t, pool, cwParent, "start"); len(starts) != 0 {
		t.Fatalf("start rows = %+v, want none", starts)
	}
	if ended := cwPhaseEnded(t, pool, cwParent); len(ended) != 0 {
		t.Fatalf("phase-ended messages = %+v, want none", ended)
	}
}

// Each release of a hold is a phase start (R9): the architect's retry, the operator's restart and
// a todo on a held root each move a parent with an open child to awaiting_children, holding the
// retried phase with the retry's reason, and start nobody; the todo's release writes in_progress
// over the todo Dispatch shows. An escalation stays as it is today.
func TestAReleaseOfAHoldWithAnOpenChildWaitsOnTheChildren(t *testing.T) {
	t.Parallel()
	heldFrom := func(from phase.Phase) func(*record.Issue) {
		return func(issue *record.Issue) {
			issue.Hold, issue.Status, issue.DispatchStatus, issue.LastDispatchSeq = &record.Hold{From: from}, PhaseStatus(from), PhaseStatus(from), 4
			issue.HandedOver = true
		}
	}
	for _, tc := range []struct {
		name   string
		at     phase.Phase
		change func(*record.Issue)
		fact   intake.Fact
		start  phase.Phase
		reason string
		status []record.StatusWrite
	}{
		{name: "the architect's retry", at: phase.Held, change: heldFrom(phase.Testing),
			fact:  intake.RetryOrEscalate{Issue: cwParent, Decision: intake.RetryDecision, Reason: "the runner is back"},
			start: phase.Testing, reason: "the runner is back",
			status: []record.StatusWrite{record.OrdinaryStatusWrite("in_progress", "testing", "")}},
		{name: "the operator's restart", at: phase.Reviewing, change: func(*record.Issue) {},
			fact:  intake.RestartPhase{Issue: cwParent, Role: claim.RoleReviewer},
			start: phase.Reviewing, reason: "the operator retried this phase's worker",
			status: []record.StatusWrite{record.OrdinaryStatusWrite("in_progress", "needs_review", "")}},
		{name: "a todo on a held root", at: phase.Held, change: heldFrom(phase.Implementing),
			fact: intake.DispatchIssue{Key: cwParent, ResolvedRepo: "sjawhar/legion", Seq: 5, Type: "issue.updated", Status: "todo",
				Title: "parent", Rank: "U", HandedOver: true},
			start: phase.Implementing, reason: releaseReason,
			status: []record.StatusWrite{record.OrdinaryStatusWrite("in_progress", "todo", "")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			cwSeedParent(t, pool, cwParent, tc.at, 42, tc.change)
			seedMirrorChild(t, pool, cwChild, "todo", cwParent)

			if result := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))("release", tc.fact); result.Refusal != nil {
				t.Fatalf("the release was refused: %+v", result.Refusal)
			}

			got := storedIssue(t, pool, cwParent)
			if got.Phase != phase.AwaitingChildren || got.Hold != nil || got.ChildrenWait == nil || got.ChildrenWait.Start != tc.start ||
				!strings.HasPrefix(got.ChildrenWait.Reason, tc.reason+", while these Dispatch children of "+cwParent+" were open: "+cwChild+" (todo)") {
				t.Fatalf("the parent = phase %s, hold %+v, held start %+v; want awaiting_children holding %s for %q", got.Phase, got.Hold, got.ChildrenWait, tc.start, tc.reason)
			}
			if !strings.Contains(got.ChildrenWait.Task, "Phase: "+string(tc.start)+".") || !strings.Contains(got.ChildrenWait.Task, "Reason: "+tc.reason+".") {
				t.Fatalf("the held task = %q, want the retry's task of %s", got.ChildrenWait.Task, tc.start)
			}
			if starts := superviseRowsOf(t, pool, cwParent, "start"); len(starts) != 0 {
				t.Fatalf("start rows = %+v, want none", starts)
			}
			if told := noticesOfKind(t, pool, cwParent, AwaitingChildrenNoticeKind); len(told) != 1 {
				t.Fatalf("awaiting-children notices = %+v, want one", told)
			}
			if got := statusWrites(t, pool, cwParent); !slices.Equal(got, tc.status) {
				t.Fatalf("status writes = %+v, want %+v", got, tc.status)
			}
		})
	}

	t.Run("an escalation", func(t *testing.T) {
		pool := migratedPool(t)
		cwSeedParent(t, pool, cwParent, phase.Held, 42, heldFrom(phase.Testing))
		seedMirrorChild(t, pool, cwChild, "todo", cwParent)

		applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))("escalate", intake.RetryOrEscalate{Issue: cwParent, Decision: intake.EscalateDecision, Reason: "a person must look"})

		if got := storedIssue(t, pool, cwParent); got.Phase != phase.Held || got.Hold == nil || got.Hold.Reason != record.HoldEscalated || got.ChildrenWait != nil {
			t.Fatalf("the parent = phase %s, hold %+v, held start %+v; want it held and escalated, as today", got.Phase, got.Hold, got.ChildrenWait)
		}
		if told := noticesOfKind(t, pool, cwParent, AwaitingChildrenNoticeKind); len(told) != 0 {
			t.Fatalf("awaiting-children notices = %+v, want none", told)
		}
	})
}

// cwBackAsTesting is what waitingRefusal says of where a parent holding the start of testing,
// reviewing or accepting (%[1]s, the start it holds) comes back once no child under it is open: as
// testing, and to the start it holds only where its pull request merged during the wait
// (ReturnFromChildren; dispatch://INFRA-3320 R12).
const cwBackAsTesting = "goes back to testing by itself, or to %[1]s, the start it holds, if its pull request merged during the wait"

// request_backward_move — the architect's and a worker's — and sign_off on a parent in
// awaiting_children are refused WAITING_ON_CHILDREN, naming the open children and the start the
// parent holds, and change nothing. A parent whose last open child has gone since the last pass is
// told that the next pass brings it back. The parent holds a start of reviewing, which comes back as
// testing, and both refusals say so. The architect's refusals end with its levers, the children:
// how to act on them, the sentence on a status not taken yet and the rules for ending a child
// (record.StatusNotTakenYet, record.EndChildRule), as every refusal over children still in the
// workflow does. A worker acts on no child, so its refusal ends by naming the architect that does
// and gives none of the architect's rules.
func TestABackwardMoveAndASignOffOfAWaitingParentAreRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	cwSeedWaiting(t, pool, cwParent, phase.Reviewing)
	seedMirrorChild(t, pool, cwChild, "in_progress", cwParent)
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	back := fmt.Sprintf(cwBackAsTesting, phase.Reviewing)
	architects := "Act on the children: release one that should run, or move one out from under " + cwParent + " to an issue outside its tree or to no parent. " +
		record.StatusNotTakenYet + " " + record.EndChildRule
	workers := "The architect of " + cwParent + " acts on its children; tell it what you found."

	for _, tc := range []struct {
		name   string
		fact   intake.Fact
		act    string
		ending string
	}{
		{name: "the architect's move back", fact: intake.BackwardMove{Issue: cwParent, Requester: claim.RoleArchitect, To: phase.Implementing, Reason: "redo it",
			By: claim.Token(treeRoleToken(t, cwParent, claim.RoleArchitect))}, act: "request_backward_move", ending: architects},
		{name: "a worker's move back", fact: intake.BackwardMove{Issue: cwParent, Requester: claim.RoleTester, To: phase.Implementing, Reason: "redo it"}, act: "request_backward_move", ending: workers},
		{name: "the sign-off", fact: intake.SignOff{Issue: cwParent, By: claim.Token(treeRoleToken(t, cwParent, claim.RoleArchitect))}, act: "sign_off", ending: architects},
	} {
		t.Run(tc.name, func(t *testing.T) {
			message := refusedWith(t, apply(tc.name, tc.fact), waitingOnChildren, cwChild+" (in_progress)")
			if want := cwParent + " waits in awaiting_children on these open Dispatch children of it: " + cwChild + " (in_progress). " +
				"It stands in no phase that " + tc.act + " acts on, so this " + tc.act + " changed nothing; once no child under it is open, " + cwParent + " " + back + ". " +
				tc.ending; message != want {
				t.Fatalf("the refusal = %q, want %q", message, want)
			}
		})
	}
	if got := storedIssue(t, pool, cwParent).Phase; got != phase.AwaitingChildren {
		t.Fatalf("the parent = %s, want it waiting still", got)
	}
	assertOutboxKinds(t, pool, []string{})

	mirrorChild(t, pool, cwChild, cwParent, "done", 2)
	refusedWith(t, apply("sign-off-after", intake.SignOff{Issue: cwParent, By: claim.Token(treeRoleToken(t, cwParent, claim.RoleArchitect))}), waitingOnChildren,
		"no Dispatch child of it is open now: at the next admission pass it "+back)
}

// A completion of a phase the wait stopped is refused while the parent waits and after it comes
// back: a role whose phase entry was raised before the parent's last move into awaiting_children
// reports work the wait ended, which the return starts again on an entry of its own; a completion
// of an entry raised after that move is recorded as a left phase's always is.
func TestACompletionOfAPhaseTheWaitStoppedIsRefused(t *testing.T) {
	t.Parallel()
	waited := cwAt.Add(-time.Hour)
	completion := intake.HandoffComplete{Generation: 1, Issue: cwParent, Role: claim.RoleTester, Claim: "test-claim", Verdict: "pass",
		Summary: "tested", HandoffRecord: "test-1", HandoffVersion: 1}
	for _, tc := range []struct {
		name    string
		at      phase.Phase
		raised  time.Time
		refused bool
	}{
		{name: "during the wait", at: phase.AwaitingChildren, raised: waited.Add(-time.Hour), refused: true},
		{name: "after the return, an entry from before the wait", at: phase.Implementing, raised: waited.Add(-time.Hour), refused: true},
		{name: "after the return, an entry from after the wait", at: phase.Implementing, raised: waited.Add(time.Minute)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			cwSeedParent(t, pool, cwParent, tc.at, 42, func(issue *record.Issue) {
				issue.Status, issue.ChildrenWaitedAt = "in_progress", &waited
				if tc.at == phase.AwaitingChildren {
					issue.ChildrenWait = &record.ChildrenWait{Start: phase.Testing, Task: "test it", Reason: "a child is open", Since: waited}
				}
			})
			seedPhase(t, pool, record.PhaseRow{Issue: cwParent, Role: claim.RoleTester, Claim: "test-claim", Entry: 1, EntryTask: "test it", EntryRaisedAt: tc.raised})
			if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
				state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ('test-claim', 'LEGION', $1, $1, 'tester', 1, '', '', 'working', 0, 0, 0, 0)`, cwParent); err != nil {
				t.Fatalf("seed the tester's claim: %v", err)
			}

			result := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))("late", completion)

			if refused := refusalCode(result) == "HANDOFF_NOT_CURRENT_PHASE"; refused != tc.refused {
				t.Fatalf("the late completion = %+v, want refused %t", result.Refusal, tc.refused)
			}
			row := phaseRowOf(t, pool, claim.RoleTester)
			if recorded := row.HandoffRecord == "test-1"; recorded == tc.refused {
				t.Fatalf("the tester's row = %+v, want its completion recorded %t", row, !tc.refused)
			}
		})
	}
}

// A start of one task's step is held by an open Dispatch child unless the entry of that step's own
// role is one a move out of retro or merging raised (samePhaseExempt, R9's exemption), whatever
// entry another task's role stands on. LEGION-208, at step under an open child, runs task a at the
// checker's step and holds task b at the linter's for a failed claim, each step its own agent's,
// and c, which needs both, waits: two steps of roles the deployment defines stand at the one phase
// step, so the issue's phase, and the first step that runs at it, are a's checker's. The
// architect's retry of b starts b's step again. Where the checker's phases row stands on an entry a
// move out of retro raised and the linter's on none, the child holds b's start: LEGION-208 waits in
// awaiting_children holding step, and no linter is started. Where the linter's row stands on such
// an entry and the checker's on none, R9 leaves b's start alone, and the linter is started again
// while the child is open.
//
// The fault it catches is the exemption read for the role of the issue's phase, not the role of the
// step of the starting task (its control: samePhaseExempt reading the role of the first step that
// runs at the phase of the issue it is handed, workerAt, as on the base, which reads a's checker
// for b's start and decides each row the other way).
func TestAChildHoldsTheStartOfTheStepOfItsOwnTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// accepted is the role whose phases row stands on an entry a move out of retro raised.
		accepted claim.Role
		held     bool
	}{
		{name: "another task's role stands on an entry out of retro", accepted: "checker", held: true},
		{name: "the task's own role stands on an entry out of retro", accepted: "linter"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := definingAgents(deploymentEngine())
			root := stepRoot(t, pool, phase.Step)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"checker"}, agents: []claim.Agent{"checker"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"linter"}, agents: []claim.Agent{"linter"}, state: record.TaskHeld, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			for task, role := range map[string]claim.Role{"a": "checker", "b": "linter"} {
				row := record.PhaseRow{Issue: root.Key, Role: role, Claim: agentClaim(t, root.Key, claim.Agent(role)), StepTask: task, StepPlace: 1, Entry: 1}
				if role == tc.accepted {
					row.EntryFrom = phase.Retro
				}
				seedPhase(t, pool, row)
			}
			mirrorChild(t, pool, cwChild, root.Key, "todo", 1)

			mustTake(t, "the architect's retry of b", applyFacts(t, pool, engine)("retry-b",
				intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Reason: "try b again"}))

			issue := issueOf(t, pool, engine, root.Key)
			starts := roleStartsOf(t, pool, root.Key, "linter")
			if tc.held {
				if issue.Phase != phase.AwaitingChildren || issue.ChildrenWait == nil || issue.ChildrenWait.Start != phase.Step || len(starts) != 0 {
					t.Fatalf("%s after the retry of b stands in %s holding %+v, with the linter's starts %+v; want awaiting_children holding step and no linter started",
						root.Key, issue.Phase, issue.ChildrenWait, starts)
				}
				return
			}
			if issue.Phase != phase.Step || issue.ChildrenWait != nil || len(starts) != 1 {
				t.Fatalf("%s after the retry of b stands in %s holding %+v, with the linter's starts %+v; want step and the linter started once",
					root.Key, issue.Phase, issue.ChildrenWait, starts)
			}
		})
	}
}

// The admission pass's stop of a parent for its open Dispatch children ends the step of the task
// that stands where the issue stands (standingScope), by the role of that task's step, whatever
// role another task holds at that phase. LEGION-208, at step under an open child, holds task a at
// the linter's step for a failed claim and runs task b at the checker's, each step its own agent's,
// and c, which needs both, waits: two steps of roles the deployment defines stand at the one phase
// step, and the first of them in task id order is a's held linter. The stop holds b's start of step
// with the task the checker's entry was raised with. Where the checker's start had reached it, the
// stop retires the checker's task of that entry under the checker's claim and tells the checker its
// phase ended; where that start was written and not delivered, the stop finishes it and tells no
// worker. Either way a's held linter is left as it stands, with no retirement, no phase-ended
// message and no held start.
//
// The fault it catches is a stop that names the role of the first step that runs at the issue's
// phase, not the role of the step of the task it holds (its control: StopForChildren reading its
// role through workerAt, as on the base, which retires the linter's claim and tells the linter for
// b's stop, and finds no undelivered start of the linter beside the checker's).
func TestTheStopForChildrenEndsTheStepOfTheTaskItHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// owed is whether the checker's start of step is written and not delivered.
		owed bool
	}{
		{name: "the checker's start reached it"},
		{name: "the checker's start was written and not delivered", owed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := definingAgents(deploymentEngine())
			root := stepRoot(t, pool, phase.Step)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"linter"}, agents: []claim.Agent{"linter"}, state: record.TaskHeld, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"checker"}, agents: []claim.Agent{"checker"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			for task, role := range map[string]claim.Role{"a": "linter", "b": "checker"} {
				seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: role, Claim: agentClaim(t, root.Key, claim.Agent(role)), StepTask: task, StepPlace: 1,
					Entry: 1, EntryTask: "Do " + task + "."})
			}
			checker := agentClaim(t, root.Key, "checker")
			if tc.owed {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return StartOrOwe(t.Context(), tx, record.NewStore(), root.Key, record.SuperviseRequest{Op: "start", Tree: root.Key, Role: "checker",
						Claim: checker, Generation: root.Generation, Phase: phase.Step, Task: "Do b.", Entry: 1, PlanTask: "b"}, stepClock)
				})
			}
			mirrorChild(t, pool, cwChild, root.Key, "todo", 1)

			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := engine.store.Issue(ctx, tx, root.Key)
				if err != nil {
					return err
				}
				owed, err := engine.store.OwedStarts(ctx, tx, "LEGION")
				if err != nil {
					return err
				}
				moved, err := engine.StopForChildren(ctx, tx, *issue, []record.OpenChild{{Key: cwChild, Status: "todo"}}, owed)
				if err == nil && !moved {
					return fmt.Errorf("the stop left %s in %s, want it moved to awaiting_children", root.Key, issue.Phase)
				}
				return err
			}); err != nil {
				t.Fatalf("the stop of %s for %s: %v", root.Key, cwChild, err)
			}

			if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.AwaitingChildren || issue.ChildrenWait == nil || issue.ChildrenWait.Start != phase.Step {
				t.Fatalf("%s after the stop stands in %s holding %+v, want awaiting_children holding step", root.Key, issue.Phase, issue.ChildrenWait)
			}
			tasks := tasksOf(t, pool, engine, root.Key)
			assertHeld(t, tasks, "a", stepPlace(1), "")
			if held := tasks["a"].HeldStart; held != (record.HeldStart{}) {
				t.Fatalf("task a after the stop holds the start %+v, want none: the stop is b's", held)
			}
			if held := tasks["b"].HeldStart; held.Start != phase.Step || held.Task != "Do b." {
				t.Fatalf("task b after the stop holds the start %+v, want step with the checker's entry task %q", held, "Do b.")
			}
			retired := superviseRowsOf(t, pool, root.Key, "retire_task")
			ended := cwPhaseEnded(t, pool, root.Key)
			if tc.owed {
				if len(retired) != 0 || len(ended) != 0 || len(roleStartsOf(t, pool, root.Key, "checker")) != 0 {
					t.Fatalf("the stop of an undelivered start retired %+v, told %+v and left the checker's starts %+v; want none of each",
						retired, ended, roleStartsOf(t, pool, root.Key, "checker"))
				}
				return
			}
			want := record.SuperviseRequest{Op: "retire_task", Tree: root.Key, Role: "checker", Claim: checker, Generation: root.Generation, Phase: phase.Step, Entry: 1}
			if len(retired) != 1 || retired[0] != want {
				t.Fatalf("the stop's retirements = %+v, want the one of the checker's entry under its claim, %+v", retired, want)
			}
			if len(ended) != 1 || ended[0].Role != "checker" || ended[0].Claim != checker {
				t.Fatalf("the stop's phase-ended messages = %+v, want the one to the checker under %s", ended, checker)
			}
		})
	}
}

// A parent whose tasks stand at two phases waits on an open Dispatch child holding the start of the
// one task the child holds, and stands in awaiting_children over that start, whatever phase its
// other task stands at (derivedStanding). LEGION-208 runs task a and task b each at its
// implementer's step, each step its own agent's, and c, which needs both, waits; a Dispatch child
// of LEGION-208 is open. b's implementation moves b on to its reviewer's step, whose start the child
// holds: LEGION-208 stands in awaiting_children holding reviewing, b at step 2 and a at step 1, and
// no reviewer is started. Once the child is done, the return starts b's reviewer, reviewer-2, at
// step 2, and LEGION-208 stands in implementing, where its tasks put it, a's phase coming first in
// today's order. A parent of one task waits over the phase its task stands at, as on the base
// (TestAReturnOnAWalkWithNoTesterStartsTheReviewer, TestAnOpenChildHoldsTheStartOfADeploymentStep).
//
// The fault it catches is a wait kept only where its start is the phase the tasks derive, the first
// of them in today's order (its control: derivedStanding comparing the held start with that phase,
// under which b's move writes LEGION-208 in implementing with the start it holds, which the issues
// table refuses, issues_children_wait_shape, so the move fails).
func TestAParentOfTwoTasksAtTwoPhasesWaitsHoldingTheStartOfOne(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := definingAgents(returnEngine())
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	mirrorChild(t, pool, cwChild, root.Key, "todo", 1)

	taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")

	waiting := issueOf(t, pool, engine, root.Key)
	if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil || waiting.ChildrenWait.Start != phase.Reviewing {
		t.Fatalf("%s after b's implementation stands in %s holding %+v, want awaiting_children holding reviewing", root.Key, waiting.Phase, waiting.ChildrenWait)
	}
	tasks := tasksOf(t, pool, engine, root.Key)
	assertRuns(t, tasks, "a", stepPlace(1))
	assertRuns(t, tasks, "b", stepPlace(2))
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 0 {
		t.Fatalf("the reviewer's starts during the wait = %+v, want none", starts)
	}

	returnsFromChildren(t, pool, engine, root.Key)

	back := issueOf(t, pool, engine, root.Key)
	if back.Phase != phase.Implementing || back.ChildrenWait != nil {
		t.Fatalf("%s after the return stands in %s holding %+v, want implementing, where its tasks stand, holding nothing", root.Key, back.Phase, back.ChildrenWait)
	}
	tasks = tasksOf(t, pool, engine, root.Key)
	assertRuns(t, tasks, "a", stepPlace(1))
	assertRuns(t, tasks, "b", stepPlace(2))
	starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)
	if len(starts) != 1 || starts[0].Claim != agentClaim(t, root.Key, "reviewer-2") || starts[0].Phase != phase.Reviewing {
		t.Fatalf("the reviewer's starts after the return = %+v, want one of reviewing, by b's reviewer-2", starts)
	}
}

// A move of one task writes the one Dispatch status of where its tasks put the issue, by the rule
// the issue's write keeps (tasksStanding, derivedStanding), so Dispatch is shown no status the
// issue never stood in. LEGION-208 runs task a, `implementer tester`, and task b, `implementer
// reviewer`, each at its implementer's step, each step its own agent's, and c, which needs both,
// waits. With a Dispatch child of LEGION-208 open, b's implementation moves b on to its reviewer's
// step, whose start the child holds: LEGION-208 waits in awaiting_children holding reviewing. The
// child is then done, and before the admission pass takes the parent back, a's implementation
// moves a on to its tester's step, whose start no open child holds now: LEGION-208 still waits
// over b's held start, and no status is written, since its in_progress stands. The twin, with no
// child: b's implementation leaves LEGION-208 in implementing, and a's moves it to testing, with
// the one status of testing.
//
// The fault it catches is a move that writes the status of the phase its tasks derive, the first
// of them in today's order, where the issue's write keeps the wait (its control: arrive writing
// the status of issuePhaseOfTasks over the moved walks, as before, under which a's move writes
// testing and then the issue's write writes in_progress).
func TestAMoveOfATaskWritesTheOneStatusWhereItsTasksPutTheIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		waits bool
		at    phase.Phase
		want  []record.StatusWrite
	}{
		{name: "the parent waits over another task's held start", waits: true, at: phase.AwaitingChildren},
		{name: "the twin: no child", at: phase.Testing, want: []record.StatusWrite{record.OrdinaryStatusWrite("testing", "in_progress", "")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := definingAgents(returnEngine())
			root := stepRoot(t, pool, phase.Implementing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			if tc.waits {
				mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
			}
			taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
			if tc.waits {
				if waiting := issueOf(t, pool, engine, root.Key); waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil || waiting.ChildrenWait.Start != phase.Reviewing {
					t.Fatalf("%s after b's implementation stands in %s holding %+v, want awaiting_children holding reviewing", root.Key, waiting.Phase, waiting.ChildrenWait)
				}
				mirrorChild(t, pool, cwChild, root.Key, "done", 2)
			}
			before := len(statusWrites(t, pool, root.Key))

			taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")

			assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2))
			if issue := issueOf(t, pool, engine, root.Key); issue.Phase != tc.at {
				t.Fatalf("%s after a's implementation stands in %s, want %s", root.Key, issue.Phase, tc.at)
			}
			if got := statusWrites(t, pool, root.Key)[before:]; !slices.Equal(got, tc.want) {
				t.Fatalf("the status writes of a's move = %+v, want %+v: one write of the status of where the tasks put %s, none where it stands", got, tc.want, root.Key)
			}
		})
	}
}

// planOf is a plan of tasks, each of which has the steps `implementer reviewer`.
func planOf(tasks ...record.PlanTask) *record.StoredPlan {
	stored := &record.StoredPlan{Tasks: tasks, Steps: map[string][]record.PlanStep{}}
	for _, task := range tasks {
		stored.Steps[task.Task] = []record.PlanStep{{Task: task.Task, Position: 1, Role: "implementer"}, {Task: task.Task, Position: 2, Role: "reviewer"}}
	}
	return stored
}

// The standing of a parent that waits on its open Dispatch children is awaiting_children over the
// start it holds wherever a running task stands at that start, and where none does it is where its
// tasks put it (derivedStanding). With task a at its implementer's step, task b at its reviewer's
// and c, which needs both, waiting, a wait holding reviewing, b's, or implementing, a's, stands in
// awaiting_children, and one holding testing, where no task stands, stands in implementing, where
// the tasks put the issue. A plan of one task reads as on the base: its task at its reviewer's step
// keeps a wait holding reviewing and not one holding implementing, and a held task keeps none.
//
// The fault it catches is a wait kept only where its start is the phase the tasks derive, the first
// of them in today's order (its control: derivedStanding comparing the start with that phase, under
// which the wait holding b's reviewing stands in implementing).
func TestAWaitOnChildrenStandsOverTheStartOfAnyRunningTask(t *testing.T) {
	t.Parallel()
	a := record.PlanTask{Task: "a", State: record.TaskRunning, Place: stepPlace(1)}
	b := record.PlanTask{Task: "b", State: record.TaskRunning, Place: stepPlace(2)}
	c := record.PlanTask{Task: "c", Needs: []string{"a", "b"}, State: record.TaskWaiting}
	alone := record.PlanTask{Task: "a", State: record.TaskRunning, Place: stepPlace(2)}
	held := record.PlanTask{Task: "a", State: record.TaskHeld, Place: stepPlace(2)}
	for _, tc := range []struct {
		name   string
		stored *record.StoredPlan
		start  phase.Phase
		want   phase.Phase
	}{
		{name: "two tasks, the start of the later one's phase", stored: planOf(a, b, c), start: phase.Reviewing, want: phase.AwaitingChildren},
		{name: "two tasks, the start of the earlier one's phase", stored: planOf(a, b, c), start: phase.Implementing, want: phase.AwaitingChildren},
		{name: "two tasks, the start of a phase no task stands at", stored: planOf(a, b, c), start: phase.Testing, want: phase.Implementing},
		{name: "one task, the start of its phase", stored: planOf(alone), start: phase.Reviewing, want: phase.AwaitingChildren},
		{name: "one task, the start of another phase", stored: planOf(alone), start: phase.Implementing, want: phase.Reviewing},
		{name: "one held task", stored: planOf(held), start: phase.Reviewing, want: phase.Held},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue := record.Issue{Key: cwParent, Phase: phase.AwaitingChildren, ChildrenWait: &record.ChildrenWait{Start: tc.start}}
			got, hold := derivedStanding(issue, walksOf(cwParent, tc.stored), false)
			if got != tc.want || (hold != nil) != (tc.want == phase.Held) {
				t.Fatalf("a wait holding %s stands in %s (hold %+v), want %s", tc.start, got, hold, tc.want)
			}
		})
	}
}

// Each task of a parent of several tasks stands where the start its own row holds puts it while the
// parent waits on its open Dispatch children (scopeStanding and derivedStanding over
// record.PlanTask.HeldStart, choice 1 of dispatch://INFRA-4113/comment/82e67897-28e7-44dd-aef4-a80881cf1cf5).
// With task a running at its reviewer's step and holding no start, and task b at its reviewer's
// step holding the start of reviewing, the copy read for b stands in awaiting_children and the copy
// read for a at reviewing, its own phase, though the issue's wait holds reviewing; and a write of the
// issue through either copy stands in awaiting_children. Where no task holds a start, the issue's
// wait is read alone, as for a plan of one task and a wait the release before wrote: each copy at
// the start it holds stands in awaiting_children.
//
// The fault it catches is a task's copy read from the issue's one wait while the tasks hold starts
// of their own (its control: heldStartOf answering record.ChildrenWait.Start whatever the plan
// holds, under which a's copy stands in awaiting_children, and a's reviewer's work is read as that
// of a parent in the wait).
func TestEachTaskOfAWaitingParentStandsAtTheStartItHolds(t *testing.T) {
	t.Parallel()
	reason := "the implementer completed implementing, while these Dispatch children of " + cwParent + " were open: " + cwChild + " (todo)"
	a := record.PlanTask{Task: "a", State: record.TaskRunning, Place: stepPlace(2)}
	b := record.PlanTask{Task: "b", State: record.TaskRunning, Place: stepPlace(2)}
	holding := b
	holding.HeldStart = record.HeldStart{Start: phase.Reviewing, Task: "Review b.", Reason: reason}
	issue := record.Issue{Key: cwParent, Phase: phase.AwaitingChildren, Generation: 1,
		ChildrenWait: &record.ChildrenWait{Start: phase.Reviewing, Task: "Review b.", Reason: reason, Since: cwAt, Children: []string{cwChild}}}
	for _, tc := range []struct {
		name   string
		stored *record.StoredPlan
		want   map[string]phase.Phase
	}{
		{name: "b holds its start", stored: planOf(a, holding), want: map[string]phase.Phase{"a": phase.Reviewing, "b": phase.AwaitingChildren}},
		{name: "no task holds a start", stored: planOf(a, b), want: map[string]phase.Phase{"a": phase.AwaitingChildren, "b": phase.AwaitingChildren}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, s := range scopesOn(issue, tc.stored) {
				if s.issue.Phase != tc.want[s.Task()] {
					t.Errorf("the copy of %s read for task %s stands in %s, want %s", cwParent, s.Task(), s.issue.Phase, tc.want[s.Task()])
				}
				if got, hold := derivedStanding(s.issue, walksOf(cwParent, tc.stored), false); got != phase.AwaitingChildren || hold != nil {
					t.Errorf("a write of %s through the copy read for task %s stands in %s (hold %+v), want awaiting_children", cwParent, s.Task(), got, hold)
				}
			}
		})
	}
}

// A parent of several tasks keeps the start that its open Dispatch children hold of each task on
// that task's own row (record.PlanTask.HeldStart), and the return out of awaiting_children sends
// each of them to its own task's agent (awaitChildren, ReturnFromChildren; choice 1 of
// dispatch://INFRA-4113/comment/82e67897-28e7-44dd-aef4-a80881cf1cf5). LEGION-208 runs task a and
// task b each at its implementer's step, each step its own agent's, and c, which needs both, waits;
// a Dispatch child of LEGION-208 is open. b's implementation moves b on to its reviewer's step,
// whose start the child holds, and then a's implementation moves a on to its own, whose start the
// child holds too, while LEGION-208 already waits. While the child is open no reviewer is started.
// Once the child is done, the return starts both reviewers, each once, at reviewing: a's on the
// claim of a's reviewer and b's on the claim of b's reviewer-2. Neither task holds a start after it,
// and LEGION-208 stands in reviewing, where both tasks stand, with no wait.
//
// The fault it catches is the issue's one wait holding the start of one task (its control,
// p4-children-two-starts.patch: the issue's wait alone, as before tasks held starts of their own,
// under which a's hold writes its start over b's and the return starts a's reviewer alone, so b's
// reviewer-2 never starts).
func TestEachTaskOfAParentGetsTheStartItsChildrenHeld(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := definingAgents(returnEngine())
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	mirrorChild(t, pool, cwChild, root.Key, "todo", 1)

	taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")

	waiting := issueOf(t, pool, engine, root.Key)
	if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil || waiting.ChildrenWait.Start != phase.Reviewing {
		t.Fatalf("%s after the implementations of b and a stands in %s holding %+v, want awaiting_children holding reviewing", root.Key, waiting.Phase, waiting.ChildrenWait)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 0 {
		t.Fatalf("the reviewer's starts while the child is open = %+v, want none", starts)
	}

	returnsFromChildren(t, pool, engine, root.Key)

	started := map[string]claim.Token{}
	for _, start := range roleStartsOf(t, pool, root.Key, claim.RoleReviewer) {
		if _, twice := started[start.PlanTask]; twice || start.Phase != phase.Reviewing {
			t.Fatalf("the reviewer's start %+v after the return is a second start of task %s or none of reviewing", start, start.PlanTask)
		}
		started[start.PlanTask] = start.Claim
	}
	want := map[string]claim.Token{"a": agentClaim(t, root.Key, "reviewer"), "b": agentClaim(t, root.Key, "reviewer-2")}
	if !maps.Equal(started, want) {
		t.Fatalf("the reviewer's starts after the return, by task = %v, want %v: each held start sent once, to the agent of its own task's step", started, want)
	}
	tasks := tasksOf(t, pool, engine, root.Key)
	for _, id := range []string{"a", "b"} {
		assertRuns(t, tasks, id, stepPlace(2))
		if held := tasks[id].HeldStart; held != (record.HeldStart{}) {
			t.Fatalf("task %s after the return holds the start %+v, want none: the return clears each start it sends", id, held)
		}
	}
	if back := issueOf(t, pool, engine, root.Key); back.Phase != phase.Reviewing || back.ChildrenWait != nil {
		t.Fatalf("%s after the return stands in %s holding %+v, want reviewing, where its tasks stand, holding nothing", root.Key, back.Phase, back.ChildrenWait)
	}
}

// The return out of awaiting_children starts no task that holds no start (ReturnFromChildren over
// record.PlanTask.HeldStart, choice 1 of
// dispatch://INFRA-4113/comment/82e67897-28e7-44dd-aef4-a80881cf1cf5). LEGION-208 runs task a and
// task b each at its implementer's step, each step its own agent's, and c, which needs both, waits;
// a Dispatch child of LEGION-208 is open. b's implementation moves b on to its reviewer's step, whose
// start the child holds, while a's implementer works on at a's step 1. Once the child is done, the
// return starts b's reviewer-2 alone: a's implementer is given no start beyond the ones it had, a
// stays running at its step 1, and LEGION-208 stands in implementing, a's phase coming first in
// today's order, with no wait.
//
// The fault it catches is a return that guesses the held starts from where each running task
// stands (its control, p4-children-no-guess.patch: the return starts every running task at its
// place, the architect's choice 2, under which a's implementer, already at work, is started again).
func TestTheReturnFromChildrenStartsNoTaskThatHoldsNoStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := definingAgents(returnEngine())
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
	startsOfA := func() int {
		t.Helper()
		n := 0
		for _, start := range roleStartsOf(t, pool, root.Key, claim.RoleImplementer) {
			if start.PlanTask == "a" {
				n++
			}
		}
		return n
	}

	taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
	if waiting := issueOf(t, pool, engine, root.Key); waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil || waiting.ChildrenWait.Start != phase.Reviewing {
		t.Fatalf("%s after b's implementation stands in %s holding %+v, want awaiting_children holding reviewing", root.Key, waiting.Phase, waiting.ChildrenWait)
	}
	before := startsOfA()

	returnsFromChildren(t, pool, engine, root.Key)

	if after := startsOfA(); after != before {
		t.Fatalf("the starts of a's implementer after the return = %d, want the %d it had: a held no start, and its implementer works on", after, before)
	}
	starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)
	if len(starts) != 1 || starts[0].PlanTask != "b" || starts[0].Claim != agentClaim(t, root.Key, "reviewer-2") {
		t.Fatalf("the reviewer's starts after the return = %+v, want one, b's, by b's reviewer-2", starts)
	}
	tasks := tasksOf(t, pool, engine, root.Key)
	assertRuns(t, tasks, "a", stepPlace(1))
	assertRuns(t, tasks, "b", stepPlace(2))
	for _, id := range []string{"a", "b"} {
		if held := tasks[id].HeldStart; held != (record.HeldStart{}) {
			t.Fatalf("task %s after the return holds the start %+v, want none", id, held)
		}
	}
	if back := issueOf(t, pool, engine, root.Key); back.Phase != phase.Implementing || back.ChildrenWait != nil {
		t.Fatalf("%s after the return stands in %s holding %+v, want implementing, where its tasks put it, holding nothing", root.Key, back.Phase, back.ChildrenWait)
	}
}

// The first step of a task that comes due while its parent waits on its open Dispatch children is
// held as every other start is (startReady over childrenHoldingStart, awaitChildren). LEGION-208
// runs task a, `implementer:a reviewer`, at its implementer's step, and a Dispatch child of
// LEGION-208 is open, so a's implementation holds the start of a's review and LEGION-208 waits in
// awaiting_children. A task whose first step then comes due is held too, its start kept on its own
// row, and no worker of it starts while the child is open:
//
//   - a later version adds f, which needs nothing;
//   - c, which runs at its one step and does not merge, is done at its implementation, and d, which
//     needs c, comes due.
//
// Once the child is done, the return starts that task's implementer once and a's reviewer once, no
// task holds a start, and LEGION-208 stands in implementing, where the new task runs, with no wait.
//
// The fault it catches is a first step out of a version or out of a task's done that reads no
// guard of the open children (its control: startReady reading no guard, under which the new
// task's implementer starts while the child is open and works its step while the parent waits).
func TestTheFirstStepOfATaskThatComesDueWhileItsParentWaitsIsHeld(t *testing.T) {
	t.Parallel()
	a := planTask{id: "a", steps: []string{"implementer:a", "reviewer"}, agents: []claim.Agent{"impl-a", "reviewer"},
		state: record.TaskRunning, place: stepPlace(1)}
	for _, tc := range []struct {
		name  string
		tasks []planTask
		task  string
		due   func(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue)
	}{
		{name: "a later version adds a task that needs nothing", task: "f",
			tasks: []planTask{a, {id: "z", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a"}, state: record.TaskWaiting}},
			due: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue) {
				mustTake(t, "version 2", applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
					keyed(t, "a", "", []string{"implementer:a", "reviewer"}), keyed(t, "f", "", []string{"implementer:f"}),
					keyed(t, "z", "", []string{"tester"}, "a", "f"))))
			}},
		{name: "a running task that does not merge passes its last step", task: "d",
			tasks: []planTask{a,
				{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, state: record.TaskRunning, place: stepPlace(1)},
				{id: "d", steps: []string{"implementer:d"}, agents: []claim.Agent{"impl-d"}, needs: []string{"c"}, state: record.TaskWaiting},
				{id: "z", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "d"}, state: record.TaskWaiting}},
			due: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue) {
				taskMoves(t, pool, engine, root.Key, "c", TriggerImplementationReady, "")
				if done := tasksOf(t, pool, engine, root.Key)["c"]; done.State != record.TaskDone {
					t.Fatalf("task c after its implementation is %s, want done: it does not merge, and its one step passed", done.State)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := definingAgents(returnEngine())
			root := stepRoot(t, pool, phase.Implementing)
			seedTasks(t, pool, root.Key, root.Generation, tc.tasks...)
			mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
			taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
			startsOfTask := func() []record.SuperviseRequest {
				t.Helper()
				var starts []record.SuperviseRequest
				for _, start := range roleStartsOf(t, pool, root.Key, claim.RoleImplementer) {
					if start.PlanTask == tc.task {
						starts = append(starts, start)
					}
				}
				return starts
			}

			tc.due(t, pool, engine, root)

			if starts := startsOfTask(); len(starts) != 0 {
				t.Fatalf("the implementer's starts of task %s while the child is open = %+v, want none: the child holds its first step", tc.task, starts)
			}
			tasks := tasksOf(t, pool, engine, root.Key)
			assertRuns(t, tasks, tc.task, stepPlace(1))
			if held := tasks[tc.task].HeldStart.Start; held != phase.Implementing {
				t.Fatalf("task %s while the child is open holds the start of %q, want implementing, its first step's", tc.task, held)
			}
			if waiting := issueOf(t, pool, engine, root.Key); waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil ||
				waiting.ChildrenWait.Start != phase.Reviewing {
				t.Fatalf("%s while the child is open stands in %s holding %+v, want awaiting_children holding reviewing, a's", root.Key, waiting.Phase, waiting.ChildrenWait)
			}

			returnsFromChildren(t, pool, engine, root.Key)

			if starts := startsOfTask(); len(starts) != 1 || starts[0].Phase != phase.Implementing {
				t.Fatalf("the implementer's starts of task %s after the return = %+v, want one, of implementing", tc.task, starts)
			}
			if reviews := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(reviews) != 1 || reviews[0].PlanTask != "a" {
				t.Fatalf("the reviewer's starts after the return = %+v, want one, a's", reviews)
			}
			tasks = tasksOf(t, pool, engine, root.Key)
			for _, id := range []string{"a", tc.task} {
				if held := tasks[id].HeldStart; held != (record.HeldStart{}) {
					t.Fatalf("task %s after the return holds the start %+v, want none", id, held)
				}
			}
			if back := issueOf(t, pool, engine, root.Key); back.Phase != phase.Implementing || back.ChildrenWait != nil {
				t.Fatalf("%s after the return stands in %s holding %+v, want implementing, where task %s runs, holding nothing",
					root.Key, back.Phase, back.ChildrenWait, tc.task)
			}
		})
	}
}

// The return out of awaiting_children writes Dispatch the status of the phase the parent's tasks
// put it in once they are back, once (ReturnFromChildren over tasksStanding), and never the status
// of the phase a task it sends goes back to where its tasks put the parent elsewhere. LEGION-208
// runs task b at its implementer's step and task a at a later step of its own, and c, which needs
// both, waits; a Dispatch child of LEGION-208 is open. b's implementation moves b on to its
// reviewer's step, whose start the child holds, so LEGION-208 waits in awaiting_children, which
// shows in_progress. Once the child is done, b's start goes back to reviewing and LEGION-208 stands
// where a puts it, a's phase coming first in today's order:
//
//   - a at its implementer's step: LEGION-208 stands in implementing, whose status, in_progress,
//     Dispatch shows already, so the return queues no status write;
//   - a at its tester's step: LEGION-208 stands in testing, and the return queues one status write,
//     testing.
//
// The fault it catches is a return that writes the status of the phase of the first task it sends
// and then the status of the phase its tasks put the parent in (its control,
// p4-children-one-status.patch: the status of b's reviewing first, as before, under which Dispatch
// is written needs_review and then the right status, two writes, the first one wrong).
func TestTheReturnFromChildrenWritesTheStatusOfWhereItsTasksStandOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		a      planTask
		stands phase.Phase
		writes []string
	}{
		{name: "a at its implementer's step", stands: phase.Implementing, writes: []string{},
			a: planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)}},
		{name: "a at its tester's step", stands: phase.Testing, writes: []string{"testing"},
			a: planTask{id: "a", steps: []string{"implementer", "tester", "reviewer"}, agents: []claim.Agent{"implementer", "tester", "reviewer"},
				state: record.TaskRunning, place: stepPlace(2)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := definingAgents(returnEngine())
			root := stepRoot(t, pool, phase.Implementing)
			seedTasks(t, pool, root.Key, root.Generation, tc.a,
				planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			mirrorChild(t, pool, cwChild, root.Key, "todo", 1)

			taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
			if waiting := issueOf(t, pool, engine, root.Key); waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil || waiting.ChildrenWait.Start != phase.Reviewing {
				t.Fatalf("%s after b's implementation stands in %s holding %+v, want awaiting_children holding reviewing", root.Key, waiting.Phase, waiting.ChildrenWait)
			}
			before := queuedStatuses(t, pool)

			returnsFromChildren(t, pool, engine, root.Key)

			if writes := queuedStatuses(t, pool)[len(before):]; !slices.Equal(writes, tc.writes) {
				t.Fatalf("the status writes the return queued for %s = %q, want %q: the status of %s, where its tasks put it, once and alone",
					root.Key, writes, tc.writes, tc.stands)
			}
			back := issueOf(t, pool, engine, root.Key)
			if back.Phase != tc.stands || back.Status != PhaseStatus(tc.stands) || back.ChildrenWait != nil {
				t.Fatalf("%s after the return stands in %s with status %q holding %+v, want %s with status %q, holding nothing",
					root.Key, back.Phase, back.Status, back.ChildrenWait, tc.stands, PhaseStatus(tc.stands))
			}
		})
	}
}
