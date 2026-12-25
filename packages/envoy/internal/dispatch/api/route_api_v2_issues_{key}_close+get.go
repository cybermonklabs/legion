package api

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/close", Auth: authAny, Versions: onlyV2, Sight: sightPath,
		Read: readNoHistoryNoted("Like the results read, a writer's read of approved checks may store GitHub evidence, including pull request heads, " +
			"branch comparisons, completed commit pull claims, and attribution and pull_request.finalized events. A read-only caller does not persist that evidence. " +
			"The GitHub client may record rate limits for either caller."),
		Description: "Read what blocks the issue's verified close now (POST /api/v2/issues/{key}/close) and how it closed. " +
			"The answer is {issue, revision, state, blockers, disposition, request}: revision is the issue's last_seq; state is open " +
			"or closed; blockers lists, for an open issue, each rule of the verified close that refuses it now, in the route's order, " +
			"as {rule, keys, count}, where keys names only what the reader may read and count counts all it found. A delivery blocker for " +
			"planned merges lists undelivered task IDs in keys. Standing check verdicts for the approved Verification version are read " +
			"before the database snapshot used for the other close facts. Disposition is " +
			"verified or ordinary for a closed issue, as its newest issue.closed marks it (ordinary where it marks none), and null " +
			"for an open one; request is the record of the issue's newest close request, its reason naming only the issues the " +
			"reader may read, or null where it has none. 404 ISSUE_NOT_FOUND.",
		Handler: s.readIssueClose, Resource: "close", Kind: kindSingleton, Key: "{key}",
		Shape:     routeShape{Status: http.StatusOK, Response: issueCloseState{}},
		NoCommand: "program-only:verified-close",
		Refusals:  []apicode.Refusal{undeclaredKeyRefusal, issueMissingRefusal},
	}
})

func (s *server) readIssueClose(w http.ResponseWriter, r *http.Request) {
	ctx, key := r.Context(), r.PathValue("key")
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, key) {
		return
	}
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var status string
	if err := pool.QueryRow(ctx, `select status from issues where key = $1`, key).Scan(&status); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var checks []displaymodel.CheckBlock
	if status != "done" {
		if checks, err = s.readCloseChecks(ctx, key, true); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	answer := issueCloseState{Issue: key, Blockers: []issueCloseBlocker{}}
	sees := closeSight(ctx)
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		issue := model.Issue{Key: key}
		if err := tx.QueryRow(ctx, `select project_key, status, last_seq from issues where key = $1`, key).
			Scan(&issue.Project, &issue.Status, &issue.LastSeq); err != nil {
			return err
		}
		answer.Revision = int64(issue.LastSeq)
		if issue.Status == "done" {
			answer.State = "closed"
			disposition := model.IssueCloseOrdinary
			err := tx.QueryRow(ctx, `select coalesce(payload->'close'->>'disposition', $2) from events
				where issue_key = $1 and type = 'issue.closed' order by seq desc limit 1`, key, model.IssueCloseOrdinary).Scan(&disposition)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			answer.Disposition = &disposition
		} else {
			answer.State = "open"
			blocks, err := closeBlockers(ctx, tx, issue, checks, sees)
			if err != nil {
				return err
			}
			for _, block := range blocks {
				answer.Blockers = append(answer.Blockers, block.blocker())
			}
		}
		request, err := readNewestCloseRecord(ctx, tx, key)
		if request != nil {
			read := readerCloseRecord(*request, sees)
			answer.Request = &read
		}
		return err
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}
