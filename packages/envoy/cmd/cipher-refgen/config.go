package main

import (
	"fmt"
	"go/ast"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	configDir           = envoyDir + "/internal/cipher/config"
	brokerMain          = envoyDir + "/cmd/cipherd"
	policyDir           = envoyDir + "/internal/cipher/policy"
	podpersonDir        = envoyDir + "/internal/cipher/podperson"
	storeRegistryDir    = envoyDir + "/internal/cipher/secretstore/backends"
	storeDir            = envoyDir + "/internal/cipher/secretstore/"
	identityRegistryDir = envoyDir + "/internal/cipher/identity/boot"
	identityDir         = envoyDir + "/internal/cipher/identity/"
)

func registryIDs(root, registryDir, own string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, registryDir))
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || name == own || strings.HasSuffix(name, "_test.go") {
			continue
		}
		ids = append(ids, strings.TrimSuffix(name, ".go"))
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("%s holds no backend file", registryDir)
	}
	slices.Sort(ids)
	return ids, nil
}

func packagesOf(root, dir string, ids []string) ([]*source, error) {
	out := make([]*source, 0, len(ids))
	for _, id := range ids {
		src, err := parseDir(root, dir+id)
		if err != nil {
			return nil, err
		}
		out = append(out, src)
	}
	return out, nil
}

type variable struct {
	Name, Default, Accepted, Doc string
	Group                        string
	Removed                      bool
	Ignored                      bool
	At                           string
}

var brokerVar = regexp.MustCompile(`^BROKER_[A-Z0-9_]+$`)

var documentedVars = regexp.MustCompile(`^((?:BROKER_[A-Z0-9_]+)(?:, BROKER_[A-Z0-9_]+)*): (.*)$`)

func readConfig(root string) ([]variable, error) {
	cfg, err := parseDir(root, configDir)
	if err != nil {
		return nil, err
	}
	main, err := parseDir(root, brokerMain)
	if err != nil {
		return nil, err
	}
	shared, err := parseDir(root, strings.TrimSuffix(storeDir, "/"))
	if err != nil {
		return nil, err
	}
	storeNames, err := registryIDs(root, storeRegistryDir, "backends.go")
	if err != nil {
		return nil, err
	}
	stores, err := packagesOf(root, storeDir, storeNames)
	if err != nil {
		return nil, err
	}
	stores = append([]*source{shared}, stores...)
	providers, err := providerPackages(root, func(dir string) (*source, error) { return parseDir(root, dir) })
	if err != nil {
		return nil, err
	}
	podpersons, err := parseDir(root, podpersonDir)
	if err != nil {
		return nil, err
	}
	backends := append(append(append([]*source{main}, stores...), providers...), podpersons)
	vars := map[string]*variable{}
	type doc struct{ text, group, at string }
	docs := map[string]doc{}
	addDocs := func(src *source, cg *ast.CommentGroup) {
		m := documentedVars.FindStringSubmatch(prose(cg))
		if m == nil {
			return
		}
		for name := range strings.SplitSeq(m[1], ", ") {
			docs[name] = doc{text: m[2], group: m[1], at: src.at(cg)}
		}
	}

	ts, _ := cfg.typeSpec("Config")
	if ts == nil {
		return nil, fmt.Errorf("%s declares no Config", configDir)
	}
	for _, f := range ts.Type.(*ast.StructType).Fields.List {
		addDocs(cfg, f.Doc)
	}
	policy, err := parseDir(root, policyDir)
	if err != nil {
		return nil, err
	}
	pts, _ := policy.typeSpec("Configuration")
	if pts == nil {
		return nil, fmt.Errorf("%s declares no Configuration", policyDir)
	}
	for _, f := range pts.Type.(*ast.StructType).Fields.List {
		addDocs(policy, f.Doc)
	}
	for _, src := range backends {
		for _, f := range src.files {
			for _, cg := range f.Comments {
				addDocs(src, cg)
			}
		}
	}

	read := func(src *source, name string, n ast.Node) {
		if _, ok := vars[name]; !ok {
			vars[name] = &variable{Name: name, At: src.at(n)}
		}
	}
	for _, table := range []struct {
		name, what string
		ignored    bool
	}{{"removedVars", "removed", false}, {"ignoredVars", "ignored", true}} {
		vs, _ := cfg.valueSpec(table.name)
		if vs == nil {
			continue
		}
		for _, elt := range vs.Values[0].(*ast.CompositeLit).Elts {
			row := elt.(*ast.CompositeLit)
			name, _ := strLit(row.Elts[0])
			reason, ok := stringValue(cfg, cfg.fileOf(row), row.Elts[1])
			if name == "" || !ok {
				return nil, fmt.Errorf("%s: a %s row is {name, reason}", cfg.at(row), table.name)
			}
			if strings.TrimSpace(reason) == "" {
				return nil, fmt.Errorf("%s: %s variable %s has no reason saying why it is gone", cfg.at(row), table.what, name)
			}
			vars[name] = &variable{Name: name, Removed: !table.ignored, Ignored: table.ignored, Doc: reason, At: cfg.at(row)}
		}
	}
	for _, f := range cfg.files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				fun, _ := x.Fun.(*ast.Ident)
				switch {
				case fun == nil:
				case fun.Name == "orDefault" && len(x.Args) == 2:
					inner, ok := x.Args[0].(*ast.CallExpr)
					def, ok2 := stringValue(cfg, cfg.fileOf(x), x.Args[1])
					if ok && ok2 && len(inner.Args) == 1 {
						if name, ok := strLit(inner.Args[0]); ok {
							read(cfg, name, x)
							vars[name].Default = def
						}
					}
				}
			case *ast.CompositeLit:
				if len(x.Elts) != 5 {
					return true
				}
				name, ok := strLit(x.Elts[0])
				def, ok2 := intLit(x.Elts[2])
				lo, ok3 := intLit(x.Elts[3])
				hi, ok4 := intLit(x.Elts[4])
				if ok && ok2 && ok3 && ok4 && brokerVar.MatchString(name) {
					read(cfg, name, x)
					vars[name].Default = fmt.Sprint(def)
					vars[name].Accepted = fmt.Sprintf("whole number from %d to %d", lo, hi)
				}
			case *ast.BasicLit:
				if name, ok := strLit(x); ok && brokerVar.MatchString(name) {
					read(cfg, name, x)
				}
			}
			return true
		})
	}
	for _, src := range backends {
		for _, f := range src.files {
			ast.Inspect(f, func(n ast.Node) bool {
				if lit, ok := n.(*ast.BasicLit); ok {
					if name, ok := strLit(lit); ok && brokerVar.MatchString(name) {
						read(src, name, lit)
					}
				}
				return true
			})
		}
	}

	var out []variable
	for _, name := range sortedKeys(vars) {
		v := vars[name]
		if v.Removed || v.Ignored {
			out = append(out, *v)
			continue
		}
		d, ok := docs[name]
		if !ok {
			return nil, fmt.Errorf("%s: the broker reads %s, and no comment opens with %q to document it", v.At, name, name+":")
		}
		v.Doc, v.Group = d.text, d.group
		out = append(out, *v)
	}
	for _, name := range sortedKeys(docs) {
		if _, ok := vars[name]; !ok {
			return nil, fmt.Errorf("%s: documents %s, which the broker does not read", docs[name].at, name)
		}
	}
	return out, nil
}
