package daemon

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The cases of this file are the daemon's own starts of a claim a daemon before this one failed for
// OpenAI's cyber-policy refusal of its session's content, and held. One rule holds for every model
// fallback (dispatch://LINUX-2296/comment/7ff463a6-225f-4e14-9e4b-3f213e7eff98): such a claim is a
// claim failed for a provider error that cannot clear, and every start of the daemon's own retries
// it, resuming its recorded session, where the daemon before refused each of them. The refused
// model's cooldown in that session's transcript decides when the session goes back to that model.

// releasedCauses are the two causes such a claim carries here: `cyber_policy`, the word the daemon
// before held it under, and `provider_error`, the word the claim store reads for it once migration
// 20261205174728_release_cyber_policy_holds has cleared claims.held_for.
var releasedCauses = []supervise.FailureCause{supervise.CauseCyberPolicy, supervise.CauseProviderError}

// heldForCyberPolicy is the stored claim of a role that daemon failed on OpenAI's cyber-policy
// refusal, with the sentence it wrote for it and its recorded session, under cause.
func heldForCyberPolicy(c supervise.Claim, cause supervise.FailureCause) supervise.Claim {
	c.Generation, c.State, c.Session, c.SessionFile = 1, supervise.StateFailed, "ses-refused", "/tmp/refused.jsonl"
	c.FailureCause = cause
	c.Failure = "a provider error that cannot clear ended a turn this claim's agent ran with no prompt of the daemon's: OpenAI's cyber_policy refusal of this session's content"
	c.FailedAt = time.Now()
	return c
}

// The controller keeper retries a failed controller after a wait that doubles (controllerKeeper),
// whatever failed it: a controller the daemon before held for a cyber-policy refusal, which its
// keeper retried no more, is launched again at the keeper's first look.
func TestTheKeeperRetriesAControllerAnEarlierDaemonHeldForCyberPolicy(t *testing.T) {
	t.Parallel()
	token := claim.ControllerToken("legion")
	for _, cause := range releasedCauses {
		t.Run(string(cause), func(t *testing.T) {
			t.Parallel()
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			if _, _, err := sup.Create(context.Background(), heldForCyberPolicy(supervise.Claim{Token: token, Project: "legion", Role: claim.RoleController}, cause), ""); err != nil {
				t.Fatalf("create the failed controller: %v", err)
			}
			k := newControllerKeeper(context.Background(), sup, "legion", time.Minute, 0, slog.New(slog.DiscardHandler))
			clock := time.Now()
			k.now = func() time.Time { return clock }
			m, _ := sup.Machine(token)
			// Five looks, each past the longest wait the keeper ever takes.
			for range 5 {
				if err := k.keep(); err != nil {
					t.Fatalf("keep: %v", err)
				}
				m.Wait()
				if m.Claim().State != supervise.StateFailed {
					break
				}
				clock = clock.Add(2 * controllerRetryMax)
			}
			if launches := len(resumesOf(rt, token)) + len(rt.CallsOf("Spawn")); launches != 1 || m.Claim().State != supervise.StateLaunching {
				t.Fatalf("the keeper left the controller %s after %d launches, want it retried once", m.Claim().State, launches)
			}
		})
	}
}

// A start row the workflow or admission writes for a failed or retired claim retries it (the
// outbox's start): the next phase start of a role, a child architect's next phase start, a return
// to work's start, the sweep's start of a root architect, and a row an older daemon wrote for the
// held phase's retry, which carries ResendEntry. Each retries a claim the daemon before held for a
// cyber-policy refusal as any other, resuming its recorded session, and tells the workflow nothing:
// the row finishes, the claim launches once on ses-refused, and no failure is applied again. The
// daemon before finished each such row without acting, and for a start of the issue's phase
// applied the claim's failure again to hold the issue for its architect. A root's architect starts
// under the gate root the outbox reads on the Dispatch chain, its own key, whatever gate root it
// last ran under: the held architect here last ran under another, as a member's does before its
// issue becomes a root.
func TestAStartRowRetriesAClaimAnEarlierDaemonHeldForCyberPolicy(t *testing.T) {
	t.Parallel()
	for _, cause := range releasedCauses {
		for _, tc := range []struct {
			name   string
			role   claim.Role
			state  supervise.ClaimState
			phase  phase.Phase
			resend bool
		}{
			{"a start of a failed worker", claim.RoleTester, supervise.StateFailed, phase.Testing, false},
			{"a start of a worker an operator stopped after it failed", claim.RoleTester, supervise.StateRetired, phase.Testing, false},
			{"an older daemon's row of the held phase's retry", claim.RoleTester, supervise.StateFailed, phase.Testing, true},
			{"a start of the root's architect", claim.RoleArchitect, supervise.StateFailed, "", false},
		} {
			t.Run(string(cause)+": "+tc.name, func(t *testing.T) {
				t.Parallel()
				pool := isolatedOutboxPool(t)
				records := record.NewStore()
				issuePhase := phase.Testing
				if tc.phase != "" {
					issuePhase = tc.phase
				}
				issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: issuePhase, Generation: 1, Status: "testing"}
				putOutboxIssue(t, pool, records, issue)
				sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
				// A retired claim's start provisions the issue's workspace before it launches the
				// agent again; the issue's pod provisions it here, so the start provisions nothing
				// on this host.
				rt.InPod = tc.state == supervise.StateRetired
				token := mustClaimToken(t, issue.Key, tc.role)
				held := heldForCyberPolicy(supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: tc.role}, cause)
				held.State = tc.state
				if tc.role == claim.RoleArchitect {
					held.LaunchTree = "LEGION-100"
					if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
						return records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: issue.Key, Project: "LEGION", Seq: 1,
							Status: record.Carry(issue.Status), Parent: record.Carry("")})
					}); err != nil {
						t.Fatalf("seed the copy's row of %s under no parent: %v", issue.Key, err)
					}
				}
				if _, _, err := sup.Create(context.Background(), held, ""); err != nil {
					t.Fatalf("create the held %s: %v", tc.role, err)
				}
				failures := &claimFailures{}
				clock := time.Now()
				runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion",
					now: func() time.Time { return clock }, stateDir: t.TempDir(), handlers: []intake.Handler{failures}}
				enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: tc.role,
					Generation: 1, Phase: tc.phase, Task: "Work on it.", ResendEntry: tc.resend}, clock))

				if err := runner.RunOnce(context.Background()); err != nil {
					t.Fatalf("run the start: %v", err)
				}
				m, _ := sup.Machine(token)
				m.Wait()
				if rows := outboxRows(t, pool); rows != 0 {
					t.Fatalf("the start left %d rows, want it finished", rows)
				}
				if facts := failures.applied(); len(facts) != 0 {
					t.Fatalf("the start told the workflow %+v, want nothing: the claim runs again", facts)
				}
				got := m.Claim()
				if resumes := len(resumesOf(rt, token)); resumes != 1 || len(rt.CallsOf("Spawn")) != 0 || got.State != supervise.StateLaunching ||
					got.Session != "ses-refused" || got.Abandoned.Session != "" {
					t.Fatalf("after the start the %s is %s, session %q (abandoned %q), with %d resumes and %d spawns; want it launching once on ses-refused",
						tc.role, got.State, got.Session, got.Abandoned.Session, resumes, len(rt.CallsOf("Spawn")))
				}
				if resumed := resumesOf(rt, token)[0].Spec.Tree; tc.role == claim.RoleArchitect && resumed != issue.Key {
					t.Fatalf("the start launched the root's architect under %q, want its own key %s, the gate root on the Dispatch chain", resumed, issue.Key)
				}
			})
		}
	}
}

// The release before stored a claim it held for OpenAI's cyber-policy refusal as `provider_error`
// beside claims.held_for `cyber_policy`, and wrote the held phase's retry, a start someone decided,
// with the outbox key `decided`. This release's record.SuperviseRequest has no field for that key,
// and the outbox decodes a row strictly, so the row is refused and kept to run again while it
// carries the key: the control. Migration 20261205174728_release_cyber_policy_holds clears held_for
// and takes the key off every supervise row. The daemon booted on the migrated store then reads the
// claim back failed under `provider_error` with its session, and the start runs at its next attempt
// and retries the claim, resuming that session.
func TestAHeldClaimAndADecidedStartTheReleaseBeforeWroteRunOnceTheMigrationRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing"}
	st := outboxTreeStore(t, pool, issue.Key)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, issue)
	token := mustClaimToken(t, issue.Key, claim.RoleTester)
	if err := st.PutClaim(ctx, heldForCyberPolicy(supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, TreeEpoch: 1, Issue: issue.Key, Role: claim.RoleTester},
		supervise.CauseProviderError)); err != nil {
		t.Fatalf("store the held tester: %v", err)
	}
	if _, err := pool.Exec(ctx, `update claims set held_for = 'cyber_policy' where token = $1`, string(token)); err != nil {
		t.Fatalf("hold the tester as the release before stored it: %v", err)
	}
	clock := time.Now()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester,
		Generation: 1, Phase: phase.Testing, Task: "Work on it.", ResendEntry: true}, clock))
	if _, err := pool.Exec(ctx, `update outbox set payload = payload || '{"decided": true}' where kind = 'supervise'`); err != nil {
		t.Fatalf("mark the start decided as the release before wrote it: %v", err)
	}

	rt := fake.NewRuntime()
	// boot is a daemon's boot on the store as it stands: its supervisor restores every claim the
	// store reads back, and its outbox runs the rows due.
	boot := func() (*supervisor, *outbox) {
		t.Helper()
		sup := newSupervisor(ctx, st, "legion", t.TempDir(), quietLogger())
		sup.deps = supervise.Deps{
			Runtime: rt, Conns: fake.NewConns(), Store: st, Specs: outboxSpecs{}, Clock: stillClock{}, Log: quietLogger(),
			Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
			Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
			PluginContract: 24,
			RefreshGate:    supervise.NewRefreshGate(0),
		}
		t.Cleanup(sup.stop)
		claims, err := st.Claims(ctx)
		if err != nil {
			t.Fatalf("read the stored claims: %v", err)
		}
		if _, err := sup.restore(ctx, claims); err != nil {
			t.Fatalf("restore the stored claims: %v", err)
		}
		return sup, &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: st, project: "legion",
			now: func() time.Time { return clock }, stateDir: t.TempDir()}
	}
	tester := func(sup *supervisor) supervise.Claim {
		t.Helper()
		m, ok := sup.Machine(token)
		if !ok {
			t.Fatalf("the boot restored no machine of %s", token)
		}
		m.Wait()
		return m.Claim()
	}
	// starts counts the supervise rows the outbox holds: the store's own writes may queue rows of
	// other kinds beside them.
	starts := func() int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'supervise'`).Scan(&n); err != nil {
			t.Fatalf("count the supervise rows: %v", err)
		}
		return n
	}

	sup, runner := boot()
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the start: %v", err)
	}
	if rows, got := starts(), tester(sup); rows != 1 || len(resumesOf(rt, token)) != 0 || got.State != supervise.StateFailed {
		t.Fatalf("the start that carries decided left %d rows and the tester %s after %d resumes; want the row kept and the tester failed",
			rows, got.State, len(resumesOf(rt, token)))
	}
	sup.stop()

	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	var release string
	for _, migration := range all {
		if migration.Name == "20261205174728_release_cyber_policy_holds.up.sql" {
			release = migration.SQL
		}
	}
	if release == "" {
		t.Fatal("no embedded migration 20261205174728_release_cyber_policy_holds")
	}
	if _, err := pool.Exec(ctx, release); err != nil {
		t.Fatalf("run the migration over the stored rows: %v", err)
	}
	var heldFor string
	if err := pool.QueryRow(ctx, `select held_for from claims where token = $1`, string(token)).Scan(&heldFor); err != nil || heldFor != "" {
		t.Fatalf("the tester's held_for after the migration = %q (%v), want it cleared", heldFor, err)
	}

	sup, runner = boot()
	if got := tester(sup); got.State != supervise.StateFailed || got.FailureCause != supervise.CauseProviderError || got.Session != "ses-refused" {
		t.Fatalf("the boot reads the tester %s under %q recording %q, want it failed under provider_error with ses-refused", got.State, got.FailureCause, got.Session)
	}
	// Past the row's backoff.
	clock = clock.Add(24 * time.Hour)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the start again: %v", err)
	}
	got := tester(sup)
	if rows := starts(); rows != 0 || len(resumesOf(rt, token)) != 1 || len(rt.CallsOf("Spawn")) != 0 || got.State != supervise.StateLaunching || got.Session != "ses-refused" {
		t.Fatalf("after the migration the start left %d rows and the tester %s on %q after %d resumes and %d spawns; want the row finished and the tester launching once on ses-refused",
			rows, got.State, got.Session, len(resumesOf(rt, token)), len(rt.CallsOf("Spawn")))
	}
}
