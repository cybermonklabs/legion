package api

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestANewIssueGetsItsDefaultAssignee(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedPeople(t, database, "carol")
	createAssigneeProject(t, handler)
	putDefaultAssignee(t, handler, "CORE", "carol")
	minted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens",
		map[string]string{"name": "planner"}, "bob")
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint bob's token: status=%d body=%s", minted.Code, minted.Body.String())
	}
	bobsToken := decodeBody[agentTokenResponse](t, minted).Token
	parent := createSharedTokenIssue(t, handler, map[string]any{
		"project": "CORE", "title": "A parent alice holds", "assignee": "alice",
	})

	for _, step := range []struct {
		step   string
		person string
		create func() assigneeIssue
	}{
		{"the assignee the create names", "bob", func() assigneeIssue {
			return createSharedTokenIssue(t, handler, map[string]any{
				"project": "CORE", "title": "Named on the create", "assignee": "bob",
			})
		}},
		{"the person who filed it", "alice", func() assigneeIssue {
			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "CORE", "title": "Filed by a person",
			}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("create as a person: status=%d body=%s", response.Code, response.Body.String())
			}
			return decodeBody[assigneeIssue](t, response)
		}},
		{"the person the session acts for", "bob", func() assigneeIssue {
			response := agentRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "CORE", "title": "Filed by bob's session", "actor": sessionActor(),
			}, bobsToken)
			if response.Code != http.StatusCreated {
				t.Fatalf("create with bob's token: status=%d body=%s", response.Code, response.Body.String())
			}
			return decodeBody[assigneeIssue](t, response)
		}},
		{"the parent's assignee", "alice", func() assigneeIssue {
			return createSharedTokenIssue(t, handler, map[string]any{
				"project": "CORE", "title": "Under a parent", "parent": parent.Key,
			})
		}},
		{"the project's default", "carol", func() assigneeIssue {
			return createSharedTokenIssue(t, handler, map[string]any{
				"project": "CORE", "title": "Filed for nobody, under nobody",
			})
		}},
	} {
		t.Run(step.step, func(t *testing.T) {
			created := step.create()
			expectAssignee(t, created.Assignee, step.person)
			read := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet,
				"/api/v1/issues/"+created.Key, nil, "alice"))
			expectAssignee(t, read.Assignee, step.person)
		})
	}
}

func TestAParentInAnotherProjectPassesOnNoAssignee(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedPeople(t, database, "carol", "dave")
	for project, person := range map[string]string{"ALPHA": "dave", "BETA": "carol"} {
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": project, "name": project,
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, response.Code, response.Body.String())
		}
		putDefaultAssignee(t, handler, project, person)
	}
	alphaParent := createSharedTokenIssue(t, handler, map[string]any{
		"project": "ALPHA", "title": "An ALPHA parent bob holds", "assignee": "bob",
	})
	betaParent := createSharedTokenIssue(t, handler, map[string]any{
		"project": "BETA", "title": "A BETA parent bob holds", "assignee": "bob",
	})

	for _, step := range []struct {
		step   string
		person string
		create func() assigneeIssue
	}{
		{"a child of another project's parent, filed for nobody", "carol", func() assigneeIssue {
			return createSharedTokenIssue(t, handler, map[string]any{
				"project": "BETA", "title": "Under ALPHA's parent", "parent": alphaParent.Key,
			})
		}},
		{"a child of another project's parent, naming a null assignee", "carol", func() assigneeIssue {
			return createSharedTokenIssue(t, handler, map[string]any{
				"project": "BETA", "title": "Under ALPHA's parent for null", "parent": alphaParent.Key, "assignee": nil,
			})
		}},
		{"a child of another project's parent, naming its assignee", "alice", func() assigneeIssue {
			return createSharedTokenIssue(t, handler, map[string]any{
				"project": "BETA", "title": "Under ALPHA's parent for alice", "parent": alphaParent.Key, "assignee": "alice",
			})
		}},
		{"a child of another project's parent, filed by a person", "alice", func() assigneeIssue {
			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "BETA", "title": "Under ALPHA's parent, filed by alice", "parent": alphaParent.Key,
			}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("create as a person: status=%d body=%s", response.Code, response.Body.String())
			}
			return decodeBody[assigneeIssue](t, response)
		}},
		{"a child of its own project's parent in ALPHA", "bob", func() assigneeIssue {
			return createSharedTokenIssue(t, handler, map[string]any{
				"project": "ALPHA", "title": "Under ALPHA's own parent", "parent": alphaParent.Key,
			})
		}},
		{"a child of its own project's parent in BETA", "bob", func() assigneeIssue {
			return createSharedTokenIssue(t, handler, map[string]any{
				"project": "BETA", "title": "Under BETA's own parent", "parent": betaParent.Key,
			})
		}},
	} {
		t.Run(step.step, func(t *testing.T) {
			created := step.create()
			expectAssignee(t, created.Assignee, step.person)
			read := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet,
				"/api/v1/issues/"+created.Key, nil, "alice"))
			expectAssignee(t, read.Assignee, step.person)
		})
	}
}

func TestACreateNamingNobodyTakesTheDefault(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedPeople(t, database, "carol")
	createAssigneeProject(t, handler)
	putDefaultAssignee(t, handler, "CORE", "carol")
	unheldParent := unassignIssue(t, handler, createSharedTokenIssue(t, handler, map[string]any{
		"project": "CORE", "title": "Quarterly roadmap",
	}).Key)
	expectAssignee(t, unheldParent.Assignee, "")

	created := map[string]string{}
	for _, step := range []struct {
		step   string
		person string
		create func() assigneeIssue
	}{
		{"a session acting for nobody, on a root issue", "carol", func() assigneeIssue {
			return createSharedTokenIssue(t, handler, map[string]any{
				"project": "CORE", "title": "Rotate the signing keys", "assignee": nil,
			})
		}},
		{"a person", "alice", func() assigneeIssue {
			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "CORE", "title": "Billing export format", "assignee": nil,
			}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("create as a person: status=%d body=%s", response.Code, response.Body.String())
			}
			return decodeBody[assigneeIssue](t, response)
		}},
		{"a session acting for nobody, under a parent nobody holds", "carol", func() assigneeIssue {
			return createSharedTokenIssue(t, handler, map[string]any{
				"project": "CORE", "title": "Hire a second designer", "assignee": nil, "parent": unheldParent.Key,
			})
		}},
	} {
		t.Run(step.step, func(t *testing.T) {
			issue := step.create()
			expectAssignee(t, issue.Assignee, step.person)
			read := decodeBody[model.Issue](t, dispatchRequest(t, handler, http.MethodGet,
				"/api/v1/issues/"+issue.Key, nil, "alice"))
			expectAssignee(t, read.Assignee, step.person)
			created[issue.Key] = step.person
		})
	}

	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=CORE", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list issues: status=%d body=%s", listed.Code, listed.Body.String())
	}
	listedAssignees := map[string]*string{}
	for _, summary := range decodeBody[[]assigneeIssue](t, listed) {
		listedAssignees[summary.Key] = summary.Assignee
	}
	if len(created) != 3 {
		t.Fatalf("created %d issues, want 3: %v", len(created), created)
	}
	for key, person := range created {
		assignee, present := listedAssignees[key]
		if !present {
			t.Fatalf("the listing leaves out %s: %v", key, listedAssignees)
		}
		expectAssignee(t, assignee, person)
	}
}
