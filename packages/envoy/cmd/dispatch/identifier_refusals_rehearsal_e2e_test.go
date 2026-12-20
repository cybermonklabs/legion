//go:build e2e

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	identifierRehearsalExecutable = "/usr/local/bin/envoy-dispatch"
	identifierRehearsalContainer  = "rehearsal"

	identifierRehearsalRole           = "Rehearsal"
	identifierRehearsalSourceOnlyRole = "Rehearsal-source-only-control"

	idRefRehearsalImageBindingEnv = "IDENTIFIER_REFUSALS_REHEARSAL_IMAGE_BINDING"
	idRefRehearsalSourceOnlyEnv   = "IDENTIFIER_REFUSALS_REHEARSAL_SOURCE_ONLY"
	idRefRehearsalEvidenceDirEnv  = "IDENTIFIER_REFUSALS_REHEARSAL_EVIDENCE_DIR"
	idRefRehearsalHistoryEnv      = "IDENTIFIER_REFUSALS_REHEARSAL_HISTORY"
	idRefRehearsalHeadTreeEnv     = "IDENTIFIER_REFUSALS_REHEARSAL_H_TREE"
	idRefRehearsalPartsEnv        = "IDENTIFIER_REFUSALS_REHEARSAL_PARTS"
)

var identifierRehearsalDigestRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]*@sha256:[0-9a-f]{64}$`)

// identifierRehearsalImage binds the rehearsal role to the digest-pinned image its Dispatch runs
// from. The Job runs the test inside that image's container, so the role's executable is the
// image's own file. No process in the pod can read its pod's status, so the launcher holds the
// container's running imageID to PlatformDigest, or to IndexDigest whose linux/amd64 member it
// is, after the run; until then the run's evidence is provisional.
type identifierRehearsalImage struct {
	Image          string `json:"image"`
	PlatformDigest string `json:"platform_digest"`
	IndexDigest    string `json:"index_digest"`
	SourceCommit   string `json:"source_commit"`
	Container      string `json:"container"`
	PodUID         string `json:"pod_uid"`
}

var identifierRehearsalBareDigestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

func (image identifierRehearsalImage) validate(runImage, runIndex, binary, commit string) error {
	if !identifierRehearsalDigestRe.MatchString(image.Image) || image.PlatformDigest != image.Image[strings.LastIndex(image.Image, "@")+1:] {
		return fmt.Errorf("rehearsal image %q is not pinned by its platform digest %q", image.Image, image.PlatformDigest)
	}
	if image.Image != runImage {
		return fmt.Errorf("rehearsal binding names image %q, the run pins %q", image.Image, runImage)
	}
	if image.IndexDigest != runIndex || image.IndexDigest != "" && (!identifierRehearsalBareDigestRe.MatchString(image.IndexDigest) || image.IndexDigest == image.PlatformDigest) {
		return fmt.Errorf("rehearsal binding names index %q, the run pins index %q beside platform %q", image.IndexDigest, runIndex, image.PlatformDigest)
	}
	if image.Container != identifierRehearsalContainer || image.PodUID == "" {
		return fmt.Errorf("rehearsal binding names container %q of pod %q, want container %q of a named pod", image.Container, image.PodUID, identifierRehearsalContainer)
	}
	if !idRefFullCommitRe.MatchString(commit) || image.SourceCommit != commit {
		return fmt.Errorf("rehearsal binding names source %q, the role runs %q", image.SourceCommit, commit)
	}
	resolved, err := filepath.EvalSymlinks(binary)
	if err != nil {
		return fmt.Errorf("resolve rehearsal executable: %w", err)
	}
	if resolved != identifierRehearsalExecutable {
		return fmt.Errorf("rehearsal executable %q is not the image's %s; a source-built executable cannot stand in for the image", resolved, identifierRehearsalExecutable)
	}
	return nil
}

// identifierRehearsalImageProcess is what one Dispatch process of the rehearsal role ran: the
// image it is bound to, its pid, the executable /proc names and that executable's SHA-256.
type identifierRehearsalImageProcess struct {
	identifierRehearsalImage
	Role       string `json:"role"`
	PID        int    `json:"pid"`
	Executable string `json:"executable"`
	SHA256     string `json:"executable_sha256"`
}

func identifierRehearsalRoleName() string {
	if os.Getenv(idRefRehearsalSourceOnlyEnv) == "1" {
		return identifierRehearsalSourceOnlyRole
	}
	return identifierRehearsalRole
}

// identifierRehearsalLoadImage is the image binding of the rehearsal role input, nil only for a
// run labelled source-only, which never counts as an image run.
func identifierRehearsalLoadImage(t *testing.T, input identifierRoleInput) *identifierRehearsalImage {
	t.Helper()
	if input.Role == identifierRehearsalSourceOnlyRole {
		t.Logf("NON-PROOF: %s runs the source-built %s; it controls the rehearsal's expectations and is no image execution", input.Role, input.DispatchBin)
		return nil
	}
	raw, err := os.ReadFile(os.Getenv(idRefRehearsalImageBindingEnv))
	if err != nil {
		t.Fatalf("%s: %v", idRefRehearsalImageBindingEnv, err)
	}
	var image identifierRehearsalImage
	if err := json.Unmarshal(raw, &image); err != nil {
		t.Fatalf("%s: %v", idRefRehearsalImageBindingEnv, err)
	}
	if err := image.validate(os.Getenv(idRefRecoveryImageEnv), os.Getenv(idRefRecoveryIndexDigestEnv), input.DispatchBin, input.DispatchCommit); err != nil {
		t.Fatal(err)
	}
	return &image
}

// identifierRehearsalCheckLaunch refuses to start a rehearsal role whose binding does not hold.
func identifierRehearsalCheckLaunch(t *testing.T, input identifierRoleInput) {
	t.Helper()
	if input.RehearsalImage == nil {
		return
	}
	if err := input.RehearsalImage.validate(os.Getenv(idRefRecoveryImageEnv), os.Getenv(idRefRecoveryIndexDigestEnv), input.DispatchBin, input.DispatchCommit); err != nil {
		t.Fatal(err)
	}
}

// identifierRehearsalVerifyProcess records, for a process of an image-bound role, the executable
// its /proc entry names, and fails where that is not the image's.
func identifierRehearsalVerifyProcess(t *testing.T, input identifierRoleInput, proc *dispatchProcess, sha string) {
	t.Helper()
	if input.RehearsalImage == nil {
		return
	}
	pid := proc.Cmd.Process.Pid
	executable, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid))
	if err != nil || executable != identifierRehearsalExecutable {
		t.Fatalf("%s pid=%d runs %q (%v), want the image's %s", input.Role, pid, executable, err, identifierRehearsalExecutable)
	}
	dir := os.Getenv(idRefRehearsalEvidenceDirEnv)
	if dir == "" {
		t.Fatalf("%s is required to keep the image process evidence", idRefRehearsalEvidenceDirEnv)
	}
	identifierRehearsalWriteJSON(t, filepath.Join(dir, "processes", fmt.Sprintf("%s-%d.json", input.Role, pid)),
		identifierRehearsalImageProcess{*input.RehearsalImage, input.Role, pid, executable, sha})
}

// r4ExpectsRaw reports whether h's head must keep B's stored and returned bytes: in the rehearsal,
// a value the head converts is a kept protection.
func r4ExpectsRaw(h *identifierRefusalsHarness) bool {
	return h.Inputs.Mode == idRefModeRehearsal
}

// identifierRunsWarning reports whether h runs W: every mode but the rehearsal, which has no W.
func identifierRunsWarning(h *identifierRefusalsHarness) bool {
	return h.Inputs.Mode != idRefModeRehearsal
}

// identifierRunsBase reports whether h runs B.
func identifierRunsBase(h *identifierRefusalsHarness) bool {
	return h.Inputs.Mode == idRefModeComplete || h.Inputs.Mode == idRefModeRehearsal
}

// r4RawComparison is cfg with every R4 conversion permission gone, those of its answers, tables,
// effect copies and left log line feeds included, and every binding kept: B's stored and returned
// bytes are the only value the head may hold.
func r4RawComparison(cfg r4ComparisonConfig) r4ComparisonConfig {
	cfg.Permitted, cfg.TablePermissions, cfg.EffectCopies, cfg.LogLeftLineFeeds = nil, nil, nil, nil
	if cfg.AnswerConfigs != nil {
		answers := make(map[string]identifierComparisonConfig, len(cfg.AnswerConfigs))
		for name, answer := range cfg.AnswerConfigs {
			answer.R4Permissions = nil
			answers[name] = answer
		}
		cfg.AnswerConfigs = answers
	}
	return cfg
}

// r4ConversionRules is the rule ID of each R4 conversion permission cfg holds, sorted.
func r4ConversionRules(cfg r4ComparisonConfig) []string {
	rules := map[string]bool{}
	for _, p := range cfg.Permitted {
		rules[p.RuleID] = true
	}
	for _, p := range cfg.TablePermissions {
		rules[p.RuleID] = true
	}
	for _, p := range cfg.EffectCopies {
		rules[p.RuleID] = true
	}
	for _, answer := range cfg.AnswerConfigs {
		for _, p := range answer.R4Permissions {
			rules[p.RuleID] = true
		}
	}
	if len(cfg.LogLeftLineFeeds) > 0 {
		rules["log line feeds"] = true
	}
	return slices.Sorted(maps.Keys(rules))
}

// compareR4Raw compares head with B under cfg's bindings and none of its R4 permissions. Each
// difference is a kept protection and names the R4 rules the enforcement build's comparison
// permits, so a converted value reads as the protection it is.
func compareR4Raw(b, head r4Observation, cfg r4ComparisonConfig) identifierComparisonResult {
	result := compareR4BToH(b, head, r4RawComparison(cfg))
	if !result.Equal {
		label := "kept protection (R4 rules " + strings.Join(r4ConversionRules(cfg), ", ") + "): "
		labelled := make([]string, len(result.Differences))
		for i, difference := range result.Differences {
			labelled[i] = label + difference
		}
		result.Differences = labelled
	}
	return result
}

// r4AssertRaw fails t on each difference compareR4Raw finds between B's observation and the
// rehearsal head's.
func r4AssertRaw(t *testing.T, caseID string, b, head r4Observation, cfg r4ComparisonConfig) {
	t.Helper()
	identifierInventoryLabel(t, caseID)
	result := compareR4Raw(b, head, cfg)
	t.Logf("%s: rehearsal B-to-%s raw comparison equal=%t differences=%d", caseID, head.Role, result.Equal, len(result.Differences))
	for _, difference := range result.Differences {
		t.Errorf("%s: %s", caseID, difference)
	}
}

// r4AssertRawWitnessed is r4AssertRaw with the values each side derives from a witnessed
// generating operation bound on both (identifierDerivedConfig), as
// r4NativeAssertCompareTripleWitnessed binds them for the enforcement build's comparison.
func r4AssertRawWitnessed(t *testing.T, caseID string, b, head r4Observation, cfg r4ComparisonConfig) {
	t.Helper()
	identifierDerivedConfig(t, &cfg, &b, &head)
	r4AssertRaw(t, caseID, b, head, cfg)
}

// r4RequireRaw fails where the rehearsal head's value differs from B's: a converted value is a
// kept protection, named with the R4 rule the enforcement build applies there.
func r4RequireRaw(t *testing.T, what, rule, baseline, head string) {
	t.Helper()
	if baseline != head {
		t.Errorf("%s: kept protection (R4 rule %s): the rehearsal head's value differs from B's (B %s; head %s)", what, rule, r4PreparedShape(baseline), r4PreparedShape(head))
	}
}

// identifierRehearsalSite is one call expression of a tree: its file, line, enclosing function,
// the helper it calls, its expression and the whole source line it stands on, which beside the
// other tree's line is the diff that moved it.
type identifierRehearsalSite struct {
	File       string `json:"file"`
	Line       int    `json:"line"`
	Function   string `json:"function"`
	Operation  string `json:"operation"`
	Expression string `json:"expression"`
	Source     string `json:"source_line"`
	Signature  string `json:"signature"`
}

// identifierRehearsalKept is one call of the lonecr package or conversion site the image keeps:
// beside the B call of the same function and arguments it replaces, beside the H call it keeps
// (a kept protection), or a call no B or H tree holds, which a later commit wrote.
type identifierRehearsalKept struct {
	Site     identifierRehearsalSite  `json:"site"`
	BaseCall *identifierRehearsalSite `json:"b_call_replaced,omitempty"`
	HeadCall *identifierRehearsalSite `json:"h_call_kept,omitempty"`
	Verdict  string                   `json:"verdict"`
}

type identifierRehearsalCensus struct {
	BaseCommit      string                          `json:"b_commit"`
	HeadCommit      string                          `json:"h_commit"`
	ImageCommit     string                          `json:"image_commit"`
	Search          string                          `json:"search"`
	FilesRead       map[string]int                  `json:"files_read"`
	Calls           []identifierRehearsalKept       `json:"kept_code"`
	HeadConversions []identifierRehearsalSite       `json:"h_conversion_sites"`
	LaterWrites     []identifierRehearsalLaterWrite `json:"later_writes"`
	Problems        []string                        `json:"problems"`
}

// identifierRehearsalCensusSearch is the search the census runs over each tree
// (identifierRehearsalSites), which its record names beside the commits it searched and the files
// it read, so that an empty list of kept calls proves a census that ran.
const identifierRehearsalCensusSearch = "each call of the lonecr package, each call of B's pmdoc lone-CR helpers and each SQL text that rewrites a lone CR, in the non-test Go files of the tree outside internal/lonecr"

const (
	identifierRehearsalReplaced  = "replaces-b-call"
	identifierRehearsalKeptH     = "kept-h-protection"
	identifierRehearsalLaterCall = "later-commit-call"
)

func identifierRehearsalSyntax(node ast.Node) string {
	var out bytes.Buffer
	_ = format.Node(&out, token.NewFileSet(), node)
	return out.String()
}

var identifierRehearsalPmdocHelpers = []string{"LoneCRLineFeeds", "HoldsALoneCR", "loneCRAt"}

// identifierRehearsalSites lists each call of the lonecr package, each call of B's pmdoc lone-CR
// helpers, and each SQL text that rewrites a lone CR, in files of a tree outside its tests and
// the lonecr package itself, and answers how many files it read. A site's signature is its file,
// function, helper (B's loneCRAt is lonecr's At) and arguments, so a call moved from pmdoc to
// lonecr keeps its signature.
func identifierRehearsalSites(files map[string][]byte) ([]identifierRehearsalSite, int, error) {
	var sites []identifierRehearsalSite
	read := 0
	for _, path := range slices.Sorted(maps.Keys(files)) {
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.Contains(path, "/internal/lonecr/") {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, files[path], 0)
		if err != nil {
			return nil, 0, fmt.Errorf("parse %s: %w", path, err)
		}
		read++
		lines := strings.Split(string(files[path]), "\n")
		lineOf := func(pos token.Pos) (int, string) {
			line := fset.Position(pos).Line
			return line, strings.TrimSpace(lines[line-1])
		}
		aliases := map[string]string{}
		for _, spec := range file.Imports {
			value, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return nil, 0, err
			}
			for _, pkg := range []string{"lonecr", "pmdoc"} {
				if strings.HasSuffix(value, "/"+pkg) {
					alias := pkg
					if spec.Name != nil {
						alias = spec.Name.Name
					}
					aliases[alias] = pkg
				}
			}
		}
		for _, declaration := range file.Decls {
			function := "<package>"
			if fn, ok := declaration.(*ast.FuncDecl); ok {
				function = fn.Name.Name
				if fn.Recv != nil {
					function = identifierRehearsalSyntax(fn.Recv.List[0].Type) + "." + function
				}
			}
			ast.Inspect(declaration, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				pkg, name := "", ""
				switch fn := call.Fun.(type) {
				case *ast.SelectorExpr:
					if ident, ok := fn.X.(*ast.Ident); ok {
						pkg, name = aliases[ident.Name], fn.Sel.Name
					}
				case *ast.Ident:
					if file.Name.Name == "pmdoc" {
						pkg, name = "pmdoc", fn.Name
					}
				}
				if pkg == "lonecr" || pkg == "pmdoc" && slices.Contains(identifierRehearsalPmdocHelpers, name) {
					args := make([]string, 0, len(call.Args))
					for _, arg := range call.Args {
						args = append(args, identifierRehearsalSyntax(arg))
					}
					helper := name
					if helper == "loneCRAt" {
						helper = "At"
					}
					line, source := lineOf(call.Pos())
					sites = append(sites, identifierRehearsalSite{File: path, Line: line, Function: function,
						Operation: pkg + "." + name, Expression: identifierRehearsalSyntax(call), Source: source,
						Signature: path + "|" + function + "|" + helper + "(" + strings.Join(args, ", ") + ")"})
				}
				for _, arg := range call.Args {
					literal, ok := arg.(*ast.BasicLit)
					if !ok || literal.Kind != token.STRING {
						continue
					}
					value, err := strconv.Unquote(literal.Value)
					if err == nil && strings.Contains(strings.ToLower(value), "regexp_replace") && strings.Contains(value, `\r(?!\n)`) {
						line, source := lineOf(literal.Pos())
						sites = append(sites, identifierRehearsalSite{File: path, Line: line, Function: function,
							Operation: "sql.regexp_replace", Expression: value, Source: source, Signature: path + "|" + function + "|sql|" + value})
					}
				}
				return true
			})
		}
	}
	return sites, read, nil
}

// identifierRehearsalJudgeCode lists the code the image keeps of H: each lonecr call and SQL
// conversion of image, paired one to one with B's call of the same signature it replaces, or
// with H's it keeps, which fails, or with neither, a later commit's.
func identifierRehearsalJudgeCode(base, head, image map[string][]byte) (identifierRehearsalCensus, error) {
	// An image that keeps no lonecr call, as B's own image standing in keeps none, still records its
	// list, beside the proof that the search ran.
	census := identifierRehearsalCensus{Search: identifierRehearsalCensusSearch, FilesRead: map[string]int{}, Calls: []identifierRehearsalKept{}}
	var trees [3][]identifierRehearsalSite
	for i, tree := range []struct {
		name  string
		files map[string][]byte
	}{{"b", base}, {"h", head}, {"image", image}} {
		sites, read, err := identifierRehearsalSites(tree.files)
		if err != nil {
			return census, err
		}
		trees[i], census.FilesRead[tree.name] = sites, read
	}
	b, h, target := trees[0], trees[1], trees[2]
	index := func(sites []identifierRehearsalSite) map[string][]identifierRehearsalSite {
		bySignature := map[string][]identifierRehearsalSite{}
		for _, site := range sites {
			bySignature[site.Signature] = append(bySignature[site.Signature], site)
		}
		return bySignature
	}
	baseSites, headSites := index(b), index(h)
	inBase := index(b)
	for _, site := range h {
		if strings.HasPrefix(site.Operation, "lonecr.") || site.Operation == "sql.regexp_replace" {
			if len(inBase[site.Signature]) == 0 {
				census.HeadConversions = append(census.HeadConversions, site)
			}
		}
	}
	for _, site := range target {
		if !strings.HasPrefix(site.Operation, "lonecr.") && site.Operation != "sql.regexp_replace" {
			continue
		}
		kept := identifierRehearsalKept{Site: site, Verdict: identifierRehearsalLaterCall}
		if matches := baseSites[site.Signature]; len(matches) > 0 {
			replaced := matches[0]
			baseSites[site.Signature] = matches[1:]
			kept.BaseCall, kept.Verdict = &replaced, identifierRehearsalReplaced
		} else if matches := headSites[site.Signature]; len(matches) > 0 {
			protection := matches[0]
			headSites[site.Signature] = matches[1:]
			kept.HeadCall, kept.Verdict = &protection, identifierRehearsalKeptH
			census.Problems = append(census.Problems, fmt.Sprintf("kept H protection %s:%d %s %s", site.File, site.Line, site.Function, site.Expression))
		}
		census.Calls = append(census.Calls, kept)
	}
	return census, nil
}

// identifierRehearsalFunction is one function of a tree: where it stands, its whole text, and
// the functions it calls, each by the directory and name it can resolve to.
type identifierRehearsalFunction struct {
	File  string
	Line  int
	Key   string
	Text  string
	Calls []string
}

const identifierRehearsalModule = "github.com/sjawhar/envoy/"

// identifierRehearsalFunctions is every function of the module's non-test files in files, by key
// (directory|enclosing function as identifierRehearsalSites names it). A reference resolves by
// name: pkg.F to F of pkg's directory, a bare F to F of the same directory, and x.M to each method
// M of the same directory. A method of another package that a field or a value calls resolves to
// nothing, so a later write only such a call reaches stays unmet rather than counted as driven.
func identifierRehearsalFunctions(files map[string][]byte) map[string]*identifierRehearsalFunction {
	functions := map[string]*identifierRehearsalFunction{}
	for _, path := range slices.Sorted(maps.Keys(files)) {
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, files[path], 0)
		if err != nil {
			continue
		}
		dir := filepath.Dir(path)
		imports := map[string]string{}
		for _, spec := range file.Imports {
			value, _ := strconv.Unquote(spec.Path.Value)
			if !strings.HasPrefix(value, identifierRehearsalModule) {
				continue
			}
			alias := filepath.Base(value)
			if spec.Name != nil {
				alias = spec.Name.Name
			}
			imports[alias] = "packages/envoy/" + strings.TrimPrefix(value, identifierRehearsalModule)
		}
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			name := fn.Name.Name
			if fn.Recv != nil {
				name = identifierRehearsalSyntax(fn.Recv.List[0].Type) + "." + name
			}
			function := &identifierRehearsalFunction{File: path, Line: fset.Position(fn.Pos()).Line, Key: dir + "|" + name, Text: identifierRehearsalSyntax(fn)}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				switch ref := node.(type) {
				case *ast.Ident:
					function.Calls = append(function.Calls, dir+"|"+ref.Name)
				case *ast.SelectorExpr:
					if ident, ok := ref.X.(*ast.Ident); ok && imports[ident.Name] != "" {
						function.Calls = append(function.Calls, imports[ident.Name]+"|"+ref.Sel.Name)
						return false
					}
					function.Calls = append(function.Calls, dir+"|*."+ref.Sel.Name)
				}
				return true
			})
			functions[function.Key] = function
		}
	}
	return functions
}

// identifierRehearsalReach is each function the functions named start reach through calls, with
// the chain of keys from a start to it.
func identifierRehearsalReach(functions map[string]*identifierRehearsalFunction, start []string) map[string][]string {
	methods := map[string][]string{}
	for key := range functions {
		dir, name, _ := strings.Cut(key, "|")
		if dot := strings.LastIndex(name, "."); dot >= 0 {
			methods[dir+"|*."+name[dot+1:]] = append(methods[dir+"|*."+name[dot+1:]], key)
		}
	}
	resolve := func(ref string) []string {
		if functions[ref] != nil {
			return []string{ref}
		}
		return methods[ref]
	}
	chains := map[string][]string{}
	var queue []string
	for _, ref := range start {
		for _, key := range resolve(ref) {
			if chains[key] == nil {
				chains[key] = []string{key}
				queue = append(queue, key)
			}
		}
	}
	for len(queue) > 0 {
		key := queue[0]
		queue = queue[1:]
		for _, ref := range functions[key].Calls {
			for _, next := range resolve(ref) {
				if chains[next] == nil {
					chains[next] = append(slices.Clone(chains[key]), next)
					queue = append(queue, next)
				}
			}
		}
	}
	return chains
}

// identifierRehearsalLaterWrite is a function of the image that calls the kept lonecr package and
// whose text neither B's nor H's tree holds: a write a commit after H added or changed. A row
// whose route reaches it drives it; one no row reaches stays unmet.
type identifierRehearsalLaterWrite struct {
	Function       string                    `json:"function"`
	File           string                    `json:"file"`
	Line           int                       `json:"line"`
	Calls          []identifierRehearsalSite `json:"kept_calls"`
	InB            bool                      `json:"in_b"`
	InH            bool                      `json:"in_h"`
	ChangingCommit string                    `json:"changing_commit,omitempty"`
	DrivenBy       []string                  `json:"driven_by_rows"`
	Chain          []string                  `json:"handler_chain,omitempty"`
	Verdict        string                    `json:"verdict"`
}

// identifierRehearsalLaterWrites is each function of image that calls the kept lonecr package,
// apart from B's own calls it moved, and whose text differs from B's and from H's. A call outside
// any function body is one too, which no route can reach and which so stays unmet.
func identifierRehearsalLaterWrites(census identifierRehearsalCensus, base, head, image map[string]*identifierRehearsalFunction) []identifierRehearsalLaterWrite {
	byFunction := map[string]*identifierRehearsalLaterWrite{}
	var order []string
	for _, kept := range census.Calls {
		if kept.Verdict == identifierRehearsalReplaced {
			continue
		}
		key := filepath.Dir(kept.Site.File) + "|" + kept.Site.Function
		write := byFunction[key]
		if write == nil {
			function, b, h := image[key], base[key], head[key]
			if function != nil && (b != nil && b.Text == function.Text || h != nil && h.Text == function.Text) {
				continue
			}
			write = &identifierRehearsalLaterWrite{Function: key, File: kept.Site.File, Line: kept.Site.Line, InB: b != nil, InH: h != nil, Verdict: "unmet"}
			if function != nil {
				write.Line = function.Line
			}
			byFunction[key] = write
			order = append(order, key)
		}
		write.Calls = append(write.Calls, kept.Site)
	}
	writes := make([]identifierRehearsalLaterWrite, 0, len(order))
	for _, key := range order {
		writes = append(writes, *byFunction[key])
	}
	return writes
}

func identifierRehearsalReadTree(root string) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := filepath.WalkDir(filepath.Join(root, "packages", "envoy"), func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(relative)], err = os.ReadFile(path)
		return err
	})
	return files, err
}

func identifierRehearsalWriteJSON(t testing.TB, path string, value any) {
	t.Helper()
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o755)
	}
	if err == nil {
		err = os.WriteFile(path, append(encoded, '\n'), 0o644)
	}
	if err != nil {
		t.Fatalf("write rehearsal evidence %s: %v", path, err)
	}
}

// identifierRehearsalCommit is one commit of the image's history and the files it changed.
type identifierRehearsalCommit struct {
	Commit  string   `json:"commit"`
	Subject string   `json:"subject"`
	Files   []string `json:"files"`
}

// identifierRehearsalHistory is what the launcher reads from git: B, H's enforcement commit, the
// main T the image reverts it from, the image's source, each commit after B up to T but the
// enforcement commit (Changes, newest first), and the commits from T to the image's source that
// revert it (Resolution).
type identifierRehearsalHistory struct {
	Base        string                      `json:"b_commit"`
	Enforcement string                      `json:"enforcement_commit"`
	Target      string                      `json:"t_commit"`
	Image       string                      `json:"image_commit"`
	Changes     []identifierRehearsalCommit `json:"changes"`
	Resolution  []identifierRehearsalCommit `json:"resolution"`
}

func (history identifierRehearsalHistory) laterFiles() map[string]bool {
	files := map[string]bool{}
	for _, change := range history.Changes {
		for _, path := range change.Files {
			files[path] = true
		}
	}
	return files
}

// identifierRehearsalChangingCommit is the newest commit of history.Changes that changed one of
// paths, "" where none did.
func identifierRehearsalChangingCommit(paths []string, history identifierRehearsalHistory) string {
	for _, change := range history.Changes {
		for _, path := range paths {
			if slices.Contains(change.Files, path) {
				return change.Commit
			}
		}
	}
	return ""
}

// identifierRehearsalRowFiles is each file of the image's API package that holds the row's route
// declaration, its handler or a function of its boundary or via names.
func identifierRehearsalRowFiles(entry identifierInventoryEntry, files map[string][]byte) []string {
	named := regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*\.go`).FindAllString(entry.Boundary+" "+strings.Join(entry.Via, " "), -1)
	symbols := map[string]bool{}
	for _, word := range strings.Fields(entry.Boundary + " " + strings.Join(entry.Via, " ")) {
		if !strings.Contains(word, ".go") {
			symbols[word] = true
		}
	}
	parsed := map[string]*ast.File{}
	needed := map[string]bool{}
	method := "http.Method" + strings.ToUpper(entry.Method[:1]) + strings.ToLower(entry.Method[1:])
	for path, source := range files {
		if !strings.Contains(path, "/internal/dispatch/api/") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, source, 0)
		if err != nil {
			continue
		}
		parsed[path] = file
		base := filepath.Base(path)
		if slices.Contains(named, base) {
			needed[path] = true
		}
		if strings.HasPrefix(base, "route_") && bytes.Contains(source, []byte("Pattern: "+strconv.Quote(entry.Pattern))) && bytes.Contains(source, []byte(method)) ||
			strings.HasPrefix(base, "route_") && regexp.MustCompile(`Pattern:\s+`+regexp.QuoteMeta(strconv.Quote(entry.Pattern))).Match(source) && bytes.Contains(source, []byte(method)) {
			needed[path] = true
			ast.Inspect(file, func(node ast.Node) bool {
				if pair, ok := node.(*ast.KeyValueExpr); ok {
					if key, ok := pair.Key.(*ast.Ident); ok && key.Name == "Handler" {
						if handler, ok := pair.Value.(*ast.SelectorExpr); ok {
							symbols[handler.Sel.Name] = true
						}
					}
				}
				return true
			})
		}
	}
	for path, file := range parsed {
		for _, declaration := range file.Decls {
			if fn, ok := declaration.(*ast.FuncDecl); ok && symbols[fn.Name.Name] {
				needed[path] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(needed))
}

// identifierRehearsalRewrite is req with each lone CR of its path, body and headers, raw, JSON
// escaped, percent-encoded, or JSON escaped and then percent-encoded (a JSON value in a query
// parameter, as the ?actor of a multipart upload is sent), written as replacement; a CRLF and a
// literal backslash-r stay. It answers how many it rewrote.
func identifierRehearsalRewrite(req identifierBuiltRequest, replacement string) (identifierBuiltRequest, int) {
	count := 0
	rewrite := func(value string) string {
		var out strings.Builder
		for index := 0; index < len(value); index++ {
			rest := value[index:]
			switch {
			case rest[0] == '\r' && !strings.HasPrefix(rest, "\r\n"):
				out.WriteString(replacement)
				count++
			case strings.HasPrefix(rest, `\r`) && !strings.HasPrefix(rest, `\r\n`) && (index == 0 || value[index-1] != '\\'):
				out.WriteString(replacement)
				count++
				index++
			case len(rest) >= 3 && strings.EqualFold(rest[:3], "%0d") && !(len(rest) >= 6 && strings.EqualFold(rest[3:6], "%0a")):
				out.WriteString(replacement)
				count++
				index += 2
			case len(rest) >= 4 && strings.EqualFold(rest[:4], "%5cr") && !(len(rest) >= 8 && strings.EqualFold(rest[4:8], "%5cn")) &&
				(index < 3 || !strings.EqualFold(value[index-3:index], "%5c")):
				out.WriteString(replacement)
				count++
				index += 3
			default:
				out.WriteByte(rest[0])
			}
		}
		return out.String()
	}
	req.Path, req.Body = rewrite(req.Path), rewrite(req.Body)
	headers := http.Header{}
	for key, values := range req.Headers {
		for _, value := range values {
			headers.Add(key, rewrite(value))
		}
	}
	req.Headers = headers
	return req, count
}

func TestIdentifierRehearsalRequestVariantsKeepCRLF(t *testing.T) {
	t.Parallel()
	query := "&actor=" + url.QueryEscape(`{"id":"a\rb","keep":"c\r\nd","literal":"e\\rf"}`)
	req := identifierBuiltRequest{Path: "/a%0Db?keep=x%0D%0Ay" + query, Body: `{"id":"a\rb","keep":"c\r\nd","literal":"e\\rf"}`, Headers: http.Header{"X-Id": {"h\rk"}}}
	got, count := identifierRehearsalRewrite(req, "x")
	wantQuery := "&actor=" + url.QueryEscape(`{"id":"axb","keep":"c\r\nd","literal":"e\\rf"}`)
	if count != 4 || got.Path != "/axb?keep=x%0D%0Ay"+wantQuery || got.Body != `{"id":"axb","keep":"c\r\nd","literal":"e\\rf"}` || got.Headers.Get("X-Id") != "hxk" {
		t.Fatalf("the ordinary-character request is %+v after %d rewrites; want each lone CR alone rewritten", got, count)
	}
	removed, count := identifierRehearsalRewrite(req, "")
	if count != 4 || removed.Body != `{"id":"ab","keep":"c\r\nd","literal":"e\\rf"}` || removed.Path != "/ab?keep=x%0D%0Ay&actor="+url.QueryEscape(`{"id":"ab","keep":"c\r\nd","literal":"e\\rf"}`) {
		t.Fatalf("the CR-removed request is %+v after %d rewrites", removed, count)
	}
}

type identifierRehearsalAnswer struct {
	Status  int         `json:"status"`
	Code    string      `json:"code"`
	Headers http.Header `json:"headers,omitempty"`
	Body    string      `json:"body_b64,omitempty"`
}

func identifierRehearsalAnswerOf(answer httpAnswer) identifierRehearsalAnswer {
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(answer.body, &refusal)
	return identifierRehearsalAnswer{answer.status, refusal.Code, answer.header, base64.StdEncoding.EncodeToString(answer.body)}
}

// identifierRehearsalJudgeAnswer judges the image's answer to a row's lone-CR request. A row no
// commit after B changed gives B's answer as the inventory records it, B's own refusal included.
// A row a later commit changed refuses no lone CR: its status and code are those of the same
// request with an ordinary character and with the CR removed, and where B has the row, B's.
func identifierRehearsalJudgeAnswer(changingCommit string, expected *identifierRehearsalAnswer, lone identifierRehearsalAnswer, others map[string]identifierRehearsalAnswer) []string {
	same := func(a, b identifierRehearsalAnswer) bool { return a.Status == b.Status && a.Code == b.Code }
	if changingCommit == "" {
		if expected == nil {
			return []string{"the row has no B answer and no commit after B changed it"}
		}
		if !same(lone, *expected) {
			return []string{fmt.Sprintf("the lone-CR request answered %d %q, B answers %d %q", lone.Status, lone.Code, expected.Status, expected.Code)}
		}
		return nil
	}
	var problems []string
	for _, variant := range []string{"ordinary-character", "cr-removed"} {
		other, ok := others[variant]
		if !ok {
			problems = append(problems, fmt.Sprintf("changed by %s and not sent with %s", changingCommit, variant))
		} else if !same(lone, other) {
			problems = append(problems, fmt.Sprintf("lone-CR refusal: changed by %s, the lone-CR request answered %d %q and the %s request %d %q", changingCommit, lone.Status, lone.Code, variant, other.Status, other.Code))
		}
	}
	if expected != nil && !same(lone, *expected) {
		problems = append(problems, fmt.Sprintf("changed by %s, the lone-CR request answered %d %q, B answers %d %q", changingCommit, lone.Status, lone.Code, expected.Status, expected.Code))
	}
	return problems
}

func TestIdentifierRehearsalAnswersKeepBsOwnRefusals(t *testing.T) {
	t.Parallel()
	blank := identifierRehearsalAnswer{Status: 400, Code: "FOLLOWER_INPUT"}
	accepted := identifierRehearsalAnswer{Status: 204}
	later := strings.Repeat("a", 40)
	both := map[string]identifierRehearsalAnswer{"ordinary-character": accepted, "cr-removed": accepted}
	for _, c := range []struct {
		name     string
		commit   string
		expected *identifierRehearsalAnswer
		lone     identifierRehearsalAnswer
		others   map[string]identifierRehearsalAnswer
		fails    bool
	}{
		{"an unchanged row keeps B's blank-follower refusal", "", &blank, blank, nil, false},
		{"an unchanged row that accepts what B refuses", "", &blank, accepted, nil, true},
		{"a changed row that refuses its lone-CR request", later, &accepted, blank, both, true},
		{"a changed row that answers as its ordinary request", later, &accepted, accepted, both, false},
		{"a changed row with no ordinary request", later, &accepted, accepted, map[string]identifierRehearsalAnswer{"cr-removed": accepted}, true},
		{"a write B lacks that refuses its lone-CR request", later, nil, blank, both, true},
	} {
		problems := identifierRehearsalJudgeAnswer(c.commit, c.expected, c.lone, c.others)
		if (len(problems) > 0) != c.fails {
			t.Errorf("%s: problems %q", c.name, problems)
		}
		t.Logf("%s: %q", c.name, problems)
	}
}

func TestIdentifierRehearsalCodeCensusNamesEachKeptCall(t *testing.T) {
	t.Parallel()
	const path = "packages/envoy/internal/dispatch/architecture/importer.go"
	base := map[string][]byte{path: []byte("package architecture\nimport \"example/pmdoc\"\nfunc prepare(title, prose string) { prose = pmdoc.LoneCRLineFeeds(prose) }\n")}
	head := map[string][]byte{path: []byte("package architecture\nimport \"example/lonecr\"\nfunc prepare(title, prose string) {\n\ttitle = lonecr.LoneCRLineFeeds(title)\n\tprose = lonecr.LoneCRLineFeeds(prose)\n}\n")}
	moved := map[string][]byte{
		path: []byte("package architecture\nimport scalar \"example/lonecr\"\nfunc prepare(title, prose string) {\n\tprose = scalar.LoneCRLineFeeds(prose)\n}\n"),
		"packages/envoy/internal/dispatch/architecture/importer_test.go": []byte("package architecture\nimport \"example/lonecr\"\nfunc check() { _ = lonecr.LoneCRLineFeeds(\"\") }\n"),
		"packages/envoy/internal/lonecr/lonecr.go":                       []byte("package lonecr\nfunc LoneCRLineFeeds(text string) string { return text }\n"),
		"packages/envoy/internal/dispatch/architecture/README.md":        []byte("lonecr.LoneCRLineFeeds(title)\n"),
	}
	census, err := identifierRehearsalJudgeCode(base, head, moved)
	if err != nil || len(census.Problems) != 0 || len(census.Calls) != 1 || census.Calls[0].Verdict != identifierRehearsalReplaced || census.Calls[0].BaseCall.Line != 3 || census.Calls[0].Site.Line != 4 {
		t.Fatalf("B's moved prose conversion is not listed beside B's call: %+v %v", census, err)
	}
	if want := map[string]int{"b": 1, "h": 1, "image": 1}; !maps.Equal(census.FilesRead, want) {
		t.Fatalf("the census read %v files, want %v: a test file, the lonecr package and a file that is not Go are not searched", census.FilesRead, want)
	}
	census, err = identifierRehearsalJudgeCode(base, head, head)
	if err != nil || len(census.Problems) != 1 || !strings.Contains(census.Problems[0], "LoneCRLineFeeds(title)") || len(census.HeadConversions) != 1 {
		t.Fatalf("H's title protection is not named as kept: %+v %v", census, err)
	}
	t.Log(census.Problems[0])
	later := map[string][]byte{path: []byte("package architecture\nimport \"example/lonecr\"\nfunc prepare(title, prose string) {\n\tprose = lonecr.LoneCRLineFeeds(prose)\n\t_ = lonecr.HoldsALoneCR(title + prose)\n}\n")}
	census, err = identifierRehearsalJudgeCode(base, head, later)
	if err != nil || len(census.Problems) != 0 || len(census.Calls) != 2 || census.Calls[1].Verdict != identifierRehearsalLaterCall {
		t.Fatalf("a later commit's call of the kept package is not listed for the drive: %+v %v", census, err)
	}
	const store = "packages/envoy/internal/dispatch/mergebot/mergebotstore/landing.go"
	sql := map[string][]byte{store: []byte("package mergebotstore\nfunc refuse(tx T, reason string) { tx.Exec(`update s set r=$1 where regexp_replace(r, '\\r(?!\\n)', chr(10), 'g')=$1`, reason) }\n")}
	census, err = identifierRehearsalJudgeCode(nil, sql, sql)
	if err != nil || len(census.Problems) != 1 || census.Calls[0].Site.Operation != "sql.regexp_replace" {
		t.Fatalf("H's SQL conversion is not named as kept: %+v %v", census, err)
	}
	t.Log(census.Problems[0])
}

func TestIdentifierRehearsalImageBindingRefusesSourceFallback(t *testing.T) {
	t.Parallel()
	const index = "sha256:" + "e" + "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	image := identifierRehearsalImage{Image: "example.test/envoy@sha256:" + strings.Repeat("a", 64), PlatformDigest: "sha256:" + strings.Repeat("a", 64),
		IndexDigest: index, SourceCommit: strings.Repeat("c", 40), Container: identifierRehearsalContainer, PodUID: "pod-1"}
	for _, c := range []struct {
		name, runImage, runIndex, binary, commit, want string
		edit                                           func(*identifierRehearsalImage)
	}{
		{"another platform digest", "example.test/envoy@sha256:" + strings.Repeat("b", 64), index, identifierRehearsalExecutable, image.SourceCommit, "the run pins", nil},
		{"the index digest named as the platform", image.Image, index, identifierRehearsalExecutable, image.SourceCommit, "is not pinned by its platform digest", func(i *identifierRehearsalImage) { i.PlatformDigest = index }},
		{"another index", image.Image, "sha256:" + strings.Repeat("f", 64), identifierRehearsalExecutable, image.SourceCommit, "names index", nil},
		{"no pod", image.Image, index, identifierRehearsalExecutable, image.SourceCommit, "of a named pod", func(i *identifierRehearsalImage) { i.PodUID = "" }},
		{"a source-built executable", image.Image, index, os.Args[0], image.SourceCommit, "cannot stand in for the image", nil},
		{"another source", image.Image, index, os.Args[0], strings.Repeat("d", 40), "names source", nil},
	} {
		bound := image
		if c.edit != nil {
			c.edit(&bound)
		}
		err := bound.validate(c.runImage, c.runIndex, c.binary, c.commit)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want a refusal naming %q", c.name, err, c.want)
			continue
		}
		t.Logf("%s: %v", c.name, err)
	}
}

func TestIdentifierRehearsalLaterWritesAreFunctionsNeitherTreeHolds(t *testing.T) {
	t.Parallel()
	const api = "packages/envoy/internal/dispatch/api/"
	tree := func(handler string) map[string][]byte {
		return map[string][]byte{api + "route.go": []byte("package api\nvar r = routeDecl{Pattern: \"/api/v1/x\", Handler: (*server).handle}\n"),
			api + "handle.go": []byte("package api\nimport \"github.com/sjawhar/envoy/internal/lonecr\"\nfunc (s *server) handle(v string) {\n" + handler + "}\nfunc other(v string) bool { return lonecr.HoldsALoneCR(v) }\n")}
	}
	base, head := tree("\t_ = v\n"), tree("\t_ = v\n")
	image := tree("\t_ = lonecr.HoldsALoneCR(v)\n")
	census, err := identifierRehearsalJudgeCode(base, head, image)
	if err != nil {
		t.Fatal(err)
	}
	writes := identifierRehearsalLaterWrites(census, identifierRehearsalFunctions(base), identifierRehearsalFunctions(head), identifierRehearsalFunctions(image))
	if len(writes) != 1 || writes[0].Function != "packages/envoy/internal/dispatch/api|*server.handle" || !writes[0].InB || !writes[0].InH {
		t.Fatalf("a pre-H handler a later commit changed to call kept code is not its one later write: %+v", writes)
	}
	reach := identifierRehearsalReach(identifierRehearsalFunctions(image), []string{"packages/envoy/internal/dispatch/api|*.handle"})
	if chain := reach[writes[0].Function]; len(chain) != 1 {
		t.Fatalf("the route's handler does not reach the write: %v", reach)
	}
	if _, ok := reach["packages/envoy/internal/dispatch/api|other"]; ok {
		t.Fatal("a function no handler calls was reached")
	}
}

type identifierRehearsalExchange struct {
	Request *identifierSentRequest    `json:"request"`
	Answer  identifierRehearsalAnswer `json:"answer"`
	Window  identifierTimeWindow      `json:"window"`
}

// identifierRehearsalRow is the evidence of one inventory refusal row.
type identifierRehearsalRow struct {
	ID             string                                  `json:"id"`
	Method         string                                  `json:"method"`
	Pattern        string                                  `json:"pattern"`
	Field          string                                  `json:"field"`
	Branch         string                                  `json:"branch"`
	Form           string                                  `json:"form"`
	Files          []string                                `json:"route_and_handler_files"`
	ChangingCommit string                                  `json:"changing_commit,omitempty"`
	Expectation    *identifierRehearsalAnswer              `json:"b_expectation"`
	LoneCR         *identifierRehearsalExchange            `json:"lone_cr"`
	Variants       map[string]*identifierRehearsalExchange `json:"variants,omitempty"`
	Verdict        string                                  `json:"verdict"`
	Problems       []string                                `json:"problems,omitempty"`
}

type identifierRehearsalReport struct {
	Notice       string                       `json:"notice"`
	Role         string                       `json:"role"`
	Image        *identifierRehearsalImage    `json:"image"`
	SourceOnly   bool                         `json:"source_only"`
	InventorySHA string                       `json:"inventory_sha256"`
	Census       identifierRehearsalCensus    `json:"kept_code"`
	History      identifierRehearsalHistory   `json:"history"`
	Rows         []*identifierRehearsalRow    `json:"rows"`
	APIHosts     []identifierRehearsalAPIHost `json:"api_host_harnesses"`
	R4Run        bool                         `json:"r4_run"`
	Problems     []string                     `json:"problems,omitempty"`
	Passed       bool                         `json:"passed"`
}

// identifierRehearsalAPIHost records the API-host harness a role's nil-Envoy claim cases run
// (startR4APIHostProcess): a host built from the role's exact source tree, not the role's
// cmd/dispatch, with the source lines that make the branch unreachable through that tree's
// normal startup, read again from the tree the run holds.
type identifierRehearsalAPIHost struct {
	Role      string   `json:"role"`
	Commit    string   `json:"commit"`
	Label     string   `json:"label"`
	Binary    string   `json:"binary"`
	SHA256    string   `json:"binary_sha256"`
	Unreached []string `json:"normal_startup_replaces_empty_envoy_url"`
}

// identifierRehearsalDefaultEnvoy is where tree's cmd/dispatch gives an empty ENVOY_URL its
// default: the non-empty constant defaultEnvoyURL, and the assignment of it under a test of an
// empty value. Without both a normal start could leave Envoy nil, and the image itself would have
// to answer the nil-Envoy cases.
func identifierRehearsalDefaultEnvoy(files map[string][]byte) ([]string, error) {
	var constant, assigned []string
	for _, path := range slices.Sorted(maps.Keys(files)) {
		if !strings.HasPrefix(path, "packages/envoy/cmd/dispatch/") || strings.Contains(strings.TrimPrefix(path, "packages/envoy/cmd/dispatch/"), "/") {
			continue
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, files[path], 0)
		if err != nil {
			return nil, err
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.ValueSpec:
				for i, name := range n.Names {
					if name.Name != "defaultEnvoyURL" || i >= len(n.Values) {
						continue
					}
					if literal, ok := n.Values[i].(*ast.BasicLit); ok && literal.Kind == token.STRING && len(literal.Value) > 2 {
						constant = append(constant, fmt.Sprintf("%s:%d %s", path, fset.Position(n.Pos()).Line, identifierRehearsalSyntax(n)))
					}
				}
			case *ast.IfStmt:
				test, ok := n.Cond.(*ast.BinaryExpr)
				if !ok || test.Op != token.EQL || identifierRehearsalSyntax(test.Y) != `""` {
					return true
				}
				for _, statement := range n.Body.List {
					if assign, ok := statement.(*ast.AssignStmt); ok && len(assign.Rhs) == 1 && identifierRehearsalSyntax(assign.Rhs[0]) == "defaultEnvoyURL" &&
						identifierRehearsalSyntax(assign.Lhs[0]) == identifierRehearsalSyntax(test.X) {
						assigned = append(assigned, fmt.Sprintf("%s:%d if %s { %s }", path, fset.Position(n.Pos()).Line, identifierRehearsalSyntax(test), identifierRehearsalSyntax(assign)))
					}
				}
			}
			return true
		})
	}
	if len(constant) == 0 || len(assigned) == 0 {
		return nil, fmt.Errorf("cmd/dispatch does not give an empty ENVOY_URL a non-empty default (constant %q, assignment %q), so a normal start can leave Envoy nil", constant, assigned)
	}
	return append(constant, assigned...), nil
}

func TestIdentifierRehearsalDefaultEnvoyIsReadFromTheTree(t *testing.T) {
	t.Parallel()
	const path = "packages/envoy/cmd/dispatch/boot.go"
	kept := map[string][]byte{path: []byte("package main\nconst defaultEnvoyURL = \"http://127.0.0.1:9020\"\nfunc boot(envoyURL string) string {\n\tif envoyURL == \"\" {\n\t\tenvoyURL = defaultEnvoyURL\n\t}\n\treturn envoyURL\n}\n")}
	if evidence, err := identifierRehearsalDefaultEnvoy(kept); err != nil || len(evidence) != 2 {
		t.Fatalf("the default of a tree that keeps it was not read: %q %v", evidence, err)
	}
	dropped := map[string][]byte{path: []byte("package main\nconst defaultEnvoyURL = \"http://127.0.0.1:9020\"\nfunc boot(envoyURL string) string { return envoyURL }\n")}
	if _, err := identifierRehearsalDefaultEnvoy(dropped); err == nil {
		t.Fatal("a tree whose startup keeps an empty ENVOY_URL was taken as one that cannot")
	} else {
		t.Log(err)
	}
}

// identifierRehearsalForm is the row's lone-CR form the rehearsal sends: the inventory's control
// form, or for a row with none its first lone-CR form another row answers.
func identifierRehearsalForm(entry identifierInventoryEntry, byID map[string]identifierInventoryEntry, reg registeredEntryBuilder) (string, identifierFormSpec, error) {
	wanted := ""
	if entry.Control != nil {
		wanted = entry.Control.Form
	}
	for _, form := range reg.Forms {
		spec, err := classifyIdentifierForm(entry, byID, form)
		if err != nil {
			return "", spec, err
		}
		if wanted != "" && spec.CanonicalForm == wanted || wanted == "" && spec.Class == formClassAnsweredBy {
			return form, spec, nil
		}
	}
	return "", identifierFormSpec{}, fmt.Errorf("%s registers no lone-CR form %q", entry.ID, wanted)
}

// TestIdentifierRefusalsRehearsalLive drives the rehearsal image: it lists the H code the image
// keeps beside the B calls it replaces, sends each inventory refusal row's lone-CR request to the
// image, and judges each answer by B's or by the same request with the CR replaced or removed
// where a commit after B changed the row.
func TestIdentifierRefusalsRehearsalLive(t *testing.T) {
	inputs := loadIdentifierRefusalsInputs(t)
	if inputs.Mode != idRefModeRehearsal {
		t.Fatalf("%s=%s; the rehearsal runs in mode %s", idRefModeEnv, inputs.Mode, idRefModeRehearsal)
	}
	directory := os.Getenv(idRefRehearsalEvidenceDirEnv)
	if directory == "" {
		t.Fatalf("%s is required", idRefRehearsalEvidenceDirEnv)
	}
	inventory, inventorySHA := readIdentifierInventory(t)
	byID := make(map[string]identifierInventoryEntry, len(inventory.Entries))
	for _, entry := range inventory.Entries {
		byID[entry.ID] = entry
	}
	report := identifierRehearsalReport{Notice: idRefRehearsalBanner, Role: inputs.Head.Role, Image: inputs.Head.RehearsalImage,
		SourceOnly: inputs.Head.RehearsalImage == nil, InventorySHA: inventorySHA}
	t.Cleanup(func() {
		report.Passed = !t.Failed()
		identifierRehearsalWriteJSON(t, filepath.Join(directory, "rehearsal-report.json"), report)
	})
	t.Logf("ROLE=%s NOTICE: %s", inputs.Head.Role, idRefRehearsalBanner)

	raw, err := os.ReadFile(os.Getenv(idRefRehearsalHistoryEnv))
	if err != nil {
		t.Fatalf("%s: %v", idRefRehearsalHistoryEnv, err)
	}
	if err := json.Unmarshal(raw, &report.History); err != nil {
		t.Fatalf("%s: %v", idRefRehearsalHistoryEnv, err)
	}
	if report.History.Base != inputs.Base.DispatchCommit || report.History.Image != inputs.Head.DispatchCommit {
		t.Fatalf("the history names B %s and image %s; the run's B is %s and its image source %s", report.History.Base, report.History.Image, inputs.Base.DispatchCommit, inputs.Head.DispatchCommit)
	}
	tree := func(root string) map[string][]byte {
		files, err := identifierRehearsalReadTree(root)
		if err != nil {
			t.Fatalf("read the source tree %s: %v", root, err)
		}
		return files
	}
	imageFiles := tree(inputs.Head.SourceTree.Dir)
	baseFiles, headFiles := tree(inputs.Base.SourceTree.Dir), tree(os.Getenv(idRefRehearsalHeadTreeEnv))
	report.Census, err = identifierRehearsalJudgeCode(baseFiles, headFiles, imageFiles)
	if err != nil {
		t.Fatal(err)
	}
	report.Census.BaseCommit, report.Census.HeadCommit, report.Census.ImageCommit = report.History.Base, report.History.Enforcement, report.History.Image
	imageFunctions := identifierRehearsalFunctions(imageFiles)
	report.Census.LaterWrites = identifierRehearsalLaterWrites(report.Census, identifierRehearsalFunctions(baseFiles), identifierRehearsalFunctions(headFiles), imageFunctions)
	for i := range report.Census.LaterWrites {
		write := &report.Census.LaterWrites[i]
		write.ChangingCommit = identifierRehearsalChangingCommit([]string{write.File}, report.History)
	}
	report.Problems = append(report.Problems, report.Census.Problems...)
	for _, problem := range report.Census.Problems {
		t.Error(problem)
	}

	dispatchSlots.reserve(t, 3)
	rig := newIdentifierSharedRig(t, inputs.IssuerBin)
	h := &identifierRefusalsHarness{topT: t, Inputs: inputs, Inventory: inventory, ByID: byID, Rig: rig, Coverage: newIdentifierCoverageTracker(),
		baseOnDB: map[string]*identifierRoleStack{}, hookStacks: map[string]*identifierRoleStack{}}
	rig.nextUserAgent = h.nextUserAgent
	idRefRegistryMu.Lock()
	builders := maps.Clone(idRefEntryBuilders)
	githubEntries := maps.Clone(idRefGitHubEntries)
	ownStackEntries := maps.Clone(idRefOwnStackEntries)
	idRefRegistryMu.Unlock()
	head := h.ensureHeadStack(t)
	t.Cleanup(func() { head.stop(t) })
	var hook *identifierRoleStack
	hookStack := func() *identifierRoleStack {
		if hook == nil {
			hook = startIdentifierRoleStackWith(t, inputs.Head.Role+"-hook", inputs.Head, rig, identifierStackOptions{DisableNATS: true})
			t.Cleanup(func() { hook.stop(t) })
		}
		return hook
	}

	for _, entry := range inventory.Entries {
		if entry.Class != entryClassRefuses || entry.Unreachable {
			continue
		}
		row := &identifierRehearsalRow{ID: entry.ID, Method: entry.Method, Pattern: entry.Pattern, Field: entry.Field, Branch: entry.Branch, Verdict: "not-run"}
		report.Rows = append(report.Rows, row)
		row.Files = identifierRehearsalRowFiles(entry, imageFiles)
		row.ChangingCommit = identifierRehearsalChangingCommit(row.Files, report.History)
		var start []string
		for _, path := range row.Files {
			for key, function := range imageFunctions {
				if function.File == path && slices.ContainsFunc(append(slices.Clone(entry.Via), strings.Fields(entry.Boundary)...), func(name string) bool {
					return strings.HasSuffix(key, "|"+name) || strings.HasSuffix(key, "."+name)
				}) {
					start = append(start, key)
				}
			}
		}
		if handler := identifierRehearsalHandler(entry, imageFiles); handler != "" {
			start = append(start, "packages/envoy/internal/dispatch/api|*."+handler)
		}
		reach := identifierRehearsalReach(imageFunctions, start)
		for i := range report.Census.LaterWrites {
			write := &report.Census.LaterWrites[i]
			if chain, ok := reach[write.Function]; ok {
				write.DrivenBy = append(write.DrivenBy, entry.ID)
				if write.Chain == nil {
					write.Chain = chain
				}
				if row.ChangingCommit == "" {
					row.ChangingCommit = write.ChangingCommit
				}
			}
		}
		t.Run(entry.ID, func(t *testing.T) {
			defer func() {
				for _, problem := range row.Problems {
					t.Error(problem)
				}
				switch {
				case t.Failed() && len(row.Problems) == 0:
					row.Problems = append(row.Problems, "the case failed before its verdict")
					row.Verdict = "fail"
				case len(row.Problems) > 0:
					row.Verdict = "fail"
				default:
					row.Verdict = "pass"
				}
				identifierRehearsalWriteJSON(t, filepath.Join(directory, "rows", entry.ID+".json"), row)
			}()
			reg, ok := builders[entry.ID]
			if !ok {
				row.Problems = append(row.Problems, "no request builder is registered for the row")
				return
			}
			form, spec, err := identifierRehearsalForm(entry, byID, reg)
			if err != nil {
				row.Problems = append(row.Problems, err.Error())
				return
			}
			row.Form = form
			row.Expectation = &identifierRehearsalAnswer{Status: spec.WarningStatus, Code: spec.WarningCode}
			target := head
			switch {
			case githubEntries[entry.ID]:
				target = h.startGitHubEntryStack(t, entry.ID, inputs.Head, entry.TestHook)
			case ownStackEntries[entry.ID]:
				target = h.startEntryStack(t, inputs.Head, identifierStackOptions{DisableNATS: entry.TestHook})
			case entry.TestHook:
				target = hookStack()
			}
			send := func(variant, replacement string) *identifierRehearsalExchange {
				env := &identifierCaseEnv{Stack: target, Project: idRefProjectKey, Form: form, Seq: h.caseSeq(entry.ID, form+"|"+variant)}
				req := reg.Builder(t, env, entry, form)
				if _, count := identifierRehearsalRewrite(req, "\r"); count == 0 {
					t.Fatalf("the %s form of the row's builder sends no lone CR", form)
				}
				if variant != "lone-cr" {
					req, _ = identifierRehearsalRewrite(req, replacement)
				}
				req.UserAgent = h.nextUserAgent("rehearsal-" + entry.ID + "-" + variant)
				answer, window, _ := target.sendBuilt(t, req)
				return &identifierRehearsalExchange{Request: target.sentRequest(req, entry.Pattern), Answer: identifierRehearsalAnswerOf(answer), Window: window}
			}
			row.LoneCR = send("lone-cr", "")
			others := map[string]identifierRehearsalAnswer{}
			if row.ChangingCommit != "" {
				row.Variants = map[string]*identifierRehearsalExchange{"ordinary-character": send("ordinary-character", "x"), "cr-removed": send("cr-removed", "")}
				for name, exchange := range row.Variants {
					others[name] = exchange.Answer
				}
			}
			row.Problems = append(row.Problems, identifierRehearsalJudgeAnswer(row.ChangingCommit, row.Expectation, row.LoneCR.Answer, others)...)
		})
	}

	// A later write is driven once a row whose route reaches it ran its lone-CR, ordinary-character
	// and CR-removed requests and passed; any other stays unmet.
	verdicts := map[string]string{}
	for _, row := range report.Rows {
		verdicts[row.ID] = row.Verdict
		if row.Verdict != "pass" {
			report.Problems = append(report.Problems, row.ID+": "+strings.Join(row.Problems, "; "))
		}
	}
	for i := range report.Census.LaterWrites {
		write := &report.Census.LaterWrites[i]
		for _, id := range write.DrivenBy {
			if verdicts[id] == "pass" && write.ChangingCommit != "" {
				write.Verdict = "driven"
			}
		}
		if write.Verdict != "driven" {
			problem := fmt.Sprintf("later write %s (%s:%d) calls the kept lonecr package and no passing inventory row drives it (rows reaching it: %v, changing commit %q)",
				write.Function, write.File, write.Line, write.DrivenBy, write.ChangingCommit)
			report.Problems = append(report.Problems, problem)
			t.Error(problem)
		}
	}

	// Each R4 case runs on B and the rehearsal head, which must keep B's stored and returned bytes
	// (r4ExpectsRaw). The nil-Envoy claim cases run an API-host harness built from each role's
	// source, since no normal start of that source leaves Envoy nil.
	for _, role := range []identifierRoleInput{inputs.Base, inputs.Head} {
		unreached, err := identifierRehearsalDefaultEnvoy(tree(role.SourceTree.Dir))
		if err != nil {
			t.Errorf("%s: %v; the nil-Envoy claim cases must then run against %s itself", role.Role, err, role.Role)
		}
		if role.RehearsalImage != nil && role.RehearsalImage.SourceCommit != role.DispatchCommit {
			t.Errorf("%s: the API-host harness's commit %s is not the image's source %s", role.Role, role.DispatchCommit, role.RehearsalImage.SourceCommit)
		}
		report.APIHosts = append(report.APIHosts, identifierRehearsalAPIHost{Role: role.Role, Commit: role.DispatchCommit,
			Label:  "API-host harness against " + role.DispatchCommit,
			Binary: role.APIHostBin, SHA256: hashFileSHA256(t, role.APIHostBin), Unreached: unreached})
	}
	if os.Getenv(idRefRehearsalPartsEnv) == "inventory" {
		t.Logf("NON-PROOF: %s=inventory leaves out every R4 case", idRefRehearsalPartsEnv)
		return
	}
	report.R4Run = true
	t.Run("r4", func(t *testing.T) { r4NativeRunR4Family(t, h) })
}

// identifierRehearsalAPIHostHead starts the rehearsal head's host of the nil-Envoy claim cases on
// dbURL: the API-host harness built from the image's source where that source's normal startup
// gives an empty ENVOY_URL its default, and otherwise, where a normal start can leave Envoy nil,
// the image's own Dispatch.
func identifierRehearsalAPIHostHead(t *testing.T, h *identifierRefusalsHarness, dbURL string) *r4APIHostProcess {
	t.Helper()
	head := h.Inputs.Head
	files, err := identifierRehearsalReadTree(head.SourceTree.Dir)
	if err != nil {
		t.Fatalf("read %s's source tree: %v", head.Role, err)
	}
	if _, err := identifierRehearsalDefaultEnvoy(files); err != nil {
		t.Logf("%s: %v: the nil-Envoy claim cases run the image's own %s", head.Role, err, head.DispatchBin)
		return startR4APIHostProcessLabelled(t, head.Role, "the image's normal command "+head.DispatchBin+" at "+head.DispatchCommit, head.DispatchBin, head.DispatchCommit, h.Rig, dbURL)
	}
	return startR4APIHostProcessLabelled(t, head.Role, "API-host harness against "+head.DispatchCommit, head.APIHostBin, head.DispatchCommit, h.Rig, dbURL)
}

const (
	idRefRehearsalPAPIHostBinEnv    = "IDENTIFIER_REFUSALS_REHEARSAL_P_APIHOST_BIN"
	idRefRehearsalPAPIHostCommitEnv = "IDENTIFIER_REFUSALS_REHEARSAL_P_COMMIT"
)

// identifierRehearsalPAPIHost is the API-host harness of the enforcing P, the build the same
// after-merge check runs, and P's commit.
func identifierRehearsalPAPIHost(t *testing.T) (string, string) {
	t.Helper()
	commit := strings.TrimSpace(os.Getenv(idRefRehearsalPAPIHostCommitEnv))
	if !idRefFullCommitRe.MatchString(commit) {
		t.Fatalf("%s=%q must be P's full commit", idRefRehearsalPAPIHostCommitEnv, commit)
	}
	return requireExecutableFile(t, idRefRehearsalPAPIHostBinEnv, strings.TrimSpace(os.Getenv(idRefRehearsalPAPIHostBinEnv))), commit
}

// identifierRehearsalAPIHostPair is one lone-CR title or holder answer of a nil-Envoy claim case,
// the rehearsal's and the enforcing P's, each with the commit its harness ran.
type identifierRehearsalAPIHostPair struct {
	Answer          string                    `json:"answer"`
	RehearsalCommit string                    `json:"rehearsal_commit"`
	Rehearsal       identifierRehearsalAnswer `json:"rehearsal"`
	PCommit         string                    `json:"p_commit"`
	P               identifierRehearsalAnswer `json:"p"`
	Differs         bool                      `json:"differs"`
}

// identifierRehearsalCompareAPIHostWithP records each lone-CR title and holder answer of the
// rehearsal beside P's, and fails each that equals P's by name: a harness whose answer equals the
// enforcing build's cannot tell a kept protection from a revert, so that case counts for neither.
func identifierRehearsalCompareAPIHostWithP(t *testing.T, suiteName string, seeded []r4APIHostSeededClaim, rehearsalCommit string, rehearsal r4APIHostPassResult, pCommit string, p r4APIHostPassResult) {
	t.Helper()
	answer := func(a identifierObservedAnswer) identifierRehearsalAnswer {
		return identifierRehearsalAnswerOf(httpAnswer{status: a.Status, header: a.Header, body: a.Body})
	}
	var pairs []identifierRehearsalAPIHostPair
	for _, sc := range seeded {
		if !sc.variant.expectHolderWords && !sc.variant.expectTitlePrepared {
			continue
		}
		for _, route := range r4APIHostClaimRoutes() {
			for _, prefer := range r4APIHostPreferModes() {
				key := fmt.Sprintf("%s/%s/%s", sc.variant.name, route.name, prefer.name)
				r, pa := rehearsal.obs.Answers[key], p.obs.Answers[key]
				pair := identifierRehearsalAPIHostPair{Answer: key, RehearsalCommit: rehearsalCommit, Rehearsal: answer(r), PCommit: pCommit, P: answer(pa),
					Differs: r.Status != pa.Status || !bytes.Equal(r.Body, pa.Body)}
				pairs = append(pairs, pair)
				if !pair.Differs {
					t.Errorf("%s/%s: the rehearsal's answer at %s equals the enforcing P's at %s (status %d, body sha256 %s), so the case shows no revert and goes to the architect",
						suiteName, key, rehearsalCommit, pCommit, r.Status, sha256HexString(string(r.Body)))
				}
			}
		}
	}
	if dir := os.Getenv(idRefRehearsalEvidenceDirEnv); dir != "" {
		identifierRehearsalWriteJSON(t, filepath.Join(dir, "apihost", suiteName+"-vs-p.json"), pairs)
	}
}

// identifierRehearsalHandler is the handler method the image's route declaration of entry names,
// "" where no route file of the image declares it.
func identifierRehearsalHandler(entry identifierInventoryEntry, files map[string][]byte) string {
	method := "http.Method" + strings.ToUpper(entry.Method[:1]) + strings.ToLower(entry.Method[1:])
	pattern := regexp.MustCompile(`Pattern:\s+` + regexp.QuoteMeta(strconv.Quote(entry.Pattern)))
	for _, path := range slices.Sorted(maps.Keys(files)) {
		source := files[path]
		if !strings.Contains(path, "/internal/dispatch/api/route_") || !pattern.Match(source) || !bytes.Contains(source, []byte(method)) {
			continue
		}
		if match := regexp.MustCompile(`Handler:\s+\(\*server\)\.([A-Za-z0-9_]+)`).FindSubmatch(source); match != nil {
			return string(match[1])
		}
	}
	return ""
}
