package ghrepo

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

var (
	ownerName      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,38}$`)
	repositoryName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
)

func IsLegion(owner, name string) bool {
	return strings.EqualFold(name, "legion") && (strings.EqualFold(owner, "cybermonklabs") || strings.EqualFold(owner, "sjawhar"))
}

type Repository struct {
	owner, name string
}

func (r Repository) Owner() string { return r.owner }

func (r Repository) Name() string { return r.name }

func (r Repository) IsZero() bool { return r == Repository{} }

func (r Repository) String() string {
	return r.owner + "/" + r.name
}

func (r Repository) StringOrEmpty() string {
	if r.IsZero() {
		return ""
	}
	return r.String()
}

func MustParse(repository string) Repository {
	parsed, err := Parse("repository", repository)
	if err != nil {
		panic(err)
	}
	return parsed
}

func IsName(name string) bool { return repositoryName.MatchString(name) }

func Parse(what, repository string) (Repository, error) {
	owner, name, found := strings.Cut(repository, "/")
	if !found || owner == "" || name == "" || strings.Contains(name, "/") {
		return Repository{}, fmt.Errorf(`%s must be "owner/name" (got %+q)`, what, repository)
	}
	if strings.ContainsFunc(repository, unicode.IsSpace) {
		return Repository{}, fmt.Errorf(`%s %+q holds whitespace, which no GitHub owner or repository name does`, what, repository)
	}
	for _, segment := range []string{owner, name} {
		if segment == "." || segment == ".." {
			return Repository{}, fmt.Errorf(`%s %+q has a %q segment, which names no GitHub owner or repository`, what, repository, segment)
		}
	}
	if !ownerName.MatchString(owner) {
		return Repository{}, fmt.Errorf(`%s %+q has an owner GitHub does not allow: at most 39 ASCII letters, digits, "-" and "_", beginning with a letter or digit`, what, repository)
	}
	if !repositoryName.MatchString(name) {
		return Repository{}, fmt.Errorf(`%s %+q has a name GitHub does not allow: at most 100 ASCII letters, digits, "-", "_" and "."`, what, repository)
	}
	if rest, found := strings.CutSuffix(name, ".git"); found {
		if stripped, err := Parse(what, owner+"/"+rest); err == nil {
			return Repository{}, fmt.Errorf(`%s %+q ends in ".git", which GitHub strips from a repository's name: name it %+q`, what, repository, stripped.String())
		}
		return Repository{}, fmt.Errorf(`%s %+q ends in ".git", which GitHub strips from a repository's name, leaving none it serves`, what, repository)
	}
	return Repository{owner: owner, name: name}, nil
}
