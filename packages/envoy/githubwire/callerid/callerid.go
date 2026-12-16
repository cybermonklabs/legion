// Package callerid holds the types of the identity a service presents to the GitHub gateway and the
// facts API, a Kubernetes projected service-account token: the workload a token names, the issuer
// and audience a token is held to, and the two ways a presented credential is refused.
package callerid

import (
	"errors"
	"net/http"
)

// Caller is the workload a token names.
type Caller struct {
	Namespace      string
	ServiceAccount string
	Pod            string // the token's kubernetes.io pod name claim; "" where it holds none
}

// Config is the issuer a token must come from and the audience it must carry.
type Config struct {
	Issuer   string // a GKE cluster issuer, https://container.googleapis.com/v1/projects/<p>/locations/<l>/clusters/<c>
	Audience string
	Client   *http.Client
}

// The two refusals of a presented credential: none was presented, or the one presented does not
// hold.
var (
	ErrNoCredential = errors.New("callerid: no bearer credential")
	ErrRefused      = errors.New("callerid: credential refused")
)
