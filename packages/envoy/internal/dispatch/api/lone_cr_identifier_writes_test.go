package api

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// loneCRForms puts a lone CR inside, before and after value. The boundary forms exercise checks
// before an existing trim removes the CR; the interior form keeps it in the stored identifier.
func loneCRForms(value string) []string {
	middle := len(value) / 2
	return []string{value[:middle] + "\r" + value[middle:], "\r" + value, value + "\r"}
}

func lineEndingForms(value string) []string {
	middle := len(value) / 2
	return []string{value[:middle] + "\n" + value[middle:], value[:middle] + "\r\n" + value[middle:]}
}

func identifierForms(value string) []string {
	return append(append(loneCRForms(value), value), lineEndingForms(value)...)
}

// storedText is the one SQL reader for a single text value in these write tests.
func storedText(t *testing.T, database *store.Store, what, query string, args ...any) string {
	t.Helper()
	var text string
	if err := database.Pool.QueryRow(t.Context(), query, args...).Scan(&text); err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	return text
}

// identifierWarnings captures the process-wide default logger. Its tests must stay serial.
func identifierWarnings(t *testing.T) *logtest.Buffer {
	t.Helper()
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	return &logs
}

func identifierWarningLines(t *testing.T, text string) []map[string]any {
	t.Helper()
	var found []map[string]any
	for _, line := range logtest.JSONLines(t, text) {
		if line["msg"] == "dispatch: a write's identifier holds a lone carriage return (a CR that no line feed follows); a later release refuses it, so remove the lone CR" {
			found = append(found, line)
		}
	}
	return found
}

// eachIdentifierCaller gives every request a caller of its own, including the LF and CR LF
// controls: absence of their warning cannot be caused by the per-caller limit.
func eachIdentifierCaller(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("User-Agent", "identifier-warning/"+uuid.NewString())
		handler.ServeHTTP(w, r)
	})
}

// identifierWrite checks only the newly written warning lines, not access or background logs.
// It uses literals rather than new runtime symbols so the tests also compile against main.
func identifierWrite(t *testing.T, logs *logtest.Buffer, route, field, sent string, send func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	mark := logs.Len()
	response := send()
	lines := identifierWarningLines(t, logs.String()[mark:])
	want := 0
	if strings.Contains(strings.ReplaceAll(sent, "\r\n", ""), "\r") {
		want = 1
	}
	if len(lines) != want {
		t.Fatalf("%s %s sent %q: %d new warning lines, want %d: %v", route, field, sent, len(lines), want, lines)
	}
	if want == 1 {
		line := lines[0]
		if line["level"] != "WARN" || line["route"] != route || line["field"] != field {
			t.Errorf("warning = %v, want WARN, route %q, field %q", line, route, field)
		}
		encoded, err := json.Marshal(line)
		if err != nil {
			t.Fatal(err)
		}
		quoted, err := json.Marshal(sent)
		if err != nil {
			t.Fatal(err)
		}
		for _, value := range []string{sent, fmt.Sprintf("%q", sent), string(quoted), `\r`} {
			if strings.Contains(string(encoded), value) {
				t.Errorf("warning holds the value or an escaped spelling %q: %s", value, encoded)
			}
		}
		for _, key := range []string{"address", "user_agent", "path", "value"} {
			if _, held := line[key]; held {
				t.Errorf("warning holds caller-written %s: %s", key, encoded)
			}
		}
	}
	return response
}

// Labels keep their trim and case-folded keys. URLs keep their stored bytes, but the existing URL
// parser still refuses an interior CR. A fix_check keeps its exact bytes and set-once rule.
//
//nolint:paralleltest // it swaps the default logger (identifierWarnings, logtest.SetDefault).
func TestIssueIdentifierWritesWarnOfALoneCR(t *testing.T) {
	logs := identifierWarnings(t)
	handler, database := newTestHandlerWithStore(t)
	handler = eachIdentifierCaller(handler)
	projects := 0
	issue := func(t *testing.T) string {
		t.Helper()
		projects++
		return createInteractionIssue(t, handler, fmt.Sprintf("CI%c%c", 'A'+projects/26, 'A'+projects%26), "An issue's identifiers", "A spec\n").Key
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix, func(t *testing.T) {
			t.Run("create labels", func(t *testing.T) {
				project := strings.Split(issue(t), "-")[0]
				for index, sent := range identifierForms("Plain label") {
					response := identifierWrite(t, logs, "POST "+prefix+"/issues", "labels", sent, func() *httptest.ResponseRecorder {
						return dispatchRequest(t, handler, http.MethodPost, prefix+"/issues", map[string]any{
							"project": project, "title": fmt.Sprintf("Labelled %d", index), "force": true, "labels": []string{sent},
						}, "alice")
					})
					key := decodeBody[model.Issue](t, wantStatus(t, "create a labelled issue", response, http.StatusCreated)).Key
					if got := issueLabels(t, database, key); !slices.Equal(got, []string{strings.TrimSpace(sent)}) {
						t.Errorf("labels = %q, want the existing trim of %q", got, sent)
					}
					if n := issueEventCount(t, database, key, "issue.created"); n != 1 {
						t.Errorf("created events = %d, want 1", n)
					}
				}
			})
			for _, field := range []string{"labels", "labels_add"} {
				t.Run(field, func(t *testing.T) {
					key := issue(t)
					var expected []string
					for _, sent := range identifierForms("Plain label") {
						response := identifierWrite(t, logs, "PATCH "+prefix+"/issues/{key}", field, sent, func() *httptest.ResponseRecorder {
							return dispatchRequest(t, handler, http.MethodPatch, prefix+"/issues/"+key, map[string]any{field: []string{sent}}, "alice")
						})
						wantStatus(t, field, response, http.StatusOK)
						trimmed := strings.TrimSpace(sent)
						if field == "labels" {
							expected = []string{trimmed}
						} else if !slices.Contains(expected, trimmed) {
							expected = append(expected, trimmed)
						}
						if got := issueLabels(t, database, key); !slices.Equal(got, expected) {
							t.Errorf("labels = %q, want %q", got, expected)
						}
						var eventLabels []string
						event := storedText(t, database, "the label event", `select payload->'labels' from events where issue_key = $1 and type = 'issue.updated' order by id desc limit 1`, key)
						if err := json.Unmarshal([]byte(event), &eventLabels); err != nil || !slices.Equal(eventLabels, expected) {
							t.Fatalf("event labels = %q (%v), want %q", eventLabels, err, expected)
						}
					}
				})
			}
			t.Run("label filter", func(t *testing.T) {
				key := issue(t)
				for _, sent := range identifierForms("Plain label") {
					seedExec(t, database, "the label to find", `update issues set labels = array[$2::text] where key = $1`, key, strings.TrimSpace(sent))
					path := prefix + "/issues?" + url.Values{"project": {strings.Split(key, "-")[0]}, "label": {sent}}.Encode()
					before := eventCount(t, database, key)
					response := identifierWrite(t, logs, "GET "+prefix+"/issues", "label", sent, func() *httptest.ResponseRecorder {
						return dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
					})
					wantStatus(t, "list by label", response, http.StatusOK)
					var rows []displaymodel.IssueSummary
					if prefix == "/api/v1" {
						rows = decodeBody[[]displaymodel.IssueSummary](t, response)
					} else {
						rows = decodeBody[page[displaymodel.IssueSummary]](t, response).Items
					}
					if len(rows) != 1 || rows[0].Key != key || !slices.Equal(issueLabels(t, database, key), []string{strings.TrimSpace(sent)}) {
						t.Fatalf("label filter %q returned %+v or changed its stored label", sent, rows)
					}
					if eventCount(t, database, key) != before {
						t.Fatal("a label read appended an event")
					}
				}
			})
			t.Run("external_links.url", func(t *testing.T) {
				key := issue(t)
				address := "https://example.com/tracker/" + key
				for _, sent := range append(loneCRForms(address), address, address+"/lf\n", address+"/crlf\r\n") {
					before := storedText(t, database, "the links", `select coalesce(string_agg(url, '|'), '') from issue_external_links where issue_key = $1`, key)
					events := eventCount(t, database, key)
					response := identifierWrite(t, logs, "PATCH "+prefix+"/issues/{key}", "external_links.url", sent, func() *httptest.ResponseRecorder {
						return dispatchRequest(t, handler, http.MethodPatch, prefix+"/issues/"+key, map[string]any{"external_links": []map[string]string{{"url": sent}}}, "alice")
					})
					want := sent
					if _, err := url.ParseRequestURI(strings.TrimSpace(sent)); err != nil {
						expectRefusal(t, "the existing URL parser", response, http.StatusBadRequest, "INVALID_URL")
						want = before
						if eventCount(t, database, key) != events {
							t.Fatal("an invalid URL appended an event")
						}
					} else {
						wantStatus(t, "the link", response, http.StatusOK)
					}
					if got := storedText(t, database, "the links", `select coalesce(string_agg(url, '|'), '') from issue_external_links where issue_key = $1`, key); got != want {
						t.Errorf("link = %q, want %q", got, want)
					}
				}
			})
			t.Run("fix_check", func(t *testing.T) {
				project := strings.Split(issue(t), "-")[0]
				daemon := daemonSessionOf(project)
				titles := []string{"Gamma ledger rotation", "Orbit cache warmup", "Vector parser alignment", "Nimbus packet routing", "Quartz index pruning", "Harbor socket binding"}
				for index, sent := range identifierForms("k-ci") {
					key := decodeBody[model.Issue](t, wantStatus(t, "create a fix issue", dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": titles[index], "force": true}, "alice"), http.StatusCreated)).Key
					id := uuid.NewString()
					putStepOK(t, handler, key, id, implementerStart(daemon))
					response := identifierWrite(t, logs, "PUT "+prefix+"/issues/{key}/steps/{id}/commit-set", "fix_check", sent, func() *httptest.ResponseRecorder {
						return putCommits(t, handler, prefix, key, id, withFields(stepIdentity(daemon), map[string]any{"fix_check": sent}))
					})
					record := decodeBody[model.StepRecord](t, wantStatus(t, "the fix check", response, http.StatusOK))
					if ptrText(record.FixCheck) != sent || storedText(t, database, "the fix check", `select attributes->>'fix_check' from workflow_nodes where id = $1`, id) != sent {
						t.Errorf("fix_check did not keep %q as sent", sent)
					}
					before := countRows(t, database, `select count(*) from workflow_tuples where from_id = $1`, id)
					wantStatus(t, "a later fix check", putCommits(t, handler, prefix, key, id, withFields(stepIdentity(daemon), map[string]any{"fix_check": "another-check"})), http.StatusOK)
					if got := storedText(t, database, "the first fix check", `select attributes->>'fix_check' from workflow_nodes where id = $1`, id); got != sent || countRows(t, database, `select count(*) from workflow_tuples where from_id = $1`, id) != before {
						t.Fatal("a later check changed the set-once check or appended a tuple")
					}
				}
			})
		})
	}
}

// Uploads, session groups and broadcast recovery points keep their trims, and a broadcast refuses a
// session id outside a session route's grammar; deploys and markers keep their stored bytes.
// Delivery settings retain each field's existing trim or lack of one, except a workflow path,
// which is refused when its bytes name no workflow GitHub knows.
//
//nolint:paralleltest // it swaps the default logger (identifierWarnings, logtest.SetDefault).
func TestDocumentAndDeliveryIdentifierWritesWarnOfALoneCR(t *testing.T) {
	logs := identifierWarnings(t)
	live := true
	sends := []map[string]any{}
	listener := sessionListener(t, &live, &sends)
	testcleanup.Add(t, listener.Close)
	options := architectureAppOptions(t, deliverySettingsGitHub())
	// The relay runs beside the server: the test drives it through a wrapped handler, which no
	// shared wait can start a relay for (relayBesideServing).
	options.envoyURL, options.files, options.relay = listener.URL, filestest.NewMemory(), true
	handler, database, _ := newTestServer(t, options)
	handler = eachIdentifierCaller(handler)
	projects := 0
	issue := func(t *testing.T) string {
		t.Helper()
		projects++
		return createInteractionIssue(t, handler, fmt.Sprintf("CM%c%c", 'A'+projects/26, 'A'+projects%26), "A document's identifiers", "A spec\n").Key
	}
	stored := func(t *testing.T, what, query string, args ...any) string {
		t.Helper()
		return storedText(t, database, what, query, args...)
	}
	idOf := func(t *testing.T, response *httptest.ResponseRecorder) string {
		t.Helper()
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix, func(t *testing.T) {
			for _, target := range []string{"issues", "projects", "agents"} {
				for _, multipart := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s multipart=%t", target, multipart), func(t *testing.T) {
						for _, sent := range identifierForms("Plain notes") {
							key := ""
							if target != "agents" {
								key = issue(t)
							}
							column, owner, pattern := "issue_key", key, "{key}"
							if target == "projects" {
								column, owner = "project_key", strings.Split(key, "-")[0]
							}
							if target == "agents" {
								column, owner, pattern = "session_id", uuid.NewString(), "{session_id}"
							}
							path := prefix + "/" + target + "/" + owner + "/artifacts"
							response := identifierWrite(t, logs, "POST "+prefix+"/"+target+"/"+pattern+"/artifacts", "name", sent, func() *httptest.ResponseRecorder {
								if !multipart {
									return dispatchRequest(t, handler, http.MethodPost, path, map[string]any{"name": sent, "content": "# Notes\n"}, "alice")
								}
								file, media, content := "notes.md", "text/markdown", []byte("# Notes\n")
								if target == "agents" {
									file, media, content = "notes.bin", "application/octet-stream", []byte("payload")
								}
								return multipartRequest(t, handler, path, map[string]string{"name": sent}, file, media, content, "alice")
							})
							if target == "agents" && !multipart {
								expectRefusal(t, "an agent's JSON document", response, http.StatusBadRequest, "ARTIFACT_INPUT")
								if countRows(t, database, `select count(*) from artifacts where session_id = $1`, owner) != 0 {
									t.Fatal("a JSON document reached the agent conversation")
								}
								continue
							}
							wantStatus(t, "the upload", response, http.StatusCreated)
							if countRows(t, database, `select count(*) from artifacts where `+column+` = $1 and name = $2`, owner, strings.TrimSpace(sent)) != 1 {
								t.Fatalf("the upload did not store the trimmed name %q", sent)
							}
						}
					})
				}
			}
			t.Run("rename", func(t *testing.T) {
				document := uploadDocument(t, handler, "/api/v1/issues/"+issue(t), "plain.md", "# Plain\n").Artifact
				for index, sent := range identifierForms("Plain title") {
					response := identifierWrite(t, logs, "PATCH "+prefix+"/artifacts/{id}", "name", sent, func() *httptest.ResponseRecorder {
						return dispatchRequest(t, handler, http.MethodPatch, prefix+"/artifacts/"+document.ID, map[string]any{"name": sent}, "alice")
					})
					wantStatus(t, "rename", response, http.StatusOK)
					if got := stored(t, "the name", `select name from artifacts where id = $1::uuid`, document.ID); got != strings.TrimSpace(sent) {
						t.Errorf("name = %q, want trim of %q", got, sent)
					}
					if n := countRows(t, database, `select count(*) from events where type = 'artifact.renamed' and payload->'artifact'->>'id' = $1`, document.ID); n != int64(index+1) {
						t.Errorf("rename events = %d, want %d", n, index+1)
					}
				}
			})
			groupPath := prefix + "/session-groups"
			if prefix == "/api/v1" {
				groupPath = prefix + "/delivery/session-groups"
			}
			for _, field := range []string{"name", "sessions"} {
				t.Run("create group "+field, func(t *testing.T) {
					// A failed warning assertion can precede reading the new group's id.
					testcleanup.Add(t, func() {
						if t.Failed() {
							seedExec(t, database, "groups left by a failed write", `delete from delivery_session_groups`)
						}
					})
					for _, sent := range identifierForms("crew-plain") {
						name, session := "Crew "+uuid.NewString(), "session-"+uuid.NewString()
						if field == "name" {
							name = sent
						} else {
							session = sent
						}
						response := identifierWrite(t, logs, "POST "+groupPath, field, sent, func() *httptest.ResponseRecorder {
							return dispatchRequest(t, handler, http.MethodPost, groupPath, map[string]any{"name": name, "sessions": []string{session}}, "alice")
						})
						id := idOf(t, wantStatus(t, "create group", response, http.StatusCreated))
						if got := stored(t, "the group", `select name from delivery_session_groups where id = $1::uuid`, id); got != strings.TrimSpace(name) {
							t.Errorf("name = %q, want %q", got, strings.TrimSpace(name))
						}
						if got := stored(t, "the member", `select session_id from delivery_session_group_members where group_id = $1::uuid`, id); got != strings.TrimSpace(session) {
							t.Errorf("session = %q, want %q", got, strings.TrimSpace(session))
						}
						wantStatus(t, "remove the group", dispatchRequest(t, handler, http.MethodDelete, groupPath+"/"+id, nil, "alice"), http.StatusNoContent)
					}
				})
			}
			for _, field := range []string{"name", "add", "remove"} {
				t.Run("update group "+field, func(t *testing.T) {
					testcleanup.Add(t, func() {
						if t.Failed() {
							seedExec(t, database, "groups left by a failed write", `delete from delivery_session_groups`)
						}
					})
					for _, sent := range identifierForms("crew-edited") {
						member, kept := "session-"+uuid.NewString(), "kept-"+uuid.NewString()
						if field == "remove" {
							member = strings.TrimSpace(sent)
						}
						id := idOf(t, wantStatus(t, "create group", dispatchRequest(t, handler, http.MethodPost, groupPath, map[string]any{"name": "Crew " + uuid.NewString(), "sessions": []string{member, kept}}, "alice"), http.StatusCreated))
						var value any = sent
						if field != "name" {
							value = []string{sent}
						}
						response := identifierWrite(t, logs, "PATCH "+groupPath+"/{id}", field, sent, func() *httptest.ResponseRecorder {
							return dispatchRequest(t, handler, http.MethodPatch, groupPath+"/"+id, map[string]any{field: value}, "alice")
						})
						wantStatus(t, "update group", response, http.StatusOK)
						if field == "name" {
							if got := stored(t, "the renamed group", `select name from delivery_session_groups where id = $1::uuid`, id); got != strings.TrimSpace(sent) {
								t.Errorf("name = %q, want trim of %q", got, sent)
							}
						} else {
							want := int64(1)
							if field == "remove" {
								want = 0
							}
							if n := countRows(t, database, `select count(*) from delivery_session_group_members where group_id = $1::uuid and session_id = $2`, id, strings.TrimSpace(sent)); n != want {
								t.Errorf("members under trim of %q = %d, want %d", sent, n, want)
							}
						}
						wantStatus(t, "remove the group", dispatchRequest(t, handler, http.MethodDelete, groupPath+"/"+id, nil, "alice"), http.StatusNoContent)
					}
				})
			}
			for _, field := range []string{"url", "config_fingerprint"} {
				t.Run("deploy "+field, func(t *testing.T) {
					for _, sent := range identifierForms("external-resource") {
						program := "lone-cr-" + uuid.NewString()
						body := map[string]any{"repo": "acme/lone-cr", "program": program, "commit": afterMergeC1, "url": "https://deploys.example/run", "config_fingerprint": "configuration"}
						body[field] = sent
						response := identifierWrite(t, logs, "POST "+prefix+"/deploys", field, sent, func() *httptest.ResponseRecorder {
							return dispatchRequest(t, handler, http.MethodPost, prefix+"/deploys", body, "alice")
						})
						wantStatus(t, "record deploy", response, http.StatusCreated)
						if got := stored(t, field, `select `+field+` from deploys where repo = 'acme/lone-cr' and program = $1`, program); got != sent {
							t.Errorf("%s = %q, want %q", field, got, sent)
						}
					}
				})
			}
			texts := map[string]string{"deploy_workflow_path": ".github/workflows/deploy.yml", "pr_checks_workflow_path": ".github/workflows/pr-checks.yml", "production_apply_step_name": "apply step", "staging_e2e_job_name": "e2e job", "staging_apply_job_name": "staging apply", "pr_checks_rollup_job_name": "rollup job"}
			lists := map[string]string{"production_job_names": "release job", "population_authors": "author", "excluded_repos": "acme/old"}
			for _, values := range []map[string]string{texts, lists} {
				for field, value := range values {
					t.Run("settings "+field, func(t *testing.T) {
						for _, sent := range identifierForms(value) {
							body := map[string]any{"deploy_repo": "acme/widgets"}
							for key, text := range texts {
								body[key] = text
							}
							for key, text := range lists {
								body[key] = []string{text}
							}
							if _, list := lists[field]; list {
								body[field] = []string{sent}
							} else {
								body[field] = sent
							}
							response := identifierWrite(t, logs, "PUT "+prefix+"/settings/delivery", field, sent, func() *httptest.ResponseRecorder {
								return dispatchRequest(t, handler, http.MethodPut, prefix+"/settings/delivery", body, "alice")
							})
							if strings.HasSuffix(field, "_workflow_path") && sent != value {
								wantStatus(t, "delivery settings with an unknown workflow", response, http.StatusBadRequest)
								continue
							}
							wantStatus(t, "delivery settings", response, http.StatusOK)
							want := sent
							if field == "production_job_names" || strings.HasSuffix(field, "_name") {
								want = strings.TrimSpace(sent)
							}
							if got := stored(t, field, `select array_to_string(array[`+field+`]::text[], '|') from delivery_settings`); got != want {
								t.Errorf("%s = %q, want %q", field, got, want)
							}
						}
					})
				}
			}
			t.Run("broadcast session_ids", func(t *testing.T) {
				for index, sent := range identifierForms("gone-session") {
					key := uuid.NewString()
					before := countRows(t, database, `select count(*) from broadcasts`)
					response := identifierWrite(t, logs, "POST "+prefix+"/broadcasts", "session_ids", sent, func() *httptest.ResponseRecorder {
						return keyedRequest(t, handler, http.MethodPost, prefix+"/broadcasts", map[string]any{"body": fmt.Sprintf("Ship it, %d.", index), "delivery": "btw", "session_ids": []string{"s1", sent}}, "alice", key)
					})
					if _, err := model.ParseRoute("session:" + strings.TrimSpace(sent)); err != nil {
						expectRefusal(t, "the session route grammar", response, http.StatusBadRequest, "BROADCAST_INPUT")
						if countRows(t, database, `select count(*) from broadcasts`) != before {
							t.Fatal("a refused broadcast was stored")
						}
						continue
					}
					id := idOf(t, wantStatus(t, "broadcast", response, http.StatusCreated))
					awaitBroadcastDeliveries(t, handler, id)
					if got := stored(t, "the recovery point", `select recovery->'excluded'->0->>'session_id' from request_keys where idempotency_key = $1`, key); got != strings.TrimSpace(sent) {
						t.Errorf("excluded session = %q, want trim of %q", got, sent)
					}
					if countRows(t, database, `select count(*) from broadcasts where id = $1::uuid`, id) != 1 {
						t.Fatal("the broadcast was not stored")
					}
				}
			})
		})
	}
	for _, field := range []string{"dismissed", "pinned_items"} {
		t.Run(field, func(t *testing.T) {
			key := issue(t)
			method, path, route := http.MethodPut, "/api/v1/me/issues/"+key+"/state", "PUT /api/v1/me/issues/{key}/state"
			if field == "pinned_items" {
				method, path, route = http.MethodPatch, "/api/v2/me/marks/issue/"+key, "PATCH /api/v2/me/marks/{kind}/{id}"
			}
			for _, sent := range identifierForms("item-marker") {
				response := identifierWrite(t, logs, route, field, sent, func() *httptest.ResponseRecorder {
					return dispatchRequest(t, handler, method, path, map[string]any{field: []string{sent}}, "alice")
				})
				wantStatus(t, "write marker", response, http.StatusOK)
				if got := stored(t, "the marker", `select dismissed->>0 from user_issue_state where issue_key = $1`, key); got != sent {
					t.Errorf("marker = %q, want %q", got, sent)
				}
				if got := stored(t, "the event marker", `select payload->'state'->'dismissed'->>0 from events where type = 'user_state.updated' and project_key = $1 order by id desc limit 1`, strings.Split(key, "-")[0]); got != sent {
					t.Errorf("event marker = %q, want %q", got, sent)
				}
			}
		})
	}
}

//nolint:paralleltest // it swaps the default logger (identifierWarnings, logtest.SetDefault).
func TestSessionAndGateIdentifierWritesWarnOfALoneCR(t *testing.T) {
	logs := identifierWarnings(t)
	stream := agentstream.NewMemory()
	listener := newQueueingListener(t, map[string]fakeSession{interruptTestSession: {title: "stop target", capabilities: []string{"steer"}}})
	rig := newControllerAPIRig(t, testServerOptions{agentStream: stream, envoyURL: listener.url, relay: true})
	rig.handler = eachIdentifierCaller(rig.handler)
	handler, database := rig.handler, rig.database
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix+" turn_id", func(t *testing.T) {
			for _, sent := range identifierForms("turn-plain") {
				message := sendWithdrawalMessage(t, handler, "", interruptTestSession)
				setStopped(t, stream, interruptTestSession, message.ID)
				response := identifierWrite(t, logs, "POST "+prefix+"/agents/{session_id}/interrupts", "turn_id", sent, func() *httptest.ResponseRecorder {
					return dispatchRequest(t, handler, http.MethodPost, prefix+interruptTestPath, agentInterruptInput{TurnID: sent}, "alice")
				})
				wantStatus(t, "interrupt", response, http.StatusOK)
				if got := storedText(t, database, "the withdrawal's turn", `select payload->>'turn_id' from events where type = 'message.withdrawn' and payload->>'message_id' = $1`, message.ID); got != sent {
					t.Errorf("turn = %q, want %q", got, sent)
				}
			}
		})
		t.Run(prefix+" artifact_id", func(t *testing.T) {
			project := map[string]string{"/api/v1": "CGA", "/api/v2": "CGB"}[prefix]
			created := createInteractionIssue(t, handler, project, "A gate's identifiers", "A spec\n")
			for _, sent := range identifierForms(created.PrimaryArtifactID) {
				route := "PUT /api/v1/issues/{key}/design-gates"
				if prefix == "/api/v2" {
					route = "PATCH /api/v2/issues/{key}"
				}
				before := eventCount(t, database, created.Key)
				response := identifierWrite(t, logs, route, "artifact_id", sent, func() *httptest.ResponseRecorder {
					gates := []map[string]any{{"step": model.GatedStepSpec, "artifact_id": sent}}
					if prefix == "/api/v1" {
						return publishDesignGatesResponse(t, handler, created.Key, map[string]any{"gates": gates, "actor": sessionActor()})
					}
					return dispatchRequest(t, handler, http.MethodPatch, prefix+"/issues/"+created.Key, map[string]any{"design_gates": gates}, "alice")
				})
				wantStatus(t, "publish gate", response, http.StatusOK)
				if got := storedText(t, database, "the gate's document", `select artifact_id from design_gates where issue = $1 and step = $2`, created.Key, model.GatedStepSpec); got != sent {
					t.Errorf("artifact_id = %q, want %q", got, sent)
				}
				if eventCount(t, database, created.Key) != before {
					t.Fatal("a gate publish appended an event")
				}
			}
		})
		t.Run(prefix+" controller session", func(t *testing.T) {
			project := map[string]string{"/api/v1": brokerTestProject, "/api/v2": otherControllerProject}[prefix]
			for index, sent := range identifierForms("controller-plain") {
				before := storedText(t, database, "the controller", `select coalesce((select coalesce(session, '') || '|' || coalesce(published_session, '') from project_controllers where project_key = $1), '')`, project)
				events := rig.controllerChanges(t, project)
				response := identifierWrite(t, logs, "PUT "+prefix+"/projects/{key}/controller", "session", sent, func() *httptest.ResponseRecorder {
					return rig.send(t, "daemon-"+project, http.MethodPut, prefix+"/projects/"+project+"/controller", map[string]any{"session": sent, "revision": index + 1})
				})
				want := sent + "|" + sent
				if strings.TrimSpace(sent) != sent {
					expectRefusal(t, "the existing controller trim check", response, http.StatusBadRequest, "INVALID_PROJECT")
					want = before
					if rig.controllerChanges(t, project) != events {
						t.Fatal("an invalid controller appended an event")
					}
				} else {
					wantStatus(t, "controller", response, http.StatusOK)
					if got := storedText(t, database, "the controller event", `select payload->>'session' from events where project_key = $1 and type = 'project.controller_changed' order by id desc limit 1`, project); got != sent {
						t.Errorf("event session = %q, want %q", got, sent)
					}
				}
				if got := storedText(t, database, "the controller", `select coalesce((select coalesce(session, '') || '|' || coalesce(published_session, '') from project_controllers where project_key = $1), '')`, project); got != want {
					t.Errorf("controller = %q, want %q", got, want)
				}
			}
		})
	}
}

// One server limits every route and field together on its own clock, not the wall clock.
//
//nolint:paralleltest // it swaps the default logger (identifierWarnings, logtest.SetDefault).
func TestIdentifierWarningsAreLimitedAcrossRoutesAndFieldsForTenMinutes(t *testing.T) {
	logs := identifierWarnings(t)
	held := clocktest.New(time.Now())
	handler, database, _ := newTestServer(t, testServerOptions{clock: held})
	key := createInteractionIssue(t, handler, "CRL", "A caller's warning window", "A spec\n").Key
	caller := func(userAgent, address string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set("User-Agent", userAgent)
			r.Header.Set("X-Forwarded-For", address)
			handler.ServeHTTP(w, r)
		})
	}
	first, second := caller("identifier-window/first", "203.0.113.7"), caller("identifier-window/second", "203.0.113.7")
	write := func(h http.Handler, field string, want int) {
		t.Helper()
		wantStatus(t, field, dispatchRequest(t, h, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{field: []string{"window\rlabel"}}, "alice"), http.StatusOK)
		if lines := identifierWarningLines(t, logs.String()); len(lines) != want {
			t.Fatalf("after %s: %d lines, want %d: %v", field, len(lines), want, lines)
		}
	}
	write(first, "labels", 1)
	write(first, "labels", 1)
	write(first, "labels_add", 1)
	wantStatus(t, "another route", dispatchRequest(t, first, http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]any{"dismissed": []string{"item\rmarker"}}, "alice"), http.StatusOK)
	if len(identifierWarningLines(t, logs.String())) != 1 {
		t.Fatal("another route escaped the caller's limit")
	}
	write(second, "labels", 2)
	write(caller("identifier-window/first", "203.0.113.8"), "labels", 3)
	held.Advance(10*time.Minute - time.Second)
	write(first, "labels_add", 3)
	held.Advance(time.Second)
	write(first, "labels", 4)
	if got := storedText(t, database, "the label", `select labels[1] from issues where key = $1`, key); got != "window\rlabel" {
		t.Errorf("label = %q", got)
	}
	if got := storedText(t, database, "the marker", `select dismissed->>0 from user_issue_state where issue_key = $1`, key); got != "item\rmarker" {
		t.Errorf("marker = %q", got)
	}
}
