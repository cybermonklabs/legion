package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestTheReviewersRepositoryPermissionDecidesWhoMayEndARound(t *testing.T) {
	t.Parallel()
	pool := reviewPermissionPool(t)
	start := time.Now().Truncate(time.Second)
	reset := strconv.FormatInt(start.Add(90*time.Second).Unix(), 10)
	for _, tc := range []struct {
		name       string
		login      string
		number     int
		permission string
		answered   string
		status     int
		header     map[string]string
		body       string
		want       bool
		wantErr    string
		wantWait   time.Duration
		wantLog    string
		wantCalls  int
		exact      bool
	}{
		{name: "an admin", login: "an-admin", permission: "admin", want: true, wantCalls: 1},
		{name: "a writer", login: "a-writer", permission: "write", want: true, wantCalls: 1},
		{name: "a writer GitHub names in another case", login: "a-writer", answered: "A-Writer", permission: "write", want: true, wantCalls: 1},
		{name: "a reader", login: "a-reader", permission: "read", wantCalls: 1},
		{name: "an account with no permission", login: "a-stranger", permission: "none", wantCalls: 1},
		{name: "an answer for another account", login: "copilot-pull-request-reviewer[bot]", answered: "Copilot", permission: "write",
			wantLog: "level=WARN msg=\"workflow: GitHub answered the repository permission of another account", wantCalls: 1},
		{name: "an account GitHub does not know", login: "a-ghost", status: http.StatusNotFound, wantCalls: 1},
		{name: "an installation that may not read the permission", login: "a-member", status: http.StatusForbidden, header: map[string]string{"X-RateLimit-Remaining": "4999"},
			wantLog: "level=ERROR msg=\"workflow: GitHub refuses the review App's installation", wantCalls: 1},
		{name: "a 401 for the review App's token, retried with a fresh one", login: "a-writer", status: http.StatusUnauthorized,
			wantErr: "401", wantWait: tokenRefusedWait, wantCalls: 1},
		{name: "a 403 out of rate limit", login: "a-writer", status: http.StatusForbidden, header: map[string]string{"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": reset},
			wantErr: "403", wantWait: 90 * time.Second, exact: true, wantCalls: 1},
		{name: "a 403 with retry-after", login: "a-writer", status: http.StatusForbidden, header: map[string]string{"Retry-After": "120"},
			wantErr: "403", wantWait: 120 * time.Second, wantCalls: 1},
		{name: "a 403 for a secondary rate limit named only by its message", login: "a-writer", status: http.StatusForbidden,
			header: map[string]string{"X-RateLimit-Remaining": "4321"}, body: `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`,
			wantErr: "403", wantWait: time.Minute, wantCalls: 1},
		{name: "a 429 naming no wait", login: "a-writer", status: http.StatusTooManyRequests, wantErr: "429", wantWait: time.Minute, wantCalls: 1},
		{name: "GitHub failing", login: "a-writer", status: http.StatusBadGateway, wantErr: "502", wantCalls: 1},
		{name: "the review App itself", login: "legion-reviewer[bot]", wantCalls: 0},
		{name: "a pull request the daemon does not record", login: "a-writer", number: 43, permission: "write", wantCalls: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if got, want := r.URL.Path, "/repos/acme/widgets/collaborators/"+tc.login+"/permission"; got != want {
					t.Errorf("GitHub was asked %s, want %s", got, want)
				}
				for name, value := range tc.header {
					w.Header().Set(name, value)
				}
				if tc.status != 0 {
					body := tc.body
					if body == "" {
						body = "refused"
					}
					http.Error(w, body, tc.status)
					return
				}
				answered := tc.answered
				if answered == "" {
					answered = tc.login
				}
				fmt.Fprintf(w, `{"permission":%q,"user":{"login":%q}}`, tc.permission, answered)
			}))
			defer server.Close()
			var logs bytes.Buffer
			w := reviewPermissionRuntime(pool, server.URL, slog.New(slog.NewTextHandler(&logs, nil)))
			w.now = func() time.Time { return start }
			number := tc.number
			if number == 0 {
				number = 42
			}

			got, err := w.reviewerCanWrite(context.Background(), intake.PullRequestReview{Repo: "acme/widgets", Number: number, State: "approved", Author: tc.login})
			switch {
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("%s's permission = %v, %v; want an error naming %s", tc.login, got, err, tc.wantErr)
			case tc.wantErr == "" && err != nil:
				t.Fatalf("%s's permission = %v, %v; want no error", tc.login, got, err)
			}
			var later *intake.RetryLater
			switch {
			case tc.wantWait == 0 && errors.As(err, &later):
				t.Fatalf("%s's permission = %v; want no wait named", tc.login, err)
			case tc.wantWait != 0 && !errors.As(err, &later):
				t.Fatalf("%s's permission = %v; want the %s wait GitHub named", tc.login, err, tc.wantWait)
			case tc.exact && later.After != tc.wantWait:
				t.Fatalf("%s's permission names a %s wait, want exactly %s", tc.login, later.After, tc.wantWait)
			case tc.wantWait != 0 && (later.After > tc.wantWait || later.After < tc.wantWait-5*time.Second):
				t.Fatalf("%s's permission names a %s wait, want %s", tc.login, later.After, tc.wantWait)
			}
			if got != tc.want {
				t.Errorf("%s can write = %v, want %v", tc.login, got, tc.want)
			}
			if got := int(calls.Load()); got != tc.wantCalls {
				t.Errorf("GitHub was asked %d times, want %d", got, tc.wantCalls)
			}
			if tc.wantLog != "" && !strings.Contains(logs.String(), tc.wantLog) {
				t.Errorf("logs = %s, want a line starting %s", logs.String(), tc.wantLog)
			}
			if strings.HasPrefix(tc.wantLog, "level=ERROR") && !strings.Contains(logs.String(), "installation_owner=acme") {
				t.Errorf("logs = %s, want the line to name the installation's owner", logs.String())
			}
		})
	}
}

func TestUnderOneAppForBothRolesOnlyAPersonsWriteAccessDecides(t *testing.T) {
	t.Parallel()
	pool := reviewPermissionPool(t)
	for _, tc := range []struct {
		name, login, kind string
		oneApp, want      bool
	}{
		{name: "a person, one App", login: "a-writer", kind: "User", oneApp: true, want: true},
		{name: "another App's bot, one App", login: "other-app[bot]", kind: "Bot", oneApp: true},
		{name: "an answer that names no type, one App", login: "a-writer", oneApp: true},
		{name: "another App's bot, two Apps", login: "other-app[bot]", kind: "Bot", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got, want := r.URL.Path, "/repos/acme/widgets/collaborators/"+tc.login+"/permission"; got != want {
					t.Errorf("GitHub was asked %s, want %s", got, want)
				}
				fmt.Fprintf(w, `{"permission":"write","user":{"login":%q,"type":%q}}`, tc.login, tc.kind)
			}))
			defer server.Close()
			w := reviewPermissionRuntime(pool, server.URL, quietLogger())
			w.oneApp = tc.oneApp
			got, err := w.reviewerCanWrite(context.Background(), intake.PullRequestReview{Repo: "acme/widgets", Number: 42, State: "approved", Author: tc.login})
			if err != nil || got != tc.want {
				t.Errorf("%s (type %q) can write = %v, %v; want %v", tc.login, tc.kind, got, err, tc.want)
			}
		})
	}
}

func TestA401ForTheReviewAppsTokenIsRetriedWithAFreshOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		minted   time.Duration
		wantWait time.Duration
		forgot   string
	}{
		{"a token older than the window is minted again", -time.Hour, tokenRefusedWait, "review acme"},
		{"a token moments old is tried again as it is", -time.Second, tokenAcceptWindow - time.Second, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := reviewPermissionPool(t)
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
					return
				}
				fmt.Fprint(w, `{"permission":"write","user":{"login":"a-writer"}}`)
			}))
			defer server.Close()
			w := reviewPermissionRuntime(pool, server.URL, quietLogger())
			tokens := &forgettingTokens{minted: time.Now().Add(tc.minted)}
			w.tokens, w.forget = tokens, tokens
			review := intake.PullRequestReview{Repo: "acme/widgets", Number: 42, State: "approved", Author: "a-writer"}
			_, err := w.reviewerCanWrite(context.Background(), review)
			var later *intake.RetryLater
			if !errors.As(err, &later) || later.After > tc.wantWait || later.After < tc.wantWait-time.Second {
				t.Fatalf("a 401 = %v, want a retry after about %s", err, tc.wantWait)
			}
			if tokens.forgot != tc.forgot {
				t.Fatalf("forgot %q, want %q", tokens.forgot, tc.forgot)
			}
			if left := w.rateLimitLeft(); left > 0 {
				t.Fatalf("a 401 held GitHub's rate limit for %s, want no hold", left)
			}
			if canWrite, err := w.reviewerCanWrite(context.Background(), review); err != nil || !canWrite {
				t.Fatalf("the retried review = %v, %v; want the writer's write access read again", canWrite, err)
			}
			if got := calls.Load(); got != 2 {
				t.Fatalf("GitHub was asked %d times, want twice: the 401 kept no answer", got)
			}
		})
	}
}

type forgettingTokens struct {
	outboxTokens
	minted time.Time
	forgot string
}

func (t *forgettingTokens) Token(ctx context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	lease, err := t.outboxTokens.Token(ctx, role, owner)
	lease.Minted = t.minted
	return lease, err
}

func (t *forgettingTokens) Forget(role appauth.AppRole, owner string) {
	t.forgot = string(role) + " " + owner
}

func TestAReviewersPermissionIsReadOncePerWindow(t *testing.T) {
	t.Parallel()
	pool := reviewPermissionPool(t)
	var mu sync.Mutex
	var limitFirst bool
	calls := 0
	reset := func(limit bool) {
		mu.Lock()
		defer mu.Unlock()
		limitFirst, calls = limit, 0
	}
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return calls
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		limited := limitFirst && calls == 1
		mu.Unlock()
		if limited {
			w.Header().Set("Retry-After", "1")
			http.Error(w, "rate limited", http.StatusForbidden)
			return
		}
		login := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/acme/widgets/collaborators/"), "/permission")
		permission := "write"
		if strings.Contains(login, "reader") {
			permission = "read"
		}
		fmt.Fprintf(w, `{"permission":%q,"user":{"login":%q}}`, permission, login)
	}))
	defer server.Close()
	review := func(author string) intake.PullRequestReview {
		return intake.PullRequestReview{Repo: "acme/widgets", Number: 42, State: "approved", Author: author}
	}
	read := func(t *testing.T, w *workflowRuntime, author string, want bool) {
		t.Helper()
		canWrite, err := w.reviewerCanWrite(context.Background(), review(author))
		if err != nil || canWrite != want {
			t.Fatalf("%s's permission = %v, %v; want %v and no error", author, canWrite, err, want)
		}
	}

	t.Run("no write access, within the window", func(t *testing.T) {
		reset(false)
		w := reviewPermissionRuntime(pool, server.URL, quietLogger())
		for _, author := range []string{"a-reader", "a-reader", "A-Reader"} {
			read(t, w, author, false)
		}
		if got := count(); got != 1 {
			t.Fatalf("GitHub was asked %d times for three reviews in one window, want once", got)
		}
	})
	t.Run("no write access, after the window", func(t *testing.T) {
		reset(false)
		w := reviewPermissionRuntime(pool, server.URL, quietLogger())
		w.permissionTTL = time.Millisecond
		for range 2 {
			read(t, w, "a-reader", false)
			latest := time.Now().Add(2 * w.permissionTTL)
			w.permissionsMu.Lock()
			until, kept := w.permissions[permissionKey{repository: "acme/widgets", login: "a-reader"}]
			w.permissionsMu.Unlock()
			if !kept || until.After(latest) {
				t.Fatalf("a-reader's kept answer ends at %s, want a window ending by %s", until, latest)
			}
			testwait.Eventually(t, "a-reader's kept answer to pass its window", func() bool { return noKeptPermissionStands(w) })
		}
		if got := count(); got != 2 {
			t.Fatalf("GitHub was asked %d times for two reviews a window apart, want twice", got)
		}
	})
	t.Run("write access is read every time", func(t *testing.T) {
		reset(false)
		w := reviewPermissionRuntime(pool, server.URL, quietLogger())
		for range 3 {
			read(t, w, "a-writer", true)
		}
		if got := count(); got != 3 {
			t.Fatalf("GitHub was asked %d times for three of a writer's reviews, want three: write access is never kept", got)
		}
	})
	t.Run("while the rate limit stands", func(t *testing.T) {
		reset(true)
		w := reviewPermissionRuntime(pool, server.URL, quietLogger())
		if _, err := w.reviewerCanWrite(context.Background(), review("a-writer")); err == nil {
			t.Fatal("a rate-limited read answered; want its error")
		}
		_, err := w.reviewerCanWrite(context.Background(), review("another-writer"))
		var later *intake.RetryLater
		if !errors.As(err, &later) || later.After <= 0 {
			t.Fatalf("a read while the limit stands = %v; want the wait left", err)
		}
		if got := count(); got != 1 {
			t.Fatalf("GitHub was asked %d times while its limit stood, want once: the limit itself", got)
		}
		latest := time.Now().Add(1100 * time.Millisecond)
		w.permissionsMu.Lock()
		until := w.limitedUntil
		w.permissionsMu.Unlock()
		if until.After(latest) {
			t.Fatalf("GitHub's rate limit ends at %s, want the one-second hold to end by %s", until, latest)
		}
		testwait.Until(t, "GitHub's rate limit to pass; the reading is when it ends", func() (time.Time, bool) {
			w.permissionsMu.Lock()
			defer w.permissionsMu.Unlock()
			return w.limitedUntil, !time.Now().Before(w.limitedUntil)
		})
		read(t, w, "a-writer", true)
		if got := count(); got != 2 {
			t.Fatalf("GitHub was asked %d times once the wait had passed, want twice", got)
		}
	})
}

func noKeptPermissionStands(w *workflowRuntime) bool {
	w.permissionsMu.Lock()
	defer w.permissionsMu.Unlock()
	now := time.Now()
	for _, until := range w.permissions {
		if now.Before(until) {
			return false
		}
	}
	return true
}

func TestAReviewMintThatFailsTransientlyHoldsTheLimitWithoutMintingAgain(t *testing.T) {
	t.Parallel()
	pool := reviewPermissionPool(t)
	tokens := &transientOnceTokens{}
	w := reviewPermissionRuntime(pool, "http://unused.invalid", quietLogger())
	w.tokens = tokens

	review := func(author string) intake.PullRequestReview {
		return intake.PullRequestReview{Repo: "acme/widgets", Number: 42, State: "approved", Author: author}
	}

	_, err := w.reviewerCanWrite(context.Background(), review("a-writer"))
	var later *intake.RetryLater
	if !errors.As(err, &later) || later.After != time.Minute {
		t.Fatalf("a transient mint failure = %v; want a one-minute RetryLater", err)
	}
	if left := w.rateLimitLeft(); left <= 0 {
		t.Fatalf("rate limit left = %v after a transient mint failure; want the hold set", left)
	}

	_, err = w.reviewerCanWrite(context.Background(), review("another-writer"))
	if !errors.As(err, &later) || later.After <= 0 {
		t.Fatalf("a review inside the hold = %v; want a RetryLater naming the wait left", err)
	}
	if tokens.calls != 1 {
		t.Fatalf("the review App was minted %d times while the hold stood, want once", tokens.calls)
	}
}

func TestAPendingGrantForOneOwnerHoldsNoOtherOwnersPermissionRead(t *testing.T) {
	t.Parallel()
	pool := reviewPermissionPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-209", Repo: "beta/gadgets", DefaultBranch: "main", GitHubRepo: "beta/gadgets", Project: "LEGION", Tree: "LEGION-209", Title: "Workflow", Phase: phase.Reviewing, Generation: 1, Status: "needs_review"})
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(context.Background(), tx, record.PullRequest{Issue: "LEGION-209", Repo: "beta/gadgets", Number: 7, Branch: "legion/LEGION-209", HeadSHA: "head", State: record.PullRequestOpen})
	}); err != nil {
		t.Fatalf("put the second pull request: %v", err)
	}
	var permissionReads []string
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			fmt.Fprint(w, `{"data":{"viewer":{"login":"legion-reviewer[bot]"}}}`)
		case r.URL.Path == "/apps/legion-reviewer":
			fmt.Fprint(w, `{"id":67890,"slug":"legion-reviewer"}`)
		case r.URL.Path == "/users/legion-reviewer[bot]":
			fmt.Fprint(w, `{"id":271566630}`)
		case strings.HasPrefix(r.URL.Path, "/repos/") && strings.HasSuffix(r.URL.Path, "/permission"):
			permissionReads = append(permissionReads, r.URL.Path)
			parts := strings.Split(r.URL.Path, "/")
			login := parts[len(parts)-2]
			fmt.Fprintf(w, `{"permission":"write","user":{"login":%q}}`, login)
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusInternalServerError)
		}
	}))
	defer server.Close()
	for _, tc := range []struct{ name, pending string }{
		{name: "refused REQUEST_PENDING", pending: `echo "agent-secrets: a request for one or more of these secrets is already pending: request 0123abcd is still pending (REQUEST_PENDING)" >&2; exit 1`},
		{name: "exit 75", pending: `echo "agent-secrets: still waiting for approval" >&2; exit 75`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			permissionReads = nil
			mu.Unlock()
			command := fmt.Sprintf(`case "$%s" in
  acme) %s ;;
  beta) printf '{"installations":{"beta":{"installation_id":2,"token":"ghs_beta","expires_at":"%s"}}}' ;;
  *) echo "agent-secrets: no agent secret has this name (UNKNOWN_SECRET)" >&2; exit 1 ;;
esac`, appauth.TokenCommandOwner, tc.pending, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
			tokens := appauth.New(config.GitHubApps{Review: config.GitHubApp{AppID: "67890", TokenCommand: command}},
				appauth.Options{BaseURL: server.URL, Stderr: &bytes.Buffer{}})
			defer tokens.Close()
			w := reviewPermissionRuntime(pool, server.URL, quietLogger())
			w.tokens = tokens

			_, err := w.reviewerCanWrite(context.Background(), intake.PullRequestReview{Repo: "acme/widgets", Number: 42, State: "approved", Author: "a-writer"})
			var later *intake.RetryLater
			if !errors.As(err, &later) || later.After != time.Minute {
				t.Fatalf("a review on the owner whose grant waits = %v; want a one-minute RetryLater", err)
			}
			if left := w.rateLimitLeft(); left > 0 {
				t.Fatalf("the waiting grant held GitHub's rate limit for %s; want no hold, since GitHub refused nothing", left)
			}
			canWrite, err := w.reviewerCanWrite(context.Background(), intake.PullRequestReview{Repo: "beta/gadgets", Number: 7, State: "approved", Author: "b-writer"})
			if err != nil || !canWrite {
				t.Fatalf("a review on another owner while the first owner's grant waits = %v, %v; want it read at once: write access, no error", canWrite, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if want := []string{"/repos/beta/gadgets/collaborators/b-writer/permission"}; !slices.Equal(permissionReads, want) {
				t.Fatalf("permission reads = %q, want %q", permissionReads, want)
			}
		})
	}
}

func TestAReviewOnAnOwnerTheReviewAppIsNotInstalledOnDecidesNothing(t *testing.T) {
	t.Parallel()
	pool := reviewPermissionPool(t)
	var logged syncBuffer
	w := reviewPermissionRuntime(pool, "http://unused.invalid", slog.New(slog.NewJSONHandler(&logged, nil)))
	tokens := &notInstalledTokens{}
	w.tokens = tokens
	review := intake.PullRequestReview{Repo: "acme/widgets", Number: 42, State: "approved", Author: "a-writer", Body: "delivered body"}
	for range 2 {
		canWrite, err := w.reviewerCanWrite(context.Background(), review)
		if err != nil || canWrite {
			t.Fatalf("a review on an owner with no review App = %v, %v; want no write access and no error", canWrite, err)
		}
	}
	if tokens.calls != 1 {
		t.Fatalf("the review App was minted %d times for one author inside the permission window, want once", tokens.calls)
	}
	if !strings.Contains(logged.String(), `"installation_owner":"acme"`) || !strings.Contains(logged.String(), `"level":"ERROR"`) {
		t.Fatalf("log = %s, want an error naming the owner the review App is not installed on", logged.String())
	}
}

type notInstalledTokens struct{ calls int }

func (t *notInstalledTokens) Token(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	t.calls++
	return appauth.Lease{}, fmt.Errorf("%w: %s not installed on %s", appauth.ErrNotInstalled, role, owner)
}

func (t *notInstalledTokens) ReadToken(_ context.Context, role appauth.AppRole, owner string) (appauth.Lease, error) {
	t.calls++
	return appauth.Lease{}, fmt.Errorf("%w: %s not installed on %s", appauth.ErrNotInstalled, role, owner)
}

type transientOnceTokens struct{ calls int }

func (t *transientOnceTokens) Token(context.Context, appauth.AppRole, string) (appauth.Lease, error) {
	t.calls++
	if t.calls == 1 {
		return appauth.Lease{}, &appauth.TransientError{Err: errors.New("mint refused: GitHub's rate limit")}
	}
	return appauth.Lease{Token: "token", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (t *transientOnceTokens) ReadToken(ctx context.Context, role appauth.AppRole, _ string) (appauth.Lease, error) {
	lease, err := t.Token(ctx, role, "")
	lease.Token += "-read"
	return lease, err
}

func reviewPermissionPool(t *testing.T) *store.Pool {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Reviewing, Generation: 1, Status: "needs_review"})
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(context.Background(), tx, record.PullRequest{Issue: "LEGION-208", Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head", State: record.PullRequestOpen})
	}); err != nil {
		t.Fatalf("put the pull request: %v", err)
	}
	return pool
}

func reviewPermissionRuntime(pool *store.Pool, githubAPI string, log *slog.Logger) *workflowRuntime {
	return reviewPermissionRuntimeRenamed(pool, githubAPI, log, ghrepo.Renames{})
}

func reviewPermissionRuntimeRenamed(pool *store.Pool, githubAPI string, log *slog.Logger, renames ghrepo.Renames) *workflowRuntime {
	tokens := &forgettingTokens{}
	return &workflowRuntime{pool: pool, records: projectRecords{Store: record.NewStore(), project: "LEGION"}, tokens: tokens, forget: tokens,
		githubAPI: githubAPI, log: log, reviewAppLogin: "legion-reviewer[bot]", repositories: newRepositories("LEGION", renames)}
}

func TestAReviewNamingARenamedRepositoryReadsThePermissionOfTheRecordedPullRequest(t *testing.T) {
	t.Parallel()
	pool := reviewPermissionPool(t)
	for _, tc := range []struct {
		name    string
		renames ghrepo.Renames
		asked   []string
		want    bool
	}{
		{name: "the pair configured", renames: ghrepo.MustRenames(renamedWidgets), want: true,
			asked: []string{"/repos/cybermonklabs/widgets/collaborators/a-writer/permission"}},
		{name: "no pair configured", renames: ghrepo.Renames{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var asked []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				asked = append(asked, r.URL.Path)
				mu.Unlock()
				fmt.Fprint(w, `{"permission":"write","user":{"login":"a-writer"}}`)
			}))
			defer server.Close()
			w := reviewPermissionRuntimeRenamed(pool, server.URL, quietLogger(), tc.renames)
			review := intake.PullRequestReview{Repo: "cybermonklabs/widgets", Number: 42, State: "approved", Author: "a-writer"}
			got, err := w.reviewerCanWrite(context.Background(), review)
			if err != nil {
				t.Fatalf("a-writer's permission on the renamed repository: %v", err)
			}
			if got != tc.want {
				t.Errorf("a-writer can write = %v, want %v", got, tc.want)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(asked, tc.asked) {
				t.Errorf("GitHub was asked %q, want %q", asked, tc.asked)
			}
		})
	}
}

func reviewPermissionTransferredPool(t *testing.T) *store.Pool {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Project: "LEGION", Tree: "LEGION-209", Title: "Workflow", Phase: phase.Reviewing, Generation: 1, Status: "needs_review"})
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(context.Background(), tx, record.PullRequest{Issue: "LEGION-209", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-209", HeadSHA: "head", State: record.PullRequestOpen})
	}); err != nil {
		t.Fatalf("put the pull request: %v", err)
	}
	return pool
}

func TestAReviewPublishedBeforeATransferIsReadOnTheRepositoryGitHubHoldsItUnderNow(t *testing.T) {
	t.Parallel()
	pool := reviewPermissionTransferredPool(t)
	review := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 7, State: "approved", CommitID: "head"}
	for _, caller := range []struct {
		name    string
		asked   string
		answers string
		read    func(t *testing.T, w *workflowRuntime) error
	}{
		{
			name:    "a person's review, whose permission decides the round",
			asked:   "/repos/cybermonklabs/legion/collaborators/a-writer/permission",
			answers: `{"permission":"write","user":{"login":"a-writer"}}`,
			read: func(t *testing.T, w *workflowRuntime) error {
				t.Helper()
				author := review
				author.Author = "a-writer"
				canWrite, err := w.reviewerCanWrite(context.Background(), author)
				if err != nil {
					return err
				}
				if !canWrite {
					t.Errorf("a-writer can write = false, want true: GitHub gives write access on the repository it holds the review's under now")
				}
				return nil
			},
		},
	} {
		t.Run(caller.name, func(t *testing.T) {
			for _, tc := range []struct {
				name    string
				renames ghrepo.Renames
				asked   []string
				refused string
			}{
				{name: "the pair configured", renames: transferredLegion, asked: []string{caller.asked}},
				{name: "no pair configured", renames: ghrepo.Renames{},
					refused: "mint the review App token for sjawhar/legion: no installation of the review App on sjawhar covers the repository"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					var mu sync.Mutex
					var asked []string
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						mu.Lock()
						asked = append(asked, r.URL.Path)
						mu.Unlock()
						if r.URL.Path != caller.asked {
							w.WriteHeader(http.StatusNotFound)
							fmt.Fprint(w, `{"message":"Not Found"}`)
							return
						}
						fmt.Fprint(w, caller.answers)
					}))
					defer server.Close()
					w := reviewPermissionRuntimeRenamed(pool, server.URL, quietLogger(), tc.renames)
					w.repositories.fill(ghrepo.MustParse("cybermonklabs/legion"))
					w.tokens = servedOwnerTokens{owner: "cybermonklabs"}
					err := caller.read(t, w)
					switch {
					case tc.refused == "" && err != nil:
						t.Fatalf("the read of the review on %s: %v", review.Repo, err)
					case tc.refused != "" && (err == nil || err.Error() != tc.refused):
						t.Fatalf("the read of the review on %s = %v, want it refused with %q", review.Repo, err, tc.refused)
					}
					mu.Lock()
					defer mu.Unlock()
					if !slices.Equal(asked, tc.asked) {
						t.Errorf("GitHub was asked %q, want %q", asked, tc.asked)
					}
				})
			}
		})
	}
}
