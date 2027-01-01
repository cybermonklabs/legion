package forms_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
)

func TestTheHandledCopyOfARecordComesBack(t *testing.T) {
	t.Parallel()
	stored := record(t, fullRecord)
	handled, err := forms.Handled(stored)
	require.NoError(t, err)
	require.Equal(t, &mailrules.Handled{LogID: "log-gone", LogSeq: 905, MessageID: "message"}, handled)
	require.NoError(t, forms.PutHandled(&stored, handled))
	require.JSONEq(t, fullRecord, recordText(t, stored))

	next := &mailrules.Handled{LogID: logA, LogSeq: 72, MessageID: "next"}
	require.NoError(t, forms.PutHandled(&stored, next))
	require.JSONEq(t, with(t, fullRecord, fields{"handled": `{"log_id":"log-a.1","log_seq":72,"message_id":"next","future":2}`}), recordText(t, stored))

	stored.LogID = "log-c"
	handled, err = forms.Handled(stored)
	require.NoError(t, err)
	require.Equal(t, next, handled, "the number counts under its own log, whatever log the record names later")

	require.NoError(t, forms.PutHandled(&stored, nil))
	require.JSONEq(t, with(t, fullRecord, fields{"log_id": `"log-c"`, "handled": ``}), recordText(t, stored))
	handled, err = forms.Handled(stored)
	require.NoError(t, err)
	require.Nil(t, handled)
}

func TestAHandledCopyWithoutALogOfItsOwnCountsUnderTheRecords(t *testing.T) {
	t.Parallel()
	handled, err := forms.Handled(record(t, with(t, fullRecord, fields{"handled": `{"log_seq":72,"message_id":"message"}`})))
	require.NoError(t, err)
	require.Equal(t, &mailrules.Handled{LogID: logA, LogSeq: 72, MessageID: "message"}, handled)
}

func TestADamagedHandledCopyLeavesTheRecordAlone(t *testing.T) {
	t.Parallel()
	good := &mailrules.Handled{LogID: logA, LogSeq: 72, MessageID: "message"}
	for name, text := range map[string]string{
		"no_object":           `"none"`,
		"no_number":           `{"log_id":"log-a.1","message_id":"message"}`,
		"a_number_too_high":   `{"log_id":"log-a.1","log_seq":9007199254740992,"message_id":"message"}`,
		"no_message":          `{"log_id":"log-a.1","log_seq":72}`,
		"the_same_word_twice": `{"log_id":"log-a.1","log_seq":72,"log_seq":73,"message_id":"message"}`,
	} {
		t.Run(name, func(t *testing.T) {
			damaged := record(t, fullRecord)
			damaged.Handled = json.RawMessage(text)
			_, err := forms.Handled(damaged)
			require.ErrorContains(t, err, "handled")
		})
	}
	unreadable := record(t, fullRecord)
	unreadable.Handled = json.RawMessage(`"none"`)
	before := unreadable
	require.ErrorContains(t, forms.PutHandled(&unreadable, good), "handled")
	require.Equal(t, before, unreadable)
	for name, handled := range map[string]mailrules.Handled{
		"no_log":     {LogSeq: 72, MessageID: "message"},
		"no_number":  {LogID: logA, MessageID: "message"},
		"no_message": {LogID: logA, LogSeq: 72},
	} {
		t.Run("written_with_"+name, func(t *testing.T) {
			stored := record(t, fullRecord)
			require.ErrorContains(t, forms.PutHandled(&stored, &handled), "handled")
			require.JSONEq(t, fullRecord, recordText(t, stored))
		})
	}
}
