package closer

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
)

func TestPredicateCutLeavesStaticUsersAndNewerConnectionsAlone(t *testing.T) {
	t.Parallel()
	seed, key := testnats.User(t)
	h := startHub(t, testnats.StaticUser{NKey: key, Publish: []string{"mail.>"}, Subscribe: []string{"mail.>"}})
	d := startDoor(t, h, eachTwice(h))
	c, seen := startCloser(t, h, d, patient(t), h.names)
	awaitHeld(t, c)
	lost := h.connect(t, "n1", login{name: "session/lost", clientName: "ordinary-name", labels: []string{endedPath}})
	kept := h.connect(t, "n2", login{name: "session/kept", labels: []string{otherPath}})
	newer := h.connect(t, "n2", login{name: "session/newer", labels: []string{endedPath}})
	stranger := h.connect(t, "n3", login{name: "guest/one", clientName: "session/pretend", labels: []string{endedPath}})
	static := newClient(t, "n3", signIn(t, h.urls["n3"], testnats.SeedOption(t, seed), nats.Name("session/pretend-static")))
	var candidates []string
	var mu sync.Mutex
	row := Row{Number: 91, Age: time.Second, Holds: func(conn Connection) bool {
		mu.Lock()
		candidates = append(candidates, conn.User)
		mu.Unlock()
		return slices.Contains(conn.Labels, endedPath)
	}}
	d.change(func(server string, data map[string]any) {
		for _, raw := range data["connections"].([]any) {
			conn := raw.(map[string]any)
			cid := uint64(conn["cid"].(float64))
			if server == "n2" && cid == newer.id {
				conn["start"] = data["now"]
			} else if server == "n1" && cid == lost.id {
				now, err := time.Parse(time.RFC3339Nano, data["now"].(string))
				require.NoError(t, err)
				conn["start"] = now.Add(-time.Minute).Format(time.RFC3339Nano)
			}
		}
	})
	found := time.Now().Add(-row.Age)
	report := lookOver(t, c, row)
	require.Equal(t, []State{ConnectionStays}, report.States)
	lost.awaitCut(t)
	require.NoError(t, seen.of(t, "n1", lost.id).Err)
	for name, client := range map[string]*client{"retained authority": kept, "newer connection": newer, "client-chosen session name": stranger, "static user": static} {
		require.False(t, client.IsClosed(), "predicate cut %s", name)
	}
	mu.Lock()
	require.NotContains(t, candidates, "guest/one", "authenticated-candidates: a non-session reached the predicate")
	require.NotContains(t, candidates, "session/pretend-static", "authenticated-candidates: a static user's client name reached the predicate")
	mu.Unlock()
	lists, surveys := d.questions()
	require.Equal(t, len(h.names), lists, "one census serves the predicate rows")
	require.Equal(t, len(h.names), surveys)
	reconnected := h.connect(t, "n1", login{name: "session/lost", labels: []string{endedPath}})
	lookOver(t, c, Row{Number: row.Number, Age: time.Since(found), Holds: row.Holds})
	require.False(t, reconnected.IsClosed(), "same-session-reconnect: the still-open row cut the new connection")
	reconnected.Close()
	d.change(nil)
	report = lookOver(t, c, Row{Number: row.Number, Age: time.Hour, Holds: func(conn Connection) bool {
		return conn.User != "session/newer" && slices.Contains(conn.Labels, endedPath)
	}})
	require.Equal(t, []State{Finished}, report.States)
}
