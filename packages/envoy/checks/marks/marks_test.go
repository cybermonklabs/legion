package marks

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	marksPackage = "internal/dispatch/marks/"
	testSupport  = "internal/dispatch/store/storetest/"
	seed         = "cmd/dispatch-seed/"
)

var written = []string{"user_agents"}

var writes = regexp.MustCompile(`(?i)\b(?:(?:insert\s+into|merge\s+into|update|delete\s+from)\s+(?:only\s+)?|truncate\b[^;]*?)(?:\bpublic\.)?\b(` +
	strings.Join(written, "|") + `)\b`)

// TestOnlyMarksWritesItsTables holds each statement that writes a person's mark to the package marks.
func TestOnlyMarksWritesItsTables(t *testing.T) {
	for _, sample := range []string{
		"insert into user_agents as held (login) values ($1)", "\n\tUPDATE ONLY public.user_agents set pinned_at = null",
		"with gone as (delete from user_agents where login = $1) select 1", "truncate issues, user_agents",
	} {
		if !writesMarks(t, "sample.go", "package sample\n\nconst statement = `"+sample+"`\n") {
			t.Errorf("the check passes over the write %q", sample)
		}
	}
	for _, sample := range []string{"select read_through from user_agents", "select 1 from user_agents for no key update of user_agents"} {
		if writesMarks(t, "sample.go", "package sample\n\nconst statement = `"+sample+"`\n") {
			t.Errorf("the check takes %q for a write", sample)
		}
	}
	eachProgramFile(t, func(name, source string) {
		if strings.HasPrefix(name, marksPackage) || strings.HasPrefix(name, testSupport) || strings.HasPrefix(name, seed) {
			return
		}
		if writesMarks(t, name, source) {
			t.Errorf("%s writes a table of the package %s: call a function of that package", name, marksPackage)
		}
	})
}

const agentMarksEvent = "user_agent_state.updated"

var (
	oldAgentMarks = regexp.MustCompile(`\buser_agent_(?:read|state|pin)\b`)
	stillNamed    = map[string]string{
		"cmd/dispatch-seed/inbox_reader.go":                      "writes the seed of the Inbox",
		"internal/dispatch/api/core/unread_replies.go":           "reads the marks",
		"internal/dispatch/api/inbox/inbox_read.go":              "reads the marks",
		"internal/dispatch/api/inbox/state.go":                   "reads and writes the marks",
		"internal/dispatch/inbox/inboxsql/agents.go":             "reads the marks",
		"internal/dispatch/store/row_security_classes.go":        "says whose rows the tables hold while they stand",
		"internal/dispatch/store/row_security_content.go":        "says whose rows the tables hold while they stand",
		"internal/dispatch/store/storetest/agent_marks.go":       "compares them with user_agents",
		"internal/dispatch/store/storetest/listseed/listseed.go": "writes the seed of the lists",
	}
)

// TestTheProgramNamesNoOldTableOfAgentMarks keeps the program off the tables that user_agents replaces, so that a later
// release can drop them.
func TestTheProgramNamesNoOldTableOfAgentMarks(t *testing.T) {
	if !namesOldAgentMarks("delete from user_agent_pin") || namesOldAgentMarks(`"`+agentMarksEvent+`"`) {
		t.Error("the check passes over a name of an old table, or takes the event for one")
	}
	named := map[string]bool{}
	eachProgramFile(t, func(name, source string) {
		if !namesOldAgentMarks(source) {
			return
		}
		named[name] = true
		if stillNamed[name] == "" {
			t.Errorf("%s names user_agent_read, user_agent_state or user_agent_pin: take the mark from user_agents", name)
		}
	})
	for _, name := range slices.Sorted(maps.Keys(stillNamed)) {
		if !named[name] {
			t.Errorf("%s names none of the three tables, so take it out of stillNamed", name)
		}
	}
}

func namesOldAgentMarks(source string) bool {
	return oldAgentMarks.MatchString(strings.ReplaceAll(source, agentMarksEvent, ""))
}

func writesMarks(t *testing.T, name, source string) bool {
	t.Helper()
	if !slices.ContainsFunc(written, func(table string) bool { return strings.Contains(source, table) }) {
		return false
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	found := false
	ast.Inspect(file, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING {
			return true
		}
		text, err := strconv.Unquote(literal.Value)
		if err != nil {
			t.Fatalf("read the text %s of %s: %v", literal.Value, name, err)
		}
		found = found || writes.MatchString(text)
		return true
	})
	return found
}

func eachProgramFile(t *testing.T, visit func(name, source string)) {
	t.Helper()
	files := 0
	for root, below := range map[string]string{"../..": "", "../../../../dispatch/internal": "internal/dispatch"} {
		err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() && entry.Name() == "node_modules" {
				return filepath.SkipDir
			}
			if entry.IsDir() || !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
				return nil
			}
			name, err := filepath.Rel(root, file)
			if err != nil {
				return err
			}
			source, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			files++
			visit(path.Join(below, filepath.ToSlash(name)), string(source))
			return nil
		})
		if err != nil {
			t.Fatalf("read the Go files of %s: %v", root, err)
		}
	}
	if files == 0 {
		t.Fatal("no Go file found")
	}
}
