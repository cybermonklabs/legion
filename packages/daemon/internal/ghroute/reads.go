package ghroute

import (
	"net/url"
	"slices"
	"strings"
)

// ReadsProvenCheckTag and ReadsProvenCheckSHA256 are the shared check the read rule
// (writesNothing, which Target.WritesNothing answers) was proven against: its tag, which is the
// tag the worker image pins (`ARG LEAK_CHECK_TAG` in packages/daemon/docker/worker.Dockerfile,
// which TestGhReadsAreProvenAgainstThePinnedCheck holds to this one), and the sha256 of that
// tag's leak-check/public_leak_check.py. A caller's guard lets the shared check alone read a call
// that writes nothing only where the public_leak_check.py beside the check it resolved hashes to
// this (leakguard.GhRequest.ProvenCheck), so a pod under another pin, a tmux pane's check of
// another version, and a check edited under the same tag get the whole guard. A bump of the pin
// fails that test until the tag, the sha256 and the tests' port of the check all move: read the
// new check's gh_guard, is_read, READ_ALL, READ_TWO, collect and api_read, and every definition
// they reach (graphql_endpoint, API_VALUE_OPTS and FIELD_ARGS among them), against the old tag's;
// port each change to what they read as a read into ghroutetest.PinnedCheckReads and the new
// sha256 into ghroutetest.PinnedCheckPortSHA256; read the new check's fork_parent and vis_of, and
// what they build their gh calls of (PARENT_LOOKUP_JQ, _read_visibility, and the environment each
// sets and removes), against leakguard.ParentLookupArgs and leakguard.VisibilityReadArgs and the
// variables cmd/legion's sharedCheckParentLookup and sharedCheckVisibilityRead ask of the call
// (parentLookupUnset, GH_HOST, PUBLIC_LEAK_CHECK_VISIBILITY_READ), and move them with any change:
// `legion gh` answers those two reads by their exact words and variables, every test builds the
// call from those functions, and a call that differs in one word or one variable is guarded whole,
// where a private-name rule naming the push's destination refuses the check's own read; read the
// time each of those two gives one try of its gh call (PARENT_LOOKUP_SECONDS, _read_visibility's
// timeout) against cmd/legion's visibilityAnswerBound, which with procgroup's grace must end every
// gh it starts for them before the check stops waiting, and move docs/deployment.md's lines that
// spell the lookup out with any change of its words, its variables or that time; read the words
// _read_visibility (from leak-check-v54) looks for in its gh's standard error against those
// `legion gh` prints when it cannot answer that read (leakguard's notFoundText and
// rateLimitError); run the xcheck4069 harness against the new check with 0 mismatching rows; then
// write its tag here and the sha256 of its public_leak_check.py,
// `git show <tag>:leak-check/public_leak_check.py | sha256sum` in the shared check's own
// repository.
const (
	ReadsProvenCheckTag    = "leak-check-v65"
	ReadsProvenCheckSHA256 = "c9de67d5912999d7f7aa144a3c56c87761fa28a67d2c9a731d32f1f395da6bb4"
)

var readLeaves = map[string]map[string]bool{
	"pr view": readOptions(
		readRepo+readJSON,
		"-c --comments"),
	"pr list": readOptions(
		readRepo+readJSON+"--app -a --assignee -A --author -B --base -H --head -l --label -L --limit -S --search -s --state",
		"-d --draft"),
	"pr diff": readOptions(
		readRepo+"--color -e --exclude",
		"--allow-escape-sequences --name-only --patch"),
	"pr checks": readOptions(
		readRepo+readJSON+"-i --interval",
		"--fail-fast --required --watch"),
	"pr status": readOptions(
		readRepo+readJSON,
		"-c --conflict-status"),
	"run view": readOptions(
		readRepo+readJSON+"-a --attempt -j --job",
		"--exit-status --log --log-failed -v --verbose"),
	"run list": readOptions(
		readRepo+readJSON+"-b --branch -c --commit --created -e --event -L --limit -s --status -u --user -w --workflow",
		"-a --all"),
	"run watch": readOptions(
		readRepo+"-i --interval",
		"--compact --exit-status"),
	"issue view": readOptions(
		readRepo+readJSON,
		"-c --comments"),
	"issue list": readOptions(
		readRepo+readJSON+"--app -a --assignee -A --author -l --label -L --limit --mention -m --milestone -S --search -s --state --type",
		""),
	"issue status": readOptions(
		readRepo+readJSON,
		""),
	"repo view": readOptions(
		readJSON+"-b --branch",
		""),
	"repo list": readOptions(
		readJSON+"-l --language -L --limit --topic --visibility",
		"--archived --fork --no-archived --source"),
	"release view": readOptions(
		readRepo+readJSON,
		""),
	"release list": readOptions(
		readRepo+readJSON+"-L --limit -O --order",
		"--exclude-drafts --exclude-pre-releases"),
	"workflow view": readOptions(
		readRepo+"-r --ref",
		"-y --yaml"),
	"workflow list": readOptions(
		readRepo+readJSON+"-L --limit",
		"-a --all"),
	"search code": readOptions(
		readRepo+readJSON+"--extension --filename --language -L --limit --match --owner --size",
		""),
	"search commits": readOptions(
		readRepo+readJSON+"--author --author-date --author-email --author-name --committer --committer-date "+
			"--committer-email --committer-name --hash -L --limit --order --owner --parent --sort --tree --visibility",
		"--merge"),
	"search issues": readOptions(
		readRepo+readJSON+"--app --assignee --author --closed --commenter --comments --created --interactions "+
			"--involves --label --language -L --limit --match --mentions --milestone --order --owner --project --reactions "+
			"--search-type --sort --state --team-mentions --updated --visibility",
		"--archived --include-prs --locked --no-assignee --no-label --no-milestone --no-project"),
	"search prs": readOptions(
		readRepo+readJSON+"--app --assignee --author -B --base --checks --closed --commenter --comments --created "+
			"-H --head --interactions --involves --label --language -L --limit --match --mentions --merged-at --milestone "+
			"--order --owner --project --reactions --review --review-requested --reviewed-by --sort --state --team-mentions "+
			"--updated --visibility",
		"--archived --draft --locked --merged --no-assignee --no-label --no-milestone --no-project"),
	"search repos": readOptions(
		readJSON+"--created --followers --forks --good-first-issues --help-wanted-issues --include-forks --language "+
			"--license -L --limit --match --number-topics --order --owner --size --sort --stars --topic --updated --visibility",
		"--archived"),
	"label list": readOptions(
		readRepo+readJSON+"-L --limit --order -S --search --sort",
		""),
	"cache list": readOptions(
		readRepo+readJSON+"-k --key -L --limit -O --order -r --ref -S --sort",
		""),
}

const (
	readRepo = "-R --repo "
	readJSON = "-q --jq -t --template --json "
)

var apiReadOptions = readOptions("-q --jq -t --template --cache -X --method -H --header", "--paginate --slurp")

func apiReadValue(option, value string) bool {
	switch option {
	case "-X", "--method":
		return value == "GET"
	case "-H", "--header":
		return !methodOverrideHeaders[headerName(value)]
	}
	return true
}

var methodOverrideHeaders = map[string]bool{"x-http-method-override": true, "x-http-method": true, "x-method-override": true}

func headerName(value string) string {
	name, _, _ := strings.Cut(value, ":")
	return strings.ToLower(strings.TrimSpace(name))
}

func readOptions(values, switches string) map[string]bool {
	options := map[string]bool{}
	for _, spelling := range strings.Fields(values) {
		options[spelling] = true
	}
	for _, spelling := range strings.Fields(switches) {
		options[spelling] = false
	}
	return options
}

func writesNothing(argv, path []string) bool {
	if len(argv) < len(path) || !slices.Equal(argv[:len(path)], path) {
		return false
	}
	if slices.Equal(path, []string{"api"}) {
		return readGrammar(argv[1:], apiReadOptions, true)
	}
	options, listed := readLeaves[strings.Join(path, " ")]
	return listed && readGrammar(argv[len(path):], options, false)
}

var graphQLReadOptions = readOptions("-f --raw-field -F --field -H --header -q --jq -t --template", "--paginate --slurp")

func graphQLQueryRead(argv []string) bool {
	if len(argv) < 2 || argv[0] != "api" || argv[1] != "graphql" {
		return false
	}
	query, queries := "", 0
	for i := 2; i < len(argv); i++ {
		option := argv[i]
		takesValue, named := graphQLReadOptions[option]
		if !named {
			return false
		}
		if !takesValue {
			continue
		}
		if i++; i == len(argv) {
			return false
		}
		value := argv[i]
		switch option {
		case "-f", "--raw-field", "-F", "--field":
			key, text, valued := strings.Cut(value, "=")
			typed := option == "-F" || option == "--field"
			switch {
			case !valued, typed && strings.HasPrefix(text, "@"):
				return false
			case key == "query" && !typed:
				query, queries = text, queries+1
			case strings.Contains(key, "query"):
				return false
			}
		case "-H", "--header":
			if name := headerName(value); methodOverrideHeaders[name] || name == "content-length" {
				return false
			}
		}
	}
	lower := strings.ToLower(query)
	return queries == 1 && !strings.Contains(lower, "mutation") && !strings.Contains(lower, "subscription")
}

func readGrammar(args []string, options map[string]bool, api bool) bool {
	arguments := 0
	for i := 0; i < len(args); i++ {
		word := args[i]
		if !strings.HasPrefix(word, "-") {
			arguments++
			if api && (arguments > 1 || word == "" || !apiRESTEndpoint(word)) {
				return false
			}
			continue
		}
		takesValue, named := options[word]
		if !named {
			return false
		}
		if takesValue {
			i++
			if i == len(args) || args[i] == "" || strings.HasPrefix(args[i], "-") {
				return false
			}
			if api && !apiReadValue(word, args[i]) {
				return false
			}
		}
	}
	return !api || arguments == 1
}

func apiRESTEndpoint(endpoint string) bool {
	if strings.Contains(endpoint, "://") {
		return false
	}
	path := endpoint
	if end := strings.IndexAny(path, "?#"); end >= 0 {
		path = path[:end]
	}
	decoded, err := url.PathUnescape(path)
	if err != nil {
		return false
	}
	for _, segment := range strings.Split(decoded, "/") {
		if segment == "." || segment == ".." || strings.EqualFold(segment, "graphql") {
			return false
		}
	}
	return true
}
