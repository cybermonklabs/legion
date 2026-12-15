//go:build unix

package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// CI runs TestLiveStackCases as four Bazel targets, each a -run pattern over its cases
// (BUILD.bazel's live_stack_cases_N_test). A pattern that matches no case passes, so a case added
// or renamed without its pattern would leave CI without that case and without a failure. Every case
// TestLiveStackCases runs must match exactly one target's pattern, and every pattern at least one
// case. The control is a case no pattern names, which the check must report.
func TestEveryLiveStackCaseRunsInExactlyOneTarget(t *testing.T) {
	build, err := os.ReadFile("BUILD.bazel")
	if err != nil {
		t.Fatal(err)
	}
	patterns := liveStackPatterns(string(build))
	if len(patterns) == 0 {
		t.Fatal("BUILD.bazel names no live_stack_cases_N_test target with a -run pattern: the check reads nothing")
	}
	cases := liveStackCases(t)
	if len(cases) == 0 {
		t.Fatal("TestLiveStackCases registers no case: the check reads nothing")
	}
	for _, problem := range liveTargetProblems(t, patterns, cases) {
		t.Error(problem)
	}
	if problems := liveTargetProblems(t, patterns, append(slices.Clone(cases), "a-case-no-target-names")); len(problems) == 0 {
		t.Error("control: a case no pattern names was not reported")
	}
}

// liveStackPatterns maps each live_stack_cases_N_test target to its -run pattern, with Bazel's $$
// read as $.
func liveStackPatterns(build string) map[string]string {
	target := regexp.MustCompile(`name = "(live_stack_cases_\d+_test)"[^)]*?"-run",\s*"([^"]+)"`)
	patterns := map[string]string{}
	for _, m := range target.FindAllStringSubmatch(build, -1) {
		patterns[m[1]] = strings.ReplaceAll(m[2], "$$", "$")
	}
	return patterns
}

// liveStackCases lists the names TestLiveStackCases passes to r.run, read from its source.
func liveStackCases(t *testing.T) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "acceptance_stack_test.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var cases []string
	for _, decl := range file.Decls {
		function, ok := decl.(*ast.FuncDecl)
		if !ok || function.Name.Name != "TestLiveStackCases" {
			continue
		}
		ast.Inspect(function.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			if selector, ok := call.Fun.(*ast.SelectorExpr); !ok || selector.Sel.Name != "run" {
				return true
			}
			if literal, ok := call.Args[0].(*ast.BasicLit); ok && literal.Kind == token.STRING {
				name, err := strconv.Unquote(literal.Value)
				if err != nil {
					t.Fatal(err)
				}
				cases = append(cases, name)
			}
			return true
		})
	}
	return cases
}

// liveTargetProblems matches each case's full name, TestLiveStackCases/<case>, against each pattern
// as go test's -run does: the pattern splits at its slashes, and each level of the name matches the
// element at its depth, a level deeper than the pattern matching anything.
func liveTargetProblems(t *testing.T, patterns map[string]string, cases []string) []string {
	t.Helper()
	var problems []string
	matched := map[string]int{}
	for _, name := range cases {
		levels := append([]string{"TestLiveStackCases"}, strings.Split(name, "/")...)
		var targets []string
		for target, pattern := range patterns {
			elements := strings.Split(pattern, "/")
			match := true
			for i := range min(len(levels), len(elements)) {
				ok, err := regexp.MatchString(elements[i], levels[i])
				if err != nil {
					t.Fatalf("%s's pattern %q: %v", target, pattern, err)
				}
				match = match && ok
			}
			if match {
				targets = append(targets, target)
				matched[target]++
			}
		}
		if len(targets) != 1 {
			slices.Sort(targets)
			problems = append(problems, "case "+name+" runs in "+strconv.Itoa(len(targets))+" targets "+strings.Join(targets, ", ")+", want exactly 1")
		}
	}
	for target, pattern := range patterns {
		if matched[target] == 0 {
			problems = append(problems, target+"'s pattern "+pattern+" matches no case")
		}
	}
	slices.Sort(problems)
	return problems
}
