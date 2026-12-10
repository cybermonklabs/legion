package brokercall

import (
	"context"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// PodIdentity names a pod from its projected token. Only the broker verifies that token.
type PodIdentity struct{ Subject, PodUID string }

func (p PodIdentity) String() string {
	return fmt.Sprintf("account %s, pod uid %s", p.Subject, p.PodUID)
}

// PodClaims reads only the pod identity, never trusting these claims as authentication. The
// broker verifies the same token and refuses a runtime id other than its verified pod UID.
func PodClaims(token string) (PodIdentity, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return PodIdentity{}, errors.New("the projected service-account token in the file --pod-token-file names is not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return PodIdentity{}, errors.New("the claims of the projected token in the file --pod-token-file names are not base64url")
	}
	var claims struct {
		Subject    string `json:"sub"`
		Kubernetes struct {
			Pod struct {
				UID string `json:"uid"`
			} `json:"pod"`
		} `json:"kubernetes.io"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return PodIdentity{}, errors.New("the claims of the projected token in the file --pod-token-file names are not JSON")
	}
	id := PodIdentity{Subject: claims.Subject, PodUID: claims.Kubernetes.Pod.UID}
	if id.PodUID == "" {
		return PodIdentity{}, errors.New("the projected token is bound to no pod (it names no kubernetes.io.pod.uid), so it enrolls nothing: a pod must present the token its own projection mounts, not one `kubectl create token` minted")
	}
	if id.Subject == "" {
		return PodIdentity{}, errors.New("the projected token names no subject (sub), so it names no ServiceAccount to log in as")
	}
	return id, nil
}

// PodLauncherSigner proves the ephemeral key a pod's token login bound its credential to.
type PodLauncherSigner struct {
	Key          *ecdsa.PrivateKey
	CredentialID string
}

func (s *PodLauncherSigner) Sign(method, url string) (string, error) {
	return proof.SignLauncher(s.Key, s.CredentialID, method, url, time.Now())
}

// SignPodLogin is the signed token-login request shared by the CLI and in-process services.
func SignPodLogin(key *ecdsa.PrivateKey, audience cipheraddr.Address, runtimeID, service string, now time.Time) (string, error) {
	return record.Sign(key, audience.Raw(), []record.AuthorizationDetail{{Type: "launcher_credential", Identifier: runtimeID, Service: service}}, "", "", nil, now)
}

// EnrollPod logs in with the pod's projected token and enrolls key as that pod's session key.
// It renews the lease even for an existing enrollment, whose idempotent create does not renew it.
// No key or enrollment is written to disk, and all network work belongs to ctx.
func (c *Client) EnrollPod(ctx context.Context, key *ecdsa.PrivateKey, token, service string, projects []string) (*KeySigner, time.Time, error) {
	identity, err := PodClaims(token)
	if err != nil {
		return nil, time.Time{}, err
	}
	launcherKey, err := proof.NewKey()
	if err != nil {
		return nil, time.Time{}, err
	}
	request, err := SignPodLogin(launcherKey, c.base, identity.PodUID, service, time.Now())
	if err != nil {
		return nil, time.Time{}, err
	}
	credential, err := c.TokenLogin(ctx, token, request)
	if err != nil {
		return nil, time.Time{}, err
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		return nil, time.Time{}, err
	}
	enrollment, _, err := c.CreatePodEnrollment(ctx, &PodLauncherSigner{Key: launcherKey, CredentialID: credential}, identity.PodUID, thumbprint, token, projects)
	if err != nil {
		return nil, time.Time{}, err
	}
	signer := &KeySigner{Key: key, EnrollmentID: enrollment}
	expires, err := c.RenewEnrollment(ctx, signer, enrollment, token)
	if err != nil {
		return nil, time.Time{}, err
	}
	return signer, expires, nil
}
