package pmdoc

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestRestoreEditsForwardReferenceBesideAddress(t *testing.T) {
	const markdown = "Mail ada@example.test and see [^later]."
	labels := []string{"later"}
	baseLabels := labels
	if os.Getenv("RESTORE_DROP_BASE_LABELS") == "1" {
		baseLabels = nil
	}
	inline := func(nodes []*Node, err error) (*Node, error) {
		return &Node{Type: "paragraph", Children: nodes}, err
	}
	for _, test := range []struct {
		name  string
		parse func() (*Node, error)
	}{
		{"written fragment", func() (*Node, error) {
			return ParseFragmentReferring(markdown, false, labels, NewWriteBudget(), nil)
		}},
		{"base fragment", func() (*Node, error) {
			return ParseFragmentAsBaseReferring(markdown, false, baseLabels)
		}},
		{"written inline", func() (*Node, error) {
			return inline(ParseInlineReferring(markdown, labels, NewWriteBudget()))
		}},
		{"base inline", func() (*Node, error) {
			return inline(ParseInlineAsBaseReferring(markdown, baseLabels))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := test.parse()
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if got := CalledFootnoteLabels(tree); !slices.Equal(got, labels) {
				t.Errorf("references = %q, want %q", got, labels)
			}
			if got := TextContent(tree); !strings.Contains(got, "ada@example.test") {
				t.Errorf("address missing from text %q", got)
			}
		})
	}
}
