package closer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

const (
	endedPath = "envoy-path:00000000000000000000000000000001"
	otherPath = "envoy-path:00000000000000000000000000000002"
	past      = 6 * time.Second
)

type cuts struct {
	mu       sync.Mutex
	seen     []Cut
	signedIn []string
	unnamed  []string
}

func (c *cuts) keep(server string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.signedIn = append(c.signedIn, server)
}

func (c *cuts) kept() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.signedIn)
}

func (c *cuts) meet(unnamed string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.unnamed = append(c.unnamed, unnamed)
}

func (c *cuts) met() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.unnamed)
}

func (c *cuts) add(cut Cut) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seen = append(c.seen, cut)
}

func (c *cuts) all() []Cut {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.seen)
}

func (c *cuts) of(t testing.TB, server string, connection uint64) Cut {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the cut of connection %d of %s", connection, server), func() (Cut, bool) {
		all := c.all()
		at := slices.IndexFunc(all, func(cut Cut) bool { return cut.Server == server && cut.Connection == connection })
		if at < 0 {
			return Cut{}, false
		}
		return all[at], true
	})
}

func startCloser(t *testing.T, h *hub, d *door, on clock.Clock, servers []string, services ...string) (*Closer, *cuts) {
	t.Helper()
	seen := &cuts{}
	c, err := New(Options{URL: d.url, Login: append(h.cutLogin(), nats.Timeout(testwait.Margin())), Servers: servers, Services: services, Clock: on, SignedIn: seen.keep, Unnamed: seen.meet, Cut: seen.add})
	require.NoError(t, err)
	run(t, c)
	return c, seen
}

func run(t *testing.T, c *Closer) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		c.Run(ctx)
	}()
	t.Cleanup(func() {
		stop()
		testwait.ReceiveInCleanup(t, "the closer to end", ended)
	})
}

func awaitHeld(t *testing.T, c *Closer, unheld ...string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the closer to hold a connection to each server but %v", unheld), func() ([]string, bool) {
		now := c.unheld()
		return now, slices.Equal(now, unheld)
	})
}

func lookOver(t *testing.T, c *Closer, rows ...Row) Report {
	t.Helper()
	report, err := c.Look(testwait.Context(t), rows)
	require.NoError(t, err)
	require.Len(t, report.States, len(rows))
	return report
}

func patient(t *testing.T) clock.Clock { return clocktest.TimeoutsAtGiveUp(t, clock.Real()) }

func TestALookCutsWhatARowNamesAndNothingElse(t *testing.T) {
	t.Parallel()
	const service = "fanout/system:serviceaccount:example-ns:example"
	staticSeed, staticKey := testnats.User(t)
	h := startHub(t, testnats.StaticUser{NKey: staticKey, Publish: []string{"mail.>"}, Subscribe: []string{"mail.>"}})
	d := startDoor(t, h, eachTwice(h))
	c, seen := startCloser(t, h, d, patient(t), h.names, service)
	awaitHeld(t, c)

	named := h.connect(t, "n1", login{name: "session/one", labels: []string{"envoy-token:1", endedPath}})
	elsewhere := h.connect(t, "n3", login{name: "session/one", labels: []string{endedPath}})
	unlabelled := h.connect(t, "n2", login{name: "session/two"})
	bare := h.connect(t, "n2", login{name: service})
	younger := h.connect(t, "n1", login{name: "session/three", labels: []string{otherPath}})
	stranger := h.connect(t, "n2", login{name: "guest/four", clientName: "session/four"})
	static := newClient(t, "n3", signIn(t, h.urls["n3"], testnats.SeedOption(t, staticSeed), nats.Name("session/five")))
	const gone, queued = 424242, 4321
	d.change(func(server string, data map[string]any) {
		listed := data["connections"].([]any)
		for _, each := range listed {
			connection := each.(map[string]any)
			if server != "n1" || uint64(connection["cid"].(float64)) != named.id {
				continue
			}
			connection["pending_bytes"] = queued
			left := map[string]any{"cid": gone, "start": connection["start"], "tags": connection["tags"], "authorized_user": connection["authorized_user"]}
			data["connections"], data["num_connections"], data["total"] = append(listed, left), len(listed)+1, len(listed)+1
			break
		}
	})

	first := Row{Number: 7, Label: endedPath, Cause: "a path changed", Age: 0}
	later := Row{Number: 8, Label: otherPath, Age: time.Hour}
	report := lookOver(t, c, first, later)
	require.Equal(t, []State{ConnectionStays, Finished}, report.States)
	require.Empty(t, report.Silent)
	require.Empty(t, report.Unnamed)
	require.Empty(t, report.Unheld)
	for _, each := range []*client{named, elsewhere, unlabelled, bare} {
		each.awaitCut(t)
	}

	cut := seen.of(t, "n1", named.id)
	require.NoError(t, cut.Err)
	require.Equal(t, Cut{Server: "n1", Connection: named.id, User: "session/one", Rows: []Row{first}, PendingBytes: queued}, cut)
	require.True(t, seen.of(t, "n2", unlabelled.id).Unlabelled)
	require.True(t, seen.of(t, "n2", bare.id).Unlabelled)
	require.Error(t, seen.of(t, "n1", gone).Err, "the server ended a connection that it does not have")

	d.change(nil)
	const longestSignIn = 4 * time.Second
	report = lookOver(t, c, Row{Number: 6, Label: endedPath, Age: longestSignIn}, Row{Number: 7, Label: endedPath, Age: settle - time.Millisecond}, Row{Number: 9, Label: endedPath, Age: settle})
	require.Equal(t, []State{Waiting, Waiting, Finished}, report.States)
	for name, each := range map[string]*client{"younger than its row": younger, "named by its client alone": stranger, "a static user": static} {
		require.False(t, each.IsClosed(), "a connection was cut that is %s", name)
	}
	require.Len(t, seen.all(), 5)
}

func TestAServerThatTheSettingDoesNotNameHoldsARowOpen(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	d := startDoor(t, h, func(dial int) string { return []string{"n3", "n3", "n1", "n2"}[dial%4] })
	c, seen := startCloser(t, h, d, patient(t), []string{"n1", "n2"})
	awaitHeld(t, c)
	require.Equal(t, []string{"n3"}, seen.met(), "the servers outside the setting that are told of")
	session := h.connect(t, "n1", login{name: "session/one", labels: []string{endedPath}})

	report := lookOver(t, c, Row{Label: endedPath, Age: 0})
	require.Equal(t, []string{"n3"}, report.Unnamed)
	session.awaitCut(t)
	report = lookOver(t, c, Row{Label: endedPath, Age: past})
	require.Equal(t, []State{ServerUnnamed}, report.States)
	require.Equal(t, []string{"n3"}, report.Unnamed)
	testwait.Until(t, "the closer to keep one connection to each named server alone", func() (map[string]int, bool) {
		standing := d.standing()
		return standing, len(standing) == 2 && standing["n1"] == 1 && standing["n2"] == 1
	})
}

func TestAServerThatIsTakenOutOfTheSettingHoldsNoRowOpen(t *testing.T) {
	t.Parallel()
	const gone = "n4"
	h := startHub(t)
	d := startDoor(t, h, eachTwice(h))
	row := Row{Label: endedPath, Age: time.Hour}
	before, _ := startCloser(t, h, d, clock.Real(), append(slices.Clone(h.names), gone))
	awaitHeld(t, before, gone)
	testwait.Until(t, "a look that hears each server but the one that is gone", func() ([]string, bool) {
		report := lookOver(t, before, row)
		require.NotEqual(t, Finished, report.States[0])
		return report.Silent, slices.Equal(report.Silent, []string{gone})
	})
	after, _ := startCloser(t, h, d, patient(t), h.names)
	awaitHeld(t, after)
	require.Equal(t, []State{Finished}, lookOver(t, after, row).States)
}

func TestASessionBehindABrokenLinkIsCutWithinTenSeconds(t *testing.T) {
	t.Parallel()
	h := startLine(t)
	d := startDoor(t, h, eachTwice(h))
	session := h.connect(t, "n2", login{name: "session/one", labels: []string{endedPath}})
	c, _ := startCloser(t, h, d, clock.Real(), h.names)
	found := time.Now()
	for !session.IsClosed() && time.Since(found) < 10*time.Second {
		lookOver(t, c, Row{Label: endedPath, Age: time.Since(found)})
	}
	require.True(t, session.IsClosed(), "the session behind the broken link still stands after %s", time.Since(found))
}

func TestAThousandConnectionsOfOneRecordAreCutWithinTenSeconds(t *testing.T) {
	t.Parallel()
	t.Run("one record", func(t *testing.T) { cutAThousand(t, func(int) string { return endedPath }) })
	t.Run("a record for each connection", func(t *testing.T) {
		cutAThousand(t, func(connection int) string { return fmt.Sprintf("envoy-path:%032x", connection) })
	})
}

func cutAThousand(t *testing.T, recordOf func(connection int) string) {
	t.Helper()
	h := startHub(t)
	d := startDoor(t, h, eachTwice(h))
	c, seen := startCloser(t, h, d, patient(t), h.names)
	awaitHeld(t, c)
	const total, together = 1000, 40
	clients := make([]*client, total)
	next := make(chan int)
	var signIns sync.WaitGroup
	for range together {
		signIns.Go(func() {
			for i := range next {
				server := h.names[i%len(h.names)]
				conn, err := nats.Connect(h.urls[server], nats.Token(h.token(login{name: fmt.Sprintf("session/%d", i), labels: []string{recordOf(i)}})),
					nats.NoReconnect(), nats.Timeout(testwait.Margin()))
				if err != nil {
					t.Errorf("sign session %d in: %v", i, err)
					continue
				}
				clients[i] = &client{Conn: conn, server: server}
			}
		})
	}
	for i := range total {
		next <- i
	}
	close(next)
	signIns.Wait()
	t.Cleanup(func() {
		for _, each := range clients {
			if each != nil {
				each.Close()
			}
		}
	})
	if t.Failed() {
		t.FailNow()
	}

	var rows []Row
	var states []State
	for i := range total {
		if label := recordOf(i); i == 0 || label != rows[0].Label {
			rows, states = append(rows, Row{Number: int64(i), Label: label}), append(states, ConnectionStays)
		}
	}
	began := time.Now()
	require.Equal(t, states, lookOver(t, c, rows...).States)
	testwait.Until(t, "every connection of the records to be cut", func() (int, bool) {
		left := 0
		for _, each := range clients {
			if !each.IsClosed() {
				left++
			}
		}
		return left, left == 0
	})
	took := time.Since(began)
	require.Less(t, took, 10*time.Second)
	lists, surveys := d.questions()
	require.Equal(t, len(h.names), lists, "the lists asked for in one look")
	require.Equal(t, len(h.names), surveys, "the surveys of one look")
	testwait.Until(t, "the answer to each cut", func() (int, bool) { return len(seen.all()), len(seen.all()) == total })
	for _, cut := range seen.all() {
		require.NoError(t, cut.Err)
	}
	t.Logf("%d connections were cut in %s", total, took)
}

type stepped struct {
	*Closer
	fake *clocktest.Fake
	door *door
	seen *cuts
}

func startStepped(t *testing.T, h *hub, d *door, servers []string, unheld ...string) *stepped {
	t.Helper()
	fake := clocktest.New(time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC))
	c, seen := startCloser(t, h, d, fake, servers)
	awaitHeld(t, c, unheld...)
	s := &stepped{Closer: c, fake: fake, door: d, seen: seen}
	s.passWait(t)
	if len(unheld) > 0 {
		for _, pause := range shorterPauses {
			s.awaitPause(t, pause)
			fake.Advance(pause)
			s.passWait(t)
		}
		s.awaitPause(t, redialPause)
	}
	return s
}

var shorterPauses = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second}

func (s *stepped) passWait(t *testing.T) {
	t.Helper()
	s.fake.AwaitArmedAt(t, "the wait after the dials", s.fake.Now().Add(redialWait))
	s.fake.Advance(redialWait)
}

func (s *stepped) awaitPause(t *testing.T, pause time.Duration) {
	t.Helper()
	s.fake.AwaitArmedAt(t, fmt.Sprintf("the pause of %s of the dials", pause), s.fake.Now().Add(pause))
}

func (s *stepped) pause(t *testing.T) time.Duration {
	t.Helper()
	var pause time.Duration
	s.fake.AwaitArmedWhere(t, "the pause of the dials", func(armed []time.Time) bool {
		if len(armed) != 1 {
			return false
		}
		pause = armed[0].Sub(s.fake.Now())
		return true
	})
	return pause
}

func (s *stepped) look(t *testing.T, row Row, during func(), seconds ...[2]int) Report {
	t.Helper()
	return s.inquire(t, []Row{row}, nil, during, seconds...)
}

func (s *stepped) inquire(t *testing.T, rows []Row, inquiries []Inquiry, during func(), seconds ...[2]int) Report {
	t.Helper()
	before, _ := s.door.questions()
	reports := make(chan Report, 1)
	go func() {
		report, err := s.Look(context.Background(), rows, inquiries...)
		if err != nil {
			t.Errorf("look: %v", err)
		}
		reports <- report
	}()
	for i, second := range seconds {
		before += second[0]
		testwait.UntilBeforeAnswer(t, fmt.Sprintf("the lists of second %d to be asked for", i), "the look", reports, func() (int, bool) {
			lists, _ := s.door.questions()
			return lists, lists == before
		})
		if i == 0 && during != nil {
			during()
		}
		owed := s.fake.Now().Add(answerLife)
		s.fake.AwaitArmedWhere(t, fmt.Sprintf("all but %d answers of second %d to be read", second[1], i), func(armed []time.Time) bool {
			waiting := 0
			for _, at := range armed {
				if at.Equal(owed) {
					waiting++
				}
			}
			return waiting == second[1]
		})
		s.fake.AwaitArmedAt(t, "the end of the look's second", s.fake.Now().Add(answerWait))
		s.fake.Advance(answerWait)
	}
	return testwait.Receive(t, "the look to end", reports)
}

func TestAnAnswerThatComesLateCutsAndFinishesNothing(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	d := startDoor(t, h, eachTwice(h))
	s := startStepped(t, h, d, h.names)

	asked, answer := make(chan struct{}), make(chan struct{})
	signedIn := make(chan *nats.Conn, 1)
	token := h.token(login{name: "session/one", labels: []string{endedPath}, asked: asked, held: answer})
	go func() {
		conn, err := nats.Connect(h.urls["n3"], nats.UserInfo("session/one", token), nats.NoReconnect(), nats.Timeout(testwait.Margin()))
		if err != nil {
			t.Errorf("sign the session in: %v", err)
		}
		signedIn <- conn
	}()
	testwait.Receive(t, "the sign-in to be judged", asked)

	d.hold("n3")
	var session *nats.Conn
	report := s.look(t, Row{Label: endedPath, Age: 0}, func() {
		testwait.Until(t, "the server's first list to be held back", func() (int, bool) { return d.heldLists(), d.heldLists() == 1 })
		close(answer)
		session = testwait.Receive(t, "the session to be signed in", signedIn)
		t.Cleanup(session.Close)
	}, [2]int{3, 1}, [2]int{2, 2})
	require.Equal(t, []string{"n3"}, report.Silent)
	require.Equal(t, []State{ServerSilent}, report.States)

	s.fake.Advance(3 * time.Second)
	d.releaseFirstList()
	report = s.look(t, Row{Label: endedPath, Age: past}, nil, [2]int{3, 1}, [2]int{2, 2})
	require.False(t, session.IsClosed(), "the session was cut before an answer that names it had come")
	require.Equal(t, []State{ServerSilent}, report.States, "an answer to a question from before the 5 seconds finished the row")

	d.releaseAll()
	testwait.Eventually(t, "a late answer to cut the session", session.IsClosed)
	testwait.Eventually(t, "the server to say so", func() bool { return len(s.seen.all()) > 0 })
	report = s.look(t, Row{Label: endedPath, Age: past + 2*time.Second}, nil, [2]int{3, 0})
	require.Equal(t, []State{Finished}, report.States)
	require.Len(t, s.seen.all(), 1, "one connection was cut more than once")
	require.NoError(t, s.seen.all()[0].Err)
}

func TestAListWithFewerConnectionsThanItsTotalIsNoAnswer(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	d := startDoor(t, h, eachTwice(h))
	s := startStepped(t, h, d, h.names)
	session := h.connect(t, "n3", login{name: "session/one", labels: []string{endedPath}})
	d.change(func(server string, data map[string]any) {
		if server != "n3" {
			return
		}
		short := slices.DeleteFunc(data["connections"].([]any), func(each any) bool {
			return uint64(each.(map[string]any)["cid"].(float64)) == session.id
		})
		data["connections"], data["num_connections"] = short, len(short)
	})
	report := s.look(t, Row{Label: endedPath, Age: past}, nil, [2]int{3, 0}, [2]int{2, 0})
	require.Equal(t, []State{ServerSilent}, report.States)
	require.Equal(t, []string{"n3"}, report.Silent)
}

func TestTheCloserDialsUntilItHoldsEachServerAndWorksWithWhatItHas(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	d := startDoor(t, h, func(dial int) string { return h.names[dial/2%2] })
	s := startStepped(t, h, d, h.names, "n3")
	tries := triesPerServer * len(h.names) * (len(shorterPauses) + 1)
	require.Equal(t, tries, d.dialled())
	oneEach := func(names ...string) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("one connection to each of %v alone", names), func() (map[string]int, bool) {
			standing := d.standing()
			return standing, len(standing) == len(names) && !slices.ContainsFunc(names, func(name string) bool { return standing[name] != 1 })
		})
	}
	oneEach("n1", "n2")

	session := h.connect(t, "n3", login{name: "session/one", labels: []string{endedPath}})
	report := s.look(t, Row{Label: endedPath, Age: 0}, nil, [2]int{4, 0})
	require.Equal(t, []string{"n3"}, report.Unheld)
	require.Empty(t, report.Silent)
	session.awaitCut(t)
	report = s.look(t, Row{Label: endedPath, Age: past}, nil, [2]int{4, 0})
	require.Equal(t, []State{Finished}, report.States)
	require.Equal(t, tries, d.dialled(), "the closer dialled on in its pause")
	require.Equal(t, []string{"n1", "n2"}, s.seen.kept(), "the sign-ins that are told of")

	d.land(func(int) string { return "n2" })
	s.connectionTo("n1").Close()
	s.passWait(t)
	require.Equal(t, redialWait, s.pause(t), "the pause after a loss that ended the longest one")

	d.land(eachTwice(h))
	s.fake.Advance(redialWait)
	awaitHeld(t, s.Closer)
	oneEach("n1", "n2", "n3")

	s.passWait(t)
	s.lose(t, "n1")
	awaitHeld(t, s.Closer)
	oneEach("n1", "n2", "n3")
	s.passWait(t)

	d.land(func(dial int) string { return h.names[dial/2%2] })
	s.connectionTo("n3").Close()
	awaitHeld(t, s.Closer, "n3")
	s.passWait(t)
	s.awaitPause(t, shorterPauses[0])
}

func TestAnEndedConnectionIsGoneWithinTenSecondsOfTheHubsReturn(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	d := startDoor(t, h, func(int) string { return "" })
	fake := clocktest.New(time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC))
	c, seen := startCloser(t, h, d, fake, h.names)
	s := &stepped{Closer: c, fake: fake, door: d, seen: seen}
	for range len(shorterPauses) + 1 {
		s.passWait(t)
		fake.Advance(s.pause(t))
	}
	fake.AwaitArmedAt(t, "the last tries before the hub is back to fail", fake.Now().Add(redialWait))
	back := fake.Now()
	d.land(eachTwice(h))
	session := h.connect(t, "n3", login{name: "session/one", labels: []string{endedPath}})
	s.passWait(t)
	fake.Advance(s.pause(t))
	awaitHeld(t, c)
	const toOpen, toSignIn, untilTheNextLook = nats.DefaultTimeout, nats.DefaultTimeout, 2 * time.Second
	restOfTheDialUnderWay := max(toOpen, toSignIn)
	require.LessOrEqual(t, restOfTheDialUnderWay+fake.Now().Sub(back)+toOpen+toSignIn+untilTheNextLook, 10*time.Second, "the hub's return until the look that cuts")

	s.passWait(t)
	s.look(t, Row{Label: endedPath, Age: 0}, nil, [2]int{3, 0})
	session.awaitCut(t)
}

func TestACloserWithoutAConnectionTriesOnceInTwoSecondsAndIsInOnceItIsAdmitted(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	d := startDoor(t, h, eachTwice(h))
	h.refuse(true)
	fake := clocktest.New(time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC))
	c, seen := startCloser(t, h, d, fake, h.names)
	s := &stepped{Closer: c, fake: fake, door: d, seen: seen}
	const pauses = 10
	began := fake.Now()
	for range pauses {
		s.passWait(t)
		fake.Advance(s.pause(t))
	}
	fake.AwaitArmedAt(t, "the try after the last pause to be refused", fake.Now().Add(redialWait))
	require.Equal(t, pauses*2*time.Second, fake.Now().Sub(began), "the time of %d pauses", pauses)
	tries := d.dialled()
	require.Equal(t, 1+pauses, tries, "the sign-ins that the hub refused")

	h.refuse(false)
	d.land(func(dial int) string { return []string{"n1", "", "n2", "n3"}[(dial-tries)%4] })
	s.passWait(t)
	fake.Advance(s.pause(t))
	awaitHeld(t, c)
}

func (s *stepped) connectionTo(server string) *nats.Conn {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held[server]
}

func (s *stepped) lose(t *testing.T, server string) {
	t.Helper()
	conn := s.connectionTo(server)
	conn.Close()
	testwait.Eventually(t, "the closer to hold another connection to "+server, func() bool {
		held := s.connectionTo(server)
		return held != nil && held != conn
	})
}

func TestALookWithoutAConnectionOrARow(t *testing.T) {
	t.Parallel()
	c, err := New(Options{URL: "nats://127.0.0.1:1", Servers: []string{"n1", "n2"}, Clock: clock.Real(), SignedIn: func(string) {}, Cut: func(Cut) {}})
	require.NoError(t, err)
	report := lookOver(t, c, Row{Label: endedPath, Age: past})
	require.Equal(t, []State{ServerSilent}, report.States)
	require.Equal(t, []string{"n1", "n2"}, report.Silent)
	require.Equal(t, []string{"n1", "n2"}, report.Unheld)
	require.NoError(t, report.DialErr)
	require.Equal(t, Report{}, lookOver(t, c))
	run(t, c)
	testwait.Until(t, "a look to say why the closer has no connection", func() (error, bool) {
		err := lookOver(t, c, Row{Label: endedPath, Age: past}).DialErr
		return err, err != nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = c.Look(ctx, []Row{{Label: endedPath, Age: past}})
	require.ErrorIs(t, err, context.Canceled)
}

func TestAListOfServersThatCannotBeHeldIsRefused(t *testing.T) {
	t.Parallel()
	for name, servers := range map[string][]string{"none": nil, "one twice": {"n1", "n2", "n1"}, "one without a name": {"n1", ""}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := New(Options{URL: "nats://127.0.0.1:1", Servers: servers, Clock: clock.Real(), Cut: func(Cut) {}})
			require.Error(t, err)
		})
	}
}

func startLine(t *testing.T) *hub {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	servers, urls := map[string]*natsserver.Server{}, map[string]string{}
	routes := ""
	for _, name := range []string{"n3", "n1", "n2"} {
		dir := t.TempDir()
		config := filepath.Join(dir, "nats.conf")
		text := fmt.Sprintf("server_name: %q\nlisten: \"127.0.0.1:-1\"\ncluster { name: \"line\", listen: \"127.0.0.1:-1\", advertise: \"127.0.0.1:1\", no_advertise: true, routes: [ %s ] }\n%s",
			name, routes, testnats.CalloutAuthorization(keys))
		require.NoError(t, os.WriteFile(config, []byte(text), 0o600))
		opts, err := natsserver.ProcessConfigFile(config)
		require.NoError(t, err)
		opts.NoSigs = true
		server, _ := testnats.StartOptions(t, opts)
		servers[name], urls[name] = server, "nats://"+server.Addr().String()
		if name == "n3" {
			routes = fmt.Sprintf("%q", "nats-route://"+server.ClusterAddr().String())
		}
	}
	reaches := func(name string) []string {
		routez, err := servers[name].Routez(nil)
		require.NoError(t, err)
		var others []string
		for _, route := range routez.Routes {
			if !slices.Contains(others, route.RemoteName) {
				others = append(others, route.RemoteName)
			}
		}
		slices.Sort(others)
		return others
	}
	testwait.Until(t, "n3 to reach both other servers", func() ([]string, bool) {
		return reaches("n3"), slices.Equal(reaches("n3"), []string{"n1", "n2"})
	})
	require.Equal(t, []string{"n3"}, reaches("n1"))
	require.Equal(t, []string{"n3"}, reaches("n2"))
	return newHub(t, keys, urls)
}
