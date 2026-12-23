package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	claimTree              = "LEGION-1"
	claimIssue             = "LEGION-2"
	claimTreeSession       = "ses-architect"
	claimTreeLeftSession   = "ses-architect-before"
	claimOtherLeftSession  = "ses-elsewhere-before"
	claimControllerSession = "ses-controller"
)

const (
	claimUnreadLine       = "outbox claim release left a claim Dispatch names no actor for"
	claimUnattributedLine = "outbox claim release left a claim the daemon cannot attribute to the issue's tree"
	claimGaveUpLine       = "outbox claim release gave up: the holder still holds the claim an hour after the row was written"
	claimRefusedLine      = "outbox claim release refused by Dispatch and dropped"
)

type claimReleaseDispatch struct {
	*outboxDispatch
	t         *testing.T
	mu        sync.Mutex
	shown     dispatch.Issue
	forbidden bool
	answer    func(n int) error
	released  []string
	statuses  []string
}

func (d *claimReleaseDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	shown := d.shown
	shown.Key = key
	return shown, nil
}

func (d *claimReleaseDispatch) ReleaseClaim(_ context.Context, key string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.forbidden {
		d.t.Errorf("Dispatch was sent the claim release of %s; this case must send none", key)
	}
	d.released = append(d.released, key)
	if d.answer == nil {
		return nil
	}
	return d.answer(len(d.released) - 1)
}

// SetStatusAtKeyed is this stand-in's own SetStatusAt too, for the same reason SetStatusAt is.
func (d *claimReleaseDispatch) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}

// SetStatusAt is the write the outbox's status row makes in this release (record.StatusWrite's
// fence). Without it the embedded stand-in's own SetStatusAt would take the write, and this
// stand-in's statusWrites would show none.
func (d *claimReleaseDispatch) SetStatusAt(_ context.Context, _ dispatch.Issue, status string) (dispatch.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.statuses = append(d.statuses, status)
	return dispatch.Issue{}, nil
}

// SetAcceptanceStatus is this stand-in's own SetStatusAt too, for the same reason SetStatusAt is.
func (d *claimReleaseDispatch) SetAcceptanceStatus(ctx context.Context, write dispatch.AcceptanceWrite) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, dispatch.Issue{Key: write.Issue, LastSeq: write.Sequence}, write.Status)
}

// SetStatusMarked is this stand-in's own SetStatusAt too, for the same reason SetStatusAt is.
func (d *claimReleaseDispatch) SetStatusMarked(ctx context.Context, issue dispatch.Issue, status, _ string, _ int) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}

func (d *claimReleaseDispatch) releases() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.released)
}

func (d *claimReleaseDispatch) statusWrites() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.statuses)
}

func answersInTurn(answers ...error) func(int) error {
	return func(n int) error {
		if n < len(answers) {
			return answers[n]
		}
		return nil
	}
}

func claimConflict(code string) error {
	return &dispatch.Error{Status: http.StatusConflict, Code: code, Message: "the issue is claimed"}
}

func sessionClaim(id string) *dispatch.Claim { return &dispatch.Claim{Kind: "session", ID: id} }

type claimReleaseRig struct {
	t      *testing.T
	pool   *store.Pool
	runner *outbox
	client *claimReleaseDispatch
	clock  *heldClock
	logs   *syncBuffer
	row    int64
}

func newClaimReleaseRig(t *testing.T, shown dispatch.Issue, forbidden bool, answer func(int) error) *claimReleaseRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	logs := &syncBuffer{}
	client := &claimReleaseDispatch{outboxDispatch: &outboxDispatch{}, t: t, shown: shown, forbidden: forbidden, answer: answer}
	rig := &claimReleaseRig{t: t, pool: pool, client: client, clock: microClock(), logs: logs}
	rig.runner = &outbox{pool: pool, dispatchProject: "LEGION", project: "LEGION", records: records, dispatch: client,
		log: slog.New(slog.NewJSONHandler(logs, nil)), now: rig.clock.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: rig.clock.Now}
	putOutboxIssue(t, pool, records, claimReleaseRoot())
	seedSessionClaim(t, pool, "architect-claim", "LEGION", claimTree, claimTree, claimTreeSession)
	seedSessionClaim(t, pool, "other-tree-claim", "LEGION", "LEGION-9", "LEGION-9", "ses-elsewhere")
	seedControllerClaim(t, pool, "LEGION", claimControllerSession)
	holdSessionName(t, pool, "LEGION", claimTreeLeftSession, "architect-claim")
	holdSessionName(t, pool, "LEGION", claimOtherLeftSession, "other-tree-claim")
	return rig
}

func (r *claimReleaseRig) records(issue record.Issue) {
	r.t.Helper()
	putOutboxIssue(r.t, r.pool, record.NewStore(), issue)
}

func openTreeUnderOperator(t *testing.T, pool *store.Pool) {
	t.Helper()
	token, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatalf("the project token of LEGION: %v", err)
	}
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		_, err := record.NewStore().OpenTreeLifecycle(ctx, tx, token, claimTree, treelifecycle.AuthorityOperator)
		return err
	}); err != nil {
		t.Fatalf("open %s under the operator: %v", claimTree, err)
	}
}

func (r *claimReleaseRig) due(age time.Duration) {
	r.t.Helper()
	r.dueRow(age, record.ClaimRelease{})
}

func (r *claimReleaseRig) dueRow(age time.Duration, payload record.ClaimRelease) {
	r.t.Helper()
	at := r.clock.Now().Add(-age)
	row := mustOutboxRow(r.t, claimIssue, payload, at)
	row.CreatedAt = at
	enqueueOutbox(r.t, r.pool, record.NewStore(), row)
	if err := r.pool.QueryRow(context.Background(), "select id from outbox order by id desc limit 1").Scan(&r.row); err != nil {
		r.t.Fatalf("read back the release row's id: %v", err)
	}
}

func (r *claimReleaseRig) claimLeft() *record.ClaimLeft {
	r.t.Helper()
	var left *record.ClaimLeft
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := record.NewStore().Issue(ctx, tx, claimIssue)
		if issue != nil {
			left = issue.ClaimLeft
		}
		return err
	}); err != nil {
		r.t.Fatalf("read the record of %s: %v", claimIssue, err)
	}
	return left
}

func (r *claimReleaseRig) wantClaimLeft(reason record.ClaimLeftReason, holder string) {
	r.t.Helper()
	left := r.claimLeft()
	if reason == "" {
		if left != nil {
			r.t.Fatalf("the record of %s names claimLeft %+v, want none", claimIssue, *left)
		}
		return
	}
	if left == nil {
		r.t.Fatalf("the record of %s names no claimLeft, want %s with holder %q", claimIssue, reason, holder)
	}
	if left.Reason != reason || left.Holder != holder {
		r.t.Fatalf("the record of %s names claimLeft %s with holder %q, want %s with holder %q", claimIssue, left.Reason, left.Holder, reason, holder)
	}
	if now := r.clock.Now(); left.At.Before(now.Add(-time.Second)) || left.At.After(now.Add(time.Second)) {
		r.t.Fatalf("the record of %s names claimLeft at %s, want the executor's clock, %s", claimIssue, left.At, now)
	}
}

func (r *claimReleaseRig) run() {
	r.t.Helper()
	if err := r.runner.RunOnce(context.Background()); err != nil {
		r.t.Fatalf("drain the outbox: %v", err)
	}
}

func (r *claimReleaseRig) left() int { return outboxRowsOf(r.t, r.pool, claimIssue) }

func executorLoggedOnce(t *testing.T, logs *syncBuffer, text string) map[string]any {
	t.Helper()
	var named map[string]any
	for _, line := range []string{claimUnreadLine, claimUnattributedLine, claimGaveUpLine, claimRefusedLine} {
		got := loggedLines(t, logs.String(), line)
		want := 0
		if line == text {
			want = 1
		}
		if len(got) != want {
			t.Fatalf("logged %q %d times, want %d: %s", line, len(got), want, logs.String())
		}
		if want == 1 {
			named = got[0]
		}
	}
	return named
}

func claimReleaseRoot() record.Issue {
	return record.Issue{Key: claimTree, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: claimTree, Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
}

func parkedIssue() record.Issue {
	parent := claimTree
	return record.Issue{Key: claimIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: claimTree, Parent: &parent, Title: "Child", Phase: phase.Planning,
		Generation: 1, Status: "backlog"}
}

func seedSessionClaim(t *testing.T, pool *store.Pool, token, project, tree, issue, session string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation,
		session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $4, 'architect', 1, $5, '', 'working', 0, 0, 0, 0)`,
		token, project, tree, issue, session); err != nil {
		t.Fatalf("record the claim of %s in %s: %v", session, tree, err)
	}
	holdSessionName(t, pool, project, session, token)
}

func seedControllerClaim(t *testing.T, pool *store.Pool, project, session string) {
	t.Helper()
	token, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatalf("the project token of %s: %v", project, err)
	}
	controller := string(claim.ControllerToken(token))
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation,
		session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, '', '', 'controller', 1, $3, '', 'working', 0, 0, 0, 0)`,
		controller, project, session); err != nil {
		t.Fatalf("record the controller claim of %s in %s: %v", session, project, err)
	}
	holdSessionName(t, pool, project, session, controller)
}

func holdSessionName(t *testing.T, pool *store.Pool, project, session, token string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `insert into claim_sessions (project, kind, name, claim)
		values ($1, 'session', $2, $3) on conflict do nothing`, project, session, token); err != nil {
		t.Fatalf("hold %s for %s: %v", session, token, err)
	}
}

// TestReleaseClaimRow is the claim release executor (outbox.releaseClaim) over the real store:
// which holders the daemon takes a claim from, which of its own records let it, what it makes of
// Dispatch's answers, and that an issue's release row waiting on its holder holds nothing else of
// that issue back.
func TestReleaseClaimRow(t *testing.T) {
	t.Parallel()
	t.Run("holders", testReleaseClaimHolders)
	t.Run("the record", testReleaseClaimRecord)
	t.Run("answers", testReleaseClaimAnswers)
	t.Run("its own lane", testReleaseClaimLane)
}

func testReleaseClaimHolders(t *testing.T) {
	for _, tc := range []struct {
		name     string
		shown    dispatch.Issue
		released bool
		logged   string
		holder   string
		left     record.ClaimLeftReason
	}{
		{name: "a session of the issue's own tree", shown: dispatch.Issue{Claim: sessionClaim(claimTreeSession)}, released: true},
		{name: "a session the issue's own tree left behind", shown: dispatch.Issue{Claim: sessionClaim(claimTreeLeftSession)}, released: true},
		{name: "a person", shown: dispatch.Issue{Claim: &dispatch.Claim{Kind: "user", ID: "alice"}},
			holder: "user:alice", left: record.ClaimLeftPerson},
		{name: "the daemon's own session", shown: dispatch.Issue{Claim: sessionClaim(dispatch.DaemonSession(claimIssue))},
			holder: "session:" + dispatch.DaemonSession(claimIssue), left: record.ClaimLeftDaemon},
		{name: "a session of another tree", shown: dispatch.Issue{Claim: sessionClaim("ses-elsewhere")},
			holder: "session:ses-elsewhere", left: record.ClaimLeftOtherTree},
		{name: "a session a claim of another tree left behind", shown: dispatch.Issue{Claim: sessionClaim(claimOtherLeftSession)},
			holder: "session:" + claimOtherLeftSession, left: record.ClaimLeftOtherTree},
		{name: "the project controller's session", shown: dispatch.Issue{Claim: sessionClaim(claimControllerSession)},
			holder: "session:" + claimControllerSession, left: record.ClaimLeftController},
		{name: "a holder no claim_sessions row holds", shown: dispatch.Issue{Claim: sessionClaim("ses-stranger")},
			logged: claimUnattributedLine, holder: "session:ses-stranger", left: record.ClaimLeftUnattributed},
		{name: "a claim Dispatch names no actor for", shown: dispatch.Issue{ClaimUnread: true}, logged: claimUnreadLine,
			left: record.ClaimLeftUnread},
		{name: "no claim at all", shown: dispatch.Issue{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shown := tc.shown
			shown.Status = "backlog"
			rig := newClaimReleaseRig(t, shown, !tc.released, nil)
			rig.records(parkedIssue())
			rig.due(0)
			rig.run()

			want := []string{}
			if tc.released {
				want = append(want, claimIssue)
			}
			if got := rig.client.releases(); !slices.Equal(got, want) {
				t.Fatalf("claim releases = %v, want %v", got, want)
			}
			if left := rig.left(); left != 0 {
				t.Fatalf("rows left = %d, want the release row ended", left)
			}
			rig.wantClaimLeft(tc.left, tc.holder)
			line := executorLoggedOnce(t, rig.logs, tc.logged)
			if line == nil {
				return
			}
			if line["issue"] != claimIssue {
				t.Fatalf("%q names issue %v, want %s", tc.logged, line["issue"], claimIssue)
			}
			if tc.holder != "" && line["holder"] != tc.holder {
				t.Fatalf("%q names holder %v, want %s", tc.logged, line["holder"], tc.holder)
			}
			if tc.logged == claimUnreadLine && line["row"] != float64(rig.row) {
				t.Fatalf("%q names row %v, want %d", tc.logged, line["row"], rig.row)
			}
		})
	}
}

func testReleaseClaimRecord(t *testing.T) {
	live := parkedIssue()
	live.Status, live.Phase = "in_progress", phase.Implementing
	readmitted := parkedIssue()
	readmitted.Status, readmitted.Phase, readmitted.Generation = "todo", phase.Admitted, 2
	parked := parkedIssue()
	for _, tc := range []struct {
		name          string
		recorded      *record.Issue
		operatorHolds bool
		left          record.ClaimLeftReason
	}{
		{name: "the daemon records the issue live in the workflow", recorded: &live, left: record.ClaimLeftIssueRuns},
		{name: "its tree runs again at a later generation", recorded: &readmitted, left: record.ClaimLeftIssueRuns},
		{name: "the operator holds the stopped issue's tree", recorded: &parked, operatorHolds: true, left: record.ClaimLeftOperatorTree},
		{name: "the daemon records nothing for the issue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newClaimReleaseRig(t, dispatch.Issue{Status: "backlog", Claim: sessionClaim(claimTreeSession)}, true, nil)
			if tc.recorded != nil {
				rig.records(*tc.recorded)
			}
			if tc.operatorHolds {
				openTreeUnderOperator(t, rig.pool)
			}
			rig.due(0)
			rig.run()

			if got := rig.client.releases(); len(got) != 0 {
				t.Fatalf("claim releases = %v, want none", got)
			}
			if left := rig.left(); left != 0 {
				t.Fatalf("rows left = %d, want the release row ended", left)
			}
			holder := ""
			if tc.left != "" {
				holder = "session:" + claimTreeSession
			}
			rig.wantClaimLeft(tc.left, holder)
			executorLoggedOnce(t, rig.logs, "")
		})
	}
}

type claimReleaseShape struct {
	name    string
	payload record.ClaimRelease
	holder  string
}

var claimReleaseShapes = []claimReleaseShape{
	{name: "the row of a move out of the workflow", payload: record.ClaimRelease{}, holder: claimTreeSession},
	{name: "the row of a session left behind", payload: record.ClaimRelease{Session: claimTreeLeftSession}, holder: claimTreeLeftSession},
}

func testReleaseClaimAnswers(t *testing.T) {
	const capped = fault.BackoffMost
	for _, shape := range claimReleaseShapes {
		for _, tc := range []struct {
			name        string
			age         time.Duration
			answers     []error
			attempts    int
			between     time.Duration
			deletes     int
			settled     string
			logged      string
			namesHolder bool
			refusal     map[string]any
			left        record.ClaimLeftReason
		}{
			{name: "a 409 ISSUE_CLAIMED, then the holder is gone", answers: []error{claimConflict(dispatch.IssueClaimed)},
				attempts: 2, between: capped, deletes: 2, settled: "outbox row waits"},
			{name: "a 409 CLAIM_CONTENDED, then Dispatch applies it", answers: []error{claimConflict(dispatch.ClaimContended)},
				attempts: 2, between: capped, deletes: 2, settled: "outbox row waits"},
			{name: "a 409 ISSUE_CLAIMED that never clears", answers: []error{claimConflict(dispatch.IssueClaimed), claimConflict(dispatch.IssueClaimed)},
				attempts: 2, between: time.Hour, deletes: 2, settled: "outbox row waits",
				logged: claimGaveUpLine, namesHolder: true, left: record.ClaimLeftHeldAnHour},
			{name: "a row already older than an hour at its first attempt", age: 2 * time.Hour,
				answers: []error{claimConflict(dispatch.IssueClaimed)}, attempts: 1, deletes: 1,
				logged: claimGaveUpLine, namesHolder: true, left: record.ClaimLeftHeldAnHour},
			{name: "a 404", answers: []error{&dispatch.Error{Status: http.StatusNotFound, Code: "ISSUE_NOT_FOUND"}},
				attempts: 1, deletes: 1, logged: claimRefusedLine,
				refusal: map[string]any{"status": float64(http.StatusNotFound), "code": "ISSUE_NOT_FOUND"}, left: record.ClaimLeftRefused},
			{name: "a 503", answers: []error{&dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE"}},
				attempts: 2, between: capped, deletes: 2, settled: "outbox row failed"},
			{name: "a closed connection", answers: []error{errors.New("read tcp 10.0.0.1:443: connection reset by peer")},
				attempts: 2, between: capped, deletes: 2, settled: "outbox row failed"},
			{name: "a 401", answers: []error{&dispatch.Error{Status: http.StatusUnauthorized, Code: "UNAUTHORIZED"}},
				attempts: 2, between: capped, deletes: 2, settled: "outbox row failed"},
			{name: "a 403", answers: []error{&dispatch.Error{Status: http.StatusForbidden, Code: "FORBIDDEN"}},
				attempts: 2, between: capped, deletes: 2, settled: "outbox row failed"},
			{name: "a 408", answers: []error{&dispatch.Error{Status: http.StatusRequestTimeout, Code: "TIMEOUT"}},
				attempts: 2, between: capped, deletes: 2, settled: "outbox row failed"},
			{name: "a 429", answers: []error{&dispatch.Error{Status: http.StatusTooManyRequests, Code: "RATE_LIMITED"}},
				attempts: 2, between: capped, deletes: 2, settled: "outbox row failed"},
		} {
			t.Run(shape.name+", "+tc.name, func(t *testing.T) {
				rig := newClaimReleaseRig(t, dispatch.Issue{Status: "backlog", Claim: sessionClaim(shape.holder)},
					false, answersInTurn(tc.answers...))
				rig.records(parkedIssue())
				rig.dueRow(tc.age, shape.payload)
				for attempt := range tc.attempts {
					if attempt > 0 {
						rig.clock.advance(tc.between)
					}
					rig.run()
				}

				if got := rig.client.releases(); len(got) != tc.deletes {
					t.Fatalf("claim releases = %v, want %d", got, tc.deletes)
				}
				if left := rig.left(); left != 0 {
					t.Fatalf("rows left = %d, want the release row ended", left)
				}
				for _, settled := range []string{"outbox row waits", "outbox row failed"} {
					lines := loggedLines(t, rig.logs.String(), settled)
					if (len(lines) > 0) != (settled == tc.settled) {
						t.Fatalf("logged %q %d times, want %t: %s", settled, len(lines), settled == tc.settled, rig.logs.String())
					}
				}
				holder := ""
				if tc.left != "" {
					holder = "session:" + shape.holder
				}
				rig.wantClaimLeft(tc.left, holder)
				line := executorLoggedOnce(t, rig.logs, tc.logged)
				if line == nil {
					return
				}
				if line["issue"] != claimIssue {
					t.Fatalf("%q names issue %v, want %s", tc.logged, line["issue"], claimIssue)
				}
				if tc.namesHolder && line["holder"] != "session:"+shape.holder {
					t.Fatalf("%q names holder %v, want session:%s", tc.logged, line["holder"], shape.holder)
				}
				for key, want := range tc.refusal {
					if line[key] != want {
						t.Fatalf("%q names %s %v, want %v", tc.logged, key, line[key], want)
					}
				}
			})
		}
	}

	t.Run("the root's architect session, live, holds a stopped child's claim", func(t *testing.T) {
		rig := newClaimReleaseRig(t, dispatch.Issue{Status: "backlog", Claim: sessionClaim(claimTreeSession)},
			false, func(int) error { return claimConflict(dispatch.IssueClaimed) })
		rig.records(parkedIssue())
		rig.due(0)
		for range 3 {
			rig.run()
			if left := rig.claimLeft(); left != nil {
				t.Fatalf("the release waiting on the live architect within the hour wrote claimLeft %+v, want none yet", *left)
			}
			rig.clock.advance(20 * time.Minute)
		}
		rig.run()

		if got := rig.client.releases(); len(got) != 4 {
			t.Fatalf("claim releases = %v, want four, each refused while the architect lives", got)
		}
		if left := rig.left(); left != 0 {
			t.Fatalf("rows left = %d, want the release row ended at the hour", left)
		}
		rig.wantClaimLeft(record.ClaimLeftHeldAnHour, "session:"+claimTreeSession)
		if line := executorLoggedOnce(t, rig.logs, claimGaveUpLine); line["holder"] != "session:"+claimTreeSession {
			t.Fatalf("%q names holder %v, want session:%s", claimGaveUpLine, line["holder"], claimTreeSession)
		}
	})
}

func testReleaseClaimLane(t *testing.T) {
	pool := isolatedOutboxPool(t)
	noticeTree(t, pool, record.NewStore(), false)
	putOutboxIssue(t, pool, record.NewStore(), parkedIssue())
	seedSessionClaim(t, pool, "architect-claim", "LEGION", claimTree, claimTree, claimTreeSession)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, claimTree, supervise.StateWorking)
	clock := microClock()
	publisher := &holderPublisher{}
	client := &claimReleaseDispatch{outboxDispatch: &outboxDispatch{}, t: t,
		shown:  dispatch.Issue{Status: "backlog", Claim: sessionClaim(claimTreeSession)},
		answer: func(int) error { return claimConflict(dispatch.IssueClaimed) }}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", dispatch: client,
		notices: publisher, supervisor: sup, project: "legion", owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	runner.records = wakingRecords(runner)
	runLanes(t, runner, clock)

	commitRows(t, pool, runner.records, "release", mustOutboxRow(t, claimIssue, record.ClaimRelease{}, clock.Now()))
	backoff := fault.Backoff(0)
	testwait.Eventually(t, "the release waited on its holder and its lane armed the backoff", func() bool {
		live, _ := clock.armed(backoff)
		return live == 1 && len(client.releases()) == 1
	})

	commitRows(t, pool, runner.records, "board",
		mustOutboxRow(t, claimIssue, record.OrdinaryStatusWrite("icebox", "backlog", ""), clock.Now()),
		mustOutboxRow(t, claimIssue, record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, clock.Now()))
	testwait.Eventually(t, "the status write and the notice ran while the release waited", func() bool {
		_, delivered := publisher.snapshot()
		return len(client.statusWrites()) == 1 && len(delivered) == 1
	})
	var left int
	if !testwait.Holds(testwait.Remaining(t), testwait.Poll, func() bool {
		left = outboxRowsOf(t, pool, claimIssue)
		return left == 1
	}) {
		t.Fatalf("rows left on %s = %d, want the waiting release alone", claimIssue, left)
	}
	if got := client.statusWrites(); !slices.Equal(got, []string{"icebox"}) {
		t.Fatalf("statuses written = %v, want the one icebox write", got)
	}
}
