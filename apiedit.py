import os
R=os.environ["TMPDIR"]+"/b3/packages/envoy/"
A="internal/dispatch/api/"
def edit(p,*pairs):
    s=open(R+p).read()
    for a,b,*n in pairs:
        want=n[0] if n else 1
        assert s.count(a)==want,(p,s.count(a),a)
        s=s.replace(a,b)
    open(R+p,"w").write(s)
IB='	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"\n'
s=open(R+A+"core/server.go").read()
i=s.index("// blockBoundError is what a route"); e=s.index("func CapExceeded(w http")
s=s[:i]+'''// CheckBody refuses a body that breaks a rule of its blocks (itemblocks.Check), under the code of
// that rule: CAP_EXCEEDED for a bound, which itemblocks.CapExceeded and itemblocks.CountExceeded
// name, and DECISION_BLOCK_IN_BODY for a body that holds an ask block. Any other error is that of a
// body that nothing could read. Every route that checks a body calls it, so no two word one refusal
// differently.
func (s *Server) CheckBody(ctx context.Context, field, body string) error {
	err := itemblocks.Check(ctx, s.Deps.Texts, field, body)
	var decision *itemblocks.DecisionBlock
	var long *itemblocks.CapExceeded
	var many *itemblocks.CountExceeded
	switch {
	case errors.As(err, &decision):
		return Errorf(apicode.DecisionBlockInBody, "%s", err)
	case errors.As(err, &long), errors.As(err, &many):
		return Errorf(apicode.CapExceeded, "%s", err)
	}
	return err
}

'''+s[e:]
open(R+A+"core/server.go","w").write(s)
edit(A+"core/deps_documents.go",("	Text     doctext.Codec\n}","	Text     doctext.Codec\n	// Texts reads the texts of comments, questions and messages with Text.\n	Texts *doctext.Texts\n}"))
edit(A+"documents/deps_documents.go",("Text: codec}, nil","Text: codec, Texts: doctext.NewTexts(codec)}, nil"))
edit(A+"core/handler_errors.go",("	if docs.IsTransactionSchemaChanged(err) {\n","	if docs.IsTransactionSchemaChanged(err) || errors.Is(err, doctext.ErrNoAnswer) {\n"),
('	"github.com/sjawhar/envoy/internal/dispatch/docs"\n','	"github.com/sjawhar/envoy/internal/dispatch/docs"\n	"github.com/sjawhar/envoy/internal/dispatch/doctext"\n'))
edit(A+"core/write_queue.go",("refs.PlanItemIndex(index, kind,","refs.PlanItemIndex(ctx, s.Deps.Texts, index, kind,"))
C=A+"core/conversationkit/"
edit(C+"comment_create.go",(IB,""),('core.BlockBoundError(itemblocks.Check("body", input.Body))','s.CheckBody(r.Context(), "body", input.Body)'))
edit(C+"issue_comment.go",(IB,""),('core.BlockBoundError(itemblocks.Check("body", body))','s.CheckBody(ctx, "body", body)'))
edit(C+"messages.go",(IB,""),
('func MessageBody(body string, blank','func (s *Server) MessageBody(ctx context.Context, body string, blank'),
('core.BlockBoundError(itemblocks.Check("body", body))','s.CheckBody(ctx, "body", body)'),
('func ValidateCreateMessage(input','func (s *Server) ValidateCreateMessage(ctx context.Context, input'),
('	body, err := MessageBody(input.Body,','	body, err := s.MessageBody(ctx, input.Body,'),
('refs.PlanNewItemIndex(refs.ItemMessage, input.Body,','refs.PlanNewItemIndex(ctx, s.Deps.Texts, refs.ItemMessage, input.Body,'))
edit(C+"reply_blocks.go",("refs.PlanItemIfOwed(ctx, q, kind,","refs.PlanItemIfOwed(ctx, q, s.Deps.Texts, kind,"))
edit(A+"core/legionkit/task_dependent_notices.go",("refs.PlanNewItemIndex(refs.ItemMessage,","refs.PlanNewItemIndex(ctx, s.Deps.Texts, refs.ItemMessage,"))
edit(A+"asks/ask_rewrite.go",("conversationkit.ValidateCreateMessage(&input)","conversationkit.Of(s.Server).ValidateCreateMessage(ctx, &input)"))
V=A+"conversations/"
edit(V+"broadcasts.go",(IB,""),("validateBroadcastInput(body, delivery, sessionIDs)\n","s.validateBroadcastInput(r.Context(), body, delivery, sessionIDs)\n"),
("func validateBroadcastInput(body,","func (s *Server) validateBroadcastInput(ctx context.Context, body,"),
('core.BlockBoundError(itemblocks.Check("body", body))','s.CheckBody(ctx, "body", body)'),
("refs.IndexItem(ctx, tx, refs","refs.IndexItem(ctx, tx, s.Deps.Texts, refs"))
edit(V+"comment_actions.go",("EditCommentRefusal(input, match != nil)","s.editCommentRefusal(r.Context(), input, match != nil)"),
("func EditCommentRefusal(input","func (s *Server) editCommentRefusal(ctx context.Context, input"),
('core.BlockBoundError(itemblocks.Check("body", input.Body))','s.CheckBody(ctx, "body", input.Body)'))
edit(V+"comment_delivery_reply.go",(IB,""),('core.BlockBoundError(itemblocks.Check("body", *input.Body))','s.CheckBody(r.Context(), "body", *input.Body)'))
edit(V+"messages.go",("conversationkit.ValidateCreateMessage(&input)","conversationkit.Of(s.Server).ValidateCreateMessage(r.Context(), &input)"),
("conversationkit.ValidateCreateMessage(&messageInput)","conversationkit.Of(s.Server).ValidateCreateMessage(r.Context(), &messageInput)"))
edit(V+"system_message.go",("conversationkit.ValidateCreateMessage(&input)","conversationkit.Of(s.Server).ValidateCreateMessage(ctx, &input)"))
edit(V+"message_corrections.go",("conversationkit.MessageBody(input.Body","conversationkit.Of(s.Server).MessageBody(r.Context(), input.Body"))
edit(V+"message_delivery.go",("conversationkit.MessageBody(*input.Body","conversationkit.Of(s.Server).MessageBody(r.Context(), *input.Body"))
I=A+"issues/"
edit(I+"issue_state_v2.go",("checkedIssueStateReason(input.Reason)","checkedIssueStateReason(r.Context(), conversationkit.Of(s.Server), input.Reason)"),
("func checkedIssueStateReason(sent","func checkedIssueStateReason(ctx context.Context, messages *conversationkit.Server, sent"),
("conversationkit.ValidateCreateMessage(&note)","messages.ValidateCreateMessage(ctx, &note)"))
edit(I+"notice_comments.go",('core.BlockBoundError(itemblocks.Check("body", normalized))','s.CheckBody(r.Context(), "body", normalized)'),
('''	if err := itemblocks.CheckDecisionBlocks("body", rendered); err != nil {
		core.WriteError(w, r, apicode.NoticeRenderFailed, "notice rendering produced a decision block")
		return
	}
''','''	if err := itemblocks.CheckDecisionBlocks(r.Context(), s.Deps.Texts, "body", rendered); err != nil {
		if errors.Is(err, doctext.ErrNoAnswer) {
			s.WriteHandlerError(w, r, err)
			return
		}
		core.WriteError(w, r, apicode.NoticeRenderFailed, "notice rendering produced a decision block")
		return
	}
'''),(IB,'	"github.com/sjawhar/envoy/internal/dispatch/doctext"\n'+IB))
edit(I+"workflow_reports.go",(IB,""),
('refused := core.BlockBoundError(itemblocks.Check("summary", input.Summary))','refused := s.CheckBody(ctx, "summary", input.Summary)'),
("checkReportHandoffText(input.Body)","s.checkReportHandoffText(ctx, input.Body)"),
("func checkReportHandoffText(body","func (s *Server) checkReportHandoffText(ctx context.Context, body"),
('refused := core.BlockBoundError(itemblocks.Check("body"+field, prose))','refused := s.CheckBody(ctx, "body"+field, prose)'))
D="internal/dispatch/docs/"
edit(D+"refs_transaction_schema.go",("s.beginIndexTransaction, source,","s.beginIndexTransaction, s.texts, source,"),("s.beginIndexTransaction, item,","s.beginIndexTransaction, s.texts, item,"),
("s.beginIndexTransaction, kind, id,","s.beginIndexTransaction, s.texts, kind, id,"))
edit("dispatchbody/dispatchbody.go",('return itemblocks.Check("body", body)','return itemblocks.Check(context.Background(), nil, "body", body)'),('import (\n','import (\n	"context"\n'))
edit("going/eval/write.go",("refs.IndexItem(ctx, w.tx, kind,","refs.IndexItem(ctx, w.tx, nil, kind,"))
edit("cmd/dispatch-seed/write_items.go",("refs.IndexItem(ctx, tx, refs","refs.IndexItem(ctx, tx, nil, refs",2),
("refs.PlanNewItemIndex(refs.","refs.PlanNewItemIndex(ctx, nil, refs.",2),("refs.PlanItemIndex(indexing.Held(),","refs.PlanItemIndex(ctx, nil, indexing.Held(),"))
