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
	repository, err := exchange.ClaimString(token, "repository")
	if err != nil {
		return exchange.Claims{}, err
	}
	workflowRef, err := exchange.ClaimString(token, "workflow_ref")
	if err != nil {
		return exchange.Claims{}, err
	}
	jobRef, err := exchange.ClaimString(token, "job_workflow_ref")
	if err != nil {
		return exchange.Claims{}, err
	}
	ref, err := exchange.ClaimString(token, "ref")
	if err != nil {
		return exchange.Claims{}, err
	}
	workflow, ok := oauthwire.WorkflowPath(workflowRef, repository, ref)
	if !ok {
		return exchange.Claims{}, fmt.Errorf("%w: the subject token's workflow_ref %s is not %s/<path>@%s: its repository, the path of its workflow file and its ref", exchange.ErrClaimMissing, workflowRef, repository, ref)
	}
	key := workflowKey{repository, workflow, ref}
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

func readCIRun(token map[string]any, repository, jobRef, ref string) (oauthwire.CIRun, error) {
	run := oauthwire.CIRun{Repository: repository, WorkflowRef: jobRef, Ref: ref}
	for _, claim := range []struct {
		name string
		into *string
	}{
		{"job_workflow_sha", &run.JobWorkflowSHA}, {"sha", &run.SHA}, {"event_name", &run.EventName}, {"run_id", &run.RunID},
		{"run_attempt", &run.RunAttempt}, {"runner_environment", &run.RunnerEnvironment},
		{"check_run_id", &run.CheckRunID},
	} {
		value, err := exchange.ClaimString(token, claim.name)
		if err != nil {
			return oauthwire.CIRun{}, err
		}
		*claim.into = value
	}
	if _, err := oauthwire.ParseCIRun(run); err != nil {
		return oauthwire.CIRun{}, fmt.Errorf("%w: the subject token's %w", exchange.ErrClaimMissing, err)
	}
	return run, nil
}
