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

	// The release's enrollment supplies Session and the verified Service.
	// Runtime is the account slug the verified runtime may assert.
	Session, Runtime, Service string
	// Enrollment is the verified enrollment's own row id, which the broker read with the rest of
	// that row. It is what a per-source issuance gate is held to, because a session name is a
	// label a caller can state and an enrollment id is one the broker proved.
	Enrollment string
	GrantEnd   time.Time

	Check bool

	// Listed is the installations listing this release's GitHubApp.Metadata read from GitHub
	// (Metadata.Listed), which the github-app minter mints from in place of listing the App's
	// installations again, so a release whose check must mint lists them once; nil, and a listing
	// of another App, has it list them for itself. Every other minter ignores it.
	Listed *InstallationListing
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
	ErrMintNotBound         = errors.New("the deployment binds no such account or Cloud KMS key version to this secret")
	// ErrMintNotIssuing is a secret this deployment issues nothing of. It is the state of a
	// google-session secret until a reviewed change names it, and it is nobody's fault: no
	// stored value, no policy and no approval changes it, and it refuses a release of a grant
	// made while the secret was named as much as it refuses a new one.
	ErrMintNotIssuing = errors.New("this deployment issues no assertion of this secret")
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
	case errors.Is(err, ErrMintNotIssuing):
		return "issuance"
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
