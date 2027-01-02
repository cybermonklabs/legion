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

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/githubappjwt"
)

const githubAPIBase = "https://" + githubname.APIHost

type GitHubApp struct {
	Base           string
	HTTP           *http.Client
	Now            func() time.Time
	Retry          *Retry
	Listings       *InstallationListings
	KMS            *KMS
	KMSKeyVersions map[string]string
	Log            *slog.Logger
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
		Name     string `json:"name"`
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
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

func emptyCut(profile, asked map[string]string) bool {
	_, kept := asked[githubname.MetadataPermission]
	return len(asked) == 0 || (kept && len(asked) == 1 && len(profile) > 1)
}

func lacked(profile, asked map[string]string) map[string]string {
	left := make(map[string]string, len(profile))
	for permission, level := range profile {
		if _, kept := asked[permission]; !kept {
			left[permission] = level
		}
	}
	return left
}

func accessTokensBody(repositories []string, permissions map[string]string) []byte {
	encoded, _ := json.Marshal(githubAccessTokensBody{Repositories: repositories, Permissions: permissions})
	return encoded
}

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

func repositoryOf(entry, account string) (string, bool) {
	owner, name, ok := githubname.SplitEntry(entry)
	return name, ok && owner == account
}

func permissionWords(permissions map[string]string) string {
	words := make([]string, 0, len(permissions))
	for _, permission := range slices.Sorted(maps.Keys(permissions)) {
		words = append(words, permission+": "+permissions[permission])
	}
	return strings.Join(words, ", ")
}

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

const githubRepositoryAnswerBound = 64 << 10

const accessTokensResponseLimit = mintResponseLimit + githubname.MaxNarrowedRepositories*githubRepositoryAnswerBound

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

const revokeTimeout = 10 * time.Second

const revokedWiderMessage = "broker: GitHub did not revoke a narrowed token it minted wider than asked; it lapses at its expiry"

const revokedCheckMessage = "broker: GitHub did not revoke a token minted for a check; it lapses at its expiry"

const revokedUnusableMessage = "broker: GitHub did not revoke a token it minted whose answer the broker could not use; it lapses at its expiry"

const unrevokableMessage = "broker: GitHub minted a token the broker cannot revoke, since the answer it holds does not name it; that token stays live until it lapses at its expiry"

const revokedUnreleasedMessage = "broker: GitHub did not revoke a token a release minted and handed to nobody; it lapses at its expiry"

func (m GitHubApp) revokeInstallationToken(ctx context.Context, mint *mintRetry, token string, installationID int64) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeTimeout)
	defer cancel()
	return m.revokeToken(ctx, mint, token, installationID)
}

func (m GitHubApp) revokeToken(ctx context.Context, mint *mintRetry, token string, installationID int64) error {
	const what = "revoke GitHub App installation token"
	request, err := githubRequest(ctx, http.MethodDelete, m.base()+"/installation/token", token, nil)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrMintUpstream, what, err)
	}
	_, err = m.gitHubCall(mint, request, what, installationBudget(installationID), http.StatusNoContent, mintResponseLimit, true, nil)
	var status *mintStatusError
	if MintAttempts(err) > 1 && errors.As(err, &status) && !status.rateLimited &&
		(status.code == http.StatusUnauthorized || status.code == http.StatusNotFound) {
		return nil
	}
	return err
}

func (m GitHubApp) giveBackHook(ctx context.Context, mint *mintRetry, appID string, installationID int64) func([]byte, error) {
	return func(part []byte, err error) {
		m.giveBackUnusable(ctx, mint, appID, installationID, answeredToken(part), err)
	}
}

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

func (m GitHubApp) giveBackUnusable(ctx context.Context, mint *mintRetry, appID string, installationID int64, token string, why error) {
	if token == "" {
		m.logger().Warn(unrevokableMessage, "app", appID, "installation", installationID, "error", why)
		return
	}
	if revokeErr := m.revokeInstallationToken(withMintCallLine(ctx, m.logger(), appID, installationID), mint, token, installationID); revokeErr != nil {
		m.logger().Warn(revokedUnusableMessage, "app", appID, "installation", installationID, "error", revokeErr)
	}
}

func (m GitHubApp) revokeUnreleased(ctx context.Context, mint *mintRetry, minted GitHubInstallationsRelease, named ...any) {
	for _, owner := range slices.Sorted(maps.Keys(minted.Installations)) {
		installation := minted.Installations[owner]
		if installation.Token == "" {
			continue
		}
		if err := m.revokeInstallationToken(withMintCallLine(ctx, m.logger(), "", installation.InstallationID), mint, installation.Token, installation.InstallationID); err != nil {
			m.logger().Warn(revokedUnreleasedMessage, slices.Concat(named, []any{"installation", installation.InstallationID, "expires_at", installation.ExpiresAt, "error", err})...)
		}
	}
}

func (m GitHubApp) GiveBack(ctx context.Context, name, value, form string) {
	m.giveBack(ctx, typeGitHubApp, name, value, form)
}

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

type installationMint struct {
	installation   githubInstallation
	owner, account string
	repositories   []string
	asked          map[string]string
	leftOut        []string
}

func (m GitHubApp) Mint(ctx context.Context, req MintRequest) (Minted, error) {
	scope, secret, err := m.appOf(req)
	if err != nil {
		return Minted{}, err
	}
	signedAt := m.now()
	jwt, err := githubappjwt.Sign(secret.AppID, secret.Key, signedAt)
	if err != nil {
		return Minted{}, fmt.Errorf("%w: sign GitHub App JWT: %w", ErrMintStoredValue, err)
	}
	if scope.Value == githubname.ValueApp {
		return Minted{Value: jwt, Expires: githubappjwt.Expires(signedAt)}, nil
	}
	return m.mintInstallations(ctx, req, m.Retry.startApp(req.Type, secret.AppID), secret.AppID, &appJWT{token: jwt})
}

// ErrRepositoryUnreadable is MintRepositoryRead's answer when GitHub answers the token request
// 422: the repository ID is not one the installation can read, and asking again does not change
// it. A 404 is not this error: GitHub gives it for an installation ID the App cannot see, which is
// a fault of the caller's configuration, not of the repository.
var ErrRepositoryUnreadable = errors.New("GitHub reports that the installation cannot read the repository")

// MintRepositoryRead mints a broker-only token for the given installation and numeric repository.
// It also returns the repository's full name as GitHub reports it for that ID. An error wraps
// ErrRepositoryUnreadable when GitHub reports that the installation cannot read that repository.
func (m GitHubApp) MintRepositoryRead(ctx context.Context, source, kind, value, owner string, installation, repository int64) (token, fullName string, err error) {
	if installation <= 0 || repository <= 0 || !githubname.ValidLogin(owner) ||
		(kind != typeGitHubApp && kind != typeGitHubAppKMS) {
		return "", "", ErrAppNotBound
	}
	parsed, err := ParseValue(kind, value)
	if err != nil {
		return "", "", err
	}
	appID := parsed.GitHubApp.AppID
	if kind == typeGitHubAppKMS {
		appID = parsed.GitHubAppKMS.AppID
	}
	jwt, err := m.operationJWT(ctx, source, kind, parsed)
	if err != nil {
		return "", "", err
	}
	permissions := map[string]string{"actions": "read", "contents": "read", "metadata": "read"}
	body, err := json.Marshal(struct {
		Repositories []int64           `json:"repository_ids"`
		Permissions  map[string]string `json:"permissions"`
	}{[]int64{repository}, permissions})
	if err != nil {
		return "", "", err
	}
	m.HTTP = m.withoutRedirects()
	mint := m.Retry.startApp(kind, appID)
	minted, err := m.installationToken(ctx, mint, jwt.token, appID, installation, body, false)
	var status *mintStatusError
	if jwt.again != nil && errors.As(err, &status) && status.code == http.StatusUnauthorized {
		if renewed, renewErr := jwt.again(ctx); renewErr == nil {
			minted, err = m.installationToken(ctx, mint, renewed, appID, installation, body, false)
		}
	}
	if err != nil {
		if errors.As(err, &status) && status.code == http.StatusUnprocessableEntity {
			return "", "", errors.Join(ErrRepositoryUnreadable, err)
		}
		return "", "", err
	}
	if minted.RepositorySelection != "selected" || len(minted.Repositories) != 1 || minted.Repositories[0].ID != repository ||
		!maps.Equal(minted.Permissions, permissions) || !installationToken(minted.Token) || !m.now().Before(minted.ExpiresAt) {
		err := errors.New("GitHub did not verify the exact repository read token scope")
		m.giveBackUnusable(ctx, mint, appID, installation, minted.Token, err)
		return "", "", err
	}
	repoOwner, name, ok := strings.Cut(minted.Repositories[0].FullName, "/")
	if !ok || !strings.EqualFold(repoOwner, owner) || !githubname.ValidRepositoryName(name) {
		err := errors.New("GitHub did not verify the configured repository owner")
		m.giveBackUnusable(ctx, mint, appID, installation, minted.Token, err)
		return "", "", err
	}
	return minted.Token, minted.Repositories[0].FullName, nil
}

var errMintNoScope = fmt.Errorf("%w: a github app mint needs the profile's scope it mints", ErrMintRefused)

func (m GitHubApp) MintKMS(ctx context.Context, req MintRequest) (Minted, error) {
	_, secret, err := m.kmsAppOf(req)
	if err != nil {
		return Minted{}, err
	}
	mint := m.Retry.startApp(req.Type, secret.AppID)
	jwt, err := m.kmsJWT(ctx, mint, req.Source, secret)
	if err != nil {
		return Minted{}, err
	}
	return m.mintInstallations(ctx, req, mint, secret.AppID, jwt)
}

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
func (m GitHubApp) mintInstallations(ctx context.Context, req MintRequest, mint *mintRetry, appID string, jwt *appJWT) (_ Minted, err error) {
	ctx = withMintCallLine(ctx, m.logger(), appID, 0)
	scope := req.GitHub
	installations, err := m.installations(ctx, mint, appID, jwt.token)
	if again, renewErr := jwt.renewed(ctx, err); renewErr != nil {
		return Minted{}, renewErr
	} else if again {
		installations, err = m.installations(ctx, mint, appID, jwt.token)
	}
	if err != nil {
		return Minted{}, err
	}
	each, err := selectInstallations(appID, scope, installations)
	if err != nil {
		return Minted{}, err
	}
	minted := GitHubInstallationsRelease{Installations: make(map[string]GitHubInstallationRelease, len(each))}
	defer func() {
		if err != nil {
			m.revokeUnreleased(ctx, mint, minted, "app", appID)
		}
	}()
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
			return Minted{}, refusal(err, appID, one.owner, one.repositories, one.asked)
		}
		if req.Check {
			if revokeErr := m.revokeToken(ctx, mint, token.Token, one.installation.ID); revokeErr != nil {
				m.logger().Warn(revokedCheckMessage, "app", appID, "installation", one.installation.ID, "expires_at", token.ExpiresAt, "error", revokeErr)
			}
			token.Token = ""
		}
		if err := heldBy(token, one.repositories, one.asked); err != nil {
			if !req.Check {
				if revokeErr := m.revokeInstallationToken(ctx, mint, token.Token, one.installation.ID); revokeErr != nil {
					m.logger().Warn(revokedWiderMessage, "app", appID, "installation", one.installation.ID, "expires_at", token.ExpiresAt, "error", revokeErr)
				}
			}
			return Minted{}, fmt.Errorf("%w: github app %s: installation %d: %w", ErrMintUpstream, appID, one.installation.ID, err)
		}
		minted.Installations[one.owner] = GitHubInstallationRelease{
			InstallationID: one.installation.ID,
			Token:          token.Token,
			ExpiresAt:      token.ExpiresAt,
		}
		if !token.ExpiresAt.IsZero() && (expires.IsZero() || token.ExpiresAt.Before(expires)) {
			expires = token.ExpiresAt
		}
	}
	if req.Check {
		return Minted{}, nil
	}
	accounts, leftOut := accountsOf(each)
	if scope.Value == githubname.ValueToken {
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
		return nil, fmt.Errorf("%w: github app %s has no installation on %s", ErrMintNoInstallation, appID, strings.Join(scope.Accounts, " or "))
	}
	if scope.Value == githubname.ValueToken && len(each) > 1 {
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

func (m GitHubApp) logger() *slog.Logger {
	if m.Log == nil {
		return slog.Default()
	}
	return m.Log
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
// answered from what GitHub says now.
//
// A scope whose value is app answers no installation and asks GitHub nothing: the App's JSON Web
// Token is one string the airlock's proxy signs for itself. GitHub says whether an installation
// reaches a repository the scope names only to a token request, so Metadata does not answer it.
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
	if !held || missesAnAccount(scope, installations) {
		mint := m.Retry.startUncounted()
		jwt, err := sign(ctx, mint)
		if err != nil {
			return Metadata{}, err
		}
		listing := withMintCallLine(ctx, m.logger(), appID, 0)
		installations, err = m.installations(listing, mint, appID, jwt.token)
		if again, renewErr := jwt.renewed(ctx, err); renewErr != nil {
			return Metadata{}, renewErr
		} else if again {
			installations, err = m.installations(listing, mint, appID, jwt.token)
		}
		if err != nil {
			return Metadata{}, err
		}
		m.Listings.keep(appID, read, installations)
	}
	each, err := selectInstallations(appID, scope, installations)
	if err != nil {
		return Metadata{}, err
	}
	accounts, leftOut := accountsOf(each)
	return Metadata{Installations: installationsOf(each), Accounts: accounts, LeftOut: leftOut}, nil
}

func (m GitHubApp) base() string {
	return cmp.Or(strings.TrimSuffix(m.Base, "/"), githubAPIBase)
}

func (m GitHubApp) gitHubCall(mint *mintRetry, request *http.Request, what, budget string, want int, limit int64, resendLost bool, answered func([]byte, error)) ([]byte, error) {
	// arch: sends id=broker-github-app in="Secrets broker" to="GitHub" via="HTTP or HTTPS" crosses="GitHub installation access tokens and broker-executed App operations" direction="two-way" when="a github-app or github-app-kms secret"
	return watchedMintCall(mint, m.HTTP, request, what, "GitHub", want, limit, resendLost, answered, func(response *http.Response, body []byte, whole bool) {
		logGitHubMintAnswer(request, response, budget, mint.app, body, whole, m.now())
	})
}

func installationBudget(id int64) string {
	if id <= 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}

func (m GitHubApp) TokenLive(ctx context.Context, token string, installationID int64) (bool, error) {
	request, err := githubRequest(withMintCallLine(ctx, m.logger(), "", installationID), http.MethodGet, m.base()+"/installation/repositories?per_page=1", token, nil)
	if err != nil {
		return false, err
	}
	answer, err := cmp.Or(m.HTTP, ownClient).Do(request)
	if err != nil {
		return false, fmt.Errorf("ask GitHub whether an installation token works: %w", err)
	}
	defer answer.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(answer.Body, mintResponseLimit+1))
	logGitHubMintAnswer(request, answer, installationBudget(installationID), "", body, readErr == nil && len(body) <= mintResponseLimit, m.now())
	switch answer.StatusCode {
	case http.StatusOK, http.StatusUnauthorized:
		return answer.StatusCode == http.StatusOK, nil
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

func (m GitHubApp) installations(ctx context.Context, mint *mintRetry, appID, jwt string) ([]githubInstallation, error) {
	const what = "list GitHub App installations"
	var installations []githubInstallation
	for page := 1; ; page++ {
		request, err := githubRequest(ctx, http.MethodGet, fmt.Sprintf("%s/app/installations?per_page=100&page=%d", m.base(), page), jwt, nil)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrMintUpstream, what, err)
		}
		payload, err := m.gitHubCall(mint, request, what, githubrate.AppKey(appID), http.StatusOK, mintResponseLimit, true, nil)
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

func (m GitHubApp) installationToken(ctx context.Context, mint *mintRetry, jwt, appID string, installationID int64, body []byte, check bool) (githubInstallationToken, error) {
	const what = "mint GitHub App installation token"
	request, err := githubRequest(withMintCallLine(ctx, m.logger(), appID, installationID), http.MethodPost, m.base()+"/app/installations/"+strconv.FormatInt(installationID, 10)+"/access_tokens", jwt, body)
	if err != nil {
		return githubInstallationToken{}, fmt.Errorf("%w: %s: %w", ErrMintUpstream, what, err)
	}
	payload, err := m.gitHubCall(mint, request, what, githubrate.AppKey(appID), http.StatusCreated, accessTokensResponseLimit, !check,
		m.giveBackHook(ctx, mint, appID, installationID))
	if err != nil {
		return githubInstallationToken{}, err
	}
	var token githubInstallationToken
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
