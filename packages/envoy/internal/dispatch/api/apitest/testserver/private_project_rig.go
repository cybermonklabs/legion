//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type PrivateProjectRig struct {
	*BrokerTokenRig
	Caller *BrokerCaller
}

func NewPrivateProjectRig(t *testing.T, serving TestServerOptions, options ...func(*ciphertoken.Options)) *PrivateProjectRig {
	t.Helper()
	rig := &PrivateProjectRig{BrokerTokenRig: NewBrokerTokenRigOn(t, serving, options...), Caller: NewBrokerCaller(t)}
	for token, project := range map[string]string{apitest.ScopedToken: apitest.BrokerTestProject, apitest.NamingToken: apitest.PrivateTestProject} {
		answer := apitest.LiveNamedToken(rig.Caller.Jkt)
		answer.Projects = []string{project}
		rig.Broker.Says(token, answer)
	}
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}); created.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
		}
	}
	return rig
}

func (rig *PrivateProjectRig) Issue(t *testing.T, project, title string, fields map[string]any) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title, "force": true}
	for name, value := range fields {
		body[name] = value
	}
	return apitest.CreatedIssue(t, "file "+title, rig.AsPerson(t, http.MethodPost, "/api/v2/issues", body)).Key
}

const (
	PrivatePlanTitle = "The concealed producer's distinctive title"
	privatePlanBody  = "Prepare the concealed producer's distinctive input."
	PrivatePlanState = "in_progress"
)

func PrivatePlanProducer(t *testing.T, rig *PrivateProjectRig, task string) string {
	t.Helper()
	issue := rig.Issue(t, apitest.PrivateTestProject, PrivatePlanTitle, nil)
	CreateIssueDocument(t, rig.Handler, issue, "plan.md",
		":::plan_task{#"+task+" role=\"implementer\"}\n"+privatePlanBody+"\n:::\n")
	apitest.RequireTaken(t, "set the producer's state",
		rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"status": PrivatePlanState}), http.StatusOK)
	return issue
}

func AssertPrivatePlanDetailsHidden(t *testing.T, answer string, seesPrivate bool) {
	t.Helper()
	if seesPrivate {
		return
	}
	for _, detail := range []string{PrivatePlanTitle, privatePlanBody, PrivatePlanState} {
		if strings.Contains(answer, detail) {
			t.Errorf("the response adds concealed producer detail %q: %s", detail, answer)
		}
	}
}

func (rig *PrivateProjectRig) MakePrivate(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the visibility write: %v", err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	if _, _, err := access.SetOwner(ctx, tx, rig.Deps.Events, apitest.PrivateTestProject, apitest.BrokerTestPerson, by); err != nil {
		t.Fatalf("give %s to %s: %v", apitest.PrivateTestProject, apitest.BrokerTestPerson, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, rig.Deps.Events, apitest.PrivateTestProject, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", apitest.PrivateTestProject, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the visibility write: %v", err)
	}
}

func (rig *PrivateProjectRig) Send(t *testing.T, token, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Serve(rig.Caller.Presenting(t, method, path, token, body))
}

func (rig *PrivateProjectRig) Written(t *testing.T, keys ...string) string {
	t.Helper()
	var held string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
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

func (rig *PrivateProjectRig) RefusedAsMissing(t *testing.T, keys []string, status int, code, privateTarget, missingTarget string, private, missing func() *httptest.ResponseRecorder) {
	t.Helper()
	before := rig.Written(t, keys...)
	refused := private()
	if after := rig.Written(t, keys...); after != before {
		t.Errorf("the refused write changed %s to %s, want nothing written", before, after)
	}
	if got, _ := RefusalOf(t, refused); refused.Code != status || got != code {
		t.Fatalf("the write to the private project: status=%d body=%s, want %d %s", refused.Code, refused.Body.String(), status, code)
	}
	absent := missing()
	if after := rig.Written(t, keys...); after != before {
		t.Errorf("the write to a target that does not exist changed %s to %s, want nothing written", before, after)
	}
	want := strings.ReplaceAll(absent.Body.String(), missingTarget, privateTarget)
	if refused.Code != absent.Code || refused.Body.String() != want {
		t.Errorf("the write to the private project answers %d %s, and the write to a target that does not exist answers %d %s, want one answer",
			refused.Code, refused.Body.String(), absent.Code, absent.Body.String())
	}
}

func (rig *PrivateProjectRig) UnmarkKeptRefusals(t *testing.T, keys ...string) {
	t.Helper()
	unmarked, err := rig.Database.Pool.Exec(t.Context(), `
		update request_keys set headers = headers - $2::text[]
		where idempotency_key = any($1) and headers ?& $2::text[]
	`, keys, []string{requestkit.StoredProblemRepresentationForTest, core.StoredOwnRefusalForTest})
	if err != nil {
		t.Fatalf("take this build's marks off the kept refusals: %v", err)
	}
	if unmarked.RowsAffected() != int64(len(keys)) {
		t.Fatalf("took this build's marks off %d kept refusals, want %d", unmarked.RowsAffected(), len(keys))
	}
}

func (rig *PrivateProjectRig) KeepFullProblemRefusals(t *testing.T, answers map[string][]byte) {
	t.Helper()
	for key, body := range answers {
		updated, err := rig.Database.Pool.Exec(t.Context(), `
			update request_keys set response = $2,
				headers = (headers - $3::text) || '{"Content-Type":["application/problem+json"]}'::jsonb
			where idempotency_key = $1 and headers ? $3::text
		`, key, body, requestkit.StoredProblemRepresentationForTest)
		if err != nil {
			t.Fatalf("keep the full problem refusal: %v", err)
		}
		if updated.RowsAffected() != 1 {
			t.Fatalf("updated %d kept refusals, want one", updated.RowsAffected())
		}
	}
}
