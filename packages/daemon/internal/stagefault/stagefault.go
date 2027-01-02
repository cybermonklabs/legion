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
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const FileVariable = "LEGION_STAGE_FAULTS_FILE"

const (
	DroppedLine = "stagefault: sent a task's prompt with its text withheld"
	LostLine    = "stagefault: lost a send of a task on its way to the session"
	PinnedLine  = "stagefault: the launch installs the pinned plugin pair"
	ReadLine    = "stagefault: read the faults file"
	RefusedLine = "stagefault: the faults file is refused, so no fault applies"
)

type Target struct {
	Issue    string `json:"issue"`
	PlanTask string `json:"plan_task"`
}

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

type Faults struct {
	DropFirstTask []Target `json:"drop_first_task"`
	LoseTask      []Target `json:"lose_task"`
	PluginPins    []Pin    `json:"plugin_pins"`
	Backlog       *Backlog `json:"backlog_freeze,omitempty"`
}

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
	if faults.Backlog != nil {
		if err := faults.Backlog.check(); err != nil {
			return Faults{}, fmt.Errorf("backlog_freeze: %w", err)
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

type Seam struct {
	path string
	log  *slog.Logger

	mu              sync.Mutex
	file            fileState
	read            bool
	faults          Faults
	first           map[firstOf]string
	observedBacklog map[backlogObservation]BacklogStart
	backlogStopRows map[int64]backlogObservation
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

func New(path string, log *slog.Logger) *Seam {
	return &Seam{path: path, log: log, first: map[firstOf]string{}, observedBacklog: map[backlogObservation]BacklogStart{}}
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
				"plugin_pins", len(faults.PluginPins), "backlog_freeze", faults.Backlog != nil)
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

type ClaimReader func(claim.Token) (supervise.Claim, bool)

func (s *Seam) Conns(inner runtime.Conns, claims ClaimReader) runtime.Conns {
	return droppingConns{inner: inner, seam: s, claims: claims}
}

type droppingConns struct {
	inner  runtime.Conns
	seam   *Seam
	claims ClaimReader
}

func (d droppingConns) Conn(token claim.Token) (runtime.Conn, bool) {
	conn, ok := d.inner.Conn(token)
	if !ok {
		return nil, false
	}
	wrapped := droppingConn{Conn: conn, token: token, seam: d.seam, claims: d.claims}
	if worker, ok := conn.(workerGeneration); ok {
		return struct {
			droppingConn
			workerGeneration
		}{wrapped, worker}, true
	}
	return wrapped, true
}

type workerGeneration interface{ Generation() uint64 }

const WithheldPrompt = "A check of this session: reply with the single word ready, call no tool, and end your turn."

type droppingConn struct {
	runtime.Conn
	token  claim.Token
	seam   *Seam
	claims ClaimReader
}

var ErrLost = errors.New("stagefault: the send of this task was lost on its way to the session")

func (c droppingConn) Prompt(ctx context.Context, send runtime.Send, message string) error {
	switch c.seam.drops(c.token, send.Delivery, c.claims) {
	case withhold:
		message = WithheldPrompt
	case lose:
		return ErrLost
	}
	return c.Conn.Prompt(ctx, send, message)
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

const OMPProfileVariable = "OMP_PROFILE"

func (s *Seam) Pinned(c supervise.Claim) bool {
	_, ok := s.pin(c)
	return ok
}
