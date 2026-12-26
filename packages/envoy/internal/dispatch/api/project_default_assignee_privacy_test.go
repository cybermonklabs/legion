package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func TestProjectDefaultAssigneePrivacyForLimitedMembers(t *testing.T) {
	t.Parallel()
	f := newAccessFixture(t, testServerOptions{})
	const (
		unknownDefault = "hidden.default@example.com"
		knownDefault   = "known.default@example.com"
		waitDefault    = "waiting.default@example.com"
	)
	for _, email := range []string{unknownDefault, knownDefault, waitDefault} {
		seedMember(t, f.database, f.deps, email, "full", "")
	}
	seedExec(t, f.database, "projects with distinct default assignees", `
		insert into projects (key, name, owner, default_assignee) values
			('DEFUNK', 'Unknown default', $1, $2),
			('DEFKNOWN', 'Known default', $3, $3),
			('DEFWAIT', 'Waiting default', $1, $4),
			('DEFPRIV', 'Private project', $1, $2)`,
		accessOwner, unknownDefault, knownDefault, waitDefault)
	for _, project := range []string{"DEFUNK", "DEFKNOWN", "DEFWAIT"} {
		seedExec(t, f.database, "grant limited reader project "+project, `
			insert into project_access (project_key, principal_kind, principal, added_by)
			values ($1, 'person', $2, '{"kind":"user","id":"owner@example.com"}')`, project, accessRestricted)
	}
	f.makePrivate(t, "DEFPRIV")

	issueResp := f.send(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "DEFWAIT", "title": "Unassigned issue waiting on default", "unassigned": true,
	}, accessOwner)
	requireTaken(t, "create unassigned issue in DEFWAIT", issueResp, http.StatusCreated)
	waitIssue := decodeBody[struct {
		Key string `json:"key"`
	}](t, issueResp).Key
	askResp := f.send(t, http.MethodPost, "/api/v1/issues/"+waitIssue+"/asks", map[string]any{
		"question": "Who handles this?",
	}, accessOwner)
	requireTaken(t, "create open ask waiting on DEFWAIT default assignee", askResp, http.StatusCreated)

	refused := f.send(t, http.MethodGet, "/api/v1/settings/project-default-assignees", nil, accessRestricted)
	wantAccess(t, "settings default assignees as limited member", refused, http.StatusForbidden, apicode.RestrictedMember)
	for _, leaked := range []string{unknownDefault, knownDefault, waitDefault, "DEFUNK", "DEFPRIV"} {
		if strings.Contains(refused.Body.String(), leaked) {
			t.Errorf("403 body leaked %q: %s", leaked, refused.Body)
		}
	}

	fullSettings := f.send(t, http.MethodGet, "/api/v1/settings/project-default-assignees", nil, accessFull)
	requireTaken(t, "settings default assignees as full member", fullSettings, http.StatusOK)
	if !strings.Contains(fullSettings.Body.String(), unknownDefault) || strings.Contains(fullSettings.Body.String(), "DEFPRIV") {
		t.Errorf("full member settings default assignees = %s", fullSettings.Body)
	}

	limitedList := f.send(t, http.MethodGet, "/api/v2/projects?include=default_assignee", nil, accessRestricted)
	requireTaken(t, "v2 projects with default_assignee as limited member", limitedList, http.StatusOK)
	if strings.Contains(limitedList.Body.String(), unknownDefault) || strings.Contains(limitedList.Body.String(), "DEFPRIV") {
		t.Errorf("limited member v2 projects leaked hidden default or project: %s", limitedList.Body)
	}
	byKey := map[string]*string{}
	for _, item := range decodeBody[page[projectV2]](t, limitedList).Items {
		byKey[item.Key] = item.DefaultAssignee
	}
	if got, ok := byKey["DEFUNK"]; !ok || got != nil {
		t.Errorf("DEFUNK default_assignee for limited member = %v (present=%t), want omitted", got, ok)
	}
	if got := byKey["DEFKNOWN"]; got == nil || *got != knownDefault {
		t.Errorf("DEFKNOWN default_assignee for limited member = %v, want %q", got, knownDefault)
	}
	if got := byKey["DEFWAIT"]; got == nil || *got != waitDefault {
		t.Errorf("DEFWAIT default_assignee for limited member = %v, want %q", got, waitDefault)
	}

	fullList := f.send(t, http.MethodGet, "/api/v2/projects?include=default_assignee", nil, accessFull)
	requireTaken(t, "v2 projects with default_assignee as full member", fullList, http.StatusOK)
	fullByKey := map[string]*string{}
	for _, item := range decodeBody[page[projectV2]](t, fullList).Items {
		fullByKey[item.Key] = item.DefaultAssignee
	}
	if got := fullByKey["DEFUNK"]; got == nil || *got != unknownDefault {
		t.Errorf("DEFUNK default_assignee for full member = %v, want %q", got, unknownDefault)
	}
	if _, hidden := fullByKey["DEFPRIV"]; hidden {
		t.Errorf("DEFPRIV leaked to full member: %s", fullList.Body)
	}
}
