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

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
)

const workflowService = "example-org/example-repo/.github/workflows/nightly.yaml@refs/heads/main"

func withRawLists(t *testing.T, answer ciphertoken.Introspection, issued, kept string) string {
	t.Helper()
	answer.Projects = nil
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(string(encoded), "}") + `,"issued_projects":` + issued + `,"projects":` + kept + "}"
}

func TestAnAnswerIsReadWithTheProjectsItsTokenLost(t *testing.T) {
	rig := newRig(t, func(options *ciphertoken.Options) { options.ServesResults = true })
	caller := newSigner(t)
	named := liveToken(caller.jkt, time.Hour)
	person := named
	person.ProjectScope = ciphertoken.ProjectScopePerson
	workflow := jobToken(caller.jkt, time.Hour, ciphertoken.ProjectScopeNamed)
	workflow.Service = workflowService
	account := jobToken(caller.jkt, time.Hour, ciphertoken.ProjectScopeNamed)
	public := jobToken(caller.jkt, time.Hour, ciphertoken.ProjectScopePublic)
	results := resultsToken(caller.jkt, time.Hour)
	for name, c := range map[string]struct {
		answer             ciphertoken.Introspection
		issued, kept       string
		names, holds, lost []string
	}{
		"null beside a project":             {named, `null`, `["INFRA"]`, nil, []string{"INFRA"}, nil},
		"the same project in both":          {named, `["INFRA"]`, `["INFRA"]`, []string{"INFRA"}, []string{"INFRA"}, nil},
		"the same projects in both":         {person, `["INFRA","PRIV"]`, `["INFRA","PRIV"]`, []string{"INFRA", "PRIV"}, []string{"INFRA", "PRIV"}, nil},
		"a person's token that names none":  {named, `[]`, `[]`, []string{}, []string{}, nil},
		"an account that never had one":     {account, `[]`, `[]`, []string{}, []string{}, nil},
		"a person's one project":            {named, `["INFRA"]`, `[]`, []string{"INFRA"}, []string{}, []string{"INFRA"}},
		"a workflow's one project":          {workflow, `["INFRA"]`, `[]`, []string{"INFRA"}, []string{}, []string{"INFRA"}},
		"an account's one project":          {account, `["INFRA"]`, `[]`, []string{"INFRA"}, []string{}, []string{"INFRA"}},
		"a public token's private project":  {public, `["PRIV"]`, `[]`, []string{"PRIV"}, []string{}, []string{"PRIV"}},
		"a results token's one project":     {results, `["ACME"]`, `[]`, []string{"ACME"}, []string{}, []string{"ACME"}},
		"some of a person token's projects": {person, `["INFRA","PRIV","PUB"]`, `["PRIV"]`, []string{"INFRA", "PRIV", "PUB"}, []string{"PRIV"}, []string{"INFRA", "PUB"}},
	} {
		whole := c.answer
		whole.Projects = c.names
		if c.names == nil {
			whole.Projects = c.holds
		}
		token := "lost-" + strings.ReplaceAll(name, " ", "-")
		rig.broker.Says(token+"-whole", whole)
		want, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token+"-whole"))
		if err != nil {
			t.Fatalf("%s: Verify of the answer without a loss: %v", name, err)
		}
		principal := want.Principal()
		want.IssuedProjects, want.Projects = c.names, c.holds
		rig.broker.SaysRaw(token, withRawLists(t, c.answer, c.issued, c.kept))
		decided, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token))
		if err != nil || !reflect.DeepEqual(decided, want) {
			t.Errorf("%s: Verify = %+v, %v; want %+v", name, decided, err, want)
		}
		if lost := decided.RefusedProjects(); !slices.Equal(lost, c.lost) || decided.Principal() != principal {
			t.Errorf("%s: the token of %q lost %q, want %q lost and the principal %q", name, decided.Principal(), lost, c.lost, principal)
		}
	}
}

func TestAnAnswerIsRefusedWhereItsLossCannotBeTrue(t *testing.T) {
	rig := newRig(t, func(options *ciphertoken.Options) { options.ServesReadOnly, options.ServesApproveOnly = true, true })
	caller := newSigner(t)
	named := liveToken(caller.jkt, time.Hour)
	person := named
	person.ProjectScope = ciphertoken.ProjectScopePerson
	workflow := jobToken(caller.jkt, time.Hour, ciphertoken.ProjectScopeNamed)
	workflow.Service = workflowService
	approves := person
	approves.Scope = ciphertoken.ScopeApprove
	reads := jobToken(caller.jkt, time.Hour, ciphertoken.ProjectScopeNone)
	reads.Scope = ciphertoken.ScopeRead
	many := make([]string, oauthwire.MaxProjects)
	for i := range many {
		many[i] = fmt.Sprintf("P%02d", i)
	}
	encoded, err := json.Marshal(append(many, "PRIV"))
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		answer       ciphertoken.Introspection
		issued, kept string
		want         error
	}{
		"no list":                            {person, `"INFRA"`, `[]`, ciphertoken.ErrBrokerUnreachable},
		"a list of numbers":                  {person, `[7]`, `[]`, ciphertoken.ErrBrokerUnreachable},
		"an object":                          {person, `{"INFRA":true}`, `[]`, ciphertoken.ErrBrokerUnreachable},
		"a key that is none":                 {person, `["infra/one"]`, `[]`, ciphertoken.ErrNotASession},
		"an empty key":                       {person, `[""]`, `[]`, ciphertoken.ErrNotASession},
		"null for a key":                     {person, `[null]`, `[]`, ciphertoken.ErrNotASession},
		"a list that is not sorted":          {person, `["PUB","INFRA"]`, `[]`, ciphertoken.ErrNotASession},
		"a project lost twice":               {person, `["INFRA","INFRA"]`, `[]`, ciphertoken.ErrNotASession},
		"a kept project that is not named":   {person, `["INFRA"]`, `["PRIV"]`, ciphertoken.ErrNotASession},
		"more than a token lists":            {person, string(encoded), `["PRIV"]`, ciphertoken.ErrNotASession},
		"a named token's second project":     {named, `["INFRA","PRIV"]`, `["INFRA"]`, ciphertoken.ErrNotASession},
		"two of a named token":               {named, `["INFRA","PRIV"]`, `[]`, ciphertoken.ErrNotASession},
		"a service's person token":           {serviceToken(caller.jkt, time.Hour), `["INFRA"]`, `[]`, ciphertoken.ErrNotASession},
		"an approve-only token":              {approves, `["INFRA"]`, `[]`, ciphertoken.ErrNotASession},
		"a read entry's token":               {reads, `["INFRA"]`, `[]`, ciphertoken.ErrNotASession},
		"a workflow that never named one":    {workflow, `[]`, `[]`, ciphertoken.ErrNotASession},
		"a workflow whose kept list is null": {workflow, `["INFRA"]`, `null`, ciphertoken.ErrNotASession},
	} {
		token := "cannot-lose-" + strings.ReplaceAll(name, " ", "-")
		rig.broker.SaysRaw(token, withRawLists(t, c.answer, c.issued, c.kept))
		if decided, err := rig.verifier.Verify(t.Context(), caller.at(resourcePath, token)); !errors.Is(err, c.want) {
			t.Errorf("%s: Verify = %+v, %v; want %v", name, decided, err, c.want)
		}
	}
	if _, err := ciphertoken.SessionCaller(workflow); !errors.Is(err, ciphertoken.ErrNotASession) {
		t.Errorf("SessionCaller of a workflow's answer that names no project at all = %v, want ErrNotASession", err)
	}
	workflow.IssuedProjects, workflow.Projects = []string{"INFRA"}, []string{}
	if decided, err := ciphertoken.SessionCaller(workflow); err != nil || !slices.Equal(decided.RefusedProjects(), workflow.IssuedProjects) {
		t.Errorf("SessionCaller of a workflow's answer that lost its one project = %+v, %v; want it admitted with that project lost", decided, err)
	}
}

func TestATokenThatLostItsProjectKeepsItsPrincipal(t *testing.T) {
	for name, scope := range map[string]string{"named": ciphertoken.ProjectScopeNamed, "person": ciphertoken.ProjectScopePerson} {
		held := ciphertoken.Caller{Session: "s", Person: "ada@example.com", ProjectScope: scope, Projects: []string{"INFRA"}}
		lost, never := held, held
		lost.Projects, lost.IssuedProjects, never.Projects = []string{}, []string{"INFRA"}, nil
		if lost.Principal() != held.Principal() {
			t.Errorf("a %s token is %q before it loses its project and %q after it", name, held.Principal(), lost.Principal())
		}
		if apart := lost.Principal() != never.Principal(); apart != (scope == ciphertoken.ProjectScopeNamed) {
			t.Errorf("a %s token that lost its project is %q, and one that never had any is %q", name, lost.Principal(), never.Principal())
		}
	}
}
