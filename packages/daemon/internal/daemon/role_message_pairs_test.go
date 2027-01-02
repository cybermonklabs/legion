package daemon

import (
	"bufio"
	"debug/buildinfo"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	pairsEarlierCommit = "a6bfe1c402ae4e3474a984d247d9d17bb4d236e4"
	pairsEarlierEnv    = "LEGION_TEST_PAIRS_EARLIER"
	pairsCurrentEnv    = "LEGION_TEST_PAIRS_CURRENT_CLIENT"
	pairsCommitFlag    = "github.com/sjawhar/envoy/internal/buildversion.commit="
	pairsQuiet         = 2 * time.Second
	pairsResumeWait    = 15 * time.Second
	pairsAnswerWait    = 20 * time.Second
	pairsLiveIssue     = "pairs-live"
	pairsStoppedIssue  = "pairs-stopped"
)

type pairsClient struct {
	name, bundle, commit, version string
}

type pairsServing struct {
	name, binary, commit string
	pid                  func() int
}

type pairsLine struct {
	Kind     string          `json:"kind"`
	Ref      string          `json:"ref"`
	Status   int             `json:"status"`
	Body     string          `json:"body"`
	Error    string          `json:"error"`
	Session  string          `json:"session"`
	Role     string          `json:"role"`
	Subject  string          `json:"subject"`
	Data     string          `json:"data"`
	Answer   json.RawMessage `json:"answer"`
	Delivery json.RawMessage `json:"delivery"`
	Plugin   string          `json:"plugin"`
	Bundle   string          `json:"bundle"`
	Runtime  string          `json:"runtime"`
	Topics   []string        `json:"topics"`
	Reason   string          `json:"reason"`
	Op       string          `json:"op"`
	at       time.Time
}

type pairsDriver struct {
	t       *testing.T
	client  pairsClient
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	answers chan pairsLine
	stderr  *syncBuffer
	hello   pairsLine

	mu     sync.Mutex
	inputs []pairsLine
}

func startPairsDriver(t *testing.T, client pairsClient, listener, natsURL string) *pairsDriver {
	t.Helper()
	bun, err := hosttool.Path("bun")
	if err != nil {
		t.Fatalf("the %s client runs under bun: %v", client.name, err)
	}
	home := t.TempDir()
	request, err := json.Marshal(map[string]string{"listener": listener, "token": "", "nats": natsURL, "directory": home})
	if err != nil {
		t.Fatal(err)
	}
	d := &pairsDriver{t: t, client: client, answers: make(chan pairsLine, 16), stderr: &syncBuffer{}}
	d.cmd = exec.Command(bun, client.bundle)
	d.cmd.Dir = home
	d.cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home, "NO_COLOR=1",
		"ROLE_MESSAGE_PAIRS_REQUEST=" + string(request)}
	d.cmd.Stderr = d.stderr
	d.cmd.WaitDelay = time.Second
	if d.stdin, err = d.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	stdout, err := d.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.cmd.Start(); err != nil {
		t.Fatalf("start the %s client: %v", client.name, err)
	}
	t.Cleanup(d.stop)
	go func() {
		defer close(d.answers)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 64*1024), 4<<20)
		for scanner.Scan() {
			var line pairsLine
			if json.Unmarshal(scanner.Bytes(), &line) != nil {
				line = pairsLine{Kind: "unreadable", Body: scanner.Text()}
			}
			line.at = time.Now()
			if line.Kind == "input" {
				d.mu.Lock()
				d.inputs = append(d.inputs, line)
				d.mu.Unlock()
				continue
			}
			d.answers <- line
		}
	}()
	d.hello = d.await("client")
	return d
}

func (d *pairsDriver) stop() {
	if d.cmd.ProcessState != nil {
		return
	}
	_ = d.stdin.Close()
	done := make(chan struct{})
	go func() {
		_ = d.cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		_ = d.cmd.Process.Kill()
		<-done
	}
	if d.t.Failed() {
		d.t.Logf("the %s client printed on stderr:\n%s", d.client.name, d.stderr.String())
	}
}

func (d *pairsDriver) await(kinds ...string) pairsLine {
	d.t.Helper()
	deadline := time.After(pairsAnswerWait)
	for {
		select {
		case line, open := <-d.answers:
			switch {
			case !open:
				d.t.Fatalf("the %s client ended before it answered %v: %s", d.client.name, kinds, d.stderr.String())
			case line.Kind == "error" || line.Kind == "refused" || line.Kind == "unreadable":
				d.t.Fatalf("the %s client answered %s while %v was awaited: %+v; stderr %s", d.client.name, line.Kind, kinds, line, d.stderr.String())
			}
			for _, kind := range kinds {
				if line.Kind == kind {
					return line
				}
			}
		case <-deadline:
			d.t.Fatalf("the %s client answered no %v within %s: %s", d.client.name, kinds, pairsAnswerWait, d.stderr.String())
		}
	}
}

func (d *pairsDriver) do(command map[string]any, kind string) pairsLine {
	d.t.Helper()
	encoded, err := json.Marshal(command)
	if err != nil {
		d.t.Fatal(err)
	}
	if _, err := d.stdin.Write(append(encoded, '\n')); err != nil {
		d.t.Fatalf("tell the %s client %s: %v", d.client.name, command["op"], err)
	}
	return d.await(kind)
}

func (d *pairsDriver) inputsOf(session string) []pairsLine {
	d.mu.Lock()
	defer d.mu.Unlock()
	var of []pairsLine
	for _, line := range d.inputs {
		if line.Session == session {
			of = append(of, line)
		}
	}
	return of
}

type pairsBusMessage struct {
	subject string
	data    []byte
	seq     uint64
	at      time.Time
}

type pairsBus struct {
	mu    sync.Mutex
	seen  []pairsBusMessage
	wakes []pairsBusMessage
}

func watchPairsBus(t *testing.T, natsURL string, js jetstream.JetStream) *pairsBus {
	t.Helper()
	b := &pairsBus{}
	conn, err := nats.Connect(natsURL, nats.Name("role-message-pairs-watch"))
	if err != nil {
		t.Fatalf("connect the bus watch: %v", err)
	}
	t.Cleanup(conn.Close)
	if _, err := conn.Subscribe("notifications.>", func(msg *nats.Msg) {
		b.mu.Lock()
		b.seen = append(b.seen, pairsBusMessage{subject: msg.Subject, data: msg.Data, at: time.Now()})
		b.mu.Unlock()
	}); err != nil {
		t.Fatalf("watch the bus: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	consumer, err := js.OrderedConsumer(t.Context(), "ENVOY_NOTIFICATIONS", jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{"notifications.legion.>"}, DeliverPolicy: jetstream.DeliverNewPolicy})
	if err != nil {
		t.Fatalf("read the stored wake lanes: %v", err)
	}
	consuming, err := consumer.Consume(func(msg jetstream.Msg) {
		meta, err := msg.Metadata()
		if err != nil {
			return
		}
		b.mu.Lock()
		b.wakes = append(b.wakes, pairsBusMessage{subject: msg.Subject(), data: msg.Data(), seq: meta.Sequence.Stream, at: time.Now()})
		b.mu.Unlock()
	})
	if err != nil {
		t.Fatalf("consume the stored wake lanes: %v", err)
	}
	t.Cleanup(consuming.Stop)
	return b
}

type pairsWake struct {
	message pairsBusMessage
	report  map[string]json.RawMessage
}

func (w pairsWake) flag() string {
	if kept, ok := w.report["kept"]; ok {
		return "kept=" + string(kept)
	}
	return "no retention flag"
}

func (b *pairsBus) wakeFor(t *testing.T, role string, since time.Time) pairsWake {
	t.Helper()
	var found pairsWake
	idleRigEventually(t, "the stored wake of role "+role, func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		for _, message := range b.wakes {
			if message.at.Before(since) {
				continue
			}
			var envelope struct {
				Payload string `json:"payload"`
			}
			var report map[string]json.RawMessage
			if json.Unmarshal(message.data, &envelope) != nil || json.Unmarshal([]byte(envelope.Payload), &report) != nil {
				continue
			}
			if string(report["kind"]) == `"role_message"` && string(report["role"]) == `"`+role+`"` {
				found = pairsWake{message: message, report: report}
				return true
			}
		}
		return false
	})
	return found
}

func (b *pairsBus) wakesOf(role string, since time.Time) []pairsWake {
	b.mu.Lock()
	defer b.mu.Unlock()
	var of []pairsWake
	for _, message := range b.wakes {
		if message.at.Before(since) {
			continue
		}
		var envelope struct {
			Payload string `json:"payload"`
		}
		var report map[string]json.RawMessage
		if json.Unmarshal(message.data, &envelope) != nil || json.Unmarshal([]byte(envelope.Payload), &report) != nil {
			continue
		}
		if string(report["role"]) == `"`+role+`"` {
			of = append(of, pairsWake{message: message, report: report})
		}
	}
	return of
}

type pairsEnvelope struct {
	EventID       string `json:"event_id"`
	Topic         string `json:"topic"`
	SourceSession string `json:"source_session"`
	DedupeKey     string `json:"dedupe_key"`
	Payload       string `json:"payload"`
	Summary       string `json:"payload_summary"`
}

func (b *pairsBus) envelopesOf(text string, since time.Time) []pairsBusMessage {
	b.mu.Lock()
	defer b.mu.Unlock()
	var of []pairsBusMessage
	for _, message := range b.seen {
		if !message.at.Before(since) && !strings.HasPrefix(message.subject, "notifications.legion.") && strings.Contains(string(message.data), text) {
			of = append(of, message)
		}
	}
	return of
}

func pairsBuildDir(t *testing.T, variable string) string {
	t.Helper()
	dir := os.Getenv(variable)
	if dir == "" {
		t.Fatalf("%s names no build; this test runs in its own Bazel part, which sets it", variable)
	}
	if root := os.Getenv("TEST_SRCDIR"); root != "" && !filepath.IsAbs(dir) {
		dir = filepath.Join(root, filepath.FromSlash(dir))
	}
	return dir
}

func pairsReadClient(t *testing.T, name, dir string) pairsClient {
	t.Helper()
	release, err := os.ReadFile(filepath.Join(dir, "release"))
	if err != nil {
		t.Fatalf("read the release record of the %s client: %v", name, err)
	}
	fields := strings.Fields(string(release))
	client := pairsClient{name: name, bundle: filepath.Join(dir, "client.js"), version: fields[len(fields)-1]}
	if len(fields) == 3 {
		client.commit = fields[0]
	}
	return client
}

func pairsLdflagCommit(t *testing.T, binary string) string {
	t.Helper()
	info, err := buildinfo.ReadFile(binary)
	if err != nil {
		t.Fatalf("read the build record of %s: %v", binary, err)
	}
	for _, setting := range info.Settings {
		if setting.Key != "-ldflags" {
			continue
		}
		if _, after, found := strings.Cut(setting.Value, pairsCommitFlag); found {
			return strings.Fields(after)[0]
		}
	}
	return ""
}

type pairsEarlierListener struct {
	cmd  *exec.Cmd
	done chan struct{}
	logs string
}

func startPairsEarlierListener(t *testing.T, binary, natsURL string, port int) *pairsEarlierListener {
	t.Helper()
	home := testtmp.Dir(t, "earlier-listener.log")
	logs := filepath.Join(home, "earlier-listener.log")
	file, err := os.Create(logs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	l := &pairsEarlierListener{cmd: exec.Command(binary), done: make(chan struct{}), logs: logs}
	l.cmd.Dir = home
	l.cmd.Env = append(os.Environ(), "HOME="+home, "PORT="+fmt.Sprint(port), "ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=pairs-earlier", "NATS_URLS="+natsURL, "ENVOY_UNPLACEABLE_RETRY_WINDOW="+idleRigAgentWait.String())
	l.cmd.Stdout, l.cmd.Stderr = file, file
	if err := l.cmd.Start(); err != nil {
		t.Fatalf("start the earlier listener: %v", err)
	}
	go func() {
		_ = l.cmd.Wait()
		close(l.done)
	}()
	t.Cleanup(func() {
		_ = l.cmd.Process.Kill()
		<-l.done
		if t.Failed() {
			written, _ := os.ReadFile(logs)
			t.Logf("the earlier listener's log:\n%s", written)
		}
	})
	url := "http://127.0.0.1:" + fmt.Sprint(port)
	var last string
	idleRigEventually(t, "the earlier listener answering /healthz healthy on port "+fmt.Sprint(port), func() bool {
		select {
		case <-l.done:
			written, _ := os.ReadFile(logs)
			t.Fatalf("the earlier listener ended before it served: %s", written)
		default:
		}
		response, err := http.Get(url + "/healthz")
		if err != nil {
			last = err.Error()
			return false
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		last = string(body)
		var health struct {
			Status string `json:"status"`
		}
		return json.Unmarshal(body, &health) == nil && health.Status == "healthy"
	})
	t.Logf("the earlier listener serves on port %d: %s", port, last)
	return l
}

type pairsRun struct {
	t        *testing.T
	rig      *idleWakeRig
	bus      *pairsBus
	live     idleRigIssue
	stopped  idleRigIssue
	pairing  string
	client   pairsClient
	serving  pairsServing
	driver   *pairsDriver
	sender   string
	earlier  bool
	lookup   *notify.HTTPPublisher
	numbered int
	began    time.Time

	toStopped, toLive, unretained *pairsOffer
}

func (p *pairsRun) matchRevisions(offer string) {
	p.t.Helper()
	d := p.driver
	if d.cmd.ProcessState != nil {
		p.t.Fatalf("%s, before %s: the %s client's process has ended", p.pairing, offer, p.client.name)
	}
	bundle, err := filepath.EvalSymlinks(d.hello.Bundle)
	if err != nil {
		p.t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(p.client.bundle)
	if err != nil {
		p.t.Fatal(err)
	}
	version := d.hello.Plugin[strings.LastIndex(d.hello.Plugin, "@")+1:]
	if bundle != want || version != p.client.version {
		p.t.Fatalf("%s, before %s: the client process runs %s as plugin %s, want %s built as plugin version %s",
			p.pairing, offer, bundle, d.hello.Plugin, want, p.client.version)
	}
	if p.client.commit != "" && p.client.commit != pairsEarlierCommit {
		p.t.Fatalf("%s, before %s: the %s client was built from %s, want %s", p.pairing, offer, p.client.name, p.client.commit, pairsEarlierCommit)
	}
	exe, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", p.serving.pid()))
	if err != nil {
		p.t.Fatalf("%s, before %s: read the serving listener's executable: %v", p.pairing, offer, err)
	}
	served, err := filepath.EvalSymlinks(p.serving.binary)
	if err != nil {
		p.t.Fatal(err)
	}
	if exe != served {
		p.t.Fatalf("%s, before %s: the serving listener runs %s, want %s", p.pairing, offer, exe, served)
	}
	if commit := pairsLdflagCommit(p.t, exe); commit != p.serving.commit {
		p.t.Fatalf("%s, before %s: the serving listener %s carries build commit %q, want %q", p.pairing, offer, exe, commit, p.serving.commit)
	}
	if status, _ := p.holder(string(p.rig.token(p.live))); status != http.StatusOK {
		p.t.Fatalf("%s, before %s: the serving listener answered a role lookup with %d", p.pairing, offer, status)
	}
}

func (p *pairsRun) holder(role string) (int, notify.Holder) {
	p.t.Helper()
	holder, err := p.lookup.RoleHolder(p.t.Context(), role)
	if err != nil {
		return 0, holder
	}
	return http.StatusOK, holder
}

type pairsOffer struct {
	name, role, text, key string
	keep                  bool
	since                 time.Time
	published             pairsLine
	envelopes             []pairsBusMessage
	wake                  pairsWake
}

func (p *pairsRun) send(name string, role claim.Token, keep bool, want int) *pairsOffer {
	p.t.Helper()
	p.numbered++
	o := &pairsOffer{name: name, role: string(role), keep: keep,
		text: fmt.Sprintf("role message %d of %s (%s)", p.numbered, p.pairing, name),
		key:  fmt.Sprintf("pairs-%d-%d", time.Now().UnixNano(), p.numbered)}
	p.matchRevisions("the " + name)
	o.since = time.Now()
	o.published = p.driver.do(map[string]any{"op": "publish", "ref": o.key, "topic": notify.RoleTopicPrefix + o.role,
		"message": o.text, "keep": keep, "source_session": p.sender, "key": o.key}, "published")
	if o.published.Status != want {
		p.t.Fatalf("%s: the %s to %s answered %d %s (client error %q), want %d",
			p.pairing, name, o.role, o.published.Status, o.published.Body, o.published.Error, want)
	}
	o.wake = p.bus.wakeFor(p.t, o.role, o.since)
	if o.wake.message.subject == "" {
		p.t.Fatalf("%s: no wake of %s followed the %s", p.pairing, o.role, name)
	}
	idleRigEventually(p.t, "the daemon's acknowledgement of the wake of "+o.role, func() bool {
		return wakeAcked(p.t.Context(), p.rig.js, p.rig.cfg.Project, o.wake.message.seq)
	})
	o.envelopes = p.bus.envelopesOf(o.text, o.since)
	if keep && len(o.envelopes) == 0 {
		p.t.Fatalf("%s: the bus carried no envelope of the %s to %s", p.pairing, name, o.role)
	}
	for _, message := range o.envelopes {
		var envelope pairsEnvelope
		if json.Unmarshal(message.data, &envelope) == nil && envelope.Topic != "" && !strings.HasSuffix(envelope.Topic, notify.RoleTopicPrefix+o.role) {
			p.t.Fatalf("%s: the bus envelope %s of the %s names topic %s, want one that ends in the role's %s",
				p.pairing, envelope.EventID, name, envelope.Topic, notify.RoleTopicPrefix+o.role)
		}
	}
	return o
}

func (p *pairsRun) record(o *pairsOffer, claimed, launched, session, input string) {
	var published struct {
		EventID string `json:"event_id"`
		Kept    bool   `json:"kept"`
	}
	_ = json.Unmarshal([]byte(o.published.Body), &published)
	var onBus []string
	for _, message := range o.envelopes {
		var envelope pairsEnvelope
		_ = json.Unmarshal(message.data, &envelope)
		onBus = append(onBus, envelope.EventID+" on "+message.subject)
	}
	p.t.Logf("%s | %s to role %s | publish %d event %q | bus %v | wake seq %d on %s with %s: %s | claim %s | launch %s | session %s | first input %s",
		p.pairing, o.name, o.role, o.published.Status, published.EventID, onBus, o.wake.message.seq, o.wake.message.subject,
		o.wake.flag(), o.wake.message.data, claimed, launched, session, input)
}

func (p *pairsRun) architect(issue idleRigIssue) idleRigRole {
	return p.rig.agents.role(issue.key, string(claim.RoleArchitect))
}

func (p *pairsRun) endLiveSession() string {
	p.t.Helper()
	token := p.rig.token(p.live)
	var held api.OperatorClaim
	idleRigEventually(p.t, "the live architect either running or queued with no process", func() bool {
		held = p.rig.api.claim(token)
		return idleRigWorking(held) || claimHeldIn(held, supervise.StateQueued, nil) && held.Locator == nil
	})
	if idleRigWorking(held) {
		process := p.architect(p.live)
		exit := claim.ExitRequest{ClaimToken: token, SessionID: process.Session, Secret: process.Secret,
			Generation: held.Generation, Reason: "the agent ended its session"}
		if status, answer := p.rig.api.request(http.MethodPost, "/legion/v1/claims/exit", exit, false); status != http.StatusNoContent {
			p.t.Fatalf("%s: the live architect's exit answered %d %s, want 204", p.pairing, status, answer)
		}
	}
	idleRigEventually(p.t, "the live architect queued on its kept session", func() bool {
		c := p.rig.api.claim(token)
		return claimHeldIn(c, supervise.StateQueued, nil) && c.Session == held.Session && c.Locator == nil
	})
	p.rig.awaitNoLiveRoleHolder(string(token))
	return held.Session
}

func (p *pairsRun) mark(phase string) {
	p.t.Logf("%s: %s at %s", p.pairing, phase, time.Since(p.began).Round(time.Millisecond))
}

func (p *pairsRun) step(name string, body func()) {
	parent, driven := p.t, p.driver.t
	passed := parent.Run(name, func(t *testing.T) {
		p.t, p.driver.t = t, t
		body()
	})
	p.t, p.driver.t = parent, driven
	p.mark(name + " finished")
	if !passed {
		parent.FailNow()
	}
}

func (p *pairsRun) keptForStoppedRole() {
	t := p.t
	stoppedRole := p.rig.token(p.stopped)
	stoppedBefore, stoppedClaim := p.architect(p.stopped).Registered, p.rig.api.claim(stoppedRole)
	p.toStopped = p.send("retained message to the stopped role", stoppedRole, true, http.StatusAccepted)
	if answer := idleRigRoleAnswerOf(t, p.toStopped.published.Body); !answer.Kept {
		t.Fatalf("%s: the retained message to the stopped role answered %s, want it kept", p.pairing, p.toStopped.published.Body)
	}
	var lastHolder notify.Holder
	if !testwaitHolds(pairsQuiet, func() bool {
		c := p.rig.api.claim(stoppedRole)
		_, lastHolder = p.holder(string(stoppedRole))
		return p.architect(p.stopped).Registered == stoppedBefore && claimHeldIn(c, supervise.StateQueued, nil) &&
			c.Locator == nil && c.Generation == stoppedClaim.Generation && lastHolder.State != notify.StateLive
	}) {
		c := p.rig.api.claim(stoppedRole)
		t.Fatalf("%s: after the retained message the stopped role reads claim %s at generation %d (was %d), %d launches (was %d), holder %q in state %q; want it left queued, unlaunched and unheld",
			p.pairing, c.State, c.Generation, stoppedClaim.Generation, p.architect(p.stopped).Registered, stoppedBefore, lastHolder.Session, lastHolder.State)
	}
	p.record(p.toStopped, p.rig.api.claim(stoppedRole).State, "none", "none", "none")
}

func (p *pairsRun) keptForEndedSession() {
	t := p.t
	liveRole := p.rig.token(p.live)
	p.endLiveSession()
	liveBefore := p.architect(p.live).Registered
	p.toLive = p.send("retained message to the live role", liveRole, true, http.StatusAccepted)
	if answer := idleRigRoleAnswerOf(t, p.toLive.published.Body); !answer.Kept {
		t.Fatalf("%s: the retained message to the live role answered %s, want it kept", p.pairing, p.toLive.published.Body)
	}
	p.rig.awaitResumed(p.live, liveBefore+1)
	session := p.architect(p.live).Session
	if c := p.rig.api.claim(liveRole); c.Session != session {
		t.Fatalf("%s: the woken live architect's claim names session %q, but its launch registered %q", p.pairing, c.Session, session)
	}
	p.driver.do(map[string]any{"op": "hold", "session": session, "role": string(liveRole)}, "held")
	var ahead []pairsLine
	var original *pairsLine
	if !testwaitWithin(idleRigAgentWait, func() bool {
		ahead, original = nil, nil
		for _, input := range p.driver.inputsOf(session) {
			if strings.Contains(input.Data, p.toLive.text) {
				original = &input
				return true
			}
			ahead = append(ahead, input)
		}
		return false
	}) {
		t.Fatalf("%s: the woken session %s took no input holding the original message %q within %s; it took %s",
			p.pairing, session, p.toLive.text, idleRigAgentWait, pairsSummary(p.driver.inputsOf(session)))
	}
	var delivered pairsEnvelope
	if err := json.Unmarshal([]byte(original.Data), &delivered); err != nil || delivered.Topic != notify.RoleTopicPrefix+string(liveRole) {
		t.Fatalf("%s: the original message reached %s as %s (decode error %v), want it on %s", p.pairing, session, original.Data, err, notify.RoleTopicPrefix+string(liveRole))
	}
	for _, input := range ahead {
		row, kind, outbox := pairsOutboxDelivery(input)
		if !outbox {
			t.Fatalf("%s: the woken session %s took %s before the original message %q, want the original as its first input",
				p.pairing, session, pairsSummary(ahead), p.toLive.text)
		}
		t.Logf("%s: the %s listener handed the daemon's outbox row %s (%s) to %s ahead of the original message: %s",
			p.pairing, p.serving.name, row, kind, session, pairsSummary([]pairsLine{input}))
	}
	time.Sleep(pairsQuiet)
	var copies []pairsLine
	for _, input := range p.driver.inputsOf(session) {
		if strings.Contains(input.Data, p.toLive.text) {
			copies = append(copies, input)
		}
	}
	if len(copies) != 1 {
		t.Fatalf("%s: the woken session %s took the original message %d times within %s of the first, want once: %s",
			p.pairing, session, len(copies), pairsQuiet, pairsSummary(copies))
	}
	if _, holder := p.holder(string(liveRole)); holder.Session != session || holder.State != notify.StateLive {
		t.Fatalf("%s: the listener names %q (%s) as the live role's holder, want the woken session %s", p.pairing, holder.Session, holder.State, session)
	}
	p.record(p.toLive, p.rig.api.claim(liveRole).State, fmt.Sprintf("registration %d", liveBefore+1), session,
		fmt.Sprintf("%s %s after %d daemon outbox message(s)", delivered.EventID, original.Subject, len(ahead)))
	p.driver.do(map[string]any{"op": "drop", "session": session}, "dropped")
}

func pairsSummary(inputs []pairsLine) string {
	var lines []string
	for _, input := range inputs {
		var envelope pairsEnvelope
		_ = json.Unmarshal([]byte(input.Data), &envelope)
		lines = append(lines, fmt.Sprintf("[%s at %s: event %s key %s from %q, %q]", input.Subject, input.at.Format("15:04:05.000"),
			envelope.EventID, envelope.DedupeKey, envelope.SourceSession, envelope.Summary))
	}
	return "[" + strings.Join(lines, " ") + "]"
}

var pairsOutboxKey = regexp.MustCompile(`(?:^|[.:])legion-outbox:([0-9]+)(?::|$)`)

func pairsOutboxDelivery(input pairsLine) (row, kind string, outbox bool) {
	var envelope pairsEnvelope
	if json.Unmarshal([]byte(input.Data), &envelope) != nil {
		return "", "", false
	}
	named := pairsOutboxKey.FindStringSubmatch(envelope.DedupeKey)
	if named == nil {
		return "", "", false
	}
	var payload struct {
		Kind string `json:"kind"`
	}
	_ = json.Unmarshal([]byte(envelope.Payload), &payload)
	return named[1], payload.Kind, true
}

func (p *pairsRun) refusedUnkept() {
	t := p.t
	liveRole := p.rig.token(p.live)
	p.endLiveSession()
	unretainedBefore := p.architect(p.live).Registered
	p.unretained = p.send("unretained message to the live role", liveRole, false, http.StatusNotFound)
	after := p.architect(p.live).Session
	p.driver.do(map[string]any{"op": "hold", "session": after, "role": string(liveRole)}, "held")
	taken := len(p.driver.inputsOf(after))
	var supplied pairsLine
	if !testwaitHolds(pairsQuiet, func() bool {
		for _, input := range p.driver.inputsOf(after)[taken:] {
			if strings.Contains(input.Data, p.unretained.text) {
				supplied = input
				return false
			}
		}
		return true
	}) {
		t.Fatalf("%s: after the unretained 404 the session %s holding %s took the refused message as input: %s", p.pairing, after, liveRole, supplied.Data)
	}
	var others []string
	for _, input := range p.driver.inputsOf(after)[taken:] {
		var envelope pairsEnvelope
		_ = json.Unmarshal([]byte(input.Data), &envelope)
		others = append(others, envelope.EventID)
	}
	launch := "none"
	if now := p.architect(p.live).Registered; now > unretainedBefore {
		launch = fmt.Sprintf("registration %d", now)
	}
	p.record(p.unretained, p.rig.api.claim(liveRole).State, launch, after, fmt.Sprintf("none from the 404; earlier events handed again %v", others))
	p.driver.do(map[string]any{"op": "drop", "session": after}, "dropped")
}

func (p *pairsRun) retentionFlags() {
	for _, o := range []*pairsOffer{p.toStopped, p.toLive} {
		if flag := o.wake.report["kept"]; string(flag) != "true" {
			p.t.Errorf("%s: the %s listener's wake for the kept 202 of the %s has %s, want kept=true as that release sends it: %s",
				p.pairing, p.serving.name, o.name, o.wake.flag(), o.wake.message.data)
		}
	}
	if flag, named := p.unretained.wake.report["kept"]; named {
		p.t.Errorf("%s: the %s listener's wake for the 404 of the %s names kept=%s, want no retention flag: %s",
			p.pairing, p.serving.name, p.unretained.name, flag, p.unretained.wake.message.data)
	}
}

type pairsSetup struct {
	name                           string
	earlierClient, earlierListener bool
}

var (
	pairsCurrentCurrent = pairsSetup{name: "current client x current listener"}
	pairsEarlierCurrent = pairsSetup{name: "earlier client x current listener", earlierClient: true}
	pairsEarlierEarlier = pairsSetup{name: "earlier client x earlier listener", earlierClient: true, earlierListener: true}
)

func newPairsRun(t *testing.T, setup pairsSetup) *pairsRun {
	t.Helper()
	began := time.Now()
	var client pairsClient
	var earlierBinary string
	if setup.earlierClient || setup.earlierListener {
		earlierDir := pairsBuildDir(t, pairsEarlierEnv)
		earlierBinary = filepath.Join(earlierDir, "listener")
		if commit := pairsLdflagCommit(t, earlierBinary); commit != pairsEarlierCommit {
			t.Fatalf("the earlier listener build carries commit %q, want %s", commit, pairsEarlierCommit)
		}
		if setup.earlierClient {
			if client = pairsReadClient(t, "earlier", earlierDir); client.commit != pairsEarlierCommit {
				t.Fatalf("the earlier client build carries commit %q, want %s", client.commit, pairsEarlierCommit)
			}
		}
	}
	if !setup.earlierClient {
		client = pairsReadClient(t, "current", pairsBuildDir(t, pairsCurrentEnv))
	}

	rig := newIdleWakeRigWith(t, idleRigOptions{Clock: supervise.RealClock{}, noWakeJitter: true,
		configure: func(cfg *config.Config) { cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = 6000, 100 }}, nil, pairsLiveIssue, pairsStoppedIssue)
	t.Logf("%s: the rig is up at %s", setup.name, time.Since(began).Round(time.Millisecond))
	bus := watchPairsBus(t, rig.natsURL, rig.js)
	live := rig.startArchitect(rig.issue(pairsLiveIssue))
	stopped := rig.startArchitect(rig.issue(pairsStoppedIssue))
	rig.stopRole(stopped)
	rig.awaitNoLiveRoleHolder(string(rig.token(stopped)))
	rig.agents.setPlan(live.key, string(claim.RoleArchitect), idleRigPlan{ListenerElsewhere: true})
	t.Logf("%s: both architects are ready at %s", setup.name, time.Since(began).Round(time.Millisecond))

	serving := pairsServing{name: "current", binary: testbuild.EnvoyBinary(t, "./cmd/listener"),
		pid: func() int { return rig.listener.cmd.Process.Pid }}
	if setup.earlierListener {
		rig.listener.stop()
		_ = rig.listener.socket.Close()
		started := startPairsEarlierListener(t, earlierBinary, rig.natsURL, rig.listener.port)
		serving = pairsServing{name: "earlier", binary: earlierBinary, commit: pairsEarlierCommit,
			pid: func() int { return started.cmd.Process.Pid }}
	}
	p := &pairsRun{t: t, rig: rig, bus: bus, live: live, stopped: stopped, pairing: setup.name, client: client,
		serving: serving, earlier: setup.earlierListener, sender: "pairs-sender-" + strings.ReplaceAll(setup.name, " ", "-"),
		lookup: notify.New(rig.listener.url, ""), began: began}
	p.driver = startPairsDriver(t, client, rig.listener.url, rig.natsURL)
	p.mark("ready")
	return p
}

func runRoleMessagePair(t *testing.T, setup pairsSetup) {
	p := newPairsRun(t, setup)
	p.step("kept_for_stopped_role", p.keptForStoppedRole)
	p.step("kept_for_ended_session", p.keptForEndedSession)
	p.step("refused_unkept", p.refusedUnkept)
	if setup.earlierListener {
		p.step("retention_flags", p.retentionFlags)
	}
	p.driver.stop()
}

func TestRoleMessagePairCurrentClientCurrentListener(t *testing.T) {
	runRoleMessagePair(t, pairsCurrentCurrent)
}

func TestRoleMessagePairEarlierClientCurrentListener(t *testing.T) {
	runRoleMessagePair(t, pairsEarlierCurrent)
}

func TestRoleMessagePairEarlierClientEarlierListener(t *testing.T) {
	runRoleMessagePair(t, pairsEarlierEarlier)
}

type pairsResume struct {
	launched       int
	state          string
	sameSession    bool
	forRoleMessage bool
}

func (p *pairsRun) resumeAfter(what string, before, promptsBefore int, session string) pairsResume {
	p.t.Helper()
	if !testwaitWithin(pairsResumeWait, func() bool { return p.architect(p.live).Registered > before }) {
		c := p.rig.api.claim(p.rig.token(p.live))
		p.t.Fatalf("%s: the %s started no launch of the ended live architect within %s: claim %s on session %q, %d launches",
			p.pairing, what, pairsResumeWait, c.State, c.Session, p.architect(p.live).Registered)
	}
	var c api.OperatorClaim
	idleRigEventually(p.t, "the resumed live architect running", func() bool {
		c = p.rig.api.claim(p.rig.token(p.live))
		return idleRigWorking(c)
	})
	var prompt string
	idleRigEventually(p.t, "the start words of the resumed live architect", func() bool {
		if prompts := p.architect(p.live).Prompts; len(prompts) > promptsBefore {
			prompt = prompts[promptsBefore].Text
			return true
		}
		return false
	})
	startWords := workflow.SessionWakeTask(pods.WakeRoleMessage, string(p.rig.token(p.live)))
	p.t.Logf("%s: the %s resumed the live architect with start words %.300q", p.pairing, what, prompt)
	return pairsResume{launched: p.architect(p.live).Registered - before, state: string(c.State),
		sameSession: c.Session == session && p.architect(p.live).Session == session, forRoleMessage: strings.Contains(prompt, startWords)}
}

func (p *pairsRun) wakeWithoutFlag(sample pairsWake, role claim.Token) uint64 {
	p.t.Helper()
	var envelope map[string]any
	if err := json.Unmarshal(sample.message.data, &envelope); err != nil {
		p.t.Fatalf("decode the sample wake: %v", err)
	}
	report := map[string]json.RawMessage{}
	for key, value := range sample.report {
		if key != "kept" {
			report[key] = value
		}
	}
	now := time.Now()
	quoted, _ := json.Marshal(string(role))
	report["role"], report["at"] = quoted, json.RawMessage(fmt.Sprint(now.UnixMilli()))
	payload, err := json.Marshal(report)
	if err != nil {
		p.t.Fatal(err)
	}
	p.numbered++
	id := fmt.Sprintf("pairs-unflagged-%d-%d", now.UnixNano(), p.numbered)
	for _, key := range []string{"event_id", "source_event_id", "trace_id"} {
		if _, present := envelope[key]; present || key != "trace_id" {
			envelope[key] = id
		}
	}
	envelope["dedupe_key"], envelope["issued_at"], envelope["payload"] = "legion.wake."+id, now.UnixMilli(), string(payload)
	envelope["payload_summary"] = "legion wake: role_message " + string(role)
	raw, err := json.Marshal(envelope)
	if err != nil {
		p.t.Fatal(err)
	}
	ack, err := p.rig.js.Publish(p.t.Context(), sample.message.subject, raw)
	if err != nil {
		p.t.Fatalf("publish the wake without its retention flag: %v", err)
	}
	idleRigEventually(p.t, "the daemon's acknowledgement of the wake without its retention flag", func() bool {
		return wakeAcked(p.t.Context(), p.rig.js, p.rig.cfg.Project, ack.Sequence)
	})
	return ack.Sequence
}

func TestRoleMessageWakeWithoutItsRetentionFlagMovesTheDaemonTheSameWay(t *testing.T) {
	p := newPairsRun(t, pairsCurrentCurrent)
	liveRole, stoppedRole := p.rig.token(p.live), p.rig.token(p.stopped)
	var flagged pairsResume
	var sample pairsWake
	p.step("flagged_wake", func() {
		session := p.endLiveSession()
		before, prompts := p.architect(p.live).Registered, len(p.architect(p.live).Prompts)
		o := p.send("retained message to the ended session", liveRole, true, http.StatusAccepted)
		if string(o.wake.report["kept"]) != "true" {
			p.t.Fatalf("%s: the listener's wake for the kept 202 has %s, want kept=true to compare against: %s", p.pairing, o.wake.flag(), o.wake.message.data)
		}
		sample = o.wake
		flagged = p.resumeAfter("wake with kept=true", before, prompts, session)
		if !flagged.forRoleMessage {
			p.t.Fatalf("%s: the wake with kept=true resumed the live architect as %+v, want it started for the role message", p.pairing, flagged)
		}
		p.driver.do(map[string]any{"op": "hold", "session": session, "role": string(liveRole)}, "held")
		if !testwaitWithin(idleRigAgentWait, func() bool {
			var original, outbox bool
			for _, input := range p.driver.inputsOf(session) {
				_, _, fromOutbox := pairsOutboxDelivery(input)
				original, outbox = original || strings.Contains(input.Data, o.text), outbox || fromOutbox
			}
			return original && outbox
		}) {
			p.t.Fatalf("%s: the resumed session %s took %s within %s, want both the kept message and the daemon's own outbox message, so that nothing the daemon owes the role is left to wake it again",
				p.pairing, session, pairsSummary(p.driver.inputsOf(session)), idleRigAgentWait)
		}
		p.driver.do(map[string]any{"op": "drop", "session": session}, "dropped")
		p.t.Logf("%s: the wake with kept=true (seq %d) gave %+v", p.pairing, o.wake.message.seq, flagged)
	})
	p.step("unflagged_wake", func() {
		session := p.endLiveSession()
		before, prompts := p.architect(p.live).Registered, len(p.architect(p.live).Prompts)
		since := time.Now()
		seq := p.wakeWithoutFlag(sample, liveRole)
		got := p.resumeAfter("wake without a retention flag", before, prompts, session)
		for _, wake := range p.bus.wakesOf(string(liveRole), since) {
			p.t.Logf("%s: wake of the live role seq %d with %s: %s", p.pairing, wake.message.seq, wake.flag(), wake.message.data)
		}
		if got != flagged {
			p.t.Fatalf("%s: the wake without a retention flag (seq %d) gave %+v, want the same as the wake with kept=true: %+v", p.pairing, seq, got, flagged)
		}
		p.t.Logf("%s: the wake without a retention flag (seq %d) gave %+v", p.pairing, seq, got)
	})
	p.step("unflagged_wake_to_stopped_role", func() {
		before, held := p.architect(p.stopped).Registered, p.rig.api.claim(stoppedRole)
		seq := p.wakeWithoutFlag(sample, stoppedRole)
		if !testwaitHolds(pairsQuiet, func() bool {
			c := p.rig.api.claim(stoppedRole)
			return p.architect(p.stopped).Registered == before && claimHeldIn(c, supervise.StateQueued, nil) &&
				c.Locator == nil && c.Generation == held.Generation
		}) {
			c := p.rig.api.claim(stoppedRole)
			p.t.Fatalf("%s: after the wake without a retention flag (seq %d) the stopped role reads claim %s at generation %d (was %d) and %d launches (was %d), want it left queued and unlaunched",
				p.pairing, seq, c.State, c.Generation, held.Generation, p.architect(p.stopped).Registered, before)
		}
	})
	p.driver.stop()
}

func testwaitWithin(bound time.Duration, condition func() bool) bool {
	deadline := time.Now().Add(bound)
	for time.Now().Before(deadline) {
		if condition() {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return condition()
}

func testwaitHolds(bound time.Duration, condition func() bool) bool {
	deadline := time.Now().Add(bound)
	for time.Now().Before(deadline) {
		if !condition() {
			return false
		}
		time.Sleep(100 * time.Millisecond)
	}
	return condition()
}
