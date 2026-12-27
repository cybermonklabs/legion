package intake

import (
	"encoding/json"
	"testing"
	"time"
)

const cancellationChild = "TEST-11"
const cancellationProject = "TEST"
const cancellationSequence = 17

var cancellationCloseCases = []struct {
	name       string
	close      json.RawMessage
	standalone bool
	fold       bool
	invalid    bool
}{
	{
		name: "standalone_uuid_and_reason",
		close: json.RawMessage(`{
			"disposition":"cancelled",
			"request_id":"11608042-ed78-4d1c-80ac-29396d6e843d",
			"reason":"The child will not deliver this work.",
			"actor":{"kind":"session","id":"ses-managing-parent"}
		}`),
		standalone: true,
	},
	{
		name: "fold_with_target_and_reason",
		close: json.RawMessage(`{
			"disposition":"cancelled",
			"request_id":null,
			"folded_into":"TEST-12",
			"reason":"The receiving issue takes this work.",
			"actor":{"kind":"session","id":"ses-managing-parent"}
		}`),
		fold: true,
	},
	{
		name: "fold_with_target_and_reason_redacted",
		close: json.RawMessage(`{
			"disposition":"cancelled",
			"request_id":null,
			"actor":{"kind":"session","id":"ses-managing-parent"}
		}`),
		fold: true,
	},
	{
		name: "uuid_and_reason_with_fold_target",
		close: json.RawMessage(`{
			"disposition":"cancelled",
			"request_id":"11608042-ed78-4d1c-80ac-29396d6e843d",
			"folded_into":"TEST-12",
			"reason":"The child will not deliver this work.",
			"actor":{"kind":"session","id":"ses-managing-parent"}
		}`),
		invalid: true,
	},
	{
		name: "null_id_and_reason_without_fold_target",
		close: json.RawMessage(`{
			"disposition":"cancelled",
			"request_id":null,
			"reason":"The child will not deliver this work.",
			"actor":{"kind":"session","id":"ses-managing-parent"}
		}`),
		invalid: true,
	},
	{
		name: "malformed_request_id",
		close: json.RawMessage(`{
			"disposition":"cancelled",
			"request_id":"not-a-uuid",
			"reason":"The child will not deliver this work.",
			"actor":{"kind":"session","id":"ses-managing-parent"}
		}`),
		invalid: true,
	},
	{
		name: "missing_request_id",
		close: json.RawMessage(`{
			"disposition":"cancelled",
			"reason":"The child will not deliver this work.",
			"actor":{"kind":"session","id":"ses-managing-parent"}
		}`),
		invalid: true,
	},
	{
		name: "non_session_actor",
		close: json.RawMessage(`{
			"disposition":"cancelled",
			"request_id":"11608042-ed78-4d1c-80ac-29396d6e843d",
			"reason":"The child will not deliver this work.",
			"actor":{"kind":"user","id":"alice"}
		}`),
		invalid: true,
	},
	{
		name: "ordinary_close",
		close: json.RawMessage(`{
			"disposition":"ordinary",
			"request_id":null,
			"actor":{"kind":"user","id":"alice"}
		}`),
	},
	{
		name: "verified_close",
		close: json.RawMessage(`{
			"disposition":"verified",
			"request_id":"11608042-ed78-4d1c-80ac-29396d6e843d",
			"actor":{"kind":"session","id":"ses-managing-parent"}
		}`),
	},
	{name: "older_close_without_mark"},
}

func TestStandaloneAndFoldCancellationSequencesOnLiveAndRecoveredEvents(t *testing.T) {
	t.Parallel()
	var refused, cancelled, zero int
	for _, tc := range cancellationCloseCases {
		switch {
		case tc.invalid:
			refused++
		case tc.standalone || tc.fold:
			cancelled++
		default:
			zero++
		}
	}
	t.Logf("CAPACITY_NOTICE_SUBJECT claim=decoder-refused-cases size=%d", refused)
	t.Logf("CAPACITY_NOTICE_SUBJECT claim=decoder-zero-sequence-cases size=%d control_cases=%d", zero, cancelled)
	if refused == 0 || zero == 0 || cancelled == 0 {
		t.Fatalf("CAPACITY_NOTICE_INCOMPLETE empty-subject claim=decoder-cases refused=%d zero=%d cancelled=%d", refused, zero, cancelled)
	}
	for _, tc := range cancellationCloseCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payload := map[string]any{
				"key": cancellationChild, "status": "done", "parent": "TEST-10",
				"changed": []string{"status"},
			}
			actor := json.RawMessage(`{"kind":"session","id":"ses-managing-parent"}`)
			if len(tc.close) != 0 {
				var mark struct {
					Actor json.RawMessage `json:"actor"`
				}
				if err := json.Unmarshal(tc.close, &mark); err != nil || len(mark.Actor) == 0 {
					t.Fatalf("decode the fixture's actor: %v", err)
				}
				actor = mark.Actor
				payload["close"] = tc.close
			}
			event, err := json.Marshal(map[string]any{
				"id": 41, "issue_key": cancellationChild, "seq": cancellationSequence,
				"type": "issue.closed", "actor": actor, "notify": false, "created_at": time.Now().UTC(),
				"payload": payload,
			})
			if err != nil {
				t.Fatalf("encode the fixture event: %v", err)
			}
			var want int64
			if tc.standalone || tc.fold {
				want = cancellationSequence
			}
			// From here every check reads the production decoders' answer for this exact event.
			t.Log("CAPACITY_NOTICE_PRODUCT_PHASE decoder-" + tc.name)
			fact, _, liveErr := DecodeDispatchEvent(cancellationProject, cancellationChild, event)
			recovered, recoveryErr := NewestStatusChange([]json.RawMessage{event}, cancellationSequence)
			if tc.invalid {
				if liveErr == nil || fact != nil {
					t.Errorf("live reader accepted the malformed cancellation: fact=%+v err=%v", fact, liveErr)
				}
				if recoveryErr == nil || recovered != nil {
					t.Errorf("history reader accepted the malformed cancellation: status=%+v err=%v", recovered, recoveryErr)
				}
				return
			}
			live, ok := fact.(DispatchIssue)
			if liveErr != nil || !ok || !live.StatusChanged || live.Status != "done" || live.Seq != cancellationSequence {
				t.Fatalf("live reader did not see the ordinary close part of the event: fact=%+v err=%v", fact, liveErr)
			}
			if live.FoldedCloseSeq != want {
				t.Errorf("live reader cancellation sequence = %d, want %d", live.FoldedCloseSeq, want)
			}
			if recoveryErr != nil || recovered == nil || !recovered.Changed || recovered.Seq != cancellationSequence {
				t.Fatalf("history reader did not see the ordinary close part of the event: status=%+v err=%v", recovered, recoveryErr)
			}
			if recovered.FoldedCloseSeq != want {
				t.Errorf("history reader cancellation sequence = %d, want %d", recovered.FoldedCloseSeq, want)
			}
		})
	}
}
