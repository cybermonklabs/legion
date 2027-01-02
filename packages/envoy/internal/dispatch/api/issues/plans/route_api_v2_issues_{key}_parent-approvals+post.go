package plans

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/parent-approvals", Caller: routing.Caller{Kind: routing.CallerProvenSession}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Use this route to approve a child's spec or test plan as the architect of its parent issue. " +
			"Use it only when both issues belong to the same project. " +
			"You can approve requirements that only divide work already approved for the parent. " +
			"You can approve a test plan that keeps the child's last approved checks at least as strong. " +
			"The test plan can add new checks. " +
			"It can also change the run of an approved check if the rest of that check stays the same. " +
			"Dispatch cannot tell whether a new run makes the check weaker, so compare the two yourself. " +
			"A person must approve work outside the parent's approved scope, removal of approved child work, or a weaker check. " +
			"A person must also approve additions, edits, or removals of term definitions in the child's spec or Verification.\n\n" +
			"Use the child issue's key in the path. " +
			"Use spec_version for the current spec version you reviewed. " +
			"Use verification_version for the current version of the child's test plan, called Verification in Dispatch. " +
			"Give either version or both.\n\n" +
			"Use divides to pair each requirement added or changed since the child's last approved spec with the approved parent requirement it helps deliver. " +
			"If the child has no approved spec, include every requirement. " +
			"Use carries to pair each check you reuse from the parent with the link to its approved source. " +
			"Use the child block ID as the key in each map and the link to the parent block as the value. " +
			"A new check needs no map entry. " +
			"If you give a map, also give the version of the document it describes.\n\n" +
			"When Dispatch accepts your approval, it returns the approved versions. " +
			"If a requested document is missing, unreadable, or at a different version, Dispatch approves neither document. " +
			"Dispatch explains that problem unless the other document needs a person's approval. " +
			"If a person must approve one of the versions you give, Dispatch records no new approval for either document. " +
			"Dispatch reports the document, its version, and why it needs a person's approval. " +
			"If anything but the run of a check changed and Dispatch cannot tell whether the check is still as strong, a person must decide. " +
			"If a person requests changes, Dispatch blocks parent approval until a person approves the document. " +
			"A parent approval leaves any open request for a person's approval unchanged. " +
			"Use dispatch request-approval on the child issue to ask the person to approve that version. " +
			"You can request a person's approval even after the parent approves.",
		Handler: (&Server{Server: s}).recordParentApproval, Resource: "parent-approvals", Kind: routing.KindCollection,
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: parentApprovalInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: parentApprovalResponse{},
			Also:     []routing.StatusBody{{Status: http.StatusOK, Body: parentApprovalResponse{}}},
			Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: core.SpecFormError{}}}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals: core.StoredVersionRefusals(core.SelectedPlanRefusals([]apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal, core.IssueClosedRefusal, documentkit.SpecFormBrokenRefusal, core.DocumentServiceDownRefusal,
			{Condition: apicode.ParentApprovalNotOwningArchitect, Code: apicode.ParentApproverRequired},
			{Condition: apicode.ParentApprovalExceedsAuthority, Code: apicode.ParentApprovalNeedsPerson},
		}...)...),
	}
})
