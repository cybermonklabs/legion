package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testport"
)

// TestSwitchRefusedWhileDevboxTokenLive drives the unmounted switch handler under the owner's
// viewer. The project stays closing until it is old enough and the broker counts zero live tokens.
func TestSwitchRefusedWhileDevboxTokenLive(t *testing.T) {
	const key, other = "CLOSE", "BACK"
	var keyRequests, otherRequests, live atomic.Int32
	var unavailable atomic.Bool
	expiry := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	broker := &httptest.Server{Listener: listener, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		project := r.URL.Query().Get("project")
		switch project {
		case key:
			keyRequests.Add(1)
		case other:
			otherRequests.Add(1)
		default:
			t.Errorf("broker request named unexpected project %q", project)
		}
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/v1/admin/machine-tokens?project="+project {
			t.Errorf("broker request = %s %s, want GET count of %s", r.Method, r.URL.RequestURI(), project)
		}
		if r.Header.Get("Authorization") != "Bearer "+credentialTestAccountToken {
			t.Error("broker count did not present Dispatch's account bearer")
		}
		if unavailable.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		count := live.Load()
		var last *time.Time
		if count > 0 {
			last = &expiry
		}
		WriteJSON(w, http.StatusOK, map[string]any{"project": project, "live_tokens": count, "last_expires_at": last})
	})}}
	broker.Start()
	t.Cleanup(broker.Close)

	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{agentSecretsURL: broker.URL})
	createSuggestionProject(t, handler, key)
	createSuggestionProject(t, handler, other)
	by := model.Actor{Kind: "user", ID: "alice", Proven: true, Credential: &model.Credential{Scopes: []string{model.ScopePerson}}}
	ctx := t.Context()
	ownerCtx := testViewer(t, ctx, personViewer(t, database, "alice"))
	switchPrivate := func(project string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequestWithContext(ownerCtx, http.MethodPatch, "/api/v1/projects/"+project+"/access", nil)
		response := httptest.NewRecorder()
		served.answerSwitchToPrivate(response, r, project, by)
		return response
	}
	readClosing := func(project string, wantVisibility string) *time.Time {
		t.Helper()
		var since *time.Time
		var visibility string
		err := database.Pool.QueryRow(ctx, `select closing_since, visibility from projects where key = $1`, project).Scan(&since, &visibility)
		if err != nil || visibility != wantVisibility {
			t.Fatalf("read closing state of %s: visibility %q, error %v; want %q", project, visibility, err, wantVisibility)
		}
		return since
	}
	checkMembership := func(project string, closed bool) {
		t.Helper()
		answer, err := access.Answer(ctx, database.Pool, project, by.ID)
		if err != nil || answer.ClosedToDeveloperBoxes != closed {
			t.Fatalf("membership answer of %s = %+v, %v; want closed_to_developer_boxes %t", project, answer, err, closed)
		}
		raw, err := json.Marshal(answer)
		if err != nil || !strings.Contains(string(raw), `"closed_to_developer_boxes":`+strconv.FormatBool(closed)) {
			t.Fatalf("membership JSON of %s = %s, %v; want closed_to_developer_boxes %t", project, raw, err, closed)
		}
	}

	expectRefusal(t, "switch "+key, switchPrivate(key), http.StatusConflict, "DEVELOPER_BOX_TOKENS_LIVE", key, "counts 0 live")
	if readClosing(key, model.ProjectPublic) == nil {
		t.Fatal("the first switch did not commit the closing start time")
	}
	checkMembership(key, true)
	if _, err := database.Pool.Exec(ctx, `update projects set closing_since = statement_timestamp() - interval '61 seconds' where key = $1`, key); err != nil {
		t.Fatalf("age the closing state: %v", err)
	}
	live.Store(1)
	expectRefusal(t, "switch "+key, switchPrivate(key), http.StatusConflict, "DEVELOPER_BOX_TOKENS_LIVE", key, "counts 1 live", expiry.Format(time.RFC3339))
	unavailable.Store(true)
	expectRefusal(t, "switch "+key, switchPrivate(key), http.StatusServiceUnavailable, "DEVELOPER_BOX_TOKENS_UNAVAILABLE", key)
	if readClosing(key, model.ProjectPublic) == nil {
		t.Fatal("the broker outage cleared the closing state")
	}
	unavailable.Store(false)
	live.Store(0)
	response := switchPrivate(key)
	if response.Code != http.StatusOK {
		t.Fatalf("switch with zero live tokens and an aged closing state = %d %s, want 200", response.Code, response.Body.String())
	}
	project := decodeBody[model.ProjectAccess](t, response)
	if project.Project != key || project.Visibility != model.ProjectPrivate || project.ClosingSince != nil || readClosing(key, model.ProjectPrivate) != nil {
		t.Fatalf("the completed switch did not leave %s private with no closing state: %+v", key, project)
	}
	checkMembership(key, true)

	expectRefusal(t, "switch "+other, switchPrivate(other), http.StatusConflict, "DEVELOPER_BOX_TOKENS_LIVE")
	checkMembership(other, true)
	if err := access.WriteWithBucket(ownerCtx, deps.Store.Pool.Begin, access.NoBucket(), func(tx pgx.Tx, bucket *access.BucketWrite) error {
		_, _, err := access.SetVisibility(ownerCtx, tx, bucket, deps.Events, other, model.ProjectPublic, by)
		return err
	}); err != nil {
		t.Fatalf("set the closing project public: %v", err)
	}
	if readClosing(other, model.ProjectPublic) != nil {
		t.Fatal("setting the project public did not clear its closing state")
	}
	checkMembership(other, false)
	if first, second := keyRequests.Load(), otherRequests.Load(); first != 4 || second != 1 {
		t.Fatalf("the broker received %d count requests for %s and %d for %s, want 4 and 1", first, key, second, other)
	}

	// A Slack channel belongs to one closing or private project: a switch of BACK naming a channel
	// CLOSE, now private, names is refused before it starts BACK's closing state, with the
	// shared-channel refusal's own answer, and asks the broker nothing.
	if _, err := database.Pool.Exec(ctx, `update projects set slack_channels = '{C0SHARED001}' where key = any($1)`, []string{key, other}); err != nil {
		t.Fatalf("name one Slack channel on %s and %s: %v", key, other, err)
	}
	expectRefusal(t, "switch "+other+" naming "+key+"'s Slack channel", switchPrivate(other), http.StatusConflict, "SLACK_CHANNEL_SHARED", "C0SHARED001")
	if readClosing(other, model.ProjectPublic) != nil {
		t.Fatalf("the refused switch left %s closing", other)
	}
	if second := otherRequests.Load(); second != 1 {
		t.Fatalf("the refused switch asked the broker for %s's count: %d requests, want 1 as before", other, second)
	}
}
