package bus

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestACopyThatReadersReadDifferentlyIsNoHistoricalDispatchMail(t *testing.T) {
	t.Parallel()
	subject := contracts.LegacyAgentSubject("ses_historical_reader")
	_, historical, err := ReadHistoricalDispatchMail(subject, []byte(`{"source":"dispatch","topic":"`+subject+`"}`), nil)
	require.NoError(t, err)
	require.True(t, historical, "control: a copy with no class whose one source key reads dispatch is historical Dispatch mail")
	for name, data := range map[string]string{
		"the source named twice":           `{"source":"agent","Source":"dispatch","topic":"` + subject + `"}`,
		"the source named in another case": `{"Source":"dispatch","topic":"` + subject + `"}`,
		"a __proto__ key":                  `{"source":"dispatch","topic":"` + subject + `","__proto__":{"source":"agent"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, historical, err := ReadHistoricalDispatchMail(subject, []byte(data), nil)
			require.NoError(t, err)
			require.False(t, historical, "a copy that readers read differently is no historical Dispatch mail")
		})
	}
}

// TestAServingAsideIsDeliberateOnEitherFormOfItsSessionsCopy holds the serving endpoint's
// issue-less direct aside to one reading on its session's agent subject and on Dispatch's form of
// the session's copy, where the listener stores it with the project's agent subject as its topic
// and the agent subject's message id. A copy on the form with the agent subject's topic, or under
// the form's own message id, is not the aside.
func TestAServingAsideIsDeliberateOnEitherFormOfItsSessionsCopy(t *testing.T) {
	t.Parallel()
	const session = "ses_serving_aside"
	agent := contracts.LegacyAgentSubject(session)
	form, topic, err := contracts.DispatchSessionCopyNames("CORE", session)
	require.NoError(t, err)
	message := uuid.NewString()
	frame, err := json.Marshal(map[string]any{
		"event": map[string]any{
			"type":    "message.created",
			"actor":   map[string]string{"kind": "user", "id": "test-author"},
			"payload": map[string]string{"id": message, "target": "session:" + session, "body": "Please take this manuscript."},
		},
		"delivery": map[string]any{"attempt": 1, "mode": "aside"},
	})
	require.NoError(t, err)
	payload := string(frame)
	item := contracts.AgentSendEnvelope(session, message+":aside", contracts.Message{Source: "dispatch", Text: "Please take this manuscript.", Payload: &payload})
	for _, row := range []struct {
		name, subject, topic, idSubject string
		deliberate                      bool
	}{
		{"the agent subject", agent, agent, agent, true},
		{"Dispatch's form", form, topic, agent, true},
		{"control: Dispatch's form with the agent subject's topic", form, agent, agent, false},
		{"control: Dispatch's form under the form's own message id", form, topic, form, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stored := item
			stored.Topic = row.topic
			data, err := json.Marshal(stored)
			require.NoError(t, err)
			mail, historical, err := ReadHistoricalDispatchMail(row.subject, data, nats.Header{nats.MsgIdHdr: {KeyedMsgID(stored, row.idSubject)}})
			require.NoError(t, err)
			require.True(t, historical, "the aside on %s is not read as historical Dispatch mail", row.subject)
			require.Equal(t, row.deliberate, mail.Deliberate, "the aside on %s with topic %s under the message id of %s", row.subject, row.topic, row.idSubject)
		})
	}
}
