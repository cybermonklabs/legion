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
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const commentListCacheBytes = 64 << 20

const commentListPieceBytes = 256 << 10

const commentListRowBytes = 128

const commentListEntryBytes = 512

type commentListKey struct {
	owner    string
	document bool
	filter   string
	trees    bool
	sight    string
}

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

type commentListPiece struct {
	rows     []*commentListRow
	first    bool
	textLen  int
	deflated []byte
}

type commentListStamp struct {
	watermark int64
	raisedBy  uint32
	epoch     int64
	storage   string
	unstored  bool
}

var commentListStampSQL = `coalesce(w.seq, 0), coalesce(w.xmin, '0'::xid),
	floor(extract(epoch from pg_postmaster_start_time()) * 1000000)::bigint, ` + commentListStorageSQL

var commentListStorageSQL = store.StorageIdentity{
	Tables: []string{
		"comments", "comment_mentions", "comment_deliveries", "comment_watermarks", "comment_list_marks",
		"asks", "messages", "message_blocks", "artifacts", "graph_nodes", "comment_scope_facts", "comment_scope_dependencies",
	},
	Triggers: []store.StorageTrigger{
		{Table: "comments", Name: "comments_watermark"},
		{Table: "comment_mentions", Name: "comment_mentions_watermark"},
		{Table: "comment_deliveries", Name: "comment_deliveries_watermark"},
		{Table: "comment_watermarks", Name: "comment_watermarks_guard"},
		{Table: "comment_list_marks", Name: "comment_list_marks_guard"},
		{Table: "comments", Name: "comments_scope_marks"},
		{Table: "asks", Name: "asks_scope_marks"},
		{Table: "messages", Name: "messages_scope_marks"},
		{Table: "artifacts", Name: "artifacts_scope_marks"},
		{Table: "graph_nodes", Name: "graph_nodes_scope_marks_insert"},
		{Table: "graph_nodes", Name: "graph_nodes_scope_marks_delete"},
		{Table: "graph_nodes", Name: "graph_nodes_scope_marks_update"},
		{Table: "comments", Name: "comments_hydration_collect"},
		{Table: "comment_mentions", Name: "comment_mentions_hydration_collect"},
		{Table: "comment_deliveries", Name: "comment_deliveries_hydration_collect"},
		{Table: "asks", Name: "asks_hydration_collect"},
		{Table: "messages", Name: "messages_hydration_collect"},
		{Table: "message_blocks", Name: "message_blocks_hydration_collect"},
		{Table: "artifacts", Name: "artifacts_hydration_collect"},
		{Table: "graph_nodes", Name: "graph_nodes_hydration_collect_insert"},
		{Table: "graph_nodes", Name: "graph_nodes_hydration_collect_delete"},
		{Table: "graph_nodes", Name: "graph_nodes_hydration_collect_update"},
		{Table: "comments", Name: "comments_hydration_truncate"},
		{Table: "asks", Name: "asks_hydration_truncate"},
		{Table: "messages", Name: "messages_hydration_truncate"},
		{Table: "message_blocks", Name: "message_blocks_hydration_truncate"},
		{Table: "artifacts", Name: "artifacts_hydration_truncate"},
		{Table: "graph_nodes", Name: "graph_nodes_hydration_truncate"},
	},
	Functions: []string{
		"comment_list_mark(text, uuid, uuid)",
		"comment_list_mark_scope(uuid[])",
		"comment_list_mark_below(uuid[])",
		"comment_list_mark_document(uuid, text)",
		"comment_quoted_item(text)",
		"comments_watermark()",
		"comment_side_table_watermark()",
		"comments_scope_marks()",
		"asks_scope_marks()",
		"messages_scope_marks()",
		"artifacts_scope_marks()",
		"graph_nodes_scope_marks()",
		"comment_list_mark_raw(text, uuid, uuid)",
		"kept_values_begin()",
		"comment_hydration_tables_ready()",
		"comment_hydration_schedule()",
		"comment_hydration_expand_marks()",
		"comment_hydration_quote_dependencies(uuid)",
		"comment_hydration_discover(boolean)",
		"comment_hydration_acquire(boolean)",
		"comment_hydration_guard()",
		"comment_hydration_refresh()",
		"comment_hydration_settle()",
		"comment_hydration_change(text, boolean)",
		"comment_hydration_reach(text, text, text)",
		"comment_hydration_collect()",
		"comment_scope_own(uuid)",
		"comment_scope_walk(uuid[])",
		"comment_scope_uuid(text)",
		"comment_scope_author(jsonb)",
		"comment_scope_status_projects(text)",
		"kept_values_settle_now()",
		"kept_values_settle()",
	},
}.SQL()

func (s *commentListStamp) settle() {
	if s.storage == "" {
		s.storage, s.unstored = "missing "+rand.Text(), true
	}
}

type commentListMark struct {
	comment [16]byte
	seq     int64
	xmin    uint32
}

type commentList struct {
	commentListStamp
	createdAt time.Time
	rows      []*commentListRow
	pieces    []commentListPiece
	size      int
	deflated  int
	charge    int64
}

type commentListCache struct {
	limit int64

	mu      sync.Mutex
	held    int64
	items   map[commentListKey]*list.Element
	order   *list.List
	evicted int
}

type commentListEntry struct {
	key  commentListKey
	list *commentList
	size int64
}

func newCommentListCache(limit int64) *commentListCache {
	return &commentListCache{limit: limit, items: map[commentListKey]*list.Element{}, order: list.New()}
}

func commentListEntrySize(key commentListKey, kept *commentList) int64 {
	return kept.charge + int64(len(key.owner)+len(key.filter)+len(key.sight)) + commentListEntryBytes
}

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
		key.owner, key.filter = strings.Clone(key.owner), strings.Clone(key.filter)
		c.items[key] = c.order.PushFront(&commentListEntry{key: key, list: kept, size: size})
		c.held += size
	}
	for c.held > c.limit {
		c.drop(c.order.Back())
	}
	if c.evicted > 0 && 2*c.evicted >= len(c.items) {
		c.renewItems()
	}
}

func (c *commentListCache) drop(element *list.Element) {
	entry := c.order.Remove(element).(*commentListEntry)
	delete(c.items, entry.key)
	c.held -= entry.size
	c.evicted++
}

func (c *commentListCache) renewItems() {
	items := make(map[commentListKey]*list.Element, len(c.items)+len(c.items)/4)
	for key, element := range c.items {
		items[key] = element
	}
	c.items = items
	c.evicted = 0
}

func (c *commentListCache) nearlyFull() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held >= c.limit/4*3
}

func (s *server) commentListAnswer(ctx context.Context, who model.Actor, owner owner, filter, name string, trees bool, basis commentListBasis) (*commentList, error) {
	key := commentListKey{owner: name, document: owner.ArtifactID != nil, filter: filter, trees: trees, sight: basis.sight}
	var answer *commentList
	var err error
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
	for index, row := range again {
		if asked[index].ReplyBlock != nil {
			asked[index].ReplyBlock.Scope = row.blockScope
		}
	}
	projectStatusComments(ctx, fresh)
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

func commentListMarksSQL(column, where string) string {
	from := ` from comment_list_marks m where m.` + column + ` = $1 and ` + where + ` order by m.comment_id)`
	return `array(select m.comment_id` + from + `, array(select m.seq` + from + `, array(select m.xmin` + from
}

type commentListMarkColumns struct {
	comments [][16]byte
	seqs     []int64
	xmins    []uint32
}

func (c commentListMarkColumns) marks() []commentListMark {
	marks := make([]commentListMark, len(c.comments))
	for index := range marks {
		marks[index] = commentListMark{comment: c.comments[index], seq: c.seqs[index], xmin: c.xmins[index]}
	}
	return marks
}

func commentListUpdateSQL(column string) string {
	return `
		select ` + commentListStampSQL + `, ` + commentListMarksSQL(column, "m.seq > $2") + `
		from (values (1)) as one(x)
		left join (select seq, xmin from comment_watermarks where ` + column + ` = $1) w on true
	`
}

var (
	issueCommentListUpdateQuery    = commentListUpdateSQL("issue_key")
	artifactCommentListUpdateQuery = commentListUpdateSQL("artifact_id")
)

var replyBlockMember = []byte(`"reply_block":`)

var questionDocumentMember = []byte(`,"question_document":`)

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

func (r *commentListRow) withBlock(block []byte) *commentListRow {
	encoded := make([]byte, 0, len(r.encoded)-(r.blockEnd-r.blockAt)+len(block))
	encoded = append(encoded, r.encoded[:r.blockAt]...)
	encoded = append(encoded, block...)
	encoded = append(encoded, r.encoded[r.blockEnd:]...)
	rewritten := *r
	rewritten.encoded, rewritten.blockEnd = encoded, r.blockAt+len(block)
	return &rewritten
}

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

func newCommentList(stamp commentListStamp, createdAt time.Time, rows []*commentListRow, kept []commentListPiece) *commentList {
	reusable := make(map[*commentListRow]*commentListPiece, len(kept))
	for index := range kept {
		if kept[index].textLen >= commentListPieceBytes {
			reusable[kept[index].rows[0]] = &kept[index]
		}
	}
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
		built.size -= len("[")
	}
	return built
}

var deflaters = sync.Pool{New: func() any {
	writer, _ := flate.NewWriter(io.Discard, answerCompressionLevel)
	return writer
}}

func compressCommentListPiece(rows []*commentListRow, first bool, textLen int) commentListPiece {
	var deflated bytes.Buffer
	deflated.Grow(textLen/8 + 64)
	writer := deflaters.Get().(*flate.Writer)
	defer deflaters.Put(writer)
	writer.Reset(&deflated)
	writeCommentListText(writer, rows, first)
	_ = writer.Flush()
	writer.Reset(io.Discard)
	return commentListPiece{rows: rows, first: first, textLen: textLen, deflated: deflated.Bytes()}
}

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

var commentListClose = func() []byte {
	var closed bytes.Buffer
	writer, _ := flate.NewWriter(&closed, answerCompressionLevel)
	_, _ = writer.Write([]byte("]\n"))
	_ = writer.Close()
	return closed.Bytes()
}()

var gzipHeader = func() []byte {
	var member bytes.Buffer
	writer, _ := gzip.NewWriterLevel(&member, answerCompressionLevel)
	_ = writer.Close()
	return member.Bytes()[:10]
}()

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

func (s *server) writeCommentListAnswer(w http.ResponseWriter, key listAnswerKey, answer *commentList, ownerHeld bool) {
	if key.gzip && answer.size >= compressibleMinimum {
		s.writeKeptListAnswer(w, key, answer.gzipped(), true, ownerHeld)
		return
	}
	s.writeKeptListAnswer(w, key, answer.plain(), false, ownerHeld)
}
