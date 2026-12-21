// packages/envoy/internal/cipher/requests/target.go
// A request's target against the GitHub profile it narrows. Create, approval and release use
// the same scope and refusal rules.
package requests

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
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
// tokens a minter made ahead of the request, which cannot be cut once they are minted, so a
// target of it names its account alone, and one naming repositories is refused
// (ErrTargetRepositoriesRefused).
//
// A routed profile's target is held to what its serves names too (servesTarget): an account target
// to an account it serves a repository of, and each repository of a repository target to one it
// serves, so a grant never reaches a repository its policy does not route it for.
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
	// The profile's repositories of the target's account, or nil for a profile that names none
	// and so reaches every repository its installations do.
	var reached []string
	for _, repository := range block.Repositories {
		if owner, _, _ := githubname.SplitEntry(repository); owner == target.Account {
			reached = append(reached, repository)
		}
	}
	outside := func() error {
		return fmt.Errorf("%w: %s: the target %s is outside the profile, which names %s", ErrTargetRefused, name, target.String(), profileWords(block))
	}
	// An account the profile names no repository of is refused too. ParseProfiles refuses such a
	// profile, so this guards only one built some other way, and it must: an empty reached is the
	// nil Repositories of a scope of every repository, so without it such a target would widen.
	if !slices.Contains(block.Accounts, target.Account) || block.Repositories != nil && len(reached) == 0 {
		return nil, outside()
	}
	if err := servesTarget(name, profile.Serves, target); err != nil {
		return nil, err
	}
	scope.Accounts = []string{target.Account}
	scope.Repositories = reached
	if len(target.Repositories) == 0 {
		return scope, nil
	}
	if minted {
		return nil, fmt.Errorf("%w: %s: name the account alone, --target %s", ErrTargetRepositoriesRefused, name, target.Account)
	}
	// The target's repositories as account/name entries, each the profile's own entry for it
	// where the profile names repositories. Two names of the target that differ only in case give
	// the profile's one entry, so the entries are sorted again and each kept once.
	scope.Repositories = make([]string, 0, len(target.Repositories))
	for _, entry := range target.Entries() {
		if block.Repositories != nil {
			at := slices.IndexFunc(reached, func(r string) bool { return strings.EqualFold(r, entry) })
			if at < 0 {
				return nil, outside()
			}
			entry = reached[at]
		}
		scope.Repositories = append(scope.Repositories, entry)
	}
	slices.Sort(scope.Repositories)
	scope.Repositories = slices.Compact(scope.Repositories)
	return scope, nil
}

// servesTarget is the refusal (ErrTargetRefused) of a target of a routed profile, one whose
// policy names the repositories it serves (serves, policy.Profile.Serves), that reaches past
// them, naming the target and the serves: an account target of an account the profile serves no
// repository of, or a repository target naming a repository it does not serve. It is nil for a
// profile that is not routed.
func servesTarget(name string, serves []string, target record.Target) error {
	if serves == nil {
		return nil
	}
	outside := func(what string) error {
		return fmt.Errorf("%w: %s: the target %s is outside the repositories the profile serves (%s)", ErrTargetRefused, name, what, strings.Join(serves, ", "))
	}
	if len(target.Repositories) == 0 {
		if len(servedRepositories(serves, target)) == 0 {
			return outside(target.String())
		}
		return nil
	}
	for _, repository := range target.Repositories {
		if len(servedRepositories(serves, record.Target{Account: target.Account, Repositories: []string{repository}})) == 0 {
			return outside(githubname.Entry(target.Account, repository))
		}
	}
	return nil
}

// servedRepositories is serves, a routed profile's (policy.Profile.Serves: "owner/*" or
// "owner/repo", lower-cased), as a grant of target may reach them (AirlockSecret.Serves): serves
// itself for no target; for an account target, its entries of that account; for a repository
// target, account/repo, lower-cased, for each repository of the target an entry covers (the
// account's every repository, or that repository's own entry); sorted and each once.
func servedRepositories(serves []string, target record.Target) []string {
	if target.Account == "" {
		return slices.Clone(serves)
	}
	account := strings.ToLower(target.Account)
	var reached []string
	for _, entry := range serves {
		owner, name, _ := githubname.SplitEntry(entry)
		if owner != account {
			continue
		}
		if len(target.Repositories) == 0 {
			reached = append(reached, entry)
			continue
		}
		for _, repository := range target.Repositories {
			if folded := strings.ToLower(repository); name == "*" || name == folded {
				reached = append(reached, githubname.Entry(account, folded))
			}
		}
	}
	slices.Sort(reached)
	return slices.Compact(reached)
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
