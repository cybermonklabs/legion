package hook

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agenthost/dispatchhttp"
	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const answersTestSession = "11111111-2222-4333-8444-555555555555"

func answersTestRun(t *testing.T, env map[string]string) *Run {
	t.Helper()
	process := &Process{
		Lookup: func(key string) (string, bool) {
			value, ok := env[key]
			return value, ok
		},
		Environ: func() []string {
			out := make([]string, 0, len(env))
			for key, value := range env {
				out = append(out, key+"="+value)
			}
			return out
		},
		Stdin:  strings.NewReader(""),
		Stdout: &strings.Builder{},
		Stderr: &strings.Builder{},
	}
	process.fill()
	return &Run{Process: process, Host: Claude}
}

func TestAnswersDateParseMatchesBun(t *testing.T) {
	saved := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = saved })
	cases := []struct {
		text string
		ms   float64
	}{
		{"2026-12-31T12:00:00.000000Z", 1798718400000},
		{"2026-12-31T12:00:00Z", 1798718400000},
		{"2026-12-31T12:00:00.5Z", 1798718400500},
		{"2026-12-31T12:00:00.123456789Z", 1798718400123},
		{"2026-12-31", 1798675200000},
		{"2026-12", 1796083200000},
		{"2026", 1767225600000},
		{"2026-02-31", 1772496000000},
		{"2024-02-29", 1709164800000},
		{"2026-04-31", 1777593600000},
		{"2026-12-31T24:00:00Z", 1798761600000},
		{"2026-12-31T24:00:01Z", math.NaN()},
		{"2026-12-31T12:60:00Z", math.NaN()},
		{"2026-12-31T12:00:60Z", math.NaN()},
		{"2026-12-31T12:00Z", 1798718400000},
		{"2026-12-31T12:00:00+05:30", 1798698600000},
		{"2026-12-31T12:00:00+0530", 1798698600000},
		{"2026-12-31T12:00:00-00:00", 1798718400000},
		{"2026-12-31t12:00:00z", 1798718400000},
		{"2026-12-31 12:00:00Z", 1798718400000},
		{"+002026-12-31T12:00:00Z", 1798718400000},
		{"-000001-01-01T00:00:00Z", -62198755200000},
		{"-000000-01-01T00:00:00Z", math.NaN()},
		{"2026-13-01", math.NaN()},
		{"2026-00-01", math.NaN()},
		{"Thu, 31 Dec 2026 12:00:00 GMT", 1798718400000},
		{"nonsense", math.NaN()},
		{"", math.NaN()},
		{"2026-12-31T12:00:00.Z", math.NaN()},
		{"2026-12-31T12Z", math.NaN()},
		{"2026-12-31T12:00:00.000+24:00", math.NaN()},
		{"2026-12-31T12:00:00+23:59", 1798632060000},
		{"2026-12-31T12:00:00+05", math.NaN()},
		{"2026-12-31T12:00:00", 1798718400000},
		{"2026-12-31T12:00", 1798718400000},
		{" 2026-12-31T12:00:00Z", math.NaN()},
		{"2026-12-31T12:00:00Z ", math.NaN()},
		{"2026-12-31T1:00:00Z", math.NaN()},
		{"2026-12-31T12:00:00,5Z", math.NaN()},
	}
	for _, c := range cases {
		got, _ := answersDateParse(c.text)
		if got != c.ms && !(math.IsNaN(got) && math.IsNaN(c.ms)) {
			t.Errorf("Date.parse(%q) = %v, Bun gives %v", c.text, got, c.ms)
		}
	}
}

func TestReaderNumberMatchesJSNumber(t *testing.T) {
	cases := map[string]string{
		"":                       "0",
		"  ":                     "0",
		"12":                     "12",
		" 12\n":                  "12",
		"0x1F":                   "31",
		"0X1f":                   "31",
		"0x":                     "NaN",
		"0o17":                   "15",
		"0b101":                  "5",
		"1e3":                    "1000",
		"1e1000":                 "Infinity",
		"-1e1000":                "-Infinity",
		"Infinity":               "Infinity",
		"-Infinity":              "-Infinity",
		"+Infinity":              "Infinity",
		"12abc":                  "NaN",
		"1_000":                  "NaN",
		"+5":                     "5",
		"-0x5":                   "NaN",
		".5":                     "0.5",
		"5.":                     "5",
		"0xFFFFFFFFFFFFFFFFFFFF": "1.2089258196146292e+24",
		"1e-400":                 "0",
		"\u00a012\u2028":         "12",
		"0x1_0":                  "NaN",
		"00012":                  "12",
		"1.5e+2":                 "150",
		"inf":                    "NaN",
		"NaN":                    "NaN",
	}
	for text, want := range cases {
		if got := hookkit.FormatJSNumber(readerNumber(text)); got != want {
			t.Errorf("Number(%q) = %s, Bun gives %s", text, got, want)
		}
	}
}

func TestAnswersCleanURLMatchesIsCleanURL(t *testing.T) {
	cases := map[string]bool{
		"http://127.0.0.1:8080":              true,
		"https://dispatch.example.com/base/": true,
		"HTTP://A.B":                         true,
		"http://a:65535":                     true,
		"http://a:65536":                     false,
		"http://a:99999":                     false,
		"http://a.1":                         false,
		"http://1.2.3.4":                     true,
		"http://1.2.3.256":                   false,
		"http://0x7f.1":                      true,
		"http://09":                          false,
		"http://a.09":                        false,
		"http://1.2.3.4.5":                   false,
		"http://4294967295":                  true,
		"http://4294967296":                  false,
		"http://[::1]:8080":                  true,
		"http://[::g]":                       false,
		"http://[1:2:3:4:5:6:7:8:9]":         false,
		"http://user:pw@a.b":                 false,
		"http://a.b?x":                       false,
		"http://a.b/p%20":                    false,
		"http://a-.b":                        false,
		"http://-a.b":                        false,
		"http://a_b.c":                       false,
		"ftp://a.b":                          false,
		"http://":                            false,
		"http://a:":                          false,
		"http://a.b:80/x y":                  false,
		"http://xn--abc.com":                 false,
		"http://a..b":                        false,
		"http://[::ffff:1.2.3.4]":            true,
	}
	for url, want := range cases {
		if got := hookkit.IsCleanURL(url); got != want {
			t.Errorf("isCleanUrl(%q) = %v, Bun gives %v", url, got, want)
		}
	}
	if got := hookkit.URLForText("http://user:pw@a.b", "another Dispatch URL"); got != "another Dispatch URL (not printed: it carries a credential or is not a plain http(s) URL)" {
		t.Errorf("urlForText gave %q", got)
	}
}

func answersTestDirectory(t *testing.T) (*Run, string) {
	t.Helper()
	root := t.TempDir()
	run := answersTestRun(t, map[string]string{"HOME": root, "DISPATCH_STATE_DIR": filepath.Join(root, "state")})
	directory := filepath.Join(root, "state", "sessions", answersTestSession)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	return run, directory
}

func answersTestOutcome(t *testing.T, directory string, dispatchURL any, text string) {
	t.Helper()
	outcome := hookkit.Object{
		{Key: "finished_at", Value: float64(time.Now().Add(time.Minute).UnixMilli())},
		{Key: "dispatch_url", Value: dispatchURL},
		{Key: "text", Value: text},
		{Key: "snapshot", Value: nil},
		{Key: "reason", Value: nil},
	}
	if err := os.WriteFile(filepath.Join(directory, readerOutcomeFile), []byte(hookkit.StringifyValue(outcome)), 0o600); err != nil {
		t.Fatal(err)
	}
}

func answersTestHeldLock(t *testing.T, directory string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(directory, readerLockFile), []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAwaitReaderRefusesAnOutcomeForAnotherDispatch(t *testing.T) {
	const now = "http://127.0.0.1:7141"
	cases := []struct {
		name        string
		dispatchURL any
		reason      string
	}{
		{"another-url-with-userinfo", "http://user-7f2a:pw-4c7e19@127.0.0.1:7000", "the refresher read another Dispatch URL (not printed: it carries a credential or is not a plain http(s) URL), not the Dispatch envoy.json names now"},
		{"another-clean-url", "http://127.0.0.1:7000", "the refresher read http://127.0.0.1:7000, not the Dispatch envoy.json names now"},
		{"no-dispatch", nil, "the refresher read no Dispatch, not the Dispatch envoy.json names now"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			run, directory := answersTestDirectory(t)
			answersTestHeldLock(t, directory)
			answersTestOutcome(t, directory, c.dispatchURL, "Read from the Dispatch before.")
			outcome, reason := AwaitReader(context.Background(), run, ReaderRequest{
				Session:     answersTestSession,
				DispatchURL: now,
				What:        answersBangWhat,
				By:          run.SinceStart() + time.Second,
				Since:       time.Now(),
			})
			if outcome != nil || reason != c.reason {
				t.Fatalf("AwaitReader gave %v, %q; want the reason %q", outcome, reason, c.reason)
			}
		})
	}
}

func TestAwaitReaderTakesAnOutcomeForThisDispatch(t *testing.T) {
	const now = "http://127.0.0.1:7141"
	run, directory := answersTestDirectory(t)
	answersTestHeldLock(t, directory)
	answersTestOutcome(t, directory, now, "the list")
	outcome, reason := AwaitReader(context.Background(), run, ReaderRequest{
		Session:     answersTestSession,
		DispatchURL: now,
		What:        answersBangWhat,
		By:          run.SinceStart() + time.Second,
		Since:       time.Now(),
	})
	if reason != "" || outcome == nil || outcome.Text == nil || *outcome.Text != "the list" || outcome.Snapshot != nil {
		t.Fatalf("AwaitReader gave %+v, %q", outcome, reason)
	}
}

func TestAwaitReaderGivesUpAtBy(t *testing.T) {
	run, directory := answersTestDirectory(t)
	answersTestHeldLock(t, directory)
	by := run.SinceStart() + 60*time.Millisecond
	outcome, reason := AwaitReader(context.Background(), run, ReaderRequest{
		Session:     answersTestSession,
		DispatchURL: "http://127.0.0.1:7141",
		What:        answersBangWhat,
		By:          by,
		Since:       time.Now(),
	})
	want := answersBangWhat + " had not finished " + hookkit.FormatJSNumber(answersRound(answersMs(by))) + " ms after the hook started"
	if outcome != nil || reason != want {
		t.Fatalf("AwaitReader gave %v, %q; want %q", outcome, reason, want)
	}
}

func TestAwaitReaderIgnoresAnOutcomeFromBeforeSince(t *testing.T) {
	run, directory := answersTestDirectory(t)
	answersTestHeldLock(t, directory)
	answersTestOutcome(t, directory, "http://127.0.0.1:7141", "old")
	outcome, reason := AwaitReader(context.Background(), run, ReaderRequest{
		Session:     answersTestSession,
		DispatchURL: "http://127.0.0.1:7141",
		What:        answersBangWhat,
		By:          run.SinceStart() + 50*time.Millisecond,
		Since:       time.Now().Add(time.Hour),
	})
	if outcome != nil || !strings.Contains(reason, "had not finished") {
		t.Fatalf("AwaitReader gave %v, %q", outcome, reason)
	}
}

func TestReaderTakeLock(t *testing.T) {
	run, directory := answersTestDirectory(t)
	lock := filepath.Join(directory, readerLockFile)
	taken, err := readerTakeLock(run, lock)
	if err != nil || !taken {
		t.Fatalf("a free lock: %v, %v", taken, err)
	}
	raw, _ := os.ReadFile(lock)
	if string(raw) != strconv.Itoa(os.Getpid()) {
		t.Fatalf("the lock holds %q", raw)
	}
	if info, _ := os.Stat(lock); info.Mode().Perm() != 0o600 {
		t.Fatalf("the lock's mode is %v", info.Mode().Perm())
	}
	if taken, err := readerTakeLock(run, lock); err != nil || taken {
		t.Fatalf("a lock this live process holds: %v, %v", taken, err)
	}
	for name, text := range map[string]string{"junk": "x", "pid-1": "1", "zero": "0"} {
		if err := os.WriteFile(lock, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if taken, err := readerTakeLock(run, lock); err != nil || taken {
			t.Fatalf("%s: a fresh lock counts as held: %v, %v", name, taken, err)
		}
	}
	if err := os.WriteFile(lock, []byte("2147483646"), 0o600); err != nil {
		t.Fatal(err)
	}
	if taken, err := readerTakeLock(run, lock); err != nil || !taken {
		t.Fatalf("a lock whose process is gone: %v, %v", taken, err)
	}
	if err := os.WriteFile(lock, []byte("1"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-31 * time.Second)
	if err := os.Chtimes(lock, old, old); err != nil {
		t.Fatal(err)
	}
	if taken, err := readerTakeLock(run, lock); err != nil || !taken {
		t.Fatalf("a stale lock: %v, %v", taken, err)
	}
}

func TestReaderOutcomeSchema(t *testing.T) {
	cases := map[string]bool{
		`{"finished_at":1,"dispatch_url":null,"text":null}`:                                                                  true,
		`{"finished_at":1,"dispatch_url":"u","text":"t","notice":null,"reason":"r","snapshot":null}`:                         true,
		`{"finished_at":1,"dispatch_url":"u"}`:                                                                               false,
		`{"finished_at":"1","dispatch_url":null,"text":null}`:                                                                false,
		`{"finished_at":1,"dispatch_url":null,"text":null,"reason":1}`:                                                       false,
		`{"finished_at":1,"dispatch_url":null,"text":null,"open_asks":{"failure":"f","started_at":2}}`:                       true,
		`{"finished_at":1,"dispatch_url":null,"text":null,"open_asks":{"failure":"f"}}`:                                      false,
		`{"finished_at":1,"dispatch_url":null,"text":null,"open_asks":{"snapshot":{"asks":[]},"as_of":null,"started_at":2}}`: true,
		`{"finished_at":1,"dispatch_url":null,"text":null,"open_asks":{"snapshot":{},"as_of":null,"started_at":2}}`:          false,
		`[]`: false,
	}
	for raw, want := range cases {
		value, err := hookkit.DecodeJS([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := readerOutcomeOfValue(value); ok != want {
			t.Errorf("ReaderOutcome.safeParse(%s).success = %v, want %v", raw, ok, want)
		}
	}
}

func TestAnswersWereLeftOut(t *testing.T) {
	body := func(raw string) any {
		value, err := hookkit.DecodeJS([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	cut := "2026-12-31T12:05:00.000000Z"
	plain := `{"session_id":"s","since":"2026-12-28T12:05:00.000Z"}`
	cases := []struct {
		name   string
		answer dispatchhttp.Answer
		want   bool
	}{
		{"items-and-total-absent", dispatchhttp.Answer{Value: body(plain), AsOf: &cut, Absent: []string{"/items", "/total"}}, true},
		{"only-question-absent", dispatchhttp.Answer{Value: body(plain), AsOf: &cut, Absent: []string{"/items/*/ask/question"}}, false},
		{"only-items-absent", dispatchhttp.Answer{Value: body(plain), AsOf: &cut, Absent: []string{"/items"}}, false},
		{"body-keeps-items", dispatchhttp.Answer{Value: body(`{"session_id":"s","since":"x","items":[]}`), AsOf: &cut, Absent: []string{"/items", "/total"}}, false},
		{"body-keeps-total", dispatchhttp.Answer{Value: body(`{"session_id":"s","since":"x","total":0}`), AsOf: &cut, Absent: []string{"/items", "/total"}}, false},
		{"no-session-id", dispatchhttp.Answer{Value: body(`{"since":"x"}`), AsOf: &cut, Absent: []string{"/items", "/total"}}, false},
	}
	for _, c := range cases {
		if got := answersWereLeftOut(c.answer); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestRefreshHoldsLoginLock(t *testing.T) {
	root := t.TempDir()
	login := filepath.Join(root, "device-login.json")
	run := answersTestRun(t, map[string]string{"HOME": root, refreshDeviceLoginFile: " " + login + " "})
	if refreshHoldsLoginLock(run) {
		t.Fatal("no lock file counts as held")
	}
	write := func(text string) {
		_ = os.Remove(login + ".lock")
		if err := os.WriteFile(login+".lock", []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(strconv.Itoa(os.Getpid()) + " 2027-01-02T00:00:00.000Z")
	if !refreshHoldsLoginLock(run) {
		t.Fatal("this process's lock does not count as held")
	}
	write(strconv.Itoa(os.Getpid()))
	if refreshHoldsLoginLock(run) {
		t.Fatal("a pid with no space after it counts as held")
	}
	write(strconv.Itoa(os.Getpid()+1) + " x")
	if refreshHoldsLoginLock(run) {
		t.Fatal("another process's lock counts as held")
	}
	_ = os.Remove(login + ".lock")
	target := filepath.Join(root, "target")
	if err := os.WriteFile(target, []byte(strconv.Itoa(os.Getpid())+" x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, login+".lock"); err != nil {
		t.Fatal(err)
	}
	if refreshHoldsLoginLock(run) {
		t.Fatal("a lock reached through a symbolic link counts as held")
	}
	homeRun := answersTestRun(t, map[string]string{"HOME": root})
	if err := os.MkdirAll(filepath.Join(root, ".config", "legion"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".config", "legion", "device-login.json.lock"), []byte(strconv.Itoa(os.Getpid())+" x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !refreshHoldsLoginLock(homeRun) {
		t.Fatal("the lock under HOME does not count as held")
	}
}

func TestReaderArgsKeepASessionThatLooksLikeAFlag(t *testing.T) {
	got := readerArgs("answers-refresh", "-s", "/w", Codex)
	want := []string{"hook", "answers-refresh", "--host", "codex", "--", "-s", "/w"}
	if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("readerArgs gave %q", got)
	}
}

func TestAwaitReaderStartsADetachedReader(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, deviceLogin := range []bool{false, true} {
		t.Run("device-login-"+strconv.FormatBool(deviceLogin), func(t *testing.T) {
			root := t.TempDir()
			run := answersTestRun(t, map[string]string{"HOME": root, "DISPATCH_STATE_DIR": filepath.Join(root, "state"), "PATH": os.Getenv("PATH")})
			run.Self = []string{self, childMarker}
			var started int
			outcome, reason := AwaitReader(context.Background(), run, ReaderRequest{
				Session:     answersTestSession,
				Cwd:         root,
				DispatchURL: "http://127.0.0.1:7141",
				What:        DeviceLoginRead,
				DeviceLogin: deviceLogin,
				By:          run.SinceStart() + 10*time.Second,
				Since:       time.Now(),
				Started:     func(pid int) { started = pid },
			})
			if outcome != nil || reason != "the refresher read no Dispatch, not the Dispatch envoy.json names now" {
				t.Fatalf("AwaitReader gave %v, %q", outcome, reason)
			}
			if started <= 0 || started == os.Getpid() {
				t.Fatalf("the reader's pid is %d", started)
			}
			lock := filepath.Join(root, "state", "sessions", answersTestSession, readerLockFile)
			deadline := time.Now().Add(10 * time.Second)
			for {
				if _, err := os.Stat(lock); os.IsNotExist(err) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the reader left its lock")
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
}

func TestAnswersDeadlines(t *testing.T) {
	cases := []struct {
		began, by, stop, save float64
	}{
		{0, 800, 670, 720},
		{230, 800, 670, 720},
		{590, 800, 670, 720},
		{620, 800, 700, 720},
		{650, 800, 730, 730},
		{651, 801, 731, 731},
		{700, 850, 780, 780},
		{2000, 2150, 2080, 2080},
	}
	for _, c := range cases {
		got := answersDeadlinesFor(c.began)
		if got.by != c.by || got.stop != c.stop || got.save != c.save {
			t.Errorf("began %v: %+v, want by %v stop %v save %v", c.began, got, c.by, c.stop, c.save)
		}
		if got.stop-c.began < 80 {
			t.Errorf("began %v: the read gets %v ms, less than 80", c.began, got.stop-c.began)
		}
	}
	texts := []struct{ by, now, want float64 }{
		{800, 230, 570},
		{800, 230.4, 570},
		{800, 230.5, 570},
		{800, 700, 150},
		{850, 700, 150},
		{800, 900, 150},
	}
	for _, c := range texts {
		if got := answersReadDeadline(c.by, c.now); got != c.want {
			t.Errorf("by %v now %v: the text names %v ms, want %v", c.by, c.now, got, c.want)
		}
	}
}

func TestAnswersRefreshExitsWhileItsOwnLoginLockIsLeft(t *testing.T) {
	root := t.TempDir()
	login := filepath.Join(root, "device-login.json")
	if err := os.WriteFile(login+".lock", []byte(strconv.Itoa(os.Getpid())+" 2027-01-02T00:00:00.000Z"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := answersTestRun(t, map[string]string{"HOME": root, "DISPATCH_STATE_DIR": filepath.Join(root, "state"), refreshDeviceLoginFile: login})
	run.Args = []string{answersTestSession, root}
	done := make(chan int, 1)
	go func() { done <- runAnswersRefresh(context.Background(), run) }()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("answers-refresh exited %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("answers-refresh kept running while its own device-login lock was left")
	}
	if _, err := os.Stat(filepath.Join(root, "state", "sessions", answersTestSession, readerOutcomeFile)); err != nil {
		t.Fatalf("no outcome: %v", err)
	}
	if _, err := os.Stat(login + ".lock"); err != nil {
		t.Fatalf("the device-login lock is gone: %v", err)
	}
}
