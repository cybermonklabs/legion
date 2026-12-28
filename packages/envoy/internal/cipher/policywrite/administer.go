package policywrite

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// administers is the authority: the author needs administer on every item at the current
// revision, and a new credential row only as created allows. It is the first of two gates, not the
// only one: a change that passes it still waits for the owners of every item it touches
// (ownersWaiting), so administer says who may author a change and ownership says whose word it
// needs before it applies.
//
// The authority is read at the current revision, never at the proposed one: a change cannot be
// the thing that gives its author the authority to make it.
func (s *Service) administers(ctx context.Context, p *proposal) error {
	groups, err := s.groups(ctx)
	if err != nil {
		return err
	}
	author := record.CanonicalLogin(p.change.Author)
	if p.current == nil {
		return fmt.Errorf("the authority is read on the revision the change was made on, which is not compiled")
	}
	if err := s.created(ctx, p, groups, author); err != nil {
		return err
	}
	live := rowIndex(p.base)
	var unadministered []string
	for _, key := range p.items {
		// A credential row this change creates is held to the creation rule, which created has just
		// applied: it is administered by nobody at the current revision, since it is not there yet.
		if key.Item == "credential" {
			if _, held := live.credentials[key.Key]; !held {
				continue
			}
		}
		// Nobody administers the withheld floor, a put no more than a removal: it is the policy
		// every withheld name rests on, and a revision that drops it, or that leaves it refusing
		// nothing, releases every name somebody asked to be held back. An owner of every
		// credential is refused it like anyone else.
		if key.Item == "policy" && key.Key == WithheldFloorID {
			unadministered = append(unadministered, key.Item+" "+key.Key)
			continue
		}
		if !s.administersItem(p.current, p, key, author, groups) {
			unadministered = append(unadministered, key.Item+" "+key.Key)
		}
	}
	if len(unadministered) > 0 {
		return notAdministered("not-administered",
			"you do not administer these items at revision "+policyrev.Head{Revision: p.snapshot.Revision()}.RevisionString(), unadministered...)
	}
	return nil
}

// administersItem reports whether the author holds administer on one item at the current
// revision. A policy and a profile are read on both sides of the change, as their owners are: a
// policy re-scoped onto a credential the author administers must still be administered where it
// stands now, or the change would be the thing that gives its author the authority to make it. Each
// side that holds the item is asked by itself, since a side that covers no credential is nobody's: read
// together with the other, a policy on Cipher's own authority could be written over an owner's policy,
// or taken away by writing one over it.
func (s *Service) administersItem(current *cedarpolicy.Snapshot, p *proposal, key policyrev.RowKey, author string, groups record.Groups) bool {
	if author == "" {
		return false
	}
	live := rowIndex(p.base)
	// A permit written on the profile itself administers it, and so does one on the credential it
	// belongs to, on either side of the change. A name that a credential has too means that credential
	// here, which may be another person's, so such a profile is administered by its own credential alone.
	_, profile := live.profiles[key.Key]
	_, shared := live.credentials[key.Key]
	if key.Item == "profile" && profile && !shared && s.administersName(current, p, key.Key, author, groups) {
		return true
	}
	held := false
	for _, side := range []index{live, rowIndex(p.next)} {
		if !side.holds(key) {
			continue
		}
		held = true
		if key.Item == "policy" {
			// Cipher's own authority is nobody's to give or take, so a policy that decides on it beside
			// credentials is nobody's either, whoever owns every credential.
			if authority, access := confers(side.policies[key.Key]); authority && access {
				return false
			}
		}
		if !s.administersAll(current, p, side.credentialsOf(key), author, groups) {
			return false
		}
	}
	return held
}

// administersAll requires administer on every name, and on at least one: an item that covers no
// credential, such as a policy on Cipher's own authority, is administered by nobody.
func (s *Service) administersAll(current *cedarpolicy.Snapshot, p *proposal, names []string, author string, groups record.Groups) bool {
	if len(names) == 0 {
		return false
	}
	for _, name := range names {
		if !s.administersName(current, p, name, author, groups) {
			return false
		}
	}
	return true
}

// administersName is administer on one credential or profile name: the owner of the credential it
// belongs to, who administers it by being its owner (every credential has one owner, a person or a
// person group), or a principal an administer permit of the current revision admits. The owner is
// read because a new row carries no permit until its owner writes one, and a credential nobody
// could then administer could never be changed again.
func (s *Service) administersName(current *cedarpolicy.Snapshot, p *proposal, name, author string, groups record.Groups) bool {
	for _, owner := range s.ownersOfName(p, name) {
		if ownerIs(groups, owner, author) {
			return true
		}
	}
	// One second, never session-long: every lifetime bound is at least a second, so the authority
	// answer does not turn on the lifetime.
	decision, err := current.Decide("administer", name, policy.Requester{Person: true, Operator: author},
		policy.Lifetime{Seconds: 1}, policy.Target{}, false, groups)
	return err == nil && decision.Kind != ""
}

// ownersOfName is the owner a credential or profile name has at the current revision: the
// credential's own, or the owner of the credential of the profile that name is. A name that is both is
// the credential, as it is for an administer permit (cedarpolicy's Compiled.resource): the profile of a
// name that a superseded credential gave up is another owner's.
//
// It reads the revision the change was made on and never the change's own rows. Reading both
// sides of a policy's scope is right, and makes the gate stricter; reading both sides of an
// owner makes it laxer, because a person who named themselves the owner of a credential they
// have nothing to do with would administer it by saying so — the change becoming the thing that
// gives its author the authority to make it. Who the change would hand the credential to is the
// business of the owners it waits for (itemOwners), which reads both sides on purpose.
func (s *Service) ownersOfName(p *proposal, name string) []string {
	index := rowIndex(p.base)
	credential := name
	if _, held := index.credentials[name]; !held {
		credential = index.profiles[name].Credential
	}
	row, held := index.credentials[credential]
	if !held {
		return nil
	}
	return []string{record.CanonicalLogin(strings.TrimSpace(row.Attributes.Owner))}
}

// mayCreate is the creation rule for one new row: the store holds a secret of its name, the row
// names the owner that secret's owner tag names, and the author is that owner or a member of it.
func (s *Service) mayCreate(ctx context.Context, groups record.Groups, row policyrev.CredentialRow, stored StoredSecret, found bool, author string) (bool, error) {
	tag := record.CanonicalLogin(strings.TrimSpace(stored.Owner))
	if !found || tag != record.CanonicalLogin(strings.TrimSpace(row.Attributes.Owner)) {
		return false, nil
	}
	// The tag may name a group the deployment lists nowhere, which is read here: an owner must
	// never be told they are not one because nobody had read their group.
	return s.ownerAdmits(ctx, groups, tag, author)
}

// created is the creation rule: a credential row that the revision does not hold yet is written by
// the owner the stored secret's own owner tag names, and by nobody else. The row's owner must equal
// that tag, and its author must be the person it names or a member of the group it names, read live.
// A confirmation reads the tag again right before its transaction, and the check under the head's
// lock uses that read (storedSecret), since this rule reads something outside the policy store.
func (s *Service) created(ctx context.Context, p *proposal, groups record.Groups, author string) error {
	if s.hooks.SkipStoredOwnerCheck {
		return nil
	}
	live := rowIndex(p.base)
	var refused []string
	for _, row := range p.change.Put.Credentials {
		if _, held := live.credentials[row.Name]; held {
			continue
		}
		secret, found, err := s.storedSecret(ctx, row.Name)
		if err != nil {
			return fmt.Errorf("read the stored secret of %s: %w", row.Name, err)
		}
		may, err := s.mayCreate(ctx, groups, row, secret, found, author)
		if err != nil {
			return err
		}
		if !may || p.notCreated[row.Name] {
			refused = append(refused, "credential "+row.Name)
		}
	}
	if len(refused) == 0 {
		return nil
	}
	slices.Sort(refused)
	return &Refusal{Status: http.StatusForbidden, Code: "POLICY_NOT_ADMINISTERED", Detail: ReasonCreateNotOwner +
		": a credential's row is written by the owner its secret's owner tag names, with that owner in the row",
		Items: slices.Compact(refused)}
}

// WithheldFloorID is the forbid that holds back every name a person has withheld. The conversion
// writes it, and no change removes it.
const WithheldFloorID = "converted/withheld-floor"
