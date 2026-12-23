// issue_p0_scope_test.go holds Dispatch to G1 of dispatch://INFRA-5637: a write that makes an
// issue's own priority 0 (P0) needs a credential that holds the p0 scope (model.ScopeP0). A
// priority of 0 on a new issue, or on an issue whose own priority is another or none, from any
// other credential is refused 403 OAUTH_SCOPE_REQUIRED with the challenge naming p0, before every
// refusal that reads the issue, and the write writes nothing of its request. A write that keeps P0,
// lowers it or sets 1 to 3 needs no scope. For a priority of 0 the issue's own priority decides,
// never the one it inherits. A clear, a move and a new issue with no priority can make work P0 by
// the priority it takes from an issue above it, and then need p0 too: J2 of dispatch://INFRA-5793,
// which issue_resolved_priority_test.go holds.
//
// The tests send their writes from the credentials of one inventory (p0Inventory): those of
// newLegionStatusRigOn, and three personal tokens. They need
// DISPATCH_TEST_DATABASE_URL, as every test of this package that opens a store.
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
)

// p0Verdict is what the server does with a credential's write that makes an issue's own priority
// 0.
type p0Verdict int

const (
	// p0Refused is a credential that does not hold p0: the write is refused 403
	// OAUTH_SCOPE_REQUIRED naming p0, and writes nothing.
	p0Refused p0Verdict = iota
	// p0Written is a credential that holds p0: the write is taken.
	p0Written
	// p0RefusedFirst is a credential that a check in front of the handler refuses for every
	// write, with a code of its own (legionRefusedFirst).
	p0RefusedFirst
)

// p0Credential is one credential of the inventory and what the server does with its write of P0.
type p0Credential struct {
	legionCredential
	p0 p0Verdict
}

// The three personal tokens the inventory adds to newLegionStatusRigOn's credentials.
const (
	p0TokenAlone         = "a personal token holding p0 alone"
	p0TokenPersonApprove = "a personal token holding person and approve"
	p0TokenAll           = "a personal token holding person, approve and p0"
)

// p0Inventory is every credential of rig, which newLegionStatusRigOn built, and three personal
// tokens of the rig's person: one holding p0 alone, one holding person and approve (the shape of
// a token a person minted before p0), and one holding person, approve and p0.
//
//   - Written: a browser sign-in, the token holding p0 alone, and the token holding person,
//     approve and p0. Of rig's credentials only the browser sign-in holds p0.
//   - Refused for want of p0: every other credential that reaches the handler.
//   - Refused in front of the handler, each with its own code: the read-only broker token (403
//     READ_ONLY_TOKEN) and the broker token naming a service and no person (403
//     SIGN_IN_REQUIRED), the checks newLegionStatusRigOn marks legionRefusedFirst.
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

// personIssue makes, as the rig's person at a browser, an issue of brokerTestProject with a new
// title and fields beside it (a priority, a parent, labels, a spec), and answers it as the create
// answered it.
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

// p0IssueState is what a refused write of P0 leaves as it was on an issue: its own priority, its
// status, title and labels, the sequence every write of it moves, and its newest event.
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

// priorityName is an own priority as a failure line names it.
func priorityName(priority *int) string {
	if priority == nil {
		return "none"
	}
	return fmt.Sprint(*priority)
}

// isP0 is whether an own priority is 0.
func isP0(priority *int) bool {
	return priority != nil && *priority == 0
}

// requireP0IssueKept fails unless key is as before: a refused write of P0 changes no priority,
// status, title or label, and appends no event.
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

// requireP0Refusal fails unless response is the refusal of a write of P0 from a credential that
// does not hold p0: 403 OAUTH_SCOPE_REQUIRED, the challenge RFC 6750 gives a credential that
// lacks the p0 scope, and a message that names p0. The message's words are the server's.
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

// requireNoIssueTitled fails unless a refused create left no issue titled title, in any project,
// and no near_copy_checks row of that title. A create's near_copy_checks row may be written after
// its answer (recordNearCopyCheck), so it waits out the server's detached writes first.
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

// requireP0Answer fails unless response is what the server owes credential for its write of
// priority 0 on key, whose state before the write was before: a refusal that leaves key as it
// was, or, from a credential that holds p0, 200 and key at priority 0.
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

// p0IssueWrite is one write of p0IssueWrites: a write of priority 0 that send sends from one
// credential on an issue it makes for that credential and that case. from is each own priority
// the issue holds before the write, nil being none; a create has none alone.
type p0IssueWrite struct {
	from []*int
	send func(t *testing.T, rig *legionStatusRig, credential p0Credential, from *int)
}

// p0Create is the create of an issue at priority 0 under the path prefix of one version
// (/api/v1 or /api/v2), which both answer with the issue alike.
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

// p0Patch is the change of an issue's priority to 0 under the path prefix of one version.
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

// p0IssueWrites are the requests of TestEveryOperationThatTakesAnIssuePriorityNeedsP0ForZero, by
// the operation, as "METHOD path", that each one sends.
var p0IssueWrites = map[string]p0IssueWrite{
	"POST /api/v1/issues":        p0Create("/api/v1"),
	"PATCH /api/v1/issues/{key}": p0Patch("/api/v1"),
	"POST /api/v2/issues":        p0Create("/api/v2"),
	"PATCH /api/v2/issues/{key}": p0Patch("/api/v2"),
}

// TestEveryOperationThatTakesAnIssuePriorityNeedsP0ForZero: for each write of p0IssueWrites, for
// an issue whose own priority is none and one at 2 (a create has the first
// alone), and for each credential of p0Inventory, it writes priority 0 on an issue of its own,
// made for that credential and that case, so no earlier write makes a later one a write that
// keeps P0. A credential that holds p0 writes it, and the stored own priority is 0. Every other
// credential that reaches the handler is refused 403 OAUTH_SCOPE_REQUIRED naming p0, and the
// issue keeps its priority and last_seq, or, for a create, the project holds no issue with its
// title. The two credentials a check in front of the handler refuses keep their own codes.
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

// TestARefusedP0WriteWritesNothingElseOfItsRequest: the shared token's write of priority 0 is
// refused whole, and nothing else of its request is written. A PATCH that sends a title and
// labels_add beside it leaves the title, the labels and the issue's newest event as they were. A
// create that sends a title and labels beside it leaves no issue and no near_copy_checks row for
// that title. A PATCH that closes an open issue at priority 2 beside it, whose document holds an
// edit the close's settlement would save, leaves the issue open, its document with no new version,
// and no ask event appended. A create naming an external ref already imported is answered that
// issue as before, and the issue's priority does not change.
func TestARefusedP0WriteWritesNothingElseOfItsRequest(t *testing.T) {
	t.Parallel()
	// Settlement an hour away: the edit the close's case writes is still unsettled when the
	// close is refused, so only a settlement the close ran could save it.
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
		// The person types a decision block into the spec through its room, as a browser does: an
		// edit that is no version until a settlement saves it, and a block that is no ask until a
		// settlement credits it (replaceDocumentText).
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

// TestTheIssuesOwnPriorityDecidesTheP0Check: under a root that a browser made P0, the shared
// token's write of priority 0 on a child with no own priority is refused 403 naming p0, and so is
// a create of a child at priority 0: the priority the child inherits is not its own. A create of a
// child that names no priority is refused too, since the new child would read P0 from the root and
// the shared token's session is no architect of it (J2 of dispatch://INFRA-5793).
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

// TestAWriteThatKeepsOrLowersP0OrSetsAnotherPriorityNeedsNoScope: the shared token, which holds no
// scope, writes priority 0 on an issue at P0, moves an issue from P0 to 1 and to none, moves one
// from 2 to 1, and creates issues at priority 1, at 3 and with none. None of them makes an issue's
// own priority 0.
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

// TestTheP0RefusalComesBeforeTheClosedAndChangedRefusals: the p0 check is the first refusal of a
// PATCH. On a closed issue with no priority, the shared token's write of priority 0 is refused 403
// naming p0, where a browser's, which holds p0, is 409 ISSUE_CLOSED. On an open issue, the same
// write with a stale expected_sequence is refused 403 naming p0 from the shared token, and 409
// ISSUE_CHANGED from a browser. No refusal changes the issue.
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
