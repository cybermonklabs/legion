//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

const webhookPullIdentityPath = "/repos/" + webhookPullRepo + "/pulls/73"

func (r *webhookPullRig) calibrateIdentityReads(t *testing.T, path string, operation func() httpAnswer) httpAnswer {
	t.Helper()
	before := r.githubReads.Load()
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, r.githubURL+webhookPullIdentityPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := dispatchTestClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var pull struct {
		ID     int64 `json:"id"`
		Number int   `json:"number"`
		Base   struct {
			Repo struct {
				ID int64 `json:"id"`
			} `json:"repo"`
		} `json:"base"`
	}
	err = json.NewDecoder(response.Body).Decode(&pull)
	answer := operation()
	if calls := r.githubReads.Load() - before; response.StatusCode != http.StatusOK || err != nil || calls != 1 ||
		pull.ID != r.pull.pullID || pull.Number != webhookPullNumber || pull.Base.Repo.ID != r.pull.repoID {
		t.Fatalf("%s counter control saw %d reads and GitHub replied %d %+v: %v", path, calls, response.StatusCode, pull, err)
	}
	t.Logf("%s counter detected one deliberate GET %s", path, webhookPullIdentityPath)
	return answer
}

func (r *webhookPullRig) withNoIdentityRead(t *testing.T, path string, operation func() httpAnswer) httpAnswer {
	t.Helper()
	before := r.githubReads.Load()
	answer := operation()
	if calls := r.githubReads.Load() - before; calls != 0 {
		t.Errorf("%s asked GitHub for pull identity %d times, want 0", path, calls)
	}
	return answer
}

func (r *webhookPullRig) requireUnassignedLaunch(t *testing.T) {
	t.Helper()
	r.binding.Session, r.binding.AgentKey = r.worker.Token, r.worker.Token
	if answer := r.withNoIdentityRead(t, "launch preparation", func() httpAnswer { return r.launch(t) }); answer.status != http.StatusOK {
		t.Fatalf("launch implementation before its pull opens = %s, want HTTP 200", answer)
	}
}

func (r *webhookPullRig) submission(p webhookPull) report.Submission {
	return report.Submission{Launch: 1, BindingID: r.binding.BindingID, Facts: report.Facts{
		Summary: "Implement widget support", Commit: p.head, Body: `{}`,
		PullRequest: &report.ResultPullRequest{Repository: p.repo, Number: webhookPullNumber, RepositoryID: p.repoID, PullID: p.pullID},
	}}
}

func (r *webhookPullRig) loseSubmissionReply(t *testing.T, key string, submission report.Submission) httpAnswer {
	t.Helper()
	replied := make(chan httpAnswer, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			t.Error(err)
			return
		}
		answer, err := r.server.trySendWithin(req.Context(), req.Method, req.URL.RequestURI(), string(body), req.Header)
		if err != nil {
			t.Error(err)
			return
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		replied <- answer
		_ = conn.Close()
	}))
	defer proxy.Close()
	signed := r.workflow.ReportRequest(t, r.attempt, r.worker, submission, key)
	req, err := http.NewRequestWithContext(testwait.Context(t), signed.Method, proxy.URL+signed.URL.RequestURI(), signed.Body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header = signed.Header
	return r.withNoIdentityRead(t, "report submission", func() httpAnswer {
		res, err := dispatchTestClient.Do(req)
		if err == nil {
			res.Body.Close()
			t.Fatal("the client saw the response that the proxy should have dropped")
		}
		return testwait.Receive(t, "Dispatch to answer before the proxy drops the reply", replied)
	})
}

func (r *webhookPullRig) submit(t *testing.T, path, key string, submission report.Submission) httpAnswer {
	t.Helper()
	return r.withNoIdentityRead(t, path, func() httpAnswer {
		return r.call(t, http.MethodPut, "/runs/"+r.attempt+"/reports", r.worker, submission, key)
	})
}

func (r *webhookPullRig) requireReceipt(t *testing.T, answer httpAnswer, head string, pull report.ResultPullRequest) string {
	t.Helper()
	var receipt report.Receipt
	if err := json.Unmarshal(answer.body, &receipt); answer.status != http.StatusOK || err != nil || receipt.ID == "" ||
		!receipt.ForLaunch(r.workflow.Issue.Key, r.attempt, 1, r.worker.Token) || receipt.Status != report.Accepted ||
		receipt.Commit != head || receipt.PullRequest == nil || *receipt.PullRequest != pull {
		t.Fatalf("report = %s, want one accepted receipt for %s/%s/1 by %s at %s with pull %+v: %v",
			answer, r.workflow.Issue.Key, r.attempt, r.worker.Token, head, pull, err)
	}
	return receipt.ID
}

func (r *webhookPullRig) acceptedReceipts(t *testing.T, want int64) {
	t.Helper()
	if got := apitest.CountRows(t, r.workflow.Database, `select count(*) from workflow_run_reports
		where issue_key = $1 and run_id = $2 and state in ('accepted','applied')`, r.workflow.Issue.Key, r.attempt); got != want {
		t.Errorf("Dispatch recorded %d current report receipts, want %d", got, want)
	}
	if got := apitest.CountRows(t, r.workflow.Database, `select count(*) from events
		where issue_key = $1 and type = 'workflow.report.accepted'`, r.workflow.Issue.Key); got != want {
		t.Errorf("Dispatch emitted %d report acceptance events, want %d", got, want)
	}
}

func TestSignedPullReportWebhookOrdering(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		reportFirst bool
	}{{"ReportFirstAcrossRestart", true}, {"EventFirst", false}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWebhookPullRig(t, webhookPullConfig{body: true, report: true})
			r.requireUnassignedLaunch(t)
			p := r.pull
			submission := r.submission(p)
			key := uuid.NewString()
			if tc.reportFirst {
				answer := r.submit(t, "report submission", key, submission)
				if answer.status != http.StatusServiceUnavailable || answer.code() != "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE" {
					t.Errorf("report before signed evidence = %s, want pending HTTP 503", answer)
				}
				r.acceptedReceipts(t, 0)
				r.requireNoWebhook(t, p)
				r.stopDispatch(t)
				r.startDispatch(t, true)
			}
			r.observe(t, p)
			r.requireStored(t, p, "open", "")
			r.acceptedReceipts(t, 0)
			accepted := r.calibrateIdentityReads(t, "report submission", func() httpAnswer {
				return r.loseSubmissionReply(t, key, submission)
			})
			probeReplay := r.calibrateIdentityReads(t, "report replay", func() httpAnswer {
				return r.submit(t, "report replay", key, submission)
			})
			replayed := r.submit(t, "report replay", key, submission)
			id := r.requireReceipt(t, replayed, p.head, *submission.PullRequest)
			if probeID := r.requireReceipt(t, probeReplay, p.head, *submission.PullRequest); probeID != id {
				t.Errorf("calibrated replay returned receipt %s, want %s", probeID, id)
			}
			if acceptedID := r.requireReceipt(t, accepted, p.head, *submission.PullRequest); acceptedID != id {
				t.Errorf("retry returned receipt %s after accepting %s", id, acceptedID)
			}
			r.acceptedReceipts(t, 1)
		})
	}
}

func TestSignedPullReportWebhookRejectsUnprovedAcceptance(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"MissingIdentifier", "ConflictingIdentifier", "StaleEvent", "StoppedAttempt", "RepeatedReceipt", "SameKeyDifferentBytes"} {
		t.Run(name, func(t *testing.T) {
			r := newWebhookPullRig(t, webhookPullConfig{body: true, report: true})
			r.requireUnassignedLaunch(t)
			p := r.pull
			key := uuid.NewString()
			submission := r.submission(p)
			if name == "MissingIdentifier" || name == "StaleEvent" {
				partial := p
				if name == "MissingIdentifier" {
					partial.pullID = 0
				} else {
					partial.repoID, partial.pullID = p.repoID-1, p.pullID-1
					partial.at = p.at.Add(-time.Second)
				}
				r.observe(t, partial)
				answer := r.submit(t, "report submission", key, submission)
				if answer.status != http.StatusServiceUnavailable || answer.code() != "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE" {
					t.Errorf("report with %s = %s, want pending HTTP 503", name, answer)
				}
				r.acceptedReceipts(t, 0)
			}
			r.observe(t, p)
			r.requireStored(t, p, "open", "")
			switch name {
			case "ConflictingIdentifier":
				submission.PullRequest.PullID++
				if answer := r.submit(t, "report submission", key, submission); answer.status != http.StatusConflict || answer.code() != "RUN_REPORT_CONFLICT" {
					t.Errorf("report with conflicting identity = %s, want HTTP 409", answer)
				}
				r.acceptedReceipts(t, 0)
			case "StoppedAttempt":
				if answer := r.call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]string{"status": "backlog"}, ""); answer.status != http.StatusOK {
					t.Fatalf("stop the reporting team = %s, want HTTP 200", answer)
				}
				answer := r.submit(t, "report submission", key, submission)
				var receipt report.Receipt
				if err := json.Unmarshal(answer.body, &receipt); answer.status != http.StatusOK || err != nil || receipt.Status != report.Historical {
					t.Errorf("stopped attempt report = %s, want historical receipt: %v", answer, err)
				}
				r.acceptedReceipts(t, 0)
			case "RepeatedReceipt", "SameKeyDifferentBytes":
				first := r.submit(t, "report submission", key, submission)
				id := r.requireReceipt(t, first, p.head, *submission.PullRequest)
				if name == "RepeatedReceipt" {
					again := r.submit(t, "report replay", key, submission)
					if got := r.requireReceipt(t, again, p.head, *submission.PullRequest); got != id {
						t.Errorf("report replay returned receipt %s, want %s", got, id)
					}
				} else {
					submission.Summary = "Different report bytes"
					if answer := r.submit(t, "report replay", key, submission); answer.status != http.StatusUnprocessableEntity || answer.code() != "KEY_REUSED" {
						t.Errorf("report replay with different bytes = %s, want HTTP 422 KEY_REUSED", answer)
					}
				}
				r.acceptedReceipts(t, 1)
			default:
				r.requireReceipt(t, r.submit(t, "report submission", key, submission), p.head, *submission.PullRequest)
				r.acceptedReceipts(t, 1)
			}
		})
	}
}

func TestSignedPullReportWebhookAssignedLaunchCounter(t *testing.T) {
	t.Parallel()
	t.Run("ReconciliationReadsTheUnreadPull", func(t *testing.T) {
		r := newWebhookPullRig(t, webhookPullConfig{body: true, github: true})
		r.calibrateIdentityReads(t, "assigned launch preparation", func() httpAnswer {
			r.requirePendingLaunch(t, "without matching signed evidence")
			return httpAnswer{}
		})
		r.withNoIdentityRead(t, "assigned launch preparation", func() httpAnswer {
			r.requirePendingLaunch(t, "without matching signed evidence")
			return httpAnswer{}
		})
		r.observe(t, r.pull)
		r.requireStored(t, r.pull, "open", "")
		r.withNoIdentityRead(t, "assigned launch preparation", func() httpAnswer {
			r.requireBinding(t, r.pull)
			return httpAnswer{}
		})
		r.stopDispatch(t)
		apitest.SeedExec(t, r.workflow.Database, "mark the pull head for reconciliation", `update pull_request_heads
		set checked_at = null where repo = $1 and number = $2`, r.pull.repo, webhookPullNumber)
		if _, err := r.leases.Exec(t.Context(), `select pg_advisory_unlock($1, hashtext($2))`, advisorystore.LeaseNamespace, "delivery-reconcile"); err != nil {
			t.Fatal(err)
		}
		r.env["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
		before := r.githubReads.Load()
		r.startDispatch(t, true)
		ctx, cancel := context.WithTimeout(testwait.Context(t), 8*time.Second)
		defer cancel()
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		for r.githubReads.Load() == before {
			select {
			case <-ctx.Done():
				t.Fatalf("reconciliation counter saw no GET %s for the deliberately unread pull", webhookPullIdentityPath)
			case <-tick.C:
			}
		}
		t.Logf("reconciliation counter detected GET %s after the pull was marked unread", webhookPullIdentityPath)
	})
}
