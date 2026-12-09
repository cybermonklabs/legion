package apicode

import "net/http"

var (
	CanonicalWorkflowsDisabled = v2Only("CANONICAL_WORKFLOWS_DISABLED", http.StatusConflict)
	WorkInput                  = v2Only("WORK_INPUT", http.StatusBadRequest)
	WorkNotFound               = v2Only("WORK_NOT_FOUND", http.StatusNotFound)
	WorkUnauthorized           = v2Only("WORK_UNAUTHORIZED", http.StatusForbidden)
	WorkRevisionConflict       = v2Only("WORK_REVISION_CONFLICT", http.StatusConflict)
	WorkReservationConflict    = v2Only("WORK_RESERVATION_CONFLICT", http.StatusConflict)
	WorkBindingConflict        = v2Only("WORK_BINDING_CONFLICT", http.StatusConflict)
	WorkOperationConflict      = v2Only("WORK_OPERATION_CONFLICT", http.StatusConflict)
	WorkConsentRequired        = v2Only("WORK_CONSENT_REQUIRED", http.StatusConflict)

	CanonicalEntryDisabled      = Condition{"canonical workflow entry disabled"}
	CanonicalInputInvalid       = Condition{"canonical work input invalid"}
	CanonicalRecordMissing      = Condition{"canonical work or operation missing or inaccessible"}
	CanonicalSourceUnauthorized = Condition{"canonical work source authority not proven"}
	CanonicalRevisionChanged    = Condition{"canonical work expected revision changed"}
	CanonicalReservationHeld    = Condition{"canonical work reservation already held"}
	CanonicalBindingHeld        = Condition{"canonical work or view already bound"}
	CanonicalOperationChanged   = Condition{"canonical operation has another immutable intent"}
	CanonicalConsentMissing     = Condition{"canonical holder has not consented to this operation"}
)
