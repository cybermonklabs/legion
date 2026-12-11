package metrics

import (
	"bufio"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
)

func testSets() Sets {
	return Sets{
		OutboxKinds: []string{"supervise"}, Phases: []string{"planning"},
		Roles: []string{"implementer"}, Routes: []string{"GET /healthz"},
		FrameClasses: []string{"hello"}, ClaimStates: []string{"running"},
		GitHubCallers: []string{"outbox"}, Apps: []string{"implement", "review"},
	}
}

// TestCatalogueMatchesGolden catches an omitted registration and a family whose
// first exposition disagrees with its eager or event classification.
func TestCatalogueMatchesGolden(t *testing.T) {
	f, err := os.Open("testdata/catalogue.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Errorf("close catalogue: %v", err)
		}
	}()
	golden := make(map[string]string)
	var names []string
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		fields := strings.Fields(scan.Text())
		if len(fields) != 2 || (fields[1] != "eager" && fields[1] != "event") {
			t.Fatalf("invalid catalogue line %q", scan.Text())
		}
		if _, found := golden[fields[0]]; found {
			t.Fatalf("duplicate family %q", fields[0])
		}
		golden[fields[0]] = fields[1]
		names = append(names, fields[0])
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	if len(names) == 0 || !slices.IsSorted(names) {
		t.Fatal("catalogue must contain sorted, unique families")
	}
	for _, name := range []string{
		"legion_fact_apply_seconds", "legion_step_next_start_seconds", "legion_launch_seconds",
		"legion_pod_first_registration_seconds", "process_resident_memory_bytes", "go_memstats_heap_inuse_bytes",
		"legion_state_page_seconds", "legion_db_statement_seconds_total", "legion_facts_applied_total",
		"legion_kube_requests_total", "legion_github_requests_total", "legion_merge_forwards_total",
		"legion_lock_wait_seconds_total", "legion_intake_pending", "legion_outbox_oldest_eligible_seconds",
		"legion_live_claims", "legion_state_lag_seconds", "legion_worker_stream_bytes_total",
	} {
		if _, ok := golden[name]; !ok {
			t.Errorf("required family %q missing from golden", name)
		}
	}
	declared := make(map[string]bool)
	for _, family := range Catalogue() {
		if declared[family.Name] {
			t.Errorf("duplicate declared family %q", family.Name)
		}
		declared[family.Name] = true
		if class, ok := golden[family.Name]; !ok || class != string(family.Class) {
			t.Errorf("family %q declaration class %q disagrees with golden %q", family.Name, family.Class, class)
		}
	}

	reg := New("TEST", BuildInfo{Version: "v0.0.0", Commit: "0123"}, testSets())
	response := httptest.NewRecorder()
	reg.Handler().ServeHTTP(response, httptest.NewRequest("GET", "/metrics", nil))
	if response.Code != 200 {
		t.Fatalf("scrape returned %d", response.Code)
	}
	seen := map[string]bool{}
	for line := range strings.SplitSeq(response.Body.String(), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 4 && fields[0] == "#" && fields[1] == "TYPE" {
			seen[fields[2]] = true
			if _, ok := golden[fields[2]]; !ok {
				t.Errorf("unlisted family %q exposed", fields[2])
			}
		}
	}
	for name, class := range golden {
		if got, want := seen[name], class == "eager"; got != want {
			t.Errorf("family %q exposed=%t, want %t (%s)", name, got, want, class)
		}
	}
	// Event vectors can be registered yet absent from a fresh scrape. Exercise
	// their public recording paths, then require every golden family to appear.
	populateInventory(reg, testSets())
	populated, err := reg.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	all := make(map[string]bool, len(populated))
	for _, family := range populated {
		name := family.GetName()
		all[name] = true
		if _, ok := golden[name]; !ok {
			t.Errorf("unlisted family %q exposed after recording", name)
		}
	}
	for name := range golden {
		if !all[name] {
			t.Errorf("family %q missing after recording", name)
		}
	}
}
