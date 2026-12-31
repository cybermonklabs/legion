package secrets

import (
	"errors"
	"fmt"
	"time"
)

type MintRequest struct {
	Name         string
	Source       string
	Type         string
	HumanTier    bool
	Value        string
	Owner        string
	GoogleScopes []string
	GitHub       *GitHubScope
	Person       string

	// BoundAccount is the Google service account the deployment binds to Source, and NameAccount
	// the one it binds to Name (BROKER_SERVICE_ACCOUNT_SECRETS), each "" for an unbound name.
	// GoogleMintSource names the intermediate account configured for Name, if any.
	// AzureLoginSecret is the stored secret BROKER_AZURE_LOGIN_SECRET names, "" for none.
	// They come with each request, from the policy it was decided under, rather than with the
	// minter, since the broker can switch to another policy while the minter lives on.
	BoundAccount     string
	NameAccount      string
	GoogleMintSource string
	AzureLoginSecret string

	Check bool
}

func (r MintRequest) named() string {
	if r.Source == r.Name {
		return r.Name
	}
	return r.Name + ", a profile of " + r.Source
}

type GitHubScope struct {
	Accounts     []string
	Repositories []string
	Permissions  map[string]string
	Value        string
}

type Minted struct {
	Value         string
	Expires       time.Time
	Accounts      []string
	LeftOut       map[string][]string
	Installations []Installation

	Scopes map[string]TokenScope
}

var (
	ErrMintStoredValue      = errors.New("the stored value cannot be minted from")
	ErrMintRefused          = errors.New("the upstream refused the mint")
	ErrMintNarrowingRefused = errors.New("the narrowing cannot be served")
	ErrMintUpstream         = errors.New("the upstream could not be asked")
	ErrMintNotBound         = errors.New("the deployment binds no such account, client id or Cloud KMS key version to this secret")
)

var ErrMintEmptyCut = fmt.Errorf("%w: the profile's permissions, cut to what the installation holds, leave none but metadata", ErrMintNarrowingRefused)

var ErrMintSeveralInstallations = fmt.Errorf("%w: the profile releases one account's bare token, and the App has more than one installation on that account", ErrMintNarrowingRefused)

var ErrMintNoInstallation = fmt.Errorf("%w", ErrMintRefused)

func MintErrorClass(err error) string {
	switch {
	case errors.Is(err, ErrMintStoredValue):
		return "stored-value"
	case errors.Is(err, ErrMintNarrowingRefused):
		return "narrowing"
	case errors.Is(err, ErrMintRefused):
		return "refused"
	case errors.Is(err, ErrMintUpstream):
		return "upstream"
	case errors.Is(err, ErrMintNotBound):
		return "binding"
	default:
		return "unknown"
	}
}
