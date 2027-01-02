package core

import (
	"bytes"
	"compress/flate"
	"container/list"

	"crypto/rand"

	"hash/crc32"
	"io"

	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const commentListEntryBytes = 512

type CommentListKey struct {
	Owner    string       `json:"-" dispatch:"private"`
	Document bool         `json:"-" dispatch:"private"`
	Filter   string       `json:"-" dispatch:"private"`
	Trees    bool         `json:"-" dispatch:"private"`
	Sight    string       `json:"-" dispatch:"private"`
	Schema   pmdoc.Schema `json:"-" dispatch:"private"`
	// Items is whether each row is an item of GET /api/v2/comments (displaymodel.CommentItem).
	Items bool `json:"-" dispatch:"private"`
}

type CommentListRow struct {
	Id             string          `json:"-" dispatch:"private"`
	CreatedAt      time.Time       `json:"-" dispatch:"private"`
	Encoded        []byte          `json:"-" dispatch:"private"`
	RepliesToBlock string          `json:"-" dispatch:"private"`
	BlockAt        int             `json:"-" dispatch:"private"`
	BlockEnd       int             `json:"-" dispatch:"private"`
	BlockScope     model.TextScope `json:"-" dispatch:"private"`
	ReaderBound    *string         `json:"-" dispatch:"private"`
	// DeliveriesAt and DeliveriesEnd are where an item holds its deliveries, the comma before them included.
	DeliveriesAt  int `json:"-" dispatch:"private"`
	DeliveriesEnd int `json:"-" dispatch:"private"`
	// Uncounted is whether no index had counted the words of an item's comment. Its first index marks no list.
	Uncounted bool `json:"-" dispatch:"private"`
}

type CommentListPiece struct {
	Rows     []*CommentListRow `json:"-" dispatch:"private"`
	First    bool              `json:"-" dispatch:"private"`
	TextLen  int               `json:"-" dispatch:"private"`
	Deflated []byte            `json:"-" dispatch:"private"`
}

type CommentListStamp struct {
	Watermark int64  `json:"-" dispatch:"private"`
	RaisedBy  uint32 `json:"-" dispatch:"private"`
	Epoch     int64  `json:"-" dispatch:"private"`
	Storage   string `json:"-" dispatch:"private"`
	Unstored  bool   `json:"-" dispatch:"private"`
}

func (s *CommentListStamp) Settle() {
	if s.Storage == "" {
		s.Storage, s.Unstored = "missing "+rand.Text(), true
	}
}

type CommentListMark struct {
	Comment [16]byte `json:"-" dispatch:"private"`
	Seq     int64    `json:"-" dispatch:"private"`
	Xmin    uint32   `json:"-" dispatch:"private"`
}

type CommentList struct {
	CommentListStamp `dispatch:"private"`
	CreatedAt        time.Time          `json:"-" dispatch:"private"`
	Rows             []*CommentListRow  `json:"-" dispatch:"private"`
	Pieces           []CommentListPiece `json:"-" dispatch:"private"`
	Size             int                `json:"-" dispatch:"private"`
	Deflated         int                `json:"-" dispatch:"private"`
	Charge           int64              `json:"-" dispatch:"private"`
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
	list *CommentList
	size int64
}

func commentListEntrySize(key CommentListKey, kept *CommentList) int64 {
	return kept.Charge + int64(len(key.Owner)+len(key.Filter)+len(key.Sight)) + commentListEntryBytes
}

func (c *CommentListCache) Get(key CommentListKey) *CommentList {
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

func (c *CommentListCache) Put(key CommentListKey, kept *CommentList) {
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
		key.Owner, key.Filter = strings.Clone(key.Owner), strings.Clone(key.Filter)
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

func (l *CommentList) ContinuedBy(now CommentListStamp, marked []CommentListMark) bool {
	switch {
	case now.Epoch != l.Epoch || now.Storage != l.Storage || now.Watermark < l.Watermark:
		return false
	case now.Watermark == l.Watermark:
		return now.RaisedBy == l.RaisedBy
	}
	return slices.ContainsFunc(marked, func(mark CommentListMark) bool {
		return mark.Seq == now.Watermark && mark.Xmin == now.RaisedBy
	})
}

func (r *CommentListRow) WithBlock(block []byte) *CommentListRow {
	encoded := make([]byte, 0, len(r.Encoded)-(r.BlockEnd-r.BlockAt)+len(block))
	encoded = append(encoded, r.Encoded[:r.BlockAt]...)
	encoded = append(encoded, block...)
	encoded = append(encoded, r.Encoded[r.BlockEnd:]...)
	rewritten := *r
	rewritten.Encoded, rewritten.BlockEnd = encoded, r.BlockAt+len(block)
	if moved := len(encoded) - len(r.Encoded); r.DeliveriesEnd > 0 {
		rewritten.DeliveriesAt, rewritten.DeliveriesEnd = r.DeliveriesAt+moved, r.DeliveriesEnd+moved
	}
	return &rewritten
}

// AppendItem appends the row as an item of GET /api/v2/comments, with its deliveries where they are asked for.
func (r *CommentListRow) AppendItem(to []byte, deliveries bool) []byte {
	if deliveries {
		return append(to, r.Encoded...)
	}
	return append(append(to, r.Encoded[:r.DeliveriesAt]...), r.Encoded[r.DeliveriesEnd:]...)
}

// Among are the list's rows of ids, in the order of ids and without those that the list does not hold.
func (l *CommentList) Among(ids []string) []*CommentListRow {
	places := make(map[string]int, len(ids))
	for place, id := range ids {
		places[id] = place
	}
	found := make([]*CommentListRow, len(ids))
	for _, row := range l.Rows {
		if place, asked := places[row.Id]; asked {
			found[place] = row
		}
	}
	return slices.DeleteFunc(found, func(row *CommentListRow) bool { return row == nil })
}

func WriteCommentListText(w io.Writer, rows []*CommentListRow, first bool) {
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
		_, _ = w.Write(row.Encoded)
	}
}

var commentListClose = func() []byte {
	var closed bytes.Buffer
	writer, _ := flate.NewWriter(&closed, AnswerCompressionLevel)
	_, _ = writer.Write([]byte("]\n"))
	_ = writer.Close()
	return closed.Bytes()
}()

func (l *CommentList) Plain() []byte {
	if len(l.Rows) == 0 {
		return []byte("[]\n")
	}
	var answer bytes.Buffer
	answer.Grow(l.Size)
	for _, piece := range l.Pieces {
		WriteCommentListText(&answer, piece.Rows, piece.First)
	}
	answer.WriteString("]\n")
	return answer.Bytes()
}

func (l *CommentList) Gzipped() []byte {
	answer := bytes.NewBuffer(make([]byte, 0, len(wirekit.GzipHeader)+l.Deflated+len(commentListClose)+8))
	answer.Write(wirekit.GzipHeader)
	checksum := crc32.NewIEEE()
	for _, piece := range l.Pieces {
		answer.Write(piece.Deflated)
		WriteCommentListText(checksum, piece.Rows, piece.First)
	}
	answer.Write(commentListClose)
	_, _ = checksum.Write([]byte("]\n"))
	answer.Write(wirekit.GzipTrailer(checksum.Sum32(), uint32(l.Size)))
	return answer.Bytes()
}
