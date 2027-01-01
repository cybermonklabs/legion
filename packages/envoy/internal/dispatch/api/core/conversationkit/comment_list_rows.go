package conversationkit

import (
	"bytes"
	"compress/flate"

	"context"

	"encoding/json"
	"fmt"

	"io"
	"net/http"

	"sync"
	"time"
	"unsafe"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

const commentListPieceBytes = 256 << 10

const commentListRowBytes = 128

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

func (s *Server) CommentListAnswer(ctx context.Context, who model.Actor, owner core.Owner, filter, name string, trees bool, basis CommentListBasis) (*core.CommentList, error) {
	key := core.CommentListKey{Owner: name, Document: owner.ArtifactID != nil, Filter: filter, Trees: trees, Sight: basis.Sight}
	var answer *core.CommentList
	var err error
	if kept := s.CommentLists.Get(key); kept != nil && kept.CreatedAt.Equal(basis.CreatedAt) &&
		kept.Storage == basis.Storage && kept.Epoch == basis.Epoch {
		answer, err = s.updateCommentList(ctx, who, kept, owner, filter, trees)
	} else {
		answer, err = s.buildCommentList(ctx, who, owner, filter, trees, basis)
	}
	if err != nil {
		return nil, err
	}
	if basis.Keeps() && !answer.Unstored {
		s.CommentLists.KeepFrom(key, answer, basis.generation)
	}
	return answer, nil
}

func (s *Server) buildCommentList(ctx context.Context, who model.Actor, owner core.Owner, filter string, trees bool, basis CommentListBasis) (*core.CommentList, error) {
	comments, err := readOwnerComments(ctx, s.Deps.Store.Pool, owner, filter)
	if err != nil {
		return nil, err
	}
	comments, scopes, err := s.hydrateComments(ctx, s.Deps.Store.Pool, core.EveryReader, &who, comments)
	if err != nil {
		return nil, err
	}
	reader := s.ReadDisplayTrees(ctx, trees)
	reads := texttrees.ShapedComments(comments, reader)
	reader.Resolve()
	rows, err := newCommentListRows(comments, reads, scopes, core.ReaderCredential(who))
	if err != nil {
		return nil, err
	}
	return newCommentList(basis.CommentListStamp, basis.CreatedAt, rows, nil), nil
}

func (s *Server) updateCommentList(ctx context.Context, who model.Actor, kept *core.CommentList, owner core.Owner, filter string, trees bool) (*core.CommentList, error) {
	_, value, err := commentOwnerColumn(owner)
	if err != nil {
		return nil, err
	}
	query := issueCommentListUpdateQuery
	if owner.ArtifactID != nil {
		query = artifactCommentListUpdateQuery
	}
	tx, err := s.Deps.Store.Pool.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var now core.CommentListStamp
	var marked commentListMarkColumns
	if err := tx.QueryRow(ctx, query, value, kept.Watermark).Scan(
		&now.Watermark, &now.RaisedBy, &now.Epoch, &now.Storage, &marked.comments, &marked.seqs, &marked.xmins); err != nil {
		return nil, fmt.Errorf("read the comments marked past the kept list: %w", err)
	}
	now.Settle()
	markedMarks := marked.marks()
	if !kept.ContinuedBy(now, markedMarks) {
		_ = tx.Rollback(ctx)
		return s.buildCommentList(ctx, who, owner, filter, trees, CommentListBasis{CommentListStamp: now, CreatedAt: kept.CreatedAt})
	}
	credential := core.ReaderCredential(who)
	ids := make([]string, len(markedMarks))
	changed := make(map[string]bool, len(markedMarks))
	for index, mark := range markedMarks {
		ids[index] = uuid.UUID(mark.Comment).String()
		changed[ids[index]] = true
	}
	for _, row := range kept.Rows {
		if !changed[row.Id] && row.ReaderBound != nil && *row.ReaderBound != credential {
			ids = append(ids, row.Id)
			changed[row.Id] = true
		}
	}
	var fresh []model.Comment
	if len(ids) > 0 {
		if fresh, err = readOwnerCommentsAmong(ctx, tx, owner, filter, ids); err != nil {
			return nil, fmt.Errorf("read the comments the kept list reads again: %w", err)
		}
	}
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
	var scopes map[string]CommentScopes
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
			asked[index].ReplyBlock.Scope = row.BlockScope
		}
	}
	ProjectStatusComments(ctx, fresh)
	reader := s.ReadDisplayTrees(ctx, trees)
	reads := texttrees.ShapedComments(fresh, reader)
	blocks := make([]*displaymodel.ReplyBlockRead, len(asked))
	for index := range asked {
		blocks[index] = texttrees.NewReplyBlockRead(asked[index].ReplyBlock, reader)
	}
	reader.Resolve()
	freshRows, err := newCommentListRows(fresh, reads, scopes, credential)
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
	return newCommentList(now, kept.CreatedAt, rows, kept.Pieces), nil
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

func newCommentListRows(comments []model.Comment, reads []displaymodel.ShapedComment, scopes map[string]CommentScopes, credential string) ([]*core.CommentListRow, error) {
	rows := make([]*core.CommentListRow, len(reads))
	for index := range reads {
		encoded, err := json.Marshal(&reads[index])
		if err != nil {
			return nil, fmt.Errorf("encode the list answer: %w", err)
		}
		read := scopes[comments[index].ID]
		row := &core.CommentListRow{Id: comments[index].ID, CreatedAt: comments[index].CreatedAt, Encoded: encoded, BlockScope: read.Block}
		if read.readerBound {
			row.ReaderBound = &credential
		}
		if node := comments[index].RepliesToBlock; node != nil {
			at := bytes.LastIndex(encoded, replyBlockMember)
			end, ok := replyBlockEnd(encoded, reads[index].QuestionDocument)
			if at < 0 || !ok || end < at+len(replyBlockMember) {
				return nil, fmt.Errorf("encode the list answer: the row of comment %s holds its block in no %s member", row.Id, replyBlockMember)
			}
			row.RepliesToBlock, row.BlockAt, row.BlockEnd = *node, at+len(replyBlockMember), end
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
	built.Charge = int64(cap(rows))*int64(unsafe.Sizeof((*core.CommentListRow)(nil))) +
		int64(cap(built.Pieces))*int64(unsafe.Sizeof(core.CommentListPiece{}))
	for _, piece := range built.Pieces {
		built.Size += piece.TextLen
		built.Deflated += len(piece.Deflated)
		built.Charge += int64(cap(piece.Deflated))
	}
	for _, row := range rows {
		built.Charge += commentListRowBytes + int64(cap(row.Encoded)+len(row.Id)+len(row.RepliesToBlock)+len(row.BlockScope.Document))
	}
	if len(rows) > 0 {
		built.Size -= len("[")
	}
	return built
}

var deflaters = sync.Pool{New: func() any {
	writer, _ := flate.NewWriter(io.Discard, core.AnswerCompressionLevel)
	return writer
}}

func compressCommentListPiece(rows []*core.CommentListRow, first bool, textLen int) core.CommentListPiece {
	var deflated bytes.Buffer
	deflated.Grow(textLen/8 + 64)
	writer := deflaters.Get().(*flate.Writer)
	defer deflaters.Put(writer)
	writer.Reset(&deflated)
	core.WriteCommentListText(writer, rows, first)
	_ = writer.Flush()
	writer.Reset(io.Discard)
	return core.CommentListPiece{Rows: rows, First: first, TextLen: textLen, Deflated: deflated.Bytes()}
}

func (s *Server) WriteCommentListAnswer(w http.ResponseWriter, key core.ListAnswerKey, answer *core.CommentList, ownerHeld bool) {
	if key.Gzip && answer.Size >= core.CompressibleMinimum {
		s.WriteKeptListAnswer(w, key, answer.Gzipped(), true, ownerHeld)
		return
	}
	s.WriteKeptListAnswer(w, key, answer.Plain(), false, ownerHeld)
}
