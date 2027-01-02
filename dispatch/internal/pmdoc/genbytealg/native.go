package genbytealg

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var nativeGuardFamilies = map[string]bool{
	"crypto/md5":                      true,
	"crypto/sha1":                     true,
	"crypto/internal/fips140/sha512":  true,
	"crypto/internal/fips140/subtle":  true,
	"crypto/internal/fips140/aes/gcm": true,
	"math/big":                        true,
	"hash/crc32":                      true,
	"vendor/golang.org/x/crypto/internal/poly1305": true,
	"vendor/golang.org/x/crypto/chacha20poly1305":  true,
}

type nativeGuardEntry struct {
	pkg, name string
	decl      *ast.FuncDecl
	id        int
}

func (e nativeGuardEntry) fullName() string { return e.pkg + "." + e.name }

var nativeAssemblySymbol = regexp.MustCompile(`[[:alnum:]_./∕·]+`)

func nativeGuardOverlay(packages []listedPackage) (map[string][]byte, map[string][]string, error) {
	files := map[string][]byte{}
	families := map[string][]string{}
	var entries []nativeGuardEntry
	for _, p := range packages {
		if !nativeGuardFamilies[p.ImportPath] {
			continue
		}
		families[p.ImportPath] = []string{}
		if slices.Contains(p.GoFiles, "pmdoc_native_guard.go") {
			return nil, nil, fmt.Errorf("%s already selects pmdoc_native_guard.go, which the native guard adds", p.ImportPath)
		}
		if len(slices.Concat(p.CgoFiles, p.CFiles, p.CXXFiles, p.MFiles, p.FFiles, p.SwigFiles, p.SwigCXXFiles, p.SysoFiles)) != 0 {
			return nil, nil, fmt.Errorf("%s has selected non-assembly native inputs; entry interception needs a source-specific rule", p.ImportPath)
		}
		for _, name := range p.GoFiles {
			set := token.NewFileSet()
			file, err := parser.ParseFile(set, filepath.Join(p.Dir, name), nil, parser.ParseComments)
			if err != nil {
				return nil, nil, fmt.Errorf("native guard %s: %w", p.ImportPath, err)
			}
			for _, d := range file.Decls {
				fn, ok := d.(*ast.FuncDecl)
				if !ok || fn.Body != nil {
					continue
				}
				if fn.Recv != nil || ast.IsExported(fn.Name.Name) || len(p.SFiles) == 0 {
					return nil, nil, fmt.Errorf("%s/%s:%d: native entry %s needs an entry-level interception rule", p.ImportPath, name, set.Position(fn.Pos()).Line, fn.Name.Name)
				}
				entries = append(entries, nativeGuardEntry{pkg: p.ImportPath, name: fn.Name.Name, decl: fn})
			}
		}
	}
	slices.SortFunc(entries, func(a, b nativeGuardEntry) int { return strings.Compare(a.fullName(), b.fullName()) })
	byName := map[string]nativeGuardEntry{}
	for i := range entries {
		entries[i].id = i
		e := entries[i]
		if _, exists := byName[e.fullName()]; exists {
			return nil, nil, fmt.Errorf("native entry %s has multiple selected declarations", e.fullName())
		}
		byName[e.fullName()] = e
		families[e.pkg] = append(families[e.pkg], e.fullName())
	}
	definitions := map[string]int{}
	for _, p := range packages {
		local := map[string]nativeGuardEntry{}
		for _, e := range entries {
			if e.pkg == p.ImportPath {
				local[e.name] = e
			}
		}
		for _, name := range slices.Concat(p.GoFiles, p.CgoFiles) {
			path := filepath.Join(p.Dir, name)
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, nil, err
			}
			if len(local) == 0 && !bytes.Contains(data, []byte("//go:linkname")) {
				continue
			}
			set := token.NewFileSet()
			file, err := parser.ParseFile(set, path, data, parser.ParseComments)
			if err != nil {
				return nil, nil, err
			}
			for _, group := range file.Comments {
				for _, comment := range group.List {
					words := strings.Fields(comment.Text)
					if len(words) < 2 || words[0] != "//go:linkname" {
						continue
					}
					_, own := local[words[1]]
					pull := false
					if len(words) == 3 {
						_, pull = byName[words[2]]
					}
					if pull || own && len(words) != 2 {
						return nil, nil, fmt.Errorf("%s/%s:%d: %s bypasses selected native reference rewriting; intercept that alias at its entry", p.ImportPath, name, set.Position(comment.Pos()).Line, comment.Text)
					}
				}
			}
			if len(local) == 0 {
				continue
			}
			source := runtimeSource{data: data}
			var rewriteErr error
			var parents []ast.Node
			ast.Inspect(file, func(node ast.Node) bool {
				if node == nil {
					parents = parents[:len(parents)-1]
					return false
				}
				var parent ast.Node
				if len(parents) != 0 {
					parent = parents[len(parents)-1]
				}
				parents = append(parents, node)
				id, ok := node.(*ast.Ident)
				if !ok {
					return true
				}
				e, guarded := local[id.Name]
				if !guarded {
					return true
				}
				switch parent := parent.(type) {
				case *ast.FuncDecl:
					if parent.Name == id {
						return true
					}
				case *ast.SelectorExpr:
					if parent.Sel == id {
						return true
					}
				case *ast.Field:
					if slices.Contains(parent.Names, id) {
						return true
					}
				case *ast.KeyValueExpr:
					if parent.Key == id && id.Obj == nil {
						rewriteErr = fmt.Errorf("%s/%s:%d: unresolved keyed reference to %s needs a source-specific rewrite", p.ImportPath, name, set.Position(id.Pos()).Line, e.fullName())
						return true
					}
				}
				if id.Obj != nil {
					fn, ok := id.Obj.Decl.(*ast.FuncDecl)
					if !ok || fn.Body != nil || fn.Recv != nil {
						return true
					}
				}
				source.change(set, id.Pos(), id.End(), "pmdocNativeGuard_"+e.name)
				return true
			})
			if rewriteErr != nil {
				return nil, nil, rewriteErr
			}
			if len(source.edits) != 0 {
				edited, err := source.finish()
				if err != nil {
					return nil, nil, err
				}
				files[filepath.Join(p.ImportPath, name)] = edited
			}
		}
		for _, name := range slices.Concat(p.SFiles, p.HFiles) {
			data, err := os.ReadFile(filepath.Join(p.Dir, name))
			if err != nil {
				return nil, nil, err
			}
			for line, text := range strings.Split(string(data), "\n") {
				text, _, _ = strings.Cut(text, "//")
				if nativeGuardFamilies[p.ImportPath] && strings.HasPrefix(strings.TrimSpace(text), "#include") {
					include := strings.Trim(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(text), "#include")), "\"<>")
					if include != "textflag.h" && include != "go_asm.h" && !slices.Contains(p.HFiles, include) {
						return nil, nil, fmt.Errorf("%s/%s:%d: uninspected native include %s needs selected-source evidence", p.ImportPath, name, line+1, include)
					}
				}
				words := strings.Fields(text)
				if nativeGuardFamilies[p.ImportPath] && len(words) > 1 && words[0] == "TEXT" && !strings.Contains(words[1], "<>") {
					declared := false
					for entry := range local {
						declared = declared || strings.HasPrefix(words[1], "·"+entry+"(")
					}
					if !declared {
						return nil, nil, fmt.Errorf("%s/%s:%d: native TEXT %s has no selected bodyless declaration; its entry needs a disposition", p.ImportPath, name, line+1, words[1])
					}
				}
				for at, raw := range nativeAssemblySymbol.FindAllString(text, -1) {
					symbol := strings.ReplaceAll(strings.ReplaceAll(raw, "∕", "/"), "·", ".")
					if strings.HasPrefix(symbol, ".") {
						symbol = p.ImportPath + symbol
					}
					if e, bare := local[raw]; bare {
						symbol = e.fullName()
					}
					if _, guarded := byName[symbol]; !guarded {
						continue
					}
					if at != 1 || len(words) < 2 || words[0] != "TEXT" || !strings.HasPrefix(words[1], raw+"(") || !strings.HasPrefix(symbol, p.ImportPath+".") {
						return nil, nil, fmt.Errorf("%s/%s:%d: assembly reference to %s bypasses Go hooks; intercept that native entry", p.ImportPath, name, line+1, symbol)
					}
					definitions[symbol]++
				}
			}
		}
	}
	for _, e := range entries {
		if definitions[e.fullName()] != 1 {
			return nil, nil, fmt.Errorf("%s has %d selected native definitions; need one source-verified entry", e.fullName(), definitions[e.fullName()])
		}
	}
	for _, p := range packages {
		if len(families[p.ImportPath]) == 0 {
			continue
		}
		var out bytes.Buffer
		fmt.Fprintf(&out, "package %s\nimport _ \"unsafe\"\n//go:linkname pmdocNativeGuardCall internal/coverage/cfile.pmdocNativeGuardCall\nfunc pmdocNativeGuardCall(id int)\n//go:linkname pmdocNativeGuardReturn internal/coverage/cfile.pmdocNativeGuardReturn\nfunc pmdocNativeGuardReturn(id int)\n//go:linkname pmdocNativeGuardRegister internal/coverage/cfile.pmdocNativeGuardRegister\nfunc pmdocNativeGuardRegister(id int, name string)\nfunc init() {\n", p.Name)
		for _, e := range entries {
			if e.pkg == p.ImportPath {
				fmt.Fprintf(&out, "pmdocNativeGuardRegister(%d, %q)\n", e.id, e.fullName())
			}
		}
		out.WriteString("}\n")
		for _, e := range entries {
			if e.pkg != p.ImportPath {
				continue
			}
			var args []string
			for _, field := range e.decl.Type.Params.List {
				for _, name := range field.Names {
					if name.Name == "_" {
						return nil, nil, fmt.Errorf("%s has a blank native parameter; forwarding needs an explicit rule", e.fullName())
					}
					args = append(args, name.Name)
				}
				if len(field.Names) == 0 {
					return nil, nil, fmt.Errorf("%s has unnamed native parameters; its forwarding signature needs an explicit rule", e.fullName())
				}
			}
			if len(e.decl.Type.Params.List) != 0 {
				if _, variadic := e.decl.Type.Params.List[len(e.decl.Type.Params.List)-1].Type.(*ast.Ellipsis); variadic {
					args[len(args)-1] += "..."
				}
			}
			call := e.name + "(" + strings.Join(args, ", ") + ")"
			finish := call + "; "
			if e.decl.Type.Results != nil && len(e.decl.Type.Results.List) != 0 {
				var results []string
				for _, field := range e.decl.Type.Results.List {
					for range max(1, len(field.Names)) {
						results = append(results, fmt.Sprintf("pmdocNativeResult%d", len(results)))
					}
				}
				answer := strings.Join(results, ", ")
				finish = answer + " := " + call + "; pmdocNativeGuardReturn(" + fmt.Sprint(e.id) + "); return " + answer
			} else {
				finish += "pmdocNativeGuardReturn(" + fmt.Sprint(e.id) + ")"
			}
			fmt.Fprintf(&out, "func pmdocNativeGuard_%s%s { pmdocNativeGuardCall(%d); %s }\n", e.name, strings.TrimPrefix(syntax(e.decl.Type), "func"), e.id, finish)
		}
		files[filepath.Join(p.ImportPath, "pmdoc_native_guard.go")] = out.Bytes()
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.fullName())
	}
	files["internal/coverage/cfile/pmdoc_native_guard.go"] = []byte(fmt.Sprintf("package cfile\nimport (\n\"fmt\"\n\"internal/runtime/atomic\"\n_ \"unsafe\"\n)\nvar pmdocNativeGuardNames = %#v\nvar pmdocNativeGuardCounts [%d]atomic.Uint64\nvar pmdocNativeGuardActive [%d]atomic.Int64\nvar pmdocNativeGuardRegistered [%d]bool\nvar pmdocNativeGuardBefore [%d]uint64\n", names, len(names), len(names), len(names), len(names)) + nativeGuardSource)
	return files, families, nil
}

const nativeGuardSource = `
var pmdocNativeGuardReady bool
var pmdocNativeGuardBroken atomic.Bool

//go:linkname pmdocNativeGuardRegister
func pmdocNativeGuardRegister(id int, name string) {
	if id < 0 || id >= len(pmdocNativeGuardNames) || pmdocNativeGuardNames[id] != name || pmdocNativeGuardRegistered[id] {
		pmdocNativeGuardBroken.Store(true)
		return
	}
	pmdocNativeGuardRegistered[id] = true
}

//go:linkname pmdocNativeGuardPrepare
func pmdocNativeGuardPrepare(expected []string) error {
	pmdocNativeGuardReady = false
	if pmdocNativeGuardBroken.Load() {
		return fmt.Errorf("selected native hook registration is inconsistent")
	}
	if len(expected) != len(pmdocNativeGuardNames) {
		return fmt.Errorf("selected native guard expected entries %v, but the reader holds %v", expected, pmdocNativeGuardNames)
	}
	for i, name := range expected {
		if name != pmdocNativeGuardNames[i] {
			return fmt.Errorf("selected native entry %s has no matching hook at slot %d (reader names %s)", name, i, pmdocNativeGuardNames[i])
		}
		if !pmdocNativeGuardRegistered[i] {
			return fmt.Errorf("selected native entry %s registered no invocation hook", name)
		}
	}
	pmdocNativeGuardReady = true
	return nil
}

//go:linkname pmdocNativeGuardCall
//go:nosplit
func pmdocNativeGuardCall(id int) {
	if id < 0 || id >= len(pmdocNativeGuardCounts) {
		pmdocNativeGuardBroken.Store(true)
		return
	}
	if pmdocNativeGuardActive[id].Add(1) <= 0 {
		pmdocNativeGuardBroken.Store(true)
	}
	if pmdocNativeGuardCounts[id].Add(1) == 0 {
		pmdocNativeGuardBroken.Store(true)
	}
}

//go:linkname pmdocNativeGuardReturn
//go:nosplit
func pmdocNativeGuardReturn(id int) {
	if id < 0 || id >= len(pmdocNativeGuardCounts) {
		pmdocNativeGuardBroken.Store(true)
		return
	}
	if pmdocNativeGuardActive[id].Add(-1) < 0 {
		pmdocNativeGuardBroken.Store(true)
	}
}

//go:linkname pmdocNativeGuardRead
//go:nosplit
func pmdocNativeGuardRead(begin bool) uint64 {
	if !pmdocNativeGuardReady || pmdocNativeGuardBroken.Load() {
		return ^uint64(0)
	}
	for i := range pmdocNativeGuardCounts {
		count := pmdocNativeGuardCounts[i].Load()
		if pmdocNativeGuardActive[i].Load() != 0 {
			return uint64(i + 1)
		}
		if begin {
			pmdocNativeGuardBefore[i] = count
		} else if count != pmdocNativeGuardBefore[i] {
			return uint64(i + 1)
		}
	}
	return 0
}

//go:linkname pmdocNativeGuardName
func pmdocNativeGuardName(id uint64) string {
	if id == 0 || id > uint64(len(pmdocNativeGuardNames)) {
		return ""
	}
	return pmdocNativeGuardNames[id-1]
}
`
