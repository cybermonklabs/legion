import sys,shutil,os; sys.path.insert(0,'/legion/scratch/tmp/impl/judge-prog/tools')
from lib import *
def frombase(p):
    if not os.path.exists(T+p):
        os.makedirs(os.path.dirname(T+p),exist_ok=True); shutil.copy(R+'base/'+p,T+p)
E='packages/envoy/'; G=E+'internal/cipher/config/'; L=E+'internal/envoylogin/'; M=E+'cmd/envoy-login/'; F=E+'internal/cipher/settingsfields/'
for p in (G+'BUILD.bazel',L+'BUILD.bazel',M+'main.go',M+'main_test.go',F+'BUILD.bazel'): frombase(p)
put(F+'number.go','''package settingsfields

import (
	"fmt"
	"strconv"
)

// WholeNumber reads the setting name, a whole number from lowest to highest, or otherwise where it is not set.
func WholeNumber(getenv func(string) string, name string, otherwise, lowest, highest int) (int, error) {
	raw := getenv(name)
	if raw == "" {
		return otherwise, nil
	}
	number, err := strconv.Atoi(raw)
	if err != nil || number < lowest || number > highest {
		return 0, fmt.Errorf("%s must be a whole number between %d and %d, got %q", name, lowest, highest, raw)
	}
	return number, nil
}

// NATSPathPoolSize reads how many connections the pool has that a sign-in at the hub reads the sessions' mail paths over.
func NATSPathPoolSize(getenv func(string) string) (int, error) {
	return WholeNumber(getenv, "BROKER_NATS_PATH_POOL_SIZE", 8, 1, 64)
}
''')
edit(F+'BUILD.bazel',('    srcs = ["fields.go"],\n','    srcs = [\n        "fields.go",\n        "number.go",\n    ],\n'))
edit(G+'config.go',
('	"github.com/sjawhar/envoy/internal/cipher/sessionpath"\n','	"github.com/sjawhar/envoy/internal/cipher/sessionpath"\n	"github.com/sjawhar/envoy/internal/cipher/settingsfields"\n'),
('		{"BROKER_NATS_PATH_POOL_SIZE", &cfg.NATS.PathPoolSize, 8, 1, 64},\n',''),
('''		raw := getenv(i.name)
		if raw == "" {
			*i.dst = i.def
			continue
		}
		n, err := strconv.Atoi(raw)
		if err != nil || n < i.min || n > i.max {
			return Config{}, fmt.Errorf("%s must be a whole number between %d and %d, got %q", i.name, i.min, i.max, raw)
		}
		*i.dst = n
	}
''','''		if *i.dst, err = settingsfields.WholeNumber(getenv, i.name, i.def, i.min, i.max); err != nil {
			return Config{}, err
		}
	}
	if cfg.NATS.PathPoolSize, err = settingsfields.NATSPathPoolSize(getenv); err != nil {
		return Config{}, err
	}
'''),
('''	if err := loadNATSHold(getenv, &cfg.NATS); err != nil {
		return Config{}, err
	}
''','''	if err := loadNATSHold(getenv, &cfg.NATS); err != nil {
		return Config{}, err
	}
	if cfg.NATS.StreamsOperatorMade, err = natsSwitch(getenv, natsStreamsOperatorMadeSetting); err != nil {
		return Config{}, err
	}
'''),
('''	var natsServices []identity.NATSService
	if cfg.NATS.Enabled() {
		for _, entry := range cfg.NATS.Services {
			natsServices = append(natsServices, identity.NATSService{Kind: entry.Account.Kind, Name: entry.Name()})
		}
	}
	shared := identity.Shared{Callers: callerKinds, NATSServices: natsServices, ''','''	shared := identity.Shared{Callers: callerKinds, NATSServices: cfg.NATS.platformServices(), '''),
)
edit(G+'nats.go',
('''	if settings.StreamsOperatorMade, err = natsSwitch(getenv, "BROKER_NATS_STREAMS_OPERATOR_MADE"); err != nil {
		return err
	}
	keys, err''','''	keys, err'''),
('''	if settings.HoldRead, err = natsSwitch(getenv, "BROKER_NATS_HOLD_READ"); err != nil {''','''	if settings.HoldRead, err = natsSwitch(getenv, natsHoldReadSetting); err != nil {'''),
('''func loadNATSHold(''','''const (
	natsHoldReadSetting            = "BROKER_NATS_HOLD_READ"
	natsStreamsOperatorMadeSetting = "BROKER_NATS_STREAMS_OPERATOR_MADE"
)

func loadNATSHold('''),
('''func (n NATSCallout) edgeEntries() []NATSService {''','''// platformServices are the entries of a hub's login, whose platforms have to be able to prove an account to it.
func (n NATSCallout) platformServices() []identity.NATSService {
	if !n.Enabled() {
		return nil
	}
	var services []identity.NATSService
	for _, entry := range n.Services {
		services = append(services, identity.NATSService{Kind: entry.Account.Kind, Name: entry.Name()})
	}
	return services
}

func (n NATSCallout) edgeEntries() []NATSService {'''),
)
put(G+'nats_login.go','''package config

import (
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/settingsfields"
)

// NATSLogin is what a program that decides the sign-ins at the NATS hub outside the broker reads of the broker's
// settings.
type NATSLogin struct {
	NATS     NATSCallout
	Identity boot.Settings
}

// LoadNATSLogin reads the settings of the login of the NATS hub, each by the code that Load reads it with. It refuses an
// environment without a hub or without a database of the login's own, and one that holds writers, since a program
// outside the broker does not know whom the broker holds.
func LoadNATSLogin(getenv func(string) string) (NATSLogin, error) {
	identities, err := boot.Load(getenv)
	if err != nil {
		return NATSLogin{}, err
	}
	nats, err := loadNATSCallout(getenv, identities)
	if err != nil {
		return NATSLogin{}, err
	}
	if !nats.Enabled() {
		return NATSLogin{}, errors.New("BROKER_NATS_URLS is not set, and it has to name the servers of the NATS hub")
	}
	if nats.StreamsOperatorMade, err = natsSwitch(getenv, natsStreamsOperatorMadeSetting); err != nil {
		return NATSLogin{}, err
	}
	held, err := natsSwitch(getenv, natsHoldReadSetting)
	if err != nil {
		return NATSLogin{}, err
	}
	if held {
		return NATSLogin{}, fmt.Errorf("%s is true, and this program does not know whom the broker holds: it would let in writers that the broker keeps out", natsHoldReadSetting)
	}
	database, err := LoadNATSLoginDatabase(getenv)
	if err != nil {
		return NATSLogin{}, err
	}
	nats.LoginDatabaseURL, nats.LoginDatabaseIAM = database.LoginDatabaseURL, database.LoginDatabaseIAM
	if nats.PathPoolSize, err = settingsfields.NATSPathPoolSize(getenv); err != nil {
		return NATSLogin{}, err
	}
	return NATSLogin{NATS: nats, Identity: identities.WithShared(identity.Shared{NATSServices: nats.platformServices()})}, nil
}
''')
edit(G+'BUILD.bazel',('        "nats_login_database.go",\n','        "nats_login.go",\n        "nats_login_database.go",\n'),
('        "//packages/envoy/internal/cipher/sessionpath",\n        "//packages/envoy/internal/fold",\n','        "//packages/envoy/internal/cipher/sessionpath",\n        "//packages/envoy/internal/cipher/settingsfields",\n        "//packages/envoy/internal/fold",\n'))
put(L+'settings.go','''package envoylogin

import (
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
)

const (
	modeSetting            = "ENVOY_LOGIN_MODE"
	cipherURLSetting       = "ENVOY_LOGIN_CIPHER_URL"
	cipherTokenFileSetting = "ENVOY_LOGIN_CIPHER_TOKEN_FILE"
	databaseIDSetting      = "ENVOY_LOGIN_DATABASE_ID"
	hubKeysSetting         = "ENVOY_LOGIN_HUB_KEYS"
	metricsListenSetting   = "ENVOY_LOGIN_METRICS_LISTEN_ADDR"

	judgeMode            = "judge"
	answerMode           = "answer"
	defaultMetricsListen = "127.0.0.1:13392"
)

// Settings are what the program is started with.
type Settings struct {
	// Login is what the program reads of the settings that it shares with the broker.
	Login             config.NATSLogin
	CipherURL         string
	CipherTokenFile   string
	DatabaseID        string
	HubKeys           HubKeys
	MetricsListenAddr string
}

// HubKeys are the public keys of the login in the hub's file.
type HubKeys struct{ User, Issuer, XKey string }

// Load reads the program's settings. Each error names the setting that it is about.
func Load(getenv func(string) string) (Settings, error) {
	switch mode := trimmed(getenv, modeSetting); mode {
	case judgeMode:
	case "":
		return Settings{}, fmt.Errorf("%s is not set: this release has %s alone, and a later one has %s", modeSetting, judgeMode, answerMode)
	case answerMode:
		return Settings{}, fmt.Errorf("%s is %s, which a later release has: this one has %s alone", modeSetting, answerMode, judgeMode)
	default:
		return Settings{}, fmt.Errorf("%s must be %s, got %q", modeSetting, judgeMode, mode)
	}
	settings := Settings{MetricsListenAddr: trimmed(getenv, metricsListenSetting)}
	for _, needed := range []struct {
		setting string
		value   *string
	}{
		{cipherURLSetting, &settings.CipherURL},
		{cipherTokenFileSetting, &settings.CipherTokenFile},
		{databaseIDSetting, &settings.DatabaseID},
	} {
		if *needed.value = trimmed(getenv, needed.setting); *needed.value == "" {
			return Settings{}, notSet(needed.setting)
		}
	}
	if address, err := url.Parse(settings.CipherURL); err != nil || address.Host == "" || address.Scheme != "http" && address.Scheme != "https" {
		return Settings{}, fmt.Errorf("%s must be an http or https URL with a host", cipherURLSetting)
	}
	if id, err := uuid.Parse(settings.DatabaseID); err != nil || id.String() != settings.DatabaseID {
		return Settings{}, fmt.Errorf("%s must be the id that the broker logs of the NATS login's database at its start, got %q", databaseIDSetting, settings.DatabaseID)
	}
	var err error
	if settings.HubKeys, err = parseHubKeys(trimmed(getenv, hubKeysSetting)); err != nil {
		return Settings{}, err
	}
	if settings.MetricsListenAddr == "" {
		settings.MetricsListenAddr = defaultMetricsListen
	}
	if _, _, err := net.SplitHostPort(settings.MetricsListenAddr); err != nil {
		return Settings{}, fmt.Errorf("%s must be <address>:<port>: %w", metricsListenSetting, err)
	}
	if settings.Login, err = config.LoadNATSLogin(getenv); err != nil {
		return Settings{}, err
	}
	if err := natslogin.RefuseSettings(settings.Login.NATS.SessionPaths); err != nil {
		return Settings{}, err
	}
	return settings, nil
}

func trimmed(getenv func(string) string, setting string) string { return strings.TrimSpace(getenv(setting)) }

func notSet(setting string) error { return fmt.Errorf("%s is not set", setting) }

func parseHubKeys(value string) (HubKeys, error) {
	if value == "" {
		return HubKeys{}, notSet(hubKeysSetting)
	}
	var keys HubKeys
	parts := []struct {
		name  string
		key   *string
		valid func(string) bool
	}{
		{"user", &keys.User, nkeys.IsValidPublicUserKey},
		{"issuer", &keys.Issuer, nkeys.IsValidPublicAccountKey},
		{"xkey", &keys.XKey, nkeys.IsValidPublicCurveKey},
	}
	fields := strings.Split(value, ",")
	for _, part := range parts {
		for _, field := range fields {
			if name, key, _ := strings.Cut(strings.TrimSpace(field), "="); name == part.name {
				*part.key = key
			}
		}
		if !part.valid(*part.key) || len(fields) != len(parts) {
			return HubKeys{}, fmt.Errorf("%s must be user=U...,issuer=A...,xkey=X..., the public keys of the login in the hub's file, each once: its %s is no such key, or it has another number of them", hubKeysSetting, part.name)
		}
	}
	return keys, nil
}
''')
put(L+'program.go','''package envoylogin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/metrics"
)

const programName = "envoy-login"

// Run is the program from its settings to the end of ctx. Its error is why it cannot go on.
func Run(ctx context.Context, settings Settings, log *slog.Logger) error {
	listener, err := net.Listen("tcp", settings.MetricsListenAddr)
	if err != nil {
		return fmt.Errorf("%s: %w", metricsListenSetting, err)
	}
	registry := metrics.New()
	options := loginOptions(settings, registry, log)
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", registry.Handler())
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	defer server.Close()
	failed := make(chan error, 1)
	go func() {
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			failed <- fmt.Errorf("serve %s: %w", metricsListenSetting, err)
		}
	}()
	log.Info("envoy-login: started", "metrics", listener.Addr().String(), "servers", strings.Join(options.NATS.URLs, ","))
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
		return nil
	}
}

// loginOptions is what the program's login is opened with.
func loginOptions(settings Settings, registry *metrics.Registry, log *slog.Logger) natslogin.Options {
	return natslogin.Options{NATS: settings.Login.NATS, Registry: registry, Log: log, Program: programName}
}
''')
edit(L+'BUILD.bazel',('    srcs = ["migrate.go"],\n','    srcs = [\n        "migrate.go",\n        "program.go",\n        "settings.go",\n    ],\n'),
('''        "//packages/envoy/internal/cipher/natslogin",
    ],
''','''        "//packages/envoy/internal/cipher/natslogin",
        "//packages/envoy/internal/metrics",
        "@com_github_google_uuid//:uuid",
        "@com_github_nats_io_nkeys//:nkeys",
    ],
'''))
edit(M+'main.go',
('''// Command envoy-login is the login of the NATS hub as a program of its own (internal/envoylogin). This release has its
// command migrate alone.
''','''// Command envoy-login is the login of the NATS hub as a program of its own (internal/envoylogin). This release judges
// beside the broker and answers nobody. Its command migrate makes the login's tables.
'''),
('''		logger.Error("envoy-login: this release has the command " + migrateCommand + " alone, and none was given")
		return 1
	}
''','''		return login(ctx, getenv, logger)
	}
'''),
('''func usage(w''','''func login(ctx context.Context, getenv func(string) string, logger *slog.Logger) int {
	settings, err := envoylogin.Load(getenv)
	if err != nil {
		logger.Error("envoy-login: its settings are refused", "error", err)
		return 1
	}
	if err := envoylogin.Run(ctx, settings, logger); err != nil {
		logger.Error("envoy-login: it cannot go on", "error", err)
		return 1
	}
	return 0
}

func usage(w'''),
('''	fmt.Fprintf(w, `usage: %s %s

Make the tables''','''	fmt.Fprintf(w, `usage: %[1]s
       %[1]s %[2]s

Without a command it decides each sign-in at the NATS hub beside the broker, logs what it would have answered, and answers nobody.
The section on envoy-login in the broker's guide (docs/site/src/content/docs/broker/operate.md) lists its settings.

With %[2]s it makes the tables'''),
('in the database of %s, and print that database','in the database of %[3]s, and prints that database'),
)
edit(M+'main_test.go',('"no command":            {nil, 1, "the command migrate alone"}','"no settings":           {nil, 1, "ENVOY_LOGIN_MODE"}'))
