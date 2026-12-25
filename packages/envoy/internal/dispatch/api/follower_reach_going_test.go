package api

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestGoingPlanLookupHidesUnreachableFollowers(t *testing.T) {
	t.Parallel()
	fixture := newFollowerReachFixture(t, false)
	for _, id := range []string{privateFollower, publicFollower, unregisteredFollower} {
		seedExec(t, fixture.database, "stored ask follower", `insert into ask_followers (ask_id, session_id) values ($1, $2)`, fixture.askID, id)
	}
	for _, tc := range []struct {
		name string
		sees []string
		want []string
	}{
		{"owner", []string{"TEST", privateTestProject}, []string{privateFollower, publicFollower}},
		{"restricted", []string{"TEST"}, []string{publicFollower}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			viewer := model.Viewer{Person: followerReader, Sees: tc.sees, AnyPrivate: true, Open: true}
			lookup := &planBackend{server: fixture.server, q: fixture.database.Pool, viewer: viewer, visibility: access.VisibilityArgument(viewer)}
			body, err := lookup.read(t.Context(), "ask_followers", fixture.askID)
			if err != nil {
				t.Fatalf("read stored ask followers: %v", err)
			}
			var result struct{ Followers []model.AskFollower }
			if err := json.Unmarshal(body, &result); err != nil {
				t.Fatal(err)
			}
			got := make([]string, 0, len(result.Followers))
			for _, follower := range result.Followers {
				got = append(got, follower.SessionID)
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("stored ask follower lookup named %v, want %v", got, tc.want)
			}
		})
	}
}
