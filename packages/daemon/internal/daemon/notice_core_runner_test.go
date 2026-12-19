package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The runner's own rows of the notice core's table (PR-6 of INFRA-3570's plan): what the runner
// holds the core to that the core's step does not check itself.

// queuedRow is outbox row id as an executor reads it: its kind, issue, payload and attempts.
func (r *coreRig) queuedRow(id int64) record.OutboxRow {
	r.t.Helper()
	row := record.OutboxRow{ID: id}
	if err := r.pool.QueryRow(context.Background(), `select kind, issue, payload, attempts, next_at from outbox where id = $1`, id).
		Scan(&row.Kind, &row.Issue, &row.Payload, &row.Attempts, &row.NextAt); err != nil {
		r.t.Fatalf("UNKNOWN: read outbox row %d: %v", id, err)
	}
	return row
}

// seedNoticeRun writes run as the project's notice core state (core_obligation_tables).
func (r *coreRig) seedNoticeRun(run noticeRun) {
	r.t.Helper()
	body, err := json.Marshal(run)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.pool.Exec(context.Background(), `insert into core_obligation_tables (core, project, state) values ($1, 'LEGION', $2)
		on conflict (core, project) do update set state = excluded.state`, noticeCoreName, body); err != nil {
		r.t.Fatalf("seed the notice core: %v", err)
	}
}

// NT-3: a raise of an id the core already holds is refused, never dropped without a word. The core's
// step answers a raise of a held id with nothing (Cores/Notice's raise is a no-op on a held id), so
// the runner refuses it before the step: a core that holds an id its runner never raised has state
// the runner cannot account for, and the row's notice would be decided by a notice it never sent.
func TestARaiseOfAnIDTheNoticeCoreHoldsIsRefused(t *testing.T) {
	t.Parallel()
	r := newCoreRig(t, false, true)
	architectClaimOn(t, r.sup, "LEGION-1", supervise.StateWorking, "ses_arch")
	id := r.queue("LEGION-1", phaseFinished)
	at := core.Time(r.clock.UnixMilli())
	r.seedNoticeRun(noticeRun{State: notice.State{Now: at, Notices: []notice.Notice{{ID: noticeID(id),
		To: notice.RoleTarget(string(architectTopicToken(t, "LEGION-1"))), Kind: notice.Plain, Created: at, Attempts: 1, Sent: at}}}})
	queued := r.queuedRow(id)
	err := r.runner.execute(context.Background(), queued)
	if err == nil || !strings.Contains(err.Error(), "a raise of a held id is refused") {
		t.Fatalf("running row %d whose id the core already holds = %v, want the raise refused", id, err)
	}
	if published := r.listener.to(architectTopic(t, "LEGION-1")); len(published) != 0 {
		t.Fatalf("published to the architect %v, want nothing for a refused raise", noticeKinds(published))
	}
}

// A drop of a row the notice core raised keeps it (record.LockNoticeRaises), and a row dropped
// before the core raised it is not raised: the core holds no notice its row cannot carry. A
// controller notice checks nothing before its raise, so the drop meets the raise itself.
func TestTheNoticeCoreRaisesNoRowADropTook(t *testing.T) {
	t.Parallel()
	r := newCoreRig(t, false, true)
	id := r.queue("LEGION-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning})
	queued := r.queuedRow(id)
	if _, err := r.pool.Exec(context.Background(), `delete from outbox where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if err := r.runner.execute(context.Background(), queued); err != nil {
		t.Fatalf("running row %d, deleted before its raise = %v, want it ended with nothing raised", id, err)
	}
	var run noticeRun
	var state []byte
	err := r.pool.QueryRow(context.Background(), `select state from core_obligation_tables where core = $1 and project = 'LEGION'`,
		noticeCoreName).Scan(&state)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		t.Fatalf("read the notice core: %v", err)
	default:
		if err := json.Unmarshal(state, &run); err != nil {
			t.Fatal(err)
		}
	}
	if coreHolds(run.State, noticeID(id)) || len(run.Owed) != 0 {
		t.Fatalf("the core holds %+v and owes %+v after row %d was dropped before its raise, want neither", run.State.Notices, run.Owed, id)
	}
	if published := r.listener.to(r.controllerTopic()); len(published) != 0 {
		t.Fatalf("published to the controller %v for a dropped row, want nothing", noticeKinds(published))
	}
}

// NT-22: a publish to the recipient and a publish to the controller are each carried until the
// listener answers them. With the listener failing each topic's first two publishes, the row
// publishes again on each attempt until the stream stores one for the topic's session, and ends at
// Envoy's receipt that the session took it: one notice reached the architect, and the controller,
// told the next notice the same way, got exactly one.
func TestTheNoticeCoreCarriesEachPublishUntilItIsAnswered(t *testing.T) {
	t.Parallel()
	t.Run("to the recipient", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		architectClaimOn(t, r.sup, "LEGION-1", supervise.StateWorking, "ses_arch")
		topic := architectTopic(t, "LEGION-1")
		r.listener.failFirst(topic, 2)
		id := r.queue("LEGION-1", phaseFinished)
		r.runUntilPublished(topic, 3, 6)
		r.report(intake.NoticeReportTaken, topic, id)
		r.requireGone(id)
		if published := r.listener.to(topic); len(published) != 3 {
			t.Fatalf("published to the architect %d times, want 3: two failures, then the one it took", len(published))
		}
		r.untold(r.controllerTopic())
	})
	t.Run("to the controller", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		r.listener.failFirst(r.controllerTopic(), 2)
		id := r.queue("LEGION-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning})
		r.runUntilPublished(r.controllerTopic(), 3, 6)
		r.report(intake.NoticeReportTaken, r.controllerTopic(), id)
		r.requireGone(id)
		if published := r.listener.to(r.controllerTopic()); len(published) != 3 {
			t.Fatalf("published to the controller %d times, want 3: two failures, then the one it took", len(published))
		}
		if posts := r.dispatch.postsOn("LEGION-2"); len(posts) != 0 {
			t.Fatalf("messages on LEGION-2 %q, want none: the controller took the notice", posts)
		}
	})
}

// Each publish of the notice core asks Envoy to keep it for the time left of the notice's keep at
// its target when the row carries it out, floored to whole minutes, which is all keep_for takes
// (noticeKeepAt): the first publish asks for the whole hour, and the publish again after it failed,
// which the core asks at once and the row carries out 90 seconds later on its backoff, asks for 58
// minutes - not the whole hour again, which would keep Envoy's copy 90 seconds past the notice's
// keep, and not 58 and a half. Both the recipient's and the controller's publishes do.
func TestTheNoticeCoreAsksEnvoyForTheKeepLeftInWholeMinutes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		controller bool
	}{
		{name: "to the recipient"},
		{name: "to the controller", controller: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newCoreRig(t, false, true)
			topic := r.controllerTopic()
			payload := record.OutboxPayload(record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning})
			if !row.controller {
				architectClaimOn(t, r.sup, "LEGION-1", supervise.StateWorking, "ses_arch")
				topic, payload = architectTopic(t, "LEGION-1"), phaseFinished
			}
			r.listener.failFirst(topic, 1)
			r.queue("LEGION-1", payload)
			r.run()
			r.after(90 * time.Second)
			if got, want := r.listener.keepsTo(topic), []time.Duration{time.Hour, 58 * time.Minute}; !slices.Equal(got, want) {
				t.Fatalf("the publishes to %s asked Envoy to keep them for %v, want %v\nlog:\n%s", topic, got, want, r.logged.String())
			}
		})
	}
}

// noticeKeepFor is the keep_for a publish asks for the core's KeepFor, in milliseconds: floored to
// whole minutes, and none - publish nothing - below one minute, which keep_for cannot name.
func TestTheKeepAPublishAsksIsTheCoresFlooredToWholeMinutes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		keepFor core.Time
		want    time.Duration
		ok      bool
	}{
		{3_600_000, time.Hour, true},
		{3_599_999, 59 * time.Minute, true},
		{60_000, time.Minute, true},
		{59_999, 0, false},
		{0, 0, false},
	} {
		if got, ok := noticeKeepFor(row.keepFor); got != row.want || ok != row.ok {
			t.Errorf("noticeKeepFor(%d) = %v, %t, want %v, %t", row.keepFor, got, ok, row.want, row.ok)
		}
	}
}

// runUntilPublished runs the outbox, a minute later each time, until topic was published n times,
// at most runs times.
func (r *coreRig) runUntilPublished(topic string, n, runs int) {
	r.t.Helper()
	for range runs {
		r.after(time.Minute)
		if len(r.listener.to(topic)) >= n {
			return
		}
	}
	r.t.Fatalf("published to %s %d times after %d runs, want %d\nlog:\n%s", topic, len(r.listener.to(topic)), runs, n, r.logged.String())
}

// requireGone fails the row unless the outbox no longer holds row id.
func (r *coreRig) requireGone(id int64) {
	r.t.Helper()
	if _, held := r.nextAt(id); held {
		r.t.Fatalf("row %d is still in the outbox, want it gone\nlog:\n%s", id, r.logged.String())
	}
}

// The notice core's reader of Envoy's reports (noticeReports): Envoy's receipt that the
// architect's session took the notice ends it, with nothing written on its issue at the core's
// bound; Envoy's dead letter of the architect's copy writes it on its issue at once; and a report
// whose key names no row of the daemon's, or a dead letter of a notice the core holds no more,
// changes nothing.
func TestEnvoysReportsOfANoticeEndItOrMoveItOn(t *testing.T) {
	t.Parallel()
	t.Run("a receipt ends the notice and the controller gets no copy", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		architectClaimOn(t, r.sup, "LEGION-1", supervise.StateWorking, "ses_arch")
		topic := architectTopic(t, "LEGION-1")
		r.listener.unhold(topic)
		id := r.queue("LEGION-1", phaseFinished)
		r.run()
		r.report(intake.NoticeReportTaken, topic, id)
		r.requireGone(id)
		r.after(noticeBound + time.Minute)
		r.notOnItsIssue("LEGION-1")
		r.untold(r.controllerTopic())
	})
	t.Run("a dead letter writes the notice on its issue at once", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		architectClaimOn(t, r.sup, "LEGION-1", supervise.StateWorking, "ses_arch")
		topic := architectTopic(t, "LEGION-1")
		r.listener.unhold(topic)
		id := r.queue("LEGION-1", phaseFinished)
		r.run()
		r.notOnItsIssue("LEGION-1")
		r.report(intake.NoticeReportExpired, topic, id)
		r.onItsIssue("LEGION-1", "phase-finished", id)
		r.report(intake.NoticeReportExpired, topic, id)
		r.onItsIssue("LEGION-1", "phase-finished", id)
	})
	t.Run("control: a report of no row of the daemon's changes nothing", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		architectClaimOn(t, r.sup, "LEGION-1", supervise.StateWorking, "ses_arch")
		topic := architectTopic(t, "LEGION-1")
		r.listener.unhold(topic)
		id := r.queue("LEGION-1", phaseFinished)
		r.run()
		r.report(intake.NoticeReportTaken, topic, id+1000)
		if _, held := r.nextAt(id); !held {
			t.Fatalf("row %d left the outbox at a receipt of another row, want it held", id)
		}
		r.untold(r.controllerTopic())
	})
}

// A notice whose publish the runner holds - one no longer owed after the core raised it, which is
// never published (noticeStale), or a role message held behind another - is not stranded by the
// core's rule that a notice awaiting its publish's answer stays put: the runner answers the core
// that the held publish failed, it did not happen, so the core asks it again on the row's backoff
// and writes the notice on its issue at its bound, as it does for a publish the listener failed.
// The architect is never published to, and the controller gets nothing.
func TestANoticeWhosePublishTheRunnerHoldsIsWrittenOnItsIssueAtTheBound(t *testing.T) {
	t.Parallel()
	r := newCoreRig(t, false, true)
	architectClaimOn(t, r.sup, "LEGION-1", supervise.StateWorking, "ses_arch")
	topic := architectTopic(t, "LEGION-1")
	id := r.queue("LEGION-1", phaseFinished)
	row := r.queuedRow(id)
	var payload record.Notice
	if err := json.Unmarshal(row.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	job := r.runner.architectNoticeJob(row, payload, notice.RoleTarget(strings.TrimPrefix(topic, notify.RoleTopicPrefix)), treeSnapshot{}, nil)
	job.deliver = func(context.Context, string, time.Duration) (deliveryAnswer, error) {
		return deliveryAnswer{}, wait.Errorf("the phase-finished notice of LEGION-1 is no longer owed: it is not published")
	}
	end := r.clock.Add(noticeBound + fault.BackoffMost + time.Minute)
	for r.clock.Before(end) {
		if err := r.runner.runNotice(context.Background(), r.queuedRow(id), job); err == nil {
			break
		}
		r.clock = r.clock.Add(fault.BackoffMost)
	}
	if published := r.listener.to(topic); len(published) != 0 {
		t.Fatalf("published to the architect %v, want nothing: the publish was held", noticeKinds(published))
	}
	r.onItsIssue("LEGION-1", "phase-finished", id)
}

// NT-23: an upgrade notice its owner cannot take is written on its issue as a Dispatch message,
// and a Dispatch that refuses the post leaves the message's row queued and posts it once Dispatch
// takes it: the write is retried, never dropped, and never posted twice.
func TestAnUpgradeNoticesMessageOnItsIssueIsRetriedUntilDispatchTakesIt(t *testing.T) {
	t.Parallel()
	r := newCoreRig(t, false, true)
	failing := &failingPosts{noticeDispatch: r.dispatch, fails: 2}
	r.runner.dispatch = failing
	architectClaimOn(t, r.sup, "LEGION-1", supervise.StateRetired, "ses_arch")
	r.queue("LEGION-1", record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect, Reason: "the pod holds unpushed work"})
	for range 6 {
		r.after(time.Minute)
	}
	if posts := r.dispatch.postsOn("LEGION-1"); len(posts) != 1 || !strings.Contains(posts[0], string(record.WorkspaceKeptNotice)) {
		t.Fatalf("messages on LEGION-1 %q after Dispatch refused the first %d posts, want the one message naming the disk notice", posts, 2)
	}
	if failing.refused != 2 {
		t.Fatalf("Dispatch refused %d posts, want 2", failing.refused)
	}
	r.untold(r.controllerTopic())
}

// failingPosts is noticeDispatch whose first fails posts are refused.
type failingPosts struct {
	*noticeDispatch
	fails, refused int
}

func (d *failingPosts) PostMessage(ctx context.Context, key, body, mark string) error {
	d.mu.Lock()
	if d.refused < d.fails {
		d.refused++
		d.mu.Unlock()
		return errors.New("dispatch: 503 Service Unavailable")
	}
	d.mu.Unlock()
	return d.noticeDispatch.PostMessage(ctx, key, body, mark)
}

// runUntilGone runs the outbox, a minute later each time, until row id leaves it, at most n times.
func (r *coreRig) runUntilGone(id int64, n int) {
	r.t.Helper()
	for range n {
		r.after(time.Minute)
		if _, ok := outboxRowOf(r.t, r.pool, id); !ok {
			return
		}
	}
	r.t.Fatalf("row %d is still in the outbox after %d runs\nlog:\n%s", id, n, r.logged.String())
}
