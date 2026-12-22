//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const ownerGapSessionBearer = "stall-owner-gap-session-fixture"

// These tests use a receipt-capable listener. A role publishes nothing as a test shortcut:
// it takes the actual frame sent by the listener, then answers its relay reply subject.
// The daemon consumes the resulting notice report from JetStream without an injected fact.
type ownerGapRig struct {
	*pauseDaemonRig
	key, listener string
	conn          *nats.Conn
	reports       *nats.Subscription
	github        *liveGitHub
	mu            sync.Mutex
	publishes     []ownerGapPublish
	refuse        map[string][]ownerGapRefusal
	retryHeld     map[string]bool
	fact          int
	answer        string
	batches       int
	readAt        time.Time
}

type ownerGapPublish struct {
	Topic string `json:"topic"`
	Key   string `json:"dedupe_key"`
}

type ownerGapRefusal struct {
	status int
	body   string
}

func newOwnerGapRig(t *testing.T) *ownerGapRig {
	t.Helper()
	p := newPauseDaemonRig(t, nil)
	r := &ownerGapRig{pauseDaemonRig: p, key: p.issue(1), refuse: map[string][]ownerGapRefusal{},
		retryHeld: map[string]bool{}, answer: "fixture", readAt: time.Now().UTC().Truncate(time.Microsecond).Add(-10 * time.Minute)}
	r.waitFor = func(what string, holds func() bool) {
		testwait.WithinPolling(t, 15*time.Second, 20*time.Millisecond, what, holds)
	}
	r.conn = testnats.Connect(t, p.cfg.NatsURLs[0])
	var err error
	r.reports, err = r.conn.SubscribeSync("notifications.legion." + p.cfg.Project + ".reports")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	var forward http.Handler
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == "/v1/messages/publish" {
			data, err := io.ReadAll(req.Body)
			var sent ownerGapPublish
			if err != nil || json.Unmarshal(data, &sent) != nil {
				t.Error("cannot read the daemon's publish request")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			req.Body = io.NopCloser(bytes.NewReader(data))
			r.mu.Lock()
			r.publishes = append(r.publishes, sent)
			answers := r.refuse[sent.Key]
			if len(answers) > 0 {
				r.refuse[sent.Key] = answers[1:]
				if answers[0].status == http.StatusGatewayTimeout {
					r.retryHeld[sent.Key] = true
				}
			}
			r.mu.Unlock()
			if len(answers) > 0 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(answers[0].status)
				_, _ = io.WriteString(w, answers[0].body)
				return
			}
		}
		forward.ServeHTTP(w, req)
	}))
	// The production daemon signs the proxy origin it calls; the listener
	// verifies it and the scratch broker's daemon identity before owing a receipt.
	origin := "http://" + proxy.Listener.Addr().String()
	broker := sharedScratchBroker()
	r.listener = startOwnerGapListener(t, p.cfg.NatsURLs[0], origin, broker)
	upstream, err := url.Parse(r.listener)
	if err != nil {
		t.Fatal(err)
	}
	forward = httputil.NewSingleHostReverseProxy(upstream)
	proxy.Start()
	t.Cleanup(proxy.Close)
	p.cfg.EnvoyURL = proxy.URL
	useScratchBrokerListener(&p.cfg)
	r.github = &liveGitHub{t: t, key: r.key, number: ownerGapPR, base: "main", sha: ownerGapHead, mergeState: "clean"}
	p.o.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: r.serveGitHub})
	p.o.entrySweep = time.Hour
	p.o.holdOutbox = func(row record.OutboxRow) bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.retryHeld[record.OutboxPublishKey(row.ID, row.CreatedAt)]
	}
	// Keep producer-created rows in the future on the outbox's wall clock. Tests release
	// a particular row only after checking the precondition that it is still the same row.
	p.clock.advance(5 * time.Minute)
	return r
}

// servePublishOutageWrites adds the route used when these tests inject a real
// publish failure. Other tests keep the strict, unchanged board.
func (r *ownerGapRig) servePublishOutageWrites() {
	project := r.cfg.Project
	path := "/api/v2/projects/" + url.PathEscape(project) + "/legion-outages"
	board := sharedScratchBroker().answersWhoami(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != path {
			r.board.ServeHTTP(w, req)
			return
		}
		var write struct {
			Action  string `json:"action"`
			Item    int64  `json:"item"`
			Effect  int64  `json:"effect"`
			Kind    string `json:"kind"`
			Subject string `json:"subject"`
			Episode int64  `json:"episode"`
		}
		key := req.Header.Get(dispatch.IdempotencyKeyHeader)
		if err := json.NewDecoder(req.Body).Decode(&write); err != nil ||
			write.Item <= 0 || write.Effect <= 0 || key != dispatch.OutageKey(project, write.Item, write.Effect) ||
			(write.Action != "join" && write.Action != "end") ||
			(write.Action == "join" && (write.Kind != "notice-publish" || write.Subject != r.key || write.Episode <= 0)) {
			r.t.Errorf("unexpected notice outage write %+v under key %q: %v", write, key, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set(dispatch.IdempotencyKeyHeader, key)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"issue": project + "-99"})
	}))
	server := httptest.NewServer(board)
	r.t.Cleanup(server.Close)
	r.cfg.DispatchURL = server.URL
}

func startOwnerGapListener(t *testing.T, natsURL, proofOrigin string, broker *scratchBroker) string {
	t.Helper()
	testbuild.ProvisionFixtureBuckets(t, natsURL)
	binary := testbuild.EnvoyBinary(t, "./cmd/listener")
	held, port := heldSocket(t)
	defer held.Close()
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	cmd := exec.Command(binary)
	cmd.Env = append(broker.listenerEnv(proofOrigin), "PATH="+os.Getenv("PATH"), "HOME="+t.TempDir(),
		"ENVOY_LISTEN_FD=3", "ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_MACHINE_ID=stall-owner-gap", "NATS_URLS="+natsURL,
		"ENVOY_API_TOKEN="+ownerGapSessionBearer)
	cmd.ExtraFiles = []*os.File{held}
	log := sessionsLog(t, t.TempDir(), "stall-owner-listener.log", nil)
	cmd.Stdout, cmd.Stderr = log, log
	startSessionsProcess(t, "the receipt-capable Envoy listener", cmd)
	sessionsAwait(t, "the listener's /healthz to answer healthy", 30*time.Second, func() bool {
		response, err := pollClient.Get(base + "/healthz")
		if err != nil {
			return false
		}
		defer response.Body.Close()
		var health struct {
			Status string `json:"status"`
		}
		return json.NewDecoder(response.Body).Decode(&health) == nil && health.Status == "healthy"
	})
	return base
}
