package daemon

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	goalRootA = "LEGION-941"
	goalRootB = "LEGION-942"
	goalHour  = time.Hour
)

func TestTheGoalCheckFollowsTheRootsLifecycle(t *testing.T) {
	t.Parallel()
	t.Run("selected plan links by its slug", func(t *testing.T) {
		const artifact = "0c34d00c-61b9-4844-be6c-1ef49e9b2d8f"
		const want = "Run the goal check of LEGION-941 with skill://legion-goal-check: spec dispatch://LEGION-941/spec, plan dispatch://LEGION-941/artifact/corrective-work@v7, goal-check document dispatch://LEGION-941/artifact/goal-check-md."
		r := newGoalTimerRig(t, "", false)
		r.seedStarted(goalRootA)
		r.tx(func(ctx context.Context, tx pgx.Tx) error {
			return r.records.PutPlan(ctx, tx, record.PlanVersion{Issue: goalRootA, Generation: 1,
				Version: 7, ArtifactID: artifact, Source: record.PlanSourceOwner, GivenAt: r.clock.Now()}, nil, nil)
		})
		r.runner.dispatch = goalPlanDispatch{Client: r.runner.dispatch, artifact: artifact}
		r.advance(goalHour)
		r.drain()
		r.wantPublications("the selected version and its slug come from different records", goalRootA, r.clock.Now())
		if got := r.publisher.publications()[0].notice.Reason; got != want {
			t.Fatalf("goal-check reason = %q, want %q", got, want)
		}
	})

	t.Run("negative controls", func(t *testing.T) {
		t.Run("opens at work start", func(t *testing.T) {
			r := newGoalTimerRig(t, "", false)
			r.seed(goalRootA, phase.Admitted, "todo")
			r.selectors.assumeApproval = goalRootA
			r.report(goalRootA)
			r.advance(goalHour)
			r.drain()
			r.rejectPrematureWake(goalRootA)
		})
		t.Run("opens at approval", func(t *testing.T) {
			r := newGoalTimerRig(t, "", false)
			r.seed(goalRootB, phase.Admitted, "todo")
			r.selectors.assumeStart = goalRootB
			r.approve(goalRootB)
			r.advance(goalHour)
			r.drain()
			r.rejectPrematureWake(goalRootB)
		})
		t.Run("pending notice is ignored", func(t *testing.T) {
			r := newGoalTimerRig(t, "", false)
			r.seedStarted(goalRootA)
			r.publisher.waiting = true
			r.advance(goalHour)
			r.drain()
			first := r.oneRow(goalRootA, record.OutboxKindNotice)
			r.selectors.ignorePending = true
			r.advance(goalHour)
			r.drainDue()
			if err := r.onePending(goalRootA, first); err == nil || len(r.rows(goalRootA, record.OutboxKindNotice)) != 2 {
				t.Fatalf("the no-deduplication control must leave two waiting notices: %v", err)
			} else {
				t.Log(err)
			}
		})
		t.Run("resume keeps the old opening", func(t *testing.T) {
			r := newGoalTimerRig(t, "", false)
			r.seedStarted(goalRootA)
			r.advance(goalHour)
			r.drainDue()
			r.oneRow(goalRootA, record.OutboxKindNotice)
			r.pauseForTwoIntervals()
			r.resume(true)
			r.drain()
			r.rejectPrematureWake(goalRootA)
		})
		t.Run("next change resets the cadence", func(t *testing.T) {
			r := newGoalTimerRig(t, "", false)
			r.seedStarted(goalRootA)
			r.merge(goalRootA, 42)
			due := r.clock.Now().Add(goalHour)
			r.startNextChange()
			reset := r.clock.Now().Add(goalHour)
			r.tx(func(ctx context.Context, tx pgx.Tx) error { return r.records.EndGoalCheck(ctx, tx, goalRootA) })
			r.apply(intake.ProjectResumed{})
			r.advance(goalHour / 2)
			r.drain()
			if err := r.checkPublications(goalRootA, due); err == nil {
				t.Fatal("resetting the cadence was not detected at the original deadline")
			} else {
				t.Log(err)
			}
			r.advance(goalHour / 2)
			r.drain()
			r.wantPublications("the reset made the notice half an interval late", goalRootA, reset)
		})
	})

	t.Run("work start first, through checks close", func(t *testing.T) {
		r := newGoalTimerRig(t, "", false)
		r.seed(goalRootA, phase.Admitted, "todo")
		r.report(goalRootA)
		r.advance(goalHour)
		r.drain()
		r.wantPublications("a full interval with no approval", goalRootA)
		if g := r.goal(goalRootA); g != nil {
			t.Fatalf("work start alone opened a goal: %+v", g)
		}

		r.approve(goalRootA)
		first := r.mustOpen(goalRootA, r.clock.Now().Add(goalHour))
		r.advance(goalHour - time.Microsecond)
		r.drain()
		r.wantPublications("one microsecond before the first check", goalRootA)
		r.publisher.waiting = true
		r.advance(time.Microsecond)
		r.drain()
		pending := r.oneRow(goalRootA, record.OutboxKindNotice)
		if state := rowStateOf(t, r.pool, pending); state.attempts != 1 {
			t.Fatalf("the first notice was not retried after the listener refused it: %+v", state)
		}
		r.wantPublications("the first notice waits for its recipient", goalRootA)
		r.advance(goalHour)
		r.drain()
		if err := r.onePending(goalRootA, pending); err != nil {
			t.Fatal(err)
		}
		r.wantPublications("the second interval while the first notice waits", goalRootA)

		r.move(goalRootA, "issue.updated", "backlog")
		r.requireEnded(goalRootA)
		r.publisher.waiting = false
		r.advance(2 * goalHour)
		r.drain()
		r.wantPublications("two intervals in backlog", goalRootA)
		r.readmit(goalRootA)
		r.wantPublications("return to todo without a fresh design report", goalRootA)
		r.report(goalRootA)
		resumedDue := r.clock.Now().Add(goalHour)
		if g := r.mustOpen(goalRootA, resumedDue); g.Opening == first.Opening {
			t.Fatal("the fresh design report reused the parked opening")
		}
		r.advance(goalHour)
		r.drain()
		r.wantPublications("one interval after work restarts", goalRootA, resumedDue)

		// Leave a notice ready to publish, not on backoff, so it would escape a defective resume.
		r.advance(goalHour)
		r.drainDue()
		r.pauseForTwoIntervals()
		r.resume(false)
		r.drain()
		r.wantPublications("project resume does not release the old notice", goalRootA)
		due := r.clock.Now().Add(goalHour)
		reopened := r.mustOpen(goalRootA, due)
		if !reopened.OpenedAt.Equal(r.clock.Now()) {
			t.Fatalf("the project resume did not open a new goal: %+v", reopened)
		}

		r.merge(goalRootA, 42)
		r.tx(func(ctx context.Context, tx pgx.Tx) error {
			slots, err := r.records.Slots(ctx, tx)
			if err == nil && len(slots) != 0 {
				return fmt.Errorf("verifying still holds admission slots: %+v", slots)
			}
			return err
		})
		r.advance(goalHour)
		r.drain()
		r.wantPublications("verifying with no admission slot", goalRootA, due)

		r.startNextChange()
		r.advance(goalHour / 2)
		r.drain()
		r.wantPublications("a next change keeps the old cadence", goalRootA, due.Add(goalHour))
		if g := r.goal(goalRootA); g == nil || g.Opening != reopened.Opening {
			t.Fatalf("the next change rewrote the open goal: %+v, want opening %s", g, reopened.Opening)
		}

		r.merge(goalRootA, 43)
		r.advance(time.Second)
		const verification = "verification-941"
		i := r.issue(goalRootA)
		r.apply(intake.CloseChecksRead{Issue: goalRootA, Generation: i.Generation, ReadAt: r.clock.Now(),
			Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{
				Issue: goalRootA, VerificationArtifactID: verification,
				Checks: []dispatch.CheckBlock{{BlockID: "c-after", ArtifactID: verification, When: dispatch.CheckAfterMerge,
					ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: i.Merge.SHA}},
					PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsYes}}},
			}}})
		if i := r.issue(goalRootA); i.Phase != phase.Done || i.ClosedOnChecksAt == nil {
			t.Fatalf("the passing checks left %s in %s with closed-on-checks %v; close wait: %s", i.Key, i.Phase, i.ClosedOnChecksAt, i.CloseWait)
		}
		r.requireEnded(goalRootA)
		r.advance(goalHour)
		r.drain()
		r.wantPublications("after the close on checks", goalRootA)
	})

	t.Run("approval first, then a person closes", func(t *testing.T) {
		r := newGoalTimerRig(t, "", false)
		r.seed(goalRootB, phase.Admitted, "todo")
		r.approve(goalRootB)
		r.advance(goalHour)
		r.drain()
		r.wantPublications("a full interval with approval but no work start", goalRootB)
		if g := r.goal(goalRootB); g != nil {
			t.Fatalf("approval alone opened a goal: %+v", g)
		}
		r.report(goalRootB)
		due := r.clock.Now().Add(goalHour)
		r.mustOpen(goalRootB, due)
		r.advance(goalHour)
		r.drain()
		r.wantPublications("one interval after work starts", goalRootB, due)
		r.move(goalRootB, "issue.closed", "done")
		if i := r.issue(goalRootB); i.Phase != phase.Done {
			t.Fatalf("a person's close left %s in %s, want done", i.Key, i.Phase)
		}
		r.requireEnded(goalRootB)
		r.advance(goalHour)
		r.drain()
		r.wantPublications("after a person closes the root", goalRootB)
	})

	t.Run("a new parent takes a former root", func(t *testing.T) {
		r := newGoalTimerRig(t, "", false)
		r.seedStarted(goalRootA)
		r.seed(goalRootB, phase.Admitted, "todo")
		r.advance(goalHour)
		r.drainDue()
		r.oneRow(goalRootA, record.OutboxKindNotice)
		// A parent edit alone does not transfer a running tree. Put the record on the far side of
		// that transfer so the test changes ownership without also parking the old root first.
		r.tx(func(ctx context.Context, tx pgx.Tx) error {
			i, err := r.records.Issue(ctx, tx, goalRootA)
			if err != nil {
				return err
			}
			i.Parent, i.Tree = record.ParentOf(goalRootB), goalRootB
			return r.engine.WriteIssue(ctx, tx, *i)
		})
		r.apply(intake.ProjectResumed{})
		i := r.issue(goalRootA)
		if i.Tree != goalRootB || i.WorkStart == nil || !record.InWorkflow(i) {
			t.Fatalf("the former root must still be started in workflow as a child: %+v", i)
		}
		r.requireEnded(goalRootA)
		r.advance(goalHour)
		r.drain()
		r.wantPublications("the former root has no goal", goalRootA)
	})

	t.Run("leased notice from the old opening", func(t *testing.T) {
		for _, staleRead := range []bool{true, false} {
			name := "opening fence"
			if staleRead {
				name = "control: delivery reads the old opening"
			}
			t.Run(name, func(t *testing.T) {
				r := newGoalTimerRig(t, "", false)
				r.seedStarted(goalRootA)
				old := r.mustOpen(goalRootA, r.clock.Now().Add(goalHour))
				r.drain()
				r.advance(goalHour)
				r.drainDue()
				r.advance(goalHour)
				notice := claimedRow(t, r.runner, r.oneRow(goalRootA, record.OutboxKindNotice))
				due := claimedRow(t, r.runner, r.oneRow(goalRootA, record.OutboxKindGoalCheckDue))
				r.move(goalRootA, "issue.updated", "backlog")
				for _, row := range []record.OutboxRow{notice, due} {
					if _, exists := outboxRowOf(t, r.pool, row.ID); !exists {
						t.Fatalf("suspension deleted live leased row %d; the opening fence would not be exercised", row.ID)
					}
				}
				r.readmit(goalRootA)
				r.report(goalRootA)
				want := r.clock.Now().Add(goalHour)
				fresh := r.mustOpen(goalRootA, want)
				if fresh.Opening == old.Opening {
					t.Fatal("re-admission did not mint a new opening")
				}
				r.executeLeased(due)
				if g := r.mustOpen(goalRootA, want); g.Opening != fresh.Opening {
					t.Fatalf("the leased timer changed the opening: %+v", g)
				}
				if staleRead {
					r.selectors.deliverOpening = &old
				}
				r.executeLeased(notice)
				r.selectors.deliverOpening = nil
				err := r.checkPublications(goalRootA)
				if staleRead {
					if err == nil || len(r.publisher.publications()) != 1 {
						t.Fatalf("the stale-opening control must deliver the old notice once: %v", err)
					}
					t.Log(err)
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				r.advance(goalHour)
				r.drain()
				r.wantPublications("only the new opening reaches the architect", goalRootA, want)
			})
		}
	})

	t.Run("reopen for child work, including its no-reopen control", func(t *testing.T) {
		t.Skip("BLOCKED: INFRA-3570 R41 is not on main")
	})
}

type goalPlanDispatch struct {
	dispatch.Client
	artifact string
}

func (d goalPlanDispatch) Approval(_ context.Context, id string) (dispatch.Approval, error) {
	if id != d.artifact {
		return dispatch.Approval{}, fmt.Errorf("unexpected goal plan artifact %q", id)
	}
	return dispatch.Approval{IssueKey: goalRootA, Slug: "corrective-work", LatestVersion: 8}, nil
}

func TestTheGoalCheckIntervalIsTheProjectSetting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, minutes string
		interval      time.Duration
		ignore        bool
	}{
		{"control: setting ignored", "30", 30 * time.Minute, true},
		{"30 minutes", "30", 30 * time.Minute, false},
		{"default 60 minutes", "", time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newGoalTimerRig(t, tc.minutes, false)
			if tc.ignore {
				r.configure(time.Hour)
			}
			r.seedStarted(goalRootA)
			if tc.ignore {
				r.advance(tc.interval)
				r.drain()
				if err := r.checkPublications(goalRootA, r.clock.Now()); err == nil {
					t.Fatal("the cadence check accepted the ignored setting")
				} else {
					t.Log(err)
				}
				r.advance(tc.interval)
				r.drain()
				r.wantPublications("the ignored setting delivers at 60 minutes", goalRootA, r.clock.Now())
				return
			}
			for range 3 {
				r.advance(tc.interval - time.Microsecond)
				r.drain()
				r.wantPublications("before the configured interval elapses", goalRootA)
				r.advance(time.Microsecond)
				r.drain()
				r.wantPublications("at the configured interval", goalRootA, r.clock.Now())
			}
		})
	}
}

func TestADaemonDownForThreeIntervalsSendsOneGoalCheck(t *testing.T) {
	t.Parallel()
	r := newGoalTimerRig(t, "", false)
	r.seedStarted(goalRootA)
	first := r.mustOpen(goalRootA, r.clock.Now().Add(goalHour))
	r.advance(3 * goalHour)
	bootAt := r.clock.Now()
	// A fresh runner must discover the old row at its own startup sweep, not from a test wake.
	r.configure(0)
	stop := r.runOutbox()
	r.awaitPublications(1)
	next := bootAt.Add(goalHour)
	testwait.Eventually(t, "the restarted documents lane to arm the next goal check", func() bool {
		return r.timerArmed(next)
	})
	if g := r.mustOpen(goalRootA, next); g.Opening != first.Opening {
		t.Fatalf("restart replaced the opening: %+v", g)
	}
	r.wantPublications("restart catches up once", goalRootA, bootAt)
	r.advance(goalHour - time.Microsecond)
	r.wantPublications("no intervening catch-up", goalRootA)
	r.advance(time.Microsecond)
	r.awaitPublications(2)
	stop()
	r.wantPublications("the next interval after restart", goalRootA, next)
}

func TestAGoalCheckFiresOnTheDaemonsOwnClock(t *testing.T) {
	// Not parallel: the 15-second wall-clock bound measures the daemon's actual three-second timer.
	r := newGoalTimerRig(t, "0.05", true)
	r.seedStarted(goalRootA)
	g := r.goal(goalRootA)
	if g == nil || g.DueAt.Sub(g.OpenedAt) != 3*time.Second {
		t.Fatalf("the three-second configuration armed %+v", g)
	}
	stop := r.runOutbox()
	testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the daemon's actual timer to publish the goal check", func() bool {
		return len(r.publisher.publications()) > 0
	})
	stop()
	got := r.publisher.publications()
	if len(got) != 1 || got[0].at.Before(g.DueAt) || got[0].at.Sub(g.OpenedAt) > 15*time.Second {
		t.Fatalf("opened at %s, due at %s, published %+v; want one notice at or after due, within 15s of opening", g.OpenedAt, g.DueAt, got)
	}
	r.wantPublications("real clock across PostgreSQL timestamp precision", goalRootA, got[0].at)
}

func TestASuspensionDropsAGoalCheckRowWhoseLeaseLapsed(t *testing.T) {
	t.Parallel()
	for _, live := range []bool{true, false} {
		name := "expired lease"
		if live {
			name = "control: the same token still has a live lease"
		}
		t.Run(name, func(t *testing.T) {
			r := newGoalTimerRig(t, "", false)
			r.seedStarted(goalRootA)
			r.advance(goalHour)
			r.drainDue()
			notice := r.oneRow(goalRootA, record.OutboxKindNotice)
			r.advance(goalHour)
			due := claimedRow(t, r.runner, r.oneRow(goalRootA, record.OutboxKindGoalCheckDue))
			if !live {
				r.tx(func(ctx context.Context, tx pgx.Tx) error {
					tag, err := tx.Exec(ctx, `update outbox set lease_until = clock_timestamp() - interval '1 second' where id = $1 and lease_token = $2`, due.ID, due.LeaseToken)
					if err == nil && tag.RowsAffected() != 1 {
						return fmt.Errorf("expire lease: row %d no longer has the claimed token", due.ID)
					}
					return err
				})
			}
			r.move(goalRootA, "issue.updated", "backlog")
			if _, exists := outboxRowOf(t, r.pool, notice); exists {
				t.Fatalf("suspension left unleased notice %d in the outbox", notice)
			}
			_, exists := outboxRowOf(t, r.pool, due.ID)
			if live {
				if !exists {
					t.Fatalf("the live lease control failed to leave row %d behind", due.ID)
				}
				t.Logf("the expired-row check rejects retained row %d when its token still has a live lease", due.ID)
				return
			}
			if exists {
				t.Fatalf("expired timer row %d survived suspension with a non-empty lease token", due.ID)
			}
			r.requireEnded(goalRootA)
			r.readmit(goalRootA)
			r.report(goalRootA)
			at := r.clock.Now().Add(goalHour)
			r.advance(goalHour - time.Microsecond)
			r.drain()
			r.wantPublications("nothing from the expired opening after re-admission", goalRootA)
			r.advance(time.Microsecond)
			r.drain()
			r.wantPublications("the new goal waits a full interval", goalRootA, at)
		})
	}
}

type goalTimerRig struct {
	t            *testing.T
	ctx          context.Context
	pool         *store.Pool
	trees        *store.Store
	records      *record.Postgres
	selectors    *goalTimerSelectors
	cfg          config.Config
	clock        supervise.Clock
	publisher    *goalTimerPublisher
	engine       *workflow.Engine
	runner       *outbox
	projectPause *projectPause
	seq          int64
	seen         int
}

func newGoalTimerRig(t *testing.T, minutes string, realClock bool) *goalTimerRig {
	t.Helper()
	body := strings.Replace(stateGoldenSettingsFile, "  LEGION: {}", "  LEGION: {production_check: off}", 1)
	if minutes != "" {
		body += "goal_check_interval_minutes: " + minutes + "\n"
	}
	path := filepath.Join(t.TempDir(), "legion.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	cfg.AdmissionCap = 4
	cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{IdleRelease: config.IdleReleaseConfig{IdleMinutes: 10}}}
	cfg.WorkerWakesPerMinute = 4
	pool := isolatedOutboxPool(t)
	r := &goalTimerRig{t: t, ctx: t.Context(), pool: pool, trees: outboxTreeStore(t, pool), records: record.NewStore(), cfg: cfg, seq: 10}
	if realClock {
		r.clock = supervise.RealClock{}
	} else {
		var at time.Time
		if err := pool.QueryRow(r.ctx, `select clock_timestamp()`).Scan(&at); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		// Rows inserted with the database's clock must already be due on the simulated clock.
		r.clock = &waveClock{now: at.UTC().Add(time.Hour)}
	}
	r.publisher = &goalTimerPublisher{now: r.clock.Now}
	r.configure(0)
	return r
}

func (r *goalTimerRig) configure(intervalOverride time.Duration) {
	r.t.Helper()
	log := quietLogger()
	sup, _ := newOutboxSupervisor(r.t, "legion", r.t.TempDir())
	r.selectors = &goalTimerSelectors{projectRecords: projectRecords{Store: r.records, project: r.cfg.Project, log: log}}
	e := engineConfig(r.cfg, "", nil)
	e.Clock, e.Repositories = r.clock.Now, testRepositories
	if intervalOverride != 0 {
		e.GoalCheckInterval = intervalOverride
	}
	runner := &outbox{pool: r.pool, records: r.selectors, trees: r.trees, supervisor: sup, notices: r.publisher,
		dispatch: &gatePublishDispatch{t: r.t}, project: "legion", dispatchProject: r.cfg.Project, now: r.clock.Now, clock: r.clock,
		log: log, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: r.clock.Now,
		runs: func(lane record.OutboxLane) bool { return lane == record.LaneDocuments || lane == record.LaneBoard }}
	r.selectors.wake = runner.wake
	engine, _, handlers := composeWorkflow(r.selectors, r.cfg, e, CensusCore(r.pool), r.clock.Now, log)
	runner.engine, runner.handlers = engine, handlers
	r.engine, r.runner = engine, runner
	w := &workflowRuntime{pool: r.pool, handlers: handlers}
	a, err := newProjectPause(r.ctx, r.cfg, r.trees, "legion", w, r.clock, log, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	a.supervisor = sup
	r.projectPause = a
}

func (r *goalTimerRig) tx(fn func(context.Context, pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(pg.InClass(r.ctx, pg.ClassFacts), r.pool, fn); err != nil {
		r.t.Fatal(err)
	}
}

func (r *goalTimerRig) seed(key string, at phase.Phase, status string) {
	r.t.Helper()
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, r.records, record.Issue{Key: key, Tree: key, Project: r.cfg.Project, Title: key,
			Repo: liveRepo, GitHubRepo: liveRepo, DefaultBranch: "main", HandedOver: true,
			Generation: 1, Rank: key, LastDispatchSeq: 1, Status: status, DispatchStatus: status}, at)
		if err != nil {
			return err
		}
		slots, err := r.records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		if err := r.records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: len(slots), AdmittedAt: r.clock.Now()}); err != nil {
			return err
		}
		return openTreeTx(ctx, tx, r.cfg.Project, key)
	})
}

func (r *goalTimerRig) seedStarted(key string) {
	r.t.Helper()
	r.seed(key, phase.Implementing, "in_progress")
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.RecordWorkStart(ctx, tx, key, 1, r.receipt(key, 1)); err != nil {
			return err
		}
		_, err := r.records.RecordDesignApproval(ctx, tx, key, "spec-"+key, record.DesignStepSpec, 1, record.EventMark{Seq: 2, At: r.clock.Now()})
		return err
	})
	r.apply(intake.ProjectResumed{})
}

func (r *goalTimerRig) issue(key string) record.Issue {
	r.t.Helper()
	i := readIssue(r.t, r.pool, key)
	if i == nil {
		r.t.Fatalf("the fixture did not record %s", key)
	}
	return *i
}

func (r *goalTimerRig) goal(key string) *record.GoalCheck {
	r.t.Helper()
	var goal *record.GoalCheck
	r.tx(func(ctx context.Context, tx pgx.Tx) (err error) {
		goal, err = r.records.GoalCheckOf(ctx, tx, key)
		return err
	})
	return goal
}

func (r *goalTimerRig) mustOpen(key string, due time.Time) record.GoalCheck {
	r.t.Helper()
	g := r.goal(key)
	if g == nil || g.Opening == "" || !g.DueAt.Equal(due) {
		r.t.Fatalf("%s's open goal = %+v, want a goal with its timer due at %s", key, g, due)
	}
	return *g
}

func (r *goalTimerRig) apply(fact intake.Fact) {
	r.t.Helper()
	r.seq++
	result, err := intake.ApplyFact(r.ctx, r.pool, "goal-lifecycle-test", fmt.Sprint(r.seq), fact, r.runner.handlers...)
	if err != nil || result.Refusal != nil || result.Duplicate {
		r.t.Fatalf("apply %T (%+v): %+v, %v", fact, fact, result, err)
	}
	settleOwedPasses(r.t, r.pool, r.runner.handlers...)
}

func (r *goalTimerRig) receipt(key string, generation uint64) record.WorkStart {
	r.t.Helper()
	return record.WorkStart{At: r.clock.Now(), Generation: generation, Claim: mustClaimToken(r.t, key, claim.RoleArchitect),
		Session: "ses-goal-architect", Summary: "Design complete", Report: `{"summary":"Work on the root's approved goal."}`}
}

func (r *goalTimerRig) report(key string) {
	r.t.Helper()
	generation := r.issue(key).Generation
	r.apply(intake.DesignCompleted{Issue: key, Generation: generation, Start: r.receipt(key, generation)})
	if i := r.issue(key); i.WorkStart == nil || i.WorkStart.Generation != generation {
		r.t.Fatalf("design completion left %s with receipt %+v, want a new receipt for generation %d", key, i.WorkStart, generation)
	}
}

func (r *goalTimerRig) approve(key string) {
	r.t.Helper()
	doc := "spec-" + key
	r.apply(intake.DispatchArtifact{Key: key, Issue: &dispatch.Issue{Key: key, PrimaryArtifactID: doc},
		ArtifactID: doc, Kind: intake.DispatchArtifactApproved, Version: 1, Actor: dispatch.Actor{Kind: "user", ID: "operator"},
		Mark: record.EventMark{Seq: r.seq + 1, At: r.clock.Now()}})
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		version, approved, err := r.records.StandingSpecApproval(ctx, tx, key)
		if err == nil && (!approved || version != 1) {
			return fmt.Errorf("%s's standing spec approval = %d, %t; want approved version 1", key, version, approved)
		}
		return err
	})
}

func (r *goalTimerRig) move(key, kind, status string) {
	r.t.Helper()
	i := r.issue(key)
	r.apply(intake.DispatchIssue{Key: key, Type: kind, Seq: r.seq + 1, Status: status, StatusChanged: true,
		Title: i.Title, Rank: i.Rank, ResolvedRepo: liveRepo, HandedOver: true, PersonActor: "operator"})
}

func (r *goalTimerRig) readmit(key string) {
	r.t.Helper()
	old := r.issue(key)
	r.move(key, "issue.updated", "todo")
	i := r.issue(key)
	if i.Phase != phase.Admitted || i.Generation <= old.Generation || i.WorkStart != nil {
		r.t.Fatalf("a todo after backlog left %s in %s at generation %d with receipt %+v; want re-admitted after generation %d, receipt cleared", key, i.Phase, i.Generation, i.WorkStart, old.Generation)
	}
	if g := r.goal(key); g != nil {
		r.t.Fatalf("re-admission without a new design report opened %+v", g)
	}
}

func (r *goalTimerRig) merge(key string, number int) {
	r.t.Helper()
	// The fixture starts at merging so the timer test need not run the phase workers.
	mergingPhase(r.t, r.pool, key)
	head := fmt.Sprintf("head-%d", number)
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: liveRepo, Number: number,
			Branch: claim.IssueBranch(key), Base: "main", HeadSHA: head, State: record.PullRequestOpen})
	})
	r.apply(intake.PullRequestMerged{Repo: liveRepo, Number: number, HeadSHA: head, Base: "main",
		MergeSHA: fmt.Sprintf("merge-%d", number), MergedAt: r.clock.Now()})
	if i := r.issue(key); i.Phase != phase.Verifying || i.Merge.Number != number {
		r.t.Fatalf("merge #%d left %s in %s at merge %+v, want verifying at that merge", number, key, i.Phase, i.Merge)
	}
}

func (r *goalTimerRig) startNextChange() {
	r.t.Helper()
	r.advance(goalHour / 2)
	before := r.issue(goalRootA)
	r.move(goalRootA, "issue.updated", "todo")
	after := r.issue(goalRootA)
	if before.Phase != phase.Verifying || after.Generation <= before.Generation || !record.OnNextChange(after) || after.WorkStart == nil {
		r.t.Fatalf("next change did not take %s from verifying into a started new generation: before %s, gen %d; after %+v", goalRootA, before.Phase, before.Generation, after)
	}
}

func (r *goalTimerRig) pauseForTwoIntervals() {
	r.t.Helper()
	notice := r.oneRow(goalRootA, record.OutboxKindNotice)
	timer := r.oneRow(goalRootA, record.OutboxKindGoalCheckDue)
	if _, err := r.projectPause.service.Pause(r.ctx, pauseOperator, "fixture: provider unavailable"); err != nil {
		r.t.Fatalf("pause the project: %v", err)
	}
	r.advance(2 * goalHour)
	r.drain()
	r.wantPublications("two intervals paused", goalRootA)
	// Keeping this exact queued notice until resume distinguishes holding from deleting at pause.
	if got := r.oneRow(goalRootA, record.OutboxKindNotice); got != notice {
		r.t.Fatalf("pause replaced notice row %d with %d", notice, got)
	}
	if got := r.oneRow(goalRootA, record.OutboxKindGoalCheckDue); got != timer {
		r.t.Fatalf("pause ran the held timer row %d, leaving %d", timer, got)
	}
}

func (r *goalTimerRig) resume(keepOldOpening bool) {
	r.t.Helper()
	if !keepOldOpening {
		if _, _, err := r.projectPause.service.Resume(r.ctx, pauseOperator); err != nil {
			r.t.Fatalf("resume the project: %v", err)
		}
		return
	}
	// Use the real resume transaction, omitting only the invalidation from its callback.
	resumed, err := r.trees.Resume(r.ctx, store.ResumeRequest{Project: r.cfg.Project, By: pauseOperator, At: r.clock.Now(),
		MarkHeld: func(ctx context.Context, tx pgx.Tx, held store.Pause) error {
			_, err := r.records.MarkPauseHeldRows(ctx, tx, r.cfg.Project, held.ID, r.clock.Now())
			return err
		}})
	if err != nil {
		r.t.Fatalf("resume without invalidating the opening: %v", err)
	}
	r.projectPause.applyResumePass(r.ctx, resumed.Pause)
}

func (r *goalTimerRig) advance(by time.Duration) { r.clock.(*waveClock).advance(by) }

func (r *goalTimerRig) drainDue() {
	r.t.Helper()
	if drained, _ := r.runner.drain(r.ctx, "", []record.OutboxKind{record.OutboxKindGoalCheckDue}); !drained {
		r.t.Fatal("the goal timer queue did not drain")
	}
}

func (r *goalTimerRig) drain() {
	r.t.Helper()
	r.drainDue()
	if drained, _ := r.runner.drain(r.ctx, "", []record.OutboxKind{record.OutboxKindNotice}); !drained {
		r.t.Fatal("the architect notice queue did not drain")
	}
}

func (r *goalTimerRig) executeLeased(row record.OutboxRow) {
	r.t.Helper()
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		leased, err := r.records.OutboxLeased(ctx, tx, row.ID, row.LeaseToken)
		if err == nil && !leased {
			return fmt.Errorf("row %d was removed or lost its lease before delivery", row.ID)
		}
		return err
	})
	if err := r.runner.execute(r.ctx, row); err != nil {
		r.t.Fatalf("execute leased %s row %d: %v", row.Kind, row.ID, err)
	}
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		return r.records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
	})
	if _, exists := outboxRowOf(r.t, r.pool, row.ID); exists {
		r.t.Fatalf("row %d still stands after its executor settled", row.ID)
	}
}

func (r *goalTimerRig) rows(key string, kind record.OutboxKind) []int64 {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id from outbox where issue = $1 and kind = $2 and
		(kind <> 'notice' or payload->>'kind' = $3) order by id`, key, string(kind), string(record.GoalCheckNotice))
	if err != nil {
		r.t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		r.t.Fatal(err)
	}
	return ids
}

func (r *goalTimerRig) oneRow(key string, kind record.OutboxKind) int64 {
	r.t.Helper()
	if rows := r.rows(key, kind); len(rows) == 1 {
		return rows[0]
	} else {
		r.t.Fatalf("%s goal rows of kind %s = %v, want one", key, kind, rows)
		return 0
	}
}

func (r *goalTimerRig) onePending(key string, first int64) error {
	if rows := r.rows(key, record.OutboxKindNotice); !slices.Equal(rows, []int64{first}) {
		return fmt.Errorf("%s's waiting goal checks = %v, want only the first row %d", key, rows, first)
	}
	return nil
}

func (r *goalTimerRig) requireEnded(key string) {
	r.t.Helper()
	if g := r.goal(key); g != nil {
		r.t.Fatalf("%s's goal should have ended, still open: %+v", key, g)
	}
	for _, kind := range []record.OutboxKind{record.OutboxKindGoalCheckDue, record.OutboxKindNotice} {
		if rows := r.rows(key, kind); len(rows) != 0 {
			r.t.Fatalf("ended goal of %s retained %s rows %v", key, kind, rows)
		}
	}
}

func (r *goalTimerRig) runOutbox() func() {
	r.t.Helper()
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan struct{})
	runner := r.runner
	go func() {
		defer close(done)
		runner.Run(ctx)
	}()
	stop := func() { cancel(); <-done }
	r.t.Cleanup(stop)
	return stop
}

func (r *goalTimerRig) timerArmed(at time.Time) bool {
	clock := r.clock.(*waveClock)
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return slices.ContainsFunc(clock.timers, func(timer *waveTimer) bool { return !timer.done && timer.due.Equal(at) })
}

func (r *goalTimerRig) awaitPublications(n int) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("%d goal checks to reach the architect", n), func() bool {
		return len(r.publisher.publications()) >= n
	})
}

func (r *goalTimerRig) checkPublications(key string, want ...time.Time) error {
	r.t.Helper()
	all := r.publisher.publications()
	got := all[r.seen:]
	r.seen = len(all)
	if len(got) != len(want) {
		return fmt.Errorf("%s got %d goal-check publishes (%+v), want %d at %v", key, len(got), got, len(want), want)
	}
	topic := architectTopic(r.t, key)
	for n, sent := range got {
		if sent.topic != topic || !sent.at.Equal(want[n]) || sent.notice.Role != claim.RoleArchitect ||
			sent.notice.GoalCheck == nil || sent.notice.GoalCheck.Opening == "" ||
			!strings.Contains(sent.notice.Reason, "Run the goal check of "+key+" with skill://legion-goal-check: spec dispatch://"+key+"/spec") ||
			!strings.HasSuffix(sent.notice.Reason, "goal-check document dispatch://"+key+"/artifact/goal-check-md.") {
			return fmt.Errorf("goal-check publish %d: %+v, want topic %s at %s with %s's opening and links", n+1, sent, topic, want[n], key)
		}
	}
	return nil
}

func (r *goalTimerRig) wantPublications(when, key string, want ...time.Time) {
	r.t.Helper()
	if err := r.checkPublications(key, want...); err != nil {
		r.t.Fatalf("%s: %v", when, err)
	}
}

func (r *goalTimerRig) rejectPrematureWake(key string) {
	r.t.Helper()
	if got := r.publisher.publications(); len(got) != 1 || !got[0].at.Equal(r.clock.Now()) {
		r.t.Fatalf("the control must really publish one premature goal check now, got %+v", got)
	}
	if err := r.checkPublications(key); err == nil {
		r.t.Fatal("the no-wake check accepted a premature goal check")
	} else {
		r.t.Log(err)
	}
}

type goalTimerPublication struct {
	topic  string
	at     time.Time
	notice record.Notice
}

type goalTimerPublisher struct {
	outboxPublisher
	now     func() time.Time
	mu      sync.Mutex
	waiting bool
	sent    []goalTimerPublication
}

func (p *goalTimerPublisher) Publish(_ context.Context, topic, _ string, payload any, _ string) (string, error) {
	if notice, ok := payload.(record.Notice); ok && notice.Kind == record.GoalCheckNotice {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.waiting {
			return "", notify.ErrHolderUnresponsive
		}
		p.sent = append(p.sent, goalTimerPublication{topic: topic, at: p.now(), notice: notice})
	}
	return "ses-goal-architect", nil
}

func (p *goalTimerPublisher) publications() []goalTimerPublication {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.sent)
}

// The controls bias only the reads that feed the rule under test. The executor still queues and
// publishes the resulting notices through PostgreSQL and the daemon's actual outbox.
type goalTimerSelectors struct {
	projectRecords
	assumeApproval string
	assumeStart    string
	ignorePending  bool
	deliverOpening *record.GoalCheck
}

func (s *goalTimerSelectors) StandingSpecApproval(ctx context.Context, tx pgx.Tx, key string) (int, bool, error) {
	if key == s.assumeApproval {
		return 1, true, nil
	}
	return s.projectRecords.StandingSpecApproval(ctx, tx, key)
}

func (s *goalTimerSelectors) StandingSpecApprovals(ctx context.Context, tx pgx.Tx, project string) (map[string]int, error) {
	approvals, err := s.projectRecords.StandingSpecApprovals(ctx, tx, project)
	if err == nil && s.assumeApproval != "" {
		approvals[s.assumeApproval] = 1
	}
	return approvals, err
}

func (s *goalTimerSelectors) withAssumedStart(issue *record.Issue) {
	if issue != nil && issue.Key == s.assumeStart && issue.WorkStart == nil {
		issue.WorkStart = &record.WorkStartMark{Generation: issue.Generation}
	}
}

func (s *goalTimerSelectors) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	i, err := s.projectRecords.Issue(ctx, tx, key)
	s.withAssumedStart(i)
	return i, err
}

func (s *goalTimerSelectors) LiveIssues(ctx context.Context, tx pgx.Tx, project string) ([]record.Issue, error) {
	issues, err := s.projectRecords.LiveIssues(ctx, tx, project)
	for n := range issues {
		s.withAssumedStart(&issues[n])
	}
	return issues, err
}

func (s *goalTimerSelectors) GoalCheckNoticePending(ctx context.Context, tx pgx.Tx, key, opening string) (bool, error) {
	if s.ignorePending {
		return false, nil
	}
	return s.projectRecords.GoalCheckNoticePending(ctx, tx, key, opening)
}

func (s *goalTimerSelectors) GoalCheckOf(ctx context.Context, tx pgx.Tx, key string) (*record.GoalCheck, error) {
	if g := s.deliverOpening; g != nil && key == g.Issue {
		return g, nil
	}
	return s.projectRecords.GoalCheckOf(ctx, tx, key)
}
