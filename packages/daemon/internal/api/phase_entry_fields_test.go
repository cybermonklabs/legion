package api

import (
	"encoding/json"
	"testing"
)

// phaseEntryField and givenEntryField are the names the two numbers carry on the wire. The tests
// of the strip read the keys by these names rather than repeating the strings, as the sibling
// contract's test reads `backwardMoves` by backwardMovesField.
const (
	phaseEntryField = "phaseEntry"
	givenEntryField = "givenEntry"
)

// phaseEntriesServed is, for every issue of a state body, whether it carries each of the two
// numbers and what each is. Presence is kept apart from value because what the route is held to
// here is whether the key is on the wire at all: an issue whose phase names no phase worker role
// carries neither key, and a zero would say the daemon holds an entry of 0 for it.
func phaseEntriesServed(t *testing.T, body []byte) map[string]struct {
	carried bool
	entry   int64
	given   int64
} {
	t.Helper()
	var state struct {
		Issues map[string]map[string]json.RawMessage `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	served := map[string]struct {
		carried bool
		entry   int64
		given   int64
	}{}
	for key, issue := range state.Issues {
		number := func(field string) int64 {
			raw, carried := issue[field]
			if !carried {
				return 0
			}
			var value int64
			if err := json.Unmarshal(raw, &value); err != nil {
				t.Fatalf("decode the %s of %s, %s: %v", field, key, raw, err)
			}
			return value
		}
		_, entryCarried := issue[phaseEntryField]
		_, givenCarried := issue[givenEntryField]
		served[key] = struct {
			carried bool
			entry   int64
			given   int64
		}{entryCarried || givenCarried, number(phaseEntryField), number(givenEntryField)}
	}
	return served
}
