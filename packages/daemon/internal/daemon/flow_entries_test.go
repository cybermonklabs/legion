package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

type flowEntryProof struct {
	Kind      string
	Issue     string
	InFlight  int
	Delivered int
	Limit     string
}

func TestFlowPublishedEntryKeepsTheDecisionsValues(t *testing.T) {
	t.Parallel()
	const waiter, repo = "LEGION-400", "acme/widgets"
	r := newAdmissionStateRig(t)
	now := time.Now().UTC().Truncate(time.Second)
	targets := map[string]*big.Rat{repo: big.NewRat(8549, 100)}
	r.admission.UseClock(func() time.Time { return now })
	r.admission.UseFlowTargets(targets, nil)
	r.serveState(t, source{runtime: "tmux", admissionCap: 1, startedAt: now, flowTargets: targets})
	r.running(t, "LEGION-499", "0")
	r.mirror(t, "LEGION-499", "in_progress")
	r.seed(t, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into issues (key,tree,parent,project,title,phase,generation,status,rank,last_dispatch_seq,repo,github_repo,default_branch)
			select 'FLOW-'||n,'LEGION-499','LEGION-499','LEGION','counted fixture','merging',1,'in_progress','',1,$1,$1,'main' from generate_series(1,281) n`, repo); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into flow_runs(project,issue,began_at,began_by,delivered_at,delivery_repo,delivery_pr_repo,delivery_pr_number)
			select 'LEGION','FLOW-'||n,$2::timestamptz,'admission',case when n<=79 then $2::timestamptz end,
			case when n<=79 then $1::text end,case when n<=79 then $1::text end,case when n<=79 then n end from generate_series(1,281) n`, repo, now.Add(-time.Hour))
		return err
	})
	r.waiting(t, waiter, "A")
	r.mirror(t, waiter, "todo")
	seedFixtureRank(t, r.pool, "LEGION", nil, []string{waiter}, nil)
	r.apply(t, "flow-proof", "hold", intake.ProjectResumed{})
	r.seed(t, func(ctx context.Context, tx pgx.Tx, _ *record.Postgres) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update flow_runs set ended_at=$1, ended_by='proof' where issue='FLOW-81'`, now); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update flow_runs set delivered_at=$1,delivery_repo=$2,delivery_pr_repo=$2,delivery_pr_number=80 where issue='FLOW-80'`, now, repo)
		return err
	})
	r.drain(t)
	entries := publishedFlowEntries(t, r)
	want := flowEntryProof{Kind: "hold", Issue: waiter, InFlight: 281, Delivered: 79, Limit: "281"}
	if len(entries) != 1 || entries[0] != want {
		t.Fatalf("published hold: got %+v, want %+v", entries, want)
	}
	var state struct {
		Admission struct {
			Flow struct {
				Repositories []record.FlowReading
				Entries      []flowEntryProof
			}
		}
	}
	if err := json.Unmarshal(r.getState(t), &state); err != nil {
		t.Fatal(err)
	}
	flow := state.Admission.Flow
	if len(flow.Repositories) != 1 || flow.Repositories[0].InFlight != 280 || flow.Repositories[0].Limit == nil || *flow.Repositories[0].Limit != "284" {
		t.Fatalf("current flow reading: got %+v, want in flight 280 and limit 284", flow.Repositories)
	}
	if len(flow.Entries) != 1 || flow.Entries[0] != want {
		t.Fatalf("current state history: got %+v, want unchanged %+v", flow.Entries, want)
	}
}

func TestFlowStateEventsCarryEveryEntrySinceTheLast(t *testing.T) {
	t.Parallel()
	const first, second, repo = "LEGION-400", "LEGION-401", "acme/widgets"
	r := newAdmissionStateRig(t)
	r.admission.UseFlowTargets(map[string]*big.Rat{repo: big.NewRat(24, 1)}, nil)
	r.waiting(t, first, "A")
	r.waiting(t, second, "B")
	r.mirror(t, first, "todo")
	r.mirror(t, second, "todo")
	seedFixtureRank(t, r.pool, "LEGION", nil, []string{first, second}, nil)
	r.apply(t, "flow-proof", "first-pass", intake.ProjectResumed{})
	r.apply(t, "flow-proof", "same-hold", intake.ProjectResumed{})
	r.drain(t)
	entries := publishedFlowEntries(t, r)
	if len(entries) != 2 || entries[0].Issue != first || entries[0].Kind != "start" || entries[1].Issue != second || entries[1].Kind != "hold" {
		t.Fatalf("published decisions: got %+v, want one start for %s and one first hold for %s", entries, first, second)
	}
}

func TestFlowResumeEntryTellsAVerificationResumeFromAnOrdinaryStart(t *testing.T) {
	t.Parallel()
	const waiter, parked, repo = "LEGION-400", "LEGION-410", "acme/widgets"
	r := newAdmissionStateRig(t)
	now := time.Now().UTC().Truncate(time.Second)
	targets := map[string]*big.Rat{repo: big.NewRat(24, 1)}
	r.admission.UseClock(func() time.Time { return now })
	r.admission.UseFlowTargets(targets, nil)
	r.engine.UseFlowResume(r.admission.RecordResumedFlowRun)
	r.serveState(t, source{runtime: "tmux", admissionCap: 1, startedAt: now, flowTargets: targets})
	r.waiting(t, waiter, "A")
	r.mirror(t, waiter, "todo")
	r.seed(t, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		issue := r.root(parked, "B", "backlog")
		issue.DispatchStatus, issue.LastDispatchSeq = "backlog", 1
		seeded, err := seedIssueAt(ctx, tx, records, issue, phase.Verifying)
		if err == nil && !record.VerificationParked(seeded) {
			err = fmt.Errorf("seeded %s at %s with status %s, want a verification-parked issue", parked, seeded.Phase, seeded.Status)
		}
		return err
	})
	r.mirror(t, parked, "backlog")
	seedFixtureRank(t, r.pool, "LEGION", nil, []string{waiter}, nil)
	r.apply(t, "flow-proof", "ordinary-start", intake.ProjectResumed{})
	r.apply(t, "dispatch", "resume-verification", intake.DispatchIssue{Key: parked, Seq: 2, Type: "issue.updated", Status: "todo",
		Title: parked, Rank: "B", HandedOver: true, ResolvedRepo: repo, StatusMoveSeq: 2})
	var resumedRuns int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from flow_runs where issue=$1 and began_by='resume' and ended_at is null`,
		parked).Scan(&resumedRuns); err != nil || resumedRuns != 1 {
		t.Fatalf("the resume of %s: got %d open resume runs (%v), want 1", parked, resumedRuns, err)
	}
	r.drain(t)
	var state struct {
		Admission struct {
			Flow struct{ Entries []map[string]any }
		}
	}
	if err := json.Unmarshal(r.getState(t), &state); err != nil {
		t.Fatal(err)
	}
	var published []map[string]any
	for _, block := range r.publishedBlocks(t) {
		body, err := json.Marshal(block)
		if err != nil {
			t.Fatal(err)
		}
		var value struct{ FlowEntries []map[string]any }
		if err := json.Unmarshal(body, &value); err != nil {
			t.Fatal(err)
		}
		published = append(published, value.FlowEntries...)
	}
	for _, served := range []struct {
		name    string
		entries []map[string]any
	}{{"state", state.Admission.Flow.Entries}, {"admission events", published}} {
		starts := map[string]map[string]any{}
		for _, entry := range served.entries {
			if issue, _ := entry["issue"].(string); entry["kind"] == "start" {
				starts[issue] = entry
			}
		}
		if resumed := starts[parked]; resumed == nil || resumed["inFlight"] != 1.0 || resumed["limit"] != "1" || resumed["resume"] != true {
			t.Fatalf("%s: got the start entry %v of %s's verification resume, want one at flow limit 1 with 1 in flight and resume true",
				served.name, resumed, parked)
		}
		if ordinary := starts[waiter]; ordinary == nil || ordinary["resume"] != false {
			t.Fatalf("%s: got the start entry %v of %s's ordinary start, want resume false", served.name, ordinary, waiter)
		}
	}
}

func publishedFlowEntries(t *testing.T, r *admissionStateRig) []flowEntryProof {
	t.Helper()
	var all []flowEntryProof
	for _, block := range r.publishedBlocks(t) {
		body, err := json.Marshal(block)
		if err != nil {
			t.Fatal(err)
		}
		var value struct{ FlowEntries []flowEntryProof }
		if err := json.Unmarshal(body, &value); err != nil {
			t.Fatal(err)
		}
		all = append(all, value.FlowEntries...)
	}
	return all
}
