// Package issuerefs refuses issue references in production comments.
package issuerefs

import (
	"regexp"
	"strings"

	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{Name: "issuerefs", Doc: "reject issue references in comments", Run: run}
var issueReference = regexp.MustCompile(`dispatch://|(^|[^&\w])#\d{3,}\b|\bINFRA-\d+\b`)

func run(pass *analysis.Pass) (any, error) {
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.Position(file.Pos()).Filename, "_test.go") {
			continue
		}
		for _, group := range file.Comments {
			for _, comment := range group.List {
				if issueReference.MatchString(comment.Text) {
					pass.Reportf(comment.Pos(), "production comment contains an issue reference")
				}
			}
		}
	}
	return nil, nil
}
