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
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

const (
	pairsEarlierCommit = "a6bfe1c402ae4e3474a984d247d9d17bb4d236e4"
	pairsEarlierEnv    = "LEGION_TEST_PAIRS_EARLIER"
	pairsCurrentEnv    = "LEGION_TEST_PAIRS_CURRENT_CLIENT"
	pairsCommitFlag    = "github.com/sjawhar/envoy/internal/buildversion.commit="
	pairsQuiet         = 2 * time.Second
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

type pairsEnvelope struct {
	EventID       string `json:"event_id"`
	Topic         string `json:"topic"`
	SourceSession string `json:"source_session"`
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

func (p *pairsRun) endLiveSession() {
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
}

func (p *pairsRun) mark(phase string) {
	p.t.Logf("%s: %s at %s", p.pairing, phase, time.Since(p.began).Round(time.Millisecond))
}

func (p *pairsRun) story() {
	t := p.t
	t.Helper()
	p.mark("start")
	liveRole, stoppedRole := p.rig.token(p.live), p.rig.token(p.stopped)
	p.endLiveSession()

	stoppedBefore, stoppedClaim := p.architect(p.stopped).Registered, p.rig.api.claim(stoppedRole)
	toStopped := p.send("retained message to the stopped role", stoppedRole, true, http.StatusAccepted)
	if answer := idleRigRoleAnswerOf(t, toStopped.published.Body); !answer.Kept {
		t.Fatalf("%s: the retained message to the stopped role answered %s, want it kept", p.pairing, toStopped.published.Body)
	}
	var lastHolder notify.Holder
	if !testwaitHolds(pairsQuiet, func() bool {
		c := p.rig.api.claim(stoppedRole)
		_, lastHolder = p.holder(string(stoppedRole))
		return p.architect(p.stopped).Registered == stoppedBefore && claimHeldIn(c, supervise.StateQueued, nil) &&
			c.Locator == nil && c.Generation == stoppedClaim.Generation && lastHolder.State != notify.StateLive
	}) {
		c := p.rig.api.claim(stoppedRole)
		t.Fatalf("%s: after the retained message the stopped role reads claim %s at generation %d (was %d), %d launches (was %d), holder %q in state %q; want it left stopped, unclaimed and not launched",
			p.pairing, c.State, c.Generation, stoppedClaim.Generation, p.architect(p.stopped).Registered, stoppedBefore, lastHolder.Session, lastHolder.State)
	}
	p.record(toStopped, p.rig.api.claim(stoppedRole).State, "none", "none", "none")
	p.mark("stopped role checked")

	liveBefore := p.architect(p.live).Registered
	toLive := p.send("retained message to the live role", liveRole, true, http.StatusAccepted)
	if answer := idleRigRoleAnswerOf(t, toLive.published.Body); !answer.Kept {
		t.Fatalf("%s: the retained message to the live role answered %s, want it kept", p.pairing, toLive.published.Body)
	}
	p.rig.awaitResumed(p.live, liveBefore+1)
	session := p.architect(p.live).Session
	if c := p.rig.api.claim(liveRole); c.Session != session {
		t.Fatalf("%s: the woken live architect's claim names session %q, but its launch registered %q", p.pairing, c.Session, session)
	}
	p.driver.do(map[string]any{"op": "hold", "session": session, "role": string(liveRole)}, "held")
	var first pairsLine
	idleRigEventually(t, "the first input of the woken session "+session, func() bool {
		inputs := p.driver.inputsOf(session)
		if len(inputs) > 0 {
			first = inputs[0]
		}
		return len(inputs) > 0
	})
	var delivered pairsEnvelope
	if err := json.Unmarshal([]byte(first.Data), &delivered); err != nil {
		t.Fatalf("%s: decode the first input of %s: %v: %s", p.pairing, session, err, first.Data)
	}
	if !strings.Contains(first.Data, toLive.text) || delivered.Topic != notify.RoleTopicPrefix+string(liveRole) {
		t.Fatalf("%s: the woken session %s took %s on topic %q as its first input, want the original message %q on %s",
			p.pairing, session, first.Data, delivered.Topic, toLive.text, notify.RoleTopicPrefix+string(liveRole))
	}
	if _, holder := p.holder(string(liveRole)); holder.Session != session || holder.State != notify.StateLive {
		t.Fatalf("%s: the listener names %q (%s) as the live role's holder, want the woken session %s", p.pairing, holder.Session, holder.State, session)
	}
	p.record(toLive, p.rig.api.claim(liveRole).State, fmt.Sprintf("registration %d", liveBefore+1), session, delivered.EventID+" "+first.Subject)

	p.mark("live role checked")
	p.driver.do(map[string]any{"op": "drop", "session": session}, "dropped")
	p.endLiveSession()
	p.mark("live session ended")
	unretainedBefore := p.architect(p.live).Registered
	unretained := p.send("unretained message to the live role", liveRole, false, http.StatusNotFound)
	if p.earlier {
		if flag, named := unretained.wake.report["kept"]; named {
			t.Fatalf("%s: the earlier listener's wake for the 404 names kept=%s, want no retention flag: %s", p.pairing, flag, unretained.wake.message.data)
		}
	}
	after := p.architect(p.live).Session
	p.driver.do(map[string]any{"op": "hold", "session": after, "role": string(liveRole)}, "held")
	taken := len(p.driver.inputsOf(after))
	var supplied pairsLine
	if !testwaitHolds(pairsQuiet, func() bool {
		for _, input := range p.driver.inputsOf(after)[taken:] {
			if strings.Contains(input.Data, unretained.text) {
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
	p.record(unretained, p.rig.api.claim(liveRole).State, launch, after, fmt.Sprintf("none from the 404; earlier events handed again %v", others))
	p.driver.do(map[string]any{"op": "drop", "session": after}, "dropped")
	p.mark("unretained message checked")

	if p.earlier {
		t.Logf("%s: the earlier listener's wake for the kept 202 to the live role has %s: %s", p.pairing, toLive.wake.flag(), toLive.wake.message.data)
		t.Logf("%s: the earlier listener's wake for the kept 202 to the stopped role has %s: %s", p.pairing, toStopped.wake.flag(), toStopped.wake.message.data)
	}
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

func TestEachClientAndListenerPairCarriesRoleMessagesOnlyToTheWokenRole(t *testing.T) {
	earlierDir := pairsBuildDir(t, pairsEarlierEnv)
	earlier := pairsReadClient(t, "earlier", earlierDir)
	current := pairsReadClient(t, "current", pairsBuildDir(t, pairsCurrentEnv))
	earlierBinary := filepath.Join(earlierDir, "listener")
	if commit := pairsLdflagCommit(t, earlierBinary); commit != pairsEarlierCommit || earlier.commit != pairsEarlierCommit {
		t.Fatalf("the earlier listener build carries commit %q and the earlier client build %q, want %s", commit, earlier.commit, pairsEarlierCommit)
	}

	began := time.Now()
	rig := newIdleWakeRigWith(t, idleRigOptions{Clock: supervise.RealClock{}, noWakeJitter: true,
		configure: func(cfg *config.Config) { cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = 6000, 100 }}, nil, pairsLiveIssue, pairsStoppedIssue)
	bus := watchPairsBus(t, rig.natsURL, rig.js)
	live := rig.startArchitect(rig.issue(pairsLiveIssue))
	stopped := rig.startArchitect(rig.issue(pairsStoppedIssue))
	rig.stopRole(stopped)
	rig.awaitNoLiveRoleHolder(string(rig.token(stopped)))
	rig.agents.setPlan(live.key, string(claim.RoleArchitect), idleRigPlan{ListenerElsewhere: true})
	t.Logf("the rig and both architects are ready at %s", time.Since(began).Round(time.Millisecond))

	currentServing := pairsServing{name: "current", binary: testbuild.EnvoyBinary(t, "./cmd/listener"),
		pid: func() int { return rig.listener.cmd.Process.Pid }}
	var earlierServing pairsServing
	for _, pairing := range []struct {
		name    string
		client  pairsClient
		earlier bool
	}{
		{"current client x current listener", current, false},
		{"earlier client x current listener", earlier, false},
		{"earlier client x earlier listener", earlier, true},
	} {
		t.Run(pairing.name, func(t *testing.T) {
			serving := currentServing
			if pairing.earlier {
				if earlierServing.binary == "" {
					rig.listener.stop()
					_ = rig.listener.socket.Close()
					started := startPairsEarlierListener(t, earlierBinary, rig.natsURL, rig.listener.port)
					earlierServing = pairsServing{name: "earlier", binary: earlierBinary, commit: pairsEarlierCommit,
						pid: func() int { return started.cmd.Process.Pid }}
				}
				serving = earlierServing
			}
			run := &pairsRun{t: t, rig: rig, bus: bus, live: live, stopped: stopped, pairing: pairing.name, client: pairing.client,
				serving: serving, earlier: pairing.earlier, sender: "pairs-sender-" + strings.ReplaceAll(pairing.name, " ", "-"),
				lookup: notify.New(rig.listener.url, ""), began: began}
			run.driver = startPairsDriver(t, pairing.client, rig.listener.url, rig.natsURL)
			run.story()
			run.driver.stop()
		})
	}
}
