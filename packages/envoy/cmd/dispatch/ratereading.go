package main

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

const rateReadingCaller = "rate_reading"
const rateInstallationsListed = "dispatch: listed GitHub App installations for rate readings"

func startGitHubReplyReadings(ctx context.Context, client *githubapp.Client, counter *githubrate.Counter, log *slog.Logger, scopes *githubRateScopes) {
	process, err := os.Hostname()
	if err != nil {
		log.Warn("dispatch: the GitHub rate reading names no process: the host name could not be read", "error", err)
	}
	listing := &githubReplyInstallations{
		ctx: githubrate.WithCaller(ctx, rateReadingCaller), client: client, log: log, process: process, scopes: scopes,
		listing: true, loggedSuspended: map[string]struct{}{},
	}
	readings := &githubrate.ReplyReadings{
		Counter: counter, Log: log, Program: "dispatch", Process: process,
		Identify: listing.identify, Unlisted: listing.unlisted,
	}
	client.OnInstallationsListed(listing.listed)
	readings.Start()
	listing.list()
}

type githubReplyInstallations struct {
	ctx     context.Context
	client  *githubapp.Client
	log     *slog.Logger
	process string
	scopes  *githubRateScopes

	mu            sync.Mutex
	installations map[string]*githubrate.ReadingIdentity
	listing       bool
	nextList      time.Time

	appID           int64
	appSlug         string
	loggedSuspended map[string]struct{}
}

func (r *githubReplyInstallations) identify(installation string) (githubrate.ReadingIdentity, bool) {
	r.mu.Lock()
	identity := r.installations[installation]
	r.mu.Unlock()
	if identity == nil {
		return githubrate.ReadingIdentity{}, false
	}
	return *identity, true
}

// unlisted lists the App's installations again for a reply from an installation the last list did
// not name, unless this client listed them, for any caller, within the last ten minutes.
func (r *githubReplyInstallations) unlisted(installation string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, listed := r.installations[installation]; listed || r.listing || r.ctx.Err() != nil || time.Now().Before(r.nextList) || r.client.ListedRecently() {
		return
	}
	app := r.scopes.installationApp(installation)
	primaryApp := cmp.Or(r.appID, r.client.AppID())
	if app > 0 && primaryApp > 0 && app != primaryApp {
		return
	}
	r.listing = true
	go r.list()
}

// list lists the App's installations through the client's list cache, which a token mint whose
// grant aged out lists through too, so the two share one request.
func (r *githubReplyInstallations) list() {
	defer func() {
		r.mu.Lock()
		r.nextList = time.Now().Add(githubrate.Interval)
		r.listing = false
		r.mu.Unlock()
	}()
	installations, err := r.client.ListInstallations(r.ctx)
	if r.ctx.Err() != nil {
		return
	}
	r.app(installations)
	if r.ctx.Err() != nil {
		return
	}
	if err != nil {
		r.listError(0, "list the App's installations: "+err.Error())
		return
	}
	r.listed(installations)
	live := 0
	for _, installation := range installations {
		if installation.Live() {
			live++
		}
	}
	r.log.Info(rateInstallationsListed, "app_id", readingAppID(r.appID), "installations", len(installations))
	switch {
	case len(installations) == 0:
		r.listError(0, "GET /app/installations listed no installation of the App")
	case live == 0:
		r.listError(len(installations), fmt.Sprintf("GET /app/installations listed only suspended installations (%d total)", len(installations)))
	}
}

// listed names the installations of a list of the App's installations, the readings' own list or
// a token mint's.
func (r *githubReplyInstallations) listed(installations []githubapp.Installation) {
	r.mu.Lock()
	defer r.mu.Unlock()
	identities := make(map[string]*githubrate.ReadingIdentity, len(installations))
	for _, installation := range installations {
		id := strconv.FormatInt(installation.ID, 10)
		if !installation.Live() {
			identities[id] = nil
			if _, logged := r.loggedSuspended[id]; !logged {
				r.loggedSuspended[id] = struct{}{}
				r.log.Info("dispatch: skipped a suspended GitHub App installation", "installation_id", id, "owner", installation.AccountLogin)
			}
			continue
		}
		identities[id] = &githubrate.ReadingIdentity{
			AppID: readingAppID(cmp.Or(installation.AppID, r.appID)), AppSlug: cmp.Or(installation.AppSlug, r.appSlug),
			Owner: installation.AccountLogin, Installations: len(installations), Permissions: installation.Granted,
		}
	}
	r.scopes.listed(installations, r.appID)
	r.installations = identities
}

func (r *githubReplyInstallations) app(installations []githubapp.Installation) {
	appID, appSlug := r.appID, r.appSlug
	for _, installation := range installations {
		appID = cmp.Or(installation.AppID, appID)
		appSlug = cmp.Or(installation.AppSlug, appSlug)
	}
	if appID == 0 || appSlug == "" {
		id, slug, err := r.client.AppIdentity(r.ctx)
		if err != nil {
			r.log.Warn("dispatch: the GitHub rate reading names the App by what its installation list named: GET /app failed", "error", err)
		} else {
			appID = cmp.Or(appID, id)
			appSlug = cmp.Or(appSlug, slug)
		}
	}
	r.mu.Lock()
	r.appID, r.appSlug = appID, appSlug
	r.mu.Unlock()
}

func (r *githubReplyInstallations) listError(installations int, refusal string) {
	githubrate.Write(r.log, githubrate.Reading{
		Program: "dispatch", Process: r.process, AppID: readingAppID(r.appID), AppSlug: r.appSlug,
		Installations: installations, AppJWT: r.client.AppJWTCalls(), Error: refusal,
	})
}

func readingAppID(id int64) string {
	if id == 0 {
		return ""
	}
	return strconv.FormatInt(id, 10)
}
