package daemon

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubrest"
	stepplan "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func roleHeadReads(github *roleFileGitHub, branch string) int {
	count := 0
	for _, read := range github.branchReads() {
		if read == branch {
			count++
		}
	}
	return count
}

func TestARateLimitedRoleHeadIsHeldForGitHubsWholeWait(t *testing.T) {
	t.Parallel()
	const text = "Use the repository's test commands.\n"
	const step = 30 * time.Second
	limited := `{"message":"API rate limit exceeded for installation ID 7."}`
	for _, tc := range []struct {
		name    string
		status  int
		headers func() http.Header
		body    string
		wait    time.Duration
		exact   bool
	}{
		{name: "a 403 with Retry-After: 3600", status: http.StatusForbidden,
			headers: func() http.Header { return http.Header{"Retry-After": {"3600"}} }, body: secondaryLimitBody, wait: time.Hour, exact: true},
		{name: "a 403 with Retry-After past a day", status: http.StatusForbidden,
			headers: func() http.Header { return http.Header{"Retry-After": {"172800"}} }, body: secondaryLimitBody, wait: 24 * time.Hour, exact: true},
		{name: "a 403 with no requests left until a reset 45 minutes away", status: http.StatusForbidden,
			headers: func() http.Header {
				return http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(time.Now().Add(45*time.Minute).Unix(), 10)}}
			}, body: limited, wait: 45 * time.Minute},
		{name: "a 403 with no requests left until a reset 3 hours away", status: http.StatusForbidden,
			headers: func() http.Header {
				return http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(time.Now().Add(3*time.Hour).Unix(), 10)}}
			}, body: limited, wait: time.Hour, exact: true},
		{name: "a 429 naming no time", status: http.StatusTooManyRequests, body: secondaryLimitBody, wait: time.Minute, exact: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := newRoleFileGitHub(t, map[string]string{"/repos/acme/widgets/contents/.legion/roles/tester.md": text})
			files := newTestRoleFiles(github, nil, &bytes.Buffer{})
			now := time.Now()
			files.now = func() time.Time { return now }
			widgets := ghrepo.MustParse("acme/widgets")
			launch := func(at time.Duration) {
				t.Helper()
				if role, err := files.read(t.Context(), widgets, "main", claim.RoleTester); err != nil || role.Text != text {
					t.Fatalf("launch at +%s = %q, %v; want the kept %q", at, role.Text, err, text)
				}
			}
			launch(0)
			now = now.Add(30 * time.Minute)
			start := now
			github.refuseHeads(tc.status, tc.headers, tc.body)
			for at := time.Duration(0); at < tc.wait; at += step {
				now = start.Add(at)
				launch(at)
				if got := roleHeadReads(github, "main") - 1; got != 1 {
					t.Fatalf("launches 30 s apart up to +%s of a wait of %s brought the head reads during the limit to %d, want 1", at, tc.wait, got)
				}
			}
			_, err := files.read(t.Context(), widgets, "main", claim.RoleImplementer)
			var refused *githubrest.Answer
			if !errors.As(err, &refused) || refused.Status != tc.status {
				t.Fatalf("a launch with no earlier copy inside the wait = %v, want GitHub's %d", err, tc.status)
			}
			if until := start.Add(tc.wait).UTC().Format(time.RFC3339); tc.exact && !strings.Contains(err.Error(), until) {
				t.Errorf("the held refusal = %q, want it to name %s, when the wait ends", err, until)
			}
			now = start.Add(tc.wait)
			launch(tc.wait)
			if got := roleHeadReads(github, "main") - 1; got != 2 {
				t.Fatalf("the launch at the end of a wait of %s brought the head reads during the limit to %d, want 2", tc.wait, got)
			}
			if reads := github.contentsReads(); len(reads) != 1 {
				t.Fatalf("GitHub was asked for a role file %d times, want once before the limit: %+v", len(reads), reads)
			}
		})
	}
}

func TestConcurrentLaunchesDuringARateLimitShareOneRoleHeadRead(t *testing.T) {
	t.Parallel()
	const text = "Use the repository's test commands.\n"
	const launches = 16
	github := newRoleFileGitHub(t, map[string]string{"/repos/acme/widgets/contents/.legion/roles/tester.md": text})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	start := time.Now()
	var clock, nowCalls atomic.Int64
	files.now = func() time.Time {
		nowCalls.Add(1)
		return start.Add(time.Duration(clock.Load()))
	}
	widgets := ghrepo.MustParse("acme/widgets")
	if role, err := files.read(t.Context(), widgets, "main", claim.RoleTester); err != nil || role.Text != text {
		t.Fatalf("the first launch = %q, %v; want %q", role.Text, err, text)
	}
	clock.Store(int64(30 * time.Minute))
	github.refuseHeads(http.StatusForbidden, func() http.Header { return http.Header{"Retry-After": {"600"}} }, secondaryLimitBody)

	type result struct {
		role claim.Role
		text string
		err  error
	}
	check := func(phase string, end time.Time, results []result) {
		t.Helper()
		for _, got := range results {
			switch got.role {
			case claim.RoleTester:
				if got.err != nil || got.text != text {
					t.Errorf("%s: a tester launch = %q, %v; want the kept %q", phase, got.text, got.err, text)
				}
			default:
				var refused *githubrest.Answer
				if !errors.As(got.err, &refused) || refused.Status != http.StatusForbidden || !strings.Contains(got.err.Error(), end.UTC().Format(time.RFC3339)) {
					t.Errorf("%s: an implementer launch with no earlier copy = %q, %v; want GitHub's 403 held until %s", phase, got.text, got.err, end.UTC().Format(time.RFC3339))
				}
			}
		}
	}
	burst := func(releaseInFlight func()) []result {
		var wg sync.WaitGroup
		out := make(chan result, 2*launches)
		base := nowCalls.Load()
		for _, role := range []claim.Role{claim.RoleTester, claim.RoleImplementer} {
			for range launches {
				wg.Add(1)
				go func() {
					defer wg.Done()
					got, err := files.read(context.Background(), widgets, "main", role)
					out <- result{role, got.Text, err}
				}()
			}
		}
		if releaseInFlight != nil {
			deadline := time.Now().Add(20 * time.Second)
			for nowCalls.Load() < base+2*launches && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if got := nowCalls.Load() - base; got < 2*launches {
				t.Errorf("only %d of %d launches reached the head while its read was in flight", got, 2*launches)
			}
			files.mu.Lock()
			loading := files.heads[files.branchKey(widgets, "main")]
			stillLoading := loading != nil && loading.expires.IsZero()
			files.mu.Unlock()
			if !stillLoading {
				t.Errorf("the launches reached the head after its read in flight ended")
			}
			releaseInFlight()
		}
		testwait.Returns(t, "the burst of launches", wg.Wait)
		close(out)
		var results []result
		for got := range out {
			results = append(results, got)
		}
		return results
	}

	inFlight, release := make(chan struct{}), make(chan struct{})
	releaseInFlight := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseInFlight)
	github.mu.Lock()
	github.duringHeadRead = func() {
		close(inFlight)
		<-release
	}
	github.mu.Unlock()
	first := make(chan result, 1)
	go func() {
		got, err := files.read(context.Background(), widgets, "main", claim.RoleTester)
		first <- result{claim.RoleTester, got.Text, err}
	}()
	testwait.Receive(t, "the first launch's head read in flight", inFlight)
	waiting := burst(releaseInFlight)
	heldUntil := start.Add(40 * time.Minute)
	check("waiting on the read in flight", heldUntil, append(waiting, testwait.Receive(t, "the first launch's answer", first)))
	if got := roleHeadReads(github, "main") - 1; got != 1 {
		t.Fatalf("%d launches during one head read in flight brought the head reads during the limit to %d, want 1", 2*launches+1, got)
	}

	clock.Store(int64(35 * time.Minute))
	check("held", heldUntil, burst(nil))
	if got := roleHeadReads(github, "main") - 1; got != 1 {
		t.Fatalf("%d concurrent launches inside the hold brought the head reads during the limit to %d, want 1", 2*launches, got)
	}

	clock.Store(int64(40 * time.Minute))
	check("at the end of the hold", start.Add(50*time.Minute), burst(nil))
	if got := roleHeadReads(github, "main") - 1; got != 2 {
		t.Fatalf("%d concurrent launches at the end of the hold brought the head reads during the limit to %d, want 2", 2*launches, got)
	}
	for _, read := range github.contentsReads() {
		if read.ref != mainHead {
			t.Errorf("a role file read asked %+v, want ref %s", read, mainHead)
		}
	}
	if reads := github.contentsReads(); len(reads) != 1 {
		t.Fatalf("GitHub was asked for a role file %d times, want once before the limit: %+v", len(reads), reads)
	}
}

func TestListingsAndTheControllerReadNoRoleFileAtAnEmptyRefDuringARateLimit(t *testing.T) {
	t.Parallel()
	const dir = "/repos/acme/widgets/contents/.legion/roles"
	const tester = "Use the repository's test commands.\n"
	const controller = "# Controller rules\n"
	github := newRoleFileGitHub(t, map[string]string{
		dir:                    `[{"name":"fuzzer.md","type":"file","size":31}]`,
		dir + "/fuzzer.md":     "---\ntype: testing\n---\n# Fuzzer\n",
		dir + "/tester.md":     tester,
		dir + "/controller.md": controller,
	})
	files := newTestRoleFiles(github, func(context.Context, string) (string, error) { return "acme/widgets", nil }, &bytes.Buffer{})
	now := time.Now()
	files.now = func() time.Time { return now }
	widgets := ghrepo.MustParse("acme/widgets")
	ctx := t.Context()
	wantRoles := []stepplan.PlanRole{{Name: "fuzzer", Type: stepplan.TypeTesting, Prompt: "# Fuzzer\n"}}
	launch := func(at time.Duration) {
		t.Helper()
		if got, err := files.definedRoles(ctx, widgets, "main"); err != nil || !reflect.DeepEqual(got, wantRoles) {
			t.Fatalf("definedRoles at +%s = %+v, %v; want %+v", at, got, err, wantRoles)
		}
		if role, err := files.read(ctx, widgets, "main", claim.RoleTester); err != nil || role.Text != tester {
			t.Fatalf("the tester's launch at +%s = %q, %v; want %q", at, role.Text, err, tester)
		}
		if role, err := files.controller(ctx); err != nil || role.Text != controller {
			t.Fatalf("the controller's launch at +%s = %q, %v; want %q", at, role.Text, err, controller)
		}
	}
	launch(-30 * time.Minute)
	if defined, _, err := files.definitions(ctx, widgets, "main", []string{"fuzzer"}); err != nil || !reflect.DeepEqual(defined, wantRoles) {
		t.Fatalf("definitions before the limit = %+v, %v; want %+v", defined, err, wantRoles)
	}
	warmContents := len(github.contentsReads())
	warmCharged, warmTotal := github.requests()
	now = now.Add(30 * time.Minute)
	start := now
	github.refuseHeads(http.StatusForbidden, func() http.Header { return http.Header{"Retry-After": {"600"}} }, secondaryLimitBody)
	for at := time.Duration(0); at < 10*time.Minute; at += 30 * time.Second {
		now = start.Add(at)
		launch(at)
		_, _, err := files.definitions(ctx, widgets, "main", []string{"fuzzer"})
		var refused *githubrest.Answer
		if !errors.As(err, &refused) || refused.Status != http.StatusForbidden {
			t.Fatalf("definitions at +%s = %v; want GitHub's 403", at, err)
		}
	}
	charged, total := github.requests()
	t.Logf("10 minutes of launches 30 s apart, each listing, reading the tester's and the controller's files and asking definitions, inside one Retry-After: %d charged and %d total GitHub requests; head reads: main %d, trunk %d",
		charged-warmCharged, total-warmTotal, roleHeadReads(github, "main")-1, roleHeadReads(github, "trunk")-1)
	if main, trunk := roleHeadReads(github, "main")-1, roleHeadReads(github, "trunk")-1; main != 1 || trunk != 1 {
		t.Fatalf("launches inside one Retry-After brought the head reads during the limit to main %d and trunk %d, want 1 each", main, trunk)
	}
	if reads := github.contentsReads(); len(reads) != warmContents {
		t.Fatalf("launches inside one Retry-After asked GitHub for %d more contents reads, want none: %+v", len(reads)-warmContents, reads[warmContents:])
	}
	for _, read := range github.contentsReads() {
		if read.ref == "" {
			t.Errorf("a contents read asked %+v with no ref", read)
		}
	}
	now = start.Add(10 * time.Minute)
	launch(10 * time.Minute)
	if main, trunk := roleHeadReads(github, "main")-1, roleHeadReads(github, "trunk")-1; main != 2 || trunk != 2 {
		t.Fatalf("the launch at the end of the Retry-After brought the head reads during the limit to main %d and trunk %d, want 2 each", main, trunk)
	}
}

func TestARoleHeadHoldEndsIntoWhatGitHubAnswersNext(t *testing.T) {
	t.Parallel()
	const path = "/repos/acme/widgets/contents/.legion/roles/tester.md"
	github := newRoleFileGitHub(t, map[string]string{path + "@" + mainHead: "Rules before the merge.\n", path + "@" + movedHead: "Rules after the merge.\n"})
	files := newTestRoleFiles(github, nil, &bytes.Buffer{})
	now := time.Now()
	files.now = func() time.Time { return now }
	widgets := ghrepo.MustParse("acme/widgets")
	launch := func(want string) {
		t.Helper()
		if role, err := files.read(t.Context(), widgets, "main", claim.RoleTester); err != nil || role.Text != want {
			t.Fatalf("launch = %q, %v; want %q", role.Text, err, want)
		}
	}
	launch("Rules before the merge.\n")
	now = now.Add(30 * time.Minute)
	start := now
	for _, step := range []struct {
		at     time.Duration
		answer func()
		want   string
		heads  int
	}{
		{at: 0, answer: func() {
			github.refuseHeads(http.StatusForbidden, func() http.Header { return http.Header{"Retry-After": {"60"}} }, secondaryLimitBody)
		}, want: "Rules before the merge.\n", heads: 1},
		{at: 30 * time.Second, want: "Rules before the merge.\n", heads: 1},
		{at: 60 * time.Second, answer: func() { github.refuseHeads(http.StatusBadGateway, nil, "") }, want: "Rules before the merge.\n", heads: 2},
		{at: 60 * time.Second, want: "Rules before the merge.\n", heads: 3},
		{at: 90 * time.Second, want: "Rules before the merge.\n", heads: 4},
		{at: 120 * time.Second, answer: func() {
			github.refuseHeads(http.StatusForbidden, func() http.Header { return http.Header{"X-Ratelimit-Remaining": {"4999"}} },
				`{"message":"Resource not accessible by integration"}`)
		}, want: "Rules before the merge.\n", heads: 5},
		{at: 120 * time.Second, want: "Rules before the merge.\n", heads: 6},
		{at: 150 * time.Second, want: "Rules before the merge.\n", heads: 7},
		{at: 180 * time.Second, answer: func() {
			github.refuseHeads(http.StatusTooManyRequests, func() http.Header { return http.Header{"Retry-After": {"120"}} }, secondaryLimitBody)
		}, want: "Rules before the merge.\n", heads: 8},
		{at: 180 * time.Second, want: "Rules before the merge.\n", heads: 8},
		{at: 210 * time.Second, want: "Rules before the merge.\n", heads: 8},
		{at: 270 * time.Second, answer: func() { github.answer(http.StatusOK); github.moveBranch("main", movedHead) }, want: "Rules before the merge.\n", heads: 8},
		{at: 300 * time.Second, want: "Rules after the merge.\n", heads: 9},
		{at: 330 * time.Second, want: "Rules after the merge.\n", heads: 9},
	} {
		now = start.Add(step.at)
		if step.answer != nil {
			step.answer()
		}
		launch(step.want)
		if got := roleHeadReads(github, "main") - 1; got != step.heads {
			t.Fatalf("the launch at +%s brought the head reads since the first refusal to %d, want %d", step.at, got, step.heads)
		}
	}
	var refs []string
	for _, read := range github.contentsReads() {
		refs = append(refs, read.ref)
	}
	if want := []string{mainHead, movedHead}; !reflect.DeepEqual(refs, want) {
		t.Fatalf("the role file was read at %v, want %v", refs, want)
	}
}
