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
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/redirects"
)

const GoogleAccountMintTimeout = 10 * time.Second

const googleIAMCredentialsURL = "https://iamcredentials.googleapis.com"

const (
	maxMintAnswer  = 1 << 20
	maxMintRefusal = 512
)

type GoogleAccount struct {
	Audience          string
	ServiceAccount    string
	IAMCredentialsURL string
	HTTP              *http.Client
	MintTimeout       time.Duration

	metadataToken func(context.Context, string) (string, error)

	heldToken
	flight     singleflight.Group
	accessOnce sync.Once
	access     oauth2.TokenSource
}

func NewGoogleAccount(audience string) *GoogleAccount {
	return &GoogleAccount{Audience: audience, MintTimeout: GoogleAccountMintTimeout}
}

func (g *GoogleAccount) Read() (string, error) {
	return g.ReadContext(context.Background())
}

// ReadContext returns the held identity token, or the token of the one read that every caller
// waiting for it shares. A caller whose ctx ends stops waiting, and the read goes on for the others.
func (g *GoogleAccount) ReadContext(ctx context.Context) (string, error) {
	if token, held := g.current(); held {
		return token, nil
	}
	flight := g.flight.DoChan(g.Audience, func() (any, error) { return g.renew() })
	select {
	case answer := <-flight:
		if answer.Err != nil {
			return "", answer.Err
		}
		return answer.Val.(string), nil
	case <-ctx.Done():
		return "", fmt.Errorf("brokertoken: wait for the Google identity token for %s: %w", g.Audience, ctx.Err())
	}
}

func (g *GoogleAccount) renew() (string, error) {
	if token, held := g.current(); held {
		return token, nil
	}
	token, err := g.read()
	if err != nil {
		return "", err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.keepLocked(token); err != nil {
		return "", fmt.Errorf("brokertoken: read the Google identity token for %s: %w", g.Audience, err)
	}
	return token, nil
}

func (g *GoogleAccount) read() (string, error) {
	if g.ServiceAccount != "" {
		return g.mint()
	}
	read := g.metadataToken
	if read == nil {
		read = func(ctx context.Context, audience string) (string, error) {
			return googleidentity.TokenWithEnv(ctx, audience, os.Getenv)
		}
	}
	token, err := read(context.Background(), g.Audience)
	if err != nil {
		return "", fmt.Errorf("brokertoken: read this machine's Google identity token for %s: %w", g.Audience, err)
	}
	return token, nil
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
	g.accessOnce.Do(func() { g.access = oauth2.ReuseTokenSource(nil, googleidentity.AccessTokenSourceWithEnv(os.Getenv)) })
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
