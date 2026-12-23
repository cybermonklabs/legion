// references_private_project_test.go holds the reads of the reference graph beside reference-targets
// to the one rule of who reads a project (access.Resolve), as
// reference_targets_private_project_test.go holds reference-targets: a references read of a record
// of a private project, by its backlinks or by its links, answers a caller that does not read the
// project exactly as the same read of a record no row holds; an edge whose far node is a record of
// such a project is no edge of a read of a public record; no backlink count a read answers counts
// such an edge; the count of an ask in an event's payload is its reader's own, as that reader's
// read of the ask counts it, where a payload every subscriber shares carries none; and the event of
// a write names no record of such a project unless the event is that project's own. Each test
// reads as every kind of reader that does not read the private project (everyDeniedReader). The
// owner and the person the project's access list names are the control of each. The rig is
// private_project_documents_test.go's.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// privateCommentWords are words of the comment on the private project's issue alone, which no
// answer to a caller that does not read the project may carry.
const privateCommentWords = "PRIVATECOMMENTWORDS"

// restrictedPerson is a restricted member whom the access list of brokerTestProject names, and no
// other project's: they read that public project alone.
const restrictedPerson = "frank@example.com"

// privateReferencesRig is the rig of private_project_documents_test.go, on a server that verifies
// service-account tokens of issuer, with an ask on the public project's issue, a comment on the
// private project's issue that mentions the public issue and that ask, and a comment on the public
// issue that mentions the private issue.
type privateReferencesRig struct {
	*privateDocumentRig
	issuer                             *serviceTokenIssuer
	ask, privateComment, publicComment string
}

// newPrivateReadersRig builds the rig with none of its mentions, for a test that writes its own.
func newPrivateReadersRig(t *testing.T) *privateReferencesRig {
	t.Helper()
	issuer := newServiceTokenIssuer(t)
	return &privateReferencesRig{privateDocumentRig: newPrivateDocumentRig(t, testServerOptions{oidc: issuer.verifier(t)}), issuer: issuer}
}

// newPrivateReferencesRig builds the rig and waits until the owner is shown each mention's edge and
// the private comment's first block (b1), which the reference index writes after the comment's
// write.
func newPrivateReferencesRig(t *testing.T) *privateReferencesRig {
	t.Helper()
	rig := newPrivateReadersRig(t)
	awaitSettled(t, rig.database, rig.private.document, rig.public.document)
	rig.ask = createIssueAsk(t, rig.handler, rig.public.issue, "Is the public issue cited?")
	rig.privateComment = rig.comment(t, rig.private.issue,
		privateCommentWords+" cites dispatch://"+rig.public.issue+" and dispatch://"+rig.public.issue+"/ask/"+rig.ask+".")
	rig.publicComment = rig.comment(t, rig.public.issue, "The public note cites dispatch://"+rig.private.issue+".")
	enc := url.QueryEscape
	for path, carried := range map[string]string{
		"/api/v1/references?to=" + enc("dispatch://"+rig.public.issue):                                 rig.privateComment,
		"/api/v1/references?to=" + enc("dispatch://"+rig.public.issue+"/ask/"+rig.ask):                 rig.privateComment,
		"/api/v1/references?from=" + enc("dispatch://"+rig.public.issue+"/comment/"+rig.publicComment): privateIssueTitle,
		"/api/v1/references?to=" + enc(rig.privateCommentAddress()+"#b-b1"):                            privateCommentWords,
	} {
		testwait.Until(t, "the owner's GET "+path+" to carry "+carried, func() (struct{}, bool) {
			answer := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, brokerTestPerson)
			return struct{}{}, answer.Code == http.StatusOK && strings.Contains(answer.Body.String(), carried)
		})
	}
	return rig
}

// comment is the id of the owner's comment on issue with body.
func (rig *privateReferencesRig) comment(t *testing.T, issue, body string) string {
	t.Helper()
	written := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body}, brokerTestPerson)
	requireTaken(t, "comment on "+issue, written, http.StatusCreated)
	return decodeBody[model.Comment](t, written).ID
}

// awaitCount waits until the owner's read of the ask counted counts want backlinks of it.
func (rig *privateReferencesRig) awaitCount(t *testing.T, counted string, want int) {
	t.Helper()
	read := "/api/v1/asks/" + counted
	testwait.Until(t, "the owner's GET "+read+" to count its mentions", func() (struct{}, bool) {
		return struct{}{}, countIn(t, read, counted, dispatchRequest(t, rig.handler, http.MethodGet, read, nil, brokerTestPerson)) == want
	})
}

// privateIssueTitle is the title of the private project's issue (privateDocumentRig.place).
const privateIssueTitle = "The documents of " + privateTestProject

// privateCommentAddress is the dispatch:// address of the comment on the private project's issue.
func (rig *privateReferencesRig) privateCommentAddress() string {
	return "dispatch://" + rig.private.issue + "/comment/" + rig.privateComment
}

// inboxRoute is the Inbox's read, which serves a person alone: a credential that holds no person
// scope is refused it, 403 OAUTH_SCOPE_REQUIRED, before it reads an ask.
const inboxRoute = "GET /api/v1/inbox"
const inboxV2Route = "GET /api/v2/me/inbox"
const askSnapshotRoute = "GET /api/v2/asks"

const unlistedRestrictedBrowser = "a restricted member the private project's list does not name, at a browser"

// everyDeniedReader is each kind of reader that does not read the private project, each chosen by
// its name: a full member the project's list does not name, at a browser and by a personal token;
// a request with no credential; an agent's session, by a broker token that names another project,
// by the unlisted person's broker token that names the private project and by the deployment's
// shared session token; a restricted member whom the list of brokerTestProject alone names
// (restrictedPerson), whom it seeds; a service account's token, which names no person; and the
// owner's proxy, a personal token of the project's owner with the person and approve scopes, which
// lists no project and so reads no private one. The four credentials that hold no person scope -
// the three agent tokens and the service account's - are refused the Inbox (inboxRoute). The
// member kinds - the owner and the listed person - are each test's controls (projectReaders). It
// seeds the restricted member, so a test calls it once.
func (rig *privateReferencesRig) everyDeniedReader(t *testing.T) []documentCaller {
	t.Helper()
	credentials := rig.credentialCallers(t)
	named := func(name string) documentCaller {
		t.Helper()
		at := slices.IndexFunc(credentials, func(caller documentCaller) bool { return caller.name == name })
		if at < 0 {
			t.Fatalf("credentialCallers holds no caller named %q", name)
		}
		return credentials[at]
	}
	bearer := func(token string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }
	}
	personless := func(caller documentCaller) documentCaller {
		refuses := maps.Clone(caller.refuses)
		if refuses == nil {
			refuses = map[string]apicode.Code{}
		}
		refuses[inboxRoute] = apicode.OAuthScopeRequired
		refuses[inboxV2Route] = apicode.OAuthScopeRequired
		caller.refuses = refuses
		return caller
	}
	seedMember(t, rig.database, rig.deps, restrictedPerson, "restricted", brokerTestProject)
	service := rig.issuer.mint(t, serviceTokenAudience)
	proxy := mintPersonalToken(t, rig.handler, brokerTestPerson, "the owner's proxy", []string{model.ScopePerson, model.ScopeApprove}).Token
	return append(rig.deniedCallers(t),
		personless(named("by an agent's broker token that names another project")),
		personless(named("by the unlisted person's broker token that names the private project")),
		personless(named("by the deployment's shared session token naming its session")),
		documentCaller{name: unlistedRestrictedBrowser,
			refuses: map[string]apicode.Code{
				inboxRoute: apicode.RestrictedMember, inboxV2Route: apicode.RestrictedMember, askSnapshotRoute: apicode.RestrictedMember,
			},
			present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", restrictedPerson) }},
		personless(documentCaller{name: "by a service account's token", present: bearer(service)}),
		documentCaller{name: "by the owner's proxy, a personal token with the person and approve scopes", present: bearer(proxy)},
	)
}

// projectReaders are the logins that read the private project: its owner and the person its
// access list names.
var projectReaders = []string{brokerTestPerson, listedPerson}

// readerAnswered is caller's answer to GET path, held to 200: a reader with a credential that a
// read refuses passes nothing. A request with no credential is refused (401) and answers nil.
func (rig *privateReferencesRig) readerAnswered(t *testing.T, caller documentCaller, path string) *httptest.ResponseRecorder {
	t.Helper()
	answer := rig.answer(caller, http.MethodGet, path, "", "")
	if caller.anonymous {
		if answer.Code != http.StatusUnauthorized {
			t.Errorf("GET %s, %s: %d %s, want 401", path, caller.name, answer.Code, answer.Body.String())
		}
		return nil
	}
	if answer.Code != http.StatusOK {
		t.Errorf("GET %s, %s: %d %s, want the read the answer is compared on", path, caller.name, answer.Code, answer.Body.String())
		return nil
	}
	return answer
}

// TestAPrivateProjectsEdgeIsNoEdgeOfAPublicRecord: GET /api/v1/references and GET
// /api/v2/references of the public issue and of its ask by their backlinks carry no edge from the
// comment on the private project's issue that mentions each, neither its id nor its words, and of
// the comment on the public issue by its links no edge to the private issue, whose title they do
// not carry, to any reader that does not read the private project (everyDeniedReader). The owner
// and the listed person are shown each edge, the control that the edge is there to leave out.
func TestAPrivateProjectsEdgeIsNoEdgeOfAPublicRecord(t *testing.T) {
	t.Parallel()
	rig := newPrivateReferencesRig(t)
	enc := url.QueryEscape
	publicIssue, publicAsk := enc("dispatch://"+rig.public.issue), enc("dispatch://"+rig.public.issue+"/ask/"+rig.ask)
	publicComment := enc("dispatch://" + rig.public.issue + "/comment/" + rig.publicComment)
	fromPrivate := []string{rig.privateComment, privateCommentWords}
	reads := []struct {
		path string
		// carried is what the private project's edge carries: the first is what the control
		// reads it by.
		carried []string
	}{
		{"/api/v1/references?to=" + publicIssue, fromPrivate},
		{"/api/v2/references?to=" + publicIssue, fromPrivate},
		{"/api/v1/references?to=" + publicAsk, fromPrivate},
		{"/api/v2/references?to=" + publicAsk, fromPrivate},
		{"/api/v1/references?from=" + publicComment, []string{privateIssueTitle}},
		{"/api/v2/references?from=" + publicComment, []string{privateIssueTitle}},
	}
	callers := rig.everyDeniedReader(t)
	for _, read := range reads {
		for _, caller := range callers {
			answer := rig.answer(caller, http.MethodGet, read.path, "", "")
			for _, carried := range read.carried {
				if strings.Contains(answer.Body.String(), carried) {
					t.Errorf("GET %s, %s: the answer carries %q, of the private project: %d %s", read.path, caller.name, carried, answer.Code, answer.Body.String())
				}
			}
		}
		for _, login := range projectReaders {
			answer := dispatchRequest(t, rig.handler, http.MethodGet, read.path, nil, login)
			if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), read.carried[0]) {
				t.Errorf("GET %s as %s: want the private project's edge, carrying %q: %d %s", read.path, login, read.carried[0], answer.Code, answer.Body.String())
			}
		}
	}
}

// TestAReferencesReadOfAPrivateProjectsRecordAnswersAsAMissingOne: GET /api/v1/references and GET
// /api/v2/references of the private project's issue and of a comment on it, by their backlinks and
// by their links, of the comment's first block, and GET /api/v2/reference-reads of the issue's
// backlinks, answer each reader that does not read the private project (everyDeniedReader) exactly
// as the same read of a record no row holds (answerDifferences), status and body. The owner and the
// listed person are each answered otherwise than a missing record is.
func TestAReferencesReadOfAPrivateProjectsRecordAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateReferencesRig(t)
	enc := url.QueryEscape
	issue, noIssue := "dispatch://"+rig.private.issue, "dispatch://"+missingIssue
	comment, noComment := rig.privateCommentAddress(), noIssue+"/comment/"+missingComment
	reads := []struct{ private, missing string }{
		{"/api/v1/references?to=" + enc(issue), "/api/v1/references?to=" + enc(noIssue)},
		{"/api/v2/references?to=" + enc(issue), "/api/v2/references?to=" + enc(noIssue)},
		{"/api/v1/references?from=" + enc(issue), "/api/v1/references?from=" + enc(noIssue)},
		{"/api/v1/references?to=" + enc(comment), "/api/v1/references?to=" + enc(noComment)},
		{"/api/v1/references?from=" + enc(comment), "/api/v1/references?from=" + enc(noComment)},
		{"/api/v2/references?from=" + enc(comment), "/api/v2/references?from=" + enc(noComment)},
		{"/api/v1/references?to=" + enc(comment+"#b-b1"), "/api/v1/references?to=" + enc(noComment+"#b-b1")},
		{"/api/v2/reference-reads?read=" + enc("/api/v1/references?to="+enc(issue)),
			"/api/v2/reference-reads?read=" + enc("/api/v1/references?to="+enc(noIssue))},
	}
	asPrivate := strings.NewReplacer(missingComment, rig.privateComment, missingIssue, rig.private.issue, missingProject, privateTestProject)
	callers := rig.everyDeniedReader(t)
	for _, read := range reads {
		for _, caller := range callers {
			hidden := rig.answer(caller, http.MethodGet, read.private, "", "")
			missing := rig.answer(caller, http.MethodGet, read.missing, "", "")
			for _, difference := range answerDifferences(hidden, missing, asPrivate) {
				t.Errorf("GET %s, %s: the private project's record %s", read.private, caller.name, difference)
			}
		}
		for _, login := range projectReaders {
			answer := dispatchRequest(t, rig.handler, http.MethodGet, read.private, nil, login)
			missing := dispatchRequest(t, rig.handler, http.MethodGet, read.missing, nil, login)
			if len(answerDifferences(answer, missing, asPrivate)) == 0 {
				t.Errorf("GET %s as %s: answered as a record no row holds: %d %s", read.private, login, answer.Code, answer.Body.String())
			}
		}
	}
}

// TestABacklinkCountHoldsNoEdgeOfAPrivateProject: the referenced_by_count that each read which
// counts backlinks answers, of a public record a comment on the private project's issue mentions,
// is one less for each reader that does not read the private project (everyDeniedReader) than for
// its owner: the public issue in both issue reads, its ask in both ask reads, both lists of the
// issue's asks, the cross-project ask list and the Inbox, an ask on the public project's document
// in both lists of the document's asks, an open question of a public issue's spec in both
// decisions reads and the source-filtered ask list, and the ask the owner, listed person and
// unlisted person write through PATCH /api/v2/asks/{id}. The owner and the listed person count
// the comment; no other reader does.
// A request with no credential is refused, as are credentials without the Inbox's person scope
// and restricted members on the Inbox and cross-project ask list.
func TestABacklinkCountHoldsNoEdgeOfAPrivateProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateReferencesRig(t)
	issue, ask := rig.public.issue, rig.ask
	onDocument := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+rig.public.document+"/asks",
		map[string]any{"question": "Is the public handbook cited?"}, brokerTestPerson)
	requireTaken(t, "ask on the public project's document", onDocument, http.StatusCreated)
	documentAsk := decodeBody[model.Ask](t, onDocument).ID
	specIssue := rig.issue(t, brokerTestProject, "The questions of "+brokerTestProject, map[string]any{"spec": "# Spec\n\n:::ask{#" +
		handbookQuestion + " urgency=\"med\" multiple=\"false\"}\nIs the spec's question cited?\n\n- Yes: It is.\n- No: It is not.\n:::\n"})
	var specAsk string
	testwait.Until(t, "the open question of "+specIssue+"'s spec", func() (struct{}, bool) {
		answer := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+specIssue+"/decisions", nil, brokerTestPerson)
		var read struct {
			OpenQuestions []struct {
				ID string `json:"id"`
			} `json:"open_questions"`
		}
		if answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &read) != nil || len(read.OpenQuestions) != 1 {
			return struct{}{}, false
		}
		specAsk = read.OpenQuestions[0].ID
		return struct{}{}, true
	})
	rig.comment(t, rig.private.issue, privateCommentWords+" cites "+rig.public.address()+"/ask/"+documentAsk+
		" and dispatch://"+specIssue+"/ask/"+specAsk+".")
	rig.awaitCount(t, documentAsk, 1)
	rig.awaitCount(t, specAsk, 1)

	reads := []struct{ path, counted, route string }{
		{path: "/api/v1/issues/" + issue, counted: issue},
		{path: "/api/v2/issues/" + issue + "?include=referenced_by_count", counted: issue},
		{path: "/api/v1/issues/" + issue, counted: ask},
		{path: "/api/v1/asks/" + ask, counted: ask},
		{path: "/api/v2/asks/" + ask, counted: ask},
		{path: "/api/v1/issues/" + issue + "/asks", counted: ask},
		{path: "/api/v2/issues/" + issue + "/asks", counted: ask},
		{path: "/api/v2/asks", counted: ask, route: askSnapshotRoute},
		{path: "/api/v2/asks?source=ask:" + specAsk, counted: specAsk, route: askSnapshotRoute},
		{path: "/api/v1/inbox", counted: ask, route: inboxRoute},
		{path: "/api/v2/me/inbox?waiting_on=anyone", counted: ask, route: inboxV2Route},
		{path: "/api/v1/artifacts/" + rig.public.document + "/asks", counted: documentAsk},
		{path: "/api/v2/artifacts/" + rig.public.document + "/asks", counted: documentAsk},
		{path: "/api/v1/issues/" + specIssue + "/decisions", counted: specAsk},
		{path: "/api/v2/issues/" + specIssue + "/decisions?include=open_questions", counted: specAsk},
	}
	callers := rig.everyDeniedReader(t)
	for _, read := range reads {
		owner := countIn(t, read.path, read.counted, dispatchRequest(t, rig.handler, http.MethodGet, read.path, nil, brokerTestPerson))
		if listed := countIn(t, read.path, read.counted, dispatchRequest(t, rig.handler, http.MethodGet, read.path, nil, listedPerson)); listed != owner {
			t.Errorf("GET %s: the listed person counts %d backlinks of %s, the owner %d", read.path, listed, read.counted, owner)
		}
		for _, caller := range callers {
			if code, refused := caller.refuses[read.route]; refused {
				if answer := rig.answer(caller, http.MethodGet, read.path, "", ""); answer.Code != code.V1Status() || refusalCode(answer.Body.Bytes()) != code.V1Name() {
					t.Errorf("GET %s, %s: %d %s, want the route's refusal %d %s", read.path, caller.name, answer.Code, answer.Body.String(), code.V1Status(), code.V1Name())
				}
				continue
			}
			answer := rig.readerAnswered(t, caller, read.path)
			if answer == nil {
				continue
			}
			if counted := countIn(t, read.path, read.counted, answer); counted != owner-1 {
				t.Errorf("GET %s, %s: %d backlinks of %s, want %d, the owner's %d less the private project's comment", read.path, caller.name, counted, read.counted, owner-1, owner)
			}
		}
	}

	// The answer of a write of /api/v2 counts for its writer too (newWrittenAskV2).
	own := countIn(t, "/api/v1/asks/"+ask, ask, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/asks/"+ask, nil, brokerTestPerson))
	for _, writer := range []struct {
		login string
		want  int
	}{{brokerTestPerson, own}, {listedPerson, own}, {unlistedPerson, own - 1}} {
		path := "/api/v2/asks/" + ask
		written := dispatchRequest(t, rig.handler, http.MethodPatch, path, map[string]any{"question": "Is the public issue cited, " + writer.login + "?"}, writer.login)
		if counted := countIn(t, "PATCH "+path, ask, written); counted != writer.want {
			t.Errorf("PATCH %s as %s: the answer counts %d backlinks, want %d", path, writer.login, counted, writer.want)
		}
	}
}

// TestAnIssueReferencesReadHoldsNoNodeOfAPrivateProject: GET /api/v1/issues/{key}/references of
// the public issue, and GET /api/v2/issues/{key}/references with relation linked_from and links,
// carry neither the comment on the private project's issue that mentions the public issue (its id
// and words, a row of linked_from) nor the private issue the comment on the public issue mentions
// (its title, a row of links) to any reader that does not read the private project
// (everyDeniedReader). The owner and the listed person are shown both rows, the control that each
// is there to leave out.
func TestAnIssueReferencesReadHoldsNoNodeOfAPrivateProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateReferencesRig(t)
	callers := rig.everyDeniedReader(t)
	issue := rig.public.issue
	for _, root := range []string{"/api/v1/issues/", "/api/v2/issues/"} {
		path := func(key string) string { return root + key + "/references" }
		hidden := dispatchRequest(t, rig.handler, http.MethodGet, path(rig.private.issue), nil, unlistedPerson)
		missing := dispatchRequest(t, rig.handler, http.MethodGet, path(missingIssue), nil, unlistedPerson)
		requireTaken(t, path(rig.private.issue), hidden, http.StatusNotFound)
		requireTaken(t, path(missingIssue), missing, http.StatusNotFound)
		for _, difference := range answerDifferences(hidden, missing, strings.NewReplacer(missingIssue, rig.private.issue)) {
			t.Errorf("GET %s as %s: hidden issue %s", path(rig.private.issue), unlistedPerson, difference)
		}
		visible := dispatchRequest(t, rig.handler, http.MethodGet, path(rig.private.issue), nil, brokerTestPerson)
		requireTaken(t, path(rig.private.issue)+" as owner", visible, http.StatusOK)
	}
	reads := []struct {
		path string
		// carried is what the private project's rows carry: the control reads each of shown.
		carried, shown []string
	}{
		{"/api/v1/issues/" + issue + "/references", []string{rig.privateComment, privateCommentWords, privateIssueTitle}, []string{rig.privateComment, privateIssueTitle}},
		{"/api/v2/issues/" + issue + "/references?relation=linked_from", []string{rig.privateComment, privateCommentWords}, []string{rig.privateComment}},
		{"/api/v2/issues/" + issue + "/references?relation=links", []string{privateIssueTitle}, []string{privateIssueTitle}},
	}
	for _, read := range reads {
		for _, login := range projectReaders {
			answer := dispatchRequest(t, rig.handler, http.MethodGet, read.path, nil, login)
			for _, shown := range read.shown {
				if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), shown) {
					t.Errorf("GET %s as %s: want the private project's row, carrying %q: %d %s", read.path, login, shown, answer.Code, answer.Body.String())
				}
			}
		}
		for _, caller := range callers {
			answer := rig.readerAnswered(t, caller, read.path)
			if answer == nil {
				continue
			}
			for _, carried := range read.carried {
				if strings.Contains(answer.Body.String(), carried) {
					t.Errorf("GET %s, %s: the answer carries %q, of the private project: %d %s", read.path, caller.name, carried, answer.Code, answer.Body.String())
				}
			}
		}
	}
}

// TestAnEventPayloadsAskCountIsItsReadersOwn: the referenced_by_count that the public issue's ask
// carries in the payload of its events, in both versions of the public issue's event feed and of
// the event log, is the count the same reader's own read of the ask answers (GET
// /api/v1/asks/{id}), for the owner, the listed person and every reader that does not read the
// private project (everyDeniedReader). The ask is mentioned by the comment on the private project's
// issue and by a comment on a second public project's issue. So the owner and the listed person
// count both (2), a full member off the private project's list counts the second public project's
// alone (1), and the restricted member whom the ask's project's list alone names counts neither (0):
// each is shown the counts of the projects it reads, and the feed agrees with the reader's own read.
// The /api/v2 log is read newest first, so its one page holds the ask's events.
func TestAnEventPayloadsAskCountIsItsReadersOwn(t *testing.T) {
	t.Parallel()
	rig := newPrivateReferencesRig(t)
	const other = "OTH"
	if created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": other, "name": other}, brokerTestPerson); created.Code != http.StatusCreated {
		t.Fatalf("create the project %s: %d %s", other, created.Code, created.Body.String())
	}
	rig.comment(t, rig.issue(t, other, "The other public project's issue", nil), "The other note cites dispatch://"+rig.public.issue+"/ask/"+rig.ask+".")
	rig.awaitCount(t, rig.ask, 2)
	askRead := "/api/v1/asks/" + rig.ask
	feeds := []string{
		"/api/v1/issues/" + rig.public.issue + "/events",
		"/api/v2/issues/" + rig.public.issue + "/events",
		"/api/v1/events/log?limit=1000",
		"/api/v2/events?sort=-id&limit=1000",
	}
	callers := rig.everyDeniedReader(t)
	readers := []documentCaller{}
	for _, login := range projectReaders {
		readers = append(readers, documentCaller{name: "as " + login, present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", login) }})
	}
	readers = append(readers, callers...)
	wants := map[string]int{
		"as " + brokerTestPerson: 2, "as " + listedPerson: 2, "at a browser": 1,
		unlistedRestrictedBrowser: 0,
	}
	for _, reader := range readers {
		answer := rig.readerAnswered(t, reader, askRead)
		if answer == nil {
			continue
		}
		own := countIn(t, askRead, rig.ask, answer)
		if want, named := wants[reader.name]; named && own != want {
			t.Errorf("GET %s, %s: %d backlinks of the ask, want %d", askRead, reader.name, own, want)
		}
		for _, feed := range feeds {
			if reader.name == unlistedRestrictedBrowser && (strings.HasPrefix(feed, "/api/v1/events/") || strings.HasPrefix(feed, "/api/v2/events?")) {
				answer := rig.answer(reader, http.MethodGet, feed, "", "")
				requireTaken(t, feed, answer, http.StatusForbidden)
				if code := refusalCode(answer.Body.Bytes()); code != apicode.RestrictedMember.V1Name() {
					t.Errorf("GET %s: refusal %s, want RESTRICTED_MEMBER", feed, code)
				}
				continue
			}
			if answer := rig.readerAnswered(t, reader, feed); answer != nil {
				if counted := countIn(t, feed, rig.ask, answer); counted != own {
					t.Errorf("GET %s, %s: the ask's payload counts %d backlinks, want %d, the reader's own read's", feed, reader.name, counted, own)
				}
			}
		}
	}
}

// TestAWritesEventNamesAPrivateProjectsIssueAsAMissingOne: an event names a cited record only where
// every reader of it may read that record: of the event's own project, or of a public one
// (refs.CountedChanges, eventHides). A comment on the public issue cites, of the private project,
// its issue, a key of it no issue holds, an ask of the issue, the issue's spec, a block of the
// spec and a comment on the issue - one target for each resolver CountedChanges holds to the event
// - and a file of an agent's conversation, which belongs to no project. Whoever writes it - the
// person the private project's list does not name, and the owner, who reads that project - its
// event names none of them, so that person, reading the public issue's feed, finds each private
// record answered as a key no row holds. The same comment cites the public project's own
// document, which each event names, the control that a cited document is named at all. The
// owner's own read of the owner's comment's references still carries the private issue, the
// control that the edge is stored and that a reader of the project resolves it through its own
// read; and the owner's comment on another issue of the private project names each private target
// in that issue's event, the control that an event names a cited record of its own project - and
// no file of an agent's conversation there either.
func TestAWritesEventNamesAPrivateProjectsIssueAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateReadersRig(t)
	missing := privateTestProject + "-999"
	sibling := rig.issue(t, privateTestProject, "Another private issue", nil)
	// The shared session token cannot write to the private project. Seed its ask as the owner.
	opened := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.private.issue+"/asks", map[string]any{
		"question": "Is the private issue cited?",
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, brokerTestPerson)
	requireTaken(t, "the owner's ask on "+rig.private.issue, opened, http.StatusCreated)
	privateAsk := decodeBody[model.Ask](t, opened).ID
	privateComment := rig.comment(t, rig.private.issue, "A private note.")
	read := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.private.issue, nil, brokerTestPerson)
	requireTaken(t, "read "+rig.private.issue, read, http.StatusOK)
	spec := decodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, read).PrimaryArtifactID
	block := testwait.Until(t, "a block of "+rig.private.issue+"'s spec to be indexed", func() (string, bool) {
		var id string
		err := rig.database.Pool.QueryRow(context.Background(), `select block_id from document_blocks where artifact_id = $1 order by block_id limit 1`, spec).Scan(&id)
		return id, err == nil
	})
	var agentFile string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'photo-png', 'photo.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, conversationSession).Scan(&agentFile); err != nil {
		t.Fatalf("store a conversation's file: %v", err)
	}
	specAddress := "dispatch://" + rig.private.issue + "/" + rig.private.issueSlug
	body := "Cites dispatch://" + rig.private.issue + ", dispatch://" + missing + ", dispatch://" + rig.private.issue + "/ask/" + privateAsk +
		", " + specAddress + ", " + refs.BlockRef(specAddress, block) + ", dispatch://" + rig.private.issue + "/comment/" + privateComment +
		", dispatch://agent/" + conversationSession + "/artifact/photo-png and " + rig.public.address() + "."
	type changesEvent struct {
		Type    string `json:"type"`
		Payload struct {
			ID                string                   `json:"id"`
			ReferencesChanged []model.ChangedReference `json:"references_changed"`
		} `json:"payload"`
	}
	written := map[string]string{}
	for _, row := range []struct {
		name, writer, on, reader string
		names                    bool
	}{
		{"a non-member's comment on the public issue", unlistedPerson, rig.public.issue, unlistedPerson, false},
		{"the owner's comment on the public issue", brokerTestPerson, rig.public.issue, unlistedPerson, false},
		{"the owner's comment on the private project's own issue", brokerTestPerson, sibling, brokerTestPerson, true},
	} {
		answer := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+row.on+"/comments", map[string]any{"body": body}, row.writer)
		requireTaken(t, row.name, answer, http.StatusCreated)
		comment := decodeBody[model.Comment](t, answer).ID
		written[row.name] = comment
		feed := "/api/v1/issues/" + row.on + "/events"
		read := dispatchRequest(t, rig.handler, http.MethodGet, feed, nil, row.reader)
		if read.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: %d %s", feed, row.reader, read.Code, read.Body.String())
		}
		var events []changesEvent
		if err := json.Unmarshal(read.Body.Bytes(), &events); err != nil {
			t.Fatalf("GET %s: decode: %v: %s", feed, err, read.Body.String())
		}
		at := slices.IndexFunc(events, func(event changesEvent) bool {
			return event.Type == "comment.created" && event.Payload.ID == comment
		})
		if at < 0 {
			t.Fatalf("GET %s as %s holds no comment.created of %s: %s", feed, row.reader, comment, read.Body.String())
		}
		changed := events[at].Payload.ReferencesChanged
		named := func(kind, id string) bool {
			return slices.ContainsFunc(changed, func(reference model.ChangedReference) bool {
				if kind == "block" {
					return reference.Kind == "block" && reference.ArtifactID != nil && *reference.ArtifactID == id
				}
				return reference.Kind == kind && reference.ID == id
			})
		}
		for _, target := range []struct {
			what, kind, id string
			names          bool
		}{
			{"the private issue " + rig.private.issue, "issue", rig.private.issue, row.names},
			{"its ask", "ask", privateAsk, row.names},
			{"its spec", "artifact", spec, row.names},
			{"a block of its spec", "block", spec, row.names},
			{missing + ", which no issue holds", "issue", missing, false},
			{"the file of an agent's conversation, of no project", "artifact", agentFile, false},
			{"the public project's document", "artifact", rig.public.document, true},
		} {
			if named(target.kind, target.id) != target.names {
				t.Errorf("%s, read by %s: the event names %s %t, want %t: %+v", row.name, row.reader, target.what, !target.names, target.names, changed)
			}
		}
	}
	references := "/api/v1/references?from=" + url.QueryEscape("dispatch://"+rig.public.issue+"/comment/"+written["the owner's comment on the public issue"])
	testwait.Until(t, "the owner's GET "+references+" to carry "+rig.private.issue, func() (struct{}, bool) {
		answer := dispatchRequest(t, rig.handler, http.MethodGet, references, nil, brokerTestPerson)
		return struct{}{}, answer.Code == http.StatusOK && strings.Contains(answer.Body.String(), privateIssueTitle)
	})
}

// TestAnEventFeedsKeptPageCountsForItsReaderOnceAProjectGoesPrivate: a full member reads the public
// issue's feed while a project whose issue's comment mentions the public issue's ask is public, and
// counts that comment; once the project is private and the member is off its list, the same feed
// read (whose page the server kept for the first) counts as the member's own read of the ask does,
// without the comment. The live stream's replay and the relay read the log for every subscriber
// (withSharedAskPayloads): the ask's payload there carries no count, where the same read for the
// server's own reader carries one, the control that the read reaches the count; and the same read
// for a reader that carries no projects, outside that mark, is refused rather than answered
// without its count (countReads).
func TestAnEventFeedsKeptPageCountsForItsReaderOnceAProjectGoesPrivate(t *testing.T) {
	t.Parallel()
	rig := newPrivateReadersRig(t)
	ask := createIssueAsk(t, rig.handler, rig.public.issue, "Is the public issue cited?")
	const late = "LATE"
	if created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": late, "name": late}, brokerTestPerson); created.Code != http.StatusCreated {
		t.Fatalf("create the project %s: %d %s", late, created.Code, created.Body.String())
	}
	rig.comment(t, rig.issue(t, late, "The soon private issue", nil), "The late note cites dispatch://"+rig.public.issue+"/ask/"+ask+".")
	rig.awaitCount(t, ask, 1)
	feed, askRead := "/api/v1/issues/"+rig.public.issue+"/events", "/api/v1/asks/"+ask
	if before := countIn(t, feed, ask, dispatchRequest(t, rig.handler, http.MethodGet, feed, nil, unlistedPerson)); before != 1 {
		t.Fatalf("GET %s as %s while %s is public: %d backlinks of the ask, want 1", feed, unlistedPerson, late, before)
	}
	rig.makeProjectPrivate(t, late)
	after := countIn(t, feed, ask, dispatchRequest(t, rig.handler, http.MethodGet, feed, nil, unlistedPerson))
	own := countIn(t, askRead, ask, dispatchRequest(t, rig.handler, http.MethodGet, askRead, nil, unlistedPerson))
	if own != 0 || after != own {
		t.Errorf("once %s is private, GET %s as %s counts %d backlinks of the ask and GET %s %d, want 0 for both", late, feed, unlistedPerson, after, askRead, own)
	}

	served := directServer(rig.deps)
	payloadCount := func(ctx context.Context, who model.Actor) (int, bool) {
		t.Helper()
		events, err := served.readEventsAfterID(ctx, who, 0, 1<<62, maxLiveReplay)
		if err != nil {
			t.Fatalf("read the event log: %v", err)
		}
		for _, event := range events {
			var payload map[string]any
			if raw, ok := event.Payload.(json.RawMessage); ok && json.Unmarshal(raw, &payload) == nil && payload["id"] == ask {
				count, carried := payload[model.ReferencedByCountKey].(float64)
				return int(count), carried
			}
		}
		t.Fatalf("the event log holds no event of the ask %s", ask)
		return 0, false
	}
	if count, carried := payloadCount(withSharedAskPayloads(context.Background()), model.Actor{}); carried {
		t.Errorf("the log read for every subscriber carries the ask's count %d, want none", count)
	}
	if count, carried := payloadCount(context.Background(), model.ServerReader); !carried || count != 1 {
		t.Errorf("the log read for the server's reader carries the count %d (carried %t), want 1", count, carried)
	}
	if _, err := served.readEventsAfterID(context.Background(), model.Actor{}, 0, 1<<62, maxLiveReplay); !errors.Is(err, errCountWithoutViewer) {
		t.Errorf("the log read for a reader with no projects, not marked shared, answers %v, want %v", err, errCountWithoutViewer)
	}
}

// countIn is the referenced_by_count the read of path answered for the issue or ask counted, the
// object of the answer whose id or key is counted, wherever in the answer it stands.
func countIn(t *testing.T, path, counted string, answer *httptest.ResponseRecorder) int {
	t.Helper()
	if answer.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, answer.Code, answer.Body.String())
	}
	var root any
	if err := json.Unmarshal(answer.Body.Bytes(), &root); err != nil {
		t.Fatalf("GET %s: decode: %v: %s", path, err, answer.Body.String())
	}
	found, count := false, 0
	var walk func(any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			if number, ok := value["referenced_by_count"].(float64); ok && (value["id"] == counted || value["key"] == counted) {
				found, count = true, int(number)
			}
			for _, member := range value {
				walk(member)
			}
		case []any:
			for _, member := range value {
				walk(member)
			}
		}
	}
	walk(root)
	if !found {
		t.Fatalf("GET %s: no referenced_by_count of %s: %s", path, counted, answer.Body.String())
	}
	return count
}

// TestARestrictedMemberReadsNoNodeOfNoProject: a node of no project - a person, a session, a file of
// an agent's conversation - is read by an open viewer - the server, and a full member whether or
// not a project is private (spec v21's decision d2) - and not by a restricted member (unreadProject,
// access.OpenClause's rule). An issue's references closure loses such a row for that member, and
// with a link of a document it leaves out, that document's member (seenClosure, TD10407f's H1). A
// node of the project the viewer sees stays for each, the control that the rule holds a node of no
// project alone.
func TestARestrictedMemberReadsNoNodeOfNoProject(t *testing.T) {
	t.Parallel()
	for _, reader := range []struct {
		name   string
		viewer model.Viewer
		reads  bool
	}{
		{"a full member while no project is private", model.Viewer{Open: true, Sees: []string{brokerTestProject}}, true},
		{"the server", *model.ServerViewer, true},
		{"a restricted member", model.Viewer{Restricted: true, Sees: []string{brokerTestProject}}, false},
		{"a full member once a project is private", model.Viewer{Open: true, Sees: []string{brokerTestProject}, AnyPrivate: true}, true},
	} {
		if unread := unreadProject(reader.viewer, ""); unread == reader.reads {
			t.Errorf("%s: a node of no project unread %t, want %t", reader.name, unread, !reader.reads)
		}
		if unreadProject(reader.viewer, brokerTestProject) {
			t.Errorf("%s: a node of %s, which it sees, is unread", reader.name, brokerTestProject)
		}
		file := model.GraphNode{Kind: graphstore.KindArtifact, ID: "file", Ref: "dispatch://agent/s1/artifact/notes-md"}
		handbook := model.GraphNode{Kind: graphstore.KindArtifact, ID: "handbook", Project: brokerTestProject, Ref: "dispatch://" + brokerTestProject + "/artifact/handbook-md"}
		closure := seenClosure(reader.viewer, refs.References{
			Links:      []model.ReferenceLink{{Node: model.GraphNode{ID: "person"}}, {Node: file}, {Node: handbook}},
			LinkedFrom: []model.ReferenceLink{{Node: model.GraphNode{ID: "session"}}},
			Members: []refs.Member{
				{Kind: graphstore.KindArtifact, Address: file.Ref, RefKey: "agent/s1/notes-md"},
				{Kind: graphstore.KindArtifact, Address: handbook.Ref, RefKey: brokerTestProject + "/handbook-md"},
			},
		}, nil)
		want := map[bool]int{true: 4, false: 1}[reader.reads]
		if kept := len(closure.Links) + len(closure.LinkedFrom); kept != want {
			t.Errorf("%s: the closure keeps %d rows, want %d: %+v", reader.name, kept, want, closure)
		}
		wantMembers := map[bool]int{true: 2, false: 1}[reader.reads]
		if members := len(closure.Members); members != wantMembers {
			t.Errorf("%s: the closure keeps %d members, want %d: %+v", reader.name, members, wantMembers, closure.Members)
		}
	}
}

// A session placed in one private project must not expose its file or a backlink from its file
// through the reference graph to a reader the direct document route refuses. The same reader
// still sees a conversation placed only in the public project and its backlink.
func TestReferencesHoldConversationFilesToTheirSessionProject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newSightFixture(t)
	pool := f.rig.database.Pool
	const publicSession = "session-of-SEEN-0001"
	// The outsider is a full member, so SEEN is visible without a tie to the session.
	// Give both session readers the same project: the activity pair and the fresh credential list.
	seedExec(t, f.rig.database, "record the public session's activity in SEEN", `
		insert into session_projects (session_id, project_key) values ($1, $2)
	`, publicSession, sightSeen)
	seedExec(t, f.rig.database, "list both sessions' credential projects", `
		insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, jsonb_build_array(
			jsonb_build_object('session_id', $1::text, 'projects', jsonb_build_array($2::text)),
			jsonb_build_object('session_id', $3::text, 'projects', jsonb_build_array($4::text))),
			now(), now() + interval '1 hour')
		on conflict (id) do update set answered = excluded.answered, sessions = excluded.sessions,
			sent_at = excluded.sent_at, expires_at = excluded.expires_at
	`, f.hiddenSession, sightHidden, publicSession, sightSeen)
	var publicFile string
	if err := pool.QueryRow(ctx, `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'public-png', 'public.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, publicSession).Scan(&publicFile); err != nil {
		t.Fatalf("store the public session's file: %v", err)
	}
	read := func(login, path string) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, login)
	}
	hiddenDocument := "/api/v2/artifacts/" + f.hiddenFile
	requireTaken(t, "owner reads the placed session's file", read("alice", hiddenDocument), http.StatusOK)
	requireTaken(t, "outsider cannot read the placed session's file", read(sightOutsider, hiddenDocument), http.StatusNotFound)
	requireTaken(t, "outsider reads the public session's file", read(sightOutsider, "/api/v2/artifacts/"+publicFile), http.StatusOK)

	issue := f.seen.issue
	ask := createIssueAsk(t, f.rig.handler, issue, "Which conversation files cite this ask?")
	askRef := "dispatch://" + issue + "/ask/" + ask
	issueRead := "/api/v1/issues/" + issue
	ownerBefore := countIn(t, issueRead, issue, read("alice", issueRead))
	outsiderBefore := countIn(t, issueRead, issue, read(sightOutsider, issueRead))
	const hiddenComment = "00000000-0000-4000-8000-000000000644"
	const publicComment = "00000000-0000-4000-8000-000000000645"
	const hiddenWords = "secret citation caption"
	// Current routes refuse writes of comments on conversation files. Seed the graph rows and
	// discussion rows an older binary could have left, then index them through the real reader.
	storeCitation := func(file, comment, caption string) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		project, parties, err := graphstore.ScopeOf(ctx, tx, nil, &file)
		if err != nil || project != "" {
			t.Fatalf("conversation file %s stored project %q: %v", file, project, err)
		}
		stored, err := commentStored(ctx, tx, comment, model.Actor{Kind: "user", ID: "alice"}, time.Now().UTC(),
			graphstore.VisibilityProject, nil, &file, project, parties)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, stored.written)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		kind, address := stored.rowNode()
		if _, err := tx.Exec(ctx, `
			insert into comments (id, artifact_id, author, body, node_kind, node_address)
			values ($1::uuid, $2::uuid, '{"kind":"user","id":"alice"}', $3, $4, $5)
		`, comment, file, caption+" cites dispatch://"+issue+".\n\nAlso cites "+askRef+".", kind, address); err != nil {
			t.Fatal(err)
		}
		if err := graphstore.Caused(ctx, tx, stored.written, graphstore.NoEvent); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	storeCitation(f.hiddenFile, hiddenComment, hiddenWords)
	storeCitation(publicFile, publicComment, "public citation caption")
	if _, err := refs.RebuildAll(ctx, pool, testOrigins); err != nil {
		t.Fatal(err)
	}

	hiddenRef := "dispatch://agent/" + f.hiddenSession + "/artifact/hidden-png"
	publicRef := "dispatch://agent/" + publicSession + "/artifact/public-png"
	t.Run("lenses", func(t *testing.T) {
		for _, version := range []string{"v1", "v2"} {
			t.Run(version, func(t *testing.T) {
				lenses := func(login, on string) *httptest.ResponseRecorder {
					return dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/"+version+"/lenses?on="+url.QueryEscape(on), nil, login)
				}
				for _, target := range []struct{ login, ref, kind string }{
					{sightOutsider, publicRef, "artifact"},
					{"alice", hiddenRef, "artifact"},
					{"alice", "comment/" + hiddenComment, "comment"},
				} {
					response := lenses(target.login, target.ref)
					requireTaken(t, target.login+" reads lenses on "+target.ref, response, http.StatusOK)
					on := decodeBody[nodeLenses](t, response).On
					if on.Kind != target.kind || target.kind == "artifact" && on.Address != target.ref {
						t.Errorf("%s's lenses on %s answered %+v, want the %s", target.login, target.ref, on, target.kind)
					}
				}
				requireNobodysAnswer(t, "hidden conversation file", lenses(sightOutsider, hiddenRef),
					lenses(sightOutsider, strings.Replace(hiddenRef, "hidden-png", "absent-png", 1)), "hidden-png", "absent-png")
				const missingComment = "00000000-0000-4000-8000-000000000646"
				requireNobodysAnswer(t, "comment on hidden conversation file", lenses(sightOutsider, "comment/"+hiddenComment),
					lenses(sightOutsider, "comment/"+missingComment), hiddenComment, missingComment)
			})
		}
	})
	t.Run("reference-targets", func(t *testing.T) {
		const targetsPath = "/reference-targets"
		missingRef := strings.Replace(hiddenRef, "hidden-png", "absent-png", 1)
		query := url.Values{"ref": {publicRef, hiddenRef, missingRef}}.Encode()
		for _, version := range []string{"v1", "v2"} {
			direct := "/api/" + version + targetsPath + "?" + query
			batched := "/api/v1" + targetsPath + "?" + query
			for _, mode := range []struct {
				name, path string
				batch      bool
			}{
				{"direct", direct, false},
				{"batch", referenceReadsOf(version, batched), true},
			} {
				t.Run(version+"-"+mode.name, func(t *testing.T) {
					for _, login := range []string{"alice", sightOutsider} {
						response := dispatchRequest(t, f.rig.handler, http.MethodGet, mode.path, nil, login)
						requireTaken(t, login+" reads conversation targets", response, http.StatusOK)
						body := response.Body.Bytes()
						if mode.batch {
							members := decodeBody[struct{ Items []referenceRead }](t, response).Items
							if len(members) != 1 || members[0].Read != batched || members[0].Status != http.StatusOK {
								t.Fatalf("%s's reference-reads: %s, want one successful reference-targets member", login, body)
							}
							body = members[0].Body
						}
						var result struct {
							Targets []displaymodel.ReferenceTarget `json:"targets"`
							Items   []displaymodel.ReferenceTarget `json:"items"`
						}
						if err := json.Unmarshal(body, &result); err != nil {
							t.Fatalf("%s's reference-targets: %v: %s", login, err, body)
						}
						members := append(result.Targets, result.Items...)
						if len(members) != 3 || members[0].Ref != publicRef || members[1].Ref != hiddenRef || members[2].Ref != missingRef {
							t.Fatalf("%s's reference-targets: %s, want public, hidden and missing members in that order", login, body)
						}
						if members[0].Gone || members[0].Name != "public.png" {
							t.Errorf("%s's visible file target: %+v, want public.png", login, members[0])
						}
						if extra := carriedBeyondGone(t, members[2]); extra != "" {
							t.Errorf("%s's missing file target: %s, want only ref, kind and gone", login, extra)
						}
						if login == "alice" {
							if members[1].Gone || members[1].Name != "HIDDEN.png" {
								t.Errorf("alice's hidden file target: %+v, want HIDDEN.png", members[1])
							}
						} else if extra := carriedBeyondGone(t, members[1]); extra != "" {
							t.Errorf("outsider's hidden file target: %s, want only ref, kind and gone as for the missing file", extra)
						}
					}
				})
			}
		}
	})
	issueRef := "dispatch://" + issue
	hiddenMarkers := []string{f.hiddenFile, f.hiddenSession, "HIDDEN.png", hiddenComment, hiddenWords}
	check := func(label, body string, status, want int, keep ...string) {
		t.Helper()
		if status != want {
			t.Errorf("%s: got HTTP %d, want %d; body: %s", label, status, want, body)
		}
		for _, marker := range keep {
			if !strings.Contains(body, marker) {
				t.Errorf("%s: missing visible marker %q: %s", label, marker, body)
			}
		}
	}
	noHidden := func(label, body string, markers ...string) {
		t.Helper()
		for _, marker := range markers {
			if strings.Contains(body, marker) {
				t.Errorf("%s: disclosed %q: %s", label, marker, body)
			}
		}
	}
	for _, version := range []string{"v1", "v2"} {
		for _, direction := range []string{"to", "from"} {
			path := "/api/" + version + "/references?" + direction + "="
			hidden := path + url.QueryEscape(hiddenRef)
			owner := read("alice", hidden)
			check(version+" "+direction+" owner", owner.Body.String(), owner.Code, http.StatusOK, f.hiddenFile, f.hiddenSession)
			outside := read(sightOutsider, hidden)
			check(version+" "+direction+" outsider", outside.Body.String(), outside.Code, http.StatusNotFound)
			// The refusal can repeat the address the caller sent, including the session identifier.
			noHidden(version+" "+direction+" outsider", outside.Body.String(), f.hiddenFile, "HIDDEN.png")
			missing := read(sightOutsider, path+url.QueryEscape(strings.Replace(hiddenRef, "hidden-png", "absent-png", 1)))
			if outside.Code != missing.Code ||
				outside.Body.String() != strings.ReplaceAll(missing.Body.String(), "absent-png", "hidden-png") {
				t.Errorf("%s %s: hidden and missing files answer differently: %d %s / %d %s",
					version, direction, outside.Code, outside.Body, missing.Code, missing.Body)
			}
			public := read(sightOutsider, path+url.QueryEscape(publicRef))
			check(version+" "+direction+" public", public.Body.String(), public.Code, http.StatusOK, publicFile, publicSession)
		}
		path := "/api/" + version + "/references?to=" + url.QueryEscape(issueRef)
		owner := read("alice", path)
		check(version+" backlink owner", owner.Body.String(), owner.Code, http.StatusOK, hiddenComment, hiddenWords)
		outside := read(sightOutsider, path)
		check(version+" backlink outsider", outside.Body.String(), outside.Code, http.StatusOK, publicComment)
		noHidden(version+" backlink outsider", outside.Body.String(), hiddenMarkers...)
		closurePath := "/api/" + version + "/issues/" + issue + "/references"
		if version == "v2" {
			closurePath += "?relation=linked_from"
		}
		ownerClosure := read("alice", closurePath)
		check(version+" closure owner", ownerClosure.Body.String(), ownerClosure.Code, http.StatusOK, hiddenComment)
		outsideClosure := read(sightOutsider, closurePath)
		check(version+" closure outsider", outsideClosure.Body.String(), outsideClosure.Code, http.StatusOK, publicComment)
		noHidden(version+" closure outsider", outsideClosure.Body.String(), hiddenMarkers...)
	}
	v1 := "/api/v1/references?to="
	directMember, publicMember := v1+url.QueryEscape(hiddenRef), v1+url.QueryEscape(issueRef)
	for _, version := range []string{"v1", "v2"} {
		batch := read(sightOutsider, referenceReadsOf(version, directMember, publicMember))
		requireTaken(t, version+" batch for outsider", batch, http.StatusOK)
		var result struct{ Items []referenceRead }
		if err := json.Unmarshal(batch.Body.Bytes(), &result); err != nil || len(result.Items) != 2 {
			t.Fatalf("%s batch did not answer both members: %v: %s", version, err, batch.Body.String())
		}
		direct, public := result.Items[0], result.Items[1]
		if direct.Read != directMember || public.Read != publicMember {
			t.Fatalf("%s batch answered the wrong reads: %s", version, batch.Body.String())
		}
		check(version+" batch direct member", string(direct.Body), direct.Status, http.StatusNotFound)
		noHidden(version+" batch direct member", string(direct.Body), f.hiddenFile, "HIDDEN.png")
		check(version+" batch backlink member", string(public.Body), public.Status, http.StatusOK, publicComment)
		noHidden(version+" batch backlink member", string(public.Body), hiddenMarkers...)
	}
	if count := countIn(t, issueRead, issue, read("alice", issueRead)); count != ownerBefore+2 {
		t.Errorf("issue backlink count for owner: got %d, want %d (both new backlinks)", count, ownerBefore+2)
	}
	if count := countIn(t, issueRead, issue, read(sightOutsider, issueRead)); count != outsiderBefore+1 {
		t.Errorf("issue backlink count for outsider: got %d, want %d (only the public backlink)", count, outsiderBefore+1)
	}

	askPath := "/api/v1/asks/" + ask
	if got := countIn(t, askPath, ask, read("alice", askPath)); got != 2 {
		t.Errorf("ask backlink count for owner: got %d, want 2", got)
	}
	if got := countIn(t, askPath, ask, read(sightOutsider, askPath)); got != 1 {
		t.Errorf("ask backlink count for outsider: got %d, want 1", got)
	}
	feeds := [...]string{issueRead + "/events", "/api/v2/issues/" + issue + "/events"}
	var etags [len(feeds)]string
	for index, path := range feeds {
		answer := read(sightOutsider, path)
		if got := countIn(t, path, ask, answer); got != 1 {
			t.Errorf("GET %s before the session changes credential: got %d backlinks, want 1", path, got)
		}
		etags[index] = listETagOf(t, answer, path)
	}
	// The issue sequence and the reader's grants do not change. A new session credential
	// alone can make the previously counted backlink unreadable.
	seedExec(t, f.rig.database, "place the formerly public session in HIDDEN", `
		update route_roster set sessions = jsonb_set(sessions, '{1,projects}', jsonb_build_array($1::text))
	`, sightHidden)
	requireTaken(t, "outsider can no longer read the formerly public file",
		read(sightOutsider, "/api/v2/artifacts/"+publicFile), http.StatusNotFound)
	for index, path := range feeds {
		t.Run([]string{"v1-feed", "v2-feed"}[index], func(t *testing.T) {
			for _, read := range []struct{ name, etag string }{
				{"conditional", etags[index]}, {"plain", ""},
			} {
				t.Run(read.name, func(t *testing.T) {
					answer := listRead(t, f.rig.handler, path, listReadOptions{login: sightOutsider, etag: read.etag})
					if got := countIn(t, path, ask, answer); got != 0 {
						t.Errorf("GET %s after the session changes credential: got %d backlinks, want 0", path, got)
					}
					if tag := listETagOf(t, answer, path); tag == etags[index] {
						t.Errorf("GET %s kept its validator %q after its count changed", path, tag)
					}
				})
			}
		})
	}
}

// A full member still reads a projectless file and its comment's backlink while an unrelated
// project is private. The session acted in a public project without a project-bound credential.
// The reference gate and count keep their existing restricted-member refusal for projectless rows.
func TestAFullMemberReadsAnEdgeOfNoProjectWhileAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newPrivateProjectRig(t, testServerOptions{})
	public := rig.issue(t, brokerTestProject, "The cited public issue", nil)
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	const restricted = "frank@example.com"
	seedMember(t, rig.database, rig.deps, restricted, "restricted", brokerTestProject)
	// Make the session's content readable by the full member independently of the graph.
	// An unplaced session tied to nobody does not pass the mounted document's content rule.
	seedExec(t, rig.database, "record activity of the session on the public project", `
		insert into session_projects (session_id, project_key) values ($1, $2)
	`, conversationSession, brokerTestProject)
	seedExec(t, rig.database, "mark the session activity backfill complete", `
		insert into session_projects_filled default values on conflict do nothing
	`)
	seedExec(t, rig.database, "tie the unbound session to a person off the private project", `
		insert into session_owners (session_id, login) values ($1, $2)
	`, conversationSession, unlistedPerson)
	var file string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'photo-png', 'photo.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, conversationSession).Scan(&file); err != nil {
		t.Fatalf("store a conversation's file: %v", err)
	}
	// No route writes a comment on a conversation's file (ARTIFACT_AGENT_OWNED); a row an older
	// binary left is a node of no project that cites what its body cites once indexed.
	const comment = "00000000-0000-4000-8000-000000000643"
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	project, parties, err := graphstore.ScopeOf(ctx, tx, nil, &file)
	if err != nil || project != "" {
		t.Fatalf("the scope of the conversation's file = %q %v, %v; want no project", project, parties, err)
	}
	stored, err := commentStored(ctx, tx, comment, model.Actor{Kind: "user", ID: brokerTestPerson}, time.Now().UTC(), graphstore.VisibilityProject, nil, &file, project, parties)
	if err != nil {
		t.Fatalf("read what the comment states: %v", err)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, stored.written)
		return nil
	}); err != nil {
		t.Fatalf("write the comment's node: %v", err)
	}
	nodeKind, nodeAddress := stored.rowNode()
	if _, err := tx.Exec(ctx, `
		insert into comments (id, artifact_id, author, body, node_kind, node_address)
		values ($1::uuid, $2::uuid, jsonb_build_object('kind', 'user', 'id', $3::text), $4, $5, $6)
	`, comment, file, brokerTestPerson, "Cites dispatch://"+public+".", nodeKind, nodeAddress); err != nil {
		t.Fatalf("insert the comment row: %v", err)
	}
	if err := graphstore.Caused(ctx, tx, stored.written, graphstore.NoEvent); err != nil {
		t.Fatalf("state what the comment is: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the comment: %v", err)
	}
	read := "/api/v1/issues/" + public
	// The issue's count before the comment's references are indexed: the edges it held already,
	// which the rows below expect each reader to count as before.
	before := countIn(t, read, public, dispatchRequest(t, rig.handler, http.MethodGet, read, nil, unlistedPerson))
	if _, err := refs.RebuildAll(ctx, rig.database.Pool, testOrigins); err != nil {
		t.Fatalf("index the comment's references: %v", err)
	}
	to := "/api/v1/references?to=" + url.QueryEscape("dispatch://"+public)
	linkedV1 := "/api/v1/issues/" + public + "/references"
	linkedV2 := "/api/v2/issues/" + public + "/references?relation=linked_from"
	shown := func(reader, path string) bool {
		answer := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, reader)
		requireTaken(t, "GET "+path+" as "+reader, answer, http.StatusOK)
		return strings.Contains(answer.Body.String(), comment)
	}
	fileAddress := "dispatch://agent/" + conversationSession + "/artifact/photo-png"
	missingAddress := "dispatch://agent/" + conversationSession + "/artifact/nothing-png"
	fileRead := func(reader string, wantParity bool) {
		t.Helper()
		answer := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/references?to="+url.QueryEscape(fileAddress), nil, reader)
		absent := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/references?to="+url.QueryEscape(missingAddress), nil, reader)
		same := answer.Code == absent.Code && answer.Body.String() == strings.ReplaceAll(absent.Body.String(), "nothing-png", "photo-png")
		if wantParity {
			requireTaken(t, "GET ?to= the conversation's file as "+reader, answer, http.StatusForbidden)
			if !same {
				t.Errorf("GET ?to= the conversation's file as %s answers %d %s, and of a file no row holds %d %s, want one answer",
					reader, answer.Code, answer.Body.String(), absent.Code, absent.Body.String())
			}
		}
		if !wantParity && answer.Code != http.StatusOK {
			t.Errorf("GET ?to= the conversation's file as %s answers %d %s, want 200", reader, answer.Code, answer.Body.String())
		}
	}
	rig.makePrivate(t)
	requireTaken(t, "full member reads the projectless file directly",
		dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/artifacts/"+file, nil, unlistedPerson), http.StatusOK)
	for _, row := range []struct {
		reader string
		reads  bool
	}{
		{unlistedPerson, true},
		{restricted, false},
	} {
		if row.reads {
			if !shown(row.reader, to) {
				t.Errorf("GET %s as %s omits the comment on the conversation's file", to, row.reader)
			}
		}
		for _, path := range []string{linkedV1, linkedV2} {
			if got := shown(row.reader, path); got != row.reads {
				t.Errorf("while %s is private, GET %s as %s shows the comment on the conversation's file %t, want %t", privateTestProject, path, row.reader, got, row.reads)
			}
		}
		want := before
		if row.reads {
			want++
		}
		if count := countIn(t, read, public, dispatchRequest(t, rig.handler, http.MethodGet, read, nil, row.reader)); count != want {
			t.Errorf("while %s is private, GET %s as %s counts %d backlinks of %s, want %d (%d before the comment, and the comment's %t)",
				privateTestProject, read, row.reader, count, public, want, before, row.reads)
		}
		fileRead(row.reader, !row.reads)
	}
}
