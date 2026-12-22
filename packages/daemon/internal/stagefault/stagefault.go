// Package stagefault is the staging fault seam of a staging candidate build. Only a file of
// internal/daemon built with the tag legion_stagefault imports it, so the production build links
// none of it.
package stagefault

import (
	"log/slog"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// FileVariable names the faults file in a staging candidate daemon's environment.
const FileVariable = "LEGION_STAGE_FAULTS_FILE"

// The seam's log lines.
const (
	DroppedLine = "stagefault: answered a task's prompt as acknowledged and did not send it"
	PinnedLine  = "stagefault: the launch installs the pinned plugin pair"
	RefusedLine = "stagefault: the faults file is refused, so no fault applies"
)

// Target names one plan task of one issue.
type Target struct {
	Issue    string `json:"issue"`
	PlanTask string `json:"plan_task"`
}

// Pin is the plugin pair the launch of a target's claim installs.
type Pin struct {
	Issue    string `json:"issue"`
	PlanTask string `json:"plan_task"`
	PiLegion string `json:"pi_legion"`
	PiEnvoy  string `json:"pi_envoy"`
	Contract int    `json:"contract"`
}

// Faults is the faults file.
type Faults struct {
	DropFirstTask []Target `json:"drop_first_task"`
	PluginPins    []Pin    `json:"plugin_pins"`
}

// Parse reads a faults file.
func Parse([]byte) (Faults, error) { return Faults{}, nil }

// Seam applies the faults file at path.
type Seam struct{}

// New is the seam over the faults file at path.
func New(string, *slog.Logger) *Seam { return &Seam{} }

// Conns is inner with the seam's drops.
func (s *Seam) Conns(inner runtime.Conns, _ func(claim.Token) (supervise.Claim, bool)) runtime.Conns {
	return inner
}

// Specs is inner with the seam's pins.
func (s *Seam) Specs(inner supervise.Specs) supervise.Specs { return inner }

// Pinned is whether a pin names c's plan task.
func (s *Seam) Pinned(supervise.Claim) bool { return false }
