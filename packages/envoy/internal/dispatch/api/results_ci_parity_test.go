package api

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// TestEachFieldOfTheParityListIsCompared: one row for each field of the parity list:
// the ci member's state, case and result, and the derived result's verdict, observed text, actor,
// time and the run's URL. In each row GitHub lists one run of go-checks and the copy holds that run
// differing in the one fact the row's field is made of: the read counts one mismatch and records
// exactly the rows of the fields made of that fact, each with the copy's value and GitHub's. A
// conclusion makes the state, the verdict, the case and the observed text; the conclusion and the
// URL are each in the observed text too, so a missing run URL, of a passing run and of a failing
// one, is named in a row of its own.
func TestEachFieldOfTheParityListIsCompared(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	moved := ciParityCompletedAt.Add(time.Minute)
	for index, row := range []struct {
		name   string
		github map[string]any
		copied func(delivery.CopiedCheck) delivery.CopiedCheck
		want   map[string][2]string
	}{
		{"the state and the verdict", completedRun(11, ciParityRunName, "success"),
			func(c delivery.CopiedCheck) delivery.CopiedCheck { c.Conclusion = "failure"; return c },
			map[string][2]string{
				"ci.state": {"fail", "pass"}, "ci.case": {"failure", "success"}, "result.verdict": {"fail", "pass"},
				"result.observed": {ciParityObserved("failure", "", ciRunURL(11)), ciParityObserved("success", "", ciRunURL(11))},
			}},
		{"the case", completedRun(12, ciParityRunName, "failure"),
			func(c delivery.CopiedCheck) delivery.CopiedCheck { c.Conclusion = "timed_out"; return c },
			map[string][2]string{
				"ci.case":         {"timed_out", "failure"},
				"result.observed": {ciParityObserved("timed_out", "", ciRunURL(12)), ciParityObserved("failure", "", ciRunURL(12))},
			}},
		{"the result", completedRun(13, ciParityRunName, "success"),
			func(c delivery.CopiedCheck) delivery.CopiedCheck { c.ID = 14; return c },
			map[string][2]string{"ci.result": {"ci-run:14", "ci-run:13"}}},
		{"the observed text", completedRun(15, ciParityRunName, "success"),
			func(c delivery.CopiedCheck) delivery.CopiedCheck { c.Output.Summary = "3 tests failed"; return c },
			map[string][2]string{"result.observed": {
				ciParityObserved("success", "3 tests failed", ciRunURL(15)), ciParityObserved("success", "", ciRunURL(15)),
			}}},
		{"the actor", completedRun(16, ciParityRunName, "success"),
			func(c delivery.CopiedCheck) delivery.CopiedCheck { c.AppSlug = ""; return c },
			map[string][2]string{"result.actor_id": {"", "github-actions"}}},
		{"the time it completed", completedRun(17, ciParityRunName, "success"),
			func(c delivery.CopiedCheck) delivery.CopiedCheck { c.CompletedAt = moved; return c },
			map[string][2]string{"result.created_at": {moved.Format(time.RFC3339Nano), ciParityCompletedAt.Format(time.RFC3339Nano)}}},
		{"the run's URL", completedRun(18, ciParityRunName, "success"),
			func(c delivery.CopiedCheck) delivery.CopiedCheck { c.URL = ""; return c },
			map[string][2]string{
				"run.url":         {"", ciRunURL(18)},
				"result.observed": {ciParityObserved("success", "", ""), ciParityObserved("success", "", ciRunURL(18))},
			}},
		{"the run's URL on a failing run", completedRun(19, ciParityRunName, "failure"),
			func(c delivery.CopiedCheck) delivery.CopiedCheck { c.URL = ""; return c },
			map[string][2]string{
				"run.url":         {"", ciRunURL(19)},
				"result.observed": {ciParityObserved("failure", "", ""), ciParityObserved("failure", "", ciRunURL(19))},
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := rig.issue(t, "The field "+row.name)
			sha := fmt.Sprintf("%040x", 0xf1e1d000+index)
			rig.open(t, issue, 100+index, sha)
			rig.lists(sha, row.github)
			id := row.github["id"].(int64)
			rig.revise(t, ciParityRevision(sha, 1, row.copied(ciCopiedRun(id, row.github["conclusion"].(string)))))
			rig.wantOutcome(t, row.name, issue, "mismatch")
			rig.wantFields(t, row.name, issue, sha, row.want)
		})
	}
}

// TestAU0000InGitHubsAnswerIsComparedAsTheCopyStoresIt: GitHub lists a run of go-checks whose
// output holds U+0000, and the copy holds that run as its consumer stores it, with U+FFFD in place
// of each U+0000, since PostgreSQL's text refuses U+0000. Where the run is the same, the read
// counts a match and records nothing. Where the copy holds the run failed, the read counts a
// mismatch and records each field that differs, GitHub's observed text with U+FFFD in place of each
// U+0000, so the record a mismatch writes can hold it.
func TestAU0000InGitHubsAnswerIsComparedAsTheCopyStoresIt(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	const stored = "go-checks\uFFFD\nbefore\uFFFDafter"
	for index, row := range []struct {
		name, copied, outcome string
		want                  func(url string) map[string][2]string
	}{
		{"the same run", "success", "match", func(string) map[string][2]string { return map[string][2]string{} }},
		{"a run the copy holds failed", "failure", "mismatch", func(url string) map[string][2]string {
			return map[string][2]string{
				"ci.state": {"fail", "pass"}, "ci.case": {"failure", "success"}, "result.verdict": {"fail", "pass"},
				"result.observed": {ciParityObserved("failure", stored, url), ciParityObserved("success", stored, url)},
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := rig.issue(t, "U+0000 in GitHub's answer: "+row.name)
			sha := fmt.Sprintf("%040x", 0xf0d0000+index)
			rig.open(t, issue, 600+index, sha)
			id := int64(330 + index)
			listed := completedRun(id, ciParityRunName, "success")
			listed["output"] = map[string]any{"title": "go-checks\x00", "summary": "before\x00after"}
			rig.lists(sha, listed)
			copied := ciCopiedRun(id, row.copied)
			copied.Output = cievidence.Output{Title: "go-checks\uFFFD", Summary: "before\uFFFDafter"}
			rig.revise(t, ciParityRevision(sha, 1, copied))
			rig.wantOutcome(t, row.name, issue, row.outcome)
			rig.wantFields(t, row.name, issue, sha, row.want(ciRunURL(id)))
		})
	}
}

// TestEachCaseOfTheParityListIsCompared: one row for each case of the parity list, each an issue
// of its own whose one head the copy holds as intake publishes it: an unsettled head, whose run is in
// progress in GitHub and in the copy, matches; a merged head older than seven days, its revision as
// old, matches; an unresolved pair is unresolved until a reread settles it, and then matches; and a
// newer fail stays a fail when an old pass of the name arrives after expiry, so it matches before
// and after.
func TestEachCaseOfTheParityListIsCompared(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	month := time.Now().UTC().Add(-30 * 24 * time.Hour)
	sha := func(index int) string { return fmt.Sprintf("%040x", 0xca5e0000+index) }
	// step is the revisions the copy is given before one read of a row, and the outcome of that read.
	type step struct {
		revise func(sha string) []delivery.CIHeadRevision
		want   string
	}
	for index, row := range []struct {
		name   string
		merged bool
		runs   []map[string]any
		steps  []step
	}{
		{"an unsettled head", false, []map[string]any{pendingRun(21, ciParityRunName, "in_progress")}, []step{
			{func(sha string) []delivery.CIHeadRevision {
				rev := ciParityRevision(sha, 1, ciCopiedPending(21, "in_progress"))
				rev.Settled = false
				return []delivery.CIHeadRevision{rev}
			}, "match"},
		}},
		{"a merged head older than seven days", true, []map[string]any{completedRun(22, ciParityRunName, "success")}, []step{
			{func(sha string) []delivery.CIHeadRevision {
				rev := ciParityRevision(sha, 1, ciCopiedRun(22, "success"))
				rev.RevisionAt = month
				return []delivery.CIHeadRevision{rev}
			}, "match"},
		}},
		{"an unresolved pair that a reread settles", false, []map[string]any{completedRun(23, ciParityRunName, "success")}, []step{
			{func(sha string) []delivery.CIHeadRevision {
				unresolved := ciCopiedRun(23, "success")
				unresolved.Unresolved = true
				return []delivery.CIHeadRevision{ciParityRevision(sha, 1, unresolved)}
			}, "unresolved"},
			{func(sha string) []delivery.CIHeadRevision {
				return []delivery.CIHeadRevision{ciParityRevision(sha, 2, ciReadAnswerOf(ciCopiedRun(23, "success")))}
			}, "match"},
		}},
		{"a newer fail that stays a fail when an old pass arrives after expiry", false,
			[]map[string]any{completedRun(24, ciParityRunName, "success"), completedRun(25, ciParityRunName, "failure")}, []step{
				{func(sha string) []delivery.CIHeadRevision {
					return []delivery.CIHeadRevision{ciParityRevision(sha, 1, ciCopiedRun(25, "failure"))}
				}, "match"},
				{func(sha string) []delivery.CIHeadRevision {
					return []delivery.CIHeadRevision{ciParityRevision(sha, 2, ciCopiedRun(24, "success"))}
				}, "match"},
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := rig.issue(t, "The case "+row.name)
			head := sha(index)
			if row.merged {
				rig.merged(t, issue, 200+index, head, month)
			} else {
				rig.open(t, issue, 200+index, head)
			}
			rig.lists(head, row.runs...)
			for number, step := range row.steps {
				for _, rev := range step.revise(head) {
					rig.revise(t, rev)
				}
				rig.wantOutcome(t, fmt.Sprintf("%s, read %d", row.name, number+1), issue, step.want)
			}
			if rows := rig.mismatches(t, issue); slices.ContainsFunc(rows, func(row ciParityMismatch) bool { return row.field != "unresolved" }) {
				t.Fatalf("%s recorded %+v, want no mismatch of a field", issue, rows)
			}
		})
	}
}

// TestACopiedHeadUsesItsCanonicalRepository: a stored pull request whose repository is spelled in
// another letter case reads the lower-cased copy, compares it and records mismatches under that
// key. A copy it lacks is enrolled under the same key. GitHub's answer still names the row's
// repository, in its own case.
func TestACopiedHeadUsesItsCanonicalRepository(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	database := rig.database
	for index, row := range []struct {
		name, repo, copied, outcome string
		fields                      map[string][2]string
	}{
		{"a matching lowercase copy", "Acme/Widgets", "success", "match", nil},
		{"a differing lowercase copy", "ACME/WIDGETS", "failure", "mismatch",
			map[string][2]string{
				"ci.state": {"fail", "pass"}, "ci.case": {"failure", "success"}, "result.verdict": {"fail", "pass"},
				"result.observed": {ciParityObserved("failure", "", ciRunURL(71)), ciParityObserved("success", "", ciRunURL(71))},
			}},
		{"a missing lowercase copy", "acme/Widgets", "", "head_absent",
			map[string][2]string{"head_absent": {"", "71 completed success"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := rig.issue(t, row.name)
			sha := fmt.Sprintf("%040x", 0xca110000+index)
			writeHead(t, database, row.repo, 600+index, sha, "open", issue)
			rig.github.runs.set(row.repo, sha, completedRun(71, ciParityRunName, "success"))
			wantRows := [3]int{1, 0, 0}
			if row.copied != "" {
				rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(71, row.copied)))
				wantRows[1] = 1
			}
			response, counted := rig.readAt(t, "/api/v1/issues/"+issue+"/results")
			if response.Code != http.StatusOK {
				t.Fatalf("read the mixed-case head: status=%d body=%s", response.Code, response.Body.String())
			}
			if len(counted) != 1 || counted[row.outcome] != 1 {
				t.Errorf("the read counted %v, want one %s", counted, row.outcome)
			}
			check := checkOf(t, decodeBody[issueResults](t, response), "c1")
			if check.CI == nil || check.CI.State != "pass" || check.CI.Repo != row.repo {
				t.Errorf("the read answered CI %+v, want GitHub's pass in %s unchanged", check.CI, row.repo)
			}
			rig.wantFields(t, row.name, issue, sha, row.fields)
			if rows := liveHeadRows(t, database, ciParityHead(sha)); rows != wantRows {
				t.Errorf("the lowercase copy holds %v rows, want %v", rows, wantRows)
			}
			if rows := liveHeadRows(t, database, delivery.CIHead{Repo: row.repo, HeadSHA: sha}); rows != [3]int{} {
				t.Errorf("the mixed-case repository holds %v copied rows, want none", rows)
			}
		})
	}
}

// TestBothResultsRoutesCompare: writer-authorized reads on GET /api/v1/issues/{key}/results and
// /api/v2/issues/{key}/checks each compare and record the difference. Both read-only token kinds
// on each route answer as the writer while leaving the parity counter and copy unchanged.
func TestBothResultsRoutesCompare(t *testing.T) {
	t.Parallel()
	rig := newCIParityRigWithReadTokens(t, func(*testServerOptions) {})
	standingResultsClock(rig.served)
	callers := rig.readOnlyCallers(t)
	for index, route := range []string{"/api/v1/issues/%s/results", "/api/v2/issues/%s/checks"} {
		target := fmt.Sprintf(route, "{key}")
		t.Run(target, func(t *testing.T) {
			issue := rig.issue(t, "A difference read on "+target)
			sha := fmt.Sprintf("%040x", 0xb0e0000+index)
			rig.open(t, issue, 300+index, sha)
			rig.lists(sha, completedRun(int64(320+index), ciParityRunName, "success"))
			rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(int64(320+index), "failure")))
			rig.served.ciParity.off = true
			today, noComparison := rig.readAt(t, fmt.Sprintf(route, issue))
			if today.Code != http.StatusOK || len(noComparison) != 0 {
				t.Fatalf("the comparison-off writer answered %d %s and counted %v, want 200 and no comparison",
					today.Code, today.Body.String(), noComparison)
			}
			rig.served.ciParity.off = false
			before := rig.copyRows(t)
			for _, caller := range callers {
				t.Run(caller.who, func(t *testing.T) {
					readOnly, counted := rig.readRequest(t, caller.request(t, fmt.Sprintf(route, issue)))
					if readOnly.Code != http.StatusOK || readOnly.Body.String() != today.Body.String() {
						t.Errorf("the read-only read answered %d %s, want the writer's 200 %s",
							readOnly.Code, readOnly.Body.String(), today.Body.String())
					}
					if len(counted) != 0 {
						t.Errorf("the read-only read counted %v, want no outcome", counted)
					}
					if rows := rig.mismatches(t, issue); len(rows) != 0 {
						t.Errorf("the read-only read recorded %+v, want no mismatch", rows)
					}
					if after := rig.copyRows(t); after != before {
						t.Errorf("the read-only read changed CI-copy tables:\nbefore %v\nafter %v", before, after)
					}
				})
			}
			response, counted := rig.readAt(t, fmt.Sprintf(route, issue))
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s answered %d %s", fmt.Sprintf(route, issue), response.Code, response.Body.String())
			}
			if response.Body.String() != today.Body.String() {
				t.Errorf("the comparing writer answered %s, want its comparison-off body %s", response.Body.String(), today.Body.String())
			}
			if len(counted) != 1 || counted["mismatch"] != 1 {
				t.Fatalf("GET %s counted %v, want one mismatch", target, counted)
			}
			if fields := ciParityFields(rig.mismatches(t, issue)); fields["ci.state"] != [2]string{"fail", "pass"} {
				t.Fatalf("GET %s recorded %q, want the state's row, fail in the copy and pass in GitHub", target, fields)
			}
		})
	}
}

// TestACheckCIProvesThatNamesABranchIsComparedAtThatBranchsHead: c1, whose ci_check names
// go-checks, names the part's branch, and the issue has two open pull requests, the part's and
// another, each at a head where GitHub lists a run of go-checks and the copy holds none. A
// writer's read compares c1 at the part's head alone: it counts one head_absent and enrolls that
// head and not the other. Control: c1 naming no branch compares at both heads.
func TestACheckCIProvesThatNamesABranchIsComparedAtThatBranchsHead(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	const partBranch = "legion/RPAR-1-p1"
	const atPart, atOther = "e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5", "e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6"
	for _, row := range []struct {
		name     string
		branches string
		want     map[string]int64
		enrolled []string
	}{
		{"a check naming the part's branch", ` branches="` + partBranch + `"`, map[string]int64{"head_absent": 1}, []string{atPart}},
		{"control: a check naming no branch", "", map[string]int64{"head_absent": 2}, []string{atPart, atOther}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newCIParityRig(t)
			verification := ":::check{#c1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\"" +
				row.branches + "}\nThe server builds at the head.\n:::\n"
			issue := issueOfProject(t, rig.handler, ciParityProject, row.name, verification)
			rig.open(t, issue, 7, atPart)
			rig.open(t, issue, 8, atOther)
			if _, err := rig.database.Pool.Exec(t.Context(),
				`update pull_request_heads set head_ref = $3 where repo = $1 and number = $2`, ciParityRepo, 7, partBranch); err != nil {
				t.Fatalf("put %s#7 on %s: %v", ciParityRepo, partBranch, err)
			}
			rig.lists(atPart, completedRun(71, ciParityRunName, "success"))
			rig.lists(atOther, completedRun(72, ciParityRunName, "success"))

			if counted := rig.read(t, issue); !maps.Equal(counted, row.want) {
				t.Fatalf("the writer's read counted %v, want %v", counted, row.want)
			}
			rows, err := rig.database.Pool.Query(t.Context(),
				`select head_sha from ci_heads where repo = $1 and enrolled_at is not null order by head_sha`, ciParityRepo)
			if err != nil {
				t.Fatalf("read the enrolled heads: %v", err)
			}
			defer rows.Close()
			var enrolled []string
			for rows.Next() {
				var sha string
				if err := rows.Scan(&sha); err != nil {
					t.Fatalf("scan an enrolled head: %v", err)
				}
				enrolled = append(enrolled, sha)
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("read the enrolled heads: %v", err)
			}
			if !slices.Equal(enrolled, row.enrolled) {
				t.Fatalf("the copy enrolled %v, want %v", enrolled, row.enrolled)
			}
		})
	}
}

// TestACopyBehindGitHubIsCountedApart: Where GitHub's chosen run of the name is newer than the
// copy's, of a higher check-run id (newerCIRun) or the same run further on in the CI evidence
// contract's order (cievidence.CompareRun), the copy has not yet received the revision: the
// comparison counts copy_behind, not mismatch, and records the outcome's row alone, naming each
// side's run. A rerun GitHub holds and the copy lacks is one such case, a run of the name the copy's
// complete head holds none of is another, and a run the copy's complete head holds in progress that
// GitHub lists completed is a third.
func TestACopyBehindGitHubIsCountedApart(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	for index, row := range []struct {
		name   string
		runs   []map[string]any
		copied []delivery.CopiedCheck
		want   [2]string
	}{
		{"a rerun GitHub holds that the copy lacks",
			[]map[string]any{completedRun(41, ciParityRunName, "failure"), completedRun(42, ciParityRunName, "success")},
			[]delivery.CopiedCheck{ciCopiedRun(41, "failure")}, [2]string{"41 completed failure", "42 completed success"}},
		{"a run of the name the copy's complete head holds none of",
			[]map[string]any{completedRun(43, ciParityRunName, "success")}, nil, [2]string{"", "43 completed success"}},
		{"a run the copy holds in progress that GitHub lists completed",
			[]map[string]any{completedRun(44, ciParityRunName, "success")},
			[]delivery.CopiedCheck{ciCopiedPending(44, "in_progress")}, [2]string{"44 in_progress", "44 completed success"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			issue := rig.issue(t, "Behind: "+row.name)
			sha := fmt.Sprintf("%040x", 0xbe41d000+index)
			rig.open(t, issue, 400+index, sha)
			rig.lists(sha, row.runs...)
			// Intake settles a head once each run it holds has completed.
			rev := ciParityRevision(sha, 1, row.copied...)
			rev.Settled = !slices.ContainsFunc(row.copied, func(c delivery.CopiedCheck) bool { return c.Status != ciRunCompleted })
			rig.revise(t, rev)
			rig.wantOutcome(t, row.name, issue, "copy_behind")
			rig.wantFields(t, row.name, issue, sha, map[string][2]string{"copy_behind": row.want})
		})
	}
}

// TestIntakesPlantedCasesAreCompared: one row for each case intake plants in its parity run, and
// the outcome the comparison gives it: a crash after a publish, whose revision is applied twice,
// matches; a rerun on one SHA matches where the copy holds both runs and is copy_behind where it holds
// the older alone; one SHA on two pull requests is one head of the copy, which serves both and
// matches on both; a rollback with unsettled observations is incomplete where the copy's head is not
// complete and lacks the run, and unresolved where it holds the run unresolved; and the verdict App's
// empty suite, a complete head with no run of the name where GitHub lists none either, matches.
func TestIntakesPlantedCasesAreCompared(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	for index, row := range []struct {
		name string
		run  func(t *testing.T, sha string, number int)
	}{
		{"a crash after a publish", func(t *testing.T, sha string, number int) {
			issue := rig.issue(t, "A crash after a publish")
			rig.open(t, issue, number, sha)
			rig.lists(sha, completedRun(81, ciParityRunName, "success"))
			rev := ciParityRevision(sha, 1, ciCopiedRun(81, "success"))
			rig.revise(t, rev)
			if again := rig.revise(t, rev); again.Applied {
				t.Fatalf("the revision applied again after the crash wrote %+v, want nothing", again)
			}
			rig.wantOutcome(t, "a revision applied twice", issue, "match")
		}},
		{"a rerun on one SHA, the copy holding both runs", func(t *testing.T, sha string, number int) {
			issue := rig.issue(t, "A rerun the copy holds")
			rig.open(t, issue, number, sha)
			rig.lists(sha, completedRun(82, ciParityRunName, "failure"), completedRun(83, ciParityRunName, "success"))
			rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(82, "failure")))
			rig.revise(t, ciParityRevision(sha, 2, ciCopiedRun(83, "success")))
			rig.wantOutcome(t, "both runs of one name", issue, "match")
		}},
		{"a rerun on one SHA, the copy holding the older run alone", func(t *testing.T, sha string, number int) {
			issue := rig.issue(t, "A rerun the copy lacks")
			rig.open(t, issue, number, sha)
			rig.lists(sha, completedRun(84, ciParityRunName, "failure"), completedRun(85, ciParityRunName, "success"))
			rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(84, "failure")))
			rig.wantOutcome(t, "the older run of one name alone", issue, "copy_behind")
		}},
		{"one SHA on two pull requests", func(t *testing.T, sha string, number int) {
			first, second := rig.issue(t, "The first pull request at one SHA"), rig.issue(t, "The second pull request at one SHA")
			rig.open(t, first, number, sha)
			rig.open(t, second, number+1, sha)
			rig.lists(sha, completedRun(86, ciParityRunName, "success"))
			rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(86, "success")))
			rig.wantOutcome(t, "the first pull request", first, "match")
			rig.wantOutcome(t, "the second pull request", second, "match")
		}},
		{"a rollback with unsettled observations, the copy lacking the run", func(t *testing.T, sha string, number int) {
			issue := rig.issue(t, "A rollback the copy has not caught")
			rig.open(t, issue, number, sha)
			rig.lists(sha, completedRun(87, ciParityRunName, "success"))
			rev := ciParityRevision(sha, 1)
			rev.Settled, rev.Complete = false, false
			rig.revise(t, rev)
			rig.wantOutcome(t, "an incomplete head lacking the run", issue, "incomplete")
		}},
		{"a rollback with unsettled observations, the copy holding the run unresolved", func(t *testing.T, sha string, number int) {
			issue := rig.issue(t, "A rollback left unresolved")
			rig.open(t, issue, number, sha)
			rig.lists(sha, completedRun(88, ciParityRunName, "success"))
			unresolved := ciCopiedRun(88, "success")
			unresolved.Unresolved = true
			rev := ciParityRevision(sha, 1, unresolved)
			rev.Settled = false
			rig.revise(t, rev)
			rig.wantOutcome(t, "the run held unresolved", issue, "unresolved")
		}},
		{"the verdict App's empty suite", func(t *testing.T, sha string, number int) {
			issue := rig.issue(t, "An empty suite")
			rig.open(t, issue, number, sha)
			rig.lists(sha, completedRun(89, "lint", "success"))
			lint := ciCopiedRun(89, "success")
			lint.Name = "lint"
			rig.revise(t, ciParityRevision(sha, 1, lint))
			rig.wantOutcome(t, "a complete head with no run of the name", issue, "match")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.run(t, fmt.Sprintf("%040x", 0x91a07000+index), 500+2*index)
		})
	}
}
