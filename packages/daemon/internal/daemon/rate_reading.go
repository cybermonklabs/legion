package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/githubrate/quotametrics"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/tlstimeout"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

const (
	callerPullRequestReads  = "pull_request_reads"
	callerOutbox            = "outbox"
	callerDefaultBranch     = "default_branch"
	callerRoleFile          = "role_file"
	callerRepositoryRefresh = "repository_refresh"
	callerAppLogins         = "app_logins"
	callerAppKeyProof       = "app_key_proof"
	callerIntakePrepare     = "intake_prepare"
	callerBootRename        = "boot_rename"
	callerRateReading       = "rate_reading"
)

const rateReadBound = 30 * time.Second

const rateReadingKeyless = "github rate reading: the App is on token_command and holds no key to list its installations under, so it is not read"

const rateReadingStarts = "github rate reading: watching replies from listed GitHub App installations"

var tlsTimeouts = &tlstimeout.Recorder{Client: "legion", Stderr: os.Stderr, Start: procgroup.NoReaper}

var clientBase http.RoundTripper = http.DefaultTransport

func countingTokens(apps config.GitHubApps, githubAPI string, released func(context.Context, []appauth.Release), log *slog.Logger) (*appauth.Manager, *githubrate.Counter) {
	counter := githubrate.NewCounter()
	githubrest.SetTransport(counter.Transport(githubrest.APIRoot(githubAPI), tlstimeout.Transport(clientBase, tlsTimeouts)))
	tokens := appauth.New(apps, appauth.Options{BaseURL: githubAPI, Log: log, HTTPClient: githubrest.HTTPClient(), Counter: counter, Released: released})
	return tokens, counter
}

const gitHubQuotaListenAddrVariable = "LEGION_GITHUB_QUOTA_METRICS_LISTEN_ADDR"

type gitHubQuotaListener struct {
	listener net.Listener
	server   http.Server
}

func listenGitHubQuota(listen func(network, address string) (net.Listener, error), address string) (*gitHubQuotaListener, error) {
	if listen == nil {
		listen = net.Listen
	}
	listener, err := listen("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("%s: listen on %s: %w", gitHubQuotaListenAddrVariable, address, err)
	}
	return &gitHubQuotaListener{
		listener: listener,
		server: http.Server{
			ReadHeaderTimeout: 2 * time.Second,
			ReadTimeout:       5 * time.Second,
			WriteTimeout:      5 * time.Second,
			IdleTimeout:       15 * time.Second,
		},
	}, nil
}

func (q *gitHubQuotaListener) observe(counter *githubrate.Counter) {
	q.server.Handler = quotametrics.Handler(counter.EnableQuotaObservation())
}

func (q *gitHubQuotaListener) close() {
	_ = q.server.Close()
	_ = q.listener.Close()
}

type rateApps interface {
	ListInstallations(context.Context, appauth.AppRole) (appauth.AppInstallations, error)
}

type rateApp struct {
	role appauth.AppRole
	id   string
}

type rateListedInstallation struct {
	identity  githubrate.ReadingIdentity
	suspended bool
}

type rateListing struct {
	scopes        []githubrateevents.Scope
	installations map[string]rateListedInstallation
	refreshAt     time.Time
}

type rateReader struct {
	apps              rateApps
	counter           *githubrate.Counter
	readable, keyless []rateApp
	project, process  string
	log               *slog.Logger
	now               func() time.Time
	listed            atomic.Pointer[rateListing]
	releasedApps      sync.Map
}

func newRateReader(apps rateApps, counter *githubrate.Counter, configured config.GitHubApps, project string, log *slog.Logger) *rateReader {
	process, err := os.Hostname()
	if err != nil {
		log.Warn("github rate reading: the host's name cannot be read, so each line names no process", "error", err)
	}
	r := &rateReader{apps: apps, counter: counter, project: project, process: process, log: log, now: time.Now}
	byRole := map[appauth.AppRole]config.GitHubApp{appauth.Implement: configured.Implement, appauth.Review: configured.Review}
	seen := map[string]bool{}
	for _, role := range appauth.Roles {
		if app := byRole[role]; app.TokenCommand == "" && !seen[app.AppID] {
			seen[app.AppID] = true
			r.readable = append(r.readable, rateApp{role: role, id: app.AppID})
		}
	}
	for _, role := range appauth.Roles {
		if app := byRole[role]; app.TokenCommand != "" && app.AppOperationsURL != "" && !seen[app.AppID] {
			seen[app.AppID] = true
			r.readable = append(r.readable, rateApp{role: role, id: app.AppID})
		}
	}
	for _, role := range appauth.Roles {
		if app := byRole[role]; app.TokenCommand != "" && !seen[app.AppID] {
			seen[app.AppID] = true
			r.keyless = append(r.keyless, rateApp{role: role, id: app.AppID})
		}
	}
	return r
}

func countingRateReader(apps config.GitHubApps, githubAPI, project string, released func(context.Context, []appauth.Release), log *slog.Logger) (*appauth.Manager, *rateReader) {
	reader := newRateReader(nil, nil, apps, project, log)
	tokens, counter := countingTokens(apps, githubAPI, func(ctx context.Context, releases []appauth.Release) {
		for _, release := range releases {
			reader.releasedApps.Store(release.Installation, release.AppID)
		}
		if released != nil {
			released(ctx, releases)
		}
	}, log)
	reader.apps, reader.counter = tokens, counter
	return tokens, reader
}

func (r *rateReader) start(ctx context.Context) {
	for _, app := range r.keyless {
		r.log.Info(rateReadingKeyless, "app", app.role, "app_id", app.id)
	}
	if len(r.readable) == 0 {
		return
	}
	ids := make([]string, 0, len(r.readable))
	readable := make(map[string]bool, len(r.readable))
	for _, app := range r.readable {
		ids = append(ids, app.id)
		readable[strings.TrimSpace(app.id)] = true
	}
	refresh := make(chan *rateListing, 1)
	readings := githubrate.ReplyReadings{
		Counter: r.counter, Log: r.log, Program: "daemon", Process: r.process, Project: r.project,
		Identify: func(id string) (githubrate.ReadingIdentity, bool) {
			if listed := r.listed.Load(); listed != nil {
				installation, ok := listed.installations[id]
				return installation.identity, ok && !installation.suspended
			}
			return githubrate.ReadingIdentity{}, false
		},
		Unlisted: func(id string) {
			listed := r.listed.Load()
			if listed == nil || r.now().Before(listed.refreshAt) {
				return
			}
			if _, known := listed.installations[id]; known {
				return
			}
			if app, known := r.releasedApps.Load(id); known && !readable[app.(string)] {
				return
			}
			select {
			case refresh <- listed:
			default:
			}
		},
	}
	readings.Start()
	defer r.counter.OnReply(nil)

	apps := make(map[string]appauth.AppInstallations, len(r.readable))
	r.list(ctx, apps)
	if ctx.Err() == nil {
		r.log.Info(rateReadingStarts, "app_ids", ids)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case requested := <-refresh:
			if requested == r.listed.Load() {
				r.list(ctx, apps)
			}
		}
	}
}

func (r *rateReader) list(ctx context.Context, apps map[string]appauth.AppInstallations) {
	ctx = githubrate.WithCaller(ctx, callerRateReading)
	for _, app := range r.readable {
		if ctx.Err() != nil {
			return
		}
		read, cancel := context.WithTimeout(ctx, rateReadBound)
		listed, err := r.apps.ListInstallations(read, app.role)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			r.refusedList(app, apps[app.id].Slug, err)
			continue
		}
		apps[app.id] = listed
		if len(listed.Installations) == 0 {
			r.write(githubrate.Reading{AppID: app.id, AppSlug: listed.Slug, Error: "GET /app/installations listed no installation of the App"})
		}
		for _, installation := range listed.Installations {
			if installation.Suspended {
				r.write(githubrate.Reading{
					AppID: app.id, AppSlug: listed.Slug, Owner: installation.Owner, InstallationID: installation.ID,
					Installations: len(listed.Installations), Permissions: installation.Permissions,
					Error: "GitHub lists the installation as suspended, and mints no token of a suspended installation",
				})
			}
		}
	}
	r.keepListed(apps)
}

func (r *rateReader) keepListed(apps map[string]appauth.AppInstallations) {
	listing := &rateListing{installations: map[string]rateListedInstallation{}}
	for _, app := range slices.Sorted(maps.Keys(apps)) {
		listed := apps[app]
		appID, appErr := strconv.ParseInt(app, 10, 64)
		owners := make(map[string]string, len(listed.Installations))
		for _, installation := range listed.Installations {
			listing.installations[installation.ID] = rateListedInstallation{
				identity: githubrate.ReadingIdentity{
					AppID: app, AppSlug: listed.Slug, Owner: installation.Owner,
					Installations: len(listed.Installations), Permissions: installation.Permissions,
				},
				suspended: installation.Suspended,
			}
			owners[installation.ID] = installation.Owner
		}
		if appErr != nil {
			continue
		}
		for _, id := range slices.Sorted(maps.Keys(owners)) {
			if installationID, err := strconv.ParseInt(id, 10, 64); err == nil {
				listing.scopes = append(listing.scopes, githubrateevents.InstallationScope(appID, installationID, owners[id]))
			}
		}
	}
	listing.refreshAt = r.now().Add(githubrate.Interval)
	r.listed.Store(listing)
}

func (r *rateReader) listedScopes() []githubrateevents.Scope {
	if listed := r.listed.Load(); listed != nil {
		return listed.scopes
	}
	return nil
}

func (r *rateReader) refusedList(app rateApp, slug string, err error) {
	r.write(githubrate.Reading{AppID: app.id, AppSlug: slug, Error: fmt.Sprintf("list the %s App's installations: %v", app.role, err)})
}

func (r *rateReader) write(reading githubrate.Reading) {
	reading.Program, reading.Process, reading.Project = "daemon", r.process, r.project
	githubrate.Write(r.log, reading)
}
