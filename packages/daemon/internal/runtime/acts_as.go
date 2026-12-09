package runtime

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// ActsAs answers, for a claim token, the role whose App the claim's slot holds while it does some
// other work than its stored role's, and false where it gives none; an error refuses the launch,
// refresh or write that asked. The daemon's owner function decides it (internal/daemon's
// ownerActsAs, which lists the owner's acts): a merge forward asked of the owner that has not ended,
// an act as the role the ask names whatever place the owner works then; a step of the owner's own
// plan, as that step's role; and the owner's retro of a task whose last implementation step was its
// own, as that step's role. A runtime is given one in its options (nil by default), and asks it at
// each launch, refresh and explicit write of a slot. Acting is the one ask of it, and SlotRole, the
// one function that answers a slot's App role, answers from that ask.
type ActsAs func(context.Context, claim.Token) (claim.Role, bool, error)

// Acting is the one ask of actsAs for token: the role actsAs gives the token and true, and false
// where actsAs is nil or gives none. A failed ask is its error, which names the slot whose App role
// was asked. SlotRole answers from it, and so does a reader that needs only whether actsAs gives
// the token a role (the sandbox runtime's slotAppChanges).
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

// SlotRole asks actsAs once for token (Acting) and answers the one rule of the role whose App the
// slot of token holds: the role actsAs gives the token where actsAs is set and gives one, whatever
// role it is asked of, and else role, the role its caller reads for that slot. A caller reads that
// role at a launch as the role of the step the claim is launched for; at a refresh as the role the
// slot's process was launched as where the slot records that launch, and otherwise the claim's
// stored role. It is never the slot's name: a slot is named by its agent (claim.Token.Slot), not by
// its step's role. Each write of a slot's gh credential asks it, so a re-roled claim's slot holds
// the App of the role its process was launched as.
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

// SlotCredentials writes and reads the gh credential of a slot, which the daemon asks of a runtime
// before it tells an owner an act whose App the owner's slot must hold (ActsAs: a step, a retro, or
// a merge forward asked of the owner), and at that act's end. Both runtimes answer it.
type SlotCredentials interface {
	// WriteSlotCredential brings the slot of token to the gh credential of the App of the role
	// SlotRole answers for it now, where the slot does not hold it already. The runtime decides that
	// role itself, in the one serialization every write of the slot is made under (its launch and
	// refresh writer), as its refresh and a launch do: so no write judged before another lands after
	// it, and no caller's earlier reading of which act of the owner's runs decides the App. A slot
	// with no live process to read it is left to the claim's next launch, which judges and writes
	// the same way, and the write writes nothing.
	WriteSlotCredential(context.Context, claim.Token) error
	// SlotHoldsCredential answers nil once the live gh files the slot reads hold the credential of
	// the App of role, a wait (ErrSlotCredentialPending) while they do not, a projection that is not
	// there yet among them, and ErrAwaitsPodUpdate for a pod whose launcher cannot tell. A read that
	// fails for any other reason is its error. It reads what the files hold, after every write of the
	// slot that began before it.
	SlotHoldsCredential(context.Context, claim.Token, claim.Role) error
}

// SlotCredentialChecks answers whether the launcher of slot in the issue's live pod answers a check
// of what the slot's gh files hold (SlotCredentials.SlotHoldsCredential), with the pod's uid where
// it does not: a launcher of an image before the check, whose slot can hold no App of another role
// that the daemon can confirm, so an act told to the issue's owner as such a role waits on its row
// until the pod's update round, which that waiting act opens (DriftCredentialCheck,
// internal/daemon's ownerCheckDrift), replaces the pod with launchers that answer it. It answers
// that the launcher checks where no launcher of the slot is connected, its capability as the
// launcher's hello negotiated it. A runtime with no pods (tmux) does not implement it.
type SlotCredentialChecks interface {
	SlotChecksCredential(issue string, slot claim.Agent) (pod string, checks bool, err error)
}

// ErrSlotCredentialPending is a slot whose gh files do not hold the credential asked of it yet
// (SlotCredentials.SlotHoldsCredential): a wait (wait.ErrWaiting), which a later ask answers again
// once the files hold it.
var ErrSlotCredentialPending = wait.New("the slot's gh files do not hold its step's credential yet")
