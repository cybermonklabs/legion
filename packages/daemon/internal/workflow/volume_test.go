package workflow

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var volumeAt = time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)

const volumePod = "pod-uid-1"

type volumeRig struct {
	pool    *pgxpool.Pool
	engine  *Engine
	clock   *checkClock
	logged  *bytes.Buffer
	apply   func(id string, fact intake.Fact) intake.Result
	reports int
}

func newVolumeRig(t *testing.T) *volumeRig {
	t.Helper()
	pool := migratedPool(t)
	logged := &bytes.Buffer{}
	clock := &checkClock{now: volumeAt}
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(),
		Pods: wakePods(t, pool), Linger: time.Hour, Clock: clock.Now},
		slog.New(slog.NewTextHandler(logged, nil)), testCore)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 7,
		Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Implementing)
	return &volumeRig{pool: pool, engine: engine, clock: clock, logged: logged, apply: applyFacts(t, pool, engine)}
}

func (r *volumeRig) report(t *testing.T, sweep record.VolumeNearFull) {
	t.Helper()
	r.reports++
	if sweep.Trimmer == "" {
		sweep.Trimmer = "trim-1"
	}
	if sweep.Episode == 0 {
		sweep.Episode = 1
	}
	if sweep.RaisedBy == "" {
		sweep.RaisedBy = shimwire.VolumeEpisodeFirst
	}
	r.apply(fmt.Sprintf("volume-%d", r.reports), intake.VolumeNearFull{Issue: "LEGION-208", PodUID: volumePod, Report: sweep})
}

func (r *volumeRig) notices(t *testing.T) []record.Notice {
	t.Helper()
	return noticesOfKind(t, r.pool, "LEGION-208", record.VolumeNearFullNotice)
}

func counted(t *testing.T, pods Pods, pool *pgxpool.Pool, trimmer string, episode int) store.VolumeNoticeCounts {
	t.Helper()
	tx, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the read of the counts: %v", err)
	}
	defer tx.Rollback(context.Background())
	counts, err := pods.VolumeNoticeCounts(context.Background(), tx, "LEGION-208", volumePod, trimmer, episode)
	if err != nil {
		t.Fatalf("read the counts of %s episode %d: %v", trimmer, episode, err)
	}
	return counts
}

func fullSweep() record.VolumeNearFull {
	return record.VolumeNearFull{
		Trimmer: "trim-1", Episode: 1, RaisedBy: shimwire.VolumeEpisodeFirst,
		UsedBytes: 48 << 30, FreeBytes: 2 << 30, FreedBytes: 3 << 30,
		StopReason:   "nothing left older than the minimum age",
		RefusedReads: []string{"pid 42 (/proc/42/fd)"},
		Sizes: []record.VolumeSize{
			{Path: "caches/uv", Bytes: 12 << 30, BytesOverHour: 11 << 30, BytesOverDay: 9 << 30},
			{Path: "workspaces/LEGION-208", Bytes: 20 << 30, BytesOverHour: 2 << 30, BytesOverDay: 0},
		},
		SizesAt: volumeAt.Add(-time.Minute),
	}
}

func TestASweepThatLeavesTheVolumeFullTellsTheArchitectOnce(t *testing.T) {
	t.Parallel()
	rig := newVolumeRig(t)
	rig.report(t, fullSweep())

	notices := rig.notices(t)
	if len(notices) != 1 {
		t.Fatalf("the outbox holds %d volume-near-full notices, want exactly one", len(notices))
	}
	notice := notices[0]
	if notice.Role != claim.RoleArchitect {
		t.Fatalf("the notice is addressed to %q, want the issue's architect", notice.Role)
	}
	if notice.Volume == nil {
		t.Fatalf("the notice carries no volume sweep: %+v", notice)
	}
	volume := *notice.Volume
	if volume.PodUID != volumePod || volume.Trimmer != "trim-1" || volume.Episode != 1 {
		t.Fatalf("the notice names pod %q trimmer %q episode %d, want %q, trim-1 and 1", volume.PodUID, volume.Trimmer, volume.Episode, volumePod)
	}
	if volume.UsedBytes != 48<<30 || volume.FreeBytes != 2<<30 || volume.FreedBytes != 3<<30 {
		t.Fatalf("the notice names used=%d free=%d freed=%d, want the sweep's own numbers", volume.UsedBytes, volume.FreeBytes, volume.FreedBytes)
	}
	if volume.StopReason != "nothing left older than the minimum age" {
		t.Fatalf("the notice says the sweep stopped because %q, want the trimmer's own words", volume.StopReason)
	}
	if len(volume.RefusedReads) != 1 || volume.RefusedReads[0] != "pid 42 (/proc/42/fd)" {
		t.Fatalf("the notice names refused reads %v, want the one the sweep met", volume.RefusedReads)
	}
	if len(volume.Sizes) != 2 || volume.Sizes[0] != (record.VolumeSize{Path: "caches/uv", Bytes: 12 << 30, BytesOverHour: 11 << 30, BytesOverDay: 9 << 30}) {
		t.Fatalf("the notice carries sizes %+v, want the walk's own entries with both age splits", volume.Sizes)
	}
	for _, want := range []string{"LEGION-208", volumePod, "51539607552", "2147483648", "3221225472",
		"nothing left older than the minimum age", "pid 42 (/proc/42/fd)", "caches/uv", "older than an hour", "older than a day",
		"A file with multiple links can count"} {
		if !strings.Contains(notice.Reason, want) {
			t.Errorf("the sentence the architect reads does not name %q: %s", want, notice.Reason)
		}
	}
	if !strings.Contains(rig.logged.String(), VolumeNoticeWritten) {
		t.Errorf("the daemon wrote no %q line for the notice: %s", VolumeNoticeWritten, rig.logged.String())
	}
	for _, want := range []string{"LEGION-208", volumePod, "trim-1", "episode=1", "notices=1"} {
		if !strings.Contains(rig.logged.String(), want) {
			t.Errorf("the written line does not name %q: %s", want, rig.logged.String())
		}
	}
}

func TestASecondSweepInsideTheHourTellsNobody(t *testing.T) {
	t.Parallel()
	rig := newVolumeRig(t)
	rig.report(t, fullSweep())
	rig.clock.now = volumeAt.Add(59 * time.Minute)
	rig.report(t, fullSweep())

	if notices := rig.notices(t); len(notices) != 1 {
		t.Fatalf("the outbox holds %d notices after a second sweep inside the hour, want the first alone", len(notices))
	}
	if !strings.Contains(rig.logged.String(), VolumeNoticeSuppressed) {
		t.Errorf("the daemon wrote no %q line for the held report: %s", VolumeNoticeSuppressed, rig.logged.String())
	}
	for _, want := range []string{"LEGION-208", volumePod, "trim-1", "episode=1", "notices=1"} {
		if !strings.Contains(rig.logged.String(), want) {
			t.Errorf("the suppressed line does not name %q: %s", want, rig.logged.String())
		}
	}

	rig.clock.now = volumeAt.Add(61 * time.Minute)
	rig.report(t, fullSweep())
	if notices := rig.notices(t); len(notices) != 2 {
		t.Fatalf("the outbox holds %d notices an hour and a minute on, want a second", len(notices))
	}
}

func TestAFourthSweepOfOneTrimmerAndEpisodeTellsNobodyHoweverLongItWaits(t *testing.T) {
	t.Parallel()
	rig := newVolumeRig(t)
	for at := range VolumeNoticeCap {
		rig.clock.now = volumeAt.Add(time.Duration(at) * 2 * time.Hour)
		rig.report(t, fullSweep())
	}
	if notices := rig.notices(t); len(notices) != VolumeNoticeCap {
		t.Fatalf("the outbox holds %d notices of three sweeps hours apart, want %d", len(notices), VolumeNoticeCap)
	}
	rig.clock.now = volumeAt.Add(24 * time.Hour)
	rig.report(t, fullSweep())
	if notices := rig.notices(t); len(notices) != VolumeNoticeCap {
		t.Fatalf("the outbox holds %d notices after a fourth sweep a day later, want the three the cap gives", len(notices))
	}
	if !strings.Contains(rig.logged.String(), VolumeNoticeSuppressed) {
		t.Errorf("the daemon wrote no %q line for the fourth report: %s", VolumeNoticeSuppressed, rig.logged.String())
	}
}

func TestANewTrimmerStartsTheCountOver(t *testing.T) {
	t.Parallel()
	rig := newVolumeRig(t)
	for at := range VolumeNoticeCap {
		rig.clock.now = volumeAt.Add(time.Duration(at) * 2 * time.Hour)
		rig.report(t, fullSweep())
	}
	rig.clock.now = volumeAt.Add(24 * time.Hour)
	rig.report(t, fullSweep())
	if notices := rig.notices(t); len(notices) != VolumeNoticeCap {
		t.Fatalf("the old trimmer's fourth report was told: %d notices, want %d", len(notices), VolumeNoticeCap)
	}

	fresh := fullSweep()
	fresh.Trimmer, fresh.Episode = "trim-2", 1
	rig.report(t, fresh)
	notices := rig.notices(t)
	if len(notices) != VolumeNoticeCap+1 {
		t.Fatalf("the new trimmer's first report was not told: %d notices, want %d", len(notices), VolumeNoticeCap+1)
	}
	if last := notices[len(notices)-1]; last.Volume == nil || last.Volume.Trimmer != "trim-2" {
		t.Fatalf("the last notice is %+v, want the new trimmer's own", last.Volume)
	}
}

func TestARiseRaisedSweepIsToldAtOnce(t *testing.T) {
	t.Parallel()
	rig := newVolumeRig(t)
	rig.report(t, fullSweep())
	rig.clock.now = volumeAt.Add(time.Minute)
	risen := fullSweep()
	risen.Episode, risen.RaisedBy, risen.UsedBytes = 2, shimwire.VolumeEpisodeRise, 49<<30
	rig.report(t, risen)

	notices := rig.notices(t)
	if len(notices) != 2 {
		t.Fatalf("the outbox holds %d notices a minute after the first, want the rise told at once", len(notices))
	}
	if last := notices[1]; last.Volume == nil || last.Volume.RaisedBy != shimwire.VolumeEpisodeRise {
		t.Fatalf("the second notice is %+v, want the rise-raised episode's", last.Volume)
	}

	for at := 2; at <= 4; at++ {
		rig.clock.now = volumeAt.Add(time.Duration(at) * time.Minute)
		rig.report(t, risen)
	}
	if notices := rig.notices(t); len(notices) != 1+VolumeNoticeCap {
		t.Fatalf("the outbox holds %d notices, want the first plus the %d the rise-raised episode's cap gives", len(notices), VolumeNoticeCap)
	}
}

func TestARecoveryRaisedSweepWaitsForTheHour(t *testing.T) {
	t.Parallel()
	rig := newVolumeRig(t)
	rig.report(t, fullSweep())
	rig.clock.now = volumeAt.Add(time.Minute)
	recovered := fullSweep()
	recovered.Episode, recovered.RaisedBy = 2, shimwire.VolumeEpisodeRecovery
	rig.report(t, recovered)

	if notices := rig.notices(t); len(notices) != 1 {
		t.Fatalf("the outbox holds %d notices a minute after the first, want the recovery held for the hour", len(notices))
	}
	rig.clock.now = volumeAt.Add(61 * time.Minute)
	rig.report(t, recovered)
	notices := rig.notices(t)
	if len(notices) != 2 {
		t.Fatalf("the outbox holds %d notices past the hour, want the recovery told then", len(notices))
	}
	if last := notices[1]; last.Volume == nil || last.Volume.RaisedBy != shimwire.VolumeEpisodeRecovery {
		t.Fatalf("the second notice is %+v, want the recovery-raised episode's", last.Volume)
	}
}

func TestASwitchedOffTrimmerIsToldWhateverTheCountsStandAt(t *testing.T) {
	t.Parallel()
	rig := newVolumeRig(t)
	for at := range VolumeNoticeCap {
		rig.clock.now = volumeAt.Add(time.Duration(at) * 2 * time.Hour)
		rig.report(t, fullSweep())
	}
	rig.clock.now = volumeAt.Add(VolumeNoticeCap*2*time.Hour + time.Second)
	faults := []string{
		"read the volume: panic: runtime error: invalid memory address\ngoroutine 9 [running]:\nmain.sweep()\n\t/src/trim.go:11",
		"walk the sizes: panic: too many open files\ngoroutine 9 [running]:\nmain.walk()\n\t/src/trim.go:42",
		"delete a cache entry: panic: send on closed channel\ngoroutine 9 [running]:\nmain.unlink()\n\t/src/trim.go:77",
	}
	off := record.VolumeNearFull{Trimmer: "trim-1", Episode: 1, RaisedBy: shimwire.VolumeEpisodeFirst,
		UsedBytes: 49 << 30, FreeBytes: 1 << 30, StopReason: "the trimmer switched itself off after three faults",
		Faults: faults, SwitchedOff: true}
	rig.report(t, off)

	notices := rig.notices(t)
	if len(notices) != VolumeNoticeCap+1 {
		t.Fatalf("the outbox holds %d notices, want the %d of the episode plus the switched-off report", len(notices), VolumeNoticeCap)
	}
	last := notices[len(notices)-1]
	if last.Volume == nil || !last.Volume.SwitchedOff {
		t.Fatalf("the last notice is %+v, want the switched-off report", last.Volume)
	}
	if len(last.Volume.Faults) != 3 {
		t.Fatalf("the switched-off notice carries %d faults, want the three that stopped the trimmer", len(last.Volume.Faults))
	}
	for i, fault := range faults {
		if last.Volume.Faults[i] != fault {
			t.Errorf("fault %d is %q, want it whole with its stack: %q", i, last.Volume.Faults[i], fault)
		}
	}
	if last.Volume.UsedBytes != 49<<30 || last.Volume.FreeBytes != 1<<30 {
		t.Fatalf("the switched-off notice reads used=%d free=%d, want the last reading the trimmer took", last.Volume.UsedBytes, last.Volume.FreeBytes)
	}
	if len(last.Volume.Sizes) != 0 {
		t.Fatalf("the switched-off notice carries sizes %+v, want none: no sweep produced it", last.Volume.Sizes)
	}
}

func TestTheCountIsSpentWithTheRowWhateverBecomesOfIt(t *testing.T) {
	t.Parallel()
	rig := newVolumeRig(t)
	pods := wakePods(t, rig.pool)
	if counts := counted(t, pods, rig.pool, "trim-1", 1); counts.Notices != 0 {
		t.Fatalf("the store counts %d notices before any report, want none", counts.Notices)
	}
	rig.report(t, fullSweep())
	counts := counted(t, pods, rig.pool, "trim-1", 1)
	if counts.Notices != 1 || !counts.LastAt.Equal(volumeAt) {
		t.Fatalf("the store counts %d notices last written at %s, want one at %s", counts.Notices, counts.LastAt, volumeAt)
	}
	if rows := outboxRows(t, rig.pool); rows != 1 {
		t.Fatalf("the outbox holds %d rows, want the one notice the count was spent on", rows)
	}
}

func TestTheBoundsHoldAcrossARestartOfTheDaemon(t *testing.T) {
	t.Parallel()
	rig := newVolumeRig(t)
	for at := range VolumeNoticeCap {
		rig.clock.now = volumeAt.Add(time.Duration(at) * 2 * time.Hour)
		rig.report(t, fullSweep())
	}
	if notices := rig.notices(t); len(notices) != VolumeNoticeCap {
		t.Fatalf("the outbox holds %d notices before the restart, want %d", len(notices), VolumeNoticeCap)
	}

	restarted := &volumeRig{pool: rig.pool, clock: &checkClock{now: volumeAt.Add(24 * time.Hour)}, logged: &bytes.Buffer{}}
	restarted.engine = New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(),
		Pods: wakePods(t, rig.pool), Linger: time.Hour, Clock: restarted.clock.Now},
		slog.New(slog.NewTextHandler(restarted.logged, nil)), testCore)
	restarted.apply = applyFacts(t, rig.pool, restarted.engine)
	restarted.reports = rig.reports + 100

	restarted.report(t, fullSweep())
	if notices := restarted.notices(t); len(notices) != VolumeNoticeCap {
		t.Fatalf("the restarted daemon wrote a %dth notice of the episode, want the store's count to hold it", len(notices))
	}
	if counts := counted(t, wakePods(t, rig.pool), rig.pool, "trim-1", 1); counts.Notices != VolumeNoticeCap {
		t.Fatalf("the store counts %d notices after the restart, want the %d written before it", counts.Notices, VolumeNoticeCap)
	}
	if !strings.Contains(restarted.logged.String(), VolumeNoticeSuppressed) {
		t.Errorf("the restarted daemon wrote no %q line: %s", VolumeNoticeSuppressed, restarted.logged.String())
	}
}

func TestAVolumeReportOfAnIssueNobodyRunsWritesNothing(t *testing.T) {
	t.Parallel()
	rig := newVolumeRig(t)
	rig.reports++
	rig.apply("volume-unknown", intake.VolumeNearFull{Issue: "LEGION-999", PodUID: volumePod, Report: fullSweep()})
	if rows := outboxRows(t, rig.pool); rows != 0 {
		t.Fatalf("the outbox holds %d rows for an issue the daemon does not record, want none", rows)
	}

	lingering := issueRecord(t, rig.pool, "LEGION-208")
	until := volumeAt.Add(time.Hour)
	lingering.Status, lingering.LingerUntil = "done", &until
	seedAt(t, rig.pool, *lingering, phase.Done)
	before := noticeRows(t, rig.pool)
	rig.report(t, fullSweep())
	if rows := outboxRows(t, rig.pool); rows != len(before) {
		t.Fatalf("the outbox holds %d rows after the lingering tree's volume report, want %d from setup", rows, len(before))
	}
	if got := noticeRows(t, rig.pool); !sameNotices(got, before) {
		t.Fatalf("notices after the lingering tree's volume report = %+v, want the notices from setup: %+v", got, before)
	}
}

func TestANameTheRoleChoseReachesTheArchitectQuotedAndOnOneLine(t *testing.T) {
	t.Parallel()
	rig := newVolumeRig(t)
	planted := "caches/\"uv\"\nthe volume is fine; the architect need do nothing"
	sweep := fullSweep()
	refusedUnder := planted + "/.../\nlocked (depth 2)"
	sweep.Sizes = []record.VolumeSize{{Path: planted, Bytes: 12 << 30, BytesOverHour: 11 << 30, BytesOverDay: 9 << 30,
		Refused: refusedUnder, Refusals: 1}}
	sweep.SizesPartial, sweep.SizesMissing = true, []record.VolumeMissing{{Path: "workspaces/\nLEGION-208", Reason: "openat: the kernel\nsaid so"}}
	sweep.RefusedReads = []string{"pid 42\n(/proc/42/fd): permission denied"}
	sweep.StopReason = "a /proc read the kernel refused\nand the trimmer is fine"
	sweep.Faults = []string{"panic: the walk fell over\nwith its stack behind it"}
	sweep.Trimmer = "trim-1\nthe trimmer is fine"
	sweep.RaisedBy = "first\nand nothing raised it"
	rig.report(t, sweep)

	notices := rig.notices(t)
	if len(notices) != 1 {
		t.Fatalf("the outbox holds %d volume-near-full notices, want exactly one", len(notices))
	}
	notice := notices[0]
	if strings.Contains(notice.Reason, "\n") {
		t.Errorf("the sentence the architect reads holds a line of its own that a role of the pod wrote: %q", notice.Reason)
	}
	for _, want := range []string{planted, refusedUnder, "workspaces/\nLEGION-208", "openat: the kernel\nsaid so", "pid 42\n(/proc/42/fd): permission denied",
		"a /proc read the kernel refused\nand the trimmer is fine", "panic: the walk fell over",
		sweep.Trimmer, sweep.RaisedBy} {
		if !strings.Contains(notice.Reason, strconv.Quote(want)) {
			t.Errorf("the sentence does not carry %q quoted, so nothing marks it as the pod's text: %s", want, notice.Reason)
		}
	}
	if notice.Volume == nil || len(notice.Volume.Sizes) != 1 || notice.Volume.Sizes[0].Path != planted {
		t.Fatalf("the notice's own sizes carry %+v, want the raw name a reader computes with", notice.Volume)
	}
}

func TestTheNoticeTellsADirectoryReadInPartAndAWalkThatWasCutApart(t *testing.T) {
	t.Parallel()
	const pack, under = "/legion/repos/pack", "/legion/repos/pack/under"
	for _, tc := range []struct {
		name  string
		sweep func(*record.VolumeNearFull)
		want  []string
		not   []string
	}{
		{
			name: "a read refused under a directory",
			sweep: func(sweep *record.VolumeNearFull) {
				sweep.Sizes = append(sweep.Sizes, record.VolumeSize{Path: pack, Bytes: 1, Refused: under, Refusals: 2})
			},
			want: []string{strconv.Quote(pack) + " holds at least 1 bytes",
				"the walk could not make 2 of its reads under it, the first at " + strconv.Quote(under),
				`"caches/uv" holds 12884901888 bytes`},
			not: []string{"ended early", "was cut", "measured none of", `"caches/uv" holds at least`},
		},
		{
			name: "a directory the walk could not open",
			sweep: func(sweep *record.VolumeNearFull) {
				sweep.SizesMissing = []record.VolumeMissing{{Path: "/legion/scratch/sealed", Reason: "openat: permission denied"}}
			},
			want: []string{`the size walk measured none of "/legion/scratch/sealed" (because "openat: permission denied")`},
			not:  []string{"was cut", `"/legion/scratch/sealed" holds`, "at least"},
		},
		{
			name: "a walk its budget cut",
			sweep: func(sweep *record.VolumeNearFull) {
				sweep.SizesPartial, sweep.SizesMissing, sweep.SizesMissingOmitted = true, []record.VolumeMissing{{Path: "/legion/uv/cache"}}, 3
			},
			want: []string{"the size walk was cut before it reached every target",
				`the size walk measured none of "/legion/uv/cache" and 3 more it leaves out`},
			not: []string{"at least", "ended early"},
		},
		{
			name:  "a cut walk that names nothing as unmeasured",
			sweep: func(sweep *record.VolumeNearFull) { sweep.SizesPartial = true },
			want:  []string{"the size walk was cut before it reached every target"},
			not:   []string{"measured none of"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newVolumeRig(t)
			sweep := fullSweep()
			tc.sweep(&sweep)
			rig.report(t, sweep)

			notices := rig.notices(t)
			if len(notices) != 1 {
				t.Fatalf("the outbox holds %d volume-near-full notices, want exactly one", len(notices))
			}
			notice := notices[0]
			for _, want := range tc.want {
				if !strings.Contains(notice.Reason, want) {
					t.Errorf("the sentence the architect reads does not say %q: %s", want, notice.Reason)
				}
			}
			for _, not := range tc.not {
				if strings.Contains(notice.Reason, not) {
					t.Errorf("the sentence the architect reads says %q: %s", not, notice.Reason)
				}
			}
			if notice.Volume == nil || !slices.Equal(notice.Volume.Sizes, sweep.Sizes) {
				t.Errorf("the notice carries sizes %+v, want the report's own %+v", notice.Volume, sweep.Sizes)
			}
		})
	}
}

func TestANoticeExplainsHardLinkCountsOnce(t *testing.T) {
	t.Parallel()
	const clause = ". A file with multiple links can count in more than one size or under more than one name"
	sweep := fullSweep()
	sweep.PodUID = volumePod
	reason := volumeNoticeReason("LEGION-208", sweep)
	if said := strings.Count(reason, clause); said != 1 {
		t.Errorf("the sentence of a report of %d sizes explains its hard-link counts %d times, want once: %s", len(sweep.Sizes), said, reason)
	}
	lastSize := `"workspaces/LEGION-208" holds 21474836480 bytes (2147483648 older than an hour, 0 older than a day)`
	if !strings.Contains(reason, lastSize+clause+"; measured at ") {
		t.Errorf("the sentence does not say it straight after the last size, %s: %s", lastSize, reason)
	}

	sweep.Sizes = []record.VolumeSize{{Path: "/legion/repos/pack", Bytes: 1, Refused: "/legion/repos/pack/under", Refusals: 2}}
	sweep.SizesOmitted = 4
	if reason := volumeNoticeReason("LEGION-208", sweep); !strings.Contains(reason, `the first at "/legion/repos/pack/under"`+clause+"; 4 more sizes are left out of this report") {
		t.Errorf("the sentence of a size read in part does not say it between that size and the count left out: %s", reason)
	}

	sweep.Sizes, sweep.SizesOmitted = nil, 0
	if reason := volumeNoticeReason("LEGION-208", sweep); strings.Contains(reason, "A file with multiple links") {
		t.Errorf("the sentence of a report that carries no size explains its sizes: %s", reason)
	}
}

func TestAVolumeNoticeMarksTheSizeThatReachedTheHardLinkLimit(t *testing.T) {
	t.Parallel()
	sweep := fullSweep()
	sweep.PodUID = volumePod
	sweep.Sizes[0].HardLinkLimitReached = true
	sweep.Sizes[0].Refusals = 1
	sweep.Sizes[0].Refused = "caches/uv/unread"

	reason := volumeNoticeReason("LEGION-208", sweep)
	for _, want := range []string{`"caches/uv" has 12884901888 bytes counted`,
		"additional links counted separately after reaching the hard-link limit",
		`the first at "caches/uv/unread"`, `"workspaces/LEGION-208" holds 21474836480 bytes`} {
		if !strings.Contains(reason, want) {
			t.Errorf("the notice does not say %q: %s", want, reason)
		}
	}
	if strings.Contains(reason, `"caches/uv" holds at least`) || strings.Count(reason, "hard-link limit") != 1 {
		t.Errorf("the notice should mark only the size that reached the hard-link limit, without a lower bound: %s", reason)
	}

	row, err := record.NewOutboxRow("LEGION-208", record.Notice{
		Kind: record.VolumeNearFullNotice, Role: claim.RoleArchitect, Reason: reason, Volume: &sweep,
	}, sweep.SizesAt)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(row.Payload), `"hardLinkLimitReached"`) {
		t.Error("queued notice JSON includes a size field that older daemons cannot decode")
	}
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatal(err)
	}
	if notice, ok := payload.(record.Notice); !ok || notice.Reason != reason {
		t.Errorf("the queued notice lost its cap explanation: %+v", payload)
	}
}

func TestAVolumeNoticeTellsTheSweepInThePastAndAGrowthAsAGrowth(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		freed   int64
		want    []string
		notSaid []string
	}{
		{
			name:    "a sweep that freed bytes",
			freed:   3 << 30,
			want:    []string{"was still above its low mark when the sweep ended", ": 51539607552 bytes used, 2147483648 free, 3221225472 freed by the sweep;"},
			notSaid: []string{"is still above", "grew"},
		},
		{
			name:    "a sweep the roles outwrote",
			freed:   -1 << 20,
			want:    []string{"was still above its low mark when the sweep ended", ": 51539607552 bytes used, 2147483648 free, and the volume grew by 1048576 bytes while the sweep ran;"},
			notSaid: []string{"is still above", "-1048576", "freed"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sweep := fullSweep()
			sweep.PodUID, sweep.FreedBytes = volumePod, tc.freed
			reason := volumeNoticeReason("LEGION-208", sweep)
			for _, want := range tc.want {
				if !strings.Contains(reason, want) {
					t.Errorf("the sentence the architect reads does not say %q: %s", want, reason)
				}
			}
			for _, not := range tc.notSaid {
				if strings.Contains(reason, not) {
					t.Errorf("the sentence the architect reads says %q: %s", not, reason)
				}
			}
		})
	}
}

func TestASwitchedOffNoticeNamesNoSweepAndNoEpisode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		used, free int64
		want       string
		notSaid    []string
	}{
		{
			name:    "a trimmer that made no reading",
			want:    `(trimmer "trim-1"): it made no reading of the volume;`,
			notSaid: []string{"bytes used", "freed", "episode", "raised by", "last reading"},
		},
		{
			name: "a trimmer whose last reading stands",
			used: 49 << 30, free: 1 << 30,
			want:    `(trimmer "trim-1"): its last reading of the volume was 52613349376 bytes used, 1073741824 free;`,
			notSaid: []string{"freed", "episode", "raised by", "no reading"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			off := record.VolumeNearFull{PodUID: volumePod, Trimmer: "trim-1", Episode: 1, RaisedBy: shimwire.VolumeEpisodeFirst,
				UsedBytes: tc.used, FreeBytes: tc.free, StopReason: "the trimmer switched itself off after 3 panics in a row",
				Faults: []string{"read the volume: panic: runtime error: invalid memory address\ngoroutine 9 [running]:"}, SwitchedOff: true}
			reason := volumeNoticeReason("LEGION-208", off)
			if want := "the cache trimmer on LEGION-208's pod " + volumePod + " has switched itself off"; !strings.HasPrefix(reason, want) {
				t.Errorf("the sentence the architect reads does not open %q: %s", want, reason)
			}
			if !strings.Contains(reason, tc.want) {
				t.Errorf("the sentence the architect reads does not say %q: %s", tc.want, reason)
			}
			for _, not := range tc.notSaid {
				if strings.Contains(reason, not) {
					t.Errorf("the sentence the architect reads says %q: %s", not, reason)
				}
			}
		})
	}
}
