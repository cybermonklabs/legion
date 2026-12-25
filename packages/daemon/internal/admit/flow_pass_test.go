package admit

import (
	"context"
	"encoding/json"
	"log/slog"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func flowFactCommitsStart(t *testing.T, db *pgxpool.Pool, a *Admission, fact intake.Fact, waiter string) {
	t.Helper()
	applyFlowProofFact(t, db, a, fact)
	if got := flowStarts(t, db, waiter); len(got) != 1 {
		t.Fatalf("admission in %T's transaction: got starts %v, want [%s] before any other fact", fact, got, waiter)
	}
}

func applyFlowProofFact(t *testing.T, db *pgxpool.Pool, a *Admission, fact intake.Fact) {
	t.Helper()
	seedFixtureRank(t, db, a)
	result, err := intake.ApplyFact(t.Context(), testpg.ForProject(db), "flow-proof", "opportunity", fact,
		Handlers(record.NewStore(), acmeProject, a.engine, a)...)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply %T: got %v with %v, want a committed fact", fact, result.Refusal, err)
	}
}

func TestFlowPassAtRunEnd(t *testing.T) {
	t.Parallel()
	for _, ceiling := range []bool{false, true} {
		name, cap, target := "flow limit alone", 3, int64(24)
		if ceiling {
			name, cap, target = "ceiling alone", 1, 48
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := migratedPool(t)
			a := ruledAdmission(t, cap, record.MainRule, silent())
			const holder, waiter = "ACME-199", "ACME-200"
			seedSlottedInPhase(t, db, acmeProject, holder, "A", phase.Implementing, nil)
			seedMirrorIn(t, db, acmeProject, holder, "in_progress")
			if _, err := db.Exec(t.Context(), `insert into flow_runs(project,issue,began_at,began_by,delivered_at,delivery_repo,delivery_pr_repo,delivery_pr_number)
				values ($1,$2,$3,'admission',$3,$4,$4,99)`, acmeProject, holder, fixedNow.Add(-time.Hour), flowRepoA); err != nil {
				t.Fatal(err)
			}
			flowQueue(t, db, acmeProject, waiter, flowRepoA, "B")
			flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(target, 1)}, nil)
			flowPass(t, db, a, "waiting")
			if got := flowStarts(t, db, waiter); len(got) != 0 {
				t.Fatalf("%s before the run ends: got starts %v, want none", name, got)
			}
			flowFactCommitsStart(t, db, a, intake.DispatchIssue{Key: holder, ResolvedRepo: flowRepoA, Seq: 2, Type: "issue.updated",
				Status: "backlog", Title: holder, Rank: "A", HandedOver: handed}, waiter)
		})
	}
	t.Run("run ends at a controller tick", func(t *testing.T) {
		t.Parallel()
		db := migratedPool(t)
		a := ruledAdmission(t, 3, record.MainRule, silent())
		const holder, waiter = "ACME-199", "ACME-200"
		wait, err := json.Marshal(record.StoredWait{Entered: fixedNow.Add(-time.Hour), EnteredGeneration: 1})
		if err != nil {
			t.Fatal(err)
		}
		answer, err := json.Marshal(record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: holder}})
		if err != nil {
			t.Fatal(err)
		}
		seedSlottedInPhase(t, db, acmeProject, holder, "A", phase.Verifying, func(issue *record.Issue) {
			issue.Status, issue.DispatchStatus, issue.CloseWait = "testing", "testing", wait
		})
		seedMirrorIn(t, db, acmeProject, holder, "testing")
		if _, err := db.Exec(t.Context(), `insert into flow_runs(project,issue,began_at,began_by,delivered_at,delivery_repo,delivery_pr_repo,delivery_pr_number)
				values ($1,$2,$3,'admission',$3,$4,$4,99)`, acmeProject, holder, fixedNow.Add(-time.Hour), flowRepoA); err != nil {
			t.Fatal(err)
		}
		flowQueue(t, db, acmeProject, waiter, flowRepoA, "B")
		flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
		flowPass(t, db, a, "waiting")
		if got := flowStarts(t, db, waiter); len(got) != 0 {
			t.Fatalf("before the run ends on a tick: got starts %v, want none", got)
		}
		inTx(t, db, func(tx pgx.Tx) {
			kept, err := record.NewStore().PutCheckRead(t.Context(), tx, record.CheckRead{Issue: holder, Generation: 1,
				ReadAt: fixedNow, Answer: answer, RecordedAt: fixedNow})
			if err != nil || !kept {
				t.Fatalf("seed the passing read: kept=%t, error=%v", kept, err)
			}
		})
		applyFlowProofFact(t, db, a, intake.ControllerTick{})
		var ended bool
		if err := db.QueryRow(t.Context(), `select ended_at is not null from flow_runs where project=$1 and issue=$2`,
			acmeProject, holder).Scan(&ended); err != nil || !ended {
			t.Fatalf("controller tick must end the holder's run: ended=%t, error=%v", ended, err)
		}
		if got := flowStarts(t, db, waiter); len(got) != 1 {
			t.Fatalf("admission in the controller tick's transaction after the run ended: got starts %v, want [%s]", got, waiter)
		}
	})
}

func TestFlowPassAtDelivery(t *testing.T) {
	t.Parallel()
	for _, ceiling := range []bool{false, true} {
		name, cap, target := "flow limit alone", 3, int64(48)
		if ceiling {
			name, cap, target = "ceiling alone", 1, 72
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := migratedPool(t)
			a := ruledAdmission(t, cap, record.MainRule, silent())
			const worker, waiter, slot = "ACME-198", "ACME-200", "ACME-199"
			acmeRoot(t, db, worker, phase.Merging, "in_progress", "A", nil, nil)
			at := fixedNow.Add(-time.Hour)
			inTx(t, db, func(tx pgx.Tx) {
				ctx := testpg.Held(t, context.Background())
				records := record.NewStore()
				if err := records.MarkRunStarted(ctx, tx, worker, 1, worker, at, false); err != nil {
					t.Fatal(err)
				}
				if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: worker, Repo: flowRepoA,
					Number: 98, Branch: claim.IssueBranch(worker), Base: "main", HeadSHA: "head", State: record.PullRequestOpen}); err != nil {
					t.Fatal(err)
				}
			})
			if _, err := db.Exec(t.Context(), `insert into flow_runs(project,issue,began_at,began_by)
				values ($1,$2,$3,'admission')`, acmeProject, worker, at); err != nil {
				t.Fatal(err)
			}
			if ceiling {
				seedSlottedForProject(t, db, acmeProject, slot, "A")
				if _, err := db.Exec(t.Context(), `insert into flow_runs(project,issue,began_at,began_by,ended_at,ended_by,delivered_at,delivery_repo,delivery_pr_repo,delivery_pr_number)
					values ($1,'ACME-197',$2,'admission',$2,'done',$2,$3,$3,97)`, acmeProject, at, flowRepoA); err != nil {
					t.Fatal(err)
				}
			}
			flowQueue(t, db, acmeProject, waiter, flowRepoA, "B")
			flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(target, 1)}, nil)
			flowPass(t, db, a, "waiting")
			if got := flowStarts(t, db, waiter); len(got) != 0 {
				t.Fatalf("%s before delivery: got starts %v, want none", name, got)
			}
			if ceiling {
				if _, err := db.Exec(t.Context(), `delete from slots where issue=$1`, slot); err != nil {
					t.Fatal(err)
				}
			}
			flowFactCommitsStart(t, db, a, intake.PullRequestMerged{Repo: flowRepoA, Number: 98, HeadSHA: "head",
				Base: "main", MergeSHA: "merge", MergedAt: fixedNow.Add(-time.Minute)}, waiter)
			var deliveredAt time.Time
			if err := db.QueryRow(t.Context(), `select delivered_at from flow_runs where project=$1 and issue=$2`,
				acmeProject, worker).Scan(&deliveredAt); err != nil || !deliveredAt.Equal(fixedNow) {
				t.Fatalf("recorded delivery: got %s (%v), want %s", deliveredAt, err, fixedNow)
			}
		})
	}
}

func TestFlowReplayedKeptFactsCarryEachEntryOnce(t *testing.T) {
	t.Parallel()
	db := migratedPool(t)
	a := ruledAdmission(t, 3, record.MainRule, silent())
	a.store = publishingStore()
	const worker, waiter, number = "ACME-198", "ACME-200", 98
	acmeRoot(t, db, worker, phase.Merging, "in_progress", "A", nil, nil)
	at := fixedNow.Add(-time.Hour)
	inTx(t, db, func(tx pgx.Tx) {
		if err := record.NewStore().MarkRunStarted(testpg.Held(t, context.Background()), tx, worker, 1, worker, at, false); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := db.Exec(t.Context(), `insert into flow_runs(project,issue,began_at,began_by) values ($1,$2,$3,'admission')`,
		acmeProject, worker, at); err != nil {
		t.Fatal(err)
	}
	flowQueue(t, db, acmeProject, waiter, flowRepoA, "B")
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(48, 1)}, nil)
	flowPass(t, db, a, "waiting")
	if got := flowStarts(t, db, waiter); len(got) != 0 {
		t.Fatalf("before the merge: got starts %v, want none", got)
	}
	for i, kept := range []struct {
		kind string
		fact intake.Fact
	}{
		{"merged", intake.PullRequestMerged{Repo: flowRepoA, Number: number, HeadSHA: "head", Base: "main", MergeSHA: "merge",
			MergedAt: fixedNow.Add(-time.Minute)}},
		{"checks", intake.PullRequestChecks{Repo: flowRepoA, Number: number, HeadSHA: "head"}},
	} {
		raw, err := json.Marshal(kept.fact)
		if err != nil {
			t.Fatal(err)
		}
		id, seq := "kept-"+kept.kind, uint64(i+1)
		inTx(t, db, func(tx pgx.Tx) {
			if err := record.KeepPullRequestFact(context.Background(), tx, record.KeptPullRequestFact{Project: acmeProject, Repo: flowRepoA,
				Number: number, Kind: kept.kind, Source: "github", EventID: id, StreamCreated: at, StreamSeq: seq, Fact: raw, KeptAt: fixedNow},
				record.IntakeMessage{Project: acmeProject, Consumer: "github-acme", Subject: "notifications.github.acme.widgets.pr.98",
					StreamSeq: seq, StoredAt: fixedNow, EventSource: "github", EventID: id}); err != nil {
				t.Fatalf("keep the %s fact of #%d: %v", kept.kind, number, err)
			}
		})
	}
	applyFlowProofFact(t, db, a, intake.PullRequestOpened{Repo: flowRepoA, Number: number, Branch: claim.IssueBranch(worker),
		HeadSHA: "head", Base: "main"})
	var left int
	if err := db.QueryRow(t.Context(), `select count(*) from kept_pull_request_facts where project=$1`, acmeProject).Scan(&left); err != nil || left != 0 {
		t.Fatalf("kept facts after #%d was recorded: got %d (%v), want the merge and the checks applied in the recording's transaction", number, left, err)
	}
	if got := flowStarts(t, db, waiter); len(got) != 1 {
		t.Fatalf("after the replayed merge: got starts %v, want [%s]", got, waiter)
	}
	rows, err := db.Query(t.Context(), `select id from admission_flow_entries where project=$1 order by id`, acmeProject)
	if err != nil {
		t.Fatal(err)
	}
	committed, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	rows, err = db.Query(t.Context(), `select kind, issue, payload from outbox where kind=$1 order by id`, string(record.OutboxKindStateAdmission))
	if err != nil {
		t.Fatal(err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var queued record.OutboxRow
		err := row.Scan(&queued.Kind, &queued.Issue, &queued.Payload)
		return queued, err
	})
	if err != nil {
		t.Fatal(err)
	}
	var carried []int64
	for _, event := range events {
		payload, err := record.DecodeOutboxPayload(event)
		if err != nil {
			t.Fatal(err)
		}
		var block struct {
			FlowEntries []struct{ ID int64 }
		}
		if err := json.Unmarshal(payload.(record.StateAdmission).Admission, &block); err != nil {
			t.Fatal(err)
		}
		for _, entry := range block.FlowEntries {
			carried = append(carried, entry.ID)
		}
	}
	if len(committed) < 2 || !slices.Equal(carried, committed) {
		t.Fatalf("flow entry ids of the admission events queued for publication, in order: got %v, want each committed entry once, %v (the hold, then the start the replayed merge admitted)",
			carried, committed)
	}
}

func TestFlowPassAtHoldsSwitch(t *testing.T) {
	t.Parallel()
	db := migratedPool(t)
	a := ruledAdmission(t, 8, record.MainRule, silent())
	flowSeedRuns(t, db, acmeProject, flowRepoA, 1, 0)
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
	const first, next = "ACME-200", "ACME-201"
	flowQueue(t, db, acmeProject, first, flowRepoA, "A")
	flowPass(t, db, a, "before-switch")
	if got := flowStarts(t, db, first); len(got) != 0 {
		t.Fatalf("before disabling the holds: got starts %v, want none", got)
	}
	change := intake.FlowHoldsChanged{Holds: false, By: store.PauseActor{Kind: store.PauseByOperator}, At: fixedNow, Reason: "review the flow target"}
	flowFactCommitsStart(t, db, a, change, first)
	flowQueue(t, db, acmeProject, next, flowRepoA, "B")
	seedFixtureRank(t, db, a)
	firstHold := func() (entries, held int) {
		t.Helper()
		if err := db.QueryRow(t.Context(), `select (select count(*) from admission_flow_entries where project=$1 and issue=$2 and kind='hold'),
			(select count(*) from flow_held where project=$1 and issue=$2)`, acmeProject, next).Scan(&entries, &held); err != nil {
			t.Fatal(err)
		}
		return entries, held
	}
	if entries, held := firstHold(); entries != 0 || held != 0 {
		t.Fatalf("before enabling the holds: got %d hold entries and %d flow_held rows of %s, want none", entries, held, next)
	}
	change.Holds, change.Reason = true, "apply the flow target again"
	result, err := intake.ApplyFact(t.Context(), testpg.ForProject(db), "flow-proof", "holds-on", change,
		Handlers(record.NewStore(), acmeProject, a.engine, a)...)
	if err != nil || result.Refusal != nil {
		t.Fatalf("enable holds: got %v, %v; want a committed change", result.Refusal, err)
	}
	if got := flowStarts(t, db, next); len(got) != 0 {
		t.Fatalf("after enabling the holds: got starts %v, want none", got)
	}
	if entries, held := firstHold(); entries != 1 || held != 1 {
		t.Fatalf("after enabling the holds: got %d hold entries and %d flow_held rows of %s, want the switch's pass to record its first hold at the flow limit once",
			entries, held, next)
	}
}

func TestFlowHoldsSwitchedOffWhilePausedEndTheHold(t *testing.T) {
	t.Parallel()
	db := migratedPool(t)
	var lines strings.Builder
	a := ruledAdmission(t, 8, record.MainRule, slog.New(slog.NewTextHandler(&lines, nil)))
	clock := fixedNow
	a.now = func() time.Time { return clock }
	flowSeedRuns(t, db, acmeProject, flowRepoA, 1, 0)
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
	const waiter = "ACME-200"
	flowQueue(t, db, acmeProject, waiter, flowRepoA, "A")
	holdEntries := func() []time.Time {
		t.Helper()
		rows, err := db.Query(t.Context(), `select at from admission_flow_entries where project=$1 and issue=$2 and kind='hold' order by id`,
			acmeProject, waiter)
		if err != nil {
			t.Fatal(err)
		}
		at, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	flowPass(t, db, a, "held")
	if got := holdEntries(); len(got) != 1 || !got[0].Equal(fixedNow) {
		t.Fatalf("before the pause: got hold entries of %s at %v, want one at %s", waiter, got, fixedNow)
	}
	clock = clock.Add(time.Minute)
	pause := pauseProjectAt(t, db, acmeProject, clock)
	switchHolds := func(id string, holds bool) {
		t.Helper()
		clock = clock.Add(time.Minute)
		applyThrough(t, db, a, "flow-proof", id, intake.FlowHoldsChanged{Holds: holds, By: store.PauseActor{Kind: store.PauseByOperator},
			At: clock, Reason: "review the flow target"})
	}
	switchHolds("holds-off", false)
	switchHolds("holds-on", true)
	switchedOn := clock
	clock = clock.Add(time.Minute)
	endTestPause(t, db, pause, clock)
	mark := lines.Len()
	flowPass(t, db, a, "resumed")
	if got := holdEntries(); len(got) != 2 || !got[1].Equal(clock) {
		t.Fatalf("hold entries of %s: got %v, want the one at %s and a new first hold at the resume's pass, %s: the holds were off between them",
			waiter, got, fixedNow, clock)
	}
	var logged []string
	for line := range strings.SplitSeq(lines.String()[mark:], "\n") {
		if strings.Contains(line, `msg="admit: flow hold"`) && strings.Contains(line, " issue="+waiter+" ") {
			logged = append(logged, line)
		}
	}
	if len(logged) != 1 {
		t.Fatalf("admit: flow hold lines of %s at the resume's pass: got %q, want one", waiter, logged)
	}
	var since time.Time
	if err := db.QueryRow(t.Context(), `select min(since) from flow_held where project=$1 and repo=$2`, acmeProject, flowRepoA).Scan(&since); err != nil ||
		since.Before(switchedOn) {
		t.Fatalf("since of %s's holds: got %s (%v), want at or after the switch-on at %s", flowRepoA, since, err, switchedOn)
	}
}

func TestFlowPassAfterBootCatchUp(t *testing.T) {
	t.Parallel()
	const waiter = "ACME-200"
	db := migratedPool(t)
	a := ruledAdmission(t, 8, record.MainRule, silent())
	flowSeedRuns(t, db, acmeProject, flowRepoA, 1, 1)
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(48, 1)}, nil)
	flowQueue(t, db, acmeProject, waiter, flowRepoA, "A")
	a.HoldForCatchUp(waiter)
	flowPass(t, db, a, "still-catching-up")
	if got := flowStarts(t, db, waiter); len(got) != 0 {
		t.Fatalf("held for boot catch-up: got starts %v, want none", got)
	}
	a.ReleaseCatchUp(waiter)
	flowFactCommitsStart(t, db, a, intake.CatchUpApplied{Issue: waiter, Through: 2}, waiter)
}
