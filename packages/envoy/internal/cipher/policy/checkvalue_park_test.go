package policy_test

import (
	"context"
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/githubappjwt"
	"github.com/sjawhar/envoy/internal/testwait"
)

// secondKMSKeyVersion is another Cloud KMS key version of the App policytest.TypeValue's
// github-app-kms value names.
const secondKMSKeyVersion = "projects/acme/locations/us-central1/keyRings/github-apps/cryptoKeys/widgets-app/cryptoKeyVersions/2"

// parkReloadEvery is the serving reload interval these tests give Current, the broker's own.
const parkReloadEvery = 5 * time.Minute

// parkStart is the fixed start time for the checks that do not commit an activation.
var parkStart = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

// kmsValue is a github-app-kms value naming App 123456 and the Cloud KMS key version version.
func kmsValue(version string) string {
	return strings.Replace(policytest.TypeValue(policy.TypeGitHubAppKMS), policytest.FixtureKMSKeyVersion, version, 1)
}

// kmsSecret is name, a github-app-kms secret whose value names App 123456 and the Cloud KMS key
// version version.
func kmsSecret(name, version string) memory.Secret {
	return policytest.TypeSecret(name, typeOwner, policy.TierAgent, policy.TypeGitHubAppKMS, kmsValue(version))
}

// versionSigners is a Cloud KMS whose key versions each sign a JSON Web Token with their own name
// for its signature, so the fake GitHub reads which key version signed it (signedBy).
type versionSigners struct{}

func (versionSigners) Signer(version string) githubappjwt.Signer { return versionSigner(version) }

func (versionSigners) Fingerprint(context.Context, string) (string, error) {
	return "SHA256:fixture", nil
}

// versionSigner is the key version it names, signing as versionSigners says.
type versionSigner string

func (s versionSigner) SignRS256(context.Context, [32]byte) ([]byte, error) { return []byte(s), nil }

// signedBy is the Cloud KMS key version that signed the versionSigners JSON Web Token an
// Authorization header carries, or "" for any other header.
func signedBy(authorization string) string {
	token, bearer := strings.CutPrefix(authorization, "Bearer ")
	parts := strings.Split(token, ".")
	if !bearer || len(parts) != 3 {
		return ""
	}
	version, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return ""
	}
	return string(version)
}

// appGitHub is GitHub's GET /app for the JSON Web Tokens versionSigners signs: while failing is set
// it answers 503, as GitHub does in an outage, and otherwise App 123456. It counts each GET /app by
// the key version that signed it, and the ones it answered with the App; any other request fails
// the test. Its one Cloud KMS (kms) holds what each of its minters (app) has signed and checked.
type appGitHub struct {
	server     *httptest.Server
	kms        *secrets.KMS
	mu         sync.Mutex
	failing    bool
	asked      map[string]int
	answered   int
	unexpected []string
}

func newAppGitHub(t *testing.T) *appGitHub {
	t.Helper()
	g := &appGitHub{kms: &secrets.KMS{Signers: versionSigners{}}, failing: true, asked: map[string]int{}}
	g.server = httptest.NewServer(http.HandlerFunc(g.serve))
	t.Cleanup(func() {
		g.server.Close()
		g.mu.Lock()
		defer g.mu.Unlock()
		if len(g.unexpected) > 0 {
			t.Errorf("the fake GitHub was sent %q; want GET /app alone", g.unexpected)
		}
	})
	return g
}

func (g *appGitHub) serve(w http.ResponseWriter, r *http.Request) {
	version := signedBy(r.Header.Get("Authorization"))
	g.mu.Lock()
	defer g.mu.Unlock()
	if r.Method != http.MethodGet || r.URL.Path != "/app" || version == "" {
		g.unexpected = append(g.unexpected, r.Method+" "+r.URL.Path)
		http.Error(w, "this fake answers GET /app alone", http.StatusNotFound)
		return
	}
	g.asked[version]++
	if g.failing {
		http.Error(w, "GitHub is unavailable", http.StatusServiceUnavailable)
		return
	}
	g.answered++
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"id":123456}`))
}

// fail sets whether GitHub answers 503.
func (g *appGitHub) fail(failing bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failing = failing
}

// checks is how many GET /app the Cloud KMS key version version signed.
func (g *appGitHub) checks(version string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.asked[version]
}

// total is how many GET /app GitHub was sent.
func (g *appGitHub) total() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	total := 0
	for _, n := range g.asked {
		total += n
	}
	return total
}

// passes is how many GET /app GitHub answered with the App.
func (g *appGitHub) passes() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.answered
}

// app is the broker's GitHub App minter on g, whose check of a github-app-kms value (CheckValue)
// signs with g's Cloud KMS, binding APP_KEY to policytest.FixtureKMSKeyVersion and APP_KEY_2 to
// secondKMSKeyVersion. It retries nothing, so each check it makes is one GET /app, but for one that
// a check passed before answers with no request, as the broker's minters share one Cloud KMS.
func (g *appGitHub) app() secrets.GitHubApp {
	return secrets.GitHubApp{
		Base: g.server.URL, HTTP: g.server.Client(), KMS: g.kms, Log: slog.New(slog.DiscardHandler),
		KMSKeyVersions: map[string]string{"APP_KEY": policytest.FixtureKMSKeyVersion, "APP_KEY_2": secondKMSKeyVersion},
	}
}

// logEvidence logs the request evidence of part's path: the GET /app github was sent, each of
// which GitHub charges (the check sends no conditional request, so none is answered 304), and the
// value reads of the secret store. It answers the GET /app.
func logEvidence(t *testing.T, part, path string, github *appGitHub, reads int) int {
	t.Helper()
	total := github.total()
	t.Logf("REQUEST-EVIDENCE part=%s path=%s github_total=%d github_charged=%d store_value_reads=%d", part, path, total, total, reads)
	return total
}

// parkStore is a secret store holding APP_KEY, a github-app-kms secret of App 123456 and
// policytest.FixtureKMSKeyVersion, and OTHER, a plain secret.
func parkStore() *memory.Store {
	return memory.New(kmsSecret("APP_KEY", policytest.FixtureKMSKeyVersion), policytest.Secret("OTHER", typeOwner, policy.TierAgent, "other"))
}

// servingPark is a serving broker whose loader checks github-app-kms values against a fake GitHub
// that fails until the test says otherwise, reloading every parkReloadEvery on a fake clock.
type servingPark struct {
	t      *testing.T
	github *appGitHub
	store  *memory.Store
	clock  *clocktest.Fake
	cur    *policy.Current
}

// newServingPark starts a serving broker of store with a profile of each entry of profiles.
func newServingPark(t *testing.T, store *memory.Store, profiles ...string) *servingPark {
	t.Helper()
	return startServingPark(t, store, nil, profiles...)
}

// startServingPark is newServingPark with wire, where it is not nil, given the loader and the fake
// GitHub's minter to wire more of that minter into the loader first.
func startServingPark(t *testing.T, store *memory.Store, wire func(*policy.Loader, secrets.GitHubApp), profiles ...string) *servingPark {
	t.Helper()
	p := &servingPark{t: t, github: newAppGitHub(t), store: store, clock: clocktest.New(parkStart)}
	loader := policytest.Loader(store)
	loader.Profiles = policytest.Profiles(t, policytest.ProfilesFile(profiles...))
	loader.CheckValue = p.github.app().CheckValue
	if wire != nil {
		wire(&loader, p.github.app())
	}
	cur, err := policy.NewCurrentOn(t.Context(), loader, parkReloadEvery, p.clock)
	if err != nil {
		t.Fatalf("NewCurrentOn: %v", err)
	}
	p.cur = cur
	return p
}

// reload moves the fake clock to the next reload and waits until that reload has returned and
// armed the one after it: a reload arms its bound and then its next tick.
func (p *servingPark) reload() {
	p.t.Helper()
	next := p.clock.Now().Add(parkReloadEvery)
	p.clock.AwaitArmedAt(p.t, "the next reload's tick", next)
	arms := p.clock.Arms()
	p.clock.Advance(parkReloadEvery)
	p.clock.AwaitArmedWhere(p.t, "the reload to return and arm its next tick", func(armed []time.Time) bool {
		return p.clock.Arms() >= arms+2 && slices.ContainsFunc(armed, next.Add(parkReloadEvery).Equal)
	})
}

// reloadUntil reloads until the fake clock reads at.
func (p *servingPark) reloadUntil(at time.Time) {
	p.t.Helper()
	for p.clock.Now().Before(at) {
		p.reload()
	}
}

// retag sets the tier of the stored secret name to tier.
func (p *servingPark) retag(name, tier string) {
	p.t.Helper()
	secret, ok := p.store.Get(policytest.ID(name))
	if !ok {
		p.t.Fatalf("the store holds no %s", name)
	}
	secret.Tags[policy.TagTier] = tier
	p.store.Put(secret)
}

// TestAFailingKMSAppCheckIsCappedInTheReloadLoop: with GitHub failing, a serving broker checks a
// github-app-kms value (one GET /app each) at its boot and its first two reloads, parks the check,
// and then tries it once an hour for the 24 hours after the park: 3 GET /app in the first hour and
// 27 in 25 hours, where a check at each 5-minute reload asks 13 and 301. After those 24 hours no
// reload with nothing new to check tries it, even once GitHub recovers, and a reread of the secret
// checks it, after which no reload asks again. It logs the request evidence of both paths before it
// asserts. Named revert: check a parked value at every load, and the first hour asks GitHub 13 times.
func TestAFailingKMSAppCheckIsCappedInTheReloadLoop(t *testing.T) {
	t.Parallel()
	p := newServingPark(t, parkStore(), policytest.AppProfile("APP_KEY"))
	p.reloadUntil(parkStart.Add(time.Hour))
	hour := logEvidence(t, "E6", "kms-check-failing-1h", p.github, p.store.Calls("read"))
	p.reloadUntil(parkStart.Add(25 * time.Hour))
	day := logEvidence(t, "E6", "kms-check-failing-25h", p.github, p.store.Calls("read"))
	if hour != 3 || day != 27 {
		t.Fatalf("with GitHub failing the reload loop sent %d GET /app in the first hour and %d in 25 hours; want 3, then one an hour for the 24 hours after the park, 27", hour, day)
	}

	p.github.fail(false)
	p.reloadUntil(parkStart.Add(27 * time.Hour))
	if got := p.github.total(); got != 27 {
		t.Fatalf("the reloads from 25 to 27 hours after the boot, with nothing new to check, sent %d GET /app in all; want none more, 27", got)
	}
	if lk, err := p.cur.RefreshOne(t.Context(), "APP_KEY"); err != nil || !lk.Served || p.github.total() != 28 || p.github.passes() != 1 {
		t.Fatalf("RefreshOne(APP_KEY) with GitHub recovered = %+v, %v, after %d GET /app in all, %d answered with the App; want it served, checked once more and passing, 28 and 1",
			lk, err, p.github.total(), p.github.passes())
	}
	p.reload()
	if got := p.github.total(); got != 28 {
		t.Fatalf("a reload after the reread's check passed sent %d GET /app in all; want none more, 28", got)
	}
}

// TestAParkedKMSAppCheckIsTriedHourlyAndWritesOneLine: a serving broker parks the check of a
// github-app-kms value at its third failure and writes one WARN line naming the secret, the App, the
// key version, the check's error, the first hourly try (an hour after the failed check) and the end
// of the 24 hours of hourly tries. The reloads before that try ask GitHub nothing; the try, failing,
// writes no second line; and once GitHub recovers, with no policy change and no request, the next
// hourly try checks the value and the reloads after it ask nothing. Named revert: drop the hourly
// try, and GitHub, recovered, is never asked.
func TestAParkedKMSAppCheckIsTriedHourlyAndWritesOneLine(t *testing.T) {
	logged := policytest.CaptureLog(t)
	p := newServingPark(t, parkStore(), policytest.AppProfile("APP_KEY"))
	parkedLine := regexp.MustCompile(`(?m)^WARN [^=\n]* name=` + regexp.QuoteMeta(policytest.ID("APP_KEY")) + ` app=123456 kms_key_version=` +
		regexp.QuoteMeta(policytest.FixtureKMSKeyVersion) + ` error=.+ next_try=(\S+) hourly_until=(\S+)$`)
	p.reloadUntil(parkStart.Add(10 * time.Minute))
	lines := parkedLine.FindAllStringSubmatch(logged.String(), -1)
	if len(lines) != 1 || p.github.total() != 3 {
		t.Fatalf("after 3 failed checks, %d GET /app in all, the log holds %d lines parking APP_KEY's check:\n%s\nwant 3 and one", p.github.total(), len(lines), logged)
	}
	nextTry, nextErr := time.Parse(time.RFC3339, lines[0][1])
	hourlyUntil, untilErr := time.Parse(time.RFC3339, lines[0][2])
	if nextErr != nil || untilErr != nil || !nextTry.Equal(parkStart.Add(70*time.Minute)) || !hourlyUntil.Equal(parkStart.Add(24*time.Hour+10*time.Minute)) {
		t.Fatalf("the park line names next_try %s and hourly_until %s; want an hour after the third check, %s, and 24 hours after the park, %s",
			lines[0][1], lines[0][2], parkStart.Add(70*time.Minute).Format(time.RFC3339), parkStart.Add(24*time.Hour+10*time.Minute).Format(time.RFC3339))
	}

	p.reloadUntil(parkStart.Add(65 * time.Minute))
	if got := p.github.total(); got != 3 {
		t.Fatalf("the reloads inside the hour after the park sent %d GET /app in all; want none more, 3", got)
	}
	p.reload()
	if got, parks := p.github.total(), len(parkedLine.FindAllString(logged.String(), -1)); got != 4 || parks != 1 {
		t.Fatalf("the reload an hour after the third check sent %d GET /app in all, and the log holds %d park lines; want the hourly try, 4, failing with no second line", got, parks)
	}

	p.github.fail(false)
	p.reloadUntil(parkStart.Add(2*time.Hour + 5*time.Minute))
	if got := p.github.total(); got != 4 {
		t.Fatalf("the reloads inside the hour after the failed try, GitHub recovered, sent %d GET /app in all; want none more, 4", got)
	}
	p.reload()
	if got, passed := p.github.total(), p.github.passes(); got != 5 || passed != 1 {
		t.Fatalf("the next hourly try sent %d GET /app in all, %d answered with the App; want it checked and passing, 5 and 1", got, passed)
	}
	p.reload()
	if got := p.github.total(); got != 5 {
		t.Fatalf("a reload after the hourly try passed sent %d GET /app in all; want none more, 5", got)
	}
}

// TestAPolicyVersionChangeWakesOneParkedKMSAppCheck: more than 24 hours after a serving broker
// parked the check of a github-app-kms value, the first reload of another policy version tries it, a
// second change inside the hour after that try wakes nothing, and the first reload an hour after the
// try, of a version other than the tried one, tries it again; a reload of the version it tried does
// not. Named revert: drop the policy version from the wake, and no reload after 24 hours tries it.
func TestAPolicyVersionChangeWakesOneParkedKMSAppCheck(t *testing.T) {
	t.Parallel()
	p := newServingPark(t, parkStore(), policytest.AppProfile("APP_KEY"))
	p.reloadUntil(parkStart.Add(25*time.Hour + 5*time.Minute))
	if got := p.github.total(); got != 27 {
		t.Fatalf("with GitHub failing the reloads of the first 25 hours and 5 minutes sent %d GET /app in all; want 27", got)
	}
	version := p.cur.Get().Version
	p.retag("OTHER", policy.TierHuman)
	p.reload()
	if tried := p.cur.Get().Version; tried == version || p.github.total() != 28 {
		t.Fatalf("the reload of a retag, at policy version %q from %q, sent %d GET /app in all; want another version, and it tried, 28", tried, version, p.github.total())
	}
	version = p.cur.Get().Version
	p.store.Put(policytest.Secret("ANOTHER", typeOwner, policy.TierAgent, "another"))
	p.reload()
	if moved := p.cur.Get().Version; moved == version || p.github.total() != 28 {
		t.Fatalf("the reload of a new secret, at policy version %q from %q, 5 minutes after the try, sent %d GET /app in all; want another version, and none more, 28", moved, version, p.github.total())
	}
	p.reloadUntil(parkStart.Add(26*time.Hour + 5*time.Minute))
	if got := p.github.total(); got != 28 {
		t.Fatalf("the reloads inside the hour after the try sent %d GET /app in all; want none more, 28", got)
	}
	p.reload()
	if got := p.github.total(); got != 29 {
		t.Fatalf("the reload an hour after the try, at a version it did not try, sent %d GET /app in all; want it tried, 29", got)
	}
	p.reloadUntil(parkStart.Add(27*time.Hour + 15*time.Minute))
	if got := p.github.total(); got != 29 {
		t.Fatalf("the reloads of the version it tried, over the hour after that try and past it, sent %d GET /app in all; want none more, 29", got)
	}
}

// TestANewPolicyVersionInsideTheDayWakesAParkedKMSAppCheck: inside the 24 hours after a serving
// broker parked the check of a github-app-kms value, the first reload of another policy version, 20
// minutes after the last try, tries it at once, a second reload of that version does not, and the
// next try is an hour after the one the version woke. Named revert: hold a new version to the
// hourly gap, and the reload of the retag asks GitHub nothing.
func TestANewPolicyVersionInsideTheDayWakesAParkedKMSAppCheck(t *testing.T) {
	t.Parallel()
	p := newServingPark(t, parkStore(), policytest.AppProfile("APP_KEY"))
	p.reloadUntil(parkStart.Add(25 * time.Minute))
	if got := p.github.total(); got != 3 {
		t.Fatalf("with GitHub failing the reloads of the first 25 minutes sent %d GET /app in all; want the 3 before the park at 10 minutes, 3", got)
	}
	version := p.cur.Get().Version
	p.retag("OTHER", policy.TierHuman)
	p.reload()
	if tried := p.cur.Get().Version; tried == version || p.github.total() != 4 {
		t.Fatalf("the reload of a retag, 20 minutes after the last try, at policy version %q from %q, sent %d GET /app in all; want another version, and it tried at once, 4", tried, version, p.github.total())
	}
	p.reload()
	if got := p.github.total(); got != 4 {
		t.Fatalf("a second reload of the version the retag woke a try for sent %d GET /app in all; want none more, 4", got)
	}
	p.reloadUntil(parkStart.Add(85 * time.Minute))
	if got := p.github.total(); got != 4 {
		t.Fatalf("the reloads inside the hour after the try the new version woke sent %d GET /app in all; want none more, 4", got)
	}
	p.reload()
	if got := p.github.total(); got != 5 {
		t.Fatalf("the reload an hour after the try the new version woke sent %d GET /app in all; want the hourly try, 5", got)
	}
}

// TestAnotherKMSKeyVersionOfAParkedAppHasItsOwnCount: once a serving broker has parked the check of
// App 123456 at one Cloud KMS key version, a secret of the same App at another key version is another
// check with a count of its own: its loads check it 3 times before it parks too, while the first key
// version is asked once, at the reload of the new policy version that storing the second secret
// makes. Named revert: count by the App alone, and the second key version is checked once.
func TestAnotherKMSKeyVersionOfAParkedAppHasItsOwnCount(t *testing.T) {
	t.Parallel()
	p := newServingPark(t, parkStore(), policytest.AppProfile("APP_KEY"), policytest.AppProfile("APP_KEY_2"))
	p.reloadUntil(parkStart.Add(10 * time.Minute))
	p.store.Put(kmsSecret("APP_KEY_2", secondKMSKeyVersion))
	p.reloadUntil(parkStart.Add(30 * time.Minute))
	if first, second := p.github.checks(policytest.FixtureKMSKeyVersion), p.github.checks(secondKMSKeyVersion); first != 4 || second != 3 {
		t.Fatalf("with GitHub failing, the first key version was checked %d times and the second, stored after the first parked, %d; want 3 and the one try the new policy version woke, 4, and 3", first, second)
	}
}

// TestAParkedKMSAppStillRefusesAnUnboundCopy: while the check of a github-app-kms value is parked, a
// secret that copies that value, which the deployment binds no key version to, is still checked at
// its first load and refused value-malformed as the binding says.
// Named revert: park every secret of a parked App and key version, and the copy is not refused.
func TestAParkedKMSAppStillRefusesAnUnboundCopy(t *testing.T) {
	t.Parallel()
	p := newServingPark(t, parkStore(), policytest.AppProfile("APP_KEY"), policytest.AppProfile("COPY_KEY"))
	p.reloadUntil(parkStart.Add(10 * time.Minute))
	p.store.Put(kmsSecret("COPY_KEY", policytest.FixtureKMSKeyVersion))
	p.reload()
	if refusal := p.cur.Get().Refused[policytest.ID("COPY_KEY")]; refusal.Reason != policy.ReasonValueMalformed || !strings.Contains(refusal.Detail, "binds no Cloud KMS key version") {
		t.Fatalf("COPY_KEY, which copies the value of APP_KEY, whose check is parked, and which the deployment does not bind, is refused as %+v; want %s for its binding", refusal, policy.ReasonValueMalformed)
	}
}

// TestAnUnboundCopyDoesNotDelayAParkedKMSAppCheck: a secret that copies a github-app-kms value whose
// check is parked, which the deployment binds no key version to, is stored 30 minutes after the park
// and listed by a reload or by a request's reread, which checks the copy and refuses it, asking
// GitHub nothing; the parked value's hourly try still comes an hour after the park, not an hour
// after the copy, with no try before it. No profile names the copy, so the policy serves it to
// nobody and no policy version moves; its value is still read and checked.
// Named revert: count the copy's check as a try of the parked check, and the reload an hour after
// the park asks GitHub nothing.
func TestAnUnboundCopyDoesNotDelayAParkedKMSAppCheck(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		reread bool
	}{{name: "listed_by_a_reload"}, {name: "listed_by_a_reread", reread: true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := newServingPark(t, parkStore(), policytest.AppProfile("APP_KEY"))
			p.reloadUntil(parkStart.Add(35 * time.Minute))
			if row.reread {
				p.reload()
			}
			version := p.cur.Get().Version
			p.store.Put(kmsSecret("COPY_KEY", policytest.FixtureKMSKeyVersion))
			var err error
			if row.reread {
				_, err = p.cur.RefreshOne(t.Context(), "COPY_KEY")
			} else {
				p.reload()
			}
			if refusal := p.cur.Get().Refused[policytest.ID("COPY_KEY")]; refusal.Reason != policy.ReasonValueMalformed || !strings.Contains(refusal.Detail, "binds no Cloud KMS key version") {
				t.Fatalf("COPY_KEY, stored 30 minutes after APP_KEY's check parked and listed, answered %v and is refused as %+v; want %s for its binding", err, refusal, policy.ReasonValueMalformed)
			}
			if got := p.cur.Get().Version; got != version || p.github.total() != 3 {
				t.Fatalf("after COPY_KEY was refused the policy version is %q from %q and GitHub was sent %d GET /app in all; want the version it began at, and the 3 before the park, 3", got, version, p.github.total())
			}
			p.reloadUntil(parkStart.Add(65 * time.Minute))
			if got := p.github.total(); got != 3 {
				t.Fatalf("with GitHub failing, the reloads until 55 minutes after APP_KEY's check parked, after COPY_KEY was refused, sent %d GET /app in all; want the 3 before the park, 3", got)
			}
			p.reload()
			if got := p.github.total(); got != 4 {
				t.Fatalf("the reload an hour after APP_KEY's check parked, 30 minutes after COPY_KEY was refused, sent %d GET /app in all; want the hourly try, 4", got)
			}
		})
	}
}

// stagedPark is a staged broker of profile generation 2, replacing a process of generation 1 at the
// one address https://a, whose loader checks github-app-kms values against a fake GitHub that fails
// until the test says otherwise. Its Activate offers its candidate and waits (offer), loading again
// each policy.PrepareEvery until the test commits the activation and signals the wait.
type stagedPark struct {
	t      *testing.T
	r      *revisionRig
	github *appGitHub
	offer  *storeActivation
	cur    *policy.Current
	done   chan error
	reads  int
}

// newStagedPark starts the staged broker, with APP_KEY in the store, and waits for its first offer.
func newStagedPark(t *testing.T, start time.Time) *stagedPark {
	t.Helper()
	r := newRevisionRig(t)
	r.clock = clocktest.New(start)
	r.secrets.Put(kmsSecret("APP_KEY", policytest.FixtureKMSKeyVersion))
	entries := policytest.AppProfile("APP_KEY")
	at := func(process string) *storeActivation {
		return &storeActivation{st: r.st, entered: make(chan struct{}, 1), release: make(chan error, 1),
			row: store.PolicyReplica{Process: process, Serves: "https://a", Serving: true, LiveFor: time.Hour}}
	}
	old := r.loader
	old.Profiles, old.Activation = generation(t, 1, entries), at("a-old")
	oldCtx, stopOld := context.WithCancel(t.Context())
	defer stopOld()
	first, err := policy.NewCurrentOn(oldCtx, old, 24*time.Hour, r.clock)
	if err != nil {
		t.Fatalf("the generation 1 process's NewCurrentOn: %v", err)
	}
	if err := first.Activate(oldCtx, oldCtx); err != nil {
		t.Fatalf("the generation 1 process's Activate: %v", err)
	}

	p := &stagedPark{t: t, r: r, github: newAppGitHub(t), offer: at("a-new"), done: make(chan error, 1), reads: r.secrets.Calls("read")}
	p.offer.waits = true
	loader := r.loader
	loader.Profiles, loader.Activation, loader.CheckValue = generation(t, 2, entries), p.offer, p.github.app().CheckValue
	cur, err := policy.NewCurrentOn(t.Context(), loader, parkReloadEvery, r.clock)
	if err != nil || !cur.Staged() {
		t.Fatalf("the generation 2 process's NewCurrentOn = %v, staged %t; want it staged, waiting for activation at https://a", err, cur != nil && cur.Staged())
	}
	p.cur = cur
	until, signal := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		p.done <- cur.Activate(t.Context(), until)
	}()
	t.Cleanup(func() {
		signal()
		<-ended
	})
	p.awaitOffer("the staged broker's first offer")
	return p
}

// awaitOffer waits until the staged broker's Activate offers its candidate and waits on it, failing
// the test where Activate answers first.
func (p *stagedPark) awaitOffer(what string) {
	p.t.Helper()
	var expired <-chan time.Time
	if end, bounded := testwait.GiveUpAt(p.t); bounded {
		timer := time.NewTimer(time.Until(end))
		defer timer.Stop()
		expired = timer.C
	}
	select {
	case <-p.offer.entered:
	case err := <-p.done:
		p.t.Fatalf("Activate answered %v before %s", err, what)
	case <-expired:
		p.t.Fatalf("gave up waiting for %s", what)
	}
}

// cycle moves the fake clock by policy.PrepareEvery, which ends the staged broker's offer, and waits
// until it has loaded again and offers anew.
func (p *stagedPark) cycle() {
	p.t.Helper()
	p.r.clock.Advance(policy.PrepareEvery)
	p.awaitOffer("the staged broker to load again and offer anew")
}

// cycleUntil cycles until the fake clock reads at.
func (p *stagedPark) cycleUntil(at time.Time) {
	p.t.Helper()
	for p.r.clock.Now().Before(at) {
		p.cycle()
	}
}

// TestAFailingKMSAppCheckIsCappedInTheStagedLoop: with GitHub failing, a staged broker, which loads
// again each policy.PrepareEvery while its offer waits, checks a github-app-kms value at its first
// load and its next two, parks the check, and then tries it once an hour: 3 GET /app in the first
// hour and 27 in 25 hours, where a check at each load asks 31 and 751. After those 24 hours it still
// tries it once an hour with no caller, so once GitHub recovers its next load within the hour checks
// it, and no load after that asks again. It logs the request evidence of both paths before it
// asserts. Named revert: check a parked value at every load, and the first hour asks GitHub 31 times.
func TestAFailingKMSAppCheckIsCappedInTheStagedLoop(t *testing.T) {
	t.Parallel()
	p := newStagedPark(t, parkStart)
	p.cycleUntil(parkStart.Add(time.Hour))
	hour := logEvidence(t, "E7", "kms-check-failing-1h", p.github, p.r.secrets.Calls("read")-p.reads)
	p.cycleUntil(parkStart.Add(25 * time.Hour))
	day := logEvidence(t, "E7", "kms-check-failing-25h", p.github, p.r.secrets.Calls("read")-p.reads)
	if hour != 3 || day != 27 {
		t.Fatalf("with GitHub failing the staged loop sent %d GET /app in the first hour and %d in 25 hours; want 3, then one an hour, 27", hour, day)
	}

	p.github.fail(false)
	p.cycleUntil(parkStart.Add(26 * time.Hour))
	if got, passed := p.github.total(), p.github.passes(); got != 28 || passed != 1 {
		t.Fatalf("the staged loads of the hour after GitHub recovered sent %d GET /app in all, %d answered with the App; want it checked once and passing, 28 and 1", got, passed)
	}
}

// TestAStagedBrokerActivatesWithItsParkedKMSAppChecked: a staged broker whose check of a
// github-app-kms value failed at its first 3 loads parks it, and GitHub then recovers with no policy
// change and no request: its next loads, inside the hour, ask nothing, and Activate checks the value
// once before it answers, so the process serves a value checked at its activation. Named revert:
// drop Activate's re-check, and Activate answers with GitHub asked 3 times.
func TestAStagedBrokerActivatesWithItsParkedKMSAppChecked(t *testing.T) {
	t.Parallel()
	// The database measures the age of the candidate against its own clock.
	start := time.Now().UTC().Truncate(time.Microsecond).Add(-8 * time.Minute)
	p := newStagedPark(t, start)
	p.cycleUntil(start.Add(4 * time.Minute))
	if got := p.github.total(); got != 3 {
		t.Fatalf("with GitHub failing the staged broker's first 3 loads sent %d GET /app; want 3", got)
	}
	p.github.fail(false)
	p.cycleUntil(start.Add(8 * time.Minute))
	if got := p.github.total(); got != 3 {
		t.Fatalf("the staged loads at 6 and 8 minutes, inside the hour after the park, sent %d GET /app in all; want none more, 3", got)
	}
	if err := p.r.st.EndPolicyReplica(t.Context(), "a-old"); err != nil {
		t.Fatal(err)
	}
	candidate, _, held := p.cur.PreparedCandidate()
	if !held {
		t.Fatal("the process holds no candidate to activate")
	}
	request := policytest.ActivationRequest(candidate, "https://a")
	if _, _, err := p.r.st.ActivatePolicy(t.Context(), request, candidate); err != nil {
		t.Fatalf("commit activation: %v", err)
	}
	p.offer.release <- nil
	if err := testwait.Receive(t, "Activate's answer", p.done); err != nil {
		t.Fatalf("Activate: %v", err)
	}
	if got, passed := p.github.total(), p.github.passes(); got != 4 || passed != 1 {
		t.Fatalf("by the time Activate answered, GitHub was sent %d GET /app in all, %d answered with the App; want the value checked once at activation, 4 and 1", got, passed)
	}
	if _, served := p.cur.Get().Secrets["APP_KEY"]; !served || p.cur.Staged() {
		t.Fatalf("after Activate APP_KEY is served %t and the broker staged %t; want served and activated", served, p.cur.Staged())
	}
}
