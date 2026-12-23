package cistore

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRecordRevisionsMoveWithEachWriteOfAHeadsRecords(t *testing.T) {
	url := testnats.URL(t)
	s := openStore(t, bustest.Connect(t, url))
	client := bustest.Client(t, url)
	ctx := context.Background()
	revisions := NewRecordRevisions(client)
	key := RevisionKey(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
	absent := RevisionKey(recordRunsOwner, recordRunsRepo, "43", recordRunsSHA)
	if _, _, watched := revisions.Revisions([]string{key}); watched {
		t.Fatal("the revisions read as watched before the watch ran")
	}
	if err := s.Record(ctx, suiteRun("test", 7, contracts.GithubActionsAppID, "100")); err != nil {
		t.Fatalf("record the run: %v", err)
	}
	running, stop := context.WithCancel(ctx)
	defer stop()
	var generation uint64
	go revisions.Run(running)
	after := func(what string, before uint64) uint64 {
		t.Helper()
		var next uint64
		revision := testwait.Until(t, what, func() (uint64, bool) {
			got, sampled, watched := revisions.Revisions([]string{key, absent})
			next = sampled
			return got[key], watched && got[key] > before && got[absent] == 0
		})
		if next <= generation {
			t.Fatalf("%s left the watch generation at %d, want greater than %d", what, next, generation)
		}
		generation = next
		return revision
	}
	first := after("the revision of the record the watch found", 0)
	if err := s.Record(ctx, suiteRun("lint", 8, contracts.GithubActionsAppID, "100")); err != nil {
		t.Fatalf("record a second run: %v", err)
	}
	second := after("the revision to move with a write of the record", first)
	other := suiteRun("test", 9, contracts.GithubActionsAppID, "100")
	other.Owner, other.Repo = strings.ToUpper(recordRunsOwner), strings.ToUpper(recordRunsRepo)
	if err := s.Record(ctx, other); err != nil {
		t.Fatalf("record a run under %s/%s: %v", other.Owner, other.Repo, err)
	}
	after("the revision to move with a write of the record under another spelling", second)

	t.Run("watch-generation", func(t *testing.T) {
		now := time.Now()
		revisions := RecordRevisions{now: func() time.Time { return now }}
		read := func(wantWatched bool) (uint64, uint64) {
			t.Helper()
			got, generation, watched := revisions.Revisions([]string{key})
			if watched != wantWatched {
				t.Fatalf("watched = %t; want %t", watched, wantWatched)
			}
			return got[key], generation
		}
		_, before := read(false)
		revisions.attach(map[string]revisionAt{key: {revision: 5, put: now}}, time.Hour, nil)
		first, attached := read(true)
		if first == 0 || attached <= before {
			t.Fatalf("attach returned token %d, generation %d; want nonzero token and generation greater than %d", first, attached, before)
		}
		if got, generation, watched := revisions.Revisions(nil); got != nil || generation != attached || !watched {
			t.Fatalf("generation-only read = %v, %d, %t; want nil, %d, true", got, generation, watched, attached)
		}
		revisions.forget(now, time.Hour)
		if token, generation := read(true); token != first || generation != attached {
			t.Fatalf("an unexpired record changed token/generation to %d/%d, want %d/%d", token, generation, first, attached)
		}
		now = now.Add(time.Hour)
		token, expired := read(true)
		if token != 0 || expired <= attached {
			t.Fatalf("expiration returned token %d, generation %d; want 0 and greater than %d", token, expired, attached)
		}
		revisions.forget(now.Add(time.Hour), time.Hour)
		if _, generation := read(true); generation != expired {
			t.Fatalf("expiration with no record changed generation to %d, want %d", generation, expired)
		}
	})

	t.Run("connection-gap", func(t *testing.T) {
		var revisions RecordRevisions
		changed := make(chan struct{})
		read := map[string]revisionAt{key: {revision: 500, put: time.Now()}}
		revisions.attach(read, time.Hour, changed)
		before, generation, watched := revisions.Revisions([]string{key})
		if !watched || before[key] == 0 {
			t.Fatalf("initial watch = %v, watched %t", before, watched)
		}
		close(changed)
		if _, gap, watched := revisions.Revisions([]string{key}); watched || gap <= generation {
			t.Fatalf("connection gap returned generation %d, watched %t; want unwatched, generation greater than %d", gap, watched, generation)
		}
		read[key] = revisionAt{revision: 1, put: time.Now()}
		revisions.attach(read, time.Hour, nil)
		after, _, watched := revisions.Revisions([]string{key})
		if !watched || after[key] <= before[key] {
			t.Fatalf("reattach with restarted bucket revisions returned %v, watched %t; want a token greater than %d", after, watched, before[key])
		}
	})

	t.Run("older-spelling-expires", func(t *testing.T) {
		now := time.Now()
		revisions := RecordRevisions{now: func() time.Time { return now }}
		revisions.attach(map[string]revisionAt{
			key:                  {revision: 5, put: now.Add(-time.Hour)},
			strings.ToUpper(key): {revision: 9, put: now},
		}, 2*time.Hour, nil)
		before, generation, watched := revisions.Revisions([]string{key})
		if !watched || before[key] == 0 {
			t.Fatalf("initial spellings = %v, watched %t", before, watched)
		}
		expiration := now.Add(time.Hour)
		reads := 0
		pr := mergewindow.PullRequest{Number: 1, Head: recordRunsSHA, FactsHead: recordRunsSHA, ChecksHead: recordRunsSHA,
			HeadRef: "feature", BaseRef: "main", Mergeable: mergewindow.MergeableYes,
			Approvals: []mergewindow.Approval{{Reviewer: "alice", Commit: recordRunsSHA, At: now}},
			Rank:      mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: "ACME-1"}}
		repo := recordRunsOwner + "/" + recordRunsRepo
		snapshot := mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: recordRunsSHA,
			PullRequests: []mergewindow.PullRequest{pr}, Bot: &mergewindow.BotFacts{}}
		bot := &mergebot.Bot{Modes: mergebot.Modes{repo: mergebot.ModePrint},
			Results: func(context.Context, string, string, string, string, int) (mergebot.IssueResults, error) {
				reads++
				result := mergebot.IssueResults{Read: true, RecordKeys: []string{key}}
				if !now.Before(expiration) {
					result.Failing, result.RecordUndecided = []string{"suite-facts"}, []string{"suite-facts"}
				}
				return result, nil
			}}
		view := mergebot.View{Bot: bot, Takes: new(mergebot.TakeCache), Records: &revisions}
		for range 2 {
			if take, unread := view.WouldTake(t.Context(), snapshot, pr); !take || unread != "" {
				t.Fatalf("before the older spelling expires: take=%t unread=%q; want a passing answer", take, unread)
			}
		}
		if reads != 1 {
			t.Fatalf("quiet passing answer read results %d times, want 1", reads)
		}
		now = now.Add(time.Hour)
		if take, unread := view.WouldTake(t.Context(), snapshot, pr); take || unread != "" || reads != 2 {
			t.Errorf("older spelling expired with no write: take=%t unread=%q reads=%d; want the cached pass to end and a second read that no longer passes", take, unread, reads)
		}
		after, expired, watched := revisions.Revisions([]string{key})
		if !watched || after[key] <= before[key] || expired <= generation {
			t.Fatalf("older spelling expired with no write: token %d -> %d, generation %d -> %d, watched %t; want both to advance while the newer spelling remains", before[key], after[key], generation, expired, watched)
		}
		again, quiet, _ := revisions.Revisions([]string{key})
		if again[key] != after[key] || quiet != expired {
			t.Fatalf("quiet newer spelling changed token/generation to %d/%d, want %d/%d", again[key], quiet, after[key], expired)
		}
	})
}
