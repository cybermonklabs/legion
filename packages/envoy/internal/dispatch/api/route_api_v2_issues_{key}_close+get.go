package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/close", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2, Sight: sightPath,
		Read: readNoHistoryNoted("The GitHub client may record rate limits. Reading the live Verification document may queue compaction."),
		Description: "Read what blocks the issue's verified close now (POST /api/v2/issues/{key}/close) and how it closed. " +
			"The answer is {issue, revision, state, blockers, disposition, close_request_id, request, winning_request}: revision is the issue's last_seq; state is open " +
			"or closed; blockers lists, for an open issue, each rule of the verified close that refuses it now, in the route's order, " +
			"as {rule, keys, count}, where keys names only what the reader may read and count counts all it found. A delivery blocker " +
			"lists the IDs of undelivered tasks that merge separately, or else the merged pull requests (owner/repo#N) with no " +
			"recorded merge commit into the default branch, or nothing when nothing merged and no check can deliver document-only " +
			"work. A check blocker lists check block IDs, and the generated production check's task key where that check holds " +
			"the close. " + closeVerificationDescription +
			"Dispatch computes the standing check verdicts and checks their inputs in the snapshot used for the other close facts. " +
			"Repeated changes give 503 ISSUE_CHECKS_CHANGED. If every blocker is a check that can change without a new issue revision " +
			"and Dispatch could not read one, the read gives 503 ISSUE_CHECKS_UNREADABLE. Otherwise recheck is true when every blocker " +
			"is a check that can change without a new revision. Disposition is " +
			"verified, cancelled or ordinary for a closed issue, as its newest issue.closed marks it (ordinary where it marks none), and null for an open one. " +
			"close_request_id is the request ID that close names: a verified close's or a parent's reasoned cancellation's close request, " +
			"and null for a fold, an ordinary close or an open issue. A cancelled close returns its close_sequence. " +
			"A fold, a cancelled close whose close_request_id is null, also returns folded_into and reason for a readable receiving issue. " +
			"Request is the record of the issue's newest close request or null if it has none. A cancelled request records the parent's reason. " +
			"A refusal names open children and joining pull requests the reader may read and counts the rest. 404 ISSUE_NOT_FOUND.",
		Handler: s.readIssueClose, Resource: "close", Kind: kindSingleton, Key: "{key}",
		Shape:     routeShape{Status: http.StatusOK, Response: issueCloseState{}},
		NoCommand: "program-only:verified-close",
		Refusals: documentRefusals(undeclaredKeyRefusal, issueMissingRefusal,
			apicode.Refusal{Condition: apicode.IssueCloseChecksChanged, Code: apicode.IssueChecksChanged}, closeCheckUnreadRefusal),
	}
})

func (s *server) readIssueClose(w http.ResponseWriter, r *http.Request) {
	ctx, key := r.Context(), r.PathValue("key")
	if !s.requireIssueV2(w, r, key) {
		return
	}
	answer, err := s.verifiedCloseState(ctx, key)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, answer)
}

func (s *server) verifiedCloseState(ctx context.Context, key string) (issueCloseState, error) {
	pool, err := s.readyPool()
	if err != nil {
		return issueCloseState{}, err
	}
	sees := closeSight(ctx)
	for range closeCheckAttempts {
		read, err := s.readVerifiedCloseChecks(ctx, key)
		if err != nil {
			return issueCloseState{}, err
		}
		answer := issueCloseState{Issue: key, Blockers: []issueCloseBlocker{}}
		err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
			issue := model.Issue{Key: key}
			if err := tx.QueryRow(ctx, `select project_key, status, last_seq from issues where key = $1`, key).
				Scan(&issue.Project, &issue.Status, &issue.LastSeq); err != nil {
				return err
			}
			answer.Revision = int64(issue.LastSeq)
			if issue.Status == "done" {
				answer.State = "closed"
				mark, seq, err := readCommittedCloseMark(ctx, tx, key)
				if err != nil {
					return err
				}
				answer.Disposition, answer.CloseRequestID = &mark.Disposition, mark.RequestID
				if mark.Disposition == model.IssueCloseCancelled {
					answer.CloseSequence = seq
					if project, ok := contracts.IssueProject(mark.FoldedInto); ok && sees(project) {
						answer.FoldedInto, answer.Reason = mark.FoldedInto, mark.Reason
					}
				}
			} else {
				answer.State = "open"
				blocks, err := s.verifiedCloseBlockers(ctx, tx, issue, read, sees, nil)
				if err != nil {
					return err
				}
				if err := closeUnreadChecks(key, blocks); err != nil {
					return err
				}
				answer.Recheck = closeChecksCanChange(blocks)
				for _, block := range blocks {
					answer.Blockers = append(answer.Blockers, block.blocker())
				}
			}
			if answer.Disposition != nil && *answer.Disposition == model.IssueCloseVerified && answer.CloseRequestID != nil {
				winner, found, err := readCloseRecord(ctx, tx, key, *answer.CloseRequestID)
				if err != nil {
					return err
				}
				if found {
					visible := readerCloseRecord(winner, sees)
					answer.WinningRequest = &visible
				}
			}
			request, err := readNewestCloseRecord(ctx, tx, key)
			if request != nil {
				visible := readerCloseRecord(*request, sees)
				answer.Request = &visible
			}
			return err
		})
		if !errors.Is(err, errStaleCloseChecks) {
			return answer, err
		}
	}
	return issueCloseState{}, closeCheckInputsChanged(key)
}
