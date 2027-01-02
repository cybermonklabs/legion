package mod

import (
	"encoding/json"
	"os"
	"testing"
)

func TestSocketPathMatchesClaudeCode(t *testing.T) {
	data, err := os.ReadFile("testdata/socket-path.json")
	if err != nil {
		t.Fatal(err)
	}
	var vectors []struct {
		Name      string            `json:"name"`
		SessionID string            `json:"sessionId"`
		Env       map[string]string `json:"env"`
		Path      string            `json:"path"`
		Refusal   string            `json:"refusal"`
	}
	if err := json.Unmarshal(data, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors) == 0 {
		t.Fatal("no socket path vectors")
	}
	for _, vector := range vectors {
		t.Run(vector.Name, func(t *testing.T) {
			path, err := SocketPath(vector.SessionID, func(name string) string { return vector.Env[name] })
			var refusal string
			if err != nil {
				refusal = err.Error()
			}
			if path != vector.Path || refusal != vector.Refusal {
				t.Fatalf("SocketPath = (%q, %q), want (%q, %q)", path, refusal, vector.Path, vector.Refusal)
			}
		})
	}
}
