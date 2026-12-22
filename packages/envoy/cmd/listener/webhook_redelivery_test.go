package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/redeliver"
)

// redeliveryEnv is a getenv over settings, answering "" for any other name, as os.Getenv answers
// an unset variable.
func redeliveryEnv(settings map[string]string) func(string) string {
	return func(name string) string { return settings[name] }
}

// redeliveryOn is ENVOY_WEBHOOK_REDELIVERY on with the App's client ID and key, the least a sweep
// needs, beside extra.
func redeliveryOn(t *testing.T, extra map[string]string) map[string]string {
	t.Helper()
	_, pem := githubtest.Key(t)
	settings := map[string]string{
		webhookRedeliveryEnv:         "on",
		webhookRedeliveryClientIDEnv: "Iv1.settings",
		webhookRedeliveryKeyEnv:      pem,
	}
	for name, value := range extra {
		settings[name] = value
	}
	return settings
}

// ENVOY_WEBHOOK_REDELIVERY is on or off, off when unset or empty; any other value refuses the
// start naming the variable, since a misspelt value would otherwise leave every failed delivery
// unasked without a word. Fails if the sweep starts on a value other than on, or if a misspelling
// is read as off.
func TestWebhookRedeliveryIsOnOrOffAndRefusesAnythingElse(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"", "off"} {
		settings, err := webhookRedeliverySetting(redeliveryEnv(map[string]string{webhookRedeliveryEnv: value}))
		if err != nil || settings != nil {
			t.Errorf("%s=%q: settings %+v, error %v; want the sweep off", webhookRedeliveryEnv, value, settings, err)
		}
	}
	settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, nil)))
	if err != nil || settings == nil || settings.github == nil {
		t.Fatalf("%s=on with a client ID and a key: settings %+v, error %v; want the sweep on", webhookRedeliveryEnv, settings, err)
	}
	for _, value := range []string{"1", "true", "ON", "On", "yes", " on", "on "} {
		on := redeliveryOn(t, map[string]string{webhookRedeliveryEnv: value})
		if settings, err := webhookRedeliverySetting(redeliveryEnv(on)); err == nil || settings != nil || !strings.Contains(err.Error(), webhookRedeliveryEnv+"=") {
			t.Errorf("%s=%q: settings %+v, error %v; want a refusal naming %s", webhookRedeliveryEnv, value, settings, err, webhookRedeliveryEnv)
		}
	}
}

// A sweep that is on reads the client ID it was given, keeps the bucket's unprefixed keys with no
// hook, and calls GitHub's own API with no base set; a deployed build sweeps every
// redeliver.Interval. Fails if the listener drops or alters the client ID its token names, sets a
// hook nobody configured (the sweep would then read none of legion-envoy's records), calls another
// API origin by default, or sweeps on another interval than the package's.
func TestWebhookRedeliveryOnTakesItsDefaults(t *testing.T) {
	t.Parallel()
	settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, map[string]string{webhookRedeliveryClientIDEnv: "  Iv1.settings  "})))
	if err != nil {
		t.Fatalf("%s=on: %v", webhookRedeliveryEnv, err)
	}
	if settings.clientID != "Iv1.settings" || settings.hook != "" || settings.apiBase != "https://api.github.com" {
		t.Errorf("settings: client ID %q, hook %q, API base %q; want Iv1.settings, no hook and https://api.github.com",
			settings.clientID, settings.hook, settings.apiBase)
	}
	if listenerWebhookRedeliveryInterval != redeliver.Interval {
		t.Errorf("a build that sets no interval sweeps every %s, want redeliver.Interval (%s)", listenerWebhookRedeliveryInterval, redeliver.Interval)
	}
}

// The key is read as a PEM, or as the base64 of one, as GKE Secret Sync and a Secret's data each
// hand it over. Fails if either form is refused, which would stop the listener a deployment
// configured with the other.
func TestWebhookRedeliveryReadsTheKeyAsAPEMOrItsBase64(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	for name, key := range map[string]string{
		"PEM":                                 pem,
		"base64 of a PEM":                     base64.StdEncoding.EncodeToString([]byte(pem)),
		"base64 of a PEM ending in a newline": base64.StdEncoding.EncodeToString([]byte(pem)) + "\n",
	} {
		settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, map[string]string{webhookRedeliveryKeyEnv: key})))
		if err != nil || settings == nil || settings.github == nil {
			t.Errorf("a key given as a %s: settings %+v, error %v; want the sweep on", name, settings, err)
		}
	}
}

// On without the App's client ID, or without its key, refuses the start naming the missing
// setting: with no key there is nothing to sign the App's token with, and with no client ID no
// issuer to name in it. Fails if the listener starts a sweep that can make no call GitHub takes.
func TestWebhookRedeliveryOnNeedsTheClientIDAndTheKey(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{webhookRedeliveryClientIDEnv, webhookRedeliveryKeyEnv} {
		for _, value := range []string{"", "   "} {
			settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, map[string]string{missing: value})))
			if err == nil || settings != nil || !strings.Contains(err.Error(), missing) {
				t.Errorf("%s=on with %s=%q: settings %+v, error %v; want a refusal naming %s", webhookRedeliveryEnv, missing, value, settings, err, missing)
			}
		}
	}
}

// A key that cannot be read refuses the start naming ENVOY_WEBHOOK_REDELIVERY_APP_KEY, and the
// refusal quotes no part of the value: a start's error reaches the pod's log, which more people
// read than the Secret. Fails if a refusal names another setting, or carries the key's text in
// any form it was given.
func TestWebhookRedeliveryRefusesAnUnreadableKeyWithoutQuotingIt(t *testing.T) {
	t.Parallel()
	const material = "U0VDUkVUS0VZTUFURVJJQUw" // the base64 of SECRETKEYMATERIAL, less its padding
	for name, key := range map[string]string{
		"text that is no base64":     "not!base64-" + material,
		"base64 of no PEM":           base64.StdEncoding.EncodeToString([]byte("SECRETKEYMATERIAL, no PEM block")),
		"a PEM of no private key":    "-----BEGIN CERTIFICATE-----\n" + material + "=\n-----END CERTIFICATE-----\n",
		"a PEM whose key is garbage": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: []byte("SECRETKEYMATERIAL")})),
	} {
		settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, map[string]string{webhookRedeliveryKeyEnv: key})))
		if err == nil || settings != nil {
			t.Errorf("a key that is %s: settings %+v, error %v; want a refusal", name, settings, err)
			continue
		}
		text := err.Error()
		if !strings.Contains(text, webhookRedeliveryKeyEnv) {
			t.Errorf("a key that is %s: the refusal %q does not name %s", name, text, webhookRedeliveryKeyEnv)
		}
		for _, part := range []string{key, strings.TrimSpace(key), material, "SECRETKEYMATERIAL"} {
			if strings.Contains(text, part) {
				t.Errorf("a key that is %s: the refusal %q quotes the key", name, text)
			}
		}
	}
}

// A hook is a name redeliver.ValidHook takes, kept as given; any other refuses the start naming
// ENVOY_WEBHOOK_REDELIVERY_HOOK. Fails if the listener keeps state under a hook whose keys the
// bucket cannot hold or the App hook's keys would meet, or drops the hook it was given.
func TestWebhookRedeliveryHookIsValidated(t *testing.T) {
	t.Parallel()
	settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, map[string]string{webhookRedeliveryHookEnv: "legion-envoy_2"})))
	if err != nil || settings == nil || settings.hook != "legion-envoy_2" {
		t.Errorf("%s=legion-envoy_2: settings %+v, error %v; want that hook", webhookRedeliveryHookEnv, settings, err)
	}
	for _, hook := range []string{"two words", "a.b", "star*", strings.Repeat("h", 65), "hold", "answers", "gate"} {
		settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, map[string]string{webhookRedeliveryHookEnv: hook})))
		if err == nil || settings != nil || !strings.Contains(err.Error(), webhookRedeliveryHookEnv) {
			t.Errorf("%s=%q: settings %+v, error %v; want a refusal naming %s", webhookRedeliveryHookEnv, hook, settings, err, webhookRedeliveryHookEnv)
		}
	}
}

// The API base is an absolute http(s) URL with a host and nothing a request's error would carry
// into the log: a user, a password, a query or a fragment. Any other refuses the start naming
// ENVOY_WEBHOOK_REDELIVERY_GITHUB_API_BASE, quoting no password. Fails if the listener takes a
// base the REST client cannot call, or one whose credential each failed call would log.
func TestWebhookRedeliveryAPIBaseIsAnHTTPURLWithAHostAndNoCredential(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"https://ghe.example.com/api/v3", "http://127.0.0.1:8080"} {
		settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, map[string]string{webhookRedeliveryAPIBaseEnv: base})))
		if err != nil || settings == nil || settings.apiBase != base {
			t.Errorf("%s=%q: settings %+v, error %v; want that base", webhookRedeliveryAPIBaseEnv, base, settings, err)
		}
	}
	const secretPart = "hunter2pass"
	for _, base := range []string{
		"api.github.com",
		"ftp://api.github.com",
		"https://",
		"https:///repos",
		"https://user:" + secretPart + "@api.github.com",
		"https://" + secretPart + "@api.github.com",
		"https://api.github.com/x@" + secretPart,
		"https://api.github.com/?token=" + secretPart,
		"https://api.github.com/?",
		"https://api.github.com/#" + secretPart,
		"https://api.github.com/" + "\x7f",
	} {
		settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, map[string]string{webhookRedeliveryAPIBaseEnv: base})))
		if err == nil || settings != nil || !strings.Contains(err.Error(), webhookRedeliveryAPIBaseEnv) {
			t.Errorf("%s=%q: settings %+v, error %v; want a refusal naming %s", webhookRedeliveryAPIBaseEnv, base, settings, err, webhookRedeliveryAPIBaseEnv)
			continue
		}
		if strings.Contains(err.Error(), secretPart) {
			t.Errorf("%s=%q: the refusal %q quotes the credential", webhookRedeliveryAPIBaseEnv, base, err)
		}
	}
}

// A setting the sweep alone reads, set while ENVOY_WEBHOOK_REDELIVERY is unset or off, refuses
// the start naming both, so a configuration applied in part (the key rolled out, the switch not)
// is loud rather than a listener that sweeps nothing; the key's refusal names it and quotes none
// of it. Fails if such a listener starts, or its refusal leaves out the switch it needs.
func TestWebhookRedeliverySettingsSetWhileOffRefuseTheStart(t *testing.T) {
	t.Parallel()
	const material = "U0VDUkVUS0VZTUFURVJJQUw" // the base64 of SECRETKEYMATERIAL, less its padding
	key := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: []byte("SECRETKEYMATERIAL")}))
	for _, name := range webhookRedeliveryOnlySettings {
		value := "set"
		if name == webhookRedeliveryKeyEnv {
			value = key
		}
		for _, sweep := range []string{"", "off"} {
			settings, err := webhookRedeliverySetting(redeliveryEnv(map[string]string{webhookRedeliveryEnv: sweep, name: value}))
			if err == nil || settings != nil {
				t.Errorf("%s with %s=%q: settings %+v, error %v; want a refusal", name, webhookRedeliveryEnv, sweep, settings, err)
				continue
			}
			text := err.Error()
			if !strings.Contains(text, name) || !strings.Contains(text, webhookRedeliveryEnv+"=on") {
				t.Errorf("%s with %s=%q: the refusal %q names neither the setting nor %s=on", name, webhookRedeliveryEnv, sweep, text, webhookRedeliveryEnv)
			}
			if strings.Contains(text, material) {
				t.Errorf("%s with %s=%q: the refusal %q quotes the key", name, webhookRedeliveryEnv, sweep, text)
			}
		}
	}
	// A blank value is no setting, as it is for every other optional setting the listener reads.
	if settings, err := webhookRedeliverySetting(redeliveryEnv(map[string]string{webhookRedeliveryHookEnv: "  "})); err != nil || settings != nil {
		t.Errorf("a blank %s with the sweep off: settings %+v, error %v; want the sweep off", webhookRedeliveryHookEnv, settings, err)
	}
}

// appKeyFileSetting is the setting that names the file holding the App's key, spelled out as a
// deployment's manifest spells it: a rename would leave that manifest's setting unread.
const appKeyFileSetting = "ENVOY_WEBHOOK_REDELIVERY_APP_KEY_FILE"

// secondAppKey is a second App key, the one a key file rotates to from githubtest.Key's, made once
// per test binary as that one is.
var secondAppKey = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })

// rotatedAppKey is secondAppKey and its PEM.
func rotatedAppKey(t testing.TB) (*rsa.PrivateKey, string) {
	t.Helper()
	key, err := secondAppKey()
	if err != nil {
		t.Fatalf("generate a second App key: %v", err)
	}
	return key, string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

// publicKeySHA256 is the first 8 hex digits of the SHA-256 of key's public half in PKIX DER, which
// `openssl pkey -in key.pem -pubout -outform DER | sha256sum` begins with.
func publicKeySHA256(t testing.TB, key *rsa.PrivateKey) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatalf("marshal the App key's public half: %v", err)
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:4])
}

// writeAppKeyFile puts text in the file at path in one rename, as the kubelet swaps a mounted
// Secret's files, so no read finds the file half written.
func writeAppKeyFile(t testing.TB, path, text string) {
	t.Helper()
	next := path + ".next"
	if err := os.WriteFile(next, []byte(text), 0o600); err != nil {
		t.Fatalf("write the App key file: %v", err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatalf("move the App key file into place: %v", err)
	}
}

// appKeyFileOn is the sweep on with its key in the file at path, no
// ENVOY_WEBHOOK_REDELIVERY_APP_KEY, and GitHub at base.
func appKeyFileOn(t *testing.T, path, base string) map[string]string {
	t.Helper()
	return redeliveryOn(t, map[string]string{webhookRedeliveryKeyEnv: "", appKeyFileSetting: path, webhookRedeliveryAPIBaseEnv: base})
}

// sweepLogger is a JSON logger over a buffer the test reads while the sweep's requests write it.
func sweepLogger() (*slog.Logger, *lockedBuffer) {
	logs := &lockedBuffer{}
	return slog.New(slog.NewJSONHandler(logs, nil)), logs
}

// signingGitHub stands in for GitHub's listing of the App webhook's deliveries: it answers each
// listing with no attempt and keeps the App JWT each request carried, so a test reads which key
// signed each request (signedBy).
type signingGitHub struct {
	server *httptest.Server
	mu     sync.Mutex
	tokens []string
}

func newSigningGitHub(t *testing.T) *signingGitHub {
	t.Helper()
	g := &signingGitHub{}
	g.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		g.mu.Lock()
		g.tokens = append(g.tokens, token)
		g.mu.Unlock()
		if r.Method != http.MethodGet || r.URL.Path != "/app/hook/deliveries" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	}))
	t.Cleanup(g.server.Close)
	return g
}

// URL is the API origin the sweep is pointed at.
func (g *signingGitHub) URL() string { return g.server.URL }

// Tokens is the App JWT of every request served so far, in the order they came.
func (g *signingGitHub) Tokens() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.tokens...)
}

// signedBy is the index of the key among keys whose public half the App JWT token verifies
// against, and -1 when none does.
func signedBy(token string, keys ...*rsa.PrivateKey) int {
	for i, key := range keys {
		if _, ok := githubtest.JWTIssuer(token, &key.PublicKey); ok {
			return i
		}
	}
	return -1
}

// listThrough sends github one listing request through gh, the sweep's GitHub, as a sweep sends
// its first, and returns the App JWT the request carried.
func listThrough(t *testing.T, gh redeliver.GitHub, github *signingGitHub) string {
	t.Helper()
	before := len(github.Tokens())
	if _, err := gh.DeliveryPage(context.Background(), "failure", ""); err != nil {
		t.Fatalf("list the App webhook's failed deliveries: %v", err)
	}
	tokens := github.Tokens()
	if len(tokens) != before+1 {
		t.Fatalf("one listing sent GitHub %d requests, want 1", len(tokens)-before)
	}
	return tokens[before]
}

// keyLines are the log lines of level whose message holds message.
func keyLines(t *testing.T, logs *lockedBuffer, level, message string) []map[string]any {
	t.Helper()
	var matched []map[string]any
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if msg, _ := line["msg"].(string); line["level"] == level && strings.Contains(msg, message) {
			matched = append(matched, line)
		}
	}
	return matched
}

// requireNoKeyText fails t when output carries any full line of keyPEM's body, or the head of its
// base64: a log reaches more readers than the Secret does.
func requireNoKeyText(t *testing.T, output string, keyPEMs ...string) {
	t.Helper()
	for _, keyPEM := range keyPEMs {
		parts := []string{base64.StdEncoding.EncodeToString([]byte(keyPEM))[:40]}
		lines := strings.Split(strings.TrimSpace(keyPEM), "\n")
		for _, line := range lines[1 : len(lines)-1] {
			if len(line) == 64 {
				parts = append(parts, line)
			}
		}
		for _, part := range parts {
			if strings.Contains(output, part) {
				t.Fatalf("the output carries the App's key (%d bytes of it)", len(part))
			}
		}
	}
}

// ENVOY_WEBHOOK_REDELIVERY_APP_KEY_FILE names a file holding the App's key in either form
// ENVOY_WEBHOOK_REDELIVERY_APP_KEY takes, a PEM or its base64, and the sweep signs with that key.
// Fails if either form in a file is refused, or the sweep signs with anything but the file's key.
func TestWebhookRedeliveryReadsItsKeyFromAFileInEitherForm(t *testing.T) {
	t.Parallel()
	key, keyPEM := githubtest.Key(t)
	github := newSigningGitHub(t)
	for name, text := range map[string]string{
		"PEM":                                 keyPEM,
		"base64 of a PEM ending in a newline": base64.StdEncoding.EncodeToString([]byte(keyPEM)) + "\n",
	} {
		path := filepath.Join(t.TempDir(), "private-key.pem")
		writeAppKeyFile(t, path, text)
		settings, err := webhookRedeliverySetting(redeliveryEnv(appKeyFileOn(t, path, github.URL())))
		if err != nil || settings == nil {
			t.Errorf("a key file holding a %s: settings %+v, error %v; want the sweep on", name, settings, err)
			continue
		}
		logger, _ := sweepLogger()
		if token := listThrough(t, newWebhookRedeliverySweeper(settings, nil, 1, logger).GitHub, github); signedBy(token, key) != 0 {
			t.Errorf("a key file holding a %s: the sweep's request is not signed with the file's key", name)
		}
	}
}

// The key comes from ENVOY_WEBHOOK_REDELIVERY_APP_KEY or from the file
// ENVOY_WEBHOOK_REDELIVERY_APP_KEY_FILE names, never both: both set refuses the start naming both,
// neither refuses it naming both, and the file's setting set while the sweep is off refuses it as
// the sweep's other settings do. Fails if the listener picks one of two keys it was given, starts
// with neither, or ignores a key file set without the switch.
func TestWebhookRedeliveryTakesItsKeyFromTheSettingOrTheFileNeverBoth(t *testing.T) {
	t.Parallel()
	_, keyPEM := githubtest.Key(t)
	path := filepath.Join(t.TempDir(), "private-key.pem")
	writeAppKeyFile(t, path, keyPEM)
	for name, env := range map[string]map[string]string{
		"both":    redeliveryOn(t, map[string]string{appKeyFileSetting: path}),
		"neither": redeliveryOn(t, map[string]string{webhookRedeliveryKeyEnv: ""}),
	} {
		settings, err := webhookRedeliverySetting(redeliveryEnv(env))
		if err == nil || settings != nil {
			t.Errorf("%s of %s and %s set: settings %+v, error %v; want a refusal", name, webhookRedeliveryKeyEnv, appKeyFileSetting, settings, err)
			continue
		}
		if text := strings.ReplaceAll(err.Error(), appKeyFileSetting, ""); !strings.Contains(err.Error(), appKeyFileSetting) || !strings.Contains(text, webhookRedeliveryKeyEnv) {
			t.Errorf("%s of %s and %s set: the refusal %q does not name both", name, webhookRedeliveryKeyEnv, appKeyFileSetting, err)
		}
	}
	for _, sweep := range []string{"", "off"} {
		settings, err := webhookRedeliverySetting(redeliveryEnv(map[string]string{webhookRedeliveryEnv: sweep, appKeyFileSetting: path}))
		if err == nil || settings != nil || !strings.Contains(err.Error(), appKeyFileSetting) || !strings.Contains(err.Error(), webhookRedeliveryEnv+"=on") {
			t.Errorf("%s with %s=%q: settings %+v, error %v; want a refusal naming it and %s=on", appKeyFileSetting, webhookRedeliveryEnv, sweep, settings, err, webhookRedeliveryEnv)
		}
	}
}

// A key file the start cannot read, or whose contents hold no key, refuses the start naming the
// setting and the path, quoting none of the contents; a key put where the path belongs refuses it
// without naming the value, since every line about the file names its path. Fails if the listener
// starts with no key, leaves the setting or the path out of the refusal, or quotes a key.
func TestWebhookRedeliveryRefusesAKeyFileItCannotReadNamingThePathAndNoKey(t *testing.T) {
	t.Parallel()
	const material = "U0VDUkVUS0VZTUFURVJJQUw" // the base64 of SECRETKEYMATERIAL, less its padding
	dir := t.TempDir()
	for name, contents := range map[string]*string{
		"absent":                     nil,
		"empty":                      new(""),
		"base64 of no PEM":           new(base64.StdEncoding.EncodeToString([]byte("SECRETKEYMATERIAL, no PEM block"))),
		"a PEM whose key is garbage": new(string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: []byte("SECRETKEYMATERIAL")}))),
	} {
		path := filepath.Join(dir, strings.ReplaceAll(name, " ", "-")+".pem")
		if contents != nil {
			writeAppKeyFile(t, path, *contents)
		}
		settings, err := webhookRedeliverySetting(redeliveryEnv(appKeyFileOn(t, path, "")))
		if err == nil || settings != nil {
			t.Errorf("a key file that is %s: settings %+v, error %v; want a refusal", name, settings, err)
			continue
		}
		if text := err.Error(); !strings.Contains(text, appKeyFileSetting) || !strings.Contains(text, path) {
			t.Errorf("a key file that is %s: the refusal %q does not name %s and the path %s", name, text, appKeyFileSetting, path)
		}
		for _, part := range []string{material, "SECRETKEYMATERIAL"} {
			if strings.Contains(err.Error(), part) {
				t.Errorf("a key file that is %s: the refusal %q quotes its contents", name, err)
			}
		}
	}
	_, keyPEM := githubtest.Key(t)
	for name, value := range map[string]string{
		"PEM":             keyPEM,
		"base64 of a PEM": base64.StdEncoding.EncodeToString([]byte(keyPEM)),
	} {
		settings, err := webhookRedeliverySetting(redeliveryEnv(appKeyFileOn(t, value, "")))
		if err == nil || settings != nil || !strings.Contains(err.Error(), appKeyFileSetting) {
			t.Errorf("a %s put where %s's path belongs: settings %+v, error %v; want a refusal naming the setting", name, appKeyFileSetting, settings, err)
			continue
		}
		requireNoKeyText(t, err.Error(), keyPEM)
	}
}

// The sweep reads its key file again at its requests: once the file holds another key, the next
// request is signed with it, with no restart, and one INFO line says the key changed, naming the
// file and the two keys by their public halves' SHA-256, and no byte of either key. Fails if the
// sweep keeps the key it read at the start, says nothing of the change, says it twice, or logs a
// key.
func TestWebhookRedeliveryRereadsItsKeyFileAndSignsWithARotatedKey(t *testing.T) {
	t.Parallel()
	oldKey, oldPEM := githubtest.Key(t)
	newKey, newPEM := rotatedAppKey(t)
	github := newSigningGitHub(t)
	path := filepath.Join(t.TempDir(), "private-key.pem")
	writeAppKeyFile(t, path, oldPEM)
	settings, err := webhookRedeliverySetting(redeliveryEnv(appKeyFileOn(t, path, github.URL())))
	if err != nil {
		t.Fatalf("read the sweep's settings: %v", err)
	}
	logger, logs := sweepLogger()
	gh := newWebhookRedeliverySweeper(settings, nil, 1, logger).GitHub
	for range 2 {
		if by := signedBy(listThrough(t, gh, github), oldKey, newKey); by != 0 {
			t.Fatalf("before the rotation a request is signed by key %d, want 0, the key the file held at the start", by)
		}
	}
	const changed = "webhook redelivery App key changed"
	if lines := keyLines(t, logs, "INFO", changed); len(lines) != 0 {
		t.Fatalf("the sweep says the key changed while the file held the same key: %v", lines)
	}
	// The file now holds the new key, as the base64 of its PEM.
	writeAppKeyFile(t, path, base64.StdEncoding.EncodeToString([]byte(newPEM)))
	for i := range 3 {
		if by := signedBy(listThrough(t, gh, github), oldKey, newKey); by != 1 {
			t.Fatalf("request %d after the rotation is signed by key %d, want 1, the key the file holds now", i+1, by)
		}
	}
	lines := keyLines(t, logs, "INFO", changed)
	if len(lines) != 1 {
		t.Fatalf("the sweep logged %d INFO lines that the key changed, want 1:\n%s", len(lines), logs.String())
	}
	if line := lines[0]; line["key_file"] != path || line["public_key_sha256"] != publicKeySHA256(t, newKey) || line["previous_public_key_sha256"] != publicKeySHA256(t, oldKey) {
		t.Errorf("the change line does not name the file %s, the new key %s and the old key %s: %v",
			path, publicKeySHA256(t, newKey), publicKeySHA256(t, oldKey), line)
	}
	requireNoKeyText(t, logs.String(), oldPEM, newPEM)
}

// A rewrite of the key file that holds no key, and a file the sweep cannot read, keep the last key
// that read: every request is still signed with it, and one WARN naming the file says so for each
// change of the file, however many requests read it. A good key after that is swapped in. Fails if
// a bad rewrite stops the sweep's requests or changes their key, a WARN repeats for an unchanged
// file or is missing for a changed one, or a WARN quotes the file's contents.
func TestWebhookRedeliveryKeepsTheLastGoodKeyWhileItsKeyFileHoldsNone(t *testing.T) {
	t.Parallel()
	oldKey, oldPEM := githubtest.Key(t)
	newKey, newPEM := rotatedAppKey(t)
	github := newSigningGitHub(t)
	path := filepath.Join(t.TempDir(), "private-key.pem")
	writeAppKeyFile(t, path, oldPEM)
	settings, err := webhookRedeliverySetting(redeliveryEnv(appKeyFileOn(t, path, github.URL())))
	if err != nil {
		t.Fatalf("read the sweep's settings: %v", err)
	}
	logger, logs := sweepLogger()
	gh := newWebhookRedeliverySweeper(settings, nil, 1, logger).GitHub
	if by := signedBy(listThrough(t, gh, github), oldKey, newKey); by != 0 {
		t.Fatalf("the first request is signed by key %d, want 0", by)
	}
	const kept = "webhook redelivery App key file holds no key the sweep can read"
	garbage := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: []byte("SECRETKEYMATERIAL")}))
	for i, change := range []struct {
		name  string
		apply func()
	}{
		{"a PEM whose key is garbage", func() { writeAppKeyFile(t, path, garbage) }},
		{"text that is no key", func() { writeAppKeyFile(t, path, "not a key") }},
		{"no file", func() {
			if err := os.Remove(path); err != nil {
				t.Fatalf("remove the key file: %v", err)
			}
		}},
	} {
		change.apply()
		for range 3 {
			if by := signedBy(listThrough(t, gh, github), oldKey, newKey); by != 0 {
				t.Fatalf("with %s a request is signed by key %d, want 0, the last key the file held", change.name, by)
			}
		}
		warnings := keyLines(t, logs, "WARN", kept)
		if len(warnings) != i+1 {
			t.Fatalf("after %d bad changes of the file, the last %s, the sweep logged %d WARN lines, want %d:\n%s", i+1, change.name, len(warnings), i+1, logs.String())
		}
		if line := warnings[i]; line["key_file"] != path || line["public_key_sha256"] != publicKeySHA256(t, oldKey) {
			t.Errorf("the WARN for %s does not name the file %s and the key kept %s: %v", change.name, path, publicKeySHA256(t, oldKey), line)
		}
	}
	writeAppKeyFile(t, path, newPEM)
	if by := signedBy(listThrough(t, gh, github), oldKey, newKey); by != 1 {
		t.Fatalf("once the file holds a key again a request is signed by key %d, want 1", by)
	}
	for _, part := range []string{"U0VDUkVUS0VZTUFURVJJQUw", "SECRETKEYMATERIAL", "not a key"} {
		if strings.Contains(logs.String(), part) {
			t.Errorf("the log quotes the file's contents %q:\n%s", part, logs.String())
		}
	}
}

// The sweep's GitHub client is swapped while requests use it: requests from many goroutines while
// the file changes key every few of them each go out signed with one of the two keys, and the race
// detector finds no unsynchronised read of the client. Fails, under -race, if the swap and a request
// touch the client without a lock between them, or if a request goes out with no key.
func TestWebhookRedeliveryKeyFileSwapIsSafeUnderConcurrentRequests(t *testing.T) {
	t.Parallel()
	oldKey, oldPEM := githubtest.Key(t)
	newKey, newPEM := rotatedAppKey(t)
	github := newSigningGitHub(t)
	path := filepath.Join(t.TempDir(), "private-key.pem")
	writeAppKeyFile(t, path, oldPEM)
	settings, err := webhookRedeliverySetting(redeliveryEnv(appKeyFileOn(t, path, github.URL())))
	if err != nil {
		t.Fatalf("read the sweep's settings: %v", err)
	}
	logger, _ := sweepLogger()
	gh := newWebhookRedeliverySweeper(settings, nil, 1, logger).GitHub
	const workers, each, swaps = 8, 25, 40
	failures := make(chan error, workers*each)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range each {
				if _, err := gh.DeliveryPage(context.Background(), "failure", ""); err != nil {
					failures <- err
				}
			}
		})
	}
	for i := range swaps {
		writeAppKeyFile(t, path, []string{newPEM, oldPEM}[i%2])
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Errorf("a request while the key changed failed: %v", err)
	}
	tokens := github.Tokens()
	if len(tokens) != workers*each {
		t.Fatalf("GitHub got %d requests, want %d", len(tokens), workers*each)
	}
	for i, token := range tokens {
		if signedBy(token, oldKey, newKey) < 0 {
			t.Errorf("request %d is signed with neither key", i)
		}
	}
	writeAppKeyFile(t, path, newPEM)
	if by := signedBy(listThrough(t, gh, github), oldKey, newKey); by != 1 {
		t.Errorf("after the last change a request is signed by key %d, want 1", by)
	}
}
