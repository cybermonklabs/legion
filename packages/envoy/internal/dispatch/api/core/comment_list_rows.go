package core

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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const commentListPieceBytes = 256 << 10

const commentListRowBytes = 128

const commentListEntryBytes = 512

type CommentListKey struct {
	owner    string
	document bool
	filter   string
	trees    bool
	sight    string
	reader   string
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
	Watermark int64  `json:"-" dispatch:"private"`
	RaisedBy  uint32 `json:"-" dispatch:"private"`
	Epoch     int64  `json:"-" dispatch:"private"`
	Storage   string `json:"-" dispatch:"private"`
	unstored  bool
}

var commentListStampSQL = `coalesce(w.seq, 0), coalesce(w.xmin, '0'::xid),
	floor(extract(epoch from pg_postmaster_start_time()) * 1000000)::bigint, ` + commentListStorageSQL

var commentListStorageSQL = store.StorageIdentity{
	Tables: []string{
		"comments", "comment_mentions", "comment_deliveries", "comment_watermarks", "comment_list_marks",
		"asks", "messages", "artifacts", "graph_nodes",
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
	},
	Functions: []string{
		"comment_list_mark(text, uuid, uuid)",
		"comment_list_mark_scope(uuid[])",
		"comment_list_mark_below(uuid[])",
		"comment_list_mark_document(uuid, text)",
		"comment_quoted_item(text)",
	},
}.SQL()

func (s *commentListStamp) settle() {
	if s.Storage == "" {
		s.Storage, s.unstored = "missing "+rand.Text(), true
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

type CommentListCache struct {
	Limit int64 `json:"-" dispatch:"private"`

	mu      sync.Mutex
	held    int64
	Items   map[CommentListKey]*list.Element `json:"-" dispatch:"private"`
	Order   *list.List                       `json:"-" dispatch:"private"`
	evicted int
}

type commentListEntry struct {
	key  CommentListKey
	list *commentList
	size int64
}

func commentListEntrySize(key CommentListKey, kept *commentList) int64 {
	return kept.charge + int64(len(key.owner)+len(key.filter)+len(key.sight)+len(key.reader)) + commentListEntryBytes
}

func (c *CommentListCache) get(key CommentListKey) *commentList {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	element, held := c.Items[key]
	if !held {
		return nil
	}
	c.Order.MoveToFront(element)
	return element.Value.(*commentListEntry).list
}

func (c *CommentListCache) put(key CommentListKey, kept *commentList) {
	if c == nil {
		return
	}
	size := commentListEntrySize(key, kept)
	c.mu.Lock()
	defer c.mu.Unlock()
	element, held := c.Items[key]
	switch {
	case size > c.Limit && held:
		c.drop(element)
	case size > c.Limit:
	case held:
		entry := element.Value.(*commentListEntry)
		c.held += size - entry.size
		entry.list, entry.size = kept, size
		c.Order.MoveToFront(element)
	default:
		key.owner, key.filter, key.reader = strings.Clone(key.owner), strings.Clone(key.filter), strings.Clone(key.reader)
		c.Items[key] = c.Order.PushFront(&commentListEntry{key: key, list: kept, size: size})
		c.held += size
	}
	for c.held > c.Limit {
		c.drop(c.Order.Back())
	}
	if c.evicted > 0 && 2*c.evicted >= len(c.Items) {
		c.renewItems()
	}
}

func (c *CommentListCache) drop(element *list.Element) {
	entry := c.Order.Remove(element).(*commentListEntry)
	delete(c.Items, entry.key)
	c.held -= entry.size
	c.evicted++
}

func (c *CommentListCache) renewItems() {
	items := make(map[CommentListKey]*list.Element, len(c.Items)+len(c.Items)/4)
	for key, element := range c.Items {
		items[key] = element
	}
	c.Items = items
	c.evicted = 0
}

func (c *CommentListCache) NearlyFull() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held >= c.Limit/4*3
}

func (s *Server) commentListReader(ctx context.Context) (string, error) {
	viewer := ViewerFrom(ctx)
	if access.SeesEveryRow(viewer) {
		return "", nil
	}
	if !viewer.Open {
		return viewer.Person + "\n" + viewer.Session, nil
	}
	if viewer.Session == "" {
		return "", nil
	}
	own := contracts.DispatchWorkflowActor{Kind: "session", ID: viewer.Session}
	judge, err := judgeAgents(context.WithValue(ctx, sharedAnswerKey{}, true), s.Deps.Store.Pool, viewer, []contracts.DispatchWorkflowActor{own})
	if err != nil || !judge.hides(own) && !judge.untitled(own) {
		return "", err
	}
	return viewer.Session, nil
}

func (s *Server) CommentListAnswer(ctx context.Context, who model.Actor, owner Owner, filter, name string, trees bool, basis CommentListBasis) (*commentList, error) {
	reader, err := s.commentListReader(ctx)
	if err != nil {
		return nil, err
	}
	if reader == "" {
		ctx = context.WithValue(ctx, sharedAnswerKey{}, true)
	}
	key := CommentListKey{owner: name, document: owner.ArtifactID != nil, filter: filter, trees: trees, sight: basis.Sight, reader: reader}
	var answer *commentList
	if kept := s.CommentLists.get(key); kept != nil && kept.createdAt.Equal(basis.CreatedAt) &&
		kept.Storage == basis.Storage && kept.Epoch == basis.Epoch {
		answer, err = s.updateCommentList(ctx, who, kept, owner, filter, trees)
	} else {
		answer, err = s.buildCommentList(ctx, who, owner, filter, trees, basis)
	}
	if err != nil {
		return nil, err
	}
	if basis.Keeps() && !answer.unstored {
		s.CommentLists.put(key, answer)
	}
	return answer, nil
}

func (s *Server) buildCommentList(ctx context.Context, who model.Actor, owner Owner, filter string, trees bool, basis CommentListBasis) (*commentList, error) {
	comments, err := readOwnerComments(ctx, s.Deps.Store.Pool, owner, filter)
	if err != nil {
		return nil, err
	}
	comments, scopes, err := s.hydrateComments(ctx, s.Deps.Store.Pool, EveryReader, &who, comments)
	if err != nil {
		return nil, err
	}
	reader := s.ReadDisplayTrees(ctx, trees)
	reads := texttrees.ShapedComments(comments, reader)
	reader.Resolve()
	rows, err := newCommentListRows(ctx, s.Deps.Store.Pool, comments, reads, scopes, readerCredential(who))
	if err != nil {
		return nil, err
	}
	return newCommentList(basis.commentListStamp, basis.CreatedAt, rows, nil), nil
}

func (s *Server) updateCommentList(ctx context.Context, who model.Actor, kept *commentList, owner Owner, filter string, trees bool) (*commentList, error) {
	_, value, err := commentOwnerColumn(owner)
	if err != nil {
		return nil, err
	}
	query := issueCommentListUpdateQuery
	if owner.ArtifactID != nil {
		query = artifactCommentListUpdateQuery
	}
	tx, err := s.Deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if ctx, _, err = SnapshotViewerOf(ctx, tx); err != nil {
		return nil, err
	}
	var now commentListStamp
	var marked commentListMarkColumns
	if err := tx.QueryRow(ctx, query, value, kept.Watermark).Scan(
		&now.Watermark, &now.RaisedBy, &now.Epoch, &now.Storage, &marked.comments, &marked.seqs, &marked.xmins); err != nil {
		return nil, fmt.Errorf("read the comments marked past the kept list: %w", err)
	}
	now.settle()
	markedMarks := marked.marks()
	if !kept.continuedBy(now, markedMarks) {
		_ = tx.Rollback(ctx)
		return s.buildCommentList(ctx, who, owner, filter, trees, CommentListBasis{commentListStamp: now, CreatedAt: kept.createdAt})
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
	if err := HydrateCommentReplyBlocks(ctx, tx, EveryReader, replies...); err != nil {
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
	reader := s.ReadDisplayTrees(ctx, trees)
	reads := texttrees.ShapedComments(fresh, reader)
	blocks := make([]*displaymodel.ReplyBlockRead, len(asked))
	for index := range asked {
		blocks[index] = texttrees.NewReplyBlockRead(asked[index].ReplyBlock, reader)
	}
	reader.Resolve()
	freshRows, err := newCommentListRows(ctx, s.Deps.Store.Pool, fresh, reads, scopes, credential)
	if err != nil {
		return nil, err
	}
	encoded := make([][]byte, len(again))
	for index := range again {
		if encoded[index], err = json.Marshal(blocks[index]); err != nil {
			return nil, fmt.Errorf("encode the list answer: %w", err)
		}
	}
	if err := HideAgents(ctx, s.Deps.Store.Pool, encoded); err != nil {
		return nil, fmt.Errorf("encode the list answer: %w", err)
	}
	rebuilt := make(map[*commentListRow]*commentListRow, len(again))
	for index, row := range again {
		if block := encoded[index]; !bytes.Equal(row.encoded[row.blockAt:row.blockEnd], block) {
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
	case now.Epoch != l.Epoch || now.Storage != l.Storage || now.Watermark < l.Watermark:
		return false
	case now.Watermark == l.Watermark:
		return now.RaisedBy == l.RaisedBy
	}
	return slices.ContainsFunc(marked, func(mark commentListMark) bool {
		return mark.seq == now.Watermark && mark.xmin == now.RaisedBy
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

func newCommentListRows(ctx context.Context, q Queryer, comments []model.Comment, reads []displaymodel.ShapedComment, scopes map[string]commentScopes, credential string) ([]*commentListRow, error) {
	texts := make([][]byte, len(reads))
	for index := range reads {
		var err error
		if texts[index], err = json.Marshal(&reads[index]); err != nil {
			return nil, fmt.Errorf("encode the list answer: %w", err)
		}
	}
	if err := HideAgents(ctx, q, texts); err != nil {
		return nil, fmt.Errorf("encode the list answer: %w", err)
	}
	if _, err := hideNamedPosts(ctx, q, texts); err != nil {
		return nil, fmt.Errorf("encode the list answer: %w", err)
	}
	rows := make([]*commentListRow, len(reads))
	for index, encoded := range texts {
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

func (s *Server) writeCommentListAnswer(w http.ResponseWriter, key ListAnswerKey, answer *commentList, ownerHeld bool) {
	if key.gzip && answer.size >= CompressibleMinimum {
		s.writeKeptListAnswer(w, key, answer.gzipped(), true, ownerHeld)
		return
	}
	s.writeKeptListAnswer(w, key, answer.plain(), false, ownerHeld)
}
