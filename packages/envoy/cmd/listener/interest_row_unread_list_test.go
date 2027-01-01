package main

import (
	"net/http"
	"slices"
	"testing"
	"time"
)

func TestAnInterestRowWithholdsItsTimeWhileThePrivateListIsUnread(t *testing.T) {
	t.Parallel()
	const target = "ses_snapshot_unread_list"
	for _, view := range []struct{ name, path string }{
		{"interest_list", "/v1/interests/"},
		{"interest_row", "/v1/interests/" + target},
	} {
		t.Run(view.name, func(t *testing.T) {
			t.Parallel()
			rig, blind, _ := newPrivateOutageRig(t)
			reader := rig.namedToken(privIntruder, "PUB")
			requireStatus(t, rig.subscribe(t, reader, privIntruder), http.StatusOK, "the reader's registration")
			rig.makePrivate(t, "PRIV")
			requireStatus(t, oneRegistrations["PRIV"].register(t, rig, target, sharedRegistrationTopic), http.StatusOK, "the registration under PRIV")
			written := storedInterestRow(t, rig, target).UpdatedAt
			rig.harness.sessionClock.Advance(time.Minute)
			requireStatus(t, oneRegistrations["PUB"].register(t, rig, target, sharedRegistrationTopic), http.StatusOK, "the later registration under PUB")
			entry, err := rig.deps.sessions.Get(target)
			if err != nil || written == 0 || storedInterestRow(t, rig, target).UpdatedAt != written || !slices.Equal(entry.Projects, []string{"PUB"}) || entry.UpdatedAt <= written {
				t.Fatalf("the registration reads %v at %d (%v) over a row of %d, want PUB over the older row of PRIV", entry.Projects, entry.UpdatedAt, err, written)
			}
			blind()
			answer := rig.call(t, http.MethodGet, reader, view.path, "")
			requireStatus(t, answer, http.StatusOK, "GET "+view.path+" while the private list is unread")
			if got := readAnsweredTimes(t, answer, target); got.LastSeen != entry.UpdatedAt || got.UpdatedAt != 0 {
				t.Errorf("GET %s answered last_seen %d and updated_at %d while the private list is unread; want %d and 0 (the registration under PRIV wrote the row at %d)",
					view.path, got.LastSeen, got.UpdatedAt, entry.UpdatedAt, written)
			}
		})
	}
}
