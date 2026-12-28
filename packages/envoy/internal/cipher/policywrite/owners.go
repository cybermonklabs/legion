package policywrite

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// itemOwners is every owner a change of one item needs the word of: the owner of each credential the
// item concerns, before the change and after it. Both sides are read, so handing a credential to
// another owner waits for that owner, as a move does. What a policy covers is read from its text on
// each side (credentialsOf), so the owner of a credential added since the policy was written is one.
func (s *Service) itemOwners(p *proposal, key policyrev.RowKey) []string {
	sides := []index{rowIndex(p.base), rowIndex(p.next)}
	var owners []string
	for _, concerned := range sides {
		for _, name := range concerned.credentialsOf(key) {
			for _, held := range sides {
				if row, ok := held.credentials[name]; ok {
					owners = append(owners, row.Attributes.Owner)
				}
			}
		}
	}
	for i, owner := range owners {
		owners[i] = record.CanonicalLogin(strings.TrimSpace(owner))
	}
	slices.Sort(owners)
	return slices.Compact(slices.DeleteFunc(owners, func(owner string) bool { return owner == "" }))
}

// ownersWaiting is the owners whose approval a change still needs: the owners of its items, less
// the ones its author is, less the ones who have approved the report it carries. A group's
// member counts as that group, read live, both as the author and as an approver.
//
// Two items needing one owner collapse to one wait, and one approval covers every item of that
// change that owner is asked about. That is deliberate: the store keys approvals (change_id, owner), so a
// per-item approval has nowhere to live, and an approval records the report hash, which covers every item
// of the change and each answer that it alters rather than one row of it. The owner is shown the whole
// change, so the collapse matches what they are asked and what is recorded.
//
// It becomes wrong the moment one person can hold two distinct roles over one change — a target's
// approval beside an owner's — because then one approval would answer two questions that were
// never asked together. The store's key is what has to change first: until policy_change_approvals
// is keyed by the item and the role as well as the owner, keying the wait that way here would
// promise an approval the store cannot hold.
func (s *Service) ownersWaiting(ctx context.Context, p *proposal, approvals []store.PolicyChangeApproval, reportHash string) ([]string, error) {
	groups, err := s.groups(ctx)
	if err != nil {
		return nil, err
	}
	author := record.CanonicalLogin(p.change.Author)
	var waiting []string
	for _, key := range p.items {
		for _, owner := range s.itemOwners(p, key) {
			// Each owner of a pending change is read here, a group the deployment lists nowhere
			// included: the author may be a member of it, and so may an approver.
			admits, err := s.ownerAdmits(ctx, groups, owner, author)
			if err != nil {
				return nil, err
			}
			if admits {
				continue
			}
			approved := false
			for _, a := range approvals {
				if record.CanonicalLogin(a.Owner) != owner || a.ReportHash != reportHash {
					continue
				}
				admits, err := s.ownerAdmits(ctx, groups, owner, record.CanonicalLogin(a.Approver))
				if err != nil {
					return nil, err
				}
				if admits {
					approved = true
					break
				}
			}
			if approved {
				continue
			}
			waiting = append(waiting, owner)
		}
	}
	slices.Sort(waiting)
	return slices.Compact(waiting), nil
}

// approved refuses a change that still waits for an owner. It runs again inside the apply
// transaction, under the head's lock, so an approver who left an owning group after approving
// does not carry the change: the membership is read there, not when the approval was recorded.
func (s *Service) approved(ctx context.Context, p *proposal, approvals []store.PolicyChangeApproval, reportHash string) error {
	if s.hooks.ApplyWithoutApprovals {
		return nil
	}
	waiting, err := s.ownersWaiting(ctx, p, approvals, reportHash)
	if err != nil {
		return err
	}
	if len(waiting) == 0 {
		return nil
	}
	return &Refusal{Status: http.StatusConflict, Code: "POLICY_OWNERS_WAITING",
		Detail: "this change waits for " + strings.Join(waiting, ", "), Items: waiting}
}
