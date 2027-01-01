package requests

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
)

// checkBeforeCreate is every check Create makes on the names a request asks for before it writes
// a row: the check mint of each GitHub profile (checkProfiles, profile_check.go) and the binding
// of each google-session secret (checkGoogleSessionGrants, googlesession.go). It answers the
// refusal Create answers, and blocked where a pending request of this broker already holds one
// of sorted, which only the profile check reads for.
//
// It runs after reuseLiveGrant, which asks nobody for a grant that already exists, and before the
// transaction, so a refusal writes no request row, makes no credential-request record and
// interrupts no person; it also holds no row lock while it waits on GitHub, which is the rule
// rereadMissing already states for the policy reread above it. names are the names the request
// asks for, sorted those names in Go's order, set the snapshot Create evaluates them against,
// facts what Dispatch answered for them (projectFacts, resolved before this), reason the request
// object's own reason, and target the target its signed locations name.
//
// Both checks need the same two readings, and this makes each once for the two: the principal
// as the policy sees it (requesterForNames, one read of this session's live withheld names on
// the pool, and of its placement role where a name needs one) and the policy's answer for the
// request's names (evaluate). A request that names neither
// kind makes neither reading. The transaction reads both again under its locks and decides the
// request itself; this pass decides only whether to check, so a withhold that commits beside it
// changes nothing but whether one check runs.
//
// The two checks answer a failure of those readings differently, each by its own rule rather
// than by the order they run in:
//
//   - A GitHub profile is left unchecked and the request goes on where either reading fails: a
//     requester that could not be read is logged (NarrowingCheckSkippedMessage), an evaluation
//     that could not be made is not, and policy.ErrUnknownSecret and ErrMixedApprovers reach that
//     branch.
//     The check buys back an approval nobody should have spent, and trouble reaching that verdict
//     must not stop every GitHub App request of the fleet; the transaction answers the same
//     failure in a moment, in the order a caller reads it.
//   - A google-session secret whose requester or evaluation could not be read refuses the
//     request. Its check is the only proof, before a grant exists, that this deployment can sign
//     that name at all. The release checks the binding again before it signs, so a grant made
//     without this one would release nothing, and its session would learn that only then.
//
// So a request naming both kinds whose readings fail is logged for the profile and refused for
// the session. Where the readings hold, the profiles are checked first and their refusal is the
// request's.
func (m *Machine) checkBeforeCreate(ctx context.Context, principal SessionPrincipal, enr enrollmentRow, scope requestScope, names, sorted []string, set *policy.Set, facts projectFacts, reason string, target record.Target, checkAlways bool) (blocked bool, err error) {
	profiled, sessions := false, false
	for _, name := range names {
		served := set.Secrets[name]
		profiled = profiled || gitHubProfile(served)
		sessions = sessions || served.Type() == policy.TypeGoogleSession
	}
	if !profiled && !sessions {
		return false, nil
	}
	var e evaluation
	requester, err := m.requesterForNames(ctx, m.Store.Pool, principal, enr, facts, set, names)
	if err == nil {
		e, err = m.evaluate(set, names, requester, reason)
	} else if profiled {
		m.skippedNarrowingCheck(enr.ID, "", "the requester could not be read", err)
	}
	if err != nil {
		if sessions {
			return false, err
		}
		return false, nil
	}
	if profiled && e.state == "pending" {
		if blocked, err = m.checkProfiles(ctx, enr, scope, sorted, set, e, target, checkAlways); err != nil {
			return false, err
		}
	}
	if sessions && e.state != "denied" {
		// A request whose context has already ended needs no stored value read for it: nothing
		// can use what the read answers. What an ended context must not become is a mint failure,
		// and that belongs to checkMint, the one stage that knows whether it asked a minter: the
		// context can end after this line and before any mint, during a read that answered or
		// between two of these names.
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if err := m.checkGoogleSessionGrants(ctx, set, e); err != nil {
			return false, err
		}
	}
	return blocked, nil
}
