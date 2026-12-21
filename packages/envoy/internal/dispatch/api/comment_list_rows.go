package api

import (
	"bytes"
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
// The answer is the one the whole build writes for the request's reader, byte for byte: the rows in
// the order the list orders them (created_at, then id), each encoded as the list's encoder encodes
// it, between "[" and "]\n". What a row shows that no mark of it covers is the block it answers,
// which is read from another item (refs.ReplyBlocks), so every build reads the block of each such
// row again. The documents its body and that block resolve against (question_document,
// hydrateCommentReads) are decided from rows beyond the comment's own and from who may see them,
// and a write of any of those marks the comment too (20261221015005_comment_list_scope_marks), so
// a row no mark names still names the documents its build read. Those are its reader's: where
// another reader may read them otherwise (refs.CommentScopesReaderBound), the row records whose
// build made it, and a build for any other reader reads it again (commentListRow.readerBound).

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
// 120 bytes on a 64-bit build, which the allocator rounds to 128.
const commentListRowBytes = 128

// commentListEntryBytes is what one kept list costs beyond what its rows and pieces hold
// (commentList.charge) and the bytes of its key's strings: the cache's entry, its slot in the map
// and its element in the order, and the list itself. It is a round number above what those come to
// on a 64-bit build, because the figure it keeps honest is the memory a flood of empty lists under
// ?artifact= scopes a caller chooses takes, and that flood is all entry and no list.
const commentListEntryBytes = 512

// commentListKey names one kept list: its owner as the request spelled it, whether that owner is a
// document rather than an issue, the ?artifact= scope and the trees variant, each of which gives
// the list other bytes. The reader, who also gives it other bytes, is no part of it: a build for one
// reader reads again each row whose documents another reader's build read otherwise
// (updateCommentList), so one list serves each reader, and the list a starting server warms
// (warmCommentLists) serves the first read of each.
type commentListKey struct {
	owner    string
	document bool
	filter   string
	trees    bool
}

// commentListRow is one comment of a kept list: what orders it, its JSON exactly as the answer
// writes it, and, for a comment that answers a block, the node of that block, where in the JSON
// its block starts and ends and the document it resolves against, which is what every build needs
// to read the block again and write it in place. readerBound is the credential of the reader whose
// build made the row (readerCredential) where another reader may read its documents otherwise,
// and nil where every reader reads them alike. A row is never changed once made, so two lists
// share the rows they both hold.
type commentListRow struct {
	id             string
	createdAt      time.Time
	encoded        []byte
	repliesToBlock string
	blockAt        int
	blockEnd       int
	blockScope     model.TextScope
	readerBound    *string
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
// those tables with its function's oid and xmin, and of the oid and xmin of each function those
// triggers call; or the empty string where one of them is missing or a trigger does not fire in
// every session (commentListStamp.settle): disabled, or turned back on for ordinary sessions only,
// as a data-only restore with --disable-triggers leaves it (ENABLE TRIGGER ALL). Writes such a
// trigger misses move nothing the stamp reads, so a hash of its state would stand through them. A
// table's relfilenode changes when it is truncated or rewritten (VACUUM FULL, CLUSTER, a rewriting
// ALTER TABLE); a trigger's row is written again when it is disabled or enabled, a function's when
// it is replaced; a restore with --clean makes each of them again. The tables are the comment
// tables and those a comment's documents are decided from (asks, messages, artifacts and the
// store's nodes, 20261221015005_comment_list_scope_marks). Each is looked up by its name as the
// statement runs (to_regclass, to_regprocedure), through the search path that resolves the
// statement's own table names: a '...'::regclass literal is resolved when a statement is prepared,
// and a statement a connection keeps would go on naming a table a restore dropped.
const commentListStorageSQL = `coalesce((
	select case when count(*) = 26 then md5(string_agg(part, ',' order by part)) end
	from (
		select concat_ws(' ', 'table', c.relname, c.oid, c.relfilenode) as part
		from unnest(array['comments', 'comment_mentions', 'comment_deliveries', 'comment_watermarks', 'comment_list_marks',
		                  'asks', 'messages', 'artifacts', 'graph_nodes']) as kept(name)
		join pg_class c on c.oid = to_regclass(kept.name)
		union all
		select concat_ws(' ', 'trigger', t.tgname, t.oid, t.xmin, p.oid, p.xmin)
		from (values ('comments', 'comments_watermark'), ('comment_mentions', 'comment_mentions_watermark'),
		             ('comment_deliveries', 'comment_deliveries_watermark'), ('comment_watermarks', 'comment_watermarks_guard'),
		             ('comment_list_marks', 'comment_list_marks_guard'), ('comments', 'comments_scope_marks'),
		             ('asks', 'asks_scope_marks'), ('messages', 'messages_scope_marks'), ('artifacts', 'artifacts_scope_marks'),
		             ('graph_nodes', 'graph_nodes_scope_marks_insert'), ('graph_nodes', 'graph_nodes_scope_marks_delete'),
		             ('graph_nodes', 'graph_nodes_scope_marks_update')) as kept(rel, name)
		join pg_trigger t on t.tgrelid = to_regclass(kept.rel) and t.tgname = kept.name and t.tgenabled = 'A'
		join pg_proc p on p.oid = t.tgfoid
		union all
		select concat_ws(' ', 'function', p.proname, p.oid, p.xmin)
		from unnest(array['comment_list_mark(text, uuid, uuid)', 'comment_list_mark_scope(uuid[])', 'comment_list_mark_below(uuid[])',
		                  'comment_list_mark_document(uuid, text)', 'comment_quoted_item(text)']) as kept(name)
		join pg_proc p on p.oid = to_regprocedure(kept.name)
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

// commentListAnswer is the list owner answers who at the present, scoped to filter and read with or
// without its display trees, built from the list kept for it where there is one and whole
// otherwise; basis is what the request's validator was read from. The list is kept for the next
// read unless no row holds its owner (writeKeptListAnswer says why).
func (s *server) commentListAnswer(ctx context.Context, who model.Actor, owner owner, filter, name string, trees bool, basis commentListBasis) (*commentList, error) {
	key := commentListKey{owner: name, document: owner.ArtifactID != nil, filter: filter, trees: trees}
	var answer *commentList
	var err error
	// An issue's key comes back once the issue that held it is gone (commentListETag), and the
	// new issue's comments are none of the old list's. A database the basis reads in other storage
	// or under another start can lack comment_list_marks altogether, which the update reads, so it
	// is built whole without reading the marks.
	if kept := s.commentLists.get(key); kept != nil && kept.createdAt.Equal(basis.createdAt) &&
		kept.storage == basis.storage && kept.epoch == basis.epoch {
		answer, err = s.updateCommentList(ctx, who, kept, owner, filter, trees)
	} else {
		answer, err = s.buildCommentList(ctx, who, owner, filter, trees, basis)
	}
	if err != nil {
		return nil, err
	}
	if basis.keeps() && !answer.unstored {
		s.commentLists.put(key, answer)
	}
	return answer, nil
}

// buildCommentList reads owner's list whole for who: each reply's block as everyReader, as every
// reader is answered it, and the documents each row names for who (hydrateComments). The list is
// kept at the stamp the request's validator read, which is no later than the rows it reads, so a
// write between the two is read again by the next build rather than missed.
func (s *server) buildCommentList(ctx context.Context, who model.Actor, owner owner, filter string, trees bool, basis commentListBasis) (*commentList, error) {
	comments, err := readOwnerComments(ctx, s.deps.Store.Pool, owner, filter)
	if err != nil {
		return nil, err
	}
	comments, scopes, err := s.hydrateComments(ctx, s.deps.Store.Pool, everyReader, &who, comments)
	if err != nil {
		return nil, err
	}
	reader := s.readDisplayTrees(ctx, trees)
	reads := shapedComments(comments, reader)
	reader.resolve()
	rows, err := newCommentListRows(comments, reads, scopes, readerCredential(who))
	if err != nil {
		return nil, err
	}
	return newCommentList(basis.commentListStamp, basis.createdAt, rows, nil), nil
}

// updateCommentList builds owner's list for who from kept: it reads, in one snapshot, the comments
// marked past kept's watermark, then those comments and each kept row a build for another reader
// made whose documents another reader may read otherwise (commentListRow.readerBound), with their
// mentions, delivery attempts and documents for who, and the block each row that answers one
// names, and keeps every other row as kept holds it. The snapshot is what makes the answer one the
// whole build could have given: a row that no mark past the watermark names had no write after it,
// of its own rows or of any row its documents are decided from
// (20261221015005_comment_list_scope_marks), so kept holds it as the snapshot does; such a row
// names who's documents where every reader reads them alike or a build for who made it; and a
// write of two rows is read whole or not at all. That holds only where the history the snapshot
// reads continues the one kept was read at (commentList.continuedBy); where it does not, the list
// is built whole and kept at the stamp the snapshot read.
func (s *server) updateCommentList(ctx context.Context, who model.Actor, kept *commentList, owner owner, filter string, trees bool) (*commentList, error) {
	_, value, err := commentOwnerColumn(owner)
	if err != nil {
		return nil, err
	}
	query := issueCommentListUpdateQuery
	if owner.ArtifactID != nil {
		query = artifactCommentListUpdateQuery
	}
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var now commentListStamp
	var marked commentListMarkColumns
	if err := tx.QueryRow(ctx, query, value, kept.watermark).Scan(
		&now.watermark, &now.raisedBy, &now.epoch, &now.storage, &marked.comments, &marked.seqs, &marked.xmins); err != nil {
		return nil, fmt.Errorf("read the comments marked past the kept list: %w", err)
	}
	now.settle()
	markedMarks := marked.marks()
	if !kept.continuedBy(now, markedMarks) {
		_ = tx.Rollback(ctx)
		return s.buildCommentList(ctx, who, owner, filter, trees, commentListBasis{commentListStamp: now, createdAt: kept.createdAt})
	}
	credential := readerCredential(who)
	ids := make([]string, len(markedMarks))
	changed := make(map[string]bool, len(markedMarks))
	for index, mark := range markedMarks {
		ids[index] = uuid.UUID(mark.comment).String()
		changed[ids[index]] = true
	}
	// A kept row another reader's build made, whose documents another reader may read otherwise,
	// is read again as a marked row is.
	for _, row := range kept.rows {
		if !changed[row.id] && row.readerBound != nil && *row.readerBound != credential {
			ids = append(ids, row.id)
			changed[row.id] = true
		}
	}
	var fresh []model.Comment
	if len(ids) > 0 {
		if fresh, err = readOwnerCommentsAmong(ctx, tx, owner, filter, ids); err != nil {
			return nil, fmt.Errorf("read the comments the kept list reads again: %w", err)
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
	var scopes map[string]commentScopes
	if len(fresh) > 0 {
		if scopes, err = hydrateCommentSides(ctx, tx, &who, fresh); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	// A block read again for a row no mark names resolves against the document the row's block
	// did: no write moved what that document is decided from, and the row is who's.
	for index, row := range again {
		if asked[index].ReplyBlock != nil {
			asked[index].ReplyBlock.Scope = row.blockScope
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
	freshRows, err := newCommentListRows(fresh, reads, scopes, credential)
	if err != nil {
		return nil, err
	}
	rebuilt := make(map[*commentListRow]*commentListRow, len(again))
	for index, row := range again {
		block, err := json.Marshal(blocks[index])
		if err != nil {
			return nil, fmt.Errorf("encode the list answer: %w", err)
		}
		if !bytes.Equal(row.encoded[row.blockAt:row.blockEnd], block) {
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
	return newCommentList(now, kept.createdAt, rows, kept.pieces), nil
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

// commentListUpdateSQL is updateCommentList's one statement for the list of the owner whose column
// of comments is column (commentOwnerColumn), bound as the owner and the kept watermark: the list's
// stamp and the marks past the kept watermark (commentListMarksSQL).
func commentListUpdateSQL(column string) string {
	return `
		select ` + commentListStampSQL + `, ` + commentListMarksSQL(column, "m.seq > $2") + `
		from (values (1)) as one(x)
		left join (select seq, xmin from comment_watermarks where ` + column + ` = $1) w on true
	`
}

// issueCommentListUpdateQuery and artifactCommentListUpdateQuery are commentListUpdateSQL for an
// issue's list and a document's, each built once rather than per read.
var (
	issueCommentListUpdateQuery    = commentListUpdateSQL("issue_key")
	artifactCommentListUpdateQuery = commentListUpdateSQL("artifact_id")
)

// replyBlockMember is the key of the member that holds the block a reply answers: shapedComment's
// own field, after the embedded comment's and the body tree's, and followed by no member but the
// document the row names (model.NamedDocument), an id or null, or by none where the row names
// none. No key inside the block it holds is named so, so its last occurrence is the member.
var replyBlockMember = []byte(`"reply_block":`)

// questionDocumentMember is the key of the member that follows the block where the row names a
// document (model.NamedDocument), with the comma before it.
var questionDocumentMember = []byte(`,"question_document":`)

// newCommentListRows is the rows of comments, shaped as reads holds them, each encoded exactly as
// the list's encoder writes it in the answer (encodeListAnswer): json.Marshal and the encoder share
// one encoding, HTML escaping included, and an element of a slice is addressable, which a pointer
// to it keeps. scopes is the documents each comment names for credential's reader
// (hydrateCommentSides): a row whose documents another reader may read otherwise keeps credential
// (commentListRow.readerBound), and a row that answers a block keeps that block's document and
// where in its JSON the block starts and ends, so a later build that reads the block again writes
// it in place (commentListRow.withBlock). The block ends where the members after it start, which
// the row's own document spells (replyBlockEnd), so no block is encoded twice.
func newCommentListRows(comments []model.Comment, reads []shapedComment, scopes map[string]commentScopes, credential string) ([]*commentListRow, error) {
	rows := make([]*commentListRow, len(reads))
	for index := range reads {
		encoded, err := json.Marshal(&reads[index])
		if err != nil {
			return nil, fmt.Errorf("encode the list answer: %w", err)
		}
		read := scopes[comments[index].ID]
		row := &commentListRow{id: comments[index].ID, createdAt: comments[index].CreatedAt, encoded: encoded, blockScope: read.block}
		if read.readerBound {
			row.readerBound = &credential
		}
		if node := comments[index].RepliesToBlock; node != nil {
			at := bytes.LastIndex(encoded, replyBlockMember)
			end, ok := replyBlockEnd(encoded, reads[index].QuestionDocument)
			if at < 0 || !ok || end < at+len(replyBlockMember) {
				return nil, fmt.Errorf("encode the list answer: the row of comment %s holds its block in no %s member", row.id, replyBlockMember)
			}
			row.repliesToBlock, row.blockAt, row.blockEnd = *node, at+len(replyBlockMember), end
		}
		rows[index] = row
	}
	return rows, nil
}

// replyBlockEnd is where the block member of a row whose JSON is encoded ends: at the row's close,
// or at the document the row names where it names one, written as model.NamedDocument writes
// document (replyBlockMember). It is false where encoded does not end so.
func replyBlockEnd(encoded []byte, document model.TextScope) (int, bool) {
	end := len(encoded) - len(`}`)
	if end < 0 || encoded[end] != '}' {
		return 0, false
	}
	if !document.Named {
		return end, true
	}
	named, err := document.MarshalJSON()
	if err != nil {
		return 0, false
	}
	end -= len(questionDocumentMember) + len(named)
	if end < 0 || !bytes.HasPrefix(encoded[end:], questionDocumentMember) || !bytes.HasPrefix(encoded[end+len(questionDocumentMember):], named) {
		return 0, false
	}
	return end, true
}

// withBlock is r with block, the JSON of the block it answers, in place of the block it holds.
func (r *commentListRow) withBlock(block []byte) *commentListRow {
	encoded := make([]byte, 0, len(r.encoded)-(r.blockEnd-r.blockAt)+len(block))
	encoded = append(encoded, r.encoded[:r.blockAt]...)
	encoded = append(encoded, block...)
	encoded = append(encoded, r.encoded[r.blockEnd:]...)
	rewritten := *r
	rewritten.encoded, rewritten.blockEnd = encoded, r.blockAt+len(block)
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
		built.charge += commentListRowBytes + int64(cap(row.encoded)+len(row.id)+len(row.repliesToBlock)+len(row.blockScope.Document))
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
