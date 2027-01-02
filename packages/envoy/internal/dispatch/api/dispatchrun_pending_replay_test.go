package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/legionsession"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/modelreplay/dispatchrun"
)

type replayCloseTransport struct {
	legionsession.Client
	send func(context.Context, uuid.UUID, string) error
}

func (f replayCloseTransport) Close(ctx context.Context, session uuid.UUID, key string) error {
	return f.send(ctx, session, key)
}

func TestDispatchRunPendingEndReplay(t *testing.T) {
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" && os.Getenv(os.Getenv("DISPATCH_TEST_DATABASE_URL_FROM")) == "" {
		t.Fatal("C15 pending-end replay needs a private DISPATCH_TEST_DATABASE_URL")
	}
	handler, database, _, s := newRegisteredTestServer(t, testServerOptions{})
	host := httptest.NewServer(handler)
	defer host.Close()
	harness, reader := mcpHarnessDatabase(t)
	s.deps.HarnessReader = reader
	token := mintPersonalToken(t, handler, "alice", "pending replay source", []string{model.ScopePerson})
	grant := runGrant{Kind: "token", Login: "alice", TokenID: token.ID, Scope: []string{model.ScopePerson}}
	issue := createInteractionIssue(t, handler, "MCP", "Replay a pending run end", "Trace input.")
	run := uuid.New()
	ctx := t.Context()
	var attempt, sid uuid.UUID
	var bearer string
	var requests int
	const starter = "pending-replay-starter"

	// Close acknowledges only an inserted close request. The harness replay
	// exercises the real transport and driver; here the model chooses when the
	// corresponding session end reaches the read-only provenance boundary.
	s.deps.HarnessSessions = replayCloseTransport{send: func(ctx context.Context, got uuid.UUID, key string) error {
		if got != sid || sid == uuid.Nil || key != "run-end:"+run.String() {
			return fmt.Errorf("wrong Close destination: %s key=%q", got, key)
		}
		requests++
		_, err := harness.Exec(ctx, `insert into events (session_id, seq, kind, author, epoch, actor, body)
			values ($1,1,'close_requested','gateway',3,'service:dispatch',jsonb_build_object('delivery_id',$2::text))`, sid, key)
		return err
	}}
	dispatchrun.Trace(t, true, func(step dispatchrun.Step) error {
		switch step.Op {
		case "init":
			mcpSQL(t, database.Pool, `insert into definitions (id,person,artifact_id,project,words,inputs,started_at,heartbeat_at,attempts)
				values ($1,'alice',$2,'MCP','{"trace"}','{}',clock_timestamp(),clock_timestamp(),1)`, run, issue.PrimaryArtifactID)
			if err := s.createHarnessRun(ctx, run, "define", run.String(), grant, time.Now().Add(time.Minute)); err != nil {
				return err
			}
		case "claim":
			mcpClaimRun(t, s, run, starter, true)
		case "mint":
			var err error
			attempt, bearer, err = s.beginHarnessRunAttempt(ctx, run, starter)
			if err != nil {
				return err
			}
		case "send":
			// A Start can arrive after this worker has lost authority.
		case "terminal":
			if err := s.requestHarnessRunEnd(ctx, run, "replay"); err != nil {
				return err
			}
		case "start":
			sid = mcpCommitRunRoot(t, harness, run, attempt, "service:dispatch")
		case "probe":
			status, body := mcpHTTP(t, host, http.MethodPost, mcpPath, bearer, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
			if step.Allowed || status != http.StatusUnauthorized {
				return fmt.Errorf("late bearer decision: HTTP %d %s; want 401", status, body)
			}
		case "sweep":
			mcpSQL(t, database.Pool, `update harness_runs set end_retry_at=clock_timestamp() where id=$1 and end_state='pending'`, run)
			if err := s.sweepHarnessRunEnds(ctx); err != nil {
				return err
			}
		case "closed":
			mcpSQL(t, harness, `insert into events (session_id, seq, kind, author, epoch, body)
				values ($1,2,'session_ended','driver',3,'{}'::jsonb)`, sid)
		default:
			return fmt.Errorf("unhandled pending-end replay action %q", step.Op)
		}
		if step.Terminals == 0 {
			return nil
		}
		var ended, pending bool
		var request, complete *int64
		if err := database.Pool.QueryRow(ctx, `select state='ended', end_state='pending', end_request_seq, end_completed_seq
			from harness_runs where id=$1`, run).Scan(&ended, &pending, &request, &complete); err != nil {
			return err
		}
		if !ended || pending != step.PendingEnd {
			return fmt.Errorf("terminal row ended=%v pending=%v, model pending=%v", ended, pending, step.PendingEnd)
		}
		if step.Root == 0 && (request != nil || requests != 0) {
			return fmt.Errorf("missing root was treated as a delivered Close")
		}
		if step.Phase == "closing" && (request == nil || *request != 1 || complete != nil || requests != 1) {
			return fmt.Errorf("Close ack discharged the obligation or wrote the wrong receipt: request=%v completion=%v calls=%d", request, complete, requests)
		}
		if !step.PendingEnd && (request == nil || *request != 1 || complete == nil || *complete != 2 || requests != 1) {
			return fmt.Errorf("confirmation lacks the durable request and end pair: request=%v completion=%v calls=%d", request, complete, requests)
		}
		if !step.PendingEnd {
			t.Logf("confirmed late root: close_requested key=run-end:%s seq=%d, session_ended seq=%d, late bearer HTTP 401, Close calls=%d",
				run, *request, *complete, requests)
		}
		return nil
	})
}
