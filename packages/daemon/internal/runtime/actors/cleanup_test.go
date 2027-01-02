package actors

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/launcherwire"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sjawhar/legion/atefake"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// spawned is a rig whose issue LEGION-208 has a running actor, with its tester started and each
// of its roles connected, and the actor's owner record and Agent Substrate paths.
func spawned(t *testing.T) (*rig, Owner, atefake.Paths) {
	t.Helper()
	g, owner, paths, _ := spawnedAt(t)
	return g, owner, paths
}

// spawnedAt is spawned with the tester's locator.
func spawnedAt(t *testing.T) (*rig, Owner, atefake.Paths, runtime.Locator) {
	t.Helper()
	g := newRig(t)
	loc, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1))
	if err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	g.rolesConnected(owner.UID)
	paths, err := g.ate.Paths(&ateapi.ObjectRef{Atespace: owner.Atespace, Name: owner.Name})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(paths.Volume); err != nil {
		t.Fatalf("the actor's volume %s: %v", paths.Volume, err)
	}
	return g, owner, paths, loc
}

// idle is spawned with its tester stopped: a delete needs the actor with no role running.
func idle(t *testing.T) (*rig, Owner, atefake.Paths) {
	t.Helper()
	g, owner, paths, loc := spawnedAt(t)
	g.stopRole(loc)
	return g, owner, paths
}

// stopRole stops the locator's generation and waits until its launcher tells that no child runs.
func (g *rig) stopRole(loc runtime.Locator) {
	g.t.Helper()
	if err := g.r.Stop(g.ctx, loc); err != nil {
		g.t.Fatal(err)
	}
	if !testwait.Holds(10*time.Second, 10*time.Millisecond, func() bool {
		state, connected := g.r.launchers.State(loc.Claim, loc.Actor.UID)
		return connected && state.Child == nil
	}) {
		g.t.Fatalf("the launcher of %s still tells a child after its stop", loc.Claim)
	}
}

func (g *rig) answerSavedList(uid string, answer shimwire.LauncherSavedListResult) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.holds[uid] = answer
}

func (g *rig) answerWorkspace(uid string, answer shimwire.WorkspaceWorkResult) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.workspace[uid] = answer
}

// requireKept fails unless the actor, its volume and its live record are all still there.
func (g *rig) requireKept(owner Owner, paths atefake.Paths, after string) {
	g.t.Helper()
	if _, ok := g.actorState(owner); !ok {
		g.t.Fatalf("after %s, Agent Substrate no longer holds actor %s (uid %s), want it kept", after, owner.Name, owner.UID)
	}
	if _, err := os.Stat(paths.Volume); err != nil {
		g.t.Fatalf("after %s, the actor's volume %s: %v, want it kept", after, paths.Volume, err)
	}
	if live := g.owner(owner.Key); live.UID != owner.UID || live.Deleting() {
		g.t.Fatalf("after %s, the owner record is %+v, want the live record of uid %s, not intended deleted", after, live, owner.UID)
	}
}

// requireDeleted fails unless Agent Substrate holds no actor of the name, its volume is gone, and
// its record is closed for reason.
func (g *rig) requireDeleted(owner Owner, paths atefake.Paths, reason DeleteReason) {
	g.t.Helper()
	if _, err := g.client.GetActor(g.ctx, substrate.Ref{Atespace: owner.Atespace, Name: owner.Name}); !errors.Is(err, substrate.ErrGone) {
		g.t.Fatalf("GetActor of the deleted actor %s: %v, want ErrGone", owner.Name, err)
	}
	if _, err := os.Stat(paths.Volume); !errors.Is(err, os.ErrNotExist) {
		g.t.Fatalf("the deleted actor's volume %s: %v, want it gone", paths.Volume, err)
	}
	record, ok := g.owners.record(owner.Name)
	if !ok || !record.closed || record.DeleteReason != reason {
		g.t.Fatalf("the deleted actor's record is %+v (found %t), want it closed for %s", record, ok, reason)
	}
}

// v-saved-report-keeps-disk: an issue actor that holds a saved report with no final answer, a saved
// request its launcher cannot read, or unpushed work keeps its actor and volume through cleanup; the
// daemon alerts naming the issue, and cleanup waits. Once nothing holds it, cleanup deletes the
// actor, its volume is gone, and its record is closed. The control is a cleanup that reads only
// the unpushed work (the saved list skipped): it deletes the actor that holds a saved report.
func TestASavedReportKeepsTheActorAndItsVolumeThroughCleanup(t *testing.T) {
	t.Parallel()
	g, owner, paths := idle(t)
	saved := time.Now().Add(-time.Minute).UTC()
	g.answerSavedList(owner.UID, shimwire.LauncherSavedListResult{Holds: []shimwire.LauncherSavedHold{{Slot: "tester", Key: "turn-7", SavedAt: saved}}})

	err := g.r.CleanupTree(g.ctx, testTree)
	if err == nil || !wait.OnlyWaits(err) || !strings.Contains(err.Error(), "tester/turn-7") {
		t.Fatalf("CleanupTree = %v, want a wait that names the saved report tester/turn-7", err)
	}
	g.requireKept(owner, paths, "a cleanup held by a saved report")
	alerts := g.alerts.all()
	if !slices.ContainsFunc(alerts, func(a string) bool {
		return strings.HasPrefix(a, "actor-cleanup-held "+testIssue+": ") && strings.Contains(a, "tester/turn-7")
	}) {
		t.Fatalf("alerts %q, want an actor-cleanup-held alert naming %s and its saved report", alerts, testIssue)
	}

	var held *runtime.ActorHeldError
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); !errors.As(err, &held) || held.Issue != testIssue || !slices.Equal(held.Keys, []string{"tester/turn-7"}) {
		t.Fatalf("DeleteRescuedIssueActor = %v, want an ActorHeldError of %s naming tester/turn-7", err, testIssue)
	}
	g.requireKept(owner, paths, "a rescued delete held by a saved report")

	g.answerSavedList(owner.UID, shimwire.LauncherSavedListResult{Unread: []string{"request-3.json"}})
	if err := g.r.CleanupTree(g.ctx, testTree); err == nil || !wait.OnlyWaits(err) || !strings.Contains(err.Error(), "request-3.json") {
		t.Fatalf("CleanupTree = %v, want a wait that names the unread request-3.json", err)
	}
	g.requireKept(owner, paths, "a cleanup held by an unread saved request")

	g.answerSavedList(owner.UID, shimwire.LauncherSavedListResult{Error: "the saved directory cannot be read"})
	if err := g.r.CleanupTree(g.ctx, testTree); err == nil || !wait.OnlyWaits(err) || !strings.Contains(err.Error(), "the saved directory cannot be read") {
		t.Fatalf("CleanupTree = %v, want a wait that names the launcher's list error", err)
	}
	g.requireKept(owner, paths, "a cleanup whose saved list failed")

	g.answerSavedList(owner.UID, shimwire.LauncherSavedListResult{})
	if err := g.r.CleanupTree(g.ctx, testTree); err != nil {
		t.Fatalf("CleanupTree with nothing held = %v, want the actor deleted", err)
	}
	g.requireDeleted(owner, paths, DeleteCleanup)
	if _, live, err := g.owners.Live(g.ctx, OwnerIssue, testIssue); err != nil || live {
		t.Fatalf("a live record of %s after its cleanup (%v), want none", testIssue, err)
	}
	if err := g.r.CleanupTree(g.ctx, testTree); err != nil {
		t.Fatalf("a second CleanupTree = %v, want nothing to do", err)
	}
}

// heldDispatch is Dispatch for the launcher's sender of saved reports (agentrun.SendSaved): it
// tells each report it gets on asked, and answers it with its receipt only once release is closed.
type heldDispatch struct {
	asked   chan string
	release chan struct{}
}

const dispatchReceipt = `{"id":"receipt-1","status":"accepted"}`

func (d *heldDispatch) Send(ctx context.Context, key string, _ launcherwire.SavedRequest) (int, string, error) {
	select {
	case d.asked <- key:
	default:
	}
	select {
	case <-d.release:
		return http.StatusOK, dispatchReceipt, nil
	case <-ctx.Done():
		return 0, "", ctx.Err()
	}
}

// idleDaemon is the daemon of the ended agent whose reports the sender sends: it has no turn to take.
type idleDaemon struct{}

func (idleDaemon) TurnEnded(context.Context, journal.End) error { return nil }
func (idleDaemon) Opened(agentrun.Orders)                       {}
func (idleDaemon) Changed(agentrun.State)                       {}

// v-saved-report-keeps-disk, joined: a report that the agent saved on the actor's volume holds the
// operator's delete, sent through the daemon's operator delete route, until the role's sender has
// Dispatch's receipt. The delete then goes on, and Agent Substrate's delete of the actor takes both
// files, the report and its answer, with the volume. The actor's PID 1 lists the saved reports from
// the files on the volume with the launcher's own read (launcher.SavedHolds): the test supplies no
// list. The sender is the launcher's (agentrun.SendSaved), with a Dispatch that holds its answer
// until the test lets it go. Control: a delete that reads no saved list (holds skips
// link.SavedList) deletes the actor while the report has no answer: the route's first answer is 200
// and not 409, and this test fails.
func TestTheDeleteRouteIsHeldBySavedReportUntilDispatchsReceiptThenBothFilesGo(t *testing.T) {
	t.Parallel()
	g, owner, paths := idle(t)
	states := filepath.Join(paths.Volume, "role-states")
	saved := filepath.Join(states, "tester", "agent", "saved")
	journalDir := filepath.Join(states, "tester", "agent", "journal")
	reportFile := filepath.Join(saved, "r1"+launcherwire.SavedRequestSuffix)
	answerFile := filepath.Join(saved, "r1"+launcherwire.SavedAnswerSuffix)
	savedAt := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	report := fmt.Sprintf(`{"v":1,"kind":"report","key":"r1","method":"PUT","path":"/api/v2/issues/%s/runs/a1/reports","body":"{}",`+
		`"issue":%q,"attempt":"a1","launch":1,"binding_id":"b1","session":"s1","saved_at":%q}`, testIssue, testIssue, savedAt.Format(time.RFC3339))
	if err := errors.Join(os.MkdirAll(journalDir, 0o700), os.MkdirAll(saved, 0o700), os.WriteFile(reportFile, []byte(report), 0o600)); err != nil {
		t.Fatal(err)
	}
	kept, err := journal.Open(journalDir, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(kept.NewRun(shimwire.GenerationDir(1)), kept.Close()); err != nil {
		t.Fatal(err)
	}
	g.mu.Lock()
	g.holds[owner.UID] = shimwire.LauncherSavedListResult{} // Control plant: the test supplies the list.
	g.mu.Unlock()

	const token = "operator-delete-token"
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := api.NewServer("127.0.0.1", 0, api.Options{OperatorToken: token, DispatchProject: testProject, Releaser: g.r, Log: quiet})
	deleteByRoute := func() (int, string) {
		request := httptest.NewRequest(http.MethodPost, api.OperatorActorDeleteRoute, strings.NewReader(`{"issue":"`+testIssue+`","rescued":true}`))
		request.Header.Set("Authorization", "Bearer "+token)
		reply := httptest.NewRecorder()
		server.Handler.ServeHTTP(reply, request)
		return reply.Code, reply.Body.String()
	}
	if code, body := deleteByRoute(); code != http.StatusConflict || !strings.Contains(body, api.ActorDeleteHeld) || !strings.Contains(body, "tester/r1") {
		t.Fatalf("the delete route before the report was sent answered %d %s, want 409 %s naming tester/r1", code, body, api.ActorDeleteHeld)
	}
	g.requireKept(owner, paths, "a delete held by a saved report")

	dispatch := &heldDispatch{asked: make(chan string, 1), release: make(chan struct{})}
	sent := make(chan error, 1)
	go func() {
		settings := agentrun.Settings{Journal: journalDir, Saved: saved, LoginMade: savedAt.Add(-time.Minute), Log: quiet}
		sent <- agentrun.SendSaved(g.ctx, settings, func(string) (agentrun.Daemon, error) { return idleDaemon{}, nil }, dispatch)
	}()
	select {
	case key := <-dispatch.asked:
		if key != "r1" {
			t.Fatalf("Dispatch got the saved report %q, want r1", key)
		}
	case err := <-sent:
		t.Fatalf("the sender ended with %v before it sent the saved report", err)
	case <-time.After(30 * time.Second):
		t.Fatal("the sender has not sent the saved report to Dispatch after 30s")
	}
	if code, body := deleteByRoute(); code != http.StatusConflict || !strings.Contains(body, "tester/r1") {
		t.Fatalf("the delete route while Dispatch has not answered answered %d %s, want 409 naming tester/r1", code, body)
	}
	g.requireKept(owner, paths, "a delete while Dispatch has not answered the saved report")

	close(dispatch.release)
	select {
	case err := <-sent:
		if err != nil {
			t.Fatalf("the sender after Dispatch's receipt = %v, want nil", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the sender has not ended 30s after Dispatch's receipt")
	}
	data, err := os.ReadFile(answerFile)
	if err != nil {
		t.Fatalf("the answer beside the saved report: %v, want Dispatch's receipt", err)
	}
	if answer, err := agentrun.DecodeSavedAnswer(data); err != nil || answer.Status != http.StatusOK || answer.Body != dispatchReceipt {
		t.Fatalf("the answer beside the saved report is %+v (%v), want Dispatch's receipt", answer, err)
	}

	if code, body := deleteByRoute(); code != http.StatusOK || !strings.Contains(body, `"deleted":true`) {
		t.Fatalf("the delete route after Dispatch's receipt answered %d %s, want 200 with the actor deleted", code, body)
	}
	for _, file := range []string{reportFile, answerFile} {
		if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("after the delete, %s: %v, want it gone with the actor's volume", file, err)
		}
	}
	g.requireDeleted(owner, paths, DeleteRescued)
}

// Unpushed work holds a cleanup, and not a rescued delete: an operator's rescue says that the work
// is saved elsewhere. The control is a rescued delete that reads the saved list no more: it deletes
// the actor that holds a saved report (TestASavedReportKeepsTheActorAndItsVolumeThroughCleanup).
func TestUnpushedWorkHoldsACleanupAndNotARescuedDelete(t *testing.T) {
	t.Parallel()
	g, owner, paths := idle(t)
	g.answerWorkspace(owner.UID, shimwire.WorkspaceWorkResult{Changed: true})
	err := g.r.CleanupTree(g.ctx, testTree)
	if err == nil || !wait.OnlyWaits(err) || !strings.Contains(err.Error(), "unpushed work") {
		t.Fatalf("CleanupTree = %v, want a wait for the unpushed work", err)
	}
	g.requireKept(owner, paths, "a cleanup held by unpushed work")

	g.answerWorkspace(owner.UID, shimwire.WorkspaceWorkResult{Count: 2, Commits: []string{strings.Repeat("a", 40), strings.Repeat("b", 40)}})
	if err := g.r.CleanupTree(g.ctx, testTree); err == nil || !wait.OnlyWaits(err) || !strings.Contains(err.Error(), "2 commits") {
		t.Fatalf("CleanupTree = %v, want a wait for the two unpushed commits", err)
	}
	g.requireKept(owner, paths, "a cleanup held by unpushed commits")

	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err != nil {
		t.Fatalf("DeleteRescuedIssueActor = %v, want the actor deleted: a rescue reads no unpushed work", err)
	}
	g.requireDeleted(owner, paths, DeleteRescued)
}

// An actor whose launcher is not connected cannot list its saved reports, so it is held.
func TestAnActorWhoseLauncherIsNotConnectedIsHeld(t *testing.T) {
	t.Parallel()
	g, owner, paths := spawned(t)
	link := g.r.links.Link(owner.UID, owner.UID)
	if link == nil {
		t.Fatal("the running actor has no launcher link")
	}
	link.Close()
	var held *runtime.ActorHeldError
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); !errors.As(err, &held) || !strings.Contains(held.Reason, "not connected") {
		t.Fatalf("DeleteRescuedIssueActor = %v, want an ActorHeldError for a launcher that is not connected", err)
	}
	g.requireKept(owner, paths, "a rescued delete of an actor with no launcher link")
}

// A delete that Agent Substrate stopped halfway leaves the actor in DELETING, perhaps with its
// volume, and the owner record intended deleted and not closed. The next DeleteRescuedIssueActor
// sends DeleteActor again, which finishes it, and closes the record. Once the record is closed the
// issue has no actor, and a call returns runtime.ErrNoActor, as for an issue that never had one.
//
// Control: a DeleteRescuedIssueActor that takes no live record as nothing to delete returns nil for
// the issue with neither.
func TestTheNextRescuedDeleteFinishesOneThatStoppedHalfway(t *testing.T) {
	t.Parallel()
	g, owner, paths := idle(t)
	if err := g.ate.SetNodeError("local", status.Error(codes.Unavailable, "the node does not answer")); err != nil {
		t.Fatal(err)
	}
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err == nil || !strings.Contains(err.Error(), "the node does not answer") {
		t.Fatalf("DeleteRescuedIssueActor whose delete stopped halfway = %v, want that error", err)
	}
	if actor, held := g.actorState(owner); !held || actor.State != substrate.StateDeleting {
		t.Fatalf("Agent Substrate's actor after the halfway delete = %+v (held %t), want it held in DELETING", actor, held)
	}
	if _, err := os.Stat(paths.Volume); err != nil {
		t.Fatalf("the volume of the actor in DELETING %s: %v, want it still there", paths.Volume, err)
	}
	if record, live, err := g.owners.Live(g.ctx, OwnerIssue, testIssue); err != nil || !live || !record.Deleting() {
		t.Fatalf("the record of %s after the halfway delete = %+v (live %t, %v), want it live and intended deleted", testIssue, record, live, err)
	}

	if err := g.ate.SetNodeError("local", nil); err != nil {
		t.Fatal(err)
	}
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err != nil {
		t.Fatalf("the next DeleteRescuedIssueActor = %v, want it to finish the delete", err)
	}
	g.requireDeleted(owner, paths, DeleteRescued)

	for _, issue := range []string{testIssue, "LEGION-999"} {
		if err := g.r.DeleteRescuedIssueActor(g.ctx, issue); !errors.Is(err, runtime.ErrNoActor) {
			t.Errorf("DeleteRescuedIssueActor(%s) with no actor and no volume = %v, want runtime.ErrNoActor", issue, err)
		}
	}
}

// The review's round-2 finding 3: a delete closes its actor's admission before it reads the actor,
// and a delete that stopped halfway reads the actor again in full on its retry. While the first
// delete reads the saved-report list, a role's hello is refused (refuseFenced); once the call ends
// the admission opens again. That delete's DeleteActor fails before it reaches Agent Substrate, so
// the record is intended deleted and the actor still runs. A report saved in that window holds the
// retry, and so does an actor whose launcher is no longer connected: what cannot be read holds. The
// control reads the actor before it closes any admission, and on a retry reads it only while its
// launchers are connected: the role's hello is admitted during the reads, and the retry deletes
// the actor it could not read.
func TestADeleteClosesItsActorsAdmissionBeforeItReadsAndReadsAgainOnARetry(t *testing.T) {
	t.Parallel()
	g, owner, paths := idle(t)
	refusals := make(chan string, 1)
	g.mu.Lock()
	g.savedListing = func(actor substrate.Actor, token string) {
		g.mu.Lock()
		g.savedListing = nil
		g.mu.Unlock()
		conn, refusal := g.hello(shimwire.LauncherHello{Token: token, Sandbox: actor.Name, PodUID: actor.UID, Role: string(claim.RoleTester),
			LauncherID: "role-tester-late-" + actor.UID, ActivationUID: actor.ActivationUID, CredentialWait: true})
		if conn != nil {
			// Admitted, as the control admits it: the hello plays the tester's launcher, with no child.
			go func() {
				_ = shimwire.NewWriter(conn).WriteFrame(shimwire.LauncherState{})
				for reader := shimwire.NewReader(conn); ; {
					if _, err := reader.ReadLine(); err != nil {
						return
					}
				}
			}()
		}
		refusals <- refusal
	}
	g.mu.Unlock()
	g.ate.FailNext("DeleteActor", codes.Unavailable)
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err == nil || !strings.Contains(err.Error(), "injected DeleteActor failure") {
		t.Fatalf("DeleteRescuedIssueActor whose DeleteActor failed = %v, want that failure", err)
	}
	select {
	case refusal := <-refusals:
		if refusal != refuseFenced {
			t.Errorf("a role's hello while the delete read the saved-report list = refusal %q, want %q", refusal, refuseFenced)
		}
	default:
		t.Fatal("the delete read no saved-report list")
	}
	if g.r.isFenced(owner.UID) {
		t.Fatal("the actor's admission is still closed after the delete returned")
	}
	if _, held := g.actorState(owner); !held {
		t.Fatal("Agent Substrate no longer holds the actor whose DeleteActor failed")
	}
	if record, live, err := g.owners.Live(g.ctx, OwnerIssue, testIssue); err != nil || !live || !record.Deleting() {
		t.Fatalf("the record of %s after the failed DeleteActor = %+v (live %t, %v), want it live and intended deleted", testIssue, record, live, err)
	}

	requireHeld := func(what, want string) {
		t.Helper()
		var held *runtime.ActorHeldError
		err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue)
		if !errors.As(err, &held) || !strings.Contains(err.Error(), want) {
			t.Fatalf("the retried DeleteRescuedIssueActor with %s = %v, want an ActorHeldError naming %q", what, err, want)
		}
		if _, ok := g.actorState(owner); !ok {
			t.Fatalf("after the retry with %s, Agent Substrate no longer holds actor %s, want it kept", what, owner.Name)
		}
		if _, err := os.Stat(paths.Volume); err != nil {
			t.Fatalf("after the retry with %s, the actor's volume %s: %v, want it kept", what, paths.Volume, err)
		}
		if record, live, err := g.owners.Live(g.ctx, OwnerIssue, testIssue); err != nil || !live || record.UID != owner.UID {
			t.Fatalf("after the retry with %s, the record of %s = %+v (live %t, %v), want it live", what, testIssue, record, live, err)
		}
	}
	g.answerSavedList(owner.UID, shimwire.LauncherSavedListResult{Holds: []shimwire.LauncherSavedHold{{Slot: "tester", Key: "turn-late", SavedAt: time.Now().UTC()}}})
	requireHeld("a report saved after the failed DeleteActor", "tester/turn-late")

	g.answerSavedList(owner.UID, shimwire.LauncherSavedListResult{})
	link := g.r.links.Link(owner.UID, owner.UID)
	if link == nil {
		t.Fatal("the actor has no launcher link")
	}
	link.Close()
	requireHeld("the actor's launcher no longer connected", "not connected")
}

// A delete whose reply was lost after Agent Substrate committed it leaves the record intended
// deleted and the actor gone. The next DeleteRescuedIssueActor reads the actor again, whose
// launchers here still answer (with none connected it would be held), and sends DeleteActor again,
// which answers NotFound for the record's UID; the call closes the record all the same, so the
// issue's next actor can be reserved.
//
// Control: a delete that leaves the record open when DeleteActor answers NotFound. The issue can
// then never have an actor again, since each reserve answers ErrOwnerDeleting.
func TestARescuedDeleteClosesTheRecordWhenDeleteActorFindsTheActorGone(t *testing.T) {
	t.Parallel()
	g, owner, paths := idle(t)
	g.loseDelete.Store(true)
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err == nil || !strings.Contains(err.Error(), "reply of DeleteActor was lost") {
		t.Fatalf("DeleteRescuedIssueActor whose delete lost its reply = %v, want that error", err)
	}
	if _, held := g.actorState(owner); held {
		t.Fatal("Agent Substrate still holds the actor whose delete committed")
	}
	if record, live, err := g.owners.Live(g.ctx, OwnerIssue, testIssue); err != nil || !live || !record.Deleting() {
		t.Fatalf("the record of %s after the lost reply = %+v (live %t, %v), want it live and intended deleted", testIssue, record, live, err)
	}
	if err := g.client.DeleteActor(g.ctx, substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}); !errors.Is(err, substrate.ErrGone) {
		t.Fatalf("DeleteActor of uid %s after the committed delete = %v, want NotFound (substrate.ErrGone)", owner.UID, err)
	}

	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err != nil {
		t.Fatalf("the next DeleteRescuedIssueActor, whose DeleteActor answers NotFound = %v, want it to close the record", err)
	}
	g.requireDeleted(owner, paths, DeleteRescued)
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); !errors.Is(err, runtime.ErrNoActor) {
		t.Errorf("DeleteRescuedIssueActor(%s) after its record closed = %v, want runtime.ErrNoActor", testIssue, err)
	}

	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatalf("spawn of the issue's next actor = %v, want its record reserved and the actor started", err)
	}
	next := g.owner(testIssue)
	if next.UID == "" || next.UID == owner.UID || next.Deleting() {
		t.Fatalf("the issue's next record = %+v, want the live record of a new actor (the old uid was %s)", next, owner.UID)
	}
	if _, held := g.actorState(next); !held {
		t.Fatalf("Agent Substrate holds no actor of the issue's next record %+v", next)
	}
}

// A delete whose reply was lost leaves the record intended deleted. The next daemon's replay at its
// start sends that delete again, guarded by the record's UID, before any later delete request: Agent
// Substrate answers NotFound for the UID, the replay closes the record, and the issue's next spawn
// reserves a new actor. Control: TestARescuedDeleteClosesTheRecordWhenDeleteActorFindsTheActorGone,
// which sends the second delete itself.
func TestTheReplayAtStartFinishesADeleteWhoseReplyWasLost(t *testing.T) {
	t.Parallel()
	g, owner, paths := idle(t)
	g.loseDelete.Store(true)
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err == nil || !strings.Contains(err.Error(), "reply of DeleteActor was lost") {
		t.Fatalf("DeleteRescuedIssueActor whose delete lost its reply = %v, want that error", err)
	}
	if record, live, err := g.owners.Live(g.ctx, OwnerIssue, testIssue); err != nil || !live || !record.Deleting() {
		t.Fatalf("the record of %s after the lost reply = %+v (live %t, %v), want it live and intended deleted", testIssue, record, live, err)
	}
	if err := g.r.ReplayTransitions(g.ctx, time.Minute); err != nil {
		t.Fatalf("the replay at the daemon's start of a delete whose reply was lost = %v, want the record closed", err)
	}
	g.requireDeleted(owner, paths, DeleteRescued)
	if _, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1)); err != nil {
		t.Fatalf("spawn of the issue's next actor after the replay = %v, want its record reserved and the actor started", err)
	}
	if next := g.owner(testIssue); next.UID == "" || next.UID == owner.UID || next.Deleting() {
		t.Fatalf("the issue's next record = %+v, want the live record of a new actor (the old uid was %s)", next, owner.UID)
	}
}

// A record whose CreateActor got no response holds the request ID of that create. Cleanup sends
// the same create, with the same ID, again: Agent Substrate answers with the actor that the first
// create made, so the record binds its UID, and cleanup deletes the actor, which never ran, with
// nothing read. The owner reads no actor to learn what became of the create.
//
// Control: a create of the same name with another request ID is ErrExists, so only the recorded ID
// binds the actor that the first create made.
func TestCleanupSendsTheRecordedCreateAgainAndDeletesTheActorItBinds(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	reserved, _, err := g.owners.Reserve(g.ctx, Owner{Atespace: atespaceOf(testProject), Name: "legion-208-abcdefgh", RequestID: uuid.NewString(),
		Kind: OwnerIssue, Key: testIssue, Template: issueTemplate})
	if err != nil {
		t.Fatal(err)
	}
	first, err := g.client.CreateActor(g.ctx, reserved.Atespace, reserved.Name, reserved.Template, reserved.RequestID)
	if err != nil {
		t.Fatalf("the create whose response the daemon never read: %v", err)
	}
	if _, err := g.client.CreateActor(g.ctx, reserved.Atespace, reserved.Name, reserved.Template, uuid.NewString()); !errors.Is(err, substrate.ErrExists) {
		t.Fatalf("control: a create of %s with another request ID = %v, want ErrExists", reserved.Name, err)
	}
	before := g.reads.Load()
	if err := g.r.CleanupTree(g.ctx, testTree); err != nil {
		t.Fatalf("CleanupTree of a record whose create got no response = %v, want its actor bound and deleted", err)
	}
	record, ok := g.owners.record(reserved.Name)
	if !ok || !record.closed || record.UID != first.UID || record.DeleteReason != DeleteCleanup {
		t.Fatalf("the record is %+v (found %t), want it bound to uid %s and closed for cleanup", record, ok, first.UID)
	}
	if _, err := g.client.GetActor(g.ctx, substrate.Ref{Atespace: reserved.Atespace, Name: reserved.Name}); !errors.Is(err, substrate.ErrGone) {
		t.Fatalf("GetActor of the deleted actor %s: %v, want ErrGone", reserved.Name, err)
	}
	if reads := g.reads.Load() - before; reads != 0 {
		t.Fatalf("the cleanup read actor state %d times, want none", reads)
	}
}

// A create that Agent Substrate refuses is aborted: cleanup closes its record with no actor, and
// reads no actor to learn why. Control: TestCleanupSendsTheRecordedCreateAgainAndDeletesTheActorItBinds,
// whose create Agent Substrate answers, binds and deletes the actor instead.
func TestCleanupClosesTheRecordOfARefusedCreate(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	reserved, _, err := g.owners.Reserve(g.ctx, Owner{Atespace: atespaceOf(testProject), Name: "legion-208-abcdefgh", RequestID: uuid.NewString(),
		Kind: OwnerIssue, Key: testIssue, Template: "no-such-template"})
	if err != nil {
		t.Fatal(err)
	}
	before := g.reads.Load()
	if err := g.r.CleanupTree(g.ctx, testTree); err != nil {
		t.Fatalf("CleanupTree of a record whose create is refused = %v, want the record closed", err)
	}
	if record, ok := g.owners.record(reserved.Name); !ok || !record.closed || record.UID != "" {
		t.Fatalf("the record is %+v (found %t), want it closed with no UID", record, ok)
	}
	if reads := g.reads.Load() - before; reads != 0 {
		t.Fatalf("the cleanup read actor state %d times, want none", reads)
	}
}

// A record with no UID and no request ID is one that only a daemon before migration 20270102030745
// can leave, and none writes an actor owner record; the table takes one, so that a daemon rolled back
// to the release before still writes its records. Cleanup sends no create for it: the actor client
// refuses a create with no request ID and sends nothing, so the create is aborted, and the record is
// closed with no actor. Control: TestCleanupSendsTheRecordedCreateAgainAndDeletesTheActorItBinds,
// whose record holds its request ID, binds and deletes the actor its create made.
func TestCleanupClosesARecordWithNoRequestIDAndSendsNoCreate(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	reserved, _, err := g.owners.Reserve(g.ctx, Owner{Atespace: atespaceOf(testProject), Name: "legion-208-abcdefgh", RequestID: uuid.NewString(),
		Kind: OwnerIssue, Key: testIssue, Template: issueTemplate})
	if err != nil {
		t.Fatal(err)
	}
	g.owners.mu.Lock()
	g.owners.byName(reserved.Atespace, reserved.Name).RequestID = ""
	g.owners.mu.Unlock()
	before := g.reads.Load()
	if err := g.r.CleanupTree(g.ctx, testTree); err != nil {
		t.Fatalf("CleanupTree of a record with no request ID = %v, want the record closed", err)
	}
	if record, ok := g.owners.record(reserved.Name); !ok || !record.closed || record.UID != "" {
		t.Fatalf("the record is %+v (found %t), want it closed with no UID", record, ok)
	}
	if _, err := g.client.GetActor(g.ctx, substrate.Ref{Atespace: reserved.Atespace, Name: reserved.Name}); !errors.Is(err, substrate.ErrGone) {
		t.Fatalf("GetActor of %s: %v, want ErrGone: no create was sent", reserved.Name, err)
	}
	if reads := g.reads.Load() - before; reads != 0 {
		t.Fatalf("the cleanup read actor state %d times, want none", reads)
	}
}

// A role of a slot that a later adoption added to the actor's launcher, a plan agent's, holds the
// delete of its actor while it runs, as a role of the issue does. The control is the delete once it
// stopped.
func TestARunningPlanAgentsSlotHoldsTheDeleteOfItsActor(t *testing.T) {
	t.Parallel()
	g := newRig(t, func(o *Options) {
		o.PlanAgents = func(context.Context, string) (map[claim.Agent]claim.Role, error) {
			return map[claim.Agent]claim.Role{"reviewer-2": claim.RoleReviewer}, nil
		}
	})
	tester, err := g.r.Spawn(g.ctx, g.spec(testIssue, claim.RoleTester, 1))
	if err != nil {
		t.Fatal(err)
	}
	owner := g.owner(testIssue)
	g.rolesConnected(owner.UID)
	g.stopRole(tester)
	agent := g.spec(testIssue, claim.RoleReviewer, 1)
	agent.Claim = g.claimOf(testIssue, "reviewer-2")
	loc, err := g.r.Spawn(g.ctx, agent)
	if err != nil {
		t.Fatalf("the spawn of the plan agent reviewer-2 = %v, want its slot added to the live actor", err)
	}
	var held *runtime.ActorHeldError
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); !errors.As(err, &held) || !strings.Contains(held.Reason, "reviewer-2 runs generation 1") {
		t.Fatalf("DeleteRescuedIssueActor while reviewer-2 runs = %v, want an ActorHeldError naming reviewer-2 and its generation 1", err)
	}
	g.stopRole(loc)
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err != nil {
		t.Fatalf("control: DeleteRescuedIssueActor once reviewer-2 stopped = %v, want the actor deleted", err)
	}
}

// A role that runs in an actor holds its delete: a cleanup and a rescued delete each need the actor
// with no role running, so that no agent writes a saved report during the delete. Control: the same
// actor with its tester stopped is deleted (TestUnpushedWorkHoldsACleanupAndNotARescuedDelete).
func TestARunningRoleHoldsTheDeleteOfItsActor(t *testing.T) {
	t.Parallel()
	g, owner, paths, loc := spawnedAt(t)
	var held *runtime.ActorHeldError
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); !errors.As(err, &held) || !strings.Contains(held.Reason, "runs generation 1") {
		t.Fatalf("DeleteRescuedIssueActor while the tester runs = %v, want an ActorHeldError naming its generation 1", err)
	}
	g.requireKept(owner, paths, "a rescued delete while the tester runs")
	if err := g.r.CleanupTree(g.ctx, testTree); err == nil || !wait.OnlyWaits(err) || !strings.Contains(err.Error(), "runs generation 1") {
		t.Fatalf("CleanupTree while the tester runs = %v, want a wait naming its generation 1", err)
	}
	g.requireKept(owner, paths, "a cleanup while the tester runs")
	g.stopRole(loc)
	if err := g.r.DeleteRescuedIssueActor(g.ctx, testIssue); err != nil {
		t.Fatalf("control: DeleteRescuedIssueActor once the tester stopped = %v, want the actor deleted", err)
	}
	g.requireDeleted(owner, paths, DeleteRescued)
}
