package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

// statusRig is the commit status recovery pass's world in a test: a GitHub stand-in that answers
// the App's installation lookup and its token mint, both naming Commit statuses at read, and each
// commit's combined status from the answer the test sets for it, and that records every request it
// takes; the CI store on a NATS server of its own, which the pass's writer binds as the server's
// does (cistore.OpenWriter); and the pass's clock, which the test moves.
type statusRig struct {
	t      *testing.T
	github *githubapp.Client
	conn   *natsgo.Conn
	store  natsgo.KeyValue

	mu       sync.Mutex
	requests []string
	answers  map[string]statusAnswer
	stamped  []statusHead
	now      time.Time
}

// statusAnswer is GitHub's status and body for one commit's combined status.
type statusAnswer struct {
	status int
	body   string
}

// statusInstallation is GitHub's installation of the App on acme/widgets, granting Commit statuses
// at read beside the other reads an installation token asks for.
const statusInstallation = `{"id":1,"app_slug":"ci-statuses","account":{"login":"acme"},` +
	`"permissions":{"checks":"read","contents":"read","metadata":"read","pull_requests":"read","statuses":"read"}}`

// statusEvidencePath is the path of a request no pass of the commit status recovery sends: a
// commit's check runs or check suites, and any GitHub Actions read, a workflow run's among them.
var statusEvidencePath = regexp.MustCompile(`^/repos/[^/]+/[^/]+/(commits/[^/]+/(check-runs|check-suites)|actions/)`)

func newStatusRig(t *testing.T) *statusRig {
	t.Helper()
	rig := &statusRig{t: t, answers: map[string]statusAnswer{}, now: time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)}
	base := githubtest.Server(t, githubtest.Spec{Handle: rig.serve})
	_, pemText := githubapptest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.ci-statuses", PEM: pemText}, base)
	if err != nil || client == nil {
		t.Fatalf("build the App client: %v, %v", client, err)
	}
	rig.github = client
	_, natsURL := testnats.Start(t)
	rig.conn = testnats.Connect(t, natsURL)
	t.Cleanup(rig.conn.Close)
	rig.store = testnats.CreateKeyValueOn(t, rig.conn, &natsgo.KeyValueConfig{Bucket: cievidence.BucketName})
	return rig
}

// serve answers r as GitHub would, and records it.
func (rig *statusRig) serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	rig.mu.Lock()
	rig.requests = append(rig.requests, r.Method+" "+path)
	answer, answered := rig.answers[strings.TrimSuffix(strings.TrimPrefix(path, "/repos/acme/widgets/commits/"), "/status")]
	rig.mu.Unlock()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	switch {
	case r.Method == http.MethodGet && (path == "/repos/acme/widgets/installation" || path == "/app/installations/1"):
		_, _ = fmt.Fprint(w, statusInstallation)
	case r.Method == http.MethodPost && path == "/app/installations/1/access_tokens":
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_ci_statuses","expires_at":%q,"permissions":{"checks":"read","contents":"read","metadata":"read","pull_requests":"read","statuses":"read"}}`,
			time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/status") && answered:
		w.WriteHeader(answer.status)
		_, _ = fmt.Fprint(w, answer.body)
	default:
		rig.t.Errorf("unexpected GitHub request %s %s", r.Method, path)
		w.WriteHeader(http.StatusNotFound)
	}
}

// answer sets GitHub's answer for the combined status of sha.
func (rig *statusRig) answer(sha string, answer statusAnswer) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.answers[sha] = answer
}

// statuses is GitHub's combined status of acme/widgets at sha, listing statuses, each a
// context and its state.
func statuses(sha string, contextStates ...string) statusAnswer {
	var listed []map[string]any
	for i := 0; i+1 < len(contextStates); i += 2 {
		listed = append(listed, map[string]any{
			"id": i + 1, "context": contextStates[i], "state": contextStates[i+1],
			"created_at": "2026-12-15T08:00:00Z", "target_url": "https://ci.example.com/" + strconv.Itoa(i+1), "description": "done",
		})
	}
	body, err := json.Marshal(map[string]any{"state": "success", "sha": sha, "total_count": len(listed), "statuses": listed,
		"repository": map[string]any{"full_name": "acme/widgets"}})
	if err != nil {
		panic(err)
	}
	return statusAnswer{status: http.StatusOK, body: string(body)}
}

func (rig *statusRig) clock() time.Time {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return rig.now
}

func (rig *statusRig) advance(d time.Duration) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.now = rig.now.Add(d)
}

func (rig *statusRig) sent() []string {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return slices.Clone(rig.requests)
}

// recovery is the pass over heads, as the server builds it but for its read of the heads, which
// answers each of heads the pass's plan does not leave out to wait.
func (rig *statusRig) recovery(heads ...statusHead) *statusRecovery {
	return rig.recoveryOf(func() []statusHead { return heads })
}

// recoveryOf is recovery over the heads open answers at each pass.
func (rig *statusRig) recoveryOf(open func() []statusHead) *statusRecovery {
	return &statusRecovery{
		github: rig.github,
		open: func() (statusRecorder, error) {
			js, err := rig.conn.JetStream()
			if err != nil {
				return nil, err
			}
			writer, err := cistore.OpenWriter(rig.conn, js, logging.New("ci-statuses-test"), nil)
			if err != nil {
				return nil, err
			}
			return writer, nil
		},
		heads: func(_ context.Context, plan statusPlan) ([]statusHead, error) {
			return slices.DeleteFunc(slices.Clone(open()), func(head statusHead) bool {
				return slices.Contains(plan.waiting, head) || slices.Contains(rig.stampedHeads(), head)
			}), nil
		},
		stamp: func(_ context.Context, head statusHead) error {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			rig.stamped = append(rig.stamped, head)
			return nil
		},
		now: rig.clock,
	}
}

func (rig *statusRig) stampedHeads() []statusHead {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return slices.Clone(rig.stamped)
}

// A head whose CI record carries it on by itself, here one that overflowed, is stamped with no
// GitHub read: the pass sends no status read for it, writes nothing, and counts it carried and not
// compared, so the pass is not clean. A head with no record is read and not stamped, since a
// record of statuses alone carries nothing, and is read again once due. The mutation that reads a
// carried head anyway fails here on the status request it sends.
func TestTheStatusPassStampsAHeadWhoseRecordCarriesItWithNoGitHubRead(t *testing.T) {
	t.Parallel()
	rig := newStatusRig(t)
	carried := statusHead{repo: "acme/widgets", number: 11, sha: strings.Repeat("e", 40)}
	bare := statusHead{repo: "acme/widgets", number: 12, sha: strings.Repeat("f", 40)}
	record, err := json.Marshal(cistore.State{Owner: "acme", Repo: "widgets", Number: "11", SHA: carried.sha, Overflowed: true})
	if err != nil {
		t.Fatalf("encode the carried record: %v", err)
	}
	if _, err := rig.store.Put(cistore.Key("acme", "widgets", "11", carried.sha), record); err != nil {
		t.Fatalf("store the carried record: %v", err)
	}
	rig.answer(bare.sha, statuses(bare.sha, "ci/build", "success"))
	fields, _ := rig.pass(t, rig.recovery(carried, bare))
	requireFields(t, "the pass", fields, map[string]string{
		"heads": "2", "heads_carried": "1", "heads_compared": "1", "statuses_compared": "1", "recovered_statuses_new": "1", "failed_reads": "0",
	})
	if stamped := rig.stampedHeads(); !slices.Equal(stamped, []statusHead{carried}) {
		t.Errorf("the pass stamped %+v, want the carried head alone", stamped)
	}
	for _, request := range rig.sent() {
		if strings.Contains(request, carried.sha) {
			t.Errorf("the pass sent GitHub %s for a head whose record carries it", request)
		}
	}
	if state := rig.record(t, carried); len(state.Statuses) != 0 {
		t.Errorf("the pass wrote statuses %v into the carried head's record", state.Statuses)
	}
}

// passLineFields matches one key=value field of a text log line, a quoted value whole.
var passLineFields = regexp.MustCompile(`(\w+)=("(?:[^"\\]|\\.)*"|\S+)`)

// pass runs one pass of recovery and answers the fields of its one INFO line, the counted line,
// and how many requests GitHub took while it ran. A pass that logs that line other than once
// fails t.
func (rig *statusRig) pass(t *testing.T, recovery *statusRecovery) (map[string]string, int) {
	t.Helper()
	var logs bytes.Buffer
	recovery.logger = slog.New(slog.NewTextHandler(&logs, nil))
	before := len(rig.sent())
	recovery.pass(t.Context())
	sent := len(rig.sent()) - before
	var lines []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, `msg="`+statusPassLine+`"`) {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("the pass logged %d lines %q, want one:\n%s", len(lines), statusPassLine, logs.String())
	}
	fields := map[string]string{}
	for _, field := range passLineFields.FindAllStringSubmatch(lines[0], -1) {
		fields[field[1]] = field[2]
	}
	return fields, sent
}

// requireFields requires each field of want in the pass line fields, naming what the pass was.
func requireFields(t *testing.T, what string, fields map[string]string, want map[string]string) {
	t.Helper()
	for key, value := range want {
		if fields[key] != value {
			t.Errorf("%s logged %s=%q, want %q: %v", what, key, fields[key], value, fields)
		}
	}
}

// record is the CI store's record of head as the pass keys it, under GitHub's own name of its
// repository, acme/widgets.
func (rig *statusRig) record(t *testing.T, head statusHead) cistore.State {
	t.Helper()
	entry, err := rig.store.Get(cistore.Key("acme", "widgets", strconv.Itoa(head.number), head.sha))
	if err != nil {
		t.Fatalf("read the record of %s#%d at %s: %v", head.repo, head.number, head.sha, err)
	}
	var state cistore.State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		t.Fatalf("decode the record of %s#%d: %v", head.repo, head.number, err)
	}
	return state
}

// A head with two commit statuses: the first pass reads them from GitHub with the head's own
// installation token and records both through the CI store's writer, and its line counts the head
// read whole, the two statuses compared and both new, no failed read, and as many GitHub calls as
// GitHub took while it ran, the installation lookup and the token mint among them. The record then
// holds both statuses and no check run or check suite. Once the head is due again, a second pass
// reads it again and finds nothing new: recovered_statuses_new=0, and the pass counts as clean.
// Neither pass sends GitHub a request of a commit's check runs or check suites, or of GitHub
// Actions. The mutation that drops the status write fails here naming each status the record
// lacks.
func TestTheStatusPassRecordsEachCommitStatusOnceAndReadsNothingElse(t *testing.T) {
	t.Parallel()
	rig := newStatusRig(t)
	head := statusHead{repo: "acme/widgets", number: 7, sha: strings.Repeat("a", 40)}
	rig.answer(head.sha, statuses(head.sha, "ci/build", "success", "ci/lint", "failure"))
	recovery := rig.recovery(head)

	first, sent := rig.pass(t, recovery)
	requireFields(t, "the first pass", first, map[string]string{
		"heads": "1", "heads_compared": "1", "statuses_compared": "2", "recovered_statuses_new": "2",
		"failed_reads": "0", "heads_given_up": "0", "heads_without_statuses": "0", "rate_limited": "false",
		"github_calls": strconv.Itoa(sent), "clean": "false",
	})
	if sent < 3 {
		t.Errorf("GitHub took %d requests in the first pass, want the installation lookup, the token mint and the status page at least", sent)
	}
	state := rig.record(t, head)
	for _, name := range []string{"ci/build", "ci/lint"} {
		if _, held := state.Statuses[name]; !held {
			t.Errorf("after the first pass the record of %s#%d holds no commit status %s: %+v", head.repo, head.number, name, state.Statuses)
		}
	}
	if len(state.Checks) != 0 || len(state.Suites) != 0 {
		t.Errorf("the pass wrote check runs %v and check suites %v, want a record of commit statuses alone", state.Checks, state.Suites)
	}

	rig.advance(ciStatusesReadBackoff.Ceiling(1) + time.Minute)
	second, sent := rig.pass(t, recovery)
	requireFields(t, "the second pass", second, map[string]string{
		"heads": "1", "heads_compared": "1", "statuses_compared": "2", "recovered_statuses_new": "0",
		"failed_reads": "0", "github_calls": strconv.Itoa(sent), "clean": "true",
	})
	if sent == 0 {
		t.Errorf("GitHub took no request in the second pass, want the head's status page")
	}
	for _, request := range rig.sent() {
		if path := strings.SplitN(request, " ", 2)[1]; statusEvidencePath.MatchString(path) {
			t.Errorf("the pass sent GitHub %s, a request no commit status recovery sends", request)
		}
	}
}

// A pass counts as clean only when it compared at least one head and one status, no read or write
// failed and nothing it compared was new. A pass that read no head, and one whose one head holds
// no commit status, compared no status, so neither is clean; a pass with one failed read is not
// clean though the other head it read compared statuses and found nothing new; and a pass that
// compared statuses and found nothing new is. Each row runs a recovery of its own, which has read
// none of the heads, so it reads each head it is given. The mutation that makes the rule ignore the
// compared counts fails the first row.
func TestTheStatusPassCountsAsCleanOnlyWhenItComparedStatusesWithNoFailure(t *testing.T) {
	t.Parallel()
	rig := newStatusRig(t)
	seen := statusHead{repo: "acme/widgets", number: 7, sha: strings.Repeat("b", 40)}
	bare := statusHead{repo: "acme/widgets", number: 8, sha: strings.Repeat("c", 40)}
	broken := statusHead{repo: "acme/widgets", number: 9, sha: strings.Repeat("d", 40)}
	rig.answer(seen.sha, statuses(seen.sha, "ci/build", "success", "ci/lint", "success"))
	rig.answer(bare.sha, statuses(bare.sha))
	rig.answer(broken.sha, statusAnswer{status: http.StatusInternalServerError, body: `{"message":"Server Error"}`})
	// The first read of seen records its two statuses, so a later read of it finds nothing new.
	if fields, _ := rig.pass(t, rig.recovery(seen)); fields["recovered_statuses_new"] != "2" {
		t.Fatalf("the read that records seen's statuses logged %v, want recovered_statuses_new=2", fields)
	}

	for _, row := range []struct {
		name  string
		heads []statusHead
		want  map[string]string
	}{
		{"a pass with no open head", nil,
			map[string]string{"heads": "0", "heads_compared": "0", "statuses_compared": "0", "failed_reads": "0", "clean": "false"}},
		{"a pass whose one head holds no commit status", []statusHead{bare},
			map[string]string{"heads": "1", "heads_compared": "1", "statuses_compared": "0", "failed_reads": "0", "clean": "false"}},
		{"a pass with one failed read", []statusHead{seen, broken},
			map[string]string{"heads": "2", "heads_compared": "1", "statuses_compared": "2", "recovered_statuses_new": "0", "failed_reads": "1", "clean": "false"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			fields, _ := rig.pass(t, rig.recovery(row.heads...))
			requireFields(t, row.name, fields, row.want)
		})
	}
	t.Run("a pass that compared statuses and found nothing new", func(t *testing.T) {
		fields, _ := rig.pass(t, rig.recovery(seen))
		requireFields(t, "the pass", fields, map[string]string{
			"heads": "1", "heads_compared": "1", "statuses_compared": "2", "recovered_statuses_new": "0", "failed_reads": "0", "clean": "true",
		})
	})
}

// The pass's read of the heads (pullRequestHeads) takes the open heads Dispatch stores whose event
// is at least the grace old, and leaves out a closed or merged pull request, a head with no
// commit, a head whose event is newer than the grace, a head a pass stamped at its commit
// (ci_read_sha) and a head the plan waits on. It takes first the heads the pass has not read, the
// newest event first, then the heads due again, the one read longest ago first, and at most the
// plan's limit. The pass's stamp (stampStatusHead) leaves the head out of the next read.
func TestTheStatusPassReadsTheOpenHeadsPastTheGraceInTurn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sha := func(c string) string { return strings.Repeat(c, 40) }
	for _, row := range []struct {
		number      int
		sha, state  string
		eventMinute int
	}{
		{1, sha("1"), "open", 60},
		{2, sha("2"), "open", 30},
		{3, sha("3"), "open", 1},
		{4, sha("4"), "closed", 60},
		{5, sha("5"), "merged", 60},
		{6, "", "open", 60},
		{7, sha("7"), "open", 90},
		{8, sha("8"), "open", 120},
		{9, sha("9"), "open", 60},
	} {
		if _, err := database.Pool.Exec(t.Context(), `insert into pull_request_heads (repo, number, head_sha, state, event_at)
			values ('acme/widgets', $1, $2, $3, now() - make_interval(mins => $4))`, row.number, row.sha, row.state, row.eventMinute); err != nil {
			t.Fatalf("store head %d: %v", row.number, err)
		}
	}
	if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set ci_read_sha = head_sha where number = 9`); err != nil {
		t.Fatalf("stamp head 9: %v", err)
	}
	head := func(number int, c string) statusHead {
		return statusHead{repo: "acme/widgets", number: number, sha: sha(c)}
	}
	read := pullRequestHeads(database.Pool)
	readAt := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	got, err := read(t.Context(), statusPlan{
		grace:   ciStatusesGrace,
		limit:   10,
		waiting: []statusHead{head(2, "2")},
		due:     []statusHead{head(8, "8"), head(7, "7")},
		readAt:  []time.Time{readAt.Add(time.Minute), readAt},
	})
	if err != nil {
		t.Fatalf("read the heads: %v", err)
	}
	want := []statusHead{head(1, "1"), head(7, "7"), head(8, "8")}
	if !slices.Equal(got, want) {
		t.Errorf("the heads read = %+v, want %+v: head 1 not read yet, then 7 read before 8; 2 waits, 3 is inside the grace, 4 and 5 are not open, 6 names no commit, 9 is stamped", got, want)
	}
	got, err = read(t.Context(), statusPlan{grace: ciStatusesGrace, limit: 2})
	if err != nil {
		t.Fatalf("read the heads again: %v", err)
	}
	if want := []statusHead{head(2, "2"), head(1, "1")}; !slices.Equal(got, want) {
		t.Errorf("the heads read with none read before and a limit of 2 = %+v, want the two newest events %+v", got, want)
	}
	if err := stampStatusHead(database.Pool)(t.Context(), head(1, "1")); err != nil {
		t.Fatalf("stamp head 1: %v", err)
	}
	got, err = read(t.Context(), statusPlan{grace: ciStatusesGrace, limit: 10})
	if err != nil {
		t.Fatalf("read the heads once 1 is stamped: %v", err)
	}
	if want := []statusHead{head(2, "2"), head(7, "7"), head(8, "8")}; !slices.Equal(got, want) {
		t.Errorf("the heads read once the pass stamped head 1 = %+v, want %+v", got, want)
	}
}

// statusPassReading is one pass's INFO line as the pass's removal reads it: the moment the pass ran,
// which a deployment's log stamps on the line, and the line's fields.
type statusPassReading struct {
	at     time.Time
	fields map[string]string
}

// statusWindowDays is how many days of passes the pass's removal reads.
const statusWindowDays = 7

// statusRemovalExit reads the passes of the statusWindowDays days from start as the removal rule
// of cistatuses.go's header does, from their lines' fields alone, and answers the exit the window
// meets: "statuses unchanged" where every pass logs failed_reads=0 and recovered_statuses_new=0 and
// the window's heads_compared and statuses_compared add up above zero, "no status" where every pass
// logs failed_reads=0 and statuses_compared=0 and each day holds a pass that logs
// clean_no_status=true, and "" where it meets neither. The first exit's terms that no line holds,
// the App subscribed to `status` events and the heads with commit statuses alone answering from
// them, are the operator's to read.
func statusRemovalExit(t *testing.T, start time.Time, passes []statusPassReading) string {
	t.Helper()
	number := func(fields map[string]string, key string) int {
		t.Helper()
		value, err := strconv.Atoi(fields[key])
		if err != nil {
			t.Fatalf("the pass line's %s=%q is no number: %v", key, fields[key], err)
		}
		return value
	}
	end := start.Add(statusWindowDays * 24 * time.Hour)
	unchanged, noStatus := true, true
	heads, statuses := 0, 0
	var cleanDays [statusWindowDays]bool
	for _, pass := range passes {
		if pass.at.Before(start) || !pass.at.Before(end) {
			continue
		}
		failed := number(pass.fields, "failed_reads")
		unchanged = unchanged && failed == 0 && number(pass.fields, "recovered_statuses_new") == 0
		noStatus = noStatus && failed == 0 && number(pass.fields, "statuses_compared") == 0
		heads += number(pass.fields, "heads_compared")
		statuses += number(pass.fields, "statuses_compared")
		if pass.fields["clean_no_status"] == "true" {
			cleanDays[pass.at.Sub(start)/(24*time.Hour)] = true
		}
	}
	switch {
	case unchanged && heads > 0 && statuses > 0:
		return "statuses unchanged"
	case noStatus && !slices.Contains(cleanDays[:], false):
		return "no status"
	}
	return ""
}

// The pass's removal reads seven days of its lines, a pass a day here, and each exit is decided by
// fields the lines log. statuses_compared counts the statuses of GitHub's combined status of each
// head the pass read, never those the head's record already held.
//
//   - A head whose one status a pass before the window recorded: every pass compares it and finds
//     nothing new, so the window meets the first exit. Counting every write as new fails it.
//   - A head GitHub holds no status of: every pass compares it, compares no status and logs
//     clean_no_status=true, so the window meets the second. A clean_no_status that also asks for a
//     status compared fails it.
//   - The same head beside one whose read fails on day 3: that pass logs failed_reads=1 and
//     clean_no_status=false, so the window meets neither exit. A failed read left uncounted fails
//     it.
//   - The same head, but on day 3 the pass takes up only a head whose record carries it, which it
//     stamps with no read: that day logs heads_compared=0, so the window meets neither exit. A
//     carried head counted as compared fails it.
//   - The same head beside, on day 3, a head whose combined status holds a status and whose record
//     holds none: that pass logs statuses_compared=1, so the window meets neither exit. A count of
//     the statuses the record already held fails it.
func TestAWindowOfStatusPassLinesMeetsTheRemovalExitItsFieldsShow(t *testing.T) {
	t.Parallel()
	head := func(number int, c string) statusHead {
		return statusHead{repo: "acme/widgets", number: number, sha: strings.Repeat(c, 40)}
	}
	recorded, bare, flaky, carried, fresh := head(21, "1"), head(22, "2"), head(23, "3"), head(24, "4"), head(25, "5")
	for _, row := range []struct {
		name string
		// before is the heads a pass before the window takes up.
		before []statusHead
		// day sets what GitHub answers on day i of the window and answers the heads its pass takes
		// up.
		day func(rig *statusRig, i int) []statusHead
		// third is what the pass of day 3 logs.
		third map[string]string
		want  string
	}{
		{
			name:   "a status a pass before recorded",
			before: []statusHead{recorded},
			day:    func(*statusRig, int) []statusHead { return []statusHead{recorded} },
			third:  map[string]string{"heads_compared": "1", "statuses_compared": "1", "recovered_statuses_new": "0", "clean": "true", "clean_no_status": "false"},
			want:   "statuses unchanged",
		},
		{
			name:  "no status on any head",
			day:   func(*statusRig, int) []statusHead { return []statusHead{bare} },
			third: map[string]string{"heads_compared": "1", "statuses_compared": "0", "failed_reads": "0", "clean": "false", "clean_no_status": "true"},
			want:  "no status",
		},
		{
			name: "a failed read on day 3",
			day: func(rig *statusRig, i int) []statusHead {
				if i == 3 {
					rig.answer(flaky.sha, statusAnswer{status: http.StatusInternalServerError, body: `{"message":"Server Error"}`})
				} else {
					rig.answer(flaky.sha, statuses(flaky.sha))
				}
				return []statusHead{bare, flaky}
			},
			third: map[string]string{"heads_compared": "1", "failed_reads": "1", "clean_no_status": "false"},
		},
		{
			name: "no head compared on day 3",
			day: func(_ *statusRig, i int) []statusHead {
				if i == 3 {
					return []statusHead{carried}
				}
				return []statusHead{bare}
			},
			third: map[string]string{"heads": "1", "heads_carried": "1", "heads_compared": "0", "failed_reads": "0", "clean_no_status": "false"},
		},
		{
			name: "a status GitHub holds and the record does not, on day 3",
			day: func(_ *statusRig, i int) []statusHead {
				if i == 3 {
					return []statusHead{bare, fresh}
				}
				return []statusHead{bare}
			},
			third: map[string]string{"heads_compared": "2", "statuses_compared": "1", "recovered_statuses_new": "1", "clean_no_status": "false"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStatusRig(t)
			rig.answer(recorded.sha, statuses(recorded.sha, "ci/build", "success"))
			rig.answer(bare.sha, statuses(bare.sha))
			rig.answer(fresh.sha, statuses(fresh.sha, "ci/build", "success"))
			record, err := json.Marshal(cistore.State{Owner: "acme", Repo: "widgets", Number: strconv.Itoa(carried.number), SHA: carried.sha, Overflowed: true})
			if err != nil {
				t.Fatalf("encode the carried record: %v", err)
			}
			if _, err := rig.store.Put(cistore.Key("acme", "widgets", strconv.Itoa(carried.number), carried.sha), record); err != nil {
				t.Fatalf("store the carried record: %v", err)
			}
			var open []statusHead
			recovery := rig.recoveryOf(func() []statusHead { return open })
			var passes []statusPassReading
			if len(row.before) > 0 {
				open = row.before
				fields, _ := rig.pass(t, recovery)
				passes = append(passes, statusPassReading{at: rig.clock(), fields: fields})
				rig.advance(24 * time.Hour)
			}
			start := rig.clock()
			for i := range statusWindowDays {
				open = row.day(rig, i)
				fields, _ := rig.pass(t, recovery)
				passes = append(passes, statusPassReading{at: rig.clock(), fields: fields})
				if i == 3 {
					requireFields(t, "the pass of day 3", fields, row.third)
				}
				rig.advance(24 * time.Hour)
			}
			if got := statusRemovalExit(t, start, passes); got != row.want {
				t.Errorf("the window's lines meet the exit %q, want %q: %v", got, row.want, passes)
			}
		})
	}
}

// A fork's pull request head stays open for eight days, the pass running every 5 minutes. The
// fork's check runs name no pull request, so the listener makes the head no record, and the
// record the pass's own status writes make carries nothing: no read ever stamps the head. The pass
// still reads its combined status only on its doubling wait, 10 minutes doubled to 6 hours: at 0,
// 10, 30, 70, 150, 310, 630, 990 and 1,350 minutes, 9 reads the first day, then 4 a day, never
// every pass. No pass logs a failed read, so the window of days 1 to 7 meets an exit: "no status"
// for a head GitHub holds no status of, and "statuses unchanged" for one whose status the first
// read recorded. A wait that ends at the read fails on the reads of the first day; a complete
// read of a head nothing carries counted as a failed one fails on the first pass.
func TestTheStatusPassReadsAForkHeadNothingCarriesOnItsDoublingWait(t *testing.T) {
	t.Parallel()
	fork := statusHead{repo: "acme/widgets", number: 31, sha: strings.Repeat("6", 40)}
	const passEvery, day = 5 * time.Minute, 24 * time.Hour
	for _, row := range []struct {
		name   string
		answer statusAnswer
		want   string
	}{
		{"a fork head GitHub holds no status of", statuses(fork.sha), "no status"},
		{"a fork head with one status", statuses(fork.sha, "ci/build", "success"), "statuses unchanged"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStatusRig(t)
			rig.answer(fork.sha, row.answer)
			recovery := rig.recovery(fork)
			start := rig.clock()
			read := "GET /repos/acme/widgets/commits/" + fork.sha + "/status"
			readsPerDay := make([]int, statusWindowDays+1)
			var passes []statusPassReading
			for at := time.Duration(0); at < time.Duration(len(readsPerDay))*day; at += passEvery {
				before := len(rig.sent())
				fields, _ := rig.pass(t, recovery)
				for _, request := range rig.sent()[before:] {
					if request == read {
						readsPerDay[at/day]++
					}
				}
				if fields["failed_reads"] != "0" {
					t.Fatalf("the pass at %s logged failed_reads=%s for a fork head it read whole: %v", at, fields["failed_reads"], fields)
				}
				passes = append(passes, statusPassReading{at: rig.clock(), fields: fields})
				rig.advance(passEvery)
			}
			if want := []int{9, 4, 4, 4, 4, 4, 4, 4}; !slices.Equal(readsPerDay, want) {
				t.Errorf("the pass read the fork head's statuses %v times a day, want %v: its doubling wait, never every pass", readsPerDay, want)
			}
			if got := statusRemovalExit(t, start.Add(day), passes); got != row.want {
				t.Errorf("the window of days 1 to 7 meets the exit %q, want %q", got, row.want)
			}
		})
	}
}
