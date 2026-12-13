package api

import (
	"context"
	"errors"
	"fmt"
	"regexp"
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
)

// fixtureItem contains the canonical identity and provenance checked at every fixture boundary.
type fixtureItem struct {
	SourceID, ID, SourceSHA256 string
	Author                     model.Actor
	CreatedAt                  time.Time
}

func readFixtureItem(field, sourceID, id string, actor model.Actor, at time.Time, source *string, digest string) (fixtureItem, error) {
	var item fixtureItem
	var err error
	if item.SourceID, err = importedUUID(field+".source_id", sourceID); err != nil {
		return item, err
	}
	if item.ID, err = importedUUID(field+".id", id); err != nil {
		return item, err
	}
	if item.Author, err = validateFixtureActor(field+".author", actor); err != nil {
		return item, err
	}
	if err := validateFixtureTime(field+".created_at", at); err != nil {
		return item, err
	}
	item.CreatedAt = at.UTC()
	item.SourceSHA256 = strings.ToLower(digest)
	if err := readFixtureSource(field, source, item.SourceSHA256); err != nil {
		return item, err
	}
	return item, nil
}

func validateFixtureActor(field string, actor model.Actor) (model.Actor, error) {
	if strings.TrimSpace(actor.ID) == "" {
		return model.Actor{}, errorf(apicode.ArtifactInput, "%s names its id", field)
	}
	switch actor.Kind {
	case "user", "session", "system":
	default:
		return model.Actor{}, errorf(apicode.ArtifactInput, "%s.kind is user, session or system", field)
	}
	return actor.Recorded(), nil
}

func validateFixtureTime(field string, at time.Time) error {
	if at.IsZero() || !at.Equal(at.Truncate(time.Microsecond)) {
		return errorf(apicode.ArtifactInput, "%s must be a nonzero timestamp in whole microseconds", field)
	}
	return nil
}

// readFixtureSource checks the common source/digest shape. DeriveFixtureItemBody verifies the
// bytes once, before it parses references.
func readFixtureSource(field string, source *string, digest string) error {
	if source == nil || !isSHA256Hex(digest) {
		return errorf(apicode.ArtifactInput, "%s names its source bytes and fixed SHA-256 digest (64 hex digits)", field)
	}
	return nil
}

// preassignedMap holds canonical entries for completion and a parsed map for every derivation.
type preassignedMap struct {
	identities []fixtureImportIdentity
	targets    map[string]string
	allocated  []string
}

func readPreassignedMap(entries []fixtureImportIdentity) (preassignedMap, error) {
	preassigned := preassignedMap{
		identities: make([]fixtureImportIdentity, 0, len(entries)),
		targets:    make(map[string]string, len(entries)),
		allocated:  make([]string, 0, len(entries)),
	}
	copies := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if !docs.FixtureReferenceKind(entry.Kind) {
			return preassignedMap{}, errorf(apicode.ArtifactInput, "the map names a %q; it maps comments, asks, messages and results", entry.Kind)
		}
		source, err := importedUUID("ids.source", entry.Source)
		if err != nil {
			return preassignedMap{}, err
		}
		copied, err := importedUUID("ids.target", entry.Target)
		if err != nil {
			return preassignedMap{}, err
		}
		key := entry.Kind + "/" + source
		if _, repeated := preassigned.targets[key]; repeated {
			return preassignedMap{}, errorf(apicode.ArtifactInput, "the map names %s %s twice", entry.Kind, source)
		}
		if copies[copied] {
			return preassignedMap{}, errorf(apicode.ArtifactInput, "the map names target %s twice", copied)
		}
		preassigned.targets[key], copies[copied] = copied, true
		preassigned.allocated = append(preassigned.allocated, copied)
		preassigned.identities = append(preassigned.identities, fixtureImportIdentity{Kind: entry.Kind, Source: source, Target: copied})
	}
	slices.Sort(preassigned.allocated)
	return preassigned, nil
}

// requireFreshFixtureIdentity is called under the owner's lock before queuing any item write.
// Only fixed table/kind pairs are admitted; neither identifier comes from an HTTP input.
func requireFreshFixtureIdentity(ctx context.Context, tx pgx.Tx, table, kind, id string, createdAt time.Time) error {
	switch {
	case table == "comments" && kind == graphstore.KindComment:
	case table == "messages" && kind == graphstore.KindMessage:
	case table == "asks" && kind == graphstore.KindAsk:
	default:
		return fmt.Errorf("unsupported fixture identity table %q and kind %q", table, kind)
	}
	var taken bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from `+table+` where id = $1::uuid)
		or exists(select 1 from graph_nodes where kind = $2 and id = $1::text)`, id, kind).Scan(&taken); err != nil {
		return err
	}
	if taken {
		return errorf(apicode.ArtifactInput, "the %s's mapped id or graph address already exists", strings.TrimSuffix(table, "s"))
	}
	orders, err := graphstore.OrdersAt(ctx, tx, kind, id, createdAt)
	if err != nil {
		return err
	}
	if !orders {
		return errorf(apicode.ArtifactInput, "the store cannot order the %s's source creation time at its mapped address", strings.TrimSuffix(table, "s"))
	}
	return nil
}

type fixtureItemReceipt struct {
	SourceID            string                   `json:"source_id"`
	ID                  string                   `json:"id"`
	Allocated           []string                 `json:"allocated"`
	Created             []string                 `json:"created"`
	AllocatedNotCreated []string                 `json:"allocated_not_created"`
	SourceSHA256        string                   `json:"source_sha256"`
	StoredSHA256        string                   `json:"stored_sha256"`
	Unresolved          []docs.ImportedReference `json:"unresolved"`
	Protected           []docs.ImportedReference `json:"protected"`
}

func itemFixtureReceipt(sourceID, id, digest, body string, allocated []string, unresolved []docs.ImportedReference) fixtureItemReceipt {
	return fixtureItemReceipt{
		SourceID: sourceID, ID: id, Allocated: allocated, Created: []string{id},
		AllocatedNotCreated: allocatedNotCreated(allocated, id), SourceSHA256: digest,
		StoredSHA256: itemblocks.BodySHA256(body), Unresolved: fixtureList(unresolved), Protected: []docs.ImportedReference{},
	}
}

// allocatedNotCreated subtracts the sorted created ids from the allocated ids. Item receipts
// supply one id; the artifact receipt sorts its created ids beside its allocation list.
func allocatedNotCreated(allocated []string, created ...string) []string {
	notCreated := make([]string, 0, len(allocated))
	for _, candidate := range allocated {
		if _, found := slices.BinarySearch(created, candidate); !found {
			notCreated = append(notCreated, candidate)
		}
	}
	return notCreated
}

var fixtureBlockID = regexp.MustCompile(`^b[1-9][0-9]*$`)

// readFixtureSourceBlocks binds a source post's block inventory to the digest-verified body it
// describes and to the copied body, block by block. Position is not identity: the inventory's ids
// are the source's canonical block ids, which the copy's index then keeps.
func readFixtureSourceBlocks(record string, kind refs.ItemKind, sourceID, sourceBody, copyBody string, inventory *model.ItemBlocks) ([]string, error) {
	if inventory == nil {
		return nil, nil
	}
	if !inventory.Indexed || inventory.Item.Kind != string(kind) || !strings.EqualFold(inventory.Item.ID, sourceID) {
		return nil, errorf(apicode.ArtifactInput, "%s.source_blocks must be the indexed block inventory of source %s %s", record, kind, sourceID)
	}
	source, copied := itemblocks.Split(sourceBody), itemblocks.Split(copyBody)
	if len(source) != len(inventory.Blocks) || len(copied) != len(source) {
		return nil, errorf(apicode.ArtifactInput, "%s.source_blocks lists %d blocks for a source body of %d and a copied body of %d",
			record, len(inventory.Blocks), len(source), len(copied))
	}
	ids := make([]string, len(source))
	seen := make(map[string]bool, len(source))
	for index, block := range inventory.Blocks {
		from, fromErr := itemblocks.UTF16Offset(sourceBody, source[index].From)
		to, toErr := itemblocks.UTF16Offset(sourceBody, source[index].To)
		if !fixtureBlockID.MatchString(block.ID) || seen[block.ID] || fromErr != nil || toErr != nil ||
			block.From != from || block.To != to || block.Type != source[index].Type || block.Text != source[index].Text ||
			copied[index].Type != block.Type {
			return nil, errorf(apicode.ArtifactInput, "%s.source_blocks block %d (%q) does not describe the verified source body and its copy", record, index, block.ID)
		}
		seen[block.ID] = true
		ids[index] = block.ID
	}
	return ids, nil
}

// fixtureReplySource is a historical reply's quoted block as the source exposed it: the copy of the
// directly quoted post, its canonical block id, the source edit mark, and the stored quote.
type fixtureReplySource struct {
	Kind             refs.ItemKind
	OwnerID, BlockID string
	EditedAt         *time.Time
	Quote            *string
	Occurrence       *int
	Inventory, Types []string
}

// readFixtureReply refuses each source state this hook cannot reproduce before any write. direct is
// the copied post the record names as the one the reply answers, nil where the source names none.
func readFixtureReply(
	record, id, sourceID string, kind refs.ItemKind, block *replyBlockRead, parent *model.ItemBlocks, mapped map[string]string, direct *string,
) (*fixtureReplySource, error) {
	refuse := func(format string, args ...any) error {
		return errorf(apicode.ArtifactInput, "%s %s (source %s): %s", record, id, sourceID, fmt.Sprintf(format, args...))
	}
	if block == nil {
		if parent != nil {
			return nil, refuse("reply_parent_blocks requires reply_block")
		}
		return nil, nil
	}
	switch {
	case block.DeletedAt != nil || block.DeletedBy != nil:
		return nil, refuse("the quoted post is deleted; its hidden block text cannot be restored")
	case block.Removed:
		return nil, refuse("block %s is removed in the source; restoring it needs that block's type, full-text identity and removal time, which reply_block does not expose", block.BlockID)
	}
	quoted, owner, blockID, ok := refs.ParseItemBlockNode(block.Node)
	switch {
	case !ok:
		return nil, refuse("reply_block.node %q is not an item block node", block.Node)
	case quoted == refs.ItemAsk:
		return nil, refuse("an ask part needs a canonical part inventory, which the source does not expose for the question")
	case quoted != kind:
		return nil, refuse("reply_block.node names a %s block; this hook restores %s blocks", quoted, kind)
	case blockID != block.BlockID || !fixtureBlockID.MatchString(blockID):
		return nil, refuse("reply_block.node and block_id name different blocks")
	case (block.Quote == nil) != (block.Occurrence == nil):
		return nil, refuse("reply_block.quote and occurrence are stored together")
	}
	if err := replyQuoteRefusal(apicode.ArtifactInput, record+".reply_block", &blockID, block.Quote, block.Occurrence); err != nil {
		return nil, refuse("%v", err)
	}
	from, err := importedUUID(record+".reply_block.node", owner)
	if err != nil {
		return nil, refuse("%v", err)
	}
	copied, found := mapped[string(kind)+"/"+from]
	switch {
	case !found || copied == id:
		return nil, refuse("the quoted %s %s has no other target in the preassigned map", kind, from)
	case direct != nil && *direct != copied:
		return nil, refuse("reply_block.node names %s %s, not the post the reply answers", kind, from)
	case parent == nil:
		return nil, refuse("reply_parent_blocks, the quoted post's source block inventory, is required for its canonical block id")
	case !parent.Indexed || parent.Item.Kind != string(kind) || !strings.EqualFold(parent.Item.ID, from):
		return nil, refuse("reply_parent_blocks is not the indexed inventory of source %s %s", kind, from)
	}
	reply := &fixtureReplySource{Kind: kind, OwnerID: copied, BlockID: blockID, EditedAt: block.EditedAt, Quote: block.Quote, Occurrence: block.Occurrence}
	for _, current := range parent.Blocks {
		reply.Inventory, reply.Types = append(reply.Inventory, current.ID), append(reply.Types, current.Type)
	}
	if !slices.Contains(reply.Inventory, blockID) {
		return nil, refuse("block %s is not a current block of the quoted post's source inventory", blockID)
	}
	return reply, nil
}

// requireFixtureReplyBlock holds the copied quoted post to the source inventory: its current index
// carries the inventory's canonical ids over its own stored body, and its visible edit mark is the
// source relation's. It answers the copied block's stored excerpt.
func requireFixtureReplyBlock(ctx context.Context, tx pgx.Tx, who model.Actor, reply *fixtureReplySource) (string, error) {
	stored, err := readItemBlockRows(ctx, tx, reply.Kind, reply.OwnerID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errorf(apicode.ArtifactInput, "the quoted %s %s has no copy", reply.Kind, reply.OwnerID)
	}
	if err != nil {
		return "", err
	}
	placed, indexed, err := indexedBlocks(reply.Kind, reply.OwnerID, stored)
	if err != nil {
		return "", err
	}
	matches := indexed && len(placed) == len(reply.Inventory)
	for index := 0; matches && index < len(placed); index++ {
		matches = placed[index].row.blockID == reply.Inventory[index] && placed[index].row.nodeType == reply.Types[index]
	}
	if !matches {
		return "", errorf(apicode.ArtifactInput, "the copied %s %s does not carry its source inventory's canonical block ids", reply.Kind, reply.OwnerID)
	}
	table := "comments"
	if reply.Kind == refs.ItemMessage {
		table = "messages"
	}
	var edited *time.Time
	var deleted bool
	if err := tx.QueryRow(ctx, `select edited_at, deleted_at is not null from `+table+` where id = $1::uuid`, reply.OwnerID).Scan(&edited, &deleted); err != nil {
		return "", err
	}
	if deleted || (edited == nil) != (reply.EditedAt == nil) || edited != nil && !edited.Equal(*reply.EditedAt) {
		return "", errorf(apicode.ArtifactInput, "the copied %s %s does not show the source relation's edit and delete marks", reply.Kind, reply.OwnerID)
	}
	_, excerpt, found, err := refs.CurrentItemBlock(ctx, tx, who, reply.Kind, reply.OwnerID, reply.BlockID)
	if err != nil {
		return "", err
	}
	if !found {
		return "", errorf(apicode.ArtifactInput, "block %s is not current in the copied %s %s", reply.BlockID, reply.Kind, reply.OwnerID)
	}
	return excerpt, nil
}

// fixtureReplyBlock is the relation a reply's insert stores: the copied canonical node and the
// source's stored quote, which no current-text search reproduces.
func fixtureReplyBlock(reply *fixtureReplySource, excerpt string) *namedBlock {
	return &namedBlock{
		kind: reply.Kind, node: string(reply.Kind) + "/" + reply.OwnerID + "#" + reply.BlockID, item: reply.OwnerID,
		id: reply.BlockID, excerpt: excerpt, quote: reply.Quote, occurrence: reply.Occurrence,
	}
}

// fixtureReplyRefusal names the copied reply in a refusal, keeping its code and status.
func fixtureReplyRefusal(record, id, sourceID string, err error) error {
	var refusal *apiError
	if !errors.As(err, &refusal) {
		return err
	}
	named := *refusal
	named.message = fmt.Sprintf("%s %s (source %s): %s", record, id, sourceID, refusal.message)
	return &named
}

// readFixtureEditedAt is a post's visible edit mark as its source shows it.
func readFixtureEditedAt(record string, editedAt *time.Time, createdAt time.Time) (*time.Time, error) {
	if editedAt == nil {
		return nil, nil
	}
	if err := validateFixtureTime(record+".edited_at", *editedAt); err != nil {
		return nil, err
	}
	if editedAt.Before(createdAt) {
		return nil, errorf(apicode.ArtifactInput, "%s.edited_at must not precede %s.created_at", record, record)
	}
	at := editedAt.UTC()
	return &at, nil
}
