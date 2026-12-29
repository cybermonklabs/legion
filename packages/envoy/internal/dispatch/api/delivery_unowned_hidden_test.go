package api

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestADeliveryReadListsTheUnownedIssueBelowAHiddenP0(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{admins: []string{accessAdmin}})
	f := accessFixture{handler: handler, database: database, deps: deps}
	seedMember(t, database, deps, accessOwner, "full", "")
	seedMember(t, database, deps, accessFull, "full", "")
	visible, hidden := f.project(t, "BELOWP"), f.project(t, "HIDEP")
	seedMember(t, database, deps, accessRestricted, "restricted", "BELOWP")
	seedExec(t, database, "make the parent a P0", `update issues set priority = 0 where key = $1`, hidden)
	seedExec(t, database, "file the visible issue below it", `update issues set priority = null, parent_key = $2 where key = $1`, visible, hidden)
	f.makePrivate(t, "HIDEP")

	want := []delivery.UnownedIssue{{Key: visible, Title: "Work of BELOWP"}}
	now := time.Now()
	for _, login := range []string{accessFull, accessRestricted} {
		reader := model.BrowserActor(login)
		viewer, err := served.viewerOf(t.Context(), reader)
		if err != nil {
			t.Fatalf("read what %s sees: %v", login, err)
		}
		reader.Viewer = &viewer
		population, err := served.readDeliveryPopulation(served.requestContext(socketReaderContext(t.Context(), reader)),
			delivery.DeliverySettings{}, now.Add(-time.Hour), now, nil, false)
		if err != nil || !slices.Equal(population.unownedP0, want) {
			t.Errorf("the unowned P0 issues of %s = %+v, %v; want %+v", login, population.unownedP0, err, want)
		}
	}
}
