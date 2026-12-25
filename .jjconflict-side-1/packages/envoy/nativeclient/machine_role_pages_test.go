package nativeclient_test

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// copyChain is the copies from first to last, each the stored predecessor of the next, and pred
// the first one's.
func copyChain(first, last, pred uint64) []stored {
	var out []stored
	for seq := first; seq <= last; seq++ {
		out = append(out, roleCopy(seq, pred))
		pred = seq
	}
	return out
}

// seqRange is the sequences from first to last.
func seqRange(first, last uint64) []uint64 {
	var out []uint64
	for seq := first; seq <= last; seq++ {
		out = append(out, seq)
	}
	return out
}

// copyLines is the host's line of each copy from first to last.
func copyLines(first, last uint64) []string {
	var out []string
	for seq := first; seq <= last; seq++ {
		out = append(out, fmt.Sprintf("copy %d", seq))
	}
	return out
}

// go-v-role-pages case 4 at the machine: NewMachine refuses a role buffer smaller than its page
// bound plus its reserve, in frames or in bytes, a byte bound below the largest role service frame
// or above native.JSONSequenceMax, and a frame bound above native.StoredReadPageMaxItems; it takes
// the defaults, a buffer that holds a page beside its reserve exactly, and a buffer whose reserve
// is the rest of it. Catches: a machine that starts with a buffer a page and its reserve can
// overflow, or with a bound that no request can carry.
func TestNewMachineRefusesARoleBufferThatCannotHoldAPageBesideItsReserve(t *testing.T) {
	t.Parallel()
	config := func(b nativeclient.RoleBuffer) nativeclient.Config {
		return nativeclient.Config{
			Session: session,
			Contexts: []nativeclient.ContextConfig{{ID: contextID(t, "scope-o"), Scope: "scope-o", Projects: []string{"INFRA"},
				Roles: []nativeclient.HeldRole{heldRole(1, 7, map[string]listenerwire.RoleClaimProject{roleProject: {}})}}},
			RoleBuffer:   b,
			NewRequestID: func() string { return "00000000000000000000000000000001" },
			NewChangeID:  func() (string, error) { return drawnChange(1), nil },
		}
	}
	for _, tc := range []struct {
		name string
		b    nativeclient.RoleBuffer
		want string
	}{
		{"a buffer of fewer frames than the page and the reserve", nativeclient.RoleBuffer{Frames: 119, PageFrames: 100, ReserveFrames: 20}, "smaller than its page bound"},
		{"a buffer of fewer bytes than the page and the reserve", nativeclient.RoleBuffer{Bytes: 3<<20 - 1, PageBytes: 2 << 20, ReserveBytes: 1 << 20}, "smaller than its page bound"},
		{"a buffer of fewer frames than the default page", nativeclient.RoleBuffer{Frames: 99}, "smaller than its page bound"},
		{"a byte bound below the largest role service frame", nativeclient.RoleBuffer{PageBytes: native.RoleServiceFrameMaxBytes - 1}, "byte bound"},
		{"a byte bound above JSONSequenceMax", nativeclient.RoleBuffer{Bytes: native.JSONSequenceMax + 1, PageBytes: native.JSONSequenceMax + 1}, "byte bound"},
		{"a frame bound above a stored read's page", nativeclient.RoleBuffer{PageFrames: native.StoredReadPageMaxItems + 1}, "frame bound"},
		{"a negative reserve", nativeclient.RoleBuffer{ReserveFrames: -1}, "negative"},
	} {
		if _, err := nativeclient.NewMachine(config(tc.b)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: NewMachine error %v, want one that says %q", tc.name, err, tc.want)
		}
	}
	for name, b := range map[string]nativeclient.RoleBuffer{
		"the defaults":                     {},
		"a page beside its reserve":        {Frames: 120, Bytes: 3 << 20, PageFrames: 100, PageBytes: 2 << 20, ReserveFrames: 20, ReserveBytes: 1 << 20},
		"a reserve that is the rest of it": {Frames: 120, PageFrames: 100, PageBytes: native.RoleServiceFrameMaxBytes},
	} {
		if _, err := nativeclient.NewMachine(config(b)); err != nil {
			t.Errorf("NewMachine refused %s: %v", name, err)
		}
	}
}

// servePage answers role read read as the role service does: the catch-up frame of each stored
// item above its position, each chained to the one before, up to its frame bound; then the live
// role frame of each of live, which the service stores as the page is read; then its answer with
// the rig's read gaps at or below its last frame. It carries out what follows, and returns every
// effect in order and the page's sequences.
func (r *roleRig) servePage(read nativeclient.SendRoleCatchup, live ...stored) ([]nativeclient.Effect, []uint64) {
	r.t.Helper()
	last := read.Request.Position
	var out []nativeclient.Effect
	var seqs []uint64
	for _, item := range r.items {
		if item.seq <= read.Request.Position {
			continue
		}
		if len(seqs) == read.Request.MaxFrames {
			break
		}
		out = append(out, r.live(r.frame(native.ServiceFrame{Kind: native.FrameKindCatchup, RequestID: read.Request.Request, LastSequence: last}, item))...)
		last = item.seq
		seqs = append(seqs, item.seq)
	}
	r.items = append(r.items, live...)
	for _, item := range live {
		out = append(out, r.live(r.liveRole(item))...)
	}
	var gaps []native.FrameGap
	for _, g := range r.readGaps {
		highest := g.CoveredSeq
		if g.Form == native.GapFormRange {
			highest = g.Through
		}
		if *highest <= last {
			gaps = append(gaps, g)
		}
	}
	return r.run(append(out, r.answerRead(read, len(seqs), last, gaps)...)), seqs
}

// go-v-role-pages case 1 at the machine: at position 10, below 250 stored copies with the retention
// descriptor (110, 130] between the first page and the second, a frame bound of 100, a live buffer
// of 120 frames and a reserve of 20, the service sends one live copy above the tail 280 as each of
// the first two pages is read and 25 as the third is. The machine asks from 10, 110 and 230, each
// page's last_seq, then from 300, its released head once the live frames that waited on the third
// page were released after it; the reserve discards 7 live frames, and the fourth page brings them.
// The start is a hold, whose read asks once more, from 307, and ends on that page, which brings no
// frame. Each request carries both bounds, and the host gets every copy once in stored order with
// the retention gap before 131. Catches: a machine that releases a page before its answer, lets a
// live frame displace a page's frame or restarts the read when one is discarded, or ends the read
// at the tail it started from.
func TestARoleBacklogOfThreePagesIsReadPageByPagePastEveryDiscardedLiveFrame(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10, func(cfg *nativeclient.Config) {
		cfg.RoleBuffer = nativeclient.RoleBuffer{Frames: 120, PageFrames: 100, ReserveFrames: 20}
	})
	r.items = append(copyChain(11, 110, 10), copyChain(131, 280, 130)...)
	r.readGaps = []native.FrameGap{rangeGap(110, 130)}
	r.holdReads = true
	live := map[int][]stored{1: copyChain(281, 281, 280), 2: copyChain(282, 282, 281), 3: copyChain(283, 307, 282)}
	effects := r.connect()
	var positions []uint64
	var pages [][]uint64
	for n := 1; len(positions) < 6; n++ {
		reads := all[nativeclient.SendRoleCatchup](effects)
		if len(reads) != 1 {
			break
		}
		if reads[0].Request.MaxFrames != 100 || reads[0].Request.MaxBytes != nativeclient.DefaultRolePageBytes {
			t.Fatalf("role read %+v, want the frame bound 100 and the byte bound %d", reads[0].Request, nativeclient.DefaultRolePageBytes)
		}
		positions = append(positions, reads[0].Request.Position)
		var seqs []uint64
		effects, seqs = r.servePage(reads[0], live[n]...)
		pages = append(pages, seqs)
	}
	if !slices.Equal(positions, []uint64{10, 110, 230, 300, 307}) {
		t.Fatalf("the role reads asked from %v, want 10, 110, 230, 300 and 307", positions)
	}
	if v := r.roleView(); v.Reading || v.Passed != 307 {
		t.Fatalf("role view %+v, want the read ended with its stored order passed through 307", v)
	}
	r.wantShown(slices.Concat(copyLines(11, 110), []string{"gap retention (110,130]"}, copyLines(131, 307))...)
	if !slices.Equal(pages[3], seqRange(301, 307)) || len(pages[4]) != 0 {
		t.Fatalf("the fourth page held %v and the fifth %v, want the discarded live frames 301 to 307, then no frame", pages[3], pages[4])
	}
}

// A page of an ordered role read that lost a frame on its way gives the host nothing, no gap of its
// answer either: the read asks again from the same position under another request id, after the
// retry period, and that attempt's page brings every item once in stored order. Each lost frame is
// the page's last, of a copy or of a stored gap marker, its only one, or one in its middle, where
// the page's own chain breaks. Catches: a machine that takes a page at its answer, whatever number
// of frames the answer names, which passes the lost item with no trace; one that counts the copies
// alone, which never releases a page with a marker; and one that takes a frame out of its chain.
func TestAPageOfARoleReadThatLostAFrameIsAskedForAgain(t *testing.T) {
	t.Parallel()
	marker := roleGap(14, 13, native.GapKindExpired, 9)
	for _, tc := range []struct {
		name   string
		items  []stored
		lost   uint64
		counts []string
		shown  []string
	}{
		{"the last copy", copyChain(11, 13, 10), 13, nil, copyLines(11, 13)},
		{"the last gap frame", append(copyChain(11, 13, 10), marker), 14, nil, append(copyLines(11, 13), "gap expired 9")},
		{"the only frame, of a gap", []stored{roleGap(14, 10, native.GapKindExpired, 9)}, 14, nil, []string{"gap expired 9"}},
		{"a copy in the middle", copyChain(11, 13, 10), 12, []string{nativeclient.CountChainBreak, nativeclient.CountStaleAnswer}, copyLines(11, 13)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRoleRig(t, 10)
			r.items, r.readGaps, r.holdReads = tc.items, []native.FrameGap{scalarGap(native.GapKindExpired, 8)}, true
			first := one[nativeclient.SendRoleCatchup](t, r.connect())
			r.lost = tc.lost
			effects := r.run(r.serve(first))
			none[nativeclient.SendRoleCatchup](t, effects)
			wantCounts(t, effects, tc.counts...)
			r.wantShown()
			at := r.armedAt(effects, nativeclient.TimerRoleRead)
			if want := r.now.Add(nativeclient.DefaultRetry); !at.Equal(want) {
				t.Fatalf("the read asks again at %s, want after the retry period, at %s", at, want)
			}
			again := one[nativeclient.SendRoleCatchup](t, r.fireRole(nativeclient.TimerRoleRead, at))
			if again.Request.Position != 10 || again.Request.Request == first.Request.Request {
				t.Fatalf("role read %+v after %+v, want the mailbox from 10 again under another request id", again.Request, first.Request)
			}
			r.run(r.serve(again))
			r.wantShown(append([]string{"gap expired 8"}, tc.shown...)...)
		})
	}
}

// A page that its host took whole passes the stored order to its answer's last_seq, the end of the
// range it read, also where that is above its last frame or it has none: the next page asks from
// there at once. Catches: a machine that asks from the last frame or gap it released, which reads
// the same range again after each retry period.
func TestAWholeRolePagePassesTheRangeItRead(t *testing.T) {
	t.Parallel()
	for name, items := range map[string][]stored{"no frame": nil, "frames below the end": copyChain(11, 13, 10)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRoleRig(t, 10)
			r.holdReads = true
			read := one[nativeclient.SendRoleCatchup](t, r.connect())
			last := uint64(10)
			for _, item := range items {
				r.live(r.frame(native.ServiceFrame{Kind: native.FrameKindCatchup, RequestID: read.Request.Request, LastSequence: last}, item))
				last = item.seq
			}
			if next := one[nativeclient.SendRoleCatchup](t, r.run(r.answerRead(read, len(items), 20, nil))); next.Request.Position != 20 {
				t.Fatalf("role read %+v after a page that read to 20, want the mailbox from 20", next.Request)
			}
		})
	}
}

func (r *roleRig) unavailable(read nativeclient.SendRoleCatchup, ms uint64) []nativeclient.Effect {
	r.t.Helper()
	data, err := native.EncodeRoleCatchupAnswer(native.RoleCatchupAnswer{Request: read.Request.Request, Outcome: "unavailable", RetryAfterMs: ms}, read.Request)
	if err != nil {
		r.t.Fatal(err)
	}
	answer, err := native.DecodeRoleCatchupAnswer(data, read.Request)
	if err != nil {
		r.t.Fatal(err)
	}
	return r.run(r.step(nativeclient.RoleCatchupAnswer{Now: r.now, Context: r.ctx, Answer: answer}))
}

func TestRoleRetentionCase10UnavailableRetriesOnlyAfterTheFullIntegerWait(t *testing.T) {
	t.Parallel()
	const maxArm = 9223372036854 * time.Millisecond
	for _, tc := range []struct {
		name     string
		ms       uint64
		fullArms int
		lastArm  time.Duration
	}{
		{name: "floor", ms: 1, lastArm: nativeclient.DefaultRetry},
		{name: "single-arm", ms: 3500, lastArm: 3500 * time.Millisecond},
		{name: "above-ceiling", ms: 9223372040354, fullArms: 1, lastArm: 3500 * time.Millisecond},
		{name: "json-sequence-max", ms: native.JSONSequenceMax, fullArms: 976, lastArm: 5188146771487 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRoleRig(t, 10)
			r.holdReads = true
			read := one[nativeclient.SendRoleCatchup](t, r.connect())
			effects := r.unavailable(read, tc.ms)
			none[nativeclient.SendTail](t, effects)
			none[nativeclient.SendRoleCatchup](t, effects)
			r.wantShown()
			for i := range tc.fullArms {
				at := r.armedAt(effects, nativeclient.TimerRoleRead)
				if want := r.now.Add(maxArm); !at.Equal(want) {
					t.Fatalf("arm %d at %s, want %s", i+1, at, want)
				}
				none[nativeclient.SendRoleCatchup](t, r.fireRole(nativeclient.TimerRoleRead, at.Add(-time.Nanosecond)))
				effects = r.fireRole(nativeclient.TimerRoleRead, at)
				none[nativeclient.SendRoleCatchup](t, effects)
				none[nativeclient.SendTail](t, effects)
			}
			at := r.armedAt(effects, nativeclient.TimerRoleRead)
			if want := r.now.Add(tc.lastArm); !at.Equal(want) {
				t.Fatalf("final arm at %s, want %s", at, want)
			}
			none[nativeclient.SendRoleCatchup](t, r.fireRole(nativeclient.TimerRoleRead, at.Add(-time.Nanosecond)))
			again := one[nativeclient.SendRoleCatchup](t, r.fireRole(nativeclient.TimerRoleRead, at))
			if again.Request.Position != 10 || again.Request.Request == read.Request.Request {
				t.Fatalf("retry %+v after %+v, want a new request from 10", again.Request, read.Request)
			}
			r.run(r.answerRead(again, 0, 10, nil))
			none[nativeclient.SendRoleCatchup](t, r.fireRole(nativeclient.TimerRoleRead, r.now.Add(nativeclient.DefaultCatchupAnswer)))
			if v := r.roleView(); v.Reading || v.Committed != 10 || v.Passed != 10 {
				t.Fatalf("role view %+v after the empty final page, want the read ended at 10", v)
			}
		})
	}
}

func TestRoleRetentionCase10AnUnavailableSecondPageKeepsItsReleasedHeadAndReleasesNothing(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.holdReads = true
	first := one[nativeclient.SendRoleCatchup](t, r.connect())
	second := one[nativeclient.SendRoleCatchup](t, r.run(r.answerRead(first, 0, 20, []native.FrameGap{scalarGap(native.GapKindExpired, 20)})))
	r.wantShown("gap expired 20")
	if v := r.roleView(); v.Committed != 10 || v.Passed != 20 || second.Request.Position != 20 {
		t.Fatalf("role view %+v and second request %+v, want committed 10 and released 20", v, second.Request)
	}
	items := []stored{roleGap(21, 20, native.GapKindExpired, 19), roleCopy(22, 21)}
	last := uint64(20)
	for _, item := range items {
		r.run(r.live(r.frame(native.ServiceFrame{Kind: native.FrameKindCatchup, RequestID: second.Request.Request, LastSequence: last}, item)))
		last = item.seq
	}
	r.wantShown("gap expired 20")
	stale := r.unavailable(first, 1)
	none[nativeclient.Arm](t, stale)
	none[nativeclient.SendTail](t, stale)
	none[nativeclient.SendRoleCatchup](t, stale)
	before := r.now
	effects := r.unavailable(second, 3500)
	none[nativeclient.SendTail](t, effects)
	none[nativeclient.SendRoleCatchup](t, effects)
	r.wantShown("gap expired 20")
	if v := r.roleView(); v.Committed != 10 || v.Passed != 20 || !v.Reading {
		t.Fatalf("role view %+v after unavailable, want the read still owed from released 20", v)
	}
	stale = r.unavailable(first, 1)
	none[nativeclient.Arm](t, stale)
	none[nativeclient.SendTail](t, stale)
	none[nativeclient.SendRoleCatchup](t, stale)
	at := r.armedAt(effects, nativeclient.TimerRoleRead)
	if !at.Equal(before.Add(3500 * time.Millisecond)) {
		t.Fatalf("retry at %s, want the full 3500 ms after %s", at, before)
	}
	none[nativeclient.SendRoleCatchup](t, r.fireRole(nativeclient.TimerRoleRead, at.Add(-time.Nanosecond)))
	again := one[nativeclient.SendRoleCatchup](t, r.fireRole(nativeclient.TimerRoleRead, at))
	if again.Request.Position != 20 || again.Request.Request == second.Request.Request {
		t.Fatalf("retry %+v, want a new request from released 20, not committed 10", again.Request)
	}
	late := r.run(r.live(r.frame(native.ServiceFrame{Kind: native.FrameKindCatchup, RequestID: second.Request.Request, LastSequence: 20}, items[0])))
	late = append(late, r.unavailable(second, 1)...)
	none[nativeclient.Arm](t, late)
	none[nativeclient.SendRoleCatchup](t, late)
	r.wantShown("gap expired 20")
	last = 20
	for _, item := range items {
		r.run(r.live(r.frame(native.ServiceFrame{Kind: native.FrameKindCatchup, RequestID: again.Request.Request, LastSequence: last}, item)))
		last = item.seq
	}
	r.wantShown("gap expired 20")
	effects = r.run(r.answerRead(again, 2, 22, nil))
	final := one[nativeclient.SendRoleCatchup](t, effects)
	if final.Request.Position != 22 {
		t.Fatalf("final request %+v, want released 22", final.Request)
	}
	r.run(r.answerRead(final, 0, 22, nil))
	r.wantShown("gap expired 20", "gap expired 19", "copy 22")
	r.noRecordNames(effects, 19, 20, 21)
}

func TestRoleRetentionCase10UnavailableKeepsIndependentlyReleasedLiveProgress(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.connect()
	r.push(roleCopy(21, 10))
	r.wantShown("copy 21")
	if v := r.roleView(); v.Committed != 10 || v.Passed != 21 {
		t.Fatalf("role view %+v, want independently released 21 and committed 10", v)
	}
	r.holdReads = true
	_, tail := r.reconnect()
	first := one[nativeclient.SendRoleCatchup](t, r.tailed(tail, streamA))
	effects := r.unavailable(first, 3500)
	at := r.armedAt(effects, nativeclient.TimerRoleRead)
	again := one[nativeclient.SendRoleCatchup](t, r.fireRole(nativeclient.TimerRoleRead, at))
	if first.Request.Position != 21 || again.Request.Position != 21 {
		t.Fatalf("first request %+v and retry %+v, want the released head 21", first.Request, again.Request)
	}
}

func TestRoleRetentionCase10ANewPairOrIdentityCancelsTheRemainingUnavailableWait(t *testing.T) {
	t.Parallel()
	const ceiling = uint64(math.MaxInt64 / int64(time.Millisecond))
	for _, change := range []string{"pair", "identity", "end"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			r := newRoleRig(t, 10)
			r.holdReads = true
			first := one[nativeclient.SendRoleCatchup](t, r.connect())
			at := r.armedAt(r.unavailable(first, ceiling+3500), nativeclient.TimerRoleRead)
			var next nativeclient.SendRoleCatchup
			switch change {
			case "pair":
				next = one[nativeclient.SendRoleCatchup](t, r.claim(1, 8, 10))
			case "identity":
				r.stream = streamB
				tail := one[nativeclient.SendTail](t, r.fire(nativeclient.TimerHeartbeat, r.now.Add(nativeclient.DefaultHeartbeat)))
				next = one[nativeclient.SendRoleCatchup](t, r.tailed(tail.Request.RequestID, streamB))
			case "end":
				r.step(nativeclient.EndSession{Now: r.now})
			}
			if change != "end" {
				if next.Request.Request == first.Request.Request {
					t.Fatalf("new %s reused request %s", change, first.Request.Request)
				}
				retryAt := r.armedAt(r.step(nativeclient.RequestFailed{Now: r.now, Context: r.ctx, Verb: listenerwire.CatchupVerbCatchup, RequestID: next.Request.Request}), nativeclient.TimerRoleRead)
				next = one[nativeclient.SendRoleCatchup](t, r.fireRole(nativeclient.TimerRoleRead, retryAt))
				r.run(r.answerRead(next, 0, 10, nil))
			}
			effects := r.fireRole(nativeclient.TimerRoleRead, at)
			none[nativeclient.SendRoleCatchup](t, effects)
			none[nativeclient.Arm](t, effects)
		})
	}
}

func TestRoleRetentionCase10UnavailableRetriesFromTheHeadCurrentWhenItsWaitEnds(t *testing.T) {
	t.Parallel()
	r := newRoleRig(t, 10)
	r.holdReads = true
	first := one[nativeclient.SendRoleCatchup](t, r.connect())
	at := r.armedAt(r.unavailable(first, 3500), nativeclient.TimerRoleRead)
	none[nativeclient.SendRoleCatchup](t, r.claim(1, 7, 25))
	if v := r.roleView(); v.Committed != 25 || v.Passed != 25 {
		t.Fatalf("same-pair claim left role view %+v, want the released head at 25", v)
	}
	again := one[nativeclient.SendRoleCatchup](t, r.fireRole(nativeclient.TimerRoleRead, at))
	if again.Request.Position != 25 {
		t.Fatalf("retry %+v, want the head 25 at the end of the wait, not the old request's 10", again.Request)
	}
}

func TestRoleRetentionCase10AReconnectKeepsTheKnownUnavailableWait(t *testing.T) {
	t.Parallel()
	const ceiling = uint64(math.MaxInt64 / int64(time.Millisecond))
	for _, ms := range []uint64{3500, ceiling + 3500} {
		for _, reconnectAfterWait := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/after=%t", ms, reconnectAfterWait), func(t *testing.T) {
				t.Parallel()
				r := newRoleRig(t, 10)
				r.holdReads = true
				first := one[nativeclient.SendRoleCatchup](t, r.connect())
				effects := r.unavailable(first, ms)
				at := r.armedAt(effects, nativeclient.TimerRoleRead)
				r.step(nativeclient.Disconnected{Now: r.now, Context: r.ctx})
				reconnect := func() []nativeclient.Effect {
					tail := one[nativeclient.SendTail](t, r.step(nativeclient.Subscribed{Now: r.now, Context: r.ctx}))
					return r.tailed(tail.Request.RequestID, streamA)
				}
				if !reconnectAfterWait {
					none[nativeclient.SendRoleCatchup](t, reconnect())
				}
				none[nativeclient.SendRoleCatchup](t, r.fireRole(nativeclient.TimerRoleRead, at.Add(-time.Nanosecond)))
				effects = r.fireRole(nativeclient.TimerRoleRead, at)
				if ms > ceiling {
					none[nativeclient.SendRoleCatchup](t, effects)
					next := r.armedAt(effects, nativeclient.TimerRoleRead)
					if !next.Equal(at.Add(3500 * time.Millisecond)) {
						t.Fatalf("reconnect changed the remaining wait: %s after %s", next, at)
					}
					effects = r.fireRole(nativeclient.TimerRoleRead, next)
				}
				if reconnectAfterWait {
					none[nativeclient.SendRoleCatchup](t, effects)
					effects = reconnect()
				}
				again := one[nativeclient.SendRoleCatchup](t, effects)
				if again.Request.Request == first.Request.Request || again.Request.Position != 10 {
					t.Fatalf("retry %+v, want a new attempt from 10 after the full wait", again.Request)
				}
			})
		}
	}
}
