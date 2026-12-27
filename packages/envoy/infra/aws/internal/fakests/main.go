// Command fakests stands in for AWS STS GetWebIdentityToken and for the OpenID issuer of an account's outbound
// identity federation, for a test that runs envoy-identity sts and the auth service under Docker.
//
// It answers GetWebIdentityToken in STS's query protocol over HTTPS as STS does: it refuses a request that names no
// SigningAlgorithm, one other than RS256 or ES384, no audience, or a lifetime outside 60 to 3600 seconds (300 where
// none is named), and it signs with the algorithm the request names. It reads the caller's access key from the
// credential of the request's SigV4 Authorization header, and names the IAM role that --role maps that key to in the
// principal_id of its https://sts.amazonaws.com/ claim. Its sub is independently session-shaped. It refuses a key
// no --role names with InvalidClientTokenId. It does not verify SigV4. Its proof endpoints control signed claims
// and discovery availability so the rendered receiver exercises its real verifier.
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const stsNamespace = "https://sts.amazonaws.com/doc/2011-06-15/"

type roles map[string]string

func (r roles) String() string { return "" }

func (r roles) Set(value string) error {
	key, role, ok := strings.Cut(value, "=")
	if !ok || key == "" || !strings.HasPrefix(role, "arn:aws:iam::") {
		return errors.New("want <access key id>=<IAM role ARN>")
	}
	r[key] = role
	return nil
}

func main() {
	if runTransportMode() {
		return
	}
	mapped := roles{}
	listen := flag.String("listen", ":443", "the address it serves HTTPS on")
	certFile := flag.String("cert", "", "the server certificate's PEM file")
	keyFile := flag.String("key", "", "the server key's PEM file")
	issuer := flag.String("issuer", "", "the issuer URL each token names and under which the discovery document is served")
	flag.Var(mapped, "role", "<access key id>=<IAM role ARN>: the role a caller with that key is; give it once per key")
	flag.Parse()
	if *certFile == "" || *keyFile == "" || *issuer == "" || len(mapped) == 0 || flag.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "usage: fakests --cert <file> --key <file> --issuer <url> --role <access key id>=<role ARN>... [--listen <address>]")
		os.Exit(2)
	}
	s, err := newServer(strings.TrimSuffix(*issuer, "/"), mapped, os.Stdout)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fakests: %v\n", err)
		os.Exit(1)
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fakests: %v\n", err)
		os.Exit(1)
	}
	fmt.Fprintf(os.Stderr, "fakests: serving %s on %s\n", s.issuer, listener.Addr())
	server := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	if err := server.ServeTLS(listener, *certFile, *keyFile); err != nil {
		fmt.Fprintf(os.Stderr, "fakests: %v\n", err)
		os.Exit(1)
	}
}

type server struct {
	issuer  string
	roles   roles
	signers map[string]jose.Signer
	keys    jose.JSONWebKeySet

	discoveryDown bool
	jwksDown      bool
	mu            sync.Mutex
	log           *json.Encoder
}

func newServer(issuer string, mapped roles, log io.Writer) (*server, error) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		return nil, err
	}
	s := &server{issuer: issuer, roles: mapped, signers: map[string]jose.Signer{}, log: json.NewEncoder(log)}
	for _, k := range []struct {
		algorithm       jose.SignatureAlgorithm
		id              string
		private, public any
	}{
		{jose.RS256, "example-rs256", rsaKey, &rsaKey.PublicKey},
		{jose.ES384, "example-es384", ecKey, &ecKey.PublicKey},
	} {
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: k.algorithm, Key: jose.JSONWebKey{Key: k.private, KeyID: k.id}},
			(&jose.SignerOptions{}).WithType("JWT"))
		if err != nil {
			return nil, err
		}
		s.signers[string(k.algorithm)] = signer
		s.keys.Keys = append(s.keys.Keys, jose.JSONWebKey{Key: k.public, KeyID: k.id, Algorithm: string(k.algorithm), Use: "sig"})
	}
	return s, nil
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasPrefix(r.URL.Path, "/proof/"):
		s.proof(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/.well-known/openid-configuration":
		s.mu.Lock()
		down := s.discoveryDown
		s.mu.Unlock()
		fmt.Fprintf(os.Stderr, "proof-issuer-read discovery unavailable=%t\n", down)
		if down {
			http.Error(w, "discovery unavailable", http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, map[string]any{
			"issuer":                                s.issuer,
			"jwks_uri":                              s.issuer + "/.well-known/jwks.json",
			"response_types_supported":              []string{"id_token"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256", "ES384"},
		})
	case r.Method == http.MethodGet && r.URL.Path == "/.well-known/jwks.json":
		s.mu.Lock()
		down := s.jwksDown
		s.mu.Unlock()
		fmt.Fprintf(os.Stderr, "proof-issuer-read jwks unavailable=%t\n", down)
		if down {
			http.Error(w, "keys unavailable", http.StatusServiceUnavailable)
			return
		}
		writeJSON(w, s.keys)
	case r.Method == http.MethodPost && r.URL.Path == "/":
		s.answer(w, r)
	default:
		http.NotFound(w, r)
	}
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

type callLine struct {
	AccessKey string   `json:"accessKey"`
	Role      string   `json:"role,omitempty"`
	Audience  []string `json:"audience,omitempty"`
	Algorithm string   `json:"algorithm,omitempty"`
	Seconds   int      `json:"seconds,omitempty"`
	IssuedAt  int64    `json:"iat,omitempty"`
	Expires   int64    `json:"exp,omitempty"`
	Refused   string   `json:"refused,omitempty"`
}

func (s *server) record(c callLine) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.log.Encode(c)
}

func (s *server) answer(w http.ResponseWriter, r *http.Request) {
	call := callLine{}
	refuse := func(status int, code, message string) {
		call.Refused = code
		s.record(call)
		writeError(w, status, code, message)
	}
	if err := r.ParseForm(); err != nil {
		refuse(http.StatusBadRequest, "MalformedQueryString", "the request's body is no form")
		return
	}
	call.AccessKey, call.Role = s.caller(r.Header.Get("Authorization"))
	form := r.PostForm
	if form.Get("Action") != "GetWebIdentityToken" {
		refuse(http.StatusBadRequest, "InvalidAction", fmt.Sprintf("Could not find operation %s for version %s", form.Get("Action"), form.Get("Version")))
		return
	}
	if call.Role == "" {
		refuse(http.StatusForbidden, "InvalidClientTokenId", "The security token included in the request is invalid.")
		return
	}
	for i := 1; form.Has(fmt.Sprintf("Audience.member.%d", i)); i++ {
		call.Audience = append(call.Audience, form.Get(fmt.Sprintf("Audience.member.%d", i)))
	}
	if len(call.Audience) == 0 {
		refuse(http.StatusBadRequest, "ValidationError", "1 validation error detected: Value null at 'audience' failed to satisfy constraint: Member must not be null")
		return
	}
	call.Algorithm = form.Get("SigningAlgorithm")
	signer, known := s.signers[call.Algorithm]
	switch {
	case !form.Has("SigningAlgorithm"):
		refuse(http.StatusBadRequest, "ValidationError", "1 validation error detected: Value null at 'signingAlgorithm' failed to satisfy constraint: Member must not be null")
		return
	case !known:
		refuse(http.StatusBadRequest, "ValidationError", fmt.Sprintf("1 validation error detected: Value '%s' at 'signingAlgorithm' failed to satisfy constraint: Member must satisfy enum value set: [ES384, RS256]", call.Algorithm))
		return
	}
	call.Seconds = 300
	if form.Has("DurationSeconds") {
		seconds, err := strconv.Atoi(form.Get("DurationSeconds"))
		if err != nil || seconds < 60 || seconds > 3600 {
			refuse(http.StatusBadRequest, "ValidationError", fmt.Sprintf("1 validation error detected: Value '%s' at 'durationSeconds' failed to satisfy constraint: Member must have value between 60 and 3600", form.Get("DurationSeconds")))
			return
		}
		call.Seconds = seconds
	}
	issued := time.Now()
	expires := issued.Add(time.Duration(call.Seconds) * time.Second)
	call.IssuedAt, call.Expires = issued.Unix(), expires.Unix()
	var audience any = call.Audience
	if len(call.Audience) == 1 {
		audience = call.Audience[0]
	}
	account, _, _ := strings.Cut(strings.TrimPrefix(call.Role, "arn:aws:iam::"), ":")
	token, err := jwt.Signed(signer).Claims(map[string]any{
		"iss": s.issuer, "sub": "sts-session:" + call.Role, "aud": audience, "iat": call.IssuedAt, "exp": call.Expires, "jti": randomID(),
		"https://sts.amazonaws.com/": map[string]any{
			"aws_account": account, "principal_id": call.Role, "source_region": region(r.Header.Get("Authorization")),
		},
	}).Serialize()
	if err != nil {
		refuse(http.StatusInternalServerError, "InternalFailure", err.Error())
		return
	}
	s.record(call)
	writeXML(w, http.StatusOK, tokenResponse{
		Namespace: stsNamespace,
		Token:     token,
		Expires:   expires.UTC().Format(time.RFC3339),
		RequestID: randomID(),
	})
}

func (s *server) caller(authorization string) (key, role string) {
	_, credential, found := strings.Cut(authorization, "Credential=")
	if !found {
		return "", ""
	}
	key, _, _ = strings.Cut(credential, "/")
	return key, s.roles[key]
}

func region(authorization string) string {
	_, credential, _ := strings.Cut(authorization, "Credential=")
	credential, _, _ = strings.Cut(credential, ",")
	scope := strings.Split(credential, "/")
	if len(scope) < 3 {
		return ""
	}
	return scope[2]
}

func randomID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

type tokenResponse struct {
	XMLName   xml.Name `xml:"GetWebIdentityTokenResponse"`
	Namespace string   `xml:"xmlns,attr"`
	Token     string   `xml:"GetWebIdentityTokenResult>WebIdentityToken"`
	Expires   string   `xml:"GetWebIdentityTokenResult>Expiration"`
	RequestID string   `xml:"ResponseMetadata>RequestId"`
}

type errorResponse struct {
	XMLName   xml.Name `xml:"ErrorResponse"`
	Namespace string   `xml:"xmlns,attr"`
	Type      string   `xml:"Error>Type"`
	Code      string   `xml:"Error>Code"`
	Message   string   `xml:"Error>Message"`
	RequestID string   `xml:"RequestId"`
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	kind := "Sender"
	if status >= http.StatusInternalServerError {
		kind = "Receiver"
	}
	writeXML(w, status, errorResponse{Namespace: stsNamespace, Type: kind, Code: code, Message: message, RequestID: randomID()})
}

func writeXML(w http.ResponseWriter, status int, body any) {
	text, err := xml.Marshal(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/xml")
	w.WriteHeader(status)
	_, _ = w.Write(text)
}
