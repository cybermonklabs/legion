package api

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func claimedByAHiddenAgent(t *testing.T, rig *privateProjectRig) string {
	t.Helper()
	issue := rig.issue(t, brokerTestProject, "The heron count", nil)
	requireTaken(t, "claim the issue as an agent of the private project", rig.send(t, namingToken, http.MethodPost, "/api/v1/issues/"+issue+"/claim",
		map[string]any{"actor": map[string]any{"kind": "session", "id": brokerTestSession}}), http.StatusOK)
	rig.issue(t, privateTestProject, "A child of the heron count", map[string]any{"parent": issue})
	return issue
}

// TestAnIssueHitNamesOnlyWhatItsReaderSees: a visible issue is claimed by an agent of a private project and has one open
// child there. The text for the model names that agent and counts that child only for a reader who sees the project. It
// tells every other reader that the issue is claimed, since a model that reads "nobody" offers it as free to take.
func TestAnIssueHitNamesOnlyWhatItsReaderSees(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := claimedByAHiddenAgent(t, rig)
	const full, limited = "bob@example.com", "carol@example.com"
	seedMember(t, rig.database, rig.deps, full, "full", "")
	seedMember(t, rig.database, rig.deps, limited, "restricted", brokerTestProject)
	hit := going.Hit{Kind: "issue", ID: issue, Href: "/issues/" + issue, Snippet: "The heron count"}
	requireFields := func(when, login, want string) {
		t.Helper()
		ctx := rig.served.requestContext(withRequestViewer(t.Context(), model.BrowserActor(login)))
		viewer, err := rig.served.requestViewer(ctx)
		if err != nil {
			t.Fatal(err)
		}
		texts, _, err := goingItemText(ctx, rig.served.deps.Store.Pool, viewer, []going.Hit{hit}, contracts.GoingHitRuneMax)
		if err != nil {
			t.Fatal(err)
		}
		if fields := texts[hit.Key()].Fields; !strings.Contains(fields, want) {
			t.Errorf("%s, the model reads %q for %s, want %q in it", when, fields, login, want)
		}
	}
	const named, unnamed = "; open children: 1; claimed by: session " + brokerTestSession + ";", "; open children: 0; claimed by: system " + contracts.DispatchHiddenWorkflowActorID + ";"
	requireFields("while every project is public", full, named)
	rig.makePrivate(t)
	requireFields("once the agent's project is private", brokerTestPerson, named)
	requireFields("once the agent's project is private", full, unnamed)
	requireFields("once the agent's project is private", limited, unnamed)
}

// TestARunKeepsTheProjectOfAnAgentThatItNames: a card and a run of the command bar read an issue that an agent of a
// private project claims. For a member of that project both name the agent, and both are gone once the member loses the
// project. For an outsider neither names it, and both stay readable.
func TestARunKeepsTheProjectOfAnAgentThatItNames(t *testing.T) {
	t.Parallel()
	const reader, words = "bob", "The herons are counted."
	for name, member := range map[string]bool{"a member who loses the project": true, "an outsider": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answerer := &fakeAnswerer{searches: "heron", frames: []going.Event{going.Text(words), going.End(4, 0)}}
			rig := newPrivateProjectRig(t, testServerOptions{answerer: answerer})
			routes := goingRoutesRig{handler: rig.handler, server: directServer(rig.deps), database: rig.database}
			runner := newSourceRunner(t, rig)
			issue := claimedByAHiddenAgent(t, rig)
			private := func() {
				rig.makePrivate(t)
				if member {
					seedMember(t, rig.database, rig.deps, reader, "full", privateTestProject)
				}
			}
			// A run of the command bar reads no private project, so it can name the agent only before the agent's project is one.
			if !member {
				private()
			}
			run := runner.start(t)
			if body := run.read(t, agentwire.ReadProgress, `{"issue":"`+issue+`"}`); strings.Contains(body, brokerTestSession) != member {
				t.Fatalf("the run's model reads %s, want the agent named in it: %t", body, member)
			}
			run.write(t, words)
			run.end(t)
			if projects := run.copied(t); slices.Contains(projects, privateTestProject) != member {
				t.Errorf("the run keeps the projects %v, want the agent's among them: %t", projects, member)
			}
			if member {
				private()
			}

			asked := routes.ask(t, reader, map[string]any{"words": "How many herons are there?", "project": brokerTestProject})
			requireTaken(t, "ask the card", asked, http.StatusCreated)
			card := decodeBody[askedRun](t, asked).ID
			routes.awaitTerminal(t, card)
			_, _, bodies := answerer.read()
			if fields := bodies[going.Hit{Kind: "issue", ID: issue}.Key()].Fields; strings.Contains(fields, brokerTestSession) != member {
				t.Fatalf("the card's model reads %q, want the agent named in it: %t", fields, member)
			}

			address := "/references?from=" + url.QueryEscape("dispatch://interaction/"+card)
			requireRuns := func(when string, readable bool) {
				t.Helper()
				for _, path := range []string{"/api/v2/going-requests/" + card + "/stream", "/api/v1" + address, "/api/v2" + address, commandBarRuns + "/" + run.id} {
					response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, reader)
					shown := strings.Contains(response.Body.String(), words)
					if path == commandBarRuns+"/"+run.id {
						shown = response.Code == http.StatusOK
					}
					if shown != readable {
						t.Errorf("%s, GET %s answers %d %s, want the run readable: %t", when, path, response.Code, response.Body, readable)
					}
				}
			}
			requireRuns("after both runs", true)
			if member {
				seedExec(t, rig.database, "take the project from the member", `delete from project_access where project_key = $1 and principal = $2`, privateTestProject, reader)
				requireRuns("once the member lost the project", false)
			}
		})
	}
}
