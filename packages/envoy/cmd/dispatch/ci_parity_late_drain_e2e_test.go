//go:build e2e

package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	ciParityHourMessage       = "ci_parity_hour"
	ciParityIncompleteMessage = "ci_parity_incomplete"
	deregisteredMessage       = "dispatch: deregistered this server process"
	httpDrainEndedMessage     = "dispatch: settle documents with requests still in flight"
	// quickShutdownSlack is the fixed slack for real-process exit after quickHTTPDrain and the
	// failed probes in testCIParityAbandonedLateDrain.
	quickShutdownSlack = 250 * time.Millisecond
)

var ciParityHourOutcomes = []string{"match", "mismatch", "copy_behind", "head_absent", "incomplete", "unresolved", "copy_unreadable", "github_unreadable"}

// TestCIParityLogsAReadAfterTheInitialHTTPDrain preserves complete counts on a healthy stop
// and marks the unfinished interval unknown when shutdown abandons its HTTP drain.
func TestCIParityLogsAReadAfterTheInitialHTTPDrain(t *testing.T) {
	// Not parallel: the healthy held ask must finish inside the read's 10 s GitHub bound;
	// the abandoned row measures the real-process exit bound with quickShutdownSlack.
	t.Run("healthy drain", testCIParityHealthyLateDrain)
	t.Run("abandoned drain", testCIParityAbandonedLateDrain)
}

// One ordinary match and one held late match must produce one complete final hour line,
// after the late read's access line and before deregistration.
func testCIParityHealthyLateDrain(t *testing.T) {
	head := revisionHead(42)
	queued, running, completed := rebindRevisions(head)
	fixture := ciParityHeadOf(t, completed)
	rig := startRevisionsRig(t)
	rig.addDurable(t, cievidence.DispatchDurable, 0)
	github := newCIParityGitHub([]*ciParityHead{fixture})
	hold := holdCheckRuns(head)
	_, pem := githubapptest.Key(t)
	settings := maps.Clone(ciParityStill)
	settings["DISPATCH_APP_CLIENT_ID"] = "Iv1.ciparitylatedrain"
	settings["DISPATCH_APP_PEM_B64"] = pem
	settings["DISPATCH_GITHUB_API_BASE"] = githubtest.Server(t, githubtest.Spec{Handle: hold.handler(github.handler(t))})
	settings["DISPATCH_TEST_HTTP_DRAIN"] = quickHTTPDrain.String()
	// The stand-in's close, which githubtest registered just before, waits for every request it
	// serves: the held ask is let go before it, however the test ends.
	t.Cleanup(hold.release)
	rig.startDispatch(t, cievidence.DispatchDurable, settings)
	process := rig.process
	awaitStill(t, process)
	now := time.Now().UTC().Truncate(time.Second)
	issue := seedCIParity(t, process, rig.database, []*ciParityHead{fixture}, -1, now, now)[0]
	for _, revision := range []cievidence.Revision{queued, running, completed} {
		rig.publish(t, revision)
	}
	rig.awaitHeadAt(t, head, int64(completed.Seq))
	rig.awaitDurable(t, cievidence.DispatchDurable, "to acknowledge the completed revision", settled)

	results := "/api/v1/issues/" + issue + "/results"
	before := ciParityCounts(t, process)
	first := process.send(t, http.MethodGet, results, "", asUser(dispatchTestLogin))
	if first.status != http.StatusOK {
		t.Fatalf("the first read: GET %s answered %s, want 200", results, first)
	}
	counted := map[string]int64{}
	for outcome, count := range ciParityCounts(t, process) {
		if added := count - before[outcome]; added != 0 {
			counted[outcome] = added
		}
	}
	if !maps.Equal(counted, map[string]int64{"match": 1}) {
		t.Fatalf("the first read counted %v on envoy_dispatch_ci_parity_total, want one match: the copy and GitHub's stand-in hold %s's run %s completed alike",
			counted, head, revisionRunName)
	}

	hold.arm()
	late := make(chan lateRead, 1)
	go func() {
		answer, err := process.trySend(http.MethodGet, results, "", asUser(dispatchTestLogin))
		late <- lateRead{answer: answer, err: err}
	}()
	testwait.Until(t, "the late read's ask of GitHub's stand-in for the check runs of "+head.String()+", which the stand-in holds", func() (withOutput[string], bool) {
		select {
		case <-hold.arrived:
			return readWith("held", process.Output), true
		default:
		}
		select {
		case read := <-late:
			t.Fatalf("the late read answered (%s, error %v) before its ask of GitHub's stand-in for the check runs arrived", read.answer, read.err)
		default:
		}
		return readWith("not asked yet", process.Output), false
	})

	// shutdown calls waitIntakes only once waitBackground has returned, and waitIntakes ends by
	// closing the CI revisions reader's own NATS connection (startup_delivery.go, stopRevisions),
	// whose close internal/bus logs at INFO with the connection's name. So a close line past the
	// ones written before the signal shows that the background wait is over while GitHub's
	// stand-in still holds the late read: an hour line that wait logged is in the output by then.
	// The name can carry the binary's build after it, which slog then quotes, so the line is
	// matched by the name, not by a whole name= field.
	revisionsClosed := []string{`msg="envoy nats connection closed"`, "dispatch-ci-revisions"}
	closedBefore := len(process.logLines(revisionsClosed...))
	process.Terminate(t)
	process.WaitForOutput(t, `msg="`+httpDrainEndedMessage+`"`)
	testwait.Until(t, "the CI revisions reader's NATS connection to close after the background wait, with the late read's ask still held", func() (withOutput[[]string], bool) {
		closes := process.logLines(revisionsClosed...)
		if len(closes) > closedBefore {
			return readWith(closes, process.Output), true
		}
		select {
		case <-process.Exited:
			// Exited closes only once the output is whole, so this read is final.
			if closes = process.logLines(revisionsClosed...); len(closes) > closedBefore {
				return readWith(closes, process.Output), true
			}
			t.Fatalf("Dispatch exited (%s) before closing the CI revisions reader's NATS connection after the background wait:\n%s",
				process.Cmd.ProcessState, process.Output.String())
		default:
		}
		return readWith(closes, process.Output), false
	})
	select {
	case <-hold.abandoned:
		t.Fatal("Dispatch gave up on the late read's held ask of GitHub's stand-in before the CI revisions reader's connection closed after the background wait: " +
			"the steps from the ask to that close outlasted the read's own bound on its reads of GitHub (ciReadDeadline)")
	default:
	}
	select {
	case read := <-late:
		t.Fatalf("the late read answered (%s, error %v) before the test let its held ask of GitHub's stand-in go", read.answer, read.err)
	default:
	}
	if stop := readLateDrainLog(t, process.Output.String(), results); len(stop.hours) != 0 {
		t.Errorf("the held HTTP producer did not prevent an early %s line: %+v", ciParityHourMessage, stop.hours)
	}
	hold.release()
	read := testwait.Receive(t, "the late read's answer once its ask of GitHub's stand-in was let go", late)
	if read.err != nil {
		t.Fatalf("the late read: GET %s: %v", results, read.err)
	}
	if read.answer.status != http.StatusOK || !bytes.Equal(read.answer.body, first.body) {
		t.Errorf("the late read answered %s, want the first read's answer unchanged: %s", read.answer, first)
	}
	process.WaitExit(t, "SIGTERM")

	stop := readLateDrainLog(t, process.Output.String(), results)
	if len(stop.incomplete) != 0 {
		t.Errorf("a healthy drain logged %s: %+v", ciParityIncompleteMessage, stop.incomplete)
	}
	if len(stop.reads) != 2 {
		t.Fatalf("the process logged %d access lines of GET %s, want two, the first read's and the late read's", len(stop.reads), results)
	}
	lateAt := stop.reads[1]
	if len(stop.hours) != 1 {
		t.Fatalf("the process logged %d %s lines, want one, counting the first read's match and the late read's: %+v",
			len(stop.hours), ciParityHourMessage, stop.hours)
	}
	hour := stop.hours[0]
	if !maps.Equal(hour.counts, map[string]int64{"match": 2}) {
		t.Errorf("the %s line counted %v, want two matches, the first read's and the late read's, and no other outcome: %s",
			ciParityHourMessage, hour.counts, hour.line)
	}
	if hour.at < lateAt {
		t.Errorf("the %s line came before the late read's access line, so the stop logged it with that read still in flight: %s",
			ciParityHourMessage, hour.line)
	}
	if stop.deregistered < 0 {
		t.Errorf("the process logged no line %q", deregisteredMessage)
	} else if stop.deregistered < hour.at {
		t.Errorf("the process logged %q before its %s line, want the line first", deregisteredMessage, ciParityHourMessage)
	}
}

func testCIParityAbandonedLateDrain(t *testing.T) {
	database := storetest.Open(t)
	relay := startDatabaseRelay(t, database.Pool.Config().ConnString())
	head := revisionHead(43)
	_, _, completed := rebindRevisions(head)
	fixture := ciParityHeadOf(t, completed)
	github := newCIParityGitHub([]*ciParityHead{fixture})
	hold := holdCheckRuns(head)
	_, pem := githubapptest.Key(t)
	settings := maps.Clone(ciParityStill)
	settings["DISPATCH_APP_CLIENT_ID"] = "Iv1.ciparityabandoneddrain"
	settings["DISPATCH_APP_PEM_B64"] = pem
	settings["DISPATCH_GITHUB_API_BASE"] = githubtest.Server(t, githubtest.Spec{Handle: hold.handler(github.handler(t))})
	settings["DISPATCH_TEST_HTTP_DRAIN"] = quickHTTPDrain.String()
	settings["DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT"] = quickFillRelease.String()
	settings["DISPATCH_TEST_SHUTDOWN_PROBE_TIMEOUT"] = quickShutdownProbe.String()
	// Registered before the process cleanup, so even a failed row keeps GitHub held until
	// that cleanup has stopped the process, and releases it before the fake server closes.
	t.Cleanup(hold.release)
	started := time.Now().Truncate(time.Millisecond)
	// Empty NATSURL disables NATS, as in the original failed-database exit regression.
	// There is no revisions reader or intake finalizer to acknowledge or join in this row.
	process := startDispatchProcessWith(t, relay.url, dispatchOptions{Env: settings})
	process.waitHealthy(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})
	awaitStill(t, process)
	now := time.Now().UTC().Truncate(time.Second)
	issue := seedCIParity(t, process, database, []*ciParityHead{fixture}, -1, now, now)[0]
	results := "/api/v1/issues/" + issue + "/results"
	first := process.send(t, http.MethodGet, results, "", asUser(dispatchTestLogin))
	if first.status != http.StatusOK {
		t.Fatalf("the priming read: GET %s answered %s, want 200", results, first)
	}
	if counted := ciParityCounts(t, process); !maps.Equal(counted, map[string]int64{"head_absent": 1}) {
		t.Fatalf("the priming read counted %v, want one head_absent comparison", counted)
	}
	testwait.Until(t, "the priming comparison's head_absent row committed in the real database", func() (withOutput[[]ciParityRow], bool) {
		rows := ciParityRows(t, database)
		committed := len(rows) == 1 && rows[0].issue == issue && rows[0].check == "c1" &&
			rows[0].repo == strings.ToLower(head.Owner+"/"+head.Repo) && rows[0].head == head.SHA &&
			rows[0].field == "head_absent"
		return readWith(rows, process.Output), committed
	})
	process.awaitLog(t, "msg=ci_parity_mismatch", "issue="+issue, "field=head_absent")
	primed := time.Now()
	// Setup made documents. Close and settle them through the existing hook before freezing,
	// so document shutdown has no unrelated settlement budget to spend.
	process.call(t, http.MethodPost, "/api/v1/artifacts/_test/quiesce", "", http.StatusOK)

	hold.arm()
	late := make(chan lateRead, 1)
	go func() {
		answer, err := process.trySend(http.MethodGet, results, "", asUser(dispatchTestLogin))
		late <- lateRead{answer: answer, err: err}
	}()
	testwait.Until(t, "the abandoned read's check-runs request held at fake GitHub", func() (withOutput[string], bool) {
		select {
		case <-hold.arrived:
			return readWith("held", process.Output), true
		default:
		}
		select {
		case read := <-late:
			t.Fatalf("the late read answered (%s, error %v) before reaching the held check-runs request", read.answer, read.err)
		default:
		}
		return readWith("not asked yet", process.Output), false
	})
	relay.freeze()
	signalled := process.Terminate(t)
	process.WaitExit(t, "SIGTERM with GitHub held and the database unanswering")
	exited := time.Since(signalled)
	// This is exactly the original no-NATS failed-exit bound, with no extra allowance
	// for the held producer or any future parity recorder.
	probes := shutdownProbes(quickShutdownProbe)
	bound := quickHTTPDrain + silentProbes*(probes.probeTimeout+probes.pause) + quickShutdownSlack
	if exited > bound {
		t.Errorf("Dispatch exited %v after SIGTERM with GitHub held and the database unanswering, want within %v", exited, bound)
	}
	hold.release()
	testwait.Receive(t, "the abandoned HTTP client's end after process exit", late)

	output := process.Output.String()
	stop := readLateDrainLog(t, output, results)
	if len(stop.hours) != 0 {
		t.Errorf("the abandoned remainder logged %d %s lines, including any premature or flagged lower bound, want none: %+v",
			len(stop.hours), ciParityHourMessage, stop.hours)
	}
	if len(stop.reads) != 1 {
		t.Errorf("the abandoned interval logged %d results access lines, want only the committed priming read", len(stop.reads))
	}
	if stop.deregistered >= 0 {
		t.Error("the abandoned HTTP drain deregistered through the frozen database")
	}
	drainAt, silenceAt := -1, -1
	instance := ""
	for at, line := range strings.Split(output, "\n") {
		attributes := logAttributes(line)
		switch attributes["msg"] {
		case "dispatch: registered this server process":
			instance = attributes["instance"]
		case httpDrainEndedMessage:
			drainAt = at
		case "dispatch: exit with database connections still in use once the database stopped answering":
			silenceAt = at
			if attributes["level"] != "WARN" || attributes["failed_probes"] != strconv.Itoa(silentProbes) {
				t.Errorf("the existing database-silence diagnostic changed: %s", line)
			}
		}
	}
	if drainAt < 0 || silenceAt <= drainAt {
		t.Errorf("the abandoned stop lost its HTTP-drain/database-silence diagnostics or order: drain=%d silence=%d", drainAt, silenceAt)
	}
	if len(stop.incomplete) != 1 {
		t.Fatalf("the abandoned interval logged %d %s notices, want exactly one WARN:\n%s", len(stop.incomplete), ciParityIncompleteMessage, output)
	}
	notice := stop.incomplete[0]
	if notice.attributes["level"] != "WARN" {
		t.Errorf("the incomplete notice is not WARN: %s", notice.line)
	}
	if instance == "" || notice.attributes["instance"] != instance {
		t.Errorf("the incomplete notice does not reuse registered process %q: %s", instance, notice.line)
	}
	from, err := time.Parse(time.RFC3339Nano, notice.attributes["from"])
	if err != nil || from.Before(started) || from.After(primed) {
		t.Errorf("the incomplete notice has interval start %q, want between process start %s and committed priming %s: %s",
			notice.attributes["from"], started.Format(time.RFC3339Nano), primed.Format(time.RFC3339Nano), notice.line)
	}
	if notice.attributes["reason"] != "database stopped answering" {
		t.Errorf("the incomplete notice lost its existing shutdown reason: %s", notice.line)
	}
	if notice.at <= silenceAt {
		t.Errorf("the incomplete notice came before the database-silence exit decision: %s", notice.line)
	}
	for _, outcome := range ciParityHourOutcomes {
		if _, present := notice.attributes[outcome]; present {
			t.Errorf("the incomplete notice holds hourly outcome count %s: %s", outcome, notice.line)
		}
	}
	t.Logf("SIGTERM at %s; exited %v after it, original no-NATS bound %v; primed head_absent=1 committed before freeze.\n"+
		"Abandoned interval UNKNOWN for counts AND mismatch rows/lines through exit, despite its earlier committed mismatch.\n"+
		"Captured producer output:\n%s", signalled.Format(time.RFC3339Nano), exited, bound, output)
}

func ciParityHeadOf(t *testing.T, rev cievidence.Revision) *ciParityHead {
	t.Helper()
	run := rev.Record.CheckRuns[0]
	raw, err := json.Marshal(map[string]any{
		"id": run.ID, "name": run.Name, "status": string(run.Status), "conclusion": string(run.Conclusion),
		"started_at": run.StartedAt, "completed_at": run.CompletedAt, "html_url": run.URL,
		"app":    map[string]any{"id": run.AppID, "slug": run.AppSlug},
		"output": map[string]string{"title": run.Output.Title, "summary": run.Output.Summary},
	})
	if err != nil {
		t.Fatalf("encode run %d of %s as GitHub lists it: %v", run.ID, rev.Head(), err)
	}
	return &ciParityHead{
		head: rev.Head(), names: []string{run.Name},
		runs:        []githubCheckRun{{raw: raw, id: run.ID, name: run.Name, status: string(run.Status), conclusion: string(run.Conclusion)}},
		rawStatuses: []byte("[]"),
	}
}

type heldCheckRuns struct {
	path      string
	armed     atomic.Bool
	arrived   chan struct{}
	abandoned chan struct{}
	released  chan struct{}
	release   func()
}

func holdCheckRuns(head cievidence.Head) *heldCheckRuns {
	hold := &heldCheckRuns{path: "/repos/" + head.Owner + "/" + head.Repo + "/commits/" + head.SHA + "/check-runs"}
	hold.arrived, hold.abandoned, hold.released = make(chan struct{}), make(chan struct{}), make(chan struct{})
	hold.release = sync.OnceFunc(func() { close(hold.released) })
	return hold
}

func (h *heldCheckRuns) arm() { h.armed.Store(true) }

func (h *heldCheckRuns) handler(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == h.path && h.armed.CompareAndSwap(true, false) {
			close(h.arrived)
			select {
			case <-h.released:
			case <-r.Context().Done():
				close(h.abandoned)
				return
			}
		}
		next(w, r)
	}
}

type lateRead struct {
	answer httpAnswer
	err    error
}

type lateDrainLog struct {
	hours        []ciParityHourEntry
	incomplete   []ciParityIncompleteEntry
	reads        []int
	deregistered int
}

type ciParityHourEntry struct {
	at     int
	counts map[string]int64
	line   string
}

type ciParityIncompleteEntry struct {
	at         int
	attributes map[string]string
	line       string
}

// readLateDrainLog places each line by its index in output: the process's standard output and
// standard error are one stream (cmdtest.StartThen), so two places compare as the process wrote
// the lines.
func readLateDrainLog(t *testing.T, output, results string) lateDrainLog {
	t.Helper()
	read := lateDrainLog{deregistered: -1}
	for at, line := range strings.Split(output, "\n") {
		attributes := logAttributes(line)
		switch attributes["msg"] {
		case ciParityHourMessage:
			read.hours = append(read.hours, ciParityHourEntry{at: at, counts: ciParityHourCounts(t, line, attributes), line: line})
		case ciParityIncompleteMessage:
			read.incomplete = append(read.incomplete, ciParityIncompleteEntry{at: at, attributes: attributes, line: line})
		case accesslog.Message:
			if attributes["method"] == http.MethodGet && attributes["path"] == results {
				read.reads = append(read.reads, at)
			}
		case deregisteredMessage:
			if read.deregistered < 0 {
				read.deregistered = at
			}
		}
	}
	return read
}

func ciParityHourCounts(t *testing.T, line string, attributes map[string]string) map[string]int64 {
	t.Helper()
	counts := map[string]int64{}
	for _, outcome := range ciParityHourOutcomes {
		value, named := attributes[outcome]
		count, err := strconv.ParseInt(value, 10, 64)
		if !named || err != nil {
			t.Fatalf("the %s line holds %s=%q (named %t), want a count: %s", ciParityHourMessage, outcome, value, named, line)
		}
		if count != 0 {
			counts[outcome] = count
		}
	}
	return counts
}
