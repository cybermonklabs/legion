// references_private_project_test.go holds the reads of the reference graph beside reference-targets
// to the one rule of who reads a project (access.Resolve), as
// reference_targets_private_project_test.go holds reference-targets: a references read of a record
// of a private project, by its backlinks or by its links, answers a caller that does not read the
// project exactly as the same read of a record no row holds; an edge whose far node is a record of
// such a project is no edge of a read of a public record; no backlink count the issue and ask reads
// answer counts such an edge; and the count of an ask in an event's payload, which every reader of
// the event shares, counts no edge of a private project but the event's own. The owner and the
// person the project's access list names are the control of each. The rig is
// private_project_documents_test.go's.
package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// privateCommentWords are words of the comment on the private project's issue alone, which no
// answer to a caller that does not read the project may carry.
const privateCommentWords = "PRIVATECOMMENTWORDS"

// privateReferencesRig is the rig of private_project_documents_test.go with an ask on the public
// project's issue, a comment on the private project's issue that mentions the public issue and that
// ask, and a comment on the public issue that mentions the private issue.
type privateReferencesRig struct {
	*privateDocumentRig
	ask, privateComment, publicComment string
}

// newPrivateReferencesRig builds the rig and waits until the owner is shown each mention's edge and
// the private comment's first block (b1), which the reference index writes after the comment's
// write.
func newPrivateReferencesRig(t *testing.T) *privateReferencesRig {
	t.Helper()
	rig := &privateReferencesRig{privateDocumentRig: newPrivateDocumentRig(t, testServerOptions{})}
	awaitSettled(t, rig.database, rig.private.document, rig.public.document)
	rig.ask = createIssueAsk(t, rig.handler, rig.public.issue, "Is the public issue cited?")
	comment := func(issue, body string) string {
		t.Helper()
		written := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body}, brokerTestPerson)
		requireTaken(t, "comment on "+issue, written, http.StatusCreated)
		return decodeBody[model.Comment](t, written).ID
	}
	rig.privateComment = comment(rig.private.issue,
		privateCommentWords+" cites dispatch://"+rig.public.issue+" and dispatch://"+rig.public.issue+"/ask/"+rig.ask+".")
	rig.publicComment = comment(rig.public.issue, "The public note cites dispatch://"+rig.private.issue+".")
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

// privateIssueTitle is the title of the private project's issue (privateDocumentRig.place).
const privateIssueTitle = "The documents of " + privateTestProject

// privateCommentAddress is the dispatch:// address of the comment on the private project's issue.
func (rig *privateReferencesRig) privateCommentAddress() string {
	return "dispatch://" + rig.private.issue + "/comment/" + rig.privateComment
}

// deniedReaders are the credentials that do not read the private project: the unlisted person at a
// browser and by a personal token, a request with no credential, the owner's broker token that
// names another project, and the unlisted person's broker token that names the private project.
func (rig *privateReferencesRig) deniedReaders(t *testing.T) []documentCaller {
	t.Helper()
	return append(rig.deniedCallers(t), rig.credentialCallers(t)[:2]...)
}

// projectReaders are the logins that read the private project: its owner and the person its
// access list names.
var projectReaders = []string{brokerTestPerson, listedPerson}

// TestAPrivateProjectsEdgeIsNoEdgeOfAPublicRecord: GET /api/v1/references and GET
// /api/v2/references of the public issue and of its ask by their backlinks carry no edge from the
// comment on the private project's issue that mentions each, neither its id nor its words, and of
// the comment on the public issue by its links no edge to the private issue, whose title they do
// not carry, to any caller that does not read the private project (deniedReaders). The owner and
// the listed person are shown each edge, the control that the edge is there to leave out.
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
	callers := rig.deniedReaders(t)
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
// backlinks, answer each caller that does not read the private project (deniedReaders) exactly as
// the same read of a record no row holds (answerDifferences), status and body. The owner and the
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
	callers := rig.deniedReaders(t)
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

// TestABacklinkCountHoldsNoEdgeOfAPrivateProject: the referenced_by_count of the public issue, in
// both issue reads, and of its ask, in both ask reads and both lists of the issue's asks, is one
// less for each caller that does not read the private project (deniedReaders) than for its owner:
// the comment on the private project's issue that mentions each is counted for the owner and the
// listed person, the control, and for no other caller. A caller a read refuses (the request with
// no credential) reads no count.
func TestABacklinkCountHoldsNoEdgeOfAPrivateProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateReferencesRig(t)
	issue, ask := rig.public.issue, rig.ask
	reads := []struct{ path, counted string }{
		{"/api/v1/issues/" + issue, issue},
		{"/api/v2/issues/" + issue + "?include=referenced_by_count", issue},
		{"/api/v1/issues/" + issue, ask},
		{"/api/v1/asks/" + ask, ask},
		{"/api/v2/asks/" + ask, ask},
		{"/api/v1/issues/" + issue + "/asks", ask},
		{"/api/v2/issues/" + issue + "/asks", ask},
	}
	callers := rig.deniedReaders(t)
	for _, read := range reads {
		owner := countIn(t, read.path, read.counted, dispatchRequest(t, rig.handler, http.MethodGet, read.path, nil, brokerTestPerson))
		if listed := countIn(t, read.path, read.counted, dispatchRequest(t, rig.handler, http.MethodGet, read.path, nil, listedPerson)); listed != owner {
			t.Errorf("GET %s: the listed person counts %d backlinks of %s, the owner %d", read.path, listed, read.counted, owner)
		}
		for index, caller := range callers {
			answer := rig.answer(caller, http.MethodGet, read.path, "", "")
			if answer.Code != http.StatusOK && caller.anonymous {
				continue
			}
			if answer.Code != http.StatusOK && index == 0 {
				t.Fatalf("GET %s, %s: %d %s, want the read the count is compared on", read.path, caller.name, answer.Code, answer.Body.String())
			}
			if answer.Code != http.StatusOK {
				continue
			}
			if counted := countIn(t, read.path, read.counted, answer); counted != owner-1 {
				t.Errorf("GET %s, %s: %d backlinks of %s, want %d, the owner's %d less the private project's comment", read.path, caller.name, counted, read.counted, owner-1, owner)
			}
		}
	}
}

// TestAnIssueReferencesReadHoldsNoNodeOfAPrivateProject: GET /api/v1/issues/{key}/references of
// the public issue, and GET /api/v2/issues/{key}/references with relation linked_from and links,
// carry neither the comment on the private project's issue that mentions the public issue (its id
// and words, a row of linked_from) nor the private issue the comment on the public issue mentions
// (its title, a row of links) to any caller that does not read the private project: the callers of
// deniedReaders, the deployment's shared session token, and a restricted member the project's
// list does not name. The owner and the listed person are shown both rows, the control that each
// is there to leave out.
func TestAnIssueReferencesReadHoldsNoNodeOfAPrivateProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateReferencesRig(t)
	const restrictedPerson = "frank@example.com"
	seedMember(t, rig.database, rig.deps, restrictedPerson, "restricted", "")
	callers := append(rig.deniedReaders(t), rig.credentialCallers(t)[2], documentCaller{
		name:    "a restricted member the private project's list does not name, at a browser",
		present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", restrictedPerson) },
	})
	issue := rig.public.issue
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
		for index, caller := range callers {
			answer := rig.answer(caller, http.MethodGet, read.path, "", "")
			if answer.Code != http.StatusOK && index == 0 {
				t.Fatalf("GET %s, %s: %d %s, want the read the rows are compared on", read.path, caller.name, answer.Code, answer.Body.String())
			}
			for _, carried := range read.carried {
				if strings.Contains(answer.Body.String(), carried) {
					t.Errorf("GET %s, %s: the answer carries %q, of the private project: %d %s", read.path, caller.name, carried, answer.Code, answer.Body.String())
				}
			}
		}
	}
}

// TestAnEventPayloadsAskCountHoldsNoEdgeOfAnotherPrivateProject: the referenced_by_count that the
// public issue's ask carries in the payload of its event, in both versions of the public issue's
// event feed, is one less than the owner's own read of the ask counts, for the owner, the listed
// person and each caller that does not read the private project (deniedReaders) alike: the payload
// is counted for what every reader of the event sees, so it leaves out the comment on the private
// project's issue that mentions the ask. The owner's and the listed person's own reads of the ask
// count that comment, the control that it is there to leave out. The event's own project is
// counted: in the private issue's feed, an ask of the private issue carries in its payload the
// mention from a comment on that issue, for the owner and the listed person.
func TestAnEventPayloadsAskCountHoldsNoEdgeOfAnotherPrivateProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateReferencesRig(t)
	askRead := "/api/v1/asks/" + rig.ask
	own := countIn(t, askRead, rig.ask, dispatchRequest(t, rig.handler, http.MethodGet, askRead, nil, brokerTestPerson))
	if listed := countIn(t, askRead, rig.ask, dispatchRequest(t, rig.handler, http.MethodGet, askRead, nil, listedPerson)); listed != own || own < 1 {
		t.Fatalf("GET %s: the owner counts %d backlinks and the listed person %d, want the same count, holding the private project's comment", askRead, own, listed)
	}
	callers := rig.deniedReaders(t)
	for _, feed := range []string{"/api/v1/issues/" + rig.public.issue + "/events", "/api/v2/issues/" + rig.public.issue + "/events"} {
		for _, login := range projectReaders {
			if counted := countIn(t, feed, rig.ask, dispatchRequest(t, rig.handler, http.MethodGet, feed, nil, login)); counted != own-1 {
				t.Errorf("GET %s as %s: the ask's payload counts %d backlinks, want %d, the owner's own read's %d less the private project's comment", feed, login, counted, own-1, own)
			}
		}
		for index, caller := range callers {
			answer := rig.answer(caller, http.MethodGet, feed, "", "")
			if answer.Code != http.StatusOK && index == 0 {
				t.Fatalf("GET %s, %s: %d %s, want the feed the count is compared on", feed, caller.name, answer.Code, answer.Body.String())
			}
			if answer.Code != http.StatusOK {
				continue
			}
			if counted := countIn(t, feed, rig.ask, answer); counted != own-1 {
				t.Errorf("GET %s, %s: the ask's payload counts %d backlinks, want %d, the owner's own read's %d less the private project's comment", feed, caller.name, counted, own-1, own)
			}
		}
	}

	opened := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.private.issue+"/asks", map[string]any{
		"question": "Is the private issue cited?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, brokerTestPerson)
	requireTaken(t, "ask on "+rig.private.issue, opened, http.StatusCreated)
	privateAsk := decodeBody[model.Ask](t, opened).ID
	noted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.private.issue+"/comments",
		map[string]any{"body": "The private note cites dispatch://" + rig.private.issue + "/ask/" + privateAsk + "."}, brokerTestPerson)
	requireTaken(t, "comment on "+rig.private.issue, noted, http.StatusCreated)
	privateAskRead := "/api/v1/asks/" + privateAsk
	testwait.Until(t, "the owner's GET "+privateAskRead+" to count the private note", func() (struct{}, bool) {
		answer := dispatchRequest(t, rig.handler, http.MethodGet, privateAskRead, nil, brokerTestPerson)
		return struct{}{}, countIn(t, privateAskRead, privateAsk, answer) == 1
	})
	for _, feed := range []string{"/api/v1/issues/" + rig.private.issue + "/events", "/api/v2/issues/" + rig.private.issue + "/events"} {
		for _, login := range projectReaders {
			if counted := countIn(t, feed, privateAsk, dispatchRequest(t, rig.handler, http.MethodGet, feed, nil, login)); counted != 1 {
				t.Errorf("GET %s as %s: the private ask's payload counts %d backlinks, want 1, the note on the event's own project", feed, login, counted)
			}
		}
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
