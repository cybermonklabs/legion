package filetool_test

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/filetool"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const testStateEnv = "LEGION_FILETOOL_TEST_STATE"

func TestMain(m *testing.M) {
	if os.Getenv(testStateEnv) != "" {
		os.Exit(testwait.Run(m))
	}
	dir, err := os.MkdirTemp("", "legion-filetool-test-")
	if err != nil {
		panic(err)
	}
	if err := os.Setenv(testStateEnv, dir); err != nil {
		panic(err)
	}
	code := testwait.Run(m)
	if err := os.RemoveAll(dir); err != nil {
		panic(err)
	}
	os.Exit(code)
}

var nextReply atomic.Int64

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
	return runInReply(t, session, 2*nextReply.Add(1), name, a)
}

func runInReply(t *testing.T, session string, reply int64, name string, a any) (string, int) {
	t.Helper()
	return runJSON(t, session, reply, name, bytes.NewReader(args(t, a)), true)
}

func runJSON(t *testing.T, session string, reply int64, name string, input io.Reader, acknowledge bool) (string, int) {
	t.Helper()
	dir := filepath.Join(os.Getenv(testStateEnv), fmt.Sprintf("%x", sha256.Sum256([]byte(session))))
	for _, name := range []string{"cache", "receipts"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	stagePath := filepath.Join(os.Getenv(testStateEnv), "stages")
	if err := os.MkdirAll(stagePath, 0o700); err != nil {
		t.Fatal(err)
	}
	stages, err := os.OpenRoot(stagePath)
	if err != nil {
		t.Fatal(err)
	}
	defer stages.Close()
	receipt := fmt.Sprintf("%x", sha256.Sum256([]byte(rand.Text())))
	var out bytes.Buffer
	code := filetool.Main(name, receipt, reply, root, stages, input, &out)
	if code == 0 && acknowledge {
		if err := root.WriteFile("receipts/"+receipt, []byte(strconv.FormatInt(reply+1, 10)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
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
