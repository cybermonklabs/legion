package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/modelreplay/dispatchrun"
)

func TestDispatchRunGrantReplay(t *testing.T) {
	if os.Getenv("DISPATCH_TEST_DATABASE_URL") == "" && os.Getenv(os.Getenv("DISPATCH_TEST_DATABASE_URL_FROM")) == "" {
		t.Fatal("C15 replay needs a private DISPATCH_TEST_DATABASE_URL")
	}
	handler, database, _, s := newRegisteredTestServer(t, testServerOptions{})
	harness, reader := mcpHarnessDatabase(t)
	s.deps.HarnessReader = reader
	host := httptest.NewServer(handler)
	defer host.Close()
	token := mintPersonalToken(t, handler, "alice", "model replay source", []string{model.ScopePerson})
	grant := runGrant{Kind: "token", Login: "alice", TokenID: token.ID, Scope: []string{model.ScopePerson}}
	issue := createInteractionIssue(t, handler, "MCP", "Replay a Dispatch run", "Trace input.")
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprintf("late=%t", late), func(t *testing.T) {
			ctx := t.Context()
			run := uuid.New()
			var root uuid.UUID
			var attempt [3]uuid.UUID
			var bearer [3]string
			lastStarter := 0
			starter := func(p int) string { return fmt.Sprintf("replay-starter-%d", p) }
			dispatchrun.Trace(t, late, func(step dispatchrun.Step) error {
				switch step.Op {
				case "init":
					mcpSQL(t, database.Pool, `insert into definitions (id,person,artifact_id,project,words,inputs,started_at,heartbeat_at,attempts)
						values ($1,'alice',$2,'MCP','{"trace"}','{}',clock_timestamp(),clock_timestamp(),1)`, run, issue.PrimaryArtifactID)
					if err := s.createHarnessRun(ctx, run, "define", run.String(), grant, time.Now().Add(time.Minute)); err != nil {
						return err
					}
				case "claim":
					lastStarter = step.Pod
					mcpClaimRun(t, s, run, starter(step.Pod), true)
					mcpClaimRun(t, s, run, starter(3-step.Pod), false)
				case "mint":
					var err error
					attempt[step.Arg], bearer[step.Arg], err = s.beginHarnessRunAttempt(ctx, run, starter(step.Pod))
					if err != nil {
						return err
					}
					if _, err = s.harnessRunForBearer(ctx, bearer[step.Arg]); err == nil {
						return fmt.Errorf("mint activated an uncommitted attempt")
					}
				case "expire":
					mcpSQL(t, database.Pool, `update harness_runs set consumer_expires_at=clock_timestamp()-interval '1 second' where id=$1`, run)
					mcpClaimRun(t, s, run, starter(lastStarter), false)
				case "start":
					// The client replay exercises the real gateway's first-insert rule. Here its
					// durable receipt is the boundary input to Dispatch's production lookup.
					if root == uuid.Nil {
						root = mcpCommitRunRoot(t, harness, run, attempt[step.Arg], "service:dispatch")
					}
					got, err := s.lookupHarnessRunSession(ctx, run)
					if err != nil || got.ID != root || got.Attempt == nil || *got.Attempt != attempt[step.Root] {
						return fmt.Errorf("root lookup %+v: %v", got, err)
					}
					if step.Terminals != 0 {
						if _, err := s.recoverHarnessRunSession(ctx, run, starter(lastStarter)); !errors.Is(err, errHarnessRunNotOwned) {
							return fmt.Errorf("late receipt tried to revive a terminal attempt: %v", err)
						}
					}
				case "bind":
					got, err := s.recoverHarnessRunSession(ctx, run, starter(step.Pod))
					if err != nil || got != root || got == uuid.Nil {
						return fmt.Errorf("recovery bound %s, want %s: %v", got, root, err)
					}
				case "probe":
					status, body := mcpHTTP(t, host, http.MethodPost, mcpPath, bearer[step.Arg], `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
					want := http.StatusUnauthorized
					if step.Allowed {
						want = http.StatusOK
					}
					if status != want {
						return fmt.Errorf("MCP decision %d, want %d: %s", status, want, body)
					}
				case "terminal":
					if err := s.endHarnessRun(ctx, run, starter(step.Pod)); err != nil {
						return err
					}
					if err := s.endHarnessRun(ctx, run, starter(step.Pod)); !errors.Is(err, errHarnessRunNotOwned) {
						return fmt.Errorf("terminal replay was not refused: %v", err)
					}
				case "send", "crash", "input", "duplicate", "finish", "sweep", "closed":
					// Crossing a process or harness boundary must not mutate this row's grant.
				default:
					return fmt.Errorf("unhandled replay action %q", step.Op)
				}
				var owner, state string
				var winner, bound *uuid.UUID
				var pending int
				if err := database.Pool.QueryRow(ctx, `select case when consumer_expires_at > clock_timestamp()
					then coalesce(consumer, '') else '' end, state, winning_attempt, session,
					(select count(*) from harness_run_attempts where run_id=$1) from harness_runs where id=$1`, run).
					Scan(&owner, &state, &winner, &bound, &pending); err != nil {
					return err
				}
				wantOwner := ""
				if step.Lease != 0 {
					wantOwner = starter(step.Lease)
				}
				if owner != wantOwner || ((state == "ended") != (step.Terminals != 0)) {
					return fmt.Errorf("row owner=%q state=%q, model owner=%q terminals=%d", owner, state, wantOwner, step.Terminals)
				}
				if step.Bound == 0 && (winner != nil || bound != nil) || step.Bound != 0 &&
					(winner == nil || *winner != attempt[step.Bound] || bound == nil || *bound != root) {
					return fmt.Errorf("row binding winner=%v session=%v, model attempt=%d", winner, bound, step.Bound)
				}
				if (step.Terminals != 0 || step.Bound != 0) && pending != 0 {
					return fmt.Errorf("%d unused attempts survived bind or revocation", pending)
				}
				return nil
			})
		})
	}
}
