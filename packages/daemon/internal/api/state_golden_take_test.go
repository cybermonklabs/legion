package api

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestTaskResponseGolden(t *testing.T) {
	golden(t, "task.json", claim.TaskResponse{Finished: 4})
}

func TestTakeResponseGolden(t *testing.T) {
	answers := taskTakeAnswerFixtures(t)[AnswerTake].bodies
	for i, name := range []string{"take-accepted.json", "take-refused.json", "take-dropped.json"} {
		golden(t, name, answers[i])
	}
}

func TestTakeRegisterResponseGolden(t *testing.T) {
	golden(t, "register-take.json", taskTakeAnswerFixtures(t)[AnswerRegister].bodies[0])
}

func TestStateGoldenStripsUnseenTaskValuesBelowTaskTake(t *testing.T) {
	state := taskTakeStates(t)[0]
	at := entryNumber(taskTakeContract)
	srv := shapedServer(t, state, nil, &bytes.Buffer{}, true)
	for _, tc := range []struct {
		contract int
		want     bool
	}{{at - 1, false}, {at, true}} {
		body := stateStating(t, srv, "192.0.2.1:41000", tc.contract)
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(body, &keys); err != nil {
			t.Fatal(err)
		}
		if got := len(keys["unseenTaskValues"]) != 0; got != tc.want {
			t.Errorf("state at contract %d serves unseenTaskValues = %t, want %t", tc.contract, got, tc.want)
		}
	}
}

func withoutUnseenTaskValuesKey(t *testing.T, body []byte) []byte {
	t.Helper()
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(body, &keys); err != nil {
		t.Fatal(err)
	}
	delete(keys, "unseenTaskValues")
	out, err := json.Marshal(keys)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
