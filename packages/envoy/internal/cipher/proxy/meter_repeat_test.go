// packages/envoy/internal/cipher/proxy/meter_repeat_test.go
// The rows of broker_airlock_github_calls_total: each call that the proxy forwards to the GitHub
// API host, and each owner lookup it sends there to forward one, counts once GitHub answers it, by
// the installation whose token it carries, the configured name it is handled for and whether it is
// a repeat. A repeat is a GITHUB_READ REST GET that GitHub answered 304, or one of the exact URL
// that GitHub already answered a GITHUB_READ REST GET of the same grant for on the same pod in the
// same UTC hour, the hour each answer arrived in. The rows drive the rig's real proxy and read the
// counter from a registry of their own. The grant source is the rig's fake (fakeGrants), but for
// the rows of the broker's own release (newProfileRig). The cache rows of the same grants are in
// github_conditional_test.go.
package proxy

import (
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/githubname"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/placeholder"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// What the grants of these rows hold. repeatToken is one installation token, which every grant of
// GITHUB_READ and GITHUB_WRITE below holds byte for byte, as two grants of one App installation
// each hold the token their mint answered, and repeatInstallation is its installation. repeatURL
// is the URL most rows read. patName is a stored token of no installation, and patToken its value.
const (
	repeatToken        = "ghs_the-real-shared-installation-token"
	repeatInstallation = 7001
	repeatURL          = "/repos/acme/widgets"
	writeProfile       = "GITHUB_WRITE"
	patName            = "GITHUB_ADMIN_PAT"
	patToken           = "ghp-the-real-admin-pat"
)

// repeatGrant is one grant of these rows: its id, the one configured name it holds, and the
// placeholder of that name's slot, which is the grant's proxy password too.
type repeatGrant struct{ id, name, placeholder string }

// The grants of these rows: two of GITHUB_READ and one of GITHUB_WRITE, each holding repeatToken
// where a row has it hold one (hold).
var (
	readA  = repeatGrant{id: "grant-read-a", name: gitHubReadProfile, placeholder: placeholder.Prefix + strings.Repeat("A", placeholder.Length)}
	readB  = repeatGrant{id: "grant-read-b", name: gitHubReadProfile, placeholder: placeholder.Prefix + strings.Repeat("B", placeholder.Length)}
	writeC = repeatGrant{id: "grant-write-c", name: writeProfile, placeholder: placeholder.Prefix + strings.Repeat("C", placeholder.Length)}
)

// repeatRules binds GITHUB_READ, GITHUB_WRITE and patName to the GitHub API host under one kind,
// each a value swapped into Authorization, with no allow, so every method and path is carried.
func repeatRules() proxyrules.Rules {
	return proxyrules.Rules{
		Kinds: []proxyrules.Kind{swapKind("github", []string{conditionalHost}, "authorization")},
		Names: []proxyrules.Binding{swapBinding(gitHubReadProfile, "github"), swapBinding(writeProfile, "github"), swapBinding(patName, "github")},
	}
}

// newRepeatRig is a rig on repeatRules whose stand-in answers as the GitHub API host, and whose
// proxy counts broker_airlock_github_calls_total on the registry this returns.
func newRepeatRig(t *testing.T, o Options) (*rig, *metrics.Registry) {
	t.Helper()
	registry := metrics.New()
	o.GitHubCalls = NewGitHubCalls(registry)
	return newServedRig(t, []string{conditionalHost}, repeatRules(), o), registry
}

// installationValue is a bare installation token's value as AirlockValues answers it: the one
// value slot, with the installation its minter answered (requests.AirlockSecret.Installations).
// For installation 0 it is a stored token of no installation.
func installationValue(token string, installation int64) requests.AirlockSecret {
	if installation == 0 {
		return requests.AirlockSecret{Slots: map[string]string{requests.SlotValue: token}}
	}
	return requests.AirlockSecret{
		Slots: map[string]string{requests.SlotValue: token}, Type: "github-app", GitHubValue: githubname.ValueToken,
		Installations: map[string]secrets.Installation{requests.SlotValue: {Account: "acme", ID: installation}},
	}
}

// hold makes g a live grant of the rig's broker (addGrant) whose one name holds token, of
// installation (installationValue).
func (g repeatGrant) hold(r *rig, token string, installation int64) {
	r.addGrant(g.placeholder, g.id, testEnrollID, g.name, token)
	r.grants.setValues(g.id, map[string]requests.AirlockSecret{g.name: installationValue(token, installation)})
}

// holdInstallations makes g a live grant of the rig's broker whose one name is a github-app name
// of two installations: acme's token in acme's slot, whose placeholder is g's, and zed's token in
// zed's slot, whose placeholder is zed. installations is the installation of each slot that the
// value generation names one for.
func (g repeatGrant) holdInstallations(r *rig, zed string, installations map[string]secrets.Installation) {
	conn := testConnection()
	conn.GrantID = g.id
	conn.Names = map[string]requests.AirlockGrantName{
		g.name: {Type: "github-app", Slots: map[string]string{githubAcmeSlot: g.placeholder, githubZedSlot: zed}},
	}
	r.grants.setConnection(g.placeholder, conn)
	r.grants.setValues(g.id, map[string]requests.AirlockSecret{g.name: {
		Type: "github-app", GitHubValue: githubname.ValueInstallations, Installations: installations,
		Slots: map[string]string{githubAcmeSlot: githubAcmeToken, githubZedSlot: githubZedToken},
	}})
}

// client is a command's own client with g's placeholder as its proxy password, pointed at the
// proxy at addr: the rig's own, or a second pod's (secondPod).
func (g repeatGrant) client(r *rig, addr string) *http.Client {
	r.t.Helper()
	return r.clientAt(addr, g.placeholder)
}

// call is one request of g to path on the GitHub API host through client, with g's placeholder in
// Authorization, answered once its call line is written (conditionalRead).
func (g repeatGrant) call(t *testing.T, r *rig, client *http.Client, method, path string) (*http.Response, string) {
	t.Helper()
	return conditionalRead(t, r, client, method, "https://"+conditionalHost+path, http.Header{"Authorization": {"Bearer " + g.placeholder}})
}

// get is g's GET of path through client (call).
func (g repeatGrant) get(t *testing.T, r *rig, client *http.Client, path string) (*http.Response, string) {
	t.Helper()
	return g.call(t, r, client, http.MethodGet, path)
}

// sentAuthorization is the Authorization header the stand-in read on the last request it was sent.
func sentAuthorization(r *rig) string {
	seen := r.requests()
	return seen[len(seen)-1].Header.Get("Authorization")
}

// heldIdentities is how many repeat identities the rig's proxy holds now.
func heldIdentities(r *rig) int {
	calls := r.proxy.githubCalls
	calls.mu.Lock()
	defer calls.mu.Unlock()
	return len(calls.seen)
}

// callSamples is every sample of broker_airlock_github_calls_total that registry holds, by the
// labels the exposition writes it with.
func callSamples(t *testing.T, registry *metrics.Registry) map[string]int {
	t.Helper()
	samples := map[string]int{}
	for line := range strings.Lines(string(registry.Text("broker_airlock_github_calls_total"))) {
		line = strings.TrimSuffix(line, "\n")
		if strings.HasPrefix(line, "#") {
			continue
		}
		series, value, _ := strings.Cut(line, " ")
		labels, named := strings.CutPrefix(series, "broker_airlock_github_calls_total{")
		n, err := strconv.Atoi(value)
		if !named || err != nil {
			t.Fatalf("broker_airlock_github_calls_total holds a line that is no labelled sample of it: %q", line)
		}
		samples["{"+labels] = n
	}
	return samples
}

// callsLabelled is the labels of one sample of broker_airlock_github_calls_total, as the
// exposition writes them.
func callsLabelled(installation, profile string, repeat bool) string {
	return `{installation="` + installation + `",profile="` + profile + `",repeat="` + strconv.FormatBool(repeat) + `"}`
}

// requireCalls fails t unless registry's broker_airlock_github_calls_total holds want, sample for
// sample, and no other sample.
func requireCalls(t *testing.T, registry *metrics.Registry, what string, want map[string]int) {
	t.Helper()
	if got := callSamples(t, registry); !maps.Equal(got, want) {
		t.Fatalf("%s: broker_airlock_github_calls_total = %v; want %v", what, got, want)
	}
}

// requireNoSensitiveLabel fails t unless each sample of broker_airlock_github_calls_total carries
// the labels installation, profile and repeat and no other, in that order, with an installation
// that is a positive number or empty, a profile among profiles and a repeat of true or false; and
// unless no label of any sample holds a string of forbidden: the row's credentials, placeholders,
// grant ids, URLs and account names.
func requireNoSensitiveLabel(t *testing.T, registry *metrics.Registry, profiles []string, forbidden ...string) {
	t.Helper()
	samples := callSamples(t, registry)
	if len(samples) == 0 {
		t.Fatal("broker_airlock_github_calls_total holds no sample to read the labels of")
	}
	for labels := range samples {
		inner := strings.TrimSuffix(strings.TrimPrefix(labels, "{"), "}")
		var names []string
		values := map[string]string{}
		for _, label := range strings.Split(inner, ",") {
			name, quoted, _ := strings.Cut(label, "=")
			value, err := strconv.Unquote(quoted)
			if err != nil {
				t.Fatalf("the sample %s holds a label %q whose value is not quoted: %v", labels, label, err)
			}
			names = append(names, name)
			values[name] = value
		}
		if !slices.Equal(names, []string{"installation", "profile", "repeat"}) {
			t.Errorf("the sample %s carries the labels %v; want installation, profile and repeat alone", labels, names)
		}
		if installation := values["installation"]; installation != "" {
			if id, err := strconv.ParseInt(installation, 10, 64); err != nil || id <= 0 {
				t.Errorf("the sample %s names installation %q; want a positive installation id or none", labels, installation)
			}
		}
		if !slices.Contains(profiles, values["profile"]) {
			t.Errorf("the sample %s names profile %q; want one of the configured names %v", labels, values["profile"], profiles)
		}
		if repeat := values["repeat"]; repeat != "true" && repeat != "false" {
			t.Errorf("the sample %s names repeat %q; want true or false", labels, repeat)
		}
		for _, text := range forbidden {
			if text == "" {
				t.Fatal("a forbidden label text is empty, which every label holds")
			}
			if strings.Contains(labels, text) {
				t.Errorf("the sample %s holds %q, which no label may hold", labels, text)
			}
		}
	}
}

// TestTheMeterCountsARepeatedGetOfOneURL: broker_airlock_github_calls_total counts each call
// GitHub answered once, and a GITHUB_READ REST GET as a repeat when GitHub already answered a
// GITHUB_READ REST GET of the same grant for its exact URL, its escaped path and raw query byte for
// byte, on the same pod in the same UTC hour, the hour each answer arrived in. Two grants that hold
// one token each read one URL twice: two repeats in four calls, and the repeats are GitHub's 304s,
// which the callers get as each grant's own stored 200. Two URLs, a query in another order and an
// escaped path are each a first GET. So is the first GET answered in a new hour, whose
// predecessor's identities are gone at that hour's end, unless GitHub answers it 304: a 304 is a
// repeat whatever hour stored the body it revalidates. So is the first GET on another pod. A remint
// keeps the grant's identity and moves its installation label to the new value generation's. A POST
// and a HEAD, and a GET of another profile, are never repeats, and mark no identity for a GET after
// them.
//
// The negative controls: count every GET as a repeat (githubCalls.count), and "two URLs" fails;
// drop the 304 rule from githubCalls.count, and "a revalidation at an hour's start" fails.
func TestTheMeterCountsARepeatedGetOfOneURL(t *testing.T) {
	installation := strconv.Itoa(repeatInstallation)
	first, repeated := callsLabelled(installation, gitHubReadProfile, false), callsLabelled(installation, gitHubReadProfile, true)
	stored := func(etag, body string) proxyrulestest.Answer {
		return conditionalAnswer(http.StatusOK, http.Header{"Etag": {etag}}, body)
	}

	t.Run("two grants holding one token, each reading one URL twice", func(t *testing.T) {
		r, registry := newRepeatRig(t, Options{})
		readA.hold(r, repeatToken, repeatInstallation)
		readB.hold(r, repeatToken, repeatInstallation)
		a, b := readA.client(r, r.addr), readB.client(r, r.addr)
		r.answerWith(stored(`"a"`, "a's representation"))
		readA.get(t, r, a, repeatURL)
		r.answerWith(stored(`"b"`, "b's representation"))
		readB.get(t, r, b, repeatURL)
		requireCalls(t, registry, "each grant's first GET", map[string]int{first: 2})

		r.answerWith(conditionalAnswer(http.StatusNotModified, nil, ""))
		for _, row := range []struct {
			grant  repeatGrant
			client *http.Client
			body   string
		}{{readA, a, "a's representation"}, {readB, b, "b's representation"}} {
			answer, body := row.grant.get(t, r, row.client, repeatURL)
			lines := r.logs.calls()
			if upstream := lines[len(lines)-1].fields["upstream_status"]; answer.StatusCode != http.StatusOK || body != row.body || upstream != int64(http.StatusNotModified) {
				t.Fatalf("%s's second GET = %d %q, GitHub answering %v; want its own stored 200 for GitHub's 304", row.grant.id, answer.StatusCode, body, upstream)
			}
		}
		for i, seen := range r.requests() {
			if got := seen.Header.Get("Authorization"); got != "Bearer "+repeatToken {
				t.Fatalf("call %d reached GitHub with Authorization %q; want the one token both grants hold", i, got)
			}
		}
		requireCalls(t, registry, "two grants of one token, each reading one URL twice", map[string]int{first: 2, repeated: 2})
	})

	t.Run("two URLs", func(t *testing.T) {
		r, registry := newRepeatRig(t, Options{})
		readA.hold(r, repeatToken, repeatInstallation)
		a := readA.client(r, r.addr)
		r.answerWith(stored(`"url"`, "representation"))
		readA.get(t, r, a, "/repos/acme/widgets")
		readA.get(t, r, a, "/repos/acme/gadgets")
		conditionalValidator(t, r, "", "")
		requireCalls(t, registry, "one grant's GETs of two URLs", map[string]int{first: 2})
	})

	for _, row := range []struct{ name, url, other string }{
		{"a raw query in another order", "/repos/acme/widgets/issues?state=open&sort=created", "/repos/acme/widgets/issues?sort=created&state=open"},
		{"an escaped path", "/repos/acme/widgets/contents/docs%2Fread.md", "/repos/acme/widgets/contents/docs/read.md"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, registry := newRepeatRig(t, Options{})
			readA.hold(r, repeatToken, repeatInstallation)
			a := readA.client(r, r.addr)
			r.answerWith(stored(`"exact"`, "representation"))
			readA.get(t, r, a, row.url)
			readA.get(t, r, a, row.other)
			conditionalValidator(t, r, "", "")
			requireCalls(t, registry, row.name+": the other URL's first GET", map[string]int{first: 2})
			readA.get(t, r, a, row.url)
			conditionalValidator(t, r, `"exact"`, "")
			requireCalls(t, registry, row.name+": the first URL's second GET", map[string]int{first: 2, repeated: 1})
		})
	}

	t.Run("an hour's end", func(t *testing.T) {
		fake := fakeClock()
		r, registry := newRepeatRig(t, Options{Clock: fake})
		readA.hold(r, repeatToken, repeatInstallation)
		a := readA.client(r, r.addr)
		r.answerWith(stored(`"hour"`, "representation"))
		readA.get(t, r, a, repeatURL)
		fake.Advance(59 * time.Minute)
		readA.get(t, r, a, repeatURL)
		requireCalls(t, registry, "a second GET in the same UTC hour", map[string]int{first: 1, repeated: 1})
		if held := heldIdentities(r); held != 1 {
			t.Fatalf("the proxy holds %d repeat identities after one URL's GETs; want 1", held)
		}
		fake.Advance(time.Minute)
		if held := heldIdentities(r); held != 0 {
			t.Fatalf("the proxy holds %d repeat identities of the hour that ended; want none", held)
		}
		readA.get(t, r, a, repeatURL)
		requireCalls(t, registry, "the first GET of the next UTC hour", map[string]int{first: 2, repeated: 1})
	})

	t.Run("a revalidation at an hour's start", func(t *testing.T) {
		const etag, body = `"half-hour"`, "the 09:30 representation"
		fake := fakeClock()
		r, registry := newRepeatRig(t, Options{Clock: fake})
		readA.hold(r, repeatToken, repeatInstallation)
		a := readA.client(r, r.addr)
		var notModified atomic.Int64
		r.answerWith(func(w http.ResponseWriter, request *http.Request, _ proxyrulestest.Request) bool {
			if request.Header.Get("If-None-Match") == etag {
				notModified.Add(1)
				w.WriteHeader(http.StatusNotModified)
				return true
			}
			w.Header().Set("Etag", etag)
			io.WriteString(w, body)
			return true
		})
		fake.Advance(30 * time.Minute)
		readA.get(t, r, a, repeatURL)
		conditionalValidator(t, r, "", "")
		fake.Advance(30 * time.Minute)
		if held := heldIdentities(r); held != 0 {
			t.Fatalf("the proxy holds %d repeat identities of the hour that ended; want none", held)
		}

		answer, got := readA.get(t, r, a, repeatURL)
		conditionalValidator(t, r, etag, "")
		lines := r.logs.calls()
		fields := lines[len(lines)-1].fields
		if answer.StatusCode != http.StatusOK || got != body || fields["upstream_status"] != int64(http.StatusNotModified) || fields["cache"] != "revalidated" {
			t.Fatalf("the 10:00 GET = %d %q, GitHub answering %v, cache %v; want the 09:30 body as a 200 for GitHub's 304", answer.StatusCode, got, fields["upstream_status"], fields["cache"])
		}
		if sent := notModified.Load(); sent != 1 {
			t.Fatalf("the stand-in sent %d 304s; want the one answer to the 10:00 GET's validator", sent)
		}
		requireCalls(t, registry, "a 09:30 GET and its 304 revalidation at 10:00", map[string]int{first: 1, repeated: 1})
	})

	t.Run("two pods", func(t *testing.T) {
		r, registry := newRepeatRig(t, Options{})
		readA.hold(r, repeatToken, repeatInstallation)
		here, there := readA.client(r, r.addr), readA.client(r, secondPod(t, r))
		r.answerWith(stored(`"pod"`, "representation"))
		readA.get(t, r, here, repeatURL)
		readA.get(t, r, there, repeatURL)
		conditionalValidator(t, r, "", "")
		requireCalls(t, registry, "one grant's first GET of one URL on each of two pods", map[string]int{first: 2})
		readA.get(t, r, here, repeatURL)
		readA.get(t, r, there, repeatURL)
		requireCalls(t, registry, "its second GET on each pod", map[string]int{first: 2, repeated: 2})
	})

	t.Run("a remint", func(t *testing.T) {
		const reminted, remintedInstallation = "ghs_the-real-reminted-installation-token", 4242
		r, registry := newRepeatRig(t, Options{})
		readA.hold(r, repeatToken, repeatInstallation)
		a := readA.client(r, r.addr)
		r.answerWith(stored(`"remint"`, "representation"))
		readA.get(t, r, a, repeatURL)
		r.grants.setValues(readA.id, map[string]requests.AirlockSecret{readA.name: installationValue(reminted, remintedInstallation)})
		r.proxy.DropName(readA.name)
		readA.get(t, r, a, repeatURL)
		if got := sentAuthorization(r); got != "Bearer "+reminted {
			t.Fatalf("the GET after the remint reached GitHub with Authorization %q; want the reminted token", got)
		}
		conditionalValidator(t, r, "", "")
		requireCalls(t, registry, "one grant's GET before and after a remint", map[string]int{
			first: 1, callsLabelled(strconv.Itoa(remintedInstallation), gitHubReadProfile, true): 1,
		})
	})

	t.Run("a POST and a HEAD", func(t *testing.T) {
		r, registry := newRepeatRig(t, Options{})
		readA.hold(r, repeatToken, repeatInstallation)
		a := readA.client(r, r.addr)
		r.answerWith(stored(`"method"`, "representation"))
		for range 2 {
			readA.call(t, r, a, http.MethodPost, repeatURL)
			readA.call(t, r, a, http.MethodHead, repeatURL)
		}
		requireCalls(t, registry, "two POSTs and two HEADs of one URL", map[string]int{first: 4})
		readA.get(t, r, a, repeatURL)
		requireCalls(t, registry, "the first GET after them", map[string]int{first: 5})
		readA.get(t, r, a, repeatURL)
		requireCalls(t, registry, "the second GET", map[string]int{first: 5, repeated: 1})
	})

	t.Run("another profile", func(t *testing.T) {
		r, registry := newRepeatRig(t, Options{})
		writeC.hold(r, repeatToken, repeatInstallation)
		readA.hold(r, repeatToken, repeatInstallation)
		c, a := writeC.client(r, r.addr), readA.client(r, r.addr)
		r.answerWith(stored(`"profile"`, "representation"))
		writeC.get(t, r, c, repeatURL)
		writeC.get(t, r, c, repeatURL)
		conditionalValidator(t, r, `"profile"`, "")
		written := callsLabelled(installation, writeProfile, false)
		requireCalls(t, registry, "GITHUB_WRITE's two GETs of one URL", map[string]int{written: 2})
		readA.get(t, r, a, repeatURL)
		conditionalValidator(t, r, "", "")
		requireCalls(t, registry, "GITHUB_READ's first GET of that URL", map[string]int{written: 2, first: 1})
	})
}

// TestRepeatLabelsUseTrustedInstallationAndProfile: a call's installation label is the
// installation of the slot whose token the proxy swapped in, as the value generation it selected
// names it, and its profile label is the configured name the call was handled for. On a github-app
// name of two installations the account the call names selects the slot (bindGitHubAccount). A
// path parameter and an account the grant holds no installation on never become an installation.
// On that name such a call names no account the grant holds, so it is refused before it leaves and
// counted under no label; on a bare token's name, one slot that no account binding reads, it is
// forwarded and labelled with that slot's installation. A slot the generation names no
// installation for is labelled with none, and so is a stored token of no installation. The
// broker's own release of a GitHub profile, in each value form, labels its calls with the
// installation GitHub's mint answered. Each sample carries installation, profile and repeat alone,
// and no label holds a credential, a placeholder, a grant id, a URL or an account name.
//
// The negative control: label a call with the installation of the slot the carried placeholder
// names, before bindGitHubAccount selects (serveBound), and the zed rows fail.
func TestRepeatLabelsUseTrustedInstallationAndProfile(t *testing.T) {
	t.Run("the fake broker's value generations", func(t *testing.T) {
		r, registry := newRepeatRig(t, Options{})
		installations := repeatGrant{id: "grant-installations-d", name: gitHubReadProfile, placeholder: placeholder.Prefix + strings.Repeat("D", placeholder.Length)}
		partial := repeatGrant{id: "grant-installations-e", name: gitHubReadProfile, placeholder: placeholder.Prefix + strings.Repeat("E", placeholder.Length)}
		pat := repeatGrant{id: "grant-pat-f", name: patName, placeholder: placeholder.Prefix + strings.Repeat("F", placeholder.Length)}
		zedOfInstallations := placeholder.Prefix + strings.Repeat("G", placeholder.Length)
		zedOfPartial := placeholder.Prefix + strings.Repeat("H", placeholder.Length)
		installations.holdInstallations(r, zedOfInstallations, map[string]secrets.Installation{
			githubAcmeSlot: {Account: "acme", ID: 11}, githubZedSlot: {Account: "zed", ID: 22},
		})
		partial.holdInstallations(r, zedOfPartial, map[string]secrets.Installation{githubAcmeSlot: {Account: "acme", ID: 33}})
		pat.hold(r, patToken, 0)
		readA.hold(r, repeatToken, repeatInstallation)

		want := map[string]int{}
		for _, row := range []struct {
			grant                     repeatGrant
			path, token, installation string
			status                    int
			code                      string
		}{
			{installations, "/repos/zed/widgets", githubZedToken, "22", 0, ""},
			{installations, "/repos/acme/widgets", githubAcmeToken, "11", 0, ""},
			{installations, "/app/installations/987654321", "", "", http.StatusBadRequest, refusedUnnamed},
			{installations, "/repos/ghost/widgets", "", "", http.StatusForbidden, refusedNotServed},
			{partial, "/repos/zed/widgets", githubZedToken, "", 0, ""},
			{partial, "/repos/acme/widgets", githubAcmeToken, "33", 0, ""},
			{pat, "/user", patToken, "", 0, ""},
			{readA, repeatURL, repeatToken, strconv.Itoa(repeatInstallation), 0, ""},
			{readA, "/app/installations/987654321", repeatToken, strconv.Itoa(repeatInstallation), 0, ""},
			{readA, "/repos/ghost/widgets", repeatToken, strconv.Itoa(repeatInstallation), 0, ""},
		} {
			if row.code != "" {
				sent := len(r.requests())
				answer, body := r.do(row.grant.client(r, r.addr), http.MethodGet, "https://"+conditionalHost+row.path, "", "Authorization", "Bearer "+row.grant.placeholder)
				checkRefused(t, r, row.grant.id+"'s GET "+row.path, answer, body, row.status, row.code)
				if len(r.requests()) != sent {
					t.Fatalf("%s's GET %s reached GitHub; want it refused before it leaves", row.grant.id, row.path)
				}
				continue
			}
			row.grant.get(t, r, row.grant.client(r, r.addr), row.path)
			if got := sentAuthorization(r); got != "Bearer "+row.token {
				t.Fatalf("%s's GET %s reached GitHub with Authorization %q; want the token of the slot the call selects", row.grant.id, row.path, got)
			}
			want[callsLabelled(row.installation, row.grant.name, false)]++
		}
		requireCalls(t, registry, "one GET of each row", want)
		requireNoSensitiveLabel(t, registry, []string{gitHubReadProfile, patName},
			githubAcmeToken, githubZedToken, patToken, repeatToken,
			installations.placeholder, partial.placeholder, pat.placeholder, readA.placeholder, zedOfInstallations, zedOfPartial,
			installations.id, partial.id, pat.id, readA.id,
			"/repos/", "/app/", "/user", "widgets", "987654321", "acme", "zed", "ghost")
	})

	for _, c := range []struct {
		name, value, slot string
	}{
		{"installations", "", requests.SlotGitHubPrefix + "ada"},
		{"token", githubname.ValueToken, requests.SlotValue},
	} {
		t.Run("the broker's release of a profile's "+c.name, func(t *testing.T) {
			registry := metrics.New()
			pr := newProfileRig(t, readProfile(c.value, readOnly, `[{"method": "GET", "pathPrefix": "/repos/"}]`), readWorld(),
				Options{GitHubAPIHost: boundHost, GitHubCalls: NewGitHubCalls(registry)})
			grantID, released := pr.grant(t, profileName, profileTarget)
			held := placeholderOf(t, released, profileName, c.slot)
			client := pr.client(released.ProxyPassword)
			for i := range 2 {
				if answer, body := pr.get(client, "https://"+boundHost+profileRepository, "Authorization", "Bearer "+held); answer.StatusCode != http.StatusOK {
					t.Fatalf("GET %s number %d through the proxy = %d %s; want 200", profileRepository, i+1, answer.StatusCode, body)
				}
			}
			pr.logs.callsAtLeast(t, 2)
			token, swapped := strings.CutPrefix(pr.upstream(0)[0].Header.Get("Authorization"), "Bearer ")
			if !swapped || token == "" || token == held {
				t.Fatal("the call reached the stand-in with no token the proxy swapped in")
			}
			installation := strconv.FormatInt(profileInstallations["ada"], 10)
			requireCalls(t, registry, "the release's two GETs of its target", map[string]int{
				callsLabelled(installation, profileName, false): 1, callsLabelled(installation, profileName, true): 1,
			})
			requireNoSensitiveLabel(t, registry, []string{profileName},
				token, held, released.ProxyPassword, grantID, profileRepository, "proofs", "ada", "acme")
		})
	}
}

// TestAGetAnsweredAfterTheShutdownKeepsNoRepeatIdentity: the proxy's shutdown drops the hour's
// repeat identities and stops the timer armed at the hour's end, and a GITHUB_READ REST GET that
// GitHub answers after it - a call still running as the proxy shut down, which its transport counts
// once GitHub has answered (githubCallTransport) - counts as a call and as no repeat, holds no
// identity and arms no timer, however many such GETs of one URL there are.
//
// The negative control: drop the closed check of githubCalls.repeated, and the GETs after the
// shutdown make a set again, arm its timer at the hour's end, and the second counts as a repeat.
func TestAGetAnsweredAfterTheShutdownKeepsNoRepeatIdentity(t *testing.T) {
	fake := fakeClock()
	r, registry := newRepeatRig(t, Options{Clock: fake})
	readA.hold(r, repeatToken, repeatInstallation)
	fake.Advance(30 * time.Minute)
	hourEnds := fake.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	r.answerWith(conditionalAnswer(http.StatusOK, http.Header{"Etag": {`"shutdown"`}}, "representation"))
	readA.get(t, r, readA.client(r, r.addr), repeatURL)
	if held, armed := heldIdentities(r), fake.Armed(); held != 1 || !slices.Contains(armed, hourEnds) {
		t.Fatalf("after one GET the proxy holds %d repeat identities and the clock holds %v; want one, and the timer at the hour's end %s", held, armed, hourEnds)
	}
	if err := r.proxy.Shutdown(testwait.Context(t)); err != nil {
		t.Fatalf("the proxy's shutdown: %v", err)
	}
	if held, armed := heldIdentities(r), fake.Armed(); held != 0 || slices.Contains(armed, hourEnds) {
		t.Fatalf("after the shutdown the proxy holds %d repeat identities and the clock holds %v; want none, and no timer at %s", held, armed, hourEnds)
	}

	late := httptest.NewRequest(http.MethodGet, "https://"+conditionalHost+repeatURL, nil)
	for range 2 {
		r.proxy.githubCalls.count(githubCall{grant: readA.id, profile: gitHubReadProfile, installation: repeatInstallation}, late, http.StatusOK)
	}
	if held, armed := heldIdentities(r), fake.Armed(); held != 0 || slices.Contains(armed, hourEnds) {
		t.Fatalf("after two GETs GitHub answered after the shutdown the proxy holds %d repeat identities and the clock holds %v; want none, and no timer at %s", held, armed, hourEnds)
	}
	requireCalls(t, registry, "a GET before the shutdown and two GitHub answered after it", map[string]int{
		callsLabelled(strconv.Itoa(repeatInstallation), gitHubReadProfile, false): 3,
	})
}

// TestAnOwnerLookupCountsAsAGitHubCall: each owner lookup GitHub answers, a 404 among them, counts
// on broker_airlock_github_calls_total once, under the profile of the call it was sent for and the
// installation whose token it carried, by the repeat rule of any GITHUB_READ REST GET: a lookup of
// /repositories/{id} is a repeat after that grant's GET of that URL in the same UTC hour, whichever
// installation carried either, and a later GET of that URL by the grant is a repeat after it. A
// lookup the owner cache answers sends nothing and counts nothing. The call a lookup was sent for
// counts as it would without one, GitHub's 404 to it among them. Each slot's GitHubScopes names
// another installation than the value generation's Installations, the source a count takes.
//
// The negative control: proxy-owner-lookup-uncounted, which counts no lookup, and the first row
// counts one call.
func TestAnOwnerLookupCountsAsAGitHubCall(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	stand := routedStand()
	stand.RepositoryIDs["acme/d"] = 104
	rr := newRoutedRigWith(t, newFakeGrants(), Options{GitHubCalls: NewGitHubCalls(registry), Clock: fakeClock()}, stand, appGrant(gitHubReadProfile, "acme", "beta"))
	rr.grants.mu.Lock()
	for _, secret := range rr.grants.values[testGrantID] {
		for slot, scope := range secret.GitHubScopes {
			scope.InstallationID += 90_000
			secret.GitHubScopes[slot] = scope
		}
	}
	rr.grants.mu.Unlock()
	held := rr.holder(gitHubReadProfile, "acme")
	acme := func(repeat bool) string { return callsLabelled("7001", gitHubReadProfile, repeat) }
	beta := func(repeat bool) string { return callsLabelled("7002", gitHubReadProfile, repeat) }
	for _, row := range []struct {
		name, path string
		status     int
		sent       []string
		want       map[string]int
	}{
		{
			"(a) a repository's first call", "/repositories/101/pulls", http.StatusNotFound,
			[]string{"GET /repositories/101 7001", "GET /repositories/101/pulls 7001"},
			map[string]int{acme(false): 2},
		},
		{
			"(b) the same call while the owner cache holds its repository", "/repositories/101/pulls", http.StatusNotFound,
			[]string{"GET /repositories/101/pulls 7001"},
			map[string]int{acme(false): 2, acme(true): 1},
		},
		{
			"(c) a repository the first installation is answered 404 for", "/repositories/1900000202/pulls", http.StatusNotFound,
			[]string{"GET /repositories/1900000202 7001", "GET /repositories/1900000202 7002", "GET /repositories/1900000202/pulls 7002"},
			map[string]int{acme(false): 3, acme(true): 1, beta(true): 1, beta(false): 1},
		},
		{
			"(d) a bare GET of a repository's id", "/repositories/104", http.StatusOK,
			[]string{"GET /repositories/104 7001", "GET /repositories/104 7001"},
			map[string]int{acme(false): 4, acme(true): 2, beta(true): 1, beta(false): 1},
		},
	} {
		from := len(rr.standCalls(0))
		if answer, body := rr.call(http.MethodGet, row.path, "", held); answer.StatusCode != row.status {
			t.Fatalf("%s: GET %s answered %d %q; want %d", row.name, row.path, answer.StatusCode, body, row.status)
		}
		var sent []string
		for _, call := range rr.standCalls(from) {
			sent = append(sent, call.Method+" "+call.Path+" "+strconv.FormatInt(call.Installation, 10))
		}
		if !slices.Equal(sent, row.sent) {
			t.Fatalf("%s: the stand answered %q; want %q", row.name, sent, row.sent)
		}
		requireCalls(t, registry, row.name, row.want)
	}
	requireNoSensitiveLabel(t, registry, []string{gitHubReadProfile},
		rr.tokens["acme"], rr.tokens["beta"], held, rr.holder(gitHubReadProfile, "beta"), testGrantID,
		"/repositories/", "pulls", "1900000202", "acme", "beta")
}
