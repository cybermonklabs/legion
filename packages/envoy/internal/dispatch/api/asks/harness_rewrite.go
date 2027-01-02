package asks

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

// HarnessRewrite is one submit of the Rewrite tool of a harness run: a run of Rewrite on a Legion
// harness session, whose model submits its rewrite through Dispatch's MCP server rather than
// answering Rewrite's own model call.
type HarnessRewrite struct {
	// AskID and Run are the ask and its run of Rewrite (ask_rewrites.run), the harness run's id.
	AskID, Run string
	// By is the person the run acts for, as its grant resolved at this call.
	By model.Actor
	// Instructions are the person's own, or "".
	Instructions string
	// Shown is the record the run's model was shown; its Text is the wording the rewrite replaces.
	Shown reviewer.Record
	// Rewrite is what the tool submitted, and Kept the rules it names as kept for the instructions.
	Rewrite reviewer.Text
	Kept    []string
	// Applied is nil on the run's first turn. On its refine turn it is what the first turn applied.
	Applied *HarnessApplied
	// SideAnswer is the asking session's answer to Dispatch's side question, which a refine follows,
	// and SideMessage the message that keeps the question and its answer.
	SideAnswer, SideMessage string
}

// HarnessApplied is what the first turn of a harness run's Rewrite applied: the ask's edited_at
// that its write answered, and the wording before it.
type HarnessApplied struct {
	EditedAt string
	Original model.TextWording
}

// SubmitHarnessRewrite judges the submitted rewrite with every rule of what a rewrite keeps
// (reviewer.Preserve) and, only where it keeps them all, applies it as Rewrite's own run does:
// ApplyAskRewrite on the run's first turn and applyAskRewriteRefine on its refine turn. Each write
// holds the run's row of the ask (asks.Rewriting), so a resubmit of a turn that applied applies
// nothing. It answers the ask's edited_at after the write, or the reason nothing was applied.
func (s *Server) SubmitHarnessRewrite(ctx context.Context, submit HarnessRewrite) (editedAt, reason string, err error) {
	run := AskRewriteRun{Run: asking.Run{
		Rewriting: asks.Rewriting{AskID: submit.AskID, Run: submit.Run}, By: submit.By, Instructions: submit.Instructions,
	}}
	rewritten := reviewer.Rewritten{Text: submit.Rewrite, NotApplied: reviewer.Preserve(submit.Shown, submit.SideAnswer, submit.Rewrite)}
	if reason, _ := rewriteTrouble(run, rewritten, nil); reason != "" {
		return "", reason, nil
	}
	edit := model.AskRewriteEdit{By: model.RewriteByPerson, AskedBy: submit.By, Reason: submit.Instructions}
	if submit.Instructions != "" {
		edit.Kept = keepNames(reviewer.KeptOf(submit.Rewrite.Kind, submit.Kept))
	}
	var written AskRewriteWrite
	if submit.Applied == nil {
		written, reason, err = s.ApplyAskRewrite(ctx, run, submit.Shown.Text, submit.Rewrite, edit)
	} else {
		original := submit.Applied.Original
		edit.AgentAnswer, edit.QuestionMessage, edit.Original = true, submit.SideMessage, &original
		applied := AskRewriteWrite{editedAt: submit.Applied.EditedAt, original: original}
		written, reason, err = s.applyAskRewriteRefine(ctx, run, applied, submit.Rewrite, edit)
	}
	switch {
	case err != nil || reason != "":
		return "", reason, err
	case written.at.IsZero():
		return "", "the run no longer holds the rewrite of the question: it applied this turn already, or another run took its place", nil
	}
	return written.editedAt, "", nil
}
