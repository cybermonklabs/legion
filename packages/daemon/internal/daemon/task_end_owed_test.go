package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roundtrip"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Each test here drives one branch of the notice delivery and exception machinery that gives a
// notice up, with a task end, and asserts both that the branch ran (its own line, or the state it
// leaves) and that the task end is still owed afterwards and reaches the next session that takes
// it. A branch that ends a task end is kept by the outbox (keepTaskEnd), not
// by the branch, so reverting that keep fails every test here.

// taskEndEndedCause begins the cause of the line that puts a task end to sleep (taskEndOwedLine)
// when its architect will not hold its role again.
const taskEndEndedCause = "its architect will not hold its role again"

// taskEndOwedLine is the line the outbox logs when it puts a task end to sleep, once a stretch.
const taskEndOwedLine = "outbox task end stays owed: no holder comes soon"

const taskEndStoredEndLine = "outbox notice ended undelivered: Envoy reported it "

// carriedSend is a send the listener carried: what the outbox offered, unmarked for reading, and
// the bytes it published, which the listener's stored notices carry back.
type carriedSend struct {
	offered outboxPublish
	bytes   []byte
}

// stored hands the outbox the listener's stored notice that ends sent, the way the daemon takes
// one: intake applies the fact in its own commit, and the stored notices handler settles it inside
// that commit.
func (r *taskFinishedBoundRig) stored(reason string, sent carriedSend) {
	r.t.Helper()
	if err := r.applyStored(reason, sent.offered, sent.bytes); err != nil {
		r.t.Fatalf("apply the stored notice %s of the send under %s: %v", reason, sent.offered.key, err)
	}
}

// applyStored is stored without the test's failure, for a caller off the test's goroutine.
func (r *taskFinishedBoundRig) applyStored(reason string, offered outboxPublish, bytes []byte) error {
	return r.applyStoredAs("stored-"+reason, reason, offered, bytes)
}

func (r *taskFinishedBoundRig) applyStoredAs(id, reason string, offered outboxPublish, bytes []byte) error {
	exception := listenerwire.RoleLaneException{OriginalTopic: offered.topic, EventID: "evt-original", Reason: reason,
		PayloadSummary: offered.message, Payload: string(bytes), DedupeKey: offered.key}
	_, err := intake.ApplyFact(pg.Worker(r.t.Context(), pg.ClassFacts), r.pool, intake.KeptNoticeSource, id,
		intake.KeptNotice{ID: id, Exception: exception}, storedNotices{w: &workflowRuntime{outbox: r.runner}})
	return err
}

// wantTakenOnce lets a session take the notice at due or now, whichever is later, and fails the
// test unless that run delivers the task end once, with its mark, and leaves no notice row.
func (r *taskFinishedBoundRig) wantTakenOnce(stage string, due time.Time) {
	r.t.Helper()
	r.publisher.answerWith(nil)
	r.publisher.unconfirmed.Store(false)
	r.publisher.live.Store(true)
	if due.After(r.clock) {
		r.clock = due
	}
	r.run(stage)
	_, delivered := r.publisher.snapshot()
	if len(delivered) != 1 {
		r.t.Fatalf("%s the publisher delivered %+v, want the task end taken once:\n%s", stage, delivered, r.logs.String())
	}
	taken, ok := delivered[0].payload.(record.Notice)
	if !ok || taken.TaskFinished == nil || taken.TaskFinished.Mark != taskFinishedBoundMark || delivered[0].topic != architectTopic(r.t, taskFinishedBoundIssue) {
		r.t.Fatalf("%s the publisher delivered %+v, want the task end with the mark %s", stage, delivered[0], taskFinishedBoundMark)
	}
	if rows := r.noticeRows(); rows != 0 {
		r.t.Fatalf("%s the outbox holds %d notice rows, want the delivered end finished", stage, rows)
	}
}

func (r *taskFinishedBoundRig) wantLine(stage, line string, count int) {
	r.t.Helper()
	if got := linesOf(r.t, r.logs, line); len(got) != count {
		r.t.Fatalf("%s the outbox logged %d lines %q, want %d:\n%s", stage, len(got), line, count, r.logs.String())
	}
}

// wantSleep fails the test unless the outbox logged once that it put a task end to sleep
// (taskEndOwedLine) for a cause that begins with cause, and gives that line.
func (r *taskFinishedBoundRig) wantSleep(stage, cause string) map[string]any {
	r.t.Helper()
	lines := sleepLines(r.t, r.logs, cause)
	if len(lines) != 1 {
		r.t.Fatalf("%s the outbox logged %d lines %q with a cause that begins %q, want 1:\n%s",
			stage, len(lines), taskEndOwedLine, cause, r.logs.String())
	}
	return lines[0]
}

// sleepLines gives the lines that put a task end to sleep (taskEndOwedLine) for a cause that
// begins with cause.
func sleepLines(t *testing.T, logs *syncBuffer, cause string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, line := range linesOf(t, logs, taskEndOwedLine) {
		if told, _ := line["cause"].(string); strings.HasPrefix(told, cause) {
			lines = append(lines, line)
		}
	}
	return lines
}

// wantGivenUp fails the test unless the first attempt that gave the end up freed its close once and
// said so in a comment and an error line.
func (r *taskFinishedBoundRig) wantGivenUp(stage string) {
	r.t.Helper()
	if !r.closeIsDue() {
		r.t.Fatalf("%s the teardowns of %s are held, want the close freed by the attempt that gave the end up:\n%s",
			stage, taskFinishedBoundIssue, r.logs.String())
	}
	posted := r.comments()
	if len(posted) != 1 || !strings.Contains(posted[0], "Task work of "+taskFinishedBoundIssue+" is done.") ||
		!strings.Contains(posted[0], "The notice itself stays queued") {
		r.t.Fatalf("%s the outbox holds the comments %q, want one naming the task's end, still queued", stage, posted)
	}
	r.wantLine(stage, taskEndFreedLine, 1)
}

// TestATaskEndWhoseArchitectWillNotHoldItsRoleAgainStaysQueued drives the branch that ends a notice
// no session holds the role for, where the tree lingers so the architect will not hold its role
// again. A task end reaches that branch and stays owed: its close is freed, and the session that
// next holds the role takes it.
func TestATaskEndWhoseArchitectWillNotHoldItsRoleAgainStaysQueued(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedTeardownRig(t)
	rig.publisher.answerWith(func() (notify.Published, error) {
		return notify.Published{}, fmt.Errorf("publish notice: listener returned 404 Not Found: {\"reason\":\"unclaimed\"}: %w", notify.ErrNoHolder)
	})
	rig.run("while no session holds the role")
	rig.wantSleep("while no session holds the role", taskEndEndedCause)
	rig.wantEndKept("while no session holds the role")
	rig.wantGivenUp("while no session holds the role")
	rig.wantTakenOnce("once a session takes the role", rig.noticeNextAt())
}

// TestATaskEndThatSleepsAnHourIsDueAtOnceWhenItsArchitectBecomesReady puts a task end to sleep, as
// its architect will not hold its role again, and then has that architect become ready a minute
// into the sleep, as supervision reports a ready architect to the outbox (releaseReadied's
// releaseWaiting). The end is due at once, not an hour after the attempt that put it to sleep, and
// the session that now holds the role takes it at that minute.
func TestATaskEndThatSleepsAnHourIsDueAtOnceWhenItsArchitectBecomesReady(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedTeardownRig(t)
	rig.publisher.answerWith(func() (notify.Published, error) {
		return notify.Published{}, fmt.Errorf("publish notice: listener returned 404 Not Found: {\"reason\":\"unclaimed\"}: %w", notify.ErrNoHolder)
	})
	slept := rig.clock
	rig.run("while no session holds the role")
	rig.wantSleep("while no session holds the role", taskEndEndedCause)
	if due, want := rig.noticeNextAt(), slept.Add(time.Hour); !due.Equal(want) {
		t.Fatalf("the task end sleeps until %s, want %s, an hour after the attempt that put it to sleep: the case's premise", due, want)
	}

	rig.clock = slept.Add(time.Minute)
	if err := rig.runner.releaseWaiting(t.Context(), rig.architect); err != nil {
		t.Fatalf("tell the outbox that the architect %s is ready: %v", rig.architect, err)
	}
	if due := rig.noticeNextAt(); due.After(rig.clock) {
		t.Fatalf("a minute into its sleep its architect became ready, and the task end is due at %s, want it due at once, by %s:\n%s", due, rig.clock, rig.logs.String())
	}
	rig.wantTakenOnce("a minute into the sleep, once its architect is ready", rig.clock)
}

// TestATaskEndTheListenerRefusesStaysQueued drives each answer of the listener that ends a send
// for good: a holder that does not take the delivery mode, a grant that denies the forward, a
// message too large to forward, and a key the listener ended. Each answer is built as notify builds
// it: a refusal wraps notify.ErrPublishRefused (typedPublishError, RoleAnswer.Published), and an
// ended key does not. The task end stays owed through each, and no refused or ended key is sent
// again: a refusal is counted where the publish is answered (noteRefusal), and an ended key where
// the end is kept (keepTaskEnd), so the next attempt goes out under a key of its own.
func TestATaskEndTheListenerRefusesStaysQueued(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, line string
		answer     error
	}{
		{name: "a holder that refuses the delivery mode", line: "outbox notice finished undelivered: its architect's session does not advertise the delivery mode",
			answer: fmt.Errorf("publish notice: listener returned 403 Forbidden: %w: %w", notify.ErrPublishRefused, notify.ErrRefusedByHolder{Holder: "ses-architect"})},
		{name: "a grant that denies the forward", line: "outbox notice finished undelivered: the listener's NATS grant denied the forward to its architect",
			answer: fmt.Errorf("publish notice: listener returned 403 Forbidden: %w: %w", notify.ErrPublishRefused, notify.ErrPublishDenied{Message: "permissions violation"})},
		{name: "a message too large to forward",
			answer: fmt.Errorf("publish notice: listener returned 413 Request Entity Too Large: %w: %w", notify.ErrPublishRefused,
				notify.ErrMessageRefused{Status: 413, Message: "too_large"})},
		{name: "a key the listener ended", line: "outbox notice finished with no session told: the decisions it names stay owed",
			answer: fmt.Errorf("publish notice: %w", &notify.EndedError{Reason: "expired"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskFinishedBoundRig(t)
			rig.publisher.answerWith(func() (notify.Published, error) { return notify.Published{}, tc.answer })
			rig.run("at the refused attempt")
			if tc.line != "" {
				rig.wantLine("at the refused attempt", tc.line, 1)
			}
			rig.wantEndKept("at the refused attempt")
			rig.wantGivenUp("at the refused attempt")
			refused := rig.publisher.lastOffered(t).key
			if strings.Contains(refused, ":r") {
				t.Fatalf("the refused attempt went out under %q, want the row's own key, with no refusal counted", refused)
			}
			// The role service answers a key with the outcome it recorded for that key, the refusal or
			// the end again, however soon a session that takes the message holds the role. So only a
			// retry under a key of its own is taken.
			rig.publisher.answerWith(func() (notify.Published, error) {
				if p := rig.publisher; p.offered[len(p.offered)-1].key == refused {
					return notify.Published{}, tc.answer
				}
				return notify.Published{}, nil
			})
			rig.clock = rig.noticeNextAt()
			rig.run("at the retry")
			// The key after one refusal is spelled out here, not built the way the daemon builds it: the
			// row's own key, then ":r1".
			if again, want := rig.publisher.lastOffered(t).key, refused+":r1"; again != want {
				t.Fatalf("the retry after %s went out under %q after %q, want %q: a key the listener refused or ended is not sent again",
					tc.name, again, refused, want)
			}
			if rows := rig.noticeRows(); rows != 0 {
				t.Fatalf("after the retry the outbox holds %d notice rows, want the end taken under a key of its own:\n%s", rows, rig.logs.String())
			}
		})
	}
}

func (r *taskFinishedBoundRig) rowNextAt(id int64) time.Time {
	r.t.Helper()
	var at time.Time
	if err := r.pool.QueryRow(r.t.Context(), `select next_at from outbox where id = $1`, id).Scan(&at); err != nil {
		r.t.Fatalf("read when the row %d is due: %v", id, err)
	}
	return at.UTC()
}

func (r *taskFinishedBoundRig) firstPublishOf(id int64) record.FirstPublish {
	r.t.Helper()
	var raw []byte
	if err := r.pool.QueryRow(r.t.Context(), `select first_publish from outbox where id = $1`, id).Scan(&raw); err != nil {
		r.t.Fatalf("read the first publish of the notice %d: %v", id, err)
	}
	var first record.FirstPublish
	if err := json.Unmarshal(raw, &first); err != nil || first.DedupeKey == "" {
		r.t.Fatalf("the notice %d keeps the first publish %s (%v), want one under a key", id, raw, err)
	}
	return first
}

// TestATaskEndAsksTheListenerAgainWhereAnEarlierAnswerWasKept holds a task end whose earlier
// attempt was answered that the role's store keeps it, where neither the worker lane's record of
// that answer nor the row's finish committed, so the outbox keeps that answer for the row's next
// attempt (sentBefore). The listener then reports that the stored copy expired while the row is
// queued, so the stored notice leaves the end to the row. The next attempt asks the listener again,
// and a session takes the end; settling on the answer kept from before, which names the copy that
// expired, would finish the row with no session told.
func TestATaskEndAsksTheListenerAgainWhereAnEarlierAnswerWasKept(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	rig.run("while the architect's holder is unresponsive")
	offered, carried := rig.publisher.lastCarried(t)
	bytes, err := json.Marshal(carried)
	if err != nil {
		t.Fatalf("encode the payload the listener carried: %v", err)
	}
	rig.runner.oweNotice(rig.notice, roleNotice{published: notify.Published{Kept: true, Epoch: 1}, role: string(rig.architect),
		lease: "an-earlier-attempt", sent: rig.firstPublishOf(rig.notice)})
	rig.stored(listenerwire.ReasonExpired, carriedSend{offered: offered, bytes: bytes})
	rig.wantLine("after the stored notice", taskEndStoredEndLine+listenerwire.ReasonExpired, 1)
	if rows := rig.noticeRows(); rows != 1 {
		t.Fatalf("after the stored notice the outbox holds %d notice rows, want the queued row alone, which holds the end:\n%s", rows, rig.logs.String())
	}
	rig.wantTakenOnce("at the next attempt", rig.noticeNextAt())
}

// TestANoticeBehindATaskEndTheListenerRefusesGoesOn holds two task ends of one architect, the first
// of which the listener refuses for good, as too large. The first attempt that does not deliver it
// frees its close, and from then on it holds nothing: the later end is not kept waiting behind it,
// and a session takes the later end while the first stays queued.
func TestANoticeBehindATaskEndTheListenerRefusesGoesOn(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	const otherMark = taskFinishedBoundIssue + "/done/other/run-other"
	later := rig.queue(mustOutboxRow(t, taskFinishedBoundIssue, record.Notice{
		Kind: record.TaskFinishedNotice, Role: claim.RoleArchitect, Reason: "Task other of " + taskFinishedBoundIssue + " is done.",
		TaskFinished: &record.NoticeTaskFinished{Task: "other", Generation: 1, Ended: "done", Mark: otherMark}}, rig.clock))
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := rig.records.MarkProcessed(ctx, tx, "dispatch-task-finished", otherMark)
		return err
	}); err != nil {
		t.Fatalf("spend the mark of the later end: %v", err)
	}
	var taken []string
	rig.publisher.answerWith(func() (notify.Published, error) {
		// lapsed answers under the publisher's lock, the send it carried recorded last.
		notice, _ := rig.publisher.offered[len(rig.publisher.offered)-1].payload.(record.Notice)
		if notice.TaskFinished != nil && notice.TaskFinished.Task == "work" {
			return notify.Published{}, fmt.Errorf("publish notice: listener returned 413 Request Entity Too Large: %w: %w", notify.ErrPublishRefused,
				notify.ErrMessageRefused{Status: 413, Message: "too_large"})
		}
		if notice.TaskFinished != nil {
			taken = append(taken, notice.TaskFinished.Task)
		}
		return notify.Published{}, nil
	})
	for run := 1; run <= 4 && !slices.Contains(taken, "other"); run++ {
		rig.run(fmt.Sprintf("run %d", run))
		var due time.Time
		if err := rig.pool.QueryRow(t.Context(), `select min(next_at) from outbox where kind = $1`, string(record.OutboxKindNotice)).Scan(&due); err != nil {
			t.Fatalf("read when the next notice falls due: %v", err)
		}
		if due.After(rig.clock) {
			rig.clock = due.UTC()
		}
	}
	rig.publisher.answerWith(nil)
	if !slices.Equal(taken, []string{"other"}) {
		t.Fatalf("sessions took the ends %q, want the later end once while the refused one waits:\n%s", taken, rig.logs.String())
	}
	if rows := outboxRowsOfKind(t, rig.pool, taskFinishedBoundIssue, record.OutboxKindNotice); rows != 1 {
		t.Fatalf("the outbox holds %d notice rows, want the refused end alone", rows)
	}
	var left int64
	if err := rig.pool.QueryRow(t.Context(), `select id from outbox where kind = $1`, string(record.OutboxKindNotice)).Scan(&left); err != nil || left != rig.notice || left == later {
		t.Fatalf("the notice row left is %d (%v), want the refused end %d", left, err, rig.notice)
	}
}

func (r *taskFinishedBoundRig) closeFreedOf(id int64) bool {
	r.t.Helper()
	var freed string
	if err := r.pool.QueryRow(context.Background(), `select coalesce(payload->'taskFinished'->>'closeFreed', '') from outbox where id = $1`,
		id).Scan(&freed); err != nil {
		r.t.Fatalf("read whether the row %d carries a freed close: %v", id, err)
	}
	return freed == "true"
}

// TestATaskEndWhoseCloseWasFreedKeepsItFreedAcrossTheWayBackAndTheRollForward holds a task end whose
// bound freed its close, then rolls back over the first-attempt column and forward again, with the
// way back the migration's header holds and the roll-forward the daemon's boot runs. The way back
// parks the end's row whole, its freed close with it, and leaves spent the mark the end spent when
// it was queued. The release before
// runs the three teardowns the end freed, and its outbox finishes each by deleting its row, which is
// all this test does to them. The roll-forward puts the end's row back as it was parked, so the end
// is still the one whose close was freed: the teardowns queued after the roll-forward go on, and an
// attempt past the bound frees nothing and posts nothing more, so the issue holds one comment for the
// end.
// A way back that deleted the row would leave no end to deliver.
func TestATaskEndWhoseCloseWasFreedKeepsItFreedAcrossTheWayBackAndTheRollForward(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newTaskFinishedBoundRig(t)
	servesProjectOf(rig.pool, taskFinishedBoundIssue)
	first := rig.clock
	rig.run("while the architect's holder is unresponsive")
	rig.clock = first.Add(taskFinishedUndeliveredAge)
	rig.run("at the bound")
	rig.wantFreed("at the bound", taskFinishedUndeliveredAge, first)
	spent := func(source string) bool {
		t.Helper()
		marked, err := store.ReadOnly(ctx, rig.pool, "read a mark of the end", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			return rig.records.Processed(ctx, tx, source, taskFinishedBoundMark)
		})
		if err != nil {
			t.Fatalf("read the %s mark %s: %v", source, taskFinishedBoundMark, err)
		}
		return marked
	}
	if !spent("dispatch-task-finished") {
		t.Fatalf("at the bound the end's own mark is unspent, want it spent: the case's premise")
	}
	before := outboxRowWhole(t, rig.pool, rig.notice)

	warned := parkedWarnings(runFirstAttemptWayBack(t, rig.pool))
	if parked := parkedRowWhole(t, rig.pool, rig.notice); len(warned) != 1 || rig.noticeRows() != 0 || parked != before ||
		!spent("dispatch-task-finished") {
		t.Errorf("after the way back it warned %q, %d notice rows are queued, the parked row reads %q and the end's own mark is spent=%t; want one warning, the row parked whole as %s and the mark spent",
			warned, rig.noticeRows(), parked, spent("dispatch-task-finished"), before)
	}
	// The release before holds no teardown behind a task end, so it runs the three this end freed.
	if _, err := rig.pool.Exec(ctx, `delete from outbox where id in ($1, $2, $3)`, rig.closing, rig.suspending, rig.ending); err != nil {
		t.Fatalf("run the teardowns of %s as the release before does: %v", taskFinishedBoundIssue, err)
	}
	rollForwardOverFirstAttempt(t, rig.pool)
	if back := outboxRowWhole(t, rig.pool, rig.notice); back != before {
		t.Fatalf("the roll-forward put the end's row back as %q, want it as it was parked, %s", back, before)
	}

	// The issue's teardowns queued after the roll-forward go on: the end's row holds no close.
	rig.closing = rig.queue(mustOutboxRow(t, taskFinishedBoundIssue, record.LingerClose{Generation: 1}, rig.clock))
	rig.suspending = rig.queue(mustOutboxRow(t, taskFinishedBoundIssue,
		record.IssueSuspend{Tree: taskFinishedBoundIssue, Generation: 1, TreeGeneration: 1}, rig.clock))
	rig.ending = rig.queue(mustOutboxRow(t, taskFinishedBoundIssue,
		record.SuperviseRequest{Op: "end_session", Tree: taskFinishedBoundIssue, Role: claim.RoleArchitect,
			Generation: 1, Reason: taskFinishedBoundIssue + " is done"}, rig.clock))
	if !rig.closeIsDue() {
		t.Fatalf("after the roll-forward the teardowns of %s are held, want them going on: the end put back holds its freed close:\n%s",
			taskFinishedBoundIssue, rig.outboxRows())
	}

	if due := rig.noticeNextAt(); due.After(rig.clock) {
		rig.clock = due
	}
	rig.run("at the first attempt after the roll-forward")
	if !rig.closeFreedOf(rig.notice) || !rig.closeIsDue() {
		t.Fatalf("after the roll-forward the end's row carries a freed close=%t and the teardowns of %s are due=%t, want the close freed and the teardowns going on:\n%s",
			rig.closeFreedOf(rig.notice), taskFinishedBoundIssue, rig.closeIsDue(), rig.outboxRows())
	}
	rig.clock = rig.clock.Add(taskFinishedUndeliveredAge)
	rig.run("past the bound after the roll-forward")
	if posted := rig.comments(); len(posted) != 1 {
		t.Fatalf("after the roll-forward the outbox holds the comments %q, want the one the bound posted before the way back", posted)
	}
	rig.wantLine("past the bound after the roll-forward", taskFinishedUndeliveredLine, 1)
}

// TestATaskEndGoesToTheArchitectOfThePlanThatHoldsTheTask routes the end of a task of a nested
// issue's own plan. The architect of that plan launched the task, so it is told while it runs, not
// the root's; where it does not run, the walk reaches the root's architect. In a tree of three
// levels, the walk from the leaf whose plan holds the task goes up one parent at a time: where the
// leaf's architect does not run, the middle issue's architect is told while it runs, even where the
// root's runs too, and the root's is told only where no architect below it runs. A walk that went
// from the plan's issue straight to the root would pass over the middle issue's architect, the
// nearest above the plan, while it runs.
func TestATaskEndGoesToTheArchitectOfThePlanThatHoldsTheTask(t *testing.T) {
	t.Parallel()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	root := record.Issue{Key: "LEGION-1", Tree: "LEGION-1"}
	middle := record.Issue{Key: "LEGION-2", Tree: "LEGION-1", Parent: new("LEGION-1")}
	leaf := record.Issue{Key: "LEGION-3", Tree: "LEGION-1", Parent: new("LEGION-2")}
	twoLevels := record.TreeByKey([]record.Issue{root, middle})
	threeLevels := record.TreeByKey([]record.Issue{root, middle, leaf})
	architectOf := func(issue record.Issue) claim.Token {
		token, err := claim.NewToken(project, issue.Key, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	ofRoot, ofMiddle, ofLeaf := architectOf(root), architectOf(middle), architectOf(leaf)
	for _, tc := range []struct {
		name  string
		tree  map[string]record.Issue
		issue record.Issue
		runs  []claim.Token
		want  claim.Token
	}{
		{name: "the nested issue's architect runs", tree: twoLevels, issue: middle, runs: []claim.Token{ofMiddle}, want: ofMiddle},
		{name: "the nested issue's architect does not run", tree: twoLevels, issue: middle, want: ofRoot},
		{name: "the leaf's architect runs, and those above it too", tree: threeLevels, issue: leaf,
			runs: []claim.Token{ofLeaf, ofMiddle, ofRoot}, want: ofLeaf},
		{name: "the leaf's architect does not run and the middle's runs", tree: threeLevels, issue: leaf,
			runs: []claim.Token{ofMiddle}, want: ofMiddle},
		{name: "the leaf's architect does not run and the middle's and the root's run", tree: threeLevels, issue: leaf,
			runs: []claim.Token{ofMiddle, ofRoot}, want: ofMiddle},
		{name: "no architect of the three levels runs", tree: threeLevels, issue: leaf, want: ofRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			notice := record.Notice{Kind: record.TaskFinishedNotice, Role: claim.RoleArchitect, Reason: "Task work of " + tc.issue.Key + " is done.",
				TaskFinished: &record.NoticeTaskFinished{Task: "work", Generation: 1, Ended: "done", Mark: tc.issue.Key + "/done/work/run-work"}}
			got, err := noticeArchitect(project, tc.tree, tc.issue, notice, func(token claim.Token) bool { return slices.Contains(tc.runs, token) })
			if err != nil || got != tc.want {
				t.Fatalf("the end of a task of %s, where the architects %q run, goes to %q (%v), want %q", tc.issue.Key, tc.runs, got, err, tc.want)
			}
		})
	}
}

// TestATaskEndWhoseReplyWasLostGoesAgainToTheArchitectItWasSentTo holds the end of a task of
// LEGION-2 while LEGION-2's own architect does not run, so its first attempt goes to the architect
// of LEGION-1 above it. The listener gives it to that architect's session, and its reply is lost.
// LEGION-2's architect then starts, so the architect of the plan is LEGION-2's now. The listener
// knows a message again only by its key and the session it gave it to, as this publisher does: the
// same key on LEGION-2's topic would reach that session as a second notice of one end. The retry
// goes again to LEGION-1's architect under the same key, the listener answers it from the message
// it gave, and the end is delivered once.
func TestATaskEndWhoseReplyWasLostGoesAgainToTheArchitectItWasSentTo(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	if _, err := rig.pool.Exec(t.Context(), `delete from outbox where id = $1`, rig.notice); err != nil {
		t.Fatalf("clear the rig's own task end: %v", err)
	}
	const mark = "LEGION-2/done/child-work/run-child-work"
	end := rig.queue(mustOutboxRow(t, "LEGION-2", record.Notice{Kind: record.TaskFinishedNotice, Role: claim.RoleArchitect,
		Reason: "Task child-work of LEGION-2 is done.", TaskFinished: &record.NoticeTaskFinished{Task: "child-work", Generation: 1, Ended: "done", Mark: mark}}, rig.clock))
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := rig.records.MarkProcessed(ctx, tx, "dispatch-task-finished", mark)
		return err
	}); err != nil {
		t.Fatalf("spend the mark of the end: %v", err)
	}
	given := map[[2]string]bool{}
	var reached []string
	var offers []outboxPublish
	lost := true
	rig.publisher.answerWith(func() (notify.Published, error) {
		// answers runs under the publisher's lock, the send it carried recorded last.
		offered := rig.publisher.offered[len(rig.publisher.offered)-1]
		offers = append(offers, offered)
		if sent := [2]string{offered.key, offered.topic}; !given[sent] {
			given[sent] = true
			reached = append(reached, offered.topic)
		}
		if lost {
			lost = false
			return notify.Published{}, &notify.UndecidedError{Role: strings.TrimPrefix(offered.topic, notify.RoleTopicPrefix),
				Answer: notify.AnswerNone, Err: fmt.Errorf("publish notice to %s: the reply was lost", offered.topic)}
		}
		return notify.Published{Holder: "ses-architect"}, nil
	})
	above := architectTopic(t, "LEGION-1")
	rig.run("the first attempt, whose reply is lost")
	if _, queued := outboxRowOf(t, rig.pool, end); !queued || !slices.Equal(reached, []string{above}) {
		t.Fatalf("UNKNOWN: after the first attempt the end is queued=%t and reached %q, want it queued and given to %s once: the case's premise:\n%s",
			queued, reached, above, rig.logs.String())
	}
	architectClaim(t, rig.sup, "LEGION-2", supervise.StateWorking)
	if due := rig.rowNextAt(end); due.After(rig.clock) {
		rig.clock = due
	}
	rig.run("the retry once LEGION-2's architect runs")
	rig.publisher.answerWith(nil)
	if !slices.Equal(reached, []string{above}) {
		t.Fatalf("the end reached the topics %q, want %s alone: a retry of a send whose reply was lost went to another architect, "+
			"whose session the listener gives it to as a second notice of the end:\n%s", reached, above, rig.logs.String())
	}
	if len(offers) != 2 || offers[1].key != offers[0].key || offers[0].topic != above || offers[1].topic != above {
		t.Fatalf("the end was offered %+v, want two offers to %s under one key: the retry of the send whose reply was lost, "+
			"and no finish of the row without it:\n%s", offers, above, rig.logs.String())
	}
	if _, queued := outboxRowOf(t, rig.pool, end); queued {
		t.Fatalf("the end is still queued, want it finished on the listener's answer to the retry:\n%s", rig.logs.String())
	}
}

func TestOutboxTaskEndReplaysToItsActualMailbox(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	ctx := t.Context()
	if _, err := rig.pool.Exec(ctx, `delete from outbox where id = $1`, rig.notice); err != nil {
		t.Fatal(err)
	}
	const child, mark = "LEGION-2", "LEGION-2/done/child-work/run-child-work"
	id := rig.queue(mustOutboxRow(t, child, record.Notice{Kind: record.TaskFinishedNotice, Role: claim.RoleArchitect,
		Reason:       "Task child-work of LEGION-2 is done.",
		TaskFinished: &record.NoticeTaskFinished{Task: "child-work", Generation: 1, Ended: "done", Mark: mark}}, rig.clock))
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := rig.records.MarkProcessed(ctx, tx, "dispatch-task-finished", mark)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	natsURL := workflowNATS(t)
	sessions := &idleWakeRig{t: t, natsURL: natsURL, listener: startIdleRigListener(t, natsURL, "task-end-replay-"+randomSuffix(t))}
	original := checkFailureSession(t, sessions, "task-end-original-"+randomSuffix(t), taskFinishedBoundIssue, claim.RoleArchitect)
	replacement := checkFailureSession(t, sessions, "task-end-replacement-"+randomSuffix(t), child, claim.RoleArchitect)
	sends := make(chan listenerwire.PublishRequest, 2)
	rig.runner.notices = notify.NewWithTransport(sessions.listener.url, roundtrip.Func(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" {
			return http.DefaultTransport.RoundTrip(req)
		}
		body, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		defer body.Close()
		var sent listenerwire.PublishRequest
		if err := json.NewDecoder(body).Decode(&sent); err != nil {
			return nil, err
		}
		response, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			return nil, err
		}
		first := len(sends) == 0
		select {
		case sends <- sent:
		default:
			response.Body.Close()
			return nil, fmt.Errorf("the daemon published the task end more than twice")
		}
		if first && response.StatusCode == http.StatusOK {
			response.Body.Close()
			return nil, io.ErrUnexpectedEOF
		}
		return response, nil
	}), "")

	summary := noticeSummary(record.TaskFinishedNotice, child)
	rig.run("accept the task end, then cut the successful reply")
	var saved *record.FirstPublish
	if err := rig.pool.QueryRow(ctx, "select first_publish from outbox where id = $1", id).Scan(&saved); err != nil {
		t.Fatalf("the lost reply did not leave a queued task end: %v", err)
	}
	if got := original.framesOf(summary); got != 1 {
		t.Fatalf("after the lost reply the original mailbox has %d copies, want 1", got)
	}
	if saved == nil || saved.Topic != architectTopic(t, taskFinishedBoundIssue) {
		t.Fatalf("the lost reply left saved publication %+v, want its original architect topic", saved)
	}
	architectClaim(t, rig.sup, child, supervise.StateWorking)
	rig.clock = rig.rowNextAt(id)
	rig.run("retry after the child has its own architect")
	if _, queued := outboxRowOf(t, rig.pool, id); queued || original.framesOf(summary) != 1 || replacement.framesOf(summary) != 0 {
		t.Fatalf("after replay: queued=%t, original copies=%d, replacement copies=%d; want false, 1, 0",
			queued, original.framesOf(summary), replacement.framesOf(summary))
	}
	if len(sends) != 2 {
		t.Fatalf("listener got %d publish calls, want the first offer and its retry", len(sends))
	}
	first, replay := <-sends, <-sends
	if topic := architectTopic(t, taskFinishedBoundIssue); first.Topic != topic || replay.Topic != topic ||
		first.DedupeKey == "" || replay.DedupeKey != first.DedupeKey {
		t.Fatalf("published on %s and %s with keys %s and %s; want two calls to %s under one key",
			first.Topic, replay.Topic, first.DedupeKey, replay.DedupeKey, topic)
	}
	if first.Payload == nil || replay.Payload == nil || *first.Payload != saved.Payload ||
		*replay.Payload != saved.Payload || first.DedupeKey != saved.DedupeKey {
		t.Fatal("the HTTP offers did not both carry the persisted task end bytes and key")
	}
}

// TestATaskEndWhoseReplyWasLostWaitsWhileTheClaimItWasSentToDoesNotHoldItsSession holds the end of
// a task of LEGION-2 whose first attempt went to the architect of LEGION-1 and whose reply was
// lost, as TestATaskEndWhoseReplyWasLostGoesAgainToTheArchitectItWasSentTo does. The daemon then
// restarts with LEGION-2's architect running and with the claim of LEGION-1's architect recording a
// session that another claim holds. The outbox publishes nothing to the role of such a claim, on a
// first send (heldBack) and on the retry of a send whose reply was lost alike. That refusal is the
// outbox's own and says nothing of the earlier send, so the retry waits: nothing is published, and
// the row keeps the publication it saved, under its key and to LEGION-1's architect. Once the other
// claim lets the session go, the retry goes to LEGION-1's architect under that key, and the end is
// delivered once.
func TestATaskEndWhoseReplyWasLostWaitsWhileTheClaimItWasSentToDoesNotHoldItsSession(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	if _, err := rig.pool.Exec(t.Context(), `delete from outbox where id = $1`, rig.notice); err != nil {
		t.Fatalf("clear the rig's own task end: %v", err)
	}
	const mark = "LEGION-2/done/child-work/run-child-work"
	end := rig.queue(mustOutboxRow(t, "LEGION-2", record.Notice{Kind: record.TaskFinishedNotice, Role: claim.RoleArchitect,
		Reason: "Task child-work of LEGION-2 is done.", TaskFinished: &record.NoticeTaskFinished{Task: "child-work", Generation: 1, Ended: "done", Mark: mark}}, rig.clock))
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := rig.records.MarkProcessed(ctx, tx, "dispatch-task-finished", mark)
		return err
	}); err != nil {
		t.Fatalf("spend the mark of the end: %v", err)
	}
	var offers []outboxPublish
	lost := true
	rig.publisher.answerWith(func() (notify.Published, error) {
		// answers runs under the publisher's lock, the send it carried recorded last.
		offered := rig.publisher.offered[len(rig.publisher.offered)-1]
		offers = append(offers, offered)
		if lost {
			lost = false
			return notify.Published{}, &notify.UndecidedError{Role: strings.TrimPrefix(offered.topic, notify.RoleTopicPrefix),
				Answer: notify.AnswerNone, Err: fmt.Errorf("publish notice to %s: the reply was lost", offered.topic)}
		}
		return notify.Published{Holder: "ses-architect"}, nil
	})
	above := architectTopic(t, "LEGION-1")
	rig.run("the first attempt, whose reply is lost")
	if _, queued := outboxRowOf(t, rig.pool, end); !queued || len(offers) != 1 || offers[0].topic != above {
		t.Fatalf("UNKNOWN: after the first attempt the end is queued=%t and was offered %+v, want it queued and offered to %s once: the case's premise:\n%s",
			queued, offers, above, rig.logs.String())
	}
	saved := rig.firstPublishOf(end)
	if saved.Topic != above || saved.DedupeKey != offers[0].key {
		t.Fatalf("UNKNOWN: after the first attempt the row keeps the publication %+v, want the one offered to %s under %s: the case's premise",
			saved, above, offers[0].key)
	}

	const shared = "ses_shared"
	holder := mustClaimToken(t, "LEGION-3", claim.RoleImplementer)
	restarted, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	claims := restarted.deps.Store.(*outboxClaimStore)
	if _, err := claims.HoldSessions(t.Context(), "legion", holder, supervise.RecordedHolds(shared, "")); err != nil {
		t.Fatalf("hold %s for %s, the claim that recorded it first: %v", shared, holder, err)
	}
	architectClaimOn(t, restarted, "LEGION-1", supervise.StateWorking, shared)
	architectClaim(t, restarted, "LEGION-2", supervise.StateWorking)
	rig.sup, rig.runner.supervisor = restarted, restarted
	if due := rig.rowNextAt(end); due.After(rig.clock) {
		rig.clock = due
	}
	const held = "the retry while the claim of LEGION-1's architect does not hold its session"
	rig.run(held)
	if len(offers) != 1 {
		t.Fatalf("%s offered %+v after the first offer, want nothing published: the outbox publishes nothing to the role of a claim "+
			"that records a session another claim holds, and the earlier send is unanswered, so the end goes to no other architect:\n%s",
			held, offers[1:], rig.logs.String())
	}
	rig.wantLine(held, "outbox: not publishing to a claim that records a session it does not hold", 1)
	if _, queued := outboxRowOf(t, rig.pool, end); !queued {
		t.Fatalf("after %s the end is not queued, want it waiting for LEGION-1's architect:\n%s", held, rig.logs.String())
	}
	if kept := rig.firstPublishOf(end); kept != saved {
		t.Fatalf("after %s the row keeps the publication %+v, want the one it saved, %+v: the outbox's own refusal drops no saved publication",
			held, kept, saved)
	}

	if _, _, err := claims.ReleaseHolds(t.Context(), supervise.Claim{Token: holder, Project: "legion"}, supervise.RecordedHolds(shared, "")); err != nil {
		t.Fatalf("let %s go from %s: %v", shared, holder, err)
	}
	if due := rig.rowNextAt(end); due.After(rig.clock) {
		rig.clock = due
	}
	rig.run("the retry once the claim of LEGION-1's architect holds its session")
	rig.publisher.answerWith(nil)
	if len(offers) != 2 || offers[1].key != saved.DedupeKey || offers[1].topic != above {
		t.Fatalf("the end was offered %+v, want a second offer to %s under %s: the retry of the send whose reply was lost, once the claim "+
			"it was sent to holds its session:\n%s", offers, above, saved.DedupeKey, rig.logs.String())
	}
	if _, queued := outboxRowOf(t, rig.pool, end); queued {
		t.Fatalf("the end is still queued, want it finished on the listener's answer to the retry:\n%s", rig.logs.String())
	}
}

// queueEnd queues the done end of task on issue and spends its mark, as the commit that queues an
// end does (task_finished.go).
func (r *taskFinishedBoundRig) queueEnd(issue, task string) int64 {
	r.t.Helper()
	mark := issue + "/done/" + task + "/run-" + task
	id := r.queue(mustOutboxRow(r.t, issue, record.Notice{Kind: record.TaskFinishedNotice, Role: claim.RoleArchitect,
		Reason: "Task " + task + " of " + issue + " is done.", TaskFinished: &record.NoticeTaskFinished{Task: task, Generation: 1, Ended: "done", Mark: mark}}, r.clock))
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.MarkProcessed(ctx, tx, "dispatch-task-finished", mark)
		return err
	}); err != nil {
		r.t.Fatalf("spend the mark of the end of %s of %s: %v", task, issue, err)
	}
	return id
}

// TestATaskEndWhoseReplyWasLostKeepsItsPlaceAtTheArchitectItWasSentTo holds the end of a task of
// LEGION-2 whose first attempt went to the architect of LEGION-1 and whose reply was lost, as
// TestATaskEndWhoseReplyWasLostGoesAgainToTheArchitectItWasSentTo does, and then starts LEGION-2's
// architect. The end goes again to LEGION-1's architect, which its saved publication names, so the
// notices queued after it are ordered at that architect too. While the end's retry is not due, a
// later end on LEGION-1 waits behind it and follows it to LEGION-1's architect, and a later end on
// LEGION-2 goes to LEGION-2's architect at once, since the end it would wait for goes elsewhere.
func TestATaskEndWhoseReplyWasLostKeepsItsPlaceAtTheArchitectItWasSentTo(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	if _, err := rig.pool.Exec(t.Context(), `delete from outbox where id = $1`, rig.notice); err != nil {
		t.Fatalf("clear the rig's own task end: %v", err)
	}
	end := rig.queueEnd("LEGION-2", "child-work")
	var reached []string
	lost := true
	rig.publisher.answerWith(func() (notify.Published, error) {
		offered := rig.publisher.offered[len(rig.publisher.offered)-1]
		notice, _ := offered.payload.(record.Notice)
		if notice.TaskFinished != nil {
			reached = append(reached, notice.TaskFinished.Task+" to "+offered.topic)
		}
		if lost {
			lost = false
			return notify.Published{}, &notify.UndecidedError{Role: strings.TrimPrefix(offered.topic, notify.RoleTopicPrefix),
				Answer: notify.AnswerNone, Err: fmt.Errorf("publish notice to %s: the reply was lost", offered.topic)}
		}
		return notify.Published{Holder: "ses-architect"}, nil
	})
	above, own := architectTopic(t, "LEGION-1"), architectTopic(t, "LEGION-2")
	rig.run("the first attempt, whose reply is lost")
	if _, queued := outboxRowOf(t, rig.pool, end); !queued || !slices.Equal(reached, []string{"child-work to " + above}) {
		t.Fatalf("UNKNOWN: after the first attempt the end is queued=%t and reached %q, want it queued and offered to %s once: the case's premise:\n%s",
			queued, reached, above, rig.logs.String())
	}
	architectClaim(t, rig.sup, "LEGION-2", supervise.StateWorking)
	toAbove := rig.queueEnd("LEGION-1", "root-work")
	toOwn := rig.queueEnd("LEGION-2", "later-work")
	if due := rig.rowNextAt(end); !due.After(rig.clock) {
		t.Fatalf("UNKNOWN: the end's retry is due at %s, not after %s: the case needs the later ends to run before it", due, rig.clock)
	}
	rig.run("the later ends, while the end's retry is not due")
	if want := []string{"child-work to " + above, "later-work to " + own}; !slices.Equal(reached, want) {
		t.Fatalf("the ends reached %q, want %q: a later end to LEGION-1's architect waits behind the end whose saved publication "+
			"goes to that architect, and a later end to LEGION-2's architect waits for no end that goes elsewhere:\n%s",
			reached, want, rig.logs.String())
	}
	if behind := fmt.Sprintf("waits behind its row %d", end); !strings.Contains(lastErrorOf(t, rig.pool, toAbove), behind) {
		t.Fatalf("the later end on LEGION-1 holds the last error %q, want it to say it %s", lastErrorOf(t, rig.pool, toAbove), behind)
	}
	if _, queued := outboxRowOf(t, rig.pool, toOwn); queued {
		t.Fatalf("the later end on LEGION-2 is still queued (%q), want it taken", lastErrorOf(t, rig.pool, toOwn))
	}
	for run := 1; run <= 4 && outboxRowsOfKind(t, rig.pool, "LEGION-1", record.OutboxKindNotice)+outboxRowsOfKind(t, rig.pool, "LEGION-2", record.OutboxKindNotice) > 0; run++ {
		var due time.Time
		if err := rig.pool.QueryRow(t.Context(), `select min(next_at) from outbox where kind = $1`, string(record.OutboxKindNotice)).Scan(&due); err != nil {
			t.Fatalf("read when the next notice falls due: %v", err)
		}
		if due.After(rig.clock) {
			rig.clock = due.UTC()
		}
		rig.run(fmt.Sprintf("run %d once the end's retry is due", run))
	}
	rig.publisher.answerWith(nil)
	if want := []string{"child-work to " + above, "later-work to " + own, "child-work to " + above, "root-work to " + above}; !slices.Equal(reached, want) {
		t.Fatalf("the ends reached %q, want %q: LEGION-1's architect is told the end whose reply was lost before the later end:\n%s",
			reached, want, rig.logs.String())
	}
}

// TestATaskEndWhoseSavedPublicationHoldsNoSuchEndSendsNothing saves on the rig's task end a first
// publication with a key, a message and the end's topic, whose payload is JSON that does not carry
// the end: null, an empty object, a notice of another kind, and the end of another task. The outbox
// refuses each before it publishes anything, so no listener's answer to those bytes can settle the
// end, and the row stays queued for a person to repair. The control saves the end's own notice,
// which goes out and settles the end on the listener's answer.
func TestATaskEndWhoseSavedPublicationHoldsNoSuchEndSendsNothing(t *testing.T) {
	t.Parallel()
	other, err := json.Marshal(record.Notice{Kind: record.TaskFinishedNotice, Role: claim.RoleArchitect, Reason: "Task other of LEGION-1 is done.",
		TaskFinished: &record.NoticeTaskFinished{Task: "other", Generation: 1, Ended: "done", Mark: "LEGION-1/done/other/run-other"}})
	if err != nil {
		t.Fatal(err)
	}
	kind, err := json.Marshal(record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"})
	if err != nil {
		t.Fatal(err)
	}
	own, err := json.Marshal(record.Notice{Kind: record.TaskFinishedNotice, Role: claim.RoleArchitect, Reason: "Task work of " + taskFinishedBoundIssue + " is done.",
		TaskFinished: &record.NoticeTaskFinished{Task: "work", Generation: 1, Ended: "done", Mark: taskFinishedBoundMark}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, payload string
		sends         bool
	}{
		{name: "null", payload: "null"},
		{name: "an empty object", payload: "{}"},
		{name: "a notice of another kind", payload: string(kind)},
		{name: "the end of another task", payload: string(other)},
		{name: "control: the end's own notice", payload: string(own), sends: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskFinishedBoundRig(t)
			key := record.OutboxKey(rig.notice)
			if _, err := rig.pool.Exec(t.Context(), `update outbox set first_publish = jsonb_build_object('message', $2::text, 'payload', $3::text,
				'dedupe_key', $4::text, 'topic', $5::text) where id = $1`, rig.notice, noticeSummary(record.TaskFinishedNotice, taskFinishedBoundIssue),
				tc.payload, key, architectTopic(t, taskFinishedBoundIssue)); err != nil {
				t.Fatalf("save the first publication: %v", err)
			}
			rig.publisher.answerWith(func() (notify.Published, error) { return notify.Published{Holder: "ses-architect"}, nil })
			rig.run("the attempt that meets the saved publication")
			rig.publisher.answerWith(nil)
			offered := len(rig.publisher.queuedAtLapses())
			_, queued := outboxRowOf(t, rig.pool, rig.notice)
			if tc.sends {
				if offered != 1 || queued {
					t.Fatalf("the end's own saved notice was offered %d times and the end is queued=%t, want it offered once and settled:\n%s",
						offered, queued, rig.logs.String())
				}
				return
			}
			if offered != 0 || !queued {
				t.Fatalf("a saved publication whose payload is %s was offered %d times and the end is queued=%t, want nothing offered "+
					"and the end still queued:\n%s", tc.name, offered, queued, rig.logs.String())
			}
			if last := lastErrorOf(t, rig.pool, rig.notice); !strings.Contains(last, "saved first publication has missing or invalid payload") {
				t.Fatalf("the end holds the last error %q, want it to name the saved payload it cannot use", last)
			}
		})
	}
}

// TestATaskEndThatNoHolderComesForSoonSleepsAndSaysSoOnce holds a task end in each outcome that
// says no holder of the role comes soon: an architect that will not hold its role again, an
// architect that stopped with its finished tree, and an issue with no architect to route to. The
// end stays owed in each, so its row stays queued, but it is tried again only every hour, not on the
// minute-long backoff of a wait that may end soon. The outbox says so once, at the first attempt of
// the stretch, in one line that names the row, the issue, the task, how it ended, the architect
// where the attempt found one, the cause and the next attempt; the branch logs no line of a notice
// that finished, and no attempt after the first logs an error. The row's last error names the
// sleep, which is how an operator finds such rows.
func TestATaskEndThatNoHolderComesForSoonSleepsAndSaysSoOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, cause, level, issue, task string
		architect                       bool
		setup                           func(t *testing.T) (*taskFinishedBoundRig, int64)
	}{
		{name: "its architect will not hold its role again", cause: taskEndEndedCause, level: "INFO", issue: taskFinishedBoundIssue, task: "work", architect: true,
			setup: func(t *testing.T) (*taskFinishedBoundRig, int64) {
				rig := newTaskFinishedTeardownRig(t)
				rig.publisher.answerWith(func() (notify.Published, error) {
					return notify.Published{}, fmt.Errorf("publish notice: listener returned 404 Not Found: {\"reason\":\"unclaimed\"}: %w", notify.ErrNoHolder)
				})
				return rig, rig.notice
			}},
		{name: "its architect stopped with its finished tree", cause: taskEndStoppedCause, level: "INFO", issue: taskFinishedBoundIssue, task: "work", architect: true,
			setup: func(t *testing.T) (*taskFinishedBoundRig, int64) {
				rig := newTaskFinishedTeardownRig(t)
				rig.stopArchitect()
				return rig, rig.notice
			}},
		{name: "its issue has no architect to route to", cause: "it has no architect", level: "WARN", issue: "LEGION-9", task: "lost-work",
			setup: func(t *testing.T) (*taskFinishedBoundRig, int64) {
				rig := newTaskFinishedBoundRig(t)
				if _, err := rig.pool.Exec(t.Context(), `delete from outbox where id = $1`, rig.notice); err != nil {
					t.Fatalf("clear the rig's own task end: %v", err)
				}
				return rig, rig.queueEnd("LEGION-9", "lost-work")
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, end := tc.setup(t)
			const attempts = 6
			var firstNext time.Time
			for attempt := 1; attempt <= attempts; attempt++ {
				at := rig.clock
				rig.run(fmt.Sprintf("attempt %d", attempt))
				if _, queued := outboxRowOf(t, rig.pool, end); !queued {
					t.Fatalf("after attempt %d the end is not queued, want it owed to the role:\n%s", attempt, rig.logs.String())
				}
				next := rig.rowNextAt(end)
				if gap := next.Sub(at); gap < time.Hour {
					t.Fatalf("attempt %d set the end's next attempt %s after it, want an hour or more: no holder comes soon, so a retry on "+
						"the minute-long backoff asks for nothing that can answer:\n%s", attempt, gap, rig.logs.String())
				}
				if attempt == 1 {
					firstNext = next
				}
				rig.clock = next
			}
			slept := rig.wantSleep(fmt.Sprintf("after %d attempts", attempts), tc.cause)
			if slept["level"] != tc.level || slept["row"] != float64(end) || slept["issue"] != tc.issue || slept["task"] != tc.task ||
				slept["ended"] != "done" || (slept["architect"] != nil) != tc.architect {
				t.Fatalf("the end was put to sleep with the line %v, want level %s, row %d, issue %s, task %s, ended done, and an architect %t",
					slept, tc.level, end, tc.issue, tc.task, tc.architect)
			}
			if told, err := time.Parse(time.RFC3339Nano, fmt.Sprint(slept["next_attempt"])); err != nil || told.Sub(firstNext).Abs() >= time.Microsecond {
				t.Fatalf("the line that put the end to sleep names the next attempt %v (%v), want %s, the row's next attempt after the first",
					slept["next_attempt"], err, firstNext)
			}
			if undelivered := strings.Count(rig.logs.String(), `"msg":"outbox notice finished undelivered`); undelivered != 0 {
				t.Fatalf("the outbox logged %d lines that the end finished undelivered, want none: it stays owed:\n%s", undelivered, rig.logs.String())
			}
			logged := 0
			for _, line := range strings.Split(rig.logs.String(), "\n") {
				var told map[string]any
				if json.Unmarshal([]byte(line), &told) == nil && told["level"] == "ERROR" && told["row"] == float64(end) {
					logged++
				}
			}
			if logged != 1 {
				t.Fatalf("over %d attempts the outbox logged %d errors about the end's row %d, want 1, the freed close of the first attempt:\n%s",
					attempts, logged, end, rig.logs.String())
			}
			if last := lastErrorOf(t, rig.pool, end); !strings.Contains(last, "stays owed to the role: no holder comes soon") {
				t.Fatalf("the end holds the last error %q, want it to say that the end sleeps until a holder comes", last)
			}
		})
	}
}
