package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestARunOnAPersonalTokenReadsWhatTheTokenReads(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	const other = "OTHER"
	if made := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": other, "name": other}); made.Code != http.StatusCreated {
		t.Fatalf("create project %s: %d %s", other, made.Code, made.Body)
	}
	issues := map[string]string{}
	for _, project := range []string{brokerTestProject, other, privateTestProject} {
		issues[project] = rig.issue(t, project, "An issue of "+project, nil)
	}
	const restricted, full, unlisting = "dave@example.com", "erin@example.com", "frank@example.com"
	seedMember(t, rig.database, rig.deps, restricted, "restricted", brokerTestProject)
	seedMember(t, rig.database, rig.deps, restricted, "restricted", other)
	seedMember(t, rig.database, rig.deps, full, "full", privateTestProject)
	seedMember(t, rig.database, rig.deps, unlisting, "full", privateTestProject)
	rig.makePrivate(t)
	listener, err := rig.served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}

	for _, of := range []struct {
		name, login string
		lists       []string
		reads       map[string]int
	}{
		{"a restricted member's token that lists one project", restricted, []string{brokerTestProject},
			map[string]int{brokerTestProject: http.StatusOK, other: http.StatusNotFound}},
		{"a full member's token that lists a private project", full, []string{privateTestProject},
			map[string]int{privateTestProject: http.StatusOK, brokerTestProject: http.StatusOK}},
		{"a full member's token that lists none", unlisting, nil,
			map[string]int{privateTestProject: http.StatusNotFound, brokerTestProject: http.StatusOK}},
	} {
		minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/me/agent-tokens",
			map[string]any{"name": of.name, "scopes": []string{model.ScopePerson}, "projects": of.lists}, of.login)
		requireTaken(t, "mint "+of.name, minted, http.StatusCreated)
		token := decodeBody[agentTokenResponse](t, minted).Token
		started := agentRequest(t, rig.handler, http.MethodPost, commandBarRuns, map[string]string{"words": "What changed?"}, token)
		requireTaken(t, "start a run with "+of.name, started, http.StatusCreated)
		run := decodeBody[struct{ ID string }](t, started).ID
		claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "token-projects"})
		if err != nil || claim.Run == nil || claim.Run.ID != run {
			t.Fatalf("claim the run of %s: %+v, %v", of.name, claim.Run, err)
		}
		for project, want := range of.reads {
			direct := agentRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+issues[project], nil, token)
			arguments, err := json.Marshal(map[string]string{"issue": issues[project]})
			if err != nil {
				t.Fatal(err)
			}
			answer, err := client.Call(t.Context(), agentwire.CallRequest{
				Run: run, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute, Tool: agentwire.ReadProgress, Arguments: arguments,
			})
			if err != nil {
				t.Fatalf("%s reads %s in its run: %v", of.name, project, err)
			}
			if answer.Status != want || direct.Code != want {
				t.Errorf("%s reads %s: %d in its run and %d by itself, want %d", of.name, project, answer.Status, direct.Code, want)
			}
		}
	}
}
