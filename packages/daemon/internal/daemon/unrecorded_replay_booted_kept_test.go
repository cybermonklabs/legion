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
)

func (r *replayRow) outboxWritten() int {
	t := r.t()
	t.Helper()
	var written int
	if err := r.b.pool.QueryRow(context.Background(), `select count(*) from outbox_written where issue = $1`, r.key).Scan(&written); err != nil {
		t.Fatalf("count the outbox rows written for %s: %v", r.key, err)
	}
	return written
}

func replayKindRow(name, kind string) replayRowSpec {
	if kind == "dequeue" {
		return replayRowSpec{name: name, at: phase.Merging}
	}
	return replayRowSpec{name: name, at: phase.Reviewing, reviewer: true}
}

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
	case kind == "review" && rec.Decision != "approved":
		return "the review's decision"
	case kind == "settlement" && (rec.CheckedHead != "head" || !slices.Contains(rec.Failing, "pr-checks-result")):
		return "the settlement's checks"
	}
	return ""
}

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

func (c *replayClock) set(at time.Time) { c.offset.Store(int64(time.Until(at))) }

func (b *replayBoot) keptAt(t *testing.T, number int, kind string) time.Time {
	t.Helper()
	var at time.Time
	if err := b.pool.QueryRow(context.Background(), `select kept_at from kept_pull_request_facts where number = $1 and kind = $2`, number, kind).Scan(&at); err != nil {
		t.Fatalf("read when the %s of #%d was kept: %v", kind, number, err)
	}
	return at
}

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

func TestKeptFactsOfAPullRequestNoPathRecordsAreDeletedAndCounted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		maxAge, bound time.Duration
		later         time.Duration
	}{
		{name: "MaxAge 72h", maxAge: 72 * time.Hour, bound: 72 * time.Hour, later: time.Hour},
		{name: "MaxAge 1h", maxAge: time.Hour, bound: time.Hour, later: 30 * time.Minute},
		{name: "MaxAge 0", maxAge: 0, bound: 72 * time.Hour, later: time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newReplayBoot(t)
			if tc.maxAge > 0 {
				if _, err := b.js.UpdateStream(t.Context(), jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}, MaxAge: tc.maxAge}); err != nil {
					t.Fatalf("give the notification stream a MaxAge of %s: %v", tc.maxAge, err)
				}
			}
			stream, err := b.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
			if err != nil {
				t.Fatalf("read the stream's configured MaxAge: %v", err)
			}
			if got := stream.CachedInfo().Config.MaxAge; got != tc.maxAge {
				t.Fatalf("the stream's MaxAge is %s, want %s", got, tc.maxAge)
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
