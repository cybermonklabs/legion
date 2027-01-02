package ghtool

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var allowedCommands = map[string]map[string]bool{
	"api":      nil,
	"pr":       nil,
	"run":      nil,
	"workflow": nil,
	"search":   nil,
	"repo":     {"view": true},
	"release":  {"view": true, "list": true, "ls": true},
	"issue":    {"view": true, "list": true, "ls": true, "comment": true},
	"label":    {"list": true, "ls": true},
	"cache":    {"list": true, "ls": true},
}

var deniedSubcommands = map[string]map[string]bool{
	"pr":  {"checkout": true, "co": true},
	"run": {"download": true, "watch": true},
}

const allowedList = "api, pr (not pr checkout, and no pr checks --watch), run (not run download or run watch), workflow, repo view, release view|list, search, issue view|list|comment, label list, cache list"

func watchRefusal(command []string) string {
	if slices.Equal(command, []string{"pr", "checks"}) {
		return "`gh pr checks --watch` reads the checks from GitHub again and again until they finish, which the gh tool never does; " +
			"read the checks once with `gh pr checks <n> -R <owner>/<repo>` and answer with what that read shows"
	}
	return "`gh run watch` reads the run from GitHub again and again until it ends, which the gh tool never does; " +
		"read the run once with `gh run view <run_id> -R <owner>/<repo>` and answer with what that read shows"
}

type Usage struct {
	Repository  ghrepo.Repository
	PullRequest int
}

func (u Usage) Checkout() string {
	var b strings.Builder
	b.WriteString("gh runs in an empty directory with no checkout of any repository, so every call names its repository: " +
		"-R <owner>/<repo>, a github.com URL, or, for gh api, a repos/<owner>/<repo>/… endpoint. ")
	fmt.Fprintf(&b, "Your issue's repository is %s", u.Repository)
	if u.PullRequest > 0 {
		fmt.Fprintf(&b, ", and its pull request is #%d", u.PullRequest)
	}
	b.WriteString(".")
	return b.String()
}

func (u Usage) Example() []string {
	if u.PullRequest > 0 {
		return []string{"pr", "view", strconv.Itoa(u.PullRequest), "-R", u.Repository.String(), "--json", "state,headRefOid,reviews"}
	}
	return []string{"pr", "list", "-R", u.Repository.String(), "--limit", "5"}
}

func (u Usage) String() string {
	input, _ := json.Marshal(struct {
		Args []string `json:"args"`
	}{u.Example()})
	return fmt.Sprintf("%s The gh tool takes only these commands: %s. For example: %s.", u.Checkout(), allowedList, input)
}

func commandWords(argv []string) []string {
	var words []string
	for i := 0; i < len(argv) && len(words) < 2; i++ {
		arg := argv[i]
		switch {
		case arg == "-R" || arg == "--repo":
			i++
		case strings.HasPrefix(arg, "--repo=") || (strings.HasPrefix(arg, "-R") && len(arg) > 2) ||
			arg == "--help" || strings.HasPrefix(arg, "--help=") || arg == "-h":
		case strings.HasPrefix(arg, "-"):
			if len(words) == 0 {
				return []string{arg}
			}
			return words
		default:
			words = append(words, arg)
		}
	}
	return words
}

func allowed(words []string, usage string) string {
	if len(words) == 0 {
		return "a call names no gh command. " + usage
	}
	subcommands, ok := allowedCommands[words[0]]
	refused := ""
	switch {
	case !ok:
		refused = words[0]
	case len(words) > 1 && deniedSubcommands[words[0]][words[1]]:
		if words[0] == "run" && words[1] == "watch" {
			return watchRefusal(words)
		}
		refused = words[1]
	case subcommands != nil && (len(words) < 2 || !subcommands[words[1]]):
		refused = strings.Join(words, " ")
	}
	if refused == "" {
		return ""
	}
	return fmt.Sprintf("`gh %s` is not one of the gh tool's commands (%q is refused). %s", strings.Join(words, " "), refused, usage)
}

func refusal(argv, words []string, usage string) string {
	if why := allowed(words, usage); why != "" {
		return why
	}
	if spec, key := specOf(words); spec != nil {
		parsed, err := parseArgs(argv, spec, key)
		_, write := writes[key]
		if err == nil {
			return optionRefusal(parsed, write)
		}
		if write {
			return ""
		}
	}
	for i, arg := range argv {
		switch {
		case arg == "--web" || strings.HasPrefix(arg, "--web=") || strings.ContainsRune(shortRun(arg), 'w'):
			return fmt.Sprintf("%q opens a web browser (-w, --web), which the gh tool never does; an option that is not --web is spelled by its long name", arg)
		case arg == "--body-file" || strings.HasPrefix(arg, "--body-file="):
			return fmt.Sprintf("%q reads the text from a file, to which the gh tool cannot add the agent's footer; pass the text itself with --body", arg)
		case (words[0] == "pr" || words[0] == "issue") && strings.ContainsRune(shortRun(arg), 'F'):
			return fmt.Sprintf("%q reads the text from a file (-F, --body-file), to which the gh tool cannot add the agent's footer; pass the text itself with --body (an option that is not -F is spelled by its long name)", arg)
		case arg == "--recover" || strings.HasPrefix(arg, "--recover="):
			return fmt.Sprintf("%q reads a file on the daemon's host; pass the title and body with --title and --body", arg)
		case words[0] == "workflow":
			if value, ok := typedField(argv, i); ok && fieldReadsFile(value) {
				return fmt.Sprintf("%q reads a field's value from a file or standard input; pass the value itself with -f", value)
			}
		}
	}
	return ""
}

func optionRefusal(parsed parsedArgs, write bool) string {
	for _, o := range parsed.options {
		switch o.name {
		case "web":
			return fmt.Sprintf("%q opens a web browser (-w, --web), which the gh tool never does", o.arg)
		case "body-file":
			return fmt.Sprintf("%q reads the text from a file (-F, --body-file), to which the gh tool cannot add the agent's footer; pass the text itself with --body", o.arg)
		case "recover":
			return fmt.Sprintf("%q reads a file on the daemon's host; pass the title and body with --title and --body", o.arg)
		case "field":
			if !write && fieldReadsFile(o.value) {
				return fmt.Sprintf("%q reads a field's value from a file or standard input; pass the value itself with -f", o.value)
			}
		}
	}
	return ""
}

func shortRun(arg string) string {
	if len(arg) < 2 || arg[0] != '-' || arg[1] == '-' || arg[1] == 'R' {
		return ""
	}
	end := 1
	for end < len(arg) && (arg[end] >= 'a' && arg[end] <= 'z' || arg[end] >= 'A' && arg[end] <= 'Z') {
		end++
	}
	return arg[1:end]
}

func typedField(argv []string, i int) (string, bool) {
	arg := argv[i]
	switch {
	case (arg == "-F" || arg == "--field") && i+1 < len(argv):
		return argv[i+1], true
	case strings.HasPrefix(arg, "--field="):
		return strings.TrimPrefix(arg, "--field="), true
	case strings.HasPrefix(arg, "-F") && len(arg) > 2:
		return strings.TrimPrefix(strings.TrimPrefix(arg, "-F"), "="), true
	}
	return "", false
}

func fieldReadsFile(field string) bool {
	_, value, _ := strings.Cut(field, "=")
	return strings.HasPrefix(value, "@")
}

func canonicalRefusal(words, command []string, usage string) string {
	if command == nil {
		return ""
	}
	if why := allowed(command[:min(2, len(command))], usage); why != "" {
		return why
	}
	if spoken, read := writeOf(words), writeOf(command); spoken != read {
		return fmt.Sprintf("`gh %s` runs `gh %s`; call it by that name", strings.Join(words, " "), strings.Join(command, " "))
	}
	return ""
}

func footer(agent Agent, question string, seq int, head string) string {
	var answer string
	if question != "" {
		answer = question + "." + strconv.Itoa(seq)
	}
	encoded, err := json.Marshal(struct {
		Session string `json:"session"`
		Phase   string `json:"phase"`
		Head    string `json:"head,omitempty"`
		Answer  string `json:"answer,omitempty"`
	}{agent.Session, agent.Phase, head, answer})
	if err != nil {
		panic(err)
	}
	return footerMarker + " " + string(encoded) + " -->"
}

const footerMarker = "<!-- legion:"

type flagSpec struct {
	short byte
	value bool
}

type commandSpec map[string]flagSpec

var (
	helpFlag    = flagSpec{short: 'h'}
	repoFlag    = flagSpec{short: 'R', value: true}
	commentSpec = commandSpec{
		"body": {'b', true}, "body-file": {'F', true}, "create-if-none": {}, "delete-last": {}, "edit-last": {},
		"editor": {short: 'e'}, "web": {short: 'w'}, "yes": {}, "repo": repoFlag, "help": helpFlag,
	}
	reviewSpec = commandSpec{
		"approve": {short: 'a'}, "body": {'b', true}, "body-file": {'F', true}, "comment": {short: 'c'},
		"request-changes": {short: 'r'}, "repo": repoFlag, "help": helpFlag,
	}
	closeSpec  = commandSpec{"comment": {'c', true}, "delete-branch": {short: 'd'}, "repo": repoFlag, "help": helpFlag}
	reopenSpec = commandSpec{"comment": {'c', true}, "repo": repoFlag, "help": helpFlag}
	apiSpec    = commandSpec{
		"allow-escape-sequences": {}, "cache": {value: true}, "field": {'F', true}, "header": {'H', true},
		"hostname": {value: true}, "include": {short: 'i'}, "input": {value: true}, "jq": {'q', true},
		"method": {'X', true}, "paginate": {}, "preview": {'p', true}, "raw-field": {'f', true}, "silent": {},
		"slurp": {}, "template": {'t', true}, "verbose": {}, "help": helpFlag,
	}
)

var writes = map[string]commandSpec{
	"pr comment":    commentSpec,
	"issue comment": commentSpec,
	"pr review":     reviewSpec,
	"pr close":      closeSpec,
	"pr reopen":     reopenSpec,
	"api":           apiSpec,
}

var optionSpecs = map[string]commandSpec{
	"pr checks": {
		"fail-fast": {}, "interval": {'i', true}, "jq": {'q', true}, "json": {value: true}, "required": {},
		"template": {'t', true}, "watch": {}, "web": {short: 'w'}, "repo": repoFlag, "help": helpFlag,
	},
	"pr close":   closeSpec,
	"pr comment": commentSpec,
	"pr create": {
		"assignee": {'a', true}, "base": {'B', true}, "body": {'b', true}, "body-file": {'F', true},
		"draft": {short: 'd'}, "dry-run": {}, "editor": {short: 'e'}, "fill": {short: 'f'}, "fill-first": {},
		"fill-verbose": {}, "head": {'H', true}, "label": {'l', true}, "milestone": {'m', true},
		"no-maintainer-edit": {}, "project": {'p', true}, "recover": {value: true}, "reviewer": {'r', true},
		"template": {'T', true}, "title": {'t', true}, "web": {short: 'w'}, "repo": repoFlag, "help": helpFlag,
	},
	"pr diff": {
		"allow-escape-sequences": {}, "color": {value: true}, "exclude": {'e', true}, "name-only": {}, "patch": {},
		"web": {short: 'w'}, "repo": repoFlag, "help": helpFlag,
	},
	"pr edit": {
		"add-assignee": {value: true}, "add-label": {value: true}, "add-project": {value: true},
		"add-reviewer": {value: true}, "base": {'B', true}, "body": {'b', true}, "body-file": {'F', true},
		"milestone": {'m', true}, "remove-assignee": {value: true}, "remove-label": {value: true},
		"remove-milestone": {}, "remove-project": {value: true}, "remove-reviewer": {value: true},
		"title": {'t', true}, "repo": repoFlag, "help": helpFlag,
	},
	"pr list": {
		"app": {value: true}, "assignee": {'a', true}, "author": {'A', true}, "base": {'B', true},
		"draft": {short: 'd'}, "head": {'H', true}, "jq": {'q', true}, "json": {value: true}, "label": {'l', true},
		"limit": {'L', true}, "search": {'S', true}, "state": {'s', true}, "template": {'t', true},
		"web": {short: 'w'}, "repo": repoFlag, "help": helpFlag,
	},
	"pr lock": {"reason": {'r', true}, "repo": repoFlag, "help": helpFlag},
	"pr merge": {
		"admin": {}, "author-email": {'A', true}, "auto": {}, "body": {'b', true}, "body-file": {'F', true},
		"delete-branch": {short: 'd'}, "disable-auto": {}, "match-head-commit": {value: true}, "merge": {short: 'm'},
		"rebase": {short: 'r'}, "squash": {short: 's'}, "subject": {'t', true}, "repo": repoFlag, "help": helpFlag,
	},
	"pr ready":  {"undo": {}, "repo": repoFlag, "help": helpFlag},
	"pr reopen": reopenSpec,
	"pr revert": {
		"body": {'b', true}, "body-file": {'F', true}, "draft": {short: 'd'}, "title": {'t', true}, "repo": repoFlag,
		"help": helpFlag,
	},
	"pr review": reviewSpec,
	"pr status": {
		"conflict-status": {short: 'c'}, "jq": {'q', true}, "json": {value: true}, "template": {'t', true},
		"repo": repoFlag, "help": helpFlag,
	},
	"pr unlock":        {"repo": repoFlag, "help": helpFlag},
	"pr update-branch": {"rebase": {}, "repo": repoFlag, "help": helpFlag},
	"pr view": {
		"comments": {short: 'c'}, "jq": {'q', true}, "json": {value: true}, "template": {'t', true},
		"web": {short: 'w'}, "repo": repoFlag, "help": helpFlag,
	},
	"run cancel": {"force": {}, "repo": repoFlag, "help": helpFlag},
	"run delete": {"repo": repoFlag, "help": helpFlag},
	"run list": {
		"all": {short: 'a'}, "branch": {'b', true}, "commit": {'c', true}, "created": {value: true},
		"event": {'e', true}, "jq": {'q', true}, "json": {value: true}, "limit": {'L', true}, "status": {'s', true},
		"template": {'t', true}, "user": {'u', true}, "workflow": {'w', true}, "repo": repoFlag, "help": helpFlag,
	},
	"run rerun": {"debug": {short: 'd'}, "failed": {}, "job": {'j', true}, "repo": repoFlag, "help": helpFlag},
	"run view": {
		"attempt": {'a', true}, "exit-status": {}, "job": {'j', true}, "jq": {'q', true}, "json": {value: true},
		"log": {}, "log-failed": {}, "template": {'t', true}, "verbose": {short: 'v'}, "web": {short: 'w'},
		"repo": repoFlag, "help": helpFlag,
	},
	"workflow disable": {"repo": repoFlag, "help": helpFlag},
	"workflow enable":  {"repo": repoFlag, "help": helpFlag},
	"workflow list": {
		"all": {short: 'a'}, "jq": {'q', true}, "json": {value: true}, "limit": {'L', true}, "template": {'t', true},
		"repo": repoFlag, "help": helpFlag,
	},
	"workflow run": {
		"field": {'F', true}, "json": {}, "raw-field": {'f', true}, "ref": {'r', true}, "repo": repoFlag,
		"help": helpFlag,
	},
	"workflow view": {
		"ref": {'r', true}, "web": {short: 'w'}, "yaml": {short: 'y'}, "repo": repoFlag, "help": helpFlag,
	},
	"search code": {
		"extension": {value: true}, "filename": {value: true}, "jq": {'q', true}, "json": {value: true},
		"language": {value: true}, "limit": {'L', true}, "match": {value: true}, "owner": {value: true},
		"repo": {'R', true}, "size": {value: true}, "template": {'t', true}, "web": {short: 'w'}, "help": helpFlag,
	},
	"search commits": {
		"author": {value: true}, "author-date": {value: true}, "author-email": {value: true},
		"author-name": {value: true}, "committer": {value: true}, "committer-date": {value: true},
		"committer-email": {value: true}, "committer-name": {value: true}, "hash": {value: true}, "jq": {'q', true},
		"json": {value: true}, "limit": {'L', true}, "merge": {}, "order": {value: true}, "owner": {value: true},
		"parent": {value: true}, "repo": {'R', true}, "sort": {value: true}, "template": {'t', true},
		"tree": {value: true}, "visibility": {value: true}, "web": {short: 'w'}, "help": helpFlag,
	},
	"search issues": {
		"app": {value: true}, "archived": {}, "assignee": {value: true}, "author": {value: true},
		"closed": {value: true}, "commenter": {value: true}, "comments": {value: true}, "created": {value: true},
		"include-prs": {}, "interactions": {value: true}, "involves": {value: true}, "jq": {'q', true},
		"json": {value: true}, "label": {value: true}, "language": {value: true}, "limit": {'L', true}, "locked": {},
		"match": {value: true}, "mentions": {value: true}, "milestone": {value: true}, "no-assignee": {},
		"no-label": {}, "no-milestone": {}, "no-project": {}, "order": {value: true}, "owner": {value: true},
		"project": {value: true}, "reactions": {value: true}, "repo": {'R', true}, "search-type": {value: true},
		"sort": {value: true}, "state": {value: true}, "team-mentions": {value: true}, "template": {'t', true},
		"updated": {value: true}, "visibility": {value: true}, "web": {short: 'w'}, "help": helpFlag,
	},
	"search prs": {
		"app": {value: true}, "archived": {}, "assignee": {value: true}, "author": {value: true}, "base": {'B', true},
		"checks": {value: true}, "closed": {value: true}, "commenter": {value: true}, "comments": {value: true},
		"created": {value: true}, "draft": {}, "head": {'H', true}, "interactions": {value: true},
		"involves": {value: true}, "jq": {'q', true}, "json": {value: true}, "label": {value: true},
		"language": {value: true}, "limit": {'L', true}, "locked": {}, "match": {value: true},
		"mentions": {value: true}, "merged": {}, "merged-at": {value: true}, "milestone": {value: true},
		"no-assignee": {}, "no-label": {}, "no-milestone": {}, "no-project": {}, "order": {value: true},
		"owner": {value: true}, "project": {value: true}, "reactions": {value: true}, "repo": {'R', true},
		"review": {value: true}, "review-requested": {value: true}, "reviewed-by": {value: true},
		"sort": {value: true}, "state": {value: true}, "team-mentions": {value: true}, "template": {'t', true},
		"updated": {value: true}, "visibility": {value: true}, "web": {short: 'w'}, "help": helpFlag,
	},
	"search repos": {
		"archived": {}, "created": {value: true}, "followers": {value: true}, "forks": {value: true},
		"good-first-issues": {value: true}, "help-wanted-issues": {value: true}, "include-forks": {value: true},
		"jq": {'q', true}, "json": {value: true}, "language": {value: true}, "license": {value: true},
		"limit": {'L', true}, "match": {value: true}, "number-topics": {value: true}, "order": {value: true},
		"owner": {value: true}, "size": {value: true}, "sort": {value: true}, "stars": {value: true},
		"template": {'t', true}, "topic": {value: true}, "updated": {value: true}, "visibility": {value: true},
		"web": {short: 'w'}, "repo": repoFlag, "help": helpFlag,
	},
	"repo view": {
		"branch": {'b', true}, "jq": {'q', true}, "json": {value: true}, "template": {'t', true}, "web": {short: 'w'},
		"repo": repoFlag, "help": helpFlag,
	},
	"release list": {
		"exclude-drafts": {}, "exclude-pre-releases": {}, "jq": {'q', true}, "json": {value: true},
		"limit": {'L', true}, "order": {'O', true}, "template": {'t', true}, "repo": repoFlag, "help": helpFlag,
	},
	"release view": {
		"jq": {'q', true}, "json": {value: true}, "template": {'t', true}, "web": {short: 'w'}, "repo": repoFlag,
		"help": helpFlag,
	},
	"issue comment": commentSpec,
	"issue list": {
		"app": {value: true}, "assignee": {'a', true}, "author": {'A', true}, "jq": {'q', true},
		"json": {value: true}, "label": {'l', true}, "limit": {'L', true}, "mention": {value: true},
		"milestone": {'m', true}, "search": {'S', true}, "state": {'s', true}, "template": {'t', true},
		"type": {value: true}, "web": {short: 'w'}, "repo": repoFlag, "help": helpFlag,
	},
	"issue view": {
		"comments": {short: 'c'}, "jq": {'q', true}, "json": {value: true}, "template": {'t', true},
		"web": {short: 'w'}, "repo": repoFlag, "help": helpFlag,
	},
	"label list": {
		"jq": {'q', true}, "json": {value: true}, "limit": {'L', true}, "order": {value: true}, "search": {'S', true},
		"sort": {value: true}, "template": {'t', true}, "web": {short: 'w'}, "repo": repoFlag, "help": helpFlag,
	},
	"cache list": {
		"jq": {'q', true}, "json": {value: true}, "key": {'k', true}, "limit": {'L', true}, "order": {'O', true},
		"ref": {'r', true}, "sort": {'S', true}, "template": {'t', true}, "repo": repoFlag, "help": helpFlag,
	},
}

var ghAliases = map[string]string{
	"pr new":      "pr create",
	"pr ls":       "pr list",
	"run ls":      "run list",
	"workflow ls": "workflow list",
	"release ls":  "release list",
	"issue ls":    "issue list",
	"label ls":    "label list",
	"cache ls":    "cache list",
}

func specOf(words []string) (commandSpec, string) {
	if len(words) == 0 {
		return nil, ""
	}
	if key := writeOf(words); key == "api" {
		return apiSpec, key
	}
	if len(words) < 2 {
		return nil, ""
	}
	key := words[0] + " " + words[1]
	if canonical, ok := ghAliases[key]; ok {
		key = canonical
	}
	return optionSpecs[key], key
}

func writeOf(words []string) string {
	if len(words) > 0 && words[0] == "api" {
		return "api"
	}
	if len(words) > 1 {
		if _, ok := writes[words[0]+" "+words[1]]; ok {
			return words[0] + " " + words[1]
		}
	}
	return ""
}

var reads = map[string]bool{
	"pr checks": true, "pr diff": true, "pr list": true, "pr status": true, "pr view": true,
	"run list": true, "run view": true, "workflow list": true, "workflow view": true,
	"repo view": true, "release list": true, "release view": true, "issue list": true, "issue view": true,
	"label list": true, "cache list": true,
}

func Writes(calls []store.AnswerToolCall) []record.AgentQuestionWrite {
	var written []record.AgentQuestionWrite
	for _, call := range calls {
		if call.Tool != store.ToolGH || call.Owner == "" {
			continue
		}
		if command, repository, ok := writeCommand(call.Args); ok {
			written = append(written, record.AgentQuestionWrite{Seq: call.Seq, Command: command, Repository: repository, Exit: call.Exit})
		}
	}
	return written
}

func CallWrites(args string) bool {
	argv, err := DecodeArgs(args, "gh")
	if err != nil {
		return false
	}
	_, _, writes := writeCommand(argv)
	return writes
}

func writeCommand(argv []string) (string, string, bool) {
	words := commandWords(argv)
	spec, key := specOf(words)
	if key == "" {
		return "", "", false
	}
	parsed, err := parseArgs(argv, spec, key)
	read := err == nil
	if read && parsed.set("help") {
		return "", "", false
	}
	if key == "api" {
		if !read || len(parsed.positionals) < 2 {
			return "api", "", true
		}
		endpoint, method := apiPath(parsed.positionals[1]), apiMethod(parsed)
		if method == "GET" || method == "HEAD" || method == "POST" && endpoint == "graphql" && apiGraphQLQuery(parsed) {
			return "", "", false
		}
		repository := ""
		if m := apiRepository.FindStringSubmatch(endpoint); m != nil {
			if named, err := ghrepo.Parse("its endpoint's repository", m[1]); err == nil {
				repository = named.String()
			}
		}
		return "api " + method + " " + endpoint, repository, true
	}
	if reads[key] || words[0] == "search" {
		return "", "", false
	}
	repository := ""
	if read {
		repository, _, _, _ = namedTarget(parsed)
	}
	return key, repository, true
}

var apiRepository = regexp.MustCompile(`^repos/([^/]+/[^/]+)(?:/|$)`)

type occurrence struct {
	name  string
	arg   string
	value string
	index int
}

type parsedArgs struct {
	options     []occurrence
	positionals []string
	end         int
}

func (p parsedArgs) given(name string) []occurrence {
	var given []occurrence
	for _, o := range p.options {
		if o.name == name {
			given = append(given, o)
		}
	}
	return given
}

func (p parsedArgs) set(name string) bool {
	given := p.given(name)
	if len(given) == 0 {
		return false
	}
	on, err := strconv.ParseBool(given[len(given)-1].value)
	return err == nil && on
}

func parseArgs(argv []string, spec commandSpec, command string) (parsedArgs, error) {
	shorts := map[byte]string{}
	for name, flag := range spec {
		if flag.short != 0 {
			shorts[flag.short] = name
		}
	}
	unknown := func(arg string) error {
		return fmt.Errorf("%q is no option of `gh %s` the gh tool reads; it reads the command's options to add the agent's footer to what it posts", arg, command)
	}
	parsed := parsedArgs{end: len(argv)}
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch {
		case arg == "--":
			parsed.positionals = append(parsed.positionals, argv[i+1:]...)
			parsed.end = i
			return parsed, nil
		case strings.HasPrefix(arg, "--"):
			name, value, hasValue := strings.Cut(arg[2:], "=")
			flag, ok := spec[name]
			if !ok {
				return parsedArgs{}, unknown(arg)
			}
			switch {
			case !flag.value:
				if !hasValue {
					value = "true"
				}
				parsed.options = append(parsed.options, occurrence{name: name, arg: arg, value: value, index: -1})
			case hasValue:
				parsed.options = append(parsed.options, occurrence{name: name, arg: arg, value: value, index: i})
			case i+1 < len(argv):
				i++
				parsed.options = append(parsed.options, occurrence{name: name, arg: arg, value: argv[i], index: i})
			default:
				return parsedArgs{}, fmt.Errorf("%q has no value", arg)
			}
		case strings.HasPrefix(arg, "-") && arg != "-":
			for rest := arg[1:]; rest != ""; {
				name, ok := shorts[rest[0]]
				if !ok {
					return parsedArgs{}, unknown(arg)
				}
				rest = rest[1:]
				switch {
				case !spec[name].value:
					parsed.options = append(parsed.options, occurrence{name: name, arg: arg, value: "true", index: -1})
				case len(rest) > 1 && rest[0] == '=':
					parsed.options = append(parsed.options, occurrence{name: name, arg: arg, value: rest[1:], index: i})
					rest = ""
				case rest != "":
					parsed.options = append(parsed.options, occurrence{name: name, arg: arg, value: rest, index: i})
					rest = ""
				case i+1 < len(argv):
					i++
					parsed.options = append(parsed.options, occurrence{name: name, arg: arg, value: argv[i], index: i})
				default:
					return parsedArgs{}, fmt.Errorf("%q has no value", arg)
				}
			}
		default:
			parsed.positionals = append(parsed.positionals, arg)
		}
	}
	return parsed, nil
}

func withFooter(argv, words []string, foot string) ([]string, string) {
	key := writeOf(words)
	spec, ok := writes[key]
	if !ok {
		return argv, ""
	}
	parsed, err := parseArgs(argv, spec, key)
	if err != nil {
		return nil, err.Error()
	}
	run := slices.Clone(argv)
	appendTo := func(name string) bool {
		given := parsed.given(name)
		for _, o := range given {
			run[o.index] += "\n\n" + foot
		}
		return len(given) > 0
	}
	switch key {
	case "pr comment", "issue comment", "pr review":
		if parsed.set("editor") {
			return nil, "--editor opens an editor, which the gh tool has none of; pass the text itself with --body"
		}
		if !appendTo("body") && key == "pr review" && (parsed.set("approve") || parsed.set("request-changes") || parsed.set("comment")) {
			run = slices.Insert(run, parsed.end, "--body", foot)
		}
	case "pr close", "pr reopen":
		appendTo("comment")
	case "api":
		return apiWithFooter(run, parsed, foot)
	}
	return run, ""
}

type pullRequest struct {
	repo, number string
}

const reviewNamesNoPullRequest = "the gh tool reads the head of the pull request a review is on before it submits the review, and this one names no pull request it can read: "

func reviewOf(argv, words []string, head string) (pullRequest, bool, string) {
	key := writeOf(words)
	if key != "pr review" && key != "api" {
		return pullRequest{}, false, ""
	}
	parsed, err := parseArgs(argv, writes[key], key)
	if err != nil || parsed.set("help") {
		return pullRequest{}, false, ""
	}
	var endpoint []string
	if key == "api" {
		if len(parsed.positionals) > 1 {
			switch path := apiPath(parsed.positionals[1]); apiMethod(parsed) {
			case "POST":
				endpoint = apiReviewCreate.FindStringSubmatch(path)
			case "PUT":
				endpoint = apiReviewBody.FindStringSubmatch(path)
			}
		}
		if endpoint == nil {
			return pullRequest{}, false, ""
		}
	}
	if head == "" {
		return pullRequest{}, true, "your record names no head your round read (your role's phases row records no commit it completed against), " +
			"so a review from here would decide nothing and is not submitted. The round waits for the reviewer itself; answer with that."
	}
	if key == "pr review" {
		repo, number, selector, err := namedTarget(parsed)
		switch {
		case err != nil:
			return pullRequest{}, true, reviewNamesNoPullRequest + err.Error()
		case number == "" && selector == "":
			return pullRequest{}, true, reviewNamesNoPullRequest + "it names no pull request, and the answer's empty working directory has no branch gh could find one by; name it by its number with -R <owner>/<repo>, or by its URL"
		case number == "":
			return pullRequest{}, true, reviewNamesNoPullRequest + fmt.Sprintf("its selector %q is no pull request number, #number or URL; name it by its number with -R <owner>/<repo>, or by its URL", selector)
		}
		return pullRequest{repo: repo, number: number}, true, ""
	}
	repo, err := ghrepo.Parse("its endpoint's repository", endpoint[1])
	if err != nil {
		return pullRequest{}, true, reviewNamesNoPullRequest + err.Error()
	}
	if number := endpoint[2]; strings.Trim(number, "0123456789") != "" {
		return pullRequest{}, true, reviewNamesNoPullRequest + fmt.Sprintf("its endpoint's pull request %q is no number", number)
	}
	for _, field := range append(parsed.given("raw-field"), parsed.given("field")...) {
		if name, value, _ := strings.Cut(field.value, "="); name == "commit_id" && value != head {
			return pullRequest{}, true, fmt.Sprintf("the review's commit_id %q is not %s, the head your recorded round read: a review from here is of that head alone, so give it as commit_id or give none", value, head)
		}
	}
	return pullRequest{repo: repo.String(), number: endpoint[2]}, true, ""
}

var apiReviewCreate = regexp.MustCompile(`^repos/([^/]+/[^/]+)/pulls/([^/]+)/reviews(?:/[^/]+/events)?$`)

var apiReviewBody = regexp.MustCompile(`^repos/([^/]+/[^/]+)/pulls/([^/]+)/reviews/[^/]+$`)

var graphQLMutation = regexp.MustCompile(`\bmutation\b`)

func apiMethod(parsed parsedArgs) string {
	method := "GET"
	if len(parsed.given("field"))+len(parsed.given("raw-field")) > 0 {
		method = "POST"
	}
	if given := parsed.given("method"); len(given) > 0 {
		method = strings.ToUpper(given[len(given)-1].value)
	}
	return method
}

func apiGraphQLQuery(parsed parsedArgs) bool {
	queries := 0
	for _, opt := range parsed.options {
		if opt.name != "field" && opt.name != "raw-field" {
			continue
		}
		if name, query, _ := strings.Cut(opt.value, "="); name == "query" {
			if strings.TrimSpace(query) == "" || graphQLMutation.MatchString(query) {
				return false
			}
			queries++
		}
	}
	return queries == 1
}

func apiWithFooter(run []string, parsed parsedArgs, foot string) ([]string, string) {
	if len(parsed.given("hostname")) > 0 {
		return nil, "--hostname sends the request to another host than github.com, which the gh tool never reaches"
	}
	if len(parsed.given("input")) > 0 {
		return nil, "--input reads the request's body from a file or standard input, to which the gh tool cannot add the agent's footer; pass each field with -f"
	}
	for _, header := range parsed.given("header") {
		name, _, _ := strings.Cut(header.value, ":")
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "authorization":
			return nil, "the gh tool sets its own Authorization header; remove the header option"
		case "x-http-method-override", "x-http-method", "x-method-override":
			return nil, "the gh tool takes the HTTP method only from --method; remove the method override header"
		}
	}
	fields := append(parsed.given("raw-field"), parsed.given("field")...)
	for _, field := range parsed.given("field") {
		if fieldReadsFile(field.value) {
			return nil, fmt.Sprintf("%q reads a field's value from a file or standard input; pass the value itself with -f", field.value)
		}
	}
	endpoint := ""
	if len(parsed.positionals) > 1 {
		endpoint = apiPath(parsed.positionals[1])
	}
	if strings.EqualFold(endpoint, "graphql") {
		for _, field := range fields {
			if name, value, _ := strings.Cut(field.value, "="); name == "query" && graphQLMutation.MatchString(value) {
				return nil, "a GraphQL mutation cannot carry the agent's footer; make the write through its REST endpoint (a comment: repos/<owner>/<repo>/issues/<number>/comments with -f body=<text>)"
			}
		}
	}
	method := apiMethod(parsed)
	if method == "GET" || method == "HEAD" {
		return run, ""
	}
	bodies := 0
	for _, field := range fields {
		if name, _, _ := strings.Cut(field.value, "="); name == "body" {
			run[field.index] += "\n\n" + foot
			bodies++
		}
	}
	if bodies == 0 && method == "POST" && apiReviewCreate.MatchString(endpoint) {
		run = slices.Insert(run, parsed.end, "-f", "body="+foot)
	}
	return run, ""
}

func apiPath(endpoint string) string {
	served := endpoint
	for _, host := range []string{"https://api.github.com/", "https://uploads.github.com/"} {
		if strings.HasPrefix(strings.ToLower(served), host) {
			served = served[len(host):]
			break
		}
	}
	served, _, _ = strings.Cut(served, "#")
	served, _, _ = strings.Cut(served, "?")
	if decoded, err := url.PathUnescape(served); err == nil {
		served = decoded
	}
	served = strings.Trim(path.Clean("/"+served), "/")
	if strings.EqualFold(served, "graphql") {
		return "graphql"
	}
	return served
}

const stoppedApprovalSupported = "stopped answers submit reviews only with gh pr review <number> -R <owner>/<repo> --approve"

// stoppedApprovalArgs classifies the one review write the stopped-answer host can perform.
// Mutations of the REST review resource must not fall through to the generic GitHub CLI.
func stoppedApprovalArgs(argv, words []string) (parsedArgs, bool, error) {
	key := writeOf(words)
	if key != "pr review" && key != "api" {
		return parsedArgs{}, false, nil
	}
	parsed, err := parseArgs(argv, writes[key], key)
	if err != nil || parsed.set("help") {
		return parsedArgs{}, false, err
	}
	if key == "pr review" {
		if !parsed.set("approve") || parsed.set("request-changes") || parsed.set("comment") {
			return parsedArgs{}, false, errors.New(stoppedApprovalSupported)
		}
		return parsed, true, nil
	}
	if len(parsed.positionals) >= 2 {
		method := apiMethod(parsed)
		if method != "GET" && method != "HEAD" && apiReviewResource.MatchString(apiPath(parsed.positionals[1])) {
			return parsedArgs{}, false, errors.New(stoppedApprovalSupported)
		}
	}
	return parsedArgs{}, false, nil
}

func stoppedApprovalBody(parsed parsedArgs) string {
	bodies := parsed.given("body")
	if len(bodies) == 0 {
		return ""
	}
	return bodies[len(bodies)-1].value
}

var apiReviewResource = regexp.MustCompile(`(?i)^repos/[^/]+/[^/]+/pulls/[^/]+/reviews(?:/|$)`)
