package daemon

import (
	"context"
	"errors"
	"net/http"
	"os"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/privacy"
)

type outputPrivacyKey struct{}
type outputPrivacyBoot struct {
	project   string
	url       string
	tokenFile string
	broker    bool
	gate      *privacy.Gate
}

// StartOutputPrivacy starts the child's one privacy poller before config.Load runs an App key
// command. Those commands stream stderr live, so starting only inside Run can wedge first boot
// before the migration exists. Validation runs no key command; only the Dispatch bearer (where
// configured) is read here. Run adopts this same gate, transport and token cache, never a second
// poller, and still completes a Fresh read before opening its record database.
func StartOutputPrivacy(ctx context.Context, cfg config.Config, release string) (context.Context, func(), error) {
	if cfg.DispatchURL == "" {
		return ctx, func() {}, nil
	}
	bearer := ""
	if !cfg.DispatchTokenBroker {
		var err error
		bearer, err = config.ReadSecretPointer("dispatch_token_file", cfg.DispatchTokenFile)
		if err != nil {
			return ctx, func() {}, err
		}
	}
	transport, err := privacyCredential(cfg, bearer, os.Getenv)
	if err != nil {
		return ctx, func() {}, err
	}
	polling, cancel := context.WithCancel(ctx)
	gate := startPrivacyGate(polling, cfg, transport, release, privacy.Options{OnRead: privacy.ReadObserver(ctx)})
	ctx = context.WithValue(ctx, outputPrivacyKey{}, outputPrivacyBoot{project: cfg.Project, url: cfg.DispatchURL, tokenFile: cfg.DispatchTokenFile, broker: cfg.DispatchTokenBroker, gate: gate})
	return ctx, cancel, nil
}

func startPrivacyGate(ctx context.Context, cfg config.Config, transport http.RoundTripper, release string, options privacy.Options) *privacy.Gate {
	gate := privacy.New(cfg.Project, daemonDispatchClient(cfg, transport, release, nil), options)
	privacy.AttachOutputControl(ctx, gate)
	go gate.Run(ctx)
	return gate
}

func outputPrivacyFromContext(ctx context.Context, cfg config.Config) (*privacy.Gate, error) {
	boot, ok := ctx.Value(outputPrivacyKey{}).(outputPrivacyBoot)
	if !ok {
		return nil, nil
	}
	if cfg.Project != boot.project || cfg.DispatchURL != boot.url || cfg.DispatchTokenFile != boot.tokenFile || cfg.DispatchTokenBroker != boot.broker {
		return nil, errors.New("privacy configuration changed while daemon startup resolved its key commands")
	}
	return boot.gate, nil
}
