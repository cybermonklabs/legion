package daemon

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ownerHoldRig is LEGION-1 standing at place of its task a, whose steps are words (`role` or
// `role:key`), with its owner's claim working and an outbox that publishes to a holder.
type ownerHoldRig struct {
	pool    *store.Pool
	records record.Store
	rt      *fake.Runtime
	owner   claim.Token
	runner  *outbox
	pub     *holderPublisher
	logged  *syncBuffer
	now     time.Time
}

func newOwnerHoldRig(t *testing.T, at phase.Phase, place record.TaskPlace, words ...string) *ownerHoldRig {
	t.Helper()
	ctx := context.Background()
	r := &ownerHoldRig{pool: isolatedOutboxPool(t), records: record.NewStore(), owner: mustClaimToken(t, "LEGION-1", claim.RoleArchitect),
		now: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), pub: &holderPublisher{}, logged: &syncBuffer{}}
	issue := record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION",
		Title: "LEGION-1", Phase: at, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", LastDispatchSeq: 1}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return putPlannedIssue(t, ctx, tx, r.records, issue, place, r.now, words...)
	}); err != nil {
		t.Fatalf("seed LEGION-1: %v", err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	r.rt = rt
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	r.runner = &outbox{log: slog.New(slog.NewJSONHandler(r.logged, nil)), pool: r.pool, dispatchProject: "LEGION", records: r.records, notices: r.pub,
		supervisor: sup, project: "legion", now: time.Now}
	return r
}

// putPlannedIssue writes issue in tx and the plan its architect gave at given: version 1, its one
// task a running at place, whose steps are words (`role` or `role:key`), each of its built-in
// role's type, with their agents named as a plan's are (record.NameAgents).
func putPlannedIssue(t *testing.T, ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, place record.TaskPlace, given time.Time,
	words ...string) error {
	t.Helper()
	version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: given}
	task := record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.",
		State: record.TaskRunning, Place: place}
	roles := stepplan.BuiltinRoles()
	steps := make([]record.PlanStep, 0, len(words))
	for i, word := range words {
		role, key, _ := strings.Cut(word, ":")
		steps = append(steps, record.PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: "a", Position: i + 1, Role: role, AgentKey: key,
			Type: roles[role].Type})
	}
	if err := records.PutIssue(ctx, tx, issue); err != nil {
		return err
	}
	return records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
}

// started counts a start of LEGION-1's place kind/at and leaves its run open, as a start does
// (record.Store.RaiseStepStarts), and ends it where ended (ended).
func (r *ownerHoldRig) started(t *testing.T, kind string, at int, ended bool) {
	t.Helper()
	ctx := context.Background()
	place := record.StepPlace{Task: "a", Kind: kind, Place: at}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.RaiseStepStarts(ctx, tx, "LEGION-1", place, func(starts int64) record.StepRecord {
			return record.StepRecord{Task: "a", Kind: kind, Step: at, Agent: string(r.owner), Generation: 1, StartedAt: new(r.now)}
		})
		return err
	}); err != nil {
		t.Fatalf("start LEGION-1's %s %d: %v", kind, at, err)
	}
	if ended {
		r.ended(t, kind, at)
	}
}

// ended ends the open run of LEGION-1's place kind/at, as an end does (record.Store.EndStepStart).
func (r *ownerHoldRig) ended(t *testing.T, kind string, at int) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := r.records.EndStepStart(ctx, tx, "LEGION-1", record.StepPlace{Task: "a", Kind: kind, Place: at})
		return err
	}); err != nil {
		t.Fatalf("end LEGION-1's %s %d: %v", kind, at, err)
	}
}

// told runs one row of LEGION-1 holding payload, a notice or a merge-forward message, through the
// executor as the runner does, and deletes the row where the executor finished it, as the runner
// does. It answers the executor's error.
func (r *ownerHoldRig) told(t *testing.T, payload record.OutboxPayload) error {
	t.Helper()
	row := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, "LEGION-1", payload, r.now))
	err := r.runner.execute(context.Background(), row)
	if err == nil {
		if _, err := r.pool.Exec(context.Background(), "delete from outbox where id = $1", row.ID); err != nil {
			t.Fatalf("finish row %d: %v", row.ID, err)
		}
	}
	return err
}

// published is the topic each notice was published to, in order.
func (r *ownerHoldRig) published() []string {
	_, delivered := r.pub.snapshot()
	topics := make([]string, 0, len(delivered))
	for _, d := range delivered {
		topics = append(topics, d.topic)
	}
	return topics
}

// staleUnread fails the test unless logged holds one line of a stale owner-step, the line the
// executor logs for an owner-step that finished undelivered (ownerStepStaleLine, the code's own, so
// that no test here holds its words): the executor decided the step no longer runs. What the slot
// was asked is each test's own check (slotCalls), so no attribute of the line that depends on the
// order of the executor's reads is asserted.
func staleUnread(t *testing.T, logged, of string) {
	t.Helper()
	if lines := loggedMessages(t, logged, ownerStepStaleLine); len(lines) != 1 {
		t.Fatalf("the log holds %d lines of %s, want one:\n%s", len(lines), of, logged)
	}
}

// A stale owner-step is not delivered: the notice names the run it tells, and once that run has
// ended it finishes unpublished with the log line of a step that no longer runs, asking the runtime
// nothing. The owner's retro of `implementer:owner`: its notice while the retro runs is published,
// once the slot's gh files hold the implement App, the App of the owner's implementer step, which
// the retro is done as; the same notice once the retro ended is not. A role at two steps,
// `implementer:owner reviewer implementer:owner` standing at step 3: the notice of step 1, whose
// run ended, is not delivered, and the notice of step 3 is.
//
// The control: the hold that judged the App alone published the retro's notice after the retro
// ended (the architect's App is what the slot holds wherever the owner does no step), and the
// notice of step 1 at step 3 (both steps are the implementer's).
func TestAStaleOwnerStepIsNotDelivered(t *testing.T) {
	t.Parallel()
	retro := record.NoticeStep{Task: "a", Kind: "retro", Place: 0, Starts: 1}

	t.Run("the owner's retro, running then ended", func(t *testing.T) {
		r := newOwnerHoldRig(t, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro}, "implementer:owner")
		r.started(t, "retro", 0, false)
		notice := record.Notice{Kind: record.OwnerStepNotice, Phase: phase.Retro, Reason: "LEGION-1 retro. Task: a.", OwnerStep: &retro}
		if err := r.told(t, notice); err != nil {
			t.Fatalf("the retro's notice while it runs = %v", err)
		}
		if got := r.published(); len(got) != 1 {
			t.Fatalf("the retro's notice while it runs published %v, want one", got)
		}
		r.ended(t, "retro", 0)
		if err := r.told(t, notice); err != nil {
			t.Fatalf("the retro's notice after it ended = %v, want it finished", err)
		}
		if got := r.published(); len(got) != 1 {
			t.Fatalf("the notices published = %v after the retro ended, want the one of the running retro alone", got)
		}
		staleUnread(t, r.logged.String(), "the retro's notice after it ended")
	})

	t.Run("a role at two steps", func(t *testing.T) {
		r := newOwnerHoldRig(t, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 3}, "implementer:owner", "reviewer", "implementer:owner")
		r.started(t, "step", 1, true)
		r.started(t, "step", 3, false)
		first := record.Notice{Kind: record.OwnerStepNotice, Role: claim.RoleImplementer, Phase: phase.Implementing,
			Reason: "Step 1 of 3: implementer:owner.", OwnerStep: &record.NoticeStep{Task: "a", Kind: "step", Place: 1, Starts: 1}}
		if err := r.told(t, first); err != nil {
			t.Fatalf("the notice of step 1 at step 3 = %v, want it finished", err)
		}
		if got := r.published(); len(got) != 0 {
			t.Fatalf("the notice of step 1 at step 3 published %v, want nothing", got)
		}
		third := first
		third.Reason, third.OwnerStep = "Step 3 of 3: implementer:owner.", &record.NoticeStep{Task: "a", Kind: "step", Place: 3, Starts: 1}
		if err := r.told(t, third); err != nil {
			t.Fatalf("the notice of step 3 = %v", err)
		}
		if got := r.published(); len(got) != 1 {
			t.Fatalf("the notice of step 3 published %v, want one", got)
		}
	})
}
