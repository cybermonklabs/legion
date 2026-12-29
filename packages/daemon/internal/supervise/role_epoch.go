package supervise

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/wait"
)

// RoleRules is the value of the label org.cybermonklabs.envoy.role-rules of the daemon's image: what a daemon of this
// build promises about role messages. A deployment reads the label before it starts the image where the role service
// serves the Legion roles, and refuses a lower value and an image without the label. It counts on the scale of
// the Envoy image's label (packages/envoy/internal/rolerules). Of its values the daemon has one:
//
//   - 2: the daemon sends a refused message again under a new key, reads its stored notices, sends to roles through the
//     role service where role_service is set, and lets no answer about an earlier holder change anything.
const RoleRules = 2

// RuleSuperseded is the rule of a write that rests on an answer about an earlier holder of a role.
const RuleSuperseded = "superseded"

// SupersededError says that an answer names an earlier holder of a role than one the daemon has seen.
type SupersededError struct {
	Role    string
	Epoch   uint64
	Highest uint64
}

func (e *SupersededError) Error() string {
	return fmt.Sprintf("superseded: the answer is about a holder of role %s with epoch %d, and the daemon has seen a holder with epoch %d; ask again", e.Role, e.Epoch, e.Highest)
}

// Is makes the refusal a wait, since a later answer names the role's present holder.
func (e *SupersededError) Is(target error) bool {
	return target == ErrForgetWaitsForRole || target == wait.ErrWaiting
}

const supersededLine = "supervise: superseded: the clear of the claim's session rests on an answer about an earlier holder of its role, so the session is kept"

func (m *Machine) logSuperseded(err *SupersededError) {
	m.warnRefusal(supersededLine, "role", err.Role, "epoch", err.Epoch, "highestEpoch", err.Highest)
}

func supersededBy(err error) *SupersededError {
	var superseded *SupersededError
	errors.As(err, &superseded)
	return superseded
}

func (m *Machine) currentHolder(ctx context.Context, role string, epoch uint64) error {
	if epoch == 0 {
		return nil
	}
	reading, cancel := m.bounded(ctx)
	highest, err := m.deps.Store.HighestRoleEpoch(reading, role)
	cancel()
	if err != nil {
		return fmt.Errorf("read the highest epoch seen for role %s: %w", role, err)
	}
	if epoch < highest {
		superseded := &SupersededError{Role: role, Epoch: epoch, Highest: highest}
		m.logSuperseded(superseded)
		return superseded
	}
	return nil
}

func (m *Machine) clearRefused(request string, err error) error {
	if supersededBy(err) == nil {
		return err
	}
	return &RefusedError{State: m.rowState, Request: request, Err: err}
}
