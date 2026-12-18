//go:build multiprocess && databaseroles

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testpg/pgcluster"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

// Kernel bind/listen observations cover even a listener bound and closed before
// a log line or network poll could see it. strace is an external native-proof
// prerequisite, never a production bypass or an injected broker implementation.
type roleListening struct {
	SuccessfulBinds int  `json:"successful_binds"`
	ListenCalls     int  `json:"listen_calls"`
	ConnectCalls    int  `json:"connect_calls"`
	Exited          bool `json:"exited"`
}

func roleTracedBinary(t *testing.T, binary string) (string, string) {
	t.Helper()
	strace, err := exec.LookPath("strace")
	if err != nil {
		t.Fatal("native role proof requires strace for complete before-bind observations")
	}
	dir := t.TempDir()
	trace := filepath.Join(dir, "listener-syscalls")
	wrapper := filepath.Join(dir, "traced-broker")
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'" }
	// -D keeps the tracee the caller's direct child; SIGTERM/wait therefore
	// retain startBroker's normal broker lifecycle rather than stopping a tracer.
	body := "#!/bin/sh\nexec " + quote(strace) + " -D -f -q -e trace=bind,listen,connect -o " + quote(trace) + " -- " + quote(binary) + " \"$@\"\n"
	if err := testexec.WriteFile(wrapper, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return wrapper, trace
}

func roleListenerObservation(t *testing.T, path string, wait bool) roleListening {
	t.Helper()
	read := func() roleListening {
		data, err := os.ReadFile(path)
		if err != nil {
			return roleListening{}
		}
		var result roleListening
		for line := range strings.SplitSeq(string(data), "\n") {
			if (strings.Contains(line, "bind(") || strings.Contains(line, "<... bind resumed>")) && strings.HasSuffix(line, "= 0") {
				result.SuccessfulBinds++
			}
			if (strings.Contains(line, "listen(") || strings.Contains(line, "<... listen resumed>")) && strings.HasSuffix(line, "= 0") {
				result.ListenCalls++
			}
			if strings.Contains(line, "connect(") {
				result.ConnectCalls++
			}
			if strings.Contains(line, "+++ exited with") || strings.Contains(line, "+++ killed by") {
				result.Exited = true
			}
		}
		return result
	}
	if !wait {
		return read()
	}
	return testwait.Until(t, "the native bind/listen observer to finish its trace", func() (roleListening, bool) { value := read(); return value, value.Exited })
}

func roleStop(t *testing.T, process *brokerProcess) {
	t.Helper()
	select {
	case <-process.Exited:
		if process.Addr != "" && process.Cmd.ProcessState.ExitCode() != 0 {
			t.Fatal("a broker exited abnormally after listening; not a caught control")
		}
	default:
		process.Terminate(t)
		if err := process.AwaitExit(t); err != nil {
			t.Fatal("a serving broker did not stop cleanly; not a caught control")
		}
	}
	if strings.Contains(process.Log(), "panic:") || strings.Contains(process.Log(), "fatal error:") {
		t.Fatal("target broker crashed; not a caught role control")
	}
}

func roleFourListenerEnv(t *testing.T, in roleInputs) []string {
	t.Helper()
	profiles := filepath.Join(in.fixture, "listeners-profiles.json")
	return append(airlockEnv(t),
		"BROKER_PROFILES_FILE="+profiles,
		"BROKER_EDGE_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_EDGE_URL="+testEdgeURL,
		"BROKER_EDGE_MACHINE_LOGIN_URL="+testEdgeMachineLoginURL,
		"BROKER_SIGNIN_WORKSPACE_DOMAINS="+ciphertest.EdgeWorkspaceDomain,
		"KUBERNETES_SERVICE_HOST=",
	)
}

// roleStart returns a broker after either its actual listening line or its exit.
// Callers must judge healthy/authenticated routes as well as this observation.
func roleStart(t *testing.T, in roleInputs, f approvalFixture, binary, raw, public string, four bool) (*brokerProcess, string) {
	t.Helper()
	traced, path := roleTracedBinary(t, binary)
	env := append(f.baseEnv(raw, public), f.signInEnv()...)
	if four {
		env = append(env, roleFourListenerEnv(t, in)...)
	}
	process := startBroker(t, brokerOptions{Binary: traced, Env: env, NoWaitForListening: true})
	testwait.Until(t, "the supplied broker to exit or name its bound API listener", func() (bool, bool) {
		if addr, boot, ok := listeningIn(process.Log()); ok {
			process.Addr, process.Boot = addr, boot
			return true, true
		}
		select {
		case <-process.Exited:
			return false, true
		default:
			return false, false
		}
	})
	if strings.Contains(process.Log(), "panic:") || strings.Contains(process.Log(), "fatal error:") {
		t.Fatal("target broker crashed; not a caught role control")
	}
	return process, path
}

func roleHTTP(t *testing.T, method, address, path string, headers map[string]string, body io.Reader) (int, map[string]json.RawMessage) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), method, address+path, body)
	if err != nil {
		t.Fatal("construct role HTTP request")
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, nil
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		return response.StatusCode, nil
	}
	var document map[string]json.RawMessage
	_ = json.Unmarshal(data, &document)
	return response.StatusCode, document
}

func roleDDLObserver(t *testing.T, f *roleFixture) {
	t.Helper()
	f.exec(t, `CREATE SCHEMA role_proof_observer;
		CREATE TABLE role_proof_observer.ddl(session_identity name NOT NULL,current_identity name NOT NULL,tag text NOT NULL);
		CREATE TABLE role_proof_observer.versions(session_identity name NOT NULL,current_identity name NOT NULL,version bigint NOT NULL);
		CREATE FUNCTION role_proof_observer.ddl_seen() RETURNS event_trigger LANGUAGE plpgsql AS $fn$ BEGIN
			INSERT INTO role_proof_observer.ddl VALUES(session_user,current_user,tg_tag); END $fn$;
		CREATE EVENT TRIGGER role_proof_ddl ON ddl_command_end EXECUTE FUNCTION role_proof_observer.ddl_seen();
		CREATE FUNCTION role_proof_observer.version_seen() RETURNS trigger LANGUAGE plpgsql AS $fn$ BEGIN
			INSERT INTO role_proof_observer.versions VALUES(session_user,current_user,new.version); RETURN new; END $fn$;
		CREATE TRIGGER role_proof_version AFTER INSERT ON public.broker_schema_migrations FOR EACH ROW EXECUTE FUNCTION role_proof_observer.version_seen();
		GRANT USAGE ON SCHEMA role_proof_observer TO PUBLIC;
		GRANT INSERT ON role_proof_observer.ddl,role_proof_observer.versions TO PUBLIC;
		TRUNCATE role_proof_observer.ddl,role_proof_observer.versions;`)
	roleWriteObserver(t, f)
	f.exec(t, "TRUNCATE role_proof_observer.ddl,role_proof_observer.versions,role_proof_observer.writes")
}

func roleDDLCount(t *testing.T, f *roleFixture) int {
	t.Helper()
	var count int
	if err := f.admin.QueryRow(t.Context(), `select count(*) from role_proof_observer.ddl`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func roleDDLIdentities(t *testing.T, f *roleFixture) []map[string]any {
	t.Helper()
	rows, err := f.admin.Query(t.Context(), `select session_identity::text,current_identity::text,tag,count(*) from role_proof_observer.ddl group by 1,2,3 order by 1,2,3`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var result []map[string]any
	for rows.Next() {
		var session, current, tag string
		var count int
		if err := rows.Scan(&session, &current, &tag, &count); err != nil {
			t.Fatal(err)
		}
		result = append(result, map[string]any{"session_user": session, "current_user": current, "command_tag": tag, "count": count})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func roleCommandIdentity(t *testing.T, f *roleFixture, raw string, readonly bool) map[string]any {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), raw)
	if err != nil {
		return map[string]any{"authenticated": false}
	}
	defer conn.Close(context.Background())
	var session, current, database, options string
	var readOnly bool
	if err := conn.QueryRow(t.Context(), `select session_user::text,current_user::text,current_database(),current_setting('default_transaction_read_only')='on',current_setting('application_name')`).Scan(&session, &current, &database, &readOnly, &options); err != nil {
		t.Fatal(err)
	}
	expectedCurrent := session
	if startup := conn.Config().RuntimeParams["role"]; startup != "" && startup != "none" {
		expectedCurrent = startup
	}
	if session != roleURLUser(t, raw) || current != expectedCurrent || database != f.database || (readonly && !readOnly) {
		t.Fatal("command session identity or read-only PGOPTIONS did not match")
	}
	return map[string]any{"authenticated": true, "session_user": session, "current_user": current, "database": database, "default_transaction_read_only": readOnly, "application_name": options}
}

func roleDevLauncher(t *testing.T, in roleInputs) {
	t.Helper()
	t.Run("actual-dev-broker-launcher", func(t *testing.T) {
		server := pgcluster.Start(t, true)
		work := t.TempDir()
		bin := filepath.Join(work, "prebuilt-tools")
		if err := os.Mkdir(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		adapter := filepath.Join(in.path(t, in.head.Source), "packages/envoy/scripts/database-roles-prebuilt-go.sh")
		data, err := os.ReadFile(adapter)
		if err != nil {
			t.Fatal(err)
		}
		if err := testexec.WriteFile(filepath.Join(bin, "go"), data, 0o700); err != nil {
			t.Fatal(err)
		}
		companions := filepath.Join(work, "companions")
		if err := os.Mkdir(companions, 0o700); err != nil {
			t.Fatal(err)
		}
		for name, path := range in.manifest.Companions {
			data, err := os.ReadFile(in.path(t, path))
			if err != nil {
				t.Fatal(err)
			}
			if err := testexec.WriteFile(filepath.Join(companions, name), data, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		module := filepath.Join(in.path(t, in.target.Source), "packages/envoy")
		cmd := exec.CommandContext(t.Context(), "bash", filepath.Join(module, "scripts/dev-broker.sh"))
		cmd.Dir = module
		cmd.Env = roleDatabaseEnvironment("PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "TMPDIR="+work, "DEV_BROKER_POSTGRES_URL="+server.String(), "DEV_BROKER_BROKER_BIN="+in.path(t, in.target.Broker), "CIPHER_ROLE_COMPANIONS="+companions, "KUBERNETES_SERVICE_HOST=")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		process := cmdtest.Start(t, "actual-converted-dev-broker", cmd)
		// dev-broker has an EXIT cleanup, but Bash defers that cleanup while
		// waiting for its broker. SIGTERM the whole private process group so
		// its children stop before its database is dropped.
		stopped := false
		stop := func() {
			if stopped {
				return
			}
			stopped = true
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
			select {
			case <-process.Exited:
			case <-time.After(stopGrace):
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				testwait.Receive(t, "the dev launcher process group to exit after SIGKILL", process.Exited)
			}
		}
		t.Cleanup(stop)
		var address string
		var exited bool
		testwait.Until(t, "the converted dev-broker launcher to serve or refuse", func() (bool, bool) {
			if value, _, ok := listeningIn(process.Output.String()); ok {
				address = value
				return true, true
			}
			select {
			case <-process.Exited:
				exited = true
				return false, true
			default:
				return false, false
			}
		})
		status := 0
		if address != "" {
			status, _ = roleHTTP(t, http.MethodGet, "http://"+address, "/healthz", nil, nil)
		}
		// The launcher itself exercises authenticated pod-session registration
		// before its ready banner. Require that commit, not just an API bind.
		if !exited && address != "" {
			testwait.Until(t, "the launcher's authenticated exchange-pod registration", func() (bool, bool) {
				text := process.Output.String()
				ready := strings.Contains(text, "registered the exchange pod to write under")
				select {
				case <-process.Exited:
					exited = true
					return ready, true
				default:
					return ready, ready
				}
			})
		}
		registered := strings.Contains(process.Output.String(), "registered the exchange pod to write under")
		launcherLog := process.Output.String()
		if strings.Contains(launcherLog, "panic:") || strings.Contains(launcherLog, "fatal error:") {
			t.Fatal("a dev-launcher child crashed; not a caught role control")
		}
		if in.label == "migration-login-owner" && exited && !(strings.Contains(launcherLog, "42501") || strings.Contains(launcherLog, "3F000") || strings.Contains(launcherLog, "42P01") || strings.Contains(launcherLog, "cipher migration bootstrap required:")) {
			in.e.unknown("dev-launcher", "migration-selector-control-cause", "the launcher fails on omitted migration authority", "launcher failure did not identify the declared role-selection defect")
		}
		observer, err := pgx.Connect(t.Context(), server.String())
		if err != nil {
			t.Fatal("dev launcher observer did not connect")
		}
		defer observer.Close(context.Background())
		var safe bool
		if err := observer.QueryRow(t.Context(), `select count(*)=2 and bool_and(not(rolcanlogin or rolsuper or rolcreatedb or rolcreaterole or rolreplication or rolbypassrls)) from pg_catalog.pg_roles where rolname in('cipher_migrate','cipher_serving')`).Scan(&safe); err != nil {
			t.Fatal(err)
		}
		backends, restricted := roleLauncherBackends(t, observer, safe)
		observed := map[string]any{"health_status": status, "authenticated_registration_committed": registered, "fixed_roles_safe": safe, "restricted_backend_identities": restricted, "backends": backends, "exited_before_ready": exited, "broker_sha256": in.digest(t, in.target.Broker), "launcher_sha256": runtimeBinaryDigest(t, filepath.Join(module, "scripts/dev-broker.sh")), "prebuilt_companions": len(in.manifest.Companions)}
		in.save(t, "dev-launcher/outcome.json", observed)
		in.e.judge("dev-launcher", "native-converted-launcher", !exited && status == 200 && registered && safe && restricted, "actual dev-broker.sh consumes DEV_BROKER_BROKER_BIN, bootstraps/migrates authenticated roles, serves health and registration under observed restricted backend LOGINs, without Docker or scenario builds", observed)
		stop()
		if strings.Contains(process.Output.String(), "panic:") || strings.Contains(process.Output.String(), "fatal error:") {
			t.Fatal("dev-launcher child crashed during shutdown; not a caught control")
		}
	})
}

func roleAssertCommandNoDDL(t *testing.T, in roleInputs, f *roleFixture, property auditProperty, name string, binary string, raw string, args []string, env []string, wantExit int) roleCommandResult {
	t.Helper()
	before := roleDDLCount(t, f)
	traced, path := roleTracedBinary(t, binary)
	cmd := exec.CommandContext(t.Context(), traced, args...)
	environment := roleDatabaseEnvironment
	if len(args) > 0 && (args[0] == endSessionsCommand || args[0] == versionsCommand) {
		environment = roleEnvironment
	}
	cmd.Env = environment(append([]string{"BROKER_DATABASE_URL=" + raw, "BROKER_SIGNIN=off", "BROKER_PUBLIC_URL=http://127.0.0.1:9", "BROKER_SECRETS_STORE=memory", "BROKER_SECRETS_PREFIX=" + testSecretsPrefix, "BROKER_MEMORY_SECRETS_FILE=" + emptyMemoryFile(t)}, env...)...)
	result := roleRun(t, cmd, "")
	listeners := roleListenerObservation(t, path, true)
	after := roleDDLCount(t, f)
	in.e.judge(property, name, result.Exit == wantExit && before == after && listeners.SuccessfulBinds == 0 && listeners.ListenCalls == 0, "expected command exit, configured database identity, no DDL and no listener", map[string]any{"result": result, "ddl_before": before, "ddl_after": after, "listeners": listeners})
	return result
}

func roleCreationArtifact(t *testing.T, in roleInputs, f *roleFixture, name string) {
	t.Helper()
	in.save(t, name, map[string]any{"database": f.database, "schema": "public", "creation_sql": f.creation, "admin_identity": "postgres", "migration_login": f.migration, "serving_login": f.serving, "old_login": f.old, "credential_values_retained": false})
}

func roleDiagnostic(t *testing.T, process *brokerProcess) (bool, string) {
	t.Helper()
	for _, line := range recordsWith(process.Log(), "broker: fatal", nil) {
		if message, ok := line["error"].(string); ok {
			return strings.HasPrefix(message, "cipher serving authority refused:"), message
		}
	}
	return false, ""
}

func roleLauncherBackends(t *testing.T, observer *pgx.Conn, fixedSafe bool) ([]map[string]any, bool) {
	t.Helper()
	if !fixedSafe {
		return nil, false
	}
	rows, err := observer.Query(t.Context(), `select distinct a.datname,a.usename,
		pg_catalog.pg_has_role(r.oid,'cipher_serving','USAGE'),
		pg_catalog.pg_has_role(r.oid,'cipher_migrate','SET'),
		r.rolsuper or r.rolcreaterole or r.rolbypassrls,d.datdba=r.oid
		from pg_catalog.pg_stat_activity a join pg_catalog.pg_roles r on r.oid=a.usesysid
		join pg_catalog.pg_database d on d.oid=a.datid
		where a.backend_type='client backend' and a.datname not in('postgres','template0','template1')
		order by a.datname,a.usename`)
	if err != nil {
		t.Fatal("dev-launcher backend identity observation failed")
	}
	defer rows.Close()
	var result []map[string]any
	restricted := true
	for rows.Next() {
		var database, login string
		var serving, migration, administrator, owner bool
		if err := rows.Scan(&database, &login, &serving, &migration, &administrator, &owner); err != nil {
			t.Fatal(err)
		}
		restricted = restricted && serving && !migration && !administrator && !owner
		result = append(result, map[string]any{"database": database, "session_user": login, "inherits_serving": serving, "can_set_migration": migration, "administrator": administrator, "database_owner": owner})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result, restricted && len(result) > 0
}
