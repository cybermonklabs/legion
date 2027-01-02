package access

import (
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func TestGrantCovers(t *testing.T) {
	t.Parallel()
	sid := uuid.New()
	ana, bo := event.Person("ana@example.com"), event.Person("bo@example.com")
	relayed := ana
	relayed.Via = "dispatch"
	people := Grant{Endpoint: EndpointListener, Actors: []string{"person:*"}}
	for _, tc := range []struct {
		name     string
		grant    Grant
		endpoint Endpoint
		actor    event.Actor
		want     bool
	}{
		{"any person on its endpoint", people, EndpointListener, ana, true},
		{"a listener grant presented on stdio", people, EndpointStdio, ana, false},
		{"a person grant naming a session", people, EndpointListener, event.SessionActor(sid), false},
		{"a person grant naming a service", people, EndpointListener, event.Service("daemon"), false},
		{"an actor already relayed", people, EndpointListener, relayed, false},
		{"the exact person", Grant{Endpoint: EndpointListener, Actors: []string{ana.String()}}, EndpointListener, ana, true},
		{"another person than the exact one", Grant{Endpoint: EndpointListener, Actors: []string{ana.String()}}, EndpointListener, bo, false},
		{"any session", Grant{Endpoint: EndpointListener, Actors: []string{"session:*"}}, EndpointListener, event.SessionActor(sid), true},
		{"a session grant naming a person", Grant{Endpoint: EndpointListener, Actors: []string{"session:*"}}, EndpointListener, ana, false},
		{"no grant", Grant{}, EndpointListener, ana, false},
		{"no grant on stdio", Grant{}, EndpointStdio, ana, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.grant.Covers(tc.endpoint, tc.actor); got != tc.want {
				t.Errorf("%+v covers %s on %s: %v, want %v", tc.grant, tc.actor, tc.endpoint, got, tc.want)
			}
		})
	}
}

func TestGrantCheck(t *testing.T) {
	t.Parallel()
	dispatch := event.Service("dispatch")
	for _, tc := range []struct {
		name   string
		holder event.Actor
		grant  Grant
		want   string
	}{
		{"no grant", event.Person("ana@example.com"), Grant{}, ""},
		{"a service on the listener", dispatch, Grant{Endpoint: EndpointListener, Actors: []string{"person:*", "session:*", "person:ana@example.com", "session:" + uuid.NewString()}}, ""},
		{"a person", event.Person("ana@example.com"), Grant{Endpoint: EndpointListener, Actors: []string{"person:*"}}, "only a service"},
		{"the migration marker", event.Service("unrecorded"), Grant{Endpoint: EndpointListener, Actors: []string{"person:*"}}, "reserved"},
		{"the stdio endpoint", dispatch, Grant{Endpoint: EndpointStdio, Actors: []string{"person:*"}}, "stdio"},
		{"no endpoint", dispatch, Grant{Actors: []string{"person:*"}}, "endpoint"},
		{"a service pattern", dispatch, Grant{Endpoint: EndpointListener, Actors: []string{"service:*"}}, "service:*"},
		{"an exact service", dispatch, Grant{Endpoint: EndpointListener, Actors: []string{"service:daemon"}}, "service:daemon"},
		{"an invalid person", dispatch, Grant{Endpoint: EndpointListener, Actors: []string{"person:Ana"}}, "person:Ana"},
		{"an invalid session", dispatch, Grant{Endpoint: EndpointListener, Actors: []string{"session:1"}}, "session:1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.grant.Check(tc.holder)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("%+v held by %s: %v, want %q", tc.grant, tc.holder, err, tc.want)
			}
		})
	}
}
