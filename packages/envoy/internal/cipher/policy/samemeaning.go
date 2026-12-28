package policy

import (
	"encoding/json"
	"reflect"
	"slices"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/fold"
)

// SameProfileMeaning reports whether two profile rows mean the same thing everywhere one is read:
// at a decision, at a mint and at a proxy request. Every column is compared as it stands, with two
// exceptions, each of them a difference no reader of a row can see:
//
//   - a repository's own name is folded as well as its account. GitHub compares both without
//     regard to case, and so does everything here that reads one (proxy's github_account,
//     requests' scope_tokens), so legion/Envoy and legion/envoy name one repository.
//   - a private kind's members are compared by what they are rather than by the order its JSON
//     writes them in, which is the order JSONB answers a row's keys in (policywrite's privateKind).
//
// Nothing else is ignored. The lists inside a GitHub scope are compared in the one order every
// reader sees them in (GitHubBlock.read sorts the accounts and the repositories); an allow is
// compared in the order it is written, which is the order the proxy weighs it in; and the
// conversion's own provenance is left out, since it is the store's bookkeeping and not the
// profile's content.
//
// It is what keeps a rewrite that changes no decision from ending the live grants of the profile
// it rewrites: the write path keeps the live row wherever this answers true, so the stored
// spelling stays as it was. A person who prefers the other spelling cannot have it by this change
// alone. That is the point rather than a cost: the spelling reaches no decision, no mint and no
// request, so a revision that moved it would end every live grant of the profile and change
// nothing else.
func SameProfileMeaning(a, b policyrev.ProfileRow) bool {
	if a.Name != b.Name || a.Credential != b.Credential || a.ProxyKind != b.ProxyKind ||
		a.Tier != b.Tier || a.BindingAppID != b.BindingAppID {
		return false
	}
	left, err := profileMeaning(a)
	if err != nil {
		return false
	}
	right, err := profileMeaning(b)
	if err != nil {
		return false
	}
	return reflect.DeepEqual(left, right)
}

// profileMeaning is every column of a row that a reader weighs, in the one form each is read in.
// A column this broker cannot read has no meaning to compare, so it is an error: such a row is
// served to nobody (serveFromRows), and two rows that nobody serves are not one row.
type profileColumns struct {
	github  *GitHubBlock
	allow   []proxyrules.Allow
	private any
}

func profileMeaning(row policyrev.ProfileRow) (profileColumns, error) {
	var columns profileColumns
	if err := decodeColumn("github", row.GitHub, &columns.github); err != nil {
		return profileColumns{}, err
	}
	if err := decodeColumn("allow", row.Allow, &columns.allow); err != nil {
		return profileColumns{}, err
	}
	columns.github = foldRepositories(columns.github.read())
	if len(row.PrivateKind) != 0 {
		// Read as any rather than as a Kind: the comparison is of what the kind holds, and a
		// member this binary does not know is a difference like any other.
		if err := json.Unmarshal(row.PrivateKind, &columns.private); err != nil {
			return profileColumns{}, err
		}
	}
	return columns, nil
}

// foldRepositories is the scope with each repository's name folded as its account already is
// (GitHubBlock.read), sorted and deduplicated again, since folding can bring two spellings of one
// repository together.
func foldRepositories(block *GitHubBlock) *GitHubBlock {
	if block == nil || block.Repositories == nil {
		return block
	}
	for i, repository := range block.Repositories {
		if account, name, ok := githubname.SplitEntry(repository); ok {
			block.Repositories[i] = githubname.Entry(account, fold.ASCII(name))
		}
	}
	slices.Sort(block.Repositories)
	block.Repositories = slices.Compact(block.Repositories)
	return block
}
