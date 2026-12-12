package contracttest

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// Cases runs the case table at path, a repository-relative path, as one subtest of t per case,
// named by the case: fn answers the case's input, and the subtest fails, naming the case and the
// table, where that answer, as JSON, is not the case's want. A table is
// {"rule", "source", "cases": [{"name", "input", "want"}]} (docs/contracts.md, "Case tables"), and
// Cases fails t naming the table where the table is missing, is not JSON or is not of that shape:
// a key the table does not know, an empty rule or source, a rule that is not the file's name, no
// case, two cases of one name, or a case with no input or no want, even where JSON null is the
// value it would hold.
//
// The repository's root is the first directory, from the working directory up, that holds .git or
// .jj, so a table is found past any nested workspace. Under Bazel it reads the declared runfiles.
func Cases(t *testing.T, path string, fn func(t *testing.T, input json.RawMessage) any) {
	t.Helper()
	table, err := readTable(path)
	if err != nil {
		t.Fatalf("contracttest: case table %s %v", path, err)
		return
	}
	for _, c := range table {
		t.Run(c.name, func(t *testing.T) {
			t.Helper()
			got, err := json.Marshal(fn(t, c.input))
			if err != nil {
				t.Fatalf("contracttest: case %q of %s: its answer is no JSON: %v", c.name, path, err)
			}
			if same, err := sameJSON(got, c.want); err != nil || !same {
				t.Errorf("contracttest: case %q of %s: got %s, want %s", c.name, path, got, c.want)
			}
		})
	}
}

// tableCase is one case of a table: its name, its input and the answer it wants.
type tableCase struct {
	name        string
	input, want json.RawMessage
}

// readTable reads the cases of the table at path, or says why the table is no case table.
func readTable(table string) ([]tableCase, error) {
	root, err := repositoryRoot()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(table)))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("does not exist under the repository's root %s", root)
	}
	if err != nil {
		return nil, fmt.Errorf("is unreadable: %w", err)
	}
	if !json.Valid(data) {
		return nil, fmt.Errorf("is not JSON")
	}
	malformed := func(format string, args ...any) error {
		return fmt.Errorf("is malformed: "+format, args...)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil || fields == nil {
		return nil, malformed("it is no object of rule, source and cases")
	}
	if problem := keysProblem(fields, "rule", "source", "cases"); problem != "" {
		return nil, malformed("%s", problem)
	}
	for _, key := range []string{"rule", "source"} {
		if text, ok := nonEmptyString(fields[key]); !ok {
			return nil, malformed("its %s is no string that names something", key)
		} else if key == "rule" && text != strings.TrimSuffix(filepath.Base(filepath.FromSlash(table)), ".json") {
			return nil, malformed("its rule %s is not its file's name, as <rule>.json names it", text)
		}
	}
	var listed []map[string]json.RawMessage
	if err := json.Unmarshal(fields["cases"], &listed); err != nil {
		return nil, malformed("its cases are no list of objects")
	}
	if len(listed) == 0 {
		return nil, malformed("it holds no case, and a case table holds one case at least")
	}
	cases := make([]tableCase, 0, len(listed))
	seen := map[string]bool{}
	for index, c := range listed {
		if c == nil {
			return nil, malformed("case %d is no object", index)
		}
		if problem := keysProblem(c, "name", "input", "want"); problem != "" {
			return nil, malformed("case %d: %s", index, problem)
		}
		name, ok := nonEmptyString(c["name"])
		if !ok {
			return nil, malformed("case %d: its name is no string that names something", index)
		}
		if seen[name] {
			return nil, malformed("two cases are named %s, and a case's name is its own", name)
		}
		seen[name] = true
		cases = append(cases, tableCase{name: name, input: c["input"], want: c["want"]})
	}
	return cases, nil
}

// keysProblem is how the keys of object are not exactly keys, or "".
func keysProblem(object map[string]json.RawMessage, keys ...string) string {
	for _, key := range keys {
		if _, held := object[key]; !held {
			return fmt.Sprintf("it has no %s", key)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(object)) {
		if !slices.Contains(keys, key) {
			return fmt.Sprintf("it holds the key %s, which a case table does not know", key)
		}
	}
	return ""
}

// nonEmptyString is the string value holds, where it is one that is not blank.
func nonEmptyString(value json.RawMessage) (string, bool) {
	var text string
	if err := json.Unmarshal(value, &text); err != nil || strings.TrimSpace(text) == "" {
		return "", false
	}
	return text, true
}

// sameJSON reports whether a and b are the same JSON value, as JavaScript reads JSON: a number is
// a float64, and an object's keys have no order.
func sameJSON(a, b []byte) (bool, error) {
	var left, right any
	if err := json.Unmarshal(a, &left); err != nil {
		return false, err
	}
	if err := json.Unmarshal(b, &right); err != nil {
		return false, err
	}
	return reflect.DeepEqual(left, right), nil
}

// repositoryRoot finds a temporary or ordinary repository by its version-control marker, never
// by go.work. A Bazel test running in its runfiles tree instead reads that tree's declared data.
func repositoryRoot() (string, error) {
	here, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("cannot read the working directory: %w", err)
	}
	for directory := here; ; {
		for _, marker := range []string{".git", ".jj"} {
			if _, err := os.Stat(filepath.Join(directory, marker)); err == nil {
				return directory, nil
			}
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			if root := testcheckout.Runfile("."); filepath.IsAbs(root) {
				relative, err := filepath.Rel(root, here)
				if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
					return root, nil
				}
			}
			return "", fmt.Errorf("has no repository root: no directory above %s holds .git or .jj", here)
		}
		directory = parent
	}
}
