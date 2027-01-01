package core

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"container/list"

	"crypto/rand"
	"encoding/binary"

	"hash/crc32"
	"io"

	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const commentListEntryBytes = 512

type CommentListKey struct {
	Owner    string `json:"-" dispatch:"private"`
	Document bool   `json:"-" dispatch:"private"`
	Filter   string `json:"-" dispatch:"private"`
	Trees    bool   `json:"-" dispatch:"private"`
	Sight    string `json:"-" dispatch:"private"`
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

	Mu      sync.Mutex                       `json:"-" dispatch:"private"`
	Held    int64                            `json:"-" dispatch:"private"`
	Items   map[CommentListKey]*list.Element `json:"-" dispatch:"private"`
	Order   *list.List                       `json:"-" dispatch:"private"`
	evicted int
	// generation counts the calls of Forget. A read takes it before its basis (CommentListBasis)
	// and keeps its list only while it is the same (KeepFrom).
	generation uint64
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
	c.Mu.Lock()
	defer c.Mu.Unlock()
	element, held := c.Items[key]
	if !held {
		return nil
	}
	c.Order.MoveToFront(element)
	return element.Value.(*commentListEntry).list
}

func (c *CommentListCache) put(key CommentListKey, kept *CommentList) {
	if c == nil {
		return
	}
	c.Mu.Lock()
	defer c.Mu.Unlock()
	c.putLocked(key, kept)
}

// KeepFrom keeps the list a read built unless Forget ran after the read took generation
// (GenerationNow): after a test restore, the same basis can come again with other rows behind it.
func (c *CommentListCache) KeepFrom(key CommentListKey, kept *CommentList, generation uint64) {
	if c == nil {
		return
	}
	c.Mu.Lock()
	defer c.Mu.Unlock()
	if generation == c.generation {
		c.putLocked(key, kept)
	}
}

func (c *CommentListCache) GenerationNow() uint64 {
	if c == nil {
		return 0
	}
	c.Mu.Lock()
	defer c.Mu.Unlock()
	return c.generation
}

// Forget drops every kept list, and the lists of the reads begun before it (KeepFrom).
func (c *CommentListCache) Forget() {
	if c == nil {
		return
	}
	c.Mu.Lock()
	defer c.Mu.Unlock()
	c.generation++
	c.Items = map[CommentListKey]*list.Element{}
	c.Order = list.New()
	c.Held, c.evicted = 0, 0
}

func (c *CommentListCache) putLocked(key CommentListKey, kept *CommentList) {
	size := commentListEntrySize(key, kept)
	element, held := c.Items[key]
	switch {
	case size > c.Limit && held:
		c.drop(element)
	case size > c.Limit:
	case held:
		entry := element.Value.(*commentListEntry)
		c.Held += size - entry.size
		entry.list, entry.size = kept, size
		c.Order.MoveToFront(element)
	default:
		key.Owner, key.Filter = strings.Clone(key.Owner), strings.Clone(key.Filter)
		c.Items[key] = c.Order.PushFront(&commentListEntry{key: key, list: kept, size: size})
		c.Held += size
	}
	for c.Held > c.Limit {
		c.drop(c.Order.Back())
	}
	if c.evicted > 0 && 2*c.evicted >= len(c.Items) {
		c.renewItems()
	}
}

func (c *CommentListCache) drop(element *list.Element) {
	entry := c.Order.Remove(element).(*commentListEntry)
	delete(c.Items, entry.key)
	c.Held -= entry.size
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
	c.Mu.Lock()
	defer c.Mu.Unlock()
	return c.Held >= c.Limit/4*3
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
	return &rewritten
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

var gzipHeader = func() []byte {
	var member bytes.Buffer
	writer, _ := gzip.NewWriterLevel(&member, AnswerCompressionLevel)
	_ = writer.Close()
	return member.Bytes()[:10]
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
	answer := bytes.NewBuffer(make([]byte, 0, len(gzipHeader)+l.Deflated+len(commentListClose)+8))
	answer.Write(gzipHeader)
	checksum := crc32.NewIEEE()
	for _, piece := range l.Pieces {
		answer.Write(piece.Deflated)
		WriteCommentListText(checksum, piece.Rows, piece.First)
	}
	answer.Write(commentListClose)
	_, _ = checksum.Write([]byte("]\n"))
	trailer := binary.LittleEndian.AppendUint32(nil, checksum.Sum32())
	answer.Write(binary.LittleEndian.AppendUint32(trailer, uint32(l.Size)))
	return answer.Bytes()
}
