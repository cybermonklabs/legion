package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

// feedPage follows the events feed as the web app does: it keeps the id of the last event that it got, and subscribes
// again from there when its subscription ends.
type feedPage struct {
	client  *socketClient
	cursor  int64
	frames  [][]byte
	events  []feedEvent
	ends    int
	rereads int
}

func (page *feedPage) subscribe(t *testing.T, since *int64) {
	t.Helper()
	sendEventsSubscribe(t, page.client, "events", since)
	if since != nil {
		page.cursor = *since
	}
	page.step(t)
}

// step takes one frame, and with the end of a subscription also the start of the next.
func (page *feedPage) step(t *testing.T) {
	t.Helper()
	arrived := horizontest.WaitInProcess(t, "the next frame of the page", page.client.arrival(), page.client.database)
	if arrived.ended {
		t.Fatalf("the page's socket ended: %v", arrived.err)
	}
	page.frames = append(page.frames, arrived.data)
	switch frame := decodeSocketFrame(t, arrived.data).(type) {
	case LiveEventsStart:
		if !frame.ReplayComplete {
			page.rereads++
		}
		if page.cursor == 0 {
			since, err := strconv.ParseInt(frame.Since, 10, 64)
			if err != nil {
				t.Fatalf("%q is no event id: %v", frame.Since, err)
			}
			page.cursor = since
		}
	case LiveEventFrame:
		var event feedEvent
		if err := json.Unmarshal(frame.Event, &event); err != nil {
			t.Fatalf("decode the event of %+v: %v", frame, err)
		}
		page.events = append(page.events, event)
		page.cursor = event.ID
	case LiveEnded:
		if frame.Reason != liveEndedBehind {
			t.Fatalf("the subscription ended as %q, want %q", frame.Reason, liveEndedBehind)
		}
		page.ends++
		page.subscribe(t, &page.cursor)
	default:
		t.Fatalf("unexpected frame of the events feed: %+v", frame)
	}
}

func (page *feedPage) through(t *testing.T, last int64) []int64 {
	t.Helper()
	for page.cursor < last {
		page.step(t)
	}
	ids := make([]int64, len(page.events))
	for index, event := range page.events {
		ids[index] = event.ID
	}
	return ids
}

func (page *feedPage) forget() {
	page.frames, page.events, page.ends, page.rereads = nil, nil, 0, 0
}

func openFeedPage(t *testing.T, rig *liveSocketRig, login string) *feedPage {
	t.Helper()
	return &feedPage{client: rig.dialBuild(t, "dev", asUser(login))}
}

type lostProjectRig struct {
	*liveSocketRig
	fake          *clocktest.Fake
	public, vault string
}

func newLostProjectRig(t *testing.T, noticeLost bool) *lostProjectRig {
	t.Helper()
	database := storetest.Open(t)
	seedPeople(t, database, "alice", "bob", "carol", "dave")
	fake := clocktest.New(time.Now())
	var hub *pglisten.Hub
	listening := make(chan struct{}, 1)
	if !noticeLost {
		notices := newNoticeHub(database)
		notices.hub.OnConnected(func() { signalOnce(listening) })
		notices.run(t)
		hub = notices.hub
	}
	rig := &lostProjectRig{fake: fake, liveSocketRig: newLiveSocketRig(t, testServerOptions{
		store: database, notices: hub, clock: fake, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)}
	if !noticeLost {
		testwait.Receive(t, "the server to hear the notices", listening)
	}
	rig.public, rig.vault = createPlainIssue(t, rig.handler, "OPEN"), createPlainIssue(t, rig.handler, "VAULT")
	return rig
}

func (rig *lostProjectRig) write(t *testing.T, what string, change func(tx pgx.Tx, broker *events.Broker, by model.Actor) error) {
	t.Helper()
	accessWrite(t, rig.database, what, func(tx pgx.Tx) error {
		return change(tx, rig.served.deps.Events, model.Actor{Kind: "user", ID: "alice"})
	})
}

func (rig *lostProjectRig) hideVault(t *testing.T) {
	t.Helper()
	rig.write(t, "make VAULT private", func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
		_, _, err := access.SetVisibility(t.Context(), tx, broker, "VAULT", model.ProjectPrivate, by, noWaitRestriction)
		return err
	})
}

func TestARemovedMembersFeedNamesNothingOfTheProject(t *testing.T) {
	t.Parallel()
	const name = "Zebraquill"
	for _, way := range []string{"live", "in a replay", "with the notice lost"} {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			replayed := way == "in a replay"
			rig := newLostProjectRig(t, way == "with the notice lost")
			rig.hideVault(t)
			seedMember(t, rig.database, rig.served.deps, "bob", "full", "VAULT")
			page := openFeedPage(t, rig.liveSocketRig, "bob")
			if !replayed {
				page.subscribe(t, nil)
				page.through(t, seedEvents(t, rig.database, rig.vault, 1, 0))
				page.forget()
			}
			since := eventHead(t, rig.database)

			rig.write(t, "take bob off VAULT", func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
				_, _, err := access.RemovePrincipal(t.Context(), tx, broker, "VAULT", access.PrincipalPerson, "bob", by)
				return err
			})
			seedEvents(t, rig.database, rig.vault, 1, 0)
			requireTaken(t, "rename VAULT", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/projects/VAULT",
				map[string]string{"name": name}, "alice"), http.StatusOK)
			last := seedEvents(t, rig.database, rig.public, 1, 0)
			var withheld []string
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select array(select type from events where id > $1 and id < $2 order by id)
			`, since, last).Scan(&withheld); err != nil {
				t.Fatal(err)
			}
			if want := []string{"project.access_changed", "seeded", "project.updated"}; !slices.Equal(withheld, want) {
				t.Fatalf("the events of VAULT after the removal = %v, want %v", withheld, want)
			}

			if replayed {
				page.subscribe(t, &since)
			}
			if got := page.through(t, last); !slices.Equal(got, []int64{last}) {
				t.Errorf("bob's page got the events %v, want %d of OPEN alone", got, last)
			}
			for _, frame := range page.frames {
				if bytes.Contains(frame, []byte("VAULT")) || bytes.Contains(frame, []byte(name)) {
					t.Errorf("a frame after the removal names the project: %s", frame)
				}
			}
			if ends := map[bool]int{false: 1, true: 0}[replayed]; page.ends != ends || page.rereads != 1 {
				t.Errorf("bob's subscription ended %d times and told the page %d times to read again, want %d and 1", page.ends, page.rereads, ends)
			}
		})
	}
}

func TestALostProjectTellsThePageToReadAgain(t *testing.T) {
	t.Parallel()
	crew := func(members ...string) func(*testing.T, *lostProjectRig) {
		return func(t *testing.T, rig *lostProjectRig) {
			rig.write(t, "write the group crew", func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
				_, _, err := access.PutGroup(t.Context(), tx, broker, "crew", "alice", members, by)
				return err
			})
		}
	}
	listed := func(kind, principal string) func(*testing.T, *lostProjectRig) {
		return func(t *testing.T, rig *lostProjectRig) {
			rig.write(t, "list "+principal+" on VAULT", func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
				_, _, err := access.AddPrincipal(t.Context(), tx, broker, "VAULT", kind, principal, by)
				return err
			})
		}
	}
	unlisted := func(kind, principal string) func(*testing.T, *lostProjectRig) {
		return func(t *testing.T, rig *lostProjectRig) {
			rig.write(t, "take "+principal+" off VAULT", func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
				_, _, err := access.RemovePrincipal(t.Context(), tx, broker, "VAULT", kind, principal, by)
				return err
			})
		}
	}
	owner := func(login string) func(*testing.T, *lostProjectRig) {
		return func(t *testing.T, rig *lostProjectRig) {
			rig.write(t, "give VAULT to "+login, func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
				_, _, err := access.SetOwner(t.Context(), tx, broker, "VAULT", login, by)
				return err
			})
		}
	}
	hidden := func(t *testing.T, rig *lostProjectRig) { rig.hideVault(t) }
	for _, tc := range []struct {
		name     string
		seen     []func(*testing.T, *lostProjectRig)
		lost     func(*testing.T, *lostProjectRig)
		group    bool
		everyone bool
	}{
		{name: "a person taken off the list", seen: []func(*testing.T, *lostProjectRig){hidden, listed(access.PrincipalPerson, "bob")},
			lost: unlisted(access.PrincipalPerson, "bob")},
		{name: "a group taken off the list", seen: []func(*testing.T, *lostProjectRig){hidden, crew("bob"), listed(access.PrincipalGroup, "crew")},
			lost: unlisted(access.PrincipalGroup, "crew")},
		{name: "a member taken out of the group", seen: []func(*testing.T, *lostProjectRig){hidden, crew("bob"), listed(access.PrincipalGroup, "crew")},
			lost: crew(), group: true},
		{name: "the group deleted", seen: []func(*testing.T, *lostProjectRig){hidden, crew("bob"), listed(access.PrincipalGroup, "crew")},
			lost: func(t *testing.T, rig *lostProjectRig) {
				rig.write(t, "delete the group crew", func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
					_, err := access.DeleteGroup(t.Context(), tx, broker, "crew", by)
					return err
				})
			}, group: true},
		{name: "a new owner", seen: []func(*testing.T, *lostProjectRig){owner("bob"), hidden}, lost: owner("alice")},
		{name: "the project made private", lost: hidden, everyone: true},
		{name: "the person made a limited member", lost: func(t *testing.T, rig *lostProjectRig) {
			rig.write(t, "make bob a limited member", func(tx pgx.Tx, _ *events.Broker, _ model.Actor) error {
				_, err := access.SetMemberKind(t.Context(), tx, "bob", model.MemberRestricted, noWaitRestriction)
				return err
			})
		}},
	} {
		prepared := func(t *testing.T, noticeLost bool) *lostProjectRig {
			t.Helper()
			rig := newLostProjectRig(t, noticeLost)
			seedMember(t, rig.database, rig.served.deps, "bob", "full", "OPEN")
			seedMember(t, rig.database, rig.served.deps, "carol", "restricted", "OPEN")
			seedMember(t, rig.database, rig.served.deps, "dave", "full", "OPEN")
			for _, prepare := range tc.seen {
				prepare(t, rig)
			}
			return rig
		}
		for name, noticeLost := range map[string]bool{"while the page is open": false, "found by the check alone": true} {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				rig := prepared(t, noticeLost)
				// The relay reads the access event too. Held, it leaves the change to the notice or to the check.
				var held atomic.Bool
				resumed := make(chan struct{})
				resume := sync.OnceFunc(func() { close(resumed) })
				defer resume()
				rig.served.eventRelay.aroundPage = func() func() {
					if held.Load() {
						<-resumed
					}
					return nil
				}
				reader, outsider := openFeedPage(t, rig.liveSocketRig, "bob"), openFeedPage(t, rig.liveSocketRig, "carol")
				first := eventHead(t, rig.database)
				for _, page := range []*feedPage{reader, outsider} {
					page.subscribe(t, nil)
				}
				before := seedEvents(t, rig.database, rig.public, 1, 0)
				for _, page := range []*feedPage{reader, outsider} {
					if got := page.through(t, before); !slices.Equal(got, []int64{before}) {
						t.Fatalf("a page got the events %v after %d, want %d", got, first, before)
					}
					page.forget()
				}
				held.Store(true)
				tc.lost(t, rig)
				if noticeLost {
					passAccessRefresh(t, rig.fake)
				}
				reader.step(t)
				if reader.ends != 1 || reader.rereads != 1 {
					t.Fatalf("with no event to read, bob's subscription ended %d times and told the page %d times to read again, want once each",
						reader.ends, reader.rereads)
				}
				resume()
				last := seedEvents(t, rig.database, rig.public, 1, 0)
				reader.through(t, last)
				outsider.through(t, last)
				if reader.ends != 1 || reader.rereads != 1 {
					t.Errorf("bob's subscription ended %d times and told the page %d times to read again, want once each", reader.ends, reader.rereads)
				}
				if outsider.ends != 0 || len(outsider.frames) != len(outsider.events) {
					t.Errorf("the subscription of carol, who never saw VAULT, ended %d times, want it kept", outsider.ends)
				}
			})
		}
		t.Run(tc.name+"/while the page is away", func(t *testing.T) {
			t.Parallel()
			rig := prepared(t, false)
			since := eventHead(t, rig.database)
			tc.lost(t, rig)
			last := seedEvents(t, rig.database, rig.public, 1, 0)
			for login, readsAgain := range map[string]bool{"bob": true, "carol": true, "dave": tc.group || tc.everyone, "alice": tc.group} {
				page := openFeedPage(t, rig.liveSocketRig, login)
				page.subscribe(t, &since)
				page.through(t, last)
				if page.ends != 0 || page.rereads != map[bool]int{true: 1}[readsAgain] {
					t.Errorf("%s's subscription ended %d times and told the page %d times to read again, want no end and to read again: %t",
						login, page.ends, page.rereads, readsAgain)
				}
			}
		})
	}
	t.Run("a project whose creation the server did not hear of", func(t *testing.T) {
		t.Parallel()
		rig := newLostProjectRig(t, true)
		page := openFeedPage(t, rig.liveSocketRig, "bob")
		page.subscribe(t, nil)
		later := createPlainIssue(t, rig.handler, "LATER")
		page.through(t, seedEvents(t, rig.database, later, 1, 0))
		page.forget()
		rig.write(t, "make LATER private", func(tx pgx.Tx, broker *events.Broker, by model.Actor) error {
			_, _, err := access.SetVisibility(t.Context(), tx, broker, "LATER", model.ProjectPrivate, by, noWaitRestriction)
			return err
		})
		page.through(t, seedEvents(t, rig.database, rig.public, 1, 0))
		if page.ends != 1 || page.rereads != 1 {
			t.Errorf("the subscription ended %d times and told the page %d times to read again, want once each", page.ends, page.rereads)
		}
	})
}
