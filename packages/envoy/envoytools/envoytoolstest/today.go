// Package envoytoolstest gives tests of the Envoy tool catalogue sources other than the
// catalogue's own declarations: the tools of today's TypeScript tool contract, read from a fixed
// copy of it, and the names of the tools that envoy mcp serve adds to them.
package envoytoolstest

import (
	_ "embed"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

//go:embed testdata/tool-contract.ts.golden
var toolContract string

//go:embed testdata/contract-constants.json
var contractConstantsJSON []byte

const toolContractPath = "packages/envoy-client/src/tool-contract.ts"

const toolContractCopy = "envoytoolstest/testdata/tool-contract.ts.golden"

// Tool is one of today's tools: its name, each of its arguments with true when the tool requires
// it, the JSON Schema that today's server advertises for each argument, without its description,
// and the whole input schema, as z.toJSONSchema renders the arguments object with its default
// options: draft 2020-12, its output form, so no other member is allowed, and the required
// arguments in name order.
type Tool struct {
	Name      string
	Arguments map[string]bool
	Schemas   map[string]map[string]any
	Input     map[string]any
}

// Added are the tools that envoy mcp serve gives beyond today's: envoy_broadcast for session
// broadcast.
var Added = []string{"envoy_broadcast"}

// Local are the five tools of R41 that act on the calling session's local registration (topic
// follow, unfollow and list, the inbox and role claim), so they need an agent socket.
// envoy_whoami needs none: without a socket it gives the session that the environment names.
var Local = []string{"envoy_subscribe", "envoy_unsubscribe", "envoy_list", "envoy_inbox", "envoy_role_set"}

var (
	specPattern             = regexp.MustCompile(`(?s)\n    name: "([a-z_]+)",(.*?)\n    operation: EnvoyToolOperation\.(\w+),`)
	namePattern             = regexp.MustCompile(`(?m)^    name: "`)
	operationEntry          = regexp.MustCompile(`(?m)^  readonly (\w+): `)
	argumentPattern         = regexp.MustCompile(`readonly (\w+)(\??): `)
	exportedValue           = regexp.MustCompile(`(?m)^export const (\w+) = (\[[^\n]*\]|-?\d+)(?: as const)?;`)
	identifier              = regexp.MustCompile(`^[A-Za-z_]\w*`)
	keyTakenAgainPattern    = regexp.MustCompile(`(?m)^  (\w+): ("(?:[^"\\]|\\.)*"),$`)
	keyTakenTemplatePattern = regexp.MustCompile("\\n  return `([^`]*)`;")
)

const zodSafeInteger = 1<<53 - 1

const zodDraft = "https://json-schema.org/draft/2020-12/schema"

// Today reads today's tools from the fixed copy of packages/envoy-client/src/tool-contract.ts,
// with the constants of packages/contracts/src that it names: each tool of envoyToolSpecs, with
// the arguments that ToolArgumentsByOperation gives its operation and the JSON Schema of each
// argument as z.toJSONSchema renders the zod schema that the tool's arguments function builds.
// TestTheFixedCopyReadsAsTodaysTypeScriptContract holds the copy to the checkout's files while
// they exist.
func Today(t testing.TB) []Tool {
	t.Helper()
	var constants map[string][]string
	if err := json.Unmarshal(contractConstantsJSON, &constants); err != nil || len(constants) == 0 {
		t.Fatalf("read testdata/contract-constants.json: %v, %d constants: UNKNOWN", err, len(constants))
	}
	return read(t, toolContractCopy, toolContract, constants)
}

func read(t testing.TB, path, source string, constants map[string][]string) []Tool {
	t.Helper()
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
	reader := &schemaReader{t: t, path: path, source: source, constants: constants}
	var tools []Tool
	for _, match := range specPattern.FindAllStringSubmatch(specs, -1) {
		args, ok := byOperation[match[3]]
		if !ok {
			t.Fatalf("%s: tool %s has operation %s, which ToolArgumentsByOperation does not list: UNKNOWN", path, match[1], match[3])
		}
		schemas, required := reader.toolArguments(match[1], match[2])
		if !sameArguments(required, args) {
			t.Fatalf("%s: tool %s's arguments function gives %v, and ToolArgumentsByOperation gives %v: UNKNOWN", path, match[1], required, args)
		}
		properties := map[string]any{}
		for name, schema := range schemas {
			properties[name] = schema
		}
		input := map[string]any{"$schema": zodDraft, "type": "object", "properties": properties, "additionalProperties": false}
		var names []string
		for name, required := range args {
			if required {
				names = append(names, name)
			}
		}
		if len(names) > 0 {
			slices.Sort(names)
			input["required"] = names
		}
		tools = append(tools, Tool{Name: match[1], Arguments: args, Schemas: schemas, Input: input})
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

// KeyTakenText is the text that keyTakenText of today's tool contract gives tool when the message
// eventID already holds the call's idempotency key.
func KeyTakenText(t testing.TB, eventID, tool string) string {
	t.Helper()
	again := map[string]string{}
	for _, match := range keyTakenAgainPattern.FindAllStringSubmatch(between(t, toolContractCopy, toolContract, "const KEY_TAKEN_AGAIN = {", "} as const;"), -1) {
		text, err := strconv.Unquote(match[2])
		if err != nil {
			t.Fatalf("%s: KEY_TAKEN_AGAIN's %s is %s: %v: UNKNOWN", toolContractCopy, match[1], match[2], err)
		}
		again[match[1]] = text
	}
	if _, ok := again[tool]; !ok {
		t.Fatalf("%s: KEY_TAKEN_AGAIN names no %s, only %v: UNKNOWN", toolContractCopy, tool, again)
	}
	template := keyTakenTemplatePattern.FindStringSubmatch(between(t, toolContractCopy, toolContract, "export function keyTakenText(", "\n}\n"))
	if template == nil {
		t.Fatalf("%s: keyTakenText returns no template literal: UNKNOWN", toolContractCopy)
	}
	text := strings.NewReplacer("${result.keyTaken.eventId}", eventID, "${KEY_TAKEN_AGAIN[tool]}", again[tool]).Replace(template[1])
	if strings.Contains(text, "${") {
		t.Fatalf("%s: keyTakenText's template %q holds a placeholder this reader does not know: UNKNOWN", toolContractCopy, template[1])
	}
	return text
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

func sameArguments(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func contractConstants(t testing.TB, dir string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".ts") || strings.HasSuffix(path, ".test.ts") {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, match := range exportedValue.FindAllStringSubmatch(string(data), -1) {
			if !slices.Contains(out[match[1]], match[2]) {
				out[match[1]] = append(out[match[1]], match[2])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read the constants of %s: %v", dir, err)
	}
	if len(out) == 0 {
		t.Fatalf("%s exports no constant: UNKNOWN", dir)
	}
	return out
}

type schemaReader struct {
	t         testing.TB
	path      string
	source    string
	constants map[string][]string
}

func (r *schemaReader) fail(format string, args ...any) {
	r.t.Helper()
	r.t.Fatalf("%s: "+format+": UNKNOWN", append([]any{r.path}, args...)...)
}

func (r *schemaReader) constant(name string) (string, bool) {
	r.t.Helper()
	values := r.constants[name]
	if len(values) > 1 {
		r.fail("packages/contracts/src exports %s as each of %v", name, values)
	}
	if len(values) == 0 {
		return "", false
	}
	return values[0], true
}

func (r *schemaReader) toolArguments(tool, spec string) (map[string]map[string]any, map[string]bool) {
	r.t.Helper()
	at := strings.Index(spec, "\n    arguments: ")
	if at < 0 {
		r.fail("tool %s has no arguments function", tool)
	}
	function := strings.TrimSuffix(strings.TrimSpace(spec[at+len("\n    arguments: "):]), ",")
	arrow := strings.Index(function, "=>")
	if arrow < 0 {
		r.fail("tool %s: arguments %q is no arrow function", tool, function)
	}
	body := strings.TrimSpace(function[arrow+2:])
	if !strings.HasPrefix(body, "(") || r.closing(body, 0) != len(body)-1 {
		r.fail("tool %s: arguments %q gives no object in parentheses", tool, function)
	}
	schemas, required := map[string]map[string]any{}, map[string]bool{}
	r.object(tool, strings.TrimSpace(body[1:len(body)-1]), schemas, required)
	return schemas, required
}

func (r *schemaReader) object(tool, literal string, schemas map[string]map[string]any, required map[string]bool) {
	r.t.Helper()
	if !strings.HasPrefix(literal, "{") || r.closing(literal, 0) != len(literal)-1 {
		r.fail("tool %s: %q is no object literal", tool, literal)
	}
	for _, entry := range r.split(literal[1:len(literal)-1], ',') {
		entry = strings.TrimSpace(entry)
		switch {
		case entry == "":
		case strings.HasPrefix(entry, "..."):
			name := identifier.FindString(entry[3:])
			if name == "" || strings.TrimSpace(entry[3+len(name):]) != "(schema)" {
				r.fail("tool %s: spread %q is no call of a function on schema", tool, entry)
			}
			r.object(tool, r.returned(tool, name), schemas, required)
		default:
			name := identifier.FindString(entry)
			rest := strings.TrimSpace(entry[len(name):])
			if name == "" || !strings.HasPrefix(rest, ":") {
				r.fail("tool %s: argument %q has no name", tool, entry)
			}
			if _, ok := schemas[name]; ok {
				r.fail("tool %s names %s twice", tool, name)
			}
			schemas[name], required[name] = r.expression(tool, name, strings.TrimSpace(rest[1:]))
		}
	}
}

func (r *schemaReader) returned(tool, function string) string {
	r.t.Helper()
	at := regexp.MustCompile(`function ` + function + `\b`).FindStringIndex(r.source)
	if at == nil {
		r.fail("tool %s spreads %s, which the contract does not declare", tool, function)
	}
	rest := r.source[at[1]:]
	from := strings.Index(rest, "return {")
	if from < 0 {
		r.fail("%s returns no object literal", function)
	}
	open := from + len("return ")
	end := r.closing(rest, open)
	if end < 0 {
		r.fail("%s's object literal does not end", function)
	}
	return rest[open : end+1]
}

type call struct{ method, args string }

func (r *schemaReader) chain(tool, name, expression string) []call {
	r.t.Helper()
	rest := strings.TrimSpace(expression)
	if !strings.HasPrefix(rest, "schema") {
		r.fail("tool %s: %s is %q, which does not start from schema", tool, name, expression)
	}
	rest = rest[len("schema"):]
	var calls []call
	for rest = strings.TrimSpace(rest); rest != ""; rest = strings.TrimSpace(rest) {
		method := identifier.FindString(strings.TrimSpace(strings.TrimPrefix(rest, ".")))
		if !strings.HasPrefix(rest, ".") || method == "" {
			r.fail("tool %s: %s has %q, which is no method call", tool, name, rest)
		}
		rest = strings.TrimSpace(strings.TrimSpace(rest[1:])[len(method):])
		end := -1
		if strings.HasPrefix(rest, "(") {
			end = r.closing(rest, 0)
		}
		if end < 0 {
			r.fail("tool %s: %s calls %s with no closed arguments", tool, name, method)
		}
		calls = append(calls, call{method: method, args: strings.TrimSpace(rest[1:end])})
		rest = rest[end+1:]
	}
	if len(calls) == 0 {
		r.fail("tool %s: %s calls nothing on schema", tool, name)
	}
	return calls
}

func (r *schemaReader) expression(tool, name, expression string) (map[string]any, bool) {
	r.t.Helper()
	calls := r.chain(tool, name, expression)
	optional := false
	for _, c := range calls[1:] {
		switch c.method {
		case "optional":
			optional = true
		case "describe":
		default:
			r.fail("tool %s: %s calls %s, which this reader does not render", tool, name, c.method)
		}
	}
	return r.node(tool, name, calls[0]), !optional
}

func (r *schemaReader) node(tool, name string, c call) map[string]any {
	r.t.Helper()
	switch c.method {
	case "string":
		out := map[string]any{"type": "string"}
		options := r.options(tool, name, c.args)
		if v, ok := options["min"]; ok {
			out["minLength"] = v
		}
		if v, ok := options["max"]; ok {
			out["maxLength"] = v
		}
		return out
	case "number":
		options := r.options(tool, name, c.args)
		out := map[string]any{"type": "number"}
		if options["int"] == 1 {
			out = map[string]any{"type": "integer", "minimum": float64(-zodSafeInteger), "maximum": float64(zodSafeInteger)}
		}
		if v, ok := options["min"]; ok {
			if current, set := out["minimum"].(float64); !set || v > current {
				out["minimum"] = v
			}
		}
		if v, ok := options["max"]; ok {
			if current, set := out["maximum"].(float64); !set || v < current {
				out["maximum"] = v
			}
		}
		return out
	case "boolean":
		return map[string]any{"type": "boolean"}
	case "enum", "literal":
		values := r.values(tool, name, c.args)
		out := map[string]any{"enum": values}
		for _, kind := range []string{"string", "number", "boolean"} {
			if !slices.ContainsFunc(values, func(v any) bool { return jsonKind(v) != kind }) {
				out["type"] = kind
			}
		}
		if c.method == "literal" && len(values) == 1 {
			out = map[string]any{"type": jsonKind(values[0]), "const": values[0]}
		}
		return out
	case "array":
		parts := r.split(c.args, ',')
		if len(parts) == 0 || len(parts) > 2 {
			r.fail("tool %s: %s is an array of %q", tool, name, c.args)
		}
		calls := r.chain(tool, name, parts[0])
		if len(calls) != 1 {
			r.fail("tool %s: %s's items are %q, which this reader does not render", tool, name, parts[0])
		}
		out := map[string]any{"type": "array", "items": r.node(tool, name, calls[0])}
		if len(parts) == 2 {
			options := r.options(tool, name, parts[1])
			if v, ok := options["min"]; ok {
				out["minItems"] = v
			}
			if v, ok := options["max"]; ok {
				out["maxItems"] = v
			}
		}
		return out
	}
	r.fail("tool %s: %s is schema.%s, which this reader does not render", tool, name, c.method)
	return nil
}

func jsonKind(v any) string {
	switch v.(type) {
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "boolean"
	}
	return "null"
}

func (r *schemaReader) options(tool, name, args string) map[string]float64 {
	r.t.Helper()
	out := map[string]float64{}
	args = strings.TrimSpace(args)
	if args == "" {
		return out
	}
	if !strings.HasPrefix(args, "{") || r.closing(args, 0) != len(args)-1 {
		r.fail("tool %s: %s has options %q, which are no object literal", tool, name, args)
	}
	for _, entry := range r.split(args[1:len(args)-1], ',') {
		key, value, ok := strings.Cut(entry, ":")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if strings.TrimSpace(entry) == "" {
			continue
		}
		if !ok || identifier.FindString(key) != key {
			r.fail("tool %s: %s has the option %q", tool, name, entry)
		}
		switch value {
		case "true":
			out[key] = 1
			continue
		case "false":
			out[key] = 0
			continue
		}
		if constant, ok := r.constant(value); ok {
			value = constant
		}
		number, err := strconv.ParseFloat(value, 64)
		if err != nil {
			r.fail("tool %s: %s's option %s is %q, which is no number", tool, name, key, value)
		}
		out[key] = number
	}
	return out
}

func (r *schemaReader) values(tool, name, args string) []any {
	r.t.Helper()
	literal := strings.TrimSpace(args)
	if constant, ok := r.constant(literal); ok {
		literal = constant
	}
	var values []any
	if err := json.Unmarshal([]byte(literal), &values); err != nil || len(values) == 0 {
		r.fail("tool %s: %s takes the values %q, which are no JSON array: %v", tool, name, args, err)
	}
	return values
}

func (r *schemaReader) closing(s string, open int) int {
	pairs := map[byte]byte{'(': ')', '[': ']', '{': '}'}
	var stack []byte
	for i := open; i < len(s); i++ {
		switch c := s[i]; c {
		case '"', '\'', '`':
			for i++; i < len(s) && s[i] != c; i++ {
				if s[i] == '\\' {
					i++
				}
			}
		case '(', '[', '{':
			stack = append(stack, pairs[c])
		case ')', ']', '}':
			if len(stack) == 0 || stack[len(stack)-1] != c {
				return -1
			}
			stack = stack[:len(stack)-1]
			if len(stack) == 0 {
				return i
			}
		}
	}
	return -1
}

func (r *schemaReader) split(s string, separator byte) []string {
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '"', '\'', '`':
			for i++; i < len(s) && s[i] != c; i++ {
				if s[i] == '\\' {
					i++
				}
			}
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
		case separator:
			if depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	if strings.TrimSpace(s[start:]) != "" {
		parts = append(parts, s[start:])
	}
	return parts
}
