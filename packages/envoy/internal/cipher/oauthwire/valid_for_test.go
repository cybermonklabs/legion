package oauthwire_test

import (
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// TestValidForTellsItsAbsenceFromZero: an answer's valid_for is written exactly when the broker
// sets it. An answer that sets none leaves the member out, as an answer that is not active and
// every answer of a broker built before the member do; 0 and a positive count are written as the
// numbers they are. Each reads back as it was written, nil apart from 0, so a reader tells an
// answer that holds for no time from one that says nothing. An answer that is not active is
// written as RFC 7662's bare {"active":false}, with no valid_for beside it.
//
// Controls: ValidFor declared as a plain int64 with omitempty writes no member for 0, and the zero
// row fails; declared without omitempty, it writes null for none, and the none row and the bare
// inactive answer fail.
func TestValidForTellsItsAbsenceFromZero(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		validFor *int64
		// member is the member as the answer writes it, empty where it writes none.
		member string
	}{
		{"none", nil, ""},
		{"zero", new(int64(0)), `"valid_for":0`},
		{"five seconds", new(int64(5)), `"valid_for":5`},
	} {
		t.Run(row.name, func(t *testing.T) {
			written, err := json.Marshal(oauthwire.Introspection{Active: true, ExpiresAt: 1_800_000_000, ValidFor: row.validFor})
			if err != nil {
				t.Fatal(err)
			}
			if carries := strings.Contains(string(written), `"valid_for"`); carries != (row.member != "") || !strings.Contains(string(written), row.member) {
				t.Fatalf("the answer is written %s, want valid_for written as %q (empty for no member at all)", written, row.member)
			}
			var read oauthwire.Introspection
			if err := json.Unmarshal(written, &read); err != nil {
				t.Fatalf("the answer %s does not read back: %v", written, err)
			}
			if !reflect.DeepEqual(read.ValidFor, row.validFor) {
				t.Errorf("the answer %s reads back valid_for %s, want %s", written, describe(read.ValidFor), describe(row.validFor))
			}
		})
	}
	if written, err := json.Marshal(oauthwire.Introspection{}); err != nil || string(written) != `{"active":false}` {
		t.Errorf("an answer that is not active is written %s (%v), want {\"active\":false} and nothing else", written, err)
	}
}

// describe is a valid_for as a failure prints it: its count, or none.
func describe(validFor *int64) string {
	if validFor == nil {
		return "none"
	}
	return strconv.FormatInt(*validFor, 10)
}
