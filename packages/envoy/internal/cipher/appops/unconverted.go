// The rules this file holds decide an App operation while the served policy store is unconverted,
// and they are the rules of the release before this one. A deployment activates a policy only once
// every serving process holds the candidate, so this image must serve an unconverted store exactly
// as its predecessor did. They go with BROKER_GITHUB_APP_OPERATIONS and
// BROKER_GITHUB_APP_REPOSITORIES: when the settings go, this file goes with them.
package appops

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// Binding is one caller's App, as BROKER_GITHUB_APP_OPERATIONS binds it: the stored secret the
// operations are signed as, and the App id its value must name.
type Binding struct {
	Source string
	AppID  string
}

// Legacy is what the deployment's settings still say, read only while the served set is
// unconverted. A set that has converted answers from its own rows and reads none of this.
type Legacy struct {
	// AppOperations is BROKER_GITHUB_APP_OPERATIONS, by caller name.
	AppOperations map[string]Binding
	// Repositories is BROKER_GITHUB_APP_REPOSITORIES, keyed by the account as BROKER_API_ACCOUNTS
	// writes it, which is the same key the converted permits name as their Workload.
	Repositories map[string][]string
}

var (
	// ErrUnbound is a caller BROKER_GITHUB_APP_OPERATIONS binds to no App.
	ErrUnbound = errors.New("no App is bound to this caller's operations")
	// ErrRepositoryNotPermitted is a repository the caller's account is scoped away from. The
	// route answers it with the code the decided refusal uses, since a caller may not tell from
	// the answer which rule refused it.
	ErrRepositoryNotPermitted = errors.New("the caller's account may not name this repository")
	// ErrBindingUnserved, ErrBindingUnreadable and ErrBindingMismatch are the three refusals of a
	// binding BROKER_GITHUB_APP_OPERATIONS makes that cannot be signed as: its source is served as
	// no GitHub App, the store did not answer its value, or its value or key version names
	// another App. The route answers each with the code of its counterpart on a converted store
	// (ErrSourceUnserved, ErrSourceUnreadable, secrets.ErrAppNotBound) and in the words of the
	// release before this one. The first two are that release's own errors, text and all, so its
	// log lines read as they did; ErrBindingMismatch stands only beside the signer's own refusal
	// (bindingMismatch), whose text is the one that release logged.
	ErrBindingUnserved   = errors.New("the policy serves the binding's source as no GitHub App")
	ErrBindingUnreadable = errors.New("the binding's source could not be read")
	ErrBindingMismatch   = errors.New("the binding's source is not the App the binding names")
)

// bindingMismatch is the signer's refusal of a binding BROKER_GITHUB_APP_OPERATIONS makes, for a
// value or key version that names another App (secrets.ErrAppNotBound). It reads as the signer
// wrote it, which is what the release before this one logged, and it is ErrBindingMismatch beside
// that refusal.
type bindingMismatch struct{ error }

func (e bindingMismatch) Unwrap() []error { return []error{e.error, ErrBindingMismatch} }

// unreadable is the error a source whose value the store did not answer is refused with: the
// release before this one's for a binding of the settings, and ErrSourceUnreadable for a binding
// profile's.
func (src Source) unreadable() error {
	if src.settings {
		return ErrBindingUnreadable
	}
	return ErrSourceUnreadable
}

// refused is err, the signer's refusal of src, as the route answers it: for a binding of the
// settings whose value or key version names another App, also ErrBindingMismatch. Every other
// refusal of the signer is answered alike on both sides.
func (src Source) refused(err error) error {
	if src.settings && errors.Is(err, secrets.ErrAppNotBound) {
		return bindingMismatch{err}
	}
	return err
}

// InRepositories reports whether repository is one of patterns: owner/name exactly, or owner/*.
func InRepositories(patterns []string, repository string) bool {
	owner, _, _ := strings.Cut(repository, "/")
	for _, pattern := range patterns {
		if strings.EqualFold(pattern, repository) || strings.EqualFold(pattern, owner+"/*") {
			return true
		}
	}
	return false
}

// servedApp is the type and store source the profiles file serves name's App from, which is how
// the release before this one found the value to sign with.
func servedApp(set *policy.Set, name string) (secretType, storeSource string, served bool) {
	for _, candidate := range append([]string{name}, set.ProfilesOf(name)...) {
		secret, ok := set.Secrets[candidate]
		if !ok || (secret.Profile != nil && secret.Profile.Source != name) {
			continue
		}
		secretType, storeSource, minted, err := policy.ParseTypeSource(secret.Source)
		if err == nil && minted && policy.ActsAsGitHubApp(secretType) {
			return secretType, storeSource, true
		}
	}
	return "", "", false
}

// unconverted decides one operation by the settings, on the one set the route read, in the order
// the release before this one asked: the account's repositories first, which that release checked
// in the route itself before it called the executor, then the caller's binding, then the App the
// profiles file serves. The order is visible to a caller: one with no binding that names a
// repository outside its account's scope is refused the repository and not the binding.
//
// It asks no policy and records no decision. An unconverted store holds a revision; what it holds
// no row of is policy, so no policy decided this operation and there is nothing to record, which
// is how the release before this one answered too.
func (rt *Route) unconverted(ctx context.Context, set *policy.Set, caller, workload string, call Call) (Answer, error) {
	patterns := rt.Legacy.Repositories[workload]
	if call.Repository != "" && len(patterns) > 0 && !InRepositories(patterns, call.Repository) {
		return Answer{}, ErrRepositoryNotPermitted
	}
	binding, bound := rt.Legacy.AppOperations[caller]
	if !bound {
		return Answer{}, ErrUnbound
	}
	secretType, storeSource, served := servedApp(set, binding.Source)
	if !served {
		return Answer{}, fmt.Errorf("%w: %s", ErrBindingUnserved, binding.Source)
	}
	source := Source{Credential: binding.Source, Type: secretType, Store: set.Store(), StoreSource: storeSource, AppID: binding.AppID, settings: true}
	return rt.Executor.Do(ctx, caller, source, call)
}

// Unresolved is each caller this route would refuse every operation by the settings, on set and
// the store it was loaded from, by caller name, each as the release before this one wrote it: a
// caller of listed that BROKER_GITHUB_APP_OPERATIONS binds to no App, and each binding whose source
// set serves as no github-app or github-app-kms secret, whose value the store did not answer, or
// whose value names another App. It reads only what an unconverted store is decided by; the boot
// asks it only while the served set is unconverted, since a converted one has no such binding to
// check.
func (rt *Route) Unresolved(ctx context.Context, set *policy.Set, listed []string) []string {
	var bindings map[string]Binding
	if rt != nil {
		bindings = rt.Legacy.AppOperations
	}
	callers := map[string]bool{}
	for _, caller := range listed {
		callers[caller] = true
	}
	for caller := range bindings {
		callers[caller] = true
	}
	var lines []string
	for _, caller := range slices.Sorted(maps.Keys(callers)) {
		binding, bound := bindings[caller]
		if !bound {
			lines = append(lines, caller+": BROKER_API_ACCOUNTS lists it, and BROKER_GITHUB_APP_OPERATIONS binds it to no App")
			continue
		}
		entry := fmt.Sprintf("%s=%s:%s", caller, binding.Source, binding.AppID)
		secretType, storeSource, served := servedApp(set, binding.Source)
		if !served {
			lines = append(lines, fmt.Sprintf("%s: the policy serves %s as no github-app or github-app-kms secret", entry, binding.Source))
			continue
		}
		value, err := set.Store().Read(ctx, storeSource, secretstore.ReadOptions{})
		if err != nil {
			lines = append(lines, fmt.Sprintf("%s: the store did not answer %s's value: %v", entry, binding.Source, err))
			continue
		}
		value, _ = policy.TrimLineEnding(value)
		// secrets.GitHubAppID is "" for a value that does not parse, as the release before this
		// one named such a value: it names App "", which is not the binding's.
		if named := secrets.GitHubAppID(secretType, value); named != binding.AppID {
			lines = append(lines, fmt.Sprintf("%s: %s names App %s, not the binding's", entry, binding.Source, named))
		}
	}
	return lines
}
