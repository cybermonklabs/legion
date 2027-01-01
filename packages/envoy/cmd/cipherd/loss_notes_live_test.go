//go:build unix

package main

import (
	"crypto/ecdsa"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	dispatchstoretest "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/lossdispatchtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	turnedProject = "TURNED"
	turnedAccount = "system:serviceaccount:example-ns:example-turned"
	awayAccount   = "system:serviceaccount:example-ns:example-away"
	projectOwner  = "owner@example.com"
	backBound     = 15 * time.Second
	endedToken    = "token_not_live"
	keptStream    = "KEPT"
)

//go:embed loss_notes_live_test.go
var thisFile string

func init() {
	runCases = func(m *testing.M) int {
		if listed := strings.Fields(os.Getenv("CIPHERD_LOSS_TESTS")); len(listed) > 0 {
			for _, test := range regexp.MustCompile(`(?m)^func ((?:Test|Fuzz|Example)\w*)\(`).FindAllStringSubmatch(thisFile, -1) {
				if !slices.Contains(listed, test[1]) {
					fmt.Fprintf(os.Stderr, "%s runs nowhere: no list of BUILD.bazel for loss_notes_live_test.go names it\n", test[1])
					return 1
				}
			}
		}
		return dispatchstoretest.RunProcesses(0, 0, func(int) int { return testwait.Run(m) }, false)
	}
}

// lossStand is the hub and the broker with Dispatch beside them. Its copies of the broker are not started.
type lossStand struct {
	*cutStand
	dispatch         *lossdispatchtest.Dispatch
	projects, asked  atomic.Int64
	countingRefusals sync.Mutex
}

func newLossStand(t *testing.T) *lossStand {
	t.Helper()
	return withDispatch(t, newStoppedCutStand(t, deployedTimesBuild()))
}

func withDispatch(t *testing.T, stand *cutStand) *lossStand {
	t.Helper()
	s := &lossStand{cutStand: stand, dispatch: lossdispatchtest.New(t)}
	s.dispatch.AddPeople(t, projectOwner)
	s.env = append(s.env, "BROKER_PROJECT_ACCESS_URL="+s.dispatch.URL,
		"BROKER_PROJECT_ACCESS_TOKEN_FILE="+writeTempFile(t, "dispatch-token", []byte(s.dispatch.Token+"\n")))
	return s
}

func (s *lossStand) sendNotesTo(t *testing.T, broker *brokerProcess) {
	t.Helper()
	s.dispatch.SendTo("http://"+broker.Addr, writeTempFile(t, "broker-token", []byte(accountToken(t, s.cluster, s.key, apiAccount)+"\n")))
}

func (s *lossStand) nextCopy() *brokerProcess {
	return s.brokers[int(s.asked.Add(1))%len(s.brokers)]
}

func (s *lossStand) publicProject(t *testing.T) string {
	t.Helper()
	key := fmt.Sprintf("P%d", s.projects.Add(1))
	s.dispatch.AddProject(t, key, projectOwner)
	return key
}

// privateProject waits until the broker has the note that the project turned private: it would end each
// token that names the project.
func (s *lossStand) privateProject(t *testing.T, members ...member) string {
	t.Helper()
	key := s.publicProject(t)
	for _, member := range members {
		s.dispatch.AddPerson(t, key, member.name)
	}
	s.dispatch.MakePrivate(t, key)
	s.dispatch.AwaitTold(t)
	return key
}

// member is a person with a machine that they logged in.
type member struct {
	*lossStand
	name, login string
	key         *ecdsa.PrivateKey
}

func (s *lossStand) member(t *testing.T, name string) member {
	t.Helper()
	s.dispatch.AddPeople(t, name+"@example.com")
	return s.withoutAnAccount(t, name)
}

func (s *lossStand) withoutAnAccount(t *testing.T, name string) member {
	t.Helper()
	m := member{lossStand: s, name: name + "@example.com", key: proofKey(t)}
	m.login, _ = newLiveBroker(s.nextCopy().Addr, m.key).machineLoginAs(t, m.key, accountToken(t, s.cluster, s.key, apiAccount), m.name, "machine-of-"+name)
	return m
}

func (m member) session(name string) pathSession {
	return pathSession{pathStand: m.pathStand, name: name, proof: m.key}
}

func (m member) asks(session string, projects ...string) url.Values {
	return with(machineTrade(m.login, session, strings.Join(projects, " ")), oauthwire.FormPaths, "legacy native")
}

func (m member) token(t *testing.T, p pathSession, want string, projects ...string) string {
	t.Helper()
	token, path, _ := p.tokenFor(t, m.nextCopy(), m.asks(p.name, projects...))
	if path != want {
		t.Fatalf("a token of %s names the path %q, want %q", p.name, path, want)
	}
	return token
}

func (m member) requireNoToken(t *testing.T, session string, projects ...string) {
	t.Helper()
	for i, broker := range m.brokers {
		if status, answer := newLiveBroker(broker.Addr, m.key).exchange(t, m.asks(session, projects...)); status != http.StatusBadRequest || answer["access_token"] != nil {
			t.Errorf("copy %d of the broker answers %s, who lost %v, with %d and a token %t, want 400 and none", i, m.name, projects, status, answer["access_token"] != nil)
		}
	}
}

type entrance struct{ server, transport, url string }

func (s *lossStand) entrance(number int) entrance {
	hub := s.hubs[number/2%len(s.hubs)]
	if number%2 == 0 {
		return entrance{hub.Name(), "tcp", hub.URL()}
	}
	return entrance{hub.Name(), "websocket", hub.WebSocketURL()}
}

type inside struct {
	pathSession
	entrance
	token string
	conn  *nats.Conn
	since time.Time
}

func (s *lossStand) enter(t *testing.T, p pathSession, by entrance, token, path string) inside {
	t.Helper()
	conn := s.in(t, p, by.url, token)
	if got, err := p.pathOf(conn); err != nil || got != path {
		t.Fatalf("%s has the rights of the path %q (%v), want %q", p.name, got, err, path)
	}
	return inside{p, by, token, conn, time.Now()}
}

func (m member) enters(t *testing.T, name string, by entrance, projects ...string) inside {
	t.Helper()
	p := m.session(name)
	return m.enter(t, p, by, m.token(t, p, "native", projects...), "native")
}

// requireBack tries again while the hub refuses the session: with another list of projects it has to be
// known to be away first.
func (s *lossStand) requireBack(t *testing.T, before inside, token string, lost time.Time) inside {
	t.Helper()
	after := inside{pathSession: before.pathSession, entrance: before.entrance, token: token}
	testwait.WithinPolling(t, time.Until(lost.Add(backBound)), pathAskEvery, before.name+" to be back", func() bool {
		var err error
		after.conn, err = after.signInAt(after.url, token)
		if err != nil && !errors.Is(err, nats.ErrAuthorization) {
			t.Fatal(err)
		}
		return err == nil
	})
	t.Cleanup(after.conn.Close)
	after.since = time.Now()
	t.Logf("%s was back %s after its loss", after.name, after.since.Sub(lost).Round(time.Millisecond))
	return after
}

func requireCut(t *testing.T, lost time.Time, sessions ...inside) {
	t.Helper()
	for _, session := range sessions {
		requireCutInTime(t, session.conn, lost, session.name)
	}
}

// requireOut has each copy of the broker refuse each session's old token. Every sign-in by an ended
// token comes through here, so under the lock each refusal that is counted for one is this session's.
func (s *lossStand) requireOut(t *testing.T, sessions ...inside) {
	t.Helper()
	for _, session := range sessions {
		s.requireLogged(t, "session/"+session.name, "access_lost", session.server)
	}
	s.countingRefusals.Lock()
	defer s.countingRefusals.Unlock()
	for _, session := range sessions {
		refused := make([]bool, len(s.brokers))
		testwait.WithinPolling(t, soon, time.Millisecond, "each copy of the broker to refuse the old token of "+session.name, func() bool {
			before := s.decisions(t)
			answer := testwait.Receive(t, "the hub's answer to "+session.name, session.signInMeanwhileAt(session.url, session.token))
			if session.requireRefused(t, answer, "by its old token"); answer.err == nil {
				t.FailNow()
			}
			testwait.WithinPolling(t, soon, 5*time.Millisecond, "a copy of the broker to count that it refused the old token of "+session.name, func() bool {
				counted := false
				for i, decisions := range s.decisions(t) {
					if decisions[endedToken] > before[i][endedToken] {
						refused[i], counted = true, true
					}
				}
				return counted
			})
			return !slices.Contains(refused, false)
		})
	}
}

func (s *lossStand) openEnds(t *testing.T, sessions ...inside) (open, all int) {
	t.Helper()
	names := make([]string, len(sessions))
	for i, session := range sessions {
		names[i] = session.name
	}
	const ends = `select count(*) from nats_cuts where kind = 'token' and cause = 'access_lost'
		and record in (select request_id from oauth_access_tokens where request #>> '{session,extra,session}' = any($1))`
	return valueOf[int](t, s.cutStand, ends+` and finished_at is null`, names), valueOf[int](t, s.cutStand, ends, names)
}

// requireStay looks once the ends of the sessions that lost are finished, since until then a look can cut.
func (s *lossStand) requireStay(t *testing.T, lost []inside, stay ...inside) {
	t.Helper()
	testwait.WithinPolling(t, soon, 50*time.Millisecond, "the ends to be finished", func() bool {
		open, all := s.openEnds(t, lost...)
		return all > 0 && open == 0
	})
	for _, session := range stay {
		s.requireStays(t, session.conn, session.since, session.name)
	}
}

// keptMail is mail that the hub keeps for a session until the session says that it came. The session has
// no right to say so to JetStream itself, so the sender passes its word on.
type keptMail struct {
	session  pathSession
	outsider *nats.Conn
	js       nats.JetStreamContext
	stop     func() (last uint64)

	mu   sync.Mutex
	came map[uint64]bool
}

func keptUntilHeardAt(subject string) *nats.ConsumerConfig {
	return &nats.ConsumerConfig{Durable: "session", DeliverSubject: subject, AckPolicy: nats.AckExplicitPolicy, AckWait: time.Second}
}

func (s *lossStand) keepMail(t *testing.T, p pathSession) *keptMail {
	t.Helper()
	const subject = "kept.mail"
	js, err := s.outsider.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "JetStream to have a leader and keep the mail of "+p.name, func() (error, bool) {
		_, err := js.AddStream(&nats.StreamConfig{Name: keptStream, Subjects: []string{subject}, Storage: nats.MemoryStorage}, nats.MaxWait(time.Second))
		if err == nil {
			_, err = js.AddConsumer(keptStream, keptUntilHeardAt("kept.unread"), nats.MaxWait(time.Second))
		}
		return err, err == nil
	})
	m := &keptMail{session: p, outsider: s.outsider, js: js, came: map[uint64]bool{}}
	stopping := make(chan struct{})
	var sending sync.WaitGroup
	var last uint64
	sending.Go(func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stopping:
				return
			case <-ticker.C:
				stored, err := js.Publish(subject, nil)
				if err != nil {
					t.Errorf("the hub did not store a mail to %s: %v", p.name, err)
					return
				}
				last = stored.Sequence
			}
		}
	})
	m.stop = sync.OnceValue(func() uint64 {
		close(stopping)
		sending.Wait()
		return last
	})
	t.Cleanup(func() { m.stop() })
	return m
}

func (m *keptMail) readBy(t *testing.T, conn *nats.Conn) {
	t.Helper()
	before := m.count()
	to, from := m.session.nativeSubjects(t, conn)
	if _, err := m.outsider.Subscribe(from, func(word *nats.Msg) { _ = m.outsider.Publish(string(word.Data), nil) }); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Subscribe(to, func(mail *nats.Msg) {
		if about, err := mail.Metadata(); err == nil {
			m.mu.Lock()
			m.came[about.Sequence.Stream] = true
			m.mu.Unlock()
			_ = conn.Publish(from, []byte(mail.Reply))
		}
	}); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the hub to send the mail of "+m.session.name+" to this connection", func() (error, bool) {
		_, err := m.js.UpdateConsumer(keptStream, keptUntilHeardAt(to), nats.MaxWait(time.Second))
		return err, err == nil
	})
	testwait.WithinPolling(t, soon, 10*time.Millisecond, "mail to come by the connection", func() bool { return m.count() > before })
}

func (m *keptMail) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.came)
}

func (m *keptMail) requireAll(t *testing.T) {
	t.Helper()
	sent := int(m.stop())
	testwait.WithinPolling(t, soon, 10*time.Millisecond, fmt.Sprintf("each of %d mails to come", sent), func() bool { return m.count() == sent })
}

func TestANotedHoldIsCutWithinTenSeconds(t *testing.T) {
	t.Parallel()
	const heldName, otherName = "hold-cut", "hold-cut-other"
	s, dispatch := newNotedHoldStand(t, heldName, otherName)
	by := s.entrance(0)
	held := s.withoutAnAccount(t, heldName)
	before := held.enters(t, "ses_cut_by_hold_note", by)
	other := s.withoutAnAccount(t, otherName).enters(t, "ses_that_stays_through_hold_note", by)

	dispatch.SetDown(true)
	received := s.noteHold(t, held.name)
	s.requireNotedHoldCut(t, before, received)
	s.requireStay(t, []inside{before}, other)
}

func TestATokenFromBeforeANotedHoldWorksAgainAfterIt(t *testing.T) {
	t.Parallel()
	const name = "hold-release"
	s, dispatch := newNotedHoldStand(t, name)
	held := s.withoutAnAccount(t, name)
	session := held.enters(t, "ses_back_after_hold_note", s.entrance(0))
	broker := newPlainBroker(s.brokers[0].Addr)
	bearer := accountToken(t, s.cluster, s.key, apiAccount)
	status, before, _ := broker.scalarAnswer(t, session.token, bearer)
	if status != http.StatusOK || !before.Active || before.Held || before.Session != session.name || before.Thumbprint == "" {
		t.Fatalf("before the hold, introspection = %d active=%t held=%t session=%q key bound=%t, want an active, not-held token for %s bound to its key",
			status, before.Active, before.Held, before.Session, before.Thumbprint != "", session.name)
	}

	dispatch.SetDown(true)
	received := s.noteHold(t, held.name)
	s.requireNotedHoldCut(t, session, received)
	answer := testwait.Receive(t, "the hub's answer during the noted hold", session.signInMeanwhileAt(session.url, session.token))
	session.requireRefused(t, answer, "during the noted hold")
	if t.Failed() {
		t.FailNow()
	}

	dispatch.SetDown(false)
	testwait.WithinPolling(t, backBound, pathAskEvery, "a later not-held answer to release the original token at introspection", func() bool {
		status, after, _ := broker.scalarAnswer(t, session.token, bearer)
		if status != http.StatusOK || !after.Active {
			t.Fatalf("after Dispatch began answering not held, introspection of the original token = %d active=%t, want 200 active=true", status, after.Active)
		}
		if after.Held {
			return false
		}
		if after.Thumbprint != before.Thumbprint || after.Session != before.Session || after.ExpiresAt != before.ExpiresAt {
			t.Fatal("the original token's key binding, session or expiry changed after the noted hold")
		}
		return valueOf[bool](t, s.cutStand, `select not held and answered_at > $2 from person_standing where person = $1`, held.name, received)
	})
	s.requireBackAfterNotedHold(t, session)
}

func newNotedHoldStand(t *testing.T, names ...string) (*lossStand, *projectaccesstest.Server) {
	t.Helper()
	people := make(map[string]string, len(names))
	for _, name := range names {
		people[name+"@example.com"] = projectaccess.MemberFull
	}
	dispatch := projectaccesstest.NewServer(t, nil, people)
	s := &lossStand{cutStand: newStoppedCutStand(t, deployedTimesBuild())}
	s.env = append(s.env, "BROKER_PROJECT_ACCESS_URL="+dispatch.URL,
		"BROKER_PROJECT_ACCESS_TOKEN_FILE="+writeTempFile(t, "dispatch-token", []byte(dispatch.Token+"\n")))
	s.startCutting(t, []string{offersNative, startsOnNative})
	return s, dispatch
}

func (s *lossStand) noteHold(t *testing.T, person string) time.Time {
	t.Helper()
	note := wire.AccessLoss{ID: uuid.NewString(), Person: person, RecordedAt: time.Now(), Held: true}
	body, err := json.Marshal(wire.AccessLosses{Losses: []wire.AccessLoss{note}})
	if err != nil {
		t.Fatal(err)
	}
	broker := newPlainBroker(s.brokers[0].Addr)
	status, answer := broker.send(t, broker.plain, brokerCall{
		method: http.MethodPost, path: "/v1/access-losses", contentType: "application/json",
		body: string(body), bearer: accountToken(t, s.cluster, s.key, apiAccount),
	})
	if status != http.StatusNoContent {
		t.Fatalf("the broker's answer to the marked hold note = %d %s, want 204", status, answer)
	}
	received := valueOf[time.Time](t, s.cutStand, `select received_at from access_losses where id = $1`, note.ID)
	if !valueOf[bool](t, s.cutStand, `select held from person_standing where person = $1`, person) {
		t.Fatalf("the acknowledged hold note did not leave %s held", person)
	}
	t.Logf("the broker received the marked hold note for %s at %s and saved its hold", person, received.Format(time.RFC3339Nano))
	return received
}

func (s *lossStand) requireNotedHoldCut(t *testing.T, session inside, received time.Time) {
	t.Helper()
	deadline := received.Add(cutBound)
	if !testwait.Holds(time.Until(deadline), 10*time.Millisecond, session.conn.IsClosed) || time.Now().After(deadline) {
		t.Fatalf("the existing hub connection of %s did not close within %s of the hold note's arrival", session.name, cutBound)
	}
	t.Logf("the existing hub connection of %s closed within %s of the hold note's arrival", session.name, time.Since(received).Round(time.Millisecond))
	s.requireLogged(t, "session/"+session.name, "access_lost", session.server)
}

func (s *lossStand) requireBackAfterNotedHold(t *testing.T, session inside) {
	t.Helper()
	var conn *nats.Conn
	retriedCut := false
	t.Cleanup(func() {
		if conn != nil {
			conn.Close()
		}
	})
	testwait.WithinPolling(t, backBound, pathAskEvery, "the original token to reconnect at the hub after the noted hold", func() bool {
		if conn != nil && conn.IsClosed() {
			if retriedCut {
				t.Fatal("two reconnected hub connections were cut after the hold lifted")
			}
			retriedCut, conn = true, nil
		}
		if conn == nil {
			var err error
			conn, err = session.signInAt(session.url, session.token)
			if err != nil && !errors.Is(err, nats.ErrAuthorization) {
				t.Fatalf("reconnecting with the original token: %v", err)
			}
			if err != nil {
				return false
			}
		}
		open, all := s.openEnds(t, session)
		if open > 0 || all == 0 {
			return false
		}
		if err := conn.FlushTimeout(time.Second); err != nil && !conn.IsClosed() {
			t.Fatalf("the reconnected session could not reach the hub: %v", err)
		}
		return !conn.IsClosed()
	})
	t.Logf("%s reconnected with its original token after the hold and queued cuts", session.name)
}

func TestALossIsCutWithinTenSeconds(t *testing.T) {
	t.Parallel()
	s := newLossStand(t)
	entries := map[string]listEntry{turnedAccount: {oauthwire.ProjectScopeNamed, turnedProject, ""}}
	s.startCutting(t, s.withEntries(entries, entries)...)
	s.sendNotesTo(t, s.brokers[0])
	service, serviceSince := requireServiceIn(t, s.hubs[0].URL(), s.platformToken(t, cutReader), "a platform service"), time.Now()
	t.Cleanup(func() { s.requireStays(t, service, serviceSince, "a platform service") })
	t.Run("each-way-in", func(t *testing.T) {
		t.Parallel()
		loses, keeps := s.member(t, "ways-loses"), s.member(t, "ways-keeps")
		private, public := s.privateProject(t, loses, keeps), s.publicProject(t)
		var lost []inside
		for number := range 6 {
			by, way := s.entrance(number), []string{"new-path", "old-path", "old-program"}[number/2]
			p := loses.session("ses_" + way + "_" + by.transport)
			path, ask := "legacy", loses.asks(p.name, private)
			switch way {
			case "new-path":
				path = "native"
			case "old-path":
				if status, answer := s.ask(t, p.name, pathAsked{From: "none", To: "legacy"}); status != http.StatusOK {
					t.Fatalf("the operator's step = %d %v, want 200", status, answer)
				}
			case "old-program":
				loses.enters(t, p.name, by, private).conn.Close()
				ask.Del(oauthwire.FormPaths)
			}
			token, _, _ := p.tokenFor(t, s.nextCopy(), ask)
			lost = append(lost, s.enter(t, p, by, token, path))
		}
		other := keeps.enters(t, "ses_of_another_person", s.entrance(1), private)
		elsewhere := loses.enters(t, "ses_with_a_public_project", s.entrance(2), public)

		at := s.dispatch.RemovePerson(t, private, loses.name)
		requireCut(t, at, lost...)
		s.requireOut(t, lost...)
		s.requireStay(t, lost, other, elsewhere)
	})
	t.Run("one-of-two-projects", func(t *testing.T) {
		t.Parallel()
		loses := s.member(t, "two-loses")
		first, second := s.privateProject(t, loses), s.privateProject(t, loses)
		both := loses.enters(t, "ses_with_two_projects", s.entrance(3), first, second)

		at := s.dispatch.RemovePerson(t, first, loses.name)
		requireCut(t, at, both)
		token := loses.token(t, both.pathSession, "native", second)
		if named := s.listOfToken(t, token).Projects; !slices.Equal(named, []string{second}) {
			t.Fatalf("the new token names %v, want %s alone", named, second)
		}
		back := s.requireBack(t, both, token, at)
		s.requireOut(t, both)
		loses.requireNoToken(t, both.name, first, second)

		t.Run("lost-again", func(t *testing.T) {
			again := s.dispatch.RemovePerson(t, second, loses.name)
			requireCut(t, again, back)
			s.requireOut(t, back)
		})
	})
	t.Run("taken-back-at-once-and-lost-again", func(t *testing.T) {
		t.Parallel()
		loses := s.member(t, "again-loses")
		private := s.privateProject(t, loses)
		first := loses.enters(t, "ses_lost_twice", s.entrance(4), private)

		at := s.dispatch.RemovePerson(t, private, loses.name)
		s.dispatch.AddPerson(t, private, loses.name)
		requireCut(t, at, first)
		second := s.requireBack(t, first, loses.token(t, first.pathSession, "native", private), at)
		again := s.dispatch.RemovePerson(t, private, loses.name)
		if open, _ := s.openEnds(t, first); open == 0 {
			t.Error("UNKNOWN: the end of the first loss was finished before the second loss")
		}
		requireCut(t, again, second)
		s.requireOut(t, first, second)
	})
	t.Run("the-last-project", func(t *testing.T) {
		t.Parallel()
		loses := s.member(t, "last-loses")
		private := s.privateProject(t, loses)
		last := loses.enters(t, "ses_with_one_project", s.entrance(5), private)

		at := s.dispatch.RemovePerson(t, private, loses.name)
		requireCut(t, at, last)
		s.requireOut(t, last)
		loses.requireNoToken(t, last.name, private)
	})
	t.Run("a-limited-member", func(t *testing.T) {
		t.Parallel()
		loses := s.member(t, "limited-loses")
		listed, public := s.privateProject(t, loses), s.publicProject(t)
		named, unnamed := loses.enters(t, "ses_that_its_project_names", s.entrance(4), listed), loses.enters(t, "ses_that_no_project_names", s.entrance(5), public)

		at := s.dispatch.Limit(t, loses.name)
		requireCut(t, at, named, unnamed)
		back := s.requireBack(t, named, loses.token(t, named.pathSession, "native", listed), at)
		s.requireOut(t, named, unnamed)
		loses.requireNoToken(t, unnamed.name, public)
		loses.requireNoToken(t, unnamed.name)
		s.requireStay(t, []inside{named, unnamed}, back)
	})
	t.Run("a-project-turned-private", func(t *testing.T) {
		t.Parallel()
		s.dispatch.AddProject(t, turnedProject, projectOwner)
		keeps, unknown, public := s.member(t, "turned-keeps"), s.withoutAnAccount(t, "turned-unknown"), s.publicProject(t)
		s.dispatch.AddPerson(t, turnedProject, keeps.name)
		mayStillSee := keeps.enters(t, "ses_that_may_still_see", s.entrance(0), turnedProject)
		mail := s.keepMail(t, mayStillSee.pathSession)
		mail.readBy(t, mayStillSee.conn)
		ofNobody := unknown.enters(t, "ses_without_an_account", s.entrance(1), turnedProject)
		elsewhere := keeps.enters(t, "ses_that_names_another", s.entrance(2), public)
		p := s.sessionOf(t, turnedAccount, "ses_of_a_service")
		token, _, _ := p.token(t, s.nextCopy())
		ofService := s.enter(t, p, s.entrance(3), token, "native")
		lost := []inside{mayStillSee, ofNobody, ofService}

		at := s.dispatch.MakePrivate(t, turnedProject)
		requireCut(t, at, lost...)
		backAgain := s.requireBack(t, mayStillSee, keeps.token(t, mayStillSee.pathSession, "native", turnedProject), at)
		mail.readBy(t, backAgain.conn)
		token, _, _ = p.token(t, s.nextCopy())
		serviceAgain := s.requireBack(t, ofService, token, at)
		s.requireOut(t, lost...)
		unknown.requireNoToken(t, ofNobody.name, turnedProject)
		s.requireStay(t, lost, elsewhere, backAgain, serviceAgain)
		mail.requireAll(t)
	})
}

func TestALossTakenByACopyWithoutAHubIsCut(t *testing.T) {
	t.Parallel()
	s := newLossStand(t)
	s.startCutting(t, []string{offersNative, startsOnNative})
	alone := s.startWithoutAHub(t, offersNative, startsOnNative, namesPrograms)
	s.sendNotesTo(t, alone)
	loses, keeps := s.member(t, "door-loses"), s.member(t, "door-keeps")
	public := s.publicProject(t)
	elsewhere := loses.enters(t, "ses_with_a_public_project", s.entrance(1), public)
	service, serviceSince := requireServiceIn(t, s.hubs[2].URL(), s.platformToken(t, cutReader), "a platform service"), time.Now()

	t.Run("a-plain-loss", func(t *testing.T) {
		private := s.privateProject(t, loses, keeps)
		lost, other := loses.enters(t, "ses_plain", s.entrance(0), private), keeps.enters(t, "ses_of_another_person", s.entrance(1), private)

		requireCut(t, s.dispatch.RemovePerson(t, private, loses.name), lost)
		s.requireOut(t, lost)
		s.requireStay(t, []inside{lost}, other, elsewhere)
	})
	t.Run("a-sign-in-judged-before-the-loss-and-answered-after-it", func(t *testing.T) {
		const hubWaits, looked, beforeTheLook = 1700 * time.Millisecond, 1200 * time.Millisecond, 300 * time.Millisecond
		by, tries := s.entrance(2), 0
		testwait.UntilPolling(t, pathAskEvery, "a sign-in that is held across the first look and is admitted", func() (string, bool) {
			tries++
			private := s.privateProject(t, loses)
			lost := loses.enters(t, fmt.Sprintf("ses_held_%d", tries), by, private)
			lost.conn.Close()
			s.dispatch.StopSending()
			_, earlier := s.end(t, map[string]any{"pod_uid": uuid.NewString()})
			s.awaitRow(t, earlier, "to be found", `found_at is not null`)
			lastLook := valueOf[time.Time](t, s.cutStand, `select found_at from nats_cuts where number = $1`, earlier)
			held := s.door.holdNextAnswer()
			awaitTime(t, lastLook.Add(lookEvery-beforeTheLook))
			signing := lost.signInMeanwhileAt(by.url, lost.token)
			testwait.Receive(t, "the sign-in to be judged", held.judged)
			judged := time.Now()
			at := s.dispatch.RemovePerson(t, private, loses.name)
			s.sendNotesTo(t, alone)
			found := testwait.Holds(time.Until(judged.Add(hubWaits-looked)), 5*time.Millisecond, func() bool {
				_, all := s.openEnds(t, lost)
				return all > 0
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
			requireCutInTime(t, in.conn, at, lost.name)
			return "no look was over while the answer was held", found
		})
	})
	t.Run("one-server-answers-five-seconds-late", func(t *testing.T) {
		private := s.privateProject(t, loses)
		by := s.entrance(3)
		lost := loses.enters(t, "ses_at_a_late_server", by, private)
		s.door.delayListsOf(by.server)
		defer s.door.delayListsOf("")

		requireCut(t, s.dispatch.RemovePerson(t, private, loses.name), lost)
		s.requireOut(t, lost)
	})
	s.requireStays(t, elsewhere.conn, elsewhere.since, elsewhere.name)
	s.requireStays(t, service, serviceSince, "a platform service")
}

func TestALossWaitsForWhatIsAway(t *testing.T) {
	t.Parallel()
	s := newLossStand(t)
	entry := map[string]listEntry{awayAccount: {oauthwire.ProjectScopeNamed, "", "away-limited@example.com"}}
	copies := s.withEntries(entry, entry)
	s.startCutting(t, copies...)
	s.sendNotesTo(t, s.brokers[0])
	limited, loses, keeps := s.member(t, "away-limited"), s.member(t, "away-loses"), s.member(t, "away-keeps")
	private, public := s.privateProject(t, limited, loses, keeps), s.publicProject(t)
	pod := s.sessionOf(t, awayAccount, "ses_of_a_limited_members_pod")
	ofLimited, lost := limited.enters(t, "ses_of_a_limited_member", s.entrance(0), private), loses.enters(t, "ses_that_loses_meanwhile", s.entrance(3), private)
	stay := []inside{keeps.enters(t, "ses_of_another_person", s.entrance(1), private), loses.enters(t, "ses_with_a_public_project", s.entrance(2), public)}
	service, serviceSince := requireServiceIn(t, s.hubs[2].URL(), s.platformToken(t, cutReader), "a platform service"), time.Now()
	waysToAGoodToken := func(broker *brokerProcess, box string) []string {
		good := []string{}
		for _, ask := range []struct {
			way  string
			key  *ecdsa.PrivateKey
			form url.Values
		}{
			{"a machine that they logged in", limited.key, limited.asks("ses_without_a_project")},
			{"a pod of theirs", pod.proof, pod.form(t)},
			{"their own sign-in", proofKey(t), signInForm(
				mintPersonToken(t, s.google, s.googleKey, limited.name, deviceAudience, true, signInDomain),
				mintMachineToken(t, s.google, s.googleKey, pinnedFleetAccount, machineAudience, true, fleetCloudProject, fleetInstanceName), box)},
		} {
			_, answer := newLiveBroker(broker.Addr, ask.key).exchange(t, ask.form)
			token, _ := answer["access_token"].(string)
			if token == "" {
				continue
			}
			if _, read := newPlainBroker(broker.Addr).introspect(t, token, accountToken(t, s.cluster, s.key, apiAccount)); read["active"] == true {
				good = append(good, ask.way)
			}
		}
		return good
	}
	if good := waysToAGoodToken(s.brokers[0], "away-box"); len(good) != 3 {
		t.Fatalf("a full member gets a good token without a project by %q alone, want all three ways", good)
	}
	requireCut(t, s.dispatch.Limit(t, limited.name), ofLimited)

	for _, broker := range s.brokers {
		stopBroker(t, broker)
	}
	s.brokers = nil
	s.dispatch.RemovePerson(t, private, loses.name)
	s.dispatch.StopRoutes()
	s.startCutting(t, copies...)
	back := time.Now()
	s.sendNotesTo(t, s.brokers[0])
	requireCut(t, back, lost)
	s.requireOut(t, lost)
	for i, broker := range s.brokers {
		if good := waysToAGoodToken(broker, fmt.Sprintf("away-box-%d", i)); len(good) > 0 {
			t.Errorf("while Dispatch is away, copy %d of the broker gives a limited member a good token without a project by %q, want none", i, good)
		}
	}
	s.requireStay(t, []inside{lost}, stay...)
	s.requireStays(t, service, serviceSince, "a platform service")
}

func TestWithoutContactASessionEndsWithItsToken(t *testing.T) {
	t.Parallel()
	const tokenLives = 15 * time.Second
	s := withDispatch(t, &cutStand{pathStand: newPathStandWithDeployedTimes(t)})
	s.env = append(s.env, fmt.Sprintf("BROKER_ACCESS_TOKEN_SECONDS=%d", int(tokenLives.Seconds())))
	s.start(t, []string{offersNative, startsOnNative})
	s.sendNotesTo(t, s.brokers[0])
	loses := s.member(t, "untold-loses")
	private := s.privateProject(t, loses)
	s.dispatch.StopSending()

	asked := time.Now()
	lost := loses.enters(t, "ses_untold", entrance{transport: "tcp", url: s.hub}, private)
	s.dispatch.RemovePerson(t, private, loses.name)
	s.dispatch.StopRoutes()
	testwait.WithinPolling(t, time.Until(lost.since.Add(tokenLives+2*time.Second)), 10*time.Millisecond, "the session to end with its token", lost.conn.IsClosed)
	if stood := time.Since(asked); stood < tokenLives-2*time.Second {
		t.Errorf("the session ended after %s though the broker was told of no loss, want it to end with its token, after %s", stood.Round(time.Millisecond), tokenLives)
	}
	lost.refused(t, lost.token, "by the token that has ended")
}
