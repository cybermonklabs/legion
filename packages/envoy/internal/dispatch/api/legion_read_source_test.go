package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A project whose daemon answered a snapshot request has no legion_settings row: Dispatch recorded
// it from that answer, and its cursor follows legion.BusIdentity in the store the read gave it.
// Every reader of what the Legion intake records takes the project's state from the one read
// source (legion.ReadSourceOf), so each takes such a project as configured, as it takes a project
// whose address is typed or retired. A project whose daemon has never answered a request and that
// names no address stays not configured.

// snapshotStateID is the store a seeded snapshot read gave a project's cursor.
const snapshotStateID = "3f6b2c8e-91d4-4a7b-b5e0-6c2d8f1a9e47"

// seedSnapshotRecorded leaves project as a good snapshot read of a project with no address leaves
// it: its cursor follows legion.BusIdentity in the store the read gave it, the read's row, and
// issue's phase as the read observed it. It writes no legion_settings row.
func seedSnapshotRecorded(t *testing.T, database *store.Store, project, issue string, at time.Time) {
	t.Helper()
	legionExec(t, database, `insert into legion_event_cursors (project, state_url, run, last_seq, state_id, schema_version)
		values ($1, $2, 'run-1', 7, $3, 1)`, project, legion.BusIdentity, snapshotStateID)
	seedLegionObservation(t, database, project, issue, legion.FieldPhase, `"implementing"`, at)
	seedLegionRead(t, database, project, at, "")
}

// seedNeverAnswered leaves project as its starting read leaves it where no daemon accepted the
// snapshot request and the project names no address: its cursor follows the bus with no store and
// owes the read again, and the read's row names why it failed.
func seedNeverAnswered(t *testing.T, database *store.Store, project string, at time.Time) {
	t.Helper()
	legionExec(t, database, `insert into legion_event_cursors (project, state_url, read_reasons) values ($1, $2, $3)`,
		project, legion.BusIdentity, []string{legion.ReadReasonRetry})
	seedLegionRead(t, database, project, at, legion.ErrSnapshotNotAccepted.Error())
}

// legionReader is one reader of what the Legion intake records, as a page or a caller reaches it,
// and whether it takes project, whose issue is issue, as a project Dispatch reads a daemon of.
type legionReader struct {
	name       string
	configured func(t *testing.T, rig *hubRig, project, issue string) bool
}

// boardReader is the board's GET route under prefix: 200 for a configured project, 404
// LEGION_NOT_CONFIGURED for one that is not.
func boardReader(prefix string) legionReader {
	return legionReader{
		name: "GET " + prefix + "/projects/{key}/legion/board",
		configured: func(t *testing.T, rig *hubRig, project, _ string) bool {
			t.Helper()
			response := dispatchRequest(t, rig.handler, http.MethodGet, prefix+"/projects/"+project+"/legion/board", nil, "alice")
			if response.Code == http.StatusOK {
				return true
			}
			if code, _ := refusalOf(t, response); response.Code != http.StatusNotFound || code != apicode.LegionNotConfigured.Name() {
				t.Fatalf("GET the board of %s: status=%d body=%s, want 200 or 404 %s",
					project, response.Code, response.Body.String(), apicode.LegionNotConfigured.Name())
			}
			return false
		},
	}
}

// TestEveryReaderTakesASnapshotRecordedProjectAsConfigured: SNAP's daemon answered a snapshot
// request and SNAP names no address, RETIRED's daemon answered one and retired its typed address,
// and NEVER's daemon never answered and NEVER names no address. Each reader takes SNAP and
// RETIRED as projects Dispatch reads a daemon of, and NEVER as a project it reads none of: the
// board answers NEVER 404 LEGION_NOT_CONFIGURED, its live view is refused that code, and its
// issue's Legion read answers configured false.
func TestEveryReaderTakesASnapshotRecordedProjectAsConfigured(t *testing.T) {
	t.Parallel()
	rig := newStillHubRig(t, nil)
	now := rig.clock.Now()
	seedLegionProjects(t, rig.handler, "SNAP", "RETIRED", "NEVER")
	issues := map[string]string{}
	for _, project := range []string{"SNAP", "RETIRED", "NEVER"} {
		issues[project] = seedLegionIssue(t, rig.database, project, 1, "The worked issue", "a", nil, "")
	}
	seedSnapshotRecorded(t, rig.database, "SNAP", issues["SNAP"], now)
	nameLegionDaemon(t, rig.handler, "RETIRED", "http://legion-retired.internal:13370")
	legionExec(t, rig.database, `update legion_settings set retired_at = $2 where project = $1`, "RETIRED", now)
	seedLegionObservation(t, rig.database, "RETIRED", issues["RETIRED"], legion.FieldPhase, `"implementing"`, now)
	seedLegionRead(t, rig.database, "RETIRED", now, "")
	seedNeverAnswered(t, rig.database, "NEVER", now)

	readers := []legionReader{
		boardReader("/api/v1"),
		boardReader("/api/v2"),
		{name: "the legion view of /ws/live", configured: func(t *testing.T, rig *hubRig, project, _ string) bool {
			t.Helper()
			conn := newFakeLiveConn()
			rig.hub.Subscribe(conn, subscribeFrame("b", legionView(project)))
			frame := conn.next(t, "the first frame of "+project+"'s board")
			switch frame := frame.(type) {
			case DeliveryLiveSnapshot:
				return true
			case LiveError:
				if frame.Code == apicode.LegionNotConfigured.V1Name() {
					return false
				}
			}
			raw, _ := json.Marshal(frame)
			t.Fatalf("the first frame of %s's board is %s, want its snapshot or %s", project, raw, apicode.LegionNotConfigured.V1Name())
			return false
		}},
		{name: "GET /api/v1/issues/{key}/legion", configured: func(t *testing.T, rig *hubRig, _, issue string) bool {
			t.Helper()
			return legionIssueOf(t, rig.handler, issue).Configured
		}},
		{name: "GET /api/v2/issues/{key}?include=legion", configured: func(t *testing.T, rig *hubRig, _, issue string) bool {
			t.Helper()
			response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+issue+"?include=legion", nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("GET /api/v2/issues/%s?include=legion: status=%d body=%s, want 200", issue, response.Code, response.Body.String())
			}
			answer := decodeBody[struct {
				Legion json.RawMessage `json:"legion"`
			}](t, response)
			return decodeLegionIssue(t, answer.Legion).Configured
		}},
		{name: "the legion_issue view of /ws/live", configured: func(t *testing.T, rig *hubRig, _, issue string) bool {
			t.Helper()
			conn := newFakeLiveConn()
			rig.hub.Subscribe(conn, subscribeFrame(legionIssueSub, legionIssueSubscription(issue)))
			return decodeLegionIssue(t, conn.snapshot(t, legionIssueSub).Body).Configured
		}},
		{name: "GET /api/v2/legion/admission-blocks", configured: func(t *testing.T, rig *hubRig, project, _ string) bool {
			t.Helper()
			response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/legion/admission-blocks", nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("list the admission blocks: status=%d body=%s, want 200", response.Code, response.Body.String())
			}
			listed := decodeStrict[legionAdmissionBlocksResponse](t, response).Projects
			return slices.ContainsFunc(listed, func(block legion.AdmissionBlock) bool { return block.Project == project })
		}},
	}
	for _, reader := range readers {
		t.Run(reader.name, func(t *testing.T) {
			for project, want := range map[string]bool{"SNAP": true, "RETIRED": true, "NEVER": false} {
				if got := reader.configured(t, rig, project, issues[project]); got != want {
					t.Errorf("%s takes %s as configured %v, want %v", reader.name, project, got, want)
				}
			}
		})
	}
}
