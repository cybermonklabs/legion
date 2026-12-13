package api

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"container/list"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A comment list of a large issue holds thousands of comments, and its watermark moves with any one
// of them (comment_watermarks), so a whole build after each change reads every row, mention,
// delivery attempt and display tree again - from disk, once the database has let them go - and
// encodes and compresses megabytes to change one row. The server keeps each list it built instead
// (commentListCache): the JSON of every row as the answer writes it, and the answer compressed in
// pieces. The next build reads only the comments whose mark is past the watermark the kept list
// stood at (comment_list_marks, migration 20261213074229), shapes and encodes those alone, and
// compresses again only the pieces they fall in.
//
// The answer is the one the whole build writes, byte for byte: the rows in the order the list
// orders them (created_at, then id), each encoded as the list's encoder encodes it, between "[" and
// "]\n". What a row shows that no mark of it covers is the block it answers, which is read from
// another item (refs.ReplyBlocks); every build reads the block of each such row again.

// commentListCacheBytes is the least the kept lists may hold, and their bound where the process's
// memory is not known; a server holds a share of its memory between this and memorybudget.Ceiling
// (memorybudget.Share, register).
const commentListCacheBytes = 64 << 20

// commentListPieceBytes is how much of a list's text one piece compresses. A piece starts afresh,
// with no window of the text before it, so the larger the piece the closer the whole is to one
// stream; the smaller, the less a change costs to compress again. At gzip.BestSpeed a quarter of a
// mebibyte of comment JSON compresses in about two milliseconds.
const commentListPieceBytes = 256 << 10

// commentListRowBytes is what a kept row costs beyond the arrays it points at: the row itself,
// 88 bytes on a 64-bit build that the allocator rounds to 96, rounded up again.
const commentListRowBytes = 128

// commentListEntryBytes is what one kept list costs beyond what its rows, pieces and marks hold
// (commentList.charge) and the bytes of its key's strings: the cache's entry, its slot in the map
// and its element in the order, and the list itself. It is a round number above what those come to
// on a 64-bit build, because the figure it keeps honest is the memory a flood of empty lists under
// ?artifact= scopes a caller chooses takes, and that flood is all entry and no list.
const commentListEntryBytes = 512

// commentListKey names one kept list: its owner as the request spelled it, whether that owner is a
// document rather than an issue, the ?artifact= scope and the trees variant, each of which gives
// the list other bytes.
type commentListKey struct {
	owner    string
	document bool
	filter   string
	trees    bool
}

// commentListRow is one comment of a kept list: what orders it, its JSON exactly as the answer
// writes it, and, for a comment that answers a block, the node of that block and where in the JSON
// its block starts, which is what every build needs to read the block again and write it in place.
// A row is never changed once made, so two lists share the rows they both hold.
type commentListRow struct {
	id             string
	createdAt      time.Time
	encoded        []byte
	repliesToBlock string
	blockAt        int
}

// commentListPiece is a run of a kept list's rows compressed on its own as raw deflate, flushed to
// a byte boundary and not final, so pieces join into one stream (commentList.gzipped). Its text is
// its rows joined by commas, after "[" when it opens the list and after a comma otherwise.
type commentListPiece struct {
	rows     []*commentListRow
	first    bool
	textLen  int
	deflated []byte
}

// commentListStamp names one state of a comment list's history: the watermark; raisedBy, the
// transaction that last raised it (Postgres's xmin of its comment_watermarks row, 0 where no row
// stands); and epoch, the moment the database server started, as docs.DocumentStamp names a
// document's state by the transaction that wrote its head. The watermark alone names no state: a
// database taken back under a running server sets it back, and the writes after raise it again
// through values it held before, with other comments. Each raise is a transaction of its own, and
// a restore writes the row under one of its own. A restore that sets the transaction counter back
// (a point-in-time recovery, a failover to a replica that lost the newest commits, a load into
// another cluster) runs on another start of a server, which the epoch tells apart, so two readings
// of one stamp read one history. That costs one whole build of each kept list, and a new validator
// of each list, after each restart of the database server. xmin is 32 bits and wraps: a false
// match needs the watermark raised to the same value by a transaction exactly 2^32 after the raise
// it replaced, on one run of the server, while a list read at the old one is still kept.
type commentListStamp struct {
	watermark int64
	raisedBy  uint32
	epoch     int64
}

// commentListStampSQL is the select list of a list's stamp, read from w, the list's
// comment_watermarks row as a table of its seq and its xmin, empty where the list has no row.
const commentListStampSQL = `coalesce(w.seq, 0), coalesce(w.xmin, '0'::xid),
	floor(extract(epoch from pg_postmaster_start_time()) * 1000000)::bigint`

// commentListMark is one row of comment_list_marks as a kept list holds it: the comment, the value
// its mark holds, and the transaction that wrote the mark.
type commentListMark struct {
	comment [16]byte
	seq     int64
	xmin    uint32
}

// commentList is a kept list: the stamp and the issue's created_at it was read at, its rows in list
// order, and its pieces, which cover the rows in order.
type commentList struct {
	commentListStamp
	createdAt time.Time
	rows      []*commentListRow
	pieces    []commentListPiece
	// marks is every mark of the list's owner at or below its watermark, by comment, as they stood
	// there (updateCommentList), or nil where the list holds none: a whole build reads none.
	marks []commentListMark
	// size is the length of the plain answer, and deflated the length of its pieces compressed.
	size     int
	deflated int
	// charge is what the rows, the pieces and the marks hold (newCommentList); the cache charges it
	// beside the list's entry and key (commentListEntrySize).
	charge int64
}

// commentListCache is the lists one server keeps, least recently used first out, under a bound
// on what they hold. Unlike the answers it keeps by content (listAnswerCache), a key here is a
// list and its value is replaced by each build.
type commentListCache struct {
	limit int64

	mu    sync.Mutex
	held  int64
	items map[commentListKey]*list.Element
	order *list.List // of *commentListEntry, the most recently used at the front
	// evicted is how many entries the cache has dropped since items was last made (renewItems).
	evicted int
}

// commentListEntry is one kept list with the key that finds it, so a drop removes the map's entry
// from the list's own element, and what the cache charged for it (commentListEntrySize), so a drop
// gives back exactly what the entry added.
type commentListEntry struct {
	key  commentListKey
	list *commentList
	size int64
}

func newCommentListCache(limit int64) *commentListCache {
	return &commentListCache{limit: limit, items: map[commentListKey]*list.Element{}, order: list.New()}
}

// commentListEntrySize is what keeping kept under key costs this process: what its rows and pieces
// hold, the bytes of the key's own strings, and the entry itself. The ?artifact= scope in the key
// is text a caller chooses, and a scope no comment is anchored in answers the empty list, which
// holds nothing else; charged only its rows and pieces, each such list would cost the cache
// nothing and none would ever leave it.
func commentListEntrySize(key commentListKey, kept *commentList) int64 {
	return kept.charge + int64(len(key.owner)+len(key.filter)) + commentListEntryBytes
}

// get is the list kept under key, or nil. A nil cache, a server a test built directly, keeps
// nothing.
func (c *commentListCache) get(key commentListKey) *commentList {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	element, held := c.items[key]
	if !held {
		return nil
	}
	c.order.MoveToFront(element)
	return element.Value.(*commentListEntry).list
}

// put keeps kept under key in place of the list kept there, and drops the least recently used
// lists until what is held fits the bound. A list charged more than the whole bound is not kept,
// and the one it replaces is dropped with it, since a build from that one would read every change
// since.
func (c *commentListCache) put(key commentListKey, kept *commentList) {
	if c == nil {
		return
	}
	size := commentListEntrySize(key, kept)
	c.mu.Lock()
	defer c.mu.Unlock()
	element, held := c.items[key]
	switch {
	case size > c.limit && held:
		c.drop(element)
	case size > c.limit:
	case held:
		entry := element.Value.(*commentListEntry)
		c.held += size - entry.size
		entry.list, entry.size = kept, size
		c.order.MoveToFront(element)
	default:
		// The key's strings can be slices of the request's line, which can run to a mebibyte; the
		// entry is charged their length alone, so it keeps copies of them alone.
		key.owner, key.filter = strings.Clone(key.owner), strings.Clone(key.filter)
		c.items[key] = c.order.PushFront(&commentListEntry{key: key, list: kept, size: size})
		c.held += size
	}
	// Each list kept is charged within the bound, so while the bound is passed the cache holds two
	// lists or more, and the back of the order is not the one just put at its front.
	for c.held > c.limit {
		c.drop(c.order.Back())
	}
	if c.evicted > 0 && 2*c.evicted >= len(c.items) {
		c.renewItems()
	}
}

// drop takes element's list out of the cache.
func (c *commentListCache) drop(element *list.Element) {
	entry := c.order.Remove(element).(*commentListEntry)
	delete(c.items, entry.key)
	c.held -= entry.size
	c.evicted++
}

// renewItems makes items afresh, so the slots of the keys dropped since it was last made go with
// the old map, as bytelru.Cache renews its own and for the same reason: a Go map keeps the slot of
// a deleted key, so the map of a cache that drops lists for days would grow past what an entry's
// fixed charge covers. put calls it each time the cache has dropped half as many entries as it
// holds, and makes the new map for a quarter more keys than it holds, as bytelru does.
func (c *commentListCache) renewItems() {
	items := make(map[commentListKey]*list.Element, len(c.items)+len(c.items)/4)
	for key, element := range c.items {
		items[key] = element
	}
	c.items = items
	c.evicted = 0
}

// nearlyFull says whether the kept lists hold three quarters of their bound, past which a list a
// starting server warms (warmCommentLists) would push out lists that readers read.
func (c *commentListCache) nearlyFull() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held >= c.limit/4*3
}

// commentListAnswer is the list owner answers at the present, scoped to filter and read with or
// without its display trees, built from the list kept for it where there is one and whole
// otherwise; basis is what the request's validator was read from. The list is kept for the next
// read unless no row holds its owner (writeKeptListAnswer says why).
func (s *server) commentListAnswer(ctx context.Context, owner owner, filter, name string, trees bool, basis commentListBasis) (*commentList, error) {
	key := commentListKey{owner: name, document: owner.ArtifactID != nil, filter: filter, trees: trees}
	var answer *commentList
	var err error
	// An issue's key comes back once the issue that held it is gone (commentListETag), and the
	// new issue's comments are none of the old list's.
	if kept := s.commentLists.get(key); kept != nil && kept.createdAt.Equal(basis.createdAt) {
		answer, err = s.updateCommentList(ctx, kept, owner, filter, trees)
	} else {
		answer, err = s.buildCommentList(ctx, owner, filter, trees, basis)
	}
	if err != nil {
		return nil, err
	}
	if basis.ownerHeld {
		s.commentLists.put(key, answer)
	}
	return answer, nil
}

// buildCommentList reads owner's list whole (loadOwnerComments). The list is kept at the stamp the
// request's validator read, which is no later than the rows it reads, so a write between the two
// is read again by the next build rather than missed. It holds no marks: reading them would add a
// statement to every whole build, so its first update reads them (updateCommentList).
func (s *server) buildCommentList(ctx context.Context, owner owner, filter string, trees bool, basis commentListBasis) (*commentList, error) {
	comments, err := s.loadOwnerComments(ctx, s.deps.Store.Pool, everyReader, owner, filter)
	if err != nil {
		return nil, err
	}
	reader := s.readDisplayTrees(ctx, trees)
	reads := shapedComments(comments, reader)
	reader.resolve()
	rows, err := newCommentListRows(comments, reads)
	if err != nil {
		return nil, err
	}
	return newCommentList(basis.commentListStamp, basis.createdAt, rows, nil, nil), nil
}

// updateCommentList builds owner's list from kept: it reads, in one snapshot, the comments marked
// past kept's watermark with their mentions and delivery attempts, and the block each row that
// answers one names, and keeps every other row as kept holds it. The snapshot is what makes the
// answer one the whole build could have given: a row that no mark past the watermark names had no
// write after it, so kept holds it as the snapshot does, and a write of two rows is read whole or
// not at all. That holds only where the history the snapshot reads continues the one kept was read
// at (commentList.continuedBy); where it does not, the list is built whole and kept at the stamp
// the snapshot read. The new list holds kept's marks with each marked comment's mark as it stands
// now.
//
// A list built whole holds no marks, so its first update reads every mark of the owner at or below
// the new watermark in its first statement, and builds from kept only where the mark at kept's
// watermark still stands; elsewhere it builds the list whole again, holding none. That costs a
// whole build of each read whose kept watermark's comment was written again before the list held
// marks: a read or two after a process starts, or after a list was built whole, of a list whose
// newest comment is being delivered.
func (s *server) updateCommentList(ctx context.Context, kept *commentList, owner owner, filter string, trees bool) (*commentList, error) {
	column, value, err := commentOwnerColumn(owner)
	if err != nil {
		return nil, err
	}
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var now commentListStamp
	var marked, seeded commentListMarkColumns
	var fence []uint32
	seed := `'{}'::uuid[], '{}'::bigint[], '{}'::xid[]`
	if kept.marks == nil {
		seed = commentListMarksSQL(column, "m.seq <= coalesce(w.seq, 0)")
	}
	if err := tx.QueryRow(ctx, `
		select `+commentListStampSQL+`,
		       `+commentListMarksSQL(column, "m.seq > $2")+`,
		       array(select m.xmin from comment_list_marks m where m.`+column+` = $1 and m.seq = $2),
		       `+seed+`
		from (values (1)) as one(x) left join (select seq, xmin from comment_watermarks where `+column+` = $1) w on true
	`, value, kept.watermark).Scan(&now.watermark, &now.raisedBy, &now.epoch,
		&marked.comments, &marked.seqs, &marked.xmins, &fence, &seeded.comments, &seeded.seqs, &seeded.xmins); err != nil {
		return nil, fmt.Errorf("read the comments marked past the kept list: %w", err)
	}
	markedMarks := marked.marks()
	continues, err := kept.continuedBy(ctx, tx, column, value, now, markedMarks, fence)
	if err != nil {
		return nil, err
	}
	if !continues {
		_ = tx.Rollback(ctx)
		return s.buildCommentList(ctx, owner, filter, trees, commentListBasis{commentListStamp: now, createdAt: kept.createdAt})
	}
	var marks []commentListMark
	if kept.marks != nil {
		marks = mergeCommentListMarks(kept.marks, markedMarks)
	} else {
		marks = seeded.marks()
	}
	ids := make([]string, len(markedMarks))
	changed := make(map[string]bool, len(markedMarks))
	for index, mark := range markedMarks {
		ids[index] = uuid.UUID(mark.comment).String()
		changed[ids[index]] = true
	}
	var fresh []model.Comment
	if len(ids) > 0 {
		if fresh, err = readOwnerCommentsAmong(ctx, tx, owner, filter, ids); err != nil {
			return nil, fmt.Errorf("read the marked comments: %w", err)
		}
		if err := hydrateCommentSides(ctx, tx, fresh); err != nil {
			return nil, err
		}
	}
	// Every comment whose block is read again: the fresh ones, and each kept row that answers a
	// block, which its own mark does not cover. A kept row is read again as its id and the node it
	// answers, which is all the read of a block takes of a reply.
	var again []*commentListRow
	for _, row := range kept.rows {
		if row.repliesToBlock != "" && !changed[row.id] {
			again = append(again, row)
		}
	}
	asked := make([]model.Comment, len(again))
	replies := make([]*model.Comment, 0, len(fresh)+len(again))
	for index := range fresh {
		replies = append(replies, &fresh[index])
	}
	for index, row := range again {
		asked[index] = model.Comment{ID: row.id, RepliesToBlock: &row.repliesToBlock}
		replies = append(replies, &asked[index])
	}
	if err := hydrateCommentReplyBlocks(ctx, tx, everyReader, replies...); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	// One read of display trees for the fresh rows and the blocks read again, as one whole build
	// reads them.
	reader := s.readDisplayTrees(ctx, trees)
	reads := shapedComments(fresh, reader)
	blocks := make([]*replyBlockRead, len(asked))
	for index := range asked {
		blocks[index] = newReplyBlockRead(asked[index].ReplyBlock, reader)
	}
	reader.resolve()
	freshRows, err := newCommentListRows(fresh, reads)
	if err != nil {
		return nil, err
	}
	rebuilt := make(map[*commentListRow]*commentListRow, len(again))
	for index, row := range again {
		block, err := json.Marshal(blocks[index])
		if err != nil {
			return nil, fmt.Errorf("encode the list answer: %w", err)
		}
		if !bytes.Equal(row.encoded[row.blockAt:len(row.encoded)-1], block) {
			rebuilt[row] = row.withBlock(block)
		}
	}
	rows := make([]*commentListRow, 0, len(kept.rows)+len(freshRows))
	next := 0
	for _, row := range kept.rows {
		if changed[row.id] {
			continue
		}
		if rewritten, read := rebuilt[row]; read {
			row = rewritten
		}
		for next < len(freshRows) && commentListOrder(freshRows[next], row) < 0 {
			rows = append(rows, freshRows[next])
			next++
		}
		rows = append(rows, row)
	}
	rows = append(rows, freshRows[next:]...)
	return newCommentList(now, kept.createdAt, rows, kept.pieces, marks), nil
}

// continuedBy says whether now, a stamp read in tx's snapshot, continues the history l was read at,
// so that the comments marked past l's watermark (marked, by comment) are every change since. The
// database server must not have restarted (the epoch), and:
//   - the watermark stands at l's, raised by the same transaction; or
//   - it stands past l's, and the one mark at l's watermark (fence, the transaction of each mark
//     there) is the one l's raise wrote, which no later write of its comment has moved; or
//   - it stands past l's, l holds its marks, and every mark at or below l's watermark, read in tx's
//     snapshot by a statement of its own, is the one l holds, but for the comments marked past it.
//
// Each mark holds the newest value its comment raised the list to, so in a continuous history the
// marks at or below a watermark change only by moving past it: a write of the comment whose mark
// stood at l's watermark, as its own delivery attempts make within seconds of its post, only moves
// it past. A restore writes the marks it loads under its own transaction, a rewind deletes or
// rewrites the marks past its point, and the writes after either land at or below l's watermark
// under new transactions, so each leaves a mark there that l does not hold.
func (l *commentList) continuedBy(ctx context.Context, tx pgx.Tx, column, value string, now commentListStamp, marked []commentListMark, fence []uint32) (bool, error) {
	switch {
	case now.epoch != l.epoch || now.watermark < l.watermark:
		return false, nil
	case now.watermark == l.watermark:
		return now.raisedBy == l.raisedBy, nil
	case len(fence) == 1 && fence[0] == l.raisedBy:
		return true, nil
	case l.marks == nil:
		return false, nil
	}
	var stood commentListMarkColumns
	if err := tx.QueryRow(ctx, `select `+commentListMarksSQL(column, "m.seq <= $2"), value, l.watermark).
		Scan(&stood.comments, &stood.seqs, &stood.xmins); err != nil {
		return false, fmt.Errorf("read the marks at or below the kept list's watermark: %w", err)
	}
	return marksStand(l.marks, marked, stood.marks()), nil
}

// commentListMarksSQL is three array subqueries over the marks of the owner whose column is $1 that
// where admits, each by comment: their comments, their values and their transactions.
func commentListMarksSQL(column, where string) string {
	from := ` from comment_list_marks m where m.` + column + ` = $1 and ` + where + ` order by m.comment_id)`
	return `array(select m.comment_id` + from + `, array(select m.seq` + from + `, array(select m.xmin` + from
}

// commentListMarkColumns is marks as commentListMarksSQL reads them, one array a column.
type commentListMarkColumns struct {
	comments [][16]byte
	seqs     []int64
	xmins    []uint32
}

// marks is the columns as one mark a comment, by comment, and never nil.
func (c commentListMarkColumns) marks() []commentListMark {
	marks := make([]commentListMark, len(c.comments))
	for index := range marks {
		marks[index] = commentListMark{comment: c.comments[index], seq: c.seqs[index], xmin: c.xmins[index]}
	}
	return marks
}

// marksStand says whether stood, every mark at or below a kept list's watermark as a snapshot reads
// them, is kept, the marks the list holds, less the comments marked past that watermark (marked),
// each with the same value and transaction. All three are by comment.
func marksStand(kept, marked, stood []commentListMark) bool {
	next, at := 0, 0
	for _, mark := range kept {
		for next < len(marked) && bytes.Compare(marked[next].comment[:], mark.comment[:]) < 0 {
			next++
		}
		if next < len(marked) && marked[next].comment == mark.comment {
			continue
		}
		if at == len(stood) || stood[at] != mark {
			return false
		}
		at++
	}
	return at == len(stood)
}

// mergeCommentListMarks is kept with each comment of marked in place of its mark there, or beside
// the others where kept has none; both are by comment, and so is what it answers.
func mergeCommentListMarks(kept, marked []commentListMark) []commentListMark {
	if len(marked) == 0 {
		return kept
	}
	merged := make([]commentListMark, 0, len(kept)+len(marked))
	at, next := 0, 0
	for at < len(kept) || next < len(marked) {
		switch {
		case next == len(marked) || at < len(kept) && bytes.Compare(kept[at].comment[:], marked[next].comment[:]) < 0:
			merged = append(merged, kept[at])
			at++
		case at < len(kept) && kept[at].comment == marked[next].comment:
			merged = append(merged, marked[next])
			at++
			next++
		default:
			merged = append(merged, marked[next])
			next++
		}
	}
	return merged
}

// replyBlockMember is the key of the member that holds the block a reply answers. It is the last
// member of a row's JSON - shapedComment's own field, after the embedded comment's and the body
// tree's - and no key inside the block it holds is named so, so its last occurrence is the member.
var replyBlockMember = []byte(`"reply_block":`)

// newCommentListRows is the rows of comments, shaped as reads holds them, each encoded exactly as
// the list's encoder writes it in the answer (encodeListAnswer): json.Marshal and the encoder share
// one encoding, HTML escaping included, and an element of a slice is addressable, which a pointer
// to it keeps. A row that answers a block keeps where in its JSON that block starts, so a later
// build that reads the block again writes it in place (commentListRow.withBlock).
func newCommentListRows(comments []model.Comment, reads []shapedComment) ([]*commentListRow, error) {
	rows := make([]*commentListRow, len(reads))
	for index := range reads {
		encoded, err := json.Marshal(&reads[index])
		if err != nil {
			return nil, fmt.Errorf("encode the list answer: %w", err)
		}
		row := &commentListRow{id: comments[index].ID, createdAt: comments[index].CreatedAt, encoded: encoded}
		if node := comments[index].RepliesToBlock; node != nil {
			at := bytes.LastIndex(encoded, replyBlockMember)
			if at < 0 {
				return nil, fmt.Errorf("encode the list answer: the row of comment %s holds no %s member", row.id, replyBlockMember)
			}
			row.repliesToBlock, row.blockAt = *node, at+len(replyBlockMember)
		}
		rows[index] = row
	}
	return rows, nil
}

// withBlock is r with block, the JSON of the block it answers, in place of the block it holds.
func (r *commentListRow) withBlock(block []byte) *commentListRow {
	encoded := make([]byte, 0, r.blockAt+len(block)+1)
	encoded = append(encoded, r.encoded[:r.blockAt]...)
	encoded = append(encoded, block...)
	encoded = append(encoded, '}')
	rewritten := *r
	rewritten.encoded = encoded
	return &rewritten
}

// commentListOrder orders two rows as the list does: by created_at, then by id, whose canonical
// text orders as the uuid does (withReply).
func commentListOrder(a, b *commentListRow) int {
	if order := a.createdAt.Compare(b.createdAt); order != 0 {
		return order
	}
	switch {
	case a.id < b.id:
		return -1
	case a.id > b.id:
		return 1
	}
	return 0
}

// newCommentList is the list of rows at stamp, holding marks, compressed in pieces. A full piece of
// kept that holds the same rows at the same place in the new list is taken as it is; every other
// run of rows is compressed again, a run that has not filled a piece among them, so a list that
// grows at its end compresses its last piece again rather than gathering pieces of one row each.
func newCommentList(stamp commentListStamp, createdAt time.Time, rows []*commentListRow, kept []commentListPiece, marks []commentListMark) *commentList {
	reusable := make(map[*commentListRow]*commentListPiece, len(kept))
	for index := range kept {
		if kept[index].textLen >= commentListPieceBytes {
			reusable[kept[index].rows[0]] = &kept[index]
		}
	}
	// startsReusable is the piece of kept that the rows from start on begin with, or nil.
	startsReusable := func(start int) *commentListPiece {
		piece := reusable[rows[start]]
		if piece == nil || piece.first != (start == 0) || len(rows)-start < len(piece.rows) {
			return nil
		}
		for offset, row := range piece.rows {
			if rows[start+offset] != row {
				return nil
			}
		}
		return piece
	}
	built := &commentList{commentListStamp: stamp, createdAt: createdAt, rows: rows, size: len("[]\n")}
	for start := 0; start < len(rows); {
		if piece := startsReusable(start); piece != nil {
			// The piece takes its rows from this list's array, so it keeps no array of the list it
			// was compressed for.
			end := start + len(piece.rows)
			taken := *piece
			taken.rows = rows[start:end:end]
			built.pieces = append(built.pieces, taken)
			start = end
			continue
		}
		end, text := start+1, 1+len(rows[start].encoded)
		for end < len(rows) && text < commentListPieceBytes && startsReusable(end) == nil {
			text += 1 + len(rows[end].encoded)
			end++
		}
		built.pieces = append(built.pieces, compressCommentListPiece(rows[start:end], start == 0, text))
		start = end
	}
	built.marks = marks
	built.charge = int64(cap(rows))*int64(unsafe.Sizeof((*commentListRow)(nil))) +
		int64(cap(built.pieces))*int64(unsafe.Sizeof(commentListPiece{})) +
		int64(cap(marks))*int64(unsafe.Sizeof(commentListMark{}))
	for _, piece := range built.pieces {
		built.size += piece.textLen
		built.deflated += len(piece.deflated)
		built.charge += int64(cap(piece.deflated))
	}
	for _, row := range rows {
		built.charge += commentListRowBytes + int64(cap(row.encoded)+len(row.id)+len(row.repliesToBlock))
	}
	if len(rows) > 0 {
		// The pieces' text opens the list, so only its close is left of the empty list's "[]\n".
		built.size -= len("[")
	}
	return built
}

// deflaters are the raw deflate compressors of the pieces, at the level every answer is
// compressed at (answerCompressionLevel).
var deflaters = sync.Pool{New: func() any {
	writer, _ := flate.NewWriter(io.Discard, answerCompressionLevel)
	return writer
}}

// compressCommentListPiece compresses rows, whose text is textLen bytes, as one piece.
func compressCommentListPiece(rows []*commentListRow, first bool, textLen int) commentListPiece {
	var deflated bytes.Buffer
	deflated.Grow(textLen/8 + 64)
	writer := deflaters.Get().(*flate.Writer)
	defer deflaters.Put(writer)
	writer.Reset(&deflated)
	writeCommentListText(writer, rows, first)
	// A sync flush ends the piece on a byte boundary with no final block, which is what lets the
	// next piece follow it in one stream. Neither call fails: the buffer takes every write.
	_ = writer.Flush()
	writer.Reset(io.Discard)
	return commentListPiece{rows: rows, first: first, textLen: textLen, deflated: deflated.Bytes()}
}

// writeCommentListText writes a piece's text to w.
func writeCommentListText(w io.Writer, rows []*commentListRow, first bool) {
	separator := []byte{','}
	if first {
		_, _ = w.Write([]byte{'['})
	} else {
		_, _ = w.Write(separator)
	}
	for index, row := range rows {
		if index > 0 {
			_, _ = w.Write(separator)
		}
		_, _ = w.Write(row.encoded)
	}
}

// commentListClose is the list's close, "]\n", as the final block of a raw deflate stream.
var commentListClose = func() []byte {
	var closed bytes.Buffer
	writer, _ := flate.NewWriter(&closed, answerCompressionLevel)
	_, _ = writer.Write([]byte("]\n"))
	_ = writer.Close()
	return closed.Bytes()
}()

// gzipHeader is the header gzip.Writer writes for an answer at answerCompressionLevel with no
// name, time or comment, taken from an empty member it writes, so the header's level byte is the
// level the pieces are compressed at.
var gzipHeader = func() []byte {
	var member bytes.Buffer
	writer, _ := gzip.NewWriterLevel(&member, answerCompressionLevel)
	_ = writer.Close()
	return member.Bytes()[:10]
}()

// plain is the answer as the list's encoder writes it.
func (l *commentList) plain() []byte {
	if len(l.rows) == 0 {
		return []byte("[]\n")
	}
	var answer bytes.Buffer
	answer.Grow(l.size)
	for _, piece := range l.pieces {
		writeCommentListText(&answer, piece.rows, piece.first)
	}
	answer.WriteString("]\n")
	return answer.Bytes()
}

// gzipped is the plain answer as one gzip member: the header, the pieces' deflate and the close's
// final block in one stream, then the checksum and the length of the plain answer. It inflates to
// plain byte for byte.
func (l *commentList) gzipped() []byte {
	answer := bytes.NewBuffer(make([]byte, 0, len(gzipHeader)+l.deflated+len(commentListClose)+8))
	answer.Write(gzipHeader)
	checksum := crc32.NewIEEE()
	for _, piece := range l.pieces {
		answer.Write(piece.deflated)
		writeCommentListText(checksum, piece.rows, piece.first)
	}
	answer.Write(commentListClose)
	_, _ = checksum.Write([]byte("]\n"))
	trailer := binary.LittleEndian.AppendUint32(nil, checksum.Sum32())
	answer.Write(binary.LittleEndian.AppendUint32(trailer, uint32(l.size)))
	return answer.Bytes()
}

// writeCommentListAnswer writes answer under key and keeps what it wrote by the rule every list
// answer is kept by (writeKeptListAnswer): compressed for a caller that takes gzip once it is
// compressibleMinimum bytes long, and plain otherwise.
func (s *server) writeCommentListAnswer(w http.ResponseWriter, key listAnswerKey, answer *commentList, ownerHeld bool) {
	if key.gzip && answer.size >= compressibleMinimum {
		s.writeKeptListAnswer(w, key, answer.gzipped(), true, ownerHeld)
		return
	}
	s.writeKeptListAnswer(w, key, answer.plain(), false, ownerHeld)
}
