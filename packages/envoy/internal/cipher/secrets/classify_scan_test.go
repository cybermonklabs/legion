package secrets_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// gitHubLimitWords are GitHub's rate-limit headers and the words of its secondary limits, in
// lower case: what only githubrate.ClassifyLimit reads of a GitHub answer.
var gitHubLimitWords = []string{"x-ratelimit-remaining", "x-ratelimit-reset", "secondary rate limit", "abuse detection"}

// TestNoOtherCipherFileReadsGitHubRateLimitHeaders: no non-test Go file under internal/cipher
// holds GitHub's rate-limit headers (X-RateLimit-Remaining, X-RateLimit-Reset) or the words of its
// secondary limits (secondary rate limit, abuse detection) in a string literal, in any case.
// Cipher reads a GitHub answer's limit through githubrate.ClassifyLimit, the classifier every
// GitHub client of the module shares, and a file that writes those headers names them by
// githubrate's constants (HeaderRemaining, HeaderReset). A comment may name them. The walk starts
// at internal/cipher, the parent of this package's directory, where go test runs the test, and
// skips testdata, which the go tool builds nothing from. It fails when it parsed no mintcall.go
// of this package, so a walk of another tree cannot pass.
func TestNoOtherCipherFileReadsGitHubRateLimitHeaders(t *testing.T) {
	here, err := os.Getwd()
	if err != nil {
		t.Fatalf("read the test's directory: %v", err)
	}
	root := filepath.Dir(here)
	if filepath.Base(root) != "cipher" || filepath.Base(filepath.Dir(root)) != "internal" {
		t.Fatalf("the test runs in %s, whose parent is not internal/cipher", here)
	}
	files := token.NewFileSet()
	parsedMintCall := false
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == "testdata" {
			return filepath.SkipDir
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(filepath.Dir(filepath.Dir(root)), path)
		if err != nil {
			return err
		}
		name = filepath.ToSlash(name)
		parsedMintCall = parsedMintCall || name == "internal/cipher/secrets/mintcall.go"
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			text, err := strconv.Unquote(literal.Value)
			if err != nil {
				text = literal.Value
			}
			text = strings.ToLower(text)
			for _, word := range gitHubLimitWords {
				if strings.Contains(text, word) {
					t.Errorf("%s:%d: a string literal holds %q; read a GitHub answer's limit through githubrate.ClassifyLimit, and write GitHub's headers with githubrate's constants",
						name, files.Position(literal.Pos()).Line, word)
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", root, err)
	}
	if !parsedMintCall {
		t.Fatalf("the walk of %s parsed no internal/cipher/secrets/mintcall.go", root)
	}
}
