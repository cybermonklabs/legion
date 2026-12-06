package supervise

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// backgroundHoldRig reaches the real adoption gate with a phase task. Its reports and notice
// answers are controlled independently of the machine, so each retry needs only its own timer.
type backgroundHoldRig struct {
	*harness
	activity           AdoptionBackgroundHold
	readErr, noticeErr error
	reads              int
	recorded           []claim.Token
	notices            []BackgroundHoldNotice
	queued             map[string]bool
	readHook           func(int)
	noticeHook         func()
}

func newBackgroundHoldRig(t *testing.T) *backgroundHoldRig {
	t.Helper()
	r := &backgroundHoldRig{harness: newHarnessOf(t, testerClaim()), queued: map[string]bool{}}
	r.activity = AdoptionBackgroundHold{Holder: testToken, HolderGeneration: 7,
		Kinds: []string{"subagent", "async-job"}, Since: r.clock.Now()}
	r.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) {
		return runtime.GitIdentity{Name: "tester", Email: "tester@example.com"}, nil
	}
	r.deps.IssueBackgroundWork = func(_ context.Context, issue string, recorded claim.Token) (AdoptionBackgroundHold, error) {
		if issue != testerClaim().Issue {
			t.Errorf("background issue = %s, want %s", issue, testerClaim().Issue)
		}
		r.reads++
		r.recorded = append(r.recorded, recorded)
		if r.readHook != nil {
			r.readHook(r.reads)
		}
		return r.activity, r.readErr
	}
	r.deps.BackgroundHoldNotice = func(_ context.Context, held Claim, notice BackgroundHoldNotice) (bool, bool, error) {
		if held.Token != testerToken {
			t.Errorf("held claim = %s, want %s", held.Token, testerToken)
		}
		stored := r.store.load(r.token).Pending
		if stored == nil || stored.BackgroundHold == nil || stored.BackgroundHold.Episode != notice.Episode {
			t.Errorf("notice preceded its stored episode: stored %+v, notice %+v", stored, notice)
		}
		r.notices = append(r.notices, notice)
		if r.noticeHook != nil {
			r.noticeHook()
		}
		if r.noticeErr != nil {
			return false, false, r.noticeErr
		}
		written := !r.queued[notice.Episode]
		r.queued[notice.Episode] = true
		return true, written, nil
	}
	r.restart()
	r.reach(StateReady)
	return r
}

func (r *backgroundHoldRig) deliver() error {
	r.t.Helper()
	return r.handle(RequestDeliver{Claim: r.token, ID: "held-phase", Task: "test the branch", Phase: phase.Testing, Generation: 5})
}

func (r *backgroundHoldRig) open() *BackgroundHold {
	r.t.Helper()
	if err := r.deliver(); err != nil {
		r.t.Fatal(err)
	}
	r.wantPrompts(0)
	r.wantCalls("AdoptWorkingCopy", 0)
	return r.storedHold()
}

func (r *backgroundHoldRig) storedHold() *BackgroundHold {
	r.t.Helper()
	p := r.store.load(r.token).Pending
	if p == nil || p.BackgroundHold == nil {
		r.t.Fatalf("stored task = %+v, want a recorded hold", p)
	}
	return p.BackgroundHold
}

func (r *backgroundHoldRig) refresh() error {
	r.t.Helper()
	r.m.mu.Lock()
	defer r.m.unlock()
	_, err := r.m.refreshBackgroundHold(r.ctx)
	return err
}

func (r *backgroundHoldRig) wantRetry(want bool) {
	r.t.Helper()
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	a, armed := r.m.timers[TimerHoldReread]
	if armed != want || r.m.holdReadOwed != want {
		r.t.Fatalf("hold retry armed %t, owed %t, want %t", armed, r.m.holdReadOwed, want)
	}
	if armed && (a.deliveryID != "" || a.generation != r.m.claim.Generation) {
		r.t.Fatalf("retry %+v, want the current generation and no delivery id", a)
	}
}

func TestAReportedBackgroundHoldIsRecordedOnTheHeldTask(t *testing.T) {
	for _, self := range []bool{false, true} {
		t.Run(map[bool]string{false: "another role", true: "own work"}[self], func(t *testing.T) {
			r := newBackgroundHoldRig(t)
			if self {
				r.activity.Holder = testerToken
			}
			r.activity.Kinds = []string{"subagent", "unknown", "async-job", "subagent"}
			hold := r.open()
			if hold.Holder != r.activity.Holder || hold.HolderGeneration != 7 || !hold.Since.Equal(r.activity.Since) || hold.Episode == "" || !hold.NoticeQueued || !slices.Equal(hold.Kinds, []string{"async-job", "subagent"}) {
				t.Fatalf("stored hold = %+v, want the report's holder, launch, sorted known kinds and start, with a queued episode", hold)
			}
			if r.reads != 2 || len(r.notices) != 1 {
				t.Fatalf("reads %d, notices %+v, want two reads and one notice", r.reads, r.notices)
			}
			n := r.notices[0]
			if n.DeliveryID != "held-phase" || n.Phase != phase.Testing || n.Self != self || n.Holder != hold.Holder || n.HolderGeneration != hold.HolderGeneration || n.Episode != hold.Episode || !n.Since.Equal(hold.Since) || !slices.Equal(n.Kinds, hold.Kinds) {
				t.Fatalf("notice %+v does not name hold %+v (self %t)", n, hold, self)
			}
			r.wantRetry(false)
		})
	}
}

func TestARefreshedReportKeepsTheHoldsEpisodeAndStart(t *testing.T) {
	for _, rotate := range []bool{false, true} {
		t.Run(map[bool]string{false: "refresh", true: "take the task back"}[rotate], func(t *testing.T) {
			r := newBackgroundHoldRig(t)
			before := r.open()
			published := r.m.Published().Pending.BackgroundHold
			writes := len(r.store.deliveryLog())
			if rotate {
				r.m.mu.Lock()
				err := r.m.takeBackPending(r.ctx, false)
				r.m.unlock()
				if err != nil {
					t.Fatal(err)
				}
				if r.pending().ID == "held-phase" {
					t.Fatal("takeBackPending did not rotate the task id")
				}
				writes++
			}
			r.activity.Since = r.activity.Since.Add(time.Minute)
			if err := r.refresh(); err != nil {
				t.Fatal(err)
			}
			if got := r.storedHold(); !reflect.DeepEqual(got, before) || got != published {
				t.Fatalf("refreshed hold = %+v, original %+v, want the immutable episode and start", got, before)
			}
			if len(r.store.deliveryLog()) != writes || len(r.notices) != 1 {
				t.Fatalf("refresh wrote deliveries %v or asked notices %+v again", r.store.deliveryLog(), r.notices)
			}
		})
	}
}

func TestAChangedHolderOrKindsStartsANewEpisode(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*backgroundHoldRig)
		same   bool
	}{
		{"holder", func(r *backgroundHoldRig) { r.activity.Holder = testerToken }, false},
		{"generation", func(r *backgroundHoldRig) { r.activity.HolderGeneration++ }, false},
		{"kinds grow", func(r *backgroundHoldRig) {
			r.activity.Kinds = append(slices.Clone(r.activity.Kinds), "claude-background-task")
		}, false},
		{"kinds shrink", func(r *backgroundHoldRig) { r.activity.Kinds = []string{"subagent"} }, false},
		{"kinds reordered", func(r *backgroundHoldRig) { r.activity.Kinds = []string{"async-job", "subagent", "async-job"} }, true},
		{"no known kinds", func(r *backgroundHoldRig) { r.activity.Kinds = nil }, false},
		{"clear and re-entry", func(r *backgroundHoldRig) {
			activity := r.activity
			r.activity = AdoptionBackgroundHold{}
			if err := r.refresh(); err != nil {
				t.Fatal(err)
			}
			r.activity = activity
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newBackgroundHoldRig(t)
			before := r.open()
			copyBefore := *before
			copyBefore.Kinds = slices.Clone(before.Kinds)
			row.change(r)
			r.activity.Since = r.activity.Since.Add(time.Minute)
			if err := r.refresh(); err != nil {
				t.Fatal(err)
			}
			after := r.storedHold()
			if (after.Episode == before.Episode) != row.same {
				t.Fatalf("episode before %s, after %s, same want %t", before.Episode, after.Episode, row.same)
			}
			wantNotices := 2
			if row.same {
				wantNotices = 1
			} else if !after.Since.Equal(r.activity.Since) {
				t.Fatalf("new start %s, want %s", after.Since, r.activity.Since)
			}
			if len(r.notices) != wantNotices {
				t.Fatalf("notices %+v, want %d", r.notices, wantNotices)
			}
			if !reflect.DeepEqual(*before, copyBefore) {
				t.Fatalf("published pointer changed in place: %+v, was %+v", before, copyBefore)
			}
		})
	}
}

func TestTheHoldGoesWhenTheBackgroundReadFindsNone(t *testing.T) {
	for _, suspended := range []bool{false, true} {
		t.Run(map[bool]string{false: "adoption no-hold branch", true: "suspended task stays pending"}[suspended], func(t *testing.T) {
			r := newBackgroundHoldRig(t)
			before := r.open()
			if suspended {
				r.must(RequestSuspend{Claim: r.token, By: SuspendedByOperator})
			}
			r.activity = AdoptionBackgroundHold{}
			if suspended {
				if err := r.refresh(); err != nil {
					t.Fatal(err)
				}
			} else {
				r.must(IssueTurnEnded{Claim: r.token})
			}
			p := r.store.load(r.token).Pending
			if p == nil || p.BackgroundHold != nil {
				t.Fatalf("stored task %+v, want its hold cleared", p)
			}
			if before.Holder == "" || before.Episode == "" {
				t.Fatal("clearing mutated the earlier published hold")
			}
			if suspended {
				r.wantPrompts(0)
			} else {
				r.wantPrompts(1)
			}
		})
	}
}

func TestAHoldAsksForOneNoticeForEachEpisode(t *testing.T) {
	t.Run("one notice line and one ask per episode", func(t *testing.T) {
		r := newBackgroundHoldRig(t)
		first := r.open()
		for range 3 {
			if err := r.refresh(); err != nil {
				t.Fatal(err)
			}
		}
		const line = "supervise: queued a notice to the claim whose background work holds this phase task"
		if lines := r.logs.lines(line); len(lines) != 1 {
			t.Fatalf("notice lines %v, want one", lines)
		}
		records := r.records.of(line)
		if len(records) != 1 || records[0].level != slog.LevelInfo {
			t.Fatalf("notice records %+v, want one Info line", records)
		}
		for _, key := range []string{"delivery", "issue", "holder", "kinds", "since", "episode"} {
			if _, ok := records[0].attr(key); !ok {
				t.Errorf("notice line has no %s", key)
			}
		}
		r.activity.HolderGeneration++
		if err := r.refresh(); err != nil {
			t.Fatal(err)
		}
		if len(r.notices) != 2 || r.notices[0].Episode != first.Episode || r.notices[1].Episode == first.Episode {
			t.Fatalf("notices %+v, want one per distinct episode", r.notices)
		}
	})
	t.Run("three failures log once and the first success queues", func(t *testing.T) {
		r := newBackgroundHoldRig(t)
		r.noticeErr = errors.New("outbox unavailable")
		before := r.open()
		for range 2 {
			if err := r.refresh(); err != nil {
				t.Fatal(err)
			}
		}
		if before.NoticeQueued || len(r.notices) != 3 {
			t.Fatalf("hold %+v, notice calls %d, want three failed attempts", before, len(r.notices))
		}
		lines := r.records.of("supervise: could not queue the background hold notice")
		if len(lines) != 1 || lines[0].level != slog.LevelWarn {
			t.Fatalf("failures logged %+v, want one Warn", lines)
		}
		r.noticeErr = nil
		if err := r.refresh(); err != nil {
			t.Fatal(err)
		}
		if !r.storedHold().NoticeQueued || before.NoticeQueued || len(r.notices) != 4 {
			t.Fatalf("notice success did not write a fresh queued pointer: stored %+v, before %+v, attempts %d", r.storedHold(), before, len(r.notices))
		}
	})
	t.Run("a failed record write asks nothing", func(t *testing.T) {
		r := newBackgroundHoldRig(t)
		// Queue the task first: this failure must be of the hold record, not its admission.
		r.m.mu.Lock()
		r.m.claim.Pending = &Delivery{ID: "held-phase", Task: "test the branch", Phase: phase.Testing, QueuedAt: r.clock.Now()}
		if err := r.m.putPending(r.ctx); err != nil {
			t.Fatal(err)
		}
		r.m.unlock()
		r.store.fail("PutDelivery", brokenConnection())
		if err := r.refresh(); err == nil {
			t.Fatal("record write unexpectedly succeeded")
		}
		if len(r.notices) != 0 || r.store.load(r.token).Pending.BackgroundHold != nil {
			t.Fatal("failed record write queued a notice or wrote a hold")
		}
		r.store.fail("PutDelivery", nil)
		r.advance(testProbe)
		if !r.storedHold().NoticeQueued || len(r.notices) != 1 {
			t.Fatalf("retry did not queue its one notice: %+v", r.notices)
		}
	})
	t.Run("a failed queued mark does not log a second notice", func(t *testing.T) {
		r := newBackgroundHoldRig(t)
		r.noticeHook = func() { r.store.fail("PutDelivery", brokenConnection()) }
		if err := r.deliver(); err == nil {
			t.Fatal("queued-mark write unexpectedly succeeded")
		}
		if r.storedHold().NoticeQueued {
			t.Fatal("failed queued mark reached the store")
		}
		r.noticeHook = nil
		r.store.fail("PutDelivery", nil)
		r.advance(testProbe)
		if !r.storedHold().NoticeQueued || len(r.logs.lines("supervise: queued a notice to the claim whose background work holds this phase task")) != 1 {
			t.Fatal("retry lost the queued mark or logged another notice")
		}
		// A crash before the queued mark lands asks the durable episode key again. The
		// outbox answers already queued, so this second boot logs no second written notice.
		row := r.store.load(r.token)
		next := *row.Pending.BackgroundHold
		next.NoticeQueued = false
		row.Pending.BackgroundHold = &next
		if err := r.store.PutDelivery(r.ctx, r.token, *row.Pending); err != nil {
			t.Fatal(err)
		}
		r.restart()
		if err := r.refresh(); err != nil {
			t.Fatal(err)
		}
		if !r.storedHold().NoticeQueued || len(r.notices) != 2 || len(r.logs.lines("supervise: queued a notice to the claim whose background work holds this phase task")) != 1 {
			t.Fatal("restart did not reuse the queued episode without another notice line")
		}
	})
}

func TestAnAwaitedReportRecordsNoHoldAndAsksForNoNotice(t *testing.T) {
	r := newBackgroundHoldRig(t)
	r.activity.AwaitingReport = true
	r.activity.RetryAt = r.clock.Now().Add(reportGrace)
	if err := r.deliver(); err != nil {
		t.Fatal(err)
	}
	if p := r.store.load(r.token).Pending; p == nil || p.BackgroundHold != nil || len(r.notices) != 0 {
		t.Fatalf("awaited report stored %+v and asked notices %+v, want neither hold nor notice", p, r.notices)
	}
	if !r.armed(TimerAdoptionRetry) {
		t.Fatal("missing-report grace lost its retry timer")
	}
	r.wantRetry(false)
}

func TestTheRecordedHolderStaysWhileItStillReportsRunning(t *testing.T) {
	r := newBackgroundHoldRig(t)
	before := r.open()
	if !slices.Equal(r.recorded, []claim.Token{"", testToken}) {
		t.Fatalf("initial holder preferences %v, want none then the published holder", r.recorded)
	}
	r.restart()
	if err := r.refresh(); err != nil {
		t.Fatal(err)
	}
	if r.recorded[len(r.recorded)-1] != testToken || r.storedHold().Episode != before.Episode || len(r.notices) != 1 {
		t.Fatalf("restored holder preference %v, hold %+v, notices %+v", r.recorded, r.storedHold(), r.notices)
	}
}

// clearDuringHoldWrite stores the clear before the writer publishes the new record. The other
// order is the read hook below: it sees the published record before storing the clear.
type clearDuringHoldWrite struct {
	Store
	clear func()
}

func (s *clearDuringHoldWrite) PutDelivery(ctx context.Context, token claim.Token, d Delivery) error {
	err := s.Store.PutDelivery(ctx, token, d)
	if err == nil && d.BackgroundHold != nil && s.clear != nil {
		s.clear()
		s.clear = nil
	}
	return err
}

// A clear stored while a decision writes a new record is seen by one of the two: the opened record
// of a delivery, and a record the BackgroundHoldCleared row replaces in a suspended claim, where no
// later event, sweep or timer would read the hold again.
func TestAClearStoredWhileTheHoldIsWrittenStillClearsIt(t *testing.T) {
	for _, replacing := range []bool{false, true} {
		t.Run(map[bool]string{false: "opened record", true: "replaced suspended record"}[replacing], func(t *testing.T) {
			for _, beforePublish := range []bool{true, false} {
				t.Run(map[bool]string{true: "clear stored before publish", false: "clear stored after publish"}[beforePublish], func(t *testing.T) {
					r := newBackgroundHoldRig(t)
					var prior *BackgroundHold
					if replacing {
						prior = r.open()
						r.must(RequestSuspend{Claim: r.token, By: SuspendedByOperator})
						r.activity.HolderGeneration++
					}
					reads, notices := r.reads, len(r.notices)
					if beforePublish {
						r.m.deps.Store = &clearDuringHoldWrite{Store: r.store, clear: func() { r.activity = AdoptionBackgroundHold{} }}
					}
					r.readHook = func(n int) {
						if n != reads+2 {
							return
						}
						p := r.m.Published().Pending
						if p == nil || p.BackgroundHold == nil || (prior != nil && p.BackgroundHold.Episode == prior.Episode) {
							t.Fatal("second read ran before publishing the new hold")
						}
						if !beforePublish {
							r.activity = AdoptionBackgroundHold{}
						}
					}
					var err error
					if replacing {
						err = r.handle(BackgroundHoldCleared{Claim: r.token, Holder: prior.Holder, HolderGeneration: prior.HolderGeneration})
					} else {
						err = r.deliver()
					}
					if err != nil {
						t.Fatal(err)
					}
					if p := r.store.load(r.token).Pending; p == nil || p.BackgroundHold != nil {
						t.Fatalf("new hold survived the stored clear: %+v", p)
					}
					if r.reads != reads+2 || len(r.notices) != notices {
						t.Fatalf("reads %d, notices %+v, want second-read clear and no new notice", r.reads, r.notices)
					}
					prompts := 1
					if replacing {
						prompts = 0
					}
					r.wantPrompts(prompts)
					r.wantRetry(false)
				})
			}
		})
	}
}

func TestAChangedHoldDuringPublicationReconcilesTheCurrentEpisode(t *testing.T) {
	for _, replacing := range []bool{false, true} {
		t.Run(map[bool]string{false: "opened record", true: "replaced suspended record"}[replacing], func(t *testing.T) {
			for _, row := range []struct {
				name   string
				change func(*AdoptionBackgroundHold)
				kinds  []string
				same   bool
			}{
				{"holder", func(h *AdoptionBackgroundHold) { h.Holder = testerToken }, []string{"async-job", "subagent"}, false},
				{"generation", func(h *AdoptionBackgroundHold) { h.HolderGeneration++ }, []string{"async-job", "subagent"}, false},
				{"kinds grow", func(h *AdoptionBackgroundHold) {
					h.Kinds = []string{"subagent", "claude-background-task", "async-job"}
				}, []string{"async-job", "claude-background-task", "subagent"}, false},
				{"kinds shrink", func(h *AdoptionBackgroundHold) { h.Kinds = []string{"subagent"} }, []string{"subagent"}, false},
				{"no known kinds", func(h *AdoptionBackgroundHold) { h.Kinds = []string{"unknown"} }, nil, false},
				{"kinds reordered", func(h *AdoptionBackgroundHold) {
					h.Kinds = []string{"async-job", "unknown", "subagent", "async-job"}
				}, []string{"async-job", "subagent"}, true},
			} {
				t.Run(row.name, func(t *testing.T) {
					r := newBackgroundHoldRig(t)
					if replacing {
						r.open()
						r.must(RequestSuspend{Claim: r.token, By: SuspendedByOperator})
						r.activity.HolderGeneration++
					}
					reads, notices := r.reads, len(r.notices)
					start := r.activity.Since
					var first *BackgroundHold
					r.readHook = func(n int) {
						if n == reads+2 {
							first = r.m.Published().Pending.BackgroundHold
							if first == nil || first.Holder != r.activity.Holder || first.HolderGeneration != r.activity.HolderGeneration || first.NoticeQueued {
								t.Fatalf("reread preceded publication of the new episode: %+v", first)
							}
							row.change(&r.activity)
							r.activity.Since = start.Add(time.Minute)
						}
						if n == reads+3 {
							published := r.m.Published().Pending.BackgroundHold
							if published == nil || published.Holder != r.activity.Holder || published.HolderGeneration != r.activity.HolderGeneration || !slices.Equal(published.Kinds, row.kinds) || published.Episode == first.Episode {
								t.Fatalf("replacement reread preceded publication of the current episode: %+v", published)
							}
						}
					}
					var err error
					if replacing {
						err = r.refresh()
					} else {
						err = r.deliver()
					}
					if err != nil {
						t.Fatal(err)
					}
					after := r.storedHold()
					if after.Holder != r.activity.Holder || after.HolderGeneration != r.activity.HolderGeneration || !slices.Equal(after.Kinds, row.kinds) || !after.NoticeQueued {
						t.Fatalf("stored hold %+v does not match the current running report %+v", after, r.activity)
					}
					since := r.activity.Since
					wantReads := reads + 3
					if row.same {
						since, wantReads = start, reads+2
					}
					if (after.Episode == first.Episode) != row.same || !after.Since.Equal(since) || first.NoticeQueued {
						t.Fatalf("episode before %+v, after %+v, want same %t and start %s without mutating the published record", first, after, row.same, since)
					}
					if r.reads != wantReads || len(r.notices) != notices+1 {
						t.Fatalf("reads %d, notices %+v, want %d reads and only the current episode's notice", r.reads, r.notices[notices:], wantReads)
					}
					notice := r.notices[notices]
					if notice.Holder != after.Holder || notice.HolderGeneration != after.HolderGeneration || !slices.Equal(notice.Kinds, after.Kinds) || notice.Episode != after.Episode || !notice.Since.Equal(after.Since) {
						t.Fatalf("notice %+v does not name the reconciled episode %+v", notice, after)
					}
					r.wantRetry(false)
					r.wantPrompts(0)
				})
			}
		})
	}
}

func TestAChangingHoldIsReconciledBeforeAnyNotice(t *testing.T) {
	r := newBackgroundHoldRig(t)
	r.open()
	r.must(RequestSuspend{Claim: r.token, By: SuspendedByOperator})
	r.activity.HolderGeneration++
	reads, notices := r.reads, len(r.notices)
	var episodes []string
	r.readHook = func(n int) {
		if n <= reads+1 {
			return
		}
		published := r.m.Published().Pending.BackgroundHold
		kinds := (claim.BackgroundWork{Kinds: r.activity.Kinds}).KnownKinds()
		slices.Sort(kinds)
		if published == nil || published.Holder != r.activity.Holder || published.HolderGeneration != r.activity.HolderGeneration || !slices.Equal(published.Kinds, kinds) || !published.Since.Equal(r.activity.Since) || published.NoticeQueued || slices.Contains(episodes, published.Episode) {
			t.Fatalf("reread %d did not find its newly published episode: %+v, report %+v", n, published, r.activity)
		}
		episodes = append(episodes, published.Episode)
		switch n - reads {
		case 2:
			r.activity.Holder = testerToken
		case 3:
			r.activity.HolderGeneration++
		case 4:
			r.activity.Kinds = []string{"claude-background-task"}
		}
		if n < reads+5 {
			r.activity.Since = r.activity.Since.Add(time.Minute)
		}
	}
	if err := r.refresh(); err != nil {
		t.Fatal(err)
	}
	after := r.storedHold()
	if r.reads != reads+5 || len(episodes) != 4 || len(r.notices) != notices+1 || r.notices[notices].Episode != after.Episode || after.Episode != episodes[3] || !after.NoticeQueued {
		t.Fatalf("reads %d, episodes %v, notices %+v, stored %+v; want only the final running episode's notice", r.reads, episodes, r.notices[notices:], after)
	}
	r.wantRetry(false)
	r.wantPrompts(0)
}

func TestAChangingHoldThatMeetsItsDeadlineIsTriedAgain(t *testing.T) {
	r := newBackgroundHoldRig(t)
	r.open()
	r.must(RequestSuspend{Claim: r.token, By: SuspendedByOperator})
	r.activity.HolderGeneration++
	reads, notices := r.reads, len(r.notices)
	ctx, pass, cancel := testwait.StandInDeadline(r.ctx)
	defer cancel()
	read := r.m.deps.IssueBackgroundWork
	var deadline time.Time
	r.readHook = func(n int) {
		if n > reads+1 {
			r.activity.HolderGeneration++
		}
	}
	r.m.deps.IssueBackgroundWork = func(reading context.Context, issue string, recorded claim.Token) (AdoptionBackgroundHold, error) {
		activity, err := read(reading, issue, recorded)
		if r.reads > reads+1 {
			at, bounded := reading.Deadline()
			if !bounded || (!deadline.IsZero() && !at.Equal(deadline)) {
				t.Fatalf("replacement deadline %s (bounded %t), want the shared deadline %s", at, bounded, deadline)
			}
			deadline = at
		}
		if r.reads == reads+4 {
			pass(nil)
			<-reading.Done()
			// The read answers as the deadline expires. The reconciliation itself must
			// stop, even when this dependency has not returned the deadline's error.
		}
		return activity, err
	}
	r.m.mu.Lock()
	_, err := r.m.refreshBackgroundHold(ctx)
	r.m.unlock()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("changing hold returned %v, want the reconciliation deadline", err)
	}
	if r.reads != reads+4 || len(r.notices) != notices || r.storedHold().NoticeQueued {
		t.Fatalf("unfinished reconciliation read %d times and queued notices %+v; want a retained record and no new notice", r.reads, r.notices[notices:])
	}
	r.wantRetry(true)
	r.m.deps.IssueBackgroundWork, r.readHook = read, nil
	r.advance(testProbe)
	after := r.storedHold()
	if after.HolderGeneration != r.activity.HolderGeneration || !after.NoticeQueued || len(r.notices) != notices+1 || r.notices[notices].Episode != after.Episode {
		t.Fatalf("timer did not reconcile the current episode and queue only its notice: hold %+v, notices %+v", after, r.notices[notices:])
	}
	r.wantRetry(false)
	r.wantPrompts(0)
}

func TestALaunchThatStopsCountingAsksOnceForItsHoldsToEnd(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*Machine)
		ends   bool
	}{
		{"runs nothing", func(m *Machine) { m.claim.State = StateSuspended }, true},
		{"process gone", func(m *Machine) { m.processGone = true }, true},
		{"death charged", func(m *Machine) { m.claim.DeathCharged = true }, true},
		{"generation moves", func(m *Machine) { m.claim.Generation++ }, true},
		{"still counts", func(m *Machine) { m.claim.LastReady = m.claim.LastReady.Add(time.Second) }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newHarness(t)
			h.reach(StateReady)
			generation := h.generation()
			var ended []uint64
			h.m.deps.BackgroundLaunchEnded = func(holder claim.Token, g uint64) {
				if holder != h.token || h.m.mu.TryLock() {
					t.Fatal("launch-end callback did not run for its holder under mu")
				}
				current := h.m.current()
				if got := h.m.Published(); !reflect.DeepEqual(backgroundLaunchOf(&got), backgroundLaunchOf(&current)) {
					t.Fatal("launch end preceded publication")
				}
				ended = append(ended, g)
			}
			h.m.mu.Lock()
			row.change(h.m)
			h.m.unlock()
			// A second accepted decision of the same launch reports no second end.
			h.m.mu.Lock()
			h.m.unlock()
			want := []uint64(nil)
			if row.ends {
				want = []uint64{generation}
			}
			if !slices.Equal(ended, want) {
				t.Fatalf("ended launches %v, want %v", ended, want)
			}
		})
	}
	t.Run("starts with no counted launch", func(t *testing.T) {
		h := newHarness(t)
		calls := 0
		h.m.deps.BackgroundLaunchEnded = func(claim.Token, uint64) { calls++ }
		h.m.mu.Lock()
		h.m.unlock()
		if calls != 0 {
			t.Fatalf("queued machine reported %d launch ends", calls)
		}
	})
	for _, owedRead := range []bool{false, true} {
		t.Run(map[bool]string{false: "refused suspension keeps the counted baseline", true: "no end until the owed read publishes"}[owedRead], func(t *testing.T) {
			h, s := refusingHarness(t, queuedClaim())
			h.reach(StateReady)
			generation := h.generation()
			var ended []uint64
			h.m.deps.BackgroundLaunchEnded = func(_ claim.Token, g uint64) { ended = append(ended, g) }
			if owedRead {
				h.store.fail("ReadClaim", brokenConnection())
			}
			s.refuseCalls("PutClaim")
			if err := h.handle(RequestSuspend{Claim: h.token, By: SuspendedByOperator}); !errors.Is(err, s.err) {
				t.Fatalf("suspend returned %v, want refusal %v", err, s.err)
			}
			if len(ended) != 0 {
				t.Fatalf("refused suspension reported ends %v", ended)
			}
			if owedRead {
				if h.m.rereadOwed == "" {
					t.Fatal("read was not left owed")
				}
				h.store.fail("ReadClaim", nil)
				// The next accepted read discovers that another writer ended this launch.
				row := h.store.load(h.token)
				row.State = StateSuspended
				if err := h.store.PutClaim(h.ctx, row); err != nil {
					t.Fatal(err)
				}
				h.advance(testProbe)
				if !slices.Equal(ended, []uint64{generation}) {
					t.Fatalf("ends after accepted reread %v, want launch %d once", ended, generation)
				}
			}
		})
	}
}

func TestAFailedHoldReadIsTriedAgain(t *testing.T) {
	for _, cause := range []string{"read", "notice", "withheld clear", "withheld replacement", "let-go"} {
		t.Run(cause, func(t *testing.T) {
			r := newBackgroundHoldRig(t)
			r.open()
			r.must(RequestSuspend{Claim: r.token, By: SuspendedByOperator})
			switch cause {
			case "read", "let-go":
				r.readErr = errors.New("report unavailable")
			case "notice":
				r.activity.HolderGeneration++
				r.noticeErr = errors.New("outbox unavailable")
			case "withheld clear", "withheld replacement":
				r.m.mu.Lock()
				r.m.writesWaitUntil = r.clock.Now().Add(testProbe)
				r.m.mu.Unlock()
				if cause == "withheld clear" {
					r.activity = AdoptionBackgroundHold{}
				} else {
					r.activity.HolderGeneration++
				}
			}
			err := r.refresh()
			if cause != "notice" && err == nil {
				t.Fatal("unfinished hold step unexpectedly succeeded")
			}
			r.wantRetry(true)
			if cause == "withheld replacement" && len(r.notices) != 1 {
				t.Fatal("withheld replacement queued its notice before its write landed")
			}
			if cause == "let-go" {
				r.m.mu.Lock()
				r.m.letGo(r.ctx, "the test releases the process after a failed hold read")
				r.m.unlock()
				r.wantRetry(true)
			}
			r.readErr, r.noticeErr = nil, nil
			if cause == "read" || cause == "let-go" {
				r.activity = AdoptionBackgroundHold{}
			}
			r.advance(testProbe)
			stored := r.store.load(r.token).Pending
			if stored == nil {
				t.Fatal("retry retired the suspended task")
			}
			if cause == "notice" || cause == "withheld replacement" {
				if stored.BackgroundHold == nil || !stored.BackgroundHold.NoticeQueued || stored.BackgroundHold.HolderGeneration != r.activity.HolderGeneration {
					t.Fatalf("retry did not finish the replacement and notice: %+v", stored)
				}
			} else if stored.BackgroundHold != nil {
				t.Fatalf("timer did not clear the stored hold: %+v", stored.BackgroundHold)
			}
			r.wantRetry(false)
			r.wantPrompts(0)
		})
	}
	t.Run("rotated id and a let-out try's new generation", func(t *testing.T) {
		r := newBackgroundHoldRig(t)
		r.open()
		r.must(RequestSuspend{Claim: r.token, By: SuspendedByOperator})
		r.readErr = errors.New("report unavailable")
		if err := r.refresh(); err == nil {
			t.Fatal("hold read unexpectedly succeeded")
		}
		oldGeneration := r.generation()
		r.m.mu.Lock()
		if err := r.m.takeBackPending(r.ctx, false); err != nil {
			t.Fatal(err)
		}
		// A held try has already let its old process go. Letting the try out writes the new
		// generation without disarmAll; the old-generation retry entry must not hide its retry.
		held := r.m.heldTryWake(launchTry{}, "")
		if err := held.run(r.ctx); err != nil {
			t.Fatal(err)
		}
		r.m.unlock()
		if r.pending().ID == "held-phase" || r.generation() != oldGeneration+1 {
			t.Fatal("take-back and let-out try did not move id and generation")
		}
		r.wantRetry(true)
		r.readErr = nil
		r.activity = AdoptionBackgroundHold{}
		r.advance(testProbe)
		if r.store.load(r.token).Pending.BackgroundHold != nil {
			t.Fatal("old-generation timer entry fenced out the new retry")
		}
		r.wantRetry(false)
	})
	for _, noTask := range []bool{false, true} {
		t.Run(map[bool]string{false: "record gone", true: "pending task gone"}[noTask], func(t *testing.T) {
			r := newBackgroundHoldRig(t)
			r.open()
			r.readErr = errors.New("report unavailable")
			if err := r.refresh(); err == nil {
				t.Fatal("hold read unexpectedly succeeded")
			}
			r.m.mu.Lock()
			if noTask {
				r.m.claim.Pending = nil
			} else {
				r.m.claim.Pending.BackgroundHold = nil
			}
			r.m.unlock()
			before := r.reads
			r.advance(testProbe)
			if r.reads != before {
				t.Fatal("timer read background work after the record went")
			}
			r.wantRetry(false)
		})
	}
	t.Run("another project's notice is never retried", func(t *testing.T) {
		r := newBackgroundHoldRig(t)
		r.noticeErr = ErrHoldNoticeRefused
		r.open()
		r.wantRetry(false)
		for range 3 {
			if err := r.refresh(); err != nil {
				t.Fatal(err)
			}
		}
		r.advance(testProbe)
		if len(r.notices) != 1 || len(r.logs.lines("could not queue the background hold notice")) != 1 {
			t.Fatalf("refused notice retried or relogged: %+v", r.notices)
		}
		r.wantRetry(false)
	})
	t.Run("owed claim read arms no hold timer", func(t *testing.T) {
		r := newBackgroundHoldRig(t)
		r.open()
		r.m.mu.Lock()
		r.m.holdReadOwed = true
		r.m.rereadOwed = "PutDelivery"
		r.m.unlock()
		if r.armed(TimerHoldReread) {
			t.Fatal("hold retry armed while an owed read would drop it")
		}
	})
}

// heldIn is the rig's tester in state, its phase task held by the recorded hold of the
// implementer's launch 7 (the rig's report), and that record. A state a claim sends from, or
// reaches through a turn or the operator's suspension, is reached through those events; any other
// is the row the store holds in that state, restored as a daemon start restores it.
func heldIn(t *testing.T, state ClaimState) (*backgroundHoldRig, *BackgroundHold) {
	t.Helper()
	r := newBackgroundHoldRig(t)
	if state == StateIdle {
		r.must(StreamTurnStart{Claim: r.token})
		r.must(StreamTurnEnd{Claim: r.token})
	}
	hold := r.open()
	switch state {
	case StateReady, StateIdle:
	case StateWorking:
		// A turn of the agent's own: the held task was never sent, so the turn is not its.
		r.must(StreamTurnStart{Claim: r.token})
	case StateSuspended:
		r.must(RequestSuspend{Claim: r.token, By: SuspendedByOperator})
	default:
		row := r.store.load(r.token)
		row.State = state
		if !slices.Contains(live, state) {
			row.Locator = nil
		}
		if err := r.store.PutClaim(r.ctx, StoredClaim(row)); err != nil {
			t.Fatal(err)
		}
		r.restart()
	}
	r.wantState(state)
	if p := r.store.load(r.token).Pending; p == nil || p.BackgroundHold == nil || p.BackgroundHold.Episode != hold.Episode {
		t.Fatalf("the %s claim's stored task is %+v, want the recorded hold %+v", state, p, hold)
	}
	return r, hold
}

// BackgroundHoldCleared reads a matching record's hold again in every state, which clears,
// replaces or keeps it as the read says, and only a claim that sends then sends, through the gates
// sendPending already holds, so a decision need not send. A record of another holder or launch, and
// a claim with no task, change nothing: no read, no write, no send.
func TestBackgroundHoldClearedDecidesInEveryState(t *testing.T) {
	cleared := BackgroundHoldCleared{Holder: testToken, HolderGeneration: 7}
	for _, state := range States() {
		sends := state == StateReady || state == StateIdle
		t.Run(string(state), func(t *testing.T) {
			t.Run("the hold ended", func(t *testing.T) {
				r, _ := heldIn(t, state)
				r.activity = AdoptionBackgroundHold{}
				reads := r.reads
				r.must(BackgroundHoldCleared{Claim: r.token, Holder: cleared.Holder, HolderGeneration: cleared.HolderGeneration})
				p := r.store.load(r.token).Pending
				if p == nil || p.BackgroundHold != nil {
					t.Fatalf("stored task %+v, want the task kept with its hold cleared", p)
				}
				if r.reads == reads {
					t.Fatal("the event did not read the hold again")
				}
				if sends {
					r.wantPrompts(1)
				} else {
					r.wantPrompts(0)
				}
				r.wantRetry(false)
			})
			t.Run("another holder now holds the task", func(t *testing.T) {
				r, before := heldIn(t, state)
				notices := len(r.notices)
				r.activity.Holder = testerToken
				r.activity.Since = r.activity.Since.Add(time.Minute)
				r.must(BackgroundHoldCleared{Claim: r.token, Holder: cleared.Holder, HolderGeneration: cleared.HolderGeneration})
				after := r.storedHold()
				if after.Holder != testerToken || after.Episode == before.Episode || !after.Since.Equal(r.activity.Since) || !after.NoticeQueued {
					t.Fatalf("stored hold %+v, want a new episode of the held claim's own work, its notice queued", after)
				}
				if len(r.notices) != notices+1 || r.notices[notices].Holder != testerToken || r.notices[notices].Episode != after.Episode {
					t.Fatalf("notices %+v, want one of the new episode to its holder", r.notices[notices:])
				}
				r.wantPrompts(0)
			})
			t.Run("the same hold still stands", func(t *testing.T) {
				r, before := heldIn(t, state)
				notices, writes := len(r.notices), len(r.store.deliveryLog())
				r.must(BackgroundHoldCleared{Claim: r.token, Holder: cleared.Holder, HolderGeneration: cleared.HolderGeneration})
				if after := r.storedHold(); !reflect.DeepEqual(after, before) {
					t.Fatalf("stored hold %+v, want the standing episode %+v kept", after, before)
				}
				if len(r.notices) != notices || len(r.store.deliveryLog()) != writes {
					t.Fatalf("a standing hold asked notices %+v or wrote deliveries %v again", r.notices[notices:], r.store.deliveryLog()[writes:])
				}
				r.wantPrompts(0)
			})
			for _, other := range []struct {
				name string
				ev   BackgroundHoldCleared
			}{
				{"a record of another holder", BackgroundHoldCleared{Holder: testerToken, HolderGeneration: cleared.HolderGeneration}},
				{"a record of another launch", BackgroundHoldCleared{Holder: cleared.Holder, HolderGeneration: cleared.HolderGeneration - 1}},
			} {
				t.Run(other.name, func(t *testing.T) {
					r, before := heldIn(t, state)
					r.activity = AdoptionBackgroundHold{}
					reads, writes := r.reads, len(r.store.deliveryLog())
					other.ev.Claim = r.token
					r.must(other.ev)
					if after := r.storedHold(); !reflect.DeepEqual(after, before) {
						t.Fatalf("stored hold %+v, want %+v untouched", after, before)
					}
					if r.reads != reads || len(r.store.deliveryLog()) != writes {
						t.Fatalf("an event for another hold read %d times or wrote %v", r.reads-reads, r.store.deliveryLog()[writes:])
					}
					r.wantPrompts(0)
				})
			}
		})
	}
	// The gates sendPending holds still hold the task in a state that sends: the record goes, and
	// the task waits for what holds it.
	for _, gate := range []struct {
		name string
		set  func(*backgroundHoldRig)
	}{
		{"another claim's turn", func(r *backgroundHoldRig) {
			r.m.deps.IssueInTurn = func(string, claim.Token) (claim.Token, bool) { return "legion-LEGION-209-reviewer", true }
		}},
		{"a project pause", func(r *backgroundHoldRig) {
			r.m.deps.Paused = func() (int64, bool) { return 1, true }
		}},
	} {
		t.Run(string(StateReady)+" under "+gate.name, func(t *testing.T) {
			r, _ := heldIn(t, StateReady)
			gate.set(r)
			r.activity = AdoptionBackgroundHold{}
			r.must(BackgroundHoldCleared{Claim: r.token, Holder: cleared.Holder, HolderGeneration: cleared.HolderGeneration})
			if p := r.store.load(r.token).Pending; p == nil || p.BackgroundHold != nil {
				t.Fatalf("stored task %+v, want its hold cleared", p)
			}
			r.wantPrompts(0)
			r.wantCalls("AdoptWorkingCopy", 0)
		})
	}
	t.Run("no pending task", func(t *testing.T) {
		r := newBackgroundHoldRig(t)
		reads, writes := r.reads, len(r.store.deliveryLog())
		r.must(BackgroundHoldCleared{Claim: r.token, Holder: cleared.Holder, HolderGeneration: cleared.HolderGeneration})
		if r.reads != reads || len(r.store.deliveryLog()) != writes || r.store.load(r.token).Pending != nil {
			t.Fatal("an event for a claim with no task read or wrote something")
		}
		r.wantPrompts(0)
	})
}

// A machine waiting for the read of its row after a refused claim write drops every event, the
// BackgroundHoldCleared of a hold that has ended among them, and nothing posts it again. So the
// read that lands reads the recorded hold again; its clear waits out the window that read opens,
// and at the window's end, with no other event, the row the store holds has no record.
func TestAnOwedReadThatLandsReadsTheHoldAgain(t *testing.T) {
	r := newBackgroundHoldRig(t)
	hold := r.open()
	refusing := &refusingStore{memStore: r.store, err: checkRefusal(), now: r.clock.Now}
	r.m.deps.Store = refusing
	refusing.refuseWhere(func(method string, _ Claim) bool {
		return method == "PutClaim" || method == "PutClaimAndDelivery" || method == "PutDelivery"
	})
	r.store.fail("ReadClaim", brokenConnection())
	if err := r.handle(RequestSuspend{Claim: r.token, By: SuspendedByOperator}); !errors.Is(err, refusing.err) {
		t.Fatalf("suspend returned %v, want the refusal %v", err, refusing.err)
	}
	r.m.mu.Lock()
	owed := r.m.rereadOwed
	r.m.mu.Unlock()
	if owed == "" {
		t.Fatal("the read of the row was not left owed")
	}
	r.activity = AdoptionBackgroundHold{}
	reads := r.reads
	r.must(BackgroundHoldCleared{Claim: r.token, Holder: hold.Holder, HolderGeneration: hold.HolderGeneration})
	if r.reads != reads {
		t.Fatal("the machine read the hold while the read of its row was owed")
	}

	refusing.refuseWhere(nil)
	r.store.fail("ReadClaim", nil)
	r.advance(testProbe)
	if r.reads == reads {
		t.Fatal("the read that landed did not read the hold again")
	}
	if p := r.store.load(r.token).Pending; p == nil || p.BackgroundHold == nil || p.BackgroundHold.Episode != hold.Episode {
		t.Fatalf("stored task %+v, want the record kept while the window holds the clear back", p)
	}
	r.wantRetry(true)

	r.advance(testProbe)
	if p := r.store.load(r.token).Pending; p == nil || p.BackgroundHold != nil {
		t.Fatalf("stored task %+v after the window's end, want the task with no record", p)
	}
	r.wantRetry(false)
}
