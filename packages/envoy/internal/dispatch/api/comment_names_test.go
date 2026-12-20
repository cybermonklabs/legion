package api

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/gatenames"
	"github.com/sjawhar/envoy/testcheckout"
)

// tsGateDeclaration matches a declaration of a refuse… or within… name in a TypeScript file: a
// function, a const, let or var, or a field. The code rule gatenames holds each such name this
// package's comments cite to a declaration of Go code, and admits one only a .ts or .tsx file
// declares where gatenames.TSGateNames names it; this test reads those files.
var tsGateDeclaration = regexp.MustCompile(`(?m)^(?:func (?:\([^)]*\) )?|\s*(?:export )?(?:async )?function |\s*(?:export )?(?:const|let|var) |\s+)((?:refuse|within)[A-Z][A-Za-z0-9]*)\s*[\(=:\w\[\]*.]`)

// TestEveryTSGateNameIsDeclared: each name gatenames.TSGateNames admits for a comment of this
// package is declared, outside comment lines, in the .ts or .tsx file the census names beside it,
// from the repository's root. A census entry that names any other file is refused: a check of Go
// code is declared in Go, where the code-rule analyzer gatenames reads it. Under Bazel the root is
// the runfiles of the test's target (testcheckout.RepositoryRoot), which hold only the files the
// target declares, so a file the census names is read only where the target declares it.
func TestEveryTSGateNameIsDeclared(t *testing.T) {
	t.Parallel()
	// The root is found only for a census that names a file to read.
	root := ""
	for name, file := range gatenames.TSGateNames {
		if !strings.HasSuffix(file, ".ts") && !strings.HasSuffix(file, ".tsx") {
			t.Errorf("gatenames.TSGateNames admits %s for %s, which is no .ts or .tsx file: a check of Go code is declared in Go, where the code-rule analyzer gatenames reads it", name, file)
			continue
		}
		if root == "" {
			root = testcheckout.RepositoryRoot(t)
		}
		content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
		if err != nil {
			t.Errorf("gatenames.TSGateNames admits %s for %s: %v", name, file, err)
			continue
		}
		declared := false
		for _, match := range tsGateDeclaration.FindAllStringSubmatch(withoutCommentLines(string(content)), -1) {
			declared = declared || match[1] == name
		}
		if !declared {
			t.Errorf("gatenames.TSGateNames admits %s for %s, which declares no %s outside its comment lines: name the file that declares it, or take the entry off the census", name, file, name)
		}
	}
}

// withoutCommentLines is content with each whole-line comment blanked, so that a name a comment
// cites cannot be read as a declaration of itself.
func withoutCommentLines(content string) string {
	lines := strings.Split(content, "\n")
	for index, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "//") || strings.HasPrefix(strings.TrimSpace(line), "*") {
			lines[index] = ""
		}
	}
	return strings.Join(lines, "\n")
}
