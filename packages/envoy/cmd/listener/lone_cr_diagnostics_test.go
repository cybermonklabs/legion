package main

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/lonecr"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestDeliveryModeDiagnosticPreparesOnlyItsTitle(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name, title, shown string
	}{
		{"ordinary", "planner alpha beta", "planner alpha beta"},
		{"lf", "planner alpha\nbeta", "planner alpha\nbeta"},
		{"crlf", "planner alpha\r\nbeta", "planner alpha\r\nbeta"},
		{"literal backslash r", `planner alpha\rbeta`, `planner alpha\rbeta`},
		{"leading", "\rplanner alpha beta", "\nplanner alpha beta"},
		{"interior", "planner alpha\rbeta", "planner alpha\nbeta"},
		{"trailing", "planner alpha beta\r", "planner alpha beta\n"},
		{"mixed", "planner alpha\r\nbeta\rgamma", "planner alpha\r\nbeta\ngamma"},
	} {
		t.Run(form.name, func(t *testing.T) {
			const id = "session-mode-target"
			live := session.SessionEntry{Title: form.title, Capabilities: []string{"btw"}}
			known := session.KnownSession{Title: form.title, Capabilities: []string{"btw"}}
			for _, reader := range []struct {
				name string
				read func(string) forwardVerdict
			}{
				{"live", func(payload string) forwardVerdict { return deliveryModeVerdict(id, live, payload) }},
				{"known", func(payload string) forwardVerdict { return stoppedDeliveryModeVerdict(id, known, payload) }},
			} {
				t.Run(reader.name, func(t *testing.T) {
					for _, branch := range []struct {
						name, payload, mode, words string
						kind                       forwardVerdictKind
					}{
						{"unreadable", `{"delivery":{"mode":false}}`, "", "sent a delivery mode that cannot be read unambiguously", forwardModeUnreadable},
						{"unadvertised", `{"delivery":{"mode":"steer"}}`, "steer", "does not advertise steer", forwardModeUnadvertised},
					} {
						t.Run(branch.name, func(t *testing.T) {
							got := reader.read(branch.payload)
							if got.kind != branch.kind || got.mode != branch.mode {
								t.Fatal("title preparation changed the delivery verdict or mode")
							}
							if got.refusal != fmt.Sprintf("session %s (%s) %s", id, form.shown, branch.words) {
								t.Fatal("native refusal did not prepare only its title component")
							}
						})
					}
					if got := reader.read(`{"delivery":{"mode":"btw"}}`); got.kind != forwardAllowed || got.refusal != "" {
						t.Fatal("title preparation changed a supported delivery")
					}
				})
			}
			if live.Title != form.title || known.Title != form.title {
				t.Fatal("diagnostic preparation changed the live or known-session record")
			}
		})
	}
}

func TestRoleHolderDiagnosticKeepsTypedIdentity(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name, holder, shown string
	}{
		{"ordinary", "holder-alpha-beta", "holder-alpha-beta"},
		{"lf", "holder-alpha\nbeta", "holder-alpha\nbeta"},
		{"crlf", "holder-alpha\r\nbeta", "holder-alpha\r\nbeta"},
		{"literal backslash r", `holder-alpha\rbeta`, `holder-alpha\rbeta`},
		{"leading", "\rholder-alpha-beta", lonecr.LoneCRWords},
		{"interior", "holder-alpha\rbeta", lonecr.LoneCRWords},
		{"trailing", "holder-alpha-beta\r", lonecr.LoneCRWords},
		{"mixed", "holder-alpha\r\nbeta\rgamma", lonecr.LoneCRWords},
	} {
		t.Run(form.name, func(t *testing.T) {
			for _, seen := range []int64{0, 17} {
				result := roles.Resolution{
					State: roles.Lapsed, Holder: form.holder, HolderState: session.Gone,
					LastSeen: seen, ClaimRevision: 42, HolderClientInstanceID: "client-instance",
					HolderHandedBack: true,
				}
				got := roleHolderRefusal("planner", result)
				released := false
				want := listenerwire.RoleRefusal{
					Reason: roles.Lapsed, Holder: form.holder, HolderState: session.Gone,
					ClaimRevision: 42, ClientInstanceID: "client-instance", HandedBack: true,
					ClaimReleased: &released,
				}
				lastSeen := " (last seen unavailable)"
				if seen != 0 {
					want.LastSeen = &seen
					lastSeen = " (last seen 17)"
				}
				want.Error = "role planner holder " + form.shown + " lapsed; claim retained" + lastSeen
				if !reflect.DeepEqual(got, want) {
					t.Fatal("holder diagnostic changed typed identity or did not protect the whole holder")
				}
			}
		})
	}
	if got := roleHolderRefusal("planner", roles.Resolution{State: roles.Unclaimed}); got.Error != "no holder for role planner" || got.Holder != "" {
		t.Fatal("an unclaimed role acquired a holder or changed its diagnostic")
	}
}
