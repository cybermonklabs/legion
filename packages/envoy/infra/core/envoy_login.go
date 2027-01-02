package core

const (
	// EnvoyLoginSuffix ends the name of every object of the login, and that of its ServiceAccount.
	EnvoyLoginSuffix = "-login"

	// EnvoyLoginCPU and EnvoyLoginMemory are what one copy gets where the operator names nothing else.
	EnvoyLoginCPU    = "1"
	EnvoyLoginMemory = "2Gi"

	envoyLoginProgram       = "envoy-login"
	envoyLoginReplicas      = 3
	envoyLoginMaxReplicas   = 10
	envoyLoginRoutesPort    = 13390
	envoyLoginHealthPort    = 13392
	envoyLoginGraceSeconds  = 30
	envoyLoginSettleSeconds = 30

	envoyLoginUserSeed   = "callout.nk"
	envoyLoginIssuerSeed = "account.nk"
	envoyLoginXKeySeed   = "xkey.nk"

	envoyLoginProjects      = "BROKER_NATS_LEGION_PROJECTS"
	envoyLoginListeners     = "BROKER_NATS_LISTENER_MACHINE_IDS"
	envoyLoginServerNames   = "BROKER_NATS_SERVER_NAMES"
	envoyLoginCiphersOwn    = "BROKER_NATS_LOGIN_URL"
	envoyLoginTokenSetting  = "ENVOY_LOGIN_CIPHER_TOKEN_FILE"
	envoyLoginTradeSetting  = "ENVOY_LOGIN_EXCHANGE_TOKEN_FILE"
	envoyLoginFromTheSecret = "the Secret"
)

// EnvoyLoginConfig is what an operator says about envoy-login, the program that answers the sign-ins at
// the NATS hub. A nil field takes its default.
//
// AuthCallout is the object that the hub takes, and LoginUser the entry of the hub's users that it names
// as its service user, so that the program and the hub compare the same public keys. Exactly one of Cipher
// and SignInService is set.
type EnvoyLoginConfig struct {
	Name, Image      string
	Replicas         *int
	CPU, Memory      *string
	NATSAudience     string
	AuthCallout      AuthCallout
	LoginUser        User
	Cipher           *EnvoyLoginCipher
	SignInService    *EnvoyLoginSignInService
	DatabaseID       string
	RoutesNamespaces []string
}

// EnvoyLoginCipher is the broker that the program asks about tokens. Audience is that of the token with
// which it asks, ExchangeAudience that of the token which it trades for a session's, and PublicURL is
// letter for letter the broker's own public address. Accounts are those with which the broker asks the
// program for the path of a session.
type EnvoyLoginCipher struct {
	URL, PublicURL             string
	Audience, ExchangeAudience string
	Accounts                   []string
}

// EnvoyLoginSignInService is the service that gives out the tokens and answers about them where there is
// no Cipher.
type EnvoyLoginSignInService struct{ URL, Audience string }

// EnvoyLoginToken is a token of the program's own account, which the platform keeps fresh in a file.
type EnvoyLoginToken struct{ Setting, File, Audience string }

// EnvoyLoginSetting is one setting of a copy. Where SecretEntry is not empty, the value is that entry of
// the operator's Secret.
type EnvoyLoginSetting struct{ Name, Value, SecretEntry string }

// EnvoyLoginFiles says where a setup puts the files of the seeds and of the tokens.
type EnvoyLoginFiles struct{ SeedDir, TokenDir string }

// EnvoyLoginWorkload is the login as a setup runs it. CPU and Memory are both the request and the limit
// of a copy. The ports, the times and the order of a rollout stand here and not in a setup, so that no two
// setups can differ in them.
type EnvoyLoginWorkload struct {
	Name, Image                 string
	Replicas                    int
	CPU, Memory                 string
	RoutesPort, HealthPort      int
	GraceSeconds, SettleSeconds int
	MaxUnavailable, MaxSurge    int
	Command                     []string
	Tokens                      []EnvoyLoginToken

	config EnvoyLoginConfig
}

func EnvoyLoginSeedFiles() []string { return nil }

func (c EnvoyLoginConfig) Workload() (EnvoyLoginWorkload, error) {
	return EnvoyLoginWorkload{config: c}, nil
}

func (w EnvoyLoginWorkload) Migration() (command []string, env []EnvoyLoginSetting) { return nil, nil }

func (w EnvoyLoginWorkload) Env(natsURLs, nativeURLs []string, settings map[string]string, files EnvoyLoginFiles) ([]EnvoyLoginSetting, error) {
	return nil, nil
}

func CheckEnvoyLoginSettings(names []string) error { return nil }
