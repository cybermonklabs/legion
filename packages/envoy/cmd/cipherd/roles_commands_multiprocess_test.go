//go:build multiprocess && databaseroles

package main

import (
	"context"
	"net/url"
	"os/exec"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func roleCommandClasses(t *testing.T, in roleInputs) {
	t.Helper()
	t.Run("every-database-command-class", func(t *testing.T) {
		f := newRoleFixture(t, in, true)
		roleRequireHeadMigration(t, in, f)
		roleDDLObserver(t, f)
		binary := in.path(t, in.target.Broker)
		profiles := profilesFile(t, `{"profiles":[]}`)
		for _, row := range []struct {
			name string
			args []string
			exit int
		}{
			{"database-rights", []string{databaseRightsCommand}, 0},
			{"profiles-check", []string{"profiles", "check", profiles}, 0},
			{"removed-airlock-check", []string{"airlock-check"}, 2},
			{"unknown", []string{"role-proof-unknown-command"}, 2},
		} {
			traced, trace := roleTracedBinary(t, binary)
			cmd := exec.CommandContext(t.Context(), traced, row.args...)
			cmd.Env = roleDatabaseEnvironment("BROKER_DATABASE_URL=postgres://offline-command-must-not-connect.invalid/db", "BROKER_SIGNIN=invalid")
			before := roleDDLCount(t, f)
			result := roleRun(t, cmd, "")
			listeners := roleListenerObservation(t, trace, true)
			policyEqual := true
			if row.name == "database-rights" {
				policyEqual = roleBytesEqualFile(t, []byte(result.text), in.path(t, in.target.Inventory))
			}
			in.e.judge("command-authority", row.name, result.Exit == row.exit && policyEqual && listeners.SuccessfulBinds == 0 && listeners.ListenCalls == 0 && listeners.ConnectCalls == 0 && before == roleDDLCount(t, f), "offline/usage command reads no database configuration, connects nowhere, binds nothing and writes no DDL", map[string]any{"command": row.name, "exit": result.Exit, "listeners": listeners, "canonical_inventory_equal": policyEqual})
		}
		roleVersionsReadOnly(t, in, f, binary)
		// Real operator statements are observed in the database by session_user
		// and current_user, as well as by their committed business/audit effects.
		for _, raw := range []string{f.adminURL, f.migrationURL} {
			f.exec(t, `insert into public.browser_sessions(secret_hash,login,issuer,subject,expires_at) values(decode(repeat('ab',32),'hex'),'unsafe-role-proof@example.com','https://signin.example','unsafe-command-proof',now()+interval '1 hour') on conflict do nothing`)
			before := roleOperatorState(t, f)
			for _, args := range [][]string{{endSessionsCommand, "unsafe-role-proof@example.com"}, {revokeDispatchSignInsCommand}} {
				result := roleAssertCommandNoDDL(t, in, f, "command-authority", "unsafe-"+roleURLUser(t, raw)+"-"+args[0], binary, raw, args, nil, 1)
				in.e.judge("command-authority", "unsafe-guard-"+roleURLUser(t, raw)+"-"+args[0], result.Exit != 0 && result.AuthorityPrefix, "same authority guard refuses both operator commands before their data write", result)
			}
			after := roleOperatorState(t, f)
			in.e.judge("command-authority", "unsafe-writes-unchanged-"+roleURLUser(t, raw), before == after, "unsafe owner/migration LOGINs change no session, credential, token or audit state", map[string]any{"unchanged": before == after})
		}
		f.exec(t, `insert into public.browser_sessions(secret_hash,login,issuer,subject,expires_at) values(decode(repeat('cd',32),'hex'),'role-proof@example.com','https://signin.example','safe-command-proof',now()+interval '1 hour')`)
		beforeDDL := roleDDLCount(t, f)
		end := roleOperator(t, binary, f.servingURL, endSessionsCommand, "role-proof@example.com")
		var sessions int
		if err := f.admin.QueryRow(t.Context(), `select count(*) from public.browser_sessions where login='role-proof@example.com'`).Scan(&sessions); err != nil {
			t.Fatal(err)
		}
		revoked := roleRevokeDispatchRows(t, in, binary, f.servingURL, f, "command-class")
		writes := roleWriteIdentities(t, f)
		identities := true
		seenDelete, seenUpdate := false, false
		for _, write := range writes {
			if write["session_user"] != f.serving {
				continue
			}
			identities = identities && write["current_user"] == f.serving
			seenDelete = seenDelete || write["operation"] == "DELETE" && write["relation"] == "browser_sessions"
			seenUpdate = seenUpdate || write["operation"] == "UPDATE" && write["relation"] == "launcher_credentials"
		}
		in.e.judge("command-authority", "restricted-operator-commits", roleOperatorSucceeded(end) && sessions == 0 && revoked && identities && seenDelete && seenUpdate && beforeDDL == roleDDLCount(t, f), "both real write commands authenticate as restricted serving, commit intended state/audit/token changes, execute zero DDL and bind no listener", map[string]any{"end_sessions_command": end, "matching_sessions_after": sessions, "dispatch_revocation_state_and_audit": revoked, "write_identities": writes, "zero_ddl": beforeDDL == roleDDLCount(t, f)})
		in.save(t, "commands/write-identities.json", writes)
	})
}

// roleVersionsReadOnlyOptions are the startup options the versions command and its independent
// identity probe both run with.
const roleVersionsReadOnlyOptions = "-c default_transaction_read_only=on -c application_name=role-proof-versions-readonly"

func roleVersionsReadOnly(t *testing.T, in roleInputs, f *roleFixture, binary string) {
	t.Helper()
	before := f.capture(t, in, "commands/versions-before")
	ddlBefore := roleDDLCount(t, f)
	hold, err := f.admin.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(context.Background())
	if _, err := hold.Exec(t.Context(), `lock table public.broker_schema_migrations in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	traced, path := roleTracedBinary(t, binary)
	cmd := exec.CommandContext(t.Context(), traced, versionsCommand)
	cmd.Env = roleEnvironment("BROKER_DATABASE_URL="+f.servingURL, "PGOPTIONS="+roleVersionsReadOnlyOptions, "BROKER_SIGNIN=off", "BROKER_PUBLIC_URL=http://127.0.0.1:9", "BROKER_SECRETS_STORE=memory", "BROKER_SECRETS_PREFIX="+testSecretsPrefix, "BROKER_MEMORY_SECRETS_FILE="+emptyMemoryFile(t))
	process := cmdtest.Start(t, "real-readonly-versions", cmd)
	observer, err := pgx.Connect(t.Context(), f.adminURL)
	if err != nil {
		t.Fatal("versions independent observer did not connect")
	}
	defer observer.Close(context.Background())
	var identity, database, application, query string
	testwait.Until(t, "the real versions command's read-only SELECT to reach its intended non-owner database", func() (bool, bool) {
		err := observer.QueryRow(t.Context(), `select usename,datname,application_name,query from pg_catalog.pg_stat_activity where datname=$1 and application_name='role-proof-versions-readonly' and `+lockwaittest.Waiting, f.database).Scan(&identity, &database, &application, &query)
		if err == nil {
			return true, true
		}
		select {
		case <-process.Exited:
			t.Fatal("versions exited before its required authenticated/read-only connection was observed")
		default:
		}
		return false, false
	})
	if err := hold.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the real versions command to finish after its observed SELECT", process.Exited)
	code := process.Cmd.ProcessState.ExitCode()
	listeners := roleListenerObservation(t, path, true)
	after := f.capture(t, in, "commands/versions-after")
	isSelect := strings.Contains(strings.ToLower(query), "select") && !strings.Contains(strings.ToLower(query), "set role")
	in.e.judge("command-authority", "versions-readonly-pgoptions", code == 0 && identity == f.serving && database == f.database && application == "role-proof-versions-readonly" && isSelect && roleSameCatalog(before, after) && roleDDLCount(t, f) == ddlBefore && listeners.SuccessfulBinds == 0 && listeners.ListenCalls == 0, "versions preserves read-only PGOPTIONS, authenticates as the configured non-owner, reads recorded history, writes no DDL/history, and binds nothing", map[string]any{"exit": code, "session_user": identity, "database": database, "PGOPTIONS_application_name_observed": application, "recorded_query_is_select": isSelect, "catalog_unchanged": roleSameCatalog(before, after), "listeners": listeners, "output_sha256": exportDigest([]byte(process.Output.String()))})
	// Independently exercise the exact same read-only startup options; this
	// connection cannot inherit any migration-role selector from the command.
	parsed, err := url.Parse(f.servingURL)
	if err != nil {
		t.Fatal("serving URL did not parse")
	}
	// testdb.DatabaseURL keeps the URL's other pairs byte for byte; url.Values.Encode would write
	// each space of the options as a plus, which pgx passes on as a plus.
	probe := roleCommandIdentity(t, f, testdb.DatabaseURL(*parsed, f.database, "options="+url.PathEscape(roleVersionsReadOnlyOptions)), true)
	in.save(t, "commands/versions-identity.json", probe)
	in.e.judge("command-authority", "versions-readonly-identity", probe["authenticated"] == true, "an independent connection with the same read-only startup options authenticates as the configured non-owner on a read-only default", probe)
}

func roleWriteObserver(t *testing.T, f *roleFixture) {
	t.Helper()
	f.exec(t, `create table role_proof_observer.writes(session_identity name,current_identity name,relation_name text,operation text);
		grant insert on role_proof_observer.writes to public;
		create function role_proof_observer.write_seen() returns trigger language plpgsql as $fn$ begin
		insert into role_proof_observer.writes values(session_user,current_user,tg_table_name,tg_op);
		if tg_op='DELETE' then return old; end if; return new; end $fn$;
		create trigger role_proof_browser_write after delete on public.browser_sessions for each row execute function role_proof_observer.write_seen();
		create trigger role_proof_credential_write after update on public.launcher_credentials for each row execute function role_proof_observer.write_seen();`)
}

func roleWriteIdentities(t *testing.T, f *roleFixture) []map[string]any {
	t.Helper()
	rows, err := f.admin.Query(t.Context(), `select session_identity::text,current_identity::text,relation_name,operation,count(*) from role_proof_observer.writes group by 1,2,3,4 order by 1,2,3,4`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var result []map[string]any
	for rows.Next() {
		var session, current, relation, operation string
		var count int
		if err := rows.Scan(&session, &current, &relation, &operation, &count); err != nil {
			t.Fatal(err)
		}
		result = append(result, map[string]any{"session_user": session, "current_user": current, "relation": relation, "operation": operation, "count": count})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func roleOperatorState(t *testing.T, f *roleFixture) string {
	t.Helper()
	var state string
	if err := f.admin.QueryRow(t.Context(), `select jsonb_build_object('browser_sessions',(select count(*) from public.browser_sessions),'revoked_credentials',(select count(*) from public.launcher_credentials where revoked_at is not null),'live_access',(select count(*) from public.oauth_access_tokens where active),'live_refresh',(select count(*) from public.oauth_refresh_tokens where active),'audit',(select count(*) from public.audit))::text`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}
