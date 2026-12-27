package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const typedAskBlock = ":::ask{#typed-question urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich quay is free?\n:::\n"

func grantPlaceWaits(service *docs.Service) (granted func() int) {
	stop, ended := make(chan struct{}), make(chan struct{})
	count := 0
	go func() {
		defer close(ended)
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				count += service.GrantSpellPlaceWaitsForTest()
			}
		}
	}()
	return sync.OnceValue(func() int {
		close(stop)
		<-ended
		return count
	})
}

func runOnOnePlace(t *testing.T, served *server, request string, between, write func()) (tries int) {
	t.Helper()
	service := routedDocuments(t, served)
	service.SetSpellPlacesForTest(1, time.Minute)
	recorder := &guardedTryRecorder{API: served.deps.Docs, calls: map[string]int{}}
	recorder.afterTry = func(number int) {
		if number == 1 {
			between()
		}
	}
	served.deps.Docs = recorder
	waits := grantPlaceWaits(service)
	defer waits()
	write()
	granted := waits()
	served.deps.Docs = recorder.API
	if granted != 0 {
		t.Errorf("%s: the request waited %d times for a spelling place while it held the only one, which never ends on a server with one; want no wait", request, granted)
	}
	if held, _ := service.SpellPlacesHeldForTest(); held != 0 {
		t.Errorf("%s: the request left %d spelling places held", request, held)
	}
	return recorder.tries
}

func typedByAPeer(t *testing.T, service *docs.Service, artifact string, blocks []*pmdoc.Node) func() {
	t.Helper()
	peer := connectBrowserPeer(t, service, artifact)
	testcleanup.Add(t, peer.close)
	return func() {
		peer.edit(t, func(tree *pmdoc.Node) error {
			tree.Children = slices.Insert(tree.Children, 1, blocks...)
			return nil
		})
		peer.barrier(t)
		if err := service.IdleForTest(testwait.Context(t)); err != nil {
			t.Fatalf("wait for the typed blocks to be stored: %v", err)
		}
	}
}

func typedBlocks(t *testing.T, markdown string) []*pmdoc.Node {
	t.Helper()
	typed, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	return typed.Children
}

func misreadingParagraph(t *testing.T) []*pmdoc.Node {
	t.Helper()
	link := pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://u.test"), Title: pmdoc.Some("a\n<span>\n+ b")}}
	read, err := pmdoc.ValidateReadDocument(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "see "}, {Type: "text", Text: "x", Marks: []pmdoc.Mark{{Type: "link", Attrs: link}}}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, readsBack, err := read.RenderUnsearchedReading(func(int) bool { return true }); err != nil || readsBack {
		t.Fatalf("the paragraph reads back at its first rendering (error %v), so a read of it searches nothing", err)
	}
	return read.Node().Children
}

func owedASettlement(t *testing.T, f spellingGuardFixture) func() {
	t.Helper()
	return func() {
		if _, err := f.db.Pool.Exec(t.Context(), `insert into doc_settlements_pending (artifact_id) select unnest($1::uuid[]) on conflict do nothing`, f.documents); err != nil {
			t.Fatalf("owe the documents a settlement between two tries: %v", err)
		}
	}
}

func requireClosedAndSwept(t *testing.T, f spellingGuardFixture, tries int) {
	t.Helper()
	if tries < 2 {
		t.Fatalf("the close ran %d tries: nothing was typed between two of them", tries)
	}
	closeCheckStatus(t, f.db, f.issue, "done", true)
	text, err := routedDocuments(t, f.server).Text(t.Context(), f.artifact)
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(text) {
		if strings.Contains(line, "#typed-question") {
			if strings.Contains(line, "state=") {
				t.Errorf("the ask typed between two tries of the close stands as %q, want the sweep after the close to take off the state it was typed with", line)
			}
			return
		}
	}
	t.Errorf("the closed document lost the ask typed between two tries of the close:\n%s", text)
}

func TestAnIssueClosesOnOneSpellingPlaceWhileSomeoneTypes(t *testing.T) {
	t.Parallel()
	f := newSpellingGuardFixture(t, 1, false)
	tries := runOnOnePlace(t, f.server, "close an issue", typedByAPeer(t, routedDocuments(t, f.server), f.artifact, typedBlocks(t, typedAskBlock)), func() {
		guardedSend(t, f, "PATCH", "/api/v1/issues/"+f.issue, map[string]string{"status": "done"}, 200)
	})
	requireClosedAndSwept(t, f, tries)
}

func TestAStatusChangeClosesAChildOnOneSpellingPlaceWhileSomeoneTypes(t *testing.T) {
	t.Parallel()
	f := newSpellingGuardFixture(t, 1, false)
	parent := decodeBody[model.Issue](t, guardedSend(t, f, "POST", "/api/v1/issues",
		map[string]any{"project": commandWitnessProject, "title": "The whole harbour", "force": true}, 201)).Key
	guardedSend(t, f, "PATCH", "/api/v1/issues/"+f.issue, map[string]string{"parent": parent}, 200)
	tries := runOnOnePlace(t, f.server, "close a child with its parent", typedByAPeer(t, routedDocuments(t, f.server), f.artifact, typedBlocks(t, typedAskBlock)), func() {
		guardedSend(t, f, "POST", legionStatusChangePath(parent), map[string]any{"status": "done", "include_children": true}, 200)
	})
	requireClosedAndSwept(t, f, tries)
	closeCheckStatus(t, f.db, parent, "done", true)
}

func TestNoRequestWaitsForASpellingPlaceWhileItHoldsOne(t *testing.T) {
	t.Parallel()
	for caller, rows := range guardedRequests() {
		for _, row := range rows {
			for typed, markdown := range map[string]string{"a paragraph": "Typed meanwhile.", "an ask block": typedAskBlock} {
				request := fmt.Sprintf("%s (%s) while someone types %s", row.name, caller, typed)
				t.Run(request, func(t *testing.T) {
					t.Parallel()
					f := newSpellingGuardFixture(t, 1, row.broken)
					write := row.prepare(t, f)
					service := routedDocuments(t, f.server)
					service.ForgetSpellingsForTest(1)
					var closed bool
					if err := f.db.Pool.QueryRow(t.Context(), `select closed_at is not null from issues where key = $1`, f.issue).Scan(&closed); err != nil {
						t.Fatal(err)
					}
					between := owedASettlement(t, f)
					switch {
					case row.broken:
						between = func() { f.broken.failNextLoad(f.artifact) }
						t.Log("nobody can type in this document, whose history does not load")
					case closed:
						t.Log("nobody can type in this document, whose issue is closed: it owes a settlement instead")
					default:
						between = typedByAPeer(t, service, f.artifact, typedBlocks(t, markdown))
					}
					tries := runOnOnePlace(t, f.server, request, between, write)
					if (!row.noSpelling || row.searchesOnce) && tries < 2 {
						t.Errorf("%s ran %d tries: nothing changed between two of them", request, tries)
					}
				})
			}
		}
	}
}

func closeWithChecks(t *testing.T) (handler http.Handler, database *store.Store, served *server, issue, head string) {
	t.Helper()
	options := resultsGitHubOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" })
	options.settle, options.documentSocket = pastTheRun, true
	handler, database, _, served = newRegisteredTestServer(t, options)
	issue = issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A close beside its checks").Key
	createIssueDocument(t, handler, issue, "notes.md", guardedRequestDocument)
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckOrdinary)+"\n"+pmdoctest.RespelledTitledParagraph+"\n")
	head = closeCheckStoredMerge(t, database, issue)
	closeCheckResult(t, handler, issue, "k1", "pass", head)
	settleIssue(t, routedDocuments(t, served), issue)
	return handler, database, served, issue, head
}

func TestAnIssueClosesOnOneSpellingPlaceWhileSomeoneTypesInItsChecks(t *testing.T) {
	t.Parallel()
	handler, database, served, issue, _ := closeWithChecks(t)
	verification := readResults(t, handler, issue).VerificationArtifactID
	var answer *httptest.ResponseRecorder
	tries := runOnOnePlace(t, served, "close an issue whose checks are typed in", typedByAPeer(t, routedDocuments(t, served), verification, misreadingParagraph(t)), func() {
		answer = closeCheckPatch(t, handler, issue, "done")
	})
	if tries < 2 {
		t.Fatalf("the close ran %d tries: nothing was typed between two of them", tries)
	}
	requireTaken(t, "close beside a typed paragraph in the Verification document", answer, http.StatusOK)
	closeCheckStatus(t, database, issue, "done", true)
}

func TestACloseWhoseCheckFailsBetweenItsTriesIsRefused(t *testing.T) {
	t.Parallel()
	handler, database, served, issue, head := closeWithChecks(t)

	var answer *httptest.ResponseRecorder
	tries := runOnOnePlace(t, served, "close an issue whose check fails meanwhile", func() {
		closeCheckResult(t, handler, issue, "k1", "fail", head)
	}, func() {
		answer = closeCheckPatch(t, handler, issue, "done")
	})
	if tries < 2 {
		t.Fatalf("the close ran %d tries: the check changed after it, not between two of them", tries)
	}
	closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, "k1 (unknown, pass_and_fail)")
	closeCheckStatus(t, database, issue, "triage", false)
}

func guardedHeadingKeep(t *testing.T, f spellingGuardFixture) func() *httptest.ResponseRecorder {
	t.Helper()
	const heading = "## The quay opens first"
	service := routedDocuments(t, f.server)
	decisions := seedDecisionsDocument(t, f.db, service, f.issue, "# Decisions\n\n"+heading+"\n\nThe quay opens before the gate.\n")
	id := blockIDsByText(t, f.alice, decisions)[heading]
	typedByAPeer(t, service, decisions, misreadingParagraph(t))()
	section, found, err := service.DecisionHeading(t.Context(), f.db.Pool, decisions, id)
	if id == "" || err != nil || !found {
		t.Fatalf("the heading %q (%s) reads no section: found %t, error %v", heading, id, found, err)
	}
	return func() *httptest.ResponseRecorder {
		return dispatchRequest(t, f.alice, http.MethodPost, "/api/v1/artifacts/"+decisions+"/blocks/"+id+"/keep",
			map[string]string{"text_sha256": section.TextSHA256}, "")
	}
}

func TestAHeadingKeepHoldsNoOwnerLockWhileItWaitsForASpellingPlace(t *testing.T) {
	t.Parallel()
	f := newSpellingGuardFixture(t, 1, false)
	service := routedDocuments(t, f.server)
	keep := guardedHeadingKeep(t, f)
	service.SetSpellPlacesForTest(1, time.Minute)
	holder, err := f.db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if err := store.LockOwner(t.Context(), holder, store.IssueOwner(f.issue)); err != nil {
		t.Fatal(err)
	}
	kept, edited := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
	go func() { kept <- keep() }()
	awaitLockWaiters(t, f.db, 1)
	go func() {
		edited <- dispatchRequest(t, f.alice, http.MethodPost, "/api/v2/artifacts/"+f.artifact+"/edits",
			map[string]any{"ops": []map[string]string{{"op": "insert", "after": "start", "markdown": "New start."}}}, "")
	}()
	awaitLockWaiters(t, f.db, 2)
	if held, _ := service.SpellPlacesHeldForTest(); held != 1 {
		t.Fatalf("the edit waits for the lock with %d spelling places held, want the only one", held)
	}
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the keep to end or to wait for the edit's spelling place", func() (string, bool) {
		return "it does neither", len(kept) == 1 || service.SpellPlacesWaitingForTest() == 1
	})
	if len(kept) == 0 && lockWaiters(t, f.db) != 0 {
		t.Error("the keep waits for the only spelling place under the owner lock that the edit holding the place waits for: neither ever ends")
		service.GrantSpellPlaceWaitsForTest()
	}
	requireCommandStatus(t, "the keep", testwait.Receive(t, "the keep to end", kept), http.StatusOK)
	requireCommandStatus(t, "the edit", testwait.Receive(t, "the edit to end", edited), http.StatusOK)
}
