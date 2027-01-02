package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type deliverRig struct {
	*tasksRig
	client   *dispatch.HTTPClient
	listener *idleRigListener
	bus      *nats.Conn
	js       jetstream.JetStream
	children *deliverChildren
	lapse    time.Duration
	base     string
	head     string
	branch   string
	pull     int
}

func newDeliverRig(t *testing.T, configure func(*tasksRig)) *deliverRig {
	t.Helper()
	return newLapsingDeliverRig(t, configure, 0)
}

func newLapsingDeliverRig(t *testing.T, configure func(*tasksRig), lapse time.Duration) *deliverRig {
	t.Helper()
	d := &deliverRig{lapse: lapse}
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		d.listener = startDeliverListener(t, r.cfg.NatsURLs[0], lapse)
		r.cfg.EnvoyURL = d.listener.url
		if configure != nil {
			configure(r)
		}
	})
	d.tasksRig, d.client = r, client
	d.bus = testnats.Connect(t, r.cfg.NatsURLs[0])
	var err error
	if d.js, err = jetstream.New(d.bus); err != nil {
		t.Fatal(err)
	}
	d.children = newDeliverChildren(t)
	r.pod.holdEffects(d.children.effect)
	r.pod.onStarted(d.children.started)
	return d
}

func startDeliverListener(t *testing.T, natsURL string, lapse time.Duration) *idleRigListener {
	t.Helper()
	if lapse == 0 {
		return startIdleRigListener(t, natsURL, "deliver-event")
	}
	socket, port := heldSocket(t)
	testbuild.ProvisionFixtureBucketsAs(t, natsURL, "")
	conn := testnats.Connect(t, natsURL)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := js.Stream(t.Context(), "KV_envoy_sessions")
	if err != nil {
		t.Fatalf("read the session bucket's stream: %v", err)
	}
	config := sessions.CachedInfo().Config
	config.Duplicates = min(config.Duplicates, lapse)
	if _, err := js.UpdateStream(t.Context(), config); err != nil {
		t.Fatalf("shorten the session bucket's duplicate window to %s, below which the server refuses a maximum age: %v", lapse, err)
	}
	l := startProvisionedListener(t, natsURL, "deliver-event", socket, port, "ENVOY_SESSION_MAX_AGE="+lapse.String())
	var health struct {
		SessionMaxAge string `json:"session_max_age"`
	}
	replies, cancelReplies := replyContext(t)
	defer cancelReplies()
	request, err := http.NewRequestWithContext(replies, http.MethodGet, l.url+"/healthz", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("read the Envoy listener's health: %v", err)
	}
	defer response.Body.Close()
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil || health.SessionMaxAge != lapse.String() {
		t.Fatalf("the Envoy listener keeps a session's record for %q (%v), want the %s it was started with", health.SessionMaxAge, err, lapse)
	}
	return l
}

func (d *deliverRig) selectPlan(side bool) {
	d.t.Helper()
	extra := ""
	if side {
		extra = `
:::plan_task{#side role="implementer" merges="false" workspace="worktree"}
Write the notes that go beside the change.
:::
`
	}
	d.selectPlanWith(extra)
}

func (d *deliverRig) selectPlanWith(extra string) {
	t := d.t
	t.Helper()
	d.branch, d.base = claim.IssueBranch(d.key), d.repo.Head(t, "main")
	d.head = d.repo.Commit(t, d.branch, map[string]string{"change.txt": "change\n"}, "Implement the change")
	_, d.pull = attestationPull(d.tasksRig, d.branch, d.head, d.base)
	form := fmt.Sprintf(`:::plan_task{#work role="implementer" merges="false" workspace="worktree"}
Implement the change.
:::

:::plan_task{#review role="reviewer" needs=%[1]q attests=%[1]q pull_request=%[2]q}
Review the change.
:::
`, "dispatch://"+d.key+"/artifact/plan-md#b-work", fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, d.pull))
	artifact := d.document("plan.md", form+extra)
	if status, body := d.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the plan = %d %s", status, body)
	}
	approveTypedPlan(d.tasksRig)
}

func (d *deliverRig) taskToken(id string) claim.Token {
	d.t.Helper()
	slot := typedPlanSlot(d.t, readTypedPlan(d.t, d.client, d.key), id)
	sum := sha256.Sum256([]byte(slot.Key))
	token, err := claim.AgentToken(strings.ToLower(d.cfg.Project), d.key, claim.Agent(fmt.Sprintf("task-%x", sum[:12])))
	if err != nil {
		d.t.Fatal(err)
	}
	return token
}

func (d *deliverRig) publishToRole(token claim.Token, text, key, from string) {
	d.t.Helper()
	status, answer := d.listener.publish(map[string]any{
		"topic": notify.RoleTopicPrefix + string(token), "message": text, "source": "agent",
		"source_session": from, "idempotency_key": key,
	})
	if status != http.StatusOK && status != http.StatusAccepted {
		d.t.Fatalf("publish to %s = %d %s", token, status, answer)
	}
	d.t.Logf("published %q to %s: %d %s", text, token, status, answer)
}

func (d *deliverRig) lastWake(token claim.Token) uint64 {
	d.t.Helper()
	return d.lastWakeOf(func(report storedWakeReport) bool { return report.Kind == "role_message" && report.Role == string(token) })
}

func (d *deliverRig) lastSessionWake(session string) uint64 {
	d.t.Helper()
	return d.lastWakeOf(func(report storedWakeReport) bool { return report.Kind == "agent_message" && report.Session == session })
}

func (d *deliverRig) lastWakeOf(match func(storedWakeReport) bool) uint64 {
	d.t.Helper()
	ctx := d.t.Context()
	stream, err := d.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		return 0
	}
	consumer, err := stream.OrderedConsumer(ctx, jetstream.OrderedConsumerConfig{FilterSubjects: []string{"notifications.legion.wake"}})
	if err != nil {
		return 0
	}
	var latest uint64
	for {
		batch, err := consumer.FetchNoWait(64)
		if err != nil {
			return latest
		}
		got := 0
		for msg := range batch.Messages() {
			got++
			meta, err := msg.Metadata()
			if err != nil {
				continue
			}
			report, ok := decodeWakeReport(msg.Data())
			if ok && match(report) && meta.Sequence.Stream > latest {
				latest = meta.Sequence.Stream
			}
		}
		if got == 0 {
			return latest
		}
	}
}

func (d *deliverRig) awaitWakeTaken(token claim.Token, after uint64) uint64 {
	d.t.Helper()
	return d.awaitWakeReport(string(token), func() uint64 { return d.lastWake(token) }, after)
}

func (d *deliverRig) awaitSessionWakeTaken(session string, after uint64) uint64 {
	d.t.Helper()
	return d.awaitWakeReport(session, func() uint64 { return d.lastSessionWake(session) }, after)
}

func (d *deliverRig) awaitWakeReport(of string, latest func() uint64, after uint64) uint64 {
	d.t.Helper()
	var sequence uint64
	testwait.WithinPolling(d.t, stepRecordsWait, testwait.Poll, "the wake report of "+of, func() bool {
		sequence = latest()
		return sequence > after
	})
	testwait.WithinPolling(d.t, stepRecordsWait, testwait.Poll, "the daemon to take the wake report of "+of, func() bool {
		return wakeAcked(d.t.Context(), d.js, d.cfg.Project, sequence)
	})
	return sequence
}

type deliverFrame struct {
	event   string
	text    string
	seq     uint64
	acked   bool
	at      time.Time
	opening int
}

type deliverSession struct {
	t          *testing.T
	d          *deliverRig
	session    string
	role       claim.Token
	mu         sync.Mutex
	frames     []deliverFrame
	unfinished int
	sub        *nats.Subscription
	opened     int
	stopBeat   func()
}

func (d *deliverRig) envoySession(session string, role claim.Token) *deliverSession {
	return &deliverSession{t: d.t, d: d, session: session, role: role}
}

func (s *deliverSession) leaveUnfinished(frames int) {
	s.mu.Lock()
	s.unfinished = frames
	s.mu.Unlock()
}

func (s *deliverSession) open() {
	s.t.Helper()
	sub, err := s.d.bus.Subscribe(idleRigDeliverSubjectPrefix+s.session, s.relayed)
	if err != nil {
		s.t.Fatal(err)
	}
	if err := s.d.bus.Flush(); err != nil {
		s.t.Fatal(err)
	}
	s.mu.Lock()
	s.sub = sub
	s.opened++
	epoch := fmt.Sprintf("deliver-%s-%d", s.session, s.opened)
	s.mu.Unlock()
	registration := map[string]any{"session_id": s.session, "topics": []string{}, "self_subscribed": true,
		"delivery": map[string]any{"consumer": true, "epoch": epoch}}
	for _, call := range []struct {
		path string
		body map[string]any
	}{
		{"/v1/interests/subscribe", registration},
		{"/v1/roles/set", map[string]any{"session_id": s.session, "role": string(s.role)}},
	} {
		if status, answer := s.d.listener.call(call.path, call.body); status != http.StatusOK {
			s.t.Fatalf("%s of %s = %d %s", call.path, s.session, status, answer)
		}
	}
	if s.d.lapse > 0 {
		s.beat(registration)
	}
}

func (s *deliverSession) beat(registration map[string]any) {
	s.t.Helper()
	body, err := json.Marshal(registration)
	if err != nil {
		s.t.Fatal(err)
	}
	period := s.d.lapse / 5
	stop, done := make(chan struct{}), make(chan struct{})
	var once sync.Once
	s.mu.Lock()
	s.stopBeat = func() {
		once.Do(func() {
			close(stop)
			<-done
		})
	}
	s.mu.Unlock()
	s.t.Cleanup(s.stopBeat)
	go func() {
		defer close(done)
		ticker := time.NewTicker(period)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
			ctx, cancel := context.WithTimeout(context.Background(), period)
			request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.d.listener.url+"/v1/interests/subscribe", bytes.NewReader(body))
			if err == nil {
				request.Header.Set("Content-Type", "application/json")
				if s.d.listener.bearer != "" {
					request.Header.Set("Authorization", "Bearer "+s.d.listener.bearer)
				}
				var response *http.Response
				if response, err = http.DefaultClient.Do(request); err == nil {
					_, _ = io.Copy(io.Discard, response.Body)
					_ = response.Body.Close()
					if response.StatusCode != http.StatusOK {
						err = fmt.Errorf("status %d", response.StatusCode)
					}
				}
			}
			cancel()
			if err != nil {
				s.t.Logf("a heartbeat of %s to the Envoy listener failed: %v", s.session, err)
			}
		}
	}()
}

func (s *deliverSession) quiet() {
	s.mu.Lock()
	stopBeat := s.stopBeat
	s.stopBeat = nil
	s.mu.Unlock()
	if stopBeat != nil {
		stopBeat()
	}
}

func (s *deliverSession) close() {
	s.quiet()
	s.mu.Lock()
	sub := s.sub
	s.sub = nil
	s.mu.Unlock()
	if sub != nil {
		_ = sub.Unsubscribe()
	}
}

func (s *deliverSession) relayed(msg *nats.Msg) {
	if msg.Header.Get(idleRigProbeHeader) == "1" {
		_ = msg.Respond([]byte(idleRigRelayDone))
		return
	}
	var envelope idleRigEnvelope
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		s.t.Errorf("decode the Envoy frame of %s: %v", s.session, err)
		return
	}
	seq, _ := strconv.ParseUint(msg.Header.Get(idleRigStreamSeqHeader), 10, 64)
	frame := deliverFrame{event: envelope.EventID, text: envelope.text(), seq: seq, at: time.Now()}
	s.mu.Lock()
	frame.opening = s.opened
	frame.acked = s.unfinished == 0
	if !frame.acked {
		s.unfinished--
	}
	s.frames = append(s.frames, frame)
	s.mu.Unlock()
	_ = msg.Respond([]byte(idleRigRelayReceived))
	if frame.acked {
		_ = msg.Respond([]byte(idleRigRelayDone))
	}
}

func (s *deliverSession) seen() []deliverFrame {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]deliverFrame(nil), s.frames...)
}

func (s *deliverSession) framesOf(text string) []deliverFrame {
	var of []deliverFrame
	for _, frame := range s.seen() {
		if frame.text == text {
			of = append(of, frame)
		}
	}
	return of
}

type deliverChild struct {
	token claim.Token
	file  string
	cmd   *exec.Cmd
	done  chan struct{}
}

type deliverChildren struct {
	t       *testing.T
	dir     string
	mu      sync.Mutex
	all     []*deliverChild
	refusal map[claim.Token][]error
}

func newDeliverChildren(t *testing.T) *deliverChildren {
	c := &deliverChildren{t: t, dir: t.TempDir(), refusal: map[claim.Token][]error{}}
	t.Cleanup(c.stopAll)
	return c
}

func (c *deliverChildren) refuseNext(token claim.Token, refusals ...error) {
	c.mu.Lock()
	c.refusal[token] = append(c.refusal[token], refusals...)
	c.mu.Unlock()
}

func (c *deliverChildren) effect(_ context.Context, method string, token claim.Token) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch method {
	case "Spawn", "Resume":
		if queued := c.refusal[token]; len(queued) > 0 {
			c.refusal[token] = queued[1:]
			return queued[0]
		}
	case "Stop":
		for _, child := range c.all {
			if child.token == token {
				child.stop()
			}
		}
	}
	return nil
}

func (c *deliverChildren) started(_ string, spec runtime.SpawnSpec) {
	c.mu.Lock()
	defer c.mu.Unlock()
	file := filepath.Join(c.dir, fmt.Sprintf("%s-%d.log", spec.Claim, len(c.all)))
	cmd := exec.Command("sh", "-c", `while :; do date +%s.%N >> "$0"; sleep 0.1; done`, file)
	if err := cmd.Start(); err != nil {
		c.t.Errorf("start the process of %s: %v", spec.Claim, err)
		return
	}
	child := &deliverChild{token: spec.Claim, file: file, cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(child.done)
	}()
	c.all = append(c.all, child)
}

func (child *deliverChild) stop() {
	select {
	case <-child.done:
		return
	default:
	}
	_ = child.cmd.Process.Signal(syscall.SIGTERM)
	<-child.done
}

func (child *deliverChild) running() bool {
	select {
	case <-child.done:
		return false
	default:
		return true
	}
}

func (child *deliverChild) lines() int {
	body, err := os.ReadFile(child.file)
	if err != nil {
		return 0
	}
	return strings.Count(string(body), "\n")
}

func (c *deliverChildren) stopAll() {
	c.mu.Lock()
	all := append([]*deliverChild(nil), c.all...)
	c.mu.Unlock()
	for _, child := range all {
		child.stop()
	}
}

func (c *deliverChildren) of(token claim.Token) []*deliverChild {
	c.mu.Lock()
	defer c.mu.Unlock()
	var of []*deliverChild
	for _, child := range c.all {
		if child.token == token {
			of = append(of, child)
		}
	}
	return of
}

func (d *deliverRig) launchesOf(token claim.Token) []runtime.SpawnSpec {
	var specs []runtime.SpawnSpec
	for _, call := range d.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			specs = append(specs, call.Spec)
		}
	}
	return specs
}

func (d *deliverRig) awaitLaunch(token claim.Token) runtime.SpawnSpec {
	d.t.Helper()
	var specs []runtime.SpawnSpec
	testwait.WithinPolling(d.t, stepRecordsWait, testwait.Poll, "the launch of "+string(token), func() bool {
		specs = d.launchesOf(token)
		return len(specs) > 0
	})
	return specs[len(specs)-1]
}

func (d *deliverRig) attachInATurn(spec runtime.SpawnSpec) *stepClaimant {
	d.t.Helper()
	agent := d.newTaskAgent(spec)
	agent.busyTurn = true
	secret, registered := agent.registerSession(spec.BootToken, agent.session, true)
	if !registered {
		d.t.Fatalf("the daemon refused the registration of %s's launch %d", spec.Claim, spec.Generation)
	}
	if !d.joinTaskAgent(spec, agent, &secret) {
		d.t.Fatalf("the daemon refused the readiness of %s's launch %d", spec.Claim, spec.Generation)
	}
	d.claims[spec.Claim] = agent
	return agent
}

func (d *deliverRig) openTaskCopy(task attestationTask, note string) string {
	d.t.Helper()
	_, after, ok := strings.Cut(task.message, "Your task's branch is `")
	if !ok {
		d.t.Fatalf("the prompt of %s names no branch: %q", task.worker.token, task.message)
	}
	branch, _, _ := strings.Cut(after, "`")
	d.repo.Commit(d.t, branch, map[string]string{"notes.txt": note}, "Start the notes")
	if err := d.pod.runWorkingCopy(task.worker.token, branch, false); err != nil {
		d.t.Fatalf("open the working copy of %s on %s: %v", task.worker.token, branch, err)
	}
	return d.local(d.key, d.taskDir(branch))
}

func deliverSnapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Name() == ".git" {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		relative, _ := filepath.Rel(dir, path)
		files[relative] = string(body)
		return nil
	})
	if err != nil {
		t.Fatalf("read the working copy %s: %v", dir, err)
	}
	return files
}

func (d *deliverRig) sendToSession(session, text, from string) {
	d.t.Helper()
	status, answer := d.listener.send(map[string]any{
		"target_session": session, "message": text, "source": "agent", "source_session": from, "idempotency_key": text,
	})
	if status != http.StatusOK && status != http.StatusAccepted {
		d.t.Fatalf("send %q to %s = %d %s", text, session, status, answer)
	}
}

func (s *deliverSession) await(text string, frames int) []deliverFrame {
	s.t.Helper()
	var of []deliverFrame
	testwait.WithinPolling(s.t, stepRecordsWait, testwait.Poll, fmt.Sprintf("frame %d of %q at %s", frames, text, s.session), func() bool {
		of = s.framesOf(text)
		return len(of) >= frames
	})
	return of
}

const deliverLapse = 10 * time.Second

func (d *deliverRig) lapsedHandOvers(session string) []string {
	var lines []string
	for line := range strings.SplitSeq(d.listener.log(), "\n") {
		var entry struct {
			Msg     string `json:"msg"`
			Session string `json:"session_id"`
			Reason  string `json:"reason"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && strings.HasPrefix(entry.Msg, "session relay stopped;") &&
			entry.Session == session && entry.Reason == "session_gone" {
			lines = append(lines, line)
		}
	}
	return lines
}

func (d *deliverRig) awaitLapsedHandOver(session string) string {
	d.t.Helper()
	var lines []string
	testwait.WithinPolling(d.t, 2*d.lapse, testwait.Poll, "the Envoy listener to hand over the relay of "+session+" as its record lapses", func() bool {
		lines = d.lapsedHandOvers(session)
		return len(lines) > 0
	})
	return lines[0]
}

func (d *deliverRig) sessionConsumerHolds(session string, seq uint64) (string, bool) {
	d.t.Helper()
	consumer, err := d.js.Consumer(d.t.Context(), "ENVOY_NOTIFICATIONS", consumernames.SessionFixedPrefix+session)
	if err != nil {
		return "not found: " + err.Error(), false
	}
	info := consumer.CachedInfo()
	state := fmt.Sprintf("ack floor %d, %d unacknowledged, %d pending", info.AckFloor.Stream, info.NumAckPending, info.NumPending)
	return state, info.AckFloor.Stream < seq && info.NumAckPending+int(info.NumPending) > 0
}

func (d *deliverRig) reviewAttempts() []dispatch.WorkflowAttempt {
	d.t.Helper()
	view := readTypedPlan(d.t, d.client, d.key)
	key := typedPlanSlot(d.t, view, "review").Key
	var attempts []dispatch.WorkflowAttempt
	for _, attempt := range view.Attempts {
		if attempt.TaskKey == key {
			attempts = append(attempts, attempt)
		}
	}
	return attempts
}

// TestAKeptMessageWaitsForItsTaskAndReachesTheSessionThatTaskStartsOnce publishes a message to the role
// of a selected reviewing task whose input task is still open, beside a third task whose agent works in
// its own turn throughout. The message starts nothing. The input task's report lets the selected plan
// start the reviewer; the daemon restarts between that start and the message's receipt. The reviewer's
// session takes the message's delivery but never acknowledges it, and then stops its heartbeats: the
// Envoy listener here keeps a session's record for deliverLapse after its last heartbeat, so the record
// lapses and the listener hands the session's relay over, with the message left unacknowledged on the
// session's consumer. The session then registers again and is given the message once, and the reviewer,
// still in the turn the message gave it, receives its task once that turn ends. One process and one
// attempt serve the reviewer, the message is acknowledged once, and the busy task's process, custody,
// working copy and Envoy session stay as they were.
func TestAKeptMessageWaitsForItsTaskAndReachesTheSessionThatTaskStartsOnce(t *testing.T) {
	t.Parallel()
	d := newLapsingDeliverRig(t, nil, deliverLapse)
	d.selectPlan(true)
	side := takeAttestationTask(d.tasksRig, d.client, "side", claim.RoleImplementer, d.base, 0)
	work := takeAttestationTask(d.tasksRig, d.client, "work", claim.RoleImplementer, d.base, 0)
	sideEnvoy := d.envoySession(side.worker.session, side.worker.token)
	sideEnvoy.open()
	sideCopy := d.openTaskCopy(side, "notes the side task keeps\n")
	sideNote := fmt.Sprintf("draft of %s written at %s\n", side.worker.session, time.Now().UTC().Format(time.RFC3339Nano))
	if err := os.WriteFile(filepath.Join(sideCopy, "draft.txt"), []byte(sideNote), 0o644); err != nil {
		t.Fatal(err)
	}
	sideFiles := deliverSnapshot(t, sideCopy)
	issueCopy := d.local(d.key, d.issueDir())
	issueFiles := deliverSnapshot(t, issueCopy)
	if _, shared := issueFiles["draft.txt"]; shared || len(sideFiles) < 2 {
		t.Fatalf("the busy task's working copy %s holds %v and the issue's %s holds %v, want the draft in the first alone", sideCopy, sideFiles, issueCopy, issueFiles)
	}
	sideChildren := d.children.of(side.worker.token)
	if len(sideChildren) != 1 || !sideChildren[0].running() {
		t.Fatalf("the busy task %s runs %d processes, want one running", side.worker.token, len(sideChildren))
	}
	sideLaunch := side.saved
	sideUnchanged := func(when string) {
		t.Helper()
		if got := deliverSnapshot(t, sideCopy); !maps.Equal(got, sideFiles) {
			t.Fatalf("%s the busy task's working copy %s holds %v, want %v", when, sideCopy, got, sideFiles)
		}
		if got := deliverSnapshot(t, issueCopy); !maps.Equal(got, issueFiles) {
			t.Fatalf("%s the reviewed working copy %s holds %v, want %v", when, issueCopy, got, issueFiles)
		}
		if launches := d.launchesOf(side.worker.token); len(launches) != 1 {
			t.Fatalf("%s the busy task %s was launched %d times, want once", when, side.worker.token, len(launches))
		}
		lines := sideChildren[0].lines()
		testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, when+" the busy task's process writing", func() bool {
			return sideChildren[0].running() && sideChildren[0].lines() > lines
		})
		saved, found, err := d.st.LatestTaskLaunch(t.Context(), d.key, sideLaunch.Task, side.start.Run)
		if err != nil || !found || saved.BindingID != sideLaunch.BindingID || saved.Session != sideLaunch.Session ||
			saved.Claim != sideLaunch.Claim || saved.Launch != sideLaunch.Launch || saved.EndedAt != nil {
			t.Fatalf("%s the busy task's launch reads %+v (%v), want its first launch %+v still open", when, saved, err, sideLaunch)
		}
		held := d.d.claim(side.worker.token)
		if held.Locator == nil || held.Pending == nil || held.Pending.ID != sideLaunch.BindingID {
			t.Fatalf("%s the busy task's claim is %s with pending %+v, want its process up on delivery %s", when, held.State, held.Pending, sideLaunch.BindingID)
		}
		if frames := sideEnvoy.seen(); len(frames) != 0 {
			t.Fatalf("%s the busy task's session received %+v, want nothing", when, frames)
		}
	}

	reviewer := d.taskToken("review")
	text := "The pushed head is ready for a first look; start with change.txt."
	before := d.lastWake(reviewer)
	d.publishToRole(reviewer, text, "deliver-kept-review", work.worker.session)
	d.awaitWakeTaken(reviewer, before)
	if attempts := d.reviewAttempts(); len(attempts) != 0 || len(d.launchesOf(reviewer)) != 0 || len(d.children.of(reviewer)) != 0 {
		t.Fatalf("a message to the role of the waiting review started %d attempts, %d launches and %d processes, want none",
			len(attempts), len(d.launchesOf(reviewer)), len(d.children.of(reviewer)))
	}
	sideUnchanged("after the message to the waiting review,")

	work.submit(t, d.client, report.Facts{Summary: "Implemented the change.", Commit: d.head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: d.pull}})
	work.worker.endTurn()
	spec := d.awaitLaunch(reviewer)
	d.restartAttestation()
	sideUnchanged("after the restart,")
	agent := d.attachInATurn(spec)
	reviewerEnvoy := d.envoySession(agent.session, reviewer)
	reviewerEnvoy.leaveUnfinished(math.MaxInt)
	reviewerEnvoy.open()
	first := reviewerEnvoy.await(text, 1)[0]
	reviewerEnvoy.quiet()
	t.Logf("the Envoy listener handed over the lapsed relay of %s: %s", agent.session, d.awaitLapsedHandOver(agent.session))
	if state, holds := d.sessionConsumerHolds(agent.session, first.seq); !holds {
		t.Fatalf("once the listener handed over the lapsed relay of the reviewer's session, that session's consumer reads %s; want it standing with the kept message (stream seq %d) unacknowledged on it while the session is away",
			state, first.seq)
	}
	reviewerEnvoy.close()
	reviewerEnvoy.leaveUnfinished(0)
	reviewerEnvoy.open()
	back := "A note to the reviewer's session now that it is registered again."
	d.sendToSession(agent.session, back, work.worker.session)
	reviewerEnvoy.await(back, 1)
	var returned []deliverFrame
	var shown []string
	for _, frame := range reviewerEnvoy.framesOf(text) {
		if frame.opening == 2 {
			returned = append(returned, frame)
			shown = append(shown, fmt.Sprintf("event %s seq %d acknowledged %t", frame.event, frame.seq, frame.acked))
		}
	}
	if len(returned) != 1 || returned[0].event != first.event || !returned[0].acked {
		t.Fatalf("the reviewer's session, registered again after the listener handed over its lapsed relay, was given the kept message %d times (%s) before a later note; want it once, as event %s, acknowledged",
			len(returned), strings.Join(shown, "; "), first.event)
	}
	sideUnchanged("while the reviewer is in the message's turn,")
	if attempts := d.reviewAttempts(); len(attempts) != 1 {
		t.Fatalf("the started review has %d attempts, want one", len(attempts))
	}
	agent.endBusyTurn()
	taskWait := 20 * time.Second
	if !testwait.Holds(taskWait, testwait.Poll, func() bool { return len(agent.prompts) > 0 }) {
		held := d.d.claim(reviewer)
		t.Fatalf("the reviewer's turn of the kept message ended and its review task was not sent within %s; the claim is %s in turn %t with pending %+v after %d busy answers, want the task that waited behind that turn",
			taskWait, held.State, held.InTurn, held.Pending, agent.busyRefusals())
	}
	review := takeAttestationTask(d.tasksRig, d.client, "review", claim.RoleReviewer, d.head, d.pull)
	if review.worker != agent || review.saved.Session != agent.session {
		t.Fatalf("the review task went to %s session %s, want the session %s the message reached", review.worker.token, review.saved.Session, agent.session)
	}
	t.Logf("busy refusals %d", agent.busyRefusals())
	marker := "A later note to the reviewer."
	d.sendToSession(agent.session, marker, work.worker.session)
	reviewerEnvoy.await(marker, 1)
	var acked int
	for _, frame := range reviewerEnvoy.framesOf(text) {
		if frame.acked {
			acked++
		}
		if frame.event != first.event {
			t.Fatalf("the reviewer's session received the message as event %s and as %s, want one event", first.event, frame.event)
		}
	}
	if acked != 1 {
		t.Fatalf("the reviewer's session acknowledged the message %d times, want once", acked)
	}
	launches, children := d.launchesOf(reviewer), d.children.of(reviewer)
	if len(launches) != 1 || len(children) != 1 || !children[0].running() {
		t.Fatalf("the reviewer was launched %d times with %d processes, want one running process", len(launches), len(children))
	}
	held := d.d.claim(reviewer)
	if held.Locator == nil || held.Session != agent.session || held.Pending == nil || held.Pending.ID != review.saved.BindingID {
		t.Fatalf("in its first turn the reviewer's claim is %s session %s pending %+v, want its process up on delivery %s",
			held.State, held.Session, held.Pending, review.saved.BindingID)
	}
	review.worker.endTurn()
	agent.waitState(supervise.StateIdle)
	if held := d.d.claim(reviewer); held.Locator == nil || len(d.launchesOf(reviewer)) != 1 {
		t.Fatalf("after its first turn the reviewer's claim is %s with process %v after %d launches, want its one process up", held.State, held.Locator, len(d.launchesOf(reviewer)))
	}
	sideUnchanged("after the reviewer's first turn,")
}

func (d *deliverRig) settledStarts() int {
	d.t.Helper()
	var rows int
	if err := d.st.Pool().QueryRow(d.t.Context(), `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start'`, d.key).Scan(&rows); err != nil {
		d.t.Fatal(err)
	}
	return rows
}

func (d *deliverRig) issueStatus() string {
	d.t.Helper()
	var issue scratchIssue
	d.person(http.MethodGet, "/api/v1/issues/"+d.key, nil, http.StatusOK, &issue)
	return issue.Status
}

func (d *deliverRig) attemptsOf(id string) []dispatch.WorkflowAttempt {
	d.t.Helper()
	view := readTypedPlan(d.t, d.client, d.key)
	key := typedPlanSlot(d.t, view, id).Key
	var attempts []dispatch.WorkflowAttempt
	for _, attempt := range view.Attempts {
		if attempt.TaskKey == key {
			attempts = append(attempts, attempt)
		}
	}
	return attempts
}

func launchCount(attempts []dispatch.WorkflowAttempt) int {
	var launches int
	for _, attempt := range attempts {
		launches += len(attempt.Launches)
	}
	return launches
}

// TestAMessageToAStoppedTaskOrToAnIssueInBacklogStartsNothing stops the claim of a selected task while
// its agent works and then sends that task's role a plain message: no attempt, launch, process or turn
// follows. A person then moves the issue to backlog, and messages to the role of the task that waits on
// the stopped one and to the root architect's role leave the issue in backlog with nothing started.
func TestAMessageToAStoppedTaskOrToAnIssueInBacklogStartsNothing(t *testing.T) {
	t.Parallel()
	d := newDeliverRig(t, nil)
	d.selectPlan(false)
	work := takeAttestationTask(d.tasksRig, d.client, "work", claim.RoleImplementer, d.base, 0)
	token := work.worker.token
	if status, body := d.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil, true); status != http.StatusOK {
		t.Fatalf("stop %s = %d %s", token, status, body)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the stopped task's process to end", func() bool {
		held := d.d.claim(token)
		return held.State == string(supervise.StateQueued) && held.Locator == nil
	})
	workAttempts, workLaunches := d.attemptsOf("work"), len(d.launchesOf(token))
	children := len(d.children.of(token))
	if children != 1 {
		t.Fatalf("the stopped task had %d processes, want the one it started with", children)
	}
	nothingStarted := func(when string, tokens ...claim.Token) {
		t.Helper()
		if rows := d.settledStarts(); rows != 0 {
			t.Fatalf("%s the outbox holds %d start rows for %s, want none", when, rows, d.key)
		}
		for _, each := range tokens {
			if each == token {
				if got := len(d.launchesOf(each)); got != workLaunches {
					t.Fatalf("%s the stopped task was launched %d times, want %d", when, got, workLaunches)
				}
				continue
			}
			if got := len(d.launchesOf(each)); got != 0 {
				t.Fatalf("%s %s was launched %d times, want none", when, each, got)
			}
		}
		if got := d.attemptsOf("work"); len(got) != len(workAttempts) || launchCount(got) != launchCount(workAttempts) {
			t.Fatalf("%s the stopped task has %d attempts with %d launches, want %d with %d", when, len(got), launchCount(got), len(workAttempts), launchCount(workAttempts))
		}
		if got := d.attemptsOf("review"); len(got) != 0 {
			t.Fatalf("%s the waiting review has %d attempts, want none", when, len(got))
		}
		if got := len(d.children.of(token)); got != children {
			t.Fatalf("%s the stopped task has %d processes, want its first alone", when, got)
		}
		select {
		case prompt := <-work.worker.prompts:
			t.Fatalf("%s the stopped task's agent was given %q, want nothing", when, prompt.Message)
		default:
		}
	}

	before := d.lastWake(token)
	d.publishToRole(token, "One more thing about the change before you stop.", "deliver-stopped-task", work.worker.session)
	d.awaitWakeTaken(token, before)
	nothingStarted("after the message to the stopped task,", token)

	d.person(http.MethodPatch, "/api/v1/issues/"+d.key, map[string]string{"status": "backlog"}, http.StatusOK, nil)
	architect := d.worker(claim.RoleArchitect).token
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the issue in backlog to end its architect's process", func() bool {
		return d.d.claim(architect).Locator == nil
	})
	architectLaunches := len(d.launchesOf(architect))
	reviewer := d.taskToken("review")
	for _, to := range []claim.Token{reviewer, architect} {
		before := d.lastWake(to)
		d.publishToRole(to, "A question about the paused work.", "deliver-backlog-"+string(to), work.worker.session)
		d.awaitWakeTaken(to, before)
	}
	nothingStarted("after the messages to the issue in backlog,", token, reviewer)
	if got := len(d.launchesOf(architect)); got != architectLaunches {
		t.Fatalf("after the messages to the issue in backlog its architect was launched %d times, want %d", got, architectLaunches)
	}
	if status := d.issueStatus(); status != "backlog" {
		t.Fatalf("after the messages the issue is %q in Dispatch, want backlog", status)
	}
}

func (d *deliverRig) stopsOf(token claim.Token) int {
	var stops int
	for _, call := range d.rt.CallsOf("Stop") {
		if call.Locator.Claim == token {
			stops++
		}
	}
	return stops
}

func (d *deliverRig) queueEndNotYetDue(role claim.Role) int64 {
	d.t.Helper()
	issue, err := store.ReadOnly(d.t.Context(), d.st.Pool(), "read the issue of the queued end", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return record.NewStore().Issue(ctx, tx, d.key)
	})
	if err != nil || issue == nil {
		d.t.Fatalf("read the issue %s: %v", d.key, err)
	}
	row := mustOutboxRow(d.t, d.key, record.SuperviseRequest{Op: "end_session", Tree: issue.Tree, Role: role,
		Generation: issue.GenerationOf("end_session", role), Reason: "the daemon ends the idle session"}, time.Now().Add(time.Hour))
	enqueueOutbox(d.t, d.st.Pool(), record.NewStore(), row)
	var id int64
	if err := d.st.Pool().QueryRow(d.t.Context(), `select id from outbox where issue = $1 and kind = $2 and payload->>'op' = 'end_session'
		and payload->>'role' = $3 order by id desc limit 1`, d.key, string(record.OutboxKindSupervise), string(role)).Scan(&id); err != nil {
		d.t.Fatalf("read the queued end of %s's %s: %v", d.key, role, err)
	}
	return id
}

func (d *deliverRig) runQueuedRow(id int64, what string) {
	d.t.Helper()
	if _, err := d.st.Pool().Exec(d.t.Context(), `update outbox set next_at = now() where id = $1`, id); err != nil {
		d.t.Fatalf("make %s due: %v", what, err)
	}
	testwait.WithinPolling(d.t, stepRecordsWait, testwait.Poll, what+" to run and leave the outbox", func() bool {
		var queued bool
		if err := d.st.Pool().QueryRow(d.t.Context(), `select exists (select 1 from outbox where id = $1)`, id).Scan(&queued); err != nil {
			d.t.Fatal(err)
		}
		return !queued
	})
}

func (d *deliverRig) startRowsOf(role claim.Role) int {
	d.t.Helper()
	var rows int
	if err := d.st.Pool().QueryRow(d.t.Context(), `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'op' = 'start'
		and payload->>'role' = $3`, d.key, string(record.OutboxKindSupervise), string(role)).Scan(&rows); err != nil {
		d.t.Fatal(err)
	}
	return rows
}

// TestAMessageThatStartsTheRootArchitectAgainReachesItOnceAfterAFailedStart ends the root architect's
// session by its own exit on an active issue, queues an end of that session that is not due yet, and then
// publishes a message to its role. The pod's launcher refuses the first launch of the message's start: the
// claim shows that refusal, and the daemon launches the architect again. The queued end runs after the
// start and before the architect's first turn, and leaves the session the message started alone. That
// session receives the message once, the start's one task gives it its first turn, and one launch and one
// process serve the return.
func TestAMessageThatStartsTheRootArchitectAgainReachesItOnceAfterAFailedStart(t *testing.T) {
	t.Parallel()
	d := newDeliverRig(t, func(r *tasksRig) { r.cfg.ProbeInterval = time.Second })
	d.selectPlan(false)
	work := takeAttestationTask(d.tasksRig, d.client, "work", claim.RoleImplementer, d.base, 0)
	architect := d.worker(claim.RoleArchitect)
	token := architect.token
	held := d.d.claim(token)
	exit := claim.ExitRequest{ClaimToken: token, SessionID: architect.session, Secret: architect.secret,
		Generation: held.Generation, Reason: "the agent ended its session"}
	if status, answer := d.d.request(http.MethodPost, "/legion/v1/claims/exit", exit, false); status != http.StatusNoContent {
		t.Fatalf("the architect's exit answered %d %s, want 204", status, answer)
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the root architect queued with its session kept", func() bool {
		c := d.d.claim(token)
		return c.State == string(supervise.StateQueued) && c.Session == held.Session && c.Locator == nil
	})
	architect.closeConn()
	d.ended[token] = true
	launches, processes := len(d.launchesOf(token)), len(d.children.of(token))
	end := d.queueEndNotYetDue(claim.RoleArchitect)
	d.children.refuseNext(token, fmt.Errorf("the pod's launcher refused the start of %s: %w", token, runtime.ErrReportsWait))
	text := "The implementer asks whether the notes belong in this change."
	before := d.lastWake(token)
	d.publishToRole(token, text, "deliver-architect-return", work.worker.session)
	d.awaitWakeTaken(token, before)
	var failed api.OperatorClaim
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the refused start to show on the architect's claim", func() bool {
		failed = d.d.claim(token)
		return failed.LastStartFailure != ""
	})
	t.Logf("refused start: %s at %v, state %s", failed.LastStartFailure, failed.LastStartFailureAt, failed.State)
	var spec runtime.SpawnSpec
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the architect's launch after the refused one", func() bool {
		specs := d.launchesOf(token)
		if len(specs) <= launches {
			return false
		}
		spec = specs[len(specs)-1]
		return true
	})
	startTask := workflow.SessionWakeTask(pods.WakeRoleMessage, string(token))
	var givenMu sync.Mutex
	var given []shimwire.Prompt
	agent := d.newTaskAgent(spec)
	agent.turnsAtArrival.Store(false)
	agent.holdArchitectPrompt = func(prompt shimwire.Prompt) bool {
		if !strings.Contains(prompt.Message, startTask) {
			return false
		}
		givenMu.Lock()
		given = append(given, prompt)
		givenMu.Unlock()
		return true
	}
	givenTasks := func() []shimwire.Prompt {
		givenMu.Lock()
		defer givenMu.Unlock()
		return slices.Clone(given)
	}
	secret, registered := agent.registerSession(spec.BootToken, agent.session, true)
	if !registered || !d.joinTaskAgent(spec, agent, &secret) {
		t.Fatalf("the daemon refused the architect's launch %d", spec.Generation)
	}
	d.claims[token] = agent
	delete(d.ended, token)
	stops := d.stopsOf(token)
	t.Logf("the architect ended on session %s and came back on %s", held.Session, agent.session)
	envoy := d.envoySession(agent.session, token)
	envoy.open()
	first := envoy.await(text, 1)[0]
	taskWait := 20 * time.Second
	if sibling := d.d.claim(work.worker.token); !sibling.InTurn {
		t.Fatalf("the implementer's claim %s is %s in no turn when the architect's message asks for a start, want it in its work task's turn", work.worker.token, sibling.State)
	}
	if !testwait.Holds(taskWait, testwait.Poll, func() bool { return len(givenTasks()) > 0 }) {
		c := d.d.claim(token)
		if c.Pending != nil && d.d.claim(work.worker.token).InTurn {
			t.Fatalf("the returned architect's task %s stayed unsent for %s while the implementer's claim of the same issue was in its turn; want it sent without waiting on the other role",
				c.Pending.ID, taskWait)
		}
		t.Fatalf("the returned architect was given no task of the start its message asked for within %s; its claim is %s with pending %+v and %d start rows queued",
			taskWait, c.State, c.Pending, d.startRowsOf(claim.RoleArchitect))
	}
	if sibling := d.d.claim(work.worker.token); !sibling.InTurn {
		t.Fatalf("the implementer's claim %s left its turn (%s) before the architect's task went, want the task sent while the other role works", work.worker.token, sibling.State)
	}
	task := givenTasks()[0]
	d.runQueuedRow(end, "the end of the architect's session queued before the message's start")
	children := d.children.of(token)
	if c := d.d.claim(token); c.Locator == nil || c.Session != agent.session || d.stopsOf(token) != stops ||
		len(children) <= processes || !children[len(children)-1].running() {
		t.Fatalf("after the end queued before the message's start ran, the architect is %s on session %s with process %v after %d stops, want the session the message started up with no stop before its first turn",
			c.State, c.Session, c.Locator, d.stopsOf(token)-stops)
	}
	agent.startTurn(task)
	agent.answer()
	agent.endTurn()
	agent.waitState(supervise.StateIdle)
	marker := "A later note to the architect."
	d.sendToSession(agent.session, marker, work.worker.session)
	envoy.await(marker, 1)
	if frames := envoy.framesOf(text); len(frames) != 1 || frames[0].event != first.event {
		t.Fatalf("the returned architect's session received the message in %d frames, want one", len(frames))
	}
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the architect's start rows to leave the outbox", func() bool {
		return d.startRowsOf(claim.RoleArchitect) == 0
	})
	testwait.Holds(3*time.Second, testwait.Poll, func() bool { return len(givenTasks()) > 1 })
	if tasks := givenTasks(); len(tasks) != 1 {
		t.Fatalf("the returned architect was given the task of the message's start %d times, want once", len(tasks))
	}
	after, children := d.launchesOf(token)[launches:], d.children.of(token)[processes:]
	if len(after) != 1 || len(children) != 1 || !children[0].running() {
		t.Fatalf("the message's return made %d launches and %d processes after the refused launch, want one launch with its one process running", len(after), len(children))
	}
	if c := d.d.claim(token); c.Locator == nil || c.Session != agent.session || d.stopsOf(token) != stops {
		t.Fatalf("after its first turn the returned architect is %s on session %s with process %v after %d stops, want its process up on %s",
			c.State, c.Session, c.Locator, d.stopsOf(token)-stops, agent.session)
	}
}

func (d *deliverRig) selectCheckedPlan() {
	d.t.Helper()
	d.selectPlanWith(fmt.Sprintf(`
:::plan_task{#check role="tester" needs=%[1]q attests=%[1]q}
Check the change.
:::
`, "dispatch://"+d.key+"/artifact/plan-md#b-work"))
}

func (d *deliverRig) awaitLaunchAfter(token claim.Token, launched int) runtime.SpawnSpec {
	d.t.Helper()
	var specs []runtime.SpawnSpec
	testwait.WithinPolling(d.t, stepRecordsWait, testwait.Poll, fmt.Sprintf("launch %d of %s", launched+1, token), func() bool {
		specs = d.launchesOf(token)
		return len(specs) > launched
	})
	return specs[len(specs)-1]
}

func (d *deliverRig) sendToGoneSession(session, text, from string) string {
	d.t.Helper()
	status, answer := d.listener.send(map[string]any{
		"target_session": session, "message": text, "source": "agent", "source_session": from, "idempotency_key": text,
	})
	var sent struct {
		Event     string `json:"event_id"`
		Recipient string `json:"recipient_state"`
	}
	if status != http.StatusOK && status != http.StatusAccepted || json.Unmarshal([]byte(answer), &sent) != nil || sent.Event == "" || sent.Recipient != "gone" {
		d.t.Fatalf("the direct message to %s answered %d %s, want it kept for a session Envoy reads as gone", session, status, answer)
	}
	return sent.Event
}

func (d *deliverRig) startsNothing(token claim.Token, task, what string, launches, processes int, agent *stepClaimant) {
	d.t.Helper()
	attempts := d.attemptsOf(task)
	started := testwait.Holds(3*time.Second, testwait.Poll, func() bool {
		return len(d.launchesOf(token)) != launches || len(d.children.of(token)) != processes
	})
	if got := d.attemptsOf(task); started || len(got) != len(attempts) || launchCount(got) != launchCount(attempts) {
		d.t.Fatalf("%s made %d launches and %d processes (want %d and %d) and left the task %s %d attempts with %d launches (want %d with %d)",
			what, len(d.launchesOf(token)), len(d.children.of(token)), launches, processes, task, len(got), launchCount(got), len(attempts), launchCount(attempts))
	}
	select {
	case prompt := <-agent.prompts:
		d.t.Fatalf("%s gave the agent of %s the prompt %.300q, want no turn", what, token, prompt.Message)
	default:
	}
}

// TestADirectMessageToAnInactiveTesterReachesTheSessionItsTaskStartsAgainOnce selects a plan whose tester
// task needs the implementer's report. A message to the tester's role before that report starts no
// attempt, launch or process. Once the report is in, the tester takes its task and then leaves: by its
// own exit in one case, and by the death of its process in the other. The daemon starts the tester's
// current attempt again from the plan, before any message, and the Envoy record of the session lapses.
// A direct message to that session then reaches the daemon as a wake and starts nothing more. The
// session the attempt's next launch resumes receives the message once, and a later note to that current
// session starts no launch, process or turn.
func TestADirectMessageToAnInactiveTesterReachesTheSessionItsTaskStartsAgainOnce(t *testing.T) {
	for i, ending := range []string{"after its own exit", "after its process died"} {
		t.Run(ending, func(t *testing.T) {
			t.Parallel()
			d := newLapsingDeliverRig(t, nil, deliverLapse)
			d.selectCheckedPlan()
			work := takeAttestationTask(d.tasksRig, d.client, "work", claim.RoleImplementer, d.base, 0)
			tester := d.taskToken("check")
			before := d.lastWake(tester)
			d.publishToRole(tester, "Can the checks start before the change is reported?", fmt.Sprintf("deliver-unmet-%d", i), work.worker.session)
			d.awaitWakeTaken(tester, before)
			if attempts := d.attemptsOf("check"); len(attempts) != 0 || len(d.launchesOf(tester)) != 0 || len(d.children.of(tester)) != 0 {
				t.Fatalf("a message to the role of the tester whose needs are unmet started %d attempts, %d launches and %d processes, want none",
					len(attempts), len(d.launchesOf(tester)), len(d.children.of(tester)))
			}
			work.submit(t, d.client, report.Facts{Summary: "Implemented the change.", Commit: d.head, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: d.pull}})
			work.worker.endTurn()
			check := takeAttestationTask(d.tasksRig, d.client, "check", claim.RoleTester, d.head, 0, d.pull)
			session := check.worker.session
			envoy := d.envoySession(session, tester)
			envoy.open()
			if i == 0 {
				held := d.d.claim(tester)
				exit := claim.ExitRequest{ClaimToken: tester, SessionID: session, Secret: check.worker.secret,
					Generation: held.Generation, Reason: "the agent ended its session"}
				if status, answer := d.d.request(http.MethodPost, "/legion/v1/claims/exit", exit, false); status != http.StatusNoContent {
					t.Fatalf("the tester's exit answered %d %s, want 204", status, answer)
				}
				check.worker.closeConn()
			} else {
				if err := d.rt.Stop(t.Context(), *check.saved.ProcessLocator); err != nil {
					t.Fatalf("end the tester's process: %v", err)
				}
				check.worker.closeConn()
				for _, child := range d.children.of(tester) {
					child.stop()
				}
				d.rt.Emit(runtime.Observation{Kind: runtime.Gone, Locator: *check.saved.ProcessLocator, At: time.Now()})
			}
			d.ended[tester] = true
			envoy.close()
			spec := d.awaitLaunchAfter(tester, 1)
			attempts := d.attemptsOf("check")
			if len(attempts) != 1 || !attempts[0].Current || attempts[0].Report != nil || len(attempts[0].Launches) != 2 ||
				!attempts[0].Launches[0].Retired || attempts[0].Launches[1].Retired {
				t.Fatalf("once the tester's session ended %s its task holds %d attempts %+v, want its one current attempt with its first launch retired and a second one open",
					ending, len(attempts), attempts)
			}
			t.Logf("the daemon started the tester's attempt again from the plan as generation %d before any message, resuming %q", spec.Generation, resumedSession(spec))
			t.Logf("the Envoy listener handed over the lapsed relay of %s: %s", session, d.awaitLapsedHandOver(session))
			if held := d.d.claim(tester); held.InTurn || held.State == "running" {
				t.Fatalf("before the message the tester is %s in turn %t, want no session of it running", held.State, held.InTurn)
			}
			launches, processes := len(d.launchesOf(tester)), len(d.children.of(tester))
			text := "A question for the tester about what the check covers."
			wakes := d.lastSessionWake(session)
			event := d.sendToGoneSession(session, text, work.worker.session)
			d.awaitSessionWakeTaken(session, wakes)
			if started := testwait.Holds(3*time.Second, testwait.Poll, func() bool {
				return len(d.launchesOf(tester)) != launches || len(d.children.of(tester)) != processes
			}); started {
				t.Fatalf("the direct message to the inactive tester's session made %d launches and %d processes, want the %d and %d its current attempt had",
					len(d.launchesOf(tester)), len(d.children.of(tester)), launches, processes)
			}
			again := takeAttestationTask(d.tasksRig, d.client, "check", claim.RoleTester, d.head, 0, d.pull)
			if again.worker.session != session || again.start.Launch != 2 || again.start.Run != check.start.Run {
				t.Fatalf("the tester's task came back as launch %d of attempt %s in session %s, want launch 2 of attempt %s in the session %s the message was sent to",
					again.start.Launch, again.start.Run, again.worker.session, check.start.Run, session)
			}
			envoy.open()
			envoy.await(text, 1)
			testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the tester's task turn", func() bool { return d.d.claim(tester).InTurn })
			turn := d.d.claim(tester).LastTurnStart
			marker := "A later note to the tester's current session."
			d.sendToSession(session, marker, work.worker.session)
			envoy.await(marker, 1)
			if frames := envoy.framesOf(text); len(frames) != 1 || frames[0].event != event || !frames[0].acked || frames[0].opening != 2 {
				t.Fatalf("the tester's session was given the direct message %d times (%+v), want it once, as event %s, acknowledged after the session came back",
					len(frames), frames, event)
			}
			d.startsNothing(tester, "check", "the note to the tester's current session", launches, processes, again.worker)
			if held := d.d.claim(tester); !held.InTurn || held.Session != session || turn == nil || held.LastTurnStart == nil || !held.LastTurnStart.Equal(*turn) {
				t.Fatalf("after the note to its current session the tester is %s on %s in turn %t from %v, want the task's turn from %v on %s",
					held.State, held.Session, held.InTurn, held.LastTurnStart, turn, session)
			}
		})
	}
}

// TestADirectMessageToAReplacedSessionOrToATaskInADeclaredWaitStartsNothing sends a direct message to a
// session whose Envoy record lapsed while the daemon no longer gives it work. In one case the
// implementer's task was stopped and retried in a new session, and the message goes to the old session.
// In the other the implementer declared a wait and ended its turn, and the message goes to its waiting
// session. Each message reaches the daemon as a wake and starts no attempt, launch, process or turn, and
// the new session is not given the old session's message and the declared wait stands.
func TestADirectMessageToAReplacedSessionOrToATaskInADeclaredWaitStartsNothing(t *testing.T) {
	for i, recipient := range []string{"a session a fresh retry replaced", "a task in a declared wait"} {
		t.Run(recipient, func(t *testing.T) {
			t.Parallel()
			d := newLapsingDeliverRig(t, nil, deliverLapse)
			d.selectPlan(false)
			work := takeAttestationTask(d.tasksRig, d.client, "work", claim.RoleImplementer, d.base, 0)
			token, session := work.worker.token, work.worker.session
			envoy := d.envoySession(session, token)
			envoy.open()
			agent := work.worker
			var current *deliverSession
			var waitID string
			if i == 0 {
				if status, body := d.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil, true); status != http.StatusOK {
					t.Fatalf("stop %s = %d %s", token, status, body)
				}
				testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the stopped task's process to end", func() bool {
					held := d.d.claim(token)
					return held.State == string(supervise.StateQueued) && held.Locator == nil
				})
				d.ended[token] = true
				if status, body := d.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", map[string]any{"freshSession": true}, true); status/100 != 2 {
					t.Fatalf("the operator's retry of %s in a new session = %d %s, want it accepted", token, status, body)
				}
				next := takeAttestationTask(d.tasksRig, d.client, "work", claim.RoleImplementer, d.base, 0)
				if next.worker.session == session || next.start.Launch != 2 || next.start.Run != work.start.Run {
					t.Fatalf("the retry gave the task launch %d of attempt %s in session %s, want launch 2 of attempt %s in a session other than %s",
						next.start.Launch, next.start.Run, next.worker.session, work.start.Run, session)
				}
				agent = next.worker
				current = d.envoySession(next.worker.session, token)
				current.open()
			} else {
				status, body := d.d.request(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{ClaimToken: token, SessionID: session,
					Secret: work.worker.secret, WaitingOn: "the owner's answer about the notes", WakeAt: time.Now().UTC().Add(time.Hour).Format(time.RFC3339)}, false)
				var declared api.WaitResponse
				if status != http.StatusOK || json.Unmarshal(body, &declared) != nil || declared.Wait == nil || declared.Wait.ID == "" || declared.Wait.Kind != "task" {
					t.Fatalf("the implementer's wait declaration = %d %s, want 200 with the task wait it recorded", status, body)
				}
				waitID = declared.Wait.ID
				work.worker.endTurn()
				testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the waiting implementer's turn to end", func() bool { return !d.d.claim(token).InTurn })
			}
			envoy.close()
			t.Logf("the Envoy listener handed over the lapsed relay of %s: %s", session, d.awaitLapsedHandOver(session))
			held := d.d.claim(token)
			launches, processes := len(d.launchesOf(token)), len(d.children.of(token))
			text := "A question for the implementer about the notes."
			wakes := d.lastSessionWake(session)
			event := d.sendToGoneSession(session, text, d.worker(claim.RoleArchitect).session)
			d.awaitSessionWakeTaken(session, wakes)
			d.startsNothing(token, "work", "the direct message to "+recipient, launches, processes, agent)
			after := d.d.claim(token)
			if after.InTurn != held.InTurn || after.Session != held.Session || after.Generation != held.Generation ||
				(after.LastTurnStart == nil) != (held.LastTurnStart == nil) || after.LastTurnStart != nil && !after.LastTurnStart.Equal(*held.LastTurnStart) {
				t.Fatalf("the direct message to %s moved the implementer from %s generation %d on %s in turn %t from %v to %s generation %d on %s in turn %t from %v, want it unchanged",
					recipient, held.State, held.Generation, held.Session, held.InTurn, held.LastTurnStart, after.State, after.Generation, after.Session, after.InTurn, after.LastTurnStart)
			}
			if current != nil {
				if frames := current.framesOf(text); len(frames) != 0 {
					t.Fatalf("the session the retry started was given the message to the session it replaced: %+v (event %s), want nothing", frames, event)
				}
			}
			if waitID != "" {
				var standing bool
				for _, wait := range readTypedPlan(t, d.client, d.key).TaskWaits() {
					if wait.ID == waitID {
						standing = wait.Current && wait.EndedAt == nil
					}
				}
				if !standing {
					t.Fatalf("after the direct message to the waiting implementer its wait %s no longer stands in Dispatch, want it current", waitID)
				}
			}
		})
	}
}
