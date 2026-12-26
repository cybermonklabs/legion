package api

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const formerDefault = "former-default@example.com"

// formerDefaultFixture is a private project whose default assignee no item names, read by one
// limited member, with an open ask on an issue and one on a document that both wait on that default.
type formerDefaultFixture struct {
	accessFixture
	served           *server
	issue            string
	documentAsks     string
	ask, documentAsk model.Ask
}

func newFormerDefaultFixture(t *testing.T) formerDefaultFixture {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: newAsOfListener(t)})
	f := formerDefaultFixture{accessFixture: accessFixture{handler: handler, database: database, deps: deps}, served: served}
	for _, login := range []string{accessOwner, formerDefault} {
		seedMember(t, database, deps, login, "full", "")
	}
	seedMember(t, database, deps, accessRestricted, "restricted", "")
	f.project(t, "FALLBACK")
	namedPersonStatus(t, "add limited reader", f.send(t, http.MethodPut,
		"/api/v2/projects/FALLBACK/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK)
	f.makePrivate(t, "FALLBACK")
	f.setDefault(t, formerDefault)
	f.issue = createdIssue(t, "create unassigned issue", f.send(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "FALLBACK", "title": "Unassigned work", "spec": "# Unassigned work", "unassigned": true}, accessOwner)).Key
	f.ask = f.openAsk(t, "/api/v1/issues/"+f.issue+"/asks", map[string]string{"question": "Who can review?"}, accessRestricted)
	document := f.send(t, http.MethodPost, "/api/v1/projects/FALLBACK/artifacts",
		map[string]string{"name": "notes.md", "content": "# Review notes"}, accessOwner)
	namedPersonStatus(t, "create a standalone document", document, http.StatusCreated)
	f.documentAsks = "/api/v1/artifacts/" + decodeBody[artifactUploadResponse](t, document).Artifact.ID + "/asks"
	f.documentAsk = f.openAsk(t, f.documentAsks, map[string]string{"question": "Who can review this document?"}, accessRestricted)
	return f
}

func (f formerDefaultFixture) setDefault(t *testing.T, login string) {
	t.Helper()
	namedPersonStatus(t, "set project default", f.send(t, http.MethodPut, "/api/v1/projects/FALLBACK/default-assignee",
		map[string]string{"assignee": login}, accessOwner), http.StatusOK)
}

func (f formerDefaultFixture) openAsk(t *testing.T, path string, body map[string]string, login string) model.Ask {
	t.Helper()
	opened := f.send(t, http.MethodPost, path, body, login)
	namedPersonStatus(t, "open an ask at "+path, opened, http.StatusCreated)
	return decodeBody[model.Ask](t, opened)
}

// cutThenReplaceDefault answers a cut at which formerDefault was the project's default, once the
// project's default is its owner.
func (f formerDefaultFixture) cutThenReplaceDefault(t *testing.T) asof.Cut {
	t.Helper()
	awaitBackgroundWrites(t, f.served)
	safeHorizon(t, f.served)
	cut := databaseCut(t, f.database)
	awaitTextVersionsPast(t, f.database, cut)
	f.setDefault(t, accessOwner)
	awaitBackgroundWrites(t, f.served)
	safeHorizon(t, f.served)
	return cut
}

// nameTheFormerDefault answers the id of the comment that names them.
func (f formerDefaultFixture) nameTheFormerDefault(t *testing.T) string {
	t.Helper()
	return createdID(t, f.send(t, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments",
		map[string]string{"body": "For [@Reader](dispatch://person/" + formerDefault + ")."}, accessOwner))
}

func TestLimitedAskHistoryOmitsAnUnnamedFormerDefault(t *testing.T) {
	t.Parallel()
	f := newFormerDefaultFixture(t)
	path := "/api/v1/asks/" + f.ask.ID
	const key = "former-default-ask-edit"
	edit := map[string]string{"question": "Who can review these notes?"}
	write := func() (model.Ask, bool) {
		t.Helper()
		response := keyedRequest(t, f.handler, http.MethodPatch, "/api/v2/asks/"+f.ask.ID, edit, accessRestricted, key)
		namedPersonStatus(t, "edit or replay the ask", response, http.StatusOK)
		return decodeBody[model.Ask](t, response), response.Header().Get("Idempotency-Replayed") == "?1"
	}
	if got, replay := write(); got.WaitingOnPerson != formerDefault || replay {
		t.Fatalf("the original write answered waiting_on_person=%q replay=%t; want the current default and a fresh write", got.WaitingOnPerson, replay)
	}
	cut := f.cutThenReplaceDefault(t)
	read := func(login string, want string) {
		t.Helper()
		v1 := f.send(t, http.MethodGet, withAsOf(t, path, cut), nil, login)
		namedPersonStatus(t, "read the ask at the cut in v1", v1, http.StatusOK)
		if got := decodeBody[askRead](t, v1).Ask.WaitingOnPerson; got != want {
			t.Errorf("v1 historical waiting_on_person as %s = %q; want %q", login, got, want)
		}
		list := f.send(t, http.MethodGet, withAsOf(t, "/api/v1/issues/"+f.issue+"/asks", cut), nil, login)
		namedPersonStatus(t, "read the issue's ask list at the cut", list, http.StatusOK)
		detail := f.send(t, http.MethodGet, withAsOf(t, "/api/v1/issues/"+f.issue, cut), nil, login)
		namedPersonStatus(t, "read the issue's embedded asks at the cut", detail, http.StatusOK)
		artifactList := f.send(t, http.MethodGet, withAsOf(t, f.documentAsks, cut), nil, login)
		namedPersonStatus(t, "read the standalone document's asks at the cut", artifactList, http.StatusOK)
		for _, source := range []struct {
			name string
			id   string
			asks []model.Ask
		}{
			{"issue ask list", f.ask.ID, decodeBody[[]model.Ask](t, list)},
			{"issue detail", f.ask.ID, decodeBody[struct {
				OpenAsks []model.Ask `json:"open_asks"`
			}](t, detail).OpenAsks},
			{"document ask list", f.documentAsk.ID, decodeBody[[]model.Ask](t, artifactList)},
		} {
			at := slices.IndexFunc(source.asks, func(candidate model.Ask) bool { return candidate.ID == source.id })
			if at < 0 {
				t.Errorf("%s as %s did not contain ask %s", source.name, login, source.id)
			} else if got := source.asks[at].WaitingOnPerson; got != want {
				t.Errorf("%s as %s: historical waiting_on_person=%q, want %q", source.name, login, got, want)
			}
		}
	}
	replay := func(want string) {
		t.Helper()
		got, replayed := write()
		if !replayed || got.WaitingOnPerson != want {
			t.Errorf("waiting_on_person=%q replay=%t; want %q in a replay", got.WaitingOnPerson, replayed, want)
		}
	}
	read(accessOwner, formerDefault)
	read(accessRestricted, "")
	replay(formerDefault)
	f.nameTheFormerDefault(t)
	read(accessRestricted, formerDefault)
	replay(formerDefault)
}

func TestThePastOpenAsksOmitAnUnnamedFormerDefault(t *testing.T) {
	t.Parallel()
	f := newFormerDefaultFixture(t)
	cut := f.cutThenReplaceDefault(t)
	read := func(login, want string) {
		t.Helper()
		response := f.send(t, http.MethodGet, withAsOf(t, "/api/v1/asks/open?project=FALLBACK", cut), nil, login)
		namedPersonStatus(t, "read the project's open asks at the cut", response, http.StatusOK)
		waiting := map[string]string{}
		for _, ask := range decodeBody[openAsksResponse](t, response).Asks {
			waiting[ask.ID] = ask.WaitingOnPerson
		}
		for _, ask := range []struct{ name, id string }{{"issue's", f.ask.ID}, {"document's", f.documentAsk.ID}} {
			if got, listed := waiting[ask.id]; !listed || got != want {
				t.Errorf("the %s ask as %s: listed %t, waiting_on_person=%q; want it listed with %q", ask.name, login, listed, got, want)
			}
		}
		if want == "" && strings.Contains(response.Body.String(), formerDefault) {
			t.Errorf("the open asks at the cut as %s name the former default: %s", login, response.Body)
		}
	}
	read(accessOwner, formerDefault)
	read(accessRestricted, "")
	f.nameTheFormerDefault(t)
	read(accessRestricted, formerDefault)
}

// TestAPersonsAnswersNameNoFormerDefault: neither version of a person's own answers has a past
// read, and the present one names the person an ask waits on now.
func TestAPersonsAnswersNameNoFormerDefault(t *testing.T) {
	t.Parallel()
	f := newFormerDefaultFixture(t)
	answered := f.openAsk(t, "/api/v1/issues/"+f.issue+"/asks", map[string]string{"question": "Is the draft ready?"}, accessOwner)
	namedPersonStatus(t, "answer the ask that waits on the default", f.send(t, http.MethodPost, "/api/v1/asks/"+answered.ID+"/answer",
		map[string]any{"text": "It is.", "expected_edited_at": nil}, accessRestricted), http.StatusOK)
	before := f.send(t, http.MethodGet, "/api/v1/me/answers", nil, accessRestricted)
	namedPersonStatus(t, "read the answers while the default stands", before, http.StatusOK)
	if !strings.Contains(before.Body.String(), formerDefault) {
		t.Fatalf("the answers do not name the person the ask waits on: %s", before.Body)
	}
	cut := f.cutThenReplaceDefault(t)
	for _, version := range []struct {
		path    string
		refusal apicode.Code
	}{
		{"/api/v1/me/answers", apicode.AsOfNotServed},
		{"/api/v2/me/answers", apicode.QueryKeyUnknown},
	} {
		for _, login := range []string{accessRestricted, accessOwner} {
			past := f.send(t, http.MethodGet, withAsOf(t, version.path, cut), nil, login)
			wantAccess(t, version.path+" at a cut as "+login, past, http.StatusBadRequest, version.refusal)
		}
		present := f.send(t, http.MethodGet, version.path, nil, accessRestricted)
		namedPersonStatus(t, "read "+version.path, present, http.StatusOK)
		if body := present.Body.String(); !strings.Contains(body, answered.ID) || strings.Contains(body, formerDefault) {
			t.Errorf("%s: want the answer to ask %s and not the former default: %s", version.path, answered.ID, body)
		}
	}
}

// TestALimitedMembersPastInboxFindsNoHiddenFormerDefault: at a cut, a limited member who filters
// either Inbox by the hidden former default gets the answer of a login nobody has. An ask listed
// with its waiting_on_person left out would confirm the guess.
func TestALimitedMembersPastInboxFindsNoHiddenFormerDefault(t *testing.T) {
	t.Parallel()
	f := newFormerDefaultFixture(t)
	ownersAsk := f.openAsk(t, "/api/v1/issues/"+f.issue+"/asks",
		map[string]string{"question": "Is the draft ready?", "asked_of": accessOwner}, accessOwner)
	cut := f.cutThenReplaceDefault(t)
	const nobody = "nobody-has-this@example.com"
	filters := []string{"/api/v1/inbox?assignee=", "/api/v2/me/inbox?waiting_on="}
	read := func(filter, person, login string) *httptest.ResponseRecorder {
		t.Helper()
		response := f.send(t, http.MethodGet, withAsOf(t, filter+url.QueryEscape(person), cut), nil, login)
		namedPersonStatus(t, filter+person+" at the cut as "+login, response, http.StatusOK)
		return response
	}
	wantAsks := func(filter, person, login string, want map[string]string) {
		t.Helper()
		if got := pastInboxWaiting(t, filter, read(filter, person, login)); !maps.Equal(got, want) {
			t.Errorf("%s%s at the cut as %s: asks and whom each waits on %v, want %v", filter, person, login, got, want)
		}
	}
	formers := map[string]string{f.ask.ID: formerDefault, f.documentAsk.ID: formerDefault}
	for _, filter := range filters {
		hidden, missing := read(filter, formerDefault, accessRestricted), read(filter, nobody, accessRestricted)
		if got, want := strings.ReplaceAll(hidden.Body.String(), formerDefault, nobody), missing.Body.String(); got != want {
			t.Errorf("%s at the cut: the hidden former default answers %s, and a login nobody has %s; want one answer", filter, got, want)
		}
		sent := func(person string) sightCall { return sightCall{sent: []string{person, url.QueryEscape(person)}} }
		if !sightSameHeaders(hidden.Header(), sent(formerDefault), missing.Header(), sent(nobody)) {
			t.Errorf("%s at the cut: the hidden former default's headers %v, and a login nobody has %v; want one answer",
				filter, hidden.Header(), missing.Header())
		}
		wantAsks(filter, nobody, accessRestricted, nil)
		wantAsks(filter, accessOwner, accessRestricted, map[string]string{ownersAsk.ID: accessOwner})
		wantAsks(filter, formerDefault, accessOwner, formers)
	}
	for _, path := range []string{"/api/v1/inbox", "/api/v2/me/inbox?waiting_on=anyone"} {
		for login, person := range map[string]string{accessRestricted: "", accessOwner: formerDefault} {
			whole := f.send(t, http.MethodGet, withAsOf(t, path, cut), nil, login)
			namedPersonStatus(t, path+" at the cut as "+login, whole, http.StatusOK)
			want := map[string]string{f.ask.ID: person, f.documentAsk.ID: person, ownersAsk.ID: accessOwner}
			if got := pastInboxWaiting(t, path, whole); !maps.Equal(got, want) {
				t.Errorf("%s at the cut as %s: asks and whom each waits on %v, want %v", path, login, got, want)
			}
		}
	}
	past := f.send(t, http.MethodGet, withAsOf(t, "/api/v2/asks?waiting_on="+url.QueryEscape(formerDefault), cut), nil, accessRestricted)
	wantAccess(t, "the v2 question list at a cut", past, http.StatusBadRequest, apicode.QueryKeyUnknown)
	f.nameTheFormerDefault(t)
	for _, filter := range filters {
		wantAsks(filter, formerDefault, accessRestricted, formers)
	}
}

// TestAPastInboxKeepsTheNamesOfItsSnapshot: the one comment that names the former default is
// deleted while a limited member's filter by that person is read. The answer is the one its
// snapshot gives, each ask with its person; an ask listed without one would confirm the person
// just as the member stops being allowed to know them. The next read finds no ask.
func TestAPastInboxKeepsTheNamesOfItsSnapshot(t *testing.T) {
	t.Parallel()
	f := newFormerDefaultFixture(t)
	cut := f.cutThenReplaceDefault(t)
	for _, inbox := range []struct{ name, filter string }{
		{"v1", "/api/v1/inbox?assignee="},
		{"v2", "/api/v2/me/inbox?waiting_on="},
	} {
		for _, boundary := range []struct{ name, statement string }{
			{"before the names are read", " as waiting_on_person"},
			{"after the names are read", "item_events as ("},
		} {
			t.Run(inbox.name+" "+boundary.name, func(t *testing.T) {
				commits := storetest.NewCommitBetweenReads(boundary.statement)
				reader, _, _ := newTestServer(t, testServerOptions{store: storetest.TracedStore(t, f.database, commits)})
				naming := f.nameTheFormerDefault(t)
				read := func() map[string]string {
					t.Helper()
					response := dispatchRequest(t, reader, http.MethodGet,
						withAsOf(t, inbox.filter+url.QueryEscape(formerDefault), cut), nil, accessRestricted)
					namedPersonStatus(t, "filter by the former default at the cut", response, http.StatusOK)
					return pastInboxWaiting(t, inbox.filter, response)
				}
				commits.Arm(func() {
					namedPersonStatus(t, "delete the comment that names them", f.send(t, http.MethodDelete,
						"/api/v1/comments/"+naming, nil, accessOwner), http.StatusOK)
				})
				got := read()
				if !commits.Fired() {
					t.Fatalf("no statement of the read held %q, so nothing was deleted during it", boundary.statement)
				}
				if want := map[string]string{f.ask.ID: formerDefault, f.documentAsk.ID: formerDefault}; !maps.Equal(got, want) {
					t.Errorf("asks and whom each waits on %v, want its snapshot's %v", got, want)
				}
				if after := read(); len(after) != 0 {
					t.Errorf("the read after the delete finds %v, want no ask", after)
				}
			})
		}
	}
}

// pastInboxWaiting is the asks an Inbox answers, each with the person it says the ask waits on.
func pastInboxWaiting(t *testing.T, path string, response *httptest.ResponseRecorder) map[string]string {
	t.Helper()
	type row struct {
		ID              string `json:"id"`
		WaitingOnPerson string `json:"waiting_on_person"`
	}
	var asks []row
	if strings.HasPrefix(path, "/api/v1/") {
		asks = decodeBody[[]row](t, response)
	} else {
		for _, item := range decodeBody[struct {
			Items []struct {
				Ask row `json:"ask"`
			} `json:"items"`
		}](t, response).Items {
			asks = append(asks, item.Ask)
		}
	}
	waiting := make(map[string]string, len(asks))
	for _, ask := range asks {
		waiting[ask.ID] = ask.WaitingOnPerson
	}
	return waiting
}
