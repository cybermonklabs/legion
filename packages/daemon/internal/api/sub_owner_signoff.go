package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (s *server) signOffGrant(w http.ResponseWriter, r *http.Request, grantID, issue string) (credential.Grant, record.Issue, bool) {
	grant, ok := s.redeem(w, r, grantID)
	if !ok {
		return credential.Grant{}, record.Issue{}, false
	}
	if !grant.Controller && grant.Role == claim.RoleSubOwner {
		if grant.Issue != issue {
			s.writeRefusal(w, r, intake.IssueOutsideTree(issue, grant.Claim, "sign_off"))
			return credential.Grant{}, record.Issue{}, false
		}
		recorded, err := store.ReadOnly(r.Context(), s.pool, "read the sub-owner's issue", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
			return s.records.Issue(ctx, tx, issue)
		})
		if err != nil {
			s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "Could not read the issue to sign off.")
			return credential.Grant{}, record.Issue{}, false
		}
		if s.notRecorded(w, r, recorded) {
			return credential.Grant{}, record.Issue{}, false
		}
		return grant, *recorded, true
	}
	if !s.requireArchitectGrant(w, r, grant) {
		return credential.Grant{}, record.Issue{}, false
	}
	recorded, owned, err := s.ownedIssue(r.Context(), issue, grant.Claim)
	if s.notOwned(w, r, recorded, owned, err) || s.notRecorded(w, r, recorded) || !s.architectOwns(w, r, grant, *recorded, "sign_off") {
		return credential.Grant{}, record.Issue{}, false
	}
	return grant, *recorded, true
}

func (s *server) signOffTaskOwner(w http.ResponseWriter, r *http.Request, grant credential.Grant, issue record.Issue, task string) bool {
	stored, err := s.planInForce(r.Context(), issue.Key, issue.Generation)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "Could not read the owner of the task to sign off.")
		return false
	}
	if _, found := stored.TaskOf(task); found {
		owner, err := record.TaskOwnerClaim(issue.Project, issue, stored, task)
		_, agent, _ := owner.Cut()
		if err == nil && (grant.Role == claim.RoleSubOwner || claim.IsSubOwnerAgent(agent)) {
			if owner == grant.Claim {
				return true
			}
			s.writeRefusal(w, r, intake.SignOffNotTaskOwner(issue.Key, task))
			return false
		}
	}
	if grant.Role == claim.RoleSubOwner {
		s.writeRefusal(w, r, intake.SignOffNotTaskOwner(issue.Key, task))
		return false
	}
	return true
}
