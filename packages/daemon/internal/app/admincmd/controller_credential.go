package admincmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
)

const controllerGitHubRefreshInterval = time.Minute

var controllerGitHubRefreshTicks = func(every time.Duration) (<-chan time.Time, func()) {
	tick := time.NewTicker(every)
	return tick.C, tick.Stop
}

type controllerCredentialFailure struct {
	code    string
	message string
}

func (f *controllerCredentialFailure) Error() string { return f.message }

func controllerCredentialSuperseded(err error) bool {
	var failure *controllerCredentialFailure
	return errors.As(err, &failure) && (failure.code == "INVALID_CONTROLLER_CAPABILITY" || failure.code == "CONTROLLER_LAUNCHED")
}

func fetchControllerCredential(ctx context.Context, daemonURL, secret, defaultOwner string) (bundle ghconfig.Bundle, installed []string, err error) {
	const route = "/legion/v1/controller/github-credential"
	status, body, err := clicmd.Operator{Base: daemonURL}.Do(ctx, http.MethodPost, route, api.ControllerCredentialRequest{Secret: secret, Default: defaultOwner})
	if err != nil {
		return ghconfig.Bundle{}, nil, fmt.Errorf("could not reach the Legion daemon at %s: %v; is the port-forward running? (never falls back to another address)", redact.URL(daemonURL), err)
	}
	if status/100 != 2 {
		var failure api.Failure
		if json.Unmarshal(body, &failure) == nil && failure.Code != "" {
			return ghconfig.Bundle{}, nil, &controllerCredentialFailure{
				code:    failure.Code,
				message: fmt.Sprintf("%s%s: %s", daemonURL, route, failure.Error),
			}
		}
		return ghconfig.Bundle{}, nil, fmt.Errorf("%s%s: %s", daemonURL, route, clicmd.Refusal(status, body))
	}
	var answer api.ControllerCredentialResponse
	if err := json.Unmarshal(body, &answer); err != nil {
		return ghconfig.Bundle{}, nil, fmt.Errorf("%s%s answered with a body that is not JSON", daemonURL, route)
	}
	expiresAt, err := time.Parse(time.RFC3339Nano, answer.ExpiresAt)
	if err != nil {
		return ghconfig.Bundle{}, nil, fmt.Errorf("%s%s answered an expiry that is not RFC 3339: %w", daemonURL, route, err)
	}
	bundle = ghconfig.Bundle{Default: answer.Default, Dirs: make(map[string]ghconfig.Rendered, len(answer.Owners))}
	for owner, files := range answer.Owners {
		bundle.Dirs[owner] = ghconfig.Rendered{Hosts: files.Hosts, Config: files.Config, App: answer.App, ExpiresAt: expiresAt}
	}
	for _, pair := range answer.Renames {
		from, err := ghrepo.Parse("the repository a rename moved", pair.From)
		if err != nil {
			return ghconfig.Bundle{}, nil, fmt.Errorf("%s%s answered a rename that names no repository: %w", daemonURL, route, err)
		}
		to, err := ghrepo.Parse("the repository a rename moved it to", pair.To)
		if err != nil {
			return ghconfig.Bundle{}, nil, fmt.Errorf("%s%s answered a rename that names no repository: %w", daemonURL, route, err)
		}
		bundle.Pairs = append(bundle.Pairs, ghrepo.Rename{From: from, To: to})
	}
	if err := bundle.Validate(); err != nil {
		return ghconfig.Bundle{}, nil, fmt.Errorf("%s%s answered a credential that is no gh bundle: %w", daemonURL, route, err)
	}
	return bundle, answer.Installed, nil
}

func controllerGHDir(stateDir string) string { return filepath.Join(stateDir, "gh") }

func controllerReach(installed []string, bundle ghconfig.Bundle) []string {
	reach := make([]string, 0, len(installed))
	for _, owner := range installed {
		if _, held := bundle.Dirs[owner]; held {
			reach = append(reach, owner)
		}
	}
	return reach
}

func controllerStartGitHubCredential(ctx context.Context, daemonURL, secret, stateDir string, stderr io.Writer) (stop func(), defaultOwner string, reach []string, err error) {
	ghDir := controllerGHDir(stateDir)
	noop := func() {}
	bundle, installed, err := fetchControllerCredential(ctx, daemonURL, secret, "")
	if err != nil {
		var failure *controllerCredentialFailure
		if !errors.As(err, &failure) {
			return noop, "", nil, err
		}
		var line string
		switch failure.code {
		case "GITHUB_TOKEN_SOURCE_UNAVAILABLE":
			line = "[legion] the daemon has no GitHub App to act as; the controller's gh acts as nobody"
		case "GITHUB_OWNER_UNCONFIGURED":
			line = "[legion] the review App is installed on no account, so the controller has no GitHub owner; the controller's gh acts as nobody"
		default:
			return noop, "", nil, err
		}
		if err := ghconfig.EmptyBundle(ghDir, paneuser.Modes{}); err != nil {
			return noop, "", nil, fmt.Errorf("empty %s: %w", ghDir, err)
		}
		fmt.Fprintln(stderr, line)
		return noop, "", nil, nil
	}
	if _, err := ghconfig.WriteBundle(ghDir, bundle, paneuser.Modes{}); err != nil {
		return noop, "", nil, fmt.Errorf("write the controller's gh files: %w", err)
	}
	written := bundle.Dirs[bundle.Default]
	fmt.Fprintf(stderr, "[legion] the controller's gh acts as the %s App for owners %s (read-only) from %s; this process refreshes the tokens before they expire (%s)\n",
		written.App, strings.Join(bundle.DirNames(), ", "), ghDir, written.ExpiresAt.Format(time.RFC3339))
	stop, err = startControllerGitHubRefresh(daemonURL, secret, ghDir, bundle.Default, filepath.Join(stateDir, "github-credential.log"))
	if err != nil {
		return noop, "", nil, err
	}
	return stop, bundle.Default, controllerReach(installed, bundle), nil
}

func startControllerGitHubRefresh(daemonURL, secret, dir, defaultOwner, logPath string) (stop func(), err error) {
	logFile, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", logPath, err)
	}
	log := slog.New(slog.NewTextHandler(logFile, redact.HandlerOptions(nil)))
	loopCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer logFile.Close()
		ticks, stopTicks := controllerGitHubRefreshTicks(controllerGitHubRefreshInterval)
		defer stopTicks()
		for {
			select {
			case <-loopCtx.Done():
				return
			case <-ticks:
				if !refreshControllerGitHubCredential(loopCtx, daemonURL, secret, dir, defaultOwner, log) {
					return
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}, nil
}

func refreshControllerGitHubCredential(ctx context.Context, daemonURL, secret, dir, defaultOwner string, log *slog.Logger) bool {
	bundle, _, err := fetchControllerCredential(ctx, daemonURL, secret, defaultOwner)
	if err != nil {
		if controllerCredentialSuperseded(err) {
			log.Info("controller: github credential refresh stopped", "reason", err.Error())
			return false
		}
		log.Warn("controller: github credential refresh failed", "error", err.Error())
		return true
	}
	if bundle.Default != defaultOwner {
		log.Warn("controller: github credential refresh failed", "error",
			fmt.Sprintf("the credential's default owner %s is not the controller's %s", bundle.Default, defaultOwner))
		return true
	}
	changed, err := ghconfig.WriteBundle(dir, bundle, paneuser.Modes{})
	if err != nil {
		log.Warn("controller: github credential refresh failed", "error", err.Error())
		return true
	}
	if len(changed) > 0 {
		written := bundle.Dirs[defaultOwner]
		log.Info("controller: github credential refreshed", "app", written.App, "expiresAt", written.ExpiresAt, "owners", changed)
	}
	return true
}
