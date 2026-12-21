package github_test

import (
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/github"
)

const (
	// deployWorkflow is the workflow a deploy entry lists, and deploySession the session it fixes.
	deployWorkflow = ".github/workflows/deploy.yaml"
	deploySession  = "example-deploys"
	// deployEnvironment is the GitHub environment whose jobs record deploys.
	deployEnvironment = "production"
	deployPrincipal   = "workflow:" + repository + "/" + deployWorkflow + "@" + ref
	deployService     = repository + "/" + deployWorkflow + "@" + ref
)

// deployEntry is the deploy entry every deploy decision test lists.
func deployEntry() github.DeployEntry {
	return github.DeployEntry{
		Repository: repository, Workflow: deployWorkflow, Ref: ref,
		Environments: []string{deployEnvironment, "staging"}, Session: deploySession,
	}
}

// deploying is the provider of one deploy entry beside the release workflow's ordinary entry.
func deploying(t *testing.T) *github.Provider {
	t.Helper()
	p, err := github.New(github.Config{
		Workflows: []github.WorkflowEntry{{Repository: repository, Workflow: workflow, Ref: ref, Project: project, Person: person}},
		Deploys:   []github.DeployEntry{deployEntry()},
	})
	if err != nil {
		t.Fatalf("github.New: %v", err)
	}
	return p
}

// deployToken is a run of the deploy workflow on main whose job names environment; an empty
// environment is a job that names none, whose token carries no environment claim.
func deployToken(environment string) map[string]any {
	token := workflowToken(repository, runRef(deployWorkflow), runRef(deployWorkflow), ref)
	if environment != "" {
		token["environment"] = environment
	}
	return token
}

// TestADeployEntryAnswersARunInAnEnvironmentItLists: a run of the entry's workflow, on its ref,
// whose job names one of the entry's environments, gets the deploy token: the workflow as its
// service, no person, no project, the entry's session and the project scope deploys. Every run of
// the workflow is one principal.
func TestADeployEntryAnswersARunInAnEnvironmentItLists(t *testing.T) {
	p := deploying(t)
	want := exchange.Claims{Session: deploySession, Service: deployService, Scope: exchange.ProjectScopeDeploys, Principal: deployPrincipal}
	for _, c := range []struct {
		name    string
		token   map[string]any
		session string
	}{
		{name: "a job in the first environment", token: deployToken(deployEnvironment)},
		{name: "a job in the second environment", token: deployToken("staging")},
		{name: "a request naming the entry's session", token: deployToken(deployEnvironment), session: deploySession},
		{name: "another run of the workflow", token: withRun(deployToken(deployEnvironment), "4243")},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := decide(p, c.token, c.session, nil)
			if err != nil || !reflect.DeepEqual(claims, want) {
				t.Fatalf("decide(%s) = %+v, %v; want %+v", c.name, claims, err, want)
			}
		})
	}
}

// TestADeployEntryRefusesEveryOtherRun: a job of the entry's workflow in an environment the entry
// does not list, or in none, gets no token, and neither does a job written in another workflow,
// a request naming another session, nor one naming a project, since the deploy token names none.
func TestADeployEntryRefusesEveryOtherRun(t *testing.T) {
	p := deploying(t)
	for _, c := range []struct {
		name     string
		token    map[string]any
		session  string
		projects []string
		want     error
		names    string
	}{
		{name: "a job in another environment", token: deployToken("unlisted-environment"), want: exchange.ErrNoEntry, names: "unlisted-environment"},
		{name: "a job in an environment extending a listed name", token: deployToken("production-eu"), want: exchange.ErrNoEntry, names: "production-eu"},
		{name: "a job in an environment that is a prefix of a listed name", token: deployToken("prod"), want: exchange.ErrNoEntry, names: "prod"},
		{name: "a job of another repository's workflow of that path", token: func() map[string]any {
			other := "example-org/other-repo/" + deployWorkflow + "@" + ref
			token := workflowToken("example-org/other-repo", other, other, ref)
			token["environment"] = deployEnvironment
			return token
		}(), want: exchange.ErrNoEntry, names: ""},
		{name: "a job of a workflow whose path differs in case", token: func() map[string]any {
			other := repository + "/.github/workflows/Deploy.yaml@" + ref
			token := workflowToken(repository, other, other, ref)
			token["environment"] = deployEnvironment
			return token
		}(), want: exchange.ErrNoEntry, names: ""},
		{name: "a job in an environment that differs in case", token: deployToken("Production"), want: exchange.ErrNoEntry, names: "Production"},
		{name: "a job that names no environment", token: deployToken(""), want: exchange.ErrNoEntry, names: "environment"},
		{name: "an environment claim that is no string", token: func() map[string]any {
			token := deployToken("")
			token["environment"] = 7
			return token
		}(), want: exchange.ErrNoEntry, names: "environment"},
		{name: "a job written in a reusable workflow", token: func() map[string]any {
			token := workflowToken(repository, runRef(deployWorkflow), runRef(".github/workflows/reusable.yaml"), ref)
			token["environment"] = deployEnvironment
			return token
		}(), want: exchange.ErrNoEntry, names: ".github/workflows/reusable.yaml"},
		{name: "a run on another ref", token: func() map[string]any {
			topic := repository + "/" + deployWorkflow + "@refs/heads/topic"
			token := workflowToken(repository, topic, topic, "refs/heads/topic")
			token["environment"] = deployEnvironment
			return token
		}(), want: exchange.ErrNoEntry, names: "refs/heads/topic"},
		{name: "a session the entry does not fix", token: deployToken(deployEnvironment), session: "another-session", want: exchange.ErrSessionMismatch, names: deploySession},
		{name: "a project", token: deployToken(deployEnvironment), projects: []string{project}, want: exchange.ErrProjectsFixed, names: project},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := decide(p, c.token, c.session, c.projects)
			if !errors.Is(err, c.want) {
				t.Fatalf("decide(%s) = %+v, %v; want %v", c.name, claims, err, c.want)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("decide(%s) refused with %q, which does not name %q", c.name, err, c.names)
			}
		})
	}
}

func TestDeployWorkflowsKeepTheirEnvironmentsAndSessionsSeparate(t *testing.T) {
	e := withGitHub()
	e["BROKER_EXCHANGE_DEPLOY_WORKFLOWS"] = deployWorkflowEntry + "=production=example-deploys " +
		"example-org/example-repo=.github/workflows/release.yaml=refs/heads/release=staging=example-release"
	cfg, err := github.LoadConfig(getenv(e))
	if err != nil {
		t.Fatal(err)
	}
	p, err := github.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		path, ref, environment, session, wrongEnvironment, wrongSession string
	}{
		{deployWorkflow, ref, "production", deploySession, "staging", "example-release"},
		{".github/workflows/release.yaml", "refs/heads/release", "staging", "example-release", "production", deploySession},
	} {
		t.Run(row.session, func(t *testing.T) {
			address := repository + "/" + row.path + "@" + row.ref
			token := workflowToken(repository, address, address, row.ref)
			token["environment"] = row.environment
			got, err := decide(p, token, row.session, nil)
			want := exchange.Claims{Session: row.session, Service: address, Scope: exchange.ProjectScopeDeploys, Principal: "workflow:" + address}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("trade = %+v, %v; want %+v", got, err, want)
			}
			if _, err := decide(p, token, row.wrongSession, nil); !errors.Is(err, exchange.ErrSessionMismatch) {
				t.Fatalf("trade for the other workflow's session = %v; want a session mismatch", err)
			}
			token["environment"] = row.wrongEnvironment
			if _, err := decide(p, token, row.session, nil); !errors.Is(err, exchange.ErrNoEntry) {
				t.Fatalf("trade in the other workflow's environment = %v; want no entry", err)
			}
		})
	}
}

// TestNewRefusesADeployEntryItCannotServe: a deploy entry names a repository of the form
// <owner>/<name>, a path, a ref, at least one environment, each a GitHub environment's name, and
// a session; it fixes its session, so its records name one writer. A workflow is listed one way:
// a deploy entry beside an ordinary, a job or a result entry of the same workflow, or a second
// deploy entry of it, is refused, naming both entries where there are two.
func TestNewRefusesADeployEntryItCannotServe(t *testing.T) {
	with := func(change func(*github.DeployEntry)) github.DeployEntry {
		entry := deployEntry()
		change(&entry)
		return entry
	}
	for _, c := range []struct {
		name  string
		cfg   github.Config
		names string
	}{
		{name: "a repository not of the form <owner>/<name>",
			cfg: github.Config{Deploys: []github.DeployEntry{with(func(e *github.DeployEntry) { e.Repository = "example-repo" })}}, names: "<owner>/<name>"},
		{name: "no path",
			cfg: github.Config{Deploys: []github.DeployEntry{with(func(e *github.DeployEntry) { e.Workflow = " " })}}, names: "path"},
		{name: "no ref",
			cfg: github.Config{Deploys: []github.DeployEntry{with(func(e *github.DeployEntry) { e.Ref = "" })}}, names: "ref"},
		{name: "no environment",
			cfg: github.Config{Deploys: []github.DeployEntry{with(func(e *github.DeployEntry) { e.Environments = nil })}}, names: "environment"},
		{name: "a blank environment",
			cfg: github.Config{Deploys: []github.DeployEntry{with(func(e *github.DeployEntry) { e.Environments = []string{deployEnvironment, ""} })}}, names: "environment"},
		{name: "an environment holding a space",
			cfg: github.Config{Deploys: []github.DeployEntry{with(func(e *github.DeployEntry) { e.Environments = []string{"pro duction"} })}}, names: strconv.Quote("pro duction")},
		{name: "an environment listed twice",
			cfg: github.Config{Deploys: []github.DeployEntry{with(func(e *github.DeployEntry) { e.Environments = []string{deployEnvironment, deployEnvironment} })}}, names: deployEnvironment},
		{name: "no session",
			cfg: github.Config{Deploys: []github.DeployEntry{with(func(e *github.DeployEntry) { e.Session = "" })}}, names: "session"},
		{name: "a session no request could name",
			cfg: github.Config{Deploys: []github.DeployEntry{with(func(e *github.DeployEntry) { e.Session = "two words" })}}, names: exchange.SessionRule},
		{name: "a workflow an ordinary entry lists too",
			cfg: github.Config{
				Workflows: []github.WorkflowEntry{{Repository: repository, Workflow: deployWorkflow, Ref: ref, Project: project, Person: person}},
				Deploys:   []github.DeployEntry{deployEntry()},
			}, names: "workflow entry 1"},
		{name: "a workflow a result entry lists too",
			cfg: github.Config{
				Results: []github.ResultEntry{{Repository: repository, Workflow: deployWorkflow, WorkflowRef: ref, RefPattern: "refs/heads/*", Project: project, Person: person}},
				Deploys: []github.DeployEntry{deployEntry()},
			}, names: "result entry 1"},
		{name: "a workflow two deploy entries list",
			cfg: github.Config{Deploys: []github.DeployEntry{deployEntry(), with(func(e *github.DeployEntry) { e.Session = "other-deploys" })}}, names: "deploy entry 1"},
		{name: "a workflow an ordinary entry lists at another ref",
			cfg: github.Config{
				Workflows: []github.WorkflowEntry{{Repository: repository, Workflow: deployWorkflow, Ref: "refs/heads/release", Project: project, Person: person}},
				Deploys:   []github.DeployEntry{deployEntry()},
			}, names: "workflow entry 1"},
		{name: "a workflow a second deploy entry lists at another ref",
			cfg: github.Config{Deploys: []github.DeployEntry{deployEntry(), with(func(e *github.DeployEntry) { e.Ref, e.Session = "refs/heads/release", "other-deploys" })}}, names: "deploy entry 1"},
		{name: "an environment holding a slash",
			cfg: github.Config{Deploys: []github.DeployEntry{with(func(e *github.DeployEntry) { e.Environments = []string{"prod/eu"} })}}, names: strconv.Quote("prod/eu")},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := github.New(c.cfg); err == nil || !strings.Contains(err.Error(), c.names) {
				t.Fatalf("github.New(%s) = %v; want a refusal naming %q", c.name, err, c.names)
			}
		})
	}
}

// TestTheDeployEntryReservesItsSession: the session a deploy entry fixes is reserved for the
// entry's workflow, so no other caller takes it, and the entry's listing names no person, no
// project and no job list.
func TestTheDeployEntryReservesItsSession(t *testing.T) {
	p := deploying(t)
	registry, err := identity.NewRegistry([]identity.Provider{p}, nil)
	if err != nil {
		t.Fatalf("NewRegistry: %v", err)
	}
	want := []exchange.Reservation{{Session: deploySession, Principal: deployPrincipal}}
	if got := registry.Policy().Reservations(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Reservations = %+v, want %+v", got, want)
	}
	var found bool
	for _, listing := range p.Listings() {
		if listing.Principal != deployPrincipal {
			continue
		}
		found = true
		if listing.Session != deploySession || listing.Person != "" || listing.Project != "" || listing.Job.Listed() {
			t.Errorf("the deploy entry's listing = %+v; want the session %s and no person, project or job list", listing, deploySession)
		}
	}
	if !found {
		t.Fatalf("the provider lists %+v, none of them %s", p.Listings(), deployPrincipal)
	}
}

// deployWorkflowEntry is the identity, <repository>=<workflow path>=<ref>, of the workflow
// BROKER_EXCHANGE_DEPLOY_WORKFLOWS lists in these tests.
const deployWorkflowEntry = "example-org/example-repo=.github/workflows/deploy.yaml=refs/heads/main"

// TestLoadReadsTheDeployWorkflows pins BROKER_EXCHANGE_DEPLOY_WORKFLOWS:
// <repository>=<workflow path>=<ref>=<environment>[,<environment>…]=<session> entries in order,
// none when unset, and refusals naming the setting and the entry for one not of that form, with a
// blank field or environment, or listing a workflow twice. A workflow another workflow setting
// lists too is refused naming both settings. It needs GitHub's issuer and audience, whose tokens
// its runs present.
func TestLoadReadsTheDeployWorkflows(t *testing.T) {
	c, err := github.LoadConfig(getenv(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Deploys != nil {
		t.Fatalf("Deploys = %v, want nil when BROKER_EXCHANGE_DEPLOY_WORKFLOWS is unset", c.Deploys)
	}
	e := withGitHub()
	e["BROKER_EXCHANGE_DEPLOY_WORKFLOWS"] = deployWorkflowEntry + "=production,staging=example-deploys\t" +
		"example-org/example-repo=.github/workflows/other.yaml=refs/heads/main=legion=deploys=2"
	c, err = github.LoadConfig(getenv(e))
	if err != nil {
		t.Fatal(err)
	}
	want := []github.DeployEntry{
		{Repository: repository, Workflow: deployWorkflow, Ref: ref, Environments: []string{"production", "staging"}, Session: "example-deploys"},
		{Repository: repository, Workflow: ".github/workflows/other.yaml", Ref: ref, Environments: []string{"legion"}, Session: "deploys=2"},
	}
	if !reflect.DeepEqual(c.Deploys, want) {
		t.Fatalf("Deploys = %+v, want %+v", c.Deploys, want)
	}
	for _, bad := range []string{
		deployWorkflowEntry,
		deployWorkflowEntry + "=production",
		deployWorkflowEntry + "=production=",
		deployWorkflowEntry + "==example-deploys",
		deployWorkflowEntry + "=production,=example-deploys",
		"example-org/example-repo=.github/workflows/deploy.yaml==production=example-deploys",
		"=.github/workflows/deploy.yaml=refs/heads/main=production=example-deploys",
		"example-org/example-repo==refs/heads/main=production=example-deploys",
		"example-repo=.github/workflows/deploy.yaml=refs/heads/main=production=example-deploys",
		deployWorkflowEntry + "=production,production=example-deploys",
		deployWorkflowEntry + "=production/blue=example-deploys",
	} {
		e := withGitHub()
		e["BROKER_EXCHANGE_DEPLOY_WORKFLOWS"] = bad
		if _, err := github.LoadConfig(getenv(e)); err == nil || !strings.Contains(err.Error(), "BROKER_EXCHANGE_DEPLOY_WORKFLOWS") || !strings.Contains(err.Error(), strconv.Quote(bad)) {
			t.Errorf("BROKER_EXCHANGE_DEPLOY_WORKFLOWS = %q: err = %v, want a refusal naming the setting and the entry", bad, err)
		}
	}
	e = withGitHub()
	e["BROKER_EXCHANGE_DEPLOY_WORKFLOWS"] = deployWorkflowEntry + "=production=a " + deployWorkflowEntry + "=staging=b"
	if _, err := github.LoadConfig(getenv(e)); err == nil || !strings.Contains(err.Error(), "names the workflow "+deployWorkflowEntry+" twice") {
		t.Errorf("BROKER_EXCHANGE_DEPLOY_WORKFLOWS naming one workflow twice: err = %v, want a refusal naming the workflow", err)
	}
	for _, other := range []struct{ setting, value string }{
		{"BROKER_EXCHANGE_WORKFLOWS", deployWorkflowEntry + "=EXAMPLE=ada@example.com"},
		{"BROKER_EXCHANGE_JOB_WORKFLOWS", deployWorkflowEntry + "=public"},
	} {
		e := withGitHub()
		e["BROKER_EXCHANGE_DEPLOY_WORKFLOWS"] = deployWorkflowEntry + "=production=example-deploys"
		e[other.setting] = other.value
		want := "BROKER_EXCHANGE_DEPLOY_WORKFLOWS and " + other.setting + " both name the workflow " + deployWorkflowEntry
		if _, err := github.LoadConfig(getenv(e)); err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("a workflow %s lists too: err = %v, want a refusal starting %q", other.setting, err, want)
		}
	}
	otherRef := strings.Replace(deployWorkflowEntry, "=refs/heads/main", "=refs/heads/release", 1)
	for _, other := range []struct{ setting, value string }{
		{"BROKER_EXCHANGE_WORKFLOWS", otherRef + "=EXAMPLE=ada@example.com"},
		{"BROKER_EXCHANGE_JOB_WORKFLOWS", otherRef + "=public"},
		{"BROKER_EXCHANGE_DEPLOY_WORKFLOWS", deployWorkflowEntry + "=production=example-deploys " + otherRef + "=staging=other-deploys"},
	} {
		t.Run("same workflow at another ref/"+other.setting, func(t *testing.T) {
			e := withGitHub()
			e["BROKER_EXCHANGE_DEPLOY_WORKFLOWS"] = deployWorkflowEntry + "=production=example-deploys"
			e[other.setting] = other.value
			if _, err := github.LoadConfig(getenv(e)); err == nil {
				t.Fatal("LoadConfig admitted a second entry for the same deploy workflow at another ref")
			}
		})
	}
	e = withGitHub()
	e["BROKER_EXCHANGE_DEPLOY_WORKFLOWS"] = deployWorkflowEntry + "=production=example-deploys"
	e["BROKER_EXCHANGE_RESULT_WORKFLOWS"] = "example-org/example-repo=.github/workflows/deploy.yaml=refs/heads/release=refs/heads/*=EXAMPLE=ada@example.com"
	const resultConflict = "BROKER_EXCHANGE_DEPLOY_WORKFLOWS and BROKER_EXCHANGE_RESULT_WORKFLOWS both name the workflow example-org/example-repo=.github/workflows/deploy.yaml"
	if _, err := github.LoadConfig(getenv(e)); err == nil || !strings.HasPrefix(err.Error(), resultConflict) {
		t.Errorf("a workflow BROKER_EXCHANGE_RESULT_WORKFLOWS lists at another ref: err = %v, want a refusal starting %q", err, resultConflict)
	}
	if _, err := github.LoadConfig(getenv(map[string]string{"BROKER_EXCHANGE_DEPLOY_WORKFLOWS": deployWorkflowEntry + "=production=example-deploys"})); err == nil ||
		!strings.HasPrefix(err.Error(), "BROKER_EXCHANGE_DEPLOY_WORKFLOWS needs BROKER_EXCHANGE_GITHUB_ISSUER and BROKER_EXCHANGE_GITHUB_AUDIENCE") {
		t.Errorf("BROKER_EXCHANGE_DEPLOY_WORKFLOWS with no GitHub issuer: err = %v, want a refusal naming the setting and the issuer", err)
	}
}
