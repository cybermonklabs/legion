package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/podperson"
)

// TestEachManagedPodRefusalHasItsOwnFinalCode: each refusal of a managed or legacy person's Pod is
// a final 403 with a code of its own, so the Pod stops instead of trying again, and a refusal that
// wraps one of them keeps its code. The adopted and unprotected refusals wrap
// podperson.ErrManagedPodUnverified, and the legacy ones podperson.ErrNotRostered, so each case
// must come before the general one.
func TestEachManagedPodRefusalHasItsOwnFinalCode(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		err  error
		code string
	}{
		{podperson.ErrManagedPodAdopted, "MANAGED_POD_ADOPTED"},
		{podperson.ErrManagedPodUnprotected, "MANAGED_POD_UNPROTECTED"},
		{podperson.ErrManagedPodNotRunning, "MANAGED_POD_NOT_RUNNING"},
		{podperson.ErrManagedPodImageChanged, "MANAGED_POD_IMAGE_CHANGED"},
		{podperson.ErrManagedPodUnverified, "MANAGED_POD_UNVERIFIED"},
		{podperson.ErrManagedPodProofRequired, "MANAGED_POD_PROOF_REQUIRED"},
		{podperson.ErrLegacyOwnerLabelRetired, "LEGACY_OWNER_LABEL_RETIRED"},
		{podperson.ErrLegacyOwnerLabelAfterCutover, "LEGACY_OWNER_LABEL_AFTER_CUTOVER"},
		{podperson.ErrNotRostered, "POD_IDENTITY_MISMATCH"},
	} {
		for _, err := range []error{row.err, fmt.Errorf("decide the pod: %w", row.err)} {
			w := httptest.NewRecorder()
			answered, unavailable := writePodPersonRefusal(w, err)
			var body struct {
				Code string `json:"code"`
			}
			if decodeErr := json.Unmarshal(w.Body.Bytes(), &body); decodeErr != nil {
				t.Errorf("writePodPersonRefusal(%v) wrote %q, which is no JSON body: %v", err, w.Body.String(), decodeErr)
				continue
			}
			if !answered || unavailable || w.Code != http.StatusForbidden || body.Code != row.code {
				t.Errorf("writePodPersonRefusal(%v) = answered %v, unavailable %v, %d %q; want a final 403 %s",
					err, answered, unavailable, w.Code, body.Code, row.code)
			}
		}
	}
}
