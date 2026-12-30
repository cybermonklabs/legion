package ciphertoken_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

const workflowService = "example-org/example-repo/.github/workflows/nightly.yaml@refs/heads/main"

func withRawOmission(t *testing.T, answer ciphertoken.Introspection, omitted string) string {
	t.Helper()
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(string(encoded), "}") + `,"omitted_projects":` + omitted + "}"
}

func TestAnAnswerThatOmitsProjectsIsReadWithThem(t *testing.T) {
	rig := newRig(t)
	caller := newSigner(t)
	named := liveToken(caller.jkt, time.Hour)
	unlisted := named
	unlisted.Projects = nil
	person := named
	person.ProjectScope, person.Projects = ciphertoken.ProjectScopePerson, []string{"PRIV"}
	workflow := jobToken(caller.jkt, time.Hour, ciphertoken.ProjectScopeNamed)
	workflow.Service = workflowService
	account := jobToken(caller.jkt, time.Hour, ciphertoken.ProjectScopeNamed)
	forPerson := ciphertoken.Caller{Session: "ses_a1b2c3", Person: "sjawhar", ProjectScope: ciphertoken.ProjectScopeNamed}
	forWorkflow := ciphertoken.Caller{Session: "ses_job", Service: workflowService, ProjectScope: ciphertoken.ProjectScopeNamed}
	forAccount := ciphertoken.Caller{Session: "ses_job", Service: jobService, ProjectScope: ciphertoken.ProjectScopeNamed}
	with := func(want ciphertoken.Caller, scope string, projects, omitted []string) ciphertoken.Caller {
		want.ProjectScope, want.Projects, want.OmittedProjects = scope, projects, omitted
		return want
	}
	for name, c := range map[string]struct {
		answer  ciphertoken.Introspection
		omitted string
		want    ciphertoken.Caller
	}{
		"an empty list beside a project":   {named, `[]`, with(forPerson, "named", []string{"INFRA"}, nil)},
		"null beside a project":            {named, `null`, with(forPerson, "named", []string{"INFRA"}, nil)},
		"an empty list beside none":        {unlisted, `[]`, forPerson},
		"an account that never had one":    {account, `[]`, forAccount},
		"a person's one project":           {unlisted, `["INFRA"]`, with(forPerson, "named", nil, []string{"INFRA"})},
		"a workflow's one project":         {workflow, `["INFRA"]`, with(forWorkflow, "named", nil, []string{"INFRA"})},
		"an account's one project":         {account, `["INFRA"]`, with(forAccount, "named", nil, []string{"INFRA"})},
		"one of a person token's projects": {person, `["INFRA","PUB"]`, with(forPerson, "person", []string{"PRIV"}, []string{"INFRA", "PUB"})},
	} {
		token := "omits-" + strings.ReplaceAll(name, " ", "-")
		rig.broker.SaysRaw(token, withRawOmission(t, c.answer, c.omitted))
		decided, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
		if want := verifiedCaller(c.want, caller.jkt); err != nil || !reflect.DeepEqual(decided, want) {
			t.Errorf("%s: Verify = %+v, %v; want %+v", name, decided, err, want)
		}
	}
}

func TestAnAnswerIsRefusedWhereItsOmissionCannotBeTrue(t *testing.T) {
	rig := newRig(t, func(options *ciphertoken.Options) { options.ServesReadOnly, options.ServesApproveOnly = true, true })
	caller := newSigner(t)
	person := liveToken(caller.jkt, time.Hour)
	person.ProjectScope, person.Projects = ciphertoken.ProjectScopePerson, []string{"PRIV"}
	unlisted := liveToken(caller.jkt, time.Hour)
	unlisted.Projects = nil
	workflow := jobToken(caller.jkt, time.Hour, ciphertoken.ProjectScopeNamed)
	workflow.Service = workflowService
	approves := person
	approves.Projects, approves.Scope = nil, ciphertoken.ScopeApprove
	reads := jobToken(caller.jkt, time.Hour, ciphertoken.ProjectScopeNone)
	reads.Scope = ciphertoken.ScopeRead
	many := make([]string, oauthwire.MaxProjects)
	for i := range many {
		many[i] = fmt.Sprintf("P%02d", i)
	}
	encoded, err := json.Marshal(many)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		answer  ciphertoken.Introspection
		omitted string
		want    error
	}{
		"no list":                             {person, `"INFRA"`, ciphertoken.ErrBrokerUnreachable},
		"a list of numbers":                   {person, `[7]`, ciphertoken.ErrBrokerUnreachable},
		"an object":                           {person, `{"INFRA":true}`, ciphertoken.ErrBrokerUnreachable},
		"a key that is none":                  {person, `["infra/one"]`, ciphertoken.ErrNotASession},
		"an empty key":                        {person, `[""]`, ciphertoken.ErrNotASession},
		"null for a key":                      {person, `[null]`, ciphertoken.ErrNotASession},
		"a list that is not sorted":           {person, `["PUB","INFRA"]`, ciphertoken.ErrNotASession},
		"a project omitted twice":             {person, `["INFRA","INFRA"]`, ciphertoken.ErrNotASession},
		"a project both kept and omitted":     {person, `["PRIV"]`, ciphertoken.ErrNotASession},
		"more than a token lists":             {person, string(encoded), ciphertoken.ErrNotASession},
		"a named token's second project":      {liveToken(caller.jkt, time.Hour), `["PRIV"]`, ciphertoken.ErrNotASession},
		"two of a named token":                {unlisted, `["INFRA","PRIV"]`, ciphertoken.ErrNotASession},
		"a public token":                      {jobToken(caller.jkt, time.Hour, ciphertoken.ProjectScopePublic), `["INFRA"]`, ciphertoken.ErrNotASession},
		"a service's person token":            {serviceToken(caller.jkt, time.Hour), `["INFRA"]`, ciphertoken.ErrNotASession},
		"an approve-only token":               {approves, `["INFRA"]`, ciphertoken.ErrNotASession},
		"a read entry's token":                {reads, `["INFRA"]`, ciphertoken.ErrNotASession},
		"a workflow that omits an empty list": {workflow, `[]`, ciphertoken.ErrNotASession},
	} {
		token := "cannot-omit-" + strings.ReplaceAll(name, " ", "-")
		rig.broker.SaysRaw(token, withRawOmission(t, c.answer, c.omitted))
		if decided, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token)); !errors.Is(err, c.want) {
			t.Errorf("%s: Verify = %+v, %v; want %v", name, decided, err, c.want)
		}
	}
	if _, err := ciphertoken.SessionCaller(workflow); !errors.Is(err, ciphertoken.ErrNotASession) {
		t.Errorf("SessionCaller of a workflow's answer that names no project at all = %v, want ErrNotASession", err)
	}
	workflow.OmittedProjects = []string{"INFRA"}
	if decided, err := ciphertoken.SessionCaller(workflow); err != nil || !slices.Equal(decided.OmittedProjects, workflow.OmittedProjects) {
		t.Errorf("SessionCaller of a workflow's answer that omits its one project = %+v, %v; want it admitted with that project", decided, err)
	}
}

func TestATokenThatLostItsProjectKeepsItsPrincipal(t *testing.T) {
	for name, scope := range map[string]string{"named": ciphertoken.ProjectScopeNamed, "person": ciphertoken.ProjectScopePerson} {
		held := ciphertoken.Caller{Session: "s", Person: "ada@example.com", ProjectScope: scope, Projects: []string{"INFRA"}}
		lost, never := held, held
		lost.Projects, lost.OmittedProjects, never.Projects = nil, []string{"INFRA"}, nil
		if lost.Principal() != held.Principal() {
			t.Errorf("a %s token is %q before it loses its project and %q after it", name, held.Principal(), lost.Principal())
		}
		if apart := lost.Principal() != never.Principal(); apart != (scope == ciphertoken.ProjectScopeNamed) {
			t.Errorf("a %s token that lost its project is %q, and one that never had any is %q", name, lost.Principal(), never.Principal())
		}
	}
}
