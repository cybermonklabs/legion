package github

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/rolefront"
)

const Kind identity.Kind = "github"

const SubjectTokenType = oauthwire.SubjectTokenTypeGitHub

const tolerance = time.Hour

type Config struct {
	// BROKER_EXCHANGE_GITHUB_ISSUER: the issuer of the token a continuous-integration workflow
	// run presents to the exchange, https://token.actions.githubusercontent.com for runs on
	// GitHub's own hosts. Set it with BROKER_EXCHANGE_GITHUB_AUDIENCE, or neither, in which case
	// the broker accepts no workflow token at all.
	Issuer string
	// BROKER_EXCHANGE_GITHUB_AUDIENCE: the audience a workflow run's token must carry, the one
	// the run asks GitHub to mint it for.
	Audience string
	Keys     *oidc.Keys
	// BROKER_EXCHANGE_WORKFLOWS: the GitHub workflows whose runs exchange their token,
	// whitespace-separated <repository>=<workflow path>=<ref>=<project>=<person>[=<session>] entries,
	// such as
	// example-org/example-repo=.github/workflows/release.yaml=refs/heads/main=EXAMPLE=ada@example.com.
	// Each field is compared exactly and nothing is wildcarded: a run of another workflow, or of this
	// one on another ref, is not this entry. The session is everything after the fifth "=", so it
	// alone may carry one, and a workflow listed twice is refused. Needs BROKER_EXCHANGE_GITHUB_ISSUER
	// and BROKER_EXCHANGE_GITHUB_AUDIENCE, whose tokens its runs present. Unset, no workflow
	// exchanges.
	Workflows []WorkflowEntry
	// BROKER_EXCHANGE_RESULT_WORKFLOWS: the GitHub workflows whose runs exchange their token for
	// a proxy placeholder through which they write only the results of their project's spec
	// checks, whitespace-separated
	// <repository>=<workflow path>=<workflow ref>=<ref pattern>=<project>=<person> entries, such as
	// example-org/example-repo=.github/workflows/ci-results.yaml=refs/heads/main=refs/heads/*=EXAMPLE=ada@example.com.
	// The workflow ref is the ref the entry takes the workflow file at, a branch's ref spelled out
	// whole with no wildcard and no "@refs/heads/" in the branch's name, since a reader of a run
	// takes the workflow's path out of its job_workflow_ref as what lies before the last one
	// (oauthwire.JobWorkflowPath), and must be the repository's default branch: a run is the
	// entry's only where its job is written in that copy, its job_workflow_ref exactly
	// <repository>/<workflow path>@<workflow ref>, so the copy on the run's own branch, which a
	// push to that branch changes, is never the entry's workflow. A workflow on the branch calls it
	// as a reusable workflow at the default branch. The repository and the path are compared
	// exactly, and the ref pattern is matched against the run's ref as path.Match reads one, a "*"
	// standing for one segment of the ref and never a "/", so refs/heads/* takes every branch with
	// no "/" in its name and refs/heads/*/* every branch with one. Its first two segments are
	// literal: refs/ and a kind of ref, such as refs/heads/. An entry of the old form, with no
	// workflow ref, is refused. Such a run asks for requested_token_type
	// urn:envoy:params:oauth:token-type:proxy-placeholder and is granted a placeholder and a
	// result grant, never an access token: the grant holds only the OAuth scope results and the
	// project scope results, acts for that person, writes under the session
	// ci-results:<repository>/<workflow path>, and carries the run its GitHub token names: the
	// workflow file its job ran, that copy (job_workflow_ref), and the commit of that file the job
	// ran (job_workflow_sha), its commit, its event, its run and attempt, its runner, and the check
	// run of its job, which every such grant must carry. The airlock proxy puts a results token the
	// broker mints from the grant, and a DPoP proof of the broker's own key, into each write the
	// proxy block of the profile DISPATCH_RESULTS_TOKEN allows, so no process of the job holds a
	// Dispatch credential.
	// Dispatch serves that token on the routes its results list names, and every other service
	// that reads the broker's tokens, the Envoy listener among them, refuses it. One workflow may
	// be listed under several patterns, and a run whose ref two of them match is refused; a
	// workflow listed twice under one pattern, one taken at two refs, and one
	// BROKER_EXCHANGE_WORKFLOWS lists too, are refused. Needs BROKER_EXCHANGE_GITHUB_ISSUER and
	// BROKER_EXCHANGE_GITHUB_AUDIENCE, whose tokens its runs present, and BROKER_PROFILES_FILE,
	// whose profile DISPATCH_RESULTS_TOKEN the start needs (ResultsEntryRules) and holds as it
	// holds every dpop block (ProxyMintedRules): one exact host, a BROKER_PROXY_PRIVATE_UPSTREAM
	// entry's. That its proxy block is of kind dpop is the profiles parser's rule
	// (policy.ParseProfiles). Unset, no run is granted a placeholder.
	Results      []ResultEntry
	Deploys      []DeployEntry
	ProfilesFile string
	// RoleFront is the broker's role front (identity.Shared.RoleFront): while it enforces, a run's
	// token that names no subject is refused (identity.RefuseNoSubject), though the trade reads
	// the run from its other claims. It is no setting.
	RoleFront rolefront.Front
}

type Provider struct {
	config     Config
	workflows  map[workflowKey]WorkflowEntry
	deploys    map[resultKey]DeployEntry
	results    map[string][]ResultEntry
	resultRefs map[resultKey]string
	listings   []exchange.Listing
}

var _ identity.Provider = (*Provider)(nil)

func New(c Config) (*Provider, error) {
	p := &Provider{
		config:     c,
		workflows:  make(map[workflowKey]WorkflowEntry, len(c.Workflows)),
		deploys:    make(map[resultKey]DeployEntry, len(c.Deploys)),
		results:    make(map[string][]ResultEntry, len(c.Results)),
		resultRefs: make(map[resultKey]string, len(c.Results)),
	}
	spelledBy := map[string]string{}
	exactly := map[resultKey]string{}
	for i, entry := range c.Workflows {
		where := fmt.Sprintf("workflow entry %d, %q", i+1, entry.Repository+"/"+entry.Workflow+"@"+entry.Ref)
		if !validRepository(entry.Repository) {
			return nil, fmt.Errorf("exchange: %s: a repository is <owner>/<name>", where)
		}
		if strings.TrimSpace(entry.Workflow) == "" {
			return nil, fmt.Errorf("exchange: %s: the workflow's path is required, since an entry with no path matches no run", where)
		}
		if strings.TrimSpace(entry.Ref) == "" {
			return nil, fmt.Errorf("exchange: %s: the ref is required, since an entry with no ref matches no run", where)
		}
		if err := exchange.CheckGrant(where, entry.Person, entry.Project, entry.Job, exchange.FixedSessions(entry.Session), false); err != nil {
			return nil, err
		}
		key := workflowKey{entry.Repository, entry.Workflow, entry.Ref}
		if _, listed := p.workflows[key]; listed {
			return nil, fmt.Errorf("exchange: %s: the workflow is listed twice, and one workflow writes as one identity", where)
		}
		principal := key.principal()
		if other, spelled := spelledBy[principal]; spelled {
			return nil, fmt.Errorf("exchange: %s: %s spells the same identity, so the two could not be told apart as holders of a session name", where, other)
		}
		spelledBy[principal] = where
		p.workflows[key] = entry
		p.listings = append(p.listings, exchange.Listing{
			Where: where, Principal: principal, Person: entry.Person, Project: entry.Project,
			Session: exchange.FixedSessions(entry.Session), Job: entry.Job,
		})
		if pair := (resultKey{entry.Repository, entry.Workflow}); exactly[pair] == "" {
			exactly[pair] = where
		}
	}
	takenBy := map[resultKey]string{}
	for i, entry := range c.Results {
		where := fmt.Sprintf("result entry %d, %q on %q", i+1, resultJob(entry), entry.RefPattern)
		if !validRepository(entry.Repository) {
			return nil, fmt.Errorf("exchange: %s: a repository is <owner>/<name>", where)
		}
		if strings.TrimSpace(entry.Workflow) == "" {
			return nil, fmt.Errorf("exchange: %s: the workflow's path is required, since an entry with no path matches no run", where)
		}
		if err := CheckWorkflowRef(entry.WorkflowRef); err != nil {
			return nil, fmt.Errorf("exchange: %s: %w", where, err)
		}
		if err := CheckRefPattern(entry.RefPattern); err != nil {
			return nil, fmt.Errorf("exchange: %s: %w", where, err)
		}
		if err := exchange.CheckGrant(where, entry.Person, entry.Project, exchange.JobProjects{}, "", false); err != nil {
			return nil, err
		}
		key := resultKey{entry.Repository, entry.Workflow}
		if other, listed := exactly[key]; listed {
			return nil, fmt.Errorf("exchange: %s: %s lists the same workflow, and one workflow mints one kind of token, one that writes its project or one that writes only its results", where, other)
		}
		if at, taken := p.resultRefs[key]; taken && at != entry.WorkflowRef {
			return nil, fmt.Errorf("exchange: %s: %s takes the same workflow at %s, and an entry takes its workflow at the repository's default branch, of which a repository has one", where, takenBy[key], at)
		}
		job := resultJob(entry)
		listed := p.results[job]
		for _, earlier := range listed {
			if earlier.RefPattern == entry.RefPattern {
				return nil, fmt.Errorf("exchange: %s: the workflow is listed twice under one ref pattern, and one workflow run writes as one identity", where)
			}
		}
		if len(listed) == 0 {
			session := ResultSession(entry.Repository, entry.Workflow)
			if !exchange.ValidSession(session) {
				return nil, fmt.Errorf("exchange: %s: the entry writes under the session %s of its workflow, and %s", where, session, exchange.SessionRule)
			}
			p.listings = append(p.listings, exchange.Listing{
				Where: where, Principal: key.principal(), Person: entry.Person,
				Project: entry.Project, Session: exchange.FixedSessions(session),
			})
			p.resultRefs[key], takenBy[key] = entry.WorkflowRef, where
		}
		p.results[job] = append(listed, entry)
	}
	if err := p.addDeploys(c.Deploys, spelledBy, exactly, takenBy); err != nil {
		return nil, err
	}
	return p, nil
}

var (
	repositoryIDPattern       = regexp.MustCompile(`^[1-9][0-9]*$`)
	deployWorkflowPathPattern = regexp.MustCompile(`^\.github/workflows/[A-Za-z0-9._-]+\.ya?ml$`)
	deployEnvironmentPattern  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,255}$`)
	deployEventPattern        = regexp.MustCompile(`^[a-z][a-z_]{0,63}$`)
)

// LoadConfig and New validate deploy entries with the same rules.
func checkDeployEntry(entry DeployEntry) error {
	if !validRepository(entry.Repository) {
		return errors.New("a repository is <owner>/<name>")
	}
	if !repositoryIDPattern.MatchString(entry.RepositoryID) {
		return errors.New("the repository ID must be a canonical positive decimal string")
	}
	if !deployWorkflowPathPattern.MatchString(entry.Workflow) {
		return fmt.Errorf("the caller path %q must name a literal .yml or .yaml file in .github/workflows/", entry.Workflow)
	}
	if err := CheckWorkflowRef(entry.Ref); err != nil {
		return err
	}
	topLevel := entry.Recorder == TopLevelRecorder
	if !topLevel && !deployWorkflowPathPattern.MatchString(entry.Recorder) {
		return fmt.Errorf("the recorder path %q must name a literal .yml or .yaml file in .github/workflows/, or be %s for a job written in the caller itself", entry.Recorder, TopLevelRecorder)
	}
	if topLevel && len(entry.Environments) == 0 {
		return fmt.Errorf("the recorder %[1]s, a job written in the caller itself, must list the environments reserved for it, as %[1]s:<environment>[,<environment>]...: a workflow runs many jobs, and only the environment tells its deploying job from the others, so each listed environment must be reserved for that job", TopLevelRecorder)
	}
	for i, environment := range entry.Environments {
		if !deployEnvironmentPattern.MatchString(environment) {
			return fmt.Errorf("the environment %q must be 1 to 255 letters, digits, '.', '_' or '-'", environment)
		}
		if slices.Contains(entry.Environments[:i], environment) {
			return fmt.Errorf("the environment %q is listed twice", environment)
		}
	}
	for i, event := range entry.Events {
		if !deployEventPattern.MatchString(event) {
			return fmt.Errorf("the event %q must be a GitHub event name: a lowercase letter, then up to 63 lowercase letters and '_'", event)
		}
		if slices.Contains(entry.Events[:i], event) {
			return fmt.Errorf("the event %q is listed twice", event)
		}
	}
	if entry.Session == "" {
		return errors.New("the session is required, so that each deploy record names one writer")
	}
	if !exchange.ValidSession(entry.Session) {
		return errors.New(exchange.SessionRule)
	}
	return nil
}

// reserveDeployPaths reserves a caller exclusively, and a recorder for recorder use only.
// Neither reservation depends on the entry's ref or repository ID. A TopLevelRecorder entry's
// job is written in its caller, so it reserves the caller alone.
func reserveDeployPaths(entry DeployEntry, where string, callers, recorders map[resultKey]string) error {
	caller := resultKey{entry.Repository, entry.Workflow}
	if other := callers[caller]; other != "" {
		return fmt.Errorf("%s and %s both name the workflow %s/%s", where, other, caller.repository, caller.workflow)
	}
	if other := recorders[caller]; other != "" {
		return fmt.Errorf("%s and %s both name the workflow %s/%s, as caller and recorder", where, other, caller.repository, caller.workflow)
	}
	if entry.Recorder == TopLevelRecorder {
		callers[caller] = where
		return nil
	}
	recorder := resultKey{entry.Repository, entry.Recorder}
	if recorder == caller {
		return fmt.Errorf("%s names %s/%s as both caller and recorder", where, caller.repository, caller.workflow)
	}
	if other := callers[recorder]; other != "" {
		return fmt.Errorf("%s and %s both name the workflow %s/%s", where, other, recorder.repository, recorder.workflow)
	}
	callers[caller] = where
	if recorders[recorder] == "" {
		recorders[recorder] = where
	}
	return nil
}

// The other workflow modes already occupy their paths before deploy entries are added.
func (p *Provider) addDeploys(entries []DeployEntry, spelledBy map[string]string, exactly, takenBy map[resultKey]string) error {
	if len(entries) == 0 {
		return nil
	}
	for key, where := range takenBy {
		exactly[key] = where
	}
	recorders := make(map[resultKey]string, len(entries))
	for i, entry := range entries {
		where := fmt.Sprintf("deploy entry %d, %q", i+1, entry.Repository+"/"+entry.Workflow+"@"+entry.Ref)
		if err := checkDeployEntry(entry); err != nil {
			return fmt.Errorf("exchange: %s: %w", where, err)
		}
		if err := reserveDeployPaths(entry, where, exactly, recorders); err != nil {
			return fmt.Errorf("exchange: %w", err)
		}
		principal := Principal(entry.Repository, entry.Workflow, entry.Ref)
		if other, spelled := spelledBy[principal]; spelled {
			return fmt.Errorf("exchange: %s: %s spells the same identity, so the two could not be told apart as holders of a session name", where, other)
		}
		spelledBy[principal] = where
		p.deploys[resultKey{entry.Repository, entry.Workflow}] = entry
		if entry.Recorder != TopLevelRecorder {
			p.deploys[resultKey{entry.Repository, entry.Recorder}] = DeployEntry{}
		}
		p.listings = append(p.listings, exchange.Listing{Where: where, Principal: principal, Session: exchange.FixedSessions(entry.Session)})
	}
	return nil
}
func (p *Provider) Kind() identity.Kind { return Kind }

func (p *Provider) TokenTypes() []identity.TokenType {
	tt := identity.TokenType{Name: SubjectTokenType, SingleUse: true, Tolerance: tolerance, Launcher: identity.LauncherNone}
	if p.config.Issuer != "" {
		tt.Issuer, tt.Audience = p.config.Issuer, p.config.Audience
		if p.config.Keys != nil {
			tt.Keys = p.config.Keys
		}
	}
	return []identity.TokenType{tt}
}

func (p *Provider) Listings() []exchange.Listing {
	return append([]exchange.Listing(nil), p.listings...)
}

func (p *Provider) Decide(trade identity.Trade) (exchange.Claims, error) {
	if trade.TokenType != SubjectTokenType {
		return exchange.Claims{}, fmt.Errorf("github: the %s token type is not one this provider decides", trade.TokenType)
	}
	subject, _ := trade.Subject["sub"].(string)
	if err := identity.RefuseNoSubject(p.config.RoleFront, subject); err != nil {
		return exchange.Claims{}, err
	}
	return p.workflow(trade.Subject, trade.Session, trade.Projects)
}

func (p *Provider) Principal(address string) string { return "workflow:" + address }
