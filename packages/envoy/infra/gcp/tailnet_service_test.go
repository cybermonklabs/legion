package gcp

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/sjawhar/envoy/testexec"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/testwait"
)

// These tests sit inside the package because the pieces they run are unexported; they reach the
// shell through shellCommand, by /bin/sh or the words of ENVOY_TEST_SHELL, so the scripts run
// under both dash and bash. A missing shell or tool fails the test rather than
// skipping it.

// The stand-ins every script test puts first on PATH, all logging to FAKE/calls, each line
// starting with the fake clock in FAKE/clock:
//   - tailscale answers `status --json --peers=false` as the indented JSON the CLI prints, for the
//     node in FAKE/self-id (failing without one), with the self node's service-host capability
//     listing another Service always and SVC only while FAKE/approved and FAKE/advertised both
//     exist; a second capability names SVC too, which must not count. It keeps the advertisement
//     in FAKE/advertised, answers a certificate order for CERT by FAKE/cert-mode (ok, fail, or by
//     default `invalid domain`), and logs out by forgetting the node.
//   - sleep moves the clock on, runs FAKE/hook with $now and $d set, and ends the script once the
//     clock reaches FAKE/limit.
//   - date prints the fake clock for +%s; timeout logs its bound and runs the rest.
const fakeTailnetTailscale = `#!/bin/sh
d=FAKE
a="$*"
case "$1" in --socket=*) a=${a#"$1 "} ;; esac
r=
[ -e READY ] && r=" [ready]"
echo "$(cat "$d/clock") tailscale $*$r" >>"$d/calls"
case "$a" in
"status --json --peers=false")
  [ -s "$d/self-id" ] || exit 1
  printf '{\n  "Version": "1.104.1",\n  "BackendState": "Running",\n  "Self": {\n    "ID": "%s",\n    "HostName": "example-host-a",\n' "$(cat "$d/self-id")"
  printf '    "Capabilities": [\n      "example-cap",\n      "service-host"\n    ],\n'
  printf '    "CapMap": {\n      "example-cap": [\n        {\n          "SVC": []\n        }\n      ],\n'
  printf '      "service-host": [\n        {\n          "SVC-two": [\n            "100.100.100.1"\n          ]'
  if [ -e "$d/approved" ] && [ -e "$d/advertised" ]; then
    printf ',\n          "SVC": [\n            "100.100.100.2",\n            "fd7a:115c:a1e0::2"\n          ]'
  fi
  printf '\n        }\n      ]\n    },\n    "Online": true\n  }\n}\n' ;;
"debug prefs")
  if [ -e "$d/advertised" ]; then printf '{\n\t"AdvertiseServices": [\n\t\t"SVC"\n\t]\n}\n'; else printf '{\n\t"AdvertiseServices": null\n}\n'; fi ;;
"serve advertise SVC") touch "$d/advertised" ;;
"serve drain SVC") rm -f "$d/advertised" ;;
"cert --cert-file=- --key-file=- CERT")
  case "$(cat "$d/cert-mode" 2>/dev/null)" in
  ok) echo "-----BEGIN CERTIFICATE-----" ;;
  fail) echo "acme: authorization for CERT failed" >&2; exit 1 ;;
  *) echo '500 Internal Server Error: invalid domain "CERT"; must be one of ["example-host-a.example-tailnet.ts.net"]' >&2; exit 1 ;;
  esac ;;
logout) rm -f "$d/self-id" "$d/advertised" ;;
*) echo "unexpected: tailscale $*" >&2; exit 2 ;;
esac
`

const fakeTailnetSleep = `#!/bin/sh
d=FAKE
now=$(( $(cat "$d/clock") + ${1%%.*} ))
echo $now >"$d/clock.$$" && mv "$d/clock.$$" "$d/clock"
r=no
[ -e READY ] && r=yes
echo "$now sleep $1 ready=$r" >>"$d/calls"
[ -f "$d/hook" ] && . "$d/hook"
[ "$now" -lt "$(cat "$d/limit")" ] || kill -TERM $PPID
exit 0
`

const fakeTailnetDate = `#!/bin/sh
case "$*" in *+%s*) cat FAKE/clock ;; *) exec REALDATE "$@" ;; esac
`

const fakeTailnetTimeout = `#!/bin/sh
echo "$(cat FAKE/clock) timeout $1" >>FAKE/calls
shift
exec "$@"
`

// tailnetRigStart is the clock every rig starts at.
const tailnetRigStart = 1000

const (
	tailnetRigService     = "example"
	tailnetRigCertificate = "example.example-tailnet.ts.net"
	tailnetRigGrace       = 60
	tailnetRigNode        = "nAAAACNTRL"
)

// tailnetRig is one pod's state volume, rooted in a test directory, with the stand-ins first on
// PATH and the host the scripts are rendered from.
type tailnetRig struct {
	fake     string
	host     tailnetServiceHost
	observed *tailnetObservation
}

// newTailnetRig is a rig for a host each configure shapes (tailnetWithCertificate), whose
// tailscaled runs as node selfID ("" for none).
func newTailnetRig(t *testing.T, selfID string, configure ...func(*tailnetServiceHost)) *tailnetRig {
	t.Helper()
	shell := strings.Fields(os.Getenv("ENVOY_TEST_SHELL"))
	if len(shell) == 0 {
		shell = []string{"/bin/sh"}
	}
	for _, tool := range append(shell[:1], "cat", "grep", "sed", "awk", "head", "tail", "tr", "mv", "rm", "touch") {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is not on PATH; the Tailscale image carries it, and this test fails rather than skips", tool)
		}
	}
	realDate, err := exec.LookPath("date")
	require.NoError(t, err, "date is not on PATH")
	dir := t.TempDir()
	r := &tailnetRig{
		fake: filepath.Join(dir, "fake"),
		host: tailnetServiceHost{
			paths:         tailnetServicePaths{mount: filepath.Join(dir, "state")},
			name:          tailnetRigService,
			authKeySecret: "example-auth-key",
			authKeyKey:    "TS_AUTHKEY",
			tags:          []string{"tag:example"},
			serveConfig:   "/etc/tailscale/serve.json",
			graceSeconds:  tailnetRigGrace,
		},
	}
	for _, c := range configure {
		c(&r.host)
	}
	bin := filepath.Join(dir, "bin")
	for _, d := range []string{r.fake, r.host.paths.mount, bin} {
		require.NoError(t, os.MkdirAll(d, 0o755))
	}
	// The paths go in as shell words: the test's directory may hold a space or a quote.
	q := core.ShellQuote
	fill := strings.NewReplacer("FAKE", q(r.fake), "READY", q(r.host.paths.ready()), "REALDATE", q(realDate),
		"SVC", r.host.service(), "CERT", tailnetRigCertificate)
	for name, body := range map[string]string{
		"tailscale": fakeTailnetTailscale, "sleep": fakeTailnetSleep,
		"date": fakeTailnetDate, "timeout": fakeTailnetTimeout,
	} {
		require.NoError(t, testexec.WriteFile(filepath.Join(bin, name), []byte(fill.Replace(body)), 0o755))
	}
	r.set(t, "clock", strconv.Itoa(tailnetRigStart))
	r.set(t, "limit", strconv.Itoa(1<<30))
	if selfID != "" {
		r.set(t, "self-id", selfID)
	}
	return r
}

func tailnetWithCertificate(h *tailnetServiceHost) { h.certificate = tailnetRigCertificate }

// set writes one of the stand-ins' files.
func (r *tailnetRig) set(t *testing.T, name, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(r.fake, name), []byte(content+"\n"), 0o644))
}

// hook has every stand-in sleep run body, with $now the clock it moved to and $d the stand-ins'
// directory, which body quotes: the test's directory may hold a space.
func (r *tailnetRig) hook(t *testing.T, body string) { r.set(t, "hook", body) }

// flag writes the advertise gate's flag naming node, as a consumer's gate writes it.
func (r *tailnetRig) flag(t *testing.T, node string) {
	t.Helper()
	require.NoError(t, os.WriteFile(r.host.paths.advertiseFlag(), []byte(node+" claim 1/example-host-a\n"), 0o644))
}

func (r *tailnetRig) env() []string {
	return append(os.Environ(), "PATH="+filepath.Join(filepath.Dir(r.fake), "bin")+string(os.PathListSeparator)+os.Getenv("PATH"), "TMPDIR="+r.fake)
}

type tailnetEvent struct {
	at   int
	what string
}

func (r *tailnetRig) events(t *testing.T) []tailnetEvent {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.fake, "calls"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []tailnetEvent
	if len(bytes.TrimSpace(b)) == 0 {
		return out
	}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		at, what, ok := strings.Cut(line, " ")
		n, err := strconv.Atoi(at)
		if !ok || err != nil {
			t.Fatalf("a stand-in logged a line with no clock: %q", line)
		}
		out = append(out, tailnetEvent{n, what})
	}
	return out
}

// run runs the advertiser until the clock has moved seconds on, and returns the calls it made and
// what it printed. The fake sleep ends the script at that limit, which is the run's end: the shell
// is bounded only by the test's deadline (shellCommandUntilTheTestDeadline), since the wall time
// the fake clock's steps take is the machine's. A rig the test observes (observe) logs its
// measurement of the run before the check of how the run ended, so a run killed at its deadline
// keeps it.
func (r *tailnetRig) run(t *testing.T, seconds int) ([]tailnetEvent, string) {
	t.Helper()
	clock, err := os.ReadFile(filepath.Join(r.fake, "clock"))
	require.NoError(t, err)
	now, _ := strconv.Atoi(strings.TrimSpace(string(clock)))
	r.set(t, "limit", strconv.Itoa(now+seconds))
	cmd := shellCommandUntilTheTestDeadline(t, "-c", tailnetAdvertiserScript(r.host))
	cmd.Env = r.env()
	if r.observed != nil {
		r.observed.begin(t, now, now+seconds)
	}
	out, _ := cmd.CombinedOutput()
	if r.observed != nil {
		r.observed.end(t, cmd)
	}
	if killedBySignal(cmd) {
		t.Fatalf("the advertiser did not stop at its clock limit:\n%s", out)
	}
	return r.events(t), string(out)
}

// observe has the rig measure each of its runs, for a test whose question is how long the fake
// clock's steps take on this machine. It rewrites the stand-ins newTailnetRig wrote
// (tailnetObservedStandIn), each with a start row before its own lines and an end row where it
// ends, and leaves those lines as they were: what each stand-in prints, logs to FAKE/calls, does to
// the clock, runs from the hook, signals, execs and exits with is unchanged. Each run then logs,
// through t, its real time and how it ended, and every row the stand-ins wrote
// (tailnetObservation). The rows are evidence and no verdict: nothing here fails the test, and a
// stand-in it cannot rewrite keeps its plain form and is logged as unobserved, its counts as
// unavailable.
func (r *tailnetRig) observe(t *testing.T, label string) {
	t.Helper()
	o := &tailnetObservation{label: label, rows: filepath.Join(r.fake, "observe"), tools: map[string]bool{}}
	t.Logf("tailnet-observe\t%s\tformat\t%s", label, tailnetObserveFormat)
	bin := filepath.Join(filepath.Dir(r.fake), "bin")
	for _, tool := range tailnetObservedTools {
		path := filepath.Join(bin, tool)
		text, err := tailnetObservedStandIn(r.fake, tool, path)
		if err == nil {
			// Written beside the stand-in and moved over it, so a write that fails leaves the plain one.
			staged := path + ".observed"
			if err = testexec.WriteFile(staged, []byte(text), 0o755); err == nil {
				err = os.Rename(staged, path)
			}
		}
		if err != nil {
			t.Logf("tailnet-observe\t%s\tunobserved\t%s: %v", label, tool, err)
			continue
		}
		o.tools[tool] = true
	}
	r.observed = o
}

// tailnetObservedTools are the stand-ins an observed rig rewrites: every one newTailnetRig writes.
var tailnetObservedTools = []string{"tailscale", "sleep", "date", "timeout"}

// tailnetObserveFormat is the legend an observed rig logs once: what each field of its lines holds
// and how finely each clock counts.
const tailnetObserveFormat = "row=uptime clock tool start|end pid stat|status args" +
	"\tuptime=the first field of /proc/uptime, seconds since boot in 0.01 s ticks, read by the stand-in's shell builtin" +
	"\tclock=FAKE/clock as the row was written" +
	"\tstart=the stand-in's /proc/self/stat whole, whose field 22 (starttime) is when the kernel made it, in 0.01 s ticks since boot, then its arguments" +
	"\tend=the status it exits with; a start with no end exec'd another program (date with no +%s, timeout), exited before its last line, or ran on when the rows were read" +
	"\tstep=the uptimes of two sleep starts in a row bound one step of the fake clock, with all the work and forks between them" +
	"\treal=Go's monotonic clock, from just before the shell starts to just after Wait returns" +
	"\tuser,sys,nvcsw,nivcsw=the rusage wait4 gave for the shell, the descendants it reaped included"

// tailnetObserveStart is the shell an observed stand-in runs first, with TOOL its name and FAKE the
// stand-ins' directory. obs_row appends one tab-separated row to FAKE/observe: the time since boot,
// the fake clock, the stand-in, the row's kind (start or end), the stand-in's pid and the row's two
// words, for a start its /proc/self/stat, whose starttime is when the kernel made the process, and
// its arguments, for an end its exit status. Every read and the append are the shell's own builtins
// and redirections, as testexec.MarkStart's are, so a row forks nothing. A reading that fails is
// "unavailable", silently, and a row that cannot be appended is dropped: either way the stand-in
// goes on as it would have.
const tailnetObserveStart = `obs_tool=TOOL
obs_row() {
  { read -r obs_up obs_idle </proc/uptime; } 2>/dev/null || obs_up=unavailable
  { read -r obs_clock <FAKE/clock; } 2>/dev/null || obs_clock=unavailable
  { printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$obs_up" "$obs_clock" "$obs_tool" "$1" "$$" "$2" "$3" >>FAKE/observe; } 2>/dev/null
}
{ read -r obs_stat </proc/self/stat; } 2>/dev/null || obs_stat=unavailable
obs_row start "$obs_stat" "$*"
`

// tailnetObserveEnd ends a stand-in that runs off its last line with its end row, then exits with
// the status it had there, as running off the end would have.
const tailnetObserveEnd = `obs_rc=$?
obs_row end "$obs_rc" ""
exit "$obs_rc"
`

// tailnetObservedStandIn is the stand-in at path, which newTailnetRig wrote for tool, with
// tailnetObserveStart after its first line and its end row where it ends: just before sleep's
// closing exit 0, and after the last line of tailscale and date (tailnetObserveEnd), which date's
// exec of the real date never reaches. timeout gets no end row, since it ends by exec-ing the
// command it bounds. It refuses a stand-in whose first or closing line is not the one it expects.
func tailnetObservedStandIn(fake, tool, path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	body, ok := strings.CutPrefix(string(b), "#!/bin/sh\n")
	if !ok {
		return "", errors.New("its first line is not #!/bin/sh")
	}
	switch tool {
	case "sleep":
		head, found := strings.CutSuffix(body, "\nexit 0\n")
		if !found {
			return "", errors.New("its last line is not exit 0")
		}
		body = head + "\nobs_row end 0 \"\"\nexit 0\n"
	case "timeout":
		// The command it execs ends in its place, unobserved.
	default:
		body += tailnetObserveEnd
	}
	start := strings.NewReplacer("FAKE", core.ShellQuote(fake), "TOOL", tool).Replace(tailnetObserveStart)
	return "#!/bin/sh\n" + start + body, nil
}

// tailnetObservation is an observed rig's measurement (tailnetRig.observe), labelled for the run it
// measures. Every line it logs starts "tailnet-observe", then the label and the line's kind, all
// tab-separated: format (tailnetObserveFormat, once), unobserved (a stand-in left plain), begin,
// end, row (one per row the stand-ins wrote, as written; partial-row for one still being written
// when the rows were read), rows (their count by stand-in) and logged (how long the logging after
// the run took). rows is the file the stand-ins append to, tools the stand-ins that append there,
// emitted how much of the file an earlier run of the rig logged, and began the run's start on Go's
// monotonic clock.
type tailnetObservation struct {
	label   string
	rows    string
	tools   map[string]bool
	emitted int
	began   time.Time
}

// begin logs the start of a run just before its shell starts: the time since boot, the wall clock,
// the fake clock, the limit the run stops at and how long the shell has before its deadline
// (shellCommandUntilTheTestDeadline). It marks the start after logging, so the run's real time
// holds none of it.
func (o *tailnetObservation) begin(t *testing.T, clock, limit int) {
	t.Helper()
	left := "none"
	if deadline, ok := t.Deadline(); ok {
		left = time.Until(deadline.Add(-deadlineMargin)).String()
	}
	t.Logf("tailnet-observe\t%s\tbegin\tuptime=%s\twall=%s\tclock=%d\tlimit=%d\tshell_deadline_in=%s",
		o.label, tailnetUptime(), time.Now().UTC().Format(time.RFC3339Nano), clock, limit, left)
	o.began = time.Now()
}

// end logs how a run ended, each row the stand-ins wrote during it and their count by stand-in,
// then how long that logging took. run calls it before its own check of the end, so a run killed
// at its deadline logs them too; a stand-in that runs on after the kill can add a row after they
// are read, which no line then holds.
func (o *tailnetObservation) end(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	ended := time.Now()
	how := "unavailable: the shell never started"
	if s := cmd.ProcessState; s != nil {
		how = "completed"
		if killedBySignal(cmd) {
			how = "interrupted"
		}
		how += fmt.Sprintf("\tpid=%d\tcode=%d\tstate=%s\tuser=%s\tsys=%s", s.Pid(), s.ExitCode(), s, s.UserTime(), s.SystemTime())
		if u, ok := s.SysUsage().(*syscall.Rusage); ok {
			how += fmt.Sprintf("\tnvcsw=%d\tnivcsw=%d", u.Nvcsw, u.Nivcsw)
		}
	}
	t.Logf("tailnet-observe\t%s\tend\treal=%s\tuptime=%s\twall=%s\tend=%s",
		o.label, ended.Sub(o.began), tailnetUptime(), ended.UTC().Format(time.RFC3339Nano), how)
	if b, err := os.ReadFile(o.rows); err != nil {
		t.Logf("tailnet-observe\t%s\trows\tunavailable: %v", o.label, err)
	} else {
		fresh := string(b[min(o.emitted, len(b)):])
		o.emitted = len(b)
		n, counts := 0, map[string]int{}
		for _, line := range strings.SplitAfter(fresh, "\n") {
			if line == "" {
				continue
			}
			kind := "row"
			row, whole := strings.CutSuffix(line, "\n")
			if !whole {
				kind = "partial-row"
			}
			t.Logf("tailnet-observe\t%s\t%s\t%s", o.label, kind, row)
			n++
			if f := strings.SplitN(row, "\t", 5); len(f) >= 4 {
				counts[f[2]+"_"+f[3]]++
			}
		}
		var tally strings.Builder
		for _, tool := range tailnetObservedTools {
			if !o.tools[tool] {
				fmt.Fprintf(&tally, "\t%s=unavailable", tool)
				continue
			}
			fmt.Fprintf(&tally, "\t%s_start=%d\t%s_end=%d", tool, counts[tool+"_start"], tool, counts[tool+"_end"])
		}
		t.Logf("tailnet-observe\t%s\trows\tcount=%d%s", o.label, n, tally.String())
	}
	t.Logf("tailnet-observe\t%s\tlogged\ttook=%s", o.label, time.Since(ended))
}

// tailnetUptime is the first field of /proc/uptime as the kernel wrote it, seconds since boot to
// the hundredth, the clock the stand-ins' rows count on too, or "unavailable".
func tailnetUptime() string {
	b, err := os.ReadFile("/proc/uptime")
	up, _, _ := strings.Cut(strings.TrimSpace(string(b)), " ")
	if err != nil || up == "" {
		return "unavailable"
	}
	return up
}

// tailnetIndexOf is the first event at or after from that contains substr, or -1.
func tailnetIndexOf(ev []tailnetEvent, from int, substr string) int {
	for i := max(from, 0); i < len(ev); i++ {
		if strings.Contains(ev[i].what, substr) {
			return i
		}
	}
	return -1
}

// tailnetCount is the number of events in ev[from:to] that contain substr.
func tailnetCount(ev []tailnetEvent, from, to int, substr string) int {
	n := 0
	for i := max(from, 0); i < min(to, len(ev)); i++ {
		if strings.Contains(ev[i].what, substr) {
			n++
		}
	}
	return n
}

// tailnetReadyWhile is the first sleep in ev[from:to] that saw the ready file, or -1.
func tailnetReadyWhile(ev []tailnetEvent, from, to int) int {
	for i := max(from, 0); i < min(to, len(ev)); i++ {
		if strings.HasPrefix(ev[i].what, "sleep ") && strings.HasSuffix(ev[i].what, "ready=yes") {
			return i
		}
	}
	return -1
}

func tailnetFileHolds(path, want string) bool {
	b, err := os.ReadFile(path)
	return err == nil && strings.TrimSpace(string(b)) == want
}

func tailnetExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func tailnetDump(ev []tailnetEvent) string {
	var b strings.Builder
	for _, e := range ev {
		fmt.Fprintf(&b, "%d %s\n", e.at, e.what)
	}
	return b.String()
}

const (
	tailnetAdvertiseCall = "serve advertise svc:" + tailnetRigService
	tailnetDrainCall     = "serve drain svc:" + tailnetRigService
	tailnetOrderCall     = " cert --cert-file=- --key-file=- " + tailnetRigCertificate
)

// The kubelet stops the advertiser with SIGTERM, which it must act on itself: as its container's
// PID 1 it gets no default action. It exits 0 at once, mid-wait, rather than when its sleep ends.
// The negative controls are the two ways it could fail: killed by the signal (no trap, which as PID
// 1 would ignore it until the grace period's SIGKILL), or exiting only once its sleep returns (a
// trap held behind a foreground sleep). Here the sleep lasts until the test ends it, so such an
// advertiser never exits: its shell is killed at the test binary's deadline and the wait for its
// exit fails by name. Nothing reads that sleep after the exit, since a correct trap may end and
// reap it before exiting, and a check that it still runs would then fail a right advertiser.
func TestTailnetServiceAdvertiserExitsOnSIGTERM(t *testing.T) {
	t.Parallel()
	realSleep, err := exec.LookPath("sleep")
	require.NoError(t, err, "sleep is not on PATH")
	r := newTailnetRig(t, "")
	// A sleep that waits for real until the test ends it (a day, longer than any test binary runs),
	// after logging that the advertiser is waiting. It first lets go of the advertiser's output, so
	// Wait does not wait for it once the advertiser is gone, and records its PID.
	sleep := "#!/bin/sh\nexec >/dev/null 2>&1\necho \"$(cat FAKE/clock) sleep $1\" >>FAKE/calls\necho $$ >FAKE/sleep-pid\nexec REALSLEEP 86400\n"
	sleep = strings.NewReplacer("FAKE", core.ShellQuote(r.fake), "REALSLEEP", core.ShellQuote(realSleep)).Replace(sleep)
	require.NoError(t, testexec.WriteFile(filepath.Join(filepath.Dir(r.fake), "bin", "sleep"), []byte(sleep), 0o755))
	cmd := shellCommandUntilTheTestDeadline(t, "-c", tailnetAdvertiserScript(r.host))
	cmd.Env = r.env()
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	// The advertiser leads a process group of its own, which the test's cleanup kills with every
	// process it started: its sleep outlives it, and may not have recorded its PID yet when the test
	// fails.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	// The shimmed sleep logs its line before it records its PID, so the wait is for the PID: the
	// whole line, since a read while the shim writes it can see a prefix of the number. It is the
	// advertiser's first wait, the fact the SIGTERM must land in.
	testwait.Until(t, fmt.Sprintf("the advertiser's first wait (with no logged-in node it retries every %d s)", tailnetAdvertiserPeriodSeconds), func() (string, bool) {
		recorded, err := os.ReadFile(filepath.Join(r.fake, "sleep-pid"))
		if errors.Is(err, os.ErrNotExist) {
			return "", false
		}
		require.NoError(t, err)
		_, err = strconv.Atoi(strings.TrimSpace(string(recorded)))
		return string(recorded), err == nil && strings.HasSuffix(string(recorded), "\n")
	})
	require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))
	err = cmd.Wait()
	require.NoError(t, err, "the advertiser was killed by SIGTERM rather than exiting on it:\n%s", out.String())
}

// The ready file appears only once the node's service-host capability lists the Service: every
// moment before, with the node advertised, it is absent. The capability's other Service and
// another capability naming this Service count for nothing.
func TestTailnetServiceIsReadyOnlyOnceApproved(t *testing.T) {
	t.Parallel()
	r := newTailnetRig(t, tailnetRigNode)
	r.hook(t, `if [ "$now" -ge 1100 ] && [ ! -e "$d/approved" ]; then touch "$d/approved"; echo "$now approved" >>"$d/calls"; fi`)
	ev, out := r.run(t, 200)
	approved := tailnetIndexOf(ev, 0, "approved")
	if tailnetIndexOf(ev, 0, tailnetAdvertiseCall) < 0 || approved < 0 {
		t.Fatalf("never advertised or approved:\n%s\n%s", tailnetDump(ev), out)
	}
	if i := tailnetReadyWhile(ev, 0, approved+1); i >= 0 {
		t.Errorf("ready at %d, before the approval at %d:\n%s", ev[i].at, ev[approved].at, tailnetDump(ev))
	}
	if tailnetReadyWhile(ev, approved, len(ev)) < 0 || !tailnetFileHolds(r.host.paths.ready(), tailnetRigNode) {
		t.Errorf("not ready after the approval:\n%s\n%s", tailnetDump(ev), out)
	}
	if !tailnetFileHolds(r.host.paths.nodeID(), tailnetRigNode) {
		t.Errorf("the node id file does not hold %s", tailnetRigNode)
	}
}

// While the node stays unapproved the advertiser leaves the advertisement alone up to
// tailnetAdvertiseStuckSeconds after it advertised (the negative control), then drains, pauses
// tailnetDrainPauseSeconds and advertises again, logging the attempt, and waits twice as long
// before the next. It never writes the ready file.
func TestTailnetServiceRecoversAStuckAdvertisement(t *testing.T) {
	t.Parallel()
	r := newTailnetRig(t, tailnetRigNode)
	// Both runs log what each step of the fake clock costs on this machine (tailnetRig.observe).
	r.observe(t, "run1")
	ev, out := r.run(t, tailnetAdvertiseStuckSeconds)
	if tailnetIndexOf(ev, 0, tailnetAdvertiseCall) < 0 || tailnetIndexOf(ev, 0, "serve drain") >= 0 {
		t.Errorf("within the bound: want an advertisement and no drain:\n%s\n%s", tailnetDump(ev), out)
	}

	r = newTailnetRig(t, tailnetRigNode)
	r.observe(t, "run2")
	ev, out = r.run(t, 4*tailnetAdvertiseStuckSeconds+2*tailnetDrainPauseSeconds+60)
	advertise := tailnetIndexOf(ev, 0, tailnetAdvertiseCall)
	drain := tailnetIndexOf(ev, advertise, tailnetDrainCall)
	again := tailnetIndexOf(ev, drain, tailnetAdvertiseCall)
	next := tailnetIndexOf(ev, again, tailnetDrainCall)
	switch {
	case advertise < 0 || drain < 0 || again < 0 || next < 0:
		t.Fatalf("want advertise, drain, advertise, drain: %d %d %d %d:\n%s\n%s", advertise, drain, again, next, tailnetDump(ev), out)
	case ev[drain].at-ev[advertise].at <= tailnetAdvertiseStuckSeconds:
		t.Errorf("drained %ds after advertising, want more than %d", ev[drain].at-ev[advertise].at, tailnetAdvertiseStuckSeconds)
	case ev[again].at-ev[drain].at < tailnetDrainPauseSeconds:
		t.Errorf("advertised again %ds after the drain, want at least %d", ev[again].at-ev[drain].at, tailnetDrainPauseSeconds)
	case ev[next].at-ev[again].at <= 2*tailnetAdvertiseStuckSeconds:
		t.Errorf("the second recovery came %ds after the first, want more than %d", ev[next].at-ev[again].at, 2*tailnetAdvertiseStuckSeconds)
	}
	if logged := strings.Count(out, ": drained and advertised again;"); logged != tailnetCount(ev, 0, len(ev), "serve drain") || !strings.Contains(out, "| recovery 2: not approved") {
		t.Errorf("want one log line per recovery:\n%s", out)
	}
	if tailnetExists(r.host.paths.ready()) || tailnetReadyWhile(ev, 0, len(ev)) >= 0 {
		t.Error("an unapproved host wrote the ready file")
	}
}

// While the preStop hook's draining file names the node and is younger than the grace period,
// the advertiser does nothing: no advertisement and no drain. Once the file is older, it is
// removed and the node is advertised again, with no one deleting the pod.
func TestTailnetServiceStaysQuietWhileDraining(t *testing.T) {
	t.Parallel()
	r := newTailnetRig(t, tailnetRigNode)
	r.set(t, "approved", "")
	require.NoError(t, os.WriteFile(r.host.paths.draining(), []byte(fmt.Sprintf("%s %d\n", tailnetRigNode, tailnetRigStart)), 0o644))
	ev, out := r.run(t, 2*tailnetRigGrace)
	over := tailnetRigStart + tailnetRigGrace
	for _, e := range ev {
		if e.at <= over && strings.Contains(e.what, " serve ") {
			t.Errorf("at %d, while the draining file of %d was fresh (until %d): %s", e.at, tailnetRigStart, over, e.what)
		}
	}
	if i := tailnetReadyWhile(ev, 0, len(ev)); i >= 0 && ev[i].at <= over {
		t.Errorf("ready at %d while draining", ev[i].at)
	}
	advertise := tailnetIndexOf(ev, 0, tailnetAdvertiseCall)
	if advertise < 0 || tailnetExists(r.host.paths.draining()) || !strings.Contains(out, "| rm -f "+r.host.paths.draining()+" |") {
		t.Errorf("the node was not advertised again, or the draining file stayed, once it was over:\n%s\n%s", tailnetDump(ev), out)
	}
	if !tailnetFileHolds(r.host.paths.ready(), tailnetRigNode) {
		t.Errorf("not ready once the draining file was over:\n%s\n%s", tailnetDump(ev), out)
	}
}

// A ready pod whose tailscaled came back as a new node (the preStop hook logged the old one out
// when a probe killed the container) is not left ready on a stale file: the advertiser removes
// it, writes the new id, advertises the new node and is ready as it, with no one deleting the pod.
// The negative control: an id that is not alphanumeric is never written and never advertised.
func TestTailnetServiceFollowsANewNode(t *testing.T) {
	t.Parallel()
	r := newTailnetRig(t, tailnetRigNode)
	r.set(t, "approved", "")
	r.hook(t, fmt.Sprintf(`if [ -e %s ] && [ ! -e "$d/switched" ]; then
  echo nBBBBCNTRL >"$d/self-id"; rm -f "$d/advertised"; touch "$d/switched"; echo "$now new node" >>"$d/calls"
fi`, core.ShellQuote(r.host.paths.ready())))
	ev, out := r.run(t, 120)
	switched := tailnetIndexOf(ev, 0, "new node")
	advertise := tailnetIndexOf(ev, switched, tailnetAdvertiseCall)
	if switched < 0 || advertise < 0 {
		t.Fatalf("never switched (%d) or never advertised the new node (%d):\n%s\n%s", switched, advertise, tailnetDump(ev), out)
	}
	if i := tailnetReadyWhile(ev, switched+1, advertise); i >= 0 {
		t.Errorf("still ready at %d on the old node's file:\n%s", ev[i].at, tailnetDump(ev))
	}
	if !tailnetFileHolds(r.host.paths.ready(), "nBBBBCNTRL") || !tailnetFileHolds(r.host.paths.nodeID(), "nBBBBCNTRL") {
		t.Errorf("not ready as the new node, or its id not written:\n%s\n%s", tailnetDump(ev), out)
	}

	r = newTailnetRig(t, "nA}{x")
	ev, out = r.run(t, 60)
	if tailnetExists(r.host.paths.nodeID()) || tailnetIndexOf(ev, 0, "serve advertise") >= 0 || !strings.Contains(out, "not alphanumeric") {
		t.Errorf("an id that is not alphanumeric was written or advertised:\n%s\n%s", tailnetDump(ev), out)
	}
}

// With a certificate the advertiser advertises only once the advertise flag names this pod's
// current node and no preStop hook drains it, orders a certificate only after it has advertised,
// never for any name but the Service's, and writes the ready file once tailscaled holds it. The
// three refusals are the negative controls; the drained one runs only as long as its draining file
// holds.
func TestTailnetServiceWithACertificateAdvertisesOnlyTheFlaggedNode(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ flag, draining string }{
		"no flag":                 {},
		"a flag for another node": {flag: "nOLDCNTRL"},
		"this node, drained":      {flag: tailnetRigNode, draining: fmt.Sprintf("%s %d", tailnetRigNode, tailnetRigStart)},
	} {
		r := newTailnetRig(t, tailnetRigNode, tailnetWithCertificate)
		r.set(t, "cert-mode", "ok")
		r.set(t, "approved", "")
		if c.flag != "" {
			r.flag(t, c.flag)
		}
		seconds := 120
		if c.draining != "" {
			require.NoError(t, os.WriteFile(r.host.paths.draining(), []byte(c.draining+"\n"), 0o644))
			seconds = tailnetRigGrace
		}
		ev, out := r.run(t, seconds)
		if tailnetIndexOf(ev, 0, "serve ") >= 0 || tailnetIndexOf(ev, 0, " cert ") >= 0 || tailnetExists(r.host.paths.ready()) {
			t.Errorf("%s: the advertiser advertised, ordered or became ready:\n%s\n%s", name, tailnetDump(ev), out)
		}
		if !tailnetFileHolds(r.host.paths.nodeID(), tailnetRigNode) {
			t.Errorf("%s: the node id file does not hold %s, which the gate needs to record the node", name, tailnetRigNode)
		}
	}

	r := newTailnetRig(t, tailnetRigNode, tailnetWithCertificate)
	r.set(t, "cert-mode", "ok")
	r.set(t, "approved", "")
	r.flag(t, tailnetRigNode)
	ev, out := r.run(t, 60)
	advertise := tailnetIndexOf(ev, 0, tailnetAdvertiseCall)
	order := tailnetIndexOf(ev, 0, tailnetOrderCall)
	if advertise < 0 || order < advertise {
		t.Errorf("advertise at %d, the order at %d, want the advertisement first:\n%s", advertise, order, tailnetDump(ev))
	}
	for _, e := range ev {
		if what := strings.TrimSuffix(e.what, " [ready]"); strings.Contains(what, " cert ") && !strings.HasSuffix(what, tailnetOrderCall) {
			t.Errorf("the advertiser asked for a certificate other than the Service's: %s", e.what)
		}
	}
	if !tailnetFileHolds(r.host.paths.ready(), tailnetRigNode) {
		t.Errorf("no ready file naming %s after the certificate:\n%s\n%s", tailnetRigNode, tailnetDump(ev), out)
	}
}

// With a certificate the ready file appears only once the node is approved and tailscaled holds
// the certificate: no order is made before the approval, and no ready file before the order
// succeeds. An approved node whose name tailscaled still refuses (`invalid domain`) orders again
// without counting the refusals, and is never ready.
func TestTailnetServiceWithACertificateIsReadyOnlyApprovedAndHoldingIt(t *testing.T) {
	t.Parallel()
	r := newTailnetRig(t, tailnetRigNode, tailnetWithCertificate)
	r.set(t, "cert-mode", "ok")
	r.flag(t, tailnetRigNode)
	r.hook(t, `if [ "$now" -ge 1090 ] && [ ! -e "$d/approved" ]; then touch "$d/approved"; echo "$now approved" >>"$d/calls"; fi`)
	ev, out := r.run(t, 200)
	approved := tailnetIndexOf(ev, 0, "approved")
	order := tailnetIndexOf(ev, 0, tailnetOrderCall)
	switch {
	case approved < 0 || order < 0:
		t.Fatalf("approved at %d, ordered at %d:\n%s\n%s", approved, order, tailnetDump(ev), out)
	case order < approved:
		t.Errorf("ordered at %d, before the approval at %d:\n%s", ev[order].at, ev[approved].at, tailnetDump(ev))
	}
	if i := tailnetReadyWhile(ev, 0, order); i >= 0 {
		t.Errorf("ready at %d, before the certificate at %d:\n%s", ev[i].at, ev[order].at, tailnetDump(ev))
	}
	if tailnetReadyWhile(ev, order, len(ev)) < 0 || !tailnetFileHolds(r.host.paths.ready(), tailnetRigNode) {
		t.Errorf("not ready after the certificate:\n%s\n%s", tailnetDump(ev), out)
	}

	r = newTailnetRig(t, tailnetRigNode, tailnetWithCertificate)
	r.set(t, "approved", "")
	r.flag(t, tailnetRigNode)
	ev, out = r.run(t, 600)
	if n := tailnetCount(ev, 0, len(ev), tailnetOrderCall); n <= tailnetCertOrderAttempts {
		t.Errorf("%d refused orders, want them retried past %d, uncounted:\n%s", n, tailnetCertOrderAttempts, tailnetDump(ev))
	}
	if tailnetExists(r.host.paths.ready()) || tailnetReadyWhile(ev, 0, len(ev)) >= 0 || tailnetIndexOf(ev, 0, "serve drain") >= 0 || strings.Contains(out, "no more from this pod") {
		t.Errorf("a refused name made the pod ready, or spent its orders:\n%s\n%s", tailnetDump(ev), out)
	}
}

// Orders that fail for a reason other than `invalid domain` are bounded: tailnetCertOrderAttempts
// of them, then the pod drains the Service, orders no more and never becomes ready.
func TestTailnetServiceWithACertificateBoundsItsOrders(t *testing.T) {
	t.Parallel()
	r := newTailnetRig(t, tailnetRigNode, tailnetWithCertificate)
	r.set(t, "cert-mode", "fail")
	r.set(t, "approved", "")
	r.flag(t, tailnetRigNode)
	ev, out := r.run(t, 4000)
	orders, last := 0, -1
	for i, e := range ev {
		if strings.Contains(e.what, tailnetOrderCall) {
			orders, last = orders+1, i
		}
	}
	if orders != tailnetCertOrderAttempts || tailnetIndexOf(ev, last, tailnetDrainCall) < 0 || tailnetExists(r.host.paths.ready()) ||
		!strings.Contains(out, "no more from this pod") {
		t.Errorf("%d orders (want %d), then a drain at %d:\n%s\n%s", orders, tailnetCertOrderAttempts, tailnetIndexOf(ev, last, tailnetDrainCall), tailnetDump(ev), out)
	}
}

// The preStop hook marks the node as draining and takes the ready file away first, then drains
// the Service, waits tailnetPreStopWaitSeconds and logs the node out, each bounded and each
// through the pod's own socket.
func TestTailnetServicePreStopDrainsThenLogsOut(t *testing.T) {
	t.Parallel()
	r := newTailnetRig(t, tailnetRigNode)
	r.set(t, "advertised", "")
	for _, f := range []string{r.host.paths.nodeID(), r.host.paths.ready()} {
		require.NoError(t, os.WriteFile(f, []byte(tailnetRigNode+"\n"), 0o644))
	}
	cmd := shellCommand(t, "-c", tailnetPreStopScript(r.host))
	cmd.Env = r.env()
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	ev := r.events(t)
	socket := "tailscale --socket=" + r.host.paths.socket() + " "
	at := 0
	for _, want := range []string{
		fmt.Sprintf("timeout %d", tailnetPreStopDrainSeconds), socket + tailnetDrainCall,
		fmt.Sprintf("sleep %d ", tailnetPreStopWaitSeconds),
		fmt.Sprintf("timeout %d", tailnetPreStopLogoutSeconds), socket + "logout",
	} {
		i := tailnetIndexOf(ev, at, want)
		require.GreaterOrEqual(t, i, 0, "no %q after event %d:\n%s", want, at, tailnetDump(ev))
		at = i + 1
	}
	require.False(t, tailnetExists(r.host.paths.ready()), "the ready file stayed")
	require.True(t, tailnetFileHolds(r.host.paths.draining(), fmt.Sprintf("%s %d", tailnetRigNode, tailnetRigStart)),
		"the draining file does not name the node and the time it began")

	// With no node id (tailscaled never ran as a node) there is nothing to keep from being
	// advertised: no draining file, and the drain and logout still run.
	r = newTailnetRig(t, "")
	cmd = shellCommand(t, "-c", tailnetPreStopScript(r.host))
	cmd.Env = r.env()
	out, err = cmd.CombinedOutput()
	require.NoError(t, err, string(out))
	require.False(t, tailnetExists(r.host.paths.draining()))
	require.GreaterOrEqual(t, tailnetIndexOf(r.events(t), 0, "logout"), 0)
}

// The hook and containerboot's own shutdown fit a 60 s grace period, with time left for
// tailscaled to exit on its SIGTERM.
func TestTailnetServiceShutdownFitsTheGracePeriod(t *testing.T) {
	t.Parallel()
	require.Equal(t, tailnetPreStopDrainSeconds+tailnetPreStopWaitSeconds+tailnetPreStopLogoutSeconds, tailnetPreStopSeconds)
	require.Equal(t, tailnetPreStopSeconds+tailnetContainerbootShutdownSeconds, tailnetShutdownSeconds)
	require.LessOrEqual(t, tailnetShutdownSeconds, 60)
	require.Equal(t, 25, tailnetContainerbootShutdownSeconds, "containerboot's bound at cmd/containerboot/main.go:488")
}

func tailnetEnvValue(t *testing.T, env map[string]corev1.EnvVarArgs, name string) string {
	t.Helper()
	e, ok := env[name]
	require.True(t, ok, "no %s", name)
	v, ok := e.Value.(pulumi.String)
	require.True(t, ok, "%s has no plain value", name)
	return string(v)
}

func tailnetEnvOf(t *testing.T, h tailnetServiceHost) map[string]corev1.EnvVarArgs {
	t.Helper()
	env := map[string]corev1.EnvVarArgs{}
	for _, in := range tailnetServiceEnv(h) {
		e, ok := in.(corev1.EnvVarArgs)
		require.True(t, ok)
		name := string(e.Name.(pulumi.String))
		_, dup := env[name]
		require.False(t, dup, "%s twice", name)
		env[name] = e
	}
	return env
}

// The tailscale container's environment: state on a subdirectory of the state volume, never its
// mount point (tailnetServicePaths.stateDir says why), no Kubernetes Secret for state, no
// automatic advertisement, a pod-named node, the socket on the state volume, and a SOCKS5 server
// only when one is asked for.
func TestTailnetServiceEnv(t *testing.T) {
	t.Parallel()
	h := tailnetServiceHost{
		paths: tailnetServicePaths{mount: "/var/lib/example"}, name: tailnetRigService,
		authKeySecret: "example-auth-key", authKeyKey: "TS_AUTHKEY", tags: []string{"tag:example", "tag:example-two"},
		serveConfig: "/etc/tailscale/serve.json", graceSeconds: tailnetRigGrace,
	}
	env := tailnetEnvOf(t, h)
	state := tailnetEnvValue(t, env, "TS_STATE_DIR")
	require.NotEqual(t, filepath.Clean(h.paths.mount), filepath.Clean(state), "TS_STATE_DIR is the mount point")
	require.Equal(t, h.paths.mount, filepath.Dir(state), "TS_STATE_DIR is not a directory of the state volume")
	require.Equal(t, state, tailnetEnvValue(t, env, "TS_LOGS_DIR"))
	require.Equal(t, "", tailnetEnvValue(t, env, "TS_KUBE_SECRET"))
	require.Equal(t, "false", tailnetEnvValue(t, env, "TS_EXPERIMENTAL_SERVICE_AUTO_ADVERTISEMENT"))
	for name, want := range map[string]string{
		"TS_AUTH_ONCE": "true", "TS_USERSPACE": "true", "TS_ACCEPT_DNS": "false", "TS_ENABLE_HEALTH_CHECK": "true",
		"TS_EXTRA_ARGS": "--advertise-tags=tag:example,tag:example-two", "TS_SERVE_CONFIG": "/etc/tailscale/serve.json",
		"TS_LOCAL_ADDR_PORT": "127.0.0.1:9002", "TS_SOCKET": "/var/lib/example/tailscaled.sock",
	} {
		require.Equal(t, want, tailnetEnvValue(t, env, name), name)
	}
	host := env["TS_HOSTNAME"].ValueFrom.(*corev1.EnvVarSourceArgs).FieldRef.(*corev1.ObjectFieldSelectorArgs)
	require.Equal(t, pulumi.String("metadata.name"), host.FieldPath)
	key := env["TS_AUTHKEY"].ValueFrom.(*corev1.EnvVarSourceArgs).SecretKeyRef.(*corev1.SecretKeySelectorArgs)
	require.Equal(t, pulumi.String("example-auth-key"), key.Name)
	require.Equal(t, pulumi.String("TS_AUTHKEY"), key.Key)
	require.NotContains(t, env, "TS_CLIENT_ID")
	require.NotContains(t, env, "TS_AUDIENCE")
	_, socks := env["TS_SOCKS5_SERVER"]
	require.False(t, socks, "a SOCKS5 server nobody asked for")

	h.socks5Server, h.localAddrPort = "0.0.0.0:1055", "127.0.0.1:9012"
	env = tailnetEnvOf(t, h)
	require.Equal(t, "0.0.0.0:1055", tailnetEnvValue(t, env, "TS_SOCKS5_SERVER"))
	require.Equal(t, "127.0.0.1:9012", tailnetEnvValue(t, env, "TS_LOCAL_ADDR_PORT"))

	t.Run("identity", func(t *testing.T) {
		keyEnv := tailnetServiceEnv(h)
		h.authKeySecret, h.authKeyKey = "", ""
		h.identity = &TailnetIdentityArgs{ClientID: "example-client", Audience: "example-audience"}
		env := tailnetEnvOf(t, h)
		require.NotContains(t, env, "TS_AUTHKEY")
		require.Equal(t, "example-client?ephemeral=true&preauthorized=true", tailnetEnvValue(t, env, "TS_CLIENT_ID"), "TS_CLIENT_ID")
		require.Equal(t, "example-audience", tailnetEnvValue(t, env, "TS_AUDIENCE"), "TS_AUDIENCE")
		identityEnv := tailnetServiceEnv(h)
		require.Len(t, identityEnv, len(keyEnv)+1)
		require.Equal(t, pulumi.String("TS_CLIENT_ID"), identityEnv[0].(corev1.EnvVarArgs).Name)
		require.Equal(t, pulumi.String("TS_AUDIENCE"), identityEnv[1].(corev1.EnvVarArgs).Name)
		require.Equal(t, keyEnv[1:], identityEnv[2:], "all variables after the credential are unchanged")
	})
}

// The serve configs, byte for byte: an HTTPS Service terminating TLS on 443 and proxying to an
// in-cluster URL, and a TCP Service forwarding two ports.
func TestTailnetServeConfigs(t *testing.T) {
	t.Parallel()
	require.Equal(t,
		`{"Services":{"svc:example-web":{"TCP":{"443":{"HTTPS":true}},"Web":{"example-web.example-tailnet.ts.net:443":{"Handlers":{"/":{"Proxy":"http://example-web.example.svc.cluster.local:8080"}}}}}}}`,
		tailnetServeHTTPS("example-web", "example-tailnet.ts.net", "http://example-web.example.svc.cluster.local:8080"))
	require.Equal(t,
		`{"Services":{"svc:example-tcp":{"TCP":{"4222":{"TCPForward":"example-backend.example.svc.cluster.local:4222"},"9020":{"TCPForward":"127.0.0.1:9020"}}}}}`,
		tailnetServeTCP("example-tcp", []tailnetTCPForward{
			{port: 9020, target: "127.0.0.1:9020"},
			{port: 4222, target: "example-backend.example.svc.cluster.local:4222"},
		}))
	require.Contains(t, tailnetServeHTTPS("a", "example-tailnet.ts.net", "http://b/?x=1&y=2"), `"Proxy":"http://b/?x=1&y=2"`)
}

func tailnetProbeCommand(t *testing.T, p *corev1.ProbeArgs) []string {
	t.Helper()
	var out []string
	for _, w := range p.Exec.(*corev1.ExecActionArgs).Command.(pulumi.StringArray) {
		out = append(out, string(w.(pulumi.String)))
	}
	return out
}

// The tailscale container's probes: liveness asks tailscaled's LocalAPI through the pod's socket
// and nothing more; readiness passes only with the ready file, run here under the shell; startup
// reads containerboot's /healthz.
func TestTailnetServiceProbes(t *testing.T) {
	t.Parallel()
	h := tailnetServiceHost{paths: tailnetServicePaths{mount: t.TempDir()}, name: tailnetRigService}

	live := tailnetServiceLiveness(h)
	require.Equal(t, []string{"tailscale", "--socket=" + h.paths.socket(), "version", "--daemon"}, tailnetProbeCommand(t, live))
	require.Equal(t, pulumi.Int(10), live.PeriodSeconds)
	require.Equal(t, pulumi.Int(5), live.TimeoutSeconds)
	require.Equal(t, pulumi.Int(6), live.FailureThreshold)

	ready := tailnetServiceReadiness(h)
	require.Equal(t, pulumi.Int(5), ready.PeriodSeconds)
	require.Equal(t, pulumi.Int(1), ready.FailureThreshold)
	command := tailnetProbeCommand(t, ready)
	require.Equal(t, []string{"/bin/sh", "-c"}, command[:2])
	require.Error(t, shellCommand(t, "-c", command[2]).Run(), "ready with no ready file")
	require.NoError(t, os.WriteFile(h.paths.ready(), []byte(tailnetRigNode+"\n"), 0o644))
	require.NoError(t, shellCommand(t, "-c", command[2]).Run(), "not ready with the ready file")

	require.Equal(t, []string{"wget", "-qO-", "http://127.0.0.1:9002/healthz"}, tailnetProbeCommand(t, tailnetServiceStartup(h)))

	stop := tailnetPreStop(h).PreStop.(*corev1.LifecycleHandlerArgs).Exec.(*corev1.ExecActionArgs).Command.(pulumi.StringArray)
	require.Equal(t, pulumi.StringArray{pulumi.String("/bin/sh"), pulumi.String("-c"), pulumi.String(tailnetPreStopScript(h))}, stop)
}

// A restricted pod runs every container unprivileged as its one uid.
func TestRestrictedSecurityContexts(t *testing.T) {
	t.Parallel()
	pod := restrictedPodSecurity(999)
	require.Equal(t, pulumi.Int(999), pod.RunAsUser)
	require.Equal(t, pulumi.Int(999), pod.RunAsGroup)
	require.Equal(t, pulumi.Bool(true), pod.RunAsNonRoot)
	require.Equal(t, pulumi.String("RuntimeDefault"), pod.SeccompProfile.(*corev1.SeccompProfileArgs).Type)
	c := restrictedContainerSecurity()
	require.Equal(t, pulumi.Bool(false), c.AllowPrivilegeEscalation)
	require.Equal(t, pulumi.StringArray{pulumi.String("ALL")}, c.Capabilities.(*corev1.CapabilitiesArgs).Drop)
}
