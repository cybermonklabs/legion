package conversationkit

import (
	"bytes"

	"context"

	"encoding/json"
	"fmt"

	"net/http"

	"time"
	"unsafe"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const commentListPieceBytes = 256 << 10

const commentListRowBytes = 160

var commentListStampSQL = `coalesce(w.seq, 0), coalesce(w.xmin, '0'::xid),
	floor(extract(epoch from pg_postmaster_start_time()) * 1000000)::bigint, ` + commentListStorageSQL

var commentListStorageSQL = store.StorageIdentity{
	Tables: []string{
		"comments", "comment_mentions", "comment_deliveries", "comment_watermarks", "comment_list_marks",
		"asks", "artifacts", "graph_nodes",
	},
	Triggers: []store.StorageTrigger{
		{Table: "comments", Name: "comments_watermark"},
		{Table: "comment_mentions", Name: "comment_mentions_watermark"},
		{Table: "comment_deliveries", Name: "comment_deliveries_watermark"},
		{Table: "comment_watermarks", Name: "comment_watermarks_guard"},
		{Table: "comment_list_marks", Name: "comment_list_marks_guard"},
		{Table: "comments", Name: "comments_scope_marks"},
		{Table: "asks", Name: "asks_scope_marks"},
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

func (s *Server) CommentListAnswer(ctx context.Context, who model.Actor, owner core.Owner, filter, name string, trees bool, basis CommentListBasis) (*core.CommentList, error) {
	return s.keptCommentList(ctx, nil, who, owner, basis, commentListKey(owner, filter, name, trees, basis))
}

func commentListKey(owner core.Owner, filter, name string, trees bool, basis CommentListBasis) core.CommentListKey {
	return core.CommentListKey{Owner: name, Document: owner.ArtifactID != nil, Filter: filter, Trees: trees, Sight: basis.Sight, Schema: pmdoc.ServedSchema()}
}

// CommentItems are the comments of owner as items of GET /api/v2/comments, each as snapshot holds it, in which basis was read and the
// caller's sight of owner judged. They are nil where the server keeps a later list than snapshot knows, and, unless build is set,
// where it keeps none: the caller then reads the comments that it asks for alone.
func (s *Server) CommentItems(ctx context.Context, snapshot pgx.Tx, who model.Actor, owner core.Owner, filter string, trees bool, basis CommentListBasis, build bool) (*core.CommentList, error) {
	key := commentListKey(owner, filter, core.Deref(owner.IssueKey)+core.Deref(owner.ArtifactID), trees, basis)
	key.Items = true
	kept := s.CommentLists.Get(key)
	if !basis.comesFrom(kept) {
		if !build {
			return nil, nil
		}
	} else if kept.Watermark > basis.Watermark {
		return nil, nil
	}
	return s.keptCommentList(ctx, snapshot, who, owner, basis, key)
}

// comesFrom says that kept is a list of the same owner in the same database, so that the marks past its watermark bring it to b.
func (b CommentListBasis) comesFrom(kept *core.CommentList) bool {
	return kept != nil && kept.CreatedAt.Equal(b.CreatedAt) && kept.Storage == b.Storage && kept.Epoch == b.Epoch
}

// keptCommentList reads in snapshot, and where that is nil in one of its own.
func (s *Server) keptCommentList(ctx context.Context, snapshot pgx.Tx, who model.Actor, owner core.Owner, basis CommentListBasis, key core.CommentListKey) (*core.CommentList, error) {
	var answer *core.CommentList
	var err error
	if kept := s.CommentLists.Get(key); basis.comesFrom(kept) {
		answer, err = s.updateCommentList(ctx, snapshot, who, kept, owner, key)
	} else {
		answer, err = s.buildCommentList(ctx, snapshot, who, owner, key, basis)
	}
	if err != nil {
		return nil, err
	}
	if basis.Keeps() && !answer.Unstored {
		s.Hooks.AroundListKeep(basis.Begun, func() { s.CommentLists.Put(key, answer) })
	}
	return answer, nil
}

func resolveTrees(snapshot pgx.Tx, reader *texttrees.Reader) {
	if snapshot == nil {
		reader.Resolve()
		return
	}
	reader.ResolveInSnapshot(snapshot)
}

func (s *Server) buildCommentList(ctx context.Context, snapshot pgx.Tx, who model.Actor, owner core.Owner, key core.CommentListKey, basis CommentListBasis) (*core.CommentList, error) {
	q := core.Queryer(s.Deps.Store.Pool)
	if snapshot != nil {
		q = snapshot
	}
	listed, err := readListedComments(ctx, q, owner, key, nil)
	if err != nil {
		return nil, err
	}
	_, scopes, err := s.HydrateComments(ctx, q, core.EveryReader, &who, listed.comments)
	if err != nil {
		return nil, err
	}
	reader := s.ReadDisplayTrees(ctx, key.Trees)
	reads := texttrees.ShapedComments(listed.comments, reader)
	resolveTrees(snapshot, reader)
	rows, err := newCommentListRows(listed, reads, scopes, core.ReaderCredential(who))
	if err != nil {
		return nil, err
	}
	return newKeptCommentList(key, basis.CommentListStamp, basis.CreatedAt, rows, nil), nil
}

func (s *Server) updateCommentList(ctx context.Context, snapshot pgx.Tx, who model.Actor, kept *core.CommentList, owner core.Owner, key core.CommentListKey) (*core.CommentList, error) {
	_, value, err := commentOwnerColumn(owner)
	if err != nil {
		return nil, err
	}
	query := issueCommentListUpdateQuery
	if owner.ArtifactID != nil {
		query = artifactCommentListUpdateQuery
	}
	tx := snapshot
	if snapshot == nil {
		if tx, err = s.Deps.Store.Pool.Snapshot(ctx); err != nil {
			return nil, err
		}
		defer func() { _ = tx.Rollback(ctx) }()
	}
	var now core.CommentListStamp
	var marked commentListMarkColumns
	if err := tx.QueryRow(ctx, query, value, kept.Watermark).Scan(
		&now.Watermark, &now.RaisedBy, &now.Epoch, &now.Storage, &marked.comments, &marked.seqs, &marked.xmins); err != nil {
		return nil, fmt.Errorf("read the comments marked past the kept list: %w", err)
	}
	now.Settle()
	markedMarks := marked.marks()
	if !kept.ContinuedBy(now, markedMarks) {
		if snapshot == nil {
			_ = tx.Rollback(ctx)
		}
		return s.buildCommentList(ctx, snapshot, who, owner, key, CommentListBasis{CommentListStamp: now, CreatedAt: kept.CreatedAt})
	}
	credential := core.ReaderCredential(who)
	ids := make([]string, len(markedMarks))
	changed := make(map[string]bool, len(markedMarks))
	for index, mark := range markedMarks {
		ids[index] = uuid.UUID(mark.Comment).String()
		changed[ids[index]] = true
	}
	counted, err := countedSince(ctx, tx, kept.Rows)
	if err != nil {
		return nil, err
	}
	for _, row := range kept.Rows {
		if !changed[row.Id] && (counted[row.Id] || row.ReaderBound != nil && *row.ReaderBound != credential) {
			ids = append(ids, row.Id)
			changed[row.Id] = true
		}
	}
	var listed listedComments
	if len(ids) > 0 {
		if listed, err = readListedComments(ctx, tx, owner, key, ids); err != nil {
			return nil, fmt.Errorf("read the comments the kept list reads again: %w", err)
		}
	}
	fresh := listed.comments
	var again []*core.CommentListRow
	for _, row := range kept.Rows {
		if row.RepliesToBlock != "" && !changed[row.Id] {
			again = append(again, row)
		}
	}
	asked := make([]model.Comment, len(again))
	replies := make([]*model.Comment, 0, len(fresh)+len(again))
	for index := range fresh {
		replies = append(replies, &fresh[index])
	}
	for index, row := range again {
		asked[index] = model.Comment{ID: row.Id, RepliesToBlock: &row.RepliesToBlock}
		replies = append(replies, &asked[index])
	}
	if err := HydrateCommentReplyBlocks(ctx, tx, core.EveryReader, replies...); err != nil {
		return nil, err
	}
	var scopes map[string]commentScopes
	if len(fresh) > 0 {
		if scopes, err = HydrateCommentSides(ctx, tx, &who, fresh); err != nil {
			return nil, err
		}
	}
	if snapshot == nil {
		if err := tx.Commit(ctx); err != nil {
			return nil, err
		}
	}
	for index, row := range again {
		if asked[index].ReplyBlock != nil {
			asked[index].ReplyBlock.Scope = row.BlockScope
		}
	}
	projectStatusComments(ctx, fresh)
	reader := s.ReadDisplayTrees(ctx, key.Trees)
	reads := texttrees.ShapedComments(fresh, reader)
	blocks := make([]*displaymodel.ReplyBlockRead, len(asked))
	for index := range asked {
		blocks[index] = texttrees.NewReplyBlockRead(asked[index].ReplyBlock, reader)
	}
	resolveTrees(snapshot, reader)
	freshRows, err := newCommentListRows(listed, reads, scopes, credential)
	if err != nil {
		return nil, err
	}
	rebuilt := make(map[*core.CommentListRow]*core.CommentListRow, len(again))
	for index, row := range again {
		block, err := json.Marshal(blocks[index])
		if err != nil {
			return nil, fmt.Errorf("encode the list answer: %w", err)
		}
		if !bytes.Equal(row.Encoded[row.BlockAt:row.BlockEnd], block) {
			rebuilt[row] = row.WithBlock(block)
		}
	}
	rows := make([]*core.CommentListRow, 0, len(kept.Rows)+len(freshRows))
	next := 0
	for _, row := range kept.Rows {
		if changed[row.Id] {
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
	return newKeptCommentList(key, now, kept.CreatedAt, rows, kept.Pieces), nil
}

// countedSince are the comments of rows that an index has counted since their rows were made. The watermark does not tell of them: a
// first index marks no comment.
func countedSince(ctx context.Context, q core.Queryer, rows []*core.CommentListRow) (map[string]bool, error) {
	var uncounted []string
	for _, row := range rows {
		if row.Uncounted {
			uncounted = append(uncounted, row.Id)
		}
	}
	if len(uncounted) == 0 {
		return nil, nil
	}
	found, err := q.Query(ctx, `select comment_id::text from comment_block_state where comment_id = any($1::uuid[]) and revision > 0`, uncounted)
	if err != nil {
		return nil, fmt.Errorf("read which comments were indexed since the list was kept: %w", err)
	}
	counted := map[string]bool{}
	var id string
	if _, err := pgx.ForEachRow(found, []any{&id}, func() error { counted[id] = true; return nil }); err != nil {
		return nil, fmt.Errorf("read which comments were indexed since the list was kept: %w", err)
	}
	return counted, nil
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

func (c commentListMarkColumns) marks() []core.CommentListMark {
	marks := make([]core.CommentListMark, len(c.comments))
	for index := range marks {
		marks[index] = core.CommentListMark{Comment: c.comments[index], Seq: c.seqs[index], Xmin: c.xmins[index]}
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

func newCommentListRows(listed listedComments, reads []displaymodel.ShapedComment, scopes map[string]commentScopes, credential string) ([]*core.CommentListRow, error) {
	comments := listed.comments
	rows := make([]*core.CommentListRow, len(reads))
	for index := range reads {
		read := scopes[comments[index].ID]
		row := &core.CommentListRow{Id: comments[index].ID, CreatedAt: comments[index].CreatedAt, BlockScope: read.block}
		var end int
		var err error
		if listed.revisions != nil {
			end, err = encodeCommentItem(row, reads[index], listed.revisions[index])
		} else {
			end, err = encodeListedComment(row, &reads[index])
		}
		if err != nil {
			return nil, fmt.Errorf("encode the list answer: %w", err)
		}
		if read.readerBound {
			row.ReaderBound = &credential
		}
		if node := comments[index].RepliesToBlock; node != nil {
			at := bytes.LastIndex(row.Encoded[:end], replyBlockMember)
			if at < 0 {
				return nil, fmt.Errorf("encode the list answer: the row of comment %s holds its block in no %s member", row.Id, replyBlockMember)
			}
			row.RepliesToBlock, row.BlockAt, row.BlockEnd = *node, at+len(replyBlockMember), end
		}
		rows[index] = row
	}
	return rows, nil
}

// encodeListedComment encodes read as row's comment of the older lists, and gives the end of its reply_block, 0 where it cannot tell.
func encodeListedComment(row *core.CommentListRow, read *displaymodel.ShapedComment) (blockEnd int, err error) {
	if row.Encoded, err = json.Marshal(read); err != nil {
		return 0, err
	}
	blockEnd, _ = replyBlockEnd(row.Encoded, read.QuestionDocument)
	return blockEnd, nil
}

// encodeCommentItem encodes read, whose words are at revision, as row's item with its deliveries, and gives the end of its reply_block:
// the members that follow it are its mentions, its deliveries and its question_document.
func encodeCommentItem(row *core.CommentListRow, read displaymodel.ShapedComment, revision string) (blockEnd int, err error) {
	item := displaymodel.NewCommentItem(read, revision)
	item.Deliveries = displaymodel.DeliveriesOf(read.ID, read.Deliveries)
	if row.Encoded, err = json.Marshal(&item); err != nil {
		return 0, err
	}
	row.Uncounted = revision == "0"
	var ends bool
	if row.DeliveriesEnd, ends = replyBlockEnd(row.Encoded, item.QuestionDocument); !ends {
		return 0, fmt.Errorf("the item of comment %s does not end as its question_document tells", read.ID)
	}
	if row.DeliveriesAt, err = memberStart(row.Encoded[:row.DeliveriesEnd], `,"deliveries":`, item.Deliveries); err != nil {
		return 0, err
	}
	return memberStart(row.Encoded[:row.DeliveriesAt], `,"mentions":`, item.Mentions)
}

// memberStart is where the last member of encoded starts, which is name with value.
func memberStart(encoded []byte, name string, value any) (int, error) {
	held, err := json.Marshal(value)
	if err != nil {
		return 0, err
	}
	before, found := bytes.CutSuffix(encoded, append([]byte(name), held...))
	if !found {
		return 0, fmt.Errorf("an item does not hold its last member as %s", name)
	}
	return len(before), nil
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

func commentListOrder(a, b *core.CommentListRow) int {
	if order := a.CreatedAt.Compare(b.CreatedAt); order != 0 {
		return order
	}
	switch {
	case a.Id < b.Id:
		return -1
	case a.Id > b.Id:
		return 1
	}
	return 0
}

// newKeptCommentList is the list of rows under key. The pieces are parts of the answer that gives every row, which a list of items has
// not: each of its answers takes the rows of one page.
func newKeptCommentList(key core.CommentListKey, stamp core.CommentListStamp, createdAt time.Time, rows []*core.CommentListRow, kept []core.CommentListPiece) *core.CommentList {
	if key.Items {
		return &core.CommentList{CommentListStamp: stamp, CreatedAt: createdAt, Rows: rows, Charge: commentListRowsCharge(rows)}
	}
	return newCommentList(stamp, createdAt, rows, kept)
}

func commentListRowsCharge(rows []*core.CommentListRow) int64 {
	charge := int64(cap(rows)) * int64(unsafe.Sizeof((*core.CommentListRow)(nil)))
	for _, row := range rows {
		charge += commentListRowBytes + int64(cap(row.Encoded)+len(row.Id)+len(row.RepliesToBlock)+len(row.BlockScope.Document))
	}
	return charge
}

func newCommentList(stamp core.CommentListStamp, createdAt time.Time, rows []*core.CommentListRow, kept []core.CommentListPiece) *core.CommentList {
	reusable := make(map[*core.CommentListRow]*core.CommentListPiece, len(kept))
	for index := range kept {
		if kept[index].TextLen >= commentListPieceBytes {
			reusable[kept[index].Rows[0]] = &kept[index]
		}
	}
	startsReusable := func(start int) *core.CommentListPiece {
		piece := reusable[rows[start]]
		if piece == nil || piece.First != (start == 0) || len(rows)-start < len(piece.Rows) {
			return nil
		}
		for offset, row := range piece.Rows {
			if rows[start+offset] != row {
				return nil
			}
		}
		return piece
	}
	built := &core.CommentList{CommentListStamp: stamp, CreatedAt: createdAt, Rows: rows, Size: len("[]\n")}
	for start := 0; start < len(rows); {
		if piece := startsReusable(start); piece != nil {
			end := start + len(piece.Rows)
			taken := *piece
			taken.Rows = rows[start:end:end]
			built.Pieces = append(built.Pieces, taken)
			start = end
			continue
		}
		end, text := start+1, 1+len(rows[start].Encoded)
		for end < len(rows) && text < commentListPieceBytes && startsReusable(end) == nil {
			text += 1 + len(rows[end].Encoded)
			end++
		}
		built.Pieces = append(built.Pieces, compressCommentListPiece(rows[start:end], start == 0, text))
		start = end
	}
	built.Charge = commentListRowsCharge(rows) + int64(cap(built.Pieces))*int64(unsafe.Sizeof(core.CommentListPiece{}))
	for _, piece := range built.Pieces {
		built.Size += piece.TextLen
		built.Deflated += len(piece.Deflated)
		built.Charge += int64(cap(piece.Deflated))
	}
	if len(rows) > 0 {
		built.Size -= len("[")
	}
	return built
}

func compressCommentListPiece(rows []*core.CommentListRow, first bool, textLen int) core.CommentListPiece {
	var deflated bytes.Buffer
	deflated.Grow(textLen/8 + 64)
	writer := wirekit.AcquireDeflater(&deflated)
	defer wirekit.ReleaseDeflater(writer)
	core.WriteCommentListText(writer, rows, first)
	_ = writer.Flush()
	return core.CommentListPiece{Rows: rows, First: first, TextLen: textLen, Deflated: deflated.Bytes()}
}

func (s *Server) WriteCommentListAnswer(w http.ResponseWriter, key core.ListAnswerKey, answer *core.CommentList, ownerHeld bool) {
	if key.Gzip && answer.Size >= core.CompressibleMinimum {
		s.WriteKeptListAnswer(w, key, answer.Gzipped(), true, ownerHeld)
		return
	}
	s.WriteKeptListAnswer(w, key, answer.Plain(), false, ownerHeld)
}
