package gcp

import (
	"context"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"

	"golang.org/x/oauth2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

func (b *writer) storeInterceptor(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
	var answered peer.Peer
	err := invoker(ctx, method, req, reply, cc, append(slices.Clip(opts), grpc.Peer(&answered))...)
	return b.storeFailure(path.Base(method), answered.Addr != nil, err)
}

func (b *writer) storeFailure(method string, reached bool, err error) error {
	if err == nil {
		return nil
	}
	call := "Secret Manager " + method
	answer, ok := status.FromError(err)
	if !ok {
		return redact.Masked(err, call+" failed: "+redact.Class(err).Error())
	}
	words := call + " answered " + answer.Code().String() + " (its message is not printed)"
	if class, unreached := storeUnreached(answer, reached); unreached {
		words = call + " failed: it did not reach Secret Manager (" + class + ")"
	} else if answer.Code() == codes.Unauthenticated && b.tokens.failure() != nil {
		words = call + " answered Unauthenticated: " + b.tokens.failure().Error()
	} else if permission := gcpMissingPermission(answer.Message()); permission != "" {
		words = call + " answered " + answer.Code().String() + " (missing permission: " + permission + "; its message is not printed)"
	}
	return &storeRefusal{words: words, status: status.New(answer.Code(), words), err: err}
}

const x509UnknownAuthority = "x509: certificate signed by unknown authority"

func storeUnreached(answer *status.Status, reached bool) (string, bool) {
	text := answer.Message()
	switch {
	case reached || answer.Code() != codes.Unavailable:
		return "", false
	case strings.Contains(text, x509UnknownAuthority):
		return redact.ClassTLS + ": " + x509UnknownAuthority, true
	case strings.Contains(text, "authentication handshake failed"):
		return redact.ClassTLS, true
	case strings.Contains(text, "name resolver error"), strings.Contains(text, "no such host"):
		return redact.ClassNameResolution, true
	case strings.Contains(text, "connection refused"):
		return redact.ClassRefused, true
	case strings.Contains(text, "i/o timeout"):
		return redact.ClassTimedOut, true
	}
	return redact.ClassRequestFailed, true
}

type storeRefusal struct {
	words  string
	status *status.Status
	err    error
}

func (e *storeRefusal) Error() string              { return e.words }
func (e *storeRefusal) Unwrap() error              { return e.err }
func (e *storeRefusal) GRPCStatus() *status.Status { return e.status }

var gcpPermission = regexp.MustCompile(`Permission '([a-z]{1,64}(?:\.[a-zA-Z]{1,64}){1,8})' denied`)

var gcpCallPermissions = map[string][]string{
	"ListSecrets":         {"secretmanager.secrets.list"},
	"GetSecret":           {"secretmanager.secrets.get"},
	"CreateSecret":        {"secretmanager.secrets.create"},
	"UpdateSecret":        {"secretmanager.secrets.update"},
	"DeleteSecret":        {"secretmanager.secrets.delete"},
	"AddSecretVersion":    {"secretmanager.versions.add", "cloudkms.cryptoKeyVersions.useToEncrypt"},
	"AccessSecretVersion": {"secretmanager.versions.access", "cloudkms.cryptoKeyVersions.useToDecrypt"},
	"GetSecretVersion":    {"secretmanager.versions.get"},
	"ListSecretVersions":  {"secretmanager.versions.list"},
	"TestIamPermissions":  nil,
}

var gcpPermissions = secretstore.PermissionsOf(gcpCallPermissions)

func gcpMissingPermission(message string) string {
	match := gcpPermission.FindStringSubmatch(message)
	switch {
	case match == nil:
		return ""
	case gcpPermissions[match[1]]:
		return match[1]
	}
	return secretstore.PermissionNotNamed
}

type storeTokens struct {
	oauth2.TokenSource
	mu   sync.Mutex
	last error
}

func (s *storeTokens) Token() (*oauth2.Token, error) {
	token, err := s.TokenSource.Token()
	s.mu.Lock()
	s.last = err
	s.mu.Unlock()
	return token, err
}

func (s *storeTokens) failure() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}
