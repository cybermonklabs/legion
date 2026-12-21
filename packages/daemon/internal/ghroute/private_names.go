package ghroute

import (
	"errors"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
)

func privateNamesWrite(command []string, parsed ghArgs, named []ghNamed) (bool, error) {
	if slices.Equal(command, []string{"api"}) {
		return privateNamesRESTWrite(parsed, named), nil
	}
	if len(command) != 2 {
		return false, nil
	}
	pr := command[0] == "pr"
	if !pr && command[0] != "issue" {
		return false, nil
	}
	switch command[1] {
	case "create", "edit", "comment":
	case "close", "reopen":
		if lastOption(parsed, "comment") == "" {
			return false, nil
		}
	case "merge":
		if !pr || (len(parsed.values["subject"]) == 0 && len(parsed.values["body"]) == 0 && lastOption(parsed, "body-file") == "") {
			return false, nil
		}
	case "review":
		if !pr {
			return false, nil
		}
	default:
		return false, nil
	}
	if !privateNamesTarget(pr, parsed, named) {
		return false, nil
	}
	// With prompts disabled, only PR autofill can submit a title or body that is
	// not in the parsed call. gh overrides generated text with explicit flags.
	if pr && command[1] == "create" && (parsed.booleans["fill"] || parsed.booleans["fill-first"] || parsed.booleans["fill-verbose"]) {
		if len(parsed.values["title"]) == 0 || (len(parsed.values["body"]) == 0 && lastOption(parsed, "body-file") == "") || parsed.booleans["web"] {
			return false, errors.New("pull request autofill can send text that the private-name check cannot read. Supply --title and --body or --body-file without opening the browser")
		}
	}
	return true, nil
}

func privateNamesTarget(pr bool, parsed ghArgs, named []ghNamed) bool {
	// A pull request or issue URL selects its own repository, even with -R.
	allURLs := len(parsed.positionals) != 0
	for _, arg := range parsed.positionals {
		u, err := url.Parse(arg)
		if err != nil || !isWebURL(arg) || (pr && !ghPullRequestPath.MatchString(u.Path)) {
			allURLs = false
			continue
		}
		if isPrivateNamesRepository(arg) {
			return true
		}
	}
	if allURLs {
		return false
	}
	if repo := lastOption(parsed, "repo"); repo != "" {
		return isPrivateNamesRepository(repo)
	}
	return slices.ContainsFunc(named, func(repo ghNamed) bool {
		return isLegionRepository(repo.owner, repo.name)
	})
}

func isPrivateNamesRepository(raw string) bool {
	owner, repo, err := repositoryTarget(raw, "", false)
	return err == nil && isLegionRepository(owner, repo)
}

func isLegionRepository(owner, repo string) bool {
	return ghconfig.RepositoryName(repo) == "legion" && (strings.EqualFold(owner, "cybermonklabs") || strings.EqualFold(owner, "sjawhar"))
}

// These REST routes create or update pull requests, issues, comments, or reviews.
var privateNamesRESTPaths = map[string]*regexp.Regexp{
	http.MethodPost:  regexp.MustCompile(`^(issues(/[0-9]+(/comments)?|/comments/[0-9]+)?|pulls(/[0-9]+(/(comments(/[0-9]+/replies)?|reviews(/[0-9]+/events)?))?|/comments/[0-9]+)?)$`),
	http.MethodPatch: regexp.MustCompile(`^(issues|pulls)/(comments/)?[0-9]+$`),
	http.MethodPut:   regexp.MustCompile(`^pulls/[0-9]+/(merge|reviews/[0-9]+)$`),
}

func privateNamesRESTWrite(parsed ghArgs, named []ghNamed) bool {
	if len(parsed.positionals) != 1 {
		return false
	}
	endpoint := privateNamesRESTMethod(parsed)
	if endpoint == nil {
		return false
	}
	u, err := url.Parse(parsed.positionals[0])
	if err != nil || (u.Host != "" && !strings.EqualFold(u.Host, "api.github.com")) {
		return false
	}
	match := func(pathText string) bool {
		parts := strings.SplitN(strings.TrimPrefix(path.Clean("/"+pathText), "/"), "/", 4)
		return len(parts) == 4 && strings.EqualFold(parts[0], "repos") &&
			isLegionRepository(parts[1], parts[2]) && endpoint.MatchString(strings.ToLower(parts[3]))
	}
	if match(u.Path) {
		return true
	}
	if !readsBaseRepository(u.Path) {
		return false
	}
	for _, base := range named {
		if base.name == "" {
			continue
		}
		resolved := ghPlaceholder.ReplaceAllStringFunc(u.Path, func(token string) string {
			switch token {
			case "{owner}", ":owner":
				return base.owner
			case "{repo}", ":repo":
				return base.name
			default:
				return token
			}
		})
		if match(resolved) {
			return true
		}
	}
	return false
}

func privateNamesRESTMethod(parsed ghArgs) *regexp.Regexp {
	method := lastOption(parsed, "method")
	if len(parsed.values["method"]) == 0 && (len(parsed.values["field"])+len(parsed.values["raw-field"]) != 0 || lastOption(parsed, "input") != "") {
		method = http.MethodPost
	}
	return privateNamesRESTPaths[strings.ToUpper(method)]
}

var ghBranchPlaceholder = regexp.MustCompile(`:branch\b|\{branch\}`)

func privateNamesBranchEndpoint(parsed ghArgs, readBranch func() (string, error)) (string, error) {
	if readBranch == nil || len(parsed.positionals) != 1 || privateNamesRESTMethod(parsed) == nil {
		return "", nil
	}
	endpoint := parsed.positionals[0]
	if !ghBranchPlaceholder.MatchString(endpoint) {
		return "", nil
	}
	branch, err := readBranch()
	if err != nil {
		return "", errors.New("cannot resolve the branch placeholder in the GitHub API endpoint. Name the branch or repository explicitly")
	}
	return ghBranchPlaceholder.ReplaceAllStringFunc(endpoint, func(string) string { return branch }), nil
}

func privateNamesGraphQLCandidate(command []string, parsed ghArgs, argv []string) bool {
	if !slices.Equal(command, []string{"api"}) || len(parsed.positionals) != 1 || graphQLQueryRead(argv) {
		return false
	}
	u, err := url.Parse(parsed.positionals[0])
	return err == nil && (u.Host == "" || strings.EqualFold(u.Host, "api.github.com")) &&
		strings.EqualFold(path.Clean("/"+u.Path), "/graphql")
}

func (p *ghArgs) recordContentOption(name, value string, index int, attached bool) {
	if attached && (name == "title" || name == "subject" || name == "body" || name == "comment") && value != "" {
		p.attachedText = append(p.attachedText, value)
	}
	if use, ok := sentFileOptions[name]; ok {
		if path, _ := sentFileValue(value, use); path != "" && path != "-" {
			p.files = append(p.files, FileArgument{Index: index, Path: path})
		}
	}
}

func lastOption(parsed ghArgs, name string) string {
	values := parsed.values[name]
	if len(values) == 0 {
		return ""
	}
	return values[len(values)-1]
}
