package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/legionacp"
)

func mcpHTTP(t *testing.T, server *httptest.Server, method, path, bearer, body string) (int, []byte) {
	t.Helper()
	return mcpHTTPWith(t, server, method, path, bearer, body, nil)
}

func mcpHTTPWith(t *testing.T, server *httptest.Server, method, path, bearer, body string, headers http.Header) (int, []byte) {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, bytes.NewBufferString(body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Content-Type", "application/json")
	for name, values := range headers {
		for _, value := range values {
			r.Header.Add(name, value)
		}
	}
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, data
}

type withoutMCPRoute struct{ *http.ServeMux }

func (control withoutMCPRoute) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	if pattern != "POST "+mcpPath {
		control.ServeMux.HandleFunc(pattern, handler)
	}
}

func TestMCPRejectsUnauthenticatedHTTP(t *testing.T) {
	t.Parallel()
	handler, _, deps := newTestServer(t, testServerOptions{})
	if os.Getenv("DISPATCH_MCP_OMIT_ROUTE_CONTROL") == "1" {
		control := withoutMCPRoute{http.NewServeMux()}
		register(control, t.Context(), deps)
		handler = control
	}
	host := httptest.NewServer(handler)
	defer host.Close()
	status, body := mcpHTTP(t, host, http.MethodPost, "/api/v2/mcp", "", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated MCP: got %d %s, want 401", status, body)
	}
}

func mcpHarnessDatabase(t *testing.T) (*pgxpool.Pool, *pgxpool.Pool) {
	t.Helper()
	server := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if source := os.Getenv("DISPATCH_TEST_DATABASE_URL_FROM"); source != "" && os.Getenv(source) != "" {
		server = os.Getenv(source)
	}
	dsn := testdb.DatabaseOn(t, server, "", "dispatch_mcp_log")
	pool, err := pgxpool.New(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	const migrations = "packages/daemon/internal/agentsession/sessionlog/migrations"
	dir := filepath.Join("..", "..", "..", "..", "..", migrations)
	if root := os.Getenv("TEST_SRCDIR"); root != "" {
		dir = filepath.Join(root, os.Getenv("TEST_WORKSPACE"), migrations)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.up.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no harness migrations in %s: %v", dir, err)
	}
	for _, file := range files {
		sql, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), string(sql)); err != nil {
			t.Fatalf("%s: %v", filepath.Base(file), err)
		}
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, "set role agentsession_reader")
		return err
	}
	reader, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reader.Close)
	return pool, reader
}

func mcpSQL(t *testing.T, conn interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, stmt string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(t.Context(), stmt, args...); err != nil {
		t.Fatal(err)
	}
}

func mcpSessionFixture(t *testing.T, pool *pgxpool.Pool, source *uuid.UUID, oneTurn bool) uuid.UUID {
	t.Helper()
	id := uuid.New()
	mcpSQL(t, pool, `insert into sessions (id,root_id,depth,agent,agent_digest,owner,ancestors,lease_epoch,fork_session,fork_seq,one_turn)
		values ($1,$1,0,'fixture','fixture','service:daemon','{}',3,$2,case when $2::uuid is not null then 1 end,$3)`, id, source, oneTurn)
	return id
}

func mcpStartFixture(t *testing.T, pool *pgxpool.Pool, id uuid.UUID, seq int, call string, epoch int) {
	t.Helper()
	mcpSQL(t, pool, `insert into events(session_id,seq,kind,author,epoch,body) values
		($1,$2,'tool_started','driver',$3,jsonb_build_object('call_id',$4::text))`, id, seq, epoch, call)
}

func mcpCallFixture(t *testing.T, name string, session, root uuid.UUID, call string, args any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
		"name": name, "arguments": args, "_meta": map[string]string{legionacp.KeySessionID: session.String(), legionacp.KeyRootSessionID: root.String(), legionacp.KeyToolCallID: call},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func requireMCPResult(t *testing.T, status int, body []byte, wantError bool) struct {
	Meta    map[string]string `json:"_meta"`
	IsError bool              `json:"isError"`
	Content []struct {
		Text string `json:"text"`
	} `json:"content"`
} {
	t.Helper()
	var reply struct {
		Result *struct {
			Meta    map[string]string `json:"_meta"`
			IsError bool              `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &reply) != nil || reply.Result == nil || reply.Result.IsError != wantError || len(reply.Result.Content) != 1 {
		t.Fatalf("MCP tool result HTTP %d %s; want one tool result (error=%v)", status, body, wantError)
	}
	return *reply.Result
}

func TestMCPBearerOnlyForItsRunAndSession(t *testing.T) {
	t.Parallel()
	handler, database, _, s := newRegisteredTestServer(t, testServerOptions{})
	harness, reader := mcpHarnessDatabase(t)
	s.deps.HarnessReader = reader
	host := httptest.NewServer(handler)
	defer host.Close()
	issue := createInteractionIssue(t, handler, "MCP", "A real Dispatch record for MCP", "The visible contents.")
	token := mintPersonalToken(t, handler, "alice", "mcp run", []string{model.ScopePerson})
	grant := runGrant{Kind: "token", Login: "alice", TokenID: token.ID, Scope: []string{model.ScopePerson}}
	ref := uuid.NewString()
	mcpSQL(t, database.Pool, `insert into definitions (id,person,artifact_id,project,words,inputs,started_at,heartbeat_at,attempts)
		values ($1,'alice',$2,'MCP','{"visible contents"}','{}',clock_timestamp(),clock_timestamp(),1)`, ref, issue.PrimaryArtifactID)
	run, bearer, session := mcpBoundRunFixture(t, s, harness, "define", ref, grant)
	other := mcpSessionFixture(t, harness, nil, false)
	mcpStartFixture(t, harness, session, 1, "read-live", 3)
	mcpStartFixture(t, harness, session, 2, "read-stale", 2)
	mcpStartFixture(t, harness, other, 1, "read-live", 3)
	for _, tc := range []struct {
		name          string
		session, root uuid.UUID
		call          string
		want          int
	}{
		{"right session", session, session, "read-live", 200},
		{"different session", other, other, "read-live", 401},
		{"wrong root", session, other, "read-live", 401},
		{"missing start", session, session, "read-missing", 409},
		{"stale epoch", session, session, "read-stale", 409},
	} {
		body := mcpCallFixture(t, "dispatch_read", tc.session, tc.root, tc.call, map[string]string{"issue": issue.Key})
		status, result := mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, body)
		if status != tc.want {
			t.Fatalf("%s: got HTTP %d %s, want %d", tc.name, status, result, tc.want)
		}
		if status == 200 && !strings.Contains(requireMCPResult(t, status, result, false).Content[0].Text, "A real Dispatch record") {
			t.Fatalf("the mounted issue read did not return the fixture: %s", result)
		}
	}
	list := `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`
	status, listed := mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, list)
	var tools struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if status != 200 || json.Unmarshal(listed, &tools) != nil {
		t.Fatalf("list: %d %s", status, listed)
	}
	var names []string
	for _, tool := range tools.Result.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"dispatch_read", "dispatch_search", "record_definitions"}) {
		t.Fatalf("define tool set = %v", names)
	}
	status, result := mcpHTTP(t, host, http.MethodGet, "/api/v1/issues", bearer, "")
	if status != 401 {
		t.Fatalf("run bearer reached non-MCP route: %d %s", status, result)
	}
	mcpSQL(t, database.Pool, `update projects set owner='bob',visibility='private' where key='MCP'`)
	mcpSQL(t, database.Pool, `insert into project_access (project_key, principal_kind, principal, added_by)
		values ('MCP','person','alice','{"kind":"user","id":"bob"}')`)
	read := mcpCallFixture(t, "dispatch_read", session, session, "read-live", map[string]string{"issue": issue.Key})
	status, result = mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, read)
	requireMCPResult(t, status, result, false)
	mcpSQL(t, database.Pool, `delete from project_access where project_key='MCP' and principal_kind='person' and principal='alice'`)
	status, result = mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, read)
	refused := requireMCPResult(t, status, result, true)
	if strings.Contains(refused.Content[0].Text, "A real Dispatch record") {
		t.Fatalf("the next scoped read disclosed a private issue after access was revoked: %s", result)
	}
	mcpSQL(t, database.Pool, `update agent_tokens set revoked_at=now() where id=$1`, token.ID)
	status, result = mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, list)
	if status != 401 || !strings.Contains(string(result), "revoked") {
		t.Fatalf("revoked source token: %d %s", status, result)
	}
	mcpSQL(t, database.Pool, `update agent_tokens set revoked_at=null where id=$1`, token.ID)
	if err := s.endHarnessRun(t.Context(), run, "test-starter"); err != nil {
		t.Fatal(err)
	}
	status, result = mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, list)
	if status != 401 {
		t.Fatalf("ended run bearer reached MCP: %d %s", status, result)
	}
}

func TestMCPWriteGoesThroughRequestKeys(t *testing.T) {
	t.Parallel()
	host := httptest.NewUnstartedServer(nil)
	defer host.Close()
	origin := "http://" + host.Listener.Addr().String()
	rig := newBrokerTokenRig(t, func(options *ciphertoken.Options) { options.Origins = []string{origin} })
	harness, reader := mcpHarnessDatabase(t)
	rig.served.deps.HarnessReader = reader
	issue := createInteractionIssue(t, rig.handler, "MCP", "A real Dispatch write to the issue", "")
	host.Config.Handler = rig.handler
	host.Start()
	caller := newBrokerCaller(t)
	token := liveNamedToken(caller.jkt)
	session := mcpSessionFixture(t, harness, nil, false)
	token.Session = session.String()
	token.Projects = []string{"MCP"}
	const secret = "mcp-broker-fixture"
	rig.broker.Says(secret, token)
	post := func(sid, root uuid.UUID, call, words string) (int, []byte) {
		proof := caller.caller.Signed(t, http.MethodPost, origin+mcpPath, secret)
		return mcpHTTPWith(t, host, http.MethodPost, mcpPath, "", mcpCallFixture(t, "dispatch_comment", sid, root, call, map[string]string{
			"issue": issue.Key, "body": words,
		}), proof.Header)
	}
	fork := mcpSessionFixture(t, harness, &session, true)
	mcpSQL(t, harness, `insert into events(session_id,seq,kind,author,epoch,body)
		values($1,1,'turn_started','driver',3,'{"kind":"assigned","turn":1}')`, fork)
	mcpStartFixture(t, harness, fork, 2, "reply-1", 3)
	const words = "MCP reached the mounted comment route once."
	status, body := post(fork, fork, "reply-1", words)
	requireMCPResult(t, status, body, false)
	status, body = post(fork, fork, "reply-1", words)
	replayed := requireMCPResult(t, status, body, false)
	if replayed.Meta["Idempotency-Replayed"] != "?1" {
		t.Fatalf("repeat did not replay from the mounted key: %s", body)
	}
	status, body = post(fork, fork, "reply-1", "Changed words under the same call")
	bad := requireMCPResult(t, status, body, true)
	if !strings.Contains(bad.Content[0].Text, "KEY_REUSED") && !strings.Contains(strings.ToLower(bad.Content[0].Text), "key-reused") {
		t.Fatalf("changed request did not hit the existing key conflict: %s", body)
	}
	for _, wrong := range []uuid.UUID{mcpSessionFixture(t, harness, &session, false), mcpSessionFixture(t, harness, nil, true)} {
		mcpStartFixture(t, harness, wrong, 1, "reply-1", 3)
		status, body = post(wrong, wrong, "reply-1", words)
		if status != 401 {
			t.Fatalf("invalid answer fork accepted: %d %s", status, body)
		}
	}
	var n int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from comments where issue_key=$1 and body=$2`, issue.Key, words).Scan(&n); err != nil || n != 1 {
		t.Fatalf("want exactly one stored comment, got %d (%v)", n, err)
	}
	var key string
	if err := rig.database.Pool.QueryRow(t.Context(), `select idempotency_key from request_keys where idempotency_key='mcp:reply-1'`).Scan(&key); err != nil {
		t.Fatalf("no stored MCP request key: %v", err)
	}
}

func TestMCPRunToolsLandOnlyTheBoundResult(t *testing.T) {
	t.Parallel()
	handler, db, _, s := newRegisteredTestServer(t, testServerOptions{rewriteDefine: &RewriteDefine{}})
	harness, reader := mcpHarnessDatabase(t)
	s.deps.HarnessReader = reader
	host := httptest.NewServer(handler)
	defer host.Close()
	issue := createInteractionIssue(t, handler, "MCP", "Run tool fixture", "The selected words appear here.")
	token := mintPersonalToken(t, handler, "alice", "tool run", []string{model.ScopePerson})
	grant := runGrant{Kind: "token", Login: "alice", TokenID: token.ID, Scope: []string{model.ScopePerson}}
	start := func(kind, ref string) (uuid.UUID, string, uuid.UUID) {
		return mcpBoundRunFixture(t, s, harness, kind, ref, grant)
	}
	t.Run("unfinished Definition", func(t *testing.T) {
		id := uuid.NewString()
		mcpSQL(t, db.Pool, `insert into definitions (id,person,artifact_id,project,words,inputs,started_at,heartbeat_at,attempts)
			values ($1,'alice',$2,'MCP','{"selected words"}','{}',clock_timestamp(),clock_timestamp(),1)`, id, issue.PrimaryArtifactID)
		_, bearer, sid := start("define", id)
		mcpStartFixture(t, harness, sid, 1, "def-1", 3)
		mcpStartFixture(t, harness, sid, 2, "def-2", 3)
		input := mcpDefinitionsInput{Definitions: []reviewer.Definition{{Words: "selected words", Meaning: "The words in the fixture.", Links: []string{}}}}
		call := mcpCallFixture(t, "record_definitions", sid, sid, "def-1", input)
		status, body := mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, call)
		requireMCPResult(t, status, body, false)
		status, body = mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, call)
		if status != http.StatusUnauthorized {
			t.Fatalf("terminal definition accepted same-key replay: %d %s", status, body)
		}
		input.Definitions[0].Meaning = "A second call must not change the definition."
		status, body = mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, mcpCallFixture(t, "record_definitions", sid, sid, "def-2", input))
		if status != http.StatusUnauthorized {
			t.Fatalf("terminal definition accepted a fresh tool call: %d %s", status, body)
		}
		status, body = mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, mcpCallFixture(t, "dispatch_read", sid, sid, "def-2", map[string]string{"issue": issue.Key}))
		if status != http.StatusUnauthorized {
			t.Fatalf("terminal definition authorized a read: %d %s", status, body)
		}
		var meaning string
		err := db.Pool.QueryRow(t.Context(), `select definitions -> 0 ->> 'meaning' from definitions where id=$1 and finished_at is not null`, id).Scan(&meaning)
		if err != nil || meaning != "The words in the fixture." {
			t.Fatalf("terminal definition = %q (%v)", meaning, err)
		}
	})
	t.Run("revocation before a blocked write commits", func(t *testing.T) {
		id := uuid.NewString()
		mcpSQL(t, db.Pool, `insert into definitions (id,person,artifact_id,project,words,inputs,started_at,heartbeat_at,attempts)
			values ($1,'alice',$2,'MCP','{"selected words"}','{}',clock_timestamp(),clock_timestamp(),1)`, id, issue.PrimaryArtifactID)
		run, bearer, sid := start("define", id)
		mcpStartFixture(t, harness, sid, 1, "def-held", 3)
		mcpStartFixture(t, harness, sid, 2, "def-after-revoke", 3)
		holder, err := db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(t.Context())
		mcpSQL(t, holder, `select id from definitions where id=$1 for update`, id)
		input := mcpDefinitionsInput{Definitions: []reviewer.Definition{{Words: "selected words", Meaning: "Must not land after revocation.", Links: []string{}}}}
		body := mcpCallFixture(t, "record_definitions", sid, sid, "def-held", input)
		type reply struct {
			status int
			body   []byte
		}
		first := make(chan reply, 1)
		go func() {
			status, data := mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, body)
			first <- reply{status, data}
		}()
		storetest.WaitForLockWaiters(t, holder, 1)
		var admitted bool
		if err := db.Pool.QueryRow(t.Context(), `select exists (select 1 from request_keys
			where idempotency_key='mcp:def-held' and status is null)`).Scan(&admitted); err != nil || !admitted {
			t.Fatalf("no admitted MCP write waiting under its request key: %v", err)
		}
		if err := s.endHarnessRun(t.Context(), run, "test-starter"); err != nil {
			t.Fatal(err)
		}
		status, data := mcpHTTP(t, host, http.MethodPost, mcpPath, bearer,
			mcpCallFixture(t, "record_definitions", sid, sid, "def-after-revoke", input))
		if status != http.StatusUnauthorized {
			t.Fatalf("a fresh write reached the revoked run: %d %s", status, data)
		}
		if err := holder.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		select {
		case result := <-first:
			requireMCPResult(t, result.status, result.body, true)
		case <-t.Context().Done():
			t.Fatal("the admitted write did not answer after the lock was released")
		}
		var untouched bool
		if err := db.Pool.QueryRow(t.Context(), `select finished_at is null from definitions where id=$1`, id).Scan(&untouched); err != nil || !untouched {
			t.Fatalf("the admitted write landed after run revocation: %v", err)
		}
		// Leave no unfinished fixture for the recovery sweep cases below.
		mcpSQL(t, db.Pool, `delete from definitions where id=$1`, id)
	})
	t.Run("rewrite preserves options", func(t *testing.T) {
		ask := createChangeableAsk(t, handler, issue.Key)
		rewriteID := uuid.New()
		original := reviewer.Text{Kind: reviewer.KindAsk, Body: ask.Question, Options: ask.Options, Multiple: ask.Multiple}
		mcpSQL(t, db.Pool, `insert into ask_rewrites (ask_id, run, state, asked_by, original, heartbeat_at)
			values ($1,$2,'rewriting',$3,$4,now())`, ask.ID, rewriteID, model.Actor{Kind: "user", ID: "alice"},
			model.TextWording{Body: ask.Question, Options: ask.Options, Multiple: ask.Multiple})
		run, bearer, sid := start("rewrite", ask.ID)
		if err := s.setHarnessRewriteBasis(t.Context(), run, "test-starter", harnessRewriteBasis{Run: rewriteID, Original: original}); err != nil {
			t.Fatal(err)
		}
		mcpStartFixture(t, harness, sid, 1, "rewrite-bad", 3)
		mcpStartFixture(t, harness, sid, 2, "rewrite-good", 3)
		bad := mcpRewriteInput{Body: "Should we release?", Options: []model.AskOption{}, Multiple: ask.Multiple}
		status, body := mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, mcpCallFixture(t, "submit_rewrite", sid, sid, "rewrite-bad", bad))
		requireMCPResult(t, status, body, true)
		var question string
		read := func() string {
			t.Helper()
			if err := db.Pool.QueryRow(t.Context(), `select question from asks where id=$1`, ask.ID).Scan(&question); err != nil {
				t.Fatal(err)
			}
			return question
		}
		if got := read(); got != ask.Question {
			t.Fatalf("preserve refusal changed the question: %q", got)
		}
		proposal := mcpRewriteInput{Body: "Should we ship this release?", Options: ask.Options, Multiple: ask.Multiple}
		call := mcpCallFixture(t, "submit_rewrite", sid, sid, "rewrite-good", proposal)
		status, body = mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, call)
		requireMCPResult(t, status, body, false)
		status, body = mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, call)
		if status != http.StatusUnauthorized {
			t.Fatalf("a finished rewrite with no pending refine accepted replay: %d %s", status, body)
		}
		if got := read(); got != proposal.Body {
			t.Fatalf("valid rewrite did not land: %q", got)
		}
	})

	setupRefine := func(t *testing.T) (model.Ask, uuid.UUID, string, uuid.UUID, harnessRewriteBasis) {
		t.Helper()
		ask := createChangeableAsk(t, handler, issue.Key)
		runID := uuid.New()
		original := reviewer.Text{Kind: reviewer.KindAsk, Body: ask.Question, Options: ask.Options, Multiple: ask.Multiple}
		mcpSQL(t, db.Pool, `insert into ask_rewrites (ask_id, run, state, asked_by, original, heartbeat_at)
			values ($1,$2,'rewriting',$3,$4,now())`, ask.ID, runID, model.Actor{Kind: "user", ID: "alice"},
			model.TextWording{Body: ask.Question, Options: ask.Options, Multiple: ask.Multiple})
		run, bearer, sid := mcpBoundRunFixture(t, s, harness, "rewrite", ask.ID, grant)
		basis := harnessRewriteBasis{Run: runID, Original: original}
		if err := s.setHarnessRewriteBasis(t.Context(), run, "test-starter", basis); err != nil {
			t.Fatal(err)
		}
		mcpStartFixture(t, harness, sid, 1, "rewrite-initial", 3)
		mcpStartFixture(t, harness, sid, 2, "rewrite-refine-a", 3)
		mcpStartFixture(t, harness, sid, 3, "rewrite-refine-b", 3)
		mcpStartFixture(t, harness, sid, 4, "rewrite-refine-forged", 3)
		initial := mcpRewriteInput{Body: "Should we ship this release?", Options: ask.Options, Multiple: ask.Multiple}
		status, body := mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, mcpCallFixture(t, "submit_rewrite", sid, sid, "rewrite-initial", initial))
		var saved struct {
			EditedAt string `json:"edited_at"`
		}
		if err := json.Unmarshal([]byte(requireMCPResult(t, status, body, false).Content[0].Text), &saved); err != nil || saved.EditedAt == "" {
			t.Fatalf("first rewrite did not return a committed edit timestamp: %s (%v)", body, err)
		}
		basis.AppliedAt, basis.SideAnswer = saved.EditedAt, "Please make it clear that this question asks about the current release."
		return ask, run, bearer, sid, basis
	}
	refineArgs := func(ask model.Ask, text string) mcpRewriteInput {
		return mcpRewriteInput{Body: text, Options: ask.Options, Multiple: ask.Multiple}
	}
	t.Run("refine rejects forged basis and competing writes", func(t *testing.T) {
		ask, run, bearer, sid, basis := setupRefine(t)
		forged := basis
		at, err := time.Parse(time.RFC3339Nano, basis.AppliedAt)
		if err != nil {
			t.Fatal(err)
		}
		forged.AppliedAt = at.Add(-time.Minute).Format(time.RFC3339Nano)
		if err := s.setHarnessRewriteBasis(t.Context(), run, "test-starter", forged); err == nil {
			t.Fatal("a forged edit timestamp established a refinement")
		}
		forgedRequest := mcpCallFixture(t, "submit_rewrite", sid, sid, "rewrite-refine-forged", map[string]any{
			"body": "Should we ship this release now?", "options": ask.Options, "multiple": ask.Multiple, "applied_at": forged.AppliedAt,
		})
		status, body := mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, forgedRequest)
		if status != http.StatusUnauthorized {
			t.Fatalf("MCP arguments established their own refinement basis: %d %s", status, body)
		}
		if err := s.setHarnessRewriteBasis(t.Context(), run, "test-starter", basis); err != nil {
			t.Fatal(err)
		}
		status, body = mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, forgedRequest)
		requireMCPResult(t, status, body, true)
		type outcome struct {
			status int
			body   []byte
		}
		outcomes := make(chan outcome, 2)
		start := make(chan struct{})
		for _, candidate := range []struct{ call, question string }{
			{"rewrite-refine-a", "Should we ship this release now?"},
			{"rewrite-refine-b", "Should we ship this release soon?"},
		} {
			call := mcpCallFixture(t, "submit_rewrite", sid, sid, candidate.call, refineArgs(ask, candidate.question))
			go func() {
				<-start
				status, body := mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, call)
				outcomes <- outcome{status, body}
			}()
		}
		close(start)
		succeeded := 0
		for range 2 {
			select {
			case result := <-outcomes:
				if result.status == http.StatusUnauthorized {
					continue
				}
				var decoded struct {
					Result *struct {
						IsError bool `json:"isError"`
					} `json:"result"`
				}
				if result.status != http.StatusOK || json.Unmarshal(result.body, &decoded) != nil || decoded.Result == nil {
					t.Fatalf("competing refinement did not return a tool result or terminal refusal: %d %s", result.status, result.body)
				}
				if !decoded.Result.IsError {
					succeeded++
				}
			case <-t.Context().Done():
				t.Fatal("competing refinement did not answer")
			}
		}
		var question string
		var refined bool
		if err := db.Pool.QueryRow(t.Context(), `select a.question, w.refined_at is not null from asks a
			join ask_rewrites w on w.ask_id=a.id where a.id=$1`, ask.ID).Scan(&question, &refined); err != nil {
			t.Fatal(err)
		}
		if succeeded != 1 || !refined || (question != "Should we ship this release now?" && question != "Should we ship this release soon?") {
			t.Fatalf("competing refinements: successes=%d refined=%v question=%q", succeeded, refined, question)
		}
	})
	for _, check := range []struct{ name, terminalSQL string }{
		{"replacement rewrite revokes its old feature grant", `update ask_rewrites set run=gen_random_uuid(), state='rewriting', finished_at=null where ask_id=$1`},
		{"closed ask revokes refinement", `update asks set state='resolved',resolution='{}'::jsonb where id=$1`},
	} {
		t.Run(check.name, func(t *testing.T) {
			ask, run, bearer, sid, basis := setupRefine(t)
			if err := s.setHarnessRewriteBasis(t.Context(), run, "test-starter", basis); err != nil {
				t.Fatal(err)
			}
			read := mcpCallFixture(t, "dispatch_read", sid, sid, "rewrite-refine-a", map[string]string{"issue": issue.Key})
			status, body := mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, read)
			requireMCPResult(t, status, body, false)
			mcpSQL(t, db.Pool, check.terminalSQL, ask.ID)
			status, body = mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, read)
			if status != http.StatusUnauthorized {
				t.Fatalf("a terminal rewrite authorized a read: %d %s", status, body)
			}
			write := mcpCallFixture(t, "submit_rewrite", sid, sid, "rewrite-refine-a", refineArgs(ask, "Should we ship this release now?"))
			status, body = mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, write)
			if status != http.StatusUnauthorized {
				t.Fatalf("a terminal rewrite authorized refinement: %d %s", status, body)
			}
		})
	}
	for _, name := range []string{"define sweep attempt limit refuses MCP", "define stream expiry refuses MCP"} {
		t.Run(name, func(t *testing.T) {
			id := uuid.NewString()
			mcpSQL(t, db.Pool, `insert into definitions (id,person,artifact_id,project,words,inputs,started_at,heartbeat_at,attempts)
				values ($1,'alice',$2,'MCP','{"selected words"}','{}',clock_timestamp(),clock_timestamp(),1)`, id, issue.PrimaryArtifactID)
			run, bearer, sid := mcpBoundRunFixture(t, s, harness, "define", id, grant)
			mcpStartFixture(t, harness, sid, 1, "define-terminal-read", 3)
			call := mcpCallFixture(t, "dispatch_read", sid, sid, "define-terminal-read", map[string]string{"issue": issue.Key})
			status, body := mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, call)
			requireMCPResult(t, status, body, false)
			if name == "define sweep attempt limit refuses MCP" {
				mcpSQL(t, db.Pool, `update definitions set attempts=$2, heartbeat_at=now()-interval '1 day' where id=$1`, id, definitionAttempts)
				if err := s.resumeStoppedDefinitions(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else {
				mcpSQL(t, db.Pool, `update definitions set started_at=now()-interval '1 day',heartbeat_at=now()-interval '1 day' where id=$1`, id)
				status, body = mcpHTTP(t, host, http.MethodGet, "/api/v2/definitions/"+id+"/stream", token.Token, "")
				if status != http.StatusOK {
					t.Fatalf("definition stream HTTP %d: %s", status, body)
				}
			}
			var finished, pendingEnd bool
			if err := db.Pool.QueryRow(t.Context(), `select d.finished_at is not null and d.failure is not null,
				r.state='ended' and r.end_state='pending' and r.session = $3
				from definitions d join harness_runs r on r.ref=d.id::text where d.id=$1 and r.id=$2`, id, run, sid).Scan(&finished, &pendingEnd); err != nil {
				t.Fatal(err)
			}
			if !finished || !pendingEnd {
				t.Fatalf("terminal transaction did not also revoke and enqueue Close: terminal=%v end pending=%v", finished, pendingEnd)
			}
			// Plant a stale grant to keep testing the independent feature predicate.
			mcpSQL(t, db.Pool, `update harness_runs set state='open',ends_at=now()+interval '1 minute' where id=$1`, run)
			if _, err := s.actorForGrant(t.Context(), grant); err != nil {
				t.Fatalf("source credential died before the terminal admission check: %v", err)
			}
			status, body = mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, call)
			if status != http.StatusUnauthorized {
				t.Fatalf("a terminal definition authorized a read: %d %s", status, body)
			}
		})
	}
}

func mcpCommitRunRoot(t *testing.T, harness *pgxpool.Pool, run, attempt uuid.UUID, owner string) uuid.UUID {
	t.Helper()
	session := uuid.New()
	mcpSQL(t, harness, `insert into sessions (id,root_id,depth,agent,agent_digest,owner,ancestors,create_key,creation_attempt,lease_epoch)
		values ($1,$1,0,'fixture','fixture',$2,'{}',$3,$4,3)`, session, owner, "run:"+run.String(), attempt)
	return session
}

func mcpClaimRun(t *testing.T, s *server, run uuid.UUID, starter string, want bool) {
	t.Helper()
	if got, err := s.claimHarnessRunStarter(t.Context(), run, starter); err != nil || got != want {
		t.Fatalf("claim for %s = %v (%v), want %v", starter, got, err, want)
	}
}

func mcpBoundRunFixture(t *testing.T, s *server, harness *pgxpool.Pool, kind, ref string, grant runGrant) (uuid.UUID, string, uuid.UUID) {
	t.Helper()
	run := uuid.MustParse(ref)
	if kind == "rewrite" {
		if err := s.deps.Store.Pool.QueryRow(t.Context(), `select run from ask_rewrites where ask_id=$1`, ref).Scan(&run); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.createHarnessRun(t.Context(), run, kind, ref, grant, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	mcpClaimRun(t, s, run, "test-starter", true)
	attempt, bearer, err := s.beginHarnessRunAttempt(t.Context(), run, "test-starter")
	if err != nil {
		t.Fatal(err)
	}
	want := mcpCommitRunRoot(t, harness, run, attempt, "service:dispatch")
	if got, err := s.recoverHarnessRunSession(t.Context(), run, "test-starter"); err != nil || got != want {
		t.Fatalf("bound session %s (%v), want %s", got, err, want)
	}
	return run, bearer, want
}

func TestMCPRecoveryBindsOnlyTheCommittedAttempt(t *testing.T) {
	t.Parallel()
	handler, database, _, s := newRegisteredTestServer(t, testServerOptions{})
	harness, reader := mcpHarnessDatabase(t)
	s.deps.HarnessReader = reader
	host := httptest.NewServer(handler)
	defer host.Close()
	token := mintPersonalToken(t, handler, "alice", "recovery source", []string{model.ScopePerson})
	grant := runGrant{Kind: "token", Login: "alice", TokenID: token.ID, Scope: []string{model.ScopePerson}}
	issue := createInteractionIssue(t, handler, "MCP", "A live recovery feature record", "Selected words appear here.")
	create := func(t *testing.T) uuid.UUID {
		t.Helper()
		run := uuid.New()
		mcpSQL(t, database.Pool, `insert into definitions (id,person,artifact_id,project,words,inputs,started_at,heartbeat_at,attempts)
			values ($1,'alice',$2,'MCP','{"selected words"}','{}',clock_timestamp(),clock_timestamp(),1)`, run, issue.PrimaryArtifactID)
		if err := s.createHarnessRun(t.Context(), run, "define", run.String(), grant, time.Now().Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		mcpClaimRun(t, s, run, "old-starter", true)
		return run
	}
	mint := func(t *testing.T, run uuid.UUID, starter string) (uuid.UUID, string) {
		t.Helper()
		attempt, bearer, err := s.beginHarnessRunAttempt(t.Context(), run, starter)
		if err != nil {
			t.Fatal(err)
		}
		return attempt, bearer
	}
	requireList := func(t *testing.T, bearer string, want int) {
		t.Helper()
		status, body := mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
		if status != want {
			t.Fatalf("grant HTTP %d %s, want %d", status, body, want)
		}
	}
	expire := func(t *testing.T, run uuid.UUID) {
		t.Helper()
		mcpSQL(t, database.Pool, `update harness_runs set consumer_expires_at=now()-interval '1 second' where id=$1`, run)
	}
	for _, which := range []string{"old wins", "new wins"} {
		t.Run(which, func(t *testing.T) {
			run := create(t)
			first, firstBearer := mint(t, run, "old-starter")
			requireList(t, firstBearer, 401)
			mcpCommitRunRoot(t, harness, run, first, "service:other")
			if _, err := s.recoverHarnessRunSession(t.Context(), run, "old-starter"); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("wrong-owner root reached recovery: %v", err)
			}
			mcpClaimRun(t, s, run, "new-starter", false)
			expire(t, run)
			mcpClaimRun(t, s, run, "new-starter", true)
			second, secondBearer := mint(t, run, "new-starter")
			requireList(t, secondBearer, 401)
			winner, winnerBearer, loserBearer := first, firstBearer, secondBearer
			if which == "new wins" {
				winner, winnerBearer, loserBearer = second, secondBearer, firstBearer
			}
			root := mcpCommitRunRoot(t, harness, run, winner, "service:dispatch")
			if _, err := s.recoverHarnessRunSession(t.Context(), run, "old-starter"); err == nil {
				t.Fatal("expired starter bound a grant")
			}
			for range 2 {
				if got, err := s.recoverHarnessRunSession(t.Context(), run, "new-starter"); err != nil || got != root {
					t.Fatalf("recovery = %s (%v), want %s", got, err, root)
				}
			}
			requireList(t, winnerBearer, 200)
			requireList(t, loserBearer, 401)
			var pending int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from harness_run_attempts where run_id=$1`, run).Scan(&pending); err != nil || pending != 0 {
				t.Fatalf("pending attempt hashes = %d (%v)", pending, err)
			}
		})
	}
	t.Run("dead before Start", func(t *testing.T) {
		run := create(t)
		first, deadBearer := mint(t, run, "old-starter")
		expire(t, run)
		mcpClaimRun(t, s, run, "new-starter", true)
		if _, err := s.recoverHarnessRunSession(t.Context(), run, "new-starter"); !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("expected no root after the starter died: %v", err)
		}
		second, bearer := mint(t, run, "new-starter")
		root := mcpCommitRunRoot(t, harness, run, second, "service:dispatch")
		if got, err := s.recoverHarnessRunSession(t.Context(), run, "new-starter"); err != nil || got != root {
			t.Fatalf("new attempt after pre-Start crash: %s (%v)", got, err)
		}
		requireList(t, bearer, 200)
		requireList(t, deadBearer, 401)
		if first == second {
			t.Fatal("two starters shared an attempt UUID")
		}
	})
	t.Run("late root after revocation", func(t *testing.T) {
		run := create(t)
		first, bearer := mint(t, run, "old-starter")
		if err := s.endHarnessRun(t.Context(), run, "old-starter"); err != nil {
			t.Fatal(err)
		}
		late := mcpCommitRunRoot(t, harness, run, first, "service:dispatch")
		if got, err := s.lookupHarnessRunSession(t.Context(), run); err != nil || got.ID != late {
			t.Fatalf("late root unavailable for cleanup: %+v (%v)", got, err)
		}
		if _, err := s.recoverHarnessRunSession(t.Context(), run, "old-starter"); err == nil {
			t.Fatal("recovery revived an ended grant")
		}
		requireList(t, bearer, 401)
	})
}
