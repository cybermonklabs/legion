//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const leftReadsCheck = "left-reads-production"

type leftReadsIssue struct {
	key  string
	pull statesPull
}

//nolint:paralleltest // fixtureenv.Live resets the process environment.
func TestLeftIssueReadsLive(t *testing.T) {
	fixtureenv.Live(t)
	proof := newLiveProof(t, "scripts/e2e/left-issue-reads.sh")
	proof.cfg.Project = "LR" + randomSuffix(t)[:6]
	proof.cfg.Projects = map[string]config.Project{proof.cfg.Project: {ProductionCheck: claim.RoleTester}}

	evidence := ""
	if path := os.Getenv(liveDaemonLogEnv); path != "" {
		evidence = filepath.Dir(path)
	}
	natsURL := os.Getenv(liveNATSURLEnv)
	github := startStatesGitHub(t)
	listener := startStatesListener(t, natsURL, evidence)
	board := startStatesDispatch(t, proofCheckoutRoot(t), natsURL, github.url, evidence, []string{"DISPATCH_APP_ID=1"})
	board.user(http.MethodPost, "/api/v1/projects", map[string]string{"key": proof.cfg.Project, "name": "Left issue reads live proof"}, http.StatusCreated, nil)
	board.user(http.MethodPut, "/api/v1/projects/"+proof.cfg.Project+"/default-repository", map[string]string{"repo": liveRepo}, http.StatusOK, nil)

	without := fileLeftReadsIssue(t, board, listener, github, proof.cfg.Project, "Remove a finished design sketch from the agenda", 101, false)
	with := fileLeftReadsIssue(t, board, listener, github, proof.cfg.Project, "Verify that the widgets service accepts its new configuration", 102, true)
	client := dispatch.New(board.base, api.DaemonAPIVersion(), dispatch.BearerTransport(board.token, nil))
	proof.step("pending-check-refuses-close", func() {
		requireLeftReadsCheck(t, client, with, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult)
		var refusal struct {
			Code    string            `json:"code"`
			Changed []json.RawMessage `json:"changed"`
		}
		board.user(http.MethodPost, "/api/v1/issues/"+with.key+"/status-change", map[string]string{"status": "done"}, http.StatusConflict, &refusal)
		if refusal.Code != "ISSUE_CHECKS_NOT_PASSING" || refusal.Changed == nil || len(refusal.Changed) != 0 || board.issue(with.key).Status != "in_progress" {
			t.Fatalf("pending-check-refuses-close: %s must stay open with ISSUE_CHECKS_NOT_PASSING and changed []: %+v", with.key, refusal)
		}
	})
	proof.step("backlog", func() {
		board.user(http.MethodPatch, "/api/v1/issues/"+without.key, map[string]string{"status": "backlog"}, http.StatusOK, nil)
		snapshot, err := client.WorkflowSnapshot(t.Context(), without.key)
		if err != nil || !snapshot.Open || !snapshot.Labeled || snapshot.Status != "backlog" {
			t.Fatalf("backlog: the person must leave %s open, labeled and in backlog: %+v, %v", without.key, snapshot, err)
		}
		listed, err := client.ListIssues(t.Context(), proof.cfg.Project, nil)
		if err != nil || !slices.ContainsFunc(listed, func(summary dispatch.IssueSummary) bool {
			return summary.Key == without.key && summary.HandedOver && summary.Status == "backlog"
		}) {
			t.Fatalf("backlog: the boot's listing must include labeled, parked %s: %+v, %v", without.key, listed, err)
		}
		results, err := client.IssueResults(t.Context(), without.key)
		if err != nil || results.Issue != without.key || len(results.Checks) != 0 {
			t.Fatalf("backlog: the issue with no production check must have an empty result set: %+v, %v", results, err)
		}
	})

	front := newLeftReadsBootFront(t, board.base, without.key, with.key)
	if err := os.WriteFile(proof.cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the Dispatch token file: %v", err)
	}
	proof.cfg.DispatchURL = front.server.URL
	board.acceptProofsAt(front.server.URL)
	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = github.url
	log := newRecordingLog(proof.log())
	proof.d = startDaemonLogging(t, proof.cfg, o, slog.New(log))

	proof.step("reads-time-out", func() {
		select {
		case held := <-front.timedOut:
			proof.note("%s's first workflow read ended after %s", with.key, held.Round(time.Millisecond))
			if held < 9*time.Second || held > 12*time.Second {
				t.Fatalf("held-to-timeout: %s's workflow read took %s, want 9 to 12 seconds", with.key, held)
			}
		case <-time.After(time.Minute):
			t.Fatalf("held-to-timeout: the boot did not finish a held read of %s within one minute", with.key)
		}
	})
	proof.step("no-reader-no-row", func() {
		testwait.WithinPolling(t, time.Minute, testwait.Poll, "the daemon's first task roster pass", func() bool {
			return len(log.matching(func(line loggedRecord) bool { return line.Message == bootPassLine })) != 0
		})
		if reads := front.parkedReads.Load(); reads != 0 {
			t.Fatalf("no-read-after-leave: the boot requested the workflow of parked %s %d times, want none", without.key, reads)
		}
		var rows int
		err := proof.st.Pool().QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind in ('close_read', 'dispatch_status')`, without.key).Scan(&rows)
		if err != nil || rows != 0 {
			t.Fatalf("row-gone: %s has %d close or status rows after the boot, want none: %v", without.key, rows, err)
		}
	})
	proof.step("open-check-keeps-its-read", func() {
		var got dispatch.WorkflowSnapshot
		select {
		case got = <-front.checked:
		case <-time.After(time.Minute):
			t.Fatalf("read-kept: the daemon did not retry %s's workflow after the timed-out read", with.key)
		}
		if !got.Open || got.Issue != with.key || !leftReadsHasPull(got, with.pull, "merged") {
			t.Fatalf("read-kept: the retried workflow lost the current merge of %s: %+v", with.key, got)
		}
		board.user(http.MethodPatch, "/api/v1/issues/"+with.key, map[string]string{"status": "backlog"}, http.StatusOK, nil)
		requireLeftReadsCheck(t, client, with, dispatch.PassStandsNo, dispatch.PassStandsReasonNoResult)
		var recorded struct {
			Result struct {
				ID string `json:"id"`
			} `json:"result"`
		}
		board.user(http.MethodPost, "/api/v1/issues/"+with.key+"/results", map[string]string{
			"check": leftReadsCheck, "verdict": "pass", "commit": with.pull.mergeCommit, "surface": "cli", "run": "read the deployed widget configuration",
			"observed": "the new configuration is accepted", "negative_control": "the previous configuration fails the deployed check",
		}, http.StatusCreated, &recorded)
		standing := requireLeftReadsCheck(t, client, with, dispatch.PassStandsYes, "")
		if recorded.Result.ID == "" || !slices.Contains(standing.Results, recorded.Result.ID) || board.issue(with.key).Status != "backlog" {
			t.Fatalf("read-kept: %s must still be parked and the pass must name the recorded result %q: %+v", with.key, recorded.Result.ID, standing)
		}
		proof.note("%s retained check %s at merge %s and read the new pass %s while parked", with.key, leftReadsCheck, with.pull.mergeCommit, recorded.Result.ID)
	})
}

func fileLeftReadsIssue(t *testing.T, board *handoffDispatch, listener *statesListener, github *statesGitHub, project, title string, number int, checked bool) leftReadsIssue {
	t.Helper()
	var issue leftReadsIssue
	var made struct {
		Key string `json:"key"`
	}
	board.user(http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": title, "force": true, "repo": liveRepo}, http.StatusCreated, &made)
	if made.Key == "" {
		t.Fatalf("create %q: Dispatch returned no issue key", title)
	}
	issue.key = made.Key
	path := "/api/v1/issues/" + issue.key
	board.user(http.MethodPatch, path, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, nil)
	if checked {
		board.user(http.MethodPost, path+"/artifacts", map[string]string{
			"name": "verification.md", "content": "# Verification\n\n" + statesDoneCheck(leftReadsCheck, "after_merge", "", ""),
		}, http.StatusCreated, nil)
	}
	pull := statesPull{repo: liveRepo, number: number, branch: claim.IssueBranch(issue.key), title: issue.key + ": " + title,
		body: statesClaim(issue.key), head: headCommit(issue.key, "head"), updatedAt: time.Now().Add(-time.Minute)}
	observe := func(action, state string) {
		github.pull(pull)
		hook := pullRequestHook(action, pull, "")
		hook["pull_request"].(map[string]any)["id"] = 10000 + number
		listener.post("pull_request", hook)
		testwait.WithinPolling(t, time.Minute, testwait.Poll, fmt.Sprintf("Dispatch to read %s's pull #%d as %s at %s", issue.key, pull.number, state, pull.head), func() bool {
			var view dispatch.WorkflowSnapshot
			board.agentGet("/api/v2/issues/"+issue.key+"/workflow", &view)
			return view.Issue == issue.key && leftReadsHasPull(view, pull, state)
		})
	}
	observe("opened", "open")
	pull.state, pull.merged, pull.updatedAt = "closed", true, time.Now().UTC()
	pull.mergedAt, pull.mergeCommit = pull.updatedAt, headCommit(issue.key, "protected-merge")
	observe("closed", "merged")
	issue.pull = pull
	return issue
}

func leftReadsHasPull(view dispatch.WorkflowSnapshot, pull statesPull, state string) bool {
	return slices.ContainsFunc(view.PullRequests, func(got dispatch.WorkflowPull) bool {
		return got.Repository == pull.repo && got.Number == pull.number && got.Head == pull.head && got.Base == "main" &&
			got.State == state && (state != "merged" || got.Protected && got.Merge == pull.mergeCommit)
	})
}

func requireLeftReadsCheck(t *testing.T, client *dispatch.HTTPClient, subject leftReadsIssue, answer, reason string) dispatch.PassStands {
	t.Helper()
	results, err := client.IssueResults(t.Context(), subject.key)
	check, found := statesAppCheck(results, leftReadsCheck)
	basis := slices.ContainsFunc(check.ComparedWith, func(b dispatch.CheckBasis) bool {
		return b.Kind == dispatch.CheckBasisBranch && b.Branch == "main" && b.MergeCommit == subject.pull.mergeCommit
	})
	if err != nil || results.VerificationArtifactID == "" || !found || check.When != dispatch.CheckAfterMerge || !basis ||
		check.PassStands.Answer != answer || check.PassStands.Reason != reason {
		t.Fatalf("check-at-merge: %s's %s at %s must answer %s/%s: %+v, %v", subject.key, leftReadsCheck, subject.pull.mergeCommit, answer, reason, results, err)
	}
	return check.PassStands
}

type leftReadsBootFront struct {
	server      *httptest.Server
	parkedReads atomic.Int64
	activeReads atomic.Int64
	firstEnded  atomic.Bool
	timedOut    chan time.Duration
	checked     chan dispatch.WorkflowSnapshot
}

type leftReadsRetryKey struct{}

func newLeftReadsBootFront(t *testing.T, upstream, parked, active string) *leftReadsBootFront {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatal(err)
	}
	path := func(key string) string { return "/api/v2/issues/" + key + "/workflow" }
	front := &leftReadsBootFront{timedOut: make(chan time.Duration, 1), checked: make(chan dispatch.WorkflowSnapshot, 1)}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(target)
			r.Out.Header.Set("Accept-Encoding", "identity")
		},
		ModifyResponse: func(resp *http.Response) error {
			if resp.Request.Context().Value(leftReadsRetryKey{}) != true || resp.StatusCode != http.StatusOK {
				return nil
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil {
				return err
			}
			resp.Body = io.NopCloser(bytes.NewReader(body))
			var view dispatch.WorkflowSnapshot
			if err := json.Unmarshal(body, &view); err != nil {
				return err
			}
			select {
			case front.checked <- view:
			default:
			}
			return nil
		},
	}
	front.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet {
			switch req.URL.Path {
			case path(parked):
				front.parkedReads.Add(1)
			case path(active):
				if front.activeReads.Add(1) == 1 {
					start := time.Now()
					<-req.Context().Done()
					front.firstEnded.Store(true)
					front.timedOut <- time.Since(start)
					panic(http.ErrAbortHandler)
				}
				if front.firstEnded.Load() {
					req = req.WithContext(context.WithValue(req.Context(), leftReadsRetryKey{}, true))
				}
			}
		}
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(front.server.Close)
	return front
}
