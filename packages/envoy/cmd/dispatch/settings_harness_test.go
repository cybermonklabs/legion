package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/legionacp"
)

func TestHarnessStartupRequiresASeparateReader(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, endpoint, file, want string }{
		{"disabled", "", "/does/not/exist", ""},
		{"configured", "tcp://127.0.0.1:4050", "/dedicated-reader", ""},
		{"missing-reader", "tcp://127.0.0.1:4050", "", harnessReaderDSNSetting},
		{"remote-not-enabled", "tcp://192.0.2.1:4050", "/dedicated-reader", harnessURLSetting},
	} {
		t.Run(row.name, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{harnessURLSetting: row.endpoint, harnessReaderDSNSetting: row.file}))
			if row.want != "" {
				if err == nil || !strings.Contains(err.Error(), row.want) {
					t.Fatalf("want error naming %s, got %v", row.want, err)
				}
				return
			}
			want := row.file
			if row.endpoint == "" {
				want = ""
			}
			if err != nil || boot.HarnessReaderDSNFile != want {
				t.Fatalf("reader path = %q, %v; want %q", boot.HarnessReaderDSNFile, err, want)
			}
		})
	}
}

func TestDispatchOpensTheHarnessReaderOnlyWhenConfigured(t *testing.T) {
	t.Parallel()
	binary := os.Getenv("LEGION_HARNESS_BIN")
	if binary == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("Bazel did not supply the real legion-harness binary")
		}
		t.Skip("set LEGION_HARNESS_BIN to the real legion-harness binary")
	}
	if !filepath.IsAbs(binary) {
		binary = filepath.Join(os.Getenv("TEST_SRCDIR"), binary)
	}
	dispatchSlots.reserve(t, 1)
	database := storetest.Open(t)
	ctx := t.Context()
	harnessURL := storetest.Empty(t)
	migrate := exec.CommandContext(ctx, binary, "migrate", "--postgres-dsn-file", writeFile(t, "harness-admin", harnessURL+"\n"))
	if out, err := migrate.CombinedOutput(); err != nil {
		t.Fatalf("harness migration: %v\n%s", err, out)
	}
	harness, err := pgx.Connect(ctx, harnessURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = harness.Close(context.Background()) })
	login := "c4_reader_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	role := pgx.Identifier{login}.Sanitize()
	if _, err := harness.Exec(ctx, "create role "+role+" login password 'fixture-reader-only'; grant agentsession_reader to "+role); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = harness.Exec(cleanup, "revoke select (servers) on session_mcp_servers from "+role)
		if _, err := harness.Exec(cleanup, "drop role "+role); err != nil {
			t.Error(err)
		}
	})
	parsed, err := url.Parse(harnessURL)
	if err != nil {
		t.Fatal(err)
	}
	parsed.User = url.UserPassword(login, "fixture-reader-only")
	readerFile := writeFile(t, "harness-reader", parsed.String()+"\n")

	connections := func() int {
		var n int
		if err := harness.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and usename = $1`, login).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	dsn := database.Pool.Config().ConnString()
	if _, err := harness.Exec(ctx, "grant select (servers) on session_mcp_servers to "+role); err != nil {
		t.Fatal(err)
	}
	failed := startDispatchProcessWith(t, dsn, dispatchOptions{Env: map[string]string{harnessURLSetting: "tcp://127.0.0.1:4050", harnessReaderDSNSetting: readerFile}})
	failed.WaitExit(t, "a harness reader login that can also read MCP credentials")
	if failed.Cmd.ProcessState.ExitCode() != 1 || !strings.Contains(failed.Output.String(), "least-privilege harness reader") || connections() != 0 {
		t.Fatalf("reader with credential access was not explicitly refused and closed: %s", failed.Output.String())
	}
	if _, err := harness.Exec(ctx, "revoke select (servers) on session_mcp_servers from "+role); err != nil {
		t.Fatal(err)
	}
	off := startDispatchProcessWith(t, dsn, dispatchOptions{Env: map[string]string{harnessReaderDSNSetting: "/missing-reader-must-not-open"}})
	off.waitHealthy(t)
	var token struct{ ID string }
	if err := json.Unmarshal(off.call(t, http.MethodPost, "/api/v1/me/agent-tokens", `{"name":"harness boot fixture","scopes":["person"]}`, http.StatusCreated), &token); err != nil || token.ID == "" {
		t.Fatalf("create the fixture's personal grant: %v", err)
	}
	grant, err := json.Marshal(map[string]any{"Kind": "token", "Login": dispatchTestLogin, "TokenID": token.ID, "Scope": []string{"person"}})
	if err != nil {
		t.Fatal(err)
	}
	run, session, attempt := uuid.New(), uuid.New(), uuid.New()
	issue, artifact := off.createIssue(t)
	if _, err := database.Pool.Exec(ctx, `insert into definitions (id,person,artifact_id,project,words,inputs,started_at,heartbeat_at,attempts)
		values ($1,$2,$3,'STOP','{"startup"}','{}',clock_timestamp(),clock_timestamp(),1)`, run, dispatchTestLogin, artifact); err != nil {
		t.Fatal(err)
	}
	bearer := "dhr_fixture-configured-startup"
	digest := sha256.Sum256([]byte(bearer))
	if _, err := database.Pool.Exec(ctx, `insert into harness_runs(id,kind,ref,session,winning_attempt,bearer_sha256,actor_grant,ends_at)
		values ($1,'define',$2,$3,$4,$5,$6,clock_timestamp()+interval '5 minutes')`, run, run.String(), session, attempt, digest[:], grant); err != nil {
		t.Fatal(err)
	}
	if _, err := harness.Exec(ctx, `insert into sessions(id,root_id,depth,agent,agent_digest,owner,ancestors,create_key,creation_attempt,lease_epoch)
		values ($1,$1,0,'fixture','fixture','service:dispatch','{}',$2,$3,3)`, session, "run:"+run.String(), attempt); err != nil {
		t.Fatal(err)
	}
	if _, err := harness.Exec(ctx, `insert into events(session_id,seq,kind,author,epoch,body)
		values ($1,1,'tool_started','driver',3,'{"call_id":"startup-read"}')`, session); err != nil {
		t.Fatal(err)
	}
	headers := http.Header{"Authorization": {"Bearer " + bearer}, "Accept": {"application/json, text/event-stream"}}
	const list = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	if got := off.send(t, http.MethodPost, "/api/v2/mcp", list, headers); got.status != http.StatusServiceUnavailable || connections() != 0 {
		t.Fatalf("unconfigured Dispatch opened harness service: %s", got)
	}
	stop := func(p *dispatchProcess) {
		if err := p.Cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		p.WaitExit(t, "SIGTERM")
		if code := p.Cmd.ProcessState.ExitCode(); code != 0 {
			t.Fatalf("Dispatch shutdown exited %d: %s", code, p.Output.String())
		}
	}
	stop(off)

	on := startDispatchProcessWith(t, dsn, dispatchOptions{Env: map[string]string{harnessURLSetting: "tcp://127.0.0.1:4050", harnessReaderDSNSetting: readerFile}})
	on.waitHealthy(t)
	got := on.send(t, http.MethodPost, "/api/v2/mcp", list, headers)
	if got.status != http.StatusOK || !strings.Contains(string(got.body), "dispatch_read") || connections() == 0 {
		t.Fatalf("configured Dispatch did not pass the dedicated reader into MCP: %s", got)
	}
	read, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]any{
		"name": "dispatch_read", "arguments": map[string]string{"issue": issue},
		"_meta": map[string]string{legionacp.KeySessionID: session.String(), legionacp.KeyRootSessionID: session.String(), legionacp.KeyToolCallID: "startup-read"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	result := on.send(t, http.MethodPost, "/api/v2/mcp", string(read), headers)
	if result.status != http.StatusOK || !strings.Contains(string(result.body), "Settle at shutdown") {
		t.Fatalf("authorized read did not use the persisted harness call: %s", result)
	}
	stop(on)
	if n := connections(); n != 0 {
		t.Fatalf("Dispatch shutdown left %d harness reader connections", n)
	}

}
