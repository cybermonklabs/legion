package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	standingRepo      = "acme/widgets"
	standingVault     = "acme/vault"
	standingLiveCheck = ":::check{#live when=\"after_merge\" subject=\"production\" program=\"renderer\"}\nThe running program answers.\n:::\n"
	standingVaultLive = ":::check{#live ci_repo=\"acme/vault\" when=\"default_branch\" subject=\"production\" program=\"renderer\"}\n" +
		"The running program answers.\n:::\n"
)

type standingFixture struct {
	accessFixture
	visible, hidden string
}

func newStandingFixture(t *testing.T) standingFixture {
	t.Helper()
	return newMeasuredStandingFixture(t, nil)
}

func newMeasuredStandingFixture(t *testing.T, registry *metrics.Registry) standingFixture {
	t.Helper()
	options := resultsGitHubOptions(t, map[string]bool{standingRepo: true, standingVault: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "behind" })
	options.metrics = registry
	return newStandingFixtureOn(t, options)
}

func newStandingFixtureOn(t *testing.T, options testServerOptions) standingFixture {
	t.Helper()
	requireRelationshipSnapshotDatabase(t)
	f := standingFixture{accessFixture: newAccessFixture(t, options)}
	f.visible, f.hidden = f.project(t, "CHKOPEN"), f.project(t, "CHKHIDE")
	seedExec(t, f.database, "open one repository to each project", `update projects
		set default_repo = case key when 'CHKOPEN' then $1 else $2 end where key in ('CHKOPEN', 'CHKHIDE')`, standingRepo, standingVault)
	wantStatus(t, "list the limited member on the visible project", f.send(t, http.MethodPut,
		"/api/v2/projects/CHKOPEN/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK)
	return f
}

func (f standingFixture) deploy(t *testing.T, repo, commit string) {
	t.Helper()
	postDeploy(t, f.handler, map[string]any{"repo": repo, "program": "renderer", "commit": commit}, http.StatusCreated)
}

func (f standingFixture) pass(t *testing.T, issue, commit string) string {
	t.Helper()
	response := f.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/results",
		resultBody("live", "pass", commit, map[string]any{"role": ""}), accessOwner)
	requireTaken(t, "record a pass of the live check", response, http.StatusCreated)
	return decodeBody[recordedResult](t, response).Result.ID
}

func (f standingFixture) read(t *testing.T, version, issue, login string) (liveCheckAnswer, string) {
	t.Helper()
	path := "/api/v1/issues/" + issue + "/results"
	if version == "v2" {
		path = "/api/v2/issues/" + issue + "/checks"
	}
	response := f.send(t, http.MethodGet, path, nil, login)
	requireTaken(t, "read the live check as "+login, response, http.StatusOK)
	answer := decodeBody[struct {
		Checks []liveCheckAnswer `json:"checks"`
		Items  []liveCheckAnswer `json:"items"`
	}](t, response)
	checks := slices.Concat(answer.Checks, answer.Items)
	if len(checks) != 1 || checks[0].BlockID != "live" {
		t.Fatalf("%s checks as %s = %s, want the live check alone", version, login, response.Body)
	}
	return checks[0], response.Body.String()
}

// judge answers the issue's live check as the results read does, once prepare has changed what its
// reader holds.
func (f standingFixture) judge(
	t *testing.T, issue, login string, prepare func(context.Context, *comparisonReader, displaymodel.CheckBlock),
) displaymodel.CheckBlock {
	t.Helper()
	served := directServer(f.deps)
	served.deps.Store = storetest.Request(t, f.database)
	pool := served.deps.Store.Pool
	ctx := withRequestViewer(served.requestContext(t.Context()), model.BrowserActor(login))
	artifact, held, err := served.verificationDocument(ctx, pool, issue, "")
	if err != nil || !held {
		t.Fatalf("read the Verification document of %s as %s: held=%t %v", issue, login, held, err)
	}
	checks, err := checkBlocksOf(ctx, pool, served.deps.Docs, artifact, nil)
	if err != nil || len(checks) != 1 {
		t.Fatalf("read the check of %s as %s: %+v %v", issue, login, checks, err)
	}
	recorded, err := loadCheckResults(ctx, pool, artifact.ID)
	if err != nil {
		t.Fatal(err)
	}
	checks[0].Results = recorded[checks[0].BlockID]
	reader := newComparisonReader(served, noCommitNamed, false, map[string]repositoryAnswer{})
	reader.captureItemIdentities = true
	prepare(ctx, reader, checks[0])
	reader.learn(ctx, checks)
	if err := reader.answer(ctx, &checks[0]); err != nil {
		t.Fatal(err)
	}
	return checks[0]
}

func asTheReaderStarts(context.Context, *comparisonReader, displaymodel.CheckBlock) {}

func (f standingFixture) liveIssue(t *testing.T, hiddenHead bool) (early, other, pass string) {
	t.Helper()
	uploadDocument(t, f.handler, "/api/v1/issues/"+f.visible, "verification.md", standingLiveCheck)
	writeKnownMergeOnBase(t, f.database, standingRepo, 101, headCommit, f.visible, "main", afterMergeM)
	if hiddenHead {
		writeHeadOnBase(t, f.database, standingRepo, 102, afterMergeC1, "open", f.hidden, "main")
	}
	early, other = f.pass(t, f.visible, afterMergeC1), f.pass(t, f.visible, afterMergeC2)
	f.deploy(t, standingRepo, afterMergeC1)
	return early, other, f.pass(t, f.visible, afterMergeC1)
}

func TestACheckStandsOnADeployItsReaderMayNotRead(t *testing.T) {
	for _, reader := range []struct {
		name, login string
		private     bool
	}{
		{"a limited member while every project is public", accessRestricted, false},
		{"a full member outside the project whose pull request heads the deploy", accessFull, true},
	} {
		t.Run(reader.name, func(t *testing.T) {
			f := newStandingFixture(t)
			early, other, pass := f.liveIssue(t, reader.private)
			before := map[string]string{}
			for _, version := range []string{"v1", "v2"} {
				check, body := f.read(t, version, f.visible, accessFull)
				before[version] = body
				if check.PassStands.Deploy == nil || check.PassStands.Deploy.Commit != afterMergeC1 || check.PassStands.Commit != afterMergeC1 {
					t.Errorf("%s as a full member while every project is public = %+v, want the deploy", version, check.PassStands)
				}
			}
			if reader.private {
				f.makePrivate(t, "CHKHIDE")
			}
			for _, version := range []string{"v1", "v2"} {
				check, body := f.read(t, version, f.visible, reader.login)
				stands := check.PassStands
				if stands.Answer != model.PassStandsYes || !slices.Equal(stands.Results, []string{pass}) {
					t.Errorf("%s as %s = %+v, want yes by the pass %s", version, reader.login, stands, pass)
				}
				if stands.Deploy != nil || stands.Commit != "" || strings.Contains(body, `"deployed_at"`) {
					t.Errorf("%s as %s holds a field of the hidden deploy: %s", version, reader.login, body)
				}
				requireNotCounted(t, check, early, notCountedByAHiddenDeploy)
				requireNotCounted(t, check, other, notCountedByAHiddenDeploy)
				requireNotCounted(t, check, pass, "")

				authorized, authorizedBody := f.read(t, version, f.visible, accessOwner)
				if authorizedBody != before[version] {
					t.Errorf("%s as a reader of every row changed:\n%s\nwant\n%s", version, authorizedBody, before[version])
				}
				requireNotCounted(t, authorized, early, "it was recorded before the current deploy of the program this check reads")
				requireNotCounted(t, authorized, other, "it names a commit that the current deploy of the program this check reads does not run")
			}

			judged := f.judge(t, f.visible, reader.login, asTheReaderStarts)
			if judged.PassStands.Answer != model.PassStandsYes || judged.PassStands.Deploy != nil {
				t.Fatalf("the direct read as %s = %+v, want the route's answer", reader.login, judged.PassStands)
			}
			unowned := f.judge(t, f.visible, reader.login, func(_ context.Context, c *comparisonReader, _ displaymodel.CheckBlock) {
				c.facts.opened = map[string]bool{standingRepo: false}
			})
			if unowned.PassStands.Answer == model.PassStandsYes ||
				closeChecksRefusal(f.visible, issueCheckResults{Checks: []displaymodel.CheckBlock{unowned}}) == nil {
				t.Errorf("control, no owner read: %+v, want an answer that refuses the close", unowned.PassStands)
			}
			unblanked := f.judge(t, f.visible, reader.login, func(ctx context.Context, c *comparisonReader, check displaymodel.CheckBlock) {
				c.judgeLiveDeploys(ctx, check)
				clear(c.hiddenDeploys)
			})
			if unblanked.PassStands.Deploy == nil || unblanked.PassStands.Deploy.Commit != afterMergeC1 {
				t.Errorf("control, no blanking: %+v, want the hidden deploy to leak", unblanked.PassStands)
			}
		})
	}
}

func TestAnIssueClosesOnADeployItsCloserMayNotRead(t *testing.T) {
	for _, closer := range []struct {
		name, login string
		private     bool
	}{{"limited member", accessRestricted, false}, {"full member", accessFull, true}} {
		for _, version := range []string{"v1", "v2"} {
			t.Run(closer.name+" on "+version, func(t *testing.T) {
				f := newStandingFixture(t)
				f.liveIssue(t, closer.private)
				if closer.private {
					f.makePrivate(t, "CHKHIDE")
				}
				response := f.send(t, http.MethodPatch, "/api/"+version+"/issues/"+f.visible, map[string]any{"status": "done"}, closer.login)
				requireTaken(t, "close the issue whose production check passed", response, http.StatusOK)
				if strings.Contains(response.Body.String(), `"deployed_at"`) || strings.Contains(response.Body.String(), afterMergeC1) {
					t.Errorf("the close answers a field of the hidden deploy: %s", response.Body)
				}
				closeCheckStatus(t, f.database, f.visible, "done", true)
			})
		}
	}
}

func TestACheckOfARepositoryNoVisibleProjectOpensReadsNothingRecorded(t *testing.T) {
	f := newStandingFixture(t)
	uploadDocument(t, f.handler, "/api/v1/issues/"+f.visible, "verification.md", standingVaultLive)
	f.deploy(t, standingVault, afterMergeC1)
	pass := f.pass(t, f.visible, afterMergeC1)
	seedExec(t, f.database, "place the guessed commit in the hidden repository",
		`update check_results set commit_repo = $1 where id = $2::uuid`, standingVault, pass)
	before := map[string]string{}
	for _, version := range []string{"v1", "v2"} {
		var check liveCheckAnswer
		check, before[version] = f.read(t, version, f.visible, accessFull)
		if check.PassStands.Answer != model.PassStandsYes || check.PassStands.Deploy == nil {
			t.Errorf("%s as a full member while every project is public = %+v, want yes and the deploy", version, check.PassStands)
		}
	}
	f.makePrivate(t, "CHKHIDE")
	recorded := map[string]string{}
	for _, login := range []string{accessFull, accessRestricted} {
		for _, version := range []string{"v1", "v2"} {
			var check liveCheckAnswer
			check, recorded[login+version] = f.read(t, version, f.visible, login)
			if check.PassStands.Answer != model.PassStandsUnknown || check.PassStands.Reason != "no_deploy" || check.PassStands.Deploy != nil {
				t.Errorf("%s as %s = %+v, want unknown for no_deploy", version, login, check.PassStands)
			}
			requireNotCounted(t, check, pass, "")
		}
		unlimited := f.judge(t, f.visible, login, func(_ context.Context, c *comparisonReader, _ displaymodel.CheckBlock) {
			c.facts.opened = map[string]bool{standingVault: true}
		})
		if unlimited.PassStands.Answer != model.PassStandsYes {
			t.Errorf("control, no repository limit: %+v as %s, want the guessed commit confirmed", unlimited.PassStands, login)
		}
	}
	for _, version := range []string{"v1", "v2"} {
		if _, body := f.read(t, version, f.visible, accessOwner); body != before[version] {
			t.Errorf("%s as a reader of every row changed:\n%s\nwant\n%s", version, body, before[version])
		}
	}
	seedExec(t, f.database, "record no deploy in the hidden repository", `delete from deploys where repo = $1`, standingVault)
	seedExec(t, f.database, "record no branch commit in the hidden repository", `delete from branch_commits where repo = $1`, standingVault)
	for _, login := range []string{accessFull, accessRestricted} {
		for _, version := range []string{"v1", "v2"} {
			if _, body := f.read(t, version, f.visible, login); body != recorded[login+version] {
				t.Errorf("%s as %s with nothing recorded:\n%s\nwant the answer given while it was:\n%s", version, login, body, recorded[login+version])
			}
		}
	}
}

func TestACheckOfARepositoryNoProjectNamesIsJudgedForAFullMemberAlone(t *testing.T) {
	f := newStandingFixture(t)
	seedExec(t, f.database, "let no project name the repository", `update projects set default_repo = null where key = 'CHKHIDE'`)
	uploadDocument(t, f.handler, "/api/v1/issues/"+f.visible, "verification.md", standingVaultLive)
	writeHeadOnBase(t, f.database, standingVault, 9, afterMergeC1, "open", "", "main")
	seedExec(t, f.database, "name the hidden issue in the pull request's title",
		`update pull_request_heads set title = $1 where repo = $2 and number = 9`, f.hidden+" work", standingVault)
	f.deploy(t, standingVault, afterMergeC1)
	pass := f.pass(t, f.visible, afterMergeC1)
	seedExec(t, f.database, "place the pass's commit in the repository",
		`update check_results set commit_repo = $1 where id = $2::uuid`, standingVault, pass)
	f.settleClaims(t)
	f.makePrivate(t, "CHKHIDE")
	for _, version := range []string{"v1", "v2"} {
		check, body := f.read(t, version, f.visible, accessFull)
		if check.PassStands.Answer != model.PassStandsYes || check.PassStands.Deploy != nil || strings.Contains(body, `"deployed_at"`) {
			t.Errorf("%s as a full member = %s, want yes with no field of the hidden deploy", version, body)
		}
		check, body = f.read(t, version, f.visible, accessRestricted)
		if check.PassStands.Answer != model.PassStandsUnknown || check.PassStands.Reason != "no_deploy" {
			t.Errorf("%s as a limited member = %s, want unknown for no_deploy", version, body)
		}
	}
	unowned := f.judge(t, f.visible, accessFull, func(_ context.Context, c *comparisonReader, _ displaymodel.CheckBlock) {
		c.facts.opened = map[string]bool{standingVault: false}
	})
	if unowned.PassStands.Answer == model.PassStandsYes {
		t.Errorf("control, read as the caller: %+v, want no standing pass", unowned.PassStands)
	}
}

func TestACloseRefusedByACheckThatDoesNotCountIsCounted(t *testing.T) {
	registry := metrics.New()
	f := newMeasuredStandingFixture(t, registry)
	requireCounted := func(what string, want int) {
		t.Helper()
		got := "0"
		for line := range strings.Lines(scrape(t, registry)) {
			if value, held := strings.CutPrefix(line, uncountedCloseRefusalsMetric+" "); held {
				got = strings.TrimSpace(value)
			}
		}
		if got != strconv.Itoa(want) {
			t.Errorf("after %s the metric holds %s uncounted refusals, want %d", what, got, want)
		}
	}
	closeAs := func(issue, login string) *httptest.ResponseRecorder {
		t.Helper()
		return f.send(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"}, login)
	}
	failing := createdIssue(t, "file an issue whose check has no pass", f.send(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "CHKOPEN", "title": "No pass"}, accessOwner)).Key
	uploadDocument(t, f.handler, "/api/v1/issues/"+failing, "verification.md", standingLiveCheck)
	writeKnownMergeOnBase(t, f.database, standingRepo, 103, headCommit, failing, "main", afterMergeM)
	uploadDocument(t, f.handler, "/api/v1/issues/"+f.visible, "verification.md", standingVaultLive)
	writeKnownMergeOnBase(t, f.database, standingRepo, 104, afterMergeC2, f.visible, "main", afterMergeM)
	// The check reads the vault, so a pass there counts only past a merge of the issue there.
	writeKnownMergeOnBase(t, f.database, standingVault, 9, headCommit, "", "main", afterMergeM)
	seedExec(t, f.database, "link the hidden repository's merged pull request", `insert into issue_external_links (issue_key, url, kind)
		values ($1, $2, 'url')`, f.visible, "https://github.com/"+standingVault+"/pull/9")
	f.deploy(t, standingVault, afterMergeC1)
	pass := f.pass(t, f.visible, afterMergeC1)
	seedExec(t, f.database, "place the pass's commit in the hidden repository",
		`update check_results set commit_repo = $1 where id = $2::uuid`, standingVault, pass)
	f.makePrivate(t, "CHKHIDE")

	closeCheckRefusal(t, closeAs(failing, accessFull), http.StatusConflict, closeCheckNotPassing, "live")
	requireCounted("a refusal by a check of an open repository", 0)
	f.send(t, http.MethodPost, "/api/v1/issues/"+f.visible+"/status-change", map[string]any{"status": "done", "dry_run": true}, accessFull)
	requireCounted("a dry run", 0)
	closeCheckRefusal(t, closeAs(f.visible, accessFull), http.StatusConflict, closeCheckNotPassing, "live")
	requireCounted("a refusal by a check of the hidden repository", 1)
	closeCheckRefusal(t, f.send(t, http.MethodPost, "/api/v1/issues/"+f.visible+"/status-change", map[string]any{"status": "done"}, accessFull),
		http.StatusConflict, closeCheckNotPassing, "live")
	requireCounted("the same refusal of a status change", 2)
	requireTaken(t, "close as a reader for whom the check counts", closeAs(f.visible, accessOwner), http.StatusOK)
	requireCounted("a close that is taken", 2)
}

func TestAMergeInARepositoryNoVisibleProjectOpensHoldsNoClose(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			f := newStandingFixture(t)
			uploadDocument(t, f.handler, "/api/v1/issues/"+f.visible, "verification.md", ciCheckBlock("k1", ciCheckOrdinary))
			writeKnownMergeOnBase(t, f.database, standingVault, 9, headCommit, "", "main", afterMergeM)
			seedExec(t, f.database, "link the hidden repository's pull request", `insert into issue_external_links (issue_key, url, kind)
				values ($1, $2, 'url')`, f.visible, "https://github.com/"+standingVault+"/pull/9")
			f.makePrivate(t, "CHKHIDE")
			path := "/api/" + version + "/issues/" + f.visible
			held := f.send(t, http.MethodPatch, path, map[string]any{"status": "done"}, accessOwner)
			closeCheckRefusal(t, held, http.StatusConflict, closeCheckNotPassing, "k1")
			closed := f.send(t, http.MethodPatch, path, map[string]any{"status": "done"}, accessFull)
			requireTaken(t, "close with only a hidden merge", closed, http.StatusOK)
			closeCheckStatus(t, f.database, f.visible, "done", true)
		})
	}
}

func TestAStoredAnswerOnACommitCountsWhereItsRowIsClosed(t *testing.T) {
	const hiddenHead, unknown = afterMergeC1, afterMergeC2
	var compared, askedPulls atomic.Int32
	f := newStandingFixtureOn(t, resultsGitHubOptions(t, map[string]bool{standingRepo: true, standingVault: true}, nil, "main",
		func(string, string) (int, string) {
			compared.Add(1)
			return http.StatusOK, "diverged"
		},
		gitHubRoute{"GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
			askedPulls.Add(1)
			fmt.Fprint(w, `[]`)
		}}))
	writeHeadOnBase(t, f.database, standingRepo, 102, hiddenHead, "open", f.hidden, "main")
	f.settleClaims(t)
	f.makePrivate(t, "CHKHIDE")
	for _, login := range []string{accessFull, accessRestricted, accessOwner} {
		for _, commit := range []struct{ name, sha string }{
			{"the head of a hidden pull request", hiddenHead}, {"a commit of no stored pull request", unknown},
		} {
			t.Run(login+" at "+commit.name, func(t *testing.T) {
				served := directServer(f.deps)
				served.deps.Store = storetest.Request(t, f.database)
				pool, facts, now := served.deps.Store.Pool, &standingFacts{server: served}, served.resultsNow()
				ctx := withRequestViewer(served.requestContext(t.Context()), model.BrowserActor(login))
				requireClosed := func(table string) {
					t.Helper()
					var rows int
					if err := pool.QueryRow(ctx, `select count(*) from `+table+` where sha = $1`, commit.sha).Scan(&rows); err != nil {
						t.Fatal(err)
					}
					if commit.sha == hiddenHead && (rows == 0) != (login != accessOwner) {
						t.Fatalf("%s reads %d rows of %s at the hidden head", login, rows, table)
					}
				}

				seedExec(t, f.database, "store no answer yet", `delete from branch_commits where sha = $1`, commit.sha)
				compared.Store(0)
				writer := newComparisonReader(served, noCommitNamed, false, map[string]repositoryAnswer{})
				if answer := writer.onBranch(ctx, standingRepo, "main", commit.sha); answer != delivery.BranchDoesNotCarry || compared.Load() != 1 {
					t.Fatalf("the first comparison answers %v after %d requests, want a no after one", answer, compared.Load())
				}
				requireClosed("branch_commits")
				key := [3]string{standingRepo, "main", commit.sha}
				if current, err := writer.commits[key].stillCurrent(ctx, facts, pool, key, now); err != nil || !current {
					t.Errorf("the write that compared takes its own answer for changed: current=%t %v", current, err)
				}
				for _, readOnly := range []bool{false, true} {
					again := newComparisonReader(served, noCommitNamed, readOnly, map[string]repositoryAnswer{})
					if answer := again.onBranch(ctx, standingRepo, "main", commit.sha); answer != delivery.BranchDoesNotCarry || compared.Load() != 1 {
						t.Errorf("read only %t: the stored no answers %v after %d requests, want a no and no further one", readOnly, answer, compared.Load())
					}
				}

				learns := func() int32 {
					askedPulls.Store(0)
					fresh := directServer(f.deps)
					fresh.deps.Store = served.deps.Store
					reader := newComparisonReader(fresh, noCommitNamed, true, map[string]repositoryAnswer{})
					reader.learn(ctx, []displaymodel.CheckBlock{{IssueKey: f.visible, BlockID: "k1", When: docs.CheckWhenBeforeMerge,
						Results: []displaymodel.CheckResult{{CheckIssueKey: f.visible, CommitSHA: commit.sha}}}})
					return askedPulls.Load()
				}
				seedExec(t, f.database, "store no answered read yet", `delete from commit_pull_reads where sha = $1`, commit.sha)
				if asked := learns(); commit.sha == unknown && asked != 1 {
					t.Fatalf("control, nothing stored: %d requests for the pull requests of the commit, want one", asked)
				}
				if err := delivery.RecordCommitPullAnswered(t.Context(), f.database.Pool, standingRepo, commit.sha,
					now.Add(delivery.CommitPullReadStaleAfter), now, false); err != nil {
					t.Fatal(err)
				}
				requireClosed("commit_pull_reads")
				if answered, err := facts.answeredCommitPulls(ctx, pool, []string{commit.sha}, now); err != nil || len(answered) != 1 {
					t.Errorf("the answered reads of the commit are %v, %v, want the stored one", answered, err)
				}
				if asked := learns(); asked != 0 {
					t.Errorf("%d requests for the pull requests of a commit whose read is stored, want none", asked)
				}
			})
		}
	}
}

func TestACheckProvedByHiddenCIStandsAndNamesNoRun(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	f := newItemConsumerFixture(t)
	uploadDocument(t, f.handler, "/api/v1/issues/"+f.visible, "verification.md", ciCheckBlock("proved", ciCheckKept))
	record := newCIRecordRig(t)
	record.attach(f.database.Pool)
	for _, number := range itemConsumerNumbers {
		deliverCIRuns(t, record, itemConsumerRepo, fmt.Sprintf("%040d", number),
			[]map[string]any{completedRun(int64(number+10000), ciCheckRun, "success")})
	}
	f.makePrivate(t, "ITEMHIDE")
	const run = ciResultIDPrefix + "17101"
	read := func(t *testing.T, login string, shown bool) {
		t.Helper()
		for _, path := range []string{"/api/v1/issues/" + f.visible + "/results", "/api/v2/issues/" + f.visible + "/checks"} {
			response := f.send(t, http.MethodGet, path, nil, login)
			requireTaken(t, "read the check CI proves", response, http.StatusOK)
			answer := decodeBody[struct {
				Checks []displaymodel.CheckBlock `json:"checks"`
				Items  []displaymodel.CheckBlock `json:"items"`
			}](t, response)
			checks := slices.Concat(answer.Checks, answer.Items)
			if len(checks) != 1 || checks[0].PassStands.Answer != model.PassStandsYes {
				t.Fatalf("%s as %s = %s, want a standing pass", path, login, response.Body)
			}
			at := slices.IndexFunc(checks[0].PassStands.Subjects, func(subject model.PassStandsSubject) bool {
				return subject.Basis.PullRequest != nil && *subject.Basis.PullRequest == 7101
			})
			if at < 0 {
				t.Fatalf("%s as %s lost the readable pull request: %s", path, login, response.Body)
			}
			if named := checks[0].PassStands.Subjects[at].CI != nil; named != shown || strings.Contains(response.Body.String(), run) != shown {
				t.Errorf("%s as %s names #7101's CI run: %t, want %t: %s", path, login, named, shown, response.Body)
			}
		}
	}
	read(t, accessFull, true)
	writeHeadOnBase(t, f.database, itemConsumerRepo, 7106, fmt.Sprintf("%040d", 7101), "open", f.hidden, "main")
	f.settleClaims(t)
	read(t, accessFull, false)
	read(t, accessOwner, true)
}

func newLegacyItemConsumerFixture(t *testing.T) (itemConsumerFixture, *legacyEachHeadGitHub) {
	t.Helper()
	requireRelationshipSnapshotDatabase(t)
	github := newLegacyEachHeadGitHub()
	return newItemConsumerFixtureOn(t, resultsGitHubOfHeadsOptions(t, map[string]bool{itemConsumerRepo: true}, github)), github
}

// readableSubjects gives check the subject of #7101, which every reader may read, and the whole body, from each results
// route.
func (f itemConsumerFixture) readableSubjects(t *testing.T, login string, check func(path string, subject model.PassStandsSubject, body string)) {
	t.Helper()
	for _, path := range []string{"/api/v1/issues/" + f.visible + "/results", "/api/v2/issues/" + f.visible + "/checks"} {
		response := f.send(t, http.MethodGet, path, nil, login)
		requireTaken(t, "read the check CI proves", response, http.StatusOK)
		answer := decodeBody[struct {
			Checks []displaymodel.CheckBlock `json:"checks"`
			Items  []displaymodel.CheckBlock `json:"items"`
		}](t, response)
		checks := slices.Concat(answer.Checks, answer.Items)
		if len(checks) != 1 {
			t.Fatalf("%s as %s = %s, want one check", path, login, response.Body)
		}
		at := slices.IndexFunc(checks[0].PassStands.Subjects, func(subject model.PassStandsSubject) bool {
			return subject.Basis.PullRequest != nil && *subject.Basis.PullRequest == 7101
		})
		if at < 0 {
			t.Fatalf("%s as %s lost the readable pull request: %s", path, login, response.Body)
		}
		check(path, checks[0].PassStands.Subjects[at], response.Body.String())
	}
}

func TestLegacyCIDecidedByAHiddenChecksMapNamesNoRun(t *testing.T) {
	f, github := newLegacyItemConsumerFixture(t)
	seedExec(t, f.database, "let the visible project alone name the repository", `update projects set default_repo = null where key = 'ITEMHIDE'`)
	uploadDocument(t, f.handler, "/api/v1/issues/"+f.visible, "verification.md", ciMapCheck)
	storeCIJobMap(t, f.database, ciMapUnit)
	for _, number := range itemConsumerNumbers {
		sha := fmt.Sprintf("%040d", number)
		github.set(itemConsumerRepo, sha, completedRun(int64(number+10000), ciMapUnit, "success"))
		github.deliver(t, itemConsumerRepo, number, sha)
	}
	f.makePrivate(t, "ITEMHIDE")
	read := func(t *testing.T, login string, shown bool) {
		t.Helper()
		f.readableSubjects(t, login, func(path string, subject model.PassStandsSubject, body string) {
			if subject.Answer != model.PassStandsYes {
				t.Errorf("%s as %s answers %q for #7101, want the pass of the mapped job: %s", path, login, subject.Answer, body)
			}
			if named := subject.CI != nil; named != shown || strings.Contains(body, ciMapUnit) != shown || strings.Contains(body, ciResultIDPrefix) != shown {
				t.Errorf("%s as %s names #7101's CI: %t, want the mapped job and its run named %t: %s", path, login, named, shown, body)
			}
		})
	}
	read(t, accessFull, true)
	writeHeadOnBase(t, f.database, itemConsumerRepo, 7106, ciMapCommit, "open", f.hidden, "main")
	f.settleClaims(t)
	read(t, accessFull, false)
	read(t, accessOwner, true)
}

func TestLegacyCIAtACommitOfAHiddenPullRequestNamesNoNumber(t *testing.T) {
	f, github := newLegacyItemConsumerFixture(t)
	uploadDocument(t, f.handler, "/api/v1/issues/"+f.visible, "verification.md", ciCheckBlock("proved", ciCheckKept))
	for _, number := range itemConsumerNumbers {
		github.set(itemConsumerRepo, fmt.Sprintf("%040d", number), completedRun(int64(number+10000), ciCheckRun, "success"))
	}
	f.makePrivate(t, "ITEMHIDE")
	const noRecordOfTheReadable, hidden = "holds no record of " + itemConsumerRepo + " #7101", "#7105"
	shown := func(t *testing.T, login, detail string) {
		t.Helper()
		f.readableSubjects(t, login, func(path string, subject model.PassStandsSubject, body string) {
			if subject.CI == nil || subject.CI.Case != ciCaseReadFailed || !strings.Contains(subject.CI.Detail, detail) {
				t.Errorf("%s as %s gives #7101's CI as %+v, want a failed read whose detail holds %q: %s", path, login, subject.CI, detail, body)
			}
		})
	}
	shown(t, accessFull, noRecordOfTheReadable+" at ")

	// CI is read once for a commit, under the rule of its newest pull request, so the hidden one is made the older:
	// that rule alone would show the answer.
	seedExec(t, f.database, "move the hidden pull request to the readable one's commit", `update pull_request_heads
		set head_sha = $3, event_at = $4, checked_at = $4 where repo = $1 and number = $2`,
		itemConsumerRepo, 7105, fmt.Sprintf("%040d", 7101), f.at.Add(-time.Hour))
	f.readableSubjects(t, accessFull, func(path string, subject model.PassStandsSubject, body string) {
		if subject.CI != nil || strings.Contains(body, hidden) {
			t.Errorf("%s as %s gives #7101's CI as %+v, want none and no %s: %s", path, accessFull, subject.CI, hidden, body)
		}
	})
	shown(t, accessOwner, noRecordOfTheReadable+" and "+hidden+" at ")
}

// The pull request is stored under its repository's old name, and only the stored rename says that the hidden issue links
// the same one.
func TestLegacyCIOfAPullRequestHiddenUnderItsRepositorysNewNameIsNotAnswered(t *testing.T) {
	f, github := newLegacyItemConsumerFixture(t)
	uploadDocument(t, f.handler, "/api/v1/issues/"+f.visible, "verification.md", ciCheckBlock("proved", ciCheckKept))
	for _, number := range itemConsumerNumbers {
		sha := fmt.Sprintf("%040d", number)
		github.set(itemConsumerRepo, sha, completedRun(int64(number+10000), ciCheckRun, "success"))
		github.deliver(t, itemConsumerRepo, number, sha)
	}
	const newName = "acme/gadgets"
	seedExec(t, f.database, "link the pull request to the hidden issue by the new name", `insert into issue_external_links (issue_key, url, kind)
		values ($1, $2, 'url')`, f.hidden, "https://github.com/"+newName+"/pull/7101")
	f.makePrivate(t, "ITEMHIDE")
	f.settleClaims(t)
	read := func(t *testing.T, when, login string, shown bool) {
		t.Helper()
		for _, path := range []string{"/api/v1/issues/" + f.visible + "/results", "/api/v2/issues/" + f.visible + "/checks"} {
			response := f.send(t, http.MethodGet, path, nil, login)
			requireTaken(t, "read the check CI proves", response, http.StatusOK)
			for _, named := range []string{ciResultIDPrefix + "17101", ciRunURL(17101)} {
				if strings.Contains(response.Body.String(), named) != shown {
					t.Errorf("%s: %s as %s names %s: %t, want %t: %s", when, path, login, named, !shown, shown, response.Body)
				}
			}
		}
	}
	observe := func(key string, repository int, previous, now, queried string, day int) {
		t.Helper()
		source, action, visibility := "github_delivery", "renamed", ""
		if queried != "" {
			source, action, visibility = "repository_authority_rest", "", "PUBLIC"
		}
		seedExec(t, f.database, "store what GitHub said of a repository", `insert into github_repository_observations
			(source, source_key, repository_id, repository, previous_repository, queried_repository, action, visibility, observed_at, last_observed_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $9)`, source, key, repository, now, previous, queried, action, visibility,
			time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC))
	}
	read(t, "before the rename is stored", accessFull, true)
	observe("renamed", 9, itemConsumerRepo, newName, "", 1)
	read(t, "after the rename", accessFull, false)
	read(t, "after the rename", accessOwner, true)
	observe("reused", 12, "", "", itemConsumerRepo, 2)
	read(t, "once another repository uses the old name", accessFull, true)
}
