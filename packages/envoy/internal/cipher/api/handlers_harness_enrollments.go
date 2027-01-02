package api

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/proof"
)

// HarnessVerifiers is BROKER_HARNESS_ENROLLMENT_VERIFIERS: the ServiceAccount subjects whose
// service login may call POST /v1/harness-enrollments/{claim}/{nonce}. Nil, the setting unset,
// lists nobody, so the route refuses every service that BROKER_SERVICE_LOGINS admits.
type HarnessVerifiers map[string]struct{}

// ListsVerifier reports whether account may verify harness enrollments.
func (h HarnessVerifiers) ListsVerifier(account string) bool {
	_, listed := h[account]
	return listed
}

// harnessClaimShape is a Legion claim token as the harness enrollment route takes it.
var harnessClaimShape = regexp.MustCompile(`^[a-z][a-z0-9-]{0,127}$`)

// harnessNonceLength is the length of a harness enrollment's connection nonce: 32 bytes in
// unpadded base64url.
const harnessNonceLength = 43

// harnessNonce reports whether nonce is 32 bytes in canonical unpadded base64url.
func harnessNonce(nonce string) bool {
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(nonce)
	return err == nil && len(nonce) == harnessNonceLength && len(decoded) == 32
}

// harnessEnrollmentResponse is POST /v1/harness-enrollments/{claim}/{nonce}'s answer: the pod
// enrollment whose current key signed the proof, and what the broker verified about that pod when
// the enrollment was made.
type harnessEnrollmentResponse struct {
	// The claim the request's path names, which the proof's htu covers.
	Claim string `json:"claim"`
	// The enrollment whose key signed the proof.
	EnrollmentID string `json:"enrollment_id"`
	// The uid of the pod whose projected token made the enrollment.
	PodUID string `json:"pod_uid"`
	// The URL of the issuer of that token.
	Issuer string `json:"issuer"`
	// The ServiceAccount subject of that token, system:serviceaccount:<namespace>:<name>.
	ServiceAccount string `json:"service_account"`
	// The RFC 7638 SHA-256 thumbprint of the enrollment's key, which signed the proof.
	KeyThumbprint string `json:"key_thumbprint"`
	// When the enrollment was made, in Unix microseconds: a later enrollment of the pod has a
	// higher epoch, and a renewal keeps it.
	Epoch int64 `json:"epoch"`
}

// verifyHarnessEnrollment is POST /v1/harness-enrollments/{claim}/{nonce}: a Legion daemon, or
// the central harness service, asks whether the Proof header it relays was signed by the current
// key of a live pod enrollment for this claim and this connection nonce. The route lets a peer
// that holds a pod's enrollment key prove it to a caller that holds no broker state of its own.
//
// The caller logs in as a service (serviceAuth: BROKER_SERVICE_LOGINS) and must be listed in
// BROKER_HARNESS_ENROLLMENT_VERIFIERS, or it is 403 HARNESS_VERIFIER_NOT_LISTED. The request
// target must be the path alone, spelled as the proof's htu spells it (no query, no escaped
// character), and name a claim that matches ^[a-z][a-z0-9-]{0,127}$ and a nonce of 32 bytes in
// unpadded base64url, the request must carry no body and exactly one Proof header, or it is 400
// REQUEST_INVALID. The route reads nothing from a body.
//
// The proof is verified as every session proof is (Deps.Proof): its htm and htu must be this
// request's method and the broker's own URL of this path, so a proof signed for another route,
// claim or nonce fails here, and a proof of this route fails on every other. A proof outside the
// verifier's skew is 409 PROOF_STALE and a jti already taken 409 PROOF_REPLAYED. A proof that does
// not verify, whose key is not the enrollment's current key, whose htm or htu differ, or that is
// a launcher's proof rather than an enrollment's, is 400 PROOF_INVALID. An enrollment that is
// unknown, revoked or past its lease is 410 ENROLLMENT_NOT_LIVE, and a live one that is not a
// pod's verified enrollment 410 ENROLLMENT_NOT_A_POD.
//
// Every check before the proof verifier's takes no jti, so a caller refused there may send the
// same proof again. The verifier takes the jti once the proof verifies, so a launcher's proof, an
// enrollment that is not a pod's, and a failed read after it have spent the proof: the pod signs
// a new one.
func (s *server) verifyHarnessEnrollment(w http.ResponseWriter, r *http.Request, verifier machine.ServiceAccount) {
	if !s.deps.HarnessVerifiers.ListsVerifier(verifier.Subject) {
		writeError(w, http.StatusForbidden, "HARNESS_VERIFIER_NOT_LISTED",
			fmt.Sprintf("%s is not listed to verify harness enrollments (BROKER_HARNESS_ENROLLMENT_VERIFIERS)", verifier.Subject))
		return
	}
	claim, nonce := r.PathValue("claim"), r.PathValue("nonce")
	if r.RequestURI != r.URL.Path || !harnessClaimShape.MatchString(claim) || !harnessNonce(nonce) {
		writeError(w, http.StatusBadRequest, "REQUEST_INVALID",
			"the request must be the route's path alone, with no query and no escaped character, naming a claim that matches ^[a-z][a-z0-9-]{0,127}$ and a nonce of 32 bytes in unpadded base64url")
		return
	}
	if r.ContentLength != 0 {
		writeError(w, http.StatusBadRequest, "REQUEST_INVALID", "this route reads no body, and the request carries one")
		return
	}
	if proofs := r.Header.Values("Proof"); len(proofs) != 1 || proofs[0] == "" {
		writeError(w, http.StatusBadRequest, "REQUEST_INVALID", "the request must carry exactly one Proof header")
		return
	}
	subject, err := s.proofSubject(r)
	if err != nil {
		slog.Warn("broker: a harness enrollment proof was refused", "verifier", verifier.Subject, "claim", claim, "error", err)
	}
	switch {
	case errors.Is(err, proof.ErrStale):
		writeError(w, http.StatusConflict, "PROOF_STALE", err.Error())
		return
	case errors.Is(err, proof.ErrReplayed):
		writeError(w, http.StatusConflict, "PROOF_REPLAYED", err.Error())
		return
	case errors.Is(err, proof.ErrInvalid):
		writeError(w, http.StatusBadRequest, "PROOF_INVALID", err.Error())
		return
	case errors.Is(err, proof.ErrNotLive):
		writeError(w, http.StatusGone, "ENROLLMENT_NOT_LIVE", "the proof's enrollment is not live")
		return
	case rosterUnavailable(w, "verify harness enrollment proof", err):
		return
	case err != nil:
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "verify harness enrollment proof", err)
		return
	}
	if subject.EnrollmentID == "" {
		writeError(w, http.StatusBadRequest, "PROOF_INVALID", "this route needs an enrollment's proof, not a launcher's")
		return
	}
	pod, err := s.deps.Enroll.LivePodIdentity(r.Context(), subject.EnrollmentID)
	switch {
	case errors.Is(err, enroll.ErrNotLive):
		writeError(w, http.StatusGone, "ENROLLMENT_NOT_LIVE", "the proof's enrollment is not live")
		return
	case errors.Is(err, enroll.ErrNotAPod):
		writeError(w, http.StatusGone, "ENROLLMENT_NOT_A_POD", err.Error())
		return
	case err != nil:
		writeUnavailable(w, "DATABASE_UNAVAILABLE", "read harness enrollment", err)
		return
	}
	if pod.Thumbprint != subject.Thumbprint {
		writeError(w, http.StatusGone, "ENROLLMENT_NOT_LIVE", "the proof's enrollment no longer holds the key that signed it")
		return
	}
	slog.Info("broker: verified a harness enrollment", "verifier", verifier.Subject, "claim", claim,
		"enrollment", subject.EnrollmentID, "pod_uid", pod.PodUID, "service_account", pod.ServiceAccount)
	writeJSON(w, http.StatusOK, harnessEnrollmentResponse{
		Claim: claim, EnrollmentID: subject.EnrollmentID, PodUID: pod.PodUID, Issuer: pod.Issuer,
		ServiceAccount: pod.ServiceAccount, KeyThumbprint: pod.Thumbprint, Epoch: pod.Created.UnixMicro(),
	})
}
