// private_project_ask_lists_test.go holds the ask lists that name no owner in their path to the one
// rule of who reads a project (access.Resolve), as private_project_items_test.go holds the routes
// that name an item: the open asks of a project or of an author session, the Inbox and its counts,
// and the answers of a session and of a person. Each lists an ask of a private project only to a
// caller who reads that project, and lists the public project's asks to everyone, as it always did.
package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// askListRig is the private-item rig with an ask of each project opened by one session, answered
// by the owner, so every list under test holds both asks for a caller who reads both projects.
type askListRig struct {
	*privateItemRig
	session                 string
	privateAsk, publicAsk   string
	privateText, publicText string
}

func newAskListRig(t *testing.T) *askListRig {
	t.Helper()
	// The broker token that lists the private project proves its own session, so that session
	// authors both asks and the lists by session hold them both.
	rig := &askListRig{privateItemRig: newPrivateItemRig(t, testServerOptions{}), session: brokerTestSession}
	rig.privateText = "Which way, the private project's list ask?"
	rig.publicText = "Which way, the public project's list ask?"
	// The private project's ask is opened through the broker token that lists it, since the shared
	// token the session helper presents names no project and reads no private one.
	opened := rig.send(t, namingToken, http.MethodPost, "/api/v1/issues/"+rig.private.issue+"/asks", map[string]any{
		"question": rig.privateText, "actor": map[string]any{"kind": "session", "id": rig.session},
		"options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	})
	requireTaken(t, "open the private project's ask", opened, http.StatusCreated)
	rig.privateAsk = decodeBody[model.Ask](t, opened).ID
	rig.publicAsk = openAskAs(t, rig.handler, rig.public.issue, rig.session, rig.publicText)
	return rig
}

// askList is one read under test: its name, its path, and whether it answers counts alone
// (counts), since a count names no ask and is read rather than searched.
type askList struct {
	name, path string
	counts     bool
}

// lists is each read whose path names no owner to hold its caller to.
func (rig *askListRig) lists() []askList {
	return []askList{
		{name: "GET /api/v1/asks/open?project=", path: "/api/v1/asks/open?project=" + privateTestProject},
		{name: "GET /api/v1/asks/open?author_session=", path: "/api/v1/asks/open?author_session=" + rig.session},
		{name: "GET /api/v1/inbox", path: "/api/v1/inbox"},
		{name: "GET /api/v1/inbox?project=", path: "/api/v1/inbox?project=" + privateTestProject},
		{name: "GET /api/v1/me/asks/by-session", path: "/api/v1/me/asks/by-session", counts: true},
		{name: "GET /api/v1/me/asks/waiting-count", path: "/api/v1/me/asks/waiting-count", counts: true},
		{name: "GET /api/v1/projects/{key}/asks/waiting-count", path: "/api/v1/projects/" + privateTestProject + "/asks/waiting-count", counts: true},
		{name: "GET /api/v1/me/answers", path: "/api/v1/me/answers"},
		{name: "GET /api/v1/agents/" + rig.session + "/answers", path: "/api/v1/agents/" + rig.session + "/answers"},
	}
}

// TestAnAskListNamesNoAskOfAProjectItsCallerCannotRead: each ask list whose path names no owner
// answers the unlisted person nothing of the private project's ask - neither its id, nor its
// question, nor its issue's key - and no count of one: the counts the private project's owner
// reads, which the private ask alone makes, are zero for that person. The owner's own answer is
// the control: each list answers them 200, and each counting list counts the private ask for them.
func TestAnAskListNamesNoAskOfAProjectItsCallerCannotRead(t *testing.T) {
	t.Parallel()
	rig := newAskListRig(t)
	for _, list := range rig.lists() {
		hidden := dispatchRequest(t, rig.handler, http.MethodGet, list.path, nil, unlistedPerson)
		if hidden.Code != http.StatusOK && hidden.Code != http.StatusNotFound {
			t.Errorf("%s: the unlisted person is answered %d %s, want 200 or the 404 of a project they cannot see",
				list.name, hidden.Code, strings.TrimSpace(hidden.Body.String()))
			continue
		}
		for _, named := range []string{rig.privateAsk, rig.privateText, rig.private.issue} {
			if strings.Contains(hidden.Body.String(), named) {
				t.Errorf("%s: the unlisted person's answer names %q of the private project: %s", list.name, named, strings.TrimSpace(hidden.Body.String()))
			}
		}
		owner := dispatchRequest(t, rig.handler, http.MethodGet, list.path, nil, brokerTestPerson)
		if owner.Code != http.StatusOK {
			t.Errorf("%s: the owner is answered %d %s, want 200", list.name, owner.Code, strings.TrimSpace(owner.Body.String()))
			continue
		}
		if !list.counts {
			continue
		}
		ownerCount, hiddenCount := askCountIn(t, owner), askCountIn(t, hidden)
		if ownerCount == 0 {
			t.Errorf("%s: the owner's count is 0, so this list counts nothing of the private project and the test proves nothing: %s",
				list.name, strings.TrimSpace(owner.Body.String()))
		}
		if hiddenCount != 0 {
			t.Errorf("%s: the unlisted person's answer counts %d asks of the private project: %s",
				list.name, hiddenCount, strings.TrimSpace(hidden.Body.String()))
		}
	}
}

// askCountIn is the count a waiting-count answer holds, and 0 for any other answer: the counts
// name no ask, so a count above zero is what tells the unlisted person a private ask waits.
func askCountIn(t *testing.T, response *httptest.ResponseRecorder) int {
	t.Helper()
	var counted struct {
		Count    int `json:"count"`
		Sessions []struct {
			WaitingOnYou   int `json:"waiting_on_you"`
			WaitingOnAgent int `json:"waiting_on_agent"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &counted); err != nil {
		return 0
	}
	total := counted.Count
	for _, session := range counted.Sessions {
		total += session.WaitingOnYou + session.WaitingOnAgent
	}
	return total
}

// TestAnAskListNamesEveryAskOfAProjectItsCallerReads is the control of the test above: the person
// the private project's access list names reads the private ask in each list that names it for the
// owner, so no list is held to less than the access rule gives. A counting list is left to the test
// above, whose counts are of the asks waiting on the caller, which the owner and that person do
// not share.
func TestAnAskListNamesEveryAskOfAProjectItsCallerReads(t *testing.T) {
	t.Parallel()
	rig := newAskListRig(t)
	named := 0
	for _, list := range rig.lists() {
		owner := dispatchRequest(t, rig.handler, http.MethodGet, list.path, nil, brokerTestPerson)
		if list.counts || !strings.Contains(owner.Body.String(), rig.privateAsk) {
			continue
		}
		named++
		listed := dispatchRequest(t, rig.handler, http.MethodGet, list.path, nil, listedPerson)
		if listed.Code != http.StatusOK || !strings.Contains(listed.Body.String(), rig.privateAsk) {
			t.Errorf("%s: the person the access list names is answered %d %s, which does not name the private project's ask the owner reads",
				list.name, listed.Code, strings.TrimSpace(listed.Body.String()))
		}
	}
	if named == 0 {
		t.Fatal("no list names the private project's ask to its owner, so this control proves nothing")
	}
}

// TestAnAskOfAPrivateProjectIsAskedOfNobodyWhoCannotSeeIt: an ask addressed to a person who does
// not read its project is refused at its creation, naming the person and the project, and nothing
// is stored; the same ask addressed to the project's owner, to the person its access list names,
// or to anyone on a public project's issue, is taken.
func TestAnAskOfAPrivateProjectIsAskedOfNobodyWhoCannotSeeIt(t *testing.T) {
	t.Parallel()
	rig := newPrivateItemRig(t, testServerOptions{})
	ask := func(issue, askedOf string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
			"question": "Which way, " + askedOf + "?", "asked_of": askedOf,
			"options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
		}, brokerTestPerson)
	}
	before := askCount(t, rig.database, rig.private.issue)
	refused := ask(rig.private.issue, unlistedPerson)
	if _, message := refusalOf(t, refused); refused.Code != http.StatusBadRequest ||
		!strings.Contains(message, unlistedPerson) || !strings.Contains(message, privateTestProject) {
		t.Errorf("an ask of the private project asked of the unlisted person: status=%d body=%s, want 400 naming %s and %s",
			refused.Code, strings.TrimSpace(refused.Body.String()), unlistedPerson, privateTestProject)
	}
	if after := askCount(t, rig.database, rig.private.issue); after != before {
		t.Errorf("the refused ask left %d asks on %s, want the %d it had", after, rig.private.issue, before)
	}
	for _, taken := range []struct{ issue, askedOf string }{
		{rig.private.issue, brokerTestPerson},
		{rig.private.issue, listedPerson},
		{rig.public.issue, unlistedPerson},
	} {
		if response := ask(taken.issue, taken.askedOf); response.Code != http.StatusCreated {
			t.Errorf("an ask on %s asked of %s: status=%d body=%s, want 201",
				taken.issue, taken.askedOf, response.Code, strings.TrimSpace(response.Body.String()))
		}
	}
}

// askCount is how many asks the issue holds.
func askCount(t *testing.T, database *store.Store, issue string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from asks where issue_key = $1`, issue).Scan(&count); err != nil {
		t.Fatalf("count the asks of %s: %v", issue, err)
	}
	return count
}
