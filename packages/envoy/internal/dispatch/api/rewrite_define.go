package api

import (
	"context"
	"time"

	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// rewrite_define.go is Rewrite and Define for a person:
// the component's Rewrite and Define (internal/dispatch/reviewer) on the server, with the model
// group DISPATCH_REWRITE_DEFINE_MODEL_* names. A person's Rewrite of an ask is ask_rewrite.go, a
// person's Define of words definitions.go, and the `rewrite` every read of an ask carries
// text_rewrites.go. Both are on whenever their model group is set, because a person chooses to
// use them; with it unset their routes answer 503.

// sideQuestionWait is how long a rewrite takes the asking session's answer to its side question
// for its refine, and how long a definition takes the session's answer. It is a variable so that
// a test can shorten the wait; a run reads it as it starts (runAskRewrite), so a test that
// shortens it lets every run it started end before it puts the wait back.
var sideQuestionWait = 60 * time.Second

// RewriteDefineConfig is Rewrite and Define as cmd/dispatch configured them.
type RewriteDefineConfig struct {
	// Model is the model group's model, its share of the deployment's pacer and its bounds
	// (DISPATCH_REWRITE_DEFINE_MODEL_*).
	Model reviewer.Model
	// Rules are the rule sets a rewrite and a definition read (DISPATCH_REVIEWER_RULES).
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

// sideQuestionSession answers whether writer, the session that asked a question, takes a side
// question now: Envoy reads it live and its host advertises btw.
func (s *server) sideQuestionSession(ctx context.Context, writer string) bool {
	if writer == "" || s.deps.Envoy == nil {
		return false
	}
	// A session the listener holds no record of, or a listener that does not answer, takes no
	// side question: the rewrite or the definition reads the record alone.
	session, err := s.deps.Envoy.Session(ctx, writer)
	if err != nil || session.State != dispatchenvoy.StateLive {
		return false
	}
	return hasCapability(session.Capabilities, "btw")
}

// modelAidRecord is the run record (modelrun.Record) of the run run of aid, which began at
// started: it names the build this process serves, the queue time and tokens its model calls took
// and when the model's first piece of reply came, zero where none came, since this run measured
// both; the caller sets its outcome and the times of what it stored.
func (s *server) modelAidRecord(aid, run string, started time.Time, calls []reviewer.Call) modelrun.Record {
	record := modelrun.Record{Aid: aid, Run: run, Build: s.deps.BuildCommit, Started: started}
	var queued, firstPiece time.Duration
	for _, call := range calls {
		queued += call.Queued
		record.InputTokens += call.Usage.Input
		record.OutputTokens += call.Usage.Output
		record.CacheWriteTokens += call.Usage.CacheWrite
		record.CacheReadTokens += call.Usage.CacheRead
		// The first call that got a piece is the one the person waited on; a later call of the
		// same run, a refine, comes once the page already shows the words.
		if firstPiece == 0 && call.FirstPiece.After(started) {
			firstPiece = call.FirstPiece.Sub(started)
		}
	}
	record.Queued, record.FirstPiece = &queued, &firstPiece
	return record
}
