package intake

import "testing"

func TestAMessageWithdrawnInTheEventLogIsNotAWorkflowFact(t *testing.T) {
	t.Parallel()
	const project, key = "LEGION", "LEGION-7"
	event := `{"id":40,"issue_key":"LEGION-7","seq":12,"type":"message.withdrawn","notify":false,"created_at":"2026-12-01T00:00:00Z","actor":{"kind":"user","id":"alice"},"payload":{"message_id":"11111111-1111-4111-8111-111111111111","attempt":1,"session_id":"session-worker","target":"role:implementer","turn_id":"turn-1"}}`
	if fact, unread, err := DecodeDispatchEvent(project, key, []byte(event)); err != nil || fact != nil || len(unread) != 0 {
		t.Fatalf("withdrawal from the event log = %#v %v (%v), want no fact or error", fact, unread, err)
	}
}
