package cipherclient

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
)

// BrokerDeviceLoginClock drives the lifetime and polling of a device grant.
type BrokerDeviceLoginClock interface {
	Now() time.Time
	After(time.Duration) <-chan time.Time
}

// BrokerDeviceLoginOptions names the approver, the login file and the broker.
type BrokerDeviceLoginOptions struct {
	Broker    cipheraddr.Address
	Path      string
	Person    string
	Host      string
	Reason    string
	Scopes    []string
	UserAgent string
	HTTP      *http.Client
	Clock     BrokerDeviceLoginClock
}

// BrokerDeviceAuthorization is a pending device grant and its public verification instructions.
type BrokerDeviceAuthorization struct {
	UserCode                string
	VerificationURI         string
	VerificationURIComplete string
	ExpiresAt               time.Time
}

// BrokerDeviceLoginResult identifies an approved login without its key or tokens.
type BrokerDeviceLoginResult struct {
	CredentialID string
	ExpiresAt    time.Time
	Scopes       []string
	Replaced     string
	LockWarning  string
}

// StartBrokerDeviceLogin requests the code a person uses to approve the login.
func StartBrokerDeviceLogin(context.Context, BrokerDeviceLoginOptions) (*BrokerDeviceAuthorization, error) {
	return nil, errors.New("broker device authorization is unimplemented")
}

// Finish waits for approval and saves the login under the device-login lock.
func (*BrokerDeviceAuthorization) Finish(context.Context) (BrokerDeviceLoginResult, error) {
	return BrokerDeviceLoginResult{}, errors.New("broker device authorization is unimplemented")
}
