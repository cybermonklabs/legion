package secrets

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/githubappjwt"
)

const githubAPIBase = "https://" + githubname.APIHost

// GitHubApp signs App JSON Web Tokens and mints installation tokens from a github-app secret, with
// the App's private key the secret holds (Mint), or from a github-app-kms secret, with the Cloud KMS
// key version it names (MintKMS). Base, HTTP and Now let tests replace GitHub, its transport and the
// clock. Retry is the policy each of a mint's calls is retried under, and the process-wide budget
// it draws from; nil makes one attempt of each. It is a pointer, so every copy of the minter
// (typeMinters takes it by value) draws from the one budget. Listings is the installations listing
// each App's Metadata answers from for InstallationListingLife, a pointer for the same reason; nil
// holds none, so every metadata read lists the App's installations. Mint and MintKMS list them for
// themselves on every mint but one whose release's metadata read listed them just before it
// (MintRequest.Listed).
// KMS is the broker's Cloud KMS, which signs for a github-app-kms secret, and nil in a broker that
// serves none; it is a pointer for the same reason, so every copy reuses the one token it keeps.
// KMSKeyVersions is the deployment's binding of each github-app-kms secret, by its policy name, to
// the one Cloud KMS key version the broker may sign with for it (BROKER_KMS_APP_SECRETS): neither
// field of the stored value is secret, so whoever may write a secret could copy the App's value
// into one of their own, and the binding, not the value, chooses what Cloud KMS signs
// (boundKeyVersion). Nil binds nothing.
type GitHubApp struct {
	Base           string
	HTTP           *http.Client
	Now            func() time.Time
	Retry          *Retry
	Listings       *InstallationListings
	KMS            *KMS
	KMSKeyVersions map[string]string
}

type githubInstallation struct {
	ID int64 `json:"id"`
	// Account is the user or organization the App is installed on, named by Login, or the
	// enterprise, which GitHub names by Slug and gives no login.
	Account struct {
		Login string `json:"login"`
		Slug  string `json:"slug"`
	} `json:"account"`
	// SuspendedAt is set while the App is suspended on the installation's account, where GitHub
	// refuses its token, so Mint leaves the installation out rather than failing every owner.
	SuspendedAt *time.Time `json:"suspended_at"`
	// Permissions is what the installation's account approved for the App: each permission it
	// holds, at the access it holds it ("read", "write" or "admin"). The listing carries it, so a
	// profile's permissions are cut to what the installation holds (cut) at no request of its own.
	Permissions map[string]string `json:"permissions"`
}

// githubInstallationToken is GitHub's answer to a token request: the token, its expiry, and what
// GitHub says the token holds, which Mint checks against the request it sent (heldBy).
type githubInstallationToken struct {
	Token               string            `json:"token"`
	ExpiresAt           time.Time         `json:"expires_at"`
	Permissions         map[string]string `json:"permissions"`
	RepositorySelection string            `json:"repository_selection"`
	Repositories        []struct {
		Name string `json:"name"`
	} `json:"repositories"`
}

// GitHubInstallationsRelease is the JSON document a GitHub installation-token release writes.
// Metadata discovery uses the same document with empty tokens.
type GitHubInstallationsRelease struct {
	Installations map[string]GitHubInstallationRelease `json:"installations"`
}

// GitHubInstallationRelease is one account's token and identity in a release document.
type GitHubInstallationRelease struct {
	InstallationID int64     `json:"installation_id"`
	Token          string    `json:"token"`
	ExpiresAt      time.Time `json:"expires_at"`
}

// Encode writes the public installation-token document, including its token and expiry fields.
func (r GitHubInstallationsRelease) Encode() (string, error) {
	encoded, err := json.Marshal(r)
	return string(encoded), err
}

// githubAccessTokensBody is GitHub's POST /app/installations/{id}/access_tokens body for a
// profile's token: the repositories it reaches, left out where the scope names none, and the
// permissions it holds, which every request names (cut).
type githubAccessTokensBody struct {
	Repositories []string          `json:"repositories,omitempty"`
	Permissions  map[string]string `json:"permissions,omitempty"`
}

// cut is what a token request asks GitHub for of an installation that holds held
// (githubInstallation.Permissions): each of the profile's permissions at its own level where the
// installation holds it at that level or above, at the installation's level where it holds a
// lower one, and not at all where it holds none. GitHub answers 422 to a request naming a
// permission past what the installation holds and mints nothing, so the cut is what lets an
// installation that holds less than the profile still release what it holds. leftOut is each
// entry the cut left out, sorted: "<permission>:<level>" for a level it asked for in place of the
// higher one, "<permission>" for a permission it left out whole. It reads what the installation
// holds from the listing Mint has already made, so it costs no request.
func cut(profile, held map[string]string) (asked map[string]string, leftOut []string) {
	asked = make(map[string]string, len(profile))
	for _, permission := range slices.Sorted(maps.Keys(profile)) {
		level, holds := profile[permission], held[permission]
		switch {
		case githubname.LevelRank(holds) == 0:
			leftOut = append(leftOut, permission)
		case githubname.LevelRank(holds) < githubname.LevelRank(level):
			asked[permission] = holds
			leftOut = append(leftOut, permission+":"+level)
		default:
			asked[permission] = level
		}
	}
	return asked, leftOut
}

// emptyCut reports whether asked, the cut of profile's permissions to what an installation holds,
// leaves the token nothing the profile is for: no permission at all, or metadata alone of a
// profile that names more. Every installation GitHub lists holds metadata, so a cut that keeps it
// alone is the empty cut GitHub's own listings give, and minting it would release a token that
// does none of what the profile asks, after the check before an approval had let a person be
// asked for it. A profile that names metadata alone asks for nothing more, and its cut is whole.
func emptyCut(profile, asked map[string]string) bool {
	_, kept := asked[githubname.MetadataPermission]
	return len(asked) == 0 || (kept && len(asked) == 1 && len(profile) > 1)
}

// lacked is the profile's permissions an empty cut, asked, left out, for its refusal: each
// permission the profile names that the cut does not keep.
func lacked(profile, asked map[string]string) map[string]string {
	left := make(map[string]string, len(profile))
	for permission, level := range profile {
		if _, kept := asked[permission]; !kept {
			left[permission] = level
		}
	}
	return left
}

// accessTokensBody is GitHub's access_tokens body asking for permissions on repositories, the
// names of the scope's repositories of the one account the token is for (nil for every
// repository the installation reaches). Mint never sends it with no permissions
// (ErrMintEmptyCut). Marshalling a struct of a string slice and a string map cannot fail, so its
// error is dropped.
func accessTokensBody(repositories []string, permissions map[string]string) []byte {
	encoded, _ := json.Marshal(githubAccessTokensBody{Repositories: repositories, Permissions: permissions})
	return encoded
}

// repositoriesOf is the names of the scope's repositories of account, a lowercase login, as
// GitHub's access_tokens body takes them, without the owner: the body is sent to that account's
// installation, which knows its repositories by name alone. It is nil for a scope of every
// repository, and empty for an account the scope names no repository of (refusal refuses that).
func (s *GitHubScope) repositoriesOf(account string) []string {
	if s.Repositories == nil {
		return nil
	}
	names := make([]string, 0, len(s.Repositories))
	for _, entry := range s.Repositories {
		if name, ok := repositoryOf(entry, account); ok {
			names = append(names, name)
		}
	}
	return names
}

// repositoryOf reads one entry of GitHubScope.Repositories, "account/name", as the name of a
// repository of account, and false for an entry of any other account.
func repositoryOf(entry, account string) (string, bool) {
	owner, name, ok := githubname.SplitEntry(entry)
	return name, ok && owner == account
}

// permissionWords is permissions as one phrase of a refusal, "contents: read, issues: write", in
// sorted order. It holds nothing but the profile's own words.
func permissionWords(permissions map[string]string) string {
	words := make([]string, 0, len(permissions))
	for _, permission := range slices.Sorted(maps.Keys(permissions)) {
		words = append(words, permission+": "+permissions[permission])
	}
	return strings.Join(words, ", ")
}

// refusal is the scope's own refusal, before anything is asked of GitHub: a scope that names
// repositories, of which an account in effect holds none, is refused naming that account, since
// that account's token would name no repository and so reach every one its installation does.
// A value-token scope of more than one account is the caller's to refuse, where it can tell the
// session to name one with --target (requests' gitHubScope, the one place that rule is written):
// every scope the broker mints is built there, so the rule is not written a second time here.
// Mint still releases no bare token of more than one installation (ErrMintSeveralInstallations).
func (s *GitHubScope) refusal(appID string) error {
	if s.Repositories == nil {
		return nil
	}
	for _, account := range s.Accounts {
		holds := func(entry string) bool {
			_, ok := repositoryOf(entry, account)
			return ok
		}
		if !slices.ContainsFunc(s.Repositories, holds) {
			return fmt.Errorf("%w: github app %s: the scope names repositories (%s), and none of %s, which is in effect", ErrMintNarrowingRefused, appID, strings.Join(s.Repositories, ", "), account)
		}
	}
	return nil
}

// githubRepositoryAnswerBound is more than any one repository object GitHub's access_tokens answer
// can hold: measured objects are 4.9 to 5.3 KB, and a 100-character name repeated in every URL, a
// 350-character description escaped six bytes a character and a 39-character login repeated in
// the owner's URLs add under 10 KB more.
const githubRepositoryAnswerBound = 64 << 10

// accessTokensResponseLimit caps what Mint reads of a token answer, which names every repository
// a token of named repositories reaches: the common cap plus githubRepositoryAnswerBound for each
// of githubname.MaxNarrowedRepositories. GitHub has minted the token by the time the answer
// arrives, and an answer read in part cannot be released, and its revoke is sent only where the
// part read names the token (giveBackUnusable), so the cap admits whole every answer a scope
// within the maximum can get.
const accessTokensResponseLimit = mintResponseLimit + githubname.MaxNarrowedRepositories*githubRepositoryAnswerBound

// refusal is err, GitHub's answer to the token request for owner, unless it is the 422 GitHub
// gives a token request it cannot serve: that is the caller's scope (ErrMintNarrowingRefused),
// named by what it likely got wrong, the repositories it names or else the permissions it asks
// for (asked), since GitHub's own text is never quoted. A 422 that is a rate limit is no verdict
// on the scope, and stays the upstream's.
func refusal(err error, appID, owner string, repositories []string, asked map[string]string) error {
	var status *mintStatusError
	if !errors.As(err, &status) || status.code != http.StatusUnprocessableEntity || status.rateLimited {
		return err
	}
	cause := fmt.Sprintf("a permission it asks for (%s) that the installation does not hold", permissionWords(asked))
	if len(repositories) > 0 {
		cause = fmt.Sprintf("a repository it names (%s) that the installation does not reach, such as a misspelled name", strings.Join(repositories, ", "))
	}
	return withAttempts(fmt.Errorf("%w: github app %s: GitHub answered HTTP 422 to the profile's token for %s: likely %s", ErrMintNarrowingRefused, appID, owner, cause), err)
}

// heldBy checks that token, as GitHub describes it, holds no more than its request asked: named
// permissions, each one the request named (asked) at no level above the one it named; and, for a
// request naming repositories, a selection of named repositories, each one it named (GitHub names
// them in its own case). It accepts no permission unasked, metadata at read among them: GitHub
// grants that with every installation token, so the profiles file refuses a GitHub profile that
// does not name it (policy.ParseProfiles), and a token holding it for a request that does not is
// past the request like any other. GitHub applies the access_tokens body and refuses what it
// cannot grant, so a token past it means something between the broker and GitHub dropped or
// widened the body; refusing it keeps the scope the profile states true by construction. Its
// errors name the rule the answer failed and never a value the answer holds, which an upstream
// that is not GitHub can fill with what the request carried.
func heldBy(token githubInstallationToken, repositories []string, asked map[string]string) error {
	if len(token.Permissions) == 0 {
		return errors.New("GitHub's token names no permissions, so it may hold more than its request asked")
	}
	for _, permission := range slices.Sorted(maps.Keys(token.Permissions)) {
		level := token.Permissions[permission]
		want, named := asked[permission]
		if !named {
			return errors.New("GitHub's token holds a permission the request did not name")
		}
		if githubname.LevelRank(level) == 0 || githubname.LevelRank(level) > githubname.LevelRank(want) {
			return errors.New("GitHub's token holds a permission at a level past the request")
		}
	}
	if len(repositories) == 0 {
		return nil
	}
	if token.RepositorySelection != "selected" {
		return errors.New(`GitHub's token has a repository selection other than "selected", so it may reach more than the request names`)
	}
	if len(token.Repositories) == 0 {
		return errors.New("GitHub's token names no repositories, so it may reach more than the request names")
	}
	for _, repository := range token.Repositories {
		if !slices.ContainsFunc(repositories, func(name string) bool { return strings.EqualFold(name, repository.Name) }) {
			return errors.New("GitHub's token reaches a repository the request does not name")
		}
	}
	return nil
}

// revokeTimeout bounds the revoke of a token Mint minted and will not release.
const revokeTimeout = 10 * time.Second

// revokedWiderMessage is logged, at WARN, when GitHub does not confirm the revoke of a profile's
// token it minted wider than asked, followed by app=, installation=, expires_at= (when the token
// lapses at GitHub without the revoke) and error=, which never holds the token.
const revokedWiderMessage = "broker: GitHub did not revoke a narrowed token it minted wider than asked; it lapses at its expiry"

// revokedCheckMessage is logged, at WARN, when GitHub does not confirm the revoke of a token a
// check minted — the caller's context ending first is the likeliest cause — followed by app=,
// installation=, expires_at= (when the token lapses at GitHub without the revoke) and error=,
// which never holds the token. It is a line of its own rather than revokedWiderMessage because
// that one names a fault a check usually does not have: a check revokes every token it mints,
// nearly always one GitHub minted exactly as asked, and its reader would go looking at the
// profile for nothing.
const revokedCheckMessage = "broker: GitHub did not revoke a token minted for a check; it lapses at its expiry"

// revokedUnusableMessage is logged, at WARN, when GitHub does not confirm the revoke of a token it
// minted whose answer Mint could not use — an answer cut off part of the way, one past its cap,
// one that does not decode, or one with no expiry — followed by app=, installation= and error=,
// which never holds the token. Nobody got the token, by a check or by a release, and GitHub
// honours it until it lapses.
const revokedUnusableMessage = "broker: GitHub did not revoke a token it minted whose answer the broker could not use; it lapses at its expiry"

// unrevokableMessage is logged, at WARN, when GitHub answered a token request 201, so it minted a
// token, and the answer the broker holds does not name it - a whole answer with no token, or the
// part of a cut-off one that arrived before the token - followed by app=, installation= and
// error=. Nothing can revoke that token, so it stays live at GitHub, held by nobody, until it
// lapses within the hour GitHub gives an installation token.
const unrevokableMessage = "broker: GitHub minted a token the broker cannot revoke, since the answer it holds does not name it; that token stays live until it lapses at its expiry"

// revokedUnreleasedMessage is logged, at WARN, when a release that minted a token hands it to
// nobody - because it failed at a later installation (followed by app=), or, through GiveBack
// (followed by name=), because it failed after that name, or minted it for a check that no proxy
// took or spent - and GitHub does not confirm the revoke of that token, followed by
// installation=, expires_at= and error=, which never holds the token. The token of a
// value-token profile behind the airlock is its scope's, which the broker keeps for every release
// of the scope (requests' scope tokens), and is handed to GiveBack only when no other release
// holds it: a mint a reread dropped while it ran, which no other release took.
const revokedUnreleasedMessage = "broker: GitHub did not revoke a token a release minted and handed to nobody; it lapses at its expiry"

// revokeInstallationToken asks GitHub to revoke token, as the token itself
// (DELETE /installation/token), for a token Mint minted and will not release, retried as the
// mint's other calls are and from the same wait budget, or made once for a give-back (startOnce).
// It runs to its own bound even once ctx ends, since GitHub honours an unreleased token for an
// hour otherwise. A 401 or a 404 to an attempt after the first answers nil, since an earlier
// attempt may have revoked the token and lost its answer; one to the first attempt stays a
// refusal, since nothing in this revoke can have revoked a token minted moments before.
func (m GitHubApp) revokeInstallationToken(ctx context.Context, mint *mintRetry, token string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeTimeout)
	defer cancel()
	return m.revokeToken(ctx, mint, token)
}

// revokeToken is that same revoke under ctx as it is given, retried from the same wait budget,
// and nothing else. A check's revoke of a token GitHub answered whole calls it with the caller's
// own context (Mint): that caller is waiting on the check's answer inside a budget it bounds, and a
// revoke that outlived the cut context by revokeTimeout for each probe would put the check past
// the 30 s whole-call timeout the agent-secrets client gives every call
// (leasetime.RenewClientTimeout). A release's revoke runs after its caller may be gone, so it
// keeps the detached bound revokeInstallationToken gives it, and so does the give-back of a token
// whose answer a check could not use (giveBackUnusable): the check's bound is the likeliest thing
// to have cut that answer off, and no mint starts after that bound, so at most one such give-back
// runs past it.
func (m GitHubApp) revokeToken(ctx context.Context, mint *mintRetry, token string) error {
	const what = "revoke GitHub App installation token"
	request, err := githubRequest(ctx, http.MethodDelete, m.base()+"/installation/token", token, nil)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrMintUpstream, what, err)
	}
	_, err = mintCall(mint, m.HTTP, request, what, "GitHub", http.StatusNoContent, mintResponseLimit, true, nil)
	// GitHub answers a request made as a token it has revoked 401, and one made as a token it no
	// longer knows 404. Nothing in this revoke can have revoked a token minted moments before, so
	// either status at the first attempt is GitHub refusing the request, and stays the refusal
	// Mint logs revokedWiderMessage for. At a later attempt either may follow an earlier attempt
	// that revoked the token and lost its answer, past mintAttemptTimeout or on a connection that
	// dropped, so it reads as the revoke done. mintCall's error is its last attempt's alone, so an
	// earlier attempt that was a rate limit, which revoked nothing, cannot be told apart from that
	// and reads the same. A rate limit itself is no verdict on the token at any attempt.
	var status *mintStatusError
	if MintAttempts(err) > 1 && errors.As(err, &status) && !status.rateLimited &&
		(status.code == http.StatusUnauthorized || status.code == http.StatusNotFound) {
		return nil
	}
	return err
}

// giveBackHook is the mintCall hook a token request passes (mintCall's answered): each attempt
// whose answer came with GitHub's 201 but could not be read whole, cut off part of the way or past
// accessTokensResponseLimit, minted a token this call will never hold, and the hook gives it back
// before the request is sent again or the call answers (giveBackUnusable).
func (m GitHubApp) giveBackHook(ctx context.Context, mint *mintRetry, appID string, installationID int64) func([]byte, error) {
	return func(part []byte, err error) {
		m.giveBackUnusable(ctx, mint, appID, installationID, answeredToken(part), err)
	}
}

// answeredToken is the token a 201 answer to a token request names, read from as much of that
// answer as arrived, and "" where that part does not name one whole: the "token" member of the
// top-level object, which GitHub writes first, read token by token so an answer cut off after it,
// or carrying a member that does not decode after it, still gives it up. It quotes nothing.
func answeredToken(payload []byte) string {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	if open, err := decoder.Token(); err != nil || open != json.Delim('{') {
		return ""
	}
	for {
		key, err := decoder.Token()
		name, isKey := key.(string)
		if err != nil || !isKey {
			return ""
		}
		if name == "token" {
			value, err := decoder.Token()
			token, isString := value.(string)
			if err != nil || !isString {
				return ""
			}
			return token
		}
		if skipJSONValue(decoder) != nil {
			return ""
		}
	}
}

// skipJSONValue reads past the one value the decoder is at, however deep it nests.
func skipJSONValue(decoder *json.Decoder) error {
	depth := 0
	for {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		switch token {
		case json.Delim('{'), json.Delim('['):
			depth++
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
		if depth == 0 {
			return nil
		}
	}
}

// giveBackUnusable tries to revoke token, which GitHub minted for a token request whose answer
// Mint could not use, so that it does not stay live at GitHub for nobody. The revoke runs under the
// detached bound a release's revoke has (revokeInstallationToken), for a check as for a release:
// the likeliest reason a check's answer is cut off is the check's own bound, which has then ended
// the caller's context too, and a revoke sent on it would never leave the broker. So a check's
// answer can wait up to revokeTimeout past its bound for this revoke. A revoke GitHub does not
// confirm is logged (revokedUnusableMessage), and the token stays live until it lapses. An answer
// whose part the broker holds does not name its token, "" here, leaves nothing to revoke, and is
// logged as such with why, the error the answer failed with (unrevokableMessage).
func (m GitHubApp) giveBackUnusable(ctx context.Context, mint *mintRetry, appID string, installationID int64, token string, why error) {
	if token == "" {
		slog.Warn(unrevokableMessage, "app", appID, "installation", installationID, "error", why)
		return
	}
	if revokeErr := m.revokeInstallationToken(ctx, mint, token); revokeErr != nil {
		slog.Warn(revokedUnusableMessage, "app", appID, "installation", installationID, "error", revokeErr)
	}
}

// revokeUnreleased tries to revoke, under the detached bound a release's revoke has, every token
// in minted, which a release minted and hands to nobody: one that failed at a later installation
// (Mint), or one whose grant's release failed after this name, or that a release minted for a
// check and no proxy took or spent (GiveBack). A revoke GitHub does not confirm is logged
// (revokedUnreleasedMessage) after named, the key and value that say whose token it was. A check
// holds no token here, having revoked each one at GitHub's answer and blanked it.
func (m GitHubApp) revokeUnreleased(ctx context.Context, mint *mintRetry, minted GitHubInstallationsRelease, named ...any) {
	for _, owner := range slices.Sorted(maps.Keys(minted.Installations)) {
		installation := minted.Installations[owner]
		if installation.Token == "" {
			continue
		}
		if err := m.revokeInstallationToken(ctx, mint, installation.Token); err != nil {
			slog.Warn(revokedUnreleasedMessage, slices.Concat(named, []any{"installation", installation.InstallationID, "expires_at", installation.ExpiresAt, "error", err})...)
		}
	}
}

// GiveBack tries to revoke every installation token in value, a github-app release as Mint
// answered it, which the caller minted for the secret name and hands to nobody
// (requests.Machine.GiveBacks): the broker's release of a grant that failed after this name was
// minted, a value a session's release minted for a check that no pod's proxy took, or one the
// proxy took and never spent. A session's release of a name behind the airlock that needs no such
// check mints nothing, and gives nothing back. The broker hands it no token of a value-token
// profile behind the airlock that other releases hold, since every release of that scope is served
// it; a mint of such a scope that a reread dropped while it ran, and that no other release took, is
// handed over as any unheld value. form is the github.value of the profile the value was minted
// for, which says what the value is, so nothing is read off the value's text: for
// githubname.ValueToken the one account's bare token, for githubname.ValueApp a JSON Web Token
// that cannot be revoked, and otherwise a JSON object of installations. A value that does not
// decode as an installations object names no installation token to revoke.
// Each revoke runs under the detached bound a release's revoke has, whatever ctx does, in one
// attempt (startOnce): nobody waits on it, and a retry would draw on the process-wide budget the
// mints a caller waits on retry from, which a GitHub outage leaves short. A revoke GitHub does not
// confirm is logged with name= (revokedUnreleasedMessage) and leaves its token live until it
// lapses. The revoke is counted under the github-app type (broker_mint_attempts_total).
func (m GitHubApp) GiveBack(ctx context.Context, name, value, form string) {
	m.giveBack(ctx, typeGitHubApp, name, value, form)
}

// GiveBackKMS is GiveBack for a release of a github-app-kms secret, counted under that type. The
// revoke carries the token itself and no App JSON Web Token, so Cloud KMS signs nothing for it.
func (m GitHubApp) GiveBackKMS(ctx context.Context, name, value, form string) {
	m.giveBack(ctx, typeGitHubAppKMS, name, value, form)
}

func (m GitHubApp) giveBack(ctx context.Context, secretType, name, value, form string) {
	var minted GitHubInstallationsRelease
	switch {
	case value == "" || form == githubname.ValueApp:
		return
	case form == githubname.ValueToken:
		minted.Installations = map[string]GitHubInstallationRelease{"": {Token: value}}
	case json.Unmarshal([]byte(value), &minted) != nil:
		return
	}
	m.revokeUnreleased(ctx, m.Retry.startOnce(secretType), minted, "name", name)
}

// installationMint is one installation a release mints for: the installation, its account as
// GitHub names it and as the scope names it (lowercased), the names of the scope's repositories
// of that account (nil for every repository), and what the cut asks of it and leaves out.
type installationMint struct {
	installation   githubInstallation
	owner, account string
	repositories   []string
	asked          map[string]string
	leftOut        []string
}

// Mint returns a token and expiry for every installation of the App in req.Value that is not
// suspended and whose account the profile's scope (req.GitHub) names, compared without regard to
// case, and, as the whole release's expiry, the earliest of those installations' own: the first
// of its tokens to stop working is when the release stops being wholly usable. It leaves out an
// installation on any other account without asking GitHub for its token: a public App can be
// installed by anyone, and a release must not carry a token for an outsider's account. It also
// leaves out a record with no positive installation id, which names no installation a token can be
// asked for.
//
// Each token request names the profile's permissions cut to what that installation holds (cut),
// so GitHub never grants a permission the request did not name, and the scope's repositories of
// that installation's account alone, by name, as GitHub's body takes them (repositoriesOf); the
// release names each entry the cut left out (Minted.LeftOut) and, in either value form, the
// installation each account's token is of (Minted.Scopes). A cut that leaves no permission, or
// metadata alone of a profile that names more (emptyCut), refuses the release (ErrMintEmptyCut)
// before any token request, for every account, since GitHub answers a request naming none with
// every permission the installation holds, and a token of metadata alone does nothing the
// profile is for. Mint releases a token only when GitHub's answer holds no more than the request
// asked (heldBy), for every profile; a token it refuses so it revokes at GitHub first, and it
// sends GitHub the revoke of a token it minted and will not hand over: one GitHub answered in a
// form it cannot use (giveBackUnusable), and on a failed release the tokens of the installations
// it minted for before the failure (revokeUnreleased). A revoke GitHub does not confirm is
// logged, and its token stays live until it lapses. The release is today's JSON of
// installations, or, for a value-token profile, the bare token of its one account (the caller
// holds such a scope to one account, requests' gitHubScope), which is refused
// (ErrMintSeveralInstallations, inside ErrMintNarrowingRefused) before any token request where
// the scope reaches more than one installation, as the App's installations on one account under
// logins that differ only in case do: a token minted for each would leave all but the one
// released live with nobody holding them.
//
// With req.Check an installation-token scope makes the release's calls in the same order, but
// does not retry a token request that was sent and got no answer (installationToken). It revokes
// each token GitHub answers with the moment it has it, and answers Minted{} with the error the
// release would have answered, nil where it would have succeeded.
//
// A scope whose value is app releases the App's signed JSON Web Token with its expiry, with or
// without req.Check. It asks GitHub for nothing and mints no installation tokens.
//
// Every other scope mints from the App's installations listing, every page of which it lists for
// itself, but where req.Listed holds the listing its release's Metadata read from GitHub for this
// same release, which it mints from instead: so one release lists the App's installations once.
//
// A request with no scope is a programming error in the broker, refused before GitHub is asked
// anything. The value is the JSON object stored in the secret, decoded by ParseValue before
// anything else, so a value it refuses is refused as the stored value even when the scope is
// refused too; it is never part of an error. Every call it makes is retried under m.Retry, all of
// them waiting from the one wait budget this mint starts, but for a check's token request that
// was sent and got no answer, which is not sent again. Every error wraps one of
// ErrMintStoredValue, ErrMintRefused, ErrMintNarrowingRefused or ErrMintUpstream; the refusal of
// an App with no installation on the scope's accounts also wraps ErrMintNoInstallation, which is
// inside ErrMintRefused, and an empty cut ErrMintEmptyCut, which is inside ErrMintNarrowingRefused;
// the broker's check before an approval reads both.
func (m GitHubApp) Mint(ctx context.Context, req MintRequest) (Minted, error) {
	scope, secret, err := m.appOf(req)
	if err != nil {
		return Minted{}, err
	}
	// Mint signs its own JWT, at its own clock's now: ParseValue has signed one with this key
	// already, so this signature fails only where that one would have, and as the same class.
	signedAt := m.now()
	jwt, err := githubappjwt.Sign(secret.AppID, secret.Key, signedAt)
	if err != nil {
		return Minted{}, fmt.Errorf("%w: sign GitHub App JWT: %w", ErrMintStoredValue, err)
	}
	if scope.Value == githubname.ValueApp {
		return Minted{Value: jwt, Expires: githubappjwt.Expires(signedAt)}, nil
	}
	return m.mintInstallations(ctx, req, m.Retry.start(req.Type), secret.AppID, &appJWT{token: jwt})
}

var errMintNoScope = fmt.Errorf("%w: a github app mint needs the profile's scope it mints", ErrMintRefused)

// MintKMS is Mint for a github-app-kms secret, whose value names the App and the Cloud KMS key
// version that holds its key: each JSON Web Token it carries to GitHub is one Cloud KMS signed
// with that version (kmsJWT), reused for up to eight minutes, and GitHub's 401 to a reused one has
// one new token signed and the call sent again (appJWT.renewed). A secret the deployment does not
// bind to that version is refused as ErrMintNotBound before anything is signed (boundKeyVersion).
// A release whose signature Cloud KMS refuses, fails or does not give in time fails as
// ErrMintUpstream, naming Cloud KMS and the key version, and asks GitHub nothing: the minter holds
// no key, and the value none either (parseGitHubAppKMS). A scope whose value is app is refused
// before anything is signed, since no App JSON Web Token leaves the broker; the policy refuses such
// a profile too (blockTypeMismatch). Everything after the token is Mint's (mintInstallations).
func (m GitHubApp) MintKMS(ctx context.Context, req MintRequest) (Minted, error) {
	_, secret, err := m.kmsAppOf(req)
	if err != nil {
		return Minted{}, err
	}
	mint := m.Retry.start(req.Type)
	jwt, err := m.kmsJWT(ctx, mint, req.Source, secret)
	if err != nil {
		return Minted{}, err
	}
	return m.mintInstallations(ctx, req, mint, secret.AppID, jwt)
}

// kmsAppOf is the opening MintKMS and MetadataKMS share, including the deployment's binding
// check before either uses an App's listing or asks Cloud KMS to sign for it.
func (m GitHubApp) kmsAppOf(req MintRequest) (*GitHubScope, GitHubAppKMSValue, error) {
	scope := req.GitHub
	if scope == nil {
		return nil, GitHubAppKMSValue{}, errMintNoScope
	}
	parsed, err := ParseValue(typeGitHubAppKMS, req.Value)
	if err != nil {
		return nil, GitHubAppKMSValue{}, err
	}
	secret := parsed.GitHubAppKMS
	if scope.Value == githubname.ValueApp {
		return nil, GitHubAppKMSValue{}, fmt.Errorf("%w: github app %s: its key is in Cloud KMS, and no App JSON Web Token leaves the broker", ErrMintRefused, secret.AppID)
	}
	if err := scope.refusal(secret.AppID); err != nil {
		return nil, GitHubAppKMSValue{}, err
	}
	if m.KMS == nil {
		return nil, GitHubAppKMSValue{}, fmt.Errorf("%w: github app %s: this broker signs with no Cloud KMS", ErrMintRefused, secret.AppID)
	}
	if err := m.boundKeyVersion(req.Source, secret); err != nil {
		return nil, GitHubAppKMSValue{}, err
	}
	return scope, secret, nil
}

// mintInstallations is the release Mint and MintKMS make of App appID's installation tokens for
// req's scope, every call of it carrying jwt and retried under mint, as Mint describes it.
func (m GitHubApp) mintInstallations(ctx context.Context, req MintRequest, mint *mintRetry, appID string, jwt *appJWT) (_ Minted, err error) {
	scope := req.GitHub
	installations, listed := req.Listed.of(appID)
	if !listed {
		installations, err = m.installations(ctx, mint, jwt.token)
		if again, renewErr := jwt.renewed(ctx, err); renewErr != nil {
			return Minted{}, renewErr
		} else if again {
			installations, err = m.installations(ctx, mint, jwt.token)
		}
	}
	if err != nil {
		return Minted{}, err
	}
	each, err := selectInstallations(appID, scope, installations)
	if err != nil {
		return Minted{}, err
	}
	minted := GitHubInstallationsRelease{Installations: make(map[string]GitHubInstallationRelease, len(each))}
	// A release that fails at an installation after minting for an earlier one hands over none of
	// its tokens, so it gives back every one it holds before it answers (revokeUnreleased).
	defer func() {
		if err != nil {
			m.revokeUnreleased(ctx, mint, minted, "app", appID)
		}
	}()
	// expires is the earliest expiry of the installations minted so far, zero until the first.
	var expires time.Time
	for _, one := range each {
		body := accessTokensBody(one.repositories, one.asked)
		token, err := m.installationToken(ctx, mint, jwt.token, appID, one.installation.ID, body, req.Check)
		if again, renewErr := jwt.renewed(ctx, err); renewErr != nil {
			err = renewErr
		} else if again {
			token, err = m.installationToken(ctx, mint, jwt.token, appID, one.installation.ID, body, req.Check)
		}
		if err != nil {
			// installationToken has given back to GitHub any token it minted in an answer this
			// mint cannot use (giveBackUnusable).
			return Minted{}, refusal(err, appID, one.owner, one.repositories, one.asked)
		}
		if req.Check {
			// A check releases nothing, so the token goes back to GitHub the moment GitHub
			// answers with it: before heldBy judges it, since a check revokes what heldBy accepts
			// as readily as what it refuses, and under the caller's own context (revokeToken),
			// which is waiting on this answer. Blanking it leaves no token held past this point;
			// heldBy reads what GitHub says the token holds and never the token itself, so the
			// verdict below is still the one the release would get.
			if revokeErr := m.revokeToken(ctx, mint, token.Token); revokeErr != nil {
				slog.Warn(revokedCheckMessage, "app", appID, "installation", one.installation.ID, "expires_at", token.ExpiresAt, "error", revokeErr)
			}
			token.Token = ""
		}
		if err := heldBy(token, one.repositories, one.asked); err != nil {
			if !req.Check {
				// A check revoked this token already, and holds none to revoke here.
				if revokeErr := m.revokeInstallationToken(ctx, mint, token.Token); revokeErr != nil {
					slog.Warn(revokedWiderMessage, "app", appID, "installation", one.installation.ID, "expires_at", token.ExpiresAt, "error", revokeErr)
				}
			}
			return Minted{}, fmt.Errorf("%w: github app %s: installation %d: %w", ErrMintUpstream, appID, one.installation.ID, err)
		}
		minted.Installations[one.owner] = GitHubInstallationRelease{
			InstallationID: one.installation.ID,
			Token:          token.Token,
			ExpiresAt:      token.ExpiresAt,
		}
		// An answer that carried no expires_at leaves the token's zero, which says nothing about
		// when it ends and so never becomes the release's expiry.
		if !token.ExpiresAt.IsZero() && (expires.IsZero() || token.ExpiresAt.Before(expires)) {
			expires = token.ExpiresAt
		}
	}
	if req.Check {
		// Every token this check minted is revoked and none is held, so there is nothing to
		// encode and the answer is the verdict alone: the release this check stood for would
		// have succeeded. Marshalling a map of strings and times cannot fail, so the encode
		// below holds no verdict a check could miss by returning here.
		return Minted{}, nil
	}
	accounts, leftOut := accountsOf(each)
	if scope.Value == githubname.ValueToken {
		// The check above has refused a value-token scope of more than one installation, so the
		// one installation minted is the release.
		return Minted{Value: minted.Installations[each[0].owner].Token, Expires: expires, Accounts: accounts, LeftOut: leftOut, Installations: installationsOf(each), Scopes: scopesOf(each)}, nil
	}
	encoded, err := minted.Encode()
	if err != nil {
		return Minted{}, fmt.Errorf("%w: encode GitHub App installations: %w", ErrMintUpstream, err)
	}
	return Minted{Value: encoded, Expires: expires, Accounts: accounts, LeftOut: leftOut, Installations: installationsOf(each), Scopes: scopesOf(each)}, nil
}

// selectInstallations is each installation of installations, an App's listing, that a release of
// scope mints for, with what the cut asks of it and leaves out, in the listing's order: the rules
// Mint and Metadata share, so the slots a session's release hands placeholders for are the ones
// the proxy's mint fills. Every installation's cut is made before anything is asked of GitHub, so
// an empty one refuses the release before any token is asked for, rather than after a token the
// release would then hand to nobody. Its refusals are an empty cut (ErrMintEmptyCut), no
// installation on any account in effect (ErrMintNoInstallation) and a value-token scope that
// reaches more than one installation (ErrMintSeveralInstallations).
func selectInstallations(appID string, scope *GitHubScope, installations []githubInstallation) ([]installationMint, error) {
	var each []installationMint
	for _, installation := range installations {
		owner, usable := usableInstallation(installation)
		account := strings.ToLower(owner)
		if !usable || !slices.Contains(scope.Accounts, account) {
			continue
		}
		asked, leftOut := cut(scope.Permissions, installation.Permissions)
		if emptyCut(scope.Permissions, asked) {
			return nil, fmt.Errorf("%w: github app %s: its installation on %s holds none of %s", ErrMintEmptyCut, appID, owner, permissionWords(lacked(scope.Permissions, asked)))
		}
		each = append(each, installationMint{installation: installation, owner: owner, account: account, repositories: scope.repositoriesOf(account), asked: asked, leftOut: leftOut})
	}
	if len(each) == 0 {
		// ErrMintNoInstallation, not the ErrMintRefused it wraps: this is one of the two refusals
		// the broker's check refuses a request for, and it is told apart from every other 4xx by
		// this sentinel alone.
		return nil, fmt.Errorf("%w: github app %s has no installation on %s", ErrMintNoInstallation, appID, strings.Join(scope.Accounts, " or "))
	}
	if scope.Value == githubname.ValueToken && len(each) > 1 {
		// The caller holds a value-token scope to one account (requests' gitHubScope), so these
		// are that account's installations, whose logins differ only in case: the release hands
		// over one bare token, and minting each would leave the others live with nobody holding
		// them. A scope of several accounts that came here anyway is refused the same way.
		owners := make([]string, 0, len(each))
		for _, one := range each {
			owners = append(owners, fmt.Sprintf("%s (installation %d)", one.owner, one.installation.ID))
		}
		return nil, fmt.Errorf("%w: github app %s: its installations on %s: %s", ErrMintSeveralInstallations, appID, each[0].account, strings.Join(owners, ", "))
	}
	return each, nil
}

// usableInstallation is the account installation is on, as GitHub names it, and whether a token
// can be asked of it at all. A suspended installation is not usable, since GitHub refuses its
// token. Nor is a record with no positive id: JSON decoding leaves a missing or null id 0, which
// names no installation GitHub mints for, so the record is left out rather than failing the
// release before a valid one is reached. Nor is an account with neither a login nor a slug,
// which names nothing a scope can name.
func usableInstallation(installation githubInstallation) (owner string, usable bool) {
	owner = cmp.Or(installation.Account.Login, installation.Account.Slug)
	return owner, installation.SuspendedAt == nil && installation.ID > 0 && owner != ""
}

// missesAnAccount reports whether installations, an App's listing, holds no usable installation
// on some account scope names: the target miss a held listing is read again for (Metadata).
func missesAnAccount(scope *GitHubScope, installations []githubInstallation) bool {
	listed := make(map[string]bool, len(installations))
	for _, installation := range installations {
		if owner, usable := usableInstallation(installation); usable {
			listed[strings.ToLower(owner)] = true
		}
	}
	for _, account := range scope.Accounts {
		if !listed[account] {
			return true
		}
	}
	return false
}

// installationsOf is the identity of each installation of each, in account order and then by id.
func installationsOf(each []installationMint) []Installation {
	installed := make([]Installation, 0, len(each))
	for _, one := range each {
		installed = append(installed, Installation{Account: one.owner, ID: one.installation.ID})
	}
	return sortedInstallations(installed)
}

// sortedInstallations is installed sorted in place in account order, compared without regard to
// case, and then by id.
func sortedInstallations(installed []Installation) []Installation {
	slices.SortFunc(installed, func(a, b Installation) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.Account), strings.ToLower(b.Account)), cmp.Compare(a.ID, b.ID))
	})
	return installed
}

// accountsOf is every account each is of, lowercased, sorted and each once, since installations
// whose logins differ only in case are of one account; and, for each of them, every entry its cut
// left out, nil where no cut left anything out (Minted.Accounts and Minted.LeftOut).
func accountsOf(each []installationMint) ([]string, map[string][]string) {
	var accounts []string
	var leftOut map[string][]string
	for _, one := range each {
		accounts = append(accounts, one.account)
		if len(one.leftOut) > 0 {
			if leftOut == nil {
				leftOut = map[string][]string{}
			}
			leftOut[one.account] = one.leftOut
		}
	}
	slices.Sort(accounts)
	return slices.Compact(accounts), leftOut
}

// scopesOf is, by each account each is of, lowercased, the installation that account's token is
// of (Minted.Scopes).
func scopesOf(each []installationMint) map[string]TokenScope {
	scopes := make(map[string]TokenScope, len(each))
	for _, one := range each {
		scopes[one.account] = TokenScope{Account: one.account, InstallationID: one.installation.ID}
	}
	return scopes
}

// appOf is the opening Mint and Metadata share: req's scope and the App its stored value holds,
// after every refusal either makes before it signs anything or asks GitHub anything - a request
// with no scope, a stored value ParseValue refuses, and the scope's own refusal
// (GitHubScope.refusal).
func (m GitHubApp) appOf(req MintRequest) (*GitHubScope, GitHubAppValue, error) {
	scope := req.GitHub
	if scope == nil {
		// A programming error in the broker: every github-app name it serves is a profile's, and
		// the release builds the profile's scope (requests' mintRequest). ErrMintRefused is the
		// class for a release the minter itself refuses before any upstream is asked, as it is
		// for the Azure login that is not human tier; ErrMintUpstream would send an operator to
		// GitHub's status and the broker's egress, which this fault has nothing to do with, and
		// ErrMintStoredValue would blame the secret's owner for code the broker holds. It is not
		// ErrMintNoInstallation, so the check reads it as trouble and lets the request through,
		// which is right: the broker's own code is at fault and the caller's scope is not.
		return nil, GitHubAppValue{}, errMintNoScope
	}
	parsed, err := ParseValue(typeGitHubApp, req.Value)
	if err != nil {
		return nil, GitHubAppValue{}, err
	}
	if err := scope.refusal(parsed.GitHubApp.AppID); err != nil {
		return nil, GitHubAppValue{}, err
	}
	return scope, parsed.GitHubApp, nil
}

// now is the moment on this minter's clock: m.Now, else the wall clock.
func (m GitHubApp) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

// Metadata is what Mint would mint for req, without minting it: the installations Mint would mint
// a token of, their accounts and what each cut leaves out, selected by Mint's own rules
// (selectInstallations) from the App's installations listing. It makes every refusal Mint makes
// before a token request - the stored value, the scope's own refusal, an empty cut, no
// installation on any account in effect, a suspended installation or one with no id or no
// account left out, more than one installation for a value-token scope - and asks GitHub for no
// token.
//
// The listing is the one m.Listings holds while it is younger than InstallationListingLife.
// Where none is held, where it is that old, or where it holds no usable installation on an
// account the scope names, Metadata lists the App's installations again, as Mint lists them,
// every page of them, and holds that listing in its place. So a miss is read again once and
// answered from what GitHub says now. A listing it made is answered too (Metadata.Listed), so the
// mint its release makes after it (CheckMints) lists nothing again.
//
// A scope whose value is app answers no installation and asks GitHub nothing: the App's JSON Web
// Token is one string the airlock's proxy signs for itself. A scope that names repositories
// answers CheckMints, since GitHub says whether an installation reaches a repository only to a
// token request; its caller mints once instead, and hands on the token it minted.
func (m GitHubApp) Metadata(ctx context.Context, req MintRequest) (Metadata, error) {
	scope, secret, err := m.appOf(req)
	if err != nil {
		return Metadata{}, err
	}
	if scope.Value == githubname.ValueApp {
		return Metadata{}, nil
	}
	return m.installationMetadata(ctx, scope, secret.AppID, func(ctx context.Context, _ *mintRetry) (*appJWT, error) {
		jwt, err := githubappjwt.Sign(secret.AppID, secret.Key, m.now())
		if err != nil {
			return nil, fmt.Errorf("%w: sign GitHub App JWT: %w", ErrMintStoredValue, err)
		}
		return &appJWT{token: jwt}, nil
	})
}

// MetadataKMS is Metadata for a github-app-kms secret. It checks the deployment's binding even
// when an App's listing is held, and signs with Cloud KMS only when it must read that listing.
// A reused App token GitHub refuses is renewed as MintKMS renews it.
func (m GitHubApp) MetadataKMS(ctx context.Context, req MintRequest) (Metadata, error) {
	scope, secret, err := m.kmsAppOf(req)
	if err != nil {
		return Metadata{}, err
	}
	return m.installationMetadata(ctx, scope, secret.AppID, func(ctx context.Context, mint *mintRetry) (*appJWT, error) {
		return m.kmsJWT(ctx, mint, req.Source, secret)
	})
}

// installationMetadata is the installation metadata and listing reuse Metadata and MetadataKMS
// share. sign is called only for a listing the held metadata cannot answer.
func (m GitHubApp) installationMetadata(ctx context.Context, scope *GitHubScope, appID string, sign func(context.Context, *mintRetry) (*appJWT, error)) (Metadata, error) {
	read := m.now()
	installations, held := m.Listings.held(appID, read)
	var listed *InstallationListing
	if !held || missesAnAccount(scope, installations) {
		// Retried as a mint's calls are, and counted in no mint attempt: a listing mints nothing.
		mint := m.Retry.startUncounted()
		jwt, err := sign(ctx, mint)
		if err != nil {
			return Metadata{}, err
		}
		installations, err = m.installations(ctx, mint, jwt.token)
		if again, renewErr := jwt.renewed(ctx, err); renewErr != nil {
			return Metadata{}, renewErr
		} else if again {
			installations, err = m.installations(ctx, mint, jwt.token)
		}
		if err != nil {
			return Metadata{}, err
		}
		m.Listings.keep(appID, read, installations)
		listed = &InstallationListing{appID: appID, installations: installations}
	}
	each, err := selectInstallations(appID, scope, installations)
	if err != nil {
		return Metadata{}, err
	}
	accounts, leftOut := accountsOf(each)
	return Metadata{
		Installations: installationsOf(each),
		Accounts:      accounts,
		LeftOut:       leftOut,
		CheckMints:    len(scope.Repositories) > 0,
		Listed:        listed,
	}, nil
}

func (m GitHubApp) base() string {
	return cmp.Or(strings.TrimSuffix(m.Base, "/"), githubAPIBase)
}

// TokenLive asks GitHub whether the installation token token still works, with the cheapest call
// such a token can make, GET /installation/repositories?per_page=1: true for 200, false for 401
// (GitHub ended the token: its installation was removed, or uninstalled and installed again), and
// an error for any other answer or none, which says nothing either way. One attempt, under ctx's
// bound: the broker asks it only once GitHub has refused the token a call carried. It sends with
// m.HTTP, or with ownClient, the client every mint call of a nil HTTP sends with (mintCall), so the
// check reaches GitHub as the mint it checks did.
func (m GitHubApp) TokenLive(ctx context.Context, token string) (bool, error) {
	request, err := githubRequest(ctx, http.MethodGet, m.base()+"/installation/repositories?per_page=1", token, nil)
	if err != nil {
		return false, err
	}
	answer, err := cmp.Or(m.HTTP, ownClient).Do(request)
	if err != nil {
		return false, fmt.Errorf("ask GitHub whether an installation token works: %w", err)
	}
	defer answer.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(answer.Body, mintResponseLimit))
	switch answer.StatusCode {
	case http.StatusOK:
		return true, nil
	case http.StatusUnauthorized:
		return false, nil
	}
	return false, fmt.Errorf("ask GitHub whether an installation token works: GitHub answered %d", answer.StatusCode)
}

func githubRequest(ctx context.Context, method, target, bearer string, body []byte) (*http.Request, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	request.Header.Set("Accept", "application/vnd.github+json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	return request, nil
}

func (m GitHubApp) installations(ctx context.Context, mint *mintRetry, jwt string) ([]githubInstallation, error) {
	const what = "list GitHub App installations"
	var installations []githubInstallation
	for page := 1; ; page++ {
		request, err := githubRequest(ctx, http.MethodGet, fmt.Sprintf("%s/app/installations?per_page=100&page=%d", m.base(), page), jwt, nil)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrMintUpstream, what, err)
		}
		payload, err := mintCall(mint, m.HTTP, request, what, "GitHub", http.StatusOK, mintResponseLimit, true, nil)
		if err != nil {
			return nil, err
		}
		var entries []githubInstallation
		if json.Unmarshal(payload, &entries) != nil {
			return nil, fmt.Errorf("%w: decode GitHub App installations: not a JSON array of installations", ErrMintUpstream)
		}
		installations = append(installations, entries...)
		if len(entries) < 100 {
			return installations, nil
		}
	}
}

// installationToken asks GitHub for installationID's token, sending body, GitHub's access_tokens
// body, when it is not nil. GitHub has minted a token once it answers 201, so each answer of that
// status this cannot use - cut off part of the way, past its cap, not a JSON object of the token's
// fields, or holding no token or no expiry - has the token it names given back to GitHub
// (giveBackUnusable) before the request is sent again or the failure is answered: mintCall calls
// giveBackHook for an answer it could not read whole, and this gives back one that does not
// decode. check is whether this is a check's request (MintRequest.Check), which is not sent again
// once an attempt was sent and got no answer - any failure with no answer but one known to come
// before a connection, a name that did not resolve, a failed dial, a proxy's refused tunnel or a
// certificate the broker did not trust (mintCall's resendLost, mintAttempt): GitHub may have
// received it whole and minted a token nobody will use, which nothing can name, and sending it
// again would mint another for a verdict alone. An attempt GitHub answered with a failure, a 5xx,
// a 408 or a rate limit, names no token, and a check sends it again as any call is sent again,
// revoking the token a later attempt mints as it revokes every token it gets; so does an attempt
// that failed before a connection, which minted nothing. A release sends each of them again,
// since its caller is waiting for the token itself, and each attempt GitHub served whose answer
// it loses leaves its token live until it lapses. appID names the App in the lines a give-back
// logs.
func (m GitHubApp) installationToken(ctx context.Context, mint *mintRetry, jwt, appID string, installationID int64, body []byte, check bool) (githubInstallationToken, error) {
	const what = "mint GitHub App installation token"
	request, err := githubRequest(ctx, http.MethodPost, m.base()+"/app/installations/"+strconv.FormatInt(installationID, 10)+"/access_tokens", jwt, body)
	if err != nil {
		return githubInstallationToken{}, fmt.Errorf("%w: %s: %w", ErrMintUpstream, what, err)
	}
	payload, err := mintCall(mint, m.HTTP, request, what, "GitHub", http.StatusCreated, accessTokensResponseLimit, !check,
		m.giveBackHook(ctx, mint, appID, installationID))
	if err != nil {
		return githubInstallationToken{}, err
	}
	var token githubInstallationToken
	// encoding/json's syntax errors quote the offending byte, so this decode does not wrap its
	// error: GitHub's token is a secret.
	if json.Unmarshal(payload, &token) != nil {
		err := fmt.Errorf("%w: decode GitHub App installation token: not a JSON object of its fields", ErrMintUpstream)
		m.giveBackUnusable(ctx, mint, appID, installationID, answeredToken(payload), err)
		return githubInstallationToken{}, err
	}
	if token.Token == "" || token.ExpiresAt.IsZero() {
		err := fmt.Errorf("%w: GitHub returned an incomplete installation token", ErrMintUpstream)
		m.giveBackUnusable(ctx, mint, appID, installationID, token.Token, err)
		return githubInstallationToken{}, err
	}
	return token, nil
}
