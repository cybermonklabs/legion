package cipheroauth

import (
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/oauthrefusal"
)

const LegionDaemonSessionPrefix = oauthwire.LegionDaemonSessionPrefix

func Refuses(status int) bool { return oauthrefusal.Refuses(status) }

type (
	Run   = oauthwire.Run
	CIRun = oauthwire.CIRun
)

const (
	Scope                      = oauthwire.Scope
	ScopeDispatch              = oauthwire.ScopeDispatch
	ScopeRead                  = oauthwire.ScopeRead
	ScopePerson                = oauthwire.ScopePerson
	ScopeSettings              = oauthwire.ScopeSettings
	ScopeIssueCreate           = oauthwire.ScopeIssueCreate
	ScopeLegionStatus          = oauthwire.ScopeLegionStatus
	ClientID                   = oauthwire.ClientID
	ExchangeClientID           = oauthwire.ExchangeClientID
	SubjectTokenTypeKubernetes = oauthwire.SubjectTokenTypeKubernetes
	ProjectScopeReadPerson     = oauthwire.ProjectScopeReadPerson
	DispatchJudge              = oauthwire.DispatchJudge
	MaxValidFor                = oauthwire.MaxValidFor
	NotHeldUntilPassed         = oauthwire.NotHeldUntilPassed
)

func ParseCIRun(run CIRun) (Run, error) { return oauthwire.ParseCIRun(run) }

func ResultPrincipal(repository, workflow string) string {
	return oauthwire.ResultPrincipal(repository, workflow)
}
