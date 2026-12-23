package startwalk

import (
	"errors"
	"fmt"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/callgraph/cha"
	"golang.org/x/tools/go/callgraph/vta"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"

	"github.com/sjawhar/envoy/testcheckout"
)

var processStarts = []string{
	"(*os/exec.Cmd).Start",
	"(*os/exec.Cmd).Run",
	"(*os/exec.Cmd).Output",
	"(*os/exec.Cmd).CombinedOutput",
	"os.StartProcess",
	"syscall.ForkExec",
	"syscall.StartProcess",
}

type Start struct {
	Caller, Callee, Site, Path string
}

func (s Start) String() string { return s.Call() + " at " + s.Site }

func (s Start) Call() string { return s.Caller + " -> " + s.Callee }

type Root struct {
	Path, Func string
}

func Walk(dir string, overlay map[string][]byte, roots ...Root) ([]Start, error) {
	if !filepath.IsAbs(dir) {
		base, err := testcheckout.Find()
		if err != nil {
			return nil, err
		}
		dir = filepath.Join(base, dir)
	}
	cfg := &packages.Config{Mode: packages.LoadAllSyntax, Dir: dir, Overlay: overlay,
		Env: append(os.Environ(), "GOOS=linux", "CGO_ENABLED=0")}
	var paths []string
	for _, root := range roots {
		if !slices.Contains(paths, root.Path) {
			paths = append(paths, root.Path)
		}
	}
	pkgs, err := packages.Load(cfg, paths...)
	if err != nil {
		return nil, err
	}
	if packages.PrintErrors(pkgs) > 0 {
		return nil, errors.New("the walked packages did not load")
	}
	prog, ssaPackages := ssautil.AllPackages(pkgs, ssa.InstantiateGenerics)
	prog.Build()
	var entries []*ssa.Function
	for _, root := range roots {
		index := slices.IndexFunc(pkgs, func(p *packages.Package) bool { return p.PkgPath == root.Path })
		var entry *ssa.Function
		if index >= 0 && ssaPackages[index] != nil {
			entry = ssaPackages[index].Func(root.Func)
		}
		if entry == nil {
			return nil, fmt.Errorf("%s holds no %s, an entry point of the walked process", root.Path, root.Func)
		}
		entries = append(entries, entry)
	}
	functions := ssautil.AllFunctions(prog)
	graph := vta.CallGraph(functions, cha.CallGraph(prog))

	w := walk{prog: prog, graph: graph, stored: storedFunctions(functions),
		parent: map[*ssa.Function]*ssa.Function{}, seen: map[*ssa.Function]bool{}}
	for _, entry := range entries {
		w.visit(entry, nil)
	}
	var starts []Start
	for len(w.queue) > 0 {
		fn := w.queue[0]
		w.queue = w.queue[1:]
		std := standardLibrary(fn)
		if node := graph.Nodes[fn]; node != nil {
			for _, edge := range node.Out {
				callee := edge.Callee.Func
				if !std && isProcessStart(callee) {
					starts = append(starts, Start{
						Caller: fn.String(), Callee: callee.String(),
						Site: siteOf(prog.Fset, edge.Pos()), Path: w.pathTo(fn),
					})
				}
				if std && edge.Site != nil && edge.Site.Common().StaticCallee() == nil {
					continue
				}
				w.visit(callee, fn)
			}
		}
		if !std {
			w.handedOut(fn)
		}
	}
	starts = append(starts, w.handed...)
	slices.SortFunc(starts, func(a, b Start) int { return strings.Compare(a.String(), b.String()) })
	return slices.CompactFunc(starts, func(a, b Start) bool { return a.String() == b.String() }), nil
}

func Plant(t testing.TB, overlay map[string][]byte, file, anchor, replacement string, imports ...string) {
	t.Helper()
	path := file
	if !filepath.IsAbs(path) {
		path = filepath.Join(testcheckout.Dir(t), file)
	}
	source, planted := overlay[path]
	if !planted {
		read, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		source = read
	}
	text := string(source)
	switch {
	case anchor == "":
		text += replacement
	case strings.Contains(text, anchor):
		text = strings.Replace(text, anchor, replacement, 1)
	default:
		t.Fatalf("%s no longer holds %q, where the control plants its start", file, anchor)
	}
	for _, imported := range imports {
		if !strings.Contains(text, strconv.Quote(imported)) {
			text = strings.Replace(text, "import (\n", "import (\n\t"+strconv.Quote(imported)+"\n", 1)
		}
	}
	overlay[path] = []byte(text)
}

func storedFunctions(functions map[*ssa.Function]bool) map[*ssa.Global][]*ssa.Function {
	stored := map[*ssa.Global][]*ssa.Function{}
	for fn := range functions {
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				store, ok := instruction.(*ssa.Store)
				if !ok {
					continue
				}
				global := globalUnder(store.Addr)
				if global == nil {
					continue
				}
				switch value := store.Val.(type) {
				case *ssa.Function:
					stored[global] = append(stored[global], value)
				case *ssa.MakeClosure:
					stored[global] = append(stored[global], value.Fn.(*ssa.Function))
				}
			}
		}
	}
	return stored
}

func globalUnder(address ssa.Value) *ssa.Global {
	for {
		switch value := address.(type) {
		case *ssa.Global:
			return value
		case *ssa.FieldAddr:
			address = value.X
		case *ssa.IndexAddr:
			address = value.X
		default:
			return nil
		}
	}
}

type walk struct {
	prog   *ssa.Program
	graph  *callgraph.Graph
	stored map[*ssa.Global][]*ssa.Function
	parent map[*ssa.Function]*ssa.Function
	seen   map[*ssa.Function]bool
	queue  []*ssa.Function
	handed []Start
}

func (w *walk) visit(fn, from *ssa.Function) {
	if fn == nil || w.seen[fn] {
		return
	}
	w.seen[fn] = true
	w.parent[fn] = from
	w.queue = append(w.queue, fn)
}

func (w *walk) value(v, fn *ssa.Function, pos token.Pos) {
	if isProcessStart(v) {
		w.handed = append(w.handed, Start{
			Caller: fn.String(), Callee: v.String(), Site: "handed out at " + siteOf(w.prog.Fset, pos), Path: w.pathTo(fn),
		})
	}
	w.visit(v, fn)
}

func isProcessStart(fn *ssa.Function) bool {
	name := fn.String()
	if fn.Synthetic != "" {
		if method, ok := fn.Object().(*types.Func); ok {
			name = method.FullName()
		}
	}
	return slices.Contains(processStarts, name)
}

func (w *walk) handedOut(fn *ssa.Function) {
	for _, block := range fn.Blocks {
		for _, instruction := range block.Instrs {
			if value, ok := instruction.(*ssa.MakeInterface); ok {
				methods := w.prog.MethodSets.MethodSet(value.X.Type())
				for i := range methods.Len() {
					w.visit(w.prog.MethodValue(methods.At(i)), fn)
				}
			}
			var operands []*ssa.Value
			if call, ok := instruction.(ssa.CallInstruction); ok && call.Common().StaticCallee() != nil {
				for i := range call.Common().Args {
					operands = append(operands, &call.Common().Args[i])
				}
			} else {
				operands = instruction.Operands(nil)
			}
			for _, operand := range operands {
				if operand == nil || *operand == nil {
					continue
				}
				switch value := (*operand).(type) {
				case *ssa.Function:
					w.value(value, fn, instruction.Pos())
				case *ssa.Global:
					for _, stored := range w.stored[value] {
						w.value(stored, fn, instruction.Pos())
					}
				}
			}
		}
	}
}

func (w *walk) pathTo(fn *ssa.Function) string {
	var chain []string
	for current := fn; current != nil; current = w.parent[current] {
		chain = append(chain, current.String())
	}
	slices.Reverse(chain)
	return strings.Join(chain, " -> ")
}

func standardLibrary(fn *ssa.Function) bool {
	for fn.Pkg == nil && fn.Origin() != nil && fn.Origin() != fn {
		fn = fn.Origin()
	}
	var pkg *types.Package
	switch {
	case fn.Pkg != nil:
		pkg = fn.Pkg.Pkg
	case fn.Object() != nil:
		pkg = fn.Object().Pkg()
	}
	if pkg == nil {
		return false
	}
	first, _, _ := strings.Cut(pkg.Path(), "/")
	return !strings.Contains(first, ".")
}

func siteOf(fset *token.FileSet, pos token.Pos) string {
	position := fset.Position(pos)
	file := position.Filename
	if i := strings.Index(file, "/packages/daemon/"); i >= 0 {
		file = file[i+len("/packages/daemon/"):]
	}
	return file + ":" + strconv.Itoa(position.Line) + ":" + strconv.Itoa(position.Column)
}
