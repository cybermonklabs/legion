package marks

import (
	"bytes"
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

const marksDir = "internal/dispatch/marks/"

var written = []string{"user_threads", "user_issue_state", "user_document_reads"}

var writersOutside = map[string]string{}

var usesWithoutAPart = map[string]string{}

var seedsAndTestSupport = []string{
	"cmd/dispatch-seed",
	"internal/dispatch/api/apitest",
	"internal/dispatch/store/storetest",
}

var (
	writeOfATable = regexp.MustCompile(`(?i)\b(?:insert\s+into|merge\s+into|update|delete\s+from|truncate(?:\s+table)?)\s+(?:only\s+)?(?:public\.)?"?(` +
		strings.Join(written, "|") + `)\b`)
	nameOfThreads = regexp.MustCompile(`\buser_threads\b`)
)

func TestOnlyMarksWritesItsTables(t *testing.T) {
	found := map[string]string{}
	for _, text := range textsOfDispatch(t) {
		if table := text.writes(); table != "" && !strings.HasPrefix(text.place, marksDir) {
			found[text.place] = table
		}
	}
	for _, place := range slices.Sorted(maps.Keys(found)) {
		if writersOutside[place] == "" {
			t.Errorf("%s writes %s: give the write a function in internal/dispatch/marks, the only package that writes this table", place, found[place])
		}
	}
	for _, place := range slices.Sorted(maps.Keys(writersOutside)) {
		if found[place] == "" {
			t.Errorf("%s writes none of %s any more: take it out of writersOutside", place, strings.Join(written, ", "))
		}
	}
}

func TestEachReadOfThreadsAsksForAPart(t *testing.T) {
	found := map[string]bool{}
	for _, text := range textsOfDispatch(t) {
		if text.namesThreads() && !text.asksForAPart {
			found[text.place] = true
		}
	}
	for _, place := range slices.Sorted(maps.Keys(found)) {
		if usesWithoutAPart[place] == "" {
			t.Errorf("%s names user_threads without store.ProjectThreadPartSQL: a row there can hold a snooze alone, which gives its person no part in the thread. Ask for a part, or list the place with the reason why it needs none", place)
		}
	}
	for _, place := range slices.Sorted(maps.Keys(usesWithoutAPart)) {
		if !found[place] {
			t.Errorf("%s does not name user_threads without store.ProjectThreadPartSQL any more: take it out of usesWithoutAPart", place)
		}
	}
}

func TestTheScansFindAWriteAndAReadWithoutAPart(t *testing.T) {
	texts := textsOf(t, "sample.go", []byte(`package sample

const table = "user_threads"

var joined = "insert into " + "user_issue_state (login) values ($1)"

var (
	first, second = "select 1", `+"`select 1\n\tfrom user_threads t where t.login = $1`"+`
)

func (s *Server) clear() { s.exec("delete from user_document_reads where login = $1") }

func part() string {
	return "select 1 from user_threads t where " + store.ProjectThreadPartSQL("t")
}

func named() string { return fmt.Sprintf("select 1 where %s", store.ProjectThreadPartSQL("user_threads")) }

func other() string { return "select user_threads_login($1) from user_threads_kept for update" }
`))
	writes, reads := map[string]string{}, []string{}
	for _, text := range texts {
		if table := text.writes(); table != "" {
			writes[text.place] = table
		}
		if text.namesThreads() && !text.asksForAPart {
			reads = append(reads, text.place)
		}
	}
	if want := map[string]string{"sample.go, joined": "user_issue_state", "sample.go, Server.clear": "user_document_reads"}; !maps.Equal(writes, want) {
		t.Errorf("the scan finds the writes %v: want %v", writes, want)
	}
	if want := []string{"sample.go, table", "sample.go, first, second"}; !slices.Equal(reads, want) {
		t.Errorf("the scan finds the reads %v: want %v", reads, want)
	}
}

type text struct {
	place, words string
	asksForAPart bool
}

func (text text) namesThreads() bool { return nameOfThreads.MatchString(text.words) }

func (text text) writes() string {
	if write := writeOfATable.FindStringSubmatch(text.words); write != nil {
		return write[1]
	}
	return ""
}

func textsOfDispatch(t *testing.T) []text {
	t.Helper()
	var texts []text
	for root, below := range map[string]string{"../..": "", "../../../../dispatch/internal": "internal/dispatch"} {
		err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name, err := filepath.Rel(root, file)
			if err != nil {
				return err
			}
			name = path.Join(below, filepath.ToSlash(name))
			if entry.IsDir() && (slices.Contains(seedsAndTestSupport, name) || entry.Name() == "node_modules") {
				return filepath.SkipDir
			}
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				return nil
			}
			source, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			texts = append(texts, textsOf(t, name, source)...)
			return nil
		})
		if err != nil {
			t.Fatalf("read the Go files of %s: %v", root, err)
		}
	}
	return texts
}

func textsOf(t *testing.T, name string, source []byte) []text {
	t.Helper()
	if !slices.ContainsFunc(written, func(table string) bool { return bytes.Contains(source, []byte(table)) }) {
		return nil
	}
	file, err := parser.ParseFile(token.NewFileSet(), name, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	var texts []text
	for _, declaration := range file.Decls {
		switch declaration := declaration.(type) {
		case *ast.FuncDecl:
			if declaration.Body != nil {
				texts = append(texts, textsWithin(t, name+", "+functionName(declaration), declaration.Body)...)
			}
		case *ast.GenDecl:
			for _, spec := range declaration.Specs {
				if spec, ok := spec.(*ast.ValueSpec); ok {
					names := make([]string, len(spec.Names))
					for index, name := range spec.Names {
						names[index] = name.Name
					}
					texts = append(texts, textsWithin(t, name+", "+strings.Join(names, ", "), spec)...)
				}
			}
		}
	}
	return texts
}

func textsWithin(t *testing.T, place string, within ast.Node) []text {
	t.Helper()
	var texts []text
	ast.Inspect(within, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.BinaryExpr:
			if node.Op != token.ADD {
				return true
			}
		case *ast.BasicLit:
			if node.Kind != token.STRING {
				return true
			}
		case *ast.CallExpr:
			return !isPartCall(node)
		default:
			return true
		}
		found := text{place: place}
		ast.Inspect(node, func(part ast.Node) bool {
			switch part := part.(type) {
			case *ast.CallExpr:
				found.asksForAPart = found.asksForAPart || isPartCall(part)
			case *ast.Ident:
				found.words += " … "
			case *ast.BasicLit:
				if part.Kind == token.STRING {
					words, err := strconv.Unquote(part.Value)
					if err != nil {
						t.Fatalf("%s: read %s: %v", place, part.Value, err)
					}
					found.words += words
				}
			}
			return true
		})
		texts = append(texts, found)
		return false
	})
	return texts
}

func isPartCall(call *ast.CallExpr) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	return ok && selector.Sel.Name == "ProjectThreadPartSQL"
}

func functionName(function *ast.FuncDecl) string {
	if function.Recv == nil {
		return function.Name.Name
	}
	receiver := function.Recv.List[0].Type
	if pointer, ok := receiver.(*ast.StarExpr); ok {
		receiver = pointer.X
	}
	if named, ok := receiver.(*ast.Ident); ok {
		return named.Name + "." + function.Name.Name
	}
	return function.Name.Name
}
