package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type eventWriterProof struct {
	source, eventType string
	id                int64
}

func (f *eventsFixture) observeWriter(t *testing.T, source string, want []string, write func()) []model.Event {
	t.Helper()
	after := eventsScalar[int64](t, f.database, "the cursor before "+source, `select coalesce(max(id), 0) from events`)
	write()
	rows, err := f.database.Pool.Query(t.Context(), `select id, type, payload from events where id > $1 order by id`, after)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]int{}
	var written []model.Event
	for rows.Next() {
		var event model.Event
		var payload []byte
		if err := rows.Scan(&event.ID, &event.Type, &payload); err != nil {
			t.Fatal(err)
		}
		event.Payload = json.RawMessage(payload)
		seen[event.Type]++
		written = append(written, event)
		f.writerProofs = append(f.writerProofs, eventWriterProof{source: source, eventType: event.Type, id: event.ID})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, eventType := range want {
		if seen[eventType] == 0 {
			t.Errorf("the actual %s writer produced no %s event; observed %v", source, eventType, seen)
		}
	}
	t.Logf("events producer: source=%q cursor=%d counts=%v", source, after, seen)
	return written
}

func (f *eventsFixture) observeNamedVersion(t *testing.T, source, artifact string, write func()) {
	t.Helper()
	written := f.observeWriter(t, source, []string{"artifact.version"}, write)
	matched := 0
	for _, event := range written {
		if event.Type != "artifact.version" {
			continue
		}
		payload := decodeEventsPayload(t, source, event.Payload.(json.RawMessage))
		if payload["artifact_id"] != artifact {
			continue
		}
		parts := versionPartsOf(t, eventsPayload{source: source, payload: payload})
		if !parts.version.Named {
			t.Errorf("%s wrote an unnamed version; the named-producer case was not exercised", source)
		}
		if _, present := payload["diff"]; present {
			t.Errorf("%s stored a diff in its actual named version event %d", source, event.ID)
		}
		matched++
		for _, prefix := range []string{"/api/v1/artifacts/", "/api/v2/artifacts/"} {
			f.producerReads = append(f.producerReads, prefix+artifact+"/versions/"+strconv.Itoa(parts.version.Number))
		}
	}
	if matched == 0 {
		t.Errorf("%s appended no named artifact.version for %s", source, artifact)
	}
}

func (f *eventsFixture) writeNamedProducerCases(t *testing.T, handler http.Handler, served *server) {
	t.Helper()
	path := "/api/v1/issues/" + eventsIssue + "/artifacts"
	for _, version := range []string{"v1", "v2"} {
		document := createIssueDocument(t, handler, eventsIssue, "named-"+version+"-producer.md", "A producer's original passage.")
		f.observeNamedVersion(t, "nameVersion/"+version, document.ID, func() {
			response := sessionRequest(t, handler, http.MethodPost, "/api/"+version+"/artifacts/"+document.ID+"/versions",
				map[string]any{"summary": "A standalone named producer", "actor": sessionActor()})
			if response.Code != http.StatusCreated {
				t.Fatalf("name the version through %s: status=%d body=%s", version, response.Code, response.Body.String())
			}
		})
		f.observeNamedVersion(t, "applyEdits/"+version, document.ID, func() {
			response := sessionRequest(t, handler, http.MethodPost, "/api/"+version+"/artifacts/"+document.ID+"/edits", map[string]any{
				"ops":     []map[string]string{{"op": "replace", "find": "original", "with": "revised"}},
				"summary": "A named edit producer", "actor": sessionActor(),
			})
			if response.Code != http.StatusOK {
				t.Fatalf("edit the named version through %s: status=%d body=%s", version, response.Code, response.Body.String())
			}
		})
		f.observeNamedVersion(t, "storeArtifact/document/"+version, document.ID, func() {
			response := dispatchRequest(t, handler, http.MethodPost, "/api/"+version+"/issues/"+eventsIssue+"/artifacts", map[string]any{
				"name": document.Name, "content": "A replacement from the real upload producer.\n", "summary": "A named replacement",
				"precondition": uploadBaseNamed(t, handler, path, document.Name),
			}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("upload the named replacement through %s: status=%d body=%s", version, response.Code, response.Body.String())
			}
		})
	}
	for _, kind := range []string{"file", "image"} {
		name, contentType, first, second := "named-producer.bin", "application/octet-stream", []byte("first file bytes"), []byte("second file bytes")
		if kind == "image" {
			name, contentType, first, second = "named-producer.png", "image/png", pngBytes("first"), pngBytes("second")
		}
		created := multipartRequest(t, handler, path, map[string]string{"name": name}, name, contentType, first, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the %s upload: status=%d body=%s", kind, created.Code, created.Body.String())
		}
		artifact := decodeBody[artifactUploadResponse](t, created).Artifact
		f.observeNamedVersion(t, "storeArtifact/"+kind, artifact.ID, func() {
			response := multipartRequest(t, handler, path, map[string]string{"name": name, "summary": "A named binary replacement"}, name, contentType, second, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("replace the named %s upload: status=%d body=%s", kind, response.Code, response.Body.String())
			}
		})
	}
	for _, version := range []string{"v1", "v2"} {
		document := createIssueDocument(t, handler, eventsIssue, "accepted-"+version+"-producer.md", "The original suggested passage.")
		comment := createThreadComment(t, handler, eventsIssue, map[string]any{
			"body":       "eventwriterquartz accepts the named producer.",
			"anchor":     map[string]string{"artifact": document.ID, "quote": "original"},
			"suggestion": map[string]string{"replace_with": "accepted"},
		}, "alice")
		f.observeNamedVersion(t, "suggestionAccept/"+version, document.ID, func() {
			method, target, body := http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}
			if version == "v2" {
				method, target, body = http.MethodPut, "/api/v2/comments/"+comment.ID+"/state", map[string]any{"state": "accepted"}
			}
			response := dispatchRequest(t, handler, method, target, body, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("accept through %s: status=%d body=%s", version, response.Code, response.Body.String())
			}
		})
	}
	documents := served.deps.Docs.(*docs.Service)
	settling := createIssueDocument(t, handler, eventsIssue, "settlement-producer.md", "Before the browser producer.")
	f.observeWriter(t, "settlement/commitVersion", []string{"artifact.version"}, func() {
		writeBrowserDocument(t, documents, settling.ID, "After the actual browser producer.\n")
		settleEventsFixture(t, f.database, served)
	})
	for _, kind := range []string{"ask", "comment"} {
		document := createIssueDocument(t, handler, eventsIssue, kind+"-snapshot-producer.md", "Before the anchor producer.")
		f.observeWriter(t, kind+"/anchorSnapshot", []string{"artifact.version"}, func() {
			writeBrowserDocument(t, documents, document.ID, "An unversioned anchor producer passage.\n")
			input := map[string]any{"anchor": map[string]string{"artifact": document.ID, "quote": "anchor producer"}}
			if kind == "ask" {
				input["question"] = "Which producer answers?"
			} else {
				input["body"] = "The real anchor producer records this."
			}
			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+eventsIssue+"/"+kind+"s", input, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("write the %s anchor snapshot: status=%d body=%s", kind, response.Code, response.Body.String())
			}
		})
	}
}

func (f *eventsFixture) addProducerReadAnswers(t *testing.T, handler http.Handler, snapshot oldEvents, reads map[string][]eventsAnswer) {
	t.Helper()
	for _, target := range f.producerReads {
		at := target
		if strings.HasPrefix(target, "/api/v1/issues/") {
			at = withAsOf(t, target, snapshot.cut)
		}
		response := dispatchRequest(t, handler, http.MethodGet, at, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read a real producer's resource %s: status=%d body=%.600s", at, response.Code, response.Body.String())
		}
		reads["producer resource "+at] = []eventsAnswer{{key: response.Header().Get("Content-Type"), bytes: response.Body.Bytes()}}
	}
}

func (f *eventsFixture) requireProducerReadIDs(t *testing.T, reads map[string][]eventsAnswer) {
	t.Helper()
	for _, target := range []string{"GET /api/v1/events/log", "GET /api/v2/events", "GET /api/v1/events/log at the cut", "the live feed's replay from a cursor"} {
		seen := map[string]bool{}
		for _, answer := range reads[target] {
			seen[answer.key] = true
		}
		for _, proof := range f.writerProofs {
			if !seen[fmt.Sprintf("event %d", proof.id)] {
				t.Errorf("%s omitted real %s %s event %d", target, proof.source, proof.eventType, proof.id)
			}
		}
	}
}

func TestEveryNamedArtifactVersionProducerWritesReadableDiffFreeEvents(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{settle: time.Hour, browserPeers: true})
	fixture := &eventsFixture{database: database, broker: served.deps.Events}
	fixture.world = makeEventsWorld(t, handler, 2)
	fixture.writeNamedProducerCases(t, handler, served)
	settleEventsFixture(t, database, served)
	cut := databaseCut(t, database)
	awaitDatabasePast(t, database, cut.Time())
	through := eventsScalar[int64](t, database, "the real producer event cursor", `select max(id) from events`)
	snapshot := oldEvents{through: through, cut: cut, windows: eventReplayWindows(t, database, through)}
	before := readOldEvents(t, handler, served, database, fixture.world, snapshot)
	fixture.addProducerReadAnswers(t, handler, snapshot, before)
	fixture.requireProducerReadIDs(t, before)
	restored := storetest.Restore(t, database)
	restoredHandler, _, _, restoredServed := newRegisteredTestServer(t, testServerOptions{store: restored, settle: time.Hour, browserPeers: true})
	after := readOldEvents(t, restoredHandler, restoredServed, restored, fixture.world, snapshot)
	fixture.addProducerReadAnswers(t, restoredHandler, snapshot, after)
	fixture.requireProducerReadIDs(t, after)
	requireSameReads(t, "real named producer events after full restore", before, after)
}
