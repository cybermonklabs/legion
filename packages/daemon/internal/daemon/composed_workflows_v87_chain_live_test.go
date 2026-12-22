//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type earlyV87Databases struct {
	daemon, dispatch             string
	pausedDaemon, pausedDispatch string
	project                      string
	issues                       []earlyV87Issue
	settled                      map[string]string
	pause                        int64
	pauseSession                 string
}

type earlyV87Issue struct {
	Form       string `json:"form"`
	Issue      string `json:"issue"`
	Phase      string `json:"phase"`
	Role       string `json:"role"`
	Claim      string `json:"claim"`
	Generation int64  `json:"generation"`
	Entry      int64  `json:"entry"`
	Session    string `json:"session"`
	Pull       int    `json:"pull"`
	Head       string `json:"head"`
	Branch     string `json:"branch"`
}

type earlyV87Seal struct {
	Writer       string            `json:"writer"`
	Project      string            `json:"project"`
	Settled      map[string]string `json:"settled"`
	Pause        int64             `json:"pause"`
	PauseSession string            `json:"pause_session"`
	Complete     bool              `json:"complete"`
}

func TestComposedWorkflowsCaptureEarlyInFlight(t *testing.T) {
	// Not parallel: the fixture owns the one project's databases and the broker.
	if os.Getenv("LEGION_E2E_COMPOSED_CAPTURE_EARLY") != "1" {
		t.Skip("scripts/e2e/composed-workflows.sh --capture-early names the archived writer executables")
	}
	captured := captureV87Early(t)
	daemon := cloneV87Database(t, captured.daemon, "legion_v87_planned_child")
	dispatch := cloneV87Database(t, captured.dispatch, "dispatch_v87_planned_child")
	v87Archive(t, "UNATTESTED", "TestComposedWorkflowsCaptureV87Plan", daemon, dispatch, "planned-child", "", "planned-child-writer.log")
	composedDump(t, "planned-child-daemon.dump", daemon)
	composedDump(t, "planned-child-dispatch.dump", dispatch)
}

func captureV87Early(t *testing.T) earlyV87Databases {
	t.Helper()
	// The archived stages keep what must not reach the evidence (the controller's secret) here.
	t.Setenv("LEGION_E2E_COMPOSED_EARLY_PRIVATE", t.TempDir())
	dir := composedEvidence(t)
	out := earlyV87Databases{
		daemon:   testdb.Database(t, "legion_v87_early"),
		dispatch: testdb.PlainDatabase(t, "dispatch_v87_early"),
	}
	v87Archive(t, "PREPLAN", "TestComposedWorkflowsCapturePrePlan", out.daemon, out.dispatch, "", "", "v87-01-preplan.log")
	var pre struct {
		Writer   string          `json:"writer"`
		Project  string          `json:"project"`
		Issues   []earlyV87Issue `json:"issues"`
		Complete bool            `json:"complete"`
	}
	readV87Receipt(t, filepath.Join(dir, "v87-preplan-writer.json"), &pre)
	if !pre.Complete || pre.Writer != "0031d91331fc7f175b75e08c1b4aee00248d3620" || pre.Project == "" || len(pre.Issues) != 4 {
		t.Fatal("early fixture did not observe all four live histories from v23.12.0")
	}
	out.project, out.issues = pre.Project, pre.Issues
	v87Archive(t, "PLANNER", "TestComposedWorkflowsCaptureV87Plan", out.daemon, out.dispatch, "planner-blocks", "", "v87-02-planner.log")
	v87Archive(t, "UNATTESTED", "TestComposedWorkflowsCaptureV87Plan", out.daemon, out.dispatch, "grandfathered-plan", "", "v87-03-grandfathered.log")
	v87Archive(t, "UNATTESTED", "TestComposedWorkflowsCaptureV87Plan", out.daemon, out.dispatch, "later-unattested", "", "v87-04-later-version.log")
	v87Archive(t, "UNATTESTED", "TestComposedWorkflowsSealV87", out.daemon, out.dispatch, "", "unpaused", "v87-05-unpaused.log")
	var unpaused earlyV87Seal
	readV87Receipt(t, filepath.Join(dir, "v87-early-unpaused.json"), &unpaused)
	if !unpaused.Complete || unpaused.Writer != "7a5969af083f634b7d189a758c6760cabd0dbead" || unpaused.Project != out.project || unpaused.Pause != 0 || len(unpaused.Settled) != 4 {
		t.Fatal("v28.13.1 did not seal the same project and all four named boundaries")
	}
	out.settled = unpaused.Settled
	claims := assertV87EarlyRows(t, out)
	out.pausedDaemon = cloneV87Database(t, out.daemon, "legion_v87_early_paused")
	out.pausedDispatch = cloneV87Database(t, out.dispatch, "dispatch_v87_early_paused")
	v87Archive(t, "UNATTESTED", "TestComposedWorkflowsSealV87", out.pausedDaemon, out.pausedDispatch, "", "paused", "v87-06-paused.log")
	var paused earlyV87Seal
	readV87Receipt(t, filepath.Join(dir, "v87-early-paused.json"), &paused)
	if !paused.Complete || paused.Writer != unpaused.Writer || paused.Project != out.project || paused.Pause <= 0 || paused.PauseSession == "" {
		t.Fatal("the earlier controller did not pause the copy of the sealed v87 project")
	}
	out.pause, out.pauseSession = paused.Pause, paused.PauseSession
	composedCapture(t, "v87-early-capture.json", map[string]any{
		"project": out.project, "issues": out.issues, "claims": claims, "settled": out.settled, "paused": paused, "complete": true,
	})
	return out
}

func readV87Receipt(t *testing.T, path string, out any) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read required v87 writer receipt %s: %v", filepath.Base(path), err)
	}
	if err := json.Unmarshal(body, out); err != nil {
		t.Fatalf("decode v87 writer receipt %s: %v", filepath.Base(path), err)
	}
}

func v87Archive(t *testing.T, role, test, daemonDSN, dispatchDSN, form, seal, log string) {
	t.Helper()
	prefix := "LEGION_E2E_COMPOSED_" + role
	driver, root := os.Getenv(prefix+"_DRIVER"), os.Getenv(prefix+"_ROOT")
	if !filepath.IsAbs(driver) || !filepath.IsAbs(root) {
		t.Fatalf("early writer needs the exact %s archive and executable", role)
	}
	args := []string{"-test.run", "^" + test + "$", "-test.count=1", "-test.v"}
	if test == "TestComposedWorkflowsSealV87" {
		// A direct test binary has no default Go test timeout. Let this child print its own
		// blocked stack before the outer coordinator can kill it and lose that evidence.
		args = append(args, "-test.timeout=2m")
	}
	cmd := exec.CommandContext(testwait.Context(t), driver, args...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), testbuild.RootEnv+"="+root, testbuild.PrebuiltEnv+"="+filepath.Join(filepath.Dir(driver), "bin"),
		"LEGION_E2E_COMPOSED_TRANSFER_DAEMON="+daemonDSN, "LEGION_E2E_COMPOSED_TRANSFER_DISPATCH="+dispatchDSN,
		"LEGION_E2E_COMPOSED_FORMS="+form, "LEGION_E2E_COMPOSED_EARLY_SEAL="+seal, "LEGION_E2E_COMPOSED_EARLY_CHAIN=1")
	out, err := cmd.CombinedOutput()
	composedCapture(t, log, string(out), daemonDSN, "<fixture daemon DSN>", dispatchDSN, "<fixture Dispatch DSN>")
	if err != nil || !strings.Contains(string(out), "--- PASS: "+test+" (") {
		t.Fatalf("early writer %s did not pass %s: %v; see %s", role, test, err, log)
	}
}

func assertV87EarlyRows(t *testing.T, out earlyV87Databases) []json.RawMessage {
	t.Helper()
	conn, err := connectV87Database(t, out.daemon, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	ctx := t.Context()
	for _, previous := range out.issues {
		var phase, session string
		var generation, entry int64
		var planCount int
		if err := conn.QueryRow(ctx, `select i.phase, i.generation, x.entry, c.session,
			(select count(*) from issue_plans where issue = i.key)
			from issues i join phases x on x.issue = i.key and x.role = $2 join claims c on c.token = $3
			where i.key = $1`, previous.Issue, previous.Role, previous.Claim).Scan(&phase, &generation, &entry, &session, &planCount); err != nil {
			t.Fatalf("read stopped no-plan input %s: %v", previous.Form, err)
		}
		wantPhase := previous.Phase
		if previous.Form == "legacy-parent" {
			wantPhase = "awaiting_children"
		}
		if phase != wantPhase || generation != previous.Generation || session != previous.Session || entry != previous.Entry || planCount != 0 {
			t.Fatalf("v28.13.1 changed the no-plan identity of %s (phase %q, generation %d, entry %d, plans %d)", previous.Form, phase, generation, entry, planCount)
		}
	}
	var claims []json.RawMessage
	if err := conn.QueryRow(ctx, `select coalesce(jsonb_agg(jsonb_build_object('token', token, 'state', state, 'session', session,
		'generation', generation, 'role', role, 'tree', tree, 'issue', issue) order by token), '[]'::jsonb)
		from claims where lower(project) = lower($1)`, out.project).Scan(&claims); err != nil {
		t.Fatal(err)
	}
	states := map[string]bool{}
	for _, raw := range claims {
		var c struct{ State string }
		if err := json.Unmarshal(raw, &c); err != nil || c.State == "" {
			t.Fatal("older claim census contains a record without its state")
		}
		states[c.State] = true
	}
	for _, state := range []string{"queued", "launch_uncertain", "launching", "shim_connected", "registered", "ready", "working", "idle", "suspended", "failed", "retired"} {
		if !states[state] {
			t.Fatalf("earlier writer missed claim state %s", state)
		}
	}
	return claims
}

func connectV87Database(t *testing.T, source, database string) (*pgx.Conn, error) {
	t.Helper()
	if database == "" {
		cfg, err := pgconn.ParseConfig(source)
		if err != nil {
			return nil, err
		}
		database = cfg.Database
	}
	dsn, err := testdb.DatabaseURL(source, database)
	if err != nil {
		return nil, err
	}
	return pgx.Connect(t.Context(), dsn)
}

func cloneV87Database(t *testing.T, source, prefix string) string {
	t.Helper()
	cfg, err := pgconn.ParseConfig(source)
	if err != nil || cfg.Database == "" {
		t.Fatal("the stopped writer did not supply a named isolated database to copy")
	}
	name, err := testdb.RandomName(prefix)
	if err != nil {
		t.Fatal(err)
	}
	dsn, err := testdb.DatabaseURL(source, name)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := connectV87Database(t, source, "postgres")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()+" TEMPLATE "+pgx.Identifier{cfg.Database}.Sanitize()+" STRATEGY FILE_COPY"); err != nil {
		_ = admin.Close(context.Background())
		t.Fatalf("copy the stopped earlier database: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := testwait.TeardownContext(t)
		defer cancel()
		defer func() { _ = admin.Close(context.Background()) }()
		if err := testdb.Drop(ctx, admin, name); err != nil {
			t.Errorf("drop the job's isolated v87 database copy: %v", err)
		}
	})
	if _, err := admin.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		t.Fatal(err)
	}
	return dsn
}
