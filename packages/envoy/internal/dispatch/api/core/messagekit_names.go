package core

import (
	"context"
	"io"
	"net/http"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/eventkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/messagekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
)

// These names go when their last user names them in core/messagekit.
type (
	AcceptedCommentDelivery = messagekit.AcceptedCommentDelivery
	ApprovalFacts           = messagekit.ApprovalFacts
	AskCompare              = messagekit.AskCompare
	AttemptDelivery         = messagekit.AttemptDelivery
	CommentList             = messagekit.CommentList
	CommentListCache        = messagekit.CommentListCache
	CommentListKey          = messagekit.CommentListKey
	CommentListMark         = messagekit.CommentListMark
	CommentListPage         = messagekit.CommentListPage
	CommentListPiece        = messagekit.CommentListPiece
	CommentListRow          = messagekit.CommentListRow
	CommentListStamp        = messagekit.CommentListStamp
	CommentReads            = messagekit.CommentReads
	CommentReplyRead        = messagekit.CommentReplyRead
	CommentWriteResponse    = messagekit.CommentWriteResponse
	DirectPostPayload       = messagekit.DirectPostPayload
	IssueComment            = messagekit.IssueComment
	IssueMessageResponse    = messagekit.IssueMessageResponse
	LaterRead[T any]        = messagekit.LaterRead[T]
	MessageRoute            = messagekit.MessageRoute
	MessageRouteKey         = messagekit.MessageRouteKey
	OpenApprovalRequest     = messagekit.OpenApprovalRequest
	OwnDirectPost           = messagekit.OwnDirectPost
	ReplayedComment         = messagekit.ReplayedComment
	RoleHolderReply         = messagekit.RoleHolderReply
)

var (
	ErrReplyOutsideOwner = messagekit.ErrReplyOutsideOwner
)

func AcceptedMessageOf(accepted messagekit.AcceptedCommentDelivery) eventkit.AcceptedDelivery {
	return messagekit.AcceptedMessageOf(accepted)
}

func AddressedToSQL(post string) string {
	return messagekit.AddressedToSQL(post)
}

func ApplyApprovals(id string, latest int, retired bool, facts messagekit.ApprovalFacts) *model.ArtifactApproval {
	return messagekit.ApplyApprovals(id, latest, retired, facts)
}

func ApprovalTargets(artifacts []*model.Artifact) []string {
	return messagekit.ApprovalTargets(artifacts)
}

func AttemptsAsCommitted(deliveries []model.CommentDelivery) []model.CommentDelivery {
	return messagekit.AttemptsAsCommitted(deliveries)
}

func AttemptsWithheld(ctx context.Context, q wirekit.Queryer, ids ...string) (bool, error) {
	return messagekit.AttemptsWithheld(ctx, q, ids...)
}

func CommentsOwedIndexSQL(column string) string {
	return messagekit.CommentsOwedIndexSQL(column)
}

func DirectPostDeliveries(deliveries []model.CommentDelivery) []model.CommentDelivery {
	return messagekit.DirectPostDeliveries(deliveries)
}

func DirectPostOwner(ctx context.Context, q wirekit.Queryer, id string) (bool, string, string, bool, error) {
	return messagekit.DirectPostOwner(ctx, q, id)
}

func DirectPostPayloadOf(comment model.Comment) messagekit.DirectPostPayload {
	return messagekit.DirectPostPayloadOf(comment)
}

func DispatchPostKind(eventType string) string {
	return messagekit.DispatchPostKind(eventType)
}

func ListAnswerKeyFor(r *http.Request, route string, owner string, etag string, begun wirekit.ListReadBegun) wirekit.ListAnswerKey {
	return messagekit.ListAnswerKeyFor(r, route, owner, etag, begun)
}

func LoadAnswerTargets(ctx context.Context, q wirekit.Queryer, comments []model.Comment) error {
	return messagekit.LoadAnswerTargets(ctx, q, comments)
}

func MessageDeliveryOf(delivery model.CommentDelivery) model.MessageDelivery {
	return messagekit.MessageDeliveryOf(delivery)
}

func MessageMention(ctx context.Context, q wirekit.Queryer, id string) (*string, error) {
	return messagekit.MessageMention(ctx, q, id)
}

func MessageMentionSQL(post string) string {
	return messagekit.MessageMentionSQL(post)
}

func MessageMentions(ctx context.Context, q wirekit.Queryer, ids []string) (map[string]string, error) {
	return messagekit.MessageMentions(ctx, q, ids)
}

func MessageOfComment(comment model.Comment) model.Message {
	return messagekit.MessageOfComment(comment)
}

func MessageRouteOf(r *http.Request) (messagekit.MessageRoute, bool) {
	return messagekit.MessageRouteOf(r)
}

func MessageRouteRefusal(err error) error {
	return messagekit.MessageRouteRefusal(err)
}

func NewShapedMessage(message model.Message, trees bool) wirekit.ShapedMessage {
	return messagekit.NewShapedMessage(message, trees)
}

func NewestListedVersion(artifact *model.Artifact) int {
	return messagekit.NewestListedVersion(artifact)
}

func QueueApprovalFacts(ctx context.Context, b *pgx.Batch, keys []string, reviews string, requests string, requestsAtCut string) messagekit.ApprovalFacts {
	return messagekit.QueueApprovalFacts(ctx, b, keys, reviews, requests, requestsAtCut)
}

func QueueApprovals(ctx context.Context, b *pgx.Batch, artifacts []*model.Artifact, newest func(*model.Artifact) int) func() {
	return messagekit.QueueApprovals(ctx, b, artifacts, newest)
}

func QueueWithheldAttempts(ctx context.Context, b *pgx.Batch, posts []model.Comment) func() {
	return messagekit.QueueWithheldAttempts(ctx, b, posts)
}

func ReadableReplies(ctx context.Context, q wirekit.Queryer, replies []model.Comment) ([]model.Comment, error) {
	return messagekit.ReadableReplies(ctx, q, replies)
}

func ReadersAttempt(ctx context.Context, q wirekit.Queryer, attempt model.CommentDelivery) (model.CommentDelivery, bool, error) {
	return messagekit.ReadersAttempt(ctx, q, attempt)
}

func ScanOpenApprovalRequest(row pgx.Row) (string, messagekit.OpenApprovalRequest, error) {
	return messagekit.ScanOpenApprovalRequest(row)
}

func SeenToSpeakInDirectConversation(ctx context.Context, q wirekit.Queryer, owner string, head string, session string, post string, attempt int, viewer model.Viewer) (bool, error) {
	return messagekit.SeenToSpeakInDirectConversation(ctx, q, owner, head, session, post, attempt, viewer)
}

func SeesDirectPost(ctx context.Context, q wirekit.Queryer, id string, viewer model.Viewer) (bool, error) {
	return messagekit.SeesDirectPost(ctx, q, id, viewer)
}

func ShapedMessageOf(comment displaymodel.ShapedComment) wirekit.ShapedMessage {
	return messagekit.ShapedMessageOf(comment)
}

func SpokeInDirectConversation(ctx context.Context, q wirekit.Queryer, owner string, head string, session string) (bool, error) {
	return messagekit.SpokeInDirectConversation(ctx, q, owner, head, session)
}

func SupersededText(what string, untried bool) string {
	return messagekit.SupersededText(what, untried)
}

func V2Page(r *http.Request) *keyset.Page {
	return messagekit.V2Page(r)
}

func VisiblePersonMentions(ctx context.Context, q wirekit.Queryer, write threads.Write, people []string, explicit []string) ([]string, error) {
	return messagekit.VisiblePersonMentions(ctx, q, write, people, explicit)
}

func WithholdAttempts(ctx context.Context, q wirekit.Queryer, posts []model.Comment) error {
	return messagekit.WithholdAttempts(ctx, q, posts)
}

func WriteCommentListText(w io.Writer, rows []*messagekit.CommentListRow, first bool) {
	messagekit.WriteCommentListText(w, rows, first)
}

func actsForSuccessorPrincipal(actor model.Actor, actsFor string, principal string) bool {
	return messagekit.ActsForSuccessorPrincipal(actor, actsFor, principal)
}

func messageRouteCode(r *http.Request, code apicode.Code) apicode.Code {
	return messagekit.MessageRouteCode(r, code)
}

func queueNamesSeen(ctx context.Context, b *pgx.Batch, askIDs []string) func(string, string) bool {
	return messagekit.QueueNamesSeen(ctx, b, askIDs)
}
