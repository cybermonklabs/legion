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

func TestPinnedCheckV69ReadClassification(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		argv []string
		read bool
	}{
		{"options between command words", []string{"pr", "-R", "acme/widgets", "list"}, true},
		{"positional option after separator", []string{"--", "-Z", "pr", "list"}, false},
		{"non-GitHub URL", []string{"pr", "view", "https://elsewhere.example/acme/widgets/pull/1"}, false},
		{"non-GitHub repo", []string{"pr", "list", "-R", "elsewhere.example/acme/widgets"}, false},
		{"non-GitHub host", []string{"pr", "list", "--hostname=elsewhere.example"}, false},
		{"GitHub subdomain hostname", []string{"api", "--hostname", "api.github.com", "repos/acme/widgets"}, true},
		{"GitHub API URL", []string{"api", "https://api.github.com/repos/acme/widgets"}, true},
		{"explicit GET with input", []string{"api", "repos/acme/widgets", "-X", "GET", "--input", "/dev/null"}, true},
		{"attached method with equals", []string{"api", "repos/acme/widgets", "-X=GET"}, true},
		{"method zero", []string{"api", "repos/acme/widgets", "-X", "0"}, false},
		{"method-looking option value", []string{"api", "repos/acme/widgets", "-q", "-XPOST"}, true},
		{"method letter inside a short option cluster", []string{"api", "repos/acme/widgets", "-iXPOST"}, false},
		{"field letter inside a short option cluster", []string{"api", "repos/acme/widgets", "-ifx=y"}, false},
		{"field-looking header value", []string{"api", "repos/acme/widgets", "-H", "-fx=y"}, true},
		{"method spelling after separator", []string{"api", "repos/acme/widgets", "--", "-XPOST"}, true},
		{"input spelling after separator", []string{"api", "repos/acme/widgets", "--", "--input=x"}, true},
		{"REST path named graphql with query string", []string{"api", "graphql?x=y"}, true},
		{"GraphQL query", []string{"api", "graphql", "-f", "query={viewer{login}}"}, true},
		{"GraphQL subscription", []string{"api", "graphql", "-f", "query=subscription{x}"}, true},
		{"GraphQL mutation", []string{"api", "graphql", "-f", "query=mutation{x}"}, false},
		{"secret short circuit", []string{"secret", "set", "TOKEN"}, true},
		{"GitHub REST write", []string{"api", "repos/acme/widgets/issues", "-f", "title=sample"}, false},
		{"clustered switch before the command", []string{"-iR", "acme/widgets", "pr", "list"}, false},
		{"clustered header changes the API endpoint", []string{"api", "-iH", "graphql", "repos/acme/widgets", "-XPOST"}, false},
		{"clustered repo option names a non-GitHub host", []string{"-iR=elsewhere.example/acme/widgets", "pr", "list"}, false},
		{"second separator is positional", []string{"--", "--", "pr", "list"}, false},
		{"hostname spelling inside an option value", []string{"pr", "list", "--jq", "--hostname=elsewhere.example"}, true},
		{"repo spelling after the separator", []string{"pr", "list", "--", "--repo=elsewhere.example/acme/widgets"}, true},
		{"issue type before its verb is not a value option", []string{"issue", "--type", "bug", "list"}, false},
		{"issue list consumes its type value", []string{"issue", "list", "--type", "https://elsewhere.example/type"}, true},
		{"issue list consumes its mention value", []string{"issue", "list", "--mention", "--hostname=elsewhere.example"}, true},
		{"pr list consumes its search value", []string{"pr", "list", "--search", "https://elsewhere.example/link"}, true},
		{"pr checkout consumes its branch value", []string{"pr", "checkout", "--branch", "--hostname=elsewhere.example"}, true},
		{"pr checks consumes its interval value", []string{"pr", "checks", "-i", "--hostname=elsewhere.example"}, true},
		{"pr diff consumes its exclude value", []string{"pr", "diff", "--exclude", "https://elsewhere.example/path"}, true},
		{"pr view comments is a switch", []string{"pr", "view", "-c", "https://elsewhere.example/pull/1"}, false},
		{"issue view comments is a switch", []string{"issue", "view", "-c", "https://elsewhere.example/issue/1"}, false},
		{"pr status does not consume an unlisted value", []string{"pr", "status", "-d", "https://elsewhere.example/path"}, false},
		{"issue status does not consume an unlisted value", []string{"issue", "status", "-d", "https://elsewhere.example/path"}, false},
		{"release prerelease switch leaves URL positional", []string{"release", "view", "-p", "https://elsewhere.example/acme/widgets"}, false},
		{"gist help", []string{"gist", "create", "--help"}, true},
		{"gist help disabled by last switch", []string{"gist", "new", "--help=true", "--help=false"}, false},
		{"gist help inside a short option cluster", []string{"gist", "create", "-ih"}, true},
		{"gist create alias without help", []string{"gist", "new"}, false},
		{"gist create description is not help", []string{"gist", "create", "--desc", "--help"}, false},
		{"gist new shares create description arity", []string{"gist", "new", "--desc", "--help"}, false},
		{"gist edit addition is not help", []string{"gist", "edit", "--add", "--help"}, false},
		{"gist ls shares list filter arity", []string{"gist", "ls", "--filter", "--help"}, false},
		{"gist view filename is not help", []string{"gist", "view", "--filename", "--help"}, false},
		{"gist help switch after description", []string{"gist", "new", "--desc", "example", "--help"}, true},
		{"unapproved option before command", []string{"--paginate", "api", "repos/acme/widgets"}, false},
		{"unapproved option before secret command", []string{"--hostname", "github.com", "secret", "list"}, false},
		{"unapproved option between pr and verb", []string{"pr", "--json", "number", "list"}, false},
		{"unapproved option between issue and verb", []string{"issue", "-a", "someone", "list"}, false},
		{"repo option between gist and verb", []string{"gist", "--repo=x/y", "list", "--help"}, true},
		{"repo option before pr command", []string{"-R", "acme/widgets", "pr", "list"}, true},
		{"help option between gist and verb", []string{"gist", "--help", "view"}, true},
		{"unapproved option between run and verb", []string{"run", "--json", "name", "list"}, false},
		{"unapproved option between repo and verb", []string{"repo", "--json", "name", "view"}, false},
		{"unapproved option before secret verb", []string{"secret", "--json", "name", "list"}, false},
		{"short help before command", []string{"-h", "pr", "list"}, false},
		{"short help before group verb", []string{"repo", "-h", "view"}, false},
		{"branch repo before filing verb", []string{"pr", "--branch-repo", "acme/widgets", "list"}, false},
		{"long help before command", []string{"--help", "pr", "list"}, true},
		{"short help after group verb", []string{"gist", "view", "-h"}, true},
		{"standalone api accepts options before operand", []string{"api", "--method", "GET", "repos/acme/widgets"}, true},
		{"standalone browse accepts options before operand", []string{"browse", "--foo", "acme/widgets"}, true},
		{"repo view consumes branch value", []string{"repo", "view", "--branch", "https://elsewhere.example/branch"}, true},
		{"repo list consumes topic value", []string{"repo", "list", "--topic", "https://elsewhere.example/topic"}, true},
		{"run list consumes commit value", []string{"run", "list", "-c", "--hostname=elsewhere.example"}, true},
		{"search code consumes filename value", []string{"search", "code", "--filename", "https://elsewhere.example/file"}, true},
		{"browse consumes branch value", []string{"browse", "--branch", "https://elsewhere.example/branch"}, true},
		{"extension exec is guarded", []string{"extension", "exec", "example"}, false},
		{"extension list stays a read", []string{"extension", "list"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ghroutetest.PinnedCheckReads(tc.argv); got != tc.read {
				t.Fatalf("PinnedCheckReads(%q) = %v, want %v", tc.argv, got, tc.read)
			}
		})
	}
}

func TestCheckedOnlyReadsStayOnGitHub(t *testing.T) {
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

func TestGhReadsAreProvenAgainstThePinnedCheck(t *testing.T) {
	t.Parallel()
	const prove = "compare the new Python checker with PinnedCheckReads and update the tag and digests together"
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
	const signedTag = "leak-check-v80"
	const signedPythonSHA256 = "e5e4dc5dc6b7d1f378be12f99b7fea42505f7131414f53200160220d91969fd4"
	if ReadsProvenCheckTag != signedTag || ReadsProvenCheckSHA256 != signedPythonSHA256 {
		t.Errorf("read proof names %s with SHA-256 %s, want signed %s public_leak_check.py with SHA-256 %s", ReadsProvenCheckTag, ReadsProvenCheckSHA256, signedTag, signedPythonSHA256)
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
			t.Errorf("ghroute reads %q as a read, and the pinned check's mode_gh as no read", spelling.argv)
		}
	}
	if admitted == 0 {
		t.Fatalf("writesNothing admits none of %d generated spellings", len(spellings))
	}
	t.Logf("%d spellings generated, %d admitted as reads, %d of them read otherwise by the check", len(spellings), admitted, mismatches)
	for _, args := range ghroutetest.ReadCalls() {
		if !ghroutetest.PinnedCheckReads(args) {
			t.Errorf("ghroute's read %q is no read to the pinned check's mode_gh", args)
		}
	}
}
