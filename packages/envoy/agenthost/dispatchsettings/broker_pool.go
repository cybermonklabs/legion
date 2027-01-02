package dispatchsettings

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agenthost/dispatchhttp"
	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	defaultSecurityTokenServiceURL = "https://sts.googleapis.com/v1/token"
	defaultIAMCredentialsURL       = "https://iamcredentials.googleapis.com"
	poolRequestedTokenType         = "urn:ietf:params:oauth:token-type:access_token"
	poolScope                      = "https://www.googleapis.com/auth/cloud-platform"
	poolTimeout                    = 20 * time.Second
	stsSetting                     = "securityTokenServiceUrl"
	iamSetting                     = "iamCredentialsUrl"
)

var googleErrorCodeForm = regexp.MustCompile(`^[A-Za-z_]{1,64}$`)

type poolSource struct {
	subject       subjectSource
	audience      string
	tokenAudience string
	sts           string
	stsShown      string
	mintEndpoint  string
	mintShown     string
}

func poolIdentity(subject subjectSource, audience, serviceAccount, tokenAudience string, env Env, held *hookkit.Held) subjectSource {
	return poolIdentityAt(subject, audience, serviceAccount, tokenAudience, defaultSecurityTokenServiceURL, defaultIAMCredentialsURL, held)
}

func poolIdentityAt(subject subjectSource, audience, serviceAccount, tokenAudience, sts, iam string, held *hookkit.Held) *poolSource {
	dispatchhttp.HoldURLUserinfo(sts, held)
	dispatchhttp.HoldURLUserinfo(iam, held)
	iam = strings.TrimSuffix(iam, "/")
	return &poolSource{
		subject:       subject,
		audience:      audience,
		tokenAudience: tokenAudience,
		sts:           sts,
		stsShown:      hookkit.URLForText(sts, stsSetting),
		mintEndpoint:  iam + "/v1/projects/-/serviceAccounts/" + googlePathEscape(serviceAccount) + ":generateIdToken",
		mintShown:     hookkit.RequestForText(iam, iam+"/v1/projects/-/serviceAccounts/{"+poolAccountVar+"}:generateIdToken", iamSetting),
	}
}

func googlePathEscape(segment string) string {
	escaped := hookkit.EncodeURIComponent(segment)
	var out strings.Builder
	for _, r := range escaped {
		switch r {
		case '!':
			out.WriteString("%21")
		case '\'':
			out.WriteString("%27")
		case '(':
			out.WriteString("%28")
		case ')':
			out.WriteString("%29")
		case '*':
			out.WriteString("%2A")
		default:
			out.WriteRune(r)
		}
	}
	return strings.NewReplacer("%24", "$", "%26", "&", "%2B", "+", "%3A", ":", "%3D", "=", "%40", "@").Replace(out.String())
}

func googleErrorCode(text string) string {
	value, err := hookkit.DecodeJS([]byte(text))
	if err != nil {
		return ""
	}
	object, ok := value.(hookkit.Object)
	if !ok {
		return ""
	}
	failure, _ := object.Get("error")
	var code any
	switch typed := failure.(type) {
	case string:
		code = typed
	case hookkit.Object:
		code, _ = typed.Get("status")
	}
	if text, ok := code.(string); ok && googleErrorCodeForm.MatchString(text) {
		return " " + text
	}
	return ""
}

func (p *poolSource) call(ctx context.Context, endpoint, bearer, body, member string) (string, error) {
	header := http.Header{"Content-Type": {"application/json"}}
	if bearer != "" {
		header.Set("Authorization", "Bearer "+bearer)
	}
	answer, err := identityFetch(ctx, poolTimeout, http.MethodPost, endpoint, header, body)
	if err != nil {
		return "", errors.New("no answer: " + errorClass(err))
	}
	text, err := answer.text()
	if err != nil {
		return "", errors.New("no answer: " + errorClass(err))
	}
	status := itoa(answer.response.StatusCode)
	if !answer.ok() {
		return "", errors.New("HTTP " + status + googleErrorCode(text))
	}
	value, _, parsed := jsonObjectField(text, member)
	if !parsed {
		return "", errors.New("HTTP " + status + ": the answer is not JSON")
	}
	named, _ := value.(string)
	return named, nil
}

func (p *poolSource) read(ctx context.Context) (subjectToken, error) {
	subject, err := p.subject.read(ctx)
	if err != nil {
		return subjectToken{}, &namedError{message: "read the credential the workload identity pool federates: " + err.Error(), name: "Error", cause: err}
	}
	exchange := `{"audience":` + hookkit.QuoteJS(p.audience) +
		`,"grantType":` + hookkit.QuoteJS(grantTypeTokenExchange) +
		`,"requestedTokenType":` + hookkit.QuoteJS(poolRequestedTokenType) +
		`,"scope":` + hookkit.QuoteJS(poolScope) +
		`,"subjectTokenType":` + hookkit.QuoteJS(poolSubjectTokenType(subject.tokenType)) +
		`,"subjectToken":` + hookkit.QuoteJS(subject.token) + `}`
	federated, err := p.call(ctx, p.sts, "", exchange, "access_token")
	if err != nil {
		return subjectToken{}, errors.New("trade this machine's credential at the security token service " + p.stsShown + ": " + err.Error())
	}
	if federated == "" {
		return subjectToken{}, errors.New("the security token service " + p.stsShown + " answered no access_token")
	}
	mint := `{"audience":` + hookkit.QuoteJS(p.tokenAudience) + `,"includeEmail":true}`
	token, err := p.call(ctx, p.mintEndpoint, federated, mint, "token")
	if err != nil {
		return subjectToken{}, errors.New("mint this machine's identity token at " + p.mintShown + ": " + err.Error())
	}
	if token == "" {
		return subjectToken{}, errors.New("generateIdToken at " + p.mintShown + " answered no token")
	}
	return subjectToken{token: token, tokenType: subjectTokenTypeGoogle}, nil
}

func poolSubjectTokenType(brokerType string) string {
	if brokerType == subjectTokenTypeKubernetes {
		return subjectTokenTypeJWT
	}
	return brokerType
}

func (p *poolSource) describe() string {
	audience := machineAudienceOf
	if hookkit.IsCleanURL(p.tokenAudience) {
		audience = p.tokenAudience
	}
	return "a Google identity token for " + audience + " minted through the workload identity pool " + poolAudienceVar + " names as the account " + poolAccountVar + " names"
}
