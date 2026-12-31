//go:build basebuild

package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/internal/testbaseline"
	"github.com/sjawhar/envoy/internal/testtmp"
)

var v1SameRosterReads = []v1SameRead{
	{
		route: "GET /api/v1/agents/states", shape: "named sessions and role holders",
		subjects: (*v1SameFixtures).stateSubjects,
		path:     func(s v1SameSubject) string { return "/api/v1/agents/states?" + s.query },
		present:  http.StatusOK, atACut: http.StatusBadRequest,
	},
	{
		route: "GET /api/v1/agents/pods", shape: "named sessions with protected pod bindings and series",
		subjects: (*v1SameFixtures).podSubjects,
		path:     func(s v1SameSubject) string { return "/api/v1/agents/pods?" + s.query },
		present:  http.StatusOK, atACut: http.StatusBadRequest,
	},
}

var v1SameCatalogReads = []v1SameRead{
	{
		route: "GET /api/v1", shape: "the route catalog including its evaluated descriptions",
		subjects: (*v1SameFixtures).peopleSubjects,
		path:     func(v1SameSubject) string { return "/api/v1" },
		present:  http.StatusOK, atACut: http.StatusBadRequest,
	},
}

func v1SameEvidenceDir() string {
	if directory := os.Getenv("V1_SAME_EVIDENCE_DIR"); directory != "" {
		return directory
	}
	if directory := os.Getenv("LEGION_GO_JOB_ARTIFACTS"); directory != "" {
		return filepath.Join(directory, "v1-same")
	}
	return ""
}

func (f *v1SameFixtures) stateSubjects() []v1SameSubject { return f.selectedSubjects(true) }

func (f *v1SameFixtures) podSubjects() []v1SameSubject { return f.selectedSubjects(false) }

func (f *v1SameFixtures) selectedSubjects(roles bool) []v1SameSubject {
	subjects := f.peopleSubjects()
	for n := range subjects {
		subject := &subjects[n]
		query := url.Values{}
		subject.limit = 100
		if n == 0 {
			for id := 99; id >= 0; id-- {
				query.Add("id", listseed.SessionID(id))
				subject.sessions = append(subject.sessions, id)
			}
		} else {
			for _, id := range []int{n + 2, n, n + 1, n} {
				query.Add("id", listseed.SessionID(id))
			}
			query.Add("id", "ses-not-in-the-stored-roster")
			subject.sessions = []int{n, n + 1, n + 2}
			if roles && n%2 == 1 {
				query.Add("role", "role-"+strconv.Itoa(n+3))
				subject.sessions = append(subject.sessions, n+3)
			}
			if n%5 == 0 {
				subject.limit, subject.offset = 2, 1
				query.Set("limit", "2")
				query.Set("offset", "1")
			}
		}
		slices.Sort(subject.sessions)
		subject.query = query.Encode()
	}
	return subjects
}

const v1SamePodDependencies = `package main

import (
	"context"
	"net/http"
	"os"
	"time"
)

func v1SamePodClient(context.Context, ...string) (*http.Client, error) {
	return &http.Client{}, nil
}

func v1SameMonitoringAPI() string { return os.Getenv("V1_SAME_MONITORING_API") }

func v1SamePodNow() time.Time {
	return time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
}
`

func v1SamePodBuilds(t *testing.T) (head, base string) {
	t.Helper()
	root := testbaseline.Git(t, ".", "rev-parse", "--show-toplevel")
	commit := testbaseline.Commit(t)
	source := testtmp.Dir(t, filepath.Join("packages", "envoy"))
	archive := exec.Command("git", "-C", root, "archive", commit)
	extract := exec.Command("tar", "-x", "-C", source)
	pipe, err := archive.StdoutPipe()
	if err != nil {
		t.Fatalf("read the tree of %s: %v", commit, err)
	}
	var problems strings.Builder
	archive.Stderr = &problems
	extract.Stdin = pipe
	if err := extract.Start(); err != nil {
		t.Fatalf("extract the tree of %s: %v", commit, err)
	}
	if err := archive.Start(); err != nil {
		t.Fatalf("read the tree of %s: %v", commit, err)
	}
	if err := archive.Wait(); err != nil {
		t.Fatalf("read the tree of %s: %v\n%s", commit, err, problems.String())
	}
	if err := extract.Wait(); err != nil {
		t.Fatalf("extract the tree of %s: %v", commit, err)
	}
	headCommit := testbaseline.Git(t, root, "rev-parse", "HEAD")
	head = v1SamePodBuild(t, root, "head", headCommit)
	base = v1SamePodBuild(t, source, "base", commit)
	return head, base
}

func v1SamePodBuild(t *testing.T, root, name, commit string) string {
	t.Helper()
	dir := t.TempDir()
	if evidence := v1SameEvidenceDir(); evidence != "" {
		if !filepath.IsAbs(evidence) {
			t.Fatal("V1_SAME_EVIDENCE_DIR must be an absolute path")
		}
		if err := os.MkdirAll(evidence, 0o700); err != nil {
			t.Fatal(err)
		}
		var err error
		dir, err = os.MkdirTemp(evidence, "instrumented-"+name+"-")
		if err != nil {
			t.Fatal(err)
		}
	}
	startup := filepath.Join(root, "packages", "envoy", "cmd", "dispatch", "startup_services.go")
	original, err := os.ReadFile(startup)
	if err != nil {
		t.Fatal(err)
	}
	text := string(original)
	for _, replacement := range [][2]string{
		{"\t\"golang.org/x/oauth2/google\"\n", ""},
		{"google.DefaultClient(ctx, podview.Scope)", "v1SamePodClient(ctx, podview.Scope)"},
		{"built.PodView = podview.New(ctx, boot.PodView, client, time.Now, database.Pool)",
			"boot.PodView.MonitoringAPI = v1SameMonitoringAPI()\n\t\tbuilt.PodView = podview.New(ctx, boot.PodView, client, v1SamePodNow, database.Pool)"},
	} {
		if count := strings.Count(text, replacement[0]); count != 1 {
			t.Fatalf("%s source %s has %d matches for dependency substitution %q. Both builds require the same instrumentation.", name, startup, count, replacement[0])
		}
		text = strings.Replace(text, replacement[0], replacement[1], 1)
	}
	instrumented := filepath.Join(dir, "startup_services.go")
	dependencies := filepath.Join(dir, "v1_same_pod_dependencies.go")
	added := filepath.Join(filepath.Dir(startup), "v1_same_pod_dependencies.go")
	if _, err := os.Stat(added); !os.IsNotExist(err) {
		t.Fatalf("the dependency overlay's added path %s must not exist: %v", added, err)
	}
	for path, body := range map[string][]byte{
		filepath.Join(dir, "startup_services.original.go"): original,
		instrumented: []byte(text),
		dependencies: []byte(v1SamePodDependencies),
	} {
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{startup: instrumented, added: dependencies}})
	if err != nil {
		t.Fatal(err)
	}
	overlayPath := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(overlayPath, overlay, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s instrumented actual-source executable: commit %s, source %s, original startup SHA256 %x, instrumented startup SHA256 %x, shared dependencies SHA256 %x, overlay SHA256 %x, overlay %s",
		name, commit, startup, sha256.Sum256(original), sha256.Sum256([]byte(text)), sha256.Sum256([]byte(v1SamePodDependencies)), sha256.Sum256(overlay), overlayPath)
	command := cmdtest.StampedCommand("envoy-dispatch-v1-pods-"+name, commit, serverTag)
	command.Dir = filepath.Join(root, "packages", "envoy")
	command.Target = "./cmd/dispatch"
	command.Flags = append(command.Flags, "-overlay", overlayPath)
	return cmdtest.BuildCommand(t, command)
}

type v1SamePods struct {
	server  *httptest.Server
	changed atomic.Bool
}

func startV1SamePods(t *testing.T) *v1SamePods {
	t.Helper()
	pods := &v1SamePods{}
	pods.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/projects/example-project/location/global/prometheus/api/v1/query" {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		query := r.PostForm.Get("query")
		items := []map[string]any{}
		add := func(metric map[string]string, value string) {
			items = append(items, map[string]any{"metric": metric, "value": []any{1793491200, value}})
		}
		if strings.Contains(query, "kube_customresource_sandbox_info") {
			add(map[string]string{
				"project_id": "example-project", "cluster": "example-cluster", "namespace": "pod-owner-metrics",
				"job": "pod-owner-metrics", "podview_exporter_health": "1",
			}, "1")
		}
		for n := range 100 {
			if n%4 == 3 {
				continue
			}
			pod := fmt.Sprintf("worker-%03d", n)
			metric := map[string]string{
				"project_id": "example-project", "cluster": "example-cluster", "namespace": "example-sessions", "pod": pod,
			}
			value := "1"
			switch {
			case strings.Contains(query, "kube_customresource_sandbox_info"), strings.Contains(query, "kube_pod_labels"):
				metric["namespace"], metric["job"] = "pod-owner-metrics", "pod-owner-metrics"
				metric["exported_namespace"] = "example-sessions"
				if strings.Contains(query, "kube_customresource_sandbox_info") {
					metric["recorded_omp_session"], metric["label_owner"] = listseed.SessionID(n), "person-0"
				} else {
					metric["label_agent_session_owner"] = "person-0"
				}
			case strings.Contains(query, "kube_pod_status_phase"):
				metric["phase"] = []string{"Running", "Pending", "Succeeded"}[n%3]
			case strings.Contains(query, "kube_pod_container_status_waiting_reason"), strings.Contains(query, "increase("):
				continue
			default:
				metric = map[string]string{
					"project_id": "example-project", "cluster_name": "example-cluster", "namespace_name": "example-sessions", "pod_name": pod,
				}
				switch {
				case strings.Contains(query, "container_restart_count"):
					value = "2"
				case strings.Contains(query, "container_cpu_core_usage_time"):
					value = "0.25"
					if pods.changed.Load() {
						value = "9.5"
					}
				case strings.Contains(query, "container_cpu_limit_cores"):
					value = "2"
				case strings.Contains(query, "container_memory_used_bytes"):
					value = "1048576"
				case strings.Contains(query, "container_memory_limit_bytes"):
					value = "8388608"
				case strings.Contains(query, "pod_volume_used_bytes"):
					value = "4096"
				case strings.Contains(query, "pod_volume_total_bytes"):
					value = "65536"
				default:
					http.Error(w, "the fixture has no series for this query", http.StatusBadRequest)
					return
				}
			}
			add(metric, value)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "success", "data": map[string]any{"resultType": "vector", "result": items},
		})
	}))
	t.Cleanup(pods.server.Close)
	return pods
}

type v1SameRosterPage[T any] struct {
	Items  []T `json:"items"`
	Total  int `json:"total"`
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
}

type v1SameStateRow struct {
	SessionID    string   `json:"session_id"`
	Title        string   `json:"title"`
	Dir          string   `json:"dir"`
	MachineID    string   `json:"machine_id"`
	Host         string   `json:"host"`
	Roles        []string `json:"roles"`
	Capabilities []string `json:"capabilities"`
	State        string   `json:"state"`
	LastSeen     *int64   `json:"last_seen"`
}

type v1SamePodRow struct {
	SessionID        string   `json:"session_id"`
	Pod              string   `json:"pod"`
	State            string   `json:"state"`
	Restarts         *int64   `json:"restarts"`
	CPUCores         *float64 `json:"cpu_cores"`
	CPULimitCores    *float64 `json:"cpu_limit_cores"`
	MemoryBytes      *float64 `json:"memory_bytes"`
	MemoryLimitBytes *float64 `json:"memory_limit_bytes"`
	DiskBytes        *float64 `json:"disk_bytes"`
	DiskLimitBytes   *float64 `json:"disk_limit_bytes"`
	MeasuredAt       *string  `json:"measured_at"`
	LastTurnAt       *string  `json:"last_turn_at"`
	TurnsReadAt      *string  `json:"turns_read_at"`
	SpendUSD         *float64 `json:"spend_usd"`
	SpendReadAt      *string  `json:"spend_read_at"`
	LogsURL          *string  `json:"logs_url"`
}

func assertV1SameRosterAnswer(t *testing.T, cell v1SameCell, body []byte, corpus listseed.Corpus) {
	t.Helper()
	ids := cell.subject.sessions
	if cell.read.route == "GET /api/v1/agents/pods" {
		ids = make([]int, 0, len(cell.subject.sessions))
		for _, id := range cell.subject.sessions {
			if id%4 != 3 {
				ids = append(ids, id)
			}
		}
	}
	total := len(ids)
	start := min(cell.subject.offset, total)
	ids = ids[start:min(start+cell.subject.limit, total)]
	if cell.read.route == "GET /api/v1/agents/states" {
		var answer v1SameRosterPage[v1SameStateRow]
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Errorf("%s: decode the states page: %v", cell.describe(""), err)
			return
		}
		want := v1SameRosterPage[v1SameStateRow]{Items: []v1SameStateRow{}, Total: total, Limit: cell.subject.limit, Offset: cell.subject.offset}
		for _, id := range ids {
			session := corpus.Sessions[id]
			host := session.Host
			if host == "" {
				host = session.MachineID
			}
			row := v1SameStateRow{
				SessionID: session.SessionID, Title: session.Title, Dir: session.Dir, MachineID: session.MachineID,
				Host: host, Roles: session.Roles, Capabilities: session.Capabilities, State: session.State,
			}
			if id%10 == 9 {
				row.LastSeen = &session.LastSeen
			}
			want.Items = append(want.Items, row)
		}
		if !reflect.DeepEqual(answer, want) {
			t.Errorf("%s: states page = %+v, want %+v", cell.describe(""), answer, want)
		}
		return
	}
	var answer v1SameRosterPage[v1SamePodRow]
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Errorf("%s: decode the pods page: %v", cell.describe(""), err)
		return
	}
	if answer.Total != total || answer.Limit != cell.subject.limit || answer.Offset != cell.subject.offset || len(answer.Items) != len(ids) || len(ids) == 0 {
		t.Errorf("%s: pods page has total=%d limit=%d offset=%d and %d items, want total=%d limit=%d offset=%d and %d nonempty items",
			cell.describe(""), answer.Total, answer.Limit, answer.Offset, len(answer.Items), total, cell.subject.limit, cell.subject.offset, len(ids))
		return
	}
	for index, id := range ids {
		row := answer.Items[index]
		if row.LogsURL == nil || *row.LogsURL == "" {
			t.Errorf("%s: pod %d has no logs address", cell.describe(""), id)
		}
		row.LogsURL = nil
		restarts := int64(2)
		cpu, cpuLimit := 0.25, 2.0
		memory, memoryLimit := 1048576.0, 8388608.0
		disk, diskLimit := 4096.0, 65536.0
		measured := "2026-11-01T00:00:00Z"
		want := v1SamePodRow{
			SessionID: listseed.SessionID(id), Pod: fmt.Sprintf("worker-%03d", id), State: []string{"running", "pending", "ended"}[id%3],
			Restarts: &restarts, CPUCores: &cpu, CPULimitCores: &cpuLimit, MemoryBytes: &memory, MemoryLimitBytes: &memoryLimit,
			DiskBytes: &disk, DiskLimitBytes: &diskLimit, MeasuredAt: &measured,
		}
		if !reflect.DeepEqual(row, want) {
			t.Errorf("%s: pod %d = %+v, want %+v", cell.describe(""), id, row, want)
		}
	}
}
