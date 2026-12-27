package shimwire

import (
	"fmt"
	"regexp"
	"strings"
)

const (
	TypeLauncherPrepareHarness       = "launcher_prepare_harness"
	TypeLauncherPrepareHarnessResult = "launcher_prepare_harness_result"
	TypeLauncherDiscardHarness       = "launcher_discard_harness"
	PreparedHarnessFD                = 3
	RoleInitHarnessFD                = 4
	PreparedHarnessFDVariable        = "LEGION_HARNESS_PREPARED_FD"
	HarnessReadyDir                  = ".harness-ready"
	HarnessConfigFileVariable        = "LEGION_HARNESS_CONFIG_FILE"
	HarnessReceiptPrefix             = "legion harness verified: "
	HarnessRuntimeExecutable         = "/opt/legion/bin/harness-runtime"
	ClaudeRuntimeExecutable          = "/opt/legion/bin/claude-runtime"
	HarnessRecordedOMPVariable       = "LEGION_HARNESS_RECORDED_OMP"
)

type HarnessIdentity struct {
	Tool    string `json:"tool"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

var harnessVersion = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-sami\.[0-9]{8}-[0-9]{6})?$`)

const DefaultOMPExecutable = "/opt/omp/bin/omp"

var harnessDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (h HarnessIdentity) Validate() error {
	if h.Tool != "omp" && h.Tool != "claude" {
		return fmt.Errorf("unknown harness %q", h.Tool)
	}
	if !harnessVersion.MatchString(h.Version) || (h.Tool == "claude" && strings.Contains(h.Version, "-")) {
		return fmt.Errorf("%s harness version %q is not an exact supported release", h.Tool, h.Version)
	}
	if !harnessDigest.MatchString(h.SHA256) {
		return fmt.Errorf("%s harness selection requires a 64-character lowercase executable SHA-256", h.Tool)
	}
	return nil
}

func (h HarnessIdentity) Environment() []string {
	key := "OMP"
	if h.Tool == "claude" {
		key = "CLAUDE"
	}
	return []string{"LEGION_HARNESS_" + key + "_VERSION=" + h.Version, "LEGION_HARNESS_" + key + "_SHA256=" + h.SHA256}
}

func (h HarnessIdentity) Receipt() string {
	return HarnessReceiptPrefix + h.Tool + " " + h.Version + " " + h.SHA256
}

func HarnessSelections(env []string) ([]HarnessIdentity, error) {
	values := map[string]string{}
	for _, pair := range env {
		name, value, _ := strings.Cut(pair, "=")
		if !HarnessSelectionVariable(name) {
			continue
		}
		if old, exists := values[name]; exists && old != value {
			return nil, fmt.Errorf("conflicting harness selection %s", name)
		}
		if value == "" {
			return nil, fmt.Errorf("empty harness selection %s", name)
		}
		values[name] = value
	}
	var selected []HarnessIdentity
	for _, item := range []struct{ tool, key string }{{"omp", "OMP"}, {"claude", "CLAUDE"}} {
		version, digest := values["LEGION_HARNESS_"+item.key+"_VERSION"], values["LEGION_HARNESS_"+item.key+"_SHA256"]
		if version == "" && digest == "" {
			continue
		}
		h := HarnessIdentity{Tool: item.tool, Version: version, SHA256: digest}
		if err := h.Validate(); err != nil {
			return nil, err
		}
		selected = append(selected, h)
	}
	return selected, nil
}

func HarnessSelectionVariable(name string) bool {
	switch name {
	case "LEGION_HARNESS_OMP_VERSION", "LEGION_HARNESS_OMP_SHA256", "LEGION_HARNESS_CLAUDE_VERSION", "LEGION_HARNESS_CLAUDE_SHA256":
		return true
	}
	return false
}

func HarnessLaunchVariable(name string) bool {
	return HarnessSelectionVariable(name) || name == HarnessConfigFileVariable || name == PreparedHarnessFDVariable || name == HarnessRecordedOMPVariable
}

func HarnessReceipts(output string) []HarnessIdentity {
	var receipts []HarnessIdentity
	for line := range strings.SplitSeq(output, "\n") {
		if !strings.HasPrefix(line, HarnessReceiptPrefix) {
			continue
		}
		fields := strings.Fields(strings.TrimPrefix(line, HarnessReceiptPrefix))
		if len(fields) != 3 {
			continue
		}
		h := HarnessIdentity{Tool: fields[0], Version: fields[1], SHA256: fields[2]}
		if h.Validate() == nil {
			receipts = append(receipts, h)
		}
	}
	return receipts
}

type LauncherPrepareHarness struct {
	ID         string          `json:"id"`
	Generation uint64          `json:"generation"`
	Harness    HarnessIdentity `json:"harness"`
	Env        []string        `json:"env"`
}

type LauncherDiscardHarness struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
}

func (LauncherDiscardHarness) FrameType() string { return TypeLauncherDiscardHarness }

func (f LauncherDiscardHarness) MarshalJSON() ([]byte, error) {
	type plain LauncherDiscardHarness
	return marshalFrame(TypeLauncherDiscardHarness, plain(f))
}

type LauncherPrepareHarnessResult struct {
	ID      string          `json:"id"`
	OK      bool            `json:"ok"`
	Harness HarnessIdentity `json:"harness"`
	Error   string          `json:"error,omitempty"`
}

func (LauncherPrepareHarness) FrameType() string       { return TypeLauncherPrepareHarness }
func (LauncherPrepareHarnessResult) FrameType() string { return TypeLauncherPrepareHarnessResult }
func (f LauncherPrepareHarness) MarshalJSON() ([]byte, error) {
	type plain LauncherPrepareHarness
	return marshalFrame(TypeLauncherPrepareHarness, plain(f))
}
func (f LauncherPrepareHarnessResult) MarshalJSON() ([]byte, error) {
	type plain LauncherPrepareHarnessResult
	return marshalFrame(TypeLauncherPrepareHarnessResult, plain(f))
}
func (f LauncherPrepareHarness) Validate() error {
	if f.ID == "" || f.Generation == 0 {
		return fmt.Errorf("%w: harness preparation requires an id and generation", ErrMalformedFrame)
	}
	if err := f.Harness.Validate(); err != nil {
		return fmt.Errorf("%w: %v", ErrMalformedFrame, err)
	}
	selected, err := HarnessSelections(f.Env)
	if err != nil {
		return err
	}
	for _, h := range selected {
		if h.Tool == f.Harness.Tool {
			if h == f.Harness {
				return nil
			}
			return fmt.Errorf("%w: harness preparation does not match its environment", ErrMalformedFrame)
		}
	}
	if f.Harness.Tool == "omp" {
		return nil
	}
	return fmt.Errorf("%w: harness preparation does not match its environment", ErrMalformedFrame)
}
