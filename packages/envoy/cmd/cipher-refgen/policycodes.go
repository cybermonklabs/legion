package main

import (
	"fmt"
	"go/ast"
	"maps"
	"slices"
	"strconv"
	"strings"
)

const policywriteDir = envoyDir + "/internal/cipher/policywrite"

// policyCodePrefix is what every refusal code of the policy write path begins with, and the one
// thing that tells such a code from any other string in these packages.
const policyCodePrefix = "POLICY_"

// checkPolicyCodes holds the API's policy routes to every refusal the write path can answer. The
// write path hands the API a status, a code and a detail it chose at runtime, which the reference
// cannot read, so the API writes the pair itself for each code it knows (api/handlers_policy.go,
// writePolicyError). That leaves one way to lose a refusal: policywrite adds a code the API does
// not name, the API answers it 500, and the reference never learns of it. This refuses the
// generation instead, naming the code, and refuses a code whose status the two disagree on.
func checkPolicyCodes(root string) error {
	wrote, err := policyRefusalPairs(root, policywriteDir)
	if err != nil {
		return err
	}
	answered, err := policyRefusalPairs(root, apiDir)
	if err != nil {
		return err
	}
	var problems []string
	for _, code := range slices.Sorted(maps.Keys(wrote)) {
		status, named := answered[code]
		switch {
		case !named:
			problems = append(problems, fmt.Sprintf("%s answers %s and %s names it nowhere: write it in writePolicyError, beside its status, so the reference lists it", policywriteDir, code, apiDir))
		case status != wrote[code]:
			problems = append(problems, fmt.Sprintf("%s answers %s with %s and %s answers it with %s: a caller reads one of them and the reference prints the other", policywriteDir, code, wrote[code], apiDir, status))
		}
	}
	return refusedAt(problems)
}

// policyRefusalPairs is each refusal code a package answers and the http.Status it answers it
// with. A refusal is one statement that names one such code and one status, which is how both
// packages write them: policywrite's refuse(http.StatusConflict, "POLICY_REPORT_STALE", …) and
// its &Refusal{Status: …, Code: …}, and the API's own writePolicyRefusal call for each code. A
// statement that names a code and no status, such as a comparison, names no refusal and is
// skipped; so is one that names two codes or two statuses, which neither package writes.
func policyRefusalPairs(root, dir string) (map[string]string, error) {
	src, err := parseDir(root, dir)
	if err != nil {
		return nil, err
	}
	pairs := map[string]string{}
	for _, file := range src.files {
		ast.Inspect(file, func(n ast.Node) bool {
			stmt, ok := n.(ast.Stmt)
			if !ok {
				return true
			}
			if codes, statuses := policyCodesIn(stmt), statusesIn(stmt); len(codes) == 1 && len(statuses) == 1 {
				pairs[codes[0]] = statuses[0]
			}
			return true
		})
	}
	return pairs, nil
}

// policyCodesIn is every refusal code the node names, each once.
func policyCodesIn(n ast.Node) []string {
	var codes []string
	ast.Inspect(n, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok {
			return true
		}
		text, err := strconv.Unquote(lit.Value)
		if err == nil && strings.HasPrefix(text, policyCodePrefix) && !slices.Contains(codes, text) {
			codes = append(codes, text)
		}
		return true
	})
	return codes
}

// statusesIn is every http.StatusXxx the node names, each once, by the name it is written under.
func statusesIn(n ast.Node) []string {
	var statuses []string
	ast.Inspect(n, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		pkg, named := sel.X.(*ast.Ident)
		if named && pkg.Name == "http" && strings.HasPrefix(sel.Sel.Name, "Status") && !slices.Contains(statuses, sel.Sel.Name) {
			statuses = append(statuses, sel.Sel.Name)
		}
		return true
	})
	return statuses
}
