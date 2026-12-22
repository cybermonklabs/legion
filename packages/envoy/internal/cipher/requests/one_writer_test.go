package requests

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// envoyRoot is the envoy module's directory, packages/envoy, from this package.
const envoyRoot = "../../.."

// recordTableWrite is an INSERT, UPDATE or DELETE of one of the three tables of the credential
// requests' records, in any letter case and across lines: credential_requests,
// credential_request_events and credential_request_dismissals.
var recordTableWrite = regexp.MustCompile(`(?is)\b(insert\s+into|update|delete\s+from)\s+(credential_requests|credential_request_events|credential_request_dismissals)\b`)

// recordTableWriters are the places, relative to envoyRoot and with forward slashes, that may hold
// such a write: this package, the one writer (its doc comment); and two test supports, the broker
// store's storetest, which forges the records a test of the chain check tampers with, and
// scripts/judge-check.sh, which forges a judge's approval of a record straight into its stack's
// database (forge_judged_approval).
var recordTableWriters = []string{"internal/cipher/requests/", "internal/cipher/store/storetest/", "scripts/judge-check.sh"}

// writersUnder answers each non-test .go file and each .sh file under directory that writes a
// record table, relative to root. It reads a shell file as text, and Go strings as goWriters does.
func writersUnder(root, directory string) ([]string, error) {
	var writers, dirs []string
	packages := map[string][]string{}
	read := 0
	scope := filepath.Join(root, directory)
	err := filepath.WalkDir(scope, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		switch {
		case entry.IsDir():
		case strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go"):
			read++
			dir := filepath.Dir(path)
			if packages[dir] == nil {
				dirs = append(dirs, dir)
			}
			packages[dir] = append(packages[dir], path)
		case strings.HasSuffix(name, ".sh"):
			read++
			source, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if recordTableWrite.Match(source) {
				writers = append(writers, path)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if read == 0 {
		return nil, fmt.Errorf("no Go or shell sources under %s", scope)
	}
	for _, dir := range dirs {
		found, err := goWriters(packages[dir])
		if err != nil {
			return nil, err
		}
		writers = append(writers, found...)
	}
	for i, path := range writers {
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil, err
		}
		writers[i] = filepath.ToSlash(rel)
	}
	return writers, nil
}

// goWriters answers each of files, the non-test .go files of one directory, that writes one of
// the three tables in a string: a string literal, or a sum of pieces read as the one string it
// builds (goText), whose pieces may be quoted or backquoted, on several lines, and may splice in a
// constant or a variable that a file of the directory declares, as reuseLookupQuery splices in
// grantUnexpiredIndexed's text. A file the parser cannot read is matched by its text.
func goWriters(files []string) ([]string, error) {
	var writers []string
	fset := token.NewFileSet()
	parsed := make([]*ast.File, len(files))
	values := map[string]ast.Expr{}
	for i, path := range files {
		source, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		file, err := parser.ParseFile(fset, path, source, parser.SkipObjectResolution)
		if err != nil {
			if recordTableWrite.Match(source) {
				writers = append(writers, path)
			}
			continue
		}
		parsed[i] = file
		for _, decl := range file.Decls {
			if gen, ok := decl.(*ast.GenDecl); ok && (gen.Tok == token.CONST || gen.Tok == token.VAR) {
				for _, spec := range gen.Specs {
					value := spec.(*ast.ValueSpec)
					for j, name := range value.Names {
						if j < len(value.Values) {
							values[name.Name] = value.Values[j]
						}
					}
				}
			}
		}
	}
	for i, file := range parsed {
		if file == nil {
			continue
		}
		writes := false
		ast.Inspect(file, func(node ast.Node) bool {
			switch e := node.(type) {
			case *ast.BasicLit:
				writes = writes || recordTableWrite.MatchString(goText(e, values, map[string]bool{}))
			case *ast.BinaryExpr:
				if e.Op == token.ADD {
					writes = writes || recordTableWrite.MatchString(goText(e, values, map[string]bool{}))
				}
			}
			return !writes
		})
		if writes {
			writers = append(writers, files[i])
		}
	}
	return writers, nil
}

// goText is the string expr builds, as the scan reads it: a string literal's value, a sum's
// pieces joined, a name values declares as the text of its value, and anything else, a call
// among them, a space. spliced holds the names being read, so a name spliced into its own value
// reads as a space.
func goText(expr ast.Expr, values map[string]ast.Expr, spliced map[string]bool) string {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			break
		}
		if text, err := strconv.Unquote(e.Value); err == nil {
			return text
		}
	case *ast.ParenExpr:
		return goText(e.X, values, spliced)
	case *ast.BinaryExpr:
		if e.Op == token.ADD {
			return goText(e.X, values, spliced) + goText(e.Y, values, spliced)
		}
	case *ast.Ident:
		if value, ok := values[e.Name]; ok && !spliced[e.Name] {
			spliced[e.Name] = true
			defer delete(spliced, e.Name)
			return goText(value, values, spliced)
		}
	}
	return " "
}

// outsideTheOneWriter is each of writers that is none of recordTableWriters.
func outsideTheOneWriter(writers []string) []string {
	var outside []string
	for _, file := range writers {
		if !slices.ContainsFunc(recordTableWriters, func(allowed string) bool {
			return file == allowed || strings.HasSuffix(allowed, "/") && strings.HasPrefix(file, allowed)
		}) {
			outside = append(outside, file)
		}
	}
	return outside
}

// TestOnlyTheRequestsPackageWritesTheRecordTables: every non-test .go file and every .sh file of
// packages/envoy that writes credential_requests, credential_request_events or
// credential_request_dismissals is in this package or one of the two test supports, and the test
// fails naming each other file that does. The migrations are .sql files, which it does not read.
// In Bazel each invocation gets only one package's sources; go test walks the whole Envoy tree.
// The check covering this package must still find its own known writer.
func TestOnlyTheRequestsPackageWritesTheRecordTables(t *testing.T) {
	t.Parallel()
	root, directory := envoyRoot, "."
	checkKnownWriter := true
	if runfiles := os.Getenv("TEST_SRCDIR"); runfiles != "" {
		directory = os.Getenv("ENVOY_WRITER_DIRECTORY")
		if directory == "" {
			t.Fatal("the Bazel writer check requires ENVOY_WRITER_DIRECTORY")
		}
		root = filepath.Join(runfiles, os.Getenv("TEST_WORKSPACE"), "packages", "envoy")
		checkKnownWriter = directory == "internal/cipher/requests"
	}
	writers, err := writersUnder(root, directory)
	if err != nil {
		t.Fatalf("walk %s: %v", directory, err)
	}
	if checkKnownWriter && !slices.Contains(writers, "internal/cipher/requests/machine_state.go") {
		t.Fatalf("the scan found no write in internal/cipher/requests/machine_state.go, which creates every agent_secret record; it found %v", writers)
	}
	if outside := outsideTheOneWriter(writers); len(outside) > 0 {
		t.Errorf("these files write credential_requests, credential_request_events or credential_request_dismissals outside internal/cipher/requests, the one writer, and its two test supports (internal/cipher/store/storetest, scripts/judge-check.sh): %s", strings.Join(outside, ", "))
	}
}

// TestTheOneWriterScanFindsAWriteBuiltOfStringPieces: each row is a package outside the one
// writer whose write of one of the three tables is a Go string built of pieces, and the scan
// names its file: pieces in double quotes, pieces in backquotes across lines, and a table name
// that a constant of another file of the package splices between the pieces, beside a call
// spliced in as reuseLookupQuery splices grantUnexpiredIndexed.
func TestTheOneWriterScanFindsAWriteBuiltOfStringPieces(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		files  map[string]string
		writer string
	}{
		{
			name: "credential_requests_in_double_quoted_pieces",
			files: map[string]string{
				"internal/cipher/api/record.go": "package api\n\nconst insertRecord = \"INSERT INTO \" + \"credential_requests (id, body) values ($1, $2)\"\n",
			},
			writer: "internal/cipher/api/record.go",
		},
		{
			name: "credential_request_events_in_backquoted_pieces_across_lines",
			files: map[string]string{
				"internal/cipher/approval/event.go": "package approval\n\nvar appendEvent = `insert into ` +\n\t`credential_request_events (record_id, event) values ($1, $2)`\n",
			},
			writer: "internal/cipher/approval/event.go",
		},
		{
			name: "credential_request_dismissals_spliced_from_a_constant_of_another_file",
			files: map[string]string{
				"internal/cipher/enroll/tables.go":  "package enroll\n\nconst dismissals = \"credential_request_dismissals\"\n",
				"internal/cipher/enroll/dismiss.go": "package enroll\n\nfunc live(alias string) string { return alias + \".dismissed_at is null\" }\n\nvar dismiss = `insert into ` + dismissals + ` (record_id, login) select $1, $2 where ` + live(\"d\")\n",
			},
			writer: "internal/cipher/enroll/dismiss.go",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			for name, text := range row.files {
				path := filepath.Join(root, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			writers, err := writersUnder(root, ".")
			if err != nil {
				t.Fatalf("walk %s: %v", root, err)
			}
			if outside := outsideTheOneWriter(writers); !slices.Equal(outside, []string{row.writer}) {
				t.Errorf("the scan names %v outside the one writer; want %s alone", outside, row.writer)
			}
		})
	}
}
