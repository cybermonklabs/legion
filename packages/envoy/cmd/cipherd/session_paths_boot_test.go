package main

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/natslayout"
)

func TestTheStartRefusesSessionPathSettingsThatDoNotGoTogether(t *testing.T) {
	t.Parallel()
	const profiles, named, first, install = "BROKER_NATS_SESSION_PROFILES", "BROKER_NATS_NATIVE_SESSIONS",
		"BROKER_NATS_NEW_SESSION_PATH", "BROKER_NATS_NATIVE_INSTALL"
	const kinds, until, from = "BROKER_NATS_OWN_ACCOUNT_KINDS", "@until:2027-01-20T12:00:00Z", "@2027-01-20T12:00:00Z"
	one := []string{"ses_a"}
	type row struct {
		name    string
		rules   sessionpath.Rules
		install string
		granted bool
		kinds   string
		names   []string
	}
	rows := []row{
		{"nothing set", sessionpath.Rules{}, "", false, "", nil},
		{"offered to every session", sessionpath.Rules{Offer: sessionpath.Offered}, "x 1.2", true, "", nil},
		{"offered to one session", sessionpath.Rules{Offer: sessionpath.Offered, OfferedTo: one}, "x 1.2", true, "", nil},
		{"offered, and new sessions get it", sessionpath.Rules{Offer: sessionpath.Offered, NewSessions: sessionpath.Native}, "x 1.2", true, "", nil},
		{"new sessions get legacy by name", sessionpath.Rules{NewSessions: sessionpath.Legacy}, "", false, "", nil},
		{"offered with no grant", sessionpath.Rules{Offer: sessionpath.Offered}, "x 1.2", false, "", []string{profiles}},
		{"offered with no install line", sessionpath.Rules{Offer: sessionpath.Offered}, "", true, "", []string{profiles, install}},
		{"offered with neither", sessionpath.Rules{Offer: sessionpath.Offered}, "", false, "", []string{"no grant", profiles, install}},
		{"new sessions get what is not offered", sessionpath.Rules{NewSessions: sessionpath.Native}, "", true, "", []string{first}},
		{"new sessions get what one session is offered", sessionpath.Rules{Offer: sessionpath.Offered, OfferedTo: one, NewSessions: sessionpath.Native}, "x 1.2", true, "", []string{first}},
		{"a named session and no offer", sessionpath.Rules{OfferedTo: one}, "", true, "", []string{named, profiles}},
		{"a restore, with the settings of afterwards", sessionpath.Rules{Offer: sessionpath.Restoring, OfferedTo: one, NewSessions: sessionpath.Native}, "", false, "", nil},
		{"offered while Dispatch changes over at a moment", sessionpath.Rules{Offer: sessionpath.Offered}, "x 1.2", true, "session dispatch" + from, nil},
		{"offered while a kind that native does not need goes back", sessionpath.Rules{Offer: sessionpath.Offered}, "x 1.2", true, "session dispatch daemon" + until, nil},
		{"offered to one session while Dispatch goes back", sessionpath.Rules{Offer: sessionpath.Offered, OfferedTo: one}, "x 1.2", true, "session dispatch" + until, []string{profiles, kinds, "dispatch" + until}},
		{"a restore while Dispatch goes back", sessionpath.Rules{Offer: sessionpath.Restoring}, "", true, "session dispatch" + until, nil},
	}
	for _, kind := range []string{"dispatch", "listener", "webhook-listener", "edge-listener"} {
		rows = append(rows, row{"offered while " + kind + " goes back", sessionpath.Rules{Offer: sessionpath.Offered}, "x 1.2", true, "session " + kind + until, []string{profiles, kinds, kind + until}},
			row{"not offered while " + kind + " goes back", sessionpath.Rules{}, "", true, "session " + kind + until, nil})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			changing, err := natslayout.ParseKinds(row.kinds)
			if err != nil {
				t.Fatal(err)
			}
			err = refuseSessionPathSettings(config.NATSSessionPaths{Rules: row.rules, Install: row.install}, changing, row.granted)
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
