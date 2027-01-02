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
	RuntimeActors  = "actors"
)

type Locator struct {
	Runtime     string              `json:"runtime"`
	Claim       claim.Token         `json:"claim"`
	Incarnation string              `json:"incarnation"`
	OutsideTask bool                `json:"outsideTask,omitempty"`
	Tmux        *TmuxLocator        `json:"tmux,omitempty"`
	Sandbox     *SandboxLocator     `json:"sandbox,omitempty"`
	Actor       *ActorLocator       `json:"actor,omitempty"`
	PreparedOn  *LauncherConnection `json:"preparedOn,omitempty"`
}

type LauncherConnection struct {
	LauncherID   string    `json:"launcherId"`
	ConnectionID string    `json:"connectionId"`
	PreparedAt   time.Time `json:"preparedAt,omitzero"`
}

// LauncherID is what the launcher of the process says hello as: its pod, its actor, or its pane's
// run. It is empty for a pane without a launcher.
func (l Locator) LauncherID() string {
	switch {
	case l.Sandbox != nil:
		return l.Sandbox.PodUID
	case l.Actor != nil:
		return l.Actor.UID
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

// ActorLocator is a role's process in an Agent Substrate actor: the actor by atespace, name and
// UID, the role it runs, and the role's process generation in that actor.
type ActorLocator struct {
	Atespace       string     `json:"atespace"`
	Name           string     `json:"name"`
	UID            string     `json:"uid"`
	Role           claim.Role `json:"role"`
	RoleGeneration uint64     `json:"roleGeneration"`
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
	members := 0
	for _, present := range [...]bool{l.Tmux != nil, l.Sandbox != nil, l.Actor != nil} {
		if present {
			members++
		}
	}
	if members > 1 {
		return fmt.Errorf(
			"locator %s: carries more than one of a tmux, a sandbox and an actor member; exactly one backend member belongs to a locator",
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
	case RuntimeActors:
		if err := l.validateActor(); err != nil {
			return err
		}
	default:
		return fmt.Errorf("locator %s: no runtime answers to %q", l.Claim, l.Runtime)
	}
	return nil
}

func (l Locator) validateActor() error {
	a := l.Actor
	switch {
	case a == nil:
		return fmt.Errorf(`locator %s: runtime "actors" with no actor member`, l.Claim)
	case a.Atespace == "":
		return fmt.Errorf("locator %s: actor member with no atespace", l.Claim)
	case a.Name == "":
		return fmt.Errorf("locator %s: actor member with no actor name", l.Claim)
	case a.UID == "":
		return fmt.Errorf("locator %s: actor member with no actor UID", l.Claim)
	case a.RoleGeneration == 0:
		return fmt.Errorf("locator %s: actor member with no role generation", l.Claim)
	}
	if want := ActorIncarnation(a.UID, a.RoleGeneration); l.Incarnation != want {
		return fmt.Errorf("locator %s: actor incarnation %q, want %q from actor UID and role generation", l.Claim, l.Incarnation, want)
	}
	_, _, ofIssue := l.Claim.Cut()
	switch {
	case l.Claim.IsController():
		if a.Role != claim.RoleController {
			return fmt.Errorf("locator %s: actor role %q; the controller's claim runs the role %q", l.Claim, a.Role, claim.RoleController)
		}
	case !ofIssue:
		return fmt.Errorf("locator %s: the claim is neither the controller's nor an issue's", l.Claim)
	case !claim.IsRole(a.Role):
		return fmt.Errorf("locator %s: actor role %q is not a role of an issue", l.Claim, a.Role)
	}
	return nil
}

func (l Locator) Label() string {
	switch {
	case l.Sandbox != nil:
		return "pod " + l.Sandbox.Name + "/" + l.Sandbox.Container
	case l.Tmux != nil:
		return "pane " + l.Tmux.Window + ":" + l.Tmux.Pane
	case l.Actor != nil:
		return "actor " + l.Actor.Atespace + "/" + l.Actor.Name
	}
	return "claim " + string(l.Claim)
}

// LauncherGeneration is the run generation a launcher's locator names, the pod's or the actor
// role's, and false for a locator that names no launcher's run: a pane, or none.
func (l Locator) LauncherGeneration() (uint64, bool) {
	switch {
	case l.Sandbox != nil:
		return l.Sandbox.Generation, true
	case l.Actor != nil:
		return l.Actor.RoleGeneration, true
	}
	return 0, false
}

// SameLauncherRun says whether l and o name one run of one launcher: the same pod member, or the same
// actor and role generation. The claim names the role an actor's run takes, so the role is not
// compared: a search after a restart names it from the claim's slot (actors.Runtime.FindTaskProcess),
// where the start named the claim's role. A pane, or no member, names no launcher's run.
func (l Locator) SameLauncherRun(o Locator) bool {
	switch {
	case l.Sandbox != nil:
		return o.Sandbox != nil && *l.Sandbox == *o.Sandbox
	case l.Actor != nil:
		a, b := l.Actor, o.Actor
		return b != nil && a.Atespace == b.Atespace && a.Name == b.Name && a.UID == b.UID && a.Role == b.Role && a.RoleGeneration == b.RoleGeneration
	}
	return false
}

func SandboxIncarnation(podUID string, generation uint64) string {
	return podUID + "/" + strconv.FormatUint(generation, 10)
}

// ActorIncarnation is the incarnation of the role generation roleGeneration in the actor uid.
func ActorIncarnation(uid string, roleGeneration uint64) string {
	return uid + "/" + strconv.FormatUint(roleGeneration, 10)
}
