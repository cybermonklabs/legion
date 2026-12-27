package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

type p0Verdict int

const (
	p0Refused p0Verdict = iota
	p0Written
	p0RefusedFirst
)

type p0Credential struct {
	legionCredential
	p0 p0Verdict
}

const (
	p0TokenAlone         = "a personal token holding p0 alone"
	p0TokenPersonApprove = "a personal token holding person and approve"
	p0TokenAll           = "a personal token holding person, approve and p0"
)

func p0Inventory(t *testing.T, rig *legionStatusRig) []p0Credential {
	t.Helper()
	inventory := make([]p0Credential, 0, len(rig.credentials)+3)
	for _, credential := range rig.credentials {
		verdict := p0Refused
		switch {
		case credential.verdict == legionRefusedFirst:
			verdict = p0RefusedFirst
		case credential.name == legionBrowserSignIn:
			verdict = p0Written
		}
		inventory = append(inventory, p0Credential{legionCredential: credential, p0: verdict})
	}
	for _, token := range []struct {
		name    string
		scopes  []string
		verdict p0Verdict
	}{
		{p0TokenAlone, []string{model.ScopeP0}, p0Written},
		{p0TokenPersonApprove, []string{model.ScopePerson, model.ScopeApprove}, p0Refused},
		{p0TokenAll, []string{model.ScopePerson, model.ScopeApprove, model.ScopeP0}, p0Written},
	} {
		inventory = append(inventory, p0Credential{
			legionCredential: legionCredential{name: token.name, send: rig.bearer(personalTokenHolding(t, rig.database, token.scopes...), sessionActor())},
			p0:               token.verdict,
		})
	}
	return inventory
}

func (rig *legionStatusRig) personIssue(t *testing.T, fields map[string]any) model.Issue {
	t.Helper()
	body := map[string]any{"project": brokerTestProject, "title": rig.title(), "force": true}
	maps.Copy(body, fields)
	created := rig.asPerson(t, http.MethodPost, "/api/v1/issues", body)
	if created.Code != http.StatusCreated {
		t.Fatalf("make an issue %v as a person: status=%d body=%s", fields, created.Code, created.Body.String())
	}
	return decodeBody[model.Issue](t, created)
}

type p0IssueState struct {
	priority  *int
	status    string
	title     string
	labels    []string
	lastSeq   int
	lastEvent int64
}

func readP0Issue(t *testing.T, database *store.Store, key string) p0IssueState {
	t.Helper()
	var state p0IssueState
	if err := database.Pool.QueryRow(context.Background(), `
		select i.priority, i.status, i.title, i.labels, i.last_seq,
		       coalesce((select max(e.id) from events e where e.issue_key = i.key), 0)
		from issues i where i.key = $1
	`, key).Scan(&state.priority, &state.status, &state.title, &state.labels, &state.lastSeq, &state.lastEvent); err != nil {
		t.Fatalf("read issue %s: %v", key, err)
	}
	return state
}

func (s p0IssueState) String() string {
	return fmt.Sprintf("priority %s, status %s, title %q, labels %q, last_seq %d, newest event %d",
		priorityName(s.priority), s.status, s.title, s.labels, s.lastSeq, s.lastEvent)
}

func (s p0IssueState) equal(other p0IssueState) bool {
	return priorityName(s.priority) == priorityName(other.priority) && s.status == other.status && s.title == other.title &&
		slices.Equal(s.labels, other.labels) && s.lastSeq == other.lastSeq && s.lastEvent == other.lastEvent
}

func priorityName(priority *int) string {
	if priority == nil {
		return "none"
	}
	return fmt.Sprint(*priority)
}

func isP0(priority *int) bool {
	return priority != nil && *priority == 0
}

func requireP0IssueKept(t *testing.T, database *store.Store, key string, before p0IssueState) {
	t.Helper()
	after := readP0Issue(t, database, key)
	if after.equal(before) {
		return
	}
	if isP0(after.priority) && !isP0(before.priority) {
		t.Errorf("%s after the refused write: %s; want it as it was: %s: a credential without p0 wrote priority 0", key, after, before)
		return
	}
	t.Errorf("%s after the refused write: %s; want it as it was: %s", key, after, before)
}

func requireP0Refusal(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	requireRefused(t, response, http.StatusForbidden, apicode.OAuthScopeRequired.V1Name())
	if got, want := response.Header().Get("WWW-Authenticate"), `Bearer error="insufficient_scope", scope="`+model.ScopeP0+`"`; got != want {
		t.Errorf("the refusal's challenge = %q, want %q", got, want)
	}
	var refusal refusalAnswer
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	if !strings.Contains(refusal.Error, model.ScopeP0) {
		t.Errorf("the refusal's message %q names no %s scope", refusal.Error, model.ScopeP0)
	}
}

func requireNoIssueTitled(t *testing.T, rig *brokerTokenRig, title string) {
	t.Helper()
	awaitBackgroundWrites(t, rig.served)
	if made := countRows(t, rig.database, `select count(*) from issues where title = $1`, title); made != 0 {
		t.Errorf("the refused create left %d issues titled %q, want none", made, title)
	}
	if checks := countRows(t, rig.database, `select count(*) from near_copy_checks where title = $1`, title); checks != 0 {
		t.Errorf("the refused create left %d near_copy_checks rows titled %q, want none", checks, title)
	}
}

func (rig *legionStatusRig) requireP0Answer(t *testing.T, credential p0Credential, key string, before p0IssueState, response *httptest.ResponseRecorder) {
	t.Helper()
	switch credential.p0 {
	case p0RefusedFirst:
		requireRefused(t, response, http.StatusForbidden, credential.code)
		requireP0IssueKept(t, rig.database, key, before)
	case p0Refused:
		requireP0Refusal(t, response)
		requireP0IssueKept(t, rig.database, key, before)
	case p0Written:
		if response.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s, want 200: the credential holds p0", response.Code, response.Body.String())
		}
		if after := readP0Issue(t, rig.database, key); !isP0(after.priority) {
			t.Errorf("%s after the write of priority 0: %s, want priority 0", key, after)
		}
	}
}

type p0IssueWrite struct {
	from []*int
	send func(t *testing.T, rig *legionStatusRig, credential p0Credential, from *int)
}

func p0Create(prefix string) p0IssueWrite {
	return p0IssueWrite{from: []*int{nil}, send: func(t *testing.T, rig *legionStatusRig, credential p0Credential, _ *int) {
		t.Helper()
		title := rig.title()
		response := credential.send(t, http.MethodPost, prefix+"/issues", map[string]any{
			"project": brokerTestProject, "title": title, "priority": 0, "force": true,
		})
		switch credential.p0 {
		case p0RefusedFirst:
			requireRefused(t, response, http.StatusForbidden, credential.code)
			requireNoIssueTitled(t, rig.brokerTokenRig, title)
		case p0Refused:
			requireP0Refusal(t, response)
			requireNoIssueTitled(t, rig.brokerTokenRig, title)
		case p0Written:
			if response.Code != http.StatusCreated {
				t.Fatalf("status=%d body=%s, want 201: the credential holds p0", response.Code, response.Body.String())
			}
			key := decodeBody[model.Issue](t, response).Key
			if made := readP0Issue(t, rig.database, key); !isP0(made.priority) {
				t.Errorf("%s as the create made it: %s, want priority 0", key, made)
			}
		}
	}}
}

func p0Patch(prefix string) p0IssueWrite {
	return p0IssueWrite{from: []*int{nil, new(2)}, send: func(t *testing.T, rig *legionStatusRig, credential p0Credential, from *int) {
		t.Helper()
		fields := map[string]any{}
		if from != nil {
			fields["priority"] = *from
		}
		key := rig.personIssue(t, fields).Key
		before := readP0Issue(t, rig.database, key)
		response := credential.send(t, http.MethodPatch, prefix+"/issues/"+key, map[string]any{"priority": 0})
		rig.requireP0Answer(t, credential, key, before, response)
	}}
}

var p0IssueWrites = map[string]p0IssueWrite{
	"POST /api/v1/issues":        p0Create("/api/v1"),
	"PATCH /api/v1/issues/{key}": p0Patch("/api/v1"),
	"POST /api/v2/issues":        p0Create("/api/v2"),
	"PATCH /api/v2/issues/{key}": p0Patch("/api/v2"),
}

func TestEveryOperationThatTakesAnIssuePriorityNeedsP0ForZero(t *testing.T) {
	t.Parallel()
	writes := slices.Sorted(maps.Keys(p0IssueWrites))

	rig := newLegionStatusRig(t)
	inventory := p0Inventory(t, rig)
	for _, operation := range writes {
		write := p0IssueWrites[operation]
		t.Run(operation, func(t *testing.T) {
			for _, from := range write.from {
				t.Run("an issue whose own priority is "+priorityName(from), func(t *testing.T) {
					for _, credential := range inventory {
						t.Run(credential.name, func(t *testing.T) { write.send(t, rig, credential, from) })
					}
				})
			}
		})
	}
}

func TestARefusedP0WriteWritesNothingElseOfItsRequest(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRigOn(t, testServerOptions{settle: time.Hour})
	shared := rig.credential(t, legionSharedToken)

	t.Run("a PATCH of priority 0 with a title and labels_add", func(t *testing.T) {
		key := rig.personIssue(t, map[string]any{"priority": 2, "labels": []string{"area"}}).Key
		before := readP0Issue(t, rig.database, key)
		refused := shared.send(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
			"priority": 0, "title": "A title the refused write would give", "labels_add": []string{"ops"},
		})
		requireP0Refusal(t, refused)
		requireP0IssueKept(t, rig.database, key, before)
	})

	t.Run("a create of priority 0 with a title and labels", func(t *testing.T) {
		title := rig.title()
		refused := shared.send(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": brokerTestProject, "title": title, "labels": []string{"area", "ops"}, "priority": 0, "force": true,
		})
		requireP0Refusal(t, refused)
		requireNoIssueTitled(t, rig.brokerTokenRig, title)
	})

	t.Run("a close with priority 0 of an issue whose document holds an unsettled edit", func(t *testing.T) {
		issue := rig.personIssue(t, map[string]any{"priority": 2, "spec": "Context\n"})
		if _, err := replaceDocumentText(rig.database, rig.served.deps.Docs, issue.PrimaryArtifactID,
			"Context\n\n:::ask{#p0-close urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::\n",
			model.Actor{Kind: "user", ID: brokerTestPerson}); err != nil {
			t.Fatalf("rig: a person types an ask block into %s's spec: %v", issue.Key, err)
		}
		before := readP0Issue(t, rig.database, issue.Key)
		versions := uploadedVersionCount(t, rig.database, issue.PrimaryArtifactID)
		askEvents := func() int64 {
			return countRows(t, rig.database, `select count(*) from events where issue_key = $1 and type like 'ask.%'`, issue.Key)
		}
		asked := askEvents()
		refused := shared.send(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "done", "priority": 0})
		requireP0Refusal(t, refused)
		requireP0IssueKept(t, rig.database, issue.Key, before)
		if after := uploadedVersionCount(t, rig.database, issue.PrimaryArtifactID); after != versions {
			t.Errorf("the refused close left %s's document with %d versions, want the %d it had: it settled the document", issue.Key, after, versions)
		}
		if after := askEvents(); after != asked {
			t.Errorf("the refused close appended %d ask events on %s, want none", after-asked, issue.Key)
		}
	})

	t.Run("a create of priority 0 naming an external ref already imported", func(t *testing.T) {
		const ref = "owner/repo#5637"
		imported := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": brokerTestProject, "external": ref})
		if imported.Code != http.StatusCreated {
			t.Fatalf("import %s as a person: status=%d body=%s", ref, imported.Code, imported.Body.String())
		}
		key := decodeBody[model.Issue](t, imported).Key
		before := readP0Issue(t, rig.database, key)
		answered := shared.send(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": brokerTestProject, "external": ref, "priority": 0,
		})
		if answered.Code != http.StatusOK {
			t.Fatalf("a create naming %s, which %s holds: status=%d body=%s, want 200 and that issue", ref, key, answered.Code, answered.Body.String())
		}
		if got := decodeBody[model.Issue](t, answered).Key; got != key {
			t.Errorf("a create naming %s answered %s, want %s, which holds it", ref, got, key)
		}
		if after := readP0Issue(t, rig.database, key); priorityName(after.priority) != priorityName(before.priority) {
			t.Errorf("%s after a create naming its ref with priority 0: %s, want its priority as it was: %s", key, after, before)
		}
	})
}

func TestTheIssuesOwnPriorityDecidesTheP0Check(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	shared := rig.credential(t, legionSharedToken)
	root := rig.personIssue(t, map[string]any{"priority": 0}).Key
	if made := readP0Issue(t, rig.database, root); !isP0(made.priority) {
		t.Fatalf("rig: the root a browser made at priority 0 is %s", made)
	}

	t.Run("a PATCH of priority 0 on a child with no own priority", func(t *testing.T) {
		child := rig.personIssue(t, map[string]any{"parent": root}).Key
		before := readP0Issue(t, rig.database, child)
		refused := shared.send(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"priority": 0})
		requireP0Refusal(t, refused)
		requireP0IssueKept(t, rig.database, child, before)
	})

	t.Run("a create of a child at priority 0", func(t *testing.T) {
		title := rig.title()
		refused := shared.send(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": brokerTestProject, "title": title, "parent": root, "priority": 0, "force": true,
		})
		requireP0Refusal(t, refused)
		requireNoIssueTitled(t, rig.brokerTokenRig, title)
	})

	t.Run("a create of a child with no priority", func(t *testing.T) {
		title := rig.title()
		refused := shared.send(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": brokerTestProject, "title": title, "parent": root, "force": true,
		})
		requireP0Refusal(t, refused)
		requireNoIssueTitled(t, rig.brokerTokenRig, title)
	})
}

func TestAWriteThatKeepsOrLowersP0OrSetsAnotherPriorityNeedsNoScope(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	shared := rig.credential(t, legionSharedToken)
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
			key := rig.personIssue(t, map[string]any{"priority": *patch.from}).Key
			var to any
			if patch.to != nil {
				to = *patch.to
			}
			written := shared.send(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"priority": to})
			if written.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s, want 200", written.Code, written.Body.String())
			}
			if after := readP0Issue(t, rig.database, key); priorityName(after.priority) != priorityName(patch.to) {
				t.Errorf("%s after the write: %s, want priority %s", key, after, priorityName(patch.to))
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
			body := map[string]any{"project": brokerTestProject, "title": rig.title(), "force": true}
			if create.priority != nil {
				body["priority"] = *create.priority
			}
			made := shared.send(t, http.MethodPost, "/api/v1/issues", body)
			if made.Code != http.StatusCreated {
				t.Fatalf("status=%d body=%s, want 201", made.Code, made.Body.String())
			}
			key := decodeBody[model.Issue](t, made).Key
			if stored := readP0Issue(t, rig.database, key); priorityName(stored.priority) != priorityName(create.priority) {
				t.Errorf("%s as the create made it: %s, want priority %s", key, stored, priorityName(create.priority))
			}
		})
	}
}

func TestTheP0RefusalComesBeforeTheClosedAndChangedRefusals(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	shared, browser := rig.credential(t, legionSharedToken), rig.credential(t, legionBrowserSignIn)
	refusals := []struct {
		credential legionCredential
		require    func(t *testing.T, response *httptest.ResponseRecorder, conflict string)
	}{
		{shared, func(t *testing.T, response *httptest.ResponseRecorder, _ string) {
			t.Helper()
			requireP0Refusal(t, response)
		}},
		{browser, func(t *testing.T, response *httptest.ResponseRecorder, conflict string) {
			t.Helper()
			requireRefused(t, response, http.StatusConflict, conflict)
		}},
	}

	t.Run("on a closed issue with no priority", func(t *testing.T) {
		for _, refusal := range refusals {
			t.Run(refusal.credential.name, func(t *testing.T) {
				key := rig.issue(t, nil, "", "done")
				before := readP0Issue(t, rig.database, key)
				response := refusal.credential.send(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"priority": 0})
				refusal.require(t, response, "ISSUE_CLOSED")
				requireP0IssueKept(t, rig.database, key, before)
			})
		}
	})

	t.Run("with a stale expected_sequence", func(t *testing.T) {
		for _, refusal := range refusals {
			t.Run(refusal.credential.name, func(t *testing.T) {
				key := rig.issue(t, nil, "", "")
				stale := readP0Issue(t, rig.database, key).lastSeq
				if moved := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"labels_add": []string{"moved"}}); moved.Code != http.StatusOK {
					t.Fatalf("move %s on as a person: status=%d body=%s", key, moved.Code, moved.Body.String())
				}
				before := readP0Issue(t, rig.database, key)
				response := refusal.credential.send(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
					"priority": 0, "expected_sequence": stale,
				})
				refusal.require(t, response, "ISSUE_CHANGED")
				requireP0IssueKept(t, rig.database, key, before)
			})
		}
	})
}

func TestTheP0RefusalOfAWriteUnderAParentNotYetCreatedComesAtOnce(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	for _, write := range []struct {
		name string
		body map[string]any
	}{
		{"a move", map[string]any{"priority": 0}},
		{"a close", map[string]any{"status": "done", "priority": 0}},
	} {
		t.Run(write.name, func(t *testing.T) {
			key := rig.issue(t, nil, "", "")
			before := readP0Issue(t, rig.database, key)
			var next int64
			if err := rig.database.Pool.QueryRow(t.Context(), `select next_number from projects where key = $1`, brokerTestProject).Scan(&next); err != nil {
				t.Fatalf("read %s's next issue number: %v", brokerTestProject, err)
			}
			unborn := fmt.Sprintf("%s-%d", brokerTestProject, next)
			hold := lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: unborn + "'s owner lock"}, store.IssueOwner(unborn))
			handler, pid := oneConnectionHandler(t, rig.served.deps)
			body := maps.Clone(write.body)
			body["parent"], body["actor"] = unborn, sessionActor()
			request := brokerRequest(t, http.MethodPatch, "/api/v1/issues/"+key, body, "Bearer agent-token", "")
			response, early := storetest.WaitForQueuedBehind(t, hold.Tx, pid, startResultRequest(handler, request))
			if !early {
				_ = hold.Tx.Rollback(context.Background())
				t.Fatalf("%s of %s with priority 0 and parent %s queued behind %s, want the p0 refusal at once", write.name, key, unborn, hold.Name)
			}
			hold.Release()
			requireP0Refusal(t, response)
			requireP0IssueKept(t, rig.database, key, before)
		})
	}
}

func TestACloseUnderAParentNotYetCreatedKeepsItsRefusalsAndSettlementBeforeTheParent(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	root := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, root, architectOf(childStatusArchitect))
	unbornParent := func(t *testing.T) (string, *lockstep.Hold) {
		t.Helper()
		var next int64
		if err := rig.database.Pool.QueryRow(t.Context(), `select next_number from projects where key = $1`, brokerTestProject).Scan(&next); err != nil {
			t.Fatalf("read %s's next issue number: %v", brokerTestProject, err)
		}
		unborn := fmt.Sprintf("%s-%d", brokerTestProject, next)
		return unborn, lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: unborn + "'s owner lock"}, store.IssueOwner(unborn))
	}
	atOnce := func(t *testing.T, what string, request *http.Request, hold *lockstep.Hold) *httptest.ResponseRecorder {
		t.Helper()
		handler, pid := oneConnectionHandler(t, rig.served.deps)
		response, early := storetest.WaitForQueuedBehind(t, hold.Tx, pid, startResultRequest(handler, request))
		hold.Release()
		if !early {
			t.Fatalf("%s queued behind %s, want its answer at once", what, hold.Name)
		}
		return response
	}

	for _, closing := range []struct {
		name   string
		send   func(t *testing.T, path string, body map[string]any) *http.Request
		status int
		code   string
	}{
		{"a close its caller may not make", func(t *testing.T, path string, body map[string]any) *http.Request {
			body["actor"] = sessionActor()
			return brokerRequest(t, http.MethodPatch, path, body, "Bearer agent-token", "")
		}, http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED"},
		{"a close by the architect's token, which names one project", func(t *testing.T, path string, body map[string]any) *http.Request {
			architect := newBrokerCaller(t)
			answer := liveNamedToken(architect.jkt)
			answer.Session = childStatusArchitect
			token := "token." + architect.jkt
			rig.broker.Says(token, answer)
			return architect.presenting(t, http.MethodPatch, path, token, body)
		}, http.StatusBadRequest, "PARENT_INPUT"},
	} {
		t.Run(closing.name, func(t *testing.T) {
			child := rig.issue(t, nil, root, "triage")
			unborn, hold := unbornParent(t)
			before := childStatusSnapshotOf(t, rig, root, child)
			response := atOnce(t, "the close of "+child, closing.send(t, "/api/v1/issues/"+child, map[string]any{"status": "done", "parent": unborn}), hold)
			if code := decodeBody[refusalAnswer](t, response).Code; response.Code != closing.status || code != closing.code {
				t.Fatalf("the close of %s under %s: status=%d body=%s, want %d %s as the base answers",
					child, unborn, response.Code, response.Body.String(), closing.status, closing.code)
			}
			requireChildStatusUnchanged(t, rig, before, root, child)
		})
	}

	t.Run("a close its caller may make", func(t *testing.T) {
		child := rig.personIssue(t, map[string]any{"spec": "Context\n"})
		if _, err := replaceDocumentText(rig.database, rig.served.deps.Docs, child.PrimaryArtifactID,
			"Context\n\n:::ask{#child-close urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::\n",
			model.Actor{Kind: "user", ID: brokerTestPerson}); err != nil {
			t.Fatal(err)
		}
		versions := uploadedVersionCount(t, rig.database, child.PrimaryArtifactID)
		unborn, hold := unbornParent(t)
		response := atOnce(t, "a person's close of "+child.Key, withPerson(brokerRequest(t, http.MethodPatch, "/api/v1/issues/"+child.Key,
			map[string]any{"status": "done", "parent": unborn}, "", ""), brokerTestPerson), hold)
		if code := decodeBody[refusalAnswer](t, response).Code; response.Code != http.StatusBadRequest || code != "PARENT_INPUT" {
			t.Fatalf("a person's close of %s under %s: status=%d body=%s, want 400 PARENT_INPUT", child.Key, unborn, response.Code, response.Body.String())
		}
		if after := uploadedVersionCount(t, rig.database, child.PrimaryArtifactID); after <= versions {
			t.Errorf("the close refused for its parent left %d document versions, as before it: want its pending edit settled first", after)
		}
	})
}
