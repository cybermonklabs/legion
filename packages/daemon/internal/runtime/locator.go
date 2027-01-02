package runtime

import (
	"fmt"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const (
	RuntimeTmux    = "tmux"
	RuntimeSandbox = "sandbox"
)

type Locator struct {
	Runtime                    string              `json:"runtime"`
	Claim                      claim.Token         `json:"claim"`
	Incarnation                string              `json:"incarnation"`
	OutsideTask                bool                `json:"outsideTask,omitempty"`
	Tmux                       *TmuxLocator        `json:"tmux,omitempty"`
	Sandbox                    *SandboxLocator     `json:"sandbox,omitempty"`
	PreparedOn                 *LauncherConnection `json:"preparedOn,omitempty"`
	GitHubEnrollmentThumbprint string              `json:"githubEnrollmentThumbprint,omitempty"`
	GitHubRoleSessions         bool                `json:"githubRoleSessions,omitempty"`
}

type LauncherConnection struct {
	LauncherID   string    `json:"launcherId"`
	ConnectionID string    `json:"connectionId"`
	PreparedAt   time.Time `json:"preparedAt,omitzero"`
}

// LocatorView is the process address reported in the daemon's operator API.
type LocatorView struct {
	Runtime     string              `json:"runtime"`
	Claim       claim.Token         `json:"claim"`
	Incarnation string              `json:"incarnation"`
	OutsideTask bool                `json:"outsideTask,omitempty"`
	Tmux        *TmuxLocator        `json:"tmux,omitempty"`
	Sandbox     *SandboxLocator     `json:"sandbox,omitempty"`
	PreparedOn  *LauncherConnection `json:"preparedOn,omitempty"`
}

// View returns the operator-visible address without the process's enrollment settings.
func (l *Locator) View() *LocatorView {
	if l == nil {
		return nil
	}
	return &LocatorView{Runtime: l.Runtime, Claim: l.Claim, Incarnation: l.Incarnation, OutsideTask: l.OutsideTask,
		Tmux: l.Tmux, Sandbox: l.Sandbox, PreparedOn: l.PreparedOn}
}

// HasGitHubRoleRoute reports whether this process needs a Cipher GitHub role step.
func (l *Locator) HasGitHubRoleRoute() bool {
	return l != nil && (l.GitHubEnrollmentThumbprint != "" || l.GitHubRoleSessions)
}

// LauncherID is what the launcher of the process says hello as: its pod, or its pane's run. It is
// empty for a pane without a launcher.
func (l Locator) LauncherID() string {
	switch {
	case l.Sandbox != nil:
		return l.Sandbox.PodUID
	case l.Tmux != nil && l.Tmux.Generation != 0:
		return string(l.Claim) + "." + strconv.FormatUint(l.Tmux.Generation, 10)
	}
	return ""
}

// TmuxLocator names a pane. Generation is set for a pane that runs a launcher, whose agent the
// daemon starts and stops over the launcher's connection.
type TmuxLocator struct {
	Window     string `json:"window"`
	Pane       string `json:"pane"`
	Generation uint64 `json:"generation,omitempty"`
}

type SandboxLocator struct {
	Namespace      string `json:"namespace"`
	Name           string `json:"name"`
	PodUID         string `json:"podUid"`
	Container      string `json:"container"`
	Generation     uint64 `json:"generation"`
	TaskRepository string `json:"taskRepository,omitempty"`
}

const (
	IssuePodContainer      = "roles"
	ControllerPodContainer = "controller"
)

func (l Locator) Validate() error {
	if l.Runtime == "" {
		return fmt.Errorf("locator: no runtime")
	}
	if l.Claim == "" {
		return fmt.Errorf("locator (runtime %q): no claim", l.Runtime)
	}
	if l.Incarnation == "" {
		return fmt.Errorf("locator %s (runtime %q): no incarnation", l.Claim, l.Runtime)
	}
	if l.Tmux != nil && l.Sandbox != nil {
		return fmt.Errorf(
			"locator %s: carries both a tmux and a sandbox member; exactly one backend member belongs to a locator",
			l.Claim,
		)
	}
	switch l.Runtime {
	case RuntimeTmux:
		if l.Tmux == nil {
			return fmt.Errorf(`locator %s: runtime "tmux" with no tmux member`, l.Claim)
		}
		if l.Tmux.Window == "" {
			return fmt.Errorf("locator %s: tmux member with no window", l.Claim)
		}
		if l.Tmux.Pane == "" {
			return fmt.Errorf("locator %s: tmux member with no pane", l.Claim)
		}
	case RuntimeSandbox:
		if l.Sandbox == nil {
			return fmt.Errorf(`locator %s: runtime "sandbox" with no sandbox member`, l.Claim)
		}
		if l.Sandbox.Namespace == "" {
			return fmt.Errorf("locator %s: sandbox member with no namespace", l.Claim)
		}
		if l.Sandbox.Name == "" {
			return fmt.Errorf("locator %s: sandbox member with no name", l.Claim)
		}
		if l.Sandbox.PodUID == "" {
			return fmt.Errorf("locator %s: sandbox member with no pod UID", l.Claim)
		}
		if l.Sandbox.Container == "" {
			return fmt.Errorf("locator %s: sandbox member with no container", l.Claim)
		}
		if l.Sandbox.Generation == 0 {
			return fmt.Errorf("locator %s: sandbox member with no process generation", l.Claim)
		}
		if want := SandboxIncarnation(l.Sandbox.PodUID, l.Sandbox.Generation); l.Incarnation != want {
			return fmt.Errorf("locator %s: sandbox incarnation %q, want %q from pod UID and generation", l.Claim, l.Incarnation, want)
		}
		_, _, ofIssue := l.Claim.Cut()
		switch {
		case l.Claim.IsController():
			if l.Sandbox.Container != ControllerPodContainer {
				return fmt.Errorf("locator %s: sandbox container %q; the controller's process runs in container %q", l.Claim, l.Sandbox.Container, ControllerPodContainer)
			}
		case !ofIssue:
			return fmt.Errorf("locator %s: the claim is neither the controller's nor an issue's", l.Claim)
		case l.Sandbox.Container != IssuePodContainer:
			return fmt.Errorf("locator %s: sandbox container %q; an issue pod's role runs in its one container %q", l.Claim, l.Sandbox.Container, IssuePodContainer)
		}
	default:
		return fmt.Errorf("locator %s: no runtime answers to %q", l.Claim, l.Runtime)
	}
	return nil
}

func (l Locator) Label() string {
	switch {
	case l.Sandbox != nil:
		return "pod " + l.Sandbox.Name + "/" + l.Sandbox.Container
	case l.Tmux != nil:
		return "pane " + l.Tmux.Window + ":" + l.Tmux.Pane
	}
	return "claim " + string(l.Claim)
}

func SandboxIncarnation(podUID string, generation uint64) string {
	return podUID + "/" + strconv.FormatUint(generation, 10)
}
