package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoyops/envoyopstest"
)

// TestCompositeSchemasHoldEachMemberTheCommandPrints is parent R9 (parent spec line 182: "A
// composite command prints an object whose schema the catalogue holds") for config view and
// session broadcast. The members come from two places apart from the declarations: the names the
// spec gives each command (config view's path, bearer and seed, spec lines 736, 1051 and 2250;
// the recipient and key of each result of a broadcast send, spec lines 374 and 1226), and the
// members of the object that the command prints with --json against a fake listener. Each is a
// property of the output schema that help --json holds for that command.
func TestCompositeSchemasHoldEachMemberTheCommandPrints(t *testing.T) {
	t.Parallel()
	catalogue := callWith(migration, "help", "--json")
	var contract struct {
		Commands []struct {
			Path         []string       `json:"path"`
			OutputSchema map[string]any `json:"output_schema"`
		} `json:"commands"`
	}
	if err := json.Unmarshal([]byte(catalogue.stdout), &contract); catalogue.exit != 0 || err != nil {
		t.Fatalf("help --json: exit %d, %v, stderr %q", catalogue.exit, err, catalogue.stderr)
	}
	schemas := map[string]map[string]any{}
	for _, command := range contract.Commands {
		schemas[strings.Join(command.Path, " ")] = command.OutputSchema
	}

	for _, tc := range []struct {
		name    string
		command string
		args    []string
		stdin   string
		spec    map[string][]string
	}{
		{"config view", "config view", []string{"config", "view", "--json"}, "", map[string][]string{"": {"path", "bearer", "seed"}}},
		{"session broadcast preview", "session broadcast", []string{"session", "broadcast", "--dry-run", "--json"}, "", nil},
		{"session broadcast send", "session broadcast", []string{"session", "broadcast", "--message-file", "-", "--json"}, "hello", map[string][]string{"sent": {"session_id", "key"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			schema := schemas[tc.command]
			if schema == nil {
				t.Fatalf("help --json holds no output schema for %s", tc.command)
			}
			r := envoyopstest.New(t)
			r.Listener.Script(http.MethodGet, "/v1/sessions", wholeList(sessionB))
			scriptMessages(r)
			c := rigEnvoy(t, r, "timer", tc.stdin, tc.args...)
			var printed map[string]json.RawMessage
			if err := json.Unmarshal([]byte(c.stdout), &printed); c.exit != 0 || err != nil {
				t.Fatalf("exit %d, %v, stdout %q, stderr %q", c.exit, err, c.stdout, c.stderr)
			}
			if len(printed) == 0 {
				t.Fatalf("%s printed an object with no member: UNKNOWN", tc.command)
			}
			members := map[string][]string{"": slices.Sorted(maps.Keys(printed))}
			for path, names := range tc.spec {
				members[path] = append(members[path], names...)
			}
			for _, path := range slices.Sorted(maps.Keys(members)) {
				properties := schemaProperties(schema, path)
				for _, name := range members[path] {
					if _, ok := properties[name]; !ok {
						t.Errorf("the output schema of %s has no property %q at %q", tc.command, name, "/"+path)
					}
				}
			}
		})
	}
}

func schemaProperties(schema map[string]any, path string) map[string]any {
	if path != "" {
		member, _ := schema["properties"].(map[string]any)[path].(map[string]any)
		if items, ok := member["items"].(map[string]any); ok {
			member = items
		}
		schema = member
	}
	properties, _ := schema["properties"].(map[string]any)
	return properties
}
