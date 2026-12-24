package lintbaseline

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
)

func golangciParse(body []byte, module string) ([]finding, error) {
	var parsed struct {
		Issues *[]struct {
			FromLinter, Text, Severity string
			Pos                        struct {
				Filename string
				Line     int
			}
		}
	}
	if err := reportJSON(body, &parsed); err != nil {
		return nil, fmt.Errorf("golangci-lint JSON: %w", err)
	}
	if parsed.Issues == nil {
		return nil, fmt.Errorf("golangci-lint JSON holds no Issues list")
	}
	findings := make([]finding, 0, len(*parsed.Issues))
	var typecheck []string
	for _, issue := range *parsed.Issues {
		name := filepath.Clean(issue.Pos.Filename)
		if !filepath.IsLocal(name) || name == "." {
			return nil, fmt.Errorf("golangci-lint named %q outside the module", issue.Pos.Filename)
		}
		file := path.Join(module, filepath.ToSlash(name))
		if issue.FromLinter == "typecheck" {
			typecheck = append(typecheck, fmt.Sprintf("%s:%d: %s", file, issue.Pos.Line, strings.TrimSpace(issue.Text)))
			continue
		}
		findings = append(findings, newFinding(file, issue.FromLinter, issue.Pos.Line, issue.Text, issue.Severity))
	}
	if len(typecheck) != 0 {
		return nil, fmt.Errorf("golangci-lint could not type-check its input: %s", strings.Join(typecheck, "; "))
	}
	return findings, nil
}
