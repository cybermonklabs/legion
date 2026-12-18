//go:build multiprocess && databaseroles

package main

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func roleAuthorityMatrix(t *testing.T, in roleInputs, selected map[string]bool) {
	t.Helper()
	rows := in.rows(t).Authority
	rows = append(rows, roleRow{Name: "migration-login", Diagnostic: "schema", Unsafe: true}, roleRow{Name: "old-privileged-login", SQL: "ALTER TABLE public.audit OWNER TO $old", Diagnostic: "public.audit", Unsafe: true})
	for _, row := range rows {
		t.Run("serving-authority-"+row.Name, func(t *testing.T) {
			f := newRoleFixture(t, in, true)
			roleRequireHeadMigration(t, in, f)
			roleDDLObserver(t, f)
			raw := f.servingURL
			if row.Name == "migration-login" {
				raw = f.migrationURL
			}
			if row.Name == "old-privileged-login" {
				f.oldLogin(t)
				f.exec(t, "GRANT cipher_serving TO "+pgx.Identifier{f.old}.Sanitize()+" WITH INHERIT TRUE,SET TRUE,ADMIN FALSE")
				raw = f.oldURL
			}
			startupRole := ""
			if row.Name == "administrator-selected-safe-role" {
				raw = f.adminURL
				startupRole = "cipher_serving"
			}
			if row.Name == "serving-selected-data-role" {
				startupRole = "cipher_serving"
			}
			if startupRole != "" {
				connection, err := url.Parse(raw)
				if err != nil {
					t.Fatal("authority fixture capability did not parse")
				}
				options := connection.Query()
				options.Set("role", startupRole)
				connection.RawQuery = options.Encode()
				raw = connection.String()
			}
			if row.SQL != "" {
				f.exec(t, f.substitute(row.SQL))
			}
			before := f.capture(t, in, "authority/"+row.Name+"/before")
			api := newApprovalFixture(t)
			public := newFront(t)
			ddlBefore := roleDDLCount(t, f)
			process, trace := roleStart(t, in, api, in.path(t, in.target.Broker), raw, public.URL, true)
			listened := process.Addr != ""
			prefix, diagnostic := roleDiagnostic(t, process)
			named := row.Diagnostic == "" || strings.Contains(diagnostic, row.Diagnostic)
			code := 0
			if !listened {
				code = process.Cmd.ProcessState.ExitCode()
			}
			health, authenticated := 0, false
			if listened {
				public.route(t, process)
				health, _ = roleHTTP(t, http.MethodGet, public.URL, "/healthz", nil, nil)
				// This is a real authenticated caller route, not the absence of a
				// refusal line. It requires the broker's token verifier and data path.
				status, _ := roleHTTP(t, http.MethodGet, public.URL, "/v1/pending?approver=ada%40example.com", map[string]string{"Authorization": "Bearer " + api.dispatchToken(t)}, nil)
				authenticated = status == 200
			}
			// Stop before catalog comparison: background serving rows are data,
			// but no DDL/ACL/version/default mutation is allowed in either branch.
			roleStop(t, process)
			listeners := roleListenerObservation(t, trace, true)
			after := f.capture(t, in, "authority/"+row.Name+"/after")
			unchanged := roleSameCatalog(before, after)
			ok := code != 0 && !listened && prefix && named && listeners.SuccessfulBinds == 0 && listeners.ListenCalls == 0 && unchanged
			if !row.Unsafe {
				ok = listened && health == 200 && authenticated && listeners.SuccessfulBinds >= 4 && listeners.ListenCalls >= 4 && unchanged && roleDDLCount(t, f) == ddlBefore
			}
			observed := map[string]any{"unsafe": row.Unsafe, "exit": code, "listened": listened, "listener_syscalls": listeners, "named_authority_refusal": prefix && named, "health_status": health, "authenticated_route": authenticated, "catalog_unchanged": unchanged, "zero_ddl": roleDDLCount(t, f) == ddlBefore, "login": roleURLUser(t, raw)}
			observed["session_identity"] = roleCommandIdentity(t, f, raw, false)
			observed["startup_role"] = startupRole
			in.save(t, "authority/"+row.Name+"/outcome.json", observed)
			if selected["authority-matrix"] {
				in.e.judge("authority-matrix", row.Name, ok, "reject reachable ownership/CREATE/admin/parameter/provider paths before any bind; safe/inert/authentication-only shapes really serve", observed)
			}
			if selected["guard-before-listen"] {
				in.e.judge("guard-before-listen", row.Name, ok, "unsafe login exits with named authority refusal and zero kernel bind/listen calls; safe login serves all configured endpoints", observed)
			}
			if selected["audit-boundary"] && row.Name == "inherited-owner" {
				if listened {
					// The retained guard-bypass mutant starts with owner membership.
					// A successful DROP TRIGGER is a causal audit-boundary failure.
					roleAuditBoundary(t, in, f, raw, "accepted-owner-membership")
				} else if ok {
					in.e.judge("audit-boundary", "owner-membership-refused", true, "owner-capable serving identity never passes the guard", observed)
				} else {
					in.e.unknown("audit-boundary", "owner-membership-control-witness", "named pre-listener guard refusal, or a live owner-capable process followed by successful DROP TRIGGER", "neither causal observation completed")
				}
			}
		})
	}
	if selected["audit-boundary"] {
		t.Run("restricted-audit-and-independent-trigger", func(t *testing.T) {
			f := newRoleFixture(t, in, true)
			roleRequireHeadMigration(t, in, f)
			roleAuditBoundary(t, in, f, f.servingURL, "restricted-login")
			roleIndependentAuditTrigger(t, in, f)
			// Keep the actual owner-trigger control independent of privilege
			// refusals; rolling it back preserves every later fixture assertion.
			var count int
			if err := f.admin.QueryRow(context.Background(), `select count(*) from pg_catalog.pg_trigger where tgrelid='public.audit'::regclass and not tgisinternal`).Scan(&count); err != nil || count < 1 {
				t.Fatal("independent trigger control removed the audit trigger")
			}
		})
	}
}
