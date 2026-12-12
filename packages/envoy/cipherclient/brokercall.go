package cipherclient

import (
	"net/http"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipherclient/brokercall"
)

// The broker's session routes as a client calls them (internal/cipherclient/brokercall): the
// request and release calls `agent-secrets` makes, a session's own read and renewal, a pod's
// enrolment, the signers they take, their answers and refusals, and a service's grant of one
// profile entry reached through the airlock's proxy. Each is an alias of brokercall's own, which
// remains the one place their behaviour is described and changed.
// SessionClient.EnrollPod logs in and enrolls a service's pod in memory with its projected token,
// using the same pod claims and login/proof signing as the CLI.
type (
	SessionClient     = brokercall.Client
	ProofSigner       = brokercall.ProofSigner
	Signer            = brokercall.Signer
	Reenroller        = brokercall.Reenroller
	KeySigner         = brokercall.KeySigner
	APIError          = brokercall.APIError
	SignError         = brokercall.SignError
	RefusedBeforeCall = brokercall.RefusedBeforeCall
	UnreachableError  = brokercall.UnreachableError
	CutOffError       = brokercall.CutOffError
	SecretDecision    = brokercall.SecretDecision
	RequestResult     = brokercall.RequestResult
	RequestDecision   = brokercall.RequestDecision
	RequestStatus     = brokercall.RequestStatus
	GrantValues       = brokercall.GrantValues
	AirlockRelease    = brokercall.AirlockRelease
	AirlockName       = brokercall.AirlockName
	ReleaseCall       = brokercall.ReleaseCall
	Grant             = brokercall.Grant
	SelfResult        = brokercall.SelfResult
	GrantAsk          = brokercall.GrantAsk
	GrantAnswer       = brokercall.GrantAnswer
	DeniedError       = brokercall.DeniedError
	Answered          = brokercall.Answered
	Rotating          = brokercall.Rotating
)

// The session routes' errors a caller tells apart (brokercall).
var (
	ErrNothingSent       = brokercall.ErrNothingSent
	ErrValueReleased     = brokercall.ErrValueReleased
	ErrProxyRefusedGrant = brokercall.ErrProxyRefusedGrant
	ErrNoGrant           = brokercall.ErrNoGrant
)

// The broker's answer id header, the codes a session's caller reads, and the most repositories one
// request's target names (brokercall).
const (
	AnswerIDHeader        = brokercall.AnswerIDHeader
	EnrollmentEndedCode   = brokercall.EnrollmentEndedCode
	IssuerUnavailable     = brokercall.IssuerUnavailable
	MaxTargetRepositories = brokercall.MaxTargetRepositories
)

// NewSessionClient forwards to brokercall.New: the session routes of the broker at base, called
// over httpClient, which refuses redirects (redirects.Refused) and whose timeout outlasts the
// broker's longest held read of a request (record.MaxRequestWaitSeconds).
func NewSessionClient(base cipheraddr.Address, httpClient *http.Client) *SessionClient {
	return brokercall.New(base, httpClient)
}

// AirlockTransport forwards to brokercall.AirlockTransport: a RoundTripper through release's proxy
// with its CA and the placeholder of name.
func AirlockTransport(release *AirlockRelease, name string) (http.RoundTripper, error) {
	return brokercall.AirlockTransport(release, name)
}

// EnrollmentNotLive forwards to brokercall.EnrollmentNotLive: whether err is the broker's refusal
// of a proof naming an enrollment it no longer holds.
func EnrollmentNotLive(err error) bool { return brokercall.EnrollmentNotLive(err) }
