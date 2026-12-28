// Package dispatchpoolstest reads envoy-dispatch's pool table and connection demand from the
// server's connections program, the oracle that infra's copies of them are held to, since infra
// imports no package of Dispatch.
package dispatchpoolstest

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/testcheckout"
)

// A Query is a process's role words and the pool sizes it sets, by their DISPATCH_POOL_SIZE_
// setting.
type Query struct {
	Roles string         `json:"roles"`
	Sizes map[string]int `json:"sizes,omitempty"`
}

type Pool struct {
	Name         string         `json:"name"`
	Roles        string         `json:"roles"`
	Configurable bool           `json:"configurable"`
	Setting      string         `json:"setting"`
	Default      int            `json:"default"`
	Floor        int            `json:"floor"`
	Defaults     map[string]int `json:"defaults"`
}

// Pools is the server's answer. Defaults and LeaseCallers are keyed by role words: "api",
// "rooms", "worker", "api,rooms", "api,worker", "rooms,worker" and "all". Connections holds one
// demand for each query, in order.
type Pools struct {
	ConnectionsPerProcess int            `json:"connectionsPerProcess"`
	Pools                 []Pool         `json:"pools"`
	LeaseCallers          map[string]int `json:"leaseCallers"`
	Connections           []int          `json:"connections"`
}

func Read(t testing.TB, queries ...Query) Pools {
	t.Helper()
	program := cmdtest.BuildCommand(t, cmdtest.Command{
		Name: "connections",
		Dir:  filepath.Join(testcheckout.RepositoryRoot(t), "packages", "envoy", "internal", "dispatch", "store", "cmd", "connections"),
	})
	in, err := json.Marshal(append([]Query{}, queries...))
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd := exec.CommandContext(t.Context(), program, "-json")
	cmd.Stdin, cmd.Stderr = bytes.NewReader(in), &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("connections -json: %v: %s", err, stderr.String())
	}
	var pools Pools
	if err := json.Unmarshal(out, &pools); err != nil {
		t.Fatalf("connections -json printed %q: %v", out, err)
	}
	if len(pools.Connections) != len(queries) {
		t.Fatalf("connections -json answered %d of %d queries", len(pools.Connections), len(queries))
	}
	return pools
}
