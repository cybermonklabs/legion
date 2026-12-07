package gcp_test

//ci:reads packages/envoy/cmd/dispatch/testdata/signin-domain-vectors.json readDispatchDomainVectors reads it with os.ReadFile ../../cmd/dispatch/testdata/signin-domain-vectors.json

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

// dispatchDomainVectors are the DISPATCH_SIGNIN_DOMAIN values Dispatch accepts and refuses.
// The server and the component each read the same file and check their own copy of the rule.
// .github/scripts/ci_job_reads.py declares this read, so a change to the file alone runs this
// module's job too.
type dispatchDomainVectors struct {
	SignInDomain dispatchDomainVectorSet `json:"signInDomain"`
}

type dispatchDomainVectorSet struct {
	Accepted []string `json:"accepted"`
	Refused  []string `json:"refused"`
}

// readDispatchDomainVectors reads the shared vectors, refusing a set with nothing in it, which would
// otherwise pass every test that reads it.
func readDispatchDomainVectors(t *testing.T) dispatchDomainVectors {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "cmd", "dispatch", "testdata", "signin-domain-vectors.json"))
	require.NoError(t, err)
	var vectors dispatchDomainVectors
	require.NoError(t, json.Unmarshal(raw, &vectors))
	require.NotEmpty(t, vectors.SignInDomain.Accepted, "the vectors hold signInDomain values Dispatch takes")
	require.NotEmpty(t, vectors.SignInDomain.Refused, "the vectors hold signInDomain values Dispatch refuses")
	return vectors
}

// requireDispatchJudgesDomainsAsDispatchDoes compares every vector against the resolver,
// including the trimmed value the accepted input renders.
func requireDispatchJudgesDomainsAsDispatchDoes(t *testing.T, vectors dispatchDomainVectorSet) {
	t.Helper()
	for i, domain := range vectors.Accepted {
		t.Run(fmt.Sprintf("accepted %d", i), func(t *testing.T) {
			args := dispatchArgs()
			args.SignInDomain = domain
			settings, err := gcp.ResolveDispatch(args)
			require.NoError(t, err, "signInDomain %q, which Dispatch takes", domain)
			require.Equal(t, strings.TrimSpace(domain), settings.SignInDomain, "signInDomain %q renders trimmed", domain)
		})
	}
	for i, domain := range vectors.Refused {
		t.Run(fmt.Sprintf("refused %d", i), func(t *testing.T) {
			args := dispatchArgs()
			args.SignInDomain = domain
			_, err := gcp.ResolveDispatch(args)
			require.Error(t, err, "signInDomain %q, which Dispatch refuses", domain)
			requireInputError(t, err, "signInDomain")
		})
	}
}

// signInDomain is held to the rule Dispatch holds DISPATCH_SIGNIN_DOMAIN to at boot, under Google
// sign-in and under IAP alike: trimmed of surrounding whitespace, a lowercase DNS name in ASCII of
// two labels or more, each of at most 63 characters, and at most 253 characters in all. A padded
// domain renders trimmed on the pod, under Google sign-in and under IAP.
func TestDispatchTakesTheSignInDomainsDispatchTakes(t *testing.T) {
	t.Parallel()
	requireDispatchJudgesDomainsAsDispatchDoes(t, readDispatchDomainVectors(t).SignInDomain)
	t.Run("a padded domain renders trimmed", func(t *testing.T) {
		for _, row := range []struct {
			name string
			args func() *gcp.DispatchArgs
			run  func(*testing.T, *gcp.DispatchArgs) (*pulumitest.Mocks, error)
		}{
			{"Google sign-in", dispatchArgs, func(t *testing.T, a *gcp.DispatchArgs) (*pulumitest.Mocks, error) { return runDispatch(t, a, true) }},
			{"IAP", dispatchIAPArgs, func(t *testing.T, a *gcp.DispatchArgs) (*pulumitest.Mocks, error) {
				return runDispatchWithProviders(t, "example-dispatch", a, newGCPProvider, newRandomProvider)
			}},
		} {
			t.Run(row.name, func(t *testing.T) {
				args := row.args()
				args.SignInDomain = " example.com\n"
				m, err := row.run(t, args)
				require.NoError(t, err)
				require.Equal(t, "example.com", appEnv(t, m)["DISPATCH_SIGNIN_DOMAIN"])
			})
		}
	})
}
