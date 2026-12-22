package metrics

import (
	"bufio"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// This list is independent of Catalogue: a newly registered family needs an
// explicit inventory row even when its initial exposition is eager.
var inventoryFamilies = strings.Fields(`
go_gc_duration_seconds go_gc_gogc_percent go_gc_gomemlimit_bytes go_goroutines go_info
go_memstats_alloc_bytes go_memstats_alloc_bytes_total go_memstats_buck_hash_sys_bytes
go_memstats_frees_total go_memstats_gc_sys_bytes go_memstats_heap_alloc_bytes
go_memstats_heap_idle_bytes go_memstats_heap_inuse_bytes go_memstats_heap_objects
go_memstats_heap_released_bytes go_memstats_heap_sys_bytes go_memstats_last_gc_time_seconds
go_memstats_mallocs_total go_memstats_mcache_inuse_bytes go_memstats_mcache_sys_bytes
go_memstats_mspan_inuse_bytes go_memstats_mspan_sys_bytes go_memstats_next_gc_bytes
go_memstats_other_sys_bytes go_memstats_stack_inuse_bytes go_memstats_stack_sys_bytes
go_memstats_sys_bytes go_sched_gomaxprocs_threads go_threads
legion_admission_cap legion_admission_pass_seconds legion_admission_slots legion_admission_waiting
legion_boot_stage_seconds legion_build_info legion_claims_retired_total legion_db_connection_wait_seconds
legion_db_connections_in_use
legion_db_pool_connections legion_db_statement_seconds_total legion_effect_goroutines
legion_fact_apply_seconds legion_facts_applied_total legion_github_content_writes_total
legion_github_rate_limit legion_github_rate_used legion_github_requests_total legion_head_moves_total
legion_http_request_seconds legion_http_requests_total legion_http_response_bytes legion_intake_messages_total
legion_intake_oldest_pending_seconds legion_intake_pending legion_intake_wait_seconds
legion_issues_merged_total legion_issues_stranded legion_kube_rate_limiter_wait_seconds
legion_kube_request_duration_seconds legion_kube_requests_total legion_launch_seconds
legion_live_claim_plugin_contract_max legion_live_claim_plugin_contract_min legion_live_claims
legion_lock_hold_seconds_total legion_lock_refusals_total legion_lock_takes_total legion_lock_wait_seconds_total
legion_merge_forwards_total legion_outbox_effects_total legion_outbox_oldest_eligible_seconds legion_outbox_rows
legion_outbox_unreadable_rows
legion_phase_changes_total legion_pod_first_registration_seconds legion_pod_start_stage_seconds
legion_pod_starts_total legion_pods legion_review_reasks_total legion_role_start_seconds
legion_session_connections legion_state_lag_seconds legion_state_page_seconds legion_step_first_turn_seconds
legion_step_next_start_seconds legion_supervisor_machines legion_turn_seconds legion_turns_active
legion_turns_total legion_wakes_total legion_worker_stream_bytes_total legion_worker_stream_connections
legion_worker_stream_dropped_frames_total legion_worker_stream_queue_frames legion_worker_stream_reconnects_total
process_cpu_seconds_total process_max_fds process_network_receive_bytes_total process_network_transmit_bytes_total
process_open_fds process_resident_memory_bytes process_start_time_seconds process_virtual_memory_bytes
process_virtual_memory_max_bytes`)

func tenfoldSets() Sets {
	s := Sets{Apps: []string{"implement", "review"}}
	for i := range 64 {
		s.OutboxKinds = append(s.OutboxKinds, fmt.Sprintf("kind_%d", i))
	}
	for i := range 14 {
		s.Phases = append(s.Phases, fmt.Sprintf("phase_%d", i))
	}
	for i := range 8 {
		s.Roles = append(s.Roles, fmt.Sprintf("role_%d", i))
	}
	for i := range 80 {
		s.Routes = append(s.Routes, fmt.Sprintf("GET /route/%d", i))
	}
	for i := range 43 {
		s.FrameClasses = append(s.FrameClasses, fmt.Sprintf("frame_%d", i))
	}
	for i := range 11 {
		s.ClaimStates = append(s.ClaimStates, fmt.Sprintf("state_%d", i))
	}
	for i := range 10 {
		s.GitHubCallers = append(s.GitHubCallers, fmt.Sprintf("caller_%d", i))
	}
	return s
}

// populateInventory uses the public recording paths; raw vector insertion would
// count label combinations those paths cannot actually publish.
func populateInventory(r *Registry, s Sets) {
	for _, consumer := range []string{"dispatch", "github", "wake"} {
		r.SetIntakePending(Consumer(consumer), 1)
		r.SetIntakeOldest(Consumer(consumer), time.Second)
	}
	for _, kind := range s.OutboxKinds {
		r.OutboxOldest(OutboxKind(kind), time.Second)
		for _, state := range []string{"due", "leased", "backoff", "held", "awaiting_pod"} {
			r.OutboxRows(OutboxKind(kind), OutboxState(state), 1)
		}
	}
	r.SetClaimSource(func() []ClaimSnapshot {
		return []ClaimSnapshot{{Role: s.Roles[0], State: s.ClaimStates[0], RecordsContract: true, PluginContract: 275}}
	})
	for _, stage := range []string{"prompts", "store", "config", "appauth", "intake", "launcher", "admission", "outbox", "api"} {
		r.BootStage(BootStage(stage), time.Second)
	}
	r.StateLag(time.Second)
	r.AdmissionCap(1)
	for _, holder := range []string{"working", "stopped", "person", "issue", "idle"} {
		r.AdmissionSlots(AdmissionHolder(holder), 1)
	}
	for _, reason := range []string{"cap", "waits", "held_key", "tree_cleanup", "not_resumable", "signal", "tick", "p0_bound", "rank"} {
		r.AdmissionWaiting(AdmissionReason(reason), 1)
	}
	for _, why := range []string{"phase_worker", "admission", "released_wake", "held"} {
		for _, phase := range s.Phases {
			r.IssueStranded(StrandedReason(why), Phase(phase), 1)
		}
	}
	for _, route := range s.Routes {
		for _, code := range []HTTPStatus{HTTPSuccess, HTTPRedirect, HTTPClientError, HTTPServerError} {
			r.HTTPRequest(RoutePattern(route), code, time.Second, 100)
		}
	}
	// The tenfold envelope budgets every trigger and status label for each operation tuple.
	operations := [][3]string{
		{"launch", "get", "sandboxes"}, {"launch", "create", "sandboxes"}, {"launch", "update", "sandboxes"}, {"launch", "patch", "sandboxes"}, {"launch", "get", "pods"},
		{"release", "get", "sandboxes"}, {"release", "delete", "sandboxes"}, {"release", "patch", "sandboxes"}, {"release", "get", "pods"},
		{"reconcile", "list", "sandboxes"}, {"reconcile", "watch", "sandboxes"}, {"reconcile", "get", "sandboxes"}, {"reconcile", "list", "pods"}, {"reconcile", "watch", "pods"},
		{"credential", "get", "secrets"}, {"credential", "list", "secrets"}, {"credential", "watch", "secrets"}, {"credential", "create", "secrets"}, {"credential", "update", "secrets"}, {"credential", "delete", "secrets"},
		{"hello", "get", "pods"}, {"hello", "get", "sandboxes"}, {"probe", "get", "pods"}, {"probe", "list", "pods"}, {"probe", "get", "sandboxes"},
	}
	for _, op := range operations {
		for _, trigger := range []KubeTrigger{KubeTriggerLaunch, KubeTriggerPodChange, KubeTriggerClock} {
			for _, status := range []int{200, 201, 204, 409, 500, 0, 418} {
				r.KubeRequest(KubePurpose(op[0]), trigger, KubeVerb(op[1]), KubeResource(op[2]), status, time.Second)
			}
		}
	}
	installations := []Installation{"1", "2", "3", "4", "none", "999"}
	for i := range 13 {
		bucket := "core"
		if i >= 10 {
			bucket = "graphql"
		}
		for _, installation := range installations {
			for _, status := range []int{200, 201, 304, 403, 429, 0, 418} {
				r.GitHubAnswered(GitHubAnswer{Installation: installation, App: GitHubApp(s.Apps[i%len(s.Apps)]), Caller: GitHubCaller(s.GitHubCallers[i%len(s.GitHubCallers)]), Bucket: GitHubBucket(bucket), Status: status})
			}
		}
	}
	for _, app := range s.Apps {
		for _, installation := range installations {
			for _, bucket := range []string{"core", "graphql", "other"} {
				r.GitHubRate(GitHubApp(app), installation, GitHubBucket(bucket), 1, 2)
			}
		}
	}
}

func TestSeriesCountAtTenTimes(t *testing.T) {
	s := tenfoldSets()
	r := New("TEST", BuildInfo{Version: "dev", Commit: "unknown"}, s)
	populateInventory(r, s)
	families, err := r.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	rows := make(map[string]bool, len(inventoryFamilies))
	for _, name := range inventoryFamilies {
		if rows[name] {
			t.Fatalf("duplicate inventory row %s", name)
		}
		rows[name] = true
	}
	for _, family := range Catalogue() {
		if !rows[family.Name] {
			t.Errorf("declared family %s has no inventory row", family.Name)
		}
	}
	if len(families) == 0 {
		t.Fatal("registry exposed no families")
	}
	for _, family := range families {
		if !rows[family.GetName()] {
			t.Errorf("registered family %s has no inventory row", family.GetName())
		}
		delete(rows, family.GetName())
	}
	for name := range rows {
		t.Errorf("inventory family %s was not exposed", name)
	}
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if w.Code != 200 {
		t.Fatalf("scrape returned %d", w.Code)
	}
	count := 0
	podChanges := false
	scan := bufio.NewScanner(strings.NewReader(w.Body.String()))
	for scan.Scan() {
		if text := scan.Text(); text != "" && !strings.HasPrefix(text, "#") {
			count++
			if strings.HasPrefix(text, "legion_kube_requests_total{") && strings.Contains(text, `trigger="pod_change"`) {
				podChanges = true
			}
		}
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	if !podChanges {
		t.Error("tenfold exposition has no Kubernetes request with trigger pod_change")
	}
	if count == 0 || count > 5000 {
		t.Fatalf("tenfold exposition contains %d series, want 1..5000", count)
	}
	t.Logf("tenfold exposition: %d series", count)
}
