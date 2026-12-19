package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// logBuffer is a log sink the server's goroutines may write while the test reads it.
type logBuffer = logtest.Buffer

// captureLog sends the default logger's lines to a buffer for the test's lifetime, as the
// deployment's own logger writes them: a text handler, the one cmd/dispatch installs.
func captureLog(t *testing.T) *logBuffer {
	t.Helper()
	logged := &logBuffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
	return logged
}

// serverLog is a buffer and the logger that writes to it as the deployment's own logger writes:
// a text handler, the one cmd/dispatch installs. A test hands the logger to the server it reads
// the lines of (testServerOptions.logger, Deps.Logger), so the buffer holds that server's lines
// and no other test's, and the test runs beside the others.
func serverLog() (*logBuffer, *slog.Logger) {
	logged := &logBuffer{}
	return logged, slog.New(slog.NewTextHandler(logged, nil))
}

// accessLines are the access-log lines a buffer holds, in order.
func accessLines(t *testing.T, logged *logBuffer) []string {
	t.Helper()
	return accesslogtest.Lines(logged.String())
}

// A person's read writes one line naming the route, the person, the Host it was sent to as the
// client wrote it and the answer, and no request after it writes a second line for the same
// request.
func TestAPersonsRequestWritesOneAccessLogLineNamingThem(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	handler, database, _ := newTestServer(t, testServerOptions{logger: logger})
	seedTestProject(t, database)

	response := dispatchRequest(t, handler, http.MethodGet, "http://B.Example.Test:8443/api/v1/issues?project=ACCESS", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues = %d: %s", response.Code, response.Body.String())
	}
	line := oneAccessLogLine(t, logged, 0)
	for _, want := range []string{
		`level=INFO`,
		`method=GET`,
		`route=/api/v1/issues`,
		`path=/api/v1/issues`,
		`host=B.Example.Test:8443 `,
		`caller_kind=user`,
		`caller=alice`,
		`status=200`,
		`elapsed_ms=`,
		`bytes=`,
	} {
		if !strings.Contains(line, want) {
			t.Errorf("access-log line %q does not carry %q", line, want)
		}
	}
}

// A bearer's write is named by the session it acts as, never by the token it sent, and the line
// holds neither the token nor the body the caller wrote.
func TestABearersRequestIsNamedByItsSessionAndCarriesNoToken(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	handler, database, _ := newTestServer(t, testServerOptions{logger: logger})
	seedTestProject(t, database)

	body, err := json.Marshal(map[string]any{
		"project": "ACCESS",
		"title":   "An issue a session created",
		"actor":   map[string]string{"kind": "session", "id": "session-0123456789abcdef"},
	})
	if err != nil {
		t.Fatalf("encode issue: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/issues", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/issues = %d: %s", response.Code, response.Body.String())
	}
	line := oneAccessLogLine(t, logged, 0)
	for _, want := range []string{`method=POST`, `route=/api/v1/issues`, `caller_kind=session`, `caller=session-0123456789abcdef`, `credential=shared-token`, `status=201`} {
		if !strings.Contains(line, want) {
			t.Errorf("access-log line %q does not carry %q", line, want)
		}
	}
	for _, forbidden := range []string{"agent-token", "Bearer", "Authorization", "An issue a session created"} {
		if strings.Contains(line, forbidden) {
			t.Fatalf("access-log line %q carries %q, which no line may hold", line, forbidden)
		}
	}
}

// A request no credential authenticates is logged with its refusal, its Host and no caller, so a
// flood of refused requests is visible too, at the address it was sent to.
func TestARefusedRequestIsLoggedWithNoCaller(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	handler, _, _ := newTestServer(t, testServerOptions{logger: logger})

	request := httptest.NewRequest(http.MethodGet, "http://old.example.test/api/v1/issues", nil)
	request.Header.Set("Authorization", "Bearer not-a-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/v1/issues with an unknown bearer = %d, want 401", response.Code)
	}
	line := oneAccessLogLine(t, logged, 0)
	for _, want := range []string{`caller_kind=anonymous`, `host=old.example.test `, `status=401`} {
		if !strings.Contains(line, want) {
			t.Errorf("access-log line %q does not carry %q", line, want)
		}
	}
	if strings.Contains(line, "not-a-token") {
		t.Fatalf("access-log line %q carries the refused bearer", line)
	}
}

// oneAccessLogLine is the one access-log line logged holds past its first before lines (a count
// accessLines read before the request was sent), failing the test on none or more than one.
func oneAccessLogLine(t *testing.T, logged *logBuffer, before int) string {
	t.Helper()
	lines := accessLines(t, logged)[before:]
	if len(lines) != 1 {
		t.Fatalf("one request wrote %d access-log lines:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	return lines[0]
}

func TestConversationUploadLogsOnlyACommittedFilePickerUpload(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	handler, database, _ := newTestServer(t, testServerOptions{logger: logger})
	const filenamePrefix = "private-attachment-name-"
	const fileText = "private attachment content"
	const unknownSource = "private unrecognized upload source"
	base := "/api/v1/agents/" + agentSession + "/artifacts"

	checkLine := func(t *testing.T, line string, want []string) {
		t.Helper()
		for _, forbidden := range []string{filenamePrefix, fileText, unknownSource, "agent-token", "File-Picker"} {
			if strings.Contains(line, forbidden) {
				t.Errorf("access-log line %q carries %q", line, forbidden)
			}
		}
		if len(want) == 0 {
			for _, field := range []string{"upload_source=", "artifact_id=", "artifact_version="} {
				if strings.Contains(line, field) {
					t.Errorf("access-log line %q unexpectedly carries %s", line, field)
				}
			}
			return
		}
		got := strings.Fields(line)
		for _, field := range want {
			if !slices.Contains(got, field) {
				t.Errorf("access-log line %q does not carry %q", line, field)
			}
		}
	}

	for at, row := range []struct {
		name, field, source string
		queryAndHeader      bool
		bearer              bool
		refused             bool
		picked              bool
		replay              bool
	}{
		{name: "paste or drop", replay: true},
		{name: "picker", field: "upload_source", source: "file-picker", picked: true, replay: true},
		{name: "unrecognized source", field: "upload_source", source: unknownSource},
		{name: "wrong case", field: "upload_source", source: "File-Picker"},
		{name: "misspelled field", field: "upload-source", source: "file-picker"},
		{name: "query and header instead of a form field", queryAndHeader: true},
		{name: "agent credential", field: "upload_source", source: "file-picker", bearer: true},
		{name: "refused markdown", field: "upload_source", source: "file-picker", refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			filename := fmt.Sprintf("%s%d.txt", filenamePrefix, at)
			key := fmt.Sprintf("upload-%d", at)
			fields := map[string]string{"name": filename}
			if row.field != "" {
				fields[row.field] = row.source
			}
			path, mime, wantStatus := base, "text/plain", http.StatusCreated
			if row.queryAndHeader {
				path += "?upload_source=file-picker"
			}
			if row.bearer {
				fields["actor"] = `{"kind":"session","id":"uploader-session"}`
			}
			if row.refused {
				mime, wantStatus = "text/markdown", http.StatusBadRequest
			}
			encode := func(t *testing.T, fields map[string]string) (*bytes.Buffer, string) {
				t.Helper()
				body, contentType, err := apitest.MultipartUpload(fields, filename, mime, []byte(fileText))
				if err != nil {
					t.Fatal(err)
				}
				return body, contentType
			}
			send := func(t *testing.T, body *bytes.Buffer, contentType, key string) (*httptest.ResponseRecorder, string) {
				t.Helper()
				before := len(accessLines(t, logged))
				r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body.Bytes()))
				r.Header.Set("Content-Type", contentType)
				r.Header.Set("X-Dispatch-User", "alice")
				r.Header.Set("User-Agent", "Mozilla/5.0")
				r.Header.Set(contracts.DispatchWebBuildHeader, "/assets/index-chooser.js")
				if row.queryAndHeader {
					r.Header.Set("Upload-Source", "file-picker")
				}
				if row.bearer {
					r.Header.Set("Authorization", "Bearer agent-token")
				} else {
					r.Header.Set(contracts.IdempotencyKeyHeader, key)
				}
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, r)
				if _, found := response.Result().Header[storedFilePickerUpload]; found {
					t.Error("response carries private upload metadata")
				}
				return response, oneAccessLogLine(t, logged, before)
			}
			var unmarked *bytes.Buffer
			var unmarkedType string
			if row.picked {
				unmarked, unmarkedType = encode(t, map[string]string{"name": filename})
				first, line := send(t, unmarked, unmarkedType, key+"-first")
				if first.Code != http.StatusCreated {
					t.Fatalf("seed file: status=%d, want 201: %s", first.Code, first.Body)
				}
				checkLine(t, line, nil)
			}
			body, contentType := encode(t, fields)
			response, line := send(t, body, contentType, key)
			if response.Code != wantStatus {
				t.Fatalf("upload: status=%d, want %d: %s", response.Code, wantStatus, response.Body)
			}
			var created artifactUploadResponse
			var want []string
			if row.picked {
				created = decodeBody[artifactUploadResponse](t, response)
				if created.Version.Number != 2 {
					t.Fatalf("picker upload stored version %d, want version 2", created.Version.Number)
				}
				want = []string{
					"method=POST", "route=/api/v1/agents/{session_id}/artifacts", "path=" + base,
					"caller_kind=user", "user_agent=Mozilla/5.0", "web_build=/assets/index-chooser.js", "status=201",
					"upload_source=file-picker", "artifact_id=" + created.Artifact.ID, fmt.Sprintf("artifact_version=%d", created.Version.Number),
				}
			}
			checkLine(t, line, want)
			if row.picked {
				// The replay must report the picker version, not the newest version.
				newer, line := send(t, unmarked, unmarkedType, key+"-next")
				if newer.Code != http.StatusCreated {
					t.Fatalf("replace picker upload: status=%d, want 201: %s", newer.Code, newer.Body)
				}
				checkLine(t, line, nil)
			}
			if row.replay {
				t.Run("same-key replay", func(t *testing.T) {
					// Reuse the encoded form. MultipartUpload does not fix the order of its fields.
					again, line := send(t, body, contentType, key)
					if again.Code != http.StatusCreated || !replayed(again) || !bytes.Equal(again.Body.Bytes(), response.Body.Bytes()) {
						t.Fatalf("same-key upload did not replay the original 201: %d %s", again.Code, again.Body)
					}
					headers := again.Result().Header.Clone()
					headers.Del(contracts.IdempotencyReplayedHeader)
					if first := response.Result().Header; !maps.EqualFunc(headers, first, slices.Equal[[]string]) {
						t.Errorf("replay headers = %v, want the original headers %v plus the replay header", again.Result().Header, first)
					}
					checkLine(t, line, want)
				})
			}
			if !row.picked {
				return
			}

			t.Run("same key without the marker", func(t *testing.T) {
				delete(fields, row.field)
				changed, changedType := encode(t, fields)
				refusal, line := send(t, changed, changedType, key)
				if refusal.Code != http.StatusUnprocessableEntity || responseCode(t, refusal) != "KEY_REUSED" || replayed(refusal) {
					t.Fatalf("same-key upload without the marker = %d %s, want 422 KEY_REUSED without replay", refusal.Code, refusal.Body)
				}
				checkLine(t, line, nil)
			})

			var id, originalContent string
			var latest, versions int
			if err := database.Pool.QueryRow(t.Context(), `
				select a.id::text, max(v.number),
				       max(convert_from(v.content, 'UTF8')) filter (where v.number = $3), count(*)
				from artifacts a join artifact_versions v on v.artifact_id = a.id
				where a.session_id = $1 and a.name = $2
				group by a.id
			`, agentSession, filename, created.Version.Number).Scan(&id, &latest, &originalContent, &versions); err != nil {
				t.Fatalf("read stored upload: %v", err)
			}
			if id != created.Artifact.ID || latest != 3 || versions != 3 || originalContent != fileText {
				t.Fatalf("after the retries, artifact %s has %d versions, newest %d, and picker content %q; want %s with 3 versions, newest 3, and picker content %q",
					id, versions, latest, originalContent, created.Artifact.ID, fileText)
			}
		})
	}
}

func TestDirectPersonSendLogsStoredMessageAndLiveViewSource(t *testing.T) {
	t.Parallel()
	live := true
	var sent []map[string]any
	listener := sessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	logged, logger := serverLog()
	handler, database, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL, logger: logger})
	issue := createTestIssue(t, handler, "ACTN", "Conversation action logs")
	const body = "private reply body"
	const agentPath = "/api/v1/agents/s1/messages"
	const unknownSource = "private unrecognized message source"

	var liveID, ordinaryID string
	for _, row := range []struct {
		name, path, key, source, delivery string
		wantStatus                        int
		wantSource                        bool
		id                                *string
	}{
		{"live view", agentPath, "live-1", "live-view", "steer", http.StatusCreated, true, &liveID},
		{"live-view retry", agentPath, "live-1", "live-view", "steer", http.StatusCreated, true, &liveID},
		{"other surface", agentPath, "row-1", "", "steer", http.StatusCreated, false, &ordinaryID},
		{"marker added only on retry", agentPath, "row-1", "live-view", "steer", http.StatusCreated, false, &ordinaryID},
		{"unrecognized source", agentPath, "other-1", unknownSource, "steer", http.StatusCreated, false, nil},
		{"refused send", agentPath, "refused-1", "live-view", "not-a-mode", http.StatusBadRequest, false, nil},
		{"issue message", "/api/v1/issues/" + issue + "/messages", "issue-1", "live-view", "", http.StatusCreated, false, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(accessLines(t, logged))
			web := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.Header.Set("User-Agent", "Mozilla/5.0")
				r.Header.Set(contracts.DispatchWebBuildHeader, "/assets/index-ask.js")
				if row.source != "" {
					r.Header.Set("Dispatch-Message-Source", row.source)
				}
				handler.ServeHTTP(w, r)
			})
			input := map[string]any{"body": body}
			if row.delivery != "" {
				input["delivery"] = row.delivery
			}
			response := keyedRequest(t, web, http.MethodPost, row.path, input, "alice", row.key)
			if response.Code != row.wantStatus {
				t.Fatalf("send: status=%d, want %d: %s", response.Code, row.wantStatus, response.Body)
			}
			line := oneAccessLogLine(t, logged, before)
			if strings.Contains(line, body) || strings.Contains(line, unknownSource) {
				t.Errorf("access-log line carries request text: %s", line)
			}
			if !row.wantSource && strings.Contains(line, "message_source=") {
				t.Errorf("unmarked send logged a source: %s", line)
			}
			if row.path != agentPath || row.wantStatus != http.StatusCreated {
				if strings.Contains(line, "dispatch_message_id=") {
					t.Errorf("not a successful direct send, but the line names a message: %s", line)
				}
				return
			}

			message := decodeBody[model.Message](t, response)
			var storedBody, target string
			if err := database.Pool.QueryRow(t.Context(), `select body, target from messages where id = $1`,
				message.ID).Scan(&storedBody, &target); err != nil {
				t.Fatalf("read stored message %s: %v", message.ID, err)
			}
			if storedBody != body || target != "session:s1" {
				t.Fatalf("message %s stored for %q with body %q", message.ID, target, storedBody)
			}
			if row.id != nil {
				if *row.id == "" {
					*row.id = message.ID
				} else if !replayed(response) || message.ID != *row.id {
					t.Fatalf("retry did not replay message %s: %s", *row.id, response.Body)
				}
			}
			got := strings.Fields(line)
			for _, want := range []string{
				"method=POST", "route=/api/v1/agents/{session_id}/messages", "path=" + agentPath,
				"caller_kind=user", "user_agent=Mozilla/5.0", "web_build=/assets/index-ask.js", "status=201",
				"dispatch_message_id=" + message.ID,
			} {
				if !slices.Contains(got, want) {
					t.Errorf("access-log line %q does not carry %q", line, want)
				}
			}
			if row.wantSource && !slices.Contains(got, "message_source=live-view") {
				t.Errorf("access-log line does not name the live view: %s", line)
			}
		})
	}
}

// inboxFieldNames are the five fields an Inbox request names on its line, in their order
// (accesslog.NoteInboxDismissed and the four setters beside it).
var inboxFieldNames = []string{"inbox_dismissed", "inbox_state", "inbox_page", "inbox_gated", "inbox_quoted"}

// requestLineSince is the line of the one request a row sent: the one access-log line logged
// gained past its first before lines, naming the row's method and route. A request that wrote no
// line, more than one, or the line of another route fails t.
func requestLineSince(t *testing.T, logged *logBuffer, before int, method, route string) string {
	t.Helper()
	lines := accessLines(t, logged)[before:]
	if len(lines) != 1 {
		t.Fatalf("the row's request wrote %d access-log lines, want 1:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	gotMethod, _ := horizontest.Field(lines[0], "method")
	gotRoute, _ := horizontest.Field(lines[0], "route")
	if gotMethod != method || gotRoute != route {
		t.Fatalf("the row's access-log line is not one of %s %s: %s", method, route, lines[0])
	}
	return lines[0]
}

// fieldsNamed is every field of line named name, each as name=value.
func fieldsNamed(line, name string) []string {
	var named []string
	for _, field := range strings.Fields(line) {
		if strings.HasPrefix(field, name+"=") {
			named = append(named, field)
		}
	}
	return named
}

// requireInboxFields fails t unless line names each of fields, each written name=value, once and
// as written.
func requireInboxFields(t *testing.T, line string, fields ...string) {
	t.Helper()
	for _, field := range fields {
		name, _, _ := strings.Cut(field, "=")
		if named := fieldsNamed(line, name); len(named) != 1 || named[0] != field {
			t.Errorf("the request line names %s as %q, want %s: %s", name, named, field, line)
		}
	}
}

// requireNoInboxFields fails t when line names a field of any of names, or of any of the five
// Inbox fields where names is empty.
func requireNoInboxFields(t *testing.T, line string, names ...string) {
	t.Helper()
	if len(names) == 0 {
		names = inboxFieldNames
	}
	for _, name := range names {
		if value, found := horizontest.Field(line, name); found {
			t.Errorf("the request line names %s=%s, want no %s field: %s", name, value, name, line)
		}
	}
}

// requireDismissedFieldAlone fails t unless line names want, an inbox_dismissed field, and no
// other Inbox field, or none of the five where want is empty, and unless it carries no seeded
// text and none of sent (requireLineCarriesNoSeededText).
func requireDismissedFieldAlone(t *testing.T, database *store.Store, line, want string, sent ...string) {
	t.Helper()
	if want == "" {
		requireNoInboxFields(t, line)
	} else {
		requireInboxFields(t, line, want)
		requireNoInboxFields(t, line, inboxFieldNames[1:]...)
	}
	requireLineCarriesNoSeededText(t, database, line, sent...)
}

// recordMark reads a mark off the database's clock, in RFC 3339 as the routes read every mark,
// adds it to marks, the texts no request line may carry, and answers it for a row's request.
func recordMark(t *testing.T, database *store.Store, marks *[]string) string {
	t.Helper()
	at := databaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)
	*marks = append(*marks, at)
	return at
}

// lineOwnFields are the fields of a request line that name a time or an id of the line's own: the
// time it was written, the request's own path, and the ids of what a write stored or sent and of
// its timing. The rest of the line names no id and no text a caller wrote.
var lineOwnFields = []string{"time=", "path=", "message_id=", "dispatch_message_id=", "envoy_envelope_id=", "artifact_id=", "request_id="}

// seededLineTexts is every id and every text a test seeded that the database holds: each
// comment's, message's and ask's id, and each one's body or question.
const seededLineTexts = `
	select id::text from comments union all select body from comments
	union all select id::text from messages union all select body from messages
	union all select id::text from asks union all select question from asks`

// requireLineCarriesNoSeededText fails t when line, past its own fields (lineOwnFields), carries
// an id or a text the database holds (seededLineTexts), or any of also: the marks and the cursors
// the row's request sent.
func requireLineCarriesNoSeededText(t *testing.T, database *store.Store, line string, also ...string) {
	t.Helper()
	var rest []string
	for _, field := range strings.Fields(line) {
		if !slices.ContainsFunc(lineOwnFields, func(own string) bool { return strings.HasPrefix(field, own) }) {
			rest = append(rest, field)
		}
	}
	read := strings.Join(rest, " ")
	rows, err := database.Pool.Query(t.Context(), seededLineTexts)
	if err != nil {
		t.Fatalf("read the seeded ids and texts: %v", err)
	}
	defer rows.Close()
	texts := also
	for rows.Next() {
		var text string
		if err := rows.Scan(&text); err != nil {
			t.Fatalf("scan a seeded id or text: %v", err)
		}
		texts = append(texts, text)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the seeded ids and texts: %v", err)
	}
	for _, text := range texts {
		if text != "" && strings.Contains(read, text) {
			t.Errorf("the request line carries %q, which the test seeded or sent: %s", text, line)
		}
	}
}

// The dismiss route names on its line how many threads it dismissed (inbox_dismissed): 1 for the
// seed's Agent row alone, still in the Inbox, for which the request inserts a mark, 2 for two
// named Reply threads, 0 for the same two again, which are already dismissed, 0 for a restore of
// both, which dismisses none, and 3 for the list's filters through a mark over three threads. A
// dismissal refused for naming both threads and filters (400) and one nobody signed in sent (401)
// name none of the Inbox fields. No line carries a thread id, a mark sent or a text the seed wrote.
func TestTheDismissRouteNamesHowManyThreadsItDismissed(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	seed := seedInboxRead(t)
	handler, database := seed.handler, seed.database
	named := []string{inboxDismissReplyPrefix + seed.first, inboxDismissReplyPrefix + seed.second}
	agent := []string{inboxDismissAgentPrefix + seed.agent}
	var marks []string
	logged := captureLog(t)
	for _, row := range []struct {
		name   string
		login  string
		body   func(t *testing.T) map[string]any
		status int
		// dismissed is how many threads the route answers it changed, and want the field its
		// line names, empty for none of the five.
		dismissed int
		want      string
	}{
		{name: "an Agent row still in the Inbox", login: "alice", status: http.StatusOK, dismissed: 1, want: "inbox_dismissed=1",
			body: func(t *testing.T) map[string]any { return dismissBody(t, database, "alice", agent) }},
		{name: "two named Reply threads", login: "alice", status: http.StatusOK, dismissed: 2, want: "inbox_dismissed=2",
			body: func(t *testing.T) map[string]any { return dismissBody(t, database, "alice", named) }},
		{name: "the same two again, already dismissed", login: "alice", status: http.StatusOK, dismissed: 0, want: "inbox_dismissed=0",
			body: func(t *testing.T) map[string]any { return dismissBody(t, database, "alice", named) }},
		{name: "a restore of both", login: "alice", status: http.StatusOK, dismissed: 2, want: "inbox_dismissed=0",
			body: func(*testing.T) map[string]any { return map[string]any{"threads": named, "restore": true} }},
		{name: "the list's filters through a mark over three threads", login: "alice", status: http.StatusOK, dismissed: 3, want: "inbox_dismissed=3",
			body: func(t *testing.T) map[string]any {
				return map[string]any{"dismiss_through": recordMark(t, database, &marks), "project": []string{"TEST"}}
			}},
		{name: "named threads and filters both", login: "alice", status: http.StatusBadRequest,
			body: func(t *testing.T) map[string]any {
				return map[string]any{"threads": named, "dismiss_through": recordMark(t, database, &marks), "project": []string{"TEST"}}
			}},
		{name: "nobody signed in", status: http.StatusUnauthorized,
			body: func(t *testing.T) map[string]any { return dismissBody(t, database, "alice", named) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := row.body(t)
			before := len(accessLines(t, logged))
			response := postInboxDismiss(t, handler, row.login, body)
			line := requestLineSince(t, logged, before, http.MethodPost, "/api/v1/me/inbox/dismiss")
			if response.Code != row.status {
				t.Fatalf("dismiss: status=%d body=%s, want %d", response.Code, response.Body.String(), row.status)
			}
			if row.status == http.StatusOK {
				if dismissed := dismissedBy(t, response); dismissed != row.dismissed {
					t.Fatalf("the route answered dismissed=%d, want %d", dismissed, row.dismissed)
				}
			}
			requireDismissedFieldAlone(t, database, line, row.want, marks...)
		})
	}
}

// A marks request names on its line how many threads its dismiss pass dismissed
// (inbox_dismissed): PATCH /api/v2/me/marks naming two threads it dismisses 2, one it dismisses
// and one it restores 1, only one it restores 0, and only a read mark no field; PATCH
// /api/v2/me/marks/{kind}/{id} dismissing its one thread 1; and the filter form dismissing two
// threads 2. No line carries a thread id, a mark sent or a text the seed wrote.
func TestTheMarksRoutesNameHowManyThreadsTheyDismissed(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	seed := seedInboxRead(t)
	handler, database := seed.handler, seed.database
	var marks []string
	version := func(t *testing.T, thread string) int64 {
		t.Helper()
		return threadRowWrites(t, database, "alice", thread).version
	}
	dismiss := func(t *testing.T, thread string) map[string]any {
		t.Helper()
		return map[string]any{"kind": "thread", "id": thread, "dismissed": true, "version": version(t, thread)}
	}
	restore := func(thread string) map[string]any {
		return map[string]any{"kind": "thread", "id": thread, "dismissed": false}
	}
	items := func(named ...map[string]any) map[string]any { return map[string]any{"items": named} }
	const marksRoute = "/api/v2/me/marks"
	logged := captureLog(t)
	for _, row := range []struct {
		name, path, route string
		body              func(t *testing.T) map[string]any
		// want is the field the line names, empty for none of the five; dismissed and kept are
		// threads the request leaves dismissed and in the Inbox.
		want            string
		dismissed, kept []string
	}{
		{name: "items that dismiss two threads", path: marksRoute, route: marksRoute, want: "inbox_dismissed=2",
			body:      func(t *testing.T) map[string]any { return items(dismiss(t, seed.first), dismiss(t, seed.second)) },
			dismissed: []string{seed.first, seed.second}},
		{name: "items that dismiss one thread and restore another", path: marksRoute, route: marksRoute, want: "inbox_dismissed=1",
			body:      func(t *testing.T) map[string]any { return items(dismiss(t, seed.other), restore(seed.first)) },
			dismissed: []string{seed.other}, kept: []string{seed.first}},
		{name: "items that only restore", path: marksRoute, route: marksRoute, want: "inbox_dismissed=0",
			body: func(*testing.T) map[string]any { return items(restore(seed.second)) },
			kept: []string{seed.second}},
		{name: "items that only move a read mark", path: marksRoute, route: marksRoute,
			body: func(t *testing.T) map[string]any {
				return items(map[string]any{"kind": "thread", "id": seed.document, "read_through": recordMark(t, database, &marks)})
			},
			kept: []string{seed.document}},
		{name: "one thread's own route that dismisses it", path: marksRoute + "/thread/" + seed.document, route: marksRoute + "/{kind}/{id}",
			want: "inbox_dismissed=1",
			body: func(t *testing.T) map[string]any {
				return map[string]any{"dismissed": true, "version": version(t, seed.document)}
			},
			dismissed: []string{seed.document}},
		{name: "the filter form that dismisses two threads", path: marksRoute, route: marksRoute, want: "inbox_dismissed=2",
			body: func(t *testing.T) map[string]any {
				return map[string]any{"filter": map[string]any{"project": []string{"TEST"}}, "set": map[string]any{"dismissed_through": recordMark(t, database, &marks)}}
			},
			dismissed: []string{seed.first, seed.second}},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := row.body(t)
			before := len(accessLines(t, logged))
			response := dispatchRequest(t, handler, http.MethodPatch, row.path, body, "alice")
			line := requestLineSince(t, logged, before, http.MethodPatch, row.route)
			if response.Code != http.StatusOK {
				t.Fatalf("PATCH %s: status=%d body=%s, want 200", row.path, response.Code, response.Body.String())
			}
			for _, thread := range row.dismissed {
				if at := threadDismissal(t, database, "alice", thread); at == nil {
					t.Fatalf("thread %s is in alice's Inbox after the request, want it dismissed", thread)
				}
			}
			for _, thread := range row.kept {
				if at := threadDismissal(t, database, "alice", thread); at != nil {
					t.Fatalf("thread %s is dismissed at %s after the request, want it in alice's Inbox", thread, at)
				}
			}
			requireDismissedFieldAlone(t, database, line, row.want, marks...)
		})
	}
}

// Each own write that dismisses its writer's thread names the count on its own line
// (inbox_dismissed): every write of ownDismissInventory that a drive reaches, a write that
// dismisses naming inbox_dismissed=1, an own close that dismissed none (closesNone) naming
// inbox_dismissed=0, and every other write, each comment and message among them, naming no such
// field. Beside them, a reply under an Agent row whose root holds no unread reply and one under a
// root that holds two each keep the row in the Inbox, read, and name no field; so does a person's
// reply in a thread nobody else wrote in, which is in no Inbox; and a reply in a Reply thread and
// one under an Agent row the person had already dismissed name none either and leave the thread
// dismissed: a person's own write never brings it back. An answer to an ask whose thread the
// person had already dismissed moves the mark to the answer and names 0: its thread was not in
// the Inbox. The write's line is the drive's last line of a request that is no read: a drive's
// seeding writes come before its write, and its Inbox reads are reads. No line carries an id or a
// text the test seeded.
func TestEachOwnWriteThatDismissesNamesItsCountOnItsLine(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	f := newOwnDismissFixture(t)
	type ownWriteRow struct {
		name  string
		drive func(*testing.T) ownWrite
		// want is the inbox_dismissed field the write's line names, and empty where it names
		// none.
		want string
		// keeps is a person's own reply, which leaves its thread in their Inbox, read.
		keeps bool
		// dismissedBefore is a row whose thread the person dismissed before the write, which
		// leaves it dismissed.
		dismissedBefore bool
	}
	var rows []ownWriteRow
	for _, row := range ownDismissInventory(f) {
		if row.drive == nil {
			continue
		}
		want := ""
		switch {
		case row.dismisses:
			want = "inbox_dismissed=1"
		case row.closesNone:
			want = "inbox_dismissed=0"
		}
		rows = append(rows, ownWriteRow{name: row.name, drive: row.drive, want: want, keeps: row.keeps})
	}
	rows = append(rows,
		ownWriteRow{name: "reply under an Agent row whose root holds no unread reply", keeps: true,
			drive: func(t *testing.T) ownWrite {
				root, answer := agentThread(t, f.handler, "btw", "Can you rerun the flaky job?", "Rerunning it.")
				read := dispatchRequest(t, f.handler, http.MethodPut, "/api/v1/me/agents/s1/state",
					map[string]any{"read_replies": []string{answer.ID}}, "alice")
				requireOwnWriteStatus(t, read, http.StatusOK)
				f.requireInboxThread(t, root.ID)
				if row := replyRow(t, getMyReplies(t, f.handler, "alice", "?kind=agent&state=inbox"), root.ID); row.Unread || row.UnreadCount != 0 {
					t.Fatalf("before alice's reply her Agent row is %#v, want no unread reply", row)
				}
				ownDismissAgentReplyAt(t, f.handler, "/api/v1/agents/s1/messages", answer.ID, "Thanks, it passed.", "")
				return ownWrite{person: "alice", rootID: root.ID, agent: true}
			}},
		ownWriteRow{name: "reply under an Agent row whose root holds two unread replies", keeps: true,
			drive: func(t *testing.T) ownWrite {
				root, first := agentThread(t, f.handler, "btw", "Can you check the canary?", "Checking it now.")
				requireOwnWriteStatus(t, replyTo(t, f.handler, root.ID, "The canary is green."), http.StatusCreated)
				if row := replyRow(t, getMyReplies(t, f.handler, "alice", "?kind=agent&state=inbox"), root.ID); !row.Unread || row.UnreadCount != 2 {
					t.Fatalf("before alice's reply her Agent row is %#v, want two unread replies", row)
				}
				ownDismissAgentReplyAt(t, f.handler, "/api/v1/agents/s1/messages", first.ID, "Thanks for both updates.", "")
				return ownWrite{person: "alice", rootID: root.ID, agent: true}
			}},
		ownWriteRow{name: "a person's reply in a thread nobody else wrote in",
			drive: func(t *testing.T) ownWrite {
				root := createThreadComment(t, f.handler, f.issue, map[string]any{"body": "Note to self: rerun the soak test."}, "alice")
				createThreadComment(t, f.handler, f.issue, map[string]any{"body": "The soak test passed.", "reply_to": root.ID}, "alice")
				return ownWrite{person: "alice", rootID: root.ID}
			}},
		ownWriteRow{name: "a person's reply in a Reply thread they had already dismissed", dismissedBefore: true,
			drive: func(t *testing.T) ownWrite {
				root := createThreadComment(t, f.handler, f.issue, map[string]any{"body": "Is the rollback rehearsed?"}, "alice")
				createThreadComment(t, f.handler, f.issue, map[string]any{"body": "Rehearsed on Monday.", "reply_to": root.ID}, "bob")
				f.requireInboxThread(t, root.ID)
				if dismissed := dismissRows(t, f.handler, f.database, "alice", inboxDismissReplyPrefix+root.ID); dismissed != 1 {
					t.Fatalf("alice's dismissal of %s changed %d threads, want 1", root.ID, dismissed)
				}
				createThreadComment(t, f.handler, f.issue, map[string]any{"body": "Good, then it can ship.", "reply_to": root.ID}, "alice")
				return ownWrite{person: "alice", rootID: root.ID}
			}},
		ownWriteRow{name: "a reply under an Agent row the person had already dismissed", dismissedBefore: true,
			drive: func(t *testing.T) ownWrite {
				root, answer := agentThread(t, f.handler, "btw", "Can you tag the release?", "Tagged it.")
				f.requireInboxThread(t, root.ID)
				if dismissed := dismissRows(t, f.handler, f.database, "alice", inboxDismissAgentPrefix+root.ID); dismissed != 1 {
					t.Fatalf("alice's dismissal of %s changed %d threads, want 1", root.ID, dismissed)
				}
				ownDismissAgentReplyAt(t, f.handler, "/api/v1/agents/s1/messages", answer.ID, "Thanks, I saw the tag.", "")
				return ownWrite{person: "alice", rootID: root.ID, agent: true}
			}},
		ownWriteRow{name: "an answer to an ask whose thread the person had already dismissed", want: "inbox_dismissed=0", dismissedBefore: true,
			drive: func(t *testing.T) ownWrite {
				ask := f.createAsk(t, "bob", "v1")
				f.seedAskWithReaderThread(t, f.issue, ask.ID)
				if dismissed := dismissRows(t, f.handler, f.database, "alice", inboxDismissReplyPrefix+ask.ID); dismissed != 1 {
					t.Fatalf("alice's dismissal of %s changed %d threads, want 1", ask.ID, dismissed)
				}
				answerAskForChange(t, f.handler, ask.ID, "alice", "Ship", nil)
				return f.answeredWrite(t, ask.ID)
			}},
	)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			logged := captureLog(t)
			written := row.drive(t)
			var line string
			for _, drove := range accessLines(t, logged) {
				if !slices.Contains(strings.Fields(drove), "method=GET") {
					line = drove
				}
			}
			if line == "" {
				t.Fatalf("the drive wrote no access-log line of a write:\n%s", strings.Join(accessLines(t, logged), "\n"))
			}
			if row.want == "" {
				requireNoInboxFields(t, line, "inbox_dismissed")
			} else {
				requireInboxFields(t, line, row.want)
			}
			// The write is the person's own where it dismisses, keeps or meets a dismissed thread;
			// an own close that dismissed none can be another person's (carol's answer), whose
			// drive names the thread of the person it leaves alone.
			if row.want == "inbox_dismissed=1" || row.keeps || row.dismissedBefore {
				if fields := strings.Fields(line); !slices.Contains(fields, "caller_kind=user") || !slices.Contains(fields, "caller="+written.person) {
					t.Fatalf("the drive's last write is not %s's own: %s", written.person, line)
				}
			}
			switch {
			case row.dismissedBefore:
				if mark := projectedDismissal(t, f.database, written); mark == nil ||
					slices.Contains(threadsInState(t, f.handler, written.person, myRepliesStateInbox), written.rootID) {
					t.Errorf("%s's own write brought %s back into the Inbox (mark %v), want it still dismissed", written.person, written.rootID, mark)
				}
			case row.want == "inbox_dismissed=1":
				requireOwnDismissal(t, f, written)
			case row.keeps:
				requireOwnReplyKeeps(t, f, written)
			default:
				requireNoOwnDismissal(t, f, written)
			}
			requireNoInboxFields(t, line, inboxFieldNames[1:]...)
			requireLineCarriesNoSeededText(t, f.database, line)
		})
	}
}

// The replies read names on its line the state it read and its page: inbox_state=unread
// inbox_page=first with no state; inbox and first for state=inbox; inbox and next for
// state=inbox&offset=1; dismissed and first for state=dismissed; dismissed and next for
// state=dismissed from the first page's next_cursor; and dismissed and first for an empty
// cursor=. A state the route refuses (400), a read nobody signed in sent (401) and a read by a
// person-scope agent token (200, caller_kind=token) name none of the Inbox fields. No line
// carries the cursor, its thread id or a text the seed wrote.
func TestTheRepliesReadNamesItsStateAndPage(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "PAGE", "A page of dismissed threads", "A spec")
	// One dismissed thread more than a Dismissed page holds, so the first page answers the
	// next_cursor the second page reads from.
	shape := &dismissedScaleShape{handler: handler, database: database, issue: issue.Key}
	dismissedScaleCommentPairs(t, shape, dismissedScalePileLabel, myRepliesDismissedPage+1, dismissedScalePileAge)
	markDismissedScaleThreads(t, shape, myRepliesDismissedPage+1)
	token := mintPersonalToken(t, handler, "alice", "inbox reader", []string{model.ScopePerson}).Token
	const route = "/api/v1/me/replies"
	var cursor string
	logged := captureLog(t)
	for _, row := range []struct {
		name   string
		query  func() string
		login  string
		bearer bool
		status int
		// first marks the first Dismissed page, whose next_cursor a later row reads from.
		first bool
		// caller is the caller_kind field the line names, and want the Inbox fields, none where
		// it is nil.
		caller string
		want   []string
	}{
		{name: "no state", query: func() string { return "" }, login: "alice", status: http.StatusOK,
			caller: "caller_kind=user", want: []string{"inbox_state=unread", "inbox_page=first"}},
		{name: "state=inbox", query: func() string { return "?state=inbox" }, login: "alice", status: http.StatusOK,
			caller: "caller_kind=user", want: []string{"inbox_state=inbox", "inbox_page=first"}},
		{name: "state=inbox past an offset", query: func() string { return "?state=inbox&offset=1" }, login: "alice", status: http.StatusOK,
			caller: "caller_kind=user", want: []string{"inbox_state=inbox", "inbox_page=next"}},
		{name: "state=dismissed", query: func() string { return "?state=dismissed" }, login: "alice", status: http.StatusOK, first: true,
			caller: "caller_kind=user", want: []string{"inbox_state=dismissed", "inbox_page=first"}},
		{name: "state=dismissed from the first page's cursor", query: func() string { return "?state=dismissed&cursor=" + url.QueryEscape(cursor) },
			login: "alice", status: http.StatusOK, caller: "caller_kind=user", want: []string{"inbox_state=dismissed", "inbox_page=next"}},
		{name: "state=dismissed with an empty cursor", query: func() string { return "?state=dismissed&cursor=" }, login: "alice", status: http.StatusOK,
			caller: "caller_kind=user", want: []string{"inbox_state=dismissed", "inbox_page=first"}},
		{name: "a state that is none of the three", query: func() string { return "?state=bogus" }, login: "alice", status: http.StatusBadRequest,
			caller: "caller_kind=user"},
		{name: "nobody signed in", query: func() string { return "?state=inbox" }, status: http.StatusUnauthorized,
			caller: "caller_kind=anonymous"},
		{name: "a person-scope agent token", query: func() string { return "?state=inbox" }, bearer: true, status: http.StatusOK,
			caller: "caller_kind=token"},
	} {
		t.Run(row.name, func(t *testing.T) {
			target := route + row.query()
			before := len(accessLines(t, logged))
			var response *httptest.ResponseRecorder
			if row.bearer {
				response = tokenRequest(t, handler, http.MethodGet, target, nil, token, "")
			} else {
				response = dispatchRequest(t, handler, http.MethodGet, target, nil, row.login)
			}
			line := requestLineSince(t, logged, before, http.MethodGet, route)
			if response.Code != row.status {
				t.Fatalf("GET %s: status=%d body=%s, want %d", target, response.Code, response.Body.String(), row.status)
			}
			if !slices.Contains(strings.Fields(line), row.caller) {
				t.Fatalf("the request line names no %s: %s", row.caller, line)
			}
			if row.first {
				page := decodeBody[displaymodel.MyRepliesResponse](t, response)
				if len(page.Rows) != myRepliesDismissedPage || page.NextCursor == "" {
					t.Fatalf("the first Dismissed page answered %d rows and next_cursor %q, want %d rows and a cursor",
						len(page.Rows), page.NextCursor, myRepliesDismissedPage)
				}
				cursor = page.NextCursor
			}
			if row.want == nil {
				requireNoInboxFields(t, line)
			} else {
				requireInboxFields(t, line, row.want...)
				requireNoInboxFields(t, line, "inbox_dismissed")
			}
			at, thread, _ := strings.Cut(cursor, ",")
			requireLineCarriesNoSeededText(t, database, line, cursor, at, thread)
		})
	}
}

// Both Inbox reads name on their lines how many of the rows they answered carry an approval gate
// (inbox_gated) and how many are comments quoting document text (inbox_quoted). GET /api/v1/inbox
// over three open asks - one on an issue, one on another issue anchored to its spec's text, one on
// a project document - names inbox_gated=2 and inbox_quoted=0, since it answers asks alone; GET
// /api/v1/me/replies?state=inbox over three threads bob replied to alice in - a plain comment
// thread on the first issue, a comment anchored to the second issue's spec, a comment thread on
// the project document - names inbox_gated=2 and inbox_quoted=1. Each count is held against the
// rows the route answered, and an empty Inbox names 0 for both on each route. No line carries an
// id or a text the test seeded.
func TestTheInboxReadsNameTheirGatedAndQuotedRows(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	handler, database := newTestHandlerWithStore(t)
	logged := captureLog(t)
	const asksRoute, repliesRoute = "/api/v1/inbox", "/api/v1/me/replies"
	read := func(t *testing.T, route, query string) (*httptest.ResponseRecorder, string) {
		t.Helper()
		before := len(accessLines(t, logged))
		response := dispatchRequest(t, handler, http.MethodGet, route+query, nil, "alice")
		line := requestLineSince(t, logged, before, http.MethodGet, route)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s%s: status=%d body=%s, want 200", route, query, response.Code, response.Body.String())
		}
		requireLineCarriesNoSeededText(t, database, line)
		return response, line
	}
	t.Run("an empty Inbox's asks", func(t *testing.T) {
		response, line := read(t, asksRoute, "")
		if rows := gateRows(t, response, asksRoute); len(rows) != 0 {
			t.Fatalf("GET %s answered %d asks on a server nobody asked anything on", asksRoute, len(rows))
		}
		requireInboxFields(t, line, "inbox_gated=0", "inbox_quoted=0")
		requireNoInboxFields(t, line, "inbox_dismissed", "inbox_state", "inbox_page")
	})
	t.Run("an empty Inbox's threads", func(t *testing.T) {
		response, line := read(t, repliesRoute, "?state=inbox")
		if page := decodeBody[displaymodel.MyRepliesResponse](t, response); len(page.Rows) != 0 {
			t.Fatalf("GET %s?state=inbox answered %d threads on a server nobody wrote on", repliesRoute, len(page.Rows))
		}
		requireInboxFields(t, line, "inbox_gated=0", "inbox_quoted=0")
	})

	plain := createInteractionIssue(t, handler, "PLAIN", "A plain issue", "A spec")
	quoted := createInteractionIssue(t, handler, "QUOTE", "A quoted issue", "The quick brown fox jumps over the lazy dog.")
	document := createProjectDocument(t, handler, "PLAIN", "Runbook", "# Runbook\n\nStep one.\n")
	anchored := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+quoted.Key+"/asks", map[string]any{
		"anchor": map[string]string{"artifact": "spec", "quote": "brown fox"}, "question": "What does the fox stand for?", "actor": sessionActor(),
	})
	requireGateStatus(t, anchored, http.StatusCreated)
	plainAsk := createIssueAsk(t, handler, plain.Key, "Is the plain issue ready?")
	documentAsk := createSnoozeAsk(t, handler, "/api/v1/artifacts/"+document.ID+"/asks", "Is step one current?")
	// Each ask, and whether its row carries its issue's approval gate.
	asks := map[string]bool{plainAsk: true, decodeBody[model.Ask](t, anchored).ID: true, documentAsk: false}
	thread := func(path string, root map[string]any) string {
		opened := ownDismissComment(t, handler, path, root, "alice")
		ownDismissComment(t, handler, path, map[string]any{"body": "Bob has looked.", "reply_to": opened.ID}, "bob")
		return opened.ID
	}
	plainThread := thread("/api/v1/issues/"+plain.Key+"/comments", map[string]any{"body": "Is the plain issue on track?"})
	quotedThread := thread("/api/v1/issues/"+quoted.Key+"/comments", map[string]any{
		"body": "Which dog is lazy?", "anchor": map[string]any{"artifact": "spec", "quote": "lazy dog"},
	})
	documentThread := thread("/api/v1/artifacts/"+document.ID+"/comments", map[string]any{"body": "Does step one still hold?"})
	// Each thread, and whether its row carries its issue's approval gate and quotes document text.
	type threadRow struct{ gated, quoted bool }
	threads := map[string]threadRow{plainThread: {gated: true}, quotedThread: {gated: true, quoted: true}, documentThread: {}}

	t.Run("three open asks", func(t *testing.T) {
		response, line := read(t, asksRoute, "")
		rows := gateRows(t, response, asksRoute)
		if len(rows) != len(asks) {
			t.Fatalf("GET %s answered %d asks, want %d", asksRoute, len(rows), len(asks))
		}
		gated := 0
		for _, row := range rows {
			want, held := asks[row.ID]
			if !held || (row.Gate != nil) != want {
				t.Fatalf("GET %s answered ask %s with approval_gate %s, want the gate %t", asksRoute, row.ID, row.Gate, want)
			}
			if row.Gate != nil {
				gated++
			}
		}
		if gated != 2 {
			t.Fatalf("GET %s answered %d asks that carry an approval gate, want 2", asksRoute, gated)
		}
		requireInboxFields(t, line, "inbox_gated=2", "inbox_quoted=0")
		requireNoInboxFields(t, line, "inbox_dismissed", "inbox_state", "inbox_page")
	})
	t.Run("three threads", func(t *testing.T) {
		response, line := read(t, repliesRoute, "?state=inbox")
		page := decodeBody[displaymodel.MyRepliesResponse](t, response)
		if len(page.Rows) != len(threads) {
			t.Fatalf("GET %s?state=inbox answered %d threads, want %d", repliesRoute, len(page.Rows), len(threads))
		}
		gated, quoted := 0, 0
		for _, row := range page.Rows {
			want, held := threads[row.ThreadID]
			isGated, isQuoted := len(row.ApprovalGate) > 0, row.Kind == "comment" && row.Anchor != nil
			if !held || isGated != want.gated || isQuoted != want.quoted {
				t.Fatalf("GET %s?state=inbox answered thread %s of kind %s with gate %t and anchor %t, want %+v",
					repliesRoute, row.ThreadID, row.Kind, isGated, row.Anchor != nil, want)
			}
			if isGated {
				gated++
			}
			if isQuoted {
				quoted++
			}
		}
		if gated != 2 || quoted != 1 {
			t.Fatalf("GET %s?state=inbox answered %d gated and %d quoted threads, want 2 and 1", repliesRoute, gated, quoted)
		}
		requireInboxFields(t, line, "inbox_gated=2", "inbox_quoted=1")
		requireNoInboxFields(t, line, "inbox_dismissed")
	})
}

// A marks request that asks to dismiss and dismisses no thread names inbox_dismissed=0 on its
// line, as a dismiss that dismisses none does. PATCH /api/v2/me/marks naming the Agent row the
// person had already dismissed, and the single-item route that dismisses that row again, each
// answer 200 and change nothing, and each line names inbox_dismissed=0, not no field.
func TestAMarksRequestThatAsksToDismissAndDismissesNoneNamesZero(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	seed := seedInboxRead(t)
	handler, database := seed.handler, seed.database
	agentRow := inboxDismissAgentPrefix + seed.agent
	if dismissed := dismissRows(t, handler, database, "alice", agentRow); dismissed != 1 {
		t.Fatalf("alice's dismissal of her Agent row changed %d threads, want 1", dismissed)
	}
	again := map[string]any{"dismissed": true, "newest_reply": seed.agentReply, "unread_replies": []string{}}
	const marksRoute = "/api/v2/me/marks"
	logged := captureLog(t)
	for _, row := range []struct {
		name, path, route string
		body              map[string]any
	}{
		{name: "items that dismiss the Agent row already dismissed", path: marksRoute, route: marksRoute,
			body: map[string]any{"items": []map[string]any{
				{"kind": "message", "id": seed.agent, "dismissed": true, "newest_reply": seed.agentReply, "unread_replies": []string{}},
			}}},
		{name: "the Agent row's own route that dismisses it again", path: marksRoute + "/message/" + seed.agent,
			route: marksRoute + "/{kind}/{id}", body: again},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(accessLines(t, logged))
			response := dispatchRequest(t, handler, http.MethodPatch, row.path, row.body, "alice")
			line := requestLineSince(t, logged, before, http.MethodPatch, row.route)
			if response.Code != http.StatusOK {
				t.Fatalf("PATCH %s: status=%d body=%s, want 200", row.path, response.Code, response.Body.String())
			}
			if at := agentThreadDismissal(t, database, "alice", seed.agent); at == nil {
				t.Fatalf("alice's Agent row %s is back in her Inbox after the request, want it still dismissed", seed.agent)
			}
			requireDismissedFieldAlone(t, database, line, "inbox_dismissed=0")
		})
	}
}

// An own answer that waited for a restore of its thread names the dismissal it then wrote: its line
// names inbox_dismissed=1, and the thread is dismissed at the answer's moment. Alice has dismissed
// the thread of an ask on an issue, and a restore of it, through POST /api/v1/me/inbox/dismiss and
// through the filter form of PATCH /api/v2/me/marks, is held before its commit: the test holds the
// owner lock of the issue's project, which the restore takes for the thread's event only once it
// has cleared the thread's mark (commitInboxMarks). Her answer then waits before its dismissal
// statement, on the issue's owner lock, which the restore holds shared; the wait is read off the
// answer's own backend (oneConnectionHandler). Once the restore commits, the answer dismisses the
// thread the restore put back, and the restore's own line names inbox_dismissed=0. No line carries
// an id or a text the test seeded.
func TestAnOwnAnswerThatWaitedForARestoreNamesTheDismissalItWrote(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	const project = "RSTR"
	for _, row := range []struct {
		name, method, route string
		// body is the restore's, which puts back the ask's thread it is given, and restored how
		// many threads the restore answers it changed.
		body     func(thread string) map[string]any
		restored func(*testing.T, *httptest.ResponseRecorder) int
	}{
		{name: "a restore through the dismiss route", method: http.MethodPost, route: "/api/v1/me/inbox/dismiss",
			body: func(thread string) map[string]any {
				return map[string]any{"threads": []string{inboxDismissReplyPrefix + thread}, "restore": true}
			},
			restored: dismissedBy},
		{name: "a restore through the marks route's filter form", method: http.MethodPatch, route: "/api/v2/me/marks",
			body: func(string) map[string]any { return map[string]any{"set": map[string]any{"dismissed": false}} },
			restored: func(t *testing.T, response *httptest.ResponseRecorder) int {
				return decodeBody[markUpdatesV2](t, response).Updated
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			live := true
			var sent []map[string]any
			listener := sessionListener(t, &live, &sent)
			testcleanup.Add(t, listener.Close)
			handler, database, deps := newTestServer(t, testServerOptions{envoyURL: listener.URL})
			issue := createInteractionIssue(t, handler, project, "Restores beside own answers", "A spec")
			assignIssue(t, handler, issue.Key, "bob")
			f := &ownDismissFixture{handler: handler, database: database, issue: issue.Key}
			ask := f.createAsk(t, "bob", "v1")
			f.seedAskWithReaderThread(t, issue.Key, ask.ID)
			if dismissed := dismissRows(t, handler, database, "alice", inboxDismissReplyPrefix+ask.ID); dismissed != 1 {
				t.Fatalf("alice's dismissal of the ask's thread changed %d threads, want 1", dismissed)
			}
			restoreHandler, restorePID := heldDismissalHandler(t, deps)
			answerHandler, answerPID := oneConnectionHandler(t, deps)

			hold := beginGateHold(t, database, "the project's owner lock")
			if err := store.LockOwner(t.Context(), hold.tx, store.ProjectOwner(project)); err != nil {
				t.Fatalf("hold %s's owner lock: %v", project, err)
			}
			logged := captureLog(t)
			restore := serveRequest(t, restoreHandler, row.method, row.route, row.body(ask.ID), "alice")
			if response, early := storetest.WaitForQueuedBehind(t, hold.tx, restorePID, restore); early {
				t.Fatalf("the restore answered %d %s before it queued behind %s's owner lock", response.Code, response.Body.String(), project)
			}
			answer := serveRequest(t, answerHandler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer",
				map[string]any{"selected": []string{"Ship"}, "expected_edited_at": ask.EditedAt}, "alice")
			if response, early := storetest.WaitForQueuedBehind(t, hold.tx, answerPID, answer); early {
				t.Fatalf("the answer answered %d %s before it queued behind the restore", response.Code, response.Body.String())
			}
			requireWaitsOnBackend(t, hold, answerPID, restorePID, "advisory", "the answer")
			hold.release()

			restoreAnswer := awaitResponse(t, restore)
			if restoreAnswer.Code != http.StatusOK {
				t.Fatalf("the restore: status=%d body=%s, want 200", restoreAnswer.Code, restoreAnswer.Body.String())
			}
			if changed := row.restored(t, restoreAnswer); changed != 1 {
				t.Fatalf("the restore answered it changed %d threads, want 1: the ask's thread", changed)
			}
			requireOwnWriteStatus(t, awaitResponse(t, answer), http.StatusOK)

			requireDismissedFieldAlone(t, database, oneRouteLine(t, logged, row.method, row.route), "inbox_dismissed=0")
			requireDismissedFieldAlone(t, database,
				oneRouteLine(t, logged, http.MethodPost, "/api/v1/asks/{id}/answer"), "inbox_dismissed=1")
			requireOwnDismissal(t, f, f.answeredWrite(t, ask.ID))
		})
	}
}

// A Dismiss that waited for the person's own reply under its Agent row names its dismissal, and the
// reply names nothing: the reply marks the row's replies read and leaves the row in the Inbox. The
// test holds the session reply alice answers `for update`: her reply takes the thread's root `for
// update`, for its read marks, and then waits at its insert, whose foreign key takes that parent. A
// Dismiss of the root, through POST /api/v1/me/inbox/dismiss and through the filter form of PATCH
// /api/v2/me/marks, then waits at the root on the reply's transaction id
// (inboxDismissLockAgentRoots). Each wait is read off the request's own backend
// (oneConnectionHandler, heldDismissalHandler). Once the test lets go, the reply commits and its
// line names no Inbox field, and the Dismiss passes its check and takes the row out of the Inbox
// at its own moment, later than the reply's: it answers that it changed the thread, and its line
// names inbox_dismissed=1. The filter form's dismissed_through is read once the reply has queued,
// so it is later than the reply's moment. No line carries an id or a text the test seeded.
func TestADismissThatWaitedForAnOwnReplyNamesItsDismissal(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	for _, row := range []struct {
		name, method, route string
		// draw reads, before the reply starts, what the Dismiss of the Agent row root names
		// carries, and answers how to build its body once the reply has queued, adding to marks
		// each mark the body sends, which no line may carry.
		draw func(t *testing.T, database *store.Store, root string) func(t *testing.T, marks *[]string) map[string]any
		// dismissed is how many threads the Dismiss answers it changed.
		dismissed func(*testing.T, *httptest.ResponseRecorder) int
	}{
		{name: "the dismiss route", method: http.MethodPost, route: "/api/v1/me/inbox/dismiss",
			draw: func(t *testing.T, database *store.Store, root string) func(*testing.T, *[]string) map[string]any {
				body := dismissBody(t, database, "alice", []string{inboxDismissAgentPrefix + root})
				return func(*testing.T, *[]string) map[string]any { return body }
			},
			dismissed: dismissedBy},
		{name: "the marks route's filter form", method: http.MethodPatch, route: "/api/v2/me/marks",
			draw: func(_ *testing.T, database *store.Store, _ string) func(*testing.T, *[]string) map[string]any {
				return func(t *testing.T, marks *[]string) map[string]any {
					return map[string]any{"set": map[string]any{"dismissed_through": recordMark(t, database, marks)}}
				}
			},
			dismissed: func(t *testing.T, response *httptest.ResponseRecorder) int {
				return decodeBody[markUpdatesV2](t, response).Updated
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			live := true
			var sent []map[string]any
			listener := sessionListener(t, &live, &sent)
			testcleanup.Add(t, listener.Close)
			handler, database, deps := newTestServer(t, testServerOptions{envoyURL: listener.URL})
			root, sessionReply := agentThread(t, handler, "btw", "Can you tag the release?", "Tagged it.")
			body := row.draw(t, database, root.ID)
			agentHandler, agentPID := oneConnectionHandler(t, deps)
			dismissHandler, dismissPID := heldDismissalHandler(t, deps)

			hold := holdGateRow(t, database, "the session reply alice answers",
				"select 1 from messages where id = $1 for update", sessionReply.ID)
			logged := captureLog(t)
			agentReply := startOwnAgentReply(t, agentHandler, sessionReply.ID)
			if response, early := storetest.WaitForQueuedBehind(t, hold.tx, agentPID, agentReply); early {
				t.Fatalf("the reply under the Agent row answered %d %s before it queued behind its parent", response.Code, response.Body.String())
			}
			var marks []string
			dismiss := serveRequest(t, dismissHandler, row.method, row.route, body(t, &marks), "alice")
			if response, early := storetest.WaitForQueuedBehind(t, hold.tx, dismissPID, dismiss); early {
				t.Fatalf("the Dismiss answered %d %s before it queued behind the reply", response.Code, response.Body.String())
			}
			requireWaitsOnBackend(t, hold, dismissPID, agentPID, "transactionid", "the Dismiss")
			hold.release()

			agentAnswer := awaitResponse(t, agentReply)
			requireOwnWriteStatus(t, agentAnswer, http.StatusCreated)
			written := decodeBody[model.Message](t, agentAnswer)
			dismissAnswer := awaitResponse(t, dismiss)
			requireOwnWriteStatus(t, dismissAnswer, http.StatusOK)
			if changed := row.dismissed(t, dismissAnswer); changed != 1 {
				t.Fatalf("the Dismiss answered it changed %d threads, want 1: the Agent row", changed)
			}
			if mark := agentThreadDismissal(t, database, "alice", root.ID); mark == nil || !mark.After(written.CreatedAt) {
				t.Fatalf("alice's Agent row is dismissed at %v after the Dismiss committed, want later than the reply's moment %s",
					mark, written.CreatedAt)
			}

			requireDismissedFieldAlone(t, database,
				oneRouteLine(t, logged, http.MethodPost, "/api/v1/agents/{session_id}/messages"), "")
			requireDismissedFieldAlone(t, database, oneRouteLine(t, logged, row.method, row.route), "inbox_dismissed=1", marks...)
		})
	}
}

// A Dismiss of an Agent row that waited at the row's root for another Dismiss of it names no
// dismissal on its line, though it answers that it changed the row: the first Dismiss took the row
// out of the Inbox, and the second only moved the row's mark to its own later moment
// (inboxDismissMarkAgentThreads). The first Dismiss names a Reply thread beside the Agent row and
// is held at that thread's row (holdGateThread) once it holds the Agent row's root; the second,
// naming the Agent row alone, waits at that root. Once the test lets go, the first names
// inbox_dismissed=2 and the second inbox_dismissed=0. No line carries an id or a text the test
// seeded.
func TestADismissThatWaitedForAnotherDismissOfItsRowNamesNoDismissal(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	seed := seedHeldInboxRead(t)
	first := dismissBody(t, seed.database, "alice", []string{
		inboxDismissReplyPrefix + seed.document, inboxDismissAgentPrefix + seed.agent,
	})
	second := dismissBody(t, seed.database, "alice", []string{inboxDismissAgentPrefix + seed.agent})
	held := holdGateThread(t, seed.database, seed.document)
	logged := captureLog(t)
	firstAnswer := serveRequest(t, seed.handler, http.MethodPost, "/api/v1/me/inbox/dismiss", first, "alice")
	// When the first Dismiss queues on the Reply thread's row, it already holds the Agent root.
	storetest.WaitForStatementBehind(t, seed.database, held.tx, inboxReadLockThreads)
	secondAnswer := serveRequest(t, seed.handler, http.MethodPost, "/api/v1/me/inbox/dismiss", second, "alice")
	awaitWaitersBehind(t, held.tx, 2, "both Dismisses", "the Reply thread's row", func() {
		select {
		case response := <-firstAnswer:
			t.Fatalf("the first Dismiss answered %d %s before the second queued behind it", response.Code, response.Body.String())
		case response := <-secondAnswer:
			t.Fatalf("the second Dismiss answered %d %s without queuing at the root the first holds", response.Code, response.Body.String())
		default:
		}
	})
	held.release()

	for _, answer := range []struct {
		what     string
		response <-chan *httptest.ResponseRecorder
		changed  int
	}{{"the first Dismiss", firstAnswer, 2}, {"the second Dismiss", secondAnswer, 1}} {
		response := awaitResponse(t, answer.response)
		requireOwnWriteStatus(t, response, http.StatusOK)
		if changed := dismissedBy(t, response); changed != answer.changed {
			t.Fatalf("%s answered it changed %d threads, want %d", answer.what, changed, answer.changed)
		}
	}
	lines := routeLines(t, logged, http.MethodPost, "/api/v1/me/inbox/dismiss")
	if len(lines) != 2 {
		t.Fatalf("%d access-log lines name the dismiss route, want 2:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	var named []string
	for _, line := range lines {
		named = append(named, fieldsNamed(line, "inbox_dismissed")...)
		requireNoInboxFields(t, line, inboxFieldNames[1:]...)
		requireLineCarriesNoSeededText(t, seed.database, line)
	}
	slices.Sort(named)
	if !slices.Equal(named, []string{"inbox_dismissed=0", "inbox_dismissed=2"}) {
		t.Errorf("the two Dismisses name %q, want inbox_dismissed=2 for the first and inbox_dismissed=0 for the second", named)
	}
}

// heldDismissalHandler is oneConnectionHandler for a dismissal or a restore the test holds behind
// a lock: its server bounds the dismissal's statements by pastTheRun (server.inboxStatementBound),
// as seedHeldInboxRead's server does, since Postgres counts the production bound from the moment
// the request queues, and a loaded machine that took ten seconds over the steps the test takes
// meanwhile would answer a correct run 500.
func heldDismissalHandler(t *testing.T, deps Deps) (http.Handler, uint32) {
	t.Helper()
	callStore, pid := oneConnectionStore(t, deps)
	deps.Store = callStore
	mux := http.NewServeMux()
	served := register(mux, t.Context(), deps)
	served.inboxStatementBound = pastTheRun
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
	return mux, pid
}

// requireWaitsOnBackend fails t unless backend pid, the one connection of the request what names,
// waits for a lock of locktype that the backend holder holds (pg_blocking_pids): the lock at which
// that request waits for holder's transaction to end. It reads pg_locks through hold's own
// connection, as storetest.QueuedBehind does, and where pid waits elsewhere it names what pid
// waits for (storetest.LockWaitsOf).
func requireWaitsOnBackend(t *testing.T, hold gateHold, pid, holder uint32, locktype, what string) {
	t.Helper()
	var waits bool
	if err := hold.tx.QueryRow(t.Context(), `
		select exists (
			select 1 from pg_locks
			where pid = $1 and not granted and locktype = $2 and $3 = any(pg_blocking_pids(pid))
		)`, pid, locktype, holder).Scan(&waits); err != nil {
		t.Fatalf("read the lock %s's backend %d waits for: %v", what, pid, err)
	}
	if !waits {
		waiting, err := storetest.LockWaitsOf(t.Context(), hold.tx, pid)
		t.Fatalf("%s's backend %d waits for %s (err %v), want a %s lock backend %d holds",
			what, pid, waiting, err, locktype, holder)
	}
}

// A socket that outlives its request resolves its caller again on every heartbeat, and that
// resolution names no one on the line: a shared-token bearer's re-resolution would otherwise
// replace the session the socket was admitted as with a nameless shared token. The socket stays
// open until ten of those resolutions have returned, so the line is written after them. The
// heartbeats are the server's own, at the production interval, on the server's clock: a fake the
// handler moves through ten of them (driveHeartbeats), each only once the socket has armed it.
func TestASocketsHeartbeatLeavesTheSessionItWasAdmittedAs(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	logged, logger := serverLog()
	_, _, deps := newTestServer(t, testServerOptions{clock: fake, logger: logger})
	served := directServer(deps)
	heartbeat := deps.StreamHeartbeat
	var resolved atomic.Int32
	stillResolves := func(r *http.Request) error {
		defer resolved.Add(1)
		return served.callerStillResolves(r)
	}
	socket := accesslog.HandlerOn("/ws/live", served.whileCallerResolves(stillResolves, func(w http.ResponseWriter, r *http.Request) {
		accesslog.Note(r.Context(), accesslog.KindSharedToken, "")
		accesslog.Note(r.Context(), accesslog.KindSession, "session-0123456789abcdef")
		// The socket arms its next heartbeat as each one fires, before it resolves its caller
		// again, so the eleventh seen armed proves the tenth fired; its resolution is waited for
		// on its own.
		driveHeartbeats(t, fake, opened.Add(heartbeat), 10, heartbeat, 1)
		testwait.Until(t, "ten heartbeats to resolve the socket's caller again (the resolutions returned)", func() (int32, bool) {
			if r.Context().Err() != nil {
				t.Fatalf("the socket closed after %d heartbeat resolutions: %v", resolved.Load(), context.Cause(r.Context()))
			}
			n := resolved.Load()
			return n, n >= 10
		})
	}), nil, logger)
	request := httptest.NewRequest(http.MethodGet, "/ws/live", nil)
	request.Header.Set("Authorization", "Bearer agent-token")
	socket.ServeHTTP(httptest.NewRecorder(), request)

	lines := accessLines(t, logged)
	if len(lines) != 1 {
		t.Fatalf("one socket wrote %d access-log lines:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for _, want := range []string{`caller_kind=session`, `caller=session-0123456789abcdef`} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("access-log line %q does not carry %q", lines[0], want)
		}
	}
}

// A list read with a routed issue reads the listener's session list, and its line says how long
// that took as roster_wait_ms. The stored copy is stale at every read (a TTL of zero), so the read
// waits on a fetch from a listener that answers 40 ms late, and its roster_wait_ms is at least
// that. A list with no routed issue reads no roster, and its line carries 0 there. Both lines
// count the statements their reads ran.
func TestAListReadsLineNamesItsWaitForTheListenersSessions(t *testing.T) {
	t.Parallel()
	const late = 40 * time.Millisecond
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		testwait.Pause(late)
		_, _ = w.Write([]byte(`[{"session_id":"ses-sre","title":"worker","roles":["sre"]}]`))
	}))
	testcleanup.Add(t, listener.Close)
	// The listener client's window and the roster read's timeout run on the wall clock, and the row
	// needs neither to end it: both are set past the run, out of reach on any machine.
	logged, logger := serverLog()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, envoyTimeout: pastTheRun, logger: logger})
	served.rosters.ttl, served.rosters.silenceTTL, served.rosters.timeout = 0, 0, pastTheRun
	key := routedIssueKey(t, handler, "role:sre")
	seedTestProject(t, database)
	before := len(accessLines(t, logged))

	routed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST", nil, "alice")
	if routed.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues?project=TEST = %d: %s", routed.Code, routed.Body.String())
	}
	rows := decodeBody[[]routedIssue](t, routed)
	row := slices.IndexFunc(rows, func(issue routedIssue) bool { return issue.Key == key })
	if row < 0 || reachText(rows[row].RouteStatus, rows[row].RouteHolder) != "live ses-sre" {
		t.Fatalf("the list of TEST reads %+v, want %s live ses-sre: the read did not read the listener's answer", rows, key)
	}
	unrouted := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=ACCESS", nil, "alice")
	if unrouted.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues?project=ACCESS = %d: %s", unrouted.Code, unrouted.Body.String())
	}

	lines := accessLines(t, logged)[before:]
	if len(lines) != 2 {
		t.Fatalf("two requests wrote %d access-log lines:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	if read := accesslogtest.Timings(t, lines[0]); read[3] < late.Milliseconds() || read[1] == 0 {
		t.Errorf("the routed list's db_ms, db_calls, db_wait_ms and roster_wait_ms = %v, want a roster_wait_ms of at least the listener's %d ms and statements counted", read, late.Milliseconds())
	}
	if read := accesslogtest.Timings(t, lines[1]); read[3] != 0 || read[1] == 0 {
		t.Errorf("the unrouted list's db_ms, db_calls, db_wait_ms and roster_wait_ms = %v, want a roster_wait_ms of 0 and statements counted", read)
	}
}

func seedTestProject(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('ACCESS', 'Access', 'alice')`); err != nil {
		t.Fatalf("seed project: %v", err)
	}
}

// searchKeyShape is the shape the search_key a request line names must have: 16 hex characters.
var searchKeyShape = regexp.MustCompile(`^[0-9a-f]{16}$`)

// sendSearch sends a search on path with query as alice, with the display-trees header when
// trees, and answers the one request line it wrote and the search_key that line names, which
// must be 16 hex characters. A search that is not answered 200, that writes no line or more than
// one, or whose line names no key fails the test, and so does a search with as_of that is not
// answered at a cut (Dispatch-As-Of).
func sendSearch(t *testing.T, handler http.Handler, logged *logBuffer, path string, query url.Values, trees bool) (line, key string) {
	t.Helper()
	before := len(accessLines(t, logged))
	request := aliceSearch(context.Background(), path, query.Encode())
	if trees {
		request.Header.Set(displayTreesHeader, "1")
	}
	response := httptest.NewRecorder()
	// The shared wait bounds the search. Where a row holds the server's clock, the embedding's
	// bound never ends, and where a row sets the fallback's budget past the run, the fallback's
	// never does, so a search that stalls there fails here by name, before the binary's deadline.
	testwait.Returns(t, "the search of "+path+" to answer", func() { handler.ServeHTTP(response, request) })
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s?%s = %d: %s", path, query.Encode(), response.Code, response.Body.String())
	}
	if query.Has(asOfParameter) && response.Header().Get(contracts.DispatchAsOfHeader) == "" {
		t.Fatalf("GET %s?%s was answered with no %s, so not at a cut", path, query.Encode(), contracts.DispatchAsOfHeader)
	}
	lines := accessLines(t, logged)[before:]
	if len(lines) != 1 {
		t.Fatalf("GET %s?%s wrote %d request lines, want one:\n%s", path, query.Encode(), len(lines), strings.Join(lines, "\n"))
	}
	key, found := horizontest.Field(lines[0], "search_key")
	if !found {
		t.Fatalf("the request line of GET %s?%s names no search_key: %s", path, query.Encode(), lines[0])
	}
	if !searchKeyShape.MatchString(key) {
		t.Fatalf("the request line of GET %s?%s names search_key=%q, want 16 hex characters: %s", path, query.Encode(), key, lines[0])
	}
	return lines[0], key
}

// searchNormalizedRequest is the normalized request searchRequestKey hashes for query, written
// here from the parameters as D5 and the README's search_key list them, not by the server's own
// code, for a search that names no updated_since or from, kind, limit or offset and asks for no
// display trees: twelve members, the last its as_of, the cut in RFC 3339 UTC to the microsecond
// as a cut holds it, or empty for a search of the present. A /api/v2 search that names two or
// more project values or a to carries two more: those projects in the order asked, each once,
// its project member then empty, and to in RFC 3339 UTC with nanoseconds, or empty.
func searchNormalizedRequest(t *testing.T, query url.Values) []byte {
	t.Helper()
	asOf := ""
	if query.Has(asOfParameter) {
		cut, err := time.Parse(time.RFC3339Nano, query.Get(asOfParameter))
		if err != nil {
			t.Fatalf("read the search's as_of %q: %v", query.Get(asOfParameter), err)
		}
		asOf = cut.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	}
	until := ""
	if query.Has("to") {
		to, err := time.Parse(time.RFC3339Nano, query.Get("to"))
		if err != nil {
			t.Fatalf("read the search's to %q: %v", query.Get("to"), err)
		}
		until = to.UTC().Format(time.RFC3339Nano)
	}
	projects := []string{}
	for _, project := range query["project"] {
		if !slices.Contains(projects, project) {
			projects = append(projects, project)
		}
	}
	project := ""
	if len(projects) == 1 {
		project, projects = projects[0], []string{}
	}
	members := []any{strings.TrimSpace(query.Get("q")), project, query.Get("number_project"), query.Get("status"),
		query.Get("author"), "", 0, searchDefaultLimit, 0, query.Get("keywords_only") == "true", false, asOf}
	if len(projects) > 0 || query.Has("to") {
		members = append(members, projects, until)
	}
	normalized, _ := json.Marshal(members)
	return normalized
}

// keyedSearchHash is the search_key of normalized under key: the first 16 hex characters of its
// HMAC-SHA256.
func keyedSearchHash(key, normalized []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write(normalized)
	return hex.EncodeToString(mac.Sum(nil))[:16]
}

// unkeyedHashes are the hashes of the search query names that a reader of the log could make
// without the server's key, each cut to the 16 hex characters the line keeps: SHA-256 of q,
// SHA-256 of the normalized request searchRequestKey hashes (searchNormalizedRequest), and
// HMAC-SHA256 of that request under the empty key.
func unkeyedHashes(t *testing.T, query url.Values) []string {
	t.Helper()
	normalized := searchNormalizedRequest(t, query)
	textSum := sha256.Sum256([]byte(strings.TrimSpace(query.Get("q"))))
	requestSum := sha256.Sum256(normalized)
	return []string{
		hex.EncodeToString(textSum[:])[:16],
		hex.EncodeToString(requestSum[:])[:16],
		keyedSearchHash(nil, normalized),
	}
}

// A search's request line names the keyed hash of its request as search_key, 16 hex characters,
// and the statement it chose as search_shape, in each shape a search takes: keywords alone,
// keywords because no embedder answered, each of the three meaning statements, and none for a
// query of stop words alone, which runs no statement. A keyword fallback is recorded separately
// from the original meaning shape.
// The line holds no query text and no hash of it a reader could make without the key
// (R5b): not the SHA-256 of q, not the SHA-256 of the normalized request, and not its HMAC under
// the empty key. The fixture is TestEverySearchStatementRunsInsideItsBoundedTransaction's, which
// reaches each shape.
func TestASearchsRequestLineNamesItsKeyAndShape(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	const degradedQuery = "lighthouse keeper"
	embedder := refusingQueryEmbedder{fakeEmbedder: &fakeEmbedder{}, refused: degradedQuery}
	// The query's embedding runs under searchEmbedTimeout on the server's clock (embedQuery),
	// which a held clock never makes due, so a slow machine cannot end it and turn a meaning
	// shape into a keyword one.
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, clock: clocktest.Held()})
	issue := createInteractionIssue(t, handler, "SHAPE", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	searchComment(t, handler, issue.Key, "alice", "The lighthouse keeper logs the tide at dawn.")
	processAllPending(t, database, embedder)
	RefreshEverySearchTermStats(context.Background(), database.Pool)
	recordEmbeddingProjectKeyFill(t, database, true)
	logged := captureLog(t)

	for _, shape := range []struct {
		name, path string
		query      url.Values
		want       string
	}{
		{"keywords only", "/api/v1/search/results",
			url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}}, "keyword"},
		{"keywords because no embedder answered", "/api/v1/search",
			url.Values{"q": {degradedQuery}}, "keyword-degraded"},
		{"meaning over every project", "/api/v1/search",
			url.Values{"q": {"lighthouse"}}, "meaning-every"},
		{"meaning over one project once the fill is done", "/api/v1/search",
			url.Values{"q": {"lighthouse"}, "project": {"SHAPE"}}, "meaning-scoped"},
		{"meaning joined for a filtered search", "/api/v1/search/results",
			url.Values{"q": {"lighthouse"}, "author": {"alice"}}, "meaning-joined"},
		{"stop words alone", "/api/v1/search",
			url.Values{"q": {"the of"}}, "none"},
	} {
		t.Run(shape.name, func(t *testing.T) {
			line, _ := sendSearch(t, handler, logged, shape.path, shape.query, false)
			if got, _ := horizontest.Field(line, "search_shape"); got != shape.want {
				t.Errorf("the request line names no search_shape=%s: %s", shape.want, line)
			}
			requireNoQueryOnTheLine(t, line, shape.query)
		})
	}

	t.Run("keyword fallback after a meaning timeout", func(t *testing.T) {
		// Postgres's statement_timeout (searchStatementBound) ending the held meaning statement is
		// the fact under test, and the held lock leaves it the only end. The keyword fallback after
		// it runs under a budget of the wall clock (searchFallbackAllowance), which a loaded machine
		// must not end before the fallback answers: the row sets it past the run.
		served.searchFallbackBudget = pastTheRun
		endSearchStatementsAt(t, served, 100*time.Millisecond)
		release := holdMeaningStatements(t, database)
		defer release()
		query := url.Values{"q": {"lighthouse"}, "kind": {"issue"}}
		line, key := sendSearch(t, handler, logged, "/api/v1/search", query, false)
		if shape, _ := horizontest.Field(line, "search_shape"); shape != "meaning-every" {
			t.Errorf("the request line lost the original meaning statement's shape: %s", line)
		}
		if fallback, _ := horizontest.Field(line, "search_fallback"); fallback != "keyword" {
			t.Errorf("the request line did not record the keyword fallback: %s", line)
		}
		requireSearchWarning(t, logged, "dispatch search: meaning statement ended", key, "meaning-every")
		requireNoQueryOnTheLine(t, line, query)
	})

	t.Run("failed keyword fallback keeps the meaning timeout", func(t *testing.T) {
		bound := 100 * time.Millisecond
		// The warning this row reads is logged only while the fallback's budget has not ended
		// (runMeaningSearchWithFallback), so the row sets that budget past the run as well.
		served.searchFallbackBudget = pastTheRun
		endSearchStatementsAt(t, served, bound)
		settings := searchKeywordScan
		searchKeywordScan = []string{`set local statement_timeout = 'not a duration'`}
		testcleanup.Add(t, func() { searchKeywordScan = settings })
		release := holdMeaningStatements(t, database)
		defer release()
		before := len(accessLines(t, logged))
		answer := searchBeforeTheBinaryDeadline(t, handler, aliceSearch(t.Context(), "/api/v1/search", "q=lighthouse&kind=issue"))
		requireSearchTimedOut(t, answer, bound, issue.Key)
		lines := accessLines(t, logged)[before:]
		if len(lines) != 1 {
			t.Fatalf("fallback wrote %d access lines, want one", len(lines))
		}
		key, found := horizontest.Field(lines[0], "search_key")
		if !found || key == "" {
			t.Fatalf("fallback request line has no search key: %s", lines[0])
		}
		requireSearchWarning(t, logged, "dispatch search: keyword fallback failed", key, "meaning-every")
	})

	t.Run("failed hedged keyword read keeps the meaning timeout", func(t *testing.T) {
		// The hedge starts the keyword read beside the meaning statement, and the read fails at its
		// settings long before the meaning statement runs out, so the read's own context had not
		// ended when it failed, however late the search reads the failure.
		const hedge, bound = 100 * time.Millisecond, 2 * time.Second
		w := newHedgeWorld(t, hedge)
		endSearchStatementsAt(t, w.served, bound)
		settings := searchKeywordScan
		searchKeywordScan = []string{`set local statement_timeout = 'not a duration'`}
		testcleanup.Add(t, func() { searchKeywordScan = settings })
		release := holdMeaningStatements(t, w.database)
		defer release()
		before := len(accessLines(t, logged))
		answer := searchBeforeTheBinaryDeadline(t, w.handler, aliceSearch(t.Context(), "/api/v1/search", "q="+hedgeQuery))
		requireSearchTimedOut(t, answer, bound, w.issue)
		lines := accessLines(t, logged)[before:]
		if len(lines) != 1 {
			t.Fatalf("hedged search wrote %d access lines, want one", len(lines))
		}
		if fallback, _ := horizontest.Field(lines[0], "search_fallback"); fallback != searchFallbackKeyword {
			t.Fatalf("hedged search request line names search_fallback=%q, want %q: %s", fallback, searchFallbackKeyword, lines[0])
		}
		key, found := horizontest.Field(lines[0], "search_key")
		if !found || key == "" {
			t.Fatalf("hedged search request line has no search key: %s", lines[0])
		}
		requireSearchWarning(t, logged, "dispatch search: keyword fallback failed", key, "meaning-every")
	})
}

// requireSearchWarning checks the warning that belongs to the request identified by key.
func requireSearchWarning(t *testing.T, logged *logBuffer, message, key, shape string) {
	t.Helper()
	for line := range strings.SplitSeq(logged.String(), "\n") {
		if !strings.Contains(line, `msg="`+message+`"`) {
			continue
		}
		got, _ := horizontest.Field(line, "search_key")
		if got != key {
			continue
		}
		if gotShape, _ := horizontest.Field(line, "search_shape"); gotShape != shape {
			t.Fatalf("%s lost the meaning statement shape: %s", message, line)
		}
		return
	}
	t.Fatalf("no %q warning for search_key=%s", message, key)
}

// requireNoQueryOnTheLine fails the test when line, a search's request line, carries the query
// query names, escaped or not, a word of it longer than three characters, or a hash of it a reader
// could make without the server's key (unkeyedHashes).
func requireNoQueryOnTheLine(t *testing.T, line string, query url.Values) {
	t.Helper()
	q := query.Get("q")
	forbidden := []string{q, url.QueryEscape(q)}
	for word := range strings.FieldsSeq(q) {
		if len(word) > 3 {
			forbidden = append(forbidden, word)
		}
	}
	forbidden = append(forbidden, unkeyedHashes(t, query)...)
	for _, text := range forbidden {
		if strings.Contains(line, text) {
			t.Errorf("the request line carries %q, which is the query or a hash of it made without the server's key: %s", text, line)
		}
	}
}

// awaitSafeHorizon waits for an observation of served's event horizon taken during the call to be
// proven safe (events.Horizon.Await), so every event committed before the call is at or below the
// horizon. It is safeHorizon (suggestion_outcomes_test.go) under the shared wait's bound: the wait
// runs on testwait.Context, which ends where every shared wait gives up, so a horizon that never
// comes safe fails the test naming it rather than holding it until go test's alarm.
func awaitSafeHorizon(t *testing.T, served *server) {
	t.Helper()
	if _, err := served.horizon().Await(testwait.Context(t)); err != nil {
		t.Fatalf("await the safe event horizon: %v", err)
	}
}

// awaitTextVersionsPast runs the keyword table's fill up to the event horizon
// (textversions.FillToHorizon, as fillTextVersions does) until the reach the table answers
// (store.TextVersionsReach) is at or past cut, so a search at cut reads the table and is not
// refused (store.TextVersionsAt). The reach stays a second behind the database's clock, and behind
// every transaction still open that can write an event, so a cut read from that clock is reached
// only once that clock, which no test moves, has gone a second past it: the helper waits for that
// first, with one read of the clock a try, and only then runs the fill, whose tries before it
// could not reach the cut. Each wait is the shared one (testwait.Until), at its pace and to its
// bound, and its failure names the cut and the reading it last took; the fill and the read run on
// testwait.Context, so a fill that waits on a horizon that never comes safe ends at the same bound.
// It is fillTextVersionsPast (search_as_of_test.go) without that helper's own pace and
// thirty-second bound.
func awaitTextVersionsPast(t *testing.T, database *store.Store, cut asof.Cut) {
	t.Helper()
	testwait.Until(t, "the database's clock to read a second past the cut "+cut.String()+" (the clock last read)", func() (asof.Cut, bool) {
		now := databaseCut(t, database)
		return now, now.Time().After(cut.Time().Add(time.Second))
	})
	ctx := testwait.Context(t)
	testwait.Until(t, "the keyword table's reach to come to the cut "+cut.String()+" (the reach last read)", func() (string, bool) {
		if err := textversions.FillToHorizon(ctx, database, events.NewHorizon(database.Pool)); err != nil {
			t.Fatalf("fill the keyword table: %v", err)
		}
		reach, reached, err := database.TextVersionsReach(ctx)
		if err != nil {
			t.Fatalf("read the keyword table's reach: %v", err)
		}
		return fmt.Sprintf("%s (reached: %t)", reach.Format(time.RFC3339Nano), reached), reached && !reach.Before(cut.Time())
	})
}

// A search at a cut names its key and its shape on its request line as a search of the present
// does (TestASearchsRequestLineNamesItsKeyAndShape): keyword and keyword-degraded for the keyword
// statement at the cut, meaning-as-of for the meaning statement a search at a cut runs while the
// embeddings project_key fill is not done, whatever project or filter it names, meaning-as-of-scoped
// for the one a search of one project runs once the fill is recorded done, whatever filter it
// names (meaningStatementAtACut), and none for a query of stop words alone. The line holds no
// query text and no hash of it a reader could make without the key, the cut among the request's
// members (unkeyedHashes). Each search is answered at the cut (sendSearch reads Dispatch-As-Of).
//
// Each search statement runs under Postgres's own statement_timeout (searchStatementBound, 15 s),
// a timer of another process that no test clock reaches; it bounds statements over the row's few
// rows and decides no verdict. The query's embedding runs under searchEmbedTimeout on the server's
// clock (embedQuery), which this row holds, so the bound never ends it.
func TestASearchAtACutNamesItsKeyAndShape(t *testing.T) {
	t.Parallel()
	const degradedQuery = "lighthouse keeper"
	embedder := refusingQueryEmbedder{fakeEmbedder: &fakeEmbedder{vectors: map[string][]float32{}}, refused: degradedQuery}
	logged, logger := serverLog()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, clock: clocktest.Held(), logger: logger})
	issue := createInteractionIssue(t, handler, "CUTSHAPE", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	searchComment(t, handler, issue.Key, "alice", "The lighthouse keeper logs the tide at dawn.")
	processAllPending(t, database, embedder)
	awaitBackgroundWrites(t, served)
	awaitSafeHorizon(t, served)
	cut := databaseCut(t, database)
	awaitTextVersionsPast(t, database, cut)

	at := func(query url.Values) url.Values {
		query.Set(asOfParameter, cut.String())
		return query
	}
	for _, shape := range []struct {
		name, path string
		query      url.Values
		filled     bool
		want       string
	}{
		{"keywords only at a cut", "/api/v1/search/results",
			at(url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}}), false, "keyword"},
		{"keywords because no embedder answered, at a cut", "/api/v1/search",
			at(url.Values{"q": {degradedQuery}}), false, "keyword-degraded"},
		{"comments alone at a cut", "/api/v1/search/results",
			at(url.Values{"q": {degradedQuery}, "kind": {"comment"}}), false, "keyword"},
		{"documents alone at a cut", "/api/v1/search",
			at(url.Values{"q": {degradedQuery}, "kind": {"document"}}), false, "keyword"},
		{"documents and comments alone at a cut", "/api/v1/search/results",
			at(url.Values{"q": {degradedQuery}, "kind": {"document", "comment"}}), true, "keyword"},
		{"meaning at a cut", "/api/v1/search",
			at(url.Values{"q": {"lighthouse"}}), false, "meaning-as-of"},
		{"meaning at a cut over one project", "/api/v1/search",
			at(url.Values{"q": {"lighthouse"}, "project": {"CUTSHAPE"}}), false, "meaning-as-of"},
		{"meaning at a cut narrowed by an author", "/api/v1/search/results",
			at(url.Values{"q": {"lighthouse"}, "author": {"alice"}}), false, "meaning-as-of"},
		{"meaning at a cut over one project, the fill done", "/api/v1/search",
			at(url.Values{"q": {"lighthouse"}, "project": {"CUTSHAPE"}}), true, "meaning-as-of-scoped"},
		{"meaning at a cut over one project narrowed by an author, the fill done", "/api/v1/search/results",
			at(url.Values{"q": {"lighthouse"}, "project": {"CUTSHAPE"}, "author": {"alice"}}), true, "meaning-as-of-scoped"},
		{"stop words alone at a cut", "/api/v1/search",
			at(url.Values{"q": {"the of"}}), false, "none"},
	} {
		t.Run(shape.name, func(t *testing.T) {
			recordEmbeddingProjectKeyFill(t, database, shape.filled)
			line, _ := sendSearch(t, handler, logged, shape.path, shape.query, false)
			if got, _ := horizontest.Field(line, "search_shape"); got != shape.want {
				t.Errorf("the request line names no search_shape=%s: %s", shape.want, line)
			}
			requireNoQueryOnTheLine(t, line, shape.query)
		})
	}
}

// Each member of the normalized request moves the key: a search that differs from another in
// one of them alone is named by another search_key, one row for each member, and the same search
// sent again is named by the same key, so the difference is the member's and not a key drawn
// afresh. as_of has two rows, a cut and an earlier one, so a search at a cut is named apart from
// the same search of the present and from the same search at another cut. Two spellings the
// handler reads as one request - a q with blanks around it, an updated_since or an as_of in
// another zone at the same instant, or equivalent kind sets - are named by one key, and so is
// one as_of sent twice.
//
// A search at a cut is answered only once the keyword table's fill has reached the cut
// (store.TextVersionsAt), so the test takes its two cuts, the later the first the database's clock
// reads past the earlier, and fills the table past the later before it searches. Each search
// statement runs under Postgres's own statement_timeout (searchStatementBound, 15 s), a timer of
// another process that no test clock reaches; it bounds statements over the row's few rows and
// decides no verdict.
func TestEachSearchParameterMovesTheKey(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{logger: logger})
	createInteractionIssue(t, handler, "MOVE", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	awaitBackgroundWrites(t, served)
	awaitSafeHorizon(t, served)
	earlier := databaseCut(t, database)
	later := testwait.Until(t, "the database's clock to read a cut past the earlier one, "+earlier.String()+" (the cut last read)", func() (asof.Cut, bool) {
		cut := databaseCut(t, database)
		return cut, cut.Time().After(earlier.Time())
	})
	awaitTextVersionsPast(t, database, later)
	base := func() url.Values { return url.Values{"q": {"lighthouse"}} }
	_, baseKey := sendSearch(t, handler, logged, "/api/v1/search", base(), false)
	if _, again := sendSearch(t, handler, logged, "/api/v1/search", base(), false); again != baseKey {
		t.Fatalf("the same search sent twice was named %s and %s, want one key", baseKey, again)
	}

	keys := map[string]string{baseKey: "the base search"}
	for _, row := range []struct {
		member string
		set    func(url.Values)
		trees  bool
	}{
		{member: "q", set: func(query url.Values) { query.Set("q", "lighthouses") }},
		{member: "project", set: func(query url.Values) { query.Set("project", "MOVE") }},
		{member: "number_project", set: func(query url.Values) { query.Set("number_project", "MOVE") }},
		{member: "status", set: func(query url.Values) { query.Set("status", model.IssueStatuses[0]) }},
		{member: "author", set: func(query url.Values) { query.Set("author", "alice") }},
		{member: "updated_since", set: func(query url.Values) { query.Set("updated_since", "2026-01-02T03:04:05Z") }},
		{member: "kind", set: func(query url.Values) { query.Set("kind", "issue") }},
		{member: "limit", set: func(query url.Values) { query.Set("limit", "5") }},
		{member: "offset", set: func(query url.Values) { query.Set("offset", "1") }},
		{member: "keywords_only", set: func(query url.Values) { query.Set("keywords_only", "true") }},
		{member: "trees", set: func(url.Values) {}, trees: true},
		{member: "as_of", set: func(query url.Values) { query.Set(asOfParameter, later.String()) }},
		{member: "as_of, at an earlier cut", set: func(query url.Values) { query.Set(asOfParameter, earlier.String()) }},
	} {
		t.Run(row.member, func(t *testing.T) {
			query := base()
			row.set(query)
			_, key := sendSearch(t, handler, logged, "/api/v1/search", query, row.trees)
			if earlier, taken := keys[key]; taken {
				t.Fatalf("a search that differs from the base in %s alone was named %s, the key of %s", row.member, key, earlier)
			}
			keys[key] = "the search that differs in " + row.member
		})
	}

	for _, same := range []struct {
		name          string
		first, second url.Values
	}{
		{"q with blanks around it", base(), url.Values{"q": {"  lighthouse  "}}},
		{"updated_since in another zone at the same instant",
			url.Values{"q": {"lighthouse"}, "updated_since": {"2026-01-02T03:04:05Z"}},
			url.Values{"q": {"lighthouse"}, "updated_since": {"2026-01-02T05:04:05+02:00"}}},
		{"reordered and repeated kind parameters",
			url.Values{"q": {"lighthouse"}, "kind": {"issue", "document"}},
			url.Values{"q": {"lighthouse"}, "kind": {"document", "issue", "issue"}}},
		{"every kind named explicitly",
			base(),
			url.Values{"q": {"lighthouse"}, "kind": searchIndexedKinds[:]}},
		{"as_of sent twice",
			url.Values{"q": {"lighthouse"}, asOfParameter: {later.String()}},
			url.Values{"q": {"lighthouse"}, asOfParameter: {later.String()}}},
		{"as_of in another zone at the same instant",
			url.Values{"q": {"lighthouse"}, asOfParameter: {later.String()}},
			url.Values{"q": {"lighthouse"}, asOfParameter: {later.Time().In(time.FixedZone("", 2*60*60)).Format(time.RFC3339Nano)}}},
	} {
		_, first := sendSearch(t, handler, logged, "/api/v1/search", same.first, false)
		_, second := sendSearch(t, handler, logged, "/api/v1/search", same.second, false)
		if first != second {
			t.Errorf("%s: the two spellings were named %s and %s, want one key", same.name, first, second)
		}
	}
}

// The key is made when a server is registered and never written: two servers registered in one
// test answer the same search under two keys, each the HMAC-SHA256 under that server's key of
// the twelve members of the normalized request (searchNormalizedRequest), each server holds a key
// of 32 bytes, and no line either server wrote, from its registration to its answer, holds either
// key in hex.
func TestTwoServersKeyTheSameSearchDifferently(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	logged := captureLog(t)
	first, _, _, firstServer := newRegisteredTestServer(t, testServerOptions{})
	second, _, _, secondServer := newRegisteredTestServer(t, testServerOptions{})
	query := url.Values{"q": {"lighthouse"}}
	_, firstKey := sendSearch(t, first, logged, "/api/v1/search", query, false)
	_, secondKey := sendSearch(t, second, logged, "/api/v1/search", query, false)
	if firstKey == secondKey {
		t.Fatalf("two servers named the same search %s, want a key of each server's own", firstKey)
	}
	normalized := searchNormalizedRequest(t, query)
	for name, server := range map[string]struct {
		key   []byte
		named string
	}{"the first server": {firstServer.searchLogKey, firstKey}, "the second server": {secondServer.searchLogKey, secondKey}} {
		if want := keyedSearchHash(server.key, normalized); server.named != want {
			t.Errorf("%s named the search %s, want %s, the HMAC under its key of the twelve members %s", name, server.named, want, normalized)
		}
	}

	for name, key := range map[string][]byte{"the first server's": firstServer.searchLogKey, "the second server's": secondServer.searchLogKey} {
		if len(key) != 32 || bytes.Equal(key, make([]byte, 32)) {
			t.Fatalf("%s key is %x, want 32 bytes from crypto/rand", name, key)
		}
		written := hex.EncodeToString(key)
		for _, line := range strings.Split(logged.String(), "\n") {
			if strings.Contains(strings.ToLower(line), written) {
				t.Errorf("a log line holds %s key in hex: %s", name, line)
			}
		}
	}
	if bytes.Equal(firstServer.searchLogKey, secondServer.searchLogKey) {
		t.Fatalf("two servers hold one key %x", firstServer.searchLogKey)
	}
}

// The query of newV2SearchShapeServer that reaches a shape of its own: the one its embedder
// refuses, whose search is answered by keywords alone.
const v2DegradedQuery = "lighthouse keeper"

// The two projects of newV2SearchShapeServer.
const v2ShapeProjectA, v2ShapeProjectB = "SHAPEA", "SHAPEB"

// newV2SearchShapeServer is TestASearchsRequestLineNamesItsKeyAndShape's fixture over two
// projects: in each an issue and a comment the queries' words match, embedded, with the search
// terms' statistics counted and the embeddings' project fill done, on a server whose every
// statement the tracer it answers records, beside the server's database and the registered server.
func newV2SearchShapeServer(t *testing.T) (http.Handler, *store.Store, *backendStatements, *server) {
	t.Helper()
	embedder := refusingQueryEmbedder{fakeEmbedder: &fakeEmbedder{}, refused: v2DegradedQuery}
	statements := &backendStatements{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, tracer: statements})
	for _, project := range []string{v2ShapeProjectA, v2ShapeProjectB} {
		issue := createInteractionIssue(t, handler, project, "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
		searchComment(t, handler, issue.Key, "alice", "The lighthouse keeper logs the tide at dawn.")
	}
	processAllPending(t, database, embedder)
	RefreshEverySearchTermStats(context.Background(), database.Pool)
	recordEmbeddingProjectKeyFill(t, database, true)
	return handler, database, statements, served
}

// A /api/v2 search's request line names the keyed hash of its request as search_key and the
// statement it chose as search_shape, as a /api/v1 search's does
// (TestASearchsRequestLineNamesItsKeyAndShape), in each shape the two versions share:
// keywords alone, keywords because no embedder answered, each of the three meaning statements, and
// none for a query of stop words alone.
// The line holds no query text and no hash of it a reader could make without the key
// (unkeyedHashes).
func TestAV2SearchsLineNamesItsKeyAndShape(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	handler, _, _, _ := newV2SearchShapeServer(t)
	logged := captureLog(t)
	for _, shape := range []struct {
		name  string
		query url.Values
		want  string
	}{
		{"keywords only", url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}}, "keyword"},
		{"keywords because no embedder answered", url.Values{"q": {v2DegradedQuery}}, "keyword-degraded"},
		{"meaning over every project", url.Values{"q": {"lighthouse"}}, "meaning-every"},
		{"meaning over one project once the fill is done",
			url.Values{"q": {"lighthouse"}, "project": {v2ShapeProjectA}}, "meaning-scoped"},
		{"meaning joined for a filtered search", url.Values{"q": {"lighthouse"}, "author": {"alice"}}, "meaning-joined"},
		{"stop words alone", url.Values{"q": {"the of"}}, "none"},
	} {
		t.Run(shape.name, func(t *testing.T) {
			line, _ := sendSearch(t, handler, logged, "/api/v2/search-results", shape.query, false)
			if got, _ := horizontest.Field(line, "search_shape"); got != shape.want {
				t.Errorf("the request line names no search_shape=%s: %s", shape.want, line)
			}
			requireNoQueryOnTheLine(t, line, shape.query)
		})
	}
}

// Each member a /api/v2 search adds to the normalized request moves its key. Two searches
// that each name two project values and differ in one of them are named by two search_key values,
// and so are a search of two projects and the same search of one, two that differ only in to,
// over two projects or over every project, a search with to and the same without it, and two
// searches of one project that differ only in as_of, the cut each is answered at. The same
// search sent again is named by one key, the same search at the same cut among them, and so are
// two spellings the handler reads as one request: a project named twice, and a to in another zone
// at the same instant. Each key is the HMAC under the server's key of the normalized request
// searchNormalizedRequest writes, the projects, to and as_of among its members, and the line holds
// no hash of that request a reader could make without the key (unkeyedHashes).
//
// A search at a cut is answered only once the keyword table's fill has reached the cut
// (store.TextVersionsAt), so the test takes its two cuts, the later once the database's clock has
// passed the earlier (awaitDatabasePast), and fills the table past the later before it searches, as TestEachSearchParameterMovesTheKey does.
func TestEachV2SearchMemberMovesTheKey(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "MOVEA", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	earlierCut := databaseCut(t, database)
	awaitDatabasePast(t, database, earlierCut.Time())
	laterCut := databaseCut(t, database)
	fillTextVersionsPast(t, database, laterCut)
	logged := captureLog(t)
	const route = "/api/v2/search-results"
	const to, later, elsewhere = "2026-01-02T03:04:05Z", "2026-01-02T03:04:06Z", "2026-01-02T05:04:05+02:00"
	search := func(t *testing.T, query url.Values) string {
		t.Helper()
		line, key := sendSearch(t, handler, logged, route, query, false)
		if normalized := searchNormalizedRequest(t, query); key != keyedSearchHash(served.searchLogKey, normalized) {
			t.Errorf("GET %s?%s was named %s, want the HMAC under the server's key of %s", route, query.Encode(), key, normalized)
		}
		requireNoQueryOnTheLine(t, line, query)
		return key
	}
	// v2 is a search for lighthouse ending at to, none where to is empty, over projects.
	v2 := func(to string, projects ...string) url.Values {
		query := url.Values{"q": {"lighthouse"}}
		if len(projects) > 0 {
			query["project"] = projects
		}
		if to != "" {
			query.Set("to", to)
		}
		return query
	}
	// at is a search for lighthouse over one project at cut, which a cut answers.
	at := func(cut asof.Cut) url.Values {
		query := v2("", "MOVEA")
		query.Set(asOfParameter, cut.String())
		return query
	}
	for _, pair := range []struct {
		name          string
		first, second url.Values
		same          bool
	}{
		{"two projects each, one of them another", v2("", "MOVEA", "MOVEB"), v2("", "MOVEA", "MOVEC"), false},
		{"two projects and one", v2("", "MOVEA", "MOVEB"), v2("", "MOVEA"), false},
		{"only to, over two projects", v2(to, "MOVEA", "MOVEB"), v2(later, "MOVEA", "MOVEB"), false},
		{"only to, over every project", v2(to), v2(later), false},
		{"a to and none", v2("", "MOVEA", "MOVEB"), v2(to, "MOVEA", "MOVEB"), false},
		{"the same search sent again", v2(to, "MOVEA", "MOVEB"), v2(to, "MOVEA", "MOVEB"), true},
		{"a project named twice", v2(to, "MOVEA", "MOVEB", "MOVEB"), v2(to, "MOVEA", "MOVEB"), true},
		{"to in another zone at the same instant", v2(to, "MOVEA", "MOVEB"), v2(elsewhere, "MOVEA", "MOVEB"), true},
		{"only as_of, over one project", at(earlierCut), at(laterCut), false},
		{"the same search at the same cut sent again", at(laterCut), at(laterCut), true},
	} {
		t.Run(pair.name, func(t *testing.T) {
			first, second := search(t, pair.first), search(t, pair.second)
			switch {
			case pair.same && first != second:
				t.Errorf("GET %s?%s and ?%s were named %s and %s, want one key", route, pair.first.Encode(), pair.second.Encode(), first, second)
			case !pair.same && first == second:
				t.Errorf("GET %s?%s and ?%s were both named %s, want two keys", route, pair.first.Encode(), pair.second.Encode(), first)
			}
		})
	}
}

// Each statement only /api/v2's search runs, over several projects or with an end to its window,
// names a search_shape of its own on the request line. A search of two projects and the same
// search of one name two shapes, and so do a search with to and the same without it. The shape is
// the one the search would name without them followed by -several, -until or -several-until, and
// each of the ten shapes that makes names one statement, which the tracer reads as the one search
// statement the request ran, the embeddings' project fill done: keyword-several, keyword-until and
// keyword-several-until for the keyword statements of keywords alone, the same after
// keyword-degraded for those statements because no embedder answered, meaning-scoped-several
// (meaningSeveral) and meaning-joined-several (meaningSeveralJoined, narrowed by an author), and
// meaning-joined-until (meaningJoinedUntil) and meaning-joined-several-until
// (meaningSeveralJoinedUntil), the meaning statements that bind to, joined ones since to is a
// filter. A query of stop words alone, which runs no statement, names none whatever projects and
// to it names. The keyword read a meaning statement the server ended falls back to is named on
// search_fallback as its shape would name it: keyword-several for a search of two projects, whose
// search_shape keeps the meaning statement's meaning-scoped-several.
func TestEachV2OnlyStatementLogsAShapeOfItsOwn(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	handler, database, statements, served := newV2SearchShapeServer(t)
	logged := captureLog(t)
	const route = "/api/v2/search-results"
	// to ends the window after every item of the fixture was written, so a search with it matches
	// what the same search without it matches.
	to := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	both := []string{v2ShapeProjectA, v2ShapeProjectB}

	shapeOf := func(t *testing.T, query url.Values) string {
		t.Helper()
		line, _ := sendSearch(t, handler, logged, route, query, false)
		shape, _ := horizontest.Field(line, "search_shape")
		return shape
	}
	for _, pair := range []struct {
		name          string
		first, second url.Values
	}{
		{"two projects and one, keywords alone",
			url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}, "project": both},
			url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}, "project": {v2ShapeProjectA}}},
		{"two projects and one, by meaning",
			url.Values{"q": {"lighthouse"}, "project": both},
			url.Values{"q": {"lighthouse"}, "project": {v2ShapeProjectA}}},
		{"a to and none, keywords alone",
			url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}, "to": {to}},
			url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}}},
		{"a to and none, by meaning",
			url.Values{"q": {"lighthouse"}, "to": {to}},
			url.Values{"q": {"lighthouse"}}},
	} {
		t.Run(pair.name, func(t *testing.T) {
			if first, second := shapeOf(t, pair.first), shapeOf(t, pair.second); first == second {
				t.Errorf("GET %s?%s and ?%s both named search_shape=%s, want two shapes", route, pair.first.Encode(), pair.second.Encode(), first)
			}
		})
	}

	// names names each text of the set of every kind, which a search naming no kind runs.
	own := searchKinds(0).statements()
	names := map[string]string{
		own.keyword: "keyword", own.keywordSeveral: "keywordSeveral", own.keywordUntil: "keywordUntil",
		own.keywordSeveralUntil: "keywordSeveralUntil", own.meaningEvery: "meaningEvery",
		own.meaningScoped: "meaningScoped", own.meaningJoined: "meaningJoined", own.meaningSeveral: "meaningSeveral",
		own.meaningSeveralJoined: "meaningSeveralJoined", own.meaningJoinedUntil: "meaningJoinedUntil",
		own.meaningSeveralJoinedUntil: "meaningSeveralJoinedUntil",
	}
	if len(names) != 11 {
		t.Fatalf("the set of every kind builds %d distinct texts, want 11: a text two statements share is named for one of them alone", len(names))
	}
	// ranSince counts each of the set's texts the server started since the statement mark.
	ranSince := func(mark int) map[string]int {
		ran := map[string]int{}
		for _, seen := range statements.statements()[mark:] {
			if name, searched := names[seen.sql]; searched {
				ran[name]++
			}
		}
		return ran
	}
	for _, row := range []struct {
		want      string
		query     url.Values
		statement string
		runs      int
	}{
		{"keyword-several", url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}, "project": both}, own.keywordSeveral, 1},
		{"keyword-until", url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}, "to": {to}}, own.keywordUntil, 1},
		{"keyword-several-until",
			url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}, "project": both, "to": {to}}, own.keywordSeveralUntil, 1},
		{"keyword-degraded-several", url.Values{"q": {v2DegradedQuery}, "project": both}, own.keywordSeveral, 1},
		{"keyword-degraded-until", url.Values{"q": {v2DegradedQuery}, "to": {to}}, own.keywordUntil, 1},
		{"keyword-degraded-several-until",
			url.Values{"q": {v2DegradedQuery}, "project": both, "to": {to}}, own.keywordSeveralUntil, 1},
		{"meaning-scoped-several", url.Values{"q": {"lighthouse"}, "project": both}, own.meaningSeveral, 1},
		{"meaning-joined-several",
			url.Values{"q": {"lighthouse"}, "project": both, "author": {"alice"}}, own.meaningSeveralJoined, 1},
		{"meaning-joined-until", url.Values{"q": {"lighthouse"}, "to": {to}}, own.meaningJoinedUntil, 1},
		{"meaning-joined-several-until",
			url.Values{"q": {"lighthouse"}, "project": both, "to": {to}}, own.meaningSeveralJoinedUntil, 1},
		{"none", url.Values{"q": {"the of"}, "project": both, "to": {to}}, "", 0},
	} {
		t.Run(row.want, func(t *testing.T) {
			mark := len(statements.statements())
			line, _ := sendSearch(t, handler, logged, route, row.query, false)
			if got, _ := horizontest.Field(line, "search_shape"); got != row.want {
				t.Errorf("GET %s?%s names search_shape=%s, want %s: %s", route, row.query.Encode(), got, row.want, line)
			}
			ran := ranSince(mark)
			want := map[string]int{}
			if row.runs > 0 {
				want[names[row.statement]] = row.runs
			}
			if !maps.Equal(ran, want) {
				t.Errorf("GET %s?%s, which names %s, ran %v of the search's statements, want %v", route, row.query.Encode(), row.want, ran, want)
			}
			requireNoQueryOnTheLine(t, line, row.query)
		})
	}

	t.Run("keyword fallback after a meaning timeout over two projects", func(t *testing.T) {
		// The meaning statement's timeout is forced by the lock. The keyword fallback's
		// wall-clock allowance is not under test, so a loaded machine must not end it.
		served.searchFallbackBudget = pastTheRun
		// 2 s, so the bound ends the held meaning statement and not the bm25 read before it, which
		// would leave the meaning statement never started (endSearchStatementsAt says why).
		endSearchStatementsAt(t, served, 2*time.Second)
		release := holdMeaningStatements(t, database)
		defer release()
		query := url.Values{"q": {"lighthouse"}, "project": both}
		mark := len(statements.statements())
		line, key := sendSearch(t, handler, logged, route, query, false)
		if shape, _ := horizontest.Field(line, "search_shape"); shape != "meaning-scoped-several" {
			t.Errorf("the request line lost the meaning statement's shape meaning-scoped-several: %s", line)
		}
		if fallback, _ := horizontest.Field(line, "search_fallback"); fallback != "keyword-several" {
			t.Errorf("the request line names search_fallback=%s, want keyword-several: %s", fallback, line)
		}
		if ran, want := ranSince(mark), map[string]int{"meaningSeveral": 1, "keywordSeveral": 1}; !maps.Equal(ran, want) {
			t.Errorf("GET %s?%s ran %v of the search's statements, want %v", route, query.Encode(), ran, want)
		}
		requireSearchWarning(t, logged, "dispatch search: meaning statement ended", key, "meaning-scoped-several")
		requireNoQueryOnTheLine(t, line, query)
	})
}

// The answerer's own search (goingSearch) runs on a context of the going request's, which still
// carries that request's line, and names no search on it: it holds no key, so it notes no
// shape either, and the going line carries neither field. The search finds the issue, so a
// statement ran and would have been noted.
func TestTheAnswerersSearchNamesNoSearchOnItsRequestLine(t *testing.T) {
	t.Parallel()
	const goingRoute = "/api/v1/going/requests"
	logged, logger := serverLog()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{logger: logger})
	issue := createInteractionIssue(t, handler, "GOING", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	before := len(accessLines(t, logged))
	found := 0
	accesslog.HandlerFuncOn(goingRoute, func(w http.ResponseWriter, r *http.Request) {
		hits, err := served.goingSearch(searchorigin.ForAnswerRun(r), "GOING", model.Actor{}, model.BrowserActor("alice"))(r.Context(), "lighthouse")
		if err != nil {
			t.Errorf("the answerer's search: %v", err)
		}
		for _, hit := range hits {
			if hit.ID == issue.Key {
				found++
			}
		}
	}, nil, logger).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, goingRoute, nil))
	if found == 0 {
		t.Fatalf("the answerer's search did not find %s, so no statement ran", issue.Key)
	}
	lines := accessLines(t, logged)[before:]
	if len(lines) != 1 {
		t.Fatalf("the going request wrote %d request lines, want one:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	if strings.Contains(lines[0], "search_") {
		t.Fatalf("the going request's line names a search: %s", lines[0])
	}
}

// A read served at the token's cut logs cut=token. A read served at the query's as_of logs
// cut=as_of. The token's cut wins over as_of.
// A read served without a cut, including either identity read, logs no cut. The 403 from
// refuseLimitedToken and the two 400s from asOfGate also log no cut.
func TestARequestLineNamesWhereItsCutCameFrom(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	rig := newAsOfRigLoggingTo(t, logger)
	issue := createInteractionIssue(t, rig.handler, "CUTLOG", "Read at a cut", "")
	rig.settle(t)
	cut := rig.cut(t)
	awaitDatabasePast(t, rig.database, cut.Time())
	token := rig.cutCaller(t, cut)

	target := "/api/v1/issues/" + issue.Key
	const agents = "/api/v1/agents"
	earlier := asof.CutAt(cut.Time().Add(-time.Hour))
	atCut := []string{cut.String()}
	for _, row := range []struct {
		name, target string
		useCutToken  bool
		wantStatus   int
		wantCode     string
		wantCut      string
		wantHeader   []string
	}{
		{"the token's cut alone", target, true, http.StatusOK, "", "token", atCut},
		{"as_of alone", withAsOf(t, target, cut), false, http.StatusOK, "", "as_of", atCut},
		{"the token's cut with an as_of at another time", withAsOf(t, target, earlier), true, http.StatusOK, "", "token", atCut},
		{"no cut", target, false, http.StatusOK, "", "", nil},
		{"the token on whoami", "/api/v1/whoami", true, http.StatusOK, "", "", nil},
		{"the token on GET /api/v2/me", "/api/v2/me", true, http.StatusOK, "", "", nil},
		{"the token on a read that holds no history", agents, true, http.StatusForbidden, contracts.DispatchAsOfTokenNotServed, "", nil},
		{"an as_of that is not a time", withAsOfValue(t, target, malformedAsOf), false, http.StatusBadRequest, contracts.DispatchInvalidAsOf, "", nil},
		{"an as_of on a read that answers no as_of", withAsOf(t, agents, cut), false, http.StatusBadRequest, contracts.DispatchAsOfNotServed, "", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := len(accessLines(t, logged))
			var answer asOfAnswer
			if row.useCutToken {
				answer = rig.read(t, token, row.target, false)
			} else {
				answer = documentRead(t, rig.handler, row.target)
			}
			lines := accessLines(t, logged)[before:]
			if len(lines) != 1 {
				t.Fatalf("got %d access-log lines, want 1:\n%s", len(lines), strings.Join(lines, "\n"))
			}
			line := lines[0]
			if answer.status != row.wantStatus {
				t.Errorf("got status %d, want %d (body %s): %s", answer.status, row.wantStatus, answer.body, line)
			}
			var refusal refusalAnswer
			_ = json.Unmarshal(answer.body, &refusal)
			if refusal.Code != row.wantCode {
				t.Errorf("got refusal code %q, want %q (body %s): %s", refusal.Code, row.wantCode, answer.body, line)
			}
			if got := answer.header.Values(contracts.DispatchAsOfHeader); !slices.Equal(got, row.wantHeader) {
				t.Errorf("got %s %q, want %q: %s", contracts.DispatchAsOfHeader, got, row.wantHeader, line)
			}
			if got, found := horizontest.Field(line, "cut"); got != row.wantCut || found != (row.wantCut != "") {
				t.Errorf("got cut %q (present %t), want %q (present %t): %s", got, found, row.wantCut, row.wantCut != "", line)
			}
		})
	}
}
