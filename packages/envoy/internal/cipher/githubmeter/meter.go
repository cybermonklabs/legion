// Package githubmeter is cipherd's meter of its own GitHub calls: one githubrate.Counter for the
// process, which counts each call the process makes with an installation token it minted or read,
// by installation and consumer, and the content writes among them, and the github_rate_reading
// line, program cipherd, that the process logs for each installation whose tokens it mints or
// serves (githubrate.WriteCipherd).
//
// The minters register each token they mint or read (Register) and count each token request that
// may have reached GitHub (Minted); the airlock's transport to GitHub's API hosts and cipherd's own
// calls with an installation token, a minter's give-back among them, go out on Transport, the
// airlock's under each call's consumer and cipherd's under the consumer Cipherd. Every token the
// airlock puts into a request comes from one of those minters in the same process, and no table
// keeps a minted token, so the Counter knows every token the process sends.
//
// Run reads every githubrate.Interval and in the last minute before each reset its Counter holds
// (githubrate.Next), whichever the airlock's calls or its own readings taught it, until its context
// ends, the first SIGTERM's. A pass reads its sources (Options.Sources): it lists each App's
// installations with the App's JWT and reads GET /rate_limit, which GitHub does not charge, with a
// metadata: read token of the meter's own, and reads each github-installations secret's
// installations with their stored tokens. Each line carries GitHub's quota where the read answered,
// and in every case the process's own calls and writes, its token requests since its last line
// (mints) and the windows that ended since then (githubrate.Counter.Fill), so no call is lost at a
// reset, a failed read or a secondary hold. Each line names the process's incarnation, a random id
// the meter makes when it is made, its place among that incarnation's lines of the installation
// (seq, from 1) and whether it is the stop line (final), which BeginLast writes once the airlock has
// drained, so a reader tells a complete collection from one with a gap or no end.
//
// It imports neither secrets nor requests, which import it; it reads GitHub's limit headers and
// the GET /rate_limit body only through githubrate.
package githubmeter

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptrace"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/ownhttp"
	"github.com/sjawhar/envoy/internal/githubappjwt"
)

// Cipherd is the program every line of the meter names, and the consumer of cipherd's own calls
// with an installation token (githubrate.WithCaller), the give-back DELETE /installation/token and
// the meter's own reads among them.
const Cipherd = "cipherd"

const (
	// passBound is the stop pass's one bound of its own, which the listing and the token
	// requests are inside too: the stop line is written at most this long after its reads begin,
	// whatever GitHub does.
	passBound = 10 * time.Second
	// readBound bounds each pass's listing, token requests and quota reads, on a child of the
	// pass's context, so every read of the stop pass has ended inside passBound, and a periodic
	// pass whose GitHub does not answer still writes its lines.
	readBound = 9 * time.Second
	// tokenMargin is how long before its expires_at the meter stops reading with a token of its
	// own and mints another.
	tokenMargin = 5 * time.Minute
	// answerLimit caps what the meter reads of one answer: a page of 100 installations, a token
	// and the GET /rate_limit body are each a few KiB to a few hundred.
	answerLimit = 1 << 20
)

// metadataRead is the access_tokens body of the meter's own token, which reads GET /rate_limit
// and nothing else: metadata at read, which every installation holds.
var metadataRead = []byte(`{"permissions":{"metadata":"read"}}`)

// Options is what a Meter reads GitHub with.
type Options struct {
	// Base is GitHub's API root, and "" is https://api.github.com.
	Base string
	// Sources is what each pass reads, called at each pass: cipherd's github-app and
	// github-installations secrets with their values. Nil is none, so the meter's lines name only
	// the installations whose tokens it was told of (Register, Minted).
	Sources func(context.Context) (Sources, error)
	// Transport is what the meter's own calls go out on, under its Counter; nil is a transport of
	// the meter's own (ownhttp.NewTransport).
	Transport http.RoundTripper
	// Log is where the lines go, and nil is slog.Default().
	Log *slog.Logger
}

// Sources is what a pass reads: each github-app secret's App, whose installations it lists and
// mints its own token of, and each github-installations secret, whose stored tokens it reads with.
type Sources struct {
	Apps          []App
	Installations []InstallationsSecret
}

// App is a github-app secret's App: the id its JWT names as its issuer (the numeric App id or its
// client id, as the secret names it) and its private key.
type App struct {
	ID  string
	Key *rsa.PrivateKey
}

// InstallationsSecret is one github-installations secret: the installation tokens its minter
// stored.
type InstallationsSecret struct {
	Installations []StoredInstallation
}

// StoredInstallation is one installation token a github-installations secret stores: its account
// as the minter wrote it, the installation, the token and the permissions it holds. A stored token
// names no App.
type StoredInstallation struct {
	Account        string
	InstallationID int64
	Token          string
	Permissions    map[string]string
}

// Meter is one cipherd process's meter of its GitHub calls: its Counter, what it holds of each
// installation from line to line, and its incarnation. Its methods are safe for concurrent use.
// A nil Meter counts nothing: Register and Minted do nothing, and Transport answers its base.
type Meter struct {
	base        string
	sources     func(context.Context) (Sources, error)
	client      *http.Client
	log         *slog.Logger
	counter     *githubrate.Counter
	process     string
	incarnation string

	mu sync.Mutex
	// held is what the meter holds of each installation it has written a line of or been told
	// of, by installation id.
	held map[string]*held
	// listed is each installation the last answered listing of its source named, by
	// installation id, without its credentials: what a pass reads where its source cannot be read.
	listed map[string]target

	// stop ends Run once BeginLast is called (stopRun); stopped keeps a Run called after that from
	// starting, so runs, every Run that has not returned, takes no Add once BeginLast waits on it.
	stop    context.Context
	stopRun context.CancelFunc
	runMu   sync.Mutex
	stopped bool
	runs    sync.WaitGroup
	finish  func()
}

// held is what the meter holds of one installation from line to line: the App and the owner its
// minters named it by (Register), for a line no source names; whether the process minted or
// served a token of it (served), which gives it a line at every pass; its last seq; its token
// requests since its last line; the meter's own token of it; and the reset of each counter, core
// and GraphQL, that a line was written in the last minute before (lastMinute).
type held struct {
	appID, owner string
	served       bool
	seq, mints   int
	token        string
	expires      time.Time
	lastMinute   [2]time.Time
}

// New is a meter that reads GitHub as o says. Its incarnation is 32 hex digits of a random
// 128-bit id, made here, so a second process on the same machine, as a container restarted in the
// same pod, logs a collection of its own; its process is the host name.
func New(o Options) *Meter {
	log := cmp.Or(o.Log, slog.Default())
	process, err := os.Hostname()
	if err != nil {
		log.Warn("githubmeter: the meter's lines name no process: the host name could not be read", "error", err)
	}
	var id [16]byte
	// crypto/rand.Read never answers an error: it ends the program where it cannot read.
	_, _ = rand.Read(id[:])
	counter := githubrate.NewCounter()
	counter.KeepEndedWindows()
	transport := o.Transport
	if transport == nil {
		transport = ownhttp.NewTransport()
	}
	stop, stopRun := context.WithCancel(context.Background())
	return &Meter{
		base:        cmp.Or(strings.TrimSuffix(o.Base, "/"), "https://"+githubname.APIHost),
		sources:     o.Sources,
		client:      &http.Client{Transport: counter.Transport(transport)},
		log:         log,
		counter:     counter,
		process:     process,
		incarnation: hex.EncodeToString(id[:]),
		held:        map[string]*held{},
		listed:      map[string]target{},
		stop:        stop,
		stopRun:     stopRun,
	}
}

// Register says token is an installation token of installation, an installation of the App appID
// on owner, which the process minted or read: the calls made with it are counted under that
// installation, and the installation gets a line at every pass from then on, named by appID and
// owner where no source names it.
func (m *Meter) Register(token, installation, appID, owner string) {
	if m == nil || token == "" || installation == "" {
		return
	}
	m.counter.Register(token, installation)
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.heldOf(installation)
	h.served = true
	if appID != "" {
		h.appID = appID
	}
	if owner != "" {
		h.owner = owner
	}
}

// Minted counts one access_tokens request for installation that may have reached GitHub, which
// counts it against the App whatever it answered: the installation's next line carries it in
// mints.
func (m *Meter) Minted(installation string) {
	if m == nil || installation == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	h := m.heldOf(installation)
	h.served = true
	h.mints++
}

// Transport is base counting through the meter's Counter (githubrate.Counter.Transport), under the
// consumer each call carries on its context (githubrate.WithCaller): the transport cipherd's own
// calls with an installation token go out on, under the consumer Cipherd, and the airlock's
// transport to GitHub's API hosts, under each call's airlock consumer.
func (m *Meter) Transport(base http.RoundTripper) http.RoundTripper {
	if m == nil {
		return base
	}
	return m.counter.Transport(base)
}

// Run reads every installation every githubrate.Interval and in the last minute before each reset
// the Counter holds, until ctx ends or BeginLast is called. Before each pass, the first among
// them, it sleeps until githubrate.Next of the resets the Counter holds that no line was written
// in the last minute of (unread), so a reset whose pass ran there does not wake it again, whatever
// its header drifts to. It wakes when the Counter learns a reset (ResetLearned), as the airlock's
// calls teach it one, and works Next out again, keeping the earlier of its target and the new
// answer. At ctx's end it schedules no pass, and a pass that is running ends its reads and writes
// no line of an installation it has not logged: that line takes no seq, fills nothing and keeps
// the installation's mints, which the stop line carries.
func (m *Meter) Run(ctx context.Context) {
	m.runMu.Lock()
	if m.stopped {
		m.runMu.Unlock()
		return
	}
	m.runs.Add(1)
	m.runMu.Unlock()
	defer m.runs.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(m.stop, cancel)()
	target := m.next(time.Now())
	timer := time.NewTimer(time.Until(target))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.counter.ResetLearned():
			if at := m.next(time.Now()); at.Before(target) {
				target = at
				timer.Reset(time.Until(target))
			}
		case <-timer.C:
			m.write(ctx, m.readAll(ctx), false)
			target = m.next(time.Now())
			timer.Reset(time.Until(target))
		}
	}
}

// BeginLast starts the stop pass and answers finish at once. The stop pass ends Run, as Run's
// context's end does, and waits for it to return, so no periodic line follows the stop line; then
// it reads every installation at once, each on a goroutine of its own, under passBound on a
// context of its own, not the stopping one, and readBound inside it. finish waits for those reads
// to end and only then writes each installation's line, final, for every installation of the
// last listing and every installation whose token the process minted or served, with error and
// the local counts where a read did not answer, so the line holds every call answered before
// finish runs. An installation the process first minted for or served after the reads started
// gets its stop line too (late), with error in place of the quota: no read starts after the
// reads did, so the stop pass still ends inside passBound. cipherd calls BeginLast when the
// airlock's drain starts and finish once it has drained. A second call answers the first's
// finish, and finish writes the lines once.
func (m *Meter) BeginLast() (finish func()) {
	m.runMu.Lock()
	defer m.runMu.Unlock()
	if m.finish != nil {
		return m.finish
	}
	m.stopped = true
	m.stopRun()
	read := make(chan []githubrate.Reading, 1)
	go func() {
		m.runs.Wait()
		ctx, cancel := context.WithTimeout(context.Background(), passBound)
		defer cancel()
		read <- m.readAll(ctx)
	}()
	m.finish = sync.OnceFunc(func() {
		readings := <-read
		m.write(context.Background(), append(readings, m.late(readings)...), true)
	})
	return m.finish
}

// late is the stop pass's reading of each installation the process minted or served a token of
// (Register, Minted) that readings, the pass's own, hold none of: one first served after those
// reads started. None of them is read, since no read that starts then fits the stop's bound, so
// each is an error, and its line carries the local counts alone. They come in the order of their
// ids.
func (m *Meter) late(readings []githubrate.Reading) []githubrate.Reading {
	inPass := make(map[string]bool, len(readings))
	for _, r := range readings {
		inPass[r.InstallationID] = true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var late []githubrate.Reading
	for installation, h := range m.held {
		if !h.served || inPass[installation] {
			continue
		}
		late = append(late, githubrate.Reading{
			AppID: h.appID, Owner: h.owner, InstallationID: installation,
			Error: "not read: first served after the stop pass's reads started",
		})
	}
	slices.SortFunc(late, func(a, b githubrate.Reading) int { return byID(a.InstallationID, b.InstallationID) })
	return late
}

// next is when the next pass is due after one at now.
func (m *Meter) next(now time.Time) time.Time {
	at, _ := githubrate.Next(now, m.unread(now))
	return at
}

// unread is each reset ahead of now of an installation a pass writes a line for, but one a line
// was written in the last minute before: a reset less than githubrate.Interval after the one
// marked is that window's, drifted, since the next window of a counter resets an hour after the
// last ended.
func (m *Meter) unread(now time.Time) []time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	var resets []time.Time
	for installation, h := range m.held {
		if _, listed := m.listed[installation]; !listed && !h.served {
			continue
		}
		core, graphql := m.counter.Resets(installation)
		for i, reset := range [2]time.Time{core, graphql} {
			if reset.IsZero() || !reset.After(now) {
				continue
			}
			if read := h.lastMinute[i]; !read.IsZero() && reset.Sub(read) < githubrate.Interval {
				continue
			}
			resets = append(resets, reset)
		}
	}
	return resets
}

// heldOf is what the meter holds of installation, made at its first use. The caller holds m.mu.
func (m *Meter) heldOf(installation string) *held {
	h := m.held[installation]
	if h == nil {
		h = &held{}
		m.held[installation] = h
	}
	return h
}

// target is one installation a pass reads: its line's identity, the App whose listing named it
// and that App's JWT, or the stored token it is read with, whether GitHub lists it as suspended,
// and why the pass cannot read it (refusal), where it cannot.
type target struct {
	reading   githubrate.Reading
	app, jwt  string
	stored    string
	suspended bool
	refusal   string
}

// readAll is one pass's reads: every installation it reads (targets), at once, under readBound
// on parent, and each one's reading, quota or error, in the order of their ids.
func (m *Meter) readAll(parent context.Context) []githubrate.Reading {
	ctx, cancel := context.WithTimeout(githubrate.WithCaller(parent, Cipherd), readBound)
	defer cancel()
	targets := m.targets(ctx)
	readings := make([]githubrate.Reading, len(targets))
	var reads sync.WaitGroup
	for i, t := range targets {
		reads.Go(func() { readings[i] = m.read(ctx, t) })
	}
	reads.Wait()
	return readings
}

// write writes the line of each reading, the stop line where final. A periodic pass whose context
// ended writes no line from then on.
func (m *Meter) write(ctx context.Context, readings []githubrate.Reading, final bool) {
	for _, r := range readings {
		if !final && ctx.Err() != nil {
			return
		}
		m.writeLine(r, final)
	}
}

// writeLine writes r, one installation's reading, as its line: the next seq of its installation,
// the mints since its last line, and what the Counter holds of it (Fill), whatever the read gave.
// A quota whose reset came before the line is no quota of the window the line's own counts are
// in, and is an error. It marks each reset the line was written in the last minute before read.
func (m *Meter) writeLine(r githubrate.Reading, final bool) {
	installation := r.InstallationID
	at := time.Now()
	quota := [2]time.Time{r.Core.Reset, r.GraphQL.Reset}
	if r.Error == "" && (!at.Before(r.Core.Reset) || !at.Before(r.GraphQL.Reset)) {
		r.Error = "a counter GitHub's quota read named reset before the line was written; the reading spans two rate windows"
	}
	if r.Error != "" {
		r.Core, r.GraphQL = githubrate.Bucket{}, githubrate.Bucket{}
	}
	r.Program, r.Process = Cipherd, m.process
	m.mu.Lock()
	h := m.heldOf(installation)
	h.seq++
	line := githubrate.CipherdReading{Reading: r, Incarnation: m.incarnation, Seq: h.seq, Final: final, Mints: h.mints}
	h.mints = 0
	m.mu.Unlock()
	m.counter.Fill(installation, &line.Reading)
	core, graphql := m.counter.Resets(installation)
	line.BeforeReset = githubrate.InLastMinute(at, core, graphql, quota[0], quota[1])
	githubrate.WriteCipherd(m.log, line)
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, reset := range [2]time.Time{core, graphql} {
		if githubrate.InLastMinute(at, reset) {
			h.lastMinute[i] = reset
		}
	}
}

// targets is every installation a pass reads, in the order of their ids: each installation its
// sources' listings name, an installation two sources name once, as the first names it; where a
// source cannot be read, the installations its last answered listing named, refused with why; and
// every installation the process minted or served a token of that no source names, refused as
// one no source lists. An installation's id is GitHub's one id of it, so two secrets of one App
// name it once.
func (m *Meter) targets(ctx context.Context) []target {
	var sources Sources
	var err error
	if m.sources != nil {
		sources, err = m.sources(ctx)
	}
	m.mu.Lock()
	last := maps.Clone(m.listed)
	m.mu.Unlock()
	targets := map[string]target{}
	listed := map[string]target{}
	// add is t read in this pass, the first source's that names it, and kept as listed.
	add := func(t target) {
		id := t.reading.InstallationID
		if _, named := targets[id]; named {
			return
		}
		targets[id] = t
		t.jwt, t.stored = "", ""
		listed[id] = t
	}
	// carry is each installation of the last listing that of keeps, refused with refusal.
	carry := func(refusal string, of func(target) bool) {
		for id, t := range last {
			if _, named := targets[id]; named || !of(t) {
				continue
			}
			listed[id] = t
			t.refusal = refusal
			targets[id] = t
		}
	}
	if err != nil {
		carry("read the meter's sources: "+err.Error(), func(target) bool { return true })
	} else {
		apps := map[string]bool{}
		for _, app := range sources.Apps {
			if apps[app.ID] {
				continue
			}
			apps[app.ID] = true
			installations, err := m.list(ctx, app)
			if err != nil {
				carry(err.Error(), func(t target) bool { return t.app == app.ID })
				continue
			}
			for _, t := range installations {
				add(t)
			}
		}
		for _, secret := range sources.Installations {
			for _, stored := range secret.Installations {
				if stored.InstallationID <= 0 || stored.Token == "" {
					continue
				}
				add(target{
					reading: githubrate.Reading{
						Owner: stored.Account, InstallationID: strconv.FormatInt(stored.InstallationID, 10),
						Installations: len(secret.Installations), Permissions: stored.Permissions,
					},
					stored: stored.Token,
				})
			}
		}
	}
	m.mu.Lock()
	m.listed = listed
	for installation, h := range m.held {
		if _, named := targets[installation]; named || !h.served {
			continue
		}
		targets[installation] = target{
			reading: githubrate.Reading{AppID: h.appID, Owner: h.owner, InstallationID: installation},
			refusal: "no source of the meter lists installation " + installation + ", so its quota was not read",
		}
	}
	m.mu.Unlock()
	return slices.SortedFunc(maps.Values(targets), func(a, b target) int {
		return byID(a.reading.InstallationID, b.reading.InstallationID)
	})
}

// byID orders two installation ids, GitHub's decimal numbers, by their value.
func byID(x, y string) int {
	return cmp.Or(cmp.Compare(len(x), len(y)), strings.Compare(x, y))
}

// listedInstallation is one installation of GET /app/installations' answer.
type listedInstallation struct {
	ID      int64  `json:"id"`
	AppID   int64  `json:"app_id"`
	AppSlug string `json:"app_slug"`
	// Account is the user or organization the App is installed on, named by Login, or the
	// enterprise, which GitHub names by Slug.
	Account struct {
		Login string `json:"login"`
		Slug  string `json:"slug"`
	} `json:"account"`
	SuspendedAt *time.Time        `json:"suspended_at"`
	Permissions map[string]string `json:"permissions"`
}

// list is each installation GET /app/installations names to app's JWT, every page, as the
// github-app minter reads them, each named by the App id and slug the listing gives, or the App's
// own id where it gives none.
func (m *Meter) list(ctx context.Context, app App) ([]target, error) {
	jwt, err := githubappjwt.Sign(app.ID, app.Key, time.Now())
	if err != nil {
		return nil, fmt.Errorf("sign the JWT of GitHub App %s: %w", app.ID, err)
	}
	var listed []listedInstallation
	for page := 1; ; page++ {
		status, body, err := m.call(ctx, http.MethodGet, fmt.Sprintf("/app/installations?per_page=100&page=%d", page), jwt, nil)
		switch {
		case err != nil:
			return nil, fmt.Errorf("list the installations of GitHub App %s: %w", app.ID, err)
		case status != http.StatusOK:
			return nil, fmt.Errorf("list the installations of GitHub App %s: GitHub answered HTTP %d", app.ID, status)
		}
		var entries []listedInstallation
		if json.Unmarshal(body, &entries) != nil {
			return nil, fmt.Errorf("list the installations of GitHub App %s: GitHub's answer is not a JSON array of installations", app.ID)
		}
		listed = append(listed, entries...)
		if len(entries) < 100 {
			break
		}
	}
	targets := make([]target, 0, len(listed))
	for _, entry := range listed {
		if entry.ID <= 0 {
			continue
		}
		appID := app.ID
		if entry.AppID > 0 {
			appID = strconv.FormatInt(entry.AppID, 10)
		}
		targets = append(targets, target{
			reading: githubrate.Reading{
				AppID: appID, AppSlug: entry.AppSlug, Owner: cmp.Or(entry.Account.Login, entry.Account.Slug),
				InstallationID: strconv.FormatInt(entry.ID, 10), Installations: len(listed), Permissions: entry.Permissions,
			},
			app: app.ID, jwt: jwt, suspended: entry.SuspendedAt != nil,
		})
	}
	return targets, nil
}

// read is t's reading: its identity, and GitHub's quota of its two counters or why it was not
// read.
func (m *Meter) read(ctx context.Context, t target) githubrate.Reading {
	r := t.reading
	r.Program, r.Process = Cipherd, m.process
	core, graphql, err := m.quota(ctx, t, &r)
	if err != nil {
		r.Error = err.Error()
		return r
	}
	r.Core, r.GraphQL = core, graphql
	return r
}

// quota reads t's two counters from GET /rate_limit with its stored token or a token of the
// meter's own, and holds each to the Counter's window as Dispatch's reading does
// (githubrate.Counter.Observe, githubrate.WriteConflict). It sends nothing for an installation
// GitHub lists as suspended, which it mints no token of, or one a secondary limit GitHub answered
// this process with holds.
func (m *Meter) quota(ctx context.Context, t target, r *githubrate.Reading) (core, graphql githubrate.Bucket, err error) {
	installation := r.InstallationID
	switch {
	case t.refusal != "":
		return core, graphql, errors.New(t.refusal)
	case t.suspended:
		return core, graphql, errors.New("GitHub lists the installation as suspended, and mints no token of a suspended installation")
	}
	if until := m.counter.SecondaryUntil(installation); until.After(time.Now()) {
		return core, graphql, fmt.Errorf("GitHub's secondary limit holds installation %s until %s, as GitHub answered this process; its quota was not read", installation, until.UTC().Format(time.RFC3339))
	}
	token := t.stored
	if token != "" {
		m.counter.Register(token, installation)
	} else if token, err = m.token(ctx, t); err != nil {
		return core, graphql, err
	}
	status, body, err := m.call(ctx, http.MethodGet, "/rate_limit", token, nil)
	switch {
	case err != nil:
		return core, graphql, fmt.Errorf("read the quota: GET /rate_limit: %w", err)
	case status == http.StatusUnauthorized && t.stored == "":
		// GitHub no longer takes the meter's token, revoked or lapsed: the next pass mints another.
		m.mu.Lock()
		if h := m.heldOf(installation); h.token == token {
			h.token, h.expires = "", time.Time{}
		}
		m.mu.Unlock()
		fallthrough
	case status != http.StatusOK:
		return core, graphql, fmt.Errorf("read the quota: GET /rate_limit: GitHub answered HTTP %d", status)
	}
	core, graphql, err = githubrate.RateLimitBuckets(body)
	if err != nil {
		return githubrate.Bucket{}, githubrate.Bucket{}, fmt.Errorf("read the quota: %w", err)
	}
	accepted, conflict := m.counter.Observe(installation, githubrate.Core, core)
	githubrate.WriteConflict(m.log, r, githubrate.Core, &core, conflict)
	core = accepted
	accepted, conflict = m.counter.Observe(installation, githubrate.GraphQL, graphql)
	githubrate.WriteConflict(m.log, r, githubrate.GraphQL, &graphql, conflict)
	graphql = accepted
	return core, graphql, nil
}

// token is the meter's own metadata: read token of t, kept until tokenMargin before its
// expires_at. A new one is a token request of t's App: counted (Minted) where it may have reached
// GitHub, which a call that got a connection or an answer may have, and registered.
func (m *Meter) token(ctx context.Context, t target) (string, error) {
	installation := t.reading.InstallationID
	m.mu.Lock()
	h := m.heldOf(installation)
	token, expires := h.token, h.expires
	m.mu.Unlock()
	if token != "" && time.Now().Before(expires.Add(-tokenMargin)) {
		return token, nil
	}
	var connected atomic.Bool
	traced := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }})
	status, body, err := m.call(traced, http.MethodPost, "/app/installations/"+installation+"/access_tokens", t.jwt, metadataRead)
	if status != 0 || connected.Load() {
		m.Minted(installation)
	}
	switch {
	case err != nil:
		return "", fmt.Errorf("mint the meter's token of installation %s: %w", installation, err)
	case status != http.StatusCreated:
		return "", fmt.Errorf("mint the meter's token of installation %s: GitHub answered HTTP %d", installation, status)
	}
	var answer struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.Token == "" || answer.ExpiresAt.IsZero() {
		return "", fmt.Errorf("mint the meter's token of installation %s: GitHub's answer names no token and expiry", installation)
	}
	m.Register(answer.Token, installation, t.reading.AppID, t.reading.Owner)
	m.mu.Lock()
	h.token, h.expires = answer.Token, answer.ExpiresAt
	m.mu.Unlock()
	return answer.Token, nil
}

// call sends one call to GitHub with bearer, the App's JWT or an installation token, and answers
// its status and at most answerLimit bytes of its body. A call that got no answer is named by its
// class (ownhttp.Failure), never its text: Go's client quotes a malformed status line, which an
// upstream can fill with the credential the call carried.
func (m *Meter) call(ctx context.Context, method, path, bearer string, body []byte) (int, []byte, error) {
	var payload io.Reader
	if body != nil {
		payload = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, m.base+path, payload)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	request.Header.Set("Accept", "application/vnd.github+json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := m.client.Do(request)
	if err != nil {
		return 0, nil, errors.New("GitHub " + ownhttp.Failure(ctx, err))
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(response.Body, answerLimit+1))
	switch {
	case err != nil:
		return response.StatusCode, nil, errors.New("GitHub's answer " + ownhttp.Failure(ctx, err))
	case len(answer) > answerLimit:
		return response.StatusCode, nil, fmt.Errorf("GitHub answered more than %d bytes", answerLimit)
	}
	return response.StatusCode, answer, nil
}
