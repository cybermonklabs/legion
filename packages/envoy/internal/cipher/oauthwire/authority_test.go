package oauthwire_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestTheAuthorityOfEachKindOfToken(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		claims oauthwire.Claims
		scopes []string
		want   string
	}{
		{"named", oauthwire.Claims{ProjectScope: "named", Projects: []string{"INFRA"}}, nil,
			`{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"binding_generation":0}`},
		{"named with no project", oauthwire.Claims{ProjectScope: "named", Projects: []string{}}, nil,
			`{"scope":"named","read_only":false,"approve_only":false,"projects":[],"binding_generation":0}`},
		{"a Legion daemon's own", oauthwire.Claims{ProjectScope: "named", Projects: []string{"INFRA"}}, []string{"legion-status"},
			`{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"binding_generation":0}`},
		{"public", oauthwire.Claims{ProjectScope: "public", Projects: []string{"PRIVA", "PRIVB"}}, nil,
			`{"scope":"public","read_only":false,"approve_only":false,"projects":["PRIVA","PRIVB"],"binding_generation":0}`},
		{"a person's that may approve", oauthwire.Claims{ProjectScope: "person"}, []string{"person", "approve"},
			`{"scope":"person","read_only":false,"approve_only":false,"projects":[],"binding_generation":0}`},
		{"approve alone", oauthwire.Claims{ProjectScope: "person"}, []string{"approve"},
			`{"scope":"person","read_only":false,"approve_only":true,"projects":[],"binding_generation":0}`},
		{"consented", oauthwire.Claims{ProjectScope: "consented", Projects: []string{"INFRA"}}, []string{"person"},
			`{"scope":"person","read_only":false,"approve_only":false,"projects":["INFRA"],"binding_generation":0}`},
		{"named, narrowed to read", oauthwire.Claims{ProjectScope: "read-named", Projects: []string{"INFRA"}}, []string{"read"},
			`{"scope":"named","read_only":true,"approve_only":false,"projects":["INFRA"],"binding_generation":0}`},
		{"a person's, narrowed to read", oauthwire.Claims{ProjectScope: "read-person"}, []string{"read", "person"},
			`{"scope":"person","read_only":true,"approve_only":false,"projects":[],"binding_generation":0}`},
		{"a read entry's", oauthwire.Claims{ProjectScope: "none"}, []string{"read"},
			`{"scope":"none","read_only":true,"approve_only":false,"projects":[],"binding_generation":0}`},
		{"a result entry's", oauthwire.Claims{ProjectScope: "results", Projects: []string{"INFRA"}}, []string{"results"},
			`{"scope":"results","read_only":false,"approve_only":false,"projects":["INFRA"],"binding_generation":0}`},
		{"a deploy entry's", oauthwire.Claims{ProjectScope: "deploys"}, []string{"deploys"},
			`{"scope":"deploys","read_only":false,"approve_only":false,"projects":[],"binding_generation":0}`},
		{"a person's pod", oauthwire.Claims{ProjectScope: "person", PersonPod: true}, nil,
			`{"scope":"person","read_only":false,"approve_only":false,"projects":[],"owner":"theorem-session","binding_generation":0}`},
		{"an actor", oauthwire.Claims{ProjectScope: "named", Projects: []string{"INFRA"}, ActorUID: "actor-uid", Owner: "example-session", BindingGeneration: 1<<53 - 1}, nil,
			`{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"owner":"example-session","binding_generation":9007199254740991}`},
		{"a Legion role's own", oauthwire.Claims{ProjectScope: "named", Projects: []string{"INFRA"}, LegionOwner: "legion-infra"}, nil,
			`{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"owner":"legion-infra","binding_generation":0}`},
		{"a Legion role's that its daemon asked for", oauthwire.Claims{ProjectScope: "delegated", Projects: []string{"INFRA"}, LegionOwner: "legion-infra"}, nil,
			`{"scope":"named","read_only":false,"approve_only":false,"projects":["INFRA"],"owner":"legion-infra","binding_generation":0}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			authority, err := oauthwire.Authority(row.claims, row.scopes)
			if err != nil || string(authority) != row.want {
				t.Fatalf("Authority = %s, %v, want %s", authority, err, row.want)
			}
			if _, err := native.DecodeTokenAnswer(authority); err != nil {
				t.Errorf("a client refuses %s: %v", authority, err)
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
		"a machine login's own":     {oauthwire.Claims{Operator: "ada@example.com"}, []string{"machine"}},
		"an owner out of its form":  {oauthwire.Claims{ProjectScope: "named", ActorUID: "actor-uid", Owner: "Example.Session", BindingGeneration: 1}, nil},
		"a negative generation":     {oauthwire.Claims{ProjectScope: "named", BindingGeneration: -1}, nil},
		"projects that are no list": {oauthwire.Claims{ProjectScope: "public", Projects: []string{"PRIVB", "PRIVA"}}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			if authority, err := oauthwire.Authority(row.claims, row.scopes); err == nil {
				t.Errorf("Authority = %s, want an error", authority)
			}
		})
	}
}
