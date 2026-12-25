package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testport"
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

func (b *replayBoot) serveHandoffSettlementOutages(issues []string) {
	b.t.Helper()
	project := b.cfg.Project
	path := "/api/v2/projects/" + url.PathEscape(project) + "/legion-outages"
	listener := testport.Refused(b.t)
	b.cfg.EnvoyURL = "http://" + listener
	reasons := make(map[string]string, 2*len(issues))
	for _, issue := range issues {
		for _, role := range []string{"implementer", "tester"} {
			topic := "notifications.role.legion-" + b.project + "-" + strings.ToLower(issue) + "-" + role
			reason := fmt.Sprintf("publish notice to %s: %s/v1/messages/publish: dial tcp %s: connect: connection refused",
				topic, b.cfg.EnvoyURL, listener)
			reasons[reason] = issue
		}
	}
	type outageWrite struct {
		Action    string `json:"action"`
		Item      int64  `json:"item"`
		Effect    int64  `json:"effect"`
		Kind      string `json:"kind"`
		Subject   string `json:"subject"`
		Episode   int64  `json:"episode"`
		LastError string `json:"last_error"`
	}
	var mu sync.Mutex
	var active int64
	writes := map[int64]outageWrite{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.URL.Path != path {
			b.serveDispatch(w, req)
			return
		}
		caller, minted := sharedScratchBroker().presented(req)
		if !minted || caller.Session != dispatch.DaemonSession(project) || !slices.Equal(caller.Projects, []string{project}) {
			b.t.Error("the handoff outage write did not come from this project's daemon")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var write outageWrite
		key := req.Header.Get(dispatch.IdempotencyKeyHeader)
		decoder := json.NewDecoder(req.Body)
		decoder.DisallowUnknownFields()
		err := decoder.Decode(&write)
		issue, failedPublish := reasons[write.LastError]
		join := write.Action == "join" && write.Kind == "notice-publish" && write.Episode > 0 && failedPublish && write.Subject == issue
		end := write.Action == "end" && write.Kind == "" && write.Subject == "" && write.Episode == 0 && write.LastError == ""
		if err != nil || req.URL.RawQuery != "" || write.Item <= 0 || write.Effect < write.Item ||
			key != dispatch.OutageKey(project, write.Item, write.Effect) || (!join && !end) {
			b.t.Errorf("unexpected handoff outage write %+v under key %q: %v", write, key, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		mu.Lock()
		defer mu.Unlock()
		if prior, repeated := writes[write.Effect]; repeated {
			if prior != write {
				b.t.Errorf("the handoff outage reused key %q for a different write: %+v, first %+v", key, write, prior)
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
		} else {
			if (join && active != 0 && write.Item != active) || (end && write.Item != active) {
				b.t.Errorf("handoff outage %s on item %d, active item %d", write.Action, write.Item, active)
				w.WriteHeader(http.StatusConflict)
				return
			}
			active = write.Item
			if end {
				active = 0
			}
			writes[write.Effect] = write
		}
		w.Header().Set(dispatch.IdempotencyKeyHeader, key)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"project": project, "item": write.Item, "issue": project + "-99", "ended": end})
	}))
	b.t.Cleanup(server.Close)
	b.cfg.DispatchURL = server.URL
}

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
			var settlementIssues []string
			for _, kind := range replayKinds {
				for _, before := range []bool{true, false} {
					for _, factFirst := range []bool{true, false} {
						row := b.row(replayMatrixSpec(recorder, kind, before, factFirst))
						if recorder == "branch read" {
							row.seedOther()
						}
						if recorder == "handoff" && kind == "settlement" {
							settlementIssues = append(settlementIssues, row.key)
						}
						runs = append(runs, &matrixRun{kind: kind, before: before, factFirst: factFirst, row: row})
					}
				}
			}
			if recorder == "handoff" {
				b.serveHandoffSettlementOutages(settlementIssues)
			}
			b.boot(nil)
			began := time.Now()
			runCase, waitCases := subtestsAtOnce(t)
			for _, run := range runs {
				applied := make(chan struct{})
				runCase(run.row.spec.name, func(t *testing.T) {
					func() {
						defer close(applied)
						run.row.runs(t)
						run.row.recordAgainst(recorder, run.kind, run.before, run.factFirst)
					}()
					run.row.settle()
					run.record = replayCheckRule(t, run.row, recorder, run.kind, run.before)
					run.ran = true
				})
				<-applied
			}
			waitCases()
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
	run("named", replayNamedSubtests)
	wait()
}
