package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestGoingWorkerWritesRefuseARevokedGrantWithALiveLease(t *testing.T) {
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	id := startCommandBarRun(t, handler, "alice")
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "going-revoked-writer"})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("claim = %+v, %v; want %s", claim.Run, err, id)
	}
	token := claim.Run.LeaseToken
	step := agentwire.StepRequest{Run: id, LeaseToken: token, Step: 1,
		Kind: agentwire.StepModel, Body: json.RawMessage(`{}`)}
	if _, err := client.Step(t.Context(), step); err != nil {
		t.Fatal(err)
	}
	seedExec(t, database, "revoke the grant without changing the lease", `delete from going_run_grants where run_id=$1`, id)
	seedExec(t, database, "keep the original lease valid", `update going_runs set lease_ends_at=clock_timestamp()+interval '5 minutes' where id=$1`, id)
	step.Step++
	_, err = client.Step(t.Context(), step)
	requireAgentCode(t, err, agentwire.CodeGrantEnded)
	_, err = client.Frames(t.Context(), agentwire.FramesRequest{Run: id, LeaseToken: token,
		Frames: []agentwire.Frame{{Name: "call", Data: json.RawMessage(`{"step":2}`)}}})
	requireAgentCode(t, err, agentwire.CodeGrantEnded)
	err = client.End(t.Context(), agentwire.EndRequest{Run: id, LeaseToken: token, State: agentwire.StateDone})
	requireAgentCode(t, err, agentwire.CodeGrantEnded)
	var steps, frames int
	var state string
	var live bool
	if err := database.Pool.QueryRow(t.Context(), `select
		(select count(*) from going_run_steps where run_id=r.id),
		(select count(*) from going_run_events where run_id=r.id),
		state, lease_token=$2::uuid and lease_ends_at>clock_timestamp()
		from going_runs r where id=$1::uuid`, id, token).Scan(&steps, &frames, &state, &live); err != nil {
		t.Fatal(err)
	}
	if steps != 1 || frames != 0 || state != "working" || !live {
		t.Fatalf("revoked writes changed steps/frames/state/lease: %d/%d/%s/%t; want 1/0/working/true", steps, frames, state, live)
	}
	seedExec(t, database, "restore the fixture's original grant", `insert into going_run_grants (run_id, kind, login) values ($1, 'header', 'alice')`, id)
	if err := client.End(t.Context(), agentwire.EndRequest{Run: id, LeaseToken: token, State: agentwire.StateDone}); err != nil {
		t.Fatalf("the restored grant must admit the terminal write: %v", err)
	}
}
