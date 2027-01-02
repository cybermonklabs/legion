package conversationkit

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *Server) CommentProjectionKind(ctx context.Context, comment model.Comment) (string, error) {
	if comment.Suggestion == nil || comment.Anchor == nil {
		return "", nil
	}
	return s.Deps.Docs.SuggestionKind(ctx, comment.Anchor.ArtifactID, comment.Anchor.MarkID)
}

func CommentMarkRecord(comment model.Comment, replies []model.Comment, suggestionKind string) docs.MarkRecord {
	TimestampValue := apiform.Timestamp
	record := docs.MarkRecord{
		Kind:      "comment",
		By:        docs.MarkAuthorOf(comment.Author),
		CreatedAt: TimestampValue(comment.CreatedAt),
		Text:      comment.Body,
		Resolved:  comment.Resolved,
		Replies:   make([]docs.MarkReply, 0, len(replies)),
	}
	for _, reply := range replies {
		record.Replies = append(record.Replies, docs.MarkReply{
			By:   docs.MarkAuthorOf(reply.Author),
			Text: reply.Body,
			At:   apiform.Timestamp(reply.CreatedAt),
		})
	}
	if comment.Suggestion != nil {
		record.Kind = suggestionKind
		record.Content = comment.Suggestion.ReplaceWith
		record.Status = "pending"
		if comment.Suggestion.Accepted != nil {
			if *comment.Suggestion.Accepted {
				record.Status = "accepted"
			} else {
				record.Status = "rejected"
			}
		}
	}
	return record
}

type CommentEventThread struct {
	AskQuestion  string
	AskState     string
	AskWaitingOn string
	ThreadRootID string
}

type CommentWriteResponse struct {
	displaymodel.ShapedComment
	AskWaitingOn string   `json:"ask_waiting_on,omitempty"`
	People       []string `json:"people,omitempty"`
	JoinedThread string   `json:"joined_thread,omitempty" description:"The first comment of a thread this write made the calling session follow, so a person's later replies there reach it: the new comment where it starts a thread, else the thread's first comment where the session had neither written in it nor followed it, or had left it since. Absent otherwise, on a reply to an ask, on the answer to a mention's delivery and for a person's write."`
	Under        string   `json:"under,omitempty" description:"The canonical dispatch:// address of the node of the issue's conversation tree the comment was written under; absent when the write named no under, and on a comment under an ask or a comment, which is the reply to it."`
}

func (s *Server) CommentEventPayload(ctx context.Context, q core.Queryer, ledger *docs.Ledger, comment *model.Comment, artifactName string, thread CommentEventThread, changes model.ReferenceChanges) (model.CommentEventPayload, error) {
	if err := HydrateCommentReplyBlocks(core.WithHeldViewer(ctx, *model.ServerViewer), q, core.EveryReader, comment); err != nil {
		return model.CommentEventPayload{}, fmt.Errorf("load the block comment %s answers: %w", comment.ID, err)
	}
	projects, err := replyBlockSourceProjects(ctx, q, comment.ReplyBlock)
	if err != nil {
		return model.CommentEventPayload{}, err
	}
	payload := model.CommentEventPayload{
		Comment:                 *comment,
		ReplyBlockProjects:      projects,
		ArtifactName:            artifactName,
		AskQuestion:             thread.AskQuestion,
		AskState:                thread.AskState,
		AskWaitingOn:            thread.AskWaitingOn,
		ThreadRootID:            thread.ThreadRootID,
		ReferenceChangesPayload: model.NewReferenceChangesPayload(changes),
	}
	payload.Comment.Anchor = AnchorTheWriteLeft(ledger, comment.ID, comment.Anchor)
	if projects != nil && core.ViewerHidesRows(ctx) {
		sees := core.ProjectSeen(ctx)
		if slices.ContainsFunc(*projects, func(project string) bool { return !sees(project) }) {
			block := *comment.ReplyBlock
			block.Text, block.Quote, block.Occurrence = "", nil, nil
			comment.ReplyBlock = &block
		}
	}
	payload.Body, payload.BodyTruncated = model.EventBody(comment.Body)
	_, payload.ProjectKey, payload.ArtifactSlug, err = s.OwnerAddress(ctx, q, core.Owner{ArtifactID: comment.ArtifactID})
	return payload, err
}

func replyBlockSourceProjects(ctx context.Context, q core.Queryer, block *model.ReplyBlock) (*[]string, error) {
	if block == nil {
		return nil, nil
	}
	kind, id, _, ok := refs.ParseItemBlockNode(block.Node)
	if !ok || kind != refs.ItemComment {
		return nil, nil
	}
	var generatedBody *string
	err := q.QueryRow(ctx, `
		select case when author->>'kind' = 'system' and author->>'id' = $2 then body end
		from comments where id = $1
	`, id, contracts.DispatchStatusCommentActor).Scan(&generatedBody)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load the source of reply block %s: %w", block.Node, err)
	}
	projects := []string{}
	if generatedBody != nil {
		if source := contracts.DispatchStatusCommentProjects(*generatedBody); len(source) > 0 {
			projects = source
		}
	}
	return &projects, nil
}

// MissingComment is the refusal for an id that no comment has, and for a comment that its caller may not read.
func MissingComment(id string) error {
	return core.Errorf(apicode.CommentNotFound, "no comment has the id %s", id)
}

// ErrAnchorDocumentMissing is a comment whose anchor names a document that has no row.
var ErrAnchorDocumentMissing = fmt.Errorf("the document that the comment's anchor names is missing: %w", pgx.ErrNoRows)

func (s *Server) CommentArtifactName(ctx context.Context, q core.Queryer, comment model.Comment) (string, error) {
	if comment.Anchor == nil {
		return "", nil
	}
	var name string
	err := q.QueryRow(ctx, `select name from artifacts where id = $1`, comment.Anchor.ArtifactID).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrAnchorDocumentMissing
	}
	return name, err
}

func (s *Server) RegisterCommentAnchor(ledger *docs.Ledger, comment model.Comment, actor model.Actor) {
	if comment.Anchor == nil {
		return
	}
	comment.Anchor = AnchorTheWriteLeft(ledger, comment.ID, comment.Anchor)
	kind := docs.MarkComment
	if comment.Suggestion != nil {
		kind = docs.MarkSuggestion
	}
	ledger.RegisterPendingAnchor(docs.PendingAnchor{
		ID: comment.ID, Kind: kind, Anchor: *comment.Anchor, Open: !comment.Resolved,
		Event: func(ctx context.Context, tx pgx.Tx) (func(model.AnchorRefresh) (model.Event, error), error) {
			return s.CommentAnchorRefreshEvent(ctx, tx, comment, actor, true)
		},
	})
}

func (s *Server) CommentAnchorRefreshEvent(ctx context.Context, tx pgx.Tx, comment model.Comment, actor model.Actor, stored bool) (func(model.AnchorRefresh) (model.Event, error), error) {
	row := comment
	row.Mentions, row.Deliveries = []model.Mention{}, []model.CommentDelivery{}
	if stored {
		hydrated, err := s.HydrateCommentSideTables(ctx, tx, core.EveryReader, []model.Comment{row})
		if err != nil {
			return nil, fmt.Errorf("load refreshed comment %q: %w", comment.ID, err)
		}
		row = hydrated[0]
		for index := range row.Deliveries {
			row.Deliveries[index].FirstTriedAt, row.Deliveries[index].StoppedAt = nil, nil
		}
	}
	if row.DeletedAt != nil {
		row.ReplyBlock = DeleteEventReplyBlock(row.ReplyBlock)
	}
	anchor := *comment.Anchor
	var payload model.CommentEventPayload
	if err := tx.QueryRow(ctx, `
		select name, coalesce(project_key, ''), slug
		from artifacts where id = $1
	`, anchor.ArtifactID).Scan(&payload.ArtifactName, &payload.ProjectKey, &payload.ArtifactSlug); err != nil {
		return nil, fmt.Errorf("load refreshed comment %q artifact: %w", comment.ID, err)
	}
	return func(refreshed model.AnchorRefresh) (model.Event, error) {
		moved := refreshed.Anchor
		payload := payload
		payload.Comment = row
		payload.Comment.Anchor = &moved
		payload.Body, payload.BodyTruncated = model.EventBody(row.Body)
		payload.ClearedBlockID = refreshed.ClearedBlockID
		orphanedBefore := refreshed.OrphanedBefore
		payload.OrphanedBefore = &orphanedBefore
		return model.CommentAnchorRefreshed.New(core.OwnerOf(row.IssueKey, row.ArtifactID).Event(actor), actor, payload), nil
	}, nil
}
