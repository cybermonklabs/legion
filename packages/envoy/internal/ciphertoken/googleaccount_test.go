// googleaccount_test.go drives the reader of a Google identity token both ways it reads one. This
// machine's own, against a stub metadata server: how long it reuses what it read, and what
// concurrent readers of a cold cache cost, which on a listener is the per-request authentication
// path (introspect.go). And a named service account's, minted at generateIdToken against
// ciphertokentest's metadata server and IAM stands-in: the call's shape, the one mint concurrent
// readers share, and that a mint that fails, redirects or stalls is an error with no fallback.
package ciphertoken_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/googleidentity"
)

const metadataAudience = "https://broker.test"

func stubMetadata(t *testing.T, handler http.HandlerFunc) *atomic.Int64 {
	t.Helper()
	var asked atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	t.Setenv(googleidentity.MetadataHostVar, strings.TrimPrefix(server.URL, "http://"))
	return &asked
}

func TestGoogleAccountReadsAgainOnceItsCacheLapses(t *testing.T) {
	var minted atomic.Int64
	asked := stubMetadata(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, "token-%d\n", minted.Add(1))
	})
	account := ciphertoken.NewGoogleAccount(metadataAudience)

	first, err := account.Read()
	if err != nil || first != "token-1" {
		t.Fatalf("the first read = %q, %v; want the stub's first token", first, err)
	}
	if cached, err := account.Read(); err != nil || cached != first {
		t.Fatalf("the read inside the TTL = %q, %v; want the cached %q", cached, err, first)
	}
	if got := asked.Load(); got != 1 {
		t.Fatalf("the metadata server was asked %d times inside the TTL, want 1", got)
	}

	account.TTL = 0
	if second, err := account.Read(); err != nil || second != "token-2" {
		t.Fatalf("the read past the TTL = %q, %v; want the stub's second token", second, err)
	}
	if got := asked.Load(); got != 2 {
		t.Errorf("the metadata server was asked %d times across a lapsed cache, want 2", got)
	}
}

func TestGoogleAccountSharesOneMetadataReadBetweenConcurrentReaders(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const readers = 8
		release := make(chan struct{})
		letGo := sync.OnceFunc(func() { close(release) })
		defer letGo()
		refused := errors.New("metadata read refused")
		var asked atomic.Int64
		account := ciphertoken.NewGoogleAccount(metadataAudience)
		ciphertoken.SetMetadataReadForTest(account, func(_ context.Context, audience string) (string, error) {
			asked.Add(1)
			if audience != metadataAudience {
				t.Errorf("metadata read for %q; want %q", audience, metadataAudience)
			}
			<-release
			return "", refused
		})

		var done sync.WaitGroup
		for range readers {
			done.Go(func() {
				token, err := account.Read()
				if token != "" || !errors.Is(err, refused) || !strings.Contains(err.Error(), metadataAudience) {
					t.Errorf("Read = %q, %v; want the metadata refusal naming the audience", token, err)
				}
			})
		}
		synctest.Wait()
		if got := asked.Load(); got != 1 {
			t.Errorf("metadata reads in flight = %d for %d readers; want one shared read", got, readers)
		}
		letGo()
		done.Wait()
		if got := asked.Load(); got != 1 {
			t.Errorf("metadata reads after all readers return = %d; want one", got)
		}
		if token, err := account.Read(); token != "" || !errors.Is(err, refused) || asked.Load() != 2 {
			t.Errorf("the next Read = %q, %v after %d total metadata reads; want a new read, not a cached failure", token, err, asked.Load())
		}
	})
}

const (
	judgeAccount    = "judge-model@example-project.iam.gserviceaccount.com"
	gatewayAudience = "https://gateway.example"
)

const (
	mintPath   = "/v1/projects/-/serviceAccounts/" + judgeAccount + ":generateIdToken"
	mintPrefix = "brokertoken: mint the Google identity token of " + judgeAccount + " for " + gatewayAudience + " at IAM Service Account Credentials: "
)

func mintingAccount(iam *ciphertokentest.IAMStand) *ciphertoken.GoogleAccount {
	account := ciphertoken.NewGoogleAccount(gatewayAudience)
	account.ServiceAccount = judgeAccount
	account.IAMCredentialsURL = iam.Server.URL
	return account
}

func TestGoogleAccountWithNoServiceAccountReadsTheMetadataIdentityAndAsksIAMNothing(t *testing.T) {
	metadata := ciphertokentest.NewMetadataStand(t)
	iam := ciphertokentest.NewIAMStand(t)
	account := ciphertoken.NewGoogleAccount(gatewayAudience)
	account.IAMCredentialsURL = iam.Server.URL

	if token, err := account.Read(); err != nil || token != ciphertokentest.MetadataIdentityToken {
		t.Fatalf("Read = %q, %v; want the metadata server's identity token", token, err)
	}
	if got := iam.Requests(); len(got) != 0 {
		t.Errorf("IAM Service Account Credentials got %v; want no request from a reader with no service account", got)
	}
	if got := metadata.Paths(); len(got) != 1 || got[0] != ciphertokentest.MetadataIdentityPath {
		t.Errorf("the metadata server got %v; want the identity path alone, and no access token read", got)
	}
}

func TestGoogleAccountWithAServiceAccountMintsItsIdentityTokenAtGenerateIdToken(t *testing.T) {
	metadata := ciphertokentest.NewMetadataStand(t)
	iam := ciphertokentest.NewIAMStand(t)
	account := mintingAccount(iam)

	if token, err := account.Read(); err != nil || token != ciphertokentest.IAMIdentityToken {
		t.Fatalf("Read = %q, %v; want the token generateIdToken minted", token, err)
	}
	requests := iam.Requests()
	if len(requests) != 1 {
		t.Fatalf("IAM Service Account Credentials got %d requests; want the one mint", len(requests))
	}
	mint := requests[0]
	if mint.Method != http.MethodPost || mint.Path != mintPath {
		t.Errorf("the mint was %s %s; want POST %s", mint.Method, mint.Path, mintPath)
	}
	if mint.Body["includeEmail"] != true || mint.Body["audience"] != gatewayAudience || len(mint.Body) != 2 {
		t.Errorf("the mint asked %v; want includeEmail true and the audience %s, and nothing else", mint.Body, gatewayAudience)
	}
	if want := "Bearer " + ciphertokentest.MetadataAccessBearer; mint.Authorization != want {
		t.Errorf("the mint carried Authorization %q; want %q, the pod's own access token", mint.Authorization, want)
	}
	if got := metadata.Asked(ciphertokentest.MetadataIdentityPath); got != 0 {
		t.Errorf("the metadata server's identity path was asked %d times; want none on the mint route", got)
	}

	if token, err := account.Read(); err != nil || token != ciphertokentest.IAMIdentityToken {
		t.Fatalf("the read inside the TTL = %q, %v; want the cached mint", token, err)
	}
	if got := len(iam.Requests()); got != 1 {
		t.Errorf("IAM Service Account Credentials got %d requests over two reads inside the TTL; want 1", got)
	}
	if got := metadata.Paths(); len(got) != 1 {
		t.Errorf("the metadata server got %v over two reads inside the TTL; want the one access-token read", got)
	}
}

func TestGoogleAccountWithAServiceAccountSharesOneMintAmongConcurrentReaders(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const readers = 8
		release := make(chan struct{})
		letGo := sync.OnceFunc(func() { close(release) })
		defer letGo()
		var asked atomic.Int64
		account := mintingAccountOn(testRoundTrip(func(r *http.Request) (*http.Response, error) {
			defer r.Body.Close()
			asked.Add(1)
			<-release
			return mintedGoogleToken(r), nil
		}))
		account.TTL = 0

		var done sync.WaitGroup
		for range readers {
			done.Go(func() {
				if token, err := account.Read(); err != nil || token != ciphertokentest.IAMIdentityToken {
					t.Errorf("Read = %q, %v; want the shared mint's token", token, err)
				}
			})
		}
		synctest.Wait()
		if got := asked.Load(); got != 1 {
			t.Errorf("mints in flight = %d for %d readers; want one shared mint", got, readers)
		}
		letGo()
		done.Wait()
		if got := asked.Load(); got != 1 {
			t.Errorf("mints after all readers return = %d; want one", got)
		}
	})
}

func mintingAccountOn(transport http.RoundTripper) *ciphertoken.GoogleAccount {
	account := ciphertoken.NewGoogleAccount(gatewayAudience)
	account.ServiceAccount = judgeAccount
	account.IAMCredentialsURL = "https://iamcredentials.test"
	account.HTTP = &http.Client{Transport: transport}
	ciphertoken.SetMintBearerForTest(account, ciphertokentest.MetadataAccessBearer)
	return account
}

func mintedGoogleToken(r *http.Request) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader(`{"token":"` + ciphertokentest.IAMIdentityToken + `"}`)),
		Request:    r,
	}
}

func TestGoogleAccountWithARefusedMintIsAnErrorAndNoFallback(t *testing.T) {
	metadata := ciphertokentest.NewMetadataStand(t)
	iam := ciphertokentest.NewIAMStand(t)
	const refusal = `{"error":{"code":403,"message":"Permission 'iam.serviceAccounts.getOpenIdToken' denied on resource (or it may not exist).","status":"PERMISSION_DENIED"}}`
	iam.AnswersStatus(http.StatusForbidden, refusal+strings.Repeat(" ", 512)+"past-the-cut")
	account := mintingAccount(iam)

	token, err := account.Read()
	if token != "" || err == nil {
		t.Fatalf("Read = %q, %v; want no token and an error", token, err)
	}
	text := err.Error()
	if !strings.HasPrefix(text, mintPrefix) {
		t.Errorf("the error %q does not open with %q", text, mintPrefix)
	}
	for _, want := range []string{"HTTP 403", "PERMISSION_DENIED"} {
		if !strings.Contains(text, want) {
			t.Errorf("the error %q does not carry %q", text, want)
		}
	}
	if strings.Contains(text, "past-the-cut") {
		t.Errorf("the error %q carries Google's body past 512 bytes", text)
	}
	for _, held := range []string{ciphertokentest.MetadataAccessBearer, ciphertokentest.MetadataIdentityToken} {
		if strings.Contains(text, held) {
			t.Errorf("the error %q holds the token %q", text, held)
		}
	}
	if got := metadata.Asked(ciphertokentest.MetadataIdentityPath); got != 0 {
		t.Errorf("the metadata server's identity path was asked %d times; a refused mint falls back to nothing", got)
	}
}

func TestGoogleAccountWithAServiceAccountFollowsNoRedirect(t *testing.T) {
	ciphertokentest.NewMetadataStand(t)
	iam := ciphertokentest.NewIAMStand(t)
	elsewhere := ciphertokentest.NewIAMStand(t)
	iam.Redirects(elsewhere.Server.URL + mintPath)
	account := mintingAccount(iam)

	token, err := account.Read()
	if token != "" || err == nil || !strings.HasPrefix(err.Error(), mintPrefix) || !strings.Contains(err.Error(), "HTTP 307") {
		t.Fatalf("Read = %q, %v; want no token and an error naming the account, the audience and the 307", token, err)
	}
	if got := elsewhere.Requests(); len(got) != 0 {
		t.Errorf("the redirect's target got %v; want no request, and no access token", got)
	}
}

func TestGoogleAccountMintIsBounded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const bound = 300 * time.Millisecond
		asked := 0
		account := mintingAccountOn(testRoundTrip(func(r *http.Request) (*http.Response, error) {
			defer r.Body.Close()
			asked++
			select {
			case <-r.Context().Done():
				return nil, r.Context().Err()
			case <-time.After(5 * time.Second):
				return mintedGoogleToken(r), nil
			}
		}))
		account.MintTimeout = bound

		began := time.Now()
		token, err := account.Read()
		if token != "" || !errors.Is(err, context.DeadlineExceeded) || !strings.HasPrefix(err.Error(), mintPrefix) {
			t.Fatalf("Read = %q, %v; want no token and the deadline, naming the account and the audience", token, err)
		}
		if took := time.Since(began); took != bound || asked != 1 {
			t.Fatalf("Read took %s after %d IAM requests; want %s and one request", took, asked, bound)
		}
	})
}
