// Package github is the broker's GitHub identity provider: a continuous-integration workflow
// run's token, traded at the RFC 8693 exchange for the claims the workflow's entry gives it.
package github

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4/jwt"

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
	// BROKER_EXCHANGE_WORKFLOWS, BROKER_EXCHANGE_JOB_WORKFLOWS: the GitHub workflows whose runs
	// exchange their token, BROKER_EXCHANGE_JOB_WORKFLOWS' entries after
	// BROKER_EXCHANGE_WORKFLOWS' own. BROKER_EXCHANGE_WORKFLOWS lists them as
	// whitespace-separated <repository>=<workflow path>=<ref>=<project>=<person>[=<session>]
	// entries, such as
	// example-org/example-repo=.github/workflows/release.yaml=refs/heads/main=EXAMPLE=ada@example.com.
	// Each field is compared exactly and nothing is wildcarded: a run of another workflow, or of
	// this one on another ref, is not this entry. The session is everything after the fifth "=",
	// so it alone may carry one, and a workflow listed twice is refused. Needs
	// BROKER_EXCHANGE_GITHUB_ISSUER and BROKER_EXCHANGE_GITHUB_AUDIENCE, whose tokens its runs
	// present. Unset, no workflow exchanges.
	//
	// BROKER_EXCHANGE_JOB_WORKFLOWS: the GitHub workflows whose runs are a job that writes for no
	// person, whitespace-separated <repository>=<workflow path>=<ref>=<projects>[=<session>]
	// entries, such as example-org/example-repo=.github/workflows/sweep.yaml=refs/heads/main=public.
	// The repository, the workflow and the ref are compared exactly, as BROKER_EXCHANGE_WORKFLOWS
	// compares them, and the projects are spelled as BROKER_EXCHANGE_JOB_ACCOUNTS spells them. The
	// token minted for a run names the workflow, <repository>/<workflow path>@<ref>, as its service
	// and no person, holds no OAuth scope, and carries the entry's projects whatever the request
	// names, as a job account's token does. It writes under the session the entry fixes; an entry
	// that fixes none requires the run to name its own session. The session is everything after the
	// fourth "=", so it alone may carry one. Refused at start, naming the setting and the entry: an
	// entry not of that form or with a blank repository, workflow or ref; a workflow listed twice;
	// projects of any other spelling; and a workflow BROKER_EXCHANGE_WORKFLOWS lists too, since one
	// workflow run has one answer. Needs BROKER_EXCHANGE_GITHUB_ISSUER and
	// BROKER_EXCHANGE_GITHUB_AUDIENCE, whose tokens its runs present. A broker of a build older than
	// this setting does not read it, so it mints those runs no token at all. Unset, no workflow
	// exchanges for a job's token.
	Workflows []WorkflowEntry
	// BROKER_EXCHANGE_RESULT_WORKFLOWS: the GitHub workflows whose runs write the results of
	// their project's spec checks and nothing else, whitespace-separated
	// <repository>=<workflow path>=<ref pattern>=<project>=<person> entries, such as
	// example-org/example-repo=.github/workflows/ci-results.yaml=refs/heads/*=EXAMPLE=ada@example.com.
	// The repository and the workflow are compared exactly, as BROKER_EXCHANGE_WORKFLOWS compares
	// them, and the ref pattern takes every ref it matches (CheckRefPattern), so one entry serves
	// every branch a project's work runs on. The token minted for a run holds the OAuth scope
	// oauthwire.ScopeResults and the project scope exchange.ProjectScopeResults, acts for the
	// person, writes under the workflow's own session (ResultSession) and carries the run itself,
	// which Dispatch reads to hold the write to that run's commit and job. Every field is
	// required and none may carry "=", since a result entry fixes no session of its own. Refused
	// at start, naming the setting and the entry: an entry not of that form or with a blank
	// field; a ref pattern CheckRefPattern refuses; a repository, workflow and ref pattern listed
	// twice; and a workflow BROKER_EXCHANGE_WORKFLOWS lists too, since one workflow run has one
	// answer. Needs BROKER_EXCHANGE_GITHUB_ISSUER and BROKER_EXCHANGE_GITHUB_AUDIENCE, whose
	// tokens its runs present, and BROKER_PROFILES_FILE, whose results profile makes the
	// placeholder a run is granted worth anything. A broker of a build older than this setting
	// does not read it, so it mints those runs no token at all. Unset, no workflow writes
	// results.
	Results []ResultEntry
}

// Provider is the GitHub identity provider of one configuration.
type Provider struct {
	config    Config
	workflows map[workflowKey]WorkflowEntry
	// results are the result entries of each workflow, by its repository and path: the ref is
	// matched against each entry's pattern, so it is no part of the key.
	results  map[resultKey][]ResultEntry
	listings []exchange.Listing
}

var _ identity.Provider = (*Provider)(nil)

// New validates every entry and builds the provider. It refuses, naming the entry, a repository
// that is not <owner>/<name>, an entry missing what it must name, a workflow listed twice, and two
// workflows whose principals spell alike, since the two could not be told apart as holders of a
// session name. A session name two entries fix is refused where the registry composes every
// provider's listings (exchange.NewSet), with the same words.
//
// A result entry (Config.Results) is refused on top of that for a ref pattern CheckRefPattern
// refuses, one workflow listed under one pattern twice, and a workflow Config.Workflows lists
// too, naming both entries, since its run would have two answers, one token that writes its
// project and one that writes only its results. Two patterns of one workflow that overlap are not
// refused here, since which refs they share is no finite list; a run whose ref both match is
// refused instead (resultRun). A workflow's session (ResultSession) is listed once, however many
// patterns it is listed under.
func New(c Config) (*Provider, error) {
	p := &Provider{
		config:    c,
		workflows: make(map[workflowKey]WorkflowEntry, len(c.Workflows)),
		results:   make(map[resultKey][]ResultEntry, len(c.Results)),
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
	for i, entry := range c.Results {
		where := fmt.Sprintf("result entry %d, %q", i+1, entry.Repository+"/"+entry.Workflow+"@"+entry.RefPattern)
		if !repositoryPattern.MatchString(entry.Repository) {
			return nil, fmt.Errorf("exchange: %s: a repository is <owner>/<name>", where)
		}
		if strings.TrimSpace(entry.Workflow) == "" {
			return nil, fmt.Errorf("exchange: %s: the workflow's path is required, since an entry with no path matches no run", where)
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
		listed := p.results[key]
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
				Project: entry.Project, Session: session,
			})
		}
		p.results[key] = append(listed, entry)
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

// LauncherSubject is never asked: a run's trade mints no launcher credential.
func (p *Provider) LauncherSubject(identity.Trade, exchange.Claims, string) (string, string) {
	return "", ""
}

// ReadSubject claims no launcher subject: no workflow run holds a launcher credential.
func (p *Provider) ReadSubject(string) (identity.Subject, bool) { return identity.Subject{}, false }

// Principal is the principal of a workflow named by its address, <repository>/<path>@<ref>.
func (p *Provider) Principal(address string) string { return "workflow:" + address }

// CallerVerifier verifies a workflow run's token of any audience audiences lists; nil on a
// provider that trusts no issuer and for an empty list, each of which would verify nothing. No setting wires a GitHub caller of the API or the NATS auth service; the identity
// contract holds it all the same.
func (p *Provider) CallerVerifier(audiences []string) identity.CallerVerifier {
	if p.config.Issuer == "" || len(audiences) == 0 {
		return nil
	}
	// NewWithKeysFor refuses only an empty list, which is checked above.
	verifier, _ := oidc.NewWithKeysFor(p.config.Issuer, audiences, p.config.Keys)
	return callerVerifier{issuer: p.config.Issuer, verifier: verifier}
}

type callerVerifier struct {
	issuer   string
	verifier *oidc.Verifier
}

func (v callerVerifier) Kind() identity.Kind { return Kind }
func (v callerVerifier) Issuer() string      { return v.issuer }

// VerifyCaller answers the run's workflow, <repository>/<path>@<ref>, as its account. A token
// whose workflow_ref is not under its repository is sound and names no workflow.
func (v callerVerifier) VerifyCaller(ctx context.Context, raw string) (identity.Caller, error) {
	var run struct {
		Repository  string `json:"repository"`
		WorkflowRef string `json:"workflow_ref"`
		Ref         string `json:"ref"`
	}
	// The registered claims beside the run's: a caller carries its issue time where its token has
	// one, which a consumer holds a token's whole life to (identity.Caller.IssuedAt).
	var registered jwt.Claims
	claims, err := v.verifier.VerifyClaims(ctx, raw, &run, &registered)
	if err != nil {
		return identity.Caller{}, err
	}
	var issued time.Time
	if registered.IssuedAt != nil {
		issued = registered.IssuedAt.Time()
	}
	path, ok := oauthwire.WorkflowPath(run.WorkflowRef, run.Repository, run.Ref)
	if !ok {
		return identity.Caller{}, &identity.NoAccountError{Reason: "the GitHub token's workflow_ref names no workflow of its repository", Brief: "the GitHub token names no workflow"}
	}
	return identity.Caller{
		Account: identity.Account{Kind: Kind, Address: run.Repository + "/" + path + "@" + run.Ref},
		Subject: claims.Subject, IssuedAt: issued, Expiry: claims.Expiry,
	}, nil
}
