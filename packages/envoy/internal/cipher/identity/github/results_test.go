package github_test

import (
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/github"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	// resultsWorkflow is taken at the default branch; resultsCaller on each tested branch calls
	// that copy. workflowSHA names the job's workflow file, not the commit the run tests.
	resultsWorkflow    = ".github/workflows/ci-results.yaml"
	resultsWorkflowRef = "refs/heads/main"
	resultsCaller      = ".github/workflows/ci.yaml"
	resultsPattern     = "refs/heads/*/*"
	resultsSession     = "ci-results:" + repository + "/" + resultsWorkflow
	commitSHA          = "0123456789abcdef0123456789abcdef01234567"
	workflowSHA        = "89abcdef0123456789abcdef0123456789abcdef"
	// resultsPrincipal is the principal every run of resultsWorkflow writes under, whatever its
	// ref (oauthwire.ResultPrincipal).
	resultsPrincipal = "workflow-results:" + repository + "/" + resultsWorkflow
)

// resultEntry takes resultsWorkflow at resultsWorkflowRef for the given run-ref pattern.
func resultEntry(pattern string) github.ResultEntry {
	return github.ResultEntry{Repository: repository, Workflow: resultsWorkflow, WorkflowRef: resultsWorkflowRef, RefPattern: pattern, Project: project, Person: person}
}

// results is the provider of the result entries given, with no exact workflow entry.
func results(t *testing.T, entries ...github.ResultEntry) *github.Provider {
	t.Helper()
	p, err := github.New(github.Config{Results: entries})
	if err != nil {
		t.Fatalf("github.New: %v", err)
	}
	return p
}

// listedWithResults is the decision provider of the two exact workflow entries listed names and
// the one result entry of resultsWorkflow on resultsPattern.
func listedWithResults(t *testing.T) *github.Provider {
	t.Helper()
	p, err := github.New(github.Config{
		Workflows: []github.WorkflowEntry{
			{Repository: repository, Workflow: workflow, Ref: ref, Project: project, Person: person},
			{Repository: repository, Workflow: nightly, Ref: ref, Project: project, Person: person, Session: nightlySession},
		},
		Results: []github.ResultEntry{resultEntry(resultsPattern)},
	})
	if err != nil {
		t.Fatalf("github.New: %v", err)
	}
	return p
}

// resultRunToken is a run on gitRef whose job is written in the default branch's results
// workflow, called from resultsCaller, with the claims the result grant must carry.
func resultRunToken(gitRef string) map[string]any { return resultRunTokenOf(resultsWorkflow, gitRef) }

// resultRunTokenOf is resultRunToken for a job written in path at resultsWorkflowRef.
func resultRunTokenOf(path, gitRef string) map[string]any {
	return resultCallToken(repository+"/"+resultsCaller+"@"+gitRef, repository+"/"+path+"@"+resultsWorkflowRef, gitRef)
}

// resultCallToken names the workflow the run entered through and the file its job ran.
func resultCallToken(workflowRef, jobRef, gitRef string) map[string]any {
	token := workflowToken(repository, workflowRef, jobRef, gitRef)
	token["job_workflow_sha"] = workflowSHA
	token["sha"] = commitSHA
	token["event_name"] = "push"
	token["run_id"] = "7"
	token["run_attempt"] = "2"
	token["runner_environment"] = "github-hosted"
	token["check_run_id"] = "9"
	return token
}

// resultRun is the run resultRunToken names, as the claims carry it.
func resultRun(gitRef string) oauthwire.CIRun {
	return oauthwire.CIRun{
		Repository: repository, WorkflowRef: repository + "/" + resultsWorkflow + "@" + resultsWorkflowRef, JobWorkflowSHA: workflowSHA, Ref: gitRef,
		SHA: commitSHA, EventName: "push", RunID: "7", RunAttempt: "2", RunnerEnvironment: "github-hosted", CheckRunID: "9",
	}
}

// sameClaims reports whether got is want, the run they carry compared by value: Claims holds the
// run by pointer, and two decisions of one run hold two pointers to equal runs.
func sameClaims(got, want exchange.Claims) bool {
	if (got.CI == nil) != (want.CI == nil) {
		return false
	}
	if got.CI != nil && *got.CI != *want.CI {
		return false
	}
	got.CI, want.CI = nil, nil
	return reflect.DeepEqual(got, want)
}

// TestARefPatternWithAWildcardInItsFirstTwoSegmentsIsRefused: a ref pattern is refs/, a kind of
// ref spelled out, and a pattern of what follows, so one pattern cannot reach tags and branches
// at once, nor match a ref that is no ref. Each refusal names the pattern, and New refuses an
// entry carrying one, naming the entry.
func TestARefPatternWithAWildcardInItsFirstTwoSegmentsIsRefused(t *testing.T) {
	for _, good := range []string{"refs/heads/*", "refs/heads/*/*", "refs/heads/*/*/*", "refs/heads/main", "refs/heads/legion/*"} {
		if err := github.CheckRefPattern(good); err != nil {
			t.Errorf("CheckRefPattern(%q) = %v, want it accepted", good, err)
		}
	}
	for _, bad := range []string{"refs/*/x", "*/heads/x", "refs/h?ads/x", "refs/[h]eads/x", "refs/heads", "refs/heads/", "refs//x", "heads/x/y", "refs/heads/[x", ""} {
		err := github.CheckRefPattern(bad)
		if err == nil {
			t.Errorf("CheckRefPattern(%q) = nil, want a refusal", bad)
			continue
		}
		if !strings.Contains(err.Error(), `"`+bad+`"`) {
			t.Errorf("CheckRefPattern(%q) refused with %q, which does not name the pattern", bad, err)
		}
	}
	p, err := github.New(github.Config{Results: []github.ResultEntry{resultEntry("refs/*/x")}})
	if err == nil || !strings.Contains(err.Error(), "result entry 1") || !strings.Contains(err.Error(), "refs/*/x") {
		t.Errorf("New(a result entry of refs/*/x) = %v, %v; want a refusal naming the entry and the pattern", p, err)
	}
}

// TestAResultEntryMatchesARefByPattern: a run of the result entry's workflow on a branch its
// pattern matches is answered the claims of a token that writes the results of the entry's
// project and nothing else: the session and principal of the workflow, the entry's person and
// project, the results scope, and the run itself. A pattern segment matches one segment of the
// ref, so a branch one level deeper than the pattern is no run of the entry. The request names no
// session, since the entry fixes it, and one that names another is refused.
func TestAResultEntryMatchesARefByPattern(t *testing.T) {
	p := listedWithResults(t)
	const branch = "refs/heads/legion/ACME-1"
	claims, err := decide(p, resultRunToken(branch), "", nil)
	run := resultRun(branch)
	want := exchange.Claims{Session: resultsSession, Person: person, Scope: exchange.ProjectScopeResults, Projects: []string{project}, Principal: resultsPrincipal, CI: &run}
	if err != nil || !sameClaims(claims, want) {
		t.Fatalf("Decide(a run on %s) = %+v (run %+v), %v; want %+v (run %+v)", branch, claims, claims.CI, err, want, run)
	}
	if _, err := decide(p, resultRunToken("refs/heads/a/b/c"), "", nil); !errors.Is(err, exchange.ErrNoEntry) {
		t.Errorf("Decide(a run on refs/heads/a/b/c) = %v, want %v: %s matches two segments after refs/heads/", err, exchange.ErrNoEntry, resultsPattern)
	}
	if _, err := decide(p, resultRunToken("refs/heads/main"), "", nil); !errors.Is(err, exchange.ErrNoEntry) {
		t.Errorf("Decide(a run on refs/heads/main) = %v, want %v", err, exchange.ErrNoEntry)
	}
	if _, err := decide(p, resultRunToken(branch), "release-bot", nil); !errors.Is(err, exchange.ErrSessionMismatch) || !strings.Contains(err.Error(), resultsSession) {
		t.Errorf("Decide(a run naming another session) = %v, want %v naming %s", err, exchange.ErrSessionMismatch, resultsSession)
	}
	if again, err := decide(p, resultRunToken(branch), resultsSession, nil); err != nil || !sameClaims(again, want) {
		t.Errorf("Decide(a run naming the session the entry fixes) = %+v, %v; want %+v", again, err, want)
	}
	// A request may name the entry's project, which changes nothing, and no other.
	if named, err := decide(p, resultRunToken(branch), "", []string{project}); err != nil || !sameClaims(named, want) {
		t.Errorf("Decide(a run naming its entry's project) = %+v, %v; want %+v", named, err, want)
	}
	if _, err := decide(p, resultRunToken(branch), "", []string{"OTHER"}); !errors.Is(err, exchange.ErrProjectsFixed) {
		t.Errorf("Decide(a run naming another project) = %v, want %v", err, exchange.ErrProjectsFixed)
	}
}

// TestAResultTokenWithoutACheckRunIsRefused: a result entry's token carries the run it was minted
// for, and the check run of its job is that job's identity, so a run token without one is
// refused, as is a token missing any other claim of the run or carrying one of another form: the
// commit and the job workflow's commit are 40 lowercase hex digits, and the run, attempt and
// check run are positive decimal numbers. Each refusal names the claim.
func TestAResultTokenWithoutACheckRunIsRefused(t *testing.T) {
	p := listedWithResults(t)
	const branch = "refs/heads/legion/ACME-1"
	for _, c := range []struct {
		name  string
		claim string
		value any
	}{
		{name: "no check run", claim: "check_run_id"},
		{name: "a check run of zero", claim: "check_run_id", value: "0"},
		{name: "a check run that is no number", claim: "check_run_id", value: "9a"},
		{name: "a check run as a JSON number", claim: "check_run_id", value: float64(9)},
		// Nineteen digits, and past the largest int64: Dispatch reads the number as a bigint.
		{name: "a check run past a signed 64-bit integer", claim: "check_run_id", value: "9999999999999999999"},
		{name: "no commit", claim: "sha"},
		{name: "a short commit", claim: "sha", value: commitSHA[:7]},
		{name: "a commit in capitals", claim: "sha", value: strings.ToUpper(commitSHA)},
		{name: "no commit of the job's workflow", claim: "job_workflow_sha"},
		{name: "a short commit of the job's workflow", claim: "job_workflow_sha", value: workflowSHA[:7]},
		{name: "a commit of the job's workflow in capitals", claim: "job_workflow_sha", value: strings.ToUpper(workflowSHA)},
		{name: "no event", claim: "event_name"},
		{name: "no run", claim: "run_id"},
		{name: "a run with a sign", claim: "run_id", value: "+7"},
		{name: "no attempt", claim: "run_attempt"},
		{name: "an attempt with a leading zero", claim: "run_attempt", value: "02"},
		{name: "no runner environment", claim: "runner_environment"},
	} {
		t.Run(c.name, func(t *testing.T) {
			token := resultRunToken(branch)
			if c.value == nil {
				delete(token, c.claim)
			} else {
				token[c.claim] = c.value
			}
			claims, err := decide(p, token, "", nil)
			if !errors.Is(err, exchange.ErrClaimMissing) {
				t.Fatalf("Decide(%s) = %+v, %v; want %v", c.name, claims, err, exchange.ErrClaimMissing)
			}
			if !strings.Contains(err.Error(), c.claim) {
				t.Errorf("Decide(%s) refused with %q, which does not name %s", c.name, err, c.claim)
			}
		})
	}
}

// TestARunIsReadByItsOwnRefWhereAPathOrABranchHoldsAnAt: git allows an "@" in a branch's name
// and in a workflow file's name, and GitHub writes workflow_ref as <repository>/<path>@<ref>, so
// the caller's path is read using its own ref (oauthwire.WorkflowPath), while the job's workflow
// is compared whole with the entry's. Each run carries the path at the trusted workflow ref,
// whatever its own branch's name. The plain row is the control.
func TestARunIsReadByItsOwnRefWhereAPathOrABranchHoldsAnAt(t *testing.T) {
	const atPath = ".github/workflows/ci@probe.yaml"
	p := results(t,
		resultEntry(resultsPattern),
		github.ResultEntry{Repository: repository, Workflow: atPath, WorkflowRef: resultsWorkflowRef, RefPattern: resultsPattern, Project: project, Person: person},
	)
	for _, row := range []struct{ name, path, gitRef string }{
		{"a plain path on a plain branch", resultsWorkflow, "refs/heads/legion/ACME-1"},
		{"a workflow file whose name holds an @", atPath, "refs/heads/legion/ACME-1"},
		{"a branch whose name holds an @", resultsWorkflow, "refs/heads/legion/a@b"},
		{"both at one time", atPath, "refs/heads/legion/a@b"},
	} {
		t.Run(row.name, func(t *testing.T) {
			claims, err := decide(p, resultRunTokenOf(row.path, row.gitRef), "", nil)
			run := oauthwire.CIRun{
				Repository: repository, WorkflowRef: repository + "/" + row.path + "@" + resultsWorkflowRef, JobWorkflowSHA: workflowSHA, Ref: row.gitRef,
				SHA: commitSHA, EventName: "push", RunID: "7", RunAttempt: "2", RunnerEnvironment: "github-hosted", CheckRunID: "9",
			}
			want := exchange.Claims{
				Session: "ci-results:" + repository + "/" + row.path, Person: person, Scope: exchange.ProjectScopeResults, Projects: []string{project},
				Principal: "workflow-results:" + repository + "/" + row.path, CI: &run,
			}
			if err != nil || !sameClaims(claims, want) {
				t.Fatalf("Decide(a run of %s on %s) = %+v (run %+v), %v; want %+v (run %+v)", row.path, row.gitRef, claims, claims.CI, err, want, run)
			}
		})
	}
}

// TestAnExactEntryAndAResultEntryForOneWorkflowAreRefusedAtLoad: a workflow is listed exactly,
// for a token that writes its project, or by result entries, for a token that writes only its
// results. Listed both ways, a run on a ref both name would have two answers, so the provider is
// refused and the refusal names both entries.
func TestAnExactEntryAndAResultEntryForOneWorkflowAreRefusedAtLoad(t *testing.T) {
	for _, c := range []struct {
		name    string
		exact   github.WorkflowEntry
		results github.ResultEntry
	}{
		{name: "the same branch",
			exact:   github.WorkflowEntry{Repository: repository, Workflow: resultsWorkflow, Ref: "refs/heads/legion/X", Project: project, Person: person},
			results: resultEntry(resultsPattern)},
		{name: "a branch the pattern does not match",
			exact:   github.WorkflowEntry{Repository: repository, Workflow: resultsWorkflow, Ref: "refs/heads/main", Project: project, Person: person},
			results: resultEntry(resultsPattern)},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := github.New(github.Config{
				Workflows: []github.WorkflowEntry{c.exact},
				Results:   []github.ResultEntry{c.results},
			})
			if err == nil {
				t.Fatalf("New(%s) = %v, want a refusal", c.name, p)
			}
			for _, entry := range []string{"workflow entry 1", "result entry 1"} {
				if !strings.Contains(err.Error(), entry) {
					t.Errorf("New(%s) refused with %q, which does not name %s", c.name, err, entry)
				}
			}
		})
	}
}

// TestAnExactWorkflowTokenCarriesNoCI: the token of a workflow listed exactly writes its named
// project, as it did before result entries existed, and carries no run.
func TestAnExactWorkflowTokenCarriesNoCI(t *testing.T) {
	claims, err := decide(listedWithResults(t), withRun(workflowToken(repository, runRef(workflow), runRef(workflow), ref), "7"), "release-bot", nil)
	if err != nil || claims.CI != nil || claims.Scope != exchange.ProjectScopeNamed {
		t.Fatalf("Decide(an exact entry's run) = %+v, %v; want the named scope and no run", claims, err)
	}
}

// TestNewRefusesAResultEntryItCannotServe holds every required field and refuses duplicate
// workflow-pattern pairs, two trusted refs for one workflow, and an unusable session name.
func TestNewRefusesAResultEntryItCannotServe(t *testing.T) {
	with := func(change func(*github.ResultEntry)) github.ResultEntry {
		entry := resultEntry(resultsPattern)
		change(&entry)
		return entry
	}
	for _, c := range []struct {
		name    string
		entries []github.ResultEntry
		names   string
	}{
		{name: "a repository that is not <owner>/<name>",
			entries: []github.ResultEntry{with(func(e *github.ResultEntry) { e.Repository = "example-repo" })}, names: "result entry 1"},
		{name: "no workflow path",
			entries: []github.ResultEntry{with(func(e *github.ResultEntry) { e.Workflow = " " })}, names: "result entry 1"},
		{name: "no workflow ref",
			entries: []github.ResultEntry{with(func(e *github.ResultEntry) { e.WorkflowRef = "" })}, names: "result entry 1"},
		{name: "no ref pattern",
			entries: []github.ResultEntry{with(func(e *github.ResultEntry) { e.RefPattern = "" })}, names: "result entry 1"},
		{name: "no project",
			entries: []github.ResultEntry{with(func(e *github.ResultEntry) { e.Project = "" })}, names: "result entry 1"},
		{name: "no person",
			entries: []github.ResultEntry{with(func(e *github.ResultEntry) { e.Person = " " })}, names: "result entry 1"},
		{name: "a workflow path too long for the session it fixes",
			entries: []github.ResultEntry{with(func(e *github.ResultEntry) {
				e.Workflow = ".github/workflows/" + strings.Repeat("w", exchange.MaxSessionBytes) + ".yaml"
			})},
			names: "result entry 1"},
		{name: "one workflow and pattern twice",
			entries: []github.ResultEntry{resultEntry(resultsPattern), with(func(e *github.ResultEntry) { e.Project = "OTHER" })}, names: "result entry 2"},
		{name: "one workflow at two refs",
			entries: []github.ResultEntry{resultEntry(resultsPattern), with(func(e *github.ResultEntry) {
				e.WorkflowRef, e.RefPattern = "refs/heads/develop", "refs/heads/*"
			})},
			names: "takes the same workflow at " + resultsWorkflowRef},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := github.New(github.Config{Results: c.entries})
			if err == nil {
				t.Fatalf("New(%s) = %v, want a refusal", c.name, p)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("New(%s) refused with %q, which does not name %q", c.name, err, c.names)
			}
		})
	}
	// A session name two entries fix is refused where the registry composes the listings, as it
	// is for every other entry of this provider (build).
	exact := github.WorkflowEntry{Repository: repository, Workflow: workflow, Ref: ref, Project: project, Person: person, Session: resultsSession}
	p, err := github.New(github.Config{Workflows: []github.WorkflowEntry{exact}, Results: []github.ResultEntry{resultEntry(resultsPattern)}})
	if err != nil {
		t.Fatalf("github.New: %v", err)
	}
	if registry, err := identity.NewRegistry([]identity.Provider{p}, nil); err == nil || !strings.Contains(err.Error(), "result entry 1") {
		t.Errorf("the registry of a workflow entry fixing the session a result entry fixes = %v, %v; want a refusal naming the result entry", registry, err)
	}
}

// TestTwoPatternsMatchingOneRefAreRefusedNamingBoth: two result entries of one workflow whose
// patterns both match a run's ref would give that run two answers, so the run is refused and the
// refusal names both patterns. A ref only one of them matches is that entry's run.
func TestTwoPatternsMatchingOneRefAreRefusedNamingBoth(t *testing.T) {
	other := resultEntry("refs/heads/legion/*")
	other.Project = "OTHER"
	p := results(t, resultEntry("refs/heads/*/*"), other)
	claims, err := decide(p, resultRunToken("refs/heads/legion/X"), "", nil)
	if !errors.Is(err, exchange.ErrTwoEntries) {
		t.Fatalf("Decide(a ref both patterns match) = %+v, %v; want %v", claims, err, exchange.ErrTwoEntries)
	}
	for _, pattern := range []string{"refs/heads/*/*", "refs/heads/legion/*"} {
		if !strings.Contains(err.Error(), pattern) {
			t.Errorf("the refusal %q does not name the pattern %s", err, pattern)
		}
	}
	if claims, err := decide(p, resultRunToken("refs/heads/topic/X"), "", nil); err != nil || !slices.Equal(claims.Projects, []string{project}) {
		t.Errorf("Decide(a ref one pattern matches) = %+v, %v; want project %s", claims, err, project)
	}
}

// TestABranchsCopyOfAResultWorkflowIsNotTheEntrysWorkflow: a result entry takes its workflow at
// the repository's default branch, refs/heads/main here, whose copy a branch's push cannot
// change. The defect it catches: a run on a branch whose job is written in the branch's own copy
// of the entry's workflow file, which whoever pushes the branch may edit, answered as the entry's
// run, so that the branch records a pass of its own check. That run, job_workflow_ref and
// workflow_ref both the entry's path at the branch, is refused, and the refusal names the job's
// workflow and the ref the entry takes the workflow at. The control is the run the entry is for:
// a workflow on the branch that calls the entry's workflow at refs/heads/main, answered the
// entry's claims, its run naming the entry's workflow at refs/heads/main as the job's workflow.
func TestABranchsCopyOfAResultWorkflowIsNotTheEntrysWorkflow(t *testing.T) {
	p := listedWithResults(t)
	const branch = "refs/heads/legion/ACME-1"
	branchCopy := repository + "/" + resultsWorkflow + "@" + branch
	claims, err := decide(p, resultCallToken(branchCopy, branchCopy, branch), "", nil)
	if !errors.Is(err, exchange.ErrNoEntry) {
		t.Errorf("Workflow(a job written in the branch's copy %s) = %+v (run %+v), %v; want %v", branchCopy, claims, claims.CI, err, exchange.ErrNoEntry)
	} else {
		t.Logf("the branch's copy is refused: %v", err)
		for _, named := range []string{branchCopy, "refs/heads/main"} {
			if !strings.Contains(err.Error(), named) {
				t.Errorf("the refusal %q does not name %s", err, named)
			}
		}
	}
	caller := repository + "/.github/workflows/ci.yaml@" + branch
	defaultCopy := repository + "/" + resultsWorkflow + "@refs/heads/main"
	claims, err = decide(p, resultCallToken(caller, defaultCopy, branch), "", nil)
	run := resultRun(branch)
	want := exchange.Claims{Session: resultsSession, Person: person, Scope: exchange.ProjectScopeResults, Projects: []string{project}, Principal: resultsPrincipal, CI: &run}
	if err != nil || !sameClaims(claims, want) {
		t.Fatalf("Workflow(a job written in %s, called from %s) = %+v (run %+v), %v; want %+v (run %+v)", defaultCopy, caller, claims, claims.CI, err, want, run)
	}
}

// TestAWorkflowRefIsOneBranchSpelledOut: a result entry takes its workflow at one branch, the
// repository's default, so the ref it names is refs/heads/ and a branch's name, whole. The defect
// it catches: a pattern, or a ref of another kind, accepted as the ref an entry takes its workflow
// at, which would reach the copies on branches whoever may push can change, and a branch whose
// name holds "@refs/heads/", where a run's job_workflow_ref would not say where its workflow's
// path ends (oauthwire.JobWorkflowPath). Each refusal names the ref, and New refuses an entry
// carrying one, naming the entry and the ref. The good refs are the control.
func TestAWorkflowRefIsOneBranchSpelledOut(t *testing.T) {
	for _, good := range []string{"refs/heads/main", "refs/heads/release/v1", "refs/heads/a@b"} {
		if err := github.CheckWorkflowRef(good); err != nil {
			t.Errorf("CheckWorkflowRef(%q) = %v, want it accepted", good, err)
		}
	}
	for _, bad := range []string{
		"", "main", "heads/main", "refs/tags/v1", "refs/heads/", "refs/heads//main", "refs/heads/main/",
		"refs/heads/*", "refs/heads/release/*", "refs/heads/ma?n", "refs/heads/[m]ain", `refs/heads/ma\in`,
		"refs/heads/ma in", "refs/heads/ma\tin", "refs/heads/a@refs/heads/b",
	} {
		err := github.CheckWorkflowRef(bad)
		if err == nil {
			t.Errorf("CheckWorkflowRef(%q) = nil, want a refusal", bad)
			continue
		}
		if !strings.Contains(err.Error(), strconv.Quote(bad)) {
			t.Errorf("CheckWorkflowRef(%q) refused with %q, which does not name the ref", bad, err)
		}
	}
	entry := resultEntry(resultsPattern)
	entry.WorkflowRef = "refs/heads/*"
	p, err := github.New(github.Config{Results: []github.ResultEntry{entry}})
	if err == nil || !strings.Contains(err.Error(), "result entry 1") || !strings.Contains(err.Error(), `"refs/heads/*"`) {
		t.Errorf("New(a result entry taking its workflow at refs/heads/*) = %v, %v; want a refusal naming the entry and the ref", p, err)
	}
}

// TestAResultEntrysWorkflowAtAnyOtherRefIsRefused: the copy of a result entry's workflow at any
// ref but the one the entry takes it at is not the entry's workflow, however the run reached it:
// the run's own branch's copy, another branch's, and a commit's, which uses: ...@<sha> names. The
// defect it catches: a job written in a copy that whoever pushes some ref may edit, answered as
// the entry's run because its path is the entry's. Each refusal names the job's workflow and the
// ref the entry takes it at. A run of another repository whose job is the entry's workflow at the
// entry's own ref is refused too, naming both repositories: the defect there is another
// repository's run, which may call this repository's workflow, writing this one's results. The
// control is the run the entry is for, which is answered.
func TestAResultEntrysWorkflowAtAnyOtherRefIsRefused(t *testing.T) {
	p := listedWithResults(t)
	const branch = "refs/heads/legion/ACME-1"
	caller := repository + "/" + resultsCaller + "@" + branch
	for _, job := range []string{
		repository + "/" + resultsWorkflow + "@" + branch,
		repository + "/" + resultsWorkflow + "@refs/heads/legion/ACME-2",
		repository + "/" + resultsWorkflow + "@" + commitSHA,
	} {
		claims, err := decide(p, resultCallToken(caller, job, branch), "", nil)
		if !errors.Is(err, exchange.ErrNoEntry) {
			t.Errorf("Workflow(a job written in %s) = %+v, %v; want %v", job, claims, err, exchange.ErrNoEntry)
			continue
		}
		for _, named := range []string{job, "takes it at " + resultsWorkflowRef} {
			if !strings.Contains(err.Error(), named) {
				t.Errorf("the refusal %q does not name %s", err, named)
			}
		}
	}
	const other = "example-org/other-repo"
	token := resultCallToken(other+"/"+resultsCaller+"@"+branch, repository+"/"+resultsWorkflow+"@"+resultsWorkflowRef, branch)
	token["repository"] = other
	claims, err := decide(p, token, "", nil)
	if !errors.Is(err, exchange.ErrNoEntry) {
		t.Errorf("Workflow(a run of %s whose job is %s's entry's workflow) = %+v, %v; want %v", other, repository, claims, err, exchange.ErrNoEntry)
	} else if !strings.Contains(err.Error(), "a run of "+other) || !strings.Contains(err.Error(), "a result entry of "+repository) {
		t.Errorf("the refusal %q does not name both repositories", err)
	}
	if _, err := decide(p, resultRunToken(branch), "", nil); err != nil {
		t.Errorf("Workflow(the run the entry is for) = %v, want it answered", err)
	}
}

// A result entry's project is stored in grants and must remain a whole project key.
// Keep the result-entry row of main's entry-project-key refusal table in its provider.
func TestNewRefusesAResultEntryWhoseProjectIsNoProjectKey(t *testing.T) {
	for _, bad := range []string{"priv", "Acme", "A", "TOOLONGPROJ", "AC-ME", "ACME PRIV"} {
		t.Run(bad, func(t *testing.T) {
			entry := resultEntry(resultsPattern)
			entry.Project = bad
			p, err := github.New(github.Config{Results: []github.ResultEntry{entry}})
			if err == nil || !strings.Contains(err.Error(), resultsWorkflow) {
				t.Fatalf("New(result entry naming project %q) = %v, %v; want a refusal naming %s", bad, p, err, resultsWorkflow)
			}
		})
	}
}
