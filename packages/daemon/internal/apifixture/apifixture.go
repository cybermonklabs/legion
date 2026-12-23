package apifixture

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func Path(name string) string {
	return filepath.Join("..", "..", "..", "contracts", "fixtures", "daemon-api", name)
}

const StateFixturesRewrite = "go test ./internal/daemon/ -run '^TestTheStateFixturesAreTheDaemonsCompositionOfTheirSeeds$' -update, " +
	"then go test ./internal/api/ -run Golden -update"

// api.DaemonAPIVersion() in the caller.
func WithoutContractMarks(t testing.TB, body []byte, names ...string) (json.RawMessage, map[string]int) {
	t.Helper()
	var state jsonObject
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state: %v", err)
	}
	taken := map[string]int{}
	at := slices.IndexFunc(state, func(member jsonMember) bool { return member.key == "contract" })
	if at < 0 {
		return body, taken
	}
	var marks jsonObject
	if err := json.Unmarshal(state[at].value, &marks); err != nil {
		t.Fatalf("decode the state's contract mark: %v", err)
	}
	marks = slices.DeleteFunc(marks, func(member jsonMember) bool {
		if !slices.Contains(names, member.key) {
			return false
		}
		var number int
		if err := json.Unmarshal(member.value, &number); err != nil {
			t.Fatalf("decode the state's %s mark %s: %v", member.key, member.value, err)
		}
		taken[member.key] = number
		return true
	})
	if len(marks) == 0 {
		state = slices.Delete(state, at, at+1)
	} else {
		encoded, err := json.Marshal(marks)
		if err != nil {
			t.Fatalf("encode the state's contract mark: %v", err)
		}
		state[at].value = encoded
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("encode the state: %v", err)
	}
	return encoded, taken
}

type jsonMember struct {
	key   string
	value json.RawMessage
}

type jsonObject []jsonMember

func (o *jsonObject) UnmarshalJSON(data []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return fmt.Errorf("a JSON object begins with {, not %v (%v)", open, err)
	}
	members := jsonObject{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		key, isKey := token.(string)
		if !isKey {
			return fmt.Errorf("a JSON object's key is a string, not %v", token)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return err
		}
		members = append(members, jsonMember{key: key, value: value})
	}
	*o = members
	return nil
}

func (o jsonObject) MarshalJSON() ([]byte, error) {
	var encoded bytes.Buffer
	encoded.WriteByte('{')
	for i, member := range o {
		if i > 0 {
			encoded.WriteByte(',')
		}
		key, err := json.Marshal(member.key)
		if err != nil {
			return nil, err
		}
		encoded.Write(key)
		encoded.WriteByte(':')
		encoded.Write(member.value)
	}
	encoded.WriteByte('}')
	return encoded.Bytes(), nil
}

func LoadSettings(t testing.TB, body string) config.Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legion.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write legion.yaml: %v", err)
	}
	cfg, err := config.Load(path, func(string) string { return "" })
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	return cfg
}

var (
	pauseSince = time.Date(2026, 11, 15, 9, 0, 0, 0, time.UTC)
	pauseEnded = time.Date(2026, 11, 15, 9, 41, 30, 0, time.UTC)
)

func Pause(ended bool) store.Pause {
	p := store.Pause{ID: 7, Project: "LEGION", Since: pauseSince, By: store.PauseActor{Kind: store.PauseByOperator},
		Reason: "the model provider is refusing every turn"}
	if ended {
		p.EndedAt, p.EndedBy = pauseEnded, store.PauseActor{Kind: store.PauseByController, Session: "ses_controller"}
	}
	return p
}
