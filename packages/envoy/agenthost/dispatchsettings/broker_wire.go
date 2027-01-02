package dispatchsettings

const (
	tokenPath                  = "/v1/oauth/token"
	grantTypeTokenExchange     = "urn:ietf:params:oauth:grant-type:token-exchange"
	exchangeClientID           = "dispatch-token-exchange"
	formSession                = "session"
	formLauncherCredential     = "launcher_credential"
	formLauncherDeclined       = "false"
	formProjects               = "projects"
	formScope                  = "scope"
	scopeRead                  = "read"
	formAsOf                   = "as_of"
	answerProjectsRequired     = "projects_required"
	pathTryAgain               = "try_again"
	tokenTypeDPoP              = "DPoP"
	subjectTokenTypeKubernetes = "urn:envoy:params:oauth:token-type:kubernetes-service-account"
	subjectTokenTypeGoogle     = "urn:envoy:params:oauth:token-type:google-identity"
	subjectTokenTypeGitHub     = "urn:envoy:params:oauth:token-type:github-workflow-run"
	subjectTokenTypeJWT        = "urn:ietf:params:oauth:token-type:jwt"
	subjectTokenTypePane       = "urn:envoy:params:oauth:token-type:pane-session"
	subjectTokenTypePerson     = "urn:envoy:params:oauth:token-type:person-google-identity"
	actorTokenTypeMachine      = "urn:envoy:params:oauth:token-type:machine-google-identity"
	projectsVar                = "AGENT_SECRETS_PROJECTS"
	maxProjects                = 16
	tradeAttemptVar            = "AGENT_SECRETS_TRADE_ATTEMPT_MS"
	defaultTradeAttemptMs      = 30_000
	readLeastLifeMs            = 5*60_000 + 1_000
)
