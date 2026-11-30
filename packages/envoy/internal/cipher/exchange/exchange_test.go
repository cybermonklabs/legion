package exchange_test

import (
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	workerAccount = "system:serviceaccount:example-ns:example-worker"
	daemonAccount = "system:serviceaccount:example-ns:example-daemon"
	// readerAccount is the account the read entry lists, readerService the service its token
	// names and readerSession the session it fixes.
	readerAccount = "system:serviceaccount:example-ns:example-reader"
	readerService = "example-reader"
	readerSession = "example-reader-session"
	repository    = "example-org/example-repo"
	workflow      = ".github/workflows/release.yaml"
	nightly       = ".github/workflows/nightly.yaml"
	ref           = "refs/heads/main"
	project       = "ACME"
	person        = "ada@example.com"
	// fixedSession is the session name the daemon account's entry fixes, nightlySession the one
	// the nightly workflow's entry fixes, and machineSession the one the fixed fleet's entry
	// fixes: one name belongs to one principal, so two entries never fix the same one.
	fixedSession   = "legion-daemon:ACME"
	nightlySession = "ci-nightly"
	machineSession = "example-fleet-1"
	podUID         = "11111111-2222-3333-4444-555555555555"
	// firstIssuer and secondIssuer are the names, in BROKER_K8S_OIDC_ISSUER, of the two clusters'
	// issuers whose tokens the listed accounts' pods present; thirdIssuer names a cluster no entry
	// names.
	firstIssuer  = "first"
	secondIssuer = "second"
	thirdIssuer  = "third"
	credentialID = "66666666-7777-8888-9999-aaaaaaaaaaaa"
	// The three Google accounts the set lists, each a placeholder: pinnedAccount is held to one
	// Compute Engine project and one instance-name pattern and writes for a person, poolAccount
	// is pinned to nothing and names no person, so its machines are its service and nothing
	// else, and fixedAccount is pinned to nothing and fixes the session its machines write
	// under. strangerAccount is listed nowhere.
	pinnedAccount   = "example-fleet@example-project.iam.gserviceaccount.com"
	poolAccount     = "example-pool@example-project.iam.gserviceaccount.com"
	fixedAccount    = "example-fixed@example-project.iam.gserviceaccount.com"
	strangerAccount = "example-stranger@example-project.iam.gserviceaccount.com"
	cloudProject    = "example-project"
	instanceGlob    = "example-vm-*"
	instanceName    = "example-vm-7"
	pinnedService   = "example-fleet"
	poolService     = "example-pool"
	// signInDomain is the Google Workspace domain BROKER_SIGNIN_DOMAIN names in these tests, the
	// one a person signing in on a machine must belong to; otherDomain is any other Workspace,
	// and stranger a person of it.
	signInDomain = "example.com"
	otherDomain  = "other.example"
	stranger     = "mallory@other.example"
	// resultsWorkflow is the workflow the result entry lists, taken at resultsWorkflowRef, the
	// repository's default branch, on every branch resultsPattern matches: its runs write the
	// results of their own run, of the project's spec checks and of each check CI proves whose
	// ci_check names the job of that run, and nothing else, under resultsSession. resultsCaller is
	// the workflow on a run's branch that calls it at resultsWorkflowRef, commitSHA is the commit
	// a run of it was started for, and workflowSHA the commit of resultsWorkflow at
	// resultsWorkflowRef whose jobs the run ran (job_workflow_sha).
	resultsWorkflow    = ".github/workflows/ci-results.yaml"
	resultsWorkflowRef = "refs/heads/main"
	resultsCaller      = ".github/workflows/ci.yaml"
	resultsPattern     = "refs/heads/*/*"
	resultsSession     = "ci-results:" + repository + "/" + resultsWorkflow
	commitSHA          = "0123456789abcdef0123456789abcdef01234567"
	workflowSHA        = "89abcdef0123456789abcdef0123456789abcdef"
	// The job entries the set lists, each naming its identity and a job list and no person.
	// jobAccount's pods name their sessions and write ACME, publicJobAccount's name theirs and
	// reach every public project and the private projects publicJobs names, and
	// fixedJobAccount's write ACME under the session the entry fixes. jobWorkflow is public and
	// names its sessions, and fixedJobWorkflow writes ACME under the session its entry fixes;
	// the same goes for the two Google accounts of the service jobService, the fixed one pinned
	// as pinnedAccount is.
	jobAccount             = "system:serviceaccount:example-ns:example-job"
	publicJobAccount       = "system:serviceaccount:example-ns:example-public-job"
	fixedJobAccount        = "system:serviceaccount:example-ns:example-fixed-job"
	jobWorkflow            = ".github/workflows/dispatch-job.yaml"
	fixedJobWorkflow       = ".github/workflows/dispatch-nightly.yaml"
	jobMachineAccount      = "example-job@example-project.iam.gserviceaccount.com"
	fixedJobMachineAccount = "example-fixed-job@example-project.iam.gserviceaccount.com"
	jobService             = "example-jobs"
	jobPodSession          = "example-job-pod"
	jobRunSession          = "example-job-run"
	jobMachineSession      = "example-job-machine"
	// publicJobs is the public entries' job list as a setting may spell it, its keys unsorted,
	// and privA and privB are the private projects it names.
	publicJobs = "public,PRIVB,PRIVA"
	privA      = "PRIVA"
	privB      = "PRIVB"
)

// The principals the listed entries' session names belong to, as the exchange spells them.
const (
	workerPrincipal  = "account:" + workerAccount
	daemonPrincipal  = "account:" + daemonAccount
	readerPrincipal  = "account:" + readerAccount
	releasePrincipal = "workflow:" + repository + "/" + workflow + "@" + ref
	nightlyPrincipal = "workflow:" + repository + "/" + nightly + "@" + ref
	personPrincipal  = "person:" + person
	pinnedPrincipal  = "google:" + pinnedAccount
	poolPrincipal    = "google:" + poolAccount
	fixedPrincipal   = "google:" + fixedAccount
	resultsPrincipal = "workflow-results:" + repository + "/" + resultsWorkflow

	jobPrincipal              = "account:" + jobAccount
	publicJobPrincipal        = "account:" + publicJobAccount
	fixedJobPrincipal         = "account:" + fixedJobAccount
	jobWorkflowPrincipal      = "workflow:" + repository + "/" + jobWorkflow + "@" + ref
	fixedJobWorkflowPrincipal = "workflow:" + repository + "/" + fixedJobWorkflow + "@" + ref
	jobMachinePrincipal       = "google:" + jobMachineAccount
	fixedJobMachinePrincipal  = "google:" + fixedJobMachineAccount
)

// listed is the set every decision test asks: one account whose sessions name themselves, whose
// pods exchange from both clusters, one account whose session the entry fixes, whose pods exchange
// from the first alone, one read entry, whose pods exchange from the first alone too, the same
// pair for one workflow of one repository on one ref, one result entry for another workflow of
// that repository, three Google accounts — one pinned to a project and an instance-name pattern
// that writes for a person, one pinned to nothing that names no person, and one that fixes the
// session its machines write under — and the job entries: three accounts, whose pods exchange
// from the first cluster alone, two workflows and two Google accounts that name a job list and no
// person.
func listed(t *testing.T) *exchange.Set {
	t.Helper()
	set, err := exchange.NewSet(
		[]exchange.AccountEntry{
			{Account: workerAccount, Project: project, Person: person, Issuers: []string{firstIssuer, secondIssuer}},
			{Account: daemonAccount, Project: project, Person: person, Session: fixedSession, Issuers: []string{firstIssuer}},
			{Account: jobAccount, Job: jobList(t, project), Issuers: []string{firstIssuer}},
			{Account: publicJobAccount, Job: jobList(t, publicJobs), Issuers: []string{firstIssuer}},
			{Account: fixedJobAccount, Job: jobList(t, project), Session: jobPodSession, Issuers: []string{firstIssuer}},
		},
		[]exchange.ReadEntry{{Account: readerAccount, Service: readerService, Session: readerSession, Issuers: []string{firstIssuer}}},
		[]exchange.WorkflowEntry{
			{Repository: repository, Workflow: workflow, Ref: ref, Project: project, Person: person},
			{Repository: repository, Workflow: nightly, Ref: ref, Project: project, Person: person, Session: nightlySession},
			{Repository: repository, Workflow: jobWorkflow, Ref: ref, Job: jobList(t, publicJobs)},
			{Repository: repository, Workflow: fixedJobWorkflow, Ref: ref, Job: jobList(t, project), Session: jobRunSession},
		},
		[]exchange.ResultWorkflowEntry{
			{Repository: repository, Workflow: resultsWorkflow, WorkflowRef: resultsWorkflowRef, RefPattern: resultsPattern, Project: project, Person: person},
		},
		[]exchange.GoogleEntry{
			{Account: pinnedAccount, Service: pinnedService, CloudProject: cloudProject, Instance: instanceGlob, Project: project, Person: person},
			{Account: poolAccount, Service: poolService},
			{Account: fixedAccount, Service: poolService, Session: machineSession},
			{Account: jobMachineAccount, Service: jobService, Job: jobList(t, publicJobs)},
			{Account: fixedJobMachineAccount, Service: jobService, CloudProject: cloudProject, Instance: instanceGlob, Job: jobList(t, project), Session: jobMachineSession},
		},
		signInDomain,
	)
	if err != nil {
		t.Fatalf("NewSet: %v", err)
	}
	return set
}

// podToken is a projected service-account token's claims as the exchange is handed them, bound to
// podUID unless uid is empty.
func podToken(account, uid string) map[string]any {
	token := map[string]any{"sub": account}
	if uid != "" {
		token["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": uid}}
	}
	return token
}

// workflowToken is a GitHub workflow run's token claims. jobRef is the workflow the job itself is
// written in, which differs from workflowRef only for a run that called a reusable workflow.
func workflowToken(repo, workflowRef, jobRef, gitRef string) map[string]any {
	return map[string]any{
		"repository":       repo,
		"workflow_ref":     workflowRef,
		"job_workflow_ref": jobRef,
		"ref":              gitRef,
		"run_id":           "4242",
	}
}

// runRef is the workflow_ref a run of path in repository on ref carries.
func runRef(path string) string { return repository + "/" + path + "@" + ref }

func TestNewSetRefusesAnEntryItCannotServe(t *testing.T) {
	account := exchange.AccountEntry{Account: workerAccount, Project: project, Person: person, Issuers: []string{firstIssuer}}
	flow := exchange.WorkflowEntry{Repository: repository, Workflow: workflow, Ref: ref, Project: project, Person: person}
	with := func(change func(*exchange.AccountEntry)) exchange.AccountEntry {
		entry := account
		change(&entry)
		return entry
	}
	withFlow := func(change func(*exchange.WorkflowEntry)) exchange.WorkflowEntry {
		entry := flow
		change(&entry)
		return entry
	}
	machine := exchange.GoogleEntry{Account: pinnedAccount, Service: pinnedService}
	withMachine := func(change func(*exchange.GoogleEntry)) exchange.GoogleEntry {
		entry := machine
		change(&entry)
		return entry
	}
	reader := exchange.ReadEntry{Account: readerAccount, Service: readerService, Session: readerSession, Issuers: []string{firstIssuer}}
	withReader := func(change func(*exchange.ReadEntry)) exchange.ReadEntry {
		entry := reader
		change(&entry)
		return entry
	}
	for _, c := range []struct {
		name      string
		machines  []exchange.GoogleEntry
		accounts  []exchange.AccountEntry
		reads     []exchange.ReadEntry
		workflows []exchange.WorkflowEntry
		names     string
	}{
		{name: "an account that is not a service account subject",
			accounts: []exchange.AccountEntry{with(func(e *exchange.AccountEntry) { e.Account = "example-worker" })}, names: "example-worker"},
		{name: "an account with no namespace",
			accounts: []exchange.AccountEntry{with(func(e *exchange.AccountEntry) { e.Account = "system:serviceaccount:example-worker" })}, names: "system:serviceaccount:example-worker"},
		{name: "an account with text after it",
			accounts: []exchange.AccountEntry{with(func(e *exchange.AccountEntry) { e.Account = "system:serviceaccount:example-ns:example-public===x" })}, names: "example-public===x"},
		{name: "an account with text before it",
			accounts: []exchange.AccountEntry{with(func(e *exchange.AccountEntry) { e.Account = "xsystem:serviceaccount:example-ns:example-public" })}, names: "xsystem:serviceaccount:example-ns:example-public"},
		{name: "an empty account",
			accounts: []exchange.AccountEntry{with(func(e *exchange.AccountEntry) { e.Account = "" })}, names: "account entry 1"},
		{name: "an account with no project",
			accounts: []exchange.AccountEntry{with(func(e *exchange.AccountEntry) { e.Project = "  " })}, names: workerAccount},
		{name: "an account with no person",
			accounts: []exchange.AccountEntry{with(func(e *exchange.AccountEntry) { e.Person = "" })}, names: workerAccount},
		{name: "an account whose fixed session carries whitespace",
			accounts: []exchange.AccountEntry{with(func(e *exchange.AccountEntry) { e.Session = "legion daemon" })}, names: workerAccount},
		{name: "an account whose fixed session is too long",
			accounts: []exchange.AccountEntry{with(func(e *exchange.AccountEntry) { e.Session = strings.Repeat("s", exchange.MaxSessionBytes+1) })}, names: workerAccount},
		{name: "an account whose fixed session is a wildcard",
			accounts: []exchange.AccountEntry{with(func(e *exchange.AccountEntry) { e.Session = "*" })}, names: workerAccount},
		{name: "the same account twice",
			accounts: []exchange.AccountEntry{account, with(func(e *exchange.AccountEntry) { e.Project = "OTHER" })}, names: "account entry 2"},
		{name: "an account that names no issuer",
			accounts: []exchange.AccountEntry{with(func(e *exchange.AccountEntry) { e.Issuers = nil })}, names: workerAccount},
		{name: "a repository that is not <owner>/<name>",
			workflows: []exchange.WorkflowEntry{withFlow(func(e *exchange.WorkflowEntry) { e.Repository = "example-repo" })}, names: "example-repo"},
		// A repository's owner is a GitHub login, so each owner below is refused for what no
		// login holds.
		{name: "a repository whose owner holds a dot, which only a repository name may",
			workflows: []exchange.WorkflowEntry{withFlow(func(e *exchange.WorkflowEntry) { e.Repository = "a.b/example-repo" })}, names: "a.b/example-repo"},
		{name: "a repository whose owner holds a slash, which makes it no <owner>/<name>",
			workflows: []exchange.WorkflowEntry{withFlow(func(e *exchange.WorkflowEntry) { e.Repository = "a/b/example-repo" })}, names: "a/b/example-repo"},
		{name: "a repository whose owner starts with a hyphen, which no login does",
			workflows: []exchange.WorkflowEntry{withFlow(func(e *exchange.WorkflowEntry) { e.Repository = "-ada/example-repo" })}, names: "-ada/example-repo"},
		{name: "a repository whose owner starts with an underscore, which no login does",
			workflows: []exchange.WorkflowEntry{withFlow(func(e *exchange.WorkflowEntry) { e.Repository = "_ada/example-repo" })}, names: "_ada/example-repo"},
		{name: "a repository whose owner is 40 characters, past GitHub's 39",
			workflows: []exchange.WorkflowEntry{withFlow(func(e *exchange.WorkflowEntry) { e.Repository = strings.Repeat("a", 40) + "/example-repo" })},
			names:     strings.Repeat("a", 40) + "/example-repo"},
		{name: "a repository with no owner",
			workflows: []exchange.WorkflowEntry{withFlow(func(e *exchange.WorkflowEntry) { e.Repository = "/example-repo" })}, names: "/example-repo"},
		{name: "a workflow with no path",
			workflows: []exchange.WorkflowEntry{withFlow(func(e *exchange.WorkflowEntry) { e.Workflow = "" })}, names: repository},
		{name: "a workflow with no ref",
			workflows: []exchange.WorkflowEntry{withFlow(func(e *exchange.WorkflowEntry) { e.Ref = "" })}, names: workflow},
		{name: "a workflow with no project",
			workflows: []exchange.WorkflowEntry{withFlow(func(e *exchange.WorkflowEntry) { e.Project = "" })}, names: workflow},
		{name: "a workflow with no person",
			workflows: []exchange.WorkflowEntry{withFlow(func(e *exchange.WorkflowEntry) { e.Person = " " })}, names: workflow},
		{name: "a workflow whose fixed session is unprintable",
			workflows: []exchange.WorkflowEntry{withFlow(func(e *exchange.WorkflowEntry) { e.Session = "legion\x00daemon" })}, names: workflow},
		{name: "the same workflow twice",
			workflows: []exchange.WorkflowEntry{flow, withFlow(func(e *exchange.WorkflowEntry) { e.Person = "bob@example.com" })}, names: "workflow entry 2"},
		{name: "two workflows whose principals spell alike",
			workflows: []exchange.WorkflowEntry{
				withFlow(func(e *exchange.WorkflowEntry) { e.Workflow, e.Ref = ".github/workflows/a.yaml@refs/heads/b", "c" }),
				withFlow(func(e *exchange.WorkflowEntry) { e.Workflow, e.Ref = ".github/workflows/a.yaml", "refs/heads/b@c" }),
			}, names: "workflow entry 1"},
		{name: "a session name two accounts fix",
			accounts: []exchange.AccountEntry{
				with(func(e *exchange.AccountEntry) { e.Session = fixedSession }),
				{Account: daemonAccount, Project: project, Person: person, Session: fixedSession, Issuers: []string{firstIssuer}},
			}, names: "account entry 1"},
		{name: "a session name an account and a workflow fix",
			accounts:  []exchange.AccountEntry{with(func(e *exchange.AccountEntry) { e.Session = fixedSession })},
			workflows: []exchange.WorkflowEntry{withFlow(func(e *exchange.WorkflowEntry) { e.Session = fixedSession })}, names: workerAccount},
		{name: "a Google account that is not an email address",
			machines: []exchange.GoogleEntry{withMachine(func(e *exchange.GoogleEntry) { e.Account = "example-fleet" })}, names: "example-fleet"},
		{name: "a Google account written with capitals, which no token carries",
			machines: []exchange.GoogleEntry{withMachine(func(e *exchange.GoogleEntry) { e.Account = "Example-Fleet@example-project.iam.gserviceaccount.com" })},
			names:    "google entry 1"},
		{name: "a Google account with no service",
			machines: []exchange.GoogleEntry{withMachine(func(e *exchange.GoogleEntry) { e.Service = " " })}, names: pinnedAccount},
		{name: "a machine pinned to a project and no instance pattern",
			machines: []exchange.GoogleEntry{withMachine(func(e *exchange.GoogleEntry) { e.CloudProject = cloudProject })}, names: pinnedAccount},
		{name: "a machine pinned to an instance pattern and no project",
			machines: []exchange.GoogleEntry{withMachine(func(e *exchange.GoogleEntry) { e.Instance = instanceGlob })}, names: pinnedAccount},
		{name: "a machine whose instance pattern is not a pattern",
			machines: []exchange.GoogleEntry{withMachine(func(e *exchange.GoogleEntry) { e.CloudProject, e.Instance = cloudProject, "example-[vm" })},
			names:    "example-[vm"},
		{name: "a machine named a person and no project",
			machines: []exchange.GoogleEntry{withMachine(func(e *exchange.GoogleEntry) { e.Person = person })}, names: pinnedAccount},
		{name: "a machine named a project and no person",
			machines: []exchange.GoogleEntry{withMachine(func(e *exchange.GoogleEntry) { e.Project = project })}, names: pinnedAccount},
		{name: "a machine whose fixed session carries whitespace",
			machines: []exchange.GoogleEntry{withMachine(func(e *exchange.GoogleEntry) { e.Session = "example fleet" })}, names: pinnedAccount},
		{name: "the same Google account twice",
			machines: []exchange.GoogleEntry{machine, withMachine(func(e *exchange.GoogleEntry) { e.Service = poolService })}, names: "google entry 2"},
		{name: "a session name a machine and an account fix",
			accounts: []exchange.AccountEntry{with(func(e *exchange.AccountEntry) { e.Session = fixedSession })},
			machines: []exchange.GoogleEntry{withMachine(func(e *exchange.GoogleEntry) { e.Session = fixedSession })}, names: pinnedAccount},
		{name: "a read entry whose account is not a service account subject",
			reads: []exchange.ReadEntry{withReader(func(e *exchange.ReadEntry) { e.Account = "example-reader" })}, names: `read entry 1, "example-reader"`},
		{name: "a read entry with no account",
			reads: []exchange.ReadEntry{withReader(func(e *exchange.ReadEntry) { e.Account = "" })}, names: "read entry 1"},
		{name: "a read entry with a blank service",
			reads: []exchange.ReadEntry{withReader(func(e *exchange.ReadEntry) { e.Service = " " })}, names: `read entry 1, "` + readerAccount + `"`},
		{name: "a read entry with no service",
			reads: []exchange.ReadEntry{withReader(func(e *exchange.ReadEntry) { e.Service = "" })}, names: `read entry 1, "` + readerAccount + `"`},
		{name: "a read entry with no session, which it must fix",
			reads: []exchange.ReadEntry{withReader(func(e *exchange.ReadEntry) { e.Session = "" })}, names: `read entry 1, "` + readerAccount + `"`},
		{name: "a read entry whose session carries whitespace",
			reads: []exchange.ReadEntry{withReader(func(e *exchange.ReadEntry) { e.Session = "example reader" })}, names: `read entry 1, "` + readerAccount + `"`},
		{name: "a read entry whose session is too long",
			reads: []exchange.ReadEntry{withReader(func(e *exchange.ReadEntry) { e.Session = strings.Repeat("s", exchange.MaxSessionBytes+1) })}, names: `read entry 1, "` + readerAccount + `"`},
		{name: "a read entry whose session holds a wildcard",
			reads: []exchange.ReadEntry{withReader(func(e *exchange.ReadEntry) { e.Session = "example-reader.>" })}, names: `read entry 1, "` + readerAccount + `"`},
		{name: "the same read account twice",
			reads: []exchange.ReadEntry{reader, withReader(func(e *exchange.ReadEntry) { e.Session = "example-reader-other" })}, names: `read entry 2, "` + readerAccount + `"`},
		{name: "a read entry that names no issuer",
			reads: []exchange.ReadEntry{withReader(func(e *exchange.ReadEntry) { e.Issuers = nil })}, names: `read entry 1, "` + readerAccount + `"`},
		{name: "an account an account entry and a read entry both list",
			accounts: []exchange.AccountEntry{account},
			reads:    []exchange.ReadEntry{withReader(func(e *exchange.ReadEntry) { e.Account = workerAccount })}, names: `read entry 1, "` + workerAccount + `"`},
		{name: "a session name a read entry and an account fix",
			accounts: []exchange.AccountEntry{with(func(e *exchange.AccountEntry) { e.Session = readerSession })},
			reads:    []exchange.ReadEntry{reader}, names: `read entry 1, "` + readerAccount + `"`},
		// An entry names a person and its project, or a job list, and never both; a workflow entry
		// that names neither mints a token answerable to nobody. An account entry that names
		// neither acts as the account itself (TestAnAccountEntryMayNameNoPerson).
		{name: "a job account that names a person too",
			accounts: []exchange.AccountEntry{with(func(e *exchange.AccountEntry) { e.Project, e.Job = "", jobList(t, project) })}, names: workerAccount},
		{name: "a job account that names a project too",
			accounts: []exchange.AccountEntry{with(func(e *exchange.AccountEntry) { e.Person, e.Job = "", jobList(t, project) })}, names: workerAccount},
		{name: "a job account whose fixed session carries whitespace",
			accounts: []exchange.AccountEntry{{Account: workerAccount, Job: jobList(t, publicJobs), Session: "example job", Issuers: []string{firstIssuer}}}, names: workerAccount},
		{name: "an account a person entry and a job entry both list",
			accounts: []exchange.AccountEntry{account, {Account: workerAccount, Job: jobList(t, project), Issuers: []string{firstIssuer}}}, names: "account entry 2"},
		{name: "an account a job entry and a read entry both list",
			accounts: []exchange.AccountEntry{{Account: workerAccount, Job: jobList(t, project), Issuers: []string{firstIssuer}}},
			reads:    []exchange.ReadEntry{withReader(func(e *exchange.ReadEntry) { e.Account = workerAccount })}, names: `read entry 1, "` + workerAccount + `"`},
		{name: "a job workflow that names a person too",
			workflows: []exchange.WorkflowEntry{withFlow(func(e *exchange.WorkflowEntry) { e.Project, e.Job = "", jobList(t, publicJobs) })}, names: workflow},
		{name: "a job workflow that names a project too",
			workflows: []exchange.WorkflowEntry{withFlow(func(e *exchange.WorkflowEntry) { e.Person, e.Job = "", jobList(t, publicJobs) })}, names: workflow},
		{name: "a workflow naming neither a person nor a job list",
			workflows: []exchange.WorkflowEntry{withFlow(func(e *exchange.WorkflowEntry) { e.Project, e.Person = "", "" })}, names: workflow},
		{name: "a job workflow whose fixed session is unprintable",
			workflows: []exchange.WorkflowEntry{{Repository: repository, Workflow: workflow, Ref: ref, Job: jobList(t, project), Session: "example\x00job"}}, names: workflow},
		{name: "a session name a job account and a job workflow fix",
			accounts:  []exchange.AccountEntry{{Account: workerAccount, Job: jobList(t, project), Session: jobPodSession, Issuers: []string{firstIssuer}}},
			workflows: []exchange.WorkflowEntry{{Repository: repository, Workflow: workflow, Ref: ref, Job: jobList(t, project), Session: jobPodSession}}, names: workerAccount},
		{name: "a Google job entry that names a person too",
			machines: []exchange.GoogleEntry{withMachine(func(e *exchange.GoogleEntry) { e.Person, e.Job = person, jobList(t, project) })}, names: pinnedAccount},
		{name: "a Google job entry that names a project too",
			machines: []exchange.GoogleEntry{withMachine(func(e *exchange.GoogleEntry) { e.Project, e.Job = project, jobList(t, project) })}, names: pinnedAccount},
		{name: "a Google job entry that names a person and a project too",
			machines: []exchange.GoogleEntry{withMachine(func(e *exchange.GoogleEntry) { e.Project, e.Person, e.Job = project, person, jobList(t, publicJobs) })}, names: pinnedAccount},
		{name: "a Google job entry whose fixed session carries whitespace",
			machines: []exchange.GoogleEntry{withMachine(func(e *exchange.GoogleEntry) { e.Session, e.Job = "example job", jobList(t, project) })}, names: pinnedAccount},
	} {
		t.Run(c.name, func(t *testing.T) {
			set, err := exchange.NewSet(c.accounts, c.reads, c.workflows, nil, c.machines, signInDomain)
			if err == nil {
				t.Fatalf("NewSet(%s) = %v, want a refusal", c.name, set)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("NewSet(%s) refused with %q, which does not name %q", c.name, err, c.names)
			}
		})
	}
}

// TestAnAccountEntryWithNoProjectNamesNone: an account entry may name a person and no project,
// which is the shared public-session account's entry. Its pods' tokens are named, act for the
// entry's person, and name no project; a request naming one is refused as any entry's is; and
// MappedProjects answers the empty list. Only an account entry may do this: a workflow's and a
// person-naming Google entry's empty project is still refused (the table above), and a blank
// project that is not empty is still refused too.
func TestAnAccountEntryWithNoProjectNamesNone(t *testing.T) {
	set, err := exchange.NewSet([]exchange.AccountEntry{{Account: workerAccount, Person: person, Issuers: []string{firstIssuer}}}, nil, nil, nil, nil, signInDomain)
	if err != nil {
		t.Fatalf("NewSet with an account entry naming no project = %v, want it taken", err)
	}
	claims, err := set.Pod(podToken(workerAccount, podUID), firstIssuer, "public-session-1", nil)
	want := exchange.Claims{Session: "public-session-1", Person: person, Scope: exchange.ProjectScopeNamed, Principal: workerPrincipal, Instance: podUID}
	if err != nil || !reflect.DeepEqual(claims, want) {
		t.Fatalf("Pod under an entry naming no project = %+v, %v; want %+v: named, its person, no project", claims, err, want)
	}
	if _, err := set.Pod(podToken(workerAccount, podUID), firstIssuer, "public-session-1", []string{project}); !errors.Is(err, exchange.ErrProjectsFixed) {
		t.Fatalf("a request naming %s under an entry naming none = %v, want ErrProjectsFixed", project, err)
	}
	if gotPerson, projects, ok := set.MappedProjects(workerPrincipal); gotPerson != person || len(projects) != 0 || !ok {
		t.Fatalf("MappedProjects = %q, %v, %v; want %s, no project, true", gotPerson, projects, ok, person)
	}
	if _, err := exchange.NewSet([]exchange.AccountEntry{{Account: workerAccount, Project: "  ", Person: person, Issuers: []string{firstIssuer}}}, nil, nil, nil, nil, signInDomain); err == nil {
		t.Fatal("NewSet with an account entry whose project is blank but not empty = nil error, want a refusal")
	}
}

// TestAnAccountEntryMayNameNoPerson: an account entry may name neither a person nor a project
// (<service account>==), an account whose tokens act as the account itself. The set boots with
// it, and its pods' tokens are named, name no person and no project, and carry the
// account as their service, which is what Dispatch records their writes under, beside the account
// as the principal their session names belong to. An entry that fixes a session answers that
// session and no pod uid, and its session is reserved for the account as any fixed one is. A
// request naming a project is refused as under any entry naming none, and MappedProjects and
// PodProjects answer neither a person nor a project.
func TestAnAccountEntryMayNameNoPerson(t *testing.T) {
	set, err := exchange.NewSet([]exchange.AccountEntry{
		{Account: workerAccount, Issuers: []string{firstIssuer}},
		{Account: daemonAccount, Session: fixedSession, Issuers: []string{firstIssuer}},
	}, nil, nil, nil, nil, signInDomain)
	if err != nil {
		t.Fatalf("NewSet with account entries naming no person and no project = %v, want them taken", err)
	}
	claims, err := set.Pod(podToken(workerAccount, podUID), firstIssuer, "public-session-1", nil)
	want := exchange.Claims{Session: "public-session-1", Service: workerAccount, Scope: exchange.ProjectScopeNamed, Principal: workerPrincipal, Instance: podUID}
	if err != nil || !reflect.DeepEqual(claims, want) {
		t.Fatalf("Pod under an entry naming no person = %+v, %v; want %+v: named, no person, no project, the account as its service", claims, err, want)
	}
	fixed, err := set.Pod(podToken(daemonAccount, podUID), firstIssuer, "", nil)
	wantFixed := exchange.Claims{Session: fixedSession, Service: daemonAccount, Scope: exchange.ProjectScopeNamed, Principal: daemonPrincipal}
	if err != nil || !reflect.DeepEqual(fixed, wantFixed) {
		t.Fatalf("Pod under an entry naming no person that fixes its session = %+v, %v; want %+v", fixed, err, wantFixed)
	}
	if got := set.Reservations(); !reflect.DeepEqual(got, []exchange.Reservation{{Session: fixedSession, Principal: daemonPrincipal}}) {
		t.Fatalf("Reservations = %v, want the fixed session held for %s", got, daemonPrincipal)
	}
	if _, err := set.Pod(podToken(workerAccount, podUID), firstIssuer, "public-session-1", []string{project}); !errors.Is(err, exchange.ErrProjectsFixed) {
		t.Fatalf("a request naming %s under an entry naming no person = %v, want ErrProjectsFixed", project, err)
	}
	if gotPerson, projects, ok := set.MappedProjects(workerPrincipal); gotPerson != "" || projects != nil || !ok {
		t.Fatalf("MappedProjects = %q, %v, %v; want no person, no project, true", gotPerson, projects, ok)
	}
	if gotPerson, projects, ok := set.PodProjects(workerAccount, firstIssuer); gotPerson != "" || projects != nil || !ok {
		t.Fatalf("PodProjects = %q, %v, %v; want no person, no project, true", gotPerson, projects, ok)
	}
}

// TestAPersonlessEntryNamesNoProject: of the entries that name no job list, only an account entry
// that names no project may name no person: an account entry that names a project names its
// person, so no account entry's token that names a project is personless. An account entry naming a
// project and no person is refused, naming the entry and that rule; a person that is blank without
// being empty is refused whatever the project; and a workflow entry still needs a person, whether
// or not it names a project.
func TestAPersonlessEntryNamesNoProject(t *testing.T) {
	for _, c := range []struct {
		name      string
		accounts  []exchange.AccountEntry
		workflows []exchange.WorkflowEntry
		names     []string
	}{
		{name: "an account entry naming a project and no person",
			accounts: []exchange.AccountEntry{{Account: workerAccount, Project: project}},
			names:    []string{workerAccount, "names no person only when it names no project"}},
		{name: "an account entry naming no project and a blank person",
			accounts: []exchange.AccountEntry{{Account: workerAccount, Person: " "}},
			names:    []string{workerAccount, "the person is required"}},
		{name: "a workflow entry naming a project and no person",
			workflows: []exchange.WorkflowEntry{{Repository: repository, Workflow: workflow, Ref: ref, Project: project}},
			names:     []string{workflow, "the person is required"}},
		{name: "a workflow entry naming neither",
			workflows: []exchange.WorkflowEntry{{Repository: repository, Workflow: workflow, Ref: ref}},
			names:     []string{workflow}},
	} {
		t.Run(c.name, func(t *testing.T) {
			set, err := exchange.NewSet(c.accounts, nil, c.workflows, nil, nil, signInDomain)
			if err == nil {
				t.Fatalf("NewSet(%s) = %v, want a refusal", c.name, set)
			}
			for _, name := range c.names {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("NewSet(%s) refused with %q, which does not name %q", c.name, err, name)
				}
			}
		})
	}
}

func TestNewSetTakesTheSameAccountAndWorkflowKeyTwiceApart(t *testing.T) {
	set, err := exchange.NewSet(
		[]exchange.AccountEntry{{Account: workerAccount, Project: project, Person: person, Issuers: []string{firstIssuer}}},
		nil,
		[]exchange.WorkflowEntry{
			{Repository: repository, Workflow: workflow, Ref: ref, Project: project, Person: person},
			{Repository: repository, Workflow: workflow, Ref: "refs/heads/release", Project: "OTHER", Person: person},
		},
		nil, nil, signInDomain,
	)
	if err != nil {
		t.Fatalf("NewSet(one workflow on two refs): %v", err)
	}
	for _, c := range []struct {
		gitRef string
		want   string
	}{{ref, project}, {"refs/heads/release", "OTHER"}} {
		claims, err := set.Workflow(workflowToken(repository, repository+"/"+workflow+"@"+c.gitRef, repository+"/"+workflow+"@"+c.gitRef, c.gitRef), "release-bot", nil)
		if err != nil || !slices.Equal(claims.Projects, []string{c.want}) {
			t.Errorf("Workflow(on %s) = %+v, %v; want the projects [%s]", c.gitRef, claims, err, c.want)
		}
	}
}

// TestNewSetTakesAManagedUsersRepository: a managed user's login ends in `_<shortcode>`, so a
// workflow entry of a repository such an account owns is read, and a run of that workflow is the
// entry's.
func TestNewSetTakesAManagedUsersRepository(t *testing.T) {
	const managed = "mona-cat_octo/example-repo"
	set, err := exchange.NewSet(nil, nil, []exchange.WorkflowEntry{{Repository: managed, Workflow: workflow, Ref: ref, Project: project, Person: person}}, nil, nil, signInDomain)
	if err != nil {
		t.Fatalf("NewSet(a workflow of %s): %v", managed, err)
	}
	run := managed + "/" + workflow + "@" + ref
	claims, err := set.Workflow(workflowToken(managed, run, run, ref), "release-bot", nil)
	if err != nil || !slices.Equal(claims.Projects, []string{project}) || claims.Person != person {
		t.Errorf("Workflow(a run of %s) = %+v, %v; want the projects [%s] for %s", managed, claims, err, project, person)
	}
}

// TestTheReservationsAreTheNamesTheEntriesFix: every session name an entry fixes is reserved for
// that entry's principal, in the order the entries were listed, and a name no entry fixes is not
// reserved at all. A job entry of each kind that fixes a session reserves it as every other entry
// does. The answer is the caller's own copy, so the set stays as it was built.
func TestTheReservationsAreTheNamesTheEntriesFix(t *testing.T) {
	set := listed(t)
	want := []exchange.Reservation{
		{Session: fixedSession, Principal: daemonPrincipal},
		{Session: jobPodSession, Principal: fixedJobPrincipal},
		{Session: readerSession, Principal: readerPrincipal},
		{Session: nightlySession, Principal: nightlyPrincipal},
		{Session: jobRunSession, Principal: fixedJobWorkflowPrincipal},
		{Session: resultsSession, Principal: resultsPrincipal},
		{Session: machineSession, Principal: fixedPrincipal},
		{Session: jobMachineSession, Principal: fixedJobMachinePrincipal},
	}
	got := set.Reservations()
	if !slices.Equal(got, want) {
		t.Fatalf("Reservations = %+v, want %+v", got, want)
	}
	got[0].Principal = "account:changed"
	if again := set.Reservations(); !slices.Equal(again, want) {
		t.Errorf("Reservations after the caller changed its copy = %+v, want %+v", again, want)
	}
}

// TestPodAnswersTheListedAccount pins what each kind of entry answers, Instance included: an
// entry that fixes no session answers the pod uid, which a registration has to name for the
// exchange to go through, and an entry that fixes one answers none, since every pod of that
// account writes under the configuration's name and is registered for nothing. An entry that
// names two issuers answers a token of either. A read entry always fixes one, and answers a token
// of the first issuer, the one it names, its service and session, the project scope that writes
// nothing, and no person and no project. The daemon account's entry fixes legion-daemon:ACME, the
// daemon session of its own project, so it answers LegionStatus too
// (TestPodGivesLegionStatusToTheDaemonsEntryAlone).
func TestPodAnswersTheListedAccount(t *testing.T) {
	set := listed(t)
	for _, c := range []struct {
		name    string
		token   map[string]any
		issuer  string
		session string
		want    exchange.Claims
	}{
		{name: "the session the request names", token: podToken(workerAccount, podUID), issuer: firstIssuer, session: "implementer-g1",
			want: exchange.Claims{Session: "implementer-g1", Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Principal: workerPrincipal, Instance: podUID}},
		{name: "a token of the second issuer the entry names", token: podToken(workerAccount, podUID), issuer: secondIssuer, session: "implementer-g1",
			want: exchange.Claims{Session: "implementer-g1", Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Principal: workerPrincipal, Instance: podUID}},
		{name: "the session the entry fixes, the request naming none", token: podToken(daemonAccount, podUID), issuer: firstIssuer, session: "",
			want: exchange.Claims{Session: fixedSession, Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, LegionStatus: true, Principal: daemonPrincipal}},
		{name: "the session the entry fixes, the request naming the same", token: podToken(daemonAccount, podUID), issuer: firstIssuer, session: fixedSession,
			want: exchange.Claims{Session: fixedSession, Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, LegionStatus: true, Principal: daemonPrincipal}},
		{name: "another pod of the account is the same principal", token: podToken(daemonAccount, "another-pod-uid"), issuer: firstIssuer, session: "",
			want: exchange.Claims{Session: fixedSession, Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, LegionStatus: true, Principal: daemonPrincipal}},
		{name: "a read entry's session, the request naming none", token: podToken(readerAccount, podUID), issuer: firstIssuer, session: "",
			want: exchange.Claims{Session: readerSession, Service: readerService, Scope: exchange.ProjectScopeNone, Principal: readerPrincipal}},
		{name: "a read entry's session, the request naming the same", token: podToken(readerAccount, podUID), issuer: firstIssuer, session: readerSession,
			want: exchange.Claims{Session: readerSession, Service: readerService, Scope: exchange.ProjectScopeNone, Principal: readerPrincipal}},
		{name: "another pod of the read account is the same principal", token: podToken(readerAccount, "another-pod-uid"), issuer: firstIssuer, session: "",
			want: exchange.Claims{Session: readerSession, Service: readerService, Scope: exchange.ProjectScopeNone, Principal: readerPrincipal}},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := set.Pod(c.token, c.issuer, c.session, nil)
			if err != nil || !reflect.DeepEqual(claims, c.want) {
				t.Fatalf("Pod(%s) = %+v, %v; want %+v", c.name, claims, err, c.want)
			}
		})
	}
}

// TestPodGivesLegionStatusToTheDaemonsEntryAlone: Pod answers LegionStatus for one kind of entry
// alone, an account entry that names a project and fixes the session legion-daemon:<that
// project>. Each other row is a pod whose token carries a session that looks like a daemon's or a
// Legion role's, and Pod answers it LegionStatus false:
//
//   - an entry of ACME that fixes no session, whose request names legion-daemon:ACME;
//   - an entry of P2 that fixes legion-daemon:P3;
//   - an entry that names no project and fixes legion-daemon: alone;
//   - an entry of ACME that fixes a Legion role's session;
//   - an entry of CASE that fixes Legion-Daemon:CASE, since the comparison holds the case;
//   - a job entry whose list is JOB and that fixes legion-daemon:JOB, since a job entry names no
//     Project (its projects are its job list);
//   - a read entry that fixes legion-daemon:READ.
//
// The decision reads the session the entry fixes, and never the session the request names.
func TestPodGivesLegionStatusToTheDaemonsEntryAlone(t *testing.T) {
	const (
		crossAccount     = "system:serviceaccount:example-ns:example-cross"
		noProjectAccount = "system:serviceaccount:example-ns:example-noproject"
		roleAccount      = "system:serviceaccount:example-ns:example-role"
		caseAccount      = "system:serviceaccount:example-ns:example-case"
		roleSession      = "legion-acme-acme-1-implementer"
	)
	set, err := exchange.NewSet(
		[]exchange.AccountEntry{
			{Account: daemonAccount, Project: project, Person: person, Session: fixedSession, Issuers: []string{firstIssuer}},
			{Account: workerAccount, Project: project, Person: person, Issuers: []string{firstIssuer}},
			{Account: crossAccount, Project: "P2", Person: person, Session: "legion-daemon:P3", Issuers: []string{firstIssuer}},
			{Account: noProjectAccount, Person: person, Session: "legion-daemon:", Issuers: []string{firstIssuer}},
			{Account: roleAccount, Project: project, Person: person, Session: roleSession, Issuers: []string{firstIssuer}},
			{Account: caseAccount, Project: "CASE", Person: person, Session: "Legion-Daemon:CASE", Issuers: []string{firstIssuer}},
			{Account: jobAccount, Job: jobList(t, "JOB"), Session: "legion-daemon:JOB", Issuers: []string{firstIssuer}},
		},
		[]exchange.ReadEntry{{Account: readerAccount, Service: readerService, Session: "legion-daemon:READ", Issuers: []string{firstIssuer}}},
		nil, nil, nil, signInDomain)
	if err != nil {
		t.Fatalf("NewSet: %v", err)
	}
	for _, c := range []struct {
		name    string
		account string
		// session is the session the request names, and claimed the one Pod answers.
		session, claimed string
		want             bool
	}{
		{name: "the daemon's entry, an account of ACME fixing legion-daemon:ACME", account: daemonAccount, claimed: fixedSession, want: true},
		{name: "the daemon's entry, the request naming the session it fixes", account: daemonAccount, session: fixedSession, claimed: fixedSession, want: true},
		{name: "an account of ACME fixing no session, whose request names legion-daemon:ACME", account: workerAccount, session: fixedSession, claimed: fixedSession},
		{name: "an account of P2 fixing legion-daemon:P3", account: crossAccount, claimed: "legion-daemon:P3"},
		{name: "an account naming no project, fixing legion-daemon:", account: noProjectAccount, claimed: "legion-daemon:"},
		{name: "an account of ACME fixing the role's session", account: roleAccount, claimed: roleSession},
		{name: "an account of CASE fixing Legion-Daemon:CASE", account: caseAccount, claimed: "Legion-Daemon:CASE"},
		{name: "a job entry of JOB fixing legion-daemon:JOB", account: jobAccount, claimed: "legion-daemon:JOB"},
		{name: "a read entry fixing legion-daemon:READ", account: readerAccount, claimed: "legion-daemon:READ"},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := set.Pod(podToken(c.account, podUID), firstIssuer, c.session, nil)
			if err != nil {
				t.Fatalf("Pod(%s) = %v, want claims", c.name, err)
			}
			if claims.Session != c.claimed {
				t.Fatalf("Pod(%s) answered the session %q, want %q", c.name, claims.Session, c.claimed)
			}
			if claims.LegionStatus != c.want {
				t.Errorf("Pod(%s) answered LegionStatus %t, want %t", c.name, claims.LegionStatus, c.want)
			}
		})
	}
}

// TestPodRefusesWhatItCannotDecide: each refusal names what to fix. Every entry names the first
// issuer, so a case that presents its token is refused for something other than its issuer. The
// read entry names the first issuer alone, so a token of the second or a third is refused it.
func TestPodRefusesWhatItCannotDecide(t *testing.T) {
	set := listed(t)
	for _, c := range []struct {
		name    string
		token   map[string]any
		issuer  string
		session string
		want    error
		names   string
	}{
		{name: "a token with no subject", token: map[string]any{}, issuer: firstIssuer, session: "implementer-g1", want: exchange.ErrClaimMissing, names: "sub"},
		{name: "a subject that is not a string", token: map[string]any{"sub": 7}, issuer: firstIssuer, session: "implementer-g1", want: exchange.ErrClaimMissing, names: "sub"},
		{name: "a token bound to no pod", token: podToken(workerAccount, ""), issuer: firstIssuer, session: "implementer-g1", want: exchange.ErrNoPodBinding, names: workerAccount},
		{name: "a pod binding with no uid", token: map[string]any{"sub": workerAccount, "kubernetes.io": map[string]any{"pod": map[string]any{}}}, issuer: firstIssuer,
			session: "implementer-g1", want: exchange.ErrNoPodBinding, names: workerAccount},
		{name: "an account no entry lists", token: podToken("system:serviceaccount:example-ns:example-other", podUID), issuer: firstIssuer,
			session: "implementer-g1", want: exchange.ErrNoEntry, names: "system:serviceaccount:example-ns:example-other"},
		{name: "a token of an issuer the account's entry does not name", token: podToken(daemonAccount, podUID), issuer: secondIssuer,
			session: fixedSession, want: exchange.ErrIssuerNotNamed, names: daemonAccount},
		{name: "a token of an issuer no entry names", token: podToken(workerAccount, podUID), issuer: thirdIssuer,
			session: "implementer-g1", want: exchange.ErrIssuerNotNamed, names: `"third"`},
		{name: "a read account's token of the second issuer", token: podToken(readerAccount, podUID), issuer: secondIssuer,
			session: "", want: exchange.ErrIssuerNotNamed, names: readerAccount},
		{name: "a read account's token of an issuer no entry names", token: podToken(readerAccount, podUID), issuer: thirdIssuer,
			session: "", want: exchange.ErrIssuerNotNamed, names: `"third"`},
		{name: "a session the entry does not fix", token: podToken(daemonAccount, podUID), issuer: firstIssuer, session: "implementer-g1",
			want: exchange.ErrSessionMismatch, names: fixedSession},
		{name: "a session the read entry does not fix", token: podToken(readerAccount, podUID), issuer: firstIssuer, session: "implementer-g1",
			want: exchange.ErrSessionMismatch, names: readerSession},
		{name: "a read account's token bound to no pod", token: podToken(readerAccount, ""), issuer: firstIssuer, session: "",
			want: exchange.ErrNoPodBinding, names: readerAccount},
		{name: "no session where the entry fixes none", token: podToken(workerAccount, podUID), issuer: firstIssuer, session: "",
			want: exchange.ErrSessionRequired, names: workerAccount},
		{name: "a session carrying whitespace", token: podToken(workerAccount, podUID), issuer: firstIssuer, session: "implementer g1",
			want: exchange.ErrSessionInvalid, names: workerAccount},
		{name: "a session longer than the cap", token: podToken(workerAccount, podUID), issuer: firstIssuer, session: strings.Repeat("s", exchange.MaxSessionBytes+1),
			want: exchange.ErrSessionInvalid, names: workerAccount},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := set.Pod(c.token, c.issuer, c.session, nil)
			if !errors.Is(err, c.want) {
				t.Fatalf("Pod(%s) = %+v, %v; want %v", c.name, claims, err, c.want)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("Pod(%s) refused with %q, which does not name %q", c.name, err, c.names)
			}
		})
	}
}

// TestRegistrationRefusesWhatNeedsNoRegistration pins what a pod-session registration may be
// written for: the pod of an entry that fixes no session, and nothing else. A token bound to no
// pod proves only that the account exists, an account no entry lists exchanges nothing to begin
// with, and an entry that fixes a session writes under the configuration's name, so registering
// one of its pods would say something no exchange reads. A read entry always fixes its session,
// so its account is refused as such an entry is, 409 SESSION_FIXED at the route, never as an
// account no entry lists. A job account is held to the same rule as a person's: its pod is
// registered when its entry fixes no session, and refused when it fixes one.
func TestRegistrationRefusesWhatNeedsNoRegistration(t *testing.T) {
	set := listed(t)
	for _, account := range []string{workerAccount, jobAccount} {
		if err := set.Registration(account, podUID, "implementer-g1"); err != nil {
			t.Fatalf("Registration of a pod of %s for a name of its own = %v, want it accepted", account, err)
		}
	}
	for _, c := range []struct {
		name         string
		account, uid string
		session      string
		want         error
		names        string
	}{
		{name: "a token bound to no pod", account: workerAccount, uid: "", session: "implementer-g1",
			want: exchange.ErrNoPodBinding, names: workerAccount},
		{name: "an account no entry lists", account: "system:serviceaccount:example-ns:example-other", uid: podUID,
			session: "implementer-g1", want: exchange.ErrNoEntry, names: "system:serviceaccount:example-ns:example-other"},
		{name: "an entry that fixes a session", account: daemonAccount, uid: podUID, session: fixedSession,
			want: exchange.ErrSessionFixed, names: fixedSession},
		{name: "a read entry, which fixes its session", account: readerAccount, uid: podUID, session: readerSession,
			want: exchange.ErrSessionFixed, names: readerSession},
		{name: "a job entry that fixes a session", account: fixedJobAccount, uid: podUID, session: jobPodSession,
			want: exchange.ErrSessionFixed, names: jobPodSession},
		{name: "a read entry asked for another name", account: readerAccount, uid: podUID, session: "implementer-g1",
			want: exchange.ErrSessionFixed, names: readerAccount},
		{name: "a session carrying whitespace", account: workerAccount, uid: podUID, session: "implementer g1",
			want: exchange.ErrSessionInvalid, names: workerAccount},
		{name: "no session at all", account: workerAccount, uid: podUID, session: "",
			want: exchange.ErrSessionInvalid, names: workerAccount},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := set.Registration(c.account, c.uid, c.session)
			if !errors.Is(err, c.want) {
				t.Fatalf("Registration(%s) = %v; want %v", c.name, err, c.want)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("Registration(%s) refused with %q, which does not name %q", c.name, err, c.names)
			}
		})
	}
}

func TestPodNeverRepeatsAnUnusableSessionName(t *testing.T) {
	set := listed(t)
	const unusable = "implementer\x00g1"
	_, err := set.Pod(podToken(workerAccount, podUID), firstIssuer, unusable, nil)
	if !errors.Is(err, exchange.ErrSessionInvalid) {
		t.Fatalf("Pod(an unprintable session) = %v, want ErrSessionInvalid", err)
	}
	if strings.Contains(err.Error(), unusable) {
		t.Errorf("Pod refused with %q, which repeats what the request sent", err)
	}
}

func TestWorkflowAnswersTheListedRun(t *testing.T) {
	set := listed(t)
	for _, c := range []struct {
		name    string
		token   map[string]any
		session string
		want    exchange.Claims
	}{
		{name: "the session the request names", token: workflowToken(repository, runRef(workflow), runRef(workflow), ref),
			session: "release-bot", want: exchange.Claims{Session: "release-bot", Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Principal: releasePrincipal}},
		{name: "the session the entry fixes", token: workflowToken(repository, runRef(nightly), runRef(nightly), ref),
			session: "", want: exchange.Claims{Session: nightlySession, Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Principal: nightlyPrincipal}},
		{name: "another run of the workflow is the same principal", token: withRun(workflowToken(repository, runRef(nightly), runRef(nightly), ref), "4243"),
			session: "", want: exchange.Claims{Session: nightlySession, Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Principal: nightlyPrincipal}},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := set.Workflow(c.token, c.session, nil)
			if err != nil || !reflect.DeepEqual(claims, c.want) {
				t.Fatalf("Workflow(%s) = %+v, %v; want %+v", c.name, claims, err, c.want)
			}
		})
	}
}

func TestWorkflowRefusesWhatItCannotDecide(t *testing.T) {
	set := listed(t)
	for _, c := range []struct {
		name    string
		token   map[string]any
		session string
		want    error
		names   string
	}{
		{name: "a token with no repository", token: workflowToken("", runRef(workflow), runRef(workflow), ref),
			session: "release-bot", want: exchange.ErrClaimMissing, names: "repository"},
		{name: "a token with no workflow_ref", token: workflowToken(repository, "", runRef(workflow), ref),
			session: "release-bot", want: exchange.ErrClaimMissing, names: "workflow_ref"},
		{name: "a token with no job_workflow_ref", token: workflowToken(repository, runRef(workflow), "", ref),
			session: "release-bot", want: exchange.ErrClaimMissing, names: "job_workflow_ref"},
		{name: "a token with no ref", token: workflowToken(repository, runRef(workflow), runRef(workflow), ""),
			session: "release-bot", want: exchange.ErrClaimMissing, names: "ref"},
		{name: "a workflow_ref that names no path", token: workflowToken(repository, repository+"/"+workflow, repository+"/"+workflow, ref),
			session: "release-bot", want: exchange.ErrClaimMissing, names: repository},
		{name: "a workflow_ref under another repository", token: workflowToken(repository, "example-org/other-repo/"+workflow+"@"+ref, "example-org/other-repo/"+workflow+"@"+ref, ref),
			session: "release-bot", want: exchange.ErrClaimMissing, names: repository},
		{name: "a job written in a reusable workflow", token: workflowToken(repository, runRef(workflow), runRef(".github/workflows/reusable.yaml"), ref),
			session: "release-bot", want: exchange.ErrNoEntry, names: ".github/workflows/reusable.yaml"},
		{name: "a workflow no entry lists", token: workflowToken(repository, runRef(".github/workflows/other.yaml"), runRef(".github/workflows/other.yaml"), ref),
			session: "release-bot", want: exchange.ErrNoEntry, names: ".github/workflows/other.yaml"},
		{name: "a ref no entry lists", token: workflowToken(repository, repository+"/"+workflow+"@refs/heads/topic", repository+"/"+workflow+"@refs/heads/topic", "refs/heads/topic"),
			session: "release-bot", want: exchange.ErrNoEntry, names: "refs/heads/topic"},
		{name: "a workflow_ref that does not end in the token's ref", token: workflowToken(repository, runRef(workflow), runRef(workflow), "refs/heads/topic"),
			session: "release-bot", want: exchange.ErrClaimMissing, names: runRef(workflow) + " is not " + repository + "/<path>@refs/heads/topic"},
		{name: "a repository no entry lists", token: workflowToken("example-org/other-repo", "example-org/other-repo/"+workflow+"@"+ref, "example-org/other-repo/"+workflow+"@"+ref, ref),
			session: "release-bot", want: exchange.ErrNoEntry, names: "example-org/other-repo"},
		{name: "a session the entry does not fix", token: workflowToken(repository, runRef(nightly), runRef(nightly), ref),
			session: "release-bot", want: exchange.ErrSessionMismatch, names: nightlySession},
		{name: "no session where the entry fixes none", token: workflowToken(repository, runRef(workflow), runRef(workflow), ref),
			session: "", want: exchange.ErrSessionRequired, names: workflow},
		{name: "a session carrying whitespace", token: workflowToken(repository, runRef(workflow), runRef(workflow), ref),
			session: "release bot", want: exchange.ErrSessionInvalid, names: workflow},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := set.Workflow(c.token, c.session, nil)
			if !errors.Is(err, c.want) {
				t.Fatalf("Workflow(%s) = %+v, %v; want %v", c.name, claims, err, c.want)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("Workflow(%s) refused with %q, which does not name %q", c.name, err, c.names)
			}
		})
	}
}

// withRun is token as another run of the same workflow carries it.
func withRun(token map[string]any, run string) map[string]any {
	token["run_id"] = run
	return token
}

// resultRunToken is the GitHub token claims of a run on gitRef whose job is written in
// resultsWorkflow at resultsWorkflowRef, called from resultsCaller on gitRef: the claims a plain
// workflow token carries, and the run's commit, its event, its run and attempt, its runner and the
// check run of its job, which a result entry's token carries on as its run.
func resultRunToken(gitRef string) map[string]any { return resultRunTokenOf(resultsWorkflow, gitRef) }

// resultRunTokenOf is resultRunToken for a run whose job is written in the workflow at path, at
// resultsWorkflowRef.
func resultRunTokenOf(path, gitRef string) map[string]any {
	return resultCallToken(repository+"/"+resultsCaller+"@"+gitRef, repository+"/"+path+"@"+resultsWorkflowRef, gitRef)
}

// resultCallToken is the GitHub token claims of a run on gitRef that entered through workflowRef
// and whose job is written in jobRef, at its commit workflowSHA, with the run's own claims a
// result entry's token carries on.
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

// resultRun is the run resultRunToken(gitRef) names, as the minted token carries it: its workflow
// is the one its job is written in, resultsWorkflow at resultsWorkflowRef, at the commit
// workflowSHA, whatever gitRef is.
func resultRun(gitRef string) oauthwire.CIRun {
	return oauthwire.CIRun{
		Repository: repository, WorkflowRef: repository + "/" + resultsWorkflow + "@" + resultsWorkflowRef, JobWorkflowSHA: workflowSHA, Ref: gitRef,
		SHA: commitSHA, EventName: "push", RunID: "7", RunAttempt: "2", RunnerEnvironment: "github-hosted", CheckRunID: "9",
	}
}

// resultEntry is the result entry of resultsWorkflow at resultsWorkflowRef for the ref pattern,
// writing project for person.
func resultEntry(pattern string) exchange.ResultWorkflowEntry {
	return exchange.ResultWorkflowEntry{Repository: repository, Workflow: resultsWorkflow, WorkflowRef: resultsWorkflowRef, RefPattern: pattern, Project: project, Person: person}
}

// sameClaims reports whether got is want, the run they carry compared by value: Claims holds the
// run by pointer and the projects as a slice, which reflect.DeepEqual compares by what they hold.
func sameClaims(got, want exchange.Claims) bool {
	return reflect.DeepEqual(got, want)
}

// TestAResultEntryMatchesARefByPattern: a run of the result entry's workflow on a branch its
// pattern matches is answered the claims of a token that writes the results of the entry's
// project and nothing else: the session and principal of the workflow, the entry's person and
// project, the results scope, and the run itself. A pattern segment matches one segment of the
// ref, so a branch one level deeper than the pattern is no run of the entry. The request names no
// session, since the entry fixes it, and one that names another is refused.
func TestAResultEntryMatchesARefByPattern(t *testing.T) {
	set := listed(t)
	const branch = "refs/heads/legion/ACME-1"
	claims, err := set.Workflow(resultRunToken(branch), "", nil)
	run := resultRun(branch)
	want := exchange.Claims{Session: resultsSession, Person: person, Scope: exchange.ProjectScopeResults, Projects: []string{project}, Principal: resultsPrincipal, CI: &run}
	if err != nil || !sameClaims(claims, want) {
		t.Fatalf("Workflow(a run on %s) = %+v (run %+v), %v; want %+v (run %+v)", branch, claims, claims.CI, err, want, run)
	}
	if _, err := set.Workflow(resultRunToken("refs/heads/a/b/c"), "", nil); !errors.Is(err, exchange.ErrNoEntry) {
		t.Errorf("Workflow(a run on refs/heads/a/b/c) = %v, want %v: %s matches two segments after refs/heads/", err, exchange.ErrNoEntry, resultsPattern)
	}
	if _, err := set.Workflow(resultRunToken("refs/heads/main"), "", nil); !errors.Is(err, exchange.ErrNoEntry) {
		t.Errorf("Workflow(a run on refs/heads/main) = %v, want %v", err, exchange.ErrNoEntry)
	}
	if _, err := set.Workflow(resultRunToken(branch), "release-bot", nil); !errors.Is(err, exchange.ErrSessionMismatch) || !strings.Contains(err.Error(), resultsSession) {
		t.Errorf("Workflow(a run naming another session) = %v, want %v naming %s", err, exchange.ErrSessionMismatch, resultsSession)
	}
	if again, err := set.Workflow(resultRunToken(branch), resultsSession, nil); err != nil || !sameClaims(again, want) {
		t.Errorf("Workflow(a run naming the session the entry fixes) = %+v, %v; want %+v", again, err, want)
	}
	// A request may name the entry's project, which changes nothing, and no other.
	if named, err := set.Workflow(resultRunToken(branch), "", []string{project}); err != nil || !sameClaims(named, want) {
		t.Errorf("Workflow(a run naming its entry's project) = %+v, %v; want %+v", named, err, want)
	}
	if _, err := set.Workflow(resultRunToken(branch), "", []string{"OTHER"}); !errors.Is(err, exchange.ErrProjectsFixed) {
		t.Errorf("Workflow(a run naming another project) = %v, want %v", err, exchange.ErrProjectsFixed)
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
	set := listed(t)
	const branch = "refs/heads/legion/ACME-1"
	branchCopy := repository + "/" + resultsWorkflow + "@" + branch
	claims, err := set.Workflow(resultCallToken(branchCopy, branchCopy, branch), "", nil)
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
	claims, err = set.Workflow(resultCallToken(caller, defaultCopy, branch), "", nil)
	run := resultRun(branch)
	want := exchange.Claims{Session: resultsSession, Person: person, Scope: exchange.ProjectScopeResults, Projects: []string{project}, Principal: resultsPrincipal, CI: &run}
	if err != nil || !sameClaims(claims, want) {
		t.Fatalf("Workflow(a job written in %s, called from %s) = %+v (run %+v), %v; want %+v (run %+v)", defaultCopy, caller, claims, claims.CI, err, want, run)
	}
}

// TestARunIsReadByItsOwnRefWhereAPathOrABranchHoldsAnAt: git allows an "@" in a branch's name
// and in a workflow file's name, and GitHub writes workflow_ref as <repository>/<path>@<ref>, so
// the caller's path is the workflow_ref without its repository and without "@" and the token's
// own ref claim (oauthwire.WorkflowPath), and the job's workflow is compared whole with the
// entry's. A run whose job is written in a listed workflow, on a branch its pattern matches, is
// answered as its entry's run in each case: the session and the principal of the workflow's whole
// path, and the run naming that path at the ref the entry takes it at as the job's workflow. The
// plain row is the control.
func TestARunIsReadByItsOwnRefWhereAPathOrABranchHoldsAnAt(t *testing.T) {
	const atPath = ".github/workflows/ci@probe.yaml"
	set, err := exchange.NewSet(nil, nil, nil, []exchange.ResultWorkflowEntry{
		resultEntry(resultsPattern),
		{Repository: repository, Workflow: atPath, WorkflowRef: resultsWorkflowRef, RefPattern: resultsPattern, Project: project, Person: person},
	}, nil, signInDomain)
	if err != nil {
		t.Fatalf("NewSet: %v", err)
	}
	for _, row := range []struct{ name, path, gitRef string }{
		{"a plain path on a plain branch", resultsWorkflow, "refs/heads/legion/ACME-1"},
		{"a workflow file whose name holds an @", atPath, "refs/heads/legion/ACME-1"},
		{"a branch whose name holds an @", resultsWorkflow, "refs/heads/legion/a@b"},
		{"both at one time", atPath, "refs/heads/legion/a@b"},
	} {
		t.Run(row.name, func(t *testing.T) {
			claims, err := set.Workflow(resultRunTokenOf(row.path, row.gitRef), "", nil)
			run := oauthwire.CIRun{
				Repository: repository, WorkflowRef: repository + "/" + row.path + "@" + resultsWorkflowRef, JobWorkflowSHA: workflowSHA, Ref: row.gitRef,
				SHA: commitSHA, EventName: "push", RunID: "7", RunAttempt: "2", RunnerEnvironment: "github-hosted", CheckRunID: "9",
			}
			want := exchange.Claims{
				Session: "ci-results:" + repository + "/" + row.path, Person: person, Scope: exchange.ProjectScopeResults, Projects: []string{project},
				Principal: "workflow-results:" + repository + "/" + row.path, CI: &run,
			}
			if err != nil || !sameClaims(claims, want) {
				t.Fatalf("Workflow(a run of %s on %s) = %+v (run %+v), %v; want %+v (run %+v)", row.path, row.gitRef, claims, claims.CI, err, want, run)
			}
		})
	}
}

// TestAResultTokenWithoutACheckRunIsRefused: a result entry's token carries the run it was minted
// for, and the check run of its job is that job's identity, so a run token without one is
// refused, as is a token missing any other claim of the run or carrying one of another form: the
// commit and the commit of the job's workflow file are 40 lowercase hex digits and the run, the
// attempt and the check run are positive decimal numbers. Each refusal names the claim.
func TestAResultTokenWithoutACheckRunIsRefused(t *testing.T) {
	set := listed(t)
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
			claims, err := set.Workflow(token, "", nil)
			if !errors.Is(err, exchange.ErrClaimMissing) {
				t.Fatalf("Workflow(%s) = %+v, %v; want %v", c.name, claims, err, exchange.ErrClaimMissing)
			}
			if !strings.Contains(err.Error(), c.claim) {
				t.Errorf("Workflow(%s) refused with %q, which does not name %s", c.name, err, c.claim)
			}
		})
	}
}

// TestTwoPatternsMatchingOneRefAreRefusedNamingBoth: two result entries of one workflow whose
// patterns both match a run's ref would give that run two answers, so the run is refused and the
// refusal names both patterns. A ref only one of them matches is that entry's run.
func TestTwoPatternsMatchingOneRefAreRefusedNamingBoth(t *testing.T) {
	other := resultEntry("refs/heads/legion/*")
	other.Project = "OTHER"
	set, err := exchange.NewSet(nil, nil, nil, []exchange.ResultWorkflowEntry{resultEntry("refs/heads/*/*"), other}, nil, signInDomain)
	if err != nil {
		t.Fatalf("NewSet(two patterns of one workflow): %v", err)
	}
	claims, err := set.Workflow(resultRunToken("refs/heads/legion/X"), "", nil)
	if !errors.Is(err, exchange.ErrTwoEntries) {
		t.Fatalf("Workflow(a ref both patterns match) = %+v, %v; want %v", claims, err, exchange.ErrTwoEntries)
	}
	for _, pattern := range []string{"refs/heads/*/*", "refs/heads/legion/*"} {
		if !strings.Contains(err.Error(), pattern) {
			t.Errorf("the refusal %q does not name the pattern %s", err, pattern)
		}
	}
	if claims, err := set.Workflow(resultRunToken("refs/heads/topic/X"), "", nil); err != nil || !slices.Equal(claims.Projects, []string{project}) {
		t.Errorf("Workflow(a ref one pattern matches) = %+v, %v; want project %s", claims, err, project)
	}
}

// TestAnExactEntryAndAResultEntryForOneWorkflowAreRefusedAtLoad: a workflow is listed exactly,
// for a token that writes its project, or by result entries, for a token that writes only its
// results. Listed both ways, a run on a ref both name would have two answers, so the set is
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
			set, err := exchange.NewSet(nil, nil, []exchange.WorkflowEntry{c.exact}, []exchange.ResultWorkflowEntry{c.results}, nil, signInDomain)
			if err == nil {
				t.Fatalf("NewSet(%s) = %v, want a refusal", c.name, set)
			}
			for _, entry := range []string{"workflow entry 1", "result entry 1"} {
				if !strings.Contains(err.Error(), entry) {
					t.Errorf("NewSet(%s) refused with %q, which does not name %s", c.name, err, entry)
				}
			}
		})
	}
}

// TestARefPatternWithAWildcardInItsFirstTwoSegmentsIsRefused: a ref pattern is refs/, a kind of
// ref spelled out, and a pattern of what follows, so one pattern cannot reach tags and branches
// at once, nor match a ref that is no ref. Each refusal names the pattern, and NewSet refuses an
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
	set, err := exchange.NewSet(nil, nil, nil, []exchange.ResultWorkflowEntry{resultEntry("refs/*/x")}, nil, signInDomain)
	if err == nil || !strings.Contains(err.Error(), "result entry 1") || !strings.Contains(err.Error(), "refs/*/x") {
		t.Errorf("NewSet(a result entry of refs/*/x) = %v, %v; want a refusal naming the entry and the pattern", set, err)
	}
}

// TestNewSetRefusesAResultEntryItCannotServe: a result entry names its repository, its workflow,
// the ref it takes the workflow at, a ref pattern, its project and its person, every field
// required; a workflow listed twice under one pattern has two answers; one workflow taken at two
// refs is refused, since an entry takes it at the repository's default branch and there is one;
// and the session a result entry fixes is a usable name.
func TestNewSetRefusesAResultEntryItCannotServe(t *testing.T) {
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
		{name: "no workflow ref",
			entries: []exchange.ResultWorkflowEntry{with(func(e *exchange.ResultWorkflowEntry) { e.WorkflowRef = "" })}, names: "result entry 1"},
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
		{name: "one workflow at two refs",
			entries: []exchange.ResultWorkflowEntry{resultEntry(resultsPattern), with(func(e *exchange.ResultWorkflowEntry) {
				e.WorkflowRef, e.RefPattern = "refs/heads/develop", "refs/heads/*"
			})},
			// The session reservation would refuse entry 2 as well, so the row names this refusal's
			// own words.
			names: "takes the same workflow at " + resultsWorkflowRef},
	} {
		t.Run(c.name, func(t *testing.T) {
			set, err := exchange.NewSet(nil, nil, nil, c.entries, nil, signInDomain)
			if err == nil {
				t.Fatalf("NewSet(%s) = %v, want a refusal", c.name, set)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("NewSet(%s) refused with %q, which does not name %q", c.name, err, c.names)
			}
		})
	}
	exact := exchange.WorkflowEntry{Repository: repository, Workflow: workflow, Ref: ref, Project: project, Person: person, Session: resultsSession}
	if set, err := exchange.NewSet(nil, nil, []exchange.WorkflowEntry{exact}, []exchange.ResultWorkflowEntry{resultEntry(resultsPattern)}, nil, signInDomain); err == nil || !strings.Contains(err.Error(), "result entry 1") {
		t.Errorf("NewSet(a workflow entry fixing the session a result entry fixes) = %v, %v; want a refusal naming the result entry", set, err)
	}
}

// TestAWorkflowRefIsOneBranchSpelledOut: a result entry takes its workflow at one branch, the
// repository's default, so the ref it names is refs/heads/ and a branch's name, whole. The defect
// it catches: a pattern, or a ref of another kind, accepted as the ref an entry takes its workflow
// at, which would reach the copies on branches whoever may push can change, and a branch whose
// name holds "@refs/heads/", where a run's job_workflow_ref would not say where its workflow's
// path ends (oauthwire.JobWorkflowPath). Each refusal names the ref, and NewSet refuses an entry
// carrying one, naming the entry and the ref. The good refs are the control.
func TestAWorkflowRefIsOneBranchSpelledOut(t *testing.T) {
	for _, good := range []string{"refs/heads/main", "refs/heads/release/v1", "refs/heads/a@b"} {
		if err := exchange.CheckWorkflowRef(good); err != nil {
			t.Errorf("CheckWorkflowRef(%q) = %v, want it accepted", good, err)
		}
	}
	for _, bad := range []string{
		"", "main", "heads/main", "refs/tags/v1", "refs/heads/", "refs/heads//main", "refs/heads/main/",
		"refs/heads/*", "refs/heads/release/*", "refs/heads/ma?n", "refs/heads/[m]ain", `refs/heads/ma\in`,
		"refs/heads/ma in", "refs/heads/ma\tin", "refs/heads/a@refs/heads/b",
	} {
		err := exchange.CheckWorkflowRef(bad)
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
	set, err := exchange.NewSet(nil, nil, nil, []exchange.ResultWorkflowEntry{entry}, nil, signInDomain)
	if err == nil || !strings.Contains(err.Error(), "result entry 1") || !strings.Contains(err.Error(), `"refs/heads/*"`) {
		t.Errorf("NewSet(a result entry taking its workflow at refs/heads/*) = %v, %v; want a refusal naming the entry and the ref", set, err)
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
	set := listed(t)
	const branch = "refs/heads/legion/ACME-1"
	caller := repository + "/" + resultsCaller + "@" + branch
	for _, job := range []string{
		repository + "/" + resultsWorkflow + "@" + branch,
		repository + "/" + resultsWorkflow + "@refs/heads/legion/ACME-2",
		repository + "/" + resultsWorkflow + "@" + commitSHA,
	} {
		claims, err := set.Workflow(resultCallToken(caller, job, branch), "", nil)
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
	claims, err := set.Workflow(token, "", nil)
	if !errors.Is(err, exchange.ErrNoEntry) {
		t.Errorf("Workflow(a run of %s whose job is %s's entry's workflow) = %+v, %v; want %v", other, repository, claims, err, exchange.ErrNoEntry)
	} else if !strings.Contains(err.Error(), "a run of "+other) || !strings.Contains(err.Error(), "a result entry of "+repository) {
		t.Errorf("the refusal %q does not name both repositories", err)
	}
	if _, err := set.Workflow(resultRunToken(branch), "", nil); err != nil {
		t.Errorf("Workflow(the run the entry is for) = %v, want it answered", err)
	}
}

// TestAnExactWorkflowTokenCarriesNoCI: the token of a workflow listed exactly writes its named
// project, as it did before result entries existed, and carries no run.
func TestAnExactWorkflowTokenCarriesNoCI(t *testing.T) {
	claims, err := listed(t).Workflow(withRun(workflowToken(repository, runRef(workflow), runRef(workflow), ref), "7"), "release-bot", nil)
	if err != nil || claims.CI != nil || claims.Scope != exchange.ProjectScopeNamed {
		t.Fatalf("Workflow(an exact entry's run) = %+v, %v; want the named scope and no run", claims, err)
	}
}

func TestMachineActsForTheApproverAndWritesEveryProjectThePersonMay(t *testing.T) {
	set := listed(t)
	claims, err := set.Machine(credentialID, person, "ada-devbox", nil, exchange.ApproverUnrestricted, nil)
	if err != nil {
		t.Fatalf("Machine: %v", err)
	}
	want := exchange.Claims{Session: "ada-devbox", Person: person, Scope: exchange.ProjectScopePerson, Principal: personPrincipal}
	if !reflect.DeepEqual(claims, want) {
		t.Fatalf("Machine = %+v, want %+v: a machine credential that asked for no project names none and says which absence that is", claims, want)
	}
	// Another machine of the same person is the same principal: the name belongs to the person.
	other, err := set.Machine("77777777-8888-9999-aaaa-bbbbbbbbbbbb", person, "ada-devbox", nil, exchange.ApproverUnrestricted, nil)
	if err != nil || !reflect.DeepEqual(other, want) {
		t.Fatalf("Machine(another credential of %s) = %+v, %v; want %+v", person, other, err, want)
	}
}

// TestEveryDecisionCarriesItsProjects: the zero ProjectScope is what a Claims nobody built
// carries, so no constructor may answer it; a named scope carries its entry's one project and a
// person scope the list its trade asked for, so a later reader never has to guess which a list
// is. A read entry's decision says that it writes nothing, carries no project, and reads apart
// from the zero value in a refusal or a log line too. A result entry's decision carries its one
// project, as the named scope does, and its run, and writes only that project's results.
// from the zero value in a refusal or a log line too. A job entry's decision carries its entry's
// scope and whole list, the public scope included, which reads apart from every other in a
// refusal or a log line. A person's own credential (Machine of a member not restricted, and
// Person here) is never named: a restricted member's machine login is the one person's
// credential decided named (TestARestrictedMembersMachineLoginIsNamedToItsOneProject), and
// Dispatch holds such a token to its account as it holds the person scope's, telling it from an
// operator entry's by the credential its trade recorded.
func TestEveryDecisionCarriesItsProjects(t *testing.T) {
	set := listed(t)
	pod, err := set.Pod(podToken(workerAccount, podUID), firstIssuer, "implementer-g1", nil)
	if err != nil {
		t.Fatalf("Pod: %v", err)
	}
	run, err := set.Workflow(workflowToken(repository, runRef(workflow), runRef(workflow), ref), "release-bot", nil)
	if err != nil {
		t.Fatalf("Workflow: %v", err)
	}
	read, err := set.Pod(podToken(readerAccount, podUID), firstIssuer, "", nil)
	if err != nil {
		t.Fatalf("Pod of the read account: %v", err)
	}
	fleet, err := set.Google(googleToken(pinnedAccount, true, cloudProject, instanceName), "example-machine", nil)
	if err != nil {
		t.Fatalf("Google: %v", err)
	}
	service, err := set.Google(googleToken(poolAccount, true, "", ""), "example-pool-1", nil)
	if err != nil {
		t.Fatalf("Google: %v", err)
	}
	machine, err := set.Machine(credentialID, person, "ada-devbox", []string{"PRIV", "PUB"}, exchange.ApproverUnrestricted, nil)
	if err != nil {
		t.Fatalf("Machine: %v", err)
	}
	signIn, err := set.Person(personToken(person, true, signInDomain), googleToken(poolAccount, true, "", ""), "example-box", []string{"PRIV"})
	if err != nil {
		t.Fatalf("Person: %v", err)
	}
	results, err := set.Workflow(resultRunToken("refs/heads/legion/ACME-1"), "", nil)
	if err != nil {
		t.Fatalf("Workflow of the result entry: %v", err)
	}

	jobPod, err := set.Pod(podToken(jobAccount, podUID), firstIssuer, "example-job-1", nil)
	if err != nil {
		t.Fatalf("Pod of a named job account: %v", err)
	}
	publicPod, err := set.Pod(podToken(publicJobAccount, podUID), firstIssuer, "example-job-2", nil)
	if err != nil {
		t.Fatalf("Pod of a public job account: %v", err)
	}
	jobRun, err := set.Workflow(actionsToken(repository, jobWorkflow, ref), "example-run-1", nil)
	if err != nil {
		t.Fatalf("Workflow of a public job: %v", err)
	}
	jobMachine, err := set.Google(googleToken(fixedJobMachineAccount, true, cloudProject, instanceName), "", nil)
	if err != nil {
		t.Fatalf("Google of a named job: %v", err)
	}
	for _, c := range []struct {
		name     string
		claims   exchange.Claims
		scope    exchange.ProjectScope
		projects []string
	}{
		{name: "Pod", claims: pod, scope: exchange.ProjectScopeNamed, projects: []string{project}},
		{name: "Workflow", claims: run, scope: exchange.ProjectScopeNamed, projects: []string{project}},
		{name: "Google with a person", claims: fleet, scope: exchange.ProjectScopeNamed, projects: []string{project}},
		{name: "Google naming no person", claims: service, scope: exchange.ProjectScopePerson, projects: nil},
		{name: "Machine", claims: machine, scope: exchange.ProjectScopePerson, projects: []string{"PRIV", "PUB"}},
		{name: "Person", claims: signIn, scope: exchange.ProjectScopePerson, projects: []string{"PRIV"}},
		{name: "Pod of the read account", claims: read, scope: exchange.ProjectScopeNone, projects: nil},
		{name: "Workflow of the result entry", claims: results, scope: exchange.ProjectScopeResults, projects: []string{project}},
		{name: "Pod of a named job account", claims: jobPod, scope: exchange.ProjectScopeNamed, projects: []string{project}},
		{name: "Pod of a public job account", claims: publicPod, scope: exchange.ProjectScopePublic, projects: []string{privA, privB}},
		{name: "Workflow of a public job", claims: jobRun, scope: exchange.ProjectScopePublic, projects: []string{privA, privB}},
		{name: "Google of a named job", claims: jobMachine, scope: exchange.ProjectScopeNamed, projects: []string{project}},
	} {
		if c.claims.Scope != c.scope || !slices.Equal(c.claims.Projects, c.projects) {
			t.Errorf("%s = scope %v, projects %v; want scope %v, projects %v", c.name, c.claims.Scope, c.claims.Projects, c.scope, c.projects)
		}
		if (c.claims.CI != nil) != (c.scope == exchange.ProjectScopeResults) {
			t.Errorf("%s = %+v: a results scope carries its run and no other scope does", c.name, c.claims)
		}
	}
	if got := exchange.ProjectScopeUnset.String(); !strings.Contains(got, "no project scope") {
		t.Errorf("ProjectScopeUnset.String() = %q, want it to say the scope was never set", got)
	}
	if none, unset := exchange.ProjectScopeNone.String(), exchange.ProjectScopeUnset.String(); none == unset || strings.Contains(none, "no project scope") {
		t.Errorf("ProjectScopeNone.String() = %q beside ProjectScopeUnset's %q, want a decision that writes nothing to read apart from one never made", none, unset)
	}
	if results, named := exchange.ProjectScopeResults.String(), exchange.ProjectScopeNamed.String(); results == named || strings.Contains(results, "no project scope") {
		t.Errorf("ProjectScopeResults.String() = %q beside ProjectScopeNamed's %q, want a token that writes only results to read apart from one that writes its project", results, named)
	}

	public := exchange.ProjectScopePublic.String()
	if !strings.Contains(public, "public") {
		t.Errorf("ProjectScopePublic.String() = %q, want it to say the token reaches the public projects", public)
	}
	for _, other := range []exchange.ProjectScope{exchange.ProjectScopeUnset, exchange.ProjectScopeNamed, exchange.ProjectScopePerson, exchange.ProjectScopeNone} {
		if other.String() == public {
			t.Errorf("ProjectScopePublic.String() = %q, which %d reads as too", public, int(other))
		}
	}
}

func TestMachineRefusesWhatItCannotDecide(t *testing.T) {
	set := listed(t)
	for _, c := range []struct {
		name       string
		credential string
		approver   string
		session    string
		want       error
		names      string
	}{
		{name: "a credential with no id", credential: " ", approver: person, session: "ada-devbox", want: exchange.ErrClaimMissing, names: "id"},
		{name: "a credential with no approver", credential: credentialID, approver: " ", session: "ada-devbox", want: exchange.ErrClaimMissing, names: "approver"},
		{name: "a request naming no session", credential: credentialID, approver: person, session: "", want: exchange.ErrSessionRequired, names: person},
		{name: "a request naming a session with whitespace", credential: credentialID, approver: person, session: "ada devbox", want: exchange.ErrSessionInvalid, names: person},
		{name: "a request naming a session past the cap", credential: credentialID, approver: person, session: strings.Repeat("s", exchange.MaxSessionBytes+1), want: exchange.ErrSessionInvalid, names: person},
		{name: "a request naming the wildcard session *", credential: credentialID, approver: person, session: "*", want: exchange.ErrSessionInvalid, names: person},
		{name: "a request naming the wildcard session >", credential: credentialID, approver: person, session: ">", want: exchange.ErrSessionInvalid, names: person},
		{name: "a request naming a session holding a wildcard", credential: credentialID, approver: person, session: "ada-*", want: exchange.ErrSessionInvalid, names: person},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := set.Machine(c.credential, c.approver, c.session, nil, exchange.ApproverUnrestricted, nil)
			if !errors.Is(err, c.want) {
				t.Fatalf("Machine(%s) = %+v, %v; want %v", c.name, claims, err, c.want)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("Machine(%s) refused with %q, which does not name %q", c.name, err, c.names)
			}
		})
	}
}

func TestSessionAtTheCapIsUsable(t *testing.T) {
	set := listed(t)
	name := strings.Repeat("s", exchange.MaxSessionBytes)
	claims, err := set.Pod(podToken(workerAccount, podUID), firstIssuer, name, nil)
	if err != nil || claims.Session != name {
		t.Fatalf("Pod(a session of exactly %d bytes) = %+v, %v; want it answered", exchange.MaxSessionBytes, claims, err)
	}
}

// TestASessionNameHoldsNoWildcard: ValidSession takes every shape of session name a deployment
// trades under, now that it refuses a name holding a NATS wildcard ('*' or '>', whose rows are
// TestMachineRefusesWhatItCannotDecide's): an Envoy session id, the Legion daemon's fixed session,
// a run pod's fixed session holding a slash, the read entry's, and a person's sign-in
// (cipherclient.SessionFor), which holds the person's address and so a '.'.
func TestASessionNameHoldsNoWildcard(t *testing.T) {
	for _, name := range []string{"01930000-0000-7000-8000-000000000001", "ses_agent", fixedSession, "run-holds/example-run", readerSession, "signin-ada@example.com-abcdefghijkl"} {
		if !exchange.ValidSession(name) {
			t.Errorf("ValidSession(%q) = false, want true", name)
		}
	}
}

// googleToken is a Google identity token's claims as the exchange is handed them: the account it
// was minted for, whether Google holds the address verified, and the Compute Engine instance it
// was minted on — none when instance is empty, which is what a token minted through a workload
// identity pool and a pod's own metadata token carry.
func googleToken(account string, verified any, cloud, instance string) map[string]any {
	token := map[string]any{"email": account, "email_verified": verified}
	if instance != "" {
		token["google"] = map[string]any{"compute_engine": map[string]any{
			"project_id":    cloud,
			"zone":          "example-zone-a",
			"instance_name": instance,
			"instance_id":   "1234567890",
		}}
	}
	return token
}

// TestGoogleAnswersTheListedMachine pins what each kind of Google entry answers: a pinned entry
// that names a person answers that person and its one project, an entry that pins nothing answers
// its service and no person at all, and a token carrying no Compute Engine claims — a workload
// identity pool's, and the one a pod's metadata server answers — is taken by an entry that pins
// nothing. No Google entry ever answers an Instance: nothing registers a machine, so the claim on
// the session name is what keeps two machines of one account apart. Every one of them answers
// its Fleet, the service its account is listed for, whether or not the token names that service:
// it is what the launcher credential the exchange mints records.
func TestGoogleAnswersTheListedMachine(t *testing.T) {
	set := listed(t)
	for _, c := range []struct {
		name    string
		token   map[string]any
		session string
		want    exchange.Claims
	}{
		{name: "a pinned machine of the project and a name the pattern matches",
			token: googleToken(pinnedAccount, true, cloudProject, instanceName), session: "example-machine",
			want: exchange.Claims{Session: "example-machine", Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Principal: pinnedPrincipal, Fleet: pinnedService}},
		{name: "another machine of that account is the same principal",
			token: googleToken(pinnedAccount, true, cloudProject, "example-vm-8"), session: "example-other",
			want: exchange.Claims{Session: "example-other", Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Principal: pinnedPrincipal, Fleet: pinnedService}},
		{name: "email_verified as the string Google writes on some of its tokens",
			token: googleToken(pinnedAccount, "true", cloudProject, instanceName), session: "example-machine",
			want: exchange.Claims{Session: "example-machine", Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project}, Principal: pinnedPrincipal, Fleet: pinnedService}},
		{name: "an entry naming no person answers its service and no project",
			token: googleToken(poolAccount, true, "", ""), session: "example-pool-1",
			want: exchange.Claims{Session: "example-pool-1", Service: poolService, Scope: exchange.ProjectScopePerson, Principal: poolPrincipal, Fleet: poolService}},
		{name: "an entry pinning nothing takes a machine that does run on an instance",
			token: googleToken(poolAccount, true, "other-project", "anything"), session: "example-pool-2",
			want: exchange.Claims{Session: "example-pool-2", Service: poolService, Scope: exchange.ProjectScopePerson, Principal: poolPrincipal, Fleet: poolService}},
		{name: "the session the entry fixes, the request naming none",
			token: googleToken(fixedAccount, true, "", ""), session: "",
			want: exchange.Claims{Session: machineSession, Service: poolService, Scope: exchange.ProjectScopePerson, Principal: fixedPrincipal, Fleet: poolService}},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := set.Google(c.token, c.session, nil)
			if err != nil || !reflect.DeepEqual(claims, c.want) {
				t.Fatalf("Google(%s) = %+v, %v; want %+v", c.name, claims, err, c.want)
			}
		})
	}
}

func TestGoogleRefusesWhatItCannotDecide(t *testing.T) {
	set := listed(t)
	for _, c := range []struct {
		name    string
		token   map[string]any
		session string
		want    error
		names   string
	}{
		{name: "a token with no email", token: map[string]any{"email_verified": true}, session: "example-machine",
			want: exchange.ErrClaimMissing, names: "email"},
		{name: "an email that is not a string", token: map[string]any{"email": 7, "email_verified": true}, session: "example-machine",
			want: exchange.ErrClaimMissing, names: "email"},
		{name: "an account no entry lists", token: googleToken(strangerAccount, true, cloudProject, instanceName), session: "example-machine",
			want: exchange.ErrNoEntry, names: strangerAccount},
		{name: "an email Google has not verified", token: googleToken(pinnedAccount, false, cloudProject, instanceName), session: "example-machine",
			want: exchange.ErrEmailNotVerified, names: pinnedAccount},
		{name: "an email_verified of the string false", token: googleToken(pinnedAccount, "false", cloudProject, instanceName), session: "example-machine",
			want: exchange.ErrEmailNotVerified, names: pinnedAccount},
		{name: "a token with no Compute Engine claims against a pinned entry", token: googleToken(pinnedAccount, true, "", ""), session: "example-machine",
			want: exchange.ErrNoComputeEngine, names: pinnedAccount},
		{name: "a token with half a Compute Engine identity against a pinned entry",
			token:   map[string]any{"email": pinnedAccount, "email_verified": true, "google": map[string]any{"compute_engine": map[string]any{"project_id": cloudProject}}},
			session: "example-machine", want: exchange.ErrNoComputeEngine, names: pinnedAccount},
		{name: "a machine of another project", token: googleToken(pinnedAccount, true, "other-project", instanceName), session: "example-machine",
			want: exchange.ErrMachineNotAllowed, names: "other-project"},
		{name: "an instance name the pattern does not match", token: googleToken(pinnedAccount, true, cloudProject, "example-other-1"), session: "example-machine",
			want: exchange.ErrMachineNotAllowed, names: "example-other-1"},
		{name: "no session where the entry fixes none", token: googleToken(pinnedAccount, true, cloudProject, instanceName), session: "",
			want: exchange.ErrSessionRequired, names: pinnedAccount},
		{name: "a session the entry does not fix", token: googleToken(fixedAccount, true, "", ""), session: "example-other",
			want: exchange.ErrSessionMismatch, names: machineSession},
		{name: "a session carrying whitespace", token: googleToken(pinnedAccount, true, cloudProject, instanceName), session: "example machine",
			want: exchange.ErrSessionInvalid, names: pinnedAccount},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := set.Google(c.token, c.session, nil)
			if !errors.Is(err, c.want) {
				t.Fatalf("Google(%s) = %+v, %v; want %v", c.name, claims, err, c.want)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("Google(%s) refused with %q, which does not name %q", c.name, err, c.names)
			}
		})
	}
}

// TestGoogleSaysWhichRefusalItIs: the five refusals a machine can meet are five sentences, each
// naming what an operator would change. They are compared against one another here, so that
// collapsing two of them into one message fails.
func TestGoogleSaysWhichRefusalItIs(t *testing.T) {
	set := listed(t)
	said := map[string]string{}
	for name, token := range map[string]map[string]any{
		"an account no entry lists":   googleToken(strangerAccount, true, cloudProject, instanceName),
		"an unverified email":         googleToken(pinnedAccount, false, cloudProject, instanceName),
		"no Compute Engine claims":    googleToken(pinnedAccount, true, "", ""),
		"another Compute project":     googleToken(pinnedAccount, true, "other-project", instanceName),
		"an instance name not listed": googleToken(pinnedAccount, true, cloudProject, "example-other-1"),
	} {
		_, err := set.Google(token, "example-machine", nil)
		if err == nil {
			t.Fatalf("Google(%s) was answered, want a refusal", name)
		}
		said[name] = err.Error()
	}
	for name, text := range said {
		for other, otherText := range said {
			if name != other && text == otherText {
				t.Errorf("the refusals of %s and of %s read alike: %q", name, other, text)
			}
		}
	}
}

// personToken is a person's own Google identity token's claims as the exchange is handed them:
// the subject Google gives the account, the address it was minted for, whether Google holds that
// address verified, and the Workspace domain in `hd`.
func personToken(login string, verified any, domain string) map[string]any {
	token := map[string]any{"sub": "109" + login, "email": login, "email_verified": verified}
	if domain != "" {
		token["hd"] = domain
	}
	return token
}

// TestPersonAnswersTheSignedInPersonAndTheMachineActingForThem pins what a sign-in's trade
// decides: the person is the subject of the token and the machine only acts for them, so the
// claims name the person, the machine's listed account as the actor, and no project at all —
// a person's sign-in on their own box reaches whichever projects that person reaches, as their
// dev box's machine credential does. The principal is the person, so one person's boxes are one
// holder and their session names follow them from box to box. The machine's fleet decides
// nothing else: a fleet whose entry names a person and one whose entry names none answer alike,
// because what the token names is the person who signed in, never the fleet.
func TestPersonAnswersTheSignedInPersonAndTheMachineActingForThem(t *testing.T) {
	set := listed(t)
	for _, c := range []struct {
		name         string
		token, actor map[string]any
		session      string
		want         exchange.Claims
	}{
		{name: "a person of the domain on a pinned machine",
			token: personToken(person, true, signInDomain), actor: googleToken(pinnedAccount, true, cloudProject, instanceName), session: "example-box-1",
			want: exchange.Claims{Session: "example-box-1", Person: person, Scope: exchange.ProjectScopePerson, Principal: personPrincipal, Actor: pinnedAccount, Fleet: pinnedService}},
		{name: "the same person on a second box of a fleet that names nobody",
			token: personToken(person, true, signInDomain), actor: googleToken(poolAccount, true, "", ""), session: "example-box-2",
			want: exchange.Claims{Session: "example-box-2", Person: person, Scope: exchange.ProjectScopePerson, Principal: personPrincipal, Actor: poolAccount, Fleet: poolService}},
		{name: "an address Google spells with capitals is the lowercase login",
			token: personToken("Ada@example.com", true, signInDomain), actor: googleToken(poolAccount, true, "", ""), session: "example-box-3",
			want: exchange.Claims{Session: "example-box-3", Person: person, Scope: exchange.ProjectScopePerson, Principal: personPrincipal, Actor: poolAccount, Fleet: poolService}},
		{name: "email_verified as the string Google writes on some of its tokens",
			token: personToken(person, "true", signInDomain), actor: googleToken(poolAccount, "true", "", ""), session: "example-box-4",
			want: exchange.Claims{Session: "example-box-4", Person: person, Scope: exchange.ProjectScopePerson, Principal: personPrincipal, Actor: poolAccount, Fleet: poolService}},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := set.Person(c.token, c.actor, c.session, nil)
			if err != nil || !reflect.DeepEqual(claims, c.want) {
				t.Fatalf("Person(%s) = %+v, %v; want %+v", c.name, claims, err, c.want)
			}
		})
	}
}

// TestPersonRefusesWhatItCannotDecide walks every way a sign-in's trade is refused, each by the
// sentinel an operator acts on and naming what to fix. The machine is read first and the person
// second, so a box no entry lists is refused whoever is signed in on it.
func TestPersonRefusesWhatItCannotDecide(t *testing.T) {
	set := listed(t)
	for _, c := range []struct {
		name         string
		token, actor map[string]any
		session      string
		want         error
		names        string
	}{
		{name: "no actor token at all", token: personToken(person, true, signInDomain), actor: nil, session: "example-box",
			want: exchange.ErrNoActorToken, names: "machine-google-identity"},
		{name: "an actor token naming no account", token: personToken(person, true, signInDomain), actor: map[string]any{"email_verified": true}, session: "example-box",
			want: exchange.ErrClaimMissing, names: "email"},
		{name: "an actor token of an account no entry lists", token: personToken(person, true, signInDomain), actor: googleToken(strangerAccount, true, "", ""), session: "example-box",
			want: exchange.ErrNoEntry, names: strangerAccount},
		{name: "a machine whose own address Google has not verified", token: personToken(person, true, signInDomain), actor: googleToken(pinnedAccount, false, cloudProject, instanceName), session: "example-box",
			want: exchange.ErrEmailNotVerified, names: pinnedAccount},
		{name: "a machine running where its entry does not allow", token: personToken(person, true, signInDomain), actor: googleToken(pinnedAccount, true, "other-project", instanceName), session: "example-box",
			want: exchange.ErrMachineNotAllowed, names: "other-project"},
		{name: "a person's token naming no subject", token: map[string]any{"email": person, "email_verified": true, "hd": signInDomain}, actor: googleToken(poolAccount, true, "", ""), session: "example-box",
			want: exchange.ErrClaimMissing, names: "sub"},
		{name: "a person's token naming no address", token: map[string]any{"sub": "109", "email_verified": true, "hd": signInDomain}, actor: googleToken(poolAccount, true, "", ""), session: "example-box",
			want: exchange.ErrClaimMissing, names: "email"},
		{name: "a person of another Workspace domain", token: personToken(stranger, true, otherDomain), actor: googleToken(poolAccount, true, "", ""), session: "example-box",
			want: exchange.ErrNotInDomain, names: stranger},
		{name: "a person's token carrying no hd at all", token: personToken(person, true, ""), actor: googleToken(poolAccount, true, "", ""), session: "example-box",
			want: exchange.ErrNotInDomain, names: person},
		{name: "a person whose address Google has not verified", token: personToken(person, false, signInDomain), actor: googleToken(poolAccount, true, "", ""), session: "example-box",
			want: exchange.ErrEmailNotVerified, names: person},
		{name: "no session, which no entry fixes for a person", token: personToken(person, true, signInDomain), actor: googleToken(poolAccount, true, "", ""), session: "",
			want: exchange.ErrSessionRequired, names: person},
		{name: "a session carrying whitespace", token: personToken(person, true, signInDomain), actor: googleToken(poolAccount, true, "", ""), session: "example box",
			want: exchange.ErrSessionInvalid, names: person},
	} {
		t.Run(c.name, func(t *testing.T) {
			claims, err := set.Person(c.token, c.actor, c.session, nil)
			if !errors.Is(err, c.want) {
				t.Fatalf("Person(%s) = %+v, %v; want %v", c.name, claims, err, c.want)
			}
			if !strings.Contains(err.Error(), c.names) {
				t.Errorf("Person(%s) refused with %q, which does not name %q", c.name, err, c.names)
			}
		})
	}
}

// TestPersonSaysWhichRefusalItIs: the refusals the spec names each read differently, since what
// the person does about each one differs — sign in as an account of the domain, verify the
// address, present the machine's token, have the fleet listed, or run where the entry allows.
func TestPersonSaysWhichRefusalItIs(t *testing.T) {
	set := listed(t)
	said := map[string]string{}
	for name, c := range map[string]struct{ token, actor map[string]any }{
		"another domain":             {personToken(stranger, true, otherDomain), googleToken(poolAccount, true, "", "")},
		"an unverified person":       {personToken(person, false, signInDomain), googleToken(poolAccount, true, "", "")},
		"an unverified machine":      {personToken(person, true, signInDomain), googleToken(pinnedAccount, false, cloudProject, instanceName)},
		"a machine no entry lists":   {personToken(person, true, signInDomain), googleToken(strangerAccount, true, "", "")},
		"no machine acting for them": {personToken(person, true, signInDomain), nil},
		"a machine where it may not": {personToken(person, true, signInDomain), googleToken(pinnedAccount, true, "other-project", instanceName)},
	} {
		_, err := set.Person(c.token, c.actor, "example-box", nil)
		if err == nil {
			t.Fatalf("Person(%s) was answered, want a refusal", name)
		}
		said[name] = err.Error()
	}
	for name, text := range said {
		for other, otherText := range said {
			if name != other && text == otherText {
				t.Errorf("the refusals of %s and of %s read alike: %q", name, other, text)
			}
		}
	}
}

// TestAnEmptySignInDomainAdmitsNobody: a set built with no domain refuses every person, whatever
// their token says, rather than taking every account outside any Workspace. It is the rule
// oidc.WorkspaceLogin states, and the one a broker told about no domain has to follow.
func TestAnEmptySignInDomainAdmitsNobody(t *testing.T) {
	set, err := exchange.NewSet(nil, nil, nil, nil, []exchange.GoogleEntry{{Account: poolAccount, Service: poolService}}, "")
	if err != nil {
		t.Fatalf("NewSet: %v", err)
	}
	for _, token := range []map[string]any{
		personToken(person, true, signInDomain),
		personToken(person, true, ""),
	} {
		if _, err := set.Person(token, googleToken(poolAccount, true, "", ""), "example-box", nil); !errors.Is(err, exchange.ErrNotInDomain) {
			t.Errorf("Person(hd %v) = %v, want %v: an empty configured domain admits nobody", token["hd"], err, exchange.ErrNotInDomain)
		}
	}
}

// TestReadGoogleIdentityReadsGooglesClaimShapes: the one reading of a Google identity token's own
// claims, which this package decides on and the broker's VM token verifier reads the same token
// through. A claim of another shape reads as absent, and a token minted off a Compute Engine
// instance reads as carrying no instance rather than as a malformed one.
func TestReadGoogleIdentityReadsGooglesClaimShapes(t *testing.T) {
	whole := exchange.ReadGoogleIdentity(googleToken(pinnedAccount, true, cloudProject, instanceName))
	if whole.Account != pinnedAccount || !whole.EmailVerified || !whole.Compute.Whole() || whole.Compute.Empty() {
		t.Fatalf("ReadGoogleIdentity(a VM's token) = %+v, want the account, a verified email and the whole instance", whole)
	}
	if whole.Compute.Project != cloudProject || whole.Compute.Instance != instanceName ||
		whole.Compute.Zone != "example-zone-a" || whole.Compute.InstanceID != "1234567890" {
		t.Errorf("ReadGoogleIdentity read the instance as %+v", whole.Compute)
	}
	none := exchange.ReadGoogleIdentity(googleToken(poolAccount, "true", "", ""))
	if none.Account != poolAccount || !none.EmailVerified || !none.Compute.Empty() || none.Compute.Whole() {
		t.Fatalf("ReadGoogleIdentity(a pool's token) = %+v, want the account, a verified email and no instance", none)
	}
	odd := exchange.ReadGoogleIdentity(map[string]any{"email": 7, "email_verified": "yes", "google": "not an object"})
	if odd != (exchange.GoogleIdentity{}) {
		t.Errorf("ReadGoogleIdentity(claims of other shapes) = %+v, want every field empty", odd)
	}
}

// TestMachineSubjectNamesOneMachineAndTheKeyItHolds: the subject the broker keys a machine's
// launcher credential by. A machine is named by where it runs and by the key its proof
// presented, so a copy of its Google identity token presented with another key asks for a
// subject of its own and moves nothing of the machine's; two machines of one account are two
// credentials; and two instances of one account presenting one key are two subjects, which the
// live-key index refuses rather than letting them share a credential. Every one of them reads
// its account and its key back, and a Kubernetes ServiceAccount reads as no machine at all.
func TestMachineSubjectNamesOneMachineAndTheKeyItHolds(t *testing.T) {
	onInstance := exchange.ReadGoogleIdentity(googleToken(pinnedAccount, true, cloudProject, instanceName))
	onNone := exchange.ReadGoogleIdentity(googleToken(poolAccount, true, "", ""))

	instanceSubject := exchange.MachineSubject(onInstance, "thumbprint-one")
	if want := pinnedAccount + "@" + cloudProject + "/example-zone-a/1234567890#thumbprint-one"; instanceSubject != want {
		t.Fatalf("MachineSubject(a Compute Engine machine) = %q, want %q", instanceSubject, want)
	}
	if other := exchange.MachineSubject(onInstance, "thumbprint-two"); other == instanceSubject {
		t.Errorf("another key on the same instance asks for the subject %q the machine's own credential holds; a copied token must move no credential", instanceSubject)
	}
	first := exchange.MachineSubject(onNone, "thumbprint-one")
	if want := poolAccount + "#thumbprint-one"; first != want {
		t.Fatalf("MachineSubject(a machine minted on no instance) = %q, want %q", first, want)
	}
	if second := exchange.MachineSubject(onNone, "thumbprint-two"); second == first {
		t.Errorf("two machines of %s with keys of their own share the subject %q; each must hold a credential of its own", poolAccount, first)
	}
	for _, c := range []struct {
		subject string
		want    exchange.Subject
	}{
		{subject: instanceSubject, want: exchange.Subject{Kind: exchange.SubjectMachine, Account: pinnedAccount}},
		{subject: first, want: exchange.Subject{Kind: exchange.SubjectMachine, Account: poolAccount}},
		{subject: "system:serviceaccount:legion-system:legion-daemon"},
		{subject: pinnedAccount},
		{subject: "#thumbprint-one"},
		{subject: ""},
	} {
		if got := exchange.ReadSubject(c.subject); got != c.want {
			t.Errorf("ReadSubject(%q) = %+v, want %+v", c.subject, got, c.want)
		}
	}
}

// TestPersonSubjectNamesOneSignInAndReadsItsMachineBack: a sign-in's subject tells one person's
// sign-in on one box from every other — two people on one box, and one person on two boxes, are
// four different strings — and the machine's account reads back out of it, which is what holds
// the credential to a listed fleet on every call. No subject of any other kind reads as a
// sign-in's, and a sign-in's never reads as a machine's, whose credential acts for nobody.
func TestPersonSubjectNamesOneSignInAndReadsItsMachineBack(t *testing.T) {
	const (
		boxOne = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		boxTwo = "BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"
	)
	subjects := map[string]struct {
		subject, account string
	}{
		"one person on one box":                  {exchange.PersonSubject(person, pinnedAccount, boxOne), pinnedAccount},
		"the same person on another box":         {exchange.PersonSubject(person, pinnedAccount, boxTwo), pinnedAccount},
		"the same person on another fleet's box": {exchange.PersonSubject(person, poolAccount, boxOne), poolAccount},
		"another person on the first box":        {exchange.PersonSubject(stranger, pinnedAccount, boxOne), pinnedAccount},
	}
	seen := map[string]string{}
	for name, c := range subjects {
		if other, taken := seen[c.subject]; taken {
			t.Errorf("%s and %s spell one subject, %q: each sign-in holds a credential of its own", name, other, c.subject)
		}
		seen[c.subject] = name
		want := exchange.Subject{Kind: exchange.SubjectSignIn, Account: c.account}
		if got := exchange.ReadSubject(c.subject); got != want {
			t.Errorf("ReadSubject(%q) = %+v, want %+v: it is what holds the sign-in to a listed fleet", c.subject, got, want)
		}
	}
	onInstance := exchange.ReadGoogleIdentity(googleToken(pinnedAccount, true, cloudProject, instanceName))
	onNone := exchange.ReadGoogleIdentity(googleToken(poolAccount, true, "", ""))
	for _, subject := range []string{
		exchange.MachineSubject(onInstance, boxOne),
		exchange.MachineSubject(onNone, boxOne),
		workerAccount,
		"signin:" + person,
		"signin:|" + pinnedAccount + "#" + boxOne,
		"",
	} {
		if got := exchange.ReadSubject(subject); got.Kind == exchange.SubjectSignIn {
			t.Errorf("ReadSubject(%q) = %+v; want no sign-in: it is a subject of another kind", subject, got)
		}
	}
}
