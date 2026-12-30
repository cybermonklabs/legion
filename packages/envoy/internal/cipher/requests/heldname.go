package requests

import (
	"errors"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// HeldName is one name of a live grant, as the grant's request recorded it.
type HeldName struct {
	Name          string
	Source        string // request_secrets.source
	Decision      string // request_secrets.decision
	ProfileDigest string // request_secrets.airlock_digest
	Kind          []byte // request_secrets.airlock_kind
	// GitHubAppField and GitHubAppReadOnly are requestedSecret's: a request made with a github_app field.
	GitHubAppField    bool
	GitHubAppReadOnly *bool
	Target            record.Target // request_secrets.target_account and target_repositories, zero where it names none
	DecidedBy         string        // requests.decided_by, "" where nobody decided
	Lifetime          *int          // the seconds that were signed, nil for a grant until its session ends
}

// DecisionKind is how the name was granted: automatic, or by who decided the request, the model judge or a
// person. The row alone says it, whatever today's policy would answer.
func (h HeldName) DecisionKind() string {
	if h.Decision == policy.Automatic {
		return policy.Automatic
	}
	if _, judged := record.JudgeLogin(h.DecidedBy); judged {
		return "judge"
	}
	return "person"
}

// GitHubAppFieldNarrows reports whether the github_app field may be served as served, a profile of source:
// gitHubAppServable, for the policy gate (policygate), which asks it of a profile of today's set and of one
// that it builds from the converted rows.
func GitHubAppFieldNarrows(served policy.Secret, source string) bool {
	return gitHubAppServable(served, source)
}

// HeldAnswer is what a release of a held name comes to under one policy.
type HeldAnswer struct {
	// Ended is a grant that its next release ends, or never answers, whatever the policy says of the
	// name: the name's source, profile or kind is not the one that was granted, or the judge that decided it
	// decides it no more.
	Ended bool
	// Released is whether the policy lets the name be released.
	Released bool
}

// AnswersHeldName is what a release of h to requester comes to under set, as far as the policy, the
// profiles and the settings decide it: the checks that checkRelease and narrowedRelease make, asked of
// themselves. What it leaves out does not depend on the policy, and is taken to hold: the grant and its
// session are live, the record's chain verifies but for the judge's part, which is asked below, and the
// release names the target the grant has. The policy gate (policygate)
// compares it with the converted policy, on a Machine that holds the two source prefixes and the
// GitHubAppField settings alone, so no check it calls may read more of m.
func (m *Machine) AnswersHeldName(set *policy.Set, h HeldName, requester policy.Requester) (HeldAnswer, error) {
	served, ok := set.Secrets[h.Name]
	if !ok {
		// First, since a name that is served no more has no fingerprint either: it stops the grant and
		// does not end it (noLongerServed).
		return HeldAnswer{}, nil
	}
	kind, err := kindReachOf(h.Kind)
	if err != nil {
		return HeldAnswer{}, err
	}
	switch {
	case !m.sourceRule().counts(h.Source, served.Source),
		served.ProfileDigest != h.ProfileDigest,
		kindLost(set.ProxyRules(), h.Name, kind) != nil,
		h.GitHubAppField && h.GitHubAppReadOnly == nil:
		return HeldAnswer{Ended: true}, nil
	case h.DecisionKind() == "judge" && judgeStillDecides(set, h.Name, h.Lifetime) != nil:
		// The chain check ends such a grant before the policy is asked (verifyChain, record.MayJudge), also
		// where the policy would now serve this requester at once.
		return HeldAnswer{Ended: true}, nil
	}
	err = stillAllowed(set, m.sourceRule(), h.Name, h.Source, h.Decision, h.DecidedBy, h.Lifetime, requester)
	if err == nil {
		if _, over := OverMaxGrant(set, h.Name, h.Lifetime); over {
			return HeldAnswer{}, nil
		}
		if h.GitHubAppField {
			_, err = m.narrowedSource(set, h.Name, requester, "")
		}
	}
	switch {
	case err == nil:
		return HeldAnswer{Released: true}, nil
	case errors.Is(err, ErrGrantNotLive), errors.Is(err, ErrGitHubAppFieldRefused):
		if groupLeavesOpen(set, h, requester) {
			return HeldAnswer{}, errHeldGroupUnread
		}
		return HeldAnswer{}, nil
	}
	return HeldAnswer{}, err
}

// errHeldGroupUnread is AnswersHeldName's error for a refusal that a group which was not read freshly can
// change: the release refuses the grant and leaves it live until the group is read.
var errHeldGroupUnread = errors.New("a group that the policy names was not read")

// groupLeavesOpen is whether such a group can be why set refuses h: one of the name's requesters, or the
// group that owns the App, which serves its members at once and approves for the others.
func groupLeavesOpen(set *policy.Set, h HeldName, requester policy.Requester) bool {
	d, err := set.Evaluate(h.Name, requester)
	switch {
	case err != nil:
		return false
	case d.Outcome == policy.Deny:
		return d.Reason == policy.ReasonRequesterGroupUnread
	case d.Outcome != policy.Approval:
		return false
	case h.DecisionKind() != "person" && (set.Secrets[h.Name].Tier != policy.TierAgent || requester.Operator == "" || set.Withholds(requester, h.Name)):
		return false // The name needs an approval whatever the group says.
	}
	_, _, fresh, group := record.GroupStanding(set.Groups(), d.Approver, h.DecidedBy)
	return group && !fresh
}
