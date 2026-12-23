package api

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The projects of the issues family's states: matrixIssues, public, and matrixIssuesPrivate,
// private and owned by brokerTestPerson, which holds an open child of an issue of matrixIssues.
// matrixIssuesProven is public and requires daemon proof of role holders; matrixIssuesUnruled is
// public too, and the parent-status rule, which holds in the other two public projects, omits it.
const (
	matrixIssues        = "MXISS"
	matrixIssuesPrivate = "MXISSP"
	matrixIssuesUnruled = "MXISSU"
	matrixIssuesProven  = "MXISSPR"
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
	matrixMoved
	// matrixLegionRoot carries the legion label, so matrixLegionChild, its child, is a child Legion
	// runs, whose status only a person or the project's controller moves (authorizeChildStatus).
	matrixLegionRoot
	matrixLegionChild
	matrixLegionLabelled
	// matrixClosedChild is a closed child of matrixOpenParent, which only a person or the
	// project's controller reopens in a project the parent-status rule lists (decidePatchReopen).
	matrixClosedChild
	// matrixMovedClose is closed by the matrix at priority 0 with a move next to itself, which the
	// p0 rule refuses before the move's plan does (refuseP0BeforeSettlement, planBoardMove).
	matrixMovedClose
	// matrixValidMoveClose is closed by the matrix with a move to a valid place, which the check
	// answers at-call (closeMoveAtCall).
	matrixValidMoveClose
	// matrixLabelCapMoved holds the label cap and is moved by the matrix under a done parent, which
	// the parent-status rule refuses before the cap does (parentStatusConflictOf,
	// patchLabelsMergeRefusal).
	matrixLabelCapMoved
	// matrixLegionMovedClose carries the legion label and is closed by the matrix with a move to a
	// valid place and its labels replaced, which the close-rights check refuses a class that is no
	// person before the move's plan (refuseUnauthorizedCloseBeforeSettlement, planBoardMove).
	matrixLegionMovedClose
	matrixArchitectChild
	// matrixDeepRoot is the root of a chain of parentDepthCap+1 issues, each the parent of the next,
	// down to matrixDeepBottom, under which a new child would stand past the depth cap.
	matrixDeepRoot
)

const matrixDeepBottom = matrixDeepRoot + parentDepthCap

const (
	matrixUnprovenArchitectRoot = iota + 1
	matrixUnprovenArchitectChild
	matrixProvenArchitectRoot
	matrixProvenArchitectChild
)

func matrixProvenIssue(number int) string {
	return matrixIssuesProven + "-" + strconv.Itoa(number)
}

// The issues the issues family's fill files in matrixIssuesUnruled, by their number there: the
// states the parent-status rule refuses in matrixIssues. matrixUnruledParent and
// matrixUnruledClosed each hold an open child, and matrixUnruledDone is closed.
const (
	matrixUnruledParent = iota + 1
	matrixUnruledParentChild
	matrixUnruledClosed
	matrixUnruledClosedChild
	matrixUnruledDone
	matrixUnruledMoved
)

// matrixUnruledIssue is the key of the issue numbered number in matrixIssuesUnruled.
func matrixUnruledIssue(number int) string {
	return matrixIssuesUnruled + "-" + strconv.Itoa(number)
}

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
	name:    "issues",
	private: matrixIssuesPrivate,
	public:  matrixIssues,
	options: func(*testing.T) testServerOptions {
		return testServerOptions{parentStatusRuleProjects: []string{matrixIssues, matrixIssuesProven}, issueCreateScope: true}
	},
	fill:  fillCapabilityMatrixIssues,
	cases: capabilityMatrixIssuesCases,
})

func TestCapabilityMatrixIssues(t *testing.T) {
	t.Parallel()
	runCapabilityMatrix(t, "issues")
}

// fillCapabilityMatrixIssues files the issues family's states: matrixIssues' issues in the order
// of their constants, the chain under matrixDeepRoot, the open child of matrixPrivateChildParent in
// matrixIssuesPrivate, matrixIssuesUnruled's issues, matrixIssuesProven's architect trees, the four
// closed issues, the four claims, the architect publications, the external links, matrixIssuesPrivate
// on the writing personal token's list, and then matrixIssuesPrivate made private.
func fillCapabilityMatrixIssues(t *testing.T, fill capabilityMatrixFill) error {
	for _, project := range []string{matrixIssues, matrixIssuesPrivate, matrixIssuesUnruled, matrixIssuesProven} {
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
		matrixMoved:              {"title": "An issue the matrix moves on the board"},
		matrixLegionRoot:         {"title": "The root of a tree Legion runs", "labels": []string{legion.Label}},
		matrixLegionChild:        {"title": "A child Legion runs", "parent": matrixIssue(matrixLegionRoot)},
		matrixLegionLabelled:     {"title": "An issue that carries the legion label", "labels": []string{legion.Label}},
		matrixClosedChild:        {"title": "A closed child the matrix reopens", "parent": matrixIssue(matrixOpenParent)},
		matrixMovedClose:         {"title": "An issue the matrix closes at priority 0 with a move next to itself"},
		matrixValidMoveClose:     {"title": "An issue the matrix closes with a move to a valid place"},
		matrixLabelCapMoved:      {"title": "An issue that holds the label cap, moved under a done parent", "labels": labels},
		matrixLegionMovedClose:   {"title": "An issue that carries the legion label, closed with a move and its labels replaced", "labels": []string{legion.Label}},
		matrixArchitectChild:     {"title": "An unstarted child whose architect was published without daemon proof", "parent": matrixIssue(matrixLegionRoot)},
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
	for number, issue := range []map[string]any{
		matrixUnruledParent:      {"title": "A parent the matrix closes with its child where the rule does not hold"},
		matrixUnruledParentChild: {"title": "An open child closed with its parent", "parent": matrixUnruledIssue(matrixUnruledParent)},
		matrixUnruledClosed:      {"title": "A parent the matrix closes over its open child"},
		matrixUnruledClosedChild: {"title": "An open child its parent's close leaves open", "parent": matrixUnruledIssue(matrixUnruledClosed)},
		matrixUnruledDone:        {"title": "A done parent where the rule does not hold"},
		matrixUnruledMoved:       {"title": "An issue the matrix moves under a done parent where the rule does not hold"},
	} {
		if number == 0 {
			continue
		}
		issue["project"], issue["force"] = matrixIssuesUnruled, true
		if created := createdIssue(t, "file "+matrixUnruledIssue(number), fill.asPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixUnruledIssue(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixUnruledIssue(number))
		}
	}
	for number, issue := range []map[string]any{
		matrixUnprovenArchitectRoot:  {"title": "A Legion root whose architect has no daemon publication proof", "labels": []string{legion.Label}},
		matrixUnprovenArchitectChild: {"title": "An unstarted child whose architect needs daemon republication", "parent": matrixProvenIssue(matrixUnprovenArchitectRoot)},
		matrixProvenArchitectRoot:    {"title": "A Legion root whose architect has daemon publication proof", "labels": []string{legion.Label}},
		matrixProvenArchitectChild:   {"title": "An unstarted child whose architect the daemon proved", "parent": matrixProvenIssue(matrixProvenArchitectRoot)},
	} {
		if number == 0 {
			continue
		}
		issue["project"], issue["force"] = matrixIssuesProven, true
		if created := createdIssue(t, "file "+matrixProvenIssue(number), fill.asPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixProvenIssue(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixProvenIssue(number))
		}
	}
	requireTaken(t, "require proven sessions in "+matrixIssuesProven, fill.asPerson(t, http.MethodPut,
		"/api/v1/projects/"+matrixIssuesProven+"/proven-sessions", map[string]any{}), http.StatusOK)
	for _, key := range []string{matrixIssue(matrixDoneParent), matrixIssue(matrixClosed), matrixIssue(matrixClosedChild), matrixUnruledIssue(matrixUnruledDone)} {
		requireTaken(t, "close "+key, fill.asPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}), http.StatusOK)
	}
	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	for number, holder := range map[int]model.Actor{
		matrixPersonClaim: matrixClaimPerson, matrixPersonRelease: matrixClaimPerson,
		matrixSessionClaim: matrixClaimSession, matrixSessionRelease: matrixClaimSession,
	} {
		if err := writeIssueClaim(fill.ctx, tx, matrixIssue(number), &holder); err != nil {
			return fmt.Errorf("claim %s: %w", matrixIssue(number), err)
		}
	}
	// The legacy mirror would otherwise clear the proof stored by the by-session publication.
	if _, err := tx.Exec(fill.ctx, `set local legion.role_holders_by_session = 'on'`); err != nil {
		return err
	}
	for _, holder := range []struct {
		key    string
		proven bool
	}{
		{matrixIssue(matrixLegionRoot), false},
		{matrixProvenIssue(matrixUnprovenArchitectRoot), false},
		{matrixProvenIssue(matrixProvenArchitectRoot), true},
	} {
		if _, err := tx.Exec(fill.ctx, `with published as (
			insert into issue_role_session_holders (issue_key, role, session, daemon_proven)
			values ($1, 'architect', $2, $3)
		)
		insert into issue_role_holders (issue_key, role, session) values ($1, 'architect', $2)`,
			holder.key, brokerTestSession, holder.proven); err != nil {
			return fmt.Errorf("publish the architect of %s: %w", holder.key, err)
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
	if err := listOnWritingPersonalToken(fill.ctx, tx, matrixIssuesPrivate); err != nil {
		return err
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

// listOnWritingPersonalToken lists project on the writing personal class's token, as a mint naming
// it in projects does (tokenProjects). An agent credential reads a private project only where its
// list names it (access.VisibleProjectsSQL), so this is the one class whose fixture can make it read
// its family's private project: every other agent class's list is its broker's answer, or it has
// none.
func listOnWritingPersonalToken(ctx context.Context, tx pgx.Tx, project string) error {
	hash := sha256.Sum256([]byte(writingPersonalToken))
	listed, err := tx.Exec(ctx, `update agent_tokens set projects = array_append(projects, $1) where token_hash = $2`, project, hash[:])
	if err != nil {
		return fmt.Errorf("list %s on the writing personal token: %w", project, err)
	}
	if listed.RowsAffected() != 1 {
		return fmt.Errorf("list %s on the writing personal token: %d tokens listed it, want 1", project, listed.RowsAffected())
	}
	return nil
}

// matrixPrivateReaders is want for each class whose viewer reads its family's private project:
// the browser, as brokerTestPerson, who owns it, and the writing personal token, whose list the
// fill names it on (listOnWritingPersonalToken). A rule held to what its caller sees answers every
// other class as for a row nobody holds.
func matrixPrivateReaders(want matrixWant) map[string]matrixWant {
	return map[string]matrixWant{"browser": want, "writing-personal": want}
}

// matrixRestrictedCreate is the project-scoped-restricted class's want of every create: POST
// /api/v2/issues is sightOpenOnly, so the sight gate refuses a restricted member before its
// handler, whatever the body names (sightClassRefusal).
var matrixRestrictedCreate = new(wantDenied("RESTRICTED_MEMBER"))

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

// wantCloseMoveAtCall is the at-call of a close's move (closeMoveAtCall); status is its call's, 0
// for any.
func wantCloseMoveAtCall(status int) matrixWant {
	want := wantRuleAtCall("RANK_INPUT")
	want.status, want.message = status, "a close plans its move on the board only after statements the check cannot read, "+
		"so only the call decides whether the plan refuses the move"
	return want
}

// matrixCreateGate is the refusal of each class that holds neither the person scope nor the
// issue-create scope, which a create refuses on this family's servers, whose
// DISPATCH_ISSUE_CREATE_SCOPE is on (refuseIssueCreateWithoutScope).
var matrixCreateGate = map[string]matrixWant{
	"project-scoped": wantDenied("ISSUE_CREATE_SCOPE_REQUIRED"),
	"shared-agent":   wantDenied("ISSUE_CREATE_SCOPE_REQUIRED"),
	"service-token":  wantDenied("ISSUE_CREATE_SCOPE_REQUIRED"),
}

// matrixCreateWant is matrixIssuesWant for a create: its layer's denial, else its own want in
// byClass (a refusal the create makes before its scope check, the writer's), else the create
// scope's refusal, which the create makes before it reads the body's project, else writer.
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
		want: matrixIssuesWant(wantDenied("OAUTH_SCOPE_REQUIRED"), map[string]matrixWant{"browser": wantAllowed()}),
		// The p0 rule reads the issue's own priority, which makes the write a move to 0
		// (decidePatchP0 after loadIssue), so it is a rule that reads the row: it comes after
		// the verdict on a target the class may write but not read.
		restricted: new(wantTargetWritable())},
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
	{tool: "dispatch_issue_update", state: "blank-label",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"labels": []any{" "}},
		want:       matrixIssuesWant(wantDenied("LABELS_INPUT"), nil),
		restricted: matrixBodyBeforeTheTarget("LABELS_INPUT")},
	{tool: "dispatch_issue_update", state: "blank-title",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"title": "   "},
		want:       matrixIssuesWant(wantDenied("INVALID_ISSUE"), nil),
		restricted: matrixBodyBeforeTheTarget("INVALID_ISSUE")},
	{tool: "dispatch_issue_update", state: "stale-sequence",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"title": "Renamed past a stale read", "expected_sequence": 0},
		want: matrixIssuesWant(wantDenied("ISSUE_CHANGED"), nil)},
	{tool: "dispatch_issue_update", state: "status-change-on-a-stale-sequence",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"status": "done", "include_children": true, "expected_sequence": 0},
		want: matrixIssuesWant(wantDenied("ISSUE_CHANGED"), nil)},
	{tool: "dispatch_issue_update", state: "unknown-component",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"components": map[string]any{"mode": "explicit", "ids": []any{"matrix-no-such-component"}}},
		want: matrixIssuesWant(wantDenied("COMPONENTS_INPUT"), nil)},
	{tool: "dispatch_issue_update", state: "under-a-missing-parent",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"parent": matrixIssue(999)},
		want: matrixIssuesWant(wantDenied("PARENT_INPUT"), nil)},
	{tool: "dispatch_issue_update", state: "past-the-depth-cap",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"parent": matrixIssue(matrixDeepBottom)},
		want: matrixIssuesWant(wantDenied("PARENT_TOO_DEEP"), nil)},
	{tool: "dispatch_issue_update", state: "external-links-as-strings",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"external_links": []any{"https://github.com/acme/matrix/issues/9"}},
		want: matrixIssuesWant(matrixWant{verdict: "at-call", reason: "INPUT_REFUSED", code: "INVALID_JSON"}, nil)},
	{tool: "dispatch_issue_update", state: "advances-two-without-a-revision",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"advances": []any{capabilityMissingID, capabilityPrivateComment}},
		want: matrixIssuesWant(wantDenied("ADVANCES_REVISION"), nil)},
	{tool: "dispatch_issue_update", state: "advances-a-missing-priority",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"advances": []any{capabilityMissingID}},
		want: matrixIssuesWant(wantDenied("ADVANCES_INPUT"), nil)},
	{tool: "dispatch_issue_update", state: "closed-issue-renamed",
		targets: map[string]string{"issue": matrixIssue(matrixClosed)}, policy: map[string]any{"title": "Renamed while closed"},
		want: matrixIssuesWant(wantDenied("ISSUE_CLOSED"), nil)},
	// The plan leaves out each child its caller does not see (planStatusChangeOn), so the parent's
	// close is its first step and meets the open child there, answered with no child named
	// (seenConflictIssues); a caller that reads the child plans it first, and the parent's later step
	// checks the rule on what that step wrote. The unseen class reads the child, since a write by a
	// token that names a project holds that project in its viewer (holdToSight).
	{tool: "dispatch_issue_update", state: "close-with-its-private-child",
		targets: map[string]string{"issue": matrixIssue(matrixPrivateChildParent)}, policy: map[string]any{"status": "done", "include_children": true},
		want:   matrixIssuesWant(wantDenied("PARENT_STATUS_CONFLICT"), matrixPrivateReaders(wantRuleAtCall("PARENT_STATUS_CONFLICT"))),
		unseen: new(wantRuleAtCall("PARENT_STATUS_CONFLICT"))},
	{tool: "dispatch_issue_update", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixIssue(matrixRenamed)}, policy: map[string]any{"title": "Renamed naming another session", "actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantAllowed(), matrixProvingSession)},
	// The parent check answers a parent its caller does not see as one nobody filed
	// (foreignDependencyTargets).
	{tool: "dispatch_issue_update", state: "parent-in-a-private-project",
		targets: map[string]string{"issue": matrixIssue(matrixRenamed)}, policy: map[string]any{"parent": matrixIssuesPrivate + "-1"},
		want:   matrixIssuesWant(wantDenied("PARENT_INPUT"), matrixPrivateReaders(wantRuleAtCall("ISSUE_CYCLE"))),
		unseen: new(wantRuleAtCall("ISSUE_CYCLE"))},
	{tool: "dispatch_issue_update", state: "moved-between-two-issues",
		targets: map[string]string{"issue": matrixIssue(matrixMoved)}, policy: map[string]any{"after": matrixIssue(matrixOwnP0), "before": matrixIssue(matrixPriorityTwo)},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_issue_update", state: "moved-next-to-itself",
		targets: map[string]string{"issue": matrixIssue(matrixMoved)}, policy: map[string]any{"before": matrixIssue(matrixMoved)},
		want: matrixIssuesWant(wantDenied("RANK_INPUT"), nil)},
	{tool: "dispatch_issue_update", state: "moved-between-unordered-neighbours",
		targets: map[string]string{"issue": matrixIssue(matrixMoved)}, policy: map[string]any{"after": matrixIssue(matrixPriorityTwo), "before": matrixIssue(matrixOwnP0)},
		want: matrixIssuesWant(wantDenied("RANK_INPUT"), nil)},
	{tool: "dispatch_issue_update", state: "moved-after-a-private-issue",
		targets: map[string]string{"issue": matrixIssue(matrixMoved)}, policy: map[string]any{"after": matrixIssuesPrivate + "-1", "before": matrixIssue(matrixOwnP0)},
		want: matrixIssuesWant(wantDenied("RANK_INPUT"), matrixPrivateReaders(wantAllowed()))},
	{tool: "dispatch_issue_update", state: "closed-issue-moved",
		targets: map[string]string{"issue": matrixIssue(matrixClosed)}, policy: map[string]any{"after": matrixIssue(matrixOwnP0), "before": matrixIssue(matrixPriorityTwo)},
		want: matrixIssuesWant(wantAllowed(), nil)},
	// The write refuses the p0 rule's priority before it plans the move, and the parent-status rule
	// before the label cap, so each case answers the earlier refusal where the later one holds too.
	// Where the p0 rule lets the close through, its move is at-call (closeMoveAtCall).
	{tool: "dispatch_issue_update", state: "close-at-priority-0-moved-next-to-itself",
		targets: map[string]string{"issue": matrixIssue(matrixMovedClose)},
		policy:  map[string]any{"status": "done", "priority": 0, "before": matrixIssue(matrixMovedClose)},
		want:    matrixIssuesWant(wantDenied("OAUTH_SCOPE_REQUIRED"), map[string]matrixWant{"browser": wantCloseMoveAtCall(http.StatusBadRequest)}),
		// The move's plan reads the issue's rank, which makes it a read of the row.
		restricted: new(wantTargetWritable())},
	// A close plans its move after statements the check cannot read, so a close that moves the
	// issue to a valid place is at-call too.
	{tool: "dispatch_issue_update", state: "close-moved-to-a-valid-place",
		targets:    map[string]string{"issue": matrixIssue(matrixValidMoveClose)},
		policy:     map[string]any{"status": "done", "after": matrixIssue(matrixOwnP0), "before": matrixIssue(matrixPriorityTwo)},
		want:       matrixIssuesWant(wantCloseMoveAtCall(0), nil),
		restricted: new(wantTargetWritable())},
	// The write refuses the close's rights before it plans the move, so a class the close-rights
	// check refuses is denied where the move would be at-call; a person's close moves the issue.
	{tool: "dispatch_issue_update", state: "close-moved-replacing-the-legion-label",
		targets: map[string]string{"issue": matrixIssue(matrixLegionMovedClose)},
		policy: map[string]any{"status": "done", "labels": []any{"matrix-unlabelled"}, "after": matrixIssue(matrixOwnP0),
			"before": matrixIssue(matrixPriorityTwo)},
		want: matrixIssuesWant(wantDenied("LEGION_LABEL_NOT_PERMITTED"), map[string]matrixWant{"browser": wantCloseMoveAtCall(0),
			"person-broker": wantCloseMoveAtCall(0), "box-sign-in": wantCloseMoveAtCall(0), "writing-personal": wantCloseMoveAtCall(0)}),
		pod: new(wantDenied("LEGION_LABEL_NOT_PERMITTED"))},
	{tool: "dispatch_issue_update", state: "labels-past-the-cap-under-a-done-parent",
		targets: map[string]string{"issue": matrixIssue(matrixLabelCapMoved)},
		policy:  map[string]any{"labels_add": []any{"matrix-label-past-the-cap"}, "parent": matrixIssue(matrixDoneParent)},
		want:    matrixIssuesWant(wantDenied("PARENT_STATUS_CONFLICT"), nil)},
	{tool: "dispatch_issue_update", state: "status-change-with-a-move",
		targets: map[string]string{"issue": matrixIssue(matrixAssigned)}, policy: map[string]any{"status": "done", "include_children": true, "before": matrixIssue(matrixOwnP0)},
		want:       matrixIssuesWant(wantDenied("STATUS_CHANGE_INPUT"), nil),
		restricted: matrixBodyBeforeTheTarget("STATUS_CHANGE_INPUT")},
	{tool: "dispatch_issue_update", state: "missing-issue",
		targets: map[string]string{"issue": matrixIssue(999)}, policy: map[string]any{"title": "Renamed where no issue stands"},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixUnreadableTarget)},
	{tool: "dispatch_issue_update", state: "legion-child-started",
		targets: map[string]string{"issue": matrixIssue(matrixLegionChild)}, policy: map[string]any{"status": "in_progress"},
		want: matrixIssuesWant(wantDenied("STATUS_WRITE_NOT_PERMITTED"), matrixPersonScoped),
		pod:  new(wantDenied("STATUS_WRITE_NOT_PERMITTED"))},
	{tool: "dispatch_issue_update", state: "legion-child-todo-with-legacy-architect",
		targets: map[string]string{"issue": matrixIssue(matrixArchitectChild)}, policy: map[string]any{"status": "todo"},
		want: matrixIssuesWant(wantDenied("STATUS_WRITE_NOT_PERMITTED"), matrixPersonScoped),
		pod:  new(wantAllowed())},
	{tool: "dispatch_issue_update", state: "legion-child-todo-with-unproven-architect",
		targets: map[string]string{"issue": matrixProvenIssue(matrixUnprovenArchitectChild)}, policy: map[string]any{"status": "todo"},
		want: matrixIssuesWant(wantDenied("STATUS_WRITE_NOT_PERMITTED"), matrixPersonScoped),
		pod: new(matrixWant{verdict: "denied", code: "STATUS_WRITE_NOT_PERMITTED",
			message: "The daemon must republish MXISSPR-1's role holders with its own credential."}),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "legion-child-todo-with-daemon-proven-architect",
		targets: map[string]string{"issue": matrixProvenIssue(matrixProvenArchitectChild)}, policy: map[string]any{"status": "todo"},
		want:       matrixIssuesWant(wantDenied("STATUS_WRITE_NOT_PERMITTED"), matrixPersonScoped),
		pod:        new(wantAllowed()),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "legion-label-removed",
		targets: map[string]string{"issue": matrixIssue(matrixLegionLabelled)}, policy: map[string]any{"labels": []any{"matrix-unlabelled"}},
		want: matrixIssuesWant(wantDenied("LEGION_LABEL_NOT_PERMITTED"), matrixPersonScoped),
		pod:  new(wantDenied("LEGION_LABEL_NOT_PERMITTED"))},
	{tool: "dispatch_issue_update", state: "closed-child-reopened",
		targets: map[string]string{"issue": matrixIssue(matrixClosedChild)}, policy: map[string]any{"status": "todo"},
		want: matrixIssuesWant(wantDenied("STATUS_WRITE_NOT_PERMITTED"), matrixPersonScoped),
		pod:  new(wantDenied("STATUS_WRITE_NOT_PERMITTED"))},
	// The parent-status rule does not hold in matrixIssuesUnruled, so no step of a write there
	// meets it: not a status change's later step, whose own check reads only
	// what the rule holds in (ParentStatusRule.reach), and not the plan's check. A move under the
	// done parent goes on to the wait-path check of its parent link, which only the write reads.
	// The restricted class's token lists matrixIssues alone, which narrows every project a
	// restricted member's credential reaches, so the project gate answers an issue of
	// matrixIssuesUnruled as one no row holds (projectScopeRefusal).
	{tool: "dispatch_issue_update", state: "children-closed-where-the-rule-does-not-hold",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledParent)}, policy: map[string]any{"status": "done", "include_children": true},
		want:       matrixIssuesWant(wantAllowed(), nil),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "close-with-an-open-child-where-the-rule-does-not-hold",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledClosed)}, policy: map[string]any{"status": "done"},
		want:       matrixIssuesWant(wantAllowed(), nil),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_issue_update", state: "under-a-done-parent-where-the-rule-does-not-hold",
		targets: map[string]string{"issue": matrixUnruledIssue(matrixUnruledMoved)}, policy: map[string]any{"parent": matrixUnruledIssue(matrixUnruledDone)},
		want:       matrixIssuesWant(wantRuleAtCall("ISSUE_CYCLE"), nil),
		restricted: new(wantDenied("PROJECT_SCOPE"))},

	{tool: "dispatch_issue", state: "near-copy",
		policy:     map[string]any{"project": matrixIssues, "title": "Rotate the signing keys of the matrix deployment each week"},
		want:       matrixCreateWant(wantRuleAtCall("POSSIBLE_DUPLICATE"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "forced",
		policy:     map[string]any{"project": matrixIssues, "title": "A forced create of the matrix", "force": true},
		want:       matrixCreateWant(wantAllowed(), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "under-an-open-parent", traced: true,
		policy:     map[string]any{"project": matrixIssues, "title": "A child the matrix files", "parent": matrixIssue(matrixOpenParent), "force": true},
		want:       matrixCreateWant(wantAllowed(), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "under-a-done-parent",
		policy:     map[string]any{"project": matrixIssues, "title": "A child of a done parent", "parent": matrixIssue(matrixDoneParent), "force": true},
		want:       matrixCreateWant(wantDenied("PARENT_STATUS_CONFLICT"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "under-a-done-parent-where-the-rule-does-not-hold",
		policy:     map[string]any{"project": matrixIssuesUnruled, "title": "A child of a done parent where the rule does not hold", "parent": matrixUnruledIssue(matrixUnruledDone), "force": true},
		want:       matrixCreateWant(wantAllowed(), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "missing-project",
		policy:     map[string]any{"project": "MXNONE", "title": "A create in a project no row holds", "force": true},
		want:       matrixCreateWant(wantTargetNotReadable(), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "private-project",
		policy:     map[string]any{"project": matrixIssuesPrivate, "title": "A create in a private project", "force": true},
		want:       matrixCreateWant(wantTargetNotReadable(), matrixPrivateReaders(wantAllowed())),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "assignee-not-allowed",
		policy:     map[string]any{"project": matrixIssues, "title": "A create for a login nobody allowed", "assignee": "matrix-nobody-allowed", "force": true},
		want:       matrixCreateWant(wantDenied("ASSIGNEE_NOT_ALLOWED"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "priority-0",
		policy:     map[string]any{"project": matrixIssues, "title": "A create at priority 0", "priority": 0, "force": true},
		want:       matrixCreateWant(wantDenied("OAUTH_SCOPE_REQUIRED"), map[string]matrixWant{"browser": wantAllowed()}),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "under-a-p0-parent",
		policy:     map[string]any{"project": matrixIssues, "title": "A child of a P0 parent", "parent": matrixIssue(matrixOwnP0), "force": true},
		want:       matrixCreateWant(wantDenied("OAUTH_SCOPE_REQUIRED"), map[string]matrixWant{"browser": wantAllowed()}),
		restricted: matrixRestrictedCreate},
	// The parent check answers a parent its caller does not see as one nobody filed
	// (foreignDependencyTargets).
	{tool: "dispatch_issue", state: "under-a-private-parent",
		policy:     map[string]any{"project": matrixIssues, "title": "A child of a private project's issue", "parent": matrixIssuesPrivate + "-1", "force": true},
		want:       matrixCreateWant(wantDenied("PARENT_INPUT"), matrixPrivateReaders(wantAllowed())),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "under-a-missing-parent",
		policy:     map[string]any{"project": matrixIssues, "title": "A child of an issue nobody filed", "parent": matrixIssue(999), "force": true},
		want:       matrixCreateWant(wantDenied("PARENT_INPUT"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "past-the-depth-cap",
		policy:     map[string]any{"project": matrixIssues, "title": "A child past the depth cap", "parent": matrixIssue(matrixDeepBottom), "force": true},
		want:       matrixCreateWant(wantDenied("PARENT_TOO_DEEP"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "blocked-by-a-missing-issue",
		policy:     map[string]any{"project": matrixIssues, "title": "A create that waits on an issue nobody filed", "blocked_by": []any{matrixIssue(999)}, "force": true},
		want:       matrixCreateWant(wantDenied("BLOCKED_BY_INPUT"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "advances-a-missing-priority",
		policy:     map[string]any{"project": matrixIssues, "title": "A create that advances a priority nobody made", "advances": []any{capabilityMissingID}, "force": true},
		want:       matrixCreateWant(wantDenied("ADVANCES_INPUT"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "unknown-component",
		policy:     map[string]any{"project": matrixIssues, "title": "A create on a component nobody imported", "components": map[string]any{"mode": "explicit", "ids": []any{"matrix-no-such-component"}}, "force": true},
		want:       matrixCreateWant(wantDenied("COMPONENTS_INPUT"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "external-linked-twice",
		policy:     map[string]any{"project": matrixIssues, "title": "An import of a GitHub issue two issues link", "external": matrixTwiceLinkedRepo + "#" + matrixTwiceLinkedNumber, "force": true},
		want:       matrixCreateWant(wantDenied("AMBIGUOUS_ISSUE_REF"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "external-of-another-project",
		policy:     map[string]any{"project": brokerTestProject, "title": "An import of a GitHub issue another project holds", "external": matrixLinkedRef, "force": true},
		want:       matrixCreateWant(wantDenied("EXTERNAL_PROJECT_MISMATCH"), nil),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "actor-of-another-session",
		policy:     map[string]any{"project": matrixIssues, "title": "A create naming another session", "force": true, "actor": matrixOtherSession},
		added:      map[string]any{"actor": matrixOtherSession},
		want:       matrixCreateWant(wantAllowed(), matrixProvingSession),
		restricted: matrixRestrictedCreate},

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
	{tool: "dispatch_claim", state: "missing-issue",
		targets: map[string]string{"issue": matrixIssue(999)},
		want:    matrixIssuesWant(wantTargetNotReadable(), matrixUnreadableTarget)},
	{tool: "dispatch_claim", state: "release-missing-issue",
		targets: map[string]string{"issue": matrixIssue(999)}, policy: map[string]any{"release": true},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixUnreadableTarget)},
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
	"api.sessionActorOf": {cases: []string{"dispatch_issue/actor-of-another-session", "dispatch_issue_update/actor-of-another-session",
		"dispatch_claim/actor-of-another-session", "dispatch_claim/release-actor-of-another-session"}},
	"api.allowedLogin": {cases: []string{"dispatch_issue/assignee-not-allowed", "dispatch_issue_update/assignee-not-allowed"}},
	"api.parseIssueAssignee": {noInput: "dispatch_issue and dispatch_issue_update declare assignee a string (checkGoingArguments), " +
		"so no planned step sends the assignee of another JSON kind parseIssueAssignee refuses 400 INVALID_ISSUE"},
	"api.boundedIssueKeys": {noInput: "dispatch_issue's blocked_by holds at most 20 keys by its schema (checkGoingArguments), " +
		"contracts.MaxIssueBlockers, and dispatch_issue_update declares no blocked_by, needs or needs_add"},
	"api.componentsInputRefusal":   {cases: []string{"dispatch_issue/unknown-component", "dispatch_issue_update/unknown-component"}},
	"api.createParentConflict":     {cases: []string{"dispatch_issue/under-a-done-parent"}},
	"api.foreignDependencyTargets": {cases: []string{"dispatch_issue_update/parent-in-a-private-project"}},
	"api.readCreateParent":         {cases: []string{"dispatch_issue/under-a-missing-parent"}},
	"api.refuseBlockedByTargets":   {cases: []string{"dispatch_issue/blocked-by-a-missing-issue"}},
	"PATCH /api/v2/issues/{key} api.refuseBlockedByTargets": {noInput: "dispatch_issue_update declares no blocked_by, needs, " +
		"needs_add or needs_remove, so its binding of PATCH /api/v2/issues/{key} never names a target"},
	"the function literal #1 in api.foreignDependencyTargets": {cases: []string{"dispatch_issue_update/parent-in-a-private-project",
		"dispatch_issue/under-a-private-parent"}},
	"api.refuseIssueCreateWithoutScope": {cases: []string{"dispatch_issue/forced"}},
	"api.refuseNewChildP0WithoutScope":  {cases: []string{"dispatch_issue/under-a-p0-parent"}},
	"api.refuseP0WithoutScope":          {cases: []string{"dispatch_issue/priority-0"}},
	"api.refuseParentTooDeep":           {cases: []string{"dispatch_issue/past-the-depth-cap", "dispatch_issue_update/past-the-depth-cap"}},
	"api.requireLivePriority":           {cases: []string{"dispatch_issue/advances-a-missing-priority", "dispatch_issue_update/advances-a-missing-priority"}},
	"api.resolveIssueRef":               {cases: []string{"dispatch_issue/external-linked-twice"}},
	"api.server.readIssueCreate":        {cases: []string{"dispatch_issue/external-of-another-project"}},
	"api.claimTakeRefusal":              {cases: []string{"dispatch_claim/closed"}},
	"api.fieldScopeRefusal": {noInput: "dispatch_claim declares no force, so its binding of PUT /api/v2/issues/{key}/claim " +
		"never sends the force fieldScopeRefusal holds to the person scope"},
	"api.labelsMergeRefusal": {cases: []string{"dispatch_issue_update/labels-past-the-cap"}},
	"api.decidePatchP0":      {cases: []string{"dispatch_issue_update/priority-2-to-0"}},
	"api.refuseOpenForeignChildren": {noInput: "dispatch_issue_update declares no refuse_open_foreign_children, so its binding of " +
		"PATCH /api/v2/issues/{key} never sends the member that runs the rule"},
	"api.parentStatusConflictOf": {cases: []string{"dispatch_issue_update/under-a-done-parent",
		"dispatch_issue_update/close-with-a-private-open-child"}},
	"api.closedIssueWriteRefusal": {cases: []string{"dispatch_issue_update/closed-issue-renamed"}},
	"api.issueSequenceRefusal":    {cases: []string{"dispatch_issue_update/stale-sequence"}},
	"api.normalizeLabels":         {cases: []string{"dispatch_issue_update/blank-label"}},
	"api.readIssueWrite":          {cases: []string{"dispatch_issue_update/blank-title"}},
	"api.refuseAdvancesRevision":  {cases: []string{"dispatch_issue_update/advances-two-without-a-revision"}},
	"api.refuseTakenExternalLinks": {noInput: "dispatch_issue_update's external_links reach PATCH /api/v2/issues/{key} as strings, which its " +
		"decoder refuses (it takes link objects), so no planned step carries the links refuseTakenExternalLinks reads " +
		"(dispatch_issue_update/external-links-as-strings)"},
	"api.validateIssueParent":       {cases: []string{"dispatch_issue_update/under-a-missing-parent"}},
	"api.server.planStatusChangeOn": {cases: []string{"dispatch_issue_update/status-change-on-a-stale-sequence"}},
	"the function literal #2 in api.server.planStatusChangeOn": {
		cases: []string{"dispatch_issue_update/close-with-its-private-child"}},
	"api.mergeNeeds": {noInput: "dispatch_issue_update declares no needs_add or needs_remove, so its binding of " +
		"PATCH /api/v2/issues/{key} never sends the change mergeNeeds refuses"},
	"api.refuseBoardRank": {cases: []string{"dispatch_issue_update/moved-next-to-itself", "dispatch_issue_update/moved-between-unordered-neighbours",
		"dispatch_issue_update/moved-after-a-private-issue"}},
	"api.issueWriteFence.refuseForeignEvents": {noFixture: "on one snapshot planStatusChangeOn has refused an expected_sequence that " +
		"is not the issue's last event before the fence reads, so the fence finds no event after it: only another writer's event " +
		"between the call's steps makes it refuse"},
	"api.recheckPatchP0": {noFixture: "it repeats decidePatchP0's controller read under the write's lock, so on one snapshot it " +
		"holds whatever decidePatchP0 decided: only a binding another writer changed between the two reads makes it refuse"},
	"api.recheckStatusController": {noFixture: "it repeats the status controller read of decidePatchReopen, authorizeChildStatus and " +
		"checkLegionLabelRemoval under the write's lock, so on one snapshot it holds whatever they decided: only a binding another writer " +
		"changed between the two reads makes it refuse"},
	"api.server.authorizeChildStatus": {cases: []string{"dispatch_issue_update/legion-child-started",
		"dispatch_issue_update/legion-child-todo-with-legacy-architect",
		"dispatch_issue_update/legion-child-todo-with-unproven-architect",
		"dispatch_issue_update/legion-child-todo-with-daemon-proven-architect"}},
	"api.checkLegionLabelRemoval":      {cases: []string{"dispatch_issue_update/legion-label-removed"}},
	"api.requireChildReopenController": {cases: []string{"dispatch_issue_update/closed-child-reopened"}},
	"api.issueWriteCall.canUndoAcceptanceClose": {noFixture: "its statement selects two values with no from, so it answers one row " +
		"whatever the issue"},
	"api.server.unauthorizedCloseRefusal": {noFixture: "it reads the path's issue, which the handler reads first (requireIssueV2, " +
		"readStepTargets), and answers a missing one with no refusal of its own; no statement of this server deletes an issue"},
	"PATCH /api/v2/issues/{key} api.requireIssueForAdvances": {noFixture: "the path's issue is read before the handler runs it " +
		"(requireIssueV2, readStepTargets), so the issue it reads always exists"},
	"api.scanIssueRow": {noFixture: "the issues it reads are the path's, which the handler reads first, on the pool before any " +
		"transaction opens (requireIssueV2), answering 404 ISSUE_NOT_FOUND where no row holds it, and those a status change found " +
		"under it, and no statement of this server deletes an issue, so each one it reads exists"},
	"api.readStatusChange": {noFixture: "it reads the path's issue, which the handler reads first, on the pool before it " +
		"(requireIssueV2), answering 404 ISSUE_NOT_FOUND where no row holds it, and no statement of this server deletes an issue, " +
		"so the issue it reads exists"},
}
