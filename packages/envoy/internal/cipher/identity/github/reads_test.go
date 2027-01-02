package github_test

import (
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity/github"
	"github.com/sjawhar/envoy/internal/cipher/policy"
)

const (
	readRepositoryID = "4242"
	readWorkflow     = ".github/workflows/runbook.yaml"
	readEvent        = "workflow_dispatch"
	readService      = "example-runbook-reader"
	readSession      = "example-runbook-read"
	readSetting      = "BROKER_EXCHANGE_READ_WORKFLOWS"
	readPrincipal    = "workflow:" + repository + "/" + readWorkflow + "@" + ref
)

func readEntry() github.ReadEntry {
	return github.ReadEntry{Repository: repository, RepositoryID: readRepositoryID, Workflow: readWorkflow, Ref: ref, Event: readEvent, Service: readService, Session: readSession}
}

// reading is the provider of one read entry beside the release workflow's ordinary entry, so a
// run the read entry refuses could still fall through to another mode.
func reading(t *testing.T) *github.Provider {
	t.Helper()
	p, err := github.New(github.Config{
		Workflows: []github.WorkflowEntry{{Repository: repository, Workflow: workflow, Ref: ref, Project: project, Person: person}},
		Reads:     []github.ReadEntry{readEntry()},
	})
	if err != nil {
		t.Fatalf("github.New: %v", err)
	}
	return p
}

// readToken is the signed claims of a run of the read entry's workflow, as GitHub writes them for
// a workflow_dispatch run on the branch.
func readToken(change func(map[string]any)) map[string]any {
	token := workflowToken(repository, runRef(readWorkflow), runRef(readWorkflow), ref)
	token["repository_id"] = readRepositoryID
	token["event_name"] = readEvent
	if change != nil {
		change(token)
	}
	return token
}

func TestAReadEntryGrantsItsWorkflowsRunAReadOnlyToken(t *testing.T) {
	p := reading(t)
	for _, c := range []struct {
		name    string
		token   map[string]any
		session string
	}{
		{name: "the listed run", token: readToken(nil)},
		{name: "a run naming the entry's session", token: readToken(nil), session: readSession},
		{name: "another run of the workflow", token: withRun(readToken(nil), "4343")},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := decide(p, c.token, c.session, nil)
			if err != nil {
				t.Fatalf("decide(%s): %v", c.name, err)
			}
			if claims.Scope != exchange.ProjectScopeNone || claims.Person != "" || len(claims.Projects) != 0 || claims.Job || claims.CI != nil {
				t.Fatalf("decide(%s) = %+v: want project scope none (the scope that reads alone), no person, no project, no job grant and no run", c.name, claims)
			}
			if claims.Service != readService || claims.Session != readSession || claims.Principal != readPrincipal {
				t.Fatalf("decide(%s) = service %q, session %q, principal %q; want the entry's service %q and session %q, and principal %q",
					c.name, claims.Service, claims.Session, claims.Principal, readService, readSession, readPrincipal)
			}
		})
	}
}

func TestAReadEntryRefusesEveryOtherRun(t *testing.T) {
	p := reading(t)
	other := func(name string, value any) func(map[string]any) {
		return func(token map[string]any) {
			if value == nil {
				delete(token, name)
			} else {
				token[name] = value
			}
		}
	}
	for _, c := range []struct {
		name     string
		token    map[string]any
		session  string
		projects []string
		want     error
	}{
		{name: "another workflow of the repository", want: exchange.ErrNoEntry, token: readToken(func(token map[string]any) {
			token["workflow_ref"], token["job_workflow_ref"] = runRef(".github/workflows/other.yaml"), runRef(".github/workflows/other.yaml")
		})},
		{name: "the workflow on another branch", want: exchange.ErrNoEntry, token: readToken(func(token map[string]any) {
			token["ref"] = "refs/heads/topic"
			token["workflow_ref"] = repository + "/" + readWorkflow + "@refs/heads/topic"
			token["job_workflow_ref"] = token["workflow_ref"]
		})},
		{name: "a pull request's run", want: exchange.ErrNoEntry, token: readToken(func(token map[string]any) {
			token["ref"], token["event_name"] = "refs/pull/7/merge", "pull_request"
			token["workflow_ref"] = repository + "/" + readWorkflow + "@refs/pull/7/merge"
			token["job_workflow_ref"] = token["workflow_ref"]
		})},
		{name: "a pull_request_target run on the branch", token: readToken(other("event_name", "pull_request_target")), want: exchange.ErrNoEntry},
		{name: "a push run on the branch", token: readToken(other("event_name", "push")), want: exchange.ErrNoEntry},
		{name: "a run that carries no event", token: readToken(other("event_name", nil)), want: exchange.ErrClaimMissing},
		{name: "the same path in a repository no entry lists", want: exchange.ErrNoEntry, token: readToken(func(token map[string]any) {
			token["repository"] = "other-org/other-repo"
			token["workflow_ref"] = "other-org/other-repo/" + readWorkflow + "@" + ref
			token["job_workflow_ref"] = token["workflow_ref"]
		})},
		// A repository deleted and made again under the same name has another ID; GitHub signs the
		// ID of the repository the run is in.
		{name: "the same repository name with another ID", token: readToken(other("repository_id", "7")), want: exchange.ErrNoEntry},
		{name: "a run that carries no repository ID", token: readToken(other("repository_id", nil)), want: exchange.ErrClaimMissing},
		{name: "a repository ID that is not canonical", token: readToken(other("repository_id", "0"+readRepositoryID)), want: exchange.ErrClaimMissing},
		{name: "a job written in a reusable workflow the entry's workflow calls", token: readToken(other("job_workflow_ref", runRef(".github/workflows/reused.yaml"))), want: exchange.ErrNoEntry},
		{name: "a run naming another session", token: readToken(nil), session: "implementer-g1", want: exchange.ErrSessionMismatch},
		{name: "a run naming a project", token: readToken(nil), projects: []string{project}, want: exchange.ErrProjectsFixed},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := decide(p, c.token, c.session, c.projects)
			if !errors.Is(err, c.want) {
				t.Fatalf("decide(%s) = %+v, %v; want a refusal wrapping %v", c.name, claims, err, c.want)
			}
		})
	}
	if _, err := decide(p, readToken(nil), "", nil); err != nil {
		t.Fatalf("the control run of the entry's workflow was refused: %v", err)
	}
}

func TestNewRefusesAReadEntryItCannotServe(t *testing.T) {
	job, err := exchange.ParseSettingJobProjects("BROKER_EXCHANGE_JOB_WORKFLOWS", "public", "public")
	if err != nil {
		t.Fatal(err)
	}
	with := func(change func(*github.ReadEntry)) []github.ReadEntry {
		entry := readEntry()
		change(&entry)
		return []github.ReadEntry{entry}
	}
	for _, c := range []struct {
		name, says string
		config     github.Config
	}{
		{name: "a repository with no owner", says: "<owner>/<name>", config: github.Config{Reads: with(func(e *github.ReadEntry) { e.Repository = "example-repo" })}},
		{name: "no repository ID", says: "repository ID must be a canonical positive decimal string", config: github.Config{Reads: with(func(e *github.ReadEntry) { e.RepositoryID = "" })}},
		{name: "a repository ID with a leading zero", says: "repository ID must be a canonical positive decimal string", config: github.Config{Reads: with(func(e *github.ReadEntry) { e.RepositoryID = "0" + readRepositoryID })}},
		{name: "a path outside .github/workflows", says: "literal .yml or .yaml file", config: github.Config{Reads: with(func(e *github.ReadEntry) { e.Workflow = "runbook.yaml" })}},
		{name: "a ref pattern", says: "is a pattern", config: github.Config{Reads: with(func(e *github.ReadEntry) { e.Ref = "refs/heads/*" })}},
		{name: "a tag", says: "not a branch's ref", config: github.Config{Reads: with(func(e *github.ReadEntry) { e.Ref = "refs/tags/v1" })}},
		{name: "an event that is no event's name", says: "not the name of a GitHub event", config: github.Config{Reads: with(func(e *github.ReadEntry) { e.Event = "workflow_dispatch,push" })}},
		// GitHub runs a fork's pull_request_target run with the base branch's ref and workflow file,
		// so the entry's ref cannot tell it from a run the repository started.
		{name: "the event pull_request_target", says: "pull_request_target", config: github.Config{Reads: with(func(e *github.ReadEntry) { e.Event = "pull_request_target" })}},
		{name: "no service", says: "must be a service's name", config: github.Config{Reads: with(func(e *github.ReadEntry) { e.Service = " " })}},
		{name: "a service that is no service's name", says: "must be a service's name", config: github.Config{Reads: with(func(e *github.ReadEntry) { e.Service = "Example Reader" })}},
		{name: "the shared owner as the service", says: "must be a service's name", config: github.Config{Reads: with(func(e *github.ReadEntry) { e.Service = policy.OwnerShared })}},
		{name: "an unusable session", says: exchange.SessionRule, config: github.Config{Reads: with(func(e *github.ReadEntry) { e.Session = "two words" })}},
		{name: "the workflow listed twice", says: "listed twice", config: github.Config{Reads: []github.ReadEntry{readEntry(), readEntry()}}},
		{name: "the workflow an ordinary entry lists at another ref", says: "BROKER_EXCHANGE_WORKFLOWS lists the same workflow", config: github.Config{
			Workflows: []github.WorkflowEntry{{Repository: repository, Workflow: readWorkflow, Ref: "refs/heads/release", Project: project, Person: person}},
			Reads:     []github.ReadEntry{readEntry()},
		}},
		{name: "the workflow a job entry lists", says: "BROKER_EXCHANGE_JOB_WORKFLOWS lists the same workflow", config: github.Config{
			Workflows: []github.WorkflowEntry{{Repository: repository, Workflow: readWorkflow, Ref: ref, Job: job}},
			Reads:     []github.ReadEntry{readEntry()},
		}},
		{name: "the workflow a result entry lists", says: "BROKER_EXCHANGE_RESULT_WORKFLOWS lists the same workflow", config: github.Config{
			Results: []github.ResultEntry{{Repository: repository, Workflow: readWorkflow, WorkflowRef: ref, RefPattern: "refs/heads/*", Project: project, Person: person}},
			Reads:   []github.ReadEntry{readEntry()},
		}},
		{name: "the workflow a deploy entry records with", says: "BROKER_EXCHANGE_DEPLOY_WORKFLOWS lists the same workflow", config: github.Config{
			Deploys: []github.DeployEntry{{Repository: repository, RepositoryID: deployRepositoryID, Workflow: deployWorkflow, Ref: ref, Recorder: readWorkflow, Session: deploySession}},
			Reads:   []github.ReadEntry{readEntry()},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := github.New(c.config)
			if err == nil || !strings.Contains(err.Error(), c.says) || !strings.Contains(err.Error(), readSetting) {
				t.Fatalf("github.New(%s) = %v, %v; want a refusal naming %s and saying %q", c.name, p, err, readSetting, c.says)
			}
		})
	}
	if _, err := github.New(github.Config{Reads: []github.ReadEntry{readEntry()}}); err != nil {
		t.Fatalf("github.New of the control entry: %v", err)
	}
}

// The broker builds one exchange.Set from every provider's listings at start; a second identity
// that fixes the read entry's session must be refused there, or either could hold the name.
func TestTheReadEntryReservesItsSession(t *testing.T) {
	if _, err := exchange.NewSet(reading(t).Listings()); err != nil {
		t.Fatalf("exchange.NewSet of the read entry beside an ordinary entry: %v", err)
	}
	p, err := github.New(github.Config{
		Workflows: []github.WorkflowEntry{{Repository: repository, Workflow: nightly, Ref: ref, Project: project, Person: person, Session: readSession}},
		Reads:     []github.ReadEntry{readEntry()},
	})
	if err == nil {
		_, err = exchange.NewSet(p.Listings())
	}
	if err == nil || !strings.Contains(err.Error(), strconv.Quote(readSession)) || !strings.Contains(err.Error(), readSetting) {
		t.Fatalf("start with an ordinary entry that fixes the read entry's session %q = %v; want a refusal naming the session and %s", readSession, err, readSetting)
	}
}

// A read entry may list the workflow a result entry's recorder is called from: the recorder's job
// is written in its own file, at its own ref, so the run is the result entry's, not the reader's.
func TestAReadEntryLeavesTheResultRunsOfItsWorkflowToTheirEntry(t *testing.T) {
	entry := readEntry()
	entry.Workflow = resultsCaller
	p, err := github.New(github.Config{Results: []github.ResultEntry{resultEntry(resultsPattern)}, Reads: []github.ReadEntry{entry}})
	if err != nil {
		t.Fatalf("github.New of a read entry of %s beside the result entry it calls: %v", resultsCaller, err)
	}
	const branch = "refs/heads/legion/ACME-1"
	claims, err := decide(p, resultRunToken(branch), "", nil)
	run := resultRun(branch)
	want := exchange.Claims{Session: resultsSession, Person: person, Scope: exchange.ProjectScopeResults, Projects: []string{project}, Principal: resultsPrincipal, CI: &run}
	if err != nil || !sameClaims(claims, want) {
		t.Fatalf("Decide(a run of %s on %s whose job is written in %s) = %+v, %v; want the result entry's %+v", resultsCaller, branch, resultsWorkflow, claims, err, want)
	}
	other := resultRunToken(branch)
	other["repository_id"] = readRepositoryID
	other["job_workflow_ref"] = repository + "/.github/workflows/other.yaml@" + ref
	if _, err := decide(p, other, "", nil); !errors.Is(err, exchange.ErrNoEntry) {
		t.Errorf("Decide(a run of %s whose job is written in a file no entry lists) = %v, want %v", resultsCaller, err, exchange.ErrNoEntry)
	}
}

func TestLoadReadsTheReadWorkflows(t *testing.T) {
	c, err := github.LoadConfig(getenv(withGitHub()))
	if err != nil {
		t.Fatal(err)
	}
	if c.Reads != nil {
		t.Fatalf("Reads = %v, want nil when %s is unset", c.Reads, readSetting)
	}
	head := repository + "=" + readRepositoryID + "="
	entry := head + readWorkflow + "=" + ref + "=" + readEvent + "=" + readService + "="
	e := withGitHub()
	e[readSetting] = entry + readSession + "\t" + head + ".github/workflows/other.yml=" + ref + "=schedule=other-reader=read=2"
	if c, err = github.LoadConfig(getenv(e)); err != nil {
		t.Fatal(err)
	}
	want := []github.ReadEntry{
		readEntry(),
		{Repository: repository, RepositoryID: readRepositoryID, Workflow: ".github/workflows/other.yml", Ref: ref, Event: "schedule", Service: "other-reader", Session: "read=2"},
	}
	if !reflect.DeepEqual(c.Reads, want) {
		t.Fatalf("Reads = %+v, want %+v", c.Reads, want)
	}
	if _, err := github.New(c); err != nil {
		t.Fatalf("github.New of the loaded entries: %v", err)
	}
	for _, bad := range []string{
		head + readWorkflow + "=" + ref + "=" + readEvent + "=" + readService,
		entry,
		// The entry with no repository ID, as a broker read it before the ID was part of the form.
		repository + "=" + readWorkflow + "=" + ref + "=" + readEvent + "=" + readService + "=" + readSession,
		repository + "==" + readWorkflow + "=" + ref + "=" + readEvent + "=" + readService + "=" + readSession,
		repository + "=0" + readRepositoryID + "=" + readWorkflow + "=" + ref + "=" + readEvent + "=" + readService + "=" + readSession,
		head + readWorkflow + "=" + ref + "==" + readService + "=" + readSession,
		head + readWorkflow + "=" + ref + "=" + readEvent + "==" + readSession,
		head + readWorkflow + "=refs/heads/*=" + readEvent + "=" + readService + "=" + readSession,
		head + "runbook.yaml=" + ref + "=" + readEvent + "=" + readService + "=" + readSession,
		"example-repo=" + readRepositoryID + "=" + readWorkflow + "=" + ref + "=" + readEvent + "=" + readService + "=" + readSession,
		head + readWorkflow + "=" + ref + "=Push=" + readService + "=" + readSession,
		head + readWorkflow + "=" + ref + "=pull_request_target=" + readService + "=" + readSession,
		head + readWorkflow + "=" + ref + "=" + readEvent + "=Reader=" + readSession,
	} {
		e := withGitHub()
		e[readSetting] = bad
		if _, err := github.LoadConfig(getenv(e)); err == nil || !strings.Contains(err.Error(), readSetting) || !strings.Contains(err.Error(), strconv.Quote(bad)) {
			t.Errorf("%s = %q: err = %v, want a refusal naming the setting and the entry", readSetting, bad, err)
		}
	}
	e = withGitHub()
	e[readSetting] = entry + "a " + entry + "b"
	if _, err := github.LoadConfig(getenv(e)); err == nil || !strings.Contains(err.Error(), readWorkflow) || !strings.Contains(err.Error(), strconv.Quote(entry+"b")) {
		t.Errorf("a workflow listed twice: err = %v, want a refusal naming the path and the repeated entry", err)
	}
	if _, err := github.LoadConfig(getenv(map[string]string{readSetting: entry + readSession})); err == nil ||
		!strings.HasPrefix(err.Error(), readSetting+" needs BROKER_EXCHANGE_GITHUB_ISSUER and BROKER_EXCHANGE_GITHUB_AUDIENCE") {
		t.Errorf("%s with no GitHub issuer: err = %v, want a refusal naming the setting and the issuer", readSetting, err)
	}
}
