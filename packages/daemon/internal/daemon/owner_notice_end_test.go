package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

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

func ownerStepOf(task string, starts int64) record.Notice {
	return record.Notice{Kind: record.OwnerStepNotice, Role: claim.RoleArchitect, Phase: phase.Accepting, Reason: "Accept the widget.",
		OwnerStep: &record.NoticeStep{Task: task, Kind: "step", Place: 5, Starts: starts}}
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

func TestEveryEndOfAnOwnerStepRowMarksTheEndOfItsNotice(t *testing.T) {
	t.Parallel()
	denied := fmt.Errorf("publish notice: listener returned 403 Forbidden: %w", notify.ErrPublishDenied{Message: "envoy: the message bus denied the publish"})
	for _, tc := range []struct {
		name         string
		shape        endShape
		state        supervise.ClaimState
		starts       int64
		refusal      error
		take         bool
		fallback     bool
		waitForBound bool
	}{
		{name: "the telling, finished half the bound after its publish", shape: endAtOwn, state: supervise.StateIdle, starts: 1, take: true},
		{name: "a holder that refuses the delivery mode", shape: endAtOwn, state: supervise.StateIdle, starts: 1, fallback: true,
			refusal: fmt.Errorf("publish notice: listener returned 403 Forbidden: %w", notify.ErrRefusedByHolder{Holder: "ses-owner"})},
		{name: "NATS denies the listener the forward", shape: endAtOwn, state: supervise.StateIdle, starts: 1, fallback: true, refusal: denied},
		{name: "the architect will not hold its role again", shape: endAtOwn, state: supervise.StateFailed, starts: 1, fallback: true, refusal: notify.ErrNoHolder},
		{name: "an issue with no architect", shape: endAtUnroutable, starts: 1, fallback: true},
		{name: "an architect stopped with its finished tree", shape: endAtLingering, starts: 1, fallback: true},
		{name: "the listener refuses the message itself", shape: endAtOwn, state: supervise.StateIdle, starts: 1, fallback: true,
			refusal: fmt.Errorf("publish notice: listener returned 413 Request Entity Too Large: %w",
				notify.ErrMessageRefused{Status: 413, Message: "too large to publish whole: an envelope of 1114573 bytes against the server's max payload of 1048576 bytes"})},
		{name: "no take before the notice bound", shape: endAtOwn, state: supervise.StateIdle, starts: 1, fallback: true, waitForBound: true,
			refusal: confirmedAnswer(notify.ReasonReceiptTimeout, "ses-owner")},
		{name: "a step that no longer runs", shape: endAtHeld, state: supervise.StateIdle, starts: 1},
		{name: "a stale notice of run 1 after run 2 started", shape: endAtOwn, state: supervise.StateIdle, starts: 2, refusal: denied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newEndCase(t, tc.shape, tc.state, tc.starts)
			enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key, ownerStepOf("default", 1), c.at.Add(-time.Minute)))
			row := noticeRowID(t, c.pool)
			key := rowKey(t, c.pool, row)
			publisher := &outboxPublisher{err: tc.refusal}
			runner := ownerRunner(c.pool, c.records, publisher, c.sup, c.clock.Now)
			outputs := captureNoticeOutputs(t, runner)
			if tc.take {
				runner.records = laterFinish{Store: c.records, clock: c.clock, by: ownerBound / 2}
			}
			runOnce(t, runner)

			want := c.at
			if tc.take || tc.waitForBound {
				if rows, ended := outboxRows(t, c.pool), noticeEndedOf(t, c.pool, c.key, 1); rows != 1 || !ended.IsZero() {
					t.Fatalf("before a take or fallback, the outbox holds %d rows and the owner-step ended at %s; want one row and no end", rows, ended)
				}
				outputs.requireCount(t, c.key, 0)
			}
			switch {
			case tc.take:
				delivered := deliveredBy(publisher)
				if len(delivered) != 1 || delivered[0].key != key || delivered[0].topic != notify.RoleTopicPrefix+string(c.architect) {
					t.Fatalf("the listener stored %+v, want the owner-step under %s for %s once", delivered, key, c.architect)
				}
				sessionsTakeDelivered(t, runner, delivered, c.clock.Now())
				want = c.at.Add(ownerBound / 2)
			case tc.waitForBound:
				retryAfter := fault.BackoffMost + time.Second
				c.clock.advance(retryAfter)
				runOnce(t, runner)
				if keys := publisher.keys(); !slices.Equal(keys, []string{key, key}) {
					t.Fatalf("the original publish and its retry used keys %q, want %q twice", keys, key)
				}
				c.clock.advance(time.Hour + time.Minute - retryAfter)
				runOnce(t, runner)
				outputs.requireCount(t, c.key, 0)
				c.clock.advance(time.Hour)
				runOnce(t, runner)
				want = c.clock.Now()
			case tc.starts == 2:
				want = time.Time{}
			}
			if !tc.take && len(deliveredBy(publisher)) != 0 {
				t.Fatal("the listener accepted a publish in a case without delivery")
			}
			if rows := outboxRows(t, c.pool); rows != 0 {
				t.Fatalf("%d rows are left after the owner-step's end, want none", rows)
			}
			if got := noticeEndedOf(t, c.pool, c.key, tc.starts); !got.Equal(want) {
				t.Fatalf("owner_notice_ended_at of run %d of %s is %s after the end, want %s", tc.starts, c.key, got, want)
			}
			var session string
			if err := c.pool.QueryRow(c.ctx, `select owner_told_session from step_starts where issue = $1 and kind = 'step' and place = 5 and starts = $2`,
				c.key, tc.starts).Scan(&session); err != nil {
				t.Fatalf("read the session credited with taking the owner-step: %v", err)
			}
			wantSession := ""
			if tc.take {
				wantSession = "ses-owner"
			}
			if session != wantSession {
				t.Fatalf("the owner-step credited session %q, want %q", session, wantSession)
			}
			wantPosts := 0
			if tc.fallback {
				wantPosts = 1
			}
			posts := outputs.requireCount(t, c.key, wantPosts)
			if tc.fallback && (!strings.Contains(posts[0], "owner-step: ") || !strings.HasSuffix(posts[0], fmt.Sprintf("<!-- legion-outbox:%d -->", row))) {
				t.Fatalf("fallback did not carry the owner-step from row %d: %q", row, posts)
			}
			attempts := len(publisher.publishes())
			publisher.refuseWith(nil)
			c.clock.advance(noticeBound)
			runOnce(t, runner)
			if later := len(publisher.publishes()); later != attempts {
				t.Fatalf("after the owner-step ended, the outbox attempted %d more publishes, want none", later-attempts)
			}
			outputs.requireCount(t, c.key, wantPosts)
		})
	}
}

func TestAStaleOwnerStepDoesNotBorrowItsSiblingsAcceptance(t *testing.T) {
	t.Parallel()
	c := newEndCase(t, endAtOwn, supervise.StateIdle, 1)
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 5}
	version := record.PlanVersion{Issue: c.key, Generation: 1, Version: 1, ArtifactID: "two-owner-steps",
		Source: record.PlanSourceOwner, GivenBy: c.architect, GivenAt: c.at.Add(-time.Hour)}
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, id := range []string{"a", "b"} {
		tasks = append(tasks, record.PlanTask{Issue: c.key, Generation: 1, Task: id, PlanVersion: 1,
			BlockText: "Work on " + id, State: record.TaskRunning, Place: place})
		for _, step := range record.TodaysSteps {
			step.Issue, step.Generation, step.Task = c.key, 1, id
			steps = append(steps, step)
		}
	}
	tasks = append(tasks, record.PlanTask{Issue: c.key, Generation: 1, Task: "join", PlanVersion: 1,
		BlockText: "Join the two changes.", State: record.TaskWaiting, Needs: []string{"a", "b"}, Merges: true})
	steps = append(steps, record.PlanStep{Issue: c.key, Generation: 1, Task: "join", Position: 1, Role: "tester", Type: "testing"})
	var runs [2]record.Run
	if err := store.Transact(t.Context(), c.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := seedRunningPlan(ctx, tx, c.records, version, tasks, steps, nil,
			map[string]claim.Token{"a": c.architect, "b": c.architect}); err != nil {
			return err
		}
		for i, task := range []string{"a", "b"} {
			run, found, err := c.records.LatestRun(ctx, tx, c.key, record.StepPlace{Task: task, Kind: place.Kind, Place: place.Position})
			if err != nil || !found || run.Mark != record.RunOpen || run.Ref.Generation() != 1 || run.Ref.Starts() != 1 ||
				run.Role != claim.RoleArchitect || run.Claim != c.architect {
				return fmt.Errorf("seeded acceptance of task %s = %+v (%t, %v), want its open run 1 under the owner", task, run, found, err)
			}
			runs[i] = run
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	stale := ownerStepOf("a", 1)
	enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key, stale, c.at.Add(-time.Minute)))
	if err := store.Transact(t.Context(), c.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, ended, err := c.records.EndRun(ctx, tx, runs[0].Ref, ""); err != nil || !ended {
			return fmt.Errorf("end task a's acceptance before the outbox reads it: ended %t, error %v", ended, err)
		}
		return c.records.MoveTask(ctx, tx, runs[0].Ref.Task(), place, record.TaskPassed)
	}); err != nil {
		t.Fatal(err)
	}
	if got := readIssue(t, c.pool, c.key); got.Phase != phase.Accepting || got.Hold != nil || got.ChildrenWait != nil {
		t.Fatalf("issue standing = %s, hold %+v, child wait %+v; want unheld acceptance", got.Phase, got.Hold, got.ChildrenWait)
	}

	publisher := &outboxPublisher{}
	if err := ownerRunner(c.pool, c.records, publisher, c.sup, c.clock.Now).RunOnce(t.Context()); err != nil {
		t.Fatalf("deliver stale owner-step: %v", err)
	}
	if published := publisher.publishes(); len(published) != 0 {
		t.Errorf("stale owner-step published %+v while task b was accepting; want no publish", published)
	}
	if rows := outboxRows(t, c.pool); rows != 0 {
		t.Fatalf("stale owner-step left %d outbox rows; want no wait, retry, start or Dispatch write", rows)
	}
	if err := store.Transact(t.Context(), c.pool, func(ctx context.Context, tx pgx.Tx) error {
		ended, found, err := c.records.Run(ctx, tx, runs[0].Ref)
		if err != nil || !found || ended.Mark != record.RunEnded || !ended.NoticeEndedAt.IsZero() || ended.OwnerTold != (record.OwnerTold{}) {
			t.Errorf("task a after its stale notice = %+v (%t, %v); want the ended run left unmarked", ended, found, err)
		}
		live, found, err := c.records.Run(ctx, tx, runs[1].Ref)
		if err != nil || !found || live.Mark != record.RunOpen || live.OwnerTold != (record.OwnerTold{}) || !live.NoticeEndedAt.IsZero() {
			return fmt.Errorf("task b after task a's notice = %+v (%t, %v); want the original open, untold run", live, found, err)
		}
		plan, err := c.records.Plan(ctx, tx, c.key, 1)
		if err != nil {
			return err
		}
		a, hasA := plan.TaskOf("a")
		b, hasB := plan.TaskOf("b")
		if !hasA || a.State != record.TaskPassed || !hasB || b.State != record.TaskRunning || b.Place != place {
			return fmt.Errorf("task standing after the stale notice: a = %+v, b = %+v; want a passed and b still accepting", a, b)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	current := ownerStepOf("b", 1)
	publisher = &outboxPublisher{}
	enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key, current, c.at.Add(-time.Minute)))
	runner := ownerRunner(c.pool, c.records, publisher, c.sup, c.clock.Now)
	runOnce(t, runner)
	published := publisher.publishes()
	if len(published) != 1 || published[0].topic != notify.RoleTopicPrefix+string(c.architect) {
		t.Fatalf("current owner-step sent %+v, want one publish to the owner", published)
	}
	if got, ok := published[0].payload.(record.Notice); !ok || got.OwnerStep == nil || *got.OwnerStep != *current.OwnerStep {
		t.Fatalf("published payload = %+v, want task b's own step and attempt %+v", published[0].payload, current.OwnerStep)
	}
	sessionsTakeDelivered(t, runner, published, c.clock.Now())
	if rows := outboxRows(t, c.pool); rows != 0 {
		t.Fatalf("current owner-step left %d outbox rows after its take, want none", rows)
	}
}

func TestAChildsOwnerStepWaitsForItsOwnArchitect(t *testing.T) {
	t.Parallel()
	rootArchitect := mustClaimToken(t, "LEGION-208", claim.RoleArchitect)
	superviseRoot := func(t *testing.T, sup *supervisor) {
		t.Helper()
		if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: rootArchitect, Project: "legion", Tree: "LEGION-208",
			Issue: "LEGION-208", Role: claim.RoleArchitect, Generation: 1, State: supervise.StateIdle, Session: "ses-root"}, ""); err != nil {
			t.Fatalf("supervise the root's architect: %v", err)
		}
	}
	t.Run("its own architect suspended by the operator", func(t *testing.T) {
		t.Parallel()
		c := newEndCase(t, endAtChild, supervise.StateSuspended, 1)
		superviseRoot(t, c.sup)
		enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key, ownerStepOf("default", 1), c.at.Add(-time.Minute)))
		row := noticeRowID(t, c.pool)
		publisher := &outboxPublisher{}
		runner := ownerRunner(c.pool, c.records, publisher, c.sup, c.clock.Now)
		outputs := captureNoticeOutputs(t, runner)
		runOnce(t, runner)
		if topics, rows, ended := publisher.topics(), outboxRows(t, c.pool), noticeEndedOf(t, c.pool, c.key, 1); len(topics) != 0 || rows != 0 || !ended.Equal(c.at) {
			t.Fatalf("while the child's architect is suspended, the outbox published to %q, holds %d rows and ended at %s; want no publish, no row and an end at %s",
				topics, rows, ended, c.at)
		}
		c.clock.advance(noticeBound)
		runOnce(t, runner)
		posts := outputs.requireCount(t, c.key, 1)
		if !strings.Contains(posts[0], "owner-step: ") || !strings.HasSuffix(posts[0], record.MessageMarker(row)) || len(publisher.publishes()) != 0 {
			t.Fatalf("the outbox wrote %q on %s and published %+v; want only the issue post for row %d", posts, c.key, publisher.publishes(), row)
		}
		outputs.requireCount(t, "LEGION-208", 0)
	})
	t.Run("its own architect temporarily has no holder", func(t *testing.T) {
		t.Parallel()
		c := newEndCase(t, endAtChild, supervise.StateIdle, 1)
		superviseRoot(t, c.sup)
		enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key, ownerStepOf("default", 1), c.at.Add(-time.Minute)))
		key := rowKey(t, c.pool, noticeRowID(t, c.pool))
		own := notify.RoleTopicPrefix + string(c.architect)
		publisher := &outboxPublisher{err: notify.ErrNoHolder}
		runner := ownerRunner(c.pool, c.records, publisher, c.sup, c.clock.Now)
		outputs := captureNoticeOutputs(t, runner)
		runOnce(t, runner)
		if topics, rows := publisher.topics(), outboxRows(t, c.pool); !slices.Equal(topics, []string{own}) || rows != 1 {
			t.Fatalf("without its own holder, the outbox published to %q and holds %d rows; want one publish to %s and the row waiting", topics, rows, own)
		}
		outputs.requireCount(t, c.key, 0)

		publisher.refuseWith(nil)
		c.clock.advance(fault.BackoffMost + time.Second)
		runOnce(t, runner)
		published := publisher.publishes()
		if len(published) != 2 {
			t.Fatalf("once the child's own architect holds the role, the outbox has published %+v; want the original attempt and one retry", published)
		}
		for _, sent := range published {
			if sent.topic != own || sent.message != "owner-step on "+c.key || sent.key != key {
				t.Fatalf("the outbox published %+v, want the owner-step on %s to %s alone under %s", sent, c.key, own, key)
			}
			if got := sent.payload.(record.Notice).Reason; !strings.HasPrefix(got, "Accept the widget.") || strings.Count(got, "`request_backward_move`") != 1 {
				t.Fatalf("the saved owner-step lost its task or did not get one current acceptance instruction: %q", got)
			}
		}
		if rows, ended := outboxRows(t, c.pool), noticeEndedOf(t, c.pool, c.key, 1); rows != 1 || !ended.IsZero() {
			t.Fatalf("storage before a take left %d rows and ended at %s; want one row and no end", rows, ended)
		}
		delivered := publisher.delivered()
		if len(delivered) != 1 {
			t.Fatalf("the listener stored %+v, want only the accepted retry", delivered)
		}
		sessionsTakeDelivered(t, runner, delivered, c.clock.Now())
		if rows, ended := outboxRows(t, c.pool), noticeEndedOf(t, c.pool, c.key, 1); rows != 0 || !ended.Equal(c.clock.Now()) {
			t.Fatalf("the receipt left %d rows and ended at %s; want no rows and an end at %s", rows, ended, c.clock.Now())
		}
		outputs.requireCount(t, c.key, 0)
		outputs.requireCount(t, "LEGION-208", 0)
	})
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
