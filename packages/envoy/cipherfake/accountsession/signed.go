package accountsession

import (
	"errors"
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipherfake"
)

const (
	signedSkew         = time.Minute
	maxRequestLifetime = 10 * time.Minute
)

// Proof is what the Proof header of a request to the broker says: the enrollment, or the machine
// login, that the caller acts as, and the key that it signed with.
type Proof struct {
	ID           string
	EnrollmentID string
	LoginID      string
	Thumbprint   string
}

// ReadProof reads the proof of r, a request that arrived at the broker of brokerURL. The caller
// holds Thumbprint to the key of the enrollment or the machine login.
func ReadProof(r *http.Request, brokerURL string) (Proof, error) {
	var claims struct {
		ID           string `json:"jti"`
		IssuedAt     int64  `json:"iat"`
		Method       string `json:"htm"`
		URL          string `json:"htu"`
		EnrollmentID string `json:"eid"`
		LoginID      string `json:"lid"`
	}
	thumbprint, err := cipherfake.ReadSigned(r.Header.Get("Proof"), "agent-secrets-proof+jwt", &claims)
	switch {
	case err != nil:
		return Proof{}, err
	case claims.ID == "":
		return Proof{}, errors.New("the proof has no jti")
	case (claims.EnrollmentID == "") == (claims.LoginID == ""):
		return Proof{}, errors.New("the proof names one of an enrollment and a machine login")
	case time.Since(time.Unix(claims.IssuedAt, 0)).Abs() > signedSkew:
		return Proof{}, errors.New("the proof was not made now")
	case claims.Method != r.Method || claims.URL != brokerURL+r.URL.Path:
		return Proof{}, errors.New("the proof is for another request")
	}
	return Proof{ID: claims.ID, EnrollmentID: claims.EnrollmentID, LoginID: claims.LoginID, Thumbprint: thumbprint}, nil
}

// SignedRequest is what a request object asks for, and the key that it is signed with.
type SignedRequest struct {
	Details    []RequestDetail
	Thumbprint string
}

type RequestDetail struct {
	Type       string   `json:"type"`
	Identifier string   `json:"identifier"`
	Service    string   `json:"service"`
	Locations  []string `json:"locations"`
}

// Service is the service that a login's request object names, and "" for each other request.
func (r SignedRequest) Service() string {
	if len(r.Details) != 1 || r.Details[0].Type != "launcher_credential" {
		return ""
	}
	return r.Details[0].Service
}

// ReadRequest reads a request object made for the broker of brokerURL.
func ReadRequest(compact, brokerURL string) (SignedRequest, error) {
	var claims struct {
		ID       string          `json:"jti"`
		Issuer   string          `json:"iss"`
		Audience string          `json:"aud"`
		IssuedAt int64           `json:"iat"`
		Expires  int64           `json:"exp"`
		Details  []RequestDetail `json:"authorization_details"`
	}
	thumbprint, err := cipherfake.ReadSigned(compact, "agent-secrets-request+jwt", &claims)
	issued, expires := time.Unix(claims.IssuedAt, 0), time.Unix(claims.Expires, 0)
	switch {
	case err != nil:
		return SignedRequest{}, err
	case claims.ID == "":
		return SignedRequest{}, errors.New("the request object has no jti")
	case claims.Issuer != thumbprint:
		return SignedRequest{}, errors.New("the request object's iss is not the key that signed it")
	case claims.Audience != brokerURL:
		return SignedRequest{}, errors.New("the request object is for another broker")
	case time.Since(issued).Abs() > signedSkew:
		return SignedRequest{}, errors.New("the request object was not made now")
	case !expires.After(time.Now()) || expires.After(issued.Add(maxRequestLifetime)):
		return SignedRequest{}, errors.New("the request object has ended, or lives too long")
	case len(claims.Details) == 0:
		return SignedRequest{}, errors.New("the request object asks for nothing")
	}
	return SignedRequest{Details: claims.Details, Thumbprint: thumbprint}, nil
}
