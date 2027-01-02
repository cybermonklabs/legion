package issues

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type issueCloseQuery struct {
	Verification string `query:"verification" description:"List outstanding checks for all deliveries (all) or for deliveries tested by the named recorded result (its result ID)."`
}

const closeMembersText = "{issue, revision, state, blockers, disposition, close_request_id, reason_comment, request}: revision is the issue's last_seq; state is open " +
	"or closed; blockers lists, for an open issue, each rule of the verified close that refuses it now, in the route's order, " +
	"as {rule, keys, count}, where keys names only what the reader may read and count is the number of those keys. A rule that something of another project holds has no key for it. A delivery blocker " +
	"lists the IDs of undelivered tasks that merge separately, or else the merged pull requests (owner/repo#N) with no " +
	"recorded merge commit into the default branch, or nothing when nothing merged and no check can deliver document-only " +
	"work. A check blocker lists Verification check block IDs. Its checks list names each outstanding check with its delivered merge and pull request when known. " + closeVerificationDescription +
	"Dispatch computes the standing check verdicts and checks their inputs in the snapshot used for the other close facts. " +
	"When a delivery is visible, verification lists the selected deliveries and each delivery's outstanding after-merge and default-branch checks. " +
	"Repeated changes give 503 ISSUE_CHECKS_CHANGED. Disposition is " +
	"verified, cancelled or ordinary for a closed issue, as its newest issue.closed marks it (ordinary where it marks none), and null for an open one. " +
	"close_request_id is the request ID that close names: a verified close's or a reasoned cancellation's close request, " +
	"and null for a fold, an ordinary close or an open issue. reason_comment is the id of the issue's comment that holds " +
	"the reason which a change of its state to done gave, and null where the close gave none, where the comment was " +
	"deleted and for an open issue. A cancelled close returns its close_sequence. " +
	"A fold, a cancelled close whose close_request_id is null, also returns folded_into and reason for a readable receiving issue. " +
	"Request is the record of the issue's newest close request or null if it has none. A cancelled request records the reason it was sent with. " +
	"A refusal names the open children, defects and joining pull requests the reader may read, and says without a number that there are others. "

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		OwnerRules: []ownerrule.Rule{store.OwnerAttributesPullRequests, store.OwnerJudgesChecks},
		Method:     http.MethodGet, Pattern: "/issues/{key}/close", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2, Sight: routing.SightPath,
		Read: core.ReadNoHistoryNoted("The GitHub client may record rate limits. Reading the live Verification document may queue compaction."),
		Description: "Read what blocks the issue's verified close now (POST /api/v2/issues/{key}/close) and how it closed. " +
			"The answer is " + closeMembersText + "404 ISSUE_NOT_FOUND.",
		Handler: (&Server{Server: s}).readIssueClose, Resource: "close", Kind: routing.KindSingleton, Key: "{key}",
		Query:     issueCloseQuery{},
		Shape:     core.RouteShape{Status: http.StatusOK, Response: issueCloseState{}},
		NoCommand: "program-only:verified-close",
		Refusals: core.DocumentRefusals(core.SelectedPlanRefusals(core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal,
			apicode.Refusal{Condition: apicode.IssueCloseChecksChanged, Code: apicode.IssueChecksChanged})...),
	}
})

func (s *Server) readIssueClose(w http.ResponseWriter, r *http.Request) {
	httpanswer.DeclareReadBound(w, CheckResultsReadBound)
	ctx, key := r.Context(), r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	answer, err := s.verifiedCloseState(ctx, key, core.V2Query[issueCloseQuery](r).Verification)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) verifiedCloseState(ctx context.Context, key, verification string) (issueCloseState, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return issueCloseState{}, err
	}
	sees := core.CloseSight(ctx)
	for range issuekit.CloseCheckAttempts {
		closeIn, err := s.readCloseChecks(ctx, key, verification)
		if err != nil {
			return issueCloseState{}, err
		}
		var answer issueCloseState
		err = pool.InSnapshot(ctx, func(tx pgx.Tx) error {
			var err error
			answer, err = closeIn(ctx, tx, sees)
			return err
		})
		if !errors.Is(err, core.ErrStaleCloseChecks) {
			return answer, err
		}
	}
	return issueCloseState{}, issuekit.CloseCheckInputsChanged(key)
}

type closeStateRead func(ctx context.Context, tx pgx.Tx, sees func(project string) bool) (issueCloseState, error)

func (s *Server) readCloseChecks(ctx context.Context, key, verification string) (closeStateRead, error) {
	read, err := issuekit.Of(s.Server).ReadCloseChecksWithVerification(ctx, key, verification)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, tx pgx.Tx, sees func(project string) bool) (issueCloseState, error) {
		answer, issue, err := closeStateOf(ctx, tx, key, sees)
		if err != nil {
			return issueCloseState{}, err
		}
		if answer.State == closeStateOpen {
			if verification != "" {
				answer.Verification = &issuekit.IssueCloseVerification{Selection: verification}
			}
			blocks, err := issuekit.Of(s.Server).VerifiedCloseBlockers(ctx, tx, issue, read, sees, nil, answer.Verification)
			if err != nil {
				return issueCloseState{}, err
			}
			if answer.Verification != nil && answer.Verification.Deliveries == nil {
				answer.Verification = nil
			}
			for _, block := range blocks {
				answer.Blockers = append(answer.Blockers, block.Blocker())
			}
		}
		request, err := readNewestCloseRecord(ctx, tx, key)
		if err != nil || request == nil {
			return answer, err
		}
		visible, err := core.ReaderCloseRecord(ctx, tx, *request)
		answer.Request = &visible
		return answer, err
	}, nil
}

const closeStateOpen = "open"

func closeStateOf(ctx context.Context, tx pgx.Tx, key string, sees func(project string) bool) (issueCloseState, model.Issue, error) {
	answer := issueCloseState{Issue: key, State: closeStateOpen, Blockers: []issuekit.IssueCloseBlocker{}}
	issue := model.Issue{Key: key}
	if err := tx.QueryRow(ctx, `select project_key, status, last_seq from issues where key = $1`, key).
		Scan(&issue.Project, &issue.Status, &issue.LastSeq); err != nil {
		return issueCloseState{}, issue, err
	}
	answer.Revision = int64(issue.LastSeq)
	if issue.Status != "done" {
		return answer, issue, nil
	}
	answer.State = "closed"
	mark, seq, err := core.ReadCommittedCloseMark(ctx, tx, key)
	if err != nil {
		return issueCloseState{}, issue, err
	}
	answer.Disposition, answer.CloseRequestID = &mark.Disposition, mark.RequestID
	if answer.ReasonComment, err = closeReasonComment(ctx, tx, key, seq); err != nil {
		return issueCloseState{}, issue, err
	}
	if mark.Disposition == model.IssueCloseCancelled {
		answer.CloseSequence = seq
		if project, ok := contracts.IssueProject(mark.FoldedInto); ok && sees(project) {
			answer.FoldedInto, answer.Reason = mark.FoldedInto, mark.Reason
		}
	}
	return answer, issue, nil
}
