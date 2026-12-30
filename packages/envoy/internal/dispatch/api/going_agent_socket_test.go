package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestTheAgentRepliesToARunAcrossTheServersSocket(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	listener.SetRunSlots(goingagent.RunSlots)
	created := dispatchRequest(t, mux, http.MethodPost, commandBarRuns, goingRunInput{Words: "what changed this week?", Line: agentwire.LineAsk}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("start a run = %d %s", created.Code, created.Body)
	}
	id := decodeBody[struct{ ID string }](t, created).ID
	ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
	defer stop()
	agent := &goingagent.Agent{Wire: agentwire.Client{Path: listener.Path(), Secret: listener.Secret()},
		Log: served.log(), Instance: "socket-witness"}
	ran := make(chan error, 1)
	go func() { ran <- agent.Run(ctx) }()
	var state string
	for ctx.Err() == nil {
		if err := db.Pool.QueryRow(ctx, `select state from going_runs where id = $1`, id).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state != "queued" && state != "working" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	stop()
	if err := <-ran; err != nil {
		t.Errorf("the agent's loop ended with %v", err)
	}
	var reply string
	if err := db.Pool.QueryRow(t.Context(), `select coalesce((select data->>'text' from going_run_events where run_id = $1 and name = 'reply'), '')`, id).Scan(&reply); err != nil {
		t.Fatal(err)
	}
	if state != agentwire.StateDone || reply == "" {
		t.Fatalf("across the socket the run reached %q with the reply %q; want done with a reply", state, reply)
	}
}
