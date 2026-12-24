package ghroute

import (
	"net/url"
	"slices"
	"strings"
)

const (
	ReadsProvenCheckTag    = "leak-check-v73"
	ReadsProvenCheckSHA256 = "7cee711b4525c056cd6c636d0847f920416670634b04b2c0b097ba6dad536b14"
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
