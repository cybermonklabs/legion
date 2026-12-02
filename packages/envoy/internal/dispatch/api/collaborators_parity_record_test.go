package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
)

// collaboratorsParityRegistry is, by case of collaboratorsParityCases, the entries the listener's
// Legion agent registry holds for the case's issue, written out by hand as the registry answers
// GET /v1/legion/agents?issue=<key>: in its order (by role, Legion's six in the order of
// legionclaim.Roles and then every other role by name, then newest first), each session replaced
// by the next session of its role at that session's start, the newest replaced by none. They are
// the oracle of the golden, written independently of the rule the view from role holders derives
// them by: each pair (role, session) the case's publications name is one entry, started when it was
// first stored.
//
// Each entry carries the daemon's own role token, legion-<project>-<issue>-<role>, whose project is
// the issue's Dispatch project key lower-cased (the daemon's project is that key, and
// claim.ProjectToken lower-cases it), and no title, since Dispatch holds no registry title: the
// base then names the session by the title it stamped, as the view from role holders does.
var collaboratorsParityRegistry = map[string][]listenerwire.LegionAgentAnswer{
	"every source": {
		collaboratorsParityEntry("ses-tester", "tester", "legion-test-test-1-tester", "2026-10-26T00:30:00Z", nil, nil),
		collaboratorsParityEntry("ses-new-reviewer", "reviewer", "legion-test-test-1-reviewer", "2026-10-26T02:00:00Z", nil, nil),
		collaboratorsParityEntry("ses-old-reviewer", "reviewer", "legion-test-test-1-reviewer", "2026-10-26T01:00:00Z",
			new("ses-new-reviewer"), new("2026-10-26T02:00:00Z")),
	},
	"listener errors": {
		collaboratorsParityEntry("ses-tester", "tester", "legion-test-test-1-tester", "2026-10-26T00:30:00Z", nil, nil),
	},
	"listener times out": {
		collaboratorsParityEntry("ses-tester", "tester", "legion-test-test-1-tester", "2026-10-26T00:30:00Z", nil, nil),
	},
	"no listener configured": {
		collaboratorsParityEntry("ses-tester", "tester", "legion-test-test-1-tester", "2026-10-26T00:30:00Z", nil, nil),
	},
	"planner and implementer": {
		collaboratorsParityEntry("ses-planner", "planner", "legion-test-test-1-planner", "2026-10-26T00:30:00Z", nil, nil),
		collaboratorsParityEntry("ses-implementer", "implementer", "legion-test-test-1-implementer", "2026-10-26T01:00:00Z", nil, nil),
	},
	"a role the deployment defines": {
		collaboratorsParityEntry("ses-architect", "architect", "legion-test-test-1-architect", "2026-10-26T01:00:00Z", nil, nil),
		collaboratorsParityEntry("ses-checker", "checker", "legion-test-test-1-checker", "2026-10-26T01:30:00Z", nil, nil),
		collaboratorsParityEntry("ses-code-checker", "code-checker", "legion-test-test-1-code-checker", "2026-10-26T00:30:00Z", nil, nil),
	},
	"a role held, released, then held by another": {
		collaboratorsParityEntry("ses-architect", "architect", "legion-test-test-1-architect", "2026-10-26T00:30:00Z", nil, nil),
		collaboratorsParityEntry("ses-second-reviewer", "reviewer", "legion-test-test-1-reviewer", "2026-10-26T02:00:00Z", nil, nil),
		collaboratorsParityEntry("ses-first-reviewer", "reviewer", "legion-test-test-1-reviewer", "2026-10-26T00:30:00Z",
			new("ses-second-reviewer"), new("2026-10-26T02:00:00Z")),
	},
}

// collaboratorsParityEntry is one entry of collaboratorsParityRegistry as the listener answers it:
// of collaboratorsParityKey under the Legion project token test, run under omp, recorded when it
// started, with no title.
func collaboratorsParityEntry(session, role, roleToken, startedAt string, replacedBy, replacedAt *string) listenerwire.LegionAgentAnswer {
	return listenerwire.LegionAgentAnswer{LegionAgent: listenerwire.LegionAgent{
		LegionAgentEntry: listenerwire.LegionAgentEntry{
			SessionID:     session,
			LegionProject: "test",
			Issue:         collaboratorsParityKey,
			Role:          role,
			RoleToken:     roleToken,
			Harness:       "omp",
			StartedAt:     startedAt,
			RecordedAt:    startedAt,
		},
		ReplacedBy: replacedBy,
		ReplacedAt: replacedAt,
	}}
}

// collaboratorsParityRegistryListener is the listener the golden is recorded beside, in the shape
// of legionRegistryListener: it serves the registry's issue read from entries for
// collaboratorsParityKey (any other issue has none), counting the reads, answers every session
// lookup "no live session", and fails the test on any other request.
type collaboratorsParityRegistryListener struct {
	mu      sync.Mutex
	entries []listenerwire.LegionAgentAnswer
	reads   int
}

func (l *collaboratorsParityRegistryListener) serve(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		defer l.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/legion/agents":
			l.reads++
			entries := []listenerwire.LegionAgentAnswer{}
			if r.URL.Query().Get("issue") == collaboratorsParityKey {
				entries = l.entries
			}
			_ = json.NewEncoder(w).Encode(listenerwire.LegionAgentList{Entries: entries})
		case strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "no live session " + strings.TrimPrefix(r.URL.Path, "/v1/registry/")})
		default:
			t.Errorf("the listener was asked %s %s", r.Method, r.URL.String())
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func (l *collaboratorsParityRegistryListener) readCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reads
}

// TestRecordTheCollaboratorsParityGoldens records collaboratorsParityGoldenPath at the base commit
// of dispatch://INFRA-7342, whose collaborators view reads an issue's Legion agents from the
// listener's registry (Envoy.IssueAgents): for each case of collaboratorsParityCases, it seeds the
// case (seedCollaboratorsParityCase) on a server beside a stand-in listener whose registry serves
// the case's entries of collaboratorsParityRegistry, and records the exact bodies of both routes
// (readCollaboratorsParityBodies). A case whose answer did not read the registry, or whose
// legion_registry is not "ok", records nothing, and the file is written only once every case is
// recorded. TestTheCollaboratorsViewFromRoleHoldersEqualsTheRegistryView compares the head's view
// with it.
//
// It runs only with DISPATCH_RECORD_GOLDENS=1 and DISPATCH_RECORD_BASE naming the base commit
// (goldenRecordCommand), at that commit; the file is deleted once the golden is committed.
func TestRecordTheCollaboratorsParityGoldens(t *testing.T) {
	if !recordingGoldens() {
		t.Skipf("records %s at the base commit only, with %s=1 and %s naming that commit", collaboratorsParityGoldenPath, recordGoldensEnv, recordBaseEnv)
	}
	t.Parallel()
	base := goldenRecordBase(t)
	if len(collaboratorsParityRegistry) != len(collaboratorsParityCases) {
		t.Fatalf("collaboratorsParityRegistry writes entries for %d cases and collaboratorsParityCases holds %d: each case needs its entries, and no entry a case",
			len(collaboratorsParityRegistry), len(collaboratorsParityCases))
	}
	golden := collaboratorsParityGolden{BaseCommit: base, RecordedBy: goldenRecordCommand(base), Cases: map[string]map[string]string{}}
	for _, c := range collaboratorsParityCases {
		entries, written := collaboratorsParityRegistry[c.name]
		if !written {
			t.Fatalf("case %q has no entries in collaboratorsParityRegistry", c.name)
		}
		t.Run(c.name, func(t *testing.T) {
			listener := &collaboratorsParityRegistryListener{entries: entries}
			handler, key := seedCollaboratorsParityCase(t, c, testServerOptions{envoyURL: listener.serve(t).URL})
			bodies := readCollaboratorsParityBodies(t, handler, key)
			for route, body := range bodies {
				var answer struct {
					LegionRegistry string `json:"legion_registry"`
				}
				if err := json.Unmarshal([]byte(body), &answer); err != nil || answer.LegionRegistry != legionRegistryOK {
					t.Fatalf("%s answered %s (%v), want legion_registry %q: the base read no registry", route, body, err, legionRegistryOK)
				}
			}
			if reads := listener.readCount(); reads != len(bodies) {
				t.Fatalf("the registry was read %d times for %d reads of the view, want one each", reads, len(bodies))
			}
			golden.Cases[c.name] = bodies
		})
	}
	if len(golden.Cases) != len(collaboratorsParityCases) {
		t.Fatalf("recorded %d of %d cases, so %s is not written", len(golden.Cases), len(collaboratorsParityCases), collaboratorsParityGoldenPath)
	}
	writeGolden(t, collaboratorsParityGoldenPath, golden)
}
