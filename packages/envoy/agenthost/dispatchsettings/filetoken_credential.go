package dispatchsettings

import (
	"context"
	"errors"
	"net/http"
	"os"
	"regexp"
	"sync"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const pkcs8Label = "PRIVATE KEY"

var pkcs8PEMForm = regexp.MustCompile(`^-----BEGIN ` + pkcs8Label + `-----\r?\n(?:[A-Za-z0-9+/=]+\r?\n)+-----END ` + pkcs8Label + `-----$`)

type fileTokenCredential struct {
	tokenFile   string
	keyFile     string
	url         string
	proofOrigin string
	held        *hookkit.Held
	mu          sync.Mutex
	presented   string
}

func readNamedFile(variable, path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New(variable + " names " + path + ", which could not be read (" + readErrorCode(err) + ")")
	}
	return decodeUTF8(raw), nil
}

func (f *fileTokenCredential) fileToken() (string, error) {
	text, err := readNamedFile(tokenFileVar, f.tokenFile)
	if err != nil {
		return "", err
	}
	token := hookkit.TrimJS(text)
	if token == "" {
		return "", errors.New(tokenFileVar + " names " + f.tokenFile + ", which holds no token: it is empty or blank")
	}
	if !hookkit.Sendable(token) {
		return "", errors.New(tokenFileVar + " names " + f.tokenFile + ", which holds whitespace or a control character inside its token")
	}
	return holding(f.held, token), nil
}

func (f *fileTokenCredential) fileKey() (*dpopKey, error) {
	text, err := readNamedFile(dpopKeyFileVar, f.keyFile)
	if err != nil {
		return nil, err
	}
	pem := hookkit.TrimJS(text)
	if !pkcs8PEMForm.MatchString(pem) {
		return nil, errors.New(dpopKeyFileVar + " names " + f.keyFile + ", which does not hold one P-256 private key in PKCS#8 PEM")
	}
	return importDPoPKey(pem, dpopKeyFileVar+"'s key "+f.keyFile, false)
}

func (f *fileTokenCredential) Headers(ctx context.Context, method, url, session string) (http.Header, error) {
	origin := "undefined"
	if parsed, ok := hookkit.HTTPURL(f.url); ok {
		origin = parsed.Origin()
	}
	target, ok := hookkit.HTTPURL(url)
	if !ok || origin == "undefined" || target.Origin() != origin {
		shown := "a URL that is not http or https"
		if ok {
			shown = target.Origin()
		}
		return nil, errors.New("the token " + tokenFileVar + " names goes to DISPATCH_URL's origin (" + origin + ") alone, and this request is for " + shown)
	}
	proofURL := url
	if f.proofOrigin != "" {
		proofURL = f.proofOrigin + target.Pathname()
	}
	token, err := f.fileToken()
	if err != nil {
		return nil, err
	}
	key, err := f.fileKey()
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.presented = token
	f.mu.Unlock()
	proof, err := key.proof(method, proofURL, "", token)
	if err != nil {
		return nil, err
	}
	return http.Header{"Authorization": {"DPoP " + token}, "Dpop": {proof}}, nil
}

func (f *fileTokenCredential) Stale() {}

func (f *fileTokenCredential) Secret() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.presented
}
