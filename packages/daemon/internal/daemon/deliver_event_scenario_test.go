package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type deliverRig struct {
	*tasksRig
	client   *dispatch.HTTPClient
	listener *idleRigListener
	bus      *nats.Conn
	js       jetstream.JetStream
	children *deliverChildren
	base     string
	head     string
	branch   string
	pull     int
}

func newDeliverRig(t *testing.T, configure func(*tasksRig)) *deliverRig {
	t.Helper()
	d := &deliverRig{}
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		d.listener = startIdleRigListener(t, r.cfg.NatsURLs[0], "deliver-event")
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
	return d
}

func (d *deliverRig) selectPlan(side bool) {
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
	if side {
		form += `
:::plan_task{#side role="implementer" merges="false" workspace="worktree"}
Write the notes that go beside the change.
:::
`
	}
	artifact := d.document("plan.md", form)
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
			if ok && report.Kind == "role_message" && report.Role == string(token) && meta.Sequence.Stream > latest {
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
	var sequence uint64
	testwait.WithinPolling(d.t, stepRecordsWait, testwait.Poll, "the wake report of "+string(token), func() bool {
		sequence = d.lastWake(token)
		return sequence > after
	})
	testwait.WithinPolling(d.t, stepRecordsWait, testwait.Poll, "the daemon to take the wake report of "+string(token), func() bool {
		return wakeAcked(d.t.Context(), d.js, d.cfg.Project, sequence)
	})
	return sequence
}

type deliverFrame struct {
	event string
	text  string
	seq   uint64
	acked bool
	at    time.Time
}

type deliverSession struct {
	t       *testing.T
	d       *deliverRig
	session string
	role    claim.Token
	mu      sync.Mutex
	frames  []deliverFrame
	unacked int
	sub     *nats.Subscription
	opened  int
}

func (d *deliverRig) envoySession(session string, role claim.Token) *deliverSession {
	return &deliverSession{t: d.t, d: d, session: session, role: role}
}

func (s *deliverSession) leaveUnanswered(frames int) {
	s.mu.Lock()
	s.unacked = frames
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
	for _, call := range []struct {
		path string
		body map[string]any
	}{
		{"/v1/interests/subscribe", map[string]any{"session_id": s.session, "topics": []string{}, "self_subscribed": true,
			"delivery": map[string]any{"consumer": true, "epoch": epoch}}},
		{"/v1/roles/set", map[string]any{"session_id": s.session, "role": string(s.role)}},
	} {
		if status, answer := s.d.listener.call(call.path, call.body); status != http.StatusOK {
			s.t.Fatalf("%s of %s = %d %s", call.path, s.session, status, answer)
		}
	}
}

func (s *deliverSession) close() {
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
	if s.unacked > 0 {
		s.unacked--
		s.frames = append(s.frames, frame)
		s.mu.Unlock()
		return
	}
	frame.acked = true
	s.frames = append(s.frames, frame)
	s.mu.Unlock()
	_ = msg.Respond([]byte(idleRigRelayReceived))
	_ = msg.Respond([]byte(idleRigRelayDone))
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
	t    *testing.T
	dir  string
	mu   sync.Mutex
	all  []*deliverChild
	fail map[claim.Token]int
}

func newDeliverChildren(t *testing.T) *deliverChildren {
	c := &deliverChildren{t: t, dir: t.TempDir(), fail: map[claim.Token]int{}}
	t.Cleanup(c.stopAll)
	return c
}

func (c *deliverChildren) failNext(token claim.Token, times int) {
	c.mu.Lock()
	c.fail[token] = times
	c.mu.Unlock()
}

func (c *deliverChildren) effect(_ context.Context, method string, token claim.Token) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch method {
	case "Spawn", "Resume":
		if c.fail[token] > 0 {
			c.fail[token]--
			return fmt.Errorf("the pod refused the process of %s", token)
		}
		file := filepath.Join(c.dir, fmt.Sprintf("%s-%d.log", token, len(c.all)))
		cmd := exec.Command("sh", "-c", `while :; do date +%s.%N >> "$0"; sleep 0.1; done`, file)
		if err := cmd.Start(); err != nil {
			return err
		}
		child := &deliverChild{token: token, file: file, cmd: cmd, done: make(chan struct{})}
		go func() {
			_ = cmd.Wait()
			close(child.done)
		}()
		c.all = append(c.all, child)
	case "Stop":
		for _, child := range c.all {
			if child.token == token {
				child.stop()
			}
		}
	}
	return nil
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
// start the reviewer; the daemon restarts between that start and the message's receipt, the reviewer's
// session leaves the message's first delivery unacknowledged and comes back, and the reviewer, still in
// the turn the message gave it, receives its task once that turn ends. One process and one attempt serve
// the reviewer, the message is acknowledged once, and the busy task's process, custody, working copy and
// Envoy session stay as they were.
func TestAKeptMessageWaitsForItsTaskAndReachesTheSessionThatTaskStartsOnce(t *testing.T) {
	t.Parallel()
	d := newDeliverRig(t, nil)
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
	reviewerEnvoy.leaveUnanswered(1)
	reviewerEnvoy.open()
	first := reviewerEnvoy.await(text, 1)[0]
	reviewerEnvoy.close()
	reviewerEnvoy.open()
	again := reviewerEnvoy.await(text, 2)[1]
	if again.event != first.event || first.acked || !again.acked {
		t.Fatalf("the returning session was given %+v after the unanswered %+v, want the same event acknowledged", again, first)
	}
	sideUnchanged("while the reviewer is in the message's turn,")
	if attempts := d.reviewAttempts(); len(attempts) != 1 {
		t.Fatalf("the started review has %d attempts, want one", len(attempts))
	}
	agent.endBusyTurn()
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

// TestAMessageThatStartsTheRootArchitectAgainReachesItOnceAfterAFailedStart ends the root architect's
// session by its own exit on an active issue and then publishes a message to its role. The first process
// start of the message's return fails: the claim shows that failure, and the daemon starts the architect
// again on the session it kept. That session receives the message once and its first turn runs with the
// one process up.
func TestAMessageThatStartsTheRootArchitectAgainReachesItOnceAfterAFailedStart(t *testing.T) {
	t.Parallel()
	d := newDeliverRig(t, nil)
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
	d.children.failNext(token, 1)
	text := "The implementer asks whether the notes belong in this change."
	before := d.lastWake(token)
	d.publishToRole(token, text, "deliver-architect-return", work.worker.session)
	d.awaitWakeTaken(token, before)
	var failed api.OperatorClaim
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the failed start to show on the architect's claim", func() bool {
		failed = d.d.claim(token)
		return failed.LastStartFailure != ""
	})
	t.Logf("failed start: %s at %v, state %s", failed.LastStartFailure, failed.LastStartFailureAt, failed.State)
	var spec runtime.SpawnSpec
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the architect's start after the failed one", func() bool {
		specs := d.launchesOf(token)
		if len(specs) <= launches {
			return false
		}
		spec = specs[len(specs)-1]
		return true
	})
	agent := d.newTaskAgent(spec)
	secret, registered := agent.registerSession(spec.BootToken, agent.session, true)
	if !registered || !d.joinTaskAgent(spec, agent, &secret) {
		t.Fatalf("the daemon refused the architect's start %d", spec.Generation)
	}
	d.claims[token] = agent
	delete(d.ended, token)
	t.Logf("the architect ended on session %s and came back on %s", held.Session, agent.session)
	envoy := d.envoySession(agent.session, token)
	envoy.open()
	first := envoy.await(text, 1)[0]
	agent.awaitAlone(1)
	marker := "A later note to the architect."
	d.sendToSession(agent.session, marker, work.worker.session)
	envoy.await(marker, 1)
	if frames := envoy.framesOf(text); len(frames) != 1 || frames[0].event != first.event {
		t.Fatalf("the returned architect's session received the message in %d frames, want one", len(frames))
	}
	after := d.launchesOf(token)
	children := d.children.of(token)
	if len(after) != launches+1 || len(children) <= processes || !children[len(children)-1].running() {
		t.Fatalf("the message's return made %d launches and %d processes, want one launch with its process running after the failed start", len(after)-launches, len(children)-processes)
	}
	if c := d.d.claim(token); c.Locator == nil || c.Session != agent.session {
		t.Fatalf("after its first turn the returned architect is %s on session %s with process %v, want its process up on %s", c.State, c.Session, c.Locator, agent.session)
	}
}
