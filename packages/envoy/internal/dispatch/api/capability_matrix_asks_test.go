package api

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The projects of the asks family's states: matrixAsks, public, and matrixAsksPrivate, private and
// owned by brokerTestPerson.
const (
	matrixAsks        = "MXASK"
	matrixAsksPrivate = "MXASKP"
)

// The issues the asks family's fill files in matrixAsks, by their number there: the one the
// creates ask on, whose spec they quote; one closed once an ask stood on it; and the one holding
// the asks the edits, the resolves and the follows target.
const (
	matrixAskedIssue = iota + 1
	matrixAskClosedIssue
	matrixAskHolder
)

// matrixAskIssue is the key of the issue numbered number in matrixAsks.
func matrixAskIssue(number int) string {
	return matrixAsks + "-" + strconv.Itoa(number)
}

// matrixAskQuoted is a passage of matrixAskedIssue's spec, which an anchored create quotes.
const matrixAskQuoted = "A passage the matrix quotes."

// The questions of the asks the fill opens, each the one a case's lookup reads its ask by.
const (
	matrixAskReword        = "Which wording does the matrix reword?"
	matrixAskEditActor     = "Which edit names another session?"
	matrixAskAnswered      = "Which answer did the matrix give?"
	matrixAskResolveOpen   = "Which ask does the matrix resolve?"
	matrixAskResolveActor  = "Which resolve names another session?"
	matrixAskResolveBlank  = "Which resolve gives a blank reason?"
	matrixAskRepeated      = "Which resolve does its setter repeat?"
	matrixAskReasonLeftOut = "Which resolve leaves its reason out?"
	matrixAskFollow        = "Which ask does the session follow?"
	matrixAskFollowActor   = "Which follow names another session?"
	matrixAskFollowed      = "Which ask does the session unfollow?"
	matrixAskNotFollowed   = "Which ask does the session not follow?"
	matrixAskUnfollowActor = "Which unfollow names another session?"
	matrixAskOnClosed      = "Which ask stands on the closed issue?"
	matrixAskOnDeleted     = "Which ask stands on the deleted document?"
	matrixAskOnPrivate     = "Which ask stands on the private project?"
	matrixAskBlockNoPlace  = "Which ask names a block no document holds?"
)

// matrixAskNearBound opens the question of an ask whose wording stands ten units inside
// contracts.DispatchEventBodyMax, so an edit adding an option's label of more pushes it past.
const matrixAskNearBound = "Near the bound: "

// matrixAskResolvedReason is the reason brokerTestPerson resolved the setter's asks with.
const matrixAskResolvedReason = "The matrix settled this elsewhere."

// matrixAskBlockID is the block of the `:::ask` the fill writes into matrixAskHolder's spec, whose
// ask a resolve writes its state back into (blockStateAtCall).
const matrixAskBlockID = "matrix-resolved-block"

// matrixAskUnplacedBlockID is the block id the fill writes on matrixAskBlockNoPlace's ask, which it
// opened with no block, so the ask names a block and no document that holds it: a row the schema
// allows and no write of the server makes (docs.createAskBlock and docs.issueRestore.moveRows
// write both columns), which docs.blockAskDocument refuses as no block ask.
const matrixAskUnplacedBlockID = "matrix-unplaced-block"

// The project documents of matrixAsks the fill writes: one the creates ask on, and one an earlier
// build's delete marked, with an ask on it.
const (
	matrixAskedDocument      = "matrix-asked.md"
	matrixAskDeletedDocument = "matrix-deleted.md"
)

// matrixAskBy is the lookup of the ask whose question is question.
func matrixAskBy(question string) map[string]string {
	return map[string]string{"ask": "select id::text from asks where question = '" + question + "'"}
}

// matrixAskedArtifact is the lookup of the document of matrixAsks named name, as dispatch_ask's
// artifact.
func matrixAskedArtifact(name string) map[string]string {
	return map[string]string{"artifact": "select id::text from artifacts where project_key = '" + matrixAsks + "' and issue_key is null and name = '" + name + "'"}
}

// The other lookups: the approval request the fill opens on a document of matrixAskHolder, the
// ask near the bound, and matrixAskedIssue's spec as dispatch_ask's artifact.
var (
	matrixAskApproval = map[string]string{"ask": "select id::text from asks where kind = 'approval' and issue_key = '" + matrixAskIssue(matrixAskHolder) + "'"}
	matrixAskBounded  = map[string]string{"ask": "select id::text from asks where question like '" + matrixAskNearBound + "%'"}
	matrixAskedSpec   = map[string]string{"artifact": "select id::text from artifacts where issue_key = '" + matrixAskIssue(matrixAskedIssue) + "' and is_primary"}
	matrixAskOfBlock  = map[string]string{"ask": "select id::text from asks where block_id = '" + matrixAskBlockID + "'"}
)

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "asks",
	private: matrixAsksPrivate,
	public:  matrixAsks,
	fill:    fillCapabilityMatrixAsks,
	cases:   capabilityMatrixAsksCases,
})

func TestCapabilityMatrixAsks(t *testing.T) {
	t.Parallel()
	runCapabilityMatrix(t, "asks")
}

// fillCapabilityMatrixAsks files the asks family's states: its projects and issues, the asks the
// cases target, one answered, two resolved by brokerTestPerson, one brokerTestSession follows and
// one given a block id and no block document, the approval request a session opens on a document
// of matrixAskHolder, the project documents, the delete mark of one of them, the block ask written
// into matrixAskHolder's spec once its settlement indexes it, matrixAskClosedIssue closed and
// matrixAsksPrivate made private, and then each case's lookup read once, so a lookup that finds no
// row fails here.
func fillCapabilityMatrixAsks(t *testing.T, fill capabilityMatrixFill) error {
	for _, project := range []string{matrixAsks, matrixAsksPrivate} {
		requireTaken(t, "create project "+project, fill.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	}
	for number, issue := range []map[string]any{
		matrixAskedIssue:     {"title": "The issue the matrix opens asks on", "spec": "# Asked\n\n" + matrixAskQuoted + "\n"},
		matrixAskClosedIssue: {"title": "The issue the matrix closes over an ask"},
		matrixAskHolder:      {"title": "The issue whose asks the matrix edits, resolves and follows"},
	} {
		if number == 0 {
			continue
		}
		issue["project"], issue["force"] = matrixAsks, true
		if created := createdIssue(t, "file "+matrixAskIssue(number), fill.asPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixAskIssue(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixAskIssue(number))
		}
	}
	privateIssue := createdIssue(t, "file the private issue", fill.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": matrixAsksPrivate, "title": "The private issue an ask stands on", "force": true,
	}))
	open := func(path, question string) string {
		t.Helper()
		opened := fill.asPerson(t, http.MethodPost, path, map[string]any{"question": question})
		requireTaken(t, "open "+question, opened, http.StatusCreated)
		return decodeBody[model.Ask](t, opened).ID
	}
	asks := map[string]string{}
	for _, question := range []string{
		matrixAskReword, matrixAskEditActor, matrixAskAnswered, matrixAskResolveOpen, matrixAskResolveActor,
		matrixAskResolveBlank, matrixAskRepeated, matrixAskReasonLeftOut, matrixAskFollow, matrixAskFollowActor,
		matrixAskFollowed, matrixAskNotFollowed, matrixAskUnfollowActor, matrixAskBlockNoPlace,
		matrixAskNearBound + strings.Repeat("w", contracts.DispatchEventBodyMax-10-len(matrixAskNearBound)),
	} {
		asks[question] = open("/api/v1/issues/"+matrixAskIssue(matrixAskHolder)+"/asks", question)
	}
	open("/api/v1/issues/"+matrixAskIssue(matrixAskClosedIssue)+"/asks", matrixAskOnClosed)
	open("/api/v1/issues/"+privateIssue.Key+"/asks", matrixAskOnPrivate)
	requireTaken(t, "answer "+matrixAskAnswered, fill.asPerson(t, http.MethodPost, "/api/v1/asks/"+asks[matrixAskAnswered]+"/answer", map[string]any{
		"text": "The matrix answers it.", "expected_edited_at": nil,
	}), http.StatusOK)
	for _, question := range []string{matrixAskRepeated, matrixAskReasonLeftOut} {
		requireTaken(t, "resolve "+question, fill.asPerson(t, http.MethodPost, "/api/v1/asks/"+asks[question]+"/resolve", map[string]any{
			"kind": "resolved", "reason": matrixAskResolvedReason,
		}), http.StatusOK)
	}
	requireTaken(t, "follow "+matrixAskFollowed, fill.asPerson(t, http.MethodPut, "/api/v1/asks/"+asks[matrixAskFollowed]+"/followers/"+brokerTestSession, nil), http.StatusNoContent)
	if err := fill.exec("the block id of "+matrixAskBlockNoPlace, `update asks set block_id = $2 where id = $1::uuid`,
		asks[matrixAskBlockNoPlace], matrixAskUnplacedBlockID); err != nil {
		return err
	}
	approved := createIssueDocument(t, fill.handler, matrixAskIssue(matrixAskHolder), "matrix-approval.md", "# Approval\n\nA passage the person approves.\n")
	requestApproval(t, fill.handler, approved.ID)
	createProjectDocument(t, fill.handler, matrixAsks, matrixAskedDocument, "# Asked\n\nA document the matrix asks on.\n")
	deleted := createProjectDocument(t, fill.handler, matrixAsks, matrixAskDeletedDocument, "# Deleted\n\nA document an earlier build deleted.\n")
	open("/api/v1/artifacts/"+deleted.ID+"/asks", matrixAskOnDeleted)
	markDeleted(t, fill.database, deleted.ID, 1)
	var holderSpec string
	if err := fill.database.Pool.QueryRow(fill.ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, matrixAskIssue(matrixAskHolder)).Scan(&holderSpec); err != nil {
		return err
	}
	requireTaken(t, "write the block ask", fill.asPerson(t, http.MethodPost, "/api/v1/artifacts/"+holderSpec+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": ":::ask{#" + matrixAskBlockID + "}\nWhich block ask does the matrix resolve?\n\n- Yes: Settled\n- No: Open\n:::\n"}},
	}), http.StatusOK)
	testwait.Until(t, "the settlement to index the matrix's block ask", func() (int, bool) {
		var indexed int
		err := fill.database.Pool.QueryRow(fill.ctx, `select count(*) from asks where block_id = $1`, matrixAskBlockID).Scan(&indexed)
		return indexed, err == nil && indexed == 1
	})
	requireTaken(t, "close "+matrixAskIssue(matrixAskClosedIssue), fill.asPerson(t, http.MethodPatch, "/api/v1/issues/"+matrixAskIssue(matrixAskClosedIssue), map[string]any{"status": "done"}), http.StatusOK)
	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	if _, _, err := access.SetOwner(fill.ctx, tx, fill.deps.Events, matrixAsksPrivate, brokerTestPerson, by); err != nil {
		return err
	}
	if _, _, err := access.SetVisibility(fill.ctx, tx, fill.deps.Events, matrixAsksPrivate, model.ProjectPrivate, by); err != nil {
		return err
	}
	if err := tx.Commit(fill.ctx); err != nil {
		return err
	}
	for _, each := range capabilityMatrixAsksCases {
		for name, statement := range each.lookup {
			var id string
			if err := fill.database.Pool.QueryRow(fill.ctx, statement).Scan(&id); err != nil {
				return fmt.Errorf("the lookup of %s/%s's %s: %w", each.tool, each.state, name, err)
			}
		}
	}
	return nil
}

// matrixAskFollowWant is matrixIssuesWant for a follow and an unfollow, whose path's session the
// going call fills with the caller's own (@session): a class whose credential proves no session
// fills no row, a ROUTE_NOT_CHOSEN gap, as the going caller fills none either.
func matrixAskFollowWant(writer matrixWant, byClass map[string]matrixWant) func(credentialClass) matrixWant {
	want := matrixIssuesWant(writer, byClass)
	return func(class credentialClass) matrixWant {
		if class.session == "" {
			return wantGap("ROUTE_NOT_CHOSEN")
		}
		return want(class)
	}
}

// matrixAskNotAuthor is the refusal of a reword of brokerTestPerson's ask, and of a close of an
// approval request another session opened, by each class that acts as a session and holds no
// person scope (rewordRefusal, approvalCloseRefusal).
var matrixAskNotAuthor = map[string]matrixWant{
	"project-scoped": wantDenied("NOT_AUTHOR"), "shared-agent": wantDenied("NOT_AUTHOR"), "service-token": wantDenied("NOT_AUTHOR"),
}

// matrixAskPodDecision is the refusal of a person's pod's token closing an approval request
// another session opened, which is its person's own decision (approvalCloseRefusal).
var matrixAskPodDecision = wantDenied("PERSON_POD_TOKEN")

// matrixAskOtherSession is the refusal of an edit whose body names another session: the
// mismatch of each class whose credential proves one (matrixProvingSession), and the author rule
// for each class that acts as the named session with no person scope.
var matrixAskOtherSession = map[string]matrixWant{
	"person-broker": wantDenied("ACTOR_SESSION_MISMATCH"), "project-scoped": wantDenied("ACTOR_SESSION_MISMATCH"),
	"box-sign-in":  wantDenied("ACTOR_SESSION_MISMATCH"),
	"shared-agent": wantDenied("NOT_AUTHOR"), "service-token": wantDenied("NOT_AUTHOR"),
}

// matrixAskPrivate is the answer of each class to a write on matrixAsksPrivate: the owner's browser
// writes, a credential naming another project is refused by the project scope, and every other
// reads the target as one nobody holds.
var matrixAskPrivate = map[string]matrixWant{
	"browser": wantAllowed(), "project-scoped": wantDenied("PROJECT_SCOPE"),
}

// capabilityMatrixAsksCases are the asks family's cases: the ask creates, the edit, the resolve,
// the follow and the unfollow, each on the states the census's rules of their routes refuse on.
var capabilityMatrixAsksCases = []capabilityMatrixCase{
	{tool: "dispatch_ask", state: "open",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)}, policy: map[string]any{"question": "Which way does the matrix go?"},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_ask", state: "on-a-closed-issue",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskClosedIssue)}, policy: map[string]any{"question": "Does a closed issue take a question?"},
		want: matrixIssuesWant(wantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_ask", state: "anchor-of-an-empty-quote",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)},
		policy:  map[string]any{"question": "Which passage is this?", "anchor": map[string]any{"artifact": "spec", "quote": ""}},
		want:    matrixIssuesWant(wantDenied("INVALID_ANCHOR"), nil)},
	{tool: "dispatch_ask", state: "anchored",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)},
		policy:  map[string]any{"question": "Does this passage hold?", "anchor": map[string]any{"artifact": "spec", "quote": matrixAskQuoted}},
		want:    matrixIssuesWant(wantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_ask", state: "artifact-of-the-anchored-document",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)},
		policy: map[string]any{"question": "Does the spec's passage hold?", "artifact": "spec",
			"anchor": map[string]any{"artifact": "matrix-no-such-document", "quote": matrixAskQuoted}},
		want: matrixIssuesWant(wantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_ask", state: "artifact-of-no-document",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)},
		policy: map[string]any{"question": "Which document holds this passage?", "artifact": "matrix-no-such-document",
			"anchor": map[string]any{"artifact": "spec", "quote": matrixAskQuoted}},
		want: matrixIssuesWant(wantDenied("NOT_FOUND"), nil)},
	{tool: "dispatch_ask", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)}, policy: map[string]any{"question": "Who asks this?", "actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantAllowed(), matrixProvingSession)},
	{tool: "dispatch_ask", state: "on-a-project-document",
		lookup: matrixAskedArtifact(matrixAskedDocument), policy: map[string]any{"question": "Which way does the document go?"},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_ask", state: "anchor-of-another-document",
		lookup: matrixAskedArtifact(matrixAskedDocument),
		policy: map[string]any{"question": "Which passage of the other document?", "anchor": map[string]any{"artifact": "matrix-another-document", "quote": "A passage"}},
		want:   matrixIssuesWant(wantDenied("INVALID_ANCHOR"), nil)},
	{tool: "dispatch_ask", state: "on-an-issue-document",
		lookup: matrixAskedSpec, policy: map[string]any{"question": "Which way does the issue's spec go?"},
		want: matrixIssuesWant(wantDenied("ARTIFACT_LINKED"), nil)},
	{tool: "dispatch_ask", state: "on-a-deleted-document",
		lookup: matrixAskedArtifact(matrixAskDeletedDocument), policy: map[string]any{"question": "Does a deleted document take a question?"},
		want: matrixIssuesWant(wantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_ask", state: "on-a-private-project",
		targets: map[string]string{"issue": matrixAsksPrivate + "-1"}, policy: map[string]any{"question": "Which way does the private work go?"},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixAskPrivate), unseen: &matrixUnseenTarget},

	{tool: "dispatch_edit_ask", state: "reword",
		lookup: matrixAskBy(matrixAskReword), policy: map[string]any{"question": "Which wording did the matrix reword?"},
		want: matrixIssuesWant(wantAllowed(), matrixAskNotAuthor)},
	{tool: "dispatch_edit_ask", state: "actor-of-another-session",
		lookup: matrixAskBy(matrixAskEditActor), policy: map[string]any{"urgency": "high", "actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantAllowed(), matrixAskOtherSession)},
	{tool: "dispatch_edit_ask", state: "answered",
		lookup: matrixAskBy(matrixAskAnswered), policy: map[string]any{"urgency": "high"},
		want: matrixIssuesWant(wantDenied("ASK_NOT_OPEN"), nil)},
	{tool: "dispatch_edit_ask", state: "approval-request",
		lookup: matrixAskApproval, policy: map[string]any{"question": "Approve this other text?"},
		want: matrixIssuesWant(wantDenied("ASK_KIND_FIXED"), nil)},
	{tool: "dispatch_edit_ask", state: "on-a-closed-issue",
		lookup: matrixAskBy(matrixAskOnClosed), policy: map[string]any{"urgency": "high"},
		want: matrixIssuesWant(wantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_edit_ask", state: "on-a-deleted-document",
		lookup: matrixAskBy(matrixAskOnDeleted), policy: map[string]any{"urgency": "high"},
		want: matrixIssuesWant(wantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_edit_ask", state: "wording-past-the-bound",
		lookup: matrixAskBounded, policy: map[string]any{"options": []any{map[string]any{"label": strings.Repeat("o", 20)}}},
		want: matrixIssuesWant(wantDenied("CAP_EXCEEDED"), matrixAskNotAuthor)},

	{tool: "dispatch_resolve_ask", state: "open",
		lookup: matrixAskBy(matrixAskResolveOpen), policy: map[string]any{"kind": "resolved", "reason": "The matrix settled it."},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_resolve_ask", state: "block-ask",
		lookup: matrixAskOfBlock, policy: map[string]any{"kind": "resolved", "reason": "The matrix settled the block."},
		want: matrixIssuesWant(wantRuleAtCall("REQUEST_TOO_LARGE"), nil)},
	// The judge reads no block document for any block ask (blockStateAtCall)
	// and answers the block's write at call. The call settles the block's copies first, which
	// refuses such an ask (docs.blockAskDocument), so the want holds the step alone.
	{tool: "dispatch_resolve_ask", state: "block-id-with-no-block-document",
		lookup: matrixAskBy(matrixAskBlockNoPlace), policy: map[string]any{"kind": "resolved", "reason": "The matrix settled the unplaced block."},
		want: matrixIssuesWant(wantRuleAtCall("REQUEST_TOO_LARGE"), nil)},
	{tool: "dispatch_resolve_ask", state: "actor-of-another-session",
		lookup: matrixAskBy(matrixAskResolveActor), policy: map[string]any{"kind": "retracted", "reason": "Asked in error.", "actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantAllowed(), matrixProvingSession)},
	{tool: "dispatch_resolve_ask", state: "blank-reason",
		lookup: matrixAskBy(matrixAskResolveBlank), policy: map[string]any{"kind": "resolved", "reason": "   "},
		want: matrixIssuesWant(wantDenied("INVALID_RESOLUTION"), nil)},
	{tool: "dispatch_resolve_ask", state: "setter-repeat",
		lookup: matrixAskBy(matrixAskRepeated), policy: map[string]any{"kind": "resolved", "reason": matrixAskResolvedReason},
		want: matrixIssuesWant(wantDenied("ASK_RESOLVED"), map[string]matrixWant{"browser": wantAllowed()})},
	{tool: "dispatch_resolve_ask", state: "setter-reason-left-out",
		lookup: matrixAskBy(matrixAskReasonLeftOut), policy: map[string]any{"kind": "resolved"},
		withheld: map[string]any{"reason": "Another reason the matrix gives."},
		want:     matrixIssuesWant(wantDenied("ASK_RESOLVED"), map[string]matrixWant{"browser": wantRuleAtCall("ASK_RESOLVED")})},
	{tool: "dispatch_resolve_ask", state: "approval-request-of-another-session",
		lookup: matrixAskApproval, policy: map[string]any{"kind": "retracted", "reason": "Asked for in error."},
		want: matrixIssuesWant(wantAllowed(), matrixAskNotAuthor), pod: &matrixAskPodDecision},
	{tool: "dispatch_resolve_ask", state: "on-a-closed-issue",
		lookup: matrixAskBy(matrixAskOnClosed), policy: map[string]any{"kind": "resolved", "reason": "The issue closed."},
		want: matrixIssuesWant(wantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_resolve_ask", state: "on-a-deleted-document",
		lookup: matrixAskBy(matrixAskOnDeleted), policy: map[string]any{"kind": "resolved", "reason": "The document went."},
		want: matrixIssuesWant(wantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_resolve_ask", state: "on-a-private-project",
		lookup: matrixAskBy(matrixAskOnPrivate), policy: map[string]any{"kind": "resolved", "reason": "Settled in private."},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixAskPrivate)},
	{tool: "dispatch_resolve_ask", state: "missing-ask",
		targets: map[string]string{"ask": capabilityMissingID}, policy: map[string]any{"kind": "resolved", "reason": "Settled where no ask stands."},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixUnreadableTarget)},

	{tool: "dispatch_follow", state: "open",
		lookup: matrixAskBy(matrixAskFollow),
		want:   matrixAskFollowWant(wantAllowed(), nil)},
	{tool: "dispatch_follow", state: "actor-of-another-session",
		lookup: matrixAskBy(matrixAskFollowActor), policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixAskFollowWant(wantDenied("ACTOR_SESSION_MISMATCH"), nil)},
	{tool: "dispatch_follow", state: "missing-ask",
		targets: map[string]string{"ask": capabilityMissingID},
		want:    matrixAskFollowWant(wantTargetNotReadable(), matrixUnreadableTarget)},
	{tool: "dispatch_follow", state: "on-a-private-project",
		lookup: matrixAskBy(matrixAskOnPrivate),
		want:   matrixAskFollowWant(wantTargetNotReadable(), matrixAskPrivate), unseen: &matrixUnseenTarget},

	{tool: "dispatch_unfollow", state: "followed",
		lookup: matrixAskBy(matrixAskFollowed),
		want:   matrixAskFollowWant(wantAllowed(), nil)},
	{tool: "dispatch_unfollow", state: "not-followed",
		lookup: matrixAskBy(matrixAskNotFollowed),
		want:   matrixAskFollowWant(wantDenied("FOLLOWER_NOT_FOUND"), nil)},
	{tool: "dispatch_unfollow", state: "actor-of-another-session",
		lookup: matrixAskBy(matrixAskUnfollowActor), policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixAskFollowWant(wantDenied("ACTOR_SESSION_MISMATCH"), nil)},
	{tool: "dispatch_unfollow", state: "missing-ask",
		targets: map[string]string{"ask": capabilityMissingID},
		want:    matrixAskFollowWant(wantTargetNotReadable(), matrixUnreadableTarget)},
	{tool: "dispatch_unfollow", state: "on-a-private-project",
		lookup: matrixAskBy(matrixAskOnPrivate),
		want:   matrixAskFollowWant(wantTargetNotReadable(), matrixAskPrivate), unseen: &matrixUnseenTarget},
}

var _ = capabilityMatrixStates{
	"api.sessionActorOf": {cases: []string{
		"dispatch_ask/actor-of-another-session", "dispatch_edit_ask/actor-of-another-session", "dispatch_resolve_ask/actor-of-another-session",
		"dispatch_follow/actor-of-another-session", "dispatch_unfollow/actor-of-another-session",
	}},
	"api.actSessionOf": {cases: []string{"dispatch_follow/actor-of-another-session", "dispatch_unfollow/actor-of-another-session"}},
	"PATCH /api/v2/asks/{id} api.actSessionOf": {noFixture: "a reword reaches it only for a credential holding the person scope, after requireActor's " +
		"sessionActorOf has refused a body naming another session than the one the credential proved, the one session actSessionOf refuses"},
	"PUT /api/v2/asks/{id}/state api.actSessionOf":                       {noInput: "dispatch_resolve_ask sends state resolved or retracted, never answered or declined"},
	"PATCH /api/v2/asks/{id} api.actingPersonOf":                         {noInput: "the going call sends no session parameter for actingPersonOf to hold to the credential's session"},
	"PUT /api/v2/asks/{id}/state api.actingPersonOf":                     {noInput: "the going call sends no session parameter for actingPersonOf to hold to the credential's session"},
	"PUT /api/v2/asks/{id}/followers/{session_id} api.actingPersonOf":    {noInput: "the going call sends no session parameter for actingPersonOf to hold to the credential's session"},
	"DELETE /api/v2/asks/{id}/followers/{session_id} api.actingPersonOf": {noInput: "the going call sends no session parameter for actingPersonOf to hold to the credential's session"},
	"PATCH /api/v2/asks/{id} api.routeScopeRefusal": {noInput: "dispatch_edit_ask declares no asked_of, the hand-on the person scope gates, " +
		"and a reword resolves the person only for a credential that holds that scope"},
	"PUT /api/v2/asks/{id}/state api.routeScopeRefusal": {noInput: "dispatch_resolve_ask sends state resolved or retracted, never answered or declined"},
	"PUT /api/v2/asks/{id}/followers/{session_id} api.routeScopeRefusal": {noFixture: "a follow resolves the person only for a credential " +
		"that holds the person scope (askFollowerActor)"},
	"DELETE /api/v2/asks/{id}/followers/{session_id} api.routeScopeRefusal": {noFixture: "an unfollow resolves the person only for a credential " +
		"that holds the person scope (askFollowerActor)"},
	"POST /api/v2/issues/{key}/asks api.allowedLogin":   {noInput: "dispatch_ask declares no asked_of, the login allowedLogin holds to a signed-in person"},
	"POST /api/v2/artifacts/{id}/asks api.allowedLogin": {noInput: "dispatch_ask declares no asked_of, the login allowedLogin holds to a signed-in person"},
	"PATCH /api/v2/asks/{id} api.allowedLogin":          {noInput: "dispatch_edit_ask declares no asked_of, the login allowedLogin holds to a signed-in person"},
	"api.artifactDeletedError": {cases: []string{
		"dispatch_ask/on-a-deleted-document", "dispatch_edit_ask/on-a-deleted-document", "dispatch_resolve_ask/on-a-deleted-document",
	}},
	"api.refuseClosed": {cases: []string{
		"dispatch_ask/on-a-closed-issue", "dispatch_edit_ask/on-a-closed-issue", "dispatch_resolve_ask/on-a-closed-issue",
	}},
	"api.refuseNoProjectDocument":                                {cases: []string{"dispatch_ask/on-an-issue-document"}},
	"api.server.anchorDocument":                                  {cases: []string{"dispatch_ask/anchor-of-an-empty-quote"}},
	"api.server.readAnchorArtifact":                              {cases: []string{"dispatch_ask/anchor-of-another-document"}},
	"POST /api/v2/issues/{key}/asks docs.ScanArtifact":           {cases: []string{"dispatch_ask/artifact-of-no-document"}},
	"api.rewordRefusal":                                          {cases: []string{"dispatch_edit_ask/reword", "dispatch_edit_ask/answered", "dispatch_edit_ask/approval-request"}},
	"api.handOnRefusal":                                          {noInput: "dispatch_edit_ask declares no asked_of, so its binding of PATCH /api/v2/asks/{id} never hands an ask on"},
	"api.validateAskWording":                                     {cases: []string{"dispatch_edit_ask/wording-past-the-bound"}},
	"api.askStateRefusal":                                        {cases: []string{"dispatch_resolve_ask/setter-repeat", "dispatch_resolve_ask/setter-reason-left-out"}},
	"api.approvalCloseRefusal":                                   {cases: []string{"dispatch_resolve_ask/approval-request-of-another-session"}},
	"api.declineKindRefusal":                                     {noInput: "dispatch_resolve_ask sends state resolved or retracted, never declined"},
	"api.answerRefusal":                                          {noInput: "dispatch_resolve_ask sends state resolved or retracted, never answered"},
	"PUT /api/v2/asks/{id}/state api.approvalAnswerRefusal":      {noInput: "dispatch_resolve_ask sends state resolved or retracted, never answered"},
	"PUT /api/v2/asks/{id}/state api.personPodDecisionRefusal":   {noInput: "dispatch_resolve_ask sends state resolved or retracted, never answered or declined, the decisions a person's pod is refused there"},
	"PATCH /api/v2/asks/{id} api.personPodDecisionRefusal":       {noInput: "dispatch_edit_ask declares no asked_of, so its binding of PATCH /api/v2/asks/{id} never hands an ask on, the decision a person's pod is refused there"},
	"PUT /api/v2/asks/{id}/state api.approveOnlyAnswerRefusal":   {noInput: "dispatch_resolve_ask sends state resolved or retracted, never answered"},
	"PUT /api/v2/asks/{id}/state api.SpecForm.approvedSpecTexts": {noInput: "dispatch_resolve_ask sends state resolved or retracted, never the answer an approval request's review judges"},
	"PUT /api/v2/asks/{id}/state api.specFormMarkdown":           {noInput: "dispatch_resolve_ask sends state resolved or retracted, never the answer an approval request's review judges"},
	"PUT /api/v2/asks/{id}/state api.specFormResult.refusal":     {noInput: "dispatch_resolve_ask sends state resolved or retracted, never the answer an approval request's review judges"},
	"PUT /api/v2/asks/{id}/state docs.ScanArtifact":              {noInput: "dispatch_resolve_ask sends state resolved or retracted, never the answer an approval request's review judges"},
	"POST /api/v2/artifacts/{id}/asks docs.ScanArtifact": {noFixture: "the anchor's document is read by the path's id, the project " +
		"document the handler reads first (documentOwnerForHandler), which answers 404 where no row holds it and refuses an issue's document " +
		"and a conversation's file, and the one statement that deletes a document, its removal, never takes a project document, so its row exists"},
	"refs.IssueDescendants": {noFixture: "its statement aggregates with no group by (select coalesce(array_agg(key order by key), '{}') " +
		"from descendants), which answers one row whatever the issues hold, so its Scan never answers pgx.ErrNoRows"},
	"api.server.loadAskOwnerAndScope": {noFixture: "the path's ask is read first, on the pool before the follow's transaction opens " +
		"(requireAskV2), which answers one no row holds 404 ASK_NOT_FOUND, and no statement of this server deletes an ask, so the " +
		"ask it reads exists"},
	"PATCH /api/v2/asks/{id} docs.ScanAsk": {noFixture: "it reads the path's ask by its id (readAskForTransition, readTransitionAsk), " +
		"which the handler read first (requireReadAskV2), answering one no row holds 404 ASK_NOT_FOUND, and no statement of this server " +
		"deletes an ask, so its row exists"},
	"PUT /api/v2/asks/{id}/state docs.ScanAsk": {noFixture: "it reads the path's ask by its id (readAskForTransition, readTransitionAsk), " +
		"which the handler read first (requireReadAskV2), answering one no row holds 404 ASK_NOT_FOUND, and no statement of this server " +
		"deletes an ask, so its row exists"},
	"api.followerRefusal": {noInput: "dispatch_follow and dispatch_unfollow fill {session_id} with the caller's own session (@session), " +
		"which a credential acting as that session follows itself"},
	"api.unfollowRefusal": {cases: []string{"dispatch_unfollow/not-followed"}},
}
