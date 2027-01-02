package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const standaloneQuota = 8000
const standaloneOutput = 100

// The provider holds all replies so the first wave cannot replenish the quota before
// the second driver reserves its requests. Names on the wire identify individual prompts.
func TestSixteenPromptsShareOneStandaloneModelQuota(t *testing.T) {
	r, provider, host := standalonePacingRig(t)
	broken := os.Getenv("LEGION_C2_PACE_CONTROL") == "split-host"
	secondModelFile := r.modelsFile
	hosts := []string{host}
	if broken {
		_, port, err := net.SplitHostPort(host)
		if err != nil {
			t.Fatal(err)
		}
		otherHost := net.JoinHostPort("localhost", port)
		data, err := os.ReadFile(r.modelsFile)
		if err != nil {
			t.Fatal(err)
		}
		secondModelFile = r.file("split-quota-models.yaml", strings.Replace(string(data), "http://"+host, "http://"+otherHost, 1))
		hosts = append(hosts, otherHost)
	}
	configureStandalonePacing(r, hosts...)
	r.start("gateway")
	second := r.spawnCommand("quota-b", r.workDir, append(r.args("driver"), "--owner", "quota-b", "--models-file", secondModelFile))
	pauseStandaloneDriver(t, second)
	first := r.spawnCommand("quota-a", r.workDir, append(r.args("driver"), "--owner", "quota-a"))
	c := r.dial()
	var ids [16]uuid.UUID
	var prompts [16]*pending
	for i := range ids {
		ids[i] = openPacingSession(t, c)
	}
	const initialDebt = 22 * time.Second
	seeded := time.Now()
	if _, err := r.log.ReservePace(r.ctx, host, "mock-model", initialDebt.Seconds()); err != nil {
		t.Fatal(err)
	}
	start := func(from, to int) {
		for i := from; i < to; i++ {
			name := fmt.Sprintf("quota-prompt-%02d", i)
			prompts[i] = c.prompt(ids[i], name, name)
		}
	}
	start(0, 8)
	waitForStandaloneAdmissions(t, r, ids[:8], "quota-a")
	waitForWireSends(t, provider, 8)
	pauseStandaloneDriver(t, first)
	resumeStandaloneDriver(t, second)
	start(8, 16)
	waitForStandaloneAdmissions(t, r, ids[8:], "quota-b")
	resumeStandaloneDriver(t, first)
	waitForStandaloneAdmissions(t, r, ids[:8], "quota-a")
	waitForWireSends(t, provider, 16)
	wire := provider.read()
	var byPrompt [16]int
	var sum int
	var last time.Time
	for _, req := range wire {
		byPrompt[req.id]++
		sum += req.estimated
		if req.at.After(last) {
			last = req.at
		}
	}
	for i, count := range byPrompt {
		if count != 1 {
			t.Fatalf("prompt %d made %d provider requests, want one", i, count)
		}
	}
	var waits int
	for i := 8; i < len(ids); i++ {
		if _, ok := livePacerWait(c, ids[i]); ok {
			waits++
		}
	}
	// The provider observed the complete request bytes. Adding the initial debt to
	// their exact token estimates gives a lower bound on the last legal send time.
	minimum := initialDebt + time.Duration(sum)*time.Minute/standaloneQuota - time.Minute
	observed := last.Sub(seeded)
	if minimum < 5*time.Second || waits == 0 || observed+250*time.Millisecond < minimum {
		t.Fatalf("two drivers escaped the shared quota: admitted quota-a=8 quota-b=8 sent=%d, second-driver waits=%d, estimated=%d, last=%s, minimum=%s", len(wire), waits, sum, observed, minimum)
	}
	provider.release()
	for _, p := range prompts {
		if end := p.wait(t, 10*time.Second); end.Code != string(event.CodeDone) {
			t.Fatalf("prompt ended %+v", end)
		}
	}
	if got := len(provider.read()); got != 16 {
		t.Fatalf("sent %d requests after all prompts ended, want 16", got)
	}
	t.Logf("admitted quota-a=8 quota-b=8; sent=16 unique; second-driver waits=%d; last send=%s (minimum %s)", waits, observed, minimum)
}

func TestStandalonePacingTakeoverDoesNotSendFromOldEpoch(t *testing.T) {
	r, provider, host := standalonePacingRig(t)
	configureStandalonePacing(r, host)
	r.start("gateway")
	old := r.spawnCommand("quota-old", r.workDir, append(r.args("driver"), "--owner", "quota-old"))
	c := r.dial()
	sid := openPacingSession(t, c)
	if _, err := r.log.ReservePace(r.ctx, host, "mock-model", 68); err != nil {
		t.Fatal(err)
	}
	p := c.prompt(sid, "quota-prompt-00", "takeover")
	var oldWait legionacp.Wait
	testwait.Eventually(t, "the first driver's live quota wait", func() bool {
		var found bool
		oldWait, found = livePacerWait(c, sid)
		return found
	})
	oldHead := waitForStandaloneAdmissions(t, r, []uuid.UUID{sid}, "quota-old")
	pauseStandaloneDriver(t, old)
	if err := r.log.Release(r.ctx, sid, oldHead.Epoch); err != nil {
		t.Fatal(err)
	}
	r.spawnCommand("quota-new", r.workDir, append(r.args("driver"), "--owner", "quota-new"))
	newHead := waitForStandaloneAdmissions(t, r, []uuid.UUID{sid}, "quota-new")
	if newHead.Epoch <= oldHead.Epoch || !time.Now().Before(oldWait.Until) || len(provider.read()) != 0 {
		t.Fatalf("takeover did not begin during the old wait: old epoch=%d, new epoch=%d, old wait remaining=%s, sends=%d", oldHead.Epoch, newHead.Epoch, time.Until(oldWait.Until), len(provider.read()))
	}
	resumeStandaloneDriver(t, old)
	waitForWireSends(t, provider, 1)
	provider.release()
	if end := p.wait(t, 10*time.Second); end.Code != string(event.CodeDone) {
		t.Fatalf("takeover prompt ended %+v", end)
	}
	end := r.waitForkEvent(sid, event.KindTurnEnded, nil)
	if end.Epoch != newHead.Epoch || len(provider.read()) != 1 {
		t.Fatalf("old epoch %d, replacement epoch %d, end epoch %d, provider requests %d; want one replacement request", oldHead.Epoch, newHead.Epoch, end.Epoch, len(provider.read()))
	}
	t.Logf("quota-old admitted epoch %d and waited; quota-new took epoch %d before the wait ended; sent=1", oldHead.Epoch, newHead.Epoch)
}

type quotaWire struct {
	id, estimated int
	at            time.Time
}

type quotaProvider struct {
	mu     sync.Mutex
	wire   []quotaWire
	finish chan struct{}
	once   sync.Once
}

var quotaPrompt = regexp.MustCompile(`quota-prompt-([0-9]{2})`)

func (p *quotaProvider) release() { p.once.Do(func() { close(p.finish) }) }
func (p *quotaProvider) read() []quotaWire {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.wire)
}

func standalonePacingRig(t *testing.T) (*rig, *quotaProvider, string) {
	t.Helper()
	p := &quotaProvider{finish: make(chan struct{})}
	var host string
	r := newConfiguredRig(t, apart, rigOptions{wrapModel: func(upstream string) string {
		u, err := url.Parse(upstream)
		if err != nil {
			t.Fatal(err)
		}
		proxy := httputil.NewSingleHostReverseProxy(u)
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			at := time.Now()
			body, err := io.ReadAll(req.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			var limits struct {
				MaxTokens int `json:"max_tokens"`
			}
			if err := json.Unmarshal(body, &limits); err != nil || limits.MaxTokens != standaloneOutput {
				http.Error(w, "wrong provider token allowance", http.StatusBadRequest)
				return
			}
			matched := quotaPrompt.FindSubmatch(body)
			if len(matched) != 2 {
				http.Error(w, "request did not identify its prompt", http.StatusBadRequest)
				return
			}
			id, _ := strconv.Atoi(string(matched[1]))
			if id >= 16 {
				http.Error(w, "prompt index outside fixture", http.StatusBadRequest)
				return
			}
			p.mu.Lock()
			p.wire = append(p.wire, quotaWire{id: id, at: at, estimated: len(body)/4 + standaloneOutput})
			p.mu.Unlock()
			select {
			case <-p.finish:
			case <-req.Context().Done():
				return
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
			proxy.ServeHTTP(w, req)
		}))
		t.Cleanup(func() { p.release(); server.Close() })
		host = server.Listener.Addr().String()
		return server.URL
	}})
	r.file("agents/worker.md", "---\nname: worker\nmodel: mock/mock-model\ntools: []\n---\nReply briefly.\n")
	return r, p, host
}

func configureStandalonePacing(r *rig, hosts ...string) {
	var config strings.Builder
	config.WriteString("harness:\n  model_quotas:\n")
	for _, host := range hosts {
		fmt.Fprintf(&config, "    - {host: %q, model: mock-model, tokens_per_minute: %d}\n", host, standaloneQuota)
	}
	r.harnessConfig = r.file("standalone-quotas.yaml", config.String())
	r.driverArgs = append(r.driverArgs, "--output-tokens", strconv.Itoa(standaloneOutput), "--lease", "80s", "--stop", "65s")
}

func waitForStandaloneAdmissions(t *testing.T, r *rig, ids []uuid.UUID, owner string) sessionlog.Head {
	t.Helper()
	var last sessionlog.Head
	testwait.Eventually(t, "the live turn leases owned by "+owner, func() bool {
		for _, id := range ids {
			head, err := r.log.Head(r.ctx, id)
			if err != nil || head.LeaseOwner != owner || head.OpenTurn == 0 {
				return false
			}
			last = head
		}
		return true
	})
	return last
}

func openPacingSession(t *testing.T, c *client) uuid.UUID {
	t.Helper()
	req := acp.NewSessionRequest{Cwd: "/"}
	if err := req.Meta.Set(legionacp.KeyWorkspace, nil); err != nil {
		t.Fatal(err)
	}
	res, err := c.conn.NewSession(c.ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	id, err := uuid.Parse(string(res.SessionId))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func waitForWireSends(t *testing.T, p *quotaProvider, want int) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("at least %d provider requests", want), func() bool {
		return len(p.read()) >= want
	})
}

func livePacerWait(c *client, sid uuid.UUID) (legionacp.Wait, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, n := range c.updates {
		var w legionacp.Wait
		if n.SessionId == acp.SessionId(sid.String()) && n.Meta.Get(legionacp.KeyWait, &w) == nil && w.Reason == "pacer" && !w.Until.IsZero() {
			return w, true
		}
	}
	return legionacp.Wait{}, false
}

func pauseStandaloneDriver(t *testing.T, p *proc) {
	t.Helper()
	if err := p.cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.cmd.Process.Signal(syscall.SIGCONT) })
}

func resumeStandaloneDriver(t *testing.T, p *proc) {
	t.Helper()
	if err := p.cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
}
