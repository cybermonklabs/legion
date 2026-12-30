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

const GoogleAccountCacheTTL = 30 * time.Second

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
	TTL               time.Duration

	metadataToken func(context.Context, string) (string, error)

	mu         sync.Mutex
	cached     string
	readAt     time.Time
	flight     singleflight.Group
	accessOnce sync.Once
	access     oauth2.TokenSource
}

func NewGoogleAccount(audience string) *GoogleAccount {
	return &GoogleAccount{Audience: audience, TTL: GoogleAccountCacheTTL, MintTimeout: GoogleAccountMintTimeout}
}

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
		return g.mint(context.Background(), g.HTTP)
	}
	read := g.metadataToken
	if read == nil {
		read = googleidentity.Token
	}
	token, err := read(context.Background(), g.Audience)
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

func (g *GoogleAccount) mint(ctx context.Context, client *http.Client) (string, error) {
	token, err := g.generateIDToken(ctx, client)
	if err != nil {
		return "", fmt.Errorf("brokertoken: mint the Google identity token of %s for %s at IAM Service Account Credentials: %w", g.ServiceAccount, g.Audience, err)
	}
	return token, nil
}

func (g *GoogleAccount) generateIDToken(ctx context.Context, client *http.Client) (string, error) {
	bound := g.MintTimeout
	if bound <= 0 {
		bound = GoogleAccountMintTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, bound)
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
	resp, err := redirects.Refused(cmp.Or(client, http.DefaultClient)).Do(req)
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
