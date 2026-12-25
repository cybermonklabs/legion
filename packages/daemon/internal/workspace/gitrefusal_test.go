package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

const refusalAdvertised = "1111111111111111111111111111111111111111"

func advertiseRefs(w http.ResponseWriter) {
	pkt := func(line string) string { return fmt.Sprintf("%04x%s", len(line)+4, line) }
	w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
	_, _ = fmt.Fprint(w, pkt("# service=git-upload-pack\n")+"0000"+
		pkt(refusalAdvertised+" HEAD\x00multi_ack_detailed side-band-64k ofs-delta\n")+pkt(refusalAdvertised+" refs/heads/main\n")+"0000")
}

func refuse(w http.ResponseWriter, retryAfter string) {
	w.Header().Set("Retry-After", retryAfter)
	http.Error(w, "rate limited", http.StatusTooManyRequests)
}

// refusingGitHub stands in for GitHub and a git cache behind git's proxy, and answers 429 to every
// request but these: acme/gadgets advertises its refs, so that its pack's POST is the one refused;
// acme/retried advertises them once it has refused the first read, with a Retry-After of 0, which
// git retries at once and says nothing of; acme/moved redirects its refs to the cache; and
// acme/private asks a request that carries no credential for one.
func refusingGitHub(t *testing.T) []string {
	t.Helper()
	var mu sync.Mutex
	asked := map[string]int{}
	return fixturegit.ServeBehindProxy(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked[r.Host+r.URL.Path]++
		before := asked[r.Host+r.URL.Path] - 1
		mu.Unlock()
		github := r.Host == "github.com"
		switch {
		case github && r.URL.Path == "/acme/gadgets.git/info/refs", github && r.URL.Path == "/acme/retried.git/info/refs" && before > 0,
			r.Host == "git-cache.example.test" && r.URL.Path == "/acme/moved.git/info/refs":
			advertiseRefs(w)
		case github && r.URL.Path == "/acme/retried.git/info/refs":
			refuse(w, "0")
		case github && r.URL.Path == "/acme/moved.git/info/refs":
			http.Redirect(w, r, "https://git-cache.example.test/acme/moved.git/info/refs?"+r.URL.RawQuery, http.StatusFound)
		case github && strings.HasPrefix(r.URL.Path, "/acme/private.git/") && r.Header.Get("Authorization") == "":
			w.Header().Set("WWW-Authenticate", `Basic realm="GitHub"`)
			http.Error(w, "credentials needed", http.StatusUnauthorized)
		default:
			refuse(w, "1")
		}
	}), "github.com", "git-cache.example.test")
}

// gitRefusalReceipts reads each line of log as a receipt stamped within the last minute, and
// returns them without their stamps.
func gitRefusalReceipts(t *testing.T, log string) []map[string]any {
	t.Helper()
	var receipts []map[string]any
	for line := range strings.Lines(log) {
		var receipt map[string]any
		if err := json.Unmarshal([]byte(line), &receipt); err != nil {
			t.Fatalf("a line of the log is no JSON object: %q: %v", line, err)
		}
		at, _ := receipt["observed_timestamp_seconds"].(float64)
		if since := time.Since(time.Unix(int64(at), 0)); since < -time.Second || since > time.Minute {
			t.Errorf("receipt %q is not stamped with the time git was refused", line)
		}
		delete(receipt, "observed_timestamp_seconds")
		receipts = append(receipts, receipt)
	}
	return receipts
}

func TestEachGitOfAPodRecordsEachHTTP429GitHubAnswered(t *testing.T) {
	t.Parallel()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("this test drives a real git: %v", err)
	}
	wrapper := podGitWrapper(t, git)
	served := refusingGitHub(t)
	proxy := ""
	for _, pair := range served {
		if value, ok := strings.CutPrefix(pair, "https_proxy=http://"); ok {
			proxy = value
		}
	}
	refusal := func(repository, credential string) map[string]any {
		return map[string]any{"msg": "github_quota_refusal", "source": "git", "credential": credential, "resource": "git", "status": float64(429),
			"class": "git_transport", "owner": "acme", "repository": repository, "role": "tester", "issue": "ABC-1"}
	}
	// git retries a 429 from 2.54 on; an older one, such as the worker image's, meets it once.
	version, err := exec.Command(git, "version").Output()
	if err != nil {
		t.Fatalf("git version: %v", err)
	}
	var major, minor int
	if _, err := fmt.Sscanf(string(version), "git version %d.%d", &major, &minor); err != nil {
		t.Fatalf("git version printed %q: %v", version, err)
	}
	retried, retriedSays, retriedCode := major > 2 || major == 2 && minor >= 54, "", 0
	if !retried {
		retriedSays, retriedCode = "returned error: 429", 128
	}
	t.Logf("%s retries a 429: %t", strings.TrimSpace(string(version)), retried)
	for _, tc := range []struct {
		name, says string
		env, args  []string
		code       int
		want       []map[string]any
	}{
		{name: "a refused read of the refs", says: "returned error: 429", code: 128,
			args: []string{"ls-remote", "https://github.com/acme/widgets.git"}, want: []map[string]any{refusal("widgets", "anonymous")}},
		{name: "a refused pack of a fetch, which the wrapper hands git itself", says: "RPC failed; HTTP 429", code: 128,
			args: []string{"fetch", "https://github.com/acme/gadgets.git", "main"}, want: []map[string]any{refusal("gadgets", "anonymous")}},
		{name: "a refusal git retries past and prints nothing of, or meets once", says: retriedSays, code: retriedCode,
			args: []string{"-c", "http.maxRetries=2", "ls-remote", "https://github.com/acme/retried.git"}, want: []map[string]any{refusal("retried", "anonymous")}},
		{name: "a refusal by a host that is not GitHub", says: "returned error: 429", code: 128,
			args: []string{"ls-remote", "https://git-cache.example.test/acme/widgets.git"}},
		{name: "a refusal by the host GitHub redirected git to", says: "redirecting to https://git-cache.example.test/", code: 128,
			args: []string{"fetch", "https://github.com/acme/moved.git", "main"}},
		{name: "a refusal the airlock carried and logs itself", says: "returned error: 429", code: 128,
			args: []string{"-c", "http.https://github.com/.proxy=http://agent-secrets:grant@" + proxy, "ls-remote", "https://github.com/acme/widgets.git"}},
		{name: "a refusal of a credential no helper of Legion's gave", says: "returned error: 429", code: 128,
			args: []string{"-c", "credential.https://github.com.helper=!f() { echo username=x-access-token; echo password=fixture; }; f",
				"ls-remote", "https://github.com/acme/private.git"},
			want: []map[string]any{refusal("private", "unknown")}},
		{name: "a git its caller traces itself", says: "returned error: 429", code: 128, env: []string{GitTraceVariable + "=0"},
			args: []string{"ls-remote", "https://github.com/acme/widgets.git"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmp, repo := t.TempDir(), t.TempDir()
			if out, err := exec.Command(git, "init", "-q", repo).CombinedOutput(); err != nil {
				t.Fatalf("git init: %v: %s", err, out)
			}
			env := append(append(append(os.Environ(), served...), "GIT_ALLOW_PROTOCOL=https", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull,
				"GIT_TERMINAL_PROMPT=0", "HOME="+tmp, "TMPDIR="+tmp, "LEGION_ROLE=tester", "LEGION_ISSUE=ABC-1"), tc.env...)
			var log lockedLines
			traced, stop := StartGitRefusals(env, &log)
			run := exec.Command(wrapper, tc.args...)
			run.Dir, run.Env = repo, traced
			var said strings.Builder
			run.Stderr = &said
			_ = run.Run()
			stop()
			if code := run.ProcessState.ExitCode(); code != tc.code || !strings.Contains(said.String(), tc.says) {
				t.Fatalf("git %s: exit %d, stderr %q; want exit %d and a stderr that says %q", strings.Join(tc.args, " "), code, said.String(), tc.code, tc.says)
			}
			if got := gitRefusalReceipts(t, log.String()); !slices.EqualFunc(got, tc.want, func(a, b map[string]any) bool { return fmt.Sprint(a) == fmt.Sprint(b) }) {
				t.Fatalf("the record wrote %v, want %v", got, tc.want)
			}
			if left, _ := filepath.Glob(filepath.Join(tmp, "legion-git-*")); len(left) != 0 {
				t.Errorf("the record left %v behind", left)
			}
		})
	}
}

func TestARecordReadsAProcessOnceItsLastEventIsWhole(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const sid = "20261225T020000.000000Z-H00000000-P00000001/20261225T020000.100000Z-H00000000-P00000002"
	trace := filepath.Join(dir, "20261225T020000.100000Z-H00000000-P00000002")
	write := func(text string) {
		file, err := os.OpenFile(trace, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.WriteString(text); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
	}
	var log lockedLines
	record := &GitRefusalRecord{Dir: dir, Role: "tester", Write: func(line []byte) { _, _ = log.Write(line) }}
	write(`{"event":"start","sid":"` + sid + `","time":"2026-12-25T02:00:00.100000Z","argv":["/usr/lib/git-core/git-remote-https","origin","https://github.com/acme/widgets.git"]}` + "\n" +
		`{"event":"data","sid":"` + sid + `","time":"2026-12-25T02:00:01.000000Z","category":"http","key":"http/429-retry-after","value":"-1"}` + "\n" +
		`{"event":"atexit","sid":"` + sid + `"`)
	record.Sweep(false)
	if log.String() != "" {
		t.Fatalf("a sweep before the process's last event was whole wrote %q", log.String())
	}
	write(`,"time":"2026-12-25T02:00:02.000000Z"}` + "\n")
	record.Sweep(false)
	record.Sweep(false)
	want := fmt.Sprintf(`{"msg":"github_quota_refusal","source":"git","credential":"anonymous","resource":"git","status":429,"observed_timestamp_seconds":%d,"class":"git_transport","owner":"acme","repository":"widgets","role":"tester"}`+"\n",
		time.Date(2026, 12, 25, 2, 0, 1, 0, time.UTC).Unix())
	if got := log.String(); got != want {
		t.Fatalf("sweeps after the process's last event wrote\n%s\nwant\n%s", got, want)
	}
	if _, err := os.Stat(trace); !os.IsNotExist(err) {
		t.Errorf("the process's events are still in the record (%v)", err)
	}
}

// The events below are git's own, trimmed to the fields a record reads, as git 2.56.1 and Debian's
// git 2.47.3 wrote them for a 429 from a stand-in server; each row is one process of git's remote
// helper.
func TestARecordCountsEach429OfAGitOnce(t *testing.T) {
	t.Parallel()
	data := func(key, value string) string {
		return `{"event":"data","time":"2026-12-25T02:24:24.148233Z","category":"http","key":"` + key + `","value":"` + value + `"}`
	}
	failed := func(msg string) string {
		return `{"event":"error","time":"2026-12-25T02:24:24.149256Z","msg":"` + msg + `"}`
	}
	const access = "unable to access 'https://github.com/acme/widgets.git/': The requested URL returned error: "
	for _, tc := range []struct {
		name   string
		events []string
		want   int
	}{
		{"a 429 git retried past, printing nothing", []string{data("http/429-retry-after", "-1"), data("http/429-retry-source", "config-default")}, 1},
		{"a 429 git met with its retries off", []string{data("http/429-retry-after", "-1"), failed(access + "429")}, 1},
		{"two 429s, after which git gave up", []string{data("http/429-retry-after", "-1"), failed("rate limited, waiting 1 seconds before retry"),
			data("http/retry-sleep-seconds", "1"), data("http/429-retry-after", "-1"), data("http/429-error", "retries-exhausted"),
			failed("rate limited by 'https://github.com/acme/widgets.git/', please try again in 1 seconds")}, 2},
		{"an older git's refused read of the refs", []string{failed(access + "429")}, 1},
		{"an older git's refused pack", []string{failed("RPC failed; HTTP 429 curl 22 The requested URL returned error: 429")}, 1},
		{"a 403", []string{failed(access + "403")}, 0},
	} {
		dir := t.TempDir()
		events := append(append([]string{`{"event":"start","time":"2026-12-25T02:24:24.126315Z","argv":["/usr/lib/git-core/git-remote-https","origin","https://github.com/acme/widgets.git"]}`},
			tc.events...), `{"event":"atexit","time":"2026-12-25T02:24:24.150000Z"}`)
		if err := os.WriteFile(filepath.Join(dir, "20261225T022424.126000Z-H00000000-P00000001"), []byte(strings.Join(events, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var log lockedLines
		(&GitRefusalRecord{Dir: dir, Write: func(line []byte) { _, _ = log.Write(line) }}).Sweep(false)
		if got := strings.Count(log.String(), `"msg":"github_quota_refusal"`); got != tc.want || strings.Count(log.String(), "\n") != tc.want {
			t.Errorf("%s: the record wrote %q, want %d receipts", tc.name, log.String(), tc.want)
		}
	}
}

func TestGitWritesItsEventsWhileNothingReadsTheRecord(t *testing.T) {
	t.Parallel()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("this test drives a real git: %v", err)
	}
	dir, err := makeGitTraceDir(false, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env := gitTraceEnv(append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull), dir)
	// git writes each of these 2,000 settings as an event, some 600 KB, past what any socket's
	// buffer holds for a reader that does not read.
	var config strings.Builder
	config.WriteString("[fixture]\n")
	for i := range 2000 {
		fmt.Fprintf(&config, "\tsetting%04d = %s\n", i, strings.Repeat("v", 256))
	}
	large := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(large, []byte(config.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	for _, run := range []struct {
		config string
		args   []string
	}{
		{large, []string{"version"}},
		{os.DevNull, []string{"-c", "alias.many=!i=0; while [ $i -lt 200 ]; do git version >/dev/null; i=$((i+1)); done", "many"}},
	} {
		cmd := exec.CommandContext(ctx, git, run.args...)
		cmd.WaitDelay = 5 * time.Second
		cmd.Dir, cmd.Env = t.TempDir(), append(slices.Clone(env), "GIT_CONFIG_GLOBAL="+run.config, gitTraceParamsVariable+"=fixture.*")
		if out, err := cmd.CombinedOutput(); err != nil || ctx.Err() != nil {
			t.Fatalf("git %s with a record nothing reads: %v (%v): %s", strings.Join(run.args, " "), err, ctx.Err(), out)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) < 202 {
		t.Fatalf("the record holds %d files (%v), want one for each git process", len(entries), err)
	}
	var log lockedLines
	(&GitRefusalRecord{Dir: dir, Write: func(line []byte) { _, _ = log.Write(line) }}).Sweep(true)
	if entries, err := os.ReadDir(dir); log.String() != "" || err != nil || len(entries) != 0 {
		t.Fatalf("a last sweep of gits that met no 429 wrote %q and left %d files (%v)", log.String(), len(entries), err)
	}
}
