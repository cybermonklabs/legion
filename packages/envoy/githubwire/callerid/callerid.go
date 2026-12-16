// Package callerid is the identity a service presents to the GitHub gateway and the facts API: a
// Kubernetes projected service-account token, verified against its cluster's OIDC issuer.
package callerid

import (
	"errors"
	"net/http"
)

// Caller is the workload a verified token names.
type Caller struct {
	Namespace      string
	ServiceAccount string
	Pod            string // the token's kubernetes.io pod name claim; "" where it holds none
}

// Config names the issuer a verifier trusts and the audience a token must carry.
type Config struct {
	Issuer   string // a GKE cluster issuer, https://container.googleapis.com/v1/projects/<p>/locations/<l>/clusters/<c>
	Audience string
	Client   *http.Client
}

// Every failed verification wraps exactly one of these.
var (
	ErrNoCredential = errors.New("callerid: no bearer credential")
	ErrRefused      = errors.New("callerid: credential refused")
)
