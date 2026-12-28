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

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/placeholder"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
)

type cipherStandIn struct {
	srv *httptest.Server

	mu             sync.Mutex
	calls          []string
	signed         [][]string
	settingsStatus int
	settingsType   string
	settingsBody   []byte
	release        []byte
}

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

func (s *cipherStandIn) URL() string { return s.srv.URL }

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

var captureMarker = regexp.MustCompile(`\$\{PLACEHOLDER_([0-9]+)\}`)

func capturePlaceholder(n int) string {
	return placeholder.Prefix + fmt.Sprintf(capturePlaceholderStem+"%013d", n)
}

const capturePlaceholderStem = "CaPtUrEdPlAcEhOlDeR"

var filledPlaceholder = regexp.MustCompile(regexp.QuoteMeta(placeholder.Prefix+capturePlaceholderStem) + `([0-9]{13})`)

var captureResultPlaceholder = placeholder.Prefix + "result-" + "ReSuLtSgRaNtCaPtUrEdPlAcEhOlDeRx"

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

func (s *cipherStandIn) answerKinds(t *testing.T, kinds ...SettingsKind) {
	t.Helper()
	settings := fakeSettings
	settings.Kinds = append([]SettingsKind{}, kinds...)
	s.answerSettings(t, settings)
}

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

func (s *cipherStandIn) answerReleaseCapture(t *testing.T, file string, served map[string]string) releaseCaptures {
	t.Helper()
	entries := make(map[string]releaseEntry, len(served))
	for requested, captured := range served {
		entries[requested] = releaseEntry{from: captured}
	}
	return s.answerRelease(t, file, entries)
}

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

type releaseCaptures struct {
	file    string
	entries map[string]capturedEntries
}

type capturedEntries struct {
	values, names map[string]json.RawMessage
}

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

func (s *cipherStandIn) answerRelease(t *testing.T, file string, served map[string]releaseEntry) releaseCaptures {
	t.Helper()
	return s.answerReleaseThrough(t, file, served, s.srv.URL, "")
}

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

func captureValue(t *testing.T, file, name string) string {
	t.Helper()
	_, values, _, _ := captureRelease(t, file)
	var value string
	if err := json.Unmarshal(values[name], &value); err != nil {
		t.Fatalf("the capture %s hands over no value %s: %v", file, name, err)
	}
	return value
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encode %T: %v", v, err)
	}
	return raw
}

func (s *cipherStandIn) requests() int {
	return s.took(func(call string) bool { return call == "POST /v1/requests" })
}

func (s *cipherStandIn) releases() int {
	return s.took(func(call string) bool {
		return strings.HasPrefix(call, "POST /v1/grants/") && strings.HasSuffix(call, "/values")
	})
}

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

func (s *cipherStandIn) signedNames() [][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.signed)
}

func (s *cipherStandIn) callLog() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

const childRan = "the-child-ran\n"

var childCommand = []string{"--", "sh", "-c", "echo the-child-ran"}

func (s *cipherStandIn) runNames(t *testing.T, binary, keyDir string, words ...string) (stdout, stderr string, exit int) {
	t.Helper()
	return runAgentSecrets(t, binary, s.URL(), keyDir, nil, slices.Concat(words, childCommand)...)
}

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

func requireRan(t *testing.T, s *cipherStandIn, binary, keyDir string, signed []string, words ...string) {
	t.Helper()
	stdout, stderr, exit := s.runNames(t, binary, keyDir, words...)
	if exit != 0 || stdout != childRan {
		t.Errorf("%q: exit %d, stdout %q, stderr %q; want exit 0 and the command run", words, exit, stdout, stderr)
	}
	requireSigned(t, s, signed...)
}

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

func (s *cipherStandIn) runChild(t *testing.T, binary, keyDir string, parent []string, words ...string) (child []string, stderr string, exit int) {
	t.Helper()
	return s.runChildIn(t, binary, keyDir, "", parent, words...)
}

func (s *cipherStandIn) runChildIn(t *testing.T, binary, keyDir, dir string, parent []string, words ...string) (child []string, stderr string, exit int) {
	t.Helper()
	stdout, stderr, exit := s.runIsolated(t, binary, keyDir, dir, parent, slices.Concat(words, []string{"--", "env"})...)
	return envEntries(stdout), stderr, exit
}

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

func envEntries(stdout string) []string {
	if stdout == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
}

func (s *cipherStandIn) requireChild(t *testing.T, binary, keyDir string, parent []string, words ...string) []string {
	t.Helper()
	return s.requireChildIn(t, binary, keyDir, "", parent, words...)
}

func (s *cipherStandIn) requireChildIn(t *testing.T, binary, keyDir, dir string, parent []string, words ...string) []string {
	t.Helper()
	child, stderr, exit := s.runChildIn(t, binary, keyDir, dir, parent, words...)
	if exit != 0 || child == nil {
		t.Fatalf("%q: exit %d, stderr %q; want exit 0 and the command run", words, exit, stderr)
	}
	return child
}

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

func childValues(child []string, key string) []string {
	var values []string
	for _, entry := range child {
		if value, ok := strings.CutPrefix(entry, key+"="); ok {
			values = append(values, value)
		}
	}
	return values
}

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

func requireChildValue(t *testing.T, child []string, key, want string) {
	t.Helper()
	if got := childValues(child, key); len(got) != 1 || got[0] != want {
		t.Errorf("the command's %s: %s; want it once, holding %q", key, shownValues(got), want)
	}
}

func requireNoChildKey(t *testing.T, child []string, key string) {
	t.Helper()
	if got := childValues(child, key); len(got) != 0 {
		t.Errorf("the command holds %s: %s; want no such variable", key, shownValues(got))
	}
}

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

func shownChildValue(value string) string {
	if value == "" || filledPlaceholder.FindString(value) == value {
		return strconv.Quote(value)
	}
	return fmt.Sprintf("a value of %d bytes (not printed)", len(value))
}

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

func malformedVariableLine(name string) string {
	return "agent-secrets: the variable " + name + "= gives is no shell variable name: letters, digits and _, the first not a digit " + valueNotPrinted + "; nothing was asked\n"
}

func noKindLine(name, label string) string {
	return "agent-secrets: " + name + " is a dotted name, and " + label + " is no kind the broker declares, so nothing names its variable: give it one as " + name + "=VARIABLE; nothing was asked\n"
}

func sameKindLine(first, second, kind string) string {
	return "agent-secrets: " + first + " and " + second + " are two secrets of the kind " + kind + ", and a run takes one secret of a kind, whatever its variable; nothing was asked\n"
}

func claimLine(first, second, variable string) string {
	return "agent-secrets: " + first + " and " + second + " both claim the variable " + variable + "; nothing was asked\n"
}

func severalVariablesLine(word, kind string, variables ...string) string {
	return fmt.Sprintf("agent-secrets: %s: the kind %s declares %d variables (%s), and =VARIABLE takes the place of a kind's one variable; nothing was asked\n",
		word, kind, len(variables), strings.Join(variables, ", "))
}

func tooOldLine(src, dotted string) string {
	return "agent-secrets: " + src + " declares no kinds, as a broker from before the kinds does; nothing was asked: the broker is too old for the dotted name " + dotted + "\n"
}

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
		{"two datadog secrets, each of its own variable", []string{"datadog.example.read=A", "datadog.example.write=B"},
			sameKindLine("datadog.example.read", "datadog.example.write", "datadog")},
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
