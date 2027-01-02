package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func commentExpectsReply(comment model.Comment) contracts.ExpectsReply {
	if comment.AskID == nil && comment.ReplyTo == nil {
		return contracts.ExpectsReplyUnset
	}
	return contracts.ExpectsReplyOptional
}

func mentionFrameEvent(created model.Event, stored model.Comment) (model.Event, error) {
	body, truncated := model.EventBody(stored.Body)
	switch payload := created.Payload.(type) {
	case model.CommentEventPayload:
		payload.Body, payload.BodyTruncated, payload.EditedAt, payload.ReplyBlock = body, truncated, stored.EditedAt, stored.ReplyBlock
		if stored.EditedAt != nil {
			payload.Author = created.Actor
		}
		created.Payload = payload
	default:
		members := model.StoredPayloadMembers(payload)
		if err := errors.Join(model.SetStoredMember(members, "body", body), model.SetStoredMember(members, "edited_at", stored.EditedAt),
			model.SetStoredMember(members, "reply_block", stored.ReplyBlock)); err != nil {
			return model.Event{}, fmt.Errorf("put the text of comment %s in its mention: %w", stored.ID, err)
		}
		if stored.EditedAt != nil {
			if err := model.SetStoredMember(members, "author", created.Actor); err != nil {
				return model.Event{}, err
			}
		}
		for _, name := range slices.Concat(contracts.StoredOnlyFields(), contracts.ReferenceListFields(), []string{"body_truncated"}) {
			delete(members, name)
		}
		if truncated {
			members["body_truncated"] = json.RawMessage("true")
		}
		created.Payload = members
	}
	return created, nil
}

type directPostFramePayload struct {
	core.DirectPostPayload `dispatch:"private"`
	ReplyWith              directPostReplyWith `json:"reply_with"`
}

type directPostReplyWith struct {
	Command string `json:"command"`
}

func directPostFrame(created model.Event, stored model.Comment, deliveries []model.CommentDelivery) (model.Event, error) {
	payload, ok := created.Payload.(core.DirectPostPayload)
	if !ok {
		return model.Event{}, fmt.Errorf("the comment.created of direct post %s carries a %T, not a direct post's payload", stored.ID, created.Payload)
	}
	payload.Body, payload.BodyTruncated = model.EventBody(stored.Body)
	payload.EditedAt, payload.DirectSessionID, payload.ReplyBlock = stored.EditedAt, stored.DirectSessionID, blockNamedAsAMessages(stored.ReplyBlock)
	payload.Deliveries = core.DirectPostDeliveries(deliveries)
	created.Payload = directPostFramePayload{
		DirectPostPayload: payload,
		ReplyWith:         directPostReplyWith{Command: "dispatch message --in-reply-to " + stored.ID + " --body '…'"},
	}
	return created, nil
}

func blockNamedAsAMessages(stored *model.ReplyBlock) *model.ReplyBlock {
	if stored == nil {
		return nil
	}
	block := *stored
	if address, comments := strings.CutPrefix(block.Node, string(refs.ItemComment)+"/"); comments {
		block.Node = string(refs.ItemMessage) + "/" + address
	}
	return &block
}

func editor(ctx context.Context, q core.Queryer, author model.Actor, comment model.Comment) (model.Actor, error) {
	ownerColumn, ownerID := commentEventOwner(comment)
	var stored []byte
	err := q.QueryRow(ctx, `
		select actor from events
		where `+ownerColumn+` = $1 and type in ('`+model.CommentEdited.Type()+`', '`+model.MessageEdited.Type()+`') and payload ->> 'id' = $2
		  and (payload ->> 'edited_at')::timestamptz = $3::timestamptz
		order by seq desc
		limit 1
	`, ownerID, comment.ID, comment.EditedAt).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return author, nil
	}
	if err != nil {
		return model.Actor{}, fmt.Errorf("read who edited comment %s: %w", comment.ID, err)
	}
	var actor model.Actor
	if err := json.Unmarshal(stored, &actor); err != nil {
		return model.Actor{}, fmt.Errorf("decode who edited comment %s: %w", comment.ID, err)
	}
	return actor, nil
}

func (s *Server) loadCommentCreatedEvent(ctx context.Context, q core.Queryer, comment model.Comment) (model.Event, error) {
	if comment.IssueKey == nil && comment.ArtifactID == nil {
		return s.loadDirectPostCreatedEvent(ctx, q, comment.ID)
	}
	ownerColumn, ownerID := commentEventOwner(comment)
	var event model.Event
	var actor, payload []byte
	if err := q.QueryRow(ctx, core.EventSelect+`
		where e.`+ownerColumn+` = $1 and e.type = 'comment.created' and e.payload ->> 'id' = $2
		order by e.seq desc
		limit 1
	`, ownerID, comment.ID).Scan(
		&event.ID, &event.IssueKey, &event.ArtifactID, &event.Project, &event.Seq, &event.Type,
		&actor, &event.Notify, &event.CreatedAt, &payload,
	); err != nil {
		return model.Event{}, err
	}
	if err := json.Unmarshal(actor, &event.Actor); err != nil {
		return model.Event{}, fmt.Errorf("decode comment-created event actor: %w", err)
	}
	sorted, err := model.SortedMembers(payload)
	if err != nil {
		return model.Event{}, fmt.Errorf("decode comment-created event payload: %w", err)
	}
	event.Payload = sorted
	return event, nil
}

func (s *Server) loadDirectPostCreatedEvent(ctx context.Context, q core.Queryer, id string) (model.Event, error) {
	var event model.Event
	var actor, payload []byte
	if err := q.QueryRow(ctx, core.EventSelect+`
		where e.type = 'comment.created' and e.payload ->> 'id' = $1
		order by e.id
		limit 1
	`, id).Scan(
		&event.ID, &event.IssueKey, &event.ArtifactID, &event.Project, &event.Seq, &event.Type,
		&actor, &event.Notify, &event.CreatedAt, &payload,
	); err != nil {
		return model.Event{}, err
	}
	if err := json.Unmarshal(actor, &event.Actor); err != nil {
		return model.Event{}, fmt.Errorf("decode the direct post's comment.created actor: %w", err)
	}
	var cut core.DirectPostPayload
	if err := json.Unmarshal(payload, &cut); err != nil {
		return model.Event{}, fmt.Errorf("decode the direct post's comment.created payload: %w", err)
	}
	event.Payload = cut
	return event, nil
}

func (s *Server) commentFrameEvent(ctx context.Context, q core.Queryer, comment model.Comment) (model.Event, error) {
	created, err := s.loadCommentCreatedEvent(ctx, q, comment)
	if !errors.Is(err, pgx.ErrNoRows) {
		return created, err
	}
	mentions, err := s.LoadCommentMentions(ctx, q, []string{comment.ID})
	if err != nil {
		return model.Event{}, fmt.Errorf("load the mentions of comment %s: %w", comment.ID, err)
	}
	comment.Mentions = mentions[comment.ID]
	if comment.IssueKey == nil && comment.ArtifactID == nil {
		return model.Event{
			Type: model.CommentCreated.Type(), Actor: comment.Author, CreatedAt: comment.CreatedAt, Payload: core.DirectPostPayloadOf(comment),
		}, nil
	}
	artifactName, err := conversationkit.Of(s.Server).CommentArtifactName(ctx, q, comment)
	if err != nil {
		return model.Event{}, fmt.Errorf("load the document comment %s is anchored in: %w", comment.ID, err)
	}
	owner := core.OwnerOf(comment.IssueKey, comment.ArtifactID)
	thread := conversationkit.CommentThreadTarget{ReplyTo: comment.ReplyTo}
	var waitingOn string
	var sessions []string
	if comment.AskID != nil {
		if thread, err = conversationkit.Of(s.Server).DescribeAsk(ctx, q, owner, comment.AskID); err != nil {
			return model.Event{}, fmt.Errorf("load the ask comment %s is in the thread of: %w", comment.ID, err)
		}
		followers, err := asks.FollowersUnchecked(ctx, q, *comment.AskID)
		if err != nil {
			return model.Event{}, err
		}
		sessions = conversationkit.AskSessions(followers, thread.AskAuthorSession, comment.Author)
		if thread.AskMoved || comment.Turn != nil {
			waitingOn = thread.WaitingOnAfter(comment.Turn)
		}
	}
	payload, err := conversationkit.Of(s.Server).CommentEventPayload(ctx, q, nil, &comment, artifactName, thread.EventThread(waitingOn), model.ReferenceChanges{})
	if err != nil {
		return model.Event{}, err
	}
	payload.AskSessions = sessions
	event := model.CommentCreated.New(owner.Event(comment.Author), comment.Author, payload)
	event.CreatedAt = comment.CreatedAt
	if event.Project, _, err = graphstore.ScopeOf(ctx, q, comment.IssueKey, comment.ArtifactID); err != nil {
		return model.Event{}, err
	}
	return event, nil
}

func commentEventOwner(comment model.Comment) (column, id string) {
	switch {
	case comment.IssueKey != nil:
		return "issue_key", *comment.IssueKey
	case comment.ArtifactID != nil:
		return "artifact_id", *comment.ArtifactID
	}
	return "issue_key", ""
}
