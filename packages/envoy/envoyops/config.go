package envoyops

import "context"

// ConfigView is what envoy config view shows: the settings file and why it was chosen, whether
// Envoy is on, the listener URL, where the bearer comes from and its kind, the NATS seed's kind,
// and the session predicate's answer. It holds no secret.
type ConfigView struct {
	// Path is the envoy.json read.
	Path string `json:"path"`
	// Enabled says whether Envoy is on.
	Enabled bool `json:"enabled"`
	// URL is the listener's URL, nil when Envoy is off.
	URL *string `json:"url"`
	// Bearer is where the listener bearer comes from, never its value.
	Bearer BearerView `json:"bearer"`
	// Seed is envoy.natsSeed's kind: none, empty, literal or command.
	Seed string `json:"seed"`
	// Session is the session predicate's answer.
	Session SessionView `json:"session"`
	// Reason says why each setting is what it is.
	Reason ConfigReason `json:"reason"`
}

// BearerView is the bearer's source (ENVOY_TOKEN_FILE, ENVOY_TOKEN or envoy.token; nil for none)
// and kind: none, file (ENVOY_TOKEN_FILE), literal (ENVOY_TOKEN or a literal envoy.token) or
// command (an envoy.token that starts with !).
type BearerView struct {
	Source *string `json:"source"`
	Kind   string  `json:"kind"`
}

// SessionView is the session predicate's answer, read with no socket connection. Agent says
// whether the process runs in an agent session. OwnerSession is the session a credential proves
// and a broker trade names, and ReplyAddress what a direct message names as source_session; both
// are nil when none is detected, and nil with a socket, whose GET /session names them and is not
// read here. Socket is ENVOY_AGENT_SOCKET when set; GoHarness is ENVOY_AGENT_SOCKET_KIND=go-harness.
// Harness and HarnessPID name the nearest harness ancestor. TradeName says who names the broker
// trade's session: "session" (the detected owner session), "socket" (the socket's session) or
// "cipherclient" (no session is detected, so the broker client chooses from its own environment).
// Reason is the predicate's one line.
type SessionView struct {
	Agent        bool    `json:"agent"`
	OwnerSession *string `json:"owner_session"`
	ReplyAddress *string `json:"reply_address"`
	Socket       *string `json:"socket"`
	GoHarness    bool    `json:"go_harness"`
	Harness      *string `json:"harness"`
	HarnessPID   *int    `json:"harness_pid"`
	TradeName    string  `json:"trade_name"`
	Reason       string  `json:"reason"`
}

// ConfigReason says why each setting is what it is. Path is what chose the file (--config, or the
// variable of the chain); FileExists says whether a file is there; EnabledBy is what turned Envoy
// on (envoy.enabled, ENVOY_URL or ENVOY_NATS_URL), else Off says why it is off; URL is where the
// listener URL comes from (ENVOY_URL, envoy.url or default), nil when Envoy is off.
type ConfigReason struct {
	Path       string  `json:"path"`
	FileExists bool    `json:"file_exists"`
	EnabledBy  *string `json:"enabled_by"`
	Off        *string `json:"off"`
	URL        *string `json:"url"`
}

// ViewConfig reads the settings (config.SettingsPath replaces the chain) and runs the session
// predicate with config.Lookup and config.Ancestry. It reads no socket, makes no request, runs no
// envoy.json command and reads no token file. A refused setting is an *Error with
// CodeSettings.
func ViewConfig(config Config) (ConfigView, error) {
	return ConfigView{}, notBuilt()
}

// CheckBearer resolves the bearer the view names, reading ENVOY_TOKEN_FILE's file or running
// envoy.token's command, and returns an *Error with CodeBearerUnusable naming the field, never
// the value, when it cannot be sent. No bearer is no error.
func CheckBearer(ctx context.Context, config Config) error { return notBuilt() }

// CheckSeed resolves envoy.natsSeed, running its command if it has one, and returns an *Error
// with CodeSeedUnusable naming the field, never the value, when the NATS reader could not take
// it. No seed is no error.
func CheckSeed(ctx context.Context, config Config) error { return notBuilt() }

// ConfigCheck is what envoy config check reports: Passed when the file passes every check of
// envoy.json, else Reasons lists every failed check as "field: reason". Path is the file checked.
type ConfigCheck struct {
	Path    string   `json:"-"`
	Passed  bool     `json:"passed"`
	Reasons []string `json:"reasons"`
}

// CheckConfig checks the settings file (config.SettingsPath, else the chain's file) and nothing
// else: no variable but those that choose the file, no command, no token file, no request. A file
// that does not exist passes, since Envoy reads no settings from it. A failed check is a
// ConfigCheck with Passed false; the error is an *Error with CodeSettings when no file can be
// chosen.
func CheckConfig(config Config) (ConfigCheck, error) {
	return ConfigCheck{}, notBuilt()
}

// The codes of the bearer and seed checks.
const (
	CodeBearerUnusable = "BEARER_UNUSABLE"
	CodeSeedUnusable   = "SEED_UNUSABLE"
)
