package api

import (
	"context"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestALiveSocketAsksForItsRoleAtEachRead: a socket outlives the switch and every restriction, so what it reads later runs
// as the role of then and not as the one of its upgrade.
func TestALiveSocketAsksForItsRoleAtEachRead(t *testing.T) {
	t.Parallel()
	for _, change := range []struct {
		name string
		make func(*testing.T, *store.Store)
	}{
		{"the switch is turned on", func(t *testing.T, database *store.Store) {
			seedExec(t, database, "turn the switch on", `update row_security_switch set turned_on_at = now()`)
		}},
		{"another project is private", seedProjectHiddenFromAlice},
	} {
		t.Run(change.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var roles []string
			observed := store.WithRequestViewerObserverForTest(t.Context(), func(_ context.Context, state store.RequestViewerStateForTest) {
				mu.Lock()
				defer mu.Unlock()
				if !slices.Contains(roles, state.Role) {
					roles = append(roles, state.Role)
				}
			})
			handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{lifetime: observed})
			seedExec(t, database, "leave the switch off, as it is released", `update row_security_switch set turned_on_at = null, seen_at = null`)
			before, after := createTestIssue(t, handler, "EARLY", "Read before the change"), createTestIssue(t, handler, "LATER", "Read after the change")
			server := httptest.NewServer(handler)
			testcleanup.Add(t, server.Close)
			client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live", asUser("alice")).servedBy(database).read()
			reads := func(when, issue, want string) {
				t.Helper()
				mu.Lock()
				roles = nil
				mu.Unlock()
				client.send(t, deliverySubscribe(issue, legionIssueSubscription(issue)))
				client.snapshot(t, issue)
				mu.Lock()
				defer mu.Unlock()
				if !slices.Equal(roles, []string{want}) {
					t.Errorf("%s, the socket reads %s as %q, want %s alone", when, issue, roles, want)
				}
			}
			reads("while nothing is hidden", before, store.OpenRole)
			change.make(t, database)
			reads("once "+change.name, after, store.RequestRole)
		})
	}
}
