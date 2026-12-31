// Package envoytoolstest gives tests of the Envoy tool catalogue sources other than the
// catalogue's own declarations: the tools of today's TypeScript tool contract, read from the
// checkout, and the names of the tools that envoy mcp serve adds to them.
package envoytoolstest

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// Tool is one of today's tools: its name, and each of its arguments with true when the tool
// requires it.
type Tool struct {
	Name      string
	Arguments map[string]bool
}

// Added are the tools that envoy mcp serve gives beyond today's: envoy_broadcast for session
// broadcast, then one tool each for session view of another session, config view and config
// check, the operations that today's tools lack.
var Added = []string{"envoy_broadcast", "envoy_session_get", "envoy_config_get", "envoy_config_check"}

// Local are today's tools that act on the calling session's local registration (topic follow,
// unfollow and list, the inbox, role claim and the caller's own session), so they need an agent
// socket.
var Local = []string{"envoy_subscribe", "envoy_unsubscribe", "envoy_list", "envoy_inbox", "envoy_role_set", "envoy_whoami"}

var (
	specPattern     = regexp.MustCompile(`(?s)\n    name: "([a-z_]+)",.*?\n    operation: EnvoyToolOperation\.(\w+),`)
	namePattern     = regexp.MustCompile(`(?m)^    name: "`)
	operationEntry  = regexp.MustCompile(`(?m)^  readonly (\w+): `)
	argumentPattern = regexp.MustCompile(`readonly (\w+)(\??): `)
)

// Today reads today's tools from packages/envoy-client/src/tool-contract.ts: each tool of
// envoyToolSpecs, with the arguments that ToolArgumentsByOperation gives its operation.
func Today(t testing.TB) []Tool {
	t.Helper()
	path := filepath.Join(testcheckout.RepositoryRoot(t), "packages", "envoy-client", "src", "tool-contract.ts")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read today's tool contract: %v", err)
	}
	source := string(data)
	specs := between(t, path, source, "export const envoyToolSpecs = [", "] as const satisfies readonly ToolSpec[]")
	operations := between(t, path, source, "export interface ToolArgumentsByOperation {", "\n}\n")
	metadata := arguments(between(t, path, source, "export type MessageMetadataArguments = {", "\n};\n"))
	if len(metadata) == 0 {
		t.Fatalf("%s: MessageMetadataArguments names no argument: UNKNOWN", path)
	}
	byOperation := map[string]map[string]bool{}
	entries := operationEntry.FindAllStringSubmatchIndex(operations, -1)
	for i, entry := range entries {
		end := len(operations)
		if i+1 < len(entries) {
			end = entries[i+1][0]
		}
		body := operations[entry[1]:end]
		args := arguments(body)
		if strings.Contains(body, "MessageMetadataArguments") {
			for name, required := range metadata {
				args[name] = required
			}
		}
		byOperation[operations[entry[2]:entry[3]]] = args
	}
	var tools []Tool
	for _, match := range specPattern.FindAllStringSubmatch(specs, -1) {
		args, ok := byOperation[match[2]]
		if !ok {
			t.Fatalf("%s: tool %s has operation %s, which ToolArgumentsByOperation does not list: UNKNOWN", path, match[1], match[2])
		}
		tools = append(tools, Tool{Name: match[1], Arguments: args})
	}
	if len(tools) == 0 || len(tools) != len(namePattern.FindAllString(specs, -1)) {
		t.Fatalf("%s: read %d tools with an operation from envoyToolSpecs, which names %d: UNKNOWN", path, len(tools), len(namePattern.FindAllString(specs, -1)))
	}
	return tools
}

// Names are the names of tools.
func Names(tools []Tool) []string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	return names
}

func between(t testing.TB, path, source, start, end string) string {
	t.Helper()
	from := strings.Index(source, start)
	if from < 0 {
		t.Fatalf("%s holds no %q: UNKNOWN", path, start)
	}
	to := strings.Index(source[from:], end)
	if to < 0 {
		t.Fatalf("%s: nothing ends %q: UNKNOWN", path, start)
	}
	return source[from+len(start) : from+to]
}

func arguments(body string) map[string]bool {
	out := map[string]bool{}
	for _, match := range argumentPattern.FindAllStringSubmatch(body, -1) {
		out[match[1]] = match[2] == ""
	}
	return out
}
