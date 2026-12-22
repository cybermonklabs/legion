package workflow

import (
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// claimSuspensionRemovedUpgrade is 20261222043500_claim_suspension_removed, the migration that
// releases every suspended claim.
const claimSuspensionRemovedUpgrade = 20261222043500

// This release has no suspension, so the upgrade releases every claim a v28 database holds
// suspended, whatever recorded it: the operator, the controller, the idle release, the daemon, a
// root's exit, or none known. Each comes out queued with no process recorded (its pod and process
// are gone; the recorded session is kept, so the next start resumes it, R6), and no claim is left
// in a state this release's code cannot read. The migration only releases the row; two production
// paths do the rest, and the test runs both over the migrated row:
//
//   - the boot's own start of every queued owner of an open step in a running tree
//     (queuedPhaseOwners, through intake.DaemonBooted) queues the claim's start at its step, with
//     the work its step's entry names;
//   - the claim's machine, built from the migrated row, retires the phase task the suspension left
//     on it at its first decision (supervise's endRetiresOf), so that start hands over its step's
//     task and not the old one.
//
// Each row is seeded as v28 writes it: the state suspended, its source in claims.suspended_by
// under v28's check of six sources, a process recorded and a phase task held.
func TestTheUpgradeReleasesEverySuspendedClaimToItsStep(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: entryIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: entryIssue,
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}
	for _, source := range []string{"operator", "controller", "released", "daemon", "exit", "unknown"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			ctx := t.Context()
			project, err := claim.ProjectToken("LEGION")
			if err != nil {
				t.Fatal(err)
			}
			token, err := claim.NewToken(project, entryIssue, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			// v28's schema of claims: the way back of the migration under test puts the state
			// and the two columns back, and v28's check admits all six sources.
			wayBack, err := migrations.WayBack(claimSuspensionRemovedUpgrade)
			if err != nil {
				t.Fatalf("read the way back: %v", err)
			}
			if _, err := pool.Exec(ctx, wayBack, pgx.QueryExecModeSimpleProtocol); err != nil {
				t.Fatalf("run the way back: %v", err)
			}
			if _, err := pool.Exec(ctx, `alter table claims drop constraint claims_suspended_by_check;
				alter table claims add constraint claims_suspended_by_check
				check (suspended_by in ('', 'unknown', 'operator', 'daemon', 'exit', 'released', 'controller'))`,
				pgx.QueryExecModeSimpleProtocol); err != nil {
				t.Fatalf("widen the check to v28's sources: %v", err)
			}
			seedAt(t, pool, issue, phase.Implementing)
			seedSlot(t, pool, record.Slot{Issue: entryIssue, Index: 0})
			seedEntryRow(t, pool, claim.RoleImplementer, token)
			if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
				state, suspended_by, locator, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, $2, 'LEGION-208', 'LEGION-208', 'implementer', 1, 'ses', '/sessions/ses.jsonl', 'suspended', $3,
				jsonb_build_object('runtime', 'tmux', 'claim', $1::text, 'incarnation', '1:2'), 0, 0, 0, 0)`,
				string(token), project, source); err != nil {
				t.Fatalf("seed the claim v28 holds suspended by %s: %v", source, err)
			}
			if _, err := pool.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, phase, generation, entry)
				values ($1, 'outbox:7', 'the task the suspension left', now(), 'implementing', 1, $2)`, string(token), seededEntry-1); err != nil {
				t.Fatalf("seed the phase task the suspended claim holds: %v", err)
			}
			seedGivenEntry(t, pool, token, seededEntry-1)

			upgrade(t, pool, claimSuspensionRemovedUpgrade)

			var state, session string
			var processGone bool
			if err := pool.QueryRow(ctx, `select state, session, locator is null from claims where token = $1`, string(token)).
				Scan(&state, &session, &processGone); err != nil {
				t.Fatalf("read the upgraded claim: %v", err)
			}
			if state != string(supervise.StateQueued) || !processGone || session != "ses" {
				t.Fatalf("the claim v28 held suspended by %s is %s (no process %t) on session %q after the upgrade; want queued, no process, its session kept",
					source, state, processGone, session)
			}
			states := make([]string, 0, len(supervise.States()))
			for _, s := range supervise.States() {
				states = append(states, string(s))
			}
			var unreadable int
			if err := pool.QueryRow(ctx, `select count(*) from claims where state <> all($1)`, states).Scan(&unreadable); err != nil || unreadable != 0 {
				t.Fatalf("claims in a state this release cannot read after the upgrade = %d (%v), want none", unreadable, err)
			}

			engine := testEngine(config.DesignGateRootIssues, nil)
			if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
				t.Fatalf("apply the boot: %v", err)
			}
			starts := superviseRowsOf(t, pool, entryIssue, "start")
			if len(starts) != 1 || starts[0].Task != seededEntryTask || starts[0].Entry != seededEntry {
				t.Fatalf("the boot queued %+v for the released claim, want one start at its step's entry %d carrying %q", starts, seededEntry, seededEntryTask)
			}

			st, err := store.Open(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatalf("open the store: %v", err)
			}
			t.Cleanup(st.Close)
			released, found, err := st.ReadClaim(ctx, token)
			if err != nil || !found {
				t.Fatalf("read the released claim through the store = %t, %v", found, err)
			}
			machine, err := supervise.NewMachine(ctx, supervise.Deps{
				Runtime: fake.NewRuntime(), Conns: fake.NewConns(), Store: st, Clock: supervise.RealClock{},
				Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
				Limits:   supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
				Timeouts: supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
				// Any contract the machine accepts: the decision under test reads none.
				PluginContract: 1,
			}, released)
			if err != nil {
				t.Fatalf("build the released claim's machine: %v", err)
			}
			if err := machine.Handle(ctx, supervise.MessageMarked{Claim: token, At: time.Now()}); err != nil {
				t.Fatalf("the machine's first decision: %v", err)
			}
			machine.Wait()
			var held bool
			if err := pool.QueryRow(ctx, `select exists (select 1 from pending_task_deliveries where claim_token = $1)`, string(token)).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if held || machine.Claim().Pending != nil {
				t.Fatalf("after the machine's first decision the released claim still holds the task the suspension left (stored %t, held %+v); want it retired",
					held, machine.Claim().Pending)
			}
		})
	}
}

// upgrade runs the embedded up migration stamped version over pool, the statements the store
// applies for it.
func upgrade(t *testing.T, pool *pgxpool.Pool, version int) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == version })
	if at < 0 {
		t.Fatalf("no embedded migration is stamped %d", version)
	}
	if _, err := pool.Exec(t.Context(), all[at].SQL, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run %s: %v", all[at].Name, err)
	}
}
