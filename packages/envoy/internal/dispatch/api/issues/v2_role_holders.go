package issues

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
)

const issueRoleHoldersText = "holders, Legion's six roles in workflow order and then each other role, a " +
	"role the issue's plan defines, by name, [] when no session holds a role"

const issueRoleHolderRevisionText = "revision, the fold's revision: 0 for a fold that no write changed, and " +
	"one more for each write that changed its pairs since, through any route and from any build; while a " +
	"build of Dispatch that rewrites every pair on each write serves beside this one, its write of the " +
	"stored pairs raises the revision by one too"

func (s *Server) putIssueRoleHoldersV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[issueRoleHoldersInput](r)
	putIssueRoleHoldersFrom(s.Server, w, r, body.asSetInput(), body.ExpectedRevision, v1RoleHolderShape, true)
}

func (s *Server) putIssueRoleHolderSessionSet(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[core.IssueRoleHolderSetInput](r)
	putIssueRoleHoldersFrom(s.Server, w, r, body, nil, sessionRoleHolderShape, true)
}

// authorizeStoredRoleHolders and authorizeStoredRoleHolderSessions are the AuthorizeStoredSuccess
// hooks of the two v2 role-holder rows. A key's answers are kept per person (requestKeyLogin), and
// the keyed layer replays a stored answer before the handler runs, so each hook asks of the
// credential that replays what the write asks (roleHolderPublisher): a stored 200 reaches only a
// credential that proves the daemon session, as the routes promise even on replay.
func (s *Server) authorizeStoredRoleHolders(w http.ResponseWriter, r *http.Request, _ []byte) bool {
	_, ok := s.roleHolderPublisher(w, r, core.V2Body[issueRoleHoldersInput](r).Actor)
	return ok
}

func (s *Server) authorizeStoredRoleHolderSessions(w http.ResponseWriter, r *http.Request, _ []byte) bool {
	_, ok := s.roleHolderPublisher(w, r, core.V2Body[core.IssueRoleHolderSetInput](r).Actor)
	return ok
}

func roleHolderSetUnchanged[A any](ctx context.Context, s *core.Server, key string, sent core.IssueRoleHolderSetInput, daemonProven bool, shape roleHolderShape[A]) (bool, A, error) {
	var zero A
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return false, zero, err
	}
	defer tx.Rollback(ctx)
	storedSession, revision, found, err := core.ReadIssueRoleHolderSetRevised(ctx, tx, key)
	if err != nil || !found {
		return false, zero, err
	}
	if !apiform.ChangesNothing(sent.Sorted(), storedSession.AsInput(sent.Actor), apiform.NoSetterRecorded, "") {
		return false, zero, nil
	}
	if slices.ContainsFunc(storedSession.Holders, func(holder core.IssueRoleHolderSetRecord) bool {
		return holder.DaemonProven != daemonProven
	}) {
		return false, zero, nil
	}
	copied, err := readLegacyRoleHolders(ctx, tx, key)
	if err != nil {
		return false, zero, err
	}
	fold := foldRoleHolders(storedSession.Holders)
	if !sameRoleHolders(copied, fold) {
		return false, zero, nil
	}
	return true, shape.answer(storedSession.Issue, revision, fold, storedSession.Holders), nil
}
