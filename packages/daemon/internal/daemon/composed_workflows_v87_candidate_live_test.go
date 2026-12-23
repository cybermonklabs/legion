//go:build e2e

package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

type v87Claim struct {
	Token, State, Session, Role, Issue string
	Generation                         uint64
}

type v87Snapshot struct {
	Rows     map[string]json.RawMessage
	Claims   []v87Claim
	Versions []int
}

func proveV87EarlyCohort(t *testing.T) {
	t.Helper()
	realAgent := v87RealAgentStep(t)
	var db earlyV87Databases
	switch seed := os.Getenv(v87SeedEnv); seed {
	case "", "writers":
		db = captureV87Early(t)
	case v87SeedCopy:
		db = captureV87Copy(t)
	default:
		t.Fatalf("v-in-flight has no seed %q (writers or %s)", seed, v87SeedCopy)
	}
	// LEGION_E2E_COMPOSED_SEED_DUMP keeps the seed as the earlier releases' writers and boots left
	// it, before any control plant and before this release's first Store.Migrate, for other drivers
	// to start from. Hosted runs leave it unset.
	if os.Getenv("LEGION_E2E_COMPOSED_SEED_DUMP") != "" {
		composedDump(t, "v87-seed-daemon.dump", db.daemon)
		composedDump(t, "v87-seed-dispatch.dump", db.dispatch)
		composedDump(t, "v87-seed-paused-daemon.dump", db.pausedDaemon)
		composedDump(t, "v87-seed-paused-dispatch.dump", db.pausedDispatch)
	}
	control := os.Getenv("LEGION_E2E_COMPOSED_HOLDS_CONTROL")
	if control == "v87-overlap" {
		controlV87Overlap(t, db)
	}
	// Every run reads the paused copy's premise before the candidate touches it; the ended-pause
	// control trips this comparison, not a branch of its own.
	assertV87StoredPause(t, db)
	before := snapshotV87(t, db.daemon, db.project)
	pausedBefore := snapshotV87(t, db.pausedDaemon, db.project)
	composedCapture(t, "v87-before.json", before)
	composedCapture(t, "v87-paused-before.json", pausedBefore)
	if control == "v87-lost-review-claim" {
		plantV87LostReviewClaim(t, db)
	}
	if control == "v87-lose-issue-record" {
		plantV87LostIssueRecord(t, db)
	}
	forward, pg := migrateV87Early(t, db, db.daemon, before)
	if control == "v87-omit-default-migration" {
		r, board, _ := bootV87Candidate(t, db, db.daemon, db.dispatch, false)
		defer board.stop()
		defer r.d.stop()
		for _, old := range db.issues {
			if old.Form != "legacy-implementing" {
				continue
			}
			visible := r.d.state().Issues[old.Issue]
			var generation int64
			if err := forward.Pool().QueryRow(t.Context(), `select generation from issues where key = $1`, old.Issue).Scan(&generation); err != nil ||
				visible.Phase == "" || generation != old.Generation {
				t.Fatal("v87 omission probe did not see the original implementing issue after the candidate boot")
			}
			composedCapture(t, "v87-whole-migration-omission.json", map[string]any{
				"omitted_version": 20261207052831, "issue": old.Issue, "phase": visible.Phase,
				"reached_boot": true, "loaded_revision": obsoleteHoldsLoadedRevision,
			})
			assertV87DefaultRun(t, forward.Pool(), old)
			t.Fatal("v87 omission probe still observed the implementing issue's default plan")
		}
		t.Fatal("v87 omission probe has no earlier implementing issue")
	}
	paused, pausedPG := migrateV87Early(t, db, db.pausedDaemon, pausedBefore)
	composedCapture(t, "v87-post-migrate.json", pg)
	composedCapture(t, "v87-paused-post-migrate.json", pausedPG)

	for _, old := range db.issues {
		assertV87DefaultRun(t, forward.Pool(), old)
		if old.Form == "held-early" {
			entry := readObsoleteHoldsEntry(t, forward.Pool(), old.Issue, "default")
			if entry.ClaimState != "failed" || entry.Session != old.Session {
				t.Fatal("v87 migration changed the entered old hold's claim state or session")
			}
			f := obsoleteHoldsFixture{Project: db.project, Issue: old.Issue, Tree: old.Issue,
				Task: "default", Generation: uint64(old.Generation), Entry: entry}
			assertObsoleteHoldsStart(t, forward.Pool(), f, obsoleteHoldsStarts(t, forward.Pool(), f.Issue, f.Task))
		}
	}
	if control == "v87-missing-review-entry" {
		old := v87ReviewFixture(t, db)
		tag, err := forward.Pool().Exec(t.Context(), `update step_starts set entry = 0 where issue = $1 and generation = $2
			and task = 'default' and kind = 'step' and place = 4 and role = 'reviewer' and run = 'open' and entry = $3`,
			old.Issue, old.Generation, old.Entry)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("v87 reviewer plant did not clear one exact persisted entry: %v", err)
		}
	}
	for form, key := range db.settled {
		if form == "open-child" {
			continue
		}
		assertV87BoundaryIssue(t, forward.Pool(), key, form)
	}
	r, board, plans := bootV87Candidate(t, db, db.daemon, db.dispatch, false)
	booted := snapshotV87(t, db.daemon, db.project)
	assertV87ClaimContinuity(t, before.Claims, booted.Claims, "first candidate boot")
	assertV87NoRecordDeleted(t, before, booted, "first candidate boot", v87EvidenceTables...)
	composedCapture(t, "v87-first-boot.json", booted)
	verifyV87ParentWaitsOnItsOpenChild(t, r, board, db)
	for _, old := range db.issues {
		r.on(old.Issue)
		verifyV87Continuation(t, r, old)
	}
	for _, plan := range plans {
		r.on(plan.Issue)
		proveObsoleteHoldsPlan(t, r, plan)
	}
	for form, key := range db.settled {
		if form != "open-child" {
			assertV87BoundaryIssue(t, forward.Pool(), key, form)
		}
	}
	r.d.stop()
	board.stop()
	walked := snapshotV87(t, db.daemon, db.project)
	assertV87ClaimContinuity(t, before.Claims, walked.Claims, "completion of carried work")
	composedCapture(t, "v87-post-boot.json", walked)
	composedCapture(t, "v87-first-boot-launches.json", v87Launches(r.rt))

	pausedRig, pausedBoard, _ := bootV87Candidate(t, db, db.pausedDaemon, db.pausedDispatch, true)
	assertV87Pause(t, paused.Pool(), pausedRig, db, "candidate")
	pausedRig.d.stop()
	pausedBoard.stop()
	// No claim launches twice across the two boots: the check reads each launch the paused boot's
	// runtime recorded, the runtime that boot's daemon launched through. The repeated-launch
	// control has that runtime take each launch of the first boot again, through its own Spawn and
	// Resume (replayLaunches), so the paused boot's own record holds the first boot's launches too.
	if control == "v87-repeat-launch" {
		replayLaunches(t, pausedRig.rt, r.rt.Calls())
	}
	assertV87LaunchesOnce(t, r.rt.Calls(), pausedRig.rt.Calls())
	if control == "v87-repeat-launch" {
		t.Fatal("v87 repeated-launch control did not detect its duplicate observation")
	}
	pausedBooted := snapshotV87(t, db.pausedDaemon, db.project)
	assertV87ClaimContinuity(t, pausedBefore.Claims, pausedBooted.Claims, "paused candidate boot")
	composedCapture(t, "v87-paused-post-boot.json", pausedBooted)
	composedCapture(t, "v87-paused-boot-launches.json", v87Launches(pausedRig.rt))
	proveV87EarlyWayBack(t, db, pausedBefore)
	composedCapture(t, "v87-early-complete.json", map[string]any{
		"project": db.project, "issues": db.issues, "retained_claims": len(before.Claims),
		"paused_claims": len(pausedBefore.Claims), "pause": db.pause, "loaded_revision": obsoleteHoldsLoadedRevision,
		"seed": cmp.Or(os.Getenv(v87SeedEnv), "writers"), "private": os.Getenv(v87PrivateEnv) == "1",
		"real_agent": realAgent, "provisional": realAgent == v87RealAgentNotRun, "complete": true,
	})
}

// v87RealAgentNotRun is what a receipt says of v-in-flight's continuation with real agents where
// the run names no route for it; such a run stays provisional and is never v-in-flight's pass.
const v87RealAgentNotRun = "real-agent step not run"

// v87RealAgentInputs is the staging route the continuation with real agents takes, each from the
// environment: the model gateway's URL, the file holding its credential, and the staging Dispatch.
var v87RealAgentInputs = []string{"LEGION_E2E_COMPOSED_REAL_AGENT_GATEWAY_URL", "LEGION_E2E_COMPOSED_REAL_AGENT_KEY_FILE",
	"LEGION_E2E_COMPOSED_REAL_AGENT_DISPATCH_URL"}

// v87RealAgentStep is the state of the continuation with real agents: not run where the
// environment names none of its route. A route named in part, or named at all while no route exists
// to continue a preserved session of the earlier release with real agents, fails the run rather
// than passing without it.
func v87RealAgentStep(t *testing.T) string {
	t.Helper()
	var named []string
	for _, name := range v87RealAgentInputs {
		if os.Getenv(name) != "" {
			named = append(named, name)
		}
	}
	if len(named) == 0 {
		return v87RealAgentNotRun
	}
	if len(named) != len(v87RealAgentInputs) {
		t.Fatalf("the real-agent continuation's staging route is named in part (%s); name all of %s or none",
			strings.Join(named, ", "), strings.Join(v87RealAgentInputs, ", "))
	}
	if info, err := os.Stat(os.Getenv(v87RealAgentInputs[1])); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("%s names no readable credential file: %v", v87RealAgentInputs[1], err)
	}
	t.Fatalf("the real-agent continuation's staging route is named, but no staging route exists yet that holds a preserved " +
		"session of legion-v28.13.1 for a real agent to continue; unset its inputs to run the rest provisionally")
	return ""
}

func assertV87ClaimContinuity(t *testing.T, earlier, current []v87Claim, boundary string) {
	t.Helper()
	for _, old := range earlier {
		i := slices.IndexFunc(current, func(now v87Claim) bool { return now.Token == old.Token })
		if i < 0 {
			t.Fatalf("v87 lost earlier claim %s at %s", old.Token, boundary)
		}
		now := current[i]
		if old.Issue != now.Issue || old.Session != "" && old.Session != now.Session {
			t.Fatalf("v87 changed the issue or recorded session of earlier claim %s at %s", old.Token, boundary)
		}
	}
}

func migrateV87Early(t *testing.T, db earlyV87Databases, dsn string, before v87Snapshot) (*store.Store, v87Snapshot) {
	t.Helper()
	st, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if n, err := st.Migrate(t.Context()); err != nil || n == 0 {
		if os.Getenv("LEGION_E2E_COMPOSED_HOLDS_CONTROL") == "v87-omit-default-migration" {
			message := "no migration error was returned"
			if err != nil {
				message = err.Error()
			}
			composedCapture(t, "v87-whole-migration-omission.json", map[string]any{
				"omitted_version": 20261207052831, "first_failure": message, "applied": n,
				"reached_boot": false, "loaded_revision": obsoleteHoldsLoadedRevision,
			})
			// A later migration that needs the default task refuses an issue in implementing that
			// has none: the reason the control removes the default plan, observed at the chain.
			for _, old := range db.issues {
				if old.Phase == "implementing" && strings.Contains(message, "issue "+old.Issue+" at generation") &&
					strings.Contains(message, "holds 0 tasks") {
					t.Fatalf("v87 default-plan migration did not give %s its one default task at its step: the migration chain refused it: %s", old.Form, message)
				}
			}
			t.Fatalf("v87 whole-file omission stopped before boot after %d applied migrations: %s", n, message)
		}
		t.Fatalf("v87 candidate migration ran %d migrations: %v", n, err)
	}
	out := snapshotV87(t, dsn, db.project)
	if !slices.Equal(before.Claims, out.Claims) {
		for _, claim := range before.Claims {
			if !slices.Contains(out.Claims, claim) {
				t.Fatalf("v87 lost or changed the earlier claim %s before boot", claim.Token)
			}
		}
		t.Fatal("v87 migration added an unexpected project claim before boot")
	}
	assertV87NoRecordDeleted(t, before, out, "migration", slices.Sorted(maps.Keys(v87RecordKeys))...)
	if n, err := st.Migrate(t.Context()); err != nil || n != 0 {
		t.Fatalf("v87 second migration ran %d migrations, want zero: %v", n, err)
	}
	return st, out
}

func snapshotV87(t *testing.T, dsn, project string) v87Snapshot {
	t.Helper()
	ctx := t.Context()
	conn, err := connectV87Database(t, dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	s := v87Snapshot{Rows: map[string]json.RawMessage{}}
	for _, tab := range slices.Sorted(maps.Keys(v87RecordKeys)) {
		// An evidence table a later migration creates is absent from an earlier release's
		// database: it holds no record there.
		var exists bool
		if err := tx.QueryRow(ctx, `select to_regclass('public.' || $1) is not null`, tab).Scan(&exists); err != nil {
			t.Fatalf("look for the v87 %s table: %v", tab, err)
		}
		if !exists {
			s.Rows[tab] = json.RawMessage(`[]`)
			continue
		}
		where := "x.issue in (select key from issues where project = $1)"
		value := "to_jsonb(x)"
		switch tab {
		case "issues", "project_pauses":
			where = "project = $1"
		case "claims":
			// A claim's row leaves out the hashes of its secrets: boot_token_hash, capability_hash
			// and terminal_capability_hash, where 20261222212959 keeps a stopped claim's
			// capability_hash.
			where = "lower(project) = lower($1)"
			value += " - 'boot_token_hash' - 'capability_hash' - 'terminal_capability_hash'"
		}
		var rows json.RawMessage
		q := "select coalesce(jsonb_agg(item order by item), '[]'::jsonb) from (select " + value + " as item from " + tab + " x where " + where + ") entries"
		if err := tx.QueryRow(ctx, q, project).Scan(&rows); err != nil {
			t.Fatalf("read v87 %s snapshot: %v", tab, err)
		}
		s.Rows[tab] = rows
	}
	var raw []byte
	if err := tx.QueryRow(ctx, `select coalesce(jsonb_agg(jsonb_build_object('token', token, 'state', state, 'session', session,
		'role', role, 'issue', issue, 'generation', generation) order by token), '[]'),
		(select array_agg(version order by applied_at desc, version desc) from schema_version)
		from claims where lower(project) = lower($1)`, project).Scan(&raw, &s.Versions); err != nil {
		t.Fatalf("read v87 claims and schema versions: %v", err)
	}
	if err := json.Unmarshal(raw, &s.Claims); err != nil || len(s.Claims) == 0 || len(s.Versions) == 0 {
		t.Fatal("v87 snapshot did not enumerate claims and the recorded migrations")
	}
	return s
}

// v87RecordKeys names, for each table the snapshot reads, the columns that say which record a
// row is: the primary key where no migration of this release rewrites it. A step start keeps its
// issue alone, since 20261207052831 rekeys step_starts by generation, task, kind, place and
// starts, gives a no-plan issue's starts its default task and place, and 20261215102522 folds a
// generation-0 copy of a run into its generation-1 twin; a phase keeps its issue and role. Each
// table of v87EvidenceTables is keyed by its primary key, the same columns in the earlier
// releases' schema as in this one's where the table is in both. An attestation keeps the five
// columns of its key before 20261222161400_attestation_block_identity, which keeps every row and
// adds task_block_id and attester_block_id to that key.
var v87RecordKeys = map[string][]string{
	"issues": {"key"}, "claims": {"token"}, "project_pauses": {"id"},
	"issue_plans": {"issue", "generation", "version"}, "plan_tasks": {"issue", "generation", "task"},
	"step_starts": {"issue"}, "phases": {"issue", "role"},
	"task_attestations": {"issue", "generation", "task", "attester", "position"}, "defects": {"id"},
	"check_states": {"issue", "repo", "head", "check_id"}, "check_state_sets": {"issue", "repo", "head"},
	"close_reads": {"issue"}, "close_comments": {"key"}, "production_checks": {"issue", "opened_at"},
}

// v87EvidenceTables are the tables of evidence main holds, beside the seven of v-in-flight's
// records: attestations, defects, check states and their sets, close reads and comments, and
// production checks. Each record of them before the migrations is still there after the
// migrations and after the first candidate boot. Only defects, close_reads and production_checks
// exist in the earlier releases' schema; the rest hold no record before the migrations.
var v87EvidenceTables = []string{"check_state_sets", "check_states", "close_comments", "close_reads", "defects", "production_checks", "task_attestations"}

// assertV87NoRecordDeleted fails where a record of before, in one of tables, has no record of
// after (v87RecordKeys), naming boundary, what came between the two: "no record is deleted" of
// v-in-flight's expected result.
func assertV87NoRecordDeleted(t *testing.T, before, after v87Snapshot, boundary string, tables ...string) {
	t.Helper()
	for _, table := range tables {
		kept := map[string]bool{}
		for _, key := range v87RecordIdentities(t, table, after.Rows[table]) {
			kept[key] = true
		}
		for _, key := range v87RecordIdentities(t, table, before.Rows[table]) {
			if !kept[key] {
				t.Fatalf("v87 %s deleted the %s record %s", boundary, table, key)
			}
		}
	}
}

// v87RecordIdentities is each row of rows, as snapshotV87 read table, by its v87RecordKeys columns.
func v87RecordIdentities(t *testing.T, table string, rows json.RawMessage) []string {
	t.Helper()
	var decoded []map[string]json.RawMessage
	if err := json.Unmarshal(rows, &decoded); err != nil {
		t.Fatalf("decode the v87 %s snapshot: %v", table, err)
	}
	identities := make([]string, 0, len(decoded))
	for _, row := range decoded {
		parts := make([]string, 0, len(v87RecordKeys[table]))
		for _, column := range v87RecordKeys[table] {
			value, ok := row[column]
			if !ok {
				t.Fatalf("the v87 %s snapshot has a row with no %s", table, column)
			}
			parts = append(parts, column+"="+string(value))
		}
		identities = append(identities, strings.Join(parts, " "))
	}
	return identities
}

func assertV87DefaultRun(t *testing.T, pool *store.Pool, old earlyV87Issue) {
	t.Helper()
	var count int
	var place int
	var planVersion, entry int64
	var token, role string
	if err := pool.QueryRow(t.Context(), `select (select count(*) from plan_tasks where issue = $1 and generation = $2),
		p.position, p.plan_version, coalesce(s.entry, 0), coalesce(s.claim, ''), coalesce(s.role, '') from plan_tasks p
		left join step_starts s on s.issue = p.issue and s.generation = p.generation and s.task = p.task and s.kind = 'step'
		and s.place = p.position and s.run = 'open' where p.issue = $1 and p.generation = $2 and p.task = 'default'`, old.Issue, old.Generation).
		Scan(&count, &place, &planVersion, &entry, &token, &role); err != nil {
		t.Fatalf("v87 default-plan migration did not give %s its one default task at its saved step: %v", old.Form, err)
	}
	wantPlace := 2
	if old.Form == "legacy-reviewing" {
		wantPlace = 4
	}
	if count != 1 || planVersion != 0 || place != wantPlace || old.Form != "legacy-parent" && (entry != old.Entry || token != old.Claim || role != old.Role) {
		t.Fatalf("v87 %s default-plan step changed: count %d version %d place %d entry %d", old.Form, count, planVersion, place, entry)
	}
}

func assertV87BoundaryIssue(t *testing.T, pool *store.Pool, issue, form string) {
	t.Helper()
	want := map[string]string{"already-done": "done", "admitted": "admitted", "waiting-person": "awaiting_person"}[form]
	var phase string
	var generation, plans, starts int
	if err := pool.QueryRow(t.Context(), `select i.phase, i.generation,
		(select count(*) from issue_plans p where p.issue = i.key),
		(select count(*) from step_starts s where s.issue = i.key and s.generation = i.generation)
		from issues i where i.key = $1`, issue).Scan(&phase, &generation, &plans, &starts); err != nil ||
		want == "" || phase != want || generation != 1 || plans != 0 || starts != 0 {
		t.Fatalf("v87 %s stands at %q generation %d with %d plans and %d starts; want %q generation 1 with no plan or start: %v",
			form, phase, generation, plans, starts, want, err)
	}
}

func bootV87Candidate(t *testing.T, db earlyV87Databases, dsn, dispatchDSN string, paused bool) (*stepRecordsRig, *scratchDispatch, []obsoleteHoldsFixture) {
	t.Helper()
	root := liveCLICheckout(t)
	nats := os.Getenv(liveNATSURLEnv)
	binary := testbuild.EnvoyBinary(t, "./cmd/dispatch")
	if paused {
		root = os.Getenv("LEGION_E2E_COMPOSED_UNATTESTED_ROOT")
		binary = filepath.Join(filepath.Dir(os.Getenv("LEGION_E2E_COMPOSED_UNATTESTED_DRIVER")), "bin", "dispatch")
	}
	board := newScratchDispatch(t, root, binary, dispatchDSN, t.TempDir())
	board.natsURL, board.env = nats, sharedScratchBroker().dispatchEnv()
	t.Cleanup(func() { board.stop() })
	board.start()
	cfg := workflowConfig(t, nats)
	cfg.Project, cfg.PostgresDSN, cfg.AdmissionCap = db.project, dsn, 16
	cfg.Projects = map[string]config.Project{db.project: {}}
	proof := newLiveProofWithConfig(t, cfg, false, false)
	proof.cfg.DispatchURL = board.base
	if err := os.WriteFile(proof.cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &stepRecordsRig{liveProof: proof, dispatch: board, github: newStepRecordsGitHub(t),
		claims: map[claim.Token]*stepClaimant{}, waits: make(chan claim.Token, 16)}
	var tokens []claim.Token
	for _, old := range db.issues {
		r.issues = append(r.issues, walkIssue{key: old.Issue, number: old.Pull, retroBefore: true})
		r.github.open(old.Branch, old.Pull)
		tokens = append(tokens, claim.Token(old.Claim))
	}
	var plans []obsoleteHoldsFixture
	for _, form := range []string{"planner-blocks", "grandfathered-plan", "later-unattested"} {
		var f obsoleteHoldsFixture
		readObsoleteHoldsJSON(t, filepath.Join(composedEvidence(t), form+"-operations.json"), &f)
		validateObsoleteHoldsFixture(t, f)
		if !f.Complete || f.Project != db.project || f.Form != form {
			t.Fatalf("v87 %s is not from the same earlier project", form)
		}
		var beside, attests bool
		if err := proof.st.Pool().QueryRow(t.Context(), `select retro_beside_merge, task_attestations from run_retros where issue = $1 and generation = $2`, f.Issue, f.Generation).Scan(&beside, &attests); err != nil {
			t.Fatal(err)
		}
		if form != "planner-blocks" && attests {
			t.Fatal("v87 producer entered the new attestation rules instead of the grandfathered run")
		}
		r.issues = append(r.issues, walkIssue{key: f.Issue, number: f.Pull, retroBefore: !beside})
		r.github.open(claim.IssueBranch(f.Issue), f.Pull)
		tokens = append(tokens, f.Entry.Claim, f.Architect.Claim)
		plans = append(plans, f)
	}
	// The process each claim of the carried issues recorded while the earlier releases ran.
	keys := make([]string, 0, len(db.issues)+len(plans))
	for _, old := range db.issues {
		keys = append(keys, old.Issue)
	}
	for _, f := range plans {
		keys = append(keys, f.Issue)
	}
	earlier := map[claim.Token]string{}
	rows, err := proof.st.Pool().Query(t.Context(), `select token, locator->>'incarnation' from claims
		where issue = any($1) and locator is not null and locator->>'incarnation' <> ''`, keys)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var token, incarnation string
		if err := rows.Scan(&token, &incarnation); err != nil {
			t.Fatal(err)
		}
		earlier[claim.Token(token)] = incarnation
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	r.tune = func(_ *overrides) {
		for _, token := range tokens {
			r.rt.ScriptProbeOf(token, fake.ProbeResult{Kind: runtime.Gone})
		}
	}
	r.boot()
	if !paused {
		// The earlier releases' agent processes ended with them. This release keeps a recorded
		// process it did not launch until the runtime's own sweep (probe_interval_seconds) reports
		// it gone, which the fake runtime reports only when told: a claim left in a turn waits for
		// the turn's end, and one left launching waits for its registration. A claim this boot
		// already launched again holds a process of its own and is not told anything.
		for token, incarnation := range earlier {
			if c := r.d.claim(token); c.Locator != nil && c.Locator.Incarnation == incarnation {
				r.rt.Emit(runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone, At: time.Now()})
			}
		}
	}
	return r, board, plans
}

// verifyV87ParentWaitsOnItsOpenChild pins #11699's behaviour for the no-plan parent the earlier
// release left waiting on its open Dispatch child, a wait the release keeps (dispatch://INFRA-3320
// R9, workflow's awaiting_children.go): while `dispatch read` shows the child open, the parent
// stands in awaiting_children, its wait on the child holding the start of implementing. The
// person then closes the child with the command line client, and the parent returns to
// implementing, where its implementer claim continues: the same claim, in the session it held
// while the parent waited, neither failed nor retired, which the walk that follows resumes
// (verifyV87Continuation). It counts no launch of the parent's claims either way: whether the
// boot launches again a claim whose earlier process ended is main's behaviour, not the wait's.
func verifyV87ParentWaitsOnItsOpenChild(t *testing.T, r *stepRecordsRig, board *scratchDispatch, db earlyV87Databases) {
	t.Helper()
	for _, old := range db.issues {
		if old.Form != "legacy-parent" {
			continue
		}
		// The person reads and closes the child with the command line client, which sends
		// Dispatch's own routes, as a person's shell does (v87PersonShell).
		person, child := v87PersonShell(t, board), db.settled["open-child"]
		if child == "" || v87CLIStatus(t, person, child) == "done" {
			t.Fatal("v87 legacy parent check requires the seed's still-open child")
		}
		r.waitPhaseOf(old.Issue, phase.AwaitingChildren)
		var start string
		var children []string
		if err := r.st.Pool().QueryRow(t.Context(), `select coalesce(children_wait_start, ''), coalesce(children_wait_children, '{}')
			from issues where key = $1`, old.Issue).Scan(&start, &children); err != nil ||
			start != string(phase.Implementing) || !slices.Contains(children, child) {
			t.Fatalf("v87 legacy parent %s waits holding the start of %q on children %v, want the start of implementing on its open child %s: %v",
				old.Issue, start, children, child, err)
		}
		implementer := claim.Token(old.Claim)
		waiting := r.d.claim(implementer)
		if waiting.Issue != old.Issue || waiting.Role != claim.RoleImplementer || old.Session != "" && waiting.Session != old.Session {
			t.Fatalf("v87 legacy parent's claim %s reads issue %s, role %s and session %q while the parent waits, want %s's implementer in session %q",
				implementer, waiting.Issue, waiting.Role, waiting.Session, old.Issue, old.Session)
		}
		if v87CLIStatus(t, person, child) == "done" {
			t.Fatalf("v87 legacy parent's child %s closed while the parent's wait was read, so the read shows nothing about the open child", child)
		}
		out, code := person.bun(nil, dispatchCLI(liveCLICheckout(t)), "issue-update", "--issue", child, "--status", "done",
			"--reason", "The input the parent waited on is collected.")
		if code != 0 || v87CLIStatus(t, person, child) != "done" {
			t.Fatalf("`dispatch issue-update --issue %s --status done` exited %d and did not close the child: %s%s", child, code, out.stdout, out.stderr)
		}
		r.waitPhaseOf(old.Issue, phase.Implementing)
		continuing := r.d.claim(implementer)
		if continuing.Issue != old.Issue || continuing.Role != claim.RoleImplementer || continuing.Session != waiting.Session ||
			continuing.State == string(supervise.StateFailed) || continuing.State == string(supervise.StateRetired) {
			t.Fatalf("v87 legacy parent's claim %s reads issue %s, role %s, session %q and state %s after the return to implementing, want %s's implementer still in session %q, neither failed nor retired",
				implementer, continuing.Issue, continuing.Role, continuing.Session, continuing.State, old.Issue, waiting.Session)
		}
		composedCapture(t, "v87-child-close-cli.json", map[string]any{"child": child, "exit": code, "stdout": string(out.stdout),
			"parent": old.Issue, "wait_start": start, "implementer": string(implementer), "session": waiting.Session})
		return
	}
	t.Fatal("v87 project contains no observed no-plan parent")
}

func verifyV87Continuation(t *testing.T, r *stepRecordsRig, old earlyV87Issue) {
	t.Helper()
	role := claim.Role(old.Role)
	f := obsoleteHoldsEntry{Claim: claim.Token(old.Claim), Role: role, Session: old.Session, Entry: old.Entry}
	c := r.workerForObsoleteHoldsClaim(f)
	if old.Form == "legacy-reviewing" {
		r.waitPhase(phase.Reviewing)
		c.take()
		reviewMark := r.reviews
		r.publishReview(r.number, "APPROVED")
		r.waitProcessed(r.cfg.Project + "-review-" + strconv.Itoa(r.number) + "-" + strconv.Itoa(reviewMark+1))
		status, answer := r.complete(c, api.HandoffCompleteRequest{Summary: "Reviewed the carried work", Commit: old.Head,
			Report: handoffReport(old.Issue, c.session, "review")})
		if os.Getenv("LEGION_E2E_COMPOSED_HOLDS_CONTROL") == "v87-missing-review-entry" {
			if status == http.StatusConflict && (strings.Contains(answer, "HANDOFF_STALE_ENTRY") || strings.Contains(answer, "HANDOFF_NOT_CURRENT_PHASE") || strings.Contains(answer, "HANDOFF_NO_RUN")) &&
				r.d.state().Issues[old.Issue].Phase == phase.Reviewing {
				t.Fatalf("v87 missing review entry refused the earlier session's actual report: HTTP %d %s", status, answer)
			}
			t.Fatalf("v87 missing-entry plant did not produce an entry-specific report refusal, HTTP %d %s", status, answer)
		}
		if status != http.StatusOK {
			t.Fatalf("v87 earlier reviewer's report of its saved entry returned HTTP %d: %s", status, answer)
		}
		c.endTurn()
		r.waitPhase(phase.Accepting)
	} else {
		r.waitPhase(phase.Implementing)
		r.implement()
		resumeV87Claim(t, r, old.Issue, claim.RoleTester)
		r.test()
		resumeV87Claim(t, r, old.Issue, claim.RoleReviewer)
		r.review("APPROVED", phase.Accepting)
	}
	resumeV87Claim(t, r, old.Issue, claim.RoleArchitect)
	r.accept()
	// The retro is the implementer's, which an issue carried in reviewing has not registered yet.
	resumeV87Claim(t, r, old.Issue, claim.RoleImplementer)
	r.retro()
	r.merge()
	r.waitPhase(phase.Done)
	// A parent's continuing claim is counted nowhere (verifyV87ParentWaitsOnItsOpenChild).
	if old.Form != "legacy-parent" {
		if got := len(launchesSince(r.rt, f.Claim, 0)); got != 1 {
			t.Fatalf("v87 %s launched its continuing %s claim %d times, want once", old.Form, role, got)
		}
	}
	var generation int64
	if err := r.st.Pool().QueryRow(t.Context(), `select generation from issues where key = $1`, old.Issue).Scan(&generation); err != nil ||
		generation != old.Generation {
		t.Fatalf("v87 %s reached done at generation %d, want its stored generation %d: %v", old.Form, generation, old.Generation, err)
	}
}

// v87PersonShell is the person's own `dispatch` shell on board: a personal token Dispatch minted
// for the person the harness acts as there (`smoke`, dispatchCall), with the person scope, so the
// command line client acts as that person through Dispatch's own routes.
func v87PersonShell(t *testing.T, board *scratchDispatch) cliShell {
	t.Helper()
	minter := &personHandoverRig{t: t, baseURL: board.base, scratch: board}
	return cliShell{t: t, dir: t.TempDir(), session: "v87-person", base: board.base,
		token: minter.mintPersonalToken("v87-person", "person")}
}

// v87CLIStatus is key's status as `dispatch read --issue` prints it on its Status line.
func v87CLIStatus(t *testing.T, shell cliShell, key string) string {
	t.Helper()
	out, code := shell.bun(nil, dispatchCLI(liveCLICheckout(t)), "read", "--issue", key)
	if code != 0 {
		t.Fatalf("`dispatch read --issue %s` exited %d: %s%s", key, code, out.stdout, out.stderr)
	}
	for _, line := range strings.Split(string(out.stdout), "\n") {
		if status, ok := strings.CutPrefix(line, "Status: "); ok {
			return strings.TrimSpace(status)
		}
	}
	t.Fatalf("`dispatch read --issue %s` printed no Status line: %s", key, out.stdout)
	return ""
}

// resumeV87Claim registers role's claim on issue, the walk's issue, where this release resumed a
// session an earlier release recorded: in the session the launch's Resume spec names
// (runtime.SpawnSpec.ResumeSessionID), as the resumed session's own process does, since a respawn
// in another session is refused (`Worker respawn must resume the same agent session`). A claim the
// walk already holds, or one this release spawned afresh, is left to the walk's next step, which
// registers a session of its own (workerOf).
func resumeV87Claim(t *testing.T, r *stepRecordsRig, issue string, role claim.Role) {
	t.Helper()
	token := r.tokenOf(issue, role)
	if _, ok := r.claims[token]; ok {
		return
	}
	r.awaitLaunch(token)
	if session := lastLaunch(t, r.rt, token).ResumeSessionID; session != "" {
		r.workerForObsoleteHoldsClaim(obsoleteHoldsEntry{Claim: token, Role: role, Session: session})
	}
}

func assertV87Pause(t *testing.T, pool *store.Pool, rig *stepRecordsRig, db earlyV87Databases, boot string) {
	t.Helper()
	var active int64
	var session string
	if err := pool.QueryRow(t.Context(), `select id, by_session from project_pauses
		where project = $1 and ended_at is null and by_kind = 'controller'`, db.project).Scan(&active, &session); err != nil ||
		active != db.pause || session != db.pauseSession {
		t.Fatalf("v87 %s did not keep the earlier controller's pause %d: %v", boot, db.pause, err)
	}
	for _, call := range rig.rt.Calls() {
		if call.Spec.Issue != "" && (call.Method == "Spawn" || call.Method == "Resume") {
			t.Fatalf("v87 %s launched %s during the stored project pause", boot, call.Spec.Claim)
		}
	}
}

func v87SchemaArtifact(t *testing.T, name string, value []string) {
	t.Helper()
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(composedEvidence(t), name)
	if err := os.WriteFile(file, append(body, '\n'), 0o644); err != nil {
		t.Fatalf("write v87 schema artifact: %v", err)
	}
}

// v87Launches is each Spawn and Resume one boot's fake runtime took, in order.
func v87Launches(rt interface{ Calls() []fake.Call }) []map[string]string {
	launches := []map[string]string{}
	for _, call := range rt.Calls() {
		if call.Method == "Spawn" || call.Method == "Resume" {
			launches = append(launches, map[string]string{"method": call.Method, "claim": string(call.Spec.Claim), "issue": call.Spec.Issue})
		}
	}
	return launches
}
