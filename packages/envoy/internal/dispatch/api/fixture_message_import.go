package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The fixture message hook: POST /api/v1/messages/_test/import (and /api/v2/_test/messages/import),
// mounted only with Deps.TestHooksEnabled, which stores one issue message another Dispatch recorded
// as a historical record of its creation. A source message was delivered, or not, when its source
// sent it; its copy is a record of that past, not a send, so the import writes what a message's
// creation stores - its node, its row, its block index and its references - and nothing that
// delivers: no event, no delivery attempt, no recovery point and no listener call. It answers 404
// TEST_HOOKS_OFF where the document service carries no test hooks.

// fixtureMessageInput is the body of POST /api/v1/messages/_test/import: the issue the message is
// on, the message as its source created it, and the whole preassigned source-to-copy map. It
// imports stored post state, not delivery attempts or deletion.
type fixtureMessageInput struct {
	Issue   string                  `json:"issue" required:"true"`
	Message fixtureMessageRecord    `json:"message" required:"true"`
	IDs     []fixtureImportIdentity `json:"ids" required:"true"`
}

// fixtureMessageRecord is the message as its source created it: source_id is its id there and id
// the preassigned id its copy takes, the map's target for that source. in_reply_to names the
// source id of the message a reply answers, which the map gives a copy; target names a root's
// recipient as the source row stores it (role:<name> or session:<id>), and a reply names none,
// since a reply's conversation is its thread root's.
type fixtureMessageRecord struct {
	SourceID          string            `json:"source_id" required:"true"`
	ID                string            `json:"id" required:"true"`
	Author            model.Actor       `json:"author" required:"true"`
	CreatedAt         time.Time         `json:"created_at" required:"true"`
	SourceBody        *string           `json:"source_body" required:"true"`
	SourceSHA256      string            `json:"source_sha256" required:"true"`
	InReplyTo         *string           `json:"in_reply_to"`
	Target            *string           `json:"target"`
	EditedAt          *time.Time        `json:"edited_at"`
	SourceBlocks      *model.ItemBlocks `json:"source_blocks"`
	ReplyBlock        *replyBlockRead   `json:"reply_block"`
	ReplyParentBlocks *model.ItemBlocks `json:"reply_parent_blocks"`
}

// fixtureMessageWrite is the import as writeFixtureMessage stores it, held to its shape by
// fixtureMessageInput.request: the copy's id and its source's, the source's author and creation
// time, the body derived from the verified source, the copy of the parent a reply answers, a
// root's target, every id the map allocates and the references the derivation left as the
// source wrote them.
type fixtureMessageWrite struct {
	IssueKey, ID, SourceID, SourceSHA256 string
	Author                               model.Actor
	CreatedAt                            time.Time
	Body                                 string
	InReplyTo, Target                    *string
	Allocated                            []string
	Unresolved                           []docs.ImportedReference
	EditedAt                             *time.Time
	BlockIDs                             []string
	Reply                                *fixtureReplySource
}

// fixtureMessageReceipt is what the import answers: the copy's id and its source's, the message as
// stored, every id the map allocated, the one the import created and the difference, which holds
// only records a later step creates, the source digest that was verified and the stored body's,
// kept apart, and the references the derivation left as the source wrote them. An item's body
// holds no ask block, so no reference is protected.
type fixtureMessageReceipt struct {
	fixtureItemReceipt
	Message model.Message `json:"message"`
}

// importMessageFixture is POST /api/v1/messages/_test/import. It authenticates the caller and
// answers 404 TEST_HOOKS_OFF where the document service carries no test hooks, before it reads the
// body, which it reads strictly, every member at every depth declared. It holds the request to its
// shape and derives the body (fixtureMessageInput.request), stores the message
// (writeFixtureMessage) and answers 201 with the receipt. A refusal of the request's content is
// 400 ARTIFACT_INPUT naming it; a body or a parent an ordinary message is refused is refused as
// that message is.
func (s *server) importMessageFixture(w http.ResponseWriter, r *http.Request) {
	if !s.requireFixtureHooks(w, r) {
		return
	}
	var input fixtureMessageInput
	if err := decodeFixtureJSON(r, &input, maxJSONRequestBytes, errJSONTooLarge); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	fixture, err := input.request(s.deps.Origins)
	if err != nil {
		s.writeFixtureImportError(w, r, err)
		return
	}
	message, err := s.writeFixtureMessage(r.Context(), fixture)
	if err != nil {
		if fixture.Reply != nil {
			err = fixtureReplyRefusal("message", fixture.ID, fixture.SourceID, err)
		}
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, fixture.receipt(message))
}

// request is the import as writeFixtureMessage stores it: uuids where an id is named, the source's
// author and a creation time Postgres keeps exactly, the message's own map entry, the body derived
// from the source once its fixed digest is verified (docs.DeriveFixtureItemBody, which reads no
// reference of a body it has not verified), a reply's parent through the map, a root's target in
// the form a message row stores it, and the body held to the rules an ordinary message's is
// (validateCreateMessage). Nothing the caller supplies is taken as the stored body.
func (input fixtureMessageInput) request(origins text.Origins) (fixtureMessageWrite, error) {
	row := input.Message
	if strings.TrimSpace(input.Issue) == "" {
		return fixtureMessageWrite{}, errorf(apicode.ArtifactInput, "a message import names its issue")
	}
	item, err := readFixtureItem("message", row.SourceID, row.ID, row.Author, row.CreatedAt, row.SourceBody, row.SourceSHA256)
	if err != nil {
		return fixtureMessageWrite{}, err
	}
	source, id, digest := item.SourceID, item.ID, item.SourceSHA256
	preassigned, err := readPreassignedMap(input.IDs)
	if err != nil {
		return fixtureMessageWrite{}, err
	}
	if preassigned.targets["message/"+source] != id {
		return fixtureMessageWrite{}, errorf(apicode.ArtifactInput, "message.id must be the preassigned map's target for message.source_id")
	}
	body, unresolved, err := docs.DeriveFixtureItemBody(*row.SourceBody, digest, preassigned.targets, origins)
	if err != nil {
		return fixtureMessageWrite{}, err
	}
	var inReplyTo *string
	if row.InReplyTo != nil {
		parent, err := importedUUID("message.in_reply_to", *row.InReplyTo)
		if err != nil {
			return fixtureMessageWrite{}, err
		}
		copied, found := preassigned.targets["message/"+parent]
		if !found || copied == id {
			return fixtureMessageWrite{}, errorf(apicode.ArtifactInput, "message.in_reply_to must name a source message the preassigned map gives another target")
		}
		inReplyTo = &copied
	}
	if row.Target != nil {
		if inReplyTo != nil {
			return fixtureMessageWrite{}, errorf(apicode.ArtifactInput, "a reply's conversation is its thread root's: a source message names in_reply_to or target, not both")
		}
		if _, err := model.ParseRoute(*row.Target); err != nil {
			return fixtureMessageWrite{}, errorf(apicode.ArtifactInput, "message.target %q is no target a message row stores: role:<name> or session:<id>", *row.Target)
		}
	}
	stored := createMessageInput{Body: body, InReplyTo: inReplyTo}
	if _, err := validateCreateMessage(&stored); err != nil {
		return fixtureMessageWrite{}, err
	}
	editedAt, err := readFixtureEditedAt("message", row.EditedAt, item.CreatedAt)
	if err != nil {
		return fixtureMessageWrite{}, err
	}
	blockIDs, err := readFixtureSourceBlocks("message", refs.ItemMessage, source, *row.SourceBody, pmdoc.LineFeeds(body), row.SourceBlocks)
	if err != nil {
		return fixtureMessageWrite{}, err
	}
	reply, err := readFixtureReply("message", id, source, refs.ItemMessage, row.ReplyBlock, row.ReplyParentBlocks, preassigned.targets, inReplyTo)
	if err != nil {
		return fixtureMessageWrite{}, err
	}
	if reply != nil && inReplyTo == nil {
		return fixtureMessageWrite{}, errorf(apicode.ArtifactInput, "message %s (source %s): a reply_block needs in_reply_to", id, source)
	}
	return fixtureMessageWrite{
		IssueKey: input.Issue, ID: id, SourceID: source, SourceSHA256: digest,
		Author: item.Author, CreatedAt: item.CreatedAt, Body: stored.Body,
		InReplyTo: inReplyTo, Target: row.Target, Allocated: preassigned.allocated, Unresolved: unresolved,
		EditedAt: editedAt, BlockIDs: blockIDs, Reply: reply,
	}, nil
}

// writeFixtureMessage stores fixture in one transaction under its issue's owner lock, the lock an
// ordinary message takes first (lockIssue), and answers the message as stored. Under that lock it
// holds the copy's id fresh and its creation time orderable (fixtureMessageWrite.validate), and a
// reply's parent to a standing message of the same issue, as an ordinary reply's is
// (loadMessageReplyParent). A person's reply stores its thread root's target, as an ordinary
// person's reply stores it; no other reply stores one. Then, in one write phase: the message's
// node, in the issue's project, made by the source's author at the source's time
// (planMessageNode), before the row that names it; the row, with that id, author and time; its
// block index and references, dated at that time (planItemIndexAndReferences); and what the node write
// stated, at the sentinel, since no event records the import (graphstore.QueueCaused with
// NoEvent).
//
// It appends no event, opens no delivery attempt and queues no recovery point, so nothing is
// published, no delivery sweep finds an attempt or a keyed send to resume (owedDeliveries), no
// repeat sends it, and no listener is called: a targeted root keeps its target as a fact of its
// row and has no attempt. A copy id the database holds, or whose insert meets one another
// transaction committed meanwhile, is refused 400 ARTIFACT_INPUT and nothing commits.
func (s *server) writeFixtureMessage(ctx context.Context, fixture fixtureMessageWrite) (model.Message, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return model.Message{}, err
	}
	defer tx.Rollback(ctx)
	issueKey := &fixture.IssueKey
	if _, err := s.lockIssue(ctx, tx, fixture.IssueKey); err != nil {
		return model.Message{}, err
	}
	if err := fixture.validate(ctx, tx); err != nil {
		return model.Message{}, err
	}
	parent, err := loadMessageReplyParent(ctx, tx, issueKey, fixture.Target, fixture.InReplyTo)
	if err != nil {
		return model.Message{}, err
	}
	if parent.Deleted {
		return model.Message{}, deletedPostError(refs.ItemMessage)
	}
	target := fixture.Target
	if fixture.InReplyTo != nil && fixture.Author.Kind == "user" {
		thread, err := parent.thread(ctx, tx)
		if err != nil {
			return model.Message{}, err
		}
		if thread.ThreadTarget != "" {
			target = &thread.ThreadTarget
		}
	}
	author, err := json.Marshal(fixture.Author)
	if err != nil {
		return model.Message{}, err
	}
	message, err := insertedMessage(fixture.ID, issueKey, author,
		createMessageInput{Body: fixture.Body, InReplyTo: fixture.InReplyTo, Target: target}, fixture.CreatedAt)
	if err != nil {
		return model.Message{}, err
	}
	message.EditedAt = fixture.EditedAt
	if fixture.Reply != nil {
		excerpt, err := requireFixtureReplyBlock(ctx, tx, fixture.Author, fixture.Reply)
		if err != nil {
			return model.Message{}, err
		}
		block := fixtureReplyBlock(fixture.Reply, excerpt)
		message.RepliesToBlock = block.nodeID()
		message.ReplyBlock = block.replyBlock(issueKey, "", "")
	}
	var read *itemReads
	if fixture.BlockIDs != nil {
		index, err := refs.ReadItemIndex(ctx, tx, refs.ItemMessage, fixture.ID)
		if err != nil {
			return model.Message{}, err
		}
		if index, err = index.WithFixtureBlockIDs(fixture.BlockIDs); err != nil {
			return model.Message{}, err
		}
		read = &itemReads{index: index}
	}
	indexing, replacement, _, err := s.planItemIndexAndReferences(
		ctx, tx, fixture.Author, refs.ItemMessage, fixture.ID, fixture.Body,
		refs.NewPendingDocument(string(refs.ItemMessage), refs.PendingSource{IssueKey: issueKey}),
		fixture.CreatedAt, &fixture.CreatedAt, true, nil, nil, read,
	)
	if err != nil {
		return model.Message{}, err
	}
	node, err := planMessageNode(ctx, tx, fixture.ID, issueKey, fixture.InReplyTo, fixture.Author, target, fixture.CreatedAt)
	if err != nil {
		return model.Message{}, err
	}
	quote, occurrence := replyQuote(message.ReplyBlock)
	err = store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, node)
		b.Queue("", `
			insert into messages (id, issue_key, author, body, target, in_reply_to, replies_to_block, replies_to_quote, replies_to_occurrence, created_at, edited_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
		`, message.ID, issueKey, author, message.Body, message.Target, message.InReplyTo, message.RepliesToBlock, quote, occurrence, message.CreatedAt, fixture.EditedAt)
		indexing.Queue(b)
		replacement.Queue(b)
		graphstore.QueueCaused(b, node, graphstore.NoEvent)
		return nil
	})
	if err == nil {
		err = tx.Commit(ctx)
	}
	if isUniqueViolation(err) {
		return model.Message{}, errorf(apicode.ArtifactInput, "the message's mapped identity is already occupied")
	}
	if err != nil {
		return model.Message{}, err
	}
	return message, nil
}

// validate holds, under the issue's owner lock, the copy's id to one no message row and no
// message node holds - a node the store retains, gone or not, would take the import's provenance
// as a restatement of its own - and the source's creation time to one the store can date the
// node's statements at (graphstore.OrdersAt). A reference to an allocated id whose record a later
// step creates is no message and does not take the id.
func (fixture fixtureMessageWrite) validate(ctx context.Context, tx pgx.Tx) error {
	return requireFreshFixtureIdentity(ctx, tx, "messages", graphstore.KindMessage, fixture.ID, fixture.CreatedAt)
}

// receipt is the import's answer once message is stored.
func (fixture fixtureMessageWrite) receipt(message model.Message) fixtureMessageReceipt {
	return fixtureMessageReceipt{
		fixtureItemReceipt: itemFixtureReceipt(fixture.SourceID, message.ID, fixture.SourceSHA256, message.Body, fixture.Allocated, fixture.Unresolved),
		Message:            message,
	}
}
