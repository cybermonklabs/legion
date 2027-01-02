package refs

import (
	"maps"
	"strings"
	"testing"
)

func TestReferencedByKindsHoldEachReadKindOnce(t *testing.T) {
	t.Parallel()
	for _, parse := range []struct {
		name  string
		parse func([]string) (ReferencedByKinds, bool)
		kind  string
	}{
		{"edge kinds", ReferencedByEdgeKinds, "mentions"},
		{"node kinds", ReferencedByNodeKinds, "issue"},
	} {
		alone := map[string]bool{parse.kind: true}
		for _, read := range []struct {
			listed []string
			held   map[string]bool
			named  bool
		}{
			{append(strings.Split(strings.Repeat(parse.kind+",unknown_kind,", 4096), ","), " "+parse.kind+" "), alone, true},
			{[]string{"unknown_kind"}, map[string]bool{}, true},
			{[]string{parse.kind, "unknown_kind"}, alone, true},
			{[]string{"unknown_kind", "other_unknown", parse.kind, "unknown_kind"}, alone, true},
			{[]string{"", " ", "\t"}, map[string]bool{}, false},
			{nil, map[string]bool{}, false},
		} {
			kinds, named := parse.parse(read.listed)
			if !maps.Equal(kinds.held, read.held) || named != read.named {
				t.Errorf("%s of %d members: holding %v, named %t; want %v and %t", parse.name, len(read.listed), kinds.held, named, read.held, read.named)
			}
		}
	}
}
