package stagefault_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/stagefault"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	project = "legion"
	issue   = "STAGE-41"
	taskA   = "t-wait"
	taskB   = "t-drop"
	taskC   = "t-old"
)

func writeFaults(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func faultsFile(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "faults.json")
	writeFaults(t, path, text)
	return path
}

type logged struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logged) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logged) lines(msg string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.buf.String(), `"msg":"`+msg+`"`)
}

func (l *logged) logger() *slog.Logger { return slog.New(slog.NewJSONHandler(l, nil)) }

type agents struct {
	t      *testing.T
	mu     sync.Mutex
	claims map[claim.Token]supervise.Claim
	conns  *fake.Conns
	fakes  map[claim.Token]*fake.Conn
}

func newAgents(t *testing.T) *agents {
	t.Helper()
	a := &agents{t: t, claims: map[claim.Token]supervise.Claim{}, conns: fake.NewConns(), fakes: map[claim.Token]*fake.Conn{}}
	for i, task := range []string{taskA, taskB, taskC} {
		token := implementerToken(t, i)
		a.claims[token] = supervise.Claim{Token: token, Project: project, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
			SessionAgent: stepAgent(task)}
		conn := fake.NewConn()
		a.conns.Register(token, conn)
		a.fakes[token] = conn
	}
	return a
}

func implementerToken(t *testing.T, place int) claim.Token {
	t.Helper()
	agent := claim.Agent(claim.RoleImplementer)
	if place > 0 {
		agent = claim.Agent(string(claim.RoleImplementer) + "-" + strconv.Itoa(place+1))
	}
	token, err := claim.AgentToken(project, issue, agent)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func stepAgent(task string) plan.AgentID { return plan.Agent{Task: task, Place: 1}.ID() }

func (a *agents) lookup(token claim.Token) (supervise.Claim, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	c, ok := a.claims[token]
	return c, ok
}

func (a *agents) pending(place int, id, task string) claim.Token {
	a.mu.Lock()
	defer a.mu.Unlock()
	token := implementerToken(a.t, place)
	c := a.claims[token]
	c.Pending = &supervise.Delivery{ID: id, Task: "the task of " + task, PlanTask: task}
	a.claims[token] = c
	return token
}

func (a *agents) send(conns runtime.Conns, place int) error {
	a.t.Helper()
	token := implementerToken(a.t, place)
	c, _ := a.lookup(token)
	conn, ok := conns.Conn(token)
	if !ok {
		a.t.Fatalf("no connection for %s", token)
	}
	return conn.Prompt(context.Background(), runtime.NewSend(c.Pending.ID), c.Pending.Task)
}

func (a *agents) prompted(place int) []string {
	var ids []string
	for _, p := range a.fakes[implementerToken(a.t, place)].Prompts() {
		if p.Message != stagefault.WithheldPrompt {
			ids = append(ids, p.DeliveryID)
		}
	}
	return ids
}

func (a *agents) withheld(place int) []string {
	var ids []string
	for _, p := range a.fakes[implementerToken(a.t, place)].Prompts() {
		if p.Message == stagefault.WithheldPrompt {
			ids = append(ids, p.DeliveryID)
		}
	}
	return ids
}

const dropBandC = `{"drop_first_task": [{"issue": "STAGE-41", "plan_task": "t-drop"}, {"issue": "STAGE-41", "plan_task": "t-old"}]}`

type roleStepCall struct {
	ctx                       context.Context
	enrollment, step, session string
	active                    bool
}

type roleStepPeer struct {
	runtime.Conn
	supports bool
	calls    []roleStepCall
	err      error
}

func (p *roleStepPeer) SupportsGitHubRoleStep() bool { return p.supports }

func (p *roleStepPeer) GitHubSessionStep(ctx context.Context, enrollment, step, session string, active bool) error {
	p.calls = append(p.calls, roleStepCall{ctx, enrollment, step, session, active})
	return p.err
}

func TestFaultConnectionForwardsGitHubRoleStep(t *testing.T) {
	t.Parallel()
	a := newAgents(t)
	token := a.pending(1, "outbox:11", taskB)
	refused := errors.New("the worker refused to stop the GitHub session")
	inner := &roleStepPeer{Conn: a.fakes[token], supports: true}
	a.conns.Register(token, inner)
	log := &logged{}
	conns := stagefault.New(faultsFile(t, dropBandC), log.logger()).Conns(a.conns, a.lookup)
	conn, ok := conns.Conn(token)
	if !ok {
		t.Fatal("no wrapped connection")
	}
	if !conn.SupportsGitHubRoleStep() {
		t.Fatal("the wrapped connection lost the worker's GitHub role-step capability")
	}
	ctx := t.Context()
	if err := conn.GitHubSessionStep(ctx, "enrollment-1", "step-1", "session-1", true); err != nil {
		t.Fatal(err)
	}
	inner.err = refused
	if err := conn.GitHubSessionStep(ctx, "enrollment-1", "step-1", "", false); !errors.Is(err, refused) {
		t.Fatalf("stopping the role step returned %v, want the worker's refusal", err)
	}
	want := []roleStepCall{
		{ctx, "enrollment-1", "step-1", "session-1", true},
		{ctx, "enrollment-1", "step-1", "", false},
	}
	if !slices.Equal(inner.calls, want) {
		t.Fatalf("the worker got role steps %+v, want %+v", inner.calls, want)
	}
	if err := conn.Prompt(ctx, runtime.NewSend("outbox:11"), "the task"); err != nil {
		t.Fatal(err)
	}
	if got := a.withheld(1); !slices.Equal(got, []string{"outbox:11"}) {
		t.Fatalf("withheld deliveries = %v, want outbox:11", got)
	}
	inner.supports = false
	if conn.SupportsGitHubRoleStep() {
		t.Error("the wrapped connection advertised GitHub role steps after the worker reported no support")
	}
	legacy, ok := conns.Conn(implementerToken(t, 0))
	if !ok {
		t.Fatal("no legacy connection")
	}
	if legacy.SupportsGitHubRoleStep() {
		t.Error("the wrapper advertised GitHub role steps for a legacy connection")
	}
}

type launchedWorker struct {
	runtime.Conn
	generation uint64
}

func (c launchedWorker) Generation() uint64 { return c.generation }

func TestFaultWrappedConnectionKeepsItsWorkerGeneration(t *testing.T) {
	t.Parallel()
	agents := newAgents(t)
	token := implementerToken(t, 0)
	agents.conns.Register(token, launchedWorker{Conn: fake.NewConn(), generation: 7})
	conns := stagefault.New(faultsFile(t, dropBandC), (&logged{}).logger()).Conns(agents.conns, agents.lookup)
	wrapped, found := conns.Conn(token)
	worker, authenticated := wrapped.(interface{ Generation() uint64 })
	if !found || !authenticated || worker.Generation() != 7 {
		t.Fatalf("fault-wrapped connection %T lost the worker's generation 7", wrapped)
	}
	plain, found := conns.Conn(implementerToken(t, 1))
	if _, authenticated := plain.(interface{ Generation() uint64 }); !found || authenticated {
		t.Fatalf("fault-wrapped connection %T acquired a generation it did not have", plain)
	}
}

func TestTwoTargetsEachLoseTheirOwnFirstTaskAlone(t *testing.T) {
	t.Parallel()
	log := &logged{}
	seam := stagefault.New(faultsFile(t, dropBandC), log.logger())
	a := newAgents(t)
	conns := seam.Conns(a.conns, a.lookup)

	a.pending(1, "outbox:11", taskB)
	if err := a.send(conns, 1); err != nil {
		t.Fatalf("B's first task: %v, want it sent with its text withheld", err)
	}
	if err := a.send(conns, 1); err != nil {
		t.Fatalf("B's first task sent again: %v, want it sent with its text withheld", err)
	}
	a.pending(1, "outbox:12", taskB)
	if err := a.send(conns, 1); err != nil {
		t.Fatalf("B's second task: %v", err)
	}
	a.pending(2, "outbox:21", taskC)
	if err := a.send(conns, 2); err != nil {
		t.Fatalf("C's first task: %v, want it sent with its text withheld", err)
	}
	a.pending(0, "outbox:1", taskA)
	if err := a.send(conns, 0); err != nil {
		t.Fatalf("A's first task: %v", err)
	}

	if got := a.prompted(1); !slices.Equal(got, []string{"outbox:12"}) {
		t.Errorf("B received the text of %v, want only its second task's: its first withheld at both sends", got)
	}
	if got := a.withheld(1); !slices.Equal(got, []string{"outbox:11", "outbox:11"}) {
		t.Errorf("B received %v with the text withheld, want its first task at both sends", got)
	}
	if got := a.prompted(2); len(got) != 0 {
		t.Errorf("C received the text of %v, want none: B's drop spends nothing of C's", got)
	}
	if got := a.withheld(2); !slices.Equal(got, []string{"outbox:21"}) {
		t.Errorf("C received %v with the text withheld, want its first task", got)
	}
	if got := a.prompted(0); !slices.Equal(got, []string{"outbox:1"}) || len(a.withheld(0)) != 0 {
		t.Errorf("A received the text of %v and %v withheld, want its task as sent: no fault names t-wait", got, a.withheld(0))
	}
	if got := log.lines(stagefault.DroppedLine); got != 3 {
		t.Errorf("%d lines %q, want one per send withheld (B twice, C once)", got, stagefault.DroppedLine)
	}
}

func TestAFaultNamingAnotherTargetDropsNoPrompt(t *testing.T) {
	t.Parallel()
	seam := stagefault.New(faultsFile(t, `{"drop_first_task": [{"issue": "STAGE-41", "plan_task": "t-other"},
		{"issue": "STAGE-42", "plan_task": "t-drop"}]}`), (&logged{}).logger())
	a := newAgents(t)
	conns := seam.Conns(a.conns, a.lookup)
	a.pending(1, "outbox:11", taskB)
	a.pending(2, "outbox:21", taskC)
	for _, place := range []int{1, 2} {
		if err := a.send(conns, place); err != nil {
			t.Fatalf("the send to %d: %v", place, err)
		}
	}
	if got := a.prompted(1); !slices.Equal(got, []string{"outbox:11"}) || len(a.withheld(1)) != 0 {
		t.Errorf("B received the text of %v and %v withheld, want its first task as sent", got, a.withheld(1))
	}
	if got := a.prompted(2); !slices.Equal(got, []string{"outbox:21"}) || len(a.withheld(2)) != 0 {
		t.Errorf("C received the text of %v and %v withheld, want its first task as sent", got, a.withheld(2))
	}
}

func TestTheSeamReadsTheFileAtEachDecision(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "faults.json")
	seam := stagefault.New(path, (&logged{}).logger())
	a := newAgents(t)
	conns := seam.Conns(a.conns, a.lookup)

	a.pending(1, "outbox:11", taskB)
	if err := a.send(conns, 1); err != nil {
		t.Fatal(err)
	}
	writeFaults(t, path, dropBandC)
	a.pending(2, "outbox:21", taskC)
	if err := a.send(conns, 2); err != nil {
		t.Fatal(err)
	}
	if got := a.prompted(1); !slices.Equal(got, []string{"outbox:11"}) {
		t.Errorf("B received the text of %v before the file existed, want its task", got)
	}
	if got := a.prompted(2); len(got) != 0 || !slices.Equal(a.withheld(2), []string{"outbox:21"}) {
		t.Errorf("C received the text of %v and %v withheld after the file was written, want its task withheld", got, a.withheld(2))
	}
}

const pinC = `{"plugin_pins": [{"issue": "STAGE-41", "plan_task": "t-old", "pi_legion": "27.31.0", "pi_envoy": "19.4.0", "contract": 230,
	"omp_profile": "legion-older"}]}`

type listing struct{}

func (listing) SpawnSpec(_ context.Context, _ supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{Plugins: &runtime.PluginInstall{PiLegion: "28.0.0", PiEnvoy: "20.0.0", Contract: 231}}, nil
}

func TestThePinReplacesThePluginPairOfItsOwnClaimAlone(t *testing.T) {
	t.Parallel()
	log := &logged{}
	seam := stagefault.New(faultsFile(t, pinC), log.logger())
	a := newAgents(t)
	specs := seam.Specs(listing{})
	old, _ := a.lookup(implementerToken(t, 2))
	other, _ := a.lookup(implementerToken(t, 1))

	spec, err := specs.SpawnSpec(context.Background(), old)
	if err != nil {
		t.Fatal(err)
	}
	if want := (runtime.PluginInstall{PiLegion: "27.31.0", PiEnvoy: "19.4.0", Contract: 230}); spec.Plugins == nil || *spec.Plugins != want || !spec.InPlaceOfResume {
		t.Errorf("C's launch installs %+v (in place of a resume: %t), want %+v installed into its fresh agent", spec.Plugins, spec.InPlaceOfResume, want)
	}
	if got := spec.Env[stagefault.OMPProfileVariable]; got != "legion-older" {
		t.Errorf("C's pane runs under the OMP profile %q, want the pin's, legion-older", got)
	}
	spec, err = specs.SpawnSpec(context.Background(), other)
	if err != nil {
		t.Fatal(err)
	}
	if want := (runtime.PluginInstall{PiLegion: "28.0.0", PiEnvoy: "20.0.0", Contract: 231}); spec.Plugins == nil || *spec.Plugins != want || spec.InPlaceOfResume {
		t.Errorf("B's launch installs %+v (in place of a resume: %t), want the builder's own %+v", spec.Plugins, spec.InPlaceOfResume, want)
	}
	if got, set := spec.Env[stagefault.OMPProfileVariable]; set {
		t.Errorf("B's pane runs under the OMP profile %q, want the daemon's own", got)
	}
	if !seam.Pinned(old) || seam.Pinned(other) {
		t.Errorf("pinned: C %t, B %t, want C alone", seam.Pinned(old), seam.Pinned(other))
	}
	if got := log.lines(stagefault.PinnedLine); got != 1 {
		t.Errorf("%d lines %q, want one, for C's launch", got, stagefault.PinnedLine)
	}
}

func TestAPinNamingAKeyedAgentPinsThatAgentsLaunch(t *testing.T) {
	t.Parallel()
	log := &logged{}
	seam := stagefault.New(faultsFile(t, `{"plugin_pins": [{"issue": "`+issue+`", "agent": "key:n", "pi_legion": "noask2", "pi_envoy": "noask2", "contract": 398, "omp_profile": "noask2"}]}`),
		log.logger())
	a := newAgents(t)
	keyed, _ := a.lookup(implementerToken(t, 2))
	keyed.SessionAgent = "key:n"
	other, _ := a.lookup(implementerToken(t, 1))
	specs := seam.Specs(listing{})

	spec, err := specs.SpawnSpec(context.Background(), keyed)
	if err != nil {
		t.Fatal(err)
	}
	if got := spec.Env[stagefault.OMPProfileVariable]; got != "noask2" || spec.Plugins == nil || spec.Plugins.PiLegion != "noask2" {
		t.Errorf("the keyed agent's launch runs under %q installing %+v, want the pin's profile and pair", got, spec.Plugins)
	}
	spec, err = specs.SpawnSpec(context.Background(), other)
	if err != nil {
		t.Fatal(err)
	}
	if got, set := spec.Env[stagefault.OMPProfileVariable]; set {
		t.Errorf("another agent's launch runs under %q, want the daemon's own", got)
	}
	if !seam.Pinned(keyed) || seam.Pinned(other) {
		t.Errorf("pinned: the keyed agent %t, another %t, want the keyed agent alone", seam.Pinned(keyed), seam.Pinned(other))
	}
	byTask := stagefault.New(faultsFile(t, `{"plugin_pins": [{"issue": "`+issue+`", "plan_task": "n1", "pi_legion": "noask2", "pi_envoy": "noask2", "contract": 398}]}`),
		log.logger())
	if byTask.Pinned(keyed) {
		t.Errorf("a pin naming plan task n1 pinned a keyed claim with nothing pending, which names no plan task")
	}
}

func TestAFileThatIsNoFaultsIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, text, why string }{
		{"an unknown key", `{"drop_first_tasks": []}`, "drop_first_tasks"},
		{"a target with no plan task", `{"drop_first_task": [{"issue": "STAGE-41"}]}`, "plan_task"},
		{"a pin with no pi-envoy", `{"plugin_pins": [{"issue": "STAGE-41", "plan_task": "t-old", "pi_legion": "27.31.0", "contract": 230}]}`, "pi_envoy"},
		{"a pin with no contract", `{"plugin_pins": [{"issue": "STAGE-41", "plan_task": "t-old", "pi_legion": "27.31.0", "pi_envoy": "19.4.0"}]}`, "contract"},
		{"a pin naming no claim", `{"plugin_pins": [{"issue": "STAGE-41", "pi_legion": "27.31.0", "pi_envoy": "19.4.0", "contract": 230}]}`, "exactly one of plan_task and agent"},
		{"a pin naming a plan task and an agent", `{"plugin_pins": [{"issue": "STAGE-41", "plan_task": "t-old", "agent": "key:n", "pi_legion": "27.31.0", "pi_envoy": "19.4.0", "contract": 230}]}`,
			"exactly one of plan_task and agent"},
		{"two objects", dropBandC + dropBandC, "one JSON object"},
		{"a target in both lists", `{"drop_first_task": [{"issue": "STAGE-41", "plan_task": "t-next"}], "lose_task": [{"issue": "STAGE-41", "plan_task": "t-next"}]}`,
			"drop_first_task too"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := stagefault.Parse([]byte(tc.text)); err == nil || !strings.Contains(err.Error(), tc.why) {
				t.Errorf("Parse = %v, want a refusal naming %q", err, tc.why)
			}
		})
	}
	log := &logged{}
	seam := stagefault.New(faultsFile(t, `{"drop_first_task": [{"issue": "STAGE-41"}]}`), log.logger())
	a := newAgents(t)
	a.pending(1, "outbox:11", taskB)
	if err := a.send(seam.Conns(a.conns, a.lookup), 1); err != nil {
		t.Fatal(err)
	}
	if got := a.prompted(1); !slices.Equal(got, []string{"outbox:11"}) {
		t.Errorf("B received %v under a refused file, want its task", got)
	}
	if got := log.lines(stagefault.RefusedLine); got != 1 {
		t.Errorf("%d lines %q, want one", got, stagefault.RefusedLine)
	}
}

func TestEverySendOfALostTaskIsLostAndNothingElse(t *testing.T) {
	t.Parallel()
	log := &logged{}
	seam := stagefault.New(faultsFile(t, `{"lose_task": [{"issue": "STAGE-41", "plan_task": "t-next"}]}`), log.logger())
	a := newAgents(t)
	conns := seam.Conns(a.conns, a.lookup)
	a.pending(1, "outbox:11", taskB)
	if err := a.send(conns, 1); err != nil {
		t.Fatalf("B's first work: %v, want it sent", err)
	}
	a.pending(1, "outbox:12", "t-next")
	for _, send := range []string{"first", "again"} {
		if err := a.send(conns, 1); !errors.Is(err, stagefault.ErrLost) {
			t.Fatalf("B's next request, %s send: %v, want %v", send, err, stagefault.ErrLost)
		}
	}
	a.pending(1, "outbox:13", "t-next")
	if err := a.send(conns, 1); err != nil {
		t.Fatalf("B's later delivery of t-next: %v, want it sent", err)
	}
	if got := a.prompted(1); !slices.Equal(got, []string{"outbox:11", "outbox:13"}) || len(a.withheld(1)) != 0 {
		t.Errorf("B received %v and %v withheld, want outbox:11 and outbox:13 as sent and no prompt of the lost outbox:12", got, a.withheld(1))
	}
	if got := log.lines(stagefault.LostLine); got != 2 {
		t.Errorf("%d lines %q, want one per lost send (two)", got, stagefault.LostLine)
	}
	if got := log.lines(stagefault.DroppedLine); got != 0 {
		t.Errorf("%d lines %q, want none: lose_task withholds no text", got, stagefault.DroppedLine)
	}
}
