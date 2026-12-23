package main

import (
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

const (
	kindPair         = "pair"
	kindNest         = "nest"
	kindBelow        = "below a claim"
	kindBelowSupport = "below a claim, from test support"
	kindStarts       = "path that starts another"
	kindLegacy       = "legacy order"
	kindLibPlatform  = "lib and platform"
	kindWireKit      = "wire kit"
	kindFamily       = "wire family"
	kindEvents       = "events package"
	kindFileClaim    = "file claim"
	kindSibling      = "file claim's sibling"
	kindControl      = "file claim's control"
	kindBraced       = "braced file claim"
	kindFileOnly     = "module of one claimed file"
	kindBaseline     = "baseline"
	kindCipher       = "cipher"
	kindTestSupport  = "test support"
	kindUsecase      = "use case"
	kindContract     = "contract"
	kindGenerated    = "generated file"
	kindUsecasePgx   = "use case's zz_pgx.go"
	kindContractHTTP = "contract's zz_http.go"
)

type proofRow struct {
	Run              int
	Kind             string
	Name             string
	File             string
	GOOS, GOARCH     string
	Imports          []string
	Want             map[string][]string
	Refused, Dropped map[string][]string
}

// Expected gives the refusals that the report must hold for imp in the row's file: Refused but
// Dropped, sorted.
func (r *proofRow) Expected(imp string) []string {
	var expected []string
	for _, rule := range r.Refused[imp] {
		if !slices.Contains(r.Dropped[imp], rule) {
			expected = append(expected, rule)
		}
	}
	return expected
}

func (r *proofRow) context() string { return contextName(r.GOOS, r.GOARCH) }

func contextName(goos, goarch string) string { return strings.Join(contextVars(goos, goarch), " ") }

func contextVars(goos, goarch string) []string {
	var vars []string
	if goos != "" {
		vars = append(vars, "GOOS="+goos)
	}
	if goarch != "" {
		vars = append(vars, "GOARCH="+goarch)
	}
	return vars
}

type proofWrite struct {
	File    string
	Package string
	Header  string
	Imports []string
	Rows    []*proofRow
}

func (w *proofWrite) add(r *proofRow) {
	w.Rows = append(w.Rows, r)
	for _, imp := range r.Imports {
		if !slices.Contains(w.Imports, imp) {
			w.Imports = append(w.Imports, imp)
		}
	}
	slices.Sort(w.Imports)
}

func (w *proofWrite) content() string {
	var b strings.Builder
	if w.Header != "" {
		b.WriteString(w.Header + "\n\n")
	}
	b.WriteString("package " + w.Package + "\n")
	if len(w.Imports) > 0 {
		b.WriteString("\nimport (\n")
		for _, imp := range w.Imports {
			fmt.Fprintf(&b, "\t_ %q\n", imp)
		}
		b.WriteString(")\n")
	}
	return b.String()
}

type proofRun struct {
	Number            int
	Root              string
	Rows              []*proofRow
	Writes            map[string]*proofWrite
	Notes             map[string]string
	BaselineLine      string
	Rules, WriteRules []string
}

type leftOut struct {
	What, Reason string
}

type proof struct {
	repo      repository
	moduleIDs []string
	runs      [2]*proofRun
	leftOut   []leftOut
	problems  []string
}

func (p *proof) rows() []*proofRow {
	return slices.Concat(p.runs[0].Rows, p.runs[1].Rows)
}

func (p *proof) modules() []string { return p.moduleIDs }

func runProve(dir string, args []string, stdout io.Writer) error {
	rowsOnly, exeFlag, err := proveArgs(args)
	if err != nil {
		return err
	}
	repo, err := findRepository(dir)
	if err != nil {
		return err
	}
	var lint golangci
	if !rowsOnly {
		if lint, err = findGolangci(repo, exeFlag, os.Getenv("PATH")); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "golangci-lint: %s, version %s\n", lint.path, lint.version)
	}
	scratch, err := os.MkdirTemp("", "dispatch-modules-prove-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	p, err := makeProof(repo, scratch)
	if err != nil {
		return err
	}
	if !rowsOnly {
		for _, run := range p.runs {
			problems, err := p.lintProof(run, lint.path)
			if err != nil {
				return fmt.Errorf("run %d: %w", run.Number, err)
			}
			p.problems = append(p.problems, problems...)
		}
	}
	p.print(stdout)
	if len(p.problems) > 0 {
		return fmt.Errorf("prove found %d problems:\n%s", len(p.problems), strings.Join(p.problems, "\n"))
	}
	return nil
}

func proveArgs(args []string) (rowsOnly bool, exe string, err error) {
	switch {
	case len(args) == 0:
		return false, "", nil
	case len(args) == 1 && args[0] == "--rows":
		return true, "", nil
	case len(args) == 2 && args[0] == "--golangci-lint" && args[1] != "":
		return false, args[1], nil
	case len(args) == 1 && strings.HasPrefix(args[0], "--golangci-lint=") && args[0] != "--golangci-lint=":
		return false, strings.TrimPrefix(args[0], "--golangci-lint="), nil
	}
	return false, "", fmt.Errorf("%w: prove takes no argument, --golangci-lint <path> or --rows, and got %q", errUsage, args)
}

func (p *proof) print(w io.Writer) {
	counts := map[string]int{}
	var kinds []string
	refusals, allowed, pairs, refusedPairs := 0, 0, 0, 0
	for _, r := range p.rows() {
		if counts[r.Kind] == 0 {
			kinds = append(kinds, r.Kind)
		}
		counts[r.Kind]++
		name, file := r.Name, r.File
		if r.Want != nil {
			name += " (named)"
		}
		if c := r.context(); c != "" {
			file += " (" + c + ")"
		}
		refused := false
		for _, imp := range r.Imports {
			expected := r.Expected(imp)
			verdict := "allowed"
			if len(expected) > 0 {
				verdict = "refused by " + strings.Join(expected, ", ")
				refused = true
			}
			if len(r.Dropped[imp]) > 0 {
				verdict += "; the baseline drops " + strings.Join(r.Dropped[imp], ", ")
			}
			fmt.Fprintf(w, "run %d | %s | %s | %s | %s | %s\n", r.Run, r.Kind, name, file, imp, verdict)
			refusals += len(expected)
			if len(expected) == 0 {
				allowed++
			}
		}
		if r.Kind == kindPair {
			pairs++
			if refused {
				refusedPairs++
			}
		}
	}
	for _, l := range p.leftOut {
		fmt.Fprintf(w, "left out: %s: %s\n", l.What, l.Reason)
	}
	var byKind []string
	for _, kind := range kinds {
		byKind = append(byKind, fmt.Sprintf("%s %d", kind, counts[kind]))
	}
	fmt.Fprintf(w, "rows: %d (%s)\n", len(p.rows()), strings.Join(byKind, ", "))
	fmt.Fprintf(w, "pairs: %d, %d refused and %d allowed\n", pairs, refusedPairs, pairs-refusedPairs)
	fmt.Fprintf(w, "expected refusals: %d\nallowed imports: %d\n", refusals, allowed)
}
