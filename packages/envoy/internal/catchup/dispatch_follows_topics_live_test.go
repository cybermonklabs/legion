//go:build natslive

package catchup_test

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

func TestAFollowersReadOrdersOwnTopicsBeforeEightBroaderTopics(t *testing.T) {
	d := newDispatchCase(t, rigConfig{}, replicaConfig{})
	form := "notifications.a.b.c.d.e.f.g.h.i"
	topics := []string{form + ".>", "notifications.>", "notifications.a.>", "notifications.a.b.>", "notifications.a.b.c.>", "notifications.a.b.c.d.>", "notifications.a.b.c.d.e.>", "notifications.a.b.c.d.e.f.>", "notifications.a.b.c.d.e.f.g.>", "notifications.a.b.c.d.e.f.g.h.>"}
	followsFixture(t, d.r, "ses_many_topics", topics...)
	page := followsPage(t, followers(t, d, followsRequest(form)))
	want := []listenerwire.CatchupDispatchFollower{{SessionID: "ses_many_topics", Removable: true, Topics: []string{form + ".>", "notifications.>", "notifications.a.>", "notifications.a.b.>", "notifications.a.b.c.>", "notifications.a.b.c.d.>", "notifications.a.b.c.d.e.>", "notifications.a.b.c.d.e.f.>"}, More: 2}}
	if !reflect.DeepEqual(page.Followers, want) {
		t.Fatalf("followers topics = %+v, want %+v", page.Followers, want)
	}
}
