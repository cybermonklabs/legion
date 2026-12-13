//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func init() {
	for _, spec := range []struct {
		name  string
		dRows []string
		run   func(t *testing.T, h *identifierRefusalsHarness)
	}{
		{"last-error/permission", []string{"D17", "D38"}, r4PreparedLastErrorPermission},
		{"last-error/permission-502", []string{"D17", "D38"}, r4PreparedLastErrorPermission502},
		{"last-error/search", []string{"D17", "D38"}, r4PreparedLastErrorSearch},
		{"last-error/graphql", []string{"D17", "D38"}, r4PreparedLastErrorGraphQL},
		{"last-error/split-unicode", []string{"D19", "D38"}, r4PreparedLastErrorSplitUnicode},
		{"last-error/retained-invalid", []string{"D19"}, r4PreparedLastErrorRetainedInvalid},
		{"last-error/omitted-invalid", []string{"D19"}, r4PreparedLastErrorOmittedInvalid},
		{"last-error/repair-expands", []string{"D19"}, r4PreparedLastErrorRepairExpands},
		{"last-error/repair-shrinks", []string{"D19"}, r4PreparedLastErrorRepairShrinks},
		{"last-error/valid-legacy-cut", []string{"D19", "D38"}, r4PreparedLastErrorValidLegacyCut},
		{"last-error/sql-failure", []string{"D19"}, r4PreparedLastErrorSQLFailure},
		{"last-error/hub-verdict", []string{"D19", "D38"}, r4PreparedLastErrorHubVerdict},
	} {
		registerR4Case(r4Case{
			Name:  spec.name,
			PRow:  "P10",
			DRows: spec.dRows,
			Run:   spec.run,
		})
	}
}

const (
	r4PreparedLastErrorLimit = 4000
	r4PreparedDeployRepo     = "acme/deploy"
)

// r4PreparedDeliveryKeys are the stand-in endpoints a delivery reconcile pass reads, whose answers
// a case counts. The installation token's mints are left out: each process caches its token and
// mints again on its own restart timing, which no identifier change moves.
var r4PreparedDeliveryKeys = []string{"install", "graphql", "deploy_runs", "pr_runs"}

// r4PreparedReconcileOverride is an answer the delivery stand-in gives in place of an endpoint's
// ordinary one. Block holds the request until its sender gives it up, so a case can stop a process
// while one of its reads is in flight.
type r4PreparedReconcileOverride struct {
	Status      int
	Body        []byte
	ContentType string
	Block       bool
}

type r4PreparedReconcileGitHub struct {
	server *httptest.Server
	mu     sync.Mutex
	// overrides answer an endpoint by key in place of its ordinary answer.
	overrides map[string]*r4PreparedReconcileOverride
	// sequences answer the nth request an endpoint gets since the counts were reset, ahead of
	// overrides; a nil answer is the ordinary one.
	sequences map[string]func(n int) *r4PreparedReconcileOverride
	asked     map[string]int
	served    map[string]int
	targets   map[string]string
	blocked   chan struct{}
	// released ends every blocked request once the case is done: a stopped process's connection
	// can outlive it, and the server's close waits for every handler to return.
	released chan struct{}
	unknowns []string
}

func r4PreparedNewReconcileGitHub(t *testing.T) *r4PreparedReconcileGitHub {
	t.Helper()
	g := &r4PreparedReconcileGitHub{
		overrides: map[string]*r4PreparedReconcileOverride{},
		sequences: map[string]func(int) *r4PreparedReconcileOverride{},
		asked:     map[string]int{},
		served:    map[string]int{},
		targets:   map[string]string{},
		blocked:   make(chan struct{}, 1),
		released:  make(chan struct{}),
	}
	g.server = githubtest.Serve(t, githubtest.Spec{Handle: g.serve})
	t.Cleanup(func() { close(g.released) })
	return g
}

func r4PreparedReconcileKey(r *http.Request) string {
	escaped := r.URL.EscapedPath()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/deploy/installation":
		return "install"
	case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
		return "app_installations"
	case r.Method == http.MethodGet && r.URL.Path == "/installation/repositories":
		return "installation_repositories"
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/app/installations/") && strings.HasSuffix(r.URL.Path, "/access_tokens"):
		return "access_tokens"
	case r.Method == http.MethodPost && r.URL.Path == "/graphql":
		return "graphql"
	case r.Method == http.MethodGet && strings.Contains(escaped, "/actions/workflows/") && strings.HasSuffix(r.URL.Path, "/runs"):
		if strings.Contains(escaped, "deploy.yaml") {
			return "deploy_runs"
		}
		return "pr_runs"
	case r.Method == http.MethodGet && r.URL.Path == "/app/hook/deliveries":
		return "hook_deliveries"
	}
	return ""
}

func r4PreparedReconcileOrdinary(key string) (int, any) {
	permissions := map[string]string{"contents": "read", "actions": "read", "pull_requests": "read", "checks": "read"}
	switch key {
	case "install":
		return http.StatusOK, map[string]any{"id": 1, "app_slug": "r4p-delivery", "permissions": permissions}
	case "app_installations":
		return http.StatusOK, []map[string]any{{"id": 1, "app_slug": "r4p-delivery", "account": map[string]any{"login": "acme"}, "permissions": permissions}}
	case "installation_repositories":
		return http.StatusOK, map[string]any{"total_count": 1, "repositories": []map[string]any{{"full_name": r4PreparedDeployRepo}}}
	case "access_tokens":
		return http.StatusCreated, map[string]any{"token": "ghs_r4p_delivery", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	case "graphql":
		return http.StatusOK, map[string]any{"data": map[string]any{"search": map[string]any{
			"issueCount": 0, "pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""}, "nodes": []any{},
		}}}
	case "deploy_runs", "pr_runs":
		return http.StatusOK, map[string]any{"total_count": 0, "workflow_runs": []any{}}
	case "hook_deliveries":
		return http.StatusOK, []any{}
	}
	return http.StatusNotFound, map[string]any{"message": "Not Found"}
}

func (g *r4PreparedReconcileGitHub) serve(w http.ResponseWriter, r *http.Request) {
	key := r4PreparedReconcileKey(r)
	g.mu.Lock()
	g.asked[key]++
	g.targets[key] = "http://" + r.Host + r.URL.RequestURI()
	answer := g.overrides[key]
	if sequence := g.sequences[key]; sequence != nil {
		answer = sequence(g.asked[key])
	}
	if key == "" && len(g.unknowns) < 20 {
		g.unknowns = append(g.unknowns, r.Method+" "+r.URL.EscapedPath())
	}
	g.mu.Unlock()
	if answer == nil {
		status, payload := r4PreparedReconcileOrdinary(key)
		body, _ := json.Marshal(payload)
		answer = &r4PreparedReconcileOverride{Status: status, Body: body}
	}
	if answer.Block {
		select {
		case g.blocked <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-g.released:
		}
		return
	}
	contentType := answer.ContentType
	if contentType == "" {
		contentType = "application/json"
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(answer.Status)
	_, _ = w.Write(answer.Body)
	g.mu.Lock()
	g.served[key+" "+strconv.Itoa(answer.Status)]++
	g.mu.Unlock()
}

func (g *r4PreparedReconcileGitHub) setOverride(key string, ov *r4PreparedReconcileOverride) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if ov == nil {
		delete(g.overrides, key)
		return
	}
	copyOv := *ov
	copyOv.Body = bytes.Clone(ov.Body)
	g.overrides[key] = &copyOv
}

func (g *r4PreparedReconcileGitHub) setSequence(key string, sequence func(n int) *r4PreparedReconcileOverride) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.sequences[key] = sequence
}

func (g *r4PreparedReconcileGitHub) clearOverrides() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.overrides = map[string]*r4PreparedReconcileOverride{}
	g.sequences = map[string]func(int) *r4PreparedReconcileOverride{}
}

func (g *r4PreparedReconcileGitHub) resetCounts() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked = map[string]int{}
	g.served = map[string]int{}
}

func (g *r4PreparedReconcileGitHub) askedOf(key string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.asked[key]
}

func (g *r4PreparedReconcileGitHub) targetOf(key string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.targets[key]
}

// observeServed adds the answers the stand-in gave each delivery endpoint since the counts were
// reset to obs's counters under prefix.
func (g *r4PreparedReconcileGitHub) observeServed(obs *r4Observation, prefix string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for answered, count := range g.served {
		key, _, _ := strings.Cut(answered, " ")
		for _, counted := range r4PreparedDeliveryKeys {
			if key == counted {
				obs.Probes[prefix+"github "+answered] = int64(count)
			}
		}
	}
}

func r4PreparedGraphQLErrorBody(message string) []byte {
	body, _ := json.Marshal(map[string]any{
		"errors": []map[string]string{{"message": message}},
	})
	return body
}

// r4PreparedStartDeliveryStack starts a process whose delivery reconcile reads the stand-in every
// interval and once at start. A case that counts one pass's reads gives an interval no case
// outlasts, and restarts the process for each pass.
func r4PreparedStartDeliveryStack(t *testing.T, h *identifierRefusalsHarness, role r4PreparedRole, gh *r4PreparedReconcileGitHub, label, interval string) *r4PreparedStack {
	t.Helper()
	stack := r4PreparedStart(t, h, role, r4PreparedStackOptions{
		GitHubURL: gh.server.URL,
		Env: map[string]string{
			"DISPATCH_TEST_HOOKS":                       "1",
			"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": interval,
			"DISPATCH_TEST_RECONCILE_AT_START":          "1",
			"DISPATCH_TEST_REDELIVERY_INTERVAL":         "1h",
			"DISPATCH_TEST_CI_RECONCILE_INTERVAL":       "1h",
		},
		Label: label,
	})
	if _, err := stack.Pool.Exec(context.Background(), `
		insert into delivery_settings (
			singleton, deploy_repo, deploy_workflow_path, production_job_names,
			pr_checks_workflow_path, population_authors, excluded_repos, updated_by
		) values (
			true, 'acme/deploy', '.github/workflows/deploy.yaml', array['production'],
			'.github/workflows/pr.yaml', '{}', '{}', '{"kind":"user","id":"ada@example.test"}'
		) on conflict (singleton) do nothing
	`); err != nil {
		t.Fatalf("%s seed delivery_settings: %v", stack.Role, err)
	}
	return stack
}

func r4PreparedReadDeliveryFreshness(t *testing.T, s *r4PreparedStack) (lastReconcileAt *time.Time, lastError *string) {
	t.Helper()
	if err := s.Pool.QueryRow(context.Background(),
		`select last_reconcile_at, last_error from delivery_settings where singleton`,
	).Scan(&lastReconcileAt, &lastError); err != nil {
		t.Fatalf("%s query delivery_settings: %v", s.Role, err)
	}
	return lastReconcileAt, lastError
}

// r4PreparedRestartReconcile restarts the process so its delivery reconcile runs its at-start pass
// again. That pass records its lease period served, and a restarted process's at-start pass skips
// a served period without reading GitHub, so the served period is forgotten first.
func r4PreparedRestartReconcile(t *testing.T, s *r4PreparedStack) {
	t.Helper()
	if _, err := s.Pool.Exec(context.Background(), `delete from duty_passes where lease like 'delivery-reconcile%'`); err != nil {
		t.Fatalf("%s forget the served delivery-reconcile period: %v", s.Role, err)
	}
	s.restart(t, nil)
}

func r4PreparedReadDeliveryCause(t *testing.T, s *r4PreparedStack) (at *time.Time, succeeded bool, cause string, found bool) {
	t.Helper()
	var recorded time.Time
	err := s.Pool.QueryRow(context.Background(),
		`select at, succeeded, coalesce(cause, '') from github_read_attempts where read = $1`,
		string(githubreads.DeliveryReconcile),
	).Scan(&recorded, &succeeded, &cause)
	if err != nil {
		return nil, false, "", false
	}
	return &recorded, succeeded, cause, true
}

func r4PreparedTimeValue(at *time.Time) any {
	if at == nil {
		return nil
	}
	return at.UTC().Format(time.RFC3339Nano)
}

func r4PreparedTextValue(value *string) any {
	if value == nil {
		return nil
	}
	return r4PreparedUnclock(*value)
}

// r4PreparedObserveDelivery adds the delivery settings' freshness and the delivery reconcile's
// newest attempt to obs under prefix, each diagnostic unclocked.
func r4PreparedObserveDelivery(t *testing.T, obs *r4Observation, prefix string, s *r4PreparedStack) {
	t.Helper()
	reconciledAt, lastError := r4PreparedReadDeliveryFreshness(t, s)
	r4PreparedObserveRow(obs, prefix+"delivery_settings", "singleton=true", map[string]any{
		"last_error": r4PreparedTextValue(lastError), "last_reconcile_at": r4PreparedTimeValue(reconciledAt),
	})
	if at, succeeded, cause, found := r4PreparedReadDeliveryCause(t, s); found {
		r4PreparedObserveRow(obs, prefix+"github_read_attempts", "read=delivery_reconcile", map[string]any{
			"at": r4PreparedTimeValue(at), "succeeded": succeeded, "cause": r4PreparedUnclock(cause),
		})
	}
}

// r4PreparedBindTableTimes binds each named timestamp column of every table obs holds to the
// comparison's windows.
func r4PreparedBindTableTimes(cfg *r4ComparisonConfig, obs *r4Observation, columns ...string) {
	if obs == nil {
		return
	}
	if cfg.TableTimestamps == nil {
		cfg.TableTimestamps = map[string]identifierTimestampBinding{}
	}
	for table, rows := range obs.Tables {
		for _, column := range columns {
			for _, row := range rows {
				if _, ok := row.Columns[column]; ok {
					cfg.TableTimestamps[table+"."+column] = identifierTimestampBinding{SourceColumn: table + "." + column}
				}
			}
		}
	}
}

func r4PreparedAwaitDeliverySuccess(t *testing.T, s *r4PreparedStack, gh *r4PreparedReconcileGitHub) time.Time {
	t.Helper()
	var reconciledAt time.Time
	r4PreparedPoll(t, s.Role+" clean delivery reconcile pass", r4PreparedWait, func() (string, bool) {
		at, lastErr := r4PreparedReadDeliveryFreshness(t, s)
		if at != nil && lastErr == nil {
			reconciledAt = *at
			return "", true
		}
		gh.mu.Lock()
		unknowns := strings.Join(gh.unknowns, ",")
		gh.mu.Unlock()
		errDesc := "<nil>"
		if lastErr != nil {
			errDesc = r4PreparedShape(*lastErr)
		}
		return fmt.Sprintf("last_reconcile_at=%v last_error=%s unknowns=[%s]", at, errDesc, unknowns), false
	})
	return reconciledAt
}

func r4PreparedAwaitLastErrorContaining(t *testing.T, s *r4PreparedStack, marker string) string {
	t.Helper()
	var got string
	r4PreparedPoll(t, s.Role+" delivery_settings.last_error containing "+marker, r4PreparedWait, func() (string, bool) {
		_, lastErr := r4PreparedReadDeliveryFreshness(t, s)
		if lastErr != nil && strings.Contains(*lastErr, marker) {
			got = *lastErr
			return "", true
		}
		if lastErr == nil {
			return "last_error=<nil>", false
		}
		return "last_error=" + r4PreparedShape(*lastErr), false
	})
	return got
}

// r4PreparedAwaitFailedPass waits for the pass whose last_error holds marker and for its failed
// attempt's cause holding marker.
func r4PreparedAwaitFailedPass(t *testing.T, s *r4PreparedStack, marker string) (lastError, cause string) {
	t.Helper()
	lastError = r4PreparedAwaitLastErrorContaining(t, s, marker)
	r4PreparedPoll(t, s.Role+" delivery_reconcile cause containing "+marker, r4PreparedWait, func() (string, bool) {
		_, succeeded, recorded, found := r4PreparedReadDeliveryCause(t, s)
		if found && !succeeded && strings.Contains(recorded, marker) {
			cause = recorded
			return "", true
		}
		return fmt.Sprintf("found=%t succeeded=%t", found, succeeded), false
	})
	return lastError, cause
}

func r4PreparedAwaitLastErrorOrReject(t *testing.T, s *r4PreparedStack, marker string, prevRejectLogs int) (stored string, rejected bool) {
	t.Helper()
	r4PreparedPoll(t, s.Role+" delivery_settings.last_error or rejected write for "+marker, r4PreparedWait, func() (string, bool) {
		_, lastErr := r4PreparedReadDeliveryFreshness(t, s)
		if lastErr != nil && strings.Contains(*lastErr, marker) {
			stored = *lastErr
			return "", true
		}
		if count := r4PreparedLogCount(s, "record reconcile error"); count > prevRejectLogs {
			rejected = true
			return "", true
		}
		return fmt.Sprintf("reject_logs=%d prev=%d last_error_nil=%t",
			r4PreparedLogCount(s, "record reconcile error"), prevRejectLogs, lastErr == nil), false
	})
	return stored, rejected
}

func r4PreparedDeliveryChangesCount(t *testing.T, s *r4PreparedStack) int {
	t.Helper()
	var exists bool
	if err := s.Pool.QueryRow(context.Background(), `select to_regclass('public.delivery_changes') is not null`).Scan(&exists); err != nil {
		t.Fatalf("%s check delivery_changes: %v", s.Role, err)
	}
	if !exists {
		return -1
	}
	var count int
	if err := s.Pool.QueryRow(context.Background(), `select count(*) from delivery_changes`).Scan(&count); err != nil {
		t.Fatalf("%s count delivery_changes: %v", s.Role, err)
	}
	return count
}

func r4PreparedAssertFreshnessCopies(t *testing.T, s *r4PreparedStack, wantLastError string) {
	t.Helper()
	extract := func(path string, body []byte) string {
		var top map[string]any
		if err := json.Unmarshal(body, &top); err != nil {
			t.Fatalf("%s decode %s: %v", s.Role, path, err)
		}
		if v, ok := top["last_error"].(string); ok {
			return v
		}
		if fr, ok := top["freshness"].(map[string]any); ok {
			if v, ok := fr["last_error"].(string); ok {
				return v
			}
		}
		t.Fatalf("%s %s returned no string last_error", s.Role, path)
		return ""
	}
	for _, path := range []string{
		"/api/v2/settings/delivery",
		"/api/v2/delivery/timeline",
		"/api/v2/delivery/measures",
		"/api/v2/delivery/pipeline",
	} {
		ans := s.call(t, credPersonalPerson, http.MethodGet, path, "", nil)
		if ans.status != http.StatusOK {
			t.Fatalf("%s GET %s status=%d", s.Role, path, ans.status)
		}
		got := extract(path, ans.body)
		if got != wantLastError {
			t.Errorf("%s GET %s last_error differs from delivery_settings.last_error (got %s; want %s)",
				s.Role, path, r4PreparedShape(got), r4PreparedShape(wantLastError))
		}
	}
}

// r4PreparedFreshnessWatch holds what a freshness-only write leaves as it was: the delivery
// settings' last_reconcile_at, the delivery change log, and the announcement on which the delivery
// intakes reload the settings (migration 0156).
type r4PreparedFreshnessWatch struct {
	stack       *r4PreparedStack
	listen      *pgx.Conn
	reconcileAt *time.Time
	changes     int
}

func r4PreparedWatchFreshnessOnly(t *testing.T, s *r4PreparedStack) *r4PreparedFreshnessWatch {
	t.Helper()
	ctx := context.Background()
	listen, err := pgx.Connect(ctx, s.DatabaseURL)
	if err != nil {
		t.Fatalf("%s connect for LISTEN: %v", s.Role, err)
	}
	t.Cleanup(func() { _ = listen.Close(context.Background()) })
	if _, err := listen.Exec(ctx, "listen "+delivery.SettingsChannel); err != nil {
		t.Fatalf("%s LISTEN %s: %v", s.Role, delivery.SettingsChannel, err)
	}
	reconcileAt, _ := r4PreparedReadDeliveryFreshness(t, s)
	return &r4PreparedFreshnessWatch{stack: s, listen: listen, reconcileAt: reconcileAt, changes: r4PreparedDeliveryChangesCount(t, s)}
}

// require ends the watch. Postgres hands a listener a channel's notifications in commit order, so
// the sentinel sent here arrives first exactly when no write before it announced a settings change.
func (w *r4PreparedFreshnessWatch) require(t *testing.T, label string) {
	t.Helper()
	ctx := context.Background()
	const sentinel = "r4p10-freshness-only"
	if _, err := w.stack.Pool.Exec(ctx, `select pg_notify($1, $2)`, delivery.SettingsChannel, sentinel); err != nil {
		t.Fatalf("%s send the settings sentinel: %v", label, err)
	}
	waitCtx, cancel := context.WithTimeout(ctx, r4PreparedWait)
	defer cancel()
	notification, err := w.listen.WaitForNotification(waitCtx)
	if err != nil {
		t.Fatalf("%s wait for the settings sentinel: %v", label, err)
	}
	if notification.Payload != sentinel {
		t.Errorf("%s: a freshness-only write announced a delivery settings change on %s", label, delivery.SettingsChannel)
	}
	reconcileAt, _ := r4PreparedReadDeliveryFreshness(t, w.stack)
	if (reconcileAt == nil) != (w.reconcileAt == nil) || reconcileAt != nil && !reconcileAt.Equal(*w.reconcileAt) {
		t.Errorf("%s: a failed pass moved last_reconcile_at (%v -> %v)", label, w.reconcileAt, reconcileAt)
	}
	if changes := r4PreparedDeliveryChangesCount(t, w.stack); changes != w.changes {
		t.Errorf("%s: a freshness-only write added delivery_changes rows (%d -> %d)", label, w.changes, changes)
	}
}

type r4PreparedContributorVariant struct {
	name     string
	token    string
	prepared bool
}

var r4PreparedContributorVariants = []r4PreparedContributorVariant{
	{"lone-cr", "R4P10LA\rR4P10LB", true},
	{"ordinary", "R4P10PA-plain-R4P10PB", false},
	{"lf", "R4P10LFA\nR4P10LFB", false},
	{"crlf", "R4P10CA\r\nR4P10CB", false},
	{"mixed", "R4P10MA\r\r\nR4P10MB", true},
	{"literal", `R4P10LTA\rR4P10LTB`, false},
}

// r4PreparedContributorPass is what one reconcile pass of a contributor variant left: its
// last_error and first cause, the stand-in URL the variant's endpoint was read at and the body it
// answered.
type r4PreparedContributorPass struct {
	lastError string
	cause     string
	target    string
	body      []byte
}

// r4PreparedRunContributorCase runs each variant as the one pass a restart starts, so each
// observation holds exactly that pass's reads. Where clientNotes is set the failing read is one the
// GitHub client notes itself, and the first cause is that note; otherwise it is the loop's note of
// the step that failed, which last_error begins with.
func r4PreparedRunContributorCase(t *testing.T, h *identifierRefusalsHarness, label, overrideKey string, status int, makeBody func(tok string) []byte, clientNotes bool) {
	t.Helper()
	roles := r4PreparedRolesOf(h)
	gh := r4PreparedNewReconcileGitHub(t)
	collect := func(role r4PreparedRole, variants []r4PreparedContributorVariant) (*r4Observation, map[string]r4PreparedContributorPass) {
		obs := r4PreparedNewObservation(role.Name)
		gh.clearOverrides()
		stack := r4PreparedStartDeliveryStack(t, h, role, gh, label, "1h")
		defer stack.stop(t)
		r4PreparedRestartReconcile(t, stack)
		r4PreparedAwaitDeliverySuccess(t, stack, gh)
		passes := map[string]r4PreparedContributorPass{}
		for index, v := range variants {
			marker := fmt.Sprintf("R4P10M%d%s", index, strings.ToUpper(label[:min(4, len(label))]))
			body := makeBody(marker + ":" + v.token)
			gh.setOverride(overrideKey, &r4PreparedReconcileOverride{Status: status, Body: body})
			gh.resetCounts()
			r4PreparedRestartReconcile(t, stack)
			lastError, cause := r4PreparedAwaitFailedPass(t, stack, marker)
			prefix := v.name + "|"
			r4PreparedObserveDelivery(t, obs, prefix, stack)
			gh.observeServed(obs, prefix)
			if r4PreparedObserveLog(obs, prefix+"error-log", stack.Process.logLines("level=ERROR", "dispatch delivery: ", marker)) == 0 {
				t.Errorf("%s %s/%s: the loop logged no error line holding the variant's marker", role.Name, label, v.name)
			}
			if index == 0 {
				r4PreparedAssertFreshnessCopies(t, stack, lastError)
			}
			passes[v.name] = r4PreparedContributorPass{lastError: lastError, cause: cause, target: gh.targetOf(overrideKey), body: body}
			r4PreparedEvidence(t, []string{"D17", "D38"}, fmt.Sprintf("role=%s case=%s variant=%s", role.Name, label, v.name),
				"last_error="+r4PreparedShape(lastError), "cause="+r4PreparedShape(cause))
		}
		return obs, passes
	}

	variants := r4PreparedContributorVariants
	var wObs, bObs *r4Observation
	var bPasses map[string]r4PreparedContributorPass
	if roles.Warning != nil {
		wObs, _ = collect(*roles.Warning, variants[:1])
	}
	if roles.Base != nil {
		bObs, bPasses = collect(*roles.Base, variants)
	}
	hObs, hPasses := collect(roles.Head, variants)

	// The selection rule holds on the baseline; on H only the lone CRs of its texts change.
	firstNote := func(role string, v r4PreparedContributorVariant, pass r4PreparedContributorPass, prepare func(string) string) {
		if clientNotes {
			want := prepare(r4PreparedLegacyCause("GET " + githubapp.ShownBody(pass.target) + ": " + githubapp.StatusText(status, pass.body)))
			if pass.cause != want {
				t.Errorf("%s %s/%s: the first cause is not the client's note of the answer (cause %s; want %s)",
					role, label, v.name, r4PreparedShape(pass.cause), r4PreparedShape(want))
			}
			if pass.cause != prepare(r4PreparedLegacyCause(pass.lastError)) {
				t.Errorf("%s %s/%s: the cause and last_error do not carry the one returned error", role, label, v.name)
			}
			return
		}
		if !strings.HasPrefix(pass.lastError, pass.cause) {
			t.Errorf("%s %s/%s: last_error does not begin with the step's note the cause holds (cause %s; last_error %s)",
				role, label, v.name, r4PreparedShape(pass.cause), r4PreparedShape(pass.lastError))
		}
	}
	for _, v := range variants {
		if bPasses != nil {
			firstNote("B", v, bPasses[v.name], func(s string) string { return s })
			continue
		}
		pass := hPasses[v.name]
		firstNote(roles.Head.Name, v, pass, r4PreparedLineFeeds)
		if v.prepared && (r4PreparedHoldsLoneCR(pass.lastError) || r4PreparedHoldsLoneCR(pass.cause)) {
			t.Errorf("%s/%s: P last_error or cause still holds a raw lone CR", label, v.name)
		}
		if !v.prepared && !strings.Contains(pass.lastError, v.token) {
			t.Errorf("%s/%s: P last_error does not keep the control's bytes (%s)", label, v.name, r4PreparedShape(pass.lastError))
		}
	}

	var permitted []r4PermittedTransform
	for _, v := range variants {
		if v.prepared {
			permitted = append(permitted,
				r4PreparedLineFeedsAt("P10-last-error", r4TableLocation(v.name+"|delivery_settings", "singleton=true", "last_error")),
				r4PreparedLineFeedsAt("P09-cause", r4TableLocation(v.name+"|github_read_attempts", "read=delivery_reconcile", "cause")))
		}
	}
	bToH := r4ComparisonConfig{Permitted: permitted}
	r4PreparedBindTableTimes(&bToH, bObs, "last_reconcile_at", "at")
	var wToB r4ComparisonConfig
	var wBase *r4Observation
	if wObs != nil && bObs != nil {
		wBase = r4PreparedOnly(bObs, variants[0].name+"|")
		r4PreparedBindTableTimes(&wToB, wObs, "last_reconcile_at", "at")
	}
	r4PreparedCompare(t, "last-error/"+label, wObs, wBase, bObs, hObs, wToB, bToH)
}

func r4PreparedLastErrorPermission(t *testing.T, h *identifierRefusalsHarness) {
	r4PreparedRunContributorCase(t, h, "perm422", "install", http.StatusUnprocessableEntity, func(tok string) []byte {
		return []byte(tok)
	}, true)
}

func r4PreparedLastErrorPermission502(t *testing.T, h *identifierRefusalsHarness) {
	r4PreparedRunContributorCase(t, h, "perm502", "install", http.StatusBadGateway, func(tok string) []byte {
		return []byte(tok)
	}, true)
}

func r4PreparedLastErrorSearch(t *testing.T, h *identifierRefusalsHarness) {
	r4PreparedRunContributorCase(t, h, "search422", "graphql", http.StatusUnprocessableEntity, func(tok string) []byte {
		return []byte(tok)
	}, false)
}

func r4PreparedLastErrorGraphQL(t *testing.T, h *identifierRefusalsHarness) {
	r4PreparedRunContributorCase(t, h, "graphql200", "graphql", http.StatusOK, r4PreparedGraphQLErrorBody, false)
}

// r4PreparedCalibrateGraphQL measures where a GraphQL error message lands inside the joined
// last_error on this stack: the bytes before it and after it. The window bounds in that text are
// RFC 3339 seconds, so both lengths hold across passes and a cut-boundary case places its byte at
// 4,000 from them.
func r4PreparedCalibrateGraphQL(t *testing.T, s *r4PreparedStack, gh *r4PreparedReconcileGitHub) (prefixLen, tailLen int) {
	t.Helper()
	const probe = "R4P10CALIBPROBE"
	gh.setOverride("graphql", &r4PreparedReconcileOverride{
		Status: http.StatusOK,
		Body:   r4PreparedGraphQLErrorBody(probe),
	})
	lastErr := r4PreparedAwaitLastErrorContaining(t, s, probe)
	idx := strings.Index(lastErr, probe)
	if idx < 0 || strings.Count(lastErr, probe) != 1 {
		t.Fatalf("%s calibration probe appears %d times in last_error", s.Role, strings.Count(lastErr, probe))
	}
	return idx, len(lastErr) - idx - len(probe)
}

func r4PreparedLastErrorSplitUnicode(t *testing.T, h *identifierRefusalsHarness) {
	roles := r4PreparedRolesOf(h)
	gh := r4PreparedNewReconcileGitHub(t)
	// at is the joined last_error's byte offset of a three-byte '€'. At 3,999 the legacy 4,000-byte
	// cut splits it, which Postgres refuses; at 3,997 and at 4,000 the cut falls on its boundary.
	subs := []struct {
		name     string
		tag      string
		at       int
		storable bool
	}{
		{"split", "R4P10SPLIT:", r4PreparedLastErrorLimit - 1, false},
		{"boundary-end", "R4P10BEND:", r4PreparedLastErrorLimit - 3, true},
		{"boundary-start", "R4P10BSTART:", r4PreparedLastErrorLimit, true},
	}
	type stored struct {
		value    string
		rejected bool
		fullLen  int
	}
	runRole := func(role r4PreparedRole) (*r4Observation, map[string]stored) {
		obs := r4PreparedNewObservation(role.Name)
		gh.clearOverrides()
		stack := r4PreparedStartDeliveryStack(t, h, role, gh, "split-unicode", "1s")
		defer stack.stop(t)
		r4PreparedAwaitDeliverySuccess(t, stack, gh)
		prefixLen, tailLen := r4PreparedCalibrateGraphQL(t, stack, gh)
		out := map[string]stored{}
		for _, sub := range subs {
			head := sub.tag + "KEEP\r\nCRLF"
			padLen := sub.at - prefixLen - len(head)
			if padLen < 0 {
				t.Fatalf("%s prefixLen=%d too large for split-unicode/%s", role.Name, prefixLen, sub.name)
			}
			msg := head + strings.Repeat("a", padLen) + "€" + "R4CR\rTAIL" + strings.Repeat("b", 40)
			watch := r4PreparedWatchFreshnessOnly(t, stack)
			prevRejects := r4PreparedLogCount(stack, "record reconcile error")
			gh.setOverride("graphql", &r4PreparedReconcileOverride{Status: http.StatusOK, Body: r4PreparedGraphQLErrorBody(msg)})
			value, rejected := r4PreparedAwaitLastErrorOrReject(t, stack, sub.tag, prevRejects)
			watch.require(t, role.Name+" split-unicode/"+sub.name)
			out[sub.name] = stored{value: value, rejected: rejected, fullLen: prefixLen + len(msg) + tailLen}
			if sub.storable {
				r4PreparedObserveRow(obs, sub.name+"|delivery_settings", "singleton=true", map[string]any{"last_error": r4PreparedUnclock(value)})
			} else if !rejected {
				r4PreparedAssertFreshnessCopies(t, stack, value)
			}
			r4PreparedEvidence(t, []string{"D19"}, fmt.Sprintf("role=%s sub=%s rejected=%t", role.Name, sub.name, rejected), r4PreparedShape(value))
		}
		return obs, out
	}

	var bObs *r4Observation
	var bOut map[string]stored
	if roles.Base != nil {
		bObs, bOut = runRole(*roles.Base)
	}
	hObs, hOut := runRole(roles.Head)
	for _, sub := range subs {
		if bOut != nil && bOut[sub.name].rejected == sub.storable {
			t.Errorf("B split-unicode/%s: rejected=%t, want %t", sub.name, bOut[sub.name].rejected, !sub.storable)
		}
		got := hOut[sub.name]
		if got.rejected {
			t.Errorf("%s split-unicode/%s: logged a rejected write instead of storing a whole-character prefix", roles.Head.Name, sub.name)
			continue
		}
		wantMarker := fmt.Sprintf(" ... (truncated from %d bytes)", got.fullLen)
		if !utf8.ValidString(got.value) || strings.IndexByte(got.value, 0) >= 0 || r4PreparedHoldsLoneCR(got.value) {
			t.Errorf("%s split-unicode/%s: stored value is not storable text without a lone CR (%s)", roles.Head.Name, sub.name, r4PreparedShape(got.value))
		}
		if !strings.HasSuffix(got.value, wantMarker) {
			t.Errorf("%s split-unicode/%s: expected the truthful marker %q (%s)", roles.Head.Name, sub.name, wantMarker, r4PreparedShape(got.value))
		}
		kept := strings.TrimSuffix(got.value, wantMarker)
		if !strings.Contains(kept, "KEEP\r\nCRLF") {
			t.Errorf("%s split-unicode/%s: the retained CRLF control lost its bytes (%s)", roles.Head.Name, sub.name, r4PreparedShape(kept))
		}
		switch sub.name {
		case "split":
			if len(kept) != r4PreparedLastErrorLimit-1 || strings.Contains(kept, "\uFFFD") {
				t.Errorf("%s split-unicode/split: the split '€' must be left out whole (kept %s)", roles.Head.Name, r4PreparedShape(kept))
			}
		case "boundary-end":
			if len(kept) != r4PreparedLastErrorLimit || !strings.HasSuffix(kept, "€") {
				t.Errorf("%s split-unicode/boundary-end: a '€' ending at byte 4,000 is kept whole (kept %s)", roles.Head.Name, r4PreparedShape(kept))
			}
		case "boundary-start":
			if len(kept) != r4PreparedLastErrorLimit || !strings.HasSuffix(kept, "a") {
				t.Errorf("%s split-unicode/boundary-start: a '€' starting at byte 4,000 is left out (kept %s)", roles.Head.Name, r4PreparedShape(kept))
			}
		}
	}
	r4PreparedCompare(t, "last-error/split-unicode", nil, nil, bObs, hObs, r4ComparisonConfig{}, r4ComparisonConfig{})
}

func r4PreparedLastErrorRetainedInvalid(t *testing.T, h *identifierRefusalsHarness) {
	roles := r4PreparedRolesOf(h)
	gh := r4PreparedNewReconcileGitHub(t)
	graphQL := func(message string) []byte { return r4PreparedGraphQLErrorBody(message) }
	raw := func(message string) []byte { return []byte(message) }
	for _, sub := range []struct {
		name        string
		overrideKey string
		status      int
		body        func(string) []byte
		payload     string
		marker      string
	}{
		{"uncut-nul", "graphql", http.StatusOK, graphQL, "R4P10NUL:A\x00B\rC", "R4P10NUL:"},
		{"uncut-invalid-utf8", "install", http.StatusUnprocessableEntity, raw, "R4P10INVUTF8:A\xffB\rC", "R4P10INVUTF8:"},
	} {
		t.Run(sub.name, func(t *testing.T) {
			runRole := func(role r4PreparedRole) (stored string, rejected bool, want string) {
				gh.clearOverrides()
				stack := r4PreparedStartDeliveryStack(t, h, role, gh, "ret-"+sub.name, "1s")
				defer stack.stop(t)
				r4PreparedAwaitDeliverySuccess(t, stack, gh)
				// The same failure with a probe in place of the payload gives every byte around it.
				const probe = "R4P10RETPROBE"
				gh.setOverride(sub.overrideKey, &r4PreparedReconcileOverride{Status: sub.status, Body: sub.body(probe)})
				calibrated := r4PreparedAwaitLastErrorContaining(t, stack, probe)
				want = strings.Replace(calibrated, probe, r4PreparedLineFeeds(text.StorableReplacement(sub.payload)), 1)
				watch := r4PreparedWatchFreshnessOnly(t, stack)
				prevRejects := r4PreparedLogCount(stack, "record reconcile error")
				gh.setOverride(sub.overrideKey, &r4PreparedReconcileOverride{Status: sub.status, Body: sub.body(sub.payload)})
				stored, rejected = r4PreparedAwaitLastErrorOrReject(t, stack, sub.marker, prevRejects)
				watch.require(t, role.Name+" retained-invalid/"+sub.name)
				r4PreparedEvidence(t, []string{"D19"}, fmt.Sprintf("role=%s sub=%s rejected=%t", role.Name, sub.name, rejected), r4PreparedShape(stored))
				return stored, rejected, want
			}
			if roles.Base != nil {
				if stored, rejected, _ := runRole(*roles.Base); !rejected {
					t.Errorf("B %s: expected Postgres to reject the invalid byte, but stored %s", sub.name, r4PreparedShape(stored))
				}
			}
			stored, rejected, want := runRole(roles.Head)
			if rejected {
				t.Errorf("H %s: rejected write instead of repairing the invalid bytes", sub.name)
				return
			}
			if r4PreparedUnclock(stored) != r4PreparedUnclock(want) {
				t.Errorf("H %s: stored value is not the failure's text with the payload made storable and its lone CR written as LF (stored %s; want %s)",
					sub.name, r4PreparedShape(stored), r4PreparedShape(want))
			}
		})
	}
}

func r4PreparedLastErrorOmittedInvalid(t *testing.T, h *identifierRefusalsHarness) {
	roles := r4PreparedRolesOf(h)
	gh := r4PreparedNewReconcileGitHub(t)
	runRole := func(role r4PreparedRole) (*r4Observation, string, int) {
		obs := r4PreparedNewObservation(role.Name)
		gh.clearOverrides()
		stack := r4PreparedStartDeliveryStack(t, h, role, gh, "omit-invalid", "1s")
		defer stack.stop(t)
		r4PreparedAwaitDeliverySuccess(t, stack, gh)
		prefixLen, tailLen := r4PreparedCalibrateGraphQL(t, stack, gh)
		const tag = "R4P10OMIT:"
		// Bytes [0, 4000) stay storable ASCII with a lone CR inside; a NUL sits only past byte 4,000.
		bodyHead := tag + "LCR\rX"
		padLen := r4PreparedLastErrorLimit - prefixLen - len(bodyHead)
		msg := bodyHead + strings.Repeat("z", padLen) + "\x00TAIL"
		fullLen := prefixLen + len(msg) + tailLen
		watch := r4PreparedWatchFreshnessOnly(t, stack)
		gh.setOverride("graphql", &r4PreparedReconcileOverride{Status: http.StatusOK, Body: r4PreparedGraphQLErrorBody(msg)})
		stored := r4PreparedAwaitLastErrorContaining(t, stack, tag)
		watch.require(t, role.Name+" omitted-invalid")
		r4PreparedObserveRow(obs, "delivery_settings", "singleton=true", map[string]any{"last_error": r4PreparedUnclock(stored)})
		r4PreparedEvidence(t, []string{"D19"}, fmt.Sprintf("role=%s full_len=%d", role.Name, fullLen), r4PreparedShape(stored))
		return obs, stored, fullLen
	}

	var bObs *r4Observation
	if roles.Base != nil {
		var bStored string
		var bLen int
		bObs, bStored, bLen = runRole(*roles.Base)
		if !strings.HasSuffix(bStored, fmt.Sprintf(" ... (truncated from %d bytes)", bLen)) {
			t.Fatalf("B omitted-invalid: the fixture did not reach the legacy cut (%s)", r4PreparedShape(bStored))
		}
	}
	hObs, hStored, hLen := runRole(roles.Head)
	if wantMarker := fmt.Sprintf(" ... (truncated from %d bytes)", hLen); !strings.HasSuffix(hStored, wantMarker) {
		t.Errorf("H omitted-invalid: a storable legacy cut keeps the raw pre-cut length marker %q (%s)", wantMarker, r4PreparedShape(hStored))
	}
	if r4PreparedHoldsLoneCR(hStored) || !strings.Contains(hStored, "LCR\nX") {
		t.Errorf("H omitted-invalid: the kept prefix's lone CR is not written as LF (%s)", r4PreparedShape(hStored))
	}
	r4PreparedCompare(t, "last-error/omitted-invalid", nil, nil, bObs, hObs, r4ComparisonConfig{}, r4ComparisonConfig{
		Permitted: []r4PermittedTransform{r4PreparedLineFeedsAt("P10-last-error", r4TableLocation("delivery_settings", "singleton=true", "last_error"))},
	})
}

func r4PreparedLastErrorRepairExpands(t *testing.T, h *identifierRefusalsHarness) {
	roles := r4PreparedRolesOf(h)
	gh := r4PreparedNewReconcileGitHub(t)
	runRole := func(role r4PreparedRole) (string, bool, int) {
		gh.clearOverrides()
		stack := r4PreparedStartDeliveryStack(t, h, role, gh, "expand", "1s")
		defer stack.stop(t)
		r4PreparedAwaitDeliverySuccess(t, stack, gh)
		prefixLen, tailLen := r4PreparedCalibrateGraphQL(t, stack, gh)
		const tag = "R4P10EXP:"
		// The raw text stays at 3,990 bytes, under the cut, with ten NUL bytes that each repair to
		// a three-byte U+FFFD: 4,010 bytes repaired, so only the repaired text needs the cut.
		nuls := 10
		padLen := 3990 - prefixLen - tailLen - len(tag) - nuls
		msg := tag + strings.Repeat("e", padLen) + strings.Repeat("\x00", nuls)
		repairedLen := prefixLen + len(text.StorableReplacement(msg)) + tailLen
		watch := r4PreparedWatchFreshnessOnly(t, stack)
		prevRejects := r4PreparedLogCount(stack, "record reconcile error")
		gh.setOverride("graphql", &r4PreparedReconcileOverride{Status: http.StatusOK, Body: r4PreparedGraphQLErrorBody(msg)})
		stored, rejected := r4PreparedAwaitLastErrorOrReject(t, stack, tag, prevRejects)
		watch.require(t, role.Name+" repair-expands")
		r4PreparedEvidence(t, []string{"D19"}, fmt.Sprintf("role=%s rejected=%t repaired_len=%d", role.Name, rejected, repairedLen), r4PreparedShape(stored))
		return stored, rejected, repairedLen
	}

	if roles.Base != nil {
		if stored, rejected, _ := runRole(*roles.Base); !rejected {
			t.Errorf("B repair-expands: expected Postgres to reject NULs, but stored %s", r4PreparedShape(stored))
		}
	}
	stored, rejected, repairedLen := runRole(roles.Head)
	if rejected {
		t.Errorf("H repair-expands: rejected write instead of cutting repaired expanded source")
		return
	}
	wantMarker := fmt.Sprintf(" ... (truncated from %d bytes)", repairedLen)
	if !strings.HasSuffix(stored, wantMarker) {
		t.Errorf("H repair-expands: expected marker naming repaired pre-cut length %q (%s)", wantMarker, r4PreparedShape(stored))
	}
	kept := strings.TrimSuffix(stored, wantMarker)
	if len(kept) > r4PreparedLastErrorLimit || !utf8.ValidString(kept) || strings.IndexByte(kept, 0) >= 0 {
		t.Errorf("H repair-expands: kept prefix exceeds %d or is invalid (%s)", r4PreparedLastErrorLimit, r4PreparedShape(kept))
	}
}

func r4PreparedLastErrorRepairShrinks(t *testing.T, h *identifierRefusalsHarness) {
	roles := r4PreparedRolesOf(h)
	gh := r4PreparedNewReconcileGitHub(t)
	runRole := func(role r4PreparedRole) (string, bool) {
		gh.clearOverrides()
		stack := r4PreparedStartDeliveryStack(t, h, role, gh, "shrink", "1s")
		defer stack.stop(t)
		r4PreparedAwaitDeliverySuccess(t, stack, gh)

		const probeA, probeB = "R4P10SHRKCALA", "R4P10SHRKCALB"
		gh.setOverride("graphql", &r4PreparedReconcileOverride{Status: http.StatusOK, Body: r4PreparedGraphQLErrorBody(probeA)})
		gh.setOverride("deploy_runs", &r4PreparedReconcileOverride{Status: http.StatusUnprocessableEntity, Body: []byte(probeB)})
		cal := r4PreparedAwaitLastErrorContaining(t, stack, probeB)
		overhead := len(cal) - len(probeA) - len(probeB)

		const tagA, tagB = "R4P10SHRK:", ":R4P10SHRKEND"
		invalidRun := strings.Repeat("\xff", 400)
		deployBody := invalidRun + tagB
		// Choose fillerA so total raw length is 4,100 (> 4,000), while repaired length collapses
		// the 400-byte invalid run to one 3-byte U+FFFD (4,100 - 397 = 3,703 <= 4,000).
		fillerLen := 4100 - overhead - len(tagA) - len(deployBody)
		if fillerLen < 0 {
			t.Fatalf("%s overhead=%d leaves no room for shrink filler", role.Name, overhead)
		}
		watch := r4PreparedWatchFreshnessOnly(t, stack)
		prevRejects := r4PreparedLogCount(stack, "record reconcile error")
		gh.setOverride("graphql", &r4PreparedReconcileOverride{Status: http.StatusOK, Body: r4PreparedGraphQLErrorBody(tagA + strings.Repeat("s", fillerLen))})
		gh.setOverride("deploy_runs", &r4PreparedReconcileOverride{Status: http.StatusUnprocessableEntity, Body: []byte(deployBody)})
		stored, rejected := r4PreparedAwaitLastErrorOrReject(t, stack, tagA, prevRejects)
		watch.require(t, role.Name+" repair-shrinks")
		r4PreparedEvidence(t, []string{"D19"}, fmt.Sprintf("role=%s rejected=%t", role.Name, rejected), r4PreparedShape(stored))
		return stored, rejected
	}

	if roles.Base != nil {
		if stored, rejected := runRole(*roles.Base); !rejected {
			t.Errorf("B repair-shrinks: expected Postgres to reject invalid UTF-8 bytes, but stored %s", r4PreparedShape(stored))
		}
	}
	stored, rejected := runRole(roles.Head)
	if rejected {
		t.Errorf("H repair-shrinks: rejected write instead of storing shrunk repaired message")
		return
	}
	if strings.Contains(stored, "truncated from") {
		t.Errorf("H repair-shrinks: repaired text fits within %d bytes and must carry no truncation marker (%s)", r4PreparedLastErrorLimit, r4PreparedShape(stored))
	}
	if !utf8.ValidString(stored) || !strings.Contains(stored, "\uFFFD:R4P10SHRKEND") {
		t.Errorf("H repair-shrinks: expected collapsed U+FFFD run and intact suffix (%s)", r4PreparedShape(stored))
	}
}

func r4PreparedLastErrorValidLegacyCut(t *testing.T, h *identifierRefusalsHarness) {
	roles := r4PreparedRolesOf(h)
	gh := r4PreparedNewReconcileGitHub(t)
	runRole := func(role r4PreparedRole) (*r4Observation, string, int) {
		obs := r4PreparedNewObservation(role.Name)
		gh.clearOverrides()
		stack := r4PreparedStartDeliveryStack(t, h, role, gh, "legacy-cut", "1s")
		defer stack.stop(t)
		r4PreparedAwaitDeliverySuccess(t, stack, gh)
		prefixLen, tailLen := r4PreparedCalibrateGraphQL(t, stack, gh)
		// The CRLF at bytes [3,999, 4,000] crosses the cut, so its retained CR becomes lone; the
		// interior CRLF stays a pair, so an H that wrote every CR as LF fails the comparison.
		head := "R4P10LCUT:" + "KEEP\r\nCRLF"
		padLen := r4PreparedLastErrorLimit - 1 - prefixLen - len(head)
		msg := head + strings.Repeat("v", padLen) + "\r\n" + strings.Repeat("w", 40)
		fullLen := prefixLen + len(msg) + tailLen
		watch := r4PreparedWatchFreshnessOnly(t, stack)
		gh.setOverride("graphql", &r4PreparedReconcileOverride{Status: http.StatusOK, Body: r4PreparedGraphQLErrorBody(msg)})
		stored := r4PreparedAwaitLastErrorContaining(t, stack, "R4P10LCUT:")
		watch.require(t, role.Name+" valid-legacy-cut")
		r4PreparedObserveRow(obs, "delivery_settings", "singleton=true", map[string]any{"last_error": r4PreparedUnclock(stored)})
		r4PreparedEvidence(t, []string{"D19"}, fmt.Sprintf("role=%s full_len=%d", role.Name, fullLen), r4PreparedShape(stored))
		return obs, stored, fullLen
	}

	var bObs *r4Observation
	if roles.Base != nil {
		var bStored string
		var bLen int
		bObs, bStored, bLen = runRole(*roles.Base)
		wantMarker := fmt.Sprintf(" ... (truncated from %d bytes)", bLen)
		if !strings.HasSuffix(bStored, wantMarker) || !strings.HasSuffix(strings.TrimSuffix(bStored, wantMarker), "\r") {
			t.Fatalf("B valid-legacy-cut: fixture did not place CR at byte 3,999 (%s)", r4PreparedShape(bStored))
		}
	}
	hObs, hStored, hLen := runRole(roles.Head)
	wantMarker := fmt.Sprintf(" ... (truncated from %d bytes)", hLen)
	if !strings.HasSuffix(hStored, wantMarker) {
		t.Errorf("H valid-legacy-cut: expected legacy marker %q (%s)", wantMarker, r4PreparedShape(hStored))
	}
	kept := strings.TrimSuffix(hStored, wantMarker)
	if len(kept) != r4PreparedLastErrorLimit || !strings.HasSuffix(kept, "\n") || r4PreparedHoldsLoneCR(hStored) || !strings.Contains(kept, "KEEP\r\nCRLF") {
		t.Errorf("H valid-legacy-cut: expected 4,000-byte kept prefix ending in LF, its CRLF kept and no lone CR (%s)", r4PreparedShape(hStored))
	}
	r4PreparedCompare(t, "last-error/valid-legacy-cut", nil, nil, bObs, hObs, r4ComparisonConfig{}, r4ComparisonConfig{
		Permitted: []r4PermittedTransform{r4PreparedLineFeedsAt("P10-last-error", r4TableLocation("delivery_settings", "singleton=true", "last_error"))},
	})
}

func r4PreparedLastErrorSQLFailure(t *testing.T, h *identifierRefusalsHarness) {
	roles := r4PreparedRolesOf(h)
	gh := r4PreparedNewReconcileGitHub(t)
	runRole := func(role r4PreparedRole) *r4Observation {
		obs := r4PreparedNewObservation(role.Name)
		gh.clearOverrides()
		stack := r4PreparedStartDeliveryStack(t, h, role, gh, "sql-fail", "1s")
		defer stack.stop(t)
		r4PreparedAwaitDeliverySuccess(t, stack, gh)

		const priorMarker = "R4P10PRIOR"
		gh.setOverride("graphql", &r4PreparedReconcileOverride{Status: http.StatusOK, Body: r4PreparedGraphQLErrorBody(priorMarker)})
		prior := r4PreparedAwaitLastErrorContaining(t, stack, priorMarker)

		if _, err := stack.Pool.Exec(context.Background(), `
			create or replace function r4p10_refuse_marker() returns trigger language plpgsql as $$
			begin
				if new.last_error is not null and position('R4P10SQLFAIL' in new.last_error) > 0 then
					raise exception 'r4p10 injected sql failure';
				end if;
				return new;
			end $$;
			drop trigger if exists r4p10_refuse_marker_tr on delivery_settings;
			create trigger r4p10_refuse_marker_tr before update on delivery_settings
				for each row execute function r4p10_refuse_marker();
		`); err != nil {
			t.Fatalf("%s install SQL failure trigger: %v", role.Name, err)
		}

		watch := r4PreparedWatchFreshnessOnly(t, stack)
		prevRejects := r4PreparedLogCount(stack, "record reconcile error")
		gh.setOverride("graphql", &r4PreparedReconcileOverride{Status: http.StatusOK, Body: r4PreparedGraphQLErrorBody("R4P10SQLFAIL:A\rB")})
		_, rejected := r4PreparedAwaitLastErrorOrReject(t, stack, "R4P10SQLFAIL", prevRejects)
		if !rejected {
			t.Errorf("%s sql-failure: ordinary SQL failure was not logged by RecordReconcileError caller", role.Name)
		}
		watch.require(t, role.Name+" sql-failure")
		_, afterErr := r4PreparedReadDeliveryFreshness(t, stack)
		if afterErr == nil || *afterErr != prior {
			t.Errorf("%s sql-failure: prior last_error changed despite SQL failure", role.Name)
		}
		r4PreparedObserveRow(obs, "delivery_settings", "singleton=true", map[string]any{"last_error": r4PreparedTextValue(afterErr)})
		rejections := stack.Process.logLines("dispatch delivery: record reconcile error")
		if len(rejections) > 0 {
			r4PreparedObserveLog(obs, "record-reconcile-error", rejections[len(rejections)-1:])
		}
		r4PreparedEvidence(t, []string{"D19"}, fmt.Sprintf("role=%s sql_failure_logged=%t", role.Name, rejected), strconv.Itoa(len(rejections)))
		return obs
	}

	var bObs *r4Observation
	if roles.Base != nil {
		bObs = runRole(*roles.Base)
	}
	hObs := runRole(roles.Head)
	r4PreparedCompare(t, "last-error/sql-failure", nil, nil, bObs, hObs, r4ComparisonConfig{}, r4ComparisonConfig{})
}

// r4PreparedNextVerdictFrame reads the live socket's freshness frames up to the first whose
// last_error holds tag. The hub sends a freshness frame only when its verdict changed
// (delivery_live_hub_freshness.go judgeLocked), so a frame equal to the one before it is a frame
// for an unchanged verdict.
func r4PreparedNextVerdictFrame(t *testing.T, conn *gws.Conn, tag string, previous *string) string {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(r4PreparedWait))
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("waited for a freshness frame holding %s: %v", tag, err)
		}
		var frame struct {
			Type      string          `json:"type"`
			Freshness json.RawMessage `json:"freshness"`
		}
		if err := json.Unmarshal(raw, &frame); err != nil || frame.Type != "freshness" {
			continue
		}
		if string(raw) == *previous {
			t.Errorf("the hub sent a freshness frame for a verdict it had already sent")
		}
		*previous = string(raw)
		var verdict struct {
			LastError *string `json:"last_error"`
		}
		if err := json.Unmarshal(frame.Freshness, &verdict); err != nil {
			t.Fatalf("decode a freshness frame: %v", err)
		}
		if verdict.LastError != nil && strings.Contains(*verdict.LastError, tag) {
			return *verdict.LastError
		}
	}
}

func r4PreparedLastErrorHubVerdict(t *testing.T, h *identifierRefusalsHarness) {
	roles := r4PreparedRolesOf(h)
	gh := r4PreparedNewReconcileGitHub(t)
	steps := []struct{ name, tag string }{{"first", "R4P10VERDA:"}, {"second", "R4P10VERDB:"}}
	run := func(role r4PreparedRole) *r4Observation {
		obs := r4PreparedNewObservation(role.Name)
		gh.clearOverrides()
		stack := r4PreparedStartDeliveryStack(t, h, role, gh, "hub-verdict", "1s")
		defer stack.stop(t)
		r4PreparedAwaitDeliverySuccess(t, stack, gh)
		conn := r4PreparedOpenDeliveryLive(t, stack)
		var previous string
		for index, step := range steps {
			gh.setOverride("install", &r4PreparedReconcileOverride{Status: http.StatusUnprocessableEntity, Body: []byte(step.tag + "X\rY")})
			stored := r4PreparedAwaitLastErrorContaining(t, stack, step.tag)
			frame := r4PreparedNextVerdictFrame(t, conn, step.tag, &previous)
			if index == 0 {
				// Two more passes write the same last_error, each announced on delivery_freshness;
				// the next frame read must be the second step's.
				asked := gh.askedOf("install")
				r4PreparedPoll(t, role.Name+" two more failing passes", r4PreparedWait, func() (string, bool) {
					return fmt.Sprintf("install reads=%d want >= %d", gh.askedOf("install"), asked+2), gh.askedOf("install") >= asked+2
				})
			}
			r4PreparedObserveRow(obs, step.name+"|frame", "freshness", map[string]any{"last_error": frame})
			r4PreparedObserveRow(obs, step.name+"|delivery_settings", "singleton=true", map[string]any{"last_error": stored})
			r4PreparedEvidence(t, []string{"D19"}, fmt.Sprintf("role=%s step=%s", role.Name, step.name), "frame="+r4PreparedShape(frame))
		}
		return obs
	}

	var bObs *r4Observation
	if roles.Base != nil {
		bObs = run(*roles.Base)
	}
	hObs := run(roles.Head)
	if bObs == nil {
		for _, rows := range hObs.Tables {
			if value, _ := rows[0].Columns["last_error"].(string); r4PreparedHoldsLoneCR(value) {
				t.Errorf("hub-verdict: P holds a raw lone CR in a freshness copy")
			}
		}
	}
	var permitted []r4PermittedTransform
	for _, step := range steps {
		permitted = append(permitted,
			r4PreparedLineFeedsAt("P10-last-error", r4TableLocation(step.name+"|delivery_settings", "singleton=true", "last_error")),
			r4PreparedLineFeedsAt("P10-last-error-frame", r4TableLocation(step.name+"|frame", "freshness", "last_error")))
	}
	r4PreparedCompare(t, "last-error/hub-verdict", nil, nil, bObs, hObs, r4ComparisonConfig{}, r4ComparisonConfig{Permitted: permitted})
}
