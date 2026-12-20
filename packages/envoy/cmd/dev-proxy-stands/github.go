// packages/envoy/cmd/dev-proxy-stands/github.go
//
// The parts of the GitHub stand this command owns, each a flag: --installation-permissions, what
// each installation of the App holds, which the stand-in package's GitHub
// (proxyrulestest.GitHubStand) lists, cuts a token request to and answers its three
// permission-sensitive routes by; --repository, a repository's id, which GET /repositories/{id}
// and a node id on /graphql name it by; and --personal-token, a token GitHub knows that no
// installation minted and a repository it reads. A GitHub profile's token is cut to what the
// installation holds, so what a check reads at those routes is whether the cut left a permission
// in the token or out of it; and the routed check of the local stack reads which installation, or
// which stored token, each call reached the stand with.
package main

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
)

// permissionFlags is --installation-permissions: what the App's installation on each owner holds,
// by owner, which replaces the stand-in package's own map (standInGitHubPermissions) for that
// owner alone. Each value is <owner>=<permission>:<level>[,<permission>:<level>...], and an owner
// followed by nothing holds no permission at all.
type permissionFlags struct {
	held map[string]map[string]string
}

func (f permissionFlags) String() string { return "" }

// Set parses one owner's value, refusing an owner named twice, a permission named twice, a name
// that is no permission's (githubname.ValidPermissionName) and a level GitHub does not give
// (githubname.LevelRank), each by what it refuses: a stand that quietly held a misspelt map would
// answer a check's cut with the wrong installation.
func (f permissionFlags) Set(value string) error {
	owner, list, ok := strings.Cut(value, "=")
	if !ok || owner == "" {
		return errors.New("names no owner: want <owner>=<permission>:<level>[,<permission>:<level>...]")
	}
	if _, twice := f.held[owner]; twice {
		return fmt.Errorf("--installation-permissions names %s twice", owner)
	}
	held := map[string]string{}
	if list != "" {
		for _, entry := range strings.Split(list, ",") {
			permission, level, leveled := strings.Cut(entry, ":")
			switch {
			case !githubname.ValidPermissionName(permission):
				return fmt.Errorf("%q is no permission's name: a permission is lowercase letters and underscores", permission)
			case !leveled:
				return fmt.Errorf("%q names no level: want <permission>:<level>", permission)
			case githubname.LevelRank(level) == 0:
				return fmt.Errorf("the level %q is none of read, write and admin", level)
			}
			if _, twice := held[permission]; twice {
				return fmt.Errorf("%s names %s twice", owner, permission)
			}
			held[permission] = level
		}
	}
	f.held[owner] = held
	return nil
}

// fullRepositoryName reports whether full is OWNER/REPO: a GitHub login, "/", and a name GitHub
// can hold, as a repository is named on the stand's routes.
func fullRepositoryName(full string) bool {
	owner, name, ok := githubname.SplitEntry(full)
	return ok && githubname.ValidLogin(owner) && githubname.ValidRepositoryName(name)
}

// repositoryFlags is --repository: each repository's id, by its full name, OWNER/REPO, which GET
// /repositories/{id} answers and a node id on /graphql names the repository by
// (proxyrulestest.GitHubOptions.RepositoryIDs).
type repositoryFlags struct {
	ids map[string]int64
}

func (f repositoryFlags) String() string { return "" }

// Set parses <owner>/<repo>=<id>, refusing a name that is no OWNER/REPO, an id that is no positive
// number, a repository named twice and an id given two repositories, which would answer a node id
// with whichever of the two the map gave first.
func (f repositoryFlags) Set(value string) error {
	full, id, _ := strings.Cut(value, "=")
	if !fullRepositoryName(full) {
		return fmt.Errorf("%q is no OWNER/REPO: want <owner>/<repo>=<id>", full)
	}
	repository, err := strconv.ParseInt(id, 10, 64)
	if err != nil || repository <= 0 {
		return fmt.Errorf("the repository id %q is no positive number", id)
	}
	for other, known := range f.ids {
		switch {
		case strings.EqualFold(other, full):
			return fmt.Errorf("--repository names %s twice", full)
		case known == repository:
			return fmt.Errorf("--repository gives %s and %s the one id %d", other, full, repository)
		}
	}
	f.ids[full] = repository
	return nil
}

// personalTokenFlags is --personal-token: a token GitHub knows that no installation of the App
// minted - the personal access token a stored GitHub secret holds - and a repository it reads, by
// the token (proxyrulestest.GitHubOptions.PersonalTokens). One token reads several repositories by
// one flag each.
type personalTokenFlags struct {
	tokens map[string][]string
}

func (f personalTokenFlags) String() string { return "" }

// Set parses <owner>/<repo>=<token>, refusing a name that is no OWNER/REPO, a token with no value,
// and a repository named twice for one token, compared without regard to case as GitHub compares
// them.
func (f personalTokenFlags) Set(value string) error {
	full, token, _ := strings.Cut(value, "=")
	if !fullRepositoryName(full) {
		return fmt.Errorf("%q is no OWNER/REPO: want <owner>/<repo>=<token>", full)
	}
	if token == "" {
		return errors.New("names no token: want <owner>/<repo>=<token>")
	}
	if slices.ContainsFunc(f.tokens[token], func(read string) bool { return strings.EqualFold(read, full) }) {
		return fmt.Errorf("--personal-token names %s twice for one token", full)
	}
	f.tokens[token] = append(f.tokens[token], full)
	return nil
}
