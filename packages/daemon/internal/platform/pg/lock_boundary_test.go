package pg

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

var advisoryCall = regexp.MustCompile(`pg_(try_)?advisory`)

var productionPaths = []string{"--", "*.go", ":!*_test.go", ":!internal/platform/pg/**", ":!internal/testpg/**", ":!**/testdata/**"}

// scanOutside reads tracked production Go files and checks string literals, not comments.
func scanOutside(module string) ([]string, error) {
	list := exec.Command("git", append([]string{"ls-files", "-z"}, productionPaths...)...)
	list.Dir = module
	files, err := list.Output()
	if err != nil {
		return nil, fmt.Errorf("enumerate production Go files: %w", err)
	}
	if len(files) == 0 {
		return nil, errors.New("enumerate production Go files: none found")
	}
	search := exec.Command("git", append([]string{"grep", "-l", "-z", "-E", `pg_(try_)?advisory`}, productionPaths...)...)
	search.Dir = module
	matches, err := search.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
			return nil, nil
		}
		return nil, fmt.Errorf("search production Go files: %w", err)
	}
	var found []string
	for _, name := range bytes.Split(bytes.TrimSuffix(matches, []byte{0}), []byte{0}) {
		path := string(name)
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filepath.Join(module, path), nil, 0)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			text, err := strconv.Unquote(literal.Value)
			if err == nil && advisoryCall.MatchString(text) {
				found = append(found, fmt.Sprintf("%s:%d", path, fset.Position(literal.Pos()).Line))
			}
			return true
		})
	}
	return found, nil
}

func TestNoSQLOutsidePlatformPgTakesAnAdvisoryLock(t *testing.T) {
	t.Parallel()
	fixture := t.TempDir()
	init := exec.Command("git", "init", "-q", fixture)
	if out, err := init.CombinedOutput(); err != nil {
		t.Fatalf("init control: %v: %s", err, out)
	}
	for name, text := range map[string]string{
		"internal/intake/planted.go":      "package intake\nfunc set(query *string) { *query = `select pg_advisory_xact_lock(1)` }\n",
		"internal/intake/comment.go":      "package intake\n/*\n * pg_advisory_xact_lock is a comment\n*/\n",
		"internal/intake/ignored_test.go": "package intake\nvar q = `select pg_advisory_xact_lock(2)`\n",
		"internal/platform/pg/allowed.go": "package pg\nvar q = `select pg_advisory_xact_lock(3)`\n",
		"internal/testpg/allowed.go":      "package testpg\nvar q = `select pg_advisory_xact_lock(4)`\n",
	} {
		path := filepath.Join(fixture, name)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	add := exec.Command("git", "add", "--all")
	add.Dir = fixture
	if out, err := add.CombinedOutput(); err != nil {
		t.Fatalf("track control files: %v: %s", err, out)
	}
	found, err := scanOutside(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || !strings.HasPrefix(found[0], "internal/intake/planted.go:") {
		t.Fatalf("control found %v, want the planted production statement only", found)
	}
	if err := os.WriteFile(filepath.Join(fixture, "internal/intake/planted.go"), []byte("package intake\n"), 0600); err != nil {
		t.Fatal(err)
	}
	found, err = scanOutside(fixture)
	if err != nil || len(found) != 0 {
		t.Fatalf("allowed controls: %v, %v", found, err)
	}
	found, err = scanOutside(testcheckout.In(t, "../../.."))
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 0 {
		t.Fatalf("advisory SQL outside the registry:\n%s", strings.Join(found, "\n"))
	}
}
