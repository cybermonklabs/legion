package ghroute

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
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

func TestGhReadsAreProvenAgainstThePinnedCheck(t *testing.T) {
	t.Parallel()
	const prove = "follow the steps in ReadsProvenCheckTag's comment (reads.go): read the definitions it lists and every definition they reach in the new check, port each change to what they read as a read into ghroutetest.PinnedCheckReads and the new sha256 into ghroutetest.PinnedCheckPortSHA256, move leakguard.ParentLookupArgs, leakguard.VisibilityReadArgs and the variables cmd/legion asks of those two calls with any change of the check's fork_parent and vis_of, read the time each gives one try of its gh call against cmd/legion's visibilityAnswerBound, move docs/deployment.md's lines that spell the lookup out with any change of its words, its variables or that time, read the words the check's visibility read looks for in its gh's standard error against those `legion gh` prints when it cannot answer that read (leakguard's notFoundText and rateLimitError), run INFRA-3562's xcheck4069 harness (xcheck4069.tar.gz) against the check with 0 mismatching rows, then name its tag and the sha256 of its public_leak_check.py in ReadsProvenCheckTag and ReadsProvenCheckSHA256"
	dockerfile, err := os.ReadFile(filepath.Join("..", "..", "docker", "worker.Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	pinned := regexp.MustCompile(`(?m)^ARG LEAK_CHECK_TAG=(\S+)$`).FindSubmatch(dockerfile)
	if pinned == nil {
		t.Fatal("worker.Dockerfile holds no ARG LEAK_CHECK_TAG=<tag> line")
	}
	if string(pinned[1]) != ReadsProvenCheckTag {
		t.Errorf("the worker image pins %s, and the read rule was proven against %s: for %s, %s", pinned[1], ReadsProvenCheckTag, pinned[1], prove)
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(ReadsProvenCheckSHA256) {
		t.Errorf("ReadsProvenCheckSHA256 is %q, want 64 lowercase hex digits", ReadsProvenCheckSHA256)
	}
	if ghroutetest.PinnedCheckPortSHA256 != ReadsProvenCheckSHA256 {
		t.Errorf("ReadsProvenCheckSHA256 names the public_leak_check.py whose sha256 is %s, and ghroutetest.PinnedCheckReads ports the one whose sha256 is %s: for %s, %s", ReadsProvenCheckSHA256, ghroutetest.PinnedCheckPortSHA256, ReadsProvenCheckTag, prove)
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

type ghSpelling struct{ argv, path []string }

var ghAPISpellingGroups = [][]string{
	{"--paginate"}, {"--slurp"}, {"--jq", ".x"}, {"-q", ".[].number"}, {"--template", "{{.}}"}, {"-t", "{{.}}"}, {"--cache", "1h"},
	{"-X", "GET"}, {"--method", "GET"}, {"-H", "Accept: application/json"}, {"--header", "Accept: application/json"},
	{"-q", ""}, {"--jq", ""}, {"-H", ""}, {"-q"}, {"-H"}, {"-X"},
	{"--"}, {"-i=false"}, {"-X=GET"}, {"--jq=.x"}, {"-q.x"}, {"-XGET"}, {"-H", "-x"},
	{"-XPOST"}, {"-X", "POST"}, {"-X", "get"}, {"--method=GET"}, {"-f", "x=y"}, {"--input", "-"},
	{"graphql"}, {"https://api.github.com/repos/acme/widgets/pulls"},
}

func ghGeneratedSpellings() []ghSpelling {
	var spellings []ghSpelling
	api := []string{"api"}
	var grow func(groups [][]string)
	grow = func(groups [][]string) {
		for at := range len(groups) + 1 {
			argv := slices.Concat(api, slices.Concat(groups[:at]...), []string{ghroutetest.APIReadEndpoints[0]}, slices.Concat(groups[at:]...))
			spellings = append(spellings, ghSpelling{argv: argv, path: api})
		}
		if len(groups) < 3 {
			for _, group := range ghAPISpellingGroups {
				grow(append(slices.Clone(groups), group))
			}
		}
	}
	grow(nil)
	for _, leaf := range slices.Sorted(maps.Keys(readLeaves)) {
		options := readLeaves[leaf]
		for _, option := range slices.Sorted(maps.Keys(options)) {
			argv := append(slices.Clone(ghroutetest.ReadLeafCalls[leaf]), option)
			if options[option] {
				argv = append(argv, "a-value")
			}
			spellings = append(spellings, ghSpelling{argv: argv, path: strings.Fields(leaf)})
		}
	}
	return spellings
}

func TestGhReadsOnlyWhatTheSharedCheckReadsAsARead(t *testing.T) {
	t.Parallel()
	spellings := ghGeneratedSpellings()
	admitted, mismatches := 0, 0
	for _, spelling := range spellings {
		if !writesNothing(spelling.argv, spelling.path) {
			continue
		}
		admitted++
		if !ghroutetest.PinnedCheckReads(spelling.argv) {
			mismatches++
			t.Errorf("ghroute reads %q as a read, and the pinned check's gh_guard as no read", spelling.argv)
		}
	}
	if admitted == 0 {
		t.Fatalf("writesNothing admits none of %d generated spellings", len(spellings))
	}
	t.Logf("%d spellings generated, %d admitted as reads, %d of them read otherwise by the check", len(spellings), admitted, mismatches)
	for _, args := range ghroutetest.ReadCalls() {
		if !ghroutetest.PinnedCheckReads(args) {
			t.Errorf("ghroute's read %q is no read to the pinned check's gh_guard", args)
		}
	}
}
