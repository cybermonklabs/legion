package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// outboxWritten is how many outbox rows were written for the row's issue so far, the rows run and
// deleted among them.
func (r *replayRow) outboxWritten() int {
	t := r.t()
	t.Helper()
	var written int
	if err := r.b.pool.QueryRow(context.Background(), `select count(*) from outbox_written where issue = $1`, r.key).Scan(&written); err != nil {
		t.Fatalf("count the outbox rows written for %s: %v", r.key, err)
	}
	return written
}

// replayKindRow is the row spec a kind of the matrix is kept for: its issue in merging for a
// dequeue, so the dequeue writes the merge-queue read, and in reviewing with its reviewer's round
// completed for every other.
func replayKindRow(name, kind string) replayRowSpec {
	if kind == "dequeue" {
		return replayRowSpec{name: name, at: phase.Merging}
	}
	return replayRowSpec{name: name, at: phase.Reviewing, reviewer: true}
}

// replayChanged says what kind's fact changed on the row's recorded pull request, or "" when it
// changed it as it should.
func replayChanged(rec replayRecord, kind string) string {
	switch {
	case kind == "synchronize" && rec.Head != "moved":
		return "the synchronize's head"
	case kind == "close" && rec.State != "closed":
		return "the close"
	case kind == "merge" && rec.State != "merged":
		return "the merge"
	case kind == "dequeue" && rec.MergeQueueReads != 1:
		return "the dequeue's merge-queue read"
	case kind == "review" && !hasReplayPersonApproval(rec):
		return "the stored writer's approval"
	case kind == "review" && (rec.Decision != "approved" || rec.DecisionID != replayReviewID):
		return "the review's decision"
	case kind == "settlement" && (rec.CheckedHead != "head" || !slices.Contains(rec.Failing, "pr-checks-result")):
		return "the settlement's checks"
	}
	return ""
}

// c-unrecorded-replay's condition test, through startDaemon. At this head every fact still holds
// the fact lock (C3 is not merged), so the scopes it asserts at step 2's head (the shared barrier,
// no tree key, no legion.apply_fact) are C3's; this test holds what main can show.
//
//   - keeps only its fact: a synchronize, a close, a merge, a dequeue, a review and a check
//     settlement of a pull request the daemon does not record, each delivered by the booted
//     consumer, commit only their kept fact: no row of the pull request, no outbox row of its issue,
//     and no handler applies it.
//   - a linked close and a linked merge: where the issue links the pull request, the fact keeps
//     itself and queues the read of its link (record.PullRequestLinkRead), the link's own read held
//     unrun.
//   - a kept review reads nothing until it applies: a person's review whose body GitHub truncated
//     is kept with no read of its body or of its author's permission; once the link read records the
//     pull request, both are read, once each.
//   - recorded in its transaction: each kind is held at the start of its apply, after the consumer's
//     read found its pull request unrecorded, while the link read records it; its read in its
//     transaction then finds the pull request recorded, and it changes the record, keeping nothing.
//     A review, which made no read of GitHub when it was found unrecorded, ends that attempt with no
//     write and runs again from its read.
//
// Controls: let a fact whose read finds the pull request recorded commit its kept fact, and a kept
// fact is left with no change on the record; let a linked close keep its fact with no link read,
// and no read of its link is queued; read a review's body and its author's permission when it is
// kept, and the stand-in for GitHub counts a read before the recording.
func TestAKeptFactReadsItsConditionInItsTransaction(t *testing.T) {
	t.Parallel()
	b := newReplayBoot(t)
	keeps, recorded := map[string]*replayRow{}, map[string]*replayRow{}
	for _, kind := range replayKinds {
		keeps[kind] = b.row(replayKindRow("keeps only its fact/"+kind, kind))
	}
	linked := map[string]*replayRow{}
	for _, kind := range []string{"close", "merge"} {
		linked[kind] = b.row(replayKindRow("linked "+kind+" queues its link read", kind))
	}
	reads := b.row(replayRowSpec{name: "a kept review reads nothing until it applies", at: phase.Reviewing, reviewer: true})
	for _, kind := range replayKinds {
		recorded[kind] = b.row(replayKindRow("recorded in its transaction/"+kind, kind))
	}
	b.boot(nil)

	for _, kind := range replayKinds {
		t.Run("keeps only its fact/"+kind, func(t *testing.T) {
			r := keeps[kind]
			r.runs(t)
			before := r.outboxWritten()
			id := r.publishKind(kind, "")
			r.awaitMark("github", id)
			if !r.keptOnRead(id) {
				t.Fatalf("the %s did not read #%d unrecorded in its transaction", kind, r.number)
			}
			if got, want := r.kept(), []string{replayKeptKind[kind]}; !slices.Equal(got, want) {
				t.Fatalf("kept facts of #%d = %v, want %v", r.number, got, want)
			}
			if r.recorded() {
				t.Fatalf("#%d is recorded, want no row: a kept fact writes only itself", r.number)
			}
			if got := r.outboxWritten(); got != before {
				t.Fatalf("outbox rows written for %s = %d after the %s, %d before, want none: a kept fact of a pull request no issue links queues nothing",
					r.key, got, kind, before)
			}
			if got := r.applies(); len(got) != 0 {
				t.Fatalf("facts applied %q, want none: a kept fact runs no handler", got)
			}
		})
	}
	for _, kind := range []string{"close", "merge"} {
		t.Run("linked "+kind+" queues its link read", func(t *testing.T) {
			r := linked[kind]
			r.runs(t)
			r.pull.open()
			r.holdReads(string(record.OutboxKindPullRequestLinkRead))
			r.linkTo(2, true)
			testwait.WithinPolling(t, bootedReplayWait, 10*time.Millisecond, "the link read the link queues", func() bool {
				return outboxWrites(t, r.b.pool, r.key, record.OutboxKindPullRequestLinkRead) == 1
			})
			r.awaitMark("github", r.publishKind(kind, ""))
			if got, want := r.kept(), []string{replayKeptKind[kind]}; !slices.Equal(got, want) {
				t.Fatalf("kept facts of #%d = %v, want %v", r.number, got, want)
			}
			if got := outboxWrites(t, r.b.pool, r.key, record.OutboxKindPullRequestLinkRead); got != 2 {
				t.Fatalf("link reads written for %s = %d, want the link's and the one the kept %s queues", r.key, got, kind)
			}
			r.holdReads("")
			r.awaitRecorded("#" + r.key + " recorded by its link's read")
			r.settle()
		})
	}
	// A person's review is the one whose author's permission the daemon reads, and the review App's
	// review, whose body the listener truncated, is read for nothing: the daemon reads no review's
	// body, since no footer in a body decides anything. The subtest keeps one of each.
	t.Run("a kept review reads nothing until it applies", func(t *testing.T) {
		r := reads
		r.runs(t)
		r.awaitMark("github", r.publishKind("review", ""))
		r.awaitMark("github", r.publishKind("review-truncated", ""))
		if got := r.kept(); !slices.Equal(got, []string{"review", "review"}) {
			t.Fatalf("kept facts of #%d = %v, want the two reviews", r.number, got)
		}
		if body, permission := r.pull.reads(); body != 0 || permission != 0 {
			t.Fatalf("the kept reviews read a body %d times and an author's permission %d times, want neither while they are kept", body, permission)
		}
		r.triggerRead("link read")()
		r.settle()
		if body, permission := r.pull.reads(); body != 0 || permission != 1 {
			t.Fatalf("the reviews read a body %d times and an author's permission %d times once they applied, want the person's permission once and no body", body, permission)
		}
		got := r.record()
		if missing := replayChanged(got, "review"); missing != "" || len(got.Kept) != 0 {
			t.Fatalf("%s = %+v (missing %s), want the person's approval and nothing kept", r.key, got, missing)
		}
		if len(got.Reviews) != 2 || !slices.ContainsFunc(got.Reviews, func(f record.ReviewFact) bool {
			return f.ReviewID == replayReviewID+1 && f.Author == replayReviewApp && f.State == "approved" &&
				f.BodyTruncated && f.AppClaim == "" && !f.Dismissed
		}) {
			t.Fatalf("%s's stored reviews = %+v, want the writer's approval and the truncated App review without submission provenance", r.key, got.Reviews)
		}
	})
	for _, kind := range replayKinds {
		t.Run("recorded in its transaction/"+kind, func(t *testing.T) {
			r := recorded[kind]
			r.runs(t)
			read := r.hold("before", replayIsRecorder)
			end := r.triggerRead("link read")
			read.awaitReached(t, "the link read")
			id := r.eventID(kind)
			fact := r.hold("before", replayIsEvent(id))
			r.publishKind(kind, "")
			fact.awaitReached(t, "the "+kind+" after the consumer's read")
			read.free()
			end()
			fact.free()
			r.awaitMark("github", id)
			r.settle()
			rec := r.record()
			if len(rec.Kept) != 0 {
				t.Fatalf("kept facts of #%d = %v, want none: the %s's read in its transaction found the pull request recorded", r.number, rec.Kept, kind)
			}
			if missing := replayChanged(rec, kind); missing != "" {
				t.Fatalf("%s = %+v lacks %s: the %s found its pull request recorded and changes the record", r.key, rec, missing, kind)
			}
			if starts := r.starts(id); kind == "review" && starts != 2 {
				t.Fatalf("the review began %d times, want twice: once ending with no write, once applied", starts)
			}
		})
	}
	t.Logf("the condition boot: boot %s: %s", b.bootTook.Round(time.Millisecond), replayRowTimes(b.rows))
}

// replayClock is the wall clock moved by an offset the test sets, so the daemon's own clock
// (overrides.clock: the stamps the consumers keep facts at and the deletion pass's now) reads a
// time the test chooses while every timer still runs on the wall clock.
type replayClock struct{ offset atomic.Int64 }

func (c *replayClock) Now() time.Time { return time.Now().Add(time.Duration(c.offset.Load())) }

func (c *replayClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	return time.AfterFunc(d, f)
}

func (c *replayClock) At(at time.Time, f func()) supervise.Cancel {
	return time.AfterFunc(at.Sub(c.Now()), f)
}

func (c *replayClock) Sleep(ctx context.Context, d time.Duration) error {
	return supervise.RealClock{}.Sleep(ctx, d)
}

// set moves the clock to at.
func (c *replayClock) set(at time.Time) { c.offset.Store(int64(time.Until(at))) }

// keptAt is when the kept fact of number with kind was kept, as the record stamps it.
func (b *replayBoot) keptAt(t *testing.T, number int, kind string) time.Time {
	t.Helper()
	var at time.Time
	if err := b.pool.QueryRow(context.Background(), `select kept_at from kept_pull_request_facts where number = $1 and kind = $2`, number, kind).Scan(&at); err != nil {
		t.Fatalf("read when the %s of #%d was kept: %v", kind, number, err)
	}
	return at
}

// deletedCounts is the deleted count of each deletion line the daemon wrote, oldest first.
func (b *replayBoot) deletedCounts() []float64 {
	var counts []float64
	for _, line := range strings.Split(b.logs.String(), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil || entry["msg"] != intake.KeptFactsDeletedLine {
			continue
		}
		deleted, _ := entry["deleted"].(float64)
		counts = append(counts, deleted)
	}
	return counts
}

// c-unrecorded-replay's bound test, through startDaemon, with the daemon's clock under the test's
// control (replayClock, overrides.clock) and its deletion pass run on the test's ticks
// (overrides.keptSweepTicks): each tick is one pass, and the next tick is taken only once it ended.
// A booted daemon whose stream's MaxAge is 72 hours keeps a close and a dequeue of a pull request no
// path records; a pass at 72 hours less one minute after they were kept deletes nothing; a pass after
// 72 hours deletes both, and its line counts 2 deleted kept facts; a kept fact of another pull
// request, kept one hour later, remains. The same runs on a stream whose MaxAge is 1 hour, the other
// fact kept half an hour later, and on one whose MaxAge is 0, which deletes nothing, where the kept
// facts take their own bound of 72 hours (intake.KeptFactsBoundWithoutMaxAge). Each stream is a boot
// of its own, since the consumers read the MaxAge when they open.
//
// Controls: leave out the deletion, and the kept facts remain after the bound; delete with no log
// line, and the test finds no count; delete at the first pass whatever the age, and the pass at the
// bound less one minute deletes both; fix the bound at 72 hours, and the 1-hour stream keeps the
// facts after 1 hour and a pass; read a MaxAge of 0 as no bound, and the facts remain after 72 hours
// and a pass.
func TestKeptFactsOfAPullRequestNoPathRecordsAreDeletedAndCounted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		maxAge, bound time.Duration
		later         time.Duration
	}{
		{name: "MaxAge 72h", maxAge: 72 * time.Hour, bound: 72 * time.Hour, later: time.Hour},
		{name: "MaxAge 1h", maxAge: time.Hour, bound: time.Hour, later: 30 * time.Minute},
		{name: "MaxAge 0", maxAge: 0, bound: intake.KeptFactsBoundWithoutMaxAge, later: time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newReplayBoot(t)
			if tc.maxAge > 0 {
				if _, err := b.js.UpdateStream(t.Context(), jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}, MaxAge: tc.maxAge}); err != nil {
					t.Fatalf("give the notification stream a MaxAge of %s: %v", tc.maxAge, err)
				}
			}
			unrecorded := b.row(replayRowSpec{name: tc.name + "/no path records it", at: phase.Merging})
			other := b.row(replayRowSpec{name: tc.name + "/kept later", at: phase.Merging})
			clock := &replayClock{}
			ticks := make(chan time.Time)
			b.boot(func(o *overrides) {
				o.clock = clock
				o.keptSweepTicks = ticks
			})
			unrecorded.runs(t)
			pass := func(at time.Time) {
				t.Helper()
				clock.set(at)
				for range 2 {
					select {
					case ticks <- at:
					case <-time.After(bootedReplayWait):
						t.Fatal("the deletion pass took no tick")
					}
				}
			}
			unrecorded.awaitMark("github", unrecorded.publishKind("close", ""))
			unrecorded.awaitMark("github", unrecorded.publishKind("dequeue", ""))
			kept := b.keptAt(t, unrecorded.number, "dequeued")
			clock.set(kept.Add(tc.later))
			other.awaitMark("github", other.publishKind("close", ""))
			if got := unrecorded.kept(); len(got) != 2 {
				t.Fatalf("kept facts of #%d = %v, want the close and the dequeue", unrecorded.number, got)
			}
			pass(kept.Add(tc.bound - time.Minute))
			if got := unrecorded.kept(); len(got) != 2 {
				t.Fatalf("kept facts of #%d after a pass at the bound less one minute = %v, want both", unrecorded.number, got)
			}
			if got := b.deletedCounts(); len(got) != 0 {
				t.Fatalf("deletion lines after a pass that deleted nothing = %v, want none", got)
			}
			pass(kept.Add(tc.bound + time.Minute))
			if got := unrecorded.kept(); len(got) != 0 {
				t.Fatalf("kept facts of #%d after a pass past the bound = %v, want none", unrecorded.number, got)
			}
			if got := b.deletedCounts(); !slices.Equal(got, []float64{2}) {
				t.Fatalf("deletion lines = %v, want one counting 2", got)
			}
			if got := other.kept(); !slices.Equal(got, []string{"closed"}) {
				t.Fatalf("kept facts of #%d, kept %s later = %v, want its close", other.number, tc.later, got)
			}
			t.Logf("the %s boot: %s", tc.name, b.bootTook.Round(time.Millisecond))
		})
	}
}

// A recording reads only the kept reviews its own project kept: the reviews another project's
// daemon kept for the same pull request in the shared database
// are the ones the recording never takes (record.TakeKeptPullRequestFacts takes the recording
// issue's project's), so their reads are not made, and one whose read fails holds nothing back.
// Another project's kept review of the row's pull request, a person's, whose author's permission
// the daemon would read before applying it, stands in the table, and GitHub's stand-in answers
// every read of an author's permission on the repository 500. The row's opened records the pull
// request with no permission read and no body read, and the other project's review stays kept.
//
// Control: read every project's kept reviews before the recording, and the other project's
// review's failed read holds the recording back: the opened never records the pull request.
func TestARecordingReadsOnlyItsOwnProjectsKeptReviews(t *testing.T) {
	t.Parallel()
	b := newReplayBoot(t)
	r := b.row(replayRowSpec{name: "another project's kept review", at: phase.Reviewing, reviewer: true})
	b.boot(nil)
	r.runs(t)
	const other = "OTHERPROJECT"
	review, err := json.Marshal(intake.PullRequestReview{Repo: r.spelled, Number: r.number, ID: replayReviewID + 7, State: "approved",
		CommitID: r.head, HeadSHA: r.head, Author: "a-writer", Body: "approved"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.Transact(ctx, b.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.KeepPullRequestFact(ctx, tx, record.KeptPullRequestFact{Project: other, Repo: r.spelled, Number: r.number, Kind: "review",
			Source: "github", EventID: other + "/review", StreamCreated: b.streamPoint().Created, StreamSeq: 1, Fact: review, KeptAt: time.Now()},
			record.IntakeMessage{Project: other, Consumer: "legion-go-" + other + "-github", Subject: r.subjectOf(r.number, ".review"),
				StreamSeq: 1, StoredAt: time.Now(), Payload: []byte(`{}`)})
	}); err != nil {
		t.Fatalf("keep %s's review of #%d: %v", other, r.number, err)
	}
	r.pull.failPermission(http.StatusInternalServerError)
	r.publishKind("opened", "")
	r.awaitRecorded("#" + r.key + " recorded by its opened beside " + other + "'s kept review")
	if body, permission := r.pull.reads(); body != 0 || permission != 0 {
		t.Fatalf("the recording read a kept review's author's permission %d times and its body %d times, want neither: %s's review is no review its recording takes",
			permission, body, other)
	}
	var kept int
	if err := b.pool.QueryRow(ctx, `select count(*) from kept_pull_request_facts where project = $1 and number = $2`, other, r.number).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != 1 {
		t.Fatalf("%s's kept reviews of #%d after the recording = %d, want its one, which no recording of this project takes", other, r.number, kept)
	}
}
