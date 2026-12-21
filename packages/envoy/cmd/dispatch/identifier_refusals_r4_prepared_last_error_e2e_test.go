//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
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
		{"last-error/split-unicode", []string{"D19", "D38"}, r4PreparedLastErrorD19("split-unicode")},
		{"last-error/retained-invalid", []string{"D19"}, r4PreparedLastErrorD19("retained-invalid")},
		{"last-error/omitted-invalid", []string{"D19"}, r4PreparedLastErrorD19("omitted-invalid")},
		{"last-error/repair-expands", []string{"D19"}, r4PreparedLastErrorD19("repair-expands")},
		{"last-error/repair-shrinks", []string{"D19"}, r4PreparedLastErrorD19("repair-shrinks")},
		{"last-error/valid-legacy-cut", []string{"D19", "D38"}, r4PreparedLastErrorD19("valid-legacy-cut")},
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

const r4PreparedDeployRepo = "acme/deploy"

// r4PreparedDeliveryKeys are the stand-in endpoints a delivery reconcile pass reads, whose answers
// a case counts. The installation token's mints are left out: each process caches its token and
// mints again on its own restart timing, which no identifier change moves.
var r4PreparedDeliveryKeys = []string{"install", "graphql", "deploy_runs", "pr_runs"}

// r4PreparedReconcileOverride is an answer the delivery stand-in gives in place of an endpoint's
// ordinary one. Block holds the request until its sender gives it up, so a case can stop a process
// while one of its reads is in flight, or until the case releases it, when it answers Status and
// Body; a Status of 0 answers nothing.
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
	// unblocked closes when the case releases the requests held so far (release).
	unblocked chan struct{}
	unknowns  []string
	identifierStandInLaunches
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
		unblocked: make(chan struct{}),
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
	receipt := identifierReadHarnessClock()
	key := r4PreparedReconcileKey(r)
	body, _ := io.ReadAll(r.Body)
	g.receive(identifierPassStepKey(r, body), receipt)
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
	unblocked := g.unblocked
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
			return
		case <-g.released:
			return
		case <-unblocked:
		}
		if answer.Status == 0 {
			return
		}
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

// release lets every request held so far answer its override's Status and Body, and stops
// holding key's requests.
func (g *r4PreparedReconcileGitHub) release(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if held := g.overrides[key]; held != nil {
		answer := *held
		answer.Block = false
		g.overrides[key] = &answer
	}
	close(g.unblocked)
	g.unblocked = make(chan struct{})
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

// r4PreparedDeliveryLease is the lease a delivery reconcile pass runs under (delivery's
// deliveryReconcileLease).
const r4PreparedDeliveryLease = "delivery-reconcile"

// r4PreparedStartDeliveryStack starts a process whose delivery reconcile reads the stand-in every
// interval and once at start, on the loop's own schedule: the stack leaves the reconcile's lease
// free (r4PreparedStackOptions.Background).
func r4PreparedStartDeliveryStack(t *testing.T, h *identifierRefusalsHarness, role r4PreparedRole, gh *r4PreparedReconcileGitHub, label, interval string) *r4PreparedStack {
	t.Helper()
	return r4PreparedStartDeliveryStackDriving(t, h, role, gh, label, interval, []string{r4PreparedDeliveryLease})
}

// r4PreparedStartHeldDeliveryStack is r4PreparedStartDeliveryStack whose stack holds the delivery
// reconcile's lease (holdIdleDuties), since the loop ticks first at any moment within one interval
// of its process's start (duty.RunJittered). A case that counts one pass's reads gives an interval
// no case outlasts, and restarts the process for each pass (r4PreparedRestartReconcile), giving the
// lease to that pass alone.
func r4PreparedStartHeldDeliveryStack(t *testing.T, h *identifierRefusalsHarness, role r4PreparedRole, gh *r4PreparedReconcileGitHub, label, interval string) *r4PreparedStack {
	t.Helper()
	return r4PreparedStartDeliveryStackDriving(t, h, role, gh, label, interval, nil)
}

// r4PreparedStartDeliveryStackDriving is r4PreparedStartDeliveryStack whose case drives the idle
// duties background names (r4PreparedStackOptions.Background).
func r4PreparedStartDeliveryStackDriving(t *testing.T, h *identifierRefusalsHarness, role r4PreparedRole, gh *r4PreparedReconcileGitHub, label, interval string, background []string) *r4PreparedStack {
	t.Helper()
	gh.mark(identifierReadHarnessClock())
	stack := r4PreparedStart(t, h, role, r4PreparedStackOptions{
		GitHubURL: gh.server.URL,
		Env: map[string]string{
			"DISPATCH_TEST_HOOKS":                       "1",
			"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": interval,
			"DISPATCH_TEST_RECONCILE_AT_START":          "1",
			"DISPATCH_TEST_REDELIVERY_INTERVAL":         "1h",
			"DISPATCH_TEST_CI_RECONCILE_INTERVAL":       "1h",
		},
		Label:      label,
		Background: background,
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
// again, and answers that pass's record once the stack holds the reconcile's lease again after it
// (takeLeaseBack). That pass records its lease period served, and a restarted process's at-start
// pass skips a served period without reading GitHub, so the served period is forgotten first.
func r4PreparedRestartReconcile(t *testing.T, s *r4PreparedStack, gh *r4PreparedReconcileGitHub) *identifierPassRecord {
	t.Helper()
	r4PreparedForgetReconcile(t, s)
	pass := r4PreparedLaunchReconcile(t, s, gh, r4PreparedPassScopes)
	s.takeLeaseBack(t, r4PreparedDeliveryLease)
	return pass
}

// r4PreparedRestartReconcileWindowed is r4PreparedRestartReconcile with the pass's R4 window opened
// once the served period is forgotten, for the case to close once it has waited for the pass
// (r4PreparedEndReconcileWindow). The pass observes its runs backfills, whose windows and throughs
// its window's calls and rows print (identifierEffectContext.bindPassCall, bindPassRow), and is
// read once its process exits (r4PreparedForgetReconcile, or the stack's stop).
func r4PreparedRestartReconcileWindowed(t *testing.T, s *r4PreparedStack, gh *r4PreparedReconcileGitHub) (*identifierPassRecord, *identifierR4Window) {
	t.Helper()
	r4PreparedForgetReconcile(t, s)
	window := beginR4Window(t, s.Pool, s.Role+" delivery reconcile pass")
	return r4PreparedLaunchReconcile(t, s, gh, r4PreparedBackfillPassScopes), window
}

// r4PreparedEndReconcileWindow closes window, the R4 window of the pass
// r4PreparedRestartReconcileWindowed launched, once the stack holds the reconcile's lease again
// after that pass (takeLeaseBack), a pass the process's shutdown cut short included, and logs the
// process that ran the pass, named pass, and its window (r4PreparedLogCausePass). It answers the
// window's delta.
func r4PreparedEndReconcileWindow(t *testing.T, s *r4PreparedStack, window *identifierR4Window, pass string) *identifierRequestEffectDelta {
	t.Helper()
	s.takeLeaseBack(t, r4PreparedDeliveryLease)
	delta := window.end(t)
	r4PreparedLogCausePass(t, s, githubreads.DeliveryReconcile, pass, "", delta.Window)
	return delta
}

// r4PreparedForgetReconcile stops s's process and forgets the delivery reconcile's served period.
// The stopped process's passes are read now, before the next process runs a pass on the database
// and moves the runs backfill rows they left (identifierPassScopes.Backfills).
func r4PreparedForgetReconcile(t *testing.T, s *r4PreparedStack) {
	t.Helper()
	select {
	case <-s.Process.Exited:
	default:
		s.Process.Terminate(t)
		s.Process.WaitExit(t, "restart "+s.Role)
	}
	for _, record := range s.passes {
		if record.process == s.Process {
			record.settle()
		}
	}
	s.forgetServedPeriod(t, r4PreparedDeliveryLease)
}

// r4PreparedLaunchReconcile starts s's process, whose at-start pass the answered record follows,
// its steps named as scopes names them, and gives that pass the reconcile's lease, which s holds
// (r4PreparedStartHeldDeliveryStack), its stopped process having exited (r4PreparedForgetReconcile).
func r4PreparedLaunchReconcile(t *testing.T, s *r4PreparedStack, gh *r4PreparedReconcileGitHub, scopes identifierPassScopes) *identifierPassRecord {
	t.Helper()
	pass := identifierReconcilePassStart(t, s.identifierRoleStack, scopes, gh)
	s.giveLeaseBack(t, r4PreparedDeliveryLease)
	s.launch(t)
	pass.launched(s.identifierRoleStack)
	return pass
}

// r4PreparedPassScopes names a prepared stack's pass steps: the stand-in's installation covers
// the deploy repository alone, and every prepared workflow path is clean, so each program names it
// as it is.
var r4PreparedPassScopes = identifierPassScopes{SearchRepo: r4PreparedDeployRepo, Shown: func(path string) string { return path }}

// r4PreparedBackfillPassScopes is r4PreparedPassScopes with the runs backfills observed
// (identifierPassScopes.Backfills).
var r4PreparedBackfillPassScopes = identifierPassScopes{SearchRepo: r4PreparedDeployRepo, Shown: r4PreparedPassScopes.Shown, Backfills: true}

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
	return *value
}

func r4PreparedObserveDelivery(t *testing.T, obs *r4Observation, prefix string, s *r4PreparedStack) {
	t.Helper()
	reconciledAt, lastError := r4PreparedReadDeliveryFreshness(t, s)
	r4PreparedObserveRow(obs, prefix+"delivery_settings", "singleton=true", map[string]any{
		"last_error": r4PreparedTextValue(lastError), "last_reconcile_at": r4PreparedTimeValue(reconciledAt),
	})
	if at, succeeded, cause, found := r4PreparedReadDeliveryCause(t, s); found {
		r4PreparedObserveRow(obs, prefix+"github_read_attempts", "read=delivery_reconcile", map[string]any{
			"at": r4PreparedTimeValue(at), "succeeded": succeeded, "cause": cause,
		})
	}
	r4PreparedObserveSources(t, obs, s)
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
		target := r4PreparedDeliveryReadPath(t, path)
		bracket := s.beginClockBracket(t, http.MethodGet, target)
		ans := s.call(t, credPersonalPerson, http.MethodGet, target, "", nil)
		clocks := bracket.end(t)
		if ans.status != http.StatusOK {
			t.Fatalf("%s GET %s status=%d", s.Role, path, ans.status)
		}
		identifierRequireWitnessed(t, s.Role+" GET "+path, ans.body, clocks)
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
		stack := r4PreparedStartHeldDeliveryStack(t, h, role, gh, label, "1h")
		defer stack.stop(t)
		prior := r4PreparedRestartReconcile(t, stack, gh)
		r4PreparedAwaitDeliverySuccess(t, stack, gh)
		passes := map[string]r4PreparedContributorPass{}
		for index, v := range variants {
			marker := fmt.Sprintf("R4P10M%d%s", index, strings.ToUpper(label[:min(4, len(label))]))
			body := makeBody(marker + ":" + v.token)
			gh.setOverride(overrideKey, &r4PreparedReconcileOverride{Status: status, Body: body})
			gh.resetCounts()
			pass, window := r4PreparedRestartReconcileWindowed(t, stack, gh)
			lastError, cause := r4PreparedAwaitFailedPass(t, stack, marker)
			prefix := v.name + "|"
			r4ObserveWindow(obs, prefix+"pass", r4PreparedEndReconcileWindow(t, stack, window, prefix+"pass"))
			identifierObservePass(t, obs, prefix, pass)
			identifierObservePassWindow(t, obs, "window:"+prefix+"pass", pass, map[string]*identifierPassRecord{"": prior})
			prior = pass
			r4PreparedObserveDelivery(t, obs, prefix, stack)
			gh.observeServed(obs, prefix)
			if r4PreparedObserveLog(obs, prefix+"error-log", stack.Process.logLines("level=ERROR", "dispatch delivery: ", marker)) == 0 {
				t.Errorf("%s %s/%s: the loop logged no error line holding the variant's marker", role.Name, label, v.name)
			}
			r4PreparedAssertFreshnessCopies(t, stack, lastError)
			r4PreparedObserveFreshnessAnswers(t, obs, v.name+"|copy|", stack)
			r4PreparedObserveSources(t, obs, stack)
			passes[v.name] = r4PreparedContributorPass{lastError: lastError, cause: cause, target: gh.targetOf(overrideKey), body: body}
			r4PreparedEvidence(t, []string{"D17", "D38"}, fmt.Sprintf("role=%s case=%s variant=%s", role.Name, label, v.name),
				"last_error="+r4PreparedShape(lastError), "cause="+r4PreparedShape(cause))
		}
		return obs, passes
	}

	variants := r4PreparedContributorVariants
	var wObs, bObs *r4Observation
	var wPasses, bPasses map[string]r4PreparedContributorPass
	if roles.Warning != nil {
		wObs, wPasses = collect(*roles.Warning, variants)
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

	// The head is compared with B, or in production mode, which runs no B, with W.
	left, leftPasses := bObs, bPasses
	if left == nil {
		left, leftPasses = wObs, wPasses
	}
	var permitted []r4PermittedTransform
	seen := map[string]bool{}
	for _, variant := range variants {
		if !variant.prepared {
			continue
		}
		pass := leftPasses[variant.name]
		for _, value := range []string{pass.lastError, pass.cause} {
			for _, permission := range r4PreparedPermitCopies("P09-P10-diagnostic-copy", left, value) {
				path := permission.Location.canonicalPath()
				if !seen[path] {
					seen[path] = true
					permitted = append(permitted, permission)
				}
			}
		}
	}
	bToH := r4ComparisonConfig{Permitted: permitted}
	var wToB r4ComparisonConfig
	var wBase *r4Observation
	if wObs != nil && bObs != nil {
		wBase = bObs
	}
	r4PreparedCompareWitnessedFor(t, h, "last-error/"+label, wObs, wBase, bObs, hObs, wToB, bToH)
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
// last_error on this stack, from the pass a restart runs: the bytes before it and after it. The
// window bounds in that text are RFC 3339 seconds, so both lengths hold across passes and a
// cut-boundary case places its byte at 4,000 from them. It answers that pass's record too, whose
// last_error the next pass's window finds.
func r4PreparedCalibrateGraphQL(t *testing.T, s *r4PreparedStack, gh *r4PreparedReconcileGitHub) (prefixLen, tailLen int, pass *identifierPassRecord) {
	t.Helper()
	const probe = "R4P10CALIBPROBE"
	gh.setOverride("graphql", &r4PreparedReconcileOverride{
		Status: http.StatusOK,
		Body:   r4PreparedGraphQLErrorBody(probe),
	})
	pass = r4PreparedRestartReconcile(t, s, gh)
	lastErr := r4PreparedAwaitLastErrorContaining(t, s, probe)
	idx := strings.Index(lastErr, probe)
	if idx < 0 || strings.Count(lastErr, probe) != 1 {
		t.Fatalf("%s calibration probe appears %d times in last_error", s.Role, strings.Count(lastErr, probe))
	}
	return idx, len(lastErr) - idx - len(probe), pass
}

// r4PreparedLegacyLastError is the reconcile failure text B writes for raw (delivery/reconcile.go,
// fail): raw itself, or its first 4,000 bytes and the marker naming raw's length.
func r4PreparedLegacyLastError(raw string) string {
	if len(raw) <= r4PreparedLastErrorLimit {
		return raw
	}
	return raw[:r4PreparedLastErrorLimit] + fmt.Sprintf(" ... (truncated from %d bytes)", len(raw))
}

// r4PreparedPreparedLastError is P10's value for raw, the last_error H stores, computed here apart
// from H's own code so that a fault in H's preparation differs from it: the legacy text where
// Postgres stores it; otherwise raw repaired by text.StorableReplacement and, when longer than the
// budget, cut there to whole characters with the marker naming the repaired length
// (r4PreparedStoredBounds); and then each lone CR written as LF.
func r4PreparedPreparedLastError(raw string) string {
	repaired, kept := r4PreparedStoredBounds(raw)
	value := raw
	if repaired {
		value = text.StorableReplacement(raw)
	}
	if kept < len(value) {
		value = value[:kept] + fmt.Sprintf(" ... (truncated from %d bytes)", len(value))
	}
	return r4PreparedLineFeeds(value)
}

// r4PreparedStoredDiagnostic is what one failed reconcile pass's window is held to where H stored
// a diagnostic B's database refused: whether each side logged its write of last_error refused
// (r4PreparedCauseRejectedWrite), the pass's raw failure text (r4PreparedReconcileFailures), H's
// stored last_error after the pass, and the value stored before it, nil where none was.
type r4PreparedStoredDiagnostic struct {
	LeftRejected, RightRejected bool
	Raw, Stored                 string
	Previous                    any
}

// r4PreparedNewlyStoredDiagnostic answers nil where H's delivery_settings row in one pass's window
// (right) is P10's newly storable write, which the spec permits where B's invalid write failed
// ("Narrow last_error store-safety correction") and has compared explicitly rather than as a write
// B made: the left side logged its write refused and H did not, the left side's window (left)
// holds no delivery_settings row, and H's holds its singleton alone, which moved last_error alone,
// from the value stored before the pass to H's stored last_error, the P10 preparation of the
// pass's raw text (r4PreparedPreparedLastError). Anything else answers why, and the row stays in
// the comparison.
func r4PreparedNewlyStoredDiagnostic(left, right *identifierRequestEffectDelta, d r4PreparedStoredDiagnostic) error {
	switch {
	case !d.LeftRejected:
		return fmt.Errorf("the left side logged no refused write of last_error")
	case d.RightRejected:
		return fmt.Errorf("H logged its own write of last_error refused")
	case left == nil || right == nil:
		return fmt.Errorf("a side's window holds no request effects")
	case len(left.Tables["delivery_settings"]) > 0:
		return fmt.Errorf("the left side's window holds a delivery_settings row")
	}
	rows := right.Tables["delivery_settings"]
	if len(rows) != 1 || rows[0].Key != "singleton=true" {
		return fmt.Errorf("H's window holds %d delivery_settings rows, not its singleton alone", len(rows))
	}
	before, _ := rows[0].Columns["before"].(map[string]any)
	after, _ := rows[0].Columns["after"].(map[string]any)
	if before == nil || after == nil {
		return fmt.Errorf("H's delivery_settings row is no update")
	}
	for _, column := range sortedMapKeys(before, after) {
		if column != "last_error" && !jsonEqualExact(before[column], after[column]) {
			return fmt.Errorf("H's delivery_settings row moved %s", column)
		}
	}
	switch {
	case !jsonEqualExact(after["last_error"], d.Stored):
		return fmt.Errorf("H's last_error after the window is not H's stored last_error")
	case d.Stored != r4PreparedPreparedLastError(d.Raw):
		return fmt.Errorf("H's stored last_error is not P10's preparation of the pass's text")
	case !jsonEqualExact(before["last_error"], d.Previous):
		return fmt.Errorf("H's last_error before the window is not the value stored before the pass")
	}
	return nil
}

// r4PreparedWithoutNewlyStoredDiagnostics is h with H's delivery_settings row taken out of each
// window, by its answer name in passes, where the left side's window holds none and the row is
// P10's newly storable write (r4PreparedNewlyStoredDiagnostic), each taken row logged as evidence.
// Every other one-sided row stays, and fails the comparison.
func r4PreparedWithoutNewlyStoredDiagnostics(t *testing.T, left, h *r4Observation, passes map[string]r4PreparedStoredDiagnostic) *r4Observation {
	t.Helper()
	view := *h
	view.Answers = maps.Clone(h.Answers)
	for _, name := range slices.Sorted(maps.Keys(passes)) {
		answer := h.Answers[name]
		lEffects := left.Answers[name].RequestEffects
		if answer.RequestEffects == nil || len(answer.RequestEffects.Tables["delivery_settings"]) == 0 ||
			lEffects != nil && len(lEffects.Tables["delivery_settings"]) > 0 {
			continue
		}
		if err := r4PreparedNewlyStoredDiagnostic(lEffects, answer.RequestEffects, passes[name]); err != nil {
			t.Logf("%s %s: H's delivery_settings row stays in the comparison: %v", h.Role, name, err)
			continue
		}
		effects := *answer.RequestEffects
		effects.Tables = maps.Clone(effects.Tables)
		delete(effects.Tables, "delivery_settings")
		answer.RequestEffects = &effects
		view.Answers[name] = answer
		r4PreparedEvidence(t, []string{"D19", "D38"}, name,
			"H's write of last_error, which "+left.Role+"'s database refused, is P10's newly storable write and leaves the window's comparison")
	}
	return &view
}

// r4PreparedLastErrorSent is what one side's pass of a D19 sub sent, payload i where its
// calibration pass sent probe i, and the cause and the step errors, in order, that calibration
// pass recorded.
type r4PreparedLastErrorSent struct {
	probes, payloads  []string
	calibrationCause  string
	calibrationErrors []string
}

// cutMarker is the end githubreads.Cause gives the cause of the side's pass, " … (cut from <n>
// bytes)" with n the storable length of the calibration cause holding the payloads in the probes'
// places, or "" where Cause keeps that text whole. The cause prints its window bounds in RFC 3339
// seconds, so they keep their lengths from the calibration pass to the pass.
func (s r4PreparedLastErrorSent) cutMarker() string {
	raw := s.calibrationCause
	for index, probe := range s.probes {
		raw = strings.Replace(raw, probe, s.payloads[index], 1)
	}
	n := len(text.StorableReplacement(raw))
	if n <= githubreads.CauseLimit {
		return ""
	}
	return " … (cut from " + strconv.Itoa(n) + " bytes)"
}

// r4PreparedAnsweredWithOwnInputs is w, for its comparison with o, with each value that carries a
// payload the two sides sized from their own calibrations to different lengths
// (r4PreparedLastErrorSub.payloads) answered with o's, once each side's value is bound to its own
// payloads:
//   - a sub's cut cause must end with the marker its own payloads make
//     (r4PreparedLastErrorSent.cutMarker), and w's then ends with o's in the sub's rows, its pass
//     window's images and the next sub's calibration window's images, which hold the same cause;
//   - the error-log line that carries a payload must hold it once, in its probe's place
//     (r4PreparedPayloadLine), and w's then holds o's payload there.
//
// bound describes each answered value, and problems names each side whose value is not bound to
// its own payloads, where w's value stays.
func r4PreparedAnsweredWithOwnInputs(w, o *r4Observation, subs []string, wSent, oSent map[string]r4PreparedLastErrorSent) (view *r4Observation, bound, problems []string) {
	answered := *w
	answered.Tables = maps.Clone(w.Tables)
	answered.Answers = maps.Clone(w.Answers)
	answered.Logs = maps.Clone(w.Logs)
	for index, sub := range subs {
		prefix := sub + "|"
		next := ""
		if index+1 < len(subs) {
			next = subs[index+1]
		}
		b, p := r4PreparedAnswerCause(&answered, w, o, sub, next, wSent[prefix].cutMarker(), oSent[prefix].cutMarker())
		bound, problems = append(bound, b...), append(problems, p...)
		b, p = r4PreparedAnswerPayloads(&answered, w, o, sub, wSent[prefix], oSent[prefix])
		bound, problems = append(bound, b...), append(problems, p...)
	}
	return &answered, bound, problems
}

// r4PreparedAnswerCause answers w's cut cause of sub in answered with o's, where the two sides'
// own payloads cut it from different lengths and each side's cause ends with its own marker; next
// names the sub after it, whose calibration window's images before hold the cause.
func r4PreparedAnswerCause(answered, w, o *r4Observation, sub, next, wMarker, oMarker string) (bound, problems []string) {
	prefix := sub + "|"
	if wMarker == oMarker || wMarker == "" || oMarker == "" {
		return nil, nil
	}
	for _, side := range []struct {
		obs    *r4Observation
		marker string
	}{{w, wMarker}, {o, oMarker}} {
		if cause := r4PreparedObservedCause(side.obs, prefix); !strings.HasSuffix(cause, side.marker) {
			problems = append(problems, fmt.Sprintf("%s's %s cause ends %q, where the payloads %s sent make %q",
				side.obs.Role, sub, r4PreparedCutMarkerOf(cause), side.obs.Role, side.marker))
		}
	}
	if len(problems) > 0 {
		return nil, problems
	}
	for table, rows := range w.Tables {
		if strings.HasPrefix(table, prefix) {
			answered.Tables[table] = r4PreparedRowsWithSuffix(rows, wMarker, oMarker)
		}
	}
	windows := []string{"window:" + prefix + "pass"}
	if next != "" {
		windows = append(windows, "window:"+next+"|calibration pass")
	}
	for _, name := range windows {
		answer, ok := answered.Answers[name]
		if !ok || answer.RequestEffects == nil {
			continue
		}
		effects := *answer.RequestEffects
		effects.Tables = maps.Clone(effects.Tables)
		for table, rows := range effects.Tables {
			effects.Tables[table] = r4PreparedRowsWithSuffix(rows, wMarker, oMarker)
		}
		answer.RequestEffects = &effects
		answered.Answers[name] = answer
	}
	return []string{fmt.Sprintf("%s: %s's cause is cut from the length its own payloads make (%q), %s's from its own (%q), and %s's is answered with %s's",
		sub, w.Role, wMarker, o.Role, oMarker, w.Role, o.Role)}, nil
}

// r4PreparedAnswerPayloads answers, in answered, each payload of sub that w's pass sent and o's
// sent otherwise with o's, in the error-log line that carries it on both sides.
func r4PreparedAnswerPayloads(answered, w, o *r4Observation, sub string, wSent, oSent r4PreparedLastErrorSent) (bound, problems []string) {
	stream := sub + "|error-log"
	for index, wPayload := range wSent.payloads {
		if index >= len(oSent.payloads) || wPayload == oSent.payloads[index] {
			continue
		}
		oPayload := oSent.payloads[index]
		wLine, wErr := r4PreparedPayloadLine(w, stream, wSent, index)
		oLine, oErr := r4PreparedPayloadLine(o, stream, oSent, index)
		for _, side := range []struct {
			role string
			err  error
		}{{w.Role, wErr}, {o.Role, oErr}} {
			if side.err != nil {
				problems = append(problems, fmt.Sprintf("%s's %s %v", side.role, sub, side.err))
			}
		}
		if wErr != nil || oErr != nil {
			continue
		}
		if wLine != oLine {
			problems = append(problems, fmt.Sprintf("%s's %s payload %d is in error-log[%d], %s's in error-log[%d]", w.Role, sub, index, wLine, o.Role, oLine))
			continue
		}
		lines := slices.Clone(answered.Logs[stream])
		entry := lines[wLine]
		entry.Attrs = maps.Clone(entry.Attrs)
		message, _ := entry.Attrs["error"].(string)
		entry.Attrs["error"] = strings.Replace(message, wPayload, oPayload, 1)
		lines[wLine] = entry
		answered.Logs[stream] = lines
		bound = append(bound, fmt.Sprintf("%s: error-log[%d] holds once, in its probe's place, the payload each side sent (%d bytes on %s, %d on %s), and %s's is answered with %s's",
			sub, wLine, len(wPayload), w.Role, len(oPayload), o.Role, w.Role, o.Role))
	}
	return bound, problems
}

// r4PreparedPayloadLine is the index of the line of obs's stream that carries payload index of
// sent: the line whose calibration line holds the probe once. Its error must hold the payload
// once, where the calibration line holds the probe, with every other byte's length kept, as the
// window bounds' RFC 3339 seconds keep theirs.
func r4PreparedPayloadLine(obs *r4Observation, stream string, sent r4PreparedLastErrorSent, index int) (int, error) {
	probe, payload := sent.probes[index], sent.payloads[index]
	line := -1
	for number, calibrated := range sent.calibrationErrors {
		if strings.Count(calibrated, probe) != 1 {
			continue
		}
		if line >= 0 {
			return 0, fmt.Errorf("calibration error-log[%d] and [%d] both hold probe %d", line, number, index)
		}
		line = number
	}
	if line < 0 {
		return 0, fmt.Errorf("calibration holds probe %d in no error-log line once", index)
	}
	entries := obs.Logs[stream]
	if line >= len(entries) {
		return 0, fmt.Errorf("pass logged %d error-log lines, its calibration %d", len(entries), len(sent.calibrationErrors))
	}
	calibrated := sent.calibrationErrors[line]
	at := strings.Index(calibrated, probe)
	want := len(calibrated) - len(probe) + len(payload)
	message, _ := entries[line].Attrs["error"].(string)
	if len(message) != want || strings.Count(message, payload) != 1 || message[at:at+len(payload)] != payload {
		return 0, fmt.Errorf("error-log[%d] error is %d bytes, where the %d-byte payload it sent, once at byte %d, makes %d", line, len(message), len(payload), at, want)
	}
	return line, nil
}

// r4PreparedStepErrorLines are the ERROR lines process logged for its failed delivery steps.
func r4PreparedStepErrorLines(process *dispatchProcess) []string {
	var lines []string
	for _, line := range process.logLines("level=ERROR", "dispatch delivery: ") {
		if !strings.Contains(line, "record reconcile error") {
			lines = append(lines, line)
		}
	}
	return lines
}

// r4PreparedObservedCause is the cause obs's pass of the sub at prefix recorded.
func r4PreparedObservedCause(obs *r4Observation, prefix string) string {
	for _, row := range obs.Tables[prefix+"github_read_attempts"] {
		if cause, ok := row.Columns["cause"].(string); ok {
			return cause
		}
	}
	return ""
}

// r4PreparedCutMarkerOf is the cut marker cause ends with, "" for a cause with none.
func r4PreparedCutMarkerOf(cause string) string {
	if at := strings.LastIndex(cause, " … (cut from "); at >= 0 {
		return cause[at:]
	}
	return ""
}

// r4PreparedRowsWithSuffix is rows with each string, at any depth of a row's columns, that ends
// with from ending with to instead.
func r4PreparedRowsWithSuffix(rows []r4TableRow, from, to string) []r4TableRow {
	out := slices.Clone(rows)
	for index, row := range out {
		if columns, changed := r4PreparedWithSuffix(row.Columns, from, to); changed {
			out[index].Columns = columns.(map[string]any)
		}
	}
	return out
}

func r4PreparedWithSuffix(value any, from, to string) (any, bool) {
	switch value := value.(type) {
	case string:
		if strings.HasSuffix(value, from) {
			return strings.TrimSuffix(value, from) + to, true
		}
	case map[string]any:
		var out map[string]any
		for key, member := range value {
			if next, changed := r4PreparedWithSuffix(member, from, to); changed {
				if out == nil {
					out = maps.Clone(value)
				}
				out[key] = next
			}
		}
		if out != nil {
			return out, true
		}
	}
	return value, false
}

// TestR4PreparedLastErrorBindsEachSideToItsOwnInput holds the cut cause and the error-log line of
// a D19 sub, which carry a padding each side sized from its own calibration, to that side's own
// input before W's are answered with B's: the pair census 21 recorded passes, and each of these
// fails, named: a cause one byte off its own side's length on either side, a line whose payload is
// one byte off the one its side sent on either side, and one visible byte changed in either.
func TestR4PreparedLastErrorBindsEachSideToItsOwnInput(t *testing.T) {
	t.Parallel()
	const sub, prefix, probe = "repair-shrinks", "repair-shrinks|", "R4P10CAL0REPAIRSHRINKS"
	const deployLine = "list deploy workflow runs: status 422"
	line := `search merged PRs for acme/deploy: page after "": ` + probe
	calibration := "search merged pull requests: 1 of 1 installations failed: installation 1 (acme): " + line
	// Each side's padding makes the cause census 21 recorded: cut from 3,478 bytes on W, 3,476 on B.
	sent := func(length int) r4PreparedLastErrorSent {
		const tag = "R4P10SHRK:"
		return r4PreparedLastErrorSent{probes: []string{probe}, calibrationCause: calibration, calibrationErrors: []string{line, deployLine},
			payloads: []string{tag + strings.Repeat("s", length-len(calibration)+len(probe)-len(tag))}}
	}
	wSent, bSent := sent(3478), sent(3476)
	same := func(value string) string { return value }
	observe := func(role string, s r4PreparedLastErrorSent, editCause, editLine func(string) string) *r4Observation {
		cause := editCause(r4PreparedLegacyCause(strings.Replace(calibration, probe, s.payloads[0], 1)))
		rows := func(columns map[string]any) []r4TableRow {
			return []r4TableRow{{Key: "read=delivery_reconcile", Columns: columns}}
		}
		return &r4Observation{Role: role, Probes: map[string]int64{},
			Logs: map[string][]r4LogEntry{prefix + "error-log": {
				{Attrs: map[string]any{"error": editLine(strings.Replace(line, probe, s.payloads[0], 1))}}, {Attrs: map[string]any{"error": deployLine}}}},
			Tables: map[string][]r4TableRow{prefix + "github_read_attempts": rows(map[string]any{"cause": cause}), prefix + "healthz": rows(map[string]any{"cause": cause})},
			Answers: map[string]identifierObservedAnswer{"window:" + prefix + "pass": {RequestEffects: &identifierRequestEffectDelta{
				Tables: map[string][]r4TableRow{"github_read_attempts": rows(map[string]any{"after": map[string]any{"cause": cause}})}}}}}
	}
	compare := func(w, b *r4Observation) (identifierComparisonResult, *r4Observation, string) {
		view, _, problems := r4PreparedAnsweredWithOwnInputs(w, b, []string{sub}, map[string]r4PreparedLastErrorSent{prefix: wSent}, map[string]r4PreparedLastErrorSent{prefix: bSent})
		left, right := *view, *b
		left.Answers, right.Answers = nil, nil
		return compareR4ObservationsUnrecorded(left, right, r4ComparisonConfig{Mode: compareWToB}), view, strings.Join(problems, "; ")
	}

	b := observe("B", bSent, same, same)
	res, view, problems := compare(observe("W", wSent, same, same), b)
	if !res.Equal || problems != "" {
		t.Errorf("the recorded pair must pass: %v %s", res.Differences, problems)
	}
	after := func(o *r4Observation) any {
		return o.Answers["window:"+prefix+"pass"].RequestEffects.Tables["github_read_attempts"][0].Columns["after"].(map[string]any)["cause"]
	}
	if after(view) != after(b) {
		t.Errorf("W's pass window must hold B's cut cause, not %q", after(view))
	}

	for _, tc := range []struct {
		name, want string
		w, b       *r4Observation
	}{
		{"W's cause one byte off its length", `W's repair-shrinks cause ends " … (cut from 3479 bytes)"`,
			observe("W", wSent, func(cause string) string { return strings.Replace(cause, "3478 bytes", "3479 bytes", 1) }, same), b},
		{"B's cause one byte off its length", `B's repair-shrinks cause ends " … (cut from 3475 bytes)"`,
			observe("W", wSent, same, same), observe("B", bSent, func(cause string) string { return strings.Replace(cause, "3476 bytes", "3475 bytes", 1) }, same)},
		{"W's payload one byte longer than it sent", "W's repair-shrinks error-log[0] error is",
			observe("W", wSent, same, func(line string) string { return line + "s" }), b},
		{"B's payload one byte shorter than it sent", "B's repair-shrinks error-log[0] error is",
			observe("W", wSent, same, same), observe("B", bSent, same, func(line string) string { return strings.TrimSuffix(line, "s") })},
	} {
		if _, _, problems := compare(tc.w, tc.b); !strings.Contains(problems, tc.want) {
			t.Errorf("%s: problems %q, want one naming %q", tc.name, problems, tc.want)
		}
	}
	for _, tc := range []struct {
		name, want string
		w          *r4Observation
	}{
		{"one visible byte changed in the cause", "repair-shrinks|github_read_attempts[read=delivery_reconcile].cause",
			observe("W", wSent, func(cause string) string { return strings.Replace(cause, "R4P10SHRK:s", "R4P10SHRK:S", 1) }, same)},
		{"one visible byte changed in the error-log line", "repair-shrinks|error-log[0].error",
			observe("W", wSent, same, func(line string) string { return strings.Replace(line, "acme/deploy", "acme/deplox", 1) })},
	} {
		if res, _, problems := compare(tc.w, b); res.Equal || problems != "" || !strings.Contains(strings.Join(res.Differences, "; "), tc.want) {
			t.Errorf("%s must fail at %s: %v %s", tc.name, tc.want, res.Differences, problems)
		}
	}
}

// r4PreparedLastErrorPart is one stand-in endpoint a D19 pass fails, and the answer body that
// carries its text.
type r4PreparedLastErrorPart struct {
	key    string
	status int
	body   func(text string) []byte
}

// r4PreparedLastErrorSub is one failing pass of a D19 case. The pass before it fails the same
// parts with a probe each, and payloads answers each part's text from that pass's last_error cal,
// in which probe i starts at byte at[i]: the window bounds in the text are RFC 3339 seconds, so the
// bytes around each probe keep their lengths in the next pass. reaches names the branch of P10's
// rule the composed text must reach, so a fixture that misses it fails as a fixture.
type r4PreparedLastErrorSub struct {
	name     string
	parts    []r4PreparedLastErrorPart
	payloads func(cal string, at []int) []string
	reaches  func(raw string) error
}

func r4PreparedRepeat(unit string, count int) string {
	return strings.Repeat(unit, max(count, 0))
}

func r4PreparedLastErrorSubs(label string) []r4PreparedLastErrorSub {
	graphQL := r4PreparedLastErrorPart{"graphql", http.StatusOK, r4PreparedGraphQLErrorBody}
	raw := func(key string, status int) r4PreparedLastErrorPart {
		return r4PreparedLastErrorPart{key, status, func(text string) []byte { return []byte(text) }}
	}
	reach := func(ok bool, what string) error {
		if ok {
			return nil
		}
		return fmt.Errorf("want %s", what)
	}
	switch label {
	case "split-unicode":
		// at is the joined last_error's byte offset of a three-byte '€'. At 3,999 the legacy cut
		// splits it, which Postgres refuses; at 3,997 and at 4,000 the cut falls on its boundary.
		var subs []r4PreparedLastErrorSub
		for _, sub := range []struct {
			name, tag string
			at        int
		}{
			{"split", "R4P10SPLIT:", r4PreparedLastErrorLimit - 1},
			{"boundary-end", "R4P10BEND:", r4PreparedLastErrorLimit - 3},
			{"boundary-start", "R4P10BSTART:", r4PreparedLastErrorLimit},
		} {
			subs = append(subs, r4PreparedLastErrorSub{
				name: sub.name, parts: []r4PreparedLastErrorPart{graphQL},
				payloads: func(cal string, at []int) []string {
					head := sub.tag + "KEEP\r\nCRLF"
					return []string{head + r4PreparedRepeat("a", sub.at-at[0]-len(head)) + "€R4CR\rTAIL" + r4PreparedRepeat("b", 40)}
				},
				reaches: func(raw string) error {
					return reach(strings.Index(raw, "€") == sub.at, fmt.Sprintf("'€' at byte %d", sub.at))
				},
			})
		}
		return subs
	case "retained-invalid":
		uncut := func(raw string) error {
			return reach(len(raw) <= r4PreparedLastErrorLimit && !r4PreparedStorable(raw), "an uncut unstorable text")
		}
		return []r4PreparedLastErrorSub{
			{name: "cut-retained-nul", parts: []r4PreparedLastErrorPart{graphQL},
				payloads: func(string, []int) []string {
					return []string{"R4P10CUTNUL:A\x00B\rC" + strings.Repeat("n", r4PreparedLastErrorLimit)}
				},
				reaches: func(raw string) error {
					return reach(len(raw) > r4PreparedLastErrorLimit && strings.IndexByte(raw[:r4PreparedLastErrorLimit], 0) >= 0, "retained NUL before the legacy cut")
				}},
			{name: "cut-retained-invalid-utf8", parts: []r4PreparedLastErrorPart{graphQL, raw("deploy_runs", http.StatusUnprocessableEntity)},
				payloads: func(cal string, at []int) []string {
					const first = "R4P10CUTINVALID:"
					second := "R4P10CUTUTF8:A\xffB\rC" + strings.Repeat("u", 512)
					firstLength := 3900 - at[1] + len("R4P10CAL0RETAINEDINVALID") - strings.IndexByte(second, '\xff')
					return []string{first + r4PreparedRepeat("n", firstLength-len(first)), second}
				},
				reaches: func(raw string) error {
					return reach(len(raw) > r4PreparedLastErrorLimit && !utf8.ValidString(raw[:r4PreparedLastErrorLimit]), "retained invalid UTF-8 before the legacy cut")
				}},
			{name: "uncut-nul", parts: []r4PreparedLastErrorPart{graphQL},
				payloads: func(string, []int) []string { return []string{"R4P10NUL:A\x00B\rC"} }, reaches: uncut},
			// JSON carries no invalid UTF-8, so the permission check's raw 422 body does.
			{name: "uncut-invalid-utf8", parts: []r4PreparedLastErrorPart{raw("install", http.StatusUnprocessableEntity)},
				payloads: func(string, []int) []string { return []string{"R4P10INVUTF8:A\xffB\rC"} }, reaches: uncut},
		}
	case "omitted-invalid":
		// Bytes [0, 4000) stay storable with a lone CR inside; a NUL sits only past byte 4,000.
		return []r4PreparedLastErrorSub{{name: "omitted-invalid", parts: []r4PreparedLastErrorPart{graphQL},
			payloads: func(cal string, at []int) []string {
				head := "R4P10OMIT:LCR\rX"
				return []string{head + r4PreparedRepeat("z", r4PreparedLastErrorLimit-at[0]-len(head)) + "\x00TAIL"}
			},
			reaches: func(raw string) error {
				return reach(strings.IndexByte(raw, 0) == r4PreparedLastErrorLimit && r4PreparedStorable(r4PreparedLegacyLastError(raw)),
					"a NUL at byte 4,000 past a storable legacy cut")
			},
		}}
	case "repair-expands":
		// The raw text stays at 3,990 bytes, under the cut, with ten NUL bytes that each repair to a
		// three-byte U+FFFD: 4,010 bytes repaired, so only the repaired text needs the cut.
		return []r4PreparedLastErrorSub{{name: "repair-expands", parts: []r4PreparedLastErrorPart{graphQL},
			payloads: func(cal string, at []int) []string {
				const tag, nuls = "R4P10EXP:", 10
				overhead := len(cal) - len("R4P10CAL0REPAIREXPANDS")
				return []string{tag + r4PreparedRepeat("e", 3990-overhead-len(tag)-nuls) + strings.Repeat("\x00", nuls)}
			},
			reaches: func(raw string) error {
				return reach(len(raw) == 3990 && len(text.StorableReplacement(raw)) > r4PreparedLastErrorLimit, "3,990 raw bytes that repair past 4,000")
			},
		}}
	case "repair-shrinks":
		// 4,100 raw bytes, past the cut, whose 400-byte invalid run repairs to one three-byte
		// U+FFFD: 3,703 bytes repaired, under the cut, and the legacy cut lands in the run.
		return []r4PreparedLastErrorSub{{name: "repair-shrinks", parts: []r4PreparedLastErrorPart{graphQL, raw("deploy_runs", http.StatusUnprocessableEntity)},
			payloads: func(cal string, at []int) []string {
				const tagA = "R4P10SHRK:"
				deploy := strings.Repeat("\xff", 400) + ":R4P10SHRKEND"
				overhead := len(cal) - 2*len("R4P10CAL0REPAIRSHRINKS")
				return []string{tagA + r4PreparedRepeat("s", 4100-overhead-len(tagA)-len(deploy)), deploy}
			},
			reaches: func(raw string) error {
				return reach(len(raw) == 4100 && !r4PreparedStorable(r4PreparedLegacyLastError(raw)) &&
					len(text.StorableReplacement(raw)) <= r4PreparedLastErrorLimit, "4,100 raw bytes that repair under 4,000")
			},
		}}
	case "valid-legacy-cut":
		// The CRLF at bytes [3,999, 4,000] crosses the cut, so its retained CR becomes lone; the
		// interior CRLF stays a pair, so an H that wrote every CR as LF fails the comparison.
		return []r4PreparedLastErrorSub{{name: "valid-legacy-cut", parts: []r4PreparedLastErrorPart{graphQL},
			payloads: func(cal string, at []int) []string {
				head := "R4P10LCUT:KEEP\r\nCRLF"
				return []string{head + r4PreparedRepeat("v", r4PreparedLastErrorLimit-1-at[0]-len(head)) + "\r\n" + r4PreparedRepeat("w", 40)}
			},
			reaches: func(raw string) error {
				return reach(len(raw) > r4PreparedLastErrorLimit && raw[r4PreparedLastErrorLimit-1:r4PreparedLastErrorLimit+1] == "\r\n" &&
					r4PreparedStorable(r4PreparedLegacyLastError(raw)), "a storable legacy cut through a CRLF")
			},
		}}
	}
	return nil
}

// r4PreparedReconcilePass runs the one delivery reconcile pass a fresh process of s runs at start,
// named name, and waits for its attempt, which the pass records after its every other write
// (githubreads.Finish is deferred in the pass, delivery/reconcile.go). whileUp reads what the
// process serves; the process is then stopped, so its output holds every line the pass logged, and
// it is answered with the attempt's time, the pass's record and the rows of its R4 window, from the
// forgotten period to the attempt and the pass's end (r4PreparedEndReconcileWindow).
func r4PreparedReconcilePass(t *testing.T, s *r4PreparedStack, gh *r4PreparedReconcileGitHub, name string, after time.Time, whileUp func()) (time.Time, *dispatchProcess, *identifierPassRecord, *identifierRequestEffectDelta) {
	t.Helper()
	pass, window := r4PreparedRestartReconcileWindowed(t, s, gh)
	var at time.Time
	r4PreparedPoll(t, s.Role+" the next delivery reconcile attempt", r4PreparedWait, func() (string, bool) {
		recorded, _, _, found := r4PreparedReadDeliveryCause(t, s)
		if !found {
			return "no attempt", false
		}
		at = *recorded
		return fmt.Sprintf("at=%s after=%s", at.Format(time.RFC3339Nano), after.Format(time.RFC3339Nano)), at.After(after)
	})
	effects := r4PreparedEndReconcileWindow(t, s, window, name)
	if whileUp != nil {
		whileUp()
	}
	process := s.Process
	process.Terminate(t)
	process.WaitExit(t, "stop "+s.Role+" after its pass")
	return at, process, pass, effects
}

func r4PreparedLastErrorD19(label string) func(t *testing.T, h *identifierRefusalsHarness) {
	return func(t *testing.T, h *identifierRefusalsHarness) {
		r4PreparedRunLastErrorSubs(t, h, label, r4PreparedLastErrorSubs(label))
	}
}

func r4PreparedRunLastErrorSubs(t *testing.T, h *identifierRefusalsHarness, label string, subs []r4PreparedLastErrorSub) {
	roles := r4PreparedRolesOf(h)
	gh := r4PreparedNewReconcileGitHub(t)
	expected := map[string]map[string]string{}
	safety := map[string]bool{}
	// refused is, by role and sub, whether the pass logged its write of last_error refused; the
	// head's diagnostics are what each sub's window is held to where it stored one B refused.
	refused := map[string]map[string]bool{}
	diagnostics := map[string]r4PreparedStoredDiagnostic{}
	sent := map[string]map[string]r4PreparedLastErrorSent{}
	// run holds role's passes to P10's stored text where prepared is set, and otherwise to B's; where
	// kept is set, each difference from B's is a protection the rehearsal head kept.
	run := func(role r4PreparedRole, prepared, kept bool) *r4Observation {
		obs := r4PreparedNewObservation(role.Name)
		expected[role.Name] = map[string]string{}
		refused[role.Name] = map[string]bool{}
		sent[role.Name] = map[string]r4PreparedLastErrorSent{}
		gh.clearOverrides()
		stack := r4PreparedStartHeldDeliveryStack(t, h, role, gh, label, "1h")
		defer stack.stop(t)
		prior := map[string]*identifierPassRecord{"": r4PreparedRestartReconcile(t, stack, gh)}
		r4PreparedAwaitDeliverySuccess(t, stack, gh)
		cleanAt, _, _, _ := r4PreparedReadDeliveryCause(t, stack)
		previous := *cleanAt
		for _, sub := range subs {
			prefix := sub.name + "|"
			probes := make([]string, len(sub.parts))
			gh.clearOverrides()
			for index, part := range sub.parts {
				probes[index] = fmt.Sprintf("R4P10CAL%d%s", index, strings.ToUpper(strings.ReplaceAll(label, "-", "")))
				gh.setOverride(part.key, &r4PreparedReconcileOverride{Status: part.status, Body: part.body(probes[index])})
			}
			var calibration *identifierPassRecord
			var calibrationEffects *identifierRequestEffectDelta
			var calibrationProcess *dispatchProcess
			previous, calibrationProcess, calibration, calibrationEffects = r4PreparedReconcilePass(t, stack, gh, prefix+"calibration pass", previous, nil)
			r4ObserveWindow(obs, prefix+"calibration pass", calibrationEffects)
			identifierObservePassWindow(t, obs, "window:"+prefix+"calibration pass", calibration, prior)
			_, calibrated := r4PreparedReadDeliveryFreshness(t, stack)
			if calibrated == nil {
				t.Fatalf("%s %s/%s: the calibration pass recorded no last_error", role.Name, label, sub.name)
			}
			cal := *calibrated
			_, _, calibrationCause, _ := r4PreparedReadDeliveryCause(t, stack)
			offsets := make([]int, len(probes))
			for index, probe := range probes {
				if strings.Count(cal, probe) != 1 {
					t.Fatalf("%s %s/%s: calibration probe %d appears %d times in last_error", role.Name, label, sub.name, index, strings.Count(cal, probe))
				}
				offsets[index] = strings.Index(cal, probe)
			}
			payloads := sub.payloads(cal, offsets)
			var calibrationErrors []string
			for _, entry := range parseR4LogEntries(r4PreparedStepErrorLines(calibrationProcess), identifierTimeWindow{}) {
				message, _ := entry.Attrs["error"].(string)
				calibrationErrors = append(calibrationErrors, message)
			}
			sent[role.Name][prefix] = r4PreparedLastErrorSent{probes: probes, payloads: payloads, calibrationCause: calibrationCause, calibrationErrors: calibrationErrors}
			raw := cal
			for index, probe := range probes {
				raw = strings.Replace(raw, probe, payloads[index], 1)
			}
			if err := sub.reaches(raw); err != nil {
				t.Fatalf("%s %s/%s: the fixture misses its branch of P10: %v (%s)", role.Name, label, sub.name, err, r4PreparedShape(raw))
			}
			stores := r4PreparedStorable(r4PreparedLegacyLastError(raw))
			want := r4PreparedLegacyLastError(raw)
			if prepared {
				want = r4PreparedPreparedLastError(raw)
			} else if !stores {
				want = cal
			}

			gh.clearOverrides()
			for index, part := range sub.parts {
				gh.setOverride(part.key, &r4PreparedReconcileOverride{Status: part.status, Body: part.body(payloads[index])})
			}
			gh.resetCounts()
			watch := r4PreparedWatchFreshnessOnly(t, stack)
			var stored, cause, health string
			var reconciledAt *time.Time
			at, process, pass, passEffects := r4PreparedReconcilePass(t, stack, gh, prefix+"pass", previous, func() {
				r4PreparedPoll(t, role.Name+" /healthz serving the pass's cause", r4PreparedWait, func() (string, bool) {
					_, succeeded, recorded, _ := r4PreparedReadDeliveryCause(t, stack)
					entry, ok := stack.Process.readHealthz(t, context.Background()).reads[string(githubreads.DeliveryReconcile)]
					if succeeded || !ok || entry.Cause == nil {
						return fmt.Sprintf("succeeded=%t healthz=%t", succeeded, ok && entry.Cause != nil), false
					}
					cause, health = recorded, *entry.Cause
					return "healthz cause differs from github_read_attempts.cause", health == cause
				})
				var lastError *string
				reconciledAt, lastError = r4PreparedReadDeliveryFreshness(t, stack)
				if lastError != nil {
					stored = *lastError
				}
				r4PreparedAssertFreshnessCopies(t, stack, stored)
				r4PreparedObserveFreshnessAnswers(t, obs, prefix+"copy|", stack)
			})
			previous = at
			identifierObservePass(t, obs, prefix, pass)
			identifierObservePassWindow(t, obs, "window:"+prefix+"pass", pass, map[string]*identifierPassRecord{"": calibration})
			prior = map[string]*identifierPassRecord{"": pass}
			r4ObserveWindow(obs, prefix+"pass", passEffects)
			if !prepared && !stores {
				// The pass's write of last_error is refused, so the stored value and its copies
				// stay the calibration pass's; its cause, health and log are its own.
				identifierObservePass(t, obs, prefix+"delivery_settings", calibration)
				identifierObservePass(t, obs, prefix+"copy|", calibration)
				prior["delivery_settings"] = calibration
			}
			watch.require(t, role.Name+" "+label+"/"+sub.name)
			rejected := len(process.logLines("dispatch delivery: record reconcile error"))
			if r4PreparedObserveLog(obs, prefix+"error-log", r4PreparedStepErrorLines(process)) == 0 {
				t.Errorf("%s %s/%s: the pass logged no failed step", role.Name, label, sub.name)
			}
			wantRejected := 0
			if !prepared && !stores {
				wantRejected = 1
			}
			if rejected != wantRejected {
				if kept {
					t.Errorf("%s %s/%s: kept protection (R4 rule P10-store-safety): the pass logged %d rejected writes of last_error, B's %d", role.Name, label, sub.name, rejected, wantRejected)
				} else {
					t.Errorf("%s %s/%s: the pass logged %d rejected writes of last_error, want %d", role.Name, label, sub.name, rejected, wantRejected)
				}
			}
			refused[role.Name][prefix] = rejected > 0
			failures, actualRaw := r4PreparedReconcileFailures(t, process)
			if err := sub.reaches(actualRaw); err != nil {
				t.Fatalf("%s %s/%s: actual pass missed its store-safety branch: %v", role.Name, label, sub.name, err)
			}
			if prepared {
				want = r4PreparedPreparedLastError(actualRaw)
				diagnostics[prefix] = r4PreparedStoredDiagnostic{Raw: actualRaw, Stored: stored, Previous: cal}
				for index, failure := range failures {
					if !r4PreparedContributionError.MatchString(failure.Error) {
						continue
					}
					relation, err := r4PreparedStoredEntryError(stored, failures, index)
					if err != nil {
						t.Errorf("%s %s/%s: the %s line's error is not its entry of last_error: %v", role.Name, label, sub.name, failure.Step, err)
						continue
					}
					r4PreparedEvidence(t, []string{"D19"}, fmt.Sprintf("role=%s case=%s sub=%s step=%q", role.Name, label, sub.name, failure.Step),
						"last_error_entry="+relation)
				}
			} else if stores {
				want = r4PreparedLegacyLastError(actualRaw)
			}
			if stored != want {
				if kept {
					rule := "P10-last-error"
					if !stores {
						rule = "P10-store-safety"
					}
					r4RequireRaw(t, fmt.Sprintf("%s %s/%s: last_error", role.Name, label, sub.name), rule, want, stored)
				} else {
					t.Errorf("%s %s/%s: last_error is %s, want %s", role.Name, label, sub.name, r4PreparedShape(stored), r4PreparedShape(want))
				}
			}
			settings := map[string]any{"last_reconcile_at": r4PreparedTimeValue(reconciledAt), "last_error": stored}
			expected[role.Name][prefix] = want
			safety[prefix] = !stores
			r4PreparedObserveRow(obs, prefix+"delivery_settings", "singleton=true", settings)
			r4PreparedObserveRow(obs, prefix+"github_read_attempts", "read=delivery_reconcile", map[string]any{
				"at": at.UTC().Format(time.RFC3339Nano), "succeeded": false, "cause": cause,
			})
			r4PreparedObserveRow(obs, prefix+"healthz", "read=delivery_reconcile", map[string]any{"state": "failed", "cause": health})
			gh.observeServed(obs, prefix)
			r4PreparedEvidence(t, []string{"D19", "D38"}, fmt.Sprintf("role=%s case=%s sub=%s legacy_storable=%t rejected=%d", role.Name, label, sub.name, stores, rejected),
				"last_error="+r4PreparedShape(stored), "cause="+r4PreparedShape(cause))
			r4PreparedObserveSources(t, obs, stack)
		}
		return obs
	}

	var wObs, bObs *r4Observation
	if roles.Warning != nil {
		wObs = run(*roles.Warning, false, false)
	}
	if roles.Base != nil {
		bObs = run(*roles.Base, false, false)
	}
	hObs := run(roles.Head, !r4ExpectsRaw(h), r4ExpectsRaw(h))
	// The head is compared with B, or in production mode, which runs no B, with W.
	left := bObs
	if left == nil {
		left = wObs
	}
	var permitted []r4PermittedTransform
	for table, rows := range left.Tables {
		for _, row := range rows {
			for column, rule := range map[string]string{"last_error": "P10-last-error", "cause": "P09-cause"} {
				if value, _ := row.Columns[column].(string); r4PreparedHoldsLoneCR(value) {
					permitted = append(permitted, r4PreparedLineFeedsAt(rule, r4TableLocation(table, row.Key, column)))
				}
				if column == "last_error" && !safety[strings.TrimSuffix(table, "delivery_settings")] {
					if value, ok := row.Columns[column].(string); ok {
						for _, permission := range r4PreparedPermitCopies("P10-full-value-copy", left, value) {
							if permission.Location.Kind == r4LocJSONPath {
								permitted = append(permitted, permission)
							}
						}
					}
				}
			}
		}
	}
	bToH := r4ComparisonConfig{Permitted: permitted}
	for index, sub := range subs {
		prefix := sub.name + "|"
		r4PreparedPermitContributionLines(&bToH, left, hObs, prefix+"error-log")
		bToH.TablePermissions = append(bToH.TablePermissions, r4PreparedLastErrorPassCopies(left, hObs, prefix)...)
		if !safety[prefix] {
			continue
		}
		next := ""
		if index+1 < len(subs) {
			next = "window:" + subs[index+1].name + "|calibration pass"
		}
		r4PreparedPermitSafetyCopies(&bToH, left, prefix, next, expected[left.Role][prefix], expected[roles.Head.Name][prefix])
	}
	var wToB r4ComparisonConfig
	passes := map[string]r4PreparedStoredDiagnostic{}
	for prefix, d := range diagnostics {
		d.LeftRejected, d.RightRejected = refused[left.Role][prefix], refused[hObs.Role][prefix]
		passes["window:"+prefix+"pass"] = d
	}
	w := wObs
	if wObs != nil {
		other := bObs
		if other == nil {
			other = hObs
		}
		names := make([]string, len(subs))
		for index, sub := range subs {
			names[index] = sub.name
		}
		view, bound, problems := r4PreparedAnsweredWithOwnInputs(wObs, other, names, sent[wObs.Role], sent[other.Role])
		for _, problem := range problems {
			t.Errorf("last-error/%s: %s", label, problem)
		}
		for _, line := range bound {
			r4PreparedEvidence(t, []string{"D19"}, "last-error/"+label, line)
		}
		w = view
	}
	r4PreparedCompareWitnessedFor(t, h, "last-error/"+label, w, nil, bObs, r4PreparedWithoutNewlyStoredDiagnostics(t, left, hObs, passes), wToB, bToH)
}

func r4PreparedLastErrorSQLFailure(t *testing.T, h *identifierRefusalsHarness) {
	roles := r4PreparedRolesOf(h)
	gh := r4PreparedNewReconcileGitHub(t)
	runRole := func(role r4PreparedRole) *r4Observation {
		obs := r4PreparedNewObservation(role.Name)
		gh.clearOverrides()
		// Each pass runs alone in a restarted process, so the pass that wrote the prior last_error
		// is known (identifierPassRecord).
		stack := r4PreparedStartHeldDeliveryStack(t, h, role, gh, "sql-fail", "1h")
		defer stack.stop(t)
		clean := r4PreparedRestartReconcile(t, stack, gh)
		r4PreparedAwaitDeliverySuccess(t, stack, gh)

		const priorMarker = "R4P10PRIOR"
		gh.setOverride("graphql", &r4PreparedReconcileOverride{Status: http.StatusOK, Body: r4PreparedGraphQLErrorBody(priorMarker)})
		priorPass, priorWindow := r4PreparedRestartReconcileWindowed(t, stack, gh)
		identifierObservePass(t, obs, "", priorPass)
		identifierObservePassWindow(t, obs, "window:prior pass", priorPass, map[string]*identifierPassRecord{"": clean})
		prior := r4PreparedAwaitLastErrorContaining(t, stack, priorMarker)
		r4ObserveWindow(obs, "prior pass", r4PreparedEndReconcileWindow(t, stack, priorWindow, "prior pass"))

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
		gh.setOverride("graphql", &r4PreparedReconcileOverride{Status: http.StatusOK, Body: r4PreparedGraphQLErrorBody("R4P10SQLFAIL:A\rB")})
		failingPass, failingWindow := r4PreparedRestartReconcileWindowed(t, stack, gh)
		identifierObservePassWindow(t, obs, "window:failing pass", failingPass, map[string]*identifierPassRecord{"": priorPass})
		_, rejected := r4PreparedAwaitLastErrorOrReject(t, stack, "R4P10SQLFAIL", 0)
		r4ObserveWindow(obs, "failing pass", r4PreparedEndReconcileWindow(t, stack, failingWindow, "failing pass"))
		identifierObservePass(t, obs, "failing|", failingPass)
		_, _, cause, _ := r4PreparedReadDeliveryCause(t, stack)
		r4PreparedObserveRow(obs, "failing|github_read_attempts", "read=delivery_reconcile", map[string]any{"cause": cause})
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

	var wObs, bObs *r4Observation
	if roles.Warning != nil {
		wObs = runRole(*roles.Warning)
	}
	if roles.Base != nil {
		bObs = runRole(*roles.Base)
	}
	hObs := runRole(roles.Head)
	// The head is compared with B, or in production mode, which runs no B, with W.
	left := bObs
	if left == nil {
		left = wObs
	}
	bToH := r4ComparisonConfig{
		Permitted:        []r4PermittedTransform{r4PreparedLineFeedsAt("P09-cause", r4TableLocation("failing|github_read_attempts", "read=delivery_reconcile", "cause"))},
		TablePermissions: r4PreparedLastErrorPassCopies(left, hObs, "failing|"),
	}
	r4PreparedCompareWitnessedFor(t, h, "last-error/sql-failure", wObs, nil, bObs, hObs, r4ComparisonConfig{}, bToH)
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
			// The process reconciles every second, so a step's window holds every pass that ran
			// while its failure reached the store and the live socket.
			window := beginR4Window(t, stack.Pool, role.Name+" hub verdict step")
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
			r4ObserveWindow(obs, step.name, window.end(t))
			r4PreparedObserveRow(obs, step.name+"|frame", "freshness", map[string]any{"last_error": frame})
			r4PreparedObserveRow(obs, step.name+"|delivery_settings", "singleton=true", map[string]any{"last_error": stored})
			r4PreparedEvidence(t, []string{"D19"}, fmt.Sprintf("role=%s step=%s", role.Name, step.name), "frame="+r4PreparedShape(frame))
		}
		return obs
	}

	var wObs, bObs *r4Observation
	if roles.Warning != nil {
		wObs = run(*roles.Warning)
	}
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
	// The head is compared with B, or in production mode, which runs no B, with W.
	left := bObs
	if left == nil {
		left = wObs
	}
	var permitted []r4PermittedTransform
	var copies []r4TablePermission
	for _, step := range steps {
		permitted = append(permitted,
			r4PreparedLineFeedsAt("P10-last-error", r4TableLocation(step.name+"|delivery_settings", "singleton=true", "last_error")),
			r4PreparedLineFeedsAt("P10-last-error-frame", r4TableLocation(step.name+"|frame", "freshness", "last_error")))
		// A step observes no attempt row: the pass's cause is its one error, the text last_error
		// stores, so its window copies are copies of the stored last_error.
		copies = append(copies, r4PreparedLastErrorPassCopies(left, hObs, step.name+"|")...)
	}
	r4PreparedCompareFor(t, h, "last-error/hub-verdict", wObs, nil, bObs, hObs, r4ComparisonConfig{}, r4ComparisonConfig{Permitted: permitted, TablePermissions: copies})
}

// r4PreparedReconcileFailures rebuilds a pass's raw failure message from its log: each failed step
// and the error its ERROR line carries, in the order runOnce joins them, and the message. A failed
// permission check ends the pass, and its error alone is the message.
func r4PreparedReconcileFailures(t *testing.T, process *dispatchProcess) ([]r4PreparedStepFailure, string) {
	t.Helper()
	var failures []r4PreparedStepFailure
	for _, step := range []string{
		"GitHub App permission check", "reconcile merged pull requests", "reconcile partial pull requests",
		"reconcile pull request heads", "close pull requests", "reconcile deploy workflow runs",
		"reconcile PR-checks workflow runs", "read attribution inputs of stored pull requests",
		"attribute stored pull requests", "record production deploys", "attribute merged pull requests to deploys",
		"record issue.deployed events",
	} {
		for _, line := range process.logLines("level=ERROR", "dispatch delivery: "+step) {
			attrs := parseSlogTextLine(line)
			if attrs["msg"] != "dispatch delivery: "+step {
				continue
			}
			if step == "GitHub App permission check" {
				return nil, attrs["error"]
			}
			failures = append(failures, r4PreparedStepFailure{Step: step, Error: attrs["error"]})
		}
	}
	if len(failures) == 0 {
		t.Fatal("reconcile pass recorded no semantic step error")
	}
	return failures, r4PreparedJoinFailures(failures)
}

func r4PreparedObserveFreshnessAnswers(t *testing.T, obs *r4Observation, prefix string, stack *r4PreparedStack) {
	t.Helper()
	for _, path := range []string{
		"/api/v2/settings/delivery", "/api/v2/delivery/timeline",
		"/api/v2/delivery/measures", "/api/v2/delivery/pipeline",
	} {
		// Each read's route takes no parameter, so its path is its pattern.
		r4PreparedObserveCall(t, obs, prefix+path, stack, http.MethodGet, path, path)
	}
	r4PreparedObserveLiveTimelineNamed(t, obs, stack, prefix+"live timeline")
	r4PreparedObserveSources(t, obs, stack)
}

// r4PreparedLastErrorPassCopies is the permissions of each window copy of the cause and the
// last_error that the pass of each of prefixes stored, as the case observed them
// (<prefix>github_read_attempts, <prefix>delivery_settings): the pass's own window's row images
// after it and the next window's images before it. Each takes P09's or P10's rule
// (r4PreparedPassCopies), so B's copy must be B's stored text with H's times put in, and H's copy
// H's stored text, which must be B's with its lone CRs written as LF.
func r4PreparedLastErrorPassCopies(left, head *r4Observation, prefixes ...string) []r4TablePermission {
	var permissions []r4TablePermission
	for _, prefix := range prefixes {
		permissions = append(permissions, r4PreparedPassCopies(*left, *head, "P09-cause", prefix+"github_read_attempts", "read=delivery_reconcile", "cause")...)
		permissions = append(permissions, r4PreparedPassCopies(*left, *head, "P10-last-error", prefix+"delivery_settings", "singleton=true", "last_error")...)
	}
	return permissions
}

// r4PreparedPermitSafetyCopies holds each store-safety copy of prefix's pass to each side's own
// reconstruction. Each copy prints the pass's window, so B's arrives with H's window bounds in
// place of its own (identifierFragmentBinding), and is held to its reconstruction with the same.
// next names the window that ran after the pass, "" where none did: its pass writes
// delivery_settings on both sides, so H's row stays in that window's comparison, and its image
// before the window is a store-safety copy too (r4PreparedWithoutNewlyStoredDiagnostics takes H's
// row out of the pass's own window alone).
func r4PreparedPermitSafetyCopies(cfg *r4ComparisonConfig, base *r4Observation, prefix, next, expectedBase, expectedHead string) {
	check := func(left, right any) error {
		head, _ := right.(string)
		want, err := identifierFragmentBoundsReplaced(expectedBase, head)
		if err != nil || left != want || right != expectedHead {
			return fmt.Errorf("store-safety copy differs from its independently reconstructed source value")
		}
		return nil
	}
	cfg.TablePermissions = append(cfg.TablePermissions, r4TablePermission{
		RuleID: "P10-store-safety", Location: r4TableLocation(prefix+"delivery_settings", "singleton=true", "last_error"), Check: check,
	})
	if next != "" {
		cfg.TablePermissions = append(cfg.TablePermissions, r4TablePermission{
			RuleID: "P10-store-safety", Location: r4PreparedWindowLocation(next, "delivery_settings", "singleton=true", "before.last_error"), Check: check,
		})
	}
	for name, answer := range base.Answers {
		if !strings.HasPrefix(name, prefix+"copy|") {
			continue
		}
		value, err := decodeStrictJSON(answer.Body)
		if err != nil {
			continue
		}
		answerCfg := cfg.AnswerConfigs[name]
		var walk func(string, any)
		walk = func(path string, value any) {
			switch node := value.(type) {
			case map[string]any:
				for key, member := range node {
					if key == "last_error" {
						answerCfg.R4Permissions = append(answerCfg.R4Permissions, identifierR4Permission{
							RuleID: "P10-store-safety-full-copy", Path: path + "." + key, Check: check,
						})
					} else {
						walk(path+"."+key, member)
					}
				}
			case []any:
				for index, member := range node {
					walk(fmt.Sprintf("%s[%d]", path, index), member)
				}
			}
		}
		walk("$", value)
		if cfg.AnswerConfigs == nil {
			cfg.AnswerConfigs = map[string]identifierComparisonConfig{}
		}
		cfg.AnswerConfigs[name] = answerCfg
	}
}

// TestPreparedNewlyStoredDiagnosticIsHsP10WriteAlone holds r4PreparedNewlyStoredDiagnostic, and
// the head's view built on it, to the spec's newly storable last_error write. H's one-sided
// delivery_settings row passes, and leaves the view but not the head, where B logged its write
// refused and H did not, and H's row moved last_error alone, from the value stored before the pass
// to H's stored last_error, which is P10's preparation of the pass's text. B storing a row, H
// moving another column, H's value differing from the preparation, a before value other than the
// one stored before the pass, H logging its own write refused, and B logging no refused write
// each fail, and the row stays in the comparison.
func TestPreparedNewlyStoredDiagnosticIsHsP10WriteAlone(t *testing.T) {
	t.Parallel()
	const raw, previous = "reconcile merged pull requests: R4P10NUL:A\x00B\rC", "reconcile merged pull requests: R4P10CAL0"
	prepared := r4PreparedPreparedLastError(raw)
	settings := func(lastError any, change map[string]any) map[string]any {
		row := map[string]any{"singleton": true, "last_reconcile_at": "2026-12-15T09:00:00Z", "last_error": lastError}
		maps.Copy(row, change)
		return row
	}
	window := func(rows ...r4TableRow) *identifierRequestEffectDelta {
		tables := map[string][]r4TableRow{}
		if len(rows) > 0 {
			tables["delivery_settings"] = rows
		}
		return &identifierRequestEffectDelta{Tables: tables}
	}
	updated := func(before, after map[string]any) r4TableRow {
		return r4TableRow{Key: "singleton=true", Columns: map[string]any{"operation": "updated", "before": before, "after": after}}
	}
	written := updated(settings(previous, nil), settings(prepared, nil))
	refused := r4PreparedStoredDiagnostic{LeftRejected: true, Raw: raw, Stored: prepared, Previous: previous}
	if err := r4PreparedNewlyStoredDiagnostic(window(), window(written), refused); err != nil {
		t.Fatalf("H's newly storable write was refused: %v", err)
	}
	unprepared := text.StorableReplacement(raw)
	with := func(change func(d *r4PreparedStoredDiagnostic)) r4PreparedStoredDiagnostic {
		d := refused
		change(&d)
		return d
	}
	for _, c := range []struct {
		name        string
		left, right *identifierRequestEffectDelta
		d           r4PreparedStoredDiagnostic
	}{
		{"B storing a row", window(updated(settings(previous, nil), settings(previous+" again", nil))), window(written), refused},
		{"H moving another column", window(), window(updated(settings(previous, nil), settings(prepared, map[string]any{"last_reconcile_at": "2026-12-15T09:00:01Z"}))), refused},
		{"H's value differing from the P10 preparation", window(), window(updated(settings(previous, nil), settings(unprepared, nil))),
			with(func(d *r4PreparedStoredDiagnostic) { d.Stored = unprepared })},
		{"a before value other than the one stored before the pass", window(), window(updated(settings("another", nil), settings(prepared, nil))), refused},
		{"H logging its own write refused", window(), window(written), with(func(d *r4PreparedStoredDiagnostic) { d.RightRejected = true })},
		{"B logging no refused write", window(), window(written), with(func(d *r4PreparedStoredDiagnostic) { d.LeftRejected = false })},
	} {
		if err := r4PreparedNewlyStoredDiagnostic(c.left, c.right, c.d); err == nil {
			t.Errorf("%s: passed as P10's newly storable write", c.name)
		}
	}
	observe := func(role string, effects *identifierRequestEffectDelta) *r4Observation {
		return &r4Observation{Role: role, Answers: map[string]identifierObservedAnswer{"window:m|pass": {RequestEffects: effects}}}
	}
	left, head := observe("B", window()), observe("H", window(written))
	held := func(obs *r4Observation) bool {
		return len(obs.Answers["window:m|pass"].RequestEffects.Tables["delivery_settings"]) > 0
	}
	view := r4PreparedWithoutNewlyStoredDiagnostics(t, left, head, map[string]r4PreparedStoredDiagnostic{"window:m|pass": refused})
	if held(view) || !held(head) {
		t.Errorf("the view holds H's row=%t and the head holds it=%t, want the view without it and the head unchanged", held(view), held(head))
	}
	unrefused := with(func(d *r4PreparedStoredDiagnostic) { d.LeftRejected = false })
	if view := r4PreparedWithoutNewlyStoredDiagnostics(t, left, head, map[string]r4PreparedStoredDiagnostic{"window:m|pass": unrefused}); !held(view) {
		t.Error("the view took out a row B logged no refused write for")
	}
}
