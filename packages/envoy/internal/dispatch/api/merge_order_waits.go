package api

// merge_order_waits.go serves GET /api/v1/projects/{key}/merge-window/issue-waits: each issue of a
// project that holds a merge order, as the merge window last posted it
// (delivery.ReadProjectMergeWaits; dispatch://INFRA-6597, "Receipt reads and one architect
// notice"). It reads PostgreSQL alone, never the window, GitHub or a daemon. Its one transport
// consumer is the Legion daemon's whole state, which shows the waits for display and decides
// nothing by them.

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// mergeWindowIssueWaits is GET /api/v1/projects/{key}/merge-window/issue-waits: the project, and
// the merge waits of each of its open issues that holds a merge_after link or a receipt, sorted by
// key, [] where none does.
type mergeWindowIssueWaits struct {
	Project string                     `json:"project"`
	Issues  []delivery.IssueMergeWaits `json:"issues"`
}

// getMergeWindowIssueWaits answers the route for any authenticated caller that may read the
// project. Its reads are one read-only, repeatable-read transaction, so the project check, each
// issue's merge order, its pull request heads and its receipts answer one moment.
func (s *server) getMergeWindowIssueWaits(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	project := r.PathValue("key")
	answer, err := s.readMergeWindowIssueWaits(r, project)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

// readMergeWindowIssueWaits is the route's body for project, after the project check
// (refuseHiddenProject).
func (s *server) readMergeWindowIssueWaits(r *http.Request, project string) (mergeWindowIssueWaits, error) {
	ctx := r.Context()
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return mergeWindowIssueWaits{}, err
	}
	defer tx.Rollback(ctx)
	if err := s.refuseHiddenProject(ctx, r, tx, project); err != nil {
		return mergeWindowIssueWaits{}, err
	}
	issues, err := delivery.ReadProjectMergeWaits(ctx, tx, project)
	if err != nil {
		return mergeWindowIssueWaits{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return mergeWindowIssueWaits{}, err
	}
	return mergeWindowIssueWaits{Project: project, Issues: issues}, nil
}

// refuseHiddenProject answers 404 PROJECT_NOT_FOUND (errProjectNotFound) for a key no project
// holds, and for a private project that the request's credential, naming one other project, may
// not see (access.CredentialCovers): one answer for both, so such a caller cannot tell a private
// project from one that does not exist, as the going POST answers it (createGoingRequest). A
// credential that names no project reads every project, as every other project read does.
func (s *server) refuseHiddenProject(ctx context.Context, r *http.Request, q queryer, project string) error {
	private, found, err := projectVisibility(ctx, q, project)
	if err != nil {
		return err
	}
	if !found {
		return errProjectNotFound()
	}
	if covers, scoped := s.callerProject(r); scoped && !access.CredentialCovers(access.Credential{Listed: []string{covers}}, project, private) {
		return errProjectNotFound()
	}
	return nil
}
