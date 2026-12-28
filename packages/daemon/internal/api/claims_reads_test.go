package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

const pagedListSeed = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
	values ('LEGION-2500', 'LEGION-2500', 'legion', 'finished issue 2500', 'done', 0, 'done', 'z', 0);
insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak)
select format('legion-legion-legion-%s-implementer', 1000 + n), 'legion', 'LEGION-' || (1000 + n), 'LEGION-' || (1000 + n),
	'implementer', 0, '', '', case n when 1500 then 'queued' when 1600 then 'failed' else 'idle' end, 0, 0, 0, 0
from generate_series(1, 2498) as n;
insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
	('legion-legion-legion-9-a-c', 'legion', 'LEGION-9', 'LEGION-9', 'implementer', 0, '', '', 'idle', 0, 0, 0, 0),
	('legion-legion-legion-9-ab', 'legion', 'LEGION-9', 'LEGION-9', 'implementer', 0, '', '', 'idle', 0, 0, 0, 0);
insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak)
select format('legion-other-other-%s-implementer', n), 'other', 'OTHER-' || n, 'OTHER-' || n, 'implementer', 0, '', '',
	'idle', 0, 0, 0, 0 from generate_series(1, 3000) as n;
analyze claims`

func seedClaims(t *testing.T, h *harness, seeds ...string) {
	t.Helper()
	for _, seed := range seeds {
		if _, err := h.store.Pool().Exec(h.ctx, seed); err != nil {
			t.Fatalf("seed the claims: %v", err)
		}
	}
}

func listClaims(t *testing.T, h *harness, query string) OperatorClaims {
	t.Helper()
	recorder := h.operator(http.MethodGet, "/legion/v1/operator/claims"+query, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET the claims%s = %d; body %s", query, recorder.Code, recorder.Body)
	}
	var list OperatorClaims
	if err := json.Unmarshal(recorder.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	return list
}

func operatorTokens(list OperatorClaims) []claim.Token {
	tokens := make([]claim.Token, 0, len(list.Claims))
	for _, c := range list.Claims {
		tokens = append(tokens, c.Token)
	}
	return tokens
}

type claimsReadLog struct {
	Supervisor
	mu    sync.Mutex
	reads []string
}

func (l *claimsReadLog) note(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reads = append(l.reads, fmt.Sprintf(format, args...))
}

func (l *claimsReadLog) taken() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	reads := l.reads
	l.reads = nil
	return reads
}

func (l *claimsReadLog) ShownClaims(ctx context.Context) ([]supervise.Claim, error) {
	l.note("ShownClaims()")
	return l.Supervisor.ShownClaims(ctx)
}

func (l *claimsReadLog) ShownClaimsPage(ctx context.Context, after claim.Token, limit int) ([]supervise.Claim, bool, error) {
	l.note("ShownClaimsPage(%s, %d)", after, limit)
	return l.Supervisor.ShownClaimsPage(ctx, after, limit)
}

func (l *claimsReadLog) ClaimOfProject(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	l.note("ClaimOfProject(%s)", token)
	return l.Supervisor.ClaimOfProject(ctx, token)
}

func (l *claimsReadLog) IssueClaims(ctx context.Context, issue string) ([]supervise.Claim, error) {
	l.note("IssueClaims(%s)", issue)
	return l.Supervisor.IssueClaims(ctx, issue)
}

func (l *claimsReadLog) TreeLiveClaims(ctx context.Context, tree string) ([]supervise.Claim, error) {
	l.note("TreeLiveClaims(%s)", tree)
	return l.Supervisor.TreeLiveClaims(ctx, tree)
}

func (l *claimsReadLog) GrantClaim(ctx context.Context, issue, tree, session string) (supervise.Claim, bool, error) {
	l.note("GrantClaim(%s, %s, %s)", issue, tree, session)
	return l.Supervisor.GrantClaim(ctx, issue, tree, session)
}

func (l *claimsReadLog) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	l.note("ReadClaim(%s)", token)
	return l.Supervisor.ReadClaim(ctx, token)
}

func operatorOptions(h *harness) Options {
	return Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime,
		Trees: h.store,
	}
}

func readLogged(h *harness, options Options) *claimsReadLog {
	reads := &claimsReadLog{Supervisor: h.supervisor}
	options.Supervisor = reads
	h.handler = NewServer("127.0.0.1", 8437, options).Handler
	return reads
}

func TestTheOperatorClaimsRouteAnswersAPage(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	reads := readLogged(h, operatorOptions(h))
	seedClaims(t, h, pagedListSeed)
	whole := operatorTokens(listClaims(t, h, ""))
	if len(whole) != 2499 || !slices.IsSorted(whole) {
		t.Fatalf("unpaged list has %d claims; want 2499 in token byte order", len(whole))
	}
	if slices.Contains(whole, "legion-legion-legion-2500-implementer") ||
		!slices.Contains(whole, "legion-legion-legion-2600-implementer") {
		t.Fatal("unpaged list must omit the over claim and show the failed claim")
	}
	reads.taken()

	checkPages := func(t *testing.T, limit int) {
		t.Helper()
		pages := (len(whole) + limit - 1) / limit
		afters := make([]claim.Token, pages)
		for page := 1; page < pages; page++ {
			afters[page] = whole[page*limit-1]
		}
		answered := make([][]claim.Token, pages)
		var failed atomic.Bool
		work := make(chan int)
		var workers sync.WaitGroup
		for range min(pageWorkers, pages) {
			workers.Go(func() {
				for page := range work {
					if failed.Load() {
						continue
					}
					if err := checkPage(h, limit, afters[page], whole, page, answered); err != nil {
						failed.Store(true)
						t.Error(err)
					}
				}
			})
		}
		for page := range pages {
			work <- page
		}
		close(work)
		workers.Wait()
		if t.Failed() {
			t.FailNow()
		}
		if walked := slices.Concat(answered...); !slices.Equal(walked, whole) {
			t.Fatalf("limit %d: the pages end to end hold %d claims, want the %d of the unpaged list in its order", limit, len(walked), len(whole))
		}
		want := make([]string, pages)
		for page, after := range afters {
			want[page] = fmt.Sprintf("ShownClaimsPage(%s, %d)", after, limit)
		}
		got := reads.taken()
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("limit %d's %d pages made the claims reads %q, want one ShownClaimsPage at each page's cursor", limit, pages, got)
		}
	}
	t.Run("full traversal at the maximum limit", func(t *testing.T) {
		checkPages(t, 1000)
	})
	t.Run("one claim per page", func(t *testing.T) {
		checkPages(t, 1)
	})
}

const pageWorkers = 8

// checkPage reads the page at index page through the route, at limit and after the cursor after,
// and checks that it holds the claims of whole at its positions and names the next page's cursor.
// It returns its finding rather than failing the test, as it runs beside the walk's other pages.
func checkPage(h *harness, limit int, after claim.Token, whole []claim.Token, page int, answered [][]claim.Token) error {
	query := fmt.Sprintf("?limit=%d", limit)
	if after != "" {
		query += "&after=" + string(after)
	}
	recorder := h.requestUnsettled(http.MethodGet, "/legion/v1/operator/claims"+query, nil, http.Header{"Authorization": {"Bearer " + testOperatorToken}})
	if recorder.Code != http.StatusOK {
		return fmt.Errorf("GET the claims%s = %d; body %s", query, recorder.Code, recorder.Body)
	}
	var list OperatorClaims
	if err := json.Unmarshal(recorder.Body.Bytes(), &list); err != nil {
		return err
	}
	offset := page * limit
	end := min(offset+limit, len(whole))
	got := operatorTokens(list)
	if !slices.Equal(got, whole[offset:end]) {
		return fmt.Errorf("limit %d after %q: got %d claims, want the ordered claims at positions %d through %d", limit, after, len(got), offset, end-1)
	}
	next := ""
	if end < len(whole) {
		next = string(whole[end-1])
	}
	if list.Next != next {
		return fmt.Errorf("limit %d after %q: next = %q, want %q", limit, after, list.Next, next)
	}
	answered[page] = got
	return nil
}

func TestTheOperatorClaimsRouteAnswersOneTokenOrOneIssue(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	reads := readLogged(h, operatorOptions(h))
	seedClaims(t, h, pgplan.ClaimsFixture, pgplan.PoisonClaims)
	if got := operatorTokens(listClaims(t, h, "?token=legion-legion-legion-7-implementer")); !slices.Equal(got, []claim.Token{"legion-legion-legion-7-implementer"}) {
		t.Errorf("token= answered %v, want that claim", got)
	}
	if got := reads.taken(); !slices.Equal(got, []string{"ClaimOfProject(legion-legion-legion-7-implementer)"}) {
		t.Errorf("token= made the claims reads %q, want one ClaimOfProject", got)
	}
	if got := operatorTokens(listClaims(t, h, "?token=legion-other-other-1-implementer")); len(got) != 0 {
		t.Errorf("token= of another project's claim answered %v, want none", got)
	}
	reads.taken()
	issue := listClaims(t, h, "?issue=LEGION-2000")
	wantIssue := []claim.Token{
		"legion-legion-legion-2000-architect",
		"legion-legion-legion-2000-implementer",
		"legion-legion-legion-2000-planner",
		"legion-legion-legion-2000-reviewer",
		"legion-legion-legion-2000-tester",
	}
	if got := operatorTokens(issue); !slices.Equal(got, wantIssue) {
		t.Errorf("issue=LEGION-2000 answered %v, want %v", got, wantIssue)
	}
	for _, c := range issue.Claims {
		if c.Issue != "LEGION-2000" || c.State != string(ClaimQueued) {
			t.Errorf("issue=LEGION-2000 answered %s in issue %s, state %s; want issue LEGION-2000 and state queued",
				c.Token, c.Issue, c.State)
		}
	}
	if got := reads.taken(); !slices.Equal(got, []string{"IssueClaims(LEGION-2000)"}) {
		t.Errorf("issue= made the claims reads %q, want one IssueClaims", got)
	}
	page := listClaims(t, h, "?limit=5")
	if len(page.Claims) != 5 || page.Next == "" {
		t.Errorf("a page of 5 over the poisoned fixture answered %d claims, next %q", len(page.Claims), page.Next)
	}
	if got := reads.taken(); len(got) != 1 || !strings.HasPrefix(got[0], "ShownClaimsPage(") {
		t.Errorf("a page made the claims reads %q, want one ShownClaimsPage", got)
	}
}

func TestTheOperatorClaimsRouteRefusesALimitPastItsBound(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const (
		limit = "limit is a number of claims from 1 to 1000"
		token = "token names one claim, and takes no other parameter"
		issue = "issue names one issue's claims, and takes no other parameter"
	)
	for _, c := range []struct{ query, reason string }{
		{"?limit=0", limit}, {"?limit=1001", limit}, {"?limit=x", limit},
		{"?token=a&issue=B-1", token}, {"?issue=B-1&limit=5", issue}, {"?token=a&after=b", token},
	} {
		t.Run(c.query, func(t *testing.T) {
			wantRefusal(t, h.operator(http.MethodGet, "/legion/v1/operator/claims"+c.query, nil), http.StatusBadRequest, c.reason)
		})
	}
}

func TestTheOperatorClaimsRouteWithNoParameterAnswersShownClaims(t *testing.T) {
	t.Parallel()
	for name, seeds := range map[string][]string{"2,500 claims": {pagedListSeed}, "the fixture": {pgplan.ClaimsFixture}} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			reads := readLogged(h, operatorOptions(h))
			seedClaims(t, h, seeds...)
			list := listClaims(t, h, "")
			if got := reads.taken(); !slices.Equal(got, []string{"ShownClaims()"}) {
				t.Errorf("the list with no parameter made the claims reads %q, want one ShownClaims", got)
			}
			want := 2499
			if name == "the fixture" {
				want = pgplan.FixtureLive
			}
			if len(list.Claims) != want || list.Next != "" || list.PodUpdateRounds == nil {
				t.Errorf("the list answered %d claims, next %q; want the project's %d, no next and the sweep's record", len(list.Claims), list.Next, want)
			}
		})
	}
}

func TestTheOperatorsCloseReadsOnlyItsTreesLiveClaims(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	options := operatorOptions(h)
	options.Decisions = NewRouteDecisions()
	reads := readLogged(h, options)
	seedClaims(t, h, pgplan.ClaimsFixture, pgplan.PoisonClaims)
	for _, spawn := range []SpawnRequest{
		spawnBody(),
		{Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleImplementer, OldPrompt: "Reply ready and wait."},
		{Tree: "LEGION-300", Issue: "LEGION-300", Role: claim.RoleArchitect, OldPrompt: "Reply ready and wait."},
	} {
		if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawn); recorder.Code != http.StatusCreated {
			t.Fatalf("spawn %s %s = %d; body %s", spawn.Issue, spawn.Role, recorder.Code, recorder.Body)
		}
	}
	reads.taken()
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/close", nil); recorder.Code != http.StatusOK {
		t.Fatalf("close = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if got := reads.taken(); !slices.Equal(got, []string{"TreeLiveClaims(LEGION-208)", "TreeLiveClaims(LEGION-208)"}) {
		t.Errorf("the close made the claims reads %q, want the tree's live claims twice and nothing else", got)
	}
	for _, token := range []claim.Token{architectToken, "legion-legion-legion-209-implementer"} {
		if got := h.stored(token).State; got != supervise.StateQueued {
			t.Errorf("close left %s in state %s, want queued", token, got)
		}
	}
	if other := h.stored("legion-legion-legion-300-architect"); other.State == supervise.StateQueued {
		t.Error("the close of LEGION-208 ended LEGION-300's architect's session")
	}
}

type unreadPendingCalls struct{}

func (unreadPendingCalls) PendingEffects(context.Context, string) ([]store.EffectReconciliation, error) {
	return nil, errors.New("the effect table could not be read")
}

func samePendingCalls(a, b []PendingCallView) bool {
	return slices.EqualFunc(a, b, func(x, y PendingCallView) bool {
		return x.ID == y.ID && x.Operation == y.Operation && x.Incarnation == y.Incarnation && x.PodUID == y.PodUID &&
			x.Reason == y.Reason && x.Since.Equal(y.Since)
	})
}

func TestTheOperatorClaimsListServesEachPendingCallOfAClaimAndOfItsIssue(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	options := operatorOptions(h)
	options.Supervisor, options.DispatchProject, options.PendingCalls = h.supervisor, testDispatchProject, h.store
	h.serveWith(options)
	const (
		held    = claim.Token("legion-legion-legion-301-implementer")
		other   = claim.Token("legion-legion-legion-302-tester")
		settled = claim.Token("legion-legion-legion-303-implementer")
	)
	seedClaims(t, h, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
		('legion-legion-legion-301-implementer', 'legion', 'LEGION-301', 'LEGION-301', 'implementer', 1, '', '', 'queued', 0, 0, 0, 0),
		('legion-legion-legion-302-tester', 'legion', 'LEGION-302', 'LEGION-302', 'tester', 1, '', '', 'queued', 0, 0, 0, 0),
		('legion-legion-legion-303-implementer', 'legion', 'LEGION-303', 'LEGION-303', 'implementer', 1, '', '', 'idle', 0, 0, 0, 0)`)
	since := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	call := func(operation, project, issue string, token claim.Token, incarnation, pod, reason string, done bool) PendingCallView {
		t.Helper()
		var id int64
		if err := h.store.Pool().QueryRow(h.ctx, `insert into effect_reconciliations (conversion_id, operation, project, issue,
				claim_token, incarnation, pod_uid, reason, state, outcome, settled_at, written_at)
			select c.conversion_id, $1, $2, $3, $4, $5, $6, $7, case when $8 then 'settled' else 'pending' end,
				case when $8 then 'absent' end, case when $8 then now() end, $9
			from upgrade_cutover c where c.state <> 'reversed' returning id`,
			operation, project, issue, string(token), incarnation, pod, reason, done, since).Scan(&id); err != nil {
			t.Fatalf("seed the %s call of %s: %v", operation, issue, err)
		}
		return PendingCallView{ID: id, Operation: operation, Incarnation: incarnation, PodUID: pod, Reason: reason, Since: since}
	}
	launch := call("launch_uncertain", testDispatchProject, "LEGION-301", held, "40217:9551230", "",
		"the runtime reads incarnation 40217:9551230 as uncertain (probe timed out); no second spawn while an incarnation of the claim may exist", false)
	teardown := call("release_teardown", testDispatchProject, "LEGION-301", "", "", "pod-301",
		"teardown target unknown: the pod of LEGION-301 could not be read, so the delete of pod-301 has no verified target", false)
	start := call("supervise_start", testDispatchProject, "LEGION-302", other, "40302:9551302", "",
		"the runtime runs incarnation 40302:9551302, which claim legion-legion-legion-302-tester does not hold; no second spawn while an incarnation of the claim may exist", false)
	call("launch_uncertain", testDispatchProject, "LEGION-303", settled, "40303:9551303", "", "the runtime read the incarnation gone", true)
	call("release_teardown", "OTHER", "LEGION-301", "", "", "pod-other", "teardown target unknown: another project's pod", false)
	want := map[claim.Token][]PendingCallView{held: {launch, teardown}, other: {start}, settled: nil}

	for _, query := range []string{"", "?issue=LEGION-301", "?token=" + string(other)} {
		listed := map[claim.Token][]PendingCallView{}
		for _, c := range listClaims(t, h, query).Claims {
			listed[c.Token] = c.PendingCalls
		}
		for token, calls := range want {
			got, ok := listed[token]
			if !ok {
				if query == "" {
					t.Errorf("GET the claims served no claim %s", token)
				}
				continue
			}
			if !samePendingCalls(got, calls) {
				t.Errorf("GET the claims%s served %s the pending calls %+v, want %+v", query, token, got, calls)
			}
		}
		if len(listed) == 0 {
			t.Errorf("GET the claims%s served no claim", query)
		}
	}

	options.PendingCalls = unreadPendingCalls{}
	h.serveWith(options)
	wantRefusal(t, h.operator(http.MethodGet, "/legion/v1/operator/claims", nil), http.StatusInternalServerError,
		"the daemon could not read the calls the upgrade conversion left pending")
}
