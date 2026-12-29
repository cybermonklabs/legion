//go:build testhooks

package api

import (
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestTrialAReportWhoseGitHubReadMeetsARateLimit(t *testing.T) {
	for _, raisedBefore := range []bool{false, true} {
		t.Run(fmt.Sprintf("raised before the limit %v", raisedBefore), func(t *testing.T) {
			const key = "the-outbox-rows-limited-report"
			github := &tourGitHub{answers: map[string]http.HandlerFunc{}}
			taskWorkflowRig{routeTour: &routeTour{github: github}}.serveTaskPullIdentity(settlementRepo, settlementPull)
			rig := newFenceRigOn(t, testServerOptions{settle: time.Hour, app: &auth.AppConfig{ClientID: "Iv1.fence", PEM: fixtureAppPEM(t)},
				githubAPIBase: githubtest.Server(t, githubtest.Spec{Handle: github.serve})})
			raise := func(epoch int64) {
				requireFenceAnswer(t, "a raise", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, epoch)), fenceTestProject, epoch)
			}
			raise(2)
			launched := rig.reportsLaunched(t, true)
			repositoryID, pullID := testPullIDs(settlementRepo, settlementPull)
			launched.body.PullRequest = &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull, RepositoryID: repositoryID, PullID: pullID}
			state := func(what string) {
				t.Logf("%s: key rows %d, marked committed %d, receipts %d, kept refusals %d, holds %d, checks %v", what, rig.keyRows(t, key),
					countRows(t, rig.database, `select count(*) from request_keys where idempotency_key = $1 and committed_at is not null`, key),
					countRows(t, rig.database, `select count(*) from workflow_run_reports where issue_key = $1`, launched.issue),
					countRows(t, rig.database, `select count(*) from workflow_run_report_refusals where request_key = $1`, key),
					countRows(t, rig.database, `select count(*) from github_rate_limits`), rig.checkCounts(t))
			}
			state("before")
			path := fmt.Sprintf("/repos/%s/pulls/%d", settlementRepo, settlementPull)
			github.answer(http.MethodGet, path, func(w http.ResponseWriter, _ *http.Request) {
				if raisedBefore {
					raise(3)
				}
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Minute).Unix(), 10))
				WriteJSON(w, http.StatusForbidden, map[string]string{"message": "API rate limit exceeded"})
			})
			first := rig.serve(rig.reportsForwarded(t, launched, 2, key))
			t.Logf("the old leader's report answered %d %s", first.Code, first.Body.String())
			state("after the old leader's report")
			if !raisedBefore {
				raise(3)
			}
			ratelimittest.PassLimits(t, rig.database)
			taskWorkflowRig{routeTour: &routeTour{github: github}}.serveTaskPullIdentity(settlementRepo, settlementPull)
			for _, sent := range []string{key, uuid.NewString()} {
				repeat := rig.serve(rig.reportsForwarded(t, launched, 3, sent))
				t.Logf("the new leader's report under %s answered %d (replayed %v) %s", sent, repeat.Code, replayed(repeat), repeat.Body.String())
				state("after it")
			}
		})
	}
}
