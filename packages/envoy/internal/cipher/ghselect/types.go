package ghselect

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

// Request is the canonical context the transport built for one GitHub request.
type Request struct {
	Repositories []string
	Resolved     bool // False if any target could not be resolved to a repository.
	Host         string
	Method       string
	Path         string            // URL.EscapedPath, without a query or fragment.
	GraphQL      *GraphQLOperation // For POST /graphql only.
}

type GraphQLOperation struct {
	Operations int
	Type       string
	RootFields []string
}

type Selection struct {
	Credential   string
	Type         string
	StoreSource  string
	AppID        string
	Account      string
	Installation int64
	Scope        secrets.GitHubScope
	Revision     int64
	Policies     []string
}

type AppSelection struct {
	Credential  string
	Type        string
	StoreSource string
	AppID       string
	Revision    int64
	Policies    []string
}

// Outcome holds exactly one choice, selection refusal or fixed-rule refusal.
type Outcome struct {
	Choice      *Choice
	Refusal     *Refusal
	Fixed       *FixedRefusal
	RequestType []string
}

type Choice struct {
	Credential  string
	AppID       string
	Account     string
	Scope       secrets.GitHubScope
	Policies    []string
	RequestType []string
}

var ErrUnavailable = errors.New("the GitHub App selection could not answer")

var ErrInstallationChanged = fmt.Errorf("%w: the App's installation changed between the selection and the mint", ErrUnavailable)

type Record struct {
	Revision           int64
	Route              string // "transport" or "app-operation".
	Principal          string
	Repositories       []string
	RequestType        []string
	Host, Method, Path string
	GraphQL            *GraphQLOperation
	Credential         string
	Installation       int64
	Reason             string
	Policies           []string
	Apps               []string
}

type InstallationResolver interface {
	// Installation wraps secrets.ErrMintNoInstallation if the account has no installation.
	Installation(ctx context.Context, credential, account string) (int64, error)
}

type SelectionRecorder interface {
	RecordSelection(ctx context.Context, rec Record) error
}
