package lintbaseline

import (
	"encoding/json"
	"fmt"
	"strings"
)

func depcruiseParse(body []byte) ([]finding, error) {
	var doc struct {
		Summary *struct {
			TotalCruised int
			Violations   *[]json.RawMessage
		}
		Modules []struct{ Source string }
	}
	if err := reportJSON(body, &doc); err != nil {
		return nil, fmt.Errorf("dependency-cruiser JSON: %w", err)
	}
	if doc.Summary == nil || doc.Summary.Violations == nil {
		return nil, fmt.Errorf("dependency-cruiser JSON has no violations array")
	}
	if doc.Summary.TotalCruised < 1 || len(doc.Modules) == 0 {
		return nil, fmt.Errorf("dependency-cruiser read zero files")
	}
	hasTypeScript := false
	for _, m := range doc.Modules {
		if strings.HasSuffix(m.Source, ".ts") || strings.HasSuffix(m.Source, ".tsx") {
			hasTypeScript = true
			break
		}
	}
	if !hasTypeScript {
		return nil, fmt.Errorf("dependency-cruiser found no TypeScript module: the TypeScript compiler did not load")
	}
	var findings []finding
	for _, raw := range *doc.Summary.Violations {
		f, err := depcruiseFinding(raw)
		if err != nil {
			return nil, err
		}
		findings = append(findings, f)
	}
	return findings, nil
}

func depcruiseFinding(raw json.RawMessage) (finding, error) {
	var v struct {
		Type, From, To string
		Cycle          []struct{ Name string }
		Rule           struct{ Name, Severity string }
	}
	if err := reportJSON(raw, &v); err != nil {
		return finding{}, fmt.Errorf("dependency-cruiser violation: %w", err)
	}
	if v.Type == "" || v.From == "" || v.Rule.Name == "" || v.Rule.Severity == "" || (v.Type == "cycle" && len(v.Cycle) == 0) {
		return finding{}, fmt.Errorf("dependency-cruiser reported an incomplete violation for %q", v.From)
	}
	from, err := relativePath(v.From)
	if err != nil {
		return finding{}, err
	}
	f := newFinding(from, v.Rule.Name, 0, v.Type, v.Rule.Severity)
	f.native = raw
	if v.To != "" && v.To != v.From {
		f.paths = append(f.paths, v.To)
		f.message += " to " + v.To
	}
	var identity strings.Builder
	identity.WriteString(v.To)
	for _, c := range v.Cycle {
		if c.Name == "" {
			return finding{}, fmt.Errorf("dependency-cruiser reported an empty cycle member")
		}
		identity.WriteByte(0)
		identity.WriteString(c.Name)
		f.paths = append(f.paths, c.Name)
	}
	f.nativeKey = identity.String()
	if len(v.Cycle) != 0 {
		f.message += ": " + strings.Join(f.paths, " -> ")
	}
	return f, nil
}
