package envoyops

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/envoysettings"
	"github.com/sjawhar/envoy/listenerclient"
)

// ConfigView is what envoy config view shows: Path, the envoy.json read; Enabled, whether Envoy is
// on; URL, the listener's URL, nil when Envoy is off; Bearer, "bearer" when a listener bearer is
// set and "none" when none is, never its value (Reason.Bearer names its source and kind); Seed,
// envoy.natsSeed's kind (none, empty, literal or command); Session, the session predicate's
// answer; and Reason, why each setting is what it is. It holds no secret.
type ConfigView struct {
	Path    string       `json:"path"`
	Enabled bool         `json:"enabled"`
	URL     *string      `json:"url"`
	Bearer  string       `json:"bearer"`
	Seed    string       `json:"seed"`
	Session SessionView  `json:"session"`
	Reason  ConfigReason `json:"reason"`
}

// BearerView is the bearer's source (ENVOY_TOKEN_FILE, ENVOY_TOKEN or envoy.token; nil for none)
// and kind: none, file (ENVOY_TOKEN_FILE), literal (ENVOY_TOKEN or a literal envoy.token), command
// (an envoy.token that starts with !) or empty (an empty envoy.token, which cannot be sent).
type BearerView struct {
	Source *string `json:"source"`
	Kind   string  `json:"kind"`
}

// SessionView is the session predicate's answer, read with no socket connection. Agent says
// whether the process runs in an agent session. OwnerSession is the session a credential proves
// and a broker trade names, and ReplyAddress what a direct message names as source_session; both
// are nil when none is detected, and nil with a socket, whose GET /session names them and is not
// read here. Socket is ENVOY_AGENT_SOCKET when set; GoHarness is ENVOY_AGENT_SOCKET_KIND=go-harness.
// Harness and HarnessPID name the nearest harness ancestor; both are nil with a socket, since the
// predicate reads no ancestry then. TradeName says who names the broker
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
// listener URL comes from (ENVOY_URL, envoy.url or default), nil when Envoy is off; Bearer is
// where the listener bearer comes from and its kind.
type ConfigReason struct {
	Path       string     `json:"path"`
	FileExists bool       `json:"file_exists"`
	EnabledBy  *string    `json:"enabled_by"`
	Off        *string    `json:"off"`
	URL        *string    `json:"url"`
	Bearer     BearerView `json:"bearer"`
}

// ConfigChecks names the credentials ViewConfigChecked resolves: Bearer, the listener bearer, as
// CheckBearer does; Seed, envoy.natsSeed, as CheckSeed does.
type ConfigChecks struct {
	Bearer bool
	Seed   bool
}

// ViewConfig reads the settings (config.SettingsPath replaces the chain) and runs the session
// predicate with config.Lookup and config.Ancestry. It reads no socket, makes no request, runs no
// envoy.json command and reads no token file. A refused setting is an *Error with
// CodeSettings.
func ViewConfig(config Config) (ConfigView, error) {
	return ViewConfigChecked(context.Background(), config, ConfigChecks{})
}

// ViewConfigChecked is ViewConfig, and it also resolves each credential that checks names on the
// same read of the settings file, the seed first: a seed that cannot be used is an *Error with
// CodeSeedUnusable, and a bearer that cannot be sent one with CodeBearerUnusable. Neither error
// holds the value.
func ViewConfigChecked(ctx context.Context, config Config, checks ConfigChecks) (ConfigView, error) {
	s, err := envoysettings.Load(config.Lookup, config.SettingsPath)
	if err != nil {
		return ConfigView{}, settingsError(err)
	}
	if checks.Seed {
		if _, err := s.CheckSeed(ctx); err != nil {
			return ConfigView{}, seedError(err)
		}
	}
	if checks.Bearer {
		if _, err := s.Bearer(ctx); err != nil {
			return ConfigView{}, bearerError(err)
		}
	}
	bearer := "none"
	if s.BearerSource != "" {
		bearer = "bearer"
	}
	shown := ""
	if listener := s.Listener(); listener != nil {
		shown = listener.Redacted()
	}
	view := ConfigView{
		Path:    s.Path,
		Enabled: s.Enabled,
		URL:     optional(shown),
		Bearer:  bearer,
		Seed:    s.SeedKind,
		Session: sessionView(agentsession.Detect(config.Lookup, config.Ancestry)),
		Reason: ConfigReason{
			Path:       s.PathSource,
			FileExists: s.FileFound,
			EnabledBy:  optional(s.EnabledBy),
			Off:        optional(s.OffReason),
			URL:        optional(s.URLSource),
			Bearer:     BearerView{Source: optional(s.BearerSource), Kind: s.BearerKind},
		},
	}
	return view, nil
}

func sessionView(d agentsession.Detection) SessionView {
	view := SessionView{
		Agent:     d.Agent,
		Socket:    optional(d.Socket),
		GoHarness: d.GoHarness,
		Harness:   optional(string(d.Harness)),
		TradeName: "cipherclient",
		Reason:    d.Reason,
	}
	if d.HarnessPID != 0 {
		pid := d.HarnessPID
		view.HarnessPID = &pid
	}
	switch {
	case d.Socket != "":
		view.TradeName = "socket"
	case d.Session != "":
		view.OwnerSession, view.ReplyAddress, view.TradeName = optional(d.Session), optional(d.ReplyAddress), "session"
	}
	return view
}

func optional(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func settingsError(err error) *Error {
	return &Error{Code: CodeSettings, Detail: err.Error(), Applied: listenerclient.AppliedNo}
}

func bearerError(err error) *Error {
	return &Error{Code: CodeBearerUnusable, Detail: err.Error(), Applied: listenerclient.AppliedNo}
}

func seedError(err error) *Error {
	return &Error{Code: CodeSeedUnusable, Detail: err.Error(), Applied: listenerclient.AppliedNo}
}

// CheckBearer resolves the bearer the view names, reading ENVOY_TOKEN_FILE's file or running
// envoy.token's command, and returns an *Error with CodeBearerUnusable naming the field, never
// the value, when it cannot be sent. No bearer is no error.
func CheckBearer(ctx context.Context, config Config) error {
	s, err := envoysettings.Load(config.Lookup, config.SettingsPath)
	if err != nil {
		return settingsError(err)
	}
	if _, err := s.Bearer(ctx); err != nil {
		return bearerError(err)
	}
	return nil
}

// CheckSeed resolves envoy.natsSeed, running its command if it has one, and returns an *Error
// with CodeSeedUnusable naming the field, never the value, when the NATS reader could not take
// it. No seed is no error.
func CheckSeed(ctx context.Context, config Config) error {
	s, err := envoysettings.Load(config.Lookup, config.SettingsPath)
	if err != nil {
		return settingsError(err)
	}
	if _, err := s.CheckSeed(ctx); err != nil {
		return seedError(err)
	}
	return nil
}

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
	lookup := func(name string) (string, bool) {
		switch name {
		case "ENVOY_URL", "ENVOY_NATS_URL", "ENVOY_TOKEN", "ENVOY_TOKEN_FILE":
			return "", false
		}
		if config.Lookup == nil {
			return "", false
		}
		return config.Lookup(name)
	}
	s, err := envoysettings.Load(lookup, config.SettingsPath)
	var refused *envoysettings.FileError
	switch {
	case errors.As(err, &refused):
		check := ConfigCheck{Path: refused.Path, Reasons: []string{}}
		for _, problem := range refused.Problems {
			if problem.Field == "" {
				check.Reasons = append(check.Reasons, problem.Reason)
			} else {
				check.Reasons = append(check.Reasons, problem.String())
			}
		}
		return check, nil
	case err != nil:
		return ConfigCheck{}, settingsError(err)
	case !s.FileFound:
		return ConfigCheck{Path: s.Path, Passed: true, Reasons: []string{"no file at " + s.Path + ", so Envoy reads no settings from it"}}, nil
	}
	if len(s.Ignored) > 0 {
		check := ConfigCheck{Path: s.Path, Reasons: []string{}}
		for _, problem := range s.Ignored {
			check.Reasons = append(check.Reasons, problem.String())
		}
		return check, nil
	}
	return ConfigCheck{Path: s.Path, Passed: true, Reasons: []string{}}, nil
}

// The codes of the bearer and seed checks.
const (
	CodeBearerUnusable = "BEARER_UNUSABLE"
	CodeSeedUnusable   = "SEED_UNUSABLE"
)
