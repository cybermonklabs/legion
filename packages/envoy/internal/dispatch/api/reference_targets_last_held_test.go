package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// historyTargetsRequest can send the exact opt-in or a value that must not enable it.
func historyTargetsRequest(t *testing.T, handler http.Handler, route referenceTargetsRoute, references []string, login, history, etag string, trees bool) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.WithValue(context.Background(), countedRead{}, true)
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, route.target(references...), nil)
	request.Header.Set("X-Dispatch-User", login)
	if history != "" {
		request.Header.Set(referenceHistoryHeader, history)
	}
	if trees {
		request.Header.Set(displayTreesHeader, "1")
	}
	if etag != "" {
		request.Header.Set("If-None-Match", etag)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func historyTargets(t *testing.T, route referenceTargetsRoute, response *httptest.ResponseRecorder) []displaymodel.ReferenceTarget {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", route.path, response.Code, response.Body.String())
	}
	body := decodeBody[map[string]json.RawMessage](t, response)
	var targets []displaymodel.ReferenceTarget
	if err := json.Unmarshal(body[route.members], &targets); err != nil {
		t.Fatalf("decode %s: %v: %s", route.members, err, response.Body.String())
	}
	return targets
}

func requireReferenceHistoryVary(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	requireListVary(t, response, "reference history")
	for _, line := range response.Header().Values("Vary") {
		for _, field := range strings.Split(line, ",") {
			if strings.EqualFold(strings.TrimSpace(field), referenceHistoryHeader) {
				return
			}
		}
	}
	t.Errorf("Vary = %q, want %s", response.Header().Values("Vary"), referenceHistoryHeader)
}

func requireGoneHistoryTarget(t *testing.T, target displaymodel.ReferenceTarget, reference, lastHeld string) {
	t.Helper()
	want := displaymodel.ReferenceTarget{Ref: reference, Kind: "block", Gone: true, LastHeld: lastHeld}
	if !reflect.DeepEqual(target, want) {
		t.Errorf("target = %#v, want only %#v, with no name, text, tree or identity", target, want)
	}
}

// deletedHistorySpec leaves two versions written by an older, non-indexing build between the
// newest indexed version that held the block and the indexed version that removed it.
func deletedHistorySpec(t *testing.T, handler http.Handler, database *store.Store) (model.Issue, string, int) {
	t.Helper()
	createReferenceAPIProject(t, handler, "HIST")
	issue, reference := createShipItSpec(t, handler, "HIST")
	held := editSpec(t, handler, issue.Key, []map[string]any{{"op": "replace", "find": "Ship it.", "with": "Ship it now."}})
	seedExec(t, database, "two versions written without a block index", `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select recorded.artifact_id, skipped.number, recorded.markdown, recorded.authors from artifact_versions recorded
		cross join generate_series($2::int + 1, $2::int + 2) skipped(number)
		where recorded.artifact_id = $1::uuid and recorded.number = $2
	`, issue.PrimaryArtifactID, held.Number)
	removed := editSpec(t, handler, issue.Key, []map[string]any{{"op": "delete", "block": "ship_it"}})
	if removed.Number != held.Number+3 {
		t.Fatalf("removal is version %d, want %d after the two unindexed versions", removed.Number, held.Number+3)
	}
	requireIndexedAt(t, database, issue.PrimaryArtifactID, removed.Number)
	return issue, reference, held.Number
}

func TestALastHeldLinkNamesTheNewestIndexedVersionThatHeldTheNode(t *testing.T) {
	t.Parallel()
	handler, database := blockIndexHandler(t)
	issue, reference, held := deletedHistorySpec(t, handler, database)
	for _, route := range referenceTargetsRoutes {
		for _, pin := range []string{"", "@v1"} {
			written := reference + pin
			response := historyTargetsRequest(t, handler, route, []string{written}, "alice", "1", "", true)
			targets := historyTargets(t, route, response)
			if len(targets) != 1 {
				t.Fatalf("%s answered %d targets, want one", route.path, len(targets))
			}
			requireGoneHistoryTarget(t, targets[0], written, reference+"@v"+strconv.Itoa(held))
			requireReferenceHistoryVary(t, response)
		}
	}
	// An indexed version below the removal is not enough: it must actually hold the block.
	seedExec(t, database, "an earlier indexed removal", `
		update document_block_texts set text = null where artifact_id = $1 and block_id = 'ship_it' and version = $2
	`, issue.PrimaryArtifactID, held)
	for _, route := range referenceTargetsRoutes {
		response := historyTargetsRequest(t, handler, route, []string{reference}, "alice", "1", "", false)
		requireGoneHistoryTarget(t, historyTargets(t, route, response)[0], reference, reference+"@v1")
	}
}

func TestALastHeldLinkIsGivenOnlyToAReaderWhoMayReadThatVersion(t *testing.T) {
	t.Parallel()
	t.Run("project access", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
		key := rig.issue(t, privateTestProject, "A document with private history", map[string]any{"spec": shipIt("Secret historical words.") + "\n\nA public tail."})
		reference := refs.BlockRef("dispatch://"+key+"/spec", "ship_it")
		removed := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts/spec/edits", map[string]any{
			"ops": []map[string]any{{"op": "delete", "block": "ship_it"}}, "summary": "remove block",
		})
		if removed.Code != http.StatusOK {
			t.Fatalf("delete block: status=%d body=%s", removed.Code, removed.Body.String())
		}
		rig.makePrivate(t)
		for _, route := range referenceTargetsRoutes {
			read := func(token, etag string) *httptest.ResponseRecorder {
				request := rig.caller.presenting(t, http.MethodGet, route.target(reference), token, nil)
				request.Header.Set(referenceHistoryHeader, "1")
				request.Header.Set(displayTreesHeader, "1")
				if etag != "" {
					request.Header.Set("If-None-Match", etag)
				}
				return rig.serve(request)
			}
			authorized := read(namingToken, "")
			targets := historyTargets(t, route, authorized)
			if len(targets) != 1 {
				t.Fatalf("authorized %s answered %d targets", route.path, len(targets))
			}
			requireGoneHistoryTarget(t, targets[0], reference, reference+"@v1")
			hidden := read(scopedToken, authorized.Header().Get("ETag"))
			targets = historyTargets(t, route, hidden)
			requireGoneHistoryTarget(t, targets[0], reference, "")
			if strings.Contains(hidden.Body.String(), "last_held") || strings.Contains(hidden.Body.String(), "Secret historical words") {
				t.Errorf("a reader outside the project was given history: %s", hidden.Body.String())
			}
			if hidden.Header().Get("ETag") == authorized.Header().Get("ETag") {
				t.Error("authorized and hidden history share an ETag")
			}
			for _, path := range []string{"/api/v1/references", "/api/v2/references"} {
				for _, suffix := range []string{"", "@v1"} {
					request := rig.caller.presenting(t, http.MethodGet, path+"?to="+url.QueryEscape(reference+suffix), scopedToken, nil)
					request.Header.Set(referenceHistoryHeader, "1")
					if response := rig.serve(request); response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), "Secret historical words") {
						t.Errorf("unreadable navigation at %s: status=%d body=%s", path, response.Code, response.Body.String())
					}
				}
			}
		}
	})
	t.Run("author reserved block", func(t *testing.T) {
		t.Parallel()
		handler, database := blockIndexHandler(t)
		createReferenceAPIProject(t, handler, "HIDE")
		issue := createSpecIssue(t, handler, "HIDE", "A public tail.\n")
		reference := refs.BlockRef("dispatch://"+issue.Key+"/spec", "ship_it")
		before := make(map[string]*httptest.ResponseRecorder)
		for _, route := range referenceTargetsRoutes {
			before[route.path] = historyTargetsRequest(t, handler, route, []string{reference}, "bob", "1", "", true)
		}
		held := editSpec(t, handler, issue.Key, []map[string]any{{"op": "insert", "after": "end", "markdown": shipIt("Author reserved historical words.")}})
		editSpec(t, handler, issue.Key, []map[string]any{{"op": "delete", "block": "ship_it"}})
		ctx := context.Background()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := graphseedtest.SeedAuthorOnly(ctx, tx, graphstore.Node{
			Kind: "block", ID: issue.Key + "/spec#ship_it", Supertag: "block", State: graphstore.StateGone,
			MadeAt: time.Now(), MadeBy: model.Actor{Kind: "user", ID: "alice", Proven: true}, SourceEvent: graphstore.NoEvent,
		}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		for _, route := range referenceTargetsRoutes {
			authorized := historyTargetsRequest(t, handler, route, []string{reference}, "alice", "1", "", true)
			requireGoneHistoryTarget(t, historyTargets(t, route, authorized)[0], reference, reference+"@v"+strconv.Itoa(held.Number))
			hidden := historyTargetsRequest(t, handler, route, []string{reference}, "bob", "1", authorized.Header().Get("ETag"), true)
			requireGoneHistoryTarget(t, historyTargets(t, route, hidden)[0], reference, "")
			if !bytes.Equal(hidden.Body.Bytes(), before[route.path].Body.Bytes()) {
				t.Errorf("hidden block differs from the same address before it existed:\n%s\n%s", hidden.Body.String(), before[route.path].Body.String())
			}
			if strings.Contains(hidden.Body.String(), "last_held") {
				t.Errorf("hidden block carries last_held: %s", hidden.Body.String())
			}
			unchanged := historyTargetsRequest(t, handler, route, []string{reference}, "bob", "1", hidden.Header().Get("ETag"), true)
			requireNotModified(t, unchanged, hidden.Header().Get("ETag"), "hidden history read again")
			requireReferenceHistoryVary(t, unchanged)
		}
	})
}

func TestReferenceHistoryUsesTheCredentialOfTheEffectiveReader(t *testing.T) {
	t.Parallel()
	handler, database := blockIndexHandler(t)
	issue, reference, held := deletedHistorySpec(t, handler, database)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := graphseedtest.SeedAuthorOnly(ctx, tx, graphstore.Node{
		Kind: "block", ID: issue.Key + "/spec#ship_it", Supertag: "block", State: graphstore.StateGone,
		MadeAt: time.Now(), MadeBy: model.Actor{Kind: "user", ID: "alice", Proven: true}, SourceEvent: graphstore.NoEvent,
	}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	pinned := reference + "@v" + strconv.Itoa(held)
	for _, reader := range []struct {
		name, login string
		actor       model.Actor
		readable    bool
	}{
		{"the selected author instead of the browser reader", "bob",
			model.Actor{Kind: "user", ID: "alice", Credential: personCredential, Proven: true}, true},
		{"the selected session of the author", "bob",
			model.Actor{Kind: "session", ID: "history-author", Owner: new("alice"), Proven: true,
				Credential: &model.Credential{Session: "history-author", Projects: []string{"HIST"}}}, true},
		{"a selected reader instead of the browser author", "alice",
			model.Actor{Kind: "user", ID: "bob", Credential: personCredential, Proven: true}, false},
		{"a selected session of nobody", "alice",
			model.Actor{Kind: "session", ID: "history-reader", Proven: true,
				Credential: &model.Credential{Session: "history-reader", Projects: []string{"HIST"}}}, false},
		{"the selected shared credential", "alice", model.Actor{Credential: scopelessCredential}, false},
	} {
		t.Run(reader.name, func(t *testing.T) {
			read := func(target, etag string) *httptest.ResponseRecorder {
				t.Helper()
				request := httptest.NewRequest(http.MethodGet, target, nil)
				request.Header.Set("X-Dispatch-User", reader.login)
				request.Header.Set(referenceHistoryHeader, "1")
				request.Header.Set(displayTreesHeader, "1")
				if etag != "" {
					request.Header.Set("If-None-Match", etag)
				}
				selected := resolvedCaller{actor: reader.actor, human: reader.actor.Kind == "user"}
				request = request.WithContext(context.WithValue(request.Context(), resolvedCallerKey{}, selected))
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				return response
			}
			for _, route := range referenceTargetsRoutes {
				response := read(route.target(reference), "")
				targets := historyTargets(t, route, response)
				if len(targets) != 1 {
					t.Fatalf("%s answered %d targets, want one", route.path, len(targets))
				}
				lastHeld := ""
				if reader.readable {
					lastHeld = pinned
				}
				requireGoneHistoryTarget(t, targets[0], reference, lastHeld)
				tag := listETagOf(t, response, route.path)
				unchanged := read(route.target(reference), tag)
				requireNotModified(t, unchanged, tag, route.path+" selected reader")
				requireReferenceHistoryVary(t, unchanged)
			}
			for _, path := range []string{"/api/v1/references", "/api/v2/references"} {
				for _, address := range []string{reference, pinned} {
					response := read(path+"?to="+url.QueryEscape(address), "")
					if !reader.readable {
						if response.Code != http.StatusNotFound || strings.Contains(response.Body.String(), "Ship it") {
							t.Errorf("%s at %s: status=%d body=%s, want 404 without the author's text", path, address, response.Code, response.Body.String())
						}
						continue
					}
					if response.Code != http.StatusOK {
						t.Fatalf("%s at %s: status=%d body=%s", path, address, response.Code, response.Body.String())
					}
					node := decodeBody[model.GraphReferences](t, response).Node
					if node.Pin == nil || node.Pin.Ref != pinned || node.Pin.Version != held || node.Pin.Text != shipIt("Ship it now.") || node.Pin.State != "removed" {
						t.Errorf("%s at %s: pin=%#v, want the selected author's version %d", path, address, node.Pin, held)
					}
				}
			}
		})
	}
}

func TestAnAddressOfADeletedNodeOpensTheVersionThatLastHeldIt(t *testing.T) {
	t.Parallel()
	handler, database := blockIndexHandler(t)
	_, reference, held := deletedHistorySpec(t, handler, database)
	for _, path := range []string{"/api/v1/references", "/api/v2/references"} {
		for _, pinned := range []bool{false, true} {
			address := reference
			if pinned {
				address += "@v" + strconv.Itoa(held)
			}
			request := httptest.NewRequest(http.MethodGet, path+"?to="+url.QueryEscape(address), nil)
			if !pinned {
				request.Header.Set(referenceHistoryHeader, "1")
			}
			request.Header.Set("X-Dispatch-User", "alice")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("open %s at %s: status=%d body=%s", address, path, response.Code, response.Body.String())
			}
			node := decodeBody[model.GraphReferences](t, response).Node
			if node.Pin == nil || node.Pin.Version != held || node.Pin.Ref != reference+"@v"+strconv.Itoa(held) || node.Pin.Text != shipIt("Ship it now.") || node.Pin.State != "removed" {
				t.Errorf("open %s: pin=%#v, want the last indexed version %d's text", address, node.Pin, held)
			}
			if node.ParentVersion == nil || *node.ParentVersion != held {
				t.Errorf("open %s: parent version=%v, want %d", address, node.ParentVersion, held)
			}
		}
	}
	documentRef, _, _ := strings.Cut(reference, "#")
	requireReferenceNotFound(t, handler, url.Values{"to": {reference}}, `no block "ship_it" in `+documentRef)
}

func TestANodeWithNoReadableHistoryAnswersGoneWithNoLink(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{"indexed versions", "recorded text", "version row"} {
		t.Run(missing, func(t *testing.T) {
			t.Parallel()
			handler, database := blockIndexHandler(t)
			createReferenceAPIProject(t, handler, "NONE")
			issue, reference := createShipItSpec(t, handler, "NONE")
			editSpec(t, handler, issue.Key, []map[string]any{{"op": "delete", "block": "ship_it"}})
			switch missing {
			case "indexed versions":
				seedExec(t, database, "no readable indexed version", `delete from document_indexed_versions where artifact_id = $1`, issue.PrimaryArtifactID)
			case "recorded text":
				seedExec(t, database, "no recorded block text", `delete from document_block_texts where artifact_id = $1 and block_id = 'ship_it' and text is not null`, issue.PrimaryArtifactID)
			case "version row":
				seedExec(t, database, "no version below the removal", `delete from artifact_versions where artifact_id = $1 and number = 1`, issue.PrimaryArtifactID)
			}
			for _, route := range referenceTargetsRoutes {
				response := historyTargetsRequest(t, handler, route, []string{reference}, "alice", "1", "", true)
				requireGoneHistoryTarget(t, historyTargets(t, route, response)[0], reference, "")
				if strings.Contains(response.Body.String(), "last_held") {
					t.Errorf("%s without %s gives a link: %s", route.path, missing, response.Body.String())
				}
			}
		})
	}
}

func TestReferenceHistoryUsesCanonicalIssueAndProjectDocumentAddresses(t *testing.T) {
	t.Parallel()
	handler, _ := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "ADDR")
	issue := createReferenceAPIIssue(t, handler, "ADDR")
	issueDocument := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", shipIt("An issue note.")+"\n\nA tail.")
	projectDocument := createProjectDocument(t, handler, "ADDR", "guide.md", shipIt("A project note.")+"\n\nA tail.")
	for _, document := range []struct{ path, reference string }{
		{"/api/v1/issues/" + issue.Key + "/artifacts/" + issueDocument.Artifact.Slug, "dispatch://" + issue.Key + "/artifact/" + issueDocument.Artifact.Slug},
		{"/api/v1/projects/ADDR/artifacts/" + projectDocument.Slug, "dispatch://ADDR/artifact/" + projectDocument.Slug},
	} {
		removed := dispatchRequest(t, handler, http.MethodPost, document.path+"/edits", map[string]any{
			"ops": []map[string]any{{"op": "delete", "block": "ship_it"}}, "summary": "remove note",
		}, "alice")
		if removed.Code != http.StatusOK {
			t.Fatalf("delete from %s: status=%d body=%s", document.path, removed.Code, removed.Body.String())
		}
		reference := refs.BlockRef(document.reference, "ship_it")
		for _, route := range referenceTargetsRoutes {
			response := historyTargetsRequest(t, handler, route, []string{reference}, "alice", "1", "", false)
			requireGoneHistoryTarget(t, historyTargets(t, route, response)[0], reference, reference+"@v1")
		}
		opened := dispatchRequest(t, handler, http.MethodGet, "/api/v1/references?to="+url.QueryEscape(reference+"@v1"), nil, "alice")
		if opened.Code != http.StatusOK || decodeBody[model.GraphReferences](t, opened).Node.Pin == nil {
			t.Errorf("canonical address %s does not open its version: status=%d body=%s", reference+"@v1", opened.Code, opened.Body.String())
		}
	}
}

func TestDefaultReferenceTargetsReadNoHistoryAndKeepTheirBytes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &roundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	handler, _, _ := newTestServer(t, testServerOptions{store: traced, identity: headerIdentity(database), settle: time.Hour})
	createReferenceAPIProject(t, handler, "OLD")
	issue, reference := createShipItSpec(t, handler, "OLD")
	editSpec(t, handler, issue.Key, []map[string]any{{"op": "delete", "block": "ship_it"}})
	for _, route := range referenceTargetsRoutes {
		var first *httptest.ResponseRecorder
		var count int
		for _, header := range []string{"", "0", "true", " 1", "1 ", "1, 1"} {
			counter.take()
			response := historyTargetsRequest(t, handler, route, []string{reference}, "alice", header, "", false)
			statements := counter.take()
			requireGoneHistoryTarget(t, historyTargets(t, route, response)[0], reference, "")
			if first == nil {
				first, count = response, len(statements)
			}
			if !bytes.Equal(first.Body.Bytes(), response.Body.Bytes()) || first.Header().Get("ETag") != response.Header().Get("ETag") || count != len(statements) {
				t.Errorf("%s: non-opt-in %q changes bytes, ETag or query count: %s (%d queries, want %d)", route.path, header, response.Body.String(), len(statements), count)
			}
			for _, statement := range statements {
				if strings.Contains(statement, "history_document") || strings.Contains(statement, "held_text") {
					t.Errorf("default %s reads history: %s", route.path, statement)
				}
			}
			requireReferenceHistoryVary(t, response)
		}
		want := `{"ref":` + strconv.Quote(reference) + `,"kind":"block","name":"","gone":true}`
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(first.Body.Bytes(), &fields); err != nil || string(fields[route.members]) != "["+want+"]" {
			t.Errorf("default %s changes the deployed target bytes: %s", route.path, first.Body.String())
		}
	}
}

func TestReferenceHistoryTagsBindTheOptInReaderAndAuthorizedLink(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice", Proven: true}
	bob := model.Actor{Kind: "user", ID: "bob", Proven: true}
	targets := []displaymodel.ReferenceTarget{{Ref: "dispatch://CORE-1/spec#b-held", Kind: "block", Gone: true}}
	legacy := sha256.New()
	hashReferenceTargets(legacy, targets)
	if got, want := referenceTargetsETag(targets, false, alice), `"`+hex.EncodeToString(legacy.Sum(nil))+`"`; got != want {
		t.Errorf("default ETag=%s, want deployed ETag=%s", got, want)
	}
	tag := referenceTargetsETag(targets, true, alice)
	if tag == referenceTargetsETag(targets, false, alice) || tag == referenceTargetsETag(targets, true, bob) {
		t.Error("opt-in history shares an ETag with the default or another reader")
	}
	targets[0].LastHeld = targets[0].Ref + "@v2"
	if tag == referenceTargetsETag(targets, true, alice) {
		t.Error("adding an authorized history link does not change the ETag")
	}
}
