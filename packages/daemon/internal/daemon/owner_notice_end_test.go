package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (r *acceptanceRig) sweep(at, stepped time.Time) {
	r.t.Helper()
	engine := ownerEngine(r.t, r.st, r.records, at)
	r.sweepWith(at, stepped, func(ctx context.Context, facts []sweptFact) error {
		for _, fact := range facts {
			if _, err := intake.ApplyFact(ctx, r.pool, "supervise", fact.ID, fact.Fact, engine); err != nil {
				r.t.Fatalf("apply the sweep's fact %s: %v", fact.ID, err)
			}
		}
		return nil
	})
}

func (r *acceptanceRig) minted(at, stepped time.Time) []sweptFact {
	r.t.Helper()
	var minted []sweptFact
	r.sweepWith(at, stepped, func(_ context.Context, facts []sweptFact) error {
		minted = append(minted, facts...)
		return nil
	})
	return minted
}

func (r *acceptanceRig) sweepWith(at, stepped time.Time, apply func(context.Context, []sweptFact) error) {
	r.t.Helper()
	w := &workflowRuntime{pool: r.pool, records: r.records}
	owner := supervise.Claim{Token: r.token, Project: "legion", Tree: r.issue.Tree, Issue: r.issue.Key, Role: claim.RoleArchitect, Generation: 1,
		ServingGeneration: 1, State: supervise.StateIdle, Step: supervise.StepRecord{At: stepped}}
	s := &supervision{cfg: config.Config{WorkerSilence: ownerBound, WorkerBackground: 4 * time.Hour}, log: quietLogger(),
		plan: plan{clock: &heldClock{at: at}}, supervisor: &supervisor{store: r.st}, applySweepFacts: apply, openRuns: w.openRuns}
	s.tellSilentPhaseWorkers(r.ctx, []supervise.Claim{owner})
}

func (r *acceptanceRig) deliver(at time.Time, publisher outboxNotices) {
	r.t.Helper()
	if err := r.runner(&heldClock{at: at}, publisher).RunOnce(r.ctx); err != nil {
		r.t.Fatalf("run the outbox at %s: %v", at.Format(time.RFC3339), err)
	}
}

func (r *acceptanceRig) runner(clock *heldClock, publisher outboxNotices) *outbox {
	r.t.Helper()
	sup, _ := newOutboxSupervisor(r.t, "legion", r.t.TempDir())
	if _, _, err := createPinnedForTest(r.t, sup, r.ctx, supervise.Claim{Token: r.token, Project: "legion", Tree: r.issue.Tree, Issue: r.issue.Key,
		Role: claim.RoleArchitect, Generation: 1, State: supervise.StateIdle, Session: "ses-owner"}, ""); err != nil {
		r.t.Fatalf("supervise the owner's claim: %v", err)
	}
	return ownerRunner(r.pool, r.records, publisher, sup, clock.Now)
}

type laterFinish struct {
	record.Store
	clock *heldClock
	by    time.Duration
}

func (s laterFinish) FinishOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) error {
	s.clock.advance(s.by)
	return s.Store.FinishOutbox(ctx, tx, id, leaseToken)
}

func (s laterFinish) FinishLeasedOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) error {
	s.clock.advance(s.by)
	return s.Store.FinishLeasedOutbox(ctx, tx, id, leaseToken)
}

func noticeEndedOf(t *testing.T, pool *store.Pool, key string, starts int64) time.Time {
	t.Helper()
	var at *time.Time
	if err := pool.QueryRow(context.Background(), `select owner_notice_ended_at from step_starts where issue = $1 and kind = 'step' and place = 5 and starts = $2`,
		key, starts).Scan(&at); err != nil {
		t.Fatalf("read the end of the owner-step of %s run %d: %v", key, starts, err)
	}
	if at == nil {
		return time.Time{}
	}
	return at.UTC()
}

func (r *acceptanceRig) queuedOwnerStep() (record.Notice, int64) {
	r.t.Helper()
	var id int64
	var payload []byte
	if err := r.pool.QueryRow(r.ctx, `select id, payload from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'owner-step'`,
		r.issue.Key).Scan(&id, &payload); err != nil {
		r.t.Fatalf("read the queued owner-step of %s: %v", r.issue.Key, err)
	}
	var queued record.Notice
	if err := json.Unmarshal(payload, &queued); err != nil {
		r.t.Fatalf("decode the queued owner-step of %s: %v", r.issue.Key, err)
	}
	published, key := queued.Published(id)
	source, _, ok := record.ParseOutboxKey(key)
	if !ok {
		r.t.Fatalf("the key %q of the queued owner-step names no row", key)
	}
	return published, source
}

func ownerStepOf(task string, starts int64, resends int) record.Notice {
	return record.Notice{Kind: record.OwnerStepNotice, Role: claim.RoleArchitect, Phase: phase.Accepting, Reason: "Accept the widget.",
		OwnerStep: &record.NoticeStep{Task: task, Kind: "step", Place: 5, Starts: starts}, Resends: resends}
}

func TestAnUnheardTellingIsToldOnceMoreAfterTheBound(t *testing.T) {
	t.Parallel()
	base := time.Now().UTC().Truncate(time.Second)
	stepped := base.Add(-3 * time.Hour)
	start := func(t *testing.T) *acceptanceRig {
		r := newOwnerRig(t, ownerAt{state: supervise.StateIdle, stepped: stepped, started: base.Add(-2 * time.Hour)})
		r.sweep(base, stepped)
		if told, _ := r.told(); told != 1 {
			t.Fatalf("the pass past the bound queued %d owner-steps, want one", told)
		}
		return r
	}
	toldOnceAfter := func(t *testing.T, r *acceptanceRig, ended time.Time) {
		t.Helper()
		if got := noticeEndedOf(t, r.pool, r.issue.Key, 1); !got.Equal(ended) {
			t.Fatalf("the run's notice ended at %s, want %s", got, ended)
		}
		r.sweep(ended.Add(ownerBound-time.Minute), stepped)
		if told, _ := r.told(); told != 0 {
			t.Fatalf("the pass within the bound of the notice's end queued %d owner-steps, want none", told)
		}
		r.sweep(ended.Add(ownerBound+time.Minute), stepped)
		if told, _ := r.told(); told != 1 || architectStarts(t, r.pool, r.issue.Key) != 0 {
			t.Fatalf("the pass past the bound of the notice's end queued %d owner-steps and %d starts, want one owner-step and no start",
				told, architectStarts(t, r.pool, r.issue.Key))
		}
		r.sweep(ended.Add(ownerBound+2*time.Minute), stepped)
		if told, _ := r.told(); told != 1 {
			t.Fatalf("the pass while the owner-step is queued left %d owner-steps, want the one", told)
		}
	}
	t.Run("a telling that reached no turn", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		at := base.Add(time.Minute)
		r.deliver(at, &outboxPublisher{})
		if told, _ := r.told(); told != 0 {
			t.Fatalf("%d owner-steps are queued after the publish, want none", told)
		}
		toldOnceAfter(t, r, at)
	})
	t.Run("a delayed finish", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		published := base.Add(time.Minute)
		clock := &heldClock{at: published}
		runner := r.runner(clock, &outboxPublisher{})
		runner.records = laterFinish{Store: r.records, clock: clock, by: ownerBound / 2}
		if err := runner.RunOnce(r.ctx); err != nil {
			t.Fatalf("run the outbox at %s: %v", published, err)
		}
		finished := published.Add(ownerBound / 2)
		r.sweep(published.Add(ownerBound), stepped)
		if told, _ := r.told(); told != 0 {
			t.Fatalf("the pass at the publish plus the bound queued %d owner-steps, want none: the notice ended at its finish", told)
		}
		toldOnceAfter(t, r, finished)
	})
	t.Run("a stale lease", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		stalled := claimDueOutboxRow(t, r.pool, r.records, base.Add(time.Minute))
		finished := stalled.LeaseUntil.Add(time.Second)
		r.deliver(finished, &outboxPublisher{})
		if told, _ := r.told(); told != 0 {
			t.Fatalf("%d owner-steps are queued after worker B's finish, want none", told)
		}
		if err := r.runner(&heldClock{at: finished.Add(ownerBound / 2)}, &outboxPublisher{}).finish(r.ctx, stalled); err != nil {
			t.Fatalf("worker A's late finish: %v", err)
		}
		toldOnceAfter(t, r, finished)
	})
}

func TestASilenceSweptWhileItsAcceptanceNoticeWaitsIsToldOnceItLeaves(t *testing.T) {
	t.Parallel()
	base := time.Now().UTC().Truncate(time.Second)
	stepped := base.Add(-3 * time.Hour)
	queued := func(t *testing.T) *acceptanceRig {
		r := newOwnerRig(t, ownerAt{state: supervise.StateIdle, stepped: stepped, started: base.Add(-2 * time.Hour)})
		enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, r.issue.Key, ownerStepOf(r.task, 1, 0), base.Add(-2*time.Hour)))
		return r
	}
	left := base.Add(time.Minute)
	toldOnceAfterTheEnd := func(t *testing.T, r *acceptanceRig) {
		t.Helper()
		r.sweep(left.Add(ownerBound-time.Minute), stepped)
		if told, _ := r.told(); told != 0 {
			t.Fatalf("the pass within the bound of the notice's end queued %d owner-steps, want none", told)
		}
		r.sweep(left.Add(ownerBound+time.Minute), stepped)
		if told, _ := r.told(); told != 1 || architectStarts(t, r.pool, r.issue.Key) != 0 {
			t.Fatalf("the pass past the bound of the notice's end queued %d owner-steps and %d starts, want one owner-step and no start",
				told, architectStarts(t, r.pool, r.issue.Key))
		}
	}
	t.Run("a pass while the notice waits", func(t *testing.T) {
		t.Parallel()
		r := queued(t)
		r.sweep(base, stepped)
		if told, _ := r.told(); told != 1 {
			t.Fatalf("the pass while the first owner-step is queued left %d owner-steps, want that one alone", told)
		}
		r.deliver(left, &outboxPublisher{})
		if told, _ := r.told(); told != 0 {
			t.Fatalf("%d owner-steps are queued after the first one left, want none", told)
		}
		toldOnceAfterTheEnd(t, r)
	})
	t.Run("a fact minted before the notice ended and applied after", func(t *testing.T) {
		t.Parallel()
		r := queued(t)
		minted := r.minted(base, stepped)
		if len(minted) != 1 {
			t.Fatalf("the sweep while the notice waits minted %+v, want the owner's silence", minted)
		}
		r.deliver(left, &outboxPublisher{})
		if _, err := intake.ApplyFact(r.ctx, r.pool, "supervise", minted[0].ID, minted[0].Fact, ownerEngine(t, r.st, r.records, left.Add(time.Minute))); err != nil {
			t.Fatalf("apply the delayed fact %s: %v", minted[0].ID, err)
		}
		if told, _ := r.told(); told != 0 {
			t.Fatalf("the fact minted before the notice ended and applied after it queued %d owner-steps, want none", told)
		}
		toldOnceAfterTheEnd(t, r)
	})
}

func TestARefusedNoticeIsToldOnceMoreAfterTheBound(t *testing.T) {
	t.Parallel()
	toldOnceMoreAfter := func(t *testing.T, r *acceptanceRig, stepped, ended time.Time, publisher *outboxPublisher) {
		t.Helper()
		publisher.refuseWith(nil)
		r.sweep(ended.Add(ownerBound-time.Minute), stepped)
		if told, _ := r.told(); told != 0 {
			t.Fatalf("the pass within the bound of the refusal queued %d owner-steps, want none", told)
		}
		r.sweep(ended.Add(ownerBound+time.Minute), stepped)
		if told, _ := r.told(); told != 1 || architectStarts(t, r.pool, r.issue.Key) != 0 {
			t.Fatalf("the pass past the bound of the refusal queued %d owner-steps and %d starts, want one owner-step and no start",
				told, architectStarts(t, r.pool, r.issue.Key))
		}
		before := len(publisher.publishes())
		r.deliver(ended.Add(ownerBound+2*time.Minute), publisher)
		published := publisher.publishes()
		if told, _ := r.told(); told != 0 || len(published) != before+1 || published[len(published)-1].message != "owner-step on LEGION-208" {
			t.Fatalf("after the cause cleared %d owner-steps are queued and the publishes are %+v, want the owner-step published", told, published[before:])
		}
	}
	for _, tc := range []struct {
		name    string
		refusal error
	}{
		{name: "403 publish_denied", refusal: fmt.Errorf("publish notice: listener returned 403 Forbidden: %w",
			notify.ErrPublishDenied{Message: "envoy: the message bus denied the publish under this listener's own permissions"})},
		{name: "403 capability", refusal: fmt.Errorf(`publish notice: listener returned 403 Forbidden: {"reason":"capability","holder":"ses-owner"}: %w`,
			notify.ErrRefusedByHolder{Holder: "ses-owner"})},
		{name: "504 receipt_timeout until its copies are spent", refusal: confirmedAnswer(notify.ReasonReceiptTimeout, "ses-owner")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := time.Now().UTC().Truncate(time.Second)
			stepped := base.Add(-3 * time.Hour)
			r := newOwnerRig(t, ownerAt{state: supervise.StateIdle, stepped: stepped, started: base.Add(-2 * time.Hour)})
			r.sweep(base, stepped)
			publisher := &outboxPublisher{err: tc.refusal}
			at := base.Add(time.Minute)
			for attempt := 0; ; attempt++ {
				if told, _ := r.told(); told == 0 {
					break
				}
				if attempt > len(noticeReholdDelays)+1 {
					t.Fatalf("the refused owner-step is still queued after %d attempts", attempt)
				}
				r.deliver(at, publisher)
				at = at.Add(time.Hour)
			}
			ended := noticeEndedOf(t, r.pool, r.issue.Key, 1)
			if ended.IsZero() {
				t.Fatal("the refused owner-step finished and marked no end of the run's notice")
			}
			toldOnceMoreAfter(t, r, stepped, ended, publisher)
		})
	}
	t.Run("504 receipt_timeout, the last copy's answer lost and its report late, so the copy sends its kept bytes again", func(t *testing.T) {
		t.Parallel()
		base := time.Now().UTC().Truncate(time.Second)
		stepped := base.Add(-3 * time.Hour)
		r := newOwnerRig(t, ownerAt{state: supervise.StateIdle, stepped: stepped, started: base.Add(-2 * time.Hour)})
		r.sweep(base, stepped)
		publisher := &outboxPublisher{err: confirmedAnswer(notify.ReasonReceiptTimeout, "ses-owner")}
		at := base.Add(time.Minute)
		for attempt := 0; ; attempt++ {
			if queued, _ := r.queuedOwnerStep(); queued.Resends == len(noticeReholdDelays) {
				break
			}
			if attempt > len(noticeReholdDelays) {
				t.Fatalf("the owner-step's last copy is not queued after %d attempts", attempt)
			}
			r.deliver(at, publisher)
			at = at.Add(time.Hour)
		}
		before := noticeEndedOf(t, r.pool, r.issue.Key, 1)
		publisher.refuseWith(errors.New(`Post "http://listener/v1/publish": read: connection reset by peer`))
		r.deliver(at, publisher)
		r.sweep(at.Add(time.Minute), stepped)
		if told, _ := r.told(); told != 1 {
			t.Fatalf("%d owner-steps are queued after the last copy's answer was lost and a pass, want that copy alone, waiting", told)
		}
		last, source := r.queuedOwnerStep()
		var encoded []byte
		if err := r.pool.QueryRow(r.ctx, `select first_publish from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'owner-step'`,
			r.issue.Key).Scan(&encoded); err != nil {
			t.Fatalf("read the first publish the last copy keeps: %v", err)
		}
		var kept record.FirstPublish
		if err := json.Unmarshal(encoded, &kept); err != nil || kept.DedupeKey == "" {
			t.Fatalf("the last copy keeps the first publish %s, want the one it sent: %v", encoded, err)
		}
		reported := reportedNotice{issue: r.issue.Key, notice: last, row: source, architect: r.token}
		if err := r.runner(&heldClock{at: at.Add(2 * time.Minute)}, publisher).reholdNotice(r.ctx, reported,
			notify.ReasonReceiptTimeout, "ses-owner"); err != nil {
			t.Fatalf("the late report of the last copy's publish: %v", err)
		}
		ended := at.Add(3 * time.Minute)
		sent := len(publisher.publishes())
		publisher.refuseWith(confirmedAnswer(notify.ReasonReceiptTimeout, "ses-owner"))
		r.deliver(ended, publisher)
		published := publisher.publishes()
		if len(published) != sent+1 {
			t.Fatalf("the last copy's run after the report published %+v, want its kept first publish once: its answer was lost, so the end leaves it that send", published[sent:])
		}
		if again := published[sent]; again.message != kept.Message || again.key != kept.DedupeKey ||
			!reflect.DeepEqual(again.payload, unmarked(json.RawMessage(kept.Payload))) {
			t.Fatalf("the last copy's run after the report published %+v, want its kept first publish %+v again", again, kept)
		}
		if got := noticeEndedOf(t, r.pool, r.issue.Key, 1); !got.Equal(ended) {
			t.Fatalf("the run's notice ended at %s, want %s, the last copy's finish after the report; the copy before it ended at %s", got, ended, before)
		}
		toldOnceMoreAfter(t, r, stepped, ended, publisher)
	})
}

type endShape int

const (
	endAtOwn endShape = iota
	endAtLingering
	endAtHeld
	endAtUnroutable
	endAtChild
)

type endCase struct {
	ownerBase
	sup       *supervisor
	key       string
	architect claim.Token
	clock     *heldClock
}

func newEndCase(t *testing.T, shape endShape, state supervise.ClaimState, starts int64) *endCase {
	t.Helper()
	root, child := ownerRoot(phase.Accepting, "needs_review"), ownerChild()
	var issues []record.Issue
	key := root.Key
	switch shape {
	case endAtOwn:
		issues = []record.Issue{root}
	case endAtHeld:
		root.Phase, root.Hold = phase.Held, &record.Hold{From: phase.Accepting, Reason: record.HoldEscalated}
		issues = []record.Issue{root}
	case endAtLingering:
		linger := time.Now().UTC().Add(time.Hour)
		root.Phase, root.Status, root.LingerUntil = phase.Done, "done", &linger
		issues, key = []record.Issue{root, child}, child.Key
	case endAtUnroutable:
		child.Tree, child.Parent = "LEGION-900", new("LEGION-900")
		issues, key = []record.Issue{child}, child.Key
	case endAtChild:
		root.Phase, root.Status = phase.Implementing, "in_progress"
		issues, key = []record.Issue{root, child}, child.Key
	}
	base := newOwnerBase(t, issues...)
	architect := mustClaimToken(t, key, claim.RoleArchitect)
	for run := int64(1); run <= starts; run++ {
		status := record.RunEnded
		if run == starts {
			status = record.RunOpen
		}
		seedAcceptanceRun(t, base.pool, key, "default", run, architect, status, base.at.Add(-time.Hour))
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	if state != "" {
		if _, _, err := createPinnedForTest(t, sup, base.ctx, supervise.Claim{Token: architect, Project: "legion", Tree: root.Key, Issue: key, Role: claim.RoleArchitect,
			Generation: 1, State: state, Session: "ses-owner"}, ""); err != nil {
			t.Fatalf("supervise %s's architect: %v", key, err)
		}
	}
	return &endCase{ownerBase: base, sup: sup, key: key, architect: architect, clock: &heldClock{at: base.at}}
}

func (c *endCase) deliver(notice record.Notice, publisher outboxNotices) {
	c.t.Helper()
	enqueueOutbox(c.t, c.pool, c.records, mustOutboxRow(c.t, c.key, notice, c.at.Add(-time.Minute)))
	if err := ownerRunner(c.pool, c.records, publisher, c.sup, c.clock.Now).RunOnce(context.Background()); err != nil {
		c.t.Fatalf("run the outbox: %v", err)
	}
	if rows := outboxRows(c.t, c.pool); rows != 0 {
		c.t.Fatalf("%d rows are left after the owner-step's end, want none", rows)
	}
}

func (c *endCase) rehold() {
	c.t.Helper()
	reported := reportedNotice{issue: c.key, notice: ownerStepOf("default", 1, 0), row: 1, architect: c.architect}
	if err := ownerRunner(c.pool, c.records, &outboxPublisher{}, c.sup, c.clock.Now).reholdNotice(context.Background(), reported,
		notify.ReasonReceiptTimeout, "ses-owner"); err != nil {
		c.t.Fatalf("re-hold the owner-step: %v", err)
	}
	if rows := outboxRows(c.t, c.pool); rows != 0 {
		c.t.Fatalf("%d rows are queued after the report, want no copy", rows)
	}
}

func TestEveryEndOfAnOwnerStepRowMarksTheEndOfItsNotice(t *testing.T) {
	t.Parallel()
	denied := fmt.Errorf("publish notice: listener returned 403 Forbidden: %w", notify.ErrPublishDenied{Message: "envoy: the message bus denied the publish"})
	endsAt := func(publisher outboxNotices) func(c *endCase) time.Time {
		return func(c *endCase) time.Time {
			c.deliver(ownerStepOf("default", 1, 0), publisher)
			return c.at
		}
	}
	for _, tc := range []struct {
		name   string
		shape  endShape
		state  supervise.ClaimState
		starts int64
		end    func(c *endCase) time.Time
	}{
		{name: "the telling, finished half the bound after its publish", shape: endAtOwn, state: supervise.StateIdle, starts: 1,
			end: func(c *endCase) time.Time {
				c.records = laterFinish{Store: c.records, clock: c.clock, by: ownerBound / 2}
				c.deliver(ownerStepOf("default", 1, 0), &outboxPublisher{})
				return c.at.Add(ownerBound / 2)
			}},
		{name: "(a) the last copy of a receipt_timeout re-send", shape: endAtOwn, state: supervise.StateIdle, starts: 1,
			end: func(c *endCase) time.Time {
				c.deliver(ownerStepOf("default", 1, len(noticeReholdDelays)), &outboxPublisher{err: confirmedAnswer(notify.ReasonReceiptTimeout, "ses-owner")})
				return c.at
			}},
		{name: "(b) a copy whose architect stopped with its finished tree, reported after its row finished", shape: endAtLingering, starts: 1,
			end: func(c *endCase) time.Time {
				c.deliver(ownerStepOf("default", 1, 0), &outboxPublisher{})
				c.clock.advance(time.Hour)
				c.rehold()
				return c.at
			}},
		{name: "(j) a waiting copy whose architect stopped with its finished tree, reported while it waits", shape: endAtLingering, starts: 1,
			end: func(c *endCase) time.Time {
				copied := ownerStepOf("default", 1, 1)
				copied.ResendOf = 1
				enqueueOutbox(c.t, c.pool, c.records, mustOutboxRow(c.t, c.key, copied, c.at.Add(time.Hour)))
				runner := ownerRunner(c.pool, c.records, &outboxPublisher{}, c.sup, c.clock.Now)
				c.clock.advance(time.Minute)
				reported := reportedNotice{issue: c.key, notice: ownerStepOf("default", 1, 1), row: 1, architect: c.architect}
				if err := runner.reholdNotice(context.Background(), reported, notify.ReasonReceiptTimeout, "ses-owner"); err != nil {
					c.t.Fatalf("the report of the copy's publish: %v", err)
				}
				c.clock.advance(time.Minute)
				if err := runner.RunOnce(context.Background()); err != nil {
					c.t.Fatalf("run the outbox: %v", err)
				}
				if rows := outboxRows(c.t, c.pool); rows != 0 {
					c.t.Fatalf("%d rows are left after the copy's run, want none", rows)
				}
				return c.clock.Now()
			}},
		{name: "(c) a holder that refuses the delivery mode", shape: endAtOwn, state: supervise.StateIdle, starts: 1,
			end: endsAt(&outboxPublisher{err: fmt.Errorf("publish notice: listener returned 403 Forbidden: %w", notify.ErrRefusedByHolder{Holder: "ses-owner"})})},
		{name: "(d) NATS denies the listener the forward", shape: endAtOwn, state: supervise.StateIdle, starts: 1,
			end: endsAt(&outboxPublisher{err: denied})},
		{name: "(e) no holder, and the architect will not hold its role again", shape: endAtOwn, state: supervise.StateFailed, starts: 1,
			end: endsAt(&outboxPublisher{err: fmt.Errorf("publish notice: listener returned 404 Not Found: %w", notify.ErrNoHolder)})},
		{name: "(f) an issue with no architect", shape: endAtUnroutable, starts: 1, end: endsAt(&outboxPublisher{})},
		{name: "(g) an architect stopped with its finished tree", shape: endAtLingering, starts: 1, end: endsAt(&outboxPublisher{})},
		{name: "(h) a step that no longer runs", shape: endAtHeld, state: supervise.StateIdle, starts: 1, end: endsAt(&outboxPublisher{})},
		{name: "(i) the listener refuses the message itself", shape: endAtOwn, state: supervise.StateIdle, starts: 1,
			end: endsAt(&outboxPublisher{err: fmt.Errorf("publish notice: listener returned 413 Request Entity Too Large: %w",
				notify.ErrMessageRefused{Status: 413, Message: "too large to publish whole: an envelope of 1114573 bytes against the server's max payload of 1048576 bytes"})})},
		{name: "a stale notice of run 1 after run 2 started", shape: endAtOwn, state: supervise.StateIdle, starts: 2,
			end: func(c *endCase) time.Time {
				c.deliver(ownerStepOf("default", 1, 0), &outboxPublisher{err: denied})
				return time.Time{}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newEndCase(t, tc.shape, tc.state, tc.starts)
			want := tc.end(c)
			if got := noticeEndedOf(t, c.pool, c.key, tc.starts); !got.Equal(want) {
				t.Fatalf("owner_notice_ended_at of run %d of %s is %s after the end, want %s", tc.starts, c.key, got, want)
			}
		})
	}
}

func TestAChildsOwnerStepWaitsForItsOwnArchitect(t *testing.T) {
	t.Parallel()
	c := newEndCase(t, endAtChild, supervise.StateSuspended, 1)
	rootArchitect := mustClaimToken(t, "LEGION-208", claim.RoleArchitect)
	superviseRoot := func(sup *supervisor) {
		if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: rootArchitect, Project: "legion", Tree: "LEGION-208",
			Issue: "LEGION-208", Role: claim.RoleArchitect, Generation: 1, State: supervise.StateIdle, Session: "ses-root"}, ""); err != nil {
			t.Fatalf("supervise the root's architect: %v", err)
		}
	}
	superviseRoot(c.sup)
	enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key, ownerStepOf("default", 1, 0), c.at.Add(-time.Minute)))
	own := notify.RoleTopicPrefix + string(c.architect)
	publisher := &outboxPublisher{err: fmt.Errorf("publish notice: listener returned 404 Not Found: %w", notify.ErrNoHolder)}
	if err := ownerRunner(c.pool, c.records, publisher, c.sup, c.clock.Now).RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	if topics, rows := publisher.topics(), outboxRows(t, c.pool); !slices.Equal(topics, []string{own}) || rows != 1 {
		t.Fatalf("while the child's own architect holds no role the outbox published to %q and holds %d rows, want one publish to %s and the row waiting",
			topics, rows, own)
	}

	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	superviseRoot(sup)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: c.architect, Project: "legion", Tree: "LEGION-208", Issue: c.key,
		Role: claim.RoleArchitect, Generation: 1, State: supervise.StateIdle, Session: "ses-owner"}, ""); err != nil {
		t.Fatalf("supervise the child's own architect: %v", err)
	}
	c.sup = sup
	c.clock.advance(time.Hour)
	publisher.refuseWith(nil)
	if err := ownerRunner(c.pool, c.records, publisher, c.sup, c.clock.Now).RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	published := publisher.publishes()
	if len(published) != 2 || published[1].topic != own || published[1].message != "owner-step on "+c.key {
		t.Fatalf("once the child's own architect runs the outbox published %+v, want the owner-step on %s to %s", published, c.key, own)
	}
	if rows := outboxRows(t, c.pool); rows != 0 {
		t.Fatalf("%d rows are left after the publish, want none", rows)
	}
}

func TestAReleasedOwnersBackstopWaitsOutTheSilenceBound(t *testing.T) {
	t.Parallel()
	base := time.Now().UTC().Truncate(time.Second)
	since := base.Add(-5 * time.Minute)
	r := newOwnerRig(t, ownerAt{state: supervise.StateSuspended, by: supervise.SuspendedByReleased, stepped: since, started: since})
	r.releaseWith(10 * time.Minute)
	r.fire(base.Add(10 * time.Minute))
	if told, wakes := r.told(); told != 0 || wakes != 0 {
		t.Fatalf("the fire before the silence bound queued %d owner-steps and %d wakes, want none", told, wakes)
	}
	again := r.backstops()
	if len(again) != 1 {
		t.Fatalf("after the fire the owner has the open backstops %v, want the one armed again", again)
	}
	bound := since.Add(ownerBound)
	for _, due := range again {
		if !due.Equal(bound) {
			t.Fatalf("the backstop is armed again for %s, want the end of the silence bound %s", due, bound)
		}
	}
	r.fire(bound.Add(time.Minute))
	if told, wakes := r.told(); told != 1 || wakes != 1 {
		t.Fatalf("the fire past the silence bound queued %d owner-steps and %d wakes, want one of each", told, wakes)
	}
}

type upgradeRig struct {
	ownerBase
	st    *store.Store
	own   claim.Token
	above claim.Token
}

const upgradeChild = "LEGION-209"

func newUpgradeRig(t *testing.T, state supervise.ClaimState, agentIsAbove bool) *upgradeRig {
	t.Helper()
	root, child := ownerRoot(phase.Implementing, "in_progress"), ownerChild()
	base, old := ownerBaseBeforeRuns(t, root, child)
	r := &upgradeRig{ownerBase: base, own: mustClaimToken(t, upgradeChild, claim.RoleArchitect),
		above: mustClaimToken(t, root.Key, claim.RoleArchitect)}
	agent := r.own
	if agentIsAbove {
		agent = r.above
	}
	place := record.StepPlace{Task: "default", Kind: record.PlaceStep, Place: 5}
	if _, err := r.pool.Exec(r.ctx, `insert into step_starts (issue, task, kind, place, starts, agent, run, started_at, record)
		values ($1, 'default', 'step', 5, 1, $2, 'open', $3, jsonb_build_object(
			'id', $4::text, 'task', 'default', 'step', 5, 'kind', 'step', 'role', 'architect',
			'agent', $2::text, 'generation', 1, 'started_at', $3::timestamptz))`,
		upgradeChild, string(agent), r.at.Add(-time.Hour), workflow.StepID(upgradeChild, 1, place, 1)); err != nil {
		t.Fatalf("seed the earlier writer's acceptance: %v", err)
	}
	if _, err := old.Migrate(r.ctx); err != nil {
		t.Fatalf("upgrade the earlier writer's acceptance: %v", err)
	}
	r.st = outboxTreeStore(t, r.pool, root.Key)
	putOwnerClaim(t, r.st, r.own, root.Key, upgradeChild, state, "", "ses-child")
	return r
}

func (r *upgradeRig) boot(at time.Time) {
	r.t.Helper()
	w := &workflowRuntime{pool: r.pool, dispatchProject: "LEGION", log: quietLogger(), handlers: []intake.Handler{ownerEngine(r.t, r.st, r.records, at)}}
	if err := w.repairOwnersAcceptances(r.ctx); err != nil {
		r.t.Fatalf("repair the owners' acceptances at the boot at %s: %v", at, err)
	}
}

func (r *upgradeRig) repairsApplied() int {
	r.t.Helper()
	var applied int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from processed_events where source = 'daemon'
		and event_id like 'owners-acceptance-repair:%'`).Scan(&applied); err != nil {
		r.t.Fatalf("count the repairs processed_events holds: %v", err)
	}
	return applied
}

func (r *upgradeRig) ownerSteps() []record.Notice {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select payload from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'owner-step' order by id`, upgradeChild)
	if err != nil {
		r.t.Fatalf("read the child's owner-steps: %v", err)
	}
	defer rows.Close()
	var notices []record.Notice
	for rows.Next() {
		var payload []byte
		var notice record.Notice
		if err := rows.Scan(&payload); err != nil || json.Unmarshal(payload, &notice) != nil {
			r.t.Fatalf("read an owner-step of the child: %v", err)
		}
		notices = append(notices, notice)
	}
	return notices
}

func (r *upgradeRig) stepRecords() map[string]record.StepRecord {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select payload from outbox where issue = $1 and kind = 'step_record' order by id`, upgradeChild)
	if err != nil {
		r.t.Fatalf("read the child's step records: %v", err)
	}
	defer rows.Close()
	records := map[string]record.StepRecord{}
	for rows.Next() {
		var payload []byte
		var write record.StepRecord
		if err := rows.Scan(&payload); err != nil || json.Unmarshal(payload, &write) != nil {
			r.t.Fatalf("read a step record of the child: %v", err)
		}
		if write.Step != 5 {
			continue
		}
		if kept, ok := records[write.ID]; ok && write.EndedAt == nil {
			write = kept
		}
		records[write.ID] = write
	}
	return records
}

func TestAnAcceptanceTheReleaseBeforeNamedForTheArchitectAboveIsTheOwnersAfterTheUpgrade(t *testing.T) {
	t.Parallel()
	r := newUpgradeRig(t, supervise.StateIdle, true)
	r.boot(r.at)
	latest, err := func() (record.Run, error) {
		var latest record.Run
		err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			latest, _, err = r.records.LatestRun(ctx, tx, upgradeChild, record.StepPlace{Task: "default", Kind: "step", Place: 5})
			return err
		})
		return latest, err
	}()
	if err != nil || latest.Ref.Starts() != 2 || latest.Mark != record.RunOpen || latest.Claim != r.own {
		t.Fatalf("after the boot the acceptance's latest run is %+v (%v), want run 2 open under %s", latest, err, r.own)
	}
	engine := ownerEngine(t, r.st, r.records, r.at)
	if told := r.ownerSteps(); len(told) != 1 || told[0].OwnerStep == nil || told[0].OwnerStep.Starts != 2 ||
		told[0].Reason != resumeTaskOf(t, r.pool, engine, upgradeChild) {
		t.Fatalf("the boot told the owner-steps %+v, want one of run 2 with the task of the acceptance", told)
	}
	r.boot(r.at.Add(time.Minute))
	if told := r.ownerSteps(); len(told) != 1 {
		t.Fatalf("a later boot's repair left the owner-steps %+v, want the one", told)
	}
	if applied := r.repairsApplied(); applied != 1 {
		t.Fatalf("processed_events holds %d applications of the repair after two boots, want one: a later boot applies nothing", applied)
	}
	var entry record.StepEntry
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		entry, err = openStepNow(ctx, tx, r.records, upgradeChild)
		return err
	}); err != nil {
		t.Fatalf("read the open step of the child: %v", err)
	}
	result, err := intake.ApplyFact(r.ctx, r.pool, "api", "sign-off", intake.SignOff{Issue: upgradeChild, By: r.own, Generation: 1, Entry: entry}, engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("the sign-off of the child by its own architect = %+v, %v; want it taken", result.Refusal, err)
	}
	place := record.StepPlace{Task: "default", Kind: "step", Place: 5}
	records := r.stepRecords()
	one, two := records[workflow.StepID(upgradeChild, 1, place, 1)], records[workflow.StepID(upgradeChild, 1, place, 2)]
	if len(records) != 2 || one.Agent != string(r.above) || one.Result == nil || *one.Result != string(workflow.ResultStopped) ||
		two.Agent != string(r.own) || two.Result == nil || *two.Result != string(workflow.ResultPassed) {
		t.Fatalf("Dispatch holds the step records %+v, want run 1 of the root's architect ended stopped and run 2 of the child's own architect ended passed", records)
	}
}

func TestAnOwnerTheReleaseBeforeLeftFailedIsStartedAgainAtTheUpgrade(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  record.StepRun
		told int
	}{
		{name: "an open run", run: record.RunOpen, told: 1},
		{name: "a run that ended", run: record.RunEnded, told: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newUpgradeRig(t, supervise.StateFailed, false)
			if _, err := r.pool.Exec(r.ctx, `update step_starts set run = $1 where issue = $2`, string(tc.run), upgradeChild); err != nil {
				t.Fatalf("set the run of the child's acceptance: %v", err)
			}
			r.boot(r.at)
			told := r.ownerSteps()
			if starts := architectStarts(t, r.pool, upgradeChild); starts != 1 || len(told) != tc.told {
				t.Fatalf("the boot queued %d starts and the owner-steps %+v, want one start and %d owner-steps", starts, told, tc.told)
			}
			if tc.told == 1 && (told[0].OwnerStep == nil || told[0].OwnerStep.Starts != 1 ||
				told[0].Reason != resumeTaskOf(t, r.pool, ownerEngine(t, r.st, r.records, r.at), upgradeChild)) {
				t.Fatalf("the boot told the owner-step %+v, want one of run 1 with the task of the acceptance", told[0])
			}
			r.boot(r.at.Add(time.Minute))
			r.boot(r.at.Add(2 * time.Minute))
			if starts, again := architectStarts(t, r.pool, upgradeChild), r.ownerSteps(); starts != 1 || len(again) != tc.told {
				t.Fatalf("later boots left %d starts and the owner-steps %+v, want the one start and %d owner-steps", starts, again, tc.told)
			}
		})
	}
}
