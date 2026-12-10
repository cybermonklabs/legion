package main

import (
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

// prepushRepositoriesFile is the one place the push step reads the deployment's trusted list
// from: the role's gh bundle's prepush-repositories.txt (ghconfig.PrepushRepositoriesFile) at the
// fixed root every role's own gh bundle is bound at, /var/run/legion/gh (sandbox.GHConfigDir), the
// read-only projection of the role's Secret that no role can write. A build moves it only at link
// time, with `-ldflags "-X main.prepushRepositoriesFile=<path>"`, as the push step's harness does,
// which is why its value is a constant expression. No environment variable, configuration home,
// git setting or remote name names it: each of those is the role's own to set, and the list must
// be the deployment's.
var prepushRepositoriesFile = sandbox.GHConfigDir + "/" + ghconfig.PrepushRepositoriesFile

// readPrepushRepositories is the trusted list the file at prepushRepositoriesFile holds, and read
// from nowhere else (ghconfig.ReadPrepushRepositories): a missing file and an empty one trust no
// repository, as a pod made before the list existed has none, and a file that cannot be read is
// an error, with no list.
func readPrepushRepositories() ([]string, error) {
	return ghconfig.ReadPrepushRepositories(prepushRepositoriesFile)
}

// prepushTrusted reports whether url, the URL git hands the pre-push hook, names a repository list
// holds (prepushSameRepository). An empty list trusts none.
func prepushTrusted(list []string, url string) bool {
	return slices.ContainsFunc(list, func(listed string) bool { return prepushSameRepository(listed, url) })
}

// prepushSameRepository reports whether url names the repository that listed, one entry of the
// trusted list, names. A github.com URL in any spelling leakguard.RepoFromURL reads an owner and a
// name from (HTTPS, SSH or git's host form, with or without a user, a port or a trailing `.git`)
// names it when listed's owner and name are the same, compared without case, as GitHub compares
// them. Any other URL names it only when it is listed byte for byte, since nothing says when two
// spellings of another host's URL name one repository.
func prepushSameRepository(listed, url string) bool {
	if repo := leakguard.RepoFromURL(url); repo != "" {
		return strings.EqualFold(repo, leakguard.RepoFromURL(listed))
	}
	return url == listed
}
