package issues

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/legionkit"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/apiform"
	"net/http"
	"slices"
)

const (
	issueRoleHolderOrderText = "holders, Legion's six roles in workflow order and then each other role, a " +
		"role the issue's plan defines, by name, [] when no session "
	issueRoleHoldersText     = issueRoleHolderOrderText + "holds a role"
	seenIssueRoleHoldersText = issueRoleHolderOrderText + "that the caller may see holds a role"
)

const issueRoleHolderRevisionText = "revision, the fold's revision: 0 for a fold that no write changed, and " +
	"one more for each write that changed its pairs since, through any route and from any build; while a " +
	"build of Dispatch that rewrites every pair on each write serves beside this one, its write of the " +
	"stored pairs raises the revision by one too"

func (s *Server) putIssueRoleHoldersV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[issueRoleHoldersInput](r)
	putIssueRoleHoldersFrom(s.Server, w, r, body.asSetInput(), body.ExpectedRevision, v1RoleHolderShape)
}

func (s *Server) putIssueRoleHolderSessionSet(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[legionkit.IssueRoleHolderSetInput](r)
	putIssueRoleHoldersFrom(s.Server, w, r, body, nil, sessionRoleHolderShape)
}

func roleHolderSetUnchanged[A any](ctx context.Context, s *core.Server, key string, sent legionkit.IssueRoleHolderSetInput, daemonProven bool, shape roleHolderShape[A]) (bool, A, error) {
	var zero A
	tx, err := s.Deps.Store.Pool.Snapshot(ctx)
	if err != nil {
		return false, zero, err
	}
	defer tx.Rollback(ctx)
	storedSession, revision, found, err := legionkit.ReadIssueRoleHolderSetRevised(ctx, tx, key)
	if err != nil || !found {
		return false, zero, err
	}
	if !apiform.ChangesNothing(sent.Sorted(), storedSession.AsInput(sent.Actor), apiform.NoSetterRecorded, "") {
		return false, zero, nil
	}
	if slices.ContainsFunc(storedSession.Holders, func(holder legionkit.IssueRoleHolderSetRecord) bool {
		return holder.DaemonProven != daemonProven
	}) {
		return false, zero, nil
	}
	return true, shape.answer(storedSession, revision), nil
}
