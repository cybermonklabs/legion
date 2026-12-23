package daemon

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	envoytestwait "github.com/sjawhar/envoy/testwait"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// serializeRun is one run of TestAKeptFactAndARecorderSerializeOnThePullRequest: the recorder, and
// whether the recorder takes its keys first (the run recorder first).
type serializeRun struct {
	name     string
	recorder string
	row      *replayRow
}

// serializeSpec is the row of a run: the issue stands in merging, so the dequeue writes the
// merge-queue read, but for the handoff route's, which stands in implementing with its implementer
// mid-launch, and for the start read's, in implementing with its implementer's handoff recorded
// (the start reads the pull request of such a task by its branch, as it lists the branch of every
// begun task on which the record holds no open or merged pull request). Its facts take no fact
// lock.
func serializeSpec(name, recorder string) replayRowSpec {
	spec := replayRowSpec{name: name, at: phase.Merging, unserialized: true}
	switch recorder {
	case "handoff opened":
		spec.at, spec.implementer = phase.Implementing, true
	case "start read":
		spec.at = phase.Implementing
	}
	return spec
}

// awaitSerialized waits until the recorder's backend is queued on the pull request's identity
// lock or the recorder has committed. The test then lets the held fact go.
func (r *replayRow) awaitSerialized(what string, wait *replayIdentityWait) {
	t := r.t()
	t.Helper()
	if !envoytestwait.Holds(bootedReplayWait, 10*time.Millisecond, func() bool {
		return wait.observed(t, r.b.pool) || r.recorded()
	}) {
		t.Fatalf("%s neither waited on #%d's identity lock nor committed", what, r.number)
	}
}

// serializeEnds holds a run's end: the pull request recorded, the dequeue applied after the
// recording and nothing kept.
func (r *replayRow) serializeEnds(recorder string) {
	t := r.t()
	t.Helper()
	r.awaitRecorded("#" + r.key + " recorded by the " + recorder)
	r.settle()
	if got := r.kept(); len(got) != 0 {
		t.Fatalf("kept facts of #%d = %v, want none: the %s applied the kept dequeue", r.number, got, recorder)
	}
	if !slices.Contains(r.applies(), "dequeue") {
		t.Fatalf("the facts applied %q, want the dequeue among them", r.applies())
	}
	if r.spec.at == phase.Merging {
		if got := r.record().MergeQueueReads; got != 1 {
			t.Fatalf("%s's merge-queue reads = %d, want the dequeue's one", r.key, got)
		}
	}
}

// c-unrecorded-replay's serialization test, through startDaemon. A dequeue of a pull request the
// daemon does not record, newer than the recording, is held after its read finds the pull request
// unrecorded and before it writes its kept fact (it then holds the pull request's identity lock);
// a path that records the pull request then runs, once for each recorder: the read of a linked
// pull request and the read of a task's branches through the live outbox, the handoff route's
// opened (intake.OpenedRead, an implementer's completion through the API), the opened, and the two
// boot recorders, the start read (readIssuesAtStart) and the boot's read of links
// (DaemonBooted.Links), each on a boot of its own. One more run names the dequeue's repository by
// the other name of a configured rename pair, in another letter case than the recorder's; one
// more holds the recorder after it took its keys, and the dequeue's read waits on it. The facts of
// each run take no project barrier and no fact gate (testpg.TransactUnserialized), so only
// serialization on the pull request's identity can put the two in series. The test waits for the
// recorder's backend to queue or for the recording to commit before releasing the dequeue. The
// recorder must apply the dequeue, leaving nothing kept.
//
// The consumer hands out one message at a time at this head (C4 runs messages of different trees
// at once), so the opened from the stream cannot be in flight beside the held dequeue the stream
// delivers. That run applies the opened through the daemon's own apply (overrides.supervising, the
// workflow's handlers over its pool), at the stream position the stream stands at then, as the
// consumer would deliver it.
//
// Control: take legion_take_pull_request_keys out of ApplyFact, and each recorder commits while the
// dequeue is held; the dequeue then keeps its fact after the recording, no path applies it, and
// the run ends with a kept fact left. Key the lock on the repository as the fact spells it, and
// the run renamed fails the same way.
func TestAKeptFactAndARecorderSerializeOnThePullRequest(t *testing.T) {
	t.Parallel()
	t.Run("paths", func(t *testing.T) {
		b := newReplayBoot(t)
		// The pair names the repository it moved to as GitHub spells it, which is the spelling
		// Envoy's subjects carry and so the one the daemon must hear it under; the record keeps the
		// name it moved from, in another letter case.
		from, to := "acme/u1from9065", "ACME/U1To9065"
		b.cfg.RepositoryRenames = ghrepo.MustRenames(ghrepo.MustRename(from, to))
		var runs []*serializeRun
		for _, recorder := range []string{"link read", "branch read", "handoff opened", "opened", "renamed", "recorder first"} {
			spec := serializeSpec(recorder, recorder)
			if recorder == "renamed" {
				spec.recordAs, spec.spellAs = from, to
			}
			run := &serializeRun{name: recorder, recorder: recorder, row: b.row(spec)}
			if recorder == "branch read" {
				run.row.seedOther()
			}
			runs = append(runs, run)
		}
		var lockTrace replayIdentityTrace
		b.boot(func(o *overrides) { o.storeTracer = &lockTrace })
		for _, run := range runs {
			t.Run(run.name, func(t *testing.T) {
				r := run.row
				r.runs(t)
				dequeue := r.eventID("dequeue")
				wait := &replayIdentityWait{number: r.number}
				switch run.recorder {
				case "recorder first":
					keys := r.hold("keys", replayIsRecorder)
					end := r.triggerRead("link read")
					keys.awaitReached(t, "the link read after its keys")
					wait.githubEventID = dequeue
					lockTrace.arm(wait)
					r.publishKind("dequeue", "")
					envoytestwait.WithinPolling(t, bootedReplayWait, 10*time.Millisecond, "the dequeue to wait on #"+r.key+"'s identity lock", func() bool {
						return wait.observed(t, r.b.pool)
					})
					keys.free()
					end()
					r.awaitMark("github", dequeue)
					wait.requireMarkBackend(t)
				case "opened":
					held := r.hold("kept-read", replayIsEvent(dequeue))
					r.pull.open()
					r.publishKind("dequeue", "")
					held.awaitReached(t, "the dequeue after its read")
					lockTrace.arm(wait)
					done := r.applyOpened()
					r.awaitSerialized("the opened", wait)
					held.free()
					if err := testwait.Receive(t, "the opened through the daemon's apply", done); err != nil {
						t.Fatalf("the opened through the daemon's apply: %v", err)
					}
					r.awaitMark("github", dequeue)
				default:
					recorder := map[string]string{"handoff opened": "handoff", "renamed": "link read"}[run.recorder]
					if recorder == "" {
						recorder = run.recorder
					}
					if recorder == "handoff" {
						r.connectImplementer()
					}
					read := r.hold("before", replayIsRecorder)
					end := r.triggerRead(recorder)
					read.awaitReached(t, "the "+run.recorder)
					held := r.hold("kept-read", replayIsEvent(dequeue))
					r.publishKind("dequeue", "")
					held.awaitReached(t, "the dequeue after its read")
					lockTrace.arm(wait)
					read.free()
					r.awaitSerialized("the "+run.recorder, wait)
					held.free()
					end()
					r.awaitMark("github", dequeue)
				}
				r.serializeEnds(run.recorder)
			})
		}
		t.Logf("the paths boot: boot %s: %s", b.bootTook.Round(time.Millisecond), replayRowTimes(b.rows))
	})
	// The two boot recorders run once, as the daemon boots: the start read reads the pull request of
	// a task whose implementer handed off with none recorded (readIssuesAtStart), and the boot's read
	// of links reads each link Dispatch shows (DaemonBooted.Links). Each is held at the start of its
	// apply, past the stream point it read, before the dequeue is stored, so the dequeue is newer
	// than the recording; the consumers are open by then (the intake stage precedes the runtime's
	// reads), so the dequeue is delivered while the recorder is held. The start read also lists the
	// branch of the boot links run's task, which runs in merging, finds the pull request open there
	// and records it (issuePullRequest), so that run holds the start read's opened until the run
	// ends: a second recorder left free would record the pull request before the dequeue reads it,
	// and the dequeue would then apply at once, with nothing to keep.
	for _, recorder := range []string{"start read", "boot links"} {
		t.Run(recorder, func(t *testing.T) {
			b := newReplayBoot(t)
			r := b.row(serializeSpec(recorder, recorder))
			r.runs(t)
			r.pull.open()
			isRecorder := replayIsOpenedRead
			switch recorder {
			case "start read":
				r.handedOff()
			case "boot links":
				r.pull.arm()
				b.showLinks(r)
				r.hold("before", replayIsOpenedRead)
				isRecorder = replayIsBoot
			}
			dequeue := r.eventID("dequeue")
			read := r.hold("before", isRecorder)
			held := r.hold("kept-read", replayIsEvent(dequeue))
			var lockTrace replayIdentityTrace
			b.bootUnwaited(func(o *overrides) { o.storeTracer = &lockTrace })
			read.awaitReached(t, "the "+recorder)
			r.publishKind("dequeue", "")
			held.awaitReached(t, "the dequeue after its read")
			wait := &replayIdentityWait{number: r.number}
			lockTrace.arm(wait)
			read.free()
			r.awaitSerialized("the "+recorder, wait)
			held.free()
			r.awaitMark("github", dequeue)
			r.serializeEnds(recorder)
			t.Logf("the %s boot: %s", recorder, b.bootTook.Round(time.Millisecond))
		})
	}
}

// applyOpened applies the opened of the row's pull request through the daemon's own apply
// (overrides.supervising), at the stream position the stream stands at now, on a goroutine of its
// own, and answers its error on the channel it returns.
func (r *replayRow) applyOpened() <-chan error {
	done := make(chan error, 1)
	point := r.b.streamPoint()
	fact := intake.PullRequestOpened{Repo: r.spelled, Number: r.number, Branch: r.branch, HeadSHA: r.head, Base: "main",
		URL: "https://github.com/" + r.spelled + "/pull/" + strconv.Itoa(r.number)}
	go func() {
		ctx := intake.WithStreamPositionForTests(context.Background(), r.b.cfg.Project, point, time.Now(), r.b.cfg.RepositoryRenames)
		_, err := r.b.applyFact(ctx, "github", r.eventID("opened"), fact)
		done <- err
	}()
	return done
}

// handedOff records that the row's implementer completed implementing at the row's head with no
// pull request recorded, the task the start reads the pull request of (readIssuesAtStart).
func (r *replayRow) handedOff() {
	t := r.t()
	t.Helper()
	if err := store.Transact(context.Background(), r.b.pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: r.key, Role: claim.RoleImplementer, Claim: r.implementer, HandoffCommit: r.head,
			Summary: "implemented", CompletedAt: time.Now().Add(-time.Minute)})
	}); err != nil {
		t.Fatalf("record %s's implementer's handoff: %v", r.key, err)
	}
}
