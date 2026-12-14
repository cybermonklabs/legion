package api

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// fixtureCommentInput imports a historical comment, including its source resolution metadata.
// Replies name source identities; anchors use ordinary selection rules. Mention target/mode
// facts remain, but no current role is resolved and no delivery is owed.
type fixtureCommentInput struct {
	Issue    *string                 `json:"issue"`
	Artifact *string                 `json:"artifact"`
	Comment  fixtureCommentRecord    `json:"comment" required:"true"`
	IDs      []fixtureImportIdentity `json:"ids" required:"true"`
}

type fixtureCommentRecord struct {
	SourceID     string             `json:"source_id" required:"true"`
	ID           string             `json:"id" required:"true"`
	Author       model.Actor        `json:"author" required:"true"`
	CreatedAt    time.Time          `json:"created_at" required:"true"`
	SourceBody   *string            `json:"source_body" required:"true"`
	SourceSHA256 string             `json:"source_sha256" required:"true"`
	ReplyTo      *string            `json:"reply_to"`
	Answers      *string            `json:"answers"`
	AskID        *string            `json:"ask_id"`
	Turn         *string            `json:"turn"`
	Anchor       *model.AnchorInput `json:"anchor"`
	HandedBack   bool               `json:"handed_back"`
	Resolved     bool               `json:"resolved"`
	ResolvedBy   *model.Actor       `json:"resolved_by"`
	ResolvedAt   *time.Time         `json:"resolved_at"`
	// ReplyBlock is the block the source reply quotes, its reply_block as the source read answered
	// it, SourceOrigins the source's origins, canonical first, which its excerpt was cut under, and
	// CopyBlockID the copy's id of that block as envoy-dispatch fixture-reply-check answered it.
	ReplyBlock    *replyBlockRead `json:"reply_block"`
	SourceOrigins []string        `json:"source_origins"`
	CopyBlockID   *string         `json:"copy_block_id"`
}

// fixtureCommentWrite is private to the authenticated fixture boundary. Ordinary inputs cannot
// populate it. The shared writer keeps its clocks, UUID generation, attribution and deliveries
// when this argument is nil.
type fixtureCommentWrite struct {
	ID, SourceID, SourceSHA256 string
	Author                     model.Actor
	CreatedAt                  time.Time
	ReplyTo, AskID             *string
	HandedBack                 bool
	Resolved                   bool
	ResolvedBy                 *model.Actor
	ResolvedAt                 *time.Time
	Allocated                  []string
	Unresolved                 []docs.ImportedReference
	Reply                      *fixtureReplyBlockWrite
}

type fixtureCommentReceipt struct {
	fixtureItemReceipt
	Comment           model.Comment        `json:"comment"`
	ReplyBlockMapping *fixtureBlockMapping `json:"reply_block_mapping"`
}

func (s *server) importCommentFixture(w http.ResponseWriter, r *http.Request) {
	if !s.requireFixtureHooks(w, r) {
		return
	}
	var input fixtureCommentInput
	if err := decodeFixtureJSON(r, &input, maxJSONRequestBytes, errJSONTooLarge); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	comment, fixture, err := input.request(s.deps.Origins)
	if err != nil {
		s.writeFixtureImportError(w, r, err)
		return
	}
	target, err := s.fixtureItemOwner(r, input.Issue, input.Artifact, "a comment")
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeComment(w, r.WithContext(store.WithHistoricalEvents(r.Context())), target, comment, fixture)
}

func (input fixtureCommentInput) request(origins text.Origins) (commentInput, *fixtureCommentWrite, error) {
	row := input.Comment
	item, err := readFixtureItem("comment", row.SourceID, row.ID, row.Author, row.CreatedAt, row.SourceBody, row.SourceSHA256)
	if err != nil {
		return commentInput{}, nil, err
	}
	// Resolution columns were added after resolved, so either historical metadata column may
	// legitimately be NULL. Never fill it with the importer or its clock.
	if !row.Resolved && (row.ResolvedBy != nil || row.ResolvedAt != nil) {
		return commentInput{}, nil, errorf(apicode.ArtifactInput, "an unresolved comment carries no resolved_by or resolved_at")
	}
	if row.ResolvedBy != nil {
		actor, err := validateFixtureActor("comment.resolved_by", *row.ResolvedBy)
		if err != nil {
			return commentInput{}, nil, err
		}
		row.ResolvedBy = &actor
	}
	if row.ResolvedAt != nil {
		if err := validateFixtureTime("comment.resolved_at", *row.ResolvedAt); err != nil {
			return commentInput{}, nil, err
		}
		if row.ResolvedAt.Before(item.CreatedAt) {
			return commentInput{}, nil, errorf(apicode.ArtifactInput, "comment.resolved_at must not precede comment.created_at")
		}
		at := row.ResolvedAt.UTC()
		row.ResolvedAt = &at
	}
	source, id, digest := item.SourceID, item.ID, item.SourceSHA256
	preassigned, err := readPreassignedMap(input.IDs)
	if err != nil {
		return commentInput{}, nil, err
	}
	mapped := preassigned.targets
	if mapped["comment/"+source] != id {
		return commentInput{}, nil, errorf(apicode.ArtifactInput, "comment.id must be the preassigned map's target for comment.source_id")
	}
	body, unresolved, err := docs.DeriveFixtureItemBody(*row.SourceBody, digest, mapped, origins)
	if err != nil {
		return commentInput{}, nil, err
	}
	dependency := func(kind string, value *string) (*string, error) {
		if value == nil {
			return nil, nil
		}
		from, err := importedUUID("comment."+kind, *value)
		if err != nil {
			return nil, err
		}
		to, found := mapped[kind+"/"+from]
		if !found || to == id {
			return nil, errorf(apicode.ArtifactInput, "the comment's %s dependency must have a different preassigned target", kind)
		}
		return &to, nil
	}
	replyTo, err := dependency("comment", row.ReplyTo)
	if err != nil {
		return commentInput{}, nil, err
	}
	answers, err := dependency("comment", row.Answers)
	if err != nil {
		return commentInput{}, nil, err
	}
	askID, err := dependency("ask", row.AskID)
	if err != nil {
		return commentInput{}, nil, err
	}
	if replyTo != nil && askID != nil || answers != nil && replyTo == nil && askID == nil {
		return commentInput{}, nil, errorf(apicode.ArtifactInput, "a source comment names one thread: reply_to or ask_id; answers requires that thread")
	}
	commentDirect, askDirect := answers, (*string)(nil)
	if commentDirect == nil {
		commentDirect, askDirect = replyTo, askID
	}
	reply, err := readFixtureReplyBlock("comment", id, source, row.ReplyBlock, row.SourceOrigins, row.CopyBlockID, mapped,
		map[refs.ItemKind]*string{refs.ItemComment: commentDirect, refs.ItemAsk: askDirect})
	if err != nil {
		return commentInput{}, nil, err
	}
	comment := commentInput{Body: body, Anchor: row.Anchor, ReplyTo: replyTo, AskID: askID, Turn: row.Turn}
	if reply != nil {
		comment.ReplyToBlock, comment.Quote, comment.Occurrence = &reply.block.BlockID, reply.block.Quote, reply.block.Occurrence
	}
	if answers != nil {
		comment.ReplyTo, comment.AskID = answers, nil
	}
	if row.HandedBack && askID == nil {
		return commentInput{}, nil, errorf(apicode.ArtifactInput, "comment.handed_back requires a reply in its approval ask's own thread")
	}
	return comment, &fixtureCommentWrite{
		ID: id, SourceID: source, Author: item.Author, CreatedAt: item.CreatedAt, HandedBack: row.HandedBack,
		SourceSHA256: digest, ReplyTo: replyTo, AskID: askID, Allocated: preassigned.allocated, Unresolved: unresolved,
		Resolved: row.Resolved, ResolvedBy: row.ResolvedBy, ResolvedAt: row.ResolvedAt, Reply: reply,
	}, nil
}

// validate checks freshness and graph time while holding the same owner lock as the shared
// writer. A reference to an allocated future id is not a comment node and does not consume it.
func (fixture *fixtureCommentWrite) validate(ctx context.Context, tx pgx.Tx) error {
	return requireFreshFixtureIdentity(ctx, tx, "comments", graphstore.KindComment, fixture.ID, fixture.CreatedAt)
}

func (fixture *fixtureCommentWrite) validateThread(ctx context.Context, tx pgx.Tx, target commentThreadTarget) error {
	if fixture == nil {
		return nil
	}
	if deref(target.ReplyTo) != deref(fixture.ReplyTo) || deref(target.AskID) != deref(fixture.AskID) {
		return errorf(apicode.ArtifactInput, "the comment's source dependencies do not describe the copied thread")
	}
	if !fixture.HandedBack {
		return nil
	}
	var approval bool
	if err := tx.QueryRow(ctx, `select kind = 'approval' from asks where id = $1::uuid`, fixture.AskID).Scan(&approval); err != nil {
		return err
	}
	if !approval {
		return errorf(apicode.ArtifactInput, "comment.handed_back requires a reply in its approval ask's own thread")
	}
	return nil
}

// queueHandBack follows the reply's insert so both sides of the foreign key commit atomically.
func (fixture *fixtureCommentWrite) queueHandBack(ledger *docs.Ledger, commentID string) error {
	if fixture == nil || !fixture.HandedBack {
		return nil
	}
	return queueExec(ledger, `update asks set handed_back_reply_id = $2::uuid where id = $1::uuid`, fixture.AskID, commentID)
}

func (fixture *fixtureCommentWrite) receipt(comment model.Comment) fixtureCommentReceipt {
	return fixtureCommentReceipt{
		fixtureItemReceipt: itemFixtureReceipt(fixture.SourceID, comment.ID, fixture.SourceSHA256, comment.Body, fixture.Allocated, fixture.Unresolved),
		Comment:            comment,
		ReplyBlockMapping:  replyBlockMapping(fixture.Reply, comment.ReplyBlock),
	}
}
