package api

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

// A page holds at most limit claims in byte order. Each nonterminal page returns its
// last token as the cursor. The pages give the same claims as the unpaged list.
func TestTheOperatorClaimsRouteAnswersAPage(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	seedClaims(t, h, pagedListSeed)
	whole := operatorTokens(listClaims(t, h, ""))
	if len(whole) != 2499 || !slices.IsSorted(whole) {
		t.Fatalf("unpaged list has %d claims; want 2499 in token byte order", len(whole))
	}
	if slices.Contains(whole, "legion-legion-legion-2500-implementer") ||
		!slices.Contains(whole, "legion-legion-legion-2600-implementer") {
		t.Fatal("unpaged list must omit the retired claim and show the failed claim")
	}

	checkPages := func(t *testing.T, limit, start int, want []claim.Token) {
		t.Helper()
		after := ""
		if start > 0 {
			after = string(whole[start-1])
		}
		for offset := 0; offset < len(want); offset += limit {
			query := fmt.Sprintf("?limit=%d", limit)
			if after != "" {
				query += "&after=" + after
			}
			end := min(offset+limit, len(want))
			page := listClaims(t, h, query)
			if got := operatorTokens(page); !slices.Equal(got, want[offset:end]) {
				t.Fatalf("limit %d after %q: got %d claims, want the ordered claims at positions %d through %d",
					limit, after, len(got), start+offset, start+end-1)
			}
			next := ""
			if start+end < len(whole) {
				next = string(want[end-1])
			}
			if page.Next != next {
				t.Fatalf("limit %d after %q: next = %q, want %q", limit, after, page.Next, next)
			}
			after = page.Next
		}
	}
	t.Run("full traversal at the maximum limit", func(t *testing.T) {
		checkPages(t, 1000, 0, whole)
	})
	t.Run("one claim per page", func(t *testing.T) {
		// The first two claims check the initial and resumed reads. The last two
		// cross the collation-sensitive pair and check that the final page has no cursor.
		checkPages(t, 1, 0, whole[:2])
		checkPages(t, 1, len(whole)-2, whole[len(whole)-2:])
	})
}

// A token or issue filter still works when reading all claims would hit a poisoned row.
// A token from another project returns no claim, and an issue filter includes retired claims.
func TestTheOperatorClaimsRouteAnswersOneTokenOrOneIssue(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	seedClaims(t, h, pgplan.ClaimsFixture, pgplan.PoisonClaims)
	if got := operatorTokens(listClaims(t, h, "?token=legion-legion-legion-7-implementer")); !slices.Equal(got, []claim.Token{"legion-legion-legion-7-implementer"}) {
		t.Errorf("token= answered %v, want that claim", got)
	}
	if got := operatorTokens(listClaims(t, h, "?token=legion-other-other-1-implementer")); len(got) != 0 {
		t.Errorf("token= of another project's claim answered %v, want none", got)
	}
	// LEGION-2000's retired claims sort after the 500 PoisonClaims poisons (LEGION-1000 to 1099).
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
		if c.Issue != "LEGION-2000" || c.State != string(supervise.StateRetired) {
			t.Errorf("issue=LEGION-2000 answered %s in issue %s, state %s; want issue LEGION-2000 and state retired",
				c.Token, c.Issue, c.State)
		}
	}
	// A page reads one claim past its limit to say whether more follow, and decodes it: five claims
	// of LEGION-1 and the first of LEGION-10 sort before the poisoned LEGION-1000.
	page := listClaims(t, h, "?limit=5")
	if len(page.Claims) != 5 || page.Next == "" {
		t.Errorf("a page of 5 over the poisoned fixture answered %d claims, next %q", len(page.Claims), page.Next)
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

// An unfiltered request returns all shown claims and the sweep record, without a cursor.
func TestTheOperatorClaimsRouteWithNoParameterAnswersShownClaims(t *testing.T) {
	t.Parallel()
	for name, seeds := range map[string][]string{"2,500 claims": {pagedListSeed}, "the fixture": {pgplan.ClaimsFixture}} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			seedClaims(t, h, seeds...)
			list := listClaims(t, h, "")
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

// Closing a tree retires its live claims. A poisoned fixture prevents reading every
// claim, and an architect in a different tree stays live.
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
	if recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/close", nil); recorder.Code != http.StatusOK {
		t.Fatalf("close = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	for _, token := range []claim.Token{architectToken, "legion-legion-legion-209-implementer"} {
		if got := h.stored(token).State; got != supervise.StateRetired {
			t.Errorf("close left %s in state %s, want retired", token, got)
		}
	}
	if other := h.stored("legion-legion-legion-300-architect"); other.State == supervise.StateRetired {
		t.Error("the close of LEGION-208 retired LEGION-300's architect")
	}
}
