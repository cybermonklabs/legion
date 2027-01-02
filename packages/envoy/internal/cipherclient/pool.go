package cipherclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/iamidtoken"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	DefaultSecurityTokenServiceURL = "https://sts.googleapis.com/v1/token"
	poolRequestedTokenType         = oauthwire.SubjectTokenTypeAccessToken
	poolScope                      = "https://www.googleapis.com/auth/cloud-platform"
)

type PoolIdentity struct {
	Subject                 Source
	Audience                string
	ServiceAccount          string
	TokenAudience           string
	SecurityTokenServiceURL string
	IAMCredentialsURL       string
	HTTP                    *http.Client
}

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

func ServiceAccountShaped(account string) bool {
	return serviceAccountEmail.MatchString(account) || serviceAccountID.MatchString(account)
}

func ServiceAccountWords(account, setting string) string {
	if ServiceAccountShaped(account) {
		return account
	}
	return "the service account " + setting + " names (not printed: it has neither the shape of a service account's email nor of its unique id)"
}

func (p *PoolIdentity) Token(ctx context.Context) (string, string, error) {
	subject, subjectType, err := p.Subject.Token(ctx)
	if err != nil {
		return "", "", fmt.Errorf("read the credential the workload identity pool federates: %w", err)
	}
	federated, err := p.federate(ctx, subject, subjectType)
	if err != nil {
		return "", "", err
	}
	token, err := iamidtoken.Mint(ctx, p.HTTP, p.IAMCredentialsURL, p.ServiceAccount, ServiceAccountWords(p.ServiceAccount, PoolAccountVar), p.TokenAudience, federated)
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
	if err := iamidtoken.PostGoogle(ctx, p.HTTP, endpoint, "", body, &answer); err != nil {
		return "", fmt.Errorf("trade this machine's credential at the security token service %s: %w", redact.URL(endpoint), err)
	}
	if answer.AccessToken == "" {
		return "", fmt.Errorf("the security token service %s answered no access_token", redact.URL(endpoint))
	}
	return answer.AccessToken, nil
}

func poolSubjectTokenType(brokerType string) string {
	if brokerType == oauthwire.SubjectTokenTypeKubernetes {
		return "urn:ietf:params:oauth:token-type:jwt"
	}
	return brokerType
}
