// Package github is the broker's GitHub identity provider: a continuous-integration workflow
// run's token, traded at the RFC 8693 exchange for the claims the workflow's entry gives it.
package github

import (
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oidc"
)

// Kind is this provider's kind.
const Kind identity.Kind = "github"

// SubjectTokenType is the token type a workflow run's token is traded under.
const SubjectTokenType = oauthwire.SubjectTokenTypeGitHub

// tolerance admits a workflow run's token, which lives minutes, while bounding how stale an iat
// the exchange accepts.
const tolerance = time.Hour

// Config is the issuer this provider trusts and the workflows the exchange lists, as LoadConfig
// reads them from the broker's environment.
type Config struct {
	// BROKER_EXCHANGE_GITHUB_ISSUER: the issuer of the token a continuous-integration workflow
	// run presents to the exchange, https://token.actions.githubusercontent.com for runs on
	// GitHub's own hosts. Set it with BROKER_EXCHANGE_GITHUB_AUDIENCE, or neither, in which case
	// the broker accepts no workflow token at all.
	Issuer string
	// BROKER_EXCHANGE_GITHUB_AUDIENCE: the audience a workflow run's token must carry, the one
	// the run asks GitHub to mint it for.
	Audience string
	// Keys is the issuer's published key set, which the identity registry reads at boot
	// (identity/boot's Open).
	Keys *oidc.Keys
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
	Results []ResultEntry
	// ProfilesFile is BROKER_PROFILES_FILE, which the broker's own settings name and Check
	// reads (WithShared).
	ProfilesFile string
}

// Provider is the GitHub identity provider of one configuration.
type Provider struct {
	config    Config
	workflows map[workflowKey]WorkflowEntry
	// results is the result entries by the job they take (resultJob), a run's job_workflow_ref,
	// and resultRefs the ref each workflow they list is taken at, which the refusal of a job
	// written in a copy at any other ref names (noResultEntry).
	results    map[string][]ResultEntry
	resultRefs map[resultKey]string
	listings   []exchange.Listing
}

var _ identity.Provider = (*Provider)(nil)

// New validates every entry and builds the provider. It refuses, naming the entry, a repository
// that is not <owner>/<name>, an entry missing what it must name, a workflow listed twice, and two
// workflows whose principals spell alike, since the two could not be told apart as holders of a
// session name. A session name two entries fix is refused where the registry composes every
// provider's listings (exchange.NewSet), with the same words.
//
// A result entry (Config.Results) is refused on top of that for a workflow ref CheckWorkflowRef
// refuses, a ref pattern CheckRefPattern refuses, one workflow listed under one pattern twice,
// one workflow taken at two refs, since a repository has one default branch, and a workflow
// Config.Workflows lists too, naming both entries, since its run would have two answers, one token
// that writes its project and one that writes only its results. Two patterns of one workflow that
// overlap are not refused here, since which refs they share is no finite list; a run whose ref
// both match is refused instead (resultRun). A workflow's session (ResultSession) is listed once,
// however many patterns it is listed under, and its one listing names the person of each of them.
func New(c Config) (*Provider, error) {
	p := &Provider{
		config:     c,
		workflows:  make(map[workflowKey]WorkflowEntry, len(c.Workflows)),
		results:    make(map[string][]ResultEntry, len(c.Results)),
		resultRefs: make(map[resultKey]string, len(c.Results)),
	}
	spelledBy := map[string]string{}
	exactly := map[resultKey]string{}
	for i, entry := range c.Workflows {
		where := fmt.Sprintf("workflow entry %d, %q", i+1, entry.Repository+"/"+entry.Workflow+"@"+entry.Ref)
		if !repositoryPattern.MatchString(entry.Repository) {
			return nil, fmt.Errorf("exchange: %s: a repository is <owner>/<name>", where)
		}
		if strings.TrimSpace(entry.Workflow) == "" {
			return nil, fmt.Errorf("exchange: %s: the workflow's path is required, since an entry with no path matches no run", where)
		}
		if strings.TrimSpace(entry.Ref) == "" {
			return nil, fmt.Errorf("exchange: %s: the ref is required, since an entry with no ref matches no run", where)
		}
		if err := exchange.CheckGrant(where, entry.Person, entry.Project, entry.Job, entry.Session, false); err != nil {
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
			Session: entry.Session, Job: entry.Job,
		})
		if pair := (resultKey{entry.Repository, entry.Workflow}); exactly[pair] == "" {
			exactly[pair] = where
		}
	}
	takenBy := map[resultKey]string{}
	listingOf := map[resultKey]int{}
	for i, entry := range c.Results {
		where := fmt.Sprintf("result entry %d, %q on %q", i+1, resultJob(entry), entry.RefPattern)
		if !repositoryPattern.MatchString(entry.Repository) {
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
			listingOf[key] = len(p.listings)
			p.listings = append(p.listings, exchange.Listing{
				Where: where, Principal: key.principal(), Person: entry.Person,
				Project: entry.Project, Session: session,
			})
			p.resultRefs[key], takenBy[key] = entry.WorkflowRef, where
		} else {
			listing := &p.listings[listingOf[key]]
			listing.OtherPersons = append(listing.OtherPersons, entry.Person)
		}
		p.results[job] = append(listed, entry)
	}
	return p, nil
}

// Kind is Kind.
func (p *Provider) Kind() identity.Kind { return Kind }

// TokenTypes is the one subject token type, configured where Issuer is set. A workflow run mints a
// fresh token per request, so one presentation is all a token needs and a leaked one cannot be
// replayed: the type is single use.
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

// Listings are the workflow entries, each under its workflow's principal.
func (p *Provider) Listings() []exchange.Listing {
	return append([]exchange.Listing(nil), p.listings...)
}

// Decide answers a workflow run's trade (workflow).
func (p *Provider) Decide(trade identity.Trade) (exchange.Claims, error) {
	if trade.TokenType != SubjectTokenType {
		return exchange.Claims{}, fmt.Errorf("github: the %s token type is not one this provider decides", trade.TokenType)
	}
	return p.workflow(trade.Subject, trade.Session, trade.Projects)
}

// This provider mints no launcher credential, so it is no identity.LauncherProvider: its trades
// write no launcher subject, and the registry reads none from it.

// Principal is the principal of a workflow named by its address, <repository>/<path>@<ref>.
func (p *Provider) Principal(address string) string { return "workflow:" + address }

// This provider verifies no caller of the broker's own, so it has no CallerVerifier: no setting
// names a GitHub account as an API caller or a service of the NATS auth service. A workflow run's
// token reaches the broker at the token exchange, which verifies it against the issuer and
// audience its token type names.
