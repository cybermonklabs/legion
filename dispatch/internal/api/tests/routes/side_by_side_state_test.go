//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/conversations"
	"github.com/cybermonklabs/legion/dispatch/internal/apptest/callerfixture"
	"github.com/cybermonklabs/legion/dispatch/internal/sidebyside"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

// The compaction queue folds a document's updates on a timer, minutes after they were written, during whichever request
// the run is then sending: another one on each side.
func TestNoCallerWorldCompactsADocumentOnATimer(t *testing.T) {
	t.Parallel()
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	for name, world := range map[string]*callerfixture.CallerWorld{
		"the reads world":                 callerfixture.NewCallerReads(t, callerfixture.CallerServer{}, service, iap, callerfixture.CallerQuiet),
		"the writes world":                callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, service, iap, callerfixture.CallerQuiet),
		"the writes world with the hooks": callerfixture.NewCallerWrites(t, callerfixture.CallerServer{Hooks: true}, service, iap, callerfixture.CallerQuiet),
	} {
		documents, ok := api.ServerDepsForTest(world.Served).Docs.(interface{ SchedulesCompaction() bool })
		if !ok || documents.SchedulesCompaction() {
			t.Errorf("%s: its document service (%T) runs a compaction queue, want none", name, api.ServerDepsForTest(world.Served).Docs)
		}
	}
}

// A document's room that nothing holds open closes after a while without use and folds the document's updates as it
// closes, also during whichever request the run is then sending.
func TestNoCallerWorldClosesARoomForBeingIdle(t *testing.T) {
	t.Parallel()
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	reads, writes := callerfixture.NewCallerReads(t, callerfixture.CallerServer{}, service, iap, callerfixture.CallerQuiet), callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, service, iap, callerfixture.CallerQuiet)
	for name, options := range map[string]testserver.TestServerOptions{
		"the reads world":  callerfixture.CallerReadsOptions(t, reads.Server, reads.Fakes, reads.Database, reads.AppKey),
		"the writes world": callerfixture.CallerWritesOptions(t, writes.Server, writes.Fakes, writes.Database, writes.AppKey),
	} {
		if options.DocumentRoomIdle != apitest.RepairRoomsNeverIdleOut {
			t.Errorf("%s: its rooms close after %s without use, want never", name, options.DocumentRoomIdle)
		}
	}
}

// A drive subscribes a session in the fake listener, and gives the fake secrets broker the record a
// login's code reads, neither through a request. A served world holds each once it is told, in fakes
// of its own, so the same requests answer there as on the recorder, whose own fakes they leave as
// they were.
func TestAServedWorldHoldsWhatADriveSetOutsideTheDatabase(t *testing.T) {
	t.Parallel()
	recorder := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	fakes := map[string]string{}
	encoded, err := json.Marshal(recorder.Fakes)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &fakes); err != nil {
		t.Fatal(err)
	}
	world := serveSideBySideWorld(t, storetest.Open(t), sidebyside.World{Name: "writes", Writes: true, Fakes: fakes, AppKey: recorder.AppKey},
		slog.New(slog.DiscardHandler))
	issue := apitest.CreateArtifactIssue(t, world.handler)
	const session = "session-tour-subscriber-0001"
	interests := sidebyside.State{Interests: &sidebyside.Interests{Session: session, Topics: []string{contracts.LegacyDispatchIssueSubject(issue.Key, ">")}}}
	recorder.Tour.Set(t, interests)
	drop := func(want int, when string) {
		t.Helper()
		if got := apitest.DispatchRequest(t, world.handler, http.MethodDelete, "/api/v2/issues/"+issue.Key+"/subscribers/"+session, nil, "alice"); got.Code != want {
			t.Errorf("drop the subscriber %s: status=%d body=%s, want %d", when, got.Code, apitest.CutBody(got.Body.String()), want)
		}
	}
	drop(http.StatusNotFound, "before the served world is told of it")
	tell := func(state sidebyside.State) {
		t.Helper()
		body, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := world.do(t, "POST /state", body); err != nil {
			t.Fatalf("tell the served world %s: %v", body, err)
		}
	}
	tell(interests)
	drop(http.StatusAccepted, "once the served world is told of it")
	recorder.Tour.Listener.Mu.Lock()
	if kept := recorder.Tour.Listener.Interests[session]; !slices.Equal(kept, interests.Interests.Topics) {
		t.Errorf("the recorder's session listens to %q once the served world dropped its own, want %q", kept, interests.Interests.Topics)
	}
	recorder.Tour.Listener.Mu.Unlock()

	login := func(set *apitest.TourSecretsBroker) string {
		record := "tour-record-" + uuid.NewString()
		set.Answer(http.MethodPost, "/v1/machine-logins/lookup", http.StatusOK, apitest.TourLoginRecord(record, "pending"))
		set.Answer(http.MethodPost, "/v1/credential-requests/"+record+"/approve", http.StatusOK, map[string]any{"credential_id": "tour-credential", "state": "approved"})
		return record
	}
	var set []sidebyside.State
	recorder.Tour.Secrets.Note = func(state sidebyside.State) { set = append(set, state) }
	first := login(recorder.Tour.Secrets)
	recorder.Tour.Secrets.Note = nil
	login(recorder.Tour.Secrets)
	for _, state := range set {
		tell(state)
	}
	approved := apitest.DispatchRequest(t, world.handler, http.MethodPut, "/api/v2/credential-requests/"+first+"/state",
		map[string]any{"state": "approved", "code": "ABCD-1234"}, "alice")
	if approved.Code != http.StatusOK {
		t.Errorf("approve the first drive's login once a second drive set its own on the recorder: status=%d body=%s, want 200", approved.Code, apitest.CutBody(approved.Body.String()))
	}
}

// The settle after a write fills search_items with the write's own items, as the worker of a
// deployed server does within a second, so they are charged to that write and not to the next search.
func TestTheSettleAfterAWriteFillsItsSearchItems(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateArtifactIssue(t, handler)
	sideBySideSettle(t, served, database)
	var queued int
	var held bool
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from search_items_queue), exists (select 1 from search_items where kind = 'issue' and id = $1)`, issue.Key).Scan(&queued, &held); err != nil {
		t.Fatalf("read the search items: %v", err)
	}
	if queued != 0 || !held {
		t.Errorf("once the write is settled %d items wait in the queue and the issue is searchable: %v; want 0 and true", queued, held)
	}
}

// The index a search reads scores by how many rows it holds, the dead ones that a rewrite of the table
// keeps for an open transaction among them, and two servers' transactions end at different moments.
func TestASearchReadsNoDeadRowThatAnOpenTransactionKept(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const items = 400
	if _, err := database.Pool.Exec(t.Context(), `
		insert into search_items (kind, id, written_at, node_kind, node_id, name, text, search)
		select 'issue', 'DEAD-' || n, now() + n * interval '1 second', 'issue', 'DEAD-' || n, 'A toured issue', 'A toured issue', to_tsvector('english', 'A toured issue')
		  from generate_series(1, $1::int) n`, items); err != nil {
		t.Fatalf("write the search items: %v", err)
	}
	var search sidebyside.SearchOrder
	const target = "/api/v2/search-results?q=toured+issue"
	own := apitest.ConnectOwn(t, database)
	if err := search.Before(t.Context(), own, target); err != nil {
		t.Fatal(err)
	}
	stored := func() (file, size int64) {
		t.Helper()
		if err := database.Pool.QueryRow(testwait.Context(t), `select pg_relation_filenode('search_items')::bigint, pg_relation_size('search_items')`).Scan(&file, &size); err != nil {
			t.Fatalf("read the size of search_items: %v", err)
		}
		return file, size
	}
	first, live := stored()

	reader, err := database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("open the transaction: %v", err)
	}
	defer reader.Rollback(testwait.Context(t))
	if _, err := reader.Exec(t.Context(), `select count(*) from projects`); err != nil {
		t.Fatalf("read in the open transaction: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update search_items set name = name`); err != nil {
		t.Fatalf("write each item again: %v", err)
	}
	search.Wrote("search_items")
	readied := make(chan error, 1)
	go func() { readied <- search.Before(t.Context(), own, target) }()
	testwait.Until(t, "the search items to be rewritten while the transaction is open", func() (string, bool) {
		file, size := stored()
		return fmt.Sprintf("file %d of %d bytes", file, size), file != first
	})
	if err := reader.Rollback(t.Context()); err != nil {
		t.Fatalf("end the open transaction: %v", err)
	}
	if err := testwait.Receive(t, "the search items to be in order", readied); err != nil {
		t.Fatal(err)
	}
	if _, size := stored(); size != live {
		t.Errorf("search_items takes %d bytes at the search, want the %d that its %d live rows take", size, live, items)
	}
}

// Three steps of the tour upload a file to a session that no project holds. Where a project is
// private, the upload answers 404, since nothing says whose the session is; where none is, 201. The
// recorder tours a world of each, so each of the three is served.
func TestTheRecorderToursAWorldThatServesASessionNoProjectHolds(t *testing.T) {
	t.Parallel()
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	served := map[bool]int{}
	for _, building := range sideBySideWorlds() {
		if !building.tours() || building.part > 0 {
			continue
		}
		world := callerfixture.NewCallerWrites(t, building.server, service, iap, callerfixture.CallerQuiet)
		uploaded := apitest.MultipartRequest(t, world.Handler, "/api/v1/agents/session-tour-files-0001/artifacts", map[string]string{"name": "tour-report.txt"},
			"tour-report.txt", "text/plain", []byte("A report.\n"), "alice")
		served[building.server.Public] = uploaded.Code
	}
	if served[false] != http.StatusNotFound || served[true] != http.StatusCreated {
		t.Errorf("the upload answers %d on the toured world whose projects are private and %d on the one whose are public, want 404 and 201 (0: no such world tours)",
			served[false], served[true])
	}
}

// The parts of a world share its routes out: each route goes to one part, whatever their number.
func TestTheRecorderSendsEachRouteOnOnePartOfItsWorld(t *testing.T) {
	t.Parallel()
	routes := []string{"a", "b", "c", "d", "e", "f", "g"}
	sent, names := map[sideBySideWorld][]string{}, map[string]bool{}
	for _, world := range sideBySideWorlds() {
		if names[world.String()] {
			t.Errorf("two worlds are named %q", world)
		}
		names[world.String()] = true
		whole := sideBySideWorld{server: world.server, reads: world.reads}
		sent[whole] = append(sent[whole], share(world, routes)...)
	}
	if len(sent) != 2*len(callerServers) {
		t.Errorf("the worlds are of %d settings, want the reads and the writes of each of %d", len(sent), len(callerServers))
	}
	for world, dealt := range sent {
		slices.Sort(dealt)
		if !slices.Equal(dealt, routes) {
			t.Errorf("%s: its parts send %q, want each of %q once", world, dealt, routes)
		}
	}
}

// A step the recorder sends nothing of is named with its reason: a step that is only skipped would look
// to the run like one that both sides answered alike.
func TestTheRecorderNamesEachStepAWorldToursWithout(t *testing.T) {
	t.Parallel()
	setup := func(*testing.T, *testserver.RouteTour) testserver.TourRequest { return testserver.TourRequest{} }
	tour := []testserver.TourStep{
		{Method: http.MethodGet, Pattern: "/asks", Name: "by its author", Setup: setup},
		{Method: http.MethodGet, Pattern: "/asks", Name: "of an agent no project holds", Setup: setup, Unowned: true},
		{Method: http.MethodGet, Pattern: "/asks", Name: "in a world of its own", SetupIsolated: func(*testing.T, testserver.RegisterServer) (*testserver.RouteTour, testserver.TourRequest) {
			return nil, testserver.TourRequest{}
		}},
		{Method: http.MethodGet, Pattern: "/notes", Name: "of a route the run leaves out", Setup: setup},
	}
	toured := map[bool]bool{}
	for _, building := range sideBySideWorlds() {
		steps, unsent := sideBySideSteps(sidebyside.Selection{Mounts: []string{"GET /api/v2/asks"}}, building, tour)
		var sent, named []string
		for _, step := range steps["GET /api/v2/asks"] {
			sent = append(sent, step.Name)
		}
		for _, step := range unsent {
			if step.Failed || step.Reason == "" || step.World != building.String() || step.Mount != "GET /api/v2/asks" {
				t.Errorf("%s: the step %+v, want it named on its world with a reason, and not as failed", building, step)
			}
			named = append(named, step.Step)
		}
		var wantSent, wantNamed []string
		if building.tours() {
			toured[building.server.Public] = true
			wantSent, wantNamed = []string{"by its author"}, []string{"of an agent no project holds", "in a world of its own"}
			if building.server.Public {
				wantSent, wantNamed = []string{"by its author", "of an agent no project holds"}, []string{"in a world of its own"}
			}
		}
		if !slices.Equal(sent, wantSent) || !slices.Equal(named, wantNamed) || len(steps) > 1 {
			t.Errorf("%s: sends %q and names %q, want %q and %q", building, sent, named, wantSent, wantNamed)
		}
	}
	if !toured[false] || !toured[true] {
		t.Errorf("the worlds that tour are %v by whether their projects are public, want one of each", toured)
	}
}

func TestEachStepOfTheTourNamesTheFileThatAddsIt(t *testing.T) {
	t.Parallel()
	files := map[string]string{}
	for _, step := range testserver.TourSteps() {
		if !strings.HasPrefix(step.File, "routes_v2_tour_") || !strings.HasSuffix(step.File, ".go") {
			t.Errorf("the step %s names the file %q, want a routes_v2_tour_*.go", step.NameMethod(), step.File)
		}
		files[step.Route()] = step.File
	}
	if got := files["GET /api/v2/access/person"]; got != "routes_v2_tour_access.go" {
		t.Errorf("GET /api/v2/access/person is a step of %q, want routes_v2_tour_access.go", got)
	}
}

// A test hook answers only a server whose hooks are on, so a hook's step sent with the others would be
// refused, or sent nowhere.
func TestATestHooksStepIsSentOnTheWritesWorldWithTheHooksOnAlone(t *testing.T) {
	t.Parallel()
	setup := func(*testing.T, *testserver.RouteTour) testserver.TourRequest { return testserver.TourRequest{} }
	tour := []testserver.TourStep{
		{Method: http.MethodPost, Pattern: "/_test/github/age", Name: "a generation", Setup: setup},
		{Method: http.MethodGet, Pattern: "/_test/github/authority", Name: "a generation", Setup: setup},
		{Method: http.MethodPost, Pattern: "/_test/artifacts/{id}/newer-content", Name: "of a later build", Setup: setup},
	}
	var mounts []string
	for _, step := range tour {
		mounts = append(mounts, step.Route())
	}
	for _, building := range sideBySideWorlds() {
		steps, unsent := sideBySideSteps(sidebyside.Selection{Mounts: mounts}, building, tour)
		hooked := building == sideBySideWorld{server: callerfixture.CallerServer{Hooks: true}}
		if want := map[bool]int{true: 2}[hooked]; len(steps) != want {
			t.Errorf("%s: hooks' steps are sent to %d mounts, want %d", building, len(steps), want)
		}
		if want := map[bool]int{true: 1}[hooked]; len(unsent) != want || hooked && unsent[0].Mount != mounts[2] {
			t.Errorf("%s: names the unsent steps %+v, want the one whose document never settles, where the hooks are on", building, unsent)
		}
	}
}

// A server that stopped leaves a document that nobody has open owing its settlement: a settle that
// waited for a room to make it would hold its world until the recorder's deadline. The side names that
// document, once, and not one that an edit's or a rebuild's own settlement settled.
func TestASettleResumesTheDocumentNobodyHasOpenAndNamesIt(t *testing.T) {
	t.Parallel()
	w := callerfixture.NewCallerWrites(t, callerfixture.CallerServer{}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	side := &sideBySideServed{WorldParts: testserver.WorldParts{Served: w.Served}, database: w.Database, outbox: &apitest.RecordingOutboxPublisher{}, agents: conversations.NewAgentPublishRecorder()}
	resumed := func(what string) []string {
		t.Helper()
		if _, err := side.do(t, "POST /settle", nil); err != nil {
			t.Fatalf("settle after %s: %v", what, err)
		}
		published, err := side.do(t, "GET /published", nil)
		if err != nil {
			t.Fatalf("read what %s left: %v", what, err)
		}
		return published.Resumed
	}
	edited, rebuilt := w.Tour.Document(t), w.Tour.UnloadableDocument(t)
	resumed("the setup")
	for _, write := range []struct {
		path string
		body map[string]any
	}{
		{"/api/v1/artifacts/" + edited + "/edits", map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "One line more."}}}},
		{"/api/v1/artifacts/" + rebuilt + "/rebuild", map[string]any{"markdown": "Rebuilt.\n"}},
	} {
		answer := apitest.DispatchRequest(t, w.Handler, http.MethodPost, write.path, write.body, "alice")
		if answer.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", write.path, answer.Code, apitest.CutBody(answer.Body.String()))
		}
		if got := resumed(write.path); len(got) != 0 {
			t.Errorf("after %s the side resumed %q, want none", write.path, got)
		}
	}
	apitest.SeedExec(t, w.Database, "a stopped server leaves a settlement owed", `insert into doc_settlements_pending (artifact_id) values ($1)`, rebuilt)
	if got := resumed("a stopped server left a settlement"); !slices.Equal(got, []string{rebuilt}) {
		t.Errorf("after a stopped server left a settlement the side resumed %q, want %q", got, rebuilt)
	}
	if again := resumed("nothing"); len(again) != 0 {
		t.Errorf("a settle after that document was settled resumed %q, want none", again)
	}
	for _, document := range []string{edited, rebuilt} {
		if apitest.DocumentOwesSettlement(t, w.Database, document) {
			t.Errorf("%s still owes its settlement", document)
		}
	}
}
