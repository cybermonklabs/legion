package dispatchhttp

import (
	"context"
	"net/http"
)

// Bearer is bearerCredential(token): every request carries Authorization: Bearer <token>.
type Bearer struct {
	Token string
}

// Headers is the Authorization header of the token.
func (b Bearer) Headers(context.Context, string, string, string) (http.Header, error) {
	return http.Header{"Authorization": {"Bearer " + b.Token}}, nil
}

// Secret is the token.
func (b Bearer) Secret() string { return b.Token }
