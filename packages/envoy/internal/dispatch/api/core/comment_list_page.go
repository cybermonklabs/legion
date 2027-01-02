package core

import (
	"bytes"
	"hash/crc32"
	"io"
	"strconv"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// CommentPageBounds is the page size served by the v2 comment lists.
var CommentPageBounds = routing.ListBounds{Default: routing.DefaultListLimit, Max: contracts.MaxCommentPageLimit}

// CommentListPage is a page of a list's finished rows.
type CommentListPage struct {
	list  *CommentList
	query PageQuery
}

// Page cuts query's page out of the list without encoding its rows again.
func (l *CommentList) Page(query PageQuery) CommentListPage {
	return CommentListPage{list: l, query: query}
}

// Encode writes a page's envelope around its rows, reusing whole compressed pieces where possible.
func (p CommentListPage) Encode(compress bool) ([]byte, bool) {
	from := min(p.query.Offset, len(p.list.Rows))
	to := from + min(p.query.Limit, len(p.list.Rows)-from)
	rows := p.list.Rows[from:to]
	head := []byte(`{"items":`)
	tail := []byte(`],"total":`)
	tail = strconv.AppendInt(tail, int64(len(p.list.Rows)), 10)
	tail = append(tail, `,"limit":`...)
	tail = strconv.AppendInt(tail, int64(p.query.Limit), 10)
	tail = append(tail, `,"offset":`...)
	tail = strconv.AppendInt(tail, int64(p.query.Offset), 10)
	tail = append(tail, '}', '\n')
	size := len(head) + len(tail) + max(1, len(rows))
	for _, row := range rows {
		size += len(row.Encoded)
	}
	var answer bytes.Buffer
	if !compress || size < wirekit.CompressibleMinimum {
		answer.Grow(size)
		answer.Write(head)
		WriteCommentListText(&answer, rows, true)
		answer.Write(tail)
		return answer.Bytes(), false
	}
	answer.Grow(size/8 + 64)
	answer.Write(wirekit.GzipHeader)
	checksum := crc32.NewIEEE()
	deflater := wirekit.AcquireDeflater(&answer)
	defer wirekit.ReleaseDeflater(deflater)
	plain := io.MultiWriter(deflater, checksum)
	_, _ = plain.Write(head)
	start := 0
	for _, piece := range p.list.Pieces {
		end := start + len(piece.Rows)
		first, last := max(start, from), min(end, to)
		if first < last {
			if first == start && last == end && piece.First == (start == from) {
				_ = deflater.Flush()
				answer.Write(piece.Deflated)
				WriteCommentListText(checksum, piece.Rows, piece.First)
				deflater.Reset(&answer)
			} else {
				WriteCommentListText(plain, p.list.Rows[first:last], first == from)
			}
		}
		start = end
		if start >= to {
			break
		}
	}
	_, _ = plain.Write(tail)
	_ = deflater.Close()
	answer.Write(wirekit.GzipTrailer(checksum.Sum32(), uint32(size)))
	return bytes.Clone(answer.Bytes()), true
}
