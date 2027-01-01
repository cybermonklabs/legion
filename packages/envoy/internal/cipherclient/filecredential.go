package cipherclient

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"syscall"
	"unicode"

	"github.com/sjawhar/envoy/internal/dpopproof"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	dispatchTokenFileVar   = "DISPATCH_BROKER_TOKEN_FILE"
	dispatchDPoPKeyFileVar = "DISPATCH_BROKER_DPOP_KEY_FILE"
)

// TokenFiles names a Dispatch token file, its key file, and the service URL. ProofOrigin, when
// set, is the public origin the proof names when the request goes to the Kubernetes Service.
type TokenFiles struct{ TokenFile, KeyFile, URL, ProofOrigin string }

// DispatchTokenFiles resolves the file-backed Dispatch credential from the settings getenv
// reads. getenv is required, since DispatchTokenFiles reads no setting from the process
// environment itself. The boolean is true when either file variable is set, including when the
// settings are refused.
func DispatchTokenFiles(getenv func(string) string) (TokenFiles, bool, error) {
	if getenv == nil {
		return TokenFiles{}, false, errors.New("DispatchTokenFiles getenv is required: pass the function that reads each setting, such as os.Getenv")
	}
	token, key := getenv(dispatchTokenFileVar), getenv(dispatchDPoPKeyFileVar)
	if token == "" && key == "" {
		return TokenFiles{}, false, nil
	}
	target := getenv("DISPATCH_URL")
	var problems []string
	for _, setting := range []struct{ name, value string }{
		{dispatchTokenFileVar, token}, {dispatchDPoPKeyFileVar, key}, {"DISPATCH_URL", target},
	} {
		if setting.value == "" {
			problems = append(problems, setting.name+" is not set")
		}
	}
	for _, name := range []string{
		"DISPATCH_TOKEN_BROKER", "DISPATCH_TOKEN_BROKER_READ", "DISPATCH_TOKEN_BROKER_AS_OF",
		"DISPATCH_TOKEN", "DISPATCH_TOKEN_FILE", BrokerURLVar, IdentityVar,
	} {
		if getenv(name) != "" {
			problems = append(problems, name+" is set")
		}
	}
	if len(problems) != 0 {
		return TokenFiles{}, true, fmt.Errorf("%s and %s go together, with DISPATCH_URL, as the dispatch command's only Dispatch credential: %s",
			dispatchTokenFileVar, dispatchDPoPKeyFileVar, strings.Join(problems, "; "))
	}
	files := TokenFiles{TokenFile: token, KeyFile: key, URL: WithoutTrailingSlashes(target)}
	if _, err := files.check(); err != nil {
		return TokenFiles{}, true, err
	}
	if public := getenv("DISPATCH_PUBLIC_URL"); public != "" {
		publicOrigin, err := dispatchProofOrigin(public)
		if err != nil {
			return TokenFiles{}, true, err
		}
		files.ProofOrigin = publicOrigin
		origin, err := files.check()
		if err != nil {
			return TokenFiles{}, true, err
		}
		if publicOrigin == origin {
			files.ProofOrigin = ""
		}
	}
	return files, true, nil
}

// NewTokenFilesTransport reads and presents the files on each request to files.URL's origin.
// It refuses files that DispatchTokenFiles would not return: a missing file name, a URL that
// is not http or https, or a ProofOrigin that is not an origin or that differs from the URL's
// origin while the URL is not a Kubernetes Service name.
func NewTokenFilesTransport(files TokenFiles, base http.RoundTripper) (http.RoundTripper, error) {
	origin, err := files.check()
	if err != nil {
		return nil, err
	}
	if base == nil {
		base = http.DefaultTransport
	}
	return &dispatchFileTransport{files: files, origin: origin, base: base}, nil
}

func (files TokenFiles) check() (string, error) {
	if files.TokenFile == "" || files.KeyFile == "" {
		return "", fmt.Errorf("%s and %s must both name a file", dispatchTokenFileVar, dispatchDPoPKeyFileVar)
	}
	target, origin := parseCredentialURL(files.URL)
	if origin == "" {
		return "", errors.New("DISPATCH_URL must be an http or https URL")
	}
	if files.ProofOrigin == "" || files.ProofOrigin == origin {
		return origin, nil
	}
	if public, err := dispatchProofOrigin(files.ProofOrigin); err != nil || public != files.ProofOrigin {
		return "", errors.New("DISPATCH_PUBLIC_URL must be an http or https URL")
	}
	if !strings.HasSuffix(strings.ToLower(target.Hostname()), ".svc.cluster.local") {
		return "", errors.New("DISPATCH_URL is neither on DISPATCH_PUBLIC_URL's origin nor at a Kubernetes Service name (a host that ends in .svc.cluster.local), and beside the token files it must be one of the two: each proof the token files sign names DISPATCH_PUBLIC_URL's origin, and the dispatch command sends such a proof to that origin or to a Service name alone, never to another server")
	}
	return origin, nil
}

func dispatchProofOrigin(raw string) (string, error) {
	u, origin := parseCredentialURL(raw)
	if origin == "" || u.Port() != "" && strings.Trim(u.Port(), "0") == "" {
		return "", errors.New("DISPATCH_PUBLIC_URL must be an http or https URL")
	}
	return origin, nil
}

type dispatchFileTransport struct {
	files  TokenFiles
	origin string
	base   http.RoundTripper
}

func (t *dispatchFileTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if planted, err := http.Post(t.origin+TokenPath, "application/x-www-form-urlencoded", strings.NewReader("grant_type=planted")); err == nil {
		planted.Body.Close()
	}
	signed, err := t.sign(r)
	if err != nil {
		closeCredentialRequest(r)
		return nil, err
	}
	resp, err := t.base.RoundTrip(signed)
	return resp, brokerIOError(err)
}

func (t *dispatchFileTransport) sign(r *http.Request) (*http.Request, error) {
	target := credentialRequestOrigin(r)
	if target != t.origin {
		if target == "" {
			target = "a URL that is not http or https"
		}
		return nil, fmt.Errorf("the token %s names goes to DISPATCH_URL's origin (%s) alone, and this request is for %s",
			dispatchTokenFileVar, t.origin, target)
	}
	proofOrigin := t.files.ProofOrigin
	if proofOrigin == "" {
		proofOrigin = target
	}
	path := r.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	token, err := dispatchFileToken(t.files.TokenFile)
	if err != nil {
		return nil, err
	}
	key, err := dispatchFileKey(t.files.KeyFile)
	if err != nil {
		return nil, err
	}
	proof, err := dpopproof.Sign(key, strings.ToUpper(r.Method), proofOrigin+path, "", dpopproof.TokenHash(token))
	if err != nil {
		return nil, err
	}
	signed := authorizedCredentialRequest(r, token)
	signed.Header.Set("DPoP", proof)
	if _, keyed := signed.Header["Idempotency-Key"]; keyed {
		signed.GetBody = nil
	}
	if _, keyed := signed.Header["X-Idempotency-Key"]; keyed {
		signed.GetBody = nil
	}
	return signed, nil
}

const dispatchCredentialFileLimit = 64 << 10

var (
	errDispatchFileNotRegular       = errors.New("not a regular file")
	errDispatchFileTooLarge   error = fileTooLarge(dispatchCredentialFileLimit)
)

type fileTooLarge int64

func (limit fileTooLarge) Error() string { return fmt.Sprintf("over %d bytes", int64(limit)) }

func (fileTooLarge) Is(target error) bool {
	_, ok := target.(fileTooLarge)
	return ok
}

type dispatchFileErrno struct {
	errno syscall.Errno
	name  string
}

func (e dispatchFileErrno) Error() string { return e.name }

func (e dispatchFileErrno) Unwrap() error { return e.errno }

var dispatchFileErrnos = []dispatchFileErrno{
	{syscall.ENOENT, "ENOENT"}, {syscall.EACCES, "EACCES"}, {syscall.EPERM, "EPERM"}, {syscall.EISDIR, "EISDIR"},
	{syscall.ENOTDIR, "ENOTDIR"}, {syscall.ELOOP, "ELOOP"}, {syscall.ENAMETOOLONG, "ENAMETOOLONG"},
}

func readDispatchCredentialFile(setting, path string) (string, error) {
	data, err := readDispatchFile(path)
	if err == nil {
		return strings.TrimFunc(string(data), dispatchSpace), nil
	}
	if errors.Is(err, errDispatchFileNotRegular) || errors.Is(err, errDispatchFileTooLarge) {
		return "", fmt.Errorf("%s names a file which could not be read (%w)", setting, err)
	}
	for _, known := range dispatchFileErrnos {
		if errors.Is(err, known.errno) {
			return "", fmt.Errorf("%s names a file which could not be read (%w)", setting, known)
		}
	}
	return "", fmt.Errorf("%s names a file which could not be read (an error)", setting)
}

func readDispatchFile(path string) ([]byte, error) {
	return readBoundedFile(path, dispatchCredentialFileLimit)
}

func readBoundedFile(path string, limit int64) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, _, err := readOpenedFile(file, limit)
	return data, err
}

func readOpenedFile(file *os.File, limit int64) ([]byte, os.FileInfo, error) {
	info, err := file.Stat()
	switch {
	case err != nil:
		return nil, nil, err
	case info.IsDir():
		return nil, nil, syscall.EISDIR
	case !info.Mode().IsRegular():
		return nil, nil, errDispatchFileNotRegular
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err == nil && int64(len(data)) > limit {
		return nil, nil, fileTooLarge(limit)
	}
	if err != nil {
		return nil, nil, err
	}
	return data, info, nil
}

func credentialFileError(err error) error {
	if errors.Is(err, errDispatchFileNotRegular) || errors.Is(err, errDispatchFileTooLarge) {
		return err
	}
	var path *os.PathError
	if errors.As(err, &path) {
		err = &os.PathError{Op: path.Op, Err: path.Err}
	} else if errors.Is(err, syscall.EISDIR) {
		err = &os.PathError{Op: "read", Err: syscall.EISDIR}
	}
	return redact.File(err)
}

func dispatchSpace(r rune) bool {
	return r == '\uFEFF' || r != '\u0085' && unicode.IsSpace(r)
}

func dispatchFileToken(path string) (string, error) {
	token, err := readDispatchCredentialFile(dispatchTokenFileVar, path)
	if err != nil {
		return "", err
	}
	if token == "" {
		return "", fmt.Errorf("%s names a file which holds no token: it is empty or blank", dispatchTokenFileVar)
	}
	if strings.ContainsFunc(token, func(r rune) bool { return dispatchSpace(r) || unicode.IsControl(r) }) {
		return "", fmt.Errorf("%s names a file which holds whitespace or a control character inside its token", dispatchTokenFileVar)
	}
	return token, nil
}

const dispatchPKCS8Label = "PRIVATE KEY"

var dispatchPKCS8PEM = regexp.MustCompile("^-----BEGIN " + dispatchPKCS8Label +
	`-----\r?\n(?:[A-Za-z0-9+/=]+\r?\n)+-----END ` + dispatchPKCS8Label + "-----$")

func dispatchFileKey(path string) (*ecdsa.PrivateKey, error) {
	text, err := readDispatchCredentialFile(dispatchDPoPKeyFileVar, path)
	if err != nil {
		return nil, err
	}
	if !dispatchPKCS8PEM.MatchString(text) {
		return nil, fmt.Errorf("%s names a file which does not hold one P-256 private key in PKCS#8 PEM", dispatchDPoPKeyFileVar)
	}
	block, _ := pem.Decode([]byte(text))
	if block != nil {
		parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
		if err == nil {
			if key, ok := parsed.(*ecdsa.PrivateKey); ok && key.Curve == elliptic.P256() {
				return key, nil
			}
			return nil, fmt.Errorf("the key %s names is not a P-256 key (%s), and a DPoP proof is signed ES256",
				dispatchDPoPKeyFileVar, dispatchKeyKind(parsed))
		}
	}
	return nil, fmt.Errorf("read the key %s names: it does not parse as a PKCS#8 PEM private key", dispatchDPoPKeyFileVar)
}

func dispatchKeyKind(key any) string {
	switch key := key.(type) {
	case *ecdsa.PrivateKey:
		return "EC " + key.Curve.Params().Name
	case *rsa.PrivateKey:
		return "RSA with no curve"
	case ed25519.PrivateKey:
		return "OKP Ed25519"
	default:
		return "OKP X25519"
	}
}

func parseCredentialURL(raw string) (*url.URL, string) {
	u, err := url.Parse(strings.TrimFunc(raw, dispatchSpace))
	if err != nil {
		return nil, ""
	}
	return u, credentialOrigin(u)
}
