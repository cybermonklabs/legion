package api

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
	dispatchenvoy "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modelrun"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
)

const sideQuestionWait = 60 * time.Second

type RewriteDefineConfig struct {
	Model reviewer.Model
	Rules []reviewer.RuleSet
}

type RewriteDefine struct {
	config RewriteDefineConfig
}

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
