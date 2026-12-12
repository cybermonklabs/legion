package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// fixtureCommentInput imports creation only. Replies name source identities; the anchor names
// the copied document and selects its quote as an ordinary comment does. Resolution remains the
// separate ordinary operation, not a historical event or notification policy of this hook.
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
}

// fixtureCommentWrite is private to the authenticated fixture boundary. Ordinary inputs cannot
// populate it. The shared writer keeps its clocks, UUID generation, attribution and deliveries
// when this argument is nil.
type fixtureCommentWrite struct {
	ID, SourceID, SourceSHA256 string
	Author                     model.Actor
	CreatedAt                  time.Time
	ReplyTo, AskID             *string
	Allocated                  []string
	Unresolved                 []docs.ImportedReference
}

type fixtureCommentReceipt struct {
	SourceID            string                   `json:"source_id"`
	ID                  string                   `json:"id"`
	Comment             model.Comment            `json:"comment"`
	Allocated           []string                 `json:"allocated"`
	Created             []string                 `json:"created"`
	AllocatedNotCreated []string                 `json:"allocated_not_created"`
	SourceSHA256        string                   `json:"source_sha256"`
	StoredSHA256        string                   `json:"stored_sha256"`
	Unresolved          []docs.ImportedReference `json:"unresolved"`
	Protected           []docs.ImportedReference `json:"protected"`
}

func (s *server) importCommentFixture(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.requireDocumentTestHooks(w, r); !ok {
		return
	}
	hooks, ok := s.deps.Docs.(fixtureImportHooks)
	if !ok {
		writeDocumentTestHookError(w, r, docs.ErrTestHooksOff)
		return
	}
	if err := hooks.RequireTestHooks(); err != nil {
		writeDocumentTestHookError(w, r, err)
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
	var target owner
	switch {
	case input.Issue != nil && input.Artifact == nil && strings.TrimSpace(*input.Issue) != "":
		target = issueOwner(*input.Issue)
	case input.Artifact != nil && input.Issue == nil:
		id, err := importedUUID("artifact", *input.Artifact)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		// Use the ordinary document-owner boundary: an issue-linked document's comments
		// belong to its issue; an agent conversation holds no comments.
		r.SetPathValue("id", id)
		_, target, err = s.documentOwnerFromRequest(r.Context(), s.deps.Store.Pool, r)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	default:
		writeError(w, r, apicode.ArtifactInput, "a comment import names exactly one owner: issue or artifact")
		return
	}
	s.writeComment(w, r, target, comment, fixture)
}

func (input fixtureCommentInput) request(origins text.Origins) (commentInput, *fixtureCommentWrite, error) {
	row := input.Comment
	source, err := importedUUID("comment.source_id", row.SourceID)
	if err != nil {
		return commentInput{}, nil, err
	}
	id, err := importedUUID("comment.id", row.ID)
	if err != nil {
		return commentInput{}, nil, err
	}
	if strings.TrimSpace(row.Author.ID) == "" || row.CreatedAt.IsZero() || !row.CreatedAt.Equal(row.CreatedAt.Truncate(time.Microsecond)) {
		return commentInput{}, nil, errorf(apicode.ArtifactInput, "comment names its author and a nonzero created_at in whole microseconds")
	}
	switch row.Author.Kind {
	case "user", "session", "system":
	default:
		return commentInput{}, nil, errorf(apicode.ArtifactInput, "comment.author.kind is user, session or system")
	}
	digest := strings.ToLower(row.SourceSHA256)
	if row.SourceBody == nil || !isSHA256Hex(digest) {
		return commentInput{}, nil, errorf(apicode.ArtifactInput, "comment names source_body and its fixed source_sha256 (64 hex digits)")
	}
	identities := make([]docs.ImportedIdentity, 0, len(input.IDs))
	mapped := make(map[string]string, len(input.IDs))
	targets := make(map[string]bool, len(input.IDs))
	allocated := make([]string, 0, len(input.IDs))
	for _, identity := range input.IDs {
		from, err := importedUUID("ids.source", identity.Source)
		if err != nil {
			return commentInput{}, nil, err
		}
		to, err := importedUUID("ids.target", identity.Target)
		if err != nil {
			return commentInput{}, nil, err
		}
		key := identity.Kind + "/" + from
		if _, duplicate := mapped[key]; duplicate || targets[to] {
			return commentInput{}, nil, errorf(apicode.ArtifactInput, "the preassigned map repeats a source or target identity")
		}
		mapped[key], targets[to] = to, true
		allocated = append(allocated, to)
		identities = append(identities, docs.ImportedIdentity{Kind: identity.Kind, Source: from, Target: to})
	}
	if mapped["comment/"+source] != id {
		return commentInput{}, nil, errorf(apicode.ArtifactInput, "comment.id must be the preassigned map's target for comment.source_id")
	}
	// This shared helper verifies the original bytes before it parses any reference or derives
	// text. Nothing supplied by the caller is accepted as the target body.
	body, unresolved, err := docs.DeriveFixtureItemBody(*row.SourceBody, digest, identities, origins)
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
	comment := commentInput{Body: body, Anchor: row.Anchor, ReplyTo: replyTo, AskID: askID, Turn: row.Turn}
	if answers != nil {
		comment.ReplyTo, comment.AskID = answers, nil
	}
	slices.Sort(allocated)
	return comment, &fixtureCommentWrite{
		ID: id, SourceID: source, Author: row.Author.Recorded(), CreatedAt: row.CreatedAt.UTC(),
		SourceSHA256: digest, ReplyTo: replyTo, AskID: askID, Allocated: allocated, Unresolved: unresolved,
	}, nil
}

// validate checks freshness and graph time while holding the same owner lock as the shared
// writer. A reference to an allocated future id is not a comment node and does not consume it.
func (fixture *fixtureCommentWrite) validate(ctx context.Context, tx pgx.Tx) error {
	var taken bool
	if err := tx.QueryRow(ctx, `
		select exists(select 1 from comments where id = $1::uuid)
		    or exists(select 1 from graph_nodes where kind = $2 and id = $1::text)
	`, fixture.ID, graphstore.KindComment).Scan(&taken); err != nil {
		return err
	}
	if taken {
		return errorf(apicode.ArtifactInput, "the comment's mapped id or graph address already exists")
	}
	orders, err := graphstore.OrdersAt(ctx, tx, graphstore.KindComment, fixture.ID, fixture.CreatedAt)
	if err != nil {
		return err
	}
	if !orders {
		return errorf(apicode.ArtifactInput, "the store cannot order the comment's source creation time at its mapped address")
	}
	return nil
}

func (fixture *fixtureCommentWrite) receipt(comment model.Comment) fixtureCommentReceipt {
	notCreated := make([]string, 0, len(fixture.Allocated)-1)
	for _, id := range fixture.Allocated {
		if id != comment.ID {
			notCreated = append(notCreated, id)
		}
	}
	return fixtureCommentReceipt{
		SourceID: fixture.SourceID, ID: comment.ID, Comment: comment,
		Allocated: fixture.Allocated, Created: []string{comment.ID}, AllocatedNotCreated: notCreated,
		SourceSHA256: fixture.SourceSHA256, StoredSHA256: itemblocks.BodySHA256(comment.Body),
		Unresolved: fixtureList(fixture.Unresolved), Protected: []docs.ImportedReference{},
	}
}
