package admit

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const movedAtVersion = 20261111010031

const movedIssue = "LEGION-208"

// The record keeps when the daemon last saw an issue move (record.Issue.MovedAt), which is what a
// measure of a tree that has stopped is read from: each of the facts that means the issue's own
// record changed leaves the mark at that fact's own moment, and the daemon's own bookkeeping
// leaves it where it stands.
//
// This test is in internal/admit because it is the one package that can show every half. Nine
// of the eleven write sites are in internal/workflow — the resume of an answered root among
// them (workflow's ResumeAwaitedRoot), which only an admission pass reaches — and two are
// admission's own, the re-admission and the promotion of a root the line was holding; the
// boot's read of the Dispatch listing, which marks nothing of its own, is
// Admission.Reconcile's; admit imports workflow, so an Engine and an Admission stand side by
// side here exactly as the daemon runs them. internal/store, whose own migrateThrough helper would
// have served the last part, cannot: admit's own dependencies reach it, so a test in package store
// could not drive the listing at all. The last part therefore takes the column off a migrated pool
// and runs the change's own migration over the rows written without it, which is the same
// before-and-after the helper builds.
func TestTheRecordKeepsWhenAnIssueLastMoved(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)

	now := fixedNow
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
		Clock: func() time.Time { return now }}, nil, workflowtest.Core)
	admission := New(record.NewStore(), engine, 1, testProject, nil)
	admission.now = func() time.Time { return fixedNow }

	seedSlotted(t, pool, movedIssue, "U")
	stands := issue(t, pool, movedIssue)
	stands.Phase, stands.Status, stands.DispatchStatus, stands.LastDispatchSeq = phase.Testing, "testing", "in_progress", 1
	putIssue(t, pool, stands)
	recorded := movedAt(t, pool, movedIssue)
	if recorded.IsZero() {
		t.Fatalf("the record of %s carries no movement before any fact: the column is not null and every row is stamped when it is written", movedIssue)
	}

	base := recorded.Add(time.Minute).Truncate(time.Millisecond)
	at := func(minutes int) time.Time { return base.Add(time.Duration(minutes) * time.Minute) }
	assertMoved := func(what string, want time.Time) {
		t.Helper()
		if got := movedAt(t, pool, movedIssue); !got.Equal(want) {
			t.Fatalf("after %s the record says %s last moved at %s, want %s, the moment of that fact",
				what, movedIssue, got.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
		}
	}

	now = at(1)
	apply(t, pool, admission, "dispatch-event", intake.DispatchIssue{Key: movedIssue, Seq: 2, Type: "issue.updated",
		Status: "in_progress", Title: "a person renamed it", Rank: "U", HandedOver: true, ResolvedRepo: "acme/widgets"}, engine)
	assertMoved("a Dispatch event of the issue", at(1))

	now = at(2)
	applyMovement(t, pool, admission, engine, "github", "pull-request-opened", intake.PullRequestOpened{
		Repo: "acme/widgets", Number: 7, Branch: claim.IssueBranch(movedIssue), HeadSHA: "a1", UpdatedAt: at(2)})
	assertMoved("a GitHub event of its pull request", at(2))

	now = at(3)
	applyMovement(t, pool, admission, engine, "api", "tester-handoff", intake.HandoffComplete{Issue: movedIssue,
		Role: claim.RoleTester, Claim: roleToken(t, movedIssue, claim.RoleTester), Generation: 1, HandoffRecord: "handoff-test"})
	if got := issue(t, pool, movedIssue).Phase; got != phase.Testing {
		t.Fatalf("%s stands in %s after the tester's handoff, want testing still: the fact must record a handoff and move nothing else", movedIssue, got)
	}
	assertMoved("a recorded handoff", at(3))

	now = at(4)
	applyMovement(t, pool, admission, engine, "api", "backward-move", intake.BackwardMove{Issue: movedIssue,
		Requester: claim.RoleTester, To: phase.Implementing, Reason: "the tests need another round"})
	if got := issue(t, pool, movedIssue).Phase; got != phase.Implementing {
		t.Fatalf("%s stands in %s after the backward move, want implementing: the fact must be the phase change it is read as", movedIssue, got)
	}
	assertMoved("a phase change", at(4))

	now = at(99)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := workflow.StartOrOwe(ctx, tx, record.NewStore(), movedIssue, record.SuperviseRequest{Op: "start",
			Tree: movedIssue, Role: claim.RoleImplementer, Task: "Carry the work on.", Generation: 1,
			Phase: phase.Implementing, ResumeTask: true}, at(5)); err != nil {
			t.Fatalf("start the implementer of %s again: %v", movedIssue, err)
		}
	})
	assertMoved("a start", at(5))

	now = at(6)
	applyMovement(t, pool, admission, engine, "api", "implementer-handoff", intake.HandoffComplete{Issue: movedIssue,
		Role: claim.RoleImplementer, Claim: roleToken(t, movedIssue, claim.RoleImplementer), Generation: 1, Commit: "c1", HandoffRecord: "handoff-implement", Summary: "written"})
	if got := issue(t, pool, movedIssue).Phase; got != phase.Testing {
		t.Fatalf("%s stands in %s after the implementer's completion, want testing: the completion must be the one that ends a phase", movedIssue, got)
	}
	assertMoved("a completion", at(6))

	now = at(21)
	apply(t, pool, admission, "dispatch-redelivery", intake.DispatchIssue{Key: movedIssue, Seq: 2, Type: "issue.updated",
		Status: "in_progress", Title: "a person renamed it", Rank: "U", HandedOver: true, ResolvedRepo: "acme/widgets"}, engine)
	assertMoved("a Dispatch event the record had already applied", at(6))

	seedArchitectClaim(t, pool, movedIssue, true)
	records, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer records.Close()

	ahead := at(30)
	admission.now = func() time.Time { return ahead }
	now = at(23)
	reconcile(t, pool, admission, []dispatch.IssueSummary{{Key: movedIssue, Title: "renamed in the listing",
		Status: "testing", Rank: "U", HandedOver: true, ResolvedRepo: "acme/widgets", LastSeq: 2}})
	if got := issue(t, pool, movedIssue).Title; got != "renamed in the listing" {
		t.Fatalf("the boot listing left %s titled %q, want the listing's own title: the read must be one that records something", movedIssue, got)
	}
	assertMoved("the boot's read of the Dispatch listing, with the pass's clock ahead of the facts", at(6))

	if known, err := records.PutClaimActivity(ctx, awaitingArchitect(t, movedIssue), 1,
		claim.SessionActivity{At: ahead, BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"subagent"}}}); err != nil || !known {
		t.Fatalf("report the activity of the architect claim of %s = %t, %v", movedIssue, known, err)
	}
	assertMoved("a claim's session activity report carrying a time ahead of the record's", at(6))

	admission.now = func() time.Time { return fixedNow }

	now = at(24)
	running := issue(t, pool, movedIssue)
	apply(t, pool, admission, "dispatch-edit", intake.DispatchIssue{Key: movedIssue, Seq: 3, Type: "issue.updated",
		Status: running.Status, Title: "a person renamed it while it ran", Rank: "V", HandedOver: true,
		ResolvedRepo: "acme/widgets"}, engine)
	if got := issue(t, pool, movedIssue); got.Title != "a person renamed it while it ran" || got.Rank != "V" {
		t.Fatalf("the edit of %s left it titled %q at rank %q, want the event's own title and rank: the event must be one the record takes",
			movedIssue, got.Title, got.Rank)
	}
	assertMoved("a Dispatch event carrying the status the record already holds", at(24))

	now = at(25)
	echoed := issue(t, pool, movedIssue)
	apply(t, pool, admission, "own-status-write-echo", intake.DispatchIssue{Key: movedIssue, Seq: 4, Type: "issue.updated",
		Status: echoed.Status, Title: echoed.Title, Rank: echoed.Rank, HandedOver: true, ResolvedRepo: "acme/widgets",
		DaemonActor: true}, engine)
	if got := issue(t, pool, movedIssue).LastDispatchSeq; got != 4 {
		t.Fatalf("the daemon's own status write left %s at sequence %d, want 4: the event must be one the record takes, or this case proves nothing",
			movedIssue, got)
	}
	assertMoved("the daemon's own status write coming back as an event its own session authored", at(24))

	now = at(26)
	applyMovement(t, pool, admission, engine, "github", "pull-request-synchronize-redelivered",
		intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 7, Branch: claim.IssueBranch(movedIssue),
			HeadSHA: "a1", UpdatedAt: at(26)})
	inTx(t, pool, func(tx pgx.Tx) {
		pr, err := record.NewStore().PullRequestOnBranch(ctx, tx, movedIssue, claim.IssueBranch(movedIssue))
		if err != nil || pr == nil {
			t.Fatalf("read the pull request of %s = %+v, %v", movedIssue, pr, err)
		}
		if !pr.HeadUpdatedAt.Equal(at(26)) {
			t.Fatalf("the redelivered synchronize left the pull request of %s carrying GitHub's clock %s, want %s: the write must be one the record takes, or this case proves nothing",
				movedIssue, pr.HeadUpdatedAt.Format(time.RFC3339Nano), at(26).Format(time.RFC3339Nano))
		}
	})
	assertMoved("a pull request write that is news of nothing", at(24))

	now = at(27)
	applyMovement(t, pool, admission, engine, "github", "checks-settled",
		intake.PullRequestChecks{Repo: "acme/widgets", Number: 7, HeadSHA: "a1", Generation: 1, Snapshot: "settled-a1",
			CheckRuns: []record.AttemptRun{{Name: "unit", ID: 70}}, Failing: []string{}, Cancelled: []string{}})
	inTx(t, pool, func(tx pgx.Tx) {
		pr, err := record.NewStore().PullRequestOnBranch(ctx, tx, movedIssue, claim.IssueBranch(movedIssue))
		if err != nil || pr == nil {
			t.Fatalf("read the pull request of %s = %+v, %v", movedIssue, pr, err)
		}
		if pr.CheckedHead != "a1" || pr.Snapshot != "settled-a1" {
			t.Fatalf("the settlement left the pull request of %s checked at %q behind fence %q, want head a1 at settled-a1: the write must be one the record takes, or this case proves nothing",
				movedIssue, pr.CheckedHead, pr.Snapshot)
		}
	})
	assertMoved("a CI settlement the record takes", at(27))

	read := func(id string, base string, state record.MergeState) {
		t.Helper()
		applyMovement(t, pool, admission, engine, "github", id, intake.PullRequestMergeability{Repo: "acme/widgets",
			Number: 7, Base: base, HeadSHA: "a1", Mergeable: record.MergeabilityMergeable, MergeState: state})
	}
	recordedPR := func() record.PullRequest {
		t.Helper()
		var got record.PullRequest
		inTx(t, pool, func(tx pgx.Tx) {
			pr, err := record.NewStore().PullRequestOnBranch(ctx, tx, movedIssue, claim.IssueBranch(movedIssue))
			if err != nil || pr == nil {
				t.Fatalf("read the pull request of %s = %+v, %v", movedIssue, pr, err)
			}
			got = *pr
		})
		return got
	}
	now = at(28)
	read("merge-state-first", "main", record.MergeStateClean)
	assertMoved("GitHub's first merge-state read of the pull request", at(28))

	now = at(29)
	applyMovement(t, pool, admission, engine, "github", "base-push", intake.BasePush{Repo: "acme/widgets", Branch: "main", After: "b1"})
	if got := recordedPR().BaseMoved; got != "b1" {
		t.Fatalf("the base push left the pull request of %s with its base moved to %q, want b1: the push must be one the record takes, or the case below proves nothing", movedIssue, got)
	}
	assertMoved("a push onto the base branch", at(28))

	now = at(30)
	read("merge-state-after-base-push", "main", record.MergeStateClean)
	if got := recordedPR().BaseMoved; got != "" {
		t.Fatalf("the read after the base push left the pull request of %s with its base moved to %q, want none: the read must be one the record takes, or this case proves nothing", movedIssue, got)
	}
	assertMoved("a merge-state read that only clears the moved base", at(28))

	now = at(31)
	read("merge-state-blocked", "main", record.MergeStateBlocked)
	assertMoved("a merge-state read that changes GitHub's merge state alone", at(31))

	now = at(32)
	read("merge-state-retargeted", "release", record.MergeStateBlocked)
	if got := recordedPR().Base; got != "release" {
		t.Fatalf("the retargeted read left the pull request of %s on base %q, want release: the read must be one the record takes, or this case proves nothing", movedIssue, got)
	}
	assertMoved("a merge-state read that changes the base branch alone", at(32))

	now = at(33)
	applyMovement(t, pool, admission, engine, "github", "merge-state-confirmed", intake.PullRequestMergeability{Repo: "acme/widgets",
		Number: 7, Base: "release", HeadSHA: "a1", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked, ReadAt: at(33)})
	if got := recordedPR().StateReadAt; !got.Equal(at(33)) {
		t.Fatalf("the confirming read left the pull request of %s read at %s, want %s: the read must be one the record takes, or this case proves nothing",
			movedIssue, got.Format(time.RFC3339Nano), at(33).Format(time.RFC3339Nano))
	}
	assertMoved("a merge-state read that only confirms what is recorded, moving its read time", at(32))

	t.Run("the daemon marks the phases and the starts it writes itself", func(t *testing.T) {
		pool := migratedPool(t)
		const (
			waits      = "LEGION-210"
			promoted   = "LEGION-211"
			readmitted = "LEGION-212"
		)
		seedSlotted(t, pool, waits, "U")
		seedWaiting(t, pool, promoted, "V")
		seedArchitectClaim(t, pool, waits, true)
		seedHandBack(t, pool, waits, "ask-q", 5)
		putIssue(t, pool, record.Issue{Key: readmitted, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Project: testProject, Title: readmitted, Tree: readmitted,
			Phase: phase.Done, Generation: 1, Status: record.DoneStatus, DispatchStatus: record.DoneStatus,
			Rank: "W", HandedOver: true, LastDispatchSeq: 1})
		confirmNeverMerged(t, pool, readmitted)

		var engineNow, passNow time.Time
		engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
			Clock: func() time.Time { return engineNow }}, nil, workflowtest.Core)
		admission := New(record.NewStore(), engine, 2, testProject, nil)
		admission.now = func() time.Time { return passNow }

		base := settleMovements(t, pool, waits, promoted, readmitted).Add(time.Minute)
		at := func(minutes int) time.Time { return base.Add(time.Duration(minutes) * time.Minute) }
		marked := func(what, key string, want time.Time) {
			t.Helper()
			if got := movedAt(t, pool, key); !got.Equal(want) {
				t.Fatalf("after %s the record says %s last moved at %s, want %s, the moment of that write",
					what, key, got.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
			}
		}

		engineNow, passNow = at(1), at(2)
		tick(t, pool, admission, "pass-1")
		if got := issue(t, pool, waits); !got.AwaitingPerson() {
			t.Fatalf("%s stands at %s, want it waiting on a person: the wait is the write this case is about", waits, got.Phase)
		}
		marked("a root entered its wait on a person", waits, at(1))
		if got := issue(t, pool, promoted); got.Status != "in_progress" {
			t.Fatalf("%s stands at %s/%s, want the promotion that opens its tree and starts its architect",
				promoted, got.Phase, got.Status)
		}
		marked("the promotion of a root the line was holding", promoted, at(2))

		answerWait(t, pool, waits, record.AnsweredByAsk, "ask-q")
		engineNow = at(3)
		tick(t, pool, admission, "pass-2")
		if got := issue(t, pool, waits); got.Phase != phase.Admitted || got.Awaiting != nil {
			t.Fatalf("%s stands at %s holding %+v, want it admitted again with no wait: the resume is the write this case is about",
				waits, got.Phase, got.Awaiting)
		}
		marked("the resume of a root a person answered", waits, at(3))

		engineNow, passNow = at(4), at(5)
		apply(t, pool, admission, "readmit", intake.DispatchIssue{Key: readmitted, ResolvedRepo: "acme/widgets",
			Seq: 2, Type: "issue.updated", Status: "todo", Title: readmitted, Rank: "W", HandedOver: handed}, engine)
		if got := issue(t, pool, readmitted); got.Generation != 2 || got.Phase != phase.Admitted {
			t.Fatalf("%s stands at %s in generation %d, want admitted in generation 2: the fact must be the re-admission it is read as",
				readmitted, got.Phase, got.Generation)
		}
		for _, slot := range slots(t, pool) {
			if slot.Issue == readmitted {
				t.Fatalf("%s holds admission slot %d: the cap must keep it in the line, so that the mark it carries is the re-admission's own",
					readmitted, slot.Index)
			}
		}
		marked("a re-admission", readmitted, at(5))
	})

	t.Run("a failed claim moves no issue", func(t *testing.T) {
		pool := migratedPool(t)
		const issueKey = "LEGION-780"
		now := fixedNow
		engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
			Clock: func() time.Time { return now }}, nil, workflowtest.Core)
		admission := New(record.NewStore(), engine, 1, testProject, nil)
		admission.now = func() time.Time { return fixedNow }

		seedSlotted(t, pool, issueKey, "U")
		stands := issue(t, pool, issueKey)
		stands.Phase, stands.Status, stands.DispatchStatus, stands.LastDispatchSeq = phase.Implementing, "in_progress", "in_progress", 1
		putIssue(t, pool, stands)
		before := movedAt(t, pool, issueKey)
		if before.IsZero() {
			t.Fatalf("the record of %s carries no movement before the failure: every row is stamped when it is written", issueKey)
		}

		for i, name := range []string{"implementer-failed", "implementer-failed-again"} {
			now = before.Add(time.Duration(i+1) * time.Minute)
			applyMovement(t, pool, admission, engine, "api", name, intake.ClaimFailed{Issue: issueKey, Role: claim.RoleImplementer})
			if got := issue(t, pool, issueKey).Phase; got != phase.Implementing {
				t.Fatalf("%s stands in %s after report %d of its implementer's failed claim, want implementing: a failed claim holds nothing", issueKey, got, i+1)
			}
			if got := movedAt(t, pool, issueKey); !got.Equal(before) {
				t.Fatalf("after report %d of its worker's failed claim the record says %s last moved at %s, want %s still: a failure that holds nothing moves no tree",
					i+1, issueKey, got.Format(time.RFC3339Nano), before.Format(time.RFC3339Nano))
			}
		}
	})

	t.Run("the daemon's resend of a silent worker's task is no movement of its issue", func(t *testing.T) {
		pool := migratedPool(t)
		const issueKey = "LEGION-781"
		now := fixedNow
		engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
			Clock: func() time.Time { return now }}, nil, workflowtest.Core)
		admission := New(record.NewStore(), engine, 1, testProject, nil)
		admission.now = func() time.Time { return fixedNow }

		seedSlotted(t, pool, issueKey, "U")
		stands := issue(t, pool, issueKey)
		stands.Phase = phase.Implementing
		putIssue(t, pool, stands)
		token := putWorkerClaim(t, pool, issueKey, issueKey, claim.RoleImplementer, stands.Generation, supervise.StateReady, "")
		before := movedAt(t, pool, issueKey)
		if before.IsZero() {
			t.Fatalf("the record of %s carries no movement before the resend: every row is stamped when it is written", issueKey)
		}

		resent := before.Add(time.Minute)
		lastStep := resent.Add(-2 * time.Hour)
		steppedAt(t, pool, token, lastStep)
		now = resent
		applyMovement(t, pool, admission, engine, "supervise", "worker-silent-"+issueKey, intake.WorkerSilent{Issue: issueKey,
			Role: claim.RoleImplementer, Generation: stands.Generation, LastStep: lastStep, Bound: silenceBound})

		resume := resumeTaskOf(t, pool, engine, issueKey)
		var resend, told bool
		for _, row := range effects(t, pool) {
			switch payload := row.payload.(type) {
			case record.SuperviseRequest:
				resend = resend || (row.issue == issueKey && payload.Op == "start" && payload.Role == claim.RoleImplementer &&
					payload.Phase == phase.Implementing && payload.Task == resume)
			case record.Notice:
				told = told || (row.issue == issueKey && payload.Kind == "worker-silent")
			}
		}
		if !resend || !told {
			t.Fatalf("the silence of %s's implementer left the outbox %#v, with the resend of its task %t and the architect's worker-silent notice %t: the fact must be the repair this case reads, or it proves nothing",
				issueKey, effects(t, pool), resend, told)
		}
		if got := movedAt(t, pool, issueKey); !got.Equal(before) {
			t.Fatalf("after the daemon resent its task to %s's silent implementer the record says the issue last moved at %s, want %s still: the resend is the daemon re-asserting work the worker holds, and marking it would read the repair of a stopped tree as the tree moving",
				issueKey, got.Format(time.RFC3339Nano), before.Format(time.RFC3339Nano))
		}

		started := resent.Add(time.Minute)
		now = started
		if err := store.TransactScoped(ctx, testpg.ForProject(pool), "start the implementer again", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			fact := engine.OpenFact(ctx)
			s, err := engine.PromotedScope(fact, tx, issue(t, pool, issueKey), claim.RoleImplementer)
			if err != nil {
				return fmt.Errorf("read the scope of %s's implementer: %w", issueKey, err)
			}
			if _, err := engine.StartPromotedWorker(fact, tx, s, claim.RoleImplementer, false, nil); err != nil {
				return fmt.Errorf("start the implementer of %s again: %w", issueKey, err)
			}
			if err := engine.SettleFact(fact, tx); err != nil {
				return fmt.Errorf("settle the start of %s: %w", issueKey, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if got := movedAt(t, pool, issueKey); !got.Equal(started) {
			t.Fatalf("after an ordinary start of %s's implementer the record says the issue last moved at %s, want %s, the moment of that start: only the resend is no movement",
				issueKey, got.Format(time.RFC3339Nano), started.Format(time.RFC3339Nano))
		}
	})

	t.Run("an owed entry the minute sweep sends is no movement of its issue", func(t *testing.T) {
		pool := migratedPool(t)
		const issueKey = "LEGION-782"
		now := fixedNow
		engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
			Clock: func() time.Time { return now }}, nil, workflowtest.Core)
		admission := New(record.NewStore(), engine, 1, testProject, nil)
		admission.now = func() time.Time { return fixedNow }

		seedSlotted(t, pool, issueKey, "U")
		stands := issue(t, pool, issueKey)
		stands.Phase, stands.Status, stands.DispatchStatus, stands.LastDispatchSeq = phase.Testing, "testing", "testing", 1
		putIssue(t, pool, stands)
		before := movedAt(t, pool, issueKey)
		if before.IsZero() {
			t.Fatalf("the record of %s carries no movement before the transition: every row is stamped when it is written", issueKey)
		}

		transitioned := before.Add(time.Minute)
		now = transitioned
		applyMovement(t, pool, admission, engine, "api", "backward-move-"+issueKey, intake.BackwardMove{Issue: issueKey,
			Requester: claim.RoleTester, To: phase.Implementing, Reason: "the tests need another round"})
		entry, work := entryOf(t, pool, issueKey, claim.RoleImplementer)
		if got := issue(t, pool, issueKey).Phase; got != phase.Implementing || entry == 0 || work == "" {
			t.Fatalf("%s stands in %s with its implementer's row at entry %d naming %q, want implementing on a raised entry carrying its work: the fact must be the transition that creates the entry",
				issueKey, got, entry, work)
		}
		if got := movedAt(t, pool, issueKey); !got.Equal(transitioned) {
			t.Fatalf("after the transition that raised %s's implementer entry the record says the issue last moved at %s, want %s, the moment of that transition: the fact that creates an entry is the movement",
				issueKey, got.Format(time.RFC3339Nano), transitioned.Format(time.RFC3339Nano))
		}

		runStart(t, pool, issueKey)
		if starts := startsOf(t, pool, issueKey); len(starts) != 0 {
			t.Fatalf("the starts of %s = %+v, want none: the transition's start must be gone for the sweep to be the one that delivers the entry", issueKey, starts)
		}

		now = transitioned.Add(time.Minute)
		applyMovement(t, pool, admission, engine, "entry-sweep", "entry-sweep-"+issueKey, intake.EntrySweep{})
		var sent bool
		for _, row := range effects(t, pool) {
			if payload, ok := row.payload.(record.SuperviseRequest); ok {
				sent = sent || (row.issue == issueKey && payload.Op == "start" && payload.Role == claim.RoleImplementer &&
					payload.Entry == entry && payload.Task == work)
			}
		}
		if !sent {
			t.Fatalf("the sweep left the outbox %#v, want the start that sends %s's implementer the work of entry %d: the sweep must send the owed entry, or this case proves nothing",
				effects(t, pool), issueKey, entry)
		}
		if got := movedAt(t, pool, issueKey); !got.Equal(transitioned) {
			t.Fatalf("after the minute sweep sent %s's implementer the entry it was owed the record says the issue last moved at %s, want %s still: the send is the daemon re-asserting work the record already owes, and marking it would let the sweep reset a stuck tree's quiet time every minute",
				issueKey, got.Format(time.RFC3339Nano), transitioned.Format(time.RFC3339Nano))
		}
	})

	t.Run("the listener's settlement that decides nothing is no movement of its issue", func(t *testing.T) {
		pool := migratedPool(t)
		const issueKey = "LEGION-783"
		now := fixedNow
		engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
			Clock: func() time.Time { return now }}, nil, workflowtest.Core)
		admission := New(record.NewStore(), engine, 1, testProject, nil)
		admission.now = func() time.Time { return fixedNow }

		seedSlotted(t, pool, issueKey, "U")
		stands := issue(t, pool, issueKey)
		stands.Phase, stands.Status, stands.DispatchStatus, stands.LastDispatchSeq = phase.Testing, "testing", "testing", 1
		putIssue(t, pool, stands)
		pullRequest := func() record.PullRequest {
			t.Helper()
			var got record.PullRequest
			inTx(t, pool, func(tx pgx.Tx) {
				pr, err := record.NewStore().PullRequestOnBranch(ctx, tx, issueKey, claim.IssueBranch(issueKey))
				if err != nil || pr == nil {
					t.Fatalf("read the pull request of %s = %+v, %v", issueKey, pr, err)
				}
				got = *pr
			})
			return got
		}

		base := movedAt(t, pool, issueKey).Add(time.Minute)
		now = base
		applyMovement(t, pool, admission, engine, "github", "pull-request-opened-"+issueKey, intake.PullRequestOpened{
			Repo: "acme/widgets", Number: 8, Branch: claim.IssueBranch(issueKey), HeadSHA: "a1", UpdatedAt: base})
		now = base.Add(time.Minute)
		applyMovement(t, pool, admission, engine, "github", "pull-request-synchronized-"+issueKey, intake.PullRequestSynchronized{
			Repo: "acme/widgets", Number: 8, Branch: claim.IssueBranch(issueKey), Before: "a0", Sender: "legion-implementer[bot]",
			HeadSHA: "a2", UpdatedAt: base.Add(time.Minute)})
		if pr := pullRequest(); pr.HeadSHA != "a2" || pr.Run == nil {
			t.Fatalf("the synchronize left the pull request of %s at %s with a head run open %t, want a2 with one open: the settlements below are about a run that is open",
				issueKey, pr.HeadSHA, pr.Run != nil)
		}
		moved := movedAt(t, pool, issueKey)

		now = base.Add(time.Hour)
		settle := func(n int) {
			t.Helper()
			applyMovement(t, pool, admission, engine, "github", fmt.Sprintf("checks-%s-%d", issueKey, n), intake.PullRequestChecks{
				Repo: "acme/widgets", Number: 8, HeadSHA: "a1", Generation: 1, Snapshot: fmt.Sprintf("settled-a1-%d", n),
				CheckRuns: []record.AttemptRun{{Name: "unit", ID: int64(80 + n)}}, Failing: []string{}, Cancelled: []string{}})
		}
		settle(1)
		applyMovement(t, pool, admission, engine, "github", "checks-"+issueKey+"-1-redelivered", intake.PullRequestChecks{
			Repo: "acme/widgets", Number: 8, HeadSHA: "a1", Generation: 1, Snapshot: "settled-a1-1",
			CheckRuns: []record.AttemptRun{{Name: "unit", ID: 81}}, Failing: []string{}, Cancelled: []string{}})
		if got := movedAt(t, pool, issueKey); !got.Equal(moved) {
			t.Fatalf("after a settlement of %s that decides nothing, and its redelivery, the record says the issue last moved at %s, want %s still",
				issueKey, got.Format(time.RFC3339Nano), moved.Format(time.RFC3339Nano))
		}
		for n := 2; pullRequest().Run != nil; n++ {
			if n > 64 {
				t.Fatalf("the head run of %s is still open after %d settlements: the case needs the write that closes it", issueKey, n)
			}
			settle(n)
		}
		if pr := pullRequest(); pr.HeadSHA != "a2" || pr.CheckedHead == "a1" {
			t.Fatalf("the settlements left the pull request of %s at %s checked at %q, want a2 and no settlement of a1 standing: the write that closed the run must decide nothing",
				issueKey, pr.HeadSHA, pr.CheckedHead)
		}
		if got := movedAt(t, pool, issueKey); !got.Equal(moved) {
			t.Fatalf("after the settlement of %s that closed its head run and decided nothing the record says the issue last moved at %s, want %s still: the daemon recording a fence it read is no movement",
				issueKey, got.Format(time.RFC3339Nano), moved.Format(time.RFC3339Nano))
		}
	})

	t.Run("the boot's resume of a claim level with its entry is no movement of its issue", func(t *testing.T) {
		pool := migratedPool(t)
		const issueKey = "LEGION-784"
		now := fixedNow
		engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
			Clock: func() time.Time { return now }}, nil, workflowtest.Core)
		admission := New(record.NewStore(), engine, 1, testProject, nil)
		admission.now = func() time.Time { return fixedNow }

		seedSlotted(t, pool, issueKey, "U")
		stands := issue(t, pool, issueKey)
		stands.Phase, stands.Status, stands.DispatchStatus, stands.LastDispatchSeq = phase.Implementing, "in_progress", "in_progress", 1
		putIssue(t, pool, stands)
		putWorkerClaim(t, pool, issueKey, issueKey, claim.RoleImplementer, stands.Generation, supervise.StateSuspended,
			supervise.SuspendedByDaemon)
		before := movedAt(t, pool, issueKey)
		if before.IsZero() {
			t.Fatalf("the record of %s carries no movement before the boot: every row is stamped when it is written", issueKey)
		}

		now = before.Add(time.Minute)
		applyMovement(t, pool, admission, engine, "daemon", "boot:"+testProject+":1", intake.DaemonBooted{Boot: 1})

		resume := resumeTaskOf(t, pool, engine, issueKey)
		var resumed bool
		for _, row := range effects(t, pool) {
			if payload, ok := row.payload.(record.SuperviseRequest); ok {
				resumed = resumed || (row.issue == issueKey && payload.Op == "start" && payload.RuleResume &&
					payload.ResumeTask && payload.Entry == 0 && payload.Role == claim.RoleImplementer &&
					payload.Phase == phase.Implementing && payload.Task == resume)
			}
		}
		if !resumed {
			t.Fatalf("the boot left the outbox %#v, want the resume by rule that sends %s's suspended implementer its phase's resume task at no entry: the boot must take the level branch of the resume, or this case proves nothing",
				effects(t, pool), issueKey)
		}
		if got := movedAt(t, pool, issueKey); !got.Equal(before) {
			t.Fatalf("after the boot resumed %s's suspended implementer the record says the issue last moved at %s, want %s still: the resume is the daemon coming back and re-asserting work the worker holds, and marking it would reset every stopped tree's quiet time at every restart",
				issueKey, got.Format(time.RFC3339Nano), before.Format(time.RFC3339Nano))
		}
	})

	t.Run("the migration stamps every issue written before it", func(t *testing.T) {
		pool := migratedPool(t)
		if _, err := pool.Exec(ctx, "alter table issues drop column moved_at"); err != nil {
			t.Fatalf("take the column off the migrated pool: %v", err)
		}
		for _, key := range []string{"LEGION-301", "LEGION-302"} {
			inTx(t, pool, func(tx pgx.Tx) {
				if err := recordtest.WriteIssue(ctx, tx, record.NewStore(), record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: testProject, Title: key, Tree: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}); err != nil {
					t.Fatalf("write %s before the movement column: %v", key, err)
				}
			})
		}

		var minted time.Time
		inTx(t, pool, func(tx pgx.Tx) {
			if err := tx.QueryRow(ctx, "select now()").Scan(&minted); err != nil {
				t.Fatalf("read the migration transaction's own time: %v", err)
			}
			if _, err := tx.Exec(ctx, movedAtMigration(t)); err != nil {
				t.Fatalf("run the migration that adds the column: %v", err)
			}
		})

		for _, key := range []string{"LEGION-301", "LEGION-302"} {
			if got := movedAt(t, pool, key); !got.Equal(minted.UTC()) {
				t.Errorf("%s, written before the change, says it last moved at %s, want %s, the migration's own time: an issue the deploy finds must read as moving then, not earlier, or its tree reads as quiet for longer than the measure has run",
					key, got.Format(time.RFC3339Nano), minted.UTC().Format(time.RFC3339Nano))
			}
		}
	})
}

func movedAt(t *testing.T, pool *pgxpool.Pool, key string) time.Time {
	t.Helper()
	return issue(t, pool, key).MovedAt
}

func movedAtMigration(t *testing.T) string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if migration.Version == movedAtVersion {
			return migration.SQL
		}
	}
	t.Fatalf("the embedded migrations hold no version %d, the change that adds moved_at", movedAtVersion)
	return ""
}

func applyMovement(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler, source, eventID string, fact intake.Fact) {
	t.Helper()
	result, err := applyRankedFact(t, context.Background(), pool, source, eventID, fact, engine, admission)
	if err != nil {
		t.Fatalf("ApplyFact %s: %v", eventID, err)
	}
	if result.Refusal != nil {
		t.Fatalf("ApplyFact %s was refused %s: %s", eventID, result.Refusal.Code, result.Refusal.Message)
	}
}
