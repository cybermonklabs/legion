package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// After a pause, an update round removes a pod in which a project's pause stopped a role only over
// the launcher's read of every head of its disk that finds nothing origin lacks, whatever drift
// opened the round, a drift that breaks the pod included (roundClock.needsAllHeads, roundKeeps),
// and each replacement checks that again under the pod's launch turn (allHeadsRefusal). Each act's
// line names the pod's uid, the read's scope and what it found (workspaceRead.attrs), a finish
// after a daemon restart too (heldRead.AllHeads).
//
// Unless a case says otherwise, an ended pause of LEGION stopped the implementer in the round's pod
// P (podUpdatePod), as the stop transaction records it, naming P (stoppedInPod); the tester is
// ready in P; and the round over P is over a contract below the floor, a drift that breaks the pod
// (floorDrift). Each case counts the reads of the pod's workspace by scope (readScopes) and the
// deletions of the pod (podDeletions).

// stoppedPodCommit is a commit on a pod's disk that no working copy and no bookmark reaches, as a
// role a pause stopped can leave one: only the launcher's read of every head counts it (podDisk).
const stoppedPodCommit = "6d1e4b2a9c8f7e0d5a3b1c9e8f7d6a5b4c3e2f10"

// launchReplacedLine is the line of a launch's replacement of the round's pod as the round's own
// (roundPodEndsAtLaunch), which names the read before it.
const launchReplacedLine = "supervise: no role process runs in the pod of this update round, and nothing holds the pod; the launch replaces the pod and starts its role in a new pod"

// errNotAffirmed is what the Sandbox runtime answers for a read of every head whose launcher's reply
// does not affirm that scope, as a launcher older than that read answers (sandbox's
// launcherWorkspaceWork): a read that could not be made.
var errNotAffirmed = errors.New("read " + podUpdateIssue + "'s workspace through launcher legion-legion-484-launcher: the launcher did not make the all-head read a disk a pause holds needs: its reply did not affirm it (a launcher older than that read reads only the work under working copies and bookmarks)")

// podDisk is what the disks of the issue's pods hold that the fake runtime's scripted read does not
// answer (podFacts.disk): by pod, the commits no working copy and no bookmark reaches, which only the
// launcher's read of every head counts, and when the API server made each pod. No rule of the daemon
// reads a pod's creation time: a stop covers the pod its uid names, whatever the order of the
// daemon's clock and the API server's.
type podDisk struct {
	mu           sync.Mutex
	unbookmarked map[string][]string
	created      map[string]time.Time
}

func newPodDisk() *podDisk {
	return &podDisk{unbookmarked: map[string][]string{}, created: map[string]time.Time{}}
}

// holdUnbookmarked puts commit on pod's disk where no working copy and no bookmark reaches it.
func (d *podDisk) holdUnbookmarked(pod, commit string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.unbookmarked[pod] = append(d.unbookmarked[pod], commit)
}

// push takes every unbookmarked commit off pod's disk: its work is on origin now.
func (d *podDisk) push(pod string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.unbookmarked, pod)
}

// madeAt records at as the moment the API server made pod.
func (d *podDisk) madeAt(pod string, at time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.created[pod] = at
}

// counted is work, a read of every head through the issue pod's launcher, with every commit the
// disk holds unbookmarked on the pod the read names counted, but each that is among mergedHeads,
// the merged heads the read was sent, which the launcher's read leaves out (workspace.ReadAllWork).
func (d *podDisk) counted(work runtime.WorkspaceWork, mergedHeads []string) runtime.WorkspaceWork {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, commit := range d.unbookmarked[work.PodUID] {
		if !slices.Contains(mergedHeads, commit) {
			work.Commits = append(work.Commits, commit)
			work.Count++
		}
	}
	return work
}

// PodWorkspaceWork is the fake runtime's read through the issue pod's launcher, with every commit
// podDisk holds unbookmarked on the pod the read names counted where the read is of every head,
// but those among the merged heads the read was sent.
func (r podRolesRuntime) PodWorkspaceWork(ctx context.Context, issue string, allHeads bool, mergedHeads []string) (runtime.WorkspaceWork, error) {
	work, err := r.Runtime.PodWorkspaceWork(ctx, issue, allHeads, mergedHeads)
	if err != nil || !allHeads || r.disk == nil {
		return work, err
	}
	return r.disk.counted(work, mergedHeads), nil
}

// PodCreatedAt is when the API server made pod, as podDisk records it.
func (r podRolesRuntime) PodCreatedAt(pod string) (time.Time, bool) {
	if r.disk == nil {
		return time.Time{}, false
	}
	r.disk.mu.Lock()
	defer r.disk.mu.Unlock()
	at, made := r.disk.created[pod]
	return at, made
}

// floorDrift is a contract below the floor this release ships, as the Sandbox runtime reads it of a
// pod an older daemon made (sandbox.Contracts.Below): a drift that breaks the pod.
func floorDrift(t *testing.T) runtime.DriftReason {
	t.Helper()
	contracts := sandboxContracts()
	floor, below := contracts.Below(sandbox.PodContract{
		Pod: podUpdatePod, Recorded: strconv.Itoa(contracts.Floor - 1), Present: true,
	})
	if !below || !runtime.DriftReasons([]runtime.DriftReason{floor}).Breaks() {
		t.Fatalf("the floor's drift %+v is not a drift below the floor that breaks the pod, so these cases hold nothing", floor)
	}
	return floor
}

// overFloor is member with its seeded round recorded over floor, as the sweep records a round it
// opened over that drift: a round that breaks the pod.
func overFloor(member podUpdateRole, floor runtime.DriftReason) podUpdateRole {
	member.reasons = runtime.DriftReasons([]runtime.DriftReason{floor}).String()
	return member
}

// newStoppedPodRig is a pod update rig over roles whose runtime holds the issue's pod as P, with
// P's disk read through a podDisk it answers, and every claim's process drifted below the contract
// floor.
func newStoppedPodRig(t *testing.T, opts podUpdateRigOptions, floor runtime.DriftReason, roles ...podUpdateRole) (*podUpdateRig, *podDisk) {
	t.Helper()
	disk := newPodDisk()
	opts.pod.disk = disk
	rig := newPodUpdateRigWith(t, opts, roles...)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.driftsBy(floor)
	return rig, disk
}

// stoppedInPod records a project pause of LEGION, ended a minute before podUpdateStart, that
// stopped role in pod twenty minutes before podUpdateStart: the stop's row as the stop transaction
// writes it (store.RecordPauseStoppedTx), ended `stopped` and naming pod, or naming no pod for pod
// "", as a row written before the store kept a stop's pod names none. It answers the stop's moment.
func (r *podUpdateRig) stoppedInPod(role claim.Role, pod string) time.Time {
	r.t.Helper()
	stoppedAt := podUpdateStart.Add(-20 * time.Minute)
	pause := openLegionPause(r.t, r.pool, stoppedAt.Add(-time.Minute))
	recordPauseStopped(r.t, r.pool, pause, r.tokens[role], podUpdateIssue, role, pod, stoppedAt)
	endLegionPause(r.t, r.pool, pause, podUpdateStart.Add(-time.Minute))
	return stoppedAt
}

// recordPauseStopped has pause, a pause of LEGION, stop role's claim token of issue in pod at at,
// as the stop transaction records the stop of a claim the pause holds no row of yet, in a
// transaction of its own (store.RecordPauseStoppedTx): a row ended `stopped` at at, naming pod, or
// naming no pod for pod "", and owing no launch.
func recordPauseStopped(t *testing.T, pool *store.Pool, pause int64, token claim.Token, issue string, role claim.Role, pod string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := store.RecordPauseStoppedTx(ctx, tx, store.Pause{ID: pause, Project: "LEGION"},
			store.PauseStopClaim{Claim: token, Issue: issue, Role: role}, pod, at, false)
		return err
	}); err != nil {
		t.Fatalf("record the pause's stop of the %s in pod %q: %v", role, pod, err)
	}
}

// stopRowPods is the pod each stop row of the issue names, oldest first, NULL for a row that names
// none.
func (r *podUpdateRig) stopRowPods() []string {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select coalesce(pod_uid, 'NULL') from project_pause_stops where issue = $1 order by id`, podUpdateIssue)
	if err != nil {
		r.t.Fatalf("read the issue's stop rows: %v", err)
	}
	pods, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read the issue's stop rows: %v", err)
	}
	return pods
}

// turnOf is a turn of role's own in its pod a minute after the rig's clock stood, an Envoy notice's
// or a person's: the turn starts and ends, and role is idle again. It ends a decline whose last
// read came before it (pods.IdleDecline.Stands).
func (r *podUpdateRig) turnOf(role claim.Role) {
	r.t.Helper()
	r.clock.advance(time.Minute)
	r.envoyTurn(role)
	r.handle(role, supervise.StreamTurnEnd{Claim: r.tokens[role]})
	if c := r.claimOf(role); c.State != supervise.StateIdle {
		r.t.Fatalf("the %s after its turn ended is %s, want it %s", role, c.State, supervise.StateIdle)
	}
}

// answeredRoundEnds has the sweep open the round over round's pod, asked's ask reach it and asked
// answer, and sweeps until the round has ended, by a keep or by a replacement.
func (r *podUpdateRig) answeredRoundEnds(asked claim.Role, round string) {
	r.t.Helper()
	r.tick()
	r.awaitAsked(asked, round)
	r.signal(asked, "a1b2c3d")
	r.awaitSwept(asked, "the update round "+round+" to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
}

// wantRead holds line, a logged line of an act on a pod, to naming the read before it: of pod, of
// scope ("allHeads" or "ordinary"), and what it found (workspaceRead.attrs).
func wantRead(t *testing.T, what string, line map[string]any, pod, scope, found string) {
	t.Helper()
	if line["workspaceReadPod"] != pod || line["workspaceReadScope"] != scope || line["workspaceRead"] != found {
		t.Errorf("%s names the read %+v, want of pod %s, of scope %s, and that it %s", what, line, pod, scope, found)
	}
}

// wantStoppedPodKept holds the rig to its round's keep of P for the work a read of every head of
// its disk found, or for a read that could not be made (found, as workspaceRead.attrs words it): no
// deletion of the pod, the reads of its workspace in reads, one line of the keep, which names P,
// the read of every head and what it found, with a cause of its own, and no notice and no role
// message that would wake a role for it.
func (r *podUpdateRig) wantStoppedPodKept(found string, reads ...string) map[string]any {
	r.t.Helper()
	if made := r.podDeletions(); len(made) != 0 {
		r.t.Fatalf("the runtime deleted the pod by %q, want P kept: a project's pause stopped a role in it", made)
	}
	if got := r.readScopes(); !slices.Equal(got, reads) {
		r.t.Errorf("the pod's workspace was read %q, want %q", got, reads)
	}
	kept := loggedMessages(r.t, r.logs.String(), stoppedPodKeptLine)
	if len(kept) != 1 {
		r.t.Fatalf("the keep of a pod a pause stopped a role in was logged %d times, want once: %+v", len(kept), kept)
	}
	if kept[0]["pod"] != podUpdatePod || kept[0]["cause"] != "pause_stopped_round_keep" {
		r.t.Errorf("the keep's line is %+v, want pod %s and the cause pause_stopped_round_keep", kept[0], podUpdatePod)
	}
	wantRead(r.t, "the keep's line", kept[0], podUpdatePod, "allHeads", found)
	if notices, messages := r.rows(record.OutboxKindNotice), r.rows(record.OutboxKindRoleMessage); len(notices) != 0 || len(messages) != 0 {
		r.t.Errorf("the keep queued %d notices and %d role messages, want none: the keep wakes no role", len(notices), len(messages))
	}
	return kept[0]
}

// stoppedPodRoute is one of the three replacements a round makes of its pod, as a case over a pod
// a pause stopped the implementer in drives it: the round's members, the drive from the rig's
// start to the act that keeps or replaces P, the runtime's method that deletes P, and the line of
// that deletion.
type stoppedPodRoute struct {
	name     string
	members  func(floor runtime.DriftReason) []podUpdateRole
	drive    func(r *podUpdateRig)
	deletion string
	line     string
}

// stoppedPodRoutes are the replacement through a process, the default case (the tester's process
// in P, ready since the stop); the replacement by issue (the tester answered and the daemon then
// suspended it, so no process runs in P); and the replacement a launch makes (the tester's launch
// into P under the round, with no process in P).
var stoppedPodRoutes = []stoppedPodRoute{
	{
		name: "through a process",
		members: func(runtime.DriftReason) []podUpdateRole {
			return []podUpdateRole{suspendedRole(claim.RoleImplementer, supervise.SuspendedByReleased), readyWorker(claim.RoleTester)}
		},
		drive:    func(r *podUpdateRig) { r.answeredRoundEnds(claim.RoleTester, podUpdateRound) },
		deletion: "ReplacePod",
		line:     podUpdateReplacedLine,
	},
	{
		name: "by issue",
		members: func(floor runtime.DriftReason) []podUpdateRole {
			return []podUpdateRole{overFloor(releasedUnasked(claim.RoleImplementer), floor), overFloor(answeredThenSuspended(claim.RoleTester), floor)}
		},
		drive: func(r *podUpdateRig) {
			r.awaitSwept(claim.RoleTester, "the update round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
		},
		deletion: "ReplaceIssuePod",
		line:     podUpdateReplacedLine,
	},
	{
		name: "at a launch",
		members: func(floor runtime.DriftReason) []podUpdateRole {
			return []podUpdateRole{overFloor(releasedUnasked(claim.RoleImplementer), floor), overFloor(answeredThenSuspended(claim.RoleTester), floor)}
		},
		drive: func(r *podUpdateRig) {
			r.intoRoundPod(claim.RoleTester)
			r.handle(claim.RoleTester, supervise.RequestResume{Claim: r.tokens[claim.RoleTester], By: supervise.SuspendedByOperator})
			testwait.Eventually(r.t, "the launch of the tester to answer the round over the pod", func() bool {
				return len(r.launchKeptBecause(claim.RoleTester)) > 0 || len(r.rt.CallsOf("ReplaceRoundPodAtLaunch")) > 0
			})
		},
		deletion: "ReplaceRoundPodAtLaunch",
		line:     launchReplacedLine,
	},
}

// (a), (c) and (g): over a drift that breaks the pod, each of the round's three replacements of P
// has the launcher read every head of P's disk, whatever process the round would read through. A
// commit origin lacks that no bookmark names keeps P, and the round ends with no replacement and
// says why: the keep's line names P, the read of every head and the work it found. A read of every
// head that finds nothing lets the replacement go on, and its line names P's uid, the scope allHeads
// and the clean result.
//
// Where the read is the ordinary one, the commit no bookmark names is not counted and the round
// removes P; where the keep weighs no stop, the drift that breaks P replaces it over the work.
func TestARoundReplacesAPodAPauseStoppedARoleInOnlyOverACleanReadOfEveryHead(t *testing.T) {
	t.Parallel()
	for _, route := range stoppedPodRoutes {
		for _, dirty := range []bool{true, false} {
			name := route.name + ", the read of every head is clean"
			if dirty {
				name = route.name + ", a commit no bookmark names"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				floor := floorDrift(t)
				rig, disk := newStoppedPodRig(t, podUpdateRigOptions{}, floor, route.members(floor)...)
				rig.stoppedInPod(claim.RoleImplementer, podUpdatePod)
				if dirty {
					disk.holdUnbookmarked(podUpdatePod, stoppedPodCommit)
				}
				route.drive(rig)
				if dirty {
					kept := rig.wantStoppedPodKept("found work", "launcher, every head")
					if commits := fmt.Sprint(kept["workspaceCommits"]); !strings.Contains(commits, stoppedPodCommit) {
						t.Errorf("the keep's line names the commits %s, want the commit no bookmark names, %s", commits, stoppedPodCommit)
					}
					return
				}
				if made := rig.podDeletions(); !slices.Equal(made, []string{route.deletion}) {
					t.Fatalf("the runtime deleted the pod by %q, want one %s over the clean read of every head", made, route.deletion)
				}
				if got := rig.readScopes(); !slices.Equal(got, []string{"launcher, every head"}) {
					t.Errorf("the pod's workspace was read %q, want the launcher's read of every head", got)
				}
				replaced := loggedMessages(t, rig.logs.String(), route.line)
				if len(replaced) != 1 {
					t.Fatalf("the replacement's line was logged %d times, want once: %+v", len(replaced), replaced)
				}
				wantRead(t, "the replacement's line", replaced[0], podUpdatePod, "allHeads", "found no work")
			})
		}
	}
}

// (b): the launcher's reply does not affirm the read of every head, as an older launcher's does
// not, so the read could not be made: the round keeps P over the drift that breaks it, and the
// keep's line says the read failed and why.
//
// Where the keep weighs no stop, the drift that breaks P replaces it over the read that failed.
func TestARoundKeepsAPodAPauseStoppedARoleInWhereItsLauncherCannotReadEveryHead(t *testing.T) {
	t.Parallel()
	floor := floorDrift(t)
	rig, _ := newStoppedPodRig(t, podUpdateRigOptions{}, floor,
		suspendedRole(claim.RoleImplementer, supervise.SuspendedByReleased), readyWorker(claim.RoleTester))
	rig.stoppedInPod(claim.RoleImplementer, podUpdatePod)
	rig.rt.FailWorkspaceWork(podUpdateIssue, errNotAffirmed)
	rig.answeredRoundEnds(claim.RoleTester, podUpdateRound)
	kept := rig.wantStoppedPodKept("failed", "launcher, every head")
	if failed := fmt.Sprint(kept["workspaceReadError"]); !strings.Contains(failed, "did not affirm") {
		t.Errorf("the keep's line names the read's error %q, want the launcher's reply that did not affirm the read of every head", failed)
	}
}

// (d): the pause stopped the tester alone, and the tester has been ready in P since: every role the
// pause stopped has run again. The read of every head still finds a commit no bookmark names, and
// the round keeps P: a role that ran need not have pushed.
//
// Where the protection ends once each stopped role has been ready, the round reads only through the
// tester and replaces P over the drift that breaks it.
func TestARoundKeepsAPodAPauseStoppedARoleInAfterEveryStoppedRoleRanAgain(t *testing.T) {
	t.Parallel()
	floor := floorDrift(t)
	rig, disk := newStoppedPodRig(t, podUpdateRigOptions{}, floor, readyWorker(claim.RoleTester))
	rig.stoppedInPod(claim.RoleTester, podUpdatePod)
	if c := rig.claimOf(claim.RoleTester); c.State != supervise.StateReady || podOf(c.Locator) != podUpdatePod {
		t.Fatalf("the tester is %s at %+v, want it ready in P since the pause stopped it", c.State, c.Locator)
	}
	disk.holdUnbookmarked(podUpdatePod, stoppedPodCommit)
	rig.answeredRoundEnds(claim.RoleTester, podUpdateRound)
	rig.wantStoppedPodKept("found work", "launcher, every head")
}

// After (a)'s keep of P under a drift that breaks it, the issue's decline of P stands, so the
// sweeps open no round over P and ask no role again, and each says why: the round would only read
// the same work again (podDeclineStands). Once a live claim of the issue starts a turn, which can
// push the work, the decline no longer stands: the next sweep opens the round again, asks the
// tester, and the round's read of every head keeps P again over the same commit.
//
// Where the walk opens a round over a covered pod whatever the decline says, the first sweep after
// the keep opens the round again and the second asks the tester again.
func TestARoundOverAPodAPauseStoppedARoleInOpensAgainOnlyOnceItsKeepNoLongerStands(t *testing.T) {
	t.Parallel()
	const tester = claim.RoleTester
	floor := floorDrift(t)
	rig, disk := newStoppedPodRig(t, podUpdateRigOptions{}, floor,
		suspendedRole(claim.RoleImplementer, supervise.SuspendedByReleased), readyWorker(tester))
	rig.stoppedInPod(claim.RoleImplementer, podUpdatePod)
	disk.holdUnbookmarked(podUpdatePod, stoppedPodCommit)
	rig.answeredRoundEnds(tester, podUpdateRound)
	rig.wantStoppedPodKept("found work", "launcher, every head")
	asked := len(rig.asks())

	for range 2 {
		rig.settleAll()
		rig.tick()
	}
	rig.settleAll()
	if c := rig.claimOf(tester); c.UpdateRound != "" {
		t.Fatalf("the tester records the round %q after two sweeps, want none: the keep's decline of P stands", c.UpdateRound)
	}
	if got := len(rig.asks()); got != asked {
		t.Fatalf("the sweeps after the keep asked %d more times, want none: the keep's decline of P stands", got-asked)
	}
	waits := loggedMessages(t, rig.logs.String(), stoppedPodKeptOpensNoRoundLine)
	if len(waits) != 2 {
		t.Fatalf("the sweeps said %d times that the decline holds the round back, want once each: %+v", len(waits), waits)
	}
	if waits[0]["issue"] != podUpdateIssue || waits[0]["pod"] != podUpdatePod || waits[0]["decline"] != pods.DeclineUnpushedWork ||
		waits[0]["lastRead"] == nil {
		t.Errorf("the line of the held-back round is %+v, want the issue, P, the decline's reason %s and the moment of its last read",
			waits[0], pods.DeclineUnpushedWork)
	}

	rig.turnOf(tester)
	rig.answeredRoundEnds(tester, podUpdateRound)
	if got := len(rig.asks()); got != asked+1 {
		t.Errorf("the round after the tester's turn asked %d times, want once", got-asked)
	}
	if made := rig.podDeletions(); len(made) != 0 {
		t.Fatalf("the runtime deleted the pod by %q, want P kept again: the commit is still there", made)
	}
	if got := rig.readScopes(); !slices.Equal(got, []string{"launcher, every head", "launcher, every head"}) {
		t.Errorf("the pod's workspace was read %q, want the launcher's read of every head once for each round", got)
	}
	if kept := loggedMessages(t, rig.logs.String(), stoppedPodKeptLine); len(kept) != 2 {
		t.Errorf("the keep of P was logged %d times, want once for each round", len(kept))
	}
}

// A launch's keep of P over a read of every head of its disk that found the commit no bookmark
// names is recorded before any round (recordPauseStopKept): the issue's silent decline of P, which
// tells the controller nothing. Where the tester, whose launch that keep refused, then waits for
// P's update round, the next sweep opens the round over the drift that breaks P all the same: only
// that round's keep tells the controller that a claim waits. The round's read of every head finds
// the commit again and keeps P, and the controller's update-stalled notice names the waiting
// tester (recordPodKept). That decline told the controller, so the sweep after it opens no round
// and says why. With no claim waiting, the silent decline holds the round back from the first
// sweep, as a round's keep does.
//
// Where the sweep holds the round back over every decline that stands, the round over the waiting
// tester never opens, and the controller is never told.
func TestASweepOpensTheRoundOverALaunchsSilentKeepOfAStoppedPodWhileALaunchWaitsForIt(t *testing.T) {
	t.Parallel()
	const tester = claim.RoleTester
	for _, waits := range []bool{true, false} {
		name := "the tester waits for the round"
		if !waits {
			name = "no claim waits for the round"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			floor := floorDrift(t)
			rig, disk := newStoppedPodRig(t, podUpdateRigOptions{}, floor,
				suspendedRole(claim.RoleImplementer, supervise.SuspendedByReleased), readyWorker(tester))
			rig.stoppedInPod(claim.RoleImplementer, podUpdatePod)
			disk.holdUnbookmarked(podUpdatePod, stoppedPodCommit)
			if waits {
				rig.refuseUntilReplaced(tester)
				rig.diesRefused(tester)
			}
			rig.s.recordPauseStopKept(rig.ctx, runtime.KeptPod{Claim: rig.tokens[tester], Issue: podUpdateIssue, PodUID: podUpdatePod,
				At: rig.clock.Now(), Work: runtime.WorkspaceWork{Head: "e3b0c442", Commits: []string{stoppedPodCommit}, Count: 1}})
			if reason, pod := rig.keptReason(); reason != pods.DeclineUnpushedWork || pod != podUpdatePod {
				t.Fatalf("the decline row reads %q of pod %q after the launch's keep, want %s of P", reason, pod, pods.DeclineUnpushedWork)
			}

			if !waits {
				for range 2 {
					rig.settleAll()
					rig.tick()
				}
				rig.settleAll()
				if c := rig.claimOf(tester); c.UpdateRound != "" {
					t.Fatalf("the tester records the round %q after two sweeps, want none: the launch's decline of P stands and no claim waits", c.UpdateRound)
				}
				if asked, read := rig.asks(), rig.readScopes(); len(asked) != 0 || len(read) != 0 {
					t.Fatalf("the sweeps asked %+v and read P's workspace %q, want nothing: the launch's decline of P stands", asked, read)
				}
				if held := loggedMessages(t, rig.logs.String(), stoppedPodKeptOpensNoRoundLine); len(held) != 2 || held[0]["pod"] != podUpdatePod {
					t.Fatalf("the sweeps said %+v that the decline holds the round back, want once each, naming P", held)
				}
				if notices := rig.notices(); len(notices) != 0 {
					t.Errorf("the controller was told %+v, want nothing: no claim waits for the round", notices)
				}
				return
			}

			rig.tick()
			if held := loggedMessages(t, rig.logs.String(), stoppedPodKeptOpensNoRoundLine); len(held) != 0 {
				t.Fatalf("the sweep held the round back over the launch's silent keep %+v, want the round opened: the tester waits for it, and only its keep tells the controller", held)
			}
			rig.awaitSwept(tester, "the round to read every head of P's disk and keep P", func(c supervise.Claim) bool {
				return len(rig.readScopes()) == 1 && c.UpdateRound == ""
			})
			rig.wantStoppedPodKept("found work", "launcher, every head")
			notices := rig.notices()
			if len(notices) != 1 {
				t.Fatalf("the controller was told %d times after the round's keep, want once: %+v", len(notices), notices)
			}
			if notice := notices[0]; notice.Kind != record.UpdateStalledNotice || notice.Update == nil || notice.Update.Pod != podUpdatePod ||
				notice.Update.Round != podUpdateRound || len(notice.Update.Waiting) != 1 ||
				notice.Update.Waiting[0].Claim != string(rig.tokens[tester]) || !strings.Contains(notice.Reason, stoppedPodCommit) {
				t.Fatalf("the controller's notice is %+v, want an update-stalled notice of P's round naming the waiting tester and the commit %s",
					notice, stoppedPodCommit)
			}

			held := len(loggedMessages(t, rig.logs.String(), stoppedPodKeptOpensNoRoundLine))
			rig.settleAll()
			rig.tick()
			rig.settleAll()
			if c := rig.claimOf(tester); c.UpdateRound != "" {
				t.Fatalf("the sweep after the round's keep opened the round %q, want none: its decline told the controller", c.UpdateRound)
			}
			if got := rig.readScopes(); len(got) != 1 {
				t.Errorf("P's workspace was read %q after the next sweep, want the round's one read of every head", got)
			}
			if lines := loggedMessages(t, rig.logs.String(), stoppedPodKeptOpensNoRoundLine); len(lines) != held+1 || lines[held]["pod"] != podUpdatePod {
				t.Errorf("the next sweep said %+v that the decline holds the round back, want one more line naming P", lines[held:])
			}
			if notices := rig.notices(); len(notices) != 1 {
				t.Errorf("the controller was told %d times after the next sweep, want once", len(notices))
			}
		})
	}
}

// The tester's launch waits for P's update round, and the round's read of every head of P's disk
// finds the commit no bookmark names, so its keep writes the controller's decline of P with the
// update-stalled notice (recordPodKept). A turn of the architect, which runs in P, then starts after
// that decline's last read, so the sweep opens the round over P again, and the turn ends. The
// tester's next try reads the decline as ended too (launchDeclineView), reads every head, finds the
// same commit and records its silent keep (recordPauseStopKept), which leaves the controller's row:
// the controller was told of that pod and that work. The round's read then keeps P over the same
// commit, and the controller is told nothing more, one notice in all.
//
// Where a silent keep over another role's row of the same work writes the row again as the
// architect's, the round's keep tells the controller a second time.
func TestALaunchsSilentKeepOfTheWorkTheControllerWasToldOfTellsTheControllerNothingMore(t *testing.T) {
	t.Parallel()
	const architect = claim.RoleArchitect
	rig := roundOpenAgainOverTheToldWork(t)
	// The work the round's read of every head found: the fake's unscripted read, with the commit
	// no bookmark names counted (podDisk.counted).
	rig.silentKeepAtTheTestersNextTry(runtime.WorkspaceWork{Commits: []string{stoppedPodCommit}, Count: 1}, nil)

	rig.awaitAsked(architect, podUpdateRound)
	rig.signal(architect, "a1b2c3d")
	rig.awaitSwept(architect, "the round to read every head of P's disk again and keep P", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.wantPKeptByBothRounds()
	if notices := rig.notices(); len(notices) != 1 {
		t.Fatalf("the controller was told %d times, want once: the second round's keep found the pod and the work it was told of: %+v", len(notices), notices)
	}
}

// The tester's launch waits for P's update round, and the round's read of every head of P's disk
// finds the commit no bookmark names, so its keep writes the controller's decline of P and tells
// the controller of that work (recordPodKept). A turn of the architect opens the round again, and
// that round's read of every head could not be made: its keep tells the controller so, and the
// controller's row of the failed read keeps the work the read before it found (store's
// recordDecline). Another turn of the architect opens the round once more. The tester's next try
// reads every head, finds that same work in P, and records its silent keep (recordPauseStopKept):
// the controller was last told of the failed read, not of the work, so the keep takes the row back
// as its own. The round's read then keeps P over the same commit, and its keep tells the
// controller of the work, three notices in all.
//
// Where a silent keep of the row's pod and work leaves the row the controller's whatever reason
// the row holds, the row still reads as the controller's, and the round's keep tells the
// controller nothing: it is left told only of the failed read.
func TestALaunchsSilentKeepOverTheControllersRowOfAFailedReadTakesTheRowBack(t *testing.T) {
	t.Parallel()
	const tester, architect = claim.RoleTester, claim.RoleArchitect
	rig := roundOpenAgainOverTheToldWork(t)
	rig.rt.FailWorkspaceWork(podUpdateIssue, errNotAffirmed)
	rig.answeredRoundEnds(architect, podUpdateRound)
	if notices := rig.notices(); len(notices) != 2 || !strings.Contains(notices[1].Reason, "could not be made") {
		t.Fatalf("the controller was told %+v after the second round's keep, want of the work and then of the read that could not be made", notices)
	}
	if decline := rig.issueDecline("after the failed read"); decline.Reason != pods.DeclineWorkspaceUnread || !decline.Work || !decline.ControllerTold ||
		decline.PodUID != podUpdatePod {
		t.Fatalf("the issue's decline after the failed read is %+v, want the controller's row of P's failed read, which keeps the work the read before it found", decline)
	}

	rig.rt.FailWorkspaceWork(podUpdateIssue, nil)
	rig.turnOpensRound("the round over P to open a third time while the architect's turn runs")
	// The work the first round's read of every head found, which the failed read's row keeps.
	rig.silentKeepAtTheTestersNextTry(runtime.WorkspaceWork{Commits: []string{stoppedPodCommit}, Count: 1}, nil)
	if decline := rig.issueDecline("after the tester's silent keep"); decline.Reason != pods.DeclineUnpushedWork || decline.ControllerTold {
		t.Errorf("the issue's decline after the tester's silent keep is %+v, want the keep's own row of the work, which told the controller nothing", decline)
	}

	rig.answeredRoundEnds(architect, podUpdateRound)
	if made := rig.podDeletions(); len(made) != 0 {
		t.Fatalf("the runtime deleted the pod by %q, want P kept again: the commit is still there", made)
	}
	if kept := loggedMessages(t, rig.logs.String(), stoppedPodKeptLine); len(kept) != 3 {
		t.Fatalf("the keep of P was logged %d times, want once for each round", len(kept))
	}
	notices := rig.notices()
	if len(notices) != 3 {
		t.Fatalf("the controller was told %d times, want three times: the third round's keep found the work, and the controller was last told of the failed read: %+v",
			len(notices), notices)
	}
	if notice := notices[2]; notice.Kind != record.UpdateStalledNotice || notice.Update == nil || notice.Update.Pod != podUpdatePod ||
		len(notice.Update.Waiting) != 1 || notice.Update.Waiting[0].Claim != string(rig.tokens[tester]) ||
		!strings.Contains(notice.Reason, stoppedPodCommit) || strings.Contains(notice.Reason, "could not be made") {
		t.Errorf("the controller's third notice is %+v, want an update-stalled notice of P naming the waiting tester and the work, the commit %s",
			notice, stoppedPodCommit)
	}
}

// roundOpenAgainOverTheToldWork builds a rig in which the tester's launch waits for P's update
// round. The round's read of every head of P's disk finds the commit no bookmark names, so the
// round's keep writes the controller's decline of P and tells the controller of that work
// (recordPodKept), one notice. A turn of the architect, which runs in P, then ends that decline, so
// the sweep opens the round over P again while the turn runs, and the turn ends (turnOpensRound).
// It answers the rig with the round over P open and its ask not yet answered.
func roundOpenAgainOverTheToldWork(t *testing.T) *podUpdateRig {
	t.Helper()
	const tester, architect = claim.RoleTester, claim.RoleArchitect
	floor := floorDrift(t)
	rig, disk := newStoppedPodRig(t, podUpdateRigOptions{}, floor,
		suspendedRole(claim.RoleImplementer, supervise.SuspendedByReleased), readyWorker(tester), readyWorker(architect))
	rig.stoppedInPod(claim.RoleImplementer, podUpdatePod)
	disk.holdUnbookmarked(podUpdatePod, stoppedPodCommit)
	rig.refuseUntilReplaced(tester)
	rig.diesRefused(tester)

	rig.answeredRoundEnds(architect, podUpdateRound)
	rig.wantStoppedPodKept("found work", "launcher, every head")
	if notices := rig.notices(); len(notices) != 1 {
		t.Fatalf("the controller was told %d times after the round's keep, want once: %+v", len(notices), notices)
	}

	rig.turnOpensRound("the round over P to open again while the architect's turn runs")
	return rig
}

// turnOpensRound is a turn of the architect, which runs in P and ends the decline whose last read
// came before it: the sweep opens the round over P while the turn runs, and the turn ends.
func (r *podUpdateRig) turnOpensRound(what string) {
	r.t.Helper()
	const architect = claim.RoleArchitect
	r.clock.advance(time.Minute)
	r.envoyTurn(architect)
	r.awaitSwept(architect, what, func(c supervise.Claim) bool { return c.UpdateRound == podUpdateRound })
	r.handle(architect, supervise.StreamTurnEnd{Claim: r.tokens[architect]})
}

// silentFailedReadOverTheControllersRow follows roundOpenAgainOverTheToldWork, which tells the
// controller of the work in P, with a read of every head of P's disk at the tester's next try that
// could not be made: the launch's silent keep (recordPauseStopKept) moves the row's reason to the
// failed read, tells nobody and leaves the row the controller's, told of the work. It answers the
// rig with the round over P open and its ask not yet answered.
func silentFailedReadOverTheControllersRow(t *testing.T) *podUpdateRig {
	t.Helper()
	rig := roundOpenAgainOverTheToldWork(t)
	rig.silentKeepAtTheTestersNextTry(runtime.WorkspaceWork{}, errNotAffirmed)
	if decline := rig.issueDecline("after the tester's silent keep of a failed read"); decline.Reason != pods.DeclineWorkspaceUnread ||
		!decline.ControllerTold || decline.PodUID != podUpdatePod {
		t.Fatalf("the issue's decline after the tester's silent keep of a failed read is %+v, want the controller's row of P, moved to the failed read and still told", decline)
	}
	return rig
}

// silentKeepAtTheTestersNextTry is the tester's next try at its launch into P, a minute later, once
// a turn has ended the issue's decline of P: the daemon answers a read of every head of P's disk
// (pauseStopCovers), and the launch records its silent keep of the work that read found, or of the
// error it failed with (recordPauseStopKept), at the rig's clock.
func (r *podUpdateRig) silentKeepAtTheTestersNextTry(work runtime.WorkspaceWork, failed error) {
	r.t.Helper()
	const tester = claim.RoleTester
	r.clock.advance(podRoundRetry)
	answer, err := r.s.pauseStopCovers(r.ctx, r.tokens[tester], podUpdateIssue, podUpdatePod)
	if err != nil {
		r.t.Fatalf("the daemon's reading of the stops at the tester's next try: %v", err)
	}
	if answer.Outcome != runtime.PauseStopReadEveryHead {
		r.t.Fatalf("the daemon answered the tester's next try %+v, want a read of every head of P's disk: the architect's turn has ended the decline", answer)
	}
	r.s.recordPauseStopKept(r.ctx, runtime.KeptPod{Claim: r.tokens[tester], Issue: podUpdateIssue, PodUID: podUpdatePod,
		At: r.clock.Now(), Work: work, Err: failed})
}

// issueDecline is the issue's decline as the store holds it (store.Store.IdleDeclineOf), read at
// what.
func (r *podUpdateRig) issueDecline(what string) pods.IdleDecline {
	r.t.Helper()
	decline, err := r.st.IdleDeclineOf(r.ctx, podUpdateProject, podUpdateIssue)
	if err != nil {
		r.t.Fatalf("read the issue's decline %s: %v", what, err)
	}
	return decline
}

// wantPKeptByBothRounds holds the rig to the keep of P by both its rounds: the runtime deleted no
// pod, and the keep of P was logged once for each round.
func (r *podUpdateRig) wantPKeptByBothRounds() {
	r.t.Helper()
	if made := r.podDeletions(); len(made) != 0 {
		r.t.Fatalf("the runtime deleted the pod by %q, want P kept again: the commit is still there", made)
	}
	if kept := loggedMessages(r.t, r.logs.String(), stoppedPodKeptLine); len(kept) != 2 {
		r.t.Fatalf("the keep of P was logged %d times, want once for each round", len(kept))
	}
}

// After silentFailedReadOverTheControllersRow, the controller was told of the work in P, and the
// row's reason is the launch's failed read, which told nobody. The round's read of every head of
// P's disk could not be made either, and P stays: the round's keep tells the controller of the
// read that could not be made, a second notice, whose remedy says that repeating replace_pod will
// not make the same read succeed.
//
// Where the controller's told check compares the row's reason, or where the launch's silent keep
// writes what the controller was told, the row reads as told of the failed read, and the round's
// keep tells the controller nothing.
func TestARoundsFailedReadAfterALaunchsSilentFailedReadTellsTheControllerOfIt(t *testing.T) {
	t.Parallel()
	rig := silentFailedReadOverTheControllersRow(t)
	rig.rt.FailWorkspaceWork(podUpdateIssue, errNotAffirmed)
	rig.answeredRoundEnds(claim.RoleArchitect, podUpdateRound)
	rig.wantPKeptByBothRounds()
	if notices := rig.notices(); len(notices) != 2 || !strings.Contains(notices[1].Reason, "could not be made") {
		t.Fatalf("the controller was told %+v, want of the work and then of the round's read that could not be made: it was told of the work alone before",
			notices)
	}
}

// After silentFailedReadOverTheControllersRow, the controller was told of the work in P, and the
// row's reason is the launch's failed read, which told nobody. The round's read of every head of
// P's disk finds the same commit, and P stays: the controller was told of that work, so the
// round's keep tells it nothing more, one notice in all.
//
// Where the controller's told check compares the row's reason, the row reads as told of the failed
// read, and the round's keep tells the controller of the work a second time.
func TestARoundsReadOfTheToldWorkAfterALaunchsSilentFailedReadTellsTheControllerNothingMore(t *testing.T) {
	t.Parallel()
	rig := silentFailedReadOverTheControllersRow(t)
	rig.answeredRoundEnds(claim.RoleArchitect, podUpdateRound)
	rig.wantPKeptByBothRounds()
	if notices := rig.notices(); len(notices) != 1 {
		t.Fatalf("the controller was told %d times, want once: the second round's keep found the pod and the work it was told of: %+v", len(notices), notices)
	}
}

// After silentFailedReadOverTheControllersRow, another turn of the architect ends the decline of
// the failed read, and the tester's next try reads every head of P's disk and finds the work the
// row holds: that is the work and the reason the controller was told of, so the launch's silent
// keep moves the row's reason back and leaves the row the controller's, still told. The round's
// read then finds the same commit, and P stays: its keep tells the controller nothing more, one
// notice in all.
//
// Where a silent keep reads the controller's row by the row's reason, the failed read it holds
// differs from the keep's, so the keep writes the row again as the architect's, and the round's
// keep tells the controller of the work a second time.
func TestALaunchsSilentKeepOfTheToldWorkAfterItsSilentFailedReadLeavesTheControllerToldOfIt(t *testing.T) {
	t.Parallel()
	rig := silentFailedReadOverTheControllersRow(t)
	rig.turnOf(claim.RoleArchitect)
	// The work the first round's read of every head found, which the failed read's row keeps.
	rig.silentKeepAtTheTestersNextTry(runtime.WorkspaceWork{Commits: []string{stoppedPodCommit}, Count: 1}, nil)
	if decline := rig.issueDecline("after the tester's silent keep of the work"); decline.Reason != pods.DeclineUnpushedWork || !decline.ControllerTold {
		t.Errorf("the issue's decline after the tester's silent keep of the work is %+v, want the controller's row of the work, still told", decline)
	}
	rig.answeredRoundEnds(claim.RoleArchitect, podUpdateRound)
	rig.wantPKeptByBothRounds()
	if notices := rig.notices(); len(notices) != 1 {
		t.Fatalf("the controller was told %d times, want once: the second round's keep found the pod and the work it was told of: %+v", len(notices), notices)
	}
}

// A launch's own act over P, in which an ended pause stopped the implementer, asks the daemon at
// its reading of the stops (pauseStopCovers), which has a launcher read every head of P's disk
// first. A keep the launch hands the daemon of another pod, Q, is no decline of P: P is read again.
// That read finds the commit no bookmark names, so the launch keeps P and hands the daemon the keep
// (recordPauseStopKept): the daemon writes the issue's decline of P, naming P, the work and the
// read's moment, as the architect's and telling no role. The launch's claim waits for P's update
// round and is tried again every minute, and with nothing changed the daemon keeps P now, with no
// read, and says the decline stands. Once a live claim of the issue has had a turn, which can push
// the work, the decline no longer stands, and the daemon has the launcher read every head again: a
// launch's view ends the decline only once that turn has ended (launchDeclineView), and turnOf
// starts the turn and ends it.
//
// Where the answer ignores the decline, every try reads every head of P's disk again.
func TestALaunchsKeepOfAPodAPauseStoppedARoleInStandsUntilSomethingCanChangeItsRead(t *testing.T) {
	t.Parallel()
	const tester = claim.RoleTester
	rig := newPodUpdateRig(t, suspendedRole(claim.RoleImplementer, supervise.SuspendedByReleased), readyWorker(tester))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.stoppedInPod(claim.RoleImplementer, podUpdatePod)
	ask := func(what string, want runtime.PauseStopOutcome) runtime.PauseStopAnswer {
		t.Helper()
		answer, err := rig.s.pauseStopCovers(rig.ctx, rig.tokens[tester], podUpdateIssue, podUpdatePod)
		if err != nil {
			t.Fatalf("the daemon's reading of the stops %s: %v", what, err)
		}
		if answer.Outcome != want {
			t.Fatalf("the daemon answered the launch %+v %s, want the outcome %d", answer, what, want)
		}
		return answer
	}
	keep := func(pod string, work runtime.WorkspaceWork, err error) time.Time {
		t.Helper()
		at := rig.clock.Now()
		rig.s.recordPauseStopKept(rig.ctx, runtime.KeptPod{Claim: rig.tokens[tester], Issue: podUpdateIssue, PodUID: pod, At: at, Work: work, Err: err})
		return at
	}

	ask("before any keep", runtime.PauseStopReadEveryHead)
	keep(podUpdateReplacementPod, runtime.WorkspaceWork{}, errNotAffirmed)
	if _, pod := rig.keptReason(); pod != podUpdateReplacementPod {
		t.Fatalf("the decline row names the pod %q after the keep of Q, want Q, %s", pod, podUpdateReplacementPod)
	}
	ask("after a keep of another pod", runtime.PauseStopReadEveryHead)

	readAt := keep(podUpdatePod, runtime.WorkspaceWork{Head: "e3b0c442", Commits: []string{stoppedPodCommit}, Count: 1}, nil)
	var declinedAt time.Time
	var role string
	if err := rig.pool.QueryRow(rig.ctx, "select declined_at, role from idle_release_declines where issue = $1", podUpdateIssue).Scan(&declinedAt, &role); err != nil {
		t.Fatalf("read the decline row of %s: %v", podUpdateIssue, err)
	}
	if reason, pod := rig.keptReason(); reason != pods.DeclineUnpushedWork || pod != podUpdatePod || !declinedAt.Equal(readAt) || role != string(claim.RoleArchitect) {
		t.Fatalf("the decline row reads %q of pod %q at %s as the %s, want %s of P, %s, at the read's moment %s, as the architect's",
			reason, pod, declinedAt, role, pods.DeclineUnpushedWork, podUpdatePod, readAt)
	}
	if told := rig.architectNotices(record.WorkspaceKeptNotice); len(told) != 0 {
		t.Errorf("the architect was told %+v of the launch's keep, want nothing: the keep is silent", told)
	}
	if answer := ask("with nothing changed since the keep", runtime.PauseStopKeepNow); !strings.Contains(answer.Why, "the issue's decline of the pod stands") ||
		!strings.Contains(answer.Why, "found work that origin lacks") {
		t.Errorf("the daemon keeps P now because %q, want because the issue's decline of P stands over the work its read found", answer.Why)
	}

	rig.turnOf(tester)
	ask("after the tester's turn", runtime.PauseStopReadEveryHead)
}

// A launch's keep of P over a read of every head of its disk that found no path of P that can read
// it records the decline of a pod no path can read (recordPauseStopKept, noReaderDecline), as a
// round's keep of such a pod does: reason workspace_no_reader, one record of the read, and its two
// notices, to the architect and to the controller, queued once for P, so a second keep of P queues
// none. Each copy names the launch and says that the stop covers P, so no person's confirmation
// lets the idle release, an update round or a launch take it (noReaderStopCovered). No timer reads
// P again: past pods.DeclineUnreadRetry the decline is due no retry, and the launch's next try still
// keeps P with no read.
//
// control:_an_ordinary_failed_read: a read that could not be made keeps the silent decline,
// workspace_unread, with no record of the read and no notice; past pods.DeclineUnreadRetry its
// retry is due, and the launch's next try reads every head of P again.
//
// Where the launch's keep records the silent decline of a failed read for a read that found no
// reader, nobody is told, and the next try past the hour reads P again.
func TestALaunchsKeepOfAStoppedPodNoPathCanReadIsToldOnceAndReadOnNoTimer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		err    error
		reason string
	}{
		{name: "no_path_can_read_the_pod", err: launcherNoReaderRead(podUpdateIssue, podUpdatePod), reason: pods.DeclineWorkspaceNoReader},
		{name: "control:_an_ordinary_failed_read", err: errNotAffirmed, reason: pods.DeclineWorkspaceUnread},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const tester = claim.RoleTester
			noReader := tc.reason == pods.DeclineWorkspaceNoReader
			rig := newPodUpdateRig(t, suspendedRole(claim.RoleImplementer, supervise.SuspendedByReleased), readyWorker(tester))
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.stoppedInPod(claim.RoleImplementer, podUpdatePod)
			ask := func(what string) runtime.PauseStopAnswer {
				t.Helper()
				answer, err := rig.s.pauseStopCovers(rig.ctx, rig.tokens[tester], podUpdateIssue, podUpdatePod)
				if err != nil {
					t.Fatalf("the daemon's reading of the stops %s: %v", what, err)
				}
				return answer
			}
			keep := func() {
				rig.s.recordPauseStopKept(rig.ctx, runtime.KeptPod{Claim: rig.tokens[tester], Issue: podUpdateIssue, PodUID: podUpdatePod,
					At: rig.clock.Now(), Err: tc.err})
			}

			keep()
			if reason, pod := rig.keptReason(); reason != tc.reason || pod != podUpdatePod {
				t.Fatalf("the decline row reads %q of pod %q after the launch's keep, want %s of P", reason, pod, tc.reason)
			}
			rig.clock.advance(podRoundRetry)
			keep()
			records, err := rig.st.WorkspaceReleaseRecords(rig.ctx, podUpdateProject, podUpdateIssue)
			if err != nil {
				t.Fatalf("read the records of %s: %v", podUpdateIssue, err)
			}
			architect := rig.architectNotices(record.WorkspaceNoReaderNotice)
			var controller []record.ControllerNotice
			for _, notice := range rig.notices() {
				if notice.Kind == record.WorkspaceNoReaderNotice {
					controller = append(controller, notice)
				}
			}
			if !noReader {
				if rows := noReaderRows(t, rig.pool, podUpdateIssue); rows != 0 || len(records.Observations) != 0 || len(architect) != 0 || len(controller) != 0 {
					t.Fatalf("workspace-no-reader rows = %d, notices %+v to the architect and %+v to the controller, and records of reads that found no reader %+v; want none: the read could not be made",
						rows, architect, controller, records.Observations)
				}
			} else {
				if rows := noReaderRows(t, rig.pool, podUpdateIssue); rows != 2 {
					t.Fatalf("workspace-no-reader rows after two keeps of P = %d, want the architect's and the controller's, queued once", rows)
				}
				observed := records.Observations
				if len(observed) != 1 || observed[0].PodUID != podUpdatePod || observed[0].Operation != store.PodReleaseUpdateRound ||
					observed[0].Architect.OutboxID == 0 || observed[0].Controller.OutboxID == 0 {
					t.Fatalf("the records of reads that found no reader = %+v, want one of P by the update round's act, with both notices", observed)
				}
				if len(architect) != 1 || len(controller) != 1 {
					t.Fatalf("workspace-no-reader notices queued = %d to the architect and %d to the controller, want one each", len(architect), len(controller))
				}
				for _, reason := range []string{architect[0].Reason, controller[0].Reason} {
					if !strings.Contains(reason, noReaderStopCoveredWords) {
						t.Errorf("the notice of P does not take the stop-covered case (noReaderStopCovered): %q", reason)
					}
				}
				launch := "The launch of " + string(rig.tokens[tester])
				for _, reason := range []string{architect[0].Reason, controller[0].Reason} {
					if !strings.Contains(reason, launch) {
						t.Errorf("the notice reads %q, want it to name the launch: %q", reason, launch)
					}
				}
			}

			if answer := ask("right after the keeps"); answer.Outcome != runtime.PauseStopKeepNow {
				t.Fatalf("the daemon answered the launch %+v right after the keeps, want P kept now with no read", answer)
			}
			rig.clock.advance(pods.DeclineUnreadRetry + time.Minute)
			if due := rig.issueDecline("past the retry").RetryDue(rig.clock.Now()); due == noReader {
				t.Fatalf("the decline's retry is due = %t past %s, want %t", due, pods.DeclineUnreadRetry, !noReader)
			}
			answer := ask("past the hour a failed read waits")
			if !noReader {
				if answer.Outcome != runtime.PauseStopReadEveryHead {
					t.Fatalf("the daemon answered the launch %+v past the retry, want a read of every head of P: the read could not be made", answer)
				}
				return
			}
			if answer.Outcome != runtime.PauseStopKeepNow || !strings.Contains(answer.Why, "no path could read its workspace") {
				t.Fatalf("the daemon answered the launch %+v past the retry, want P kept now because no path could read it: no timer reads it again", answer)
			}
		})
	}
}

// A turn of the tester that started before the launch's read of every head of P, and runs on after
// it, can change P's disk after that read, so the launch's keep records the decline's moment before
// that turn's start (keptMoment). While the turn still runs, the launch's next tries keep P now,
// with no read, so the launch reads no head of P's disk and logs no second keep at Warn
// (internal/runtime/sandbox's pauseStopRead): a read made then would find only what the turn has
// left so far. Once the turn has ended, its start, after the decline's moment, ends the decline,
// and the next try reads every head of P's disk again.
//
// Where the launch reads the decline as the sweep does, the first try while the turn runs reads
// every head again.
func TestALaunchsKeepOfAStoppedPodStandsWhileATurnThatRanAtItsReadRuns(t *testing.T) {
	t.Parallel()
	const tester = claim.RoleTester
	rig := newPodUpdateRig(t, suspendedRole(claim.RoleImplementer, supervise.SuspendedByReleased), readyWorker(tester))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.stoppedInPod(claim.RoleImplementer, podUpdatePod)
	launching := rig.tokens[claim.RoleImplementer]
	ask := func(what string) runtime.PauseStopAnswer {
		t.Helper()
		answer, err := rig.s.pauseStopCovers(rig.ctx, launching, podUpdateIssue, podUpdatePod)
		if err != nil {
			t.Fatalf("the daemon's reading of the stops %s: %v", what, err)
		}
		return answer
	}

	rig.clock.advance(time.Minute)
	rig.envoyTurn(tester)
	turnStart := rig.claimOf(tester).LastTurnStart
	rig.clock.advance(time.Minute)
	rig.s.recordPauseStopKept(rig.ctx, runtime.KeptPod{Claim: launching, Issue: podUpdateIssue, PodUID: podUpdatePod, At: rig.clock.Now(),
		Work: runtime.WorkspaceWork{Head: "e3b0c442", Commits: []string{stoppedPodCommit}, Count: 1}})
	var declinedAt time.Time
	if err := rig.pool.QueryRow(rig.ctx, "select declined_at from idle_release_declines where issue = $1", podUpdateIssue).Scan(&declinedAt); err != nil {
		t.Fatalf("read the decline row of %s: %v", podUpdateIssue, err)
	}
	if !declinedAt.Before(turnStart) {
		t.Fatalf("the decline row's moment is %s, want it before %s, the start of the tester's turn that ran at the read", declinedAt, turnStart)
	}

	for try := range 2 {
		rig.clock.advance(podRoundRetry)
		if answer := ask(fmt.Sprintf("at try %d while the tester's turn runs", try+1)); answer.Outcome != runtime.PauseStopKeepNow ||
			!strings.Contains(answer.Why, "the issue's decline of the pod stands") {
			t.Fatalf("the daemon answered try %d while the tester's turn runs %+v, want P kept now, with no read, because the issue's decline of P stands",
				try+1, answer)
		}
	}

	rig.handle(tester, supervise.StreamTurnEnd{Claim: rig.tokens[tester]})
	if c := rig.claimOf(tester); c.State == supervise.StateWorking {
		t.Fatalf("the tester is %s after its turn ended, want it out of the turn", c.State)
	}
	rig.clock.advance(podRoundRetry)
	if answer := ask("after the tester's turn ended"); answer.Outcome != runtime.PauseStopReadEveryHead {
		t.Fatalf("the daemon answered the try after the tester's turn ended %+v, want a read of every head of P's disk", answer)
	}
}

// A turn of the tester that started before the launch's read of every head of P's disk and ended
// before the daemon recorded the launch's keep ran during the read, and can have pushed what the
// read found, or made more: the keep records the decline's moment before that turn's start
// (keptMoment), so the turn's start ends the decline, and the launch's next try reads every head
// of P's disk again.
//
// Where the moment moves only before a turn still running at the record, it is the read's own,
// after the turn's start, and the next try keeps P now, with no read.
func TestALaunchsKeepOfAStoppedPodEndsForATurnThatRanAtItsReadAndEndedBeforeTheRecord(t *testing.T) {
	t.Parallel()
	const tester = claim.RoleTester
	rig := newPodUpdateRig(t, suspendedRole(claim.RoleImplementer, supervise.SuspendedByReleased), readyWorker(tester))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.stoppedInPod(claim.RoleImplementer, podUpdatePod)
	launching := rig.tokens[claim.RoleImplementer]

	rig.clock.advance(time.Minute)
	rig.envoyTurn(tester)
	turnStart := rig.claimOf(tester).LastTurnStart
	rig.clock.advance(time.Minute)
	readAt := rig.clock.Now()
	rig.clock.advance(time.Minute)
	rig.handle(tester, supervise.StreamTurnEnd{Claim: rig.tokens[tester]})
	if c := rig.claimOf(tester); c.State == supervise.StateWorking || !c.LastTurnEnd.After(readAt) {
		t.Fatalf("the tester is %s with its last turn ended at %s, want it out of the turn, which ended after the read began at %s",
			c.State, c.LastTurnEnd, readAt)
	}
	rig.s.recordPauseStopKept(rig.ctx, runtime.KeptPod{Claim: launching, Issue: podUpdateIssue, PodUID: podUpdatePod, At: readAt,
		Work: runtime.WorkspaceWork{Head: "e3b0c442", Commits: []string{stoppedPodCommit}, Count: 1}})
	var declinedAt time.Time
	if err := rig.pool.QueryRow(rig.ctx, "select declined_at from idle_release_declines where issue = $1", podUpdateIssue).Scan(&declinedAt); err != nil {
		t.Fatalf("read the decline row of %s: %v", podUpdateIssue, err)
	}
	if !declinedAt.Before(turnStart) {
		t.Errorf("the decline row's moment is %s, want it before %s, the start of the tester's turn that ran at the read and ended before the record",
			declinedAt, turnStart)
	}

	rig.clock.advance(podRoundRetry)
	answer, err := rig.s.pauseStopCovers(rig.ctx, launching, podUpdateIssue, podUpdatePod)
	if err != nil {
		t.Fatalf("the daemon's reading of the stops at the launch's next try: %v", err)
	}
	if answer.Outcome != runtime.PauseStopReadEveryHead {
		t.Fatalf("the daemon answered the launch's next try %+v, want a read of every head of P's disk: the tester's turn that ran at the read has ended", answer)
	}
}

// A turn of the architect that started after the launch's read of every head of P's disk and has
// ended, and a turn of the tester that started after the architect's and still runs at the record,
// both started after the read: the keep records the read's own moment (keptMoment), since a turn
// that started after the read owes a read of its own once it has ended (launchDeclineView). So the
// architect's turn, which started between the read and the tester's turn, ends the decline, and the
// launch's next try reads every head of P's disk again while the tester's turn still runs.
//
// Where the moment moves before the start of any turn that runs or ended after the read, whenever
// it started, the moment is after the architect's turn, the decline stands over it, and the next
// try keeps P now, with no read.
func TestALaunchsKeepOfAStoppedPodKeepsTheReadsMomentOverATurnThatStartedAfterTheRead(t *testing.T) {
	t.Parallel()
	const tester, architect = claim.RoleTester, claim.RoleArchitect
	rig := newPodUpdateRig(t, suspendedRole(claim.RoleImplementer, supervise.SuspendedByReleased), readyWorker(tester), readyWorker(architect))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.stoppedInPod(claim.RoleImplementer, podUpdatePod)
	launching := rig.tokens[claim.RoleImplementer]

	rig.clock.advance(time.Minute)
	readAt := rig.clock.Now()
	rig.turnOf(architect)
	between := rig.claimOf(architect).LastTurnStart
	rig.clock.advance(time.Minute)
	rig.envoyTurn(tester)
	later := rig.claimOf(tester).LastTurnStart
	if !between.After(readAt) || !later.After(between) {
		t.Fatalf("the architect's turn started at %s and the tester's at %s, want the architect's after the read began at %s and the tester's after the architect's",
			between, later, readAt)
	}
	rig.clock.advance(time.Minute)
	rig.s.recordPauseStopKept(rig.ctx, runtime.KeptPod{Claim: launching, Issue: podUpdateIssue, PodUID: podUpdatePod, At: readAt,
		Work: runtime.WorkspaceWork{Head: "e3b0c442", Commits: []string{stoppedPodCommit}, Count: 1}})
	var declinedAt time.Time
	if err := rig.pool.QueryRow(rig.ctx, "select declined_at from idle_release_declines where issue = $1", podUpdateIssue).Scan(&declinedAt); err != nil {
		t.Fatalf("read the decline row of %s: %v", podUpdateIssue, err)
	}
	if !declinedAt.Equal(readAt) {
		t.Errorf("the decline row's moment is %s, want the read's own, %s: the turns of the architect, at %s, and of the tester, at %s, started after the read",
			declinedAt, readAt, between, later)
	}

	rig.clock.advance(podRoundRetry)
	answer, err := rig.s.pauseStopCovers(rig.ctx, launching, podUpdateIssue, podUpdatePod)
	if err != nil {
		t.Fatalf("the daemon's reading of the stops at the launch's next try: %v", err)
	}
	if answer.Outcome != runtime.PauseStopReadEveryHead {
		t.Fatalf("the daemon answered the launch's next try %+v while the tester's turn runs, want a read of every head of P's disk: the architect's turn, which started after the read and before the tester's, has ended",
			answer)
	}
}

// A turn of the tester that started and ended before the launch's read of every head of P's disk
// ran before that read, which saw all the turn did: the keep records the read's own moment
// (keptMoment), and the decline stands. The launch's next try keeps P now, with no read of every
// head (runtime.PauseStopKeepNow), and says that the issue's decline of P over that read stands.
//
// Where the moment moves before the start of a turn that ended at any time, it is before the
// tester's turn, whose start then ends the decline, and the next try reads every head of P's disk
// again, as every minute's try would.
func TestALaunchsKeepOfAStoppedPodStandsOverATurnThatEndedBeforeItsRead(t *testing.T) {
	t.Parallel()
	const tester = claim.RoleTester
	rig := newPodUpdateRig(t, suspendedRole(claim.RoleImplementer, supervise.SuspendedByReleased), readyWorker(tester))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.stoppedInPod(claim.RoleImplementer, podUpdatePod)
	launching := rig.tokens[claim.RoleImplementer]

	rig.turnOf(tester)
	ended := rig.claimOf(tester)
	rig.clock.advance(time.Minute)
	readAt := rig.clock.Now()
	if ended.LastTurnStart.IsZero() || ended.LastTurnEnd.IsZero() || !ended.LastTurnEnd.Before(readAt) {
		t.Fatalf("the tester's last turn ran from %s to %s, want a turn that ended before the read began at %s", ended.LastTurnStart, ended.LastTurnEnd, readAt)
	}
	rig.s.recordPauseStopKept(rig.ctx, runtime.KeptPod{Claim: launching, Issue: podUpdateIssue, PodUID: podUpdatePod, At: readAt,
		Work: runtime.WorkspaceWork{Head: "e3b0c442", Commits: []string{stoppedPodCommit}, Count: 1}})
	var declinedAt time.Time
	if err := rig.pool.QueryRow(rig.ctx, "select declined_at from idle_release_declines where issue = $1", podUpdateIssue).Scan(&declinedAt); err != nil {
		t.Fatalf("read the decline row of %s: %v", podUpdateIssue, err)
	}
	if !declinedAt.Equal(readAt) {
		t.Errorf("the decline row's moment is %s, want the read's own, %s: the tester's turn, from %s, ended before the read", declinedAt, readAt, ended.LastTurnStart)
	}

	rig.clock.advance(podRoundRetry)
	answer, err := rig.s.pauseStopCovers(rig.ctx, launching, podUpdateIssue, podUpdatePod)
	if err != nil {
		t.Fatalf("the daemon's reading of the stops at the launch's next try: %v", err)
	}
	if answer.Outcome != runtime.PauseStopKeepNow || !strings.Contains(answer.Why, "the issue's decline of the pod stands") ||
		!strings.Contains(answer.Why, readAt.UTC().Format(time.RFC3339)) {
		t.Fatalf("the daemon answered the launch's next try %+v, want P kept now, with no read of every head, because the issue's decline of P over the read at %s stands",
			answer, readAt.UTC().Format(time.RFC3339))
	}
}

// (e): the stop names P, and the API server's clock runs two minutes ahead of the daemon's, so P's
// creation time is later than the stop's moment. P is covered all the same, and the round keeps it
// over the commit no bookmark names. Once a turn of the tester pushes that commit, the next round
// replaces P over a clean read of every head, and the tester comes back in the pod Q that replaced
// it. The stop does
// not cover Q, before a daemon restart and after it: the round over Q reads through the tester, the
// ordinary read, and replaces Q over the work that read finds, as a round over a drift that breaks
// the pod does.
//
// Where a stop covers a pod made before the stop's moment in place of the pod its uid names, the
// round replaces P over the ordinary read; where a stop covers every pod of its issue, the round
// keeps Q.
func TestAPauseStopCoversThePodItNamesWhateverThePodsCreationTime(t *testing.T) {
	t.Parallel()
	const tester, replacement = claim.RoleTester, podUpdateReplacementPod
	floor := floorDrift(t)
	rig, disk := newStoppedPodRig(t, podUpdateRigOptions{}, floor,
		suspendedRole(claim.RoleImplementer, supervise.SuspendedByReleased), readyWorker(tester))
	stoppedAt := rig.stoppedInPod(claim.RoleImplementer, podUpdatePod)
	disk.madeAt(podUpdatePod, stoppedAt.Add(2*time.Minute))
	disk.holdUnbookmarked(podUpdatePod, stoppedPodCommit)
	rig.answeredRoundEnds(tester, podUpdateRound)
	rig.wantStoppedPodKept("found work", "launcher, every head")

	// A turn of the tester pushes the commit, which ends the keep's decline, so the next sweep
	// opens the round over P again (podDeclineStands).
	rig.turnOf(tester)
	disk.push(podUpdatePod)
	rig.answeredRoundEnds(tester, podUpdateRound)
	if made := rig.podDeletions(); !slices.Equal(made, []string{"ReplacePod"}) {
		t.Fatalf("the runtime deleted P by %q, want one replacement over the clean read of every head", made)
	}
	if got := rig.readScopes(); !slices.Equal(got, []string{"launcher, every head", "launcher, every head"}) {
		t.Fatalf("the pod's workspace was read %q, want the launcher's read of every head before each act on P", got)
	}

	rig.displacedInto(tester, replacement)
	rig.rt.ScriptIssuePod(podUpdateIssue, replacement)
	disk.madeAt(replacement, rig.clock.Now())
	claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
	if err != nil {
		t.Fatal(err)
	}
	pause, err := rig.s.podPauseHolds(rig.ctx, "", claims, rig.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if stops := pause[podUpdateIssue].stops; stops.Covers(replacement) || !stops.Covers(podUpdatePod) {
		t.Fatalf("the stops say %+v of the issue's pods, want P covered and Q not", stops)
	}

	next := rig.restart()
	next.s.log = rig.log
	next.rt.ScriptIssuePod(podUpdateIssue, replacement)
	next.rt.ScriptPodRepository(next.tokens[tester], podUpdateRepo)
	next.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	next.driftsBy(floor)
	logged := len(rig.logs.String())
	next.answeredRoundEnds(tester, supervise.PodRound(replacement))
	if got := next.readScopes(); !slices.Equal(got, []string{"through the " + string(tester)}) {
		t.Errorf("Q's workspace was read %q after the restart, want the ordinary read through the tester", got)
	}
	if made := next.podDeletions(); !slices.Equal(made, []string{"ReplacePod"}) {
		t.Fatalf("the runtime deleted Q by %q after the restart, want one replacement over the ordinary read: no stop covers Q", made)
	}
	replaced := loggedMessages(t, rig.logs.String()[logged:], podUpdateReplacedLine)
	if len(replaced) != 1 {
		t.Fatalf("Q's replacement was logged %d times, want once: %+v", len(replaced), replaced)
	}
	wantRead(t, "Q's replacement's line", replaced[0], replacement, "ordinary", "found work")
}

// (f): the pause's stop of the implementer, a role of P beside the live tester, stays owed through
// the resume: its transaction fails as a broken connection fails it (owedPauseStop), and the
// claim's machine's repair after the resume fails again. The store holds no row of the stop, and
// the round over P counts the owed stop, reads every head of P's disk, and keeps P over the commit
// no bookmark names. Then the same with the stop's record landing between the ordinary read of a
// replacement that found no stop and its last word under the pod's launch turn: the pause stops the
// implementer there, its stop is owed, the pause ends, and the repair lands the stop's row, naming
// P. The last word reads the stops again and refuses the replacement, and says why.
//
// Where the owed stops are left out, the round replaces P over the ordinary read; where the keep and
// the last word weigh no stop, it replaces P in both.
func TestAPauseStopOwedAfterTheResumeCoversThePodItStoppedARoleIn(t *testing.T) {
	t.Parallel()
	const stopped, live = claim.RoleImplementer, claim.RoleTester
	t.Run("the stop is owed at the round's read", func(t *testing.T) {
		t.Parallel()
		floor := floorDrift(t)
		disk := newPodDisk()
		rig, flag, _ := newOwedStopRig(t, podUpdateRigOptions{pod: podFacts{disk: disk}}, readyWorker(stopped), readyWorker(live))
		disk.holdUnbookmarked(podUpdatePod, stoppedPodCommit)
		pause := rig.mustPause(flag)
		rig.stopOwed(stopped, pause)
		rig.resumeLegion(flag, pause)
		rig.repairOwed(stopped)
		rig.wantStopOwed(stopped, pause)
		if pods := rig.stopRowPods(); len(pods) != 0 {
			t.Fatalf("the store holds stop rows naming %q, want none: the stop is owed", pods)
		}
		rig.driftsBy(floor)
		rig.answeredRoundEnds(live, podUpdateRound)
		rig.wantStopOwed(stopped, pause)
		rig.wantStoppedPodKept("found work", "launcher, every head")
	})

	t.Run("the stop's record lands under the launch turn", func(t *testing.T) {
		t.Parallel()
		floor := floorDrift(t)
		rig, flag, stop := newOwedStopRig(t, podUpdateRigOptions{}, readyWorker(stopped), readyWorker(live))
		rig.driftsBy(floor)
		rig.tick()
		rig.awaitAsked(stopped, podUpdateRound)
		rig.awaitAsked(live, podUpdateRound)
		rig.signal(stopped, "a1b2c3d")
		rig.signal(live, "a1b2c3d")
		rig.settleAll()

		rig.underLaunchTurn(rig.rt.HoldReplacePod, "a replacement to find the implementer's stop landed under the pod's launch turn", func() {
			pause := rig.mustPause(flag)
			rig.stopOwed(stopped, pause)
			rig.resumeLegion(flag, pause)
			stop.armed.Store(false)
			rig.repairOwed(stopped)
			if owed := rig.machineOf(stopped).OwedPauseStops(); len(owed) != 0 {
				t.Fatalf("the %s's machine owes %+v after its repair landed, want nothing", stopped, owed)
			}
			if pods := rig.stopRowPods(); !slices.Equal(pods, []string{podUpdatePod}) {
				t.Fatalf("the store holds stop rows naming %q, want the landed stop's naming P", pods)
			}
			if held, err := rig.standingHolds(); err != nil || held != 0 {
				t.Fatalf("the store holds %d holds of the pod that stand (%v), want none: the stop landed after the resume", held, err)
			}
		})

		if made := rig.podDeletions(); len(made) != 0 {
			t.Fatalf("the runtime deleted the pod by %q, want the last word under the launch turn to refuse it: the stop's record landed after the ordinary read", made)
		}
		rig.wantRefusedUnderTurn(backgroundNotDueLine, "a project's pause stopped a role in pod "+podUpdatePod)
		if got := rig.readScopes(); len(got) != 1 || !strings.HasPrefix(got[0], "through the ") {
			t.Errorf("the pod's workspace was read %q, want the one ordinary read through a process before the stop", got)
		}
	})
}

// (i): the stop's row names no pod, as a row written before the store kept a stop's pod names none.
// The first read of the pause's holds binds it to the pod the issue runs, P, and says so; from then
// on the row names P. It covers P, so the round keeps P over the commit no bookmark names, and once
// a turn of the tester pushes the commit the next round replaces P over a clean read of every
// head. The issue's next pod, Q, is not covered: the round over Q reads through the tester and
// replaces Q over the work that read finds, over the drift that breaks it.
//
// Where a stop covers every pod of its issue, the round keeps Q.
func TestAPauseStopThatNamesNoPodCoversThePodTheIssueRunsWhenTheDaemonReadsIt(t *testing.T) {
	t.Parallel()
	const tester, replacement = claim.RoleTester, podUpdateReplacementPod
	floor := floorDrift(t)
	rig, disk := newStoppedPodRig(t, podUpdateRigOptions{}, floor,
		suspendedRole(claim.RoleImplementer, supervise.SuspendedByReleased), readyWorker(tester))
	rig.stoppedInPod(claim.RoleImplementer, "")
	if pods := rig.stopRowPods(); !slices.Equal(pods, []string{"NULL"}) {
		t.Fatalf("the stop rows name %q, want one row that names no pod", pods)
	}
	disk.holdUnbookmarked(podUpdatePod, stoppedPodCommit)
	rig.answeredRoundEnds(tester, podUpdateRound)
	if pods := rig.stopRowPods(); !slices.Equal(pods, []string{podUpdatePod}) {
		t.Fatalf("the stop rows name %q after the round's reads, want the row bound to P, the pod the issue ran", pods)
	}
	if bound := loggedMessages(t, rig.logs.String(), pauseStopsBoundLine); len(bound) != 1 || bound[0]["pod"] != podUpdatePod {
		t.Errorf("the bind of the stop rows was logged %+v, want once, naming P", bound)
	}
	rig.wantStoppedPodKept("found work", "launcher, every head")

	rig.turnOf(tester)
	disk.push(podUpdatePod)
	rig.answeredRoundEnds(tester, podUpdateRound)
	if made := rig.podDeletions(); !slices.Equal(made, []string{"ReplacePod"}) {
		t.Fatalf("the runtime deleted P by %q, want one replacement over the clean read of every head", made)
	}

	rig.displacedInto(tester, replacement)
	rig.rt.ScriptIssuePod(podUpdateIssue, replacement)
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	rig.driftsBy(floor)
	rig.answeredRoundEnds(tester, supervise.PodRound(replacement))
	if made := rig.podDeletions(); !slices.Equal(made, []string{"ReplacePod", "ReplacePod"}) {
		t.Fatalf("the runtime deleted the issue's pods by %q, want P's replacement and then Q's: the stop does not cover Q", made)
	}
	if got := rig.readScopes(); len(got) != 3 || got[2] != "through the "+string(tester) {
		t.Errorf("the pods' workspaces were read %q, want Q's read the ordinary read through the tester", got)
	}
	if pods := rig.stopRowPods(); !slices.Equal(pods, []string{podUpdatePod}) {
		t.Errorf("the stop rows name %q, want the row still bound to P", pods)
	}
}

// recordedScope is the read's scope each record of a replacement the store holds carries, oldest
// first: "allHeads", or "" for a record that carries none (heldRead.AllHeads).
func (r *podUpdateRig) recordedScope() []string {
	r.t.Helper()
	standing, err := r.st.PodReplacements(r.ctx, podUpdateProject)
	if err != nil {
		r.t.Fatal(err)
	}
	scopes := make([]string, 0, len(standing))
	for _, recorded := range standing {
		var fields map[string]any
		if err := json.Unmarshal(recorded.Record, &fields); err != nil {
			r.t.Fatal(err)
		}
		scope := ""
		if fields["allHeads"] == true {
			scope = "allHeads"
		}
		scopes = append(scopes, scope)
	}
	return scopes
}

// finishedAfterARestart restarts the daemon over the standing record of the round's replacement
// of P, whose suspension landed, and answers the line of the round's end the restarted daemon
// writes as that replacement (finishReplacements, roundReplaced).
func (r *podUpdateRig) finishedAfterARestart(member claim.Role) map[string]any {
	r.t.Helper()
	next := r.restart()
	next.s.log = r.log
	next.rt.ScriptSuspendedOver(podUpdatePod)
	next.rt.ScriptIssuePod(podUpdateIssue, "")
	logged := len(r.logs.String())
	next.awaitSwept(member, "its round to end as the recorded replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	finished := loggedMessages(r.t, r.logs.String()[logged:], podUpdateReplacedLine)
	if len(finished) != 1 {
		r.t.Fatalf("the finish after the restart was logged %d times, want once: %+v", len(finished), finished)
	}
	return finished[0]
}

// (j): a replacement by issue of P recorded after the launcher's read of every head, clean, whose
// call then failed after its suspension landed, as a call that ran out of time does: the record
// stands with the read's scope, and the daemon that finishes the replacement after a restart logs
// the read of every head. A record that carries no scope, as records written before the daemon kept
// it carry none, logs the ordinary read.
//
// Where the record drops the scope when it is written or read, the finish logs the ordinary read.
func TestTheFinishOfAReplacementAfterARestartLogsTheScopeOfItsRead(t *testing.T) {
	t.Parallel()
	t.Run("a read of every head", func(t *testing.T) {
		t.Parallel()
		floor := floorDrift(t)
		rig, _ := newStoppedPodRig(t, podUpdateRigOptions{}, floor,
			overFloor(releasedUnasked(claim.RoleImplementer), floor), overFloor(answeredThenSuspended(claim.RoleTester), floor))
		rig.stoppedInPod(claim.RoleImplementer, podUpdatePod)
		rig.rt.FailReplaceIssuePod(context.DeadlineExceeded)
		rig.tick()
		if asked := rig.byIssueAsks(); len(asked) != 1 || asked[0].Method != "ReplaceIssuePod" {
			t.Fatalf("the replacement by issue was asked %+v, want once, let through by its last word", asked)
		}
		if got := rig.readScopes(); !slices.Equal(got, []string{"launcher, every head"}) {
			t.Fatalf("the pod's workspace was read %q, want the launcher's read of every head", got)
		}
		if scopes := rig.recordedScope(); !slices.Equal(scopes, []string{"allHeads"}) {
			t.Errorf("the store holds records of the scopes %q, want the round's one, of the read of every head", scopes)
		}
		wantRead(t, "the finish after the restart", rig.finishedAfterARestart(claim.RoleTester), podUpdatePod, "allHeads", "found no work")
	})

	t.Run("a record with no scope", func(t *testing.T) {
		t.Parallel()
		rig := podlessBreakingRound(t)
		read := workspaceRead{round: podUpdateRound, by: viaIssue, at: rig.clock.Now(), work: roundClean}
		if _, err := rig.s.recordRoundReplacement(rig.ctx, podUpdateIssue, podUpdateRound, podUpdatePod, roundBreakingDrift, read); err != nil {
			t.Fatalf("record the round's replacement by issue: %v", err)
		}
		if scopes := rig.recordedScope(); !slices.Equal(scopes, []string{""}) {
			t.Fatalf("the store holds records of the scopes %q, want one record that carries none", scopes)
		}
		wantRead(t, "the finish after the restart", rig.finishedAfterARestart(claim.RoleImplementer), podUpdatePod, "ordinary", "found no work")
	})
}
