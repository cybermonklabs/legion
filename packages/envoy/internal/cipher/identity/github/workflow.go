package github

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// repositoryPattern is a GitHub repository as its token's `repository` claim names it,
// <owner>/<name>: the owner a letter or digit, then up to 38 letters, digits, hyphens and
// underscores, since a managed user's login ends in `_<shortcode>` (`mona-cat_octo`); the name up
// to 100 of letters, digits, hyphens, underscores and dots.
var repositoryPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,38}/[A-Za-z0-9._-]{1,100}$`)

// workflowKey is the triple a workflow run is looked up by: every field of an entry is required,
// so the key is the whole identity and no partial match exists.
type workflowKey struct{ repository, workflow, ref string }

func (k workflowKey) principal() string { return Principal(k.repository, k.workflow, k.ref) }

// address is the workflow as an operator reads one, <repository>/<path>@<ref>: its principal
// without the kind, and the service a job workflow's token names.
func (k workflowKey) address() string { return k.repository + "/" + k.workflow + "@" + k.ref }

// resultKey is the pair a result entry is listed under: the repository and the workflow's path.
// The ref is matched against each of the pair's patterns, so it is no part of the key.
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
// that form is refused, naming it and the ref. A run whose job comes from a reusable workflow
// other than the one the run started in is refused: `job_workflow_ref` names the workflow file
// the job is written in and `workflow_ref` the one the run entered through, and where they differ
// the code that is running is not the code the entry names. An entry that lists the workflow on
// that exact ref answers a token that writes its project; a workflow no such entry lists is
// looked for among the result entries (resultRun).
//
// GitHub's token of a job that is written directly in its workflow holds `job_workflow_ref` equal
// to `workflow_ref` (measured on real runs on 2026-11-16, and Sigstore's Fulcio requires the claim
// of every GitHub Actions token, https://github.com/sigstore/fulcio/blob/main/docs/oidc.md#github),
// so a token with no such claim is refused (exchange.ErrClaimMissing).
//
// The principal is that listed workflow, not the run: every run of it is one holder, so the next
// run of a release workflow keeps writing under the name the run before it held, however soon
// after it starts.
//
// A job entry's runs are answered with a token that names the workflow as its service,
// <repository>/<path>@<ref>, which is its principal without the kind, and no person, with the
// entry's scope and whole list whatever the request names (exchange.Claims.Grant).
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
	if jobRef != workflowRef {
		return exchange.Claims{}, fmt.Errorf("%w: %s ran %s, whose job is written in %s; an entry lists the workflow a job runs in", exchange.ErrNoEntry, repository, workflowRef, jobRef)
	}
	workflow, ok := oauthwire.WorkflowPath(workflowRef, repository, ref)
	if !ok {
		return exchange.Claims{}, fmt.Errorf("%w: the subject token's workflow_ref %s is not %s/<path>@%s: its repository, the path of its workflow file and its ref", exchange.ErrClaimMissing, workflowRef, repository, ref)
	}
	key := workflowKey{repository, workflow, ref}
	entry, listed := p.workflows[key]
	if !listed {
		return p.resultRun(token, resultKey{repository, workflow}, workflowRef, ref, session, projects)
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

// resultRun answers the claims for a run of a workflow the result entries list under key, on ref:
// the entry whose pattern matches ref gives the project and the person, the session is the
// workflow's own (exchange.ResultSession), which a request may name or leave out, the principal is
// the workflow whatever its ref, and the token carries the run (readCIRun). A ref no pattern
// matches is no entry's run, and one two patterns match is refused naming both, since the run
// would have two answers. The request may name the entry's project or nothing, as for every
// entry that fixes its project (exchange.EntryProjects).
func (p *Provider) resultRun(token map[string]any, key resultKey, workflowRef, ref, session string, projects []string) (exchange.Claims, error) {
	var matched []exchange.ResultWorkflowEntry
	for _, entry := range p.results[key] {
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
	run, err := readCIRun(token, key.repository, workflowRef, ref)
	if err != nil {
		return exchange.Claims{}, err
	}
	name, err := exchange.ResolveSession(exchange.ResultSession(key.repository, key.workflow), session, key.repository+"/"+key.workflow)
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

// readCIRun reads the run a result entry's token carries out of the run's GitHub token: the
// repository, workflow and ref workflow has already read, and the `sha`, `event_name`, `run_id`,
// `run_attempt`, `runner_environment` and `check_run_id` claims, every one of them required, the
// whole run held to the rule every reader of it holds it to (oauthwire.ParseCIRun), so the broker
// mints no run a resource server would refuse. The check run is the job's identity, which a
// resource server reads the job's name from, so a token without it is refused rather than minted
// a token naming no job.
func readCIRun(token map[string]any, repository, workflowRef, ref string) (oauthwire.CIRun, error) {
	run := oauthwire.CIRun{Repository: repository, WorkflowRef: workflowRef, Ref: ref}
	for _, claim := range []struct {
		name string
		into *string
	}{
		{"sha", &run.SHA}, {"event_name", &run.EventName}, {"run_id", &run.RunID},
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
