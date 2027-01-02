package cipheroauth

import (
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oauthrefusal"
)

const LegionDaemonSessionPrefix = oauthwire.LegionDaemonSessionPrefix

func Refuses(status int) bool { return oauthrefusal.Refuses(status) }

func IsAccountSubject(subject string) bool { return oauthwire.AccountSubject.MatchString(subject) }

type (
	Actor             = oauthwire.Actor
	Run               = oauthwire.Run
	CIRun             = oauthwire.CIRun
	PriorRegistration = oauthwire.PriorRegistration
	IssuedLogin       = oauthwire.IssuedLogin
)

const (
	Scope                      = oauthwire.Scope
	ScopeDispatch              = oauthwire.ScopeDispatch
	ScopeRead                  = oauthwire.ScopeRead
	ScopeApprove               = oauthwire.ScopeApprove
	ScopeResults               = oauthwire.ScopeResults
	ScopeDeploys               = oauthwire.ScopeDeploys
	ScopePerson                = oauthwire.ScopePerson
	ScopeSettings              = oauthwire.ScopeSettings
	ScopeIssueCreate           = oauthwire.ScopeIssueCreate
	ScopeLegionStatus          = oauthwire.ScopeLegionStatus
	ClientID                   = oauthwire.ClientID
	ExchangeClientID           = oauthwire.ExchangeClientID
	SubjectTokenTypeKubernetes = oauthwire.SubjectTokenTypeKubernetes
	SubjectTokenTypeGoogle     = oauthwire.SubjectTokenTypeGoogle
	ProjectScopeNamed          = oauthwire.ProjectScopeNamed
	ProjectScopePerson         = oauthwire.ProjectScopePerson
	ProjectScopeReadPerson     = oauthwire.ProjectScopeReadPerson
	ProjectScopeNone           = oauthwire.ProjectScopeNone
	ProjectScopeReadNamed      = oauthwire.ProjectScopeReadNamed
	ProjectScopeResults        = oauthwire.ProjectScopeResults
	ProjectScopePublic         = oauthwire.ProjectScopePublic
	ProjectScopeDeploys        = oauthwire.ProjectScopeDeploys
	ProjectScopeDelegated      = oauthwire.ProjectScopeDelegated
	ProjectScopeConsented      = oauthwire.ProjectScopeConsented
	DispatchJudge              = oauthwire.DispatchJudge
	MaxValidFor                = oauthwire.MaxValidFor
	IssuedLoginPath            = oauthwire.IssuedLoginPath
	NotHeldUntilPassed         = oauthwire.NotHeldUntilPassed
)

func ParseCIRun(run CIRun) (Run, error) { return oauthwire.ParseCIRun(run) }

func BaseProjectScope(word string) string { return oauthwire.BaseProjectScope(word) }

func ResultPrincipal(repository, workflow string) string {
	return oauthwire.ResultPrincipal(repository, workflow)
}
