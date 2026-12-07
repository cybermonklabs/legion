// packages/envoy/internal/cipher/proxyrules/proxyrulestest/github_ratewindows.go
// The GitHub stand's rate limits: the windows it counts each installation's calls, writes and
// mints in, as GitHub counts them, the limit headers and the GET /rate_limit answer it reads out
// of a window, and WindowsHandler, the route that reads the windows back and closes them. The
// stand and its routes are in github.go.
package proxyrulestest

import (
	"bufio"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"
)

// GitHubWindowsPath is where WindowsHandler serves the stand's windows: GET answers every window
// so far, and POST, whose JSON body is {"installations": [...]}, closes the named installations'
// windows, every open one for an empty list. cmd/dev-proxy-stands serves it on its recording
// server.
const GitHubWindowsPath = "/windows/github"

// githubWindowSpan is how long one rate-limit window lasts, GitHub's hour.
const githubWindowSpan = time.Hour

// maxWindowsBody is what a POST to GitHubWindowsPath is read of: a list of installation ids.
const maxWindowsBody = 1 << 20

// GitHubWindow is one rate-limit window of one installation as the stand counted it, in the JSON
// GitHubWindowsPath answers: the installation's id; the reset the stand sent for the window in
// its headers, in UTC; the calls answered in it (every one made with one of the installation's
// tokens but GET /rate_limit and a 304), the writes among them (githubrate.ContentWrite's rule:
// POST, PATCH, PUT and DELETE, and a POST /graphql whose operation is a mutation), and of each,
// those that reached the stand through AnswerCipherd; the access_tokens requests for the
// installation, which carry the App's JWT and are no call; and, for a window that has not ended,
// open, which an ended window leaves out.
type GitHubWindow struct {
	Installation  string    `json:"installation"`
	Reset         time.Time `json:"reset"`
	Calls         int       `json:"calls"`
	Writes        int       `json:"writes"`
	CipherdCalls  int       `json:"cipherd_calls"`
	CipherdWrites int       `json:"cipherd_writes"`
	Mints         int       `json:"mints"`
	Open          bool      `json:"open,omitempty"`
}

// GitHubCall is one call the stand answered and counted for an installation: its method and
// path, the counter it was counted on (githubrate.Core or githubrate.GraphQL), whether it is a
// write, whether it reached the stand through AnswerCipherd, and the reset of the window it was
// counted in.
type GitHubCall struct {
	Method, Path string
	Resource     string
	Write        bool
	Cipherd      bool
	Reset        time.Time
}

// GitHubRecord is what the stand counted of one installation: every call it answered and counted,
// in order, and how many access_tokens requests it answered for it (mints).
type GitHubRecord struct {
	Calls []GitHubCall
	Mints int
}

// githubWindow is one rate-limit window of one installation: its reset, the used count of each
// of its two counters, and what the stand counted in it (GitHubWindow).
type githubWindow struct {
	reset                       time.Time
	core, graphql               int
	calls, writes               int
	cipherdCalls, cipherdWrites int
	mints                       int
}

func (w githubWindow) of(installation string, open bool) GitHubWindow {
	return GitHubWindow{
		Installation: installation, Reset: w.reset, Calls: w.calls, Writes: w.writes,
		CipherdCalls: w.cipherdCalls, CipherdWrites: w.cipherdWrites, Mints: w.mints, Open: open,
	}
}

// githubCounts is what the stand counted of one installation: its open window, nil from the
// reset of one until the next count starts another, every window that ended, oldest first, each
// call it counted and its mints.
type githubCounts struct {
	open  *githubWindow
	ended []githubWindow
	calls []GitHubCall
	mints int
}

// roll ends the open window once now has reached its reset, as GitHub's window ends there.
func (c *githubCounts) roll(now time.Time) {
	if c.open != nil && !now.Before(c.open.reset) {
		c.ended = append(c.ended, *c.open)
		c.open = nil
	}
}

// current is the window a count at now goes in: the open one, or a new one that resets an hour
// from now, as GitHub begins a window at the first call after a reset.
func (c *githubCounts) current(now time.Time) *githubWindow {
	c.roll(now)
	if c.open == nil {
		c.open = &githubWindow{reset: windowReset(now)}
	}
	return c.open
}

// windowReset is the reset of a window that begins at now: an hour on, in whole seconds, since
// GitHub's reset header (githubrate.HeaderReset) is an epoch second and the window answers the
// reset it sent.
func windowReset(now time.Time) time.Time {
	return time.Unix(now.Add(githubWindowSpan).Unix(), 0).UTC()
}

func (g *GitHubStand) now() time.Time {
	if g.options.Clock != nil {
		return g.options.Clock()
	}
	return time.Now()
}

// countsOf is installation's counts, made at its first count. The caller holds g.mu.
func (g *GitHubStand) countsOf(installation string) *githubCounts {
	counts, ok := g.counted[installation]
	if !ok {
		counts = &githubCounts{}
		g.counted[installation] = counts
	}
	return counts
}

// countedInstallations is every installation the stand counted anything of, in the order of their
// ids. The caller holds g.mu.
func (g *GitHubStand) countedInstallations() []string {
	return slices.SortedFunc(maps.Keys(g.counted), func(a, b string) int {
		if len(a) != len(b) {
			return len(a) - len(b)
		}
		return strings.Compare(a, b)
	})
}

// countCall counts one answer to call, made with a token of installation, in that installation's
// window, and answers the window as the answer's headers name it. counted is false for GET
// /rate_limit and a 304, which raise no count and are no call of the window's.
func (g *GitHubStand) countCall(installation string, call GitHubCall, counted bool) githubWindow {
	g.mu.Lock()
	defer g.mu.Unlock()
	counts := g.countsOf(installation)
	window := counts.current(g.now())
	if counted {
		if call.Resource == githubrate.GraphQL {
			window.graphql++
		} else {
			window.core++
		}
		window.calls++
		if call.Write {
			window.writes++
		}
		if call.Cipherd {
			window.cipherdCalls++
			if call.Write {
				window.cipherdWrites++
			}
		}
		call.Reset = window.reset
		counts.calls = append(counts.calls, call)
	}
	return *window
}

// countMint counts one access_tokens request for installation, whatever it is answered: each one
// may have reached GitHub, which counts it against the App.
func (g *GitHubStand) countMint(installation string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	counts := g.countsOf(installation)
	counts.current(g.now()).mints++
	counts.mints++
}

// Recorded is what the stand counted of each installation so far, by its id, each as a copy of
// its own.
func (g *GitHubStand) Recorded() map[string]GitHubRecord {
	g.mu.Lock()
	defer g.mu.Unlock()
	recorded := make(map[string]GitHubRecord, len(g.counted))
	for installation, counts := range g.counted {
		recorded[installation] = GitHubRecord{Calls: slices.Clone(counts.calls), Mints: counts.mints}
	}
	return recorded
}

// Windows is every window the stand counted so far, by installation in the order of their ids,
// each installation's oldest first, its open window, if it has one, last and marked open. A window
// whose reset the clock has reached is ended.
func (g *GitHubStand) Windows() []GitHubWindow {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	windows := []GitHubWindow{}
	for _, installation := range g.countedInstallations() {
		counts := g.counted[installation]
		counts.roll(now)
		for _, ended := range counts.ended {
			windows = append(windows, ended.of(installation, false))
		}
		if counts.open != nil {
			windows = append(windows, counts.open.of(installation, true))
		}
	}
	return windows
}

// OpenWindow is installation's open window, as Windows marks it open, and false where the
// installation has none: the stand counted nothing of it, or nothing since its last window ended.
func (g *GitHubStand) OpenWindow(installation string) (GitHubWindow, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	counts, counted := g.counted[installation]
	if !counted {
		return GitHubWindow{}, false
	}
	counts.roll(g.now())
	if counts.open == nil {
		return GitHubWindow{}, false
	}
	return counts.open.of(installation, true), true
}

// CloseWindows ends the open window of each installation named, or of every installation with an
// open window when none is named, starts each named installation's next window, whose reset is an
// hour after the close, and answers each window it ended, with the reset the stand sent for it. An
// installation named twice is closed once, and one the stand serves no App's installation for is
// skipped (WindowsHandler refuses it).
func (g *GitHubStand) CloseWindows(installations []string) []GitHubWindow {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	named := installations
	if len(named) == 0 {
		for _, installation := range g.countedInstallations() {
			counts := g.counted[installation]
			counts.roll(now)
			if counts.open != nil {
				named = append(named, installation)
			}
		}
	}
	closed := []GitHubWindow{}
	done := map[string]bool{}
	for _, installation := range named {
		if done[installation] || !g.installed(installation) {
			continue
		}
		done[installation] = true
		counts := g.countsOf(installation)
		counts.roll(now)
		if counts.open != nil {
			closed = append(closed, counts.open.of(installation, false))
			counts.ended = append(counts.ended, *counts.open)
		}
		counts.open = &githubWindow{reset: windowReset(now)}
	}
	return closed
}

// WindowsHandler serves the stand's windows at GitHubWindowsPath: GET answers Windows, and POST
// with the JSON body {"installations": [...]}, installation ids as strings, answers CloseWindows
// of them. A body that is no such object, a field it does not know among it, and an id that is no
// installation of an App the stand serves are refused 400 and close nothing, so a misspelt close
// does not close every window.
func (g *GitHubStand) WindowsHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+GitHubWindowsPath, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(g.Windows())
	})
	mux.HandleFunc("POST "+GitHubWindowsPath, func(w http.ResponseWriter, r *http.Request) {
		var asked struct {
			Installations []string `json:"installations"`
		}
		decoder := json.NewDecoder(io.LimitReader(r.Body, maxWindowsBody))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&asked); err != nil {
			http.Error(w, `the body is no {"installations": [...]} object: `+err.Error(), http.StatusBadRequest)
			return
		}
		for _, installation := range asked.Installations {
			if !g.installed(installation) {
				http.Error(w, fmt.Sprintf("%q is no installation of an App the stand serves: name installation ids as strings, or none to close every open window", installation), http.StatusBadRequest)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(g.CloseWindows(asked.Installations))
	})
	return mux
}

// installed reports whether installation, an id in decimal as a window names it, is one of an App
// the stand serves.
func (g *GitHubStand) installed(installation string) bool {
	id, err := strconv.ParseInt(installation, 10, 64)
	if err != nil || strconv.FormatInt(id, 10) != installation {
		return false
	}
	installedOn := func(installations map[string]int64) bool {
		for _, installed := range installations {
			if installed == id {
				return true
			}
		}
		return false
	}
	if installedOn(g.options.Installations) {
		return true
	}
	for _, installations := range g.options.AppInstallations {
		if installedOn(installations) {
			return true
		}
	}
	return false
}

// writeLimitHeaders writes GitHub's five limit headers of window's counter resource onto header,
// by the names githubrate reads them by.
func writeLimitHeaders(header http.Header, window githubWindow, resource string) {
	limit, used := capturedRateLimits.Resources[githubrate.Core].Limit, window.core
	if resource == githubrate.GraphQL {
		limit, used = capturedRateLimits.Resources[githubrate.GraphQL].Limit, window.graphql
	}
	header.Set(githubrate.HeaderLimit, strconv.Itoa(limit))
	header.Set(githubrate.HeaderRemaining, strconv.Itoa(max(limit-used, 0)))
	header.Set(githubrate.HeaderReset, strconv.FormatInt(window.reset.Unix(), 10))
	header.Set(githubrate.HeaderUsed, strconv.Itoa(used))
	header.Set(githubrate.HeaderResource, resource)
}

//go:embed testdata/rate-limit.txt
var rateLimitCapture string

// githubLimit is one counter of GitHub's GET /rate_limit answer.
type githubLimit struct {
	Limit     int   `json:"limit"`
	Used      int   `json:"used"`
	Remaining int   `json:"remaining"`
	Reset     int64 `json:"reset"`
}

// githubRateLimits is the body of GitHub's GET /rate_limit answer: each counter by its resource's
// name, and rate, which repeats the core counter.
type githubRateLimits struct {
	Resources map[string]githubLimit `json:"resources"`
	Rate      githubLimit            `json:"rate"`
}

// capturedRateLimits is GitHub's own answer to GET /rate_limit (testdata/rate-limit.txt, whose
// first line says how it was captured): the shape the stand answers that route in, and the limits
// of the two counters it keeps. The file is compiled into the package, so one it cannot read is a
// fault of the build, which the package's tests read first.
var capturedRateLimits = func() githubRateLimits {
	limits, err := readRateLimits(rateLimitCapture)
	if err != nil {
		panic(err)
	}
	return limits
}()

// readRateLimits reads capture, a first line of # and then an HTTP answer as `gh api -i` prints
// one, as GitHub's GET /rate_limit answer, which must hold a core and a GraphQL counter with a
// limit.
func readRateLimits(capture string) (githubRateLimits, error) {
	if strings.HasPrefix(capture, "#") {
		_, capture, _ = strings.Cut(capture, "\n")
	}
	answer, err := http.ReadResponse(bufio.NewReader(strings.NewReader(capture)), nil)
	if err != nil {
		return githubRateLimits{}, fmt.Errorf("the captured answer to GET /rate_limit: %w", err)
	}
	defer answer.Body.Close()
	var limits githubRateLimits
	if err := json.NewDecoder(answer.Body).Decode(&limits); err != nil {
		return githubRateLimits{}, fmt.Errorf("the captured answer to GET /rate_limit holds no JSON body: %w", err)
	}
	for _, resource := range []string{githubrate.Core, githubrate.GraphQL} {
		if limits.Resources[resource].Limit <= 0 {
			return githubRateLimits{}, fmt.Errorf("the captured answer to GET /rate_limit holds no %s counter with a limit", resource)
		}
	}
	return limits, nil
}

// rateLimitsOf is the stand's answer to GET /rate_limit in window: the captured answer's every
// counter at its captured limit, core and graphql at the window's used counts and every other at
// none, each resetting at the window's reset, and rate repeating core, as GitHub's does.
func rateLimitsOf(window githubWindow) githubRateLimits {
	answer := githubRateLimits{Resources: make(map[string]githubLimit, len(capturedRateLimits.Resources))}
	for name, captured := range capturedRateLimits.Resources {
		used := 0
		switch name {
		case githubrate.Core:
			used = window.core
		case githubrate.GraphQL:
			used = window.graphql
		}
		answer.Resources[name] = githubLimit{Limit: captured.Limit, Used: used, Remaining: max(captured.Limit-used, 0), Reset: window.reset.Unix()}
	}
	answer.Rate = answer.Resources[githubrate.Core]
	return answer
}
