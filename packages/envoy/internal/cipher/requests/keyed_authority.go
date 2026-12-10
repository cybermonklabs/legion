package requests

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// actorLogin is the login of a person's audit actor (record.HumanLogin), and any other actor as
// it is.
func actorLogin(actor string) string {
	if login, ok := record.HumanLogin(actor); ok {
		return login
	}
	return actor
}

// grantAuthority verifies the actual aggregate and installs content-addressed
// per-name authority on the caller's already sorted rows. No SQL summary actor,
// allowed_approver, or mutable source projection authorizes an aggregate.
// Release may temporarily mask an absent judge name in the chain callback, so
// the complete policy pass can find a permanent failure behind that absence.
func (m *Machine) grantAuthority(ctx context.Context, grantID string, set *policy.Set, granted []requestedSecret, tolerateUnserved bool) (string, bool, error) {
	var mode, recordID, aggregate, decidedBy string
	if err := m.Store.Pool.QueryRow(ctx, `select r.decision_mode,coalesce(r.record_id,''),coalesce(r.aggregate_record_id,''),coalesce(r.decided_by,'') from grants g join requests r on r.id=g.request_id where g.id=$1`, grantID).Scan(&mode, &recordID, &aggregate, &decidedBy); err != nil {
		return "", false, err
	}
	keyed := mode == "per-key"
	for i := range granted {
		granted[i].actor = decidedBy
	}
	if recordID == "" {
		if keyed {
			return "", true, ErrGrantChainInvalid
		}
		return "", false, nil
	}
	if m.Chain == nil {
		return recordID, keyed, ErrGrantChainInvalid
	}
	chain := *m.Chain
	if set != nil {
		chain.JudgeSeconds = func(name string) (uint32, bool) {
			if _, served := set.Secrets[name]; tolerateUnserved && !served {
				return uint32(policy.MaxJudgeGrant / time.Second), true
			}
			return set.JudgeSeconds(name)
		}
	}
	var err error
	if keyed {
		if aggregate == "" {
			return recordID, true, ErrGrantChainInvalid
		}
		var verified record.VerifiedAggregate
		verified, err = chain.VerifyAggregate(ctx, aggregate)
		if err == nil || errors.Is(err, record.ErrApproverNotAdmittedNow) {
			if verified.Record.Parent != recordID || len(verified.Parent.Keys) != len(granted) {
				return recordID, true, ErrGrantChainInvalid
			}
			approved, automatic := 0, 0
			for i, b := range verified.Parent.Keys {
				if granted[i].name != b.Name || granted[i].decision != b.Decision {
					return recordID, true, ErrGrantChainInvalid
				}
				var a record.FrozenAuthority
				actor := ""
				if b.Decision == policy.Approval {
					k := verified.Keys[approved]
					approved++
					a, actor = k.Scoped.Authority, actorLogin(k.Event.Actor)
				} else {
					a = verified.Record.Automatic[automatic].Authority
					automatic++
				}
				g := requestedOfKey(KeyDecisionState{Name: b.Name, Decision: b.Decision, Authority: a})
				g.actor, g.scoped, g.approver = actor, true, b.Approver
				granted[i] = g
			}
		}
	} else {
		var body record.Body
		body, err = chain.Verify(ctx, recordID)
		if err == nil {
			for i := range granted {
				granted[i].approver = body.Approver
			}
		}
	}
	return recordID, keyed, grantChainError(err)
}

func grantChainError(err error) error {
	if errors.Is(err, record.ErrApproverNotAdmittedNow) {
		return fmt.Errorf("%w: %w", ErrGrantNotLive, err)
	}
	if errors.Is(err, record.ErrChainBroken) {
		return fmt.Errorf("%w: %w", ErrGrantChainInvalid, err)
	}
	return err
}

func frozenReachAllowed(set *policy.Set, g requestedSecret, actor string) error {
	if _, served := set.Secrets[g.name]; !served {
		return noLongerServed(g.name)
	}
	if set.Secrets[g.name].ProfileDigest != g.profileDigest {
		return profileChanged(set, g.name, actor)
	}
	if lost := kindLost(set.ProxyRules(), g.name, g.kind); lost != nil {
		return kindNarrowed(g.name, lost)
	}
	return checkTarget(set, []string{g.name}, g.target)
}

// checkGrantedAuthority examines every name against one snapshot. Permanent
// loss wins over temporary absence or stale requester groups, in either order.
func (m *Machine) checkGrantedAuthority(ctx context.Context, tx *fencedTx, grantID string, set *policy.Set, granted []requestedSecret, lifetime *int, requester policy.Requester, recheck bool) error {
	refusal, permanent := grantedAuthorityError(set, m.sourceRule(), granted, lifetime, requester, recheck, m.Groups)
	if permanent {
		return m.endGrant(ctx, tx, grantID, refusal)
	}
	return refusal
}

// grantedAuthorityError is checkGrantedAuthority's pass over granted under set, in memory: it
// answers the refusal and whether it ends the grant for good, performs no I/O and ends no row.
func grantedAuthorityError(set *policy.Set, sources sourceRule, granted []requestedSecret, lifetime *int, requester policy.Requester, recheck bool, groups record.Groups) (error, bool) {
	var paused error
	for _, g := range granted {
		if _, served := set.Secrets[g.name]; !served {
			if paused == nil {
				paused = noLongerServed(g.name)
			}
			continue
		}
		_, judged := record.JudgeLogin(g.actor)
		if !judged && g.actor != "" && g.approver != "" {
			if err := record.CheckDecider(record.KindAgentSecret, g.approver, "", g.actor, groups); err != nil {
				if errors.Is(err, record.ErrApproverNotAdmittedNow) {
					if paused == nil {
						paused = fmt.Errorf("%w: %w", ErrGrantNotLive, err)
					}
				} else {
					return fmt.Errorf("%w: %w", ErrGrantChainInvalid, err), g.scoped
				}
			}
		}
		if recheck || g.scoped {
			if g.scoped && judged && set.Withholds(requester, g.name) {
				return fmt.Errorf("%w: the judge has no authority over withheld key %s", ErrGrantNotLive, g.name), true
			}
			err := stillAllowed(set, sources, g.name, g.source, g.decision, g.actor, lifetime, requester)
			if err != nil {
				permanent := errors.Is(err, errSourceMoved) || errors.Is(err, errRequesterNotListed) || errors.Is(err, errJudgedAdminSecret) || errors.Is(err, errProjectNotNamed) || errors.Is(err, errJudgeAuthority)
				if g.scoped && perKeyRefusalEnds(set, g.name, err) {
					permanent = true
				}
				if permanent {
					return err, true
				}
				if paused == nil {
					paused = err
				}
			}
			if limit, over := overMaxGrant(set, g.name, lifetime); over {
				return fmt.Errorf("%w: %w: %s now allows grants of at most %s", ErrGrantNotLive, ErrGrantRequiresLifetime, g.name, limit), true
			}
		}
		if err := frozenReachAllowed(set, g, g.actor); err != nil {
			return err, true
		}
	}
	return paused, false
}

var errJudgeAuthority = errors.New("judge tier or max-grant no longer admits the grant")

// perKeyRefusalEnds reports whether err, the refusal of key name of a per-key decision under set,
// the policy as it stands, ends that decision for good, so that restoring what it refused never
// revives it: a release ends a per-key grant on it (grantedAuthorityError), and the final grant of
// a per-key request denies the request on it (finalizeKeysTx). Such a refusal is one of the key's
// authority: a grant the policy no longer keeps live (ErrGrantNotLive), a decider or a decision
// the policy no longer admits (record.ErrNotApprover, and a group that does not list the decider
// now: record.ApproverNotAdmittedError), the policy's own denial (*policyDenial), a target the
// key's profile refuses (ErrTargetRefused) and a lifetime past the key's max-grant
// (ErrGrantRequiresLifetime). Four causes a fresh read can lift pause both instead: a name set
// does not serve, a requesters group the broker has not read (ErrRequestersGroupUnread), a group
// approver that cannot say its decider is a member now (record.ErrApproverNotAdmittedNow), and a
// read of Dispatch that failed, which is none of those refusals. No other error ends anything
// either: a keyed transaction's retry (errKeyRetry), or a database's failure.
func perKeyRefusalEnds(set *policy.Set, name string, err error) bool {
	if _, served := set.Secrets[name]; !served || errors.Is(err, ErrRequestersGroupUnread) || errors.Is(err, record.ErrApproverNotAdmittedNow) {
		return false
	}
	var denied *policyDenial
	var lapse record.ApproverNotAdmittedError
	return errors.Is(err, ErrGrantNotLive) || errors.Is(err, record.ErrNotApprover) || errors.As(err, &lapse) ||
		errors.As(err, &denied) || errors.Is(err, ErrTargetRefused) || errors.Is(err, ErrGrantRequiresLifetime)
}
