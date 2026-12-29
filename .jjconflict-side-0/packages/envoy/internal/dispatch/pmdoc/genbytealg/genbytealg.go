// Package genbytealg generates the overlay that pmdoc's counted test build compiles with, from the
// GOROOT that build compiles with: buildCounted writes it outside Bazel, and the command
// genbytealg/cmd in the Bazel action that builds pmdoc_counted_binary.
//
// For each search internal/bytealg writes in assembly on amd64 and arm64, for Compare and the
// runtime's cmpstring, and for SHA-256's block, the overlay builds the Go form instead, and each
// adds the bytes it read to a count. It refuses an internal/bytealg with a file or a function it
// has no rule for, such as a new assembly search: the count would not see a search there.
//
// The overlay also counts the builtins' work where the compiler sends it: the bytes copy and
// append move (runtime.memmove), the bytes == inspects up to the first word that differs
// (runtime.memequal, in Go), the bytes clear zeroes (runtime.memclrNoHeapPointers), the groups,
// slots and calls of each map operation, array and struct visits while checking keys, and each
// byte the runtime map hasher hashes, once, whether a map, sync.Map, hash/maphash or another
// caller reaches it. Rehashing held keys during map growth counts at the same hash leaves.
// Each count is a field of the goroutine that does the work, which only that goroutine starts,
// reads and stops; the runtime's own copies and zeroing for allocation, growth, collection and
// profiling go to entries that count nothing. Allocated bytes bound table storage allocation
// and copying, not hashing. The exact nil append that allocates bytes.growSlice's buffer also
// runs in that allocation path; its subsequent copy and explicit clears stay counted.
//
// Runtime hash adapters must keep the known shape that reaches one memHash leaf per call;
// the overlay refuses unknown shapes to prevent missing or doubled charges. The zero and NaN
// branches of runtime.f32hash and runtime.f64hash bypass those leaves, so shape-checked hooks
// charge their widths there. Their default branches already reach memhash and count there.
//
// An uninstrumented internal/coverage/cfile reader measures process-wide standard-library
// statement growth inside the operation window. It prepares metadata, weights, package IDs and
// counter sections before allocation and builtin counting starts.
//
// Selected native compute entries in nine source-inventoried families have process-wide
// invocation and in-flight guards. A measured window refuses any entry without work
// accounting; the native declarations, implementations and their pragmas stay intact.
//
// It also adds to pmdoc's tests the standard-library packages that pmdoc and each package it
// builds with import, and those each standard-library package of its build imports, as go list
// reads them in the same build. The tests hold the packages whose statements they count to that
// list.
package genbytealg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/format"
	"go/parser"
	"go/printer"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

var countedArchitectures = []string{"amd64", "arm64"}

var countedFamilies = []string{"indexbyte", "count", "index", "compare"}

var uncountedFamilies = []string{"equal"}

var goFiles = []string{"bytealg.go", "lastindexbyte_generic.go"}

var otherArchitectures = []string{"386", "arm", "loong64", "mips64x", "mipsx", "ppc64x", "riscv64", "s390x", "wasm"}

var xForms = map[string][]string{
	"mips64x": {"mips64", "mips64le"},
	"mipsx":   {"mips", "mipsle"},
	"ppc64x":  {"ppc64", "ppc64le"},
}

type reading int

const (
	throughByte reading = iota
	throughSeparator
	backToMatch
	everyByte
	throughDifference
)

func (r reading) readsAnswer() bool {
	return r == throughByte || r == throughSeparator || r == backToMatch
}

var wrapped = []struct {
	file, name string
	reads      reading
}{
	{"indexbyte_generic.go", "IndexByte", throughByte},
	{"indexbyte_generic.go", "IndexByteString", throughByte},
	{"count_generic.go", "Count", everyByte},
	{"count_generic.go", "CountString", everyByte},
	{"lastindexbyte_generic.go", "LastIndexByte", backToMatch},
	{"lastindexbyte_generic.go", "LastIndexByteString", backToMatch},
	{"bytealg.go", "IndexRabinKarp", throughSeparator},
	{"bytealg.go", "LastIndexRabinKarp", backToMatch},
	{"compare_generic.go", "Compare", throughDifference},
	{"compare_generic.go", "runtime_cmpstring", throughDifference},
}

var unwrapped = []string{
	"CompareString", "abigen_runtime_cmpstring",
	"Equal", "abigen_runtime_memequal", "abigen_runtime_memequal_varlen",
	"hashStr", "hashStrRev", "MakeNoZero",
	"Index", "IndexString", "Cutover", "init", "countGeneric", "countGenericString",
}

const countedFile = "counted.go"

const countedSource = `package bytealg

import "unsafe"

//go:linkname searched runtime.pmdocCountedSearch
func searched(n uintptr)

func countForward(length, found, match int) {
	if found < 0 {
		searched(uintptr(length))
		return
	}
	searched(uintptr(found + match))
}

func countBackward(length, found int) {
	if found < 0 {
		searched(uintptr(length))
		return
	}
	searched(uintptr(length - found))
}

func countAll(length int) {
	searched(uintptr(length))
}

func countCompared(a, b string) {
	n := min(len(a), len(b))
	read := 0
	for read < n && a[read] == b[read] {
		read++
	}
	if read < n {
		read++
	}
	searched(uintptr(read))
}

// countComparedBytes is countCompared for Compare, whose Go form reads nothing of two slices that
// begin at the same byte.
func countComparedBytes(a, b []byte) {
	if len(a) == 0 || len(b) == 0 || &a[0] == &b[0] {
		return
	}
	countCompared(unsafe.String(&a[0], len(a)), unsafe.String(&b[0], len(b)))
}
`

type bytealgOverlay struct {
	files   map[string][]byte
	removed []string
}

func generate(dir string) (bytealgOverlay, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return bytealgOverlay{}, err
	}
	sources := map[string][]byte{}
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		info, err := os.Stat(path)
		if err != nil {
			return bytealgOverlay{}, err
		}
		if !info.Mode().IsRegular() {
			return bytealgOverlay{}, fmt.Errorf("%s holds %s, which is not a regular file", dir, entry.Name())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return bytealgOverlay{}, err
		}
		sources[entry.Name()] = data
	}
	if _, ok := sources[countedFile]; ok {
		return bytealgOverlay{}, fmt.Errorf("%s already holds %s, the file the overlay adds", dir, countedFile)
	}
	if err := checkLayout(sources); err != nil {
		return bytealgOverlay{}, fmt.Errorf("%s: %w", dir, err)
	}
	var overlay bytealgOverlay
	edited := map[string][]byte{}
	read := func(name string) ([]byte, error) {
		if data, ok := edited[name]; ok {
			return data, nil
		}
		if data, ok := sources[name]; ok {
			return data, nil
		}
		return nil, fmt.Errorf("%s has no %s, which the overlay changes", dir, name)
	}
	for _, family := range countedFamilies {
		for name, change := range map[string]func(constraint.Expr) constraint.Expr{
			family + "_generic.go": widen,
			family + "_native.go":  narrow,
		} {
			data, err := read(name)
			if err != nil {
				return bytealgOverlay{}, err
			}
			if edited[name], err = retag(data, change); err != nil {
				return bytealgOverlay{}, fmt.Errorf("%s: %w", name, err)
			}
		}
		for _, arch := range countedArchitectures {
			for _, extension := range []string{".s", ".go"} {
				name := family + "_" + arch + extension
				if _, ok := sources[name]; ok {
					overlay.removed = append(overlay.removed, name)
				}
			}
		}
	}
	slices.Sort(overlay.removed)
	for _, search := range wrapped {
		data, err := read(search.file)
		if err != nil {
			return bytealgOverlay{}, err
		}
		if edited[search.file], err = wrap(data, search.name, search.reads); err != nil {
			return bytealgOverlay{}, fmt.Errorf("%s: %w", search.file, err)
		}
	}
	edited[countedFile] = []byte(countedSource)
	overlay.files = map[string][]byte{}
	for name, data := range edited {
		header := "// Code generated by genbytealg. DO NOT EDIT.\n\n"
		if _, ok := sources[name]; ok {
			header = fmt.Sprintf("// Code generated by genbytealg from internal/bytealg/%s. DO NOT EDIT.\n\n", name)
		}
		formatted, err := format.Source(append([]byte(header), data...))
		if err != nil {
			return bytealgOverlay{}, fmt.Errorf("%s: %w", name, err)
		}
		overlay.files[name] = formatted
	}
	return overlay, nil
}

const reader = "testdata/bytealgcount/counted_std_search_test.go"

const importsFile = "counted_std_imports_test.go"

// Write prepares a private GOROOT beside path and writes go's overlay JSON at path for pmdoc's
// added tests. The cover subprocess reads GOROOT files directly, so every generated SDK source
// must exist in that private root rather than only in the overlay.
func Write(ctx context.Context, root, pmdoc, path string) error {
	bytealg := filepath.Join(root, "src", "internal", "bytealg")
	overlay, err := generate(bytealg)
	if err != nil {
		return err
	}
	imports, native, err := listImports(ctx, root, pmdoc)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	replace := map[string]string{filepath.Join(pmdoc, filepath.Base(reader)): filepath.Join(pmdoc, reader)}
	add := func(name string, content []byte, replaced string) error {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			return err
		}
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, content, 0o644); err != nil {
			return err
		}
		replace[replaced] = file
		return nil
	}
	sources := map[string][]byte{}
	for name, content := range overlay.files {
		sources[filepath.Join("src", "internal", "bytealg", name)] = content
	}
	for _, generate := range []func(string) (map[string][]byte, error){runtimeOverlay, bytesOverlay, coverageOverlay, sha256Overlay} {
		files, err := generate(root)
		if err != nil {
			return err
		}
		for name, content := range files {
			sources[filepath.Join("src", name)] = content
		}
	}
	for name, content := range native {
		if _, exists := sources[filepath.Join("src", name)]; exists {
			return fmt.Errorf("selected native guard overlaps an existing overlay at %s", name)
		}
		sources[filepath.Join("src", name)] = content
	}
	if err := add(importsFile, imports, filepath.Join(pmdoc, importsFile)); err != nil {
		return err
	}
	for _, name := range overlay.removed {
		sources[filepath.Join("src", "internal", "bytealg", name)] = nil
	}
	if err := writeGOROOT(root, GOROOT(path), sources); err != nil {
		return err
	}
	encoded, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return err
	}
	return os.WriteFile(path, encoded, 0o644)
}

func listImports(ctx context.Context, root, pmdoc string) ([]byte, map[string][]byte, error) {
	list := exec.CommandContext(ctx, filepath.Join(root, "bin", "go"), "list", "-race=false", "-deps",
		"-json=ImportPath,Name,Dir,Standard,Imports,GoFiles,CgoFiles,SFiles,CFiles,CXXFiles,MFiles,HFiles,FFiles,SwigFiles,SwigCXXFiles,SysoFiles,EmbedFiles", ".")
	list.Dir = pmdoc
	list.Env = append(os.Environ(), "GOROOT="+root, "GOTOOLCHAIN=local")
	var stderr bytes.Buffer
	list.Stderr = &stderr
	out, err := list.Output()
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w\n%s", list, err, stderr.Bytes())
	}
	var packages []listedPackage
	standard := map[string]bool{}
	for decoder := json.NewDecoder(bytes.NewReader(out)); decoder.More(); {
		var next listedPackage
		if err := decoder.Decode(&next); err != nil {
			return nil, nil, fmt.Errorf("read %s: %w", list, err)
		}
		packages = append(packages, next)
		standard[next.ImportPath] = next.Standard
	}
	if len(packages) == 0 {
		return nil, nil, errors.New(list.String() + " listed no package")
	}
	listedRoot := packages[len(packages)-1]
	if listedRoot.Standard {
		return nil, nil, fmt.Errorf("%s listed %s last, a standard-library package, not the package in %s", list, listedRoot.ImportPath, pmdoc)
	}
	standardImports := func(p listedPackage) []string {
		var imported []string
		for _, name := range p.Imports {
			if standard[name] {
				imported = append(imported, name)
			}
		}
		return imported
	}
	roots := map[string]bool{}
	for _, p := range packages {
		if !p.Standard {
			for _, imported := range standardImports(p) {
				roots[imported] = true
			}
		}
	}
	native, families, err := nativeGuardOverlay(packages)
	if err != nil {
		return nil, nil, err
	}
	var src bytes.Buffer
	fmt.Fprintf(&src, "// Code generated by genbytealg from go list. DO NOT EDIT.\n\npackage %s\n\nimport _ \"unsafe\"\n\n//go:linkname stdCountedEmptyLoop strings.pmdocCountedEmptyLoop\nfunc stdCountedEmptyLoop(s string) int\n\nfunc init() {\ncountedEmptyLoop = stdCountedEmptyLoop\n", listedRoot.Name)
	fmt.Fprintf(&src, "countedStdImported = %#v\ncountedStdImports = map[string][]string{\n", slices.Sorted(maps.Keys(roots)))
	for _, p := range packages {
		if p.Standard {
			fmt.Fprintf(&src, "%q: %#v,\n", p.ImportPath, standardImports(p))
		}
	}
	src.WriteString("}\ncountedStdSources = map[string]countedStdSource{\n")
	for _, p := range packages {
		if !p.Standard {
			continue
		}
		inventory, err := inspectStdSources(p)
		if err != nil {
			return nil, nil, err
		}
		fmt.Fprintf(&src, "%q: {Files: %#v, Inert: %t, Bodies: %t},\n", p.ImportPath, inventory.Files, inventory.Inert, inventory.Bodies)
	}
	src.WriteString("}\ncountedNativeFamilies = map[string][]string{\n")
	for _, p := range packages {
		if entries, selected := families[p.ImportPath]; selected {
			fmt.Fprintf(&src, "%q: %#v,\n", p.ImportPath, entries)
		}
	}
	src.WriteString("}\n}\n")
	formatted, err := format.Source(src.Bytes())
	return formatted, native, err
}

func checkLayout(sources map[string][]byte) error {
	built := map[string]bool{}
	for _, name := range goFiles {
		built[name] = true
	}
	other := map[string]string{}
	for _, family := range slices.Concat(countedFamilies, uncountedFamilies) {
		built[family+"_generic.go"], built[family+"_native.go"] = true, true
		for _, arch := range countedArchitectures {
			built[family+"_"+arch+".s"], built[family+"_"+arch+".go"] = true, true
		}
		for _, arch := range otherArchitectures {
			other[family+"_"+arch+".s"], other[family+"_"+arch+".go"] = arch, arch
		}
	}
	functions := map[string]bool{}
	for _, name := range unwrapped {
		functions[name] = true
	}
	for _, search := range wrapped {
		functions[search.name] = true
	}
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		if arch, ok := other[name]; ok {
			if err := checkOtherArchitecture(name, arch, sources[name]); err != nil {
				return err
			}
			continue
		}
		if !built[name] {
			return fmt.Errorf("genbytealg has no rule for %s: a search it holds would not be counted", name)
		}
		if filepath.Ext(name) != ".go" {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, sources[name], parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && !functions[fn.Name.Name] {
				return fmt.Errorf("%s declares func %s, and genbytealg has no rule for it: were it a search, the count would not see it", name, fn.Name.Name)
			}
		}
	}
	return nil
}

func checkOtherArchitecture(name, arch string, src []byte) error {
	pair, ok := xForms[arch]
	if !ok {
		return nil
	}
	_, _, expr, err := buildLine(src)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	var tags []string
	var collect func(constraint.Expr)
	collect = func(expr constraint.Expr) {
		switch expr := expr.(type) {
		case *constraint.TagExpr:
			tags = append(tags, expr.Tag)
		case *constraint.NotExpr:
			collect(expr.X)
		case *constraint.AndExpr:
			collect(expr.X)
			collect(expr.Y)
		case *constraint.OrExpr:
			collect(expr.X)
			collect(expr.Y)
		}
	}
	collect(expr)
	for _, tag := range tags {
		if !slices.Contains(pair, tag) {
			return fmt.Errorf("%s is for %s, and its //go:build line names %s too: it could build on a counted architecture", name, strings.Join(pair, " and "), tag)
		}
	}
	for _, counted := range countedArchitectures {
		if expr.Eval(func(tag string) bool { return tag == counted }) {
			return fmt.Errorf("%s is for %s, and its //go:build line %s holds on %s", name, strings.Join(pair, " and "), expr, counted)
		}
	}
	return nil
}

func widen(expr constraint.Expr) constraint.Expr {
	var archs constraint.Expr
	for _, arch := range countedArchitectures {
		var tag constraint.Expr = &constraint.TagExpr{Tag: arch}
		if archs == nil {
			archs = tag
		} else {
			archs = &constraint.OrExpr{X: archs, Y: tag}
		}
	}
	return &constraint.OrExpr{X: expr, Y: archs}
}

func narrow(expr constraint.Expr) constraint.Expr {
	for _, arch := range countedArchitectures {
		expr = &constraint.AndExpr{X: expr, Y: &constraint.NotExpr{X: &constraint.TagExpr{Tag: arch}}}
	}
	return expr
}

func buildLine(src []byte) (lines [][]byte, found int, expr constraint.Expr, err error) {
	lines = bytes.Split(src, []byte("\n"))
	found = -1
	for index, line := range lines {
		if constraint.IsPlusBuild(string(line)) {
			return nil, 0, nil, fmt.Errorf("line %d is a +build line, which genbytealg does not read", index+1)
		}
		if constraint.IsGoBuild(string(line)) {
			if found >= 0 {
				return nil, 0, nil, fmt.Errorf("lines %d and %d are both //go:build lines", found+1, index+1)
			}
			found = index
		}
	}
	if found < 0 {
		return nil, 0, nil, errors.New("no //go:build line")
	}
	expr, err = constraint.Parse(string(lines[found]))
	return lines, found, expr, err
}

func retag(src []byte, change func(constraint.Expr) constraint.Expr) ([]byte, error) {
	lines, found, expr, err := buildLine(src)
	if err != nil {
		return nil, err
	}
	lines[found] = []byte("//go:build " + change(expr).String())
	return bytes.Join(lines, []byte("\n")), nil
}

func wrap(src []byte, name string, reads reading) ([]byte, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, parser.ParseComments)
	if err != nil {
		return nil, err
	}
	var decl *ast.FuncDecl
	for _, each := range file.Decls {
		if fn, ok := each.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == name {
			decl = fn
		}
	}
	if decl == nil {
		return nil, fmt.Errorf("no func %s", name)
	}
	results := decl.Type.Results
	if results == nil || len(results.List) != 1 || len(results.List[0].Names) != 0 {
		return nil, fmt.Errorf("func %s does not answer one value", name)
	}
	if result, ok := results.List[0].Type.(*ast.Ident); reads.readsAnswer() && (!ok || result.Name != "int") {
		return nil, fmt.Errorf("func %s does not answer one int", name)
	}
	var params []string
	for _, field := range decl.Type.Params.List {
		for _, param := range field.Names {
			params = append(params, param.Name)
		}
	}
	if len(params) != 2 {
		return nil, fmt.Errorf("func %s takes %d arguments, not the text and what it searches for or compares it with", name, len(params))
	}
	var signature bytes.Buffer
	if err := printer.Fprint(&signature, fset, &ast.FuncDecl{Name: ast.NewIdent(name), Type: decl.Type}); err != nil {
		return nil, err
	}
	decl.Name.Name = "uncounted" + name
	var out bytes.Buffer
	if err := printer.Fprint(&out, fset, file); err != nil {
		return nil, err
	}
	var count string
	switch reads {
	case throughByte:
		count = fmt.Sprintf("countForward(len(%s), answer, 1)", params[0])
	case throughSeparator:
		count = fmt.Sprintf("countForward(len(%s), answer, len(%s))", params[0], params[1])
	case backToMatch:
		count = fmt.Sprintf("countBackward(len(%s), answer)", params[0])
	case everyByte:
		count = fmt.Sprintf("countAll(len(%s))", params[0])
	case throughDifference:
		compared := "countCompared"
		if _, ok := decl.Type.Params.List[0].Type.(*ast.ArrayType); ok {
			compared = "countComparedBytes"
		}
		count = fmt.Sprintf("%s(%s, %s)", compared, params[0], params[1])
	}
	fmt.Fprintf(&out, "\n// %s is uncounted%s, and counts the bytes it read.\n%s {\n\tanswer := uncounted%s(%s)\n\t%s\n\treturn answer\n}\n",
		name, name, signature.String(), name, strings.Join(params, ", "), count)
	return out.Bytes(), nil
}
