package api

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (s *server) commentProjectionKind(ctx context.Context, comment model.Comment) (string, error) {
	if comment.Suggestion == nil || comment.Anchor == nil {
		return "", nil
	}
	return s.deps.Docs.SuggestionKind(ctx, comment.Anchor.ArtifactID, comment.Anchor.MarkID)
}

func (s *server) projectThreadMark(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, comment model.Comment, actor model.Actor) error {
	marked := comment
	if marked.Anchor == nil {
		if comment.ReplyTo == nil {
			return nil
		}
		root, err := s.loadComment(ctx, tx, *comment.ReplyTo)
		if err != nil {
			return err
		}
		if root.Anchor == nil {
			return nil
		}
		marked = root
	} else {
		s.registerCommentAnchor(ledger, comment, actor)
	}
	replies, err := s.loadReplyChain(ctx, tx, everyReader, "reply_to", marked.ID)
	if err != nil {
		return err
	}
	replies = withWrittenReply(replies, comment)
	projectionKind := ""
	kind, kindErr := s.commentProjectionKind(ctx, marked)
	if kindErr != nil && !errors.Is(kindErr, docs.ErrAnchorMissing) {
		return kindErr
	}
	if kindErr == nil {
		projectionKind = kind
	}
	return s.deps.Docs.ProjectMark(ctx, marked.Anchor.ArtifactID, marked.Anchor.MarkID,
		commentMarkRecord(marked, replies, projectionKind), actor)
}

func withWrittenReply(replies []model.Comment, written model.Comment) []model.Comment {
	for index := range replies {
		if replies[index].ID == written.ID {
			replies[index] = written
			break
		}
	}
	return replies
}

func commentMarkRecord(comment model.Comment, replies []model.Comment, suggestionKind string) docs.MarkRecord {
	record := docs.MarkRecord{
		Kind:      "comment",
		By:        docs.MarkAuthorOf(comment.Author),
		CreatedAt: timestampValue(comment.CreatedAt),
		Text:      comment.Body,
		Resolved:  comment.Resolved,
		Replies:   make([]docs.MarkReply, 0, len(replies)),
	}
	for _, reply := range replies {
		record.Replies = append(record.Replies, docs.MarkReply{
			By:   docs.MarkAuthorOf(reply.Author),
			Text: reply.Body,
			At:   timestampValue(reply.CreatedAt),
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

type commentEventThread struct {
	AskQuestion  string
	AskState     string
	AskWaitingOn string
	ThreadRootID string
}

type commentWriteResponse struct {
	shapedComment
	AskWaitingOn string   `json:"ask_waiting_on,omitempty"`
	People       []string `json:"people,omitempty"`
	JoinedThread string   `json:"joined_thread,omitempty" description:"The first comment of a thread this write made the calling session follow, so a person's later replies there reach it: the new comment where it starts a thread, else the thread's first comment where the session had neither written in it nor followed it, or had left it since. Absent otherwise, on a reply to an ask, on the answer to a mention's delivery and for a person's write."`
}

func (s *server) commentEventPayload(ctx context.Context, q queryer, ledger *docs.Ledger, comment *model.Comment, artifactName string, thread commentEventThread, changes model.ReferenceChanges) (model.CommentEventPayload, error) {
	if err := hydrateCommentReplyBlocks(withHeldViewer(ctx, *model.ServerViewer), q, everyReader, comment); err != nil {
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
	payload.Comment.Anchor = anchorTheWriteLeft(ledger, comment.ID, comment.Anchor)
	if projects != nil && viewerHidesRows(ctx) {
		sees := projectSeen(ctx)
		if slices.ContainsFunc(*projects, func(project string) bool { return !sees(project) }) {
			block := *comment.ReplyBlock
			block.Text, block.Quote, block.Occurrence = "", nil, nil
			comment.ReplyBlock = &block
		}
	}
	payload.Body, payload.BodyTruncated = model.EventBody(comment.Body)
	if comment.ArtifactID == nil {
		return payload, nil
	}
	if err := q.QueryRow(ctx, `select coalesce(project_key, ''), slug from artifacts where id = $1`, *comment.ArtifactID).Scan(&payload.ProjectKey, &payload.ArtifactSlug); err != nil {
		return model.CommentEventPayload{}, fmt.Errorf("load artifact comment event owner: %w", err)
	}
	return payload, nil
}

func replyBlockSourceProjects(ctx context.Context, q queryer, block *model.ReplyBlock) (*[]string, error) {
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

func (s *server) commentCorrectionPayload(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, comment *model.Comment, artifactName string, changes model.ReferenceChanges) (model.CommentEventPayload, *events.Logins, error) {
	var thread commentEventThread
	if comment.ReplyTo != nil {
		thread.ThreadRootID = *comment.ReplyTo
	}
	payload, err := s.commentEventPayload(ctx, tx, ledger, comment, artifactName, thread, changes)
	if err != nil {
		return model.CommentEventPayload{}, nil, err
	}
	if comment.DeletedAt != nil {
		payload.ReplyBlock = deleteEventReplyBlock(payload.ReplyBlock)
	}
	return payload, events.ThreadLoginsOf(commentThread(*comment)), nil
}

func (s *server) commentArtifactName(ctx context.Context, q queryer, comment model.Comment) (string, error) {
	if comment.Anchor == nil {
		return "", nil
	}
	var name string
	if err := q.QueryRow(ctx, `select name from artifacts where id = $1`, comment.Anchor.ArtifactID).Scan(&name); err != nil {
		return "", err
	}
	return name, nil
}

func (s *server) registerCommentAnchor(ledger *docs.Ledger, comment model.Comment, actor model.Actor) {
	if comment.Anchor == nil {
		return
	}
	comment.Anchor = anchorTheWriteLeft(ledger, comment.ID, comment.Anchor)
	kind := docs.MarkComment
	if comment.Suggestion != nil {
		kind = docs.MarkSuggestion
	}
	ledger.RegisterPendingAnchor(docs.PendingAnchor{
		ID: comment.ID, Kind: kind, Anchor: *comment.Anchor, Open: !comment.Resolved,
		Event: func(ctx context.Context, tx pgx.Tx) (func(docs.AnchorRefresh) (model.Event, error), error) {
			return s.commentAnchorRefreshEvent(ctx, tx, comment, actor, true)
		},
	})
}

func (s *server) commentAnchorRefreshEvent(ctx context.Context, tx pgx.Tx, comment model.Comment, actor model.Actor, stored bool) (func(docs.AnchorRefresh) (model.Event, error), error) {
	row := comment
	row.Mentions, row.Deliveries = []model.Mention{}, []model.CommentDelivery{}
	if stored {
		hydrated, err := s.hydrateCommentSideTables(ctx, tx, everyReader, []model.Comment{row})
		if err != nil {
			return nil, fmt.Errorf("load refreshed comment %q: %w", comment.ID, err)
		}
		row = hydrated[0]
		for index := range row.Deliveries {
			row.Deliveries[index].FirstTriedAt, row.Deliveries[index].StoppedAt = nil, nil
		}
	}
	if row.DeletedAt != nil {
		row.ReplyBlock = deleteEventReplyBlock(row.ReplyBlock)
	}
	anchor := *comment.Anchor
	var payload model.CommentEventPayload
	if err := tx.QueryRow(ctx, `
		select name, coalesce(project_key, ''), slug
		from artifacts where id = $1
	`, anchor.ArtifactID).Scan(&payload.ArtifactName, &payload.ProjectKey, &payload.ArtifactSlug); err != nil {
		return nil, fmt.Errorf("load refreshed comment %q artifact: %w", comment.ID, err)
	}
	return func(refreshed docs.AnchorRefresh) (model.Event, error) {
		moved := refreshed.Anchor
		payload := payload
		payload.Comment = row
		payload.Comment.Anchor = &moved
		payload.Body, payload.BodyTruncated = model.EventBody(row.Body)
		payload.ClearedBlockID = refreshed.ClearedBlockID
		orphanedBefore := refreshed.OrphanedBefore
		payload.OrphanedBefore = &orphanedBefore
		return model.Event{
			IssueKey: row.IssueKey, ArtifactID: row.ArtifactID,
			Type: "comment.anchor_refreshed", Actor: actor, Payload: payload,
		}, nil
	}, nil
}
