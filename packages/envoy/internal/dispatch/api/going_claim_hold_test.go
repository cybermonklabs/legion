package api

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func (w commandWitness) proposeAs(t *testing.T, person http.Handler, client agentwire.Client, words string, change agentwire.PlanChange) string {
	t.Helper()
	started := dispatchRequest(t, person, http.MethodPost, commandBarRuns, goingRunInput{Words: words}, "")
	requireCommandStatus(t, "start "+words, started, http.StatusCreated)
	id := decodeBody[struct{ ID string }](t, started).ID
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "proposer"})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("lease %s = %+v, %v", words, claim.Run, err)
	}
	answer, err := client.Call(t.Context(), agentwire.CallRequest{Run: id, LeaseToken: claim.Run.LeaseToken, Step: 1, Call: 1,
		Kind: agentwire.KindPlan, Proposal: &agentwire.PlanProposal{Summary: words, Changes: []agentwire.PlanChange{change}}})
	if err != nil || answer.Status != http.StatusOK || answer.Cut {
		t.Fatalf("propose %s: HTTP %d %s, %v", words, answer.Status, answer.Body, err)
	}
	return commandBarRuns + "/" + id
}

func (w commandWitness) approveAs(t *testing.T, person http.Handler, path string) {
	t.Helper()
	read := dispatchRequest(t, person, http.MethodGet, path+"/plan", nil, "")
	requireCommandStatus(t, "read the plan of "+path, read, http.StatusOK)
	plan := decodeBody[goingplan.Plan](t, read)
	approved := dispatchRequest(t, person, http.MethodPut, path+"/plan-review", struct {
		Decision string        `json:"decision"`
		Plan     int           `json:"plan"`
		Version  string        `json:"version"`
		Rows     []commandTick `json:"rows"`
	}{"approve", plan.Number, plan.Version, []commandTick{{Row: 0, Tick: true}}}, "")
	requireCommandStatus(t, "approve "+path, approved, http.StatusOK)
}

func claimWithin(t *testing.T, client agentwire.Client, instance string) (agentwire.ClaimAnswer, error) {
	t.Helper()
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	return client.Claim(ctx, agentwire.ClaimRequest{Instance: instance})
}

func TestARunWhoseSignInCannotBeConfirmedWaitsAsideAndAnotherPersonsRunIsTakenAtOnce(t *testing.T) {
	t.Parallel()
	w, issuer := newRenewableCommandWitness(t)
	ctx := t.Context()
	worker, err := w.server.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { worker.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: worker.Path(), Secret: worker.Secret()}
	alicesIssue := createTestIssue(t, w.alice, commandWitnessProject, "Alice's ferry work")
	bobsIssue := w.fileIssue(t, "Bob's ferry work")
	alices := w.proposeAs(t, w.alice, client, "rename "+alicesIssue, e4Rename(t, alicesIssue, "Alice's renamed work"))
	bobs := w.proposeAs(t, w.bob, client, "rename "+bobsIssue, e4Rename(t, bobsIssue, "Bob's renamed work"))
	w.approveAs(t, w.alice, alices)
	w.approveAs(t, w.bob, bobs)

	seedExec(t, w.db, "lapse alice's membership", `update people set confirmed_at = now() - interval '2 hours' where email = $1`, commandWitnessAlice)
	issuer.FailToken(http.StatusServiceUnavailable, "")
	claim, err := claimWithin(t, client, "the-worker")
	if err != nil || claim.Run == nil || commandBarRuns+"/"+claim.Run.ID != bobs {
		t.Fatalf("the claim beside alice's unconfirmable run = %+v, %v; want bob's run %s", claim.Run, err, bobs)
	}
	refreshes := issuer.Refreshes()
	var state string
	var held bool
	var kills int
	if err := w.db.Pool.QueryRow(ctx, `select state, lease_ends_at > now(), kills from going_runs where id = $1`,
		alices[len(commandBarRuns)+1:]).Scan(&state, &held, &kills); err != nil || state != "queued" || !held || kills != 0 {
		t.Fatalf("alice's run is %q, held %t, killed %d times (%v); want queued, held and never killed", state, held, kills, err)
	}

	shortly, stop := context.WithTimeout(ctx, 2*time.Second)
	again, err := client.Claim(shortly, agentwire.ClaimRequest{Instance: "the-worker"})
	stop()
	var refusal *agentwire.Error
	if again.Run != nil || errors.As(err, &refusal) {
		t.Fatalf("a claim while alice's run is held = %+v, %v; want no run and no refusal", again.Run, err)
	}
	if got := issuer.Refreshes(); got != refreshes {
		t.Fatalf("a claim while alice's run is held asked the issuer %d more times", got-refreshes)
	}

	issuer.FailToken(0, "")
	seedExec(t, w.db, "let the hold pass", `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, alices[len(commandBarRuns)+1:])
	claim, err = claimWithin(t, client, "the-worker")
	if err != nil || claim.Run == nil || commandBarRuns+"/"+claim.Run.ID != alices {
		t.Fatalf("the claim once the hold passed = %+v, %v; want alice's run %s", claim.Run, err, alices)
	}
}

func TestAnApprovedRunStartsItsWorkWithNoCrashOfItsPlanningCounted(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	ctx := t.Context()
	worker, err := w.server.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { worker.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: worker.Path(), Secret: worker.Secret()}
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	path := w.proposeAs(t, w.alice, client, "rename "+issue, e4Rename(t, issue, "Renamed ferry work"))
	id := path[len(commandBarRuns)+1:]
	seedExec(t, w.db, "the planning stopped twice without an end", `update going_runs set kills = 2 where id = $1`, id)
	w.approveAs(t, w.alice, path)

	claim, err := claimWithin(t, client, "first-worker")
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("the claim of the approved run = %+v, %v", claim.Run, err)
	}
	seedExec(t, w.db, "the worker dies", `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, id)
	claim, err = claimWithin(t, client, "second-worker")
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("the takeover after one death in the work = %+v, %v; want the run", claim.Run, err)
	}
	var state string
	var kills int
	if err := w.db.Pool.QueryRow(ctx, `select state, kills from going_runs where id = $1`, id).Scan(&state, &kills); err != nil || state != "working" || kills != 1 {
		t.Fatalf("the run is %q with %d deaths counted (%v); want working with 1", state, kills, err)
	}
}
