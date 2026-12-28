package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// countAs is the number that statement counts for login's request.
func (f accessFixture) countAs(t *testing.T, login, statement string, args ...any) int {
	t.Helper()
	served := directServer(f.deps)
	served.deps.Store = storetest.Request(t, f.database)
	ctx := served.requestContext(withRequestViewer(t.Context(), model.BrowserActor(login)))
	var count int
	if err := served.deps.Store.Pool.QueryRow(ctx, statement, args...).Scan(&count); err != nil {
		t.Fatalf("count as %s: %v", login, err)
	}
	return count
}

func (f itemConsumerFixture) previewPass(t *testing.T, login, check, sha string) *httptest.ResponseRecorder {
	t.Helper()
	return f.send(t, http.MethodPost, "/api/v1/issues/"+f.visible+"/results/dry-run", resultBody(check, "pass", sha, map[string]any{"role": ""}), login)
}

// refusedPass gives the words with which each route that takes or previews a result refuses login's pass, by its path.
func (f itemConsumerFixture) refusedPass(t *testing.T, login, check, sha string) map[string]string {
	t.Helper()
	refusals := map[string]string{}
	for _, version := range []string{"v1", "v2"} {
		for _, route := range []string{"/results/dry-run", "/results"} {
			path := "/api/" + version + "/issues/" + f.visible + route
			response := f.send(t, http.MethodPost, path, resultBody(check, "pass", sha, map[string]any{"role": ""}), login)
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), apicode.CheckProvedByCI.Name()) {
				t.Errorf("POST %s as %s: %d %s, want 409 %s", path, login, response.Code, response.Body, apicode.CheckProvedByCI.Name())
			}
			refusals[path] = response.Body.String()
		}
	}
	return refusals
}

// TestAJobThatItsReporterMayNotReadIsNotAbsent gives the check's job a run under the name that the checks map holds for
// it. A pull request of the hidden project then takes the commit of the map, or of the run, which hides that row from the
// reporter.
func TestAJobThatItsReporterMayNotReadIsNotAbsent(t *testing.T) {
	sha := fmt.Sprintf("%040d", 7101)
	run := completedRun(17101, ciMapUnit, "success")
	recorded := func(t *testing.T) itemConsumerFixture {
		requireRelationshipSnapshotDatabase(t)
		f := newItemConsumerFixture(t)
		record := newCIRecordRig(t)
		record.attach(f.database.Pool)
		deliverCIRuns(t, record, itemConsumerRepo, sha, []map[string]any{run})
		return f
	}
	const maps, runs = `select count(*) from ci_check_maps`, `select count(*) from ci_check_runs`
	for _, test := range []struct {
		name, hiddenHead, hiddenRows string
		serve                        func(*testing.T) itemConsumerFixture
		namesTheMap                  bool
	}{
		{name: "a map beside the event record", hiddenHead: ciMapCommit, hiddenRows: maps, serve: recorded},
		{name: "a run of the event record", hiddenHead: sha, hiddenRows: runs, serve: recorded},
		{name: "a map beside the listener's record", hiddenHead: ciMapCommit, hiddenRows: maps, namesTheMap: true,
			serve: func(t *testing.T) itemConsumerFixture {
				f, github := newLegacyItemConsumerFixture(t)
				github.set(itemConsumerRepo, sha, run)
				github.record.unmarked("acme", "widgets", 7101, sha, ciMapUnit, 17101, "completed", "success")
				// The rig's listener claims without verifying, and the settlement of such a claim proves no absence.
				settled := github.record.state("acme", "widgets", 7101, sha)
				settled.SettledHash = settled.Hash()
				if !verifiedCIRecord(&settled) {
					t.Fatalf("the listener's record is not whole: %+v", settled)
				}
				value, err := json.Marshal(settled)
				if err != nil {
					t.Fatal(err)
				}
				github.record.put("acme", "widgets", 7101, sha, string(value))
				return f
			}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := test.serve(t)
			seedExec(t, f.database, "let the visible project alone name the repository", `update projects set default_repo = null where key = 'ITEMHIDE'`)
			uploadDocument(t, f.handler, "/api/v1/issues/"+f.visible, "verification.md", ciMapCheck)
			f.makePrivate(t, "ITEMHIDE")
			requireTaken(t, "preview a pass while no map names the job's run", f.previewPass(t, accessFull, "c1", sha), http.StatusOK)

			storeCIJobMap(t, f.database, ciMapUnit)
			if f.countAs(t, accessFull, test.hiddenRows) == 0 {
				t.Fatal("the reporter reads no row before the hidden pull request takes its commit, so nothing gets hidden")
			}
			shown := f.refusedPass(t, accessFull, "c1", sha)

			writeHeadOnBase(t, f.database, itemConsumerRepo, 7106, test.hiddenHead, "open", f.hidden, "main")
			f.settleClaims(t)
			if count := f.countAs(t, accessFull, test.hiddenRows); count != 0 {
				t.Fatalf("the reporter still reads %d rows, so the refusals below prove nothing", count)
			}
			for path, refusal := range f.refusedPass(t, accessFull, "c1", sha) {
				switch {
				case test.namesTheMap && !strings.Contains(shown[path], ciMapUnit):
					t.Errorf("%s names no mapped job while the map is readable, so its absence proves nothing: %s", path, shown[path])
				case test.namesTheMap && strings.Contains(refusal, ciMapUnit):
					t.Errorf("%s names a job of the hidden map: %s", path, refusal)
				case !test.namesTheMap && refusal != shown[path]:
					t.Errorf("%s refuses with %s, and with the row readable it refused with %s", path, refusal, shown[path])
				}
			}
			for path, refusal := range f.refusedPass(t, accessOwner, "c1", sha) {
				if refusal != shown[path] {
					t.Errorf("%s refuses a member of the hidden project with %s, want %s", path, refusal, shown[path])
				}
			}
			if stored := f.countAs(t, accessOwner, `select count(*) from check_results`); stored != 0 {
				t.Errorf("the refused passes stored %d results, want none", stored)
			}
		})
	}
}

func TestACommitOfTwoRepositoriesNeedsAScopeWhereItsReporterReadsOne(t *testing.T) {
	requireRelationshipSnapshotDatabase(t)
	f := newItemConsumerFixture(t)
	record := newCIRecordRig(t)
	record.attach(f.database.Pool)
	const elsewhere, number = "acme/vault", 7171
	sha := fmt.Sprintf("%040d", 7101)
	deliverCIRuns(t, record, itemConsumerRepo, sha, []map[string]any{completedRun(17101, "lint", "success")})
	uploadDocument(t, f.handler, "/api/v1/issues/"+f.visible, "verification.md",
		ciCheckBlock("proved", ciCheckKept)+"\n"+ciCheckBlock("scoped", ciCheckKept+` ci_repo="`+itemConsumerRepo+`"`))
	requireTaken(t, "preview a pass at a commit of one repository", f.previewPass(t, accessFull, "proved", sha), http.StatusOK)

	writeHeadOnBase(t, f.database, elsewhere, number, sha, "open", f.visible, "main")
	seedExec(t, f.database, "let the hidden issue claim the second pull request", `insert into issue_external_links (issue_key, url, kind)
		values ($1, $2, 'url')`, f.hidden, fmt.Sprintf("https://github.com/%s/pull/%d", elsewhere, number))
	f.settleClaims(t)
	const both, oneNamed = "belongs to pull requests in both ", "belongs to pull requests in more than one repository; scope the check with ci_repo"
	refuses := func(login, words string) {
		t.Helper()
		for path, refusal := range f.refusedPass(t, login, "proved", sha) {
			if !strings.Contains(refusal, "commit "+sha+" "+words) {
				t.Errorf("%s refuses %s with %s, want %q", path, login, refusal, words)
			}
			if words == oneNamed && (strings.Contains(refusal, elsewhere) || strings.Contains(refusal, fmt.Sprint(number))) {
				t.Errorf("%s names the hidden pull request or its repository to %s: %s", path, login, refusal)
			}
		}
	}
	refuses(accessFull, both)

	f.makePrivate(t, "ITEMHIDE")
	if count := f.countAs(t, accessFull, `select count(*) from pull_request_heads where repo = $1`, elsewhere); count != 0 {
		t.Fatalf("the reporter still reads %d heads of %s, so the refusal below proves nothing", count, elsewhere)
	}
	refuses(accessOwner, both)
	refuses(accessFull, oneNamed)
	requireTaken(t, "preview a pass of the check that names its repository", f.previewPass(t, accessFull, "scoped", sha), http.StatusOK)
}
