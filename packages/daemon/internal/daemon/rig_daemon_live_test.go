//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/natsauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type rigDaemonLive struct {
	*rigDaemon
	req                           rigDaemonRequest
	file                          rigWorldFile
	local                         *localRuntime
	routes                        *rigRuntime
	role                          claim.Role
	moment                        claim.Token
	paneURL                       string
	replaced, session, sessionDir string
	generation                    uint64
	readyAt                       time.Time
	inTurnAt                      time.Time
	merged                        bool
	ghLogOffset                   int64
	pushOffset                    int64
	reviewBarrier                 chan chan struct{}
	origin                        string
	git                           fixturegit.Runner
	pushes                        []rigDaemonPush
}

func (l *rigDaemonLive) dispatchPerson() rigDispatch {
	l.t.Helper()
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	request, err := http.NewRequestWithContext(l.t.Context(), http.MethodGet, l.req.DispatchURL+"/auth/_dev/signin?login=alice", nil)
	if err != nil {
		l.t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		l.t.Fatalf("sign the person in to the run's Dispatch: %v", err)
	}
	response.Body.Close()
	cookies := response.Cookies()
	at := slices.IndexFunc(cookies, func(cookie *http.Cookie) bool { return cookie.Name == "dsession" })
	if response.StatusCode != http.StatusFound || at < 0 {
		l.t.Fatalf("sign the person in to the run's Dispatch: HTTP %d, want 302 with a session cookie", response.StatusCode)
	}
	base, err := url.Parse(l.req.DispatchURL)
	if err != nil {
		l.t.Fatal(err)
	}
	return rigDispatch{base: l.req.DispatchURL, cookie: cookies[at], origin: base.Scheme + "://" + base.Host}
}

func (l *rigDaemonLive) awaitMomentRole() {
	l.t.Helper()
	token, err := os.ReadFile(l.req.EnvoyTokenFile)
	if err != nil {
		l.t.Fatal(err)
	}
	envoy := notify.New(l.req.EnvoyURL, strings.TrimSpace(string(token)))
	testwait.WithinPolling(l.t, stepRecordsWait, 200*time.Millisecond, "Envoy to list the real pane as the live holder of "+string(l.moment), func() bool {
		holder, err := envoy.RoleHolder(l.t.Context(), string(l.moment))
		return err == nil && holder.Session == l.session && holder.State == notify.StateLive
	})
}

func rigLiveProof(t *testing.T, req rigDaemonRequest, natsURL string) liveProof {
	t.Helper()
	cfg := testConfig(t)
	cfg.NatsURLs = []string{natsURL}
	cfg.DispatchTokenFile, cfg.DispatchTokenBroker = req.DispatchTokenFile, true
	cfg.EnvoyURL, cfg.EnvoyTokenFile = req.EnvoyURL, req.EnvoyTokenFile
	p := liveProof{t: t, cfg: cfg, records: record.NewStore()}
	conn, err := natsauth.Connect(cfg.NatsURLs, "", t.Name())
	if err != nil {
		t.Fatalf("connect to the run's NATS, RIG_TEXTS_NATS_URL: %v", err)
	}
	t.Cleanup(conn.Close)
	if p.js, err = jetstream.New(conn); err != nil {
		t.Fatalf("open JetStream on the run's NATS: %v", err)
	}
	ctx := context.Background()
	if _, err := p.js.Stream(ctx, "ENVOY_NOTIFICATIONS"); errors.Is(err, jetstream.ErrStreamNotFound) {
		testnats.CreateStream(t, p.js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	} else if err != nil {
		t.Fatalf("read the stream ENVOY_NOTIFICATIONS of the run's NATS: %v", err)
	}
	if p.st, err = testpg.OpenStore(ctx, cfg.PostgresDSN); err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(p.st.Close)
	migrateTestStore(t, ctx, cfg.PostgresDSN, p.st)
	return p
}

func installRigPushHook(t *testing.T, origin, branch string) {
	t.Helper()
	script := fmt.Sprintf(`#!/bin/sh
while read -r old head ref; do
  [ "$ref" = %q ] || continue
  [ "$head" != 0000000000000000000000000000000000000000 ] || continue
  key="$$ $head"
  printf '%%s\n' "$key" >> rig-pushes || exit 1
  for i in $(seq 1 300); do
    if [ -f rig-synced ] && grep -Fxq -- "$key" rig-synced; then
      exit 0
    fi
    sleep 0.1
  done
  echo "the rig did not synchronize $head within 30 seconds" >&2
done
`, "refs/heads/"+branch)
	if err := execfile.Write(filepath.Join(origin, "hooks", "post-receive"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

func (l *rigDaemonLive) lastPush() (rigDaemonPush, bool) {
	if n := len(l.pushes); n > 0 {
		return l.pushes[n-1], true
	}
	return rigDaemonPush{}, false
}

type rigCallBody struct {
	ClaimToken     string `json:"claimToken"`
	SessionID      string `json:"sessionId"`
	OmpSessionFile string `json:"ompSessionFile"`
	Generation     uint64 `json:"generation"`
}

func (l *rigDaemonLive) awaitReady(stop <-chan os.Signal) {
	t := l.t
	t.Helper()
	poll := time.NewTicker(200 * time.Millisecond)
	defer poll.Stop()
	for l.session == "" {
		select {
		case <-stop:
			t.Fatalf("SIGTERM came before the daemon took the ready of %s's real pane", l.moment)
		case <-poll.C:
		}
		for _, call := range l.calls.all() {
			var body rigCallBody
			if call.Method != http.MethodPost || call.Path != "/legion/v1/claims/ready" || call.Status != http.StatusNoContent ||
				json.Unmarshal(call.Body, &body) != nil || body.ClaimToken != string(l.moment) || body.SessionID == l.replaced {
				continue
			}
			l.session, l.generation = body.SessionID, body.Generation
			if l.readyAt, _ = time.Parse(time.RFC3339Nano, call.At); l.readyAt.IsZero() {
				l.readyAt = time.Now()
			}
			break
		}
		if l.session == "" && len(l.local.LaunchesOf(l.moment)) > 0 && !l.paneAlive() {
			t.Fatalf("the real pane of %s ended before the daemon took its ready; its logs are under %s", l.moment, l.req.PaneLogs)
		}
	}
	for _, call := range l.calls.all() {
		var body rigCallBody
		if call.Method == http.MethodPost && call.Path == "/legion/v1/claims/register" && call.Status == http.StatusOK &&
			json.Unmarshal(call.Body, &body) == nil && body.SessionID == l.session {
			l.sessionDir = filepath.Dir(body.OmpSessionFile)
		}
	}
	if l.sessionDir == "" {
		t.Fatalf("the recorded calls hold no registration of %s's real session %s", l.moment, l.session)
	}
	if held := l.d.claim(l.moment).Session; held != l.session {
		t.Fatalf("the daemon took the ready of %s from %s, and its claim names %q", l.moment, l.session, held)
	}
	t.Logf("the daemon took the ready of %s's real pane, session %s at generation %d, which replaced %q", l.moment, l.session, l.generation, l.replaced)
}

type rigDaemonReady struct {
	DaemonURL    string  `json:"daemonUrl"`
	Claim        string  `json:"claim"`
	Session      string  `json:"session"`
	Replaced     *string `json:"replaced"`
	Generation   uint64  `json:"generation"`
	Head         string  `json:"head"`
	SystemPrompt string  `json:"systemPrompt"`
	SessionDir   string  `json:"sessionDir"`
}

func (l *rigDaemonLive) writeReady(path string) {
	t := l.t
	t.Helper()
	prompt := runtime.SecretFilePath(l.cfg.StateDir, string(l.moment)+"-"+runtime.SystemPromptFile)
	if _, err := os.Stat(prompt); err != nil {
		t.Fatalf("the local runtime wrote no prompt file for %s: %v", l.moment, err)
	}
	var replaced *string
	if l.replaced != "" {
		replaced = &l.replaced
	}
	writeRigFile(t, path, rigDaemonReady{DaemonURL: l.paneURL, Claim: string(l.moment), Session: l.session, Replaced: replaced,
		Generation: l.generation, Head: l.world.head, SystemPrompt: prompt, SessionDir: l.sessionDir})
}

func (l *rigDaemonLive) beforeReviewCompletion(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/legion/v1/handoff/complete" {
			done := make(chan struct{})
			select {
			case l.reviewBarrier <- done:
			case <-r.Context().Done():
				return
			case <-l.t.Context().Done():
				return
			}
			select {
			case <-done:
			case <-r.Context().Done():
				return
			case <-l.t.Context().Done():
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

type rigDaemonStatus struct {
	At        string          `json:"at"`
	PaneAlive bool            `json:"paneAlive"`
	Turn      string          `json:"turn"`
	Activity  json.RawMessage `json:"activity"`
	Completed bool            `json:"completed"`
}

func (l *rigDaemonLive) captureWordTestEvidence(push rigDaemonPush) {
	l.t.Helper()
	captureWordTestEvidence(l.t, l.git, &l.file, l.req.World, l.req.RunDir, l.origin, push)
}

func (l *rigDaemonLive) writeStatus(path string) {
	l.t.Helper()
	status := rigDaemonStatus{At: time.Now().UTC().Format(time.RFC3339Nano), PaneAlive: l.paneAlive(), Turn: "idle", Activity: json.RawMessage("null")}
	calls := l.calls.all()
	status.Completed = l.handoffCompleted(calls)
	if claimHeldIn(l.d.claim(l.moment), supervise.StateWorking, nil) {
		status.Turn, l.inTurnAt = "running", time.Now()
	} else {
		since := l.readyAt
		if l.inTurnAt.After(since) {
			since = l.inTurnAt
		}
		status.Activity = l.activitySince(calls, since)
	}
	writeRigFile(l.t, path, status)
}

func (l *rigDaemonLive) handoffCompleted(calls []rigDaemonCall) bool {
	grants := make(map[string]bool)
	for _, call := range calls {
		if call.Method != http.MethodPost || call.Status/100 != 2 {
			continue
		}
		var grant struct {
			ID string `json:"grantId"`
		}
		switch call.Path {
		case "/legion/v1/grants":
			var request struct {
				SessionID string `json:"sessionId"`
			}
			if json.Unmarshal(call.Body, &request) == nil && request.SessionID == l.session &&
				json.Unmarshal(call.Answer, &grant) == nil && grant.ID != "" {
				grants[grant.ID] = true
			}
		case "/legion/v1/handoff/complete":
			if json.Unmarshal(call.Body, &grant) == nil && grants[grant.ID] {
				return true
			}
		}
	}
	return false
}

func (l *rigDaemonLive) activitySince(calls []rigDaemonCall, since time.Time) json.RawMessage {
	newest := json.RawMessage("null")
	for _, call := range calls {
		var body struct {
			SessionID string          `json:"sessionId"`
			Activity  json.RawMessage `json:"activity"`
		}
		at, err := time.Parse(time.RFC3339Nano, call.At)
		if err != nil || call.Method != http.MethodPost || call.Path != "/legion/v1/claims/activity" || call.Status/100 != 2 ||
			json.Unmarshal(call.Body, &body) != nil || body.SessionID != l.session || !at.After(since) {
			continue
		}
		newest = body.Activity
	}
	return newest
}

func (l *rigDaemonLive) paneAlive() bool {
	l.local.mu.Lock()
	pane := l.local.panes[l.moment]
	l.local.mu.Unlock()
	if pane == nil {
		return false
	}
	select {
	case <-pane.done:
		return false
	default:
		return true
	}
}
