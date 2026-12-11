package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/gcstest"
	"github.com/sjawhar/envoy/internal/testpg/pgcluster"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDatabaseRightsCommandIsOffline(t *testing.T) {
	t.Parallel()
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "broker", Target: ".", Env: append(os.Environ(), "GOWORK=off")})
	data := offlineDatabaseRights(t, binary)
	want, err := store.DatabaseRightsJSON()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, want) {
		t.Fatal("real executable did not emit the canonical policy bytes")
	}
	var document struct {
		Format string `json:"format"`
		Schema string `json:"source_schema"`
		Digest string `json:"migration_set_digest"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}
	digest, err := store.MigrationsDigest()
	if err != nil {
		t.Fatal(err)
	}
	if document.Format != "cipher-database-rights/1" || document.Schema != "public" || document.Digest != digest {
		t.Fatalf("unexpected offline contract: %+v", document)
	}
	if len(data) == 0 || data[len(data)-1] != '\n' || bytes.HasSuffix(data, []byte("\n\n")) {
		t.Fatal("canonical JSON must end in exactly one newline")
	}
	hash := sha256.Sum256(data)
	t.Logf("inventory_sha256=%s migration_set_digest=%s", hex.EncodeToString(hash[:]), digest)
}

// offlineDatabaseRights runs binary's database-rights command as an offline command runs and
// answers what it wrote to stdout, failing the test unless it exited 0 and wrote nothing to
// stderr. Its environment holds HOME, PATH and three addresses it must never use:
// BROKER_DATABASE_URL, HTTP_PROXY and HTTPS_PROXY each name a loopback listener of the test's own,
// which must take no connection. Where an unprivileged user may make a network namespace
// (`unshare -r -n true` succeeds), the command runs in one of its own, with no interface up, so a
// connection to any address fails it; where one may not, as on a runner whose AppArmor refuses
// unprivileged user namespaces, the listener alone is the proof. No container runtime is needed.
func offlineDatabaseRights(t *testing.T, binary string) []byte {
	t.Helper()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	address := listener.Addr().String()
	command := []string{binary, databaseRightsCommand}
	if exec.CommandContext(t.Context(), "unshare", "-r", "-n", "true").Run() == nil {
		command = append([]string{"unshare", "-r", "-n"}, command...)
	}
	t.Logf("database-rights runs as %q", command)
	cmd := exec.CommandContext(t.Context(), command[0], command[1:]...)
	cmd.Env = []string{
		"HOME=" + t.TempDir(),
		"PATH=" + os.Getenv("PATH"),
		"BROKER_DATABASE_URL=postgres://offline@" + address + "/offline",
		"HTTP_PROXY=http://" + address,
		"HTTPS_PROXY=http://" + address,
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	if err != nil {
		t.Fatalf("offline database-rights: %v\n%s", err, &stderr)
	}
	if stderr.Len() != 0 {
		t.Fatalf("offline command wrote stderr: %s", &stderr)
	}
	if n := acceptedBeforeMarker(t, listener); n != 0 {
		t.Fatalf("offline database-rights opened %d connections to the addresses its environment names", n)
	}
	return data
}

// acceptedBeforeMarker counts the connections listener's queue holds ahead of one the test opens
// now. A connection the command opened was queued before the command exited, so ahead of the
// marker, and the queue hands connections out in the order they arrived: nothing waits on time.
func acceptedBeforeMarker(t *testing.T, listener net.Listener) int {
	t.Helper()
	marker, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer marker.Close()
	for count := 0; ; count++ {
		accepted, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		from := accepted.RemoteAddr().String()
		accepted.Close()
		if from == marker.LocalAddr().String() {
			return count
		}
	}
}

// Serving, versions and end-sessions require the exact serving declaration. The real migrate
// and database-rights commands still work without it, using only their own configuration.
func TestDatabaseCommandsRequireOnlyTheirOwnRoleConfiguration(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	f := newCommandAuthorityFixture(t)
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"BROKER_DATABASE_URL=" + f.servingURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_METRICS_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_SECRETS_PREFIX=" + testSecretsPrefix,
		"BROKER_MEMORY_SECRETS_FILE=" + writeTempFile(t, "secrets.json", []byte(`{"secrets":[]}`)),
		"BROKER_SIGNIN=off",
	}
	for _, command := range []struct {
		name string
		args []string
		exit int
	}{
		{name: "serving", exit: 1},
		{name: "versions", args: []string{versionsCommand}, exit: 2},
		{name: "end-sessions", args: []string{endSessionsCommand, "ada@example.com"}, exit: 1},
	} {
		for _, role := range []struct {
			name  string
			value string
			set   bool
		}{
			{name: "missing"},
			{name: "empty", set: true},
			{name: "migration role", value: "cipher_migrate", set: true},
			{name: "login role", value: "broker", set: true},
			{name: "padded role", value: " cipher_serving ", set: true},
			{name: "uppercase role", value: "CIPHER_SERVING", set: true},
		} {
			t.Run(command.name+"/"+role.name, func(t *testing.T) {
				commandEnv := append([]string(nil), env...)
				if role.set {
					commandEnv = append(commandEnv, "BROKER_DATABASE_SERVING_ROLE="+role.value)
				}
				ran := runAtStart(t, "broker "+command.name, binary, commandEnv, command.args...)
				if ran.exit != command.exit || !strings.Contains(ran.stderr, "BROKER_DATABASE_SERVING_ROLE") || ran.stdout != "" || strings.Contains(ran.stderr, "listening") {
					t.Fatalf("broker %s with serving role %q (set %t): exit=%d stdout=%q stderr=%q; want exit %d naming BROKER_DATABASE_SERVING_ROLE before serving", command.name, role.value, role.set, ran.exit, ran.stdout, ran.stderr, command.exit)
				}
			})
		}
	}
	t.Run("migrate needs no serving declaration", func(t *testing.T) {
		out, err := migrationCommand(t, binary, f.migrateURL, migrateCommand).CombinedOutput()
		if exitCodeOf(t, err) != 0 || !strings.Contains(string(out), "migrate: all migrations applied") {
			t.Fatalf("migrate without BROKER_DATABASE_SERVING_ROLE: %v\n%s", err, out)
		}
	})
	t.Run("database-rights needs no serving declaration", func(t *testing.T) {
		ran := runAtStart(t, "broker database-rights", binary, []string{"PATH=" + os.Getenv("PATH")}, databaseRightsCommand)
		want, err := store.DatabaseRightsJSON()
		if err != nil {
			t.Fatal(err)
		}
		if ran.exit != 0 || ran.stderr != "" || !bytes.Equal([]byte(ran.stdout), want) {
			t.Fatalf("database-rights without BROKER_DATABASE_SERVING_ROLE: exit=%d stdout=%q stderr=%q", ran.exit, ran.stdout, ran.stderr)
		}
	})
}

// commandAuthorityFixture uses the shared native-cluster lifecycle, rather than
// cloning a database on a server whose roles other test binaries also use.
type commandAuthorityFixture struct {
	admin                            *pgx.Conn
	adminURL, migrateURL, servingURL string
}

func newCommandAuthorityFixture(t *testing.T) commandAuthorityFixture {
	t.Helper()
	server := pgcluster.Start(t, true)
	f := commandAuthorityFixture{adminURL: testdb.DatabaseOn(t, server.String(), "", "cipher_roles_fixture")}
	var err error
	f.admin, err = pgx.Connect(t.Context(), f.adminURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.admin.Close(context.Background()) })
	policy, err := store.DatabaseRightsPolicy()
	if err != nil {
		t.Fatal(err)
	}
	var database string
	var version int
	if err := f.admin.QueryRow(t.Context(), `select current_database(),current_setting('server_version_num')::integer`).Scan(&database, &version); err != nil || version/10000 != 18 {
		t.Fatalf("required PostgreSQL 18 command fixture: version=%d error=%v", version, err)
	}
	if _, err := f.admin.Exec(t.Context(), `create role cipher_migrate nologin; create role cipher_serving nologin;
		create role command_migration login password 'isolated-command-password';
		create role command_serving login password 'isolated-command-password';
		grant cipher_migrate to command_migration with inherit false,set true,admin false;
		grant cipher_serving to command_serving with inherit true,set true,admin false;
		revoke all on schema public from public;
		grant `+strings.Join(policy.Schema.Migration, ",")+` on schema public to cipher_migrate;
		grant `+strings.Join(policy.Schema.Serving, ",")+` on schema public to cipher_serving;
		revoke all on database `+pgx.Identifier{database}.Sanitize()+` from public;
		grant `+strings.Join(policy.Database.Migration, ",")+` on database `+pgx.Identifier{database}.Sanitize()+` to cipher_migrate,command_migration;
		grant `+strings.Join(policy.Database.Serving, ",")+` on database `+pgx.Identifier{database}.Sanitize()+` to cipher_serving`); err != nil {
		t.Fatal(err)
	}
	for role, dest := range map[string]*string{"command_migration": &f.migrateURL, "command_serving": &f.servingURL} {
		parsed, err := url.Parse(f.adminURL)
		if err != nil {
			t.Fatal(err)
		}
		parsed.User = url.UserPassword(role, "isolated-command-password")
		q := parsed.Query()
		q.Set("pool_max_conns", "2")
		parsed.RawQuery = q.Encode()
		*dest = parsed.String()
	}
	return f
}

// migrate applies every embedded migration through the prepared opener, as the migrate command
// does.
func (f commandAuthorityFixture) migrate(t *testing.T) {
	t.Helper()
	m, err := store.OpenPreparedMigrations(t.Context(), f.migrateURL)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.MigrateAll(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateCommandUsesPreparedAuthority(t *testing.T) {
	t.Parallel()
	f := newCommandAuthorityFixture(t)
	binary := buildBroker(t)
	parsed, err := url.Parse(f.migrateURL)
	if err != nil {
		t.Fatal(err)
	}
	q := parsed.Query()
	q.Set("role", "absent_incoming_role")
	parsed.RawQuery = q.Encode()
	for _, phase := range []string{"first prepared migrate", "repeat prepared migrate"} {
		t.Run(phase, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), binary, migrateCommand)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "BROKER_DATABASE_URL=" + parsed.String(), "PGOPTIONS=-c role=absent_options_role"}
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "migrate: all migrations applied") {
				t.Fatalf("prepared migrate: %v\n%s", err, out)
			}
			if err := store.CheckDatabaseRights(t.Context(), f.admin, "public"); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("no pending migration still refuses ACL drift", func(t *testing.T) {
		if _, err := f.admin.Exec(t.Context(), `grant all on public.requests to cipher_serving`); err != nil {
			t.Fatal(err)
		}
		var before []byte
		if err := f.admin.QueryRow(t.Context(), `select jsonb_agg(to_jsonb(v) order by version) from public.broker_schema_migrations v`).Scan(&before); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), binary, migrateCommand)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "BROKER_DATABASE_URL=" + f.migrateURL}
		out, err := cmd.CombinedOutput()
		if exitCodeOf(t, err) != 1 || !strings.Contains(string(out), "public.requests") {
			t.Fatalf("no-pending ACL refusal: %v\n%s", err, out)
		}
		var after []byte
		if err := f.admin.QueryRow(t.Context(), `select jsonb_agg(to_jsonb(v) order by version) from public.broker_schema_migrations v`).Scan(&after); err != nil || !bytes.Equal(before, after) {
			t.Fatalf("no-pending refusal changed history: %v", err)
		}
		if _, err := f.admin.Exec(t.Context(), `revoke all on public.requests from cipher_serving; grant select,insert,update on public.requests to cipher_serving`); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := f.admin.Exec(t.Context(), `alter table public.audit owner to command_serving`); err != nil {
		t.Fatal(err)
	}
	var before int
	if err := f.admin.QueryRow(t.Context(), `select count(*) from public.broker_schema_migrations`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), binary, migrateCommand)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "BROKER_DATABASE_URL=" + f.migrateURL}
	out, err := cmd.CombinedOutput()
	if exitCodeOf(t, err) != 1 || !strings.Contains(string(out), "cipher migration bootstrap required:") || !strings.Contains(string(out), "public.audit") {
		t.Fatalf("wrong-owner migrate refusal: %v\n%s", err, out)
	}
	var after int
	if err := f.admin.QueryRow(t.Context(), `select count(*) from public.broker_schema_migrations`).Scan(&after); err != nil || after != before {
		t.Fatalf("refused migration changed history: before=%d after=%d error=%v", before, after, err)
	}
}

// TestOperatorWritesUseServingRights runs each operator write command as the administrator, which
// its authority check refuses before it writes, and then as the restricted serving login, whose
// rights are enough for each write and its audit rows.
func TestOperatorWritesUseServingRights(t *testing.T) {
	t.Parallel()
	f := newCommandAuthorityFixture(t)
	f.migrate(t)
	if _, err := f.admin.Exec(t.Context(), seedDispatchSignIns+`
		insert into public.browser_sessions(secret_hash,login,issuer,subject,expires_at)
		values(decode(repeat('ab',32),'hex'),'ada@example.com','https://signin.example','operator-proof',now()+interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	binary := buildBroker(t)
	// end-sessions loads the serving configuration, so it runs with a broker pod's settings
	// (runBrokerCommand); revoke-dispatch-signins reads no setting but the database's.
	const publicURL = "http://127.0.0.1:9"
	for _, refused := range []struct{ command, out string }{
		{endSessionsCommand, runBrokerCommand(t, binary, f.adminURL, publicURL, 1, endSessionsCommand, "ada@example.com")},
		{revokeDispatchSignInsCommand, runRevokeDispatchSignIns(t, binary, f.adminURL, 1)},
	} {
		if !strings.Contains(refused.out, "cipher serving authority refused:") || !strings.Contains(refused.out, "SUPERUSER") {
			t.Fatalf("unsafe operator command %s: %s", refused.command, refused.out)
		}
	}
	var sessions, revoked int
	if err := f.admin.QueryRow(t.Context(), `select (select count(*) from public.browser_sessions),(select count(*) from public.launcher_credentials where revoked_at is not null)`).Scan(&sessions, &revoked); err != nil || sessions != 1 || revoked != 0 {
		t.Fatalf("refused operator wrote: sessions=%d revoked=%d error=%v", sessions, revoked, err)
	}
	if out := runBrokerCommand(t, binary, f.servingURL, publicURL, 0, endSessionsCommand, "ada@example.com"); !strings.Contains(out, "ended 1 session") {
		t.Fatalf("restricted end-sessions: %s", out)
	}
	out := runRevokeDispatchSignIns(t, binary, f.servingURL, 0)
	if !strings.Contains(out, "revoked 3 Dispatch sign-ins") {
		t.Fatalf("restricted revoke-dispatch-signins: %s", out)
	}
	var audited int
	if err := f.admin.QueryRow(t.Context(), `select count(*) from public.audit where kind='launcher_credential.revoked'`).Scan(&audited); err != nil || audited != 3 {
		t.Fatalf("restricted operator audit rows=%d error=%v", audited, err)
	}
}

// Every row runs the compiled command. PostgreSQL records the migration startup role and the
// serving writes' actual identities; RLS makes versions succeed only with its read-only session.
func TestEveryDatabaseCommandHasAnAuthorityClass(t *testing.T) {
	t.Parallel()
	f := newCommandAuthorityFixture(t)
	binary := buildBroker(t)
	ctx := testwait.Context(t)
	if _, err := f.admin.Exec(ctx, `
		create schema command_observer;
		create table command_observer.ddl(login text, selected_role text, tag text);
		create function command_observer.record_ddl() returns event_trigger
		language plpgsql security definer set search_path=pg_catalog as $$
		begin
			insert into command_observer.ddl values(session_user::text,current_setting('role'),tg_tag);
		end $$;
		revoke all on function command_observer.record_ddl() from public;
		create event trigger command_authority_ddl on ddl_command_start
			execute function command_observer.record_ddl()`); err != nil {
		t.Fatal(err)
	}
	t.Run("migrate uses the prepared migration LOGIN and owner", func(t *testing.T) {
		out, err := migrationCommand(t, binary, f.migrateURL, migrateCommand).CombinedOutput()
		if exitCodeOf(t, err) != 0 || !strings.Contains(string(out), "migrate: all migrations applied") || strings.Contains(string(out), "listening") {
			t.Fatalf("migration command: %v\n%s", err, out)
		}
		var observed, wrongRole int
		if err := f.admin.QueryRow(ctx, `select count(*),count(*) filter(where selected_role<>'cipher_migrate')
			from command_observer.ddl where login='command_migration'`).Scan(&observed, &wrongRole); err != nil || observed == 0 || wrongRole != 0 {
			t.Fatalf("actual migration DDL: observations=%d wrong startup role=%d error=%v", observed, wrongRole, err)
		}
		if err := store.CheckDatabaseRights(ctx, f.admin, "public"); err != nil {
			t.Fatalf("the command did not create migration-owned objects with the exact policy rights: %v", err)
		}
	})
	if t.Failed() {
		return
	}
	t.Run("audit-facts backfill uses prepared migration authority", func(t *testing.T) {
		if _, err := f.admin.Exec(ctx, `insert into public.audit(kind,actor,detail) values('grant.revoked','authority-backfill','{}')`); err != nil {
			t.Fatal(err)
		}
		var active uuid.UUID
		if err := f.admin.QueryRow(ctx, `select active from public.audit_generation_registry`).Scan(&active); err != nil {
			t.Fatal(err)
		}
		before := applicationCatalog(t, f.admin)
		refused := runBackfill(t, backfillCommand(t, binary, f.servingURL, nil))
		refused.failed(t, "serving LOGIN backfill", 0)
		if !strings.Contains(refused.stderr, "cipher migration bootstrap required:") {
			t.Fatalf("backfill did not refuse serving authority: %s", refused.stderr)
		}
		runBackfill(t, backfillCommand(t, binary, f.migrateURL, nil)).completed(t, "prepared migration backfill", 1, active, "command_migration")
		if applicationCatalog(t, f.admin) != before {
			t.Fatal("backfill changed application catalogs")
		}
	})
	t.Run("audit-generation rotate uses prepared migration authority", func(t *testing.T) {
		var initial uuid.UUID
		if err := f.admin.QueryRow(ctx, `select active from public.audit_generation_registry`).Scan(&initial); err != nil {
			t.Fatal(err)
		}
		fresh := uuid.New()
		before := applicationCatalog(t, f.admin)
		refused := rotate(t, binary, f.servingURL, fresh.String())
		refused.refused(t, "serving LOGIN rotation", exitRotationFailed)
		if !strings.Contains(refused.stderr, "cipher migration bootstrap required:") {
			t.Fatalf("rotation did not refuse serving authority: %s", refused.stderr)
		}
		rotate(t, binary, f.migrateURL, fresh.String()).rotated(t, "prepared migration rotation", store.Rotated, fresh, initial)
		if applicationCatalog(t, f.admin) != before {
			t.Fatal("rotation changed application catalogs")
		}
	})
	t.Run("audit-export verify is offline", func(t *testing.T) {
		bucket := gcstest.ServeGCS(t, archiveTestBucket)
		start := audit.GenerationStart(archiveGeneration)
		row := projectionRow(audit.Cursor{Generation: archiveGeneration, Phase: audit.CursorLegacy, AuditID: 1}, archiveAt, 0)
		key := writeArchive(t, bucket, start, row)
		databaseURL, dialed := databaseWatch(t)
		run := verify(t, binary, append(standEnv(bucket), "BROKER_DATABASE_URL="+databaseURL), "--bucket", archiveTestBucket, "--index", key, "--all-rows")
		if run.exit != exitArchiveVerified || run.stderr != "" || run.last() != "PASS: 1 logical rows, 0 fragmented" || dialed.Load() != 0 {
			t.Fatalf("offline audit-export verify: exit=%d database connections=%d stdout=%q stderr=%q", run.exit, dialed.Load(), run.stdout, run.stderr)
		}
	})
	// These invoker triggers use only serving's existing audit INSERT/sequence rights. They
	// observe the command's identities, not the administrator's or a SECURITY DEFINER's.
	if _, err := f.admin.Exec(ctx, seedDispatchSignIns+`
		insert into public.browser_sessions(secret_hash,login,issuer,subject,expires_at)
		values(decode(repeat('ab',32),'hex'),'ada@example.com','https://signin.example','authority-proof',now()+interval '1 hour');
		create function public.observe_command_authority() returns trigger language plpgsql as $$
		begin
			insert into public.audit(kind,actor,detail) values('test.command-authority','command-observer',
				jsonb_build_object('session',session_user::text,'current',current_user::text,
					'readonly',current_setting('transaction_read_only'),'table',tg_table_name,'operation',tg_op));
			return null;
		end $$;
		revoke all on function public.observe_command_authority() from public;
		create trigger observe_serving_authority after insert or update on public.broker_serving
			for each row execute function public.observe_command_authority();
		create trigger observe_end_sessions_authority after delete on public.browser_sessions
			for each row execute function public.observe_command_authority();
		create trigger observe_revoke_authority after update on public.launcher_credentials
			for each row execute function public.observe_command_authority()`); err != nil {
		t.Fatal(err)
	}
	ddlCount := func() int {
		t.Helper()
		var n int
		if err := f.admin.QueryRow(ctx, `select count(*) from command_observer.ddl`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	requireIdentity := func(t *testing.T, table string) {
		t.Helper()
		var observed, wrongIdentity int
		if err := f.admin.QueryRow(ctx, `select count(*),count(*) filter(where
			detail->>'session'<>'command_serving' or detail->>'current'<>'command_serving' or detail->>'readonly'<>'off')
			from public.audit where kind='test.command-authority' and detail->>'table'=$1`, table).Scan(&observed, &wrongIdentity); err != nil || observed == 0 || wrongIdentity != 0 {
			t.Fatalf("%s command writes: observations=%d wrong identity/transaction=%d error=%v", table, observed, wrongIdentity, err)
		}
	}
	before, ddlBefore := applicationCatalog(t, f.admin), ddlCount()
	t.Run("serve listens and writes as restricted serving", func(t *testing.T) {
		p := serveUntilExitOrListening(t, binary, f.servingURL)
		p.AwaitListening(t)
		requireHealthy(t, p.Addr)
		// Listening and health may precede the asynchronous first serving beat's commit.
		testwait.Eventually(t, "a committed broker_serving authority witness", func() bool {
			var committed bool
			if err := f.admin.QueryRow(ctx, `select exists(select from public.audit
				where kind='test.command-authority' and detail->>'table'='broker_serving')`).Scan(&committed); err != nil {
				t.Fatal(err)
			}
			return committed
		})
		requireIdentity(t, "broker_serving")
		p.Terminate(t)
		if err := p.AwaitExit(t); err != nil {
			t.Fatalf("restricted serving stop: %v\n%s", err, p.Log())
		}
	})
	t.Run("end-sessions writes as restricted serving", func(t *testing.T) {
		out := runBrokerCommand(t, binary, f.servingURL, "http://127.0.0.1:9", 0, endSessionsCommand, "ada@example.com")
		if !strings.Contains(out, "ended 1 session") || strings.Contains(out, "listening") {
			t.Fatalf("end-sessions: %s", out)
		}
		var sessions int
		if err := f.admin.QueryRow(ctx, `select count(*) from public.browser_sessions where login='ada@example.com'`).Scan(&sessions); err != nil || sessions != 0 {
			t.Fatalf("end-sessions left %d sessions: %v", sessions, err)
		}
		requireIdentity(t, "browser_sessions")
	})
	t.Run("revoke-dispatch-signins writes as restricted serving", func(t *testing.T) {
		out := runRevokeDispatchSignIns(t, binary, f.servingURL, 0)
		if !strings.Contains(out, "revoked 3 Dispatch sign-ins") || strings.Contains(out, "listening") {
			t.Fatalf("revoke-dispatch-signins: %s", out)
		}
		var revoked, liveMachine, audited int
		if err := f.admin.QueryRow(ctx, `select
			(select count(*) from public.launcher_credentials where dispatch_scopes is not null and revoked_at is not null),
			(select count(*) from public.launcher_credentials where dispatch_scopes is null and revoked_at is null),
			(select count(*) from public.audit where kind='launcher_credential.revoked')`).Scan(&revoked, &liveMachine, &audited); err != nil || revoked != 3 || liveMachine != 1 || audited != 3 {
			t.Fatalf("revocation effects: revoked=%d live machine=%d audit=%d error=%v", revoked, liveMachine, audited, err)
		}
		requireIdentity(t, "launcher_credentials")
	})
	if after := applicationCatalog(t, f.admin); after != before || ddlCount() != ddlBefore {
		t.Fatal("serving or an operator command changed application catalogs or attempted DDL")
	}
	t.Run("versions retains read-only PGOPTIONS and the configured non-owner", func(t *testing.T) {
		// A successful report must read every row through this policy. It observes both
		// identities, the transaction mode and the session default supplied by PGOPTIONS.
		if _, err := f.admin.Exec(ctx, `alter table public.broker_schema_migrations enable row level security;
			create policy observe_versions_authority on public.broker_schema_migrations for select to cipher_serving
			using(session_user='command_serving' and current_user='command_serving'
				and current_setting('transaction_read_only')='on'
				and current_setting('default_transaction_read_only')='on')`); err != nil {
			t.Fatal(err)
		}
		before, ddlBefore := applicationCatalog(t, f.admin), ddlCount()
		out := runBrokerCommand(t, binary, f.servingURL, "http://127.0.0.1:9", 0, versionsCommand)
		if !strings.HasSuffix(strings.TrimSpace(out), "versions: ok") || strings.Contains(out, "listening") {
			t.Fatalf("non-owner read-only versions: %s", out)
		}
		// An authority guard on versions would reject this administrator. The command
		// remains a read-only observer, not a serving or migration authority gate.
		out = runBrokerCommand(t, binary, f.adminURL, "http://127.0.0.1:9", 0, versionsCommand)
		if !strings.HasSuffix(strings.TrimSpace(out), "versions: ok") {
			t.Fatalf("versions incorrectly guarded its observer: %s", out)
		}
		if after := applicationCatalog(t, f.admin); after != before || ddlCount() != ddlBefore {
			t.Fatal("versions changed catalogs or attempted DDL")
		}
	})
	emptyProfiles := profilesFile(t, `{"profiles":[]}`)
	for _, row := range []struct {
		name string
		args []string
		exit int
		want string
	}{
		{"database-rights is offline", []string{databaseRightsCommand}, 0, ""},
		{"profiles check is offline", []string{profilesCommand, profilesCheckCommand, emptyProfiles}, 0, "is valid: 0 profiles and 0 kinds"},
		{"removed command refuses usage", []string{removedAirlockCheckCommand}, 2, "profiles check"},
		{"unknown command refuses usage", []string{"unknown-authority-command"}, 2, `unknown subcommand "unknown-authority-command"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			cmd := migrationCommand(t, binary, "not-a-postgres-dsn", row.args...)
			out, err := cmd.CombinedOutput()
			if exitCodeOf(t, err) != row.exit || !strings.Contains(string(out), row.want) || strings.Contains(string(out), "database sign-in") || strings.Contains(string(out), "listening") {
				t.Fatalf("offline/usage command %v: %v\n%s", row.args, err, out)
			}
			if row.args[0] == databaseRightsCommand {
				want, err := store.DatabaseRightsJSON()
				if err != nil || !bytes.Equal(out, want) {
					t.Fatalf("offline policy differs from the embedded contract: %v", err)
				}
			}
		})
	}
}

// TestServeRefusesARoleThatMayChangeTheSchema starts the real broker as the serving login on a
// fully migrated schema, each row on a cluster of its own, since a row changes cluster-wide roles.
// Each unsafe row gives that login one path to authority over the schema. Its broker must exit
// nonzero with an authority refusal that names the right and the object or role, log no listening
// line, and leave the application catalogs as they were.
func TestServeRefusesARoleThatMayChangeTheSchema(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	for _, row := range []struct {
		name, defect string
		refusal      []string
	}{
		{"direct owner", `alter table public.audit owner to command_serving`, []string{`identity/path "command_serving" has OWNER on `, "public.audit"}},
		{"inherited owner", `grant cipher_migrate to command_serving with inherit true,set false,admin false`, []string{`identity/path "command_serving" has CREATE on database `}},
		{"SET ROLE to owner", `grant cipher_migrate to command_serving with inherit false,set true,admin false`, []string{`identity/path "command_serving" --SET--> "cipher_migrate" has CREATE on database `}},
		{"PUBLIC schema CREATE", `grant create on schema public to public`, []string{`identity/path "command_serving" has CREATE on schema public`}},
		{"direct schema CREATE", `grant create on schema public to command_serving`, []string{`identity/path "command_serving" has CREATE on schema public`}},
		{"database owner", `alter database $database owner to command_serving`, []string{`identity/path "command_serving" has CREATE`, " on database "}},
		{"administrator bypass", `alter role command_serving superuser`, []string{`identity/path "command_serving" has SUPERUSER`}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			f := newCommandAuthorityFixture(t)
			f.migrate(t)
			var database string
			if err := f.admin.QueryRow(t.Context(), `select current_database()`).Scan(&database); err != nil {
				t.Fatal(err)
			}
			if _, err := f.admin.Exec(t.Context(), strings.ReplaceAll(row.defect, "$database", pgx.Identifier{database}.Sanitize())); err != nil {
				t.Fatal(err)
			}
			before := applicationCatalog(t, f.admin)
			broker := serveUntilExitOrListening(t, binary, f.servingURL)
			log := broker.Log()
			select {
			case <-broker.Exited:
			default:
				t.Fatalf("the broker serves as a login that may change the schema:\n%s", log)
			}
			if code := broker.Cmd.ProcessState.ExitCode(); code == 0 || strings.Contains(log, "listening") {
				t.Fatalf("the unsafe broker exited %d; want nonzero with no listening line:\n%s", code, log)
			}
			var refusal string
			if fatal := recordsWith(log, "broker: fatal", nil); len(fatal) == 1 {
				refusal, _ = fatal[0]["error"].(string)
			}
			if !strings.HasPrefix(refusal, "cipher serving authority refused: ") {
				t.Fatalf("the broker's one fatal line is no authority refusal:\n%s", log)
			}
			for _, want := range row.refusal {
				if !strings.Contains(refusal, want) {
					t.Fatalf("the authority refusal %q does not name %q", refusal, want)
				}
			}
			if after := applicationCatalog(t, f.admin); after != before {
				t.Fatalf("the refused broker changed the application catalogs:\nbefore %s\nafter  %s", before, after)
			}
		})
	}
	// A safe login must finish startup and answer health, not merely pass the authority check
	// before failing elsewhere in boot. Serving must leave the application catalogs unchanged.
	t.Run("restricted serving login", func(t *testing.T) {
		t.Parallel()
		f := newCommandAuthorityFixture(t)
		f.migrate(t)
		before := applicationCatalog(t, f.admin)
		broker := serveUntilExitOrListening(t, binary, f.servingURL)
		broker.AwaitListening(t)
		requireHealthy(t, broker.Addr)
		broker.Terminate(t)
		if err := broker.AwaitExit(t); err != nil {
			t.Fatalf("the restricted serving broker did not stop cleanly: %v\n%s", err, broker.Log())
		}
		if after := applicationCatalog(t, f.admin); after != before {
			t.Fatalf("the safe broker changed the application catalogs:\nbefore %s\nafter  %s", before, after)
		}
	})
}

// serveUntilExitOrListening starts binary as a serving broker on databaseURL with the memory
// secret store, and answers it once it has exited or logged that it listens, whichever is first.
func serveUntilExitOrListening(t *testing.T, binary, databaseURL string) *brokerProcess {
	t.Helper()
	secrets := writeTempFile(t, "secrets.json", []byte(`{"secrets":[]}`))
	broker := startBroker(t, brokerOptions{Binary: binary, NoWaitForListening: true, Env: []string{
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_SECRETS_STORE=memory", "BROKER_MEMORY_SECRETS_FILE=" + secrets,
		"BROKER_PUBLIC_URL=http://127.0.0.1:0", "BROKER_LISTEN_ADDR=127.0.0.1:0",
	}})
	testwait.Until(t, "the broker to exit or to log that it listens", func() (string, bool) {
		select {
		case <-broker.Exited:
			return broker.Log(), true
		default:
		}
		_, _, listening := listeningIn(broker.Log())
		return broker.Log(), listening
	})
	return broker
}

// applicationCatalog is what a change of the schema would move in the fixture's database: each
// relation, column, routine, type and trigger of schema public with its owner and ACL, the
// schema's and the database's owner and ACL, every default ACL and the recorded versions.
func applicationCatalog(t *testing.T, admin *pgx.Conn) string {
	t.Helper()
	var snapshot string
	if err := admin.QueryRow(t.Context(), `select jsonb_build_object(
		'relations',(select jsonb_agg(jsonb_build_object('oid',c.oid,'name',c.relname,'kind',c.relkind,'owner',c.relowner,'acl',c.relacl::text[],'options',c.reloptions) order by c.oid)
			from pg_catalog.pg_class c where c.relnamespace='public'::regnamespace),
		'columns',(select jsonb_agg(jsonb_build_object('relation',a.attrelid,'name',a.attname,'type',a.atttypid,'dropped',a.attisdropped,'acl',a.attacl::text[]) order by a.attrelid,a.attnum)
			from pg_catalog.pg_attribute a join pg_catalog.pg_class c on c.oid=a.attrelid where c.relnamespace='public'::regnamespace),
		'routines',(select jsonb_agg(jsonb_build_object('oid',p.oid,'name',p.proname,'owner',p.proowner,'acl',p.proacl::text[],'definer',p.prosecdef,'source',md5(p.prosrc)) order by p.oid)
			from pg_catalog.pg_proc p where p.pronamespace='public'::regnamespace),
		'types',(select jsonb_agg(jsonb_build_object('oid',y.oid,'name',y.typname,'owner',y.typowner,'acl',y.typacl::text[]) order by y.oid)
			from pg_catalog.pg_type y where y.typnamespace='public'::regnamespace),
		'triggers',(select jsonb_agg(jsonb_build_object('relation',g.tgrelid,'name',g.tgname,'function',g.tgfoid,'enabled',g.tgenabled) order by g.oid)
			from pg_catalog.pg_trigger g join pg_catalog.pg_class c on c.oid=g.tgrelid where c.relnamespace='public'::regnamespace),
		'schema',(select jsonb_build_object('owner',n.nspowner,'acl',n.nspacl::text[]) from pg_catalog.pg_namespace n where n.nspname='public'),
		'database',(select jsonb_build_object('owner',d.datdba,'acl',d.datacl::text[]) from pg_catalog.pg_database d where d.datname=current_database()),
		'defaults',(select jsonb_agg(jsonb_build_object('role',d.defaclrole,'schema',d.defaclnamespace,'kind',d.defaclobjtype,'acl',d.defaclacl::text[]) order by d.oid) from pg_catalog.pg_default_acl d),
		'versions',(select jsonb_agg(to_jsonb(v) order by v.version) from public.broker_schema_migrations v))::text`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	return snapshot
}
