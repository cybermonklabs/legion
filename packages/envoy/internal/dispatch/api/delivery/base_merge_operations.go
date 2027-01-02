package delivery

import (
	"context"
	"log/slog"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchops/basemerges"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// BaseMergeOperations binds the read of an issue's base merges to a handler that runs on the server that server answers.
func BaseMergeOperations(server func() *core.Server) []routing.Binding {
	handle := baseMergeHandlers{server}
	return []routing.Binding{routing.Bind(basemerges.List, handle.list, routing.Hooks{})}
}

type baseMergeHandlers struct{ server func() *core.Server }

func (h baseMergeHandlers) list(ctx context.Context, in *basemerges.ListInput) (*basemerges.ListAnswer, error) {
	s := &Server{Server: h.server()}
	page, err := basemerges.Paging.Open(in.Address(), in.TokenPage)
	if err != nil {
		return nil, err
	}
	var records []basemerges.BaseMergeRecord
	if err := s.StoreOf(ctx).Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		records, err = s.baseMergeRecords(ctx, tx, in.Key)
		return err
	}); err != nil {
		return nil, err
	}
	answer := &basemerges.ListAnswer{}
	answer.Body.Total = len(records)
	answer.Body.Items, answer.Body.Next = keyset.Sort(page.Page, records, func(record basemerges.BaseMergeRecord) keyset.Place {
		name := record.Attempt
		if record.Review != nil {
			name = strconv.FormatInt(record.Review.ID, 10)
		}
		return keyset.Place{keyset.TextValue(record.PullRequest.Repository), keyset.IntegerValue(int64(record.PullRequest.Number)),
			keyset.TextValue(record.Record), keyset.TextValue(name)}
	})
	ctx, cancel := context.WithTimeout(ctx, basemerges.Asking)
	defer cancel()
	s.compareBaseMergeRecords(ctx, answer.Body.Items)
	return answer, nil
}

func (s *Server) baseMergeRecords(ctx context.Context, tx pgx.Tx, issue string) ([]basemerges.BaseMergeRecord, error) {
	ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
	if err != nil {
		return nil, err
	}
	found, sees, err := core.ReadCallerRow(ctx, tx, routing.ProjectPathIssue, core.StepPath{"key": issue}, viewer)
	if err != nil {
		return nil, err
	}
	if !found || !sees {
		return nil, core.IssueNotFoundV2(issue)
	}
	records := []basemerges.BaseMergeRecord{}
	err = store.AsOwnerIn(ctx, tx, store.OwnerReadsBaseMergeRecords, func(q store.Queryer) error {
		heads, err := s.Deps.Attributor.HeadsAttributedTo(ctx, q, issue, delivery.HeadAnswers{}, nil, nil)
		if err != nil || len(heads) == 0 {
			return err
		}
		approvals, err := delivery.Approvals(ctx, q, heads)
		if err != nil {
			return err
		}
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, q, issue)
		if err != nil {
			return err
		}
		read := make(map[string]bool, len(heads))
		for index, head := range heads {
			pull := basemerges.BaseMergePullRequest{Repository: head.RowRepo(), Number: head.Number}
			name := strings.ToLower(pull.Repository) + "#" + strconv.Itoa(pull.Number)
			if read[name] {
				continue
			}
			read[name] = true
			add := func(record basemerges.BaseMergeRecord) {
				record.PullRequest, record.Base, record.Head = pull, head.BaseRef, head.HeadSHA
				switch {
				case record.Commit == record.Head:
					record.LaterCommits = "none"
				case !head.Open:
					record.LaterCommits, record.Reason = "unknown", "the pull request is merged, so its base holds the commits that came after the record"
				}
				records = append(records, record)
			}
			for _, pass := range workflow.MergeRecords(pull.Repository, pull.Number) {
				kind := "attestation"
				if pass.Acceptance {
					kind = "acceptance"
				}
				add(basemerges.BaseMergeRecord{Record: kind, Task: pass.Task, Attempt: pass.Attempt.ID, Commit: pass.Commit})
			}
			if !workflow.Plan.TaskForm() {
				step, accepted, err := workflowstore.AcceptanceForPR(ctx, q, issue, pull.Repository, pull.Number, head.HeadRef)
				if err != nil {
					return err
				}
				if commit, passed := workflowstore.AcceptedCommit(step); accepted && passed {
					add(basemerges.BaseMergeRecord{Record: "acceptance", Task: step.Task, Attempt: step.ID, Commit: commit})
				}
			}
			for _, approval := range approvals[index] {
				add(basemerges.BaseMergeRecord{Record: "approval", Commit: approval.Commit,
					Review: &basemerges.BaseMergeReview{ID: approval.ReviewID, Reviewer: approval.Reviewer}})
			}
		}
		return nil
	})
	return records, err
}

func (s *Server) compareBaseMergeRecords(ctx context.Context, records []basemerges.BaseMergeRecord) {
	type branch struct{ repository, name string }
	asked := make(map[branch][]*basemerges.BaseMergeRecord)
	var order []branch
	for index := range records {
		record := &records[index]
		if record.LaterCommits != "" {
			continue
		}
		base := branch{record.PullRequest.Repository, record.Base}
		if asked[base] == nil {
			order = append(order, base)
		}
		asked[base] = append(asked[base], record)
	}
	for _, base := range order {
		s.compareWithBase(ctx, base.repository, base.name, asked[base])
	}
}

func (s *Server) compareWithBase(ctx context.Context, repository, base string, records []*basemerges.BaseMergeRecord) {
	owner, repo, _ := strings.Cut(repository, "/")
	token, commit, unread := s.forwardMergeBase(ctx, owner, repo, base)
	answers := make(map[conflicts.ForwardMergePair]conflicts.ForwardMergeAnswer)
	var pairs []conflicts.ForwardMergePair
	for _, record := range records {
		pair := conflicts.ForwardMergePair{From: record.Commit, To: record.Head}
		if _, known := answers[pair]; known || !commitid.Valid(pair.From) || !commitid.Valid(pair.To) {
			continue
		}
		answers[pair] = conflicts.ForwardMergeAnswer{}
		pairs = append(pairs, pair)
	}
	if unread == "" && len(pairs) > 0 {
		response, err := s.Deps.ConflictWorker.ForwardMerges(ctx, conflicts.ForwardMergeRequest{
			Repo: repository, FetchToken: token, Base: commit, Pairs: pairs,
		})
		if err != nil {
			slog.WarnContext(ctx, "dispatch: base merges: the conflict worker left records unread", "repo", repository, "error", redactToken(err.Error(), token))
		}
		for index, answer := range response.Answers {
			answers[pairs[index]] = answer
		}
	}
	for _, record := range records {
		pair := conflicts.ForwardMergePair{From: record.Commit, To: record.Head}
		answer := answers[pair]
		reason := unread
		switch {
		case reason != "":
		case !commitid.Valid(pair.From) || !commitid.Valid(pair.To):
			reason = "the record or the pull request names no whole commit"
		default:
			reason = unreadForwardMerge(answer, pair, token)
		}
		switch {
		case reason != "":
			record.LaterCommits, record.Reason = "unknown", reason
		case answer.BaseMergesOnly || answer.ForwardMergeOnly:
			record.LaterCommits = "base_merges_only"
		default:
			record.LaterCommits = "others"
		}
	}
}
