package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
)

const releaseOneBrokerOrigin = "https://dispatch-under-test.example"

func releaseOneBrokerEnv(t *testing.T, broker *ciphertokentest.StubBroker) map[string]string {
	t.Helper()
	return map[string]string{
		"DISPATCH_AGENT_SECRETS_URL":                broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "agent-secrets-account-token", "dispatch-account-token\n"),
		"DISPATCH_SERVER_URL":                       releaseOneBrokerOrigin,
	}
}

const releaseOneDeliverySweepLease = conversations.DeliveryResumeLease

func releaseOneAwaitPasses(t *testing.T, database *store.Store, lease string, passes int, what string) {
	t.Helper()
	var since time.Time
	if err := database.Pool.QueryRow(context.Background(), `select now()`).Scan(&since); err != nil {
		t.Fatalf("%s: read the database's clock: %v", what, err)
	}
	testwait.Until(t, fmt.Sprintf("%s: %d periods of %s's passes after %s", what, passes, lease, since.Format(time.RFC3339Nano)), func() (string, bool) {
		var boundary *time.Time
		var period *int64
		if err := database.Pool.QueryRow(context.Background(), `
			select max(boundary), min(period_ns) from duty_passes where lease = $1 or lease like $1 || '/%'`, lease).Scan(&boundary, &period); err != nil {
			t.Fatalf("%s: read %s's passes: %v", what, lease, err)
		}
		if boundary == nil || period == nil {
			return "no pass recorded", false
		}
		return "the last period served began at " + boundary.Format(time.RFC3339Nano),
			!boundary.Before(since.Add(time.Duration(passes-1) * time.Duration(*period)))
	})
}

func forgetReleaseOnePasses(t *testing.T, database *store.Store) {
	t.Helper()
	releaseOneExecDropped(t, database, "forget the periods the leased loops served", `delete from duty_passes`)
}

func awaitReleaseOnePassRecorded(t *testing.T, database *store.Store, lease, what string) {
	t.Helper()
	testwait.Until(t, what+": a pass of "+lease+" to be recorded", func() (int, bool) {
		var passes int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from duty_passes where lease = $1 or lease like $1 || '/%'`, lease).Scan(&passes); err != nil {
			t.Fatalf("count %s's recorded passes: %v", lease, err)
		}
		return passes, passes > 0
	})
}

func releaseOneStrings(t *testing.T, database *store.Store, what, sql string, args ...any) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), sql, args...)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return values
}

type releaseOneSend struct {
	key, target string
	kept        bool
}

func (s releaseOneSend) post() string {
	id, _, _ := strings.Cut(s.key, ":")
	return id
}

type releaseOneListener struct {
	fronts map[string]string

	mu       sync.Mutex
	answered []releaseOneSend
}

func startReleaseOneListener(t *testing.T, senders ...string) *releaseOneListener {
	t.Helper()
	l := &releaseOneListener{fronts: map[string]string{}}
	for _, sender := range senders {
		server := httptest.NewServer(http.HandlerFunc(l.serve))
		t.Cleanup(server.Close)
		l.fronts[sender] = server.URL
	}
	return l
}

func (l *releaseOneListener) env(sender string) map[string]string {
	return map[string]string{
		"ENVOY_URL":           l.fronts[sender],
		"DISPATCH_TEST_HOOKS": "1",
		"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": "2s",
	}
}

func (l *releaseOneListener) awaitSend(t *testing.T, post, what string) {
	t.Helper()
	testwait.Until(t, what+": the listener to answer a send of "+post, func() ([]releaseOneSend, bool) {
		l.mu.Lock()
		defer l.mu.Unlock()
		return slices.Clone(l.answered), slices.ContainsFunc(l.answered, func(send releaseOneSend) bool { return send.post() == post })
	})
}

func (l *releaseOneListener) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
		session := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session_id": session, "title": session, "state": "live", "machine_id": "m1", "host": "m1",
			"roles": []string{}, "capabilities": []string{"btw", "aside", "steer"},
		})
	case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
		_ = json.NewEncoder(w).Encode([]map[string]any{})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(listenerwire.RoleRefusal{
			Error: "no session holds role " + strings.TrimPrefix(r.URL.Path, "/v1/roles/"), Reason: roleholder.Unclaimed, Answering: true,
		})
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/successors"):
		session := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sessions/"), "/successors")
		_ = json.NewEncoder(w).Encode(listenerwire.SessionSuccessors{SessionID: session, Principal: "session:" + session, Successors: []string{}})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
		var send listenerwire.SendRequest
		if err := json.Unmarshal(body, &send); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if send.Role != "" {
			l.answerKept(w, send.IdempotencyKey, send.TargetSession)
			return
		}
		l.answerSend(w, send.IdempotencyKey, send.TargetSession)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish":
		var publish listenerwire.PublishRequest
		if err := json.Unmarshal(body, &publish); err != nil || !strings.HasPrefix(publish.Topic, contracts.RoleTopicPrefix) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		l.answerKept(w, publish.IdempotencyKey, "")
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (l *releaseOneListener) answerSend(w http.ResponseWriter, key, session string) {
	l.mu.Lock()
	duplicate := slices.Contains(l.answered, releaseOneSend{key: key, target: session})
	l.answered = append(l.answered, releaseOneSend{key: key, target: session})
	count := len(l.answered)
	l.mu.Unlock()
	_ = json.NewEncoder(w).Encode(map[string]any{
		"event_id": fmt.Sprintf("release-one-envelope-%d", count), "recipient": session, "state": "connected", "duplicate": duplicate,
	})
}

func (l *releaseOneListener) answerKept(w http.ResponseWriter, key, session string) {
	l.mu.Lock()
	l.answered = append(l.answered, releaseOneSend{key: key, target: session, kept: true})
	count := len(l.answered)
	l.mu.Unlock()
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"event_id": fmt.Sprintf("release-one-kept-%d", count), "recipient": session, "kept": true, "kept_reason": roleholder.Unclaimed,
		"kept_until": time.Now().Add(roleholder.KeptRoleWindow).UnixMilli(),
	})
}

func releaseOneEnv(parts ...map[string]string) map[string]string {
	env := map[string]string{}
	for _, part := range parts {
		maps.Copy(env, part)
	}
	return env
}

func releaseOneCall(t *testing.T, p *dispatchProcess, method, path string, body any, header http.Header) httpAnswer {
	t.Helper()
	if body == nil {
		return p.send(t, method, path, "", header)
	}
	header = header.Clone()
	header.Set("Content-Type", "application/json")
	return p.send(t, method, path, jsonBody(t, body), header)
}

func releaseOneDirectPost(t *testing.T, p *dispatchProcess, session, body string) string {
	t.Helper()
	answer := releaseOneCall(t, p, http.MethodPost, "/api/v2/agents/"+session+"/comments",
		map[string]any{"body": body, "delivery": "steer"}, keyedAs(uuid.NewString()))
	var post struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer.body, &post); answer.status != http.StatusCreated || err != nil || post.ID == "" {
		t.Fatalf("alice's direct post to %s: %s (%v), want 201 with its id", session, answer, err)
	}
	return post.ID
}

func releaseOneErrorLines(p *dispatchProcess) []dispatchlog.Line {
	sweepFailed := logLine("dispatch: delivery sweep failed")
	return slices.DeleteFunc(p.serverLines(), func(line dispatchlog.Line) bool {
		return line.Level != "ERROR" && !sweepFailed.holds(line)
	})
}
