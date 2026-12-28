package workspace

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

func TestAReviewRefusesCommitIDsOfTwoFormatsBeforeItOpensAStore(t *testing.T) {
	t.Parallel()
	sha1, sha256 := strings.Repeat("a1", 20), strings.Repeat("b2", 32)
	sha1Format, ok := commitid.FormatOf(sha1)
	if !ok {
		t.Fatal("commitid does not recognize a SHA-1 id")
	}
	sha256Format, ok := commitid.FormatOf(sha256)
	if !ok {
		t.Fatal("commitid does not recognize a SHA-256 id")
	}
	for _, tc := range []struct {
		name string
		ids  []string
		want commitid.Format
		ok   bool
	}{
		{"one SHA-1 id", []string{sha1}, sha1Format, true},
		{"one SHA-256 id", []string{sha256}, sha256Format, true},
		{"two SHA-256 ids", []string{sha256, sha256}, sha256Format, true},
		{"a SHA-1 id and a SHA-256 id", []string{sha1, sha256}, commitid.Format{}, false},
		{"a SHA-256 id cut to 40 digits beside a whole one", []string{sha256, sha256[:40]}, commitid.Format{}, false},
		{"an id in capitals", []string{strings.ToUpper(sha256)}, commitid.Format{}, false},
		{"an id of 63 digits", []string{sha256[:63]}, commitid.Format{}, false},
		{"no id", nil, commitid.Format{}, false},
	} {
		if got, ok := reviewFormatOf(tc.ids...); got != tc.want || ok != tc.ok {
			t.Errorf("reviewFormatOf for %s = %+v, %t; want %+v, %t", tc.name, got, ok, tc.want, tc.ok)
		}
	}
	dir := filepath.Join(t.TempDir(), "absent")
	if _, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, "/bin/false", dir, sha1, sha256, ""); err == nil || !strings.Contains(err.Error(), "of one object format") {
		t.Errorf("a diff from a SHA-1 base to a SHA-256 head = %v, want the refusal of two formats", err)
	}
	if _, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, "/bin/false", dir, sha256, sha256, sha1); err == nil || !strings.Contains(err.Error(), "previous commit ID of the head's object format") {
		t.Errorf("a SHA-256 diff from a SHA-1 previous head = %v, want its refusal", err)
	}
}

func TestReviewCommitParentsOfASHA256CommitAreTheLinesGitReads(t *testing.T) {
	t.Parallel()
	tree, one, two := strings.Repeat("6e", 32), strings.Repeat("11", 32), strings.Repeat("ab", 32)
	sha256Format, ok := commitid.FormatOf(tree)
	if !ok {
		t.Fatal("commitid does not recognize a SHA-256 id")
	}
	const identity = "author A <a@example.com> 1 +0000\ncommitter A <a@example.com> 1 +0000\n"
	merge := "tree " + tree + "\nparent " + one + "\nparent " + two + "\n" + identity + "\nmerge\n"
	if got, err := reviewCommitParents(sha256Format, "a merge", []byte(merge)); err != nil || !slices.Equal(got, []string{one, two}) {
		t.Errorf("parents of a SHA-256 merge = %v, %v; want %s and %s", got, err, one, two)
	}
	for _, tc := range []struct{ name, body string }{
		{"a SHA-256 commit read as SHA-1", merge},
		{"a tree of 40 digits", "tree " + tree[:40] + "\n" + identity},
	} {
		format := sha256Format
		if tc.name == "a SHA-256 commit read as SHA-1" {
			format = commitid.SHA1
		}
		if got, err := reviewCommitParents(format, tc.name, []byte(tc.body)); err == nil {
			t.Errorf("parents of %s = %v, want a refusal", tc.name, got)
		}
	}
}
