import sys; sys.path.insert(0,'/legion/scratch/tmp/impl/judge-prog/tools')
from lib import *
N='packages/envoy/internal/cipher/natslogin/'; L='packages/envoy/internal/envoylogin/'
edit(N+'sets.go',('''// Holds is true while''','''// JudgeReady is nil while the judge sees each sign-in at today's servers, and else why it does not.
func (s *Sets) JudgeReady() error {
	service := s.today.Load()
	if service == nil {
		return natscallout.ErrJudgePending
	}
	return service.JudgeReady()
}

// Holds is true while'''))
put(L+'introspect.go','''package envoylogin

import (
	"context"

	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// introspect asks the broker about a token, and counts that as the broker counts its own read of one.
func introspect(reader *ciphertoken.LoginReader, metrics *natscallout.Metrics) func(context.Context, string) (oauthwire.Introspection, error) {
	return func(ctx context.Context, token string) (oauthwire.Introspection, error) {
		reading := metrics.Reading(ctx, natscallout.ReadToken)
		answer, _, err := reader.Read(ctx, token)
		reading(natscallout.ReadOK, err)
		return answer, err
	}
}
''')
put(L+'looks.go','''package envoylogin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	lookLimit = 5 * time.Second
	// noToken is what look 2 asks the broker about: no token is this word, and the answer names the database all the same.
	noToken = "envoy-login"
)

var (
	errDatabaseUnread       = errors.New("the id of the login's database is not read yet")
	errOtherDatabase        = errors.New("the login's database is not the one of " + databaseIDSetting)
	errBrokersOtherDatabase = errors.New("the broker has another database for the login than " + databaseIDSetting + " says")
	errBrokerNamesNone      = errors.New("the broker names no database for the login: it has not read its id yet, or has none")
	errOtherKeys            = errors.New("the hub's file has other keys than this program")
)

// look is one check that has to pass before the program joins the hub's login.
type look struct {
	number int
	check  func(context.Context) error
	passed atomic.Bool
}

// lookFailed is why a look did not pass.
type lookFailed struct {
	number int
	cause  error
}

func (f *lookFailed) Error() string { return fmt.Sprintf("look %d: %v", f.number, f.cause) }

func (f *lookFailed) Unwrap() error { return f.cause }

// databaseLook finds out whether the program, its setting and the broker mean one database.
func databaseLook(want string, own func() string, broker *ciphertoken.LoginReader, clock clock.Clock) *look {
	return &look{number: 2, check: func(ctx context.Context) error {
		switch id := own(); id {
		case want:
		case "":
			return errDatabaseUnread
		default:
			return fmt.Errorf("%w: it is %s", errOtherDatabase, id)
		}
		asking, cancel := clock.WithTimeout(ctx, lookLimit)
		defer cancel()
		switch _, id, err := broker.Read(asking, noToken); {
		case err != nil:
			return err
		case id == "":
			return errBrokerNamesNone
		case id != want:
			return fmt.Errorf("%w: it has %s", errBrokersOtherDatabase, id)
		}
		return nil
	}}
}

// keysLook finds out whether the hub's file has the keys whose seeds the program reads.
func keysLook(want HubKeys, files config.NATSCallout) *look {
	return &look{number: 3, check: func(context.Context) error {
		var others []string
		for _, key := range []struct {
			setting, file string
			kind          nkeys.PrefixByte
			want          string
		}{
			{"BROKER_NATS_SEED_FILE", files.SeedFile, nkeys.PrefixByteUser, want.User},
			{"BROKER_NATS_ISSUER_SEED_FILE", files.IssuerSeedFile, nkeys.PrefixByteAccount, want.Issuer},
			{"BROKER_NATS_XKEY_SEED_FILE", files.XKeySeedFile, nkeys.PrefixByteCurve, want.XKey},
		} {
			pair, err := config.ReadSeedFile(key.setting, key.file, key.kind)
			if err != nil {
				return err
			}
			public, err := pair.PublicKey()
			if err != nil {
				return fmt.Errorf("%s: %w", key.setting, err)
			}
			if public != key.want {
				others = append(others, key.setting+" has the seed of "+public)
			}
		}
		if len(others) > 0 {
			return fmt.Errorf("%w: %s, which %s does not name", errOtherKeys, strings.Join(others, ", "), hubKeysSetting)
		}
		return nil
	}}
}

func watchLooks(registry *metrics.Registry, looks []*look) {
	registry.NewGaugeSetFunc("envoy_login_look_failed", "1 while a look of envoy-login before it joins the hub's login has not passed, and 0 once it has, by look.", func() []metrics.GaugeSample {
		var samples []metrics.GaugeSample
		for _, look := range looks {
			sample := metrics.GaugeSample{Labels: [][2]string{{"look", strconv.Itoa(look.number)}}, Value: 1}
			if look.passed.Load() {
				sample.Value = 0
			}
			samples = append(samples, sample)
		}
		return samples
	})
}

// pass makes looks until all pass at one time, and tells health why they do not. Its error is the end of ctx.
func pass(ctx context.Context, looks []*look, health *health, clock clock.Clock, log *slog.Logger) error {
	said := make(map[int]string)
	for {
		var failed []error
		for _, look := range looks {
			cause := look.check(ctx)
			look.passed.Store(cause == nil)
			if cause == nil {
				continue
			}
			failed = append(failed, &lookFailed{look.number, cause})
			if why := cause.Error(); why != said[look.number] && ctx.Err() == nil {
				log.Error("envoy-login: a look failed, and the program stays out of the hub's login until it passes", "look", look.number, "error", why)
				said[look.number] = why
			}
		}
		health.waitFor(errors.Join(failed...))
		if len(failed) == 0 {
			return nil
		}
		if err := clock.Sleep(ctx, retryEvery); err != nil {
			return err
		}
	}
}
''')
put(L+'health.go','''package envoylogin

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/metrics"
)

var errStarting = errors.New("the program is starting")

// health is why the program is not ready: what its start waits for, or why the judge sees no sign-in.
type health struct {
	sets  *natslogin.Sets
	waits atomic.Pointer[error]
}

func newHealth(sets *natslogin.Sets) *health {
	h := &health{sets: sets}
	h.waitFor(errStarting)
	return h
}

// waitFor is what the start waits for from now on, nil once it waits for nothing.
func (h *health) waitFor(err error) { h.waits.Store(&err) }

func (h *health) ready() error {
	if err := *h.waits.Load(); err != nil {
		return err
	}
	return h.sets.JudgeReady()
}

// routes are GET /metrics, GET /livez (natscallout.Livez) and GET /readyz, which is 200 while the program is ready and
// else 503 with why not, in one line.
func routes(registry *metrics.Registry, health *health) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", registry.Handler())
	mux.Handle("GET /livez", natscallout.Livez(health.sets.Running))
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if err := health.ready(); err != nil {
			http.Error(w, strings.ReplaceAll(err.Error(), "\\n", "; "), http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ready")
	})
	return mux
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

	"github.com/sjawhar/envoy/clock"
	identityboot "github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	programName = "envoy-login"
	retryEvery  = 10 * time.Second
)

// Run is the program from its settings to the end of ctx. Its error is why it cannot go on.
func Run(ctx context.Context, settings Settings, log *slog.Logger) error {
	running, end := context.WithCancelCause(ctx)
	defer end(nil)
	err := run(running, settings, log, end)
	if ctx.Err() != nil {
		return nil
	}
	if cause := context.Cause(running); cause != nil {
		return cause
	}
	return err
}

func run(ctx context.Context, settings Settings, log *slog.Logger, failed func(error)) error {
	clk, registry, sets := clock.Real(), metrics.New(), &natslogin.Sets{}
	health := newHealth(sets)
	server, err := serve(settings.MetricsListenAddr, routes(registry, health), failed)
	if err != nil {
		return err
	}
	defer server.Close()
	log.Info("envoy-login: started", "servers", strings.Join(settings.Login.NATS.URLs, ","))

	login, err := natslogin.OpenToJudge(ctx, loginOptions(settings, registry, log))
	if err != nil {
		return err
	}
	defer login.Close()
	defer sets.Close()
	broker, err := ciphertoken.NewLoginReader(settings.CipherURL, ciphertoken.NewAccountToken(cipherTokenFileSetting, settings.CipherTokenFile), nil, clk)
	if err != nil {
		return err
	}
	looks := []*look{databaseLook(settings.DatabaseID, login.Database.KnownID, broker, clk), keysLook(settings.HubKeys, settings.Login.NATS)}
	watchLooks(registry, looks)

	if err := login.Database.Start(ctx); err != nil {
		return err
	}
	identities, err := openIdentities(ctx, settings.Login.Identity, health, clk, log)
	if err != nil {
		return err
	}
	if err := pass(ctx, looks, health, clk, log); err != nil {
		return err
	}
	if err := sets.Start(ctx, login, login.Deps(identities, introspect(broker, login.Metrics)), func() {}, failed); err != nil {
		return err
	}
	<-ctx.Done()
	return nil
}

// loginOptions is what the program's login is opened with.
func loginOptions(settings Settings, registry *metrics.Registry, log *slog.Logger) natslogin.Options {
	return natslogin.Options{NATS: settings.Login.NATS, Registry: registry, Log: log, Program: programName}
}

// openIdentities asks for the keys of the platforms until it has them: their outage ends no program, which would only
// start again. Its error is the end of ctx.
func openIdentities(ctx context.Context, settings identityboot.Settings, health *health, clock clock.Clock, log *slog.Logger) (identityboot.Boot, error) {
	said := ""
	for {
		identities, err := identityboot.Open(ctx, settings, identityboot.KeysOf(nil))
		if err == nil {
			return identities, nil
		}
		health.waitFor(fmt.Errorf("the keys of the platforms that sign the services' tokens: %w", err))
		if why := err.Error(); why != said && ctx.Err() == nil {
			log.Error("envoy-login: the keys of the platforms that sign the services' tokens cannot be read, and the program stays out of the hub's login until they can", "error", why)
			said = why
		}
		if err := clock.Sleep(ctx, retryEvery); err != nil {
			return identityboot.Boot{}, err
		}
	}
}

func serve(address string, routes http.Handler, failed func(error)) (*http.Server, error) {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", metricsListenSetting, err)
	}
	server := &http.Server{Handler: routes, ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: time.Minute}
	go func() {
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			failed(fmt.Errorf("serve %s: %w", metricsListenSetting, err))
		}
	}()
	return server, nil
}
''')
