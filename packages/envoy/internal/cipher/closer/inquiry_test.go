package closer

import (
	"cmp"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testwait"
)

func inquire(t *testing.T, c *Closer, rows []Row, inquiries ...Inquiry) Report {
	t.Helper()
	report, err := c.Look(testwait.Context(t), rows, inquiries...)
	require.NoError(t, err)
	report.Replies = sortedReplies(report)
	return report
}

func sortedReplies(report Report) []Reply {
	replies := slices.SortedFunc(slices.Values(report.Replies), func(a, b Reply) int {
		return cmp.Or(cmp.Compare(a.Look, b.Look), cmp.Compare(a.Question, b.Question), cmp.Compare(a.Server, b.Server))
	})
	return slices.Compact(replies)
}

func requireStanding(t *testing.T, seen *cuts, clients ...*client) {
	t.Helper()
	for _, each := range clients {
		require.NoError(t, each.FlushTimeout(testwait.Margin()), "a connection that an inquiry named does not work any more")
	}
	require.Empty(t, seen.all(), "an inquiry had a connection ended")
}

func TestSessionObservationNeverCuts(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	t.Run("each-connection-of-the-session-shows", func(t *testing.T) {
		t.Parallel()
		d := startDoor(t, h, eachTwice(h))
		c, seen := startCloser(t, h, d, patient(t), h.names)
		awaitHeld(t, c)
		labelled := h.connect(t, "n3", login{name: "session/shown-labelled", labels: []string{otherPath}})
		bare := h.connect(t, "n1", login{name: "session/shown-bare"})
		neighbour := h.connect(t, "n2", login{name: "session/shown-labelled-too", labels: []string{otherPath}})
		first := Inquiry{Look: "a", Question: 1, Session: "shown-labelled", Servers: h.names}
		second := Inquiry{Look: "b", Question: 2, Session: "shown-bare", Servers: h.names}
		toFirst := []Reply{{"a", 1, "n1", false}, {"a", 1, "n2", false}, {"a", 1, "n3", true}}
		toSecond := []Reply{{"b", 2, "n1", true}, {"b", 2, "n2", false}, {"b", 2, "n3", false}}

		require.Equal(t, toFirst, inquire(t, c, nil, first).Replies)
		require.Equal(t, slices.Concat(toFirst, toSecond), inquire(t, c, nil, first, second).Replies)

		gone := h.connect(t, "n2", login{name: "session/shown-ended", labels: []string{endedPath}})
		report := inquire(t, c, []Row{{Label: "envoy-path:none", Age: past}}, first)
		require.Equal(t, toFirst, report.Replies)
		require.Equal(t, []State{Finished}, report.States)
		requireStanding(t, seen, labelled, bare, neighbour, gone)

		report = inquire(t, c, []Row{{Label: endedPath}}, first)
		gone.awaitCut(t)
		bare.awaitCut(t)
		require.Equal(t, toFirst, report.Replies)
		require.Equal(t, gone.id, seen.of(t, "n2", gone.id).Connection)
		require.True(t, seen.of(t, "n1", bare.id).Unlabelled)
		require.Len(t, seen.all(), 2, "a look for a row and an inquiry ended more than the row's connection and the one without a label")
		for _, each := range []*client{labelled, neighbour} {
			require.NoError(t, each.FlushTimeout(testwait.Margin()))
		}
	})
	t.Run("a-sign-in-that-is-not-judged-yet-does-not-show", func(t *testing.T) {
		t.Parallel()
		d := startDoor(t, h, eachTwice(h))
		c, seen := startCloser(t, h, d, patient(t), h.names)
		awaitHeld(t, c)
		asked, answer := make(chan struct{}), make(chan struct{})
		signedIn := make(chan *nats.Conn, 1)
		var signing sync.WaitGroup
		judge := sync.OnceFunc(func() { close(answer) })
		t.Cleanup(func() {
			judge()
			signing.Wait()
		})
		const user = "session/not-judged"
		token := h.token(login{name: user, labels: []string{otherPath}, asked: asked, held: answer})
		signing.Go(func() {
			conn, err := nats.Connect(h.urls["n2"], nats.UserInfo(user, token), nats.NoReconnect(), nats.Timeout(testwait.Margin()))
			if err != nil {
				t.Errorf("sign the session in: %v", err)
			}
			signedIn <- conn
		})
		testwait.Receive(t, "the sign-in to be judged", asked)
		inquiry := Inquiry{Look: "a", Question: 1, Session: "not-judged", Servers: h.names}
		require.Equal(t, []Reply{{"a", 1, "n1", false}, {"a", 1, "n2", false}, {"a", 1, "n3", false}}, inquire(t, c, nil, inquiry).Replies)
		judge()
		conn := testwait.Receive(t, "the session to be signed in", signedIn)
		t.Cleanup(conn.Close)
		require.Equal(t, []Reply{{"a", 1, "n1", false}, {"a", 1, "n2", true}, {"a", 1, "n3", false}}, inquire(t, c, nil, inquiry).Replies)
		require.False(t, conn.IsClosed())
		require.Empty(t, seen.all())
	})
	t.Run("only-the-named-servers-are-asked", func(t *testing.T) {
		t.Parallel()
		d := startDoor(t, h, eachTwice(h))
		c, _ := startCloser(t, h, d, patient(t), h.names)
		awaitHeld(t, c)
		before, _ := d.questions()
		report := inquire(t, c, nil, Inquiry{Look: "a", Question: 1, Session: "nobody", Servers: []string{"n2"}}, Inquiry{Look: "b", Question: 2, Session: "nobody-else"})
		require.Equal(t, []Reply{{"a", 1, "n2", false}}, report.Replies)
		require.Empty(t, report.Silent)
		require.Empty(t, report.Unnamed)
		after, _ := d.questions()
		require.Equal(t, before+1, after, "servers that owe no answer were asked")
	})
	t.Run("the-responder-report-leaves-inquiry-servers-unchanged", func(t *testing.T) {
		t.Parallel()
		d := startDoor(t, h, eachTwice(h))
		c, seen := startCloser(t, h, d, patient(t), h.names)
		awaitHeld(t, c)
		session := h.connect(t, "n3", login{name: "session/report-only", labels: []string{otherPath}})
		before, _ := d.questions()
		inquiry := Inquiry{Look: "a", Question: 1, Session: "report-only", Servers: []string{"n2"}}
		report, err := c.LookAtAllServers(testwait.Context(t), nil, inquiry)
		require.NoError(t, err)
		require.Empty(t, report.Silent)
		after, _ := d.questions()
		require.Equal(t, before+len(h.names), after, "the report did not obtain a whole list from each server")
		require.Equal(t, []Reply{{"a", 1, "n2", false}}, sortedReplies(report))
		requireStanding(t, seen, session)
	})
	t.Run("a-part-of-a-list-shows-a-connection-and-never-that-there-is-none", func(t *testing.T) {
		t.Parallel()
		d := startDoor(t, h, eachTwice(h))
		c, seen := startCloser(t, h, d, clock.Real(), h.names)
		awaitHeld(t, c)
		session := h.connect(t, "n1", login{name: "session/in-a-part", labels: []string{otherPath}})
		d.change(func(_ string, data map[string]any) { data["total"] = data["total"].(float64) + 1 })
		report := inquire(t, c, nil, Inquiry{Look: "a", Question: 1, Session: "in-a-part", Servers: h.names})
		require.Equal(t, []Reply{{"a", 1, "n1", true}}, report.Replies)
		require.Equal(t, h.names, report.Silent)
		requireStanding(t, seen, session)
	})
	t.Run("a-server-that-the-setting-does-not-name-is-told", func(t *testing.T) {
		t.Parallel()
		d := startDoor(t, h, func(dial int) string { return []string{"n3", "n1", "n2"}[dial%3] })
		named := []string{"n1", "n2"}
		c, _ := startCloser(t, h, d, patient(t), named)
		awaitHeld(t, c)
		report := inquire(t, c, nil, Inquiry{Look: "a", Question: 1, Session: "nobody", Servers: named[:1]})
		require.Equal(t, []string{"n3"}, report.Unnamed)
	})
}

func TestALateAnswerToAnInquiryCounts(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	d := startDoor(t, h, eachTwice(h))
	s := startStepped(t, h, d, h.names)
	session := h.connect(t, "n3", login{name: "session/late", labels: []string{otherPath}})
	first := []Inquiry{
		{Look: "a", Question: 1, Session: "late", Servers: h.names},
		{Look: "b", Question: 1, Session: "nobody", Servers: h.names},
	}

	d.hold("n3")
	report := s.inquire(t, nil, first, nil, [2]int{3, 1}, [2]int{2, 2})
	require.Equal(t, []string{"n3"}, report.Silent)
	require.Equal(t, []Reply{{"a", 1, "n1", false}, {"a", 1, "n2", false}, {"b", 1, "n1", false}, {"b", 1, "n2", false}}, sortedReplies(report))

	s.fake.Advance(time.Minute)
	d.releaseAll()
	testwait.Until(t, "the late answers to be read", func() (int, bool) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return len(s.replies), len(s.replies) == 6
	})
	report = s.inquire(t, nil, []Inquiry{{Look: "b", Question: 2, Session: "nobody", Servers: []string{"n1"}}}, nil, [2]int{1, 0})
	require.Equal(t, []Reply{{"a", 1, "n3", true}, {"b", 1, "n3", false}, {"b", 2, "n1", false}}, sortedReplies(report))
	report = s.inquire(t, nil, []Inquiry{{Look: "b", Question: 2, Session: "nobody", Servers: []string{"n2"}}}, nil, [2]int{1, 0})
	require.Equal(t, []Reply{{"b", 2, "n2", false}}, sortedReplies(report), "an answer was told two times")
	requireStanding(t, s.seen, session)
}
