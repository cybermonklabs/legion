package dispatchsettings

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/agenthost/dispatchhttp"
	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	signInIssuerTimeout   = 30 * time.Second
	openIDConfiguration   = ".well-known/openid-configuration"
	entraOrigin           = "https://login.microsoftonline.com"
	oauthJSONComparison   = "OAUTH_JSON_ATTRIBUTE_COMPARISON_FAILED"
	oauthHTTPForbidden    = "OAUTH_HTTP_REQUEST_FORBIDDEN"
	oauthProtocolRefused  = "OAUTH_REQUEST_PROTOCOL_FORBIDDEN"
	oauthMissingMetadata  = "OAUTH_MISSING_SERVER_METADATA"
	oauthInvalidMetadata  = "OAUTH_INVALID_SERVER_METADATA"
	oauthClaimComparison  = "OAUTH_JWT_CLAIM_COMPARISON_FAILED"
	oauthTimestampCheck   = "OAUTH_JWT_TIMESTAMP_CHECK_FAILED"
	grantTypeRefreshToken = "refresh_token"
	maxIssuerAnswerBytes  = 1 << 26
)

type issuerMetadata struct {
	object hookkit.Object
	issuer string
	entra  bool
}

type issuerDiscovery struct {
	done     chan struct{}
	metadata *issuerMetadata
	err      error
}

type personIdentitySource struct {
	record     *signInRecord
	flow       *signInFlow
	insecure   bool
	issuer     string
	mu         sync.Mutex
	discovered *issuerDiscovery
}

func personIdentity(record *signInRecord, flow *signInFlow, held *hookkit.Held) (personSource, error) {
	if held != nil {
		held.Hold(record.refreshToken)
		held.Hold(flow.clientSecret)
	}
	if record.clientID != "" && record.clientID != flow.clientID {
		return nil, errors.New(personNamed(record.person) + " signed in with another client than this machine now has (" + record.clientID + "), so their sign-in cannot be renewed; run: " + signInCommand)
	}
	dispatchhttp.HoldURLUserinfo(flow.issuer, held)
	return &personIdentitySource{
		record:   record,
		flow:     flow,
		insecure: strings.HasPrefix(flow.issuer, "http:"),
		issuer:   hookkit.URLForText(flow.issuer, signInIssuerVar),
	}, nil
}

func (p *personIdentitySource) describe() string {
	return signInNamed(p.record.person) + " on this machine"
}

func (p *personIdentitySource) person() string { return p.record.person }

func (p *personIdentitySource) read(ctx context.Context) (subjectToken, error) {
	metadata, err := p.metadata(ctx)
	if err != nil {
		return subjectToken{}, err
	}
	answer, err := p.renew(ctx, metadata)
	if err != nil {
		if body, ok := err.(*responseBodyError); ok && body.code == "invalid_grant" && (body.status == http.StatusBadRequest || body.status == http.StatusUnauthorized) {
			return subjectToken{}, newSignInEndedError(p.issuer, p.record.person)
		}
		return subjectToken{}, errors.New("renew " + signInNamed(p.record.person) + " at " + p.issuer + ": " + issuerSaid(err))
	}
	given, _ := answer.object.Get("id_token")
	idToken, _ := given.(string)
	if idToken == "" {
		return subjectToken{}, errors.New(p.issuer + ` answered no id_token: the sign-in asked for the "openid" scope and must be answered one`)
	}
	return subjectToken{token: idToken, tokenType: subjectTokenTypePerson}, nil
}

func (p *personIdentitySource) metadata(ctx context.Context) (*issuerMetadata, error) {
	p.mu.Lock()
	call := p.discovered
	if call == nil {
		call = &issuerDiscovery{done: make(chan struct{})}
		p.discovered = call
		p.mu.Unlock()
		call.metadata, call.err = discoverIssuer(ctx, p.flow.issuer, p.insecure)
		if call.err != nil {
			call.err = errors.New("read the sign-in issuer " + p.issuer + ": " + issuerSaid(call.err))
		}
		close(call.done)
	} else {
		p.mu.Unlock()
		<-call.done
	}
	if call.err != nil {
		p.mu.Lock()
		if p.discovered == call {
			p.discovered = nil
		}
		p.mu.Unlock()
	}
	return call.metadata, call.err
}

func (p *personIdentitySource) renew(ctx context.Context, metadata *issuerMetadata) (grantAnswer, error) {
	if p.flow.clientSecret == "" {
		return grantAnswer{}, &codedError{message: `"clientSecret" must not be empty`, code: "ERR_INVALID_ARG_VALUE", name: "TypeError"}
	}
	if p.record.refreshToken == "" {
		return grantAnswer{}, &codedError{message: `"refreshToken" must not be empty`, code: "ERR_INVALID_ARG_VALUE", name: "TypeError"}
	}
	endpoint, err := tokenEndpointOf(metadata.object, !p.insecure)
	if err != nil {
		return grantAnswer{}, err
	}
	return grantRequest(ctx, grantCall{
		endpoint:     endpoint,
		grantType:    grantTypeRefreshToken,
		clientID:     p.flow.clientID,
		clientSecret: p.flow.clientSecret,
		form:         []formField{{grantTypeRefreshToken, p.record.refreshToken}},
		insecure:     p.insecure,
		timeout:      signInIssuerTimeout,
		idToken: func(token string) error {
			return validateIDToken(token, metadata, p.flow.clientID, time.Now())
		},
	})
}

func issuerSaid(err error) string {
	if body, ok := err.(*responseBodyError); ok {
		said := "HTTP " + itoa(body.status)
		if shown := shownOAuthCode(body.code); shown != "" {
			said += " " + shown
		}
		if description, isText := body.description.(string); body.description != nil && body.description != hookkit.Undefined && (!isText || description != "") {
			said += ": " + refusalTextWithheld
		}
		return said
	}
	said := errorClass(err)
	if cause := errors.Unwrap(err); cause != nil {
		said += ": " + errorClass(cause)
	}
	if status := statusOf(err); status != 0 {
		return "HTTP " + itoa(status) + ": " + said
	}
	return said
}

func openIDError(message, code string) error {
	return &oauthClientError{message: message, code: code, cause: &codedError{message: message, code: code, name: "OperationProcessingError"}}
}

func checkOpenIDProtocol(target *hookkit.URL, enforceHTTPS bool) error {
	if enforceHTTPS && target.Protocol() != "https:" {
		return &codedError{message: "only requests to HTTPS are allowed", code: oauthHTTPForbidden, name: "OperationProcessingError"}
	}
	if target.Protocol() != "https:" && target.Protocol() != "http:" {
		return &codedError{message: "only HTTP and HTTPS requests are allowed", code: oauthProtocolRefused, name: "OperationProcessingError"}
	}
	return nil
}

func handledProtocol(refused error) error {
	coded := refused.(*codedError)
	message := "only requests to HTTPS are allowed"
	if coded.code == oauthProtocolRefused {
		message = "only requests to HTTP or HTTPS are allowed"
	}
	return &oauthClientError{message: message, code: coded.code, cause: coded}
}

func invalidURL() error {
	return &codedError{message: "Invalid URL", code: "ERR_INVALID_URL", name: "TypeError"}
}

func openIDConfigurationURL(server *hookkit.URL) *hookkit.URL {
	path := strings.Replace(server.Pathname()+"/"+openIDConfiguration, "//", "/", 1)
	userinfo := ""
	if server.Username() != "" || server.Password() != "" {
		userinfo = server.Username()
		if server.Password() != "" {
			userinfo += ":" + server.Password()
		}
		userinfo += "@"
	}
	target, err := hookkit.ParseURL(server.Protocol()+"//"+userinfo+server.Host()+path+server.Search()+server.Hash(), nil)
	if err != nil {
		return server
	}
	return target
}

func discoverIssuer(ctx context.Context, issuer string, insecure bool) (*issuerMetadata, error) {
	server, err := hookkit.ParseURL(issuer, nil)
	if err != nil {
		return nil, invalidURL()
	}
	resolve := !strings.Contains(server.Href(), "/.well-known/")
	target := server
	if refused := checkOpenIDProtocol(server, !insecure); refused != nil {
		if resolve {
			return nil, handledProtocol(refused)
		}
		return nil, refused
	}
	if resolve {
		target = openIDConfigurationURL(server)
	}
	header := http.Header{"User-Agent": {openIDUserAgent}, "Accept": {"application/json"}}
	answer, err := identityFetch(ctx, signInIssuerTimeout, http.MethodGet, target.Href(), header, "")
	if err != nil {
		return nil, openIDFetchFailure(err)
	}
	defer answer.close()
	status := answer.response.StatusCode
	if status != http.StatusOK {
		return nil, &oauthClientError{message: "unexpected HTTP response status code", code: oauthNotConform, status: status, header: answer.response.Header}
	}
	raw, err := io.ReadAll(io.LimitReader(answer.response.Body, maxIssuerAnswerBytes))
	if err != nil {
		return nil, openIDFetchFailure(fetchAbortOr(answer.parent, answer.ctx, err))
	}
	value, parsed := jsonValueOf(decodeUTF8(raw))
	if !parsed {
		if contentTypeOf(answer.response.Header) != "application/json" {
			return nil, &oauthClientError{message: "unexpected response content-type", code: oauthNotJSON, status: status, header: answer.response.Header}
		}
		return nil, openIDError("parsing error occured", oauthParseError)
	}
	object, ok := value.(hookkit.Object)
	if !ok {
		return nil, openIDError("invalid response encountered", oauthInvalid)
	}
	given, _ := object.Get("issuer")
	named, ok := given.(string)
	if !ok || named == "" {
		return nil, openIDError("invalid response encountered", oauthInvalid)
	}
	metadata := &issuerMetadata{object: object, issuer: named}
	if !resolve {
		return metadata, nil
	}
	discovered, err := hookkit.ParseURL(named, nil)
	if err != nil {
		return nil, invalidURL()
	}
	if discovered.Href() != server.Href() {
		switch {
		case server.Origin() == entraOrigin:
			metadata.entra = true
		case strings.HasSuffix(server.Hostname(), ".b2clogin.com"):
		default:
			return nil, &oauthClientError{message: "discovered metadata issuer does not match the expected issuer", code: oauthJSONComparison}
		}
	}
	return metadata, nil
}

func openIDFetchFailure(err error) error {
	abort, ok := err.(*abortError)
	if !ok {
		return err
	}
	if abort.name == "TimeoutError" {
		return &oauthClientError{message: "operation timed out", code: oauthTimeout, cause: abort}
	}
	return &oauthClientError{message: "operation aborted", code: oauthAbort, cause: abort}
}

func tokenEndpointOf(metadata hookkit.Object, enforceHTTPS bool) (string, error) {
	given, present := metadata.Get("token_endpoint")
	var endpoint *hookkit.URL
	if text, ok := given.(string); ok {
		endpoint, _ = hookkit.ParseURL(text, nil)
	}
	if endpoint == nil {
		code := oauthInvalidMetadata
		if !present || given == hookkit.Undefined {
			code = oauthMissingMetadata
		}
		message := `authorization server metadata does not contain a valid "as.token_endpoint"`
		return "", &oauthClientError{message: message, code: code, cause: &codedError{message: message, code: code, name: "OperationProcessingError"}}
	}
	if refused := checkOpenIDProtocol(endpoint, enforceHTTPS); refused != nil {
		return "", handledProtocol(refused)
	}
	return endpoint.Href(), nil
}
