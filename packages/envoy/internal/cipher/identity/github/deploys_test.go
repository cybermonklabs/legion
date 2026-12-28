package github_test

import (
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/github"
)

const (
	deployWorkflow     = ".github/workflows/deploy.yaml"
	deployRecorder     = ".github/workflows/dispatch-record.yaml"
	deployRepositoryID = "1418087578"
	deploySession      = "example-deploys"
	deployPrincipal    = "workflow:" + repository + "/" + deployWorkflow + "@" + ref
	deployService      = repository + "/" + deployWorkflow + "@" + ref
)

func deployEntry() github.DeployEntry {
	return github.DeployEntry{
		Repository: repository, RepositoryID: deployRepositoryID, Workflow: deployWorkflow,
		Ref: ref, Recorder: deployRecorder, Session: deploySession,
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

func deployToken() map[string]any {
	token := workflowToken(repository, runRef(deployWorkflow), runRef(deployRecorder), ref)
	token["repository_id"] = deployRepositoryID
	return token
}

func TestADeployEntryAnswersThePinnedRecorder(t *testing.T) {
	p := deploying(t)
	want := exchange.Claims{Session: deploySession, Service: deployService, Scope: exchange.ProjectScopeDeploys, Principal: deployPrincipal}
	for _, c := range []struct {
		name    string
		token   map[string]any
		session string
	}{
		{name: "the pinned recorder", token: deployToken()},
		{name: "a request naming the entry's session", token: deployToken(), session: deploySession},
		{name: "another run of the workflow", token: withRun(deployToken(), "4243")},
		{name: "an environment claim does not change the answer", token: withDeployClaim("environment", "unlisted")},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := decide(p, c.token, c.session, nil)
			if err != nil || !reflect.DeepEqual(claims, want) {
				t.Fatalf("decide(%s) = %+v, %v; want %+v", c.name, claims, err, want)
			}
		})
	}
}

func withDeployClaim(name string, value any) map[string]any {
	token := deployToken()
	if value == nil {
		delete(token, name)
	} else {
		token[name] = value
	}
	return token
}

// Wrong signed identities get no authority, even when the request names a session or project.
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
		{name: "another repository with the same paths and ID", token: func() map[string]any {
			const other = "example-org/other-repo"
			token := workflowToken(other, other+"/"+deployWorkflow+"@"+ref, other+"/"+deployRecorder+"@"+ref, ref)
			token["repository_id"] = deployRepositoryID
			return token
		}(), want: exchange.ErrNoEntry},
		{name: "missing caller claim", token: withDeployClaim("workflow_ref", nil), want: exchange.ErrClaimMissing, names: "workflow_ref"},
		{name: "a different caller path", token: withDeployClaim("workflow_ref", runRef(".github/workflows/preview.yaml")), want: exchange.ErrNoEntry},
		{name: "a caller path that differs in case", token: withDeployClaim("workflow_ref", runRef(".github/workflows/Deploy.yaml")), want: exchange.ErrNoEntry},
		{name: "a caller ref that differs from the run ref", token: withDeployClaim("workflow_ref", repository+"/"+deployWorkflow+"@refs/heads/topic"), want: exchange.ErrClaimMissing, names: "workflow_ref"},
		{name: "a signed branch ref that differs in case", token: func() map[string]any {
			const upper = "refs/heads/Main"
			token := workflowToken(repository, repository+"/"+deployWorkflow+"@"+upper, repository+"/"+deployRecorder+"@"+upper, upper)
			token["repository_id"] = deployRepositoryID
			return token
		}(), want: exchange.ErrNoEntry},
		{name: "missing reusable workflow claim", token: withDeployClaim("job_workflow_ref", nil), want: exchange.ErrClaimMissing, names: "job_workflow_ref"},
		{name: "a direct deploy job", token: withDeployClaim("job_workflow_ref", runRef(deployWorkflow)), want: exchange.ErrNoEntry, names: deployRecorder},
		{name: "a different reusable workflow", token: withDeployClaim("job_workflow_ref", runRef(".github/workflows/reusable.yaml")), want: exchange.ErrNoEntry, names: deployRecorder},
		{name: "a reusable workflow path that differs in case", token: withDeployClaim("job_workflow_ref", runRef(".github/workflows/Dispatch-record.yaml")), want: exchange.ErrNoEntry, names: deployRecorder},
		{name: "a reusable workflow ref that differs in case", token: withDeployClaim("job_workflow_ref", repository+"/"+deployRecorder+"@refs/heads/Main"), want: exchange.ErrNoEntry, names: deployRecorder},
		{name: "a reusable workflow in another repository", token: withDeployClaim("job_workflow_ref", "example-org/other-repo/"+deployRecorder+"@"+ref), want: exchange.ErrNoEntry, names: deployRecorder},
		{name: "a malformed repository ID", token: withDeployClaim("repository_id", "+1418087578"), want: exchange.ErrClaimMissing, names: "repository_id"},
		{name: "mismatched repository ID checked before session", token: withDeployClaim("repository_id", "7"), session: "another-session", want: exchange.ErrNoEntry, names: "repository_id"},
		{name: "a session the entry does not fix", token: deployToken(), session: "another-session", want: exchange.ErrSessionMismatch, names: deploySession},
		{name: "a project", token: deployToken(), projects: []string{project}, want: exchange.ErrProjectsFixed, names: project},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := decide(p, c.token, c.session, c.projects)
			if !errors.Is(err, c.want) || !reflect.DeepEqual(claims, exchange.Claims{}) {
				t.Fatalf("decide(%s) = %+v, %v; want %v", c.name, claims, err, c.want)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("decide(%s) refused with %q, which does not name %q", c.name, err, c.names)
			}
		})
	}
}

func TestDeployWorkflowsKeepTheirRecorderRefsAndSessionsSeparate(t *testing.T) {
	e := withGitHub()
	e["BROKER_EXCHANGE_DEPLOY_WORKFLOWS"] = deployWorkflowEntry + "=" + deploySession + " " +
		repository + "=" + deployRepositoryID + "=.github/workflows/release.yaml=refs/heads/release=" + deployRecorder + "=example-release"
	cfg, err := github.LoadConfig(getenv(e))
	if err != nil {
		t.Fatal(err)
	}
	p, err := github.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		path, ref, session, wrongRef, wrongSession string
	}{
		{deployWorkflow, ref, deploySession, "refs/heads/release", "example-release"},
		{".github/workflows/release.yaml", "refs/heads/release", "example-release", ref, deploySession},
	} {
		t.Run(row.session, func(t *testing.T) {
			address := repository + "/" + row.path + "@" + row.ref
			token := workflowToken(repository, address, repository+"/"+deployRecorder+"@"+row.ref, row.ref)
			token["repository_id"] = deployRepositoryID
			got, err := decide(p, token, row.session, nil)
			want := exchange.Claims{Session: row.session, Service: address, Scope: exchange.ProjectScopeDeploys, Principal: "workflow:" + address}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("trade = %+v, %v; want %+v", got, err, want)
			}
			if _, err := decide(p, token, row.wrongSession, nil); !errors.Is(err, exchange.ErrSessionMismatch) {
				t.Fatalf("trade for the other workflow's session = %v; want a session mismatch", err)
			}
			token["job_workflow_ref"] = repository + "/" + deployRecorder + "@" + row.wrongRef
			if _, err := decide(p, token, row.session, nil); !errors.Is(err, exchange.ErrNoEntry) {
				t.Fatalf("trade with the recorder at the other caller's ref = %v; want no entry", err)
			}
		})
	}
}

// Direct provider construction checks the same required identity and session fields as LoadConfig.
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
		{name: "no repository ID",
			cfg: github.Config{Deploys: []github.DeployEntry{with(func(e *github.DeployEntry) { e.RepositoryID = "" })}}, names: "repository ID"},
		{name: "a noncanonical repository ID",
			cfg: github.Config{Deploys: []github.DeployEntry{with(func(e *github.DeployEntry) { e.RepositoryID = "01" })}}, names: "repository ID"},
		{name: "no recorder path",
			cfg: github.Config{Deploys: []github.DeployEntry{with(func(e *github.DeployEntry) { e.Recorder = "" })}}, names: "recorder path"},
		{name: "a recorder path with traversal",
			cfg: github.Config{Deploys: []github.DeployEntry{with(func(e *github.DeployEntry) { e.Recorder = ".github/workflows/../record.yaml" })}}, names: "recorder path"},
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
		{name: "a caller path that is a pattern",
			cfg: github.Config{Deploys: []github.DeployEntry{with(func(e *github.DeployEntry) { e.Workflow = ".github/workflows/depl*y.yaml" })}}, names: "caller path"},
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

const (
	deploySetting       = "BROKER_EXCHANGE_DEPLOY_WORKFLOWS"
	deployWorkflowEntry = repository + "=" + deployRepositoryID + "=" + deployWorkflow + "=" + ref + "=" + deployRecorder
)

// The setting reads six fields, with only the session allowed to contain "=".
func TestLoadReadsTheDeployWorkflows(t *testing.T) {
	c, err := github.LoadConfig(getenv(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Deploys != nil {
		t.Fatalf("Deploys = %v, want nil when BROKER_EXCHANGE_DEPLOY_WORKFLOWS is unset", c.Deploys)
	}
	e := withGitHub()
	e[deploySetting] = deployWorkflowEntry + "=" + deploySession + "\t" +
		repository + "=" + deployRepositoryID + "=.github/workflows/other.yml=" + ref + "=" + deployRecorder + "=deploys=2"
	c, err = github.LoadConfig(getenv(e))
	if err != nil {
		t.Fatal(err)
	}
	want := []github.DeployEntry{
		deployEntry(),
		{Repository: repository, RepositoryID: deployRepositoryID, Workflow: ".github/workflows/other.yml", Ref: ref, Recorder: deployRecorder, Session: "deploys=2"},
	}
	if !reflect.DeepEqual(c.Deploys, want) {
		t.Fatalf("Deploys = %+v, want %+v", c.Deploys, want)
	}
	for _, bad := range []string{
		deployWorkflowEntry,
		deployWorkflowEntry + "=",
		repository + "=0=" + deployWorkflow + "=" + ref + "=" + deployRecorder + "=" + deploySession,
		repository + "=１２=" + deployWorkflow + "=" + ref + "=" + deployRecorder + "=" + deploySession,
		repository + "==" + deployWorkflow + "=" + ref + "=" + deployRecorder + "=" + deploySession,
		repository + "=" + deployRepositoryID + "==" + ref + "=" + deployRecorder + "=" + deploySession,
		repository + "=" + deployRepositoryID + "=" + deployWorkflow + "==" + deployRecorder + "=" + deploySession,
		repository + "=" + deployRepositoryID + "=" + deployWorkflow + "=refs/heads/*=" + deployRecorder + "=" + deploySession,
		repository + "=" + deployRepositoryID + "=" + deployWorkflow + "=" + ref + "==" + deploySession,
		repository + "=" + deployRepositoryID + "=" + deployWorkflow + "=" + ref + "=record.yaml=" + deploySession,
		repository + "=" + deployRepositoryID + "=" + deployWorkflow + "=" + ref + "=.github/workflows/record.txt=" + deploySession,
		"=" + deployRepositoryID + "=" + deployWorkflow + "=" + ref + "=" + deployRecorder + "=" + deploySession,
		"example-repo=" + deployRepositoryID + "=" + deployWorkflow + "=" + ref + "=" + deployRecorder + "=" + deploySession,
		repository + "=" + deployWorkflow + "=" + ref + "=production=" + deploySession,
		repository + "=" + deployWorkflow + "=" + ref + "=production=" + deploySession + "=extra",
	} {
		e := withGitHub()
		e["BROKER_EXCHANGE_DEPLOY_WORKFLOWS"] = bad
		if _, err := github.LoadConfig(getenv(e)); err == nil || !strings.Contains(err.Error(), "BROKER_EXCHANGE_DEPLOY_WORKFLOWS") || !strings.Contains(err.Error(), strconv.Quote(bad)) {
			t.Errorf("BROKER_EXCHANGE_DEPLOY_WORKFLOWS = %q: err = %v, want a refusal naming the setting and the entry", bad, err)
		}
	}
	e = withGitHub()
	e[deploySetting] = deployWorkflowEntry + "=a " + deployWorkflowEntry + "=b"
	if _, err := github.LoadConfig(getenv(e)); err == nil || !strings.Contains(err.Error(), deployWorkflow) || !strings.Contains(err.Error(), strconv.Quote(deployWorkflowEntry+"=b")) {
		t.Errorf("duplicate deploy caller: err = %v, want a refusal naming the path and the repeated entry", err)
	}
	if _, err := github.LoadConfig(getenv(map[string]string{deploySetting: deployWorkflowEntry + "=" + deploySession})); err == nil ||
		!strings.HasPrefix(err.Error(), "BROKER_EXCHANGE_DEPLOY_WORKFLOWS needs BROKER_EXCHANGE_GITHUB_ISSUER and BROKER_EXCHANGE_GITHUB_AUDIENCE") {
		t.Errorf("BROKER_EXCHANGE_DEPLOY_WORKFLOWS with no GitHub issuer: err = %v, want a refusal naming the setting and the issuer", err)
	}
}

func TestDeployPathsCannotBeUsedByOtherWorkflowModes(t *testing.T) {
	job, err := exchange.ParseSettingJobProjects("BROKER_EXCHANGE_JOB_WORKFLOWS", "public", "public")
	if err != nil {
		t.Fatal(err)
	}
	const otherRef = "refs/heads/release"
	for _, path := range []string{deployWorkflow, deployRecorder} {
		for _, at := range []string{ref, otherRef} {
			for _, mode := range []struct {
				setting, tail, location string
				set                     func(*github.Config)
			}{
				{"BROKER_EXCHANGE_WORKFLOWS", "=EXAMPLE=ada@example.com", "workflow entry 1", func(c *github.Config) {
					c.Workflows = []github.WorkflowEntry{{Repository: repository, Workflow: path, Ref: at, Project: project, Person: person}}
				}},
				{"BROKER_EXCHANGE_JOB_WORKFLOWS", "=public", "workflow entry 1", func(c *github.Config) {
					c.Workflows = []github.WorkflowEntry{{Repository: repository, Workflow: path, Ref: at, Job: job}}
				}},
				{"BROKER_EXCHANGE_RESULT_WORKFLOWS", "=refs/heads/*=EXAMPLE=ada@example.com", "result entry 1", func(c *github.Config) {
					c.Results = []github.ResultEntry{{Repository: repository, Workflow: path, WorkflowRef: at, RefPattern: "refs/heads/*", Project: project, Person: person}}
				}},
			} {
				t.Run(mode.setting+"/"+path+"@"+at, func(t *testing.T) {
					e := withGitHub()
					e[deploySetting] = deployWorkflowEntry + "=" + deploySession
					e[mode.setting] = repository + "=" + path + "=" + at + mode.tail
					if _, err := github.LoadConfig(getenv(e)); err == nil || !strings.Contains(err.Error(), deploySetting) || !strings.Contains(err.Error(), mode.setting) || !strings.Contains(err.Error(), path) {
						t.Fatalf("LoadConfig: %v; want a collision naming both settings and the path", err)
					}
					cfg := github.Config{Deploys: []github.DeployEntry{deployEntry()}}
					mode.set(&cfg)
					if _, err := github.New(cfg); err == nil || !strings.Contains(err.Error(), "deploy entry 1") || !strings.Contains(err.Error(), mode.location) || !strings.Contains(err.Error(), path) {
						t.Fatalf("New: %v; want a collision naming both entries and the path", err)
					}
				})
			}
		}
	}
}

func TestDeployCallersCannotAliasRecorders(t *testing.T) {
	first := deployEntry()
	alias := github.DeployEntry{
		Repository: repository, RepositoryID: deployRepositoryID, Workflow: deployRecorder,
		Ref: "refs/heads/release", Recorder: ".github/workflows/other.yaml", Session: "other-deploys",
	}
	self := first
	self.Recorder = self.Workflow
	for _, entries := range [][]github.DeployEntry{{first, alias}, {alias, first}, {self}} {
		e := withGitHub()
		var fields []string
		for _, entry := range entries {
			fields = append(fields, strings.Join([]string{entry.Repository, entry.RepositoryID, entry.Workflow, entry.Ref, entry.Recorder, entry.Session}, "="))
		}
		e[deploySetting] = strings.Join(fields, " ")
		if _, err := github.LoadConfig(getenv(e)); err == nil || !strings.Contains(err.Error(), "both") {
			t.Errorf("LoadConfig(%v): %v; want a collision", entries, err)
		}
		if _, err := github.New(github.Config{Deploys: entries}); err == nil || !strings.Contains(err.Error(), "both") {
			t.Errorf("New(%v): %v; want a collision", entries, err)
		}
	}
}

func TestDeployPathsDoNotFallThroughAndUnrelatedModesStillWork(t *testing.T) {
	const jobPath = ".github/workflows/job.yaml"
	e := withGitHub()
	e[deploySetting] = deployWorkflowEntry + "=" + deploySession
	e["BROKER_EXCHANGE_WORKFLOWS"] = repository + "=" + workflow + "=" + ref + "=" + project + "=" + person
	e["BROKER_EXCHANGE_JOB_WORKFLOWS"] = repository + "=" + jobPath + "=" + ref + "=public"
	e["BROKER_EXCHANGE_RESULT_WORKFLOWS"] = repository + "=" + resultsWorkflow + "=" + resultsWorkflowRef + "=" + resultsPattern + "=" + project + "=" + person
	cfg, err := github.LoadConfig(getenv(e))
	if err != nil {
		t.Fatal(err)
	}
	p, err := github.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	const branch = "refs/heads/legion/ACME-1"
	token := resultRunToken(branch)
	for _, path := range []string{deployWorkflow, deployRecorder} {
		token["workflow_ref"] = repository + "/" + path + "@" + branch
		if claims, err := decide(p, token, "", nil); !errors.Is(err, exchange.ErrNoEntry) || !reflect.DeepEqual(claims, exchange.Claims{}) {
			t.Errorf("trade of %s = %+v, %v; want refusal without authority", path, claims, err)
		}
	}
	for _, row := range []struct {
		path string
		want exchange.Claims
	}{
		{workflow, exchange.Claims{Session: "other-run", Principal: releasePrincipal, Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}}},
		{jobPath, exchange.Claims{Session: "other-run", Principal: "workflow:" + runRef(jobPath), Service: runRef(jobPath), Scope: exchange.ProjectScopePublic, Job: true}},
	} {
		token := workflowToken(repository, runRef(row.path), runRef(row.path), ref)
		if got, err := decide(p, token, "other-run", nil); err != nil || !reflect.DeepEqual(got, row.want) {
			t.Errorf("unrelated run of %s = %+v, %v; want %+v", row.path, got, err, row.want)
		}
		token["job_workflow_ref"] = runRef(deployRecorder)
		token["repository_id"] = deployRepositoryID
		if got, err := decide(p, token, "other-run", nil); !errors.Is(err, exchange.ErrNoEntry) || !reflect.DeepEqual(got, exchange.Claims{}) {
			t.Errorf("recorder called by %s = %+v, %v; want refusal without authority", row.path, got, err)
		}
	}
	claims, err := decide(p, resultRunToken(branch), "", nil)
	run := resultRun(branch)
	want := exchange.Claims{Session: resultsSession, Person: person, Scope: exchange.ProjectScopeResults, Projects: []string{project}, Principal: resultsPrincipal, CI: &run}
	if err != nil || !sameClaims(claims, want) {
		t.Fatalf("unrelated results trade = %+v, %v; want %+v", claims, err, want)
	}
}

func TestDeployRecorderOnlyAdmitsTheTwoPinnedCallers(t *testing.T) {
	const recorder = ".github/workflows/dispatch-record.yaml"
	const repositoryID = "1418087578"
	const branch = "refs/heads/topic"
	const envoy = ".github/workflows/envoy.yaml"
	const seed = ".github/workflows/seed.yaml"
	e := withGitHub()
	e["BROKER_EXCHANGE_DEPLOY_WORKFLOWS"] = repository + "=" + repositoryID + "=" + envoy + "=" + ref + "=" + recorder + "=envoy-deploys " +
		repository + "=" + repositoryID + "=" + seed + "=" + ref + "=" + recorder + "=seed-deploys"
	cfg, err := github.LoadConfig(getenv(e))
	if err != nil {
		t.Fatal(err)
	}
	p, err := github.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, caller, called, tokenRef string
		repoID                         any
		session                        string
	}{
		{"Envoy", runRef(envoy), runRef(recorder), ref, repositoryID, "envoy-deploys"},
		{"Seed", runRef(seed), runRef(recorder), ref, repositoryID, "seed-deploys"},
		{"third main caller", runRef(".github/workflows/other.yaml"), runRef(recorder), ref, repositoryID, ""},
		{"Envoy on a branch", repository + "/" + envoy + "@" + branch, runRef(recorder), branch, repositoryID, ""},
		{"Seed on a branch", repository + "/" + seed + "@" + branch, runRef(recorder), branch, repositoryID, ""},
		{"recorder on a branch", runRef(envoy), repository + "/" + recorder + "@" + branch, ref, repositoryID, ""},
		{"direct Envoy job", runRef(envoy), runRef(envoy), ref, repositoryID, ""},
		{"same repository name, different ID", runRef(envoy), runRef(recorder), ref, "1418087579", ""},
		{"missing repository ID", runRef(envoy), runRef(recorder), ref, nil, ""},
		{"non-string repository ID", runRef(envoy), runRef(recorder), ref, 1418087578, ""},
		{"noncanonical repository ID", runRef(envoy), runRef(recorder), ref, "0" + repositoryID, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			token := workflowToken(repository, c.caller, c.called, c.tokenRef)
			if c.repoID != nil {
				token["repository_id"] = c.repoID
			}
			claims, err := decide(p, token, "", nil)
			if c.session == "" {
				if err == nil || claims.Scope != 0 {
					t.Fatalf("unexpected authority: %+v, %v", claims, err)
				}
				return
			}
			want := exchange.Claims{Session: c.session, Service: c.caller, Scope: exchange.ProjectScopeDeploys, Principal: "workflow:" + c.caller}
			if err != nil || !reflect.DeepEqual(claims, want) {
				t.Fatalf("trade = %+v, %v; want %+v", claims, err, want)
			}
		})
	}
}
