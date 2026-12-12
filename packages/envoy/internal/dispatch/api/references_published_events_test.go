package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestOwnerEventListingsLeaveOutReferencesPublished(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "TEST", "Ownerless publication", "A spec")
	document := uploadDocument(t, handler, "/api/v1/projects/TEST", "publication.md", "A document.").Artifact
	var published int64
	if err := database.Pool.QueryRow(t.Context(), `
		insert into events (seq, type, actor, payload, notify)
		values (0, 'references.published', '{"kind":"system","id":"block-index"}',
		        jsonb_build_object('artifact_id', $1::text, 'version', 1, 'version_event_id', null), false)
		returning id
	`, document.ID).Scan(&published); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"v1", "v2"} {
		for _, owner := range []string{"issues/" + issue.Key, "artifacts/" + document.ID} {
			path := "/api/" + version + "/" + owner + "/events"
			response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", path, response.Code, response.Body.String())
			}
			var listed []model.Event
			if version == "v1" {
				listed = decodeBody[[]model.Event](t, response)
			} else {
				listed = decodeBody[struct {
					Items []model.Event `json:"items"`
				}](t, response).Items
			}
			if len(listed) == 0 {
				t.Fatalf("%s listed no owner events; the exclusion has no control", path)
			}
			for _, event := range listed {
				if event.ID == published || event.Type == "references.published" {
					t.Fatalf("%s listed ownerless publication %+v", path, event)
				}
			}
		}
	}
}

// A publication has no event owner, but its payload names a document. Both global logs and
// live/replayed frames follow that document's rule, including a limited member's group access.
// With every project public and no limited member, the logs are byte-identical to an owner read.
func TestReferencesPublishedFollowsItsDocumentsSightInLogsAndFrames(t *testing.T) {
	t.Parallel()
	for _, public := range []bool{true, false} {
		t.Run(fmt.Sprintf("all_public=%t", public), func(t *testing.T) {
			t.Parallel()
			w := newSocketWorld(t, socketWorldOptions{public: public})
			logins := []string{rlsMember, rlsOwner}
			if !public {
				logins = append(logins, rlsGrouped)
			}
			clients := map[string]*socketClient{}
			for _, login := range logins {
				clients[login] = w.dial(t, login)
				subscribeEvents(t, clients[login], "publications", nil)
			}
			after := eventHead(t, w.database)
			publications := map[int64]string{}
			for _, project := range []string{rlsHush, rlsVeil, rlsList, rlsOpen} {
				document, held := w.spec[project]
				if !held {
					continue
				}
				tx, err := w.database.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				event, err := w.deps.Events.Append(t.Context(), tx, model.Event{
					Type: "references.published", Actor: model.Actor{Kind: "system", ID: "block-index"},
					Payload: model.ReferencesPublishedEventPayload{ArtifactID: document, Version: 1},
				})
				if err != nil {
					_ = tx.Rollback(t.Context())
					t.Fatal(err)
				}
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				w.deps.Events.Publish(event)
				if event.IssueKey != nil || event.ArtifactID != nil || event.ProjectKey != nil || event.Notify || event.Seq != 0 {
					t.Fatalf("publication gained an owner or activity: %+v", event)
				}
				publications[event.ID] = project
			}
			var baseline *rlsServer
			if public {
				baseline = newRLSServer(t, w.database, rlsServerConfig{asOwner: true})
			}
			for _, login := range logins {
				visible := []string{rlsOpen, rlsList}
				markerProject := rlsOpen
				if !public {
					switch login {
					case rlsOwner:
						visible = []string{rlsOpen, rlsList, rlsHush, rlsVeil}
					case rlsGrouped:
						visible, markerProject = []string{rlsHush}, rlsHush
					}
				}
				var want []int64
				for id, project := range publications {
					if slices.Contains(visible, project) {
						want = append(want, id)
					}
				}
				slices.Sort(want)
				marker := w.retitle(t, markerProject, "Publication sight marker for "+login)
				requirePublications := func(where string, rows []socketEvent) {
					t.Helper()
					var got []int64
					for _, event := range rows {
						if event.Type != "references.published" {
							continue
						}
						got = append(got, event.ID)
						var payload model.ReferencesPublishedEventPayload
						if err := json.Unmarshal(event.Payload, &payload); err != nil {
							t.Fatal(err)
						}
						project, held := publications[event.ID]
						if !held || payload.ArtifactID != w.spec[project] || payload.Version != 1 ||
							event.IssueKey != nil || event.ArtifactID != nil || event.Project != "" {
							t.Errorf("%s: changed publication %+v, payload %+v", where, event, payload)
						}
					}
					if !slices.Equal(got, want) {
						t.Errorf("%s: publication ids %v, want %v", where, got, want)
					}
				}
				live := feedUntil(t, clients[login], "publications", marker)
				if live.ended != nil {
					t.Fatalf("%s's live feed ended before its marker: %+v", login, live.ended)
				}
				requirePublications(login+"'s live frames", live.events)
				replayed := w.dial(t, login)
				subscribeEvents(t, replayed, "replay", &after)
				replay := feedUntil(t, replayed, "replay", marker)
				if replay.ended != nil {
					t.Fatalf("%s's replay ended before its marker: %+v", login, replay.ended)
				}
				requirePublications(login+"'s replayed frames", replay.events)
				for _, version := range []string{"v1", "v2"} {
					path := "/api/v1/events/log?after=" + strconv.FormatInt(after, 10)
					if version == "v2" {
						path = "/api/v2/events?after=" + strconv.FormatInt(after, 10)
					}
					response := w.asOK(t, login, http.MethodGet, path, nil, http.StatusOK)
					var rows []socketEvent
					if version == "v1" {
						rows = decodeBody[[]socketEvent](t, response)
					} else {
						rows = decodeBody[page[socketEvent]](t, response).Items
					}
					requirePublications(login+"'s "+version+" global log", rows)
					if baseline != nil {
						main := baseline.asOK(t, login, http.MethodGet, path, nil, http.StatusOK)
						if response.Body.String() != main.Body.String() {
							t.Errorf("%s's all-public %s log differs from the owner baseline:\n%s\n%s", login, version, response.Body.String(), main.Body.String())
						}
					}
				}
			}
		})
	}
}
