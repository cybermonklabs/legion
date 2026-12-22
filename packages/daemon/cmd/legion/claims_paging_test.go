package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
)

// pagedClaims is the operator list the paging tests serve: three claims in token order, each in its
// claim word as the daemon's operator list serves it, the two that failed to start on the first
// page and on the second, and the sweep's record.
var pagedClaims = []api.OperatorClaim{
	{Token: "legion-legion-legion-208-architect", Tree: "LEGION-208", Issue: "LEGION-208", Role: "architect", State: string(api.ClaimRunning), Generation: 1},
	{Token: "legion-legion-legion-209-implementer", Tree: "LEGION-208", Issue: "LEGION-209", Role: "implementer", State: string(api.ClaimFailedToStart), Generation: 1},
	{Token: "legion-legion-legion-210-tester", Tree: "LEGION-208", Issue: "LEGION-210", Role: "tester", State: string(api.ClaimFailedToStart), Generation: 1},
}

// listDaemon serves the operator list of claims: in pages of two with next where paged, else, as a
// daemon before pages does, every claim to every request whatever it asks. It answers a retry with
// the claim it names, and records each request as `<method> <path>?<query>`.
func listDaemon(t *testing.T, paged bool, claims []api.OperatorClaim) (port string, requests func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	rounds := &api.PodUpdateRounds{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == claimsRoute:
			answer := api.OperatorClaims{Claims: claims, PodUpdateRounds: rounds}
			if paged {
				query := r.URL.Query()
				limit, err := strconv.Atoi(query.Get("limit"))
				if err != nil || limit < 1 {
					http.Error(w, "the paged list needs its limit", http.StatusBadRequest)
					return
				}
				limit = min(limit, 2)
				after := query.Get("after")
				var page []api.OperatorClaim
				for _, c := range claims {
					if after == "" || string(c.Token) > after {
						page = append(page, c)
					}
				}
				answer.Claims = page
				if len(page) > limit {
					answer.Claims = page[:limit]
					answer.Next = string(page[limit-1].Token)
				}
			}
			_ = json.NewEncoder(w).Encode(answer)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/retry"):
			token := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, claimsRoute+"/"), "/retry")
			for _, c := range claims {
				if string(c.Token) == token {
					c.State = "launching"
					_ = json.NewEncoder(w).Encode(c)
					return
				}
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	return parsed.Port(), func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(seen) }
}

// claimsAgainst runs `legion claims <sub>` against the daemon on port with the operator's bearer.
func claimsAgainst(t *testing.T, port, sub string, extra ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	args := append([]string{"legion", "claims", sub, "--port", port, "--operator-token-file", operatorTokenFile(t)}, extra...)
	code := run(context.Background(), args, &out, &errb)
	return code, out.String(), errb.String()
}

// `legion claims list` reads the list page by page to its end: it prints every claim, the one only
// the second page holds included, and the sweep's line once, and --json writes the same whole
// answer, with no next. Against a daemon that ignores the parameters and answers the whole list
// with no next, both print the same and stop after one request.
func TestClaimsListPagesToTheEnd(t *testing.T) {
	t.Parallel()
	pagedPort, pagedRequests := listDaemon(t, true, pagedClaims)
	wholePort, wholeRequests := listDaemon(t, false, pagedClaims)
	for _, extra := range [][]string{nil, {"--json"}} {
		code, paged, errb := claimsAgainst(t, pagedPort, "list", extra...)
		if code != 0 || errb != "" {
			t.Fatalf("list %v against the paged daemon exited %d; stderr %q", extra, code, errb)
		}
		code, whole, errb := claimsAgainst(t, wholePort, "list", extra...)
		if code != 0 || errb != "" {
			t.Fatalf("list %v against the whole-list daemon exited %d; stderr %q", extra, code, errb)
		}
		if paged != whole {
			t.Errorf("list %v printed\n%s\nfrom pages, want what the whole list prints\n%s", extra, paged, whole)
		}
		for _, c := range pagedClaims {
			if strings.Count(paged, string(c.Token)) != 1 {
				t.Errorf("list %v printed %s %d times, want once:\n%s", extra, c.Token, strings.Count(paged, string(c.Token)), paged)
			}
		}
		if len(extra) > 0 {
			var answer api.OperatorClaims
			if err := json.Unmarshal([]byte(paged), &answer); err != nil || len(answer.Claims) != len(pagedClaims) || answer.Next != "" || answer.PodUpdateRounds == nil {
				t.Errorf("list --json wrote %q (%v), want the whole answer: three claims, the sweep's record and no next", paged, err)
			}
		}
	}
	if got := pagedRequests(); len(got) != 4 || !strings.Contains(got[1], "after=legion-legion-legion-209-implementer") {
		t.Errorf("the paged daemon was asked %q, want two pages for each of the two runs, the second after the first page's next", got)
	}
	if got := wholeRequests(); len(got) != 2 {
		t.Errorf("the whole-list daemon was asked %q, want one request for each of the two runs", got)
	}
}

// `legion claims list --json` writes what the daemon served, read leniently: a member this binary
// does not know, on a claim, on the sweep's record or on the answer itself, is written as it came
// rather than refused. One page that names no next is written byte for byte, its spacing included;
// where pages follow, the answer is one object holding every page's claims as served and the first
// page's sweep record, with no next. The plain listing still refuses a member it does not know.
func TestClaimsListJSONWritesWhatTheDaemonServed(t *testing.T) {
	t.Parallel()
	const architect, implementer = "legion-legion-legion-208-architect", "legion-legion-legion-209-implementer"
	onePage := `{"claims": [{"token":"` + architect + `","state":"ready","shiny":{"new":[1, 2]}}],` +
		` "pod_update_rounds":{"swept":true,"later":"x"}, "also_new":true}` + "\n"
	firstPage := `{"claims":[{"token":"` + architect + `","shiny":1}],"pod_update_rounds":{"swept":true,"later":"first"},` +
		`"next":"` + architect + `"}` + "\n"
	secondPage := `{"claims":[{"token":"` + implementer + `","shiny":2}],"pod_update_rounds":{"swept":false,"later":"second"}}` + "\n"
	for _, testCase := range []struct {
		name string
		// pages is each page the daemon serves, by the `after` that asks for it.
		pages map[string]string
		want  string
	}{
		{name: "one page", pages: map[string]string{"": onePage}, want: onePage},
		{
			name:  "two pages",
			pages: map[string]string{"": firstPage, architect: secondPage},
			want: `{"claims":[{"token":"` + architect + `","shiny":1},{"token":"` + implementer + `","shiny":2}],` +
				`"pod_update_rounds":{"swept":true,"later":"first"}}` + "\n",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				page, ok := testCase.pages[r.URL.Query().Get("after")]
				if r.Method != http.MethodGet || r.URL.Path != claimsRoute || !ok {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(page))
			}))
			t.Cleanup(server.Close)
			parsed, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			code, out, errb := claimsAgainst(t, parsed.Port(), "list", "--json")
			if code != 0 || errb != "" {
				t.Fatalf("list --json exited %d; stderr %q", code, errb)
			}
			if out != testCase.want {
				t.Errorf("list --json wrote\n%s\nwant\n%s", out, testCase.want)
			}
			code, out, errb = claimsAgainst(t, parsed.Port(), "list")
			if code != 1 || out != "" || !strings.Contains(errb, `unknown field "shiny"`) {
				t.Errorf("list exited %d, stdout %q, stderr %q; want 1 and the member it does not know refused", code, out, errb)
			}
		})
	}
}

// `legion claims retry --failed` reads the list to its end and retries each failed claim of every
// page; against a daemon that ignores the parameters, one request and the same retries.
func TestClaimsRetryFailedPagesToTheEnd(t *testing.T) {
	t.Parallel()
	for _, paged := range []bool{true, false} {
		port, requests := listDaemon(t, paged, pagedClaims)
		code, _, errb := claimsAgainst(t, port, "retry", "--failed")
		if code != 0 || errb != "" {
			t.Fatalf("retry --failed (paged %t) exited %d; stderr %q", paged, code, errb)
		}
		var retried []string
		gets := 0
		for _, seen := range requests() {
			if strings.HasPrefix(seen, "POST ") {
				retried = append(retried, strings.TrimSuffix(strings.Fields(seen)[1], "?"))
			} else {
				gets++
			}
		}
		want := []string{claimsRoute + "/legion-legion-legion-209-implementer/retry", claimsRoute + "/legion-legion-legion-210-tester/retry"}
		if !slices.Equal(retried, want) {
			t.Errorf("retry --failed (paged %t) retried %q, want both failed claims, the one on the second page included: %q", paged, retried, want)
		}
		if wantGets := map[bool]int{true: 2, false: 1}[paged]; gets != wantGets {
			t.Errorf("retry --failed (paged %t) read the list in %d requests, want %d", paged, gets, wantGets)
		}
	}
}
