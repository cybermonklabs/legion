package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/specquery"
)

type requirementsQuery struct {
	Revision        string `query:"revision"`
	CompleteTargets bool   `query:"complete_targets"`
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/requirements", Auth: authAny, Versions: onlyV2,
		Sight: sightPath, ProjectOf: projectPathIssue, Read: readNoHistory,
		ReadBoundLogin: true,
		Description:    "Read the settled and proposed requirements with their sources, shaping decisions, checks and newest results. The digest covers settled nodes. Supply revision to read the answer saved for review. An unsaved revision returns 404 SNAPSHOT_NOT_STORED. Use complete_targets=true when validating a basis for the issue's checks. If any check target cannot be read, the answer is 404 ISSUE_NOT_FOUND.",
		Handler:        s.readRequirements, Resource: "requirements", Kind: kindReport,
		Query: requirementsQuery{}, Shape: routeShape{Status: http.StatusOK, Response: specquery.Answer{}},
		Refusals: []apicode.Refusal{
			{Condition: apicode.ConversationOperationInvalid, Code: apicode.NodeOperationInput},
			{Condition: apicode.SnapshotMissing, Code: apicode.SnapshotNotStored},
			issueMissingRefusal,
		},
	}
})

func (s *server) readRequirements(w http.ResponseWriter, r *http.Request) {
	reader, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	ctx, issue := r.Context(), r.PathValue("key")
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	query := v2Query[requirementsQuery](r)
	var answer specquery.Answer
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		viewer, err := access.Resolve(ctx, tx, reader)
		if err != nil {
			return err
		}
		var project string
		err = tx.QueryRow(ctx, `select project_key from issues where key=$1`, issue).Scan(&project)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !viewerReads(viewer, project) {
			return errorf(apicode.IssueNotFound, "no issue %q", issue)
		}
		if err != nil {
			return err
		}
		if r.URL.Query().Has("revision") {
			revision, err := strconv.ParseInt(query.Revision, 10, 64)
			if err != nil || revision < 0 {
				return errorf(apicode.NodeOperationInput, "revision must be a nonnegative integer")
			}
			saved, err := specquery.Stored(ctx, tx, issue, revision)
			if errors.Is(err, pgx.ErrNoRows) {
				return errorf(apicode.SnapshotNotStored, "no snapshot of %s was stored at revision %d", issue, revision)
			}
			if err != nil {
				return err
			}
			if err := json.Unmarshal(saved.Payload, &answer); err != nil {
				return err
			}
		} else {
			answer, err = specquery.Current(ctx, tx, issue)
			if err != nil {
				return err
			}
		}
		hiddenCheckTarget := answer.Restrict(func(project string) bool { return viewerReads(viewer, project) })
		if query.CompleteTargets && hiddenCheckTarget {
			return errorf(apicode.IssueNotFound, "no issue %q", issue)
		}
		return nil
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}
