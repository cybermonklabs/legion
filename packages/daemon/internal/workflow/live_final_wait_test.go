package workflow

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestStepSpansAwaitsALiveLaunchWhoseFinalIsOnTheWay(t *testing.T) {
	t.Parallel()
	agent := claim.Token("legion-legion-legion-208-planner")
	read := func(n uint64, counts ...shimwire.ModelCount) *record.LaunchRead {
		totals := totalsOf(modelA, counts...)
		totals.Read = n
		return &record.LaunchRead{Totals: *totals, At: time.Unix(int64(n), 0).UTC()}
	}
	key := func(generation uint64) record.LaunchKey {
		return record.LaunchKey{Claim: agent, Generation: generation}
	}
	began := record.StartTotals{Generation: 2, Live: true, Read: read(1, calls(modelA, 1)), FromZero: 3}
	liveNoEnd := record.AgentLaunches{Generation: 2, Live: true, Launches: []record.Launch{{Generation: 2}}}
	liveFinalKept := record.AgentLaunches{Generation: 2, Live: true, Launches: []record.Launch{
		{Generation: 2, Final: read(3, calls(modelA, 2))}}}
	noStartBegan := record.StartTotals{Generation: 2, Live: true, FromZero: 3}
	for _, tc := range []struct {
		name       string
		began      record.StartTotals
		now        record.AgentLaunches
		pending    FactPendingFinals
		wantSpans  []launchSpan
		wantFinals []bool
		wantAwaits []record.AwaitedEnd
	}{
		{name: "a live launch the fact did not read is not awaited with no mark",
			began: began, now: liveNoEnd, pending: nil,
			wantSpans: []launchSpan{{setModel: modelA, start: &read(1, calls(modelA, 1)).Totals}}},
		{name: "a live launch whose final totals are on the way is awaited",
			began: began, now: liveNoEnd, pending: FactPendingFinals{key(2): true},
			wantSpans:  []launchSpan{{setModel: modelA, start: &read(1, calls(modelA, 1)).Totals}},
			wantAwaits: []record.AwaitedEnd{{Span: 0, Generation: 2}}},
		{name: "a mark for another launch does not await this live launch",
			began: began, now: liveNoEnd, pending: FactPendingFinals{key(7): true},
			wantSpans: []launchSpan{{setModel: modelA, start: &read(1, calls(modelA, 1)).Totals}}},
		{name: "a live launch whose final totals are already kept ends at them despite a mark",
			began: began, now: liveFinalKept, pending: FactPendingFinals{key(2): true},
			wantSpans:  []launchSpan{{setModel: modelA, start: &read(1, calls(modelA, 1)).Totals, end: &read(3, calls(modelA, 2)).Totals}},
			wantFinals: []bool{true}},
		{name: "a marked live launch with no kept start is awaited, for the count to refuse",
			began: noStartBegan, now: liveNoEnd, pending: FactPendingFinals{key(2): true},
			wantSpans:  []launchSpan{{}},
			wantAwaits: []record.AwaitedEnd{{Span: 0, Generation: 2}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spans, used, awaits := stepSpans(agent, tc.began, tc.now, false, (FactReads{}).usedRead, tc.pending)
			if !reflect.DeepEqual(spans, tc.wantSpans) {
				t.Fatalf("stepSpans spans = %+v, want %+v", spans, tc.wantSpans)
			}
			finals := make([]bool, len(used))
			for i := range used {
				finals[i] = used[i].final
			}
			if !slices.Equal(finals, tc.wantFinals) {
				t.Fatalf("the reads the end used are final totals as %v, want %v", finals, tc.wantFinals)
			}
			if !slices.Equal(awaits, tc.wantAwaits) {
				t.Fatalf("stepSpans awaits = %+v, want %+v", awaits, tc.wantAwaits)
			}
		})
	}
}

func TestLateCountCoversALiveLaunchAwaitingItsFinal(t *testing.T) {
	t.Parallel()
	write := record.StepRecord{ID: "0ff864dd-db8d-5414-a33b-b9edaf2d05bd", Task: "default", Step: 1, Kind: "step",
		Role: "planner", Agent: "legion-legion-legion-208-planner", Generation: 2}
	awaits := []record.AwaitedEnd{{Span: 0, Generation: 2}}
	t.Run("a live launch with a start baseline keeps a late count", func(t *testing.T) {
		spans := []launchSpan{{setModel: modelA, start: totalsOf(modelA, calls(modelA, 1))}}
		count, ok := lateCountOf("LEGION-208", write, spans, awaits)
		if !ok {
			t.Fatal("no late count kept for a live launch awaited on its final totals, want one")
		}
		if !slices.Equal(count.Awaits, awaits) {
			t.Fatalf("the late count awaits %+v, want the live launch at generation 2 %+v", count.Awaits, awaits)
		}
	})
	t.Run("a live launch with no start baseline keeps none", func(t *testing.T) {
		spans := []launchSpan{{setModel: modelA}}
		if _, ok := lateCountOf("LEGION-208", write, spans, awaits); ok {
			t.Fatal("a late count kept for a launch with no start baseline, want none: no final totals could count it")
		}
	})
}

type pendingFinalEnd struct {
	*Engine
	agent claim.Token
}

func (h pendingFinalEnd) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	run, ran, err := h.store.RunOfClaim(ctx, tx, "LEGION-208", 1, h.agent)
	if err != nil || !ran {
		return intake.Result{}, fmt.Errorf("read the run of %s: ran %t, %v", h.agent, ran, err)
	}
	run.StartTotals = &record.StartTotals{
		Generation: 2, Live: true, Read: &record.LaunchRead{Totals: *totalsOf(modelA, calls(modelA, 1))}, FromZero: 3,
	}
	write := record.StepRecord{ID: "0ff864dd-db8d-5414-a33b-b9edaf2d05bd", Task: "default", Step: 2,
		Kind: "step", Role: "implementer", Agent: string(h.agent), Generation: 1}
	return intake.Result{}, h.writeCounts(ctx, tx, run, 0, &write)
}

func TestAnEndFactKeepsTheLiveFinalMarkedByItsRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		joined    bool
		preflight bool
		reads     int
		awaits    bool
	}{
		{name: "a top-level end reads its agent once", reads: 1, awaits: true},
		{name: "a joined end uses the explicit preflight", joined: true, preflight: true, reads: 1, awaits: true},
		{name: "an ordinary end uses the explicit preflight once", preflight: true, reads: 1, awaits: true},
		{name: "a joined end with no snapshot makes no read", joined: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			raw := migratedPool(t)
			pool := testpg.ForProject(raw)
			seedAt(t, raw, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main",
				GitHubRepo: "acme/widgets", Tree: "LEGION-208", Project: "LEGION", Title: "root",
				Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
			agent := seedPhaseWorker(t, raw, "LEGION-208", claim.RoleImplementer, "")
			if _, err := raw.Exec(ctx, `update claims set locator = '{}'::jsonb where token = $1`, string(agent)); err != nil {
				t.Fatal(err)
			}
			engine := testEngine(config.DesignGateRootIssues, nil)
			key := record.LaunchKey{Claim: agent, Generation: 2}
			pending := FactPendingFinals{key: true}
			reads := 0
			engine.cfg.OpenTotals = testTotals(func(agents []claim.Token) (FactReads, FactPendingFinals) {
				reads++
				if !slices.Equal(agents, []claim.Token{agent}) {
					t.Fatalf("the totals read named %v, want only %s", agents, agent)
				}
				return nil, pending
			})
			fact := intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: agent, Reason: "the harness exited"}
			apply := func(ctx context.Context, _ pgx.Tx) error {
				_, err := intake.ApplyFact(ctx, pool, "test", "pending-final-end", fact, pendingFinalEnd{Engine: engine, agent: agent})
				return err
			}
			if tc.preflight {
				ctx = intake.ReadFirst(ctx, pool, fact, engine)
				if reads != 1 {
					t.Errorf("explicit preflight read the agent %d times before apply, want one", reads)
				}
			}
			var err error
			if tc.joined {
				err = store.TransactScoped(ctx, pool, "join the end fact", treelock.Exclusive(), apply)
			} else {
				err = apply(ctx, nil)
			}
			if err != nil || reads != tc.reads {
				t.Fatalf("apply the end fact: %v, %d totals reads, want no error and %d reads", err, reads, tc.reads)
			}
			var awaited []int64
			err = raw.QueryRow(ctx, `select awaits from step_late_counts where agent = $1`, string(agent)).Scan(&awaited)
			if tc.awaits {
				if err != nil || !slices.Equal(awaited, []int64{2}) {
					t.Fatalf("the end awaits generations %v (%v), want [2]", awaited, err)
				}
			} else if err != pgx.ErrNoRows {
				t.Fatalf("look for the end's late count: %v, want no row", err)
			}
		})
	}
}

type closingEnds struct {
	*Engine
	workers map[string]claim.Token
	counts  map[claim.Token][]record.ModelCalls
}

func (h closingEnds) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	for _, issue := range []string{"LEGION-208", "LEGION-209", "LEGION-210"} {
		agent := h.workers[issue]
		run, open, err := h.store.RunOfClaim(ctx, tx, issue, 1, agent)
		if err != nil {
			return intake.Result{}, err
		}
		if !open {
			continue
		}
		write := record.StepRecord{Task: "default", Step: 2, Kind: "step", Role: "implementer",
			Agent: string(agent), Generation: 1}
		if err := h.writeCounts(ctx, tx, run, 0, &write); err != nil {
			return intake.Result{}, err
		}
		if write.Answers != nil {
			pg.OnCommit(ctx, func() { h.counts[agent] = *write.Answers })
		}
	}
	return intake.Result{}, nil
}

func (closingEnds) SettleFact(ctx context.Context, _ pgx.Tx) error {
	runs, err := factRunsOf(ctx)
	if err != nil {
		return err
	}
	runs.lingered = map[string]bool{"LEGION-208": true}
	return nil
}

func TestAClosingFactReadsAWorkerWhoseRunAppearsAfterSampling(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		newLaunch bool
		relaunch  bool
	}{
		{name: "a cached read predates the run"},
		{name: "a new launch has no cached read", newLaunch: true},
		{name: "a relaunch answers before the next refresh expires", relaunch: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			raw := migratedPool(t)
			pool := testpg.ForProject(raw)
			engine := testEngine(config.DesignGateRootIssues, nil)
			h := closingEnds{Engine: engine, workers: map[string]claim.Token{}, counts: map[claim.Token][]record.ModelCalls{}}
			issue := func(key string) record.Issue {
				return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Tree: "LEGION-208", Project: "LEGION", Title: key, Generation: 1, Status: "in_progress", Rank: "U"}
			}
			for _, key := range []string{"LEGION-208", "LEGION-209", "LEGION-210"} {
				seedAt(t, raw, issue(key), phase.Admitted)
				h.workers[key] = seedPhaseWorker(t, raw, key, claim.RoleImplementer, "")
				if _, err := raw.Exec(ctx, `update claims set locator = '{}'::jsonb where token = $1`, string(h.workers[key])); err != nil {
					t.Fatal(err)
				}
			}
			read := func(seq, count uint64) record.LaunchRead {
				totals := totalsOf(modelA, calls(modelA, count))
				totals.Read = seq
				return record.LaunchRead{Totals: *totals}
			}
			start := func(key string, generation uint64, baseline record.LaunchRead) {
				t.Helper()
				seedAt(t, raw, issue(key), phase.Implementing)
				seedRecord(t, raw, func(tx pgx.Tx) error {
					run, open, err := h.store.RunOfClaim(ctx, tx, key, 1, h.workers[key])
					if err != nil || !open {
						return fmt.Errorf("the run of %s did not start: %t, %v", key, open, err)
					}
					return h.store.KeepStartTotals(ctx, tx, run.Ref, record.StartTotals{
						Generation: generation, Live: true, Read: &baseline, FromZero: generation + 1})
				})
			}
			start("LEGION-208", 2, read(1, 1))
			root := record.LaunchKey{Claim: h.workers["LEGION-208"], Generation: 2}
			early := record.LaunchKey{Claim: h.workers["LEGION-209"], Generation: 2}
			late := record.LaunchKey{Claim: h.workers["LEGION-210"], Generation: 2}
			lateStart := late
			if tc.newLaunch {
				lateStart.Generation++
			}
			batches := 0
			expired := false
			openTotals := testTotals(func(agents []claim.Token) (FactReads, FactPendingFinals) {
				batches++
				switch batches {
				case 1:
					for _, key := range []record.LaunchKey{root, early, late} {
						if !slices.Contains(agents, key.Claim) {
							t.Fatalf("the close's first batch was %v, missing candidate %s", agents, key.Claim)
						}
					}
					start("LEGION-209", early.Generation, read(2, 3))
					if tc.relaunch {
						seedRecord(t, raw, func(tx pgx.Tx) error {
							return h.store.KeepFinal(ctx, tx, root, read(2, 1), "")
						})
						replacement := record.LaunchKey{Claim: root.Claim, Generation: root.Generation + 1}
						if _, err := raw.Exec(ctx, `update claims set generation = $2 where token = $1`, string(root.Claim), int64(replacement.Generation)); err != nil {
							t.Fatal(err)
						}
						return FactReads{replacement: read(1, 1)}, nil
					}
					return FactReads{root: read(2, 2), early: read(1, 3), late: read(2, 5)}, nil
				case 2:
					if tc.relaunch {
						if !slices.Contains(agents, early.Claim) {
							t.Fatalf("the refresh requested %v, missing the newly started worker %s", agents, early.Claim)
						}
						expired = true
						return nil, nil
					}
					if !slices.Equal(agents, []claim.Token{early.Claim}) {
						t.Fatalf("the first refresh requested %v, want only %s", agents, early.Claim)
					}
					if lateStart.Generation != late.Generation {
						if _, err := raw.Exec(ctx, `update claims set generation = $2 where token = $1`, string(late.Claim), int64(lateStart.Generation)); err != nil {
							t.Fatal(err)
						}
					}
					start("LEGION-210", lateStart.Generation, read(1, 5))
					return FactReads{early: read(3, 4)}, nil
				case 3:
					if !slices.Equal(agents, []claim.Token{late.Claim}) {
						t.Fatalf("the second refresh requested %v, want only %s", agents, late.Claim)
					}
					return FactReads{lateStart: read(3, 6)}, nil
				default:
					t.Fatalf("the close read an unexpected batch %v", agents)
					return nil, nil
				}
			})
			engine.cfg.OpenTotals = func(ctx context.Context) TotalsWindow {
				window := openTotals(ctx)
				window.Err = func() error {
					if expired {
						return context.DeadlineExceeded
					}
					return nil
				}
				return window
			}
			fact := intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: root.Claim}
			if _, err := intake.ApplyFact(ctx, pool, "test", "late-end", fact, h); err != nil {
				t.Fatal(err)
			}
			counted := late.Claim
			if tc.relaunch {
				if !expired {
					t.Fatal("the second batch never reached the read deadline")
				}
				counted = root.Claim
			}
			if want := []record.ModelCalls{{Model: modelA, Calls: 1}}; !slices.Equal(h.counts[counted], want) {
				t.Fatalf("run of %s counted %v after %d read batches, want %v", counted, h.counts[counted], batches, want)
			}
		})
	}
}

func TestAnEndFactAwaitsTheFinalOfALaunchSupersededAfterSampling(t *testing.T) {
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
	launch := func(generation uint64) record.LaunchKey {
		return record.LaunchKey{Claim: agent, Generation: generation}
	}
	read := func(sequence uint64, after time.Duration, counts ...shimwire.ModelCount) record.LaunchRead {
		totals := totalsOf(modelA, counts...)
		totals.Read = sequence
		return record.LaunchRead{Totals: *totals, At: run.StartedAt.Add(after)}
	}
	baseline := read(1, 0, calls(modelA, 1))
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := records.KeepStartTotals(ctx, tx, run.Ref, record.StartTotals{
			Generation: 2, Live: true, Read: &baseline, FromZero: 3,
		}); err != nil {
			return err
		}
		if err := records.KeepRead(ctx, tx, launch(2), baseline); err != nil {
			return err
		}
		if err := records.KeepFinal(ctx, tx, launch(2), read(2, time.Second, calls(modelA, 1)), ""); err != nil {
			return err
		}
		if err := records.KeepLaunch(ctx, tx, launch(3), ""); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update claims set generation = 3, locator = '{}'::jsonb where token = $1`, string(agent))
		return err
	})

	engine := testEngine(config.DesignGateRootIssues, nil)
	engine.cfg.Clock = func() time.Time { return run.StartedAt.Add(time.Minute) }
	var snapshot record.LaunchRead
	sampled := false
	engine.cfg.ReadTotals = func(ctx context.Context, agents []claim.Token) (FactReads, FactPendingFinals) {
		if sampled || !slices.Contains(agents, agent) {
			t.Fatalf("fact sampler called again (%t) or missing its worker %s in %v", sampled, agent, agents)
		}
		sampled = true
		seedRecord(t, pool, func(tx pgx.Tx) error {
			current, err := records.AgentLaunchNow(ctx, tx, agent)
			if err != nil {
				return err
			}
			middle := current.At(3)
			if current.Generation != 3 || !current.Live || middle == nil || middle.Newest != nil || middle.Final != nil {
				return fmt.Errorf("at sampling the worker held %+v, want live launch 3 with no kept read or final", current)
			}
			snapshot = read(1, 2*time.Second, calls(modelA, 1))
			if _, err := tx.Exec(ctx, `update claims set generation = 4 where token = $1`, string(agent)); err != nil {
				return err
			}
			return records.KeepFinal(ctx, tx, launch(4), read(1, 3*time.Second), "")
		})
		return FactReads{launch(3): snapshot}, nil
	}
	got := complete(t, pool, engine, "superseded-final-end", intake.HandoffComplete{
		Issue: issue, Generation: run.Ref.Generation(), Task: run.Ref.Task().String(), Role: run.Role, Claim: agent,
		Entry: run.Entry.Entry, Commit: headOne, HandoffRecord: "implementation", HandoffVersion: 1,
	})
	if got.Refusal != nil || got.Duplicate || !sampled {
		t.Fatalf("settle the implementation handoff: result %+v, sampled worker %t", got, sampled)
	}

	stepID := run.Kept.ID
	writes := func() []record.StepRecord {
		return slices.DeleteFunc(stepWrites(t, pool, issue), func(write record.StepRecord) bool {
			return write.ID != stepID
		})
	}
	before := writes()
	if len(before) != 1 || !isEnd(before[0]) {
		t.Fatalf("handoff wrote %+v, want one end of step %s", before, stepID)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		stored, err := records.AgentLaunches(ctx, tx, agent, 2)
		if err != nil {
			return err
		}
		middle := stored.At(3)
		if stored.Generation != 4 || middle == nil || !reflect.DeepEqual(middle.Newest, &snapshot) || middle.Final != nil {
			return fmt.Errorf("after settlement at launch %d, launch 3 is %+v, want current launch 4 and the sampled read without a final",
				stored.Generation, middle)
		}
		return nil
	})
	var awaited []int64
	err := pool.QueryRow(ctx, `select awaits from step_late_counts where id = $1 and issue = $2 and agent = $3`,
		stepID, issue, string(agent)).Scan(&awaited)
	if err != nil && err != pgx.ErrNoRows {
		t.Fatalf("read the late count of step %s: %v", stepID, err)
	}
	if !slices.Equal(awaited, []int64{3}) {
		t.Errorf("step %s awaits launches %v after settlement with answers %v, want only launch 3",
			stepID, awaited, before[0].Answers)
	}

	if err := store.Transact(ctx, pool, engine.CountLateFinal); err != nil {
		t.Fatalf("count with only launches 2 and 4 finalized: %v", err)
	}
	if got := writes(); len(got) != 1 {
		t.Errorf("finals for launches 2 and 4 left %d writes of step %s while launch 3 was still missing, want only the end",
			len(got), stepID)
	}

	seedRecord(t, pool, func(tx pgx.Tx) error {
		return records.KeepFinal(ctx, tx, launch(3), read(2, 4*time.Second, calls(modelA, 2)), "")
	})
	if err := store.Transact(ctx, pool, engine.CountLateFinal); err != nil {
		t.Fatalf("count the late final of launch 3: %v", err)
	}
	after := writes()
	want := answered(record.ModelCalls{Model: modelA, Calls: 2})
	if len(after) != 2 {
		t.Errorf("after launch 3's two-call final, step %s has %d outbox writes, want its end and a correction", stepID, len(after))
	} else if !reflect.DeepEqual(after[1].Answers, want) {
		t.Errorf("the correction of step %s has answers %v, want %v", stepID, after[1].Answers, want)
	}
	var remaining int
	if err := pool.QueryRow(ctx, `select count(*) from step_late_counts where id = $1`, stepID).Scan(&remaining); err != nil {
		t.Fatalf("read the remaining late counts of step %s: %v", stepID, err)
	}
	if remaining != 0 {
		t.Errorf("step %s has %d late counts after launch 3's final, want none", stepID, remaining)
	}
}
