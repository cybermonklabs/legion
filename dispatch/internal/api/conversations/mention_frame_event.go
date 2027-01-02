package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/conversationkit"
	"github.com/cybermonklabs/legion/dispatch/internal/asks"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/internal/contracts"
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
		payload.Body, payload.BodyTruncated, payload.EditedAt = body, truncated, stored.EditedAt
		if stored.EditedAt != nil {
			payload.Author = created.Actor
		}
		created.Payload = payload
	default:
		members := model.StoredPayloadMembers(payload)
		if err := errors.Join(model.SetStoredMember(members, "body", body), model.SetStoredMember(members, "edited_at", stored.EditedAt)); err != nil {
			return model.Event{}, fmt.Errorf("put the text of comment %s in its mention: %w", stored.ID, err)
		}
		if stored.EditedAt != nil {
			if err := model.SetStoredMember(members, "author", created.Actor); err != nil {
				return model.Event{}, err
			}
		}
		delete(members, "body_truncated")
		if truncated {
			members["body_truncated"] = json.RawMessage("true")
		}
		created.Payload = members
	}
	return created, nil
}

func editor(
	ctx context.Context, q core.Queryer, author model.Actor, edited, ownerColumn, ownerID, postID string, editedAt any,
) (model.Actor, error) {
	var stored []byte
	err := q.QueryRow(ctx, `
		select actor from events
		where `+ownerColumn+` = $1 and type = $2 and payload ->> 'id' = $3
		  and (payload ->> 'edited_at')::timestamptz = $4::timestamptz
		order by seq desc
		limit 1
	`, ownerID, edited, postID, editedAt).Scan(&stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return author, nil
	}
	if err != nil {
		return model.Actor{}, fmt.Errorf("read who edited post %s: %w", postID, err)
	}
	var actor model.Actor
	if err := json.Unmarshal(stored, &actor); err != nil {
		return model.Actor{}, fmt.Errorf("decode who edited post %s: %w", postID, err)
	}
	return actor, nil
}

func (s *Server) loadCommentCreatedEvent(ctx context.Context, q core.Queryer, comment model.Comment) (model.Event, error) {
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

func (s *Server) commentFrameEvent(ctx context.Context, q core.Queryer, comment model.Comment) (model.Event, error) {
	created, err := s.loadCommentCreatedEvent(ctx, q, comment)
	if !errors.Is(err, pgx.ErrNoRows) {
		return created, err
	}
	mentions, err := s.loadCommentMentions(ctx, q, []string{comment.ID})
	if err != nil {
		return model.Event{}, fmt.Errorf("load the mentions of comment %s: %w", comment.ID, err)
	}
	comment.Mentions = mentions[comment.ID]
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
