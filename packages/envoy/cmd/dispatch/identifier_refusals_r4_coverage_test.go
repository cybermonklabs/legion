package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Plan v29 process-tests Step 9 and Verification v6 clause-to-case trace (P01-P17, D01-D38).
var (
	r4RequiredPRows = []string{
		"P02", "P03", "P04", "P05", "P06", "P07", "P08", "P09",
		"P10", "P11", "P12", "P13", "P14", "P15", "P16", "P17",
	}
	r4AllowedPRows = []string{
		"P01", "P02", "P03", "P04", "P05", "P06", "P07", "P08", "P09",
		"P10", "P11", "P12", "P13", "P14", "P15", "P16", "P17",
	}
	r4RequiredDRows = []string{
		"D01", "D02", "D03", "D04", "D05", "D06", "D07", "D08", "D09", "D10",
		"D11", "D12", "D13", "D14", "D15", "D16", "D17", "D18", "D19", "D20",
		"D21", "D22", "D23", "D24", "D25", "D26", "D27", "D28", "D29", "D30",
		"D31", "D32", "D33", "D34", "D35", "D36", "D37", "D38",
	}
)

type r4CaseRef struct {
	Name  string
	PRow  string
	DRows []string
}

func r4NativeCheckCoverage(cases []r4CaseRef) []string {
	allowedP := make(map[string]bool, len(r4AllowedPRows))
	for _, p := range r4AllowedPRows {
		allowedP[p] = true
	}
	allowedD := make(map[string]bool, len(r4RequiredDRows))
	for _, d := range r4RequiredDRows {
		allowedD[d] = true
	}

	seenP := make(map[string]bool, len(r4AllowedPRows))
	seenD := make(map[string]bool, len(r4RequiredDRows))

	sorted := slices.Clone(cases)
	slices.SortFunc(sorted, func(a, b r4CaseRef) int { return strings.Compare(a.Name, b.Name) })

	var problems []string
	for _, c := range sorted {
		if !allowedP[c.PRow] {
			problems = append(problems, fmt.Sprintf("case %q names unknown PRow %q", c.Name, c.PRow))
		} else {
			seenP[c.PRow] = true
		}
		for _, d := range c.DRows {
			if !allowedD[d] {
				problems = append(problems, fmt.Sprintf("case %q names unknown DRow %q", c.Name, d))
			} else {
				seenD[d] = true
			}
		}
	}

	for _, p := range r4RequiredPRows {
		if !seenP[p] {
			problems = append(problems, fmt.Sprintf("missing registered r4 case for P row %s", p))
		}
	}
	for _, d := range r4RequiredDRows {
		if !seenD[d] {
			problems = append(problems, fmt.Sprintf("missing registered r4 case for D row %s", d))
		}
	}
	return problems
}

func TestR4CoverageCheckerRejectsMissingAndUnknownRows(t *testing.T) {
	t.Parallel()

	fullSet := func() []r4CaseRef {
		out := make([]r4CaseRef, 0, len(r4AllowedPRows))
		for i, p := range r4AllowedPRows {
			var ds []string
			if i == 0 {
				ds = slices.Clone(r4RequiredDRows)
			}
			out = append(out, r4CaseRef{Name: "case-" + p, PRow: p, DRows: ds})
		}
		return out
	}

	t.Run("all-covered", func(t *testing.T) {
		if problems := r4NativeCheckCoverage(fullSet()); len(problems) != 0 {
			t.Fatalf("unexpected coverage problems: %v", problems)
		}
	})

	t.Run("missing-d-row", func(t *testing.T) {
		cases := fullSet()
		cases[0].DRows = slices.DeleteFunc(cases[0].DRows, func(d string) bool { return d == "D19" })
		problems := r4NativeCheckCoverage(cases)
		if !slices.ContainsFunc(problems, func(s string) bool { return strings.Contains(s, "D19") }) {
			t.Fatalf("expected missing D19 problem, got %v", problems)
		}
	})

	t.Run("missing-p-row", func(t *testing.T) {
		cases := slices.DeleteFunc(fullSet(), func(c r4CaseRef) bool { return c.PRow == "P11" })
		problems := r4NativeCheckCoverage(cases)
		if !slices.ContainsFunc(problems, func(s string) bool { return strings.Contains(s, "P11") }) {
			t.Fatalf("expected missing P11 problem, got %v", problems)
		}
	})

	t.Run("unknown-d-row", func(t *testing.T) {
		cases := fullSet()
		cases[1].DRows = append(cases[1].DRows, "D99")
		problems := r4NativeCheckCoverage(cases)
		if !slices.ContainsFunc(problems, func(s string) bool {
			return strings.Contains(s, "case-P02") && strings.Contains(s, "D99")
		}) {
			t.Fatalf("expected unknown D99 problem naming case-P02, got %v", problems)
		}
	})

	t.Run("unknown-p-row", func(t *testing.T) {
		cases := append(fullSet(), r4CaseRef{Name: "case-bad-p", PRow: "P99", DRows: []string{"D01"}})
		problems := r4NativeCheckCoverage(cases)
		if !slices.ContainsFunc(problems, func(s string) bool {
			return strings.Contains(s, "case-bad-p") && strings.Contains(s, "P99")
		}) {
			t.Fatalf("expected unknown P99 problem naming case-bad-p, got %v", problems)
		}
	})
}
