package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// PlanDocumentWriteText says, for a v1 route description, which writer RequirePlanDocumentWrite
// admits to a managed plan document, then PlanDocumentChecksText. ManagedPlanDocument manages a
// document once a take of the issue's plan task has stored the task's slot, and DocumentPlays also
// counts a document with no role under the plan role's slug. write names the route's write, such
// as "An edit of", and opens the text.
func PlanDocumentWriteText(write string) string {
	return write + " the plan document of an issue whose plan task has been taken needs the plan holder's current architect, " +
		"on its own proven session in the holding team's project. The plan document is the document in the plan role, " +
		"a document that is not retired, has no role and has the slug " + model.RoleDocumentSlugs[model.ArtifactRolePlan] +
		", or the document of the issue's newest plan. " + PlanDocumentChecksText
}

// PlanDocumentChecksText gives, in RequireTaskPlanSelection's order, the codes a v1 write to a
// managed plan document gets.
const PlanDocumentChecksText = "After checking project scope, Dispatch checks plan authority as follows. " +
	"A plan task with no current holder is 409 STATE_STALE. An inactive holding issue, or a team run of another issue " +
	"that no longer holds a current grant for the plan task of its own issue, is 403 ROLE_HOLDER_FORBIDDEN. A holding " +
	"issue with no proven current architect is also 403 ROLE_HOLDER_FORBIDDEN. After those checks pass, a team grant " +
	"at another attempt than the one the plan task's grant recorded is 409 STATE_STALE. Last, a writer other than " +
	"that architect is 403 ROLE_HOLDER_FORBIDDEN."
