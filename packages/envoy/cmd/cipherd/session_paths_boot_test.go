package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
)

func TestTheStartRefusesSessionPathSettingsThatDoNotGoTogether(t *testing.T) {
	t.Parallel()
	const profiles, named, first, install = "BROKER_NATS_SESSION_PROFILES", "BROKER_NATS_NATIVE_SESSIONS",
		"BROKER_NATS_NEW_SESSION_PATH", "BROKER_NATS_NATIVE_INSTALL"
	one := []string{"ses_a"}
	for _, row := range []struct {
		name    string
		rules   sessionpath.Rules
		install string
		names   []string
	}{
		{"nothing set", sessionpath.Rules{}, "", nil},
		{"offered to every session", sessionpath.Rules{Offer: sessionpath.Offered}, "x 1.2", nil},
		{"offered to one session", sessionpath.Rules{Offer: sessionpath.Offered, OfferedTo: one}, "x 1.2", nil},
		{"offered, and new sessions get it", sessionpath.Rules{Offer: sessionpath.Offered, NewSessions: sessionpath.Native}, "x 1.2", nil},
		{"new sessions get legacy by name", sessionpath.Rules{NewSessions: sessionpath.Legacy}, "", nil},
		{"offered with no install line", sessionpath.Rules{Offer: sessionpath.Offered}, "", []string{profiles, install}},
		{"new sessions get what is not offered", sessionpath.Rules{NewSessions: sessionpath.Native}, "", []string{first}},
		{"new sessions get what one session is offered", sessionpath.Rules{Offer: sessionpath.Offered, OfferedTo: one, NewSessions: sessionpath.Native}, "x 1.2", []string{first}},
		{"the same with no install line", sessionpath.Rules{Offer: sessionpath.Offered, OfferedTo: one, NewSessions: sessionpath.Native}, "", []string{profiles, install, first}},
		{"a named session and no offer", sessionpath.Rules{OfferedTo: one}, "", []string{named, profiles}},
		{"a restore, with the settings of afterwards", sessionpath.Rules{Offer: sessionpath.Restoring, OfferedTo: one, NewSessions: sessionpath.Native}, "", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := refuseSessionPathSettings(config.NATSSessionPaths{Rules: row.rules, Install: row.install})
			if (err != nil) != (row.names != nil) {
				t.Fatalf("the settings gave %v, want refused %v", err, row.names != nil)
			}
			for _, name := range row.names {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("the refusal %q does not name %q", err, name)
				}
			}
		})
	}
}

func TestThePathAndTheListOfASignInAreWrittenTogether(t *testing.T) {
	t.Parallel()
	paths := newSessionPaths(nil, "public", config.NATSSessionPaths{}, false, nil)
	if paths.store.Writes == nil || paths.store.Writes != paths.lists.Writes {
		t.Fatalf("the paths go out with the writes in %p and the lists with those in %p, want one place for both", paths.store.Writes, paths.lists.Writes)
	}
}
