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
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/logtest"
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

// accessLines are the access-log lines a buffer holds, in order.
func accessLines(t *testing.T, logged *logBuffer) []string {
	t.Helper()
	return accesslogtest.Lines(logged.String())
}

// A person's read writes one line naming the route, the person, the Host it was sent to as the
// client wrote it and the answer, and no request after it writes a second line for the same
// request.
func TestAPersonsRequestWritesOneAccessLogLineNamingThem(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	handler, database := newTestHandlerWithStore(t)
	seedTestProject(t, database)
	logged := captureLog(t)

	response := dispatchRequest(t, handler, http.MethodGet, "http://B.Example.Test:8443/api/v1/issues?project=ACCESS", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/issues = %d: %s", response.Code, response.Body.String())
	}
	line := oneAccessLogLine(t, logged)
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
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	handler, database := newTestHandlerWithStore(t)
	seedTestProject(t, database)
	logged := captureLog(t)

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
	line := oneAccessLogLine(t, logged)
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
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	handler := newTestHandler(t)
	logged := captureLog(t)

	request := httptest.NewRequest(http.MethodGet, "http://old.example.test/api/v1/issues", nil)
	request.Header.Set("Authorization", "Bearer not-a-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("GET /api/v1/issues with an unknown bearer = %d, want 401", response.Code)
	}
	line := oneAccessLogLine(t, logged)
	for _, want := range []string{`caller_kind=anonymous`, `host=old.example.test `, `status=401`} {
		if !strings.Contains(line, want) {
			t.Errorf("access-log line %q does not carry %q", line, want)
		}
	}
	if strings.Contains(line, "not-a-token") {
		t.Fatalf("access-log line %q carries the refused bearer", line)
	}
}

func oneAccessLogLine(t *testing.T, logged *logBuffer) string {
	t.Helper()
	lines := accessLines(t, logged)
	if len(lines) != 1 {
		t.Fatalf("one request wrote %d access-log lines:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	return lines[0]
}

func TestConversationUploadLogsOnlyACommittedFilePickerUpload(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	handler, database := newTestHandlerWithStore(t)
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
				logged := captureLog(t)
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
				return response, oneAccessLogLine(t, logged)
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
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	live := true
	var sent []map[string]any
	listener := sessionListener(t, &live, &sent)
	t.Cleanup(listener.Close)
	handler, database := newTargetedMessageHandler(t, listener.URL)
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
			logged := captureLog(t)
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
			line := oneAccessLogLine(t, logged)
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

// A socket that outlives its request resolves its caller again on every heartbeat, and that
// resolution names no one on the line: a shared-token bearer's re-resolution would otherwise
// replace the session the socket was admitted as with a nameless shared token. The socket stays
// open until ten of those resolutions have returned, so the line is written after them. The
// heartbeats are the server's own, at the production interval, on the server's clock: a fake the
// handler moves through ten of them (driveHeartbeats), each only once the socket has armed it.
func TestASocketsHeartbeatLeavesTheSessionItWasAdmittedAs(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	_, _, deps := newTestServer(t, testServerOptions{clock: fake})
	logged := captureLog(t)
	served := directServer(deps)
	heartbeat := deps.StreamHeartbeat
	var resolved atomic.Int32
	stillResolves := func(r *http.Request) error {
		defer resolved.Add(1)
		return served.callerStillResolves(r)
	}
	socket := accesslog.Handler("/ws/live", served.whileCallerResolves(stillResolves, func(w http.ResponseWriter, r *http.Request) {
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
	}))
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

// pageFields are the fields a request's line names from what a page names on it: its build, its
// browser, its tab and the read the request is.
var pageFields = []string{"web_build", "web_browser", "web_tab", "web_read"}

// requirePageFields fails t unless line names each page field want gives a value with that value,
// and holds no other page field. It reads the line's fields as slog's text handler wrote them
// (accesslogtest.Fields), so a quoted value is one field whatever spaces or key=value words the
// caller wrote in it, and a line it cannot read fails t.
func requirePageFields(t *testing.T, line string, want map[string]string) {
	t.Helper()
	held := accesslogtest.Fields(t, line)
	for _, name := range pageFields {
		value, wanted := want[name]
		switch got, named := accesslogtest.Value(held, name); {
		case wanted && (!named || got != value):
			t.Errorf("access-log line %q does not carry %s=%s", line, name, value)
		case !wanted && named:
			t.Errorf("access-log line %q carries %s, which its request did not name", line, name)
		}
	}
}

// awaitSocketLine waits for the line of the socket route names, which the socket writes once it
// has closed, and answers it. While no line names the route, every field the row reads off it is
// UNKNOWN, which is the reading the wait prints if it gives up.
func awaitSocketLine(t *testing.T, logged *logBuffer, route string) string {
	t.Helper()
	return testwait.Until(t, "the line of the "+route+" socket, once it closed", func() (string, bool) {
		for _, line := range accessLines(t, logged) {
			if got, named := accesslogtest.Value(accesslogtest.Fields(t, line), "route"); named && got == route {
				return line, true
			}
		}
		return "UNKNOWN: no access-log line names route=" + route + ", so no field of the socket's line can be read", false
	})
}

// The build, the browser, the tab and the read a page names on a request are text the caller wrote,
// which the request's line names and nothing else reads: a signed-in person's request that names
// another person's browser and build, one that names values past the line's cut, and one that names
// none is each that person's request. Each row's whoami answers its own person, byte for byte as the
// row that names none is answered, its write records that person as the creator of the issue it
// answers, and both its lines name that person as their caller, of the kind user. Each line names
// the values its row sent, so the row reads the very fields it holds to change nothing
// (accesslog's TestTheLineNamesTheBrowserTheTabAndTheRead). A live socket whose upgrade names another
// person's browser and build in its query is served as the person its credential names, and its
// line names them too.
func TestWebRequestHeadersDoNotChangeCaller(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	seedTestProject(t, rig.database)
	const bobsBrowser, bobsBuild = "bob-browser-0123456789abcdef", "/assets/index-bob.js"
	oversized := strings.Repeat("o", 1024)
	var control []byte
	for _, row := range []struct {
		name   string
		header http.Header
		// want is each page field the row's lines name, with its value; they name no other.
		want map[string]string
	}{
		{name: "no page values"},
		{name: "another person's browser and build", header: http.Header{
			contracts.DispatchWebBrowserHeader: {bobsBrowser}, contracts.DispatchWebBuildHeader: {bobsBuild},
			contracts.DispatchWebTabHeader: {"bob-tab-0123456789abcdef"}, contracts.DispatchWebReadHeader: {"background"},
		}, want: map[string]string{
			"web_browser": bobsBrowser, "web_build": bobsBuild, "web_tab": "bob-tab-0123456789abcdef", "web_read": "background",
		}},
		{name: "quoted values with field-like words", header: http.Header{
			contracts.DispatchWebBrowserHeader: {"browser with web_read=background inside its name"},
			contracts.DispatchWebTabHeader:     {`tab "quoted" with a \ backslash`},
		}, want: map[string]string{
			"web_browser": "browser with web_read=background inside its name",
			"web_tab":     `tab "quoted" with a \ backslash`,
		}},
		{name: "values past the line's cut", header: http.Header{
			contracts.DispatchWebBrowserHeader: {oversized}, contracts.DispatchWebBuildHeader: {oversized},
		}, want: map[string]string{"web_browser": accesslog.Clip(oversized), "web_build": accesslog.Clip(oversized)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			logged := captureLog(t)
			named := func(request *http.Request) *http.Request {
				for name, values := range row.header {
					request.Header[name] = values
				}
				return request
			}
			whoami := httptest.NewRecorder()
			rig.handler.ServeHTTP(whoami, named(newDispatchRequest(t, http.MethodGet, "/api/v1/whoami", nil, "alice")))
			who := decodeBody[whoamiAnswer](t, whoami)
			if whoami.Code != http.StatusOK || who.Kind != "user" || who.Login != "alice" {
				t.Fatalf("GET /api/v1/whoami as alice = %d %s, want alice's 200", whoami.Code, whoami.Body.String())
			}
			if control == nil {
				control = whoami.Body.Bytes()
			} else if !bytes.Equal(whoami.Body.Bytes(), control) {
				t.Errorf("GET /api/v1/whoami as alice answered %s, want %s, the answer of the request that names no page values", whoami.Body.Bytes(), control)
			}
			created := httptest.NewRecorder()
			rig.handler.ServeHTTP(created, named(newDispatchRequest(t, http.MethodPost, "/api/v1/issues",
				map[string]string{"project": "ACCESS", "title": "Created with " + row.name}, "alice")))
			if created.Code != http.StatusCreated {
				t.Fatalf("POST /api/v1/issues as alice = %d: %s", created.Code, created.Body.String())
			}
			issue := decodeBody[model.Issue](t, created)
			if issue.CreatedBy == nil || issue.CreatedBy.Kind != "user" || issue.CreatedBy.ID != "alice" {
				t.Errorf("the issue alice created is recorded as created by %+v, want the user alice", issue.CreatedBy)
			}
			lines := accessLines(t, logged)
			if len(lines) < 2 {
				t.Fatalf("UNKNOWN: two requests wrote %d access-log lines, so no field of a line that is missing can be read:\n%s", len(lines), strings.Join(lines, "\n"))
			}
			if len(lines) != 2 {
				t.Fatalf("two requests wrote %d access-log lines:\n%s", len(lines), strings.Join(lines, "\n"))
			}
			for _, line := range lines {
				held := accesslogtest.Fields(t, line)
				kind, _ := accesslogtest.Value(held, "caller_kind")
				caller, _ := accesslogtest.Value(held, "caller")
				if kind != "user" || caller != "alice" {
					t.Errorf("access-log line %q does not name the user alice as its caller", line)
				}
				requirePageFields(t, line, row.want)
			}
		})
	}
	t.Run("a live socket that names another person's browser and build", func(t *testing.T) {
		logged := captureLog(t)
		address := rig.url + "?" + url.Values{contracts.WebSocketBrowserParam: {bobsBrowser}, contracts.LiveSocketWebBuildParam: {bobsBuild}}.Encode()
		client := openLiveSocketAt(t, gws.DefaultDialer, address, asUser("alice")).servedBy(rig.database).read()
		// A served socket answers a frame it cannot read with an error frame and stays open.
		client.sendText(t, []byte(`{"type":"unsubscribe"}`))
		client.refusal(t, "", "INVALID_FRAME")
		_ = client.conn.Close()
		line := awaitSocketLine(t, logged, liveSocketPattern)
		held := accesslogtest.Fields(t, line)
		kind, _ := accesslogtest.Value(held, "caller_kind")
		caller, _ := accesslogtest.Value(held, "caller")
		status, _ := accesslogtest.Value(held, "status")
		if kind != "user" || caller != "alice" || status != "101" {
			t.Errorf("the live socket's line %q does not name the upgrade alice's 101", line)
		}
		requirePageFields(t, line, map[string]string{"web_browser": bobsBrowser, "web_build": bobsBuild})
	})
}

// A page's document socket names its build, its browser and its tab in its upgrade's query, beside
// the socket's own parameters, the schema the page reads and creates (schema_version and
// schema_creatable, which the Hocuspocus provider sends as its parameters), since a browser sets no
// header on a websocket. The socket opens as before - its room admits the signed-in person
// read-write - and its line, written once it closes, names the three values as web_build,
// web_browser and web_tab and the person as its caller, and no other parameter of its query.
func TestTheDocumentSocketNamesTheBuildBrowserAndTab(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	handler, _, cookie, request, _ := newCookieServerOn(t, storetest.Open(t), time.Hour)
	if response := request(http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "Test"}); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := request(http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": "A page's document", "spec": "Before.\n"})
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	room := decodeBody[struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created).PrimaryArtifactID
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	const build, browser, tab = "/assets/index-doc.js", "browser-0123456789abcdef", "tab-0123456789abcdef"
	schemaVersion := strconv.Itoa(pmdoc.SchemaVersion())
	query := url.Values{
		"schema_version":                  {schemaVersion},
		"schema_creatable":                {strconv.Itoa(pmdoc.SchemaCreatable())},
		contracts.LiveSocketWebBuildParam: {build},
		contracts.WebSocketBrowserParam:   {browser},
		contracts.WebSocketTabParam:       {tab},
	}
	logged := captureLog(t)
	peer := docstest.Dial(t, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/doc/"+room+"?"+query.Encode(),
		http.Header{"Cookie": []string{cookie.Name + "=" + cookie.Value}}, room, crdt.New())
	if scope, err := peer.AwaitAuthentication(t, schemaVersion); err != nil || scope != "read-write" {
		t.Fatalf("the document socket is authenticated %q (%v), want read-write", scope, err)
	}
	peer.Close()
	line := awaitSocketLine(t, logged, accesslog.DocumentSocketRoute)
	held := accesslogtest.Fields(t, line)
	for _, want := range []struct{ key, value string }{
		{"status", "101"}, {"caller_kind", "user"}, {"caller", signedInLogin},
	} {
		if got, named := accesslogtest.Value(held, want.key); !named || got != want.value {
			t.Errorf("the document socket's line %q does not carry %q", line, want.key+"="+want.value)
		}
	}
	requirePageFields(t, line, map[string]string{"web_build": build, "web_browser": browser, "web_tab": tab})
	if strings.Contains(line, "schema_") {
		t.Errorf("the document socket's line %q names a parameter of its query that is not the page's", line)
	}
}

// A list read with a routed issue reads the listener's session list, and its line says how long
// that took as roster_wait_ms. The stored copy is stale at every read (a TTL of zero), so the read
// waits on a fetch from a listener that answers 40 ms late, and its roster_wait_ms is at least
// that. A list with no routed issue reads no roster, and its line carries 0 there. Both lines
// count the statements their reads ran.
func TestAListReadsLineNamesItsWaitForTheListenersSessions(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	const late = 40 * time.Millisecond
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		testwait.Pause(late)
		_, _ = w.Write([]byte(`[{"session_id":"ses-sre","title":"worker","roles":["sre"]}]`))
	}))
	t.Cleanup(listener.Close)
	// The listener client's window and the roster read's timeout run on the wall clock, and the row
	// needs neither to end it: both are set past the run, out of reach on any machine.
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL, envoyTimeout: pastTheRun})
	served.rosters.ttl, served.rosters.silenceTTL, served.rosters.timeout = 0, 0, pastTheRun
	key := routedIssueKey(t, handler, "role:sre")
	seedTestProject(t, database)
	logged := captureLog(t)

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

	lines := accessLines(t, logged)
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

// unkeyedHashes are the hashes of the search query names that a reader of the log could make
// without the server's key, each cut to the 16 hex characters the line keeps: SHA-256 of q,
// SHA-256 of the normalized request searchRequestKey hashes, and HMAC-SHA256 of that request under
// the empty key. The normalized request is written here from the parameters as D5 lists them,
// not by the server's own code, for a search that names no updated_since, kind, limit or offset and
// asks for no display trees; its as_of is the cut, in RFC 3339 UTC to the microsecond as a cut
// holds it, or empty for a search of the present.
func unkeyedHashes(t *testing.T, query url.Values) []string {
	t.Helper()
	asOf := ""
	if query.Has(asOfParameter) {
		cut, err := time.Parse(time.RFC3339Nano, query.Get(asOfParameter))
		if err != nil {
			t.Fatalf("read the search's as_of %q: %v", query.Get(asOfParameter), err)
		}
		asOf = cut.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)
	}
	q := strings.TrimSpace(query.Get("q"))
	normalized, _ := json.Marshal([]any{q, query.Get("project"), query.Get("number_project"), query.Get("status"),
		query.Get("author"), "", 0, searchDefaultLimit, 0, query.Get("keywords_only") == "true", false, asOf})
	textSum := sha256.Sum256([]byte(q))
	requestSum := sha256.Sum256(normalized)
	emptyKey := hmac.New(sha256.New, nil)
	emptyKey.Write(normalized)
	return []string{
		hex.EncodeToString(textSum[:])[:16],
		hex.EncodeToString(requestSum[:])[:16],
		hex.EncodeToString(emptyKey.Sum(nil))[:16],
	}
}

// A search's request line names the keyed hash of its request as search_key, 16 hex characters,
// and the statement it chose as search_shape, in each shape a search takes: keywords alone,
// keywords because no embedder answered, each of the three meaning statements, a broadened run
// of a keyword and of a meaning search, and none for a query of stop words alone, which runs no
// statement. A keyword fallback is recorded separately from the original meaning shape.
// The line holds no query text and no hash of it a reader could make without the key
// (R5b): not the SHA-256 of q, not the SHA-256 of the normalized request, and not its HMAC under
// the empty key. The fixture is TestEverySearchStatementRunsInsideItsBoundedTransaction's, which
// reaches each shape.
func TestASearchsRequestLineNamesItsKeyAndShape(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	const degradedQuery, broadenedQuery = "lighthouse keeper", "lighthouse zzzabsent"
	embedder := refusingQueryEmbedder{
		fakeEmbedder: &fakeEmbedder{vectors: map[string][]float32{broadenedQuery: queryVector()}},
		refused:      degradedQuery,
	}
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
		{"keywords only, broadened", "/api/v1/search/results",
			url.Values{"q": {broadenedQuery}, "keywords_only": {"true"}}, "keyword+broadened"},
		{"meaning, broadened", "/api/v1/search",
			url.Values{"q": {broadenedQuery}}, "meaning-every+broadened"},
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
		endSearchStatementsAt(t, 100*time.Millisecond)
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
		endSearchStatementsAt(t, bound)
		settings := searchKeywordScan
		searchKeywordScan = []string{`set local statement_timeout = 'not a duration'`}
		t.Cleanup(func() { searchKeywordScan = settings })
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
		endSearchStatementsAt(t, bound)
		settings := searchKeywordScan
		searchKeywordScan = []string{`set local statement_timeout = 'not a duration'`}
		t.Cleanup(func() { searchKeywordScan = settings })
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
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	const degradedQuery = "lighthouse keeper"
	embedder := refusingQueryEmbedder{fakeEmbedder: &fakeEmbedder{vectors: map[string][]float32{}}, refused: degradedQuery}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, clock: clocktest.Held()})
	issue := createInteractionIssue(t, handler, "CUTSHAPE", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	searchComment(t, handler, issue.Key, "alice", "The lighthouse keeper logs the tide at dawn.")
	processAllPending(t, database, embedder)
	awaitBackgroundWrites(t, served)
	awaitSafeHorizon(t, served)
	cut := databaseCut(t, database)
	awaitTextVersionsPast(t, database, cut)
	logged := captureLog(t)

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
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "MOVE", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	awaitBackgroundWrites(t, served)
	awaitSafeHorizon(t, served)
	earlier := databaseCut(t, database)
	later := testwait.Until(t, "the database's clock to read a cut past the earlier one, "+earlier.String()+" (the cut last read)", func() (asof.Cut, bool) {
		cut := databaseCut(t, database)
		return cut, cut.Time().After(earlier.Time())
	})
	awaitTextVersionsPast(t, database, later)
	logged := captureLog(t)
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
// test answer the same search under two keys, each server holds a key of 32 bytes, and no line
// either server wrote, from its registration to its answer, holds either key in hex.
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

// The answerer's own search (goingSearch) runs on a context of the going request's, which still
// carries that request's line, and names no search on it: it holds no key, so it notes no
// shape either, and the going line carries neither field. The search finds the issue, so a
// statement ran and would have been noted.
func TestTheAnswerersSearchNamesNoSearchOnItsRequestLine(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	const goingRoute = "/api/v1/going/requests"
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "GOING", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	logged := captureLog(t)
	found := 0
	accesslog.HandlerFunc(goingRoute, func(w http.ResponseWriter, r *http.Request) {
		hits, err := served.goingSearch(searchorigin.ForAnswerRun(r), "GOING", model.Actor{})(r.Context(), "lighthouse")
		if err != nil {
			t.Errorf("the answerer's search: %v", err)
		}
		for _, hit := range hits {
			if hit.ID == issue.Key {
				found++
			}
		}
	}).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, goingRoute, nil))
	if found == 0 {
		t.Fatalf("the answerer's search did not find %s, so no statement ran", issue.Key)
	}
	lines := accessLines(t, logged)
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
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	rig := newAsOfRig(t)
	issue := createInteractionIssue(t, rig.handler, "CUTLOG", "Read at a cut", "")
	rig.settle(t)
	cut := rig.cut(t)
	awaitDatabasePast(t, rig.database, cut.Time())
	token := rig.cutCaller(t, cut)
	logged := captureLog(t)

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
