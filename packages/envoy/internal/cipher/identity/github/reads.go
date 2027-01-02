package github

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// ReadEntry grants the runs of one GitHub workflow, on one branch and started by one event, a
// token that only reads (BROKER_EXCHANGE_READ_WORKFLOWS). The token names Service and no person
// and no project, holds the project scope none and so the OAuth scope read alone, and carries
// Session.
type ReadEntry struct {
	// Repository is <owner>/<name>, the run's signed repository claim.
	Repository string
	// RepositoryID is the canonical positive decimal string in the run's signed repository_id
	// claim: a repository deleted and made again under the same name has another.
	RepositoryID string
	// Workflow is the workflow file's literal path in the repository. The job must be written in
	// that file: the run's job_workflow_ref is its workflow_ref.
	Workflow string
	// Ref is the branch the run is on, spelled whole: the run's ref claim, and the ref its
	// workflow_ref names.
	Ref string
	// Event is the run's signed event_name, such as workflow_dispatch.
	Event string
	// Service is the reader the token names.
	Service string
	// Session is the session every token of the entry carries.
	Session string
}

// readWorkflowsForm is the form of each entry BROKER_EXCHANGE_READ_WORKFLOWS lists.
const readWorkflowsForm = "<repository>=<repository ID>=<workflow path>=<ref>=<event>=<service>=<session>"

const readSetting = "BROKER_EXCHANGE_READ_WORKFLOWS"

var eventPattern = regexp.MustCompile(`^[a-z_]+$`)

// LoadConfig and New check read entries with the same rules.
func checkReadEntry(entry ReadEntry) error {
	switch {
	case !validRepository(entry.Repository):
		return errors.New("a repository is <owner>/<name>")
	case !repositoryIDPattern.MatchString(entry.RepositoryID):
		return errors.New("the repository ID must be a canonical positive decimal string")
	case !deployWorkflowPathPattern.MatchString(entry.Workflow):
		return fmt.Errorf("the workflow path %q must name a literal .yml or .yaml file in .github/workflows/", entry.Workflow)
	}
	if err := CheckWorkflowRef(entry.Ref); err != nil {
		return err
	}
	switch {
	case !eventPattern.MatchString(entry.Event):
		return fmt.Errorf("the event %q is not the name of a GitHub event, such as workflow_dispatch", entry.Event)
	case entry.Event == "pull_request_target":
		return errors.New("the event pull_request_target is refused: GitHub runs it for a fork's pull request with the base branch's ref and workflow file, so the entry's ref cannot tell the fork's run from the repository's own")
	case !record.ValidService(entry.Service) || entry.Service == policy.OwnerShared:
		return fmt.Errorf("the service %q must be a service's name, lowercase letters, digits and hyphens, at most 64, and not %s, since the token names who reads", entry.Service, policy.OwnerShared)
	case !exchange.ValidSession(entry.Session):
		return errors.New(exchange.SessionRule)
	}
	return nil
}

func parseReadWorkflows(setting, value string) ([]ReadEntry, error) {
	var entries []ReadEntry
	seen := map[resultKey]bool{}
	for _, text := range strings.Fields(value) {
		fields := strings.SplitN(text, "=", 7)
		if len(fields) != 7 || slices.Contains(fields, "") {
			return nil, fmt.Errorf("%s must be %s entries, the session everything after the sixth =, got %q", setting, readWorkflowsForm, text)
		}
		entry := ReadEntry{Repository: fields[0], RepositoryID: fields[1], Workflow: fields[2], Ref: fields[3], Event: fields[4], Service: fields[5], Session: fields[6]}
		if err := checkReadEntry(entry); err != nil {
			return nil, fmt.Errorf("%s entry %q: %w", setting, text, err)
		}
		key := resultKey{entry.Repository, entry.Workflow}
		if seen[key] {
			return nil, fmt.Errorf("%s names the workflow %s/%s twice, got %q again; one workflow reads as one identity, so name it once", setting, entry.Repository, entry.Workflow, text)
		}
		seen[key] = true
		entries = append(entries, entry)
	}
	return entries, nil
}

// addReads runs after every other workflow mode has taken its paths: a read entry's workflow is
// listed by no other setting, at any ref, since one workflow mints one kind of token.
func (p *Provider) addReads(entries []ReadEntry) error {
	occupied := make(map[resultKey]string, len(p.workflows)+len(p.resultRefs)+len(p.deploys))
	for key, entry := range p.workflows {
		setting := "BROKER_EXCHANGE_WORKFLOWS"
		if entry.Job.Listed() {
			setting = "BROKER_EXCHANGE_JOB_WORKFLOWS"
		}
		occupied[resultKey{key.repository, key.workflow}] = setting
	}
	for key := range p.resultRefs {
		occupied[key] = "BROKER_EXCHANGE_RESULT_WORKFLOWS"
	}
	for key := range p.deploys {
		occupied[key] = "BROKER_EXCHANGE_DEPLOY_WORKFLOWS"
	}
	for i, entry := range entries {
		where := fmt.Sprintf("%s entry %d, %q", readSetting, i+1, entry.Repository+"/"+entry.Workflow+"@"+entry.Ref)
		if err := checkReadEntry(entry); err != nil {
			return fmt.Errorf("exchange: %s: %w", where, err)
		}
		key := resultKey{entry.Repository, entry.Workflow}
		if _, listed := p.reads[key]; listed {
			return fmt.Errorf("exchange: %s: the workflow is listed twice, and one workflow reads as one identity", where)
		}
		if setting, taken := occupied[key]; taken {
			return fmt.Errorf("exchange: %s: %s lists the same workflow, and one workflow mints one kind of token, one that writes or one that only reads", where, setting)
		}
		principal := Principal(entry.Repository, entry.Workflow, entry.Ref)
		p.reads[key] = entry
		p.listings = append(p.listings, exchange.Listing{
			Where: where, Principal: principal, Service: entry.Service, Session: exchange.FixedSessions(entry.Session),
		})
	}
	return nil
}

// readRun answers a run of a read entry's workflow: the run's repository ID and ref are the
// entry's, its job is written in the workflow it entered through, and its event is the entry's.
// The token reads and writes nothing: the entry's service and session, project scope none, no
// person, no project.
func readRun(token map[string]any, key workflowKey, entry ReadEntry, workflowRef, jobRef, session string, projects []string) (exchange.Claims, error) {
	if err := matchRepositoryID(token, entry.RepositoryID, "read entry of "+key.address()); err != nil {
		return exchange.Claims{}, err
	}
	if key.ref != entry.Ref {
		return exchange.Claims{}, fmt.Errorf("%w: no entry lists the workflow %s of %s on %s", exchange.ErrNoEntry, key.workflow, key.repository, key.ref)
	}
	if jobRef != workflowRef {
		return exchange.Claims{}, fmt.Errorf("%w: %s ran %s, whose job is written in %s; a read entry lists the workflow a job is written in", exchange.ErrNoEntry, key.repository, workflowRef, jobRef)
	}
	event, err := exchange.ClaimString(token, "event_name")
	if err != nil {
		return exchange.Claims{}, err
	}
	if event != entry.Event {
		return exchange.Claims{}, fmt.Errorf("%w: the read entry of %s takes runs of the event %s, and this run's event_name is %q", exchange.ErrNoEntry, key.address(), entry.Event, event)
	}
	name, err := exchange.ResolveSession(entry.Session, session, key.repository+"/"+key.workflow)
	if err != nil {
		return exchange.Claims{}, err
	}
	if _, err := exchange.EntryProjects(key.address(), "", projects); err != nil {
		return exchange.Claims{}, err
	}
	return exchange.Claims{Session: name, Service: entry.Service, Scope: exchange.ProjectScopeNone, Principal: key.principal()}, nil
}
