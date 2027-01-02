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
	PinnedLine  = "stagefault: the launch installs the pinned plugin pair"
	ReadLine    = "stagefault: read the faults file"
	RefusedLine = "stagefault: the faults file is refused, so no fault applies"
)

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
	PluginPins []Pin `json:"plugin_pins"`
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

type Seam struct {
	path string
	log  *slog.Logger

	mu     sync.Mutex
	file   fileState
	read   bool
	faults Faults
}

type fileState struct {
	data    string
	missing bool
	err     string
}

func New(path string, log *slog.Logger) *Seam {
	return &Seam{path: path, log: log}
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
			s.log.Warn(ReadLine, "file", s.path, "plugin_pins", len(faults.PluginPins))
			return s.faults
		}
	}
	s.log.Error(RefusedLine, "file", s.path, "error", err)
	return s.faults
}

func planTask(c supervise.Claim) string {
	if place, ok := strings.CutPrefix(string(c.SessionAgent), "step:"); ok {
		if _, task, ok := strings.Cut(place, ":"); ok {
			return task
		}
	}
	return ""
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
