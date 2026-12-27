package ghroute

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

type selectors struct {
	api        bool
	named      []ghNamed
	targeted   bool
	readsBase  bool
	readRemote bool
}

type ghNamed struct {
	owner, name, kind string
}

func (n ghNamed) shown() string {
	if n.name == "" {
		return n.kind + " naming " + n.owner
	}
	return n.kind + " naming " + n.owner + "/" + n.name
}

func (s *selectors) add(owner, name, kind string) {
	if !slices.ContainsFunc(s.named, func(named ghNamed) bool { return named.owner == owner && named.name == name }) {
		s.named = append(s.named, ghNamed{owner: owner, name: name, kind: kind})
	}
}

func (s *selectors) repository(value, kind string) error {
	owner, repo, err := repositoryTarget(value, kind, s.api)
	if err == nil {
		s.add(owner, ghconfig.RepositoryName(repo), kind)
	}
	return err
}

func (s *selectors) ownerAlone(owner, kind string) {
	s.add(owner, "", kind)
}

func (s *selectors) owner(value, kind string) error {
	owner, err := checkedOwner(value, kind, s.api)
	if err == nil {
		s.ownerAlone(owner, kind)
	}
	return err
}

func (s *selectors) pairOwner(value, kind string) error {
	owner, _, err := repositoryTarget(value, kind, s.api)
	if err == nil {
		s.ownerAlone(owner, kind)
	}
	return err
}

func (s *selectors) onlyOwner() string {
	if len(s.named) == 0 || slices.ContainsFunc(s.named, func(named ghNamed) bool { return named.owner != s.named[0].owner }) {
		return ""
	}
	return s.named[0].owner
}

func (s *selectors) onlyRepository() string {
	if len(s.named) != 1 {
		return ""
	}
	return s.named[0].name
}

func (s *selectors) dir(dirFor func(owner, name string) (string, error), fallback string) (string, error) {
	fallsBack := fallback != "" && !s.readRemote
	var refusal error
	var dirs []string
	routed := map[string][]string{}
	for _, named := range s.named {
		dir, err := dirFor(named.owner, named.name)
		if _, unserved := err.(*leakguard.OwnerNotServedError); !unserved {
			fallsBack = false
		}
		if err != nil && refusal == nil {
			refusal = err
		}
		switch {
		case refusal != nil && !fallsBack:
			return "", refusal
		case err != nil:
			continue
		}
		if _, seen := routed[dir]; !seen {
			dirs = append(dirs, dir)
		}
		routed[dir] = append(routed[dir], named.shown())
	}
	if refusal != nil {
		return fallback, nil
	}
	switch len(dirs) {
	case 0:
		return "", nil
	case 1:
		return dirs[0], nil
	}
	listed := make([]string, 0, len(dirs))
	for _, dir := range dirs {
		listed = append(listed, fmt.Sprintf("%s (%s)", filepath.Base(dir), strings.Join(routed[dir], ", ")))
	}
	slices.Sort(listed)
	return "", fmt.Errorf("the command routes to the gh directories of more than one owner, %s, so it sends no token; name one repository", strings.Join(listed, " and "))
}

var ghPullRequestPath = regexp.MustCompile(`^/[^/]+/[^/]+/pull/[0-9]+`)

func (s *selectors) fromCommand(cmd *ghCommand, parsed ghArgs) error {
	leaf, quirk := cmd.quoted(), quirkOf(cmd.path)
	s.targeted = len(parsed.values["repo"]) > 0 && cmd.readsGHRepo()
	if quirk.targetOption != "" && len(parsed.values[quirk.targetOption]) > 0 {
		s.targeted = true
	}
	if s.api {
		if err := s.fromAPI(parsed); err != nil {
			return err
		}
	} else {
		placed, ok := cmd.slotsFor(len(parsed.positionals))
		if !ok {
			return cannotPlace(ordinalArgument(len(cmd.slots)+1), "has no place in "+leaf+"'s usage", false)
		}
		var query []string
		for i, arg := range parsed.positionals {
			kind, unknown := placed[i].kind()
			if unknown != "" {
				return cannotPlace(ordinalArgument(i+1), fmt.Sprintf("fills <%s> of %s's usage, an argument this does not know", unknown, leaf), false)
			}
			switch kind {
			case "repository":
				if err := s.repository(arg, "a repository argument"); err != nil {
					return err
				}
				s.targeted = true
			case "new-repository":
				if strings.Contains(arg, "/") {
					if err := s.repository(arg, "a repository argument"); err != nil {
						return err
					}
					s.targeted = true
				}
			case "second-repository":
				if err := s.repository(arg, "a repository argument"); err != nil {
					return err
				}
			case "owner":
				if err := s.owner(arg, "an owner argument"); err != nil {
					return err
				}
				s.targeted = true
			case "url":
				if isWebURL(arg) {
					if err := s.repository(arg, "a URL argument"); err != nil {
						return err
					}
					if u, err := url.Parse(arg); !quirk.pullRequestFinder || (err == nil && ghPullRequestPath.MatchString(u.Path)) {
						s.targeted = true
					}
				}
			case "query":
				query = append(query, arg)
			}
		}
		if err := s.query(query); err != nil {
			return err
		}
	}
	return s.fromOptions(cmd, parsed)
}

func (s *selectors) fromOwnRepository(cmd *ghCommand, parsed ghArgs, env map[string]string, remotes func() ([]Remote, error)) error {
	if quirkOf(cmd.path).readsAllRemotes {
		return s.fromWorkingDirectory(remotes, cmd.honoursDefaultMarker(parsed))
	}
	reads := !s.targeted && cmd.readsOwnRepository(len(parsed.positionals))
	if s.api {
		reads = s.readsBase
	}
	if !reads && len(s.named) > 0 {
		return nil
	}
	if repo := env["GH_REPO"]; repo != "" && (cmd.readsGHRepo() || (s.api && s.readsBase)) {
		return s.repository(repo, "the GH_REPO value")
	}
	return s.fromWorkingDirectory(remotes, cmd.honoursDefaultMarker(parsed))
}

func (s *selectors) fromAPI(parsed ghArgs) error {
	if len(parsed.positionals) > 1 {
		return cannotPlace(ordinalArgument(2), "has no place in `gh api`'s usage", true)
	}
	search, graphql := false, false
	if len(parsed.positionals) == 1 {
		endpoint := parsed.positionals[0]
		s.readsBase = readsBaseRepository(endpoint)
		graphql = endpoint == "graphql"
		var err error
		if search, err = s.endpoint(endpoint); err != nil {
			return err
		}
	}
	for _, option := range []string{"field", "raw-field"} {
		for _, field := range parsed.values[option] {
			key, value, _ := strings.Cut(field, "=")
			if option == "field" && readsBaseRepository(value) {
				s.readsBase = true
			}
			switch {
			case graphql && (key == "owner" || key == "org" || key == "organization" || key == "login") && !ghPlaceholder.MatchString(value):
				if err := s.owner(value, "a GraphQL owner field"); err != nil {
					return err
				}
			case search && key == "q":
				if option == "field" && strings.HasPrefix(value, "@") {
					return cannotPlace(Shown(field, "the q field"), "reads the search query from a file", true)
				}
				if err := s.query(strings.Fields(value)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (s *selectors) fromOptions(cmd *ghCommand, parsed ghArgs) error {
	orgs := parsed.values["org"]
	for _, name := range slices.Sorted(maps.Keys(parsed.values)) {
		flag := cmd.flags[name]
		if s.api && (name == "field" || name == "raw-field") {
			continue
		}
		for _, value := range parsed.values[name] {
			switch flag.selects {
			case "unknown":
				return cannotPlace(strconv.Quote("--"+name), "is an option whose help names a repository, an owner, a team or a URL in a way this does not know", s.api)
			case "", "nothing":
				continue
			}
			for _, item := range strings.Split(value, ",") {
				kind := "a --" + name + " value"
				if name == "repo" {
					kind = "a -R value"
				}
				var err error
				switch flag.selects {
				case "host":
					if !isASCII(item) || strings.ToLower(item) != "github.com" {
						err = cannotPlace(kind, "names another host than github.com", s.api)
					}
				case "owner":
					err = s.owner(item, kind)
				case "org-repositories":
					switch {
					case strings.Contains(item, "/"):
						err = s.repository(item, kind)
					case len(orgs) == 0:
						err = cannotPlace(Shown(item, "a repository named by its name alone"), "is given to --"+name+", and no --org says whose", s.api)
					}
				case "repository":
					err = s.repository(item, kind)
				case "owner/name":
					err = s.pairOwner(item, kind)
				case "url":
					if isWebURL(item) {
						err = s.repository(item, kind)
					}
				}
				if err != nil {
					return err
				}
			}
		}
	}
	return nil
}

var ghQualifier = regexp.MustCompile(`^(-?)([A-Za-z][A-Za-z-]*):([^\s"'()\\]+)$`)

func (s *selectors) query(words []string) error {
	var named bool
	joined := ""
	for _, word := range words {
		if !strings.Contains(word, ":") {
			if joined == "" && (strings.EqualFold(word, "OR") || strings.EqualFold(word, "NOT") || strings.ContainsAny(word, "()")) {
				joined = word
			}
			continue
		}
		qualifier := ghQualifier.FindStringSubmatch(word)
		if qualifier == nil {
			return cannotPlace(Shown(word, "a word of the search query"), "is a search qualifier this cannot read for certain, since gh and GitHub read a quoted, spaced or grouped one otherwise", s.api)
		}
		switch name := strings.ToLower(qualifier[2]); name {
		case "repo", "owner", "user", "org":
			if qualifier[1] == "-" {
				return cannotPlace(Shown(word, "a -repo:, -owner:, -user: or -org: qualifier of the search query"), "excludes an owner, so the search's scope is no one owner's", s.api)
			}
			if name == "repo" {
				if err := s.repository(qualifier[3], "a repo: qualifier"); err != nil {
					return err
				}
			} else if err := s.owner(qualifier[3], "an "+name+": qualifier"); err != nil {
				return err
			}
			named = true
		}
	}
	if named && joined != "" {
		return cannotPlace(Shown(joined, "an OR, a NOT or a parenthesis of the search query"), "joins the query's repo:/owner: qualifiers with others, so the search's scope is no one owner's", s.api)
	}
	return nil
}

func (s *selectors) endpoint(endpoint string) (search bool, err error) {
	path := endpoint
	if strings.Contains(endpoint, "://") {
		parsed, err := url.Parse(endpoint)
		if err != nil || !isGhAPIHost(parsed.Host) {
			return false, cannotPlace(Shown(endpoint, "the endpoint's host"), "is another host than "+strings.Join(ghAPIHosts, " or "), true)
		}
		if parsed.Scheme != "https" {
			return false, cannotPlace(Shown(endpoint, "the endpoint"), "is no https URL", true)
		}
		path = parsed.Path
		if parsed.RawQuery != "" {
			path += "?" + parsed.RawQuery
		}
	}
	path, rawQuery, _ := strings.Cut(strings.TrimPrefix(path, "/"), "?")
	segments := strings.Split(path, "/")
	switch first := strings.ToLower(segments[0]); {
	case first == "repositories":
		return false, cannotPlace(Shown(endpoint, "the endpoint's repositories/<id> path"), "names a repository by its id", true)
	case (first == "repos" || first == "orgs" || first == "users") && len(segments) > 1:
		if ghPlaceholder.MatchString(segments[1]) {
			return false, nil
		}
		if first == "repos" && len(segments) > 2 && segments[2] != "" && !ghPlaceholder.MatchString(segments[2]) {
			return false, s.repository(segments[1]+"/"+segments[2], "the endpoint")
		}
		return false, s.owner(segments[1], "the endpoint")
	case first == "search":
		query, err := url.ParseQuery(rawQuery)
		if err != nil {
			return true, cannotPlace(Shown(endpoint, "the endpoint's query string"), "is one this cannot read", true)
		}
		for _, q := range query["q"] {
			if err := s.query(strings.Fields(q)); err != nil {
				return true, err
			}
		}
		return true, nil
	}
	return false, nil
}

var ghAPIHosts = []string{"api.github.com", "uploads.github.com"}

func isGhAPIHost(host string) bool {
	return isASCII(host) && slices.Contains(ghAPIHosts, strings.ToLower(host))
}

func isASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r > unicode.MaxASCII })
}

var ghPlaceholder = regexp.MustCompile(`(\:(owner|repo|branch)\b|\{[a-z]+\})`)

func readsBaseRepository(s string) bool {
	return slices.ContainsFunc(ghPlaceholder.FindAllString(s, -1), func(p string) bool {
		return p == ":owner" || p == ":repo" || p == "{owner}" || p == "{repo}"
	})
}

func isWebURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https")
}

func isGitHubHost(host string) bool {
	if !isASCII(host) {
		return false
	}
	host = strings.ToLower(host)
	return host == "github.com" || strings.HasSuffix(host, ".github.com")
}

func repositoryTarget(value, kind string, api bool) (owner, repo string, err error) {
	shown := Shown(value, kind)
	host, rest := "", value
	if parsed, err := url.Parse(value); err == nil && parsed.Scheme != "" && parsed.Host != "" {
		if _, hasPassword := parsed.User.Password(); parsed.User != nil && (hasPassword || !slices.Contains([]string{"ssh", "git+ssh"}, strings.ToLower(parsed.Scheme))) {
			return "", "", cannotPlace(shown, "holds a user name or a password, which no GitHub repository's URL does, and is not printed", api)
		}
		host, rest = parsed.Hostname(), strings.Trim(parsed.Path, "/")
	} else {
		if strings.ContainsAny(value, "@:?#") {
			return "", "", cannotPlace(shown, "holds an \"@\", a \":\", a \"?\" or a \"#\" where a GitHub repository's name holds none, and is not printed, since a credential stands there", api)
		}
		if parts := strings.Split(strings.Trim(value, "/"), "/"); len(parts) >= 3 {
			host, rest = parts[0], strings.Join(parts[1:], "/")
		}
	}
	if host != "" && !isGitHubHost(host) {
		return "", "", cannotPlace(shown, "names another host than github.com", api)
	}
	parts := strings.Split(rest, "/")
	if len(parts) < 2 || parts[0] == "" || parts[1] == "" {
		return "", "", cannotPlace(shown, "names no owner", api)
	}
	if !ghrepo.IsName(strings.TrimSuffix(parts[1], ".git")) {
		return "", "", cannotPlace(shown, "names a repository whose name holds a character no GitHub repository's name does", api)
	}
	owner, err = checkedOwner(parts[0], kind, api)
	return owner, parts[1], err
}

func checkedOwner(owner, kind string, api bool) (string, error) {
	lower := strings.ToLower(owner)
	if !ghconfig.IsOwner(lower) {
		return "", cannotPlace(kind, "names "+Shown(owner, "an owner that is not a GitHub login"), api)
	}
	return lower, nil
}

func (s *selectors) fromWorkingDirectory(remotes func() ([]Remote, error), honoursMarker bool) error {
	advice := "name the repository with -R <owner>/<repo>"
	if s.api {
		advice = "name it in the endpoint, repos/<owner>/<repo>/…"
	}
	listed, err := remotes()
	if errors.As(err, new(*NotStarted)) {
		return err
	}
	if err != nil {
		return fmt.Errorf("cannot tell which repository the command targets: the working directory's git remotes, from which gh takes the command's own repository, cannot be read (%v), so it sends no token; %s", err, advice)
	}
	fetch, marked := 0, false
	if honoursMarker {
		fetch, marked = markedOrigin(listed)
	}
	for i, remote := range listed {
		owner, repo, why := remote.repository()
		if why != "" {
			return fmt.Errorf("cannot tell which repository the command targets: the working directory's %s %s, so it sends no token; %s", remote.what(), why, advice)
		}
		if owner != "" && (!marked || i == fetch) {
			s.readRemote = true
			s.add(owner, ghconfig.RepositoryName(repo), "the working directory's "+remote.what())
		}
	}
	return nil
}
