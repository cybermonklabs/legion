package envoytools_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

type fixtureFile struct {
	Source string        `json:"source"`
	Cases  []fixtureCase `json:"cases"`
}

type fixtureCase struct {
	Name      string                    `json:"name"`
	Source    string                    `json:"source"`
	Under     string                    `json:"under,omitempty"`
	Socket    *socketScript             `json:"socket,omitempty"`
	Listener  map[string][]scriptAnswer `json:"listener,omitempty"`
	Env       map[string]*string        `json:"env,omitempty"`
	List      bool                      `json:"list,omitempty"`
	Tool      string                    `json:"tool,omitempty"`
	Arguments json.RawMessage           `json:"arguments,omitempty"`
	Want      fixtureWant               `json:"want"`
}

type socketScript struct {
	Kind   string                    `json:"kind,omitempty"`
	Routes map[string][]scriptAnswer `json:"routes"`
}

type scriptAnswer struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body,omitempty"`
	Drop   bool            `json:"drop,omitempty"`
}

type fixtureWant struct {
	Source   string            `json:"source"`
	Result   json.RawMessage   `json:"result,omitempty"`
	Absent   []string          `json:"absent,omitempty"`
	Error    *errorProperties  `json:"error,omitempty"`
	RPCError *rpcErrorWant     `json:"rpc_error,omitempty"`
	Tools    []string          `json:"tools,omitempty"`
	Requests map[string]int    `json:"requests,omitempty"`
	Targets  map[string]string `json:"targets,omitempty"`
	Bearer   string            `json:"bearer,omitempty"`
}

type errorProperties struct {
	Code     string   `json:"code,omitempty"`
	Applied  string   `json:"applied,omitempty"`
	Contains []string `json:"contains,omitempty"`
	Lacks    []string `json:"lacks,omitempty"`
	Text     string   `json:"text,omitempty"`
	Problems []string `json:"problems,omitempty"`
}

type rpcErrorWant struct {
	Code    int64  `json:"code"`
	Message string `json:"message"`
}

func fixturePlaceholders() *strings.Replacer {
	host, _ := (&envoyopstest.Rig{}).Config().Hostname()
	cwd, _ := os.Getwd()
	return strings.NewReplacer("${A}", sessionA, "${B}", sessionB, "${C}", sessionC, "${TASK_A}", listenerclienttest.TaskAlias(sessionA, "task"), "${HOST}", host, "${CWD}", cwd)
}

func readFixture(t *testing.T, name string, into any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader([]byte(fixturePlaceholders().Replace(string(raw)))))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

func fixtureFiles(t *testing.T) []string {
	t.Helper()
	names, err := filepath.Glob(filepath.Join("testdata", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, name := range names {
		if base := filepath.Base(name); base != "added-tools.json" {
			out = append(out, base)
		}
	}
	if len(out) == 0 {
		t.Fatal("testdata holds no case fixture, so nothing was checked: UNKNOWN")
	}
	return out
}

func TestEachFixtureCaseNamesItsSourcesAndOneResult(t *testing.T) {
	for _, name := range fixtureFiles(t) {
		t.Run(name, func(t *testing.T) {
			var file fixtureFile
			readFixture(t, name, &file)
			if file.Source == "" || len(file.Cases) == 0 {
				t.Fatalf("source %q and %d cases; want a source and at least one case", file.Source, len(file.Cases))
			}
			for _, c := range file.Cases {
				if c.Name == "" || c.Source == "" || c.Want.Source == "" || (c.Tool == "") == !c.List {
					t.Errorf("case %q: source %q, result source %q, tool %q, list %t; want a name, both sources, and a tool or a listing", c.Name, c.Source, c.Want.Source, c.Tool, c.List)
				}
				wants := 0
				for _, set := range []bool{c.Want.Result != nil, c.Want.Error != nil, c.Want.RPCError != nil, c.Want.Tools != nil} {
					if set {
						wants++
					}
				}
				if wants != 1 {
					t.Errorf("case %q: %d kinds of result; want one", c.Name, wants)
				}
			}
		})
	}
}
