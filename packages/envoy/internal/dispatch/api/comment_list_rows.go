package api

import (
	"bytes"
	"cmp"
	"compress/flate"
	"compress/gzip"
	"container/list"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"slices"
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

// commentListEntryBytes is what one kept list costs beyond what its rows and pieces hold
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
// stands); epoch, the moment the database server started; and storage, the identity of the tables
// and triggers that keep the history (commentListStorageSQL). Every write of a row a list reads
// raises the list's watermark and marks the comment, in the transaction that writes it, and the
// watermark only rises (migration 20261213074229's guard). So under one epoch and one storage, two
// readings at one watermark read the same rows, and the comments marked past a kept watermark are
// every comment written since. Every trigger the storage names fires in every session, under
// session_replication_role = replica too (migration 20261213074229's ENABLE ALWAYS), so no write
// of those rows escapes it. A restore, a TRUNCATE, a table rewritten, a trigger disabled and
// enabled again or a trigger function replaced changes the storage, and while a trigger is
// disabled, or fires in ordinary sessions only, there is none; a load into another cluster, a
// point-in-time recovery or a restart changes the epoch. Each costs one whole build of each kept
// list and a new validator of each list.
// xmin is 32 bits and wraps: at one watermark a false match needs the same value raised by a
// transaction exactly 2^32 after the raise it replaced, on one run of the server.
type commentListStamp struct {
	watermark int64
	raisedBy  uint32
	epoch     int64
	storage   string
	// unstored is a stamp read with no storage (settle), whose lists and answers are kept by no one.
	unstored bool
}

// commentListStampSQL is the select list of a list's stamp, read from w, the list's
// comment_watermarks row as a table of its seq and its xmin, empty where the list has no row.
const commentListStampSQL = `coalesce(w.seq, 0), coalesce(w.xmin, '0'::xid),
	floor(extract(epoch from pg_postmaster_start_time()) * 1000000)::bigint, ` + commentListStorageSQL

// commentListStorageSQL is a stamp's storage: the hash of the oid and relfilenode of each table a
// comment list is read and marked from, of the oid and xmin of each trigger that marks or guards
// those tables with its function's oid and xmin, and of comment_list_mark's oid and xmin; or the
// empty string where one of them is missing or a trigger does not fire in every session
// (commentListStamp.settle): disabled, or turned back on for ordinary sessions only, as a
// data-only restore with --disable-triggers leaves it (ENABLE TRIGGER ALL). Writes such a trigger
// misses move nothing the stamp reads, so a hash of its state would stand through them. A table's
// relfilenode changes when it is truncated or rewritten (VACUUM FULL, CLUSTER, a rewriting ALTER
// TABLE); a trigger's row is written again when it is disabled or enabled, a function's when it is
// replaced; a restore with --clean makes each of them again. Each is looked up by its name as the
// statement runs (to_regclass, to_regprocedure), through the search path that resolves the
// statement's own table names: a '...'::regclass literal is resolved when a statement is prepared,
// and a statement a connection keeps would go on naming a table a restore dropped.
const commentListStorageSQL = `coalesce((
	select case when count(*) = 11 then md5(string_agg(part, ',' order by part)) end
	from (
		select concat_ws(' ', 'table', c.relname, c.oid, c.relfilenode) as part
		from unnest(array['comments', 'comment_mentions', 'comment_deliveries', 'comment_watermarks', 'comment_list_marks']) as kept(name)
		join pg_class c on c.oid = to_regclass(kept.name)
		union all
		select concat_ws(' ', 'trigger', t.tgname, t.oid, t.xmin, p.oid, p.xmin)
		from (values ('comments', 'comments_watermark'), ('comment_mentions', 'comment_mentions_watermark'),
		             ('comment_deliveries', 'comment_deliveries_watermark'), ('comment_watermarks', 'comment_watermarks_guard'),
		             ('comment_list_marks', 'comment_list_marks_guard')) as kept(rel, name)
		join pg_trigger t on t.tgrelid = to_regclass(kept.rel) and t.tgname = kept.name and t.tgenabled = 'A'
		join pg_proc p on p.oid = t.tgfoid
		union all
		select concat_ws(' ', 'function', p.proname, p.oid, p.xmin)
		from pg_proc p where p.oid = to_regprocedure('comment_list_mark(text, uuid, uuid)')
	) as storage
), '')`

// settle gives a stamp read with no storage a value no other reading shares, so no kept list
// builds from it and no validator built on it is matched: a trigger missing, or not firing in
// every session, means writes may move no watermark. Nothing built on such a stamp is kept, since
// no later read could take it.
func (s *commentListStamp) settle() {
	if s.storage == "" {
		s.storage, s.unstored = "missing "+rand.Text(), true
	}
}

// commentListMark is one row of comment_list_marks as an update reads it: the comment, the value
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
	// size is the length of the plain answer, and deflated the length of its pieces compressed.
	size     int
	deflated int
	// charge is what the rows and the pieces hold (newCommentList); the cache charges it beside the
	// list's entry and key (commentListEntrySize).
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
	ctx, unsettled := withUnsettledMark(ctx)
	// An issue's key comes back once the issue that held it is gone (commentListETag), and the
	// new issue's comments are none of the old list's. A database the basis reads in other storage
	// or under another start can lack comment_list_marks altogether, which the update reads, so it
	// is built whole without reading the marks.
	if kept := s.commentLists.get(key); kept != nil && kept.createdAt.Equal(basis.createdAt) &&
		kept.storage == basis.storage && kept.epoch == basis.epoch {
		answer, err = s.updateCommentList(ctx, kept, owner, filter, trees)
	} else {
		answer, err = s.buildCommentList(ctx, owner, filter, trees, basis)
	}
	if err != nil {
		return nil, err
	}
	if basis.keeps() && !answer.unstored && !unsettled.Load() {
		s.commentLists.put(key, answer)
	}
	return answer, nil
}

// buildCommentList reads owner's list whole (loadOwnerComments). The list is kept at the stamp the
// request's validator read, which is no later than the rows it reads, so a write between the two
// is read again by the next build rather than missed.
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
	return newCommentList(basis.commentListStamp, basis.createdAt, rows, nil), nil
}

// commentListUpdateBounds is what one transaction or statement of a kept list's update reads at
// most (updateCommentList): replies or the blocks they name, the blocks of one item read by its key
// (replyBlockItemLimit), the rows of comments marked past the kept watermark with their mentions
// and attempts, and the marks themselves. A server holds zero bounds, which mean replyBlockSlice,
// replyBlockItemLimit, commentListFreshSlice and commentListMarksBound; only a test sets others
// (server.commentListBounds), so a list of a few comments reads in several slices.
type commentListUpdateBounds struct {
	replies, items, fresh, marks int
}

// commentListFreshSlice is the most comments marked past a kept list's watermark whose rows,
// mentions and attempts one statement of its update reads. With every buffer of the database
// emptied first, the read of one marked comment's row and its side tables touched 20 pages, so 25
// come to at most about 500, 0.34 s at the 0.687 ms per page read Cloud SQL took in production.
const commentListFreshSlice = 25

// commentListMarksBound is the most marks past a kept list's watermark its update reads; a list
// with more is built whole (buildCommentList), which reads every comment once rather than each
// changed one apart. The update's first statement reads the marks three times, a page each at
// worst, so 150 come to about 450 pages; with that statement's catalog reads (about 80) and a
// slice of marked rows (about 500), the snapshot's transaction reads at most about 1,030 pages,
// 0.71 s at 0.687 ms a page. A snapshot that also reads the blocks its replies name holds no more
// marks than one slice of rows (about 75 pages) and the blocks of at most replyBlockSlice replies,
// at most about 2,800 pages (731 for the replies' rows and 2,072 for 250 blocks, as one statement
// of each read them cold), so it reads at most about 3,450 pages, 2.4 s.
const commentListMarksBound = 150

// commentListUpdateAttempts is how many times updateCommentList reads a kept list's changes before
// it builds the list whole: an attempt a write of the list overtakes between its snapshot and its
// last slice reads them again.
const commentListUpdateAttempts = 3

func (s *server) updateBounds() commentListUpdateBounds {
	return commentListUpdateBounds{
		replies: cmp.Or(s.commentListBounds.replies, replyBlockSlice),
		items:   cmp.Or(s.commentListBounds.items, replyBlockItemLimit),
		fresh:   cmp.Or(s.commentListBounds.fresh, commentListFreshSlice),
		marks:   cmp.Or(s.commentListBounds.marks, commentListMarksBound),
	}
}

// updateCommentList builds owner's list from kept: it reads the comments marked past kept's
// watermark with their mentions and delivery attempts, and the block each row that answers one
// names, and keeps every other row as kept holds it. The answer has to be one the whole build
// could have given at the stamp the new list is kept at: a row that no mark past the watermark
// names had no write after it, so kept holds it as the stamp's state does, and a write of two
// rows is read whole or not at all. That holds only where the history read continues the one kept
// was read at (commentList.continuedBy); where it does not, or where more comments are marked
// than an update reads, the list is built whole and kept at the stamp read.
//
// A read that size bounds is made in one snapshot, a repeatable-read transaction that reads the
// stamp, the marks, the marked rows and the blocks their replies name. A larger read keeps that
// transaction to the stamp, the marks and one slice of marked rows, and reads the rest after it
// commits, each statement its own transaction: the other marked rows a slice a statement, and the
// blocks every reply names (hydrateCommentReplyBlocksWithin), each item's as one read
// (refs.ReplyBlocksWithin), then the stamp again. The same stamp says no write of the list landed
// between the snapshot and that read - every write of a row the list reads raises the watermark in
// its own transaction, and the watermark only rises - so every later statement read the rows the
// snapshot read, and the answer is the snapshot's. What else a block shows - its own text, an
// ask's part, its removal - no stamp covers; every build reads it again whenever it reads, so the
// answer holds each item's blocks as one read found them. Another stamp means a write overtook the
// read, which then starts again from kept (readCommentListUpdate), commentListUpdateAttempts times
// at most before the list is built whole at the last stamp read, whose rows are no older than it.
func (s *server) updateCommentList(ctx context.Context, kept *commentList, owner owner, filter string, trees bool) (*commentList, error) {
	column, value, err := commentOwnerColumn(owner)
	if err != nil {
		return nil, err
	}
	var stamp commentListStamp
	for range commentListUpdateAttempts {
		var list *commentList
		if list, stamp, err = s.readCommentListUpdate(ctx, kept, owner, column, value, filter, trees); err != nil || list != nil {
			return list, err
		}
	}
	return s.buildCommentList(ctx, owner, filter, trees, commentListBasis{commentListStamp: stamp, createdAt: kept.createdAt})
}

// readCommentListUpdate is one attempt of updateCommentList: the list built from kept, and the
// stamp it is kept at; or no list and the stamp its last read found, where a write of the list
// overtook its slices.
func (s *server) readCommentListUpdate(
	ctx context.Context, kept *commentList, owner owner, column, value, filter string, trees bool,
) (*commentList, commentListStamp, error) {
	bounds := s.updateBounds()
	pool := s.deps.Store.Pool
	var now commentListStamp
	var rebuild, sliced bool
	var ids, snapshotIDs []string
	var changed map[string]bool
	var fresh, asked []model.Comment
	var again []*commentListRow
	var replies []*model.Comment
	if err := pool.RunReadOnly(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, func(tx pgx.Tx) error {
		var err error
		now, rebuild = commentListStamp{}, false
		var marked commentListMarkColumns
		if err := tx.QueryRow(ctx, `
		select `+commentListStampSQL+`, `+commentListMarksSQL(column, "m.seq > $2", "$3")+`
		from (values (1)) as one(x) left join (select seq, xmin from comment_watermarks where `+column+` = $1) w on true
	`, value, kept.watermark, bounds.marks+1).Scan(&now.watermark, &now.raisedBy, &now.epoch, &now.storage,
			&marked.comments, &marked.seqs, &marked.xmins); err != nil {
			return fmt.Errorf("read the comments marked past the kept list: %w", err)
		}
		now.settle()
		markedMarks := marked.marks()
		if len(markedMarks) > bounds.marks || !kept.continuedBy(now, markedMarks) {
			rebuild = true
			return nil
		}
		ids = make([]string, len(markedMarks))
		changed = make(map[string]bool, len(markedMarks))
		for index, mark := range markedMarks {
			ids[index] = uuid.UUID(mark.comment).String()
			changed[ids[index]] = true
		}
		snapshotIDs = ids[:min(len(ids), bounds.fresh)]
		fresh = nil
		if len(snapshotIDs) > 0 {
			if fresh, err = readOwnerCommentsAmong(ctx, tx, owner, filter, snapshotIDs); err != nil {
				return fmt.Errorf("read the marked comments: %w", err)
			}
			if err := hydrateCommentSides(ctx, tx, fresh); err != nil {
				return err
			}
		}
		// Every comment whose block is read again: the fresh ones, and each kept row that answers a
		// block, which its own mark does not cover. A kept row is read again as its id and the node it
		// answers, which is all the read of a block takes of a reply.
		again = nil
		for _, row := range kept.rows {
			if row.repliesToBlock != "" && !changed[row.id] {
				again = append(again, row)
			}
		}
		asked = make([]model.Comment, len(again))
		for index, row := range again {
			asked[index] = model.Comment{ID: row.id, RepliesToBlock: &row.repliesToBlock}
		}
		replies = blockReplies(fresh, asked)
		sliced = len(snapshotIDs) < len(ids) || len(replies) > bounds.replies
		if !sliced {
			if err := hydrateCommentReplyBlocksWithin(ctx, tx, everyReader, bounds.replies, bounds.items, replies...); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, commentListStamp{}, err
	}
	if rebuild {
		list, err := s.buildCommentList(ctx, owner, filter, trees, commentListBasis{commentListStamp: now, createdAt: kept.createdAt})
		return list, now, err
	}
	if sliced {
		if s.afterCommentListSnapshot != nil {
			s.afterCommentListSnapshot()
		}
		var later []model.Comment
		for slice := range slices.Chunk(ids[len(snapshotIDs):], bounds.fresh) {
			read, err := readOwnerCommentsAmong(ctx, pool, owner, filter, slice)
			if err != nil {
				return nil, commentListStamp{}, fmt.Errorf("read the marked comments: %w", err)
			}
			if err := hydrateCommentSides(ctx, pool, read); err != nil {
				return nil, commentListStamp{}, err
			}
			later = append(later, read...)
		}
		if err := hydrateCommentReplyBlocksWithin(ctx, pool, everyReader, bounds.replies, bounds.items, slices.Concat(replies, blockReplies(later, nil))...); err != nil {
			return nil, commentListStamp{}, err
		}
		var final commentListStamp
		if err := pool.QueryRow(ctx, `
			select `+commentListStampSQL+`
			from (values (1)) as one(x) left join (select seq, xmin from comment_watermarks where `+column+` = $1) w on true
		`, value).Scan(&final.watermark, &final.raisedBy, &final.epoch, &final.storage); err != nil {
			return nil, commentListStamp{}, fmt.Errorf("read the comment list's watermark again: %w", err)
		}
		final.settle()
		if final != now {
			return nil, final, nil
		}
		if len(later) > 0 {
			fresh = append(fresh, later...)
			slices.SortFunc(fresh, func(a, b model.Comment) int {
				return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.ID, b.ID))
			})
		}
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
		return nil, commentListStamp{}, err
	}
	rebuilt := make(map[*commentListRow]*commentListRow, len(again))
	for index, row := range again {
		block, err := json.Marshal(blocks[index])
		if err != nil {
			return nil, commentListStamp{}, fmt.Errorf("encode the list answer: %w", err)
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
	return newCommentList(now, kept.createdAt, rows, kept.pieces), now, nil
}

// blockReplies points into fresh and asked rather than copying them, so the read of their blocks
// (hydrateCommentReplyBlocksWithin) sets each ReplyBlock on the comment the rows are built from.
func blockReplies(fresh, asked []model.Comment) []*model.Comment {
	replies := make([]*model.Comment, 0, len(fresh)+len(asked))
	for index := range fresh {
		if fresh[index].RepliesToBlock != nil {
			replies = append(replies, &fresh[index])
		}
	}
	for index := range asked {
		replies = append(replies, &asked[index])
	}
	return replies
}

// continuedBy says whether now, a stamp read in an update's snapshot, continues the history l was
// read at, so that the comments marked past l's watermark (marked) are every change since: the
// database server has not restarted, the storage is the one l was read in (commentListStamp), and
// the watermark stands at l's, raised by the same transaction, or past it, where the raise to it
// marked a comment (a mark at the watermark under the transaction that raised it). That last rule
// refuses a raise that marked nothing, such as a hand-written UPDATE of the watermark; every raise
// of the triggers marks a comment in the call that raises (comment_list_mark).
func (l *commentList) continuedBy(now commentListStamp, marked []commentListMark) bool {
	switch {
	case now.epoch != l.epoch || now.storage != l.storage || now.watermark < l.watermark:
		return false
	case now.watermark == l.watermark:
		return now.raisedBy == l.raisedBy
	}
	return slices.ContainsFunc(marked, func(mark commentListMark) bool {
		return mark.seq == now.watermark && mark.xmin == now.raisedBy
	})
}

// commentListMarksSQL is three array subqueries over the marks of the owner whose column is $1 that
// where admits, the first limit of them in the order of their values, which the list's index of
// its marks by value reads in: their comments, their values and their transactions.
func commentListMarksSQL(column, where, limit string) string {
	from := ` from comment_list_marks m where m.` + column + ` = $1 and ` + where + ` order by m.seq limit ` + limit + `)`
	return `array(select m.comment_id` + from + `, array(select m.seq` + from + `, array(select m.xmin` + from
}

// commentListMarkColumns is marks as commentListMarksSQL reads them, one array a column.
type commentListMarkColumns struct {
	comments [][16]byte
	seqs     []int64
	xmins    []uint32
}

// marks is the columns as one mark a comment, in the order they were read, and never nil.
func (c commentListMarkColumns) marks() []commentListMark {
	marks := make([]commentListMark, len(c.comments))
	for index := range marks {
		marks[index] = commentListMark{comment: c.comments[index], seq: c.seqs[index], xmin: c.xmins[index]}
	}
	return marks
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

// newCommentList is the list of rows at stamp, compressed in pieces. A full piece of kept that
// holds the same rows at the same place in the new list is taken as it is; every other run of rows
// is compressed again, a run that has not filled a piece among them, so a list that grows at its
// end compresses its last piece again rather than gathering pieces of one row each.
func newCommentList(stamp commentListStamp, createdAt time.Time, rows []*commentListRow, kept []commentListPiece) *commentList {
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
	built.charge = int64(cap(rows))*int64(unsafe.Sizeof((*commentListRow)(nil))) +
		int64(cap(built.pieces))*int64(unsafe.Sizeof(commentListPiece{}))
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
