package cipherclient

import "net/http"

const (
	DispatchTokenFileVar   = "DISPATCH_BROKER_TOKEN_FILE"
	DispatchDPoPKeyFileVar = "DISPATCH_BROKER_DPOP_KEY_FILE"
)

type TokenFiles struct{ TokenFile, KeyFile, URL, ProofOrigin string }

func DispatchTokenFiles(func(string) string) (TokenFiles, bool, error) {
	return TokenFiles{}, false, nil
}

func NewTokenFilesTransport(_ TokenFiles, base http.RoundTripper) http.RoundTripper {
	if base == nil {
		return http.DefaultTransport
	}
	return base
}
