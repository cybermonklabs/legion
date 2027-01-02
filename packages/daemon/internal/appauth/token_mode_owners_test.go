package appauth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
)

var keptStart = time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)

const (
	keptImplement  = "12345"
	keptReview     = "67890"
	keptBundles    = "bundles"
	keptController = "controller"
)

func keptSlug(app string) string {
	if app == keptReview {
		return "legion-reviewer"
	}
	return "legion-implementer"
}

const keptBroker = `d=%q a=%s
o=$(printf %%s "$LEGION_GITHUB_OWNER" | tr A-Z a-z)
m=write
[ -z "$LEGION_GITHUB_READ_ONLY" ] || m=read
say() { printf '%%s|%%s|%%s|%%s|%%s\n' "$o" "$m" "$LEGION_GITHUB_ROLE" "$1" "$2" >>"$d/log.$a"; }
if [ -e "$d/fail.$a" ]; then say fail 0; echo 'broker: unavailable' >&2; exit 3; fi
if [ -n "$o" ] && grep -qx "$o" "$d/empty.$a" 2>/dev/null; then say fail 0; printf '{"installations":{}}'; exit 0; fi
if [ -n "$o" ] && [ -e "$d/wrongapp.$a" ]; then
  say lease 1
  printf '{"installations":{"%%s":{"installation_id":999,"token":"ghs_%%s_%%s_wrong","expires_at":"%%s"}}}' "$o" "$(cat "$d/wrongapp.$a")" "$o" "$(cat "$d/expires")"
  exit 0
fi
e=$(cat "$d/expires")
if [ -z "$o" ]; then
  out= k=0
  while read -r w i; do
    [ -n "$w" ] || continue
    out="$out${out:+,}\"$w\":{\"installation_id\":$i,\"token\":\"ghs_${a}_${w}_list\",\"expires_at\":\"$e\"}"
    k=$((k + 1))
  done <"$d/installed.$a"
  say list "$k"
  printf '{"installations":{%%s}}' "$out"
  exit 0
fi
i=$(awk -v w="$o" '$1 == w { print $2 }' "$d/installed.$a")
if [ -z "$i" ]; then say fail 0; echo "agent-secrets: github app has no installation on $o" >&2; exit 1; fi
if grep -qx "$o|$m" "$d/narrow.$a"; then
  say fail 0
  echo "agent-secrets: the narrowing cannot be served: github app $a: GitHub answered HTTP 422 to the profile's token for $o" >&2
  exit 1
fi
n=$(($(grep -c "^$o|$m|$LEGION_GITHUB_ROLE|lease|" "$d/log.$a") + 1))
say lease 1
printf '{"installations":{"%%s":{"installation_id":%%s,"token":"ghs_%%s_%%s_%%s%%s_%%s","expires_at":"%%s"}}}' "$o" "$i" "$a" "$o" "$m" "$LEGION_GITHUB_ROLE" "$n" "$e"
`

type keptClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *keptClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

type keptGitHub struct {
	t *testing.T

	mu                        sync.Mutex
	ids                       map[string]string
	viewer, users             int
	implementApps, reviewApps int
	cipherLists               int
}

func (g *keptGitHub) serve() *httptest.Server {
	return githubtest.Serve(g.t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "token ghs_")
		app, _, _ := strings.Cut(token, "_")
		g.mu.Lock()
		defer g.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			g.viewer++
			fmt.Fprintf(w, `{"data":{"viewer":{"login":"%s[bot]"}}}`, keptSlug(app))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/apps/"):
			slug := strings.TrimPrefix(r.URL.Path, "/apps/")
			if slug == keptSlug(keptReview) {
				g.reviewApps++
			} else {
				g.implementApps++
			}
			fmt.Fprintf(w, `{"id":%s,"slug":%q}`, g.ids[slug], slug)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/users/"):
			g.users++
			fmt.Fprint(w, `{"id":100000001}`)
		default:
			githubtest.Unexpected(g.t, w, r)
		}
	}})
}

func (g *keptGitHub) answer(slug, id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ids[slug] = id
}

type keptSlot struct {
	role claim.Role
	repo string
}

func (s keptSlot) key() string { return string(s.role) + " " + s.repo }

type keptRig struct {
	t          *testing.T
	path       string
	dir        string
	clock      *keptClock
	github     *keptGitHub
	server     *httptest.Server
	tokens     *Manager
	cipher     *httptest.Server
	installed  *Installed
	left       *LeftOut
	served     []string
	slots      []keptSlot
	controller string
	read       map[string]int
}

func newKeptRig(t *testing.T, path string) *keptRig {
	t.Helper()
	r := &keptRig{t: t, path: path, dir: t.TempDir(), clock: &keptClock{}, installed: NewInstalled(), left: NewLeftOut(),
		served: []string{"acme/widgets", "globex/gizmo", "sjawhar/legion"},
		slots: []keptSlot{
			{claim.RoleImplementer, "acme/widgets"}, {claim.RoleImplementer, "globex/gizmo"},
			{claim.RoleReviewer, "acme/widgets"}, {claim.RoleReviewer, "sjawhar/legion"},
		},
		read: map[string]int{}}
	r.github = &keptGitHub{t: t, ids: map[string]string{keptSlug(keptImplement): keptImplement, keptSlug(keptReview): keptReview}}
	for app, first := range map[string]int{keptImplement: 201, keptReview: 301} {
		r.write("installed."+app, fmt.Sprintf("acme %d\nglobex %d\nsjawhar %d\n", first, first+1, first+2))
		r.write("narrow."+app, "")
		r.write("log."+app, "")
	}
	r.at(0)
	r.server = r.github.serve()
	r.tokens = r.manager()
	return r
}

func (r *keptRig) manager() *Manager {
	apps := config.GitHubApps{
		Implement: config.GitHubApp{AppID: keptImplement, TokenCommand: fmt.Sprintf(keptBroker, r.dir, keptImplement)},
		Review:    config.GitHubApp{AppID: keptReview, TokenCommand: fmt.Sprintf(keptBroker, r.dir, keptReview)},
	}
	if r.cipher != nil {
		for _, app := range []*config.GitHubApp{&apps.Implement, &apps.Review} {
			app.AppOperationsURL, app.AppOperationsTokenFile = r.cipher.URL+"/"+app.AppID, filepath.Join(r.dir, "account")
		}
	}
	tokens := New(apps, Options{BaseURL: r.server.URL, HTTPClient: r.server.Client(), Now: r.clock.now, Stderr: io.Discard, Log: slog.New(slog.DiscardHandler)})
	r.t.Cleanup(tokens.Close)
	return tokens
}

// withCipher sets app_operations_url on both Apps, so ListInstallations, the rate reading's list,
// asks Cipher, and makes a new manager. Cipher lists every account each App is installed on and
// outsider, an account no token command releases. Each list is one GitHub request.
func (r *keptRig) withCipher() {
	r.t.Helper()
	r.write("account", "cipher-account-token")
	r.cipher = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		app, _, _ := strings.Cut(strings.TrimPrefix(req.URL.Path, "/"), "/")
		var asked struct {
			Operation string `json:"operation"`
		}
		installed, err := os.ReadFile(filepath.Join(r.dir, "installed."+app))
		if json.NewDecoder(req.Body).Decode(&asked) != nil || asked.Operation != "listInstallations" || err != nil {
			r.t.Errorf("Cipher was asked %q at %s, want listInstallations of a known App (%v)", asked.Operation, req.URL.Path, err)
			http.Error(w, "unexpected", http.StatusBadRequest)
			return
		}
		r.github.mu.Lock()
		r.github.cipherLists++
		r.github.mu.Unlock()
		var entries []string
		for line := range strings.Lines(string(installed) + "outsider 999\n") {
			owner, id, _ := strings.Cut(strings.TrimSpace(line), " ")
			if owner != "" {
				entries = append(entries, fmt.Sprintf(`{"id":%s,"app_id":%s,"app_slug":%q,"account":{"login":%q}}`, id, app, keptSlug(app), owner))
			}
		}
		w.Header().Set("Cipher-Upstream", "github")
		fmt.Fprintf(w, "[%s]", strings.Join(entries, ","))
	}))
	r.t.Cleanup(r.cipher.Close)
	r.tokens = r.manager()
}

func (r *keptRig) rateReading() {
	r.t.Helper()
	for _, role := range []AppRole{Implement, Review} {
		if _, err := r.tokens.ListInstallations(context.Background(), role); err != nil {
			r.t.Errorf("the rate reading's list of the %s App: %v", role, err)
		}
	}
}

func (r *keptRig) write(name, content string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(content), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *keptRig) lines(name string) []string {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join(r.dir, name))
	if err != nil {
		r.t.Fatal(err)
	}
	if len(data) == 0 {
		return nil
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

func (r *keptRig) at(minute int) {
	r.clock.mu.Lock()
	r.clock.at = keptStart.Add(time.Duration(minute) * time.Minute)
	expires := r.clock.at.Add(time.Hour)
	r.clock.mu.Unlock()
	r.write("expires", expires.Format(time.RFC3339))
}

func (r *keptRig) install(app, owner, id string) {
	r.write("installed."+app, strings.Join(append(r.lines("installed."+app), owner+" "+id), "\n")+"\n")
}

func (r *keptRig) uninstall(app, owner string) {
	kept := slices.DeleteFunc(r.lines("installed."+app), func(line string) bool { return strings.HasPrefix(line, owner+" ") })
	r.write("installed."+app, strings.Join(kept, "\n")+"\n")
}

func (r *keptRig) refuseNarrowing(app, owner, mode string) {
	r.write("narrow."+app, owner+"|"+mode+"\n")
}

func (r *keptRig) brokerDown(down bool) {
	for _, app := range []string{keptImplement, keptReview} {
		if down {
			r.write("fail."+app, "")
		} else if err := os.Remove(filepath.Join(r.dir, "fail."+app)); err != nil {
			r.t.Fatal(err)
		}
	}
}

type keptCost struct {
	implementLists, reviewLists int
	leases, failed, minted      int
	viewer, users               int
	implementApps, reviewApps   int
	cipherLists                 int
	released                    []string
}

func (c *keptCost) add(more keptCost) {
	c.implementLists += more.implementLists
	c.reviewLists += more.reviewLists
	c.leases += more.leases
	c.failed += more.failed
	c.minted += more.minted
	c.viewer += more.viewer
	c.users += more.users
	c.implementApps += more.implementApps
	c.reviewApps += more.reviewApps
	c.cipherLists += more.cipherLists
	c.released = append(c.released, more.released...)
}

func (c keptCost) runs() int { return c.implementLists + c.reviewLists + c.leases + c.failed }

func (c keptCost) charged() int {
	return c.minted + c.implementLists + c.reviewLists + c.leases + c.viewer + c.users + c.implementApps + c.reviewApps + c.cipherLists
}

func (c keptCost) line(scenario, path string) string {
	released := slices.Sorted(slices.Values(c.released))
	return fmt.Sprintf("token-mode-cost scenario=%s path=%s lists=%d/%d leases=%d failed=%d minted=%d viewer=%d apps=%d/%d users=%d cipher=%d charged=%d total=%d released=%s",
		scenario, path, c.implementLists, c.reviewLists, c.leases, c.failed, c.minted, c.viewer, c.implementApps, c.reviewApps, c.users, c.cipherLists,
		c.charged(), c.charged()+2*c.failed, strings.Join(released, ","))
}

func (r *keptRig) take() keptCost {
	r.t.Helper()
	var cost keptCost
	for _, app := range []string{keptImplement, keptReview} {
		lines := r.lines("log." + app)
		for _, line := range lines[r.read[app]:] {
			owner, mode, role, outcome, released := keptRun(r.t, line)
			switch outcome {
			case "list":
				if app == keptImplement {
					cost.implementLists++
				} else {
					cost.reviewLists++
				}
				cost.minted += released
			case "lease":
				cost.leases++
				cost.minted++
				cost.released = append(cost.released, app+":"+owner+":"+mode+":"+role)
			case "fail":
				cost.failed++
			}
		}
		r.read[app] = len(lines)
	}
	r.github.mu.Lock()
	defer r.github.mu.Unlock()
	cost.viewer, cost.users, cost.implementApps, cost.reviewApps = r.github.viewer, r.github.users, r.github.implementApps, r.github.reviewApps
	cost.cipherLists = r.github.cipherLists
	r.github.viewer, r.github.users, r.github.implementApps, r.github.reviewApps, r.github.cipherLists = 0, 0, 0, 0, 0
	return cost
}

func keptRun(t *testing.T, line string) (owner, mode, role, outcome string, released int) {
	t.Helper()
	fields := strings.Split(line, "|")
	if len(fields) != 5 {
		t.Fatalf("the broker logged %q, want owner|mode|role|outcome|count", line)
	}
	released, err := strconv.Atoi(fields[4])
	if err != nil {
		t.Fatalf("the broker logged %q: %v", line, err)
	}
	return fields[0], fields[1], fields[2], fields[3], released
}

type keptTick struct {
	at       int
	bundles  map[string]ghconfig.Bundle
	failures map[string]error
	cost     keptCost
}

func (r *keptRig) tick(minute int) keptTick {
	r.t.Helper()
	r.at(minute)
	served := servesOneOf(r.served...)
	tick := keptTick{at: minute, bundles: map[string]ghconfig.Bundle{}, failures: map[string]error{}}
	if r.path == keptBundles {
		bundles := GitHubBundles(r.tokens, served, ghrepo.Renames{}, r.installed, r.left, RoleApps{}, quietBundleLog())()
		for _, slot := range r.slots {
			bundle, err := bundles.Bundle(context.Background(), "", slot.role, ghrepo.MustParse(slot.repo))
			if err != nil {
				tick.failures[slot.key()] = err
				continue
			}
			tick.bundles[slot.key()] = bundle
		}
	} else {
		bundle, err := ControllerCredential(r.tokens, served, ghrepo.Renames{}, r.installed, r.left, quietBundleLog())(context.Background(), r.controller)
		if err != nil {
			tick.failures[keptController] = err
		} else {
			tick.bundles[keptController] = bundle
		}
	}
	tick.cost = r.take()
	return tick
}

func (tick keptTick) built(t *testing.T) {
	t.Helper()
	for _, slot := range slices.Sorted(maps.Keys(tick.failures)) {
		t.Errorf("minute %d: the %s bundle failed: %v", tick.at, slot, tick.failures[slot])
	}
}

func (tick keptTick) holds(t *testing.T, slot string, owners ...string) {
	t.Helper()
	if dirs := tick.bundles[slot].DirNames(); !slices.Equal(dirs, owners) {
		t.Errorf("minute %d: the %s bundle holds %q, want %q", tick.at, slot, dirs, owners)
	}
}

type keptScenario struct {
	name  string
	event func(r *keptRig, minute int)
	want  map[string]keptWant
}

type keptWant struct {
	lists    [2]int
	failed   int
	released int
	check    func(t *testing.T, ticks []keptTick)
}

func runKept(t *testing.T, scenario keptScenario, path string) ([]keptTick, keptCost) {
	t.Helper()
	r := newKeptRig(t, path)
	var hour keptCost
	ticks := make([]keptTick, 0, 60)
	for minute := range 60 {
		if scenario.event != nil {
			scenario.event(r, minute)
		}
		tick := r.tick(minute)
		ticks = append(ticks, tick)
		hour.add(tick.cost)
	}
	t.Log(hour.line(scenario.name, path))
	return ticks, hour
}

func everyBundleHolds(owners ...string) func(t *testing.T, ticks []keptTick) {
	return func(t *testing.T, ticks []keptTick) {
		t.Helper()
		for _, tick := range ticks {
			tick.built(t)
			for slot := range tick.bundles {
				tick.holds(t, slot, owners...)
			}
		}
	}
}

func keptScenarios() []keptScenario {
	steady := everyBundleHolds("acme", "globex", "sjawhar")
	return []keptScenario{
		{
			name: "steady",
			want: map[string]keptWant{
				keptBundles: {lists: [2]int{12, 12}, released: 12, check: func(t *testing.T, ticks []keptTick) {
					steady(t, ticks)
					if runs := ticks[1].cost.runs(); runs != 0 {
						t.Errorf("minute 1, every lease fresh and each list a minute old, ran the broker %d times, want none", runs)
					}
				}},
				keptController: {lists: [2]int{0, 12}, released: 6, check: steady},
			},
		},
		{
			name: "forget",
			event: func(r *keptRig, minute int) {
				if minute != 2 {
					return
				}
				if r.path == keptBundles {
					r.tokens.Forget(Implement, "sjawhar")
				} else {
					r.tokens.Forget(Review, "sjawhar")
				}
			},
			want: map[string]keptWant{
				keptBundles: {lists: [2]int{13, 12}, released: 13, check: func(t *testing.T, ticks []keptTick) {
					steady(t, ticks)
					if c := ticks[2].cost; c.implementLists != 1 || c.reviewLists != 0 || c.leases != 1 {
						t.Errorf("minute 2, after the implement App forgot sjawhar, listed %d/%d and minted %d leases, want the implement App's list and sjawhar's lease alone", c.implementLists, c.reviewLists, c.leases)
					}
				}},
				keptController: {lists: [2]int{0, 13}, released: 7, check: func(t *testing.T, ticks []keptTick) {
					steady(t, ticks)
					if c := ticks[2].cost; c.reviewLists != 1 || c.leases != 1 {
						t.Errorf("minute 2, after the review App forgot sjawhar, listed %d times and minted %d leases, want the list and sjawhar's lease once each", c.reviewLists, c.leases)
					}
				}},
			},
		},
		{
			name: "new-installation",
			event: func(r *keptRig, minute int) {
				if minute != 2 {
					return
				}
				r.install(keptReview, "umbrella", "304")
				if r.path == keptBundles {
					r.install(keptImplement, "umbrella", "204")
				} else {
					r.controller = "umbrella"
				}
			},
			want: map[string]keptWant{
				keptBundles: {lists: [2]int{12, 12}, released: 16, check: func(t *testing.T, ticks []keptTick) {
					for _, tick := range ticks {
						tick.built(t)
						want := []string{"acme", "globex", "sjawhar", "umbrella"}
						if tick.at < 5 {
							want = want[:3]
						}
						tick.holds(t, "implementer acme/widgets", want...)
						tick.holds(t, "reviewer acme/widgets", want...)
					}
				}},
				keptController: {lists: [2]int{0, 13}, released: 8, check: func(t *testing.T, ticks []keptTick) {
					for _, tick := range ticks {
						tick.built(t)
					}
					if bundle := ticks[2].bundles[keptController]; bundle.Default != "umbrella" {
						t.Errorf("the controller asking for umbrella at minute 2 got %q with default %q, want umbrella from a list read at once", bundle.DirNames(), bundle.Default)
					}
					if c := ticks[2].cost; c.reviewLists != 1 {
						t.Errorf("minute 2 listed the review App %d times, want once for the controller's new owner", c.reviewLists)
					}
				}},
			},
		},
		{
			name: "removed-installation",
			event: func(r *keptRig, minute int) {
				switch {
				case r.path == keptBundles && minute == 2:
					r.slots = append(r.slots, keptSlot{claim.RoleMerger, "acme/widgets"})
				case r.path == keptBundles && minute == 41:
					r.uninstall(keptImplement, "sjawhar")
				case r.path == keptController && minute == 2:
					r.tokens.Forget(Review, "acme")
				case r.path == keptController && minute == 39:
					r.uninstall(keptReview, "sjawhar")
				}
			},
			want: map[string]keptWant{
				keptBundles: {lists: [2]int{12, 12}, failed: 1, released: 17, check: func(t *testing.T, ticks []keptTick) {
					for _, tick := range ticks {
						tick.built(t)
					}
					ticks[41].holds(t, "implementer acme/widgets", "acme", "globex", "sjawhar")
					ticks[42].holds(t, "merger acme/widgets", "acme", "globex")
					for _, slot := range []string{"implementer acme/widgets", "implementer globex/gizmo", "merger acme/widgets"} {
						ticks[43].holds(t, slot, "acme", "globex")
					}
					if c := ticks[43].cost; c.runs() != 0 {
						t.Errorf("minute 43, after the broker had no installation of sjawhar, ran the broker %d times, want none", c.runs())
					}
				}},
				keptController: {lists: [2]int{0, 13}, failed: 1, released: 6, check: func(t *testing.T, ticks []keptTick) {
					for _, tick := range ticks {
						tick.built(t)
					}
					ticks[39].holds(t, keptController, "acme", "globex", "sjawhar")
					ticks[40].holds(t, keptController, "acme", "globex")
					ticks[41].holds(t, keptController, "acme", "globex")
					if c := ticks[41].cost; c.runs() != 0 {
						t.Errorf("minute 41, after the broker had no installation of sjawhar, ran the broker %d times, want none", c.runs())
					}
				}},
			},
		},
		{
			name: "permission-change",
			event: func(r *keptRig, minute int) {
				if minute != 38 {
					return
				}
				if r.path == keptBundles {
					r.refuseNarrowing(keptImplement, "globex", "write")
				} else {
					r.refuseNarrowing(keptReview, "globex", "read")
				}
			},
			want: map[string]keptWant{
				keptBundles: {lists: [2]int{12, 12}, failed: 4, released: 11, check: func(t *testing.T, ticks []keptTick) {
					for _, tick := range ticks[40:] {
						if err := tick.failures["implementer globex/gizmo"]; !NarrowingRefused(err) {
							t.Errorf("minute %d: the globex implementer failed with %v, want the broker's narrowing refusal", tick.at, err)
						}
						tick.holds(t, "implementer acme/widgets", "acme", "sjawhar")
						tick.holds(t, "reviewer acme/widgets", "acme", "globex", "sjawhar")
					}
				}},
				keptController: {lists: [2]int{0, 12}, failed: 4, released: 5, check: func(t *testing.T, ticks []keptTick) {
					for _, tick := range ticks {
						tick.built(t)
					}
					ticks[40].holds(t, keptController, "acme", "sjawhar")
				}},
			},
		},
		{
			name: "broker-failure",
			event: func(r *keptRig, minute int) {
				switch minute {
				case 3:
					r.brokerDown(true)
				case 12:
					r.brokerDown(false)
				}
			},
			want: map[string]keptWant{
				keptBundles:    {lists: [2]int{11, 11}, failed: 28, released: 12, check: keptBrokerFailure},
				keptController: {lists: [2]int{0, 11}, failed: 7, released: 6, check: keptBrokerFailure},
			},
		},
		{
			name: "rate-reading",
			event: func(r *keptRig, minute int) {
				if minute == 0 {
					r.withCipher()
				}
				r.rateReading()
			},
			want: map[string]keptWant{
				keptBundles:    {lists: [2]int{12, 12}, released: 12, check: keptRateReading(steady)},
				keptController: {lists: [2]int{0, 12}, released: 6, check: keptRateReading(steady)},
			},
		},
	}
}

func keptRateReading(steady func(t *testing.T, ticks []keptTick)) func(t *testing.T, ticks []keptTick) {
	return func(t *testing.T, ticks []keptTick) {
		t.Helper()
		steady(t, ticks)
		for _, tick := range ticks {
			if tick.cost.cipherLists != 2 {
				t.Errorf("minute %d: Cipher listed %d times, want twice, once for each App's rate reading", tick.at, tick.cost.cipherLists)
			}
		}
		if runs := ticks[1].cost.runs(); runs != 0 {
			t.Errorf("minute 1, after a rate reading listed outsider, ran the broker %d times, want none: the kept owners stand", runs)
		}
	}
}

func keptBrokerFailure(t *testing.T, ticks []keptTick) {
	t.Helper()
	for _, tick := range ticks {
		if tick.at >= 5 && tick.at < 12 {
			if len(tick.bundles) != 0 {
				t.Errorf("minute %d, the list five minutes old and the broker down, built %q, want every bundle refused", tick.at, slices.Sorted(maps.Keys(tick.bundles)))
			}
			for slot, err := range tick.failures {
				if !strings.Contains(err.Error(), "broker: unavailable") {
					t.Errorf("minute %d: the %s bundle failed with %v, want the broker's answer", tick.at, slot, err)
				}
			}
			continue
		}
		tick.built(t)
	}
}

func TestTokenModeKeepsEachAppsOwnersForFiveMinutes(t *testing.T) {
	t.Parallel()
	for _, scenario := range keptScenarios() {
		for _, path := range []string{keptBundles, keptController} {
			t.Run(scenario.name+"/"+path, func(t *testing.T) {
				t.Parallel()
				ticks, hour := runKept(t, scenario, path)
				want := scenario.want[path]
				if got := [2]int{hour.implementLists, hour.reviewLists}; got != want.lists {
					t.Errorf("over the hour the broker listed every installation %d times for the implement App and %d for the review App, want %d and %d",
						got[0], got[1], want.lists[0], want.lists[1])
				}
				if hour.failed != want.failed {
					t.Errorf("over the hour %d broker runs failed, want %d", hour.failed, want.failed)
				}
				if len(hour.released) != want.released {
					t.Errorf("over the hour the broker released %d lease tokens (%q), want %d", len(hour.released), hour.released, want.released)
				}
				want.check(t, ticks)
			})
		}
	}
}

func TestTokenModeReadsEachAppsSlugOnceAndAgainAfterAMismatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		path                      string
		slug                      string
		implementApps, reviewApps int
		viewer                    int
	}{
		{path: keptBundles, slug: keptSlug(keptImplement), implementApps: 7, reviewApps: 1, viewer: 18},
		{path: keptController, slug: keptSlug(keptReview), reviewApps: 4, viewer: 9},
	} {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()
			scenario := keptScenario{name: "app-id-mismatch", event: func(r *keptRig, minute int) {
				switch minute {
				case 0:
					r.github.answer(tc.slug, "99999")
				case 3:
					r.github.answer(tc.slug, map[string]string{keptSlug(keptImplement): keptImplement, keptSlug(keptReview): keptReview}[tc.slug])
				}
			}}
			ticks, hour := runKept(t, scenario, tc.path)
			for _, tick := range ticks[:3] {
				if len(tick.failures) == 0 {
					t.Errorf("minute %d, while GET /apps/%s names App 99999, built every bundle, want the token refused", tick.at, tc.slug)
				}
				for slot, err := range tick.failures {
					if !strings.Contains(err.Error(), "released a token of App 99999") {
						t.Errorf("minute %d: the %s bundle failed with %v, want the App id refusal", tick.at, slot, err)
					}
				}
			}
			for _, tick := range ticks[3:] {
				tick.built(t)
			}
			if hour.implementApps != tc.implementApps || hour.reviewApps != tc.reviewApps {
				t.Errorf("over the hour GitHub was asked GET /apps/legion-implementer %d times and GET /apps/legion-reviewer %d, want %d and %d: each refused token's slug read again, and a slug that named its App once read no more",
					hour.implementApps, hour.reviewApps, tc.implementApps, tc.reviewApps)
			}
			if hour.viewer != tc.viewer || hour.viewer != hour.leases {
				t.Errorf("over the hour GitHub was asked the viewer %d times for %d released tokens, want %d: each released token's own viewer read", hour.viewer, hour.leases, tc.viewer)
			}
		})
	}
}
