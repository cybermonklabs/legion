package githubrate

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// replyServer answers every request with the counter its fields name, under the resource the path
// names (graphql for /graphql, core otherwise), and counts what it answered.
type replyServer struct {
	mu       sync.Mutex
	resource map[string]replyAnswer
	answered int
	url      string
}

type replyAnswer struct {
	used, limit int
	reset       time.Time
	status      int
}

func newReplyServer(t *testing.T) *replyServer {
	t.Helper()
	s := &replyServer{resource: map[string]replyAnswer{}}
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.answered++
		resource := Core
		if strings.HasSuffix(r.URL.Path, "/graphql") {
			resource = GraphQL
		}
		answer := s.resource[resource]
		w.Header().Set("X-RateLimit-Resource", resource)
		w.Header().Set("X-RateLimit-Limit", strconv.Itoa(answer.limit))
		w.Header().Set("X-RateLimit-Used", strconv.Itoa(answer.used))
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(max(answer.limit-answer.used, 0)))
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(answer.reset.Unix(), 10))
		if answer.status != 0 {
			w.WriteHeader(answer.status)
			_, _ = w.Write([]byte(`{"message":"API rate limit exceeded for installation ID 101."}`))
		}
	}})
	s.url = server.URL
	return s
}

func (s *replyServer) set(resource string, answer replyAnswer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resource[resource] = answer
}

func (s *replyServer) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.answered
}

// replyRig sends the process's own calls through a counting transport whose counter feeds a
// ReplyReadings, on a clock the test moves.
type replyRig struct {
	t        *testing.T
	server   *replyServer
	now      time.Time
	counter  *Counter
	client   *http.Client
	logs     *logtest.Buffer
	mu       sync.Mutex
	listed   map[string]ReadingIdentity
	unlisted []string
	calls    int
}

func newReplyRig(t *testing.T, start time.Time) *replyRig {
	t.Helper()
	rig := &replyRig{t: t, server: newReplyServer(t), now: start, logs: &logtest.Buffer{},
		listed: map[string]ReadingIdentity{
			"101": {AppID: "4242", AppSlug: "example-app", Owner: "acme", Installations: 2, Permissions: map[string]string{"pull_requests": "read"}},
			"102": {AppID: "4242", AppSlug: "example-app", Owner: "globex", Installations: 2, Permissions: map[string]string{}},
		}}
	rig.counter = NewCounterWithClock(func() time.Time { return rig.now })
	rig.counter.Register("ghs_acme", "101")
	rig.counter.Register("ghs_globex", "102")
	rig.counter.Register("ghs_initech", "103")
	readings := &ReplyReadings{
		Counter: rig.counter, Log: slog.New(slog.NewJSONHandler(rig.logs, nil)),
		Program: "dispatch", Process: "dispatch-0", Project: "ACME",
		Identify: func(installation string) (ReadingIdentity, bool) {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			identity, ok := rig.listed[installation]
			return identity, ok
		},
		Unlisted: func(installation string) {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			rig.unlisted = append(rig.unlisted, installation)
		},
	}
	readings.Start()
	rig.client = &http.Client{Transport: rig.counter.Transport(rig.server.url, nil)}
	return rig
}

func (r *replyRig) at(offset time.Duration, start time.Time) {
	r.now = start.Add(offset)
}

// answer sends one call of caller under token's installation, on path, answered with the counter named.
func (r *replyRig) answer(token, path, caller string) {
	r.t.Helper()
	r.calls++
	call(r.t, r.client, r.server.url+path, "Bearer "+token, caller)
}

type readingLine struct {
	Msg           string            `json:"msg"`
	Program       string            `json:"program"`
	Process       string            `json:"process"`
	Project       string            `json:"project"`
	AppID         string            `json:"app_id"`
	AppSlug       string            `json:"app_slug"`
	Owner         string            `json:"owner"`
	Installation  string            `json:"installation_id"`
	Installations int               `json:"installations"`
	Permissions   map[string]string `json:"permissions"`
	BeforeReset   bool              `json:"before_reset"`
	Error         string            `json:"error"`
	CoreUsed      int               `json:"core_used"`
	CoreLimit     int               `json:"core_limit"`
	CoreReset     string            `json:"core_reset"`
	CoreOwn       map[string]int    `json:"core_own"`
	GraphQLUsed   int               `json:"graphql_used"`
	GraphQLLimit  int               `json:"graphql_limit"`
	GraphQLReset  string            `json:"graphql_reset"`
	GraphQLOwn    map[string]int    `json:"graphql_own"`
}

func (r *replyRig) lines() []readingLine {
	r.t.Helper()
	var lines []readingLine
	for raw := range strings.SplitSeq(strings.TrimSpace(r.logs.String()), "\n") {
		if raw == "" {
			continue
		}
		var line readingLine
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			r.t.Fatalf("log line %q is no JSON: %v", raw, err)
		}
		if line.Msg == Msg {
			lines = append(lines, line)
		}
	}
	return lines
}

// checkNoRequestOfItsOwn fails where GitHub answered more requests than the test's own calls: a
// reading sends none.
func (r *replyRig) checkNoRequestOfItsOwn() {
	r.t.Helper()
	if got := r.server.count(); got != r.calls {
		r.t.Errorf("GitHub answered %d requests for the test's %d calls, want none of the readings' own", got, r.calls)
	}
}

func rfc3339(at time.Time) string { return at.UTC().Format(time.RFC3339) }

func TestAReplyWritesAReadingLineFromItsHeadersAndSendsNothing(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	reset := start.Add(30 * time.Minute)
	rig := newReplyRig(t, start)
	rig.server.set(Core, replyAnswer{used: 17, limit: 5000, reset: reset})

	rig.answer("ghs_acme", "/repos/acme/widgets/pulls/1", "outbox")

	lines := rig.lines()
	if len(lines) != 1 {
		t.Fatalf("one reply wrote %d reading lines, want 1: %+v", len(lines), lines)
	}
	line := lines[0]
	want := readingLine{Msg: Msg, Program: "dispatch", Process: "dispatch-0", Project: "ACME", AppID: "4242", AppSlug: "example-app",
		Owner: "acme", Installation: "101", Installations: 2, Permissions: map[string]string{"pull_requests": "read"},
		CoreUsed: 17, CoreLimit: 5000, CoreReset: rfc3339(reset), CoreOwn: map[string]int{"outbox": 1},
		GraphQLReset: rfc3339(time.Time{}), GraphQLOwn: map[string]int{}}
	if line.Error != "" || line.BeforeReset || line.CoreUsed != want.CoreUsed || line.CoreLimit != want.CoreLimit || line.CoreReset != want.CoreReset ||
		line.Owner != want.Owner || line.Installation != want.Installation || line.Installations != want.Installations ||
		line.AppID != want.AppID || line.AppSlug != want.AppSlug || line.Program != want.Program || line.Process != want.Process ||
		line.Project != want.Project || line.Permissions["pull_requests"] != "read" || line.CoreOwn["outbox"] != 1 {
		t.Errorf("the reading line is %+v, want %+v", line, want)
	}
	if line.GraphQLLimit != 0 || line.GraphQLUsed != 0 {
		t.Errorf("with no GraphQL reply the line names GraphQL %d/%d, want no count (limit 0)", line.GraphQLUsed, line.GraphQLLimit)
	}
	rig.checkNoRequestOfItsOwn()
}

func TestReadingLinesComeOnceAnIntervalWhileRepliesFlow(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	reset := start.Add(50 * time.Minute)
	rig := newReplyRig(t, start)
	for minute := range 25 {
		rig.at(time.Duration(minute)*time.Minute, start)
		rig.server.set(Core, replyAnswer{used: 10 + minute, limit: 5000, reset: reset})
		rig.answer("ghs_acme", "/repos/acme/widgets/pulls/1", "outbox")
	}
	lines := rig.lines()
	var used []int
	for _, line := range lines {
		used = append(used, line.CoreUsed)
	}
	if want := []int{10, 20, 30}; !slices.Equal(used, want) {
		t.Errorf("25 replies a minute apart wrote readings of core used %v, want %v: one at the first reply and one each ten minutes", used, want)
	}
	rig.checkNoRequestOfItsOwn()
}

func TestAReplyInACountersLastMinuteWritesOneBeforeResetLine(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	reset := start.Add(5 * time.Minute)
	rig := newReplyRig(t, start)
	rig.server.set(Core, replyAnswer{used: 40, limit: 5000, reset: reset})
	rig.answer("ghs_acme", "/repos/acme/widgets/pulls/1", "outbox")

	for _, before := range []time.Duration{50 * time.Second, 30 * time.Second, 5 * time.Second} {
		rig.now = reset.Add(-before)
		rig.server.set(Core, replyAnswer{used: 50, limit: 5000, reset: reset})
		rig.answer("ghs_acme", "/repos/acme/widgets/pulls/1", "outbox")
	}
	next := reset.Add(time.Hour)
	rig.now = next.Add(-20 * time.Second)
	rig.server.set(Core, replyAnswer{used: 3, limit: 5000, reset: next})
	rig.answer("ghs_acme", "/repos/acme/widgets/pulls/1", "outbox")

	lines := rig.lines()
	var got []string
	for _, line := range lines {
		got = append(got, line.CoreReset+" before_reset="+strconv.FormatBool(line.BeforeReset)+" used="+strconv.Itoa(line.CoreUsed))
	}
	want := []string{
		rfc3339(reset) + " before_reset=false used=40",
		rfc3339(reset) + " before_reset=true used=50",
		rfc3339(next) + " before_reset=true used=3",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the readings are %q, want %q: one before-reset line for each reset, at the first reply in its last minute", got, want)
	}
	rig.checkNoRequestOfItsOwn()
}

func TestAnInstallationWithNoReplyHasNoReadingLine(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	rig := newReplyRig(t, start)
	rig.server.set(Core, replyAnswer{used: 9, limit: 5000, reset: start.Add(time.Hour)})
	for minute := range 61 {
		rig.at(time.Duration(minute)*time.Minute, start)
		if minute%20 == 0 {
			rig.answer("ghs_acme", "/repos/acme/widgets/pulls/1", "outbox")
		}
	}
	for _, line := range rig.lines() {
		if line.Installation != "101" {
			t.Errorf("a reading names installation %s, which answered nothing: %+v", line.Installation, line)
		}
	}
	if len(rig.lines()) == 0 {
		t.Fatal("the control installation 101 has no reading line either")
	}
	rig.checkNoRequestOfItsOwn()
}

func TestAResourceWithNoRecentReplyIsUnknownInALine(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	reset := start.Add(40 * time.Minute)
	rig := newReplyRig(t, start)
	rig.server.set(GraphQL, replyAnswer{used: 300, limit: 5000, reset: reset})
	rig.server.set(Core, replyAnswer{used: 7, limit: 5000, reset: reset})
	rig.answer("ghs_acme", "/graphql", "merge_window")
	rig.answer("ghs_acme", "/repos/acme/widgets/pulls/1", "outbox")
	rig.at(11*time.Minute, start)
	rig.server.set(Core, replyAnswer{used: 8, limit: 5000, reset: reset})
	rig.answer("ghs_acme", "/repos/acme/widgets/pulls/1", "outbox")

	lines := rig.lines()
	if len(lines) != 2 {
		t.Fatalf("got %d reading lines, want 2: %+v", len(lines), lines)
	}
	if first := lines[0]; first.GraphQLUsed != 300 || first.GraphQLLimit != 5000 || first.GraphQLReset != rfc3339(reset) {
		t.Errorf("the first line names GraphQL %d/%d under %s, want the fresh reply's 300/5000 under %s", first.GraphQLUsed, first.GraphQLLimit, first.GraphQLReset, rfc3339(reset))
	}
	if second := lines[1]; second.GraphQLLimit != 0 || second.GraphQLUsed != 0 || second.CoreUsed != 8 {
		t.Errorf("eleven minutes after the last GraphQL reply the line names GraphQL %d/%d and core %d, want GraphQL unknown (limit 0) and core 8",
			second.GraphQLUsed, second.GraphQLLimit, second.CoreUsed)
	}
	rig.checkNoRequestOfItsOwn()
}

// A count is taken for a counter's last minute only from a reply in that minute: a line that a
// GraphQL reply writes in its last minute names core unknown where core's last reply came before
// core's own last minute.
func TestALastMinuteCountComesOnlyFromALastMinuteReply(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	reset := start.Add(10 * time.Minute)
	rig := newReplyRig(t, start)
	rig.server.set(Core, replyAnswer{used: 70, limit: 5000, reset: reset})
	rig.at(5*time.Minute, start)
	rig.answer("ghs_acme", "/repos/acme/widgets/pulls/1", "outbox")
	rig.now = reset.Add(-30 * time.Second)
	rig.server.set(GraphQL, replyAnswer{used: 400, limit: 5000, reset: reset.Add(time.Second)})
	rig.answer("ghs_acme", "/graphql", "merge_window")

	lines := rig.lines()
	if len(lines) != 2 {
		t.Fatalf("got %d reading lines, want 2: %+v", len(lines), lines)
	}
	last := lines[1]
	if !last.BeforeReset || last.GraphQLUsed != 400 || last.CoreLimit != 0 || last.CoreUsed != 0 {
		t.Errorf("the last-minute line is before_reset=%t GraphQL %d core %d/%d, want before_reset, GraphQL 400 and core unknown (limit 0): core's reply came before its last minute",
			last.BeforeReset, last.GraphQLUsed, last.CoreUsed, last.CoreLimit)
	}
}

// Legion #16742's reuse of recent headers was dropped because it could hide an exhausted counter: a
// refusal's own headers name the exhausted count, and its line says so.
func TestAnExhaustedCounterShowsInItsReadingLine(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	reset := start.Add(20 * time.Minute)
	rig := newReplyRig(t, start)
	rig.server.set(Core, replyAnswer{used: 4990, limit: 5000, reset: reset})
	rig.answer("ghs_acme", "/repos/acme/widgets/pulls/1", "outbox")
	rig.at(12*time.Minute, start)
	rig.server.set(Core, replyAnswer{used: 5000, limit: 5000, reset: reset, status: http.StatusForbidden})
	rig.answer("ghs_acme", "/repos/acme/widgets/pulls/2", "outbox")

	lines := rig.lines()
	if len(lines) != 2 {
		t.Fatalf("got %d reading lines, want 2: %+v", len(lines), lines)
	}
	if last := lines[1]; last.CoreUsed != 5000 || last.CoreLimit != 5000 || last.Error != "" {
		t.Errorf("after GitHub refused a call at its limit the line names core %d/%d (error %q), want the exhausted 5000/5000", last.CoreUsed, last.CoreLimit, last.Error)
	}
	rig.checkNoRequestOfItsOwn()
}

func TestAnUnlistedInstallationIsNamedToTheProgramAndHasNoLineUntilListed(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	rig := newReplyRig(t, start)
	rig.server.set(Core, replyAnswer{used: 12, limit: 5000, reset: start.Add(time.Hour)})
	rig.answer("ghs_initech", "/repos/initech/tps/pulls/1", "outbox")
	rig.answer("ghs_initech", "/repos/initech/tps/pulls/1", "outbox")
	if lines := rig.lines(); len(lines) != 0 {
		t.Errorf("an installation the list does not name has reading lines %+v, want none", lines)
	}
	rig.mu.Lock()
	unlisted := slices.Clone(rig.unlisted)
	rig.listed["103"] = ReadingIdentity{AppID: "4242", AppSlug: "example-app", Owner: "initech", Installations: 3}
	rig.mu.Unlock()
	if want := []string{"103", "103"}; !slices.Equal(unlisted, want) {
		t.Errorf("the program was told of unlisted installations %v, want %v: one for each reply", unlisted, want)
	}
	rig.answer("ghs_initech", "/repos/initech/tps/pulls/1", "outbox")
	if lines := rig.lines(); len(lines) != 1 || lines[0].Owner != "initech" || lines[0].CoreUsed != 12 {
		t.Errorf("once listed, the installation's next reply wrote %+v, want one reading line of initech with core used 12", lines)
	}
	rig.checkNoRequestOfItsOwn()
}

// Answers that name no installation's budget feed no reading: a call signed with an App's key, a
// token the counter holds no installation of, a 304 and GET /rate_limit.
func TestAnswersOfNoInstallationBudgetFeedNoReading(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	rig := newReplyRig(t, start)
	rig.server.set(Core, replyAnswer{used: 12, limit: 5000, reset: start.Add(time.Hour)})
	rig.answer("ghs_unknown", "/repos/acme/widgets/pulls/1", "outbox")
	rig.answer("ghs_acme", "/rate_limit", "outbox")
	callIn(t, rig.client, WithApp(WithCaller(t.Context(), "outbox"), "4242"), rig.server.url+"/app/installations", "Bearer app-jwt")
	rig.server.set(Core, replyAnswer{used: 12, limit: 5000, reset: start.Add(time.Hour), status: http.StatusNotModified})
	rig.answer("ghs_acme", "/repos/acme/widgets/pulls/1", "outbox")
	if lines := rig.lines(); len(lines) != 0 {
		t.Errorf("answers of no installation's budget wrote reading lines %+v, want none", lines)
	}
	rig.server.set(Core, replyAnswer{used: 12, limit: 5000, reset: start.Add(time.Hour)})
	rig.answer("ghs_acme", "/repos/acme/widgets/pulls/1", "outbox")
	if lines := rig.lines(); len(lines) != 1 {
		t.Errorf("the control reply under installation 101 wrote %d lines, want 1", len(lines))
	}
}

// GitHub can run two core counters for one installation, each with its own reset: on 2 January
// installation 170684165 was refused at 15,000 on a counter resetting at 07:40:12 while another
// counter of the same credential stood at 3,741 remaining until 07:50:24. Replies on the two
// interleave here. Each reading line names the held window's count with that window's reset, a
// before-reset line comes only from a reply on that window within its last minute, and a reply on
// the other counter writes a github_rate_conflict line with its own answer, at most one every
// Interval. Keyed by installation and resource alone, B's replies would stand for A's count (a
// before-reset line of A's 14,990 from B's reply), or B would take A's window (no conflict line).
func TestTwoCoreCountersOfOneInstallationKeepTheirOwnReadings(t *testing.T) {
	t.Parallel()
	start := time.Date(2027, 1, 2, 7, 30, 0, 0, time.UTC)
	resetA, resetB := start.Add(10*time.Minute+12*time.Second), start.Add(20*time.Minute+24*time.Second)
	rig := newReplyRig(t, start)
	reply := func(at time.Time, used int, reset time.Time) {
		rig.now = at
		rig.server.set(Core, replyAnswer{used: used, limit: 15000, reset: reset})
		rig.answer("ghs_acme", "/repos/acme/widgets/pulls/1", "outbox")
	}
	reply(start, 14990, resetA)                                  // A: the first line
	reply(start.Add(time.Minute), 11259, resetB)                 // B: a conflict line
	reply(start.Add(5*time.Minute), 11300, resetB)               // B: within the Interval of the last conflict line
	reply(resetA.Add(-50*time.Second), 11350, resetB)            // B, in A's last minute: no line of A
	reply(resetA.Add(-40*time.Second), 15000, resetA)            // A, in its last minute: A's before-reset line
	reply(resetA.Add(30*time.Second), 11400, resetB)             // B, after A's reset: B's window
	reply(resetB.Add(-30*time.Second), 7, resetA.Add(time.Hour)) // A's next window while B's holds: a conflict line
	reply(resetB.Add(-20*time.Second), 11500, resetB)            // B, in its last minute: B's before-reset line

	var got []string
	for _, line := range rig.lines() {
		got = append(got, line.CoreReset+" used="+strconv.Itoa(line.CoreUsed)+" before_reset="+strconv.FormatBool(line.BeforeReset))
	}
	want := []string{
		rfc3339(resetA) + " used=14990 before_reset=false",
		rfc3339(resetA) + " used=15000 before_reset=true",
		rfc3339(resetB) + " used=11500 before_reset=true",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the readings are %q, want %q: each line names its own window's count and reset", got, want)
	}
	var conflicts []string
	for raw := range strings.SplitSeq(strings.TrimSpace(rig.logs.String()), "\n") {
		var line map[string]any
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatalf("log line %q is no JSON: %v", raw, err)
		}
		if line["msg"] == ConflictMsg {
			conflicts = append(conflicts, fmt.Sprintf("%v %v used=%v reset=%v", line["installation_id"], line["counter"], line["core_used"], line["core_reset"]))
		}
	}
	wantConflicts := []string{
		"101 core used=11259 reset=" + rfc3339(resetB),
		"101 core used=7 reset=" + rfc3339(resetA.Add(time.Hour)),
	}
	if !slices.Equal(conflicts, wantConflicts) {
		t.Errorf("the conflict lines are %q, want %q: one for each other counter's reply, at most one every Interval", conflicts, wantConflicts)
	}
	rig.checkNoRequestOfItsOwn()
}
