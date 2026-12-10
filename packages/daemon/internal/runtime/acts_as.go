package runtime

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// ActsAs names the App role whose gh credential a claim's slot holds, in place of the role its
// claim runs: found false keeps that role, and an error refuses the launch, refresh or slot write
// that asked. The tmux and sandbox runtimes ask it (their Options.ActsAs) where they choose a
// slot's App: at a launch, at a credential refresh and in WriteSlotCredential. An unset lookup
// keeps the claim's own App role.
type ActsAs func(context.Context, claim.Token) (claim.Role, bool, error)

// Acting is actsAs's answer for token, its error naming the slot it was asked for. A nil actsAs
// answers no role and found false.
func Acting(ctx context.Context, actsAs ActsAs, token claim.Token) (claim.Role, bool, error) {
	if actsAs == nil {
		return "", false, nil
	}
	role, found, err := actsAs(ctx, token)
	if err != nil {
		return "", false, fmt.Errorf("the App role of %s's slot: %w", token, err)
	}
	return role, found, nil
}

// SlotRole is the App role token's slot holds its credential for: the one actsAs names for it,
// else role, the one the runtime chose without actsAs.
func SlotRole(ctx context.Context, actsAs ActsAs, token claim.Token, role claim.Role) (claim.Role, error) {
	acting, found, err := Acting(ctx, actsAs, token)
	if err != nil {
		return "", err
	}
	if found {
		return acting, nil
	}
	return role, nil
}

// SlotCredentials writes and checks the gh credential of a claim's live slot with the bundle
// writer the runtime's launches and refreshes use. WriteSlotCredential writes the slot's files for
// its App role (SlotRole), never while a launch into the slot runs, and writes nothing for a claim
// with no live slot, whose next launch writes them. SlotHoldsCredential answers nil once the files
// the slot reads hold the token of role's App, ErrSlotCredentialPending while they do not yet,
// ErrAwaitsPodUpdate where the slot's launcher answers no credential check (a launcher whose hello
// did not offer shimwire.LauncherCredentialCheck, built before the check), and an error of its own
// for a read that fails.
type SlotCredentials interface {
	WriteSlotCredential(context.Context, claim.Token) error
	SlotHoldsCredential(context.Context, claim.Token, claim.Role) error
}

// SlotCredentialChecks reads whether the launcher of issue's slot can answer a credential check
// (shimwire.LauncherCredentialCheck): pod is the uid of the slot's live pod, and checks is false
// for a launcher of that pod whose hello did not offer the check. With no live pod, pod is "" and
// checks is false.
type SlotCredentialChecks interface {
	SlotChecksCredential(issue string, slot claim.Agent) (pod string, checks bool, err error)
}

// ErrSlotCredentialPending is SlotHoldsCredential's answer while the files a slot reads do not
// hold its App's token yet. It is a wait (wait.New), so errors.Is matches it as wait.ErrWaiting
// too.
var ErrSlotCredentialPending = wait.New("the slot's gh files do not hold its step's credential yet")
