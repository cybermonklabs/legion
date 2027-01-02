//go:build testhooks

package routes_test

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/documents"
	"github.com/cybermonklabs/legion/dispatch/internal/apptest/callerfixture"
	"github.com/cybermonklabs/legion/dispatch/internal/sidebyside"
)

// A world's drives read the document rooms its server holds open, and only that server's memory holds
// them, so the world names them and the serve mode opens each: a read of the open rooms answers on each
// side as it did on the recorder's.
func TestTheServeModeOpensTheRoomsTheRecordersWorldHeldOpen(t *testing.T) {
	t.Parallel()
	recorder := callerfixture.NewCallerReads(t, callerfixture.CallerServer{Hooks: true}, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), callerfixture.CallerQuiet)
	fakes := map[string]string{}
	encoded, err := json.Marshal(recorder.Fakes)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &fakes); err != nil {
		t.Fatal(err)
	}
	listed := func(handler http.Handler) []string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/_test/rooms", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("list the open rooms: status=%d body=%s", response.Code, apitest.CutBody(response.Body.String()))
		}
		return apitest.DecodeBody[documents.ResidentRoomsForTest](t, response).Rooms
	}
	held := listed(recorder.Handler)
	if len(held) == 0 {
		t.Fatal("the recorder's world holds no room open, so its reads of the open rooms show nothing")
	}
	world := serveSideBySideWorld(t, recorder.Database, sidebyside.World{Name: "reads, test hooks on", Hooks: true, Fakes: fakes, AppKey: recorder.AppKey,
		Armed: recorder.Armed, Rooms: openSideBySideRooms(t, recorder.Served)}, slog.New(slog.DiscardHandler))
	if opened := listed(world.handler); !slices.Equal(opened, held) {
		t.Errorf("the served world holds the rooms %q open, want the recorder's %q", opened, held)
	}
}
