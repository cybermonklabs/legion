package lintbaseline

import (
	"fmt"
	"strings"
)

func biomeParse(r report) ([]finding, error) {
	var doc struct {
		Summary     *struct{ Changed, Unchanged, DiagnosticsNotPrinted int }
		Diagnostics *[]struct {
			Severity, Message, Category string
			Location                    *struct {
				Path  string
				Start *struct{ Line int }
			}
		}
	}
	if err := reportJSON(r.body, &doc); err != nil {
		return nil, fmt.Errorf("Biome JSON: %w", err)
	}
	if doc.Summary == nil || doc.Diagnostics == nil {
		return nil, fmt.Errorf("Biome JSON has no summary or diagnostics array")
	}
	if doc.Summary.Changed+doc.Summary.Unchanged <= 0 {
		return nil, fmt.Errorf("Biome read zero files")
	}
	if doc.Summary.DiagnosticsNotPrinted != 0 {
		return nil, fmt.Errorf("Biome omitted %d diagnostics", doc.Summary.DiagnosticsNotPrinted)
	}
	findings := make([]finding, 0, len(*doc.Diagnostics))
	for _, d := range *doc.Diagnostics {
		rule, lint := strings.CutPrefix(d.Category, "lint/")
		if d.Category == "suppressions/unused" {
			rule, lint = d.Category, true
		}
		if !lint {
			return nil, fmt.Errorf("Biome: %s: %s", d.Category, d.Message)
		}
		if d.Location == nil || d.Location.Start == nil || d.Location.Path == "" || d.Location.Start.Line < 1 || d.Message == "" || rule == "" {
			return nil, fmt.Errorf("Biome JSON has an incomplete %s diagnostic", rule)
		}
		findings = append(findings, newFinding(d.Location.Path, rule, d.Location.Start.Line, d.Message, d.Severity))
	}
	return findings, nil
}
