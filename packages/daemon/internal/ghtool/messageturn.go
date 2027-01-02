package ghtool

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// A message turn is a turn a Legion role session takes because a message arrived, not because
// work was assigned. It may read GitHub, and only the claim's repository: these rules say which
// gh calls are such reads, from the call's arguments alone, before anything runs.

const messageTurnRefusal = "a message is not a work assignment, so this turn runs only GitHub reads of your claim's repository: "

// MessageTurnRefusal is why args, a gh tool call's arguments as a JSON array of strings, are no
// read a message turn may run, and "" when they are one. A read is a command the gh tool runs
// that writes nothing, holds no shell syntax, and names exactly one repository: claim, or, where
// claim is zero, any one repository (the driver asks before it knows the claim; the tool asks
// again with it before it opens a credential).
func MessageTurnRefusal(args string, claim ghrepo.Repository) string {
	argv, err := DecodeArgs(args, "gh")
	if err != nil {
		return err.Error()
	}
	if why := shellSyntax(argv); why != "" {
		return messageTurnRefusal + why
	}
	words := commandWords(argv)
	if why := refusal(argv, words, Usage{Repository: claim}.String()); why != "" {
		return why
	}
	spec, key := specOf(words)
	if key == "" || spec == nil {
		return messageTurnRefusal + fmt.Sprintf("`gh %s` is no read the gh tool knows", strings.Join(words, " "))
	}
	parsed, err := parseArgs(argv, spec, key)
	if err != nil {
		return messageTurnRefusal + err.Error()
	}
	if command, _, writing := writeCommand(argv); writing || !readsOnly(key, words) {
		if command == "" {
			command = key
		}
		return messageTurnRefusal + fmt.Sprintf("`gh %s` writes", command)
	}
	if _, why := withFooter(slices.Clone(argv), words, ""); why != "" {
		return messageTurnRefusal + why
	}
	repo, why := namedRepository(parsed, key)
	switch {
	case why != "":
		return messageTurnRefusal + why
	case !claim.IsZero() && !strings.EqualFold(repo, claim.String()):
		return messageTurnRefusal + fmt.Sprintf("it names %s, and your claim's repository is %s", repo, claim)
	}
	return ""
}

// readsOnly is whether the command key names is a read: gh api with a GET or HEAD request,
// a command of reads, or a gh search.
func readsOnly(key string, words []string) bool {
	if key == "api" {
		return true
	}
	return reads[key] || words[0] == "search"
}

// templateOptions hold a jq filter or a Go template, whose own syntax uses | and ;.
var templateOptions = []string{"--jq", "-q", "--template", "-t"}

// shellSyntax is why argv holds text a shell would read as more than one word or command, and ""
// when it holds none. gh runs with no shell, so such text would reach gh as text; a message turn
// refuses it all the same, so text from a message that reads as a command runs nowhere.
func shellSyntax(argv []string) string {
	for i, arg := range argv {
		if strings.ContainsAny(arg, "\x00\n\r`") || strings.Contains(arg, "$(") || strings.Contains(arg, "${") {
			return fmt.Sprintf("%q holds shell syntax (a NUL, a line break, a backquote, $( or ${)", arg)
		}
		if templateValue(argv, i) {
			continue
		}
		for _, operator := range []string{";", "&&", "||", "|"} {
			if strings.Contains(arg, operator) {
				return fmt.Sprintf("%q holds the shell operator %q, which only a --jq or --template value may hold", arg, operator)
			}
		}
	}
	return ""
}

func templateValue(argv []string, i int) bool {
	arg := argv[i]
	if i > 0 && slices.Contains(templateOptions, argv[i-1]) {
		return true
	}
	return strings.HasPrefix(arg, "--jq=") || strings.HasPrefix(arg, "--template=") ||
		len(arg) > 2 && (strings.HasPrefix(arg, "-q") || strings.HasPrefix(arg, "-t")) && arg[1] != '-'
}

var githubRepositoryURL = regexp.MustCompile(`(?i)^(?:https?://)?(?:www\.)?github\.com/([^/?#]+/[^/?#]+)`)

// searchScope finds a search qualifier that widens a search past its --repo.
var searchScope = regexp.MustCompile(`(?i)(?:^|[\s(])-?(?:repo|org|user|owner):`)

// namedRepository is the one repository parsed names, and why there is not exactly one.
func namedRepository(parsed parsedArgs, key string) (string, string) {
	var named []string
	add := func(what, value string) string {
		repo, err := repositoryOf(what, value)
		if err != nil {
			return err.Error()
		}
		if !slices.ContainsFunc(named, func(seen string) bool { return strings.EqualFold(seen, repo) }) {
			named = append(named, repo)
		}
		return ""
	}
	for _, o := range parsed.given("repo") {
		if why := add("its -R", o.value); why != "" {
			return "", why
		}
	}
	if len(parsed.given("owner")) > 0 {
		return "", "--owner searches every repository of an owner; name the repository with -R <owner>/<repo>"
	}
	for _, o := range parsed.given("search") {
		if searchScope.MatchString(o.value) {
			return "", fmt.Sprintf("%q names a repository, owner or organization in the search's text; the search runs in its -R repository alone", o.value)
		}
	}
	start := 2
	switch {
	case key == "api":
		if len(parsed.positionals) < 2 {
			return "", "it names no endpoint"
		}
		m := apiRepository.FindStringSubmatch(apiPath(parsed.positionals[1]))
		if m == nil {
			return "", fmt.Sprintf("its endpoint %q is no repos/<owner>/<repo>/… endpoint", parsed.positionals[1])
		}
		if why := add("its endpoint's repository", m[1]); why != "" {
			return "", why
		}
	case key == "repo view" && len(parsed.positionals) > 2:
		if why := add("its repository", parsed.positionals[2]); why != "" {
			return "", why
		}
		start = 3
	}
	if key != "api" {
		for _, positional := range parsed.positionals[min(start, len(parsed.positionals)):] {
			if strings.HasPrefix(key, "search ") && searchScope.MatchString(positional) {
				return "", fmt.Sprintf("%q names a repository, owner or organization in the search's text; name the repository with -R <owner>/<repo>", positional)
			}
			if m := githubRepositoryURL.FindStringSubmatch(positional); m != nil {
				if why := add("its URL's repository", m[1]); why != "" {
					return "", why
				}
			}
		}
	}
	switch len(named) {
	case 0:
		return "", "it names no repository; name your claim's repository with -R <owner>/<repo>"
	case 1:
		return named[0], ""
	}
	return "", fmt.Sprintf("it names more than one repository (%s)", strings.Join(named, ", "))
}

// repositoryOf reads value, an owner/repo or a github.com URL of one, as a repository.
func repositoryOf(what, value string) (string, error) {
	for _, prefix := range []string{"https://github.com/", "http://github.com/", "github.com/"} {
		if len(value) > len(prefix) && strings.EqualFold(value[:len(prefix)], prefix) {
			value = value[len(prefix):]
			break
		}
	}
	named, err := ghrepo.Parse(what, strings.TrimSuffix(value, "/"))
	if err != nil {
		return "", err
	}
	return named.String(), nil
}

// OpenMessageTurn opens the gh tool for a message turn: read-only, with the read credential the
// source gives for agent.Repository, and running only the calls MessageTurnRefusal passes for
// that repository.
func OpenMessageTurn(ctx context.Context, host Host, agent Agent, question string, source CredentialSource) (*Answer, error) {
	a, err := OpenScoped(ctx, host, agent, question, source, true)
	if err != nil {
		return nil, err
	}
	a.claimOnly = true
	return a, nil
}
