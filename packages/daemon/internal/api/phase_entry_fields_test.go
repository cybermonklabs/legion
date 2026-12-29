package api

import (
	"encoding/json"
	"testing"
)

const (
	phaseEntryField = "phaseEntry"
	givenEntryField = "givenEntry"
)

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
