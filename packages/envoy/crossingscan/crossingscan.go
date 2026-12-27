// Package crossingscan holds the rule that selects the Go files a crossing scan reads as importers.
// Envoy's crossing check and the move tools' provenance producer both apply it, so neither refuses a file the other reads differently.
package crossingscan

import (
	"path"
	"strings"
)

func ImporterEligibility(scanRoot string) func(string) bool {
	return func(file string) bool {
		scoped := scanRoot != "" && (scanRoot == "." || file == scanRoot || strings.HasPrefix(file, scanRoot+"/"))
		if scoped && scanRoot != "." {
			file = strings.TrimPrefix(file, scanRoot+"/")
		}
		base := path.Base(file)
		if !strings.HasSuffix(base, ".go") || strings.HasPrefix(base, "_") {
			return false
		}
		for part := range strings.SplitSeq(file, "/") {
			if part == "testdata" || part == "node_modules" || strings.HasPrefix(part, ".") ||
				(!scoped && strings.HasPrefix(part, "_")) {
				return false
			}
		}
		return true
	}
}
