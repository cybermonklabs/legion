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

type GitHubApp struct {
	Base           string
	HTTP           *http.Client
	Now            func() time.Time
	Retry          *Retry
	KMS            *KMS
	KMSKeyVersions map[string]string
}

func (m GitHubApp) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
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

type githubMintedInstallations struct {
	Installations map[string]githubMintedInstallation `json:"installations"`
}

type githubMintedInstallation struct {
	InstallationID int64     `json:"installation_id"`
	Token          string    `json:"token"`
	ExpiresAt      time.Time `json:"expires_at"`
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

func (m GitHubApp) revokeInstallationToken(ctx context.Context, mint *mintRetry, token string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), revokeTimeout)
	defer cancel()
	return m.revokeToken(ctx, mint, token)
}

func (m GitHubApp) revokeToken(ctx context.Context, mint *mintRetry, token string) error {
	const what = "revoke GitHub App installation token"
	request, err := githubRequest(ctx, http.MethodDelete, m.base()+"/installation/token", token, nil)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrMintUpstream, what, err)
	}
	_, err = mintCall(mint, m.HTTP, request, what, "GitHub", http.StatusNoContent, mintResponseLimit, true, nil)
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
		slog.Warn(unrevokableMessage, "app", appID, "installation", installationID, "error", why)
		return
	}
	if revokeErr := m.revokeInstallationToken(ctx, mint, token); revokeErr != nil {
		slog.Warn(revokedUnusableMessage, "app", appID, "installation", installationID, "error", revokeErr)
	}
}

func (m GitHubApp) revokeUnreleased(ctx context.Context, mint *mintRetry, minted githubMintedInstallations, named ...any) {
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

func (m GitHubApp) GiveBack(ctx context.Context, name, value, form string) {
	m.giveBack(ctx, typeGitHubApp, name, value, form)
}

func (m GitHubApp) GiveBackKMS(ctx context.Context, name, value, form string) {
	m.giveBack(ctx, typeGitHubAppKMS, name, value, form)
}

func (m GitHubApp) giveBack(ctx context.Context, secretType, name, value, form string) {
	var minted githubMintedInstallations
	switch {
	case value == "" || form == githubname.ValueApp:
		return
	case form == githubname.ValueToken:
		minted.Installations = map[string]githubMintedInstallation{"": {Token: value}}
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
	scope := req.GitHub
	if scope == nil {
		return Minted{}, errMintNoScope
	}
	parsed, err := ParseValue(typeGitHubApp, req.Value)
	if err != nil {
		return Minted{}, err
	}
	secret := parsed.GitHubApp
	if err := scope.refusal(secret.AppID); err != nil {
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
	return m.mintInstallations(ctx, req, m.Retry.start(req.Type), secret.AppID, &appJWT{token: jwt})
}

var errMintNoScope = fmt.Errorf("%w: a github app mint needs the profile's scope it mints", ErrMintRefused)

func (m GitHubApp) MintKMS(ctx context.Context, req MintRequest) (Minted, error) {
	scope := req.GitHub
	if scope == nil {
		return Minted{}, errMintNoScope
	}
	parsed, err := ParseValue(typeGitHubAppKMS, req.Value)
	if err != nil {
		return Minted{}, err
	}
	secret := parsed.GitHubAppKMS
	if scope.Value == githubname.ValueApp {
		return Minted{}, fmt.Errorf("%w: github app %s: its key is in Cloud KMS, and no App JSON Web Token leaves the broker", ErrMintRefused, secret.AppID)
	}
	if err := scope.refusal(secret.AppID); err != nil {
		return Minted{}, err
	}
	if m.KMS == nil {
		return Minted{}, fmt.Errorf("%w: github app %s: this broker signs with no Cloud KMS", ErrMintRefused, secret.AppID)
	}
	if err := m.boundKeyVersion(req.Source, secret); err != nil {
		return Minted{}, err
	}
	mint := m.Retry.start(req.Type)
	jwt, err := m.kmsJWT(ctx, mint, req.Source, secret)
	if err != nil {
		return Minted{}, err
	}
	return m.mintInstallations(ctx, req, mint, secret.AppID, jwt)
}

func (m GitHubApp) mintInstallations(ctx context.Context, req MintRequest, mint *mintRetry, appID string, jwt *appJWT) (_ Minted, err error) {
	scope := req.GitHub
	installations, err := m.installations(ctx, mint, jwt.token)
	if again, renewErr := jwt.renewed(ctx, err); renewErr != nil {
		return Minted{}, renewErr
	} else if again {
		installations, err = m.installations(ctx, mint, jwt.token)
	}
	if err != nil {
		return Minted{}, err
	}
	var each []installationMint
	for _, installation := range installations {
		if installation.SuspendedAt != nil || installation.ID <= 0 {
			continue
		}
		owner := cmp.Or(installation.Account.Login, installation.Account.Slug)
		account := strings.ToLower(owner)
		if !slices.Contains(scope.Accounts, account) {
			continue
		}
		asked, leftOut := cut(scope.Permissions, installation.Permissions)
		if emptyCut(scope.Permissions, asked) {
			return Minted{}, fmt.Errorf("%w: github app %s: its installation on %s holds none of %s", ErrMintEmptyCut, appID, owner, permissionWords(lacked(scope.Permissions, asked)))
		}
		each = append(each, installationMint{installation: installation, owner: owner, account: account, repositories: scope.repositoriesOf(account), asked: asked, leftOut: leftOut})
	}
	if len(each) == 0 {
		return Minted{}, fmt.Errorf("%w: github app %s has no installation on %s", ErrMintNoInstallation, appID, strings.Join(scope.Accounts, " or "))
	}
	if scope.Value == githubname.ValueToken && len(each) > 1 {
		owners := make([]string, 0, len(each))
		for _, one := range each {
			owners = append(owners, fmt.Sprintf("%s (installation %d)", one.owner, one.installation.ID))
		}
		return Minted{}, fmt.Errorf("%w: github app %s: its installations on %s: %s", ErrMintSeveralInstallations, appID, each[0].account, strings.Join(owners, ", "))
	}
	minted := githubMintedInstallations{Installations: make(map[string]githubMintedInstallation, len(each))}
	defer func() {
		if err != nil {
			m.revokeUnreleased(ctx, mint, minted, "app", appID)
		}
	}()
	var accounts []string
	var leftOut map[string][]string
	scopes := make(map[string]TokenScope, len(each))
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
			if revokeErr := m.revokeToken(ctx, mint, token.Token); revokeErr != nil {
				slog.Warn(revokedCheckMessage, "app", appID, "installation", one.installation.ID, "expires_at", token.ExpiresAt, "error", revokeErr)
			}
			token.Token = ""
		}
		if err := heldBy(token, one.repositories, one.asked); err != nil {
			if !req.Check {
				if revokeErr := m.revokeInstallationToken(ctx, mint, token.Token); revokeErr != nil {
					slog.Warn(revokedWiderMessage, "app", appID, "installation", one.installation.ID, "expires_at", token.ExpiresAt, "error", revokeErr)
				}
			}
			return Minted{}, fmt.Errorf("%w: github app %s: installation %d: %w", ErrMintUpstream, appID, one.installation.ID, err)
		}
		minted.Installations[one.owner] = githubMintedInstallation{
			InstallationID: one.installation.ID,
			Token:          token.Token,
			ExpiresAt:      token.ExpiresAt,
		}
		accounts = append(accounts, one.account)
		scopes[one.account] = TokenScope{Account: one.account, InstallationID: one.installation.ID}
		if len(one.leftOut) > 0 {
			if leftOut == nil {
				leftOut = map[string][]string{}
			}
			leftOut[one.account] = one.leftOut
		}
		if !token.ExpiresAt.IsZero() && (expires.IsZero() || token.ExpiresAt.Before(expires)) {
			expires = token.ExpiresAt
		}
	}
	if req.Check {
		return Minted{}, nil
	}
	slices.Sort(accounts)
	accounts = slices.Compact(accounts)
	if scope.Value == githubname.ValueToken {
		return Minted{Value: minted.Installations[each[0].owner].Token, Expires: expires, Accounts: accounts, LeftOut: leftOut, Scopes: scopes}, nil
	}
	encoded, err := json.Marshal(minted)
	if err != nil {
		return Minted{}, fmt.Errorf("%w: encode GitHub App installations: %w", ErrMintUpstream, err)
	}
	return Minted{Value: string(encoded), Expires: expires, Accounts: accounts, LeftOut: leftOut, Scopes: scopes}, nil
}

func (m GitHubApp) base() string {
	return cmp.Or(strings.TrimSuffix(m.Base, "/"), githubAPIBase)
}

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
