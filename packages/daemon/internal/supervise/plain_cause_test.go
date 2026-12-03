package supervise

// A death the runtime read a memory or disk cause of is told in plain words, with its numbers, in
// the role's next task and in the claim's record of it, before the runtime's own detail
// (dispatch://INFRA-1117 R9). The words are the daemon's: what each kind of end did, and the number
// it passed.

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// A role whose process dies in a turn of its task gets that task again behind the relaunch note of
// its interruption, whose cause says why the process ended. Where the runtime read a cause the
// daemon tells in plain words, the cause opens with that sentence and its numbers: the memory limit
// of a `roles` container killed for memory, the use and the request of the container a
// node-pressure eviction named over its memory or its ephemeral-storage request, and the disk limit
// of an eviction for the pod's own disk; and the note states the death's kind (death), which the
// role's prompt reads for what a disk eviction asks of it. The runtime's own detail follows in the
// cause, quoted. The memory limit's sentence is the task's one statement that the pod ran out of
// memory: the out-of-memory note behind it keeps its guidance and names no reason, which an
// out-of-memory end the daemon names no limit of still names (reason: OOMKilled). The claim's
// record of the death, which the operator's listing and a failed claim's notices read, opens with
// the same sentence. A death the daemon names no cause of reads as it always did.
func TestPlainCauseADeathForMemoryOrDiskIsToldInTheRolesNextTaskBeforeTheRuntimesDetail(t *testing.T) {
	const detail = "pod legion-legion-legion-208 (uid uid-pod-1) Failed: container roles terminated (Error, exit code 137)"
	quoted := strconv.Quote("gone: " + detail)
	guidance := partText(OutOfMemoryNote(queuedClaim().Issue, EndedWork{Death: runtime.DeathMemoryLimit}))
	whole := partText(texts.NewOutOfMemoryNote(queuedClaim().Issue))
	for _, tc := range []struct {
		name        string
		cause       runtime.DeathCause
		outOfMemory bool
		// told is the cause the relaunch note states, note the note that stands between it and
		// the task itself, "" for none, and recorded the claim's record of the death.
		told, note, recorded string
	}{
		{
			name:  "the roles container killed for memory",
			cause: runtime.DeathCause{Kind: runtime.DeathMemoryLimit, Limit: 19 << 30}, outOfMemory: true,
			told: "the pod's roles container, which runs every role of this issue, was killed because it used " +
				"more than its 19 GiB memory limit. The runtime's detail: " + quoted,
			note: guidance,
			recorded: "the pod's roles container, which runs every role of this issue, was killed because it used more than its 19 GiB " +
				"memory limit. The runtime's detail: gone: " + detail,
		},
		{
			name: "a node-pressure eviction of the pod's own memory use",
			cause: runtime.DeathCause{Kind: runtime.DeathMemoryRequest, Container: runtime.IssuePodContainer,
				Use: 9437188 << 10, Request: 8 << 30},
			told: "the kubelet evicted the pod for node memory pressure because its roles container was using 9 GiB, " +
				"more than its 8 GiB memory request. The runtime's detail: " + quoted,
			recorded: "the kubelet evicted the pod for node memory pressure because its roles container was using 9 GiB, more than its 8 GiB " +
				"memory request. The runtime's detail: gone: " + detail,
		},
		{
			name: "a node-pressure eviction of the pod's own disk use over its request",
			cause: runtime.DeathCause{Kind: runtime.DeathDiskRequest, Container: runtime.IssuePodContainer,
				Use: 7 << 30, Request: 6 << 30},
			told: "the kubelet evicted the pod for node disk pressure because its roles container was using 7 GiB " +
				"of its own disk, outside $TMPDIR, more than its 6 GiB ephemeral storage request. The runtime's detail: " + quoted,
			recorded: "the kubelet evicted the pod for node disk pressure because its roles container was using 7 GiB of its own disk, " +
				"outside $TMPDIR, more than its 6 GiB ephemeral storage request. The runtime's detail: gone: " + detail,
		},
		{
			name:  "an eviction for the pod's own disk",
			cause: runtime.DeathCause{Kind: runtime.DeathDiskLimit, Limit: 10 << 30},
			told: "the kubelet evicted the pod because its container's own disk, outside $TMPDIR, passed its 10 GiB limit. " +
				"The runtime's detail: " + quoted,
			recorded: "the kubelet evicted the pod because its container's own disk, outside $TMPDIR, passed its 10 GiB limit. " +
				"The runtime's detail: gone: " + detail,
		},
		{
			name:     "an out-of-memory end the daemon names no limit of",
			told:     "the process died: " + quoted,
			note:     whole,
			recorded: "gone: " + detail, outOfMemory: true,
		},
		{
			name:     "a death the daemon names no cause of",
			told:     "the process died: " + quoted,
			recorded: "gone: " + detail,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
			h.must(StreamTurnStart{Claim: testToken})

			h.must(RuntimeObservation{Observation: runtime.Observation{
				Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(), Detail: detail, Cause: tc.cause, OutOfMemory: tc.outOfMemory,
			}})
			h.relaunched()

			ended := h.claim().EndedWork
			if ended.Cause != tc.told || ended.Death != tc.cause.Kind {
				t.Fatalf("the claim's record of the death is %+v, want the cause %q and the death %q", ended, tc.told, tc.cause.Kind)
			}
			task := h.wantPrompts(2)[1].Message
			want := h.relaunchNote(ended, true) + "\n\n"
			if tc.note != "" {
				want += tc.note + "\n\n"
			}
			if want += "implement the plan"; task != want {
				t.Fatalf("the relaunched role's task is %q, want the relaunch note, the note %q and then the task itself: %q", task, tc.note, want)
			}
			wantSays(t, task, "kind: relaunch-note\n", "\ntask_turn: true\n")
			if tc.cause.Kind != "" {
				wantSays(t, task, "\ndeath: "+string(tc.cause.Kind)+"\n")
			} else {
				wantSaysNot(t, task, "\ndeath: ")
			}
			cut := partText(CutTurnNote(queuedClaim().Issue, ended))
			if tc.cause.Kind == runtime.DeathDiskLimit || tc.cause.Kind == runtime.DeathDiskRequest {
				wantSays(t, task, "\nlarge_files: "+texts.LargeFilesUnderTmpdir+"\n")
				wantSays(t, cut, "\nlarge_files: "+texts.LargeFilesUnderTmpdir+"\n")
			} else {
				wantSaysNot(t, task, "large_files")
				wantSaysNot(t, cut, "large_files")
			}
			if says := strings.Count(task, "reason: "+texts.OutOfMemoryReason) + strings.Count(task, "memory limit"); says > 1 {
				t.Errorf("the relaunched role's task says %d times that its pod ran out of memory, want once at most: %q", says, task)
			}
			if got := h.claim().LastDeathCause; got != tc.recorded {
				t.Errorf("the claim records its death as %q, want %q", got, tc.recorded)
			}
			if stored := h.store.load(testToken).LastDeathCause; stored != tc.recorded {
				t.Errorf("the stored claim records its death as %q, want %q", stored, tc.recorded)
			}
			if deaths := h.budgets().Deaths; deaths != 1 {
				t.Errorf("the death charged %d deaths, want 1: a death the daemon tells in plain words is still charged", deaths)
			}
		})
	}
}

// A death the daemon tells in plain words is told in the role's next task even where it cut off
// no turn: the claim was ready, its task sent and not yet confirmed by a turn, so the death took
// nothing back and found no turn running, which leaves no record of a let-go by the rule every
// other end keeps (recordEnd). The death is charged all the same, since the claim holds a task,
// so the record is kept (recordEnd, EndedWork.Death), and the task the relaunched agent is sent
// next opens with its note: no turn ran (no in_turn), why the process ended, and, for a disk
// eviction, its kind, which the role's prompt reads for where large files go.
func TestPlainCauseADeathWithATaskNoTurnConfirmedIsToldInTheNextTask(t *testing.T) {
	const detail = "no pod of sandbox legion-legion-legion-208 (operatingMode Running)"
	h := newHarness(t)
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
	if p := h.pending(); p.ID == "" || !p.ConfirmedAt.IsZero() {
		t.Fatalf("the claim holds %+v, want the task sent and unconfirmed: this case is about a task no turn confirmed", p)
	}

	h.must(RuntimeObservation{Observation: runtime.Observation{
		Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(), Detail: detail,
		Cause: runtime.DeathCause{Kind: runtime.DeathDiskLimit, Limit: 10 << 30},
	}})
	h.relaunched()

	if deaths := h.budgets().Deaths; deaths != 1 {
		t.Errorf("the death charged %d deaths, want 1: the claim held a task", deaths)
	}
	ended := h.claim().EndedWork
	const cause = "the kubelet evicted the pod because its container's own disk, outside $TMPDIR, passed its 10 GiB limit. The runtime's detail: "
	if ended.Cause != cause+strconv.Quote("gone: "+detail) || ended.Death != runtime.DeathDiskLimit || ended.Turn || ended.TaskTurn {
		t.Fatalf("the claim's record of the death is %+v, want the disk limit's sentence, its kind and no turn", ended)
	}
	prompts := h.wantPrompts(2)
	next := prompts[len(prompts)-1].Message
	if want := h.relaunchNote(ended, true) + "\n\nimplement the plan"; next != want {
		t.Errorf("the relaunched role is next sent %q, want the relaunch note and then its task: %q", next, want)
	}
	wantSays(t, next, "kind: relaunch-note\n", "\ndeath: disk_limit\n", "\nlarge_files: "+texts.LargeFilesUnderTmpdir+"\n", "\ntask: true\n")
	wantSaysNot(t, next, "in_turn", "test_database_counted")
}

// A role whose pod the kubelet evicted for its disk limit is told in its next task the death's
// kind (death: disk_limit), which its prompt reads for what the limit counts and where large files
// go (dispatch://INFRA-1117 R11): each role's home, /tmp and /var/tmp, the container's logs and its
// own layer, and $TMPDIR. Where the runtime read that the pod kept its test database on a volume
// the limit counts (runtime.DeathCause.TestDatabaseCounted), the note says so too
// (test_database_counted: true), which the prompt reads for the databases test runs never drop
// that fill it. Where the pod kept it on a disk of its own, or ran none, the note says nothing of a
// database. The cause holds the death's sentence and the runtime's detail, and none of that
// guidance.
func TestPGDiskTheNoteOfADiskLimitEvictionNamesWhatTheLimitCounts(t *testing.T) {
	const detail = "pod legion-legion-legion-208 (uid uid-pod-1) Failed: container roles terminated (Error, exit code 137)"
	const lead = "the kubelet evicted the pod because its container's own disk, outside $TMPDIR, passed its 10 GiB limit. The runtime's detail: "
	for _, tc := range []struct {
		name                string
		testDatabaseCounted bool
	}{
		{name: "the test database on a disk of its own, or none"},
		{name: "the test database on a counted volume", testDatabaseCounted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			h.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Generation: 5})
			h.must(StreamTurnStart{Claim: testToken})

			h.must(RuntimeObservation{Observation: runtime.Observation{
				Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(), Detail: detail,
				Cause: runtime.DeathCause{Kind: runtime.DeathDiskLimit, Limit: 10 << 30, TestDatabaseCounted: tc.testDatabaseCounted},
			}})
			h.relaunched()

			ended := h.claim().EndedWork
			if ended.Cause != lead+strconv.Quote("gone: "+detail) || ended.Death != runtime.DeathDiskLimit ||
				ended.TestDatabaseCounted != tc.testDatabaseCounted {
				t.Fatalf("the claim's record of the death is %+v, want the disk limit's sentence and the runtime's detail, "+
					"its kind, and test_database_counted %v", ended, tc.testDatabaseCounted)
			}
			task := h.wantPrompts(2)[1].Message
			wantSays(t, task, "\ndeath: disk_limit\n", "\nlarge_files: "+texts.LargeFilesUnderTmpdir+"\n")
			if tc.testDatabaseCounted {
				wantSays(t, task, "\ntest_database_counted: true\n")
			} else {
				wantSaysNot(t, task, "test_database_counted", "database")
			}
			for _, guidance := range []string{"each role's home", "/var/tmp", "the container's own layer", "Keep large files", "never drop"} {
				if strings.Contains(ended.Cause, guidance) {
					t.Errorf("the record's cause is %q, want none of the guidance its prompt gives (%q)", ended.Cause, guidance)
				}
			}
		})
	}
}

// The sizes in those sentences are the daemon's formatting of the bytes the runtime parsed, in
// GiB or MiB as the amount reads, rounded to two decimals with the zeros that end them dropped, so
// a use more than 0.005 of its unit over a request reads as more than it, and a use less than
// 0.005 of its unit over a request reads as equal to it.
func TestPlainCauseSizesReadAsAPersonReadsThem(t *testing.T) {
	for _, tc := range []struct {
		bytes int64
		want  string
	}{
		{19 << 30, "19 GiB"},
		{16082620 << 10, "15.34 GiB"},
		{8<<30 + 43<<20, "8.04 GiB"},
		{768 << 20, "768 MiB"},
		{1536 << 10, "1.5 MiB"},
		{512, "512 bytes"},
	} {
		if got := plainSize(tc.bytes); got != tc.want {
			t.Errorf("plainSize(%d) = %q, want %q", tc.bytes, got, tc.want)
		}
	}
}
