package messagekit

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
)

func TestACommentListPageEncodesItsCutOfTheRows(t *testing.T) {
	t.Parallel()
	list := &CommentList{}
	var values []json.RawMessage
	for index := range 15 {
		encoded, err := json.Marshal(map[string]any{"index": index, "body": strings.Repeat("<quay> & \"berth\" ", 80+index)})
		if err != nil {
			t.Fatal(err)
		}
		list.Rows = append(list.Rows, &CommentListRow{Encoded: encoded})
		values = append(values, encoded)
	}
	for start := 0; start < len(list.Rows); start += 3 {
		rows := list.Rows[start : start+3]
		var compressed bytes.Buffer
		writer := wirekit.AcquireDeflater(&compressed)
		WriteCommentListText(writer, rows, start == 0)
		if err := writer.Flush(); err != nil {
			t.Fatal(err)
		}
		wirekit.ReleaseDeflater(writer)
		list.Pieces = append(list.Pieces, CommentListPiece{Rows: rows, First: start == 0, Deflated: compressed.Bytes()})
	}
	for _, limit := range []int{1, 3, 7, 15, 5000} {
		for _, offset := range []int{0, 1, 3, 4, 12, 14, 15, 20, int(^uint(0) >> 1)} {
			query := wirekit.PageQuery{Limit: limit, Offset: offset}
			from := min(offset, len(values))
			want := wirekit.NewPage(values[from:min(from+limit, len(values))], len(values), query)
			var expected bytes.Buffer
			if err := json.NewEncoder(&expected).Encode(want); err != nil {
				t.Fatal(err)
			}
			for _, compressed := range []bool{false, true} {
				what := fmt.Sprintf("limit=%d offset=%d compressed=%t", limit, offset, compressed)
				body, gzipped := list.Page(query).Encode(compressed)
				if gzipped != (compressed && expected.Len() >= wirekit.CompressibleMinimum) {
					t.Fatalf("%s: gzip=%t for %d bytes", what, gzipped, expected.Len())
				}
				if gzipped {
					if fitted := cap(bytes.Clone(body)); cap(body) > fitted {
						t.Errorf("%s: the page's %d bytes hold an array of %d, want at most %d", what, len(body), cap(body), fitted)
					}
					reader, err := gzip.NewReader(bytes.NewReader(body))
					if err != nil {
						t.Fatalf("%s: %v", what, err)
					}
					body, err = io.ReadAll(reader)
					if err != nil {
						t.Fatalf("%s: %v", what, err)
					}
					if err := reader.Close(); err != nil {
						t.Fatal(err)
					}
				}
				if !bytes.Equal(body, expected.Bytes()) {
					t.Fatalf("%s: the page differs from the encoded rows: %.200s, want %.200s", what, body, expected.Bytes())
				}
			}
		}
	}
}
