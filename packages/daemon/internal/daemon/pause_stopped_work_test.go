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

const stoppedPodCommit = "6d1e4b2a9c8f7e0d5a3b1c9e8f7d6a5b4c3e2f10"

const launchReplacedLine = "supervise: no role process runs in the pod of this update round, and nothing holds the pod; the launch replaces the pod and starts its role in a new pod"

var errNotAffirmed = errors.New("read " + podUpdateIssue + "'s workspace through launcher legion-legion-484-launcher: the launcher did not make the all-head read a disk a pause holds needs: its reply did not affirm it (a launcher older than that read reads only the work under working copies and bookmarks)")

type podDisk struct {
	mu           sync.Mutex
	unbookmarked map[string][]string
	created      map[string]time.Time
}

func newPodDisk() *podDisk {
	return &podDisk{unbookmarked: map[string][]string{}, created: map[string]time.Time{}}
}

func (d *podDisk) holdUnbookmarked(pod, commit string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.unbookmarked[pod] = append(d.unbookmarked[pod], commit)
}

func (d *podDisk) push(pod string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.unbookmarked, pod)
}

func (d *podDisk) madeAt(pod string, at time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.created[pod] = at
}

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

func (r podRolesRuntime) PodWorkspaceWork(ctx context.Context, issue string, allHeads bool, mergedHeads []string) (runtime.WorkspaceWork, error) {
	work, err := r.Runtime.PodWorkspaceWork(ctx, issue, allHeads, mergedHeads)
	if err != nil || !allHeads || r.disk == nil {
		return work, err
	}
	return r.disk.counted(work, mergedHeads), nil
}

func (r podRolesRuntime) PodCreatedAt(pod string) (time.Time, bool) {
	if r.disk == nil {
		return time.Time{}, false
	}
	r.disk.mu.Lock()
	defer r.disk.mu.Unlock()
	at, made := r.disk.created[pod]
	return at, made
}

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

func overFloor(member podUpdateRole, floor runtime.DriftReason) podUpdateRole {
	member.reasons = runtime.DriftReasons([]runtime.DriftReason{floor}).String()
	return member
}

func newStoppedPodRig(t *testing.T, opts podUpdateRigOptions, floor runtime.DriftReason, roles ...podUpdateRole) (*podUpdateRig, *podDisk) {
	t.Helper()
	disk := newPodDisk()
	opts.pod.disk = disk
	rig := newPodUpdateRigWith(t, opts, roles...)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.driftsBy(floor)
	return rig, disk
}

func (r *podUpdateRig) stoppedInPod(role claim.Role, pod string) time.Time {
	r.t.Helper()
	stoppedAt := podUpdateStart.Add(-20 * time.Minute)
	pause := openLegionPause(r.t, r.pool, stoppedAt.Add(-time.Minute))
	recordPauseStopped(r.t, r.pool, pause, r.tokens[role], podUpdateIssue, role, pod, stoppedAt)
	endLegionPause(r.t, r.pool, pause, podUpdateStart.Add(-time.Minute))
	return stoppedAt
}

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

func (r *podUpdateRig) turnOf(role claim.Role) {
	r.t.Helper()
	r.clock.advance(time.Minute)
	r.envoyTurn(role)
	r.handle(role, supervise.StreamTurnEnd{Claim: r.tokens[role]})
	if c := r.claimOf(role); c.State != supervise.StateIdle {
		r.t.Fatalf("the %s after its turn ended is %s, want it %s", role, c.State, supervise.StateIdle)
	}
}

func (r *podUpdateRig) answeredRoundEnds(asked claim.Role, round string) {
	r.t.Helper()
	r.tick()
	r.awaitAsked(asked, round)
	r.signal(asked, "a1b2c3d")
	r.awaitSwept(asked, "the update round "+round+" to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
}

func wantRead(t *testing.T, what string, line map[string]any, pod, scope, found string) {
	t.Helper()
	if line["workspaceReadPod"] != pod || line["workspaceReadScope"] != scope || line["workspaceRead"] != found {
		t.Errorf("%s names the read %+v, want of pod %s, of scope %s, and that it %s", what, line, pod, scope, found)
	}
}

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

type stoppedPodRoute struct {
	name     string
	members  func(floor runtime.DriftReason) []podUpdateRole
	drive    func(r *podUpdateRig)
	deletion string
	line     string
}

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

	rig.clock.advance(time.Minute)
	rig.envoyTurn(tester)
	rig.sweepsSettled(2)
	if c := rig.claimOf(tester); c.UpdateRound != "" {
		t.Fatalf("a sweep opened %s while the tester's first turn after the keep still ran, want no round", c.UpdateRound)
	}
	if got := len(rig.asks()); got != asked {
		t.Fatalf("the sweeps during the turn queued %d more asks, want none", got-asked)
	}
	rig.handle(tester, supervise.StreamTurnEnd{Claim: rig.tokens[tester]})
	rig.sweepsSettled(2)
	if c := rig.claimOf(tester); c.UpdateRound != "" {
		t.Fatalf("a sweep opened %s after the tester's turn ended, want no round: no turn ends the decline of a pod a pause stopped a role in", c.UpdateRound)
	}
	if got, read := len(rig.asks()), rig.readScopes(); got != asked || len(read) != 1 {
		t.Fatalf("the sweeps after the tester's turn queued %d more asks and read the workspace %q, want no ask and the first round's read alone", got-asked, read)
	}
	rig.answerControllersRound(tester)
	rig.awaitSwept(tester, "the controller's round over P to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if got := len(rig.asks()); got != asked+1 {
		t.Errorf("the controller's round asked %d times, want once", got-asked)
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

func TestANonbreakingRoundStaysClosedThroughATurnOverAPauseStoppedPodsKeep(t *testing.T) {
	t.Parallel()
	const tester = claim.RoleTester
	floor := floorDrift(t)
	rig, disk := newStoppedPodRig(t, podUpdateRigOptions{}, floor,
		suspendedRole(claim.RoleImplementer, supervise.SuspendedByReleased), readyWorker(tester))
	rig.stoppedInPod(claim.RoleImplementer, podUpdatePod)
	disk.holdUnbookmarked(podUpdatePod, stoppedPodCommit)
	rig.answeredRoundEnds(tester, podUpdateRound)
	rig.wantStoppedPodKept("found work", "launcher, every head")
	reason := runtime.DriftReason{Kind: runtime.DriftRoles, Text: "pod lacks another role"}
	if reasons := (runtime.DriftReasons{reason}); reasons.Breaks() || !reasons.OpensRound() {
		t.Fatal("the fixture must select the nonbreaking automatic-round path")
	}
	rig.driftsBy(reason)
	asked := len(rig.asks())
	noRound := func(when string) {
		t.Helper()
		if c := rig.claimOf(tester); c.UpdateRound != "" {
			t.Fatalf("a sweep over drift that does not break the pod opened %s %s, want no round", c.UpdateRound, when)
		}
		if got, read := len(rig.asks()), rig.readScopes(); got != asked || len(read) != 1 {
			t.Fatalf("the sweeps %s queued %d more asks and read the workspace %q, want no ask and the keep's read alone", when, got-asked, read)
		}
	}
	rig.clock.advance(time.Minute)
	rig.envoyTurn(tester)
	rig.sweepsSettled(2)
	noRound("while the tester's turn ran")
	rig.handle(tester, supervise.StreamTurnEnd{Claim: rig.tokens[tester]})
	rig.sweepsSettled(2)
	noRound("after the tester's turn ended")
}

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

func TestALaunchsSilentKeepOfTheWorkTheControllerWasToldOfTellsTheControllerNothingMore(t *testing.T) {
	t.Parallel()
	const architect = claim.RoleArchitect
	rig := roundOpenAgainOverTheToldWork(t)
	rig.silentKeepAtTheTestersNextTry(runtime.WorkspaceWork{Commits: []string{stoppedPodCommit}, Count: 1}, nil)

	rig.awaitAsked(architect, podUpdateRound)
	rig.signal(architect, "a1b2c3d")
	rig.awaitSwept(architect, "the round to read every head of P's disk again and keep P", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.wantPKeptByBothRounds()
	if notices := rig.notices(); len(notices) != 1 {
		t.Fatalf("the controller was told %d times, want once: the second round's keep found the pod and the work it was told of: %+v", len(notices), notices)
	}
}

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
	rig.controllerOpensRoundAfterATurn("the controller's round over P to open a third time")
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

	rig.controllerOpensRoundAfterATurn("the controller's round over P to open again")
	return rig
}

func (r *podUpdateRig) controllerOpensRoundAfterATurn(what string) {
	r.t.Helper()
	const architect = claim.RoleArchitect
	r.turnOf(architect)
	r.noRoundOver("after the architect's turn: no turn ends the decline of a pod a pause stopped a role in", architect)
	newPodUpdateRoute(r.t, r.s, r.sup, quietLogger()).answered(podUpdateIssue, requestedRound)
	r.awaitSwept(architect, what, func(c supervise.Claim) bool { return c.UpdateRound == podUpdateRound })
}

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

func (r *podUpdateRig) issueDecline(what string) pods.IdleDecline {
	r.t.Helper()
	decline, err := r.st.IdleDeclineOf(r.ctx, podUpdateProject, podUpdateIssue)
	if err != nil {
		r.t.Fatalf("read the issue's decline %s: %v", what, err)
	}
	return decline
}

func (r *podUpdateRig) wantPKeptByBothRounds() {
	r.t.Helper()
	if made := r.podDeletions(); len(made) != 0 {
		r.t.Fatalf("the runtime deleted the pod by %q, want P kept again: the commit is still there", made)
	}
	if kept := loggedMessages(r.t, r.logs.String(), stoppedPodKeptLine); len(kept) != 2 {
		r.t.Fatalf("the keep of P was logged %d times, want once for each round", len(kept))
	}
}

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

func TestARoundsReadOfTheToldWorkAfterALaunchsSilentFailedReadTellsTheControllerNothingMore(t *testing.T) {
	t.Parallel()
	rig := silentFailedReadOverTheControllersRow(t)
	rig.answeredRoundEnds(claim.RoleArchitect, podUpdateRound)
	rig.wantPKeptByBothRounds()
	if notices := rig.notices(); len(notices) != 1 {
		t.Fatalf("the controller was told %d times, want once: the second round's keep found the pod and the work it was told of: %+v", len(notices), notices)
	}
}

func TestALaunchsSilentKeepOfTheToldWorkAfterItsSilentFailedReadLeavesTheControllerToldOfIt(t *testing.T) {
	t.Parallel()
	rig := silentFailedReadOverTheControllersRow(t)
	rig.turnOf(claim.RoleArchitect)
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

	rig.turnOf(tester)
	rig.noRoundOver("after the tester's turn: no turn ends the decline of a pod a pause stopped a role in", tester)
	disk.push(podUpdatePod)
	rig.answerControllersRound(tester)
	rig.awaitSwept(tester, "the controller's round over P to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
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
	rig.noRoundOver("after the tester's turn: no turn ends the decline of a pod a pause stopped a role in", tester)
	disk.push(podUpdatePod)
	rig.answerControllersRound(tester)
	rig.awaitSwept(tester, "the controller's round over P to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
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
