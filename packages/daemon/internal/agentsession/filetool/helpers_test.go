package filetool_test

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/filetool"
)

func args(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func run(t *testing.T, name string, a any) (string, int) {
	return runSession(t, t.Name(), name, a)
}

func runSession(t *testing.T, session, name string, a any) (string, int) {
	t.Helper()
	var out bytes.Buffer
	code := filetool.Main(name, session, bytes.NewReader(args(t, a)), &out)
	return out.String(), code
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
