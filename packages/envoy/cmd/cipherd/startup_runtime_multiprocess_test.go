//go:build multiprocess

package main

//ci:builds packages/envoy ./cmd/cipherd GOWORK=off startupReplacementBroker builds the accepted-replacement fixture and its control from each head/control source with a test-only SQL overlay

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/store/advisory"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// startupListenBound is how long a serving start may take to listen, refuse or show a lock wait.
// A head broker listens or refuses within seconds; a start that does neither within the bound is
// an observation of its own, never a pass.
const startupListenBound = 90 * time.Second

// The agent-tier secret every startup row's broker serves to the fixture's launcher service, so
// its pod is granted it without a person and releases its value.
const (
	auditStartupSecret      = "STARTUP_KEY"
	auditStartupSecretValue = "startup-value"
)

// TestAuditRuntimeStartup is c-process-startup's real-process driver. Its parent runs
// audit-check.sh startup; each child drives the supplied head or control broker (AUDIT_BROKER), and,
// when given, the unmodified broker extracted from the rollback image (AUDIT_PREVIOUS_BROKER), on
// databases of their own, and writes one evidence row per case:
//
//   - serve-runs-no-ddl: head's explicit migrate prepares the database, an administrator's
//     ddl_command_start recorder, calibrated by one no-op DDL statement, counts the marked serving
//     session's DDL attempts, and head answers health and an authenticated request and release;
//   - serve-takes-no-migration-lock: head serves while another backend holds the migration key in
//     a transaction, and separately the explicit runner's session class;
//   - serve-version-gate: head refuses an absent or empty version table, a missing newest id, an
//     interior hole, an incompatible identity or applied text, and pending before incompatible
//     rows, before listening and without writing a version row; it serves on additional versions
//     and a nameless row without writing them, and an accepted-replacement child build serves
//     where the same build without its declaration refuses;
//   - previous-release-compat: the BASELINE_SHA broker serves the head-expanded schema
//     (previousReleaseOnExpandedSchema);
//   - rollback-image-compat: the rollback image's broker serves head's migrated schema, its own
//     boot DDL permitted outside head's assertion; with no such broker it is UNKNOWN.
func TestAuditRuntimeStartup(t *testing.T) {
	t.Parallel()
	if !auditChild() {
		runAuditScenario(t, "startup")
		return
	}
	in := childInputs(t)
	e := openAuditEvidence(t, in)
	selected := runtimeProperties(t, "serve-runs-no-ddl", "serve-takes-no-migration-lock", "serve-version-gate", "previous-release-compat", "rollback-image-compat")
	module := filepath.Join(in.source, "packages/envoy")
	recordRuntimeTarget(t, e, in.broker, module)
	if selected["serve-runs-no-ddl"] {
		startupCase(t, e, "serve-runs-no-ddl", "head-serving-interval",
			"after head's explicit migrate, head answers health and an authenticated request and release while the calibrated ddl_command_start recorder counts no DDL attempt of its marked serving session",
			func(t *testing.T) (auditStatus, any) { return startupNoDDL(t, in.broker) })
	}
	if selected["serve-takes-no-migration-lock"] {
		for _, class := range []string{"migrate", "migration-runner"} {
			startupCase(t, e, "serve-takes-no-migration-lock", class+"-held",
				"while another backend holds the "+class+" class, head listens and answers health and an authenticated request and release, no backend of head waits on the holder, and the holder still holds the class",
				func(t *testing.T) (auditStatus, any) { return startupLockFree(t, in.broker, class) })
		}
	}
	if selected["serve-version-gate"] {
		startupVersionGate(t, e, in.broker, module)
	}
	if selected["previous-release-compat"] {
		startupCase(t, e, "previous-release-compat", "baseline-on-expanded-schema",
			"the BASELINE_SHA broker, after initializing and writing its own schema, serves the head-expanded schema: its retained routes answer and its pre-0013 rows keep their stored lifetimes",
			func(t *testing.T) (auditStatus, any) {
				builds := releaseBuilds(t)
				builds.Head.Broker = in.broker
				run := previousReleaseOnExpandedSchema(t, builds)
				if run.Routes.ok() && run.Legacy.ok() {
					return auditPass, run
				}
				return auditFail, run
			})
	}
	if selected["rollback-image-compat"] {
		const expected = "the unmodified broker extracted from the rollback image starts on head's explicitly migrated schema, its own boot DDL permitted, and answers health and an authenticated request and release"
		if in.previous == "" {
			e.unknown("rollback-image-compat", "rollback-image-on-head-schema", expected, "the startup audit was given no --previous-broker, so no broker extracted from the rollback image ran")
		} else {
			startupCase(t, e, "rollback-image-compat", "rollback-image-on-head-schema", expected,
				func(t *testing.T) (auditStatus, any) { return startupRollback(t, in.broker, in.previous) })
		}
	}
	e.record("", "scenario-complete", auditPass, "every requested startup observation finished", "complete")
}

// startupCase runs one case of property in a subtest of its own and records what observe judged.
// A case whose setup or helper stopped its subtest before observe answered is UNKNOWN, never a
// pass or a caught control, and so is a case observe could not judge.
func startupCase(t *testing.T, e *auditEvidence, property auditProperty, caseName, expected string, observe func(t *testing.T) (auditStatus, any)) {
	t.Helper()
	status, observed, done := auditUnknown, any(nil), false
	t.Run(caseName, func(t *testing.T) {
		status, observed = observe(t)
		done = true
	})
	switch {
	case !done:
		e.unknown(property, caseName, expected, "the case stopped before its observation completed; its subtest's output says why")
	case status == auditUnknown:
		e.unknown(property, caseName, expected, fieldsOf(map[string]any{"observed": observed}))
	default:
		e.judge(property, caseName, status == auditPass, expected, observed)
	}
}

// worstStatus is the case's status of two observations: any unjudged part leaves it UNKNOWN,
// else any failed part fails it.
func worstStatus(a, b auditStatus) auditStatus {
	switch {
	case a == auditUnknown || b == auditUnknown:
		return auditUnknown
	case a == auditFail || b == auditFail:
		return auditFail
	}
	return auditPass
}

// migratedStartupDatabase is a database of the row's own on which binary's explicit migrate
// command has completed; a failed migrate is the row's setup failure.
func migratedStartupDatabase(t *testing.T, binary string) string {
	t.Helper()
	dsn := storetest.DatabaseURL(t)
	migrateServingDatabase(t, binary, dsn)
	return dsn
}

// startupMigrations is the tested source's embedded migration inventory, in embedded order.
func startupMigrations(t *testing.T, module string) []pgmigrate.Migration {
	t.Helper()
	set, err := pgmigrate.LoadBuilt(os.DirFS(filepath.Join(module, "internal", "cipher", "store")), "migrations")
	if err != nil || len(set) < 4 {
		t.Fatalf("load the tested source's embedded migrations: %d files, %v", len(set), err)
	}
	return set
}

// startupFixture is an approval fixture whose memory store holds the agent-tier secret its
// launcher service's pods are granted without a person.
func startupFixture(t *testing.T) approvalFixture {
	t.Helper()
	f := newApprovalFixture(t)
	secrets := `{"secrets":[{"name":"` + testSecretsPrefix + `startup-key","tags":{"owner":"` + approvalLauncherService + `","tier":"agent"},"value":"` + auditStartupSecretValue + `"}]}`
	if err := os.WriteFile(f.secrets, []byte(secrets), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

// startTarget starts binary's real serving process on dsn, the caller's prepared, deliberately
// broken or empty database, and returns before it listens, so the caller observes a refusal, a
// lock wait or a listener within its own bound. It never migrates or repairs the database.
func startTarget(t *testing.T, f approvalFixture, binary, dsn string) *brokerProcess {
	t.Helper()
	return startBroker(t, brokerOptions{Binary: binary, NoWaitForListening: true, Env: append(f.baseEnv(dsn, "http://127.0.0.1:0"), f.signInEnv()...)})
}

// withApplicationName is dsn with application_name set to name, the marker a database-side
// observation selects the target's own sessions by.
func withApplicationName(t *testing.T, dsn, name string) string {
	t.Helper()
	marked, err := url.Parse(dsn)
	if err != nil {
		// url.Parse's error can quote the URL's password, so none of it is printed.
		t.Fatal("the test database URL does not parse")
	}
	query := marked.Query()
	query.Set("application_name", name)
	marked.RawQuery = query.Encode()
	return marked.String()
}

// startupStart is what one serving start did within its bound: listened, or exited before it
// listened with its exit code and the errors of its fatal lines, or neither.
type startupStart struct {
	Listened bool     `json:"listened"`
	Exited   bool     `json:"exited_before_listening"`
	ExitCode int      `json:"exit_code,omitempty"`
	Fatal    []string `json:"fatal_errors,omitempty"`
}

func (s startupStart) fatalText() string { return strings.Join(s.Fatal, "\n") }

// schemaRefusal is whether the start's fatal error is about its migrations, the gate's own
// refusal, rather than an unrelated startup failure.
func (s startupStart) schemaRefusal() bool {
	return s.Exited && s.ExitCode != 0 && strings.Contains(s.fatalText(), "migration")
}

func awaitStart(t *testing.T, p *brokerProcess, bound time.Duration) startupStart {
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), bound)
	defer cancel()
	var got startupStart
	got.Listened = listenedWithin(ctx, p)
	if !got.Listened {
		select {
		case <-p.Exited:
			got.Exited, got.ExitCode = true, p.Cmd.ProcessState.ExitCode()
		default:
		}
	}
	for _, record := range recordsWith(p.Log(), "broker: fatal", nil) {
		if text, ok := record["error"].(string); ok {
			got.Fatal = append(got.Fatal, text)
		}
	}
	return got
}

// startupRoutes is one look at a serving broker's real routes: health, then a launcher's token
// login, its enrollment of a pod, that pod's request for the agent-tier secret, which must be
// granted, and the release of the grant's value. The steps stop at a failure; each is a status and
// a failure kind, never a body, token or credential.
type startupRoutes struct {
	Health    int        `json:"health"`
	Login     *routeStep `json:"login,omitempty"`
	Enrolment *routeStep `json:"enrolment,omitempty"`
	Request   *routeStep `json:"request,omitempty"`
	Release   *routeStep `json:"release,omitempty"`
	Released  bool       `json:"released_value"`
}

func (r startupRoutes) ok() bool { return r.Health == http.StatusOK && r.Released }

func observeStartupRoutes(t *testing.T, f approvalFixture, addr string) startupRoutes {
	t.Helper()
	ctx, cancel := context.WithTimeout(testwait.Context(t), startupListenBound)
	defer cancel()
	var got startupRoutes
	if got.Health = healthStatus(ctx, addr); got.Health != http.StatusOK {
		return got
	}
	pods := podBroker{t: t, base: "http://" + addr, issuer: f.issuer, key: f.podKey, audience: approvalPodAudience}
	launcherKey, loginBody := pods.loginBody(approvalLauncherService, approvalLauncherAccount)
	var login struct {
		CredentialID string `json:"credential_id"`
	}
	loginStep := routeExchange(ctx, pods, "/v1/launcher-credentials/token", nil, loginBody, http.StatusOK, &login)
	if loginStep.Failure == "" && login.CredentialID == "" {
		loginStep.Failure = "answer"
	}
	if got.Login = &loginStep; loginStep.Failure != "" {
		return got
	}
	podKey, proofHeader, enrolment := pods.podEnrolment(launcher{key: launcherKey, credentialID: login.CredentialID}, "startup-audit-pod", approvalPodAccount, "")
	var enrolled struct {
		EnrollmentID string `json:"enrollment_id"`
	}
	enrolStep := routeExchange(ctx, pods, "/v1/enrollments", proofHeader, enrolment, http.StatusCreated, &enrolled)
	if enrolStep.Failure == "" && enrolled.EnrollmentID == "" {
		enrolStep.Failure = "answer"
	}
	if got.Enrolment = &enrolStep; enrolStep.Failure != "" {
		return got
	}
	p := pod{runtimeID: "startup-audit-pod", key: podKey, enrollmentID: enrolled.EnrollmentID}
	var reply requestReply
	askStep := routeExchange(ctx, pods, "/v1/requests", pods.enrolmentProof(p, "/v1/requests"), pods.secretRequest(p, auditStartupSecret), http.StatusOK, &reply)
	if askStep.Failure == "" && (reply.State != "granted" || reply.GrantID == nil) {
		askStep.Failure = "answer"
	}
	if got.Request = &askStep; askStep.Failure != "" {
		return got
	}
	path := "/v1/grants/" + *reply.GrantID + "/values"
	var values struct {
		Values map[string]string `json:"values"`
	}
	releaseStep := routeExchange(ctx, pods, path, pods.enrolmentProof(p, path), nil, http.StatusOK, &values)
	got.Released = releaseStep.Failure == "" && values.Values[auditStartupSecret] == auditStartupSecretValue
	if releaseStep.Failure == "" && !got.Released {
		releaseStep.Failure = "answer"
	}
	got.Release = &releaseStep
	return got
}

// startupServes starts binary on dsn, which it must serve, reads its routes and stops it. A start
// refused by its migrations is the gate's failure; any other start that did not serve is unjudged.
func startupServes(t *testing.T, binary, dsn string, bound time.Duration) (auditStatus, map[string]any) {
	t.Helper()
	f := startupFixture(t)
	p := startTarget(t, f, binary, dsn)
	start := awaitStart(t, p, bound)
	var routes startupRoutes
	if start.Listened {
		routes = observeStartupRoutes(t, f, p.Addr)
	}
	stopped := stopProbeServing(t, p)
	observed := map[string]any{"start": start, "routes": routes, "stopped_cleanly": stopped}
	switch {
	case start.Listened && routes.ok():
		return auditPass, observed
	case start.schemaRefusal():
		return auditFail, observed
	}
	return auditUnknown, observed
}

// startupRefusal starts binary on dsn, which it must refuse before listening with a fatal error
// that names every text of want. A listener, or a migration refusal that names something else, is
// the gate's failure; an exit for another reason, or no exit within the bound, is unjudged.
func startupRefusal(t *testing.T, binary, dsn string, want ...string) (auditStatus, map[string]any) {
	t.Helper()
	p := startTarget(t, startupFixture(t), binary, dsn)
	start := awaitStart(t, p, startupListenBound)
	stopProbeServing(t, p)
	named := true
	for _, text := range want {
		named = named && strings.Contains(start.fatalText(), text)
	}
	observed := map[string]any{"start": start, "want": want, "named_every_text": named}
	switch {
	case start.Listened:
		return auditFail, observed
	case start.schemaRefusal() && named:
		return auditPass, observed
	case start.schemaRefusal():
		return auditFail, observed
	}
	return auditUnknown, observed
}

// missingStartupMigration is what the gate's refusal of a missing required migration names.
func missingStartupMigration(m pgmigrate.Migration) []string {
	return []string{fmt.Sprintf("missing required migration %d (%s)", m.Version, m.Name), "envoy-broker migrate"}
}

// startupUnchanged fails status when serving wrote a version row, whatever else it observed.
func startupUnchanged(status auditStatus, observed map[string]any, before, after string) auditStatus {
	observed["version_rows_unchanged"] = before == after
	if before != after {
		return auditFail
	}
	return status
}

func startupNoDDL(t *testing.T, binary string) (auditStatus, any) {
	t.Helper()
	dsn := migratedStartupDatabase(t, binary)
	st := openServingDatabase(t, dsn)
	ctx := testwait.Context(t)
	// Event triggers run before existence checks, so a no-op CREATE TABLE IF NOT EXISTS is seen.
	// Sequences keep nextval across rollback, so a DDL attempt that fails cannot erase its count.
	if _, err := st.Pool.Exec(ctx, `
		create sequence startup_serving_ddl_attempts;
		create sequence startup_calibration_ddl_attempts;
		create function record_startup_audit_ddl() returns event_trigger language plpgsql as $$
		begin
			if current_setting('application_name') = 'cipher-startup-serving' then
				perform nextval('startup_serving_ddl_attempts');
			elsif current_setting('application_name') = 'cipher-startup-calibration' then
				perform nextval('startup_calibration_ddl_attempts');
			end if;
		end $$;
		create event trigger record_startup_audit_ddl on ddl_command_start execute function record_startup_audit_ddl()`); err != nil {
		t.Fatalf("install the ddl_command_start recorder as administrator: %v", err)
	}
	attempts := func(sequence string) int64 {
		t.Helper()
		var count int64
		if err := st.Pool.QueryRow(ctx, "select case when is_called then last_value else 0 end from "+sequence).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	tx, err := st.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `set local application_name='cipher-startup-calibration'; create table if not exists broker_schema_migrations (version bigint)`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	calibration := attempts("startup_calibration_ddl_attempts")
	if calibration != 1 {
		return auditUnknown, map[string]any{"calibration_attempts": calibration, "reason": "the recorder did not count its one rolled-back no-op DDL statement"}
	}
	f := startupFixture(t)
	p := startTarget(t, f, binary, withApplicationName(t, dsn, "cipher-startup-serving"))
	start := awaitStart(t, p, startupListenBound)
	var routes startupRoutes
	if start.Listened {
		routes = observeStartupRoutes(t, f, p.Addr)
	}
	stopped := stopProbeServing(t, p)
	serving := attempts("startup_serving_ddl_attempts")
	observed := map[string]any{"calibration_attempts": calibration, "serving_ddl_attempts": serving, "start": start, "routes": routes, "stopped_cleanly": stopped}
	switch {
	case serving > 0:
		return auditFail, observed
	case start.Listened && routes.ok():
		return auditPass, observed
	}
	return auditUnknown, observed
}

// startupLockFree holds class (migrate, the migration key in a transaction; migration-runner, the
// explicit runner's session class) on a backend of its own and starts head. Head waiting on the
// holder, read through pg_blocking_pids, is the failure; head serving while the holder still holds
// the class is the pass; anything else is unjudged.
func startupLockFree(t *testing.T, binary, class string) (auditStatus, any) {
	t.Helper()
	dsn := migratedStartupDatabase(t, binary)
	st := openServingDatabase(t, dsn)
	ctx := testwait.Context(t)
	holder, err := pgx.ConnectConfig(ctx, st.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(context.Background())
	var unhold func()
	if class == "migrate" {
		tx, err := holder.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		if err := advisory.Xact(ctx, tx, advisory.Migrate()); err != nil {
			t.Fatal(err)
		}
		unhold = func() { _ = tx.Rollback(context.Background()) }
	} else {
		release, err := advisory.Hold(ctx, holder, advisory.MigrationRunner())
		if err != nil {
			t.Fatal(err)
		}
		released := false
		unhold = func() {
			if !released {
				released = true
				if err := release(context.Background()); err != nil {
					t.Error(err)
				}
			}
		}
		defer unhold()
	}
	var expression string
	for _, registered := range advisory.Classes() {
		if registered.Name == class {
			expression = registered.Expression
		}
	}
	if expression == "" {
		t.Fatalf("no advisory registry class %s", class)
	}
	holderPID := int32(holder.PgConn().PID())
	held := func() bool {
		t.Helper()
		var held bool
		if err := st.Pool.QueryRow(ctx, `select exists(select from pg_locks where pid=$1 and locktype='advisory' and granted
			and classid::bigint=(((`+expression+`)::bigint >> 32) & 4294967295)
			and objid::bigint=((`+expression+`)::bigint & 4294967295) and objsubid=1)`, holderPID).Scan(&held); err != nil {
			t.Fatal(err)
		}
		return held
	}
	if !held() {
		t.Fatalf("the %s holder does not hold its class", class)
	}
	const marker = "cipher-startup-lock-target"
	f := startupFixture(t)
	p := startTarget(t, f, binary, withApplicationName(t, dsn, marker))
	var start startupStart
	blocked := false
	auditWait(startupListenBound, func() bool {
		if addr, boot, ok := listeningIn(p.Log()); ok {
			p.Addr, p.Boot, start.Listened = addr, boot, true
			return true
		}
		select {
		case <-p.Exited:
			start.Exited, start.ExitCode = true, p.Cmd.ProcessState.ExitCode()
			return true
		default:
		}
		if err := st.Pool.QueryRow(ctx, `select exists(select from pg_stat_activity where datname = current_database()
			and application_name = $1 and $2 = any(pg_blocking_pids(pid)))`, marker, holderPID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked
	})
	observed := map[string]any{"class": class, "holder_pid": holderPID, "target_waits_on_holder": blocked}
	if blocked && !start.Listened {
		// The observation is complete; free the target so its stop is prompt.
		unhold()
		observed["start"] = start
		observed["stopped_cleanly"] = stopProbeServing(t, p)
		return auditFail, observed
	}
	var routes startupRoutes
	if start.Listened {
		routes = observeStartupRoutes(t, f, p.Addr)
	}
	heldAfter := held()
	observed["start"], observed["routes"], observed["holder_still_holds"] = start, routes, heldAfter
	observed["stopped_cleanly"] = stopProbeServing(t, p)
	if start.Listened && routes.ok() && heldAfter {
		return auditPass, observed
	}
	return auditUnknown, observed
}

// startupVersionGate records one serve-version-gate case per recorded state, each on a database
// of its own. The absent and empty rows deliberately keep an empty database and require refusal
// without any table or row appearing; every other row starts from binary's explicit migrate.
func startupVersionGate(t *testing.T, e *auditEvidence, binary, module string) {
	t.Helper()
	set := startupMigrations(t, module)
	first, second, last := set[0], set[1], set[len(set)-1]
	const gate auditProperty = "serve-version-gate"
	startupCase(t, e, gate, "absent-version-table", "with no version table head exits nonzero before listening, naming the first embedded migration, and creates no table", func(t *testing.T) (auditStatus, any) {
		dsn := storetest.DatabaseURL(t)
		st := openServingDatabase(t, dsn)
		status, observed := startupRefusal(t, binary, dsn, missingStartupMigration(first)...)
		var tables int
		if err := st.Pool.QueryRow(testwait.Context(t), `select count(*) from information_schema.tables where table_schema='public'`).Scan(&tables); err != nil {
			t.Fatal(err)
		}
		observed["public_tables_after"] = tables
		if tables != 0 {
			return auditFail, observed
		}
		return status, observed
	})
	startupCase(t, e, gate, "empty-version-table", "with an empty version table head exits nonzero before listening, naming the first embedded migration, and leaves the table empty and unchanged", func(t *testing.T) (auditStatus, any) {
		dsn := storetest.DatabaseURL(t)
		st := openServingDatabase(t, dsn)
		ctx := testwait.Context(t)
		if _, err := st.Pool.Exec(ctx, `create table broker_schema_migrations (version bigint primary key, applied_at timestamptz not null default now())`); err != nil {
			t.Fatal(err)
		}
		status, observed := startupRefusal(t, binary, dsn, missingStartupMigration(first)...)
		var rows, tables, columns int
		if err := st.Pool.QueryRow(ctx, `select (select count(*) from broker_schema_migrations), count(distinct table_name), count(*) from information_schema.columns where table_schema='public'`).Scan(&rows, &tables, &columns); err != nil {
			t.Fatal(err)
		}
		observed["rows_tables_columns_after"] = []int{rows, tables, columns}
		if rows != 0 || tables != 1 || columns != 2 {
			return auditFail, observed
		}
		return status, observed
	})
	deleted := func(name, expected string, versions []pgmigrate.Migration, named pgmigrate.Migration) {
		startupCase(t, e, gate, name, expected, func(t *testing.T) (auditStatus, any) {
			dsn := migratedStartupDatabase(t, binary)
			st := openServingDatabase(t, dsn)
			for _, m := range versions {
				if tag, err := st.Pool.Exec(testwait.Context(t), "delete from broker_schema_migrations where version=$1::bigint", m.Version); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("remove required migration %d: %s, %v", m.Version, tag, err)
				}
			}
			before := servingVersionSnapshot(t, st)
			status, observed := startupRefusal(t, binary, dsn, missingStartupMigration(named)...)
			return startupUnchanged(status, observed, before, servingVersionSnapshot(t, st)), observed
		})
	}
	deleted("missing-newest-id", "with the newest embedded id unrecorded head exits nonzero before listening, naming that id, and writes no version row", []pgmigrate.Migration{last}, last)
	deleted("interior-hole", "with two interior ids unrecorded below a recorded newer id head exits nonzero before listening, naming the first missing id in embedded order, and writes no version row", []pgmigrate.Migration{second, set[2]}, second)
	incompatible := func(name, column, value, expected string) {
		startupCase(t, e, gate, name, expected, func(t *testing.T) (auditStatus, any) {
			dsn := migratedStartupDatabase(t, binary)
			st := openServingDatabase(t, dsn)
			if _, err := st.Pool.Exec(testwait.Context(t), "update broker_schema_migrations set "+column+"=$1 where version=$2::bigint", value, first.Version); err != nil {
				t.Fatal(err)
			}
			before := servingVersionSnapshot(t, st)
			status, observed := startupRefusal(t, binary, dsn, fmt.Sprintf("version %d", first.Version), value, first.Identity().String())
			return startupUnchanged(status, observed, before, servingVersionSnapshot(t, st)), observed
		})
	}
	incompatible("incompatible-identity", "name", fmt.Sprintf("%04d_other.up.sql", first.Version), "with the first row recording another identity head exits nonzero before listening, naming the version, the recorded value and the file's identity, and writes no version row")
	incompatible("incompatible-applied-text", "applied_checksum", strings.Repeat("f", 64), "with the first row recording other applied text head exits nonzero before listening, naming the version, the recorded text and the file's identity, and writes no version row")
	startupCase(t, e, gate, "pending-and-refusal", "with the first id missing and the second incompatible head refuses naming the missing id and no incompatible row; with the first restored it refuses naming the incompatible row; it never listens or writes a version row", func(t *testing.T) (auditStatus, any) {
		dsn := migratedStartupDatabase(t, binary)
		st := openServingDatabase(t, dsn)
		ctx := testwait.Context(t)
		value := fmt.Sprintf("%04d_other.up.sql", second.Version)
		for _, statement := range []string{
			"create table saved_version as select * from broker_schema_migrations where version=$1::bigint",
			"delete from broker_schema_migrations where version=$1::bigint",
		} {
			if _, err := st.Pool.Exec(ctx, statement, first.Version); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := st.Pool.Exec(ctx, "update broker_schema_migrations set name=$1 where version=$2::bigint", value, second.Version); err != nil {
			t.Fatal(err)
		}
		before := servingVersionSnapshot(t, st)
		pending, pendingObserved := startupRefusal(t, binary, dsn, missingStartupMigration(first)...)
		if start, _ := pendingObserved["start"].(startupStart); strings.Contains(start.fatalText(), "is recorded as") && pending != auditUnknown {
			pending = auditFail
		}
		pending = startupUnchanged(pending, pendingObserved, before, servingVersionSnapshot(t, st))
		if _, err := st.Pool.Exec(ctx, "insert into broker_schema_migrations select * from saved_version"); err != nil {
			t.Fatal(err)
		}
		before = servingVersionSnapshot(t, st)
		refused, refusedObserved := startupRefusal(t, binary, dsn, fmt.Sprintf("version %d", second.Version), value, second.Identity().String())
		refused = startupUnchanged(refused, refusedObserved, before, servingVersionSnapshot(t, st))
		return worstStatus(pending, refused), map[string]any{"pending_first": pendingObserved, "refusal_after_restore": refusedObserved}
	})
	startupCase(t, e, gate, "additional-versions", "with recorded ids head does not embed head answers health and an authenticated request and release and writes no version row", func(t *testing.T) (auditStatus, any) {
		dsn := migratedStartupDatabase(t, binary)
		st := openServingDatabase(t, dsn)
		if _, err := st.Pool.Exec(testwait.Context(t), `insert into broker_schema_migrations (version, name, checksum, applied_checksum)
			values (99991231000000, '99991231000000_future.up.sql', 'future identity', 'future text'),
			       (99991231000001, null, null, null)`); err != nil {
			t.Fatal(err)
		}
		before := servingVersionSnapshot(t, st)
		status, observed := startupServes(t, binary, dsn, startupListenBound)
		return startupUnchanged(status, observed, before, servingVersionSnapshot(t, st)), observed
	})
	startupCase(t, e, gate, "nameless-version", "with a nameless first row head serves and leaves every version byte unchanged; a separate explicit migrate then fills the name", func(t *testing.T) (auditStatus, any) {
		dsn := migratedStartupDatabase(t, binary)
		st := openServingDatabase(t, dsn)
		ctx := testwait.Context(t)
		if _, err := st.Pool.Exec(ctx, "update broker_schema_migrations set name=null where version=$1::bigint", first.Version); err != nil {
			t.Fatal(err)
		}
		before := servingVersionSnapshot(t, st)
		status, observed := startupServes(t, binary, dsn, startupListenBound)
		status = startupUnchanged(status, observed, before, servingVersionSnapshot(t, st))
		migrateServingDatabase(t, binary, dsn)
		var name *string
		if err := st.Pool.QueryRow(ctx, "select name from broker_schema_migrations where version=$1::bigint", first.Version).Scan(&name); err != nil {
			t.Fatal(err)
		}
		filled := name != nil && *name == first.RecordedIdentity().Name
		observed["explicit_migrate_filled_name"] = filled
		if !filled {
			return worstStatus(status, auditFail), observed
		}
		return status, observed
	})
	startupCase(t, e, gate, "accepted-replacement", "a child build of the tested source whose first migration carries a comment edit and a replaces line naming the recorded identity serves without a version write; the same build without the replaces line refuses before listening naming the version, the recorded identity and its own", func(t *testing.T) (auditStatus, any) {
		dsn := migratedStartupDatabase(t, binary)
		st := openServingDatabase(t, dsn)
		before := servingVersionSnapshot(t, st)
		var recordedName, recordedChecksum, applied string
		if err := st.Pool.QueryRow(testwait.Context(t), "select name, checksum, applied_checksum from broker_schema_migrations where version=$1::bigint", first.Version).Scan(&recordedName, &recordedChecksum, &applied); err != nil {
			t.Fatalf("the replacement fixture needs the original non-null identity and applied text: %v", err)
		}
		if recordedName != first.Name || recordedChecksum != first.Checksum || applied != first.Checksum {
			t.Fatalf("the replacement fixture's database does not record the original file: %s %s %s", recordedName, recordedChecksum, applied)
		}
		commentEdit := first.SQL + "\n-- harmless accepted-replacement fixture edit\n"
		fixtureText := commentEdit + "-- replaces: " + first.Identity().String() + "\n"
		if pgmigrate.Checksum([]byte(fixtureText)) == recordedChecksum || pgmigrate.Checksum([]byte(commentEdit)) == recordedChecksum {
			t.Fatal("the replacement fixture and its control must change the original file's checksum")
		}
		t.Log("starting the accepted-replacement child-build fixture")
		served, servedObserved := startupServes(t, startupReplacementBroker(t, module, first.Name, fixtureText), dsn, startupListenBound)
		served = startupUnchanged(served, servedObserved, before, servingVersionSnapshot(t, st))
		compared := pgmigrate.Identity{Name: first.Name, Checksum: pgmigrate.Checksum([]byte(commentEdit))}
		refused, refusedObserved := startupRefusal(t, startupReplacementBroker(t, module, first.Name, commentEdit), dsn,
			fmt.Sprintf("version %d", first.Version), first.Identity().String(), compared.String())
		refused = startupUnchanged(refused, refusedObserved, before, servingVersionSnapshot(t, st))
		return worstStatus(served, refused), map[string]any{"fixture": servedObserved, "control_without_replaces": refusedObserved}
	})
}

// startupReplacementBroker builds the tested source's broker with one embedded migration's text
// replaced through a test-only overlay, merged over any inherited ENVOY_TEST_GO_OVERLAY. The
// shipped migration file is never edited, and each text is a distinct build.
func startupReplacementBroker(t *testing.T, module, name, text string) string {
	t.Helper()
	dir := t.TempDir()
	replacement := filepath.Join(dir, name)
	if err := os.WriteFile(replacement, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	overlay := struct{ Replace map[string]string }{Replace: map[string]string{}}
	if inherited := os.Getenv("ENVOY_TEST_GO_OVERLAY"); inherited != "" {
		data, err := os.ReadFile(inherited)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &overlay); err != nil {
			t.Fatal(err)
		}
	}
	if overlay.Replace == nil {
		overlay.Replace = map[string]string{}
	}
	overlay.Replace[filepath.Join(module, "internal", "cipher", "store", "migrations", name)] = replacement
	data, err := json.Marshal(overlay)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return cmdtest.BuildCommand(t, cmdtest.Command{
		Name: "broker-startup-replacement", Dir: module, Target: "./cmd/cipherd",
		Flags: []string{"-overlay", path},
		Env:   append(os.Environ(), "GOTOOLCHAIN=go1.27.3", "GOWORK=off"),
	})
}

// startupRollback runs the unmodified rollback broker on a database head's explicit migrate
// prepared. The old binary may run its own boot migration there; only its serving is judged, and
// its effect on the version rows is recorded as an observation.
func startupRollback(t *testing.T, head, previous string) (auditStatus, any) {
	t.Helper()
	identity := map[string]any{"path": previous, "binary_sha256": runtimeBinaryDigest(t, previous)}
	if raw, err := os.ReadFile(filepath.Join(filepath.Dir(previous), "manifest.json")); err == nil {
		var manifest struct {
			Image, Platform string
			Binary          struct{ Path string }
		}
		if json.Unmarshal(raw, &manifest) == nil && manifest.Binary.Path == previous {
			identity["image"], identity["platform"] = manifest.Image, manifest.Platform
		}
	}
	dsn := migratedStartupDatabase(t, head)
	st := openServingDatabase(t, dsn)
	before := servingVersionSnapshot(t, st)
	f := startupFixture(t)
	p := startTarget(t, f, previous, dsn)
	start := awaitStart(t, p, oldBootBound)
	var routes startupRoutes
	if start.Listened {
		routes = observeStartupRoutes(t, f, p.Addr)
	}
	stopped := stopProbeServing(t, p)
	observed := map[string]any{"rollback_broker": identity, "start": start, "routes": routes, "stopped_cleanly": stopped,
		"version_rows_changed_by_its_boot": servingVersionSnapshot(t, st) != before}
	if start.Listened && routes.ok() {
		return auditPass, observed
	}
	return auditFail, observed
}
