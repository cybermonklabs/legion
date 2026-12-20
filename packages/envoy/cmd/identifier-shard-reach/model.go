package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"math/bits"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// shardSet is a set of shards: bit i is the model's shard i.
type shardSet uint64

// model is the proof's shards as a head's harness declares them: identifierShardRules and
// identifierShardCatchAll (cmd/dispatch/identifier_refusals_shards_e2e_test.go), the families that
// send the forms of entries to B (identifierMainControlParts, identifier_refusals_r4_e2e_test.go),
// and the inventory's entries.
type model struct {
	shards      []string
	rules       []shardRule
	catchAll    string
	mainControl string
	parts       []namedRE
	entries     []inventoryEntry
}

// shardRule is one of identifierShardRules: its shard; by unit kind (the field's name: entries,
// reads, mixed), the pattern of the IDs of the inventory entries whose units of that kind it holds;
// its families; and its R4 groups.
type shardRule struct {
	shard              string
	selectors          map[string]*regexp.Regexp
	families, r4Groups []string
}

type namedRE struct {
	name string
	re   *regexp.Regexp
}

type inventoryEntry struct {
	ID      string `json:"id"`
	Method  string `json:"method"`
	Pattern string `json:"pattern"`
}

const (
	harnessDir    = "packages/envoy/cmd/dispatch"
	rulesFile     = harnessDir + "/identifier_refusals_shards_e2e_test.go"
	partsFile     = harnessDir + "/identifier_refusals_r4_e2e_test.go"
	inventoryFile = "packages/envoy/internal/dispatch/api/testdata/identifier-inventory.json"
	wrapperFile   = "scripts/e2e/dispatch-identifier-refusals.sh"
)

var wrapperShardsRE = regexp.MustCompile(`(?m)^identifier_shards=\(([^)]*)\)`)

// readModel reads the shards from the harness of the head tree at dir, and holds the wrapper's
// list of shards to the rules' (TestIdentifierRefusalsShardAssignment holds the same).
func readModel(dir string) (*model, error) {
	consts := map[string]string{}
	files, err := filepath.Glob(filepath.Join(dir, harnessDir, "identifier_refusals_*_test.go"))
	if err != nil {
		return nil, err
	}
	parsed := map[string]*ast.File{}
	fset := token.NewFileSet()
	for _, f := range files {
		file, err := parser.ParseFile(fset, f, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		parsed[filepath.Base(f)] = file
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if i < len(vs.Values) {
						if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							if s, err := strconv.Unquote(lit.Value); err == nil {
								consts[name.Name] = s
							}
						}
					}
				}
			}
		}
	}
	r := reader{consts: consts}
	m := &model{catchAll: consts["identifierShardCatchAll"], mainControl: consts["identifierMainControlFamily"]}
	if m.catchAll == "" || m.mainControl == "" {
		return nil, errors.New("the harness declares no identifierShardCatchAll or identifierMainControlFamily")
	}
	rules := varValue(parsed[filepath.Base(rulesFile)], "identifierShardRules")
	if rules == nil {
		return nil, fmt.Errorf("%s declares no identifierShardRules", rulesFile)
	}
	for _, elt := range rules.Elts {
		lit, ok := elt.(*ast.CompositeLit)
		if !ok {
			return nil, fmt.Errorf("a shard rule at %s is not a literal", fset.Position(elt.Pos()))
		}
		var rule shardRule
		for _, field := range lit.Elts {
			kv, ok := field.(*ast.KeyValueExpr)
			if !ok {
				return nil, fmt.Errorf("a shard rule at %s names no field", fset.Position(field.Pos()))
			}
			key, ok := kv.Key.(*ast.Ident)
			if !ok {
				return nil, fmt.Errorf("a shard rule at %s names no field", fset.Position(field.Pos()))
			}
			switch key.Name {
			case "shard":
				rule.shard = r.str(kv.Value)
			case "families":
				rule.families = r.strs(kv.Value)
			case "r4Groups":
				rule.r4Groups = r.strs(kv.Value)
			default:
				if rule.selectors == nil {
					rule.selectors = map[string]*regexp.Regexp{}
				}
				rule.selectors[key.Name] = r.regexp(kv.Value)
			}
		}
		if rule.shard == "" {
			return nil, fmt.Errorf("the shard rule at %s names no shard", fset.Position(lit.Pos()))
		}
		if !slices.Contains(m.shards, rule.shard) {
			m.shards = append(m.shards, rule.shard)
		}
		m.rules = append(m.rules, rule)
	}
	parts := varValue(parsed[filepath.Base(partsFile)], "identifierMainControlParts")
	if parts == nil {
		return nil, fmt.Errorf("%s declares no identifierMainControlParts", partsFile)
	}
	for _, elt := range parts.Elts {
		lit, ok := elt.(*ast.CompositeLit)
		if !ok || len(lit.Elts) != 2 {
			return nil, fmt.Errorf("a main-control part at %s is not a {name, pattern} literal", fset.Position(elt.Pos()))
		}
		m.parts = append(m.parts, namedRE{r.str(lit.Elts[0]), r.regexp(lit.Elts[1])})
	}
	if r.err != nil {
		return nil, r.err
	}
	if len(m.shards) > 64 {
		return nil, fmt.Errorf("%d shards: a shard set holds 64", len(m.shards))
	}
	wrapper, err := os.ReadFile(filepath.Join(dir, wrapperFile))
	if err != nil {
		return nil, err
	}
	match := wrapperShardsRE.FindSubmatch(wrapper)
	if match == nil {
		return nil, fmt.Errorf("%s holds no identifier_shards list", wrapperFile)
	}
	if listed := strings.Fields(string(match[1])); !slices.Equal(listed, m.shards) {
		return nil, fmt.Errorf("%s lists the shards %q, and identifierShardRules %q", wrapperFile, listed, m.shards)
	}
	raw, err := os.ReadFile(filepath.Join(dir, inventoryFile))
	if err != nil {
		return nil, err
	}
	var inv struct {
		Entries []inventoryEntry `json:"entries"`
	}
	if err := json.Unmarshal(raw, &inv); err != nil {
		return nil, fmt.Errorf("%s: %w", inventoryFile, err)
	}
	m.entries = inv.Entries
	return m, nil
}

// varValue is the composite literal the package-level variable name of f is initialized to.
func varValue(f *ast.File, name string) *ast.CompositeLit {
	if f == nil {
		return nil
	}
	for _, decl := range f.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs := spec.(*ast.ValueSpec)
			for i, n := range vs.Names {
				if n.Name == name && i < len(vs.Values) {
					lit, _ := vs.Values[i].(*ast.CompositeLit)
					return lit
				}
			}
		}
	}
	return nil
}

// reader reads the literal values of the shard rules: strings, the harness's string constants,
// regexp.MustCompile of a string, and lists of strings. Its first failure is err.
type reader struct {
	consts map[string]string
	err    error
}

func (r *reader) str(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.BasicLit:
		if s, err := strconv.Unquote(v.Value); err == nil && v.Kind == token.STRING {
			return s
		}
	case *ast.Ident:
		if s, ok := r.consts[v.Name]; ok {
			return s
		}
	}
	if r.err == nil {
		r.err = fmt.Errorf("the shard rules hold a value the tool cannot read: %T", e)
	}
	return ""
}

func (r *reader) strs(e ast.Expr) []string {
	lit, ok := e.(*ast.CompositeLit)
	if !ok {
		r.str(e)
		return nil
	}
	var out []string
	for _, elt := range lit.Elts {
		out = append(out, r.str(elt))
	}
	return out
}

func (r *reader) regexp(e ast.Expr) *regexp.Regexp {
	call, ok := e.(*ast.CallExpr)
	if !ok || len(call.Args) != 1 {
		r.str(e)
		return nil
	}
	if sel, ok := call.Fun.(*ast.SelectorExpr); !ok || sel.Sel.Name != "MustCompile" {
		r.str(e)
		return nil
	}
	re, err := regexp.Compile(r.str(call.Args[0]))
	if err != nil && r.err == nil {
		r.err = err
	}
	return re
}

func (m *model) all() shardSet {
	return shardSet(1)<<len(m.shards) - 1
}

func (m *model) bit(shard string) shardSet {
	if i := slices.Index(m.shards, shard); i >= 0 {
		return shardSet(1) << i
	}
	return 0
}

func (m *model) names(s shardSet) []string {
	var out []string
	for s != 0 {
		i := bits.TrailingZeros64(uint64(s))
		out = append(out, m.shards[i])
		s &^= 1 << i
	}
	return out
}

// shardOf is the shard of the first rule match accepts, or the catch-all.
func (m *model) shardOf(match func(shardRule) bool) string {
	for _, r := range m.rules {
		if match(r) {
			return r.shard
		}
	}
	return m.catchAll
}

func (m *model) familyShard(name string) string {
	return m.shardOf(func(r shardRule) bool { return slices.Contains(r.families, name) })
}

func (m *model) r4Shard(name string) string {
	group, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(name), "r4/"), "/")
	return m.shardOf(func(r shardRule) bool { return slices.Contains(r.r4Groups, group) })
}

// entryRoutes is, by shard, the route ("METHOD /pattern") of each inventory entry a unit of the
// shard sends: for each kind of entry unit (entries, reads, mixed), the first rule whose pattern of
// that kind holds the entry, and the catch-all for an entry's phases no rule holds; and the shard
// of the main-control family that sends its forms to B.
func (m *model) entryRoutes() map[int][]string {
	out := map[int][]string{}
	add := func(shard string, e inventoryEntry) {
		if i := slices.Index(m.shards, shard); i >= 0 {
			out[i] = append(out[i], e.Method+" "+e.Pattern)
		}
	}
	kinds := map[string]bool{"entries": true}
	for _, r := range m.rules {
		for kind := range r.selectors {
			kinds[kind] = true
		}
	}
	for _, e := range m.entries {
		for kind := range kinds {
			match := func(r shardRule) bool { return r.selectors[kind] != nil && r.selectors[kind].MatchString(e.ID) }
			if kind == "entries" {
				add(m.shardOf(match), e)
			} else if i := slices.IndexFunc(m.rules, match); i >= 0 {
				add(m.rules[i].shard, e)
			}
		}
		family := m.mainControl
		for _, p := range m.parts {
			if p.re.MatchString(e.ID) {
				family = p.name
				break
			}
		}
		add(m.familyShard(family), e)
	}
	return out
}

// registrations is the shards of the cases a harness file registers: each family's shard
// (registerIdentifierFamily) and each R4 case's (registerR4Case). It answers false, every shard's,
// for a file that registers neither, one whose case is named by a value other than a constant, and
// one that registers an entry builder, a warning seeder or anything else the driver runs for every
// shard or several.
func (m *model) registrations(info *types.Info, f *ast.File) (shardSet, bool) {
	var owners shardSet
	owned := true
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		var name string
		switch fun := call.Fun.(type) {
		case *ast.Ident:
			name = fun.Name
		case *ast.SelectorExpr:
			name = fun.Sel.Name
		}
		switch {
		case name == "registerIdentifierFamily" || name == "registerR4Case":
			caseName, ok := literalField(info, call, "Name")
			if !ok {
				owned = false
				return true
			}
			if name == "registerR4Case" {
				owners |= m.bit(m.r4Shard(caseName))
			} else {
				owners |= m.bit(m.familyShard(caseName))
			}
		case strings.HasPrefix(name, "registerIdentifier"):
			owned = false
		}
		return true
	})
	return owners, owned && owners != 0
}

// literalField is the constant string value of field name of the composite literal call passes as
// its one argument.
func literalField(info *types.Info, call *ast.CallExpr, name string) (string, bool) {
	if len(call.Args) != 1 {
		return "", false
	}
	lit, ok := call.Args[0].(*ast.CompositeLit)
	if !ok {
		return "", false
	}
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if key, ok := kv.Key.(*ast.Ident); ok && key.Name == name {
			if tv, ok := info.Types[kv.Value]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
				return constant.StringVal(tv.Value), true
			}
			return "", false
		}
	}
	return "", false
}
