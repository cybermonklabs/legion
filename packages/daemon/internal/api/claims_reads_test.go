package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

// pagedListSeed writes 2,500 claims of project legion and 3,000 of project other, a retired and
// a failed legion claim among them past the first 1,000, and two claims whose tokens differ only
// where one holds `a-c` and the other `ab`, which Go's byte order and a database collation can put
// in either order.
const pagedListSeed = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
	launch_failures, prompt_failures, prompt_retires, uncertain_streak)
select format('legion-legion-legion-%s-implementer', 1000 + n), 'legion', 'LEGION-' || (1000 + n), 'LEGION-' || (1000 + n),
	'implementer', 0, '', '', case n when 1500 then 'retired' when 1600 then 'failed' else 'idle' end, 0, 0, 0, 0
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

// seedClaims writes each seed on h's store.
func seedClaims(t *testing.T, h *harness, seeds ...string) {
	t.Helper()
	for _, seed := range seeds {
		if _, err := h.store.Pool().Exec(h.ctx, seed); err != nil {
			t.Fatalf("seed the claims: %v", err)
		}
	}
}

// listClaims answers the operator's list at query, refused where the route does not answer 200.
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

// The operator's list answers a keyset page of at most limit claims in Go's byte order, with next
// until the last page, read with one ClaimsPage and no read of every claim; the pages put end to
// end are the answer a request with no parameter gets, in its order.
func TestTheOperatorClaimsRouteAnswersAPage(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	seedClaims(t, h, pagedListSeed)
	whole := listClaims(t, h, "")
	h.supervisor.claimsReads()
	var paged []claim.Token
	after, pages := "", 0
	for {
		query := "?limit=1000"
		if after != "" {
			query += "&after=" + after
		}
		page := listClaims(t, h, query)
		pages++
		if reads := h.supervisor.claimsReads(); len(reads) != 1 || !strings.HasPrefix(reads[0], "ClaimsPage(") {
			t.Fatalf("page %d made the claims reads %q, want one ClaimsPage", pages, reads)
		}
		paged = append(paged, operatorTokens(page)...)
		if page.Next == "" {
			break
		}
		if page.Next != string(page.Claims[len(page.Claims)-1].Token) {
			t.Fatalf("page %d's next is %q, want its last token", pages, page.Next)
		}
		after = page.Next
	}
	if pages != 3 {
		t.Errorf("2,500 claims took %d pages of 1,000, want 3", pages)
	}
	if want := operatorTokens(whole); !slices.Equal(paged, want) {
		t.Errorf("the pages put end to end hold %d claims, want the %d of the list with no parameter, in its order", len(paged), len(want))
	}
	sorted := slices.Clone(paged)
	slices.Sort(sorted)
	if !slices.Equal(paged, sorted) {
		t.Error("the pages are not in Go's byte order of their tokens")
	}
	var small []claim.Token
	after = ""
	for {
		query := "?limit=1"
		if after != "" {
			query += "&after=" + after
		}
		page := listClaims(t, h, query)
		small = append(small, operatorTokens(page)...)
		if page.Next == "" {
			break
		}
		after = page.Next
	}
	if !slices.Equal(small, operatorTokens(whole)) {
		t.Error("the pages of one claim put end to end are not the list with no parameter, in its order")
	}
}

// A request for one token answers that claim of the daemon's project, or none, and one for an
// issue answers that issue's claims in every state, each with one keyed read and no read of every
// claim; a token of another project's claim answers an empty list, as main's list holds no claim of
// another project. Over the fixture, poisoned, both answer where a read of the project would fail.
func TestTheOperatorClaimsRouteAnswersOneTokenOrOneIssue(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	seedClaims(t, h, pgplan.ClaimsFixture, pgplan.PoisonClaims)
	if got := operatorTokens(listClaims(t, h, "?token=legion-legion-legion-7-implementer")); !slices.Equal(got, []claim.Token{"legion-legion-legion-7-implementer"}) {
		t.Errorf("token= answered %v, want that claim", got)
	}
	if reads := h.supervisor.claimsReads(); !slices.Equal(reads, []string{"ClaimOfProject(legion-legion-legion-7-implementer)"}) {
		t.Errorf("token= made the claims reads %q, want one ClaimOfProject", reads)
	}
	if got := operatorTokens(listClaims(t, h, "?token=legion-other-other-1-implementer")); len(got) != 0 {
		t.Errorf("token= of another project's claim answered %v, want none", got)
	}
	h.supervisor.claimsReads()
	// LEGION-2000's retired claims sort after the 500 PoisonClaims poisons (LEGION-1000 to 1099).
	issue := listClaims(t, h, "?issue=LEGION-2000")
	if len(issue.Claims) != 5 {
		t.Errorf("issue= of LEGION-2000 answered %d claims, want its five retired ones", len(issue.Claims))
	}
	if reads := h.supervisor.claimsReads(); !slices.Equal(reads, []string{"IssueClaims(LEGION-2000)"}) {
		t.Errorf("issue= made the claims reads %q, want one IssueClaims", reads)
	}
	// A page reads one claim past its limit to say whether more follow, and decodes it: five claims
	// of LEGION-1 and the first of LEGION-10 sort before the poisoned LEGION-1000.
	page := listClaims(t, h, "?limit=5")
	if len(page.Claims) != 5 || page.Next == "" {
		t.Errorf("a page of 5 over the poisoned fixture answered %d claims, next %q", len(page.Claims), page.Next)
	}
	if reads := h.supervisor.claimsReads(); len(reads) != 1 || !strings.HasPrefix(reads[0], "ClaimsPage(") {
		t.Errorf("a page made the claims reads %q, want one ClaimsPage", reads)
	}
}

// A limit outside 1 to 1,000, and a token or an issue beside another parameter, is refused with
// 400 and its reason.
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

// The request with no parameter, as the command-line tools already deployed send, answers every
// claim of the project in one read of every claim (EveryClaimOfProject) and no page, over more
// than two pages' worth, and over the fixture's retired history beside the project's live claims.
func TestTheOperatorClaimsRouteWithNoParameterAnswersEveryClaim(t *testing.T) {
	t.Parallel()
	for name, seeds := range map[string][]string{"2,500 claims": {pagedListSeed}, "the fixture": {pgplan.ClaimsFixture}} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			seedClaims(t, h, seeds...)
			list := listClaims(t, h, "")
			if reads := h.supervisor.claimsReads(); !slices.Equal(reads, []string{"EveryClaimOfProject()"}) {
				t.Errorf("the list with no parameter made the claims reads %q, want one EveryClaimOfProject", reads)
			}
			var want int
			if err := h.store.Pool().QueryRow(h.ctx, "select count(*) from claims where project = $1", testProject).Scan(&want); err != nil {
				t.Fatal(err)
			}
			if len(list.Claims) != want || list.Next != "" || list.PodUpdateRounds == nil {
				t.Errorf("the list answered %d claims, next %q; want the project's %d, no next and the sweep's record", len(list.Claims), list.Next, want)
			}
		})
	}
}

// The operator's close of a tree reads that tree's live claims twice, once before the root's close
// and once after the cleanup is reserved, and no claim of the project beside them, over the
// fixture, poisoned: the close of LEGION-208 stops its live claims and none of another tree's.
func TestTheOperatorsCloseReadsOnlyItsTreesLiveClaims(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime,
		Trees: h.store, Decisions: NewRouteDecisions(),
	}).Handler
	seedClaims(t, h, pgplan.ClaimsFixture, pgplan.PoisonClaims)
	for _, spawn := range []SpawnRequest{
		spawnBody(),
		{Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleImplementer, Prompt: "Reply ready and wait."},
		{Tree: "LEGION-300", Issue: "LEGION-300", Role: claim.RoleArchitect, Prompt: "Reply ready and wait."},
	} {
		if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawn); recorder.Code != http.StatusCreated {
			t.Fatalf("spawn %s %s = %d; body %s", spawn.Issue, spawn.Role, recorder.Code, recorder.Body)
		}
	}
	h.supervisor.claimsReads()
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/close", nil); recorder.Code != http.StatusOK {
		t.Fatalf("close = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	if reads := h.supervisor.claimsReads(); !slices.Equal(reads, []string{"TreeLiveClaims(LEGION-208)", "TreeLiveClaims(LEGION-208)"}) {
		t.Errorf("the close made the claims reads %q, want the tree's live claims twice and nothing else", reads)
	}
	if other := h.stored("legion-legion-legion-300-architect"); other.State == "retired" {
		t.Error("the close of LEGION-208 retired LEGION-300's architect")
	}
}
