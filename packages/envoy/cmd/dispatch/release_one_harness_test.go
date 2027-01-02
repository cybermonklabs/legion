package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/cmdtest"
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

const releaseOneRelayWait = 120 * time.Second

const releaseOneSweep = 2 * time.Second

type releaseOneSend struct {
	sender    string
	key       string
	target    string
	duplicate bool
	kept      bool
	frame     json.RawMessage
}

func (s releaseOneSend) post() string {
	key := strings.TrimPrefix(s.key, "definition:")
	id, _, _ := strings.Cut(key, ":")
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
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { l.serve(sender, w, r) }))
		t.Cleanup(server.Close)
		l.fronts[sender] = server.URL
	}
	return l
}

func (l *releaseOneListener) env(sender string) map[string]string {
	return map[string]string{
		"ENVOY_URL":           l.fronts[sender],
		"DISPATCH_TEST_HOOKS": "1",
		"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": releaseOneSweep.String(),
	}
}

func (l *releaseOneListener) sendsOf(post string) []releaseOneSend {
	l.mu.Lock()
	defer l.mu.Unlock()
	var of []releaseOneSend
	for _, send := range l.answered {
		if send.post() == post {
			of = append(of, send)
		}
	}
	return of
}

func (l *releaseOneListener) awaitSends(t *testing.T, post string, count int, within time.Duration, what string) []releaseOneSend {
	t.Helper()
	began := time.Now()
	sends := testwait.Until(t, fmt.Sprintf("%s: the listener to answer %d sends of %s", what, count, post), func() ([]releaseOneSend, bool) {
		sends := l.sendsOf(post)
		return sends, len(sends) >= count
	})
	if took := time.Since(began); took > within {
		t.Fatalf("%s: the listener answered %d sends of %s after %v, want within %v: %+v", what, count, post, took, within, sends)
	}
	return sends
}

func (l *releaseOneListener) serve(sender string, w http.ResponseWriter, r *http.Request) {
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
		role := strings.TrimPrefix(r.URL.Path, "/v1/roles/")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(listenerwire.RoleRefusal{Error: "no session holds role " + role, Reason: roleholder.Unclaimed, Answering: true})
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/successors"):
		session := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sessions/"), "/successors")
		_ = json.NewEncoder(w).Encode(listenerwire.SessionSuccessors{SessionID: session, Principal: "session:" + session, Successors: []string{}})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
		var send listenerwire.SendRequest
		if err := json.Unmarshal(body, &send); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		l.answer(w, sender, send.MessageBody, send.TargetSession, send.Role != "")
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish":
		var publish listenerwire.PublishRequest
		if err := json.Unmarshal(body, &publish); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		l.answer(w, sender, publish.MessageBody, "", true)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (l *releaseOneListener) answer(w http.ResponseWriter, sender string, body listenerwire.MessageBody, session string, kept bool) {
	send := releaseOneSend{sender: sender, key: body.IdempotencyKey, target: session, kept: kept}
	if body.Payload != nil {
		send.frame = json.RawMessage(*body.Payload)
	}
	l.mu.Lock()
	send.duplicate = !kept && slices.ContainsFunc(l.answered, func(prior releaseOneSend) bool {
		return prior.key == send.key && prior.target == session && !prior.kept
	})
	l.answered = append(l.answered, send)
	envelope := fmt.Sprintf("release-one-envelope-%d", len(l.answered))
	l.mu.Unlock()
	if kept {
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event_id": envelope, "recipient": session, "kept": true, "kept_reason": roleholder.Unclaimed,
			"kept_until": time.Now().Add(roleholder.KeptRoleWindow).UnixMilli(),
		})
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"event_id": envelope, "recipient": session, "state": "connected", "duplicate": send.duplicate,
	})
}

func releaseOneEnv(base map[string]string, more ...map[string]string) map[string]string {
	env := map[string]string{}
	for _, one := range append([]map[string]string{base}, more...) {
		for name, value := range one {
			env[name] = value
		}
	}
	return env
}

func releaseOneCall(t *testing.T, p *dispatchProcess, method, path string, body any, header http.Header) httpAnswer {
	t.Helper()
	text := ""
	switch value := body.(type) {
	case nil:
	case string:
		text = value
	default:
		text = jsonBody(t, value)
	}
	if text != "" && header.Get("Content-Type") == "" {
		header = header.Clone()
		header.Set("Content-Type", "application/json")
	}
	return p.send(t, method, path, text, header)
}

func asReleaseOnePerson() http.Header { return asUser(dispatchTestLogin) }

func asReleaseOneKeyed(key string) http.Header {
	header := asUser(dispatchTestLogin)
	header.Set("Idempotency-Key", key)
	return header
}

func requireReleaseOneStatus(t *testing.T, what string, answer httpAnswer, status int) httpAnswer {
	t.Helper()
	if answer.status != status {
		t.Fatalf("%s: %s, want %d", what, answer, status)
	}
	return answer
}

func releaseOneID(t *testing.T, what string, answer httpAnswer, status int) string {
	t.Helper()
	requireReleaseOneStatus(t, what, answer, status)
	var read struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer.body, &read); err != nil || read.ID == "" {
		t.Fatalf("%s: the answer names no id: %v: %s", what, err, answer)
	}
	return read.ID
}

func releaseOneDirectPost(t *testing.T, p *dispatchProcess, session, body, mode string, replyTo *string) string {
	t.Helper()
	input := map[string]any{"body": body, "delivery": mode}
	if replyTo != nil {
		input["reply_to"] = *replyTo
	}
	return releaseOneID(t, "alice's direct post to "+session,
		releaseOneCall(t, p, http.MethodPost, "/api/v2/agents/"+session+"/comments", input, asReleaseOneKeyed(uuid.NewString())), http.StatusCreated)
}

func releaseOneExec(t *testing.T, database *store.Store, what, sql string, args ...any) int64 {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), sql, args...)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return tag.RowsAffected()
}

func releaseOneScan(t *testing.T, database *store.Store, what, sql string, args []any, into ...any) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), sql, args...).Scan(into...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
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

func releaseOneCount(t *testing.T, database *store.Store, what, sql string, args ...any) int {
	t.Helper()
	var count int
	releaseOneScan(t, database, what, sql, args, &count)
	return count
}

func forgetReleaseOnePasses(t *testing.T, database *store.Store) {
	t.Helper()
	releaseOneExec(t, database, "forget the periods the leased loops served", `delete from duty_passes`)
}

func awaitReleaseOnePassRecorded(t *testing.T, database *store.Store, lease, what string) {
	t.Helper()
	testwait.Until(t, what+": a pass of "+lease+" to be recorded", func() (int, bool) {
		passes := releaseOneCount(t, database, "count "+lease+"'s recorded passes",
			`select count(*) from duty_passes where lease = $1 or lease like $1 || '/%'`, lease)
		return passes, passes > 0
	})
}

// releaseOneErrorLines is each ERROR line of p's log that names one of ids, or any where there are
// none, and each line of a failed delivery sweep, in the forms of p's build.
func releaseOneErrorLines(p *dispatchProcess, ids ...string) []dispatchlog.Line {
	sweepFailed := logLine("dispatch: delivery sweep failed")
	return slices.DeleteFunc(p.serverLines(), func(line dispatchlog.Line) bool {
		named := len(ids) == 0 || slices.ContainsFunc(ids, func(id string) bool { return strings.Contains(line.Raw, id) })
		return !sweepFailed.holds(line) && (line.Level != "ERROR" || !named)
	})
}

func TestTheErrorLinesOfARollAreFoundInTheFormsOfTheirBuild(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
	for _, form := range serverLogForms {
		p := &dispatchProcess{Process: &cmdtest.Process{Output: &cmdtest.LockedBuffer{}}, earlierBuild: !form.current}
		sweep := form.line(t, at, slog.LevelWarn, "dispatch: delivery sweep failed")
		failed := form.line(t, at, slog.LevelError, "dispatch: relay a comment", slog.String("comment_id", "c1"))
		other := form.line(t, at, slog.LevelError, "dispatch: relay a comment", slog.String("comment_id", "c2"))
		for _, line := range []string{form.info(t, "dispatch: listening"), sweep, failed, other} {
			if _, err := p.Output.Write([]byte(line)); err != nil {
				t.Fatal(err)
			}
		}
		for _, row := range []struct {
			ids  []string
			want string
		}{
			{nil, sweep + failed + other},
			{[]string{"c1"}, sweep + failed},
		} {
			if got := rawLines(releaseOneErrorLines(p, row.ids...)) + "\n"; got != row.want {
				t.Errorf("%s: the error lines naming %v are\n%swant\n%s", form.name, row.ids, got, row.want)
			}
		}
	}
}
