package api

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"

	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type issueCloseRefusalBody struct {
	core.IssueCloseRecord `dispatch:"private"`
	Error                 string `json:"error"`
}

type issueCloseState struct {
	Issue          string                   `json:"issue"`
	Revision       int64                    `json:"revision" minimum:"0"`
	State          string                   `json:"state" enum:"open,closed"`
	Blockers       []core.IssueCloseBlocker `json:"blockers" nullable:"false"`
	Disposition    *string                  `json:"disposition" enum:"verified,ordinary,cancelled"`
	CloseRequestID *string                  `json:"close_request_id" format:"uuid"`
	CloseSequence  int64                    `json:"close_sequence,omitempty" minimum:"1"`
	FoldedInto     string                   `json:"folded_into,omitempty"`
	Reason         string                   `json:"reason,omitempty"`
	Request        *core.IssueCloseRecord   `json:"request"`
}

var (
	closeInputRefusal        = apicode.Refusal{Condition: apicode.CloseInputInvalid, Code: apicode.CloseInput}
	closeCallerRefusal       = apicode.Refusal{Condition: apicode.CloseCallerNotPermitted, Code: apicode.CloseCallerForbidden}
	closeRequestRefusal      = apicode.Refusal{Condition: apicode.CloseRequestChanged, Code: apicode.CloseRequestReused}
	closeRevisionRefusal     = apicode.Refusal{Condition: apicode.CloseRevisionMoved, Code: apicode.CloseRevisionStale}
	closeChildRefusal        = apicode.Refusal{Condition: apicode.CloseChildNotDone, Code: apicode.CloseChildOpen}
	closePullRequestRefusal  = apicode.Refusal{Condition: apicode.ClosePullRequestStillOpen, Code: apicode.ClosePullRequestOpen}
	closeDeliveryRefusal     = apicode.Refusal{Condition: apicode.CloseDeliveryAbsent, Code: apicode.CloseDeliveryMissing}
	closeCheckFailedRefusal  = apicode.Refusal{Condition: apicode.CloseCheckStandsFailed, Code: apicode.CloseCheckFailed}
	closeCheckPendingRefusal = apicode.Refusal{Condition: apicode.CloseCheckNotPassed, Code: apicode.CloseCheckPending}
	closeDefectRefusal       = apicode.Refusal{Condition: apicode.CloseDefectRecorded, Code: apicode.CloseDefectOpen}
	closeAskRefusal          = apicode.Refusal{Condition: apicode.CloseAskNotSettled, Code: apicode.CloseAskOpen}
)

func (s *server) writeCloseRecord(w http.ResponseWriter, record core.IssueCloseRecord) {
	if wrapped, ok := w.(*core.WriteRecipientWriter); ok {
		w = wrapped.Unwrap()
	}
	if record.Code == nil {
		core.WriteJSON(w, http.StatusOK, record)
		return
	}
	core.WriteJSON(w, http.StatusConflict, issueCloseRefusalBody{IssueCloseRecord: record, Error: record.Reason})
}

func readNewestCloseRecord(ctx context.Context, q core.Queryer, issue string) (*core.IssueCloseRecord, error) {
	record, err := core.ScanCloseRecord(q.QueryRow(ctx, `select `+core.CloseRecordColumns+` from issue_close_requests
		where issue_key = $1 order by answered_at desc, request_id desc limit 1`, issue))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the newest close request of %s: %w", issue, err)
	}
	return &record, nil
}

func legacyCloseDeliveryReason(reason string) string {
	beforeWait, afterWait, waited := strings.Cut(reason, core.CloseProtectedMergeWait)
	if !waited {
		return reason
	}
	base, links, _ := strings.Cut(beforeWait, ". ")
	hidden := map[string]struct{}{}
	for link := range strings.SplitSeq(strings.TrimSuffix(links, "."), ". ") {
		if _, pull, joined := strings.Cut(link, " merged through "); joined {
			hidden[pull] = struct{}{}
		}
	}
	return base + "." + core.CloseJoinWait(len(hidden)) + afterWait
}

func readerCloseRecord(record core.IssueCloseRecord, sees func(string) bool) core.IssueCloseRecord {
	if record.Code == nil {
		return record
	}
	switch *record.Code {
	case apicode.CloseChildOpen.Name():
		record.Reason, _ = core.CloseChildReason(record.Issue, record.ReasonDetails, sees)
	case apicode.CloseDeliveryMissing.Name():
		if len(record.ReasonDetails) > 0 && record.ReasonDetails[0].Delivery != nil {
			record.Reason = record.ReasonDetails[0].Delivery.Render(sees)
		} else {
			record.Reason = legacyCloseDeliveryReason(record.Reason)
		}
	}
	return record
}

func (s *server) readVerifiedCloseState(ctx context.Context, issueKey string) (*core.VerifiedCloseCheckRead, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return nil, err
	}
	if _, open, err := core.IssueStatus(ctx, issueKey, core.PooledOwnerRead(pool)); err != nil || !open {
		return nil, err
	}
	inputs, checks, err := s.VerifiedCloseChecksOf(ctx, pool, issueKey)
	if err != nil {
		return nil, err
	}
	read := &core.VerifiedCloseCheckRead{Close: &core.CloseCheckRead{Inputs: inputs, Verified: true}}
	if len(checks) == 0 {
		return read, nil
	}
	ctx, reader, release, err := s.VerifiedCloseReader(ctx, issueKey, inputs)
	defer release()
	if err != nil {
		return nil, err
	}
	if _, err := core.DecideChecks(ctx, reader, issueKey, checks, nil); err != nil {
		return nil, err
	}
	read.Checks = checks
	read.Containing = reader.ContainingMerges
	read.Branches = maps.Clone(reader.Live().Observed)
	read.ExactCommits = reader.ExactCommits
	read.Deploys = core.CheckedDeployReads(checks, reader.Deploys)
	return read, nil
}

func (s *server) verifiedCloseStateBlockers(ctx context.Context, q pgx.Tx, issue model.Issue, read *core.VerifiedCloseCheckRead, sees func(string) bool) ([]core.CloseBlock, error) {
	if read == nil {
		return nil, core.ErrStaleCloseChecks
	}
	inputs, _, err := s.ReadCloseCheckInputs(ctx, q, issue.Key, true)
	if err != nil {
		return nil, err
	}
	if !read.Close.Inputs.Equal(inputs) {
		return nil, core.ErrStaleCloseChecks
	}
	if err := read.ConfirmDeploys(ctx, q); err != nil {
		return nil, err
	}
	if err := core.ConfirmContainingMerges(ctx, q, read.Containing); err != nil {
		return nil, err
	}
	if err := s.ConfirmStoredBranches(ctx, q, issue.Key, read.Branches); err != nil {
		return nil, err
	}
	return core.CloseBlockers(ctx, q, issue, read.Checks, sees, nil)
}
