package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The independent tester's orders of events for pull request #14615.

const (
	testerNarrow = "notifications.team.tester.one"
	testerWide   = "notifications.team.tester.>"
)

func (r *expiryRig) unfollow(t *testing.T, topic string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	r.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/unsubscribe", strings.NewReader(unsubscribeBody(t, r.sessionID, topic))))
	if recorder.Code/100 != 2 {
		t.Fatalf("UNKNOWN: the unfollow of %s answered %d %s", topic, recorder.Code, recorder.Body.String())
	}
}

// A session follows a narrow topic, mail for it is stored, and the session then follows a wider
// topic and lets go of the narrow one. A follow covers the mail at every moment.
func TestTesterMailUnderAFollowThatAWiderOneReplaced(t *testing.T) {
	t.Parallel()
	replaced := func(t *testing.T) (*expiryRig, uint64) {
		t.Helper()
		rig := newExpiryRig(t, testerNarrow)
		mail := rig.store(t, testerNarrow)
		rig.comeBack(t, expiryReturn{topics: []string{testerWide}, resume: &rig.resume})
		rig.unfollow(t, testerNarrow)
		return rig, mail
	}
	t.Run("the relay still delivers it", func(t *testing.T) {
		t.Parallel()
		rig, mail := replaced(t)
		if got := rig.finish(t, rig.attach(t, answerDone)); got != mail {
			t.Fatalf("the relay delivered %d, want %d", got, mail)
		}
	})
	t.Run("told where the narrow follow stays", func(t *testing.T) {
		t.Parallel()
		rig := newExpiryRig(t, testerNarrow)
		mail := rig.store(t, testerNarrow)
		rig.comeBack(t, expiryReturn{topics: []string{testerWide}, resume: &rig.resume})
		rig.pass(t, walkedAge)
		rig.ageOut(t, mail)
		rig.requireLoss(t, "after the mail expired", expiryReturn{topics: []string{testerWide}, resume: &rig.resume}, mail)
	})
	t.Run("told where the wide follow replaced it", func(t *testing.T) {
		t.Parallel()
		rig, mail := replaced(t)
		rig.pass(t, walkedAge)
		rig.ageOut(t, mail)
		rig.requireLoss(t, "after the mail expired", expiryReturn{topics: []string{testerWide}, resume: &rig.resume}, mail)
	})
}

// Two losses with no message taken between them: the second may be told or left to the first notice. A
// third one, after the session took a message, must be told.
func TestTesterThreeLossesWithAMessageTakenBeforeTheThird(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		first, second string
		together      bool
	}{
		{"of one project", "ACME", "ACME", false},
		{"of two projects", "ACME", "OTHER", false},
		{"of one project, both stored before the first one expired", "ACME", "ACME", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			back := expiryReturn{resume: &rig.resume, confirms: true}
			first, second := rig.storeProjectMail(t, row.first), uint64(0)
			if row.together {
				second = rig.storeProjectMail(t, row.second)
			}
			rig.pass(t, walkedAge)
			rig.ageOut(t, first)
			told := rig.requireLoss(t, "after the first loss", back, first)
			rig.requireNoLoss(t, "at its confirmation", back.confirming(told))
			if !row.together {
				second = rig.storeProjectMail(t, row.second)
				rig.pass(t, walkedAge)
			}
			rig.ageOut(t, second)
			again := rig.comeBack(t, back)
			t.Logf("the second loss has a notice of its own: %t", again.gap)
			rig.requireNoLoss(t, "after the second loss's notice, confirmed", back.confirming(again.key))

			taken := rig.storeProjectMail(t, row.first)
			standIn := rig.attach(t, answerDone)
			if got := rig.finish(t, standIn); got != taken {
				t.Fatalf("UNKNOWN: the session took %d, want %d", got, taken)
			}
			standIn.close()
			rig.relays.setOwned(false)
			rig.awaitSearches(t)
			back.resume = &taken
			third := rig.storeProjectMail(t, row.first)
			rig.pass(t, walkedAge)
			rig.ageOut(t, third)
			told = rig.requireLoss(t, "after the third loss", back, third)
			rig.requireNoLoss(t, "at the third one's confirmation", back.confirming(told))
		})
	}
}

// The relay's frame carries the notice while nobody listens on the session's subject. Afterwards the
// session is told by its next registration, or by a frame that is sent again.
func TestTesterAFrameThatNobodyHearsTellsNoClient(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		confirms bool
	}{{"a client that confirms", true}, {"a client that does not confirm", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t)
			back := expiryReturn{resume: &rig.resume, confirms: row.confirms}
			rig.comeBack(t, back)
			lost := rig.store(t, rig.inbox())
			rig.pass(t, walkedAge)
			rig.ageOut(t, lost)
			rig.store(t, rig.inbox())
			rig.relays.setOwned(true)
			testwait.Eventually(t, "the relay to send its frame", func() bool {
				rig.relays.framesMu.Lock()
				defer rig.relays.framesMu.Unlock()
				return len(rig.relays.frames) > 0
			})
			if row.confirms {
				if !rig.comeBack(t, back).gap {
					t.Fatal("the registration after a frame that nobody heard tells no gap")
				}
				return
			}
			testwait.Eventually(t, "the notice to end as told", func() bool {
				return len(rig.readExpiry(t, rig.sessionID).Reports) == 0
			})
			answered := rig.comeBack(t, back).gap
			resent := rig.attach(t, answerDone).receive(t, 1)[0].msg.Header.Get(bus.RelayHeaderGap) == "true"
			t.Logf("told by the next registration: %t; told by the frame sent again: %t", answered, resent)
			if !answered && !resent {
				t.Fatal("the session is told by neither its next registration nor the frame sent again")
			}
		})
	}
}

// Two whole CI messages under a repository's former name. The table of renames changes, as with a
// listener restarted with another setting, between the walk and the session's answer to the first.
func TestTesterARenameTableThatChangedAfterTheWalk(t *testing.T) {
	t.Parallel()
	const ci = "notifications.github.acme.widgets.ci.>"
	renames, err := ghrename.Parse("acme/widgets=acme/gadgets")
	if err != nil {
		t.Fatalf("UNKNOWN: %v", err)
	}
	for _, row := range []struct {
		name    string
		changes bool
	}{{"the table stays", false}, {"the table changes", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t, ci)
			_, whole := expiryCIMail(t)
			first := rig.storeRaw(t, whole.Topic, marshalListenerEnvelope(t, whole))
			second := rig.storeRaw(t, whole.Topic, marshalListenerEnvelope(t, whole))
			rig.pass(t, walkedAge)
			if owed := expirySequences(rig.readExpiry(t, rig.sessionID).Owed); !slices.Equal(owed, []uint64{first}) {
				t.Fatalf("UNKNOWN: the walk recorded %v, want %d alone", owed, first)
			}
			if row.changes {
				rig.relays.cfg.repositoryRenames = renames
			}
			rig.answered(t, first)
			rig.pass(t, walkedAge)
			rig.ageOut(t, second)
			rig.requireLoss(t, "after the second message expired", expiryReturn{topics: []string{ci}, resume: &rig.resume}, second)
		})
	}
}

// The reference of a CI copy under a follow that takes the reference and not the receipt stored beside
// it. The session sends the resume point that it had before the message.
func TestTesterACIReferenceThatExpires(t *testing.T) {
	t.Parallel()
	reference, receipt := expiryCIMail(t)
	t.Logf("reference on %s, receipt on %s", reference.Topic, receipt.Topic)
	for _, row := range []struct {
		name  string
		topic string
	}{
		{"a follow of the whole CI lane", "notifications.github.acme.widgets.ci.>"},
		{"a follow of one event and action", reference.Topic},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newExpiryRig(t, row.topic)
			rig.storeRaw(t, reference.Topic, marshalListenerEnvelope(t, reference))
			last := rig.storeRaw(t, receipt.Topic, marshalListenerEnvelope(t, receipt))
			rig.pass(t, walkedAge)
			rig.ageOut(t, last)
			back := expiryReturn{topics: []string{row.topic}, resume: &rig.resume, confirms: true}
			if answer := rig.comeBack(t, back); !answer.gap {
				t.Fatalf("the reference expired unread and the session's registration tells no gap: %s", answer.raw)
			}
		})
	}
}

// The walk has recorded the message, and the session lets go of its topic before the message expires.
func TestTesterMailOfATopicThatTheSessionLetGo(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t, testerNarrow)
	mail := rig.store(t, testerNarrow)
	rig.pass(t, walkedAge)
	rig.unfollow(t, testerNarrow)
	rig.pass(t, walkedAge)
	rig.ageOut(t, mail)
	rig.requireNoLoss(t, "after mail of a topic that the session had let go expired", expiryReturn{resume: &rig.resume})
}

// A client that does not confirm reads its whole answer over a real connection and registers again at
// once, as main's plugin does where a registration was asked for during another one.
func TestTesterAnOlderClientThatRegistersAgainAtOnce(t *testing.T) {
	t.Parallel()
	const rounds = 20
	rig := newExpiryRig(t)
	server := httptest.NewServer(rig.mux)
	t.Cleanup(server.Close)
	register := func() bool {
		response, err := server.Client().Post(server.URL+"/v1/interests/subscribe", "application/json",
			strings.NewReader(rig.registration(t, expiryReturn{resume: &rig.resume})))
		if err != nil {
			t.Fatalf("UNKNOWN: register: %v", err)
		}
		defer response.Body.Close()
		var answer struct {
			Delivery struct {
				Gap bool `json:"gap"`
			} `json:"delivery"`
		}
		if err := json.NewDecoder(response.Body).Decode(&answer); err != nil || response.StatusCode != http.StatusOK {
			t.Fatalf("UNKNOWN: the registration answered %d: %v", response.StatusCode, err)
		}
		return answer.Delivery.Gap
	}
	var untold, twice int
	for range rounds {
		lost := rig.store(t, rig.inbox())
		rig.pass(t, walkedAge)
		rig.ageOut(t, lost)
		if !register() {
			untold++
		}
		if register() {
			twice++
		}
		testwait.Eventually(t, "the notice to end as told", func() bool {
			return len(rig.readExpiry(t, rig.sessionID).Reports) == 0
		})
	}
	t.Logf("of %d losses, %d were not told by the first answer and %d were told again by the one right after it", rounds, untold, twice)
	if untold > 0 || twice > 0 {
		t.Fail()
	}
}
