package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/workgraph"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/work-operations/{operation}", Auth: authAny, Versions: onlyV2,
		Read: readNoHistory,
		Description: "Read a durable pending, refused or committed operation and its receipt after HTTP request-key expiry or a lost answer. " +
			"The credential must prove the initiating session/principal or a recorded participant, and retain access to every original source and contextual view. " +
			"The agreed-verification entries of its intent's decision, and a committed selection's receipt's agreed-verification entries and dispositions, " +
			"leave out each entry whose issue, or whose work, selection issue or destination, the credential cannot see; " +
			"an answer that leaves out nothing is the stored operation byte for byte, and payload_sha256 stays the digest of the stored intent. " +
			"prepared_state, step_ref, a disposition's reason and archival_refs, and document ids are answered as stored: " +
			"they are the actor's opaque or free text, or ids that read nothing without the document's own access. " +
			"The operation id and digest grant no authority. This read works while new canonical entry is disabled.",
		Handler: s.getWorkOperation, Resource: "work-operations", Kind: kindItem, Key: "{operation}",
		Shape: routeShape{Status: http.StatusOK, Response: workgraph.WorkOperationReceipt{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal,
			{Condition: apicode.CanonicalInputInvalid, Code: apicode.WorkInput},
			{Condition: apicode.CanonicalRecordMissing, Code: apicode.WorkNotFound},
			{Condition: apicode.CanonicalSourceUnauthorized, Code: apicode.WorkUnauthorized}},
	}
})
