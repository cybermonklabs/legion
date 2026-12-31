package core

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
	dispatchenvoy "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modelrun"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
)

const SideQuestionWait = 60 * time.Second

type RewriteDefineConfig struct {
	Model reviewer.Model
	Rules []reviewer.RuleSet
}

type RewriteDefine struct {
	Config RewriteDefineConfig `json:"-" dispatch:"private"`
}

func (s *Server) SideQuestionSession(ctx context.Context, writer string) bool {
	if writer == "" || s.Deps.Envoy == nil {
		return false
	}
	session, err := s.Deps.Envoy.Session(ctx, writer)
	if err != nil || session.State != dispatchenvoy.StateLive {
		return false
	}
	return HasCapability(session.Capabilities, "btw")
}

func (s *Server) ModelAidRecord(aid, run string, started time.Time, calls []reviewer.Call) modelrun.Record {
	record := modelrun.Record{Aid: aid, Run: run, Build: s.Deps.BuildCommit, Started: started}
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
	return WithUsage(record, used)
}

func WithUsage(record modelrun.Record, used agentloop.Usage) modelrun.Record {
	record.InputTokens, record.OutputTokens = used.Input, used.Output
	record.CacheWriteTokens, record.CacheReadTokens = used.CacheWrite, used.CacheRead
	if used.ReasoningReported {
		record.ThinkingTokens = &used.Reasoning
	}
	return record
}
