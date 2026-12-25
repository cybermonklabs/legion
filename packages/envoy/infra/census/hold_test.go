package census

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/infra/layoutstep"
	"github.com/stretchr/testify/require"
)

func TestCensusReadsTheHoldAnswerInTheWireTypesFieldSet(t *testing.T) {
	t.Parallel()
	_, key := holdKey(t)
	encoded, err := json.Marshal(signedRelease(t, key, 7))
	require.NoError(t, err)
	for _, row := range []struct {
		name  string
		edit  func(map[string]json.RawMessage)
		reads bool
	}{
		{"the handler's encoding of natsholdwire.Read", func(map[string]json.RawMessage) {}, true},
		{"a handler-only rename of signed_at", func(answer map[string]json.RawMessage) {
			answer["signedAt"] = answer["signed_at"]
			delete(answer, "signed_at")
		}, false},
		{"a field only the handler adds", func(answer map[string]json.RawMessage) { answer["served_by"] = json.RawMessage(`"broker-1"`) }, false},
		{"no effective metadata", func(answer map[string]json.RawMessage) {
			delete(answer, "effective_phase")
			delete(answer, "effective_reason")
			delete(answer, "effective_at")
		}, true},
		{"part of the effective metadata", func(answer map[string]json.RawMessage) { delete(answer, "effective_reason") }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var answer map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(encoded, &answer))
			row.edit(answer)
			body, err := json.Marshal(answer)
			require.NoError(t, err)
			w := newStartWorld(t)
			w.fixture.SetHoldResponse(http.StatusOK, body)
			result := w.run(t)
			if row.reads {
				require.NotNil(t, result.Reading)
				return
			}
			noReading(t, result, ReasonHoldUnreadable)
			require.Equal(t, 1, w.fixture.Effects().HoldReads)
		})
	}
}

func TestCensusReadsTimestampsAsLayoutStepDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		updatedAt string
		reads     bool
	}{
		{"2026-12-23T10:00:00Z", true},
		{"2026-12-23T10:00:00.5Z", true},
		{"2026-12-23T10:00:00,5Z", false},
		{"2026-12-23T10:00:00.5000000000Z", false},
		{"2026-12-23T9:00:00Z", false},
		{"2026-12-23T10:00:00+00:00", false},
	} {
		t.Run(row.updatedAt, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, row.reads, layoutstep.UTCTimestamp(row.updatedAt), "layoutstep's validator, the census's counterpart, disagrees with the row")
			_, key := holdKey(t)
			read := signedRelease(t, key, 7)
			read.UpdatedAt, read.Effective.At = row.updatedAt, row.updatedAt
			w := newStartWorld(t)
			answerHold(t, w, read)
			result := w.run(t)
			if row.reads {
				require.NotNil(t, result.Reading)
				return
			}
			noReading(t, result, ReasonHoldUnreadable)
		})
	}
}
