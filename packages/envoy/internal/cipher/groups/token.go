package groups

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redirects"
)

const tokenCallTimeout = 30 * time.Second

const answerLimit = 1 << 20

var ErrNoDirectoryAccount = errors.New("no directory account")

type TokenOptions struct {
	Account           string
	Scopes            []string
	IAMCredentialsURL string
	HTTP              *http.Client
	Default           oauth2.TokenSource
}

func NewTokenSource(o TokenOptions) oauth2.TokenSource {
	if o.HTTP == nil {
		o.HTTP = &http.Client{Timeout: tokenCallTimeout}
	}
	return oauth2.ReuseTokenSource(nil, directoryToken{o})
}

type directoryToken struct{ o TokenOptions }

func (d directoryToken) Token() (*oauth2.Token, error) {
	if d.o.Account == "" {
		return nil, ErrNoDirectoryAccount
	}
	own, err := d.o.Default.Token()
	if err != nil {
		return nil, errors.New("the pod's own Google credentials gave no token")
	}
	endpoint := cmp.Or(d.o.IAMCredentialsURL, secrets.GoogleIAMCredentialsURL) +
		"/v1/projects/-/serviceAccounts/" + url.PathEscape(d.o.Account) + ":generateAccessToken"
	scopes := d.o.Scopes
	if len(scopes) == 0 {
		scopes = []string{Scope}
	}
	body, _ := json.Marshal(secrets.GenerateAccessTokenRequest{Scope: scopes, Lifetime: secrets.GoogleAccessTokenLifetime})
	request, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("the token mint: %w", err)
	}
	own.SetAuthHeader(request)
	request.Header.Set("Content-Type", "application/json")
	payload, err := call(d.o.HTTP, request, "the token mint for "+d.o.Account)
	if err != nil {
		return nil, err
	}
	var minted secrets.GenerateAccessTokenAnswer
	if json.Unmarshal(payload, &minted) != nil || minted.AccessToken == "" {
		return nil, fmt.Errorf("the token mint for %s answered no access token", d.o.Account)
	}
	expiry, err := time.Parse(time.RFC3339, minted.ExpireTime)
	if err != nil {
		return nil, fmt.Errorf("the token mint for %s answered no expireTime", d.o.Account)
	}
	return &oauth2.Token{AccessToken: minted.AccessToken, TokenType: "Bearer", Expiry: expiry}, nil
}

type googleRefusal struct {
	who            string
	code           int
	status, reason string
}

func (e *googleRefusal) Error() string {
	text := fmt.Sprintf("%s answered %d", e.who, e.code)
	for _, word := range []string{e.status, e.reason} {
		if word != "" && !strings.Contains(text, word) {
			text += " " + word
		}
	}
	return text
}

var googleWord = regexp.MustCompile(`^[A-Za-z0-9_.]{1,64}$`)

func call(client *http.Client, request *http.Request, who string) ([]byte, error) {
	response, err := redirects.Refused(client).Do(request)
	if err != nil {
		return nil, fmt.Errorf("%s %s", who, secrets.TransportFailure(request.Context(), err))
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, answerLimit+1))
	if err != nil {
		return nil, fmt.Errorf("%s %s", who, secrets.TransportFailure(request.Context(), err))
	}
	if len(payload) > answerLimit {
		return nil, fmt.Errorf("%s answered more than %d bytes", who, answerLimit)
	}
	if response.StatusCode != http.StatusOK {
		return nil, refusalOf(who, response.StatusCode, payload)
	}
	return payload, nil
}

func refusalOf(who string, code int, body []byte) *googleRefusal {
	refusal := &googleRefusal{who: who, code: code}
	var answer struct {
		Error struct {
			Status  string `json:"status"`
			Details []struct {
				Type   string `json:"@type"`
				Reason string `json:"reason"`
			} `json:"details"`
			Errors []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return refusal
	}
	if googleWord.MatchString(answer.Error.Status) {
		refusal.status = answer.Error.Status
	}
	var reasons []string
	for _, detail := range answer.Error.Details {
		if strings.HasSuffix(detail.Type, "google.rpc.ErrorInfo") {
			reasons = append(reasons, detail.Reason)
		}
	}
	for _, e := range answer.Error.Errors {
		reasons = append(reasons, e.Reason)
	}
	for _, reason := range reasons {
		if googleWord.MatchString(reason) {
			refusal.reason = reason
			break
		}
	}
	return refusal
}
