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
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

func privateNamesWrite(cmd *ghCommand, parsed ghArgs, named []ghNamed) (protected bool, content leakguard.GhAPIContent, err error) {
	if cmd.isAPI() {
		protected, content := privateNamesRESTWrite(parsed, named)
		if !protected {
			return false, "", nil
		}
		for _, field := range parsed.values["field"] {
			_, text, _ := strings.Cut(field, "=")
			if !strings.HasPrefix(text, "@") && (readsBaseRepository(text) || ghBranchPlaceholder.MatchString(text)) {
				return false, "", errors.New("a typed field can expand text that the private-name check cannot read. Supply the complete text with --raw-field")
			}
		}
		return true, content, nil
	}
	command := cmd.path
	if len(command) != 2 {
		return false, "", nil
	}
	pr := command[0] == "pr"
	if !pr && command[0] != "issue" {
		return false, "", nil
	}
	switch command[1] {
	case "create", "edit", "comment":
	case "close", "reopen":
		if lastOption(parsed, "comment") == "" {
			return false, "", nil
		}
	case "merge":
		if !pr || (len(parsed.values["subject"]) == 0 && len(parsed.values["body"]) == 0 && lastOption(parsed, "body-file") == "") {
			return false, "", nil
		}
	case "review", "revert":
		if !pr {
			return false, "", nil
		}
	default:
		return false, "", nil
	}
	if !privateNamesTarget(pr, parsed, named) {
		return false, "", nil
	}
	explicitBody := len(parsed.values["body"]) != 0 || lastOption(parsed, "body-file") != ""
	if command[1] == "revert" && (lastOption(parsed, "title") == "" || !explicitBody) {
		return false, "", errors.New("a pull request revert can generate text that the private-name check cannot read. Supply --title and --body or --body-file")
	}
	// gh overrides autofill with explicit flags.
	if pr && command[1] == "create" && (parsed.booleans["fill"] || parsed.booleans["fill-first"] || parsed.booleans["fill-verbose"]) {
		if len(parsed.values["title"]) == 0 || !explicitBody || parsed.booleans["web"] {
			return false, "", errors.New("pull request autofill can send text that the private-name check cannot read. Supply --title and --body or --body-file without opening the browser")
		}
	}
	return true, "", nil
}

func privateNamesTarget(pr bool, parsed ghArgs, named []ghNamed) bool {
	// A pull request or issue URL selects its own repository, even with -R.
	allURLs := len(parsed.positionals) != 0
	for _, arg := range parsed.positionals {
		u, err := url.Parse(arg)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || (pr && !ghPullRequestPath.MatchString(u.Path)) {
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

// These REST routes write pull request or issue text, or write into the repository's history.
// GitHub also routes numeric parameters with a suffix or a sign, so each ID is a path segment,
// not a sequence of digits.
var privateNamesRESTPaths = map[string]*regexp.Regexp{
	http.MethodPost:   regexp.MustCompile(`^(issues(/[^/]+(/comments)?|/comments/[^/]+)?|pulls(/[^/]+(/(comments(/[^/]+/replies)?|reviews(/[^/]+/events)?))?|/comments/[^/]+)?|merges|git/(blobs|trees|commits|tags|refs))$`),
	http.MethodPatch:  regexp.MustCompile(`^(issues|pulls)/(comments/)?[^/]+$`),
	http.MethodPut:    regexp.MustCompile(`^(pulls/[^/]+/(merge|reviews/[^/]+)|contents/.+)$`),
	http.MethodDelete: regexp.MustCompile(`^contents/.+$`),
}

func privateNamesRESTWrite(parsed ghArgs, named []ghNamed) (protected bool, content leakguard.GhAPIContent) {
	if len(parsed.positionals) != 1 {
		return false, ""
	}
	method := privateNamesAPIMethod(parsed)
	endpoint := privateNamesRESTPaths[method]
	if endpoint == nil {
		return false, ""
	}
	match := func(rawEndpoint string) (bool, leakguard.GhAPIContent) {
		resource := privateNamesRESTResource(rawEndpoint)
		if !endpoint.MatchString(resource) {
			return false, ""
		}
		switch {
		case method == http.MethodPost && resource == "git/blobs":
			return true, leakguard.GhAPIBlob
		case method == http.MethodPut && strings.HasPrefix(resource, "contents/"):
			return true, leakguard.GhAPIContents
		default:
			return true, ""
		}
	}
	raw := parsed.positionals[0]
	if protected, content := match(raw); protected {
		return true, content
	}
	if !readsBaseRepository(raw) {
		return false, ""
	}
	for _, base := range named {
		if base.name == "" {
			continue
		}
		resolved := ghPlaceholder.ReplaceAllStringFunc(raw, func(token string) string {
			switch token {
			case "{owner}", ":owner":
				return base.owner
			case "{repo}", ":repo":
				return base.name
			default:
				return token
			}
		})
		if protected, content := match(resolved); protected {
			return true, content
		}
	}
	return false, ""
}

func privateNamesRESTResource(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil || (u.Host != "" && !strings.EqualFold(u.Host, "api.github.com")) {
		return ""
	}
	// An escaped slash belongs to its ID segment. Split before decoding, and
	// leave literal slashes and dot segments as the caller sent them.
	parts := strings.SplitN(strings.TrimPrefix(u.EscapedPath(), "/"), "/", 4)
	if len(parts) != 4 {
		return ""
	}
	prefix, _ := url.PathUnescape(parts[0])
	owner, _ := url.PathUnescape(parts[1])
	repo, _ := url.PathUnescape(parts[2])
	if !strings.EqualFold(prefix, "repos") || !isLegionRepository(owner, repo) {
		return ""
	}
	if !strings.Contains(parts[3], "%") {
		return strings.ToLower(parts[3])
	}
	var resource strings.Builder
	resource.Grow(len(parts[3]))
	var separator string
	for segment := range strings.SplitSeq(parts[3], "/") {
		resource.WriteString(separator)
		decoded, _ := url.PathUnescape(segment)
		if !strings.Contains(decoded, "/") {
			segment = decoded
		}
		resource.WriteString(segment)
		separator = "/"
	}
	return strings.ToLower(resource.String())
}

func privateNamesAPIMethod(parsed ghArgs) string {
	method := lastOption(parsed, "method")
	if len(parsed.values["method"]) == 0 && (len(parsed.values["field"])+len(parsed.values["raw-field"]) != 0 || lastOption(parsed, "input") != "") {
		method = http.MethodPost
	}
	return strings.ToUpper(method)
}

var ghBranchPlaceholder = regexp.MustCompile(`:branch\b|\{branch\}`)
var ghBranchBraces = strings.NewReplacer("{", "%7B", "}", "%7D")

func privateNamesBranchEndpoint(parsed ghArgs, readBranch func() (string, error)) (string, error) {
	if readBranch == nil || len(parsed.positionals) != 1 || privateNamesRESTPaths[privateNamesAPIMethod(parsed)] == nil {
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
	// The CLI must treat braces supplied by the branch as data, not replace them again.
	branch = ghBranchBraces.Replace(branch)
	return ghBranchPlaceholder.ReplaceAllStringFunc(endpoint, func(string) string { return branch }), nil
}

func privateNamesGraphQLCandidate(cmd *ghCommand, parsed ghArgs, graphQLRead bool) bool {
	if !cmd.isAPI() || len(parsed.positionals) != 1 ||
		privateNamesAPIMethod(parsed) != http.MethodPost || graphQLRead {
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
