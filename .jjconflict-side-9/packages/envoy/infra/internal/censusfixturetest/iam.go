package censusfixturetest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	iamcredentials "google.golang.org/api/iamcredentials/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	operatorAccessToken = "not-a-secret-operator"
	stsAccessToken      = "not-a-secret-sts"
	readerSubject       = "100000000000000000001"
)

// TokenRequest is one Kubernetes TokenRequest the fixture answered: the ServiceAccount it names,
// the audiences it asked for and the expirationSeconds it asked for, 0 where it named none.
type TokenRequest struct {
	Namespace, Name   string
	Audiences         []string
	ExpirationSeconds int64
}

type issuedToken struct {
	caller    string
	audiences []string
	expires   time.Time
}

// TokenRequests returns each TokenRequest the fixture answered, in the order it answered them.
func (f *Fixture) TokenRequests() []TokenRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.tokenRequests)
}

// MintedTokens returns each bearer value the fixture answered, in the order it answered them: the
// STS access token, each IAM ID token and access token, and each TokenRequest token.
func (f *Fixture) MintedTokens() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.issued)
}

// Signer signs a token's claims as an OIDC issuer does: it sets the issuer's iss in claims and
// answers the signed JWT.
type Signer func(claims map[string]any) string

// SetIDTokenSigner makes sign sign each ID token generateIdToken mints, in place of the fixture's
// unsigned token, so a verifier of sign's issuer verifies it.
func (f *Fixture) SetIDTokenSigner(sign Signer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.idTokenSigner = sign
}

// SetServiceAccountTokenSigner makes sign sign each token a TokenRequest mints, in place of the
// fixture's unsigned token, so a verifier of sign's issuer verifies it.
func (f *Fixture) SetServiceAccountTokenSigner(sign Signer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.serviceAccountSigner = sign
}
func (f *Fixture) connect(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect || r.Host != "iamcredentials.googleapis.com:443" {
		http.Error(w, "fixture proxy refuses target", http.StatusForbidden)
		return
	}
	upstream, err := net.Dial("tcp", f.iam.Listener.Addr().String())
	if err != nil {
		http.Error(w, "fixture TLS service unavailable", http.StatusBadGateway)
		return
	}
	client, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		upstream.Close()
		return
	}
	_, err = io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n")
	if err != nil {
		upstream.Close()
		client.Close()
		return
	}
	go func() { defer upstream.Close(); defer client.Close(); _, _ = io.Copy(upstream, client) }()
	_, _ = io.Copy(client, upstream)
}

func (f *Fixture) serveIAM(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer "+stsAccessToken {
		http.Error(w, "fixture IAM refuses caller", http.StatusForbidden)
		return
	}
	path := "/v1/projects/-/serviceAccounts/" + f.ReaderServiceAccount
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	switch r.URL.Path {
	case path + ":generateIdToken":
		var request iamcredentials.GenerateIdTokenRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "bad IAM body", http.StatusBadRequest)
			return
		}
		if len(request.Delegates) > 0 {
			http.Error(w, "fixture IAM grants no delegate the token creator role", http.StatusForbidden)
			return
		}
		f.effects.Mints++
		f.minted++
		claims := map[string]any{"aud": request.Audience, "sub": readerSubject, "iat": now.Unix(), "exp": now.Add(time.Hour).Unix(), "jti": strconv.Itoa(f.minted)}
		caller := ""
		if request.IncludeEmail {
			claims["email"], claims["email_verified"] = f.ReaderServiceAccount, true
			caller = googleCaller(f.ReaderServiceAccount)
		}
		token := signed(f.idTokenSigner, claims)
		f.tokens[token] = issuedToken{caller: caller, audiences: []string{request.Audience}, expires: now.Add(time.Hour)}
		f.issued = append(f.issued, token)
		answer(w, map[string]string{"token": token})
	case path + ":generateAccessToken":
		var input struct {
			Scope    []string `json:"scope"`
			Lifetime string   `json:"lifetime"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			http.Error(w, "bad IAM body", http.StatusBadRequest)
			return
		}
		if len(input.Scope) != 1 || input.Scope[0] != "https://www.googleapis.com/auth/cloud-platform" || input.Lifetime != "3600s" {
			http.Error(w, "wrong access token request", http.StatusBadRequest)
			return
		}
		f.effects.Mints++
		f.issued = append(f.issued, operatorAccessToken)
		answer(w, map[string]string{"accessToken": operatorAccessToken, "expireTime": now.Add(time.Hour).UTC().Format(time.RFC3339Nano)})
	default:
		http.Error(w, "fixture IAM refuses path", http.StatusForbidden)
	}
}

func signed(sign Signer, claims map[string]any) string {
	if sign == nil {
		return jwt(claims)
	}
	return sign(claims)
}

func jwt(claims map[string]any) string {
	payload, _ := json.Marshal(claims)
	return "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(payload) + ".fixture"
}
func googleCaller(account string) string { return "google:" + account }
func kubernetesCaller(namespace, name string) string {
	return "kubernetes:" + namespace + "/" + name
}
func serviceAccountToken(path string) (namespace, name string, ok bool) {
	parts := strings.Split(path, "/")
	if len(parts) != 8 || parts[0] != "" || parts[1] != "api" || parts[2] != "v1" || parts[3] != "namespaces" || parts[5] != "serviceaccounts" || parts[7] != "token" {
		return "", "", false
	}
	return parts[4], parts[6], true
}

func (f *Fixture) requestToken(w http.ResponseWriter, r *http.Request, namespace, name string) {
	if r.Header.Get("Authorization") != "Bearer "+operatorAccessToken {
		status(w, http.StatusUnauthorized, metav1.StatusReasonUnauthorized, "Unauthorized")
		return
	}
	var request authenticationv1.TokenRequest
	if err := DecodeObject(r, &request); err != nil {
		status(w, http.StatusBadRequest, metav1.StatusReasonBadRequest, "the TokenRequest body does not decode: "+err.Error())
		return
	}
	asked, seconds := int64(0), int64(3600)
	if request.Spec.ExpirationSeconds != nil {
		asked, seconds = *request.Spec.ExpirationSeconds, *request.Spec.ExpirationSeconds
	}
	if seconds < 600 {
		status(w, http.StatusUnprocessableEntity, metav1.StatusReasonInvalid, "spec.expirationSeconds: may not specify a duration less than 10 minutes")
		return
	}
	now := f.now()
	expires := now.Add(time.Duration(seconds) * time.Second)
	f.minted++
	token := signed(f.serviceAccountSigner, map[string]any{"aud": slices.Clone(request.Spec.Audiences), "sub": "system:serviceaccount:" + namespace + ":" + name, "iat": now.Unix(), "nbf": now.Unix(), "exp": expires.Unix(), "jti": strconv.Itoa(f.minted)})
	f.tokens[token] = issuedToken{caller: kubernetesCaller(namespace, name), audiences: slices.Clone(request.Spec.Audiences), expires: expires}
	f.tokenRequests = append(f.tokenRequests, TokenRequest{Namespace: namespace, Name: name, Audiences: slices.Clone(request.Spec.Audiences), ExpirationSeconds: asked})
	f.issued = append(f.issued, token)
	request.TypeMeta = metav1.TypeMeta{APIVersion: "authentication.k8s.io/v1", Kind: "TokenRequest"}
	request.Namespace, request.Name = namespace, name
	request.Spec.ExpirationSeconds = &seconds
	request.Status = authenticationv1.TokenRequestStatus{Token: token, ExpirationTimestamp: metav1.NewTime(expires)}
	reply(w, http.StatusCreated, request)
}
func testCertificate() (tls.Certificate, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "census HTTP fixture"}, DNSNames: []string{"iamcredentials.googleapis.com"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	private, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	cert, err := tls.X509KeyPair(certPEM, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: private}))
	return cert, certPEM, err
}
