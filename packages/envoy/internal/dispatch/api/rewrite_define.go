package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

const sideQuestionWait = 60 * time.Second

// RewriteDefineConfig is Rewrite and Define as cmd/dispatch configured them.
type RewriteDefineConfig struct {
	Model reviewer.Model
	Rules []reviewer.RuleSet
}

// RewriteDefine is Rewrite and Define as one server runs them; a nil *RewriteDefine is a
// deployment that sets no model group for them, whose routes answer 503.
type RewriteDefine struct {
	config RewriteDefineConfig
}

// NewRewriteDefine is Rewrite and Define as cfg describes them.
func NewRewriteDefine(cfg RewriteDefineConfig) *RewriteDefine {
	return &RewriteDefine{config: cfg}
}

func (s *server) sideQuestionSession(ctx context.Context, writer string) bool {
	if writer == "" || s.deps.Envoy == nil {
		return false
	}
	session, err := s.deps.Envoy.Session(ctx, writer)
	if err != nil || session.State != dispatchenvoy.StateLive {
		return false
	}
	return hasCapability(session.Capabilities, "btw")
}

func (s *server) modelAidRecord(aid, run string, started time.Time, calls []reviewer.Call) modelrun.Record {
	record := modelrun.Record{Aid: aid, Run: run, Build: s.deps.BuildCommit, Started: started}
	var queued, firstPiece time.Duration
	var used agentloop.Usage
	for _, call := range calls {
		queued += call.Queued
		used = agentloop.SumUsage(used, call.Usage)
		if firstPiece == 0 && call.FirstPiece.After(started) {
			firstPiece = call.FirstPiece.Sub(started)
		}
	}
	record.Queued, record.FirstPiece = &queued, &firstPiece
	return withUsage(record, used)
}

func withUsage(record modelrun.Record, used agentloop.Usage) modelrun.Record {
	record.InputTokens, record.OutputTokens = used.Input, used.Output
	record.CacheWriteTokens, record.CacheReadTokens = used.CacheWrite, used.CacheRead
	if used.ReasoningReported {
		record.ThinkingTokens = &used.Reasoning
	}
	return record
}
