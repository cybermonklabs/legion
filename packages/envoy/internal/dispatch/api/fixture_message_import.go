package api

import (
	"context"
	"encoding/json"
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
// imports creation only: the source's delivery attempts, edits, deletion and the block a reply
// quotes are no part of it.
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
	SourceID     string      `json:"source_id" required:"true"`
	ID           string      `json:"id" required:"true"`
	Author       model.Actor `json:"author" required:"true"`
	CreatedAt    time.Time   `json:"created_at" required:"true"`
	SourceBody   *string     `json:"source_body" required:"true"`
	SourceSHA256 string      `json:"source_sha256" required:"true"`
	InReplyTo    *string     `json:"in_reply_to"`
	Target       *string     `json:"target"`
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
}

// fixtureMessageReceipt is what the import answers: the copy's id and its source's, the message as
// stored, every id the map allocated, the one the import created and the difference, which holds
// only records a later step creates, the source digest that was verified and the stored body's,
// kept apart, and the references the derivation left as the source wrote them. An item's body
// holds no ask block, so no reference is protected.
type fixtureMessageReceipt struct {
	SourceID            string                   `json:"source_id"`
	ID                  string                   `json:"id"`
	Message             model.Message            `json:"message"`
	Allocated           []string                 `json:"allocated"`
	Created             []string                 `json:"created"`
	AllocatedNotCreated []string                 `json:"allocated_not_created"`
	SourceSHA256        string                   `json:"source_sha256"`
	StoredSHA256        string                   `json:"stored_sha256"`
	Unresolved          []docs.ImportedReference `json:"unresolved"`
	Protected           []docs.ImportedReference `json:"protected"`
}

// importMessageFixture is POST /api/v1/messages/_test/import. It authenticates the caller and
// answers 404 TEST_HOOKS_OFF where the document service carries no test hooks, before it reads the
// body, which it reads strictly, every member at every depth declared. It holds the request to its
// shape and derives the body (fixtureMessageInput.request), stores the message
// (writeFixtureMessage) and answers 201 with the receipt. A refusal of the request's content is
// 400 ARTIFACT_INPUT naming it; a body or a parent an ordinary message is refused is refused as
// that message is.
func (s *server) importMessageFixture(w http.ResponseWriter, r *http.Request) {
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
	source, err := importedUUID("message.source_id", row.SourceID)
	if err != nil {
		return fixtureMessageWrite{}, err
	}
	id, err := importedUUID("message.id", row.ID)
	if err != nil {
		return fixtureMessageWrite{}, err
	}
	if strings.TrimSpace(row.Author.ID) == "" || row.CreatedAt.IsZero() || !row.CreatedAt.Equal(row.CreatedAt.Truncate(time.Microsecond)) {
		return fixtureMessageWrite{}, errorf(apicode.ArtifactInput, "message names its author and a nonzero created_at in whole microseconds")
	}
	switch row.Author.Kind {
	case "user", "session", "system":
	default:
		return fixtureMessageWrite{}, errorf(apicode.ArtifactInput, "message.author.kind is user, session or system")
	}
	digest := strings.ToLower(row.SourceSHA256)
	if row.SourceBody == nil || !isSHA256Hex(digest) {
		return fixtureMessageWrite{}, errorf(apicode.ArtifactInput, "message names source_body and its fixed source_sha256 (64 hex digits)")
	}
	preassigned, err := readPreassignedMap(input.IDs)
	if err != nil {
		return fixtureMessageWrite{}, err
	}
	if preassigned.targets["message/"+source] != id {
		return fixtureMessageWrite{}, errorf(apicode.ArtifactInput, "message.id must be the preassigned map's target for message.source_id")
	}
	body, unresolved, err := docs.DeriveFixtureItemBody(*row.SourceBody, digest, preassigned.identities, origins)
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
	return fixtureMessageWrite{
		IssueKey: input.Issue, ID: id, SourceID: source, SourceSHA256: digest,
		Author: row.Author.Recorded(), CreatedAt: row.CreatedAt.UTC(), Body: stored.Body,
		InReplyTo: inReplyTo, Target: row.Target, Allocated: preassigned.allocated, Unresolved: unresolved,
	}, nil
}

// preassignedMap is the whole preassigned source-to-copy map an item's import names: its entries
// as the document service's derivation takes them, each copy id by kind and source id for the
// item's own entry and its dependencies, and every copy id it allocates, sorted.
type preassignedMap struct {
	identities []docs.ImportedIdentity
	targets    map[string]string
	allocated  []string
}

// readPreassignedMap reads entries as a preassignedMap, each id a uuid in the form the store writes
// one. A source or a copy id named twice is refused: two sources cannot share a copy, and no record
// takes an id the map allocates another.
func readPreassignedMap(entries []fixtureImportIdentity) (preassignedMap, error) {
	preassigned := preassignedMap{
		identities: make([]docs.ImportedIdentity, 0, len(entries)),
		targets:    make(map[string]string, len(entries)),
		allocated:  make([]string, 0, len(entries)),
	}
	copies := make(map[string]bool, len(entries))
	for _, entry := range entries {
		source, err := importedUUID("ids.source", entry.Source)
		if err != nil {
			return preassignedMap{}, err
		}
		copied, err := importedUUID("ids.target", entry.Target)
		if err != nil {
			return preassignedMap{}, err
		}
		key := entry.Kind + "/" + source
		if _, repeated := preassigned.targets[key]; repeated || copies[copied] {
			return preassignedMap{}, errorf(apicode.ArtifactInput, "the preassigned map repeats a source or target identity")
		}
		preassigned.targets[key], copies[copied] = copied, true
		preassigned.allocated = append(preassigned.allocated, copied)
		preassigned.identities = append(preassigned.identities, docs.ImportedIdentity{Kind: entry.Kind, Source: source, Target: copied})
	}
	slices.Sort(preassigned.allocated)
	return preassigned, nil
}

// writeFixtureMessage stores fixture in one transaction under its issue's owner lock, the lock an
// ordinary message takes first (lockIssue), and answers the message as stored. Under that lock it
// holds the copy's id fresh and its creation time orderable (fixtureMessageWrite.validate), and a
// reply's parent to a standing message of the same issue, as an ordinary reply's is
// (loadMessageReplyParent). A person's reply stores its thread root's target, as an ordinary
// person's reply stores it; no other reply stores one. Then, in one write phase: the message's
// node, in the issue's project, made by the source's author at the source's time
// (planMessageNode), before the row that names it; the row, with that id, author and time; its
// block index and references, dated at that time (planFixtureIndex); and what the node write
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
	indexing, replacement, err := s.planFixtureIndex(ctx, tx, fixture)
	if err != nil {
		return model.Message{}, err
	}
	node, err := planMessageNode(ctx, tx, fixture.ID, issueKey, fixture.InReplyTo, fixture.Author, target, fixture.CreatedAt)
	if err != nil {
		return model.Message{}, err
	}
	err = store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, node)
		b.Queue("", `
			insert into messages (id, issue_key, author, body, target, in_reply_to, created_at)
			values ($1, $2, $3, $4, $5, $6, $7)
		`, message.ID, issueKey, author, message.Body, message.Target, message.InReplyTo, message.CreatedAt)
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

// planFixtureIndex plans the message's block index and its references as an ordinary issue
// message's first write plans them (planItemWrite, through planPendingItem): its blocks, the
// mentions they hold read in the scope of the issue the row will name, and the reconciliation of
// its references, which settles what the source owes the re-index queues. It differs in one date
// alone: each reference is inserted at the source's creation time rather than the transaction's
// (refs.PlanReplace's insertedAt), as every block and block mention of the first index is, so no
// edge the copy holds is dated after the message that states it, and no reader of an edge's age -
// the graph's edges, a suggestion's outcome - takes the historical message for a new one. It counts
// no moved targets: they are an event's, and the import appends none.
func (s *server) planFixtureIndex(ctx context.Context, tx pgx.Tx, fixture fixtureMessageWrite) (refs.ItemIndexing, refs.Replacement, error) {
	index, err := refs.ReadItemIndex(ctx, tx, refs.ItemMessage, fixture.ID)
	if err != nil {
		return refs.ItemIndexing{}, refs.Replacement{}, err
	}
	document := refs.NewPendingDocument(string(refs.ItemMessage), refs.PendingSource{IssueKey: &fixture.IssueKey})
	located := refs.NewReaderInScope(ctx, tx, fixture.Author, string(refs.ItemMessage), fixture.ID, s.deps.Origins, document).Mentions(fixture.Body)
	indexing, err := refs.PlanItemIndex(index, refs.ItemMessage, fixture.ID, fixture.Body, s.deps.Origins, fixture.CreatedAt, located, nil)
	if err != nil {
		return refs.ItemIndexing{}, refs.Replacement{}, err
	}
	replacement, err := refs.PlanReplace(ctx, tx, string(refs.ItemMessage), fixture.ID, text.Refs(located), &fixture.CreatedAt)
	if err != nil {
		return refs.ItemIndexing{}, refs.Replacement{}, err
	}
	return indexing, replacement.SettlingForms(), nil
}

// validate holds, under the issue's owner lock, the copy's id to one no message row and no
// message node holds - a node the store retains, gone or not, would take the import's provenance
// as a restatement of its own - and the source's creation time to one the store can date the
// node's statements at (graphstore.OrdersAt). A reference to an allocated id whose record a later
// step creates is no message and does not take the id.
func (fixture fixtureMessageWrite) validate(ctx context.Context, tx pgx.Tx) error {
	var taken bool
	if err := tx.QueryRow(ctx, `
		select exists(select 1 from messages where id = $1::uuid)
		    or exists(select 1 from graph_nodes where kind = $2 and id = $1::text)
	`, fixture.ID, graphstore.KindMessage).Scan(&taken); err != nil {
		return err
	}
	if taken {
		return errorf(apicode.ArtifactInput, "the message's mapped id or graph address already exists")
	}
	orders, err := graphstore.OrdersAt(ctx, tx, graphstore.KindMessage, fixture.ID, fixture.CreatedAt)
	if err != nil {
		return err
	}
	if !orders {
		return errorf(apicode.ArtifactInput, "the store cannot order the message's source creation time at its mapped address")
	}
	return nil
}

// receipt is the import's answer once message is stored.
func (fixture fixtureMessageWrite) receipt(message model.Message) fixtureMessageReceipt {
	notCreated := make([]string, 0, len(fixture.Allocated))
	for _, id := range fixture.Allocated {
		if id != message.ID {
			notCreated = append(notCreated, id)
		}
	}
	return fixtureMessageReceipt{
		SourceID: fixture.SourceID, ID: message.ID, Message: message,
		Allocated: fixture.Allocated, Created: []string{message.ID}, AllocatedNotCreated: notCreated,
		SourceSHA256: fixture.SourceSHA256, StoredSHA256: itemblocks.BodySHA256(message.Body),
		Unresolved: fixtureList(fixture.Unresolved), Protected: []docs.ImportedReference{},
	}
}
