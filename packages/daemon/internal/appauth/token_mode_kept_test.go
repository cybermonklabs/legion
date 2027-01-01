package appauth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func keptRelease(owners ...string) string {
	entries := make([]string, 0, len(owners))
	for i, owner := range owners {
		entries = append(entries, fmt.Sprintf(`"%s":{"installation_id":%d,"token":"ghs_%s_list","expires_at":"%s"}`, owner, 401+i, owner, keptStart.Add(time.Hour).Format(time.RFC3339)))
	}
	return `{"installations":{` + strings.Join(entries, ",") + `}}`
}

func TestTokenModeReadsAgainPastAFinishedListingNoCallerWaitedFor(t *testing.T) {
	t.Parallel()
	for name, stale := range map[string]func(ctx context.Context, tokens *Manager) ([]string, error){
		"forget": func(ctx context.Context, tokens *Manager) ([]string, error) {
			tokens.Forget(Implement, "acme")
			return tokens.InstalledOwners(ctx, Implement)
		},
		"an owner the list lacks": func(ctx context.Context, tokens *Manager) ([]string, error) {
			return tokens.installedOwnersHolding(ctx, Implement, func(owners []string) bool { return slices.Contains(owners, "umbrella") })
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			runs, gate, release := filepath.Join(dir, "runs"), filepath.Join(dir, "gate"), filepath.Join(dir, "release")
			if err := os.WriteFile(release, []byte(keptRelease("acme")), 0o600); err != nil {
				t.Fatal(err)
			}
			command := fmt.Sprintf(`echo run >>%q; while [ ! -e %q ]; do sleep 0.05; done; cat %q`, runs, gate, release)
			tokens := New(config.GitHubApps{Implement: config.GitHubApp{AppID: keptImplement, TokenCommand: command}},
				Options{Now: func() time.Time { return keptStart }, Stderr: io.Discard, Log: slog.New(slog.DiscardHandler)})
			t.Cleanup(tokens.Close)
			if _, err := tokens.InstalledOwners(endedContext(), Implement); !errors.Is(err, ErrCommandPending) {
				t.Fatalf("InstalledOwners past its deadline = %v, want ErrCommandPending", err)
			}
			tokens.mu.Lock()
			run := tokens.commands[leaseScope(false, Implement, "")]
			tokens.mu.Unlock()
			if run == nil {
				t.Fatal("no listing run goes on after the caller past its deadline left")
			}
			if err := os.WriteFile(gate, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the listing run no caller waited for to end", run.done)
			if err := os.WriteFile(release, []byte(keptRelease("acme", "umbrella")), 0o600); err != nil {
				t.Fatal(err)
			}
			owners, err := stale(t.Context(), tokens)
			if err != nil || !slices.Equal(owners, []string{"acme", "umbrella"}) {
				t.Errorf("the read after the list went stale = %v, %v; want acme and umbrella from a new run, not the finished run's acme", owners, err)
			}
			if data, _ := os.ReadFile(runs); strings.Count(string(data), "run") != 2 {
				t.Errorf("the command ran %d times, want twice: the stale list's read runs it again", strings.Count(string(data), "run"))
			}
		})
	}
}

func TestTokenModeTimesItsKeptOwnersFromTheListingsStart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	runs, minute := filepath.Join(dir, "runs"), filepath.Join(dir, "minute")
	if err := os.WriteFile(minute, []byte("0"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := func() time.Time {
		data, err := os.ReadFile(minute)
		if err != nil {
			t.Error(err)
		}
		at, _ := strconv.Atoi(strings.TrimSpace(string(data)))
		return keptStart.Add(time.Duration(at) * time.Minute)
	}
	command := fmt.Sprintf(`echo run >>%q; m=$(cat %q); printf %%s $((m + 4)) >%q; printf '%%s' '%s'`, runs, minute, minute, keptRelease("acme"))
	tokens := New(config.GitHubApps{Implement: config.GitHubApp{AppID: keptImplement, TokenCommand: command}},
		Options{Now: now, Stderr: io.Discard, Log: slog.New(slog.DiscardHandler)})
	t.Cleanup(tokens.Close)
	for _, step := range []struct {
		at   string
		runs int
	}{{"", 1}, {"4", 1}, {"5", 2}} {
		if step.at != "" {
			if err := os.WriteFile(minute, []byte(step.at), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if owners, err := tokens.InstalledOwners(t.Context(), Implement); err != nil || !slices.Equal(owners, []string{"acme"}) {
			t.Fatalf("InstalledOwners = %v, %v; want acme", owners, err)
		}
		data, _ := os.ReadFile(runs)
		if got := strings.Count(string(data), "run"); got != step.runs {
			t.Fatalf("after the read at minute %q the command had run %d times, want %d: a listing that started at minute 0 and ended at minute 4 is kept until minute 5", step.at, got, step.runs)
		}
	}
}

func TestTokenModeDropsAnOwnerAReleaseLeavesOut(t *testing.T) {
	t.Parallel()
	r := newKeptRig(t, keptBundles)
	owners, err := r.tokens.InstalledOwners(t.Context(), Implement)
	if err != nil || !slices.Equal(owners, []string{"acme", "globex", "sjawhar"}) {
		t.Fatalf("the first listing = %q, %v; want acme, globex and sjawhar", owners, err)
	}
	r.take()
	r.write("empty."+keptImplement, "sjawhar\n")
	r.at(1)
	if _, err := r.tokens.Token(t.Context(), Implement, "sjawhar"); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("sjawhar's lease, answered by a release without sjawhar = %v, want ErrNotInstalled", err)
	}
	owners, err = r.tokens.InstalledOwners(t.Context(), Implement)
	if err != nil || !slices.Equal(owners, []string{"acme", "globex"}) {
		t.Errorf("minute 1, after a release left sjawhar out, the kept owners = %q, %v; want acme and globex", owners, err)
	}
	if c := r.take(); c.implementLists != 0 || c.failed != 1 {
		t.Errorf("minute 1 listed %d times and ran %d empty releases, want no listing and the one empty release", c.implementLists, c.failed)
	}
}

func TestTokenModeChecksEachRolesAppIDAndTrustsATakenSlugUntilRestart(t *testing.T) {
	t.Parallel()
	r := newKeptRig(t, keptBundles)
	if _, err := r.tokens.Token(t.Context(), Implement, "acme"); err != nil {
		t.Fatalf("the implement App's acme lease: %v", err)
	}
	if c := r.take(); c.implementApps != 1 || c.viewer != 1 {
		t.Fatalf("the first lease read GET /apps/legion-implementer %d times and the viewer %d, want once each", c.implementApps, c.viewer)
	}
	r.write("wrongapp."+keptReview, keptImplement)
	if _, err := r.tokens.ReadToken(t.Context(), Review, "acme"); err == nil || !strings.Contains(err.Error(), "released a token of App "+keptImplement) {
		t.Errorf("the review App's lease of an implement App token = %v, want the App id refusal", err)
	}
	if c := r.take(); c.implementApps != 1 {
		t.Errorf("the review role's token of slug legion-implementer read GET /apps/legion-implementer %d times, want once: the implement role's passed check does not pass the review App's id", c.implementApps)
	}
	if err := os.Remove(filepath.Join(r.dir, "wrongapp."+keptReview)); err != nil {
		t.Fatal(err)
	}
	r.github.answer(keptSlug(keptImplement), "99999")
	if _, err := r.tokens.Token(t.Context(), Implement, "globex"); err != nil {
		t.Errorf("after the slug answers another App, the same process's globex lease = %v, want it trusted until restart", err)
	}
	if c := r.take(); c.implementApps != 0 || c.viewer != 1 {
		t.Errorf("the trusted lease read GET /apps %d times and the viewer %d, want none and once", c.implementApps, c.viewer)
	}
	if _, err := r.manager().Token(t.Context(), Implement, "globex"); err == nil || !strings.Contains(err.Error(), "released a token of App 99999") {
		t.Errorf("a restarted manager's globex lease after the takeover = %v, want the App id refusal", err)
	}
}

func TestTokenModeKeyProofTakesTheLoginsReadOwners(t *testing.T) {
	t.Parallel()
	r := newKeptRig(t, keptBundles)
	if login, err := r.tokens.AppLogin(t.Context(), Implement); err != nil || login != "legion-implementer[bot]" {
		t.Fatalf("AppLogin = %q, %v; want legion-implementer[bot]", login, err)
	}
	owners, err := r.tokens.BootInstalledOwners(t.Context(), Implement)
	if err != nil || !slices.Equal(owners, []string{"acme", "globex", "sjawhar"}) {
		t.Errorf("the key proof's owners = %q, %v; want the logins read's acme, globex and sjawhar", owners, err)
	}
	if c := r.take(); c.implementLists != 1 {
		t.Errorf("the logins read and the key proof listed %d times, want once", c.implementLists)
	}
}

func TestTokenModeRefusesAnUninstalledControllerDefaultWhenTheKeptListEnds(t *testing.T) {
	t.Parallel()
	ticks, _ := runKept(t, keptScenario{name: "default-uninstalled", event: func(r *keptRig, minute int) {
		switch minute {
		case 0:
			r.controller = "sjawhar"
		case 3:
			r.uninstall(keptReview, "sjawhar")
		}
	}}, keptController)
	for _, tick := range ticks[:5] {
		tick.built(t)
		if bundle := tick.bundles[keptController]; bundle.Default != "sjawhar" {
			t.Errorf("minute %d: the controller's default = %q, want sjawhar while the list read at minute 0 is kept", tick.at, bundle.Default)
		}
	}
	for _, tick := range ticks[5:] {
		if err := tick.failures[keptController]; !errors.Is(err, ErrDefaultOwnerNotInstalled) {
			t.Errorf("minute %d: the controller credential = %v, want ErrDefaultOwnerNotInstalled", tick.at, err)
		}
	}
}

func TestTokenModeChecksTheAppIDAgainForTheOtherRoleOfOneApp(t *testing.T) {
	t.Parallel()
	r := newKeptRig(t, keptBundles)
	app := config.GitHubApp{AppID: keptImplement, TokenCommand: fmt.Sprintf(keptBroker, r.dir, keptImplement)}
	tokens := New(config.GitHubApps{Implement: app, Review: app, OneAppForBothRoles: true},
		Options{BaseURL: r.server.URL, HTTPClient: r.server.Client(), Now: r.clock.now, Stderr: io.Discard, Log: slog.New(slog.DiscardHandler)})
	t.Cleanup(tokens.Close)
	if _, err := tokens.Token(t.Context(), Implement, "acme"); err != nil {
		t.Fatalf("the implement role's acme lease: %v", err)
	}
	r.github.answer(keptSlug(keptImplement), "99999")
	if _, err := tokens.ReadToken(t.Context(), Review, "acme"); err == nil || !strings.Contains(err.Error(), "released a token of App 99999") {
		t.Errorf("the review role's first lease of the one App, once its slug answers another App = %v, want the App id refusal: the implement role's passed check is not the review role's", err)
	}
}

func TestTokenModeKeepsTheReleasedOwnersPastARateReading(t *testing.T) {
	t.Parallel()
	r := newKeptRig(t, keptBundles)
	r.withCipher()
	released := []string{"acme", "globex", "sjawhar"}
	if owners, err := r.tokens.InstalledOwners(t.Context(), Implement); err != nil || !slices.Equal(owners, released) {
		t.Fatalf("the first listing = %q, %v; want the released %q", owners, err, released)
	}
	r.rateReading()
	r.at(1)
	r.take()
	owners, err := r.tokens.InstalledOwners(t.Context(), Implement)
	if err != nil || !slices.Equal(owners, released) {
		t.Errorf("a minute after a rate reading listed outsider, InstalledOwners = %q, %v; want the released %q", owners, err, released)
	}
	bundle, err := GitHubBundles(r.tokens, servesOneOf(r.served...), ghrepo.Renames{}, r.installed, r.left, RoleApps{}, quietBundleLog())().
		Bundle(t.Context(), "", claim.RoleImplementer, ghrepo.MustParse("acme/widgets"))
	if err != nil || !slices.Equal(bundle.DirNames(), released) {
		t.Errorf("the implementer's bundle = %q, %v; want the released %q", bundle.DirNames(), err, released)
	}
	if c := r.take(); c.implementLists != 0 || c.failed != 0 || len(c.released) != 3 || slices.ContainsFunc(c.released, func(lease string) bool { return strings.Contains(lease, ":outsider:") }) {
		t.Errorf("the bundle listed %d times, ran %d refused releases and leased %q; want no listing, no refusal and the three released owners' leases alone", c.implementLists, c.failed, c.released)
	}
	if _, err := r.tokens.Token(t.Context(), Implement, "outsider"); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("a lease for outsider = %v, want ErrNotInstalled from the broker's refusal, as on main", err)
	}
}
