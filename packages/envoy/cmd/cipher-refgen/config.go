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
	configDir  = envoyDir + "/internal/cipher/config"
	brokerMain = envoyDir + "/cmd/cipherd"
	// policyDir holds policy.Configuration, whose fields document the settings config.Config
	// holds only through it (Config.PolicyConfiguration).
	policyDir = envoyDir + "/internal/cipher/policy"
	// storeRegistryDir holds one file per secret store, <id>.go, and storeDir is that store's
	// own package, which parses the store's own BROKER_* variables and documents them.
	storeRegistryDir = envoyDir + "/internal/cipher/secretstore/backends"
	storeDir         = envoyDir + "/internal/cipher/secretstore/"
	// identityRegistryDir holds one file per caller identity provider, <kind>.go, and
	// identityDir is that provider's own package, which parses the provider's own BROKER_*
	// variables and documents them, as a store's package does.
	identityRegistryDir = envoyDir + "/internal/cipher/identity/boot"
	identityDir         = envoyDir + "/internal/cipher/identity/"
	// judgeConfigDir is cipher-judge's settings package: the model judge runs as a program of its
	// own, which reads the model's settings and the skip-checks switch under the BROKER_JUDGE_
	// names cipherd refuses (config's removedVars), its Dispatch under the two BROKER_JUDGE_
	// names cipherd reads too, and its own settings under JUDGE_ ones (judgeVar).
	judgeConfigDir = envoyDir + "/internal/cipher/judge/judgeconfig"
)

// registryIDs are the backends one registry holds, in file order: the registry's own files but
// own, each named for its backend. A registry with no file is refused: the pages would then
// document none of that layer's variables and read as complete.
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

// packagesOf parses the package of each id under dir, in id order.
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

// variable is one environment variable the broker reads, or refuses because it was removed.
type variable struct {
	Name, Default, Accepted, Doc string
	Group                        string // the variables Doc documents together, as its comment lists them
	Removed                      bool
	At                           string
}

var brokerVar = regexp.MustCompile(`^BROKER_[A-Z0-9_]+$`)

// documentedVars matches the variables a doc comment opens with: "BROKER_X: …" or
// "BROKER_X, BROKER_X_FILE: …".
var documentedVars = regexp.MustCompile(`^((?:BROKER_[A-Z0-9_]+)(?:, BROKER_[A-Z0-9_]+)*): (.*)$`)

// readConfig reads every BROKER_* variable config.Load, cmd/cipherd, the shared secretstore
// package and each backend's own package read — a secret store's and a caller identity
// provider's (any BROKER_* name they spell out as a string is one they read): each one's
// description from the doc comment that opens with its name (a Config or policy.Configuration
// field's, or a comment in cmd/cipherd or in the backend's package), its default and accepted
// range from Load's own tables, and the variables Load refuses because they were removed. It
// refuses a variable the code reads that no comment documents, a comment that documents a variable
// nothing reads, and a removed variable with no reason.
func readConfig(root string) ([]variable, error) {
	cfg, err := parseDir(root, configDir)
	if err != nil {
		return nil, err
	}
	main, err := parseDir(root, brokerMain)
	if err != nil {
		return nil, err
	}
	// The shared store package, which names the variable every store takes a stand on
	// (secretstore.SecondPrefixVariable), then each store's package, in registry file order: its
	// own variables, documented there.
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
	// backends are the packages read beside config: cmd/cipherd, then the stores, then the
	// identity providers.
	backends := append(append([]*source{main}, stores...), providers...)
	vars := map[string]*variable{}
	// doc is what the comment documenting a variable says, the variables it documents together, and
	// where it is.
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
	// The settings Config holds only through its policy descriptor are documented on that
	// descriptor's fields, as Config's own are on its.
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
	if vs, _ := cfg.valueSpec("removedVars"); vs != nil {
		for _, elt := range vs.Values[0].(*ast.CompositeLit).Elts {
			row := elt.(*ast.CompositeLit)
			name, _ := strLit(row.Elts[0])
			reason, ok := stringValue(cfg, cfg.fileOf(row), row.Elts[1])
			if name == "" || !ok {
				return nil, fmt.Errorf("%s: a removedVars row is {name, reason}", cfg.at(row))
			}
			if strings.TrimSpace(reason) == "" {
				return nil, fmt.Errorf("%s: removed variable %s has no reason saying why it is gone", cfg.at(row), name)
			}
			vars[name] = &variable{Name: name, Removed: true, Doc: reason, At: cfg.at(row)}
		}
	}
	for _, f := range cfg.files {
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.CallExpr:
				fun, _ := x.Fun.(*ast.Ident)
				switch {
				case fun == nil:
				case fun.Name == "secretValue" && len(x.Args) == 2:
					if name, ok := strLit(x.Args[1]); ok {
						read(cfg, name, x)
						read(cfg, name+"_FILE", x)
					}
				case fun.Name == "orDefault" && len(x.Args) == 2:
					inner, ok := x.Args[0].(*ast.CallExpr)
					// The default is a literal, or another package's string constant, such as the
					// store registry's name for the store a deployment that names none runs on.
					def, ok2 := stringValue(cfg, cfg.fileOf(x), x.Args[1])
					if ok && ok2 && len(inner.Args) == 1 {
						if name, ok := strLit(inner.Args[0]); ok {
							read(cfg, name, x)
							vars[name].Default = def
						}
					}
				}
			case *ast.CompositeLit:
				// Load's integer table: {"BROKER_X", &cfg.Field, default, min, max}.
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
				// Every other name the loader spells out, such as the required-variable list and
				// the rules sources oidc.ConfigFromEnv reads.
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
				// Every name cmd/cipherd, the store packages and the identity provider packages
				// spell out is one they read, whichever call reads it.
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
		if v.Removed {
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

// judgeVar matches a name cipher-judge reads: BROKER_JUDGE_<X>, the names cipherd read before the
// judge became a program of its own, or JUDGE_<X>, the ones it added.
var judgeVar = regexp.MustCompile(`^(?:BROKER_)?JUDGE_[A-Z0-9_]+$`)

// documentedJudgeVars matches the variables a doc comment of judgeconfig opens with, as
// documentedVars matches the broker's: "JUDGE_X: …" or "BROKER_JUDGE_X, JUDGE_Y: …".
var documentedJudgeVars = regexp.MustCompile(`^((?:BROKER_)?JUDGE_[A-Z0-9_]+(?:, (?:BROKER_)?JUDGE_[A-Z0-9_]+)*): (.*)$`)

// readJudgeConfig reads every variable cipher-judge reads, in name order: each name judgeconfig
// spells out as a string (judgeVar), with its description from the doc comment that opens with its
// name. It refuses a variable judgeconfig reads that no comment documents, and a comment that
// documents a variable judgeconfig does not read, as readConfig refuses the broker's.
func readJudgeConfig(root string) ([]variable, error) {
	src, err := parseDir(root, judgeConfigDir)
	if err != nil {
		return nil, err
	}
	type doc struct{ text, group, at string }
	docs := map[string]doc{}
	vars := map[string]*variable{}
	for _, f := range src.files {
		for _, cg := range f.Comments {
			if m := documentedJudgeVars.FindStringSubmatch(prose(cg)); m != nil {
				for name := range strings.SplitSeq(m[1], ", ") {
					docs[name] = doc{text: m[2], group: m[1], at: src.at(cg)}
				}
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok {
				return true
			}
			if name, ok := strLit(lit); ok && judgeVar.MatchString(name) {
				if _, seen := vars[name]; !seen {
					vars[name] = &variable{Name: name, At: src.at(lit)}
				}
			}
			return true
		})
	}
	out := make([]variable, 0, len(vars))
	for _, name := range sortedKeys(vars) {
		v := vars[name]
		d, ok := docs[name]
		if !ok {
			return nil, fmt.Errorf("%s: cipher-judge reads %s, and no comment opens with %q to document it", v.At, name, name+":")
		}
		v.Doc, v.Group = d.text, d.group
		out = append(out, *v)
	}
	for _, name := range sortedKeys(docs) {
		if _, ok := vars[name]; !ok {
			return nil, fmt.Errorf("%s: documents %s, which cipher-judge does not read", docs[name].at, name)
		}
	}
	return out, nil
}
