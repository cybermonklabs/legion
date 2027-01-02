package activity

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// TestAnOpenRowsEnumsNameEveryGroupAndToneTheReaderWrites holds the enum tags of OpenRow, which
// the OpenAPI document and the web app's types read, to the constants the reader writes: a group
// or tone that one names and the other does not reaches the page as a value its types exclude.
func TestAnOpenRowsEnumsNameEveryGroupAndToneTheReaderWrites(t *testing.T) {
	t.Parallel()
	row := reflect.TypeFor[OpenRow]()
	for _, c := range []struct {
		field string
		want  []string
	}{
		{"Group", Groups},
		{"Tone", []string{TonePlain, ToneWork, ToneStill, ToneBad}},
	} {
		field, _ := row.FieldByName(c.field)
		if got := strings.Split(field.Tag.Get("enum"), ","); !slices.Equal(got, c.want) {
			t.Errorf("OpenRow.%s names the enum %q, and the reader writes %q", c.field, got, c.want)
		}
	}
}
