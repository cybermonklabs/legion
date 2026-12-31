package requests

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/githubname"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
)

// gitHubScope is the scope a release of name, served as served, mints for target (the zero
// record.Target for none), and nil for a name that is no GitHub profile. Its repositories are
// account/name entries (githubname.Entry), as the profiles file writes them
// (secrets.GitHubScope), so the minter sends each account its own.
//
// With no target it is the profile's own accounts, repositories, permissions and value form.
// policy.ParseProfiles refuses a profile that lists an account none of its repositories names,
// so each account in effect has a repository of its own; were one built some other way, the
// minter refuses its scope rather than reach the account whole (secrets.GitHubScope's refusal).
// A value-token profile, whose release is one account's bare token, is refused with no target
// while it names more than one account (ErrTargetRefused, telling the caller to name one with
// --target): this is the one place that rule is written, for Create (checkTarget) and every
// release alike, so the minter is never asked for such a token.
// The App's own JSON Web Token is not an installation token, so no target narrows it.
//
// A target narrows the profile and never widens it: its one account, which the profile must
// name, with the target's repositories, each one the profile names where it names any, or, for an
// account target, the profile's repositories of that account. A target's repository matches the
// profile's without regard to case, as GitHub matches repository names (secrets' heldBy), and the
// scope names it as the profiles file writes it, so the minter is asked for the profile's own
// words; for a profile that names no repository it names it as the target does. A target outside
// the profile and a target on a name with no github block are refused (ErrTargetRefused), naming
// the target (record.Target.String) and the profile's accounts and repositories: Create answers
// that refusal before anybody is asked (checkTarget), and a release mints nothing for it. A
// profile served from a github-installations secret (policy.TypeGitHubInstallations) hands over
// tokens a minter made ahead of the request, which cannot be cut once they are minted, and the
// release serves such a profile only a token whose own list is the profile's repositories. So a
// target of it names its account alone, or exactly the repositories the profile names of that
// account, which asks for no cut: a client that always names a repository, such as agent-secrets
// github-session, can then use a profile of one repository. Each repository is counted once on
// both sides, so a target that names one of them twice, in one spelling or two, names that
// repository and is granted, as it is everywhere else a target is read. A target naming fewer of
// them, or any repository of a profile that names none, is refused
// (ErrTargetRepositoriesRefused); a target naming a repository outside the profile is refused as
// any target outside a profile is.
func gitHubScope(name string, served policy.Secret, target record.Target) (*secrets.GitHubScope, error) {
	profile := served.Profile
	if profile == nil || profile.GitHub == nil {
		if target.Account != "" {
			return nil, fmt.Errorf("%w: %s has no github block, so it names no GitHub account or repository a target could narrow", ErrTargetRefused, name)
		}
		return nil, nil
	}
	block := profile.GitHub
	if block.Value == githubname.ValueApp && target.Account != "" {
		return nil, fmt.Errorf("%w: %s: the App's JSON Web Token is the whole App's, and no target narrows it", ErrTargetRefused, name)
	}
	minted := served.Type() == policy.TypeGitHubInstallations
	scope := &secrets.GitHubScope{Accounts: block.Accounts, Permissions: block.Permissions, Value: block.Value}
	if target.Account == "" {
		if block.Value == githubname.ValueToken && len(block.Accounts) > 1 {
			form := "ACCOUNT[/REPOSITORY]"
			if minted {
				form = "ACCOUNT"
			}
			return nil, fmt.Errorf("%w: %s releases one account's bare token, and the profile names %s: name one with --target %s", ErrTargetRefused, name, profileWords(block), form)
		}
		scope.Repositories = block.Repositories
		return scope, nil
	}
	var reached []string
	for _, repository := range block.Repositories {
		if owner, _, _ := githubname.SplitEntry(repository); owner == target.Account {
			reached = append(reached, repository)
		}
	}
	outside := func() error {
		return fmt.Errorf("%w: %s: the target %s is outside the profile, which names %s", ErrTargetRefused, name, target.String(), profileWords(block))
	}
	if !slices.Contains(block.Accounts, target.Account) || block.Repositories != nil && len(reached) == 0 {
		return nil, outside()
	}
	scope.Accounts = []string{target.Account}
	scope.Repositories = reached
	if len(target.Repositories) == 0 {
		return scope, nil
	}
	named := make([]string, 0, len(target.Repositories))
	for _, entry := range target.Entries() {
		if block.Repositories != nil {
			at := slices.IndexFunc(reached, func(r string) bool { return strings.EqualFold(r, entry) })
			if at < 0 {
				return nil, outside()
			}
			entry = reached[at]
		}
		named = append(named, entry)
	}
	slices.Sort(named)
	named = slices.Compact(named)
	if minted {
		if block.Repositories == nil {
			return nil, fmt.Errorf("%w: %s: name the account alone, --target %s", ErrTargetRepositoriesRefused, name, target.Account)
		}
		// Each side is folded to lower case and each repository counted once, as the release
		// compares the profile with the stored token's own list (secrets' repositoriesMismatch)
		// and as GitHub compares repository names. So a profile that writes one repository in two
		// spellings takes the same targets as one that writes it in one, and a target that names
		// one of the profile's repositories twice, in one spelling or two, names that repository
		// and is granted: it reaches none the profile does not name, since each entry above must
		// be one of the profile's, so the token it is served is the stored one of these
		// repositories and no other.
		if !slices.Equal(folded(named), folded(reached)) {
			return nil, fmt.Errorf("%w: %s: name the account alone, --target %s, or every repository the profile names of it, %s",
				ErrTargetRepositoriesRefused, name, target.Account, strings.Join(reached, ", "))
		}
		return scope, nil
	}
	scope.Repositories = named
	return scope, nil
}

// folded is repositories in lower case, sorted and each once: the form the release compares a
// profile's repositories with a stored token's own list in (secrets' repositoriesMismatch), and
// the form GitHub compares repository names in.
func folded(repositories []string) []string {
	lowered := make([]string, len(repositories))
	for i, repository := range repositories {
		lowered[i] = strings.ToLower(repository)
	}
	slices.Sort(lowered)
	return slices.Compact(lowered)
}

// checkTarget refuses a target that a requested profile cannot serve.
func checkTarget(set *policy.Set, names []string, target record.Target) error {
	for _, name := range names {
		served, ok := set.Secrets[name]
		if !ok {
			continue
		}
		if _, err := gitHubScope(name, served, target); err != nil {
			return err
		}
	}
	return nil
}

// profileWords describes a GitHub profile's accounts and repositories.
func profileWords(block *policy.GitHubBlock) string {
	words := "the accounts " + strings.Join(block.Accounts, ", ")
	if len(block.Accounts) == 1 {
		words = "the account " + block.Accounts[0]
	}
	if block.Repositories == nil {
		return words + " and every repository the App's installations on them reach"
	}
	return words + " and the repositories " + strings.Join(block.Repositories, ", ")
}
