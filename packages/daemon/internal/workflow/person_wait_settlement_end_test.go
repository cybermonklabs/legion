package workflow

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// messagesTo is the body of every role message the outbox holds for token, oldest first.
func messagesTo(t *testing.T, pool *pgxpool.Pool, token string) []string {
	t.Helper()
	bodies := []string{}
	for _, row := range queuedRows(t, pool) {
		if message, ok := row.payload.(record.RoleMessage); ok && message.Role == token {
			bodies = append(bodies, message.Body)
		}
	}
	return bodies
}

// ciMessagesTo is the body of every CI message the outbox holds for token, oldest first.
func ciMessagesTo(t *testing.T, pool *pgxpool.Pool, token string) []string {
	t.Helper()
	bodies := []string{}
	for _, body := range messagesTo(t, pool, token) {
		if strings.HasPrefix(body, "Pull request sjawhar/legion#42: ") {
			bodies = append(bodies, body)
		}
	}
	return bodies
}

// A settlement during the wait, held from a released implementer, reaches it at the wait's end
// as a settlement reaches a released role with no question open: one WakeChecks start naming the
// settlement, and no role message beside it (the outbox ends a role message to a released claim
// undelivered).
func TestAReleasedPushingRoleIsWokenOnceAtTheWaitsEnd(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	implementer := string(wakeToken(t, claim.RoleImplementer))
	waitsOnThePerson(t, rig.pool)
	rig.apply("red during the wait", settlement("head1", "build"))
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("wake starts %+v while the tree waits on a person, want none", starts)
	}
	closesTheQuestion(t, rig.pool, rig.engine)
	starts := superviseRowsOf(t, rig.pool, "LEGION-208", "start")
	if len(starts) != 1 || starts[0].Role != claim.RoleImplementer || starts[0].WakeKind != pods.WakeChecks ||
		!strings.Contains(starts[0].Task, "build") {
		t.Fatalf("start rows at the wait's end = %+v, want one WakeChecks start of the implementer naming the red build", starts)
	}
	if got := messagesTo(t, rig.pool, implementer); len(got) != 0 {
		t.Fatalf("role messages to the released implementer %q, want none beside its wake", got)
	}
}

// The same settlement held from a live implementer reaches it at the wait's end as one CI message
// and no wake.
func TestALivePushingRoleIsToldOnceAtTheWaitsEnd(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	implementer := string(wakeToken(t, claim.RoleImplementer))
	if tag, err := rig.pool.Exec(context.Background(), `update claims set state = 'idle', suspended_by = '' where token = $1`,
		implementer); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make the implementer live: %d claims changed, %v", tag.RowsAffected(), err)
	}
	waitsOnThePerson(t, rig.pool)
	rig.apply("red during the wait", settlement("head1", "build"))
	if got := ciMessagesTo(t, rig.pool, implementer); len(got) != 0 {
		t.Fatalf("CI messages to the implementer %q while the tree waits on a person, want none", got)
	}
	closesTheQuestion(t, rig.pool, rig.engine)
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("wake starts %+v at the wait's end, want none for a live implementer", starts)
	}
	if got := ciMessagesTo(t, rig.pool, implementer); len(got) != 1 || !strings.Contains(got[0], "build") {
		t.Fatalf("CI messages to the live implementer at the wait's end %q, want one naming the red build", got)
	}
}

// A held red settlement, then a settlement of the same head that only adds a skipped run with a
// name new to the head, then the wait's end: the implementer is told once, naming the red check.
func TestAHeldRedSurvivesASkipOnlySettlement(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
	waitsOnThePerson(t, pool)
	applyRefusingNothing(t, pool, readsAfter(0), redSettlement)
	skipOnly := redSettlement
	skipOnly.Generation, skipOnly.Snapshot = 2, "red-plus-skip"
	skipOnly.CheckRuns = []record.AttemptRun{{Name: "lint", ID: 7}, skippedRun("large-pr-lanes", 8)}
	applyRefusingNothing(t, pool, readsAfter(time.Minute), skipOnly)
	if got := ciMessagesTo(t, pool, implementerToken); len(got) != 0 {
		t.Fatalf("CI messages to the implementer %q during the wait, want none", got)
	}
	closesTheQuestion(t, pool, readsAfter(2*time.Minute))
	got := ciMessagesTo(t, pool, implementerToken)
	if len(got) != 1 || !strings.Contains(got[0], `"lint" failed`) {
		t.Fatalf("CI messages to the implementer at the wait's end %q, want one naming the red lint", got)
	}
}

// A held red settlement of head A, a synchronize to head B, then the wait's end: no CI message to
// the implementer, and the mark is cleared.
func TestAHeldRedOfALeftHeadIsToldToNobody(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
	waitsOnThePerson(t, pool)
	applyRefusingNothing(t, pool, readsAfter(0), redSettlement)
	applyRefusingNothing(t, pool, readsAfter(time.Minute), intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", HeadSHA: forwardHead, Before: conflictHead})
	closesTheQuestion(t, pool, readsAfter(2*time.Minute))
	if got := ciMessagesTo(t, pool, implementerToken); len(got) != 0 {
		t.Fatalf("CI messages to the implementer %q after the wait's end, want none: the held head was left", got)
	}
	if held := recordedPR(t, pool, "LEGION-208").HeldChecks; held != nil {
		t.Fatalf("the mark %+v after the wait's end, want it cleared", held)
	}
}

// The mark the database holds names the held head and nothing else.
func TestTheHeldMarkCarriesOnlyItsHead(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
	waitsOnThePerson(t, pool)
	applyRefusingNothing(t, pool, readsAfter(0), redSettlement)
	var keys []string
	var head string
	if err := pool.QueryRow(context.Background(), `select array(select jsonb_object_keys(held_checks) order by 1), held_checks->>'head'
		from pull_requests where issue = 'LEGION-208'`).Scan(&keys, &head); err != nil {
		t.Fatalf("read the held mark: %v", err)
	}
	if !reflect.DeepEqual(keys, []string{"head"}) || head != conflictHead {
		t.Fatalf("the held mark carries keys %v and head %q, want only head, %q", keys, head, conflictHead)
	}
}

// Two waits on one tree. The first holds a red settlement of the pull request, which closes
// before that wait ends. The pull request reopens at the same head between the waits, and the
// second wait opens and closes with no settlement during it: its end tells the implementer nothing.
func TestASecondWaitTellsNothingTheFirstHeldForAClosedPullRequest(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
	waitsOnThePerson(t, pool)
	applyRefusingNothing(t, pool, readsAfter(0), redSettlement)
	applyRefusingNothing(t, pool, readsAfter(time.Minute), intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 42,
		HeadSHA: conflictHead, UpdatedAt: firstConflictRead.Add(time.Minute)})
	if recordedPR(t, pool, "LEGION-208").HeldChecks == nil {
		t.Fatalf("the closed pull request holds no mark before the first wait ends: this test proves nothing without it")
	}
	closesTheQuestion(t, pool, readsAfter(2*time.Minute))
	if held := recordedPR(t, pool, "LEGION-208").HeldChecks; held != nil {
		t.Errorf("the closed pull request keeps the mark %+v after the first wait's end, want it cleared", held)
	}
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", Base: "main", HeadSHA: conflictHead, UpdatedAt: firstConflictRead.Add(3 * time.Minute), Reopened: true})
	if pr := recordedPR(t, pool, "LEGION-208"); pr.State != record.PullRequestOpen || pr.HeadSHA != conflictHead {
		t.Fatalf("after the reopen the pull request is %s at %s, want open at %s", pr.State, pr.HeadSHA, conflictHead)
	}
	between := redSettlement
	between.Generation, between.Snapshot = 2, "red-between-the-waits"
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute+time.Second), between)
	if got := ciMessagesTo(t, pool, implementerToken); len(got) != 1 {
		t.Fatalf("CI messages to the implementer %q between the waits, want the one red lint told with no question open", got)
	}
	before := len(ciMessagesTo(t, pool, implementerToken))
	seedQuestion(t, pool, "ask-second", 10)
	applyRefusingNothing(t, pool, readsAfter(4*time.Minute), intake.DispatchAskClosed{Key: "LEGION-208", Ask: "ask-second",
		Kind: record.AskQuestion, State: "answered", Actor: askPerson, Mark: askSeq(11)})
	if got := ciMessagesTo(t, pool, implementerToken)[before:]; len(got) != 0 {
		t.Fatalf("the second wait's end told the implementer %q, want nothing: it held no settlement", got)
	}
	if held := recordedPR(t, pool, "LEGION-208").HeldChecks; held != nil {
		t.Fatalf("the mark %+v after the second wait's end, want none", held)
	}
}
