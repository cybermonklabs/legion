// Package stagefault is the fault seam of a staging candidate build of the daemon. The staging
// check of the Legion plugin's ask for its agent's task (v-silence-sweep of dispatch://INFRA-3570)
// needs a daemon that loses the first task prompt of two named agents and launches a third on an
// older plugin pair, and no production daemon may do either. Only internal/daemon's
// stagefault_on.go, built with the tag legion_stagefault, imports this package, so a build without
// the tag links none of it. The worker image's go stage passes its LEGION_GO_TAGS argument to the
// build, empty by default.
//
// The faults are a JSON file the staging run writes, which FileVariable names in the daemon's
// environment (Faults). The seam reads it again at each decision it makes, so the run writes the
// issue's key once it has created the issue, with no restart of the daemon, and a daemon that boots
// before the file exists applies no fault until it does.
//
//   - drop_first_task names plan tasks of an issue. The first task delivery of a named plan task
//     the daemon sends a claim reaches the agent with its text withheld, at every send of it
//     (Seam.Tasks): the card goes to the session under its own delivery id carrying WithheldPrompt
//     in place of the task. Taking the card confirms the delivery, but the turn ends with the task
//     unread. The daemon holds the task, delivered and confirmed, while its agent sits between
//     turns without it, as a turn that lost its task would leave it; a send that went nowhere would
//     not, since the daemon sends again a task whose turn does not start. Each target loses its own
//     first task alone, and a later task of the same claim reaches the agent.
//   - lose_task names plan tasks of an issue too. Every send of the first task delivery of a named
//     plan task to a claim is refused before a card is published (ErrLost). The daemon charges no
//     missed turn and keeps the task pending and unconfirmed (supervise.Delivery.SendFailures).
//     The session never sees a card for it, but the Legion plugin's ask is answered with the
//     outstanding task under its own delivery id (claims/task rule D3). A plan task can name the
//     next request of a keyed agent. A target is in one of drop_first_task and lose_task.
//   - plugin_pins names plan tasks, or agents of a key, with a plugin pair. Every launch of a named
//     plan task's claim, or of the named agent's (`agent`, plan.Agent.ID's `key:<key>`, whose claim
//     works each task of its key and names none at its launch), loads that pair in place of the
//     daemon's (Seam.Specs), its fresh agent included: a pod
//     installs it (runtime.SpawnSpec.Plugins), and a tmux pane, which installs nothing, runs under
//     the OMP profile the pin names (OMP_PROFILE), into which the run installed the pair. The
//     daemon reads the claim as one no install moves (Seam.Pinned), so it neither relaunches the
//     claim onto its own pair nor refuses its calls as a stale plugin's: the claim stays on the older
//     plugin, as an agent an earlier release launched would be, until a daemon with no seam takes it.
//
// A claim's plan task is the plan task of the delivery it holds, or else that of its agent when the
// agent is a step's with no key (plan.Agent.ID's `step:<place>:<task>`).
package stagefault

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// FileVariable names the faults file in a staging candidate daemon's environment. A daemon whose
// environment names none applies no fault and reads no file.
const FileVariable = "LEGION_STAGE_FAULTS_FILE"

// The seam's log lines, which the staging run's controller reader reads back as evidence of what
// the seam did.
const (
	// DroppedLine is a send of a target's first task that the seam passed on with its text
	// withheld (WithheldPrompt).
	DroppedLine = "stagefault: sent a task's prompt with its text withheld"
	// LostLine is a send of a target's first task that the seam failed as the transport losing it
	// (ErrLost).
	LostLine = "stagefault: lost a send of a task on its way to the session"
	// PinnedLine is a launch that installs a pinned pair.
	PinnedLine = "stagefault: the launch installs the pinned plugin pair"
	// ReadLine is the faults file read as it changed.
	ReadLine = "stagefault: read the faults file"
	// RefusedLine is a faults file the seam could not read as faults.
	RefusedLine = "stagefault: the faults file is refused, so no fault applies"
)

// Target names one plan task of one issue, by the issue's key and the task's block id.
type Target struct {
	Issue    string `json:"issue"`
	PlanTask string `json:"plan_task"`
}

// Pin is the plugin pair every launch of a target's claim loads: each of PiLegion and PiEnvoy is a
// source a pod's install takes (runtime.PluginInstall), and Contract is the daemon API contract the
// installed pi-legion declares, which that install checks. OMPProfile, where set, is the Oh My Pi
// profile a tmux pane of the claim runs under (OMP_PROFILE), which holds that pair: the tmux runtime
// installs no pair, and the daemon's boot gate reads no profile but its own environment's. A pin
// names its claim by exactly one of PlanTask and Agent: Agent is the claim's agent
// (supervise.Claim.SessionAgent, `key:<key>` for an agent of a key, which names no plan task at its
// launch).
type Pin struct {
	Issue      string `json:"issue"`
	PlanTask   string `json:"plan_task,omitempty"`
	Agent      string `json:"agent,omitempty"`
	PiLegion   string `json:"pi_legion"`
	PiEnvoy    string `json:"pi_envoy"`
	Contract   int    `json:"contract"`
	OMPProfile string `json:"omp_profile,omitempty"`
}

func (p Pin) names(c supervise.Claim) bool {
	if p.Issue != c.Issue {
		return false
	}
	if p.Agent != "" {
		return p.Agent == string(c.SessionAgent)
	}
	task := planTask(c)
	return task != "" && task == p.PlanTask
}

// Faults is the faults file: one JSON object with these three lists, any of them absent.
type Faults struct {
	DropFirstTask []Target `json:"drop_first_task"`
	LoseTask      []Target `json:"lose_task"`
	PluginPins    []Pin    `json:"plugin_pins"`
}

// Parse reads a faults file: exactly one JSON object of Faults' keys alone, each target naming an
// issue and a plan task, and each pin both plugins and a contract above zero. It refuses the whole
// file, naming why, rather than apply part of it.
func Parse(data []byte) (Faults, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var faults Faults
	if err := decoder.Decode(&faults); err != nil {
		return Faults{}, fmt.Errorf("read the faults: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return Faults{}, errors.New("the faults file holds more than one JSON object")
	}
	for i, t := range faults.DropFirstTask {
		if err := t.check(); err != nil {
			return Faults{}, fmt.Errorf("drop_first_task %d: %w", i, err)
		}
	}
	for i, t := range faults.LoseTask {
		if err := t.check(); err != nil {
			return Faults{}, fmt.Errorf("lose_task %d: %w", i, err)
		}
		if slices.Contains(faults.DropFirstTask, t) {
			return Faults{}, fmt.Errorf("lose_task %d: %s's %s is in drop_first_task too", i, t.Issue, t.PlanTask)
		}
	}
	for i, p := range faults.PluginPins {
		var err error
		switch {
		case p.Issue == "":
			err = errors.New("names no issue")
		case (p.PlanTask == "") == (p.Agent == ""):
			err = errors.New("names not exactly one of plan_task and agent")
		case p.PiLegion == "":
			err = errors.New("names no pi_legion")
		case p.PiEnvoy == "":
			err = errors.New("names no pi_envoy")
		case p.Contract <= 0:
			err = errors.New("names no contract above zero")
		}
		if err != nil {
			return Faults{}, fmt.Errorf("plugin_pins %d: %w", i, err)
		}
	}
	return faults, nil
}

func (t Target) check() error {
	switch {
	case t.Issue == "":
		return errors.New("names no issue")
	case t.PlanTask == "":
		return errors.New("names no plan_task")
	}
	return nil
}

// Seam applies the faults file at its path to the daemon's sends and launches.
type Seam struct {
	path string
	log  *slog.Logger

	mu     sync.Mutex
	file   fileState
	read   bool
	faults Faults
	first  map[firstOf]string
}

type fileState struct {
	data    string
	missing bool
	err     string
}

type firstOf struct {
	target Target
	claim  claim.Token
}

// New is the seam over the faults file at path, which need not exist yet.
func New(path string, log *slog.Logger) *Seam {
	return &Seam{path: path, log: log, first: map[firstOf]string{}}
}

func (s *Seam) current() Faults {
	data, err := os.ReadFile(s.path)
	now := fileState{data: string(data), missing: errors.Is(err, fs.ErrNotExist)}
	if err != nil && !now.missing {
		now.err = err.Error()
	}
	if s.read && now == s.file {
		return s.faults
	}
	s.read, s.file, s.faults = true, now, Faults{}
	switch {
	case now.missing:
		return s.faults
	case err == nil:
		var faults Faults
		if faults, err = Parse(data); err == nil {
			s.faults = faults
			s.log.Warn(ReadLine, "file", s.path, "drop_first_task", len(faults.DropFirstTask), "lose_task", len(faults.LoseTask),
				"plugin_pins", len(faults.PluginPins))
			return s.faults
		}
	}
	s.log.Error(RefusedLine, "file", s.path, "error", err)
	return s.faults
}

func planTask(c supervise.Claim) string {
	if c.Pending != nil && c.Pending.PlanTask != "" {
		return c.Pending.PlanTask
	}
	if place, ok := strings.CutPrefix(string(c.SessionAgent), "step:"); ok {
		if _, task, ok := strings.Cut(place, ":"); ok {
			return task
		}
	}
	return ""
}

// ClaimReader is the daemon's read of a claim as its machine last published it, which never waits
// on the decision in flight (supervise.Machine.Published): a send asks it on the send's own
// goroutine.
type ClaimReader func(claim.Token) (supervise.Claim, bool)

// Tasks is inner with every task publication passing through the seam's drops.
func (s *Seam) Tasks(inner notify.TaskPublisher, claims ClaimReader) notify.TaskPublisher {
	if inner == nil {
		return nil
	}
	return droppingTasks{inner: inner, seam: s, claims: claims}
}

type droppingTasks struct {
	inner  notify.TaskPublisher
	seam   *Seam
	claims ClaimReader
}

// WithheldPrompt is the text a target's first task is sent with in place of its own: a turn it
// starts confirms the delivery and reads no task.
const WithheldPrompt = "A check of this session: reply with the single word ready, call no tool, and end your turn."

// ErrLost is the error of a task the seam refused to publish, leaving no stored card to wait for.
var ErrLost = errors.New("stagefault: the send of this task was lost on its way to the session")

var errLostPublish = errors.Join(ErrLost, notify.ErrPublishDenied{Message: ErrLost.Error()})

func (d droppingTasks) PublishStored(ctx context.Context, topic, message string, payload any, key string) (notify.Stored, error) {
	role, scoped := strings.CutPrefix(topic, notify.RoleTopicPrefix)
	if !scoped {
		return d.inner.PublishStored(ctx, topic, message, payload, key)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return notify.Stored{}, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		return notify.Stored{}, err
	}
	var delivery string
	if raw := fields["delivery_id"]; raw != nil {
		if err := json.Unmarshal(raw, &delivery); err != nil {
			return notify.Stored{}, err
		}
	}
	if delivery != "" {
		switch d.seam.drops(claim.Token(role), delivery, d.claims) {
		case withhold:
			fields["task"], _ = json.Marshal(WithheldPrompt)
			message, payload = WithheldPrompt, fields
		case lose:
			return notify.Stored{}, errLostPublish
		}
	}
	return d.inner.PublishStored(ctx, topic, message, payload, key)
}

type fault int

const (
	none fault = iota
	withhold
	lose
)

func (f fault) line() string {
	if f == lose {
		return LostLine
	}
	return DroppedLine
}

func (s *Seam) drops(token claim.Token, delivery string, claims ClaimReader) fault {
	s.mu.Lock()
	defer s.mu.Unlock()
	faults := s.current()
	for key, id := range s.first {
		if f := faults.fault(key.target); key.claim == token && id == delivery && f != none {
			s.log.Warn(f.line(), "claim", token, "issue", key.target.Issue, "plan_task", key.target.PlanTask,
				"delivery", delivery, "send", "again")
			return f
		}
	}
	c, ok := claims(token)
	if !ok || c.Pending == nil || c.Pending.ID != delivery || c.Pending.PlanTask == "" {
		return none
	}
	target := Target{Issue: c.Issue, PlanTask: c.Pending.PlanTask}
	key := firstOf{target: target, claim: token}
	f := faults.fault(target)
	if _, chosen := s.first[key]; chosen || f == none {
		return none
	}
	s.first[key] = delivery
	s.log.Warn(f.line(), "claim", token, "issue", target.Issue, "plan_task", target.PlanTask, "delivery", delivery, "send", "first")
	return f
}

func (f Faults) fault(t Target) fault {
	switch {
	case slices.Contains(f.DropFirstTask, t):
		return withhold
	case slices.Contains(f.LoseTask, t):
		return lose
	}
	return none
}

func (s *Seam) pin(c supervise.Claim) (Pin, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.current().PluginPins {
		if p.names(c) {
			return p, true
		}
	}
	return Pin{}, false
}

// Specs is inner with the pinned pair on every Oh My Pi launch of a pinned claim: the pair a pod
// installs, marked as a launch whose fresh agent installs it (runtime.SpawnSpec.InPlaceOfResume), so
// that its first Spawn into the issue's kept pod installs it too, and the profile a tmux pane runs
// under (OMPProfileVariable), where the pin names one. A Claude Code launch loads no Oh My Pi plugin,
// so none is pinned.
func (s *Seam) Specs(inner supervise.Specs) supervise.Specs {
	return pinningSpecs{inner: inner, seam: s}
}

type pinningSpecs struct {
	inner supervise.Specs
	seam  *Seam
}

func (p pinningSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	spec, err := p.inner.SpawnSpec(ctx, c)
	if err != nil || runtime.Of(spec.Backend) == runtime.BackendClaude {
		return spec, err
	}
	pin, ok := p.seam.pin(c)
	if !ok {
		return spec, nil
	}
	spec.Plugins = &runtime.PluginInstall{PiLegion: pin.PiLegion, PiEnvoy: pin.PiEnvoy, Contract: pin.Contract}
	spec.InPlaceOfResume = true
	if pin.OMPProfile != "" {
		env := make(map[string]string, len(spec.Env)+1)
		maps.Copy(env, spec.Env)
		env[OMPProfileVariable] = pin.OMPProfile
		spec.Env = env
	}
	p.seam.log.Warn(PinnedLine, "claim", c.Token, "issue", c.Issue, "plan_task", pin.PlanTask, "agent", pin.Agent, "generation", c.Generation,
		"pi_legion", pin.PiLegion, "pi_envoy", pin.PiEnvoy, "contract", pin.Contract, "omp_profile", pin.OMPProfile)
	return spec, nil
}

// OMPProfileVariable is the variable that selects the Oh My Pi profile a pane runs under, which a
// pin's OMPProfile sets in a tmux launch's environment (internal/ompdirs' profileOf reads it).
const OMPProfileVariable = "OMP_PROFILE"

// Pinned is whether a pin names c, by c's plan task or by c's agent (Pin.names): such a claim is
// one no install of the daemon's own pair moves (internal/daemon's noPluginInstall).
func (s *Seam) Pinned(c supervise.Claim) bool {
	_, ok := s.pin(c)
	return ok
}
