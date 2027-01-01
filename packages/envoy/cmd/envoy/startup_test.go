package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/internal/cmdtest"
)

const startRuns = 20

// oldScriptInput names the old script this test measures against, for its skip and its failure.
const oldScriptInput = "ENVOY_R19_TODAY, the path of scripts/envoy of sjawhar/dotfiles at 4e960e1ed1cf with its " +
	"http-url beside it (gh api 'repos/sjawhar/dotfiles/contents/scripts/envoy?ref=4e960e1ed1cf' -H " +
	"'Accept: application/vnd.github.raw', and the same for scripts/http-url)"

// TestStartToFirstRequest is c-requests part (4). For each envoy leaf that has an old form in the
// migration table, it takes the first row whose first new form is that leaf, and runs the new form
// (envoy as the release builds it) and the old form (the script ENVOY_R19_TODAY names) 20 times
// each, interleaved and in alternating order, on this host, against one recording fake listener.
// It measures from process start to the listener's receipt of the first request, or to exit when
// the call sends none. The Go command's median must be no more than the old form's for each leaf.
// Without ENVOY_R19_TODAY it skips, and names the missing input; with ENVOY_STARTUP_MEASURE=1 (the
// measurement run) it fails instead.
func TestStartToFirstRequest(t *testing.T) {
	today := os.Getenv("ENVOY_R19_TODAY")
	if today == "" {
		if os.Getenv("ENVOY_STARTUP_MEASURE") == "1" {
			t.Fatalf("ENVOY_STARTUP_MEASURE=1, and the measurement has no old form: set %s", oldScriptInput)
		}
		t.Skipf("the old form is not given: set %s", oldScriptInput)
	}
	if info, err := os.Stat(today); err != nil || info.Mode()&0o111 == 0 {
		t.Fatalf("ENVOY_R19_TODAY=%q is no executable file (%v): set %s", today, err, oldScriptInput)
	}
	cases := startupCases(migration)
	if len(cases) == 0 {
		t.Fatal("UNKNOWN: the migration table names no leaf with an old form, so nothing was measured")
	}
	fake := newFirstRequestListener(t)
	dir := t.TempDir()
	config := filepath.Join(dir, "envoy.json")
	if err := os.WriteFile(config, []byte(`{"envoy":{"enabled":true,"url":"`+fake.URL+`","token":"start-measure-token"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	message := filepath.Join(dir, "message.txt")
	if err := os.WriteFile(message, []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + dir, "ENVOY_CONFIG_FILE=" + config,
		"MACHINE_ID=host-a", "ENVOY_MACHINE_ID=host-a", "OMP_SESSION_ID=" + sessionA}
	bin := buildWithoutCgo(t, cmdtest.Command{Name: "envoy"})
	host, _ := os.Hostname()
	t.Logf("host %s, %s/%s, %d CPUs, listener %s, %d leaves", host, runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), fake.URL, len(cases))
	for _, c := range cases {
		argv := [][]string{
			append([]string{bin}, placeholders(c.newForm, config, message)...),
			append([]string{today}, placeholders(c.oldForm, config, message)...),
		}
		took := [2][]time.Duration{}
		for run := range startRuns {
			for step := range 2 {
				i := (step + run) % 2
				took[i] = append(took[i], fake.measure(t, argv[i], env))
			}
		}
		goMedian, oldMedian := median(took[0]), median(took[1])
		t.Logf("%s: envoy %s median %v; old envoy %s median %v; runs %v and %v",
			c.leaf, strings.Join(argv[0][1:], " "), goMedian, strings.Join(argv[1][1:], " "), oldMedian, took[0], took[1])
		if goMedian > oldMedian {
			t.Errorf("%s: the Go command's median %v is more than the old form's %v", c.leaf, goMedian, oldMedian)
		}
	}
}

type startupRow = clikit.MigrationRow

type startupCase struct {
	leaf, newForm, oldForm string
}

// startupCases gives, for each leaf that a row's first new form names, one row of the table whose
// old form is a call of envoy: the first row whose new form does not carry an inline --message
// TEXT, since envoy refuses an inline body inside an agent session and the measurement runs in
// one, else the leaf's first row.
func startupCases(table []startupRow) []startupCase {
	var cases []startupCase
	inline := map[string]bool{}
	for _, row := range table {
		old, ok := strings.CutPrefix(row.Old, "envoy ")
		if !ok || len(row.New) == 0 {
			continue
		}
		newForm := strings.TrimPrefix(row.New[0], "envoy ")
		leaf := formLeaf(newForm)
		at := slices.IndexFunc(cases, func(c startupCase) bool { return c.leaf == leaf })
		isInline := strings.Contains(newForm, "--message TEXT")
		switch {
		case at < 0:
			cases = append(cases, startupCase{leaf: leaf, newForm: newForm, oldForm: old})
			inline[leaf] = isInline
		case inline[leaf] && !isInline:
			cases[at] = startupCase{leaf: leaf, newForm: newForm, oldForm: old}
			inline[leaf] = false
		}
	}
	return cases
}

// formLeaf gives the command path of a form: its words up to the first flag or placeholder.
func formLeaf(form string) string {
	var path []string
	for _, word := range strings.Fields(form) {
		if strings.HasPrefix(word, "-") || strings.ToUpper(word) == word {
			break
		}
		path = append(path, word)
	}
	return strings.Join(path, " ")
}

// placeholders gives the words of a form with each placeholder of the table filled.
func placeholders(form, config, message string) []string {
	values := map[string]string{
		"SESSION": sessionB, "TOPIC": "notifications.team.example", "WORD...": "hello", "TEXT": "hello",
		"PATH": message, "ROLE": "example-lead", "FILE": config, "ID": "host-a", "SUBSTR": "work",
	}
	var words []string
	for _, word := range strings.Fields(form) {
		if value, ok := values[word]; ok {
			word = value
		}
		words = append(words, word)
	}
	return words
}

// firstRequestListener is the recording fake listener: it notes when each call's first request
// arrives, and the example rig's fake listener answers it.
type firstRequestListener struct {
	*httptest.Server
	mu    sync.Mutex
	first time.Time
}

func newFirstRequestListener(t *testing.T) *firstRequestListener {
	rig := exampleRig(t)
	target, err := url.Parse(rig.Listener.URL())
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	l := &firstRequestListener{}
	l.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		if l.first.IsZero() {
			l.first = time.Now()
		}
		l.mu.Unlock()
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(l.Close)
	return l
}

// measure runs argv and gives the time from its start to its first request, or to its exit when
// it sent none.
func (l *firstRequestListener) measure(t *testing.T, argv, env []string) time.Duration {
	t.Helper()
	l.mu.Lock()
	l.first = time.Time{}
	l.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env, cmd.Stdin = env, strings.NewReader("hello\n")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	start := time.Now()
	err := cmd.Start()
	if err != nil {
		t.Fatalf("%q: %v", argv, err)
	}
	err = cmd.Wait()
	exited := time.Now()
	l.mu.Lock()
	first := l.first
	l.mu.Unlock()
	if first.IsZero() {
		if err != nil {
			t.Fatalf("%q sent no request and failed: %v: %s", argv, err, out.String())
		}
		return exited.Sub(start)
	}
	return first.Sub(start)
}

func median(durations []time.Duration) time.Duration {
	sorted := slices.Clone(durations)
	slices.Sort(sorted)
	n := len(sorted)
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}

// TestStartupCasesNameEachLeafWithAnOldForm checks startupCases against a table written here: it
// takes each leaf once, from its first row without an inline body (or its first row when every
// row has one), and skips rows with no new form or an old form that does not call envoy.
func TestStartupCasesNameEachLeafWithAnOldForm(t *testing.T) {
	table := []startupRow{
		{Old: "bun envoy-send.ts SESSION WORD...", New: []string{"envoy session send SESSION --message-file -"}},
		{Old: "envoy help"},
		{Old: "envoy ps", New: []string{"envoy session list"}},
		{Old: "envoy ps --json", New: []string{"envoy session list --json"}},
		{Old: "envoy send TOPIC WORD...", New: []string{"envoy topic publish TOPIC --message TEXT", "envoy session send SESSION --message TEXT"}},
		{Old: "envoy send --message-file PATH TOPIC", New: []string{"envoy topic publish TOPIC --message-file PATH"}},
		{Old: "envoy send --message-file - TOPIC", New: []string{"envoy topic publish TOPIC --message-file -"}},
		{Old: "envoy role ROLE", New: []string{"envoy role view ROLE --message TEXT"}},
		{Old: "envoy config-check FILE", New: []string{"envoy config check --config FILE"}},
	}
	got := fmt.Sprint(startupCases(table))
	want := fmt.Sprint([]startupCase{
		{"session list", "session list", "ps"},
		{"topic publish", "topic publish TOPIC --message-file PATH", "send --message-file PATH TOPIC"},
		{"role view", "role view ROLE --message TEXT", "role ROLE"},
		{"config check", "config check --config FILE", "config-check FILE"},
	})
	if got != want {
		t.Fatalf("startupCases = %s, want %s", got, want)
	}
	if words := placeholders("send --message-file PATH SESSION", "/c", "/m"); !slices.Equal(words, []string{"send", "--message-file", "/m", sessionB}) {
		t.Fatalf("placeholders = %q", words)
	}
}
