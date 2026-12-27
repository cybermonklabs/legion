//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type v87Claim struct {
	Token, State, Session, Role, Issue string
	Generation                         uint64
	Over                               string `json:",omitempty"`
}

type v87Snapshot struct {
	Rows             map[string]json.RawMessage
	Claims           []v87Claim
	Versions         []int
	claimIssueStatus map[string]string
}

const v87RealAgentNotRun = "real-agent step not run"

var v87RealAgentInputs = []string{"LEGION_E2E_COMPOSED_REAL_AGENT_GATEWAY_URL", "LEGION_E2E_COMPOSED_REAL_AGENT_KEY_FILE",
	"LEGION_E2E_COMPOSED_REAL_AGENT_DISPATCH_URL"}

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
	wantClaims := v87ClaimsAfterMigration(before, out)
	if !slices.Equal(wantClaims, out.Claims) {
		for _, want := range wantClaims {
			i := slices.IndexFunc(out.Claims, func(got v87Claim) bool { return got.Token == want.Token })
			if i < 0 {
				t.Fatalf("v87 migration lost the earlier claim %s before boot", want.Token)
			}
			if got := out.Claims[i]; got != want {
				t.Fatalf("v87 migration changed claim %s before boot: got %+v, want %+v", want.Token, got, want)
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

func v87ClaimsAfterMigration(before, after v87Snapshot) []v87Claim {
	applied := func(version int) bool {
		return slices.Contains(after.Versions, version) && !slices.Contains(before.Versions, version)
	}
	suspensionRemoved := applied(20261225235301)
	claimsOver := applied(20261225235304)
	want := slices.Clone(before.Claims)
	for i := range want {
		c := &want[i]
		if suspensionRemoved && c.State == "suspended" {
			c.State = "queued"
		}
		if !claimsOver {
			continue
		}
		switch c.State {
		case "retired":
			c.State = "queued"
		case "launch_uncertain":
			c.State = "launching"
		}
		status := after.claimIssueStatus[c.Issue]
		c.Over = strconv.FormatBool(c.State == "queued" && (status == "done" || status == "triage" || status == "icebox"))
	}
	return want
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
	if err := tx.QueryRow(ctx, `select coalesce(jsonb_agg(jsonb_build_object('token', c.token, 'state', c.state, 'session', c.session,
		'role', c.role, 'issue', c.issue, 'generation', c.generation, 'over', to_jsonb(c)->>'over') order by c.token), '[]'),
		(select array_agg(version order by applied_at desc, version desc) from schema_version),
		coalesce(jsonb_object_agg(i.key, i.status) filter (where i.key is not null), '{}')
		from claims c left join issues i on i.key = c.issue where lower(c.project) = lower($1)`,
		project).Scan(&raw, &s.Versions, &s.claimIssueStatus); err != nil {
		t.Fatalf("read v87 claims, their issue statuses, and schema versions: %v", err)
	}
	if err := json.Unmarshal(raw, &s.Claims); err != nil || len(s.Claims) == 0 || len(s.Versions) == 0 {
		t.Fatal("v87 snapshot did not enumerate claims and the recorded migrations")
	}
	return s
}

var v87RecordKeys = map[string][]string{
	"issues": {"key"}, "claims": {"token"}, "project_pauses": {"id"},
	"issue_plans": {"issue", "generation", "version"}, "plan_tasks": {"issue", "generation", "task"},
	"step_starts": {"issue"}, "phases": {"issue", "role"},
	"task_attestations": {"issue", "generation", "task", "attester", "position"}, "defects": {"id"},
	"check_states": {"issue", "repo", "head", "check_id"}, "check_state_sets": {"issue", "repo", "head"},
	"close_reads": {"issue"}, "close_comments": {"key"}, "production_checks": {"issue", "opened_at"},
}

var v87EvidenceTables = []string{"check_state_sets", "check_states", "close_comments", "close_reads", "defects", "production_checks", "task_attestations"}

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
	if err := pool.QueryRow(t.Context(), `select (select count(*) from retained_tasks where issue = $1 and generation = $2),
		p.position, p.plan_version, coalesce(s.entry, 0), coalesce(s.claim, ''), coalesce(s.role, '') from retained_tasks p
		left join retained_runs s on s.issue = p.issue and s.generation = p.generation and s.task = p.task and s.kind = 'step'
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

func verifyV87ParentWaitsOnItsOpenChild(t *testing.T, r *stepRecordsRig, board *scratchDispatch, db earlyV87Databases) {
	t.Helper()
	for _, old := range db.issues {
		if old.Form != "legacy-parent" {
			continue
		}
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
			continuing.State == string(api.ClaimWordOf(supervise.StateFailed)) {
			t.Fatalf("v87 legacy parent's claim %s reads issue %s, role %s, session %q and state %s after the return to implementing, want %s's implementer still in session %q, not failed",
				implementer, continuing.Issue, continuing.Role, continuing.Session, continuing.State, old.Issue, waiting.Session)
		}
		composedCapture(t, "v87-child-close-cli.json", map[string]any{"child": child, "exit": code, "stdout": string(out.stdout),
			"parent": old.Issue, "wait_start": start, "implementer": string(implementer), "session": waiting.Session})
		return
	}
	t.Fatal("v87 project contains no observed no-plan parent")
}

func v87PersonShell(t *testing.T, board *scratchDispatch) cliShell {
	t.Helper()
	minter := &personHandoverRig{t: t, baseURL: board.base, scratch: board}
	return cliShell{t: t, dir: t.TempDir(), session: "v87-person", base: board.base,
		token: minter.mintPersonalToken("v87-person", "person")}
}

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

func v87Launches(rt interface{ Calls() []fake.Call }) []map[string]string {
	launches := []map[string]string{}
	for _, call := range rt.Calls() {
		if call.Method == "Spawn" || call.Method == "Resume" {
			launches = append(launches, map[string]string{"method": call.Method, "claim": string(call.Spec.Claim), "issue": call.Spec.Issue})
		}
	}
	return launches
}

var obsoleteHoldsLoadedRevision string

type obsoleteHoldsEntry struct {
	Task            string      `json:"task"`
	Kind            string      `json:"kind"`
	Place           int         `json:"place"`
	Role            claim.Role  `json:"role"`
	Claim           claim.Token `json:"claim"`
	Entry           int64       `json:"entry"`
	Starts          int64       `json:"starts"`
	Branch          string      `json:"branch"`
	EntryTaskSHA256 string      `json:"entry_task_sha256"`
	Session         string      `json:"session"`
	Launch          uint64      `json:"launch"`
	ClaimState      string      `json:"claim_state"`
}

func (r *stepRecordsRig) workerForObsoleteHoldsClaim(e obsoleteHoldsEntry) *stepClaimant {
	t := r.t
	t.Helper()
	r.awaitLaunch(e.Claim)
	launch := lastLaunch(t, r.rt, e.Claim)
	if launch.ResumeSessionFile != sessionFile(e.Session) {
		t.Fatalf("obsolete-holds launch for %s did not resume its original session", e.Claim)
	}
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	c := &stepClaimant{r: r, token: e.Claim, tree: launch.Tree, issue: r.key, role: e.Role,
		session: e.Session, model: launch.Model, setModel: launch.Model, bootToken: launch.BootToken,
		sh: dialCountingShim(t, address, launch.BootToken), prompts: make(chan shimwire.Prompt, 8)}
	c.secret = c.register(launch.BootToken)
	sh, d := c.sh, r.d
	sh.serve(func() { c.serve(sh, d) })
	c.ready(launch.Generation)
	r.claims[e.Claim] = c
	return c
}
