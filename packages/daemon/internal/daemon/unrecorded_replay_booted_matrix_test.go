package daemon

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var replayKeptKind = map[string]string{"synchronize": "synchronize", "close": "closed", "merge": "merged", "dequeue": "dequeued", "review": "review",
	"settlement": "checks"}

func replayMatrixSpec(recorder, kind string, before, factFirst bool) replayRowSpec {
	stored := map[bool]string{true: "stored-before", false: "stored-after"}[before]
	commits := map[bool]string{true: "fact-commits-first", false: "recorder-commits-first"}[factFirst]
	spec := replayRowSpec{name: fmt.Sprintf("%s/%s/%s", kind, stored, commits), at: phase.Reviewing, reviewer: true}
	switch {
	case recorder == "handoff":
		spec.at, spec.reviewer, spec.implementer = phase.Implementing, false, true
	case kind == "dequeue":
		spec.at, spec.reviewer = phase.Merging, false
	}
	return spec
}

func (r *replayRow) triggerRead(recorder string) func() {
	t := r.t()
	t.Helper()
	r.pull.open()
	switch recorder {
	case "handoff":
		commit := r.pull.publishedState().head
		statuses, bodies := r.completeAsync(commit)
		return func() {
			t.Helper()
			select {
			case status := <-statuses:
				body := <-bodies
				t.Logf("the implementer's completion at %s was answered %d %s", r.named(commit), status, strings.TrimSpace(body))
				if status != http.StatusOK && status != http.StatusConflict {
					t.Fatalf("the implementer's completion = %d %s, want 200, or 409 where GitHub shows no open pull request", status, body)
				}
			case <-time.After(bootedReplayWait):
				t.Fatal("the implementer's completion was not answered")
			}
		}
	case "branch read":
		r.publishKind("other-closed", "")
		return func() {
			t.Helper()
			r.awaitMark("outbox", "branch-read:"+r.key+":%")
		}
	case "link read":
		r.pull.arm()
		r.linkTo(2, true)
		return func() {
			t.Helper()
			r.awaitMark("outbox", "link-read:%:"+r.key+":%")
		}
	}
	t.Fatalf("no read recorder %q", recorder)
	return nil
}

func (r *replayRow) recordAgainst(recorder, kind string, before, factFirst bool) {
	t := r.t()
	t.Helper()
	fact := r.eventID(kind)
	isFact := replayIsEvent(fact)
	if recorder == "opened" {
		opened := r.eventID("opened")
		switch {
		case before && factFirst:
			r.publishKind(kind, "")
			r.awaitMark("github", fact)
			r.publishKind("opened", "")
		case before:
			held := r.holdThenFail(isFact)
			r.publishKind(kind, "")
			held.awaitReached(t, "the "+kind)
			r.publishKind("opened", "")
			held.free()
		case factFirst:
			held := r.holdThenFail(replayIsEvent(opened))
			r.publishKind("opened", "")
			held.awaitReached(t, "the opened")
			r.publishKind(kind, "")
			held.free()
		default:
			r.publishKind("opened", "")
			r.awaitMark("github", opened)
			r.publishKind(kind, "")
		}
		r.awaitMark("github", opened)
		r.awaitMark("github", fact)
		return
	}
	if recorder == "handoff" && r.agent == nil {
		r.connectImplementer()
	}
	switch {
	case before && factFirst:
		r.publishKind(kind, "")
		r.awaitMark("github", fact)
		r.triggerRead(recorder)()
	case before && recorder == "branch read":
		r.holdReads(string(record.OutboxKindPullRequestBranchRead))
		end := r.triggerRead(recorder)
		r.awaitOutboxRow(string(record.OutboxKindPullRequestBranchRead))
		held := r.hold("before", isFact)
		r.publishKind(kind, "")
		held.awaitReached(t, "the "+kind)
		r.holdReads("")
		end()
		held.free()
	case before:
		held := r.hold("before", isFact)
		r.publishKind(kind, "")
		held.awaitReached(t, "the "+kind)
		r.triggerRead(recorder)()
		held.free()
	case factFirst:
		read := r.hold("before", replayIsRecorder)
		end := r.triggerRead(recorder)
		read.awaitReached(t, "the "+recorder)
		r.publishKind(kind, "")
		r.awaitMark("github", fact)
		read.free()
		end()
	default:
		read := r.hold("before", replayIsRecorder)
		end := r.triggerRead(recorder)
		read.awaitReached(t, "the "+recorder)
		held := r.hold("before", isFact)
		r.publishKind(kind, "")
		held.awaitReached(t, "the "+kind)
		read.free()
		end()
		held.free()
	}
	r.awaitMark("github", fact)
}

func (r *replayRow) awaitOutboxRow(kind string) {
	t := r.t()
	t.Helper()
	testwait.WithinPolling(t, bootedReplayWait, 10*time.Millisecond, "a "+kind+" row of "+r.key, func() bool {
		var queued bool
		if err := r.b.pool.QueryRow(t.Context(), `select exists (select 1 from outbox where issue = $1 and kind = $2)`, r.key, kind).Scan(&queued); err != nil {
			t.Fatalf("read the outbox of %s: %v", r.key, err)
		}
		return queued
	})
}

func replayRecordsAt(recorder, kind string, before bool) bool {
	return !(before && (kind == "close" || kind == "merge") && (recorder == "handoff" || recorder == "branch read"))
}

func replayCheckRule(t *testing.T, r *replayRow, recorder, kind string, before bool) replayRecord {
	t.Helper()
	rec := r.record()
	reads := recorder != "opened"
	if want := replayRecordsAt(recorder, kind, before); rec.Recorded != want {
		t.Fatalf("#%d recorded = %v, want %v (record %+v)", r.number, rec.Recorded, want, rec)
	}
	if !rec.Recorded {
		if want := []string{replayKeptKind[kind]}; !slices.Equal(rec.Kept, want) {
			t.Fatalf("kept facts of the unrecorded #%d = %v, want %v", r.number, rec.Kept, want)
		}
		return rec
	}
	if len(rec.Kept) != 0 {
		t.Errorf("kept facts of #%d = %v, want none: its recording took them", r.number, rec.Kept)
	}
	switch kind {
	case "synchronize":
		want := "moved"
		if before && !reads {
			want = "head"
		}
		if rec.Head != want {
			t.Errorf("#%d is at %s, want %s: a synchronize stored before=%v against the %s", r.number, rec.Head, want, before, recorder)
		}
	case "close", "merge":
		want := map[string]string{"close": "closed", "merge": "merged"}[kind]
		if before && !reads {
			want = "open"
		}
		if rec.State != want {
			t.Errorf("#%d ends %s, want %s: a %s stored before=%v against the %s", r.number, rec.State, want, kind, before, recorder)
		}
	case "dequeue":
		if recorder != "handoff" && rec.MergeQueueReads != 1 {
			t.Errorf("%s's merge-queue reads = %d, want 1: a dequeue applies whether older or newer than the recording", r.key, rec.MergeQueueReads)
		}
	case "review":
		if recorder != "handoff" && rec.Decision != "approved" {
			t.Errorf("%s's decision = %q, want approved: a review applies whether older or newer than the recording", r.key, rec.Decision)
		}
	case "settlement":
		if rec.CheckedHead != "head" || !slices.Contains(rec.Failing, "pr-checks-result") {
			t.Errorf("#%d's checks = head %s failing %v, want the settlement's (head, pr-checks-result failing)", r.number, rec.CheckedHead, rec.Failing)
		}
	}
	return rec
}

func replayRecordsEqual(t *testing.T, got, want replayRecord) {
	t.Helper()
	gotRow, wantRow := got.row, want.row
	got.row, want.row, got.MergeState, want.MergeState = "", "", "", ""
	if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Errorf("the record of the run whose fact committed first differs from the run whose recorder did\n got: %+v\nwant: %+v\n got row: %s\nwant row: %s",
			got, want, gotRow, wantRow)
	}
}

// c-unrecorded-replay's stream-order test, through startDaemon. One daemon boots for each path
// that records a pull request: the opened from the stream, the handoff route's read (an
// implementer's completion through the API), the read of a task's branches and the read of a
// linked pull request, both through the live outbox. In each, a synchronize, a close, a merge, a
// dequeue, a review and a check settlement of a pull request the daemon does not record each run
// in both delivery orders and both commit orders (recordAgainst), one row after another, each row
// on a pull request, an issue and a repository of its own. Each run's final record is held to R6
// (replayCheckRule), and the run whose fact commits first must end in the record of the run whose
// recorder commits first, the facts and the recording applied one at a time in stream order.
//
// GitHub's stand-in answers a read recorder's read with the pull request as the messages stored
// before its point describe it, and every later read with the pull request as the facts applied
// before it describe it (replayGitHub), so no read restores a fact the daemon dropped.
//
// The four boots share nothing: each has its own database, NATS server, board and GitHub stand-in,
// and no two rows of the process share a pull request number, which keys their hooks
// (replayNumbers). So they run at once (subtestsAtOnce), and end before the named subtests' boot,
// which is this test's own: a test that holds a NATS server leaves none to its subtests
// (testnats.take).
func TestAnUnrecordedPullRequestsFactsApplyInStreamOrder(t *testing.T) {
	t.Parallel()
	run, wait := subtestsAtOnce(t)
	for _, recorder := range replayBootRecorders {
		run(recorder, func(t *testing.T) {
			b := newReplayBoot(t)
			type matrixRun struct {
				kind              string
				before, factFirst bool
				row               *replayRow
				record            replayRecord
				ran               bool
			}
			var runs []*matrixRun
			for _, kind := range replayKinds {
				for _, before := range []bool{true, false} {
					for _, factFirst := range []bool{true, false} {
						row := b.row(replayMatrixSpec(recorder, kind, before, factFirst))
						if recorder == "branch read" {
							row.seedOther()
						}
						runs = append(runs, &matrixRun{kind: kind, before: before, factFirst: factFirst, row: row})
					}
				}
			}
			b.boot(nil)
			began := time.Now()
			for _, run := range runs {
				t.Run(run.row.spec.name, func(t *testing.T) {
					run.row.runs(t)
					run.row.recordAgainst(recorder, run.kind, run.before, run.factFirst)
					run.row.settle()
					run.record = replayCheckRule(t, run.row, recorder, run.kind, run.before)
					run.ran = true
				})
			}
			for i := 0; i+1 < len(runs); i += 2 {
				first, second := runs[i], runs[i+1]
				if !first.ran || !second.ran {
					continue
				}
				t.Run(fmt.Sprintf("%s/%s/commit-orders-agree", first.kind, map[bool]string{true: "stored-before", false: "stored-after"}[first.before]), func(t *testing.T) {
					replayRecordsEqual(t, first.record, second.record)
				})
			}
			rows := make([]*replayRow, 0, len(runs))
			for _, run := range runs {
				rows = append(rows, run.row)
			}
			t.Logf("the %s boot: boot %s, %d runs in %s: %s", recorder, b.bootTook.Round(time.Millisecond), len(runs), time.Since(began).Round(time.Millisecond),
				replayRowTimes(rows))
		})
	}
	wait()
	replayNamedSubtests(t)
}
