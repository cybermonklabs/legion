package runtime

import (
	"fmt"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const (
	RuntimeTmux    = "tmux"
	RuntimeSandbox = "sandbox"
	RuntimeActors  = "actors"
)

type Locator struct {
	Runtime     string          `json:"runtime"`
	Claim       claim.Token     `json:"claim"`
	Incarnation string          `json:"incarnation"`
	Tmux        *TmuxLocator    `json:"tmux,omitempty"`
	Sandbox     *SandboxLocator `json:"sandbox,omitempty"`
	Actor       *ActorLocator   `json:"actor,omitempty"`
}

type TmuxLocator struct {
	Window string `json:"window"`
	Pane   string `json:"pane"`
}

type SandboxLocator struct {
	Namespace  string `json:"namespace"`
	Name       string `json:"name"`
	PodUID     string `json:"podUid"`
	Container  string `json:"container"`
	Generation uint64 `json:"generation"`
}

type ActorLocator struct {
	Atespace       string     `json:"atespace"`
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
		return fmt.Errorf("locator %s: exactly one backend member belongs to a locator", l.Claim)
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
		if l.Actor == nil || l.Actor.Atespace == "" || l.Actor.UID == "" ||
			!claim.IsRole(l.Actor.Role) || l.Actor.RoleGeneration == 0 {
			return fmt.Errorf("locator %s: actor requires atespace, UID, role and positive generation", l.Claim)
		}
		if l.Claim.IsController() != (l.Actor.Role == claim.RoleController) {
			return fmt.Errorf("locator %s: actor role does not match the owner kind", l.Claim)
		}
		if want := ActorIncarnation(l.Actor.UID, l.Actor.RoleGeneration); l.Incarnation != want {
			return fmt.Errorf("locator %s: actor incarnation %q does not match %q", l.Claim, l.Incarnation, want)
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
	case l.Actor != nil:
		return "actor " + l.Actor.Atespace + "/" + l.Actor.UID
	}
	return "claim " + string(l.Claim)
}

func SandboxIncarnation(podUID string, generation uint64) string {
	return podUID + "/" + strconv.FormatUint(generation, 10)
}

func ActorIncarnation(uid string, roleGeneration uint64) string {
	return uid + "/" + strconv.FormatUint(roleGeneration, 10)
}
