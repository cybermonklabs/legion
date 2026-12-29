package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestARunFromTheCommandBarReadsWhatItsPersonSees(t *testing.T) {
	t.Parallel()
	roster := &fakeRoster{}
	roster.set("ses-private")
	roster.set("ses-public")
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: rosterListenerURL(t, roster)})
	issue := rig.issue(t, privateTestProject, "An issue of a private project", nil)
	seedMember(t, rig.database, rig.deps, listedPerson, "full", privateTestProject)
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	seedExec(t, rig.database, "a session in each project, and a claim and an architecture source of the private one", `
		insert into session_projects_filled default values on conflict do nothing;
		insert into session_projects (session_id, project_key) values
			('ses-private', '`+privateTestProject+`'), ('ses-public', '`+brokerTestProject+`');
		update issues set claimed_by = '{"kind":"session","id":"ses-private"}', claimed_at = now()
			where project_key = '`+privateTestProject+`';
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			values ('`+privateTestProject+`', 'acme/arch', 'main', 1, '{"kind":"system","id":"test"}')`)
	rig.makePrivate(t)
	listener, err := rig.served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	started := func(login string) func(tool, arguments string) agentwire.CallAnswer {
		t.Helper()
		run := startCommandBarRun(t, rig.handler, login)
		claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "run-of-" + login})
		if err != nil || claim.Run == nil || claim.Run.ID != run {
			t.Fatalf("claim %s's run: %+v, %v", login, claim.Run, err)
		}
		return func(tool, arguments string) agentwire.CallAnswer {
			t.Helper()
			answer, err := client.Call(t.Context(), agentwire.CallRequest{
				Run: run, LeaseToken: claim.Run.LeaseToken, Kind: agentwire.KindRoute, Tool: tool, Arguments: json.RawMessage(arguments),
			})
			if err != nil {
				t.Fatalf("%s's run reads %s %s: %v", login, tool, arguments, err)
			}
			return answer
		}
	}
	ofIssue, ofProject := `{"issue":"`+issue+`"}`, `{"project":"`+privateTestProject+`"}`

	member := started(listedPerson)
	for _, reader := range []struct {
		login            string
		read             func(tool, arguments string) agentwire.CallAnswer
		private          int
		sessions, claims []string
	}{
		{listedPerson, member, http.StatusOK, []string{"ses-private", "ses-public"}, []string{issue}},
		{unlistedPerson, started(unlistedPerson), http.StatusNotFound, []string{"ses-public"}, nil},
	} {
		for _, read := range []struct {
			tool, arguments, path string
			status                int
		}{
			{"dispatch_whoami", `{}`, "/api/v1/whoami", http.StatusOK},
			{"dispatch_limits", `{}`, "/api/v1/limits", http.StatusOK},
			{"dispatch_priorities", `{}`, "/api/v2/priorities", http.StatusOK},
			{agentwire.ReadProgress, ofIssue, "/api/v2/issues/" + issue, reader.private},
			{agentwire.ReadProgress, ofProject, "/api/v2/projects/" + privateTestProject + "/issues", reader.private},
			{agentwire.ReadArchitecture, ofProject, "/api/v2/projects/" + privateTestProject + "/architecture", reader.private},
		} {
			own := dispatchRequest(t, rig.handler, http.MethodGet, read.path, nil, reader.login)
			run := reader.read(read.tool, read.arguments)
			if own.Code != read.status || run.Status != read.status {
				t.Errorf("%s reads %s: %d alone and %d in a run, want %d", reader.login, read.path, own.Code, run.Status, read.status)
			} else if string(run.Body) != own.Body.String() {
				t.Errorf("%s's run reads %s as\n%s\nand they as\n%s", reader.login, read.path, run.Body, own.Body)
			}
		}

		var told goingRoster
		if answer := reader.read(agentwire.ReadRoster, `{}`); json.Unmarshal(answer.Body, &told) != nil {
			t.Fatalf("%s's run is told of the agents: %d %s", reader.login, answer.Status, answer.Body)
		}
		var own, sessions, claims []string
		for _, agent := range decodeBody[[]agentResponse](t, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/agents", nil, reader.login)) {
			own = append(own, agent.SessionID)
		}
		for _, agent := range told.Sessions {
			sessions = append(sessions, agent.SessionID)
			for _, claim := range agent.Claims {
				claims = append(claims, claim.Issue)
			}
		}
		if !slices.Equal(own, reader.sessions) || !slices.Equal(sessions, reader.sessions) || !slices.Equal(claims, reader.claims) {
			t.Errorf("%s sees the agents %v, and their run is told of %v with the claims %v, want %v with %v",
				reader.login, own, sessions, claims, reader.sessions, reader.claims)
		}
	}

	accessWrite(t, rig.database, "take "+listedPerson+" off the project", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, listedPerson,
			model.Actor{Kind: "user", ID: brokerTestPerson})
		return err
	})
	if read := member(agentwire.ReadProgress, ofIssue); read.Status != http.StatusNotFound {
		t.Errorf("a run whose person lost the project reads its issue: %d %s", read.Status, read.Body)
	}
}

func TestAToolOfARunNamesOnlyAnIssueItsPersonSees(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, privateTestProject, "An issue of a private project", nil)
	seedMember(t, rig.database, rig.deps, listedPerson, "full", privateTestProject)
	rig.makePrivate(t)
	asOwner := candidateTestDoer(func(r *http.Request) (*http.Response, error) {
		return dispatchRequest(t, rig.handler, r.Method, r.URL.RequestURI(), nil, brokerTestPerson).Result(), nil
	})
	for login, want := range map[string]int{listedPerson: http.StatusOK, unlistedPerson: http.StatusNotFound} {
		run := startCommandBarRun(t, rig.handler, login)
		caller, err := rig.served.goingGrantCallerOn(t.Context(), rig.database.Pool, run, time.Now().Add(time.Hour), false)
		if err != nil {
			t.Fatalf("resolve the caller of %s's run: %v", login, err)
		}
		answer, err := rig.served.goingCandidateRead(t.Context(), asOwner, caller.actor, "dispatch_read", json.RawMessage(`{"issue":"`+issue+`"}`))
		if err != nil || answer.Status != want {
			t.Errorf("a tool of %s's run names the issue: %d %s, %v, want %d", login, answer.Status, answer.Body, err, want)
		}
	}
}
