package conversationkit

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modelrun"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reviewer"
)

// SideQuestionReachable says, without a call, whether a side question can reach writer at all:
// writer is a session and the server has a listener to look it up. SideQuestionSession then asks
// whether it takes one now.
func (s *Server) SideQuestionReachable(writer string) bool {
	return writer != "" && s.Deps.Envoy != nil
}

func (s *Server) SideQuestionSession(ctx context.Context, writer string) bool {
	if !s.SideQuestionReachable(writer) {
		return false
	}
	session, err := s.Deps.Envoy.Session(ctx, writer)
	if err != nil || session.State != dispatchenvoy.StateLive {
		return false
	}
	return core.HasCapability(session.Capabilities, "btw")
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
