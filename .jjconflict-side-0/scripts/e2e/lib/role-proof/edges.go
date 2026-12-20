//go:build ignore

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// edge is one dependency of a changed file: a Go import, a TypeScript import, or a wire edge from
// a reader of a committed fixture to the test that writes it. Changed says the head holds it and
// the base did not; the dependency row judges only changed edges.
type edge struct {
	Kind    string `json:"kind"`
	From    end    `json:"from"`
	To      end    `json:"to"`
	Spec    string `json:"spec"`
	Line    int    `json:"line"`
	Via     string `json:"via,omitempty"`
	Scope   string `json:"scope"`
	Changed bool   `json:"changed"`
	Status  string `json:"status"`
	Problem string `json:"problem,omitempty"`
}

// end is one end of an edge: a repository path and the component that owns it at the head.
type end struct {
	Path      string  `json:"path"`
	Component *string `json:"component"`
}

// Scopes of an edge's far end. Only a repository end has a component; the others are outside the
// architecture model.
const (
	scopeRepo     = "repository"
	scopeStd      = "standard_library"
	scopeModule   = "go_module"
	scopePackage  = "npm_package"
	scopeBuiltin  = "runtime_builtin"
	scopeCgo      = "cgo"
	scopeUnknown  = "unresolved"
	statusSame    = "same_component"
	statusDecl    = "declared"
	statusUndecl  = "undeclared"
	statusExt     = "outside_the_model"
	statusUnres   = "unresolved"
	statusUnowned = "unowned_end"
)

// goEdges reads the imports of every changed Go file the head holds and resolves each import
// path to its source directory with go list in the file's module, through the head's go.work
// where it uses that module. An import is changed when the base's version of the file, at its
// old path for a rename, did not import that path; every import of an added file is changed.
func (r *runner) goEdges(present []string) []edge {
	type pending struct {
		e      edge
		module module
	}
	var waiting []pending
	wanted := map[module]map[string]bool{}
	var edges []edge
	for _, file := range present {
		if path.Ext(file) != ".go" {
			continue
		}
		src, err := os.ReadFile(filepath.Join(r.headTree, filepath.FromSlash(file)))
		if err != nil {
			edges = append(edges, unresolvedEdge("go", file, "", 0, fmt.Sprintf("cannot read the file: %v", err)))
			continue
		}
		fset := token.NewFileSet()
		parsed, err := parser.ParseFile(fset, file, src, parser.ImportsOnly)
		if err != nil {
			edges = append(edges, unresolvedEdge("go", file, "", 0, fmt.Sprintf("cannot parse its imports: %v", err)))
			continue
		}
		before := r.baseGoImports(file)
		mod, inModule := r.moduleOf(path.Dir(file))
		if !inModule {
			// A Go file in no module, one go run builds alone, resolves its imports as go does from
			// the tree's root: through go.work where the head has one.
			mod = module{dir: "."}
		}
		for _, spec := range parsed.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			line := fset.Position(spec.Pos()).Line
			switch {
			case err != nil:
				edges = append(edges, unresolvedEdge("go", file, spec.Path.Value, line, "the import path is no Go string"))
			case importPath == "C":
				edges = append(edges, edge{Kind: "go", From: end{Path: file}, To: end{Path: "C"}, Spec: importPath, Line: line, Scope: scopeCgo, Changed: !before["C"]})
			default:
				waiting = append(waiting, pending{e: edge{Kind: "go", From: end{Path: file}, Spec: importPath, Line: line, Changed: !before[importPath]}, module: mod})
				if wanted[mod] == nil {
					wanted[mod] = map[string]bool{}
				}
				wanted[mod][importPath] = true
			}
		}
	}
	listed := map[module]map[string]listedPackage{}
	modules := make([]module, 0, len(wanted))
	for mod := range wanted {
		modules = append(modules, mod)
	}
	slices.SortFunc(modules, func(a, b module) int { return strings.Compare(a.dir, b.dir) })
	for _, mod := range modules {
		listed[mod] = r.goList(mod, slices.Sorted(maps.Keys(wanted[mod])))
	}
	for _, w := range waiting {
		e := w.e
		pkg, ok := listed[w.module][e.Spec]
		switch {
		case !ok:
			e.To, e.Scope, e.Problem = end{Path: e.Spec}, scopeUnknown, fmt.Sprintf("go list in %s gave no answer for it (logs/%s)", w.module.dir, r.logName("go-list-", w.module, "err"))
		case pkg.Error != nil && pkg.Dir == "":
			problem := strings.Join(strings.Fields(strings.ReplaceAll(pkg.Error.Err, r.headTree, "<head>")), " ")
			e.To, e.Scope, e.Problem = end{Path: e.Spec}, scopeUnknown, fmt.Sprintf("go list in %s: %s", w.module.dir, problem)
		case pkg.Standard:
			e.To, e.Scope = end{Path: e.Spec}, scopeStd
		default:
			rel, err := filepath.Rel(r.headTree, pkg.Dir)
			if err == nil && !strings.HasPrefix(rel, "..") {
				e.To, e.Scope = end{Path: filepath.ToSlash(rel)}, scopeRepo
			} else {
				modulePath := e.Spec
				if pkg.Module != nil {
					modulePath = pkg.Module.Path
				}
				e.To, e.Scope = end{Path: modulePath}, scopeModule
			}
		}
		edges = append(edges, e)
	}
	return edges
}

type listedPackage struct {
	ImportPath string
	Dir        string
	Standard   bool
	Imports    []string
	Module     *struct{ Path string }
	Error      *struct{ Err string }
}

// goList runs go list -e -find over the import paths in the module's directory of the head tree.
func (r *runner) goList(mod module, importPaths []string) map[string]listedPackage {
	args := append([]string{"list", "-e", "-find", "-json=ImportPath,Dir,Standard,Module,Error"}, importPaths...)
	stdout := r.runGo(mod, "go-list-", nil, args)
	listed := map[string]listedPackage{}
	decoder := json.NewDecoder(bytes.NewReader(stdout))
	for {
		var pkg listedPackage
		if err := decoder.Decode(&pkg); err != nil {
			if !errors.Is(err, io.EOF) {
				r.finding("dependency", "go list in %s wrote output that is no JSON stream (logs/%s): %v", mod.dir, r.logName("go-list-", mod, "out"), err)
			}
			break
		}
		listed[pkg.ImportPath] = pkg
	}
	return listed
}

// runGo runs one go command in the module's directory of the head tree, through the head's
// go.work where it uses that module, with env beside the environment, and keeps its arguments,
// output and exit status under logs/ as <prefix><module>.args, .out, .err and .exit. It answers
// the standard output.
func (r *runner) runGo(mod module, prefix string, env, args []string) []byte {
	stdout, _ := r.runLogged(mod, prefix, append([]string{r.goWork(mod)}, env...), "go", args)
	return stdout
}

// goWork is the GOWORK setting of a go command in the module's directory of the head tree: the
// head's go.work where it uses that module, and off otherwise.
func (r *runner) goWork(mod module) string {
	if r.tree.workUses[mod.dir] || (mod.path == "" && r.tree.hasWork) {
		return "GOWORK=" + filepath.Join(r.headTree, "go.work")
	}
	return "GOWORK=off"
}

// runLogged runs one command in the module's directory of the runner's tree, with env beside the
// environment, and keeps its arguments, output and exit status under logs/ as logName names them.
// It answers the standard output and the exit status, -1 where the command did not run.
func (r *runner) runLogged(mod module, prefix string, env []string, name string, args []string) ([]byte, int) {
	cmd := exec.Command(name, args...)
	cmd.Dir = filepath.Join(r.headTree, filepath.FromSlash(mod.dir))
	cmd.Env = append(os.Environ(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	exit := 0
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			fmt.Fprintf(&stderr, "\nrole-proof-inventory: %s did not run: %v\n", name, err)
			exit = -1
		} else {
			exit = exitErr.ExitCode()
		}
	}
	shown := strings.ReplaceAll(fmt.Sprintf("cd %s && %s %s %s\n", mod.dir, strings.Join(env, " "), name, strings.Join(args, " ")), r.headTree, r.treeMark)
	r.writeLog(r.logName(prefix, mod, "args"), []byte(shown))
	r.writeLog(r.logName(prefix, mod, "out"), stdout.Bytes())
	r.writeLog(r.logName(prefix, mod, "err"), stderr.Bytes())
	r.writeLog(r.logName(prefix, mod, "exit"), []byte(strconv.Itoa(exit)+"\n"))
	return stdout.Bytes(), exit
}

// logName names a log of one command run in one module: <prefix><module>.<kind>, after the
// runner's own prefix, which keeps the base pass's logs apart from the head's.
func (r *runner) logName(prefix string, mod module, kind string) string {
	slug := strings.NewReplacer("/", "-", ".", "_").Replace(mod.dir)
	if mod.dir == "." {
		slug = "root"
	}
	return r.logPrefix + prefix + slug + "." + kind
}

// unresolvedEdge is an edge whose far end cannot be read. It is changed: a file the head holds
// whose import cannot be read, or a fixture name a reader holds, gives no base to compare with.
func unresolvedEdge(kind, from, spec string, line int, problem string) edge {
	return edge{Kind: kind, From: end{Path: from}, To: end{Path: spec}, Spec: spec, Line: line, Scope: scopeUnknown, Changed: true, Problem: problem}
}

// baseSource is the text a changed file had at the base: the base's file at the same path for a
// modified file, at its old path for a renamed one, and none for an added or copied one, whose
// every edge is changed.
func (r *runner) baseSource(file string) ([]byte, string, bool) {
	old, ok := r.basePaths[file]
	if !ok {
		return nil, "", false
	}
	src, err := os.ReadFile(filepath.Join(r.baseTree, filepath.FromSlash(old)))
	if err != nil {
		return nil, "", false
	}
	return src, old, true
}

// baseGoImports are the import paths of a changed Go file's base version. A base version that
// does not parse gives none, so every import of the head's file is judged.
func (r *runner) baseGoImports(file string) map[string]bool {
	imports := map[string]bool{}
	src, old, ok := r.baseSource(file)
	if !ok {
		return imports
	}
	parsed, err := parser.ParseFile(token.NewFileSet(), old, src, parser.ImportsOnly)
	if err != nil {
		return imports
	}
	for _, spec := range parsed.Imports {
		if importPath, err := strconv.Unquote(spec.Path.Value); err == nil {
			imports[importPath] = true
		}
	}
	return imports
}

// judgeEdges gives each edge the owner of each end and its status. For each changed edge that is
// unresolved, has an end no note owns, or crosses components with no depends_on of the source
// component naming the target, it adds a dependency finding; an edge the base held already is
// inventoried and not judged.
func (r *runner) judgeEdges(edges []edge) {
	for i := range edges {
		e := &edges[i]
		if owner, _, _ := r.head.owner(e.From.Path); owner != "" {
			e.From.Component = &owner
		}
		where := fmt.Sprintf("%s edge %s:%d -> %s", e.Kind, e.From.Path, e.Line, e.To.Path)
		if e.Spec != "" && e.Spec != e.To.Path {
			where += " (" + e.Spec + ")"
		}
		finding := ""
		switch e.Scope {
		case scopeUnknown:
			e.Status = statusUnres
			finding = "unresolved: " + e.Problem
		case scopeRepo:
			if owner, _, _ := r.head.owner(e.To.Path); owner != "" {
				e.To.Component = &owner
			}
			switch {
			case e.From.Component == nil || e.To.Component == nil:
				e.Status = statusUnowned
				finding = "an end no note of the head owns, so the edge cannot be judged"
			case *e.From.Component == *e.To.Component:
				e.Status = statusSame
			case r.head.declares(*e.From.Component, *e.To.Component):
				e.Status = statusDecl
			default:
				e.Status = statusUndecl
				finding = fmt.Sprintf("%s depends on %s, which its depends_on does not name", *e.From.Component, *e.To.Component)
			}
		default:
			e.Status = statusExt
		}
		if e.Changed && finding != "" {
			r.finding("dependency", "%s: %s", where, finding)
		}
	}
}

func sortEdges(edges []edge) {
	slices.SortFunc(edges, func(a, b edge) int {
		for _, pair := range [][2]string{{a.Kind, b.Kind}, {a.From.Path, b.From.Path}} {
			if n := strings.Compare(pair[0], pair[1]); n != 0 {
				return n
			}
		}
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		for _, pair := range [][2]string{{a.Spec, b.Spec}, {a.To.Path, b.To.Path}, {a.Via, b.Via}} {
			if n := strings.Compare(pair[0], pair[1]); n != 0 {
				return n
			}
		}
		return 0
	})
}
