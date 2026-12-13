package sessionproxy

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The live run's schedule, as offsets from its Start, when the proxy's first login token is
// issued (LIVE.md). Setup opens the clients at minute 12, after every server connection that
// Start's sign-ins opened has been idle past the pool's 600 seconds, so a cold pool shows as
// setup-born backends, and each of them reaches its hour well after the first token expires.
const (
	liveClients = 64
	livePoolers = 4
	liveQuiet   = 15 * time.Minute
	// liveRefusal is SQLSTATE invalid_authorization_specification, the instance's IAM refusal.
	liveRefusal = "28000"
)

type liveWindow struct{ from, to time.Duration }

// The two spans in which setup-born server connections and their successors reach their hour.
var liveWindows = [2]liveWindow{{70 * time.Minute, 80 * time.Minute}, {130 * time.Minute, 140 * time.Minute}}

type liveSchedule struct {
	clients int
	// setupStart opens the first client and setupSpan spreads the openings; setupCheck is the
	// minute whose samples are followed by the setup-backend check, and end the last sample.
	setupStart, setupSpan, setupCheck, end time.Duration
}

func liveScheduleFor(mode string) (liveSchedule, bool) {
	switch mode {
	case "control":
		return liveSchedule{liveClients, 12 * time.Minute, 2 * time.Minute, 15 * time.Minute, 82 * time.Minute}, true
	case "rounds":
		return liveSchedule{liveClients, 12 * time.Minute, 2 * time.Minute, 15 * time.Minute, 142 * time.Minute}, true
	case "preflight":
		// The smallest case that runs setup, the minute check, the log reads and the backend
		// report. It gates on none of the run's outcomes.
		return liveSchedule{2, time.Minute, 10 * time.Second, 2 * time.Minute, 3 * time.Minute}, true
	}
	return liveSchedule{}, false
}

// wantSamples is each client's sample count: the one at opening and one each minute from
// setupCheck to end.
func (s liveSchedule) wantSamples() int {
	return 2 + int((s.end-s.setupCheck)/time.Minute)
}

type liveSample struct {
	began, ended time.Time
	user         string
	pid          int32
	err, state   string
}

type liveClient struct {
	opening time.Time
	// opened is zero for a client that never signed in; its samples hold the opening's error.
	opened  time.Time
	samples []liveSample
}

type liveRun struct {
	mode, login          string
	schedule             liveSchedule
	start                time.Time
	setupStart, setupEnd time.Time
	clients              []liveClient
	// births holds each backend PID's connection authorized times in ascending order, and
	// refusals the log lines that hold Credentials authentication failed for the login.
	births     map[int32][]time.Time
	refusals   int
	roundLines []string
}

type liveLogEntry struct {
	Timestamp   time.Time `json:"timestamp"`
	TextPayload string    `json:"textPayload"`
}

// The instance's log_line_prefix puts the backend's PID in brackets.
var liveAuthorized = regexp.MustCompile(`\[(\d+)\]: .*connection authorized: user=(\S+) database=(\S+)`)

// liveEvidence reads the instance's log lines for one login: each backend's connection authorized
// records by PID, and the count of IAM refusals. A line of the login that says connection
// authorized in a form this cannot read fails the read, so no birth is lost to a format change.
func liveEvidence(entries []liveLogEntry, login, database string) (map[int32][]time.Time, int, error) {
	owner := regexp.MustCompile(`user=` + regexp.QuoteMeta(login) + `[,\s]`)
	births := make(map[int32][]time.Time)
	refusals := 0
	for _, entry := range entries {
		text := entry.TextPayload
		if !owner.MatchString(text) {
			continue
		}
		if strings.Contains(text, "Credentials authentication failed") {
			refusals++
			continue
		}
		if !strings.Contains(text, "connection authorized") {
			continue
		}
		match := liveAuthorized.FindStringSubmatch(text)
		if match == nil {
			return nil, 0, fmt.Errorf("unreadable connection authorized record at %s: %q", entry.Timestamp.UTC().Format(time.RFC3339Nano), text)
		}
		if match[2] != login || match[3] != database {
			continue
		}
		pid, err := strconv.ParseInt(match[1], 10, 32)
		if err != nil {
			return nil, 0, fmt.Errorf("connection authorized record at %s: PID %q: %w", entry.Timestamp.UTC().Format(time.RFC3339Nano), match[1], err)
		}
		births[int32(pid)] = append(births[int32(pid)], entry.Timestamp)
	}
	for _, at := range births {
		slices.SortFunc(at, time.Time.Compare)
	}
	return births, refusals, nil
}

// liveBirth is the latest connection authorized record of pid no later than by: the instance
// can give a PID again, and the backend that served a sample was authorized before it ended.
func liveBirth(births map[int32][]time.Time, pid int32, by time.Time) (time.Time, bool) {
	var born time.Time
	for _, at := range births[pid] {
		if at.After(by) {
			break
		}
		born = at
	}
	return born, !born.IsZero()
}

// setupMissing names each backend a client ran on at the end of setup that has no connection
// authorized record inside setup. Such a backend was in the pool before setup, so the run stops.
// A client whose opening or first transaction erred has no backend here: its error is the run's
// outcome.
func (r liveRun) setupMissing() []int32 {
	var missing []int32
	for _, c := range r.clients {
		if c.opened.IsZero() || c.samples[0].err != "" {
			continue
		}
		pid := c.samples[0].pid
		born, ok := liveBirth(r.births, pid, r.setupEnd)
		if (!ok || born.Before(r.setupStart)) && !slices.Contains(missing, pid) {
			missing = append(missing, pid)
		}
	}
	slices.Sort(missing)
	return missing
}

// unrecorded names each backend that served a sample and has no connection authorized record by
// that sample's end, so a log read that ingestion has not caught up with can be read again.
func (r liveRun) unrecorded(births map[int32][]time.Time) []int32 {
	var pids []int32
	for _, c := range r.clients {
		for _, s := range c.samples {
			if _, ok := liveBirth(births, s.pid, s.ended); s.err == "" && !ok && !slices.Contains(pids, s.pid) {
				pids = append(pids, s.pid)
			}
		}
	}
	slices.Sort(pids)
	return pids
}

func (r liveRun) at(offset time.Duration) time.Time { return r.start.Add(offset) }

// phase names where a backend's birth falls against setup and the windows.
func (r liveRun) phase(born time.Time, ok bool) string {
	switch {
	case !ok:
		return "no-record"
	case born.Before(r.setupStart):
		return "before-setup"
	case !born.After(r.setupEnd):
		return "setup"
	case born.Before(r.at(liveWindows[0].from)):
		return "before-window-1"
	case !born.After(r.at(liveWindows[0].to)):
		return "window-1"
	case born.Before(r.at(liveWindows[1].from)):
		return "between-windows"
	case !born.After(r.at(liveWindows[1].to)):
		return "window-2"
	}
	return "after-window-2"
}

// backendLines reports every backend each client ran on, with its birth set against setup and
// the windows, each client's first backend after each window, and the distinct backends at the
// end of setup, which the run reports and gates nothing on.
func (r liveRun) backendLines() []string {
	var lines []string
	setup := map[int32]bool{}
	for i, c := range r.clients {
		var last int32
		after := [2]bool{}
		for _, s := range c.samples {
			if s.err != "" {
				continue
			}
			born, ok := liveBirth(r.births, s.pid, s.ended)
			stamp, minute := "none", "none"
			if ok {
				stamp, minute = born.UTC().Format(time.RFC3339Nano), strconv.FormatFloat(born.Sub(r.start).Minutes(), 'f', 3, 64)
			}
			if s.pid != last {
				lines = append(lines, fmt.Sprintf("backend client=%d pid=%d born=%s born_minute=%s phase=%s first_sample=%s", i, s.pid, stamp, minute, r.phase(born, ok), s.began.UTC().Format(time.RFC3339Nano)))
				last = s.pid
			}
			for w, window := range liveWindows {
				if !after[w] && !s.began.Before(r.at(window.to)) {
					after[w] = true
					lines = append(lines, fmt.Sprintf("first_backend_after_window client=%d window=%d pid=%d born=%s sample=%s", i, w+1, s.pid, stamp, s.began.UTC().Format(time.RFC3339Nano)))
				}
			}
		}
		if !c.opened.IsZero() && c.samples[0].err == "" {
			setup[c.samples[0].pid] = true
		}
	}
	return append(lines, fmt.Sprintf("distinct_backends_end_of_setup=%d", len(setup)))
}

// verdict lists each failed condition of the run's mode (LIVE.md); none is a pass. The preflight
// gates only on its clients answering, since it proves the harness and not the fix.
func (r liveRun) verdict() []string {
	var failures []string
	fail := func(format string, args ...any) { failures = append(failures, fmt.Sprintf(format, args...)) }
	answered := func() {
		for i, c := range r.clients {
			if c.opened.IsZero() {
				fail("client %d never signed in: %s", i, c.samples[0].err)
				continue
			}
			if len(c.samples) != r.schedule.wantSamples() {
				fail("client %d has %d samples, want %d", i, len(c.samples), r.schedule.wantSamples())
			}
			for _, s := range c.samples {
				if s.err != "" || s.user != r.login {
					fail("client %d sample at %s: current_user=%q error=%q", i, s.began.UTC().Format(time.RFC3339Nano), s.user, s.err)
				}
			}
		}
	}
	if r.mode == "preflight" {
		answered()
		return failures
	}
	if len(r.clients) != liveClients {
		fail("%d clients, want %d", len(r.clients), liveClients)
	}
	if missing := r.setupMissing(); len(missing) > 0 {
		fail("setup backends with no connection authorized record inside setup: %v", missing)
	}
	switch r.mode {
	case "control":
		if len(r.roundLines) != 0 {
			fail("the control ran %d sign-in rounds", len(r.roundLines))
		}
		refused := false
		for _, c := range r.clients {
			for _, s := range c.samples {
				refused = refused || s.state == liveRefusal && !s.began.Before(r.at(liveWindows[0].from)) && !s.began.After(r.at(liveWindows[0].to))
			}
		}
		if !refused {
			fail("no client was refused with SQLSTATE %s from minute 70 to 80: the control did not reproduce the refusal", liveRefusal)
		}
		if r.refusals == 0 {
			fail("the instance's log holds no Credentials authentication failed for %s", r.login)
		}
	case "rounds":
		answered()
		r.bornAfterWindows(fail)
		r.roundsLogged(fail)
		if r.refusals != 0 {
			fail("the instance's log holds %d Credentials authentication failed for %s", r.refusals, r.login)
		}
	default:
		fail("unknown mode %q", r.mode)
	}
	return failures
}

// bornAfterWindows fails a sample after the first window on a backend not born after setup, and
// one after the second window on a backend not born after the first window. A server connection
// opened before a window may serve a client after it, so no birth inside a window is required.
func (r liveRun) bornAfterWindows(fail func(string, ...any)) {
	for i, c := range r.clients {
		for _, s := range c.samples {
			var floor time.Time
			var name string
			switch {
			case s.err != "" || s.began.Before(r.at(liveWindows[0].to)):
				continue
			case s.began.Before(r.at(liveWindows[1].to)):
				floor, name = r.setupEnd, "the end of setup"
			default:
				floor, name = r.at(liveWindows[0].to), "the end of the first window"
			}
			if born, ok := liveBirth(r.births, s.pid, s.ended); !ok || !born.After(floor) {
				fail("client %d sample at %s ran on backend %d, not born after %s (%s): born=%s", i, s.began.UTC().Format(time.RFC3339Nano), s.pid, name, floor.UTC().Format(time.RFC3339Nano), r.phase(born, ok))
			}
		}
	}
}

// roundsLogged checks R1 in the round log lines: the first round and two at later tokens, each
// with 32 completed sign-ins, at least 50 minutes of token life at its start, and an end before
// the token it replaces expires.
func (r liveRun) roundsLogged(fail func(string, ...any)) {
	if len(r.roundLines) < 3 {
		fail("%d sign-in round lines, want at least 3", len(r.roundLines))
	}
	var lastExpiry time.Time
	for _, line := range r.roundLines {
		fields := make(map[string]string)
		for _, field := range strings.Fields(line) {
			if k, v, ok := strings.Cut(field, "="); ok {
				fields[k] = v
			}
		}
		started, startErr := time.Parse(time.RFC3339Nano, fields["started"])
		expires, expiryErr := time.Parse(time.RFC3339Nano, fields["token_expiry"])
		elapsed, durationErr := time.ParseDuration(fields["duration"])
		switch {
		case fields["completed"] != strconv.Itoa(signinsPerRound) || fields["result"] != "complete":
			fail("incomplete round: %s", line)
		case startErr != nil || expiryErr != nil || durationErr != nil:
			fail("unreadable round line: %s", line)
		case expires.Sub(started) < minimumLoginLife:
			fail("round token had less than 50 minutes left at its start: %s", line)
		case !lastExpiry.IsZero() && !started.Add(elapsed).Before(lastExpiry):
			fail("round ended after the token it replaced expired: %s", line)
		case !lastExpiry.IsZero() && !expires.After(lastExpiry):
			fail("round's token expires no later than the previous one: %s", line)
		}
		if expiryErr == nil {
			lastExpiry = expires
		}
	}
}

func TestLiveEvidenceReadsBirthsAndRefusalsOfTheLoginAlone(t *testing.T) {
	const login, database = "sessions@project.iam", "sessions"
	at := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	line := func(pid int, user, db string) string {
		return fmt.Sprintf("2026-12-13 12:00:00.000 UTC [%d]: [2-1] db=%s,user=%s,app=[unknown] LOG:  connection authorized: user=%s database=%s application_name=cloudsqlagent", pid, db, user, user, db)
	}
	entries := []liveLogEntry{
		{at.Add(2 * time.Minute), line(7, login, database)},
		{at, line(7, login, database)},
		{at, line(8, "other@project.iam", database)},
		{at, line(9, login, "elsewhere")},
		{at, "2026-12-13 12:00:00.000 UTC [10]: [3-1] db=sessions,user=sessions@project.iam,app=[unknown] DETAIL:  Credentials authentication failed"},
		{at, "2026-12-13 12:00:00.000 UTC [11]: [3-1] db=sessions,user=other@project.iam,app=[unknown] DETAIL:  Credentials authentication failed"},
		{at, "2026-12-13 12:00:00.000 UTC [12]: [3-1] db=sessions,user=sessions@project.iam.other,app=[unknown] DETAIL:  Credentials authentication failed"},
	}
	births, refusals, err := liveEvidence(entries, login, database)
	if err != nil {
		t.Fatal(err)
	}
	if want := []time.Time{at, at.Add(2 * time.Minute)}; len(births) != 1 || !slices.Equal(births[7], want) {
		t.Errorf("births = %v, want only pid 7 at %v", births, want)
	}
	if refusals != 1 {
		t.Errorf("refusals = %d, want 1", refusals)
	}
	if born, ok := liveBirth(births, 7, at.Add(time.Minute)); !ok || !born.Equal(at) {
		t.Errorf("birth of pid 7 by minute 1 = %v %t, want the earlier record", born, ok)
	}
	if born, ok := liveBirth(births, 7, at.Add(3*time.Minute)); !ok || !born.Equal(at.Add(2*time.Minute)) {
		t.Errorf("birth of a reused pid 7 by minute 3 = %v %t, want the later record", born, ok)
	}
	if _, _, err := liveEvidence([]liveLogEntry{{at, "db=sessions,user=sessions@project.iam,app=x LOG:  connection authorized: user=sessions@project.iam"}}, login, database); err == nil {
		t.Error("read a connection authorized record with no PID")
	}
}

// liveTestRun is a run whose every condition holds: each client's backend is born in setup and
// replaced at minutes 74 and 134, a minute's samples later than in the instance's own runs.
func liveTestRun(t *testing.T, mode string) liveRun {
	t.Helper()
	schedule, ok := liveScheduleFor(mode)
	if !ok {
		t.Fatalf("no schedule for %s", mode)
	}
	start := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	r := liveRun{mode: mode, login: "sessions@project.iam", schedule: schedule, start: start, births: map[int32][]time.Time{}}
	r.setupStart = start.Add(schedule.setupStart)
	r.setupEnd = start.Add(schedule.setupStart + schedule.setupSpan)
	for i := range schedule.clients {
		opened := r.setupStart.Add(time.Duration(i) * schedule.setupSpan / time.Duration(schedule.clients+1))
		backends := []int32{int32(1000 + i), int32(2000 + i), int32(3000 + i)}
		renewed := []time.Time{opened, start.Add(74*time.Minute + time.Duration(i)*time.Second), start.Add(134*time.Minute + time.Duration(i)*time.Second)}
		for b, pid := range backends {
			r.births[pid] = []time.Time{renewed[b]}
		}
		sample := func(at time.Time) liveSample {
			b := 0
			for b < 2 && !at.Before(renewed[b+1]) {
				b++
			}
			return liveSample{began: at, ended: at.Add(10 * time.Millisecond), user: r.login, pid: backends[b]}
		}
		c := liveClient{opening: opened, opened: opened, samples: []liveSample{sample(opened)}}
		for m := schedule.setupCheck; m <= schedule.end; m += time.Minute {
			c.samples = append(c.samples, sample(start.Add(m+time.Duration(i)*20*time.Millisecond)))
		}
		r.clients = append(r.clients, c)
	}
	switch mode {
	case "rounds":
		for i := range 3 {
			began := start.Add(time.Duration(i) * 50 * time.Minute)
			r.roundLines = append(r.roundLines, fmt.Sprintf("sessionproxy: sign-in round instance=p:r:i started=%s token_expiry=%s token_life=1h0m0s completed=32 failed=0 duration=1s result=complete first_error=\"\"", began.Format(time.RFC3339Nano), began.Add(time.Hour).Format(time.RFC3339Nano)))
		}
	case "control":
		refused := &r.clients[5].samples[len(r.clients[5].samples)-9]
		*refused = liveSample{began: refused.began, ended: refused.ended, err: "FATAL: Cloud SQL IAM service account authentication failed", state: liveRefusal}
		r.refusals = 1
	}
	return r
}

func TestLiveVerdictHoldsEachConditionOfTheRunWithRounds(t *testing.T) {
	if failures := liveTestRun(t, "rounds").verdict(); len(failures) != 0 {
		t.Fatalf("a run that meets every condition failed: %v", failures)
	}
	sampleAt := func(r *liveRun, client int, minute time.Duration) *liveSample {
		for i := range r.clients[client].samples {
			if s := &r.clients[client].samples[i]; !s.began.Before(r.start.Add(minute)) {
				return s
			}
		}
		t.Fatalf("no sample of client %d at minute %s", client, minute)
		return nil
	}
	for name, mutate := range map[string]func(*liveRun){
		"63 clients": func(r *liveRun) { r.clients = r.clients[:63] },
		"a client that never signed in": func(r *liveRun) {
			r.clients[3] = liveClient{opening: r.clients[3].opening, samples: []liveSample{{began: r.clients[3].opening, err: "refused"}}}
		},
		"a missing sample": func(r *liveRun) { r.clients[4].samples = r.clients[4].samples[:len(r.clients[4].samples)-1] },
		"an erring sample": func(r *liveRun) { s := sampleAt(r, 6, 100*time.Minute); s.err, s.user = "conn closed", "" },
		"another user":     func(r *liveRun) { sampleAt(r, 6, 20*time.Minute).user = "other@project.iam" },
		"a setup backend born before setup": func(r *liveRun) {
			r.births[1007] = []time.Time{r.setupStart.Add(-time.Minute)}
		},
		"a sample after window 1 on a setup-born backend": func(r *liveRun) { sampleAt(r, 8, 80*time.Minute).pid = 1008 },
		"a sample after window 2 on a backend born in window 1": func(r *liveRun) {
			r.births[2009] = []time.Time{r.start.Add(79 * time.Minute)}
			sampleAt(r, 9, 140*time.Minute).pid = 2009
		},
		"a sample's backend with no record": func(r *liveRun) { sampleAt(r, 10, 141*time.Minute).pid = 9999 },
		"a refusal in the log":              func(r *liveRun) { r.refusals = 1 },
		"two rounds":                        func(r *liveRun) { r.roundLines = r.roundLines[:2] },
		"an incomplete round": func(r *liveRun) {
			r.roundLines[1] = strings.Replace(r.roundLines[1], "completed=32", "completed=31", 1)
		},
		"a round token with 49 minutes left": func(r *liveRun) {
			began := r.start.Add(50 * time.Minute)
			r.roundLines[1] = strings.Replace(r.roundLines[1], began.Add(time.Hour).Format(time.RFC3339Nano), began.Add(49*time.Minute).Format(time.RFC3339Nano), 1)
		},
		"a round that ends after the token it replaces": func(r *liveRun) {
			r.roundLines[1] = strings.Replace(r.roundLines[1], "duration=1s", "duration=11m", 1)
		},
	} {
		r := liveTestRun(t, "rounds")
		mutate(&r)
		if failures := r.verdict(); len(failures) == 0 {
			t.Errorf("accepted %s", name)
		}
	}
}

func TestLiveVerdictValidatesTheControlOnlyByARefusalInTheFirstWindow(t *testing.T) {
	if failures := liveTestRun(t, "control").verdict(); len(failures) != 0 {
		t.Fatalf("a control that refused a client in window 1 failed: %v", failures)
	}
	unrefuse := func(r *liveRun) {
		for i := range r.clients {
			for j := range r.clients[i].samples {
				r.clients[i].samples[j].state = ""
			}
		}
	}
	for name, mutate := range map[string]func(*liveRun){
		"no client refused": unrefuse,
		"a refusal at minute 60": func(r *liveRun) {
			unrefuse(r)
			for j := range r.clients[2].samples {
				if s := &r.clients[2].samples[j]; !s.began.Before(r.start.Add(60 * time.Minute)) {
					s.err, s.state = "refused", liveRefusal
					break
				}
			}
		},
		"no refusal in the log":       func(r *liveRun) { r.refusals = 0 },
		"a sign-in round":             func(r *liveRun) { r.roundLines = []string{"sessionproxy: sign-in round"} },
		"a setup backend born before": func(r *liveRun) { r.births[1001] = []time.Time{r.setupStart.Add(-time.Second)} },
	} {
		r := liveTestRun(t, "control")
		mutate(&r)
		if failures := r.verdict(); len(failures) == 0 {
			t.Errorf("accepted a control with %s", name)
		}
	}
}

func TestLiveSetupCheckNamesEachBackendNotBornInSetup(t *testing.T) {
	r := liveTestRun(t, "rounds")
	if missing := r.setupMissing(); len(missing) != 0 {
		t.Fatalf("setup-born backends reported missing: %v", missing)
	}
	r.births[1003] = []time.Time{r.setupStart.Add(-10 * time.Minute)}
	delete(r.births, 1004)
	r.clients[5].samples[0].err = "refused"
	if missing := r.setupMissing(); !slices.Equal(missing, []int32{1003, 1004}) {
		t.Errorf("missing = %v, want [1003 1004]; an erring first sample is an outcome, not a missing backend", missing)
	}
}
