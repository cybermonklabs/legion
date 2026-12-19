package cipherclient

import (
	"fmt"
	"testing"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redact/redacttest"
)

// The box print test of this package's holders: each holds the probe in every box field, and its
// twins have the same shape with the probe as a string there (redacttest.PrintTest).

type refusedErrorTwin struct {
	status            int
	code, description string
	Identity          string
	answer            *oauth2.RetrieveError
}

func (e *refusedErrorTwin) Error() string {
	return fmt.Sprintf("the secrets broker refused %s: HTTP %d %s: %s", e.Identity, e.status, e.code, e.description)
}

type refusedErrorExported struct {
	Status            int
	Code, Description string
	Identity          string
}

type tokenAnswerTwin struct {
	AccessToken         string              `json:"access_token"`
	TokenType           string              `json:"token_type"`
	IssuedTokenType     string              `json:"issued_token_type"`
	ExpiresIn           string              `json:"expires_in"`
	RefreshToken        string              `json:"refresh_token"`
	CredentialID        string              `json:"credential_id"`
	CredentialExpiresAt string              `json:"credential_expires_at"`
	Scope               string              `json:"scope"`
	ApproveRequest      *approveRequestTwin `json:"approve_request"`
	Error               string              `json:"error"`
	ErrorDescription    string              `json:"error_description"`
	Code                string              `json:"code"`
}

type approveRequestTwin struct {
	State           string `json:"state"`
	Code            string `json:"code"`
	ExpiresAt       string `json:"expires_at"`
	VerificationURI string `json:"verification_uri"`

	expiresAtNamed bool
}

type placeholderAnswerTwin struct {
	AccessToken     string                    `json:"access_token"`
	IssuedTokenType string                    `json:"issued_token_type"`
	ExpiresIn       string                    `json:"expires_in"`
	GrantID         string                    `json:"grant_id"`
	Proxy           *oauthwire.AirlockRelease `json:"proxy"`
}

func TestEachHolderPrintsNoSecretByAnyPrinterAtAnyPlacement(t *testing.T) {
	code, words := redact.NewRemoteText(redacttest.Code), redact.NewRemoteText(redacttest.Words)
	for _, h := range []redacttest.Holder{
		{
			Name:     "cipherclient.RefusedError",
			Kind:     "error",
			Boxed:    newRefusedError(refusedIdentity(projectedStub()), 400, code, words),
			Same:     &refusedErrorTwin{400, redacttest.Code, redacttest.Words, refusedIdentity(projectedStub()), redact.NewRetrieveError(400, code, words)},
			Exported: &refusedErrorExported{400, redacttest.Code, redacttest.Words, refusedIdentity(projectedStub())},
		},
		{
			Name: "cipherclient.tokenAnswer",
			Kind: "fields",
			Boxed: tokenAnswer{
				TokenType: code, ExpiresIn: redact.RemoteNumber{RemoteText: words},
				CredentialExpiresAt: words, Error: code, ErrorDescription: words, Code: code,
			},
			Same: tokenAnswerTwin{
				TokenType: redacttest.Code, ExpiresIn: redacttest.Words,
				CredentialExpiresAt: redacttest.Words, Error: redacttest.Code, ErrorDescription: redacttest.Words, Code: redacttest.Code,
			},
			Exported: tokenAnswerTwin{
				TokenType: redacttest.Code, ExpiresIn: redacttest.Words,
				CredentialExpiresAt: redacttest.Words, Error: redacttest.Code, ErrorDescription: redacttest.Words, Code: redacttest.Code,
			},
		},
		{
			Name:     "cipherclient.approveRequestAnswer",
			Kind:     "fields",
			Boxed:    approveRequestAnswer{ExpiresAt: words},
			Same:     approveRequestTwin{ExpiresAt: redacttest.Words},
			Exported: approveRequestTwin{ExpiresAt: redacttest.Words},
		},
		{
			Name:     "cipherclient.placeholderAnswer",
			Kind:     "fields",
			Boxed:    placeholderAnswer{ExpiresIn: redact.RemoteNumber{RemoteText: words}},
			Same:     placeholderAnswerTwin{ExpiresIn: redacttest.Words},
			Exported: placeholderAnswerTwin{ExpiresIn: redacttest.Words},
		},
	} {
		t.Run(h.Name, func(t *testing.T) { redacttest.PrintTest(t, h) })
	}
}
