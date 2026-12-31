package ciphertest

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api/unreadablekeysettest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/dispatchread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectrepos"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
)

const BrokerDatabaseURLEnv = storetest.DatabaseURLEnv

func BrokerDatabaseURL(t testing.TB, params ...string) string { return storetest.URL(t, params...) }

type UnreadableKeySetAnswers = unreadablekeysettest.Answers

func ReadUnreadableKeySet(t testing.TB) UnreadableKeySetAnswers { return unreadablekeysettest.Read(t) }

type ProxyAuthority = proxyrulestest.Authority

func NewProxyAuthority(name string) (*ProxyAuthority, error) {
	return proxyrulestest.NewAuthority(name)
}

type (
	ProofVerifier   = proof.Verifier
	ProofEnrollment = proof.Enrollment
	RequestObject   = record.RequestObject
)

func VerifyRequestObject(compact, audience string, skew time.Duration, now time.Time) (RequestObject, error) {
	return record.VerifyRequestObject(compact, audience, skew, now)
}

type ProjectRepositoriesReader = projectrepos.Client

func NewProjectRepositoriesReader(baseURL string, account ciphertoken.Account, httpClient *http.Client) *ProjectRepositoriesReader {
	return projectrepos.New(baseURL, account, httpClient)
}

var ErrDispatchReadRefused = dispatchread.ErrBrokerRefused
