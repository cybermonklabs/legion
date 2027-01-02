package dispatchsettings

import (
	"context"
	"errors"
	"net"
	"syscall"
)

const (
	subjectTokenTypeGoogle     = "urn:envoy:params:oauth:token-type:google-identity"
	subjectTokenTypeGitHub     = "urn:envoy:params:oauth:token-type:github-workflow-run"
	subjectTokenTypeJWT        = "urn:ietf:params:oauth:token-type:jwt"
	subjectTokenTypePerson     = "urn:envoy:params:oauth:token-type:person-google-identity"
	subjectTokenTypeKubernetes = "urn:envoy:params:oauth:token-type:kubernetes-service-account"
	grantTypeTokenExchange     = "urn:ietf:params:oauth:grant-type:token-exchange"
	tokenTypeDPoP              = "DPoP"
)

func fetchFailure(err error) error {
	var dns *net.DNSError
	if errors.As(err, &dns) {
		if dns.IsNotFound {
			return &codedError{message: err.Error(), code: "ENOTFOUND", syscall: "getaddrinfo", name: "TypeError"}
		}
		return &codedError{message: err.Error(), code: "EAI_AGAIN", syscall: "getaddrinfo", name: "TypeError"}
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		var errno syscall.Errno
		if errors.As(err, &errno) && errno == syscall.EHOSTUNREACH {
			return &codedError{message: err.Error(), code: "EHOSTUNREACH", name: "TypeError"}
		}
		return &codedError{message: err.Error(), code: "ECONNREFUSED", name: "TypeError"}
	}
	return &codedError{message: err.Error(), code: "ECONNRESET", name: "TypeError"}
}

func ctxAbort(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errTimedOut
	}
	return &abortError{message: "The operation was aborted.", name: "AbortError"}
}
