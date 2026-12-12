package dispatchwire_test

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire"
)

// keyCase is one row of testdata/cases/keys.json: an input and its answer under each meaning of a
// key. Each reader's test reads its own column of the same file, by a path relative to its package:
//   - issue_key: the input is a whole issue key (IsIssueKey): the reference grammar, the route
//     values, a near-copy lexeme upper-cased, the load test's fetch;
//   - project_key: the input is a whole project key (IsProjectKey);
//   - in_prose: the keys the mention reader (mentions.Mentions) finds in "See <input>.", by its own
//     start and end rules around IssueKeyPrefix, which let an emphasis delimiter such as `_` stand
//     beside a key;
//   - as_word: the keys IssueKeyWordPattern finds in the input (attribution, the near-copy title
//     rule, the trigger of migration 20261130131127_attribution_reading);
//   - spec_word: the keys the spec form's link rule finds, by its one notion of a word (letters,
//     marks, decimal digits and connector punctuation);
//   - result_word: whether a pull request's result line drops the input, with the projects INFRA
//     and CORE held;
//   - written: the keys the search bar reads the input as (WrittenIssueKey, else
//     CompactIssueKeys), none for an empty list.
type keyCase struct {
	Input      string   `json:"input"`
	IssueKey   bool     `json:"issue_key"`
	ProjectKey bool     `json:"project_key"`
	InProse    []string `json:"in_prose"`
	AsWord     []string `json:"as_word"`
	SpecWord   []string `json:"spec_word"`
	ResultWord bool     `json:"result_word"`
	Written    []string `json:"written"`
}

// keyColumns is every column a row of the table holds, each with a value.
var keyColumns = []string{"input", "issue_key", "project_key", "in_prose", "as_word", "spec_word", "result_word", "written"}

// readKeyCases reads the table and holds its shape: every row holds each column and no other, with
// a value, each input is one row, and the shared vectors CORE-0, INFRA-007 and INFRA-1 are among
// them.
func readKeyCases(t *testing.T) []keyCase {
	t.Helper()
	raw, err := os.ReadFile("testdata/cases/keys.json")
	if err != nil {
		t.Fatalf("read the key cases: %v", err)
	}
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("read the key cases as rows: %v", err)
	}
	for index, row := range rows {
		if columns := slices.Sorted(maps.Keys(row)); !slices.Equal(columns, slices.Sorted(slices.Values(keyColumns))) {
			t.Errorf("row %d holds the columns %q, want %q", index, columns, keyColumns)
		}
		for column, value := range row {
			if bytes.Equal(value, []byte("null")) {
				t.Errorf("row %d holds null in %s, want a value", index, column)
			}
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var cases []keyCase
	if err := decoder.Decode(&cases); err != nil {
		t.Fatalf("decode the key cases: %v", err)
	}
	seen := map[string]bool{}
	for _, c := range cases {
		if seen[c.Input] {
			t.Errorf("the input %q is in two rows", c.Input)
		}
		seen[c.Input] = true
	}
	for _, shared := range []string{"CORE-0", "INFRA-007", "INFRA-1"} {
		if !seen[shared] {
			t.Errorf("the key cases hold no row of the shared vector %q", shared)
		}
	}
	if len(cases) == 0 {
		t.Fatal("the key cases hold no row")
	}
	return cases
}

// TestEveryKeyCaseHasOneAnswerForEachMeaning holds each function and pattern of keys.go to its
// column of every row: IsIssueKey, IssueKeyPattern, IssueKeyPrefix and SplitIssueKey to
// issue_key; IsProjectKey and ProjectKeyPattern to project_key; IssueKeyWordPattern to as_word;
// WrittenIssueKey and CompactIssueKeys to written. IssueKeyPrefix is held at every offset of every
// input to IssueKeyFragment anchored there, so the scanner and the patterns are one rule, and each
// key a column names passes IsIssueKey, at an offset of its input where IssueKeyPrefix reads it
// whole for the columns that find a key in the input.
func TestEveryKeyCaseHasOneAnswerForEachMeaning(t *testing.T) {
	t.Parallel()
	issueKey := regexp.MustCompile(dispatchwire.IssueKeyPattern)
	projectKey := regexp.MustCompile(dispatchwire.ProjectKeyPattern)
	keyPrefix := regexp.MustCompile(`^` + dispatchwire.IssueKeyFragment)
	word := regexp.MustCompile(dispatchwire.IssueKeyWordPattern)
	for _, c := range readKeyCases(t) {
		t.Run(c.Input, func(t *testing.T) {
			if got := dispatchwire.IsIssueKey(c.Input); got != c.IssueKey {
				t.Errorf("IsIssueKey(%q) = %t, want issue_key %t", c.Input, got, c.IssueKey)
			}
			if got := issueKey.MatchString(c.Input); got != c.IssueKey {
				t.Errorf("IssueKeyPattern matches %q: %t, want issue_key %t", c.Input, got, c.IssueKey)
			}
			if got := dispatchwire.IssueKeyPrefix(c.Input) == len(c.Input); got != c.IssueKey {
				t.Errorf("IssueKeyPrefix(%q) = %d of %d bytes, want the whole input to be a key: %t",
					c.Input, dispatchwire.IssueKeyPrefix(c.Input), len(c.Input), c.IssueKey)
			}
			project, number, ok := dispatchwire.SplitIssueKey(c.Input)
			if ok != c.IssueKey || ok && project+"-"+strconv.Itoa(number) != c.Input {
				t.Errorf("SplitIssueKey(%q) = %q, %d, %t, want issue_key %t and the key again from its parts",
					c.Input, project, number, ok, c.IssueKey)
			}
			for offset := range len(c.Input) + 1 {
				want := 0
				if match := keyPrefix.FindStringIndex(c.Input[offset:]); match != nil {
					want = match[1]
				}
				if got := dispatchwire.IssueKeyPrefix(c.Input[offset:]); got != want {
					t.Errorf("IssueKeyPrefix(%q) = %d, want IssueKeyFragment's %d", c.Input[offset:], got, want)
				}
			}

			if got := dispatchwire.IsProjectKey(c.Input); got != c.ProjectKey {
				t.Errorf("IsProjectKey(%q) = %t, want project_key %t", c.Input, got, c.ProjectKey)
			}
			if got := projectKey.MatchString(c.Input); got != c.ProjectKey {
				t.Errorf("ProjectKeyPattern matches %q: %t, want project_key %t", c.Input, got, c.ProjectKey)
			}

			if got := word.FindAllString(c.Input, -1); !slices.Equal(got, c.AsWord) {
				t.Errorf("IssueKeyWordPattern finds %q in %q, want as_word %q", got, c.Input, c.AsWord)
			}

			written := dispatchwire.CompactIssueKeys(c.Input)
			if key, ok := dispatchwire.WrittenIssueKey(c.Input); ok {
				written = []string{key}
			}
			if !slices.Equal(written, c.Written) {
				t.Errorf("the search bar reads %q as %q, want written %q", c.Input, written, c.Written)
			}
			for _, key := range written {
				if !dispatchwire.IsIssueKey(key) {
					t.Errorf("the search bar reads %q as %q, which is no issue key", c.Input, key)
				}
			}

			for column, keys := range map[string][]string{"in_prose": c.InProse, "as_word": c.AsWord, "spec_word": c.SpecWord} {
				for _, key := range keys {
					if !dispatchwire.IsIssueKey(key) {
						t.Errorf("%s names %q, which is no issue key", column, key)
					}
					if !readsAt(c.Input, key) {
						t.Errorf("%s names %q, which IssueKeyPrefix reads at no offset of %q", column, key, c.Input)
					}
				}
			}
		})
	}
}

// readsAt reports whether key stands in input at an offset where IssueKeyPrefix reads it whole.
func readsAt(input, key string) bool {
	for offset := range len(input) {
		if strings.HasPrefix(input[offset:], key) && dispatchwire.IssueKeyPrefix(input[offset:]) == len(key) {
			return true
		}
	}
	return false
}
