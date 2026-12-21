package daemon

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestTheDaemonsOwnReadOfAMovedHeadClassifiesAMergeOfMain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, target, parent, message     string
		closed, attributed, long, wantYes bool
		landed, comparisonFailed          bool
	}{
		{name: "reviewer merges the default branch", target: "trunk", parent: "d1",
			message: "Resolve conflicts while merging trunk\n\nOmp-Session: ses-reviewer", attributed: true, wantYes: true},
		{name: "an unattributed merge of the default branch", target: "trunk", parent: "d1",
			message: "Merge trunk", wantYes: true},
		{name: "stacked pull request merges the default branch", target: "feature", parent: "d1",
			message: "Merge trunk", wantYes: true},
		{name: "stacked pull request merges its target branch", target: "feature", parent: "f1",
			message: "Merge feature"},
		{name: "a close at a merge of the default branch", target: "trunk", parent: "d1",
			message: "Merge trunk", closed: true, wantYes: true},
		{name: "the merge is on the third compare page", target: "feature", parent: "d251",
			message: "Merge trunk after 251 commits", long: true, wantYes: true},
		{name: "a close at a merge of the target branch", target: "feature", parent: "f1",
			message: "Merge feature", closed: true},
		{name: "GitHub already merged a verified forward head", target: "trunk", parent: "d1",
			message: "Merge trunk", landed: true, wantYes: true},
		{name: "GitHub already merged an unread head", target: "trunk", parent: "d1",
			message: "Merge trunk", landed: true, comparisonFailed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			seedObservationMerge(t, pool)
			seedPassedMergeReadReview(t, pool, "CAPTURE-1", "code")
			if _, err := pool.Exec(ctx, `update issues set default_branch = 'feature' where key = 'CAPTURE-1'`); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `update pull_requests set base = $1,
				approval = approval || '{"mergerTold":"merge@code"}' where issue = 'CAPTURE-1'`, tc.target); err != nil {
				t.Fatal(err)
			}
			if tc.attributed {
				if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
					state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
					values ('reviewer-1', 'CAPTURE', 'CAPTURE-1', 'CAPTURE-1', 'reviewer', 1, 'ses-reviewer', '', 'working', 0, 0, 0, 0)`); err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, `insert into claim_sessions (project, kind, name, claim)
					values ('capture', 'session', 'ses-reviewer', 'reviewer-1')`); err != nil {
					t.Fatal(err)
				}
			}
			_, listed := capturePhase(t, pool)
			if listed == nil || listed.Approval == nil || !listed.Approval.Yes || listed.Approval.Head != "code" {
				t.Fatalf("the recorded pull request was not approved before the read: %+v", listed)
			}
			updated := listed.HeadUpdatedAt.Add(time.Minute).Format(time.RFC3339)
			state := "open"
			if tc.closed || tc.landed {
				state = "closed"
			}
			outcome := ""
			if tc.landed {
				outcome = fmt.Sprintf(`"merged":true,"merged_at":%q,"merge_commit_sha":"landed",`, updated)
			}
			pull := fmt.Sprintf(`{"number":86,"state":%q,"updated_at":%q,"closed_at":%q,%s`+
				`"mergeable":true,"mergeable_state":"clean",`+
				`"base":{"ref":%q,"repo":{"full_name":"acme/widgets"}},"head":{"ref":"legion/CAPTURE-1","sha":"merged","repo":{"full_name":"acme/widgets"}}}`,
				state, updated, updated, outcome, tc.target)
			parent := fmt.Sprintf(`{"sha":%q,"commit":{"message":"branch work"},"parents":[{"sha":"m0"}]}`, tc.parent)
			merged := fmt.Sprintf(`{"sha":"merged","commit":{"message":%q},"parents":[{"sha":"code"},{"sha":%q}]}`, tc.message, tc.parent)
			older := `{"sha":"code","commit":{"message":"task work"},"parents":[{"sha":"m0"}]}`
			compares := map[string][]string{
				"code...merged":    {parent, merged},
				"trunk...merged":   {older, merged},
				"feature...merged": {older, merged},
			}
			if tc.long {
				commits := make([]string, 0, 252)
				for i := 1; i <= 251; i++ {
					previous := "m0"
					if i > 1 {
						previous = fmt.Sprintf("d%d", i-1)
					}
					commits = append(commits, fmt.Sprintf(`{"sha":"d%d","parents":[{"sha":%q}]}`, i, previous))
				}
				compares["code...merged"] = append(commits, merged)
				compares["feature...merged"] = append([]string{older}, compares["code...merged"]...)
			} else if tc.parent == "d1" {
				compares["feature...merged"] = []string{older, parent, merged}
			} else {
				compares["trunk...merged"] = []string{older, parent, merged}
			}
			github := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
				switch path := strings.ToLower(r.URL.Path); path {
				case "/repos/acme/widgets":
					w.Write([]byte(`{"full_name":"acme/widgets","default_branch":"trunk"}`))
				case "/repos/acme/widgets/pulls/86":
					w.Write([]byte(pull))
				case "/repos/acme/widgets/activity":
					w.Write([]byte(`[]`))
				default:
					if ref, ok := strings.CutPrefix(path, "/repos/acme/widgets/compare/"); ok {
						if tc.comparisonFailed {
							http.Error(w, `{"message":"GitHub could not compare the commits"}`, http.StatusBadGateway)
							return
						}
						if commits, ok := compares[ref]; ok {
							page, pageErr := strconv.Atoi(r.URL.Query().Get("page"))
							perPage, sizeErr := strconv.Atoi(r.URL.Query().Get("per_page"))
							if pageErr != nil || sizeErr != nil || page < 1 || perPage < 1 || perPage > 100 {
								githubtest.Unexpected(t, w, r)
								return
							}
							status := "diverged"
							if ref == "code...merged" {
								status = "ahead"
							}
							start := min(len(commits), (page-1)*perPage)
							stop := min(len(commits), start+perPage)
							fmt.Fprintf(w, `{"status":%q,"total_commits":%d,"commits":[%s]}`, status, len(commits), strings.Join(commits[start:stop], ","))
							return
						}
					}
					http.NotFound(w, r)
				}
			}})
			w := readRuntime(pool, github.URL, quietLogger())
			if _, err := w.readRecordedPullRequest(ctx, *listed); err != nil {
				t.Fatalf("refetch the pull request: %v", err)
			}
			if tc.landed {
				state = "merged"
			}
			_, pr := capturePhase(t, pool)
			if pr == nil || pr.HeadSHA != "merged" || string(pr.State) != state {
				t.Fatalf("pull request = %+v, want %s at merged", pr, state)
			}
			if pr.Approval == nil || pr.Approval.Yes != tc.wantYes {
				t.Fatalf("approval after reading the merge = %+v, want yes %t", pr.Approval, tc.wantYes)
			}
			if tc.wantYes && pr.Approval.Head != "code" {
				t.Fatalf("retained approval names %q, want the approved head code", pr.Approval.Head)
			}
		})
	}
}

func TestAnUnavailableGitHubClientMakesTheHeadComparisonUnread(t *testing.T) {
	t.Parallel()
	w := &workflowRuntime{tokens: refusingOwnerTokens{}, log: quietLogger()}
	for _, tc := range []struct {
		name, repo string
		wantRemote bool
	}{
		{name: "mint failure", repo: "acme/widgets", wantRemote: true},
		{name: "invalid repository is not a remote error", repo: "not-a-repository"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read, err := w.readHeadCommits(t.Context(), tc.repo, "code", "merged")
			var remote *intake.HeadComparisonError
			if read != nil || err == nil || errors.As(err, &remote) != tc.wantRemote {
				t.Fatalf("readHeadCommits(%q) = %+v, %v; want no evidence, error classified as remote: %t", tc.repo, read, err, tc.wantRemote)
			}
		})
	}
}

func TestAnEmptyComparisonToAnotherHeadIsNewWork(t *testing.T) {
	t.Parallel()
	github := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/compare/code...prior" {
			githubtest.Unexpected(t, w, r)
			return
		}
		w.Write([]byte(`{"status":"behind","total_commits":0,"commits":[]}`))
	}})
	w := &workflowRuntime{tokens: outboxTokens{}, githubAPI: github.URL, log: quietLogger()}
	got, err := w.readHeadCommits(t.Context(), "acme/widgets", "code", "prior")
	want := intake.HeadCommits{From: "code", To: "prior", NewWork: true}
	if err != nil || got == nil || *got != want {
		t.Fatalf("readHeadCommits = %+v, %v; want %+v", got, err, want)
	}
}

func TestAMovedHeadReadsGitHubsComparisonDirection(t *testing.T) {
	t.Parallel()
	const forward = `{"status":"ahead","total_commits":2,"commits":[{"sha":"d1","parents":[{"sha":"m0"}]},` +
		`{"sha":"merged","parents":[{"sha":"code"},{"sha":"d1"}]}]}`
	for _, tc := range []struct {
		name, firstAnswer, defaultAnswer, nextDefaultAnswer string
		wantNewWork, wantUnread                             bool
	}{
		{name: "a nonempty diverged comparison stops before the default-branch read", wantNewWork: true,
			firstAnswer: `{"status":"diverged","total_commits":1,"commits":[{"sha":"merged","parents":[{"sha":"prior"},{"sha":"d1"}]}]}`},
		{name: "a plain commit stops before the default-branch read", wantNewWork: true,
			firstAnswer: `{"status":"ahead","total_commits":1,"commits":[{"sha":"merged","parents":[{"sha":"code"}]}]}`},
		{name: "a comparison without the terminal commit proves nothing", wantUnread: true,
			firstAnswer: `{"status":"ahead","total_commits":1,"commits":[{"sha":"d1","parents":[{"sha":"m0"}]}]}`},
		{name: "a forward comparison accepts a head already on the default branch", firstAnswer: forward,
			defaultAnswer: `{"status":"behind","total_commits":0,"commits":[]}`},
		{name: "a truncated default branch comparison cannot keep approval", firstAnswer: forward,
			defaultAnswer:     `{"status":"ahead","total_commits":2,"commits":[{"sha":"merged","parents":[{"sha":"code"},{"sha":"d1"}]}]}`,
			nextDefaultAnswer: `{"status":"ahead","total_commits":2,"commits":[]}`, wantUnread: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/widgets/compare/code...merged":
					w.Write([]byte(tc.firstAnswer))
					return
				case "/repos/acme/widgets":
					if tc.defaultAnswer != "" {
						w.Write([]byte(`{"full_name":"acme/widgets","default_branch":"release"}`))
						return
					}
				case "/repos/acme/widgets/compare/release...merged":
					switch r.URL.Query().Get("page") {
					case "1":
						if tc.defaultAnswer != "" {
							w.Write([]byte(tc.defaultAnswer))
							return
						}
					case "2":
						if tc.nextDefaultAnswer != "" {
							w.Write([]byte(tc.nextDefaultAnswer))
							return
						}
					}
				}
				githubtest.Unexpected(t, w, r)
			}})
			w := &workflowRuntime{tokens: outboxTokens{}, githubAPI: github.URL, log: quietLogger()}
			got, err := w.readHeadCommits(t.Context(), "acme/widgets", "code", "merged")
			if tc.wantUnread {
				if err != nil || got != nil {
					t.Fatalf("readHeadCommits of the incomplete comparison = %+v, %v; want unread", got, err)
				}
				return
			}
			want := intake.HeadCommits{From: "code", To: "merged", NewWork: tc.wantNewWork}
			if err != nil || got == nil || *got != want {
				t.Fatalf("readHeadCommits = %+v, %v; want %+v", got, err, want)
			}
		})
	}
}
