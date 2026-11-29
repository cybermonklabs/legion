package github_test

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/github"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	// resultsWorkflow is the workflow the result entry lists, on every branch resultsPattern
	// matches: its runs write the results of project's spec checks and nothing else, under
	// resultsSession. commitSHA is the commit a run of it was started for.
	resultsWorkflow = ".github/workflows/ci-results.yaml"
	resultsPattern  = "refs/heads/*/*"
	resultsSession  = "ci-results:" + repository + "/" + resultsWorkflow
	commitSHA       = "0123456789abcdef0123456789abcdef01234567"
	// resultsPrincipal is the principal every run of resultsWorkflow writes under, whatever its
	// ref (oauthwire.ResultPrincipal).
	resultsPrincipal = "workflow-results:" + repository + "/" + resultsWorkflow
)

// resultEntry is the result entry of resultsWorkflow for the ref pattern, writing project for
// person.
func resultEntry(pattern string) exchange.ResultWorkflowEntry {
	return exchange.ResultWorkflowEntry{Repository: repository, Workflow: resultsWorkflow, RefPattern: pattern, Project: project, Person: person}
}

// results is the provider of the result entries given, with no exact workflow entry.
func results(t *testing.T, entries ...exchange.ResultWorkflowEntry) *github.Provider {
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
		Workflows: []exchange.WorkflowEntry{
			{Repository: repository, Workflow: workflow, Ref: ref, Project: project, Person: person},
			{Repository: repository, Workflow: nightly, Ref: ref, Project: project, Person: person, Session: nightlySession},
		},
		Results: []exchange.ResultWorkflowEntry{resultEntry(resultsPattern)},
	})
	if err != nil {
		t.Fatalf("github.New: %v", err)
	}
	return p
}

// resultRunToken is the GitHub token claims of a run of resultsWorkflow on gitRef: the claims a
// plain workflow token carries, and the run's commit, its event, its run and attempt, its runner
// and the check run of its job, which a result entry's token carries on as its run.
func resultRunToken(gitRef string) map[string]any { return resultRunTokenOf(resultsWorkflow, gitRef) }

// resultRunTokenOf is resultRunToken for a run of the workflow at path.
func resultRunTokenOf(path, gitRef string) map[string]any {
	workflowRef := repository + "/" + path + "@" + gitRef
	token := workflowToken(repository, workflowRef, workflowRef, gitRef)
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
		Repository: repository, WorkflowRef: repository + "/" + resultsWorkflow + "@" + gitRef, Ref: gitRef,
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
		if err := exchange.CheckRefPattern(good); err != nil {
			t.Errorf("CheckRefPattern(%q) = %v, want it accepted", good, err)
		}
	}
	for _, bad := range []string{"refs/*/x", "*/heads/x", "refs/h?ads/x", "refs/[h]eads/x", "refs/heads", "refs/heads/", "refs//x", "heads/x/y", "refs/heads/[x", ""} {
		err := exchange.CheckRefPattern(bad)
		if err == nil {
			t.Errorf("CheckRefPattern(%q) = nil, want a refusal", bad)
			continue
		}
		if !strings.Contains(err.Error(), `"`+bad+`"`) {
			t.Errorf("CheckRefPattern(%q) refused with %q, which does not name the pattern", bad, err)
		}
	}
	p, err := github.New(github.Config{Results: []exchange.ResultWorkflowEntry{resultEntry("refs/*/x")}})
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
// commit is 40 lowercase hex digits and the run, the attempt and the check run are positive
// decimal numbers. Each refusal names the claim.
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
// the path is the workflow_ref without its repository and without "@" and the token's own ref
// claim (oauthwire.WorkflowPath). A run of a listed workflow on a branch its pattern matches is
// answered as its entry's run in each case: the session and the principal of the workflow's whole
// path, and the run as the token named it. The plain row is the control.
func TestARunIsReadByItsOwnRefWhereAPathOrABranchHoldsAnAt(t *testing.T) {
	const atPath = ".github/workflows/ci@probe.yaml"
	p := results(t,
		resultEntry(resultsPattern),
		exchange.ResultWorkflowEntry{Repository: repository, Workflow: atPath, RefPattern: resultsPattern, Project: project, Person: person},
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
				Repository: repository, WorkflowRef: repository + "/" + row.path + "@" + row.gitRef, Ref: row.gitRef,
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
		exact   exchange.WorkflowEntry
		results exchange.ResultWorkflowEntry
	}{
		{name: "the same branch",
			exact:   exchange.WorkflowEntry{Repository: repository, Workflow: resultsWorkflow, Ref: "refs/heads/legion/X", Project: project, Person: person},
			results: resultEntry(resultsPattern)},
		{name: "a branch the pattern does not match",
			exact:   exchange.WorkflowEntry{Repository: repository, Workflow: resultsWorkflow, Ref: "refs/heads/main", Project: project, Person: person},
			results: resultEntry(resultsPattern)},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := github.New(github.Config{
				Workflows: []exchange.WorkflowEntry{c.exact},
				Results:   []exchange.ResultWorkflowEntry{c.results},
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

// TestNewRefusesAResultEntryItCannotServe: a result entry names its repository, its workflow,
// a ref pattern, its project and its person, every field required; a workflow listed twice under
// one pattern has two answers; and the session a result entry fixes is a usable name.
func TestNewRefusesAResultEntryItCannotServe(t *testing.T) {
	with := func(change func(*exchange.ResultWorkflowEntry)) exchange.ResultWorkflowEntry {
		entry := resultEntry(resultsPattern)
		change(&entry)
		return entry
	}
	for _, c := range []struct {
		name    string
		entries []exchange.ResultWorkflowEntry
		names   string
	}{
		{name: "a repository that is not <owner>/<name>",
			entries: []exchange.ResultWorkflowEntry{with(func(e *exchange.ResultWorkflowEntry) { e.Repository = "example-repo" })}, names: "result entry 1"},
		{name: "no workflow path",
			entries: []exchange.ResultWorkflowEntry{with(func(e *exchange.ResultWorkflowEntry) { e.Workflow = " " })}, names: "result entry 1"},
		{name: "no ref pattern",
			entries: []exchange.ResultWorkflowEntry{with(func(e *exchange.ResultWorkflowEntry) { e.RefPattern = "" })}, names: "result entry 1"},
		{name: "no project",
			entries: []exchange.ResultWorkflowEntry{with(func(e *exchange.ResultWorkflowEntry) { e.Project = "" })}, names: "result entry 1"},
		{name: "no person",
			entries: []exchange.ResultWorkflowEntry{with(func(e *exchange.ResultWorkflowEntry) { e.Person = " " })}, names: "result entry 1"},
		{name: "a workflow path too long for the session it fixes",
			entries: []exchange.ResultWorkflowEntry{with(func(e *exchange.ResultWorkflowEntry) {
				e.Workflow = ".github/workflows/" + strings.Repeat("w", exchange.MaxSessionBytes) + ".yaml"
			})},
			names: "result entry 1"},
		{name: "one workflow and pattern twice",
			entries: []exchange.ResultWorkflowEntry{resultEntry(resultsPattern), with(func(e *exchange.ResultWorkflowEntry) { e.Project = "OTHER" })}, names: "result entry 2"},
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
	exact := exchange.WorkflowEntry{Repository: repository, Workflow: workflow, Ref: ref, Project: project, Person: person, Session: resultsSession}
	p, err := github.New(github.Config{Workflows: []exchange.WorkflowEntry{exact}, Results: []exchange.ResultWorkflowEntry{resultEntry(resultsPattern)}})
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
