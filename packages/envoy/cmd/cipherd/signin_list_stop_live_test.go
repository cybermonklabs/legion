//go:build unix

package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/signinlist"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/signinends/signinendstest"
)

const (
	notCurrent = "signin_list_not_current"
	stopRow    = `kind = '` + signinlist.LabelKind + `'`
)

func (s *rightsStand) awaitList(t *testing.T) {
	t.Helper()
	testwait.WithinPolling(t, soon, 20*time.Millisecond, "the list to count as read", func() bool {
		return valueOf[bool](t, s.cutStand, `select exists (select from signin_list_positions where stopped_at is null)`)
	})
}

func (s *rightsStand) inDoubt(t *testing.T) bool {
	t.Helper()
	schema := valueOf[string](t, s.cutStand, `select schemaname::text from pg_tables where tablename = 'signin_list_positions'`)
	start, _, err := signinlist.Store{Pool: s.db, Schema: schema, Source: signinendstest.Source}.Start(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return start.Doubted
}

func (s *rightsStand) clearDoubt(t *testing.T) {
	t.Helper()
	ran := runAtStart(t, "broker "+clearSignInDoubtCommand, s.binary, refusedBrokerEnv(t, s.env), clearSignInDoubtCommand, signinendstest.Source)
	if ran.exit != 0 {
		t.Fatalf("broker %s exited %d, want 0:\n%s", clearSignInDoubtCommand, ran.exit, ran.output())
	}
}

// onStopRows has the database run body before each update of the row of a stop, which when selects.
func (s *rightsStand) onStopRows(t *testing.T, when, body string) (undo func()) {
	t.Helper()
	run := func(statements ...string) {
		for _, statement := range statements {
			if _, err := s.db.Exec(t.Context(), statement); err != nil {
				t.Fatal(err)
			}
		}
	}
	run(`create function on_stop_rows() returns trigger language plpgsql as $$ begin `+body+` return new; end $$`,
		`create trigger on_stop_rows before update on nats_cuts for each row when (new.`+stopRow+` and `+when+`) execute function on_stop_rows()`)
	return func() { run(`drop trigger on_stop_rows on nats_cuts`, `drop function on_stop_rows()`) }
}

// contradict has the list hold other entries than before at each number.
func contradict(service *signinendstest.Service, later ...string) {
	service.Rewind(0)
	service.End("token", "of-somebody-else")
	for _, record := range later {
		service.End("token", record)
	}
}

// requireNothingMore has mail to and from a connection go on being sent for a moment after its end.
func (m sessionMail) requireNothingMore(t *testing.T, whose string) {
	t.Helper()
	toSent, fromSent := m.to.sent.Load(), m.from.sent.Load()
	testwait.Pause(500 * time.Millisecond)
	if sent := m.to.sent.Load(); sent == toSent {
		t.Errorf("UNKNOWN: no mail to %s was sent after its end", whose)
	}
	if to, from := m.to.heard.Load(), m.from.heard.Load(); to > toSent || from > fromSent {
		t.Errorf("mail %d to and %d from %s arrived, want none sent after %d and %d, when its connection had ended", to, from, whose, toSent, fromSent)
	}
}

func (s *rightsStand) serviceIn(t *testing.T, name string) (conn *nats.Conn, token string) {
	t.Helper()
	token = s.machineToken(t, name, time.Now().Add(-time.Minute))
	return requireServiceIn(t, s.hubs[1].URL(), token, name), token
}

func TestAListInDoubtHasEachSessionThatRestsOnItCutAndNoOther(t *testing.T) {
	t.Parallel()
	const platform = "beside-a-doubt"
	service, settings := startSignInService(t)
	service.End("token", "of-nobody")
	s := newRightsStandWith(t, deployedTimesBuild(), func(*rightsStand) {}, platform)
	unlisted := s.login(t, "unlisted", "first-machine").enters(t, "ses_unlisted")
	s.env = append(s.env, settings...)
	s.startCutting(t, []string{offersNative, startsOnNative}, []string{offersNative, startsOnNative})
	s.awaitList(t)
	serviceConn, _ := s.serviceIn(t, platform)
	serviceSince := time.Now()
	agent, _, _ := s.listed(t, "service")
	nobodys := s.login(t, "not-ended", "first-machine")
	before, after := s.login(t, "ends-before", "first-machine").enters(t, "ses_ends_before"), s.login(t, "ends-after", "first-machine").enters(t, "ses_ends_after")
	sessions := []rightSession{before, after, nobodys.enters(t, "ses_not_ended"), agent.enters(t, "ses_for_a_service")}
	var mails []sessionMail
	for _, session := range sessions {
		mails = append(mails, s.nativeMail(t, session.pathSession, session.conn))
	}
	beforeRecord, afterRecord := s.recordOf(t, "token", before.token), s.recordOf(t, "token", after.token)
	s.onStopRows(t, `true`, `new.finished_at := null;`)

	began := time.Now()
	service.End("token", beforeRecord)
	const ends = `select count(*) from signin_list_ends where record = $1`
	testwait.WithinPolling(t, soon, 5*time.Millisecond, "the end before the contradiction to be applied", func() bool {
		return valueOf[int](t, s.cutStand, ends, beforeRecord) == 1
	})
	contradict(service, afterRecord)
	for _, session := range sessions {
		requireCutInTime(t, session.conn, began, session.name)
	}
	for i, session := range sessions {
		mails[i].requireNothingMore(t, session.name)
		s.requireLogged(t, "session/"+session.name, signinlist.Cause, session.server)
	}
	stay := func() {
		t.Helper()
		s.requireStays(t, unlisted.conn, unlisted.since, unlisted.name)
		s.requireStays(t, serviceConn, serviceSince, "the platform's service")
	}
	stay()
	sessions[2].requireRefusedAs(t, sessions[2].token, notCurrent, "while the list is in doubt")
	if rows := valueOf[int](t, s.cutStand, `select count(*) from nats_cuts where kind = 'token' and record = $1`, beforeRecord); rows != 1 {
		t.Errorf("%d rows have the connection of %s cut for its own end, want 1", rows, before.name)
	}
	if rows := valueOf[int](t, s.cutStand, ends, afterRecord); rows != 0 {
		t.Errorf("%d rows hold an end that a list in doubt named, want none", rows)
	}

	s.clearDoubt(t)
	s.awaitList(t)
	again := nobodys.enters(t, "ses_after_the_command")
	testwait.Pause(3 * lookEvery)
	if open := valueOf[bool](t, s.cutStand, `select bool_and(finished_at is null and found_at < $1) from nats_cuts where `+stopRow, again.since); !open {
		t.Fatal("UNKNOWN: the row of the stop is finished, so no look could have come to the new session by it")
	}
	s.requireStays(t, again.conn, again.since, again.name)
	stay()
}

// TestAStopOfTheListOutlivesTheProcessesThatStoredIt has each look for the row of the stop fail until the processes of
// that time are gone. A service is ended in the same stop.
func TestAStopOfTheListOutlivesTheProcessesThatStoredIt(t *testing.T) {
	t.Parallel()
	const ended, beside = "ended-in-a-stop", "beside-an-ended-one"
	both := [][]string{{offersNative, startsOnNative}, {offersNative, startsOnNative}}
	service, settings := startSignInService(t)
	service.End("token", "of-nobody")
	s := newRightsStandWith(t, deployedTimesBuild(), func(s *rightsStand) { s.env = append(s.env, settings...) }, ended, beside)
	s.awaitList(t)
	session := s.login(t, "left-alone", "first-machine").enters(t, "ses_left_alone")
	endedConn, endedToken := s.serviceIn(t, ended)
	besideConn, besideToken := s.serviceIn(t, beside)
	besideSince := time.Now()
	undo := s.onStopRows(t, `old.found_at is null`, `raise exception 'no look comes to this row yet';`)

	contradict(service)
	testwait.WithinPolling(t, soon, 10*time.Millisecond, "the stop to be stored", func() bool { return s.inDoubt(t) })
	for _, broker := range s.brokers {
		stopBroker(t, broker)
	}
	s.brokers = nil
	if looked := valueOf[bool](t, s.cutStand, `select bool_or(found_at is not null) from nats_cuts where `+stopRow); looked {
		t.Fatal("UNKNOWN: a look found the row of the stop before the processes were gone")
	}
	s.requireStays(t, session.conn, session.since, session.name)
	undo()
	s.startCutting(t, both...)
	requireCutInTime(t, session.conn, time.Now(), session.name)
	s.requireLogged(t, "session/"+session.name, signinlist.Cause, session.server)

	requireOutAtEachCopy := func() {
		t.Helper()
		s.requireServiceOut(t, endedToken, "the ended service's token")
		testwait.WithinPolling(t, soon, 50*time.Millisecond, "each auth process to refuse the ended service's token", func() bool {
			if conn, err := serviceAt(s.hubs[0].URL(), endedToken); err == nil {
				conn.Close()
				t.Fatal("the hub let the ended service's token in")
			}
			for _, decided := range s.decisions(t) {
				if decided["service_ended"] == 0 {
					return false
				}
			}
			return true
		})
	}
	began := time.Now()
	s.end(t, map[string]any{"account": "google:" + cutMachine(ended)})
	requireCutInTime(t, endedConn, began, "the ended service")
	requireOutAtEachCopy()
	requireServiceIn(t, s.hubs[2].WebSocketURL(), besideToken, "the other service during the stop")
	s.startCutting(t, both...)
	requireOutAtEachCopy()
	s.requireStays(t, besideConn, besideSince, "the other service")
	requireServiceIn(t, s.hubs[0].URL(), besideToken, "the other service after the restart")
	if !s.inDoubt(t) {
		t.Error("UNKNOWN: the list was not in doubt any more at the end")
	}
}

func TestAGapInTheListHasEachSessionCutUntilTheListIsConfirmedAgain(t *testing.T) {
	t.Parallel()
	service, settings := startSignInService(t)
	for range 3 {
		service.End("token", "of-nobody")
	}
	s := newRightsStandWith(t, deployedTimesBuild(), func(s *rightsStand) { s.env = append(s.env, settings...) })
	s.awaitList(t)
	s.requireCutInAGap(t, service, "gap", false)
	s.requireCutInAGap(t, service, "gap_and_restart", true)
	s.requireSignInFromBeforeTheGapCut(t, service)
}

func gap(service *signinendstest.Service) {
	service.Forget(service.Position().Number + 1)
	service.End("token", "of-nobody-either")
}

func (s *rightsStand) requireCutInAGap(t *testing.T, service *signinendstest.Service, name string, restarts bool) {
	t.Helper()
	holder := s.login(t, strings.ReplaceAll(name, "_", "-"), "first-machine")
	session := holder.enters(t, "ses_"+name)
	mail := s.nativeMail(t, session.pathSession, session.conn)
	next := holder.session("ses_after_" + name)
	token := holder.trades(t, s.brokers[0], next.name)
	waits, goOn := service.HoldLastPage(t)

	began := time.Now()
	gap(service)
	testwait.Receive(t, "the last page to be asked for", waits)
	requireCutInTime(t, session.conn, began, session.name)
	mail.requireNothingMore(t, session.name)
	s.requireLogged(t, "session/"+session.name, signinlist.Cause, session.server)
	if restarts {
		s.startCutting(t, []string{offersNative, startsOnNative}, []string{offersNative, startsOnNative})
	}
	next.requireRefusedAs(t, token, notCurrent, "before the last page")
	mail.requireNothingMore(t, session.name)
	goOn()
	s.awaitList(t)
	in := s.enter(t, next, token)
	if s.inDoubt(t) {
		t.Error("a gap that the service names ended in a doubt")
	}
	s.requireStays(t, in.conn, in.since, in.name)
}

// requireSignInFromBeforeTheGapCut has the hub get the answer to a sign-in only once a look has found the stop. The hub
// dates a connection from the moment that it has accepted it. It gives a sign-in up after two seconds.
func (s *rightsStand) requireSignInFromBeforeTheGapCut(t *testing.T, service *signinendstest.Service) {
	t.Helper()
	const hubWaits, looked, beforeTheLook = 1700 * time.Millisecond, 1200 * time.Millisecond, 300 * time.Millisecond
	hub, holder, tries := s.hubs[0], s.login(t, "decided-before", "first-machine"), 0
	testwait.UntilPolling(t, pathAskEvery, "a sign-in that is held across the first look and is admitted", func() (string, bool) {
		if tries++; tries > 1 {
			testwait.WithinPolling(t, soon, 20*time.Millisecond, "the doubt of the last try to be stored", func() bool { return s.inDoubt(t) })
			service.Rename(1, fmt.Sprintf("first-%d", tries))
			s.clearDoubt(t)
			s.awaitList(t)
		}
		p := holder.session(fmt.Sprintf("ses_decided_%d", tries))
		token := holder.trades(t, s.brokers[0], p.name)
		s.in(t, p, hub.URL(), token).Close()
		_, earlier := s.end(t, map[string]any{"pod_uid": uuid.NewString()})
		s.awaitRow(t, earlier, "to be found", `found_at is not null`)
		lastLook := valueOf[time.Time](t, s.cutStand, `select found_at from nats_cuts where number = $1`, earlier)
		service.Rename(1, service.Position().EntryID)
		held := s.door.holdNextAnswer()
		awaitTime(t, lastLook.Add(lookEvery-beforeTheLook))
		signing := p.signInMeanwhileAt(hub.URL(), token)
		testwait.Receive(t, "the sign-in to be judged", held.judged)
		judged := time.Now()
		gap(service)
		found := testwait.Holds(time.Until(judged.Add(hubWaits-looked)), 5*time.Millisecond, func() bool {
			return valueOf[bool](t, s.cutStand, `select exists (select from nats_cuts where `+stopRow+` and number > $1 and found_at is not null)`, earlier)
		})
		doubted := s.inDoubt(t)
		if found {
			testwait.Pause(looked)
		}
		close(held.goOn)
		in := testwait.Receive(t, "the end of the held sign-in", signing)
		if in.err != nil {
			return "the hub gave the sign-in up: " + in.err.Error(), false
		}
		t.Cleanup(in.conn.Close)
		requireCutInTime(t, in.conn, judged, p.name)
		if !found || !doubted {
			return fmt.Sprintf("the stop was found while the answer was held: %v, and was a doubt by then: %v", found, doubted), false
		}
		if rows := valueOf[int](t, s.cutStand, `select count(*) from nats_cuts where `+stopRow+` and number > $1`, earlier); rows != 1 {
			t.Errorf("a gap and the doubt after it wrote %d rows, want 1", rows)
		}
		s.requireLogged(t, "session/"+p.name, signinlist.Cause, hub.Name())
		for _, broker := range s.brokers {
			for _, cut := range recordsWith(broker.Log(), cutOfOne, map[string]any{"user": "session/" + p.name, "cause": signinlist.Cause, "outcome": "cut"}) {
				id, _ := cut["connection"].(float64)
				began := hub.Closed(t, uint64(id)).Start
				t.Logf("the hub dates the connection %s before the sign-in was decided and %s before its answer came", judged.Sub(began).Round(time.Millisecond), looked)
				if !began.Before(judged) {
					t.Errorf("the hub dates the connection from %s, want a moment before the decision at %s", clockOf(began), clockOf(judged))
				}
			}
		}
		return "", true
	})
}
