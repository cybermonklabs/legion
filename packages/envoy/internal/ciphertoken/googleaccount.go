package ciphertoken

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/redirects"
)

// GoogleAccountCacheTTL is how long a GoogleAccount reuses the token it last read. The metadata
// server mints an identity token that lives an hour, generateIdToken mints a service account's for
// an hour too, and the broker refuses a caller's token that lives longer than an hour from its
// issue (machine.MaxTokenLoginLifetime), so a token this fresh is never near expiry; the window is
// AccountTokenCacheTTL's for the reason that one is what it is, that a credential read once per
// call would be read once per request.
//
// It is a window rather than an expiry read from the token because nothing here parses a claim:
// internal/googleidentity reads the bytes and leaves every claim to the broker, and a reader that
// started decoding the token to find its 'exp' would be deciding how long to trust a credential
// from the credential itself.
const GoogleAccountCacheTTL = 30 * time.Second

// GoogleAccountMintTimeout is the one bound over a mint (GoogleAccount.ServiceAccount): the read
// of this pod's own access token and the generateIdToken call that spends it. It is
// internal/googleidentity's own bound for one metadata read, so neither of the reader's two routes
// holds a caller longer than the other, and a mint, which Google answers in well under a second,
// that takes this long is a fault rather than a slow network.
const GoogleAccountMintTimeout = 10 * time.Second

const googleIAMCredentialsURL = "https://iamcredentials.googleapis.com"

const (
	maxMintAnswer  = 1 << 20
	maxMintRefusal = 512
)

// GoogleAccount is the Account of a caller holding no Kubernetes token at all, whose identity is a
// Google identity token, read one of two ways.
//
// With ServiceAccount empty the token is this machine's own, which its metadata server mints for
// the service account the machine runs as (internal/googleidentity): a listener on a Compute
// Engine VM, whose calling service the broker resolves from the token's 'email' claim
// (BROKER_API_ACCOUNTS' Google half), so what a deployment names here is the audience alone; and
// the broker's model judge on a pod with a service account of its own.
//
// With ServiceAccount set the token is that account's, minted at IAM Service Account Credentials'
// generateIdToken with includeEmail, spending the OAuth access token the metadata server answers
// for this pod. That is the route Google gives an identity that has no identity token of its own,
// such as a pod that runs as a bare Workload Identity principal: its metadata server answers an
// access token and no identity token. The principal needs
// roles/iam.serviceAccountOpenIdTokenCreator on the account. On this route the metadata server's
// identity path is never asked, and no failure falls back to it: a deployment that named an
// account meant its calls to carry that account's token, and the pod's own would be a different
// caller.
//
// The access token comes from internal/googleidentity's metadata read rather than from Application
// Default Credentials, because their token read takes no context and retries past any bound this
// reader sets. The mint is this file's own call rather than internal/cipherclient's generateIDToken
// because internal/cipherclient and internal/googleidentity are paths release.yaml's
// LEGION_VERSION_ARGS names: changing either to share the call would release the Legion daemon for
// no change in its behaviour.
//
// Either token rotates as a projected one does, so it is asked for at call time and never once at
// boot.
type GoogleAccount struct {
	Audience          string
	ServiceAccount    string
	IAMCredentialsURL string
	HTTP              *http.Client
	MintTimeout       time.Duration
	TTL               time.Duration

	metadataToken func(context.Context, string) (string, error)

	mu         sync.Mutex
	cached     string
	readAt     time.Time
	flight     singleflight.Group
	accessOnce sync.Once
	access     oauth2.TokenSource
}

// NewGoogleAccount is a reader of this machine's Google identity token for audience, which Read
// asks the metadata server for at call time, caching what it reads for GoogleAccountCacheTTL. A
// caller that sets ServiceAccount before the first Read makes it a reader of that account's
// identity token instead, minted within GoogleAccountMintTimeout.
func NewGoogleAccount(audience string) *GoogleAccount {
	return &GoogleAccount{Audience: audience, TTL: GoogleAccountCacheTTL, MintTimeout: GoogleAccountMintTimeout}
}

// Read is the bearer a call presents: the identity token for Audience, this machine's own or
// ServiceAccount's, asked for again once the copy it cached is older than TTL. A metadata server
// that cannot be reached, or that answers no token, is an error naming the audience and no
// request at all, never an empty bearer for the broker to refuse: a machine identity this program
// cannot read is this deployment's own misconfiguration, as an unreadable projected token is. A
// mint that fails is an error too, which names the account and the audience before what failed,
// since the judge writes it into the audit row a person reads, and never names a token.
//
// The read runs on a context of its own rather than on the request's: one request going away must
// not leave the next one without the machine's identity, and the answer is cached for every
// caller. Its bound is internal/googleidentity's own 10-second timeout for the metadata server's
// identity token, and MintTimeout for a mint, one bound over both its access-token read and its
// call to generateIdToken.
//
// Readers that arrive while a read is in flight take its answer — the token, or the error it
// failed with — instead of each asking in turn, and the lock is released around the read rather
// than held across it. This is what keeps a metadata server or a generateIdToken that has stopped
// answering from costing the Nth queued caller N of the read's bounds: on a listener this read is
// on the per-request authentication path (introspect.go). The cost is that concurrent readers no
// longer get a failure each of their own, which is what the followers would have paid the bound
// for.
func (g *GoogleAccount) Read() (string, error) {
	if token, fresh := g.fresh(); fresh {
		return token, nil
	}
	shared, err, _ := g.flight.Do(g.Audience, func() (any, error) {
		if token, fresh := g.fresh(); fresh {
			return token, nil
		}
		token, err := g.read()
		if err != nil {
			return "", err
		}
		g.mu.Lock()
		g.cached, g.readAt = token, time.Now()
		g.mu.Unlock()
		return token, nil
	})
	if err != nil {
		return "", err
	}
	return shared.(string), nil
}

func (g *GoogleAccount) read() (string, error) {
	if g.ServiceAccount != "" {
		return g.mint()
	}
	var token string
	var err error
	if g.metadataToken != nil {
		token, err = g.metadataToken(context.Background(), g.Audience)
	} else {
		token, err = googleidentity.Token(context.Background(), g.Audience)
	}
	if err != nil {
		return "", fmt.Errorf("brokertoken: read this machine's Google identity token for %s: %w", g.Audience, err)
	}
	return token, nil
}

func (g *GoogleAccount) fresh() (string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cached != "" && time.Since(g.readAt) < g.TTL {
		return g.cached, true
	}
	return "", false
}

func (g *GoogleAccount) mint() (string, error) {
	token, err := g.generateIDToken()
	if err != nil {
		return "", fmt.Errorf("brokertoken: mint the Google identity token of %s for %s at IAM Service Account Credentials: %w", g.ServiceAccount, g.Audience, err)
	}
	return token, nil
}

func (g *GoogleAccount) generateIDToken() (string, error) {
	bound := g.MintTimeout
	if bound <= 0 {
		bound = GoogleAccountMintTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	access, err := g.accessToken(ctx)
	if err != nil {
		return "", fmt.Errorf("read this pod's own access token from the metadata server: %w", err)
	}
	endpoint := strings.TrimSuffix(cmp.Or(g.IAMCredentialsURL, googleIAMCredentialsURL), "/") +
		"/v1/projects/-/serviceAccounts/" + url.PathEscape(g.ServiceAccount) + ":generateIdToken"
	body, err := json.Marshal(map[string]any{"audience": g.Audience, "includeEmail": true})
	if err != nil {
		return "", fmt.Errorf("build the generateIdToken request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("build the generateIdToken request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+access)
	resp, err := redirects.Refused(cmp.Or(g.HTTP, http.DefaultClient)).Do(req)
	if err != nil {
		return "", fmt.Errorf("call generateIdToken: %w", err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxMintAnswer))
	if err != nil {
		return "", fmt.Errorf("read generateIdToken's answer: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		reason := bytes.TrimSpace(answer)
		reason = reason[:min(len(reason), maxMintRefusal)]
		return "", fmt.Errorf("generateIdToken answered HTTP %d: %s", resp.StatusCode, bytes.ToValidUTF8(reason, nil))
	}
	var minted struct {
		Token string `json:"token"`
	}
	if json.Unmarshal(answer, &minted) != nil || minted.Token == "" {
		return "", fmt.Errorf("generateIdToken answered HTTP %d with no token", resp.StatusCode)
	}
	return minted.Token, nil
}

func (g *GoogleAccount) accessToken(ctx context.Context) (string, error) {
	g.accessOnce.Do(func() { g.access = oauth2.ReuseTokenSource(nil, googleidentity.AccessTokenSource()) })
	source := g.access
	type answer struct {
		token *oauth2.Token
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		token, err := source.Token()
		answered <- answer{token, err}
	}()
	select {
	case a := <-answered:
		if a.err != nil {
			return "", a.err
		}
		return a.token.AccessToken, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}
