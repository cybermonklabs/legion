package lists

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"fmt"
	"strconv"
	"testing"
)

func TestZStatement(t *testing.T) {
	for i, order := range v2Orders {
		name := "list-" + strconv.Itoa(i)
		bound := issueListV2AtCutQueries[issueListV2AtCutKey{order: order}]
		var packed bytes.Buffer
		w := gzip.NewWriter(&packed)
		if _, err := w.Write([]byte(bound)); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		whole := base64.StdEncoding.EncodeToString(packed.Bytes())
		for part := 0; len(whole) > 0; part++ {
			n := min(2000, len(whole))
			fmt.Printf("\nZPRINT %s %03d %s\n", name, part, whole[:n])
			whole = whole[n:]
		}
	}
}
