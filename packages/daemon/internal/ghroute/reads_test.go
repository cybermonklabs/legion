package ghroute

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghroute/ghroutetest"
)

func TestGhWritesNothingReadsTheLeafAndTheMethod(t *testing.T) {
	t.Parallel()
	for _, calls := range []struct {
		argvs [][]string
		want  bool
	}{
		{ghroutetest.ReadCalls(), true},
		{ghroutetest.GuardedCalls, false},
		{ghroutetest.GuardedLeafSpellings, false},
		{ghroutetest.GuardedAPICrossProducts(), false},
	} {
		for _, argv := range calls.argvs {
			target, err := TargetOf(argv, nil, savedGhHelp, noGitRepository, ghroutetest.OwnersOwnDirectories)
			if err != nil {
				t.Errorf("TargetOf(%q) = %v", argv, err)
				continue
			}
			if target.WritesNothing != calls.want {
				t.Errorf("TargetOf(%q) writes nothing = %v, want %v", argv, target.WritesNothing, calls.want)
			}
		}
	}
}

func TestGhGraphQLQueryRead(t *testing.T) {
	t.Parallel()
	for _, tc := range ghroutetest.GraphQLQueryCalls {
		if got := graphQLQueryRead(tc.Argv); got != tc.Read {
			t.Errorf("graphQLQueryRead(%q) = %v, want %v", tc.Argv, got, tc.Read)
		}
		if !tc.Read {
			continue
		}
		if target, err := TargetOf(tc.Argv, nil, savedGhHelp, noGitRepository, ghroutetest.OwnersOwnDirectories); err != nil || target.WritesNothing {
			t.Errorf("TargetOf(%q) = %+v, %v; want a call it reads, which writes nothing by no rule of writesNothing's", tc.Argv, target, err)
		}
	}
}

func TestReadsStayOnGitHub(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		path []string
		args []string
		read bool
	}{
		{[]string{"search", "code"}, []string{"https://elsewhere.example/file"}, false},
		{[]string{"pr", "list"}, []string{"--search", "https://elsewhere.example/file"}, false},
		{[]string{"pr", "list"}, []string{"-R", "elsewhere.example/acme/widgets"}, false},
		{[]string{"pr", "view"}, []string{"https://github.com/acme/widgets/pull/1"}, true},
		{[]string{"pr", "list"}, []string{"-R", "github.com/acme/widgets"}, true},
	} {
		argv := slices.Concat(tc.path, tc.args)
		if got := writesNothing(argv, tc.path); got != tc.read {
			t.Errorf("writesNothing(%q) = %t, want %t", argv, got, tc.read)
		}
	}
}

func TestGhReadGrammarNamesEachOptionAsItsHelpDoes(t *testing.T) {
	t.Parallel()
	grammars := maps.Clone(readLeaves)
	grammars["api"] = apiReadOptions
	for leaf, options := range grammars {
		cmd, err := readGhCommand(strings.Fields(leaf), ghHelpWhat(strings.Fields(leaf)), savedGhHelp)
		if err != nil {
			t.Errorf("gh %s's saved help: %v", leaf, err)
			continue
		}
		for spelling, takesValue := range options {
			name, listed := "", false
			if long, ok := strings.CutPrefix(spelling, "--"); ok {
				name = long
				_, listed = cmd.flags[name]
			} else if len(spelling) == 2 && spelling[0] == '-' {
				name, listed = cmd.shorts[spelling[1]]
			}
			if !listed {
				t.Errorf("gh %s's read grammar names %s, which its help does not list", leaf, spelling)
				continue
			}
			flag := cmd.flags[name]
			if flag.uncertain || flag.optional || flag.value != takesValue {
				t.Errorf("gh %s's read grammar reads %s as taking a value: %v; its help says %+v", leaf, spelling, takesValue, flag)
			}
			if name == "web" || name == "help" || strings.Contains(strings.ToLower(flag.description), "browser") {
				t.Errorf("gh %s's read grammar names %s (%q), which opens a browser or prints help", leaf, spelling, flag.description)
			}
			if _, sends := sentFileOptions[name]; sends {
				t.Errorf("gh %s's read grammar names %s, whose value can name a file gh sends", leaf, spelling)
			}
		}
	}
}
