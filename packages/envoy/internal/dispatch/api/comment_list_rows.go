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

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const commentListCacheBytes = 64 << 20

const commentListPieceBytes = 256 << 10

const commentListRowBytes = 128

const commentListEntryBytes = 512

// IssueCommentListBodyTreeLimit matches the 200 entries that IssueHistory draws on one page.
const IssueCommentListBodyTreeLimit = 200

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
	bodyTreeAt     int
	blockAt        int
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
	Tables: []string{"comments", "comment_mentions", "comment_deliveries", "comment_watermarks", "comment_list_marks"},
	Triggers: []store.StorageTrigger{
		{Table: "comments", Name: "comments_watermark"},
		{Table: "comment_mentions", Name: "comment_mentions_watermark"},
		{Table: "comment_deliveries", Name: "comment_deliveries_watermark"},
		{Table: "comment_watermarks", Name: "comment_watermarks_guard"},
		{Table: "comment_list_marks", Name: "comment_list_marks_guard"},
	},
	Functions: []string{"comment_list_mark(text, uuid, uuid)"},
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

func (l *commentList) matchesBasis(basis commentListBasis) bool {
	return l != nil && l.createdAt.Equal(basis.createdAt) && l.storage == basis.storage && l.epoch == basis.epoch
}

func (s *server) commentListAnswer(ctx context.Context, owner owner, filter, name string, trees bool, basis commentListBasis) (*commentList, error) {
	key := commentListKey{owner: name, document: owner.ArtifactID != nil, filter: filter, trees: trees, sight: basis.sight}
	keptKey := key
	kept := s.commentLists.get(keptKey)
	if trees && !kept.matchesBasis(basis) {
		keptKey.trees = false
		kept = s.commentLists.get(keptKey)
	}
	var answer *commentList
	var err error
	if kept.matchesBasis(basis) {
		answer, err = s.updateCommentList(ctx, kept, owner, filter, trees, trees && !keptKey.trees)
	} else {
		answer, err = s.buildCommentList(ctx, owner, filter, trees, basis)
	}
	if err != nil {
		return nil, err
	}
	if basis.keeps() && !answer.unstored {
		s.commentLists.put(key, answer)
	}
	return answer, nil
}

func shapedWholeCommentList(comments []model.Comment, reader *displayTreeReader, issueList bool) []shapedComment {
	firstBodyTree := 0
	if issueList {
		firstBodyTree = max(0, len(comments)-IssueCommentListBodyTreeLimit)
	}
	return shapedCommentList(comments, reader, func(index int) bool { return index >= firstBodyTree })
}

func shapedCommentList(comments []model.Comment, reader *displayTreeReader, hasBodyTree func(int) bool) []shapedComment {
	if comments == nil {
		return nil
	}
	reads := make([]shapedComment, len(comments))
	for index, comment := range comments {
		read := &reads[index]
		read.Comment = comment
		read.ReplyBlock = newReplyBlockRead(comment.ReplyBlock, reader)
		if hasBodyTree(index) {
			reader.body(&read.BodyTree, comment.Body)
		}
	}
	return reads
}

func (s *server) buildCommentList(ctx context.Context, owner owner, filter string, trees bool, basis commentListBasis) (*commentList, error) {
	comments, err := s.loadOwnerComments(ctx, s.deps.Store.Pool, everyReader, owner, filter)
	if err != nil {
		return nil, err
	}
	reader := s.readDisplayTrees(ctx, trees)
	reads := shapedWholeCommentList(comments, reader, owner.IssueKey != nil)
	reader.resolve()
	rows, err := newCommentListRows(comments, reads, owner.IssueKey != nil)
	if err != nil {
		return nil, err
	}
	return newCommentList(basis.commentListStamp, basis.createdAt, rows, nil), nil
}

func (s *server) updateCommentList(ctx context.Context, kept *commentList, owner owner, filter string, trees, addTrees bool) (*commentList, error) {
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
	var marked commentListMarkColumns
	if err := tx.QueryRow(ctx, `
		select `+commentListStampSQL+`, `+commentListMarksSQL(column, "m.seq > $2")+`
		from (values (1)) as one(x) left join (select seq, xmin from comment_watermarks where `+column+` = $1) w on true
	`, value, kept.watermark).Scan(&now.watermark, &now.raisedBy, &now.epoch, &now.storage,
		&marked.comments, &marked.seqs, &marked.xmins); err != nil {
		return nil, fmt.Errorf("read the comments marked past the kept list: %w", err)
	}
	now.settle()
	markedMarks := marked.marks()
	if !kept.continuedBy(now, markedMarks) {
		_ = tx.Rollback(ctx)
		return s.buildCommentList(ctx, owner, filter, trees, commentListBasis{commentListStamp: now, createdAt: kept.createdAt})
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
	projectStatusComments(ctx, fresh)
	reader := s.readDisplayTrees(ctx, trees)
	outlineTrees := trees && owner.IssueKey != nil
	var newest map[string]bool
	if outlineTrees && len(kept.rows)+len(fresh) > IssueCommentListBodyTreeLimit {
		newest = newestCommentBodies(kept.rows, fresh, changed)
	}
	hasBodyTree := func(id string) bool { return newest == nil || newest[id] }
	reads := shapedCommentList(fresh, reader, func(index int) bool { return hasBodyTree(fresh[index].ID) })
	blocks := make([]*replyBlockRead, len(asked))
	for index := range asked {
		blocks[index] = newReplyBlockRead(asked[index].ReplyBlock, reader)
	}
	var bodyTrees []displaymodel.DisplayTree
	if addTrees || outlineTrees {
		bodyTrees = make([]displaymodel.DisplayTree, len(kept.rows))
		for index, row := range kept.rows {
			if changed[row.id] || row.bodyTreeAt != 0 || !hasBodyTree(row.id) {
				continue
			}
			var plain struct {
				Body string `json:"body"`
			}
			if err := json.Unmarshal(row.encoded, &plain); err != nil {
				return nil, fmt.Errorf("read the body of kept comment %s: %w", row.id, err)
			}
			reader.body(&bodyTrees[index], plain.Body)
		}
	}
	reader.resolve()
	freshRows, err := newCommentListRows(fresh, reads, owner.IssueKey != nil)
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
	for index, row := range kept.rows {
		if changed[row.id] {
			continue
		}
		if rewritten, read := rebuilt[row]; read {
			row = rewritten
		}
		if row.bodyTreeAt != 0 && !hasBodyTree(row.id) {
			row = row.withoutBodyTree()
		}
		if len(bodyTrees) != 0 && len(bodyTrees[index]) > 0 {
			row, err = row.withBodyTree(bodyTrees[index])
			if err != nil {
				return nil, err
			}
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

func newestCommentBodies(kept []*commentListRow, fresh []model.Comment, changed map[string]bool) map[string]bool {
	newest := make(map[string]bool, IssueCommentListBodyTreeLimit)
	previous, written := len(kept)-1, len(fresh)-1
	for len(newest) < IssueCommentListBodyTreeLimit {
		for previous >= 0 && changed[kept[previous].id] {
			previous--
		}
		if previous < 0 && written < 0 {
			break
		}
		if written < 0 || previous >= 0 && commentListOrder(kept[previous], &commentListRow{
			id: fresh[written].ID, createdAt: fresh[written].CreatedAt,
		}) > 0 {
			newest[kept[previous].id] = true
			previous--
		} else {
			newest[fresh[written].ID] = true
			written--
		}
	}
	return newest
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

var replyBlockMember = []byte(`"reply_block":`)

const bodyTreeMember = `"body_tree":`

func newCommentListRows(comments []model.Comment, reads []shapedComment, outline bool) ([]*commentListRow, error) {
	rows := make([]*commentListRow, len(reads))
	for index := range reads {
		encoded, err := json.Marshal(&reads[index])
		if err != nil {
			return nil, fmt.Errorf("encode the list answer: %w", err)
		}
		at := bytes.LastIndex(encoded, replyBlockMember)
		if at < 0 {
			return nil, fmt.Errorf("encode the list answer: the row of comment %s holds no %s member", comments[index].ID, replyBlockMember)
		}
		row := &commentListRow{
			id:             comments[index].ID,
			createdAt:      comments[index].CreatedAt,
			encoded:        encoded,
			repliesToBlock: deref(comments[index].RepliesToBlock),
			blockAt:        at + len(replyBlockMember),
		}
		if outline && len(reads[index].BodyTree) > 0 {
			tree, err := json.Marshal(reads[index].BodyTree)
			if err != nil {
				return nil, fmt.Errorf("encode the tree of comment %s: %w", row.id, err)
			}
			row.bodyTreeAt = at - len(bodyTreeMember) - len(tree) - 1
		}
		rows[index] = row
	}
	return rows, nil
}

func (r *commentListRow) withBlock(block []byte) *commentListRow {
	encoded := make([]byte, 0, r.blockAt+len(block)+1)
	encoded = append(encoded, r.encoded[:r.blockAt]...)
	encoded = append(encoded, block...)
	encoded = append(encoded, '}')
	rewritten := *r
	rewritten.encoded = encoded
	return &rewritten
}

func (r *commentListRow) withBodyTree(tree displaymodel.DisplayTree) (*commentListRow, error) {
	treeJSON, err := json.Marshal(tree)
	if err != nil {
		return nil, fmt.Errorf("encode the tree of kept comment %s: %w", r.id, err)
	}
	added := len(bodyTreeMember) + len(treeJSON) + 1
	at := r.blockAt - len(replyBlockMember)
	encoded := make([]byte, 0, len(r.encoded)+added)
	encoded = append(encoded, r.encoded[:at]...)
	encoded = append(encoded, bodyTreeMember...)
	encoded = append(encoded, treeJSON...)
	encoded = append(encoded, ',')
	encoded = append(encoded, r.encoded[at:]...)
	rewritten := *r
	rewritten.encoded = encoded
	rewritten.bodyTreeAt = at
	rewritten.blockAt += added
	return &rewritten, nil
}

func (r *commentListRow) withoutBodyTree() *commentListRow {
	replyAt := r.blockAt - len(replyBlockMember)
	encoded := make([]byte, 0, len(r.encoded)-(replyAt-r.bodyTreeAt))
	encoded = append(encoded, r.encoded[:r.bodyTreeAt]...)
	encoded = append(encoded, r.encoded[replyAt:]...)
	rewritten := *r
	rewritten.encoded = encoded
	rewritten.blockAt = r.bodyTreeAt + len(replyBlockMember)
	rewritten.bodyTreeAt = 0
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
		built.charge += commentListRowBytes + int64(cap(row.encoded)+len(row.id)+len(row.repliesToBlock))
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
