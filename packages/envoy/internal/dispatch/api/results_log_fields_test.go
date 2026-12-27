package api

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const failedReadRepo = "acme/widgets"

const (
	failedReadBeforeMerge = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
		"The server records a result against a check.\n" +
		":::\n"
	failedReadDefaultBranch = ":::check{#k1 when=\"default_branch\"}\n" +
		"The trunk answers at the merged commit.\n" +
		":::\n"
)

const (
	commitPullsRoute = "GET /repos/{owner}/{repo}/commits/{sha}/pulls"
	pullCommitsRoute = "GET /repos/{owner}/{repo}/pulls/{number}/commits"
	repositoryRoute  = "GET /repos/" + failedReadRepo
	compareRoute     = "GET /repos/" + failedReadRepo + "/compare/{basehead}"
	pullRequestRoute = "GET /repos/" + failedReadRepo + "/pulls/{number}"
)

type failedReadRig struct {
	database *store.Store
	issue    string
	gitHub   *failingGitHub
}

type failingGitHub struct {
	fails  atomic.Pointer[string]
	pullOf atomic.Pointer[string]
}

// A results read whose read or write of Dispatch's database or read of GitHub fails logs that
// failure by its error's fields (apirefusal.LogFields) and never by its text: each row plants a
// marker in the text of the error one read or write of the results read meets, and the marker
// reaches no log line and no answer, while that read's own line holds the error's fields.
//
//nolint:paralleltest // it swaps the default logger (captureDefaultLog, logtest.SetDefault).
func TestAFailedReadOfAResultsReadLogsItsFieldsAndNotItsText(t *testing.T) {
	for _, row := range []struct {
		name, verification, logs string
		plant                    func(t *testing.T, rig failedReadRig)
	}{
		{"the pull request heads of the check's issue", failedReadBeforeMerge,
			"dispatch: read the pull request heads of a check's issue", plantFailedHeadsOfIssue},
		{"the commits another process read through", failedReadBeforeMerge,
			"dispatch: read which result commits' pull requests a read of any process stored",
			plantFailedRead("commit_pull_reads", "answered and not_before > $1 and sha = any($2)")},
		{"whether pull request deliveries arrive", failedReadBeforeMerge,
			"dispatch: read whether GitHub's pull request deliveries arrive",
			plantFailedRead("applied_deliveries", "applied_at > now() - $2::interval")},
		{"the record that a commit's pull requests are stored", failedReadBeforeMerge,
			"dispatch: record for every process that a result commit's pull requests are stored",
			plantFailedInsert("commit_pull_reads")},
		{"GitHub's pull requests of the result's commit", failedReadBeforeMerge,
			"dispatch: GitHub did not answer the pull requests of a result's commit", failGitHub(commitPullsRoute)},
		{"the stored pull request heads of the result's commit", failedReadBeforeMerge,
			"dispatch: read the stored pull request heads of a commit",
			plantFailedRead("pull_request_heads", "bool_or(not attribution_complete and issue_key is distinct from $3::text)")},
		{"the store of the pull requests GitHub named", failedReadBeforeMerge,
			"dispatch: store the pull requests GitHub named for a result's commit", plantFailedHeadStore},
		{"the merges of the check's issue", failedReadDefaultBranch,
			"dispatch: read the merges of a result's issue",
			plantFailedRead("pull_request_heads", "where issue_key = $1 and state = 'merged' and read_via is null")},
		{"the pull requests the issue links", failedReadDefaultBranch,
			"dispatch: read linked repositories for merged work",
			plantFailedRead("issue_external_links", "select repo, number from linked_pulls order by url")},
		{"the landing of the branch the issue merged into", failedReadDefaultBranch,
			"dispatch: read the landing of a branch",
			withMergedHead("integration/x", integrationCommit,
				plantFailedRead("pull_request_heads", "and head_ref = $2 and state = 'merged'"))},
		{"the refresh of a merge with no merge commit", failedReadDefaultBranch,
			"dispatch: refresh a merged pull request a results read orders",
			withMergedHead("main", "", failGitHub(pullRequestRoute))},
		{"the read of a refreshed merge", failedReadDefaultBranch,
			"dispatch: read a refreshed merged pull request",
			withMergedHead("main", "", plantFailedRead("pull_request_heads", "and number = $2 and state = 'merged'"))},
		{"the stored answer whether the commit is on the branch", failedReadDefaultBranch,
			"dispatch: read a commit's branch answer",
			plantFailedRead("branch_commits", "select on_branch, checked_at from branch_commits")},
		{"GitHub's comparison of the commit with the branch", failedReadDefaultBranch,
			"dispatch: ask whether a commit is on a branch", failGitHub(compareRoute)},
		{"the record of the branch answer", failedReadDefaultBranch,
			"dispatch: record a commit's branch answer", plantFailedInsert("branch_commits")},
		{"GitHub's default branch of the repository", failedReadDefaultBranch,
			"dispatch: read the default branch of a repository", failGitHub(repositoryRoute)},
	} {
		t.Run(row.name, func(t *testing.T) {
			gitHub := new(failingGitHub)
			logged := captureDefaultLog(t)
			options := resultsGitHubOptions(t, map[string]bool{failedReadRepo: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" }, gitHub.routes()...)
			options.logger = slog.Default()
			handler, database, _, served := newRegisteredTestServer(t, options)
			issue := issueInRepository(t, handler, "LOGF", failedReadRepo, "Read the results while one read fails")
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", row.verification)
			if recorded := recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil)); recorded.Code != http.StatusCreated {
				t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body)
			}
			forgetCommitPullReads(t, served)
			served.branches = delivery.Branches{}
			seedExec(t, database, "forget the branch answers", `delete from branch_commits`)
			row.plant(t, failedReadRig{database: database, issue: issue.Key, gitHub: gitHub})

			response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/results", nil, "alice")
			for line := range strings.Lines(logged.String()) {
				if strings.Contains(line, plantedCredential) || strings.Contains(line, "upstream-only diagnostic") {
					t.Errorf("a log line holds the failed read's text: %s", line)
				}
			}
			if body := response.Body.String(); strings.Contains(body, plantedCredential) || strings.Contains(body, "upstream-only diagnostic") {
				t.Errorf("the results read answered the failed read's text: %s", body)
			}
			if line := logged.Lines(row.logs); !strings.Contains(line, "error_types=") || !strings.Contains(line, "site=") {
				t.Errorf("the failed read was not logged with its error's fields: %q", line)
			}
		})
	}
}

func (g *failingGitHub) routes() []gitHubRoute {
	return []gitHubRoute{
		g.route(commitPullsRoute, func(w http.ResponseWriter, r *http.Request) {
			if issue := g.pullOf.Load(); issue != nil {
				fmt.Fprint(w, openPullAt(91, *issue)(r.PathValue("owner")+"/"+r.PathValue("repo"), r.PathValue("sha")))
				return
			}
			fmt.Fprint(w, `[]`)
		}),
		g.route(pullCommitsRoute, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `[]`) }),
		g.route(repositoryRoute, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, failedReadRepo)
		}),
		g.route(compareRoute, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"status":"diverged"}`) }),
		g.route(pullRequestRoute, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		}),
	}
}

func (g *failingGitHub) route(pattern string, answer http.HandlerFunc) gitHubRoute {
	return gitHubRoute{pattern: pattern, handler: func(w http.ResponseWriter, r *http.Request) {
		if fails := g.fails.Load(); fails != nil && *fails == pattern {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprintf(w, `{"message":%q}`, plantedUpstreamText)
			return
		}
		answer(w, r)
	}}
}

func failGitHub(pattern string) func(*testing.T, failedReadRig) {
	return func(_ *testing.T, rig failedReadRig) { rig.gitHub.fails.Store(&pattern) }
}

func withMergedHead(base, merge string, plant func(*testing.T, failedReadRig)) func(*testing.T, failedReadRig) {
	return func(t *testing.T, rig failedReadRig) {
		if merge == "" {
			writeHeadOnBase(t, rig.database, failedReadRepo, 43, newHeadCommit, "merged", rig.issue, base)
		} else {
			writeKnownMergeOnBase(t, rig.database, failedReadRepo, 43, newHeadCommit, rig.issue, base, merge)
		}
		plant(t, rig)
	}
}

func plantFailedRead(table, statement string) func(*testing.T, failedReadRig) {
	return func(t *testing.T, rig failedReadRig) {
		seedExec(t, rig.database, "a failing read of "+table, fmt.Sprintf(`
			alter table %[1]s rename to planted_%[1]s;
			create function planted_%[1]s_read() returns boolean language plpgsql stable as $$
			begin
				if strpos(current_query(), '%[2]s') > 0 then
					raise exception using message = '%[3]s';
				end if;
				return true;
			end;
			$$;
			create view %[1]s as select * from planted_%[1]s where planted_%[1]s_read();`,
			table, strings.ReplaceAll(statement, "'", "''"), plantedUpstreamText))
	}
}

func plantFailedInsert(table string) func(*testing.T, failedReadRig) {
	return func(t *testing.T, rig failedReadRig) {
		seedExec(t, rig.database, "a failing write of "+table, fmt.Sprintf(`
			create function planted_%[1]s_insert() returns trigger language plpgsql as $$
			begin
				raise exception using message = '%[2]s';
			end;
			$$;
			create trigger planted_%[1]s_insert before insert on %[1]s
				for each row execute function planted_%[1]s_insert();`, table, plantedUpstreamText))
	}
}

func plantFailedHeadsOfIssue(t *testing.T, rig failedReadRig) {
	writeHeadOf(t, rig.database, failedReadRepo, 70, rig.issue, prEventOf("opened", newHeadCommit, 0))
	seedExec(t, rig.database, "a failing read of the heads of an issue", fmt.Sprintf(`
		create or replace function pull_request_head_in_repo(p_repo text, p_number integer) returns boolean
		language plpgsql stable as $$
		begin
			raise exception using message = '%s';
		end;
		$$;`, plantedUpstreamText))
}

func plantFailedHeadStore(t *testing.T, rig failedReadRig) {
	rig.gitHub.pullOf.Store(&rig.issue)
	plantFailedInsert("pull_request_heads")(t, rig)
}
