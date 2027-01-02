package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/legionsession"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

type c10CloseFixture struct {
	legionsession.Client
	calls []string
	close func(context.Context, uuid.UUID, string) error
}

func (f *c10CloseFixture) Close(ctx context.Context, sid uuid.UUID, key string) error {
	f.calls = append(f.calls, key)
	return f.close(ctx, sid, key)
}

func TestHarnessTerminalDefinitionClosesTheSameRootAfterRetry(t *testing.T) {
	t.Parallel()
	handler, db, _, s := newRegisteredTestServer(t, testServerOptions{})
	harness, reader := mcpHarnessDatabase(t)
	s.deps.HarnessReader = reader
	issue := createInteractionIssue(t, handler, "MCP", "Terminal Define", "A local closure fixture.")
	id := uuid.NewString()
	mcpSQL(t, db.Pool, `insert into definitions (id,person,artifact_id,project,words,inputs,started_at,heartbeat_at,attempts)
		values ($1,'alice',$2,'MCP','{"closure"}','{}',now(),now(),1)`, id, issue.PrimaryArtifactID)
	token := mintPersonalToken(t, handler, "alice", "closure", []string{model.ScopePerson})
	run, bearer, sid := mcpBoundRunFixture(t, s, harness, "define", id, runGrant{Kind: "token", Login: "alice", TokenID: token.ID, Scope: []string{model.ScopePerson}})
	host := httptest.NewServer(handler)
	defer host.Close()
	mcpStartFixture(t, harness, sid, 1, "define-result", 3)
	input := mcpDefinitionsInput{Definitions: []reviewer.Definition{{Words: "closure", Meaning: "A durable end.", Links: []string{}}}}
	status, body := mcpHTTP(t, host, http.MethodPost, mcpPath, bearer,
		mcpCallFixture(t, "record_definitions", sid, sid, "define-result", input))
	requireMCPResult(t, status, body, false)
	var queued bool
	if err := db.Pool.QueryRow(t.Context(), `select state='ended' and end_state='pending' and end_request_seq is null
		from harness_runs where id=$1`, run).Scan(&queued); err != nil || !queued {
		t.Fatalf("terminal tool commit lost its pending Close: queued=%v error=%v", queued, err)
	}
	fixture := &c10CloseFixture{}
	fixture.close = func(ctx context.Context, got uuid.UUID, key string) error {
		if got != sid || key != "run-end:"+run.String() {
			t.Fatalf("close targeted %s/%s", got, key)
		}
		if len(fixture.calls) == 1 {
			return legionsession.ErrQuarantined
		}
		mcpSQL(t, harness, `insert into events(session_id,seq,kind,author,epoch,actor,body)
			values ($1,2,'close_requested','gateway',3,'service:dispatch',jsonb_build_object('delivery_id',$2::text)),
			($1,3,'session_ended','driver',3,null,'{}'::jsonb)`, sid, key)
		mcpSQL(t, harness, `update sessions set state='ended' where id=$1`, sid)
		return legionsession.ErrDisconnected
	}
	s.deps.HarnessSessions = fixture
	for range 2 {
		if err := s.sweepHarnessRunEnds(t.Context()); err != nil {
			t.Fatal(err)
		}
		var pending bool
		if err := db.Pool.QueryRow(t.Context(), `select end_state='pending' from harness_runs where id=$1`, run).Scan(&pending); err != nil || !pending {
			t.Fatalf("unconfirmed Close was prematurely accepted: pending=%v error=%v", pending, err)
		}
		mcpSQL(t, db.Pool, `update harness_runs set end_retry_at=now()-interval '1 second' where id=$1`, run)
	}
	if err := s.sweepHarnessRunEnds(t.Context()); err != nil {
		t.Fatal(err)
	}
	if status, body := mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); status != http.StatusUnauthorized {
		t.Fatalf("the closed run authorized MCP: %d %s", status, body)
	}
	var confirmed bool
	if err := db.Pool.QueryRow(t.Context(), `select end_state='confirmed' and end_request_seq=2 and end_completed_seq=3 from harness_runs where id=$1`, run).Scan(&confirmed); err != nil || !confirmed || len(fixture.calls) != 2 {
		t.Fatalf("terminal end after retry: confirmed=%v calls=%v error=%v", confirmed, fixture.calls, err)
	}
}

func TestDefineRecoveryWaitsForLiveHarnessStarterWithoutSpendingAttempts(t *testing.T) {
	t.Parallel()
	handler, db, _, s := newRegisteredTestServer(t, testServerOptions{rewriteDefine: &RewriteDefine{}})
	issue := createInteractionIssue(t, handler, "MCP", "Define starter lease", "Harbour lease fixture.")
	token := mintPersonalToken(t, handler, "alice", "lease owner", []string{model.ScopePerson})
	grant := runGrant{Kind: "token", Login: "alice", TokenID: token.ID, Scope: []string{model.ScopePerson}}
	for _, phase := range []string{"expiry permits retry", "feature deadline wins"} {
		t.Run(phase, func(t *testing.T) {
			run := uuid.New()
			mcpSQL(t, db.Pool, `insert into definitions (id,person,artifact_id,project,words,inputs,started_at,heartbeat_at,attempts)
				values ($1,'alice',$2,'MCP','{"harbour"}','{}',now()-interval '20 seconds',now()-interval '16 seconds',1)`, run, issue.PrimaryArtifactID)
			if err := s.createHarnessRun(t.Context(), run, "define", run.String(), grant, time.Now().Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			mcpClaimRun(t, s, run, "original-starter", true)
			for range 3 {
				if err := s.resumeDefinition(t.Context(), run.String(), "alice"); err != nil {
					t.Fatal(err)
				}
			}
			var attempt int
			var finished bool
			read := func(want int, terminal bool) {
				t.Helper()
				if err := db.Pool.QueryRow(t.Context(), `select attempts,finished_at is not null from definitions where id=$1`, run).Scan(&attempt, &finished); err != nil {
					t.Fatal(err)
				}
				if attempt != want || finished != terminal {
					t.Fatalf("recovery attempts=%d terminal=%v, want %d/%v", attempt, finished, want, terminal)
				}
			}
			read(1, false)
			if phase == "feature deadline wins" {
				mcpSQL(t, db.Pool, `update definitions set started_at=now()-interval '1 day' where id=$1`, run)
				if err := s.resumeDefinition(t.Context(), run.String(), "alice"); err != nil {
					t.Fatal(err)
				}
				read(1, true)
				var pending bool
				if err := db.Pool.QueryRow(t.Context(), `select state='ended' and end_state='pending' from harness_runs where id=$1`, run).Scan(&pending); err != nil || !pending {
					t.Fatalf("deadline had no atomic pending end: %v (%v)", pending, err)
				}
				return
			}
			mcpSQL(t, db.Pool, `update harness_runs set consumer_expires_at=now()-interval '1 second' where id=$1`, run)
			stale := definitionRun{id: run.String(), person: "alice", attempt: 1, harness: true, starter: "original-starter"}
			if err := s.finishDefinition(t.Context(), stale, reviewer.Defined{}, "expired worker must not land"); !errors.Is(err, errHarnessRunNotOwned) {
				t.Fatalf("expired starter reached the failure transaction: %v", err)
			}
			read(1, false)
			if err := s.resumeDefinition(t.Context(), run.String(), "alice"); err != nil {
				t.Fatal(err)
			}
			read(2, false)
		})
	}
}
