package main

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storedrowstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var storedRowsNumber = regexp.MustCompile(`777[0-9]{5}`)

type storedRowsSession struct {
	reader   storedrowstest.Reader
	id       string
	person   string
	projects []string
	standIn  *sessionStandIn
}

// TestAnEventThatCopiesARepositoryRowReachesTheSessionsThatReadTheRow sends every event about the open project through
// the outbox to a session of each project's reader. An event that copies one row about a repository reaches a session
// that reads that row, and the batches of the merge bot reach one that sees every project. No frame names a pull
// request that its session does not read.
func TestAnEventThatCopiesARepositoryRowReachesTheSessionsThatReadTheRow(t *testing.T) {
	t.Parallel()
	for name, public := range map[string]bool{"while a project is private": false, "while everything is public": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
			database := migratedDispatchDatabase(t)
			world, err := storedrowstest.Seed(t.Context(), database.Pool, storedrowstest.OpenRepositories)
			if err != nil {
				t.Fatal(err)
			}
			answer := bus.PrivacyAnswerRestricted
			if public {
				answer = bus.PrivacyAnswerOpen
				if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'public'`); err != nil {
					t.Fatal(err)
				}
			}
			if restricted, err := privacyanswer.Required(t.Context(), database.Pool); err != nil || restricted == public {
				t.Fatalf("the database is restricted: %t (%v), want %t", restricted, err, !public)
			}
			serveListenerAccess(t, rig.url, database, withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope)
			useListenerAccess(t, rig, answer)

			stored := storedRowsEvents(t, database)
			topics := storedRowsTopics()
			sessions := []*storedRowsSession{
				{reader: storedrowstest.MemberOfHidden, id: privOwner, person: "carol", projects: []string{storedrowstest.Open, storedrowstest.Hidden}},
				{reader: storedrowstest.Outsider, id: privIntruder, person: "outside@example.com", projects: []string{storedrowstest.Open}},
			}
			for _, session := range sessions {
				session.standIn = startSessionStandIn(t, rig.url, session.id, answerDone)
				token := listenerCredentialToken(t, rig, session.id, session.person, session.projects...)
				requireStatus(t, rig.subscribe(t, token, session.id, topics...), http.StatusOK, "the registration of "+session.id)
			}
			runOutboxThrough(t, rig.harness, database, events.NewBroker(), rig.harness.client, nil)
			testwait.Eventually(t, "the outbox to publish every event of the world", func() bool {
				var left int
				if err := database.Pool.QueryRow(context.Background(), `select count(*) from events where published_at is null`).Scan(&left); err != nil {
					t.Fatal(err)
				}
				return left == 0
			})

			for _, session := range sessions {
				got := map[string]bool{}
				for _, frame := range session.standIn.through(t, rig, session.id) {
					event, found := stored[frame.item.EventID]
					if !found {
						t.Errorf("%s gets the event %s on %s, which is none of the open project", session.reader, frame.item.EventID, frame.item.Topic)
						continue
					}
					got[frame.item.EventID] = true
					for _, named := range storedRowsNumber.FindAll(frame.msg.Data, -1) {
						number, err := strconv.Atoi(string(named))
						if err != nil {
							t.Fatal(err)
						}
						if subject := world.Subject(number); subject != nil && !world.Reads(session.reader, subject, public) {
							t.Errorf("the frame of a %s for %s names %d, %s", event.place, session.reader, number, subject.Kind)
						}
					}
				}
				reached := map[string][2]int{}
				for id, event := range stored {
					want := world.Gets(session.reader, event.place, world.Subject(event.number), public)
					counts := reached[event.place]
					if want {
						counts[0]++
					} else {
						counts[1]++
					}
					reached[event.place] = counts
					if got[id] != want {
						t.Errorf("%s gets the %s about %d, %s: %t, want %t", session.reader, event.place, event.number, world.Subject(event.number).Kind, got[id], want)
					}
				}
				if public || session.reader != storedrowstest.Outsider {
					continue
				}
				for _, place := range storedRowsPlaces() {
					if place != storedrowstest.CheckStates && place != storedrowstest.Steps && reached[place][1] == 0 {
						t.Errorf("control: %s may get every %s, so the test shows nothing of it", session.reader, place)
					}
				}
			}
		})
	}
}

type storedRowsEvent struct {
	place  string
	number int
}

// storedRowsPlaces are the places of the events that stand on the open project or on an issue of it.
func storedRowsPlaces() []string {
	return slices.DeleteFunc(storedrowstest.EventPlaces(), func(place string) bool {
		return strings.HasSuffix(place, " on "+storedrowstest.Hidden)
	})
}

func storedRowsTopics() []string {
	var topics []string
	for _, place := range storedRowsPlaces() {
		var kind, owner string
		if _, err := fmt.Sscanf(place, "%s on %s", &kind, &owner); err != nil {
			panic(err)
		}
		topics = append(topics, contracts.DispatchIssueSubject(storedrowstest.Open, storedrowstest.OpenIssue, kind),
			contracts.DispatchRecordSubject(storedrowstest.Open, storedrowstest.OpenIssue, kind), "notifications.dispatch.project."+storedrowstest.Open+"."+kind)
	}
	slices.Sort(topics)
	return slices.Compact(topics)
}

func storedRowsEvents(t *testing.T, database *dispatchstore.Store) map[string]storedRowsEvent {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), storedrowstest.EventIDsSQL(storedRowsPlaces()...))
	if err != nil {
		t.Fatal(err)
	}
	stored := map[string]storedRowsEvent{}
	var event storedRowsEvent
	var id int64
	if _, err := pgx.ForEachRow(rows, []any{&event.place, &event.number, &id}, func() error {
		stored[fmt.Sprintf("dispatch-%d", id)] = event
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return stored
}

// through reads the session's frames up to a message that is sent to it now.
func (s *sessionStandIn) through(t *testing.T, rig *privateRig, sessionID string) []relayedFrame {
	t.Helper()
	marker := newEnvelope("agent", contracts.LegacyAgentSubject(sessionID), "the last frame")
	publish(t, rig.harness.client, marker)
	var frames []relayedFrame
	for {
		frame := testwait.Receive(t, fmt.Sprintf("the last frame of %s after %d others", sessionID, len(frames)), s.frames)
		if frame.item.EventID == marker.EventID {
			return frames
		}
		frames = append(frames, frame)
	}
}
