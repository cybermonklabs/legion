package requests

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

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
					a, actor = k.Scoped.Authority, record.ActorLogin(k.Event.Actor)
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
// Each name's refusal is the one its stages leave (grantedKeyRefusal). One that ends the grant
// ends it whichever name it is, and one that stops the pass, a whole-request grant's decider its
// recorded approver refuses for any cause but a group read too old to say, is the answer where
// the pass meets it, ending nothing. Only where neither comes is the answer the first name's
// refusal that does not end the grant.
func grantedAuthorityError(set *policy.Set, sources sourceRule, granted []requestedSecret, lifetime *int, requester policy.Requester, recheck bool, groups record.Groups) (error, bool) {
	var paused error
	for _, g := range granted {
		refusal, stops := grantedKeyRefusal(set, sources, g, lifetime, requester, recheck, groups)
		if refusal.ends || stops {
			return refusal.err, refusal.ends
		}
		if paused == nil {
			paused = refusal.err
		}
	}
	return paused, false
}

// grantedKeyRefusal is the refusal of g, one name of a grant a release or a reuse re-checks under
// set, and whether it stops the pass over the grant's names there. A name set does not serve has
// that one refusal, which ends a decision the model judge made of a key set refuses for its tags
// (perKeyRefusalEnds) and pauses every other. A served name is read first for its decider's
// standing with its recorded approver, in one look at the groups: a group that cannot say whether
// the decider is a member now pauses it (record.ErrApproverNotAdmittedNow), and every other
// refusal of it ends a per-key grant, and stops a whole-request grant's pass with
// ErrGrantChainInvalid, ending nothing, whatever its other stages and names would answer.
// Otherwise its refusal is the one chooseKeyRefusal picks among that standing and these stages,
// each read under set, in this order: a key of a per-key grant the judge decided that is withheld
// from the session, which ends it; where recheck asks for it or the grant is per-key, the policy's
// own re-check (stillAllowed), which ends the grant where a fresh read cannot lift its refusal,
// and the key's max-grant below lifetime, which ends it; and, for every grant, the reach its
// decision froze (frozenReachAllowed), whose every refusal ends it.
func grantedKeyRefusal(set *policy.Set, sources sourceRule, g requestedSecret, lifetime *int, requester policy.Requester, recheck bool, groups record.Groups) (keyRefusal, bool) {
	if _, served := set.Secrets[g.name]; !served {
		if g.decision == policy.Approval {
			return perKeyRefusalEnds(set, g.name, g.actor, noLongerServed(g.name)), false
		}
		return keyRefusal{err: noLongerServed(g.name)}, false
	}
	_, judged := record.JudgeLogin(g.actor)
	var standing keyRefusal
	if !judged && g.actor != "" && g.approver != "" {
		err := record.CheckDecider(record.KindAgentSecret, g.approver, "", g.actor, groups)
		switch {
		case errors.Is(err, record.ErrApproverNotAdmittedNow):
			standing.err = fmt.Errorf("%w: %w", ErrGrantNotLive, err)
		case err != nil:
			standing = keyRefusal{err: fmt.Errorf("%w: %w", ErrGrantChainInvalid, err), ends: g.scoped}
			if !g.scoped {
				return standing, true
			}
		}
	}
	rechecked := recheck || g.scoped
	return chooseKeyRefusal(
		func() keyRefusal { return standing },
		func() keyRefusal {
			if g.scoped && judged && set.Withholds(requester, g.name) {
				return keyRefusal{err: fmt.Errorf("%w: the judge has no authority over withheld key %s", ErrGrantNotLive, g.name), ends: true}
			}
			return keyRefusal{}
		},
		func() keyRefusal {
			if !rechecked {
				return keyRefusal{}
			}
			err := stillAllowed(set, sources, g.name, g.source, g.decision, g.actor, lifetime, requester)
			if err == nil {
				return keyRefusal{}
			}
			if g.scoped {
				if refusal := perKeyRefusalEnds(set, g.name, g.actor, err); refusal.ends {
					return refusal
				}
			}
			permanent := errors.Is(err, errSourceMoved) || errors.Is(err, errRequesterNotListed) || errors.Is(err, errJudgedAdminSecret) || errors.Is(err, errProjectNotNamed) || errors.Is(err, errJudgeAuthority)
			return keyRefusal{err: err, ends: permanent}
		},
		func() keyRefusal {
			if !rechecked {
				return keyRefusal{}
			}
			if limit, over := overMaxGrant(set, g.name, lifetime); over {
				return keyRefusal{err: fmt.Errorf("%w: %w: %s now allows grants of at most %s", ErrGrantNotLive, ErrGrantRequiresLifetime, g.name, limit), ends: true}
			}
			return keyRefusal{}
		},
		func() keyRefusal {
			return keyRefusal{err: frozenReachAllowed(set, g, g.actor), ends: true}
		},
	), false
}

// keyRefusal is one refusal of a key under the one policy set its check captured: err, nil where
// nothing refuses the key, and whether it ends the key's decision for good, so that restoring what
// it refused never revives that decision.
type keyRefusal struct {
	err  error
	ends bool
}

// consider keeps the first refusal unless a later one ends the key's decision. It reports
// whether the caller must stop, so no stage runs after that ending refusal.
func (chosen *keyRefusal) consider(refusal keyRefusal) bool {
	if refusal.err == nil {
		return false
	}
	if refusal.ends || chosen.err == nil {
		*chosen = refusal
	}
	return refusal.ends
}

// chooseKeyRefusal runs one key's stages in order under the one set its caller captured, choosing
// by consider: the first refusal that ends the key's decision, running no stage after it, or
// otherwise the first refusal a fresh read can lift, or none. So a cause that can pass by itself,
// such as a group the broker has not read in two hours, never hides the same key's refusal that
// cannot, such as a changed profile or a max-grant below the lifetime. A release or reuse
// (grantedKeyRefusal) chooses here; the final grant (finalKeyRefusal) uses consider directly.
func chooseKeyRefusal(stages ...func() keyRefusal) keyRefusal {
	var chosen keyRefusal
	for _, stage := range stages {
		if chosen.consider(stage()) {
			return chosen
		}
	}
	return chosen
}

var errJudgeAuthority = errors.New("judge tier or max-grant no longer admits the grant")

// perKeyRefusalEnds is the refusal err makes of key name under set, the policy as it stands, and
// whether it ends for good the decision of the key that actor recorded; a nil err is no refusal.
// A tag refusal of a key the model judge decided replaces err with the load's reason and detail;
// every other refusal keeps err. Restoring what an ending refusal took away never revives the
// decision: a release or reuse ends its grant (grantedAuthorityError, per-key and whole-request
// judged grants alike), and a final grant denies its request (finalizeKeysTx). A
// refusal that ends is one of the key's authority: a grant the policy no longer keeps live
// (ErrGrantNotLive), a decider or a decision the policy no longer admits (record.ErrNotApprover,
// and a group that does not list the decider now: record.ApproverNotAdmittedError), the policy's
// own denial (*policyDenial), a target the key's profile refuses (ErrTargetRefused), a lifetime
// past the key's max-grant (ErrGrantRequiresLifetime), and, for a key the model judge decided
// (record.JudgeLogin), a name set refuses for a refusal of its tags (policy.Set.TagRefusal), such
// as an admin tag on a judge-tier key: the judge's decision holds only while the key's tags let
// the judge decide it, and only another change of them lifts such a refusal. Four causes pause
// both instead: a name set does not serve for any other cause (one waiting for its value, refused
// for its value or its store, or not listed), and any name set does not serve of a key a person
// decided or the policy gave automatically; a requesters group the broker has not read
// (ErrRequestersGroupUnread); a group approver that cannot say its decider is a member now
// (record.ErrApproverNotAdmittedNow); and a read of Dispatch that failed, which is none of those
// refusals. No other error ends anything either: a keyed transaction's retry (errKeyRetry), or a
// database's failure.
func perKeyRefusalEnds(set *policy.Set, name, actor string, err error) keyRefusal {
	if err == nil {
		return keyRefusal{}
	}
	if _, served := set.Secrets[name]; !served {
		if _, judged := record.JudgeLogin(actor); judged {
			if refusal, refused := set.TagRefusal(name); refused {
				why := refusal.Reason
				if refusal.Detail != "" {
					why += ": " + refusal.Detail
				}
				return keyRefusal{err: fmt.Errorf("%w: the policy load refuses %s's tags (%s)", ErrGrantNotLive, name, why), ends: true}
			}
		}
		return keyRefusal{err: err}
	}
	if errors.Is(err, ErrRequestersGroupUnread) || errors.Is(err, record.ErrApproverNotAdmittedNow) {
		return keyRefusal{err: err}
	}
	var denied *policyDenial
	var lapse record.ApproverNotAdmittedError
	return keyRefusal{err: err, ends: errors.Is(err, ErrGrantNotLive) || errors.Is(err, record.ErrNotApprover) || errors.As(err, &lapse) ||
		errors.As(err, &denied) || errors.Is(err, ErrTargetRefused) || errors.Is(err, ErrGrantRequiresLifetime)}
}
