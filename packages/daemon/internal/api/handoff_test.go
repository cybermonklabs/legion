package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const headSHA = "c0de0000000000000000000000000000000000ff"

const forkHeadSHA = "f0f0000000000000000000000000000000000f0f"

type handoffTokens struct{}

func (handoffTokens) Token(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	return appauth.Lease{Token: string(role) + "-token-for-" + owner, ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (t handoffTokens) ReadToken(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease := appauth.Lease{Token: string(role) + "-token-for-" + owner + "-read", ExpiresAt: time.Now().Add(time.Hour)}
	return lease, nil
}

func (handoffTokens) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return []string{"acme", "sjawhar"}, nil
}

type handoffGitHub struct {
	url            string
	mu             sync.Mutex
	repo           string
	fail           map[string]int
	pullHead       string
	mergeableState string
	pullState      string
	merged         bool
	pullUpdatedAt  time.Time
	pullFiles      string
	fork           bool
	bearers        []string
	served         []string
}

func newHandoffGitHub(t *testing.T) *handoffGitHub {
	t.Helper()
	g := &handoffGitHub{
		fail: map[string]int{}, repo: "acme/widgets",
		pullFiles: `[{"filename":"src/main.go"}]`,
		pullHead:  headSHA, mergeableState: "clean", pullState: "open", pullUpdatedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC),
	}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.bearers = append(g.bearers, r.Header.Get("Authorization"))
		path, ok := strings.CutPrefix(r.URL.Path, "/repos/"+g.repo+"/")
		if !ok {
			http.NotFound(w, r)
			return
		}
		g.served = append(g.served, path)
		for prefix, status := range g.fail {
			if strings.HasPrefix(path, prefix) {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"message":"Server Error"}`)
				return
			}
		}
		switch path {
		case "pulls/42":
			_, _ = fmt.Fprintf(w, `{"head":{"sha":%q},"base":{"ref":"main"},"mergeable_state":%q,"state":%q,"merged":%t,"updated_at":%q}`,
				g.pullHead, g.mergeableState, g.pullState, g.merged, g.pullUpdatedAt.Format(time.RFC3339))
		case "pulls":
			owner, _, _ := strings.Cut(g.repo, "/")
			var listed []string
			if g.fork {
				listed = append(listed, fmt.Sprintf(`{"number":43,"state":"open","html_url":"https://github.com/%s/pull/43","body":"Dispatch: LEGION-208",`+
					`"head":{"ref":"legion/LEGION-208","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}},"updated_at":%q}`,
					g.repo, forkHeadSHA, owner+"/widgets-fork", g.repo, g.pullUpdatedAt.Format(time.RFC3339)))
			}
			if g.pullState == "open" {
				listed = append(listed, fmt.Sprintf(`{"number":42,"state":"open","html_url":"https://github.com/%s/pull/42","body":"Dispatch: LEGION-208",`+
					`"head":{"ref":"legion/LEGION-208","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}},"updated_at":%q}`,
					g.repo, g.pullHead, g.repo, g.repo, g.pullUpdatedAt.Format(time.RFC3339)))
			}
			_, _ = fmt.Fprintf(w, "[%s]", strings.Join(listed, ","))
		case "pulls/42/files":
			_, _ = io.WriteString(w, g.pullFiles)
		default:
			http.NotFound(w, r)
		}
	}})
	return g
}

func (g *handoffGitHub) set(change func(g *handoffGitHub)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	change(g)
}

func (g *handoffGitHub) serves() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.served...)
}

func (c liveClaim) report(word string, attempt int) string {
	return fmt.Sprintf(`{"phase":%q,"attempt":%d,"session":%q}`, word, attempt, c.session)
}

func seedIssueAt(t *testing.T, h *harness, key string, at phase.Phase) {
	t.Helper()
	seedIssueOn(t, h, key, at, "acme/widgets")
}

func seedIssueOn(t *testing.T, h *harness, key string, at phase.Phase, repo string) {
	t.Helper()
	recordtest.Seed(t, h.store.Pool(), record.Issue{
		Key: key, Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Tree: key, Project: testProject, Title: key, Generation: 1, Status: "in_progress",
	}, at)
}

func seedPullRequest(t *testing.T, h *harness, key, head string) {
	t.Helper()
	seedPullRequestAt(t, h, key, head, time.Time{})
}

func seedPullRequestAt(t *testing.T, h *harness, key, head string, at time.Time) {
	t.Helper()
	err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(context.Background(), tx, record.PullRequest{
			State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets", Number: 42, Branch: "legion/" + key, HeadSHA: head, HeadUpdatedAt: at,
		})
	})
	if err != nil {
		t.Fatalf("seed the pull request of %s: %v", key, err)
	}
}

func (h *harness) complete(req HandoffCompleteRequest) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, "/legion/v1/handoff/complete", req, nil)
}

func (h *harness) completeRaw(grant, members string) *httptest.ResponseRecorder {
	h.t.Helper()
	encoded, err := json.Marshal(grant)
	if err != nil {
		h.t.Fatalf("encode the grant: %v", err)
	}
	return h.request(http.MethodPost, "/legion/v1/handoff/complete", fmt.Sprintf(`{"grantId":%s,"verdict":""%s}`, encoded, members), nil)
}

func refused(t *testing.T, recorder *httptest.ResponseRecorder, status int, code string) string {
	t.Helper()
	if recorder.Code != status {
		t.Fatalf("status = %d, want %d; body %s", recorder.Code, status, recorder.Body)
	}
	var failure Failure
	decodeInto(t, recorder, &failure)
	if failure.Code != code || failure.Error == "" {
		t.Fatalf("failure = %+v, want code %s and a sentence", failure, code)
	}
	return failure.Error
}

func refusedSaying(t *testing.T, recorder *httptest.ResponseRecorder, status int, code, message string) {
	t.Helper()
	if got := refused(t, recorder, status, code); got != message {
		t.Fatalf("the %s refusal says %q, want %q", code, got, message)
	}
}

func phaseRowOf(t *testing.T, h *harness, key string, role claim.Role) *record.PhaseRow {
	t.Helper()
	var found *record.PhaseRow
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := record.NewStore().Phases(context.Background(), tx, key)
		for _, row := range rows {
			if row.Role == role {
				found = &row
			}
		}
		return err
	}); err != nil {
		t.Fatalf("read the phases of %s: %v", key, err)
	}
	return found
}

func recordedCheck(t *testing.T, h *harness, key string) record.ProductionCheck {
	t.Helper()
	var check *record.ProductionCheck
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		check, err = record.NewStore().NewestProductionCheck(ctx, tx, key)
		return err
	}); err != nil || check == nil {
		t.Fatalf("read the production check of %s = %v, %v", key, check, err)
	}
	return *check
}

func checkEvents(t *testing.T, h *harness, key string) int {
	t.Helper()
	var count int
	if err := h.store.Pool().QueryRow(context.Background(),
		"select count(*) from processed_events where source = 'api' and event_id like $1", "check:"+key+":%").Scan(&count); err != nil {
		t.Fatalf("count the check reports of %s the intake processed: %v", key, err)
	}
	return count
}

type turnClock struct {
	stillClock
	mu     sync.Mutex
	timers []*turnTimer
}

type turnTimer struct {
	clock *turnClock
	after time.Duration
	f     func()
	done  bool
}

func (c *turnClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	c.mu.Lock()
	defer c.mu.Unlock()
	timer := &turnTimer{clock: c, after: d, f: f}
	c.timers = append(c.timers, timer)
	return timer
}

func (t *turnTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	if t.done {
		return false
	}
	t.done = true
	return true
}

func (c *turnClock) fire(after time.Duration) int {
	c.mu.Lock()
	var due []*turnTimer
	for _, timer := range c.timers {
		if !timer.done && timer.after == after {
			timer.done = true
			due = append(due, timer)
		}
	}
	c.mu.Unlock()
	for _, timer := range due {
		timer.f()
	}
	return len(due)
}
