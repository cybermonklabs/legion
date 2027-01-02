package conversationkit

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type storedSuggestion struct {
	model.Suggestion
	Kind string `json:"kind,omitempty"`
}

func CommentRowID() string {
	return uuid.NewString()
}

func ReadNewComment(ctx context.Context, tx pgx.Tx, comment model.Comment) (core.CommentReads, error) {
	var reads core.CommentReads
	b := &pgx.Batch{}
	b.Queue(`select clock_timestamp(), now()`).QueryRow(func(row pgx.Row) error {
		return row.Scan(&reads.CreatedAt, &reads.Started)
	})
	graphstore.QueueScopeOf(b, comment.IssueKey, comment.ArtifactID, &reads.Project, &reads.Parties)
	index, err := refs.QueueItemIndex(b, refs.ItemComment, comment.ID)
	if err != nil {
		return core.CommentReads{}, err
	}
	refs.QueueHeldTargets(b, string(refs.ItemComment), comment.ID, &reads.Item.Held)
	if comment.AskID != nil {
		asks.QueueFollowersUnchecked(b, *comment.AskID, &reads.Followers)
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return core.CommentReads{}, err
	}
	if reads.Item.Index, err = index.Index(ctx, tx); err != nil {
		return core.CommentReads{}, err
	}
	return reads, nil
}

func QueueCommentRow(
	ctx context.Context, tx pgx.Tx, queue core.WriteQueue, comment *model.Comment, visibility, suggestionKind string, reads core.CommentReads,
	placed ...graphstore.Tuple,
) (CommentStoreWrite, error) {
	author, err := core.EncodeJSON(comment.Author)
	if err != nil {
		return CommentStoreWrite{}, err
	}
	var anchor any
	if comment.Anchor != nil {
		if anchor, err = core.EncodeJSON(comment.Anchor); err != nil {
			return CommentStoreWrite{}, err
		}
	}
	var suggestion any
	if comment.Suggestion != nil {
		if suggestion, err = core.EncodeJSON(storedSuggestion{Suggestion: *comment.Suggestion, Kind: suggestionKind}); err != nil {
			return CommentStoreWrite{}, err
		}
	}
	comment.CreatedAt = reads.CreatedAt
	stored, err := CommentStored(ctx, tx, comment.ID, comment.Author, comment.CreatedAt, visibility, comment.Anchor, comment.ArtifactID, reads.Project, reads.Parties, placed...)
	if err != nil {
		return CommentStoreWrite{}, err
	}
	if !stored.Unprojected {
		if err := queue.Queue(func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, stored.Written)
			return nil
		}); err != nil {
			return CommentStoreWrite{}, err
		}
	}
	nodeKind, nodeAddress := stored.RowNode()
	quote, occurrence := ReplyQuote(comment.ReplyBlock)
	var checkInID *string
	var checkInDueAt *time.Time
	if report := comment.CheckInReport; report != nil {
		checkInID, checkInDueAt = &report.CheckInID, &report.DueAt
	}
	if err := core.QueueExec(queue, `
		insert into comments (id, issue_key, artifact_id, direct_session_id, broadcast_id, broadcast_position, author, body, anchor, reply_to,
		                      ask_id, turn, suggestion, replies_to_block, replies_to_quote, replies_to_occurrence, answers, node_kind,
		                      node_address, created_at, note, check_in_id, check_in_due_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23)
	`, comment.ID, comment.IssueKey, comment.ArtifactID, comment.DirectSessionID, comment.BroadcastID, comment.BroadcastPosition, author,
		comment.Body, anchor, comment.ReplyTo, comment.AskID, comment.Turn, suggestion, comment.RepliesToBlock, quote, occurrence,
		comment.Answers, nodeKind, nodeAddress, comment.CreatedAt, comment.Note, checkInID, checkInDueAt); err != nil {
		return CommentStoreWrite{}, err
	}
	return stored, nil
}

func (s *Server) QueueCommentReferences(ctx context.Context, tx pgx.Tx, queue core.WriteQueue, comment model.Comment, reads core.CommentReads) (model.ReferenceChanges, error) {
	pending := refs.PendingSource{IssueKey: comment.IssueKey, ArtifactID: comment.ArtifactID, ReplyTo: comment.ReplyTo, AskID: comment.AskID}
	if comment.Anchor != nil {
		pending.AnchorArtifactID = &comment.Anchor.ArtifactID
	}
	return s.queueItemReferences(ctx, tx, queue, comment.Author, refs.ItemComment, comment.ID, comment.Body, pending, comment.CreatedAt, true, &reads.Item)
}

func (s *Server) QueueCommentCreated(
	ctx context.Context, tx pgx.Tx, queue core.WriteQueue, owner core.Owner, comment *model.Comment, artifactName string,
	thread CommentThreadTarget, waitingOn string, references model.ReferenceChanges, resolved CommentResolution,
	stored CommentStoreWrite, reads core.CommentReads,
) (*model.Event, error) {
	ledger, _ := queue.(*docs.Ledger)
	payload, err := s.CommentEventPayload(ctx, tx, ledger, comment, artifactName, thread.EventThread(waitingOn), references)
	if err != nil {
		return nil, err
	}
	payload.Under = thread.Under.address()
	payload.SuppressRoute, payload.SuppressedRoute, payload.SuppressedRouteSessionID = resolved.routeSuppression()
	payload.MentionsDecideRoutes = resolved.DecidesRoutes
	if comment.AskID != nil {
		payload.AskSessions = AskSessions(reads.Followers, thread.AskAuthorSession, comment.Author)
	}
	logins := events.ThreadLoginsOf(core.CommentThread(*comment))
	if comment.IssueKey == nil && comment.ArtifactID == nil {
		root := comment.Author
		if thread.ReplyRoot != nil {
			root = thread.ReplyRoot.Author
		}
		payload.ThreadLogins, logins = core.DirectThreadLogins(root), nil
	}
	event, err := s.QueueLoggedEvent(queue, model.CommentCreated.New(owner.Event(comment.Author), comment.Author, payload), logins, "comment", comment.ID)
	if err != nil {
		return nil, err
	}
	if stored.Unprojected {
		return event, nil
	}
	cause := stored.Cause
	if cause == 0 {
		cause = graphstore.LatestEvent
	}
	return event, queue.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, stored.Written, cause)
		return graphstore.QueueAuthored(b, graphstore.KindComment, comment.ID, comment.Author, comment.CreatedAt, cause)
	})
}

type CommentStoreWrite struct {
	Written     graphstore.Uncaused `json:"-" dispatch:"private"`
	Unprojected bool                `json:"-" dispatch:"private"`
	Cause       int64               `json:"-" dispatch:"private"`
}

func CommentStored(
	ctx context.Context,
	tx pgx.Tx,
	rowID string,
	author model.Actor,
	at time.Time,
	visibility string,
	anchor *model.Anchor,
	ownerArtifactID *string,
	project string,
	parties []string,
	placed ...graphstore.Tuple,
) (CommentStoreWrite, error) {
	var artifacts []string
	if anchor != nil {
		artifacts = append(artifacts, anchor.ArtifactID)
	}
	if ownerArtifactID != nil {
		artifacts = append(artifacts, *ownerArtifactID)
	}
	addresses, err := artifactAddresses(ctx, tx, artifacts)
	if err != nil {
		return CommentStoreWrite{}, err
	}
	anchorAddress, ownerAddress := "", ""
	if anchor != nil {
		anchorAddress = addresses[anchor.ArtifactID]
	}
	if ownerArtifactID != nil {
		ownerAddress = addresses[*ownerArtifactID]
	}
	if (anchorAddress != "" && !graphstore.AddressFits(anchorAddress)) ||
		(ownerAddress != "" && !graphstore.AddressFits(ownerAddress)) {
		if err := graphstore.CheckVisibilityAdmitted(graphstore.KindComment, rowID, visibility); err != nil {
			return CommentStoreWrite{}, err
		}
		return CommentStoreWrite{Unprojected: true}, nil
	}
	node, tuples := graphstore.CommentFacts(nil, rowID, author, at, graphstore.NoEvent, anchorAddress, ownerAddress, project, parties)
	node.Visibility = visibility
	return CommentStoreWrite{Written: graphstore.PlanUncaused([]graphstore.Node{graphstore.Created(node)}, append(tuples, placed...))}, nil
}

func (w CommentStoreWrite) RowNode() (nodeKind, nodeAddress *string) {
	if w.Unprojected {
		return nil, nil
	}
	node := w.Written.Nodes[0]
	kind := node.Type.Kind()
	return &kind, &node.ID
}

func artifactAddresses(ctx context.Context, q core.Queryer, ids []string) (map[string]string, error) {
	addresses := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return addresses, nil
	}
	rows, err := q.Query(ctx, `select id::text, ref_key from artifacts where id = any($1::uuid[])`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the addresses of %d artifact: %w", len(ids), err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, refKey string
		if err := rows.Scan(&id, &refKey); err != nil {
			return nil, fmt.Errorf("read an artifact's address: %w", err)
		}
		addresses[id] = refKey
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the addresses of %d artifact: %w", len(ids), err)
	}
	return addresses, nil
}
