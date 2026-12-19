// private_project_rig_test.go holds the rig of the private-project tests: the broker-token rig
// with a project made private, and the checks of what a refused write leaves.
package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	// privateTestProject is the project each test makes private.
	privateTestProject = "PRIV"
	// scopedToken names brokerTestProject alone, so it does not name privateTestProject.
	scopedToken = "a-token-naming-its-own-project"
	// namingToken names privateTestProject alone.
	namingToken = "a-token-naming-the-private-project"
	// missingIssue is an issue key that no issue holds.
	missingIssue = "NONE-1"
	// missingProject is a project key that no project holds.
	missingProject = "NONE"
	// missingResult is a result id that no result holds.
	missingResult = "5d4a3b2c-1e0f-4a9b-8c7d-6e5f4a3b2c1d"
)

// privateProjectRig is the broker-token rig with the projects brokerTestProject and
// privateTestProject, both public until makePrivate, and the two broker tokens scopedToken and
// namingToken, both of one key and one session.
type privateProjectRig struct {
	*brokerTokenRig
	caller *brokerCaller
}

// newPrivateProjectRig builds the rig on a server built from serving.
func newPrivateProjectRig(t *testing.T, serving testServerOptions) *privateProjectRig {
	t.Helper()
	rig := &privateProjectRig{brokerTokenRig: newBrokerTokenRigOn(t, serving), caller: newBrokerCaller(t)}
	for token, project := range map[string]string{scopedToken: brokerTestProject, namingToken: privateTestProject} {
		answer := liveNamedToken(rig.caller.jkt)
		answer.Projects = []string{project}
		rig.broker.Says(token, answer)
	}
	for _, project := range []string{brokerTestProject, privateTestProject} {
		if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
		}
	}
	return rig
}

// issue is the key of an issue a person files in project with title and fields.
func (rig *privateProjectRig) issue(t *testing.T, project, title string, fields map[string]any) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	for name, value := range fields {
		body[name] = value
	}
	return createdIssue(t, "file "+title, rig.asPerson(t, http.MethodPost, "/api/v1/issues", body)).Key
}

// makePrivate makes privateTestProject private, with the test's person as its owner, in one
// transaction of the rig's database.
func (rig *privateProjectRig) makePrivate(t *testing.T) {
	t.Helper()
	rig.makeProjectPrivate(t, privateTestProject)
}

// makeProjectPrivate makes project private, with the test's person as its owner, in one
// transaction of the rig's database.
func (rig *privateProjectRig) makeProjectPrivate(t *testing.T, project string) {
	t.Helper()
	ctx := context.Background()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the visibility write: %v", err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	if _, _, err := access.SetOwner(ctx, tx, rig.deps.Events, project, brokerTestPerson, by); err != nil {
		t.Fatalf("give %s to %s: %v", project, brokerTestPerson, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, rig.deps.Events, project, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the visibility write: %v", err)
	}
}

// send is the request of the rig's caller under token.
func (rig *privateProjectRig) send(t *testing.T, token, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.serve(rig.caller.presenting(t, method, path, token, body))
}

// written is what a refused write must leave as it was: the status, the parent and the last_seq
// of each issue of keys, the rows of issues, issue_links, check_results, check_result_retractions,
// going_requests and near_copy_checks, and the events, comments and asks of each issue of keys.
func (rig *privateProjectRig) written(t *testing.T, keys ...string) string {
	t.Helper()
	var held string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select coalesce((select string_agg(key || ' ' || status || ' ' || coalesce(parent_key, '-') || ' ' || last_seq, ', ' order by key)
		                 from issues where key = any($1)), '')
		       || '; issues ' || (select count(*) from issues)
		       || '; issue_links ' || (select count(*) from issue_links)
		       || '; check_results ' || (select count(*) from check_results)
		       || '; check_result_retractions ' || (select count(*) from check_result_retractions)
		       || '; going_requests ' || (select count(*) from going_requests)
		       || '; near_copy_checks ' || (select count(*) from near_copy_checks)
		       || '; events ' || (select count(*) from events where issue_key = any($1))
		       || '; comments ' || (select count(*) from comments where issue_key = any($1))
		       || '; asks ' || (select count(*) from asks where issue_key = any($1))
	`, keys).Scan(&held); err != nil {
		t.Fatalf("read what the write could add: %v", err)
	}
	return held
}

// refusedAsMissing fails t unless private, the write to the private project's target, answers
// status and code, and answers exactly what missing, the same write to a target that does not
// exist, answers, once missingTarget is read as privateTarget in missing's body. Neither write may
// change what written reads of keys.
func (rig *privateProjectRig) refusedAsMissing(t *testing.T, keys []string, status int, code, privateTarget, missingTarget string, private, missing func() *httptest.ResponseRecorder) {
	t.Helper()
	before := rig.written(t, keys...)
	refused := private()
	if after := rig.written(t, keys...); after != before {
		t.Errorf("the refused write changed %s to %s, want nothing written", before, after)
	}
	if got, _ := refusalOf(t, refused); refused.Code != status || got != code {
		t.Fatalf("the write to the private project: status=%d body=%s, want %d %s", refused.Code, refused.Body.String(), status, code)
	}
	absent := missing()
	if after := rig.written(t, keys...); after != before {
		t.Errorf("the write to a target that does not exist changed %s to %s, want nothing written", before, after)
	}
	want := strings.ReplaceAll(absent.Body.String(), missingTarget, privateTarget)
	if refused.Code != absent.Code || refused.Body.String() != want {
		t.Errorf("the write to the private project answers %d %s, and the write to a target that does not exist answers %d %s, want one answer",
			refused.Code, refused.Body.String(), absent.Code, absent.Body.String())
	}
}

// requireTaken fails t unless response answers status.
func requireTaken(t *testing.T, what string, response *httptest.ResponseRecorder, status int) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), status)
	}
}
