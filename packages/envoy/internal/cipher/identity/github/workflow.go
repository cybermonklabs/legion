package github

import (
	"fmt"
	"path"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func validRepository(repository string) bool {
	owner, name, ok := githubname.SplitEntry(repository)
	return ok && githubname.ValidLogin(owner) && githubname.ValidRepositoryName(name)
}

type workflowKey struct{ repository, workflow, ref string }

func (k workflowKey) principal() string { return Principal(k.repository, k.workflow, k.ref) }

func (k workflowKey) address() string { return k.repository + "/" + k.workflow + "@" + k.ref }

type resultKey struct{ repository, workflow string }

func (k resultKey) principal() string { return oauthwire.ResultPrincipal(k.repository, k.workflow) }

func Principal(repository, workflow, ref string) string {
	return "workflow:" + workflowKey{repository, workflow, ref}.address()
}

func (p *Provider) workflow(token map[string]any, session string, projects []string) (exchange.Claims, error) {
	read, err := ReadWorkflowClaims(token)
	if err != nil {
		return exchange.Claims{}, err
	}
	repository, workflowRef, jobRef, ref := read.Repository, read.WorkflowRef, read.JobWorkflowRef, read.Ref
	workflow, ok := oauthwire.WorkflowPath(workflowRef, repository, ref)
	if !ok {
		return exchange.Claims{}, fmt.Errorf("%w: the subject token's workflow_ref %s is not %s/<path>@%s: its repository, the path of its workflow file and its ref", exchange.ErrClaimMissing, workflowRef, repository, ref)
	}
	key := workflowKey{repository, workflow, ref}
	// A run whose job is written in a result entry's workflow is that entry's, even where a read
	// entry lists the workflow it entered through: that path may call the recorder on other refs.
	_, recorded := p.results[jobRef]
	if entry, listed := p.reads[resultKey{repository, workflow}]; listed && (jobRef == workflowRef || !recorded) {
		return readRun(token, key, entry, workflowRef, jobRef, session, projects)
	}
	if entry, reserved := p.deploys[resultKey{repository, workflow}]; reserved {
		if entry.Ref != ref {
			return exchange.Claims{}, fmt.Errorf("%w: no entry lists the workflow %s of %s on %s", exchange.ErrNoEntry, workflow, repository, ref)
		}
		return deployRun(token, key, entry, jobRef, session, projects)
	}
	entry, listed := p.workflows[key]
	if !listed {
		return p.resultRun(token, repository, workflow, workflowRef, jobRef, ref, session, projects)
	}
	if jobRef != workflowRef {
		return exchange.Claims{}, fmt.Errorf("%w: %s ran %s, whose job is written in %s; an entry lists the workflow a job runs in", exchange.ErrNoEntry, repository, workflowRef, jobRef)
	}
	name, err := exchange.ResolveSession(entry.Session, session, repository+"/"+workflow)
	if err != nil {
		return exchange.Claims{}, err
	}
	claims := exchange.Claims{Session: name, Principal: key.principal()}
	if err := claims.Grant(repository+"/"+workflow, key.address(), entry.Person, entry.Project, entry.Job, projects); err != nil {
		return exchange.Claims{}, err
	}
	return claims, nil
}

// matchRepositoryID compares the run's signed repository_id with the ID an entry lists: a
// repository deleted and made again under the same name has the same repository claim and another ID.
func matchRepositoryID(token map[string]any, want, entry string) error {
	id, err := exchange.ClaimString(token, "repository_id")
	if err != nil {
		return err
	}
	if id != want {
		if !repositoryIDPattern.MatchString(id) {
			return fmt.Errorf("%w: the subject token's repository_id claim is not a canonical positive decimal string", exchange.ErrClaimMissing)
		}
		return fmt.Errorf("%w: the subject token's repository_id does not match the %s", exchange.ErrNoEntry, entry)
	}
	return nil
}

// deployRun checks the remaining identity claims before resolving the caller's fixed grant.
func deployRun(token map[string]any, key workflowKey, entry DeployEntry, jobRef, session string, projects []string) (exchange.Claims, error) {
	if err := matchRepositoryID(token, entry.RepositoryID, "deploy entry"); err != nil {
		return exchange.Claims{}, err
	}
	if recorder, ok := oauthwire.WorkflowPath(jobRef, key.repository, key.ref); !ok || recorder != entry.Recorder {
		return exchange.Claims{}, fmt.Errorf("%w: the deploy entry of %s requires job_workflow_ref %s",
			exchange.ErrNoEntry, key.address(), key.repository+"/"+entry.Recorder+"@"+key.ref)
	}
	name, err := exchange.ResolveSession(entry.Session, session, key.repository+"/"+key.workflow)
	if err != nil {
		return exchange.Claims{}, err
	}
	caller := key.address()
	if _, err := exchange.EntryProjects(caller, "", projects); err != nil {
		return exchange.Claims{}, err
	}
	return exchange.Claims{Session: name, Service: caller, Scope: exchange.ProjectScopeDeploys, Principal: key.principal()}, nil
}
func (p *Provider) resultRun(token map[string]any, repository, workflow, workflowRef, jobRef, ref, session string, projects []string) (exchange.Claims, error) {
	entries, listed := p.results[jobRef]
	if !listed {
		return exchange.Claims{}, p.noResultEntry(repository, workflow, workflowRef, jobRef, ref)
	}
	key := resultKey{entries[0].Repository, entries[0].Workflow}
	if key.repository != repository {
		return exchange.Claims{}, fmt.Errorf("%w: a run of %s on %s ran a job written in %s, the workflow of a result entry of %s, and a result entry takes the runs of its own repository alone", exchange.ErrNoEntry, repository, ref, jobRef, key.repository)
	}
	var matched []ResultEntry
	for _, entry := range entries {
		if ok, _ := path.Match(entry.RefPattern, ref); ok {
			matched = append(matched, entry)
		}
	}
	switch len(matched) {
	case 0:
		return exchange.Claims{}, fmt.Errorf("%w: no entry lists the workflow %s of %s on %s", exchange.ErrNoEntry, key.workflow, key.repository, ref)
	case 1:
	default:
		patterns := make([]string, len(matched))
		for i, entry := range matched {
			patterns[i] = entry.RefPattern
		}
		return exchange.Claims{}, fmt.Errorf("%w: the result entries of the workflow %s of %s under the ref patterns %s all match %s; list the workflow under patterns no ref matches two of", exchange.ErrTwoEntries, key.workflow, key.repository, strings.Join(patterns, ", "), ref)
	}
	run, err := readCIRun(token, key.repository, jobRef, ref)
	if err != nil {
		return exchange.Claims{}, err
	}
	name, err := exchange.ResolveSession(ResultSession(key.repository, key.workflow), session, key.repository+"/"+key.workflow)
	if err != nil {
		return exchange.Claims{}, err
	}
	entry := matched[0]
	named, err := exchange.EntryProjects(key.repository+"/"+key.workflow, entry.Project, projects)
	if err != nil {
		return exchange.Claims{}, err
	}
	return exchange.Claims{
		Session: name, Person: entry.Person, Scope: exchange.ProjectScopeResults,
		Projects: named, Principal: key.principal(), CI: &run,
	}, nil
}

func (p *Provider) noResultEntry(repository, workflow, workflowRef, jobRef, ref string) error {
	at, longest := "", 0
	for key, taken := range p.resultRefs {
		prefix := key.repository + "/" + key.workflow + "@"
		if len(prefix) > longest && strings.HasPrefix(jobRef, prefix) {
			at, longest = taken, len(prefix)
		}
	}
	switch {
	case longest > 0:
		return fmt.Errorf("%w: a run of %s on %s ran a job written in %s, and the result entry of that workflow takes it at %s: a copy at any other ref, the branch's own among them, is not the entry's workflow, since a push to that ref can change it", exchange.ErrNoEntry, repository, ref, jobRef, at)
	case jobRef != workflowRef:
		return fmt.Errorf("%w: %s ran %s, whose job is written in %s; an entry lists the workflow a job runs in", exchange.ErrNoEntry, repository, workflowRef, jobRef)
	}
	return fmt.Errorf("%w: no entry lists the workflow %s of %s on %s", exchange.ErrNoEntry, workflow, repository, ref)
}

type WorkflowClaims struct {
	Repository, WorkflowRef, JobWorkflowRef, Ref string
}

func ReadWorkflowClaims(token map[string]any) (WorkflowClaims, error) {
	var read WorkflowClaims
	if err := readClaimStrings(token, []claimString{
		{"repository", &read.Repository}, {"workflow_ref", &read.WorkflowRef}, {"job_workflow_ref", &read.JobWorkflowRef}, {"ref", &read.Ref},
	}); err != nil {
		return WorkflowClaims{}, err
	}
	return read, nil
}

type ResultClaims struct {
	JobWorkflowSHA, SHA, EventName, RunID, RunAttempt, RunnerEnvironment, CheckRunID string
}

func ReadResultClaims(token map[string]any) (ResultClaims, error) {
	var read ResultClaims
	if err := readClaimStrings(token, []claimString{
		{"job_workflow_sha", &read.JobWorkflowSHA}, {"sha", &read.SHA}, {"event_name", &read.EventName}, {"run_id", &read.RunID},
		{"run_attempt", &read.RunAttempt}, {"runner_environment", &read.RunnerEnvironment},
		{"check_run_id", &read.CheckRunID},
	}); err != nil {
		return ResultClaims{}, err
	}
	return read, nil
}

type claimString struct {
	name string
	into *string
}

func readClaimStrings(token map[string]any, claims []claimString) error {
	for _, claim := range claims {
		value, err := exchange.ClaimString(token, claim.name)
		if err != nil {
			return err
		}
		*claim.into = value
	}
	return nil
}

// readCIRun reads the run's repository and ref, the matched job_workflow_ref, and its
// ResultClaims. ParseCIRun holds every field to the same form every resource server requires.
func readCIRun(token map[string]any, repository, jobRef, ref string) (oauthwire.CIRun, error) {
	read, err := ReadResultClaims(token)
	if err != nil {
		return oauthwire.CIRun{}, err
	}
	run := oauthwire.CIRun{
		Repository: repository, WorkflowRef: jobRef, Ref: ref, JobWorkflowSHA: read.JobWorkflowSHA, SHA: read.SHA,
		EventName: read.EventName, RunID: read.RunID, RunAttempt: read.RunAttempt, RunnerEnvironment: read.RunnerEnvironment,
		CheckRunID: read.CheckRunID,
	}
	if _, err := oauthwire.ParseCIRun(run); err != nil {
		return oauthwire.CIRun{}, fmt.Errorf("%w: the subject token's %w", exchange.ErrClaimMissing, err)
	}
	return run, nil
}
