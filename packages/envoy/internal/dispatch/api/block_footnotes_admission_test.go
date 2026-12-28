package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type footnoteAdmissions struct {
	mu    sync.Mutex
	asked [][]string
	fail  bool
}

func (a *footnoteAdmissions) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL != documentProjectsByID {
		return ctx
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, argument := range data.Args {
		if documents, ok := argument.([]string); ok {
			a.asked = append(a.asked, slices.Clone(documents))
		}
	}
	if !a.fail {
		return ctx
	}
	failed, cancel := context.WithCancel(ctx)
	cancel()
	return failed
}

func (*footnoteAdmissions) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (a *footnoteAdmissions) setFail(fail bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.fail = fail
}

const footnoteAdmissionSpec = ":::requirement{#r1}\n" + callsDefinedFootnote + "\n:::\n\n" +
	":::decision{#d1}\nWe chose the table[^k1] over the file.\n:::\n\n" + footnoteDefinedOutside

const typedFootnote = "[^k2]: The typed note."

type footnoteAdmissionRig struct {
	*privateProjectRig
	admissions            *footnoteAdmissions
	documents             *renderWatch
	service               *docs.Service
	peers                 []*syncedPeer
	shown, hidden         string
	shownSpec, hiddenSpec string
}

func newFootnoteAdmissionRig(t *testing.T) *footnoteAdmissionRig {
	t.Helper()
	admissions := &footnoteAdmissions{}
	rig := &footnoteAdmissionRig{
		privateProjectRig: newPrivateProjectRig(t, testServerOptions{settle: time.Hour, browserPeers: true, tracer: admissions}),
		admissions:        admissions,
	}
	rig.service = routedDocuments(t, rig.served)
	rig.documents = &renderWatch{API: rig.served.deps.Docs}
	rig.served.deps.Docs = rig.documents
	seedMember(t, rig.database, rig.deps, unlistedPerson, string(model.MemberFull), "")
	seedMember(t, rig.database, rig.deps, listedPerson, string(model.MemberFull), privateTestProject)
	seedMember(t, rig.database, rig.deps, accessRestricted, string(model.MemberRestricted), brokerTestProject)
	for _, place := range []struct {
		project   string
		key, spec *string
	}{{brokerTestProject, &rig.shown, &rig.shownSpec}, {privateTestProject, &rig.hidden, &rig.hiddenSpec}} {
		key := rig.issue(t, place.project, "Footnotes of "+place.project, map[string]any{"spec": footnoteAdmissionSpec})
		spec := readTestIssue(t, rig.handler, key).PrimaryArtifactID
		*place.key, *place.spec = key, spec
		if version := editSpec(t, rig.handler, key, []map[string]any{{"op": "replace", "find": "first.", "with": "again."}}); version.Number != 2 {
			t.Fatalf("the edit of %s's spec wrote version %d, want 2", key, version.Number)
		}
		requireTaken(t, "propose r1 of "+key,
			writeStateAs(t, rig.handler, key, footnoteRequirement(key), graphstore.StateProposed, brokerTestPerson), http.StatusOK)
		peer := connectBrowserPeer(t, rig.service, spec)
		rig.peers = append(rig.peers, peer)
		peer.appendParagraph(t, "The typed paragraph calls[^k2].\n\n"+typedFootnote+"\n")
		peer.barrier(t)
		waitForLiveText(t, rig.service, spec, typedFootnote)
	}
	awaitBackgroundWrites(t, rig.served)
	rig.documents.watch(true)
	return rig
}

func (rig *footnoteAdmissionRig) closeRooms(t *testing.T) {
	t.Helper()
	for _, peer := range rig.peers {
		peer.closeAndWait(t)
	}
	if err := rig.service.Quiesce(t.Context()); err != nil {
		t.Fatalf("close the specs' rooms: %v", err)
	}
	for _, spec := range []string{rig.shownSpec, rig.hiddenSpec} {
		waitForLiveText(t, rig.service, spec, typedFootnote)
	}
}

func (rig *footnoteAdmissionRig) take() (asked [][]string, read []string) {
	rig.admissions.mu.Lock()
	asked, rig.admissions.asked = rig.admissions.asked, nil
	rig.admissions.mu.Unlock()
	rig.documents.mu.Lock()
	renders := rig.documents.renders
	rig.documents.renders = nil
	rig.documents.mu.Unlock()
	for _, render := range renders {
		if document, footnotes := strings.CutPrefix(render, "TextWithSchemaVersion "); footnotes {
			read = append(read, document)
		}
	}
	return asked, read
}

func (rig *footnoteAdmissionRig) get(t *testing.T, login, target string) *httptest.ResponseRecorder {
	t.Helper()
	request := newDispatchRequest(t, http.MethodGet, target, nil, login)
	request.Header.Set(displayTreesHeader, "1")
	return rig.serve(request)
}

type footnoteAdmissionRead struct {
	labels map[string][]string
	asked  [][]string
	read   []string
	budget footnoteDocuments
}

func (rig *footnoteAdmissionRig) callFootnotes(t *testing.T, login string, version int, documents []string) (footnoteAdmissionRead, error) {
	t.Helper()
	ctx := rig.served.requestContext(withRequestViewer(t.Context(), model.BrowserActor(login)))
	if _, err := rig.served.requestViewer(ctx); err != nil {
		t.Fatalf("resolve what %s sees: %v", login, err)
	}
	texts := make(map[string]drawnText, len(documents))
	for _, document := range documents {
		texts[document] = drawnText{
			block: refs.DocumentBlock{ArtifactID: document, BlockID: "caller"},
			text:  "Read the note[^k1] and the typed note[^k2].",
		}
	}
	rig.take()
	got := footnoteAdmissionRead{labels: map[string][]string{}}
	called, _, err := calledFootnotes(ctx, rig.served, documents, texts, version, &got.budget)
	got.asked, got.read = rig.take()
	for document, source := range called {
		got.labels[document] = source.labels
	}
	return got, err
}

func (rig *footnoteAdmissionRig) requireFootnotes(t *testing.T, what, login string, version int, documents []string, want footnoteAdmissionRead) {
	t.Helper()
	got, err := rig.callFootnotes(t, login, version, documents)
	if err != nil {
		t.Fatalf("%s: read the footnotes: %v", what, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s: the read is %+v, want %+v", what, got, want)
	}
}

func footnoteRequirement(key string) string {
	return refs.BlockRef("dispatch://"+key+"/spec", "r1")
}

func labelsOf(documents []string, labels ...string) map[string][]string {
	of := make(map[string][]string, len(documents))
	for _, document := range documents {
		of[document] = labels
	}
	return of
}

func TestFootnotesReadOnlyTheDocumentsTheirReaderSees(t *testing.T) {
	t.Parallel()
	rig := newFootnoteAdmissionRig(t)
	missing := uuid.NewString()
	documents := []string{rig.hiddenSpec, missing, rig.shownSpec}
	both, shown := []string{rig.hiddenSpec, rig.shownSpec}, []string{rig.shownSpec}

	rig.requireFootnotes(t, "a reader of every row", unlistedPerson, 0, documents, footnoteAdmissionRead{
		labels: labelsOf(both, "k1", "k2"), read: documents, budget: footnoteDocuments{read: 3},
	})

	rig.makePrivate(t)
	readers := []struct {
		name, login string
		sees        []string
	}{
		{"a full member outside the private project", unlistedPerson, shown},
		{"a limited member of the public project", accessRestricted, shown},
		{"the person the private project lists", listedPerson, both},
	}
	requireAdmitted := func(rooms string) {
		t.Helper()
		for _, reader := range readers {
			what := rooms + ", " + reader.name
			rig.requireFootnotes(t, what+", the current texts", reader.login, 0, documents, footnoteAdmissionRead{
				labels: labelsOf(reader.sees, "k1", "k2"), asked: [][]string{documents}, read: reader.sees, budget: footnoteDocuments{read: 3},
			})
			rig.requireFootnotes(t, what+", version 1", reader.login, 1, documents, footnoteAdmissionRead{
				labels: labelsOf(reader.sees, "k1"), budget: footnoteDocuments{read: 3},
			})
		}
	}
	requireAdmitted("open rooms")
	rig.closeRooms(t)
	requireAdmitted("closed rooms")

	pastTheBound := make([]string, 0, footnoteDocumentsMax+1)
	for range footnoteDocumentsMax - 1 {
		pastTheBound = append(pastTheBound, uuid.NewString())
	}
	pastTheBound = append(pastTheBound, rig.shownSpec, rig.hiddenSpec)
	rig.requireFootnotes(t, "one document past the bound", listedPerson, 0, pastTheBound, footnoteAdmissionRead{
		labels: labelsOf(shown, "k1", "k2"), asked: [][]string{pastTheBound[:footnoteDocumentsMax]}, read: shown,
		budget: footnoteDocuments{read: footnoteDocumentsMax, unread: 1},
	})
}

type footnoteTreeRead struct {
	name             string
	target           func(key string) string
	path             string
	follows, trailed string
}

func footnoteTreeReads() []footnoteTreeRead {
	references := func(path, pin string) func(string) string {
		return func(key string) string {
			return path + "?" + url.Values{"to": {footnoteRequirement(key) + pin}}.Encode()
		}
	}
	ofIssue := func(version, read string) func(string) string {
		return func(key string) string { return "/api/" + version + "/issues/" + key + "/" + read }
	}
	const note, table = "Read the note", "We chose the table"
	reads := []footnoteTreeRead{
		{"the references read's node, v1", references("/api/v1/references", ""), "node.text_tree", note, " again."},
		{"the references read's node, v2", references("/api/v2/references", ""), "node.text_tree", note, " again."},
		{"the references read's pin, v1", references("/api/v1/references", "@v1"), "node.pin.text_tree", note, " first."},
		{"the references read's pin, v2", references("/api/v2/references", "@v1"), "node.pin.text_tree", note, " first."},
		{"the proposed read", ofIssue("v1", "proposed"), "nodes.0.excerpt.text_tree", note, " again."},
		{"the decisions read, v1", ofIssue("v1", "decisions"), "entries.0.text_tree", table, " over the file."},
		{"the decisions read, v2", ofIssue("v2", "decisions"), "items.0.text_tree", table, " over the file."},
	}
	for _, route := range referenceTargetsRoutes {
		reads = append(reads,
			footnoteTreeRead{"a reference target, " + route.path, func(key string) string {
				return route.target(footnoteRequirement(key))
			}, route.members + ".0.text_tree", note, " again."},
			footnoteTreeRead{"a reference target's pin, " + route.path, func(key string) string {
				return route.target(footnoteRequirement(key) + "@v1")
			}, route.members + ".0.pin.text_tree", note, " first."})
	}
	return reads
}

func TestTheReadsThatDrawFootnotesAdmitTheirDocumentsFirst(t *testing.T) {
	t.Parallel()
	rig := newFootnoteAdmissionRig(t)
	rig.makePrivate(t)
	reads := footnoteTreeReads()
	readers := []struct{ name, login, key, spec string }{
		{"a limited member of the public project", accessRestricted, rig.shown, rig.shownSpec},
		{"the person the private project lists", listedPerson, rig.hidden, rig.hiddenSpec},
	}
	requireDrawn := func(rooms string) {
		t.Helper()
		for _, read := range reads {
			for _, reader := range readers {
				what := rooms + ", " + read.name + ", " + reader.name
				rig.take()
				response := rig.get(t, reader.login, read.target(reader.key))
				asked, documents := rig.take()
				requireTaken(t, what, response, http.StatusOK)
				tree, held := valueAt(t, response, read.path)
				if !held {
					t.Fatalf("%s: the answer carries no %s: %s", what, read.path, response.Body)
				}
				requireFootnotedTree(t, what, tree, &footnotedReference{label: "k1", follows: read.follows}, read.follows, read.trailed)
				if want := []string{reader.spec}; !reflect.DeepEqual(asked, [][]string{want}) || !slices.Equal(documents, want) {
					t.Errorf("%s: asked which of the documents %v the reader sees and read the current text of %v, want one admission and one read of %v",
						what, asked, documents, want)
				}
			}
		}
	}
	requireDrawn("open rooms")
	rig.closeRooms(t)
	requireDrawn("closed rooms")

	asHidden := strings.NewReplacer(missingIssue, rig.hidden, missingProject, privateTestProject)
	for _, read := range reads {
		for _, login := range []string{unlistedPerson, accessRestricted} {
			rig.take()
			hidden := rig.get(t, login, read.target(rig.hidden))
			missing := rig.get(t, login, read.target(missingIssue))
			for _, difference := range answerDifferences(hidden, missing, asHidden) {
				t.Errorf("%s as %s: the private project's document %s", read.name, login, difference)
			}
			if asked, documents := rig.take(); len(asked) != 0 || len(documents) != 0 {
				t.Errorf("%s as %s: a hidden or a missing document asked for the admission of %v and read %v, want neither",
					read.name, login, asked, documents)
			}
		}
	}

	rig.admissions.setFail(true)
	for _, read := range reads {
		rig.take()
		response := rig.get(t, accessRestricted, read.target(rig.shown))
		asked, documents := rig.take()
		requireTaken(t, read.name+" whose admission fails", response, http.StatusInternalServerError)
		if len(asked) != 1 || len(documents) != 0 {
			t.Errorf("%s: a failed admission of %v read the current text of %v, want one admission and no read", read.name, asked, documents)
		}
	}
}
