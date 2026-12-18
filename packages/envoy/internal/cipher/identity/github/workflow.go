package github

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// validRepository reports whether repository is a GitHub repository as its token's `repository`
// claim names it, <owner>/<name>, split at its first "/" (githubname.SplitEntry): the owner a
// login (githubname.ValidLogin), which a managed user's, ending in `_<shortcode>`
// (`mona-cat_octo`), is too, and the name a repository's own name
// (githubname.ValidRepositoryName), neither . nor .., which name no repository in a path.
func validRepository(repository string) bool {
	owner, name, ok := githubname.SplitEntry(repository)
	return ok && githubname.ValidLogin(owner) && githubname.ValidRepositoryName(name)
}

// deployEnvironmentPattern is a GitHub environment a deploy entry lists: letters, digits, '.',
// '_' and '-', with no space, comma or "=", which the setting's form separates its fields and its
// environments by.
var deployEnvironmentPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// workflowKey is the triple a workflow run is looked up by: every field of an entry is required,
// so the key is the whole identity and no partial match exists.
type workflowKey struct{ repository, workflow, ref string }

func (k workflowKey) principal() string { return Principal(k.repository, k.workflow, k.ref) }

// address is the workflow as an operator reads one, <repository>/<path>@<ref>: its principal
// without the kind, and the service a job workflow's token names.
func (k workflowKey) address() string { return k.repository + "/" + k.workflow + "@" + k.ref }

// resultKey is a workflow the result entries list, by its repository and its path: the session
// and the principal every run of it writes under (ResultSession, resultKey.principal), whatever the
// ref of the run and the pattern that takes it.
type resultKey struct{ repository, workflow string }

// principal is the result workflow's principal, workflow-results: and its repository and path:
// every ref of it is one holder, and a repository holds exactly one "/", so no two pairs spell it
// alike. Dispatch stores it as the recorder of a result, so the two spell one string with one
// definition (oauthwire.ResultPrincipal).
func (k resultKey) principal() string { return oauthwire.ResultPrincipal(k.repository, k.workflow) }

// Principal is a workflow's spelling of a principal, <repository>/<path>@<ref> led by its kind, as
// an operator reads one elsewhere. A path or ref carrying "@" could make two entries spell one
// string, and New refuses that pair rather than let one's runs hold the other's names. Every run
// of one workflow is one holder of a session name. Postgres holds this spelling in
// oauth_session_bindings.principal, so it never changes.
func Principal(repository, workflow, ref string) string {
	return "workflow:" + workflowKey{repository, workflow, ref}.address()
}

// workflow answers the claims for a continuous-integration workflow run's GitHub token, from the
// claims GitHub puts in it: `repository`, `workflow_ref`, `job_workflow_ref` and `ref`, and, for
// a run of a result entry's workflow, the run's own claims (readCIRun).
//
// The identity is the repository, the workflow file's path and the ref. The path is the
// workflow_ref without the repository and without "@" and the ref (oauthwire.WorkflowPath), since
// a workflow file's name and a branch's name can each hold an "@"; a workflow_ref that is not of
// that form is refused, naming it and the ref. An entry that lists the workflow on that exact ref
// answers a token that writes its project, and refuses a run whose job comes from a reusable
// workflow other than the one the run started in: `job_workflow_ref` names the workflow file the
// job is written in and `workflow_ref` the one the run entered through, and where they differ the
// code that is running is not the code the entry names.
//
// A run no such entry lists is looked for among the result entries by the workflow its job is
// written in, `job_workflow_ref`, and not by `workflow_ref` (resultRun). A result entry takes its
// workflow at the repository's default branch, so the workflow on the run's branch, which the
// run entered through and whoever pushes the branch may edit, is the entry's only as the caller
// of that copy, and a job written in the branch's own copy of the file is no entry's run.
//
// GitHub's token of a job that is written directly in its workflow holds `job_workflow_ref` equal
// to `workflow_ref` (measured on real runs on 2026-11-16, and Sigstore's Fulcio requires the claim
// of every GitHub Actions token, https://github.com/sigstore/fulcio/blob/main/docs/oidc.md#github),
// and the token of a job a reusable workflow holds names that workflow at the ref its caller's
// `uses:` names, so a token with no such claim is refused (exchange.ErrClaimMissing).
//
// The principal is that listed workflow, not the run: every run of it is one holder, so the next
// run of a release workflow keeps writing under the name the run before it held, however soon
// after it starts.
//
// A job entry's runs are answered with a token that names the workflow as its service,
// <repository>/<path>@<ref>, which is its principal without the kind, and no person, with the
// entry's scope and whole list whatever the request names (exchange.Claims.Grant). A deploy
// entry's workflow is looked up first, by the same identity, and its runs are answered by the
// GitHub environment their job names, its `environment` claim (deployRun).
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
	if entry, listed := p.deploys[key]; listed {
		return deployRun(token, key, entry, workflowRef, jobRef, session, projects)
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

// deployRun answers a run of a deploy entry's workflow, key, whose job is written in jobRef and
// which entered through workflowRef: a job written in another workflow file is refused, and so is
// one whose token's environment claim is absent, no string, or none of the entry's environments,
// compared exactly. The token names the workflow as its service, no person and no project, and
// writes under the entry's session; a request naming another session, or any project, is
// refused.
func deployRun(token map[string]any, key workflowKey, entry DeployEntry, workflowRef, jobRef, session string, projects []string) (exchange.Claims, error) {
	if jobRef != workflowRef {
		return exchange.Claims{}, fmt.Errorf("%w: %s ran %s, whose job is written in %s; an entry lists the workflow a job runs in", exchange.ErrNoEntry, key.repository, workflowRef, jobRef)
	}
	environment, _ := token["environment"].(string)
	if environment == "" {
		return exchange.Claims{}, fmt.Errorf("%w: a job of %s names no GitHub environment, and its deploy entry takes a job of the environments %s alone",
			exchange.ErrNoEntry, key.address(), strings.Join(entry.Environments, ", "))
	}
	if !slices.Contains(entry.Environments, environment) {
		return exchange.Claims{}, fmt.Errorf("%w: a job of %s in the GitHub environment %s is none of its deploy entry's, which takes a job of the environments %s alone",
			exchange.ErrNoEntry, key.address(), environment, strings.Join(entry.Environments, ", "))
	}
	name, err := exchange.ResolveSession(entry.Session, session, key.repository+"/"+key.workflow)
	if err != nil {
		return exchange.Claims{}, err
	}
	if _, err := exchange.EntryProjects(key.address(), "", projects); err != nil {
		return exchange.Claims{}, err
	}
	return exchange.Claims{Session: name, Service: key.address(), Scope: exchange.ProjectScopeDeploys, Principal: key.principal()}, nil
}

// resultRun answers a run on ref of repository whose job is written in jobRef, its
// job_workflow_ref, and which entered through workflowRef, whose path is workflow. The entries
// that take exactly jobRef must belong to the run's repository. Of them, the one whose pattern
// matches ref gives the person and project. The session and principal name the entry's workflow,
// and the run carries jobRef and its commit, never the branch's own copy of the file.
func (p *Provider) resultRun(token map[string]any, repository, workflow, workflowRef, jobRef, ref, session string, projects []string) (exchange.Claims, error) {
	entries, listed := p.results[jobRef]
	if !listed {
		return exchange.Claims{}, p.noResultEntry(repository, workflow, workflowRef, jobRef, ref)
	}
	// Every entry under one job names one repository and one path, which resultJob spells first.
	key := resultKey{entries[0].Repository, entries[0].Workflow}
	if key.repository != repository {
		return exchange.Claims{}, fmt.Errorf("%w: a run of %s on %s ran a job written in %s, the workflow of a result entry of %s, and a result entry takes the runs of its own repository alone", exchange.ErrNoEntry, repository, ref, jobRef, key.repository)
	}
	var matched []ResultEntry
	for _, entry := range entries {
		// New refused every pattern path.Match cannot read, so the error is never set.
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

// noResultEntry refuses an unlisted job, naming the trusted ref when its path belongs to a
// result entry. A path may hold an "@", so the longest matching workflow path wins.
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

// readCIRun reads the run's repository and ref, the matched job_workflow_ref, and its
// job_workflow_sha, sha, event_name, run_id, run_attempt, runner_environment and check_run_id
// claims. ParseCIRun holds every field to the same form every resource server requires.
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
