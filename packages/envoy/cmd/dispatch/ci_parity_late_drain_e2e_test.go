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
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	ciParityHourMessage   = "ci_parity_hour"
	deregisteredMessage   = "dispatch: deregistered this server process"
	httpDrainEndedMessage = "dispatch: settle documents with requests still in flight"
)

var ciParityHourOutcomes = []string{"match", "mismatch", "copy_behind", "head_absent", "incomplete", "unresolved", "copy_unreadable", "github_unreadable"}

// TestCIParityLogsAReadAfterTheInitialHTTPDrain: a results read still in flight when the HTTP
// drain's wait ends is counted on the stop's one ci_parity_hour line. That line counts the first
// read's match and the late read's once each and no other outcome, and comes after the late
// read's access line and before the deregistration.
func TestCIParityLogsAReadAfterTheInitialHTTPDrain(t *testing.T) {
	// Not parallel: the held ask must be let go inside the late read's own bound on its reads of
	// GitHub (internal/dispatch/api's ciReadDeadline, 10 s), which runs from the ask through the
	// signal and quickHTTPDrain to the line of the drain's end, and the parallel tests' load could
	// stretch those steps past it.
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

	process.Terminate(t)
	process.WaitForOutput(t, `msg="`+httpDrainEndedMessage+`"`)
	select {
	case <-hold.abandoned:
		t.Fatal("Dispatch gave up on the late read's held ask of GitHub's stand-in before its HTTP drain's wait ended: " +
			"the steps from the ask to that end outlasted the read's own bound on its reads of GitHub (ciReadDeadline)")
	default:
	}
	select {
	case read := <-late:
		t.Fatalf("the late read answered (%s, error %v) before the test let its held ask of GitHub's stand-in go", read.answer, read.err)
	default:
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
	reads        []int
	deregistered int
}

type ciParityHourEntry struct {
	at     int
	counts map[string]int64
	line   string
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
