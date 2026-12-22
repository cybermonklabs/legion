package cievidence_test

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// moduleRoot is the Envoy module's directory from this package's own. Under Bazel the target's
// data holds there the Go files its tests read: cievidence_test holds internal/bus's and
// internal/dispatch/api's (go_files), and cievidence_conclusion_table_test every one of the
// module's (//packages/envoy:go_tree).
const moduleRoot = ".."

// passedOver is each site outside cievidence that names conclusion words or constants and classes
// no conclusion, keyed by its file, its function (or declaration), its kind and what it tests,
// with why it is no second table. A new entry is read by the reviewer of the pull request that adds
// it, before that pull request merges.
var passedOver = map[string]string{
	"cmd/cipher/answer_words.go pilotGrantDecisionWords switch result.State": "the broker's decision on an agent-secrets grant request, " +
		"not a GitHub check conclusion",
	"cmd/cipher/main.go cmdExec switch state": "the state of an agent-secrets request (granted, pending, denied, cancelled, expired), no conclusion",
	"cmd/spec-check/citations.go readNeeds expression result": "the result a workflow's needs context gives an awaited job (success, failure, cancelled or skipped), " +
		"which says whether the job ran; it reads no check's conclusion and gives no class",
	"internal/cistore/cistore.go awaitsApproval expression suite.Conclusion": "the form GitHub gives a workflow run waiting for a person's approval (a suite completed, " +
		"concluded action_required, with no pull request), which the record writes with a status of its own; it gives no class or group",
	"internal/cistore/cistore.go reportedStatus if chain s.Conclusion": "the stored form of a workflow run waiting for approval (status waiting, conclusion action_required), " +
		"which gives the status GitHub reported; it gives no class or group",
	"internal/cistore/render.go classify switch c.Status":              "a check run's status before it completes; its conclusion is classed by Conclusion.Class above it",
	"internal/contracts/normalize.go TerminalStatusState switch state": "a commit status's state (success, failure, error), no conclusion",
	"internal/dispatch/delivery/ci_results.go reportingJob switch *named[0].Conclusion": "the exact word skipped, not its class: a job GitHub skipped ran no step and " +
		"uploaded no report, where a neutral job, of the same class, ran",
	"internal/dispatch/delivery/containment.go skippedCaller expression *job.Conclusion": "the exact word skipped, not its class: GitHub lists a call of a reusable " +
		"workflow it skipped under the caller's name alone, where a neutral job, of the same class, ran under its own",
	"internal/dispatch/delivery/deliveryseed/deliveryseed.go seeding.checkRun if chain *jobs[i].Conclusion": "the seed generator leaves a job it made skipped as it is when it cancels a run",
	"internal/dispatch/legion/legionbench/delivery.go checkJobsOf if chain *job.conclusion":                 "the benchmark's generator leaves a job it made skipped as it is when it cancels a run",
	"internal/githubtest/webhook.go Webhook.list if chain status":                                           "the status filter of GitHub's webhook delivery list, an HTTP outcome, no conclusion",
	"internal/githubtest/webhook.go Webhook.list switch status":                                             "the status filter of GitHub's webhook delivery list, an HTTP outcome, no conclusion",
	"internal/dispatch/mergebot/mergebotgithub/reads.go failedExactly expression cievidence.Conclusion(*conclusion)": "the exact word failure, not its class: " +
		"the merge bot takes a failed-target file as the explanation of a job only where GitHub concluded the job and its groups step failure; " +
		"another conclusion of the fail class, a word GitHub does not document or a groups step that timed out, is ambiguous evidence, " +
		"which keeps the cause unknown",
	"internal/dispatch/mergewindow/cancel/github.go activeStatuses slice []string": "the statuses of a workflow run that has not completed, no conclusion",
	"internal/dispatch/mergewindow/evaluator.go Evaluator.post expression c.verdict.Conclusion": "the conclusion the merge window writes on its own check run, " +
		"failure or success: a create of a success holds its head until it can no longer become a run; it reads no conclusion GitHub gave",
	"internal/dispatch/mergewindow/evaluator.go planPosts if chain v.Conclusion": "the conclusion the merge window writes on its own check run, failure or success; " +
		"it reads no conclusion GitHub gave",
	"internal/dispatch/mergewindow/evaluator.go Evaluator.post if chain c.verdict.Conclusion": "the conclusion a named check's publisher writes on its own check run, " +
		"success: it sends a success only while the decision is still current; it reads no conclusion GitHub gave",
	"internal/dispatch/mergewindow/publisher.go CheckPublisher.Publish if chain post.Conclusion": "the conclusion a caller asks the check publisher to write on its own " +
		"check run: it refuses any but failure or success, and holds a success while an earlier write at its head is unread or its decision is no longer current; " +
		"it reads no conclusion GitHub gave",
}

// namedSites are the stored sets of conclusions that a delivery column accepts: no class, but a
// list of conclusions, so each element must be a constant converted from cievidence's.
var namedSites = []string{
	"internal/dispatch/delivery/model.go DeliveryRunConclusions slice []DeliveryRunConclusion",
	"internal/dispatch/delivery/model.go DeliveryJobConclusions slice []DeliveryJobConclusion",
}

// classUsers are the readers that class a conclusion, each of which must call the table.
var classUsers = []string{
	"internal/cistore/render.go classify",
	"internal/dispatch/delivery/failures.go FailedJobs",
	"internal/dispatch/delivery/store.go jobConclusionLiterals",
	"internal/dispatch/delivery/measures/measures.go concluded",
	"internal/dispatch/delivery/measures/measures.go cancelled",
	"internal/dispatch/delivery/model.go ProofOfCheckRun",
	"internal/dispatch/delivery/measures/pipeline.go OutcomeOf",
	"internal/dispatch/mergewindow/ready.go checkApproval",
	"internal/dispatch/delivery/model.go passed",
	"internal/dispatch/delivery/window_checks.go windowCheckResults",
	"internal/dispatch/mergebot/landing.go Bot.sweepHeads",
}

// conclusionConstant names a constant of a conclusion: cievidence's, or one a package converts
// from it (delivery.DeliveryRunConclusionSuccess).
var conclusionConstant = regexp.MustCompile(`Conclusion(Success|Failure|TimedOut|StartupFailure|ActionRequired|Stale|Neutral|Skipped|Cancelled|Pending|Waiting)$`)

// TestTheConclusionTableIsOneTable holds the one table of GitHub's conclusion classes, whose rows
// TestEveryConclusionGitHubDocumentsHasOneClass holds, to being the one table of the module:
// githubapp.Conclusion and its class are aliases of the table's types, and there is no second
// table. It parses every non-test Go file of the module outside cievidence and fails for each
// switch, map or slice literal, if chain, and || or && expression outside those, that tests a
// conclusion against conclusion words or constants, or that names two or more of them, unless it
// is a stored set whose elements are cievidence's constants (namedSites) or a site whose entry the
// reviewer of the pull request that added it read (passedOver): a test of a commit status's state or
// of a check run's status names some of the same words and classes no conclusion. Each reader that
// classes a conclusion (classUsers) calls Conclusion.Class.
func TestTheConclusionTableIsOneTable(t *testing.T) {
	aliases := parseFile(t, filepath.Join(moduleRoot, "internal/dispatch/githubapp/conclusion.go"))
	for _, name := range []string{"Conclusion", "ConclusionClass"} {
		spec := typeSpec(aliases, name)
		switch {
		case spec == nil:
			t.Errorf("githubapp declares no type %s", name)
		case !spec.Assign.IsValid():
			t.Errorf("githubapp.%s is a type of its own, want an alias of cievidence.%s", name, name)
		case !isSelector(spec.Type, "cievidence", name):
			t.Errorf("githubapp.%s is an alias of %s, want cievidence.%s", name, types.ExprString(spec.Type), name)
		}
	}

	scan := scanModule(t, documentedConclusions(t))
	for _, site := range scan.sites {
		switch {
		case passedOver[site.key] != "":
			continue
		case slices.Contains(namedSites, site.key):
			if problem := scan.takesTheContractsConstants(site); problem != "" {
				t.Errorf("%s: %s", site.at, problem)
			}
		default:
			t.Errorf("%s: the %s %q classes a conclusion by its own list of %s: class it by cievidence.Conclusion.Class, "+
				"or add it to passedOver with why it classes none, for the reviewer of the pull request that adds the entry to read before it merges",
				site.at, site.kind, site.key, strings.Join(site.values, ", "))
		}
	}
	for key := range passedOver {
		if !slices.ContainsFunc(scan.sites, func(s conclusionSite) bool { return s.key == key }) {
			t.Errorf("passedOver names %s, which names no conclusion now: take it out", key)
		}
	}
	for _, key := range namedSites {
		if !slices.ContainsFunc(scan.sites, func(s conclusionSite) bool { return s.key == key }) {
			t.Errorf("the stored set %s is not where the test looks for it", key)
		}
	}
	for _, user := range classUsers {
		if !scan.callsClass[user] {
			t.Errorf("%s does not call cievidence.Conclusion.Class", user)
		}
	}
}

// documentedConclusions is every conclusion GitHub's OpenAPI description documents
// (testdata/github-conclusions.json), sorted.
func documentedConclusions(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile("testdata/github-conclusions.json")
	if err != nil {
		t.Fatal(err)
	}
	var schemas []struct {
		Conclusions []*string `json:"conclusions"`
	}
	if err := json.Unmarshal(raw, &schemas); err != nil {
		t.Fatal(err)
	}
	var words []string
	for _, schema := range schemas {
		for _, word := range schema.Conclusions {
			if word != nil && !slices.Contains(words, *word) {
				words = append(words, *word)
			}
		}
	}
	slices.Sort(words)
	return words
}

// conclusionSite is a switch, a map or slice literal, an if chain, or a || or && expression
// outside them, that names conclusions.
type conclusionSite struct {
	key    string   // "<file> <function or declaration> <kind>", the file from the module's root
	at     string   // the file and line
	kind   string   // switch, map, slice, if chain or expression
	tested string   // what it tests, or the literal's type
	values []string // the conclusion words and constants it names
	node   ast.Node
	file   *ast.File
}

type moduleScan struct {
	sites      []conclusionSite
	callsClass map[string]bool // "<file> <function>" of each function that calls Class
	fset       *token.FileSet
}

// scanModule parses every non-test Go file under moduleRoot, outside cievidence, testdata, vendor
// and every directory that holds a Go module of its own, and finds each conclusion site.
func scanModule(t *testing.T, words []string) *moduleScan {
	t.Helper()
	scan := &moduleScan{callsClass: map[string]bool{}, fset: token.NewFileSet()}
	parsed := 0
	err := filepath.WalkDir(moduleRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(moduleRoot, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if entry.IsDir() {
			name := entry.Name()
			switch {
			case rel == ".":
				return nil
			case rel == "cievidence", name == "testdata", name == "vendor", name == "node_modules",
				strings.HasPrefix(name, "."), strings.HasPrefix(name, "_"):
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(scan.fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		parsed++
		scan.file(rel, file, words)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if parsed < 1000 {
		t.Fatalf("the scan parsed %d Go files of the module, want them all: under Bazel the test's data holds //packages/envoy:go_tree", parsed)
	}
	return scan
}

// file finds the conclusion sites of file, at rel from the module's root, and the functions that
// call Class.
func (scan *moduleScan) file(rel string, file *ast.File, words []string) {
	visit := func(owner string, root ast.Node) {
		chained := map[*ast.IfStmt]bool{}
		// claimed is each || or && expression a site already reads: one in a condition of an if
		// chain or a case of a switch, or inside another such expression.
		claimed := map[*ast.BinaryExpr]bool{}
		claim := func(expr ast.Expr) {
			ast.Inspect(expr, func(node ast.Node) bool {
				if logical, ok := node.(*ast.BinaryExpr); ok && (logical.Op == token.LOR || logical.Op == token.LAND) {
					claimed[logical] = true
				}
				return true
			})
		}
		ast.Inspect(root, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok {
				if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Class" && len(call.Args) == 0 {
					scan.callsClass[rel+" "+owner] = true
				}
			}
			var site conclusionSite
			switch node := node.(type) {
			case *ast.SwitchStmt:
				site = conclusionSite{kind: "switch"}
				for _, clause := range node.Body.List {
					for _, expr := range clause.(*ast.CaseClause).List {
						claim(expr)
						if node.Tag == nil {
							site.addComparisons(expr, words)
						} else {
							site.addValue(expr, words)
						}
					}
				}
				if node.Tag != nil {
					site.tested = types.ExprString(node.Tag)
				}
			case *ast.IfStmt:
				if chained[node] {
					return true
				}
				site = conclusionSite{kind: "if chain"}
				for stmt := node; stmt != nil; {
					chained[stmt] = true
					claim(stmt.Cond)
					site.addComparisons(stmt.Cond, words)
					next, _ := stmt.Else.(*ast.IfStmt)
					stmt = next
				}
			case *ast.BinaryExpr:
				// A || or && expression anywhere else, a call's argument, a return's value or an
				// assignment's, read whole, once: from its outermost operator.
				if (node.Op != token.LOR && node.Op != token.LAND) || claimed[node] {
					return true
				}
				claim(node)
				site = conclusionSite{kind: "expression"}
				site.addComparisons(node, words)
			case *ast.CompositeLit:
				switch literal := node.Type.(type) {
				case *ast.MapType:
					site = conclusionSite{kind: "map", tested: types.ExprString(literal)}
					for _, element := range node.Elts {
						if pair, ok := element.(*ast.KeyValueExpr); ok {
							site.addValue(pair.Key, words)
						}
					}
				case *ast.ArrayType:
					site = conclusionSite{kind: "slice", tested: types.ExprString(literal)}
					for _, element := range node.Elts {
						site.addValue(element, words)
					}
				default:
					return true
				}
			default:
				return true
			}
			if site.classesConclusions() {
				site.key, site.node, site.file = rel+" "+owner+" "+site.kind+" "+site.tested, node, file
				site.at = rel + ":" + strconv.Itoa(scan.fset.Position(node.Pos()).Line)
				scan.sites = append(scan.sites, site)
			}
			return true
		})
	}
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			name := decl.Name.Name
			if decl.Recv != nil && len(decl.Recv.List) == 1 {
				name = strings.TrimPrefix(types.ExprString(decl.Recv.List[0].Type), "*") + "." + name
			}
			visit(name, decl)
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.ValueSpec:
					visit(spec.Names[0].Name, spec)
				case *ast.TypeSpec:
					visit(spec.Name.Name, spec)
				}
			}
		}
	}
}

// addValue adds expr to the site's values where it is a conclusion word or constant.
func (site *conclusionSite) addValue(expr ast.Expr, words []string) {
	switch expr := expr.(type) {
	case *ast.BasicLit:
		if word, err := strconv.Unquote(expr.Value); expr.Kind == token.STRING && err == nil && slices.Contains(words, word) {
			site.values = append(site.values, strconv.Quote(word))
		}
	case *ast.Ident:
		if conclusionConstant.MatchString(expr.Name) {
			site.values = append(site.values, expr.Name)
		}
	case *ast.SelectorExpr:
		if conclusionConstant.MatchString(expr.Sel.Name) {
			site.values = append(site.values, types.ExprString(expr))
		}
	case *ast.ParenExpr:
		site.addValue(expr.X, words)
	case *ast.CallExpr:
		// A conversion of a conclusion, delivery's DeliveryRunConclusion("success").
		if len(expr.Args) == 1 {
			site.addValue(expr.Args[0], words)
		}
	}
}

// addComparisons adds each == or != comparison of cond whose one side is a conclusion word or
// constant, and names what the other side tests.
func (site *conclusionSite) addComparisons(cond ast.Expr, words []string) {
	ast.Inspect(cond, func(node ast.Node) bool {
		binary, ok := node.(*ast.BinaryExpr)
		if !ok || (binary.Op != token.EQL && binary.Op != token.NEQ) {
			return true
		}
		for _, sides := range [][2]ast.Expr{{binary.X, binary.Y}, {binary.Y, binary.X}} {
			before := len(site.values)
			site.addValue(sides[0], words)
			if len(site.values) > before && !strings.Contains(site.tested, types.ExprString(sides[1])) {
				if site.tested != "" {
					site.tested += ", "
				}
				site.tested += types.ExprString(sides[1])
			}
		}
		return true
	})
}

// classesConclusions reports whether the site is one the test reads: it names a conclusion and
// tests a conclusion, names a conclusion constant, or names two or more conclusions.
func (site conclusionSite) classesConclusions() bool {
	if len(site.values) == 0 {
		return false
	}
	distinct := map[string]bool{}
	constant := false
	for _, value := range site.values {
		distinct[value] = true
		constant = constant || !strings.HasPrefix(value, `"`)
	}
	return constant || len(distinct) >= 2 || strings.Contains(strings.ToLower(site.tested), "conclusion")
}

// takesTheContractsConstants names how a stored set's elements fail to be constants converted
// from cievidence's, "" where each is.
func (scan *moduleScan) takesTheContractsConstants(site conclusionSite) string {
	literal, ok := site.node.(*ast.CompositeLit)
	if !ok {
		return fmt.Sprintf("the stored set is a %s, want a slice of constants", site.kind)
	}
	for _, element := range literal.Elts {
		ident, ok := element.(*ast.Ident)
		if !ok {
			return fmt.Sprintf("the stored set holds %s, want a constant", types.ExprString(element))
		}
		value := constValue(site.file, ident.Name)
		call, ok := value.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 || !isConclusionSelector(call.Args[0]) {
			return fmt.Sprintf("the stored set's %s is %s, want a conversion of a cievidence.Conclusion constant", ident.Name, types.ExprString(value))
		}
	}
	return ""
}

func isConclusionSelector(expr ast.Expr) bool {
	selector, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := selector.X.(*ast.Ident)
	return ok && pkg.Name == "cievidence" && conclusionConstant.MatchString(selector.Sel.Name)
}

// constValue is the value file's constant name is declared with, nil where file declares none.
func constValue(file *ast.File, name string) ast.Expr {
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			for i, ident := range value.Names {
				if ident.Name == name && i < len(value.Values) {
					return value.Values[i]
				}
			}
		}
	}
	return nil
}

func parseFile(t *testing.T, path string) *ast.File {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

func typeSpec(file *ast.File, name string) *ast.TypeSpec {
	for _, decl := range file.Decls {
		if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.TYPE {
			for _, spec := range gen.Specs {
				if spec := spec.(*ast.TypeSpec); spec.Name.Name == name {
					return spec
				}
			}
		}
	}
	return nil
}

func isSelector(expr ast.Expr, pkg, name string) bool {
	selector, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := selector.X.(*ast.Ident)
	return ok && x.Name == pkg && selector.Sel.Name == name
}
