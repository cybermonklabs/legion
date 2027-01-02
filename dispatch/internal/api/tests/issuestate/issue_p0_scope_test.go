//go:build testhooks

package issuestate_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/issuestatetest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

const (
	p0TokenAlone         = "a personal token holding p0 alone"
	p0TokenPersonApprove = "a personal token holding person and approve"
	p0TokenAll           = "a personal token holding person, approve and p0"
)

func p0Inventory(t *testing.T, rig *testserver.LegionStatusRig) []apitest.P0Credential {
	t.Helper()
	inventory := make([]apitest.P0Credential, 0, len(rig.Credentials)+3)
	for _, credential := range rig.Credentials {
		verdict := apitest.P0Refused
		switch {
		case credential.Verdict == apitest.LegionRefusedFirst:
			verdict = apitest.P0RefusedFirst
		case credential.Name == apitest.LegionBrowserSignIn:
			verdict = apitest.P0Written
		}
		inventory = append(inventory, apitest.P0Credential{LegionCredential: credential, P0: verdict})
	}
	for _, token := range []struct {
		name    string
		scopes  []string
		verdict apitest.P0Verdict
	}{
		{p0TokenAlone, []string{model.ScopeP0}, apitest.P0Written},
		{p0TokenPersonApprove, []string{model.ScopePerson, model.ScopeApprove}, apitest.P0Refused},
		{p0TokenAll, []string{model.ScopePerson, model.ScopeApprove, model.ScopeP0}, apitest.P0Written},
	} {
		inventory = append(inventory, apitest.P0Credential{
			LegionCredential: apitest.LegionCredential{Name: token.name, Send: rig.Bearer(testserver.PersonalTokenHolding(t, rig.Database, token.scopes...), apitest.SessionActor())},
			P0:               token.verdict,
		})
	}
	return inventory
}

func TestEveryOperationThatTakesAnIssuePriorityNeedsP0ForZero(t *testing.T) {
	t.Parallel()
	writes := slices.Sorted(maps.Keys(testserver.P0IssueWrites))

	rig := testserver.NewLegionStatusRig(t)
	inventory := p0Inventory(t, rig)
	for _, operation := range writes {
		write := testserver.P0IssueWrites[operation]
		t.Run(operation, func(t *testing.T) {
			for _, from := range write.From {
				t.Run("an issue whose own priority is "+apitest.PriorityName(from), func(t *testing.T) {
					for _, credential := range inventory {
						t.Run(credential.Name, func(t *testing.T) { write.Send(t, rig, credential, from) })
					}
				})
			}
		})
	}
}

func TestARefusedP0WriteWritesNothingElseOfItsRequest(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRigOn(t, testserver.TestServerOptions{Settle: time.Hour})
	shared := rig.Credential(t, apitest.LegionSharedToken)

	t.Run("a PATCH of priority 0 with a title and labels_add", func(t *testing.T) {
		key := rig.PersonIssue(t, map[string]any{"priority": 2, "labels": []string{"area"}}).Key
		before := apitest.ReadP0Issue(t, rig.Database, key)
		refused := shared.Send(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
			"priority": 0, "title": "A title the refused write would give", "labels_add": []string{"ops"},
		})
		apitest.RequireP0Refusal(t, refused)
		apitest.RequireP0IssueKept(t, rig.Database, key, before)
	})

	t.Run("a create of priority 0 with a title and labels", func(t *testing.T) {
		title := rig.Title()
		refused := shared.Send(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": apitest.BrokerTestProject, "title": title, "labels": []string{"area", "ops"}, "priority": 0, "force": true,
		})
		apitest.RequireP0Refusal(t, refused)
		testserver.RequireNoIssueTitled(t, rig.BrokerTokenRig, title)
	})

	t.Run("a close with priority 0 of an issue whose document holds an unsettled edit", func(t *testing.T) {
		issue := rig.PersonIssue(t, map[string]any{"priority": 2, "spec": "Context\n"})
		if _, err := apitest.ReplaceDocumentText(rig.Database, api.ServerDepsForTest(rig.Served).Docs, issue.PrimaryArtifactID,
			"Context\n\n:::ask{#p0-close urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::\n",
			model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}); err != nil {
			t.Fatalf("rig: a person types an ask block into %s's spec: %v", issue.Key, err)
		}
		before := apitest.ReadP0Issue(t, rig.Database, issue.Key)
		versions := apitest.UploadedVersionCount(t, rig.Database, issue.PrimaryArtifactID)
		askEvents := func() int64 {
			return apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1 and type like 'ask.%'`, issue.Key)
		}
		asked := askEvents()
		refused := shared.Send(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "done", "priority": 0})
		apitest.RequireP0Refusal(t, refused)
		apitest.RequireP0IssueKept(t, rig.Database, issue.Key, before)
		if after := apitest.UploadedVersionCount(t, rig.Database, issue.PrimaryArtifactID); after != versions {
			t.Errorf("the refused close left %s's document with %d versions, want the %d it had: it settled the document", issue.Key, after, versions)
		}
		if after := askEvents(); after != asked {
			t.Errorf("the refused close appended %d ask events on %s, want none", after-asked, issue.Key)
		}
	})

	t.Run("a create of priority 0 naming an external ref already imported", func(t *testing.T) {
		const ref = "owner/repo#5637"
		imported := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": apitest.BrokerTestProject, "external": ref})
		if imported.Code != http.StatusCreated {
			t.Fatalf("import %s as a person: status=%d body=%s", ref, imported.Code, imported.Body.String())
		}
		key := apitest.DecodeBody[model.Issue](t, imported).Key
		before := apitest.ReadP0Issue(t, rig.Database, key)
		answered := shared.Send(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": apitest.BrokerTestProject, "external": ref, "priority": 0,
		})
		if answered.Code != http.StatusOK {
			t.Fatalf("a create naming %s, which %s holds: status=%d body=%s, want 200 and that issue", ref, key, answered.Code, answered.Body.String())
		}
		if got := apitest.DecodeBody[model.Issue](t, answered).Key; got != key {
			t.Errorf("a create naming %s answered %s, want %s, which holds it", ref, got, key)
		}
		if after := apitest.ReadP0Issue(t, rig.Database, key); apitest.PriorityName(after.Priority) != apitest.PriorityName(before.Priority) {
			t.Errorf("%s after a create naming its ref with priority 0: %s, want its priority as it was: %s", key, after, before)
		}
	})
}

func TestTheIssuesOwnPriorityDecidesTheP0Check(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	shared := rig.Credential(t, apitest.LegionSharedToken)
	root := rig.PersonIssue(t, map[string]any{"priority": 0}).Key
	if made := apitest.ReadP0Issue(t, rig.Database, root); !apitest.IsP0(made.Priority) {
		t.Fatalf("rig: the root a browser made at priority 0 is %s", made)
	}

	t.Run("a PATCH of priority 0 on a child with no own priority", func(t *testing.T) {
		child := rig.PersonIssue(t, map[string]any{"parent": root}).Key
		before := apitest.ReadP0Issue(t, rig.Database, child)
		refused := shared.Send(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"priority": 0})
		apitest.RequireP0Refusal(t, refused)
		apitest.RequireP0IssueKept(t, rig.Database, child, before)
	})

	t.Run("a create of a child at priority 0", func(t *testing.T) {
		title := rig.Title()
		refused := shared.Send(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": apitest.BrokerTestProject, "title": title, "parent": root, "priority": 0, "force": true,
		})
		apitest.RequireP0Refusal(t, refused)
		testserver.RequireNoIssueTitled(t, rig.BrokerTokenRig, title)
	})

	t.Run("a create of a child with no priority", func(t *testing.T) {
		title := rig.Title()
		refused := shared.Send(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": apitest.BrokerTestProject, "title": title, "parent": root, "force": true,
		})
		apitest.RequireP0Refusal(t, refused)
		testserver.RequireNoIssueTitled(t, rig.BrokerTokenRig, title)
	})
}

func TestAWriteThatKeepsOrLowersP0OrSetsAnotherPriorityNeedsNoScope(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	shared := rig.Credential(t, apitest.LegionSharedToken)
	for _, patch := range []struct {
		name     string
		from, to *int
	}{
		{"a PATCH of priority 0 on an issue at P0", new(0), new(0)},
		{"a PATCH from P0 to 1", new(0), new(1)},
		{"a PATCH from P0 to none", new(0), nil},
		{"a PATCH from 2 to 1", new(2), new(1)},
	} {
		t.Run(patch.name, func(t *testing.T) {
			key := rig.PersonIssue(t, map[string]any{"priority": *patch.from}).Key
			var to any
			if patch.to != nil {
				to = *patch.to
			}
			written := shared.Send(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"priority": to})
			if written.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s, want 200", written.Code, written.Body.String())
			}
			if after := apitest.ReadP0Issue(t, rig.Database, key); apitest.PriorityName(after.Priority) != apitest.PriorityName(patch.to) {
				t.Errorf("%s after the write: %s, want priority %s", key, after, apitest.PriorityName(patch.to))
			}
		})
	}
	for _, create := range []struct {
		name     string
		priority *int
	}{
		{"a create at priority 1", new(1)},
		{"a create at priority 3", new(3)},
		{"a create with no priority", nil},
	} {
		t.Run(create.name, func(t *testing.T) {
			body := map[string]any{"project": apitest.BrokerTestProject, "title": rig.Title(), "force": true}
			if create.priority != nil {
				body["priority"] = *create.priority
			}
			made := shared.Send(t, http.MethodPost, "/api/v1/issues", body)
			if made.Code != http.StatusCreated {
				t.Fatalf("status=%d body=%s, want 201", made.Code, made.Body.String())
			}
			key := apitest.DecodeBody[model.Issue](t, made).Key
			if stored := apitest.ReadP0Issue(t, rig.Database, key); apitest.PriorityName(stored.Priority) != apitest.PriorityName(create.priority) {
				t.Errorf("%s as the create made it: %s, want priority %s", key, stored, apitest.PriorityName(create.priority))
			}
		})
	}
}

func TestTheP0RefusalComesBeforeTheClosedAndChangedRefusals(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	shared, browser := rig.Credential(t, apitest.LegionSharedToken), rig.Credential(t, apitest.LegionBrowserSignIn)
	refusals := []struct {
		credential apitest.LegionCredential
		require    func(t *testing.T, response *httptest.ResponseRecorder, conflict string)
	}{
		{shared, func(t *testing.T, response *httptest.ResponseRecorder, _ string) {
			t.Helper()
			apitest.RequireP0Refusal(t, response)
		}},
		{browser, func(t *testing.T, response *httptest.ResponseRecorder, conflict string) {
			t.Helper()
			apitest.RequireRefused(t, response, http.StatusConflict, conflict)
		}},
	}

	t.Run("on a closed issue with no priority", func(t *testing.T) {
		for _, refusal := range refusals {
			t.Run(refusal.credential.Name, func(t *testing.T) {
				key := rig.Issue(t, nil, "", "done")
				before := apitest.ReadP0Issue(t, rig.Database, key)
				response := refusal.credential.Send(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"priority": 0})
				refusal.require(t, response, "ISSUE_CLOSED")
				apitest.RequireP0IssueKept(t, rig.Database, key, before)
			})
		}
	})

	t.Run("with a stale expected_sequence", func(t *testing.T) {
		for _, refusal := range refusals {
			t.Run(refusal.credential.Name, func(t *testing.T) {
				key := rig.Issue(t, nil, "", "")
				stale := apitest.ReadP0Issue(t, rig.Database, key).LastSeq
				if moved := rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"labels_add": []string{"moved"}}); moved.Code != http.StatusOK {
					t.Fatalf("move %s on as a person: status=%d body=%s", key, moved.Code, moved.Body.String())
				}
				before := apitest.ReadP0Issue(t, rig.Database, key)
				response := refusal.credential.Send(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
					"priority": 0, "expected_sequence": stale,
				})
				refusal.require(t, response, "ISSUE_CHANGED")
				apitest.RequireP0IssueKept(t, rig.Database, key, before)
			})
		}
	})
}

func TestTheP0RefusalOfAWriteUnderAParentNotYetCreatedComesAtOnce(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	for _, write := range []struct {
		name string
		body map[string]any
	}{
		{"a move", map[string]any{"priority": 0}},
		{"a close", map[string]any{"status": "done", "priority": 0}},
	} {
		t.Run(write.name, func(t *testing.T) {
			key := rig.Issue(t, nil, "", "")
			before := apitest.ReadP0Issue(t, rig.Database, key)
			unborn := apitest.NextIssueKey(t, rig.Database, apitest.BrokerTestProject)
			body := maps.Clone(write.body)
			body["parent"], body["actor"] = unborn, apitest.SessionActor()
			request := apitest.BrokerRequest(t, http.MethodPatch, "/api/v1/issues/"+key, body, "Bearer agent-token", "")
			response := testserver.AnsweredWhileHeld(t, (*api.ServerDepsForTest(rig.Served)), unborn, request, write.name+" of "+key+" with priority 0 and parent "+unborn)
			apitest.RequireP0Refusal(t, response)
			apitest.RequireP0IssueKept(t, rig.Database, key, before)
		})
	}
}

func TestACloseUnderAParentNotYetCreatedKeepsItsRefusalsAndSettlementBeforeTheParent(t *testing.T) {
	t.Parallel()
	rig := testserver.ChildStatusRig(t)
	root := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, root, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	for _, closing := range []struct {
		name   string
		send   func(t *testing.T, path string, body map[string]any) *http.Request
		status int
		code   string
	}{
		{"a close its caller may not make", func(t *testing.T, path string, body map[string]any) *http.Request {
			body["actor"] = apitest.SessionActor()
			return apitest.BrokerRequest(t, http.MethodPatch, path, body, "Bearer agent-token", "")
		}, http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED"},
		{"a close by the architect's token, which names one project", func(t *testing.T, path string, body map[string]any) *http.Request {
			architect := testserver.NewBrokerCaller(t)
			answer := apitest.LiveNamedToken(architect.Jkt)
			answer.Session = apitest.ChildStatusArchitect
			token := "token." + architect.Jkt
			rig.Broker.Says(token, answer)
			return architect.Presenting(t, http.MethodPatch, path, token, body)
		}, http.StatusBadRequest, "PARENT_INPUT"},
	} {
		t.Run(closing.name, func(t *testing.T) {
			child := rig.Issue(t, nil, root, "triage")
			unborn := apitest.NextIssueKey(t, rig.Database, apitest.BrokerTestProject)
			before := issuestatetest.ChildStatusSnapshotOf(t, rig, root, child)
			response := testserver.AnsweredWhileHeld(t, (*api.ServerDepsForTest(rig.Served)), unborn,
				closing.send(t, "/api/v1/issues/"+child, map[string]any{"status": "done", "parent": unborn}), "the close of "+child)
			if code := apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code; response.Code != closing.status || code != closing.code {
				t.Fatalf("%s: the close of %s under %s: status=%d body=%s, want %d %s",
					closing.name, child, unborn, response.Code, response.Body.String(), closing.status, closing.code)
			}
			issuestatetest.RequireChildStatusUnchanged(t, rig, before, root, child)
		})
	}

	t.Run("a close its caller may make", func(t *testing.T) {
		child := rig.PersonIssue(t, map[string]any{"spec": "Context\n"})
		if _, err := apitest.ReplaceDocumentText(rig.Database, api.ServerDepsForTest(rig.Served).Docs, child.PrimaryArtifactID,
			"Context\n\n:::ask{#child-close urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::\n",
			model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}); err != nil {
			t.Fatal(err)
		}
		versions := apitest.UploadedVersionCount(t, rig.Database, child.PrimaryArtifactID)
		unborn := apitest.NextIssueKey(t, rig.Database, apitest.BrokerTestProject)
		response := testserver.AnsweredWhileHeld(t, (*api.ServerDepsForTest(rig.Served)), unborn, apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPatch, "/api/v1/issues/"+child.Key,
			map[string]any{"status": "done", "parent": unborn}, "", ""), apitest.BrokerTestPerson), "a person's close of "+child.Key)
		if code := apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code; response.Code != http.StatusBadRequest || code != "PARENT_INPUT" {
			t.Fatalf("a person's close of %s under %s: status=%d body=%s, want 400 PARENT_INPUT", child.Key, unborn, response.Code, response.Body.String())
		}
		if after := apitest.UploadedVersionCount(t, rig.Database, child.PrimaryArtifactID); after <= versions {
			t.Errorf("the close refused for its parent left %d document versions, as before it: want its pending edit settled first", after)
		}
	})
}
