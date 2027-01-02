package oauthwire_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestTheAuthorityOfEachKindOfToken(t *testing.T) {
	t.Parallel()
	const person = "ada@example.com"
	for _, row := range []struct {
		name   string
		claims oauthwire.Claims
		scopes []string
		want   string
	}{
		{"named", oauthwire.Claims{Person: person, ProjectScope: "named", Projects: []string{"INFRA"}}, nil,
			`{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"binding_generation":0,"on_behalf_of":"person:ada@example.com"}`},
		{"named with no project", oauthwire.Claims{Person: person, ProjectScope: "named", Projects: []string{}}, nil,
			`{"scope":"named","read_only":false,"approve_only":false,"projects":[],"binding_generation":0,"on_behalf_of":"person:ada@example.com"}`},
		{"a Legion daemon's own", oauthwire.Claims{Person: person, ProjectScope: "named", Projects: []string{"INFRA"}}, []string{"legion-status"},
			`{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"binding_generation":0,"on_behalf_of":"person:ada@example.com"}`},
		{"public", oauthwire.Claims{Service: "example-job", ProjectScope: "public", Projects: []string{"PRIVA", "PRIVB"}}, nil,
			`{"scope":"public","read_only":false,"approve_only":false,"projects":["PRIVA","PRIVB"],"binding_generation":0,"on_behalf_of":"service:example-job"}`},
		{"a service's that names no project", oauthwire.Claims{Service: "example-fleet", ProjectScope: "person"}, nil,
			`{"scope":"person","read_only":false,"approve_only":false,"projects":[],"binding_generation":0,"on_behalf_of":"service:example-fleet"}`},
		{"a person's that may approve", oauthwire.Claims{Person: person, ProjectScope: "person"}, []string{"person", "approve"},
			`{"scope":"person","read_only":false,"approve_only":false,"projects":[],"binding_generation":0,"on_behalf_of":"person:ada@example.com"}`},
		{"approve alone", oauthwire.Claims{Person: person, ProjectScope: "person"}, []string{"approve"},
			`{"scope":"person","read_only":false,"approve_only":true,"projects":[],"binding_generation":0,"on_behalf_of":"person:ada@example.com"}`},
		{"consented", oauthwire.Claims{Person: person, CredentialID: "sign-in-1", ProjectScope: "consented", Projects: []string{"INFRA"}}, []string{"person"},
			`{"scope":"person","read_only":false,"approve_only":false,"projects":["INFRA"],"binding_generation":0,"on_behalf_of":"consented:ada@example.com:sign-in-1"}`},
		{"named, narrowed to read", oauthwire.Claims{Person: person, ProjectScope: "read-named", Projects: []string{"INFRA"}}, []string{"read"},
			`{"scope":"named","read_only":true,"approve_only":false,"projects":["INFRA"],"binding_generation":0,"on_behalf_of":"person:ada@example.com"}`},
		{"a person's, narrowed to read", oauthwire.Claims{Person: person, ProjectScope: "read-person"}, []string{"read", "person"},
			`{"scope":"person","read_only":true,"approve_only":false,"projects":[],"binding_generation":0,"on_behalf_of":"person:ada@example.com"}`},
		{"a read entry's", oauthwire.Claims{Service: "example-reader", ProjectScope: "none"}, []string{"read"},
			`{"scope":"none","read_only":true,"approve_only":false,"projects":[],"binding_generation":0,"on_behalf_of":"service:example-reader"}`},
		{"a result entry's", oauthwire.Claims{Person: person, ProjectScope: "results", Projects: []string{"INFRA"}}, []string{"results"},
			`{"scope":"results","read_only":false,"approve_only":false,"projects":["INFRA"],"binding_generation":0,"on_behalf_of":"person:ada@example.com"}`},
		{"a deploy entry's", oauthwire.Claims{Service: "example-workflow", ProjectScope: "deploys"}, []string{"deploys"},
			`{"scope":"deploys","read_only":false,"approve_only":false,"projects":[],"binding_generation":0,"on_behalf_of":"service:example-workflow"}`},
		{"a person's pod", oauthwire.Claims{Person: person, ProjectScope: "person", PersonPod: true}, nil,
			`{"scope":"person","read_only":false,"approve_only":false,"projects":[],"owner":"theorem-session","binding_generation":0,"on_behalf_of":"person:ada@example.com"}`},
		{"an owner with a generation", oauthwire.Claims{Person: person, ProjectScope: "named", Projects: []string{"INFRA"}, Owner: "example-session", BindingGeneration: 1<<53 - 1}, nil,
			`{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"owner":"example-session","binding_generation":9007199254740991,"on_behalf_of":"person:ada@example.com"}`},
		{"a Legion role's own", oauthwire.Claims{Person: person, ProjectScope: "named", Projects: []string{"INFRA"}, LegionOwner: "legion-infra"}, nil,
			`{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"owner":"legion-infra","binding_generation":0,"on_behalf_of":"person:ada@example.com"}`},
		{"a Legion role's that its daemon asked for", oauthwire.Claims{Person: person, ProjectScope: "delegated", Projects: []string{"INFRA"}, LegionOwner: "legion-infra"}, nil,
			`{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"owner":"legion-infra","binding_generation":0,"on_behalf_of":"person:ada@example.com"}`},
		{"a full member's", oauthwire.Claims{Person: person, ProjectScope: "named", Projects: []string{"INFRA"}, Member: "full"}, nil,
			`{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"binding_generation":0,"on_behalf_of":"person:ada@example.com","member":"full"}`},
		{"a limited member's, narrowed to read", oauthwire.Claims{Person: person, ProjectScope: "read-named", Projects: []string{"INFRA"}, Member: "limited"}, []string{"read"},
			`{"scope":"named","read_only":true,"approve_only":false,"projects":["INFRA"],"binding_generation":0,"on_behalf_of":"person:ada@example.com","member":"limited"}`},
		{"a program's that asks for the word", oauthwire.Claims{Service: "example-fleet", ProjectScope: "person", Member: "full"}, nil,
			`{"scope":"person","read_only":false,"approve_only":false,"projects":[],"binding_generation":0,"on_behalf_of":"service:example-fleet","member":"full"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			authority, err := oauthwire.Authority(row.claims, row.scopes)
			if err != nil || string(authority) != row.want {
				t.Fatalf("Authority = %s, %v, want %s", authority, err, row.want)
			}
			read, err := native.DecodeTokenAnswer(authority)
			if err != nil {
				t.Errorf("a client refuses %s: %v", authority, err)
			}
			if stated, err := oauthwire.StatedRights(row.claims, row.scopes); err != nil || !reflect.DeepEqual(stated, read) {
				t.Errorf("StatedRights = %+v, %v, and a client reads %+v", stated, err, read)
			}
		})
	}
}

func TestAnAuthorityOutsideTheFormIsRefused(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		claims oauthwire.Claims
		scopes []string
	}{
		"a machine login's own":                        {oauthwire.Claims{Operator: "ada@example.com"}, []string{"machine"}},
		"an owner out of its form":                     {oauthwire.Claims{Person: "ada@example.com", ProjectScope: "named", Owner: "Example.Session", BindingGeneration: 1}, nil},
		"a negative generation":                        {oauthwire.Claims{Person: "ada@example.com", ProjectScope: "named", BindingGeneration: -1}, nil},
		"projects that are no list":                    {oauthwire.Claims{Person: "ada@example.com", ProjectScope: "public", Projects: []string{"PRIVB", "PRIVA"}}, nil},
		"a word of Dispatch's own":                     {oauthwire.Claims{Person: "ada@example.com", ProjectScope: "named", Member: "restricted"}, nil},
		"a full member whose name is no visible ASCII": {oauthwire.Claims{Person: "ad\u00e9@example.com", ProjectScope: "named", Member: "full"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			if authority, err := oauthwire.Authority(row.claims, row.scopes); err == nil {
				t.Errorf("Authority = %s, want an error", authority)
			}
			if rights, err := oauthwire.StatedRights(row.claims, row.scopes); err == nil || rights.StoresOwnSends() {
				t.Errorf("StatedRights = %+v, %v, want an error and no right", rights, err)
			}
		})
	}
}

func TestAnAuthorityNamesNobodyInItsRefusal(t *testing.T) {
	t.Parallel()
	const name = "ada.of.the.long.name"
	for what, claims := range map[string]oauthwire.Claims{
		"a person past the bound":           {Person: strings.Repeat(name, 30) + "@example.com", ProjectScope: "person"},
		"a person outside visible ASCII":    {Person: name + "\u00e9@example.com", ProjectScope: "person"},
		"a service with a space":            {Service: name + " job", ProjectScope: "named"},
		"a sign-in whose name has a return": {Person: name, CredentialID: "sign-in\r1", ProjectScope: "consented"},
	} {
		authority, err := oauthwire.Authority(claims, nil)
		if err == nil || strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "on_behalf_of") {
			t.Errorf("%s: Authority = %s, %v, want an error that says which member is wrong and not what it holds", what, authority, err)
		}
	}
}
