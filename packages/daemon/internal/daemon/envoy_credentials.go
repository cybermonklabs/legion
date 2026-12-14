package daemon

import (
	"errors"
	"log/slog"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
)

var (
	errEnvoyPlatformUnavailable = errors.New("envoy_daemon_token_file is unavailable")
	errEnvoyStateUnread         = errors.New("project state has not been read since startup")
)

// envoyCredential uses only the child's last successful answer. Gate.Last keeps that answer on
// a failed read; freshness gates new work elsewhere, not the credential of an existing call.
// With no Dispatch configured, even a gate supplied by a test must not change public behavior.
func (p *plan) envoyCredential(cfg config.Config, log *slog.Logger) notify.Credential {
	if cfg.DispatchURL == "" || p.privacy == nil {
		return nil
	}
	gate, shared := p.privacy, p.listener.bearer
	if p.secrets != nil {
		shared = p.secrets["ENVOY_TOKEN"]
	}
	file, project := cfg.EnvoyDaemonTokenFile, p.project
	var reported sync.Once
	return func(call notify.Call) (notify.Authentication, error) {
		state := gate.Last().Privacy.State
		private := state == dispatch.PrivacyClosing || state == dispatch.PrivacyPrivate
		if call == notify.DeleteCall {
			if file == "" && !private {
				return notify.Authentication{Bearer: shared, UseBaseTransport: true}, nil
			}
		} else if state == dispatch.PrivacyPublic {
			return notify.Authentication{Bearer: shared, UseBaseTransport: true}, nil
		} else if !private {
			if call == notify.PublishCall {
				return notify.Authentication{}, errEnvoyStateUnread
			}
			if file == "" {
				return notify.Authentication{Bearer: shared, UseBaseTransport: true}, nil
			}
		}
		token, err := notify.ReadDaemonToken(file)
		if err != nil {
			if call == notify.PublishCall {
				reported.Do(func() {
					if log != nil {
						log.Warn("listener publication held: the daemon platform credential is unavailable", "project", project, "state", state, "code", "ENVOY_DAEMON_TOKEN_UNAVAILABLE")
					}
				})
			}
			// A filesystem path or token is never part of a privacy hold's diagnostic.
			return notify.Authentication{}, errEnvoyPlatformUnavailable
		}
		return notify.Authentication{Bearer: token}, nil
	}
}

func (p *plan) envoyListenerCredential(cfg config.Config, log *slog.Logger) listenerCredential {
	credential := p.listener
	if p.secrets != nil {
		credential.bearer = p.secrets["ENVOY_TOKEN"]
	}
	credential.credential = p.envoyCredential(cfg, log)
	return credential
}

func (p *plan) envoyPublisher(cfg config.Config, log *slog.Logger) *notify.HTTPPublisher {
	return p.envoyListenerCredential(cfg, log).publisher(cfg.EnvoyURL).StopsAs(cfg.EnvoyDaemonTokenFile)
}
