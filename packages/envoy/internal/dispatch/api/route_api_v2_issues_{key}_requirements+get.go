package api

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/specanswer"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/requirements", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Read:  readNoHistory,
		Description: "The issue's spec as its requirement and check nodes: requirements, its settled and proposed requirement " +
			"nodes in the spec query's order (by their parent's creation time, the parent's id, their rank, then their id), " +
			"each with its address, state, text, rank and values; its parent's address, kind, author and words (a comment's " +
			"or a message's body, an ask's question, a constraint's standing text, a requirement's text); decisions, the " +
			"addresses of the nodes whose shaped names it; and checks, the check nodes that serve it first, each with its " +
			"address, state, text, values, serves and result, its newest result, null while no result names a check node. " +
			"checks beside requirements holds a check that serves none of them, which the store's rules leave empty. " +
			"revision is the issue's spec revision, which every write that changes this answer advances in its own " +
			"transaction, 0 where no requirement or check was ever written on the issue; digest is the lower-case hex " +
			"sha256 of the canonical record of the settled nodes alone, under definition. A proposal, a parent's words and a " +
			"decision advance the revision and leave the digest. revision=<n> answers the stored snapshot of " +
			"that revision, which an approval request or a review recorded and which never changes, as it was stored; a " +
			"revision none recorded is 404 SNAPSHOT_NOT_STORED. 404 ISSUE_NOT_FOUND.",
		Handler:  s.getIssueRequirementsV2,
		Resource: "requirements", Kind: kindReport,
		Query: issueRequirementsV2Query{},
		Shape: routeShape{Status: http.StatusOK, Response: specanswer.Answer{}},
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal,
			{Condition: apicode.SpecSnapshotMissing, Code: apicode.SnapshotNotStored},
		},
	}
})

type issueRequirementsV2Query struct {
	Revision *int64 `query:"revision" min:"0"`
}

func (s *server) getIssueRequirementsV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	query := v2Query[issueRequirementsV2Query](r)
	ctx := r.Context()
	if query.Revision != nil {
		stored, found, err := specanswer.ReadSnapshot(ctx, s.deps.Store.Pool, key, *query.Revision)
		if err == nil && !found {
			err = errorf(apicode.SnapshotNotStored, "no snapshot of %s at revision %d is stored: only an approval request or a review records one", key, *query.Revision)
		}
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, stored.Answer)
		return
	}
	var answer specanswer.Answer
	if err := pgx.BeginTxFunc(ctx, s.deps.Store.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		answer, _, err = specanswer.ReadAnswer(ctx, tx, key)
		return err
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}
