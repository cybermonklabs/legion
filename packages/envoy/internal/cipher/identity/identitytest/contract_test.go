package identitytest_test

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/identitytest"
	"github.com/sjawhar/envoy/internal/oidc"
)

const contractChild = "IDENTITYTEST_CONTRACT_CHILD"

type exampleProvider struct{ types []identity.TokenType }

func (p exampleProvider) Kind() identity.Kind              { return "example" }
func (p exampleProvider) TokenTypes() []identity.TokenType { return p.types }
func (p exampleProvider) Listings() []exchange.Listing     { return nil }
func (p exampleProvider) Principal(string) string          { return "" }
func (p exampleProvider) Decide(identity.Trade) (exchange.Claims, error) {
	return exchange.Claims{}, errors.New("the example provider decides no trade")
}

func fixtureOf(p exampleProvider) identitytest.Fixture {
	return identitytest.Fixture{
		New:      func(*testing.T, string, *oidc.Keys, string) identity.Provider { return p },
		Kind:     "example",
		Audience: "https://broker.example",
	}
}

func TestAProviderWithNoTradeRegistersNoTokenType(t *testing.T) {
	typed := exampleProvider{types: []identity.TokenType{{Name: "urn:example:params:oauth:token-type:example"}}}
	if os.Getenv(contractChild) != "" {
		identitytest.Contract(t, fixtureOf(typed))
		return
	}
	identitytest.Contract(t, fixtureOf(exampleProvider{}))

	child := exec.Command(os.Args[0], "-test.run=^TestAProviderWithNoTradeRegistersNoTokenType$")
	child.Env = append(os.Environ(), contractChild+"=1")
	out, err := child.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || !strings.Contains(string(out), "a fixture that lists no trade names a provider that registers no token type") {
		t.Fatalf("the contract over a provider that registers a token type and a fixture of no trade ended with %v and wrote:\n%s\nwant it failed for the token type", err, out)
	}
}
