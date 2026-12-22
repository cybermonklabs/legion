package daemon

// The pacing of this daemon's pod update openings: the two limits of the project
// (pod_update_max_open_rounds and pod_update_rounds_per_minute), how much of each one sweep has
// left, this daemon's own record of the openings it has made, and the view of what the last
// sweep decided that the operator's claim listing reads. The round logic itself is in
// podupdate.go, and reaches all of this through the podUpdateSweep each sweep begins before its
// walk over the issues (beginPodUpdateSweep) and carries into every issue of that walk: the walk
// asks the sweep whether a limit holds this issue's opening back (holds), whether its round is
// an opening of this daemon's own that is still in flight (reposts), and which of its rounds this
// daemon has already ended (ended), and charges an opening that reached a worker to it
// (recordPodUpdateOpening).

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// podUpdateOpeningGap is how soon after its last opening this daemon opens nothing at all. The
// limit the operator sets is a number of rounds a minute, and a sweep opens one once a minute at
// most, as does the controller's request (requestPodUpdate), which this gap holds back too: the
// gap is therefore the minute less what a sweep's own arrival wanders by, so two
// sweeps a minute apart that arrive a little early or a little late open their round each,
// while two sweeps of one burst — a sweep that ran long, and the one the ticker fires straight
// after it — do not open two minutes' worth of rounds between them.
const podUpdateOpeningGap = 50 * time.Second

// podUpdateLimit is the limit of the project that held an issue's opening back at a sweep, as
// legion.yaml names it.
type podUpdateLimit string

const (
	limitPodUpdateOpenRounds      podUpdateLimit = "pod_update_max_open_rounds"
	limitPodUpdateRoundsPerMinute podUpdateLimit = "pod_update_rounds_per_minute"
)

// podUpdateHeld is one issue whose update round a limit of the project held back at this sweep.
type podUpdateHeld struct {
	issue string
	limit podUpdateLimit
}

// podUpdateAllowance is how much of one limit a sweep has left, whether the project sets that
// limit at all, and the number legion.yaml sets it to (set): a legion.yaml that names neither key
// asks for no limit, which no number says (config.Config's PodUpdateMaxOpenRounds). Only a limit
// the project sets holds an opening back (holds), so the controller's notice of a wait the limit
// holds back (tellLimitHeldWait) and the refusal of a request it holds back (podUpdateLimitHolds)
// name set beside the limit.
type podUpdateAllowance struct {
	left    int
	limited bool
	set     int
}

func (a podUpdateAllowance) exhausted() bool { return a.limited && a.left <= 0 }

func (a *podUpdateAllowance) take() {
	if a.limited {
		a.left--
	}
}

// podUpdateSweep is what one sweep may still open under the project's two limits, the issues it
// has held back so far, and the issues it reads as being in a round. slots is how many more
// issues may hold an open round, counted over the whole project at the top of the sweep; budget
// is how many more rounds this one sweep may open. Both are spent only by an opening that
// reached a worker (openPodUpdate), because an opening whose post reaches no claim records no
// round.
//
// inFlight is this daemon's own openings whose claims record no round yet, by issue, as
// podUpdateOpenings read them once before the walk, or once for the controller's request. An
// issue whose round is one of them is that opening posted again rather than a new one (reposts),
// and the walk reads it here rather than taking the openings' own mutex at every issue. Only the
// walk's reading drops from this daemon's record an opening its claims no longer need; the
// request's reads the same openings and drops nothing (beginPodUpdateSweep says why).
//
// ended is the rounds this daemon has ended that a claim of their issue still records, by issue,
// as endedRounds read them once before the walk, or once for the controller's request
// (podUpdateEnded). The walk decides such an issue from its group as the end leaves it, and the
// slots are counted over that same group, so a round the sweep has ended holds no slot while its
// end is on its way to a member's machine. Only the walk's reading drops from this daemon's record
// a round no claim records any more; the request's reads the same rounds and drops nothing
// (beginPodUpdateSweep says why).
type podUpdateSweep struct {
	slots    podUpdateAllowance
	budget   podUpdateAllowance
	inFlight map[string]podUpdateOpening
	ended    map[string]string
	waiting  []podUpdateHeld
	inRound  []string
}

// podUpdateOpening is one opening of this daemon's own that the claims of its issue have not
// recorded yet: the round it opened and the reasons its post carries, which a claim records when
// its machine takes the post (supervise's openPodUpdate). The reasons are kept for the
// controller's request (requestPodUpdate), which answers such an opening as the round open over
// the issue's pod before any claim can say so.
type podUpdateOpening struct {
	round   string
	reasons string
}

// holds is whether a limit of the project holds this issue's opening back, which limit, and the
// number legion.yaml sets it to, and records the issue as waiting under the limit that did. Where
// both hold it back the limit on open rounds is the one recorded: it is the one that will still
// hold the issue back at the next sweep, and the one an operator reading the record has to weigh.
func (sweep *podUpdateSweep) holds(issue string) (podUpdateLimit, int, bool) {
	var limit podUpdateLimit
	var set int
	switch {
	case sweep.slots.exhausted():
		limit, set = limitPodUpdateOpenRounds, sweep.slots.set
	case sweep.budget.exhausted():
		limit, set = limitPodUpdateRoundsPerMinute, sweep.budget.set
	default:
		return "", 0, false
	}
	sweep.waiting = append(sweep.waiting, podUpdateHeld{issue: issue, limit: limit})
	return limit, set, true
}

// charge takes one opening that reached a worker from both limits, and names the issue it was
// made for. The claims this sweep read cannot name it — the post that carries a round to a
// machine is asynchronous — and the sweep's own record says it is in a round all the same
// (recordPodUpdateSweep), as the next sweep's count of the slots does (podUpdateOpenings).
func (sweep *podUpdateSweep) charge(issue string) {
	sweep.slots.take()
	sweep.budget.take()
	sweep.inRound = append(sweep.inRound, issue)
}

// reposts is whether this issue's round is an opening of this daemon's own that is still in
// flight — the sweep that made it charged a slot for it, and the machine it was posted to has
// not recorded it yet — and records the issue as being in a round where it is. It answers that
// opening, whose reasons the post again carries: the post this sweep makes of such a round is the
// opening's own post again, and it records the same round with the same reasons.
//
// Such a post is that opening again rather than a second one, and it is a round for both of the
// sweep's readings. No limit holds it back: the slot it is held behind is the one it is itself
// holding (beginPodUpdateSweep), and an issue whose workers the daemon has already told their
// pod is going waits for nothing. Nothing more is charged for it either: charged a second slot,
// it would leave another drifted issue waiting for a slot nothing is using. And the record the
// operator reads names it in a round rather than waiting for one, which is where it is
// (recordPodUpdateSweep).
//
// An entry for this issue always names this round, when there is one: an entry whose pod no
// claim records a process in, nor waits on for its launch (podProcess), is left out of the
// sweep's openings (podUpdateOpenings), and the walk passes over an issue whose claims run in two
// pods. So false here means no opening of this daemon's own is in flight for the issue.
func (sweep *podUpdateSweep) reposts(issue, round string) (podUpdateOpening, bool) {
	opening := sweep.inFlight[issue]
	if opening.round != round {
		return podUpdateOpening{}, false
	}
	sweep.inRound = append(sweep.inRound, issue)
	return opening, true
}

// held names every issue a limit held back at this sweep, with the limit that held it, for the
// one line the sweep logs of them (reconcilePodUpdates).
func (sweep podUpdateSweep) held() []string {
	named := make([]string, len(sweep.waiting))
	for i, h := range sweep.waiting {
		named[i] = fmt.Sprintf("%s (%s)", h.issue, h.limit)
	}
	return named
}

// asEnded is group, the issue's claims, as the round this daemon has ended for the issue leaves it
// (ended, withoutRound): the walk decides the issue from it (reconcileIssuePodUpdate), and the
// slots are counted over it (beginPodUpdateSweep, recordPodUpdateSweep). It is group itself where
// the sweep holds no ended round for the issue.
func (sweep podUpdateSweep) asEnded(issue string, group []supervise.Claim) []supervise.Claim {
	return withoutRound(group, sweep.ended[issue])
}

// beginPodUpdateSweep is what this sweep may open, read once before its walk over the issues.
//
// A slot is held by an issue whose claims carry an open pod round: a claim of it holds the round
// over the pod its claims record, or its claims record two pods with a pod round open, which is a
// replacement in flight and a round being carried like any other (holdsOpenRound). A round over a
// pod the claims no longer record holds none: that pod is gone and the walk ends the round at this
// same sweep (reconcileIssuePodUpdate), so counted it would hold back another issue's opening
// with a slot it is giving up. Nor does a round whose claims record no pod at all: a claim of the
// issue running in a pod again is what says the issue is still being carried by its round. Nor
// does a round this daemon has ended, from the sweep after its end, whatever pod its members
// record (dispatch://INFRA-4109 R6): a member whose machine is in a relaunch takes the end only
// once the relaunch is done, and its claim keeps the round and can keep the round's own pod until
// then, so each group is counted as the ends this daemon posted leave it (withoutRound,
// podUpdateSweep.ended). Counted as it stands, that group would hold a slot for a round no sweep
// decides any more, and an issue waiting for the slot would wait for a relaunch. To those are
// added the rounds this daemon opened at an earlier sweep whose claims have not recorded one yet,
// which are openings all the same: the post that carries a round to a machine is asynchronous and
// a machine in a relaunch can take minutes to take it, so a sweep that counted only the claims
// would read one slot short and open an issue above the limit. Those openings are carried in the
// sweep, because its walk weighs them again at the issue each was made for
// (podUpdateSweep.reposts).
//
// The sweep's own budget is the whole of the per-minute limit, spent at this one sweep rather
// than paced inside it, and nothing at all within podUpdateOpeningGap of the last opening.
//
// This is the walk's reading, and the only one that prunes: the openings and the ended rounds its
// claims no longer need go from this daemon's record of them (podUpdateOpenings, endedRounds).
// The controller's request reads the same sweep and prunes nothing (readPodUpdateSweep). The walk
// reads its claims before it takes the walk's turn — the sweep reads them (reconcileOrphans) and
// runs the runtime's orphan reconcile and refreshStalePlugins first — and a request can take the
// turn in that window with claims read later. Pruned on those newer claims, an entry would be gone
// from under the walk that follows, which decides from its older read. A round this daemon ended
// whose end a relaunching member's machine took in that window is still on that member's claim in
// the walk's read, so the walk would end the round again and write a second lost-work message on
// the issue (podWentWithoutItsRound); and an opening a claim recorded in that window is no round
// in the walk's read, so the walk would read the issue as unopened and charge the limits again.
// The sweeps read their claims one after another, each after the walk before it has ended, so
// every later walk decides from claims no older than the ones this walk prunes on.
func (s *supervision) beginPodUpdateSweep(now time.Time, byIssue map[string][]supervise.Claim) podUpdateSweep {
	return s.podUpdateSweepOf(now, byIssue, true)
}

// readPodUpdateSweep is the sweep beginPodUpdateSweep reads, read for the controller's request
// (postRequestedPodUpdate) over the request's own claims, with nothing pruned: the request
// decides from the same slots, budget, openings and ended rounds, and leaves this daemon's record
// of its openings and of its ended rounds for the walk to prune (beginPodUpdateSweep says why).
func (s *supervision) readPodUpdateSweep(now time.Time, byIssue map[string][]supervise.Claim) podUpdateSweep {
	return s.podUpdateSweepOf(now, byIssue, false)
}

// podUpdateSweepOf is the sweep both readings answer (beginPodUpdateSweep, readPodUpdateSweep),
// built by this one rule so the slots and the budget are counted the same for both. prune is
// whether the reads of the openings and of the ended rounds drop from this daemon's record what
// byIssue no longer needs (podUpdateOpenings, endedRounds); the sweep answered is the same either
// way.
func (s *supervision) podUpdateSweepOf(now time.Time, byIssue map[string][]supervise.Claim, prune bool) podUpdateSweep {
	opened, inFlight := s.podUpdateOpenings(byIssue, prune)
	sweep := podUpdateSweep{inFlight: inFlight, ended: s.endedRounds(byIssue, prune)}
	if rounds := s.cfg.PodUpdateMaxOpenRounds; rounds != nil {
		held := len(inFlight)
		for issue, group := range byIssue {
			if holdsOpenRound(sweep.asEnded(issue, group)) {
				held++
			}
		}
		sweep.slots = podUpdateAllowance{left: *rounds - held, limited: true, set: *rounds}
	}
	if perMinute := s.cfg.PodUpdateRoundsPerMinute; perMinute != nil {
		sweep.budget = podUpdateAllowance{left: *perMinute, limited: true, set: *perMinute}
		if !opened.IsZero() && now.Sub(opened) <= podUpdateOpeningGap {
			sweep.budget.left = 0
		}
	}
	return sweep
}

// podUpdateOpenings is this daemon's own record of the rounds it has opened: when it last opened
// one, and the openings the claims have not recorded yet, by issue. Nothing of it is in the
// store, so a daemon that has just booted opens at its first sweep whatever the one before it
// opened a moment earlier — one interval of openings at worst, which is what the limits are
// written in.
//
// An opening is left out of what is answered as soon as a claim of its issue records that round,
// because the claims then count the slot themselves. It is left out too when no claim of the
// group records a process in that round's own pod, nor waits on that pod for its launch
// (podProcess). That covers two cases. In the first, no claim of the issue records a pod at all:
// the issue holds no slot then, however the post went, and the next sweep reads its pod round
// from the claims as it reads every other. In the second, a claim records another pod, which
// says the pod changed under the opening, and the round over the pod the claims record now is an
// opening of its own, charged like any other.
//
// The second case is what keeps a lost opening from holding its slot for ever. The post that
// carries a round to a machine is asynchronous, and a machine whose claim has failed or retired
// ignores it (supervise's table), so where every claim the round asked fails before its machine
// takes the post, no claim of that issue ever records the round. Read only as "a claim records a
// pod", a sibling claim running in the pod that replaced the round's own would hold the entry —
// and with it one of the project's slots — until the daemon restarts.
//
// prune is whether an opening left out by either rule is also dropped from the record. Only the
// walk prunes (beginPodUpdateSweep); the controller's request answers the same openings and drops
// none (readPodUpdateSweep). The request reads its claims inside the walk's turn, and they can
// be newer than the claims the next walk read before it took that turn: an opening dropped
// because a claim recorded its round in between would be gone for that walk, whose older read
// records no round for the issue, and the walk would read the issue as unopened and charge the
// limits for it again.
//
// The openings are answered rather than counted, because the sweep weighs them twice: once as
// the slots they hold over the whole project, and once at the issue each was made for, whose
// round they say is this daemon's own ask still in flight (beginPodUpdateSweep). What is
// answered is a copy, so the walk reads it without this mutex.
func (s *supervision) podUpdateOpenings(byIssue map[string][]supervise.Claim, prune bool) (time.Time, map[string]podUpdateOpening) {
	s.podUpdateMu.Lock()
	defer s.podUpdateMu.Unlock()
	inFlight := make(map[string]podUpdateOpening, len(s.podUpdateOpened))
	for issue, opening := range s.podUpdateOpened {
		group := byIssue[issue]
		if _, inItsPod := podProcess(group, opening.round); inItsPod && !recordsRound(group, opening.round) {
			inFlight[issue] = opening
		} else if prune {
			delete(s.podUpdateOpened, issue)
		}
	}
	return s.podUpdateOpenedAt, inFlight
}

// recordPodUpdateOpening charges one opening that reached a worker to this sweep and to this
// daemon's record of its own openings, with the reasons its post carries. The time written is
// the sweep's own now, the one every opening of the sweep shares: the per-minute limit is a
// budget for a sweep, not a gap between the openings inside one, and the sweep that follows
// measures its gap from the sweep that opened rather than from whatever the openings' own
// replacements took afterwards. An opening the controller asked for is charged the same way,
// against a sweep read for that one request (requestPodUpdate).
func (s *supervision) recordPodUpdateOpening(sweep *podUpdateSweep, issue, round, reasons string, now time.Time) {
	sweep.charge(issue)
	s.podUpdateMu.Lock()
	defer s.podUpdateMu.Unlock()
	if s.podUpdateOpened == nil {
		s.podUpdateOpened = map[string]podUpdateOpening{}
	}
	s.podUpdateOpened[issue] = podUpdateOpening{round: round, reasons: reasons}
	s.podUpdateOpenedAt = now
}

// recordPodUpdateSweep writes what this sweep decided under the project's two limits, whole and
// at once, for the operator's claim listing to read (podUpdateRoundsView, api.PodUpdateRounds).
// It is written after the walk over the issues and before the replacements that walk left,
// because a replacement decides nothing of it and waits its pod out: written behind them, the
// record an operator reads during a fleet-wide roll would be minutes old at every sweep.
//
// An issue is in a round where its claims, read as the ends this daemon posted leave them
// (withoutRound), hold one of the project's slots (holdsOpenRound), or where the walk read it in
// one of this daemon's own openings, which those same claims cannot yet say: the post that
// carries a round to a machine is asynchronous, and the slot is held from the opening — this
// sweep's own (podUpdateSweep.charge), or an earlier sweep's that is still in flight
// (podUpdateSweep.reposts). The walk is in key order, so reading the issues back in that order
// names each of them once and in the order the operator's line prints them.
//
// The waiting issues are the walk's own record of them (podUpdateSweep.holds), where an issue
// both limits held back is already under the limit on open rounds alone.
func (s *supervision) recordPodUpdateSweep(issues []string, byIssue map[string][]supervise.Claim, sweep podUpdateSweep) {
	inRound := map[string]bool{}
	for _, issue := range sweep.inRound {
		inRound[issue] = true
	}
	rounds := api.PodUpdateRounds{
		Swept:           true,
		MaxOpenRounds:   s.cfg.PodUpdateMaxOpenRounds,
		RoundsPerMinute: s.cfg.PodUpdateRoundsPerMinute,
	}
	for _, issue := range issues {
		if inRound[issue] || holdsOpenRound(sweep.asEnded(issue, byIssue[issue])) {
			rounds.InRound = append(rounds.InRound, issue)
		}
	}
	for _, held := range sweep.waiting {
		switch held.limit {
		case limitPodUpdateOpenRounds:
			rounds.WaitingOnMaxOpenRounds = append(rounds.WaitingOnMaxOpenRounds, held.issue)
		case limitPodUpdateRoundsPerMinute:
			rounds.WaitingOnRoundsPerMinute = append(rounds.WaitingOnRoundsPerMinute, held.issue)
		}
	}
	s.podUpdateRoundsMu.Lock()
	defer s.podUpdateRoundsMu.Unlock()
	s.podUpdateRounds = rounds
}

// podUpdateRoundsView is what the last sweep decided, as the operator's claim listing serves it
// (api.Options.PodUpdateRounds). A daemon that has not swept answers the zero record, whose
// Swept says so: its empty lists are what nothing has decided yet, which is another thing than a
// sweep that held no issue back. A record is written whole and never changed afterwards
// (recordPodUpdateSweep), so the lists this hands out are nobody's to write to.
func (s *supervision) podUpdateRoundsView() api.PodUpdateRounds {
	s.podUpdateRoundsMu.Lock()
	defer s.podUpdateRoundsMu.Unlock()
	return s.podUpdateRounds
}

type observedPodUpdateWait struct {
	view  api.PodUpdateWaitView
	epoch uint64
}

func (s *supervision) beginPodUpdateWaits() {
	s.podUpdateRoundsMu.Lock()
	defer s.podUpdateRoundsMu.Unlock()
	s.podUpdateWaitEpoch++
}

func (s *supervision) recordPodUpdateWait(issue, pod, round, reason string) {
	if !claim.KeyOfProject(s.cfg.Project, issue) {
		return
	}
	s.podUpdateRoundsMu.Lock()
	defer s.podUpdateRoundsMu.Unlock()
	if s.podUpdateWaits == nil {
		s.podUpdateWaits = make(map[string]observedPodUpdateWait)
	}
	s.podUpdateWaits[issue] = observedPodUpdateWait{
		view:  api.PodUpdateWaitView{Issue: issue, Pod: pod, Round: round, Reason: storetext.FarSideError(reason)},
		epoch: s.podUpdateWaitEpoch,
	}
}

func (s *supervision) publishPodUpdateWaits() {
	s.podUpdateRoundsMu.Lock()
	defer s.podUpdateRoundsMu.Unlock()
	for issue, wait := range s.podUpdateWaits {
		if wait.epoch != s.podUpdateWaitEpoch {
			delete(s.podUpdateWaits, issue)
		}
	}
}

func (s *supervision) podUpdateWaitsView() []api.PodUpdateWaitView {
	s.podUpdateRoundsMu.Lock()
	defer s.podUpdateRoundsMu.Unlock()
	if len(s.podUpdateWaits) == 0 {
		return nil
	}
	waits := make([]api.PodUpdateWaitView, 0, len(s.podUpdateWaits))
	for _, wait := range s.podUpdateWaits {
		waits = append(waits, wait.view)
	}
	slices.SortFunc(waits, func(a, b api.PodUpdateWaitView) int { return cmp.Compare(a.Issue, b.Issue) })
	return waits
}

// holdsOpenRound is whether this issue holds one of the project's open-round slots: a claim of it
// holds the round over the pod its claims record, or its claims record two pods — a replacement in
// flight — with a pod round open on one of them. A round over a pod no claim records any more is
// a round over a pod that is gone, which the walk ends (reconcileIssuePodUpdate), and holds no
// slot; nor does a round whose claims record no pod at all. The live round is looked for on every
// claim rather than read off the first claim in a round (openPodRound), because a group read
// while a dead round's end is still on its way can hold that round on one claim and the round
// over the pod in its place on another. Its callers hand it each group as the ends this daemon
// posted leave it (withoutRound, podUpdateSweep.ended), so a round this daemon ended holds no
// slot however long its end takes to reach a member's machine.
func holdsOpenRound(group []supervise.Claim) bool {
	pod, split := groupPod(group)
	if split {
		return openPodRound(group) != ""
	}
	return pod != "" && recordsRound(group, supervise.PodRound(pod))
}

// recordsRound is whether any claim of the group records round, answered or not and open or not.
func recordsRound(group []supervise.Claim, round string) bool {
	return slices.ContainsFunc(group, func(c supervise.Claim) bool { return memberOf(c, round) })
}
