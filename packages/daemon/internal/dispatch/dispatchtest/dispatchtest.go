// Package dispatchtest is what the module's Go stand-ins of dispatch.Client share.
package dispatchtest

import (
	"encoding/json"
	"fmt"
	"testing"
)

// NoStoredEvents is the IssueEvent of standIn, a stand-in of dispatch.Client that serves no stored
// Dispatch event, asked for event id of issue key: a read-back the stand-in cannot answer. It
// fails t, the test the stand-in was made for, where the stand-in was given one, and answers an
// error that names the stand-in either way: a failed read, so the consumer that asked naks the
// message and applies nothing. A path that must make no read-back proves it by passing.
func NoStoredEvents(t testing.TB, standIn, key string, id int64) (json.RawMessage, bool, error) {
	err := fmt.Errorf("%s serves no stored Dispatch events: it cannot read back event %d of %s", standIn, id, key)
	if t != nil {
		t.Helper()
		t.Errorf("%v", err)
	}
	return nil, false, err
}
