package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func (r *legacyCheckStatesRig) legacyRecord(t *testing.T, repository, sha, job string, id uint64, conclusion string) {
	t.Helper()
	owner, repo, _ := strings.Cut(repository, "/")
	if err := r.listener.Record(testnats.Context(t), contracts.CIObservation{
		Owner: owner, Repo: repo, Number: "70", SHA: sha, CheckName: contracts.CheckNameKey(job),
		CheckRunID: id, Status: "completed", Conclusion: conclusion, ObservedAt: ciRunCompletedAt,
	}); err != nil {
		t.Fatalf("record the legacy %s of %s in %s: %v", conclusion, job, repository, err)
	}
}

func legacyRouteServer(t *testing.T, rig *checkStatesRig, runs map[string][]map[string]any, absent map[string]string) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		switch absent[strings.ToLower(r.PathValue("owner")+"/"+r.PathValue("repo"))] {
		case "missing":
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		case "suspended":
			fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","suspended_at":"2026-12-01T00:00:00Z","permissions":{"contents":"read","pull_requests":"read","checks":"read"}}`)
		default:
			fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read","checks":"read"}}`)
		}
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_fake_77","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("sha"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `[]`)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", func(w http.ResponseWriter, r *http.Request) {
		repository := strings.ToLower(r.PathValue("owner") + "/" + r.PathValue("repo"))
		if absent[repository] == "listing failed" {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		listed := runs[repository]
		if listed == nil {
			listed = []map[string]any{}
		}
		body, err := json.Marshal(map[string]any{"total_count": len(listed), "check_runs": listed})
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(body)
	})
	upstream := githubtest.NewCounter(t, githubtest.Spec{Handle: mux.ServeHTTP})
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store: rig.database, stagedCI: true,
		app: &auth.AppConfig{ClientID: "Iv1.route", PEM: fixtureAppPEM(t)}, githubAPIBase: upstream.URL(),
	})
	probeGitHubOf(t, served, matrixFork)
	return handler
}

// TestTheLegacyCIModeReadsAParentHeadByTheSameRule: in the older CI mode a check at an installed
// parent's pull request's head reads exactly one CI record, by the rule the event mode reads by
// (review blocker 7), in the check states settler (the listener's record) and in the results route
// (GitHub's check run listing): a check with no ci_repo the parent's where it holds a run of the
// head, else the fork's; one whose ci_repo names the fork the fork's alone; one whose ci_repo names
// the parent the parent's alone. Published under the parent, the pull request's repository. The
// merge gate reads the merge window's view of the parent at the head of a parent row of a
// repository the App is not installed on (read_via the fork), which names the parent, the pull
// request's own repository: k3 passes from the view.
//
// A parent the App is not installed on, or whose installation is suspended, holds no fact of the
// head: k3 reads the fork's record in both readers, as at the base, where the head's repository
// was the fork (review of 274c8866, blocker case 1). A parent whose listing holds runs, none of a
// job a check asks for, holds a fact: k3 reads the parent's record, never the fork's pass, and the
// two readers agree (blocker case 2).
//
// Mutants: one legacy record read for every check (k5 reads the parent's success); the gate's view
// matched against the head's commit repository alone (the view of the parent is judged no view, so
// k3 fails in the gate); the listing's fact taken after the name filter (case 2 reads the fork's
// pass); a missing or suspended installation kept as an error (case 1 reads unread).
func TestTheLegacyCIModeReadsAParentHeadByTheSameRule(t *testing.T) {
	t.Parallel()
	ciCheck := ciCheckOrdinary + ` ci_check="` + checkStatesJob + `"`
	verification := checkStatesBlock("k3", ciCheck, "CI builds the server at the head.") + "\n" +
		checkStatesBlock("k5", ciCheck+` ci_repo="`+matrixFork+`"`, "CI builds the server in the fork.") + "\n" +
		checkStatesBlock("k6", ciCheck+` ci_repo="`+matrixParent+`"`, "CI builds the server in the parent.")
	success := stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}}
	failure := stateAt{state: "no", reason: "fail", ciCase: ciCaseFailure}
	for _, parentRun := range []bool{true, false} {
		name := "the parent's listing holds a run"
		if !parentRun {
			name = "no run of the parent"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newLegacyCheckStatesRig(t, verification, false)
			rig.exec(t, `update projects set default_repo = $1 where key = $2`, matrixFork, ciJobProject)
			writeHead(t, rig.database, matrixParent, 70, eachHeadH1, "open", rig.issue)
			rig.exec(t, `update pull_request_heads set head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, matrixFork, matrixParent)
			runs := map[string][]map[string]any{matrixFork: {completedRun(902, checkStatesJob, "failure")}}
			if parentRun {
				rig.legacyRecord(t, matrixParent, eachHeadH1, checkStatesJob, 901, "success")
				runs[matrixParent] = []map[string]any{completedRun(901, checkStatesJob, "success")}
			}
			rig.legacyRecord(t, matrixFork, eachHeadH1, checkStatesJob, 902, "failure")
			route := legacyRouteServer(t, rig.checkStatesRig, runs, nil)
			rig.owe(t, rig.issue)
			settleOwed(t, rig.checkStatesRig)
			want := map[string]stateAt{"k3": failure, "k5": failure}
			if parentRun {
				want["k3"], want["k6"] = success, success
			}
			for _, check := range []string{"k3", "k5", "k6"} {
				w, wanted := want[check]
				if !wanted {
					continue
				}
				wantPublished(t, check+" in the settler", rig.checkStatesRig, check, matrixParent, eachHeadH1, w)
				subject, held := routeSubjects(t, route, rig.issue, check, matrixFork)[matrixParent+"@"+eachHeadH1]
				switch {
				case !held:
					t.Errorf("the results route names no subject of %s at %s@%.7s", check, matrixParent, eachHeadH1)
				case !subject.same(w):
					t.Errorf("the results route answers %s at %s@%.7s %s, want %s", check, matrixParent, eachHeadH1, subject, w)
				}
			}
		})
	}
	for _, absence := range []string{"missing", "suspended", "listing failed"} {
		t.Run("the parent's "+absence, func(t *testing.T) {
			t.Parallel()
			rig := newLegacyCheckStatesRig(t, verification, false)
			rig.exec(t, `update projects set default_repo = $1 where key = $2`, matrixFork, ciJobProject)
			writeHead(t, rig.database, matrixParent, 70, eachHeadH1, "open", rig.issue)
			rig.exec(t, `update pull_request_heads set head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, matrixFork, matrixParent)
			rig.legacyRecord(t, matrixFork, eachHeadH1, checkStatesJob, 902, "failure")
			// With "listing failed" the App is installed on the parent and its check-run listing
			// errors out, so no read says whether the parent holds a fact of the head.
			runs := map[string][]map[string]any{matrixFork: {completedRun(902, checkStatesJob, "failure")}}
			route := legacyRouteServer(t, rig.checkStatesRig, runs, map[string]string{matrixParent: absence})
			rig.owe(t, rig.issue)
			settleOwed(t, rig.checkStatesRig)
			unknownAt := func(what string, got stateAt) {
				t.Helper()
				if got.state != "unknown" || got.reason != "read_failed" || got.ciCase == ciCaseAbsent {
					t.Errorf("%s answers k6 %s, want unknown for read_failed: the parent's %s", what, got, absence)
				}
			}
			if row, published := publishedRow(t, rig.database, rig.issue, matrixParent, eachHeadH1, "k6"); !published {
				t.Errorf("the settler publishes no state of k6 at %s@%.7s", matrixParent, eachHeadH1)
			} else {
				unknownAt("the settler", stateAt{row.state, row.reason, row.ciCase, row.roles})
			}
			if subject, held := routeSubjects(t, route, rig.issue, "k6", matrixFork)[matrixParent+"@"+eachHeadH1]; !held {
				t.Errorf("the results route names no subject of k6 at %s@%.7s", matrixParent, eachHeadH1)
			} else {
				unknownAt("the results route", subject)
			}
			if absence == "listing failed" {
				// With no read of the parent, a check with no ci_repo reads unknown too: it never
				// takes the fork's record while the parent's answer is unknown.
				if subject, held := routeSubjects(t, route, rig.issue, "k3", matrixFork)[matrixParent+"@"+eachHeadH1]; !held {
					t.Errorf("the results route names no subject of k3 at %s@%.7s", matrixParent, eachHeadH1)
				} else {
					unknownAt("the results route", subject)
				}
				return
			}
			for _, check := range []string{"k3", "k5"} {
				wantPublished(t, check+" in the settler", rig.checkStatesRig, check, matrixParent, eachHeadH1, failure)
				subject, held := routeSubjects(t, route, rig.issue, check, matrixFork)[matrixParent+"@"+eachHeadH1]
				switch {
				case !held:
					t.Errorf("the results route names no subject of %s at %s@%.7s", check, matrixParent, eachHeadH1)
				case !subject.same(failure):
					t.Errorf("the results route answers %s at %s@%.7s %s, want %s, the fork's run (the parent's installation is %s)", check, matrixParent, eachHeadH1, subject, failure, absence)
				}
			}
		})
	}
	t.Run("the parent's listing holds runs of another job only", func(t *testing.T) {
		t.Parallel()
		rig := newLegacyCheckStatesRig(t, verification, false)
		rig.exec(t, `update projects set default_repo = $1 where key = $2`, matrixFork, ciJobProject)
		writeHead(t, rig.database, matrixParent, 70, eachHeadH1, "open", rig.issue)
		rig.exec(t, `update pull_request_heads set head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, matrixFork, matrixParent)
		rig.legacyRecord(t, matrixParent, eachHeadH1, "lint", 903, "success")
		rig.legacyRecord(t, matrixFork, eachHeadH1, checkStatesJob, 902, "success")
		route := legacyRouteServer(t, rig.checkStatesRig, map[string][]map[string]any{
			matrixParent: {completedRun(903, "lint", "success")},
			matrixFork:   {completedRun(902, checkStatesJob, "success")},
		}, nil)
		rig.owe(t, rig.issue)
		settleOwed(t, rig.checkStatesRig)
		row, published := publishedRow(t, rig.database, rig.issue, matrixParent, eachHeadH1, "k3")
		if !published {
			t.Fatalf("the settler publishes no state of k3 at %s@%.7s", matrixParent, eachHeadH1)
		}
		settled := stateAt{row.state, row.reason, row.ciCase, row.roles}
		if settled.same(success) {
			t.Errorf("the settler publishes k3 %s, the fork's pass, where the parent's listing holds a run of the head", settled)
		}
		subject, held := routeSubjects(t, route, rig.issue, "k3", matrixFork)[matrixParent+"@"+eachHeadH1]
		switch {
		case !held:
			t.Errorf("the results route names no subject of k3 at %s@%.7s", matrixParent, eachHeadH1)
		case subject.same(success):
			t.Errorf("the results route answers k3 %s, the fork's pass, where the parent's listing holds a run of the head (lint)", subject)
		case !subject.same(settled):
			t.Errorf("the results route answers k3 %s and the settler %s; the two readers read one record", subject, settled)
		}
	})
	t.Run("the gate reads the parent's view at a parent row read through the fork", func(t *testing.T) {
		t.Parallel()
		rig := newLegacyCheckStatesRig(t, verification, false)
		rig.exec(t, `update projects set default_repo = $1 where key = $2`, matrixFork, ciJobProject)
		writeHead(t, rig.database, matrixParent, 70, eachHeadH1, "open", rig.issue)
		rig.exec(t, `update pull_request_heads set head_repo = $1, head_repo_id = 4242, read_via = $1 where repo = $2 and number = 70`, matrixFork, matrixParent)
		deps := rig.served.deps
		deps.StagedCI = true
		gate := NewGateReader(deps, nil)
		var results mergebot.IssueResults
		var gateErr error
		view := mergebot.View{Bot: &mergebot.Bot{
			Modes: mergebot.Modes{matrixParent: mergebot.ModePrint},
			Results: func(ctx context.Context, issue, head, repo, base string, number int) (mergebot.IssueResults, error) {
				results, gateErr = gate.ResultsAt(ctx, issue, head, repo, base, number)
				return results, gateErr
			},
		}}
		snapshot := mergewindow.Snapshot{Repo: matrixParent, DefaultBranch: "main", RequiredChecks: []string{mergebot.CIOKCheck}}
		pr := gatePullRequest(rig.issue, eachHeadH1, 70)
		pr.SuccessfulChecks = []string{mergebot.CIOKCheck, checkStatesJob}
		_, _ = view.WouldTake(t.Context(), snapshot, pr)
		if gateErr != nil || !results.Read || slices.Contains(results.Failing, "k3") {
			t.Fatalf("the gate reads %+v (%v) from the parent's view holding %s's success; want k3 read and not failing", results, gateErr, checkStatesJob)
		}
	})
}
