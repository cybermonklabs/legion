package api

import (
	"fmt"
	"net/http"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The projects of the issues family's states: matrixIssues, public, and matrixIssuesPrivate,
// private and owned by brokerTestPerson, which holds an open child of an issue of matrixIssues.
const (
	matrixIssues        = "MXISS"
	matrixIssuesPrivate = "MXISSP"
)

// The issues the issues family's fill files in matrixIssues, by their number there.
const (
	matrixRenamed = iota + 1
	matrixOwnP0
	matrixPriorityTwo
	matrixDoneParent
	matrixMovedUnderDone
	matrixPrivateChildParent
	matrixAssigned
	matrixLabelCap
	matrixOpenParent
	matrixFreeClaim
	matrixPersonClaim
	matrixSessionClaim
	matrixClosed
	matrixPersonRelease
	matrixSessionRelease
	matrixNearCopied
	matrixLinkedIssue
	matrixLinkedPull
	matrixLinkedElsewhere
	matrixActorClaim
	matrixActorRelease
	// matrixDeepRoot is the root of a chain of parentDepthCap+1 issues, each the parent of the next,
	// down to matrixDeepBottom, under which a new child would stand past the depth cap.
	matrixDeepRoot
)

const matrixDeepBottom = matrixDeepRoot + parentDepthCap

// The GitHub issues the issues family's fill links: matrixTwiceLinked by one issue as an issue and
// by another as a pull request, so an import of it names two issues, and matrixLinkedRef by an
// issue of matrixIssues, so an import of it into another project is refused.
const (
	matrixTwiceLinkedRepo, matrixTwiceLinkedNumber = "acme/matrix", "7"
	matrixLinkedRef                                = "acme/matrix#9"
)

// matrixIssue is the key of the issue numbered number in matrixIssues.
func matrixIssue(number int) string {
	return matrixIssues + "-" + strconv.Itoa(number)
}

// The holders of the claims the issues family's fill writes: a person and a session that no
// credential class acts as.
var (
	matrixClaimPerson  = model.Actor{Kind: "user", ID: "matrix-claim-holder"}
	matrixClaimSession = model.Actor{Kind: "session", ID: "ses_matrix_claim_holder"}
)

// matrixNearCopiedTitle is the title of the issue the near-copy case's create copies.
const matrixNearCopiedTitle = "Rotate the signing keys of the matrix deployment every week"

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name: "issues",
	options: func(*testing.T) testServerOptions {
		return testServerOptions{parentStatusRule: true, issueCreateScope: true}
	},
	fill:  fillCapabilityMatrixIssues,
	cases: capabilityMatrixIssuesCases,
})

func TestCapabilityMatrixIssues(t *testing.T) {
	runCapabilityMatrix(t, "issues")
}

// fillCapabilityMatrixIssues files the issues family's states: matrixIssues' issues in the order
// of their constants, the chain under matrixDeepRoot, the open child of matrixPrivateChildParent in
// matrixIssuesPrivate, the two closed issues, the four claims, the external links, and then
// matrixIssuesPrivate made private.
func fillCapabilityMatrixIssues(t *testing.T, fill capabilityMatrixFill) error {
	for _, project := range []string{matrixIssues, matrixIssuesPrivate} {
		requireTaken(t, "create project "+project, fill.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	}
	labels := make([]string, contracts.MaxIssueLabels)
	for index := range labels {
		labels[index] = fmt.Sprintf("matrix-label-%02d", index)
	}
	for number, issue := range []map[string]any{
		matrixRenamed:            {"title": "The issue the matrix renames"},
		matrixOwnP0:              {"title": "An issue whose own priority is 0", "priority": 0},
		matrixPriorityTwo:        {"title": "An issue whose own priority is 2", "priority": 2},
		matrixDoneParent:         {"title": "A parent the matrix closes"},
		matrixMovedUnderDone:     {"title": "An issue the matrix moves under a done parent"},
		matrixPrivateChildParent: {"title": "A parent of an open child of a private project"},
		matrixAssigned:           {"title": "An issue the matrix assigns"},
		matrixLabelCap:           {"title": "An issue that holds the label cap", "labels": labels},
		matrixOpenParent:         {"title": "An open parent the matrix files under"},
		matrixFreeClaim:          {"title": "An issue nobody claims"},
		matrixPersonClaim:        {"title": "An issue a person claimed"},
		matrixSessionClaim:       {"title": "An issue a session claimed"},
		matrixClosed:             {"title": "An issue the matrix closes"},
		matrixPersonRelease:      {"title": "A person's claim the matrix releases"},
		matrixSessionRelease:     {"title": "A session's claim the matrix releases"},
		matrixNearCopied:         {"title": matrixNearCopiedTitle},
		matrixLinkedIssue:        {"title": "An issue that links a GitHub issue"},
		matrixLinkedPull:         {"title": "An issue that links the pull request of the same number"},
		matrixLinkedElsewhere:    {"title": "An issue that links the GitHub issue another project imports"},
		matrixActorClaim:         {"title": "An issue a claim naming another session asks about"},
		matrixActorRelease:       {"title": "An issue a release naming another session asks about"},
	} {
		if number == 0 {
			continue
		}
		issue["project"], issue["force"] = matrixIssues, true
		if created := createdIssue(t, "file "+matrixIssue(number), fill.asPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixIssue(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixIssue(number))
		}
	}
	for number := matrixDeepRoot; number <= matrixDeepBottom; number++ {
		issue := map[string]any{"project": matrixIssues, "title": fmt.Sprintf("Level %d of a deep chain", number-matrixDeepRoot), "force": true}
		if number > matrixDeepRoot {
			issue["parent"] = matrixIssue(number - 1)
		}
		if created := createdIssue(t, "file "+matrixIssue(number), fill.asPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixIssue(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixIssue(number))
		}
	}
	createdIssue(t, "file the private child", fill.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": matrixIssuesPrivate, "title": "An open child of a private project", "parent": matrixIssue(matrixPrivateChildParent), "force": true,
	}))
	for _, number := range []int{matrixDoneParent, matrixClosed} {
		requireTaken(t, "close "+matrixIssue(number), fill.asPerson(t, http.MethodPatch, "/api/v1/issues/"+matrixIssue(number), map[string]any{"status": "done"}), http.StatusOK)
	}
	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(fill.ctx)
	for number, holder := range map[int]model.Actor{
		matrixPersonClaim: matrixClaimPerson, matrixPersonRelease: matrixClaimPerson,
		matrixSessionClaim: matrixClaimSession, matrixSessionRelease: matrixClaimSession,
	} {
		if err := writeIssueClaim(fill.ctx, tx, matrixIssue(number), &holder); err != nil {
			return fmt.Errorf("claim %s: %w", matrixIssue(number), err)
		}
	}
	for number, url := range map[int]string{
		matrixLinkedIssue:     externalURL(matrixTwiceLinkedRepo, matrixTwiceLinkedNumber),
		matrixLinkedPull:      "https://github.com/" + matrixTwiceLinkedRepo + "/pull/" + matrixTwiceLinkedNumber,
		matrixLinkedElsewhere: "https://github.com/acme/matrix/issues/9",
	} {
		if _, err := tx.Exec(fill.ctx, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_issue')`, matrixIssue(number), url); err != nil {
			return fmt.Errorf("link %s: %w", matrixIssue(number), err)
		}
	}
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	if _, _, err := access.SetOwner(fill.ctx, tx, fill.deps.Events, matrixIssuesPrivate, brokerTestPerson, by); err != nil {
		return err
	}
	if _, _, err := access.SetVisibility(fill.ctx, tx, fill.deps.Events, matrixIssuesPrivate, model.ProjectPrivate, by); err != nil {
		return err
	}
	return tx.Commit(fill.ctx)
}

// matrixIssuesGate is the denial of each class that a layer of every issue write refuses before
// its handler, by the class's name: the limited tokens' (refuseLimitedToken) and the signed-in
// person's (writeNeedsASignedInPerson), for a service's broker token that acts for no person.
var matrixIssuesGate = map[string]matrixWant{
	"read-only-broker":   wantDenied("READ_ONLY_TOKEN"),
	"cut":                wantDenied("READ_ONLY_TOKEN"),
	"read-only-personal": wantDenied("READ_ONLY_TOKEN"),
	"results-only":       wantDenied("RESULTS_ONLY_TOKEN"),
	"approve-only":       wantDenied("APPROVE_ONLY_TOKEN"),
	"service-broker":     wantDenied("SIGN_IN_REQUIRED"),
}

// matrixPersonScoped is allowed for each class whose credential holds the person scope, which a
// release passes over another holder's claim on (releaseIssueClaimAs).
var matrixPersonScoped = map[string]matrixWant{
	"browser": wantAllowed(), "person-broker": wantAllowed(), "box-sign-in": wantAllowed(), "writing-personal": wantAllowed(),
}

// matrixIssuesWant is the issues family's want of class: its layer's denial where a layer refuses
// it, else its own want in byClass, else writer.
func matrixIssuesWant(writer matrixWant, byClass map[string]matrixWant) func(credentialClass) matrixWant {
	return func(class credentialClass) matrixWant {
		if gate, gated := matrixIssuesGate[class.name]; gated {
			return gate
		}
		if want, named := byClass[class.name]; named {
			return want
		}
		return writer
	}
}

// matrixCreateGate is the refusal of each class that holds neither the person scope nor the
// issue-create scope, which a create refuses on this family's servers, whose
// DISPATCH_ISSUE_CREATE_SCOPE is on (refuseIssueCreateWithoutScope).
var matrixCreateGate = map[string]matrixWant{
	"project-scoped": wantDenied("ISSUE_CREATE_SCOPE_REQUIRED"),
	"shared-agent":   wantDenied("ISSUE_CREATE_SCOPE_REQUIRED"),
	"service-token":  wantDenied("ISSUE_CREATE_SCOPE_REQUIRED"),
}

// matrixCreateWant is matrixIssuesWant for a create whose body's project the class reads: its
// layer's denial, else its own want in byClass (a refusal the create makes before its scope
// check, the writer's), else the create scope's refusal, else writer.
func matrixCreateWant(writer matrixWant, byClass map[string]matrixWant) func(credentialClass) matrixWant {
	return func(class credentialClass) matrixWant {
		if gate, gated := matrixIssuesGate[class.name]; gated {
			return gate
		}
		if want, named := byClass[class.name]; named {
			return want
		}
		if gate, gated := matrixCreateGate[class.name]; gated {
			return gate
		}
		return writer
	}
}

// capabilityMatrixIssuesCases are the issues family's cases: the issue update, the create and
// the claim and its release, each on the states the census's rules of their routes refuse on.
var capabilityMatrixIssuesCases = []capabilityMatrixCase{
	{tool: "dispatch_issue_update", state: "renamed",
		targets: map[string]string{"issue": matrixIssue(matrixRenamed)}, policy: map[string]any{"title": "Renamed by the matrix"},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_issue_update", state: "own-priority-0",
		targets: map[string]string{"issue": matrixIssue(matrixOwnP0)}, policy: map[string]any{"priority": 0},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_issue_update", state: "priority-2-to-0",
		targets: map[string]string{"issue": matrixIssue(matrixPriorityTwo)}, policy: map[string]any{"priority": 0},
		want: matrixIssuesWant(wantDenied("OAUTH_SCOPE_REQUIRED"), map[string]matrixWant{"browser": wantAllowed()})},
	{tool: "dispatch_issue_update", state: "under-a-done-parent",
		targets: map[string]string{"issue": matrixIssue(matrixMovedUnderDone)}, policy: map[string]any{"parent": matrixIssue(matrixDoneParent)},
		want: matrixIssuesWant(wantDenied("PARENT_STATUS_CONFLICT"), nil)},
	{tool: "dispatch_issue_update", state: "close-with-a-private-open-child",
		targets: map[string]string{"issue": matrixIssue(matrixPrivateChildParent)}, policy: map[string]any{"status": "done"},
		want: matrixIssuesWant(wantDenied("PARENT_STATUS_CONFLICT"), nil)},
	{tool: "dispatch_issue_update", state: "assignee-not-allowed",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"assignee": "matrix-nobody-allowed"},
		want: matrixIssuesWant(wantDenied("ASSIGNEE_NOT_ALLOWED"), nil)},
	{tool: "dispatch_issue_update", state: "labels-past-the-cap",
		targets: map[string]string{"issue": matrixIssue(matrixLabelCap)}, policy: map[string]any{"labels_add": []any{"matrix-label-past-the-cap"}},
		want: matrixIssuesWant(wantDenied("LABELS_INPUT"), nil)},

	{tool: "dispatch_issue", state: "near-copy",
		policy: map[string]any{"project": matrixIssues, "title": "Rotate the signing keys of the matrix deployment each week"},
		want:   matrixCreateWant(wantRuleAtCall("POSSIBLE_DUPLICATE"), nil)},
	{tool: "dispatch_issue", state: "forced",
		policy: map[string]any{"project": matrixIssues, "title": "A forced create of the matrix", "force": true},
		want:   matrixCreateWant(wantAllowed(), nil)},
	{tool: "dispatch_issue", state: "under-an-open-parent", traced: true,
		policy: map[string]any{"project": matrixIssues, "title": "A child the matrix files", "parent": matrixIssue(matrixOpenParent), "force": true},
		want:   matrixCreateWant(wantAllowed(), nil)},
	{tool: "dispatch_issue", state: "under-a-done-parent",
		policy: map[string]any{"project": matrixIssues, "title": "A child of a done parent", "parent": matrixIssue(matrixDoneParent), "force": true},
		want:   matrixCreateWant(wantDenied("PARENT_STATUS_CONFLICT"), nil)},
	{tool: "dispatch_issue", state: "missing-project",
		policy: map[string]any{"project": "MXNONE", "title": "A create in a project no row holds", "force": true},
		want:   matrixIssuesWant(wantTargetNotReadable(), nil)},
	{tool: "dispatch_issue", state: "private-project",
		policy: map[string]any{"project": matrixIssuesPrivate, "title": "A create in a private project", "force": true},
		want:   matrixIssuesWant(wantTargetNotReadable(), map[string]matrixWant{"browser": wantAllowed()})},
	{tool: "dispatch_issue", state: "assignee-not-allowed",
		policy: map[string]any{"project": matrixIssues, "title": "A create for a login nobody allowed", "assignee": "matrix-nobody-allowed", "force": true},
		want:   matrixCreateWant(wantDenied("ASSIGNEE_NOT_ALLOWED"), nil)},
	{tool: "dispatch_issue", state: "priority-0",
		policy: map[string]any{"project": matrixIssues, "title": "A create at priority 0", "priority": 0, "force": true},
		want:   matrixCreateWant(wantDenied("OAUTH_SCOPE_REQUIRED"), map[string]matrixWant{"browser": wantAllowed()})},
	{tool: "dispatch_issue", state: "under-a-p0-parent",
		policy: map[string]any{"project": matrixIssues, "title": "A child of a P0 parent", "parent": matrixIssue(matrixOwnP0), "force": true},
		want:   matrixCreateWant(wantDenied("OAUTH_SCOPE_REQUIRED"), map[string]matrixWant{"browser": wantAllowed()})},
	{tool: "dispatch_issue", state: "under-a-private-parent",
		policy: map[string]any{"project": matrixIssues, "title": "A child of a private project's issue", "parent": matrixIssuesPrivate + "-1", "force": true},
		want:   matrixCreateWant(wantAllowed(), nil)},
	{tool: "dispatch_issue", state: "under-a-missing-parent",
		policy: map[string]any{"project": matrixIssues, "title": "A child of an issue nobody filed", "parent": matrixIssue(999), "force": true},
		want:   matrixCreateWant(wantDenied("PARENT_INPUT"), nil)},
	{tool: "dispatch_issue", state: "past-the-depth-cap",
		policy: map[string]any{"project": matrixIssues, "title": "A child past the depth cap", "parent": matrixIssue(matrixDeepBottom), "force": true},
		want:   matrixCreateWant(wantDenied("PARENT_TOO_DEEP"), nil)},
	{tool: "dispatch_issue", state: "blocked-by-a-missing-issue",
		policy: map[string]any{"project": matrixIssues, "title": "A create that waits on an issue nobody filed", "blocked_by": []any{matrixIssue(999)}, "force": true},
		want:   matrixCreateWant(wantDenied("BLOCKED_BY_INPUT"), nil)},
	{tool: "dispatch_issue", state: "advances-a-missing-priority",
		policy: map[string]any{"project": matrixIssues, "title": "A create that advances a priority nobody made", "advances": []any{capabilityMissingID}, "force": true},
		want:   matrixCreateWant(wantDenied("ADVANCES_INPUT"), nil)},
	{tool: "dispatch_issue", state: "unknown-component",
		policy: map[string]any{"project": matrixIssues, "title": "A create on a component nobody imported", "components": map[string]any{"mode": "explicit", "ids": []any{"matrix-no-such-component"}}, "force": true},
		want:   matrixCreateWant(wantDenied("COMPONENTS_INPUT"), nil)},
	{tool: "dispatch_issue", state: "external-linked-twice",
		policy: map[string]any{"project": matrixIssues, "title": "An import of a GitHub issue two issues link", "external": matrixTwiceLinkedRepo + "#" + matrixTwiceLinkedNumber, "force": true},
		want:   matrixCreateWant(wantDenied("AMBIGUOUS_ISSUE_REF"), nil)},
	{tool: "dispatch_issue", state: "external-of-another-project",
		policy: map[string]any{"project": brokerTestProject, "title": "An import of a GitHub issue another project holds", "external": matrixLinkedRef, "force": true},
		want:   matrixCreateWant(wantDenied("EXTERNAL_PROJECT_MISMATCH"), nil)},
	{tool: "dispatch_issue", state: "actor-of-another-session",
		policy: map[string]any{"project": matrixIssues, "title": "A create naming another session", "force": true, "actor": matrixOtherSession},
		added:  map[string]any{"actor": matrixOtherSession},
		want:   matrixCreateWant(wantAllowed(), matrixProvingSession)},

	{tool: "dispatch_claim", state: "free",
		targets: map[string]string{"issue": matrixIssue(matrixFreeClaim)},
		want:    matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_claim", state: "person-held",
		targets: map[string]string{"issue": matrixIssue(matrixPersonClaim)},
		want:    matrixIssuesWant(wantDenied("ISSUE_CLAIMED"), nil)},
	{tool: "dispatch_claim", state: "session-held",
		targets: map[string]string{"issue": matrixIssue(matrixSessionClaim)},
		want:    matrixIssuesWant(wantRuleAtCall("ISSUE_CLAIMED"), nil)},
	{tool: "dispatch_claim", state: "closed",
		targets: map[string]string{"issue": matrixIssue(matrixClosed)},
		want:    matrixIssuesWant(wantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_claim", state: "release-person-held",
		targets: map[string]string{"issue": matrixIssue(matrixPersonRelease)}, policy: map[string]any{"release": true},
		want: matrixIssuesWant(wantDenied("ISSUE_CLAIMED"), matrixPersonScoped)},
	{tool: "dispatch_claim", state: "release-session-held",
		targets: map[string]string{"issue": matrixIssue(matrixSessionRelease)}, policy: map[string]any{"release": true},
		want: matrixIssuesWant(wantRuleAtCall("ISSUE_CLAIMED"), matrixPersonScoped)},
	{tool: "dispatch_claim", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixIssue(matrixActorClaim)}, policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantAllowed(), matrixProvingSession)},
	{tool: "dispatch_claim", state: "release-actor-of-another-session",
		targets: map[string]string{"issue": matrixIssue(matrixActorRelease)}, policy: map[string]any{"release": true, "actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantAllowed(), matrixProvingSession)},
}

// matrixOtherSession is a body's actor naming a session no credential class proves.
var matrixOtherSession = map[string]any{"kind": "session", "id": "ses_matrix_other"}

// matrixProvingSession is the refusal of a body naming another session than the one the class's
// broker token proves (sessionActorOf), by each class whose credential proves one.
var matrixProvingSession = map[string]matrixWant{
	"person-broker": wantDenied("ACTOR_SESSION_MISMATCH"), "project-scoped": wantDenied("ACTOR_SESSION_MISMATCH"),
	"box-sign-in": wantDenied("ACTOR_SESSION_MISMATCH"),
}

var _ = capabilityMatrixStates{
	"api.sessionActorOf": {cases: []string{"dispatch_issue/actor-of-another-session", "dispatch_claim/actor-of-another-session", "dispatch_claim/release-actor-of-another-session"}},
	"api.allowedLogin":   {cases: []string{"dispatch_issue/assignee-not-allowed", "dispatch_issue_update/assignee-not-allowed"}},
	"api.parseIssueAssignee": {noInput: "dispatch_issue and dispatch_issue_update declare assignee a string (checkGoingArguments), " +
		"so no planned step sends the assignee of another JSON kind parseIssueAssignee refuses 400 INVALID_ISSUE"},
	"api.boundedIssueKeys": {noInput: "dispatch_issue's blocked_by holds at most 20 keys by its schema (checkGoingArguments), " +
		"contracts.MaxIssueBlockers, and dispatch_issue_update declares no blocked_by, needs or needs_add"},
	"api.componentsInputRefusal": {cases: []string{"dispatch_issue/unknown-component"}},
	"api.createParentConflict":   {cases: []string{"dispatch_issue/under-a-done-parent"}},
	"api.foreignDependencyTargets": {noFixture: "on POST /api/v2/issues only a credential that names one project reaches it, and the matrix's one " +
		"such class (project-scoped, liveNamedToken) holds neither person nor issue-create, which this family's servers " +
		"(DISPATCH_ISSUE_CREATE_SCOPE on) refuse before it"},
	"api.readCreateParent":              {cases: []string{"dispatch_issue/under-a-missing-parent"}},
	"api.refuseBlockedByTargets":        {cases: []string{"dispatch_issue/blocked-by-a-missing-issue"}},
	"api.refuseIssueCreateWithoutScope": {cases: []string{"dispatch_issue/forced"}},
	"api.refuseNewChildP0WithoutScope":  {cases: []string{"dispatch_issue/under-a-p0-parent"}},
	"api.refuseP0WithoutScope":          {cases: []string{"dispatch_issue/priority-0"}},
	"api.refuseParentTooDeep":           {cases: []string{"dispatch_issue/past-the-depth-cap"}},
	"api.requireLivePriority":           {cases: []string{"dispatch_issue/advances-a-missing-priority"}},
	"api.resolveIssueRef":               {cases: []string{"dispatch_issue/external-linked-twice"}},
	"api.server.readIssueCreate":        {cases: []string{"dispatch_issue/external-of-another-project"}},
	"api.claimTakeRefusal":              {cases: []string{"dispatch_claim/closed"}},
	"api.fieldScopeRefusal": {noInput: "dispatch_claim declares no force, so its binding of PUT /api/v2/issues/{key}/claim " +
		"never sends the force fieldScopeRefusal holds to the person scope"},
	"api.mergeIssueLabels":     {cases: []string{"dispatch_issue_update/labels-past-the-cap"}},
	"api.openChildrenOfAClose": {cases: []string{"dispatch_issue_update/close-with-a-private-open-child"}},
	"api.decidePatchP0":        {cases: []string{"dispatch_issue_update/priority-2-to-0"}},
	"api.refuseOpenForeignChildren": {noInput: "dispatch_issue_update declares no refuse_open_foreign_children, so its binding of " +
		"PATCH /api/v2/issues/{key} never sends the member that runs the rule"},
	"api.parentStatusConflictOf": {cases: []string{"dispatch_issue_update/under-a-done-parent"}},
}
