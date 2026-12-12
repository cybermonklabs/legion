package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// allPublicSkips names each GET row of the table that every_get_route_answers_byte_for_byte does
// not send, with why. Every GET row has a drive (TestEveryGETRowHasADrive), so it is empty; a row
// added later with no drive fails the walk until it has one or a reason here.
var allPublicSkips = map[string]string{}

// allPublicVolatile is the members of a GET row's answer, beside its drive's own volatile members,
// that two servers' answers on one state differ in: the delivery reads stamp the moment each one
// computed its answer, under /api/v1 and under /api/v2, which answers them in the same shape. The
// read drive sends no GET that writes twice, so its drives list none.
var allPublicVolatile = map[string][]volatileMember{
	"GET /api/v1/delivery/timeline": {{"measures.computed_at", readTime}},
	"GET /api/v1/delivery/measures": {{"computed_at", readTime}},
	"GET /api/v1/delivery/pipeline": {{"computed_at", readTime}},
	"GET /api/v2/delivery/timeline": {{"measures.computed_at", readTime}},
	"GET /api/v2/delivery/measures": {{"computed_at", readTime}},
	"GET /api/v2/delivery/pipeline": {{"computed_at", readTime}},
}

// allPublicPair is the two servers TestAllPublicDeploymentUnchanged compares on one seeded
// database: the baseline, whose request store sends the viewer's settings as the owner and so
// meets no policy (storetest.RequestAsOwner: main's behaviour), and the server production builds,
// on the request store as dispatch_app (testDeps).
type allPublicPair struct {
	baseline, request *rlsServer
}

// newAllPublicPair builds the pair on the drive world's database, each from the drive rig's own
// dependencies with its stores replaced, so both serve the GitHub, the listener, the broker and
// the test hooks the drive's state was written with. documents, when set, gives each server a
// document service of its own on the system store.
func newAllPublicPair(t *testing.T, world *driveWorld, documents bool, change func(*Deps)) allPublicPair {
	t.Helper()
	build := func(request *store.Store) *rlsServer {
		deps := world.rig.deps
		deps.Store, deps.System = request, world.raw
		if documents {
			service := docs.New(docs.Deps{Store: world.raw, Request: request, Events: deps.Events, Origins: testOrigins, Identity: headerIdentity(world.raw), Settle: time.Hour})
			testcleanup.Add(t, func() {
				if err := service.Shutdown(context.Background()); err != nil {
					t.Errorf("shut the document service down: %v", err)
				}
			})
			deps.Docs = service
		}
		if change != nil {
			change(&deps)
		}
		mux := newRecordingMux()
		served := register(mux, t.Context(), deps)
		served.readWorkers = &duty.Work{}
		// every_get_route_answers_byte_for_byte reads both issue references routes on each server,
		// so each takes the test servers' bound too.
		served.referencesBound = testReferencesClosureBound
		testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
		return &rlsServer{handler: mux, served: served, deps: deps, mux: mux, database: world.raw}
	}
	baseline := build(storetest.RequestAsOwner(t, world.raw))
	return allPublicPair{baseline: baseline, request: build(testDeps(t, world.raw).Store)}
}

// TestAllPublicDeploymentUnchanged: in a deployment with no private project and no
// limited member, the server on the request store answers what main answers. The state is the read
// drive's seeded store (newDriveWorld), every kind of state a GET row reads; each row compares the
// server production builds with a baseline server on the same database whose request store meets
// no policy (storetest.RequestAsOwner). Each subtest builds its own pair on that database, but
// writes_answer_alike, which writes to a database of each server's own, and
// a_head_learned_only_from_github_stays_in_the_answer, whose pair reads a GitHub of its own on a
// database of its own (readOnlyResultsRig).
func TestAllPublicDeploymentUnchanged(t *testing.T) {
	t.Parallel()
	world := newDriveWorld(t)
	writer := world.brokerSend("the drive's writing token", world.writer)

	t.Run("every_get_route_answers_byte_for_byte", func(t *testing.T) {
		pair := newAllPublicPair(t, world, false, nil)
		drives := maps.Clone(readRowDrives)
		maps.Copy(drives, getWriteDrives)
		var names []string
		for _, route := range pair.request.served.routes() {
			if route.Method != http.MethodGet {
				continue
			}
			name := route.Method + " " + route.Pattern
			if _, driven := drives[name]; !driven {
				if reason, skipped := allPublicSkips[name]; skipped {
					t.Logf("%s is not sent: %s", name, reason)
				} else {
					t.Errorf("%s has no drive (readRowDrives, getWriteDrives) and no reason in allPublicSkips", name)
				}
				continue
			}
			names = append(names, name)
		}
		for _, name := range sendOrder(t, names, drives) {
			drive := drives[name]
			target := world.fill(t, drive.target)
			baseline := pair.baseline.serve(t, writer.request(t, target))
			pair.baseline.awaitWork(t)
			request := pair.request.serve(t, writer.request(t, target))
			pair.request.awaitWork(t)
			if want := max(drive.status, http.StatusOK); baseline.Code != want {
				t.Errorf("GET %s: the baseline answered %d %s, and the drive's state answers %d, so the comparison proves nothing",
					target, baseline.Code, cutBody(baseline.Body.String()), want)
			}
			if difference := allPublicDifference(request, baseline, append(slices.Clone(drive.volatile), allPublicVolatile[name]...)); difference != "" {
				t.Errorf("GET %s: %s", target, difference)
			}
		}
		t.Logf("compared %d GET rows", len(names))
	})
	t.Run("empty_scope_personal_bearer_answers_byte_for_byte", func(t *testing.T) {
		minted := mintPersonalToken(t, world.rig.handler, drivePerson, "the all-public personal token with no scopes", []string{})
		if minted.Scopes == nil || len(minted.Scopes) != 0 {
			t.Fatal("the empty-scope personal token's mint must answer scopes []")
		}
		var owner string
		var scopes []string
		if err := world.raw.Pool.QueryRow(t.Context(), `select owner, scopes from agent_tokens where id = $1`, minted.ID).Scan(&owner, &scopes); err != nil {
			t.Fatalf("read the empty-scope personal token's stored owner and scopes: %v", err)
		}
		if owner != drivePerson || scopes == nil || len(scopes) != 0 {
			t.Fatal("the personal bearer must be stored for the drive person with a non-null empty scope array")
		}
		world.startPersonalPair(t)
		bearer := personalSend("the drive person's personal bearer with no scopes", minted.Token)
		authorization := "Bearer " + minted.Token
		pair := newAllPublicPair(t, world, false, nil)
		drives := maps.Clone(readRowDrives)
		maps.Copy(drives, getWriteDrives)
		var names []string
		for _, route := range pair.request.served.routes() {
			if route.Method != http.MethodGet {
				continue
			}
			name := route.Method + " " + route.Pattern
			if _, driven := drives[name]; !driven {
				t.Errorf("%s has no drive (readRowDrives, getWriteDrives) for the empty-scope personal bearer", name)
				continue
			}
			names = append(names, name)
		}
		for _, required := range []string{
			"GET /api/v1/whoami", "GET /api/v1/projects",
			"GET /api/v1/me/agent-tokens", "GET /api/v2/me/agent-tokens",
		} {
			if !slices.Contains(names, required) {
				t.Errorf("%s: the empty-scope personal bearer's required anchor has no registered GET drive", required)
			}
		}
		// This is the owner's request-pool regression, not the separate native-main build
		// comparison. The empty-scope bearer's own baseline decides statuses and codes;
		// the broker's drive.status is not its oracle on routes that require a scope.
		for _, name := range sendOrder(t, names, drives) {
			drive := drives[name]
			target := world.fill(t, drive.target)
			var baseline *httptest.ResponseRecorder
			for _, server := range []struct {
				who    string
				server *rlsServer
			}{{"the baseline", pair.baseline}, {"the request store's server", pair.request}} {
				read := bearer.request(t, target)
				if len(read.Header) != 2 || read.Header.Get("Authorization") != authorization ||
					len(read.Header.Values("Authorization")) != 1 ||
					read.Header.Get(displayTreesHeader) != "1" || len(read.Header.Values(displayTreesHeader)) != 1 {
					t.Fatal("the personal read must carry only its bearer and the drive's display-tree header, with no DPoP proof, browser identity or cookie")
				}
				response := server.server.serve(t, read)
				server.server.awaitWork(t)
				if baseline == nil {
					baseline = response
				} else if difference := allPublicDifference(response, baseline, append(slices.Clone(drive.volatile), allPublicVolatile[name]...)); difference != "" {
					t.Errorf("GET %s: %s", target, difference)
				}
				switch name {
				case "GET /api/v1/whoami":
					var identity struct {
						Kind   string   `json:"kind"`
						Owner  *string  `json:"owner"`
						Scopes []string `json:"scopes"`
					}
					if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &identity) != nil ||
						identity.Kind != "agent" || identity.Owner == nil || *identity.Owner != drivePerson ||
						identity.Scopes == nil || len(identity.Scopes) != 0 {
						t.Errorf("GET %s: %s must authenticate the drive owner with scopes []", target, server.who)
					}
				case "GET /api/v1/projects":
					var projects []model.Project
					if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &projects) != nil ||
						!slices.ContainsFunc(projects, func(project model.Project) bool { return project.Key == driveProject }) {
						t.Errorf("GET %s: %s must return the seeded drive project to the empty-scope personal bearer", target, server.who)
					}
				case "GET /api/v1/me/agent-tokens", "GET /api/v2/me/agent-tokens":
					code, _ := answerCode(response)
					if response.Code != http.StatusForbidden || code != "OAUTH_SCOPE_REQUIRED" {
						t.Errorf("GET %s: %s must retain the empty-scope bearer's native person-scope refusal, got %d %q",
							target, server.who, response.Code, code)
					}
				}
			}
		}
		t.Logf("compared %d GET rows with an empty-scope personal bearer", len(names))
	})
	t.Run("writes_answer_alike", func(t *testing.T) {
		// Two databases, one each, each written the same writes from the same state: the
		// baseline's and the request store's answers must carry one status and one code.
		baselineDatabase, requestDatabase := storetest.Open(t), storetest.Open(t)
		for _, database := range []*store.Store{baselineDatabase, requestDatabase} {
			seedPeople(t, database, rlsOwner)
		}
		baseline := newRLSServer(t, baselineDatabase, rlsServerConfig{asOwner: true})
		request := newRLSServer(t, requestDatabase, rlsServerConfig{})
		writes := []struct {
			what, method, target string
			body                 any
		}{
			{"a project's create", http.MethodPost, "/api/v1/projects", map[string]any{"key": "ALIKE", "name": "Alike"}},
			{"a refused project create", http.MethodPost, "/api/v1/projects", map[string]any{"key": "not a key", "name": "Refused"}},
			{"an issue's create", http.MethodPost, "/api/v1/issues", map[string]any{"project": "ALIKE", "title": "The first issue", "spec": "# Spec\n\nThe first.\n", "force": true}},
			{"a second issue's create", http.MethodPost, "/api/v1/issues", map[string]any{"project": "ALIKE", "title": "The second issue", "force": true}},
			{"a comment", http.MethodPost, "/api/v1/issues/ALIKE-1/comments", map[string]any{"body": "A remark."}},
			{"a status change", http.MethodPost, "/api/v1/issues/ALIKE-1/status-change", map[string]any{"status": "todo"}},
			{"a link", http.MethodPatch, "/api/v1/issues/ALIKE-2", map[string]any{"blocked_by": []string{"ALIKE-1"}}},
			{"a refused link", http.MethodPatch, "/api/v1/issues/ALIKE-1", map[string]any{"blocked_by": []string{"ALIKE-2"}}},
		}
		for _, write := range writes {
			want := baseline.as(t, rlsOwner, write.method, write.target, write.body)
			got := request.as(t, rlsOwner, write.method, write.target, write.body)
			wantCode, _ := answerCode(want)
			gotCode, _ := answerCode(got)
			if got.Code != want.Code || gotCode != wantCode {
				t.Errorf("%s: the request store answers %d %q (%s), and the baseline %d %q (%s)",
					write.what, got.Code, gotCode, cutBody(got.Body.String()), want.Code, wantCode, cutBody(want.Body.String()))
			}
		}
	})
	t.Run("a_head_learned_only_from_github_stays_in_the_answer", func(t *testing.T) {
		// A read-only caller's results read of a result at the head of a pull request no row
		// holds: the read learns the head from GitHub, stores it nowhere, and lays it beside the
		// stored rows (delivery's answeredHeadsRelation), whose stored arm reads only the keys
		// the results path's owner lookups find. The server on the request store answers that
		// head as the baseline does, on one database, with one GitHub, each read made at a moment of
		// the fixture's results clock (standingResultsClock), which both servers read.
		fixture := readOnlyResultsRig(t)
		rig, github := fixture.rig, fixture.github
		issue := issueInRepository(t, rig.handler, "RORP", "acme/widgets", "Opened after the record")
		uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
		recorded := decodeBody[recordedResult](t, recordResult(t, rig.handler, issue.Key, resultBody("k1", "pass", headCommit, nil)))
		github.answersPulls(openPullAt(91, issue.Key))
		deps := rig.deps
		deps.Store = storetest.RequestAsOwner(t, rig.database)
		baseline := newRecordingMux()
		served := register(baseline, t.Context(), deps)
		served.readWorkers = &duty.Work{}
		served.resultsClock = fixture.stamps.Now
		testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
		caller := newBrokerCaller(t)
		const token = "a-token-that-only-reads"
		rig.broker.Says(token, readOnlyToken(caller.jkt))
		path := "/api/v1/issues/" + issue.Key + "/results"
		settleAndQuiesce(t, rig, fixture.documents)
		before := countStoredRows(t, rig.database)
		var answers []string
		for _, server := range []struct {
			who     string
			handler http.Handler
		}{{"the baseline", baseline}, {"the request store's server", rig.handler}} {
			fixture.stamps.Advance(time.Second)
			read := readResultsTimed(t, server.who+"'s read-only read", fixture.stamps.Now(), func() *httptest.ResponseRecorder {
				response := httptest.NewRecorder()
				server.handler.ServeHTTP(response, caller.presenting(t, http.MethodGet, path, token, nil))
				return response
			})
			stands := standsAt(t, read.read, "k1", recorded.Result.ID, server.who+"'s read of a result at a head GitHub alone named", model.CommitAtBasis, false)
			if stands.Basis == nil || stands.Basis.PullRequest == nil || *stands.Basis.PullRequest != 91 {
				t.Fatalf("%s stands the result at %+v, want the head of pull request 91, which its request learned from GitHub alone", server.who, stands.Basis)
			}
			answers = append(answers, answerButReadTimes(t, server.who+"'s read-only read", read))
		}
		if after := countStoredRows(t, rig.database); after != before {
			t.Errorf("the read-only reads stored %+v, from %+v: a head learned from GitHub alone is stored nowhere", after, before)
		}
		if answers[1] != answers[0] {
			t.Errorf("the request store's server answered\n%s\nand the baseline\n%s", answers[1], answers[0])
		}
	})
	t.Run("keyword_and_meaning_search_answer_alike", func(t *testing.T) {
		ctx := t.Context()
		embedder := &fakeEmbedder{vectors: map[string][]float32{rlsMeaningQuery: defaultVector()}}
		processAllPending(t, world.raw, embedder)
		// These names hold no "drive", so its few-title path stays below the depth. They are
		// written after the embedding pass, so they reach search_items for the title cases and
		// leave the meaning lists of the other searches as they were.
		if _, err := world.raw.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			select $1 || '-' || n, $1, n, 'Orrery survey ' || n,
			       '{"kind":"user","id":"alice"}', 'U' || n
			  from generate_series(1, $2::int) n`, driveRelatedProject, contracts.SearchKindDepth+1); err != nil {
			t.Fatalf("seed more orrery names than the title depth: %v", err)
		}
		drainSearchItems(t, ctx, world.raw)
		requireTitlePath := func(q string, wantRanked bool) {
			t.Helper()
			tx, err := world.raw.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin q=%q's owner-side title count: %v", q, err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			engine, err := readSearchEngine(ctx, tx, q)
			if err != nil {
				t.Fatalf("parse q=%q for its title path: %v", q, err)
			}
			if _, err := tx.Exec(ctx, searchBM25ReadPlanSettings); err != nil {
				t.Fatalf("set q=%q's title count to the read's English configuration: %v", q, err)
			}
			var names int
			if err := tx.QueryRow(ctx, `select count(*) from (
				select from search_items n
				 where n.name <> '' and (n.name || '') OPERATOR(pg_catalog.@@) plainto_tsquery('english', $1)
				 limit $2
			) named`, store.SearchNameWords(engine.ranked), contracts.SearchKindDepth+1).Scan(&names); err != nil {
				t.Fatalf("count q=%q's matching names as the title strategy does: %v", q, err)
			}
			if wantRanked {
				if names <= contracts.SearchKindDepth {
					t.Fatalf("q=%q has %d matching names, need more than %d for the ranked-title path", q, names, contracts.SearchKindDepth)
				}
			} else if names == 0 || names > contracts.SearchKindDepth {
				t.Fatalf("q=%q has %d matching names, need 1..%d for the few-title path", q, names, contracts.SearchKindDepth)
			}
		}
		pair := newAllPublicPair(t, world, false, func(deps *Deps) { deps.Embedder = embedder })
		volatile := []volatileMember{{"took_ms", searchTook}, {"search_id", searchRecorded}}
		for _, search := range []struct {
			what, target string
			checkPath    func(string)
		}{
			{"the keyword search", "/api/v1/search?q=drive", func(q string) { requireTitlePath(q, false) }},
			{"the ranked-title keyword search", "/api/v1/search?q=orrery&keywords_only=true", func(q string) { requireTitlePath(q, true) }},
			{"the conditions-only search", "/api/v1/search?q=the+-ferry&keywords_only=true", func(q string) {
				engine, err := readSearchEngine(ctx, world.raw.Pool, q)
				if err != nil {
					t.Fatalf("parse q=%q for its conditions-only path: %v", q, err)
				}
				var nodes int
				if err := world.raw.Pool.QueryRow(ctx, `select numnode(plainto_tsquery('english', $1))`, engine.ranked).Scan(&nodes); err != nil {
					t.Fatalf("read q=%q's ranked lexeme gate: %v", q, err)
				}
				if nodes != 0 || engine.conditions == "" {
					t.Fatalf("q=%q ranks %q with %d English query nodes and conditions %q; need zero ranked nodes and nonempty conditions for the newest-items path",
						q, engine.ranked, nodes, engine.conditions)
				}
			}},
			{"the meaning search", "/api/v1/search?q=" + strings.ReplaceAll(rlsMeaningQuery, " ", "+"), nil},
		} {
			read := writer.request(t, search.target)
			if search.checkPath != nil {
				search.checkPath(read.URL.Query().Get("q"))
			}
			baseline := pair.baseline.serve(t, read)
			request := pair.request.serve(t, writer.request(t, search.target))
			var found struct {
				Results  []json.RawMessage `json:"results"`
				Degraded string            `json:"degraded"`
			}
			if err := json.Unmarshal(baseline.Body.Bytes(), &found); err != nil || baseline.Code != http.StatusOK || len(found.Results) == 0 || found.Degraded != "" {
				t.Errorf("%s: the baseline answered %d %s, which holds no result of a search that ran whole, so the comparison proves nothing",
					search.what, baseline.Code, cutBody(baseline.Body.String()))
			}
			if difference := allPublicDifference(request, baseline, volatile); difference != "" {
				t.Errorf("%s: %s", search.what, difference)
			}
		}
	})
	t.Run("live_events_and_document_socket_frames_alike", func(t *testing.T) {
		pair := newAllPublicPair(t, world, true, nil)
		head := eventHead(t, world.raw)
		issue := world.values["issue"]
		var feeds []*socketClient
		for _, s := range []*rlsServer{pair.baseline, pair.request} {
			listener := httptest.NewServer(s.handler)
			testcleanup.Add(t, listener.Close)
			client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(listener.URL, "http")+liveSocketPattern+"?web_build=dev", asUser(rlsOwner)).servedBy(world.raw).read()
			subscribeEvents(t, client, "e1", &head)
			feeds = append(feeds, client)
		}
		renameIssue(t, world.rig.handler, issue, "The drive reads every row, renamed")
		var frames [][]byte
		for _, client := range feeds {
			frame, _ := eventOfType(t, client, "e1", "issue.updated")
			encoded, err := json.Marshal(frame)
			if err != nil {
				t.Fatalf("encode the event frame: %v", err)
			}
			frames = append(frames, encoded)
		}
		if !bytes.Equal(frames[0], frames[1]) {
			t.Errorf("the live event frame differs: the request store's server sent\n%s\nand the baseline's\n%s", frames[1], frames[0])
		}
		// The room answers a sync step 1 with a run of frames, its state cut into updates that
		// each integrate on their own and a sync step 2 that ends the run (docstest's Answers),
		// so the two servers' answers must agree in every frame, not only in the first.
		spec := strings.TrimSpace(world.values["spec"])
		var answers [][][]byte
		for _, s := range []*rlsServer{pair.baseline, pair.request} {
			listener := httptest.NewServer(s.handler)
			testcleanup.Add(t, listener.Close)
			url := "ws" + strings.TrimPrefix(listener.URL, "http") + "/ws/doc/" + spec + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
			peer := docstest.Dial(t, url, asUser(rlsOwner), spec, crdt.New())
			answers = append(answers, testwait.Receive(t, "the room's answer to the peer's sync step 1", peer.Answers))
		}
		baseline, request := answers[0], answers[1]
		if len(request) != len(baseline) {
			t.Errorf("the document socket's answer to a sync step 1 differs: the request store's server sent %d frames, the baseline's %d", len(request), len(baseline))
		}
		for i := range min(len(request), len(baseline)) {
			if !bytes.Equal(request[i], baseline[i]) {
				t.Errorf("frame %d of the document socket's answer to a sync step 1 differs: the request store's server sent %d bytes, the baseline's %d", i+1, len(request[i]), len(baseline[i]))
			}
		}
	})
}

// answerCode is the code a refusal's body carries, and "" for an answer that carries none.
func answerCode(response *httptest.ResponseRecorder) (string, bool) {
	var refusal struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil {
		return "", false
	}
	return refusal.Code, refusal.Code != ""
}

// allPublicDifference says how got, the request store's answer, differs from want, the baseline's,
// and is empty when the two have one status and the same bytes, or, where the bytes differ, the
// same JSON once the members volatile lists are left out of both.
func allPublicDifference(got, want *httptest.ResponseRecorder, volatile []volatileMember) string {
	if got.Code != want.Code {
		return fmt.Sprintf("the request store answers %d %s, and the baseline %d %s", got.Code, cutBody(got.Body.String()), want.Code, cutBody(want.Body.String()))
	}
	if bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) {
		return ""
	}
	var gotBody, wantBody any
	if json.Unmarshal(got.Body.Bytes(), &gotBody) != nil || json.Unmarshal(want.Body.Bytes(), &wantBody) != nil {
		return fmt.Sprintf("the request store's body is\n%s\nand the baseline's\n%s", cutBody(got.Body.String()), cutBody(want.Body.String()))
	}
	left := make([]string, 0, len(volatile))
	for _, member := range volatile {
		dropMember(gotBody, strings.Split(member.path, "."))
		dropMember(wantBody, strings.Split(member.path, "."))
		left = append(left, member.path+" ("+member.reason+")")
	}
	differences := memberDifferences("", gotBody, wantBody, nil)
	switch {
	case len(differences) > 0:
		return fmt.Sprintf("the request store's answer, but for [%s], differs from the baseline's in %d members (the request store's value first):\n  %s",
			strings.Join(left, "; "), len(differences), strings.Join(differences, "\n  "))
	case len(volatile) == 0:
		return fmt.Sprintf("the two bodies hold the same JSON in other bytes:\n%s\nand\n%s", cutBody(got.Body.String()), cutBody(want.Body.String()))
	}
	return ""
}
