// Package main includes a caller check that reads envoy's command tree in-process.
// When the check adds dispatch, it will read both command trees through help --json.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/spf13/cobra"
)

const retiredExecutable = "envoy-send"

var (
	commandPosition = regexp.MustCompile(`(?:^[ \t]*[@-]*(?:[$>][ \t]+)?|\$\(|[|;&!][ \t]*|^[ \t]*(?:-[ \t]+)?run:[ \t]+|^[ \t]*(?:RUN|CMD|ENTRYPOINT)[ \t]+)(?:(?:if|elif|while|until|then|do|else)[ \t]+)?(?:[A-Za-z_]\w*=\S*[ \t]+)*(?:(?:(?:sudo|env|xargs|setsid|nice|stdbuf|exec|command|nohup|time)(?:[ \t]+-\S+)*|timeout(?:[ \t]+-\S+)*[ \t]+\d\S*)[ \t]+)*$`)
	blockItem       = regexp.MustCompile(`^([ \t]*)-[ \t]+["']?(?:[^\s"']*/)?envoy["']?[ \t]*$`)
	commentMarker   = regexp.MustCompile(`^[ \t]*(//|#|\*|>)`)
	binDirectory    = regexp.MustCompile(`(?:^|/)(?:\.{1,2}|~|bin|\$\{?\w+\}?)$`)
	flagBefore      = regexp.MustCompile(`(?:^|[ \t])-[\w-]+(?:=\S+)?[ \t]+$`)
	redirection     = regexp.MustCompile(`^[0-9]+[<>]`)
	fence           = regexp.MustCompile("^[ \t]*(`{3,}|~{3,})")
	shellName       = regexp.MustCompile(`\.(?:sh|bash|zsh|bats)$`)
	shebang         = regexp.MustCompile(`^#!.*\b(?:ba|z)?sh\b`)
	commandWord     = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	backslashLine   = regexp.MustCompile(`^[ \t]*\\\r?\n[ \t]*`)
	plainLine       = regexp.MustCompile(`^[ \t]*\r?\n`)
	continuedLine   = regexp.MustCompile(`\\\r?\n`)
	argumentStart   = regexp.MustCompile(`^[\w$-]`)
	shellAlias      = regexp.MustCompile(`(?m)(?:^|[;&|({]|\b(?:export|local|readonly|typeset|declare(?:[ \t]+-[A-Za-z]+)*))[ \t]*([A-Za-z_][A-Za-z0-9_]*)=["']?((?:[^\s"';|&()]*/)?envoy|\$\{[A-Za-z_][A-Za-z0-9_]*:?[-=]envoy\}|\$\((?:command[ \t]+-v|which)[ \t]+envoy\))["']?(?:[ \t;)]|$)`)
	codeAlias       = regexp.MustCompile("(?m)\\b([A-Za-z_][A-Za-z0-9_]*)[ \\t]*(?::[ \\t]*[A-Za-z_][\\w.\\[\\]|<> ]*?[ \\t]*)?(?::=|=)[ \\t]*(?:[^=\\n;][^\\n;]*?)?[\"'`]envoy[\"'`][ \\t]*\\)?[ \\t]*;?[ \\t]*$")
	defaultEnvoy    = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*:?[-=]envoy\}`)
	recipePrefix    = regexp.MustCompile(`^[ \t]*[@-]+$`)
	runPath         = regexp.MustCompile(`\b(go|bazel)[ \t]+run(?:[ \t]+-\S+(?:[ \t]+[^ \t-]+)?)*[ \t]+$`)
	shellCommand    = regexp.MustCompile(`(?:\b(?:sh|bash|zsh)["']?\s*,\s*["']-c["']\s*,\s*|\b(?:sh|bash|zsh)\s+-c\s+)$`)
	shellTrue       = regexp.MustCompile(`^\s*,\s*shell\s*=\s*True\b`)
	placeholder     = regexp.MustCompile(`^<[A-Za-z][\w.-]*>`)
	yamlRun         = regexp.MustCompile(`^([ \t]*(?:-[ \t]+)?)run:[ \t]+(.*)$`)
	yamlBlock       = regexp.MustCompile(`^\|[1-9+-]{0,2}(?:[ \t]+#.*)?$`)
	commandKey      = regexp.MustCompile(`(?m)(?:^|[,{])[ \t]*(?:-[ \t]+)?["']?(command|entrypoint)["']?[ \t]*:[ \t]*(\[[ \t\r\n]*|)(["']?)\z`)
	siblingKey      = regexp.MustCompile(`^[ \t]*["']?([A-Za-z_][\w-]*)["']?[ \t]*:[ \t]*`)
	blockValue      = regexp.MustCompile(`^([ \t]*)-[ \t]+(.*?)[ \t]*\r?$`)
	literalEscapes  = strings.NewReplacer(`\\`, `\\`, `\n`, "\n ", `\t`, "\t ", `\"`, `"`)
)

const shellEnd = "`|;&)]}<>"

type word struct {
	text           string
	quoted, opaque bool
}

func wordOf(text string, quoted bool) word {
	return word{text, quoted, strings.ContainsAny(text, "${}(") && !strings.HasPrefix(text, "-")}
}

type textForm struct {
	path         string
	line, column int
	text         string
	problem      string
	replacements []string
}

type notCommand struct{ path, text, why string }

var notCommands = []notCommand{
	{"packages/envoy/internal/bus/role_lane.go", "envoy role lane:", "a log message of the listener's role lane"},
	{"scripts/e2e/envoy-role-epoch-two-builds.sh", "envoy role epoch two builds e2e:", "the script's name in its PASS and FAIL lines"},
	{"scripts/e2e/envoy-session-states.sh", "envoy session states e2e:", "the script's name in its PASS and FAIL lines"},
	{"packages/pi-envoy/extensions/envoy.test.ts", "fix envoy ps titles", "a session title in a test"},
	{"packages/envoy/internal/codesurvival/testdata/diffs/removed-dashdash.diff", "the `envoy broadcast` script", "the diff of commit 2802db4c929 as it was, the diff parser's test data"},
	{"packages/envoy/cmd/listener/source_refusal_test.go", `"envoy", "slack", "whatsapp"`, "the listener's message sources in a test"},
	{"packages/claude-envoy/.changes/unreleased/INFRA-3469-Removed-20261231-025838.yaml", "`bin/envoy-send.ts` is gone", "this change's release note, which says that envoy-send is gone"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats keeper restored the stream`", "the stream keeper's success log"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats keeper raised a bucket`", "the stream keeper's bucket replication log"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats keeper could not restore the stream`", "the stream keeper's failed restore log"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats keeper could not raise a bucket`", "the stream keeper's failed bucket replication log"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats keeper's grant now covers a bucket the server refused it`", "the stream keeper's log when a grant resumes"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats older retention durable deleted`", "the stream keeper's cleanup log"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats older retention durable left in place:", "the stream keeper's warning when it keeps an older durable"},
	{"docs/site/src/content/docs/dispatch/envoy.md", "`envoy nats async error`", "the listener's log during a missing grant"},
	{"docs/testing/a-test-that-deletes-a-kv-watchers-consumer.md", "`envoy nats disconnected`", "the bus log that the test reads as evidence of disconnection"},
	{"docs/testing/a-test-that-deletes-a-kv-watchers-consumer.md", "`envoy nats reconnected`", "the bus log that the test reads as evidence of reconnection"},
	{"docs/testing/the-store-audit.md", "`envoy nats reconnected`", "the reconnect log that the store audit reads"},
	{"packages/envoy/cmd/listener/README.md", "`envoy nats credential refused at start; trying again`", "the listener's retry warning at startup"},
	{"packages/envoy/docs/architecture.md", "`envoy census record`", "the listener's census log message"},
	{"packages/envoy/docs/architecture.md", "`envoy nats reconnect hooks have not succeeded`", "the listener log that triggers the reconnect alarm"},
}

type unreadPath struct{ prefix, why string }

var unreadPaths = []unreadPath{
	{"bazel/casecap/fragments/", "bazel/casecap/graph.py lets no test but their owner read the case-cap files, which hold test labels, case names and seconds that this check reads in the tests themselves"},
	{"bazel/test-case-exceptions.tsv", "the case-cap graph's own table, which bazel/casecap/graph.py lets no other test read"},
	{"bazel/go/testdata/node_modules/hidden/go.mod", "a module file below node_modules, which REPO.bazel hides from every package's tree; it is visible only to bazel/go's module check and holds no envoy text"},
}

func skippedPath(path string) bool {
	return path == "packages/envoy/cmd/envoy/callers_test.go" ||
		filepath.Base(path) == "CHANGELOG.md" ||
		(slices.Contains(strings.Split(path, "/"), ".changes") && !strings.Contains(path, "/unreleased/"))
}

type formCheck struct {
	root  *cobra.Command
	table []migrationRow
}

func newFormCheck(table []migrationRow) formCheck {
	return formCheck{root: newProgram(table).Root, table: table}
}

func (c formCheck) row(command string) (migrationRow, bool) {
	for _, row := range c.table {
		if row.Command == command && row.Class != unchanged {
			return row, true
		}
	}
	return migrationRow{}, false
}

func oldForm(row migrationRow) verdict {
	return verdict{problem: fmt.Sprintf("envoy %s is %s: use %s", row.Command, row.Class, strings.Join(row.Replacements, " or ")), replacements: row.Replacements, row: true}
}

func trimmed(token string) string {
	token, _, _ = strings.Cut(token, `\`)
	return strings.TrimRight(token, ".,:;!?")
}

func name(w word) string {
	if w.quoted {
		return w.text
	}
	return trimmed(w.text)
}

func subcommand(cmd *cobra.Command, name string) *cobra.Command {
	for _, sub := range cmd.Commands() {
		if !sub.Hidden && (sub.Name() == name || slices.Contains(sub.Aliases, name)) {
			return sub
		}
	}
	return nil
}

func hasFlag(cmd *cobra.Command, token string) bool {
	flagName, _, _ := strings.Cut(strings.TrimLeft(token, "-"), "=")
	flagName = trimmed(flagName)
	if strings.HasPrefix(token, "--") {
		if flagName == "help" {
			return true
		}
		flag := cmd.Flags().Lookup(flagName)
		if flag == nil {
			flag = cmd.InheritedFlags().Lookup(flagName)
		}
		return flag != nil && !flag.Hidden
	}
	for _, short := range flagName {
		letter := string(short)
		if letter == "h" {
			continue
		}
		flag := cmd.Flags().ShorthandLookup(letter)
		if flag == nil {
			flag = cmd.InheritedFlags().ShorthandLookup(letter)
		}
		if flag == nil || flag.Hidden {
			return false
		}
	}
	return true
}

func isFlag(w word) bool {
	t := w.text
	if w.quoted && strings.ContainsAny(t, " \t") {
		return false
	}
	return len(t) > 1 && t[0] == '-' && t != "--" && !strings.ContainsAny(t[1:2], "0123456789")
}

type verdict struct {
	problem      string
	replacements []string
	row          bool
}

func (c formCheck) problem(words []word, strict bool) verdict {
	if strict && len(words) > 1 && words[0].text == "--" && !words[0].quoted {
		return verdict{problem: "envoy runs no command after --"}
	}
	cmd, i := c.root, 0
	var flags []word
	for ; i < len(words); i++ {
		w := words[i]
		if w.text == "--" && !w.quoted {
			break
		}
		if isFlag(w) {
			flags = append(flags, w)
			continue
		}
		if w.opaque {
			if row, ok := c.row(cmd.Name()); ok && cmd.Parent() == c.root {
				return oldForm(row)
			}
			return verdict{}
		}
		next := name(w)
		sub := subcommand(cmd, next)
		if sub == nil {
			if cmd == c.root {
				if row, ok := c.row(next); ok {
					return oldForm(row)
				}
				if strict && commandWord.MatchString(next) {
					return verdict{problem: "envoy has no command " + next}
				}
				break
			}
			if row, ok := c.row(cmd.Name()); ok && cmd.Parent() == c.root {
				return oldForm(row)
			}
			return verdict{problem: fmt.Sprintf("%s has no command %s", cmd.CommandPath(), next)}
		}
		cmd = sub
		if !cmd.HasSubCommands() {
			i++
			break
		}
	}
	if cmd.HasSubCommands() {
		lacking := slices.IndexFunc(flags, func(flag word) bool { return !hasFlag(cmd, flag.text) })
		if lacking < 0 {
			return verdict{}
		}
		if row, ok := c.row(cmd.Name()); ok && cmd.Parent() == c.root {
			return oldForm(row)
		}
		return verdict{problem: fmt.Sprintf("%s has no flag %s", cmd.CommandPath(), flagName(flags[lacking]))}
	}
	for _, w := range words[i:] {
		if w.text == "--" && !w.quoted {
			break
		}
		if isFlag(w) {
			flags = append(flags, w)
		}
	}
	for _, flag := range flags {
		if !hasFlag(cmd, flag.text) {
			return verdict{problem: fmt.Sprintf("%s has no flag %s", cmd.CommandPath(), flagName(flag))}
		}
	}
	return verdict{}
}

func flagName(w word) string {
	before, _, _ := strings.Cut(w.text, "=")
	return trimmed(before)
}

func closeQuote(s string, i int) int {
	quote := s[i]
	for j := i + 1; j < len(s); j++ {
		switch {
		case s[j] == '\r' || s[j] == '\n':
			return -1
		case s[j] == '\\' && quote != '\'':
			j++
		case s[j] == quote:
			return j
		}
	}
	return -1
}

func shellWords(s string, i int) ([]word, int) {
	var words []word
	for {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
		if i < len(s) && s[i] == '<' {
			if match := placeholder.FindString(s[i:]); match != "" {
				words = append(words, word{text: match, opaque: true})
				i += len(match)
				continue
			}
		}
		if i >= len(s) || s[i] == '\r' || s[i] == '\n' || s[i] == '#' || strings.IndexByte(shellEnd, s[i]) >= 0 || redirection.MatchString(s[i:min(len(s), i+12)]) {
			break
		}
		var text strings.Builder
		quoted, end := false, false
		for i < len(s) && strings.IndexByte(" \t\r\n", s[i]) < 0 {
			ch := s[i]
			if ch == '"' || ch == '\'' {
				if text.Len() == 0 || strings.HasSuffix(text.String(), "=") {
					if j := closeQuote(s, i); j >= 0 {
						text.WriteString(s[i+1 : j])
						quoted, i = true, j+1
						continue
					}
				}
				end = true
				break
			}
			if strings.IndexByte(shellEnd, ch) >= 0 {
				break
			}
			text.WriteByte(ch)
			i++
		}
		t := text.String()
		if t != "" && !quoted {
			if strings.HasSuffix(t, ",") {
				t, end = strings.TrimSuffix(t, ","), true
			} else if t != "." && t != ".." && strings.ContainsAny(t[len(t)-1:], ".:!?") {
				end = true
			}
		}
		if t != "" {
			words = append(words, wordOf(t, quoted))
		}
		if end {
			break
		}
	}
	return words, i
}

func listWords(s string, i int, plain bool) []word {
	var words []word
	opened := false
	for n := 0; i < len(s) && n < 60; n++ {
		for i < len(s) && strings.IndexByte(" \t\r\n", s[i]) >= 0 {
			i++
		}
		if i >= len(s) {
			break
		}
		ch := s[i]
		if strings.HasPrefix(s[i:], "//") || (ch == '#' && (i == 0 || strings.IndexByte("\n \t", s[i-1]) >= 0)) {
			if j := strings.IndexByte(s[i:], '\n'); j >= 0 {
				i += j
			} else {
				i = len(s)
			}
			continue
		}
		switch {
		case ch == ',':
			i++
			continue
		case (ch == '[' || ch == '(') && len(words) == 0 && !opened:
			opened = true
			i++
			continue
		case ch == '"' || ch == '\'' || ch == '`':
			j := closeQuote(s, i)
			if j < 0 {
				return words
			}
			text := s[i+1 : j]
			words = append(words, word{text, true, strings.Contains(text, "${")})
			i = j + 1
			continue
		case strings.IndexByte(")]};", ch) >= 0:
			return words
		case strings.HasPrefix(s[i:], "...") || ch == '*':
			return append(words, word{"...", false, true})
		}
		depth, j := 0, i
	expression:
		for ; j < len(s); j++ {
			switch s[j] {
			case '(', '[', '{':
				depth++
			case ')', ']', '}':
				if depth == 0 {
					break expression
				}
				depth--
			case ',', '\r', '\n':
				if depth == 0 {
					break expression
				}
			}
		}
		if j == i {
			return words
		}
		value := strings.TrimSpace(s[i:j])
		if plain {
			words = append(words, wordOf(value, false))
		} else {
			words = append(words, word{value, false, true})
		}
		i = j
	}
	return words
}

func itemWords(values []string) []word {
	var words []word
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		quoted := len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0]
		if quoted {
			value = value[1 : len(value)-1]
		}
		words = append(words, wordOf(value, quoted))
	}
	return words
}

type fileText struct {
	path       string
	text       string
	markdown   bool
	shell      bool
	shellLines map[int]bool
	fenced     map[int]bool
	yaml       bool
	lineStart  []int
}

func newFileText(path, text string) fileText {
	f := fileText{path: path, text: text, markdown: strings.HasSuffix(path, ".md") || strings.HasSuffix(path, ".mdx")}
	f.shell = shellName.MatchString(path) || shebang.MatchString(text)
	switch filepath.Base(path) {
	case "Makefile", "GNUmakefile", "justfile", "Justfile", "Dockerfile":
		f.shell = true
	}
	f.shell = f.shell || filepath.Ext(path) == ".mk"
	f.yaml = filepath.Ext(path) == ".yaml" || filepath.Ext(path) == ".yml"
	f.lineStart = []int{0}
	for i := range len(text) {
		if text[i] == '\n' {
			f.lineStart = append(f.lineStart, i+1)
		}
	}
	if f.yaml {
		f.shellLines = map[int]bool{}
		indent := -1
		for n, line := range strings.Split(text, "\n") {
			if strings.TrimSpace(line) == "" {
				continue
			}
			if indent >= 0 && len(line)-len(strings.TrimLeft(line, " \t")) > indent {
				f.shellLines[n+1] = true
				continue
			}
			indent = -1
			if m := yamlRun.FindStringSubmatch(line); m != nil {
				f.shellLines[n+1] = true
				if yamlBlock.MatchString(strings.TrimSpace(m[2])) {
					indent = len(m[1])
				}
			}
		}
	}
	if f.markdown {
		f.fenced = map[int]bool{}
		open := ""
		for n, line := range strings.Split(text, "\n") {
			m := fence.FindStringSubmatch(line)
			switch {
			case open != "" && m != nil && m[1][0] == open[0] && len(m[1]) >= len(open):
				open = ""
			case open != "":
				f.fenced[n+1] = true
			case m != nil:
				open = m[1]
			}
		}
	}
	return f
}

func (f fileText) line(offset int) (number, start, end int) {
	n := sort.Search(len(f.lineStart), func(i int) bool { return f.lineStart[i] > offset })
	start = f.lineStart[n-1]
	end = len(f.text)
	if n < len(f.lineStart) {
		end = f.lineStart[n] - 1
	}
	return n, start, end
}

func isQuote(b byte) bool { return b == '"' || b == '\'' }

func listItemFlag(text string, s int) bool {
	k := s - 2
	for k >= 0 && strings.IndexByte(" \t\r\n", text[k]) >= 0 {
		k--
	}
	if k < 0 || text[k] != ',' {
		return false
	}
	k--
	for k >= 0 && strings.IndexByte(" \t\r\n", text[k]) >= 0 {
		k--
	}
	if k < 0 || !(isQuote(text[k]) || text[k] == '`') {
		return false
	}
	open := strings.LastIndexByte(text[:k], text[k])
	return open >= 0 && len(text[open+1:k]) > 1 && text[open+1] == '-'
}

type extraction struct {
	words      []word
	strict     bool
	end        int
	flagStrict bool
	rowsOnly   bool
	strictEnd  int
}

func blockWords(text string, at, indent int) ([]word, int) {
	var values []string
	for at < len(text) {
		line, _, _ := strings.Cut(text[at:], "\n")
		m := blockValue.FindStringSubmatch(line)
		if m == nil || len(m[1]) < indent || (len(values) > 0 && len(m[1]) != indent) {
			break
		}
		indent = len(m[1])
		values = append(values, m[2])
		at += len(line) + 1
	}
	return itemWords(values), min(at, len(text))
}

func (f fileText) pairArguments(at, indent int, key string) extraction {
	tail := f.text[at:min(len(f.text), at+400)]
	want := "args"
	if key == "entrypoint" {
		want = "command"
	}
	readValue := func(value string, offset int) extraction {
		if strings.HasPrefix(value, "[") {
			return extraction{words: listWords(value, 0, f.yaml), end: offset, flagStrict: true}
		}
		line, rest, multiline := strings.Cut(value, "\n")
		if strings.TrimSpace(line) == "" {
			if !f.yaml || !multiline {
				return extraction{}
			}
			words, stop := blockWords(f.text, offset+len(value)-len(rest), indent)
			return extraction{words: words, end: stop, flagStrict: true}
		}
		if isQuote(line[0]) {
			if j := closeQuote(line, 0); j > 0 {
				line = line[1:j]
			}
		}
		words, stop := shellWords(line, 0)
		return extraction{words: words, end: offset + stop, flagStrict: true}
	}
	if f.yaml {
		i := 0
		for cur := range strings.SplitSeq(tail, "\n") {
			if i != 0 && strings.TrimSpace(cur) != "" {
				n := len(cur) - len(strings.TrimLeft(cur, " \t"))
				if n < indent || (n == indent && strings.HasPrefix(cur[n:], "- ")) {
					break
				}
				if m := siblingKey.FindStringSubmatch(cur); n == indent && m != nil && m[1] == want {
					k := i + len(m[0])
					return readValue(tail[k:], at+k)
				}
			}
			i += len(cur) + 1
		}
	}
	depth := 0
	for i := 0; i < len(tail); i++ {
		switch tail[i] {
		case '"', '\'', '`':
			if j := closeQuote(tail, i); j >= 0 {
				i = j
			}
		case '{', '[', '(':
			depth++
		case '}', ']', ')':
			if depth == 0 {
				return extraction{}
			}
			depth--
		case ',':
			if depth == 0 {
				rest := strings.TrimLeft(tail[i+1:], " \t\r\n")
				if m := siblingKey.FindStringSubmatch(rest); m != nil && m[1] == want {
					return readValue(rest[len(m[0]):], at+len(tail)-len(rest)+len(m[0]))
				}
			}
		}
	}
	return extraction{}
}

func (f fileText) keyedArguments(s, e int) extraction {
	start := max(0, s-400)
	window := f.text[start:s]
	m := commandKey.FindStringSubmatchIndex(window)
	if m == nil || (start > 0 && m[0] == 0 && f.text[start-1] != '\n' && !strings.ContainsRune(",{", rune(window[0]))) {
		return extraction{}
	}
	key := window[m[2]:m[3]]
	quote := window[m[6]:m[7]]
	tail, ok := strings.CutPrefix(f.text[e:], quote)
	if !ok {
		return extraction{}
	}
	if strings.HasPrefix(window[m[4]:m[5]], "[") {
		tail, ok = strings.CutPrefix(strings.TrimLeft(tail, " \t\r\n"), "]")
		if !ok {
			return extraction{}
		}
	}
	if suffix := strings.TrimLeft(tail, " \t"); suffix != "" && !strings.ContainsRune(",\r\n#", rune(suffix[0])) {
		return extraction{}
	}
	keyStart := start + beforeKeyQuote(window, m[2])
	_, lineStart, _ := f.line(keyStart)
	return f.pairArguments(len(f.text)-len(tail), keyStart-lineStart, key)
}

func beforeKeyQuote(text string, start int) int {
	if start > 0 && isQuote(text[start-1]) {
		return start - 1
	}
	return start
}

func atCommandPosition(prefix string) bool {
	if len(prefix) > 400 {
		prefix = "\x00" + prefix[len(prefix)-400:]
	}
	return commandPosition.MatchString(prefix)
}

func (f fileText) extract(s, e, strictEnd int) extraction {
	text := f.text
	number, start, end := f.line(s)
	prefix, lineText := text[start:s], text[start:end]
	var prev, next byte
	if s > 0 {
		prev = text[s-1]
	}
	if e < len(text) {
		next = text[e]
	}
	space := next == ' ' || next == '\t'
	fenced := f.fenced[number]
	sh := f.shell || f.shellLines[number] || e < strictEnd
	inSpan := f.markdown && !fenced && strings.Count(prefix, "`")%2 == 1
	before := prefix
	if inSpan {
		before = prefix[strings.LastIndexByte(prefix, '`')+1:]
	}
	literal := func(open int, strict bool) extraction {
		quote := text[open]
		j := closeQuote(text, open)
		strict = strict || shellCommand.MatchString(text[max(0, open-200):open]) || (quote == '`' && open > start && text[open-1] == '$')
		if j >= 0 && j <= end {
			content := text[e:j]
			usesShell := shellTrue.MatchString(text[j+1 : min(len(text), j+200)])
			if quote == '"' || usesShell || (quote == '`' && open > start && text[open-1] == '$') {
				content = literalEscapes.Replace(content)
			}
			words, stop := shellWords(content, 0)
			if strict || usesShell {
				return extraction{words: words, strict: true, end: e + stop, flagStrict: true, strictEnd: j}
			}
			return extraction{words: words, end: e + stop, flagStrict: true}
		}
		words, stop := shellWords(text[:end], e)
		return extraction{words: words, strict: strict && sh && atCommandPosition(text[start:open]), end: stop, flagStrict: true}
	}
	quoted := func(open int) extraction {
		k := e + 1
		for k < end && strings.ContainsRune(" \t", rune(text[k])) {
			k++
		}
		if k < len(text) && text[k] == ',' {
			return extraction{words: listWords(text, k, false), end: k, flagStrict: true, rowsOnly: listItemFlag(text, open+1)}
		}
		if k < end && text[k] == ')' {
			k += len(text[k:end]) - len(strings.TrimLeft(text[k:end], ") \t"))
			if k < end && text[k] == ',' {
				if words := listWords(text, k, false); len(words) > 0 && words[0].quoted {
					return extraction{words: words, end: k, flagStrict: true, rowsOnly: true}
				}
			}
		}
		if k < end && (isQuote(text[k]) || argumentStart.MatchString(text[k:k+1])) {
			prefix := text[start:open]
			command := atCommandPosition(prefix)
			rowsOnly := !command && flagBefore.MatchString(prefix[max(0, len(prefix)-400):])
			if text[s-1] == '/' && !command && !rowsOnly {
				return extraction{}
			}
			words, stop := shellWords(text, k)
			return extraction{words: words, strict: sh && command, end: stop, flagStrict: true, rowsOnly: rowsOnly}
		}
		return extraction{}
	}
	if m := blockItem.FindStringSubmatch(lineText); m != nil {
		words, stop := blockWords(text, end+1, len(m[1]))
		if len(words) == 0 && f.yaml && number > 1 {
			parent := strings.TrimRight(text[f.lineStart[number-2]:start-1], " \t\r")
			if key := commandKey.FindStringSubmatchIndex(parent); key != nil && parent[key[2]:key[3]] == "command" && key[4] == key[5] && key[6] == key[7] {
				indent := beforeKeyQuote(parent, key[2])
				if indent <= len(m[1]) {
					return f.pairArguments(end, indent, "command")
				}
			}
		}
		return extraction{words: words, end: stop, flagStrict: true}
	}
	if prev == '/' {
		token := strings.LastIndexAny(prefix, " \t\"'=(`[,") + 1
		if isQuote(next) {
			if open := strings.LastIndexByte(prefix, next); open >= 0 && prefix[open+1] == '/' {
				token = open + 1
			}
		}
		dir, lead := prefix[token:len(prefix)-1], prefix[:token]
		if x := f.keyedArguments(start+token, e); len(x.words) > 0 {
			return x
		}
		pathArgs := func(k int, bazel, rowsOnly bool) extraction {
			if bazel {
				rest := strings.TrimLeft(text[k:end], " \t")
				if len(rest) > 2 && strings.HasPrefix(rest, "--") && strings.ContainsRune(" \t", rune(rest[2])) {
					k = end - len(rest) + 2
				}
			}
			words, stop := shellWords(text[:end], k)
			return extraction{words: words, strict: sh || fenced || inSpan, end: stop, flagStrict: true, rowsOnly: rowsOnly}
		}
		if token > 0 && isQuote(prefix[token-1]) {
			q := prefix[token-1]
			head := lead[:len(lead)-1]
			position := atCommandPosition(head)
			window := head[max(0, len(head)-400):]
			if runner := runPath.FindStringSubmatch(window); next == q && runner != nil {
				return pathArgs(e+1, runner[1] == "bazel", false)
			}
			if position || binDirectory.MatchString(dir) || strings.HasPrefix(prefix[token:], "/") || flagBefore.MatchString(window) {
				if next == q {
					return quoted(start + token - 1)
				}
				if space {
					return literal(start+token-1, sh && position)
				}
			}
			return extraction{}
		}
		window := lead[max(0, len(lead)-400):]
		runner := runPath.FindStringSubmatch(window)
		position := atCommandPosition(lead) || strings.HasSuffix(lead, "`") || runner != nil
		rowsOnly := !position && flagBefore.MatchString(window)
		if !space || (!position && !rowsOnly) {
			return extraction{}
		}
		return pathArgs(e, runner != nil && runner[1] == "bazel", rowsOnly)
	}
	if x := f.keyedArguments(s, e); len(x.words) > 0 {
		return x
	}
	switch {
	case prev == '"' && s >= 2 && text[s-2] == '\\' && strings.HasPrefix(text[e:end], `\"`):
		rest := strings.TrimLeft(text[e+2:end], " \t")
		if strings.HasPrefix(rest, ",") {
			decodedPrefix := strings.ReplaceAll(prefix, `\"`, `"`)
			return extraction{words: listWords(strings.ReplaceAll(rest, `\"`, `"`), 0, false), end: e + 2, flagStrict: true, rowsOnly: listItemFlag(decodedPrefix, len(decodedPrefix))}
		}
	case isQuote(prev) && next == prev:
		return quoted(s - 1)
	case isQuote(prev) && space:
		return literal(s-1, f.shellLines[number] && atCommandPosition(prefix[:len(prefix)-1]))
	case prev == '`' && space:
		return literal(s-1, f.markdown || sh)
	case prev == '`' && next == '`':
		return extraction{}
	}
	if (space || next == ',') && strings.LastIndexByte(prefix, '[') > strings.LastIndexByte(prefix, ']') {
		before := strings.TrimRight(prefix, " \t")
		after := strings.TrimLeft(text[e:end], " \t")
		if (strings.HasSuffix(before, "[") || strings.HasSuffix(before, ",")) && (strings.HasPrefix(after, ",") || strings.HasPrefix(after, "]")) {
			rest := text[e:end]
			if b := strings.IndexByte(rest, ']'); b >= 0 {
				rest = rest[:b]
			}
			prior := strings.TrimSpace(strings.TrimSuffix(before, ","))
			previous := strings.Trim(strings.TrimSpace(prior[strings.LastIndexAny(prior, "[,")+1:]), `"'`)
			rowsOnly := len(previous) > 1 && previous[0] == '-'
			return extraction{words: itemWords(strings.Split(rest, ",")[1:]), end: e + len(rest), flagStrict: true, rowsOnly: rowsOnly}
		}
	}
	if !space && next != '\\' && next != '\r' && next != '\n' {
		return extraction{}
	}
	tail := text[e:min(len(text), e+1000)]
	shift, wrapped := 0, false
	if m := backslashLine.FindStringIndex(tail); m != nil {
		tail, shift = " "+tail[m[1]:], m[1]-1
	} else if m := plainLine.FindStringIndex(tail); m != nil {
		following, _, _ := strings.Cut(tail[m[1]:], "\n")
		marker, nextMarker := commentMarker.FindStringSubmatch(lineText), commentMarker.FindStringSubmatch(following)
		switch {
		case marker != nil && nextMarker != nil && marker[1] == nextMarker[1]:
			tail, wrapped = " "+following[len(nextMarker[0]):], true
		case f.markdown && !fenced && marker == nil:
			tail, wrapped = " "+following, true
		default:
			return extraction{}
		}
	}
	tail = continuedLine.ReplaceAllString(tail, "  ")
	words, stop := shellWords(tail, 0)
	command := atCommandPosition(before) || (e < strictEnd && strings.HasSuffix(before, `\n`))
	strict := command && (sh || fenced || inSpan) && !wrapped
	rowsOnly := !command && flagBefore.MatchString(before[max(0, len(before)-400):])
	if wrapped {
		return extraction{words: words, strict: strict, end: e, rowsOnly: rowsOnly}
	}
	return extraction{words: words, strict: strict, end: e + stop + shift, flagStrict: true, rowsOnly: rowsOnly}
}

type boundUse struct {
	s, e int
	x    extraction
}

func (f fileText) boundUses() []boundUse {
	text := f.text
	var uses []boundUse
	atCommand := func(s, e int) {
		_, start, _ := f.line(s)
		if !atCommandPosition(strings.TrimSuffix(text[start:s], `"`)) {
			return
		}
		if x := f.extract(s, e, 0); len(x.words) > 0 {
			uses = append(uses, boundUse{s, e, x})
		}
	}
	shellNames, codeNames := map[string]bool{}, map[string]bool{}
	for at := 0; at < len(text); {
		k := strings.Index(text[at:], "envoy")
		if k < 0 {
			break
		}
		_, start, end := f.line(at + k)
		line := text[start:end]
		at = end + 1
		if !strings.ContainsAny(line, "=$") {
			continue
		}
		for _, m := range shellAlias.FindAllStringSubmatch(line, -1) {
			if slash := strings.LastIndexByte(m[2], '/'); slash >= 0 && !strings.HasPrefix(m[2], "${") && !binDirectory.MatchString(m[2][:slash]) {
				continue
			}
			shellNames[m[1]] = true
		}
		if strings.Contains(line, `"envoy"`) || strings.Contains(line, "'envoy'") || strings.Contains(line, "`envoy`") {
			for _, m := range codeAlias.FindAllStringSubmatch(line, -1) {
				codeNames[m[1]] = true
			}
		}
		for _, m := range defaultEnvoy.FindAllStringIndex(line, -1) {
			atCommand(start+m[0], start+m[1])
		}
	}
	for name := range shellNames {
		for _, expansion := range []string{"${" + name + "}", "$" + name} {
			for at := 0; ; {
				k := strings.Index(text[at:], expansion)
				if k < 0 {
					break
				}
				s, e := at+k, at+k+len(expansion)
				at = e
				if e < len(text) && boundaryByte(text[e], "") && expansion[1] != '{' {
					continue
				}
				atCommand(s, e)
			}
		}
	}
	for name := range codeNames {
		for at := 0; ; {
			k := strings.Index(text[at:], name)
			if k < 0 {
				break
			}
			s, e := at+k, at+k+len(name)
			at = e
			if (s > 0 && boundaryByte(text[s-1], "$")) || (e < len(text) && boundaryByte(text[e], "")) {
				continue
			}
			before := strings.TrimRight(text[:s], " \t\r\n")
			if before == "" || (before[len(before)-1] != '[' && before[len(before)-1] != '(') || (name == "envoy" && before[len(before)-1] == '[') {
				continue
			}
			k = e
			for k < len(text) && strings.IndexByte(" \t\r\n", text[k]) >= 0 {
				k++
			}
			if k >= len(text) || text[k] != ',' {
				continue
			}
			if words := listWords(text, k, false); len(words) > 0 && words[0].quoted {
				uses = append(uses, boundUse{s, e, extraction{words: words, end: k, flagStrict: true}})
			}
		}
	}
	sort.Slice(uses, func(i, j int) bool { return uses[i].s < uses[j].s })
	return uses
}

type textScan struct {
	forms []textForm
	texts int
}

func (f fileText) nameStart(s int) bool {
	if s == 0 {
		return true
	}
	text := f.text
	prev := text[s-1]
	if (prev == 'n' || prev == 't') && s >= 2 && text[s-2] == '\\' && (s == 2 || text[s-3] != '\\') {
		return true
	}
	if prev == '@' || prev == '-' {
		_, start, _ := f.line(s)
		return recipePrefix.MatchString(text[start:s])
	}
	return !boundaryByte(prev, ".$")
}

const retiredScript = "scripts/envoy"

func isRetiredScript(text string, s, e int) bool {
	return s >= 0 && text[s:e] == retiredScript &&
		(s == 0 || !boundaryByte(text[s-1], ".-")) &&
		(e == len(text) || !boundaryByte(text[e], "/-")) &&
		(e+1 >= len(text) || text[e] != '.' || !boundaryByte(text[e+1], ""))
}

func commandText(head string, words []word) string {
	parts := []string{head}
	for _, w := range words {
		if w.quoted && (w.text == "" || strings.ContainsAny(w.text, " \t\r\n"+shellEnd)) {
			parts = append(parts, fmt.Sprintf("%q", w.text))
			continue
		}
		parts = append(parts, w.text)
	}
	return strings.Join(parts, " ")
}

func (c formCheck) text(path string, content []byte) textScan {
	var scan textScan
	if !bytes.Contains(content, []byte("envoy")) {
		return scan
	}
	f := newFileText(path, string(content))
	text := f.text
	record := func(s int, head string, x extraction) {
		scan.texts++
		strict := x.strict || (x.flagStrict && slices.ContainsFunc(x.words, isFlag))
		v := c.problem(x.words, strict)
		if v.problem == "" || (x.rowsOnly && !v.row) {
			return
		}
		number, start, _ := f.line(s)
		scan.forms = append(scan.forms, textForm{path, number, s - start, commandText(head, x.words), v.problem, v.replacements})
	}
	consumed, strictEnd := 0, 0
	for at := 0; ; {
		k := strings.Index(text[at:], "envoy")
		if k < 0 {
			break
		}
		s := at + k
		e := s + len("envoy")
		at = e
		if s < consumed || !f.nameStart(s) || strings.HasSuffix(text[:s], "${") || (e < len(text) && boundaryByte(text[e], "-")) ||
			isRetiredScript(text, e-len(retiredScript), e) {
			continue
		}
		x := f.extract(s, e, strictEnd)
		strictEnd = max(strictEnd, x.strictEnd)
		if len(x.words) == 0 {
			continue
		}
		if !x.rowsOnly {
			consumed = max(consumed, x.end)
		}
		record(s, "envoy", x)
	}
	for _, use := range f.boundUses() {
		record(use.s, text[use.s:use.e], use.x)
	}
	for _, retired := range []string{retiredExecutable, retiredScript} {
		for at := 0; ; {
			k := strings.Index(text[at:], retired)
			if k < 0 {
				break
			}
			s := at + k
			e := s + len(retired)
			at = e
			var problem string
			var replacements []string
			if retired == retiredScript {
				if !isRetiredScript(text, s, e) {
					continue
				}
				words := f.extract(e-len("envoy"), e, 0).words
				invocation := commandText("envoy", words)
				problem = retired + " is retired: use " + invocation + " from PATH"
				if v := c.problem(words, true); v.problem != "" {
					problem = retired + " is retired: " + v.problem
					replacements = v.replacements
				} else if len(words) != 0 {
					replacements = []string{invocation}
				}
			} else {
				if (s > 0 && boundaryByte(text[s-1], ".@-")) || (e < len(text) && boundaryByte(text[e], "-")) {
					continue
				}
				problem = retired + " is retired"
				if row, ok := c.row("send"); ok && len(row.Replacements) > 0 {
					replacements = row.Replacements[:1]
					problem += ": use " + replacements[0]
				}
			}
			number, start, _ := f.line(s)
			scan.texts++
			scan.forms = append(scan.forms, textForm{path, number, s - start, retired, problem, replacements})
		}
	}
	return scan
}

func boundaryByte(b byte, extra string) bool {
	return b == '_' || ('a' <= b && b <= 'z') || ('A' <= b && b <= 'Z') || ('0' <= b && b <= '9') || strings.IndexByte(extra, b) >= 0
}

type treeScan struct {
	files        int
	skipped      int
	texts        int
	forms        []textForm
	unreadCounts []int
}

func (c formCheck) tree(root string, tracked []string) (treeScan, error) {
	scan := treeScan{unreadCounts: make([]int, len(unreadPaths))}
	if len(tracked) == 0 {
		return scan, errors.New("UNKNOWN: the list of tracked files is empty, so the check read no file")
	}
	var unread []string
	recordUnread := func(path string) {
		i := slices.IndexFunc(unreadPaths, func(u unreadPath) bool { return strings.HasPrefix(path, u.prefix) })
		if i < 0 {
			unread = append(unread, path)
		} else {
			scan.unreadCounts[i]++
		}
	}
	for _, path := range tracked {
		if skippedPath(path) {
			scan.skipped++
			continue
		}
		at := filepath.Join(root, filepath.FromSlash(path))
		info, err := os.Stat(at)
		if err != nil {
			recordUnread(path)
			continue
		}
		scan.files++
		if info.IsDir() {
			continue
		}
		content, err := os.ReadFile(at)
		if err != nil {
			recordUnread(path)
			continue
		}
		if bytes.IndexByte(content[:min(len(content), 8000)], 0) >= 0 {
			continue
		}
		found := c.text(path, content)
		scan.texts += found.texts
		scan.forms = append(scan.forms, found.forms...)
	}
	switch {
	case len(unread) > 0:
		return scan, fmt.Errorf("UNKNOWN: the check could not read %d tracked files under %s, among them %s", len(unread), root, strings.Join(unread[:min(len(unread), 10)], ", "))
	case scan.files == 0:
		return scan, errors.New("UNKNOWN: the check read no file")
	case scan.texts == 0:
		return scan, fmt.Errorf("UNKNOWN: the check read %d files and no envoy text", scan.files)
	}
	return scan, nil
}

func excused(forms []textForm, read func(string) ([]byte, error), exceptions []notCommand) (left []textForm, unused []notCommand) {
	used := make([]bool, len(exceptions))
	lines := map[string][]string{}
	for _, form := range forms {
		if _, ok := lines[form.path]; !ok {
			text, _ := read(form.path)
			lines[form.path] = strings.Split(string(text), "\n")
		}
		line := ""
		if form.line-1 < len(lines[form.path]) {
			line = lines[form.path][form.line-1]
		}
		excuse := slices.IndexFunc(exceptions, func(e notCommand) bool {
			if e.path != form.path {
				return false
			}
			for from := 0; ; {
				k := strings.Index(line[from:], e.text)
				if k < 0 {
					return false
				}
				if from+k <= form.column && form.column < from+k+len(e.text) {
					return true
				}
				from += k + 1
			}
		})
		if excuse < 0 {
			left = append(left, form)
			continue
		}
		used[excuse] = true
	}
	for i, e := range exceptions {
		if !used[i] {
			unused = append(unused, e)
		}
	}
	return left, unused
}

func trackedFiles(t *testing.T, root string) []string {
	t.Helper()
	var listed []byte
	var err error
	if runfile := os.Getenv("ENVOY_TRACKED_FILES"); runfile != "" {
		listed, err = os.ReadFile(filepath.Join(os.Getenv("TEST_SRCDIR"), runfile))
	} else {
		listed, err = exec.Command("git", "-C", root, "ls-files", "-z", "--deduplicate").Output()
	}
	if err != nil {
		t.Fatalf("UNKNOWN: read the tracked files: %v", err)
	}
	return strings.FieldsFunc(string(listed), func(r rune) bool { return r == 0 })
}

// TestEveryTextNamesACurrentEnvoyForm reads every tracked file of the repository, the skills, role
// prompts, docs, scripts and string literals among them, and fails on each text that runs envoy with
// a form the migration table retires or splits, with a path or flag the envoy command lacks, or that
// names the retired envoy-send or scripts/envoy. This file and the changelogs, which record the
// forms that a release changed, are not read.
func TestEveryTextNamesACurrentEnvoyForm(t *testing.T) {
	root := testcheckout.RepositoryRoot(t)
	tracked := trackedFiles(t, root)
	scan, err := newFormCheck(migration).tree(root, tracked)
	if err != nil {
		t.Fatal(err)
	}
	revision := ""
	if os.Getenv("ENVOY_TRACKED_FILES") == "" {
		head, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
		if err != nil {
			t.Fatalf("UNKNOWN: read the commit: %v", err)
		}
		revision = " at " + strings.TrimSpace(string(head))
	}
	t.Logf("read %d of %d tracked files under %s%s and skipped %d; %d envoy texts", scan.files, len(tracked), root, revision, scan.skipped, scan.texts)
	left, unused := excused(scan.forms, func(path string) ([]byte, error) {
		return os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
	}, notCommands)
	for _, form := range left {
		t.Errorf("%s:%d: %q: %s", form.path, form.line, form.text, form.problem)
	}
	for _, e := range unused {
		t.Errorf("%s: no text %q runs an envoy form there any more; remove it from notCommands", e.path, e.text)
	}
	if os.Getenv("ENVOY_TRACKED_FILES") != "" {
		for i, u := range unreadPaths {
			if scan.unreadCounts[i] == 0 {
				t.Errorf("no unread tracked path was excused by %s; remove it from unreadPaths (%s)", u.prefix, u.why)
			}
		}
	}
}

// TestTheFormCheckFindsPlantedForms plants one text in a tree of its own for each case, runs the
// check over that tree as the repository test runs it, and runs each new form that the check names
// back through the check.
func TestTheFormCheckFindsPlantedForms(t *testing.T) {
	check := newFormCheck(migration)
	for _, tc := range []struct {
		name, path, text string
		line             int
		problem          string
	}{
		{"an old form in a skill", "skills/example/SKILL.md", "# Sessions\n\nList the sessions with `envoy ps --json`.\n", 3, "envoy ps "},
		{"an old form in a TypeScript string literal", "packages/example/src/send.ts", "spawn(\"sh\", [\"-c\", \"envoy send \" + target + \" ready\"])\n", 1, "envoy send "},
		{"an old form in a shell script", "scripts/example.sh", "#!/bin/sh\nholder=$(envoy role --json ops-lead | jq -r .holder)\n", 2, "envoy role "},
		{"a Python argument list", "scripts/example.py", "import subprocess\nsubprocess.run([\"envoy\", \"notify\", topic, text])\n", 2, "envoy notify "},
		{"a form continued on the next line", "scripts/example.sh", "#!/bin/sh\nenvoy \\\n  config-path\n", 2, "envoy config-path "},
		{"a quoted executable name", "scripts/example.sh", "#!/bin/sh\ncommand \"envoy\" ps --json\n", 2, "envoy ps "},
		{"a TypeScript spawn", "packages/example/src/run.ts", "spawn(\"envoy\", [\"notify\", \"--message-file\", \"-\", topic])\n", 1, "envoy notify "},
		{"a bash array", "scripts/example.sh", "#!/bin/sh\ncmd=(\"envoy\" \"broadcast\" \"--all-machines\")\n", 2, "envoy broadcast "},
		{"a YAML block list", "deploy/example.yaml", "command:\n  - envoy\n  - role\n  - --json\n", 2, "envoy role "},
		{"a YAML flow list", "deploy/example.yaml", "args: [envoy, config-check, /etc/envoy.json]\n", 1, "envoy config-check "},
		{"a list one element to a line", "packages/example/src/run.ts", "Bun.spawn([\n  \"envoy\",\n  \"ps\",\n  \"--json\",\n]);\n", 2, "envoy ps "},
		{"a Python list one element to a line", "scripts/example.py", "subprocess.run(\n    [\n        \"envoy\",\n        \"send\",\n        \"--message-file\",\n        \"-\",\n    ]\n)\n", 3, "envoy send "},
		{"a runner and its list", "packages/example/src/run.ts", "host.run(\"envoy\", [\"role\", \"--json\", \"ops-lead\"]);\n", 1, "envoy role "},
		{"a Go command one argument to a line", "cmd/example/main.go", "exec.CommandContext(ctx,\n\t\"envoy\",\n\t\"broadcast\",\n)\n", 2, "envoy broadcast "},
		{"a Go command", "cmd/example/main.go", "exec.Command(\"envoy\", \"seed-check\", path)\n", 1, "envoy seed-check "},
		{"a flag the leaf lacks", "docs/example.md", "Run `envoy topic publish example --source envoy --message-file -`.\n", 1, "envoy topic publish has no flag --source"},
		{"a flag after a quoted terminator", "docs/example.md", "Run `envoy topic publish alerts --message-file \"ready;now.txt\" --bogus`.\n", 1, "envoy topic publish has no flag --bogus"},
		{"a flag after a quoted colon", "docs/example.md", "Run `envoy session list --dir \"/tmp/review:\" --bogus`.\n", 1, "envoy session list has no flag --bogus"},
		{"a command the group lacks", "docs/example.md", "Run `envoy session whoami`.\n", 1, "envoy session has no command whoami"},
		{"a command the program lacks", "docs/example.md", "Plant P8: run `envoy whoami --json` to see the session.\n", 1, "envoy has no command whoami"},
		{"a misspelt group", "docs/example.md", "```sh\nenvoy sesion list\n```\n", 2, "envoy has no command sesion"},
		{"a flag the program lacks", "docs/example.md", "Run `envoy --bogus`.\n", 1, "envoy has no flag --bogus"},
		{"words after --", "docs/example.md", "Run `envoy -- ps`.\n", 1, "envoy runs no command after --"},
		{"the retired executable", "packages/example/README.md", "Send it with `bun bin/envoy-send.ts SESSION hello`.\n", 1, "envoy-send is retired: "},
		{"the retired bash envoy", "scripts/example.sh", "#!/bin/sh\n~/.dotfiles/scripts/envoy session list\n", 2, "scripts/envoy is retired: "},
		{"retired bash envoy with a retired subcommand", "docs/a.md", "Run `~/.dotfiles/scripts/envoy ps`.\n", 1, "scripts/envoy is retired: envoy ps "},
		{"retired bash envoy keeps a quoted argument", "scripts/a.sh", `./scripts/envoy topic publish t --message "hello world"`, 1, `scripts/envoy is retired: use envoy topic publish t --message "hello world"`},
		{"a shell variable that holds envoy", "scripts/example.sh", "#!/bin/sh\nenvoy_bin=envoy\n\"$envoy_bin\" ps --json\n", 3, "envoy ps "},
		{"a shell variable named envoy", "scripts/example.sh", "#!/bin/bash\nreadonly envoy=\"${ENVOY_BIN:-envoy}\"\nif ${envoy} notify ops ready; then :; fi\n", 3, "envoy notify "},
		{"a default of envoy", "scripts/example.sh", "#!/bin/sh\n\"${ENVOY_BIN:-envoy}\" send --message-file - \"$to\"\n", 2, "envoy send "},
		{"a path to envoy in a variable", "docs/example.md", "```sh\nbin=$HOME/.local/bin/envoy\n$bin config-path\n```\n", 3, "envoy config-path "},
		{"a Python name that holds envoy", "scripts/example.py", "import os, subprocess\nENVOY = os.environ.get(\"ENVOY_BIN\", \"envoy\")\nsubprocess.run([ENVOY, \"ps\", \"--json\"])\n", 3, "envoy ps "},
		{"a Go name that holds envoy", "cmd/example/main.go", "bin := \"envoy\"\nout, err := exec.Command(bin, \"bearer-check\", path).Output()\n", 2, "envoy bearer-check "},
		{"a TypeScript name that holds envoy", "packages/example/src/run.ts", "const envoyBinary = process.env.ENVOY_BIN ?? \"envoy\";\nspawnSync(envoyBinary, [\"broadcast\", text]);\n", 2, "envoy broadcast "},
		{"role with a quoted variable", "scripts/a.sh", "#!/bin/sh\nholder=$(envoy role \"$ROLE\")\n", 2, "envoy role "},
		{"role with a flag and variable", "scripts/a.sh", "#!/bin/sh\nholder=$(envoy role --json \"$ROLE\" | jq -r .holder)\n", 2, "envoy role "},
		{"role with a variable argv element", "scripts/a.py", `subprocess.run(["envoy", "role", role], check=True)`, 1, "envoy role "},
		{"role with a placeholder", "docs/a.md", "Run `envoy role <role>`.\n", 1, "envoy role "},
		{"second command in a span", "docs/a.md", "Run `envoy session list; envoy ps`.\n", 1, "envoy ps "},
		{"second command in a Python shell string", "scripts/a.py", `subprocess.run("envoy session list --json && envoy ps --json", shell=True)`, 1, "envoy ps "},
		{"second command after an escaped newline", "scripts/a.py", `subprocess.run("envoy session list\nenvoy ps", shell=True)`, 1, "envoy ps "},
		{"unknown second command in a shell string", "scripts/a.py", `subprocess.run("envoy session list; envoy whoami", shell=True)`, 1, "envoy has no command whoami"},
		{"second command in a Bun shell string", "src/a.ts", "await $`envoy session list --json; envoy ps --json`\n", 1, "envoy ps "},
		{"second command in a sh -c string", "cmd/a/main.go", `exec.Command("sh", "-c", "envoy session list --json | envoy notify t hi")`, 1, "envoy notify "},
		{"home path in a span", "docs/a.md", "Run `~/.local/bin/envoy ps --json`.\n", 1, "envoy ps "},
		{"relative path in a span", "docs/a.md", "Run `./bin/envoy ps`.\n", 1, "envoy ps "},
		{"go run package path", "docs/a.md", "Run `go run ./cmd/envoy ps --json` in packages/envoy.\n", 1, "envoy ps "},
		{"bazel run target", "docs/a.md", "Run `bazel run //packages/envoy/cmd/envoy -- ps --json`.\n", 1, "envoy ps "},
		{"go run with flags before the package", "scripts/a.sh", "go run -tags testhooks ./packages/envoy/cmd/envoy ps --json\n", 1, "envoy ps "},
		{"go run with a quoted package path", "scripts/a.sh", "go run -trimpath './cmd/envoy' ps\n", 1, "envoy ps "},
		{"bazel run with flags before the target", "docs/a.md", "Run `bazel run --config=ci //packages/envoy/cmd/envoy -- ps --json`.\n", 1, "envoy ps "},
		{"bazel-bin path", "scripts/a.sh", "#!/bin/sh\nbazel-bin/packages/envoy/cmd/envoy/envoy_/envoy ps\n", 2, "envoy ps "},
		{"Dockerfile shell path", "deploy/Dockerfile", "RUN /usr/local/bin/envoy config-check /etc/envoy/config.json\n", 1, "envoy config-check "},
		{"Dockerfile argv path", "deploy/Dockerfile", `ENTRYPOINT ["/usr/local/bin/envoy", "ps", "--json"]`, 1, "envoy ps "},
		{"Go argv path", "cmd/a/main.go", `out, err := exec.Command("/usr/local/bin/envoy", "ps", "--json").Output()`, 1, "envoy ps "},
		{"quoted argv path containing a space", "cmd/a/main.go", `exec.Command("/opt/My Tools/envoy", "ps")`, 1, "envoy ps "},
		{"TypeScript argv path", "src/a.ts", `spawn("/usr/local/bin/envoy", ["ps", "--json"])`, 1, "envoy ps "},
		{"Python argv path", "scripts/a.py", `subprocess.run(["/usr/local/bin/envoy", "ps", "--json"])`, 1, "envoy ps "},
		{"path in a quoted shell string", "scripts/a.py", `subprocess.run("/opt/tools/envoy ps", shell=True)`, 1, "envoy ps "},
		{"YAML block argv path", "deploy/a.yaml", "command:\n  - /usr/local/bin/envoy\n  - ps\n", 2, "envoy ps "},
		{"argv after env -i", "src/a.ts", `spawn("env", ["-i", "envoy", "ps"])`, 1, "envoy ps "},
		{"argv after setsid -w", "cmd/a/main.go", `exec.Command("setsid", "-w", "envoy", "ps")`, 1, "envoy ps "},
		{"argv after kubectl separator", "cmd/a/main.go", `cmd := exec.Command("kubectl", "exec", "-n", ns, pod, "--", "envoy", "ps", "--json")`, 1, "envoy ps "},
		{"shell after sudo -E", "scripts/a.sh", "#!/bin/sh\nsudo -E envoy notify ops \"deploy done\"\n", 2, "envoy notify "},
		{"shell after kubectl separator", "scripts/a.sh", "#!/bin/sh\nkubectl exec -n envoy listener-0 -- envoy ps --json\n", 2, "envoy ps "},
		{"path after kubectl separator", "scripts/a.sh", "kubectl exec pod -- ./tools/envoy ps\n", 1, "envoy ps "},
		{"shell after xargs -0", "scripts/a.sh", "#!/bin/sh\nprintf '%s\\0' \"$@\" | xargs -0 envoy send ops\n", 2, "envoy send "},
		{"command after an environment assignment", "scripts/a.sh", "#!/bin/sh\nENVOY_URL=http://127.0.0.1:9020 envoy whoami\n", 2, "envoy has no command whoami"},
		{"command after timeout flags and duration", "scripts/a.sh", "#!/bin/sh\ntimeout --signal=KILL 5s envoy whoami\n", 2, "envoy has no command whoami"},
		{"strict command after a wrapper flag", "scripts/a.sh", "sudo -E envoy whoami\n", 1, "envoy has no command whoami"},
		{"silent Makefile recipe", "Makefile", "sessions:\n\t@envoy ps --json\n", 2, "envoy ps "},
		{"ignore-error Makefile recipe", "Makefile", "notify:\n\t-envoy notify ops done\n", 2, "envoy notify "},
		{"silent justfile recipe", "justfile", "sessions:\n    @envoy ps --json\n", 2, "envoy ps "},
		{"escaped newline in a TypeScript script", "src/a.ts", `writeFileSync(stub, "#!/bin/sh\nenvoy ps --json\n")`, 1, "envoy ps "},
		{"escaped newline in a Python script", "scripts/a.py", `script = "set -e\nenvoy send ops hi\n"`, 1, "envoy send "},
		{"escaped tab in a Go string", "cmd/a/main.go", `makefile := "sessions:\n\tenvoy ps --json\n"`, 1, "envoy ps "},
		{"escaped JSON argv in a Go string", "cmd/a/main.go", `body := "{\"command\": [\"envoy\", \"ps\"]}"`, 1, "envoy ps "},
		{"Python environment default", "scripts/a.py", `subprocess.run([os.environ.get("ENVOY_BIN", "envoy"), "ps", "--json"])`, 1, "envoy ps "},
		{"Python which result", "scripts/a.py", `subprocess.run([shutil.which("envoy"), "ps", "--json"])`, 1, "envoy ps "},
		{"MCP command and args", "deploy/a.json", `{"mcpServers": {"envoy": {"command": "envoy", "args": ["ps", "--json"]}}}`, 1, "envoy ps "},
		{"Kubernetes flow command and args", "deploy/a.yaml", "command: [\"envoy\"]\nargs: [\"ps\", \"--json\"]\n", 1, "envoy ps "},
		{"unquoted flow command and args", "deploy/a.yaml", "command: [envoy]\nargs: [ps, --json]\n", 1, "envoy ps "},
		{"Kubernetes block command and args", "deploy/a.yaml", "command:\n  - envoy\nargs:\n  - ps\n  - --json\n", 2, "envoy ps "},
		{"Kubernetes compact block command and args", "deploy/a.yaml", "containers:\n  - command:\n      - envoy\n    args:\n      - ps\n", 3, "envoy ps "},
		{"multiline JSON command and args", "deploy/a.json", "{\"command\": [\n  \"envoy\"\n], \"args\": [\"ps\"]}", 2, "envoy ps "},
		{"unquoted YAML command path and args", "deploy/a.yaml", "command: [/usr/local/bin/envoy]\nargs: [ps]\n", 1, "envoy ps "},
		{"Compose entrypoint and command", "deploy/a.yaml", "services:\n  x:\n    entrypoint: envoy\n    command: ps --json\n", 3, "envoy ps "},
		{"TypeScript command and args", "src/a.ts", `await host.exec({ command: "envoy", args: ["ps", "--json"] })`, 1, "envoy ps "},
		{"unknown Makefile command", "Makefile", "who:\n\tenvoy whoami\n", 2, "envoy has no command whoami"},
		{"unknown GNUmakefile command", "GNUmakefile", "who:\n\tenvoy whoami\n", 2, "envoy has no command whoami"},
		{"unknown included make recipe", "rules.mk", "who:\n\tenvoy whoami\n", 2, "envoy has no command whoami"},
		{"unknown Justfile command", "Justfile", "who:\n    envoy whoami\n", 2, "envoy has no command whoami"},
		{"unknown Dockerfile command", "deploy/Dockerfile", "CMD envoy whoami\n", 1, "envoy has no command whoami"},
		{"unknown workflow run command", ".github/workflows/a.yaml", "jobs:\n  a:\n    steps:\n      - run: envoy whoami\n", 4, "envoy has no command whoami"},
		{"workflow run with words after --", ".github/workflows/a.yaml", "jobs:\n  a:\n    steps:\n      - run: envoy -- ps\n", 4, "envoy runs no command after --"},
		{"misspelt workflow block command", ".github/workflows/a.yaml", "jobs:\n  a:\n    steps:\n      - run: |\n          envoy sesion list\n", 5, "envoy has no command sesion"},
		{"misspelt sh -c argv command", "cmd/a/main.go", `cmd := exec.Command("sh", "-c", "envoy sesion list")`, 1, "envoy has no command sesion"},
		{"misspelt multiline sh -c argv command", "cmd/a/main.go", "cmd := exec.Command(\"sh\", \"-c\",\n\t\"envoy sesion list\")\n", 2, "envoy has no command sesion"},
		{"unknown sh -c command", "scripts/a.sh", "sh -c 'envoy whoami'\n", 1, "envoy has no command whoami"},
		{"unknown command in shell=True", "scripts/a.py", `subprocess.run("envoy whoami", shell=True)`, 1, "envoy has no command whoami"},
		{"unknown command before multiline shell=True", "scripts/a.py", "subprocess.run(\"envoy whoami\",\n    shell=True)\n", 1, "envoy has no command whoami"},
		{"unknown Bun shell command", "src/a.ts", "const out = await $`envoy whoami`.text()\n", 1, "envoy has no command whoami"},
		{"unknown flag after dot argument", "scripts/a.sh", "#!/bin/sh\nenvoy session list --dir . --bogus\n", 2, "envoy session list has no flag --bogus"},
		{"unknown flag after dot-dot argument", "scripts/a.sh", "#!/bin/sh\nenvoy session list --dir .. --bogus\n", 2, "envoy session list has no flag --bogus"},
		{"unknown first word with an argv flag", "src/a.ts", `spawn("envoy", ["whoami", "--json"])`, 1, "envoy has no command whoami"},
		{"old form in an unreleased fragment", "packages/x/.changes/unreleased/a.yaml", "body: Run `envoy ps --json` to list sessions.\n", 1, "envoy ps "},
		{"unknown nats command", "scripts/a.sh", "envoy nats --bogus\n", 1, "envoy has no command nats"},
		{"unknown census command", "docs/a.md", "Run `envoy census --bogus`.\n", 1, "envoy has no command census"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			at := filepath.Join(root, filepath.FromSlash(tc.path))
			if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(at, []byte(tc.text), 0o644); err != nil {
				t.Fatal(err)
			}
			scan, err := check.tree(root, []string{tc.path})
			if err != nil {
				t.Fatal(err)
			}
			if len(scan.forms) != 1 || scan.forms[0].path != tc.path || scan.forms[0].line != tc.line || !strings.HasPrefix(scan.forms[0].problem, tc.problem) {
				t.Fatalf("the check found %+v in %q, want one form at %s:%d: %s", scan.forms, tc.text, tc.path, tc.line, tc.problem)
			}
			for _, replacement := range scan.forms[0].replacements {
				if found := check.text("docs/remedy.md", []byte("Run `"+replacement+"`.\n")); len(found.forms) != 0 || found.texts != 1 {
					t.Errorf("the check read %d texts and found %+v in the new form %q, want one text and no form", found.texts, found.forms, replacement)
				}
			}
		})
	}
}

// TestTheFormCheckPassesCurrentForms holds texts that name envoy without running an old form, so
// the check passes them.
func TestTheFormCheckPassesCurrentForms(t *testing.T) {
	check := newFormCheck(migration)
	for _, tc := range []struct{ path, text string }{
		{"docs/example.md", "Read the holder with `envoy role view ops-lead --json`."},
		{"scripts/example.sh", "title=$(envoy session view \"$session\" --json 2>/dev/null | jq -r .title)"},
		{"scripts/example.sh", "envoy session send 11111111-1111-1111-1111-111111111111 --message-file - <body.txt"},
		{"src/example.ts", "[\"envoy\", \"topic\", \"publish\", topic, \"--message-file\", \"-\"]"},
		{"docs/example.md", "`envoy session list --limit=10 --all-machines`, `envoy topic unfollow --all` and `envoy help --json`"},
		{"scripts/example.sh", "envoy --version; envoy -h; envoy help session send"},
		{"docs/example.md", "The envoy nats keeper restored the stream; the envoy listener answered; an Envoy session sends."},
		{"scripts/example.sh", "cd packages/envoy && go -C packages/envoy test ./cmd/envoy/; ENVOY_URL=http://envoy:9020; envoy.json; envoy_send; claude-envoy-send"},
		{"docs/example.md", "the `envoy role` group and the `envoy session` commands"},
		{"cmd/example/main.go", "return fmt.Errorf(\"envoy config: %v\", err)"},
		{"cmd/example/main.go", "logger.Warn(\"envoy config\", \"error\", err)"},
		{"cmd/example/main.go", "sources := []string{\"envoy slack\", \"whatsapp\", \"ghostwispr\"}"},
		{"docs/example.md", "Each envoy session, whatever its state, has a title. The envoy session."},
		{"scripts/example.sh", "envoy session list --fields session_id,title --json"},
		{"docs/example.md", "Run `envoy topic publish t --message \"please --review this\"`."},
		{"cmd/example/main_test.go", "code := run(ctx, []string{\"record\", \"--namespace\", \"envoy\", \"--statefulset\", \"envoy-nats\"})"},
		{"cmd/example/main_test.go", "namespaces := []string{\"envoy\", \"dispatch\"}"},
		{"cmd/example/main_test.go", "bin := cmdtest.Build(t, \"envoy\", \"testhooks\")"},
		{"scripts/example.sh", "kubectl --namespace envoy config view --minify"},
		{"docs/example.md", "The listener logs envoy nats reconnected after a reconnect."},
		{"scripts/example.sh", "printf '%s\\n' \"envoy merge-state e2e: PASS\""},
		{"scripts/example.sh", "jq -r 'if .script then \"packages/envoy\" else .dir end'"},
		{"scripts/example.sh", `{ go -C "$script_dir/../../../envoy" build -o "$work/bin/listener" ./cmd/listener; }`},
		{"scripts/example.sh", "run_verdict \"$rc\" \\\n    \"envoy merge-state e2e: PASS\""},
		{"scripts/example.sh", "./bin/envoy session list --json"},
		{"go.mod", "require github.com/sjawhar/envoy v0.0.0"},
		{"scripts/example.sh", "readonly job_namespace=envoy\nkubectl -n \"$job_namespace\" get pods\n"},
		{"scripts/example.sh", "envoy_bin=${ENVOY_BIN:-envoy}\nif \"$envoy_bin\" session view \"$session\" --json; then :; fi\n"},
		{"scripts/example.sh", "envoy=$repo/packages/envoy\n(cd \"$envoy\" && go test ./cmd/envoy/)\n\"$envoy/scripts/check.sh\" --all\n"},
		{"scripts/a.sh", `kubectl --namespace "envoy" get --output=json`},
		{"cmd/example/main.go", "const SourceEnvoy Source = \"envoy\"\nvar sources = []Source{SourceEnvoy, SourceDispatch}\nfunc kind() (Source, error) { return SourceEnvoy, nil }\n"},
		{"docs/a.md", "An envoy operator can check the connection."},
		{"src/a.ts", `const components = ["envoy", "dispatch", "slack"];`},
		{"cmd/a/main.go", `exec.Command("kubectl", "--namespace", "envoy", "get", "--output=json")`},
		{"scripts/a.sh", "kubectl --namespace envoy get --output=json\n"},
		{"scripts/a.sh", "other-program --workdir ./tools/envoy inspect --json\n"},
		{"deploy/a.yaml", "values: [-i, envoy, get, --output=json]\n"},
		{"src/a.ts", `const data = "[\"-i\", \"envoy\", \"get\", \"--output=json\"]"`},
		{"scripts/a.py", `subprocess.run([shutil.which("envoy"), "unknown", "--flag"])`},
		{"scripts/example.py", "ENVOY = \"envoy\"\nsubprocess.run([ENVOY, \"session\", \"list\", \"--json\"])\n"},
	} {
		if found := check.text(tc.path, []byte(tc.text)); len(found.forms) != 0 {
			t.Errorf("the check found %+v in %q, a current form", found.forms, tc.text)
		}
	}
}

// TestTheFormCheckReadsTheMigrationTable shows that the old forms come from the table: without its
// ps row, the check reads envoy ps in a prose line as no command of envoy.
func TestTheFormCheckReadsTheMigrationTable(t *testing.T) {
	text := []byte("The script then calls envoy ps for the list.\n")
	if found := newFormCheck(migration).text("docs/example.md", text); len(found.forms) != 1 {
		t.Fatalf("with the table the check found %+v, want envoy ps", found.forms)
	}
	table := slices.DeleteFunc(slices.Clone(migration), func(row migrationRow) bool { return row.Command == "ps" })
	if found := newFormCheck(table).text("docs/example.md", text); len(found.forms) != 0 {
		t.Fatalf("without the ps row the check found %+v, want none", found.forms)
	}
}

// TestTheFormCheckSaysUnknownWhenItReadsNothing runs the check over an empty list, a tracked path it
// cannot read, and files with no envoy text.
func TestTheFormCheckSaysUnknownWhenItReadsNothing(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# Example\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		tracked []string
		want    string
	}{
		{nil, "UNKNOWN: the list of tracked files is empty"},
		{[]string{"README.md", "docs/gone.md"}, "UNKNOWN: the check could not read 1 tracked files"},
		{[]string{"README.md"}, "UNKNOWN: the check read 1 files and no envoy text"},
	} {
		if _, err := newFormCheck(migration).tree(root, tc.tracked); err == nil || !strings.HasPrefix(err.Error(), tc.want) {
			t.Errorf("the check of %v returned %v, want %s", tc.tracked, err, tc.want)
		}
	}
}

// TestAnExceptionExcusesOnlyItsOwnText holds notCommands to the text at the form's own column and
// to texts that are still there.
func TestAnExceptionExcusesOnlyItsOwnText(t *testing.T) {
	line := `log("envoy role lane: ..."); run("envoy ps")`
	forms := []textForm{
		{path: "a.go", line: 1, column: strings.Index(line, "envoy role"), text: "envoy role lane:", problem: "envoy role is retired"},
		{path: "a.go", line: 1, column: strings.Index(line, "envoy ps"), text: "envoy ps", problem: "envoy ps is retired"},
	}
	read := func(string) ([]byte, error) { return []byte(line), nil }
	left, unused := excused(forms, read, []notCommand{{"a.go", "envoy role lane:", "a log"}, {"b.go", "envoy ps", "gone"}})
	if len(left) != 1 || left[0].text != "envoy ps" || len(unused) != 1 || unused[0].path != "b.go" {
		t.Fatalf("excused left %+v and unused %+v, want envoy ps left and b.go unused", left, unused)
	}
}

// TestAnExceptionCountsOnlyUnreadPaths checks that a readable file cannot keep an unread exception alive.
func TestAnExceptionCountsOnlyUnreadPaths(t *testing.T) {
	root := t.TempDir()
	current := []byte("Run `envoy session list`.\n")
	if err := os.WriteFile(filepath.Join(root, "README.md"), current, 0o644); err != nil {
		t.Fatal(err)
	}
	path := "bazel/casecap/fragments/example.txt"
	at := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		t.Fatal(err)
	}
	check := newFormCheck(migration)
	tracked := []string{"README.md", path}
	scan, err := check.tree(root, tracked)
	if err != nil || !slices.Equal(scan.unreadCounts, []int{1, 0, 0}) {
		t.Fatalf("unread %s: exception counts %v, err %v; want [1 0 0] and no error", path, scan.unreadCounts, err)
	}
	if err := os.WriteFile(at, current, 0o644); err != nil {
		t.Fatal(err)
	}
	scan, err = check.tree(root, tracked)
	if err != nil || !slices.Equal(scan.unreadCounts, []int{0, 0, 0}) {
		t.Fatalf("readable %s: exception counts %v, err %v; want [0 0 0] and no error", path, scan.unreadCounts, err)
	}
}
