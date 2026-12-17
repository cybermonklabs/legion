// packages/envoy/cmd/cipher/airlock_run_test.go
//
// The run form's names before the request: each word before -- is NAME or NAME=VARIABLE, a
// dotted name reads its kind from the broker that serves the run (GET /v1/settings), and every
// form the client cannot carry out exits 2 before any POST /v1/requests. Each row runs the built
// agent-secrets against the stand-in Cipher below, which answers with what real brokers answered
// (testdata/broker-answers). Nothing here holds a credential: a placeholder stands for one, and
// every capture is sanitized, so these tests print what they compare.
package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// cipherStandIn is the stand-in Cipher of the run form's tests of names, kinds and variables. It
// answers GET /v1/settings with a chosen status and body (a capture, answerSettingsCapture, or
// fakeSettings with a chosen kinds list, answerKinds), grants every request at once, answers each
// release with a chosen capture (answerReleaseCapture), and records every call it takes, in order,
// with the names each POST /v1/requests signed. It verifies each signed request object against its
// own address, as the broker does, and checks no Proof header: internal/cipher/proof's and
// internal/cipher/api's tests hold the proof.
type cipherStandIn struct {
	srv *httptest.Server

	mu     sync.Mutex
	calls  []string   // every call taken, as "METHOD PATH", in order
	signed [][]string // the names each verified POST /v1/requests signed, in order
	// settingsStatus, settingsType and settingsBody are GET /v1/settings' answer.
	settingsStatus int
	settingsType   string
	settingsBody   []byte
	// release is the answer to every release, nil for none: a 404, which the client refuses.
	release []byte
}

// newCipherStandIn serves a cipherStandIn for the rest of t. Until a row says otherwise its
// settings are fakeSettings, as a broker from before the kinds answers them, and a release is a
// 404.
func newCipherStandIn(t *testing.T) *cipherStandIn {
	t.Helper()
	s := &cipherStandIn{}
	s.answerSettings(t, fakeSettings)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/settings", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		status, contentType, body := s.settingsStatus, s.settingsType, s.settingsBody
		s.mu.Unlock()
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		_, _ = w.Write(body)
	})
	mux.HandleFunc("POST /v1/requests", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Request string `json:"request"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		object, err := record.VerifyRequestObject(body.Request, s.srv.URL, time.Minute, time.Now())
		if err != nil || len(object.Details) == 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		names := make([]string, len(object.Details))
		secrets := make([]map[string]string, len(object.Details))
		for i, detail := range object.Details {
			names[i] = detail.Identifier
			secrets[i] = map[string]string{"name": detail.Identifier, "decision": "automatic"}
		}
		s.mu.Lock()
		s.signed = append(s.signed, names)
		s.mu.Unlock()
		writeJSON(w, map[string]any{
			"request_id": "req-stand-in", "state": "granted", "secrets": secrets,
			"grant_id": "grant-stand-in", "record_id": nil, "approver": nil, "lifetime_seconds": nil,
		})
	})
	mux.HandleFunc("POST /v1/grants/{id}/values", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		release := s.release
		s.mu.Unlock()
		if release == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(release)
	})
	// The handlers read s.srv.URL, so s.srv is assigned before the server serves: Start, which
	// sets the URL, runs after the assignment and before the goroutine that serves.
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.calls = append(s.calls, r.Method+" "+r.URL.Path)
		s.mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	s.srv.Start()
	t.Cleanup(s.srv.Close)
	return s
}

// URL is the stand-in's address, which a run names as AGENT_SECRETS_URL.
func (s *cipherStandIn) URL() string { return s.srv.URL }

// readCapture is the file of testdata/broker-answers named file, as a real broker answered it,
// with each placeholder marker the file holds (README.md, "How each file was sanitized") filled:
// ${PLACEHOLDER_<n>} with capturePlaceholder(n), and ${RESULT_PLACEHOLDER} with
// captureResultPlaceholder, so equal placeholders of an answer stay equal and different ones stay
// different, as the broker minted them.
func readCapture(t *testing.T, file string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "broker-answers", file))
	if err != nil {
		t.Fatalf("read the capture %s: %v", file, err)
	}
	raw = bytes.ReplaceAll(raw, []byte("${RESULT_PLACEHOLDER}"), []byte(captureResultPlaceholder))
	return captureMarker.ReplaceAllFunc(raw, func(marker []byte) []byte {
		n, err := strconv.Atoi(string(captureMarker.FindSubmatch(marker)[1]))
		if err != nil {
			t.Fatalf("the capture %s holds the marker %s, which numbers no placeholder", file, marker)
		}
		return []byte(capturePlaceholder(n))
	})
}

// captureMarker is a placeholder marker of a capture, which readCapture fills.
var captureMarker = regexp.MustCompile(`\$\{PLACEHOLDER_([0-9]+)\}`)

// capturePlaceholder is the placeholder readCapture writes for a capture's marker n: the broker's
// prefix and 32 letters and digits, a different one for each n.
func capturePlaceholder(n int) string {
	return placeholder.Prefix + fmt.Sprintf(capturePlaceholderStem+"%013d", n)
}

// capturePlaceholderStem opens the 32 characters of each placeholder capturePlaceholder writes,
// and filledPlaceholder finds such a placeholder, with its number, in what readCapture answered.
const capturePlaceholderStem = "CaPtUrEdPlAcEhOlDeR"

var filledPlaceholder = regexp.MustCompile(regexp.QuoteMeta(placeholder.Prefix+capturePlaceholderStem) + `([0-9]{13})`)

// captureResultPlaceholder is the placeholder readCapture writes for the results placeholder of
// result-grant-answer.json, which keeps the word the broker mints a results placeholder with.
var captureResultPlaceholder = placeholder.Prefix + "result-" + "ReSuLtSgRaNtCaPtUrEdPlAcEhOlDeRx"

// answerSettingsCapture makes GET /v1/settings answer the capture file with status: a JSON
// capture as JSON, and any other as the plain text a broker's mux answers a route it does not
// serve with.
func (s *cipherStandIn) answerSettingsCapture(t *testing.T, file string, status int) {
	t.Helper()
	contentType := "text/plain; charset=utf-8"
	if filepath.Ext(file) == ".json" {
		contentType = "application/json"
	}
	body := readCapture(t, file)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settingsStatus, s.settingsType, s.settingsBody = status, contentType, body
}

// answerKinds makes GET /v1/settings answer fakeSettings declaring kinds, in their order, as a
// broker of this release whose profiles file declares them answers; no kinds is the empty list.
func (s *cipherStandIn) answerKinds(t *testing.T, kinds ...SettingsKind) {
	t.Helper()
	settings := fakeSettings
	settings.Kinds = append([]SettingsKind{}, kinds...)
	s.answerSettings(t, settings)
}

// answerSettings makes GET /v1/settings answer settings, encoded as the client encodes them.
func (s *cipherStandIn) answerSettings(t *testing.T, settings Settings) {
	t.Helper()
	body, err := json.Marshal(settings)
	if err != nil {
		t.Fatalf("encode the stand-in's settings: %v", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.settingsStatus, s.settingsType, s.settingsBody = http.StatusOK, "application/json", body
}

// answerReleaseCapture makes every release answer the release capture file with each captured
// entry served unedited under the name the row requests (answerRelease): served maps each
// requested name to the captured name whose entry it gets.
func (s *cipherStandIn) answerReleaseCapture(t *testing.T, file string, served map[string]string) releaseCaptures {
	t.Helper()
	entries := make(map[string]releaseEntry, len(served))
	for requested, captured := range served {
		entries[requested] = releaseEntry{from: captured}
	}
	return s.answerRelease(t, file, entries)
}

// releaseEntry is one entry a row's release serves under a name the row requests (answerRelease):
// the value or the airlock entry a capture holds for the captured name from, in the file the
// release is answered from, or in file where file is not "". A row edits an airlock entry five
// ways: variables, where it is not nil, takes the place of the entry's variables member (an empty
// list is []); noVariables leaves that member out; hosts, where it is not nil, takes the place of
// its hosts member; shift adds to the number of each placeholder the entry holds
// (capturePlaceholder), so two entries served from one captured entry each hold placeholders of
// their own, as two names a broker holds back do; and placeholder, where it is not "", takes the
// place of each placeholder the entry holds, for an entry whose value is its one placeholder
// rather than a document that holds it. A row edits a value a capture hands over one way:
// handedOver, where it is not "", takes its place.
type releaseEntry struct {
	file        string
	from        string
	variables   []string
	noVariables bool
	hosts       []string
	shift       int
	placeholder string
	handedOver  string
}

// releaseCaptures holds the original entries of each capture used to build a release. Tests use
// these entries to check what the command receives without decoding the same captures again.
type releaseCaptures struct {
	file    string
	entries map[string]capturedEntries
}

type capturedEntries struct {
	values, names map[string]json.RawMessage
}

// from returns the entries for file, reading the capture only on the first lookup.
func (c releaseCaptures) from(t *testing.T, file string) capturedEntries {
	t.Helper()
	if entries, ok := c.entries[file]; ok {
		return entries
	}
	_, values, names, _ := captureRelease(t, file)
	entries := capturedEntries{values, names}
	c.entries[file] = entries
	return entries
}

// answerRelease makes every release answer the release capture file, with the stand-in's own
// address as its proxy_url and each entry of served under the name the row requests, in values or
// in airlock.names as its capture holds it (answerReleaseThrough).
func (s *cipherStandIn) answerRelease(t *testing.T, file string, served map[string]releaseEntry) releaseCaptures {
	t.Helper()
	return s.answerReleaseThrough(t, file, served, s.srv.URL, "")
}

// answerReleaseThrough makes every release answer the release capture file, with proxyURL as its
// proxy_url, caCertificate as its ca_certificate where it is not "" (a capture's parses as no
// root), and each entry of served under the name the row requests, in values or in airlock.names
// as its capture holds it. A capture fixes the shape of an entry, not its name, and a release that
// lacks a requested name exits 1 before the command starts (cmdExec's check for a name that was
// not released). A release that serves no airlock entry carries no airlock member, as the broker
// answers a grant it holds no name of back for.
func (s *cipherStandIn) answerReleaseThrough(t *testing.T, file string, served map[string]releaseEntry, proxyURL, caCertificate string) releaseCaptures {
	t.Helper()
	capture, values, names, airlock := captureRelease(t, file)
	captures := releaseCaptures{file: file, entries: map[string]capturedEntries{file: {values, names}}}
	servedValues, servedNames := map[string]json.RawMessage{}, map[string]json.RawMessage{}
	for requested, entry := range served {
		from := cmp.Or(entry.file, file)
		entries := captures.from(t, from)
		if value, ok := entries.values[entry.from]; ok {
			if entry.handedOver != "" {
				value = mustJSON(t, entry.handedOver)
			}
			servedValues[requested] = value
		} else if held, ok := entries.names[entry.from]; ok {
			servedNames[requested] = entry.edit(t, held)
		} else {
			t.Fatalf("the capture %s holds no entry %s to serve as %s", from, entry.from, requested)
		}
	}
	answer := capture
	answer["values"] = mustJSON(t, servedValues)
	switch {
	case len(servedNames) == 0:
		delete(answer, "airlock")
	case airlock == nil:
		t.Fatalf("the capture %s holds no airlock member to serve %d airlock entries in", file, len(servedNames))
	default:
		airlock["names"] = mustJSON(t, servedNames)
		airlock["proxy_url"] = mustJSON(t, proxyURL)
		if caCertificate != "" {
			airlock["ca_certificate"] = mustJSON(t, caCertificate)
		}
		answer["airlock"] = mustJSON(t, airlock)
	}
	body := mustJSON(t, answer)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.release = body
	return captures
}

// captureRelease is the release capture file as answerRelease reads it: the whole answer, its
// values and its airlock names, each entry as captured, and its airlock member, nil where it has
// none.
func captureRelease(t *testing.T, file string) (capture, values, names, airlock map[string]json.RawMessage) {
	t.Helper()
	if err := json.Unmarshal(readCapture(t, file), &capture); err != nil {
		t.Fatalf("decode the capture %s: %v", file, err)
	}
	if raw, ok := capture["values"]; ok {
		if err := json.Unmarshal(raw, &values); err != nil {
			t.Fatalf("decode the values of %s: %v", file, err)
		}
	}
	if raw, ok := capture["airlock"]; ok {
		if err := json.Unmarshal(raw, &airlock); err != nil {
			t.Fatalf("decode the airlock of %s: %v", file, err)
		}
		if err := json.Unmarshal(airlock["names"], &names); err != nil {
			t.Fatalf("decode the airlock names of %s: %v", file, err)
		}
	}
	return capture, values, names, airlock
}

// edit is held, a captured airlock entry, with e's edits.
func (e releaseEntry) edit(t *testing.T, held json.RawMessage) json.RawMessage {
	t.Helper()
	var entry map[string]json.RawMessage
	if err := json.Unmarshal(held, &entry); err != nil {
		t.Fatalf("decode the captured entry %s: %v", e.from, err)
	}
	switch {
	case e.noVariables:
		delete(entry, "variables")
	case e.variables != nil:
		entry["variables"] = mustJSON(t, e.variables)
	}
	if e.hosts != nil {
		entry["hosts"] = mustJSON(t, e.hosts)
	}
	edited := mustJSON(t, entry)
	if e.placeholder != "" {
		// The placeholder as a JSON string's content, so a newline, a NUL or a carriage return in
		// it is served escaped, as the broker's encoder writes one.
		quoted := mustJSON(t, e.placeholder)
		return filledPlaceholder.ReplaceAllLiteral(edited, quoted[1:len(quoted)-1])
	}
	if e.shift == 0 {
		return edited
	}
	return filledPlaceholder.ReplaceAllFunc(edited, func(found []byte) []byte {
		n, err := strconv.Atoi(string(filledPlaceholder.FindSubmatch(found)[1]))
		if err != nil {
			t.Fatalf("the placeholder %s of %s numbers no marker", found, e.from)
		}
		return []byte(capturePlaceholder(n + e.shift))
	})
}

// servedEntry decodes e's edited airlock entry from the capture used to serve it.
func (c releaseCaptures) servedEntry(t *testing.T, e releaseEntry) AirlockName {
	t.Helper()
	from := cmp.Or(e.file, c.file)
	held, ok := c.from(t, from).names[e.from]
	if !ok {
		t.Fatalf("the capture %s holds no airlock entry %s", from, e.from)
	}
	var entry AirlockName
	if err := json.Unmarshal(e.edit(t, held), &entry); err != nil {
		t.Fatalf("decode the entry %s of %s: %v", e.from, from, err)
	}
	return entry
}

// captureValue is the value the release capture file hands over for the captured name.
func captureValue(t *testing.T, file, name string) string {
	t.Helper()
	_, values, _, _ := captureRelease(t, file)
	var value string
	if err := json.Unmarshal(values[name], &value); err != nil {
		t.Fatalf("the capture %s hands over no value %s: %v", file, name, err)
	}
	return value
}

// mustJSON is v encoded, failing t where it cannot be.
func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encode %T: %v", v, err)
	}
	return raw
}

// requests is how many POST /v1/requests the stand-in took.
func (s *cipherStandIn) requests() int {
	return s.took(func(call string) bool { return call == "POST /v1/requests" })
}

// releases is how many releases (POST /v1/grants/{id}/values) the stand-in took.
func (s *cipherStandIn) releases() int {
	return s.took(func(call string) bool {
		return strings.HasPrefix(call, "POST /v1/grants/") && strings.HasSuffix(call, "/values")
	})
}

// took is how many of the calls the stand-in took match.
func (s *cipherStandIn) took(match func(call string) bool) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, call := range s.calls {
		if match(call) {
			n++
		}
	}
	return n
}

// signedNames is the names each POST /v1/requests the stand-in verified signed, in order.
func (s *cipherStandIn) signedNames() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.signed)
}

// callLog is every call the stand-in took, as "METHOD PATH", in order.
func (s *cipherStandIn) callLog() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

// childRan is what the command each row runs prints when it runs.
const childRan = "the-child-ran\n"

var childCommand = []string{"--", "sh", "-c", "echo the-child-ran"}

// runNames runs agent-secrets words -- sh -c 'echo the-child-ran' against s, in the parent
// environment runAgentSecrets gives it, which holds AGENT_SECRETS_URL.
func (s *cipherStandIn) runNames(t *testing.T, binary, keyDir string, words ...string) (stdout, stderr string, exit int) {
	t.Helper()
	return runAgentSecrets(t, binary, s.URL(), keyDir, nil, slices.Concat(words, childCommand)...)
}

// requireRefusedBeforeTheRequest fails t unless the run of words against s exited exit with
// exactly line on stderr, ran no command, and s took no POST /v1/requests.
func requireRefusedBeforeTheRequest(t *testing.T, s *cipherStandIn, binary, keyDir string, exit int, line string, words ...string) {
	t.Helper()
	stdout, stderr, got := s.runNames(t, binary, keyDir, words...)
	if got != exit || stdout != "" || stderr != line {
		t.Errorf("%q: exit %d, stdout %q, stderr %q; want exit %d, no command run, and stderr %q", words, got, stdout, stderr, exit, line)
	}
	if n := s.requests(); n != 0 {
		t.Errorf("%q: the stand-in took %d POST /v1/requests (calls %q), want none", words, n, s.callLog())
	}
}

// requireRan fails t unless the run of words against s ran its command and exited 0, after one
// POST /v1/requests that signed exactly the names signed.
func requireRan(t *testing.T, s *cipherStandIn, binary, keyDir string, signed []string, words ...string) {
	t.Helper()
	stdout, stderr, exit := s.runNames(t, binary, keyDir, words...)
	if exit != 0 || stdout != childRan {
		t.Errorf("%q: exit %d, stdout %q, stderr %q; want exit 0 and the command run", words, exit, stdout, stderr)
	}
	requireSigned(t, s, signed...)
}

// runIsolated runs agent-secrets args against s, from the directory dir where it is not "", in the
// parent environment runAgentSecrets gives it with parent after it, less each git setting (a GIT_*
// variable) of the test process's own that parent does not give. An airlock run writes its pairs
// for git after the GIT_CONFIG_COUNT pairs it inherits (gitProxyPairs), and a Legion pod hands
// every process pairs of its own, so a row's command holds the git configuration its parent gives
// and no other. env -C and env -u place and strip it, as runChildFromTheSettingsFile strips the
// broker's URL.
func (s *cipherStandIn) runIsolated(t *testing.T, binary, keyDir, dir string, parent []string, args ...string) (stdout, stderr string, exit int) {
	t.Helper()
	var wrap []string
	if dir != "" {
		wrap = append(wrap, "-C", dir)
	}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "GIT_") && !slices.ContainsFunc(parent, func(given string) bool { return strings.HasPrefix(given, key+"=") }) {
			wrap = append(wrap, "-u", key)
		}
	}
	return runAgentSecrets(t, "env", s.URL(), keyDir, parent, slices.Concat(wrap, []string{binary}, args)...)
}

// runChild runs agent-secrets words -- env against s, in the parent environment runIsolated gives
// it, and answers what env printed: the command's environment, every KEY=VALUE entry it holds (nil
// where no command ran), with the run's stderr and exit status.
func (s *cipherStandIn) runChild(t *testing.T, binary, keyDir string, parent []string, words ...string) (child []string, stderr string, exit int) {
	t.Helper()
	return s.runChildIn(t, binary, keyDir, "", parent, words...)
}

// runChildIn is runChild from the directory dir, the directory the command starts in.
func (s *cipherStandIn) runChildIn(t *testing.T, binary, keyDir, dir string, parent []string, words ...string) (child []string, stderr string, exit int) {
	t.Helper()
	stdout, stderr, exit := s.runIsolated(t, binary, keyDir, dir, parent, slices.Concat(words, []string{"--", "env"})...)
	return envEntries(stdout), stderr, exit
}

// runChildFromTheSettingsFile is runChild for a parent that holds no AGENT_SECRETS_URL at all: the
// run reads the stand-in's address from the settings file of its own HOME (clientConfigPath), as a
// machine whose environment names no broker does, and env -u takes the variable out of the
// environment runAgentSecrets gives it.
func (s *cipherStandIn) runChildFromTheSettingsFile(t *testing.T, binary, keyDir string, words ...string) (child []string, stderr string, exit int) {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "agent-secrets")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config"), []byte(brokerURLVar+"="+s.URL()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stdout, stderr, exit := runAgentSecrets(t, "env", s.URL(), keyDir, []string{"HOME=" + home},
		slices.Concat([]string{"-u", brokerURLVar, binary}, words, []string{"--", "env"})...)
	return envEntries(stdout), stderr, exit
}

// envEntries is what env printed, one KEY=VALUE entry each, nil for nothing.
func envEntries(stdout string) []string {
	if stdout == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
}

// requireChild is the command's environment of the run of words (runChild), failing t at once
// unless the command ran and the run exited 0.
func (s *cipherStandIn) requireChild(t *testing.T, binary, keyDir string, parent []string, words ...string) []string {
	t.Helper()
	return s.requireChildIn(t, binary, keyDir, "", parent, words...)
}

// requireChildIn is requireChild from the directory dir (runChildIn).
func (s *cipherStandIn) requireChildIn(t *testing.T, binary, keyDir, dir string, parent []string, words ...string) []string {
	t.Helper()
	child, stderr, exit := s.runChildIn(t, binary, keyDir, dir, parent, words...)
	if exit != 0 || child == nil {
		t.Fatalf("%q: exit %d, stderr %q; want exit 0 and the command run", words, exit, stderr)
	}
	return child
}

// requireRefusedAfterTheRelease fails t unless the run of words against s, in the parent
// environment runIsolated gives it, exited 2 with exactly line on stderr, ran no command, took one
// POST /v1/requests and one release, and made nothing in the airlock root of its runtime
// directory: a refusal of the variable rule writes no file, a trust bundle's included.
func requireRefusedAfterTheRelease(t *testing.T, s *cipherStandIn, binary, keyDir string, parent []string, line string, words ...string) {
	t.Helper()
	runtime := t.TempDir()
	stdout, stderr, exit := s.runIsolated(t, binary, keyDir, "", append(slices.Clone(parent), "XDG_RUNTIME_DIR="+runtime),
		slices.Concat(words, childCommand)...)
	if exit != exitUsageError || stdout != "" || stderr != line {
		t.Errorf("%q: exit %d, stdout %q, stderr %q; want exit %d, no command run, and stderr %q", words, exit, stdout, stderr, exitUsageError, line)
	}
	if requests, releases := s.requests(), s.releases(); requests != 1 || releases != 1 {
		t.Errorf("%q: the stand-in took %d POST /v1/requests and %d releases (calls %q), want one of each", words, requests, releases, s.callLog())
	}
	requireNothingInTheAirlockRoot(t, runtime)
}

// requireNothingInTheAirlockRoot fails t unless the airlock root under the runtime directory
// runtime (airlockRootParts) is not there or holds nothing: no grant directory, no directory a run
// was building, and no key.
func requireNothingInTheAirlockRoot(t *testing.T, runtime string) {
	t.Helper()
	root := filepath.Join(runtime, "agent-secrets", "airlock")
	entries, err := os.ReadDir(root)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read the airlock root %s: %v", root, err)
	}
	for _, entry := range entries {
		t.Errorf("the airlock root %s holds %s, want nothing written", root, entry.Name())
	}
}

// childValues is every value child holds for key, in order: more than one is a key the command
// holds twice, which a shell expansion would hide.
func childValues(child []string, key string) []string {
	var values []string
	for _, entry := range child {
		if value, ok := strings.CutPrefix(entry, key+"="); ok {
			values = append(values, value)
		}
	}
	return values
}

// keysHolding is each key of child whose value is value, sorted.
func keysHolding(child []string, value string) []string {
	var keys []string
	for _, entry := range child {
		if key, held, ok := strings.Cut(entry, "="); ok && held == value {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// requireChildValue fails t unless child holds key once, with the value want.
func requireChildValue(t *testing.T, child []string, key, want string) {
	t.Helper()
	if got := childValues(child, key); len(got) != 1 || got[0] != want {
		t.Errorf("the command's %s: %s; want it once, holding %q", key, shownValues(got), want)
	}
}

// requireNoChildKey fails t if child holds key at all.
func requireNoChildKey(t *testing.T, child []string, key string) {
	t.Helper()
	if got := childValues(child, key); len(got) != 0 {
		t.Errorf("the command holds %s: %s; want no such variable", key, shownValues(got))
	}
}

// shownValues is values as a failure message prints them (shownChildValue), "no entry" for none.
func shownValues(values []string) string {
	if len(values) == 0 {
		return "no entry"
	}
	shownEach := make([]string, len(values))
	for i, value := range values {
		shownEach[i] = shownChildValue(value)
	}
	return strings.Join(shownEach, ", ")
}

// shownChildValue is a value the command holds as a failure message prints it: whole where it is
// empty or a placeholder readCapture wrote, and else its length alone. A variable a row reads may
// be one the release did not set, which the command took from the test process's own environment,
// and that can hold a credential.
func shownChildValue(value string) string {
	if value == "" || filledPlaceholder.FindString(value) == value {
		return strconv.Quote(value)
	}
	return fmt.Sprintf("a value of %d bytes (not printed)", len(value))
}

// requireKindsReadFirst fails t unless s took exactly one GET /v1/settings, the strict read of a
// run that names a dotted name, and took it before its POST /v1/requests: the run's source line
// names that answer in place of a best-effort read of its own.
func requireKindsReadFirst(t *testing.T, s *cipherStandIn, words ...string) {
	t.Helper()
	calls := s.callLog()
	reads, read, request := 0, -1, slices.Index(calls, "POST /v1/requests")
	for i, call := range calls {
		if call == "GET /v1/settings" {
			reads++
			read = i
		}
	}
	if reads != 1 || request < 0 || read > request {
		t.Errorf("%q: the stand-in took the calls %q; want one GET /v1/settings, before the POST /v1/requests", words, calls)
	}
}

// malformedVariableLine is the refusal of NAME=VARIABLE whose VARIABLE is no shell variable name.
// The variable is not printed: a word that is no variable name may be a credential pasted in the
// wrong place.
func malformedVariableLine(name string) string {
	return "agent-secrets: the variable " + name + "= gives is no shell variable name: letters, digits and _, the first not a digit " + valueNotPrinted + "; nothing was asked\n"
}

// noKindLine is refusal 4's line for name, whose kind label is label.
func noKindLine(name, label string) string {
	return "agent-secrets: " + name + " is a dotted name, and " + label + " is no kind the broker declares, so nothing names its variable: give it one as " + name + "=VARIABLE; nothing was asked\n"
}

// sameKindLine is refusal 6's line for first and second, two secrets of kind.
func sameKindLine(first, second, kind string) string {
	return "agent-secrets: " + first + " and " + second + " are two secrets of the kind " + kind + ", and a run takes one secret of a kind, whatever its variable; nothing was asked\n"
}

// claimLine is refusal 7's line for first and second, which both claim variable.
func claimLine(first, second, variable string) string {
	return "agent-secrets: " + first + " and " + second + " both claim the variable " + variable + "; nothing was asked\n"
}

// severalVariablesLine is refusal 5's line for word, NAME=VARIABLE of a kind that declares
// variables, more than one.
func severalVariablesLine(word, kind string, variables ...string) string {
	return fmt.Sprintf("agent-secrets: %s: the kind %s declares %d variables (%s), and =VARIABLE takes the place of a kind's one variable; nothing was asked\n",
		word, kind, len(variables), strings.Join(variables, ", "))
}

// tooOldLine is the refusal of a dotted name by a broker whose settings name no kinds, src being
// that broker as the line names it.
func tooOldLine(src, dotted string) string {
	return "agent-secrets: " + src + " declares no kinds, as a broker from before the kinds does; nothing was asked: the broker is too old for the dotted name " + dotted + "\n"
}

// TestAMalformedVariableFormIsRefusedBeforeTheRequest: the refusals before the request that need
// no broker. An empty VARIABLE, a VARIABLE that is no shell name, a name given twice, a VARIABLE
// among the session variables the parent holds (runAgentSecrets gives the parent
// AGENT_SECRETS_URL, which the command keeps as the session's own), a VARIABLE the run writes
// itself (CIPHER_GIT_PLACEHOLDER for git's credential helper, CIPHER_GRANT_ID and
// CIPHER_GRANT_EXPIRES_AT with its grant's id and end), and a word that names no secret before its
// = each exit 2 with their own line, and the stand-in takes no POST /v1/requests. Two names of
// their own run.
func TestAMalformedVariableFormIsRefusedBeforeTheRequest(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	for _, row := range []struct {
		name  string
		words []string
		line  string
	}{
		{"an empty variable", []string{"NAME="}, "agent-secrets: NAME= gives no variable after its =; nothing was asked\n"},
		{"a variable that opens with a digit", []string{"NAME=9X"}, malformedVariableLine("NAME")},
		{"a variable with a dash", []string{"NAME=A-B"}, malformedVariableLine("NAME")},
		{"a name given twice", []string{"FOO", "FOO"}, "agent-secrets: FOO is named twice; nothing was asked\n"},
		{"a session variable the parent holds", []string{"FOO=AGENT_SECRETS_URL"},
			"agent-secrets: FOO=AGENT_SECRETS_URL names AGENT_SECRETS_URL, which the command keeps as this session's own; nothing was asked\n"},
		{"the variable git's credential helper prints", []string{"FOO=CIPHER_GIT_PLACEHOLDER"},
			"agent-secrets: FOO=CIPHER_GIT_PLACEHOLDER names CIPHER_GIT_PLACEHOLDER, which the run writes itself for git's credential helper; nothing was asked\n"},
		{"the variable the run writes its grant's id in", []string{"FOO=CIPHER_GRANT_ID"},
			"agent-secrets: FOO=CIPHER_GRANT_ID names CIPHER_GRANT_ID, which the run writes itself with its grant's id; nothing was asked\n"},
		{"the variable the run writes its grant's end in", []string{"FOO=CIPHER_GRANT_EXPIRES_AT"},
			"agent-secrets: FOO=CIPHER_GRANT_EXPIRES_AT names CIPHER_GRANT_EXPIRES_AT, which the run writes itself with its grant's end; nothing was asked\n"},
		{"a variable with no name before its =", []string{"=FOO"},
			"agent-secrets: a word before -- names no secret: each is NAME or NAME=VARIABLE; nothing was asked\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCipherStandIn(t)
			requireRefusedBeforeTheRequest(t, s, binary, keyDir, exitUsageError, row.line, row.words...)
		})
	}
	t.Run("two names of their own run", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerReleaseCapture(t, "release-value-only.json", map[string]string{"FOO": "AIRLOCK_PLAIN_GITHUB", "BAR": "AIRLOCK_PLAIN_GITHUB"})
		requireRan(t, s, binary, keyDir, []string{"FOO", "BAR"}, "FOO", "BAR")
	})
}

// TestADottedNameWithNoVariableIsRefused: a dotted name whose kind label is no kind the broker
// declares, given with no =VARIABLE, has no variable to go in, so it exits 2 and the stand-in takes
// no POST /v1/requests (refusal 4).
func TestADottedNameWithNoVariableIsRefused(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	for _, row := range []struct{ name, label string }{
		{"nokind.x.y", "nokind"},
		{"ssh.sami.ossv", "ssh"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCipherStandIn(t)
			s.answerSettingsCapture(t, "settings-kinds.json", http.StatusOK)
			requireRefusedBeforeTheRequest(t, s, binary, keyDir, exitUsageError, noKindLine(row.name, row.label), row.name)
		})
	}
}

// TestAVariableIsRefusedForAKindOfSeveralVariables: =VARIABLE takes the place of a kind's one
// variable, so a dotted name of a kind that declares more than one exits 2 and the stand-in takes
// no POST /v1/requests (refusal 5): aws of three variables and github of two, from a kinds list
// of the test's, and utest of two, as a broker beside the local stack declared it.
func TestAVariableIsRefusedForAKindOfSeveralVariables(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	aws := SettingsKind{Name: "aws", Variables: []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"}}
	github := SettingsKind{Name: "github", Variables: []string{"GH_TOKEN", "GITHUB_TOKEN"}}
	for _, row := range []struct {
		name  string
		serve func(t *testing.T, s *cipherStandIn)
		word  string
		line  string
	}{
		{"aws, three variables", func(t *testing.T, s *cipherStandIn) { s.answerKinds(t, aws, github) },
			"aws.broker.probe=AWS_KEY", severalVariablesLine("aws.broker.probe=AWS_KEY", "aws", aws.Variables...)},
		{"github, two variables", func(t *testing.T, s *cipherStandIn) { s.answerKinds(t, aws, github) },
			"github.sami.read=TOKEN", severalVariablesLine("github.sami.read=TOKEN", "github", github.Variables...)},
		{"utest, two variables, as a broker declared it", func(t *testing.T, s *cipherStandIn) {
			s.answerSettingsCapture(t, "settings-two-variable-kind.json", http.StatusOK)
		}, "utest.owner=V", severalVariablesLine("utest.owner=V", "utest", "U_TOKEN", "U_KEY")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCipherStandIn(t)
			row.serve(t, s)
			requireRefusedBeforeTheRequest(t, s, binary, keyDir, exitUsageError, row.line, row.word)
		})
	}
}

// TestTwoSecretsOfOneKindAreRefusedWhateverTheirVariables: two dotted names of one kind of the
// broker's exit 2, whatever their variables, the line naming both, and the stand-in takes no POST
// /v1/requests (refusal 6). The pair's refusal comes first, so both names are in the line where
// each =VARIABLE is refused on its own too: github declares two variables (refusal 5), and
// AGENT_SECRETS_URL, which the parent holds, is the session's own (refusal 3). Two dotted names of
// a label that is no kind of the broker's run, each value in its own =VARIABLE.
func TestTwoSecretsOfOneKindAreRefusedWhateverTheirVariables(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	kinds := []SettingsKind{
		{Name: "datadog", Variables: []string{"DD_API_KEY"}},
		{Name: "github", Variables: []string{"GH_TOKEN", "GITHUB_TOKEN"}},
	}
	for _, row := range []struct {
		name  string
		words []string
		line  string
	}{
		{"two datadog secrets, each of its own variable", []string{"datadog.theorem.read=A", "datadog.theorem.write=B"},
			sameKindLine("datadog.theorem.read", "datadog.theorem.write", "datadog")},
		{"two github secrets, each =VARIABLE refused on its own too", []string{"github.one=A", "github.two=B"},
			sameKindLine("github.one", "github.two", "github")},
		{"two github secrets, the first moved to a session variable", []string{"github.one=AGENT_SECRETS_URL", "github.two=B"},
			sameKindLine("github.one", "github.two", "github")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCipherStandIn(t)
			s.answerKinds(t, kinds...)
			requireRefusedBeforeTheRequest(t, s, binary, keyDir, exitUsageError, row.line, row.words...)
		})
	}
	t.Run("two secrets of a label that is no kind run, each in its own variable", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerKinds(t, kinds...)
		s.answerRelease(t, "release-value-only.json", map[string]releaseEntry{
			"ssh.one": {from: "AIRLOCK_PLAIN_GITHUB"},
			"ssh.two": {file: "release-mixed.json", from: "AIRLOCK_PLAIN_GITHUB"},
		})
		one, two := captureValue(t, "release-value-only.json", "AIRLOCK_PLAIN_GITHUB"), captureValue(t, "release-mixed.json", "AIRLOCK_PLAIN_GITHUB")
		if one == two {
			t.Fatalf("the two captures hand over one value, so the row cannot tell A from B")
		}
		child := s.requireChild(t, binary, keyDir, nil, "ssh.one=A", "ssh.two=B")
		requireChildValue(t, child, "A", one)
		requireChildValue(t, child, "B", two)
	})
}

// TestTwoNamesThatClaimOneVariableAreRefused: two names that claim one variable exit 2, the line
// naming both and the variable, and the stand-in takes no POST /v1/requests (refusal 7). An
// uppercase name claims its VARIABLE, else its own name; a dotted name of a kind claims its
// VARIABLE, else each variable of its kind. alpha and beta each declare TOKEN, so the claim of
// alpha.one beta.two is known from the settings alone.
func TestTwoNamesThatClaimOneVariableAreRefused(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	kinds := []SettingsKind{
		{Name: "github", Variables: []string{"GH_TOKEN", "GITHUB_TOKEN"}},
		{Name: "alpha", Variables: []string{"TOKEN"}},
		{Name: "beta", Variables: []string{"TOKEN"}},
	}
	for _, row := range []struct {
		name  string
		words []string
		line  string
	}{
		{"two names moved to one variable", []string{"A=X", "B=X"}, claimLine("A", "B", "X")},
		{"a name moved to another's own", []string{"FOO", "BAR=FOO"}, claimLine("FOO", "BAR", "FOO")},
		{"an uppercase name moved to a variable of a dotted name's kind", []string{"github.legion.read", "X=GH_TOKEN"},
			claimLine("github.legion.read", "X", "GH_TOKEN")},
		{"two dotted names whose kinds declare one variable", []string{"alpha.one", "beta.two"}, claimLine("alpha.one", "beta.two", "TOKEN")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCipherStandIn(t)
			s.answerKinds(t, kinds...)
			requireRefusedBeforeTheRequest(t, s, binary, keyDir, exitUsageError, row.line, row.words...)
		})
	}
}

// TestADottedNameReadsItsKindFromTheBroker: the kinds that decide refusals 4 and 5 are the ones
// the broker serving the run declares, read before the request: utest.x is refused where utest is
// no kind (settings-kinds.json) and runs where it is one (settings-two-variable-kind.json), and
// utest.x=V is refused where utest declares two variables and runs where utest is no kind. A run
// signs the bare name, never its VARIABLE, reads the settings once, before its request, and its
// release is a capture served under that name.
func TestADottedNameReadsItsKindFromTheBroker(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	t.Run("utest is no kind, so utest.x is refused", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerSettingsCapture(t, "settings-kinds.json", http.StatusOK)
		requireRefusedBeforeTheRequest(t, s, binary, keyDir, exitUsageError, noKindLine("utest.x", "utest"), "utest.x")
	})
	t.Run("utest is a kind, so utest.x runs", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerSettingsCapture(t, "settings-two-variable-kind.json", http.StatusOK)
		s.answerReleaseCapture(t, "release-two-variables.json", map[string]string{"utest.x": "AIRLOCK_UTEST_TOKEN"})
		requireRan(t, s, binary, keyDir, []string{"utest.x"}, "utest.x")
		requireKindsReadFirst(t, s, "utest.x")
	})
	t.Run("utest declares two variables, so utest.x=V is refused", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerSettingsCapture(t, "settings-two-variable-kind.json", http.StatusOK)
		requireRefusedBeforeTheRequest(t, s, binary, keyDir, exitUsageError, severalVariablesLine("utest.x=V", "utest", "U_TOKEN", "U_KEY"), "utest.x=V")
	})
	t.Run("utest is no kind, so utest.x=V runs", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerSettingsCapture(t, "settings-kinds.json", http.StatusOK)
		s.answerReleaseCapture(t, "release-value-only.json", map[string]string{"utest.x": "AIRLOCK_PLAIN_GITHUB"})
		requireRan(t, s, binary, keyDir, []string{"utest.x"}, "utest.x=V")
		requireKindsReadFirst(t, s, "utest.x=V")
	})
}

// TestABrokerThatNamesNoKindsRefusesADottedName: a run that names a dotted name reads the kinds
// strictly. A broker that serves no settings route (its mux's 404) and one whose settings carry no
// kinds member each exit 2, too old for the dotted name, with or without =VARIABLE; a settings
// read the broker refuses otherwise (its error envelope, with 500) exits 1; neither asks anything.
// A broker that declares no kind (kinds: []) refuses x.y as a name of no kind and runs x.y=V. A
// run of uppercase names reads no kinds, so it runs against the 404.
func TestABrokerThatNamesNoKindsRefusesADottedName(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	t.Run("a 200 with no kinds member", func(t *testing.T) {
		t.Parallel()
		var settings Settings
		if err := json.Unmarshal(readCapture(t, "settings-no-kinds.json"), &settings); err != nil {
			t.Fatalf("decode settings-no-kinds.json: %v", err)
		}
		for _, word := range []string{"x.y", "x.y=V"} {
			s := newCipherStandIn(t)
			s.answerSettingsCapture(t, "settings-no-kinds.json", http.StatusOK)
			src := brokerSource(cipheraddr.New(s.URL())).withSettings(settings).String()
			requireRefusedBeforeTheRequest(t, s, binary, keyDir, exitUsageError, tooOldLine(src, "x.y"), word)
		}
	})
	t.Run("a 404 from a broker's mux", func(t *testing.T) {
		t.Parallel()
		for _, word := range []string{"x.y", "x.y=V"} {
			s := newCipherStandIn(t)
			s.answerSettingsCapture(t, "settings-missing-route.txt", http.StatusNotFound)
			src := brokerSource(cipheraddr.New(s.URL())).String()
			requireRefusedBeforeTheRequest(t, s, binary, keyDir, exitUsageError, tooOldLine(src, "x.y"), word)
		}
	})
	t.Run("a 500 with the broker's error envelope", func(t *testing.T) {
		t.Parallel()
		var envelope struct {
			Code     string `json:"code"`
			Error    string `json:"error"`
			AnswerID string `json:"answer_id"`
		}
		if err := json.Unmarshal(readCapture(t, "settings-error-envelope.json"), &envelope); err != nil {
			t.Fatalf("decode settings-error-envelope.json: %v", err)
		}
		s := newCipherStandIn(t)
		s.answerSettingsCapture(t, "settings-error-envelope.json", http.StatusInternalServerError)
		refusal := (&apiError{Status: http.StatusInternalServerError, Code: envelope.Code, Message: envelope.Error, AnswerID: envelope.AnswerID}).Error()
		line := "agent-secrets: " + brokerSource(cipheraddr.New(s.URL())).String() +
			" could not say which kinds it declares (GET /v1/settings), which the dotted name x.y needs: " + refusal + "; nothing was asked\n"
		requireRefusedBeforeTheRequest(t, s, binary, keyDir, 1, line, "x.y")
	})
	t.Run("kinds: [], so x.y is a name of no kind", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerSettingsCapture(t, "settings-empty-kinds.json", http.StatusOK)
		requireRefusedBeforeTheRequest(t, s, binary, keyDir, exitUsageError, noKindLine("x.y", "x"), "x.y")
	})
	t.Run("kinds: [], so x.y=V runs", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerSettingsCapture(t, "settings-empty-kinds.json", http.StatusOK)
		s.answerReleaseCapture(t, "release-value-only.json", map[string]string{"x.y": "AIRLOCK_PLAIN_GITHUB"})
		requireRan(t, s, binary, keyDir, []string{"x.y"}, "x.y=V")
		requireKindsReadFirst(t, s, "x.y=V")
	})
	t.Run("an uppercase run against the 404 runs", func(t *testing.T) {
		t.Parallel()
		s := newCipherStandIn(t)
		s.answerSettingsCapture(t, "settings-missing-route.txt", http.StatusNotFound)
		s.answerReleaseCapture(t, "release-value-only.json", map[string]string{"FOO": "AIRLOCK_PLAIN_GITHUB"})
		requireRan(t, s, binary, keyDir, []string{"FOO"}, "FOO")
	})
}
