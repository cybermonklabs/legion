package actors

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

func (r *Runtime) actorSlots(ctx context.Context, kind OwnerKind, issue string, launching claim.Agent, role claim.Role) []claim.Agent {
	slots := r.slots(kind)
	if kind != OwnerIssue {
		return slots
	}
	names := map[claim.Role]bool{}
	take := func(agents map[claim.Agent]claim.Role) error {
		var failed []error
		for _, agent := range slices.Sorted(maps.Keys(agents)) {
			role := agents[agent]
			if role == "" || slices.Contains(slots, agent) {
				continue
			}
			named, known := names[role]
			if !known {
				var err error
				if named, err = r.namesApp(ctx, issue, role); err != nil {
					failed = append(failed, fmt.Errorf("the role %s of the agent %s: %w", role, agent, err))
				}
				names[role] = named
			}
			if named {
				slots = append(slots, agent)
			}
		}
		return errors.Join(failed...)
	}
	if r.planAgents != nil {
		planned, err := r.planAgents(ctx, issue)
		if err == nil {
			err = take(planned)
		}
		if err != nil {
			r.log.Warn("actor runtime: the issue's plan, or the App of a role it names, cannot be read; its actor gets no slot of a plan agent that no claim of the issue holds, and the start of such an agent is refused",
				"issue", issue, "error", err)
		}
	}
	if r.heldSlots != nil {
		held, err := r.heldSlots(ctx, issue)
		if err == nil {
			err = take(held)
		}
		if err != nil {
			r.log.Warn("actor runtime: the issue's claims, or the App of a role some of them hold, cannot be read; its actor keeps the slots of its plan's agents and gets no slot of a claim that could not be resolved",
				"issue", issue, "error", err)
		}
	}
	if launching != "" && !slices.Contains(slots, launching) {
		if named, err := r.namesApp(ctx, issue, role); err != nil || named {
			slots = append(slots, launching)
		}
	}
	return slots
}

func (r *Runtime) namesApp(ctx context.Context, issue string, role claim.Role) (bool, error) {
	_, err := r.roleApps.Of(ctx, issue, role)
	if errors.Is(err, appauth.ErrRoleNotDefined) {
		return false, nil
	}
	return err == nil, err
}

func withServed(slots []claim.Agent, served []string) []claim.Agent {
	slots = slices.Clone(slots)
	for _, name := range served {
		if slot := claim.Agent(name); !slices.Contains(slots, slot) {
			slots = append(slots, slot)
		}
	}
	return slots
}
