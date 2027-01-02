package daemon

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/topology"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/claudecode"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const convertedToolLimit = 3 * time.Second

type convertedOptions struct {
	wraps       []func(project string, inner runtime.Runtime) runtime.Runtime
	tunes       []func(project string, o *overrides)
	configures  []func(project string, cfg *config.Config)
	dispatchEnv []string
}

func (o *convertedOptions) dispatching(env ...string) {
	o.dispatchEnv = append(o.dispatchEnv, env...)
}

func (o *convertedOptions) wrapping(wrap func(project string, inner runtime.Runtime) runtime.Runtime) {
	o.wraps = append(o.wraps, wrap)
}

func (o *convertedOptions) tuning(tune func(project string, o *overrides)) {
	o.tunes = append(o.tunes, tune)
}

func (o *convertedOptions) configuring(configure func(project string, cfg *config.Config)) {
	o.configures = append(o.configures, configure)
}

type convertedStep struct {
	order   int
	name    string
	prepare func(*convertedOptions)
	run     func(*convertedFeeds, *testing.T)
}

var convertedSteps []convertedStep

func (s convertedStep) add() bool {
	convertedSteps = append(convertedSteps, s)
	return true
}

type convertedFeeds struct {
	t        *testing.T
	board    *scratchDispatch
	natsURL  string
	listener *idleRigListener
	a, b     *convertedProject
	recovery *convertedRecovery
}

type convertedProject struct {
	s       *convertedFeeds
	name    string
	rig     *personHandoverRig
	fake    *fake.Runtime
	options convertedOptions

	controllerToken  claim.Token
	controllerLaunch runtime.SpawnSpec
	controllerPod    string
	controller       *convertedSession
	controllerRun    *convertedLauncher

	key            string
	architect      *convertedSession
	team2          string
	team2Architect *convertedSession

	mu          sync.Mutex
	runs        *taskwayRuns
	unreachable bool
	launchers   []*convertedLauncher
}

func TestAControllerThatTheLauncherRunsHearsItsFeedsAndRecoversInItsOwnProjectAndConversation(t *testing.T) {
	t.Parallel()
	runConvertedSteps(t, convertedSteps)
}

func TestTheLauncherSendsItsKeptTurnEndsToTheRestartedDaemonAndAStopHoldsOnlyItsOwnRecovery(t *testing.T) {
	t.Parallel()
	runConvertedSteps(t, convertedRestartSteps)
}

var convertedRestartSteps []convertedStep

func TestTheDaemonKeepsItsOwnNoticesOffAControllerThatTheLauncherRuns(t *testing.T) {
	t.Parallel()
	runConvertedSteps(t, convertedNoticeSteps)
}

var convertedNoticeSteps []convertedStep

func (s convertedStep) toNoticesTest() bool {
	convertedNoticeSteps = append(convertedNoticeSteps, s)
	return true
}

func TestAControllerThatTheLauncherRunsActsOnlyOnThePodsAndTheReleaseOfItsOwnProject(t *testing.T) {
	t.Parallel()
	runConvertedSteps(t, convertedPodSteps)
}

var convertedPodSteps []convertedStep

func (s convertedStep) toPodsTest() bool {
	convertedPodSteps = append(convertedPodSteps, s)
	return true
}

func (s convertedStep) afterRestart() bool {
	convertedRestartSteps = append(convertedRestartSteps, s)
	return true
}

func runConvertedSteps(t *testing.T, registered []convertedStep) {
	t.Helper()
	steps := slices.Clone(registered)
	slices.SortStableFunc(steps, func(a, b convertedStep) int { return cmp.Compare(a.order, b.order) })
	var o convertedOptions
	for _, step := range steps {
		if step.prepare != nil {
			step.prepare(&o)
		}
	}
	started := time.Now()
	s := newConvertedFeeds(t, o)
	t.Logf("the two projects, their controllers and architects were up after %s", time.Since(started).Round(time.Millisecond))
	for _, step := range steps {
		began := time.Now()
		t.Run(step.name, func(t *testing.T) { step.run(s, t) })
		t.Logf("step %d took %s", step.order, time.Since(began).Round(time.Millisecond))
	}
}

func newConvertedFeeds(t *testing.T, o convertedOptions) *convertedFeeds {
	t.Helper()
	_, natsURL := testnats.StartInProcess(t)
	provisionPrivateProjects(t, natsURL)
	listener := startIdleRigListener(t, natsURL, "converted-feeds", idleRigControllerListenerEnv...)
	board := startScratchDispatchOn(t, scratchDispatchOptions{
		natsURL: natsURL,
		env:     append(append(slices.Clone(createsStaged), "ENVOY_URL="+listener.url), o.dispatchEnv...),
	})
	s := &convertedFeeds{t: t, board: board, natsURL: natsURL, listener: listener}
	s.a = s.project(o, nil)
	s.b = s.project(o, s.a)
	s.a.launchController()
	s.b.tellController()
	s.a.key, s.a.architect = s.a.admitTeam("Sort the release notes")
	s.a.team2, s.a.team2Architect = s.a.admitTeam("Check the installer checksums")
	s.b.key, s.b.architect = s.b.admitTeam("Rotate the staging keys")
	return s
}

func provisionPrivateProjects(t *testing.T, natsURL string) {
	t.Helper()
	js, err := testnats.Connect(t, natsURL).JetStream()
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	for _, store := range topology.Declared() {
		if store.Name() != "KV_"+topology.PrivateProjectsBucket {
			continue
		}
		stream := store.Config()
		stream.Replicas = 1
		if _, err := js.AddStream(&stream); err != nil {
			t.Fatalf("make %s: %v", store.Name(), err)
		}
		return
	}
	t.Fatalf("the topology declares no %s", topology.PrivateProjectsBucket)
}

func (s *convertedFeeds) project(o convertedOptions, shares *convertedProject) *convertedProject {
	t := s.t
	t.Helper()
	name := "P" + randomSuffix(t)[:9]
	rig := newProjectRigOn(t, s.board, s.natsURL, name, "acme/widgets", 3)
	if shares != nil {
		rig.cfg.PostgresDSN = shares.rig.cfg.PostgresDSN
		raw, err := pgxpool.New(t.Context(), rig.cfg.PostgresDSN)
		if err != nil {
			t.Fatalf("open the shared database: %v", err)
		}
		rig.pool = testpg.ForProject(raw).(*store.Pool)
		t.Cleanup(rig.pool.Close)
	}
	p := &convertedProject{s: s, name: name, rig: rig, fake: fake.NewRuntime(), options: o, controllerPod: "pod-controller-" + strings.ToLower(name)}
	rig.cfg.EnvoyURL = s.listener.url
	rig.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	rig.cfg.ACPRoles = []claim.Role{claim.RoleController}
	rig.cfg.WorkerBackends = map[claim.Role]runtime.Backend{claim.RoleController: runtime.BackendClaude}
	rig.cfg.ToolCallLimit, rig.cfg.WaitCallLimit, rig.cfg.ModelCallLimit = convertedToolLimit, time.Hour, time.Hour
	for _, configure := range o.configures {
		configure(name, &rig.cfg)
	}
	rig.bootRuntime = p.fake
	environ := tmuxBootEnviron(rig.cfg.StateDir, claudeCodeInstalled(t)...)
	rig.tune = func(ov *overrides) {
		inner, err := composeConvertedRuntime(name, agentProgramRuntime{Runtime: p.fake}, o.wraps)
		ov.runtime = fakeRuntime(inner, &built{}).runtime
		if err != nil {
			ov.runtime = func(context.Context, *stream.Listener, string, appauth.Source, appauth.RoleApps,
				func(context.Context, string) (ghrepo.Repository, string, error), *store.Store, func() []ghrepo.Repository, func() bool) (runtime.Runtime, error) {
				return nil, err
			}
		}
		ov.environ = environ
		ov.bootAgentRuns = func(runs *taskwayRuns) {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.runs = runs
		}
		for _, tune := range o.tunes {
			tune(name, ov)
		}
	}
	p.boot()
	project, err := claim.ProjectToken(name)
	if err != nil {
		t.Fatal(err)
	}
	p.controllerToken = claim.ControllerToken(project)
	p.controllerLaunch = controllerLaunched(t, p.fake, p.controllerToken)
	return p
}

func (p *convertedProject) boot() {
	t := p.s.t
	t.Helper()
	p.rig.boot()
	testwait.Eventually(t, "the daemon of "+p.name+" to hold its agent runs", func() bool { return p.live() != nil })
}

func (p *convertedProject) live() *taskwayRuns {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.unreachable {
		return nil
	}
	return p.runs
}

func (p *convertedProject) offline(away bool) {
	p.mu.Lock()
	p.unreachable = away
	launchers := slices.Clone(p.launchers)
	p.mu.Unlock()
	if !away {
		for _, l := range launchers {
			l.reconnect()
		}
	}
}

func (p *convertedProject) stop() {
	t := p.s.t
	t.Helper()
	p.mu.Lock()
	p.runs = nil
	p.mu.Unlock()
	p.rig.d.stop()
	rebindHeldPorts(t, &p.rig.cfg)
}

func (p *convertedProject) restart(t *testing.T) {
	t.Helper()
	p.stop()
	p.start(t)
}

func (p *convertedProject) start(t *testing.T) {
	t.Helper()
	p.boot()
	p.mu.Lock()
	launchers := slices.Clone(p.launchers)
	p.mu.Unlock()
	for _, l := range launchers {
		l.reconnect()
	}
	if p.controllerRun == nil {
		p.retell()
	}
}

func (p *convertedProject) launchController() {
	t := p.s.t
	t.Helper()
	if err := p.live().Ordered(t.Context(), p.controllerToken, p.controllerPod, p.controllerLaunch.Generation, ""); err != nil {
		t.Fatal(err)
	}
	p.controllerRun = p.launcher(p.controllerToken, "controller", "", p.controllerPod)
	conversation := p.controllerRun.start(p.controllerLaunch.Generation, "")
	p.controller = p.s.session(conversation, string(p.controllerToken), p.controllerRun.forward)
	p.controllerRun.tellDaemon()
	p.awaitStarted()
}

func (p *convertedProject) tellController() {
	t := p.s.t
	t.Helper()
	conversation := "ses-controller-" + strings.ToLower(p.name)
	p.controller = p.s.session(conversation, string(p.controllerToken), nil)
	p.retell()
	p.awaitStarted()
}

func (p *convertedProject) retell() {
	t := p.s.t
	t.Helper()
	runs := p.live()
	if err := runs.Ordered(t.Context(), p.controllerToken, p.controllerPod, p.controllerLaunch.Generation, p.controller.session); err != nil {
		t.Fatal(err)
	}
	runs.AgentStateTold(p.controllerToken, p.controllerPod, 1, shimwire.LauncherChild{Generation: p.controllerLaunch.Generation, PID: 42,
		Agent: &shimwire.LauncherAgent{Session: p.controller.session, Conversation: p.controller.session}})
}

func (p *convertedProject) awaitStarted() {
	t := p.s.t
	t.Helper()
	testwait.Eventually(t, "the controller of "+p.name+" to be given its start message", func() bool {
		return slices.ContainsFunc(p.controller.frames(), func(frame idleRigEnvelope) bool {
			return strings.Contains(frame.text(), ControllerStartMessage)
		})
	})
	var publication struct{ Revision *int64 }
	testwait.Eventually(t, "the daemon of "+p.name+" to publish its controller to Dispatch", func() bool {
		dispatchCallAs(t, p.s.board.base, http.MethodGet, "/api/v2/projects/"+p.name+"/controller", nil, &publication, asPerson)
		return publication.Revision != nil && *publication.Revision > 0
	})
}

func (p *convertedProject) admitTeam(title string) (string, *convertedSession) {
	t := p.s.t
	t.Helper()
	issue := p.rig.create(asSession, title, map[string]any{"labels": []string{"legion"}})
	p.rig.admit(issue.Key)
	return issue.Key, p.s.session(p.rig.architects[issue.Key].session, string(p.rig.architectToken(issue.Key)), nil)
}

type convertedSession struct {
	t        *testing.T
	listener *idleRigListener
	session  string
	role     string
	epoch    string
	client   *http.Client
	forward  func(idleRigEnvelope)

	mu       sync.Mutex
	bus      *nats.Conn
	recorded map[uint64]bool
	got      []idleRigEnvelope
	stop     chan struct{}
	beating  sync.WaitGroup
}

func (s *convertedFeeds) session(session, role string, forward func(idleRigEnvelope)) *convertedSession {
	t := s.t
	t.Helper()
	c := &convertedSession{t: t, listener: s.listener, session: session, role: role, forward: forward, recorded: map[uint64]bool{},
		client: &http.Client{Timeout: 10 * time.Second}, epoch: fmt.Sprintf("converted-%s-%d", session, time.Now().UnixNano())}
	bus, err := nats.Connect(s.natsURL, nats.Name("converted-"+session), nats.MaxReconnects(-1))
	if err != nil {
		t.Fatalf("connect the session %s to NATS: %v", session, err)
	}
	c.bus = bus
	if _, err := bus.Subscribe(idleRigDeliverSubjectPrefix+session, c.relayed); err != nil {
		t.Fatalf("subscribe the session %s to its relay subject: %v", session, err)
	}
	if err := bus.Flush(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.end)
	if err := c.register(); err != nil {
		t.Fatalf("register the session %s with the listener: %v", session, err)
	}
	if err := c.post("/v1/roles/set", map[string]any{"role": role, "session_id": session}); err != nil {
		t.Fatalf("claim the role %s for %s: %v", role, session, err)
	}
	c.stop = make(chan struct{})
	stop := c.stop
	c.beating.Go(func() {
		ticker := time.NewTicker(idleRigControllerHeartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if err := c.register(); err != nil {
					fmt.Fprintf(os.Stderr, "converted session %s: heartbeat: %v\n", session, err)
				}
			}
		}
	})
	return c
}

func (c *convertedSession) register() error {
	var answer struct {
		Delivery *struct {
			Mode string `json:"mode"`
		} `json:"delivery"`
	}
	if err := c.postAnswer("/v1/interests/subscribe", map[string]any{
		"session_id": c.session, "dir": "/legion/" + c.role, "topics": []string{},
		"host": "127.0.0.1", "title": c.role, "self_subscribed": true,
		"capabilities": []string{"prompt_async"}, "plugin": "converted-feeds", "plugin_version": "0",
		"delivery": map[string]any{"consumer": true, "epoch": c.epoch},
	}, &answer); err != nil {
		return err
	}
	if answer.Delivery == nil || answer.Delivery.Mode != idleRigDeliveryConsumer {
		return fmt.Errorf("the listener registered %s on delivery %+v, want its own consumer's", c.session, answer.Delivery)
	}
	return nil
}

func (c *convertedSession) post(path string, body any) error { return c.postAnswer(path, body, nil) }

func (c *convertedSession) postAnswer(path string, body, answer any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	response, err := c.client.Post(c.listener.url+path, "application/json", bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	defer response.Body.Close()
	read, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return err
	}
	if response.StatusCode/100 != 2 {
		return fmt.Errorf("POST %s = %d %s", path, response.StatusCode, read)
	}
	if answer == nil {
		return nil
	}
	return json.Unmarshal(read, answer)
}

func (c *convertedSession) end() {
	c.mu.Lock()
	stop, bus := c.stop, c.bus
	c.stop, c.bus = nil, nil
	c.mu.Unlock()
	if stop != nil {
		close(stop)
	}
	c.beating.Wait()
	if bus != nil {
		bus.Close()
	}
}

func (c *convertedSession) relayed(msg *nats.Msg) {
	if msg.Header.Get(idleRigProbeHeader) == "1" {
		if msg.Reply != "" {
			c.reply(msg, idleRigRelayDone)
		}
		return
	}
	if msg.Reply == "" {
		return
	}
	var item idleRigEnvelope
	if err := json.Unmarshal(msg.Data, &item); err != nil {
		fmt.Fprintf(os.Stderr, "converted session %s: decode a frame: %v\n", c.session, err)
		return
	}
	sequence, err := strconv.ParseUint(msg.Header.Get(idleRigStreamSeqHeader), 10, 64)
	if err != nil {
		fmt.Fprintf(os.Stderr, "converted session %s: a frame carries stream sequence %q: %v\n", c.session, msg.Header.Get(idleRigStreamSeqHeader), err)
		return
	}
	c.reply(msg, idleRigRelayReceived)
	c.mu.Lock()
	first := !c.recorded[sequence]
	if first {
		c.recorded[sequence] = true
		c.got = append(c.got, item)
	}
	c.mu.Unlock()
	if first && c.forward != nil {
		c.forward(item)
	}
	c.reply(msg, idleRigRelayDone)
}

func (c *convertedSession) reply(msg *nats.Msg, word string) {
	c.mu.Lock()
	bus := c.bus
	c.mu.Unlock()
	if bus == nil {
		return
	}
	if err := bus.Publish(msg.Reply, []byte(word)); err == nil {
		_ = bus.Flush()
	}
}

func (c *convertedSession) frames() []idleRigEnvelope {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.got)
}

func (c *convertedSession) eventsOf(summary string) []string {
	var events []string
	for _, frame := range c.frames() {
		if frame.PayloadSummary == summary {
			events = append(events, frame.EventID)
		}
	}
	return events
}

func (c *convertedSession) summaries() string {
	var all []string
	for _, frame := range c.frames() {
		all = append(all, fmt.Sprintf("%s (%s)", frame.PayloadSummary, frame.EventID))
	}
	return strings.Join(all, "; ")
}

func (c *convertedSession) feeds() []receivedControllerFeed {
	var feeds []receivedControllerFeed
	for _, frame := range c.frames() {
		var event struct {
			Type    string
			Payload receivedControllerFeed
		}
		if json.Unmarshal([]byte(frame.Payload), &event) == nil && event.Type == "controller.feed" {
			feeds = append(feeds, event.Payload)
		}
	}
	return feeds
}

var errConvertedDaemonAway = errors.New("the daemon of the project cannot be reached")

type convertedLauncher struct {
	p        *convertedProject
	t        *testing.T
	token    claim.Token
	roleType string
	issue    string
	pod      string
	dir      string
	agent    *agentruntest.Agent

	mu         sync.Mutex
	tells      bool
	generation uint64
	settings   agentrun.Settings
	play       func(*agentruntest.Turn) agentruntest.Outcome
	atOpen     func(*agentruntest.Turn) agentruntest.Outcome
	states     []agentrun.State
	delivered  []journal.End
	refused    int
	opened     chan string
	cancel     context.CancelFunc
	over       chan error
	answers    []string
}

func (p *convertedProject) launcher(token claim.Token, roleType, issue, pod string) *convertedLauncher {
	t := p.s.t
	t.Helper()
	dir := testtmp.Dir(t, "agent.sock")
	for _, name := range []string{"config", "work"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "role.md"), []byte("You are the "+roleType+"."), 0o600); err != nil {
		t.Fatal(err)
	}
	l := &convertedLauncher{p: p, t: t, token: token, roleType: roleType, issue: issue, pod: pod, dir: dir,
		agent: &agentruntest.Agent{ConfigDir: filepath.Join(dir, "config")}}
	l.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		l.mu.Lock()
		play := l.play
		l.mu.Unlock()
		if play == nil {
			return turn.Reply("Done.")
		}
		return play(turn)
	}
	p.mu.Lock()
	p.launchers = append(p.launchers, l)
	p.mu.Unlock()
	t.Cleanup(l.end)
	return l
}

func (l *convertedLauncher) plays(play func(*agentruntest.Turn) agentruntest.Outcome) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.play = play
}

func (l *convertedLauncher) worksAtOpen(work func(*agentruntest.Turn) agentruntest.Outcome) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.atOpen = work
}

func (l *convertedLauncher) start(generation uint64, conversation string) string {
	t := l.t
	t.Helper()
	settings := agentrun.Settings{
		Agent: agentrun.Agent{Issue: l.issue, Role: string(l.token)}, Run: shimwire.GenerationDir(generation), Conversation: conversation,
		Directory: filepath.Join(l.dir, "work"), Environment: []string{"PATH=/usr/bin"},
		SkillInstaller: "/opt/legion/bin/activate-role", RoleType: l.roleType, NewTries: 3,
		Socket: filepath.Join(l.dir, "agent.sock"), Clients: filepath.Join(l.dir, "acp.sock"),
		Journal: filepath.Join(l.dir, "journal"), Saved: filepath.Join(l.dir, "saved"),
		LoginMade: time.Now().Truncate(time.Millisecond), Log: quietLogger(),
	}
	if runs := l.p.live(); runs != nil {
		limits := runs.CallLimits()
		settings.Limits = agentrun.CallLimits{Tool: time.Duration(limits.ToolSeconds) * time.Second,
			Wait: time.Duration(limits.WaitSeconds) * time.Second, Model: time.Duration(limits.ModelSeconds) * time.Second}
	} else {
		t.Fatalf("start the %s of %s: its daemon is down, so it has no call limits", l.roleType, l.p.name)
	}
	program, err := claudecode.Prepare(claudecode.Settings{
		Adapter: []string{"claude-agent-acp"}, Claude: "/usr/bin/claude", Directory: settings.Directory,
		Environment: settings.Environment, ConfigDir: filepath.Join(l.dir, "config"), Temporary: l.dir,
		Socket: settings.Socket, RoleText: filepath.Join(l.dir, "role.md"),
	})
	if err != nil {
		t.Fatal(err)
	}
	var run agentrun.Program = program
	l.mu.Lock()
	if work := l.atOpen; work != nil {
		l.atOpen = nil
		run = convertedWorksAtOnce{Program: program, work: func(began func()) {
			l.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome {
				began()
				return work(turn)
			})
		}}
	}
	ctx, cancel := context.WithCancel(context.Background())
	opened, over := make(chan string, 1), make(chan error, 1)
	l.generation, l.settings, l.opened, l.cancel, l.over = generation, settings, opened, cancel, over
	l.mu.Unlock()
	link := &convertedLink{l: l, generation: generation}
	go func() {
		over <- agentrun.Run(ctx, settings, run, &convertedHost{agent: l.agent}, link, convertedNoDispatch{})
	}()
	select {
	case got := <-opened:
		return got
	case err := <-over:
		t.Fatalf("the %s of %s ended before it opened a conversation: %v", l.roleType, l.p.name, err)
	case <-time.After(testwait.DefaultSpan):
		t.Fatalf("the %s of %s opened no conversation within %s", l.roleType, l.p.name, testwait.DefaultSpan)
	}
	return ""
}

func (l *convertedLauncher) tellDaemon() {
	l.mu.Lock()
	l.tells = true
	l.mu.Unlock()
	l.reconnect()
}

func (l *convertedLauncher) reconnect() {
	l.mu.Lock()
	tells, generation, conversation := l.tells, l.generation, l.conversationLocked()
	var last agentrun.State
	if len(l.states) > 0 {
		last = l.states[len(l.states)-1]
	}
	l.mu.Unlock()
	runs := l.p.live()
	if !tells || runs == nil {
		return
	}
	if err := runs.Ordered(l.t.Context(), l.token, l.pod, generation, conversation); err != nil {
		l.t.Errorf("order the run of %s again: %v", l.token, err)
		return
	}
	if last.Conversation != "" {
		runs.AgentStateTold(l.token, l.pod, 1, convertedChild(generation, last))
	}
}

func (l *convertedLauncher) conversationLocked() string {
	for i := len(l.states) - 1; i >= 0; i-- {
		if l.states[i].Conversation != "" {
			return l.states[i].Conversation
		}
	}
	return ""
}

func (l *convertedLauncher) conversation() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.conversationLocked()
}

func (l *convertedLauncher) running() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.states) == 0 {
		return ""
	}
	return l.states[len(l.states)-1].Turn
}

func (l *convertedLauncher) ended() []journal.End {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.delivered)
}

func (l *convertedLauncher) end() {
	l.mu.Lock()
	cancel, over := l.cancel, l.over
	l.cancel = nil
	l.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	select {
	case <-over:
	case <-time.After(time.Minute):
		l.t.Errorf("the %s of %s did not end within a minute of its stop", l.roleType, l.p.name)
	}
}

func (l *convertedLauncher) awaitOver(within time.Duration) error {
	l.t.Helper()
	l.mu.Lock()
	over := l.over
	l.mu.Unlock()
	select {
	case err := <-over:
		l.mu.Lock()
		l.cancel = nil
		l.mu.Unlock()
		return err
	case <-time.After(within):
		l.t.Fatalf("the launcher of the %s of %s still runs %s later", l.roleType, l.p.name, within)
		return nil
	}
}

func (l *convertedLauncher) forward(frame idleRigEnvelope) {
	conversation := l.conversation()
	go l.send(launcherwire.TurnRequest{ID: uuid.NewString(), Conversation: conversation, Message: frame.EventID,
		Blocks: []acp.ContentBlock{acp.TextBlock(frame.text())}})
}

func (l *convertedLauncher) turn(message, text string) <-chan []byte {
	return l.send(launcherwire.TurnRequest{ID: uuid.NewString(), Conversation: l.conversation(), Message: message,
		Blocks: []acp.ContentBlock{acp.TextBlock(text)}})
}

func (l *convertedLauncher) stopTurn(conversation, turn string) <-chan []byte {
	return l.send(launcherwire.StopRequest{ID: uuid.NewString(), Conversation: conversation, Turn: turn})
}

func (l *convertedLauncher) send(request launcherwire.Request) <-chan []byte {
	answers := make(chan []byte, 16)
	l.mu.Lock()
	socket := l.settings.Socket
	l.mu.Unlock()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		close(answers)
		return answers
	}
	line, err := json.Marshal(request)
	if err != nil {
		l.t.Errorf("encode %T: %v", request, err)
		close(answers)
		return answers
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		_ = conn.Close()
		close(answers)
		return answers
	}
	go func() {
		defer close(answers)
		defer conn.Close()
		lines := bufio.NewScanner(conn)
		for lines.Scan() {
			answer := slices.Clone(lines.Bytes())
			l.mu.Lock()
			l.answers = append(l.answers, string(answer))
			l.mu.Unlock()
			answers <- answer
		}
	}()
	return answers
}

func (l *convertedLauncher) journal() *journal.Journal {
	t := l.t
	t.Helper()
	const file = "state.json"
	dir := t.TempDir()
	state, err := os.ReadFile(filepath.Join(l.dir, "journal", file))
	if err != nil {
		t.Fatalf("read the journal of the %s of %s: %v", l.roleType, l.p.name, err)
	}
	if err := os.WriteFile(filepath.Join(dir, file), state, 0o600); err != nil {
		t.Fatal(err)
	}
	kept, err := journal.Open(dir, time.Now)
	if err != nil {
		t.Fatalf("open a copy of the journal of the %s of %s: %v", l.roleType, l.p.name, err)
	}
	t.Cleanup(func() { _ = kept.Close() })
	return kept
}

func (l *convertedLauncher) prompts() []string { return l.agent.Prompts() }

type convertedLink struct {
	l          *convertedLauncher
	generation uint64
}

func (d *convertedLink) TurnEnded(ctx context.Context, end journal.End) error {
	l := d.l
	runs := l.p.live()
	if runs == nil {
		l.mu.Lock()
		l.refused++
		l.mu.Unlock()
		return errConvertedDaemonAway
	}
	frame, err := convertedTurnEnded(end)
	if err != nil {
		return err
	}
	if err := runs.TurnEnded(ctx, l.token, l.pod, frame); err != nil {
		return err
	}
	l.mu.Lock()
	l.delivered = append(l.delivered, end)
	l.mu.Unlock()
	return nil
}

func (d *convertedLink) Opened(agentrun.Orders) {}

func (d *convertedLink) Changed(state agentrun.State) {
	l := d.l
	l.mu.Lock()
	l.states = append(l.states, state)
	tells, opened := l.tells, l.opened
	l.mu.Unlock()
	if state.Conversation != "" {
		select {
		case opened <- state.Conversation:
		default:
		}
	}
	if runs := l.p.live(); tells && runs != nil {
		runs.AgentStateTold(l.token, l.pod, 1, convertedChild(d.generation, state))
	}
}

func convertedChild(generation uint64, state agentrun.State) shimwire.LauncherChild {
	child := shimwire.LauncherChild{Generation: generation, PID: 42}
	if state.Conversation != "" {
		child.Agent = &shimwire.LauncherAgent{Session: state.Conversation, Conversation: state.Conversation, Turn: state.Turn,
			EndsUnsent: state.EndsUnsent, Compacting: state.Compacting, Unasked: state.Unasked}
	}
	return child
}

func convertedTurnEnded(end journal.End) (shimwire.LauncherTurnEnded, error) {
	generation, err := strconv.ParseUint(strings.TrimPrefix(end.Run, "g"), 10, 64)
	if err != nil || shimwire.GenerationDir(generation) != end.Run {
		return shimwire.LauncherTurnEnded{}, fmt.Errorf("the run %q of turn %s is no generation", end.Run, end.Turn)
	}
	line := shimwire.LauncherTurnEnd{
		Turn: end.Turn, Number: end.Number, Reason: end.Reason, At: end.At,
		Saved: end.Saved, Model: end.Model, CostUSD: end.CostUSD, Compaction: end.Compaction, Unasked: !end.Work(),
	}
	if call := end.Overdue; call != nil {
		line.Overdue = &shimwire.LauncherOverdueCall{Name: call.Name, Since: call.Since, LimitSeconds: int(call.Limit / time.Second)}
	}
	return shimwire.LauncherTurnEnded{ID: uuid.NewString(), Generation: generation, Session: end.Conversation, End: line}, nil
}

type convertedNoDispatch struct{}

func (convertedNoDispatch) Send(context.Context, string, launcherwire.SavedRequest) (int, string, error) {
	return 0, "", errors.New("these agents save no reports")
}

type convertedWorksAtOnce struct {
	agentrun.Program
	work func(began func())
}

func (p convertedWorksAtOnce) Open(ctx context.Context, conn *acpclient.Conn, conversation string) (*acpclient.Session, error) {
	session, err := p.Program.Open(ctx, conn, conversation)
	if err != nil {
		return session, err
	}
	began := make(chan struct{})
	var once sync.Once
	go p.work(func() { once.Do(func() { close(began) }) })
	select {
	case <-began:
		time.Sleep(200 * time.Millisecond)
	case <-time.After(5 * time.Second):
	case <-ctx.Done():
	}
	return session, nil
}

type convertedHost struct{ agent *agentruntest.Agent }

func (h *convertedHost) Start(context.Context, agentrun.Command) (agentrun.Process, error) {
	client, agent := net.Pipe()
	exited, killed := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(exited)
		_ = h.agent.Serve(agent)
		_ = agent.Close()
	}()
	return &convertedProcess{Conn: client, agent: agent, exited: exited, killed: killed}, nil
}

func (h *convertedHost) Run(context.Context, agentrun.Command) error { return nil }

type convertedProcess struct {
	net.Conn
	agent  net.Conn
	exited chan struct{}
	killed chan struct{}
	once   sync.Once
}

func (p *convertedProcess) Wait() error {
	select {
	case <-p.exited:
	case <-p.killed:
	}
	return errors.New("signal: killed")
}

func (p *convertedProcess) End(context.Context) error {
	p.once.Do(func() {
		_ = p.agent.Close()
		close(p.killed)
	})
	return nil
}
