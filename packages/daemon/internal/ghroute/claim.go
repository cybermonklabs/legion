package ghroute

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

// claimNoteShown is how many of the claim's repositories a note names before it counts the rest.
const claimNoteShown = 10

// ClaimNote is what `legion gh` and `legion git-credential` say of a request naming the repository
// owner/name, owner lowercased and name keyed as the bundle keys a repository
// (ghconfig.RepositoryName), where it is none of the repositories the bundle under ownersDir lists
// (ghconfig.RepositoriesFile): every token of the bundle names the repositories of the role's claim
// alone (dispatch://INFRA-4192/spec#b-d-repo-scope), so GitHub refuses such a token a write there,
// and a read unless the repository is public, and the note names the repository, the claim's
// repositories, how a repository of the project joins the claim and that one outside the project is
// reached through a secrets-broker profile (leakguard.JoinClaimAdvice).
// The repository is compared as GitHub serves it: a configured rename's `from` repository is its
// `to` (ghconfig.RouteDir), as the token's lease names it.
//
// It is "" for a repository the list holds, for a request naming an owner alone (name ""), and for
// a bundle with no list, a pod launched before the list existed or a bundle a caller built without
// one, which knows nothing of the claim. The note is advice beside GitHub's own answer and changes
// no routing: the request is still answered with the directory DirFor picks, since a public
// repository reads with any token and GitHub alone decides what a token reaches. A list that cannot
// be read is the error.
func ClaimNote(ownersDir, owner, name string) (string, error) {
	if name == "" {
		return "", nil
	}
	claim, err := ghconfig.ReadRepositories(ownersDir)
	if err != nil || len(claim) == 0 {
		return "", err
	}
	pairs, err := ghconfig.ReadPairs(ownersDir)
	if err != nil {
		return "", err
	}
	repository := strings.ToLower(owner + "/" + name)
	if _, pair, moved := ghconfig.RouteDir(pairs, owner, name); moved {
		repository = strings.ToLower(pair.To.String())
	}
	if _, held := slices.BinarySearch(claim, repository); held {
		return "", nil
	}
	shown := strings.Join(claim[:min(len(claim), claimNoteShown)], ", ")
	if more := len(claim) - claimNoteShown; more > 0 {
		shown += fmt.Sprintf(", and %d more", more)
	}
	return fmt.Sprintf("%s is no repository of this role's claim (%s): GitHub refuses this token a write there, and a read unless the repository is public. %s",
		repository, shown, leakguard.JoinClaimAdvice(repository)), nil
}
