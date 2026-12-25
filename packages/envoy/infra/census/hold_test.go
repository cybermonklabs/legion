package census

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/infra/layoutstep"
	"github.com/sjawhar/envoy/natsholdwire"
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

func TestCensusRequiresSnapshotAcknowledgmentOnEachSafetyRead(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusOK, http.StatusNotFound} {
		for _, beforeJob := range []bool{true, false} {
			for _, acknowledgment := range []struct {
				name   string
				values []string
				reads  bool
			}{
				{"supported", []string{"1"}, true},
				{"missing", nil, false},
				{"empty", []string{""}, false},
				{"unsupported", []string{"2"}, false},
				{"repeated", []string{"1", "1"}, false},
				{"mixed repeated", []string{"1", "2"}, false},
				{"comma combined", []string{"1, 1"}, false},
			} {
				t.Run(fmt.Sprintf("%d/before=%v/%s", status, beforeJob, acknowledgment.name), func(t *testing.T) {
					t.Parallel()
					w := newStartWorld(t)
					_, key := holdKey(t)
					body := any(signedRelease(t, key, 7))
					if status == http.StatusNotFound {
						body = map[string]any{"error": "no_row", "message": "absent", "hold_read": false, "answer_id": "0123456789abcdef0123456789abcdef"}
					}
					reads := 0
					w.hook = func(out http.ResponseWriter, r *http.Request) bool {
						if r.URL.Path != "/v1/nats-hold" {
							return false
						}
						require.Equal(t, []string{"1"}, r.Header.Values(natsholdwire.SnapshotHeader))
						reads++
						values := []string{"1"}
						if beforeJob == (reads == 1) {
							values = acknowledgment.values
						}
						if values != nil {
							out.Header()[natsholdwire.SnapshotHeader] = values
						}
						response(out, status, body)
						return true
					}
					result := w.run(t)
					if acknowledgment.reads {
						require.NotNil(t, result.Reading)
						require.Equal(t, 2, reads)
						return
					}
					noReading(t, result, ReasonHoldUnreadable)
					require.Contains(t, result.NoReading.Message, "acknowledgment")
					wantReads := 2
					if beforeJob {
						wantReads = 1
					}
					require.Equal(t, wantReads, reads, "no unmarked retry or extra hold poll")
				})
			}
		}
	}
}
