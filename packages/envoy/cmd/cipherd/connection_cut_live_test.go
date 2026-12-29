//go:build unix

package main

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheConnectionsOfAnEndedRightAreCutWithinTenSeconds(t *testing.T) {
	t.Parallel()
	s := newCutStand(t, "ended-tcp", "ended-websocket", "twice-tcp", "twice-websocket")
	t.Run("a-changed-path", func(t *testing.T) {
		t.Parallel()
		onEachTransport(t, s.hubs[2], func(t *testing.T, transport, url string) {
			p, token := s.legacySession(t, "ses_changed_"+transport)
			conn := s.in(t, p, url, token)
			mail := s.mailTo(t, p, conn)
			changed := time.Now()
			number := s.changePath(t, p.name, s.nextMove())
			requireCutInTime(t, conn, changed, p.name)
			if last := mail.last.Load(); last.Before(changed) || last.After(changed.Add(cutBound)) {
				t.Errorf("the last mail by the old path came %s after the change, want one after it and within %s", last.Sub(changed), cutBound)
			}
			s.awaitCutOf(t, number)
			s.requireLogged(t, "session/"+p.name, "path_changed", "n3")
		})
	})
	t.Run("a-move-that-waits-for-the-end-of-the-old-path", func(t *testing.T) {
		t.Parallel()
		onEachTransport(t, s.hubs[1], func(t *testing.T, transport, url string) {
			p, token := s.legacySession(t, "ses_moved_"+transport)
			conn := s.in(t, p, url, token)
			asked, moved := s.nextMove(), time.Now()
			s.changePath(t, p.name, asked)
			testwait.WithinPolling(t, time.Minute, pathAskEvery, "the change to say that the old path has ended", func() bool {
				status, answer := s.askOf(t, s.brokers[1], p.name, asked)
				if status != http.StatusOK {
					t.Fatalf("the same change of %s again = %d %v, want 200", p.name, status, answer)
				}
				return answer["from_path_ended"] == true
			})
			if !conn.IsClosed() {
				t.Error("the change says that the old path has ended while a connection by it stands")
			}
			t.Logf("the change said so after %s", time.Since(moved).Round(time.Millisecond))
		})
	})
	t.Run("an-ended-pod", func(t *testing.T) {
		t.Parallel()
		onEachTransport(t, s.hubs[0], func(t *testing.T, _, url string) {
			bad, good := uuid.NewString(), uuid.NewString()
			token := s.podToken(t, bad)
			badConn, goodConn := requireServiceIn(t, url, token, "the bad pod"), requireServiceIn(t, url, s.podToken(t, good), "the good pod")
			ended := time.Now()
			at, number := s.end(t, map[string]any{"pod_uid": bad})
			requireCutInTime(t, badConn, ended, "the bad pod")
			s.requireServiceOut(t, token, "the ended pod")
			s.requireServiceOut(t, s.podToken(t, bad), "the ended pod with a new token")
			s.awaitCutOf(t, number)
			if err := goodConn.FlushTimeout(5 * time.Second); err != nil {
				t.Errorf("the other pod of the service lost its connection: %v", err)
			}
			requireServiceIn(t, url, s.podToken(t, good), "the good pod's next connection")
			s.requireLogged(t, "jsread/"+cutReader, "pod_ended", "n1")
			s.requireActLogged(t, map[string]any{"act": "pod_ended", "pod_uid": bad}, at)
		})
	})
	t.Run("an-ended-account", func(t *testing.T) {
		t.Parallel()
		onEachTransport(t, s.hubs[1], func(t *testing.T, transport, url string) {
			name := "ended-" + transport
			token := s.machineToken(t, name, time.Now().Add(-time.Minute))
			conn := requireServiceIn(t, url, token, "the machine")
			ended := time.Now()
			at, _ := s.end(t, map[string]any{"account": "google:" + cutMachine(name)})
			requireCutInTime(t, conn, ended, "the machine")
			s.requireServiceOut(t, token, "the ended account's token")
			requireServiceIn(t, url, s.newerMachineToken(t, name, at), "the machine with a newer token")
			s.requireLogged(t, "measure/"+cutMachine(name), "account_ended", "n2")
			s.requireActLogged(t, map[string]any{"act": "account_ended", "account": cutMachine(name)}, at)
		})
	})
	t.Run("an-account-ended-twice", func(t *testing.T) {
		t.Parallel()
		onEachTransport(t, s.hubs[0], func(t *testing.T, transport, url string) {
			name := "twice-" + transport
			first := requireServiceIn(t, url, s.machineToken(t, name, time.Now().Add(-time.Minute)), "the machine")
			endedFirst := time.Now()
			at, number := s.end(t, map[string]any{"account": "google:" + cutMachine(name)})
			s.awaitRow(t, number, "to be found", `found_at is not null`)
			token := s.newerMachineToken(t, name, at)
			second := requireServiceIn(t, url, token, "the machine with a newer token")
			awaitTime(t, endedFirst.Add(3*time.Second))
			endedAgain := time.Now()
			_, numberAgain := s.end(t, map[string]any{"account": "google:" + cutMachine(name)})
			requireCutInTime(t, second, endedAgain, "the machine with a newer token")
			requireCutInTime(t, first, endedFirst, "the machine")
			s.requireServiceOut(t, token, "the token from between the two ends")
			if numberAgain == number {
				t.Errorf("both ends are the row %d, want one for each", number)
			}
		})
	})
}

func (s *cutStand) newerMachineToken(t *testing.T, name string, ended time.Time) string {
	t.Helper()
	issued := ended.Truncate(time.Second).Add(time.Second)
	awaitTime(t, issued)
	return s.machineToken(t, name, issued)
}

func (s *cutStand) requireActLogged(t *testing.T, fields map[string]any, at time.Time) {
	t.Helper()
	fields["by"], fields["at"] = pathOperator, at.UTC().Format(time.RFC3339Nano)
	testwait.WithinPolling(t, soon, 50*time.Millisecond, fmt.Sprintf("an auth process to log the operator's act %v", fields), func() bool {
		return slices.ContainsFunc(s.brokers, func(broker *brokerProcess) bool {
			return len(recordsWith(broker.Log(), "login: an operator's act was stored", fields)) == 1
		})
	})
}

func TestASignInThatWasJudgedBeforeTheEndIsCut(t *testing.T) {
	t.Parallel()
	s := newCutStand(t, "late-tcp", "late-websocket")
	hub := s.hubs[0]
	for transport, url := range map[string]string{"tcp": hub.URL(), "websocket": hub.WebSocketURL()} {
		t.Run("its-answer-is-held-across-the-first-look/"+transport, func(t *testing.T) {
			const hubWaits, looked = 1700 * time.Millisecond, 200 * time.Millisecond
			tries := 0
			testwait.UntilPolling(t, pathAskEvery, "a sign-in that is held across the first look and is admitted", func() (string, bool) {
				tries++
				p, token := s.legacySession(t, fmt.Sprintf("ses_held_%s_%d", transport, tries))
				s.in(t, p, url, token).Close()
				held := s.door.holdNextAnswer()
				signing := p.signInMeanwhileAt(url, token)
				testwait.Receive(t, "the sign-in to be judged", held.judged)
				judged := time.Now()
				number := s.changePath(t, p.name, s.nextMove())
				found := testwait.Holds(time.Until(judged.Add(hubWaits)), 5*time.Millisecond, func() bool {
					return valueOf[bool](t, s, `select found_at is not null from nats_cuts where number = $1`, number)
				})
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
				return "no look came while the answer was held", found
			})
		})
	}

	for _, statement := range []string{
		`create function commit_late() returns trigger language plpgsql as $$ begin perform pg_catalog.pg_sleep(7); return null; end $$`,
		`create constraint trigger commit_late after insert or update on nats_ended deferrable initially deferred for each row execute function commit_late()`,
	} {
		if _, err := s.db.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("its-end-commits-after-seven-seconds", func(t *testing.T) {
		onEachTransport(t, s.hubs[2], func(t *testing.T, transport, url string) {
			name := "late-" + transport
			token := s.machineToken(t, name, time.Now().Add(-time.Minute))
			asked := time.Now()
			stored := s.endMeanwhile(t, map[string]any{"account": "google:" + cutMachine(name)})
			awaitTime(t, asked.Add(4500*time.Millisecond))
			conn := requireServiceIn(t, url, token, "the machine while its end is not committed")
			if len(stored) != 0 {
				t.Fatal("UNKNOWN: the end was committed before the machine signed in")
			}
			if answer := testwait.Receive(t, "the end to be committed", stored); answer.err != nil {
				t.Fatal(answer.err)
			}
			requireCutInTime(t, conn, time.Now(), "the machine")
			s.requireServiceOut(t, token, "the ended account's token")
		})
	})
}

type closedAt struct {
	conn *nats.Conn
	at   chan time.Time
}

func (s *cutStand) sessionsOnBothTransports(t *testing.T, name string, hub int) (sessions []pathSession, conns []closedAt, mails []*mail) {
	t.Helper()
	for transport, url := range map[string]string{"tcp": s.hubs[hub].URL(), "websocket": s.hubs[hub].WebSocketURL()} {
		p, token := s.legacySession(t, name+"_"+transport)
		at := make(chan time.Time, 1)
		conn := s.in(t, p, url, token, nats.ClosedHandler(func(*nats.Conn) { at <- time.Now() }))
		sessions, conns, mails = append(sessions, p), append(conns, closedAt{conn, at}), append(mails, s.mailTo(t, p, conn))
	}
	return sessions, conns, mails
}

func TestAServerThatStandsStillKeepsTheEndOpenAndCutsOnceItGoesOn(t *testing.T) {
	t.Parallel()
	const still, atOnce = 30 * time.Second, time.Second
	s := newCutStand(t)
	sessions, conns, mails := s.sessionsOnBothTransports(t, "ses_on_a_still_server", 2)
	goOn := s.hubs[2].Freeze(t)
	stopped := time.Now()
	var rows, sent []int64
	for i, p := range sessions {
		rows = append(rows, s.changePath(t, p.name, s.nextMove()))
		sent = append(sent, mails[i].sent.Load())
	}
	open := func() int {
		return valueOf[int](t, s, `select count(*) from nats_cuts where number = any($1) and finished_at is null`, rows)
	}
	testwait.WithinPolling(t, 15*time.Second, 100*time.Millisecond, "the ends to count as overdue for a silent server", func() bool {
		return s.overdue(t, "server_silent") >= float64(len(rows))
	})
	for time.Since(stopped) < still {
		if left := open(); left != len(rows) {
			t.Fatalf("%d of %d ends are open %s after the server went silent, want all", left, len(rows), time.Since(stopped))
		}
		testwait.Pause(500 * time.Millisecond)
	}
	wentOn := time.Now()
	goOn()
	for i, each := range conns {
		closed := testwait.Receive(t, "the connection of "+sessions[i].name+" to be cut", each.at)
		t.Logf("%s was cut %s after its server went on, and heard %d of the %d messages that were sent after its end by then",
			sessions[i].name, closed.Sub(wentOn).Round(time.Millisecond), max(0, mails[i].heard.Load()-sent[i]), mails[i].sent.Load()-sent[i])
		if after := closed.Sub(wentOn); after < 0 || after > atOnce {
			t.Errorf("%s was cut %s after its server went on, want within %s", sessions[i].name, after, atOnce)
		}
	}
	for _, row := range rows {
		s.awaitCutOf(t, row)
	}
}

func TestNothingFromAfterTheEndReachesASessionOnAServerThatIsCutOff(t *testing.T) {
	t.Parallel()
	s := newCutStand(t)
	sessions, conns, mails := s.sessionsOnBothTransports(t, "ses_on_a_lone_server", 2)
	s.routes.takeAway(false)
	alone := func() bool { return len(s.hubs[2].RoutedTo(t)) == 0 }
	testwait.WithinPolling(t, soon, 50*time.Millisecond, "n3 to have no route to the other servers", alone)
	for i, p := range sessions {
		changed := time.Now()
		s.changePath(t, p.name, s.nextMove())
		sent := mails[i].sent.Load()
		requireCutInTime(t, conns[i].conn, changed, p.name)
		if heard := mails[i].heard.Load(); heard > sent {
			t.Errorf("%s heard message %d, and only %d were sent before its end was stored", p.name, heard, sent)
		}
	}
	if !alone() {
		t.Error("UNKNOWN: n3 has a route to another server again, so this run says nothing about a server that is cut off")
	}
	for process, broker := range s.brokers {
		if unlabelled := scrapeMetric(t, broker.MetricsAddr(t), "broker_nats_cut_unlabelled_total")[""]; unlabelled != 0 {
			t.Errorf("process %d cut %v connections without a label, want none", process, unlabelled)
		}
	}
}
