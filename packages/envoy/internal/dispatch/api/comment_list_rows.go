package api

import (
	"bytes"
	"compress/flate"
	"container/list"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
// memory is not known; a server holds a share of its memory between this and 1 GiB
// (memorybudget.Share, register).
const commentListCacheBytes = 64 << 20

// commentListPieceBytes is how much of a list's text one piece compresses. A piece starts afresh,
// with no window of the text before it, so the larger the piece the closer the whole is to one
// stream; the smaller, the less a change costs to compress again. At gzip.BestSpeed a quarter of a
// mebibyte of comment JSON compresses in about two milliseconds.
const commentListPieceBytes = 256 << 10

// commentListRowBytes is what a kept row costs beyond its JSON: the row itself, its pointer in the
// list and the slice headers of the pieces that hold it, rounded up.
const commentListRowBytes = 128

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
// writes it, and, for a comment that answers a block, the comment itself, whose block every build
// reads again. A row is never changed once made, so two lists share the rows they both hold.
type commentListRow struct {
	id        string
	createdAt time.Time
	encoded   []byte
	replying  *model.Comment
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

// commentList is a kept list: the watermark and the issue's created_at it was read at, its rows in
// list order, and its pieces, which cover the rows in order.
type commentList struct {
	watermark int64
	createdAt time.Time
	rows      []*commentListRow
	pieces    []commentListPiece
	// size is the length of the plain answer, and deflated the length of its pieces compressed.
	size     int
	deflated int
	charge   int64
}

// commentListCache is the lists one server keeps, least recently used first out, under a bound
// on what they hold. Unlike the answers it keeps by content (listAnswerCache), a key here is a
// list and its value is replaced by each build. built and updated count the whole builds and the
// builds from a kept list, which a test reads to tell the two apart; nothing else reads them.
type commentListCache struct {
	limit int64

	mu    sync.Mutex
	held  int64
	items map[commentListKey]*list.Element
	order *list.List // of *commentListEntry, the most recently used at the front

	built, updated atomic.Uint64
}

type commentListEntry struct {
	key  commentListKey
	list *commentList
}

func newCommentListCache(limit int64) *commentListCache {
	return &commentListCache{limit: limit, items: map[commentListKey]*list.Element{}, order: list.New()}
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
	c.mu.Lock()
	defer c.mu.Unlock()
	if element, held := c.items[key]; held {
		c.held -= element.Value.(*commentListEntry).list.charge
		c.order.Remove(element)
		delete(c.items, key)
	}
	if kept.charge > c.limit {
		return
	}
	c.items[key] = c.order.PushFront(&commentListEntry{key: key, list: kept})
	c.held += kept.charge
	for c.held > c.limit {
		evicted := c.order.Remove(c.order.Back()).(*commentListEntry)
		delete(c.items, evicted.key)
		c.held -= evicted.list.charge
	}
}

// forget drops every kept list, so the next read of each builds it whole. Only a test calls it,
// to read the whole build's answer beside the one built from a kept list.
func (c *commentListCache) forget() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.items = map[commentListKey]*list.Element{}
	c.order.Init()
	c.held = 0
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
// read unless no row holds its owner (writeListAnswer says why).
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

// buildCommentList reads owner's list whole, as every read did before lists were kept. The list is
// kept at the watermark the request's validator read, which is no later than the rows it reads, so
// a write between the two is read again by the next build rather than missed.
func (s *server) buildCommentList(ctx context.Context, owner owner, filter string, trees bool, basis commentListBasis) (*commentList, error) {
	comments, err := s.loadOwnerComments(ctx, s.deps.Store.Pool, everyReader, owner, filter)
	if err != nil {
		return nil, err
	}
	rows, err := s.encodeCommentListRows(ctx, comments, trees)
	if err != nil {
		return nil, err
	}
	if s.commentLists != nil {
		s.commentLists.built.Add(1)
	}
	return newCommentList(basis.watermark, basis.createdAt, rows, nil), nil
}

// updateCommentList builds owner's list from kept: it reads, in one snapshot, the comments marked
// past kept's watermark with their mentions and delivery attempts, and the block each row that
// answers one names, and keeps every other row as kept holds it. The snapshot is what makes the
// answer one the whole build could have given: a row that no mark past the watermark names had no
// write after it, so kept holds it as the snapshot does, and a write of two rows is read whole or
// not at all.
func (s *server) updateCommentList(ctx context.Context, kept *commentList, owner owner, filter string, trees bool) (*commentList, error) {
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ownerColumn, ownerValue, err := commentOwnerColumn(owner)
	if err != nil {
		return nil, err
	}
	var watermark int64
	var marked []string
	if err := tx.QueryRow(ctx, `
		select coalesce((select seq from comment_watermarks where `+ownerColumn+` = $1), 0),
		       array(select comment_id::text from comment_list_marks where `+ownerColumn+` = $1 and seq > $2)
	`, ownerValue, kept.watermark).Scan(&watermark, &marked); err != nil {
		return nil, fmt.Errorf("read the comments marked past the kept list: %w", err)
	}
	// A watermark below the kept one has started again - a database restored under a running
	// server - and the marks of what was written since may not pass the kept watermark at all.
	if watermark < kept.watermark {
		_ = tx.Rollback(ctx)
		return s.buildCommentList(ctx, owner, filter, trees, commentListBasis{watermark: watermark, createdAt: kept.createdAt})
	}
	var fresh []model.Comment
	if len(marked) > 0 {
		if fresh, err = readMarkedComments(ctx, tx, ownerColumn, ownerValue, filter, marked); err != nil {
			return nil, err
		}
		if err := hydrateCommentSides(ctx, tx, fresh); err != nil {
			return nil, err
		}
	}
	changed := make(map[string]bool, len(marked))
	for _, id := range marked {
		changed[id] = true
	}
	// Every comment whose block is read again: the fresh ones and each kept row that answers a
	// block, which its own mark does not cover.
	reread := fresh
	for _, row := range kept.rows {
		if row.replying != nil && !changed[row.id] {
			again := *row.replying
			again.ReplyBlock = nil
			reread = append(reread, again)
		}
	}
	replies := make([]*model.Comment, len(reread))
	for index := range reread {
		replies[index] = &reread[index]
	}
	if err := hydrateCommentReplyBlocks(ctx, tx, everyReader, replies...); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	encoded, err := s.encodeCommentListRows(ctx, reread, trees)
	if err != nil {
		return nil, err
	}
	freshRows := encoded[:len(fresh)]
	rebuilt := make(map[string]*commentListRow, len(encoded)-len(fresh))
	for _, row := range encoded[len(fresh):] {
		rebuilt[row.id] = row
	}
	rows := make([]*commentListRow, 0, len(kept.rows)+len(freshRows))
	next := 0
	for _, row := range kept.rows {
		if changed[row.id] {
			continue
		}
		if again, read := rebuilt[row.id]; read && !bytes.Equal(again.encoded, row.encoded) {
			row = again
		}
		for next < len(freshRows) && commentListOrder(freshRows[next], row) < 0 {
			rows = append(rows, freshRows[next])
			next++
		}
		rows = append(rows, row)
	}
	rows = append(rows, freshRows[next:]...)
	if s.commentLists != nil {
		s.commentLists.updated.Add(1)
	}
	return newCommentList(watermark, kept.createdAt, rows, kept.pieces), nil
}

// commentOwnerColumn is the column of a comments row that names owner, with the value it holds.
func commentOwnerColumn(owner owner) (column, value string, err error) {
	switch {
	case owner.IssueKey != nil:
		return "issue_key", *owner.IssueKey, nil
	case owner.ArtifactID != nil:
		return "artifact_id", *owner.ArtifactID, nil
	}
	return "", "", errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
}

// readMarkedComments is the comments among marked that are on the owner's list now, in list order:
// a marked comment that is gone, or that a write moved off the list or out of its ?artifact= scope,
// is not among them, and so leaves the list.
func readMarkedComments(ctx context.Context, q queryer, ownerColumn, ownerValue, filter string, marked []string) ([]model.Comment, error) {
	rows, err := q.Query(ctx, `
		select `+commentColumns+`
		from comments
		where id = any($1::uuid[]) and `+ownerColumn+` = $2 and ($3 = '' or anchor->>'artifact_id' = $3)
		order by created_at, id
	`, marked, ownerValue, filter)
	if err != nil {
		return nil, fmt.Errorf("read the marked comments: %w", err)
	}
	comments, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Comment, error) { return scanComment(row) })
	if err != nil {
		return nil, fmt.Errorf("read the marked comments: %w", err)
	}
	return comments, nil
}

// encodeCommentListRows shapes comments as the list shows them, reads their display trees in one
// read where trees asks for them, and encodes each row exactly as the list's encoder writes it in
// the answer (encodeListAnswer): json.Marshal and the encoder share one encoding, HTML escaping
// included, and an element of a slice is addressable, which a pointer to it keeps.
func (s *server) encodeCommentListRows(ctx context.Context, comments []model.Comment, trees bool) ([]*commentListRow, error) {
	reader := s.readDisplayTrees(ctx, trees)
	reads := shapedComments(comments, reader)
	reader.resolve()
	rows := make([]*commentListRow, len(reads))
	for index := range reads {
		encoded, err := json.Marshal(&reads[index])
		if err != nil {
			return nil, fmt.Errorf("encode the list answer: %w", err)
		}
		row := &commentListRow{id: comments[index].ID, createdAt: comments[index].CreatedAt, encoded: encoded}
		if comments[index].RepliesToBlock != nil {
			replying := comments[index]
			row.replying = &replying
		}
		rows[index] = row
	}
	return rows, nil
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

// newCommentList is the list of rows, compressed in pieces. A full piece of kept that holds the
// same rows at the same place in the new list is taken as it is; every other run of rows is
// compressed again, a run that has not filled a piece among them, so a list that grows at its end
// compresses its last piece again rather than gathering pieces of one row each.
func newCommentList(watermark int64, createdAt time.Time, rows []*commentListRow, kept []commentListPiece) *commentList {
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
	built := &commentList{watermark: watermark, createdAt: createdAt, rows: rows, size: len("[]\n")}
	for start := 0; start < len(rows); {
		if piece := startsReusable(start); piece != nil {
			built.pieces = append(built.pieces, *piece)
			start += len(piece.rows)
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
	for _, piece := range built.pieces {
		built.size += piece.textLen
		built.deflated += len(piece.deflated)
		built.charge += int64(len(piece.deflated)) + int64(len(piece.rows))*commentListRowBytes
		for _, row := range piece.rows {
			built.charge += int64(len(row.encoded))
			if row.replying != nil {
				built.charge += int64(len(row.replying.Body)) + commentListRowBytes
			}
		}
	}
	if len(rows) > 0 {
		// The pieces' text opens the list, so only its close is left of the empty list's "[]\n".
		built.size -= len("[")
	}
	return built
}

// deflaters are the raw deflate compressors at the level every answer is compressed at
// (gzipWriters).
var deflaters = sync.Pool{New: func() any {
	writer, _ := flate.NewWriter(io.Discard, flate.BestSpeed)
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
	writer, _ := flate.NewWriter(&closed, flate.BestSpeed)
	_, _ = writer.Write([]byte("]\n"))
	_ = writer.Close()
	return closed.Bytes()
}()

// gzipHeader is the header gzip.Writer writes for an answer at gzip.BestSpeed with no name, time
// or comment: the magic, deflate, no flags, no time, XFL 4 for the fastest level and OS 255.
var gzipHeader = []byte{0x1f, 0x8b, 8, 0, 0, 0, 0, 0, 4, 255}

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

// writeCommentListAnswer writes answer under key and keeps what it wrote, as writeListAnswer does
// for an answer encoded whole: compressed for a caller that takes gzip once it is
// compressibleMinimum bytes long, and plain otherwise.
func (s *server) writeCommentListAnswer(w http.ResponseWriter, key listAnswerKey, answer *commentList, ownerHeld bool) {
	body, gzipped := listAnswerBytes(nil), false
	if key.gzip && answer.size >= compressibleMinimum {
		body, gzipped = answer.gzipped(), true
	} else {
		body = answer.plain()
	}
	if ownerHeld && gzipped == key.gzip {
		s.listAnswers.keep(key, body)
	}
	writeListAnswerBytes(w, gzipped, body)
}
