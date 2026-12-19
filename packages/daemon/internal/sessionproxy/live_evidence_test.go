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
	// minute that starts with the setup-backend check, and end the last sample.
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
	// refusals the times of the log lines that hold Credentials authentication failed for the
	// login.
	births     map[int32][]time.Time
	refusals   []time.Time
	roundLines []string
	// setupCheck is the minute's setup check's finding, the missing PIDs and why, or "" when
	// every setup backend showed its record.
	setupCheck string
}

type liveLogEntry struct {
	Timestamp   time.Time `json:"timestamp"`
	TextPayload string    `json:"textPayload"`
}

// Each line of the instance's log starts with its log_line_prefix: the server's own time, to the
// millisecond, and the backend's PID in brackets. That time precedes the client's answer, where
// Cloud Logging's entry timestamp can come after it.
var (
	livePrefix     = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}\.\d{3} [A-Z]+) \[(\d+)\]: `)
	liveAuthorized = regexp.MustCompile(`connection authorized: user=(\S+) database=(\S+)`)
)

// liveEvidence reads the instance's log lines for one login whose own time is from from to to:
// each backend's connection authorized records by PID, on database or, where database is "", on
// any, and the times of its IAM refusals. A line of the login that either names in a form this
// cannot read fails the read, so no record is lost to a format change.
func liveEvidence(entries []liveLogEntry, login, database string, from, to time.Time) (map[int32][]time.Time, []time.Time, error) {
	owner := regexp.MustCompile(`user=` + regexp.QuoteMeta(login) + `[,\s]`)
	births := make(map[int32][]time.Time)
	var refusals []time.Time
	for _, entry := range entries {
		text := entry.TextPayload
		refusal := strings.Contains(text, "Credentials authentication failed")
		authorized := strings.Contains(text, "connection authorized")
		if !owner.MatchString(text) || !refusal && !authorized {
			continue
		}
		prefix := livePrefix.FindStringSubmatch(text)
		match := liveAuthorized.FindStringSubmatch(text)
		if prefix == nil || authorized && match == nil {
			return nil, nil, fmt.Errorf("unreadable log line at %s: %q", entry.Timestamp.UTC().Format(time.RFC3339Nano), text)
		}
		at, err := time.Parse("2006-01-02 15:04:05.000 MST", prefix[1])
		if err != nil {
			return nil, nil, fmt.Errorf("log line at %s: %w", entry.Timestamp.UTC().Format(time.RFC3339Nano), err)
		}
		switch {
		case at.Before(from) || at.After(to):
		case refusal:
			refusals = append(refusals, at)
		case match[1] == login && (database == "" || match[2] == database):
			pid, err := strconv.ParseInt(prefix[2], 10, 32)
			if err != nil {
				return nil, nil, fmt.Errorf("log line at %s: PID %q: %w", entry.Timestamp.UTC().Format(time.RFC3339Nano), prefix[2], err)
			}
			births[int32(pid)] = append(births[int32(pid)], at)
		}
	}
	for _, at := range births {
		slices.SortFunc(at, time.Time.Compare)
	}
	slices.SortFunc(refusals, time.Time.Compare)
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

// liveSkew is how far the instance's clock, which dates each record, may be from the pod's, which
// dates each sample and setup: a backend's record may come this far after the end of a sample it
// served, and setup reaches this far past each end. No PID is given again that soon.
const liveSkew = 2 * time.Second

// birthOf is the birth of the backend pid that served a sample which ended at ended.
func (r liveRun) birthOf(pid int32, ended time.Time) (time.Time, bool) {
	return liveBirth(r.births, pid, ended.Add(liveSkew))
}

// maxBirthLag is the longest a backend's record came after the end of a sample it served, the
// skew that liveSkew allows for.
func (r liveRun) maxBirthLag() time.Duration {
	var lag time.Duration
	for _, c := range r.clients {
		for _, s := range c.samples {
			if born, ok := r.birthOf(s.pid, s.ended); s.err == "" && ok && born.Sub(s.ended) > lag {
				lag = born.Sub(s.ended)
			}
		}
	}
	return lag
}

// setupMissing names each backend a client ran on at the end of setup that has no connection
// authorized record inside setup, give or take liveSkew for the instance's clock, which nothing of
// the run reaches within liveSkew before setup. Such a backend was in the pool before setup, so
// the run stops. A client whose opening or first transaction erred has no backend here.
func (r liveRun) setupMissing() []int32 {
	var missing []int32
	for _, c := range r.clients {
		if c.opened.IsZero() || c.samples[0].err != "" {
			continue
		}
		pid := c.samples[0].pid
		born, ok := r.birthOf(pid, r.setupEnd)
		if (!ok || born.Before(r.setupStart.Add(-liveSkew))) && !slices.Contains(missing, pid) {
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
			if _, ok := liveBirth(births, s.pid, s.ended.Add(liveSkew)); s.err == "" && !ok && !slices.Contains(pids, s.pid) {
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
	case born.Before(r.setupStart.Add(-liveSkew)):
		return "before-setup"
	case !born.After(r.setupEnd.Add(liveSkew)):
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
			born, ok := r.birthOf(s.pid, s.ended)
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
// gates on what proves the harness: its clients answering, the schedule, and the log reads that
// date each backend it ran on.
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
	inFirstWindow := func(at time.Time) bool {
		return !at.Before(r.at(liveWindows[0].from)) && !at.After(r.at(liveWindows[0].to))
	}
	if n := len(r.clients); n != r.schedule.clients {
		fail("%d clients, want %d", n, r.schedule.clients)
	} else if last := r.clients[n-1].opening; last.After(r.at(r.schedule.setupStart + r.schedule.setupSpan)) {
		fail("the last client opened at %s, after minute %s", last.UTC().Format(time.RFC3339Nano), r.schedule.setupStart+r.schedule.setupSpan)
	}
	if missing := r.setupMissing(); len(missing) > 0 {
		fail("setup backends with no connection authorized record inside setup: %v", missing)
	}
	switch r.mode {
	case "preflight":
		answered()
		if r.setupCheck != "" {
			fail("the setup check in minute %d: %s", int(r.schedule.setupCheck/time.Minute), r.setupCheck)
		}
		if unrecorded := r.unrecorded(r.births); len(unrecorded) > 0 {
			fail("backends with no connection authorized record: %v", unrecorded)
		}
	case "control":
		if len(r.roundLines) != 0 {
			fail("the control ran %d sign-in rounds", len(r.roundLines))
		}
		refused := false
		for _, c := range r.clients {
			for _, s := range c.samples {
				refused = refused || s.state == liveRefusal && inFirstWindow(s.began)
			}
		}
		if !refused {
			fail("no client was refused with SQLSTATE %s from minute 70 to 80: the control did not reproduce the refusal", liveRefusal)
		}
		if !slices.ContainsFunc(r.refusals, inFirstWindow) {
			fail("the instance's log holds no Credentials authentication failed for %s from minute 70 to 80 (%d in the run)", r.login, len(r.refusals))
		}
	case "rounds":
		answered()
		r.bornAfterWindows(fail)
		r.roundsLogged(fail)
		if len(r.refusals) != 0 {
			fail("the instance's log holds %d Credentials authentication failed for %s", len(r.refusals), r.login)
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
				floor, name = r.setupEnd.Add(liveSkew), "the end of setup"
			default:
				floor, name = r.at(liveWindows[0].to), "the end of the first window"
			}
			if born, ok := r.birthOf(s.pid, s.ended); !ok || !born.After(floor) {
				fail("client %d sample at %s ran on backend %d, not born after %s (%s): born=%s", i, s.began.UTC().Format(time.RFC3339Nano), s.pid, name, floor.UTC().Format(time.RFC3339Nano), r.phase(born, ok))
			}
		}
	}
}

// roundsLogged checks R1 in the round log lines: the first round and at least two at later
// tokens, each with 32 completed sign-ins, at least 50 minutes of token life at its start, and an
// end before the token it replaces expires.
func (r liveRun) roundsLogged(fail func(string, ...any)) {
	var first, lastExpiry time.Time
	later := 0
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
		}
		if expiryErr == nil {
			if first.IsZero() {
				first = expires
			} else if expires.After(first) {
				later++
			}
			lastExpiry = expires
		}
	}
	if first.IsZero() || later < 2 {
		fail("%d sign-in rounds with %d at a token later than the first round's, want the first and at least 2 later", len(r.roundLines), later)
	}
}

// reportLines reports what the run records beside its conditions, and gates nothing: each round's
// counts, first SQLSTATE and first error; the run's last Credentials authentication failed record
// for the login; and the first round's end set against the start of setup, with the login's
// connection authorized records inside the first round. Those records name no pooler, and a
// round's query reuses a server connection where the pool holds one.
func (r liveRun) reportLines() []string {
	var lines []string
	for i, line := range r.roundLines {
		fields := roundFields(line)
		_, firstError, _ := strings.Cut(line, " first_error=")
		lines = append(lines, fmt.Sprintf("round n=%d completed=%s failed=%s server_login_failing=%s first_sqlstate=%s first_error=%s",
			i+1, fields["completed"], fields["failed"], fields["server_login_failing"], fields["first_sqlstate"], firstError))
	}
	last := "none"
	if n := len(r.refusals); n > 0 {
		last = liveStamp(r.refusals[n-1])
	}
	lines = append(lines, fmt.Sprintf("last_credentials_refusal=%s refusals=%d", last, len(r.refusals)))
	if len(r.roundLines) == 0 {
		return lines
	}
	fields := roundFields(r.roundLines[0])
	started, startErr := time.Parse(time.RFC3339Nano, fields["started"])
	elapsed, durationErr := time.ParseDuration(fields["duration"])
	if startErr != nil || durationErr != nil {
		return append(lines, "first_round unreadable: "+r.roundLines[0])
	}
	ended := started.Add(elapsed)
	type birth struct {
		at  time.Time
		pid int32
	}
	var births []birth
	for pid, records := range r.births {
		for _, at := range records {
			if !at.Before(started.Add(-liveSkew)) && !at.After(ended.Add(liveSkew)) {
				births = append(births, birth{at, pid})
			}
		}
	}
	slices.SortFunc(births, func(a, b birth) int {
		if c := a.at.Compare(b.at); c != 0 {
			return c
		}
		return int(a.pid) - int(b.pid)
	})
	lines = append(lines, fmt.Sprintf("first_round started=%s ended=%s setup_start=%s ended_before_setup_by=%s server_login_failing=%s first_sqlstate=%s connection_authorized=%d",
		liveStamp(started), liveStamp(ended), liveStamp(r.setupStart), r.setupStart.Sub(ended), fields["server_login_failing"], fields["first_sqlstate"], len(births)))
	for _, b := range births {
		lines = append(lines, fmt.Sprintf("first_round_connection_authorized at=%s pid=%d", liveStamp(b.at), b.pid))
	}
	return lines
}

func TestLiveEvidenceDatesEachLineByItsOwnTimeForTheLoginAlone(t *testing.T) {
	const login, database = "sessions@project.iam", "sessions"
	at := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	prefix := func(when time.Time, pid int, user string) string {
		return fmt.Sprintf("%s [%d]: [2-1] db=sessions,user=%s,app=[unknown] ", when.Format("2006-01-02 15:04:05.000 MST"), pid, user)
	}
	authorized := func(when time.Time, pid int, user, db string) string {
		return prefix(when, pid, user) + fmt.Sprintf("LOG:  connection authorized: user=%s database=%s application_name=cloudsqlagent", user, db)
	}
	refused := func(when time.Time, pid int, user string) string {
		return prefix(when, pid, user) + "DETAIL:  Credentials authentication failed"
	}
	// Cloud Logging's timestamp of each entry is 50ms after the line's own time, as the
	// instance's entries can come after the client has its answer.
	entry := func(when time.Time, text string) liveLogEntry {
		return liveLogEntry{Timestamp: when.Add(50 * time.Millisecond), TextPayload: text}
	}
	entries := []liveLogEntry{
		entry(at.Add(2*time.Minute), authorized(at.Add(2*time.Minute), 7, login, database)),
		entry(at, authorized(at, 7, login, database)),
		entry(at, authorized(at, 8, "other@project.iam", database)),
		entry(at, authorized(at, 9, login, "elsewhere")),
		entry(at.Add(-time.Second), authorized(at.Add(-time.Second), 13, login, database)),
		entry(at, refused(at, 10, login)),
		entry(at, refused(at, 11, "other@project.iam")),
		entry(at, refused(at, 12, "sessions@project.iam.other")),
		entry(at.Add(3*time.Minute), refused(at.Add(3*time.Minute), 14, login)),
	}
	births, refusals, err := liveEvidence(entries, login, database, at, at.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if want := []time.Time{at, at.Add(2 * time.Minute)}; len(births) != 1 || !slices.Equal(births[7], want) {
		t.Errorf("births = %v, want only pid 7 at its lines' own times %v", births, want)
	}
	if !slices.Equal(refusals, []time.Time{at}) {
		t.Errorf("refusals = %v, want the one of the login inside the interval at %v", refusals, at)
	}
	if born, ok := liveBirth(births, 7, at.Add(10*time.Millisecond)); !ok || !born.Equal(at) {
		t.Errorf("birth of pid 7 by a sample that ended 10ms after its line = %v %t, want the line's own time", born, ok)
	}
	if born, ok := liveBirth(births, 7, at.Add(3*time.Minute)); !ok || !born.Equal(at.Add(2*time.Minute)) {
		t.Errorf("birth of a reused pid 7 by minute 3 = %v %t, want the later record", born, ok)
	}
	for name, text := range map[string]string{
		"no prefix": "db=sessions,user=sessions@project.iam,app=x LOG:  connection authorized: user=sessions@project.iam database=sessions",
		"no names":  prefix(at, 7, login) + "LOG:  connection authorized",
	} {
		if _, _, err := liveEvidence([]liveLogEntry{entry(at, text)}, login, database, at, at); err == nil {
			t.Errorf("read a connection authorized record with %s", name)
		}
	}
	// The lines of a refused sign-in as the instance logs them, its own names replaced.
	refusedAt := time.Date(2026, 12, 13, 3, 37, 58, 118000000, time.UTC)
	logged := []liveLogEntry{
		{Timestamp: time.Date(2026, 12, 13, 2, 37, 58, 66771000, time.UTC), TextPayload: `2026-12-13 02:37:58.066 UTC [2221894]: [2-1] db=sessions,user=sessions@project.iam,app=[unknown] LOG:  connection authorized: user=sessions@project.iam database=sessions application_name=cloudsqlagent`},
		{Timestamp: time.Date(2026, 12, 13, 3, 37, 58, 119107000, time.UTC), TextPayload: `2026-12-13 03:37:58.118 UTC [2232654]: [2-1] db=sessions,user=sessions@project.iam,app=[unknown] FATAL:  Cloud SQL IAM service account authentication failed for user "sessions@project.iam"`},
		{Timestamp: time.Date(2026, 12, 13, 3, 37, 58, 119171000, time.UTC), TextPayload: "2026-12-13 03:37:58.118 UTC [2232654]: [3-1] db=sessions,user=sessions@project.iam,app=[unknown] DETAIL:  Credentials authentication failed\nConnection matched file \"/pgsql/data/pg_hba.conf\" line 33: \"local   all           +cloudsqliamserviceaccount              cloudsql-iam-svc-acct\""},
	}
	births, refusals, err = liveEvidence(logged, login, "", refusedAt.Add(-2*time.Hour), refusedAt)
	if err != nil {
		t.Fatal(err)
	}
	if want := []time.Time{time.Date(2026, 12, 13, 2, 37, 58, 66000000, time.UTC)}; len(births) != 1 || !slices.Equal(births[2221894], want) {
		t.Errorf("births of the logged lines = %v, want pid 2221894 at %v", births, want)
	}
	if !slices.Equal(refusals, []time.Time{refusedAt}) {
		t.Errorf("refusals of the logged lines = %v, want the DETAIL line at %v", refusals, refusedAt)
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
			r.roundLines = append(r.roundLines, fmt.Sprintf("sessionproxy: sign-in round instance=p:r:i started=%s token_expiry=%s token_life=1h0m0s completed=32 failed=0 server_login_failing=0 first_sqlstate=none duration=1s result=complete first_error=\"\"", began.Format(time.RFC3339Nano), began.Add(time.Hour).Format(time.RFC3339Nano)))
		}
	case "control":
		refused := &r.clients[5].samples[len(r.clients[5].samples)-9]
		*refused = liveSample{began: refused.began, ended: refused.ended, err: "FATAL: Cloud SQL IAM service account authentication failed", state: liveRefusal}
		r.refusals = []time.Time{refused.began}
	}
	return r
}

func TestLiveVerdictHoldsEachConditionOfTheRunWithRounds(t *testing.T) {
	if failures := liveTestRun(t, "rounds").verdict(); len(failures) != 0 {
		t.Fatalf("a run that meets every condition failed: %v", failures)
	}
	skewed := func(r *liveRun, by time.Duration) {
		// Client 11's third backend first serves its sample of minute 135.
		r.births[3011] = []time.Time{r.clients[11].samples[121].ended.Add(by)}
	}
	r := liveTestRun(t, "rounds")
	skewed(&r, time.Second)
	if failures := r.verdict(); len(failures) != 0 {
		t.Fatalf("a backend recorded a second after the end of its first sample failed: %v", failures)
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
		"the last opening after minute 14": func(r *liveRun) {
			r.clients[63].opening = r.start.Add(14*time.Minute + time.Second)
		},
		"a backend recorded three seconds after its first sample": func(r *liveRun) { skewed(r, 3*time.Second) },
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
		"a refusal in the log":              func(r *liveRun) { r.refusals = []time.Time{r.start.Add(100 * time.Minute)} },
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
		"three rounds at one token": func(r *liveRun) {
			r.roundLines = r.roundLines[:0]
			for i := range 3 {
				began := r.start.Add(time.Duration(i) * time.Second)
				r.roundLines = append(r.roundLines, fmt.Sprintf("sessionproxy: sign-in round instance=p:r:i started=%s token_expiry=%s token_life=1h0m0s completed=32 failed=0 server_login_failing=0 first_sqlstate=none duration=1s result=complete first_error=\"\"", began.Format(time.RFC3339Nano), r.start.Add(time.Hour).Format(time.RFC3339Nano)))
			}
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
		"no refusal in the log":       func(r *liveRun) { r.refusals = nil },
		"a log refusal at minute 60":  func(r *liveRun) { r.refusals = []time.Time{r.start.Add(60 * time.Minute)} },
		"a sign-in round":             func(r *liveRun) { r.roundLines = []string{"sessionproxy: sign-in round"} },
		"a setup backend born before": func(r *liveRun) { r.births[1001] = []time.Time{r.setupStart.Add(-time.Minute)} },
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

	// The instance's clock may run ahead of the pod's: a setup backend recorded a second after
	// setup's end was born in setup, so it is not born after setup either.
	r = liveTestRun(t, "rounds")
	r.births[1063] = []time.Time{r.setupEnd.Add(time.Second)}
	if missing := r.setupMissing(); len(missing) != 0 {
		t.Errorf("a setup backend recorded a second after setup's end reported missing: %v", missing)
	}
	r.clients[63].samples[66].pid = 1063
	if failures := r.verdict(); len(failures) == 0 {
		t.Error("accepted a sample after window 1 on a backend recorded a second after setup's end")
	}

	// Or behind it: a first client's backend recorded a second before setup's start was born in
	// setup, where one recorded three seconds before was in the pool already.
	r = liveTestRun(t, "rounds")
	r.births[1000] = []time.Time{r.setupStart.Add(-time.Second)}
	r.births[1001] = []time.Time{r.setupStart.Add(-3 * time.Second)}
	if missing := r.setupMissing(); !slices.Equal(missing, []int32{1001}) {
		t.Errorf("missing = %v, want only the backend recorded three seconds before setup", missing)
	}
}

func TestLivePreflightGatesOnTheLogReadsThatDateItsBackends(t *testing.T) {
	if failures := liveTestRun(t, "preflight").verdict(); len(failures) != 0 {
		t.Fatalf("a preflight whose every backend has its record failed: %v", failures)
	}
	for name, mutate := range map[string]func(*liveRun){
		"a backend with no record":          func(r *liveRun) { delete(r.births, 1001) },
		"a setup backend born before setup": func(r *liveRun) { r.births[1000] = []time.Time{r.setupStart.Add(-time.Minute)} },
		"a client that erred":               func(r *liveRun) { r.clients[0].samples[2].err = "conn closed" },
		"a setup check that found a gap":    func(r *liveRun) { r.setupCheck = "backends [1000]: no connection authorized record inside setup" },
	} {
		r := liveTestRun(t, "preflight")
		mutate(&r)
		if failures := r.verdict(); len(failures) == 0 {
			t.Errorf("accepted a preflight with %s", name)
		}
	}
}

func TestLiveReportSetsTheFirstRoundAgainstSetupAndNamesTheLastRefusal(t *testing.T) {
	r := liveTestRun(t, "rounds")
	// liveTestRun's first round runs for a second from Start.
	r.births[500] = []time.Time{r.start.Add(500 * time.Millisecond)}
	r.births[501] = []time.Time{r.start.Add(time.Minute)}
	r.refusals = []time.Time{r.start.Add(100 * time.Minute), r.start.Add(101 * time.Minute)}
	r.roundLines[0] = strings.Replace(r.roundLines[0], "failed=0 server_login_failing=0 first_sqlstate=none", "failed=2 server_login_failing=1 first_sqlstate=08P01", 1)
	r.roundLines[0] = strings.Replace(r.roundLines[0], `first_error=""`, `first_error="PostgreSQL ErrorResponse to the query"`, 1)
	report := strings.Join(r.reportLines(), "\n")
	for _, want := range []string{
		`round n=1 completed=32 failed=2 server_login_failing=1 first_sqlstate=08P01 first_error="PostgreSQL ErrorResponse to the query"`,
		`round n=3 completed=32 failed=0 server_login_failing=0 first_sqlstate=none first_error=""`,
		"last_credentials_refusal=" + liveStamp(r.start.Add(101*time.Minute)) + " refusals=2",
		"first_round started=" + liveStamp(r.start) + " ended=" + liveStamp(r.start.Add(time.Second)) + " setup_start=" + liveStamp(r.setupStart) +
			" ended_before_setup_by=11m59s server_login_failing=1 first_sqlstate=08P01 connection_authorized=1",
		"first_round_connection_authorized at=" + liveStamp(r.start.Add(500*time.Millisecond)) + " pid=500",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report lacks %q:\n%s", want, report)
		}
	}
	if strings.Contains(report, "pid=501") {
		t.Errorf("report names a record from after the first round:\n%s", report)
	}
	control := liveTestRun(t, "control")
	if lines := control.reportLines(); len(lines) != 1 || lines[0] != "last_credentials_refusal="+liveStamp(control.refusals[0])+" refusals=1" {
		t.Errorf("control report = %q, want only its last refusal", lines)
	}
}
