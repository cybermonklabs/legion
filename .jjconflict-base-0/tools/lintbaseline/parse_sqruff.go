package lintbaseline

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

type sqruffDiagnostic struct {
	Range    struct{ Start struct{ Line int } }
	Code     *string
	Message  string
	Severity string
}

func sqruffParse(r report) ([]finding, error) {
	var byPath map[string][]sqruffDiagnostic
	if err := reportJSON(r.body, &byPath); err != nil {
		return nil, fmt.Errorf("sqruff JSON: %w", err)
	}
	if len(byPath) == 0 {
		return nil, fmt.Errorf("sqruff read zero files")
	}
	var missing, unread []string
	for _, f := range r.files {
		if _, ok := byPath[f]; !ok {
			missing = append(missing, f)
		}
	}
	if len(missing) != 0 {
		return nil, fmt.Errorf("left out of sqruff's output: %s", strings.Join(missing, ", "))
	}
	var findings []finding
	for _, p := range slices.Sorted(maps.Keys(byPath)) {
		for _, d := range byPath[p] {
			rule := ""
			if d.Code != nil {
				rule = *d.Code
			}
			if rule == "" && strings.HasPrefix(d.Message, "Unparsable section") {
				rule = "unparsable"
			}
			if rule == "" || rule == "LXR" || rule == "TMP" {
				unread = append(unread, fmt.Sprintf("%s:%d %s", p, d.Range.Start.Line, d.Message))
				continue
			}
			findings = append(findings, newFinding(p, rule, d.Range.Start.Line, d.Message, strings.ToLower(d.Severity)))
		}
	}
	if len(unread) != 0 {
		return nil, fmt.Errorf("sqruff could not read: %s", strings.Join(unread, "; "))
	}
	return findings, nil
}
