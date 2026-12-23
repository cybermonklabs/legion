package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const callerPodUpdate = "pod_update"

// walkPodUpdates carries every update round of this project one step, over the claims the
// scheduler's full walk read (schedulePodUpdates), and hands back the replacements it decides,
// which the scheduler makes after it, each on a goroutine of its own. A running issue pod is
// never replaced where drift is found: that would end every role mid-turn and delete the
// pod's disk with everything unpushed on it. A pod whose drift is only of kinds its roles keep
// working under (runtime.DriftKind's Drains: the image, the reservation, the operator's volumes and
// mounts, the disk, the sandbox, a role's overlays, the leak check digest, an owner newly served,
// the slots of the issue's plan it was built without) keeps working, however old, until a release
// of it. For a kind that breaks it — the account, the enrollment, the
// exchange identity, the session store, a gh layout from before contract 152, an unreadable shape
// record, a contract below the floor, a pod made below the workspace-merged-heads entry whose
// issue's record names a merged head (mergedHeadsDrift) — and for a start or a claim of a role
// the pod was built without, which waits on the pod (runtime.DriftKind's StartWaits,
// waitingStartDrift), the
// daemon opens a round over the pod instead — each
// role the round asks (roundAsks) is asked, on its own Envoy topic, to do the steps of the update
// message and answer (supervise.UpdateTask holds those steps; openPodUpdate, record.UpdateAsk,
// api's claims/ready-for-update) — and replaces the pod once each of them has answered
// (waitingClaims), no turn runs and no claim with a process in the pod reports background work
// that runs or has sent no report since its last turn started (roundEnd.holding), or at the
// round's bound (pod_update_grace_minutes after the round opened, roundBound) whatever the roles
// said and whatever runs (replacementDue). Before the bound the replacement also waits for a claim
// that a project's pause still keeps and that the round does not ask (unansweredClaims). A role's
// own push is what keeps its work. Before every replacement the daemon reads the pod's workspace
// through a process in the pod, or through the pod's launcher where none runs there
// (readPodWorkspace, R7 of #5285): over a drift the pod's roles can keep working under, a read
// that finds work that no branch or tag on origin holds, or that cannot be made, keeps the pod,
// and the round ends with no replacement (roundKeeps, keepPodForRound). What a role has not pushed
// when a replacement still takes the pod — a round over a drift that breaks the pod
// (runtime.Breaks) — is lost with the pod, unless the pod's disk is a kept volume that the issue's
// next pod mounts (roundKeptVolume), and the issue's architect is told what the replacement took.
// A pod a project's pause holds unused, or one in which a project's pause stopped a role, is the
// exception whatever the drift: its read is the launcher's read of every head of its disk, and
// anything but a clean answer keeps it (roundClock.needsAllHeads).
// An answer from every role the round asks ends the round early once nothing else holds it
// (roundEnd.holding); no answer holds it past the bound. A suspension that holds — the operator's
// or the controller's (supervise.SuspendSource.Holds) — is the one wait that outlasts the bound,
// and only over a pod that is there: a gone pod ends its round whatever the hold (readReplacement).
//
// The round is the issue's, not the locator's: a suspended claim's locator is nil (supervise's
// letGo), and before the bound no pod disk may be deleted before every worker the round asks has
// signalled (roundAsks, waitingClaims). A claim under a suspension that holds (the operator's or
// the controller's) is one of them. So is a claim whose agent a project's pause stopped, while
// the pause still owes that agent a launch: the one exception (podHolds.owes,
// roundClock.passesOver). Any other claim the daemon suspended is not one of
// them: it runs no process and no turn in the pod (dispatch://INFRA-4109 R1). What such a claim
// left unpushed is on the pod's disk, which the read before the replacement reads through a role
// whose process runs in the pod, or through the pod's launcher where none does
// (readPodWorkspace), and the replacement's line names what the read found. Every role claim of one
// issue shares that issue's one Sandbox and pod, so the issue is what groups them. A group whose
// claims' locators name two different pods is left alone this tick: a replacement is already in
// flight, and the next tick reads it settled.
//
// Two kinds of claim are left out of every group, and so out of every decision below. A retired
// claim runs nothing on any pod: it holds no process, it blocks no round, and a round an earlier
// release left recorded on it names a pod that is long gone — read beside a live claim's pod it
// would say, at every tick, that this issue's pod went without its round. A claim with no issue
// (the project controller's) is in no round at all: its pod has no issue workspace and nothing to
// push, and its plugin contract is carried by the stale-plugin relaunch instead
// (supervise's refreshPlugin).
//
// The store never holds the live pod a claim's launch waits on (supervise.Claim.AwaitsPod): only
// the claim's machine holds it. Such a claim records no process and may be its issue's only
// claim, so without that pod the round would have no pod to open over (groupPod). So for each
// claim it groups that records no process, the sweep reads that pod off the claim's machine
// (supervise.Machine.AwaitsPod). That read is the machine's published view and never waits on the
// decision in flight, for the reason roundGroup gives. Nor does the store hold the set that each
// end of a round reads to name its members: the pods in which an agent of a claim registered a
// session (supervise.Claim.RegisteredPods, which workOnRoundPod reads). A claim keeps a pod in it
// after it has started in another pod, so the sweep reads the set off the machine of every claim
// it groups (supervise.Machine.RegisteredPods), from the same published view. A claim that no
// machine of this daemon holds is grouped as the store gives it, with an empty set. What is read
// goes on the group's own copy of the claim and never on the input claims.
// Whom an end names reads one fact of the store
// besides the claims: whether the round's pod mounts a kept volume that an earlier pod of the
// issue mounted (roundPodHoldsEarlierWork). The replacement through a process and the replacement
// by issue read it before they ask the runtime (ReplacePod, ReplaceIssuePod), which can refuse or
// answer that the replacement is no longer due and end nothing; the next sweep then reads it
// again. The finish of a replacement's record outside the round's own call reads it as it ends
// the round (endRecordedRound, endTakenRound).
//
// Everything a round decides comes from durable records, but the pod a claim's launch waits on
// (above): the claim columns — the round, its reasons, when it opened, when each worker was asked,
// when each answered, and when the round held past its bound was told — the decline row an earlier
// round's keep of the pod wrote (store's idle_release_declines, keepPodForRound), and the record of
// each replacement that may take a disk, from before the act until its notice is queued (store's
// pod_replacements, podreplace.go), whose unfinished row holds the issue's round at a sweep
// (finishStanding). A daemon restart therefore resumes a round exactly where it stood, and the
// same records give the same decision, once each claim that waits on its pod has been refused
// again and holds that pod again. Whom an end names reads the set beside that pod too (above). A
// restart forgets it, and the claim's machine reads it again off the stored claim (supervise's
// bootRegisteredPods); what an end names of a claim whose set the restart left unknown is
// workOnRoundPod's to say. This pass keeps the following round state in memory, and none of it
// goes in the store:
//
//   - The pace at which it opens new rounds: when it last opened one, and the issues it has
//     opened one for whose claims have not recorded it yet (podUpdateOpenings). It paces this
//     daemon's own openings and decides no round. A daemon that has just booted opens its first
//     round at its first sweep, one sweep interval after the start.
//   - The rounds it has ended whose end a member's machine has not taken yet (podUpdateEnded).
//     The end is posted to each member, and a machine in a relaunch takes the post only once the
//     relaunch is done, so its claim keeps the round until then. While it does, the sweep reads
//     that claim as the end leaves it: it decides the end once, and the round holds no
//     open-round slot (reconcileIssuePodUpdate, dispatch://INFRA-4109 R6). A daemon that has
//     just booted has lost this record and the posts not taken yet, and it makes the end once
//     more for each claim the store still holds in the round (dispatch://INFRA-3276 R5).
//   - What the launches into an issue's pod decided of the round over it
//     (podUpdateLaunchReplaced). A launch reads the round as it runs, and where the round is over
//     with no role process in its pod, the launch replaces the pod as the round's own replacement
//     (roundPodEndsAtLaunch, dispatch://INFRA-4109 R7); the sweep that then reads that pod gone,
//     or another pod in its place, ends the round as that replacement, with its lines and its
//     message (endRoundALaunchReplaced). The record also holds each launch the reading kept the
//     pod for, so a second launch at once reads the first as a process in the pod. A daemon that
//     has just booted has lost it; the record the launch wrote of the replacement in the store
//     still stands, and the sweep ends the round as that replacement from it (finishStanding),
//     whose line names the members by the same rule (lostClaims), read over the sets the restart
//     read again (above).
//
// The scheduler walks the issues in key order under the walk's turn against replace_pod, then
// dispatches replacements outside that turn. Workspace reads and runtime replacement calls run
// independently per issue, with the existing pod launch turn still serializing each pod's acts.
// Active issues are excluded before replacement recovery and the walk's ended-round snapshot.
// They still get ask-only passes over fresh claims, without another PodUpdateOpen post that
// could race their replacement's end. The full walk keeps its one-minute opening cadence; a
// half-interval ask-only pass between two walks settles round posts, changing no grace or limit.
//
// Those two limits are what keeps one pod template change from waking every worker of the fleet
// in one minute: `pod_update_max_open_rounds` caps how many issues may hold an open round at
// once, and `pod_update_rounds_per_minute` how many rounds a sweep may open (podUpdateSweep).
// Neither ends a round, pauses one, or holds back the ask of one: the gate stands only where
// a new round would open, so a change reaches a few pods first and the rest as those finish.
//
// A pause holds its pod while the store does not read it as unused (podHolds.held; the store's
// unusedPausePod says what still needs a held pod). Its round waits and its bound excludes the held
// span. After the resume, an unused held pod can enter or finish a round, but its disk needs the
// all-heads read's clean answer before the replacement, and so does a pod in which a project's
// pause stopped a role, for as long as that pod runs (roundClock.stopCovers). The clock excludes
// the pause up to the resume or the last owed launch (roundBound).
// A role still owed a launch is a claim the round asks once its agent is ready and waits for, although the pause suspended
// it, by the one exception (podHolds.owes, roundClock.passesOver). The sweep reads the claims from
// memory, so it reads the project's holds once, here, rather than once per issue (podPauseHolds),
// with what the stops of its pauses say of each issue's pods, and hands each issue both with the
// sweep's now as one value (roundClock). Each replacement
// the walk leaves for after it reads the issue's holds again, after its own read of the claims
// (replacePodForRound, replaceIssuePodForRound).
// A sweep that cannot read them decides nothing, since a reading nobody took may not delete a disk
// (replacementWait); the next sweep reads them again.
//
// The walk goes over the issues in key order, and records what it decided under the project's
// limits (recordPodUpdateSweep). It answers the operations it leaves the scheduler to make, each
// issue's finish of its standing records and each replacement it decided, and none where ctx
// ended inside the walk, where the pods a project's pause holds could not be read
// (podPauseHolds), where the records of the replacements of issue pods could not be read
// (standingReplacements), or where the starts that wait for their issue's pod could not be read
// (startsWaitingForPod). It takes the walk's turn (podUpdateWalk) before it reads the pause holds,
// and holds it to its record, so a round the controller asks for (requestPodUpdate) is opened
// before the walk or after that record, and never between its read of the limits
// (beginPodUpdateSweep) and that record, on limits the walk has already spent. It waits for the
// turn as long as a request holds it: a request holds it for its store reads of the claims and of
// the pause holds on the issue's pod (podPauseHolds), its read of the limits
// (readPodUpdateSweep), and its post, whose ask of a ready role first reads the asks still queued
// (askRound). The replacements, the reads before them and the finish of standing records wait on
// a pod or on the API server (readPodWorkspace, replaceForRound, finishStanding), so they are made
// after the walk, outside the turn, each on a goroutine of its own (schedulePodUpdates). The walk
// registers each of them active before it gives up its turn (beginPodOperations), so a request
// that takes the turn next opens no round over the issue's pod while it runs.
//
// While the project release holds the project (projectRelease), the walk does nothing once it has
// the turn: it reads no hold or record, opens no round, finishes no record and decides no
// replacement, since the release asks and deletes the project's pods itself. It reads the mark
// holding the turn, and the release takes that turn once it has set the mark
// (supervision.awaitPodUpdates), so a walk that read the mark clear ends, and registers every
// operation it leaves, before the release waits for those operations and records anything.
//
// periodic is whether the walk is the scheduler's periodic walk, the only walk that hands standing
// records on to finishes; a walk a finish asked for hands none on (schedulePodUpdates). That walk
// decides the issues finishes marked, and each issue whose records the walk would decide before
// their finish, and holds every other issue whose records need a read until the next periodic walk
// hands them on. So a record whose act keeps reading uncertain is read again once a walk interval,
// and two issues' finishes do not each ask for a walk that starts the other's again.
func (s *supervision) walkPodUpdates(ctx context.Context, claims []supervise.Claim, periodic bool) []podOperation {
	issues, byIssue := s.supervisor.podUpdateGroups(claims)
	turn := s.podUpdateWalkTurn()
	select {
	case <-ctx.Done():
		return nil
	case turn <- struct{}{}:
	}
	defer func() { <-turn }()
	if s.plan.release.held() {
		return nil
	}
	now := s.plan.clock.Now()
	grouped := make([]supervise.Claim, 0, len(claims))
	for _, issue := range issues {
		grouped = append(grouped, byIssue[issue]...)
	}
	holds, err := s.podPauseHolds(ctx, "", grouped, now)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the pods a project's pause holds; no update round is decided this sweep",
				"error", err)
		}
		return nil
	}
	// The records of replacements a call or a daemon left standing are read first. An issue with
	// a record whose act the runtime must read is decided nothing of at this sweep, or decided
	// before its records are finished on a goroutine of their own (standingReplacements); a store
	// that cannot be read decides nothing at all: a reading nobody took may not delete a disk.
	standing, err := s.standingReplacements(ctx, claims)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the records of the replacements of issue pods; no update round is decided this sweep",
				"error", err)
		}
		return nil
	}
	if !periodic {
		standing.finishing = nil
	}
	// The starts that wait for their issue's pod, of a role or a slot the pod was built without,
	// read once for the project with the moment each wait
	// began: such a start makes no claim, so the claims say nothing of it, and it opens a round
	// over its pod at once (waitingStartDrift). A store that cannot be read decides nothing, as
	// above: a round found open at the boot would be read without it and ended as one over drift
	// that drains. A start's wait is dated by its row alone, from the try that first ended in it
	// (startsWaitingForPod), so the walk keeps no date of its own and a restart keeps the row's.
	waiting, err := s.startsWaitingForPod(ctx)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the starts that wait for their issue's pod; no update round is decided this sweep",
				"error", err)
		}
		return nil
	}
	s.noteBootRounds(claims)
	sweep := s.beginPodUpdateSweep(now, byIssue)
	s.forgetLaunchRounds(byIssue)
	// A review role's hold is kept for the claims of the sweep's groups alone, so a claim that failed
	// or retired holds nothing (reviewRolePods.keepOnly).
	s.reviewRolePods.keepOnly(byIssue)
	s.forgetBootRounds(byIssue)
	s.markOwedTold(ctx, byIssue)
	// An issue whose claims are all retired has no group (podUpdateGroups), yet a pause's hold
	// still makes its pod the walk's (walkOwnsHeldPod), so the fence tells nothing of a start that
	// waits on it; visit it too so tellPodlessPauseHeldWait tells of that wait.
	visit := issues[:len(issues):len(issues)]
	for issue := range waiting {
		if _, grouped := byIssue[issue]; !grouped && holds[issue].holds.held() {
			visit = append(visit, issue)
		}
	}
	if len(visit) > len(issues) {
		slices.Sort(visit)
	}
	var replacements []podReplacement
	for _, issue := range visit {
		if ctx.Err() != nil {
			return nil
		}
		if standing.held[issue] {
			s.log.Info("supervise: the record of a replacement of this issue's pod stands unfinished, or a replacement of the pod is in flight; no update round of the issue is decided this sweep",
				"issue", issue)
			s.askLivePodRound(ctx, issue)
			continue
		}
		if replace := s.reconcileIssuePodUpdate(ctx, issue, byIssue[issue], waiting[issue], &sweep, s.roundClockAt(now, holds[issue])); replace != nil {
			replacements = append(replacements, *replace)
		}
	}
	if len(sweep.waiting) > 0 {
		s.log.Info("supervise: these drifted issues wait for an update round under this project's limits",
			"waiting", sweep.held())
	}
	s.recordPodUpdateSweep(issues, byIssue, sweep)
	return s.beginPodOperations(podOperationsOf(standing, replacements), standing.marked)
}

// podUpdateWalkTurn is the walk's turn (podUpdateWalk), a one-slot semaphore made at its first
// use: a send takes the turn, and a receive gives it back. The walk holds it from before its read
// of the pause holds to its record, all of it store reads and writes and none of it a read of the
// API server (walkPodUpdates), and the controller's request waits for it at most roundRecordBound
// before it is refused 503 POD_UPDATE_BUSY.
func (s *supervision) podUpdateWalkTurn() chan struct{} {
	s.podUpdateWalkOnce.Do(func() { s.podUpdateWalk = make(chan struct{}, 1) })
	return s.podUpdateWalk
}

// podUpdateGroups is every claim of claims an update round can cover, by issue, each group in
// token order, and those issues in key order. A claim with no issue (the project controller's) is
// in no round, and a retired claim runs nothing on any pod (walkPodUpdates). Each grouped
// claim carries what its machine holds and the store does not: the pod its launch waits on, and
// the pods an agent of it registered a session in (walkPodUpdates says why). The walk groups
// the claims with it, and so do the controller's request (requestPodUpdate) and the fence of a
// start that waits on its pod (the outbox's roleWaitsForItsPod), so each reads an issue's claims
// as the walk does; it reads the supervisor's machines alone.
func (s *supervisor) podUpdateGroups(claims []supervise.Claim) ([]string, map[string][]supervise.Claim) {
	byIssue := map[string][]supervise.Claim{}
	var issues []string
	for _, c := range claims {
		if c.Issue == "" || c.State == supervise.StateRetired {
			continue
		}
		// c is a copy of the claim in claims, so what is set on it stays in the group. Only a
		// claim that records no process is read for the pod its launch waits on, and since when,
		// since every reader takes c.Locator first (podLocator, awaitsRoundPod, awaitingPodClaims,
		// waitBegan). Every claim is read for the pods an agent of it registered a session in,
		// which keep a pod the claim has left since (workOnRoundPod).
		if m, ok := s.Machine(c.Token); ok {
			if c.Locator == nil {
				c.AwaitsPod, c.AwaitsPodSince = m.AwaitsPod()
			}
			c.RegisteredPods = m.RegisteredPods()
		}
		if _, grouped := byIssue[c.Issue]; !grouped {
			issues = append(issues, c.Issue)
		}
		byIssue[c.Issue] = append(byIssue[c.Issue], c)
	}
	for _, group := range byIssue {
		slices.SortFunc(group, func(a, b supervise.Claim) int { return strings.Compare(string(a.Token), string(b.Token)) })
	}
	slices.Sort(issues)
	return issues, byIssue
}

// podHolds is what a project's pause did to one issue's pod as a sweep reads it
// (store.Store.PausePodHoldsSince): each hold that stands on the pod, each that ended, or whose
// pause let out a launch of the pod, since the oldest round of the sweep opened, and each whose
// pause still owes a role of the pod a launch, with each role it owes one
// (store.PausePodHold.Owed, decision 12 of dispatch://INFRA-3759). While a pause of the project
// is in force it also holds a standing hold for each pause stop a claim of the issue owes the
// store, which is no row of the store's (owedStopHolds).
type podHolds []store.PausePodHold

// held is whether a hold that stands on the pod still keeps it now: the pod is not read as unused
// (store.PausePodHold.UnusedSince zero; the store's unusedPausePod says what still needs a held pod,
// and awaited and lacked read more holds as unused). A round over such a pod waits, and no round opens over
// it. A hold that stands over an unused pod (unused) is not held. The walk reads a hold by it
// (roundClock.held), and so does the fence of a start that waits on the pod, over the hold
// store.Store.PausePodHoldOf reads (the outbox's podlessWaitNotice), so both read one rule.
func (h podHolds) held() bool {
	for _, hold := range h {
		if hold.EndedAt.IsZero() && hold.UnusedSince.IsZero() {
			return true
		}
	}
	return false
}

// unused is whether a hold stands on the pod while the pod is read as unused
// (store.PausePodHold.UnusedSince, from the store's unusedPausePod, from awaited, or from lacked). Such a hold
// keeps no round from opening or going on. The round's read before its replacement is then the
// read of every head of the disk (readPodWorkspace's allHeads, roundClock.needsAllHeads), which
// keeps the pod where it finds work or fails (roundKeeps), and a last word replaces the pod only
// over that read's clean answer (allHeadsRefusal).
func (h podHolds) unused() bool {
	return slices.ContainsFunc(h, func(hold store.PausePodHold) bool { return !hold.UnusedSince.IsZero() })
}

// awaited is h as a round over the issue's pod reads it: a hold that stands only for claims of the
// issue (store.PausePodHold.ClaimsOnly), each of which records no process and has a launch that
// waits on the round over this very pod (awaitsRoundPod), reads as unused from the end of the
// hold's latest pause (ClaimsOnlySince). Such a launch is refused until that round replaces the pod
// (runtime.AwaitingPodRound), and the claim stays launching, which the store reads as a claim that
// may run (claimMayRun): were the hold held for it, no round would open, and the launch would wait
// for ever. Read as unused, the round opens, and its replacement still needs the launcher's read of
// every head of the disk to find it clean (allHeadsRefusal). A launch that a pause owes such a
// claim's role keeps the pod until the round's bound (owes). group is the issue's claims, each
// with the pod its launch waits on (supervise.Claim.AwaitsPod); a group that records no pod, or
// two, leaves h as it is. podPauseHolds reads every hold through it.
func (h podHolds) awaited(group []supervise.Claim) podHolds {
	pod, split := groupPod(group)
	if pod == "" || split {
		return h
	}
	round := supervise.PodRound(pod)
	waits := func(token claim.Token) bool {
		return slices.ContainsFunc(group, func(c supervise.Claim) bool { return c.Token == token && awaitsRoundPod(c, round) })
	}
	read := slices.Clone(h)
	for i, hold := range read {
		if hold.EndedAt.IsZero() && hold.UnusedSince.IsZero() && !hold.ClaimsOnlySince.IsZero() &&
			len(hold.ClaimsOnly) > 0 && !slices.ContainsFunc(hold.ClaimsOnly, func(token claim.Token) bool { return !waits(token) }) {
			read[i].UnusedSince = hold.ClaimsOnlySince
		}
	}
	return read
}

// lacked is h as a reader of the issue's pod reads it where the pod was built without some roles
// (runtime.IssuePodRoles): a standing hold that only roles without a recorded process still need
// (store.PausePodHold.RolesOnly) reads as unused from the end of the hold's latest pause
// (RolesOnlySince) where the issue's live pod lacks every one of those roles (podLacksAllRoles).
func (h podHolds) lacked(issue string, rt any) podHolds {
	if _, ok := rt.(runtime.IssuePodRoles); !ok {
		return h
	}
	var read podHolds
	for i, hold := range h {
		if hold.EndedAt.IsZero() && hold.UnusedSince.IsZero() && !hold.RolesOnlySince.IsZero() &&
			podLacksAllRoles(rt, issue, hold.RolesOnly) {
			if read == nil {
				read = slices.Clone(h)
			}
			read[i].UnusedSince = hold.RolesOnlySince
		}
	}
	if read == nil {
		return h
	}
	return read
}

// keptForWaitingLaunch is whether a hold awaited reads as unused stands on view's pod, and a read of
// the pod's disk since that hold's pause ended keeps it, of which the controller was told: the
// issue's decline on record (store.PausePodHold.Decline) was read in this pod, or in a pod the
// runtime could not name, at or after the pause's end, and found work that origin lacks, failed, or
// found no path of the pod that can read it. For a read that failed, pods.DeclineUnreadRetry has
// not passed since (pods.IdleDecline.RetryDue). The controller was told where the row records its
// update-stalled notice (pods.IdleDecline.ControllerTold, recordPodKept), or the decline is of a
// pod no path can read, whose observation queued its controller notice once (store's recordNoReader).
// A person's confirmation that the workspace of such a pod can go, holding against the issue's
// claims (view.Claims, pods.IdleDecline.Confirmed), ends that hold where no stop of a project's
// pause covers the pod: the next round's read finds the confirmation (roundConfirmed). Over a pod a
// stop covers, a confirmation ends nothing, since only a clean read of every head lets that pod go,
// so the hold stands whatever confirmation holds.
// A round over such a pod keeps it again (roundKeeps), and the launch still waits, so the sweep
// opens no round over it while this holds (reconcileIssuePodUpdate). A round reopened at each sweep
// would spend the project's round limits and a launcher's read for nothing. A row a silent keep
// wrote told nobody and holds nothing back: the next round's keep tells the controller. The
// controller's request still opens a round (requestPodUpdate), and an open round goes on.
func (h podHolds) keptForWaitingLaunch(view pods.IdleView, now time.Time) bool {
	return slices.ContainsFunc(h, func(hold store.PausePodHold) bool {
		decline := hold.Decline
		if view.PauseStopCovers() {
			decline.Confirmation = pods.ReleaseConfirmation{}
		}
		checked := decline.CheckedAt
		if checked.Before(decline.At) {
			checked = decline.At
		}
		told := decline.ControllerTold || decline.Reason == pods.DeclineWorkspaceNoReader
		return hold.EndedAt.IsZero() && !hold.ClaimsOnlySince.IsZero() && hold.UnusedSince.Equal(hold.ClaimsOnlySince) &&
			told && !decline.At.IsZero() && (decline.PodUID == "" || decline.PodUID == view.PodUID) &&
			!checked.Before(hold.ClaimsOnlySince) && !decline.RetryDue(now) && !decline.Confirmed(view)
	})
}

// since is how long the holds kept the pod from opened on, read at now: each hold's span after
// opened, up to the moment it counts to (heldUntil). A round's bound moves by it
// (roundClock.roundBound).
func (h podHolds) since(opened, now time.Time) time.Duration {
	var held time.Duration
	for _, hold := range h {
		start, end := hold.HeldAt, heldUntil(hold, now)
		if start.Before(opened) {
			start = opened
		}
		if end.After(start) {
			held += end.Sub(start)
		}
	}
	return held
}

// heldUntil is the moment hold counts as keeping its pod to, read at now, for the round's bound
// alone (roundClock.roundBound), which is the one reader of the latest let-out of all the roles.
// A hold that stands over an unused pod (store.PausePodHold.UnusedSince) counts to the latest
// pause's end, and any other standing hold counts to now. A hold that ended at the resume or at a role's
// ready counts to the later of that end and the latest let-out of a launch its pause held for a
// role of the pod (store.PausePodHold.LetOut), which is the sweep's own now while such a launch
// still waits in the wake pacing's queue: a role whose launch waits its turn in the wake pacing
// can answer no round, and the pause, not the role, kept it from taking a turn, as the stuck clock of its
// resume counts nothing before that let-out either (decision 14 of dispatch://INFRA-3759). A hold
// a deletion ended counts to that end: the pod is gone.
func heldUntil(hold store.PausePodHold, now time.Time) time.Time {
	switch {
	case !hold.UnusedSince.IsZero():
		return hold.UnusedSince
	case hold.EndedAt.IsZero():
		return now
	case hold.End == store.PausePodHoldDeleted || !hold.LetOut.After(hold.EndedAt):
		return hold.EndedAt
	default:
		return hold.LetOut
	}
}

// owes is whether a project's pause still keeps the pod of round for c's work. It is the one
// statement of that rule: the round's sets read it (roundClock.passesOver), and so do the claims
// that hold the replacement through a process for an answer (unansweredClaims) and what holds the
// pod of a round with no process in it (roundPodEnds), for every claim of the issue, the claim of
// a launch into the pod included (roundPodEndsAtLaunch). Three things must all be true:
//
//   - A hold that no deletion ended owes c's role a launch (owedLaunch): the store reads, role by
//     role, that the role has not run in the pod since the pause stopped it
//     (store.PausePodHold.Owed). A hold a deletion ended keeps nothing: the pod is gone.
//   - c has not answered the round (answered). A claim that answered pushed its work first, so the
//     pod keeps nothing for it.
//   - c is still the pause's now. It is suspended released, since its held start has not run
//     (supervise.Claim.Released). Or it records no process and it is not suspended, failed or
//     retired (supervise.Claim.Gone). That is the launch the pause still owes the role, in each
//     state the launch can be in. The wake pacing or the pause's gate parks it, or its launch
//     decision runs (supervise's waitOnMachine). A daemon restart restored it launch_uncertain,
//     and the release of that launch made it queued (supervisor.restore,
//     supervise.Claim.ReleasedLaunch). Or the launch forgot the role's lost session, so the claim
//     records no session until its new agent registers (supervise's startFresh).
//
// All three are read from the claim, the round and the store's list of owed roles, and nothing
// else. The decision that parks a launch writes the claim launching in that same decision
// (waitOnMachine). So no reading waits for a write that comes later, such as the let-out that the
// daemon writes on a goroutine of its own after the park (pause.go). A role that came up in the pod
// is owed nothing. A claim suspended by any other source than a release (the daemon's own rule, a
// root's exit, a project release, an unknown source, the operator or the controller) is gone and
// not released, and so is a failed or a retired claim. None of them is the pause's, whatever
// another role of the pod still waits for. A hold that keeps the pod needs no case here: a round
// waits over such a pod, and no round opens over it (held). A hold the store reads as unused owes
// no role a launch: the store reads a pod as unused only where no pause owes a role of the issue
// one. A hold read as unused because only launches that wait on the round's own pod keep it
// (awaited) can owe one, and this keeps the pod for it until the round's bound.
func (h podHolds) owes(c supervise.Claim, round string) bool {
	return h.owedLaunch(c.Role) && !answered(c, round) && (c.Released() || c.Locator == nil && !c.Gone())
}

// owedLaunch is whether a hold of the pod that no deletion ended owes role a launch
// (store.PausePodHold.Owed). One pause can hold the pod twice: a hold ends at a role's ready while
// the pause stands, and a later stop of the same pause opens a second hold. The store reads the
// resumes of a hold by its pause and its issue, so both holds name the role, and either answers.
func (h podHolds) owedLaunch(role claim.Role) bool {
	for _, hold := range h {
		if hold.End != store.PausePodHoldDeleted && slices.Contains(hold.Owed, role) {
			return true
		}
	}
	return false
}

// podPause is what a project's pause did to one issue's pod as one read of the pause's holds takes
// it (podPauseHolds): the holds of the pod (podHolds), what the stops of the project's pauses that
// stopped a role of the issue say of the issue's pods (pods.PauseStopPods, pauseStopPods), and
// the first claim of the issue whose machine was in a decision at that read's one reading of the
// supervised machines, made before the store's holds and stopped rows (deciding, decidingClaim).
// The stops those machines owe are in the holds and the stops already.
type podPause struct {
	holds    podHolds
	stops    pods.PauseStopPods
	deciding decidingClaim
}

// podPauseHolds is what a project's pause did to the project's pods, by issue (podPause). The
// holds are every hold that stands, every hold that ended, or whose pause let out a launch of its
// pod, since the oldest round any of claims records opened, and every hold whose pause still owes
// a role of its pod a launch, with each role it owes one. These are the holds a round's bound can
// move by (podHolds.since) and the holds that can still keep a pod for a role (podHolds.owes). Each
// issue's holds are read through its claims (podHolds.awaited) and the pod's lacked roles
// (podHolds.lacked).
//
// While a pause of the project is in force, each pause stop a supervised claim's machine owes the
// store adds a hold that stands to its issue's holds (owedStopHolds), including retired claims
// and stops of earlier pauses. After the pause too, each owed stop covers the pod it names, which
// may be replaced only over a clean read of every head of its disk (roundClock.needsAllHeads).
//
// One pass over every supervised machine (claimStopViews) is made first, before the store's holds
// and stopped rows. It supplies both protections, and each issue's first claim in a decision at it
// is kept on the issue's podPause (deciding), which a round clock carries (roundClockAt), so a
// replacement reads a decision in flight from the same reading. forIssue is the one issue whose pod
// the caller decides, and "" for the sweep, which decides every issue's. The stops are read for the
// issues of claims and for forIssue, owed stops among them (pauseStopPods): a caller's claims of
// forIssue leave out its retired claims (roundGroup), so a pod whose every claim has retired still
// has its stops read. The store's holds are of forIssue alone where it is set, so their read probes
// no other issue's claims (store.PausePodHoldsSince), and of every issue where it is "". The reading
// of the machines is of every issue either way, and so are the holds its owed stops add and its
// deciding claims. A stop whose repair lands between that reading and the store's reads is found in
// one of them, where the other order could find it in neither.
func (s *supervision) podPauseHolds(ctx context.Context, forIssue string, claims []supervise.Claim, now time.Time) (map[string]podPause, error) {
	views := s.claimStopViews("", "")
	if s.afterMachinesRead != nil {
		s.afterMachinesRead()
	}
	since := now
	groups := map[string][]supervise.Claim{}
	for _, c := range claims {
		if c.UpdateOpenedAt != nil && c.UpdateOpenedAt.Before(since) {
			since = *c.UpdateOpenedAt
		}
		groups[c.Issue] = append(groups[c.Issue], c)
	}
	owed := s.owedStopHolds(views.owed, now)
	var issues []string
	if forIssue != "" {
		issues = []string{forIssue}
	}
	read, err := s.supervisor.store.PausePodHoldsSince(ctx, s.cfg.Project, since, now, issues)
	if s.afterPauseHoldsRead != nil {
		s.afterPauseHoldsRead()
	}
	if err != nil {
		return nil, err
	}
	holds := map[string]podHolds{}
	for _, hold := range read {
		holds[hold.Issue] = append(holds[hold.Issue], hold)
	}
	for issue, of := range holds {
		holds[issue] = of.awaited(groups[issue]).lacked(issue, s.supervisor.deps.Runtime)
	}
	for issue, of := range owed {
		holds[issue] = append(holds[issue], of...)
	}
	asked := slices.Collect(maps.Keys(groups))
	if _, named := groups[forIssue]; forIssue != "" && !named {
		asked = append(asked, forIssue)
	}
	stops, err := s.pauseStopPods(ctx, asked, views.covers)
	if err != nil {
		return nil, err
	}
	byIssue := make(map[string]podPause, len(holds)+len(stops)+len(views.deciding))
	for issue, of := range holds {
		byIssue[issue] = podPause{holds: of}
	}
	for issue, of := range stops {
		pause := byIssue[issue]
		pause.stops = of
		byIssue[issue] = pause
	}
	for issue, deciding := range views.deciding {
		pause := byIssue[issue]
		pause.deciding = deciding
		byIssue[issue] = pause
	}
	return byIssue, nil
}

// pauseStopsBoundLine is the line the daemon writes where it binds the stopped rows of an issue
// that name no pod to the issue's live pod (pauseStopPods): which pod those stops cover from then
// on.
const pauseStopsBoundLine = "supervise: stops of a project's pause that stopped a role of this issue name no pod; they now name the pod the issue runs, which they cover until that pod goes"

// pauseStopPods is, by issue, what the stops of the project's pauses that stopped a role of each of
// issues say of the issue's pods (pods.PauseStopPods): the rows of project_pause_stops that ended
// stopped, of any pause, ended or open (store.Store.PauseStopPodsOf), merged with owed, by issue,
// the pods the stops the supervised machines owe the store cover (claimStops.covers). An issue of
// issues no stop names is absent, and so is every issue that is not of issues, whatever owed holds
// of it.
//
// A row that names no pod — written before the store kept a stop's pod, or with no pod known — is
// bound here to the issue's live pod as the runtime reads it (runtime.IssuePodReader,
// store.Store.BindPauseStopPods) and logged (pauseStopsBoundLine), so it covers that pod and not
// the issue's next one, after a restart too, and an issue with no pod at that read leaves it
// covering none. Until a bind lands it covers whatever pod the issue has (Unbound): a runtime that
// reads no issue's pod, or cannot read this one, binds nothing, and a bind the store refuses is
// logged and leaves the row unbound, which errs on the side that keeps a pod. A read of the rows
// that fails is the error. The owed stops are merged after the bind: none is a row to bind, and
// one that names no pod covers whatever pod the issue has until its record lands.
func (s *supervision) pauseStopPods(ctx context.Context, issues []string, owed map[string]pods.PauseStopPods) (map[string]pods.PauseStopPods, error) {
	issues = slices.DeleteFunc(issues, func(issue string) bool { return issue == "" })
	if len(issues) == 0 {
		return nil, nil
	}
	stops, err := s.supervisor.store.PauseStopPodsOf(ctx, s.cfg.Project, issues)
	if err != nil {
		return nil, err
	}
	if reader, ok := s.runtime.(runtime.IssuePodReader); ok {
		for issue, of := range stops {
			if !of.Unbound {
				continue
			}
			pod, read := reader.IssuePod(issue)
			if !read {
				continue
			}
			if err := s.supervisor.store.BindPauseStopPods(ctx, s.cfg.Project, issue, pod); err != nil {
				if ctx.Err() == nil {
					s.log.Error("supervise: bind the stops of a project's pause that name no pod to the issue's live pod; they cover whatever pod the issue has until a later read binds them",
						"issue", issue, "pod", pod, "error", err)
				}
				continue
			}
			s.log.Info(pauseStopsBoundLine, "issue", issue, "pod", pod)
			of.Unbound = false
			if pod != "" {
				of = of.With(pod)
			}
			stops[issue] = of
		}
	}
	for _, issue := range issues {
		of, owes := owed[issue]
		if !owes {
			continue
		}
		if stops == nil {
			stops = map[string]pods.PauseStopPods{}
		}
		stops[issue] = stops[issue].Merge(of)
	}
	return stops, nil
}

// owedStopHoldsLine is the line the daemon writes once for each pause stop a claim's machine owes
// the store that a read of the pause's holds counts as a hold of the issue's pod (owedStopHolds):
// why the pod's update round waits.
const owedStopHoldsLine = "supervise: a project's pause stopped a role of this issue and the store has not taken the stop's record, which the claim's machine owes it; the stop holds the issue's pod as the pause's hold does, so no update round reads or replaces the pod while a pause of the project is in force"

// owedStopHolds counts one standing hold for each pause stop a supervised machine owes while a
// pause of the project is in force, including retired claims and stops of earlier pauses. owedBy
// comes from claimStopViews, the same reading that supplies the pods those stops cover. Each hold
// is held from the stop's moment, or now for a stop that names none. Such a hold is no row of the
// store's: its ID is zero, and so is each field only the store's reads fill (UnusedSince, LetOut,
// Owed and the rest), so every reader of the holds reads it as a hold that stands and keeps the pod
// (podHolds.held). It stands in for the store's own hold only until the machine's repair of the
// stop lands, which opens that hold where the pause is still in force (projectPause.stopTx).
//
// A pause's stop writes the stopped claim and the pod's hold in one transaction
// (supervise.Deps.PauseStopped), and the machine still publishes the claim stopped when that
// transaction fails and owes the stop until a later decision's repair lands it (supervise's
// owedClaimWrite.stops): the store holds no hold of the pod meanwhile. The machine publishes the
// stops it owes on its view, which claimStopViews reads without waiting on the decision in flight
// (Machine.OwedPauseStops, never Machine.Claim): the decision in flight can be a launch that waits
// on the very launch turn a last word reads the holds under (replacementDue,
// roundPodEndsAtLaunch). A stop of an earlier pause can stay owed through its resume and into a
// later pause, and it counts there too, as the store's need test reads any open pause and not
// only the pause that made a hold (pausePodNeededOnlyByClaims in internal/store). While no pause
// is in force it counts none: the rules after a resume read the pod from the store's holds alone.
//
// Each stop it counts that the claim's machine still owes is logged once, naming the issue, the
// claim, the pause and the pod the stop names (owedStopHoldsLine, noteOwedStops). Every read first
// forgets each logged stop whose claim's machine, as it publishes at that moment, no longer owes
// it, whether a pause is in force or not (forgetRepairedOwedStops). A snapshot still supplies its
// holds and coverage after a repair, but does not log a repaired stop again.
func (s *supervision) owedStopHolds(owedBy map[claim.Token]owedClaimStops, now time.Time) map[string]podHolds {
	s.forgetRepairedOwedStops()
	if !s.pauseInForce() {
		return nil
	}
	var holds map[string]podHolds
	for token, c := range owedBy {
		owed := c.stops
		newly := s.noteOwedStops(token, owed)
		if holds == nil {
			holds = map[string]podHolds{}
		}
		for _, stop := range owed {
			at := stop.At
			if at.IsZero() {
				at = now
			}
			holds[c.issue] = append(holds[c.issue], store.PausePodHold{Pause: stop.Pause, Project: s.cfg.Project, Issue: c.issue, HeldAt: at})
		}
		for _, stop := range newly {
			s.log.Info(owedStopHoldsLine, "issue", c.issue, "claim", token, "role", c.role, "pause", stop.Pause,
				"pod", stop.PodUID, "stoppedAt", stop.At)
		}
	}
	return holds
}

// forgetRepairedOwedStops forgets each logged stop (owedStopsLogged) that its claim's machine, as it
// publishes now (Machine.OwedPauseStops, read under owedStopsLoggedMu), no longer owes, and every
// stop of a claim the daemon does not supervise, at every read of the pause's holds, whether a
// pause is in force or not. A stop still owed stays logged across later pauses.
//
// It asks the machine rather than the read's own reading of the machines (claimStopViews): the
// sweep, the controller's request and the launches' hook read the holds each on a goroutine of its
// own, and a reading taken before a stop became owed, whose forget ran after another read had
// logged that stop, would forget it, and the next read would log it again. The machine is found
// without the supervisor's mu (supervisedMachine), which a Create holds across a store write, so
// no read of the holds waits on that write here.
//
// noteOwedStops also checks the live machine under this mutex before recording a stop, so a stale
// read cannot restore a repaired stop that a later read forgot.
func (s *supervision) forgetRepairedOwedStops() {
	s.owedStopsLoggedMu.Lock()
	defer s.owedStopsLoggedMu.Unlock()
	for token, logged := range s.owedStopsLogged {
		var owed []supervise.PauseStop
		if m, ok := s.supervisor.supervisedMachine(token); ok {
			owed = m.OwedPauseStops()
		}
		if kept := stillOwed(logged, owed); len(kept) > 0 {
			s.owedStopsLogged[token] = kept
		} else {
			delete(s.owedStopsLogged, token)
		}
	}
}

// noteOwedStops records owed, the pause stops token's machine owed the store as one read made while
// a pause is in force found them, against the stops of token already logged (owedStopsLogged).
// Each stop not logged yet and still owed by the live machine is recorded and answered, for its
// caller to log once. Both checks run under owedStopsLoggedMu: a stale snapshot must not record a
// repaired stop after another read forgot it. It forgets nothing (forgetRepairedOwedStops), and
// a read made while no pause is in force records nothing, so a stop that stays owed through a
// resume is not logged again under the next pause.
func (s *supervision) noteOwedStops(token claim.Token, owed []supervise.PauseStop) []supervise.PauseStop {
	s.owedStopsLoggedMu.Lock()
	defer s.owedStopsLoggedMu.Unlock()
	logged := s.owedStopsLogged[token]
	var newly []supervise.PauseStop
	var current []supervise.PauseStop
	for _, stop := range owed {
		if slices.Contains(logged, stop.Pause) {
			continue
		}
		if current == nil {
			m, ok := s.supervisor.supervisedMachine(token)
			if !ok {
				return nil
			}
			current = m.OwedPauseStops()
			if len(current) == 0 {
				return nil
			}
		}
		if !slices.ContainsFunc(current, func(owed supervise.PauseStop) bool { return owed.Pause == stop.Pause }) {
			continue
		}
		logged = append(logged, stop.Pause)
		newly = append(newly, stop)
	}
	if len(newly) == 0 {
		return nil
	}
	if s.owedStopsLogged == nil {
		s.owedStopsLogged = map[claim.Token][]int64{}
	}
	s.owedStopsLogged[token] = logged
	return newly
}

// stillOwed is logged, the pauses whose stop of one claim is logged (owedStopsLogged), without each
// pause whose stop is not among owed, the stops the claim's machine owes the store as it publishes
// them now. It reuses logged's array: forgetRepairedOwedStops holds owedStopsLoggedMu and puts the
// answer in the map in logged's place, or deletes the claim's entry.
func stillOwed(logged []int64, owed []supervise.PauseStop) []int64 {
	return slices.DeleteFunc(logged, func(pause int64) bool {
		return !slices.ContainsFunc(owed, func(stop supervise.PauseStop) bool { return stop.Pause == pause })
	})
}

// reconcileIssuePodUpdate carries one issue's pod round a step. group is every claim of the issue
// that has not retired, whatever state it is in, in token order (podUpdateGroups). waiting is the
// starts that wait for the issue's pod, which make no claim, each a role with the task's branch it
// names, if any, and when its wait began, as its rows record it (startsWaitingForPod).
//
// The decisions are taken in this order, and the order is the rule. A round the sweep has already
// ended comes first, and is not decided again (below). A round open over a pod other than the one
// the claims record is over: that pod went, and the pod the claims record now is the one in its
// place. Such a round ends at that sweep, by the one rule for a round whose pod went
// (endRoundWhosePodWent), whatever the runtime says of the pod that replaced it, its drift
// included — a drifting replacement is given a round of its own at a later sweep, an
// opening under the project's limits like any other — and the end is posted to the members of
// that round alone (endPodUpdates), so a claim already in a round over the new pod stays in it.
// Then the drift, which is also what says the pod is not there: a round open over a pod the
// runtime no longer has ends at that reading, and a pod whose drift is only of kinds its roles keep
// working under and that no start waits on (runtime.DriftReasons.OpensRound false), with no round
// open over it, needs no replacement and keeps working, however old (dispatch://INFRA-4754). A
// round open over the pod the claims still record goes on, drift or no drift, once this daemon has
// read that pod's drift since its boot: once opened, such a round ends only by replacing its pod,
// by keeping it for the work on its disk (keepPodForRound), or because that pod is gone. The one
// exception is the first reading since the boot of a round the daemon found open, by claim here or
// by issue (podlessRound): where that drift only drains and no start waits on it, the round ends
// with no replacement (endRoundOverDrainingDrift), and its pod keeps working. Only then is a
// complete round acted on, and only then is a round opened, for a kind that breaks or for a start
// that waits on the pod (waitingStartDrift), or kept open. A pod whose drift opens a round only
// for a waiting start or claim, nothing of it breaking, opens none while a decline of that pod
// stands whose read came after the oldest such wait began (podKeepStands): that read found work
// that origin does not hold, or failed, and a round opened again before a role of the issue starts
// or runs a turn would ask every role again and read the same work. The controller is told of the
// wait then (tellWaitHeld). A decline read before every such wait began holds no round back. A
// round over drift that breaks a pod a stop of a project's pause covers opens only where the
// issue's decline of that pod does not stand (podDeclineStands).
//
// The sweep decides the end of a round once (dispatch://INFRA-4109 R6). Every end it makes is
// posted to the round's members and kept as the issue's ended round (endPodUpdates,
// podUpdateEnded). The post is asynchronous: a member whose machine is in a relaunch takes it
// only once the relaunch is done, and its claim records the round until then. While a claim
// records that round, the sweep reads the claim as the end leaves it, in no round
// (withoutRound), and it decides, logs, posts and writes on the issue nothing of that round.
// Read as it stands, the round would be ended again at every sweep, with its end posted to each
// member again and its message written on the issue again: OSSV-522's round was ended at each of
// 11 sweeps while its implementer's machine relaunched. Within one daemon a post to a machine's
// queue is never lost (inbox), so the end reaches every member.
//
// Only the ended round is read as over. One group can hold the dead pod's round on one claim and
// the round over the pod in its place on another (endPodUpdates), and that other round is decided
// as usual, from the group as the end leaves it. Where no claim records another round, nothing
// else of the issue is decided at that sweep: its claims are not yet as the end leaves them, what
// they record of the pod can be the pod the ended round was opened over, and a round opened from
// that pod would be the ended round again. The issue's next round can open from the first sweep
// after the end reaches every member, and the ended round holds no slot meanwhile
// (beginPodUpdateSweep).
//
// A restart forgets the ended rounds and the posts not taken yet, and the store keeps the round on
// each claim whose machine did not take the end, for the next boot to restore. The end of a round
// over a replaced pod is read from the claims, so that boot makes the end once more. Waiting for
// the pod in its place to stop drifting would leave such a round open for as long as that pod
// drifted, and the dead round's slot would hold the issue's own next round back behind the
// project's open-round limit (dispatch://INFRA-3276, R5).
//
// A claim whose launch the runtime refused for want of its pod's update round records no process,
// and the pod its launch waits on stands in for one (supervise.Claim.AwaitsPod, podLocator): under
// dispatch_token_broker with no transition token, a launch that would keep a live pod built
// before the exchange identity is refused at every try until that pod's round replaces it, and
// such a claim may be the issue's only one. So that pod is the group's pod (groupPod), its drift
// is read through that claim (groupDrift), and the round opens over it as over a pod a process
// runs in. The round waits on no answer and no turn of such a claim, since it has no process
// there (waitingClaims). Which such claims a gone pod names as having lost work is lostClaims'
// question, and which ones a replacement's line names is unwaitedOnThePod's. Where no claim
// records a process in the pod, the pod is replaced through it (podProcess), and its next try,
// within a minute, comes up in the pod that replaced it (dispatch://INFRA-4425 R4). Which
// replacement of the pod comes first, whether it reads the workspace, and what it tells the issue
// of such a claim are written once, in the doc of lostWaitingClaims.
//
// A group whose claims record no pod at all, neither a process nor a pod a launch waits on,
// decides nothing from its claims: no locator is no evidence either way — every claim of the
// issue may be suspended (letGo clears the locator), or the one live claim may be minutes into a
// relaunch. So the runtime is asked, by the issue alone, which pod the issue's Sandbox holds now
// (podlessRound): another pod than the round's, or none, is the round's pod gone, and the round
// ends as a gone pod's round does. The round's own pod is replaced by issue where nothing holds it
// (roundPodEnds, dispatch://INFRA-4109 R7), and otherwise, or with no answer, the round waits for
// a claim to record a pod again. A launch into that pod reads the same rule as it runs
// (roundPodEndsAtLaunch), so a launch that comes before the sweep replaces the pod itself.
//
// A group whose claims record a pod the runtime no longer has ends the round open over it at
// that sweep, and decides nothing else (groupDrift, podGone, endRoundOverAGonePod). It is one of
// the readings that say a pod went, beside a different pod in its place and, where no claim
// records a pod, the runtime's word on the issue's Sandbox, and the round ends on whichever the
// sweep reaches first.
//
// A group whose claims record a pod the runtime cannot read decides nothing at that sweep: no
// round opens over it and none ends (groupDrift, podUnread), and the next sweep reads it again.
// Past the bound of a round open over it, that read holds the round, and the controller is told
// of it once; where a suspension that holds is over an agent of the round, the notice names each
// such hold and its holder in its place (tellUnreadPod, tellUpdateStalled).
//
// A pod a launch replaced as its round's own replacement (roundPodEndsAtLaunch) is read gone by
// the same readings, and the round it was the pod of ends at whichever comes first as the
// replacement the round made (endRoundALaunchReplaced, podUpdateLaunchReplaced), with the line of
// a replacement by issue, which names the members that had not answered and whose work may be on
// the pod's disk (lostClaims), and what the pod's launcher read before it, and not as a pod that
// went without its round. A daemon that has just booted has lost that record, and ends such a
// round as that replacement from the record the launch wrote in the store before it
// (finishStanding), whose line names the members by the same rule.
//
// Which reading that is, and when it comes, changes nothing the issue is told, because the
// report is read from the round's own record and from where each member's work may be
// (workOnRoundPod) rather than from where any claim's process is now. The round records, on each
// claim it asked, the round that claim left and whether it had answered when it left (supervise's
// leftPodRoundAt), and only the round's end clears either. So a claim relaunched into the pod that
// replaced this one is a member of the round still, with the part the dead pod left it; a role
// first started in that new pod is no member and is named nothing; and an earlier sweep's end
// landing on some claims before others takes those claims out of the round rather than into the
// report. What the pod took with it is the members who neither answered nor left having answered
// and whose work may be on that pod's disk (lostClaims), which is a different question from whom
// a replacement waits for (unansweredClaims).
//
// It reports the replacement it leaves the sweep: the replacement of a complete round's pod, or of
// the pod of a round that has no role process in it and that nothing holds (by issue), which the
// sweep makes after its whole walk over the issues, or nil where there is nothing left to do for
// the issue (schedulePodUpdates, podReplacement).
//
// clock is the sweep's now and what a project's pause did to the issue's pod (roundClock), built
// once for the issue: each round bound and each pause hold read below comes from it, and an
// opening is recorded at its now. A hold that still protects paused or owed work
// refuses an opening (roundClock.held, openPodUpdateUnderLimits). An otherwise
// unused post-pause hold advances that clock but protects its disk with the
// complete all-head read before replacement.
func (s *supervision) reconcileIssuePodUpdate(ctx context.Context, issue string, group []supervise.Claim, waiting []record.WaitingStart, sweep *podUpdateSweep, clock roundClock) *podReplacement {
	if sweep.ended[issue] != "" {
		// A claim of the issue still records the round the sweep has ended (podUpdateSweep.ended
		// keeps no other), so the issue is decided from the group as that end leaves it.
		group = sweep.asEnded(issue, group)
		if openPodRound(group) == "" {
			return nil
		}
	}
	ownership, pod := walkOwnsPod(group, clock.held())
	switch ownership {
	case walkOwnsNoPod:
		// The walk does not own the pod (walkOwnsPod): no drift can be read of a pod no claim
		// records, so no round opens over it, and the walk tells nothing of it. A start that waits
		// on the issue's live pod is its own fence's to tell (the outbox's podlessWaitNotice).
		return nil
	case walkOwnsSplitPods:
		s.log.Info("supervise: the claims of this issue run in two pods; their update round waits for the replacement in flight",
			"issue", issue)
		return nil
	case walkOwnsPodlessRound:
		return s.podlessRound(ctx, issue, group, openPodRound(group), waiting, clock)
	case walkOwnsHeldPod:
		// A start that waits on the issue's live pod still waits for that pod's round, or for its
		// release, and while the hold of an ended pause keeps the pod neither comes, so the
		// controller is told (tellPodlessPauseHeldWait).
		s.tellPodlessPauseHeldWait(ctx, issue, group, waiting, clock.holds)
		return nil
	case walkOwnsRecordedPod:
		// The walk below reads the drift of the pod the claims record and decides its round.
	default:
		s.log.Error("supervise: walkOwnsPod answered a way of owning a pod the walk has no case for; the walk decides nothing for this issue",
			"issue", issue, "ownership", int(ownership))
		return nil
	}
	open := openPodRound(group)
	round := supervise.PodRound(pod)
	if open != "" && open != round {
		// The claims record the pod that replaced the round's own, which is the evidence that the
		// round's pod went. A launch into the round's pod may have replaced it as the round's own
		// replacement (roundPodEndsAtLaunch). Otherwise the pod was replaced where it stood for a
		// failure of its own — a terminal pod, a failed init container, a superseded disk, a lost
		// launcher binding — while a worker still had work to push. Its work stays only where the
		// issue's Sandbox still holds the kept volume that it held when the round opened, and the
		// issue's next launch keeps that volume (podWentWithoutItsRound, roundKeptVolume); an
		// ephemeral disk went with the pod. The round ends by the one rule for a round whose pod
		// went (endRoundWhosePodWent), counted from the group this walk decided from. Nothing of the
		// pod in its place decides anything here: the round was opened over a pod that is not
		// there, no answer and no replacement can end it any more, and the drift of the new pod is
		// that pod's own round to open.
		s.endRoundWhosePodWent(ctx, issue, group, open, pod, podWentOverLine)
		return nil
	}
	drift := s.groupDrift(ctx, issue, group, pod, waiting)
	if drift.reading == podGone {
		s.endRoundOverAGonePod(ctx, issue, group, open, pod)
		return nil
	}
	if drift.reading == podRead && (drift.recordUnread || drift.plans.err() != nil) && !drift.reasons.OpensRound() && open != "" && s.bootRoundUnread(group, open) {
		// The first reading since the boot of a round found open then, where nothing the reading
		// holds breaks or is waited on by a start, and the repository the issue's record holds
		// cannot be read, or the plan's role of a start that waits on the pod or of a claim on it
		// cannot (podDrift.plans): the issue may have left the pod's repository, a drift that
		// breaks the pod (runtime.DriftRepository), or that wait may need the pod replaced, so the
		// round is not ended as one over drift that drains. It is read as an unread pod is, and the
		// next sweep reads it again.
		drift.reading = podUnread
	}
	if drift.reading != podRead {
		// The unread pod decides nothing, and past the bound of a round open over it the
		// controller is told of the round once; where holds are over its agents, each hold and its
		// holder are told in its place (tellUnreadPod). The snapshot says first whether the bound
		// has come and whether the round was told (lateRoundUntold), so a round before its bound
		// costs no read of the machines. A sweep the daemon cancelled read nothing of the
		// pod, and tells nothing.
		if open != "" && ctx.Err() == nil && s.lateRoundUntold(group, open, clock) {
			told := s.noticeGroup(group)
			s.tellUnreadPod(ctx, issue, told, open, pod, s.roundTerms(group, open), heldClaims(told, open, clock), clock)
		}
		return nil
	}
	if open != "" && s.bootRoundUnread(group, open) {
		// The round's boot mark goes only once this reading's end or restatement is recorded
		// (takeBootRound below): a launch reads the mark before the sweep's end
		// (roundPodEndsAtLaunch), so at every moment it sees one or the other.
		if !drift.reasons.OpensRound() {
			// A round open at the boot, an older daemon's or one this daemon opened before its
			// restart for a start or a claim that waited, over a pod whose drift only drains and that
			// no start waits on: the pod's roles keep working under that drift, so the round ends with
			// no replacement (dispatch://INFRA-4754 R1). A claim's wait is in its machine's memory only
			// (supervise.Claim.AwaitsPod), and this reading, by claim, reads the pod only through a
			// claim's process or the pod its launch waits on (groupDrift, podLocator), so a round only
			// that wait opened ends here when this reading comes before the claim's next try records
			// the pod again (launchUnfinished, its minute's retry); the sweep after that try reads the
			// wait and opens the round again. The readings by issue (podlessBootReading,
			// bootReadingAtLaunch) read the pod for the role of every claim of the issue that has not
			// retired (bootIssuePodDrift, groupRoles) and the slots its plan names (planSlotsDrift), so
			// they keep such a round going while any claim of a role the pod lacks remains, or the plan
			// names a slot it lacks, even where a machine lost its wait at the restart.
			s.endRoundOverDrainingDrift(issue, group, open, pod, drift.reasons)
			s.takeBootRound(open)
			return nil
		}
		// A round open at the boot over drift that breaks, or that a start waits on, goes on, and
		// its recorded reasons are written again from this reading, so the reason of each kind that
		// breaks carries the marker (runtime.BreakingDrift) that tells the round's replacement the
		// drift breaks the pod, and a round only a waiting start opens carries none.
		s.restateRoundReasons(issue, group, open, drift.reasons)
		s.takeBootRound(open)
	}
	if open == "" && !drift.reasons.OpensRound() {
		// Ordinary draining drift does not open a round.
		return nil
	}
	// The deliveries held for review roles on the pod, read once for this reading, so the wait the
	// decline is read against and the waits a notice names are the same (waitBegan, waitingRoles).
	holds := s.reviewRolePods.held(issue, pod)
	if open == "" && !drift.reasons.Breaks() {
		// A start or a claim that waits on the pod opens this round (waitingStartDrift, rolesDrift: a
		// role or slot the pod was built without), and so does a slot its plan names that the pod was
		// built without, with no
		// waiting start (planSlotsDrift, runtime.PlanSlotsDrift); and nothing of the drift breaks
		// the pod, so the round's read keeps a pod whose workspace holds work that origin does not
		// hold (roundKeeps). While a decline of this pod stands whose read came after the oldest
		// such wait began (podKeepStands, waitBegan) — an earlier round's keep, the idle release's
		// own decline or a left pod's close, one row of the issue — the walk opens none: no role of
		// the issue has started or run a turn since that read, so a round now would ask every role
		// again and its read would find the same work. The controller is told of each start and
		// each claim that waits on the pod then, once for the decline (tellWaitHeld): a claim
		// records the pod, so the walk owns it (walkOwnsPod) and the fence of a start tells nothing
		// of the wait (the outbox's podlessWaitNotice), so what is told is what the walk decided. A
		// decline read before every wait began holds nothing back: no round has asked the roles to
		// push for these waits, so the round opens, and its own read keeps the pod again or
		// replaces it. Once the decline ends, the next sweep opens the round. A decline that cannot
		// be read opens nothing at this sweep, since nobody has read whether it stands, and nor
		// does a reading whose plan of a wait could not be read (podDrift.plans): that wait is dated
		// nowhere, so the oldest wait the decline is read against is unknown, and the walk reads no
		// decline and tells nothing. The next sweep reads both again.
		if drift.plans.err() != nil {
			return nil
		}
		declined, stands, err := s.podKeepStands(ctx, issue, pod, group, waitBegan(s.runtime, issue, pod, group, waiting, drift.plans, holds), clock)
		if err != nil {
			if ctx.Err() == nil {
				s.log.Error("supervise: read whether a decline of this issue's pod stands; no round opens over it this sweep for the starts and claims that wait on it",
					"issue", issue, "pod", pod, "error", err)
			}
			return nil
		}
		if stands {
			s.tellWaitHeld(ctx, issue, pod, group, waiting, drift.plans, holds, declined)
			return nil
		}
	}
	// The drift as a round would record it: each reason of a drift that breaks the pod first,
	// opening on runtime.BreakingDrift (runtime.DriftReasons.String), so the record opens on the
	// mark where one of its reasons does.
	// An earlier round's keep of the pod for work on its disk (keepPodForRound) holds back a round
	// over drift that breaks the pod in two cases only; otherwise the keep's row is the idle
	// release's to read, as its own decline, and holds back only a round that a waiting start alone
	// opens (above). The first is a held pod that only a launch waiting for its round needs, whose
	// keep the controller was told of: while that keep stands, the sweep opens no round over the pod
	// (podHolds.keptForWaitingLaunch, below). The second is a pod a stop of a project's pause covers
	// (roundClock.stopCovers): such a pod goes only over a clean read of every head of its disk
	// whatever the drift (roundKeeps), so the issue's decline of that pod holds the round back as the
	// rule below says, since the round would ask the pod's ready roles again and read the same work
	// again at every sweep. The project's controller can still open a round over either pod
	// (requestPodUpdate reads neither), and that round's own read decides whether the pod goes.
	terms := drift.reasons.String()
	// The drift this tick read opens a round and decides nothing of a round already open past the
	// first reading after a boot: a round's terms are fixed at its open (dispatch://INFRA-2981
	// R9), so what an open round's notices and its replacement name is its own recorded reasons
	// (roundReasons), and what its post carries is those and its own recorded repository
	// (roundRepository). That holds where the drift has gone away too — an operator rolled the
	// release back — and the round replaces the pod all the same, and where a drift that breaks
	// the pod came after the open: the round is read by the reasons it recorded, and the next
	// round is over that drift (spec v23). The round has already asked each role it asks
	// (roundAsks) to do the steps of its update message (supervise.UpdateTask) and to start no new
	// work, and no path is left that lets a role carry on in the pod it was told would be
	// replaced. Replacing it is one restart of each role in its own session, which the
	// alternative — a release of the answered roles that the daemon alone knows about — is not.
	// The two exceptions are both the first reading since the boot of a round found open: over
	// drift that only drains and that no start waits on it ended above, and over drift that breaks
	// or that a start waits on its reasons were written again above.
	//
	// One live read, given to both decisions below, so the claims the replacement waits on and
	// the claims the post records the round on, which the ask then reaches, are one set. Read
	// live by the replacement and from the snapshot by the post, a claim whose session registered
	// after the tick's read would block the round in the one and be no worker of it in the other:
	// the replacement would wait on that claim for an answer to a round the post never recorded
	// on it, so no ask would reach it, and the round would run to its bound waiting for a worker
	// nothing had asked anything of.
	//
	// The replacement reads that set masked (live), and the post and the ask read it as the claims
	// hold it (told): unaskedClaims says why the ask may not read it masked.
	told, live := s.liveGroup(group)
	if open != "" {
		// A round open here is over the pod the claims record, the one round this issue can be
		// in: a round over any other pod has ended above.
		terms, repository := s.roundTerms(group, open), roundRepository(group, open)
		if replace, decided := s.completePodUpdate(ctx, issue, group, live, open, pod, terms, clock); decided {
			return replace
		}
		// A round the claims record is posted again at every tick, which records nothing new on
		// a claim that holds it, and no limit holds that post back: a round held back after it
		// opened would leave its workers waiting in a pod the daemon has already told them is
		// going, and these limits are about how fast a change reaches the fleet, not about how
		// long a round may run.
		s.openPodUpdate(ctx, issue, told, pod, terms, repository, clock)
		return nil
	}
	// A round the claims do not record is an opening, which a project's pause holding the pod or
	// the project's limits may hold back, or this daemon's own opening still in flight, posted
	// again (openPodUpdateUnderLimits). Its post carries the repository this tick read the pod
	// built from (podDrift.repository). A new opening's line names each of its reasons by kind.
	// The sweep opens none over a held pod whose waiting launch a read since the pause kept
	// (podHolds.keptForWaitingLaunch). A pod no hold stands on needs no view of its claims.
	if len(clock.holds) > 0 {
		view := declineView(issue, pod, group)
		view.PauseStops = clock.stops
		if clock.holds.keptForWaitingLaunch(view, clock.now) {
			s.log.Info(keptForWaitingLaunchLine, "issue", issue, "pod", pod, "kinds", drift.reasons.Kinds(), "reasons", terms)
			return nil
		}
	}
	// No round opens over a pod a stop of a project's pause covers while the issue's decline of that
	// pod stands (podDeclineStands; pods.IdleDecline.Stands says what ends it), except where a launch
	// waits for the round (awaitsRoundPod) and the decline told the controller nothing
	// (pods.IdleDecline.ControllerTold), such as a launch's silent keep (recordPauseStopKept): only
	// that round's keep tells the controller that a launch waits (recordPodKept), and where every
	// claim of the issue waits or is suspended nothing else ends the decline. The controller's
	// decline that keep writes then holds the next sweeps back. A decline that cannot be read opens
	// nothing at this sweep, as for a waiting start (above). A pause's hold that keeps the pod is the
	// opening's own to name (openPodUpdateUnderLimits), so the decline is not read then.
	if drift.reasons.Breaks() && !clock.held() && clock.stopCovers(pod) {
		view := declineView(issue, pod, group)
		view.PauseStops = clock.stops
		declined, stands, err := s.podDeclineStands(ctx, view, clock.now)
		if err != nil {
			if ctx.Err() == nil {
				s.log.Error("supervise: read whether a decline of this issue's pod stands; no round opens this sweep over this pod, in which a project's pause stopped a role",
					"issue", issue, "pod", pod, "error", err)
			}
			return nil
		}
		if stands && (declined.ControllerTold || declined.Reason == pods.DeclineWorkspaceNoReader ||
			!slices.ContainsFunc(group, func(c supervise.Claim) bool { return awaitsRoundPod(c, round) })) {
			s.logStoppedPodKept(issue, pod, declined, drift.reasons, terms)
			return nil
		}
	}
	switch step := s.openPodUpdateUnderLimits(ctx, sweep, issue, told, pod, terms, drift.repository, clock); {
	case step.pauseHeld:
		s.log.Info("supervise: a project's pause holds this drifted issue's pod; no update round opens over it until the hold ends",
			"issue", issue, "pod", pod, "kinds", drift.reasons.Kinds(), "reasons", terms)
		// A hold that outlives its pause holds back the round a start or a claim that waits on
		// the pod needs, and no role of the pod may come up to end it: the controller is told.
		s.tellPauseHeldWait(ctx, issue, pod, group, waiting, drift.plans, holds, clock.holds)
	case step.held != "":
		// A limit of the project holds the opening back (podUpdateSweep.holds), and the sweep's
		// one line names every issue held (walkPodUpdates). Where a start or a claim waits on the
		// pod for this round, the controller is told, once for each wait (tellLimitHeldWait).
		s.tellLimitHeldWait(ctx, issue, pod, group, waiting, drift.plans, holds, step.held, step.heldSet, clock.now)
	case step.opened:
		s.log.Info(roundOpensLine, "issue", issue, "round", round, "pod", pod, "kinds", drift.reasons.Kinds(), "reasons", terms)
	}
	return nil
}

// roundOpensLine is the line the sweep writes where it opens a round, naming each of the round's
// reasons by kind (runtime.DriftKind) beside the reasons themselves.
const roundOpensLine = "supervise: an update round opens over this issue's pod for drift that breaks it or that a start waits on"

// keptForWaitingLaunchLine is the line the sweep writes at each sweep in which it opens no round
// over a held pod that a read since the pause kept for a launch that waits on that round
// (podHolds.keptForWaitingLaunch).
const keptForWaitingLaunchLine = "supervise: a read of this held pod's disk since its project's pause found work that origin lacks, or failed, and only a launch that waits for the pod's round keeps it; the sweep opens no round over the pod, and the controller was told when the round kept it"

// stoppedPodKeptOpensNoRoundLine is the line the sweep writes at each sweep in which it opens no
// round over a pod a stop of a project's pause covers while the issue's decline of that pod stands
// and either told the controller or has no launch waiting for the round (podDeclineStands,
// logStoppedPodKept).
const stoppedPodKeptOpensNoRoundLine = "supervise: a project's pause stopped a role in this issue's pod, and the issue's decline of the pod stands, after a read found work that origin lacks or could not be made; the sweep opens no update round over the pod until a live claim of the issue starts a turn, a claim's process is started again, the claims record another pod, or, for a read that could not be made, the retry time passes"

// logStoppedPodKept writes why the sweep opens no round over pod, which a stop of a project's
// pause covers, while declined, the issue's decline of it, stands (stoppedPodKeptOpensNoRoundLine):
// the issue, the pod, the decline's reason and the moment of its last read
// (pods.IdleDecline.Checked), which a turn or a start must come after to end it, and, for a read
// that could not be made, the moment the retry is due (pods.DeclineUnreadRetry after that read),
// with the drift the round would open over.
func (s *supervision) logStoppedPodKept(issue, pod string, declined pods.IdleDecline, reasons runtime.DriftReasons, terms string) {
	checked := declined.Checked()
	attrs := []any{"issue", issue, "pod", pod, "decline", declined.Reason, "declinePod", declined.PodUID, "lastRead", checked}
	if declined.Reason == pods.DeclineWorkspaceUnread {
		attrs = append(attrs, "retryAt", checked.Add(pods.DeclineUnreadRetry))
	}
	s.log.Info(stoppedPodKeptOpensNoRoundLine, append(attrs, "kinds", reasons.Kinds(), "reasons", terms)...)
}

// roundEndsOverDrainingDriftLine is the line the sweep writes where a round open at the boot ends
// with no replacement (endRoundOverDrainingDrift).
const roundEndsOverDrainingDriftLine = "supervise: the update round open at the daemon's boot is over drift its pod's roles keep working under; it ends with no replacement and the pod keeps working"

// noteBootRounds records, at the daemon's first sweep, every pod round a claim of claims records
// that a reading of its pod's drift decides: the rounds found open at the boot, which an older
// daemon opened over drift it recorded as text, whose pod's drift no sweep of this daemon has read
// yet (podUpdateBootRounds). Every later sweep records nothing: a round this daemon opens is opened
// on a reading of its own, and is never one of these. A round that keeps its terms at the boot
// (keepsItsTermsAtBoot) is not one either.
func (s *supervision) noteBootRounds(claims []supervise.Claim) {
	s.podUpdateBootMu.Lock()
	defer s.podUpdateBootMu.Unlock()
	if s.podUpdateBootSwept {
		return
	}
	s.podUpdateBootSwept = true
	s.podUpdateBootRounds = map[string]bool{}
	for _, c := range claims {
		if supervise.IsPodRound(c.UpdateRound) && !keepsItsTermsAtBoot(c.UpdateReasons) {
			s.podUpdateBootRounds[c.UpdateRound] = true
		}
	}
}

// bootRoundUnread is whether round, which a claim of group records, is a round found open at the
// boot whose pod's drift no sweep has read yet: before the first sweep every round a claim records
// is one, since this daemon has opened none, but a round that keeps its terms at the boot
// (keepsItsTermsAtBoot) never is.
func (s *supervision) bootRoundUnread(group []supervise.Claim, round string) bool {
	if keepsItsTermsAtBoot(roundReasons(group, round)) {
		return false
	}
	s.podUpdateBootMu.Lock()
	defer s.podUpdateBootMu.Unlock()
	return !s.podUpdateBootSwept || s.podUpdateBootRounds[round]
}

// keepsItsTermsAtBoot is whether reasons, the reasons a round recorded at its open, fix what the
// round is over whatever a reading of its pod's drift finds after a restart, so that no such
// reading ends it or writes its reasons again: it goes on under those terms, as every round does
// (dispatch://INFRA-2981 R9). Such are the reasons of a round the project's controller asked for
// (controllerAskedRound), which no drift opened, and reasons that open on runtime.BreakingDrift
// (runtime.Breaks), which a daemon recorded over drift that breaks the pod: every round this
// release opens over such drift, and an older daemon's round over a drift it marked (R7 of #5285).
// A round this release opened only for a start or a claim that waits on the pod (a start of a
// role or a slot the pod was built without, a claim of such a role)
// records no mark (waitingStartDrift, rolesDrift), so the first reading after a restart decides
// it: it goes on while a start still waits on the pod or a claim of a role the pod lacks remains,
// and ends with no replacement once neither does (reconcileIssuePodUpdate). The reading by claim
// reads such a claim only once its next try records its wait again (supervise.Claim.AwaitsPod).
func keepsItsTermsAtBoot(reasons string) bool {
	return controllerAskedRound(reasons) || runtime.Breaks(reasons)
}

// controllerAskedRound is whether reasons, the reasons a round recorded at its open, are those of a
// round the project's controller asked for (requestedPodUpdateReasons): the daemon writes them
// itself (requestPodUpdate), and no drift's reason reads so.
func controllerAskedRound(reasons string) bool {
	return reasons == requestedPodUpdateReasons
}

// takeBootRound marks round's pod's drift read, and answers whether round was a round found open
// at the boot whose drift no sweep had read: this reading is the one that decides it
// (dispatch://INFRA-4754 R1).
func (s *supervision) takeBootRound(round string) bool {
	s.podUpdateBootMu.Lock()
	defer s.podUpdateBootMu.Unlock()
	if !s.podUpdateBootRounds[round] {
		return false
	}
	delete(s.podUpdateBootRounds, round)
	return true
}

// forgetBootRounds drops every round found open at the boot that no claim of the sweep's groups
// records any more: it ended by another way before a sweep read its drift (its pod gone, or
// replaced at a launch), and the pod it was over is gone, so its id never comes back. The terms a
// boot reading wrote again for a round (podUpdateRestated) go the same way, once no claim records
// the round.
func (s *supervision) forgetBootRounds(byIssue map[string][]supervise.Claim) {
	s.podUpdateBootMu.Lock()
	defer s.podUpdateBootMu.Unlock()
	recorded := func(round string) bool {
		for _, group := range byIssue {
			if slices.ContainsFunc(group, func(c supervise.Claim) bool { return c.UpdateRound == round }) {
				return true
			}
		}
		return false
	}
	for round := range s.podUpdateBootRounds {
		if !recorded(round) {
			delete(s.podUpdateBootRounds, round)
		}
	}
	for round := range s.podUpdateRestated {
		if !recorded(round) {
			delete(s.podUpdateRestated, round)
		}
	}
}

// endRoundOverDrainingDrift ends round, found open at the daemon's boot, at the first sweep that
// reads its pod's drift, by claim or by issue, where that drift is only of kinds that drain
// (dispatch://INFRA-4754 R1). An older daemon opened it, with its reasons as text, for drift this
// daemon keeps a pod for: the pod's roles keep working under it, so nothing is replaced and
// nothing is lost. The end is posted to each member (endPodUpdates), and each claim's machine
// releases the task the round held back (supervise's endPodUpdate), so every role the round asked
// goes on working in the pod it is in. Nothing is written on the issue: no work went anywhere.
func (s *supervision) endRoundOverDrainingDrift(issue string, group []supervise.Claim, round, pod string, reasons runtime.DriftReasons) {
	s.log.Info(roundEndsOverDrainingDriftLine, "issue", issue, "round", round, "pod", pod,
		"kinds", reasons.Kinds(), "reasons", reasons.String(), "terms", roundReasons(group, round))
	s.endPodUpdates(issue, group, round)
}

// restateRoundLine is the line the sweep writes where a round found open at the boot goes on over
// drift that breaks its pod, and its reasons are written again (restateRoundReasons).
const restateRoundLine = "supervise: the update round open at the daemon's boot goes on over drift that breaks its pod; its reasons are written again with the marker of a drift that breaks"

// restateRoundReasons writes the recorded reasons of round, found open at the daemon's boot, again
// from reasons, this daemon's first reading of its pod's drift since the boot, which holds a kind
// that breaks (dispatch://INFRA-4754 R1). An older daemon recorded the round's reasons as text
// with no marker; written again, the reason of each kind that breaks starts with
// runtime.BreakingDrift, the mark a reader of the round's reasons tells a drift that breaks the pod
// by (dispatch://INFRA-3271's R7). Each member's machine writes the reasons and nothing else
// (supervise.PodUpdateOpen.Restate), each when it takes the post: a machine inside a launch's
// decision takes it only once that launch is over, so a snapshot of the claims can still show the
// older text. The daemon keeps the terms it wrote (podUpdateRestated) for every decision of the
// round to read (roundTerms) before it posts them, and answers them.
func (s *supervision) restateRoundReasons(issue string, group []supervise.Claim, round string, reasons runtime.DriftReasons) string {
	terms := reasons.String()
	s.log.Info(restateRoundLine, "issue", issue, "round", round, "kinds", reasons.Kinds(),
		"was", roundReasons(group, round), "reasons", terms)
	s.podUpdateBootMu.Lock()
	if s.podUpdateRestated == nil {
		s.podUpdateRestated = map[string]string{}
	}
	s.podUpdateRestated[round] = terms
	s.podUpdateBootMu.Unlock()
	for _, c := range group {
		if !memberOf(c, round) {
			continue
		}
		s.supervisor.post(c.Token, supervise.PodUpdateOpen{Claim: c.Token, Round: round, Reasons: terms, Restate: true})
	}
	return terms
}

// roundTerms is the reasons round is decided by: those a boot reading wrote again for it
// (restateRoundReasons, podUpdateRestated), where one did, and otherwise those group's claims
// record (roundReasons). A machine takes the terms written again only when it takes their post,
// so a group read before then, a launching claim's own above all, can still record the older,
// unmarked text. Every reader of a round's terms reads them here, so a round over a drift that
// breaks the pod is never read as one its roles could keep working under: the sweep's completion
// of an open round (reconcileIssuePodUpdate), a launch's keep and its replacement record
// (roundPodEndsAtLaunch), the end of a round a launch replaced (endRoundALaunchReplaced), the
// replacement by issue (podlessRound), the round's ask (askRound), the late-round notices
// (tellUnreadPod, tellPodlessRound), the message on a pod that went before its round was over
// (podWentWithoutItsRound) and the controller's answer over an open round
// (postRequestedPodUpdate). Three places read the claims' own record on purpose, each of a round
// found open at the boot before any restatement holds: bootRoundUnread, which asks whether that
// record keeps its terms (keepsItsTermsAtBoot), and the lines endRoundOverDrainingDrift and
// restateRoundReasons log of the older text.
func (s *supervision) roundTerms(group []supervise.Claim, round string) string {
	s.podUpdateBootMu.Lock()
	terms := s.podUpdateRestated[round]
	s.podUpdateBootMu.Unlock()
	return cmp.Or(terms, roundReasons(group, round))
}

// completePodUpdate decides a round that is over. Before the round's bound that is every claim
// the round asks (roundAsks, waitingClaims) having answered, no claim that a project's pause still
// keeps and that the round does not ask (unansweredClaims, dispatch://INFRA-4109 R8), no claim of
// the group running a turn, and no claim with a process in the round's pod whose activity report
// names background work that runs or that has sent no report since its last turn started
// (backgroundClaims). Waiting for no claim to be working keeps the promise that no worker is
// stopped mid-turn before the bound — a worker answers from inside a turn, and that turn ends a
// moment later. Waiting for the reports keeps the same promise for the work a turn left running:
// a subagent or a background job is no turn, and it ends with the pod (dispatch://INFRA-4203 R1).
// A claim the round passes over (roundClock.passesOver) holds nothing here, whatever it left in
// the workspace (dispatch://INFRA-4109 R1). At the bound (roundBound) neither an answer, a turn
// nor a report holds the round any more, and the pod is replaced whatever the roles said and
// whatever runs (dispatch://INFRA-2981 R2, as dispatch://INFRA-4203 R1 changes it). It reports
// whether it decided the round, and with it the pod replacement that decision leaves the sweep to
// make.
//
// The replacement is handed back rather than made here because it waits its pod out, and the
// scheduler makes each of this walk's replacements after the walk, outside its turn, on a
// goroutine of its own (schedulePodUpdates, replacePodForRound). Everything else this round is
// owed before the replacement — the log line, the notice of a round that has outlived its bound
// — is decided here, where the claims the walk read are. What the replacement itself is owed —
// the read of the issue's workspace where the round passed over a claim, the line that names
// each claim the round did not wait for and what the read found, and the message on the issue —
// is the replacement's, from the claims it reads again: the replacement handed back carries
// nothing of the claims (podReplacement).
//
// Every wait is read from the claims as their machines hold them now (live), never from the
// sweep's snapshot, because this is where the deletion of a disk is decided. The snapshot is the
// scheduler's, read once at the start of its walk, and after a fleet-wide roll it is minutes
// old by the time this issue is reached. A turn that starts inside that window is in the live
// read alone; a sweep deciding from the snapshot would end that turn before the round's bound
// and delete its disk. A claim whose machine is deciding reads as unanswered in the live read,
// which this is given masked (masked). A round the fresh read finds unanswered before its bound
// (unansweredClaims) is simply not complete: this reports that it decided nothing, and the post
// below keeps the round recorded on every claim. The snapshot is kept for one thing only:
// saying, in the log line, that the fresh read differs from it rather than that a worker never
// answered. The snapshot is read by the same rule (unansweredClaims), so the line says that only
// where the fresh read alone finds a claim that has not answered, and it says that the claim has
// not answered or its machine was deciding: the masked read cannot tell the two apart.
//
// The activity report is the one exception. The activity route writes it to the store and posts
// nothing to a machine, so the live read takes it from the group's own store rows (roundGroup),
// and those rows are the sweep's snapshot, up to one sweep old. A report that came after the
// snapshot is not lost: the replacement and its last word read the store again before they act
// (replacePodForRound, replacementDue), and a report of running work refuses the replacement
// there.
//
// Even that read is older than the act by the time the act is made, because the replacement
// runs after the walk. The replacement reads the claims once more immediately before it calls
// the runtime, and carries the daemon's own last word into the call behind that
// (replacePodForRound, replacementDue).
//
// A round with no live claim that records a process in its pod, nor one whose launch waits on
// that pod (podProcess), has nothing to replace the pod through, and ends on nothing the claims
// say: the runtime is asked about the pod itself (roundWithNoProcessInItsPod). A pod it answers
// gone ends the round. A pod it answers there is replaced by issue where nothing holds it
// (roundPodEnds, dispatch://INFRA-4109 R7), so no launch goes into a pod the round is about to
// replace. Once opened, a round ends by replacing its pod or because that pod is gone, and no
// locator is no evidence either way. The pod is asked about before a suspension that holds is
// weighed: a gone pod ends its round whatever the hold, and the hold keeps its place wherever the
// pod is there.
//
// Four readings hold a round past its bound, and each is told once, at the bound, naming the
// reading (tellLateRound): a suspension that holds, named with its holder (tellUpdateStalled); no
// process in the round's pod; two pods at once; and a pod the runtime cannot read. No process in
// the round's pod holds the round past its bound only where the runtime replaces no pod by issue
// (runtime.IssuePodReplacer). Where it does, the pod is replaced at the bound, and only a
// replacement by issue that the runtime refuses holds the round, which is told as a refused
// ReplacePod is (replaceIssuePodForRound). A pod the runtime cannot read is read so either before
// this is reached (reconcileIssuePodUpdate's podUnread) or when the round's own pod is asked about
// (roundWithNoProcessInItsPod). Such a read decides nothing, and a suspension that holds read in
// the same live group is told in its place (tellUnreadPod): one round is told once, and only a
// resume can end that hold. A round that waits for an answer, a turn or a report of background
// work before its bound tells nobody: the bound ends that wait by itself.
//
// A pod a project's pause holds waits as a suspension that holds does, whatever the clock says,
// and tells nobody (waitsForPause, decision 12 of dispatch://INFRA-3759): the pause is a person's
// or the controller's act, and its resume and a role's ready end the hold. The round's bound
// moves by the time the pod was held, counted on to the let-out of the last launch the pause held
// for a role of the pod (clock, roundClock.roundBound). The replacement left to the sweep carries
// none of those holds: it reads them again after its own read of the claims (replacePodForRound).
func (s *supervision) completePodUpdate(ctx context.Context, issue string, snapshot, live []supervise.Claim, round, pod, reasons string, clock roundClock) (*podReplacement, bool) {
	reading := readReplacement(live, round, clock)
	switch reading.wait {
	case waitsForResume:
		s.waitForResume(ctx, issue, live, round, pod, reasons, reading.held, clock)
		// The round is not decided: the post below keeps it recorded on every claim, and asks
		// a claim it has not asked yet, as it does for a round that waits for an answer.
		return nil, false
	case waitsForPause:
		s.log.Info("supervise: a project's pause holds the pod of this update round; the replacement waits for the hold to end",
			"issue", issue, "round", round, "pod", pod)
		// Not decided either: the post below keeps the round recorded, as for a suspension that
		// holds.
		return nil, false
	case waitsForAnswer:
		if len(unansweredClaims(snapshot, round, clock)) == 0 {
			s.log.Info("supervise: every worker of this update round had answered in the sweep's snapshot, and the fresh read finds one that has not answered or whose machine was deciding something; the replacement waits for the next sweep or for the round's bound",
				"issue", issue, "round", round, "waiting", namesOf(reading.unanswered))
		}
		return nil, false
	case waitsForProcessInItsPod:
		return s.roundWithNoProcessInItsPod(ctx, issue, snapshot, live, round, pod, reasons, reading.held, clock)
	case waitsForTurn:
		s.log.Info("supervise: every worker of this update round has answered; the replacement waits for the turns still running, or for the round's bound",
			"issue", issue, "round", round, "working", reading.working)
		return nil, true
	case waitsForBackground:
		s.log.Info("supervise: every worker of this update round has answered and no turn runs; the replacement waits for the background work its roles report, or for the round's bound",
			append([]any{"issue", issue, "round", round}, reading.background.attributes()...)...)
		return nil, true
	case waitsForPodInFlight:
		s.log.Info("supervise: the claims of this issue run in two pods now; this round's replacement waits for the one in flight",
			"issue", issue, "round", round, "pod", pod)
		s.tellLateRound(ctx, issue, live, round, pod, reasons, twoPodsReason, clock)
		return nil, true
	case replacementReady:
		return &podReplacement{issue: issue, round: round, pod: pod, reasons: reasons}, true
	default:
		s.log.Error("supervise: this update round's replacement was held back by a reading this sweep cannot name; nothing is replaced and the round stays open for the next sweep",
			"issue", issue, "round", round, "pod", pod, "reading", int(reading.wait))
		return nil, true
	}
}

// replacementWait is the one reading that holds a round's pod replacement back, and
// replacementReady where none of the seven does. The zero value is a wait rather than the
// go-ahead, because what these readings decide is the deletion of a pod's disk: a reading nobody
// took may hold a replacement for a sweep, and may not make one.
//
// The same rule is what both switches over it are written to (completePodUpdate,
// replacePodForRound): replacementReady is the one case that reaches the replacement, and every
// other value waits, the ones below named each with the line its caller logs and whatever else
// it decides, and anything else in a default that logs and replaces nothing. An eighth reading
// added here and missed at one of the two sites would otherwise delete a disk there, and in
// replacePodForRound call ReplacePod with the empty process of a reading that set none.
type replacementWait int

const (
	// waitsForAnswer is a claim that has not answered the round (unansweredClaims), read only
	// before the round's bound.
	waitsForAnswer replacementWait = iota
	// waitsForResume is a claim the round asks that a hold is over (heldClaims), with a live
	// claim recording a process in the round's own pod, or one whose launch waits on it
	// (podProcess), read whatever the clock says.
	waitsForResume
	// waitsForProcessInItsPod is no live claim recording a process in the round's own pod, nor
	// one whose launch waits on it (podProcess), read whatever the clock says. It carries the
	// agents a hold is over, if any, and whether a project's pause holds the pod: either hold is
	// read only once the pod is known to be there (roundWithNoProcessInItsPod). With no process
	// to replace the pod through, the walk replaces it by issue where nothing holds it
	// (roundPodEnds), and the replacement through a process waits (replacePodForRound).
	waitsForProcessInItsPod
	// waitsForTurn is a worker of the issue running a turn (workingClaims), read only before the
	// round's bound.
	waitsForTurn
	// waitsForBackground is a claim with a process in the round's own pod whose activity report
	// names background work that runs, or that has sent no report since its last turn started
	// (backgroundClaims, dispatch://INFRA-4203 R1), read only before the round's bound. It is read
	// once no turn runs, so it is what holds a round whose roles have all answered and whose turns
	// have all ended while a subagent or a background job of a role may still run in the pod.
	waitsForBackground
	// waitsForPodInFlight is the claims recording two pods (groupPod), which is a replacement
	// already in flight, read whatever the clock says.
	waitsForPodInFlight
	// waitsForPause is a project's pause holding the round's pod (roundClock.held), with a live
	// claim recording a process in the round's own pod, read whatever the clock says. It is the
	// twin of a suspension that holds (waitsForResume):
	// the pause kept the pod for its stopped roles, and its resume and a role's ready end the hold.
	waitsForPause
	// replacementReady is every reading passed: the round's pod may be replaced, through the
	// process the reading carries.
	replacementReady
)

// replacementReading is what the seven readings answered over one live group: the claim the
// round's pod is replaced through (podProcess), or the first reading that holds the replacement
// back with what its caller has to name of it — the claims that have not answered (unanswered,
// read by unansweredClaims), the agents a hold is over (for waitsForResume, and for
// waitsForProcessInItsPod where a hold was read), the roles whose turns run, or the roles whose
// reports hold the round (backgroundHold). Nothing but the fields the wait names is set, and
// through is set for replacementReady alone.
type replacementReading struct {
	wait       replacementWait
	through    supervise.Claim
	unanswered []supervise.Claim
	held       []supervise.Claim
	working    []string
	background backgroundHold
}

// roundEnd is what a round's end reads of its claims: whether the round's bound has come, the
// claims the round asks that answered it (answeredClaims), the claims that hold the replacement
// for an answer (unanswered, unansweredClaims), the roles whose turns run, and the roles whose
// activity reports hold the round (backgroundClaims). It is what the line of a replacement the
// bound made names (replacePodForRound). lineWritten is whether that line is written already: the
// walk ends a round whose pod a launch replaced with the launch's reading at each sweep until the
// store finishes the replacement's record (endRoundALaunchReplaced), and only the first end writes
// the line (the Legion reviewer's item 1 on #5285 at 69e00593).
type roundEnd struct {
	past        bool
	answered    []supervise.Claim
	unanswered  []supervise.Claim
	working     []string
	background  backgroundHold
	lineWritten bool
}

// holding is what holds the round's pod replacement at this reading of the round's end: before
// the round's bound, the claims that have not answered it (unansweredClaims, which names a claim
// that a project's pause still keeps whether or not it has a session), the roles whose turns run,
// and the claims with a process in the round's pod whose report names background work that runs
// or that have sent no report since their last turn started; past the bound nothing. It is the one
// statement of that rule: dispatch://INFRA-2981 R2, as dispatch://INFRA-4203 R1 and
// dispatch://INFRA-4109 R8 change it. The walk's reading (readReplacement) and the last word under
// the pod's launch turn (replacementDue) read it here. The line of a replacement the bound made
// (bounded) reads the same three fields, unanswered, working and background, past the bound.
func (e roundEnd) holding() (unanswered []supervise.Claim, working []string, background backgroundHold) {
	if e.past {
		return nil, nil, backgroundHold{}
	}
	return e.unanswered, e.working, e.background
}

// bounded is whether the bound is what let the replacement through: the bound has come, and the
// same reading taken before the bound would have held the replacement (holding) for an answer
// not given, a turn that runs, or a report of background work or the lack of one.
func (e roundEnd) bounded() bool {
	return e.past && (len(e.unanswered) > 0 || len(e.working) > 0 || e.background.holds())
}

// readRoundEnd is the round's end as group reads at the clock's now, under the round's bound
// (roundClock.pastBound), with the claims that answered and the claims that hold the replacement
// for an answer read at the same clock (answeredClaims, unansweredClaims). Each of its sets is
// read whatever the clock says: holding drops them past the bound, and the line of a replacement
// the bound made names what each of them still held then.
func readRoundEnd(group []supervise.Claim, round string, clock roundClock) roundEnd {
	return roundEnd{
		past:       clock.pastBound(group, round),
		answered:   answeredClaims(group, round, clock),
		unanswered: unansweredClaims(group, round, clock),
		working:    workingClaims(group),
		background: backgroundClaims(group, round),
	}
}

// roundClock is what one issue's update round is read against at one moment: the moment itself
// (now), the project's pod_update_grace_minutes (grace), what a project's pause did to the issue's
// pod (holds, podHolds), what the stops of the project's pauses that stopped a role of the issue
// say of its pods (stops, pods.PauseStopPods), and the first claim of the issue whose machine was
// in a decision at the reading of the supervised machines that the same read of the holds made
// before the store's (deciding, decidingClaim). It answers the four questions the round's flow
// asks of a pause: whether a hold stands on the pod (held), when a round ends (roundBound,
// pastBound), whether the round passes over a claim the pause stopped (passesOver), and whether
// the read before a replacement of the pod must read every head of its disk (needsAllHeads). A
// replacement reads from deciding whether a claim's machine is in a decision. Each step of the
// flow takes this one value, never the moment, the holds, the stops and the deciding claim apart.
//
// Each reading of the claims builds its own (roundClockAt), and a step that may delete the pod's
// disk builds it over the machines, the holds and the stops it reads after its own read of the
// claims (clockWithHoldsNow says why). It holds no bound of its own: roundBound reads the round's
// opening from the group it is given, so each round it is asked of, one the sweep has just opened
// included (openPodUpdate, askRound), is bounded by that round's own opening.
type roundClock struct {
	now      time.Time
	grace    time.Duration
	holds    podHolds
	stops    pods.PauseStopPods
	deciding decidingClaim
}

// roundClockAt is the round clock of an issue at now, over what a project's pause did to the
// issue's pod as one read of the pause's holds took it, with that read's reading of the issue's
// machines (podPause, podPauseHolds), and this project's grace.
func (s *supervision) roundClockAt(now time.Time, pause podPause) roundClock {
	return roundClock{now: now, grace: s.cfg.PodUpdateGrace, holds: pause.holds, stops: pause.stops, deciding: pause.deciding}
}

// held is whether a hold of a project's pause keeps the pod at this reading (podHolds.held, which a
// hold over an unused pod does not): a round over the pod waits, and no round opens over it.
func (c roundClock) held() bool {
	return c.holds.held()
}

// stopCovers is whether a stop of a project's pause that stopped a role of the issue covers pod
// (pods.PauseStopPods.Covers): the stop names pod, or names no pod yet. Such a stop covers its pod
// until the pod goes, however many roles of it have run since: a role that ran need not have
// pushed what it held when the pause stopped it.
func (c roundClock) stopCovers(pod string) bool {
	return c.stops.Covers(pod)
}

// needsAllHeads is whether the read of pod's workspace before a replacement of it must be the
// launcher's read of every head of its disk (readPodWorkspace's allHeads), and the replacement may
// go on only over that read's clean answer (roundKeeps, allHeadsRefusal): a hold of a project's
// pause stands over the pod while it is unused (podHolds.unused), or a stop of a project's pause
// covers the pod (stopCovers). The ordinary read counts only the work
// a working copy or a bookmark reaches, and a stopped role's work may be on a head neither reaches.
func (c roundClock) needsAllHeads(pod string) bool {
	return c.holds.unused() || c.stopCovers(pod)
}

// roundBound is the moment the round ends whatever its roles say: its opening, the earliest its
// claims record (roundOpenedAt), plus pod_update_grace_minutes, plus the time a project's pause
// held the pod since the opening (podHolds.since, at the clock's now): the time so far of a hold
// that stands, and the span of each hold that ended, which for a hold that ended at the resume or
// at a role's ready runs on to the latest let-out of a launch its pause held for a role of the pod
// (heldUntil; decision 12 of dispatch://INFRA-3759). A hold that stands therefore moves the bound
// on as long as it stands, and the roles get their whole grace once it has ended and the wake
// pacing has let out every launch its pause held for them. It is nil where no claim of group
// records the opening, which no round's end is read past.
func (c roundClock) roundBound(group []supervise.Claim, round string) *time.Time {
	opened := roundOpenedAt(group, round)
	if opened == nil {
		return nil
	}
	bound := opened.Add(c.grace + c.holds.since(*opened, c.now))
	return &bound
}

// pastBound is whether the clock's now is at or past the round's bound (roundBound). No bound —
// no claim of group records when the round opened — is a bound that has not come.
func (c roundClock) pastBound(group []supervise.Claim, round string) bool {
	return c.pastBoundBy(group, round, 0)
}

// pastBoundBy is whether the clock's now is d or more past the round's bound (pastBound).
func (c roundClock) pastBoundBy(group []supervise.Claim, round string, d time.Duration) bool {
	bound := c.roundBound(group, round)
	return bound != nil && !c.now.Before(bound.Add(d))
}

// passesOver is whether round passes over a claim, read over the clock's holds
// (dispatch://INFRA-4109 R1). It is the one statement of that rule: roundAsks leaves such a claim
// out of both of the round's sets, and notWaitedFor names it. It is every
// claim supervise's Claim.PassedOverByRound names, a suspension by the daemon's own rule, by a
// root's exit, by an idle release, by the project release or by an unknown source, but the one
// exception: a claim that a project's pause still keeps (podHolds.owes, which reads the round for
// the claim's answer). A claim the project release stopped is never that exception: it is not
// released, and the release takes over the suspension of a claim the pause stopped
// (supervise's suspensionRank).
//
// A pause's stop suspends each role it stops as released (supervise.SuspendedByReleased) and
// keeps the pod for the work on its disk (decision 12 of dispatch://INFRA-3759). So such a claim
// is the pause's, not R1's, as the architect of dispatch://INFRA-4109 decided on 2026-11-19. The
// round asks it once its agent is ready, as it asks any claim that is not ready yet, and waits for
// its answer before the bound. The hold has already moved that bound (roundBound). A hold that
// stands holds the replacement whatever the answers (readReplacement's waitsForPause). How long
// the pause keeps the claim is the one exception's to say (podHolds.owes). A claim that the pause
// no longer keeps is R1's when the daemon suspends it, whatever another role of the pod still
// waits for. So is a claim the pause stopped that answered the round. It is in no wait of the round
// either way, because it answered (waitingClaims, unaskedClaims, notWaitedFor).
//
// The claim's machine still refuses an ask of a released claim (supervise's
// Machine.PublishUpdateAsk, UpdateAskSuspended), so nothing is published to a claim the pause
// keeps: a publish to a role with no holder raises a role wake, and the pause's resume, not the
// round, brings a stopped role back. The sweep asks such a claim only once its agent is ready
// anyway (askRound reads supervise.SaidReady), and a ready claim is no longer suspended.
func (c roundClock) passesOver(of supervise.Claim, round string) bool {
	return of.PassedOverByRound() && !c.holds.owes(of, round)
}

// readReplacement takes the seven readings that hold a round's pod replacement back over one live
// group, at the clock's now and under the round's bound (clock), and answers either the claim the
// round's pod is replaced through or the first reading that holds it. Both the walk that
// finds a round complete (completePodUpdate) and the replacement that walk leaves for afterwards
// (replacePodForRound) read it over claims each of them read live, so when a replacement waits is
// decided in one place; what either of them does with a wait — the line it logs, the notice it
// writes, whether it reports the round decided — is its own. It reads the claims and the clock —
// whether a project's pause holds the pod, from the holds the clock was built over
// (roundClock.held): the sweep's one read of them for the walk, and for the replacement the read
// it makes again after its read of the claims (podPauseHolds, clockWithHoldsNow), and the round's
// bound — and nothing else, so it makes no call to the runtime or the store of its own.
//
// The order the readings are taken in is the rule. A hold comes first, because it is the one
// wait the bound never steps over: the long-turn pod-update spec's rule R5 holds the pod for a
// person's hold, which does not yield to a clock, and the controller's hold as the operator's
// does (heldClaims). It holds a pod that is there, and only that: a hold over a round with no
// live claim that records a process in its pod, nor one whose launch waits on that pod
// (podProcess), is read as no process in the round's pod, carrying the agents the hold is over,
// so that its caller asks first whether the pod is there at all. A claim whose launch waits on
// the pod is a way to that pod as a process is, so a hold over a round that has one is the wait
// for a resume (waitsForResume). A round whose pod is gone ends whatever the hold says
// (endRoundOverAGonePod): there is no pod left to replace, and a wait for the resume of an agent
// on a pod that no longer exists is a wait for nothing. A claim that has not answered
// (unansweredClaims, which names a claim that a project's pause still keeps whether or not it has
// a session), a turn that runs, and a claim whose report names background work that runs or that
// has no report since its last turn hold the replacement only before the bound
// (roundEnd.holding), which is what makes the bound the end of every round nobody answers (R2)
// and of every round whose background work outlives it (dispatch://INFRA-4203 R1). No process in
// the round's pod and two pods at once are facts about the pod, not about any answer, so they
// hold this replacement whatever the clock says: there is nothing in such a pod to replace it
// through, or a replacement is already in flight. A pod with no process in it is replaced by
// issue instead where nothing holds it (roundWithNoProcessInItsPod, roundPodEnds).
//
// A project's pause's hold of the pod comes next, and is read the same way (decision 12 of
// dispatch://INFRA-3759): it holds a pod that is there whatever the clock says, and over a round
// no live claim records a process in the pod of it is read as no process in the round's pod, which
// its caller weighs with the hold (roundWithNoProcessInItsPod), so it asks first whether the pod
// is there at all.
//
// The reports come after the turn and before two pods at once. A turn that runs is named first,
// on the line of the turns, so the line of the reports is written only once no turn runs and
// names the background work alone.
//
// Gone comes before the turn: whether this round's pod is still there is asked before the round
// waits on a turn, on reported background work or on a replacement in flight, because each of
// those is a wait on that pod. The wait for an answer above it belongs to no pod: a round nobody
// has answered has lost nothing to tell anyone of, whether its pod is there or not. A round whose
// pod no live claim records has nothing in that pod to cut and nothing there to replace, so
// waiting for a turn — which by then is a turn in the pod that replaced this one — would hold
// every answered worker's next task, and the notice would name a pod that is gone. What is left
// to decide of such a round is read from the round's own record of its members
// (roundWithNoProcessInItsPod, lostClaims).
func readReplacement(live []supervise.Claim, round string, clock roundClock) replacementReading {
	through, reached := podProcess(live, round)
	if held := heldClaims(live, round, clock); len(held) > 0 {
		if !reached {
			return replacementReading{wait: waitsForProcessInItsPod, held: held}
		}
		return replacementReading{wait: waitsForResume, held: held}
	}
	if clock.held() {
		if !reached {
			return replacementReading{wait: waitsForProcessInItsPod}
		}
		return replacementReading{wait: waitsForPause}
	}
	unanswered, working, background := readRoundEnd(live, round, clock).holding()
	if len(unanswered) > 0 {
		return replacementReading{wait: waitsForAnswer, unanswered: unanswered}
	}
	if !reached {
		return replacementReading{wait: waitsForProcessInItsPod}
	}
	if len(working) > 0 {
		return replacementReading{wait: waitsForTurn, working: working}
	}
	if background.holds() {
		return replacementReading{wait: waitsForBackground, background: background}
	}
	if _, split := groupPod(live); split {
		return replacementReading{wait: waitsForPodInFlight}
	}
	return replacementReading{wait: replacementReady, through: through}
}

// roundReplacer is who makes a round's own replacement of its pod: the sweep through a process in
// the pod, or, where none runs there, through a claim whose launch waits on it (viaProcess,
// replacePodForRound, podProcess), the sweep by issue (viaIssue, replaceIssuePodForRound), or a
// launch into the pod (viaLaunch, endRoundALaunchReplaced). It is the one record of that fact. The
// sweep hands it from its walk to the step after it (podReplacement), and the read of the
// workspace carries it to the replacement's line and to the replacement's record (workspaceRead,
// roundReplaced, roundRecordOf). Who reads the workspace does not follow from it alone: the
// sweep's replacement through a claim whose launch waits on the pod has no role process to read
// through, so the pod's launcher reads, as for a replacement by issue (readPodWorkspace). The zero
// value is the replacement through a process.
type roundReplacer int

const (
	viaProcess roundReplacer = iota
	viaIssue
	viaLaunch
)

// String is the key that the replacement's line carries as true for a replacement by issue or at
// a launch (roundReplaced): "byIssue" or "atLaunch". It is "" for the sweep's replacement through
// a process or through a claim whose launch waits on the pod, whose line names no replacer.
func (r roundReplacer) String() string {
	switch r {
	case viaIssue:
		return "byIssue"
	case viaLaunch:
		return "atLaunch"
	}
	return ""
}

// podReplacement is the replacement the sweep's walk over the issues leaves for after the walk:
// the pod of a round that is over is to
// be replaced (completePodUpdate), or the pod of a round that
// has no role process in it and that nothing holds (viaIssue: podlessRound,
// roundWithNoProcessInItsPod). It carries what the step cannot read again — the issue, the round,
// the pod the round was opened over, the reasons the round records, and which kind of replacement
// it is — and nothing of the claims, the project pause's holds of the pod or the clock, which the
// step reads afresh at its own moments: the claims, then the holds after them (clockWithHoldsNow;
// replacePodForRound says why in that order), before the pod's launch turn, and all three again
// under that turn (replacementDue, issueReplacementDue). It makes the read of the workspace before
// the replacement afresh too (readPodWorkspace): carried from the walk, any of them would be a
// second and older reading of what the step has just read again. Holds carried from the walk could
// miss the hold of a pause's stop whose stopped claim the step reads, since the walk read the
// holds before it read the claims.
type podReplacement struct {
	issue   string
	round   string
	pod     string
	reasons string
	// by is who makes the replacement. viaIssue is a replacement of a pod no claim records a
	// process in: the runtime is asked by the issue (replaceIssuePodForRound). viaProcess, the zero
	// value, asks it through a process (replacePodForRound). A launch makes its own replacement
	// (viaLaunch, endRoundALaunchReplaced), and the sweep hands none on.
	by roundReplacer
}

// replacePodForRound makes one replacement the sweep's walk over the issues decided on, after
// that walk. Production runs it on an independent supervised goroutine, not on the scheduling
// path. Its active registration spans the fresh reads, workspace read, runtime call, record
// finish and all round-end posts, so recovery cannot forget an operation before its call takes
// the pod's launch turn.
//
// The claims are read again here, immediately before the call: the walk's read can be older
// than a registration, answer, turn or suspension that happened after it.
// The project's pause holds are read again after them (clockWithHoldsNow), for that reason and for
// one of their own: the sweep read the holds before its walk read the claims, so the walk can read
// a claim that a pause's stop has stopped and miss the hold that stop wrote with it. The holds are
// read after the claims, and that order is the rule (the read says why). A read of the holds that
// fails gives this replacement up and is logged, and nothing ends. The seven readings that hold a
// replacement back are taken again over those reads and at the clock as it stands now, through a
// roundClock of its own, by the one predicate the walk itself asked (readReplacement), and each of
// them gives this replacement up: a suspension that holds, a project's pause's hold of the pod (as
// this step read it, podPauseHolds), a claim that has not answered before the bound
// (unansweredClaims), no live claim
// recording a process in the round's own pod nor one whose launch waits on it (podProcess), a turn
// running in the issue before the bound, a claim with a process in the round's pod whose report
// names background work that runs or that has no report since its last turn before the bound, and
// claims recording two pods. This read takes each report from the store as it stands now, so a
// report that came after the walk's snapshot is weighed here (roundGroup). None of them ends
// anything: the round stays open, and the next sweep decides it afresh from claims it reads then.
// A suspension that holds and two pods at once are not stepped over by the bound, so each is told
// once the bound has come (tellLateRound), as the walk tells them; a pause's hold is told to
// nobody. No process in the round's pod is decided by the walk alone, which asks the runtime
// first whether the pod is there at all (roundWithNoProcessInItsPod) and then replaces it by
// issue or tells of it. That includes a round with no live process in its pod whose agent a
// holding suspension holds, or whose pod a pause holds: the hold is weighed only once that read
// finds the pod there, and a pod it finds gone ends the round whatever the hold.
//
// That read is no replacement for the daemon's last word inside the runtime (replacementDue),
// which it stands in front of rather than in place of: ReplacePod takes the pod's launch turn
// and waits it out, so a round complete at this read is still a round a worker can start a turn
// in, or the operator or the controller can suspend an agent of, while the call waits. The
// runtime asks that last word one statement before the write that ends every process
// in the pod, and a replacement no longer due is refused there, ends nothing and leaves the round
// open for the next sweep.
//
// The last word is asked only of a pod that is there. The Sandbox runtime asks it after it has
// found the pod the locator records still the Sandbox's own, and answers a pod that is gone by
// replacing nothing and returning nil: no hold is read over a pod that is not there.
// Such a call took nothing, so the round ends as the act that took the pod (replaceForRound): as a
// launch's replacement of the pod as the round's own, whose record the walk finishes
// (overtakenByLaunch); as a launch's delete of the issue's Sandbox over the pod, whose record
// tells the architect (roundReplaced's yield); and, where no record of such an act stands, as a
// replacement made, from this call's record.
//
// Before that call, and outside the pod's launch turn that ReplacePod takes, the replacement reads
// the issue's workspace (readPodWorkspace, R7 of #5285) through the role of the
// process the pod is replaced through, since only a process in the pod can read the disk that the
// replacement takes from the pod. A pod replaced through a claim whose launch waits on it
// (podProcess) has no role process to read through, so the pod's launcher reads it, as for a
// replacement by issue. Every replacement reads afresh: a turn after a read voids it, so
// no read is kept for a later sweep. Before the round's bound the read is made only once every
// claim the round asks has answered and no turn runs (readReplacement); past the bound it is made
// while a turn may run, since a turn's change in the working copy is work. The read decides the
// replacement (roundKeeps): a read that finds nothing lets it go on, and a read that finds work
// that no branch or tag on origin holds, or that cannot be made, keeps the pod over a drift its
// roles can keep working under, and the round ends with no replacement (keepPodForRound), whatever
// the disk: a kept volume that the issue's next pod mounts is no exception. A round over a drift
// that breaks the pod (runtime.Breaks) is replaced whatever the read found, but for a pod whose
// read must be the launcher's read of every head of its disk (roundClock.needsAllHeads: a pause's
// hold stands over it unused, or a project's pause stopped a role in it): that read, whatever the
// process, and anything but its clean answer keeps the pod, whatever the drift. readPodWorkspace
// states the read's bound, and a read its bound ends is a read that failed. The last word
// under the pod's launch turn refuses the replacement where a claim of the issue started a turn
// after the read began, or where the holds and the stops it reads again need the read of every
// head and the read was not that read's clean answer (replacementDue). What each replacement reads
// and names of a claim whose launch waits on the pod is written once, in the doc of
// lostWaitingClaims.
//
// ReplacePod is called once, with the process of a claim that records this round's own pod or,
// where none does, the locator of a claim whose launch waits on that pod (podProcess). A
// failed ReplacePod is logged and its record left for the next sweep, which finishes the
// replacement where the runtime shows the suspension landed, and forgets the record and decides
// the round afresh where it did not (finishStanding): until then nothing is ended, so the round
// still holds every answered worker's next task. Where the project release holds the pod
// (runtime.ErrProjectReleased), the runtime refuses before any suspension, so the record is
// forgotten, no late round is told, and the round stays open. A ReplacePod that keeps failing holds
// the round past its bound, which only a person can end, so it is told to the controller once the
// bound has come (tellLateRound, failedReplacementReason) and names what holds the round. One
// round is told once.
//
// A replacement made is logged on one line that holds for a round that ended either way, by its
// answers or by its bound. It names each claim with a session that the round did not wait for,
// that had not answered and whose work may be on the pod's disk (notWaitedFor): a failed claim,
// and a claim the round passed over. Beside them, under waitingOnThePodNotWaitedFor, it names each
// claim whose launch waits on the round's own pod, that had not answered and whose work may be on
// the pod's disk (unwaitedOnThePod): the round waits on no answer of such a claim either
// (waitingClaims). Whether a claim's work may be on the pod's disk is workOnRoundPod's one
// statement. The line names too what the read of the workspace found
// (workspaceRead.attrs). One that the bound made — a claim had not answered, a turn ran, or a
// claim's report named background work or was missing, when the last word let it through — is
// logged on a second line of its own, `supervise pod update replaced at the bound`, naming the
// claims that answered and those that did not, the turns that ran, and apart from them the roles
// whose reports held the round (dispatch://INFRA-2981 R8, whose production check reads those
// words; dispatch://INFRA-4203 R4). That line is written only where the last word ran and let the
// replacement through. A runtime that found no pod to replace and returned nil without asking the
// last word replaced nothing, so the bound replaced nothing either, and such an end writes the
// first line only where it ends the round as a replacement made (above). What either line names a
// claim as having said is read from the claims as they hold it (told, and in the last word's
// ended), never masked: the mask holds a replacement back for a sweep, and is no answer a claim
// withdrew (noticeGroup). Before the round's bound, a claim the line or the notice would name as
// one that had not answered, and whose machine was deciding something at that read, holds the
// replacement back for a sweep too, since that decision may be its answer (replaceForRound).
// While the project is paused, a supervised machine of the issue, a retired claim's included, that
// was in a decision at the reading of the machines the read of the holds makes first
// (podPauseHolds, roundClock.deciding, decidingWhilePaused) holds the replacement back for a sweep
// whatever the bound, since that decision can be the pause's stop of the claim, whose hold of the
// pod is not written yet.
//
// Where the read found work that no branch or tag on origin holds, or failed, and the replacement
// is made all the same, the issue's architect is told what it took (roundReplaced,
// finishReplacement), and the round ends only once that notice is queued. The notice names the
// claims notAskedToPush gives, or, where the pod was replaced through a claim whose launch waits on
// it and no role process ran in the pod, the members lostClaims gives. How the decision, the read,
// the line and the notice each read the claims is written once, in masked. A replacement the last
// word refused tells nobody, and its record goes. The read, the keep, the record, the call and
// the end after it are the replacement by issue's too, in one function (replaceForRound).
//
// The call is bounded to one sweep interval. The suspension that displaces the pod may have landed
// when the bound hits, or when the call fails otherwise. The record written before the call stands,
// and the next sweep has the runtime read the act under the pod's launch turn before it decides the
// issue (finishStanding): a suspension that landed ends the round as this replacement, from the
// read made before it, and the pod is read no more and never kept.
func (s *supervision) replacePodForRound(ctx context.Context, replace podReplacement) {
	issue, round, pod, reasons := replace.issue, replace.round, replace.pod, replace.reasons
	// The read's moment is taken before the claims are read, so a turn that starts after the read
	// of the claims is a turn after the read too (the Legion reviewer's point 1).
	at := s.plan.clock.Now()
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read this issue's claims again before its update round's replacement; nothing was replaced and the round stays open",
				"issue", issue, "round", round, "pod", pod, "error", err)
		}
		return
	}
	told, live, deciding := s.liveGroupDeciding(claimsOf(claims, issue))
	// The holds are read after the claims, in the order clockWithHoldsNow gives and for its reason.
	// The machine of a claim a pause stops is deciding until the stop's write has answered, so the
	// hold of a stop this read finds answered is committed, unless that write failed and is owed:
	// the stopped claim is published all the same, and no hold of it stands in the store until a
	// later decision of the machine repairs the write, so the holds read here count the stop the
	// machine owes as a hold of the pod while a pause of the project is in force (podPauseHolds,
	// owedStopHolds). The one reading of the machines that read makes before the store's, which the
	// clock carries (roundClock.deciding), also finds a decision in flight, including one on a
	// retired claim, whose stop may not be owed or recorded yet.
	clock, err := s.clockWithHoldsNow(ctx, issue, live)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the pods a project's pause holds again before this issue's update round's replacement; nothing was replaced and the round stays open",
				"issue", issue, "round", round, "pod", pod, "error", err)
		}
		return
	}
	reading := readReplacement(live, round, clock)
	switch reading.wait {
	case waitsForResume:
		s.log.Info("supervise: a suspension that only a resume lifts holds this update round now the sweep has reached its replacement; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod, "held", holdNames(reading.held))
		s.tellLateRound(ctx, issue, live, round, pod, reasons, reasonOver(reading.held, holdReason), clock)
		return
	case waitsForPause:
		s.log.Info("supervise: a project's pause holds this update round's pod now the sweep has reached its replacement; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod)
		return
	case waitsForAnswer:
		s.log.Info("supervise: a worker of this update round has not answered, or its machine was deciding something, now the sweep has reached its replacement, and the round's bound has not come; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod, "waiting", namesOf(reading.unanswered))
		return
	case waitsForProcessInItsPod:
		s.log.Info("supervise: no claim of this issue records a process in this update round's pod now the sweep has reached its replacement; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod, "held", holdNames(reading.held))
		// The walk asks the runtime whether this pod is there before it tells anyone of it or
		// weighs a hold, and the next sweep's walk decides this round
		// (roundWithNoProcessInItsPod).
		return
	case waitsForTurn:
		s.log.Info("supervise: a turn of this issue runs now the sweep has reached this update round's replacement, and the round's bound has not come; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod, "working", reading.working)
		return
	case waitsForBackground:
		s.log.Info("supervise: a role of this issue reports background work now the sweep has reached this update round's replacement, and the round's bound has not come; nothing was replaced and the round stays open",
			append([]any{"issue", issue, "round", round, "pod", pod}, reading.background.attributes()...)...)
		return
	case waitsForPodInFlight:
		s.log.Info("supervise: the claims of this issue run in two pods now the sweep has reached this update round's replacement; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod)
		s.tellLateRound(ctx, issue, live, round, pod, reasons, twoPodsReason, clock)
		return
	case replacementReady:
		// The replacement below is this one reading's; every other one has returned by here.
	default:
		s.log.Error("supervise: this update round's replacement was held back by a reading this sweep cannot name; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod, "reading", int(reading.wait))
		return
	}
	// The round's deciding slice serves its ordinary answer mask and its notice's names. The
	// pause's protection instead reads every supervised machine of the issue, including retired
	// claims, in the reading the clock carries, made before the holds. A decision seen there may
	// be a stop whose write has not answered; one that already ended is covered by the owed stops
	// or the store's holds read afterwards. The round's bound steps over neither while a pause of
	// the project is in force.
	if s.decidingWhilePaused(clock.deciding) {
		s.log.Info("supervise: a claim of this issue was in a decision of its machine while the project is paused, which can be the pause's stop with the pod's hold not written yet, now the sweep has reached this update round's replacement; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod, "deciding", []string{roundClaimName(clock.deciding.role, clock.deciding.token)})
		return
	}
	// The decision (readReplacement, replacementDue) reads the claims masked (live), because what
	// it lets through deletes the pod's disk (masked). The keep (keepPodForRound), the line (named,
	// roundReplaced) and the notice (lost) read them as the claims hold their answers (told): the
	// read stops nothing in the pod, and the line and the notice report what each claim answered.
	// A pod replaced through a claim whose launch waits on it has no role process to read the
	// workspace through, so the pod's launcher reads it (readPodWorkspace), and the notice names
	// the members lostClaims names, as the notice of a replacement by issue does
	// (lostWaitingClaims).
	earlierWork := s.roundPodHoldsEarlierWork(ctx, issue, round)
	process, lost := podKnown(reading.through), notAskedToPush(told, round, clock, earlierWork)
	if awaitsRoundPod(reading.through, round) {
		process, lost = runtime.Known{}, lostClaims(told, round, earlierWork)
	}
	s.replaceForRound(ctx, replace, at, told, live, deciding, clock, roundCall{
		process:     process,
		name:        "replacement through a process",
		notDue:      "supervise: this update round's replacement was no longer due when its pod's launch turn came; nothing was replaced and the round stays open",
		failed:      "supervise: replace the pod of a finished update round; retrying at the next sweep, which finishes the replacement from its record where its suspension landed",
		due:         s.replacementDue,
		named:       notWaitedFor(told, round, clock, earlierWork),
		lost:        lost,
		earlierWork: earlierWork,
		call: func(ctx context.Context, due func(context.Context) error) error {
			return s.runtime.ReplacePod(ctx, podKnown(reading.through), due)
		},
	})
}

// roundCall is what one of a round's two calls of the runtime differs by, as its caller builds it
// (replaceForRound; the Legion reviewer's fix 3 on #5285 at 4b123279): through a process
// (replacePodForRound), and by issue (replaceIssuePodForRound).
type roundCall struct {
	// process reads the issue's workspace: the process of a claim that records the round's own pod,
	// or the zero runtime.Known, for the pod's launcher, by issue or through a claim whose launch
	// waits on the pod (readPodWorkspace).
	process runtime.Known
	// name is the call's name on the line that says a launch overtook it, notDue the line of a last
	// word that refused, and failed the line of a call that failed otherwise.
	name, notDue, failed string
	// due is the last word the runtime asks under the pod's launch turn (replacementDue,
	// issueReplacementDue), built over the round, the read of the workspace made before the call
	// (workspaceRead: the moment it began, whether it read every head of the disk, and what it
	// found) and the end it reads.
	due func(issue, round string, read workspaceRead, ended *roundEnd) func(context.Context) error
	// named is the claims the round's lines name: the claims the round did not wait for
	// (notWaitedFor), or the members that had not answered it (lostClaims). lost is the claims the
	// architect's notice names: the claims no role was asked to push for (notAskedToPush), or the
	// members lostClaims names. earlierWork is roundPodHoldsEarlierWork's answer, which both were
	// read over and the line reads again (unwaitedOnThePod).
	named, lost []supervise.Claim
	earlierWork bool
	// call is the runtime's call (ReplacePod, or runtime.IssuePodReplacer's ReplaceIssuePod), with
	// the last word it asks.
	call func(ctx context.Context, due func(context.Context) error) error
}

// replaceForRound is the one tail of a round's two calls of the runtime, once the call has read the
// issue's claims again and found its replacement due (the Legion reviewer's item 3 on #5285 at
// 69e00593): through a process (replacePodForRound), and by issue (replaceIssuePodForRound). What
// the two differ by is one value its caller builds (roundCall): who reads the workspace, which last
// word the runtime asks under the pod's launch turn, which claims the round's lines and notice name,
// what the call's lines say, and the runtime's call it makes (the Legion reviewer's fix 3 on #5285
// at 4b123279). replace.by, who makes the replacement (roundReplacer), is carried on the read to
// the replacement's line and notice (workspaceRead). at is the moment the read began, taken before
// the claims were read again; told and live are those claims, unmasked and masked, and deciding
// the claims of told whose machine was deciding something at that read (liveGroupDeciding); and
// clock is the moment they were read at.
//
// Before the round's bound, a claim the line or the notice would name as one that had not
// answered (rc.named, rc.lost) and whose machine was deciding something at the read holds the
// replacement back for this sweep (decidingNamed), before anything is read or written. A machine
// publishes a decision's claim only once that decision's write has answered (supervise's
// publishAnswered), so the view of such a claim does not show an answer the decision is writing,
// and the claim would be named as one that had not answered although it did. The cost is one sweep,
// as the mask's is (masked): the next sweep reads the claim as that decision left it. Past the
// bound nothing holds the replacement for an answer (roundEnd.holding), and such a claim is named
// as its view holds it, which errs towards naming a role that may have lost work rather than hiding
// a loss (workOnRoundPod).
//
// The read decides the replacement (roundKeeps): a read that keeps the pod ends the round with no
// replacement (keepPodForRound). The read is the launcher's read of every head of the pod's disk
// where clock needs it (roundClock.needsAllHeads), and only its clean answer lets the replacement
// go on, whatever drift opened the round. Otherwise the replacement's record is written before the
// call (recordRoundReplacement), so the last word is the last decision before the suspension, and a
// last word that refuses takes it away again (recordedDue), which also says whether the runtime
// asked the last word (asked). The call is bounded to one sweep interval. A last word that refuses
// is the daemon's own and is logged, and the round stays open. Where it refuses over a member's
// machine that is deciding (holdRoundMembers) a sweep interval or more past the bound, that machine
// holds the round, so it is told to the controller once (tellLateRound, busyMemberReason). The
// project release's refusal (runtime.ErrProjectReleased) comes before any suspension, so the call's
// record is forgotten, one line is logged, no late round is told, and the round stays open. A call
// that fails otherwise is logged and its record left for the next sweep (finishStanding), and
// past the bound it holds the round, so it is told to the controller once (tellLateRound,
// failedReplacementReason). While the project release holds the project no walk reads that record
// (walkPodUpdates), and the release settles it under the pod's launch turn before it deletes the
// pod (projectReleaser.settleReplacements).
//
// A call that answers nil made the replacement, or found the round's pod already taken and asked
// no last word. Such a call took nothing, and the round ends as the act that did take the pod: as
// a launch's replacement of the pod as the round's own, whose record the walk finishes, and this
// call's record goes (overtakenByLaunch); or as a launch's delete of the issue's Sandbox over the
// pod, whose record tells the architect, and the round's finish yields to it (roundReplaced). Where
// no record of such an act stands, a nil ends the round as the replacement made (roundReplaced).
func (s *supervision) replaceForRound(ctx context.Context, replace podReplacement, at time.Time, told, live, deciding []supervise.Claim, clock roundClock,
	rc roundCall) {
	issue, round, pod := replace.issue, replace.round, replace.pod
	if s.roundOver(issue, told, round) {
		return
	}
	if waiting := decidingNamed(deciding, rc.named, rc.lost); len(waiting) > 0 && !clock.pastBound(told, round) {
		s.log.Info("supervise: a claim this update round's replacement would name as not having answered was in a decision of its machine, which may be its answer, and the round's bound has not come; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod, "deciding", namesOf(waiting))
		return
	}
	started := time.Now().UTC()
	s.logPodReplacementDecision(ctx, replace, told, clock)
	operation, outcome, err := s.replaceRoundPod(ctx, replace, at, told, live, clock, rc)
	completed := time.Now().UTC()
	attrs := []any{"issue", issue, "round", round, "pod", pod, "operation", operation,
		"startedAt", started, "completedAt", completed, "seconds", completed.Sub(started).Seconds(), "outcome", outcome}
	if err != nil {
		attrs = append(attrs, "error", err)
	}
	s.log.Info("supervise: pod update replacement operation completed", attrs...)
}

// replaceRoundPod is replaceForRound's work after its decision: the read of the workspace, the
// record and the call. It answers the operation of the record it wrote ("" where it wrote none),
// how the operation ended, and the error it ended on: kept where the read kept the pod
// (keepPodForRound), unrecorded where the store refused the record or found a stop of a project's
// pause over the pod (recordRoundReplacement, runtime.ErrPauseStopCovers), released where the
// project release held the pod (runtime.ErrProjectReleased), refused where the last word refused
// or a launch's act overtook the call, error where the call or the finish of the record failed,
// and completed where the round ended as its replacement.
func (s *supervision) replaceRoundPod(ctx context.Context, replace podReplacement, at time.Time, told, live []supervise.Claim, clock roundClock,
	rc roundCall) (operation, outcome string, err error) {
	issue, round, pod, reasons := replace.issue, replace.round, replace.pod, replace.reasons
	read := s.readPodWorkspace(ctx, issue, round, rc.process, replace.by, at, clock.needsAllHeads(pod))
	read.origin = roundRepository(told, round)
	// A person's confirmation can authorize a read that found no reader, but cannot replace the
	// clean read of every head that a pause stop requires.
	if roundKeeps(reasons, read) && (clock.stopCovers(pod) || !s.roundConfirmed(ctx, issue, pod, &read)) {
		s.keepPodForRound(ctx, issue, round, pod, reasons, read, told, clock.stopCovers(pod))
		return "", "kept", nil
	}
	// The replacement's record, written before the call, so the last word the runtime asks under
	// the pod's launch turn is the last decision before the suspension (recordRoundReplacement), and
	// finished with the architect's notice once the replacement is made (roundReplaced). A last word
	// that refuses takes it away again (recordedDue), and a failed call leaves it for the next sweep
	// to finish or forget (finishStanding). A record that reads a stop of a project's pause over
	// the pod, committed since the round's last reading of the stops, is not written, and nothing
	// is asked of the runtime (runtime.ErrPauseStopCovers).
	recorded, err := s.recordRoundReplacement(ctx, issue, round, pod, reasons, read)
	if err != nil {
		return "", "unrecorded", err
	}
	read.operation = recorded.Operation
	limited, done := context.WithTimeout(ctx, s.plan.orphanSweep)
	defer done()
	// ended is what the last word read of the round's end under the launch turn, which is the
	// read the replacement is made on. It stays the zero roundEnd, which no bound made, where the
	// runtime returns nil without asking the last word (asked false): the Sandbox runtime does that
	// for a Sandbox that is absent or suspended, or whose pod is no longer the one the call names,
	// and replaces nothing there.
	var (
		ended roundEnd
		asked bool
	)
	if err := rc.call(limited, s.recordedDue(recorded, &asked, rc.due(issue, round, read, &ended))); err != nil {
		if errors.Is(err, errReplacementNotDue) {
			s.log.Info(rc.notDue, "issue", issue, "round", round, "pod", pod, "reason", err)
			if errors.Is(err, supervise.ErrMachineBusy) && clock.pastBoundBy(live, round, s.plan.orphanSweep) {
				s.tellLateRound(ctx, issue, live, round, pod, reasons, busyMemberReason(err), clock)
			}
			return recorded.Operation, "refused", err
		}
		if errors.Is(err, runtime.ErrProjectReleased) {
			s.forgetReplacement(ctx, recorded)
			s.log.Info("supervise: the project release holds this update round's pod; the round's replacement took nothing and the round stays open",
				"issue", issue, "round", round, "pod", pod, "reason", err)
			return recorded.Operation, "released", err
		}
		if ctx.Err() == nil {
			// The suspension may have landed before the call failed: the record written before the
			// call stands, and the next sweep finishes the replacement from it where the runtime
			// shows the pod taken, or forgets it (finishStanding).
			s.log.Error(rc.failed, "issue", issue, "round", round, "pod", pod, "error", err)
			s.tellLateRound(ctx, issue, live, round, pod, reasons, failedReplacementReason(err), clock)
		}
		return recorded.Operation, "error", err
	}
	if s.overtakenByLaunch(ctx, recorded, round, asked, rc.name) {
		return recorded.Operation, "refused", nil
	}
	if _, err := s.roundReplaced(ctx, issue, round, pod, reasons, ended, rc.named, rc.lost, read, told, rc.earlierWork, recorded, !asked); err != nil {
		return recorded.Operation, "error", err
	}
	return recorded.Operation, "completed", nil
}

// decidingNamed is every claim of deciding that one of named names, by token, in deciding's order:
// the claims a round's replacement would name as not having answered whose machine was deciding
// something at the read they were named from (replaceForRound).
func decidingNamed(deciding []supervise.Claim, named ...[]supervise.Claim) []supervise.Claim {
	var of []supervise.Claim
	for _, c := range deciding {
		for _, set := range named {
			if slices.ContainsFunc(set, func(n supervise.Claim) bool { return n.Token == c.Token }) {
				of = append(of, c)
				break
			}
		}
	}
	return of
}

// overtakenByLaunch is whether a round's replacement whose call answered nil took nothing because
// a launch replaced the round's pod as the round's own replacement while the call waited for the
// pod's launch turn: the call asked no last word (asked false), since the Sandbox no longer ran
// the round's pod, and this daemon remembers that launch (launchReplaced). The act is then the
// launch's, under its own record, and the walk ends the round as that replacement
// (endRoundALaunchReplaced), told from the launcher's read at the launch. So the call's record,
// recorded, goes, and the architect is told of the one act once, from that read (the Legion
// reviewer's Important 1 on #5285 at 7da847c0, trace a, for a replacement by issue, and its
// Important 2 at acda4d1e, for a replacement through a process). which names the call on the line.
func (s *supervision) overtakenByLaunch(ctx context.Context, recorded store.PodReplacement, round string, asked bool, which string) bool {
	if _, launched := s.launchReplaced(recorded.Issue, round); asked || !launched {
		return false
	}
	s.forgetReplacement(ctx, recorded)
	s.log.Info("supervise: a launch replaced the pod of this update round as the round's own replacement while the round's call waited; the call took nothing, and the round ends as the launch's",
		"issue", recorded.Issue, "round", round, "pod", recorded.PodUID, "call", which)
	return true
}

// roundReplaced is what each of a round's own replacements owes once it is made: through a process
// (replacePodForRound), by issue (replaceIssuePodForRound), at a launch (endRoundALaunchReplaced),
// or one whose call failed or whose daemon stopped once its suspension landed (endRecordedRound).
// It logs the bound's own line where the bound let the replacement through (ended, what the last
// word or the launch read of the round's end under the pod's launch turn), since the replacement
// is made by then, finishes the replacement's record, recorded, telling the issue's architect what
// the replacement took where the read that tells most of the records the finish takes found work or
// failed (finishReplacement, tellingRecord), and only then logs the replacement's line and ends the
// round on the claims of members (endPodUpdates). A store that refuses the finish
// leaves the round open with its record (the Legion reviewer's point D on fa9deb04): the notice
// names what the round's claims record — the members that had not answered, and whether the kept
// volume was still the round's — and the end clears it, so a later sweep finishes the record from
// the round as it stands, and ends it then (finishStanding, or the walk's end of a round a
// launch replaced). It answers what the finish did, and the store's error where it refused the
// finish, which leaves the round open. A finish that found the record taken by the finish of
// another act on the pod refuses nothing: that finish ended the round as its act (endTakenRound).
//
// yield is a round's call that answered nil without asking its last word (asked false): it found
// the pod taken already, and took nothing. Where the record of a launch's delete of the issue's
// Sandbox and its kept volume over that pod stands (runtime.TakenPod.WithPod), that launch took
// the pod, so the finish yields to it (store.Store.FinishPodReplacement): the round queues no
// notice and ends, and in the finish's transaction the round's read moves onto the launch's record
// where it is the read that tells of the two, by the rule of every notice (movedRead,
// tellingRecord), and the round's record goes. The launch's record alone then stands for the one
// act: its finish tells the architect from the read that tells most of the records it takes once
// that act is confirmed (the Legion reviewer's Medium 1 on #5285 at 4b123279), and where the
// runtime shows the act not made, the record is forgotten and nothing is told of a call that took
// nothing (the Legion reviewer's Medium 1 on #5285 at 18d81dad). The end is the round's end all
// the same, so within one daemon run no later walk reads the round's pod as one that went without
// its round (the Legion reviewer's Important on #5285 at 69e00593, path a). The end is posted to the
// members' machines and kept in memory (endPodUpdates, keepEndedRound), and the yield deleted the
// round's record: a daemon that stops after the yield commits and before every member's machine has
// taken the end boots with the round restored from the claims and no record holding the issue, so
// its walk can end the round again as a pod that went, and the launch's later finish tells the
// architect as well. Every round's own finish has the same window (the Legion reviewer's finding on
// podupdate.go:1416 on #5285 at aae2c628).
//
// read is what the read of the workspace before the replacement found (workspaceRead), and read.by
// is who made the replacement (roundReplacer). The line of a replacement by issue or at a launch
// carries its replacer's key as true right after atTheBound, "byIssue" or "atLaunch"; the line of
// the replacement through a process, or through a claim whose launch waits on the pod, carries
// none. named is the claims the line names: under notWaitedFor where read.by is viaProcess, with
// the claims unwaitedOnThePod gives of members beside them under waitingOnThePodNotWaitedFor, and
// under unansweredMembers otherwise. lost is the claims the architect's notice names
// (workspaceTakenMessage). earlierWork is roundPodHoldsEarlierWork's answer, which
// unwaitedOnThePod reads. Where the pod's disk is a kept volume that is still there and that the
// issue's next launch keeps (roundKeptVolume, read once the replacement is made, which may have
// marked the volume for a reset), the line carries keptVolume and the notice says the work is on
// that volume.
func (s *supervision) roundReplaced(ctx context.Context, issue, round, pod, reasons string, ended roundEnd,
	named, lost []supervise.Claim, read workspaceRead, members []supervise.Claim, earlierWork bool, recorded store.PodReplacement,
	yield bool) (store.PodReplacementFinish, error) {
	bounded := ended.bounded()
	kept := s.roundKeptVolume(issue, members, round)
	line := []any{"issue", issue, "round", round, "pod", pod, "atTheBound", bounded}
	if read.by == viaProcess {
		// The round waited for no claim whose launch waits on its own pod either, since no
		// process of such a claim can answer (waitingClaims), and the line names the ones
		// unwaitedOnThePod gives.
		line = append(line, "notWaitedFor", namesOf(named),
			"waitingOnThePodNotWaitedFor", namesOf(unwaitedOnThePod(members, round, earlierWork)))
	} else {
		line = append(line, read.by.String(), true, "unansweredMembers", namesOf(named))
	}
	if kept {
		line = append(line, "keptVolume", true)
	}
	// The repository facts of the notice: the repository the round's pod was built from, as the
	// replacement's record holds it (workspaceRead.origin), and the repository the issue's record
	// holds now, read here rather than in the notice: the store builds the notice inside the
	// transaction that finishes the record (finishReplacement), which waits on no other read. A
	// retry of a refused finish, by a later sweep or after a restart, reads the record again.
	moved := s.roundMove(ctx, issue, read.origin)
	message := func(told recordedRead) string {
		return workspaceTakenMessage(issue, round, pod, reasons, lost, told, kept, moved)
	}
	// The bound's line comes before the finish: the replacement is made, and a retry of a refused
	// finish (finishStanding) carries no reading of the bound, so this is the line's one chance.
	// The walk's retry of a launch's replacement carries the launch's reading again, which says the
	// line is written (roundEnd.lineWritten, endRoundALaunchReplaced).
	if bounded && !ended.lineWritten {
		s.log.Info("supervise pod update replaced at the bound",
			append([]any{"issue", issue, "round", round, "pod", pod,
				"answered", namesOf(ended.answered), "unanswered", namesOf(ended.unanswered), "working", ended.working},
				ended.background.attributes()...)...)
	}
	// The round is over only once its replacement's record is finished, in the transaction that
	// queues the architect's notice: a store that refuses that notice leaves the round open, and
	// each later sweep tries again, so the line that says the round is over comes once, after the
	// finish commits. A record the finish of another act on the pod took is finished already, and
	// that finish ended the round as its act (endTakenRound), so it is ended no second time here,
	// and nor is a round that is over already (roundOver).
	finish, err := s.finishReplacement(ctx, recorded.Operation, issue, pod, yield, message, "round", round)
	switch {
	case err != nil:
		s.log.Info("supervise: the pod of this update round is replaced, and the round stays open: the store refused to finish the replacement's record and to queue the architect's workspace-taken notice with it; a later sweep finishes it",
			"issue", issue, "round", round, "pod", pod)
		return finish, err
	case !finish.Found:
		s.log.Info("supervise: the record of this update round's replacement was taken by the finish of another act on its pod, which ends the round as that act",
			"issue", issue, "round", round, "pod", pod)
		return finish, nil
	case finish.Yielded:
		s.log.Info("supervise: a launch's delete of the issue's Sandbox and its kept volume took the pod of this update round before the round's call; the call took nothing, and the round is over with no notice of its own, since the launch's finish tells the architect from the read of this record and its own",
			"issue", issue, "round", round, "pod", pod)
	case s.roundOver(issue, members, round):
		s.log.Info("supervise: the record of this update round's replacement is finished, and the round was over already", append(line, read.attrs()...)...)
		return finish, nil
	default:
		s.log.Info("supervise: the pod of this update round is replaced and the round is over", append(line, read.attrs()...)...)
	}
	s.endPodUpdates(issue, members, round)
	return finish, nil
}

// workspaceRead is what the read of an issue's workspace before one of a round's replacements
// answered (readPodWorkspace): the round it was made for, who makes the replacement (by,
// roundReplacer), the role whose process made it ("" for the pod's launcher), the pod it read
// (pod: the round's pod, or the pod the launcher's read named, runtime.WorkspaceWork.PodUID), the
// moment it began (at), which the last word weighs a later turn against (turnsSince, in
// replacementDue and issueReplacementDue), whether the pod's launcher read every head of the disk
// (allHeads, the read of a pod a pause's hold stands on while the pod is unused, or of a pod in
// which a project's pause stopped a role, roundClock.needsAllHeads), which the last word requires
// clean for such a pod (allHeadsRefusal), and what it found or the error it failed with. origin is
// the repository the round's pod was built from, as the round
// recorded it at its open (roundRepository; the zero Repository where the pod named none): origin
// in the pod the read ran in, whose branches and tags the read weighs the work against. The caller
// sets it before the replacement's record is written, which holds it (replacementRecord), so every
// finish of the replacement, after a restart too, names the work by that repository where the
// issue's record has left it (roundMove, workspaceTakenMessage). The record holds allHeads too
// (heldRead.AllHeads), so a finish after a restart names the read's scope, and its pod is the
// record's. confirmed is the person's confirmation of the pod that lets the replacement go on
// over a read that found no path of the pod that can read the workspace (roundConfirmed), nil
// where none does. The record holds it too (heldRead.Confirmed), and the architect's notice names it.
// operation is the identity of the replacement's record written over the read
// (recordRoundReplacement), which the last word's holds on the round's members name, so the read
// of that record's act can release them (holdRoundMembers, finishStanding).
type workspaceRead struct {
	round     string
	by        roundReplacer
	role      claim.Role
	pod       string
	at        time.Time
	work      runtime.WorkspaceWork
	err       error
	origin    ghrepo.Repository
	allHeads  bool
	confirmed *heldConfirmation
	operation string
}

// clean is whether the read was made and found nothing that origin does not hold: the one read a
// replacement goes on over where the round is over a drift the pod's roles can keep working under,
// or where a pause stop requires the read of every head (allHeadsRefusal). A confirmation is a
// separate authorization (authorized), never evidence that a read was clean.
func (r workspaceRead) clean() bool {
	return r.err == nil && !r.work.HoldsWork()
}

// authorized is whether the read lets a replacement go on where only a clean read would: it is
// clean, or it found no path of the pod that can read the workspace and a person confirmed that
// the workspace of that pod can go (confirmed, roundConfirmed). A confirmation never overrides a
// read that found work, nor an ordinary failed read, since roundConfirmed sets none on either.
func (r workspaceRead) authorized() bool {
	return r.clean() || (r.confirmed != nil && noReaderOf(r.err) != nil)
}

// The errors of a read that this runtime cannot make (readPodWorkspace). People and agents read
// them, so they follow ASD-STE100.
var (
	errNoRoleReader     = errors.New("this runtime cannot read the issue workspace through a role")
	errNoLauncherReader = errors.New("this runtime cannot have the pod's launcher read the issue workspace")
)

const roundWorkspaceReadMinimum = 30 * time.Minute

// readPodWorkspace is the read of the issue's workspace before one of round's replacements, with
// R5's count (R7 of #5285): through the shim of process, by its token, the claim whose process
// in the round's pod the pod is replaced through (runtime.WorkspaceWorkReader), and through the
// pod's launcher where no role process runs in the pod, which process is then the zero
// runtime.Known (runtime.PodWorkspaceReader, R6): by issue, at a launch, and through a claim whose
// launch waits on the pod (podProcess). by is who makes the replacement (roundReplacer), which the
// read carries to the replacement's line and record and which chooses no reader: the sweep's
// replacement through a claim whose launch waits on the pod is viaProcess and reads through the
// launcher. Where allHeads, the read is the pod's launcher's read of every head of the disk
// (runtime.PodWorkspaceReader's allHeads) whatever process is, since no role's shim makes that
// read: the read of a pod a pause's hold stands on while the pod is unused, or of a pod in which a
// project's pause stopped a role (roundClock.needsAllHeads). Its moment is at,
// which the caller takes before it reads the claims the read is decided on, so a turn that starts
// after that reading, or while the read runs, is a turn after it (the Legion reviewer's point 1).
// A runtime that cannot make the read, a claim that names no role, a launcher's read of another
// pod than the round's, and a read that found no reader of another pod than the round's
// (noReaderOfPod) are each an ordinary failed read, which no person's confirmation of the round's
// pod lets go on. The read is sent the merged heads the issue's record names
// (readWithMergedHeads), and a store that cannot answer them is an ordinary failed read too. The
// read has at least 30 minutes to snapshot large working copies; a larger configured slow-command
// budget is kept. One sweep interval is added for the request and answer. A read that runs out of
// its bound fails. A read holds its caller for as long as it runs: the replacement's own
// goroutine, which the scheduler starts for each replacement after its walk (schedulePodUpdates),
// so a slow read holds no other issue's round and no pass of the scheduler or of the orphan sweep.
// A launch reads under the pod's launch turn (roundPodEndsAtLaunch).
func (s *supervision) readPodWorkspace(ctx context.Context, issue, round string, process runtime.Known, by roundReplacer, at time.Time, allHeads bool) workspaceRead {
	ctx = githubrate.WithCaller(ctx, callerPodUpdate)
	pod := strings.TrimPrefix(round, supervise.PodRoundPrefix)
	read := workspaceRead{round: round, by: by, at: at, allHeads: allHeads, pod: pod}
	budget := max(s.cfg.SlowCommandTimeout, roundWorkspaceReadMinimum)
	limited, done := context.WithTimeout(runtime.WithWorkspaceReadBudget(ctx, budget), budget+s.plan.orphanSweep)
	defer done()
	if process != (runtime.Known{}) && !allHeads {
		reader, ok := s.runtime.(runtime.WorkspaceWorkReader)
		slot, named := process.Claim.Slot()
		switch {
		case !ok:
			read.err = errNoRoleReader
			return read
		case !named:
			read.err = fmt.Errorf("the claim %s names no role to read the workspace through", process.Claim)
			return read
		}
		read.role = claim.Role(slot)
		read.work, read.err = readWithMergedHeads(limited, s.supervisor.store, s.plan.project, issue, func(heads []string) (runtime.WorkspaceWork, error) {
			return reader.WorkspaceWork(limited, issue, process.Claim, heads)
		})
		read.err = noReaderOfPod(pod, read.err)
		return read
	}
	reader, ok := s.runtime.(runtime.PodWorkspaceReader)
	if !ok {
		read.err = errNoLauncherReader
		return read
	}
	read.work, read.err = readWithMergedHeads(limited, s.supervisor.store, s.plan.project, issue, func(heads []string) (runtime.WorkspaceWork, error) {
		return reader.PodWorkspaceWork(limited, issue, allHeads, heads)
	})
	if read.work.PodUID != "" {
		read.pod = read.work.PodUID
	}
	if read.err == nil && read.work.PodUID != "" && read.work.PodUID != pod {
		read.err = fmt.Errorf("the pod's launcher read pod %s, not the round's pod %s", read.work.PodUID, pod)
	}
	read.err = noReaderOfPod(pod, read.err)
	return read
}

// noReaderOfPod is failed, a round's read's error, where it is no read that found no reader of a
// pod other than pod, the round's (noReaderOf), and such a read as an ordinary failed read
// otherwise: it is evidence of that other pod alone, so it records no observation of it and no
// confirmation of the round's pod lets the round go on over it.
func noReaderOfPod(pod string, failed error) error {
	if noReader := noReaderOf(failed); noReader != nil && noReader.PodUID != pod {
		return fmt.Errorf("the read found no reader of pod %s, not the round's pod %s: %s", noReader.PodUID, pod, noReaderReason(noReader))
	}
	return failed
}

// attrs is the read as the lines of the act after it name it (replacePodForRound, keepPodForRound,
// roundReplaced, roundPodEndsAtLaunch, the finish after a restart, the release's check): who made
// it, the role or the pod's launcher, its scope and the pod it read, and what it found — the
// working-copy commit, whether it held a change, the first work commits and how many there are in
// all — the merged heads the read was sent, and the commits the runtime left out because origin's
// branches or tags hold them (runtime.WorkspaceWork.OriginHeld), so a reader can tell which commits
// kept the pod and against which heads; or the error it failed with (runtime.ReadAttrs). A
// person's confirmation that authorized the act is named beside it (confirmationAttrs).
func (r workspaceRead) attrs() []any {
	by := "launcher"
	if r.role != "" {
		by = string(r.role)
	}
	attrs := runtime.ReadAttrs(by, r.allHeads, r.pod, r.work, r.err)
	if r.confirmed != nil {
		attrs = append(attrs, confirmationAttrs(*r.confirmed)...)
	}
	return attrs
}

// boundPastReason opens every reason the late-round notice gives (tellLateRound,
// tellPodlessRound): the notice is told only once the round's bound has come.
const boundPastReason = "The bound of the update round is past. "

// The reasons the late-round notice gives for the three readings that hold a round past its bound
// and name no claim of their own (tellLateRound), each built once. The controller reads them, so
// they follow ASD-STE100. No process in the round's pod holds a round past its bound only where
// the runtime replaces no pod by issue (runtime.IssuePodReplacer, roundWithNoProcessInItsPod):
// where it does, the walk replaces the pod once the bound has come, and only a failure of that
// replacement is told (replaceIssuePodForRound, failedReplacementReason). A pod the runtime cannot
// read decides nothing, so the round waits for a read of it that succeeds (tellUnreadPod).
var (
	noProcessReason = fixedReason(boundPastReason + "No claim of the issue records a process in the pod of the round. The daemon has no process to replace the pod through.")
	twoPodsReason   = fixedReason(boundPastReason + "The claims of the issue record two pods. A replacement is in flight, and the round waits for it.")
	unreadPodReason = fixedReason(boundPastReason + "The daemon cannot read the pod of the round from the runtime. The round waits until the daemon can read the pod.")
)

// holdReason is the reason the late-round notice gives for a round a hold keeps past its bound,
// naming each agent held, who holds it and who may resume it (holdSentences).
func holdReason(held []supervise.Claim) string {
	return boundPastReason + holdSentences(held) + " The daemon does not replace the pod until a resume lifts each of these suspensions."
}

// holdWords is each source whose suspension is a hold (heldClaims), in the words the late-round
// notice and the log name it by, with who resumes an agent it holds (supervise.Claim.HeldAgainst).
// The controller is told the operator's holds and its own, and answers a hold of the operator's
// with a finding ask for the operator. So each sentence names the holder, and names the operator
// only for the operator's own hold, which only the operator lifts: the operator's resume lifts the
// controller's as well, but a notice that named it there would send its reader to the operator for
// a resume it makes itself.
var holdWords = []struct {
	by                               supervise.SuspendSource
	suspended, resumes, suspensionOf string
}{
	{supervise.SuspendedByOperator, "An operator suspended", "Only the operator can resume", "an operator's suspension"},
	{supervise.SuspendedByController, "The controller suspended", "The controller can resume", "the controller's suspension"},
}

// holdSentences names, for each holder of an agent of held, the agents it holds and who may
// resume them, in the order holdWords runs. The controller reads it in the late-round notice, so
// it follows ASD-STE100.
func holdSentences(held []supervise.Claim) string {
	var sentences []string
	for _, holder := range holdWords {
		var of []supervise.Claim
		for _, c := range held {
			if c.Holder() == holder.by {
				of = append(of, c)
			}
		}
		if len(of) == 0 {
			continue
		}
		them := "it"
		if len(of) > 1 {
			them = "them"
		}
		sentences = append(sentences, fmt.Sprintf("%s %s. %s %s.", holder.suspended, roleStates(of), holder.resumes, them))
	}
	return strings.Join(sentences, " ")
}

func holdNames(held []supervise.Claim) []string {
	var named []string
	for _, holder := range holdWords {
		for _, c := range held {
			if c.Holder() == holder.by {
				named = append(named, holder.suspensionOf+" holds "+roundClaimName(c.Role, c.Token))
			}
		}
	}
	return named
}

// failedReplacementReason is the reason the late-round notice gives for a round whose pod
// replacement failed past the bound, through a process or by issue (replacePodForRound,
// replaceIssuePodForRound), naming the runtime's error. The call can fail after its suspension
// landed (the Legion reviewer's minor point 5 on fa9deb04), so the notice says the pod may be
// gone, and that a later sweep ends the round as that replacement if it is (finishStanding).
// The sentence is built only where the round is told, so a failure before the bound or after the
// round was told formats nothing (stallReason). The notice is stored, and the controller reads its
// reason and publishes it, so the error goes in as data, as readError keeps a read's error:
// bounded as a far side's text and one quoted string, labelled as the runtime's, which no line or
// word of it can leave (GPT-6.1 Sol's point 5 on #5285 at 0259f8af; the Legion reviewer's minor
// point 8). The caller's error line logs it whole.
func failedReplacementReason(err error) stallReason {
	return func() string {
		return boundPastReason + "The pod replacement failed. The runtime can fail after it suspended the pod. So the pod may be gone, " +
			"and if it is, the daemon ends the round as that replacement at a later sweep. The error of the runtime, in quotes, is: " + readError(err) + "."
	}
}

// busyMemberReason is the reason the late-round notice gives for a round whose replacement the last
// word refused a sweep interval or more past the bound because a member's machine was deciding
// (holdRoundMembers), naming the refusal as data, as failedReplacementReason names the runtime's
// error.
func busyMemberReason(err error) stallReason {
	return func() string {
		return boundPastReason + "The pod replacement waits for a role's machine, which was deciding something when the replacement tried to hold the role's process. " +
			"The daemon tries again at each sweep. The refusal, in quotes, is: " + readError(err) + "."
	}
}

// roundWithNoProcessInItsPod decides a round, before or past its bound, whose live claims record
// no process in the round's own pod, and no launch of which waits on that pod (podProcess).
// There is nothing to replace the pod through, and that is no statement about the pod: a
// suspension lets the worker's process go (letGo clears the locator), and the relaunch of a
// claim can run for minutes of a fleet roll. Read as a replacement made, it would end the round
// over a pod that is still there and still drifted, which is the third way out of a round that
// must not exist — the task the round was holding would go out, and the next tick would open the
// round over the same pod again.
//
// So the runtime is asked about the pod itself, through the claim the sweep's snapshot still
// records it on, and only runtime.ErrPodGone ends the round, through endRoundOverAGonePod, as
// every answer of the runtime that a round's pod is gone ends one (groupDrift's podGone,
// podlessRound). The other reading of a gone pod, claims recording the pod in its place, ends its
// round before this is reached, by the one rule for a round whose pod went
// (reconcileIssuePodUpdate, endRoundWhosePodWent). What the pod has drifted to says nothing
// here: the round is open, and its recorded reasons are what its ask and its notice state.
//
// A read that could not be made leaves the round where it stands for the next sweep to decide
// from claims it reads afresh: nothing is ended, and nothing is replaced. Past the bound such a
// read holds the round, so the controller is told of it once (tellUnreadPod, unreadPodReason).
// A pod that is there with no claim recording a process in it, and that nothing holds
// (roundPodEnds), is replaced by issue after the sweep's walk (replacementByIssue,
// replaceIssuePodForRound), and that replacement ends the round: a launch into the pod before then
// would have its first turn cut by it (dispatch://INFRA-4109 R7), so a launch that comes first
// reads the same rule as it runs and replaces the pod itself (roundPodEndsAtLaunch). Where
// something holds the pod (roundPodEnds), the round waits. A runtime that replaces no pod by issue
// (runtime.IssuePodReplacer) leaves the round waiting too, and such a pod holds the round past its
// bound, so the controller is told of it once the bound has come (tellLateRound,
// noProcessReason).
//
// held is the claims of the round a hold is over (readReplacement), and it is weighed here,
// after the pod is read, never before. A gone pod ends its round whatever the hold: the hold is
// over a pod that is there, and there is no pod left to wait for the resume of. A pod that is
// there keeps the hold in its place: the round waits for the resume as waitsForResume's does
// (waitForResume), the notice names each suspension and its holder rather than the missing
// process, and the round is not decided, so the post keeps it recorded and asks a claim it has
// not asked yet. A read that could not be made leaves such a round undecided too, and past the
// bound the notice names each hold in place of the unread pod (tellUnreadPod): one round is told
// once, and only a resume can end the hold.
//
// clock carries what a project's pause did to the pod, which the round's bound moves by
// (roundClock.roundBound), and a hold that stands (roundClock.held) is weighed the same way,
// after a suspension that holds: a pod that is there keeps the round waiting, undecided, and the
// round tells nobody of it. A pod it could not read under such a hold tells nobody either.
//
// The snapshot always records a process in that pod, or a claim whose launch waits on it
// (podLocator), and that claim is the one this asks through: the sweep decides a round here only
// over the pod its claims record, and ends a round over any other pod before it gets this far
// (reconcileIssuePodUpdate).
//
// It reports the replacement by issue it leaves the sweep, if any, and whether it decided the
// round (completePodUpdate).
func (s *supervision) roundWithNoProcessInItsPod(ctx context.Context, issue string, snapshot, live []supervise.Claim, round, pod, reasons string,
	held []supervise.Claim, clock roundClock) (*podReplacement, bool) {
	recorded, _ := podProcess(snapshot, round)
	switch _, err := s.runtime.PodDrift(ctx, podKnown(recorded)); {
	case errors.Is(err, runtime.ErrPodGone):
		s.endRoundOverAGonePod(ctx, issue, snapshot, round, pod)
		return nil, true
	case err != nil:
		if ctx.Err() == nil {
			s.log.Error("supervise: read whether the pod of an update round is still there; the round stays open and the next sweep reads it again",
				"issue", issue, "round", round, "pod", pod, "error", err)
			s.tellUnreadPod(ctx, issue, live, round, pod, reasons, held, clock)
		}
	case len(held) > 0:
		s.waitForResume(ctx, issue, live, round, pod, reasons, held, clock)
	case clock.held():
		s.log.Info("supervise: no claim of this update round records a process in its pod, and a project's pause holds the pod; the round waits for the hold to end",
			"issue", issue, "round", round, "pod", pod)
	default:
		if replace := s.replacementByIssue(issue, live, round, pod, reasons, clock); replace != nil {
			return replace, true
		}
		s.log.Info("supervise: no claim of this update round records a process in its pod now; the pod is there, and the round waits for a claim to record it again",
			"issue", issue, "round", round, "pod", pod)
		s.tellLateRound(ctx, issue, live, round, pod, reasons, noProcessReason, clock)
	}
	return nil, len(held) == 0 && !clock.held()
}

// waitForResume is the walk's part of a round a hold keeps over a pod that is there
// (completePodUpdate's waitsForResume, and roundWithNoProcessInItsPod once it has read the pod
// there): the line, and the notice naming each suspension and its holder once the bound has come
// (holdReason). The replacement waits for the resume that lifts each, whatever the round's bound.
func (s *supervision) waitForResume(ctx context.Context, issue string, live []supervise.Claim, round, pod, reasons string,
	held []supervise.Claim, clock roundClock) {
	s.log.Info("supervise: a suspension that only a resume lifts holds this update round; the replacement waits for that resume, whatever the round's bound",
		"issue", issue, "round", round, "pod", pod, "held", holdNames(held))
	s.tellLateRound(ctx, issue, live, round, pod, reasons, reasonOver(held, holdReason), clock)
}

// tellUnreadPod is the walk's part of a round over a pod the runtime could not read: the drift
// read of the pod the claims record (reconcileIssuePodUpdate, groupDrift's podUnread), or the read
// of the round's own pod where no live claim records a process in it (roundWithNoProcessInItsPod).
// Such a read decides nothing: nothing ends, nothing is replaced, and the next sweep reads the pod
// again. A runtime that keeps failing that read therefore holds the round past its bound, and only
// a person can find out why, so the controller is told of it once the bound has come
// (tellLateRound, unreadPodReason; dispatch://INFRA-4109 R5).
//
// held is the agents of the round a suspension that holds is over (the operator's or the
// controller's), read in the same live group (heldClaims), and live is that group. One round is
// told once (roundTold), so where a hold is over an agent of the round the notice names each hold
// and its holder instead (holdReason, tellUpdateStalled): only a resume can end it, and a notice
// of the unread pod would hide it for as long as the round stays open. A
// hold a project's pause has on the pod that stands is told to nobody, whatever the runtime reads
// of the pod, as it is wherever it holds a round (waitsForPause, decision 12 of
// dispatch://INFRA-3759).
func (s *supervision) tellUnreadPod(ctx context.Context, issue string, live []supervise.Claim, round, pod, reasons string,
	held []supervise.Claim, clock roundClock) {
	if len(held) > 0 {
		s.tellLateRound(ctx, issue, live, round, pod, reasons, reasonOver(held, holdReason), clock)
		return
	}
	if !clock.held() {
		s.tellLateRound(ctx, issue, live, round, pod, reasons, unreadPodReason, clock)
	}
}

// errReplacementNotDue is every answer replacementDue gives that is not "go on": the round the
// sweep found complete is not complete now, or the claims or the pause's holds could not be read
// to say that it is.
// The runtime hands it back from inside ReplacePod having written nothing (runtime.Runtime), and
// replacePodForRound tells it from a replacement that failed by this error alone — a failure is
// a hold the controller is told of, and this is the daemon's own refusal, which costs the
// round one sweep and nothing else.
var errReplacementNotDue = errors.New("the pod replacement is no longer due")

// replacementDue is the daemon's last word on a replacement, which the runtime asks under the
// pod's launch turn and one statement before the write that ends every process in that pod. It
// reads the issue's claims as they are at that instant, at the clock as it stands then, and
// refuses the replacement when one of seven readings holds it. Whatever the clock says: a
// suspension that holds over an agent the round asks (heldClaims), a hold of a project's pause that
// keeps the pod (roundClock.held, read under the turn, below), a pod whose read had to be the read
// of every head of its disk, a hold over an unused pod or a stop of a project's pause in the pod,
// where the read did not cover every head or did not find it clean (allHeadsRefusal), and a claim of
// the issue that started a turn after the read of the workspace began (turnsSince, read.at; R7 of
// #5285). Only before the round's bound: a claim that has not answered (unansweredClaims, which
// names a claim that a project's pause still keeps whether or not it has a session), a claim of the
// issue that runs a turn, or a claim with a process in the round's pod whose report names
// background work that runs or that has no report since its last turn (roundEnd.holding). It does
// not call readReplacement: it takes the five of that predicate's readings that are about the
// claims and the hold, through the same helpers, because the runtime asks it only of a pod it found
// there. Those readings take the claims masked (masked), since what they let through deletes the
// pod's disk. What it read of the round's end is left in ended, which the replacement's log lines
// name, and that is read as the claims hold it, unmasked: the lines say what each claim answered
// (noticeGroup). The Sandbox runtime asks this only of a pod that is there (replacePodForRound), so
// the suspension it reads first is a hold over a pod there is to replace.
//
// A turn that started after the read can have made work the read did not see, so the read is no
// word of the disk the replacement would take: the replacement is refused, and the next sweep
// reads the workspace again before it asks for the replacement again (replacePodForRound). A turn
// that started before the read and runs past the bound does not refuse it: the read was made
// beside that turn, which is what the bound steps over.
//
// It reads the project pause's holds of the pod again too (clockWithHoldsNow), as the launch hook
// reads them under the same turn (roundPodEndsAtLaunch). Whether a hold stands on the pod is read
// from those holds (roundClock.held), and so is whether a hold stands over an unused pod
// (podHolds.unused, allHeadsRefusal), and the stops of the project's pauses are read again with
// them (roundClock.stopCovers), so a stop of a role in the pod whose record landed, or whose machine
// came to owe it, after the read refuses a replacement over an ordinary
// read. That read is the store's as it stands under the turn, so
// it is the read that decision 12 of dispatch://INFRA-3759 asks for: a hold that a pause put on
// the pod after the sweep's read refuses the replacement. The round's bound moves by the holds,
// and the holds say which claims the pause still keeps (podHolds.owes): the round does not pass
// over such a claim (roundClock.passesOver), and the replacement waits for it, with a session or
// with none (unansweredClaims). Both are read through one roundClock over the holds at the clock
// as it stands then. The holds read before the turn are not enough, the sweep's nor the
// replacement's own (replacePodForRound). A wake taken under the pause after those reads can make
// a role owed: the wake opens a resume of that pause for its role (store.PodRecords.PauseOfWake).
// The delivery of a row that the pause held is such a wake. Read from the holds of before the
// turn, the round would pass over that role, and the replacement would delete
// the pod that the pause keeps for the role's work. A read of the holds that fails refuses the
// replacement.
//
// While the project is paused, a decision in flight on any supervised machine of the issue, a
// retired claim's included, keeps the pod too (decidingWhilePaused). It is read from the clock
// (roundClock.deciding): the read of the holds under the turn, after the claims, reads the
// machines' owed stops and decisions (claimStopViews) before the store's holds and stopped rows
// (clockWithHoldsNow), so a stop whose decision has ended by then is found owed or recorded
// instead. The pause is read after the machines, at this check. This check is independent of the
// ordinary answer mask and the round's bound.
//
// Which claims exist is read from the store, not from the group this sweep carries: a claim
// created after the sweep's snapshot is a claim the group never held, and the next phase's role,
// launched into the very pod this round keeps, is exactly that claim. Ending the pod under it
// before the bound would cut a turn the round never asked anything of.
//
// What each claim holds is read from its machine's published view (Machine.View), never from
// Machine.Claim: Claim waits out the decision in flight, and the decision in flight can be the
// launch or the suspension that is waiting on the very pod lock this call is made under, which
// would deadlock the daemon's sweep against its own runtime. The view is what the latest decision
// whose write answered left (supervise's publishAnswered): a decision in flight publishes nothing
// before its write answers, which is why a claim whose machine is deciding reads masked here. The
// store's row stands for a claim no machine of this daemon holds. The activity report alone is
// read from the store's row this call reads (roundGroup), so a report a session sent while the
// runtime waited for the pod's launch turn is weighed here.
//
// Once every reading lets the replacement through, the last word holds each claim whose process
// runs in the round's pod (holdRoundMembers), so the turn the suspension cuts off retires no task
// when the dying agent reports its end.
func (s *supervision) replacementDue(issue, round string, read workspaceRead, ended *roundEnd) func(context.Context) error {
	return func(ctx context.Context) error {
		claims, err := s.supervisor.IssueClaims(ctx, issue)
		if err != nil {
			return fmt.Errorf("%w: the claims of %s cannot be read: %w", errReplacementNotDue, issue, err)
		}
		told, live := s.liveGroup(claimsOf(claims, issue))
		clock, err := s.clockWithHoldsNow(ctx, issue, live)
		if err != nil {
			return fmt.Errorf("%w: the holds of a project's pause on the pod of %s cannot be read: %w", errReplacementNotDue, issue, err)
		}
		if held := heldClaims(live, round, clock); len(held) > 0 {
			return fmt.Errorf("%w: %s", errReplacementNotDue, strings.Join(holdNames(held), ", "))
		}
		if clock.held() {
			return fmt.Errorf("%w: a project's pause holds the pod of %s", errReplacementNotDue, issue)
		}
		if s.decidingWhilePaused(clock.deciding) {
			return fmt.Errorf("%w: %s", errReplacementNotDue, decidingWhilePausedKeeps(clock.deciding.role))
		}
		if err := allHeadsRefusal(issue, strings.TrimPrefix(round, supervise.PodRoundPrefix), clock, read); err != nil {
			return err
		}
		if turned := turnsSince(live, read.at); len(turned) > 0 {
			return fmt.Errorf("%w: %s started a turn after the read of the workspace", errReplacementNotDue, strings.Join(turned, ", "))
		}
		*ended = readRoundEnd(told, round, clock)
		unanswered, working, background := readRoundEnd(live, round, clock).holding()
		if len(unanswered) > 0 {
			return fmt.Errorf("%w: %s has not answered it, or its machine was deciding something", errReplacementNotDue, strings.Join(namesOf(unanswered), ", "))
		}
		if len(working) > 0 {
			return fmt.Errorf("%w: the turn of %s runs now", errReplacementNotDue, strings.Join(working, ", "))
		}
		if background.holds() {
			return fmt.Errorf("%w: %s", errReplacementNotDue, background.refusal())
		}
		if err := s.useRoundConfirmation(ctx, issue, round, read); err != nil {
			return err
		}
		return s.holdRoundMembers(ctx, round, read.operation, told)
	}
}

// holdRoundMembers holds, for the replacement whose record is operation, each claim of group whose
// process runs in round's pod (supervise.Machine.HoldForPodReplacement), last of the last word's
// readings, one statement before the suspension. The suspension ends those processes with a signal,
// and each dying agent reports the end of the turn it was in before the runtime reports its
// process gone; under the hold that end retires no confirmed task, and the displacement takes the
// task back for the relaunch in the same session (supervise's displaced). Without it the task of
// the turn the bound cuts off is retired at that end, and the relaunched role is given nothing.
//
// It waits on no machine: it runs under the pod's launch turn, which a machine's launch may be
// waiting for. A busy machine refuses the replacement even if the earlier view held no task:
// a delivery or turn may have started since that read, and the next sweep tries again; a sweep
// interval or more past the bound, the refusal is told (replaceForRound). A refusal releases the
// holds already put (supervise.RoundHoldReleased), since that replacement ends nothing.
func (s *supervision) holdRoundMembers(ctx context.Context, round, operation string, group []supervise.Claim) (result error) {
	attempted := 0
	defer func() {
		if result != nil {
			for i := range attempted {
				c := &group[i]
				if inRoundPod(*c, round) {
					hold := supervise.PodReplacementHold{Operation: operation, Incarnation: c.Locator.Incarnation, PodUID: c.Locator.Sandbox.PodUID}
					result = errors.Join(result, s.releasePodReplacementHold(ctx, c.Token, hold))
				}
			}
		}
	}()
	for i := range group {
		c := &group[i]
		if !inRoundPod(*c, round) {
			continue
		}
		m, ok := s.supervisor.supervisedMachine(c.Token)
		if !ok {
			return fmt.Errorf("%w: the %s has no machine", errReplacementNotDue, roundClaimName(c.Role, c.Token))
		}
		var opened time.Time
		if c.UpdateRound == round && c.UpdateOpenedAt != nil {
			opened = *c.UpdateOpenedAt
		}
		attempted = i + 1
		if err := m.HoldForPodReplacement(ctx, round, opened, c.Locator.Incarnation, operation); err != nil {
			return fmt.Errorf("%w: the %s's process cannot be held for the replacement: %w", errReplacementNotDue, roundClaimName(c.Role, c.Token), err)
		}
	}
	return nil
}

func (s *supervision) releasePodReplacementHold(ctx context.Context, token claim.Token, hold supervise.PodReplacementHold) error {
	if err := s.supervisor.deps.Store.ReleasePodReplacement(ctx, token, hold); err != nil {
		return fmt.Errorf("release pod replacement preparation %s for %s: %w", hold.Operation, token, err)
	}
	s.supervisor.post(token, supervise.RoundHoldReleased{Claim: token, Hold: hold})
	return nil
}

func (s *supervision) releaseRoundMembers(ctx context.Context, issue, operation string) error {
	var result error
	for _, c := range s.machinesGroup(issue) {
		if hold := c.PodReplacement; hold.Operation == operation && hold.Matches(c.Locator) {
			result = errors.Join(result, s.releasePodReplacementHold(ctx, c.Token, hold))
		}
	}
	return result
}

// roundConfirmed is whether a person's confirmation lets a round's replacement of issue's pod pod
// go on over read, a read that keeps the pod (roundKeeps): read found no path of the round's own
// pod that can read the workspace (noReaderOf, noReaderOfPod), and the newest confirmation of that
// pod holds against the issue's claims and decline now (store.Store.PodReleaseConfirmationNow, read
// under the lifecycle serializer). It sets that confirmation on read (workspaceRead.confirmed),
// which the replacement's record and the architect's notice carry; the last word under the pod's
// launch turn records that it let the replacement through, where it must still hold
// (useRoundConfirmation). Any other read, and a store
// that cannot answer, confirms nothing, and the round keeps the pod. A confirmation does not move
// the pause's fences: a hold that keeps the pod still refuses the replacement (roundClock.held),
// and an unused post-pause disk still needs the read of every head of it (unusedDiskRefusal).
func (s *supervision) roundConfirmed(ctx context.Context, issue, pod string, read *workspaceRead) bool {
	if noReader := noReaderOf(read.err); noReader == nil || noReader.PodUID != pod {
		return false
	}
	confirmed, holds, err := s.supervisor.store.PodReleaseConfirmationNow(ctx, s.plan.project, issue, pod)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the confirmation of the release of this update round's pod, which no path can read; the round keeps the pod",
				"issue", issue, "round", read.round, "pod", pod, "error", err)
		}
		return false
	}
	if !holds {
		return false
	}
	held := heldConfirmationOf(confirmed)
	read.confirmed = &held
	return true
}

// useRoundConfirmation records that the person's confirmation read carries (workspaceRead.confirmed,
// roundConfirmed) let a round's replacement of issue's pod, round's own, through, as the act the
// confirmation let through, the update round, at the clock's now
// (store.Store.UsePodReleaseConfirmation), and is nil for a read that carries none. The last words
// call it under the pod's launch turn after every other reading let the replacement through
// (replacementDue, issueReplacementDue), and the launch's own replacement calls it before it
// answers (roundPodEndsAtLaunch). The record is of that decision: the replacement after it can
// still take nothing. A confirmation that no longer holds, since a claim of the issue started or
// started a turn after the person gave it, refuses the replacement, and so does a store that cannot
// record it (errReplacementNotDue).
func (s *supervision) useRoundConfirmation(ctx context.Context, issue, round string, read workspaceRead) error {
	if read.confirmed == nil {
		return nil
	}
	pod := strings.TrimPrefix(round, supervise.PodRoundPrefix)
	used, err := s.supervisor.store.UsePodReleaseConfirmation(ctx, s.plan.project, issue, pod, read.confirmed.ID, store.PodReleaseUpdateRound, s.plan.clock.Now().UTC())
	switch {
	case err != nil:
		return fmt.Errorf("%w: the use of the confirmation %d of the release of pod %s of %s cannot be recorded: %w", errReplacementNotDue, read.confirmed.ID, pod, issue, err)
	case !used:
		return fmt.Errorf("%w: the confirmation %d of the release of pod %s of %s no longer holds: a claim of the issue started or started a turn after it, or the decline on record names work",
			errReplacementNotDue, read.confirmed.ID, pod, issue)
	}
	return nil
}

// allHeadsRefusal is the last word's refusal where a pause stop covers pod: only a clean read of
// every head lets that pod go, whatever confirmation the read carries. Otherwise the hold of an
// unused post-pause pod decides by unusedDiskRefusal. Both last words and a launch make this
// check after reading the holds and stops again (clockWithHoldsNow).
func allHeadsRefusal(issue, pod string, clock roundClock, read workspaceRead) error {
	if clock.stopCovers(pod) && !allHeadsClean(read) {
		return fmt.Errorf("%w: a project's pause stopped a role in pod %s of %s, which needs a clean read of every head of its disk",
			errReplacementNotDue, pod, issue)
	}
	return unusedDiskRefusal(issue, clock, read)
}

// unusedDiskRefusal is the refusal of a replacement over a pod a pause's hold stands on while the
// pod is unused, unless read covers every head and is clean, or found no reader and carries a
// person's confirmation (workspaceRead.authorized). A read of the ordinary scope predates the
// hold's need for every head and is refused whatever confirmation it carries.
func unusedDiskRefusal(issue string, clock roundClock, read workspaceRead) error {
	if clock.holds.unused() && (!read.allHeads || !read.authorized()) {
		return fmt.Errorf("%w: the unused post-pause disk of %s needs an all-head clean read, or a person's confirmation over an all-head read that found no reader", errReplacementNotDue, issue)
	}
	return nil
}

// clockWithHoldsNow is the round clock of issue as it stands now, as one read of the pause's holds
// takes it again (podPauseHolds), in this order: the claims' machines, in one pass over every
// issue's, for the stops they owe and the first claim of each issue whose machine is in a decision
// (claimStopViews); then the store's holds of the issue's pod; then the store's stopped rows,
// merged with the owed stops into what the stops of the project's pauses say of the issue's pods.
// The clock carries the three (roundClock.deciding, holds, stops). group is the issue's claims.
//
// A step that may delete the pod's disk reads the holds here, after its own read of the claims,
// and never before that read, nor takes the holds an earlier read took, such as the sweep's
// walk's. A pause's stop writes the stopped claim and the pod's hold in one transaction
// (supervise.Deps.PauseStopped), and the claim's machine is deciding until that write has
// answered and publishes the stopped claim only once it has (supervise's publishAnswered). So a
// stop the claims show stopped, whose write landed, has its hold in holds read after them, where
// holds read before them can miss the hold of a stop that landed between the two reads.
//
// A stop whose write failed and is owed has no hold in the store until a later decision of the
// machine repairs the write (supervise's owedClaimWrite.stops), and its stopped claim is
// published all the same. The machine publishes such a stop among the stops it owes, so that no
// view shows the claim stopped without it (supervise.ClaimView.OwedStops, persistStop), and
// while any pause of the project is in force the holds read here count each such stop of every
// supervised claim of the issue, including retired claims, whichever pause the stop was for
// (owedStopHolds). The same reading supplies the pods the stops cover after the pause too
// (claimStopViews, roundClock.stopCovers).
//
// One stop still has no hold here: a stop in flight at the read of the claims, whose machine is
// deciding, whose transaction can commit after the holds are read, and which its machine does not
// owe yet. The deciding machine covers it, as the clock's reading of the machines finds it, made
// before the store's holds: the replacement by issue gives itself up for any claim whose machine
// is in a decision, before the pod's launch turn and under it (issuePodKept); the replacement
// through a process gives itself up, while the project is paused, for any supervised machine in a
// decision, before the workspace read and under the launch turn (replacePodForRound,
// replacementDue, decidingWhilePaused). The launch hook keeps the pod for a sibling whose machine
// is deciding while paused too, from a reading of its own that leaves the launching claim's machine
// out (decidingSiblingWhilePaused), or for a sibling whose published view records a process in the
// pod. Each replacement then reads the holds and the stops again after its read of the workspace,
// under the pod's launch turn (replacementDue, issueReplacementDue, launchReadAgain): a stop that
// has landed, or come to be owed, by then holds the pod while the pause is in force, and refuses a
// replacement over any read but a clean read of every head (allHeadsRefusal). A replacement's
// record, written after the replacement's own reading and before the runtime acts, reads the
// store's stopped rows once more in its own transaction (recordRoundReplacement,
// store.PauseStopFence), so a stop whose record commits between a reading here and that record
// refuses the record the same way. It returns the error of the read as it is, and each caller says
// what a read that fails does.
func (s *supervision) clockWithHoldsNow(ctx context.Context, issue string, group []supervise.Claim) (roundClock, error) {
	now := s.plan.clock.Now()
	holds, err := s.podPauseHolds(ctx, issue, group, now)
	if err != nil {
		return roundClock{}, err
	}
	return s.roundClockAt(now, holds[issue]), nil
}

// replacementByIssue is the replacement a round with no role process in its pod leaves the sweep
// (podlessRound, roundWithNoProcessInItsPod) where the runtime can replace a pod by issue
// (runtime.IssuePodReplacer) and nothing holds the pod (roundPodEnds), and nil otherwise. live is
// the group as its claims' machines hold it now, and pod is the round's own pod, which the runtime
// has just answered is there.
func (s *supervision) replacementByIssue(issue string, live []supervise.Claim, round, pod, reasons string, clock roundClock) *podReplacement {
	if _, ok := s.runtime.(runtime.IssuePodReplacer); !ok {
		return nil
	}
	if ends, _ := roundPodEnds(live, round, clock); !ends {
		return nil
	}
	return &podReplacement{issue: issue, round: round, pod: pod, reasons: reasons, by: viaIssue}
}

// roundPodEnds is whether nothing holds the pod of a round that has no role process in it, and,
// where something does, what that is, for the line or the refusal that names it. Where nothing
// holds the pod, the round ends by the pod's replacement before any launch goes into it: a launch
// into a pod the round is about to replace has its first turn cut by that replacement, and is
// launched a second time (dispatch://INFRA-4109 R7, INFRA-4455's tester on 2026-11-19). It is the
// one statement of that rule. The walk reads it in both of its readings of such a round
// (podlessRound, roundWithNoProcessInItsPod), the replacement reads it again before and under the
// pod's launch turn (issuePodKept), and a launch into the pod reads it under that same turn, when
// the launch runs, so the bound is read then rather than when the claim was resumed
// (roundPodEndsAtLaunch).
//
// Four things hold the pod, read in this order:
//
//   - A suspension that holds over an agent the round asks (heldClaims): the operator's or the
//     controller's, whatever the round's bound. It is a decision a person or another agent made
//     about that agent, which only a resume lifts (dispatch://INFRA-2981 R5).
//   - A project's pause's hold that stands on the pod (roundClock.held), whatever the round's
//     bound: the pause kept the pod for the work on its disk (decision 12 of
//     dispatch://INFRA-3759).
//   - Before the round's bound, a claim of the group that a project's pause still keeps: the one
//     exception (podHolds.owes). Every claim of the group is read, and not only the claims the
//     round waits for (waitingClaims): the launch the pause owes can be a claim that the round
//     does not ask. A launch that forgot its role's lost session records no session until its new
//     agent registers (supervise's startFresh), and the round asks no claim with no session
//     (roundAsks). The pause, not the claim, keeps the claim from a turn, and the pause kept the
//     pod for the work on its disk (decision 12 of dispatch://INFRA-3759,
//     roundClock.passesOver). This holds whether or not an ask of the round reached the claim. No
//     round opens while a hold stands, so a round that opened after the hold ended never asked a
//     role the pause stopped. A launch the wake pacing parked is launching, not suspended, and its
//     machine is in no decision (supervise's waitOnMachine). Neither is the machine of a launch
//     that a daemon restart left launch_uncertain, or released to queued (supervisor.restore). So
//     only this reading keeps the pod for such a launch: no suspension of the claim does, and no
//     machine in a decision does (issuePodKept). Without this reading, the pod and that role's
//     unpushed work would go when the last process left the pod before that role ran again. A
//     launch into the pod reads its own claim here too, as a claim of the group, so this reading
//     also keeps the pod for the launch the pause still owes when that launch runs
//     (roundPodEndsAtLaunch).
//   - Before the round's bound, a claim the round waits for that holds an ask of this round that
//     reached its session (supervise.Claim.UpdateTaskedAt) and that it has not answered. Its
//     process went while it held the ask, so its unpushed work may be on the pod's disk. Any
//     other claim the ask never reached holds nothing: nothing asked it to push. A claim the
//     round passes over holds nothing either, even where the daemon suspended it after its ask
//     reached it (roundClock.passesOver, dispatch://INFRA-4109 R1).
//
// Past the bound only the first two hold the pod: the bound ends every other wait of a round. The
// bound has already moved by the time the pause held the pod (roundClock.roundBound).
func roundPodEnds(group []supervise.Claim, round string, clock roundClock) (bool, string) {
	if held := heldClaims(group, round, clock); len(held) > 0 {
		return false, strings.Join(holdNames(held), ", ")
	}
	if clock.held() {
		return false, "a project's pause holds the pod"
	}
	if clock.pastBound(group, round) {
		return true, ""
	}
	var owed []supervise.Claim
	for _, c := range group {
		if clock.holds.owes(c, round) {
			owed = append(owed, c)
		}
	}
	if len(owed) > 0 {
		return false, "a project's pause owes the " + strings.Join(namesOf(owed), ", ") +
			" a launch, and it keeps the pod for their work until each runs again"
	}
	var asked []supervise.Claim
	for _, c := range waitingClaims(group, round, clock) {
		if holdsUnansweredAsk(c, round) {
			asked = append(asked, c)
		}
	}
	if len(asked) > 0 {
		return false, strings.Join(namesOf(asked), ", ") + " holds the ask of the round and has not answered it"
	}
	return true, ""
}

// issuePodKept is why a replacement by issue may not be made, wrapping errReplacementNotDue, or nil
// where it may. group must be the issue's claims masked (masked), and clock read after them
// (clockWithHoldsNow).
//
// A machine in a decision keeps the pod: the decision can be a launch into the pod that has let the
// launch turn go and has not written its locator yet, whose first turn a replacement would cut, or
// a pause's stop whose write has not answered. It is read from the clock's reading of every
// supervised machine of the issue and not from group, since a retired claim's machine can still be
// in a decision; that reading was made before the store's holds and stopped rows, so a stop whose
// decision ended between the two is found owed or recorded instead. A claim with a process in the
// round's pod, or whose launch waits on it, keeps the pod too: the round is then an ordinary round,
// replaced through that claim once it is over.
func issuePodKept(group []supervise.Claim, round string, clock roundClock) error {
	if deciding := clock.deciding; deciding.token != "" {
		return fmt.Errorf("%w: the machine of the %s is in a decision", errReplacementNotDue, roundClaimName(deciding.role, deciding.token))
	}
	if through, reached := podProcess(group, round); reached {
		return fmt.Errorf("%w: the claim %s records a process in the pod or its launch waits on it", errReplacementNotDue, roundClaimName(through.Role, through.Token))
	}
	if ends, held := roundPodEnds(group, round, clock); !ends {
		return fmt.Errorf("%w: %s", errReplacementNotDue, held)
	}
	return nil
}

// replaceIssuePodForRound makes one replacement by issue that the sweep's walk decided on, after
// that walk (schedulePodUpdates): the pod of a round that has no role process in it and that
// nothing holds (roundPodEnds). It is replacePodForRound's twin for a pod no claim records a
// process in. There is no process to replace the pod through, so the runtime is asked by the
// issue, with the round's own pod (runtime.IssuePodReplacer), and it replaces nothing where the
// issue's Sandbox holds another pod or none.
//
// The claims are read again before the call, as replacePodForRound reads them, and the project
// pause's holds of the pod after them, in the order and for the reason clockWithHoldsNow gives.
// The replacement is given up where the read of the holds fails, which is
// logged, and where those reads keep the pod (issuePodKept): a machine in a decision, a claim that
// records a process in the pod, or what holds the pod, a hold of a project's pause among it.
// Nothing then ends, and the
// next sweep decides the round afresh. The runtime asks the same last word again under the pod's
// launch turn (issueReplacementDue), and a refusal there is the daemon's own and is logged only. A
// refusal for the project release (runtime.ErrProjectReleased) forgets its record and tells nothing
// (replaceForRound). A replacement the runtime refused for any other reason is retried at the next
// sweep. Past the bound it holds the round, so it is told to the controller once, as a failed
// ReplacePod is (tellLateRound, failedReplacementReason).
//
// A replacement made ends the round as a replacement the round made (endPodUpdates). The runtime's
// nil for a pod it found no longer there took nothing, and ends the round as the act that took the
// pod, as ReplacePod's nil does: as a launch's replacement of the pod as the round's own, where this
// call's record goes (overtakenByLaunch); as a launch's delete of the issue's Sandbox over the pod,
// whose record tells the architect (roundReplaced's yield); and otherwise as a replacement made.
// Before the call, and outside the pod's launch turn, the pod's launcher reads the issue's
// workspace (readPodWorkspace, R7 of #5285), since no role process runs in the
// pod to read through. The read decides the replacement as the replacement through a process
// decides it (roundKeeps, keepPodForRound), and the last word refuses it where a claim of the
// issue started a turn after the read began (issueReplacementDue). What may go with the pod is
// named as the members lostClaims names, each one that had not answered and whose work may be on
// the pod's disk (workOnRoundPod), with a session or with none, read unmasked from the same read
// of the issue's claims that issuePodKept reads masked (masked says why), and that the keep reads
// unmasked too (roundKeeps, keepPodForRound), as a gone pod's end reads them
// (endRoundOverAGonePod). The replacement's line names them as the members that had not answered
// (unansweredMembers), says that the replacement was by issue and what the launcher's read found,
// and where that read found work or failed the issue's architect is told what the replacement
// took, naming them (roundReplaced, finishReplacement). A replacement that the bound let through
// over a claim that had not answered (unansweredClaims) is logged on the bound's own line too, as
// replacePodForRound logs it.
//
// The call is bounded to one sweep interval, as replacePodForRound's is: from the read on, the two
// are one function (replaceForRound), and what they differ by is the one value each builds
// (roundCall).
func (s *supervision) replaceIssuePodForRound(ctx context.Context, replace podReplacement) {
	issue, round, pod := replace.issue, replace.round, replace.pod
	replacer, ok := s.runtime.(runtime.IssuePodReplacer)
	if !ok {
		s.log.Error("supervise: this runtime cannot replace a pod by issue; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod)
		return
	}
	at := s.plan.clock.Now()
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read this issue's claims again before its update round's replacement by issue; nothing was replaced and the round stays open",
				"issue", issue, "round", round, "pod", pod, "error", err)
		}
		return
	}
	told, live, deciding := s.liveGroupDeciding(claimsOf(claims, issue))
	// The holds are read after the claims, in the order clockWithHoldsNow gives and for its
	// reason: the hold of a stop this read finds answered is committed, unless that write failed
	// and is owed, which leaves no hold in the store until its repair lands and which the holds
	// read here count as one while a pause of the project is in force (owedStopHolds), and a claim
	// whose machine is deciding at the reading of the machines that read makes before the store's
	// keeps the pod whatever the holds say (issuePodKept, roundClock.deciding).
	clock, err := s.clockWithHoldsNow(ctx, issue, live)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the pods a project's pause holds again before this issue's update round's replacement by issue; nothing was replaced and the round stays open",
				"issue", issue, "round", round, "pod", pod, "error", err)
		}
		return
	}
	if err := issuePodKept(live, round, clock); err != nil {
		s.log.Info("supervise: the pod of this update round is kept now the sweep has reached its replacement by issue; nothing was replaced and the round stays open",
			"issue", issue, "round", round, "pod", pod, "reason", err)
		return
	}
	earlierWork := s.roundPodHoldsEarlierWork(ctx, issue, round)
	lost := lostClaims(told, round, earlierWork)
	s.replaceForRound(ctx, replace, at, told, live, deciding, clock, roundCall{
		name:        "replacement by issue",
		notDue:      "supervise: this update round's replacement by issue was no longer due when its pod's launch turn came; nothing was replaced and the round stays open",
		failed:      "supervise: replace by issue the pod of an update round with no process in it; retrying at the next sweep",
		due:         s.issueReplacementDue,
		named:       lost,
		lost:        lost,
		earlierWork: earlierWork,
		call: func(ctx context.Context, due func(context.Context) error) error {
			return replacer.ReplaceIssuePod(ctx, issue, pod, due)
		},
	})
}

// issueReplacementDue is the daemon's last word on a replacement by issue, which the runtime asks
// under the pod's launch turn and one statement before the write that ends the pod
// (replaceIssuePodForRound). It reads the issue's claims as replacementDue reads them — which
// claims there are from the store, and what each holds from its machine's view (Machine.View),
// never from Machine.Claim, which waits out a decision that may wait on this very launch turn —
// at the clock as it stands then, over the claims' machines, the project pause's holds of the pod
// and the stops of its pauses read again under that turn, in that order (clockWithHoldsNow;
// replacementDue says why). It refuses the replacement where that reading keeps the pod
// (issuePodKept, which reads a machine in a decision from the clock and a hold of a project's
// pause that keeps the pod through roundPodEnds), where the read had to be the read of
// every head of the pod's disk, for an unused pod or one a stop of a project's pause covers, and
// read is not that read's clean answer (allHeadsRefusal), and where a claim of the issue started a
// turn after the read of the workspace began (turnsSince, read.at; R7 of #5285), and names the
// first of them in that order, so a pause's hold that keeps the pod is named before a stop of the
// pause. It leaves what it read of the round's end in ended, which the replacement's lines name,
// read unmasked as replacementDue leaves it.
func (s *supervision) issueReplacementDue(issue, round string, read workspaceRead, ended *roundEnd) func(context.Context) error {
	return func(ctx context.Context) error {
		claims, err := s.supervisor.IssueClaims(ctx, issue)
		if err != nil {
			return fmt.Errorf("%w: the claims of %s cannot be read: %w", errReplacementNotDue, issue, err)
		}
		told, live := s.liveGroup(claimsOf(claims, issue))
		clock, err := s.clockWithHoldsNow(ctx, issue, live)
		if err != nil {
			return fmt.Errorf("%w: the holds of a project's pause on the pod of %s cannot be read: %w", errReplacementNotDue, issue, err)
		}
		if err := issuePodKept(live, round, clock); err != nil {
			return err
		}
		if err := allHeadsRefusal(issue, strings.TrimPrefix(round, supervise.PodRoundPrefix), clock, read); err != nil {
			return err
		}
		if turned := turnsSince(live, read.at); len(turned) > 0 {
			return fmt.Errorf("%w: %s started a turn after the read of the workspace", errReplacementNotDue, strings.Join(turned, ", "))
		}
		*ended = readRoundEnd(told, round, clock)
		return s.useRoundConfirmation(ctx, issue, round, read)
	}
}

// roundPodEndsAtLaunch is the daemon's reading of the update round over a pod a launch would keep,
// which the Sandbox runtime asks under that pod's launch turn (sandbox.Options.RoundPodEnds,
// relaunch): whether the round open over podUID, the live pod of token's issue, is over by the
// rule for a round with no role process in its pod (roundPodEnds, dispatch://INFRA-4109 R7). A yes
// has the launch replace the pod as the round's own replacement and start its role in a new pod,
// so the role is launched once. The round's bound is read when the launch runs, not when the claim
// was resumed: INFRA-4455's tester was resumed before its round's bound, and the wake pacing
// launched it 29 minutes later, past the bound, into the pod the round then replaced 18 s into its
// first turn.
//
// It answers no, and the launch keeps the pod, where:
//
//   - No claim of the issue records a round over podUID: there is no round to end.
//   - A claim of the issue other than token's records a process in the pod: the round is an
//     ordinary round, which is replaced through that process once it is over.
//   - A sibling's machine is in a decision, and this hook kept the pod for that sibling's launch
//     into it in this round (podUpdateLaunchReplaced): that launch has let the launch turn go and
//     has not written its locator yet, so it is a process in the pod. A sibling in any other
//     decision is no process in the pod: it waits for this launch turn and asks this hook itself
//     when it gets it, or it went into a pod that replaced this one. Counted as a process, it would
//     keep the round's pod for two launches at once, and neither would replace it. A launch the
//     wake pacing parked is in no decision, so this reading keeps nothing for it; the next one
//     keeps the pod for it by the one exception (podHolds.owes).
//   - Something holds the pod (roundPodEnds, which launchRoundPodEnds reads). The launching claim
//     is in the group, launching with no process recorded, and roundPodEnds reads every claim of
//     the group for the launch that a project's pause still owes (podHolds.owes). So the launch
//     that the pause still owes keeps the pod by the one exception, whether or not the round's
//     sets read the launching claim: a launch that forgot its role's lost session records no
//     session (supervise's startFresh). The launch of any other role keeps the pod for that owed
//     launch too. Without that, the launch would replace the pod that the pause kept for that very
//     work.
//   - Before the bound, the launching claim holds the round's ask itself and has not answered it:
//     its process went while it held the ask, and its work may be on the disk. That holds of the
//     launch of a fresh session too. Such a claim records no session until its new agent
//     registers, so the round's sets (roundAsks) do not read it as a member yet, but its ask mark
//     stays across the fresh session, since only the round's end clears it.
//
// The project pause's holds are read again from the store under the turn (clockWithHoldsNow), as
// the sweep reads them (podPauseHolds), so the bound is read moved by the time the pause held the
// pod, and what the pause owes each role is read from the same holds. A read of the holds that
// fails keeps the pod, since a reading nobody took may not delete a disk, and it is logged. A read
// of the claims that fails is the launch's error, which fails the launch as any of its steps does.
// That reading comes before the read of the pod's workspace, and the claims and the holds are read
// once more after that read and before the replacement's record, as the two last words read them
// after the read of their own (replacementDue, issueReplacementDue): a pause's stop made while the
// launcher read the disk, whose record the store took or whose record the stop's machine owes it
// (owedStopHolds), holds the pod, and so do a sibling that has come to record a process in the pod
// and a hold that has come to stand over an unused pod the read did not read whole and clean
// (launchReadAgain).
//
// It runs inside the launching machine's decision and under the pod's launch turn. So it reads
// which claims there are from the store and what each holds from its machine's published view and
// Deciding alone, never from Machine.Claim, which waits out a decision that may wait on this very
// launch turn (replacementDue). It reads every claim unmasked (noticeGroup, never masked),
// unlike the other readers that may delete a disk. They mask the answer of a claim whose machine
// is deciding, because that decision may start a turn in the pod that the view does not show yet.
// No sibling here can start such a turn unseen. A sibling with no process in this pod cannot
// start a turn in it: it waits for this launch turn and asks this hook itself, or it went into a
// pod that replaced this one. A sibling with a process in the pod keeps the pod already
// (inRoundPod). A sibling's launch that this hook kept the pod for, and that let the launch turn
// go, keeps the pod too (launchKept). So the mask has no job here, and it would do harm. Two
// members that had answered, which the daemon suspended and then resumed at once, would each keep
// the pod: the launch that reads the round first would read the other, which waits for the launch
// turn in its decision, as a member that holds the round's ask and has not answered it, and the
// other would then find that launch kept or its process in the pod. Both would start in the
// round's pod and be launched again once the round replaced it (row 8b of the plan's state table,
// dispatch://INFRA-4109 R7). The launching claim is read in the same group, unmasked as its
// siblings are: its decision is this launch, which starts no turn, and an answer it gave before
// its process went stands.
//
// Most launches it is asked about find no round recorded over the pod, and the store's whole
// claims table is not read for them under the launch turn. The launching claim's issue is read
// from its own machine's view, and the machines' published views are asked first whether a claim
// of that issue that has not retired records the round (viewsRecordRound): where none does, the
// answer is no, and the store is not read. A token no machine holds is no launch of this daemon's,
// and it keeps the pod. The views suffice for that no. The boot's restore builds a machine for
// every claim the store holds, and Create adds one for every claim it writes, so every claim of
// the store has a machine; and a machine's view is at least as fresh as the store's row, which is
// what the read of the group below takes for that claim in any case (roundGroup). The rounds
// TestALaunchUnderARoundWithNoProcessIsLaunchedOnce and
// TestALaunchUnderARoundWithNoProcessKeepsThePodForAMemberThatHoldsItsAsk launch under are
// recorded on restored claims and read through the views, and the second of the two launches at
// once in the first test reads no round over the pod the first launch built, and keeps that pod.
//
// Where the round is over by that rule, the pod's launcher reads the issue's workspace before the
// answer (readPodWorkspace, R7 of #5285), under the pod's launch turn, which that read does not
// take: the read of every head of its disk where the clock needs it, for a pod a pause holds
// unused or one a stop of a project's pause covers (roundClock.needsAllHeads). The read
// decides as the replacement by issue's does (roundKeeps): a read
// that finds work that no branch or tag on origin holds, or that cannot be made, over a drift the
// pod's roles can keep working under, or whatever the drift where the read had to be of every
// head, keeps the pod, ends the round with no replacement (keepPodForRound), and answers no, so the
// launch starts its role in the kept pod. A read that finds nothing, or a round over a drift that
// breaks a pod whose read needs no more than the ordinary scope, answers yes where the claims, the
// holds and the stops read again after it still let the replacement through (launchReadAgain), and
// the read is kept with the replacement for the sweep's end of the round (endRoundALaunchReplaced),
// with the round's end as that second reading reads it. Where the project release sets its mark
// while that read runs, the replacement's record is forgotten before anything is marked for the
// sweep, and the hook refuses with runtime.ErrProjectReleased. A mark set after the hook read it
// clear leaves the record and the replacement kept in memory standing, and the runtime then refuses
// the launch before it suspends anything (the Sandbox runtime's releaseHolds): the release settles
// that record under the pod's launch turn before it deletes the pod, forgetting it where the read
// of its act finds the pod still running as the issue's own (projectReleaser.settleReplacements),
// and the replacement kept in memory then finds no record and queues nothing (roundReplaced, whose
// finish answers it not found). No turn voids this read: the launch holds the pod's launch turn, so
// no role can start in the pod before the launch replaces it. A pause's stop needs no turn, and
// that second reading is what sees one made during the read.
//
// Each answer is kept for the round (podUpdateLaunchReplaced), under a mutex that no runtime call
// is made under: a keep for token, which the next launch into the pod reads, and a replacement,
// which the sweep reads to end the round as the replacement it is (endRoundALaunchReplaced). A
// replacement keeps no reading of the members with it: whom that end names is read at the end, as
// at every end (lostClaims, workOnRoundPod).
func (s *supervision) roundPodEndsAtLaunch(ctx context.Context, token claim.Token, podUID string) (bool, error) {
	own, ok := s.supervisor.Machine(token)
	if !ok {
		return false, nil
	}
	issue := own.View().Issue
	if issue == "" {
		return false, nil
	}
	round := supervise.PodRound(podUID)
	if !s.viewsRecordRound(issue, round) {
		return false, nil
	}
	at := s.plan.clock.Now()
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		return false, fmt.Errorf("read the claims of the update round over pod %s: %w", podUID, err)
	}
	group := s.noticeGroup(claimsOf(claims, issue))
	if !recordsRound(group, round) {
		return false, nil
	}
	// The boot mark is read before the sweep's end: the sweep records a round's end before it drops
	// the round's boot mark (endRoundOverDrainingDrift, then takeBootRound), so a launch at any
	// moment of that end sees the mark or the end, and keeps the pod for either.
	if s.bootRoundUnread(group, round) {
		// A round found open at the boot whose pod's drift no sweep has read: the launch reads it
		// first, since no start of a role replaces a pod whose drift only drains
		// (dispatch://INFRA-4754 R1, R4).
		if keep, why := s.bootReadingAtLaunch(ctx, issue, group, round, podUID); keep {
			return s.keepAtLaunch(issue, round, token, why)
		}
	}
	if s.sweepEnded(issue, round) {
		// The sweep has ended this round, and a member's machine takes that end only once its
		// launch is over: a round the sweep ended replaces no pod, and a round ended at the boot
		// over drift that drains has left its pod working (dispatch://INFRA-4754 R4).
		return s.keepAtLaunch(issue, round, token, "the sweep has ended the round, and its end has not reached every member yet")
	}
	launching, why := s.launchSiblingKeeps(issue, round, token, group)
	if why != "" {
		return s.keepAtLaunch(issue, round, token, why)
	}
	clock, err := s.clockWithHoldsNow(ctx, issue, group)
	if err != nil {
		s.log.Error("supervise: read the pods a project's pause holds; the launch keeps the pod of the update round over it",
			"issue", issue, "round", round, "claim", token, "error", err)
		return s.keepAtLaunch(issue, round, token, "the holds of a project's pause cannot be read")
	}
	if ends, held := launchRoundPodEnds(group, launching, round, clock); !ends {
		return s.keepAtLaunch(issue, round, token, held)
	}
	reasons := s.roundTerms(group, round)
	read := s.readPodWorkspace(ctx, issue, round, runtime.Known{}, viaLaunch, at, clock.needsAllHeads(podUID))
	read.origin = roundRepository(group, round)
	if roundKeeps(reasons, read) && (clock.stopCovers(podUID) || !s.roundConfirmed(ctx, issue, podUID, &read)) {
		s.keepPodForRound(ctx, issue, round, podUID, reasons, read, group, clock.stopCovers(podUID))
		return s.keepAtLaunch(issue, round, token, "the read of the pod's workspace found work that no branch or tag on origin holds, could not be made, or found no path of the pod that can read it")
	}
	// The claims and the holds are read again after the read of the workspace, which takes a while
	// and holds nothing of the store's: a pause's stop made meanwhile keeps the pod, landed or owed.
	group, clock, why, err = s.launchReadAgain(ctx, issue, round, token, read)
	if err != nil {
		return false, err
	}
	if why != "" {
		return s.keepAtLaunch(issue, round, token, why)
	}
	// The replacement's record, written before the answer that has the launch suspend the pod, and
	// kept for the sweep that ends the round as this replacement (endRoundALaunchReplaced, or
	// finishStanding after a restart). A record that cannot be written keeps the pod
	// (recordRoundReplacement). The record reads the stops in its own transaction, and a stop that
	// covers the pod and committed after launchReadAgain's reading refuses it over any read but the
	// clean read of every head, so the record is this launch's last word before the suspension; a
	// refused record keeps the pod for the next reading, which reads every head (allHeadsClean).
	recorded, err := s.recordRoundReplacement(ctx, issue, round, podUID, reasons, read)
	switch {
	case errors.Is(err, runtime.ErrPauseStopCovers):
		return s.keepAtLaunch(issue, round, token, launchRecordFencedReason)
	case err != nil:
		return s.keepAtLaunch(issue, round, token, "the record of the replacement cannot be written")
	}
	if s.plan.release.held() {
		s.forgetReplacement(ctx, recorded)
		return false, fmt.Errorf("launch into the pod of round %s: %w", round, runtime.ErrProjectReleased)
	}
	// A person's confirmation the read carries records now, under the launch turn the launch
	// holds, as a last word does, that it let the replacement through; one that no longer holds
	// keeps the pod, and the record that would have told of the replacement goes.
	if err := s.useRoundConfirmation(ctx, issue, round, read); err != nil {
		s.forgetReplacement(ctx, recorded)
		return s.keepAtLaunch(issue, round, token, err.Error())
	}
	s.replacedAtLaunch(issue, round, replacedLaunch{ended: readRoundEnd(group, round, clock), read: read, record: recorded})
	s.log.Info("supervise: no role process runs in the pod of this update round, and nothing holds the pod; the launch replaces the pod and starts its role in a new pod",
		append([]any{"issue", issue, "round", round, "pod", podUID, "claim", token}, read.attrs()...)...)
	return true, nil
}

// pauseStopCovers is the daemon's runtime.PauseStopCovers: what the stops of a project's pauses
// that stopped a role of issue say of podUID, a pod of the issue that the launch of token's claim
// would end for a reason of its own, live or not — replace it (internal/runtime/sandbox's
// relaunch) or suspend its Sandbox to relabel it for the issue's new tree (ensureSandbox). The
// relaunch asks it before its ordinary read of the pod's disk and again after that read; the
// relabel asks once. It answers one of three (runtime.PauseStopAnswer):
//
//   - keep the pod now, with no read, where a pause of the project is in force and a sibling of
//     the launching claim, any claim of the issue but token's, retired ones included, has its
//     machine in a decision (decidingSiblingWhilePaused): that decision can be the pause's stop of
//     the sibling, which is neither owed nor recorded until its write has answered, and a write
//     that fails leaves no row for the record of the launch's replacement to read. A launch into
//     the round's pod keeps the pod for the same reason (launchReadAgain);
//   - no stop covers the pod, where no stop the machines owe and no stopped row of the store, of
//     any pause, ended or open, names it or names no pod (pauseStopPods);
//   - where a stop covers the pod, keep the pod now, with no read, while the issue's decline of the
//     pod stands (podDeclineStands over launchDeclineView, the claims as their machines publish
//     them now, machinesGroup): a read of the pod's disk found work that origin lacks or could not
//     be made. A launch's keep over the read of every head writes that decline
//     (recordPauseStopKept), as a round's keep does, so a launch that waits for the pod's update
//     round, tried again every minute, reads the disk again only once the decline no longer stands
//     (pods.IdleDecline.Stands). Else a launcher of the pod reads every head of its disk first.
//
// The machines' owed stops and decisions are read (claimStopViews, through
// decidingSiblingWhilePaused) before the store's stopped rows, so a stop whose repair lands between
// the two reads is found in one of them; the claims the decline reads are read from the machines
// after both (machinesGroup), for their states, turns and start rows, not their stops. It runs
// under the pod's launch turn, and, for a claim's launch, inside the launching machine's decision,
// so it reads each claim from its machine's published view, never from Machine.Claim, which waits
// out a decision that may wait on this very launch turn, as roundPodEndsAtLaunch reads them; the
// launching claim's own machine is in this decision and keeps nothing. A read of the store that
// fails is the launch's error, which fails the launch before anything of the pod is touched.
//
// A launch's own replacement over a read that found work or could not be made has the daemon record
// it after this reading (recordLaunchTakes), and that record reads the store's stopped rows again
// in its own transaction, so a stop that commits after this reading and before the record still
// keeps the pod. A stop whose decision begins after the launch's last reading and whose write fails
// is read by neither: docs/kubernetes/pausing-a-project.md names that window.
func (s *supervision) pauseStopCovers(ctx context.Context, token claim.Token, issue, podUID string) (runtime.PauseStopAnswer, error) {
	machines, deciding := s.decidingSiblingWhilePaused(token, issue)
	if deciding {
		return runtime.PauseStopAnswer{Outcome: runtime.PauseStopKeepNow, Why: decidingWhilePausedKeeps(machines.deciding[issue].role)}, nil
	}
	stops, err := s.pauseStopPods(ctx, []string{issue}, machines.covers)
	if err != nil {
		return runtime.PauseStopAnswer{}, fmt.Errorf("read the stops of a project's pause that stopped a role of %s: %w", issue, err)
	}
	if !stops[issue].Covers(podUID) {
		return runtime.PauseStopAnswer{Outcome: runtime.PauseStopNone}, nil
	}
	view := launchDeclineView(issue, podUID, s.machinesGroup(issue))
	view.PauseStops = stops[issue]
	declined, stands, err := s.podDeclineStands(ctx, view, s.plan.clock.Now())
	if err != nil {
		return runtime.PauseStopAnswer{}, fmt.Errorf("read the decline of %s's pod %s: %w", issue, podUID, err)
	}
	if stands {
		return runtime.PauseStopAnswer{Outcome: runtime.PauseStopKeepNow, Why: declineKeepsLaunch(declined)}, nil
	}
	return runtime.PauseStopAnswer{Outcome: runtime.PauseStopReadEveryHead}, nil
}

// declineKeepsLaunch is why a launch keeps a pod a stop of a project's pause covers, with no read,
// while declined, the issue's decline of the pod, stands (pauseStopCovers): what the decline's last
// read found and when it began (pods.IdleDecline.Checked), and what ends the decline as a launch
// reads it (pods.IdleDecline.Stands over launchDeclineView), the retry time among it for a read
// that could not be made.
func declineKeepsLaunch(declined pods.IdleDecline) string {
	checked := declined.Checked().UTC()
	const ends = "a turn that a live claim of the issue started after then has ended, a claim's process is started again or the issue has another pod"
	if declined.Reason == pods.DeclineWorkspaceNoReader {
		return fmt.Sprintf("the issue's decline of the pod stands: no path could read its workspace at %s, and it is read again once %s",
			checked.Format(time.RFC3339), ends)
	}
	if declined.Reason == pods.DeclineWorkspaceUnread {
		return fmt.Sprintf("the issue's decline of the pod stands: the read of its disk at %s could not be made, and it is read again at %s, or once %s",
			checked.Format(time.RFC3339), checked.Add(pods.DeclineUnreadRetry).Format(time.RFC3339), ends)
	}
	return fmt.Sprintf("the issue's decline of the pod stands: the read of its disk at %s found work that origin lacks, and it is read again once %s",
		checked.Format(time.RFC3339), ends)
}

// launchSiblingKeeps is the launching claim of group, the claim of token, and why a sibling of it
// in group keeps the round's pod for the launch, "" where none does (roundPodEndsAtLaunch): a
// sibling that records a process in the pod, or one whose launch into the pod this hook kept the
// pod for and whose machine is in that decision. The first sibling that keeps the pod answers, in
// group's order.
func (s *supervision) launchSiblingKeeps(issue, round string, token claim.Token, group []supervise.Claim) (supervise.Claim, string) {
	var launching supervise.Claim
	for _, c := range group {
		m, held := s.supervisor.Machine(c.Token)
		switch {
		case c.Token == token:
			launching = c
		case inRoundPod(c, round):
			return launching, fmt.Sprintf("the claim %s records a process in the pod", roundClaimName(c.Role, c.Token))
		case held && m.Deciding() != nil && s.launchKept(issue, round, c.Token):
			return launching, fmt.Sprintf("the launch of the %s into the pod is in a decision", roundClaimName(c.Role, c.Token))
		}
	}
	return launching, ""
}

// launchReadAgain is roundPodEndsAtLaunch's reading of the round after the launcher's read of the
// pod's workspace, read, and before the replacement's record: the issue's claims read again from
// the store, by the rules its first reading took them by (noticeGroup, recordsRound,
// launchSiblingKeeps), and the project pause's holds and the stops of its pauses read again after
// them (clockWithHoldsNow), as the two last words read both after the read of their own
// (replacementDue, issueReplacementDue). It answers that group and clock, and why the launch keeps
// the pod, "" where it may replace it: no claim records the round any more; a sibling keeps the
// pod; the holds cannot be read, which is logged; something holds the pod at this reading
// (launchRoundPodEnds), a pause's stop made during the read, landed or owed, among it
// (podPauseHolds, owedStopHolds); or the read had to be the read of every head of the pod's disk,
// for a pod a hold stands over unused or a stop covers, and read is not that read's clean answer
// (allHeadsRefusal), as a hold or a stop that came during an ordinary read can make it. While a
// pause of the project is in force, a sibling whose machine is in a decision at this reading keeps
// the pod too, before the stops are read (decidingSiblingWhilePaused). Each reason says it was read
// after the read of the workspace. A read of the claims that fails is the launch's error, as the
// first one's is.
func (s *supervision) launchReadAgain(ctx context.Context, issue, round string, token claim.Token, read workspaceRead) ([]supervise.Claim, roundClock, string, error) {
	const after = "read again after the read of the pod's workspace: "
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		return nil, roundClock{}, "", fmt.Errorf("read the claims of the update round %s again after the read of its pod's workspace: %w", round, err)
	}
	group := s.noticeGroup(claimsOf(claims, issue))
	if !recordsRound(group, round) {
		return group, roundClock{}, after + "no claim of the issue records the round any more", nil
	}
	launching, why := s.launchSiblingKeeps(issue, round, token, group)
	if why != "" {
		return group, roundClock{}, after + why, nil
	}
	if machines, deciding := s.decidingSiblingWhilePaused(token, issue); deciding {
		return group, roundClock{}, after + decidingWhilePausedKeeps(machines.deciding[issue].role), nil
	}
	clock, err := s.clockWithHoldsNow(ctx, issue, group)
	if err != nil {
		s.log.Error("supervise: read the pods a project's pause holds again after the read of the pod's workspace; the launch keeps the pod of the update round over it",
			"issue", issue, "round", round, "claim", token, "error", err)
		return group, roundClock{}, after + "the holds of a project's pause cannot be read", nil
	}
	if ends, held := launchRoundPodEnds(group, launching, round, clock); !ends {
		return group, clock, after + held, nil
	}
	if err := allHeadsRefusal(issue, strings.TrimPrefix(round, supervise.PodRoundPrefix), clock, read); err != nil {
		return group, clock, after + err.Error(), nil
	}
	return group, clock, "", nil
}

// decidingSiblingWhilePaused is one reading of every supervised claim of issue, including retired
// claims, for a launch by token (claimStopViews, with token's claim left out of its deciding
// answer), and whether that reading keeps the pod for a sibling while a pause of the project is in
// force (decidingWhilePaused). The launching claim's own machine is in this launch's decision and
// is never read so, or no launch would replace the pod: that is why a launch reads the machines
// here, and not from a round clock, whose reading names the first claim of the issue in a decision
// whatever its token (roundClock.deciding). While no pause is in force a sibling's decision keeps
// nothing here, since a sibling's launch waits for this launch turn and reads the pod itself
// (launchSiblingKeeps says why it must not keep the pod).
func (s *supervision) decidingSiblingWhilePaused(token claim.Token, issue string) (claimStops, bool) {
	if issue == "" {
		return claimStops{}, false
	}
	machines := s.claimStopViews(issue, token)
	return machines, s.decidingWhilePaused(machines.deciding[issue])
}

// decidingWhilePaused is whether deciding, the first claim of an issue whose machine was in a
// decision at one reading of the issue's supervised machines (claimStopViews), keeps the issue's
// pod while a pause of the project is in force (decidingClaim.role names its role). It is the one
// statement of that check. A replacement by issue keeps the pod for any machine in a decision,
// paused or not (issuePodKept).
//
// A pause's stop of a claim is a decision of its machine that begins only while its pause is in
// force, and its stop is published, owed or recorded, only once the stop's write has answered; a
// write that fails leaves no row for any record to read. The machines are read before the pause:
// deciding before the call, and the pause in it. A pause's stop seen deciding began while its
// pause was in force, so a pause read after the machines finds it in force unless it ended since,
// the window docs/kubernetes/pausing-a-project.md names. In the other order, a pause that began
// between the two reads would read as no pause while a sibling's stop of it was already deciding,
// and the relabel, which reads the stops once, would never see that stop.
func (s *supervision) decidingWhilePaused(deciding decidingClaim) bool {
	return deciding.token != "" && s.pauseInForce()
}

// decidingWhilePausedKeeps is why a pod is kept for a claim of role whose machine is in a decision
// while a pause of the project is in force, a decision that can be the pause's stop of that claim:
// a launch's keep for a sibling of the launching claim (decidingSiblingWhilePaused), and the last
// word of a replacement through a process under the pod's launch turn (replacementDue).
func decidingWhilePausedKeeps(role claim.Role) string {
	return fmt.Sprintf("a project's pause is in force and the machine of the %s is in a decision, which can be the pause's stop of it, not yet published", role)
}

// pauseInForce is whether a pause of the project is in force, as every machine reads it
// (supervise.Deps.Paused), and false for a daemon that never pauses (nil).
func (s *supervision) pauseInForce() bool {
	paused := s.supervisor.deps.Paused
	if paused == nil {
		return false
	}
	_, inForce := paused()
	return inForce
}

// launchRoundPodEnds is the reading of roundPodEndsAtLaunch that the claims and the clock alone
// answer, over group, the claims of the issue with launching, the launching claim, among them. It
// is whether a launch into the pod of round replaces that pod, and, where it does not, why. The
// launch keeps the pod where something holds it (roundPodEnds), or where, before the bound, the
// launching claim holds the round's ask itself and has not answered it (holdsUnansweredAsk).
func launchRoundPodEnds(group []supervise.Claim, launching supervise.Claim, round string, clock roundClock) (bool, string) {
	if ends, held := roundPodEnds(group, round, clock); !ends {
		return false, held
	}
	if !clock.pastBound(group, round) && holdsUnansweredAsk(launching, round) {
		return false, "the launching claim holds the ask of the round and has not answered it"
	}
	return true, ""
}

// keepAtLaunch is the answer of roundPodEndsAtLaunch that keeps round's pod for token's launch, for
// the reason why: the keep is kept for the round (podUpdateLaunchReplaced) and logged.
func (s *supervision) keepAtLaunch(issue, round string, token claim.Token, why string) (bool, error) {
	s.launchRecord(issue, round, func(at *launchRound) { at.kept[token] = true })
	s.log.Info("supervise: a launch goes into the pod of an update round that keeps its pod",
		"issue", issue, "round", round, "claim", token, "reason", why)
	return false, nil
}

// bootReadingAtLaunch is a launch's reading of the pod of round, a round found open at the boot
// whose pod's drift no sweep has read, made by the issue (bootIssuePodDrift) as the boot's first
// sweep would make it, and whether the launch keeps the pod for it and why. A pod whose drift only
// drains and that no start waits on is kept, and the first sweep that reads it ends the round with
// no replacement (endRoundOverDrainingDrift); a pod whose drift, or the starts that wait for it
// (startsWaitingForPod, read at this launch, since no walk's read is at hand), cannot be read is
// kept, since nobody has read whether it drains. A pod with a kind that breaks, or that a start
// waits on, has the round's reasons written again (restateRoundReasons), with the marker where a
// reason breaks, before the first sweep too, so a launch that then replaces the pod leaves the
// round naming those reasons; the launch then goes on to the rule every launch into a round's pod
// reads. The reading is the round's first only once the first sweep has recorded the round
// (takeBootRound); before that sweep, the sweep reads the round again, and writes the same
// reasons.
func (s *supervision) bootReadingAtLaunch(ctx context.Context, issue string, group []supervise.Claim, round, podUID string) (bool, string) {
	reader, ok := s.runtime.(runtime.IssuePodDriftReader)
	if !ok {
		return true, "the round was open at the daemon's boot, and its pod's drift cannot be read at a launch"
	}
	waiting, err := s.startsWaitingForPod(ctx)
	if err != nil {
		return true, "the round was open at the daemon's boot, and the starts that wait for its pod cannot be read: " + err.Error()
	}
	reasons, err := s.bootIssuePodDrift(ctx, reader, issue, group, round, podUID, waiting[issue])
	switch {
	case err != nil:
		return true, "the round was open at the daemon's boot, and its pod's drift cannot be read: " + err.Error()
	case !reasons.OpensRound():
		return true, "the round was open at the daemon's boot over drift its pod's roles keep working under; the first sweep that reads it ends it with no replacement"
	}
	s.restateRoundReasons(issue, group, round, reasons)
	s.takeBootRound(round)
	return false, ""
}

// bootIssuePodDrift is the first reading since the boot of pod, the pod of round, made by the issue
// where no claim's process can be asked: the drift the runtime states of the pod
// (runtime.IssuePodDriftReader), with the drift the daemon decides itself, as the by-claim reading
// adds it (groupDrift): a reason for each start of waiting, the starts that wait for the pod, of a
// role or a slot the pod lacks (waitingStartDrift, of
// runtime.DriftRoles, which a start waits on), each judged by the one read of the issue's plan
// (readPodPlanRoles), a reason for each claim of the group whose role, by that read, is a review
// role that the pod lacks the recorded review commits of (reviewCommitsDrift), a pod made below the
// workspace-merged-heads entry whose record names a merged
// head (mergedHeadsDrift, of runtime.DriftMergedHeads, which breaks; a failed read is an error), and
// the repository the pod was built from read against the repository the issue's record holds now
// (repositoryReason, of runtime.DriftRepository, which breaks). The repository the pod was built
// from is the one the round recorded at its open (roundRepository), since a reading by the issue
// has no process in the pod to ask it of (podRepository). A round that recorded none, and a record
// that names the pod's repository, add no reason. Where nothing else breaks or is waited on by a
// start, a record that cannot be read is an error, as an unread drift is: nobody has read whether
// the issue left the pod's repository, so the reading decides nothing of the round
// (errBootRecordUnread). So is a plan whose read for a waiting start or a claim failed, where
// nothing else opens the round: nobody has read whether that start or claim waits on the pod
// (errBootPlanUnread). Where other reasons open it, the round goes on over them, and the failed read
// is logged, since the round's reasons are then written again without that role's.
func (s *supervision) bootIssuePodDrift(ctx context.Context, reader runtime.IssuePodDriftReader, issue string, group []supervise.Claim, round, pod string, waiting []record.WaitingStart) (runtime.DriftReasons, error) {
	roles := groupRoles(group)
	reasons, err := reader.IssuePodDrift(ctx, issue, pod, roles)
	if err != nil {
		return nil, err
	}
	slotReasons, err := s.planSlotsDrift(ctx, issue, pod)
	if err != nil {
		return nil, err
	}
	reasons = reasons.Union(slotReasons...)
	plans := s.readPodPlanRoles(ctx, issue, waiting, roles)
	reasons = reasons.Union(s.waitingStartDrift(issue, pod, waiting, plans)...)
	reasons = reasons.Union(reviewCommitsDrift(s.runtime, issue, pod, roles, plans)...)
	merged, err := s.mergedHeadsDrift(ctx, issue, pod)
	if err != nil {
		return nil, err
	}
	reasons = reasons.Union(merged...)
	built := roundRepository(group, round)
	recorded, read := s.recordedLeft(ctx, issue, built)
	if !read && !reasons.OpensRound() {
		return nil, errBootRecordUnread
	}
	if !recorded.IsZero() {
		reasons = reasons.Union(runtime.DriftReason{Kind: runtime.DriftRepository, Text: repositoryReason(built, recorded)})
	}
	if err := plans.err(); err != nil {
		if !reasons.OpensRound() {
			return nil, fmt.Errorf("%w: %w", errBootPlanUnread, err)
		}
		if ctx.Err() == nil {
			s.log.Warn("supervise: read by the issue the plan's role of a start that waits on this issue's pod or of a claim of the issue, for the first reading of an update round open at the daemon's boot; the round goes on over its other reasons, without those that role decides, and the next sweep reads the plan again",
				"issue", issue, "round", round, "error", err)
		}
	}
	return reasons, nil
}

// errBootRecordUnread is a boot reading's answer where the repository the issue's record holds
// cannot be read: a round found open at the boot is ended only over drift read to drain, and a
// repository the issue may have left would break the pod (runtime.DriftRepository).
var errBootRecordUnread = errors.New("the repository this issue's record holds cannot be read, so whether the issue has left the pod's repository is unknown")

// errBootPlanUnread is a boot reading's answer where the issue's plan's role of a start that waits
// on the pod, or of a claim of the issue, cannot be read (readPodPlanRoles): that start or claim may
// need the pod replaced, and a round found open at the boot is ended only over drift read to drain.
var errBootPlanUnread = errors.New("the plan's role of a start that waits on this issue's pod, or of a claim of the issue, cannot be read, so whether that start or claim waits on the pod is unknown")

// sweepEnded is whether round is the round of issue that the sweep has ended and a claim of the
// issue may still record (podUpdateEnded, keepEndedRound).
func (s *supervision) sweepEnded(issue, round string) bool {
	s.podUpdateEndedMu.Lock()
	defer s.podUpdateEndedMu.Unlock()
	return s.podUpdateEnded[issue] == round
}

// groupRoles is the role of each claim of group, in its order.
func groupRoles(group []supervise.Claim) []claim.Role {
	roles := make([]claim.Role, 0, len(group))
	for _, c := range group {
		roles = append(roles, c.Role)
	}
	return roles
}

// podClaimRoles is the role of each claim of group that records a process or a pod its launch waits
// on (podLocator), in its order: the claims the by-claim reading reads the pod for (groupDrift).
func podClaimRoles(group []supervise.Claim) []claim.Role {
	var roles []claim.Role
	for _, c := range group {
		if podLocator(c) != nil {
			roles = append(roles, c.Role)
		}
	}
	return roles
}

// launchRound is what the launches into one issue's pod decided of the update round open over that
// pod (roundPodEndsAtLaunch), as podUpdateLaunchReplaced keeps it for the issue: the round, the
// launch's replacement of its pod, nil where no launch replaced it, and each claim whose launch into
// the pod the hook kept the pod for.
//
// It keeps no reading of whom the end names: the end reads its group at the sweep
// (endRoundALaunchReplaced), as every end of a round does (lostClaims, workOnRoundPod).
type launchRound struct {
	round    string
	replaced *replacedLaunch
	kept     map[claim.Token]bool
}

// replacedLaunch is a launch's replacement of a round's pod as the round's own
// (roundPodEndsAtLaunch): what the launch read of the round's end, what the pod's launcher read of
// the workspace before it, and the replacement's record (recordRoundReplacement).
type replacedLaunch struct {
	ended  roundEnd
	read   workspaceRead
	record store.PodReplacement
}

// launchRecord runs write on the record podUpdateLaunchReplaced keeps of round for the issue, in
// place of a record of any other round, under the record's own mutex.
func (s *supervision) launchRecord(issue, round string, write func(*launchRound)) {
	s.podUpdateLaunchMu.Lock()
	defer s.podUpdateLaunchMu.Unlock()
	if s.podUpdateLaunchReplaced == nil {
		s.podUpdateLaunchReplaced = map[string]*launchRound{}
	}
	at := s.podUpdateLaunchReplaced[issue]
	if at == nil || at.round != round {
		at = &launchRound{round: round, kept: map[claim.Token]bool{}}
		s.podUpdateLaunchReplaced[issue] = at
	}
	write(at)
}

// replacedAtLaunch keeps that a launch replaced round's pod as the round's own replacement, launch
// (podUpdateLaunchReplaced).
func (s *supervision) replacedAtLaunch(issue, round string, launch replacedLaunch) {
	s.launchRecord(issue, round, func(at *launchRound) { at.replaced = &launch })
}

// launchKept is whether roundPodEndsAtLaunch kept round's pod for token's launch into it.
func (s *supervision) launchKept(issue, round string, token claim.Token) bool {
	s.podUpdateLaunchMu.Lock()
	defer s.podUpdateLaunchMu.Unlock()
	at := s.podUpdateLaunchReplaced[issue]
	return at != nil && at.round == round && at.kept[token]
}

// launchReplaced is the launch's replacement of round's pod as the round's own replacement, and
// whether a launch made one (podUpdateLaunchReplaced).
func (s *supervision) launchReplaced(issue, round string) (replacedLaunch, bool) {
	s.podUpdateLaunchMu.Lock()
	defer s.podUpdateLaunchMu.Unlock()
	at := s.podUpdateLaunchReplaced[issue]
	if at == nil || at.round != round || at.replaced == nil {
		return replacedLaunch{}, false
	}
	return *at.replaced, true
}

// launchBoundLineWritten keeps that the bound's line of a launch's replacement of round's pod is
// written (roundEnd.lineWritten), where podUpdateLaunchReplaced still holds that replacement: the
// walk's next end of the round, after a finish the store refused, writes it no second time.
func (s *supervision) launchBoundLineWritten(issue, round string) {
	s.podUpdateLaunchMu.Lock()
	defer s.podUpdateLaunchMu.Unlock()
	if at := s.podUpdateLaunchReplaced[issue]; at != nil && at.round == round && at.replaced != nil {
		at.replaced.ended.lineWritten = true
	}
}

// forgetLaunchRound drops what podUpdateLaunchReplaced keeps of round for the issue: the sweep has
// ended that round (endPodUpdates), and no launch is kept for it any more.
func (s *supervision) forgetLaunchRound(issue, round string) {
	s.podUpdateLaunchMu.Lock()
	defer s.podUpdateLaunchMu.Unlock()
	if at := s.podUpdateLaunchReplaced[issue]; at != nil && at.round == round {
		delete(s.podUpdateLaunchReplaced, issue)
	}
}

// forgetLaunchRounds drops what podUpdateLaunchReplaced keeps for each issue that has no claim in
// this sweep: every claim of the issue has retired, so no launch into its pod is left to keep the
// pod for, and no sweep is left to end its round as a launch's replacement. Without it such an
// entry would stay until a restart, since only the end of its round drops it otherwise
// (forgetLaunchRound). byIssue is the sweep's groups, which hold no retired claim.
func (s *supervision) forgetLaunchRounds(byIssue map[string][]supervise.Claim) {
	s.podUpdateLaunchMu.Lock()
	defer s.podUpdateLaunchMu.Unlock()
	for issue := range s.podUpdateLaunchReplaced {
		if len(byIssue[issue]) == 0 {
			delete(s.podUpdateLaunchReplaced, issue)
		}
	}
}

// endRoundALaunchReplaced ends round, whose pod a launch replaced as the round's own replacement
// (roundPodEndsAtLaunch, podUpdateLaunchReplaced), at the first sweep that reads that pod gone or
// another pod in its place (endRoundWhosePodWent). The launch made the replacement the sweep makes
// by issue (replaceIssuePodForRound), by the same rule, so the end is that replacement's
// (roundReplaced): the line of a replacement the round made, here at a launch (atLaunch), which
// names the members of the round that lostClaims names (unansweredMembers, read unmasked as
// noticeGroup reads them), and what the pod's launcher read of the workspace before the
// replacement (read); the bound's own line where the bound let the replacement through (ended,
// what the launch read under the pod's launch turn), written at the first end alone, since a store
// that refuses the finish has the walk end the round again at each sweep with the same reading
// (launchBoundLineWritten); and, where the read found work or failed, the architect's notice of
// what the replacement took, naming the same members (finishReplacement). Whom it names is read of
// each member as it stands at this sweep (lostClaims, workOnRoundPod), over earlierWork, the
// store's record of the disk of the round's pod as this end read it (roundPodHoldsEarlierWork).
// It is not podWentWithoutItsRound's end, which tells the issue that its pod went before its round
// was over: this round was over, and its own replacement took the pod. The in-memory record goes
// with the end (endPodUpdates), and the end comes once the notice is queued.
//
// The read and the record are kept in memory, and the record in the store too: a daemon that
// restarts between the launch and the sweep finishes the replacement from the store's record
// (finishStanding), as the round's own, from the read the launcher made before it, and names
// the members by the same rule, over the sets its machines read again off the stored claims
// (supervise's bootRegisteredPods).
func (s *supervision) endRoundALaunchReplaced(ctx context.Context, issue string, group []supervise.Claim, round string, launch replacedLaunch,
	earlierWork bool) {
	told := s.noticeGroup(group)
	lost := lostClaims(told, round, earlierWork)
	if _, err := s.roundReplaced(ctx, issue, round, strings.TrimPrefix(round, supervise.PodRoundPrefix), s.roundTerms(told, round), launch.ended,
		lost, lost, launch.read, told, earlierWork, launch.record, false); err != nil {
		s.launchBoundLineWritten(issue, round)
	}
}

// viewsRecordRound is whether a claim of the issue that has not retired records round, read from
// each machine's published claim (Machine.Published) alone: never from Machine.Claim, which waits
// out the decision in flight, and never from the store. roundPodEndsAtLaunch asks it under a pod's
// launch turn before it reads the store, and reads the store only where this answers yes.
func (s *supervision) viewsRecordRound(issue, round string) bool {
	for _, m := range s.supervisor.supervised() {
		c := m.Published()
		if c.Issue == issue && c.State != supervise.StateRetired && memberOf(c, round) {
			return true
		}
	}
	return false
}

// claimsOf is every claim of claims that is the issue's, in their order.
func claimsOf(claims []supervise.Claim, issue string) []supervise.Claim {
	var of []supervise.Claim
	for _, c := range claims {
		if c.Issue == issue {
			of = append(of, c)
		}
	}
	return of
}

// liveGroup is one read of the group as its claims' own machines hold them now, in the group's
// order, given twice: as the claims hold their answers (told, which noticeGroup gives alone), and
// masked (live, masked). A caller that decides from live and asks or reports from told reads both
// at one moment, and the mask is applied here and in liveGroupDeciding alone, so no caller pairs a
// claim with another claim's machine.
func (s *supervision) liveGroup(group []supervise.Claim) (told, live []supervise.Claim) {
	told, deciding := s.roundGroup(group)
	return told, masked(told, deciding)
}

// liveGroupDeciding is liveGroup with the claims of told whose machine was deciding something at
// the same read (deciding, roundGroup), for a round's own replacement, which names no such claim
// before the round's bound (replaceForRound).
func (s *supervision) liveGroupDeciding(group []supervise.Claim) (told, live, deciding []supervise.Claim) {
	told, at := s.roundGroup(group)
	for _, i := range at {
		deciding = append(deciding, told[i])
	}
	return told, masked(told, at), deciding
}

// noticeGroup is the group as its claims hold their answers: liveGroup's told alone, one fresh read
// of each claim's machine, unmasked. masked says which readers take this view and which take the
// masked one, and why.
func (s *supervision) noticeGroup(group []supervise.Claim) []supervise.Claim {
	read, _ := s.roundGroup(group)
	return read
}

// machinesGroup is the issue's claims as this daemon's machines publish them now, unmasked
// (noticeGroup), in the order of their tokens, as the store reads a group. It reads no store, so
// an end that a finish outside the round's own call decides (endTakenRounds) ends its round
// whatever the store answers: an end left undone for a failed read of the claims would leave the
// round open, and a later walk would read the pod as one that went before its round was over (the
// Legion reviewer's finding on podreplace.go:355 on #5285 at 18d81dad). The end goes to the
// members' machines alone (endPodUpdates), so a claim no machine of this daemon holds is one no end
// reaches either.
func (s *supervision) machinesGroup(issue string) []supervise.Claim {
	var group []supervise.Claim
	for _, m := range s.supervisor.supervised() {
		if view := m.View().Claim; view.Issue == issue {
			group = append(group, view)
		}
	}
	slices.SortFunc(group, func(a, b supervise.Claim) int { return strings.Compare(string(a.Token), string(b.Token)) })
	return s.noticeGroup(group)
}

// roundGroup is the claims of group as a round reads them now, less the ones no round weighs, and
// which of them a machine was deciding something for at that read (deciding, nil where none was).
// It is the one read the sweep's decision, its ask, the replacement's last word and the
// operator's notice are all built from, so no two of them can disagree about what a claim holds.
// The round asks each claim roundAsks keeps, and replaces the pod once each of them has answered
// (waitingClaims), no claim that a project's pause still keeps and that the round does not ask
// holds it (unansweredClaims, dispatch://INFRA-4109 R8), no turn runs and no claim with a process
// in the round's pod reports background work that runs or has sent no report since its last turn
// started (roundEnd.holding), or at the round's bound (pod_update_grace_minutes) whatever the
// roles answered and whatever runs, a suspension that holds excepted.
//
// What it reads is each machine's published view (Machine.View), never Machine.Claim: Claim
// waits out the decision in flight, and that decision can be a Sandbox relaunch that holds the
// machine for minutes. This runs for every drifted issue on every tick, so one relaunching claim
// would otherwise stall the pod-update walk behind it, and every later issue's round with it.
// The view is as fresh as the store for a claim a machine holds,
// but for the decision in flight, which publishes only once its write has answered (supervise's
// publishAnswered) and which the readers below weigh apart (deciding); the store's row stands for
// a claim no machine of this daemon holds.
//
// The activity report is the one part of a claim read from the store's row in group and not from
// the view. The activity route writes the store and posts nothing to the machine, and a machine
// holds the report only as it read it at its own boot (store.ClaimActivity's doc), so the view's
// report is as old as that boot. The five activity fields are copied from the row onto the view
// only where the row is of the view's own launch (Generation). A view of another launch — a
// relaunch made after the row was read, or one still in flight — is a process the row's report
// does not describe: its five fields are cleared, and the background hold (backgroundClaims)
// reads it as a claim with no report. The store clears the five columns at each launch
// (putClaim) and writes no report onto another launch than the one it names (PutClaimActivity),
// so this check is for a row and a view read at two moments, which the store cannot see.
//
// A retired claim is weighed by no round: it runs nothing in any pod.
//
// Each claim is read as its machine published it, its answer included, which is a fact about the
// claim. Where its machine was deciding something at the same read (Machine.Deciding, which
// waits on nothing either), its position in read is kept in deciding, for the two kinds of reader
// that weigh it: a decision to replace the pod, which reads the claims masked, and a round's own
// replacement, which names no such claim before the round's bound (replaceForRound).
// liveGroupDeciding alone pairs the read with either.
func (s *supervision) roundGroup(group []supervise.Claim) (read []supervise.Claim, deciding []int) {
	read = make([]supervise.Claim, 0, len(group))
	for _, c := range group {
		viewed, busy := c, false
		if m, ok := s.supervisor.Machine(c.Token); ok {
			viewed = m.View().Claim
			if viewed.Generation == c.Generation {
				viewed.ActivityAt, viewed.ActivityBackground = c.ActivityAt, c.ActivityBackground
				viewed.ActivityBackgroundSince, viewed.ActivityKinds = c.ActivityBackgroundSince, c.ActivityKinds
				viewed.ActivityNextReminderAt = c.ActivityNextReminderAt
			} else {
				viewed.ActivityAt, viewed.ActivityBackground = time.Time{}, false
				viewed.ActivityBackgroundSince, viewed.ActivityKinds = time.Time{}, nil
				viewed.ActivityNextReminderAt = time.Time{}
			}
			busy = m.Deciding() != nil
		}
		if viewed.State == supervise.StateRetired {
			continue
		}
		if busy {
			deciding = append(deciding, len(read))
		}
		read = append(read, viewed)
	}
	return read, deciding
}

// masked is roundGroup's read as a decision to replace the pod reads it: a claim whose machine
// was deciding something at the read (at a position deciding names) reads as not having answered.
// The view of such a claim is what its last decision left: a machine publishes a decision's claim
// only once that decision's write has answered (supervise's publishAnswered), so the decision in
// flight may be a turn starting that the view does not show yet, and a reader about to delete a disk
// before the round's bound masks it: the cost is one sweep, and the cost of the other way is a
// turn cut before the bound. Those readers are the walk's reading (readReplacement) and what it
// decides of a pod with no process in it (roundWithNoProcessInItsPod, roundPodEnds), and the
// replacement's read again before the pod's launch turn and its last word under it
// (replacePodForRound, replacementDue, issuePodKept). The launch hook may delete a disk and masks
// nothing (roundPodEndsAtLaunch says why).
//
// Every other reader takes the answer as the claim holds it (noticeGroup, or liveGroup's told):
// the round's post and its ask (unaskedClaims says why the ask), the operator's notices, the
// round's keep of its pod over what the read of the workspace before a replacement found, which
// stops nothing in the pod (roundKeeps, keepPodForRound), and the names on the lines and messages
// of a round's end. The mask is a decision
// the replacement makes, not a fact about a claim: the controller's notice, for one, marks each
// claim the round asks with whether it answered (record.UpdateWaiting.Answered), and a masked
// claim would read there as one that said nothing although it answered. The launch hook reads
// noticeGroup too, though it may delete a disk, for the reason its own doc gives. Before the
// round's bound, a round's own replacement names no claim whose machine was deciding at its read,
// and waits a sweep instead, since that decision may be the claim's answer, which the view does
// not show yet either (replaceForRound).
//
// Where no machine was deciding, masked is read itself, so no reader of either may write it;
// otherwise it is a copy.
func masked(read []supervise.Claim, deciding []int) []supervise.Claim {
	if deciding == nil {
		return read
	}
	live := slices.Clone(read)
	for _, i := range deciding {
		live[i].UpdateSignalledAt, live[i].UpdateHead = nil, ""
	}
	return live
}

// tellLateRound tells the controller of a round that has outlived its bound (roundBound) and
// still has not replaced its pod (tellUpdateStalled). It is the sweep's one writer of the
// late-round notice. It tells nothing before the bound: a round waiting on its roles is no stall,
// because the bound ends that wait by itself. Its callers are the readings that hold a round past
// its bound — a suspension that holds, no process in the round's pod, two pods at once, a pod the
// runtime cannot read (tellUnreadPod) — and the act of the replacement itself that holds it, a
// replacement the runtime refused, through a process or by issue, or one a member's machine that
// was deciding refused a sweep interval or more past the bound. why is the reason the notice
// gives, naming that reading and, for a suspension that holds, each agent held and its holder
// (stallReason). The issue is written nothing: there is no instruction for its roles here, and
// the controller, which can end what holds the round or ask the operator to, reads it in a
// notice.
//
// The bound runs from the round's opening and from nothing else, so one round is told at one
// moment whatever its roles did before it: an answer moves the round's end earlier and never its
// notice later. The one thing that moves it later is a project's pause's hold of the pod (clock,
// roundClock.roundBound), since the pause kept the roles from answering.
//
// The notice lists every claim of the group the round is posted to that has not failed
// (noticeClaims, postedClaims): each claim with a session, and each claim whose launch waits on
// the round's own pod. Each is listed with whether it answered (record.UpdateWaiting.Answered),
// read unmasked (noticeGroup): past the bound no answer holds the round, so the list says what
// each role said rather than whom the round waits for. The list names a claim the daemon
// suspended too, whether or not the round asks it and waits for it (roundAsks,
// roundClock.passesOver), and a claim whose launch waits on the round's pod, whose answer the
// round does not wait for (awaitsAnswer): the notice's reader reads every role of the pod, each
// with its state. It is never empty while the group holds such a claim, which the store requires
// of the notice (record.UpdateStalled). A group with no such claim is told nothing: there is no
// role to name. A round that group already records as told is told nothing again and read no
// further.
func (s *supervision) tellLateRound(ctx context.Context, issue string, group []supervise.Claim, round, pod, reasons string, why stallReason, clock roundClock) {
	if !s.lateRoundUntold(group, round, clock) {
		return
	}
	told := s.noticeGroup(group)
	waiting := waitingOf(round, noticeClaims(told, round))
	if len(waiting) == 0 {
		return
	}
	s.tellUpdateStalled(ctx, updateStall{
		issue: issue, round: round, pod: pod, reasons: reasons, group: told,
		waiting: waiting,
		reason:  why,
	})
}

// lateRoundUntold is whether the late-round notice of round may be sent now: its bound has come
// (roundClock.pastBound) and it is not told (roundTold). It reads the sweep's snapshot and the
// owed marks alone, so a writer that asks it before reading the machines reads none for a round
// before its bound or one told already (tellLateRound, tellPodlessRound).
func (s *supervision) lateRoundUntold(group []supervise.Claim, round string, clock roundClock) bool {
	return clock.pastBound(group, round) && !s.roundTold(group, round)
}

// podlessRound decides a round open over an issue whose claims record no pod at all. No locator
// is no evidence either way — every claim of the issue may be suspended (letGo clears the
// locator), or the one live claim may be minutes into a relaunch — so nothing is decided from the
// claims, and the runtime is asked about the round's own pod by the one thing left to ask it by:
// the issue, whose Sandbox that pod was (runtime.IssuePodReader).
//
// A Sandbox that holds another pod than the round's, or no pod, or no Sandbox at all, is the
// round's pod gone, whatever replaced or removed it — the release of a pod no live claim owns, the
// issue's stop, a pod replaced for a failure of its own while every role of it was suspended — and
// the round ends there as every gone pod's round ends, naming the members that lost work
// (endRoundOverAGonePod). That end is told of the round's own pod, the uid its id carries
// (supervise.PodRound), since that is the pod that is not there; what the Sandbox holds now is
// this reading's own line. Left open, the round would hold the next task of every member that
// answered it for as long as no claim runs, and neither an answer nor a replacement could end it
// then: the pod both of them are about is gone.
//
// The round's own pod is there with no role process in it. Where nothing holds that pod
// (roundPodEnds, read over the claims as their machines hold them now), the round ends by its
// replacement, which the runtime makes by issue after the sweep's walk (runtime.IssuePodReplacer,
// replaceIssuePodForRound): the pod is replaced before any launch goes into it, once the pod's
// launcher has read its workspace and found nothing
// that origin does not hold (readPodWorkspace, R7 of #5285). The replacement is
// reported for the walk to hand on
// (reconcileIssuePodUpdate). A launch that comes before the replacement reads the same rule as it
// runs and replaces the pod itself (roundPodEndsAtLaunch); the sweep then reads the pod gone, or
// another in its place, and ends the round as that replacement (endRoundALaunchReplaced).
//
// A pod something holds, no answer — a store that could not be read, or a runtime that runs no
// pods and implements no such read — and a runtime that replaces no pod by issue leave the round
// where it stands, waiting for a claim to record a pod again, and tell of it once the round's
// bound has come (tellPodlessRound). A pod a project's pause holds tells no late round
// (roundClock.held): the pause stopped every role of it on purpose, and the round waits for the
// hold to end. Where that pause has ended and a start waits on the pod, its hold is told once
// instead (tellPodlessPauseHeldWait).
//
// A claim whose launch waits on a pod records that pod for this reading (podLocator, groupPod),
// so an issue such a claim holds never comes here: neither its round's end nor its wait is read
// from the Sandbox, and a round over the pod that claim waits on is carried as any round over a
// pod a process runs in. Read here, the round would wait for a claim to record a pod again
// wherever the runtime replaces no pod by issue, and that claim's every launch is refused until
// the round replaces the pod.
func (s *supervision) podlessRound(ctx context.Context, issue string, group []supervise.Claim, round string, waiting []record.WaitingStart, clock roundClock) *podReplacement {
	if pods, ok := s.runtime.(runtime.IssuePodReader); ok {
		sandboxPod, read := pods.IssuePod(issue)
		if read && supervise.PodRound(sandboxPod) != round {
			s.log.Info("supervise: no claim of this issue records a pod, and the issue's Sandbox no longer holds the pod its update round was opened over",
				"issue", issue, "round", round, "sandboxPod", sandboxPod)
			s.endRoundOverAGonePod(ctx, issue, group, round, strings.TrimPrefix(round, supervise.PodRoundPrefix))
			return nil
		}
		if read {
			terms, decided := s.podlessBootReading(ctx, issue, group, round, sandboxPod, waiting, clock)
			if decided {
				return nil
			}
			_, live := s.liveGroup(group)
			if replace := s.replacementByIssue(issue, live, round, sandboxPod, cmp.Or(terms, s.roundTerms(group, round)), clock); replace != nil {
				return replace
			}
		}
	}
	if clock.held() {
		s.log.Info("supervise: no claim of this issue records a pod, and a project's pause holds it; its update round waits for the hold to end",
			"issue", issue, "round", round)
		s.tellPodlessPauseHeldWait(ctx, issue, group, waiting, clock.holds)
		return nil
	}
	s.log.Info("supervise: no claim of this issue records a pod; its update round waits for one to run again",
		"issue", issue, "round", round)
	s.tellPodlessRound(ctx, issue, group, round, clock)
	return nil
}

// podlessBootReading is the first reading since the boot of the pod of a round found open at the
// boot whose claims record no pod, made by the issue (bootIssuePodDrift) with the roles of the group
// and waiting, the roles whose start waits for the pod (dispatch://INFRA-4754 R1). It answers
// whether it decided the round this sweep, and otherwise the round's terms where it wrote them
// again. A pod whose drift only drains and that no start waits on ends the round with no
// replacement, as a round read by claim ends (endRoundOverDrainingDrift); a pod the read finds gone
// ends it as a gone pod's round (endRoundOverAGonePod); a read that fails decides nothing, and the
// next sweep reads again, since nobody has read whether the drift drains — past the round's bound
// the controller is told of it once, as of a pod the by-claim reading cannot read (tellUnreadPod,
// lateRoundUntold). A pod with a kind that breaks, or that a start waits on, has the round's
// reasons written again (restateRoundReasons), with the marker where a reason breaks, and those
// terms go to the replacement by issue this same sweep. A round this daemon opened, a round
// already read, a round that keeps its terms at the boot (keepsItsTermsAtBoot), and a runtime that
// cannot read by issue decide nothing here.
func (s *supervision) podlessBootReading(ctx context.Context, issue string, group []supervise.Claim, round, pod string, waiting []record.WaitingStart, clock roundClock) (string, bool) {
	reader, ok := s.runtime.(runtime.IssuePodDriftReader)
	if !ok || !s.bootRoundUnread(group, round) {
		return "", false
	}
	reasons, err := s.bootIssuePodDrift(ctx, reader, issue, group, round, pod, waiting)
	switch {
	case errors.Is(err, runtime.ErrPodGone):
		s.endRoundOverAGonePod(ctx, issue, group, round, pod)
		s.takeBootRound(round)
		return "", true
	case err != nil:
		if ctx.Err() != nil {
			return "", true
		}
		s.log.Error("supervise: read by the issue whether the pod of this update round, open at the daemon's boot, has drifted; nothing is decided of the round until a sweep reads it",
			"issue", issue, "round", round, "error", err)
		if s.lateRoundUntold(group, round, clock) {
			told := s.noticeGroup(group)
			s.tellUnreadPod(ctx, issue, told, round, pod, s.roundTerms(group, round), heldClaims(told, round, clock), clock)
		}
		return "", true
	}
	// The boot mark goes once this reading's end or restatement is recorded, as in the by-claim
	// reading, so a launch at any moment of it sees the mark or the end (roundPodEndsAtLaunch).
	if reasons.OpensRound() {
		terms := s.restateRoundReasons(issue, group, round, reasons)
		s.takeBootRound(round)
		return terms, false
	}
	s.endRoundOverDrainingDrift(issue, group, round, pod, reasons)
	s.takeBootRound(round)
	return "", true
}

// tellPodlessRound tells of a round whose issue records no pod at all, and
// whose own pod the runtime says is still there or cannot say of (podlessRound), once the round's
// bound has come (roundBound), the same clock as every other late-round notice (tellLateRound).
// Such a round reaches no replacement through a process: no drift can be read, and it waits for
// one of the issue's workers to run again. Past the bound it waits only where it cannot be ended:
// a suspension that holds (the operator's or the controller's) is over a claim of
// it, the runtime cannot say where its pod is, or the runtime replaces no pod by issue
// (runtime.IssuePodReplacer). Where the runtime says the round's own pod is there and replaces
// pods by issue, nothing but such a suspension or a pause's hold keeps that pod past the bound
// (roundPodEnds), and the replacement by issue ends the round instead. The notice names the
// reading of a claim that records no process in the round's pod. Where a hold is over an agent of
// the round (heldClaims) — a lone worker the operator or the controller suspended is the common
// shape, since a suspension lets the process go (letGo clears the locator) — only a resume can
// end the wait, and the notice names each suspension and who may lift it instead (podlessReason,
// tellUpdateStalled). No other path here would ever tell them: this round reaches no replacement
// decision.
//
// A round with no unanswered claim (unansweredClaims) and no agent a hold is over is told
// nothing, and that is the ordinary end of a phase rather than a hold: the workers answered, the
// daemon suspended each of them, and letGo took the last locator with the last process. A claim
// the daemon suspended before it answered does not change that: the round does not wait for it
// (roundAsks, dispatch://INFRA-4109 R1). A claim that a project's pause still keeps is the one
// exception (podHolds.owes): a round past its bound with it unanswered is told, whether or not the
// claim has a session (unansweredClaims). Nobody has to do anything about the ordinary end — the
// replacement by issue ends it, or, where the runtime makes none, a role of the issue that runs in
// a pod again ends it — so telling the controller only opens a finding ask over a round that needs
// no one.
//
// The sweep's snapshot decides first whether the bound has come and whether the round was told,
// so a round before its bound costs no read of the machines. The rest is tellLateRound's, with no
// pod to name.
func (s *supervision) tellPodlessRound(ctx context.Context, issue string, group []supervise.Claim, round string, clock roundClock) {
	if !s.lateRoundUntold(group, round, clock) {
		return
	}
	told := s.noticeGroup(group)
	held := heldClaims(told, round, clock)
	if len(held) == 0 && len(unansweredClaims(told, round, clock)) == 0 {
		return
	}
	s.tellLateRound(ctx, issue, group, round, "", s.roundTerms(group, round), reasonOver(held, podlessReason), clock)
}

// podlessReason is the reason the late-round notice gives for a round whose issue records no pod
// (tellPodlessRound): the wait for a claim of the issue to run again, or, given held agents, each
// hold and who may lift it (holdSentences).
func podlessReason(held []supervise.Claim) string {
	const noPod = boundPastReason + "No claim of this issue records a process in a pod. "
	if len(held) == 0 {
		return noPod + "The round waits for a claim of the issue to run again."
	}
	return noPod + holdSentences(held) + " The round waits for a resume of one of these agents."
}

// podWentWithoutItsRound is the round's pod gone before the round could finish: the message the
// issue's spec requires is written on the issue, naming what was lost, and the round ends.
// Nothing here can bring the work back, so the message is the whole of it. The work stays only
// where the issue's Sandbox still holds the kept volume that it held when the round opened, and the
// issue's next launch keeps that volume (roundKeptVolume). The issue's next pod mounts that volume,
// so the message says where the work is. An ephemeral disk went with the pod, and the work on it
// with it. A reset of a kept volume or a change of the disk's shape made a new Sandbox, which holds
// a new, empty volume, so the work is lost there too. So is a Sandbox that carries the reset mark,
// or whose disk shape is not the one the configuration now renders: the next launch deletes it,
// with its volume. On another project's issue, the pod of the operator's spawn of it, no message is
// written (plan.writeOnIssue), and the daemon's log lines are the whole of it.
//
// Three readings say the pod went. The claims recording a pod other than the round's own is one
// (reconcileIssuePodUpdate), whose end counts the claims it decided from; the runtime answering
// that the pod the claims record is not there is another; and, where no claim records a pod, the
// runtime answering that the issue's Sandbox holds another pod or none is the third
// (podlessRound). The last two end through endRoundOverAGonePod, whose end counts the machines'
// own unmasked view of the group (noticeGroup). Each reading comes here through the one rule for
// a round whose pod went (endRoundWhosePodWent). What was lost is read from the group this is
// given, so that group is the one the issue is told of and the one the round ends on.
//
// What was lost is the round's own question, which is why it is lostClaims and never
// unansweredClaims: the members of the round that neither answered nor left having answered, and
// whose work may be on the round's pod's disk (workOnRoundPod). A claim this issue holds that is
// in no round of its own — one an earlier sweep's end already took out of this round, or a role
// first started in the pod that replaced this round's own — was never in the pod whose disk went,
// and naming it would tell the issue it lost work that nobody wrote. The caller reads lost, the
// members to name, once (endRoundWhosePodWent), and this names those and no other.
func (s *supervision) podWentWithoutItsRound(ctx context.Context, issue string, group []supervise.Claim, round, pod string, lost []supervise.Claim) {
	reasons := s.roundTerms(group, round)
	kept := s.roundKeptVolume(issue, group, round)
	if kept {
		s.log.Warn("supervise: the pod of an open update round is gone; its disk is a kept volume, so what the roles that had not answered did not push is still on it",
			"issue", issue, "round", round, "pod", pod, "lost", namesOf(lost))
	} else {
		s.log.Warn(podWentLostLine,
			"issue", issue, "round", round, "pod", pod, "lost", namesOf(lost))
	}
	moved := s.roundMove(ctx, issue, roundRepository(group, round))
	written, err := s.plan.writeOnIssue(ctx, issue, record.MessagePost{Body: podWentMessage(issue, round, reasons, lost, kept, moved)})
	switch {
	case err != nil:
		s.log.Error("supervise: write on the issue that its pod went without its update round",
			"issue", issue, "round", round, "error", err)
	case !written:
		s.log.Info("supervise: nothing is written on the issue that its pod went without its update round: its issue is another project's, whose rows this daemon writes none of",
			"issue", issue, "round", round)
	}
	s.endPodUpdates(issue, group, round)
}

// endRoundWhosePodWent is the one rule for the end of a round whose pod went, whichever reading
// said it went: the claims recording another pod in its place (reconcileIssuePodUpdate), or the
// runtime's answer that the pod is not there (endRoundOverAGonePod). The ends are tried in this
// order, and the order is the rule:
//
//   - A launch into the round's pod replaced it as the round's own replacement: the round was
//     over by the rule for a pod with no role process in it, and the launch read that rule as it
//     ran and started its role in the pod in its place (roundPodEndsAtLaunch). That is the end
//     the round itself made, and it is ended as one, with its lines and its one message
//     (endRoundALaunchReplaced), not as a pod that went without its round. That end reads group
//     itself, unmasked (noticeGroup).
//   - Otherwise the pod went without the round, and a member of the round that had not answered
//     and whose work may be on the pod's disk (lostClaims) lost what it had not pushed, or, on a
//     kept volume, left it there: the issue is told so (podWentWithoutItsRound).
//   - Otherwise nothing is left to tell the issue, and the round ends (endPodUpdates). Where every
//     member of the round pushed its work before the pod went, the line is over alone. Where a
//     member had not answered but the work of no such member may be on the pod's disk, the line
//     is podWentNoWorkerLine, which names those members under ranNoWorkerInPod, since over may
//     say that every member answered.
//
// What was lost is read once, here, and counted exactly as the message counts it (lostClaims), so
// the message is written when, and only when, there is a role to name. Counted as the claims the
// replacement waits for (unansweredClaims), it would be written for a claim of the issue that is
// in no round at all — one an earlier sweep's end has already taken out of this round, or a role
// first started in the pod that replaced this one — naming either nobody or a worker that lost
// nothing. Whether the disk of the round's pod holds work from before the pod is read once here
// too (roundPodHoldsEarlierWork), for whichever end this is.
//
// The last two ends count group as the caller read it, and end the round on it. over is the line
// of the end where every member answered, which each caller words for the reading that found the
// pod gone, with the issue, the round and the pod.
func (s *supervision) endRoundWhosePodWent(ctx context.Context, issue string, group []supervise.Claim, round, pod, over string) {
	earlierWork := s.roundPodHoldsEarlierWork(ctx, issue, round)
	if launch, replaced := s.launchReplaced(issue, round); replaced {
		s.endRoundALaunchReplaced(ctx, issue, group, round, launch, earlierWork)
		return
	}
	if lost := lostClaims(group, round, earlierWork); len(lost) > 0 {
		s.podWentWithoutItsRound(ctx, issue, group, round, pod, lost)
		return
	}
	if unanswered := unansweredMembers(group, round); len(unanswered) > 0 {
		s.log.Info(podWentNoWorkerLine, "issue", issue, "round", round, "pod", pod, "ranNoWorkerInPod", namesOf(unanswered))
	} else {
		s.log.Info(over, "issue", issue, "round", round, "pod", pod)
	}
	s.endPodUpdates(issue, group, round)
}

// repositoryMove is what a message of a round says of the repository the round's pod was built
// from (podWentMessage, workspaceTakenMessage), as roundMove reads it. The zero value is
// no move: the record was read and holds that repository, or the round recorded none, and the
// message sends each role to origin. from and to together are a move: from is the repository the
// pod was built from, and to the one the record holds now. from alone is the round's repository
// where the record could not be read (unread).
type repositoryMove struct {
	from, to ghrepo.Repository
}

// unread is whether the message names the round's own repository because the issue's record
// could not be read (roundMove). Origin in the next pod is then unknown: a correction can have
// moved the record, so origin can hold none of the work the roles pushed.
func (m repositoryMove) unread() bool {
	return !m.from.IsZero() && m.to.IsZero()
}

// roundMove is the move a message of a round names: built, the repository the round's pod was
// built from, as the round recorded it at its open (roundRepository) or as the record of its
// replacement holds it (workspaceRead.origin), and the repository the issue's record holds when
// the message is written (recordedLeft). The record is read now and not taken from the round's
// reasons, which name it only on a round a correction opened, and as it stood at the round's
// open: a correction while the round ran moved the record on, whatever drift opened the round, and
// the issue's next pod is built from the record as it stands now. It is no move for a round that
// recorded no repository, whose pod named none, and for a round whose issue's record holds the
// pod's repository. A record that cannot be read is the round's own repository alone
// (repositoryMove.unread), never no move: a message that sent each role to origin would send it,
// after a correction, to a repository that holds none of its work.
func (s *supervision) roundMove(ctx context.Context, issue string, built ghrepo.Repository) repositoryMove {
	recorded, read := s.recordedLeft(ctx, issue, built)
	if !read {
		return repositoryMove{from: built}
	}
	if recorded.IsZero() {
		return repositoryMove{}
	}
	return repositoryMove{from: built, to: recorded}
}

// The lines of the end of a round whose pod went (endRoundWhosePodWent), each one statement, which
// the tests read by name:
//
//   - podWentOverLine is the end where every member answered, as the sweep that reads the claims
//     recording another pod in its place words it (reconcileIssuePodUpdate);
//   - podNotThereOverLine is the same end as the sweep that reads the pod gone from the runtime
//     words it (endRoundOverAGonePod);
//   - podWentNoWorkerLine is the end where a member had not answered, and no such member ran a
//     worker in that pod or has work on its disk: nothing was lost, although not every member
//     answered;
//   - podWentLostLine is the end where a member that had not answered lost what it had not pushed
//     on a disk that went with the pod (podWentWithoutItsRound), beside the message on the issue.
const (
	podWentOverLine     = "supervise: the pod this issue's update round was opened over is gone; the round is over"
	podNotThereOverLine = "supervise: the pod of this issue's update round is not there, and every claim of the round had answered; nothing was lost and the round is over"
	podWentNoWorkerLine = "supervise: the pod of this issue's update round is gone, and each member of the round that had not answered ran no worker in that pod; nothing was lost and the round is over"
	podWentLostLine     = "supervise: the pod of an open update round is gone; the roles that had not answered lost what they had not pushed"
)

// roundKeptVolume is whether the pod of the round that went had a kept volume that is still there
// and that the issue's next launch keeps, as the runtime answers it (runtime.IssueVolumeReader) for
// the time the round opened: a Sandbox made after that time holds a new volume, which holds nothing
// of the round's pod, and the next launch deletes a Sandbox that carries the reset mark or has
// another disk shape. Where no claim records when the round opened, or the runtime keeps no volume,
// the answer is false.
func (s *supervision) roundKeptVolume(issue string, group []supervise.Claim, round string) bool {
	volumes, ok := s.runtime.(runtime.IssueVolumeReader)
	if !ok {
		return false
	}
	opened := roundOpenedAt(group, round)
	if opened == nil {
		return false
	}
	return volumes.IssueKeepsVolume(issue, *opened)
}

// endRoundOverAGonePod ends the round the sweep has just read the pod of as gone. The report is
// decided from the parts of the round its claims hold: a claim the daemon started again in
// another pod keeps the part the dead pod left it (Claim.LeftPodRound, the round and the answer
// it left with), so no turn or answer of the process that replaced it changes the report.
//
// What was lost is the members of the round that neither answered it nor left it having
// answered, and whose work may be on the round's pod's disk (lostClaims), so a round every member
// of which pushed its work, or has no work on the pod's disk, lost nothing and is told to
// nobody: a message naming no role would say an issue lost work it did not lose. A claim of this
// issue that is in no round at all is a member of none, and is named by nothing here.
//
// Those answers are read from the machines as they stand rather than from the tick's snapshot,
// and unmasked (noticeGroup): an answer recorded is an answer whatever its machine is deciding
// now, and what this decides is a report of what is already gone, never the deletion of a disk —
// which is what the mask exists for (masked).
//
// A pod that is not there with no round open over it decides nothing, as a group whose claims
// record no pod and hold no round does: there is no round to end, the drift of a pod that is not
// there says nothing, and the next launch into the issue builds a pod from the configuration the
// runtime has now.
//
// A pod a launch replaced as its round's own replacement (roundPodEndsAtLaunch) is read gone here
// too, where no claim records the pod in its place yet or the runtime answers the claims' pod gone,
// and that round ends as the replacement the round made (endRoundALaunchReplaced), not as a pod
// that went without it.
//
// A round open over the gone pod ends by the one rule for a round whose pod went
// (endRoundWhosePodWent), counted unmasked as read above.
func (s *supervision) endRoundOverAGonePod(ctx context.Context, issue string, group []supervise.Claim, round, pod string) {
	if round == "" {
		s.log.Info("supervise: the pod this issue's claims record is not there, and no update round is open over it; nothing is decided of this issue",
			"issue", issue, "pod", pod)
		return
	}
	s.endRoundWhosePodWent(ctx, issue, s.noticeGroup(group), round, pod, podNotThereOverLine)
}

// podOpeningStep is what the opening step of an issue's pod round did (openPodUpdateUnderLimits):
// whether a project's pause held the pod, the reasons its post carried, whether that post was a
// new opening charged to the project's limits, and the limit that held the opening back, "" where
// none did, with the number legion.yaml sets it to (heldSet). An opening the pause or a limit held
// back posted nothing and carries no reasons.
type podOpeningStep struct {
	pauseHeld bool
	reasons   string
	opened    bool
	held      podUpdateLimit
	heldSet   int
}

// openPodUpdateUnderLimits is the opening step of the pod round of an issue whose claims record no
// round, the one both the sweep's walk (reconcileIssuePodUpdate) and the controller's request
// (postRequestedPodUpdate) take, over told, the issue's claims as they hold their answers now
// (noticeGroup), and pod, the pod those claims record. clock is the caller's now and what a pause
// did to the pod: the round's ask states its bound by that clock (askRound), and the opening is
// recorded at its now. repository is the repository pod was built from, as the caller read it
// (podDrift.repository, podBuiltFrom; the zero Repository where the pod named none), which the
// post carries for the round to record (openPodUpdate).
//
// Its first branch is the pause: no round opens over a pod a hold of a project's pause keeps
// (roundClock.held; a hold over an unused pod keeps none), whoever asks for it, so the step posts
// nothing and answers pauseHeld, which each caller words — the sweep in its log line, the
// controller's request as api.PodUpdatePauseHeld. Then, in this order, come a repost in flight,
// the limits and the opening.
//
// An opening of this daemon's own whose post no claim has recorded yet is posted again with the
// reasons it opened with, so every claim records one set of them whichever post reaches it
// first: the post that opened it may have gone to claims this read no longer asks, and a machine
// that records the round already takes nothing from it. The repost carries repository: the pod
// clones its repository once, at its creation, so a read of the same pod names the one the
// opening carried. No limit holds that post back and nothing more is charged for it: it is the
// same opening, holding the slot it was charged
// (podUpdateSweep.reposts). Any other round is an opening, which a limit of the project may hold
// back (podUpdateSweep.holds), and then nothing is posted. Otherwise it is posted with reasons,
// and charged to the sweep and to this daemon's record of its own openings
// (recordPodUpdateOpening) only where that post can reach a claim whose machine records the round
// (openPodUpdate): an opening no claim records holds no slot, and charged all the same it would
// hold one for ever.
func (s *supervision) openPodUpdateUnderLimits(ctx context.Context, sweep *podUpdateSweep, issue string,
	told []supervise.Claim, pod, reasons string, repository ghrepo.Repository, clock roundClock) podOpeningStep {
	if clock.held() {
		return podOpeningStep{pauseHeld: true}
	}
	round := supervise.PodRound(pod)
	if inFlight, again := sweep.reposts(issue, round); again {
		s.openPodUpdate(ctx, issue, told, pod, inFlight.reasons, repository, clock)
		return podOpeningStep{reasons: inFlight.reasons}
	}
	if limit, set, held := sweep.holds(issue); held {
		return podOpeningStep{held: limit, heldSet: set}
	}
	opened := s.openPodUpdate(ctx, issue, told, pod, reasons, repository, clock)
	if opened {
		s.recordPodUpdateOpening(sweep, issue, round, reasons, clock.now)
	}
	return podOpeningStep{reasons: reasons, opened: opened}
}

// openPodUpdate opens the round, or keeps it open, and asks each claim the round asks (roundAsks)
// once: one ask that reaches the claim's session, since an ask that reached none is asked again
// (askRound). Every claim with a session, and every claim whose launch waits on the round's own
// pod, is posted PodUpdateOpen at every tick while the round runs (postedClaims): the event is
// idempotent, and it is what records the round on the claim (supervise's openPodUpdate), with its
// reasons, the repository its pod was built from (repository, the zero Repository where the pod
// named none) and its clock fixed at the post that opens it.
//
// The ask is the sweep's own, enqueued on the reading that finds the round recorded (askRound).
// The post is asynchronous (supervisor.post), so the tick that opens a round asks nothing, and a
// later tick asks each claim whose record shows this round, no ask that reached it and no ask
// still queued for it, once its session is ready to take the ask. A claim that left the round's
// pod, a failed claim and a claim the round passes over are asked nothing (roundAsks,
// roundClock.passesOver).
//
// The ask reads the group the tick already read, as the claims hold it (noticeGroup; unaskedClaims
// says why never masked), and takes no machine's lock: the outbox's row takes the claim's lock
// when it publishes, and waits rather than block where a decision holds it (supervise's
// Machine.PublishUpdateAsk). So whether this tick's posts land before or after the ask changes
// nothing it decides.
//
// Every claim of the group with a session is posted the round (sessionClaims): an agent has run
// for it, and may hold unpushed work. So is a claim whose launch waits on the round's own pod,
// with a session or with none (postedClaims): it may be the one claim the round can be recorded
// on, and a round posted to nobody would be opened again at every sweep and carried at none, while
// that claim is refused at every try. Any other claim with no session runs no agent now and is
// posted nothing (sessionClaims says which claims those are). The round asks the claims roundAsks
// keeps and no other, and its wait set is the same claims (waitingClaims,
// dispatch://INFRA-4109 R2) less each claim whose launch waits on the round's own pod: such a
// claim runs no process that could answer, so the round waits on no answer of it (awaitsAnswer),
// and it says it is ready only once it runs a process, so the round never asks it either
// (askRound reads supervise.SaidReady). The replacement also waits for a claim that a project's
// pause still keeps and that the round does not ask (unansweredClaims, dispatch://INFRA-4109 R8).
// An agent a suspension that holds is over (the operator's or the controller's) holds the round
// until a resume lifts the hold, whatever the round's bound, which is this issue's own rule
// (readReplacement's waitsForResume), as long as the round's pod is there: a gone pod ends its
// round whatever the hold (roundWithNoProcessInItsPod). The late-round notice is what tells the
// controller of it, naming each holder (tellLateRound, tellPodlessRound, tellUpdateStalled). A
// failed claim and a claim the daemon suspended run no turn on the pod and are asked nothing, so
// the round does not wait for them (roundAsks, dispatch://INFRA-4109 R1). A claim that a
// project's pause still keeps is the one exception (podHolds.owes, roundClock.passesOver): the
// round waits for it and asks it once its agent is ready. A worker whose plugin has no
// ready_for_update op is asked like any other.
//
// It tells nobody. A round that waits on its roles is no stall: its bound ends the wait whatever
// they say, and the readings that hold a round past its bound are told where they are read.
//
// It reports whether a claim's machine records the round once this tick's post lands, which is
// what the project's limits charge an opening for (openPodUpdateUnderLimits). Those are the
// claims noticeClaims keeps rather than every claim the round is posted to: a failed claim is
// posted like any other and its machine ignores the event (supervise's table), so a round whose
// claims with a session have all failed is recorded by no claim at all. A claim the daemon
// suspended records the round although the round asks it nothing, so it counts, and so does a
// claim whose launch waits on the round's own pod, with a session or with none (noticeClaims). An
// issue with no claim that records the round holds no slot: charged an opening all the same, it
// would be read as an opening of this daemon's still in flight at every later sweep
// (podUpdateOpenings), hold that slot for ever, and leave every other drifted issue waiting until
// the daemon restarts.
func (s *supervision) openPodUpdate(ctx context.Context, issue string, group []supervise.Claim, pod, reasons string,
	repository ghrepo.Repository, clock roundClock) bool {
	round := supervise.PodRound(pod)
	posted := postedClaims(group, round)
	reached := len(noticeClaims(group, round)) > 0
	s.askRound(ctx, issue, group, round, pod, clock)
	for _, c := range posted {
		s.supervisor.post(c.Token, supervise.PodUpdateOpen{Claim: c.Token, Round: round, Reasons: reasons, Repository: repository})
	}
	return reached
}

// updateStall is one round that has outlived its bound, as it is told: the issue and round it is
// of, the pod it was opened over (none where no claim of the issue records one,
// tellPodlessRound), what the round was opened for, every claim the notice lists (noticeClaims)
// with whether it answered, the reason that names what holds the round (stallReason), and the
// group whose claims mark the round told. Nothing is written on the issue: a round held past its
// bound asks nothing of its workers that they have not already been asked, and the controller
// reads it in a notice (tellUpdateStalled).
//
// reasons is the one string the round records and the ask states (supervise.Claim.UpdateReasons),
// never a list: each reason carries ", " inside it already, so nothing here may cut one up
// (record.UpdateStalled).
type updateStall struct {
	issue   string
	round   string
	pod     string
	reasons string
	waiting []record.UpdateWaiting
	reason  stallReason
	group   []supervise.Claim
}

// stallReason is the reason a late-round notice gives, built when it is asked for. Only
// tellUpdateStalled asks it, and only for a round past its bound that no claim records as told,
// once for the notice row and its log line. So a round before its bound or one told already
// builds no sentence, whichever reading holds it.
type stallReason func() string

// fixedReason is the stallReason of a reading that is no hold — no process in the round's pod,
// two pods at once, a pod the runtime cannot read: why. A replacement the runtime refused words
// its own, naming the runtime's error (failedReplacementReason).
func fixedReason(why string) stallReason {
	return func() string { return why }
}

// reasonOver is the stallReason of a round with held, the agents a hold is over, worded by words
// (holdReason, podlessReason).
func reasonOver(held []supervise.Claim, words func(held []supervise.Claim) string) stallReason {
	return func() string { return words(held) }
}

// tellUpdateStalled tells the controller that a round is held past its bound (the update-stalled
// notice, record.UpdateStalledNotice), in a row of its own, whatever holds it: the operator's
// holds, which it asks the operator to lift, its own, and every reading that is no hold. The row
// names each hold and its holder (stallReason) and carries the round's account whole: the round,
// its pod and its reasons, and every claim the notice lists (noticeClaims) with its role, its
// state and whether it answered (record.UpdateStalled).
//
// One round is told once however many ticks find it open: the telling is marked on every claim
// of the round (UpdateToldAt), and a round already marked is told nothing more. The mark is
// written after the row is enqueued, so a row the store refuses is written again at the next
// tick rather than swallowed. A mark that no busy machine took is owed in memory until a later
// walk writes it (markUpdateTold), and the round counts as told meanwhile (roundTold).
//
// A round over the pod of a claim of another project's issue, which the operator's spawn makes,
// queues no notice: its row would be keyed by that issue, which only that project's daemon runs
// (plan.enqueue). Its line is then the whole of its telling, as the stall backstop's line
// is for a claim no owner can be told of (tellStallBackstopped), and says that the controller is
// told nothing; the round is marked told, so the line is written once rather than at every tick.
func (s *supervision) tellUpdateStalled(ctx context.Context, stall updateStall) {
	if s.roundTold(stall.group, stall.round) {
		return
	}
	reason := stall.reason()
	if s.plan.enqueue == nil {
		s.log.Warn("supervise: an update round is held past its bound, and this deployment has no workflow to tell the controller through",
			"issue", stall.issue, "round", stall.round, "reason", reason)
		return
	}
	written, err := s.plan.enqueue(ctx, stall.issue, record.ControllerNotice{
		Kind:   record.UpdateStalledNotice,
		Reason: reason,
		Update: &record.UpdateStalled{Round: stall.round, Pod: stall.pod, Reasons: stall.reasons, Waiting: stall.waiting},
	})
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: tell the controller that an update round is held past its bound; telling again at the next sweep",
				"issue", stall.issue, "round", stall.round, "error", err)
		}
		return
	}
	if written {
		s.log.Warn("supervise: an update round is held past its bound; the controller is told",
			"issue", stall.issue, "round", stall.round, "pod", stall.pod, "reason", reason, "waiting", stall.waiting)
	} else {
		s.log.Warn("supervise: an update round is held past its bound; its issue is another project's, whose rows this daemon writes none of, so the controller is told nothing and this line is the whole of the telling",
			"issue", stall.issue, "round", stall.round, "pod", stall.pod, "reason", reason, "waiting", stall.waiting)
	}
	s.markUpdateTold(ctx, stall.issue, stall.group, stall.round)
}

// markUpdateTold records on every claim of the round that this round was told, so no later tick
// tells it again. A claim whose machine the daemon no longer holds, or whose round has moved on,
// marks nothing (supervise's Machine.PodUpdateTold). Nor does a machine busy in a decision, and
// it is not waited for: a relaunch holds its lock through the runtime's resume for minutes, and
// the walk that tells a round decides every issue after it. Where no mark landed and a machine was
// busy, the mark is owed (podUpdateToldOwed): the round counts as told, and each later walk tries
// the mark again (markOwedTold). A mark that lands on one claim reads the round as told for every
// later walk (markedTold), so a busy machine beside it owes nothing; and where every mark failed
// for another reason, this call owes nothing, so a round not owed already is told again at the
// next tick.
func (s *supervision) markUpdateTold(ctx context.Context, issue string, group []supervise.Claim, round string) {
	landed, busy := false, false
	for _, c := range group {
		if c.UpdateRound != round {
			continue
		}
		m, ok := s.supervisor.Machine(c.Token)
		if !ok {
			continue
		}
		_, err := m.PodUpdateTold(ctx, round)
		switch {
		case err == nil:
			landed = true
		case errors.Is(err, supervise.ErrMachineBusy):
			busy = true
		case ctx.Err() == nil:
			s.log.Error("supervise: record that this claim's update round was told", "claim", c.Token, "round", round, "error", err)
		}
	}
	if busy && !landed {
		s.oweToldMark(issue, group, round)
	}
}

// owedTold is a round whose told mark is owed (podUpdateToldOwed): its issue, and its opening as
// its claims recorded it when its notice was queued (roundOpenedAt).
type owedTold struct {
	issue  string
	opened time.Time
}

// oweToldMark records round's told mark as owed, at the opening the group records for it. A round
// with no opening recorded is owed nothing, so it is told again rather than counted as told.
func (s *supervision) oweToldMark(issue string, group []supervise.Claim, round string) {
	opened := roundOpenedAt(group, round)
	if opened == nil {
		return
	}
	s.podUpdateToldMu.Lock()
	defer s.podUpdateToldMu.Unlock()
	if s.podUpdateToldOwed == nil {
		s.podUpdateToldOwed = map[string]owedTold{}
	}
	s.podUpdateToldOwed[round] = owedTold{issue: issue, opened: *opened}
}

// toldOwed is whether round's told mark is owed at the opening group records for it: a later
// round over the same pod opens later, and is told afresh.
func (s *supervision) toldOwed(group []supervise.Claim, round string) bool {
	opened := roundOpenedAt(group, round)
	if opened == nil {
		return false
	}
	s.podUpdateToldMu.Lock()
	defer s.podUpdateToldMu.Unlock()
	owed, ok := s.podUpdateToldOwed[round]
	return ok && owed.opened.Equal(*opened)
}

// markOwedTold tries again, at each walk, the told mark of each round whose mark is owed
// (podUpdateToldOwed), over the claims of its issue the walk read. It forgets the round once the
// walk's claims record the mark, or once no claim of its issue records the round at the opening it
// was told at: it ended, and nothing is left to mark. A mark that lands in this walk keeps the
// round owed until then, since the walk decides from claims it read before the mark.
func (s *supervision) markOwedTold(ctx context.Context, byIssue map[string][]supervise.Claim) {
	s.podUpdateToldMu.Lock()
	owed := maps.Clone(s.podUpdateToldOwed)
	s.podUpdateToldMu.Unlock()
	for round, told := range owed {
		if group := byIssue[told.issue]; s.toldOwed(group, round) && !markedTold(group, round) {
			s.markUpdateTold(ctx, told.issue, group, round)
			continue
		}
		s.podUpdateToldMu.Lock()
		if s.podUpdateToldOwed[round] == told {
			delete(s.podUpdateToldOwed, round)
		}
		s.podUpdateToldMu.Unlock()
	}
}

// askRound enqueues the round's ask for each claim the round asks that records this round and
// has no ask of it that reached a session (unaskedClaims): one record.UpdateAsk row per claim,
// each to the claim's own role on the issue, the architect's included, since every role whose
// process runs in the pod loses it when the round replaces the pod (dispatch://INFRA-2981 R1).
//
// The text is the round's own terms, as its claims recorded them: the reasons the round opened
// with (roundReasons), never the drift this tick read, and the moment the round ends at the
// latest, its recorded opening plus pod_update_grace_minutes (supervise.UpdateTask). So every
// role of one round reads one text, and the record an operator reads names the same reasons
// (dispatch://INFRA-2981 R9).
//
// It marks nothing. A claim is asked once an ask reached a session, and the outbox's row is what
// learns that: it publishes under the claim's own lock and marks the claim asked when the publish
// reached a session (outbox's updateAsk, supervise's Machine.PublishUpdateAsk). An ask whose role
// topic no live session held (notify.ErrNoHolder) marks nothing and is lost, not given, so the
// next sweep that finds the claim ready asks it again (dispatch://INFRA-4109 R4,
// dispatch://INFRA-4131 R4). The round waits for every claim it asks until its bound, and a claim
// marked over an ask it never read would hold the round, and every answered worker's next task,
// to that bound for an answer nobody asked it for. A mark made here, at the enqueue, could be
// neither taken back by the row it was made for nor kept from a row it was not made for: the row
// can run before the mark is written, and a second row of the round can run after it.
//
// So that one ask of a round is in flight per claim, a claim whose ask of this round still waits
// in the outbox is skipped (store's QueuedUpdateAsks, read by the claim each row is for): one
// indexed read for the issue, made only once some claim of the issue is to be asked. Each row
// names the claim it asks where that is not its role's own token (record.UpdateAsk.Claim,
// intake.NamedClaim), so the outbox asks that claim and no other claim of its role. Its row either
// reaches the session and marks the claim, or ends with nothing marked, and the sweep after that
// asks again. The cost of a ready
// claim whose session does not hold its topic is one row and one log line a sweep at most, for
// as long as that lasts: until the round's bound, or, while a suspension that holds (the
// operator's or the controller's) is over a claim of the round, which keeps the round open past
// its bound (readReplacement's waitsForResume), until a resume lifts it.
//
// Every row of the round goes in one enqueue, so the round's asks land together or not at all
// (workflowRuntime.enqueueOutbox). An enqueue that fails, or a read of the queued asks that
// fails, enqueues nothing, and the next tick asks again.
//
// A claim no machine of this daemon holds is asked nothing: its row would find no machine to
// publish under and end, so every tick would enqueue it again.
//
// A claim whose agent has not said it is ready (supervise.SaidReady) is asked at a later tick. Such
// a claim is queued, launching, registered but not ready, under a suspension that holds (the
// operator's or the controller's), or records an agent a project's pause stopped and still owes a
// launch, by the one exception (podHolds.owes; the round asks no other claim the daemon suspended:
// roundAsks, roundClock.passesOver). No live session of it holds the role's topic, so the publish
// would end at notify.ErrNoHolder at every sweep, and the machine refuses the ask of an agent the
// pause stopped before any publish (supervise's UpdateAskSuspended): a row and a log line a
// minute for a claim that may stay suspended until a resume lifts its hold or the pause's resume
// launches its agent. The first tick after the agent says it is ready asks it. A ready session
// claims its topic inside its first turn or at the first-turn bound (supervise.SaidReady), so an
// ask in that short window can still end at notify.ErrNoHolder, and the claim is then asked again
// at a later sweep, as above.
//
// The ask states the round's bound (roundClock.roundBound), read at the clock's now with the time
// a project's pause held the pod. A round no claim of group records the opening of has no bound
// to state, and its ask would state a wrong end, so the sweep logs an error and publishes
// nothing. The one write of a round on a claim records its opening in the same statement
// (supervise's openPodUpdate), so this is never expected.
//
// A deployment with no outbox (enqueue nil) publishes nothing. The round still runs: it records
// itself on the claims, and its roles can answer it all the same. Nor does a round over the pod of
// a claim of another project's issue, which the operator's spawn makes: its ask would be a row
// keyed by that issue, which only that project's daemon runs, so enqueue writes none. With no row
// queued, no Machine.PublishUpdateAsk marks the claim asked, so each tick reads the queued asks
// again, finds none, and logs at Debug that the ask is published to no role, writing nothing and
// no enqueue line.
//
// An ask-only pass reads its claims beside a full walk that may have ended the round since that
// read (roundOver): a round that is over is asked nothing, since its ask would name a round its
// claims have left.
//
// The ask's text promises a keep or a replacement from the round's terms (supervise.UpdateTask).
// A round found open at the boot whose pod's drift no walk has read yet (bootRoundUnread) has
// terms that reading can still mark as a drift that breaks the pod, so its ask promises no keep
// (supervise.UnreadUpdateTask). It is asked all the same, by the ask-only pass and by the walk
// while its issue is held, so a role is asked within its two minutes whether or not a walk reads
// the round first.
func (s *supervision) askRound(ctx context.Context, issue string, group []supervise.Claim, round, pod string, clock roundClock) {
	var asking []supervise.Claim
	for _, c := range unaskedClaims(group, round, clock) {
		if !supervise.SaidReady(c.State) {
			continue
		}
		if _, ok := s.supervisor.Machine(c.Token); !ok {
			continue
		}
		asking = append(asking, c)
	}
	if len(asking) == 0 {
		return
	}
	if s.plan.enqueue == nil {
		s.log.Debug("supervise: this deployment has no outbox, so the update round's ask is published to no role",
			"issue", issue, "round", round, "roles", namesOf(asking))
		return
	}
	bound := clock.roundBound(group, round)
	if bound == nil {
		s.log.Error("supervise: no claim of this update round records when the round opened, so its ask has no end to state; the ask is published to no role",
			"issue", issue, "round", round, "roles", namesOf(asking))
		return
	}
	queued, err := s.supervisor.store.QueuedUpdateAsks(ctx, issue, round)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the update round's asks still queued; asking again at the next sweep",
				"issue", issue, "round", round, "roles", namesOf(asking), "error", err)
		}
		return
	}
	asking = slices.DeleteFunc(asking, queued.Of)
	if len(asking) == 0 {
		return
	}
	if s.roundOver(issue, group, round) {
		return
	}
	// The mark is read before the terms: a boot reading writes the terms again, or ends the round,
	// before it takes the mark (takeBootRound), so a mark read as taken means the terms read after
	// it are the reading's, and a mark read as untaken asks with the text that promises no keep.
	unread := s.bootRoundUnread(group, round)
	terms := s.roundTerms(group, round)
	text := supervise.UpdateTask(round, terms, *bound)
	if unread {
		text = supervise.UnreadUpdateTask(round, terms, *bound)
	}
	rows := make([]record.OutboxPayload, len(asking))
	for i, c := range asking {
		rows[i] = record.UpdateAsk{Role: c.Role, Claim: intake.NamedClaim(c), Round: round, Pod: pod, Text: text}
	}
	written, err := s.plan.enqueue(ctx, issue, rows...)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: enqueue the update round's ask to its roles; asking again at the next sweep",
				"issue", issue, "round", round, "roles", namesOf(asking), "error", err)
		}
		return
	}
	if !written {
		s.log.Debug("supervise: the update round's ask is published to no role: its issue is another project's, whose rows this daemon writes none of",
			"issue", issue, "round", round, "roles", namesOf(asking))
		return
	}
	enqueued := time.Now().UTC()
	opened := roundOpenedAt(group, round)
	for _, c := range asking {
		s.log.Info("supervise: pod update ask enqueued",
			"issue", issue, "round", round, "pod", pod, "claim", c.Token, "role", c.Role, "session", c.Session,
			"enqueuedAt", enqueued, "roundOpenedAt", opened.UTC(), "lastReady", c.LastReady.UTC())
	}
}

// unaskedClaims is every claim the round asks at the clock's now (roundAsks) whose own record
// shows this round, no answer to it and no ask mark (supervise.Claim.UpdateTaskedAt): no ask of
// the round has reached its session yet (supervise's Machine.PublishUpdateAsk). A claim that has
// not recorded the round yet is asked at the tick after its post lands, so the ask and the round
// it names are one claim's record. A claim that left the round's pod and a claim the round passes
// over are asked nothing, because roundAsks leaves both out. A claim that a project's pause still
// keeps is in, by the one exception (podHolds.owes, roundClock.passesOver), and askRound asks it
// once its agent is ready, as it asks any claim.
//
// The answer it reads is the claim's own, never masked (masked): only the claim leaving the round
// clears its answer (supervise's clearUpdate, at the round's end, at another round's opening or at
// the claim's retirement), so a decision in flight has not withdrawn an answer the view shows. A
// claim can hold an answer and no ask mark: the deploy's reset (migration 20261113110610) clears
// the mark and keeps the answer. Read masked, such a claim would be asked again whenever its
// machine was deciding at the read.
func unaskedClaims(group []supervise.Claim, round string, clock roundClock) []supervise.Claim {
	var asking []supervise.Claim
	for _, c := range group {
		if roundAsks(c, round, clock) && c.UpdateRound == round && c.UpdateTaskedAt == nil && !answered(c, round) {
			asking = append(asking, c)
		}
	}
	return asking
}

// endPodUpdates ends round of the issue on every claim of the group that is one of its members
// (memberOf), and on no other. It is the one way the sweep ends a round: the round's own
// replacement (replacePodForRound, by issue replaceIssuePodForRound, or at a launch
// endRoundALaunchReplaced), its pod gone with another pod recorded in its place
// (reconcileIssuePodUpdate), its pod read gone (endRoundOverAGonePod), its pod gone with a
// member's work (podWentWithoutItsRound) and a round found open at the boot over drift that only
// drains (endRoundOverDrainingDrift) all end it here, and so does the round's keep of its pod for
// the work on its disk (keepPodForRound). A round ends where the pod it was opened over is gone —
// replaced by the round itself, replaced under it, or gone for a failure of its own — or where the
// round kept it, or, at the boot's first reading, where that pod's roles keep working under its
// drift, so the post carries nothing of that pod's fate (supervise.PodUpdateEnded). What the
// launches into the pod left of the round goes with it
// (forgetLaunchRound): no launch into that pod is left to keep it for, and no end is left to make.
//
// The end is kept as the issue's ended round (podUpdateEnded) in the same step that posts it. The
// post is asynchronous, and a member's machine in a relaunch takes it only once the relaunch is
// done, so the sweeps until then find the round on that member's claim. The kept end is what stops
// those sweeps from deciding the round again (reconcileIssuePodUpdate): an end made anywhere else
// would be made again at every sweep until each member took it.
//
// A claim of the group in another round is left in it. Read while a replacement settles, one
// group can hold the dead pod's round on one claim and the round over the pod that replaced it on
// another, and posted each claim's own round, the end of the one would end the other as well: a
// round whose workers have been given the steps of its update message (supervise.UpdateTask),
// over a pod that is still there.
func (s *supervision) endPodUpdates(issue string, group []supervise.Claim, round string) {
	s.forgetLaunchRound(issue, round)
	s.keepEndedRound(issue, round)
	for _, c := range group {
		if !memberOf(c, round) {
			continue
		}
		s.supervisor.post(c.Token, supervise.PodUpdateEnded{Claim: c.Token, Round: round})
	}
}

// keepEndedRound keeps round as the round of the issue the sweep has ended (podUpdateEnded), in
// place of whatever was kept for the issue before. One round is kept for each issue. A second end
// on the issue while a claim still records the first needs two rounds on one group and two
// machines in a relaunch at once, and then the first round is read again and ended once more, as
// a restart ends it.
func (s *supervision) keepEndedRound(issue, round string) {
	s.podUpdateEndedMu.Lock()
	defer s.podUpdateEndedMu.Unlock()
	if s.podUpdateEnded == nil {
		s.podUpdateEnded = map[string]string{}
	}
	s.podUpdateEnded[issue] = round
}

// endedRounds is the rounds the sweep has ended that a claim of their issue still records, by
// issue (podUpdateEnded), read once before the walk (beginPodUpdateSweep) and once for the
// controller's request (readPodUpdateSweep). byIssue is the reader's groups, so an issue with no
// live claim records no round. What is answered is a copy, so its reader reads it without this
// mutex.
//
// prune is whether an entry no claim of byIssue records goes from podUpdateEnded: every member's
// machine has taken the end, and nothing of the round is left to read as over. Only the walk
// prunes, and the entry goes at the first sweep whose claims record its round on no claim. For
// the controller's request the same rounds are answered and none is dropped. The request's claims
// are read inside the walk's turn, and can be newer than the claims the next walk read before it
// took that turn (beginPodUpdateSweep): an entry dropped because a relaunching member's machine
// took the end in between would be gone for that walk, whose older read still holds the round on
// that member's claim, and the walk would end the round again and write a second lost-work
// message on the issue (podWentWithoutItsRound).
func (s *supervision) endedRounds(byIssue map[string][]supervise.Claim, prune bool) map[string]string {
	s.podUpdateEndedMu.Lock()
	defer s.podUpdateEndedMu.Unlock()
	ended := make(map[string]string, len(s.podUpdateEnded))
	for issue, round := range s.podUpdateEnded {
		if recordsRound(byIssue[issue], round) {
			ended[issue] = round
		} else if prune {
			delete(s.podUpdateEnded, issue)
		}
	}
	return ended
}

// roundOver is whether round, a round of the issue, is over as group, the issue's claims, and the
// sweep's ends read it: no claim of group records it, or the sweep has ended it and a member's
// machine has not taken the end yet (keepEndedRound). A round's record of a replacement whose round
// is over holds nothing of the issue (finishStanding), and its round is ended no second time
// (endTakenRound, roundReplaced).
func (s *supervision) roundOver(issue string, group []supervise.Claim, round string) bool {
	if !recordsRound(group, round) {
		return true
	}
	s.podUpdateEndedMu.Lock()
	defer s.podUpdateEndedMu.Unlock()
	return s.podUpdateEnded[issue] == round
}

// podReading is what one sweep could read of the pod the group's claims record, and the one
// thing that says what the reasons beside it are worth (groupDrift). The three answers are
// decisions, not degrees of one: a pod that has drifted from nothing is still running and its
// round replaces it, a pod that cannot be read decides nothing at all, and a pod that is not
// there has taken its disk with it and ends the round open over it. No two of them may be read
// from the same empty list of reasons, which is why this is an answer of its own rather than a
// flag a caller may drop.
//
// podUnread is the zero value, so a reading nobody set decides nothing: of the three, it is the
// only one that is safe to be wrong about.
type podReading int

const (
	// podUnread is the runtime refusing the question: an error is never a statement that
	// something drifted, and a round must neither open nor end on one.
	podUnread podReading = iota
	// podRead is the pod being there and read, and only under it do the reasons beside this
	// reading mean anything: no reason at all is then a pod that has drifted from nothing.
	podRead
	// podGone is the pod the claims record not being there (runtime.ErrPodGone): it was replaced
	// where it stood for a failure of its own, or it is on its way out for an act that is not
	// this round's, and whatever was unpushed on its disk went with it.
	podGone
)

// podDrift is what one sweep read of the pod the group's claims record (groupDrift): why that
// pod has drifted and the reading that says what the reasons are worth. The two are one value
// because neither decides anything alone — no reason is a pod that drifted from nothing only
// under podRead — and a caller that took them as two results could hold the reasons of one
// round beside the reading of another.
type podDrift struct {
	// reasons is why the pod has drifted, each reason with its kind, in the claims' own order and
	// without repeats, empty for a pod that has drifted from nothing.
	reasons runtime.DriftReasons
	// repository is the repository the pod was built from, as the pod names it (repositoryDrift),
	// which the round this drift opens records whatever drift opened it
	// (supervise.Claim.UpdateRepository), and the zero Repository where nothing could say.
	repository ghrepo.Repository
	// reading is what could be read of the pod at all (podReading).
	reading podReading
	// recordUnread is whether the repository the issue's record holds could not be read
	// (recordedLeft), so reasons hold no repository reason though the issue may have left the
	// pod's repository. No round opens on that unknown, and a round found open at the boot is not
	// ended on it (reconcileIssuePodUpdate).
	recordUnread bool
	// plans is this sweep's one reading of the issue's plan for the roles on the pod
	// (readPodPlanRoles): whether it defines the role of each start that waits on the pod in the
	// slot of another name, and whether the role of each such start and of each claim on the pod is
	// a review role. Every reader of those waits in the sweep is handed it: the reasons here,
	// waitBegan, and the notices of a wait something holds back (waitingRoles). A read of it that
	// failed (podPlanRoles.err) is carried as recordUnread is: a round found open at the boot is not
	// ended on it, no decline is read against waits it could not date, and so no round over drift
	// that does not break opens on it (reconcileIssuePodUpdate).
	plans podPlanRoles
}

// groupDrift is why pod has drifted, the one pod the group's claims record (the walk reads a
// drift only where walkOwnsPod answers walkOwnsRecordedPod): the union of the runtime's PodDrift
// over every claim of the group that records a process or a pod its launch waits on (podLocator),
// each reason with its kind, in the claims' own order and without repeats
// (runtime.DriftReasons.Union), then a reason for each start of waiting, the starts that wait for
// the issue's pod, of a role or a slot that pod lacks
// (waitingStartDrift, a reason of runtime.DriftRoles), each judged by its slot where the issue's
// plan defines its role (readPodPlanRoles, runtime.JudgedRole, read once per issue in each sweep),
// a reason for each claim of the group that records a process or a pod its launch waits on whose
// role, by the claim's role and the plan in force, is a review role that the issue's live pod lacks
// the recorded review commits of (reviewCommitsDrift, of runtime.DriftRoles),
// a reason for a pod made below the workspace-merged-heads entry whose record names a merged head
// (mergedHeadsDrift, of runtime.DriftMergedHeads, which breaks; a failed read reads podUnread),
// and then the repository the pod was built from read against the repository the issue's record
// holds now (repositoryDrift, a reason of runtime.DriftRepository), with the reading that says
// what the reasons are worth (podReading). A claim's awaited pod is asked about as the pod of a
// process there is, read for the claim's own role: the runtime refused that claim's launch because
// the pod lacks the exchange identity a pod built now carries, drift PodDrift reports of the pod
// of a kind that breaks it (runtime.DriftExchangeIdentity), or because the pod was built before
// the issue's plan named the claim's role (runtime.AwaitsPodUpdate), which PodDrift reads for that
// role as a reason of runtime.DriftRoles, a kind that drains and that a start waits on. Either way
// the round opens over it, the second only where no decline of the pod holds that round back
// (podKeepStands), as for a start that waits on its row.
//
// It reads podUnread when the runtime could not be asked at all: an error is never a statement
// that something drifted, and a round must neither open nor end on one. A failed read of the plan's
// role of a waiting start or of a claim is not such an error: that start's wait in a slot of
// another name (podPlanRoles.judged) adds no reason of what the pod lacks of its slot or role, no
// wait of that role adds the reason of its recorded review commits, and such a start is dated by
// no reason (waitReasons,
// reviewCommitsDrift); the reading carries the failure (podDrift.plans), as an unread record is. So
// a round found open at the boot is not ended on it, and no round over drift that does not break
// opens at this sweep, since a decline may hold such a round back and the waits it is read against
// are not all dated (reconcileIssuePodUpdate); a round over drift that breaks opens as on any
// reading.
//
// The pod the claims record not being there is the one error of its own (runtime.ErrPodGone),
// and it reads podGone, which is a statement rather than a failure: nothing more can be read of
// that pod, and the round open over it is over with it (endRoundOverAGonePod). Read as a pod
// that has drifted from nothing, it would carry the round on over a pod that took its workers'
// unpushed work with it. Read as nothing at all, it would leave that round open over a pod that is
// not there. The caller is what logs it, because the caller is what decides it.
//
// The repository is asked once for the group, through the one helper every reader of the pod's
// repository asks it by (podRepository), because it is the pod's and not the claim's: every role
// of the issue runs in that one pod and works the one workspace its fetch cloned, so one
// correction opens one round rather than one per claim, and the idle rule's repository hold
// reads the pod through the same claim (podRepositoryDrifted). A runtime that answers nothing —
// one whose processes share no such place, a pod that clones no repository — and a group no
// claim of which records a process end the question there. A read that fails reads podUnread, as
// a failed drift read does: a round opened on it would record no repository for its whole life,
// since the open fixes its terms (supervise.Claim.UpdateRepository).
//
// The pod's repository goes with the drift whatever the record holds, so every round records the
// repository its pod was built from at its open, and not only a round a correction opened: a
// correction can land while a round that another drift opened runs, and each message of that
// round on the issue reads the record against that repository when it is written (roundMove's
// callers).
func (s *supervision) groupDrift(ctx context.Context, issue string, group []supervise.Claim, pod string, waiting []record.WaitingStart) podDrift {
	var reasons runtime.DriftReasons
	for _, c := range group {
		loc := podLocator(c)
		if loc == nil {
			continue
		}
		drift, err := s.runtime.PodDrift(ctx, runtime.Known{Claim: c.Token, Locator: loc})
		if errors.Is(err, runtime.ErrPodGone) {
			return podDrift{reading: podGone}
		}
		if err != nil {
			if ctx.Err() == nil {
				s.log.Error("supervise: read whether this issue's pod has drifted", "issue", issue, "claim", c.Token, "error", err)
			}
			return podDrift{reading: podUnread}
		}
		reasons = reasons.Union(drift...)
	}
	// The slots the issue's plan names are one question of the pod, which the sweep and the boot
	// readings ask by the issue once for its pod rather than once for each claim (planSlotsDrift,
	// runtime.PlanSlotsDrift): a pod built before an agent the plan names under a name no role has,
	// such as `implementer-2`, drifts on that slot, of the kind a start waits on (runtime.DriftRoles).
	// A read that fails reads the pod as unread, as any failed drift read does (an error is never a
	// statement that something drifted), and holds only this issue.
	slotReasons, err := s.planSlotsDrift(ctx, issue, pod)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read whether this issue's pod lacks a slot of its plan", "issue", issue, "error", err)
		}
		return podDrift{reading: podUnread}
	}
	reasons = reasons.Union(slotReasons...)
	claimRoles := podClaimRoles(group)
	plans := s.readPodPlanRoles(ctx, issue, waiting, claimRoles)
	if err := plans.err(); err != nil && ctx.Err() == nil {
		s.log.Warn("supervise: read the plan's role of a start that waits on this issue's pod or of a claim on it; this sweep reads no reason that role decides, opens no round over drift that does not break and ends no round found open at the boot, and the next sweep reads the plan again",
			"issue", issue, "error", err)
	}
	reasons = reasons.Union(s.waitingStartDrift(issue, pod, waiting, plans)...)
	reasons = reasons.Union(reviewCommitsDrift(s.runtime, issue, pod, claimRoles, plans)...)
	merged, err := s.mergedHeadsDrift(ctx, issue, pod)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the merged heads of this issue's record for its pod made below the workspace-merged-heads entry",
				"issue", issue, "pod", pod, "error", err)
		}
		return podDrift{reading: podUnread}
	}
	reasons = reasons.Union(merged...)
	repository, err := podRepository(ctx, s.runtime, slices.Values(group))
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the repository this issue's pod was built from", "issue", issue, "error", err)
		}
		return podDrift{reading: podUnread}
	}
	built, reason, read := s.repositoryDrift(ctx, issue, repository)
	if reason != "" {
		reasons = reasons.Union(runtime.DriftReason{Kind: runtime.DriftRepository, Text: reason})
	}
	return podDrift{reasons: reasons, repository: built, reading: podRead, recordUnread: !read, plans: plans}
}

// planSlotsDrift is the slots the issue's plan names that the pod podUID was built without
// (runtime.PlanSlotsDrift.PodSlotsDrift, asked by the issue and that pod's uid), the drift the
// by-claim reading (groupDrift) and the boot readings (bootIssuePodDrift) both add beside
// waitingStartDrift, so a round the plan's slot opens is read the same at a sweep and at a boot.
// podUID binds the answer to the pod the caller reads, so a replacement between the two reads adds
// nothing. A runtime that does not implement it adds nothing. A read that fails is returned, and
// the caller reads the pod as unread.
func (s *supervision) planSlotsDrift(ctx context.Context, issue, podUID string) (runtime.DriftReasons, error) {
	slots, ok := s.runtime.(runtime.PlanSlotsDrift)
	if !ok {
		return nil, nil
	}
	return slots.PodSlotsDrift(ctx, issue, podUID)
}

// startsWaitingForPod is, for each issue of the project, the starts that wait for the issue's pod:
// a start of a role the pod was built before the issue's plan named, or whose claim runs in a slot
// the pod was built without, each role once for each claim its starts name, in the order their
// rows were queued,
// each with when its wait began (record.Store.StartsWaitingForPodSince: a supervise start row
// whose awaits_pod_since is set, pods.StartWaitsForPodSQL, which the outbox's retry of the wait of
// roleWaitsForItsPod writes with the moment, by the daemon's clock,
// that the first try of the wait ended, and which a later try of it keeps). Such a start makes no
// claim, so no claim's role names it. The date is the row's alone, which a restart keeps and which
// a new row takes from no other (record's EnqueueStart), and not the row's created_at: that is
// Postgres's clock, and a start may begin to wait long after its row was queued. It is the one
// read the walk and a launch make of the starts that wait: the walk once for the project rather
// than once per issue (walkPodUpdates), and a launch's reading of a round found open at the boot
// at that launch (bootReadingAtLaunch).
func (s *supervision) startsWaitingForPod(ctx context.Context) (map[string][]record.WaitingStart, error) {
	return store.ReadOnly(ctx, s.supervisor.store.Pool(), "read the starts that wait for their issue's pod", func(ctx context.Context, tx pgx.Tx) (map[string][]record.WaitingStart, error) {
		return record.NewStore().StartsWaitingForPodSince(ctx, tx, s.cfg.Project)
	})
}

// waitingStartDrift is every reason the starts of waiting, the starts that wait for issue's pod
// (startsWaitingForPod), wait on pod (waitReasons), each of runtime.DriftRoles, the kind a start
// waits on. It is one of the reasons the daemon decides itself (repositoryDrift and
// mergedHeadsDrift are the others): such a start makes no claim, so no PodDrift of a claim reads
// the pod for its slot or its role (the runtime reads a pod against the roles it is read for,
// rolesDrift).
// Its kind drains, since every role the pod was built with keeps working in it, and opens a round
// at once (runtime.DriftReasons.OpensRound): the round asks each role to push first, and its read
// of the workspace keeps a pod that holds work that origin does not hold (roundKeeps). A start
// whose slot and role the pod holds, another pod or none, and a runtime with
// no pods add none: the start goes on at its row's next try. Each start is judged by plans, the
// reading's one reading of the issue's plan (readPodPlanRoles).
func (s *supervision) waitingStartDrift(issue, pod string, waiting []record.WaitingStart, plans podPlanRoles) runtime.DriftReasons {
	var reasons runtime.DriftReasons
	for _, start := range waiting {
		reasons = append(reasons, waitReasons(s.runtime, issue, pod, start, plans)...)
	}
	return reasons
}

// waitReasons is each reason start, a start of issue that waits (startsWaitingForPod), waits on
// pod, issue's pod, each of runtime.DriftRoles, from what the pod lacks of the start as plans, the
// reading's one reading of the issue's plan, judges it (startPodLack): one where the pod was built
// without the slot the start's claim runs in or the role the start is judged by (the role of its
// step, or its slot where the issue's plan defines that role, runtime.JudgedRole), whose text
// names what the pod lacks as the outbox names it (runtime.JudgedLack, runtime.PodLack.Names,
// waitingStartReason), so two starts of one role on different slots are two reasons rather than
// one the text dedupe folds. A role of the plan is judged by its actual slot alone, its own, a
// numbered own-role slot or a legacy or injected alias. A start in a slot of another name whose
// role's read failed adds no reason of the first kind (podPlanRoles.judged); a start in its role's
// own slot needs no read. After it comes one where the start's role is a review role on the issue
// (podPlanRoles.reviews: a role of type review the issue's plan defines) and
// the runtime still says the issue's live pod is pod and lacks the role-init that prepares its
// recorded review commits, with the runtime's one reason for it (reviewCommitsLack). A
// start of which the pod lacks nothing, its review commits among them, answers none. It is the one
// statement of why a start waits on its pod: the round opens over its reasons (waitingStartDrift),
// and the wait a decline is read against is dated from each start it gives a reason (waitBegan), so
// no round opens over a start whose wait goes undated.
func waitReasons(rt runtime.Runtime, issue, pod string, start record.WaitingStart, plans podPlanRoles) runtime.DriftReasons {
	lack := startPodLack(rt, issue, pod, start.Slot, start.Role, plans)
	var reasons runtime.DriftReasons
	if lack.Any() {
		judged, _ := plans.judged(start.Slot, start.Role)
		reasons = append(reasons, runtime.DriftReason{Kind: runtime.DriftRoles, Text: waitingStartReason(start.Slot, judged, start.Role, lack, pod)})
	}
	if reason, waits := reviewCommitsLack(rt, issue, pod, start.Role, plans); waits {
		reasons = append(reasons, reason)
	}
	return reasons
}

// reviewCommitsDrift is the reason of each of roles, the roles of claims that run in or wait on pod,
// issue's pod, that waits there for its recorded review commits (reviewCommitsLack), each reason
// once. The runtime's drift gives no such reason (sandbox's Runtime.PodDrift): the claim's role
// and the plan in force decide it, as they decide whether the claim's machine and the delivery
// gate hold its tasks (supervise's roleCommits, reviewRolePods.waits), and a slot's name or a
// launch's answer can disagree with both: a numbered agent's slot names no role, and a later
// version of the plan can make a role a review role after its launch.
func reviewCommitsDrift(rt runtime.Runtime, issue, pod string, roles []claim.Role, plans podPlanRoles) runtime.DriftReasons {
	var reasons runtime.DriftReasons
	for _, role := range roles {
		if reason, waits := reviewCommitsLack(rt, issue, pod, role, plans); waits {
			reasons = reasons.Union(reason)
		}
	}
	return reasons
}

// reviewCommitsLack is the one reason a start or a claim of role waits on pod, issue's pod, for its
// recorded review commits, and whether it waits so: role is a review role on the issue by plans
// (podPlanRoles.reviews), and the runtime still says the issue's live pod is pod and lacks the
// role-init that prepares those commits (runtime.IssuePodReviewCommits). A runtime with no issue
// pods holds no such wait.
func reviewCommitsLack(rt runtime.Runtime, issue, pod string, role claim.Role, plans podPlanRoles) (runtime.DriftReason, bool) {
	podReviews, ok := rt.(runtime.IssuePodReviewCommits)
	if !ok || !plans.reviews[role] {
		return runtime.DriftReason{}, false
	}
	live, reason, lacks := podReviews.PodLacksReviewCommits(issue, role)
	return reason, lacks && live == pod
}

// podPlanRoles is one reading, for one issue, of whether the plan in force of the issue defines
// each role that a start waiting on the issue's pod holds in a slot of another name
// (readPodPlanRoles), by which every reader of what that pod lacks judges such a wait (judged,
// runtime.JudgedRole), since a role of a plan has no launcher of its own in a pod and acts in the
// slot it runs in, and of whether the role of each start that waits on the pod, and of each claim
// the reading is asked for, is a review role on the issue (reviews). The walk reads it once for each
// issue at each sweep (groupDrift, bootIssuePodDrift) and hands it to every reader of that sweep
// (podDrift.plans), so no two of them judge one wait apart. The zero value is a reading that asked
// nothing.
type podPlanRoles struct {
	// planned is each role whose read answered, with its answer: true where the plan defines it,
	// false where it does not.
	planned map[claim.Role]bool
	// unread is each role whose read failed. A wait of such a role in a slot of another name is
	// judged by nothing in this reading, so it adds no reason of what the pod lacks of its slot or
	// role (judged), and no wait of such a role adds the reason of its recorded review commits
	// (reviews), so a wait of it in a slot of another name is dated by no reason (waitReasons,
	// waitBegan).
	unread map[claim.Role]bool
	// reviews is each role of a waiting start or of a claim the reading is asked for that reviews a
	// recorded head on the issue, by the definition the issue's plan in force gives it, else the
	// built-in definition (stepplan.Deployment.ReviewsRecordedHead), asked only where the
	// issue's live pod lacks the role-init that prepares that role's recorded review commits: such
	// a start or claim waits on that pod (reviewCommitsLack). A role whose read failed is not in it.
	reviews map[claim.Role]bool
	// errs is each failed read's error, in the order the roles were read.
	errs []error
}

// judged is the role a wait of a start that runs in slot on a step of role is judged by
// (runtime.JudgedRole: the slot where the plan defines role and slot names another role), and
// whether the reading holds an answer for it at all (read): false where the read of role failed.
// A wait named for its role, whose slot is its role or none, needs no read, so it is judged by
// role, read or not. A role the reading did not ask about is read as no role of the plan.
func (p podPlanRoles) judged(slot claim.Agent, role claim.Role) (judged claim.Role, read bool) {
	if !runtime.OtherSlot(slot, role) {
		return role, true
	}
	return runtime.JudgedRole(p.planned[role], slot, role), !p.unread[role]
}

// err is every read of the reading that failed, joined, and nil where each read answered: what a
// reading that decides something a missed wait could change checks before it decides it.
func (p podPlanRoles) err() error {
	return errors.Join(p.errs...)
}

// readPodPlanRoles reads the role of the plan in force of issue (s.planRole, the daemon's one reader
// of a role of a plan, so a nil read reads none: planRoleReader.of) at most once for each role,
// whatever it is read for, and derives every answer of the reading from that one row: whether the
// plan defines the role of a start of waiting that runs in the slot of another name
// (record.WaitingStart.Slot; a start named for its role needs no read, its slot being its role),
// and whether the role of a start of waiting, or each of claims, the roles of the claims the caller
// reads the pod for, is a review role on issue (the deployment's rule, config.Config.Deployment,
// with the plan's role of the name, stepplan.Deployment.ReviewsRecordedHead). The second is asked
// only where the runtime says the issue's live pod lacks the role-init that prepares that role's
// recorded review commits (runtime.IssuePodReviewCommits, a read of the informers alone): a pod
// that has it, and a runtime with no issue pods, give no review role a reason, so nothing is read
// for one.
func (s *supervision) readPodPlanRoles(ctx context.Context, issue string, waiting []record.WaitingStart, claims []claim.Role) podPlanRoles {
	plans := podPlanRoles{planned: map[claim.Role]bool{}, unread: map[claim.Role]bool{}, reviews: map[claim.Role]bool{}}
	podReviews, _ := s.runtime.(runtime.IssuePodReviewCommits)
	// deployment is Legion's roles as the settings give them (config.Config.Deployment), built at
	// the first role this reading judges, and once for the reading.
	var deployment *stepplan.Deployment
	read := func(role claim.Role, otherSlot bool) {
		if _, asked := plans.planned[role]; asked || plans.unread[role] {
			return
		}
		gap := false
		if podReviews != nil {
			_, _, gap = podReviews.PodLacksReviewCommits(issue, role)
		}
		if !otherSlot && !gap {
			return
		}
		row, found, err := s.planRole.of(ctx, issue, role)
		if err != nil {
			plans.unread[role] = true
			plans.errs = append(plans.errs, fmt.Errorf("read whether the plan of %s defines the role %s: %w", issue, role, err))
			return
		}
		plans.planned[role] = found
		if !gap {
			return
		}
		var planned *stepplan.PlanRole
		if found {
			defined := row.PlanRole()
			planned = &defined
		}
		if deployment == nil {
			d := s.cfg.Deployment()
			deployment = &d
		}
		plans.reviews[role] = deployment.ReviewsRecordedHead(role, planned)
	}
	for _, w := range waiting {
		read(w.Role, runtime.OtherSlot(w.Slot, w.Role))
	}
	for _, role := range claims {
		read(role, false)
	}
	return plans
}

// startPodLack is what the issue's live pod, still pod, lacks of a start or a claim that runs in
// slot on a step of role, as plans judges it (podPlanRoles.judged): the slot and the role the pod
// was built without (runtime.IssuePodRoles.PodLacks of the role the start is judged by, its slot
// where the issue's plan defines role and slot names another role, named as the outbox names it,
// runtime.JudgedLack). It is zero where the runtime does not read it, where there is no pod, where
// the runtime says the live pod is another than pod, or where plans could not read role for a slot
// of another name. It is the one rule of what a pod lacks of a start's slot and role. waitReasons
// reads it of a start, which opens the round and dates the wait (waitBegan), and waitBegan reads it
// of a claim; waitingRoles and
// awaitingPodClaims read it, which name the wait in a notice; and so does the idle release's notice
// (unownedPodWaiters). The walk's readers judge a start by the sweep's one reading of the plan
// (podDrift.plans); a claim, and a start the idle release names, are judged by the zero reading,
// by the role of the step. So one rule judges the waits that are dated and the waits that are
// named, but each reader calls it apart: where the pod is replaced between two calls, the waits
// one call dates and the waits another names can differ. The recorded review commits a review
// role's start or claim waits for are no part of it (reviewCommitsLack): waitReasons reads them
// beside it of a start, so they open the round and date its wait, reviewCommitsDrift of each claim
// on the pod, so they open the round, waitBegan of a claim, so they date its wait, and
// waitingRoles of a claim, so a notice names the wait (podWaiter.reviewCommits).
func startPodLack(rt any, issue, pod string, slot claim.Agent, role claim.Role, plans podPlanRoles) runtime.PodLack {
	if pod == "" {
		return runtime.PodLack{}
	}
	if podRoles, ok := rt.(runtime.IssuePodRoles); ok {
		if judged, read := plans.judged(slot, role); read {
			if live, names := podRoles.PodLacks(issue, slot, judged); live == pod {
				return runtime.JudgedLack(names, judged, role)
			}
		}
	}
	return runtime.PodLack{}
}

// waitBegan is the moment the oldest wait on pod, issue's pod, began: of each start of waiting,
// the starts of the issue that wait (startsWaitingForPod), that waits on pod (one waitReasons
// gives a reason, judged by plans: the pod lacks its slot or its role,
// startPodLack, or its review commits), the moment its row records (record.WaitingStart.Since), and
// of each claim of group that records no process and whose launch waits on pod
// (supervise.Claim.AwaitsPod) because the pod was built without its role or the slot its token
// names (startPodLack, supervise.Claim.Slot) or lacks the recorded review commits of its role, a review role
// on the issue by plans (podPlanRoles.reviews, runtime.IssuePodReviewCommits), the moment that
// wait began (AwaitsPodSince), and of each claim of group whose process runs in pod, whose role
// lacks those commits there and for which a delivery is held on pod (holds, reviewRolePods.held),
// the moment that claim's hold began: such a claim records no wait of its own, and what waits is
// the task or the message held for it. A claim whose delivery is held for those commits is named
// in a notice too (waitingRoles), and is dated: undated, a decline
// read before its wait began would hold back the round that ends it. Every date is the daemon's
// clock, as the decline the walk
// reads against it is (podKeepStands): the outbox's retry dates a start's wait (retryAt), and a
// claim's machine dates its own, publishing the pod its launch waits on and the date of that wait
// together (supervise.Machine.AwaitsPod). A start's date is its row's, which a restart keeps; a
// claim's wait is memory only, and a restart begins it again. A launch that waits on the pod for
// another cause, a pod with no exchange identity, dates nothing. Nor does it date a decline's hold
// (podKeepStands): the walk reads a decline only for a round that nothing but a wait on the pod
// opens. The zero time is the answer only where nothing waits on pod for such a cause, and then
// there is no wait to hold back. A start or claim whose role's read failed is dated by no reason
// that read decides: a start in a slot of another name is dated by no reason, and neither is dated
// by its recorded review commits
// (podPlanRoles.unread), so each caller decides nothing on a reading whose plans hold a failed read
// (podPlanRoles.err).
func waitBegan(rt runtime.Runtime, issue, pod string, group []supervise.Claim, waiting []record.WaitingStart, plans podPlanRoles, holds reviewHolds) time.Time {
	var oldest time.Time
	older := func(at time.Time) {
		if !at.IsZero() && (oldest.IsZero() || at.Before(oldest)) {
			oldest = at
		}
	}
	for _, start := range waiting {
		if len(waitReasons(rt, issue, pod, start, plans)) > 0 {
			older(start.Since)
		}
	}
	for _, c := range group {
		if c.Locator != nil {
			if _, waits := reviewCommitsLack(rt, issue, pod, c.Role, plans); waits && podOf(c.Locator) == pod {
				older(holds[c.Token])
			}
			continue
		}
		if podOf(c.AwaitsPod) != pod {
			continue
		}
		waits := startPodLack(rt, issue, pod, c.Slot(), c.Role, podPlanRoles{}).Any()
		if !waits {
			_, waits = reviewCommitsLack(rt, issue, pod, c.Role, plans)
		}
		if waits {
			older(c.AwaitsPodSince)
		}
	}
	return oldest
}

// waitingStartReason is the text of the reason waitingStartDrift adds to a round, as the round's
// ask states it to each role and as an operator reads it: the role whose start waits, the pod it
// waits for, and what the pod was built without (runtime.PodLack.Names), the slot of the start's
// claim where that is a name no role has (`implementer-2`), the role of its step, or both.
// judged is the role the pod is judged by (runtime.JudgedRole), which the text names as the
// start's; stepRole is the role of the start's step, by which the lack is named, as the outbox
// names it. A start of a role the issue's plan defines, in a slot of another name, is judged by
// its slot, and its lack, which runtime.JudgedLack gives as the slot's, reads as the slot of the
// claim's agent. Every other start is judged by its step's role, and passes that role as both.
func waitingStartReason(slot claim.Agent, judged, stepRole claim.Role, lack runtime.PodLack, pod string) string {
	return "start of " + string(judged) + " waits for pod " + pod + ", built without " + lack.Names(slot, stepRole)
}

// mergedHeadsDrift is the reason the daemon gives pod, the issue's pod, for a shim and a launcher
// that ignore a workspace read's merged heads: where the runtime still says the issue's live pod
// is pod and records a maker below the workspace-merged-heads entry, or none
// (runtime.IssuePodMergedHeads), and the issue's record names a merged head
// (store.Store.MergedHeads), one reason of runtime.DriftMergedHeads, which breaks. Such a pod's
// read counts a squash-merged pull request's final head as work that origin does not hold, so
// every read of it, the idle release's and a round's, keeps it for ever; a round over a kind that
// breaks replaces the pod whatever its read finds (roundKeeps), and the pod made in its place
// reads the heads. The heads are read only for a pod that lacks the entry, so a pod at or above
// it costs no store read. A runtime with no pods, another live pod or none, a pod at or above the
// entry and a record that names no merged head add none. A read of the heads that fails is
// returned, and the caller reads the pod as unread, as it reads any failed drift read.
func (s *supervision) mergedHeadsDrift(ctx context.Context, issue, pod string) (runtime.DriftReasons, error) {
	reader, ok := s.runtime.(runtime.IssuePodMergedHeads)
	if !ok || pod == "" {
		return nil, nil
	}
	if live, lacks := reader.PodLacksMergedHeads(issue); !lacks || live != pod {
		return nil, nil
	}
	heads, err := s.supervisor.store.MergedHeads(ctx, s.plan.project, issue)
	if err != nil || len(heads) == 0 {
		return nil, err
	}
	return runtime.DriftReasons{{Kind: runtime.DriftMergedHeads, Text: mergedHeadsReason(pod, len(heads))}}, nil
}

// mergedHeadsReason is the text of the reason mergedHeadsDrift adds to a round, as the round's ask
// states it to each role and as an operator reads it: the pod, the entry it was made below with
// that entry's number in this build, and how many merged heads the issue's record names.
func mergedHeadsReason(pod string, heads int) string {
	return fmt.Sprintf("pod %s was made before workspace-merged-heads (contract %d), and the issue's record names %d merged head(s)",
		pod, api.DaemonAPIWorkspaceMergedHeads(), heads)
}

// repositoryDrift is one of the reasons the runtime cannot state itself (waitingStartDrift and
// mergedHeadsDrift are the others): the pod was built from one repository,
// and the issue's record names another now, because Dispatch moved the issue and the daemon's
// record followed it (record.Store.CorrectIssueRepository). The pod clones its repository into the
// issue's workspace once, at its creation, and holds the gh directories and the token of that
// repository's owner for its whole life, so the issue works the repository it has left until the
// pod is replaced.
//
// The two names are read by the one rule the daemon decides whether an issue has left a
// repository by (repositories.left, ghrepo.Renames.Same): without regard to case, as GitHub
// compares names, and a configured rename's two names as one repository, so re-pointing an issue
// at the name a transfer moved its repository to replaces no pod.
//
// Nothing is a reason but two names that are both there and differ. A pod that answers no name
// and a name that is no repository add none here, and recordedLeft says where the record adds
// none: an unknown is never a statement that something drifted, which is the rule this sweep
// already reads an error by. It answers the pod's repository, parsed, beside the reason and with
// no reason too, so every round records its pod's repository as a value rather than as text
// (supervise.Claim.UpdateRepository), whatever drift opened it (groupDrift), and whether the
// record could be read (recordedLeft's read): a round found open at the boot is not ended where it
// could not (podDrift.recordUnread).
func (s *supervision) repositoryDrift(ctx context.Context, issue, pod string) (ghrepo.Repository, string, bool) {
	built := s.parsePodRepository(issue, pod)
	if built.IsZero() {
		return ghrepo.Repository{}, "", true
	}
	recorded, read := s.recordedLeft(ctx, issue, built)
	if recorded.IsZero() {
		return built, "", read
	}
	return built, repositoryReason(built, recorded), true
}

// parsePodRepository is pod, the repository the issue's pod names as the runtime answers it
// (podRepository), parsed: the zero Repository for a pod that names none, and for a name that is
// no repository, which it logs. Both readers of the repository a round records at its open parse
// it here (repositoryDrift for the walk, podBuiltFrom for the controller's request).
func (s *supervision) parsePodRepository(issue, pod string) ghrepo.Repository {
	if pod == "" {
		return ghrepo.Repository{}
	}
	built, err := ghrepo.Parse("the repository this issue's pod was built from", pod)
	if err != nil {
		s.log.Error("supervise: the repository this issue's pod names is no repository; the pod is read as built from none",
			"issue", issue, "error", err)
		return ghrepo.Repository{}
	}
	return built
}

// recordedLeft is the repository the issue's record holds now where the issue has left pod, the
// repository its pod was built from, read by repositories.left as repositoryDrift says, and the
// zero Repository wherever nothing says it has: no pod repository, a deployment with no workflow
// (plan.recordedRepository nil), an issue the record does not hold, a record that names the
// pod's repository, and a record that cannot be read or whose name is no repository, each of the
// last two logged. read is false for those last two alone, the record whose answer nobody has:
// the round's open adds no reason for it (repositoryDrift), as for every unknown, while a message
// of the round on the issue names the round's own repository for it rather than origin
// (roundMove), since origin in the next pod is the record's repository, which nothing read. Each
// reads it at its own moment.
func (s *supervision) recordedLeft(ctx context.Context, issue string, pod ghrepo.Repository) (left ghrepo.Repository, read bool) {
	if pod.IsZero() || s.plan.recordedRepository == nil {
		return ghrepo.Repository{}, true
	}
	recorded, err := s.plan.recordedRepository(ctx, issue)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read the repository this issue's record holds", "issue", issue, "pod", pod.String(), "error", err)
		}
		return ghrepo.Repository{}, false
	}
	if !s.plan.repositories.left(pod.String(), recorded) {
		return ghrepo.Repository{}, true
	}
	left, err = ghrepo.Parse("the repository this issue's record holds", recorded)
	if err != nil {
		s.log.Error("supervise: the repository this issue's record holds is no repository; it is read as unknown",
			"issue", issue, "pod", pod.String(), "error", err)
		return ghrepo.Repository{}, false
	}
	return left, true
}

// repositoryReason is the text of the reason repositoryDrift adds to a round, as the round's ask
// states it to each role and as an operator reads it: the repository the pod was built from, then
// the one the issue's record holds at the round's open. Its kind is runtime.DriftRepository, which
// breaks the pod (R3 of #3712, spec v8), so the round records it opening on runtime.BreakingDrift
// (runtime.DriftReasons.String): the pod clones the repository the issue has left and holds that
// repository's owner's gh directories and token for its whole life, so no role can move the work
// onto the corrected repository in it, and only a replacement does. A round over it replaces the
// pod whatever the read of the workspace finds (roundKeeps), no earlier keep holds it back, and
// the issue's architect is told what the replacement took
// (workspaceTakenMessage). Nothing reads it back: the round records the pod's repository as a
// field of its own (supervise.Claim.UpdateRepository).
func repositoryReason(pod, recorded ghrepo.Repository) string {
	return "repository " + pod.String() + ", now " + recorded.String()
}

// recordedRepositoryOf is the reader the plan takes (plan.recordedRepository), built
// on the workflow's own single-issue read: the repository the record names, and "" for an issue
// the record does not hold, which is every issue of a project the workflow has not admitted.
func recordedRepositoryOf(read func(ctx context.Context, key string) (*record.Issue, error)) func(context.Context, string) (string, error) {
	return func(ctx context.Context, issue string) (string, error) {
		recorded, err := read(ctx, issue)
		if err != nil || recorded == nil {
			return "", err
		}
		return recorded.Repo, nil
	}
}

// groupPod is the pod every claim of the group that records one runs in, or that a claim's launch
// waits on (podLocator), and whether they record two different pods, which is a replacement
// already in flight.
func groupPod(group []supervise.Claim) (string, bool) {
	pod := ""
	for _, c := range group {
		found := podOf(podLocator(c))
		if found == "" {
			continue
		}
		if pod != "" && pod != found {
			return "", true
		}
		pod = found
	}
	return pod, false
}

// podOf is the pod a locator names, and "" for a claim with no process and for a runtime whose
// processes are in no pod (a tmux pane).
func podOf(locator *runtime.Locator) string {
	if locator == nil || locator.Sandbox == nil {
		return ""
	}
	return locator.Sandbox.PodUID
}

// podLocator is where c stands in its issue's pod for a round: the process it records, or, where
// it records none, the live pod its launch waits on because that pod waits for its update round
// (supervise.Claim.AwaitsPod). Such a claim is refused at every try until the round replaces the
// pod, and it may be the issue's only claim, so a round read from the process alone would never
// open over that pod, and the claim would wait for ever.
func podLocator(c supervise.Claim) *runtime.Locator {
	if c.Locator != nil {
		return c.Locator
	}
	return c.AwaitsPod
}

// awaitsRoundPod is whether c records no process and its launch waits on round's own pod
// (podLocator). Such a claim has no process and no turn in that pod: the round is posted to it
// whether or not it has a session (postedClaims), asks it nothing, since it never said it is
// ready (askRound), and waits on no answer of it (awaitsAnswer, waitingClaims). The pod is replaced
// through it where no claim records a process there (podProcess). lostClaims says which such
// claims a gone pod, or that replacement, names on the issue as having lost work, and
// unwaitedOnThePod which ones a replacement's line names.
func awaitsRoundPod(c supervise.Claim, round string) bool {
	return c.Locator == nil && c.AwaitsPod != nil && supervise.PodRound(podOf(c.AwaitsPod)) == round
}

// inRoundPod is whether c records a process in the round's own pod: the pod podProcess ends the
// round through, and the only pod whose background work the round weighs (backgroundClaims). A
// claim the sweep relaunched while the round ran records the pod that replaced the round's own,
// which is no process in it (roundPodEndsAtLaunch).
func inRoundPod(c supervise.Claim, round string) bool {
	return c.Locator != nil && supervise.PodRound(podOf(c.Locator)) == round
}

// openPodRound is the pod round open over the group, and "" when none is. Every claim the sweep
// groups is live (podUpdateGroups drops the retired ones), so the round read here is one a
// claim of this issue is still in.
func openPodRound(group []supervise.Claim) string {
	for _, c := range group {
		if c.InPodRound() {
			return c.UpdateRound
		}
	}
	return ""
}

// podOwnership is how the walk owns the pod of an issue, or that it does not (walkOwnsPod): the
// one answer reconcileIssuePodUpdate switches on, naming each value in one case, and the one the
// fence of a start that waits on the pod reads (the outbox's podlessWaitNotice tells of the wait
// only where the walk owns no pod). The switch's default logs an answer it has no case for and
// decides nothing, so a value added here and to walkOwnsPod alone falls into no other case.
type podOwnership int

const (
	// walkOwnsNoPod: no claim records a pod, no round is open over one and no pause's hold keeps
	// one. The walk decides nothing and tells nothing of the pod; the fence of a start that waits
	// on it tells of the wait.
	walkOwnsNoPod podOwnership = iota
	// walkOwnsSplitPods: the claims record two pods, a replacement in flight (groupPod). The walk
	// logs the split and returns, and nobody is told until the claims' next try records one pod
	// again.
	walkOwnsSplitPods
	// walkOwnsRecordedPod: a claim records the pod, a process in it or the pod a launch waits on
	// (groupPod). The walk reads the pod's drift and decides its round.
	walkOwnsRecordedPod
	// walkOwnsPodlessRound: a round is open over a pod no claim records (openPodRound).
	// podlessRound ends the round, replaces the pod by issue, or tells of the late round or of
	// the pause's hold.
	walkOwnsPodlessRound
	// walkOwnsHeldPod: a pause's hold keeps a pod no claim records, and no round is open over it.
	// tellPodlessPauseHeldWait tells of a start that waits on the pod, and tells nothing while the
	// pause is open.
	walkOwnsHeldPod
)

// walkOwnsPod is how the walk owns the pod of the issue whose claims are group, as the walk groups
// them (podUpdateGroups), where held is whether a project's pause holds that pod by podHolds.held
// (the walk's roundClock.held; the start's fence reads it over store.Store.PausePodHoldOf), and
// the pod the claims record, "" for any ownership but walkOwnsRecordedPod. Where it owns the pod,
// reconcileIssuePodUpdate decides what becomes of a wait on the pod and is the one that tells the
// controller of it. It is the one statement of that rule, and the walk and the fence of a start
// that waits on its pod (the outbox's podlessWaitNotice) both read it, so that no wait is told
// twice and no notice of the fence names an end the walk does not make. Where more than one case
// holds, the first of these decides: two pods, a pod a claim records, a round open over a pod no
// claim records, the hold.
func walkOwnsPod(group []supervise.Claim, held bool) (podOwnership, string) {
	pod, split := groupPod(group)
	switch {
	case split:
		return walkOwnsSplitPods, ""
	case pod != "":
		return walkOwnsRecordedPod, pod
	case openPodRound(group) != "":
		return walkOwnsPodlessRound, ""
	case held:
		return walkOwnsHeldPod, ""
	}
	return walkOwnsNoPod, ""
}

// roundReasons is what the round was opened for, as its claims recorded it: the one string the
// round's ask states (record.UpdateStalled).
func roundReasons(group []supervise.Claim, round string) string {
	for _, c := range group {
		if c.UpdateRound == round && c.UpdateReasons != "" {
			return c.UpdateReasons
		}
	}
	return ""
}

// roundRepository is the repository the round's pod was built from, as its claims recorded it at
// the round's open (supervise.Claim.UpdateRepository), and the zero Repository for a round whose
// pod named none.
func roundRepository(group []supervise.Claim, round string) ghrepo.Repository {
	for _, c := range group {
		if c.UpdateRound == round && !c.UpdateRepository.IsZero() {
			return c.UpdateRepository
		}
	}
	return ghrepo.Repository{}
}

// roundOpenedAt is when the round opened, the earliest its claims record, and nil when no claim of
// the group is in it.
func roundOpenedAt(group []supervise.Claim, round string) *time.Time {
	var opened *time.Time
	for _, c := range group {
		if c.UpdateRound != round || c.UpdateOpenedAt == nil {
			continue
		}
		if opened == nil || c.UpdateOpenedAt.Before(*opened) {
			opened = c.UpdateOpenedAt
		}
	}
	return opened
}

// answered is whether c has answered this round: the round it records is this one, and it
// signalled in that round. It is the one statement of "answered this round", read by every place
// the round's answers are weighed — the claims it still waits on before its bound (waitingClaims,
// unansweredClaims), the claims the line of a bounded replacement names as having answered
// (answeredClaims) and the mark the late-round notice carries per claim (waitingOf). An answer
// a claim gave to another round says nothing of this one: the claim's recorded answer goes with
// the round that ends (clearUpdate), and a round that replaced another promises something else
// of the pod and the disk.
func answered(c supervise.Claim, round string) bool {
	return c.UpdateRound == round && c.UpdateSignalledAt != nil
}

// answeredClaims is every claim the round asks at the clock's now (roundAsks) that has answered
// it.
func answeredClaims(group []supervise.Claim, round string, clock roundClock) []supervise.Claim {
	var of []supervise.Claim
	for _, c := range group {
		if roundAsks(c, round, clock) && answered(c, round) {
			of = append(of, c)
		}
	}
	return of
}

// heldClaims is every agent the round asks (roundAsks) that a hold is over: a suspension of the
// operator's or the controller's, each of which holds against every rule
// (supervise's Claim.RuleHolds, SuspendSource.Holds), landed or held for the agent's turn to end;
// supervise's Claim.Holder says whose. It is the one wait of a round that outlasts the round's
// bound, because it is a decision a person or another agent made about that agent (the long-turn
// pod-update spec's rule R5 for the operator's): where a suspended claim is the pod's only role
// its process is gone and nothing else would hold the pod, and where another role still runs,
// nothing but this reading would hold it once the bound steps over the answers.
//
// A claim that left the round's pod (supervise's Claim.LeftPodRound) holds nothing of it: its
// process and its work are in another pod, and the round asks it nothing (roundAsks). The clock
// is the one roundAsks reads; no agent a hold is over is one the round passes over at any moment
// (roundClock.passesOver, supervise's Claim.PassedOverByRound).
func heldClaims(group []supervise.Claim, round string, clock roundClock) []supervise.Claim {
	var held []supervise.Claim
	for _, c := range group {
		if roundAsks(c, round, clock) && c.RuleHolds() {
			held = append(held, c)
		}
	}
	return held
}

// roundTold is whether this round was already told (tellUpdateStalled): a claim of the group
// records the mark (markedTold), or the mark is owed after a notice whose claims' machines were all
// busy (toldOwed).
func (s *supervision) roundTold(group []supervise.Claim, round string) bool {
	return markedTold(group, round) || s.toldOwed(group, round)
}

// markedTold is whether a claim of the group records this round told (UpdateToldAt).
func markedTold(group []supervise.Claim, round string) bool {
	return slices.ContainsFunc(group, func(c supervise.Claim) bool { return c.UpdateRound == round && c.UpdateToldAt != nil })
}

// sessionClaims is every claim of the group with a session: an agent has run for it, and may hold
// unpushed work. The round is posted to these claims, and to each claim whose launch waits on the
// round's own pod (postedClaims). The late-round notice lists the posted claims that have not
// failed (noticeClaims), and the replacement's line names the ones of these the round does not
// ask (notWaitedFor). The round asks and waits for a part of them (roundAsks). Every claim the
// sweep groups is live already (podUpdateGroups drops the retired ones).
//
// A claim with no session runs no agent now. No agent ran for it yet, or it forgot its session
// and its new agent has not registered, as a launch that forgot its role's lost session does
// (supervise's startFresh). A claim of the second kind had a worker, and that worker's unpushed
// work can be on the pod's disk. So what a pod took with it is not read from this set
// (lostClaims), and a claim that a project's pause still keeps holds the replacement with a
// session or with none (unansweredClaims).
func sessionClaims(group []supervise.Claim) []supervise.Claim {
	var sessions []supervise.Claim
	for _, c := range group {
		if c.Session != "" {
			sessions = append(sessions, c)
		}
	}
	return sessions
}

// postedClaims is every claim of the group the round is posted to (openPodUpdate): each claim with
// a session (sessionClaims), and each claim whose launch waits on this round's own pod
// (awaitsRoundPod), with a session or with none. Every claim the sweep groups is live already
// (podUpdateGroups drops the retired ones).
//
// A claim whose launch waits on the round's pod is the round's own way to that pod where no claim
// records a process in it (podProcess), and it may be the issue's only claim. A round is open only
// while a claim records it (openPodRound), so such a claim is posted the round whether or not it
// has a session: a round posted to nobody would be opened again at every sweep and carried at
// none, and that claim would be refused at every try. It records the round, and the round waits
// on no answer of it (awaitsAnswer). A claim with no session whose launch waits on another pod is
// posted nothing: it is no way to this round's pod, and no agent runs for it now.
func postedClaims(group []supervise.Claim, round string) []supervise.Claim {
	var posted []supervise.Claim
	for _, c := range group {
		if c.Session != "" || awaitsRoundPod(c, round) {
			posted = append(posted, c)
		}
	}
	return posted
}

// waitingClaims is whom the round waits for before its bound, the round's wait set: every claim of
// the group that the round asks at the clock's now and that has not answered this round
// (awaitsAnswer), in the group's order. The replacement waits for each of them, and the line of a
// replacement the bound made names each of them as not having answered, beside the claims the
// pause still keeps that the round does not ask (unansweredClaims). Before its bound the round
// reads its workspace only once none of them is left and no turn runs (readReplacement). It is
// deliberately the conservative of the round's two questions, because what it decides before the
// bound is the deletion of a disk. A claim the round has not reached yet — one whose recorded
// round is another, or none — has not answered it either, and it holds the pod until it does or
// the bound comes: the
// round asks it at the next tick, and a replacement made before that would end a turn of a worker
// the round asked nothing of.
//
// A claim that has left *this* round waits for nothing (supervise's Claim.LeftPodRound, which is
// the one statement of that rule, and which roundAsks asks rather than restates). The pod it was
// in is gone, the round asks it nothing more, and a replacement held for its answer would be held
// for an answer no process will give.
//
// A claim that left some earlier round is not that claim. It still records the round it left,
// this round's open has not reached it yet, and it holds this round's pod exactly as any claim
// the round has not reached does, which is why the predicate is asked about the round being
// decided rather than about the claim's own: read of the claim's own round, such a claim would
// hold the pod no longer, and its disk could be deleted with work on it the round had asked
// nobody for.
//
// A claim the round passes over waits for nothing either (roundAsks, roundClock.passesOver): any
// claim the daemon suspended but the one exception, a claim that a project's pause still keeps
// (podHolds.owes). It runs no process and no turn in the pod, and the round does not ask it. A
// replacement held for its answer would be held to the bound for an answer that nobody asked for
// (dispatch://INFRA-4109 R1). A claim the pause still keeps is not passed over: the pause, not the
// claim, kept it from a turn, and the work on the pod's disk is what the pause kept the pod for.
// The round asks it and waits for it once it has a session. With no session it is in neither of
// the round's sets, and the replacement waits for it all the same (unansweredClaims).
//
// A claim whose launch waits on this round's own pod waits for nothing either (awaitsRoundPod).
// It records no process, so it has no turn in that pod and can give no answer: no process of it
// has said it is ready, so the round never asks it (askRound), and each of its launches is
// refused until the round replaces the pod. A replacement held for its answer would wait out the
// round's bound for an answer nobody can give, and where it is the issue's only claim that wait
// is all the round would do. The round asks it (roundAsks), and its wait set leaves it out
// (awaitsAnswer).
//
// The round waits on no answer of a claim whose launch waits on this round's pod, and whether
// that claim lost work is the other question (lostClaims).
func waitingClaims(group []supervise.Claim, round string, clock roundClock) []supervise.Claim {
	var waiting []supervise.Claim
	for _, c := range group {
		if awaitsAnswer(c, round, clock) {
			waiting = append(waiting, c)
		}
	}
	return waiting
}

// unansweredClaims is every claim of the group that holds the round's replacement through a
// process for an answer before the round's bound, in the group's order and each named once: each
// claim the round waits for (awaitsAnswer), and each claim that a project's pause still keeps
// (podHolds.owes), the ones the round does not ask included. It is the one statement of what the
// round's end reads as unanswered (readRoundEnd, dispatch://INFRA-4109 R8). The walk's reading and
// the last word hold the replacement for these claims before the bound (roundEnd.holding), and the
// line of a replacement the bound made names them. A claim of the pause that the round does not
// ask does not stop the round's read of its workspace: it runs no process in the pod.
//
// The round asks no claim with no session (roundAsks). But a launch that forgot its role's lost
// session records no session until its new agent registers (supervise's startFresh), and the pause
// kept the pod for that role's work (decision 12 of dispatch://INFRA-3759). So such a claim holds
// the replacement while the pause still keeps it, as it holds the pod of a round with no process
// in it (roundPodEnds). The round's two sets do not change (R2): the round neither asks the claim
// nor counts it in waitingClaims.
func unansweredClaims(group []supervise.Claim, round string, clock roundClock) []supervise.Claim {
	var of []supervise.Claim
	for _, c := range group {
		if awaitsAnswer(c, round, clock) || clock.holds.owes(c, round) {
			of = append(of, c)
		}
	}
	return of
}

// awaitsAnswer is whether the round, read at the clock's now, waits for c's answer: the round asks
// c (roundAsks), c has not answered this round (answered), and c's launch does not wait on the
// round's own pod (awaitsRoundPod), since no process of such a claim can answer. It is the one
// per-claim statement of the round's wait set (waitingClaims), and the claims that hold the
// replacement for an answer read it too (unansweredClaims).
func awaitsAnswer(c supervise.Claim, round string, clock roundClock) bool {
	return roundAsks(c, round, clock) && !answered(c, round) && !awaitsRoundPod(c, round)
}

// roundAsks is whether the round, read at the clock's now, asks c and waits for its answer. It is
// the one predicate that both sets of the round read (dispatch://INFRA-4109 R2): the claims the
// sweep asks (unaskedClaims, askRound) and the claims the round waits for (waitingClaims),
// with the holds (heldClaims) and the answers a bounded replacement names
// (answeredClaims). So no claim is in the round's wait set and not asked. One claim the round asks
// is in no wait of it: a claim whose launch waits on the round's own pod (awaitsRoundPod), which
// runs no process that could answer, and which says it is ready only once it runs one, so the
// sweep never asks it either (awaitsAnswer). The replacement also waits for a claim that a
// project's pause still keeps and that the round does not ask, which is in neither set
// (unansweredClaims, dispatch://INFRA-4109 R8). Two predicates held BET-1182's pod until its bound
// on 2026-11-16: the replacement waited for every claim with a session that had not failed, and
// the sweep asked only a claim whose agent was ready. So a claim the daemon had suspended was
// waited for and never asked. The predicate takes the round's clock because one exception to R1
// is read from what a project's pause did to the pod (roundClock.passesOver).
//
// A claim the round asks is asked once its agent says it is ready (askRound reads
// supervise.SaidReady), and, but for a claim whose launch waits on the round's own pod, it is
// waited for until then. So a queued, launching or registered claim is in, and so is a claim that
// records another round or none: the round asks it at the tick after its post lands. A claim
// under a suspension that holds (the operator's or the controller's) is in, and so is a claim
// whose such suspension waits for its agent's turn to end: the round waits for a resume that
// lifts it, whatever its bound (heldClaims, dispatch://INFRA-2981 R5). A claim that a project's
// pause still keeps is in, by the one exception (podHolds.owes, roundClock.passesOver): the pause
// kept the pod for the work on its disk, and the round waits for its answer before the bound the
// hold moved.
//
// Five kinds of claim are out:
//
//   - A claim with no session runs no agent that an ask can reach (sessionClaims says which
//     claims those are). Where a project's pause still keeps such a claim, it holds the
//     replacement all the same, outside both sets (unansweredClaims).
//   - A retired claim runs nothing in any pod. The sweep drops retired claims before it groups
//     them (podUpdateGroups, roundGroup). The predicate leaves them out too, so it holds for
//     any group it is given.
//   - A failed claim's launches or prompts ran out, so it runs no process and no turn of it runs on
//     the pod. Its machine ignores the round's post, and only a retry of its agent brings that
//     agent back (supervise's onRetry and onAskedRetry rows), which the round does not make.
//     Holding the round for its answer held the pod, and every answered worker's next task with
//     it, for an answer it can never give: on the first contract-46 roll a planner that had failed
//     at contract 41 recorded no round at all, and held its issue's round open behind the three
//     workers that had answered. A retry starts it again, and it is asked like any other claim
//     from the next tick.
//   - A claim that left the round's pod (supervise's Claim.LeftPodRound) runs its process in
//     another pod. The ask names work that died with that pod, and no process the claim runs now
//     holds any of it.
//   - A claim the round passes over (roundClock.passesOver): one the daemon suspended, by the
//     daemon's own rule, by a root's exit, by an idle release, or by an unknown source
//     (supervise's Claim.PassedOverByRound), but not the one exception, a claim that a project's
//     pause still keeps (podHolds.owes). Such a claim runs no process and no turn in the pod
//     (dispatch://INFRA-4109 R1). An ask would reach no session. A wake or a resume would
//     override the reason the daemon stopped the claim: an idle-released pod is not woken to be
//     asked, because it holds no turn to interrupt (dispatch://INFRA-2981). The outbox's row
//     refuses the ask of such a claim too (supervise's Machine.PublishUpdateAsk), so a row queued
//     before the suspension publishes nothing. It refuses the ask of a claim the pause keeps as
//     well, since a publish to a role with no holder raises a role wake; the sweep asks that
//     claim only once its agent is ready, and a ready claim is no longer suspended.
//
// Work that a claim left out of the round left unpushed is on the pod's disk, which the read
// before every replacement reads (readPodWorkspace, R7 of #5285): over a drift
// the pod's roles can keep working under, a read that finds work that origin does not hold, or
// that cannot be made, keeps the pod (roundKeeps). The replacement's log line names each failed
// claim and each claim the round passed over that it did not wait for and that had not answered
// (notWaitedFor), and what the read found.
func roundAsks(c supervise.Claim, round string, clock roundClock) bool {
	return c.Session != "" && c.State != supervise.StateFailed && c.State != supervise.StateRetired &&
		!c.LeftPodRound(round) && !clock.passesOver(c, round)
}

// noticeClaims is every claim of the group the round is posted to (postedClaims) that has not
// failed: each claim with a session, and each claim whose launch waits on the round's own pod. It
// is wider than the claims the round asks (roundAsks), and it answers two questions that are not
// whom the round asks: the claims the late-round notice lists (tellLateRound), and whether any
// claim's machine records the round once its post lands (openPodUpdate). A claim the daemon
// suspended is in it. Its machine records the round in the suspended state (supervise's table),
// and the notice names it with its state, so the notice's reader reads every role of the pod and
// the notice is never empty while the round has a role (record.UpdateStalled). A claim whose
// launch waits on the round's pod is in it too, with a session or with none: its machine records
// the round it is posted (postedClaims). A failed claim is out: its machine ignores the round's
// post, so it records no round.
func noticeClaims(group []supervise.Claim, round string) []supervise.Claim {
	var of []supervise.Claim
	for _, c := range postedClaims(group, round) {
		if c.State != supervise.StateFailed {
			of = append(of, c)
		}
	}
	return of
}

// notWaitedFor is every claim of the group with a session that the round does not ask (roundAsks),
// that has neither answered the round nor left it, and whose work may be on the round's pod's disk
// (workOnRoundPod). It reads the one predicate of the round's two sets (dispatch://INFRA-4109 R2),
// so each claim it names is one the round neither asks nor waits for. Over a group a replacement
// reads, which holds no retired claim (roundGroup), each is a failed claim or a claim the round
// passes over at the clock's now (roundClock.passesOver). Neither runs a process in the pod, so
// what either left unpushed is on the pod's disk, and a replacement names each of them on its line
// (roundReplaced) and, where it is made over a read that found work or failed, in the architect's
// notice of what it took (notAskedToPush). A claim that answered pushed its work first, a claim
// that left the round's pod (supervise's Claim.LeftPodRound) has no work on this pod's disk, and
// neither has a claim of which workOnRoundPod says no, so none of them is named. A claim whose
// launch waits on the round's own pod is one the round asks, so it is not named here either: the
// line names it apart (unwaitedOnThePod), and the notice names it as lostWaitingClaims says. A
// claim with no session is not read here at all, so the replacement through a process names a
// claim the round passed over with no session nowhere, as one whose session was forgotten after an
// idle release suspended it: the ends that read lostClaims name it, and this one does not.
func notWaitedFor(group []supervise.Claim, round string, clock roundClock, earlierWork bool) []supervise.Claim {
	var of []supervise.Claim
	for _, c := range sessionClaims(group) {
		if notWaitedForClaim(c, round, clock, earlierWork) {
			of = append(of, c)
		}
	}
	return of
}

// notWaitedForClaim is notWaitedFor's reading of c, a claim with a session (sessionClaims): the
// round does not ask it (roundAsks), it has neither answered the round nor left it, and its work
// may be on the round's pod's disk (workOnRoundPod).
func notWaitedForClaim(c supervise.Claim, round string, clock roundClock, earlierWork bool) bool {
	return !roundAsks(c, round, clock) && !c.LeftPodRound(round) && !answered(c, round) && workOnRoundPod(c, round, earlierWork)
}

// memberOf is whether c is one of round's claims: the round it records is this one. A claim that
// leaves a round keeps the round it records (supervise's leftPodRoundAt), so membership survives
// the leaving and this one reading is the whole of it.
//
// A claim in no round and a claim in another round are members of this one in neither sense.
// Each of the two is why the report may not be read from "has not answered": a claim an earlier
// sweep's end already took out of the round (supervise's clearUpdate) and a role first started
// in the pod that replaced the round's own have both answered nothing, and neither of them was
// ever in the pod whose disk went.
func memberOf(c supervise.Claim, round string) bool {
	return c.UpdateRound == round
}

// withoutRound is group as the end of round leaves it: each claim that records round reads as in
// no round. The sweep reads a group so while an end it posted is on its way to a member's machine
// (podUpdateEnded, podUpdateSweep.asEnded): the walk decides the issue from it
// (reconcileIssuePodUpdate), and the project's open-round slots are counted over it
// (beginPodUpdateSweep). Only the round the claim records is cleared, because every reading of a
// round here goes through it (memberOf, answered, Claim.InPodRound, Claim.LeftPodRound), so a
// claim that records none is no member of any round for each of them. A group where no claim
// records round, and every group for no round, is answered as it is; any other is a copy, so the
// sweep's own group is not written.
func withoutRound(group []supervise.Claim, round string) []supervise.Claim {
	if round == "" || !recordsRound(group, round) {
		return group
	}
	ended := slices.Clone(group)
	for i := range ended {
		if memberOf(ended[i], round) {
			ended[i].UpdateRound = ""
		}
	}
	return ended
}

// lostClaims is what the round's pod took with it: each claim of the group that lostClaim reads as
// lost, in the group's order. Every end of the round names it: what a gone pod took
// (podWentWithoutItsRound, endRoundOverAGonePod) and what the replacement of a pod no role process
// ran in took: by issue, at a launch, or through a claim whose launch waits on the pod
// (replaceIssuePodForRound, endRoundALaunchReplaced, replacePodForRound). Of a replacement through
// a process in the pod, the message names the part of it whose launch waits on the pod
// (lostWaitingClaims). That is a different question from whom the replacement waits for
// (unansweredClaims): this one is about work that is already gone, and it is read from the
// round's own record of each member and from where its work may be (workOnRoundPod), rather than
// from where any claim's process is now.
//
// A member that answered pushed its work before the pod went and lost nothing, whether it
// answered in the round's own pod or had already answered when it left: leaving records no
// answer and withdraws none. One that never answered lost what it had not pushed where that work
// may be on the pod's disk, and nothing there otherwise. No turn and no answer of the process
// that replaced it changes either reading.
func lostClaims(group []supervise.Claim, round string, earlierWork bool) []supervise.Claim {
	var lost []supervise.Claim
	for _, c := range group {
		if lostClaim(c, round, earlierWork) {
			lost = append(lost, c)
		}
	}
	return lost
}

// lostClaim is lostClaims' reading of c: a member of the round that had not answered it
// (unansweredMember), and whose work may be on the round's own pod's disk (workOnRoundPod), with a
// session now or with none. Every end reads it of each member as the member stands at that end.
// Where no member is left to name, as where the sweep replaces the pod through a waiting claim
// with no session that is the issue's only claim and never ran there, the line names nobody, and
// the architect's notice, where the read before the replacement found work or failed, names no
// role (workspaceTakenMessage), and the end of a pod that went writes nothing on the issue
// (endRoundWhosePodWent).
func lostClaim(c supervise.Claim, round string, earlierWork bool) bool {
	return unansweredMember(c, round) && workOnRoundPod(c, round, earlierWork)
}

// unansweredMember is whether c is a member of the round (memberOf) that had not answered it
// (answered). lostClaim names such a member where its work may be on the round's pod's disk.
func unansweredMember(c supervise.Claim, round string) bool {
	return memberOf(c, round) && !answered(c, round)
}

// unansweredMembers is every claim of the group that unansweredMember reads as one, in the group's
// order, whatever workOnRoundPod says of it: what the end of a round whose pod went names on its
// line, under ranNoWorkerInPod, where lostClaims names nothing, since not every member answered
// (endRoundWhosePodWent).
func unansweredMembers(group []supervise.Claim, round string) []supervise.Claim {
	var unanswered []supervise.Claim
	for _, c := range group {
		if unansweredMember(c, round) {
			unanswered = append(unanswered, c)
		}
	}
	return unanswered
}

// workOnRoundPod is whether what c left unpushed may be on the disk of round's own pod, which is
// the one fact every end of the round names a member by. It is the one statement of that rule:
// every claim an end of the round names, on its line, in the architect's notice or on the issue,
// is one it holds of (lostClaim, notWaitedForClaim, unwaitedOnThePod). The read of the workspace
// before a replacement does not read it: every replacement reads (readPodWorkspace), whomever it
// names. earlierWork is whether the disk of round's pod holds work from before the pod, as the
// store marks it and the end read it (roundPodHoldsEarlierWork). It holds in three cases:
//
//   - c's set holds round's own pod (supervise.Claim.RegisteredPods, which the sweep reads off c's
//     machine, podUpdateGroups; each pod compared by its round, as awaitsRoundPod compares the
//     pod a launch waits on). Each pod in which an agent of c registered a session is in the set: a
//     worker of c ran there, and what it did not push was on that pod's disk. What c records at
//     the end says nothing of it: a claim refused for the pod with no session that started in the
//     pod in its place and registered there has a session and never ran in the round's pod, and
//     one that registered in the pod and lost its session, as a fresh start after a resume that
//     found no session does, has none and ran there.
//   - the disk of round's pod holds work from before the pod (earlierWork), and c has a session or
//     a pod in its set. That disk is a kept volume that an earlier pod of the issue mounted, which
//     holds the workspace that every role of the issue shares as that earlier pod left it; the
//     store marks such a pod (store.PodHoldsEarlierWork). So the work of any role an agent of which
//     had run can be on that pod's disk, whether or not an agent of it registered there, whatever
//     suspended it since and whatever it runs now: a role the daemon or the operator took over or
//     suspended, a woken role whose launch the wake pacing parks, a role whose own launch replaced
//     the pod, and a role that was suspended already when the earlier pod went, whose work was in
//     the shared workspace all the same. The store holds the record, so a daemon restart between
//     the write of the mark and the end keeps it. An end over such a pod may name a role whose
//     work the pod does not hold, which is the cost of reading the pod rather than each role
//     (dispatch://INFRA-4425/comment/566feff4-2b27-41f2-89a9-b1a333d97ecd,
//     dispatch://INFRA-4425/comment/65c8b607-a452-4d88-9bcd-624fd7ab8b27). A claim with no session
//     and an empty set never had an agent anywhere, as one refused for the pod with no session, so
//     no work of it can be on any disk, and it is not named. A project pause's stop keeps the pod,
//     so a pause alone puts no role's work on a later pod's disk.
//   - c's set is unknown (supervise.RegisteredPods.Unknown): a machine built over a stored claim
//     that shows a session it held, now or abandoned, cannot say where each earlier agent of c
//     registered (supervise's bootRegisteredPods). An end names every member that had not answered
//     whose set is unknown, whatever it records: the rule errs towards naming a role that lost
//     work, never towards hiding a loss.
//
// A claim of which none of the three holds ran no worker in the pod and has no work from before
// the pod on its disk: one that never ran an agent and is refused for the pod with no session,
// and one whose agents registered only in another pod, of a round whose pod's disk the store does
// not mark (roundPodHoldsEarlierWork).
func workOnRoundPod(c supervise.Claim, round string, earlierWork bool) bool {
	return c.RegisteredPods.Unknown || (earlierWork && (c.Session != "" || len(c.RegisteredPods.Pods) > 0)) ||
		slices.ContainsFunc(c.RegisteredPods.Pods, func(pod string) bool { return supervise.PodRound(pod) == round })
}

// roundPodHoldsEarlierWork is whether the disk of the pod of round, a round of issue, holds work
// from before the pod, as the store marks it (store.PodHoldsEarlierWork: a later pod of the issue's
// kept volume). Each end of the round reads it as it ends the round, and hands the answer to
// every reader of workOnRoundPod that end makes (replacePodForRound, replaceIssuePodForRound,
// endRoundWhosePodWent, endRecordedRound, endTakenRound). A read that fails must not hide a loss,
// so it answers true, as if the disk held such work, and the error is logged, unless the daemon's
// own stop cut the read short, which is no fault of the store's: the end then names every member
// with a session or a pod that had not answered, as an earlier release named every member.
func (s *supervision) roundPodHoldsEarlierWork(ctx context.Context, issue, round string) bool {
	pod := strings.TrimPrefix(round, supervise.PodRoundPrefix)
	holds, err := s.supervisor.store.PodHoldsEarlierWork(ctx, issue, pod)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Error("supervise: read whether the disk of this update round's pod holds work from before the pod; the round's end names every member with a session or a pod that had not answered",
				"issue", issue, "round", round, "pod", pod, "error", err)
		}
		return true
	}
	return holds
}

// lostWaitingClaims is the part of lostClaims whose launch waits on the round's own pod
// (awaitsRoundPod): every member of the round whose launch waits on that pod, that had not
// answered it, and whose work may be on that pod's disk (lostClaim), with a session or with none.
// A worker of such a claim can have died in the pod before the runtime refused its relaunch, or
// the pod can mount the kept volume of an earlier pod (workOnRoundPod). No ask of the round
// reaches such a claim (askRound), so no role was asked to push that work. Every replacement reads
// the workspace first and the read decides it (readPodWorkspace, roundKeeps), whoever made it.
// Who reads, and whom the architect's notice names where the replacement is made over a read that
// found work or failed, turns on whether a process of another claim runs in the pod, and this is
// the one statement of that rule:
//
//   - Where no claim records a process in the pod, the sweep replaces the pod through the waiting
//     claim (podProcess), or the claim's own retry replaces it first where nothing holds the pod
//     (roundPodEndsAtLaunch, endRoundALaunchReplaced). No role process runs in the pod, so the
//     pod's launcher reads the workspace before either replacement, as before a replacement by
//     issue, and the notice names each claim lostClaims names, such a claim among them.
//   - Where a process of another claim runs in the pod, the claim's retry cannot replace the pod,
//     since a launch keeps a pod that a claim records a process in (roundPodEndsAtLaunch,
//     keepAtLaunch). The sweep replaces the pod through that process, which reads the workspace,
//     and the notice names the claim beside the claims the round did not wait for
//     (notAskedToPush).
func lostWaitingClaims(group []supervise.Claim, round string, earlierWork bool) []supervise.Claim {
	var waiting []supervise.Claim
	for _, c := range group {
		if lostWaitingClaim(c, round, earlierWork) {
			waiting = append(waiting, c)
		}
	}
	return waiting
}

// lostWaitingClaim is lostWaitingClaims' reading of c: a claim lostClaim names whose launch waits
// on the round's own pod.
func lostWaitingClaim(c supervise.Claim, round string, earlierWork bool) bool {
	return lostClaim(c, round, earlierWork) && awaitsRoundPod(c, round)
}

// notAskedToPush is what the architect's notice of a replacement through a process in the pod
// names, where the read of the workspace found work or failed (replacePodForRound,
// roundReplaced): each claim notWaitedFor names and each claim lostWaitingClaims names, once each
// and in the group's order. No role was asked to push what either left on the pod's disk: the
// round does not ask the one (roundAsks), and its ask does not reach the other (askRound). Each
// claim notWaitedFor names has a session (sessionClaims), and a claim lostWaitingClaims names may
// have none, where it lost its session since (lostClaim), so the pass reads every claim of the
// group and asks the first of a claim with a session alone. Both read whether the claim's work may
// be on the pod's disk by the one predicate (workOnRoundPod).
func notAskedToPush(group []supervise.Claim, round string, clock roundClock, earlierWork bool) []supervise.Claim {
	var of []supervise.Claim
	for _, c := range group {
		if (c.Session != "" && notWaitedForClaim(c, round, clock, earlierWork)) || lostWaitingClaim(c, round, earlierWork) {
			of = append(of, c)
		}
	}
	return of
}

// unwaitedOnThePod is what the replacement's log line names under waitingOnThePodNotWaitedFor
// (roundReplaced): every claim the round is posted to that has not failed (noticeClaims) whose
// launch waits on the round's own pod (awaitsRoundPod), that had not answered the round, and whose
// work may be on that pod's disk (workOnRoundPod), with a session or with none, whether or not it
// records the round. The round waits on no answer of such a claim (awaitsAnswer), and whatever it
// left unpushed went with the pod. A claim that waits on the pod and of which workOnRoundPod says
// no is named nothing, as lostClaims names nothing of it.
//
// Neither it nor lostClaims names all of what the other names. lostClaims names every member of
// the round (memberOf) that had not answered and whose work may be on the pod's disk, a claim that
// runs in the pod or is suspended included, which this one never names. Of the claims whose
// launch waits on the round's pod, this one names more: it also names one the round has not
// reached yet, which records another round or none, and which is no member. The architect's
// notice names those of lostClaims (lostWaitingClaims), never the ones only this one names.
func unwaitedOnThePod(group []supervise.Claim, round string, earlierWork bool) []supervise.Claim {
	var unwaited []supervise.Claim
	for _, c := range noticeClaims(group, round) {
		if !answered(c, round) && awaitsRoundPod(c, round) && workOnRoundPod(c, round, earlierWork) {
			unwaited = append(unwaited, c)
		}
	}
	return unwaited
}

// workingClaims is every claim whose worker runs a turn now.
func workingClaims(group []supervise.Claim) []string {
	var working []string
	for i := range group {
		c := &group[i]
		if c.State == supervise.StateWorking {
			working = append(working, roundClaimName(c.Role, c.Token))
		}
	}
	return working
}

// backgroundHold names the claims holding a round replacement or project release by token and
// role. running holds reported work kinds; unreported holds claims with no current report.
type backgroundHold struct {
	running    map[string][]string
	unreported []string
}

// holds is whether the hold names a claim.
func (h backgroundHold) holds() bool {
	return len(h.running) > 0 || len(h.unreported) > 0
}

// attributes gives the hold's claim identities and work kinds for a log line.
func (h backgroundHold) attributes() []any {
	var attributes []any
	if len(h.running) > 0 {
		attributes = append(attributes, "background", h.running)
	}
	if len(h.unreported) > 0 {
		attributes = append(attributes, "unreported", h.unreported)
	}
	return attributes
}

// refusal names each holding claim and, for reported work, its kinds.
func (h backgroundHold) refusal() string {
	named := make([]string, 0, len(h.running)+len(h.unreported))
	for _, label := range slices.Sorted(maps.Keys(h.running)) {
		named = append(named, fmt.Sprintf("%s reports background work (%s)", label, strings.Join(h.running[label], ", ")))
	}
	for _, label := range h.unreported {
		named = append(named, label+" has sent no report since its last turn")
	}
	return strings.Join(named, "; ")
}

// backgroundClaims is the background hold as group reads it (dispatch://INFRA-4203 R1): every
// claim that can still run work in the round's own pod whose activity report does not say that
// nothing of its own runs (weigh). Its locator records a process in the round's pod (inRoundPod),
// as podProcess reads it: a claim whose process is in another pod runs nothing this round's
// replacement ends. A claim the round does not ask is weighed too, since a role launched into the
// round's pod after the round opened, or still launching there with no session, runs in the pod
// the replacement deletes all the same. The report is the store row's, at the view's own launch
// (roundGroup).
func backgroundClaims(group []supervise.Claim, round string) backgroundHold {
	var hold backgroundHold
	for _, c := range group {
		if inRoundPod(c, round) {
			hold.weigh(c)
		}
	}
	return hold
}

// weigh adds c to the hold by its activity report, the one rule an update round's replacement
// (backgroundClaims) and a project release's ask and wait (projectReleaser.background) read a
// claim by. A claim that is gone (supervise.Claim.Gone) holds nothing: it is in a failed, retired
// or suspended state, none of which runs a process. The report of any other claim is read by
// claim.ReadSessionWork against the claim's last turn start (supervise.Claim.LastTurnStart),
// which every turn moves. A report that names running background work holds with the kinds it
// names. No report, or one read before that turn started, holds as unreported, because such a
// turn can have started work the report does not name.
func (h *backgroundHold) weigh(c supervise.Claim) {
	if c.Gone() {
		return
	}
	switch claim.ReadSessionWork(c.ActivityAt, c.LastTurnStart, c.ActivityBackground) {
	case claim.WorkRunning:
		if h.running == nil {
			h.running = map[string][]string{}
		}
		h.running[roundClaimName(c.Role, c.Token)] = c.ActivityKinds
	case claim.WorkUnreported:
		h.unreported = append(h.unreported, roundClaimName(c.Role, c.Token))
	case claim.WorkSettled:
		// A report read since the last turn started that names nothing running holds nothing.
	}
}

// podProcess is the claim the round's pod is ended through: the first claim of the group that
// records a process in that round's own pod. The pod is what the filter is on, not merely a
// recorded process: a claim the sweep relaunched while the round ran records the pod that
// replaced this one, and ending that pod would delete a pod no round covers, which has drifted
// from nothing and which the round's own replacement has just built.
//
// Where no claim records a process in that pod, it is the first claim whose launch waits on it
// (awaitsRoundPod), through the locator the runtime's refusal named, which is the pod's as a
// process's there is: the runtime takes it for PodDrift and ReplacePod alike (podKnown). Such a
// claim is refused at every try until the round replaces the pod, and where it is the issue's only
// claim the round has no other way to its pod. A process that runs there is still the one the pod
// is ended through, whichever claim sorts first. Which of the two the answer is says whether a
// role process ran in the pod (replacePodForRound): awaitsRoundPod holds of the answer only where
// none did.
func podProcess(group []supervise.Claim, round string) (supervise.Claim, bool) {
	for _, c := range group {
		if inRoundPod(c, round) {
			return c, true
		}
	}
	for _, c := range group {
		if awaitsRoundPod(c, round) {
			return c, true
		}
	}
	return supervise.Claim{}, false
}

// podKnown is c as the runtime is asked of its issue's pod through it (PodDrift, ReplacePod): its
// token, with the process it records, or, where it records none, the pod its launch waits on
// (podLocator).
func podKnown(c supervise.Claim) runtime.Known {
	return runtime.Known{Claim: c.Token, Locator: podLocator(c)}
}

// holdsUnansweredAsk is whether c holds an ask of round that reached its session
// (supervise.Claim.UpdateTaskedAt) and that it has not answered, and has not left the round's pod
// (supervise's Claim.LeftPodRound). Where no role process runs in the round's pod, such a claim's
// process went while it held the ask, so its unpushed work may be on the pod's disk, and before
// the round's bound it keeps the pod (roundPodEnds, roundPodEndsAtLaunch).
func holdsUnansweredAsk(c supervise.Claim, round string) bool {
	return c.UpdateRound == round && c.UpdateTaskedAt != nil && !answered(c, round) && !c.LeftPodRound(round)
}

// waitingOf is the claims as the late-round notice lists them to the controller
// (tellUpdateStalled), so it can retry or resume an agent, or ask the operator to act on one. Each
// claim is marked with whether its agent has already answered this round.
//
// Every late-round notice lists every claim noticeClaims keeps with this mark (tellLateRound,
// tellPodlessRound), a claim the daemon suspended included. So the list is never empty while the
// group holds such a claim, which the store requires of the notice (record.UpdateStalled). Past
// the bound no answer holds the round, so the mark tells the reader what each role said, not
// whom to prompt: the daemon replaces the pod at the bound whether or not a role answers, and the
// notice is told only for what holds the round past that. The mark is the round's own: an answer
// a claim gave to another round says nothing here.
func waitingOf(round string, claims []supervise.Claim) []record.UpdateWaiting {
	waiting := make([]record.UpdateWaiting, len(claims))
	for i, c := range claims {
		waiting[i] = record.UpdateWaiting{
			Claim: string(c.Token), Role: c.Role, State: string(c.State),
			Answered: answered(c, round),
		}
	}
	return waiting
}

// namesOf is each claim's identity and role, for a log line.
func namesOf(claims []supervise.Claim) []string {
	names := make([]string, len(claims))
	for i := range claims {
		c := &claims[i]
		names[i] = roundClaimName(c.Role, c.Token)
	}
	return names
}

func roundClaimName(role claim.Role, token claim.Token) string {
	return string(role) + " " + string(token)
}

func roleStates(claims []supervise.Claim) string {
	named := make([]string, len(claims))
	for i := range claims {
		c := &claims[i]
		named[i] = roundClaimName(c.Role, c.Token) + " (" + string(c.State) + ")"
	}
	return strings.Join(named, ", ")
}

// roundOpenedFor is what a message says the round was opened for (podWentMessage,
// workspaceTakenMessage, podKeptMessage, roundKeptMessage): the reasons the round recorded, or
// that the daemon recorded none.
func roundOpenedFor(reasons string) string {
	if reasons == "" {
		return "The daemon did not record why."
	}
	return "The reasons were: " + reasons + "."
}

// podWentMessage is what the issue is told when its pod went before its round was over: the pod
// was replaced where it stood for a failure of its own. Its disk went with it, or, where kept is
// true, its disk is a kept volume that is still there and holds what the roles did not push. The
// issue's spec requires this message. Another agent reads it, so it follows ASD-STE100.
//
// Where the issue's record has left the repository the round's pod was built from, "its issue
// branch at origin" would send a role to the wrong place, whatever the disk and whatever drift
// opened the round: every push a role made before the pod went is on the issue branch of the
// repository the pod was built from, and the new pod's origin is the one the issue's record holds
// now. So where moved is a move (roundMove), the last sentence names both repositories and sends
// a role to the old one's issue branch (pushedWorkMessage), and what it says of a kept volume
// names the old repository's workspace (keptDiskMessage). Where the record could not be read
// (repositoryMove.unread), the same sentences name the pod's repository and say that the daemon
// does not know the new pod's origin.
func podWentMessage(issue, round, reasons string, lost []supervise.Claim, kept bool, moved repositoryMove) string {
	disk := "The pod's disk went with the pod. Work that these roles did not push is lost."
	if kept {
		disk = "The pod's disk is a kept volume, and the volume is still there. " +
			keptDiskMessage(issue, "Work that these roles did not push", moved)
	}
	return fmt.Sprintf(`The pod that ran this issue's roles is gone. The daemon opened an update round over that pod (%s). %s The pod went before the round was over.

These roles did not answer the update round before the pod went: %s. %s

The daemon starts each role again, in the same session, on a new pod. %s`,
		round, roundOpenedFor(reasons), roleStates(lost), disk, pushedWorkMessage(moved))
}

// pushedWorkMessage is the sentence of a message of a round (podWentMessage, workspaceTakenMessage)
// that says where each role reads the work that it pushed, which is its issue branch
// at origin. Where moved is a move (roundMove), every push a role made before the pod went is on
// the issue branch of the repository the pod was built from, and the new pod's origin is the
// repository the issue's record holds now, so the sentence names both repositories and sends a
// role to the old one's issue branch. Where the record could not be read
// (repositoryMove.unread), the new pod's origin is unknown, so the sentence sends a role to the
// issue branch of the pod's repository and says that the daemon could not read the record.
func pushedWorkMessage(moved repositoryMove) string {
	switch {
	case moved == (repositoryMove{}):
		return "Each role must read its issue branch at origin to see the work that it pushed."
	case moved.unread():
		return fmt.Sprintf("Work that each role pushed before the pod went "+
			"is on the issue branch of the repository `%[1]s`. "+
			"The daemon could not read the repository that this issue's record holds now. "+
			"It does not know which repository is origin in the new pod. "+
			"To see that work, each role must read the issue branch of the repository `%[1]s`.",
			moved.from)
	}
	return fmt.Sprintf("Work that each role pushed before the pod went "+
		"is on the issue branch of the repository `%[1]s`. "+
		"In the new pod, origin is the repository `%[2]s`. "+
		"To see that work, each role must read the issue branch of the repository `%[1]s`.",
		moved.from, moved.to)
}

// podOrigin is the words a message of a round names the repository of the round's pod with, where
// it names the work that is or is not on that repository's branches and tags
// (workspaceTakenMessage, readFound): "at origin" where moved is no move. Where moved is a move
// (roundMove), it names the repository the pod was built from: the read of the workspace ran in
// that pod, whose origin was that repository, and a role reads what it is told in the new pod,
// whose origin is the repository the issue's record holds now, which holds none of that work. It
// names that repository too where the record could not be read (repositoryMove.unread), since the
// new pod's origin is then unknown.
func podOrigin(moved repositoryMove) string {
	if moved == (repositoryMove{}) {
		return "at origin"
	}
	return fmt.Sprintf("of the repository `%s`", moved.from)
}

// keptDiskMessage is what a message of a round says of the work on a kept volume that is still
// there (podWentMessage, workspaceTakenMessage), unpushed being the words that
// message names that work with. Where moved is a move (roundMove: the repository the gone pod was
// built from and the one the issue's record holds now), "the next pod mounts the volume" alone
// would mislead: the work is in the old repository's workspace, and the next pod makes a
// workspace of the new repository beside it, where every role works, and no role works in the old
// one again. So the message names that workspace's path and how a role keeps the work. Where the
// record could not be read (repositoryMove.unread), the next pod's repository is unknown, so the
// message names the path and says how a role keeps the work if that pod makes a workspace of
// another repository; pushedWorkMessage says that the daemon could not read the record. The path
// is the one the Sandbox runtime's pod gives the workspace (sandbox.WorkspaceDir), as that
// runtime is the one that keeps a volume (runtime.IssueVolumeReader).
func keptDiskMessage(issue, unpushed string, moved repositoryMove) string {
	if moved != (repositoryMove{}) {
		if old, err := sandbox.WorkspaceDir(moved.from, issue); err == nil {
			if moved.unread() {
				return fmt.Sprintf("%[3]s is on that volume, "+
					"in the workspace of `%[1]s` at `%[2]s`. "+
					"The next pod of this issue mounts the volume. "+
					"If that pod makes a workspace of a different repository, "+
					"read that work at `%[2]s` in that pod. "+
					"Put that work on the issue branch in the new workspace. "+
					"Then push the issue branch.",
					moved.from, old, unpushed)
			}
			return fmt.Sprintf("This issue moved from the repository `%[1]s` "+
				"to the repository `%[2]s`. "+
				"%[4]s is on that volume, "+
				"in the workspace of `%[1]s` at `%[3]s`. "+
				"The next pod of this issue mounts the volume. "+
				"That pod makes a new workspace of `%[2]s`. "+
				"Every role works in that new workspace. "+
				"No role works in the workspace of `%[1]s` again. "+
				"To keep that work, read it at `%[3]s` in the next pod. "+
				"Put that work on the issue branch in the new workspace. "+
				"Then push the issue branch.",
				moved.from, moved.to, old, unpushed)
		}
	}
	return unpushed + " is on that volume. The next pod of this issue mounts the volume."
}
