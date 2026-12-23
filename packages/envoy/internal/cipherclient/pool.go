package cipherclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	// DefaultSecurityTokenServiceURL is Google's own security token service, where an external
	// credential is traded for a federated access token (RFC 8693 again, Google's spelling of
	// it: a JSON body with camelCase members rather than a form).
	DefaultSecurityTokenServiceURL = "https://sts.googleapis.com/v1/token"
	// DefaultIAMCredentialsURL is Google's own IAM Credentials service, whose generateIdToken
	// mints the identity token the broker reads.
	DefaultIAMCredentialsURL = "https://iamcredentials.googleapis.com"
	poolRequestedTokenType   = oauthwire.SubjectTokenTypeAccessToken
	poolScope                = "https://www.googleapis.com/auth/cloud-platform"
	poolTimeout              = 20 * time.Second
)

// PoolIdentity is the identity of a machine with no Google service account of its own: an
// external credential — the subject this deployment already holds, a projected Kubernetes token
// among them — traded at Google's security token service for a federated access token, which
// IAM Credentials' generateIdToken then spends to mint the Google identity token the broker
// reads. includeEmail is set on that mint, because the broker looks a machine up by the token's
// `email` claim and a token minted without it names no account at all.
//
// A token minted this way carries no google.compute_engine claims: it was minted off an
// instance. An exchange entry that pins a project or an instance name refuses it, and one that
// pins neither takes it, which is what the broker's own settings say.
type PoolIdentity struct {
	Subject                 Source
	Audience                string
	ServiceAccount          string
	TokenAudience           string
	SecurityTokenServiceURL string
	IAMCredentialsURL       string
	HTTP                    *http.Client
}

// Describe names the identity in every trade log line and error, by what its settings are where
// they are plainly that, and by the variable that names them otherwise: the token audience as
// internal/redact's allow-list prints a URL, beside MachineAudienceVar; the pool audience whole
// where it is a workload identity pool provider's resource name (poolProvider), else by
// PoolAudienceVar alone, since it is no http URL the allow-list could print; and the account where
// it is a service account's email or unique id (ServiceAccountWords), else by PoolAccountVar. A
// setting is where a person who pasted a credential in the wrong place puts it.
func (p *PoolIdentity) Describe() string {
	pool := "that " + PoolAudienceVar + " names"
	if poolProvider.MatchString(p.Audience) {
		pool = p.Audience + " (" + PoolAudienceVar + " names it)"
	}
	return "a Google identity token for " + redact.URL(p.TokenAudience) + " (" + MachineAudienceVar + " names the audience) minted through the workload identity pool " + pool + " as " + ServiceAccountWords(p.ServiceAccount, PoolAccountVar)
}

var poolProvider = regexp.MustCompile(`^//iam\.googleapis\.com/projects/[0-9]+/locations/global/workloadIdentityPools/[a-z0-9-]+/providers/[a-z0-9-]+$`)

var (
	serviceAccountEmail = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}@[a-z][a-z0-9-]*(?:\.[a-z][a-z0-9-]*)*\.gserviceaccount\.com$`)
	serviceAccountID    = regexp.MustCompile(`^[0-9]{1,32}$`)
)

// ServiceAccountShaped reports whether account has the shape of a Google service account's email
// or unique id: lower-case letters, digits and dashes in Google's own forms, no control character
// and nothing a pasted credential's text could pass as. A message prints an account Google or a
// setting named only where it is so shaped, agent-secrets' using line and userinfo refusal among
// them.
func ServiceAccountShaped(account string) bool {
	return serviceAccountEmail.MatchString(account) || serviceAccountID.MatchString(account)
}

// ServiceAccountWords is account as a message names it: whole where it has a service account's
// shape (ServiceAccountShaped), else as the service account setting names, which is not printed.
// agent-secrets names a credentials file's account by it too.
func ServiceAccountWords(account, setting string) string {
	if ServiceAccountShaped(account) {
		return account
	}
	return "the service account " + setting + " names (not printed: it has neither the shape of a service account's email nor of its unique id)"
}

// Token trades the external credential for a federated access token and spends it on one
// generateIdToken, answering the identity token that mint produced. Every error names the call
// that failed and never a token.
func (p *PoolIdentity) Token(ctx context.Context) (string, string, error) {
	subject, subjectType, err := p.Subject.Token(ctx)
	if err != nil {
		return "", "", fmt.Errorf("read the credential the workload identity pool federates: %w", err)
	}
	federated, err := p.federate(ctx, subject, subjectType)
	if err != nil {
		return "", "", err
	}
	token, err := generateIDToken(ctx, p.HTTP, p.IAMCredentialsURL, p.ServiceAccount, ServiceAccountWords(p.ServiceAccount, PoolAccountVar), p.TokenAudience, federated)
	if err != nil {
		return "", "", err
	}
	return token, oauthwire.SubjectTokenTypeGoogle, nil
}

func (p *PoolIdentity) federate(ctx context.Context, subject, subjectType string) (string, error) {
	endpoint := p.SecurityTokenServiceURL
	if endpoint == "" {
		endpoint = DefaultSecurityTokenServiceURL
	}
	body, err := json.Marshal(map[string]string{
		"audience":           p.Audience,
		"grantType":          GrantTypeTokenExchange,
		"requestedTokenType": poolRequestedTokenType,
		"scope":              poolScope,
		"subjectTokenType":   poolSubjectTokenType(subjectType),
		"subjectToken":       subject,
	})
	if err != nil {
		return "", fmt.Errorf("build the security token service request: %w", err)
	}
	var answer struct {
		AccessToken string `json:"access_token"`
	}
	if err := postGoogle(ctx, p.HTTP, endpoint, "", body, &answer); err != nil {
		return "", fmt.Errorf("trade this machine's credential at the security token service %s: %w", redact.URL(endpoint), err)
	}
	if answer.AccessToken == "" {
		return "", fmt.Errorf("the security token service %s answered no access_token", redact.URL(endpoint))
	}
	return answer.AccessToken, nil
}

func generateIDToken(ctx context.Context, client *http.Client, iamURL, serviceAccount, named, audience, bearer string) (string, error) {
	origin := iamURL
	if origin == "" {
		origin = DefaultIAMCredentialsURL
	}
	endpoint := strings.TrimSuffix(origin, "/") + "/v1/projects/-/serviceAccounts/" +
		url.PathEscape(serviceAccount) + ":generateIdToken"
	body, err := json.Marshal(map[string]any{"audience": audience, "includeEmail": true})
	if err != nil {
		return "", fmt.Errorf("build the generateIdToken request: %w", err)
	}
	var answer struct {
		Token string `json:"token"`
	}
	at := "IAM Credentials' generateIdToken at " + redact.URL(origin) + " for " + named
	if err := postGoogle(ctx, client, endpoint, bearer, body, &answer); err != nil {
		return "", fmt.Errorf("mint this machine's identity token with %s: %w", at, err)
	}
	if answer.Token == "" {
		return "", fmt.Errorf("%s answered no token", at)
	}
	return answer.Token, nil
}

func postGoogle(ctx context.Context, client *http.Client, endpoint, bearer string, body []byte, out any) error {
	ctx, cancel := context.WithTimeout(ctx, poolTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return redact.Class(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return redact.Class(err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return redact.Class(err)
	}
	if resp.StatusCode/100 != 2 {
		return errors.New(redact.Answered(resp.StatusCode, answer))
	}
	if json.Unmarshal(answer, out) != nil {
		return errors.New("the answer is not the JSON this call reads")
	}
	return nil
}

func poolSubjectTokenType(brokerType string) string {
	if brokerType == oauthwire.SubjectTokenTypeKubernetes {
		return "urn:ietf:params:oauth:token-type:jwt"
	}
	return brokerType
}
