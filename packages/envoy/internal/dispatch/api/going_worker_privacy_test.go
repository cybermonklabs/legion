package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestGoingWorkerWritesRefuseLostProjectAccessWithALiveLease(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	created := rig.serve(withPerson(brokerRequest(t, http.MethodPost, commandBarRuns, goingRunInput{
		Words: "Read the launch plan", Context: &goingContextInput{Project: privateTestProject},
	}, "", ""), "bob"))
	requireTaken(t, "create the initially public project run", created, http.StatusCreated)
	id := decodeBody[struct{ ID string }](t, created).ID
	listener, err := rig.served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "going-writer-privacy"})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("claim = %+v, %v; want %s", claim.Run, err, id)
	}
	token := claim.Run.LeaseToken
	step := agentwire.StepRequest{Run: id, LeaseToken: token, Step: 1, Kind: agentwire.StepModel,
		Body: json.RawMessage(`{}`), Note: "visible model step"}
	if _, err := client.Step(t.Context(), step); err != nil {
		t.Fatalf("visible non-reply step: %v", err)
	}
	frames := agentwire.FramesRequest{Run: id, LeaseToken: token,
		Frames: []agentwire.Frame{{Name: "call", Data: json.RawMessage(`{"step":1}`)}}}
	if _, err := client.Frames(t.Context(), frames); err != nil {
		t.Fatalf("visible frames: %v", err)
	}
	rig.makePrivate(t)
	seedExec(t, rig.database, "keep the original lease live during refusal checks", `update going_runs set lease_ends_at=clock_timestamp()+interval '5 minutes' where id=$1`, id)
	counts := func() (int, int, string, bool) {
		t.Helper()
		var steps, events int
		var state string
		var live bool
		if err := rig.database.Pool.QueryRow(t.Context(), `select
			(select count(*) from going_run_steps where run_id=r.id),
			(select count(*) from going_run_events where run_id=r.id),
			state, lease_token=$2::uuid and lease_ends_at>clock_timestamp()
			from going_runs r where id=$1::uuid`, id, token).Scan(&steps, &events, &state, &live); err != nil {
			t.Fatal(err)
		}
		return steps, events, state, live
	}
	beforeSteps, beforeEvents, _, live := counts()
	if !live {
		t.Fatal("the permission loss must leave the worker's lease valid")
	}
	step.Step++
	step.Note = "must not store after access ends"
	_, err = client.Step(t.Context(), step)
	requireAgentCode(t, err, agentwire.CodeCallRefused)
	_, err = client.Frames(t.Context(), frames)
	requireAgentCode(t, err, agentwire.CodeCallRefused)
	err = client.End(t.Context(), agentwire.EndRequest{Run: id, LeaseToken: token, State: agentwire.StateDone,
		Reason: "must not store after access ends"})
	requireAgentCode(t, err, agentwire.CodeCallRefused)
	afterSteps, afterEvents, state, live := counts()
	if afterSteps != beforeSteps || afterEvents != beforeEvents || state != "working" || !live {
		t.Fatalf("refused writes changed steps/events/state/lease: %d/%d/%s/%t; want %d/%d/working/true",
			afterSteps, afterEvents, state, live, beforeSteps, beforeEvents)
	}
	seedExec(t, rig.database, "restore the source project", `update projects set visibility='public' where key=$1`, privateTestProject)
	if _, err := client.Step(t.Context(), step); err != nil {
		t.Fatalf("restored permission must admit the same lease's step: %v", err)
	}
	if _, err := client.Frames(t.Context(), frames); err != nil {
		t.Fatalf("restored permission must admit frames: %v", err)
	}
	if err := client.End(t.Context(), agentwire.EndRequest{Run: id, LeaseToken: token, State: agentwire.StateDone}); err != nil {
		t.Fatalf("restored permission must admit the terminal write: %v", err)
	}
}
