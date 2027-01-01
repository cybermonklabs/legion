//go:build testhooks

package apitest

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion/legionseed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func NameLegionDaemon(t *testing.T, handler http.Handler, project, stateURL string) {
	t.Helper()
	written := DispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/"+project+"/legion/daemon",
		map[string]any{"state_url": stateURL}, "alice")
	if written.Code != http.StatusOK {
		t.Fatalf("name %s's daemon: status=%d body=%s", project, written.Code, written.Body.String())
	}
}

func LegionExec(t *testing.T, database *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("seed (%s): %v", sql, err)
	}
}

func SeedLegionIssue(t *testing.T, database *store.Store, project string, number int, title, rank string, priority *int, parent string) string {
	t.Helper()
	key := fmt.Sprintf("%s-%d", project, number)
	var parentKey *string
	if parent != "" {
		parentKey = &parent
	}
	LegionExec(t, database, `insert into issues (key, project_key, number, title, status, rank, priority, parent_key, created_by)
		values ($1, $2, $3, $4, 'in_progress', $5, $6, $7, '{"kind":"user","id":"alice"}'::jsonb)`,
		key, project, number, title, rank, priority, parentKey)
	return key
}

func SeedLegionObservation(t *testing.T, database *store.Store, project, issue, field, value string, at time.Time) {
	t.Helper()
	LegionExec(t, database, legionseed.One, project, issue, field, value, at)
}

func SeedLegionRead(t *testing.T, database *store.Store, project string, at time.Time, failure string) {
	t.Helper()
	var message *string
	if failure != "" {
		message = &failure
	}
	LegionExec(t, database, `insert into legion_reads (project, read_at, ok, error, bytes)
		values ($1, $2, $3, $4, 1024)`, project, at, failure == "", message)
}

// AnnounceLegionRead announces the project's newest legion_reads row as the intake does, and
// nothing where the project has none.
func AnnounceLegionRead(t *testing.T, database *store.Store, project string) {
	t.Helper()
	LegionExec(t, database, `
		select pg_notify($2, newest.id::text)
		from (select id from legion_reads where project = $1 order by id desc limit 1) newest`, project, legion.StateChannel)
}

func SeedLegionBoard(t *testing.T, database *store.Store, project string, now time.Time) {
	t.Helper()
	ago := func(hours float64) time.Time { return now.Add(-time.Duration(hours * float64(time.Hour))) }
	p1 := 1
	p0 := 0
	keys := []struct {
		number        int
		title, rank   string
		priority      *int
		parent, phase string
	}{
		{10, "The answered root", "a", &p0, "", "awaiting_person"},
		{1, "The queued root", "b", &p1, "", "admitted"},
		{2, "The blocked root", "c", nil, "", "admitted"},
		{3, "The design root", "d", &p1, "", "admitted"},
		{4, "The implementer's child", "e", nil, project + "-3", "implementing"},
		{5, "The person's root", "f", nil, "", "awaiting_person"},
		{6, "The held issue", "g", nil, "", "held"},
		{7, "The finished issue", "h", nil, "", "done"},
		{8, "The unstarted child", "i", nil, project + "-3", "admitted"},
		{11, "The parent waiting on its child", "j", nil, "", "awaiting_children"},
		{12, "The parent's open child", "k", nil, project + "-11", "admitted"},
		{13, "The parent whose last child closed", "l", nil, "", "awaiting_children"},
		{14, "The closed child", "m", nil, project + "-13", "done"},
	}
	for _, issue := range keys {
		key := SeedLegionIssue(t, database, project, issue.number, issue.title, issue.rank, issue.priority, issue.parent)
		SeedLegionObservation(t, database, project, key, legion.FieldPhase, `"`+issue.phase+`"`, ago(3))
	}
	SeedLegionObservation(t, database, project, project+"-3", legion.FieldSlot, `0`, ago(5))
	SeedLegionObservation(t, database, project, project+"-4", legion.FieldSlot, `1`, ago(4))
	SeedLegionObservation(t, database, project, project+"-4", legion.ClaimFieldPrefix+"implementer", `"working"`, ago(2))
	SeedLegionObservation(t, database, project, project+"-4", legion.ClaimFieldPrefix+"reviewer", `"idle"`, ago(2))
	SeedLegionObservation(t, database, project, project+"-10", legion.FieldWaitingOn,
		`{"kind":"ask","since":"2026-11-03T09:00:00Z","answeredAt":"2026-11-03T10:00:00Z"}`, ago(6))
	SeedLegionObservation(t, database, project, project+"-5", legion.FieldWaitingOn,
		`{"kind":"gate","since":"2026-11-03T08:00:00Z"}`, ago(6))
	SeedLegionObservation(t, database, project, legion.AdmissionKey, legion.FieldAdmission, fmt.Sprintf(`{
		"cap": 4,
		"active": [%q, %q],
		"waiting": [%q, %q],
		"blocked": [{"issue": %q, "blockedBy": [%q]}, {"issue": %q, "blockedBy": [%q]}]
	}`, project+"-3", project+"-4", project+"-10", project+"-1", project+"-2", project+"-99", project+"-11", project+"-12"), ago(3))
	SeedLegionRead(t, database, project, ago(0.01), "")
}

type fakeLegionDaemon struct {
	*httptest.Server
	project string
	mu      sync.Mutex
	body    string
}

func NewFakeLegionDaemon(t *testing.T, handler http.Handler, project string) *fakeLegionDaemon {
	t.Helper()
	daemon := &fakeLegionDaemon{project: project}
	daemon.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != legion.StatePath {
			http.NotFound(w, r)
			return
		}
		daemon.mu.Lock()
		body := daemon.body
		daemon.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	testcleanup.Add(t, daemon.Close)
	NameLegionDaemon(t, handler, project, daemon.URL)
	return daemon
}

func (d *fakeLegionDaemon) serves(body string) {
	d.mu.Lock()
	d.body = body
	d.mu.Unlock()
}

func (d *fakeLegionDaemon) Read(t *testing.T, database *store.Store, body string) {
	t.Helper()
	d.serves(body)
	readLegionWhole(t, database, d.project)
}

func readLegionWhole(t *testing.T, database *store.Store, project string) {
	t.Helper()
	setting, err := legion.GetSettings(t.Context(), database.Pool, project)
	if err != nil {
		t.Fatalf("read the Legion setting of %s: %v", project, err)
	}
	if err := legion.ReadWhole(t.Context(), database.Pool, setting, legion.ReadReasonStart); err != nil {
		t.Fatalf("read the daemon of %s whole: %v", project, err)
	}
}

func LegionStateOf(project, issues string) string {
	return fmt.Sprintf(`{"daemon":{"project":%q,"stateSeq":1,"stateId":"3f6b2c8e-91d4-4a7b-b5e0-6c2d8f1a9e47"},
		"settings":{"dispatch_url":"http://dispatch.internal.example"},
		"issues":{%s}}`, project, issues)
}

func SeedLegionBoards(t *testing.T, handler http.Handler, database *store.Store, now time.Time, projects ...string) {
	t.Helper()
	SeedLegionProjects(t, handler, projects...)
	for _, project := range projects {
		NameLegionDaemon(t, handler, project, "http://legion-hub.invalid:13370")
		SeedLegionBoard(t, database, project, now)
	}
}

const LogRetitleSQL = `
	with retitled as (update issues set title = $1 where key = any($2) returning project_key, key)
	select delivery_change_log('issue_facts', null, project_key, key, null, null) from retitled`

func LogRetitle(t *testing.T, database *store.Store, title string, keys ...string) {
	t.Helper()
	logged, err := database.Pool.Exec(t.Context(), LogRetitleSQL, title, keys)
	if err != nil || logged.RowsAffected() != int64(len(keys)) {
		t.Fatalf("title %v %q with their changes logged %d of them: %v", keys, title, logged.RowsAffected(), err)
	}
}
