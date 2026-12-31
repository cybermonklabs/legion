package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
)

const MintedTokenMargin = 20 * time.Minute

var ErrMintStoredWider = fmt.Errorf("%w: a stored installation token holds more than the profile's permissions", ErrMintNarrowingRefused)

var ErrMintStoredRepositories = fmt.Errorf("%w: the repositories a stored installation token reaches are not the profile's", ErrMintNarrowingRefused)

var ErrMintTokenStale = fmt.Errorf("%w: a stored installation token is within the margin of its expiry", ErrMintUpstream)

type GitHubInstallationsValue struct {
	AppID         int64
	Installations map[string]StoredInstallation
}

var GitHubInstallationsShapeVersions = []int{1}

const RepositoryScopeAllExceptProtected = "all-except-protected"

type StoredInstallation struct {
	Account                  string
	InstallationID           int64
	Token                    string
	ExpiresAt                time.Time
	Permissions              map[string]string
	RepositorySelection      string
	Repositories             []string
	InstallationRepositories []string
	AllExceptProtected       bool
}

// githubInstallationsSecret and githubStoredInstallation are a github-installations secret's
// value as it is stored, which parseGitHubInstallations decodes strictly. ShapeVersion is held raw,
// so a version of any JSON form is named in the refusal of it.
type (
	githubInstallationsSecret struct {
		ShapeVersion  json.RawMessage                     `json:"shapeVersion"`
		AppID         *int64                              `json:"app_id"`
		Installations map[string]githubStoredInstallation `json:"installations"`
	}
	githubStoredInstallation struct {
		InstallationID           int64             `json:"installation_id"`
		Token                    string            `json:"token"`
		ExpiresAt                time.Time         `json:"expires_at"`
		Permissions              map[string]string `json:"permissions"`
		RepositorySelection      string            `json:"repository_selection"`
		Repositories             []string          `json:"repositories"`
		InstallationRepositories []string          `json:"installation_repositories"`
		RepositoryScope          string            `json:"repository_scope"`
	}
)

var (
	installationsSecretKeys = []string{"shapeVersion", "app_id", "installations"}
	storedInstallationKeys  = []string{"installation_id", "token", "expires_at", "permissions", "repository_selection", "repositories", "installation_repositories", "repository_scope"}
)

func parseGitHubInstallations(value string) (GitHubInstallationsValue, error) {
	refuse := func(why string) (GitHubInstallationsValue, error) {
		return GitHubInstallationsValue{}, fmt.Errorf("%w: GitHub installation tokens: %s", ErrMintStoredValue, why)
	}
	decoder := json.NewDecoder(strings.NewReader(value))
	decoder.DisallowUnknownFields()
	var secret githubInstallationsSecret
	if decoder.Decode(&secret) != nil {
		return refuse("not a JSON object of shapeVersion, optional numeric app_id and installations, each installation of installation_id, token, expires_at, permissions and repository_selection, and of no other field")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return refuse("something follows the one JSON object")
	}
	if why := exactKeys(value); why != "" {
		return refuse(why)
	}
	if why := shapeVersion(secret.ShapeVersion); why != "" {
		return refuse(why)
	}
	if len(secret.Installations) == 0 {
		return refuse("it names no installation")
	}
	read := GitHubInstallationsValue{Installations: make(map[string]StoredInstallation, len(secret.Installations))}
	if id := secret.AppID; id != nil {
		if *id <= 0 {
			return refuse("app_id must be a positive GitHub App id")
		}
		read.AppID = *id
	}
	for _, key := range slices.Sorted(maps.Keys(secret.Installations)) {
		if !githubname.ValidLogin(key) {
			return refuse("an installation's key is no GitHub login")
		}
		account := strings.ToLower(key)
		if _, twice := read.Installations[account]; twice {
			return refuse(fmt.Sprintf("it names the account %s twice: GitHub compares logins without regard to case", account))
		}
		entry := secret.Installations[key]
		switch {
		case entry.InstallationID <= 0:
			return refuse(account + ": installation_id is no installation's id")
		case !installationToken(entry.Token):
			return refuse(account + ": token is empty, or holds a space or a character outside printable ASCII")
		case entry.ExpiresAt.IsZero():
			return refuse(account + ": expires_at names no time")
		case len(entry.Permissions) == 0:
			return refuse(account + ": permissions names none")
		case entry.RepositorySelection != "all" && entry.RepositorySelection != "selected":
			return refuse(account + `: repository_selection is neither "all" nor "selected"`)
		}
		for _, permission := range slices.Sorted(maps.Keys(entry.Permissions)) {
			if !githubname.ValidPermissionName(permission) || githubname.LevelRank(entry.Permissions[permission]) == 0 {
				return refuse(account + ": permissions holds an entry that is no GitHub App permission at a level GitHub gives")
			}
		}
		repositories, installationRepositories, why := storedRepositories(account, entry)
		if why == "" {
			why = storedScope(entry)
		}
		if why != "" {
			return refuse(account + ": " + why)
		}
		read.Installations[account] = StoredInstallation{Account: key, InstallationID: entry.InstallationID, Token: entry.Token,
			ExpiresAt: entry.ExpiresAt, Permissions: entry.Permissions, RepositorySelection: entry.RepositorySelection,
			Repositories: repositories, InstallationRepositories: installationRepositories,
			AllExceptProtected: entry.RepositoryScope == RepositoryScopeAllExceptProtected}
	}
	return read, nil
}

func shapeVersion(raw json.RawMessage) string {
	known := fmt.Sprint(GitHubInstallationsShapeVersions)
	var version int
	switch {
	case raw == nil || string(raw) == "null":
		return "shapeVersion none, and this broker reads shapeVersion " + known + " alone"
	case json.Unmarshal(raw, &version) != nil:
		return "a shapeVersion that is no number, and this broker reads shapeVersion " + known + " alone"
	case !slices.Contains(GitHubInstallationsShapeVersions, version):
		return fmt.Sprintf("shapeVersion %d, and this broker reads shapeVersion %s alone", version, known)
	}
	return ""
}

func exactKeys(value string) string {
	return walkKeys(json.NewDecoder(strings.NewReader(value)), installationsSecretRule)
}

type keyRule struct {
	keys  []string
	child func(key string) *keyRule
}

var (
	installationsSecretRule = &keyRule{keys: installationsSecretKeys, child: func(key string) *keyRule {
		if key == "installations" {
			return installationsRule
		}
		return nil
	}}
	installationsRule      = &keyRule{child: func(string) *keyRule { return storedInstallationRule }}
	storedInstallationRule = &keyRule{keys: storedInstallationKeys}
)

func walkKeys(decoder *json.Decoder, rule *keyRule) string {
	const notJSON = "not one JSON object"
	token, err := decoder.Token()
	if err != nil {
		return notJSON
	}
	delim, opens := token.(json.Delim)
	if !opens {
		return ""
	}
	if delim == '[' {
		for decoder.More() {
			if why := walkKeys(decoder, nil); why != "" {
				return why
			}
		}
	} else {
		seen := map[string]bool{}
		for decoder.More() {
			token, err := decoder.Token()
			key, isKey := token.(string)
			switch {
			case err != nil || !isKey:
				return notJSON
			case seen[key]:
				return "an object holds one key twice"
			case rule != nil && rule.keys != nil && !slices.Contains(rule.keys, key):
				return "an object holds a field the shape does not, or one of its fields in another case"
			}
			seen[key] = true
			var child *keyRule
			if rule != nil && rule.child != nil {
				child = rule.child(key)
			}
			if why := walkKeys(decoder, child); why != "" {
				return why
			}
		}
	}
	if _, err := decoder.Token(); err != nil {
		return notJSON
	}
	return ""
}

func storedRepositories(account string, entry githubStoredInstallation) (repositories, installationRepositories []string, why string) {
	switch {
	case entry.Repositories == nil && entry.InstallationRepositories == nil:
		return nil, nil, ""
	case entry.RepositorySelection != "selected":
		return nil, nil, `a repository list stands beside repository_selection "all", a token of every repository`
	case entry.Repositories == nil:
		return nil, nil, "installation_repositories stands beside no repositories list"
	}
	if repositories, why = repositoryList(account, "repositories", entry.Repositories); why != "" {
		return nil, nil, why
	}
	if entry.InstallationRepositories != nil {
		if installationRepositories, why = repositoryList(account, "installation_repositories", entry.InstallationRepositories); why != "" {
			return nil, nil, why
		}
	}
	return repositories, installationRepositories, ""
}

func repositoryList(account, field string, list []string) ([]string, string) {
	if len(list) == 0 {
		return nil, field + " is empty"
	}
	read := make([]string, 0, len(list))
	for _, full := range list {
		owner, name, ok := githubname.SplitEntry(full)
		if !ok || !githubname.ValidRepositoryName(name) {
			return nil, field + " holds an entry that is no account/name GitHub can hold"
		}
		if strings.ToLower(owner) != account {
			return nil, field + " names a repository of another account, which its installation does not reach"
		}
		read = append(read, strings.ToLower(full))
	}
	slices.Sort(read)
	if len(slices.Compact(slices.Clone(read))) != len(read) {
		return nil, field + " names one repository twice: GitHub compares names without regard to case"
	}
	return read, ""
}

func storedScope(entry githubStoredInstallation) string {
	switch {
	case entry.RepositoryScope == "" && entry.RepositorySelection == "selected" && entry.Repositories == nil:
		return `repository_selection "selected" names neither a repositories list nor a repository_scope, so nothing says what the token reaches`
	case entry.RepositoryScope == "":
		return ""
	case entry.RepositoryScope != RepositoryScopeAllExceptProtected:
		return `repository_scope is no scope Cipher reads; it takes "` + RepositoryScopeAllExceptProtected + `" alone`
	case entry.RepositorySelection != "selected" || entry.Repositories != nil || entry.InstallationRepositories != nil:
		return `repository_scope stands beside repository_selection "selected" and no repository list alone`
	}
	return ""
}

func installationToken(token string) bool {
	return token != "" && !strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' })
}

type GitHubInstallations struct {
	Now func() time.Time
}

func (m GitHubInstallations) Mint(_ context.Context, req MintRequest) (Minted, error) {
	served, err := m.serve(req)
	if err != nil || req.Check {
		return Minted{}, err
	}
	installed := served.installations()
	if req.GitHub.Value == githubname.ValueToken {
		return Minted{Value: served.stored[0].Token, Expires: served.expires, Accounts: served.accounts, LeftOut: served.leftOut, Installations: installed, Scopes: served.scopes}, nil
	}
	release := GitHubInstallationsRelease{Installations: make(map[string]GitHubInstallationRelease, len(served.stored))}
	for _, stored := range served.stored {
		release.Installations[stored.Account] = GitHubInstallationRelease{InstallationID: stored.InstallationID, Token: stored.Token, ExpiresAt: stored.ExpiresAt}
	}
	encoded, _ := release.Encode()
	return Minted{Value: encoded, Expires: served.expires, Accounts: served.accounts, LeftOut: served.leftOut, Installations: installed, Scopes: served.scopes}, nil
}

// Metadata is what Mint would hand over for req, without a token: the installations whose stored
// tokens it serves, their accounts and what each cut leaves out, held to every rule Mint holds a
// stored token to - the profile's permissions, its repositories, the empty cut, the token's own
// margin of life, one installation for a value-token scope - since the stored value is the
// document those rules read. It asks nothing of anyone.
func (m GitHubInstallations) Metadata(_ context.Context, req MintRequest) (Metadata, error) {
	served, err := m.serve(req)
	if err != nil {
		return Metadata{}, err
	}
	return Metadata{Installations: served.installations(), Accounts: served.accounts, LeftOut: served.leftOut}, nil
}

// servedInstallations is what one release of a github-installations secret serves: each stored
// token it hands over, in the order the scope names their accounts, the accounts lowercased,
// sorted and each once, what each cut leaves out, the installation each account's token is of by
// that account (Minted.Scopes), and the release's expiry, the earliest of the tokens' expires_at
// less MintedTokenMargin.
type servedInstallations struct {
	stored   []StoredInstallation
	accounts []string
	leftOut  map[string][]string
	scopes   map[string]TokenScope
	expires  time.Time
}

// installations is the identity of each stored token served, in account order.
func (s servedInstallations) installations() []Installation {
	installed := make([]Installation, 0, len(s.stored))
	for _, stored := range s.stored {
		installed = append(installed, Installation{Account: stored.Account, ID: stored.InstallationID})
	}
	return sortedInstallations(installed)
}

// serve is the stored tokens req's release serves, with every refusal Mint and Metadata make.
func (m GitHubInstallations) serve(req MintRequest) (servedInstallations, error) {
	scope := req.GitHub
	if scope == nil {
		return servedInstallations{}, fmt.Errorf("%w: a github-installations release needs the profile's scope it serves", ErrMintRefused)
	}
	parsed, err := ParseValue(typeGitHubInstallations, req.Value)
	if err != nil {
		return servedInstallations{}, fmt.Errorf("github installations %s: %w", req.named(), err)
	}
	now := time.Now
	if m.Now != nil {
		now = m.Now
	}
	served := servedInstallations{stored: make([]StoredInstallation, 0, len(scope.Accounts)), scopes: make(map[string]TokenScope, len(scope.Accounts))}
	for _, account := range scope.Accounts {
		stored, held := parsed.GitHubInstallations.Installations[account]
		if !held {
			continue
		}
		if wider := widerThan(scope.Permissions, stored.Permissions); len(wider) > 0 {
			return servedInstallations{}, fmt.Errorf("%w: github installations %s: the token stored for %s holds %s, past the profile's permissions (%s)", ErrMintStoredWider, req.named(), account, strings.Join(wider, ", "), permissionWords(scope.Permissions))
		}
		if why := repositoriesMismatch(account, scope, stored); why != "" {
			return servedInstallations{}, fmt.Errorf("%w: github installations %s: %s", ErrMintStoredRepositories, req.named(), why)
		}
		asked, cutOut := cut(scope.Permissions, stored.Permissions)
		if emptyCut(scope.Permissions, asked) {
			return servedInstallations{}, fmt.Errorf("%w: github installations %s: the token stored for %s holds none of %s", ErrMintEmptyCut, req.named(), account, permissionWords(lacked(scope.Permissions, asked)))
		}
		end := stored.ExpiresAt.Add(-MintedTokenMargin)
		if !end.After(now()) {
			return servedInstallations{}, fmt.Errorf("%w: github installations %s: the token stored for %s expires at %s, within %s of now, and its minter has stored no newer one", ErrMintTokenStale, req.named(), account, stored.ExpiresAt.UTC().Format(time.RFC3339), MintedTokenMargin)
		}
		if served.expires.IsZero() || end.Before(served.expires) {
			served.expires = end
		}
		if len(cutOut) > 0 {
			if served.leftOut == nil {
				served.leftOut = map[string][]string{}
			}
			served.leftOut[account] = cutOut
		}
		served.stored = append(served.stored, stored)
		served.accounts = append(served.accounts, account)
		served.scopes[account] = TokenScope{Account: account, InstallationID: stored.InstallationID}
	}
	if len(served.stored) == 0 {
		return servedInstallations{}, fmt.Errorf("%w: github installations %s has no installation on %s: its minter stored no token of it", ErrMintNoInstallation, req.named(), strings.Join(scope.Accounts, " or "))
	}
	if scope.Value == githubname.ValueToken && len(served.stored) > 1 {
		return servedInstallations{}, fmt.Errorf("%w: github installations %s: a bare token of %d accounts", ErrMintSeveralInstallations, req.named(), len(served.stored))
	}
	slices.Sort(served.accounts)
	served.accounts = slices.Compact(served.accounts)
	return served, nil
}

func repositoriesMismatch(account string, scope *GitHubScope, stored StoredInstallation) string {
	var named []string
	if scope.Repositories != nil {
		named = []string{}
		for _, entry := range scope.Repositories {
			if _, ok := repositoryOf(entry, account); ok {
				named = append(named, strings.ToLower(entry))
			}
		}
		slices.Sort(named)
		named = slices.Compact(named)
	}
	words := func(repositories []string) string {
		if len(repositories) == 0 {
			return "no repository of " + account
		}
		return strings.Join(repositories, ", ")
	}
	switch {
	case stored.RepositorySelection == "all" && named == nil:
		return ""
	case stored.RepositorySelection == "all":
		return fmt.Sprintf("the token stored for %s reaches every repository of its installation, and the profile names %s", account, words(named))
	case stored.AllExceptProtected && named == nil:
		return ""
	case stored.AllExceptProtected:
		return fmt.Sprintf("the token stored for %s reaches every repository of its installation but the protected ones, and the profile names %s", account, words(named))
	case named != nil && !slices.Equal(named, stored.Repositories):
		return fmt.Sprintf("the token stored for %s reaches %s, and the profile names %s", account, words(stored.Repositories), words(named))
	case named != nil:
		return ""
	case stored.InstallationRepositories == nil:
		return fmt.Sprintf("the token stored for %s reaches %s alone, which its minter cut it to, and the profile names no repositories, so it would claim every repository of the installation", account, words(stored.Repositories))
	case !slices.Equal(stored.InstallationRepositories, stored.Repositories):
		return fmt.Sprintf("the token stored for %s reaches %s, and its installation selects %s, and the profile names no repositories, so it would claim the installation's selection", account, words(stored.Repositories), words(stored.InstallationRepositories))
	}
	return ""
}

func widerThan(profile, held map[string]string) []string {
	var wider []string
	for _, permission := range slices.Sorted(maps.Keys(held)) {
		level, named := profile[permission]
		if !named || githubname.LevelRank(held[permission]) > githubname.LevelRank(level) {
			wider = append(wider, permission+":"+held[permission])
		}
	}
	return wider
}
