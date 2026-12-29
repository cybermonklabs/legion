//	the check's issue (refuseUncoveredCheck). The project check of a retraction asks about the
//	retractCheckResult asks again in its transaction (refuseRetractionOfUncoveredCheck).
//
// - withinProjectScope refuses a status change of a private project's issue before the
package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

// - withinProjectScope, for a comment on the private project's issue: 403 PROJECT_SCOPE, the
func TestAPrivateProjectsObjectAnswersAsAMissingObjectToAnotherProjectsToken(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	private := rig.issue(t, privateTestProject, "A private project's issue", nil)
	const heldReference = "acme/widgets#4711"
	holder := rig.issue(t, privateTestProject, "A private project's import", map[string]any{"external": heldReference})
	rig.makePrivate(t)

	t.Run("withinProjectScope: a comment on the private project's issue", func(t *testing.T) {
		comment := func(token, issue string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.send(t, token, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A remark."})
			}
		}
		rig.refusedAsMissing(t, []string{private}, http.StatusForbidden, apicode.ProjectScope.V1Name(), private, missingIssue,
			comment(scopedToken, private), comment(scopedToken, missingIssue))
		requireTaken(t, "the comment of the token that names the private project", comment(namingToken, private)(), http.StatusCreated)
	})

	t.Run("createIssue: an issue filed into the private project", func(t *testing.T) {
		create := func(token, project, title string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.send(t, token, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": project, "title": title, "spec": "# Spec", "force": true,
				})
			}
		}
		for _, title := range []string{"Filed into another project", ""} {
			rig.refusedAsMissing(t, []string{private}, http.StatusNotFound, "NOT_FOUND", privateTestProject, missingProject,
				create(scopedToken, privateTestProject, title), create(scopedToken, missingProject, title))
		}
		created := create(namingToken, privateTestProject, "Filed into another project")()
		if issue := createdIssue(t, "the create of the token that names the private project", created); issue.Project != privateTestProject {
			t.Fatalf("the create made %s of project %s, want an issue of %s", issue.Key, issue.Project, privateTestProject)
		}
	})

	t.Run("readIssueCreate: an import of a reference that the private project holds", func(t *testing.T) {
		importInto := func(token, project string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.send(t, token, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "external": heldReference})
			}
		}
		rig.refusedAsMissing(t, []string{private, holder}, http.StatusNotFound, "NOT_FOUND", privateTestProject, missingProject,
			importInto(scopedToken, privateTestProject), importInto(scopedToken, missingProject))
		imported := importInto(namingToken, privateTestProject)()
		requireTaken(t, "the import of the token that names the private project", imported, http.StatusOK)
		if issue := decodeBody[model.Issue](t, imported); issue.Key != holder {
			t.Fatalf("the import answered %s, want %s, which holds %s", issue.Key, holder, heldReference)
		}
	})

	t.Run("createGoingRequest: a question of the private project", func(t *testing.T) {
		ask := func(token, project string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.send(t, token, http.MethodPost, "/api/v2/going-requests", map[string]any{
					"words": "What is going on there?", "project": project,
				})
			}
		}
		rig.refusedAsMissing(t, []string{private}, http.StatusNotFound, "PROJECT_NOT_FOUND", privateTestProject, missingProject,
			ask(scopedToken, privateTestProject), ask(scopedToken, missingProject))
		requireTaken(t, "the question of the token that names the private project", ask(namingToken, privateTestProject)(), http.StatusCreated)
		requireTaken(t, "a person's question of a project that does not exist", rig.asPerson(t, http.MethodPost, "/api/v2/going-requests", map[string]any{
			"words": "What is going on there?", "project": missingProject,
		}), http.StatusCreated)
	})
}

func TestAPrivateParentOrBlockedByTargetAnswersAsAMissingIssueToAnotherProjectsToken(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
	private := rig.issue(t, privateTestProject, "A private project's issue", map[string]any{"spec": "# Spec"})
	closer := func(title string) string {
		return rig.issue(t, brokerTestProject, title, map[string]any{"spec": closeDecision})
	}
	closers := map[string][3]string{}
	for _, field := range []string{"blocked_by", "parent"} {
		closers[field] = [3]string{closer("Closed with a private " + field), closer("Closed with a missing " + field), closer("Closed by the naming token with a " + field)}
	}
	parents := [3]string{
		rig.issue(t, brokerTestProject, "Put under a private parent", nil),
		rig.issue(t, brokerTestProject, "Put under a missing parent", nil),
		rig.issue(t, brokerTestProject, "Put under a parent by the naming token", nil),
	}
	rig.makePrivate(t)
	value := func(field, key string) any {
		if field == "blocked_by" {
			return []string{key}
		}
		return key
	}
	notFound := map[string]string{"blocked_by": "BLOCKED_BY_INPUT", "parent": "PARENT_INPUT"}

	for _, field := range []string{"blocked_by", "parent"} {
		t.Run("foreignDependencyTargets: a close that sets "+field, func(t *testing.T) {
			close := func(token, issue, target string, members map[string]any) func() *httptest.ResponseRecorder {
				return func() *httptest.ResponseRecorder {
					return rig.send(t, token, http.MethodPatch, "/api/v1/issues/"+issue,
						withMembers(map[string]any{"status": "done", field: value(field, target)}, members))
				}
			}
			issues := closers[field]
			for _, members := range []map[string]any{nil, {"expected_sequence": 0}} {
				rig.refusedAsMissing(t, []string{issues[0], issues[1], private}, http.StatusBadRequest, notFound[field], private, missingIssue,
					close(scopedToken, issues[0], private, members), close(scopedToken, issues[1], missingIssue, members))
			}
			closed := close(namingToken, issues[2], private, nil)()
			requireTaken(t, "the close of the token that names the private project", closed, http.StatusOK)
			if issue := decodeBody[model.Issue](t, closed); issue.Status != "done" {
				t.Fatalf("the close left %s %s, want done", issue.Key, issue.Status)
			}
		})
	}

	t.Run("the create's read of its parent: a create under the private issue", func(t *testing.T) {
		create := func(token, parent, title string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.send(t, token, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": brokerTestProject, "title": title, "parent": parent, "force": true,
				})
			}
		}
		for _, title := range []string{"Filed under another project's issue", ""} {
			rig.refusedAsMissing(t, []string{private}, http.StatusBadRequest, "PARENT_INPUT", private, missingIssue,
				create(scopedToken, private, title), create(scopedToken, missingIssue, title))
		}
		if issue := createdIssue(t, "the create of the token that names the private project", create(namingToken, private, "Filed under another project's issue")()); issue.Parent == nil || *issue.Parent != private {
			t.Fatalf("the create made %s under %v, want it under %s", issue.Key, issue.Parent, private)
		}
	})

	t.Run("validateIssueParent: a PATCH that puts an issue under the private issue", func(t *testing.T) {
		reparent := func(token, issue, parent string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.send(t, token, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"parent": parent})
			}
		}
		rig.refusedAsMissing(t, []string{parents[0], private}, http.StatusBadRequest, "PARENT_INPUT", private, missingIssue,
			reparent(scopedToken, parents[0], private), reparent(scopedToken, parents[1], missingIssue))
		moved := reparent(namingToken, parents[2], private)()
		requireTaken(t, "the PATCH of the token that names the private project", moved, http.StatusOK)
		if issue := decodeBody[model.Issue](t, moved); issue.Parent == nil || *issue.Parent != private {
			t.Fatalf("the PATCH left %s under %v, want it under %s", issue.Key, issue.Parent, private)
		}
	})

	t.Run("writeBlockedBy: a create blocked by the private issue", func(t *testing.T) {
		create := func(token, target, title string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.send(t, token, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": brokerTestProject, "title": title, "blocked_by": []string{target}, "force": true,
				})
			}
		}
		for _, title := range []string{"Waits on another project's issue", ""} {
			rig.refusedAsMissing(t, []string{private}, http.StatusBadRequest, "BLOCKED_BY_INPUT", private, missingIssue,
				create(scopedToken, private, title), create(scopedToken, missingIssue, title))
		}
		if issue := createdIssue(t, "the create of the token that names the private project", create(namingToken, private, "Waits on another project's issue")()); !slices.Equal(issue.BlockedBy, []string{private}) {
			t.Fatalf("the create made %s blocked by %v, want %s", issue.Key, issue.BlockedBy, private)
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestTheReadsUnderTheLocksAnswerAPrivateKeyAsAMissingKey(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	private := rig.issue(t, privateTestProject, "A private project's issue", nil)
	own := rig.issue(t, brokerTestProject, "An issue of the caller's own project", nil)
	rig.makePrivate(t)
	ctx := context.Background()
	for _, site := range []struct {
		name, code string
		read       func(tx pgx.Tx, caller, key string) error
	}{
		{"readCreateParent", "PARENT_INPUT", func(tx pgx.Tx, caller, key string) error {
			_, _, err := readCreateParent(ctx, tx, caller, key)
			return err
		}},
		{"validateIssueParent", "PARENT_INPUT", func(tx pgx.Tx, caller, key string) error {
			return validateIssueParent(ctx, tx, own, caller, key)
		}},
		{"writeBlockedBy", "BLOCKED_BY_INPUT", func(tx pgx.Tx, caller, key string) error {
			return writeBlockedBy(ctx, tx, own, brokerTestProject, caller, issueWaitsInput{
				targets: []string{key}, provided: true, field: blockedByMember,
			})
		}},
	} {
		t.Run(site.name, func(t *testing.T) {
			answer := func(caller, key string) error {
				t.Helper()
				tx, err := rig.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the transaction of %s: %v", site.name, err)
				}
				defer tx.Rollback(ctx)
				return site.read(tx, caller, key)
			}
			var refused, missing *apiError
			if err := answer(brokerTestProject, private); !errors.As(err, &refused) {
				t.Fatalf("%s of the private key %s answered %v, want the error of a key that no issue holds", site.name, private, err)
			}
			if err := answer(brokerTestProject, missingIssue); !errors.As(err, &missing) {
				t.Fatalf("%s of the missing key %s answered %v, want its 400 %s", site.name, missingIssue, err, site.code)
			}
			want := strings.ReplaceAll(missing.message, missingIssue, private)
			if refused.code.Status() != http.StatusBadRequest || refused.code.V1Name() != site.code ||
				refused.code != missing.code || refused.message != want {
				t.Errorf("%s answers %d %s %q for the private key and %d %s %q for a missing key, want one 400 %s",
					site.name, refused.code.Status(), refused.code.V1Name(), refused.message, missing.code.Status(), missing.code.V1Name(), missing.message, site.code)
			}
			if err := answer(privateTestProject, private); err != nil {
				t.Errorf("%s for a caller that names %s answered %v, want the key taken", site.name, privateTestProject, err)
			}
		})
	}
}

// TestTheResultRoutesSecondChecksAnswerAPrivateCheckAsAMissingOne: refuseUncoveredCheck and
// refuseRetractionOfUncoveredCheck, the checks of a check's issue's project that readResultRequest
// that no result holds. Through HTTP, resolveCheck and withinProjectScope refuse such a check
// If this test fails because it is brittle, delete it.
func TestTheResultRoutesSecondChecksAnswerAPrivateCheckAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, privateTestProject, "A private project's approved issue", map[string]any{"spec": "# Spec"})
	uploadDocument(t, rig.handler, "/api/v1/issues/"+parent, "verification.md", twoChecks)
	own := rig.issue(t, brokerTestProject, "Records on a private project's check", map[string]any{"parent": parent})
	rig.makePrivate(t)
	ctx := context.Background()
	for _, site := range []struct {
		name, code string
		status     int
		check      func(tx pgx.Tx, caller string) error
		missing    func(t *testing.T) (int, string)
	}{
		{
			name: "refuseUncoveredCheck", code: "UNKNOWN_CHECK", status: http.StatusBadRequest,
			check: func(tx pgx.Tx, caller string) error {
				return refuseUncoveredCheck(ctx, tx, caller, parent, "k1")
			},
			missing: func(t *testing.T) (int, string) {
				absent := rig.send(t, scopedToken, http.MethodPost, "/api/v1/issues/"+own+"/results", resultBody("k9", "pass", newHeadCommit, nil))
				return absent.Code, strings.ReplaceAll(absent.Body.String(), "k9", "k1")
			},
		},
		{
			name: "refuseRetractionOfUncoveredCheck", code: apicode.ProjectScope.V1Name(), status: http.StatusForbidden,
			check: func(tx pgx.Tx, caller string) error {
				return refuseRetractionOfUncoveredCheck(ctx, tx, caller, parent)
			},
			missing: func(t *testing.T) (int, string) {
				absent := rig.send(t, scopedToken, http.MethodPost, "/api/v1/results/"+missingResult+"/retract",
					map[string]any{"reason": "The run was against the wrong commit."})
				return absent.Code, absent.Body.String()
			},
		},
	} {
		t.Run(site.name, func(t *testing.T) {
			answer := func(caller string) error {
				t.Helper()
				tx, err := rig.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the transaction of %s: %v", site.name, err)
				}
				defer tx.Rollback(ctx)
				return site.check(tx, caller)
			}
			err := answer(brokerTestProject)
			if err == nil {
				t.Fatalf("%s took the private project's check k1, want the answer of a target that does not exist", site.name)
			}
			refused := httptest.NewRecorder()
			rig.served.writeHandlerError(refused, httptest.NewRequest(http.MethodGet, "/api/v1/issues", nil), err)
			if code, _ := refusalOf(t, refused); refused.Code != site.status || code != site.code {
				t.Fatalf("%s of the private project's check k1: status=%d body=%s, want %d %s",
					site.name, refused.Code, refused.Body.String(), site.status, site.code)
			}
			if status, body := site.missing(t); refused.Code != status || refused.Body.String() != body {
				t.Errorf("%s answers %d %s for the private project's check, and its route answers %d %s for a target that does not exist, want one answer",
					site.name, refused.Code, refused.Body.String(), status, body)
			}
			if err := answer(privateTestProject); err != nil {
				t.Errorf("%s for a caller that names %s answered %v, want the check taken", site.name, privateTestProject, err)
			}
		})
	}
}

// withinProjectScope and reaches the results route's own check of the check's issue.
// project: both ask a token's list about the check's issue (refuseUncoveredCheck,
// If this test fails because it is brittle, delete it.
func TestAResultOnAPrivateProjectsCheckAnswersAsAMissingCheckToAnotherProjectsToken(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, privateTestProject, "A private project's approved issue", map[string]any{"spec": "# Spec"})
	uploadDocument(t, rig.handler, "/api/v1/issues/"+parent, "verification.md", twoChecks)
	own := rig.issue(t, brokerTestProject, "Records on a private project's check", map[string]any{"parent": parent})
	recorded := rig.send(t, scopedToken, http.MethodPost, "/api/v1/issues/"+own+"/results", resultBody("k1", "pass", newHeadCommit, nil))
	requireTaken(t, "the result recorded before the project is private", recorded, http.StatusCreated)
	result := decodeBody[recordedResult](t, recorded).Result.ID
	ambiguous := rig.issue(t, brokerTestProject, "Holds a check of the private parent's id", map[string]any{"parent": parent})
	uploadDocument(t, rig.handler, "/api/v1/issues/"+ambiguous, "verification.md", twoChecks)
	uploadDocument(t, rig.handler, "/api/v1/issues/"+parent, "verification.md",
		strings.Replace(twoChecks, "The server records a result against a check.", "The server records a result only for the current words.", 1))
	rig.makePrivate(t)

	for _, route := range []struct{ name, path string }{
		{"readResultRequest: a result", "/api/v1/issues/" + own + "/results"},
		{"readResultRequest: a result's dry run", "/api/v1/issues/" + own + "/results/dry-run"},
	} {
		t.Run(route.name+" on the private project's check", func(t *testing.T) {
			record := func(token, check string) func() *httptest.ResponseRecorder {
				return func() *httptest.ResponseRecorder {
					return rig.send(t, token, http.MethodPost, route.path, resultBody(check, "pass", newHeadCommit, nil))
				}
			}
			rig.refusedAsMissing(t, []string{own, parent}, http.StatusBadRequest, "UNKNOWN_CHECK", "k1", "k9",
				record(scopedToken, "k1"), record(scopedToken, "k9"))
			for _, pin := range []string{"@v1", "@v2"} {
				privateRef := "dispatch://" + parent + "/artifact/verification-md#b-k1" + pin
				missingRef := "dispatch://" + own + "/artifact/verification-md#b-k9" + pin
				rig.refusedAsMissing(t, []string{own, parent}, http.StatusBadRequest, "UNKNOWN_CHECK", privateRef, missingRef,
					record(scopedToken, privateRef), record(scopedToken, missingRef))
			}
			want := http.StatusCreated
			if strings.HasSuffix(route.path, "/dry-run") {
				want = http.StatusOK
			}
			requireTaken(t, "the same write of the token that names the private project", record(namingToken, "k1")(), want)
		})
	}

	t.Run("resolveCheck: a check id that the private parent's Verification document holds too", func(t *testing.T) {
		record := func(token, path string) *httptest.ResponseRecorder {
			return rig.send(t, token, http.MethodPost, "/api/v1/issues/"+ambiguous+path, resultBody("k1", "pass", newHeadCommit, nil))
		}
		for _, route := range []struct {
			path string
			want int
		}{{"/results/dry-run", http.StatusOK}, {"/results", http.StatusCreated}} {
			taken := record(scopedToken, route.path)
			requireTaken(t, "the scoped token's write to "+route.path, taken, route.want)
			if strings.Contains(taken.Body.String(), parent) {
				t.Errorf("the scoped token's write to %s names the private issue %s: %s", route.path, parent, taken.Body.String())
			}
			if route.path == "/results" {
				if check := decodeBody[recordedResult](t, taken).Result.CheckIssueKey; check != ambiguous {
					t.Errorf("the scoped token's result is on the check of %s, want the check of %s", check, ambiguous)
				}
			}
		}
		for _, path := range []string{"/results/dry-run", "/results"} {
			refused := record(namingToken, path)
			if code, message := refusalOf(t, refused); refused.Code != http.StatusConflict || code != "CHECK_AMBIGUOUS" ||
				!strings.Contains(message, parent) || !strings.Contains(message, ambiguous) {
				t.Errorf("the write to %s of the token that names the private project: status=%d body=%s, want 409 CHECK_AMBIGUOUS naming %s and %s",
					path, refused.Code, refused.Body.String(), parent, ambiguous)
			}
		}
	})

	t.Run("retractCheckResult: a retraction of a result on the private project's check", func(t *testing.T) {
		retract := func(token, id, reason string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.send(t, token, http.MethodPost, "/api/v1/results/"+id+"/retract", map[string]any{"reason": reason})
			}
		}
		for _, reason := range []string{"The run was against the wrong commit.", " "} {
			rig.refusedAsMissing(t, []string{own, parent}, http.StatusForbidden, apicode.ProjectScope.V1Name(), result, missingResult,
				retract(scopedToken, result, reason), retract(scopedToken, missingResult, reason))
		}
		keyed := func(id, key, reason string) *httptest.ResponseRecorder {
			request := rig.caller.presenting(t, http.MethodPost, "/api/v1/results/"+id+"/retract", scopedToken, map[string]any{"reason": reason})
			request.Header.Set("Idempotency-Key", key)
			return rig.serve(request)
		}
		for _, key := range []string{uuid.NewString(), "not a key"} {
			for _, reason := range []string{"The run was against the wrong commit.", "Another reason under the same key."} {
				before := rig.written(t, own, parent)
				private, missing := keyed(result, key, reason), keyed(missingResult, key, reason)
				if after := rig.written(t, own, parent); after != before {
					t.Errorf("the keyed retractions under %q changed %s to %s, want nothing written", key, before, after)
				}
				want := strings.ReplaceAll(missing.Body.String(), missingResult, result)
				if private.Code != http.StatusForbidden || private.Code != missing.Code || private.Body.String() != want ||
					private.Header().Get("Idempotency-Key") != missing.Header().Get("Idempotency-Key") {
					t.Errorf("under the key %q the private check's retraction answers %d %s (key %q), and a missing result's %d %s (key %q), want one 403",
						key, private.Code, private.Body.String(), private.Header().Get("Idempotency-Key"),
						missing.Code, missing.Body.String(), missing.Header().Get("Idempotency-Key"))
				}
			}
		}
		requireTaken(t, "the retraction of the token that names the private project", retract(namingToken, result, "The run was against the wrong commit.")(), http.StatusCreated)
	})

	t.Run("the unlisted person's token naming the private project records on k1, and its retraction answers as a missing result", func(t *testing.T) {
		seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
		unlisted := rig.namingTokenOf(unlistedPerson)
		recorded := rig.send(t, unlisted, http.MethodPost, "/api/v1/issues/"+own+"/results", resultBody("k1", "pass", newHeadCommit, nil))
		requireTaken(t, "the unlisted person's token's result on k1", recorded, http.StatusCreated)
		result := decodeBody[recordedResult](t, recorded).Result
		if result.CheckIssueKey != parent {
			t.Fatalf("the unlisted person's token's result is on the check of %s, want the check of %s", result.CheckIssueKey, parent)
		}
		retract := func(id string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.send(t, unlisted, http.MethodPost, "/api/v1/results/"+id+"/retract", map[string]any{"reason": "The run was against the wrong commit."})
			}
		}
		rig.refusedAsMissing(t, []string{own, parent}, http.StatusForbidden, apicode.ProjectScope.V1Name(), result.ID, missingResult,
			retract(result.ID), retract(missingResult))
	})
}

func TestAStatusChangeLeavesOutAPrivateProjectsIssue(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	type family struct{ own, private, privateTitle string }
	below := func(title string) family {
		own := rig.issue(t, brokerTestProject, title+", the parent", nil)
		privateTitle := title + ", the private child"
		return family{own: own, private: rig.issue(t, privateTestProject, privateTitle, map[string]any{"parent": own}), privateTitle: privateTitle}
	}
	cases := []struct {
		name                string
		body                map[string]any
		scoped, named       family
		dryRun              int
		own, private, moved [2]string
	}{
		{
			name: "include_children into work over a private child", body: map[string]any{"status": "todo", "include_children": true},
			scoped: below("Picked up over a private child"), named: below("Picked up by the naming token"),
			dryRun: http.StatusOK,
		},
		{
			name: "unlink_children over a private child", body: map[string]any{"status": "backlog", "unlink_children": true},
			scoped: below("Put back over a private child"), named: below("Put back by the naming token"),
			dryRun: http.StatusOK,
		},
	}
	rig.makePrivate(t)
	cases[0].own, cases[0].private, cases[0].moved = [2]string{"todo", ""}, [2]string{model.IssueStatusTriage, cases[0].scoped.own}, [2]string{"todo", cases[0].named.own}
	cases[1].own, cases[1].private, cases[1].moved = [2]string{"backlog", ""}, [2]string{model.IssueStatusTriage, cases[1].scoped.own}, [2]string{model.IssueStatusTriage, ""}
	checker := ruleRig{database: rig.database}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			scoped := test.scoped
			path := "/api/v1/issues/" + scoped.own + "/status-change"
			leftOut := func(t *testing.T, what string, response *httptest.ResponseRecorder) {
				t.Helper()
				answer := decodeBody[struct {
					Issue struct {
						Parent *string `json:"parent"`
					} `json:"issue"`
					Changed []struct {
						Key    string  `json:"key"`
						Parent *string `json:"parent"`
					} `json:"changed"`
					Issues []struct {
						Key string `json:"key"`
					} `json:"issues"`
					Error string `json:"error"`
				}](t, response)
				body := response.Body.String()
				for _, entry := range answer.Changed {
					if entry.Key == scoped.private {
						t.Errorf("%s names %s in changed: %s", what, scoped.private, body)
					}
				}
				for _, issue := range answer.Issues {
					if issue.Key == scoped.private {
						t.Errorf("%s names %s in issues: %s", what, scoped.private, body)
					}
				}
				if strings.Contains(body, scoped.privateTitle) || strings.Contains(answer.Error, scoped.private) {
					t.Errorf("%s names %s or its title: %s", what, scoped.private, body)
				}
				if test.own[1] != scoped.private && strings.Contains(body, scoped.private) {
					t.Errorf("%s names %s: %s", what, scoped.private, body)
				}
			}
			before := rig.written(t, scoped.own, scoped.private)
			planned := rig.send(t, scopedToken, http.MethodPost, path, withMembers(test.body, map[string]any{"dry_run": true}))
			if planned.Code != test.dryRun {
				t.Fatalf("the dry run: status=%d body=%s, want %d", planned.Code, planned.Body.String(), test.dryRun)
			}
			leftOut(t, "the dry run", planned)
			if after := rig.written(t, scoped.own, scoped.private); after != before {
				t.Fatalf("the dry run changed %s to %s, want nothing written", before, after)
			}

			privateBefore := rig.written(t, scoped.private)
			moved := rig.send(t, scopedToken, http.MethodPost, path, test.body)
			requireTaken(t, "the status change", moved, http.StatusOK)
			leftOut(t, "the status change", moved)
			checker.requireIssue(t, scoped.own, test.own[0], test.own[1])
			checker.requireIssue(t, scoped.private, test.private[0], test.private[1])
			if test.own[1] != scoped.private {
				if after := rig.written(t, scoped.private); privateRow(after) != privateRow(privateBefore) {
					t.Errorf("the status change changed %s to %s, want the private issue as it was", privateBefore, after)
				}
			}

			named := test.named
			requireTaken(t, "the status change of the token that names the private project",
				rig.send(t, namingToken, http.MethodPost, "/api/v1/issues/"+named.own+"/status-change", test.body), http.StatusOK)
			checker.requireIssue(t, named.private, test.moved[0], test.moved[1])
		})
	}
}

func privateRow(written string) string {
	parts := strings.Split(written, "; ")
	kept := []string{parts[0]}
	for _, part := range parts[1:] {
		if strings.HasPrefix(part, "events ") || strings.HasPrefix(part, "comments ") || strings.HasPrefix(part, "asks ") {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, "; ")
}

func TestAParentStatusConflictLeavesOutAPrivateProjectsIssue(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{parentStatusRuleProjects: []string{brokerTestProject, privateTestProject}})
	type family struct{ parent, child, title string }
	newFamily := func(title string) family {
		parent := rig.issue(t, brokerTestProject, title+", the parent", nil)
		childTitle := title + ", the private child"
		child := rig.issue(t, privateTestProject, childTitle, map[string]any{"parent": parent})
		return family{parent: parent, child: child, title: childTitle}
	}
	closeWithChildren := newFamily("Closed with its children")
	closed := newFamily("Closed alone")
	patched := newFamily("Closed by a PATCH")
	rig.makePrivate(t)

	type conflict struct {
		Code   string `json:"code"`
		Error  string `json:"error"`
		Issues []struct {
			Key string `json:"key"`
		} `json:"issues"`
	}
	refused := func(t *testing.T, what string, f family, status int, code string, want []string, send func() *httptest.ResponseRecorder) {
		t.Helper()
		before := rig.written(t, f.parent, f.child)
		response := send()
		if after := rig.written(t, f.parent, f.child); after != before {
			t.Errorf("%s changed %s to %s, want nothing written", what, before, after)
		}
		answer := decodeBody[conflict](t, response)
		if response.Code != status || answer.Code != code {
			t.Fatalf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), status, code)
		}
		listed := []string{}
		for _, issue := range answer.Issues {
			listed = append(listed, issue.Key)
		}
		if code == "PARENT_STATUS_CONFLICT" && !slices.Equal(listed, want) {
			t.Errorf("%s lists %v, want %v: %s", what, listed, want, response.Body.String())
		}
		if len(want) == 0 && (strings.Contains(response.Body.String(), f.child) || strings.Contains(response.Body.String(), f.title)) {
			t.Errorf("%s names the private child %s: %s", what, f.child, response.Body.String())
		}
	}
	statusChange := func(token string, f family, body map[string]any) func() *httptest.ResponseRecorder {
		return func() *httptest.ResponseRecorder {
			return rig.send(t, token, http.MethodPost, "/api/v1/issues/"+f.parent+"/status-change", body)
		}
	}
	dryRun := func(body map[string]any) map[string]any { return withMembers(body, map[string]any{"dry_run": true}) }

	t.Run("a status change to done with include_children", func(t *testing.T) {
		body := map[string]any{"status": "done", "include_children": true}
		refused(t, "the call", closeWithChildren, http.StatusConflict, "PARENT_STATUS_CONFLICT", []string{}, statusChange(scopedToken, closeWithChildren, body))
		refused(t, "the dry run", closeWithChildren, http.StatusConflict, "PARENT_STATUS_CONFLICT", []string{}, statusChange(scopedToken, closeWithChildren, dryRun(body)))
		requireTaken(t, "the call of the token that names the private project", statusChange(namingToken, closeWithChildren, body)(), http.StatusOK)
		ruleRig{database: rig.database}.requireIssue(t, closeWithChildren.child, "done", closeWithChildren.parent)
	})

	t.Run("a status change to done", func(t *testing.T) {
		body := map[string]any{"status": "done"}
		refused(t, "the call", closed, http.StatusConflict, "PARENT_STATUS_CONFLICT", []string{}, statusChange(scopedToken, closed, body))
		refused(t, "the dry run", closed, http.StatusConflict, "PARENT_STATUS_CONFLICT", []string{}, statusChange(scopedToken, closed, dryRun(body)))
		refused(t, "the call of the token that names the private project", closed, http.StatusConflict, "PARENT_STATUS_CONFLICT",
			[]string{closed.child}, statusChange(namingToken, closed, body))
		refused(t, "the dry run of the token that names the private project", closed, http.StatusConflict, "PARENT_STATUS_CONFLICT",
			[]string{closed.child}, statusChange(namingToken, closed, dryRun(body)))
	})

	t.Run("a PATCH of the status to done", func(t *testing.T) {
		patch := func(token string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.send(t, token, http.MethodPatch, "/api/v1/issues/"+patched.parent, map[string]any{"status": "done"})
			}
		}
		refused(t, "the PATCH", patched, http.StatusConflict, "PARENT_STATUS_CONFLICT", []string{}, patch(scopedToken))
		refused(t, "the PATCH of the token that names the private project", patched, http.StatusConflict, "PARENT_STATUS_CONFLICT",
			[]string{patched.child}, patch(namingToken))
	})
}

func TestAnAcceptanceWriteLeavesOutAPrivateProjectsOpenChild(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
	parent := rig.issue(t, brokerTestProject, "Accepted over a private child", nil)
	childTitle := "The open private child of an accepted issue"
	child := rig.issue(t, privateTestProject, childTitle, map[string]any{"parent": parent})
	rig.makePrivate(t)
	body := map[string]any{"status": "done", "refuse_open_foreign_children": true}
	listed := []string{child + " " + privateTestProject + " " + model.IssueStatusTriage}
	for _, write := range []struct {
		name string
		send func(t *testing.T) *httptest.ResponseRecorder
		want []string
	}{
		{"the token that names another project", func(t *testing.T) *httptest.ResponseRecorder {
			return rig.send(t, scopedToken, http.MethodPatch, "/api/v1/issues/"+parent, body)
		}, []string{}},
		{"the token that names the private project", func(t *testing.T) *httptest.ResponseRecorder {
			return rig.send(t, namingToken, http.MethodPatch, "/api/v1/issues/"+parent, body)
		}, listed},
		{"a person", func(t *testing.T) *httptest.ResponseRecorder {
			return rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+parent, body)
		}, listed},
	} {
		t.Run(write.name, func(t *testing.T) {
			before := rig.written(t, parent, child)
			response := write.send(t)
			if after := rig.written(t, parent, child); after != before {
				t.Errorf("the refused write changed %s to %s, want nothing written", before, after)
			}
			if response.Code != http.StatusConflict {
				t.Fatalf("status=%d body=%s, want 409 FOREIGN_CHILD_OPEN", response.Code, response.Body.String())
			}
			refusal := decodeBody[foreignChildOpenAnswer](t, response)
			got := []string{}
			for _, issue := range refusal.Issues {
				got = append(got, issue.Key+" "+issue.Project+" "+issue.Status)
			}
			if refusal.Code != "FOREIGN_CHILD_OPEN" || !slices.Equal(got, write.want) {
				t.Errorf("the refusal lists %v, want FOREIGN_CHILD_OPEN listing %v: %s", got, write.want, response.Body.String())
			}
			names := strings.Contains(response.Body.String(), child) || strings.Contains(response.Body.String(), childTitle)
			if len(write.want) == 0 && names {
				t.Errorf("the refusal names the private child %s: %s", child, response.Body.String())
			}
			if len(write.want) > 0 && !strings.Contains(refusal.Error, child) {
				t.Errorf("the refusal's message %q does not name the child %s", refusal.Error, child)
			}
		})
	}
}

func committedIssueWriteSelections(ctx context.Context, q queryer, ids []int64) ([]model.WriteEventDestinations, error) {
	rows, err := q.Query(ctx, `
		select e.id, e.issue_key, i.project_key, e.type, e.payload
		from events e join issues i on i.key = e.issue_key
		where e.id = any($1) order by e.id`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.WriteEventDestinations, error) {
		var event model.Event
		var payload map[string]any
		err := row.Scan(&event.ID, &event.IssueKey, &event.Project, &event.Type, &payload)
		event.Payload = payload
		return model.WriteEventDestinations{Event: event}, err
	})
}

func writeAudienceSession(id string) model.WriteRecipient {
	return model.WriteRecipient{Kind: "session", ID: id, State: "routed"}
}

func audienceNamesRecipient(answer *model.WriteRecipients, kind, id string) bool {
	return slices.ContainsFunc(answer.Items, func(item model.WriteRecipient) bool {
		return item.Kind == kind && item.ID == id
	})
}

func TestWriteAudienceHidesChildFactsOutsideTheWritersProjects(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{
		settle: time.Hour, parentStatusRuleProjects: []string{brokerTestProject, privateTestProject},
	})
	const architect = "ses_parent_architect"
	const ordinaryRecipient = "ses_parent_ordinary_route"
	const privateObserver = "ses_private_child_observer"
	const childArchitect = "ses_private_child_architect"
	const restrictedPerson = "bob@example.com"
	seedExec(t, rig.database, "add a person who can write public issues",
		`insert into people (email, member_kind) values ($1, 'full')`, restrictedPerson)
	for _, row := range []struct {
		name                                         string
		privateParent, seesBoth, architectLacksScope bool
		resolver                                     string
	}{
		{name: "restricted writer, private parent", privateParent: true},
		{name: "authorized writer, private parent", privateParent: true, seesBoth: true},
		{name: "restricted writer, private child"},
		{name: "authorized writer, private child", seesBoth: true},
		{name: "authorized writer, parent architect cannot read child", seesBoth: true, architectLacksScope: true},
		{name: "restricted writer, resolver unavailable", resolver: "unavailable"},
		{name: "restricted writer, partial resolution", resolver: "partial"},
		{name: "authorized writer, partial resolution", seesBoth: true, resolver: "partial"},
	} {
		t.Run(row.name, func(t *testing.T) {
			parentProject, childProject := brokerTestProject, privateTestProject
			if row.privateParent {
				parentProject, childProject = childProject, parentProject
			}
			parent := rig.issue(t, parentProject, row.name+" parent", nil)
			child := rig.issue(t, childProject, row.name+" child", map[string]any{"parent": parent})
			written := child
			if !row.privateParent {
				written = rig.issue(t, brokerTestProject, row.name+" public grandchild", map[string]any{"parent": child})
				seedExec(t, rig.database, "close the child and grandchild before reopening the grandchild",
					`update issues set status = 'done', closed_at = now() where key = any($1)`, []string{child, written})
			}
			rig.makePrivate(t)
			rig.served.deps.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
				if row.resolver == "unavailable" {
					return nil, errors.New("recipient resolution unavailable")
				}
				selected, err := committedIssueWriteSelections(ctx, rig.database.Pool, ids)
				if err != nil {
					return nil, err
				}
				for i := range selected {
					selection := &selected[i]
					switch {
					case selection.Event.Type == "child.status" && *selection.Event.IssueKey == parent:
						selection.Items = []model.WriteRecipient{writeAudienceSession(ordinaryRecipient)}
						selection.AwaitingArchitect = row.architectLacksScope
						if !selection.AwaitingArchitect {
							selection.Items = append(selection.Items, writeAudienceSession(architect))
						}
					case !row.privateParent && *selection.Event.IssueKey == child:
						selection.Items = []model.WriteRecipient{writeAudienceSession(privateObserver), writeAudienceSession(childArchitect)}
					}
				}
				if row.resolver == "partial" {
					err = errors.New("recipient resolution incomplete")
				}
				return selected, err
			}
			from := lastEventID(t, rig.database)
			path := "/api/v1/issues/" + written
			payload := map[string]any{"status": "in_progress"}
			var response *httptest.ResponseRecorder
			if row.seesBoth {
				response = rig.asPerson(t, http.MethodPatch, path, payload)
			} else {
				response = rig.serve(withPerson(brokerRequest(t, http.MethodPatch, path, payload, "", ""), restrictedPerson))
			}
			requireTaken(t, "move the public issue into work", response, http.StatusOK)

			var visibleID, childFactID int64
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select id from events where id > $1 and issue_key = $2 and type = 'issue.updated'
			`, from, written).Scan(&visibleID); err != nil {
				t.Fatalf("committed public status event: %v", err)
			}
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select id from events where id > $1 and issue_key = $2 and type = 'child.status'
				and payload->>'child_key' = $3
			`, from, parent, child).Scan(&childFactID); err != nil {
				t.Fatalf("committed child fact for %s about %s: %v", parent, child, err)
			}
			answer := decodeBody[writeRecipientFields](t, response).Recipients
			if answer == nil {
				t.Fatalf("write returned no audience: %s", response.Body.String())
			}
			if !slices.Contains(answer.EventIDs, visibleID) {
				t.Errorf("write answer misses visible status event %d: %+v", visibleID, answer)
			}
			if got := slices.Contains(answer.EventIDs, childFactID); got != row.seesBoth {
				t.Errorf("write answer names child fact %d = %v, want %v: %+v", childFactID, got, row.seesBoth, answer)
			}
			wantArchitect := row.seesBoth && !row.architectLacksScope
			for _, recipient := range []struct {
				session string
				want    bool
			}{{architect, wantArchitect}, {ordinaryRecipient, row.seesBoth}} {
				if got := audienceNamesRecipient(answer, "session", recipient.session); got != recipient.want {
					t.Errorf("write answer names %s = %v, want %v: %+v", recipient.session, got, recipient.want, answer)
				}
			}
			if !row.privateParent {
				for _, kind := range []string{"issue.updated", "comment.created"} {
					var privateIDs []int64
					if err := rig.database.Pool.QueryRow(t.Context(), `
						select array_agg(id order by id) from events
						where id > $1 and issue_key = $2 and type = $3
					`, from, child, kind).Scan(&privateIDs); err != nil || len(privateIDs) == 0 {
						t.Fatalf("no committed %s events on the private child %s: %v", kind, child, err)
					}
					for _, id := range privateIDs {
						if got := slices.Contains(answer.EventIDs, id); got != row.seesBoth {
							t.Errorf("write answer names private child %s event %d = %v, want %v: %+v", kind, id, got, row.seesBoth, answer)
						}
					}
				}
				for _, session := range []string{privateObserver, childArchitect} {
					if got := audienceNamesRecipient(answer, "session", session); got != row.seesBoth {
						t.Errorf("write answer names the private child's recipient %s = %v, want %v: %+v", session, got, row.seesBoth, answer)
					}
				}
			}
			if want := row.seesBoth && row.resolver == "" && !row.architectLacksScope; answer.Known != want {
				t.Errorf("write answer complete = %v, want %v: %+v", answer.Known, want, answer)
			}
		})
	}
}

func TestWriteAudienceIsUnknownWhileAChildFactWaitsForItsArchitect(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
	root := rig.issue(t, brokerTestProject, "Legion workflow root", map[string]any{"labels": []string{"legion"}})
	parent := rig.issue(t, brokerTestProject, "Parent awaiting an architect", map[string]any{"parent": root})
	child := rig.issue(t, brokerTestProject, "Child that changes status", map[string]any{"parent": parent})
	const architect = "ses_waiting_parents_next_architect"
	for _, row := range []struct {
		status string
		holder bool
	}{{status: "in_progress"}, {status: "testing", holder: true}} {
		rig.served.deps.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
			selected, err := committedIssueWriteSelections(ctx, rig.database.Pool, ids)
			for i := range selected {
				selection := &selected[i]
				if selection.Event.Type == "child.status" && *selection.Event.IssueKey == parent {
					selection.AwaitingArchitect = !row.holder
					if row.holder {
						selection.Items = []model.WriteRecipient{writeAudienceSession(architect)}
					}
				}
			}
			return selected, err
		}
		from := lastEventID(t, rig.database)
		response := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": row.status})
		requireTaken(t, "change the child's status", response, http.StatusOK)
		var fact int64
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select id from events where id > $1 and issue_key = $2 and type = 'child.status'
			and payload->>'child_key' = $3
		`, from, parent, child).Scan(&fact); err != nil {
			t.Fatalf("committed child status fact: %v", err)
		}
		answer := decodeBody[writeRecipientFields](t, response).Recipients
		if answer == nil || !slices.Contains(answer.EventIDs, fact) {
			t.Fatalf("no write audience for the committed child fact %d: %s", fact, response.Body.String())
		}
		if answer.Known != row.holder {
			t.Errorf("write audience complete with architect present=%v: got %v for event %d", row.holder, answer.Known, fact)
		}
		if got := audienceNamesRecipient(answer, "session", architect); got != row.holder {
			t.Errorf("write answer names the receiving architect = %v, want %v: %+v", got, row.holder, answer)
		}
	}
}

func TestAnOrdinaryIssueCommentHasACompleteAudienceWithoutAnArchitect(t *testing.T) {
	t.Parallel()
	const recipient = "ses_ordinary_issue_subscriber"
	listenerURL, listener := newFakeListener(t, nil, nil)
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour, envoyURL: listenerURL})
	issue := rig.issue(t, brokerTestProject, "A discussion not handed to Legion", nil)
	listener.mu.Lock()
	listener.interests[recipient] = []string{"notifications.dispatch.issue." + issue + ".comment.>"}
	listener.mu.Unlock()
	rig.served.deps.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: rig.database}, ids)
	}
	from := lastEventID(t, rig.database)
	response := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Please check the wording."})
	requireTaken(t, "write a comment on the ordinary issue", response, http.StatusCreated)
	var event int64
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select id from events where id > $1 and issue_key = $2 and type = 'comment.created'
	`, from, issue).Scan(&event); err != nil {
		t.Fatalf("read the committed comment on %s: %v", issue, err)
	}
	answer := decodeBody[writeRecipientFields](t, response).Recipients
	if answer == nil || !slices.Contains(answer.EventIDs, event) {
		t.Fatalf("no write audience for committed event %d: %s", event, response.Body.String())
	}
	if len(answer.Items) != 1 || answer.Items[0].Kind != "session" || answer.Items[0].ID != recipient || !answer.Known {
		t.Errorf("write audience for the ordinary issue's comment: %+v; want only %s, known", answer, recipient)
	}
}

func TestWriteAudienceFiltersHiddenChildEventsAndUnnamedPeopleTogether(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{
		settle: time.Hour, parentStatusRuleProjects: []string{brokerTestProject, privateTestProject},
	})
	parent := rig.issue(t, brokerTestProject, "Visible parent", nil)
	child := rig.issue(t, privateTestProject, "Hidden child", map[string]any{"parent": parent})
	written := rig.issue(t, brokerTestProject, "Visible grandchild", map[string]any{"parent": child})
	seedExec(t, rig.database, "close the child and grandchild", `
		update issues set status = 'done', closed_at = now() where key = any($1)`, []string{child, written})
	seedMember(t, rig.database, rig.deps, accessRestricted, "restricted", brokerTestProject)
	seedMember(t, rig.database, rig.deps, accessFull, "full", "")
	rig.makePrivate(t)

	var visibleID, childFactID, unresolvedID int64
	rig.served.deps.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		selected, err := committedIssueWriteSelections(ctx, rig.database.Pool, ids)
		if err != nil {
			return nil, err
		}
		for i := range selected {
			selection := &selected[i]
			event := selection.Event
			switch {
			case event.Type == "issue.updated" && *event.IssueKey == written:
				visibleID = event.ID
				selection.Items = []model.WriteRecipient{
					{Kind: "person", ID: accessRestricted, State: "inbox"},
					{Kind: "person", ID: accessFull, State: "inbox"},
				}
			case event.Type == "child.status" && *event.IssueKey == parent:
				childFactID = event.ID
			case event.Type == "issue.updated" && *event.IssueKey == child:
				unresolvedID = event.ID
			}
		}
		selected = slices.DeleteFunc(selected, func(selection model.WriteEventDestinations) bool {
			return selection.Event.ID == unresolvedID
		})
		return selected, errors.New("recipient resolution incomplete")
	}
	request := brokerRequest(t, http.MethodPatch, "/api/v1/issues/"+written, map[string]any{"status": "in_progress"}, "", "")
	response := rig.serve(withPerson(request, accessRestricted))
	requireTaken(t, "reopen the visible grandchild", response, http.StatusOK)
	if visibleID == 0 || childFactID == 0 || unresolvedID == 0 {
		t.Fatalf("expected three committed events: visible=%d hidden child fact=%d unresolved private update=%d", visibleID, childFactID, unresolvedID)
	}
	answer := decodeBody[writeRecipientFields](t, response).Recipients
	if answer == nil {
		t.Fatalf("write returned no audience: %s", response.Body.String())
	}
	if !slices.Contains(answer.EventIDs, visibleID) || slices.Contains(answer.EventIDs, childFactID) {
		t.Errorf("event IDs %v, want visible event %d present and child fact %d absent", answer.EventIDs, visibleID, childFactID)
	}
	if slices.Contains(answer.EventIDs, unresolvedID) {
		t.Errorf("event IDs %v expose unresolved private update %d", answer.EventIDs, unresolvedID)
	}
	if answer.Known {
		t.Errorf("write audience complete despite hidden events: %+v", answer)
	}
	if !audienceNamesRecipient(answer, "person", accessRestricted) || audienceNamesRecipient(answer, "person", accessFull) {
		t.Errorf("recipients %v, want %s named and %s absent", answer.Items, accessRestricted, accessFull)
	}
}
