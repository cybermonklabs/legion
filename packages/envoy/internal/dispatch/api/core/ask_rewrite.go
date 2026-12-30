package core

import (
	"context"

	"errors"
	"fmt"

	"time"

	"github.com/sjawhar/envoy/dispatchbody/lineending"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"

	"github.com/sjawhar/envoy/internal/dispatch/text"

	"github.com/sjawhar/envoy/poolguard"
)

var ReviewerActor = model.Actor{Kind: "system", ID: "dispatch-reviewer"}

func (s *Server) PostContext() context.Context {
	lifetime := s.Lifetime
	if lifetime == nil {
		lifetime = context.Background()
	}
	return poolguard.WithTransactionTracking(lifetime)
}

func IntervalOf(d time.Duration) string {
	return fmt.Sprintf("%d milliseconds", d.Milliseconds())
}

type ReviewerCall struct {
	Purpose          string `json:"purpose"`
	Deployment       string `json:"deployment"`
	Attempts         int    `json:"attempts,omitempty"`
	Served           string `json:"served"`
	InputTokens      int    `json:"input_tokens"`
	OutputTokens     int    `json:"output_tokens"`
	CacheWriteTokens int    `json:"cache_write_tokens"`
	CacheReadTokens  int    `json:"cache_read_tokens"`
	QueuedMS         int64  `json:"queued_ms"`
	ElapsedMS        int64  `json:"elapsed_ms"`
	Fault            string `json:"fault,omitempty"`
}

func CallsOf(calls []reviewer.Call) []ReviewerCall {
	read := make([]ReviewerCall, len(calls))
	for i, call := range calls {
		read[i] = ReviewerCall{
			Purpose: call.Purpose, Deployment: call.Deployment, Served: lineending.ToLF(call.Served),
			InputTokens: call.Usage.Input, OutputTokens: call.Usage.Output,
			CacheWriteTokens: call.Usage.CacheWrite, CacheReadTokens: call.Usage.CacheRead,
			QueuedMS: call.Queued.Milliseconds(), ElapsedMS: call.Elapsed.Milliseconds(),
			Fault: string(call.Fault),
		}
		if call.Attempts > 1 {
			read[i].Attempts = call.Attempts
		}
	}
	return read
}

func ModelFailure(failed *reviewer.ModelError) string {
	switch {
	case failed.Err != nil && errors.Is(failed.Err, context.DeadlineExceeded):
		return "it did not answer in time"
	case failed.Err != nil:
		return "the call failed"
	}
	return string(failed.Fault)
}

func (s *Server) AskAddress(ctx context.Context, id string) string {
	var issueKey, project, slug string
	if err := s.Deps.Store.Pool.QueryRow(ctx, `
		select coalesce(k.issue_key, ''), coalesce(a.project_key, ''), coalesce(a.slug, '')
		from asks k left join artifacts a on a.id = k.artifact_id
		where k.id = $1::uuid`, id).Scan(&issueKey, &project, &slug); err != nil {
		return id
	}
	if address := refs.AskRef(text.Ref{IssueKey: issueKey, Project: project, Document: slug, ID: id}); address != "" {
		return address
	}
	return id
}
