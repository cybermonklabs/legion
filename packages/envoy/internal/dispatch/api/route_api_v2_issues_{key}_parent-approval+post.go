package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/parent-approval", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Description: "Use this route to approve a child's spec or test plan as the architect of its parent issue. " +
			"Use it only when both issues belong to the same project. " +
			"You can approve requirements that only divide work already approved for the parent. " +
			"You can approve a test plan that keeps every agreed check at least as strong. " +
			"The test plan can add new checks. " +
			"You can add a missing subject or program mark without changing the check itself. " +
			"A person must approve work outside the approved scope, removal of approved work, or a weaker check. " +
			"A person must also approve changes to term definitions in the child's spec.\n\n" +
			"Use the child issue's key in the path. " +
			"Use spec_version for the current spec version you reviewed. " +
			"Use verification_version for the current version of the child's test plan, called Verification in Dispatch. " +
			"Give either version or both.\n\n" +
			"Use divides to pair each new or changed child requirement with the approved parent requirement it helps deliver. " +
			"Use carries to pair each check you reuse from the parent with the link to its approved source. " +
			"Use the child block ID as the key in each map and the link to the parent block as the value. " +
			"A new check needs no map entry. " +
			"If you give a map, also give the version of the document it describes.\n\n" +
			"On success, Dispatch returns the recorded approvals. " +
			"If a document is missing, unreadable, or no longer at the requested version, Dispatch returns a notice without recording an approval. " +
			"If a person must approve one of the versions you give, Dispatch records no new approval for either document. " +
			"Dispatch reports the document, its version, and why it needs a person's approval. " +
			"A person must decide if Dispatch cannot tell whether an edited check is still as strong. " +
			"If a person requests changes, wait for a person's approval before you approve a later version. " +
			"A parent approval leaves any open request for a person's approval unchanged. " +
			"Use dispatch request-approval on the child issue to ask the person to approve that version.",
		Handler: s.recordParentApproval, Resource: "parent-approval", Kind: kindCollection,
		Body: requestBody{Kind: bodyJSON, Type: parentApprovalInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: parentApprovalResponse{},
			Also:     []routeAnswer{{Status: http.StatusOK, Body: parentApprovalResponse{}}},
			Refusals: []routeAnswer{{Status: http.StatusConflict, Body: specFormError{}}}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, issueMissingRefusal, issueClosedRefusal, specFormBrokenRefusal,
			{Condition: apicode.ParentApprovalNotOwningArchitect, Code: apicode.ParentApproverRequired},
			{Condition: apicode.ParentApprovalExceedsAuthority, Code: apicode.ParentApprovalNeedsPerson},
		},
	}
})
