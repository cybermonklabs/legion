package workflow

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func TestAnEndFactKeepsTheCoveringSampleOfAReplacedLaunch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	const issue = "LEGION-208"
	seedAt(t, pool, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: issue, Project: "LEGION", Title: "root", Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	agent := seedPhaseWorker(t, pool, issue, claim.RoleImplementer, "")
	run := claimRunOf(t, pool, issue, 1, agent)
	seedPR(t, pool, record.PullRequest{Issue: issue, Repo: "acme/widgets", Number: 42, Branch: run.Branch,
		State: record.PullRequestOpen, HeadSHA: headOne, CheckedHead: headOne})

	records := record.NewStore()
	original := record.LaunchKey{Claim: agent, Generation: 2}
	replacement := record.LaunchKey{Claim: agent, Generation: 3}
	startAt := run.StartedAt.UTC()
	boundary := startAt.Add(time.Minute)
	observation := func(at, stableSince time.Time, cumulative uint64) record.LaunchRead {
		totals := totalsOf(modelA, calls(modelA, cumulative))
		totals.Read = cumulative
		return record.LaunchRead{Totals: *totals, At: at, StableSince: stableSince}
	}
	start := observation(startAt, startAt, 1)
	end := observation(boundary.Add(time.Second), boundary, 3)
	final := observation(boundary.Add(3*time.Second), boundary.Add(2*time.Second), 4)
	if end.StableSince.After(boundary) || end.At.Before(boundary) || !final.At.After(end.At) || final.FinalCovers(boundary) {
		t.Fatalf("boundary %v is outside the exact end sample %+v or inside the post-boundary final %+v", boundary, end, final)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update claims set locator = '{}'::jsonb where token = $1`, string(agent)); err != nil {
			return err
		}
		if err := records.KeepRead(ctx, tx, original, start); err != nil {
			return err
		}
		return records.KeepStartTotals(ctx, tx, run.Ref, record.StartTotals{
			Generation: original.Generation, Live: true, FromZero: replacement.Generation, Read: &start,
		})
	})

	readLaunches := func() record.AgentLaunches {
		t.Helper()
		launches, err := store.ReadOnly(ctx, pool, "read the original and replacement launches", func(ctx context.Context, tx pgx.Tx) (record.AgentLaunches, error) {
			return records.AgentLaunches(ctx, tx, agent, original.Generation)
		})
		if err != nil {
			t.Fatal(err)
		}
		return launches
	}
	checkReplacement := func(launches record.AgentLaunches) {
		t.Helper()
		old, next := launches.At(original.Generation), launches.At(replacement.Generation)
		if launches.Generation != replacement.Generation || !launches.Live || next == nil || next.Newest != nil || next.Final != nil {
			t.Fatalf("claim %s has active generation %d (live %t) and replacement %+v, want live generation 3 without observations",
				agent, launches.Generation, launches.Live, next)
		}
		if old == nil || !reflect.DeepEqual(old.Newest, &end) || !reflect.DeepEqual(old.Final, &final) {
			t.Fatalf("launch %v stored %+v, want its exact sample at 3 and its post-boundary final at 4", original, old)
		}
		if old.Profile != next.Profile {
			t.Fatalf("replacement changed the role profile from %q to %q, want the same profile", old.Profile, next.Profile)
		}
	}

	engine := testEngine(config.DesignGateRootIssues, nil)
	clock := boundary
	engine.cfg.Clock = func() time.Time { return clock }
	var subscriptions []record.LaunchKey
	sampled := false
	engine.cfg.ReadTotals = func(sampledIssue string, discover FactAgents) *FactTotals {
		agents, err := discover(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if sampled || sampledIssue != issue || !slices.Contains(agents, agent) {
			t.Fatalf("end sampling called again (%t) or discovered the wrong agents for %q: %v, want %s in %s",
				sampled, sampledIssue, agents, agent, issue)
		}
		sampled = true
		launches := readLaunches()
		old := launches.At(original.Generation)
		if !launches.Live || launches.Generation != original.Generation || launches.At(replacement.Generation) != nil ||
			old == nil || !reflect.DeepEqual(old.Newest, &start) || old.Final != nil {
			t.Fatalf("at end sampling claim %s had %+v, want live launch 2 with only the baseline at 1", agent, launches)
		}
		if open := runWaitOf(t, pool, run.Ref); open.Mark != record.RunOpen || open.Claim != agent ||
			open.StartTotals == nil || open.StartTotals.Generation != original.Generation || !open.StartTotals.Live ||
			open.StartTotals.FromZero != replacement.Generation || !reflect.DeepEqual(open.StartTotals.Read, &start) {
			t.Fatalf("at end sampling run %v was %+v, want an open run for launch %v with its start sample at 1", run.Ref, open, original)
		}

		reads := FactReads{original: end}
		seedRecord(t, pool, func(tx pgx.Tx) error { return records.KeepRead(ctx, tx, original, end) })
		seedRecord(t, pool, func(tx pgx.Tx) error { return records.KeepFinal(ctx, tx, original, final, "") })
		seedRecord(t, pool, func(tx pgx.Tx) error {
			if err := records.KeepLaunch(ctx, tx, replacement, ""); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update claims set generation = $2 where token = $1`, string(agent), replacement.Generation)
			return err
		})
		checkReplacement(readLaunches())
		clock = final.At.Add(time.Second)
		return &FactTotals{
			Boundary: boundary,
			Snapshot: func() (FactReads, FactPendingFinals) { return reads, nil },
			AfterRead: func(key record.LaunchKey, _ func(context.Context, *record.LaunchRead)) {
				subscriptions = append(subscriptions, key)
			},
		}
	}
	bootBefore(t, pool, engine)
	const id = "covering-end-sample-after-replacement"
	got, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", id, intake.HandoffComplete{
		Issue: issue, Generation: run.Ref.Generation(), Task: run.Ref.Task().String(), Role: run.Role, Claim: agent,
		Entry: run.Entry.Entry, Commit: headOne, HandoffRecord: "implementation", HandoffVersion: 1,
	}, completion(pool, engine, id), engine, admissionStub{})
	if err != nil || got.Refusal != nil || got.Duplicate || !sampled {
		t.Fatalf("settle the implementation handoff: result %+v, sampled worker %t, error %v", got, sampled, err)
	}

	writes := slices.DeleteFunc(stepWrites(t, pool, issue), func(write record.StepRecord) bool { return write.ID != run.Kept.ID })
	if len(writes) != 1 || !isEnd(writes[0]) || writes[0].Agent != string(agent) || writes[0].Generation != run.Ref.Generation() {
		t.Fatalf("handoff wrote %+v, want one end of step %s for claim %s at issue generation %d",
			writes, run.Kept.ID, agent, run.Ref.Generation())
	}
	keptBoundary, err := store.ReadOnly(ctx, pool, "read the committed end boundary", func(ctx context.Context, tx pgx.Tx) (time.Time, error) {
		return records.LatestModelEndBoundary(ctx, tx, issue, agent)
	})
	if err != nil || !keptBoundary.Equal(boundary) {
		t.Fatalf("step %s kept end boundary %v with error %v, want %v", run.Kept.ID, keptBoundary, err, boundary)
	}
	want := answered(record.ModelCalls{Model: modelA, Calls: 2})
	if !reflect.DeepEqual(writes[0].Answers, want) {
		t.Errorf("step %s counted %s, want %s from launch %v", run.Kept.ID, shownAnswers(writes[0].Answers), shownAnswers(want), original)
	}
	if slices.Contains(subscriptions, replacement) {
		t.Errorf("step %s subscribed to replacement launch %v for its end totals", run.Kept.ID, replacement)
	}
	var lateCounts int
	if err := pool.QueryRow(ctx, `select count(*) from step_late_counts where issue = $1 and id = $2`, issue, run.Kept.ID).Scan(&lateCounts); err != nil {
		t.Fatal(err)
	}
	if lateCounts != 0 {
		t.Errorf("step %s left %d late counts, want none after settling from its exact sample", run.Kept.ID, lateCounts)
	}
	checkReplacement(readLaunches())
}
