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
// fails that test until the tag, the SHA-256 and the test oracle all move. Compare the new check's
// mode_gh and its read classification with the old tag, and port the changes to PinnedCheckReads.
// Run TestGhReadsOnlyWhatTheSharedCheckReadsAsARead in this package and cross-check the real
// Python checker with the harness at dispatch://INFRA-3562/artifact/xcheck4069-tar-gz.
// Require zero mismatches before updating the pins. In agent-infra, compute the new digest with
// `git show <tag>:leak-check/public_leak_check.py | sha256sum`.
// Compare the check's GitHub callbacks with the matchers in cmd/legion/gh_visibility.go. Update
// the visibility lookup instructions in docs/deployment.md if the callbacks change. The wrapper
// must answer the visibility callback before the check's subprocess bound expires.
const (
	ReadsProvenCheckTag    = "leak-check-v69"
	ReadsProvenCheckSHA256 = "60e49a675a7fdf5760be6c952f32e29f0c3e63c646309a7bea29a248b90c4599"
)

// readLeaves are the leaves that send GitHub no request that writes, by the canonical path the
// help of gh 2.98.0, the gh the worker image pins, names on their USAGE lines, each with the
// options a call of it may be given and still count as a read (readGrammar): every option its
// help lists, by each of its spellings, but --help and --web. A call is read with the help of
// the gh its caller reads (TargetOf's help: for `legion gh`, the gh LEGION_GH_PATH names) and
// matched to this list by that path, so under another gh a leaf of the same name counts; the gate
// is the shared check alone (ReadsProvenCheckSHA256), not gh's version, whose read would cost a
// gh process on every call. The path is also the spelling a call must be typed with to count as
// a read (writesNothing: `pr ls` resolves to `pr list` and is guarded whole). Each reads and
// prints, or polls until a run or the checks end (`run watch`, `pr checks --watch`), and no
// option named here sends GitHub a write. One writes a file of gh's own: `run view --log` keeps
// the run's log zip in gh's cache directory, which sends GitHub nothing. Those that can open the
// page in a browser do it only under --web, which no leaf names here, so a call giving it in any
// spelling is guarded whole. A test (TestGhReadGrammarNamesEachOptionAsItsHelpDoes) holds every
// option named here to its help, and fails for one whose help names a browser. A leaf not here is
// guarded whole, every leaf a later gh adds among them, and so is a leaf that reads GitHub to
// write somewhere else of the role's: `pr checkout` and `repo clone` write the working directory,
// `run download` and `release download` the files they name, `browse` hands a URL to whatever
// browser runs.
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

// readRepo and readJSON are spellings of options many read leaves take, each a value's: the
// repository (-R/--repo, inherited by most, a filter of the search leaves), and the JSON output
// and its filters.
const (
	readRepo = "-R --repo "
	readJSON = "-q --jq -t --template --json "
)

// apiReadOptions are the options a `gh api` read may be given (readGrammar), none of which makes
// gh send anything but a GET of its endpoint: --jq/-q, --template/-t, --cache, -X/--method and
// -H/--header, each taking a value, and --paginate and --slurp. A method is admitted only as
// exactly GET, and a header only where it names no method override (apiReadValue). -X/--method
// GET and -H/--header are admitted only where the pinned check reads every spelling of them as a
// read too, and the generated spellings of TestGhReadsOnlyWhatTheSharedCheckReadsAsARead hold
// that, against ghroutetest.PinnedCheckReads.
var apiReadOptions = readOptions("-q --jq -t --template --cache -X --method -H --header", "--paginate --slurp")

// apiReadValue says whether a `gh api` read admits value for option, beyond what readGrammar
// asks of every value: a method only where it is exactly GET, and a header only where its name is
// no method override (methodOverrideHeaders).
func apiReadValue(option, value string) bool {
	switch option {
	case "-X", "--method":
		return value == "GET"
	case "-H", "--header":
		return !methodOverrideHeaders[headerName(value)]
	}
	return true
}

// methodOverrideHeaders are the request headers, lowercased, that some servers read as the
// request's method in place of the one it was sent with. This cannot know that GitHub reads none
// of them, so a call that sets one is guarded whole.
var methodOverrideHeaders = map[string]bool{"x-http-method-override": true, "x-http-method": true, "x-method-override": true}

// headerName is the name of the request header value sets, as gh's -H/--header takes one,
// `<name>:<value>`: the text before the first colon, trimmed and lowercased, as
// methodOverrideHeaders names a header.
func headerName(value string) string {
	name, _, _ := strings.Cut(value, ":")
	return strings.ToLower(strings.TrimSpace(name))
}

// readOptions are a read grammar's options from two lists of spellings, each separated by
// spaces: values, the options that take a value, which are true, and switches, the options that
// stand alone, which are false.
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

// writesNothing is the rule for a call that writes nothing, held here once and pointed to from
// everywhere else (Target.WritesNothing): whether the call, argv as typed and path the leaf its
// words resolved to, sends GitHub nothing that writes, runs no browser, and is read as a read by
// the shared check too, so that the check spends no visibility read on it either and refuses a
// credential in it.
//
// The shared check's mode_gh classifies GitHub-only calls by their parsed command words and,
// for `gh api`, by the method, endpoint and supplied data. It returns for reads before it
// looks up any target. The wrapper keeps a narrower grammar that also excludes options and
// argument forms for which the two parsers might disagree.
//
// So this admits a read by a grammar of the words as typed, which gh's parse and the check's
// read alike, and never by refusing the shapes the two were found to read otherwise: argv begins
// with the leaf's canonical path, with no cobra alias (`pr ls`) and no option before the command
// (`-R o/r pr view`, which the check also reads as a read, and this does not, to keep one rule);
// the leaf is on readLeaves or is `gh api`; and the
// words after the path are in that leaf's grammar (readGrammar). Every other call writes, and is
// guarded whole: a read typed in another shape costs the visibility read and nothing more, which
// a role avoids by typing the shape admitted here. TargetOf asks this only of a command it read
// whole, and never of a help call. The rule holds for the check it was proven against, and the
// guard trusts it under that check alone (ReadsProvenCheckSHA256).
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

// graphQLReadOptions are the options a `gh api graphql` query may be given (graphQLQueryRead),
// each spelling keyed as readOptions keys one: -f/--raw-field, -F/--field, -H/--header, -q/--jq
// and -t/--template, each taking a value, and the switches --paginate and --slurp.
var graphQLReadOptions = readOptions("-f --raw-field -F --field -H --header -q --jq -t --template", "--paginate --slurp")

// graphQLQueryRead says whether argv, a call as typed, is a query of GitHub's GraphQL API that
// writes nothing. Such a query runs with GH_CONFIG_DIR's directory where it names only owners the
// bundle holds no directory for, as a call writesNothing admits does (selectors.dir). It is no
// rule of the guard's: writesNothing admits no `gh api graphql`, so a caller's guard reads such a
// call whole (Target.WritesNothing).
//
// gh sends a call to its GraphQL API where the endpoint is exactly the word `graphql` (cli/cli
// v2.98.0 pkg/cmd/api/api.go, `isGraphQL := opts.RequestPath == "graphql"`), as a POST of its
// fields, the query among them. So argv begins with `api graphql`, no word before them, and every
// word after them is one of the options api.go's NewCmdApi defines that leave the request that
// POST, its value in the next word: -f/--raw-field and -F/--field, -H/--header naming no method
// override (methodOverrideHeaders) and no Content-Length, which gh sets as the length of the body
// it sends (pkg/cmd/api/http.go), -q/--jq and -t/--template; or one of the switches --paginate
// and --slurp. No --input, whose file gh sends as the body, no -X/--method, no --hostname, no
// value joined to its option, no `--` and no other option.
//
// Every field is key=value, its key the text before the first `=`. gh's parseFields
// (pkg/cmd/api/fields.go) reads a `[` or a `]` in a key as nesting, and sets the request's query
// from any key whose first named part it reads as `query`: `query[]`, `query[x]`, `query]x` and
// `[query]` among them. Each part it reads is text of the key, so exactly one field's key is
// exactly `query`, and no other key holds the word. That field is raw (-f/--raw-field), since gh
// rewrites a typed field's value after this read it (magicFieldValue): it fills `{owner}`,
// `{repo}` and `{branch}`, and `:owner`, `:repo` and `:branch`, from the working directory's
// repository (fillPlaceholders), and reads a value beginning with `@` from a file or standard
// input, which no typed field's value here does.
//
// The query's text holds neither `mutation` nor `subscription`, in any case and wherever it
// stands, in a string, in a comment and inside a longer name (`viewerSubscription`) among them: a
// GraphQL document runs a mutation or a subscription only through that keyword, so a text holding
// neither word runs neither, whatever a parser makes of the rest of it. The rule reads no GraphQL
// syntax because GitHub's lexer ends a block string at other quotes than the GraphQL
// specification's: graphql-ruby's BLOCK_STRING_REGEXP (lib/graphql/language/lexer.rb) closes one
// at an escaped `\"""` followed by a fourth quote, which the specification reads as text of the
// string, so a lexer written to the specification took for string text a mutation GitHub runs, as
// the review of cybermonklabs/legion#4035 measured at c13c4a67.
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

// readGrammar says whether args, the words of a call after its leaf's path, are in the read
// grammar of a leaf that takes options (readLeaves, apiReadOptions). A word that begins with `-`
// is one of options' spellings, whole: so no `--name=value`, no value joined to a short option
// (`-q.x`, `-XGET`), no short options run together (`-cw`), no `--` and no option options does
// not name. An option that takes a value has it in the next word, which is not empty and does not
// begin with `-`. Every other word is an argument. For `gh api` (api) there is exactly one, its
// endpoint, a relative REST path (apiRESTEndpoint), and each value passes apiReadValue.
//
// In this grammar the option values cannot be mistaken for options by the shared check.
// For the API, there is one relative REST endpoint and no field, input or method other than GET.
// For other leaves, reject non-GitHub URLs even in option values. The wrapper
// keeps these calls under the whole guard even if the checker counts them as reads.
func readGrammar(args []string, options map[string]bool, api bool) bool {
	arguments := 0
	for i := 0; i < len(args); i++ {
		word := args[i]
		if !strings.HasPrefix(word, "-") {
			if !api && !readURLOnGitHub(word) {
				return false
			}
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
			if !api && (!readURLOnGitHub(args[i]) ||
				((word == "-R" || word == "--repo") && !readRepoOnGitHub(args[i]))) {
				return false
			}
		}
	}
	return !api || arguments == 1
}

// readURLOnGitHub admits plain arguments and URLs on GitHub's public hosts.
// Other URLs keep a call under the whole guard.
func readURLOnGitHub(word string) bool {
	if !strings.Contains(word, "://") {
		return true
	}
	u, err := url.Parse(word)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "github.com", "www.github.com", "api.github.com", "uploads.github.com":
		return true
	default:
		return false
	}
}

// readRepoOnGitHub admits unqualified repository selectors and selectors
// qualified by github.com or www.github.com. Other hosts need the whole guard.
func readRepoOnGitHub(value string) bool {
	if scheme, rest, ok := strings.Cut(value, "://"); ok &&
		(strings.EqualFold(scheme, "http") || strings.EqualFold(scheme, "https")) {
		value = rest
	}
	host, count := "", 0
	for part := range strings.SplitSeq(value, "/") {
		if part == "" {
			continue
		}
		if count == 0 {
			host = part
		}
		count++
	}
	return count < 3 || strings.EqualFold(host, "github.com") || strings.EqualFold(host, "www.github.com")
}

// apiRESTEndpoint requires a relative REST path: no whole URL (any `://`) and no segment
// `graphql`, `.`, or `..` once the path is cut at its query or fragment and percent-decoded.
// A server may resolve those segments to an endpoint this grammar cannot admit. `gh api graphql` is GitHub's
// GraphQL API, and `/graphql`, `GRAPHQL`, `%67raphql` and `graphql#x` are the same endpoint by
// other names. A REST path holding the word as a name (`repos/graphql/graphql-js`) is read the
// same way, which costs that call the guard's visibility read and nothing more, and so is a path
// whose escapes do not decode.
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
