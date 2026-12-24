package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestIdleOfAClaimThatOwesNothingStillGetsABackstopOnItsReleaseForAnUndeliveredTaskOfItsEntry(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name                   string
		at                     phase.Phase
		role                   claim.Role
		served, rowEntry, task int64
		completed              bool
		noEntryTask            bool
		news                   *supervise.Delivery
		pullRequest            record.PullRequestState
		ask                    *record.MergeForward
		backstop               bool
		why                    string
	}{
		{name: "the control: it serves its row's entry and owes its phase", at: phase.Implementing, role: claim.RoleImplementer,
			served: 1, rowEntry: 1, backstop: true, why: "it owes its phase"},
		{name: "the second control: it took entry 1 and holds the task of entry 2, whose send failed before any turn",
			at: phase.Implementing, role: claim.RoleImplementer, served: 1, rowEntry: 2, task: 2, backstop: true,
			why: "its delivery waits for it to come back, and the backstop is the one wake that brings its pod back"},
		{name: "it is behind its entry and holds no task of it", at: phase.Implementing, role: claim.RoleImplementer,
			served: 1, rowEntry: 2, why: "admission's owed-entry repair sends it that entry's task, which wakes its pod"},
		{name: "it holds the task of its entry and its completion of that entry is recorded", at: phase.Implementing,
			role: claim.RoleImplementer, served: 1, rowEntry: 2, task: 2, completed: true,
			why: "its completion stands, so it owes nothing a wake could bring back"},
		{name: "the third control: it took entry 1, its row stands on entry 3, and it holds the task of entry 2, which a relaunch kept",
			at: phase.Implementing, role: claim.RoleImplementer, served: 1, rowEntry: 3, task: 2, backstop: true,
			why: "admission's owed-entry repair passes over a claim that holds a task it still works, so the backstop is the one wake that brings its pod back"},
		{name: "the fourth control: it took entry 1, its row stands on entry 3, and it holds a task of no entry of the issue's run and phase, a ready worker's resume task",
			at: phase.Implementing, role: claim.RoleImplementer, served: 1, rowEntry: 3, noEntryTask: true, backstop: true,
			why: "admission's owed-entry repair passes over a claim that holds a task it still works, of whatever entry, so the backstop is the one wake that brings its pod back"},
		{name: "it holds the task of an earlier entry and its completion of its row's entry is recorded", at: phase.Implementing,
			role: claim.RoleImplementer, served: 1, rowEntry: 3, task: 2, completed: true,
			why: "its completion of its row's entry stands, so it owes nothing a wake could bring back"},
		{name: "it holds the task of its entry and a merge forward holds it", at: phase.Testing, role: claim.RoleTester,
			served: 1, rowEntry: 2, task: 2, pullRequest: record.PullRequestOpen, ask: mergeForwardAskOf(claim.RoleImplementer, phase.Testing),
			why: "the merge forward told it to wait for the landed message, which wakes its pod"},
		{name: "the fifth control: a reviewer level with its row's entry, its approval of that entry recorded, holds an unconfirmed task of news alone of the issue's run and phase, whose send failed before any turn",
			at: phase.Reviewing, role: claim.RoleReviewer, served: 1, rowEntry: 1, completed: true,
			news: newsTask(phase.Reviewing, 1, false), backstop: true,
			why: "nothing sends that news again, so the backstop is the one wake that delivers it"},
		{name: "a reviewer level with its row's entry, its approval of that entry recorded, holds nothing",
			at: phase.Reviewing, role: claim.RoleReviewer, served: 1, rowEntry: 1, completed: true,
			why: "its approval stands and it holds nothing that waits for it to come back"},
		{name: "a reviewer level with its row's entry, its approval of that entry recorded, holds a task of news alone that a turn confirmed",
			at: phase.Reviewing, role: claim.RoleReviewer, served: 1, rowEntry: 1, completed: true,
			news: newsTask(phase.Reviewing, 1, true),
			why:  "a turn took that news, so nothing waits for it to come back"},
		{name: "a reviewer level with its row's entry, its approval of that entry recorded, holds an unconfirmed task of news alone of another run",
			at: phase.Reviewing, role: claim.RoleReviewer, served: 1, rowEntry: 1, completed: true,
			news: newsTask(phase.Reviewing, 2, false),
			why:  "a task of news alone of another run gets none"},
		{name: "a reviewer level with its row's entry, its approval of that entry recorded, holds an unconfirmed task of news alone of another phase",
			at: phase.Reviewing, role: claim.RoleReviewer, served: 1, rowEntry: 1, completed: true,
			news: newsTask(phase.Testing, 1, false),
			why:  "a task of news alone of another phase gets none"},
		{name: "a merger in merging whose pull request is merged", at: phase.Merging, role: claim.RoleMerger,
			served: 1, rowEntry: 1, pullRequest: record.PullRequestMerged, why: "the merge finished its merging"},
		{name: "the control: a merger in merging whose pull request is open", at: phase.Merging, role: claim.RoleMerger,
			served: 1, rowEntry: 1, pullRequest: record.PullRequestOpen, backstop: true, why: "it owes the merge"},
		{name: "the seventh control: the merger the daemon asked to merge forward in merging, its merge not landed", at: phase.Merging,
			role: claim.RoleMerger, served: 1, rowEntry: 1, pullRequest: record.PullRequestOpen, ask: mergeForwardAskOf(claim.RoleMerger, phase.Merging),
			backstop: true, why: "the merge forward is its own open work, so it owes the merge"},
		{name: "a merger held in merging by the implementer's ask made in reviewing, which has not landed", at: phase.Merging,
			role: claim.RoleMerger, served: 1, rowEntry: 1, pullRequest: record.PullRequestOpen, ask: mergeForwardAskOf(claim.RoleImplementer, phase.Reviewing),
			why: "the ask holds it to wait for the landed message, which wakes its pod"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newPauseRig(t)
			r.standAt(c.at)
			worker := r.claim(c.role, supervise.StateSuspended)
			worker.ServedEntry, worker.GivenEntry = c.served, c.served
			switch {
			case c.task != 0:
				worker.GivenEntry, worker.Pending = c.task, undeliveredTask(c.at, c.task)
			case c.noEntryTask:
				worker.Pending = undeliveredTask(c.at, 0)
			case c.news != nil:
				task := *c.news
				worker.Pending = &task
			}
			r.putClaim(worker)
			r.putPhaseRow(c.role, c.rowEntry, c.completed)
			if c.pullRequest != "" {
				r.putPullRequest(c.pullRequest, c.ask)
			}

			runner := &outbox{pool: r.pool, records: r.pauses.records, trees: r.st, project: "legion", backstop: time.Hour,
				now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			issue, err := runner.issue(r.ctx, pauseIssue)
			if err != nil {
				t.Fatalf("read %s as the teardown does: %v", pauseIssue, err)
			}
			if err := runner.armBackstops(r.ctx, issue); err != nil {
				t.Fatalf("arm the backstops of %s's release: %v", pauseIssue, err)
			}

			armed := r.count(`select count(*) from pod_wake_backstops where issue = $1 and role = $2 and not fired`, pauseIssue, string(c.role))
			want := 0
			if c.backstop {
				want = 1
			}
			if armed != want {
				t.Errorf("the release of %s armed %d open backstops for its %s, want %d: %s", pauseIssue, armed, c.role, want, c.why)
			}
		})
	}
}

func mergeForwardAskOf(role claim.Role, in phase.Phase) *record.MergeForward {
	return &record.MergeForward{Head: "c0de", Base: "main", Role: role, Phase: in, Why: record.ConflictRulesUnread,
		AskedAt: time.Now().UTC()}
}

func (r *pauseRig) putPullRequest(state record.PullRequestState, ask *record.MergeForward) {
	r.t.Helper()
	pr := record.PullRequest{State: state, Issue: pauseIssue, Repo: "acme/widgets", Number: 42, Branch: "legion/" + pauseIssue,
		HeadSHA: "c0de", Failing: []string{}, MergeForward: ask}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.pauses.records.PutPullRequest(r.ctx, tx, pr)
	}); err != nil {
		r.t.Fatalf("record the pull request of %s: %v", pauseIssue, err)
	}
}
