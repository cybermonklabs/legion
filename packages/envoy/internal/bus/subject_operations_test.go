package bus

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// subjectOperations are the operations on one subject of a stream: its two leader reads and the
// id-less conditional writes.
var subjectOperations = []string{"LastBySubject", "NextBySubject", "PublishIfLastSubjectSequence", "PublishIfLastSubjectAndStreamSequence"}

// conditionalWrites are the id-less conditional writes: PublishIfLastSubjectSequence, and its form
// that also holds the stream's last sequence.
var conditionalWrites = []string{"PublishIfLastSubjectSequence", "PublishIfLastSubjectAndStreamSequence"}

// conditionalRecords are the records the id-less conditional writes are for: each is fenced on the
// last sequence of its subject and carries no publication id. A transfer key's state is none of
// them, nor is any other key-value value that carries no Nats-TTL: those writes are the key-value
// operations, compare-and-set on the key's own revision.
var conditionalRecords = []string{
	"fan-out fence",
	"fan-out authority",
	"fan-out pass",
	"fan-out context-state",
	"fan-out retirement-request",
	"catch-up context",
	"catch-up dead-letter",
	"catch-up sender-budget",
	"collector Nats-TTL deletion marker",
	"transfer-key Nats-TTL deletion marker",
}

// conditionalWriter is a function that uses an id-less conditional write: its package's directory
// under the module's root, its name as conditionalFunction writes it, and the record of
// conditionalRecords it writes.
type conditionalWriter struct {
	dir, function, record string
}

// conditionalWriters are the functions that use an id-less conditional write. A change that adds
// a function writing one of conditionalRecords through one adds the function here, with its
// record.
var conditionalWriters = []conditionalWriter{
	{"internal/catchup", "(*Service).storeDeadLetter", "catch-up dead-letter"},
	{"internal/catchup", "(*collection).deleteKey", "collector Nats-TTL deletion marker"},
	{"internal/catchup", "(*collection).removeHead", "collector Nats-TTL deletion marker"},
	{"internal/senderbudget", "(*Budget).write", "catch-up sender-budget"},
}

// Each operation on one subject of a stream has one form: one declaration among the module's
// non-test Go files, a method of *Client in internal/bus whose parameters and results name no type
// of a package of github.com/nats-io, directly or through an alias declared in internal/bus. A
// second declaration, such as a service's own read that takes a jetstream.JetStream, is a second
// form of the operation, and fails.
func TestEachSubjectOperationHasOneForm(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	source, err := readSubjectSource(root)
	if err != nil {
		t.Fatalf("read the module's Go files under %s: %v", root, err)
	}
	if source.files == 0 {
		t.Fatalf("UNKNOWN: read no non-test Go file outside internal/bus under %s", root)
	}
	for _, op := range subjectOperations {
		for _, d := range source.declarations[op] {
			t.Logf("%s: %s is declared in %s with the receiver %q", d.at, op, d.dir, d.receiver)
		}
	}
	t.Logf("%d non-test Go files read outside internal/bus", source.files)
	for _, problem := range source.formProblems() {
		t.Error(problem)
	}
}

// Every use of an id-less conditional write among the module's non-test Go files, a call or a
// method value, is in a function of conditionalWriters, which names the record it writes; a use
// anywhere else fails, whatever its package. The boundary lint lets the packages of those records
// call the write, and only this test tells a function of such a package that writes another
// record, a transfer key's state say, from one that writes its own. An entry whose function makes
// no such use is logged, not failed: the tree may not hold that caller yet.
func TestTheConditionalWriteHasOnlyItsNamedCallers(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	source, err := readSubjectSource(root)
	if err != nil {
		t.Fatalf("read the module's Go files under %s: %v", root, err)
	}
	if source.files == 0 {
		t.Fatalf("UNKNOWN: read no non-test Go file outside internal/bus under %s", root)
	}
	for _, problem := range source.callerProblems(t.Logf) {
		t.Error(problem)
	}
}

// subjectSource is what readSubjectSource read of the non-test Go files under a module's root.
type subjectSource struct {
	files        int                             // the files read outside internal/bus
	declarations map[string][]subjectDeclaration // each declaration of a subject operation, by its name
	writes       []conditionalWrite              // each use of an id-less conditional write
	aliases      map[string]subjectAlias         // the type aliases internal/bus declares, by name
}

// subjectDeclaration is one function or method declared with the name of a subject operation.
type subjectDeclaration struct {
	at       string // file:line under the root
	dir      string // its package's directory under the root
	receiver string // its receiver's type (*Client), or "" for a function
	fn       *ast.FuncType
	imports  map[string]string // the import names of its file, to their paths
}

// conditionalWrite is one use of an id-less conditional write, by the write's name.
type conditionalWrite struct {
	at, dir, function, write string
}

// subjectAlias is a type alias's right-hand side and the import names of its file.
type subjectAlias struct {
	expr    ast.Expr
	imports map[string]string
}

// readSubjectSource reads every non-test Go file under root, the directory of a module's go.mod,
// as the go command's ./... does: testdata, vendor and node_modules, a directory whose name starts
// with . or _, and a nested module are left out. It parses each file of internal/bus, for its
// type aliases, and each other file that names a subject operation.
func readSubjectSource(root string) (*subjectSource, error) {
	s := &subjectSource{declarations: map[string][]subjectDeclaration{}, aliases: map[string]subjectAlias{}}
	err := filepath.WalkDir(root, func(walked string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if walked == root {
				return nil
			}
			if name == "testdata" || name == "vendor" || name == "node_modules" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(walked, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, walked)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		dir := path.Dir(rel)
		src, err := os.ReadFile(walked)
		if err != nil {
			return err
		}
		inBus := dir == "internal/bus"
		if !inBus {
			s.files++
			if !slices.ContainsFunc(subjectOperations, func(op string) bool { return bytes.Contains(src, []byte(op)) }) {
				return nil
			}
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, rel, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		s.read(fset, dir, file, inBus)
		return nil
	})
	return s, err
}

// read adds file's declarations of the subject operations, its uses of the conditional write and,
// in internal/bus, its type aliases.
func (s *subjectSource) read(fset *token.FileSet, dir string, file *ast.File, inBus bool) {
	imports := subjectImports(file)
	if inBus {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.TYPE {
				continue
			}
			for _, spec := range gen.Specs {
				if spec := spec.(*ast.TypeSpec); spec.Assign.IsValid() {
					s.aliases[spec.Name.Name] = subjectAlias{expr: spec.Type, imports: imports}
				}
			}
		}
	}
	for _, decl := range file.Decls {
		fn, _ := decl.(*ast.FuncDecl)
		if fn != nil && slices.Contains(subjectOperations, fn.Name.Name) {
			receiver := ""
			if fn.Recv != nil && len(fn.Recv.List) == 1 {
				receiver = subjectReceiver(fn.Recv.List[0].Type)
			}
			s.declarations[fn.Name.Name] = append(s.declarations[fn.Name.Name], subjectDeclaration{
				at: subjectAt(fset, fn.Pos()), dir: dir, receiver: receiver, fn: fn.Type, imports: imports,
			})
		}
		function := conditionalFunction(fn)
		ast.Inspect(decl, func(node ast.Node) bool {
			if selector, ok := node.(*ast.SelectorExpr); ok && slices.Contains(conditionalWrites, selector.Sel.Name) {
				s.writes = append(s.writes, conditionalWrite{at: subjectAt(fset, selector.Sel.Pos()), dir: dir, function: function, write: selector.Sel.Name})
			}
			return true
		})
	}
}

// formProblems names each subject operation that is declared other than once, or other than as a
// method of *Client in internal/bus, or whose signature names a type of a package of
// github.com/nats-io.
func (s *subjectSource) formProblems() []string {
	var problems []string
	for _, op := range subjectOperations {
		declarations := s.declarations[op]
		switch len(declarations) {
		case 0:
			problems = append(problems, fmt.Sprintf("%s is declared in no non-test Go file of the module: it is a method of *Client in internal/bus", op))
		case 1:
		default:
			var at []string
			for _, d := range declarations {
				at = append(at, d.at)
			}
			problems = append(problems, fmt.Sprintf("%s is declared %d times (%s): an operation on one subject has one form, a method of *Client in internal/bus", op, len(declarations), strings.Join(at, ", ")))
		}
		for _, d := range declarations {
			if d.dir != "internal/bus" || d.receiver != "*Client" {
				problems = append(problems, fmt.Sprintf("%s: %s is declared in %s with the receiver %q, not as a method of *Client in internal/bus", d.at, op, d.dir, d.receiver))
			}
			if named := s.natsTypes(d.fn, d.imports); len(named) > 0 {
				problems = append(problems, fmt.Sprintf("%s: %s's signature names %s, of a package of github.com/nats-io: it takes and answers bus types alone", d.at, op, strings.Join(named, ", ")))
			}
		}
	}
	return problems
}

// callerProblems names each use of an id-less conditional write that no entry of
// conditionalWriters holds, and each entry whose record is none of conditionalRecords. It logs
// each use an entry holds, with its record, and each entry with no use.
func (s *subjectSource) callerProblems(logf func(format string, args ...any)) []string {
	var problems []string
	for _, w := range conditionalWriters {
		if !slices.Contains(conditionalRecords, w.record) {
			problems = append(problems, fmt.Sprintf("conditionalWriters names %s in %s as writing a %q record, which is none of the records the id-less conditional writes are for (%s)", w.function, w.dir, w.record, strings.Join(conditionalRecords, "; ")))
		}
	}
	used := map[conditionalWriter]bool{}
	for _, write := range s.writes {
		i := slices.IndexFunc(conditionalWriters, func(w conditionalWriter) bool { return w.dir == write.dir && w.function == write.function })
		if i < 0 {
			function := write.function
			if function == "" {
				function = "a package-level declaration"
			}
			problems = append(problems, fmt.Sprintf("%s: %s in %s uses %s, and conditionalWriters names no record it writes: only %s records go through the id-less conditional writes, and the change that adds a function writing one adds it there with its record", write.at, function, write.dir, write.write, strings.Join(conditionalRecords, ", ")))
			continue
		}
		used[conditionalWriters[i]] = true
		logf("%s: %s in %s writes a %s record through %s", write.at, write.function, write.dir, conditionalWriters[i].record, write.write)
	}
	for _, w := range conditionalWriters {
		if !used[w] {
			logf("conditionalWriters names %s in %s, which uses no id-less conditional write in this tree", w.function, w.dir)
		}
	}
	return problems
}

// natsTypes names each type of a package of github.com/nats-io that fn's type parameters,
// parameters and results name, through the type aliases of internal/bus too, by its import path.
func (s *subjectSource) natsTypes(fn *ast.FuncType, imports map[string]string) []string {
	var named []string
	followed := map[string]bool{}
	var visit func(expr ast.Expr, imports map[string]string)
	visit = func(expr ast.Expr, imports map[string]string) {
		ast.Inspect(expr, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.SelectorExpr:
				if pkg, ok := node.X.(*ast.Ident); ok {
					if imported := imports[pkg.Name]; strings.HasPrefix(imported, "github.com/nats-io/") {
						named = append(named, imported+"."+node.Sel.Name)
					}
					return false
				}
			case *ast.Ident:
				if alias, ok := s.aliases[node.Name]; ok && !followed[node.Name] {
					followed[node.Name] = true
					visit(alias.expr, alias.imports)
				}
			}
			return true
		})
	}
	if imported := imports["."]; strings.HasPrefix(imported, "github.com/nats-io/") {
		named = append(named, imported+" (a dot import, whose types no name qualifies)")
	}
	for _, list := range []*ast.FieldList{fn.TypeParams, fn.Params, fn.Results} {
		if list == nil {
			continue
		}
		for _, field := range list.List {
			visit(field.Type, imports)
		}
	}
	return named
}

// subjectImports maps each name file imports a package under to its path: the name the import
// gives, or the package's own, which for a path of github.com/nats-io is its last element less a
// .go suffix, or the element before a major version (github.com/nats-io/jwt/v2 is jwt).
func subjectImports(file *ast.File) map[string]string {
	names := map[string]string{}
	for _, spec := range file.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		elements := strings.Split(imported, "/")
		name := elements[len(elements)-1]
		if len(elements) > 1 && len(name) > 1 && name[0] == 'v' && strings.Trim(name[1:], "0123456789") == "" {
			name = elements[len(elements)-2]
		}
		name = strings.TrimSuffix(name, ".go")
		if spec.Name != nil {
			name = spec.Name.Name
		}
		names[name] = imported
	}
	return names
}

// subjectReceiver writes a method's receiver type as declared, its type parameters left out:
// *Client.
func subjectReceiver(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.StarExpr:
		return "*" + subjectReceiver(expr.X)
	case *ast.IndexExpr:
		return subjectReceiver(expr.X)
	case *ast.IndexListExpr:
		return subjectReceiver(expr.X)
	case *ast.Ident:
		return expr.Name
	}
	return fmt.Sprintf("%T", expr)
}

// conditionalFunction names the function declaration a use stands in, as conditionalWriters
// names it: writeRecord, or (*Service).writeRecord for a method; "" outside any function.
func conditionalFunction(fn *ast.FuncDecl) string {
	if fn == nil {
		return ""
	}
	if fn.Recv == nil || len(fn.Recv.List) != 1 {
		return fn.Name.Name
	}
	return "(" + subjectReceiver(fn.Recv.List[0].Type) + ")." + fn.Name.Name
}

// subjectAt is a node's file and line, as parsed under the root.
func subjectAt(fset *token.FileSet, pos token.Pos) string {
	p := fset.Position(pos)
	return p.Filename + ":" + strconv.Itoa(p.Line)
}
