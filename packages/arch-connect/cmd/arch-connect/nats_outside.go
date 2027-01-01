package main

import (
	"errors"
	"fmt"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/mod/modfile"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
)

type natsOutside struct {
	uses    map[string]string
	methods map[string][]natsOutsideMethod
	failed  map[string]string
}

type natsOutsideMethod struct{ pkg, typ, at string }

var (
	natsOutsideMu sync.Mutex
	natsOutsides  = map[string]*natsOutside{}
)

func (w *world) natsOutsideOf() *natsOutside {
	root := w.natsRepoRoot()
	if root == "" {
		return nil
	}
	natsOutsideMu.Lock()
	defer natsOutsideMu.Unlock()
	if o := natsOutsides[root]; o != nil {
		return o
	}
	o := natsReadOutside(root, w.natsAnalyzedFiles(root))
	natsOutsides[root] = o
	return o
}

func (w *world) natsRepoRoot() string { return w.natsRootDir }

func natsRootOf(files map[*token.File]sourceFile) string {
	var roots []string
	for tf, file := range files {
		if rel := filepath.FromSlash(file.name); strings.HasSuffix(tf.Name(), string(filepath.Separator)+rel) {
			roots = append(roots, filepath.Clean(strings.TrimSuffix(tf.Name(), rel)))
		}
	}
	if len(roots) == 0 {
		return ""
	}
	return slices.Min(roots)
}

func (w *world) natsAnalyzedFiles(root string) []string {
	var out []string
	add := func(name string) {
		if strings.HasPrefix(name, root+string(filepath.Separator)) {
			out = append(out, name)
		}
	}
	for tf := range w.files {
		add(tf.Name())
	}
	natsFilesMu.Lock()
	for tf := range natsFiles {
		add(tf.Name())
	}
	natsFilesMu.Unlock()
	slices.Sort(out)
	return slices.Compact(out)
}

func natsReadOutside(root string, analyzed []string) *natsOutside {
	o := &natsOutside{uses: map[string]string{}, methods: map[string][]natsOutsideMethod{}, failed: map[string]string{}}
	modules := map[string]string{}
	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if path != root && (name == "testdata" || name == "vendor" || name == "node_modules" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() != "go.mod" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if module := modfile.ModulePath(data); module != "" {
			modules[filepath.Dir(path)] = module
		}
		return nil
	})
	if walkErr != nil {
		o.failed["(repository walk)"] = walkErr.Error()
		return o
	}
	dirs := make([]string, 0, len(modules))
	for dir := range modules {
		dirs = append(dirs, dir)
	}
	slices.Sort(dirs)
	moduleOf := func(file string) string {
		best := ""
		for _, dir := range dirs {
			if strings.HasPrefix(file, dir+string(filepath.Separator)) && len(dir) > len(best) {
				best = dir
			}
		}
		return best
	}
	loaded := map[string]bool{}
	for _, file := range analyzed {
		if dir := moduleOf(file); dir != "" {
			loaded[modules[dir]] = true
		}
	}
	var analyzedPaths []string
	for path := range loaded {
		analyzedPaths = append(analyzedPaths, path)
	}
	slices.Sort(analyzedPaths)
	for _, dir := range dirs {
		module := modules[dir]
		if loaded[module] || !slices.ContainsFunc(analyzedPaths, func(a string) bool { return strings.HasPrefix(module, a+"/") }) {
			continue
		}
		o.read(root, dir, module, analyzedPaths)
	}
	return o
}

func (o *natsOutside) read(root, dir, module string, analyzedPaths []string) {
	cfg := &packages.Config{
		Dir:  dir,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
		Fset: token.NewFileSet(),
		Env:  append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=readonly"),
	}
	pkgs, err := packages.Load(cfg, "./...")
	if err == nil {
		var errs []error
		packages.Visit(pkgs, nil, func(p *packages.Package) {
			for _, e := range p.Errors {
				errs = append(errs, e)
			}
		})
		err = errors.Join(errs...)
	}
	if err != nil {
		text := err.Error()
		if first, _, cut := strings.Cut(text, "\n"); cut {
			text = first
		}
		o.failed[module] = text
		return
	}
	for _, p := range pkgs {
		for id, obj := range p.TypesInfo.Uses {
			fn, ok := obj.(*types.Func)
			if !ok || fn.Pkg() == nil || !natsAnalyzedInternal(fn.Pkg().Path(), analyzedPaths) {
				continue
			}
			position := cfg.Fset.Position(id.Pos())
			rel, relErr := filepath.Rel(root, position.Filename)
			if relErr != nil {
				rel = position.Filename
			}
			at := fmt.Sprintf("module %s at %s:%d", module, filepath.ToSlash(rel), position.Line)
			if recv := fn.Type().(*types.Signature).Recv(); recv != nil {
				if named, ok := types.Unalias(recv.Type()).(*types.Named); ok && types.IsInterface(named) && named.Obj().Pkg() != nil {
					o.methods[fn.Name()] = append(o.methods[fn.Name()], natsOutsideMethod{named.Obj().Pkg().Path(), named.Obj().Name(), at})
					continue
				}
			}
			key := fn.Origin().FullName()
			if before, seen := o.uses[key]; !seen || natsOutsideEarlier(at, before) {
				o.uses[key] = at
			}
		}
	}
	for name, ms := range o.methods {
		slices.SortFunc(ms, func(a, b natsOutsideMethod) int {
			return strings.Compare(a.pkg+"."+a.typ+" "+a.at, b.pkg+"."+b.typ+" "+b.at)
		})
		o.methods[name] = slices.CompactFunc(ms, func(a, b natsOutsideMethod) bool { return a.pkg == b.pkg && a.typ == b.typ })
	}
}

func natsOutsideEarlier(a, b string) bool {
	fileA, lineA := natsOutsidePlace(a)
	fileB, lineB := natsOutsidePlace(b)
	if fileA != fileB {
		return fileA < fileB
	}
	return lineA < lineB
}

func natsOutsidePlace(at string) (string, int) {
	_, place, _ := strings.Cut(at, " at ")
	i := strings.LastIndex(place, ":")
	if i < 0 {
		return place, 0
	}
	line := 0
	fmt.Sscanf(place[i+1:], "%d", &line)
	return place[:i], line
}

func natsInternalRoot(path string) (string, bool) {
	if strings.HasSuffix(path, "/internal") {
		return strings.TrimSuffix(path, "/internal"), true
	}
	if i := strings.LastIndex(path, "/internal/"); i >= 0 {
		return path[:i], true
	}
	return "", false
}

func natsAnalyzedInternal(path string, analyzedPaths []string) bool {
	if _, internal := natsInternalRoot(path); !internal {
		return false
	}
	return slices.ContainsFunc(analyzedPaths, func(a string) bool { return path == a || strings.HasPrefix(path, a+"/") })
}

func (o *natsOutside) hides(obj *types.Func, fn *ssa.Function) string {
	if o == nil || obj == nil || obj.Pkg() == nil || !obj.Exported() {
		return ""
	}
	if at, ok := o.uses[obj.Origin().FullName()]; ok {
		return fmt.Sprintf("%s is used by %s, a module the generator does not analyze", obj.FullName(), at)
	}
	if recv := fn.Signature.Recv(); recv != nil && fn.Prog != nil {
		for _, m := range o.methods[obj.Name()] {
			p := fn.Prog.ImportedPackage(m.pkg)
			if p == nil {
				continue
			}
			named, ok := p.Pkg.Scope().Lookup(m.typ).(*types.TypeName)
			if !ok {
				continue
			}
			iface, ok := named.Type().Underlying().(*types.Interface)
			if ok && (types.Implements(recv.Type(), iface) || types.Implements(types.NewPointer(recv.Type()), iface)) {
				return fmt.Sprintf("%s implements %s.%s, whose method %s is called by %s, a module the generator does not analyze", types.TypeString(recv.Type(), nil), m.pkg, m.typ, obj.Name(), m.at)
			}
		}
	}
	if importer, ok := natsInternalRoot(obj.Pkg().Path()); ok {
		var failed []string
		for module, err := range o.failed {
			if strings.HasPrefix(module, importer+"/") || module == "(repository walk)" {
				failed = append(failed, fmt.Sprintf("module %s can import %s and did not load (%s)", module, obj.Pkg().Path(), err))
			}
		}
		if len(failed) > 0 {
			slices.Sort(failed)
			return strings.Join(failed, "; ") + ", so its calls of " + obj.FullName() + " are not known"
		}
	}
	return ""
}

func (w *world) natsOutsideCaller(fn *ssa.Function) string {
	obj, _ := fn.Object().(*types.Func)
	return w.natsOutsideOf().hides(obj, fn)
}
