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
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func redeliveryEnv(settings map[string]string) func(string) string {
	return func(name string) string { return settings[name] }
}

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
	if listenerWebhookRedeliveryHoldBackoff != redeliver.HoldBackoff || redeliver.HoldBackoff != time.Minute {
		t.Errorf("a build that sets no hold backoff holds a first refusal at least %s, want redeliver.HoldBackoff (%s), one minute", listenerWebhookRedeliveryHoldBackoff, redeliver.HoldBackoff)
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
	const material = "U0VDUkVUS0VZTUFURVJJQUw"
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
// bucket cannot hold or the App hook's keys would meet, or drops the hook it was given. "answers"
// is a hook now: the App hook keeps no answers keys, and the sweep ignores the one an older build
// left (TestTheSweepIgnoresAnAnswersCheckpoint).
func TestWebhookRedeliveryHookIsValidated(t *testing.T) {
	t.Parallel()
	for _, hook := range []string{"legion-envoy_2", "answers"} {
		settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, map[string]string{webhookRedeliveryHookEnv: hook})))
		if err != nil || settings == nil || settings.hook != hook {
			t.Errorf("%s=%s: settings %+v, error %v; want that hook", webhookRedeliveryHookEnv, hook, settings, err)
		}
	}
	for _, hook := range []string{"two words", "a.b", "star*", strings.Repeat("h", 65), "hold", "gate", "lease"} {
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
	const material = "U0VDUkVUS0VZTUFURVJJQUw"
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
	if settings, err := webhookRedeliverySetting(redeliveryEnv(map[string]string{webhookRedeliveryHookEnv: "  "})); err != nil || settings != nil {
		t.Errorf("a blank %s with the sweep off: settings %+v, error %v; want the sweep off", webhookRedeliveryHookEnv, settings, err)
	}
}

const appKeyFileSetting = "ENVOY_WEBHOOK_REDELIVERY_APP_KEY_FILE"

var secondAppKey = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })

func rotatedAppKey(t testing.TB) (*rsa.PrivateKey, string) {
	t.Helper()
	key, err := secondAppKey()
	if err != nil {
		t.Fatalf("generate a second App key: %v", err)
	}
	return key, string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
}

func publicKeySHA256(t testing.TB, key *rsa.PrivateKey) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatalf("marshal the App key's public half: %v", err)
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:4])
}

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

func appKeyFileOn(t *testing.T, path, base string) map[string]string {
	t.Helper()
	return redeliveryOn(t, map[string]string{webhookRedeliveryKeyEnv: "", appKeyFileSetting: path, webhookRedeliveryAPIBaseEnv: base})
}

func sweepLogger() (*slog.Logger, *lockedBuffer) {
	logs := &lockedBuffer{}
	return slog.New(slog.NewJSONHandler(logs, nil)), logs
}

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

func signedBy(token string, keys ...*rsa.PrivateKey) int {
	for i, key := range keys {
		if _, ok := githubtest.JWTIssuer(token, &key.PublicKey); ok {
			return i
		}
	}
	return -1
}

func listThrough(t *testing.T, gh redeliver.GitHub, github *signingGitHub) string {
	t.Helper()
	before := len(github.Tokens())
	if _, err := gh.DeliveryPage(context.Background(), ""); err != nil {
		t.Fatalf("list the App webhook's deliveries: %v", err)
	}
	tokens := github.Tokens()
	if len(tokens) != before+1 {
		t.Fatalf("one listing sent GitHub %d requests, want 1", len(tokens)-before)
	}
	return tokens[before]
}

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
	const material = "U0VDUkVUS0VZTUFURVJJQUw"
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

func openKeySweep(t *testing.T, sweeper *redeliver.Sweeper) {
	t.Helper()
	if _, err := sweeper.Open(context.Background()); err == nil {
		t.Fatalf("the sweep's Open over a client that never connected succeeded")
	}
}

// The sweep reads its key file again at the start of each sweep: once the file holds another key,
// a request of the sweep under way keeps the key it started with, and the requests of the next
// sweep are signed with the new one, with no restart; one INFO line says the key changed, naming
// the file and the two keys by their public halves' SHA-256, and no byte of either key. Fails if
// the sweep keeps the key it read at the start, reads the file between its requests, says nothing
// of the change, says it twice, or logs a key.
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
	sweeper := newWebhookRedeliverySweeper(settings, &bus.Client{}, 1, logger)
	for range 2 {
		openKeySweep(t, sweeper)
		if by := signedBy(listThrough(t, sweeper.GitHub, github), oldKey, newKey); by != 0 {
			t.Fatalf("before the rotation a request is signed by key %d, want 0, the key the file held at the start", by)
		}
	}
	const changed = "webhook redelivery App key changed"
	if lines := keyLines(t, logs, "INFO", changed); len(lines) != 0 {
		t.Fatalf("the sweep says the key changed while the file held the same key: %v", lines)
	}
	writeAppKeyFile(t, path, base64.StdEncoding.EncodeToString([]byte(newPEM)))
	if by := signedBy(listThrough(t, sweeper.GitHub, github), oldKey, newKey); by != 0 {
		t.Fatalf("a request of the sweep under way when the file changed is signed by key %d, want 0: it read the file between the sweep's gate check and its send", by)
	}
	for i := range 3 {
		openKeySweep(t, sweeper)
		if by := signedBy(listThrough(t, sweeper.GitHub, github), oldKey, newKey); by != 1 {
			t.Fatalf("the request of sweep %d after the rotation is signed by key %d, want 1, the key the file holds now", i+1, by)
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
	sweeper := newWebhookRedeliverySweeper(settings, &bus.Client{}, 1, logger)
	openKeySweep(t, sweeper)
	if by := signedBy(listThrough(t, sweeper.GitHub, github), oldKey, newKey); by != 0 {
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
			openKeySweep(t, sweeper)
			if by := signedBy(listThrough(t, sweeper.GitHub, github), oldKey, newKey); by != 0 {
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
	openKeySweep(t, sweeper)
	if by := signedBy(listThrough(t, sweeper.GitHub, github), oldKey, newKey); by != 1 {
		t.Fatalf("once the file holds a key again a request is signed by key %d, want 1", by)
	}
	for _, part := range []string{"U0VDUkVUS0VZTUFURVJJQUw", "SECRETKEYMATERIAL", "not a key"} {
		if strings.Contains(logs.String(), part) {
			t.Errorf("the log quotes the file's contents %q:\n%s", part, logs.String())
		}
	}
}

// conditionalGitHub answers the App webhook's listing as GitHub answers a conditional read: in full,
// a 200 with an ETag, and 304 to a request whose If-None-Match names that ETag. It keeps the App
// JWT of every request, and counts the full answers, which count against the App's rate limit, and
// the 304s, which do not.
type conditionalGitHub struct {
	server            *httptest.Server
	mu                sync.Mutex
	tokens            []string
	full, notModified int
}

const conditionalListingETag = `"listing-unchanged"`

func newConditionalGitHub(t *testing.T) *conditionalGitHub {
	t.Helper()
	g := &conditionalGitHub{}
	g.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		g.mu.Lock()
		defer g.mu.Unlock()
		g.tokens = append(g.tokens, token)
		if r.Method != http.MethodGet || r.URL.Path != "/app/hook/deliveries" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", conditionalListingETag)
		if r.Header.Get("If-None-Match") == conditionalListingETag {
			g.notModified++
			w.WriteHeader(http.StatusNotModified)
			return
		}
		g.full++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("[]"))
	}))
	t.Cleanup(g.server.Close)
	return g
}

func (g *conditionalGitHub) answered() (last string, full, notModified int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.tokens) > 0 {
		last = g.tokens[len(g.tokens)-1]
	}
	return last, g.full, g.notModified
}

// A rotation of the key file keeps the sweep's conditional reads, as main's Dispatch kept one cache
// of them for its whole process (startup.gitHubConditional, which its sweep's App client read
// through): the listing after the rotation names the ETag of the answer kept before it, so GitHub
// answers 304, which does not count against the App's rate limit. A cache dropped with the old
// key's client sends the listing unconditional, and GitHub answers it in full, a 200 that counts.
// Here the listing does not change: before the rotation GitHub answers it once in full and once
// 304, and after it, signed with the new key, 304 again, with no second full answer. Fails if the
// rotation drops the kept answers.
func TestWebhookRedeliveryKeepsItsConditionalReadsAcrossAKeyRotation(t *testing.T) {
	t.Parallel()
	oldKey, oldPEM := githubtest.Key(t)
	newKey, newPEM := rotatedAppKey(t)
	github := newConditionalGitHub(t)
	path := filepath.Join(t.TempDir(), "private-key.pem")
	writeAppKeyFile(t, path, oldPEM)
	settings, err := webhookRedeliverySetting(redeliveryEnv(appKeyFileOn(t, path, github.server.URL)))
	if err != nil {
		t.Fatalf("read the sweep's settings: %v", err)
	}
	logger, _ := sweepLogger()
	sweeper := newWebhookRedeliverySweeper(settings, &bus.Client{}, 1, logger)
	list := func() string {
		t.Helper()
		if _, err := sweeper.GitHub.DeliveryPage(context.Background(), ""); err != nil {
			t.Fatalf("list the App webhook's deliveries: %v", err)
		}
		last, _, _ := github.answered()
		return last
	}
	openKeySweep(t, sweeper)
	list()
	if by := signedBy(list(), oldKey, newKey); by != 0 {
		t.Fatalf("UNKNOWN: before the rotation the listing is signed by key %d, want 0", by)
	}
	if _, full, notModified := github.answered(); full != 1 || notModified != 1 {
		t.Fatalf("UNKNOWN: before the rotation GitHub answered %d listings in full and %d with 304, want 1 and 1: no conditional read to keep", full, notModified)
	}
	writeAppKeyFile(t, path, newPEM)
	openKeySweep(t, sweeper)
	if by := signedBy(list(), oldKey, newKey); by != 1 {
		t.Fatalf("UNKNOWN: after the rotation the listing is signed by key %d, want 1: the sweep did not take the new key", by)
	}
	if _, full, notModified := github.answered(); full != 1 || notModified != 2 {
		t.Fatalf("after the key rotation GitHub answered %d listings in full and %d with 304, want 1 and 2: the rotation dropped the kept answer, so the listing went out unconditional, a full answer that counts against the App's rate limit where main's kept cache got a 304",
			full, notModified)
	}
}

// A listener started later sends the first page of the delivery listing with the ETag an earlier
// listener kept in the redelivery bucket (redeliver.ListingValidator), so GitHub answers the
// unchanged listing with a 304, which does not count against the App's rate limit. Main's Dispatch
// ran the sweep and kept that answer in its one process, so a sweep after a listener's restart
// must cost no more than main's sweep. Here two listener processes, each with its own settings and
// its own conditional reads, share one bucket, as a restarted listener does: the first reads the
// listing in full, a 200 with an ETag; the second, whose memory holds nothing, must be answered
// 304. Fails if a new listener starts with no validator, so that its first listing goes out
// unconditional and GitHub answers it in full, a second 200 that counts.
func TestANewListenerSendsTheListingValidatorAnEarlierOneKept(t *testing.T) {
	t.Parallel()
	github := newConditionalGitHub(t)
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	state, err := redeliver.OpenState(t.Context(), conn, js, 1)
	if err != nil {
		t.Fatalf("open the redelivery bucket as the listener's sweep does: %v", err)
	}
	env := redeliveryOn(t, map[string]string{webhookRedeliveryAPIBaseEnv: github.server.URL})
	process := func() redeliver.GitHub {
		t.Helper()
		settings, err := webhookRedeliverySetting(redeliveryEnv(env))
		if err != nil || settings == nil {
			t.Fatalf("read the sweep's settings: %+v, %v", settings, err)
		}
		settings.keepListingDurably(func(context.Context) (bus.KeyValue, error) { return state, nil })
		return settings.gitHub()
	}
	if _, err := process().DeliveryPage(t.Context(), ""); err != nil {
		t.Fatalf("the first listener's listing: %v", err)
	}
	if _, full, notModified := github.answered(); full != 1 || notModified != 0 {
		t.Fatalf("UNKNOWN: GitHub answered the first listener %d listings in full and %d with 304, want 1 and 0", full, notModified)
	}
	if _, err := process().DeliveryPage(t.Context(), ""); err != nil {
		t.Fatalf("the restarted listener's listing: %v", err)
	}
	if _, full, notModified := github.answered(); full != 1 || notModified != 1 {
		t.Fatalf("after a restart GitHub answered %d listings in full and %d with 304, want 1 and 1: the new listener sent its first listing without the kept ETag, a full answer that counts against the App's rate limit where main's Dispatch got a 304",
			full, notModified)
	}
}

// The listener's sweep writes the pages it read since its listing validator's last Save to the
// bucket's validator.used before it lets another process take the hook's lease (holdLease,
// redeliver.Sweeper.BeforeLeaseYield), so that the sweeper that takes the lease next places them
// first (redeliver's TestThePagesUsedAreWrittenBeforeTheLeasePasses). Here a listener's sweeper,
// set up as the listener sets it up, reads the listing's first page twice, in full and then
// answered 304, a read that loads the kept answer and so notes the page; validator.used must hold
// nothing yet. The sweeper's BeforeLeaseYield must be set, and running it must leave validator.used
// holding a key. Fails with the control whose listener sets no BeforeLeaseYield
// (controls/round9/listener-no-write-before-yield.patch): the sweeper has none.
func TestTheListenersSweepWritesThePagesItReadBeforeItYieldsTheLease(t *testing.T) {
	t.Parallel()
	github := newConditionalGitHub(t)
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	state, err := redeliver.OpenState(t.Context(), conn, js, 1)
	if err != nil {
		t.Fatalf("open the redelivery bucket as the listener's sweep does: %v", err)
	}
	settings, err := webhookRedeliverySetting(redeliveryEnv(redeliveryOn(t, map[string]string{webhookRedeliveryAPIBaseEnv: github.server.URL})))
	if err != nil || settings == nil {
		t.Fatalf("read the sweep's settings: %+v, %v", settings, err)
	}
	logger, _ := sweepLogger()
	sweeper := newWebhookRedeliverySweeper(settings, &bus.Client{}, 1, logger)
	settings.holdLease(sweeper, func(context.Context) (bus.KeyValue, error) { return state, nil }, "listener-a")
	for range 2 {
		if _, err := sweeper.GitHub.DeliveryPage(t.Context(), ""); err != nil {
			t.Fatalf("the sweeper's listing: %v", err)
		}
	}
	if _, full, notModified := github.answered(); full != 1 || notModified != 1 {
		t.Fatalf("UNKNOWN: GitHub answered %d listings in full and %d with 304, want 1 and 1: the second read must load the kept answer, which notes the page",
			full, notModified)
	}
	used := strings.TrimPrefix(settings.hook+".validator.used", ".")
	if _, err := state.Legacy().Get(used); err == nil {
		t.Fatalf("UNKNOWN: before the yield %s already holds a key, want none: the check cannot tell the yield's write from the timed one", used)
	}
	if sweeper.Holder != "listener-a" || sweeper.BeforeLeaseYield == nil {
		t.Fatalf("the listener's sweeper holds as %q with BeforeLeaseYield set: %t, want listener-a and set: a sweeper that takes the lease next may save before the pages this one read are written",
			sweeper.Holder, sweeper.BeforeLeaseYield != nil)
	}
	sweeper.BeforeLeaseYield(t.Context())
	if entry, err := state.Legacy().Get(used); err != nil || len(entry.Value()) <= 1 {
		t.Errorf("after BeforeLeaseYield %s reads %v, want a key naming the page read", used, err)
	}
}

// listingGitHub answers the App webhook's listing as GitHub answers conditional reads of a listing
// that does not change: each page in full, a 200 with the page's own ETag, and a 304 to a request
// whose If-None-Match names that ETag. Each page but the last links to the next by its cursor. It
// counts the full answers, which count against the App's rate limit, and the 304s, which do not.
type listingGitHub struct {
	server            *httptest.Server
	pages             []string
	mu                sync.Mutex
	full, notModified int
}

func listingCursor(page int) string { return "v1_" + strconv.Itoa(1_000_000-page) }

func newListingGitHub(t *testing.T, pages ...string) *listingGitHub {
	t.Helper()
	g := &listingGitHub{pages: pages}
	g.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/app/hook/deliveries" {
			http.NotFound(w, r)
			return
		}
		page := 0
		for i := 1; i < len(g.pages); i++ {
			if r.URL.Query().Get("cursor") == listingCursor(i) {
				page = i
			}
		}
		if page+1 < len(g.pages) {
			w.Header().Set("Link", `<`+g.server.URL+`/app/hook/deliveries?per_page=100&cursor=`+listingCursor(page+1)+`>; rel="next"`)
		}
		etag := `"page-` + listingCursor(page) + `"`
		w.Header().Set("ETag", etag)
		g.mu.Lock()
		defer g.mu.Unlock()
		if r.Header.Get("If-None-Match") == etag {
			g.notModified++
			w.WriteHeader(http.StatusNotModified)
			return
		}
		g.full++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(g.pages[page]))
	}))
	t.Cleanup(g.server.Close)
	return g
}

func (g *listingGitHub) answered() (full, notModified int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.full, g.notModified
}

// listingPage is a listing page of one successful attempt at at, whose action is action.
func listingPage(id, guid, action string, at time.Time) string {
	return `[{"id":` + id + `,"guid":"` + guid + `","delivered_at":"` + at.UTC().Format(time.RFC3339) +
		`","redelivery":false,"status":"OK","status_code":202,"event":"push","action":"` + action + `","repository_id":7}]`
}

// restartedListeners answers a function that starts a listener process whose sweep reads GitHub at
// apiBase, each with its own settings and conditional reads, and the redelivery bucket they all
// keep their listing's answers in, as a listener and the one that replaces it share it.
func restartedListeners(t *testing.T, apiBase string) (func() redeliver.GitHub, bus.KeyValue) {
	t.Helper()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	state, err := redeliver.OpenState(t.Context(), conn, js, 1)
	if err != nil {
		t.Fatalf("open the redelivery bucket as the listener's sweep does: %v", err)
	}
	env := redeliveryOn(t, map[string]string{webhookRedeliveryAPIBaseEnv: apiBase})
	return func() redeliver.GitHub {
		t.Helper()
		settings, err := webhookRedeliverySetting(redeliveryEnv(env))
		if err != nil || settings == nil {
			t.Fatalf("read the sweep's settings: %+v, %v", settings, err)
		}
		settings.keepListingDurably(func(context.Context) (bus.KeyValue, error) { return state, nil })
		return settings.gitHub()
	}, state
}

// D2: main's Dispatch ran the sweep and kept the answer of every listing page it read in memory,
// so after a listener restart, with Dispatch up, main's next sweep revalidated each page: 304s,
// which do not count against the App's rate limit. The listener keeps each page's answer in the
// redelivery bucket (redeliver.ListingValidator). Here the listing has two pages of recent
// successful attempts, within the sweep's cursor overlap, that do not change, and two listener
// processes share one bucket: the first sweeps, then the second, whose memory holds nothing. The
// second sweep must send GitHub 2 requests, both answered 304, so it is charged for none, as main's
// was. Fails where only the first page is kept durably (controls/d2-first-page-only.patch): the
// second page goes out without its validator, a 200 that counts.
func TestARestartedListenersSweepRevalidatesEveryListingPage(t *testing.T) {
	t.Parallel()
	at := time.Now().Add(-10 * time.Second)
	github := newListingGitHub(t, listingPage("3002", "page-one", "", at), listingPage("3001", "page-two", "", at))
	process, state := restartedListeners(t, github.server.URL)
	logger, _ := sweepLogger()
	sweep := func(gitHub redeliver.GitHub) {
		t.Helper()
		sweeper := &redeliver.Sweeper{GitHub: gitHub, Logger: logger, Open: func(context.Context) (bus.KeyValue, error) { return state, nil }}
		if _, err := sweeper.Sweep(t.Context()); err != nil {
			t.Fatalf("the sweep: %v", err)
		}
	}
	sweep(process())
	if full, notModified := github.answered(); full != 2 || notModified != 0 {
		t.Fatalf("UNKNOWN: GitHub answered the first listener's sweep %d pages in full and %d with 304, want 2 and 0: the sweep did not read both pages", full, notModified)
	}
	sweep(process())
	full, notModified := github.answered()
	if sent, charged := full+notModified-2, full-2; sent != 2 || charged != 0 {
		t.Fatalf("after a restart the sweep sent GitHub %d listing requests and was charged for %d (%d answered in full and %d with 304 in all), want 2 and 0, as main's sweep revalidated both pages from memory",
			sent, charged, full, notModified)
	}
}

// D2 past 32 pages: main's Dispatch kept every listing page it read in one byte LRU of at least
// 64 MiB (main's githubapp.conditionalReadsBound), so after a listener restart it revalidated each
// page of a listing of any count of small pages. The listener keeps every page the last sweep read
// within validatorBytes charged (redeliver.ListingValidator). Here the listing has 40 pages of
// recent successful attempts that do not change, past the 32 pages a cap once kept, and two
// listener processes share one bucket. The second sweep must send GitHub 40 requests, all answered
// 304, so it is charged for none, as main's was. Fails with the control that brings back a cap of 32
// pages (controls/round3/d2-32-page-cap.patch): each page's full answer evicts the next page the
// sweep reads, and all 40 go out without a validator, 40 charged reads.
func TestARestartedListenersSweepRevalidatesFortyListingPages(t *testing.T) {
	t.Parallel()
	const pages = 40
	at := time.Now().Add(-10 * time.Second)
	listing := make([]string, pages)
	for i := range listing {
		id := strconv.Itoa(6000 - i)
		listing[i] = listingPage(id, "page-"+id, "", at)
	}
	github := newListingGitHub(t, listing...)
	process, state := restartedListeners(t, github.server.URL)
	logger, _ := sweepLogger()
	sweep := func(gitHub redeliver.GitHub) {
		t.Helper()
		sweeper := &redeliver.Sweeper{GitHub: gitHub, Logger: logger, Open: func(context.Context) (bus.KeyValue, error) { return state, nil }}
		if _, err := sweeper.Sweep(t.Context()); err != nil {
			t.Fatalf("the sweep: %v", err)
		}
	}
	sweep(process())
	if full, notModified := github.answered(); full != pages || notModified != 0 {
		t.Fatalf("UNKNOWN: GitHub answered the first listener's sweep %d pages in full and %d with 304, want %d and 0: the sweep did not read every page", full, notModified, pages)
	}
	sweep(process())
	full, notModified := github.answered()
	if sent, charged := full+notModified-pages, full-pages; sent != pages || charged != 0 {
		t.Fatalf("after a restart the sweep sent GitHub %d listing requests and was charged for %d (%d answered in full and %d with 304 in all), want %d and 0, as main's sweep revalidated every page from memory",
			sent, charged, full, notModified, pages)
	}
}

// D2: main's Dispatch kept in memory any listing answer up to its response limit, 1 MiB. The
// listener keeps each answer in the redelivery bucket compressed, and in parts past 256 KiB, so it
// keeps an answer past the 512 KiB where a kept answer once stopped. Here the listing's one page is
// about 700 KiB of text that compresses little, and a listener started later must be answered 304
// for it, as main's Dispatch was. Fails where an answer past 512 KiB is kept in memory alone
// (controls/d2-half-mebibyte-cap.patch).
func TestARestartedListenerRevalidatesAListingPagePastHalfAMebibyte(t *testing.T) {
	t.Parallel()
	noise := make([]byte, 525<<10)
	if _, err := rand.Read(noise); err != nil {
		t.Fatalf("random bytes: %v", err)
	}
	page := listingPage("4001", "large-page", base64.StdEncoding.EncodeToString(noise), time.Now())
	if len(page) <= 512<<10 || len(page) >= 1<<20 {
		t.Fatalf("UNKNOWN: the page holds %d bytes, want between 512 KiB and 1 MiB", len(page))
	}
	github := newListingGitHub(t, page)
	process, _ := restartedListeners(t, github.server.URL)
	if _, err := process().DeliveryPage(t.Context(), ""); err != nil {
		t.Fatalf("the first listener's listing: %v", err)
	}
	if full, notModified := github.answered(); full != 1 || notModified != 0 {
		t.Fatalf("UNKNOWN: GitHub answered the first listener %d listings in full and %d with 304, want 1 and 0", full, notModified)
	}
	if _, err := process().DeliveryPage(t.Context(), ""); err != nil {
		t.Fatalf("the restarted listener's listing: %v", err)
	}
	if full, notModified := github.answered(); full != 1 || notModified != 1 {
		t.Fatalf("after a restart GitHub answered %d listings of the %d-byte page in full and %d with 304, want 1 and 1: the kept answer was not kept outside the first listener, so the page went out without its ETag, a 200 that counts where main's Dispatch got a 304",
			full, len(page), notModified)
	}
}

// The sweep's GitHub client is swapped while requests use it: requests from many goroutines while
// sweeps start and the file changes key every few of them each go out signed with one of the two
// keys, and the race detector finds no unsynchronised read of the client. Fails, under -race, if
// the swap and a request touch the client without synchronisation, or if a request goes out with no
// key.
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
	sweeper := newWebhookRedeliverySweeper(settings, &bus.Client{}, 1, logger)
	const workers, each, swaps = 8, 25, 40
	failures := make(chan error, workers*each)
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range each {
				if _, err := sweeper.GitHub.DeliveryPage(context.Background(), ""); err != nil {
					failures <- err
				}
			}
		})
	}
	for i := range swaps {
		writeAppKeyFile(t, path, []string{newPEM, oldPEM}[i%2])
		openKeySweep(t, sweeper)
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
	openKeySweep(t, sweeper)
	if by := signedBy(listThrough(t, sweeper.GitHub, github), oldKey, newKey); by != 1 {
		t.Errorf("after the last change a request is signed by key %d, want 1", by)
	}
}

// A request reads no key file: redeliver's gate check (limitHeld) is the last thing before each
// listing and redelivery request, and the gate's send bound covers the request alone, so a read
// that stalled between the two would send after the gate closed and an older Dispatch's sweep
// resumed. With the file turned into a FIFO no writer opens, which stalls every read of it, a
// listing and a redelivery request through the sweep's GitHub are each sent at once, signed with
// the key read before. The test sees a read as a reader blocked in the FIFO's open, which lets a
// non-blocking writer open it; it waits for no span. Fails if either request opens the key file.
func TestWebhookRedeliveryRequestReadsNoKeyFileBetweenTheGateAndTheSend(t *testing.T) {
	t.Parallel()
	key, keyPEM := githubtest.Key(t)
	github := newSigningGitHub(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "private-key.pem")
	writeAppKeyFile(t, path, keyPEM)
	settings, err := webhookRedeliverySetting(redeliveryEnv(appKeyFileOn(t, path, github.URL())))
	if err != nil {
		t.Fatalf("read the sweep's settings: %v", err)
	}
	logger, _ := sweepLogger()
	gh := newWebhookRedeliverySweeper(settings, &bus.Client{}, 1, logger).GitHub
	fifo := filepath.Join(dir, "stalled.pem")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("make the FIFO: %v", err)
	}
	if err := os.Rename(fifo, path); err != nil {
		t.Fatalf("move the FIFO over the key file: %v", err)
	}
	for i, request := range []struct {
		name string
		send func()
	}{
		{"a listing request", func() { _, _ = gh.DeliveryPage(context.Background(), "") }},
		{"a redelivery request", func() { _ = gh.Redeliver(context.Background(), 7) }},
	} {
		sent := make(chan struct{})
		go func() {
			request.send()
			close(sent)
		}()
		var opened bool
		testwait.Until(t, request.name+" to be sent, or to open the key file", func() (string, bool) {
			select {
			case <-sent:
				return "sent", true
			default:
			}
			if writer, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				_ = writer.Close()
				opened = true
				return request.name + " opened the key file", true
			}
			return request.name + " neither sent nor waiting on the key file", false
		})
		if opened {
			t.Fatalf("%s through the sweep's GitHub opened the key file between the gate's check and the send: a read that stalls there sends after the gate closed", request.name)
		}
		if tokens := github.Tokens(); len(tokens) != i+1 || signedBy(tokens[i], key) != 0 {
			t.Errorf("after %s GitHub got %d requests; want %d, each signed with the key read before the file stalled", request.name, len(tokens), i+1)
		}
	}
}
