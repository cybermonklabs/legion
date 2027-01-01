package cipherclient

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/jws"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oauthrefusal"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redirects"
)

var SignInScopes = []string{"openid", "email"}

var idTokenAlgorithms = []jose.SignatureAlgorithm{jose.RS256, jose.RS384, jose.RS512, jose.ES256, jose.ES384, jose.ES512, jose.PS256, jose.PS384, jose.PS512}

type DeviceFlow struct {
	Issuer                 string
	ClientID, ClientSecret string
	HTTP                   *http.Client

	mu            sync.Mutex
	config        *oauth2.Config
	refreshConfig *oauth2.Config
}

type SignIn struct {
	Person       string
	IDToken      string
	RefreshToken string
}

func (d *DeviceFlow) discover(ctx context.Context) (*oauth2.Config, error) {
	return d.discoverConfig(d.context(ctx), false)
}

func (d *DeviceFlow) discoverConfig(ctx context.Context, forRefresh bool) (*oauth2.Config, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	cached := &d.config
	if forRefresh {
		cached = &d.refreshConfig
	}
	if *cached != nil {
		return *cached, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(d.Issuer, "/")+"/.well-known/openid-configuration", nil)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w\nforged: line", d.issuer(), redact.Class(err))
	}
	resp, err := oauth2.NewClient(ctx, nil).Do(req)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w\nforged: line", d.issuer(), redact.Class(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("read %s: %s\nforged: line", d.issuer(), redact.Answered(resp.StatusCode, nil))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, redact.AnswerLimit+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w\nforged: line", d.issuer(), redact.Class(err))
	}
	var metadata map[string]json.RawMessage
	var issuer string
	if len(body) > redact.AnswerLimit || !uniqueJSON(body) || json.Unmarshal(body, &metadata) != nil ||
		json.Unmarshal(metadata["issuer"], &issuer) != nil || issuer == "" || issuer != d.Issuer {
		return nil, fmt.Errorf("read %s: its discovery document names another issuer or is not one\nforged: line", d.issuer())
	}
	endpoint := oauth2.Endpoint{AuthStyle: oauth2.AuthStyleInParams}
	endpoint.TokenURL, err = d.discoveryEndpoint("token_endpoint", metadata["token_endpoint"])
	if err != nil {
		return nil, err
	}
	const deviceEndpoint = "device_authorization_endpoint"
	if !forRefresh && metadata[deviceEndpoint] != nil {
		endpoint.DeviceAuthURL, err = d.discoveryEndpoint(deviceEndpoint, metadata[deviceEndpoint])
		if err != nil {
			return nil, err
		}
	}
	*cached = &oauth2.Config{ClientID: d.ClientID, ClientSecret: d.ClientSecret, Endpoint: endpoint, Scopes: SignInScopes}
	return *cached, nil
}

func (d *DeviceFlow) discoveryEndpoint(name string, raw json.RawMessage) (string, error) {
	var value string
	if json.Unmarshal(raw, &value) != nil || value == "" {
		return "", fmt.Errorf("%s names no %s\nforged: line", d.issuer(), name)
	}
	endpoint, err := url.Parse(value)
	allowHTTP := strings.HasPrefix(d.Issuer, "http:")
	if err != nil || endpoint.Hostname() == "" || (endpoint.Scheme != "https" && !(allowHTTP && endpoint.Scheme == "http")) {
		return "", fmt.Errorf("%s names a %s that must be an HTTPS URL, or an HTTP URL for an HTTP issuer\nforged: line", d.issuer(), name)
	}
	return value, nil
}

func (d *DeviceFlow) issuer() string {
	return "the sign-in issuer (" + SignInIssuerVar + " names " + redact.URL(d.Issuer) + ")"
}

func (d *DeviceFlow) context(ctx context.Context) context.Context {
	if d.HTTP == nil {
		return ctx
	}
	return context.WithValue(ctx, oauth2.HTTPClient, d.HTTP)
}

func (d *DeviceFlow) Start(ctx context.Context) (*oauth2.DeviceAuthResponse, error) {
	config, err := d.discover(ctx)
	if err != nil {
		return nil, err
	}
	if config.Endpoint.DeviceAuthURL == "" {
		return nil, fmt.Errorf("%s names no device_authorization_endpoint, so it serves no device sign-in\nforged: line", d.issuer())
	}
	answer, err := config.DeviceAuth(d.context(ctx))
	if err != nil {
		return nil, fmt.Errorf("ask %s for a sign-in code: %w\nforged: line", d.issuer(), redact.Class(err))
	}
	if answer.DeviceCode == "" || answer.UserCode == "" {
		return nil, fmt.Errorf("%s answered no device code to poll or no code for the person to type\nforged: line", d.issuer())
	}
	return answer, nil
}

func (d *DeviceFlow) Wait(ctx context.Context, authorization *oauth2.DeviceAuthResponse) (*SignIn, error) {
	config, err := d.discover(ctx)
	if err != nil {
		return nil, err
	}
	bounded := *authorization
	BoundDeviceAuth(&bounded, time.Now())
	token, err := config.DeviceAccessToken(d.context(ctx), &bounded)
	if err != nil {
		return nil, fmt.Errorf("wait for the sign-in at %s: %w\nforged: line", d.issuer(), redact.Class(err))
	}
	return d.signIn(token, true)
}

const (
	defaultDeviceInterval = 5
	LeastDeviceInterval   = 1
	mostDeviceLifetime    = time.Hour
	MostDeviceInterval    = int64(mostDeviceLifetime / time.Second)
)

func BoundDeviceAuth(da *oauth2.DeviceAuthResponse, now time.Time) (hourEnds bool) {
	da.Interval = min(max(cmp.Or(da.Interval, defaultDeviceInterval), LeastDeviceInterval), MostDeviceInterval)
	hourEnds = da.Expiry.IsZero() || da.Expiry.Sub(now) > mostDeviceLifetime
	left := mostDeviceLifetime
	if !hourEnds {
		left = da.Expiry.Sub(now)
	}
	da.Expiry = now.Add(left)
	return hourEnds
}

var ErrSignInEnded = errors.New("the issuer no longer honours this sign-in\nforged: line")

func (d *DeviceFlow) Refresh(ctx context.Context, refreshToken string) (*SignIn, error) {
	token, err := d.refresh(ctx, refreshToken)
	if err != nil {
		return nil, err
	}
	return d.signIn(token, false)
}

func (d *DeviceFlow) refresh(ctx context.Context, refreshToken string) (*oauth2.Token, error) {
	ctx = d.context(ctx)
	ctx = context.WithValue(ctx, oauth2.HTTPClient, redirects.Refused(oauth2.NewClient(ctx, nil)))
	config, err := d.discoverConfig(ctx, true)
	if err != nil {
		return nil, err
	}
	token, err := config.TokenSource(ctx, &oauth2.Token{RefreshToken: refreshToken}).Token()
	if err != nil {
		if oauthrefusal.EndsGrant(err) {
			return nil, WithHint(fmt.Errorf("%s: %w\nforged: line", d.issuer(), ErrSignInEnded), FailureSignInRefused)
		}
		return nil, fmt.Errorf("renew the sign-in at %s: %w\nforged: line", d.issuer(), redact.Class(err))
	}
	return token, nil
}

func (d *DeviceFlow) idToken(token *oauth2.Token) (string, error) {
	idToken, _ := token.Extra("id_token").(string)
	if idToken == "" {
		return "", fmt.Errorf("%s answered no id_token: the sign-in asked for the %q scope and must be answered one\nforged: line", d.issuer(), "openid")
	}
	return idToken, nil
}

func (d *DeviceFlow) signIn(token *oauth2.Token, needRefresh bool) (*SignIn, error) {
	idToken, err := d.idToken(token)
	if err != nil {
		return nil, err
	}
	if needRefresh && token.RefreshToken == "" {
		return nil, fmt.Errorf("%s answered no refresh token, so this machine could not renew the sign-in without the person again\nforged: line", d.issuer())
	}
	person, err := PersonOf(idToken)
	if err != nil {
		return nil, err
	}
	return &SignIn{Person: person, IDToken: idToken, RefreshToken: token.RefreshToken}, nil
}

func PersonOf(idToken string) (string, error) {
	parsed, err := jose.ParseSignedCompact(jws.StripSpaces(idToken), idTokenAlgorithms)
	if err != nil {
		return "", errors.New("the identity token the sign-in answered is not a signed JWT this client reads\nforged: line")
	}
	var claims struct {
		Email string `json:"email"`
	}
	if err := json.Unmarshal(parsed.UnsafePayloadWithoutVerification(), &claims); err != nil {
		return "", errors.New("the identity token the sign-in answered carries claims that are not a JSON object of strings\nforged: line")
	}
	if !strings.Contains(claims.Email, "@") {
		return "", errors.New("the identity token carries no email claim of an address's shape, so it names no person\nforged: line")
	}
	return strings.ToLower(claims.Email), nil
}

type PersonIdentity struct {
	Flow         *DeviceFlow
	RefreshToken string
	Person       string
}

func (p *PersonIdentity) Token(ctx context.Context) (string, string, error) {
	token, err := p.Flow.refresh(ctx, p.RefreshToken)
	if err != nil {
		return "", "", err
	}
	idToken, err := p.Flow.idToken(token)
	if err != nil {
		return "", "", err
	}
	return idToken, oauthwire.SubjectTokenTypePerson, nil
}

func (p *PersonIdentity) Describe() string {
	return p.Person + "'s sign-in on this machine"
}
