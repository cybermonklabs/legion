// Package cipherwire publishes the secrets broker's wire facts (internal/cipher/wire) that the
// broker's callers outside its tree hold their own code to, so each fact keeps its one definition
// there. It holds only that package's constants, aliases of its types and DecodeRefusal:
// internal/cipher/wire stays the one place each is described and changed. It is a package of its
// own, outside internal/, so that Dispatch's code reads these facts without importing the broker's
// internal code.
package cipherwire

import "github.com/sjawhar/envoy/internal/cipher/wire"

// RelayedDeadline is internal/cipher/wire.RelayedDeadline: how long the broker lets the two routes
// Dispatch's server relays work (GET /v1/pending and POST /v1/grants/{id}/revoke-by-approver),
// which Dispatch's broker client must wait past.
const RelayedDeadline = wire.RelayedDeadline

// LossesDeadline is internal/cipher/wire.LossesDeadline: how long the broker lets POST
// /v1/access-losses work, which Dispatch must wait past when it tells the broker of losses.
const LossesDeadline = wire.LossesDeadline

// CallerMargin is internal/cipher/wire.CallerMargin: how far below a caller's timeout a bounded
// route must end, which Dispatch's broker client's window keeps past RelayedDeadline.
const CallerMargin = wire.CallerMargin

const (
	HeaderApproverBrowser         = wire.HeaderApproverBrowser
	KindPersonSignInApprove       = wire.KindPersonSignInApprove
	HeaderGitHubCipherUnreachable = wire.HeaderGitHubCipherUnreachable
	GitHubSessionCapability       = wire.GitHubSessionCapability
)

const (
	HeaderGitHubNoLookup     = wire.HeaderGitHubNoLookup
	HeaderGitHubOwnerRoute   = wire.HeaderGitHubOwnerRoute
	CodeGitHubNeedsLookup    = wire.CodeGitHubNeedsLookup
	CodeGitHubAccountUnnamed = wire.CodeGitHubAccountUnnamed
	HeaderProxyForwarded     = wire.HeaderProxyForwarded
	HeaderProxyCode          = wire.HeaderProxyCode
)

// MaxAccessLosses is internal/cipher/wire.MaxAccessLosses, which Dispatch cuts its notes to.
const MaxAccessLosses = wire.MaxAccessLosses

type (
	AccessLoss                  = wire.AccessLoss
	AccessLosses                = wire.AccessLosses
	ApproverGrantResp           = wire.ApproverGrantResp
	ApproverGrantsResponse      = wire.ApproverGrantsResponse
	DecideRequest               = wire.DecideRequest
	DecisionResponse            = wire.DecisionResponse
	DismissRequest              = wire.DismissRequest
	DismissResponse             = wire.DismissResponse
	LauncherCredentialResp      = wire.LauncherCredentialResp
	LauncherCredentialsResponse = wire.LauncherCredentialsResponse
	MachineLookupRequest        = wire.MachineLookupRequest
	PendingCountResponse        = wire.PendingCountResponse
	PendingEntry                = wire.PendingEntry
	PendingPageResponse         = wire.PendingPageResponse
	PendingResponse             = wire.PendingResponse
	PersonSignInResp            = wire.PersonSignInResp
	PersonSignInRevokedResponse = wire.PersonSignInRevokedResponse
	PersonSignInsResponse       = wire.PersonSignInsResponse
	RecordResponse              = wire.RecordResponse
	RecordSessionResp           = wire.RecordSessionResp
	Refusal                     = wire.Refusal
	RevokeByApproverRequest     = wire.RevokeByApproverRequest
	RevokePersonSignInRequest   = wire.RevokePersonSignInRequest
	StateResponse               = wire.StateResponse
)

// DecodeRefusal is internal/cipher/wire.DecodeRefusal.
func DecodeRefusal(body []byte) (Refusal, error) { return wire.DecodeRefusal(body) }
