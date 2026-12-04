package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A daemon whose runtime runs no pod — the tmux runtime, whose runtime implements none of
// runtime.ProjectPods — refuses the release, a dry run included, before anything of it acts: the
// mark is not set, so the daemon goes on starting what it starts.
func TestProjectReleaseRefusesARuntimeThatRunsNoPod(t *testing.T) {
	t.Parallel()
	mark := &projectRelease{}
	r := &projectReleaser{ctx: context.Background(), project: "legion", mark: mark, defaultBound: time.Minute, now: time.Now, log: quietLogger()}
	for _, dryRun := range []bool{false, true} {
		if _, started, err := r.Start(context.Background(), 0, dryRun); !errors.Is(err, api.ErrProjectReleaseRunsNoPod) || started {
			t.Fatalf("Start(dryRun %v) on a runtime with no pods = started %v, %v; want the tmux refusal", dryRun, started, err)
		}
	}
	if mark.held() {
		t.Fatal("the refused release set the mark")
	}
	if round := r.AskRound(); round != "" {
		t.Fatalf("the refused release asks under %q, want no round", round)
	}
}

// pausePreCheckSkipped is the real store with the release's first read of the pause answering no
// refusal, as when a pause commits between that read and the release's own transaction: what then
// refuses the release is the transaction's read (store.StartProjectRelease).
type pausePreCheckSkipped struct{ releasingStore }

func (pausePreCheckSkipped) PauseRefusesProjectRelease(context.Context, string, string) error {
	return nil
}

// Over the real store: the release, a dry run included, answers a
// *store.ProjectPausedError while the project is paused, and again after the resume while the pod
// the pause stopped is still held, naming that pod and the claim of it the pause stopped. A queued
// tester of the pod, a claim that may run, keeps the pod needed after the resume, so no release of
// an unused held pod ends that hold here. Each refusal comes before anything of the release acts:
// the mark is not set, no Sandbox is listed, read, stopped or deleted, no release is recorded, and
// the stopped claim stays as the pause left it. A pause that commits between the release's first
// read and its transaction is refused there, and the mark the release set is cleared again. Once
// the last hold has ended at a role's ready, the release is taken, and deletes the pod.
func TestAProjectReleaseIsRefusedWhileAPauseHoldsTheProject(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	st := outboxTreeStore(t, isolatedOutboxPool(t))
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	running := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer,
		Generation: 1, Session: "ses_implementer", State: supervise.StateIdle}
	if err := st.PutClaim(ctx, running); err != nil {
		t.Fatal(err)
	}
	paused, asked, err := st.Pause(ctx, store.PauseRequest{Project: "LEGION", By: store.PauseActor{Kind: store.PauseByOperator},
		Reason: "a provider outage", At: time.Now(), StopRow: pause.StopRow})
	if err != nil || len(asked) != 1 {
		t.Fatalf("pause = %d stops asked, %v; want the implementer's", len(asked), err)
	}
	// The pause's stop of the implementer, as its stop transaction leaves it: the claim stored
	// suspended by `released`, and its pod held.
	stopped := running
	stopped.State, stopped.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByReleased
	if err := st.PutClaim(ctx, stopped); err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := store.LockIssueForPause(ctx, tx, "LEGION-208"); err != nil {
			return err
		}
		_, err := store.OpenPausePodHoldTx(ctx, tx, paused, "LEGION-208", time.Now())
		return err
	}); err != nil {
		t.Fatalf("hold the pod of LEGION-208: %v", err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-208", Kind: runtime.ProjectSandboxIssue,
		Issue: "LEGION-208", Tree: "LEGION-208", PodUID: "uid-208", ConfiguredImage: true}}}
	mark := &projectRelease{}
	r := testReleaser(ctx, mark, releasingStore{st}, sup, pods)

	refused := func(when string, wantPaused bool, dryRuns ...bool) {
		t.Helper()
		for _, dryRun := range dryRuns {
			_, started, err := r.Start(ctx, time.Second, dryRun)
			var held *store.ProjectPausedError
			if !errors.As(err, &held) || started || held.Paused != wantPaused || wantPaused && held.Pause.ID != paused.ID ||
				len(held.Held) != 1 || held.Held[0].Issue != "LEGION-208" || !slices.Equal(held.Held[0].Claims, []claim.Token{token}) {
				t.Fatalf("%s, Start(dryRun %v) = started %v, %v (%+v); want the pause's refusal naming LEGION-208 and %s, paused %t",
					when, dryRun, started, err, held, token, wantPaused)
			}
		}
		if mark.held() {
			t.Fatalf("%s, the refused release set the mark", when)
		}
		pods.mu.Lock()
		touched := pods.storeLists + pods.lists + len(pods.deleted) + len(pods.removed) + len(pods.released)
		pods.mu.Unlock()
		if touched != 0 {
			t.Fatalf("%s, the refused release listed, stopped or deleted Sandboxes: %d acts of the runtime's pods, want none", when, touched)
		}
		if release, found, err := st.ReadProjectRelease(ctx, "legion"); err != nil || found {
			t.Fatalf("%s, the refused release left the record %+v (%v), want none", when, release, err)
		}
		if c, ok, err := st.ReadClaim(ctx, token); err != nil || !ok || c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByReleased {
			t.Fatalf("%s, the claim the pause stopped is stored %s by %q (%t, %v), want it as the pause left it", when, c.State, c.SuspendedBy, ok, err)
		}
	}
	refused("while the project is paused", true, true, false)

	// A dry run records nothing, so only the release's own transaction reads the pause again.
	r.store = pausePreCheckSkipped{releasingStore{st}}
	refused("with a pause committed after the release's first read", true, false)
	r.store = releasingStore{st}

	if _, err := st.Resume(ctx, store.ResumeRequest{Project: "LEGION", By: store.PauseActor{Kind: store.PauseByOperator}, At: time.Now()}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if err := st.PutClaim(ctx, supervise.Claim{Token: mustClaimToken(t, "LEGION-208", claim.RoleTester), Project: "legion", Tree: "LEGION-208",
		Issue: "LEGION-208", Role: claim.RoleTester, Generation: 1, State: supervise.StateQueued}); err != nil {
		t.Fatal(err)
	}
	if hold, stands, err := st.PausePodHoldOf(ctx, "LEGION", "LEGION-208"); err != nil || !stands || !hold.UnusedSince.IsZero() {
		t.Fatalf("LEGION-208's hold after the resume = %+v, %t, %v; want it standing over a pod its queued tester needs", hold, stands, err)
	}
	refused("after the resume, with the pod still held", false, true, false)

	if ended, err := st.EndPausePodHold(ctx, "LEGION", "LEGION-208", store.PausePodHoldReady, time.Now()); err != nil || !ended {
		t.Fatalf("end the hold of LEGION-208 at a role's ready = %t, %v", ended, err)
	}
	if view, started, err := r.Start(ctx, time.Second, false); err != nil || !started || view.ID == 0 {
		t.Fatalf("Start once the last hold ended = %+v, started %v, %v; want the release recorded", view, started, err)
	}
	testwait.Eventually(t, "the release taken once the last hold ended finished", func() bool {
		release, found, err := st.ReadProjectRelease(ctx, "legion")
		return err == nil && found && !release.FinishedAt.IsZero()
	})
	pods.mu.Lock()
	defer pods.mu.Unlock()
	if !slices.Equal(pods.deleted, []string{"LEGION-208"}) {
		t.Fatalf("the release taken once the last hold ended deleted the pods of %v, want LEGION-208's", pods.deleted)
	}
}

// The term "Unpushed work": the release's read of an issue pod's
// workspace carries what the shim tells the issue's own commits by. It names the issue, whether
// the record holds its pull request merged, and each name of kind `session` or `file-id` that a
// claim of the issue holds, of every role and whether or not its claim runs, sorted and each once.
// A `file-name`, a name no trailer carries (claim.SessionIDRule) and a name of another issue's
// claim are left out. Claims that hold more names than the frame carries are read through no
// shim: the pod's read is a refusal that names both numbers, which asks the pod's roles, as a read
// of the names or of the record that failed is, with its error; names up to the bound are read.
func TestProjectReleaseReadCarriesTheIssuesSessionNamesAndWhetherItsPullRequestMerged(t *testing.T) {
	t.Parallel()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	implementer := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	reviewer := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	otherIssue := mustClaimToken(t, "LEGION-209", claim.RoleImplementer)
	// A ready claim with a process is a running role, which the release reads the pod through.
	if _, _, err := sup.Create(context.Background(), supervise.Claim{Token: implementer, Project: "legion", Tree: "LEGION-208",
		Issue: "LEGION-208", Role: claim.RoleImplementer, Session: "ses_implementer", State: supervise.StateReady,
		Locator: workingPane(implementer)}, ""); err != nil {
		t.Fatal(err)
	}
	// The reviewer runs no process, and its sessions made commits of the issue all the same.
	claimsStore := sup.deps.Store.(*outboxClaimStore)
	for _, c := range []supervise.Claim{
		{Token: reviewer, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleReviewer, State: supervise.StateRetired},
		{Token: otherIssue, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleImplementer, State: supervise.StateIdle},
	} {
		if err := claimsStore.PutClaim(context.Background(), c); err != nil {
			t.Fatal(err)
		}
	}
	read := func(t *testing.T, records *releaseRecord) (releaseRead, []runtime.UnpushedRead) {
		t.Helper()
		records.claims = claimsStore
		pods := &releasePods{}
		r := &projectReleaser{ctx: context.Background(), project: "legion", store: records, machines: sup, pods: pods,
			now: time.Now, log: quietLogger()}
		got := r.read(context.Background(), "LEGION-208")
		pods.mu.Lock()
		defer pods.mu.Unlock()
		return got, slices.Clone(pods.reads)
	}
	names := func(n int) []supervise.Hold {
		holds := make([]supervise.Hold, n)
		for i := range holds {
			holds[i] = supervise.Hold{Kind: supervise.HoldSessionID, Name: fmt.Sprintf("ses_%04d", i)}
		}
		return holds
	}

	t.Run("the names of the issue's claims and the merge", func(t *testing.T) {
		records := &releaseRecord{merged: true, holds: map[claim.Token][]supervise.Hold{
			implementer: {
				{Kind: supervise.HoldSessionID, Name: "ses_implementer"},
				{Kind: supervise.HoldFileName, Name: "2026-11-17T00-00-00-000Z_ses_implementer.jsonl"},
				{Kind: supervise.HoldFileID, Name: "ses_implementer"},
			},
			reviewer: {
				{Kind: supervise.HoldSessionID, Name: "019a3f2e.reviewer"},
				{Kind: supervise.HoldSessionID, Name: "a name no trailer carries"},
			},
			otherIssue: {{Kind: supervise.HoldSessionID, Name: "ses_another_issue"}},
		}}
		got, reads := read(t, records)
		want := runtime.UnpushedRead{Issue: "LEGION-208", Merged: true, Sessions: []string{"019a3f2e.reviewer", "ses_implementer"}}
		if len(reads) != 1 || reads[0].Issue != want.Issue || reads[0].Merged != want.Merged || !slices.Equal(reads[0].Sessions, want.Sessions) {
			t.Fatalf("the release asked the shim to read %+v, want one read of %+v", reads, want)
		}
		if !got.read || got.refusal != "the test's pods read no workspace" {
			t.Fatalf("the read is %+v, want the test pods' refusal", got)
		}
	})

	t.Run("names up to the frame's bound are read, and one more is not", func(t *testing.T) {
		_, reads := read(t, &releaseRecord{holds: map[claim.Token][]supervise.Hold{implementer: names(shimwire.MaxReadUnpushedSessions)}})
		if len(reads) != 1 || len(reads[0].Sessions) != shimwire.MaxReadUnpushedSessions {
			t.Fatalf("the release asked %d reads of claims holding %d names, want one carrying them all", len(reads), shimwire.MaxReadUnpushedSessions)
		}
		over := shimwire.MaxReadUnpushedSessions + 1
		got, reads := read(t, &releaseRecord{holds: map[claim.Token][]supervise.Hold{implementer: names(over)}})
		if len(reads) != 0 {
			t.Fatalf("the release asked the shim to read with %d names, more than the frame carries", len(reads[0].Sessions))
		}
		if !got.read || !strings.Contains(got.refusal, fmt.Sprintf("hold %d session names, more than the %d", over, shimwire.MaxReadUnpushedSessions)) {
			t.Fatalf("the read is %+v, want a refusal naming the %d names and the bound %d", got, over, shimwire.MaxReadUnpushedSessions)
		}
	})

	t.Run("a read of the names that failed", func(t *testing.T) {
		got, reads := read(t, &releaseRecord{holdsErr: errors.New("the store did not answer")})
		if len(reads) != 0 || !got.read || !strings.Contains(got.refusal, "the store did not answer") {
			t.Fatalf("the read is %+v after %d reads of the shim, want a refusal with the store's error and no read", got, len(reads))
		}
	})

	t.Run("a read of the record that failed", func(t *testing.T) {
		got, reads := read(t, &releaseRecord{mergedErr: errors.New("the record did not answer whether the pull request merged")})
		if len(reads) != 0 || !got.read || !strings.Contains(got.refusal, "the record did not answer whether the pull request merged") {
			t.Fatalf("the read is %+v after %d reads of the shim, want a refusal with the record's error and no read", got, len(reads))
		}
	})
}

// The reviewer works in a clone of its own (workspace.ReviewLocation), and its shim reads that
// clone, which holds none of the other roles' working copy or local commits, so the release reads
// no pod through it. LEGION-208's pod, where the tester runs beside the reviewer, whose token
// sorts first, is read through the tester's shim alone; its shim refuses, so both its roles are
// asked. LEGION-209's pod, where only the reviewer runs, is read through no shim: the release
// reads it as a pod where no role process runs, through its launcher once, before its delete, and
// the dry run once, and its line takes that read and its reason, a commit the launcher counted or
// its refusal. Its reviewer is asked only while it is in a turn, in the dry run as in the release,
// since no read found work or a refusal there. Each ask is answered at once, and each role's
// activity report names nothing running, so only a turn holds a pod, until the bound; the stop set
// holds no claim, so the release deletes each pod after its last read.
func TestProjectReleaseReadsNoPodThroughTheReviewersShim(t *testing.T) {
	t.Parallel()
	refused := errors.New("read LEGION-209's workspace: no launcher of pod uid-209 that reads a workspace is connected")
	for _, tc := range []struct {
		name    string
		answer  launcherAnswer
		outcome api.ReleaseOutcome
		reason  string
		// commits is the count LEGION-209's line carries, -1 for none.
		commits int
	}{
		{name: "the launcher counts a commit", outcome: api.ReleaseDeletedLost, reason: releaseLauncherRead, commits: 1,
			answer: launcherAnswer{work: runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{passedOverCommit}, Count: 1}}},
		{name: "the launcher refuses the read", outcome: api.ReleaseDeletedUnread, reason: releaseLauncherUnread + refused.Error(), commits: -1,
			answer: launcherAnswer{err: refused}},
	} {
		for _, reviewer := range []supervise.ClaimState{supervise.StateReady, supervise.StateWorking} {
			for _, dryRun := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, the reviewer %s, dry run %v", tc.name, reviewer, dryRun), func(t *testing.T) {
					t.Parallel()
					sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
					// A ready claim with a process is a running role, and one whose report since its
					// last turn names nothing running holds no pod.
					reported := time.Now()
					for _, c := range []struct {
						issue   string
						role    claim.Role
						session string
						state   supervise.ClaimState
					}{
						{"LEGION-208", claim.RoleTester, "ses_tester", supervise.StateReady},
						{"LEGION-208", claim.RoleReviewer, "ses_reviewer", supervise.StateReady},
						{"LEGION-209", claim.RoleReviewer, "ses_reviewer_209", reviewer},
					} {
						token := mustClaimToken(t, c.issue, c.role)
						if _, _, err := sup.Create(context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: c.issue,
							Issue: c.issue, Role: c.role, Generation: 1, Session: c.session, State: c.state,
							Locator: workingPane(token), ActivityAt: reported}, ""); err != nil {
							t.Fatal(err)
						}
					}
					pods := &releasePods{sandboxes: []runtime.ProjectSandbox{
						{Name: "legion-legion-legion-208", Kind: runtime.ProjectSandboxIssue, Issue: "LEGION-208", Tree: "LEGION-208", PodUID: "uid-208", ConfiguredImage: true},
						{Name: "legion-legion-legion-209", Kind: runtime.ProjectSandboxIssue, Issue: "LEGION-209", Tree: "LEGION-209", PodUID: "uid-209", ConfiguredImage: true},
					}, launcherAnswers: []launcherAnswer{tc.answer}}
					records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1)}
					release := api.ProjectReleaseResponse{}
					if dryRun {
						ctx, cancel := context.WithCancel(context.Background())
						t.Cleanup(cancel)
						view, started, err := testReleaser(ctx, &projectRelease{}, records, sup, pods).Start(ctx, time.Second, true)
						if err != nil || started || !view.DryRun {
							t.Fatalf("the dry run answered %+v, started %v, %v; want a dry run", view, started, err)
						}
						release = view
					} else {
						release.Result = runRelease(t, records, sup, pods, answerAtOnce(sup))
					}

					tester := mustClaimToken(t, "LEGION-208", claim.RoleTester)
					pods.mu.Lock()
					reads, claimsRead, launcherReads := slices.Clone(pods.reads), slices.Clone(pods.readClaims), slices.Clone(pods.launcherReads)
					pods.mu.Unlock()
					if len(reads) == 0 || slices.ContainsFunc(reads, func(read runtime.UnpushedRead) bool { return read.Issue != "LEGION-208" }) ||
						slices.ContainsFunc(claimsRead, func(tok claim.Token) bool { return tok != tester }) || (dryRun && len(reads) != 1) {
						t.Errorf("the release read the shims of %+v through %v, want LEGION-208's through its tester %s alone, once in a dry run: the reviewer's shim reads its own clone",
							reads, claimsRead, tester)
					}
					if !slices.Equal(launcherReads, []string{"LEGION-209"}) {
						t.Errorf("the release read the launchers of %v, want LEGION-209's once: only the reviewer runs there, and its launcher reads it before its delete",
							launcherReads)
					}
					if line := releaseLine(t, release, "legion-legion-legion-208"); line.Outcome != api.ReleaseDeletedReadRefused ||
						line.Refusal != "the test's pods read no workspace" || !slices.Equal(askedRoles(line), []claim.Role{claim.RoleReviewer, claim.RoleTester}) {
						t.Errorf("LEGION-208's line is %s, want the refusal of the tester's shim, and its reviewer and tester asked", lineJSON(line))
					}
					line := releaseLine(t, release, "legion-legion-legion-209")
					switch {
					case line.Outcome != tc.outcome || line.Reason != tc.reason || line.Refusal != "":
						t.Errorf("LEGION-209's line is %s, want %s with the reason %q and no refusal", lineJSON(line), tc.outcome, tc.reason)
					case tc.commits < 0 && line.Commits != nil:
						t.Errorf("LEGION-209's line is %s, want no count: its launcher read nothing", lineJSON(line))
					case tc.commits >= 0 && (line.Commits == nil || *line.Commits != tc.commits):
						t.Errorf("LEGION-209's line is %s, want the launcher's count %d", lineJSON(line), tc.commits)
					}
					asked := askedRoles(line)
					switch {
					case reviewer != supervise.StateWorking && len(asked) != 0:
						t.Errorf("LEGION-209's line is %s, want nobody asked: its idle reviewer pushes nothing and no read found work there", lineJSON(line))
					case reviewer == supervise.StateWorking && (!slices.Equal(asked, []claim.Role{claim.RoleReviewer}) || (!dryRun && line.Asked[0].AnsweredAt == nil)):
						t.Errorf("LEGION-209's line is %s, want its reviewer asked, and in the release answered: it is in a turn", lineJSON(line))
					}
				})
			}
		}
	}
}

// answerAtOnce has a release write its asks as an outbox does, and has each asked role's session
// answer at once, as a role the ask reached answers it.
func answerAtOnce(sup *supervisor) func(*projectReleaser) {
	return func(r *projectReleaser) {
		r.enqueue = func(ctx context.Context, issue string, payloads ...record.OutboxPayload) (bool, error) {
			for _, payload := range payloads {
				ask, ok := payload.(record.UpdateAsk)
				if !ok {
					return false, fmt.Errorf("the release wrote %T, want only its asks", payload)
				}
				token, err := ask.ClaimOf("legion", issue)
				if err != nil {
					return false, err
				}
				m, ok := sup.Machine(token)
				if !ok {
					return false, fmt.Errorf("the release asked %s, which no machine supervises", token)
				}
				held := m.View()
				if err := r.Answer(ctx, token, held.Session, held.Generation, passedOverHead); err != nil {
					return false, err
				}
			}
			return true, nil
		}
	}
}

// A pod where only the reviewer runs is read through no shim, so the release reads it through its
// launcher once, before its delete, as a pod where no role process runs. The launcher answers its
// first read with a commit and
// every later one with a refusal, so only the one read before the delete counts the commit: the
// idle reviewer is asked nothing, the launcher is read once, and the line is deleted_lost with
// that commit and the launcher's read as its reason.
func TestProjectReleaseReadsAPodWhereOnlyTheReviewerRunsThroughItsLauncherOnce(t *testing.T) {
	t.Parallel()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, "LEGION-209", claim.RoleReviewer)
	if _, _, err := sup.Create(context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209",
		Issue: "LEGION-209", Role: claim.RoleReviewer, Generation: 1, Session: "ses_reviewer", State: supervise.StateReady,
		Locator: workingPane(token), ActivityAt: time.Now()}, ""); err != nil {
		t.Fatal(err)
	}
	pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-209", Kind: runtime.ProjectSandboxIssue,
		Issue: "LEGION-209", Tree: "LEGION-209", PodUID: "uid-209", ConfiguredImage: true}},
		launcherAnswers: []launcherAnswer{
			{work: runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{passedOverCommit}, Count: 1}},
			{err: errors.New("read LEGION-209's workspace: no launcher of pod uid-209 that reads a workspace is connected")},
		}}
	records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1)}
	line := releaseLine(t, api.ProjectReleaseResponse{Result: runRelease(t, records, sup, pods)}, "legion-legion-legion-209")
	pods.mu.Lock()
	launcherReads := slices.Clone(pods.launcherReads)
	pods.mu.Unlock()
	if !slices.Equal(launcherReads, []string{"LEGION-209"}) {
		t.Errorf("the release read the pod's launcher %d times (%v), want once, before its delete", len(launcherReads), launcherReads)
	}
	if line.Outcome != api.ReleaseDeletedLost || line.Reason != releaseLauncherRead || line.Commits == nil || *line.Commits != 1 || len(line.Asked) != 0 {
		t.Errorf("the pod's line is %s, want deleted_lost with the commit its launcher counted, that read as its reason, and nobody asked", lineJSON(line))
	}
}

// A pod whose first read, through its implementer's shim, counts no commit while none of its roles
// is in a turn is asked nothing then. Its implementer's process then ends and its reviewer starts a
// turn, so its last read finds only the reviewer running and is made through no shim, and the
// reviewer, in its turn, is asked. The line keeps the first read's count, as with an idle reviewer:
// the launcher is never read, and the pod ends deleted_read_refused with releaseNoRoleAtLastRead as
// its reason. Both changes come at the release's read of the reviewer's activity report (activityRead): it
// is the one call the release makes between its first read's decision and its last read. The dry
// run reads the pod once, before both, and gives deleted_clean with the shim's count and nobody
// asked.
func TestProjectReleaseKeepsTheCountOfAPodWhereOnlyTheReviewerRunsAtItsLastRead(t *testing.T) {
	t.Parallel()
	for _, dryRun := range []bool{false, true} {
		t.Run(fmt.Sprintf("dry run %v", dryRun), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			implementer, reviewer := mustClaimToken(t, "LEGION-209", claim.RoleImplementer), mustClaimToken(t, "LEGION-209", claim.RoleReviewer)
			// A ready claim with a process is a running role, and one whose report since its last
			// turn names nothing running holds no pod.
			reported := time.Now()
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer} {
				token := mustClaimToken(t, "LEGION-209", role)
				if _, _, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209",
					Role: role, Generation: 1, Session: "ses_" + string(role), State: supervise.StateReady, Locator: workingPane(token),
					ActivityAt: reported}, ""); err != nil {
					t.Fatal(err)
				}
			}
			pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-209", Kind: runtime.ProjectSandboxIssue,
				Issue: "LEGION-209", Tree: "LEGION-209", PodUID: "uid-209", ConfiguredImage: true}}, unpushed: &runtime.UnpushedWork{}}
			records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1)}
			// At the first read's decision, after its check for a turn: the implementer's process
			// ends, and the reviewer starts a turn.
			var once sync.Once
			records.activityRead = func(token claim.Token) {
				if token != reviewer {
					return
				}
				once.Do(func() {
					ended, _ := sup.Machine(implementer)
					if err := ended.Handle(ctx, supervise.RequestExit{Claim: implementer, Generation: 1, Session: "ses_implementer",
						Reason: "its work is done"}); err != nil || supervise.SaidReady(ended.View().State) {
						t.Errorf("the implementer's exit answered %v and left it %s, want it no longer running", err, ended.View().State)
					}
					turn, _ := sup.Machine(reviewer)
					if err := turn.Handle(ctx, supervise.StreamTurnStart{Claim: reviewer}); err != nil || turn.View().State != supervise.StateWorking {
						t.Errorf("the reviewer's turn start answered %v and left it %s, want it in a turn", err, turn.View().State)
					}
				})
			}
			release := api.ProjectReleaseResponse{}
			if dryRun {
				ctx, cancel := context.WithCancel(ctx)
				t.Cleanup(cancel)
				view, started, err := testReleaser(ctx, &projectRelease{}, records, sup, pods).Start(ctx, time.Second, true)
				if err != nil || started || !view.DryRun {
					t.Fatalf("the dry run answered %+v, started %v, %v; want a dry run", view, started, err)
				}
				release = view
			} else {
				release.Result = runRelease(t, records, sup, pods, answerAtOnce(sup))
			}

			pods.mu.Lock()
			claimsRead, launcherReads := slices.Clone(pods.readClaims), slices.Clone(pods.launcherReads)
			pods.mu.Unlock()
			if !slices.Equal(claimsRead, []claim.Token{implementer}) || len(launcherReads) != 0 {
				t.Errorf("the release read the pod through the shims of %v and the launchers of %v, want its implementer's shim %s once and no launcher: that read counted the pod",
					claimsRead, launcherReads, implementer)
			}
			line := releaseLine(t, release, "legion-legion-legion-209")
			if dryRun {
				if line.Outcome != api.ReleaseDeletedClean || line.Reason != "" || line.Commits == nil || *line.Commits != 0 || len(line.Asked) != 0 {
					t.Errorf("the dry run's line is %s, want deleted_clean with its one read's count 0 and nobody asked", lineJSON(line))
				}
				return
			}
			if line.Outcome != api.ReleaseDeletedReadRefused || line.Reason != releaseNoRoleAtLastRead || line.Commits == nil || *line.Commits != 0 ||
				line.Refusal != "" || !slices.Equal(askedRoles(line), []claim.Role{claim.RoleReviewer}) {
				t.Errorf("the pod's line is %s, want deleted_read_refused with the first read's count 0, the reason %q, and its reviewer asked",
					lineJSON(line), releaseNoRoleAtLastRead)
			}
		})
	}
}

// A claim of the stop set that failed or retired before the release came to its pod holds no
// process, so the release does not wait for it to be stored suspended: the pod is deleted rather
// than left once the wait for its stop runs out, and the claim's line says how it ended, which no
// boot starts.
func TestProjectReleaseDeletesThePodOfAStoppedClaimThatFailedOrRetired(t *testing.T) {
	t.Parallel()
	for _, ended := range []supervise.ClaimState{supervise.StateFailed, supervise.StateRetired} {
		t.Run(string(ended), func(t *testing.T) {
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
			if _, _, err := sup.Create(context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
				Issue: "LEGION-208", Role: claim.RoleImplementer, Session: "ses_implementer", State: ended}, ""); err != nil {
				t.Fatal(err)
			}
			records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1),
				// The stop set as the release's own transaction read it, while the claim still ran.
				stop: []store.ProjectReleaseClaim{{Token: token, Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer,
					Session: "ses_implementer", State: supervise.StateWorking}}}
			pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-208", Kind: runtime.ProjectSandboxIssue,
				Issue: "LEGION-208", Tree: "LEGION-208", PodUID: "uid-208", ConfiguredImage: true}}}
			result := runRelease(t, records, sup, pods)
			if len(result.Sandboxes) != 1 || result.Sandboxes[0].Outcome != api.ReleaseDeletedUnread {
				t.Fatalf("the pod's line is %+v, want it deleted with no read", result.Sandboxes)
			}
			pods.mu.Lock()
			deleted := slices.Clone(pods.deleted)
			pods.mu.Unlock()
			if !slices.Equal(deleted, []string{"LEGION-208"}) {
				t.Fatalf("the release deleted the pods of %v, want LEGION-208's", deleted)
			}
			if len(result.Claims) != 1 || result.Claims[0].Ended != api.ReleasedClaimEnd(ended) || result.Claims[0].BootStarts || result.Claims[0].Detail != "" {
				t.Fatalf("the claim's line is %+v, want it ended %s, which the next boot does not start", result.Claims, ended)
			}
		})
	}
}

// The release's asks end with it: once the release finished, an ask of its round that the outbox
// runs meets the claim-round read as any other update ask does, and since no claim records that
// round it finishes without a publish, while the mark still holds every start until the process
// ends. The route that takes an answer reads the same round as the outbox (AskRound), and neither
// reads the release's round once it finished.
func TestProjectReleaseAsksNothingOnceItFinished(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	if _, _, err := sup.Create(ctx, supervise.Claim{Token: mustClaimToken(t, "LEGION-208", claim.RoleImplementer), Project: "legion",
		Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer, State: supervise.StateQueued}, ""); err != nil {
		t.Fatal(err)
	}
	mark := &projectRelease{}
	release := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1)}
	r := testReleaser(ctx, mark, release, sup, &releasePods{})
	if _, started, err := r.Start(ctx, time.Minute, false); err != nil || !started {
		t.Fatalf("Start = started %v, %v; want the release started", started, err)
	}
	select {
	case <-release.finished:
	case <-time.After(30 * time.Second):
		t.Fatal("the release did not finish")
	}
	if !mark.held() {
		t.Fatal("the release's finish cleared the mark, which holds every start until the process ends")
	}
	if round := r.AskRound(); round != "" {
		t.Fatalf("the finished release takes answers under %q, want no round", round)
	}

	publisher := &outboxPublisher{}
	logs := &syncBuffer{}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		log: jsonLogger(logs), now: time.Now, release: mark}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.UpdateAsk{Role: claim.RoleImplementer, Round: projectReleaseRound(1),
		Pod: "uid-208", Text: "Push your work and answer the release."}, time.Now()))
	if ran := runDue(t, runner, time.Now().UTC()); ran != 1 {
		t.Fatalf("rows run after the release finished = %d, want the ask", ran)
	}
	if published := publisher.publishes(); len(published) != 0 {
		t.Fatalf("the ask of the finished release was published as %#v, want no publish", published)
	}
	if _, lastError, present := outboxRowState(t, pool, "LEGION-208"); present {
		t.Fatalf("the ask of the finished release still waits in the outbox (%q), want it finished", lastError)
	}
	if lines := loggedLines(t, logs.String(), `"msg":"`+askLeftLine+`"`); len(lines) != 1 || lines[0]["round"] != projectReleaseRound(1) {
		t.Fatalf("lines %q = %v in\n%s\nwant one naming the release's round", askLeftLine, lines, logs.String())
	}
}

const (
	releaseCache      = "legion-legion-cache-widgets"
	releaseController = "legion-legion-controller"
)

func controllerPods() *releasePods {
	return &releasePods{sandboxes: []runtime.ProjectSandbox{
		{Name: releaseCache, Kind: runtime.ProjectSandboxCache},
		{Name: releaseController, Kind: runtime.ProjectSandboxController},
	}}
}

// releaseTheController runs a project release of the project legion over pods and records, whose
// stop set is the controller's claim, and answers the result its finish recorded as the result of
// a response, which the rig's line helpers read (releaseLine, releaseClaimLine). The claim is
// stored suspended by the project release already, so the release's stop of it finds it settled
// with no process to stop, and the next boot would start it. records reads the claims as the
// release's machines store them. Each of configure is applied to the releaser before it starts.
func releaseTheController(t *testing.T, records *releaseRecord, pods *releasePods, configure ...func(*projectReleaser)) api.ProjectReleaseResponse {
	t.Helper()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	controller := claim.ControllerToken("legion")
	if _, _, err := sup.Create(context.Background(), supervise.Claim{Token: controller, Project: "legion", Role: claim.RoleController,
		Session: "ses_controller", State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByProjectRelease}, ""); err != nil {
		t.Fatal(err)
	}
	records.claims = sup.deps.Store.(*outboxClaimStore)
	records.finished = make(chan json.RawMessage, 1)
	records.stop = []store.ProjectReleaseClaim{{Token: controller, Role: claim.RoleController, Session: "ses_controller",
		State: supervise.StateSuspended}}
	return api.ProjectReleaseResponse{Result: runRelease(t, records, sup, pods, configure...)}
}

// The release lists the project again from the API server once every
// issue pod is gone, and one timeout or 5xx of the API server there does not stop it short, which
// would leave the controller's claim and pod and the repository caches standing. The list is
// tried again, and the release goes on to delete the cache and the controller's pod.
func TestProjectReleaseListsTheProjectAgainAfterAListThatFailed(t *testing.T) {
	t.Parallel()
	pods := controllerPods()
	pods.listFails = 1
	release := releaseTheController(t, &releaseRecord{}, pods)
	if release.Result.Failure != "" {
		t.Fatalf("the release stopped short: %s", release.Result.Failure)
	}
	for _, name := range []string{releaseCache, releaseController} {
		if line := releaseLine(t, release, name); line.Outcome != api.ReleaseDeleted {
			t.Errorf("the line of %s is %+v, want it deleted", name, line)
		}
	}
	pods.mu.Lock()
	defer pods.mu.Unlock()
	if pods.lists != 2 || !slices.Equal(pods.removed, []string{releaseCache}) ||
		!slices.Equal(pods.released, []claim.Token{claim.ControllerToken("legion")}) {
		t.Fatalf("the release listed the API server %d times, deleted %v and released the controllers %v; want two lists, the cache deleted and the controller released",
			pods.lists, pods.removed, pods.released)
	}
}

// The release's first list of the project's Sandboxes is tried again
// after a list that failed, as the list once every issue pod is gone is. A release that stopped
// short there would take no pod of the project while its mark holds every start of the project
// until the next boot, so one stale read of the runtime's store does not stop it: the release goes
// on to delete the cache and the controller's pod.
func TestProjectReleaseListsTheProjectAgainAfterAFirstListThatFailed(t *testing.T) {
	t.Parallel()
	pods := controllerPods()
	pods.storeListFails = 1
	release := releaseTheController(t, &releaseRecord{}, pods)
	if release.Result.Failure != "" {
		t.Fatalf("the release stopped short: %s", release.Result.Failure)
	}
	for _, name := range []string{releaseCache, releaseController} {
		if line := releaseLine(t, release, name); line.Outcome != api.ReleaseDeleted {
			t.Errorf("the line of %s is %+v, want it deleted", name, line)
		}
	}
	pods.mu.Lock()
	defer pods.mu.Unlock()
	if pods.storeLists != 2 || !slices.Equal(pods.removed, []string{releaseCache}) ||
		!slices.Equal(pods.released, []claim.Token{claim.ControllerToken("legion")}) {
		t.Fatalf("the release listed the runtime's store %d times, deleted %v and released the controllers %v; want two lists, the cache deleted and the controller released",
			pods.storeLists, pods.removed, pods.released)
	}
}

// Each claim's line ends as the store holds the claim at the release's
// end, and one read of the claims that failed does not leave every line's end unwritten: the read
// is made again, and the controller's line ends project_release, which the next boot starts.
func TestProjectReleaseReadsTheClaimsAgainAfterAReadThatFailed(t *testing.T) {
	t.Parallel()
	records := &releaseRecord{claimsFails: 1}
	release := releaseTheController(t, records, controllerPods())
	if line := releaseClaimLine(t, release, claim.ControllerToken("legion")); len(release.Result.Claims) != 1 ||
		line.Ended != api.ReleasedClaimEnd(supervise.SuspendedByProjectRelease) || !line.BootStarts || line.Detail != "" {
		t.Fatalf("the claim lines are %+v, want the controller's ended project_release, which the next boot starts, with no detail", release.Result.Claims)
	}
	if reads := records.claimReads(); reads != 2 {
		t.Fatalf("the claims were read %d times, want twice: the refused read and the one that answered", reads)
	}
}

// The release arms the backstop each idle release it took over would
// have armed for the claims it had stopped, which is what wakes those claims after the next boot
// when no delivery does, and one arm that failed does not leave them without it: the arm is made
// again. An idle release that had stopped no claim is armed nothing.
func TestProjectReleaseArmsAgainTheBackstopOfATakenOverReleaseAfterAnArmThatFailed(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var tries, armed []string
	arm := func(_ context.Context, issue string) error {
		mu.Lock()
		defer mu.Unlock()
		tries = append(tries, issue)
		if len(tries) == 1 {
			return errors.New("the store refused the backstop")
		}
		armed = append(armed, issue)
		return nil
	}
	records := &releaseRecord{takenOver: []store.TakenOverIdleRelease{
		{Issue: "LEGION-209", Suspended: []claim.Role{claim.RoleReviewer}},
		{Issue: "LEGION-210"},
	}}
	releaseTheController(t, records, controllerPods(), func(r *projectReleaser) { r.armBackstops = arm })
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(tries, []string{"LEGION-209", "LEGION-209"}) || !slices.Equal(armed, []string{"LEGION-209"}) {
		t.Fatalf("the release tried the arms of %v and armed the backstops of %v; want LEGION-209's tried twice, the refused arm and the one that landed, and armed once",
			tries, armed)
	}
}

// A controller's pod the release leaves — here because the runtime's
// release of the controller's claim failed — has the controller's claim held for an operator, as
// a left issue pod's claims are, so no boot starts the controller while its pod stands. The claim
// is stored suspended by an operator, and its line ends `operator`, which the next boot does not
// start.
func TestProjectReleaseHoldsTheClaimOfAControllerWhosePodItLeaves(t *testing.T) {
	t.Parallel()
	pods := controllerPods()
	pods.releaseErr = errors.New("the volume guard refused the delete")
	records := &releaseRecord{}
	release := releaseTheController(t, records, pods)
	if line := releaseLine(t, release, releaseController); line.Outcome != api.ReleaseLeft || !strings.Contains(line.Reason, "the volume guard refused the delete") {
		t.Fatalf("the controller's line is %+v, want it left for the refused delete", line)
	}
	controller := claim.ControllerToken("legion")
	if line := releaseClaimLine(t, release, controller); len(release.Result.Claims) != 1 ||
		line.Ended != api.ReleasedClaimEnd(supervise.SuspendedByOperator) || line.BootStarts {
		t.Fatalf("the claim lines are %+v, want the controller's ended operator, which the next boot does not start", release.Result.Claims)
	}
	stored, ok, err := records.ReadClaim(context.Background(), controller)
	if err != nil || !ok || stored.State != supervise.StateSuspended || stored.SuspendedBy != supervise.SuspendedByOperator {
		t.Fatalf("the controller's claim is stored %s by %q (%t, %v), want suspended by an operator", stored.State, stored.SuspendedBy, ok, err)
	}
}

// The release's finish is the one write of its record once its mark is
// finished, and a record left unfinished reads as a release that goes on until the next boot,
// which then says a boot ended it before it finished. A finish whose write failed is written
// again, and the record is finished with each claim's line whole. A write that landed with its
// answer lost is not written again once the store refuses the next try as finished.
func TestProjectReleaseWritesItsFinishAgainAfterAWriteThatFailed(t *testing.T) {
	t.Parallel()
	t.Run("a write the store refused", func(t *testing.T) {
		records := &releaseRecord{finishFails: 1}
		release := releaseTheController(t, records, controllerPods())
		if writes := records.finishWrites(); writes != 2 {
			t.Fatalf("the finish was written %d times, want twice: the refused write and the one that landed", writes)
		}
		if line := releaseClaimLine(t, release, claim.ControllerToken("legion")); len(release.Result.Claims) != 1 ||
			line.Ended != api.ReleasedClaimEnd(supervise.SuspendedByProjectRelease) || !line.BootStarts {
			t.Fatalf("the finished record's claim lines are %+v, want the controller's ended project_release, which the next boot starts", release.Result.Claims)
		}
		if line := releaseLine(t, release, releaseController); line.Outcome != api.ReleaseDeleted {
			t.Fatalf("the finished record's controller line is %+v, want it deleted", line)
		}
	})
	t.Run("a write whose answer was lost", func(t *testing.T) {
		records := &releaseRecord{loseFinishAnswer: true}
		releaseTheController(t, records, controllerPods())
		testwait.Eventually(t, "the finish written again after the write whose answer was lost", func() bool {
			return records.finishWrites() >= 2
		})
		// A try after the refused one would come the doubled wait, 2*releaseRetry, after it.
		time.Sleep(10 * releaseRetry)
		if writes := records.finishWrites(); writes != 2 {
			t.Fatalf("the finish was written %d times, want twice: the one whose answer was lost and the one refused as finished", writes)
		}
	})
}

// releaseFarSideError is a far side's error text as a Kubernetes client writes one: the request's
// URL quoted, with a userinfo and a query, then the far side's words, a NUL among them.
const releaseFarSideError = `Delete "https://user:secret@api.example/apis?labelSelector=x&token=y": the server refused` +
	"\x00" + ` the request`

// releaseFarSideKept is releaseFarSideError as the store keeps a far side's error text
// (storetext.FarSideError): the URL's authority, which holds a userinfo, written as
// redact.URLWithCredentials with nothing of it kept (redact.URLCredentials), its query removed,
// the NUL as U+FFFD, and every other word as written.
const releaseFarSideKept = `Delete "https://` + redact.URLWithCredentials + `/apis": the server refused` + "\uFFFD" + ` the request`

// releaseFarSideLastWords is how the log keeps the last words of releaseFarSideLong, the
// release's longer far side's error: the URL they name with its authority, which holds a
// userinfo, written as redact.URLWithCredentials, and its query removed.
const releaseFarSideLastWords = `the last request went to "https://` + redact.URLWithCredentials + `/apis" and these are the last words`

// releaseFarSideLong is a far side's error text longer than the store keeps of one
// (storetext.FarSideErrorRunes): releaseFarSideError, then a relayed command's stderr, then last
// words that name a URL with a userinfo and a query.
var releaseFarSideLong = releaseFarSideError + "\n" +
	strings.Repeat("the relayed command's stderr goes on, line after line.\n", 2*storetext.FarSideErrorRunes) +
	`the last request went to "https://user:secret@api.example/apis?token=y" and these are the last words`

// Every far side's error text the daemon stores or serves is kept as
// storetext.FarSideError keeps it, valid text with no URL userinfo or query, cut to its start
// where it is longer than storetext.FarSideErrorRunes, and the log gets the whole text through
// storetext.LogWhole. The release's result is stored (project_releases.result) and served (its
// GET, the state's projectRelease). So each path by which an error's text enters the result keeps
// it that way: the reason of an issue pod the release left because the runtime refused its delete
// (leave), the reason of a repository cache whose delete the runtime refused (takeOthers), the
// refusal on an issue pod's line when its role's shim refused the read of its workspace (read),
// the detail of a claim's line when the claims could not be read at the end (writeClaims), and the
// release's failure when the project's Sandboxes could not be listed (fail). A text longer than
// the store keeps leaves only its start in the result, and leave, takeOthers, read and fail log
// the whole of it, in parts under projectReleaseErrorInFull, which join to the text whose start
// the result keeps (keepWhole): leave, takeOthers and fail before their own line, and read at each
// read the shim refused; writeClaims logs the failed read's error on its own line.
func TestProjectReleaseKeepsAFarSidesErrorTextAsTheStoreKeepsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// text runs the release with refused as the far side's error and configure applied to the
		// releaser before it starts, and answers the text of its result that took the error's.
		text func(t *testing.T, refused error, configure func(*projectReleaser)) string
		// inFull is how many times the path logs the whole of a text it cuts under
		// projectReleaseErrorInFull: once for leave, takeOthers and fail, once for each read a
		// shim refused, which is the pod's first read and its last here, and none for writeClaims,
		// which logs its read's error on its own line. names is what each of those parts names of
		// its release, its Sandbox, its issue and its role, with nothing under a name it leaves out.
		inFull int
		names  map[string]any
	}{
		{name: "the reason of an issue pod whose delete the runtime refused", inFull: 1,
			names: map[string]any{"release": float64(1), "sandbox": "legion-legion-legion-208"},
			text: func(t *testing.T, refused error, configure func(*projectReleaser)) string {
				sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
				token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
				// A retired claim holds no process: its pod is deleted unread, once its stop settled
				// at once.
				if _, _, err := sup.Create(context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
					Issue: "LEGION-208", Role: claim.RoleImplementer, Session: "ses_implementer", State: supervise.StateRetired}, ""); err != nil {
					t.Fatal(err)
				}
				records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1),
					stop: []store.ProjectReleaseClaim{{Token: token, Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer,
						Session: "ses_implementer", State: supervise.StateWorking}}}
				pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-208", Kind: runtime.ProjectSandboxIssue,
					Issue: "LEGION-208", Tree: "LEGION-208", PodUID: "uid-208", ConfiguredImage: true}}, deleteErr: refused}
				line := releaseLine(t, api.ProjectReleaseResponse{Result: runRelease(t, records, sup, pods, configure)}, "legion-legion-legion-208")
				if line.Outcome != api.ReleaseLeft {
					t.Errorf("the pod's line is %+v, want it left for its refused delete", line)
				}
				return line.Reason
			}},
		{name: "the reason of a repository cache whose delete the runtime refused", inFull: 1,
			names: map[string]any{"release": float64(1), "sandbox": releaseCache},
			text: func(t *testing.T, refused error, configure func(*projectReleaser)) string {
				pods := controllerPods()
				pods.deleteErr = refused
				line := releaseLine(t, releaseTheController(t, &releaseRecord{}, pods, configure), releaseCache)
				if line.Outcome != api.ReleaseLeft {
					t.Errorf("the cache's line is %+v, want it left for its refused delete", line)
				}
				return line.Reason
			}},
		{name: "the refusal of an issue pod's workspace read", inFull: 2,
			names: map[string]any{"issue": "LEGION-208", "role": string(claim.RoleImplementer)},
			text: func(t *testing.T, refused error, configure func(*projectReleaser)) string {
				sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
				token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
				// A ready claim with a process is a running role, which the release reads the pod
				// through. The test has no outbox, so no role is asked, and the stop set holds no
				// claim, so the pod is deleted after its last read with no stop to wait for.
				if _, _, err := sup.Create(context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
					Issue: "LEGION-208", Role: claim.RoleImplementer, Session: "ses_implementer", State: supervise.StateReady,
					Locator: workingPane(token)}, ""); err != nil {
					t.Fatal(err)
				}
				records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1)}
				pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-208", Kind: runtime.ProjectSandboxIssue,
					Issue: "LEGION-208", Tree: "LEGION-208", PodUID: "uid-208", ConfiguredImage: true}}, readErr: refused}
				line := releaseLine(t, api.ProjectReleaseResponse{Result: runRelease(t, records, sup, pods, configure)}, "legion-legion-legion-208")
				if line.Outcome != api.ReleaseDeletedReadRefused {
					t.Errorf("the pod's line is %+v, want it deleted with its read refused", line)
				}
				return line.Refusal
			}},
		{name: "the detail of a claim's line when the claims could not be read at the end",
			text: func(t *testing.T, refused error, configure func(*projectReleaser)) string {
				release := releaseTheController(t, &releaseRecord{claimsFails: projectReleaseTries, claimsErr: refused}, controllerPods(), configure)
				return releaseClaimLine(t, release, claim.ControllerToken("legion")).Detail
			}},
		{name: "the release's failure when the project's Sandboxes could not be listed", inFull: 1,
			names: map[string]any{"release": float64(1)},
			text: func(t *testing.T, refused error, configure func(*projectReleaser)) string {
				pods := controllerPods()
				pods.storeListFails, pods.storeListErr = projectReleaseTries, refused
				return releaseTheController(t, &releaseRecord{}, pods, configure).Result.Failure
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kept := func(t *testing.T, text string) {
				t.Helper()
				for _, leaked := range []string{"secret", "token=y", "\x00"} {
					if strings.Contains(text, leaked) {
						t.Errorf("the text %q holds %q, which no far side's error text the store keeps holds", text, leaked)
					}
				}
				if !strings.Contains(text, releaseFarSideKept) {
					t.Errorf("the text %q lacks the rest of the far side's error, %q", text, releaseFarSideKept)
				}
			}
			t.Run("a text the store keeps whole", func(t *testing.T) {
				kept(t, tc.text(t, errors.New(releaseFarSideError), func(*projectReleaser) {}))
			})
			t.Run("a text longer than the store keeps", func(t *testing.T) {
				logs := &syncBuffer{}
				text := tc.text(t, errors.New(releaseFarSideLong), func(r *projectReleaser) { r.log = jsonLogger(logs) })
				kept(t, text)
				if runes := utf8.RuneCountInString(text); runes != storetext.FarSideErrorRunes || !strings.HasSuffix(text, "…") {
					t.Errorf("the text is %d runes ending %q, want its start, %d runes ending with …", runes, text[max(0, len(text)-16):], storetext.FarSideErrorRunes)
				}
				if tc.inFull == 0 {
					return
				}
				parts := loggedMessages(t, logs.String(), projectReleaseErrorInFull)
				if len(parts) == 0 || len(parts)%tc.inFull != 0 {
					t.Fatalf("%d parts logged under %q, want the whole text logged %d times, in as many parts each time",
						len(parts), projectReleaseErrorInFull, tc.inFull)
				}
				each := len(parts) / tc.inFull
				for logged := range tc.inFull {
					var whole strings.Builder
					for i, part := range parts[logged*each : (logged+1)*each] {
						named := true
						for _, name := range []string{"release", "sandbox", "issue", "role"} {
							named = named && part[name] == tc.names[name]
						}
						if part["level"] != "INFO" || !named || part["part"] != float64(i+1) || part["parts"] != float64(each) {
							t.Fatalf("logged part %v, want part %d of %d at INFO naming %v", part, i+1, each, tc.names)
						}
						text, _ := part["error"].(string)
						whole.WriteString(text)
					}
					if !strings.HasSuffix(whole.String(), releaseFarSideLastWords) {
						t.Fatalf("the %d parts logged under %q join to %d bytes ending %q, want the far side's whole text, ending %q",
							each, projectReleaseErrorInFull, whole.Len(), whole.String()[max(0, whole.Len()-96):], releaseFarSideLastWords)
					}
					for _, leaked := range []string{"secret", "token=y", "\x00"} {
						if strings.Contains(whole.String(), leaked) {
							t.Errorf("the parts logged under %q hold %q", projectReleaseErrorInFull, leaked)
						}
					}
					if storetext.FarSideError(whole.String()) != text {
						t.Errorf("the result's text is not the start of the text the log holds whole")
					}
				}
			})
		})
	}
}

// The release's workspace read gathers session names from every stored claim of the issue, not
// only Legion's six built-in roles: a deployment-defined role's claim (checker) and two keyed
// agents of one role (implementer-1, implementer-2) each have their sessions carried in
// UnpushedRead.Sessions, while another issue's claim is left out.
func TestTheReleaseReadCountsTheSessionsOfEveryClaimOfTheIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := outboxTreeStore(t, isolatedOutboxPool(t))

	checker, err := claim.NewToken("legion", "LEGION-208", claim.Role("checker"))
	if err != nil {
		t.Fatal(err)
	}
	impl1, err := claim.AgentToken("legion", "LEGION-208", claim.Agent("implementer-1"))
	if err != nil {
		t.Fatal(err)
	}
	impl2, err := claim.AgentToken("legion", "LEGION-208", claim.Agent("implementer-2"))
	if err != nil {
		t.Fatal(err)
	}
	otherIssue := mustClaimToken(t, "LEGION-209", claim.RoleImplementer)

	for _, tc := range []struct {
		token   claim.Token
		issue   string
		role    claim.Role
		state   supervise.ClaimState
		session string
	}{
		{checker, "LEGION-208", claim.Role("checker"), supervise.StateReady, "ses_checker"},
		{impl1, "LEGION-208", claim.RoleImplementer, supervise.StateIdle, "ses_impl_1"},
		{impl2, "LEGION-208", claim.RoleImplementer, supervise.StateRetired, "ses_impl_2"},
		{otherIssue, "LEGION-209", claim.RoleImplementer, supervise.StateIdle, "ses_other_issue"},
	} {
		if err := st.PutClaim(ctx, supervise.Claim{Token: tc.token, Project: "legion", Tree: tc.issue, Issue: tc.issue,
			Role: tc.role, Generation: 1, Session: tc.session, State: tc.state}); err != nil {
			t.Fatalf("seed claim %s: %v", tc.token, err)
		}
		if _, err := st.HoldSessions(ctx, "legion", tc.token, []supervise.Hold{{Kind: supervise.HoldSessionID, Name: tc.session}}); err != nil {
			t.Fatalf("hold session for %s: %v", tc.token, err)
		}
	}

	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	if _, _, err := sup.Create(ctx, supervise.Claim{Token: checker, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.Role("checker"), Generation: 1, Session: "ses_checker", State: supervise.StateReady, Locator: workingPane(checker)}, ""); err != nil {
		t.Fatal(err)
	}
	pods := &releasePods{}
	r := &projectReleaser{ctx: ctx, project: "legion", store: releasingStore{st}, machines: sup, pods: pods,
		now: time.Now, log: quietLogger()}
	got := r.read(ctx, "LEGION-208")
	if !got.read {
		t.Fatalf("the read = %+v, want a read through the checker's shim", got)
	}
	pods.mu.Lock()
	reads := slices.Clone(pods.reads)
	pods.mu.Unlock()
	want := []string{"ses_checker", "ses_impl_1", "ses_impl_2"}
	if len(reads) != 1 || reads[0].Issue != "LEGION-208" || !slices.Equal(reads[0].Sessions, want) {
		t.Fatalf("the release asked the shim to read %+v, want LEGION-208 with sessions %v", reads, want)
	}
}

func TestTheReleaseAsksAndWaitsForEachAgentOfOneRole(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	const podName = "legion-legion-legion-208"
	impl1, err := claim.AgentToken("legion", issue, claim.Agent("implementer-1"))
	if err != nil {
		t.Fatal(err)
	}
	impl2, err := claim.AgentToken("legion", issue, claim.Agent("implementer-2"))
	if err != nil {
		t.Fatal(err)
	}
	setup := func(t *testing.T, bound time.Duration, reach func(mark *projectRelease, token claim.Token)) (
		*projectReleaser, *releaseRecord, time.Time, *supervise.Machine, *supervise.Machine, chan []record.UpdateAsk,
	) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		reported := time.Now()
		var m1, m2 *supervise.Machine
		for i, spec := range []struct {
			token   claim.Token
			session string
		}{{impl1, "ses_impl_1"}, {impl2, "ses_impl_2"}} {
			m, _, err := sup.Create(ctx, supervise.Claim{Token: spec.token, Project: "legion", Tree: issue, Issue: issue,
				Role: claim.RoleImplementer, Generation: 1, Session: spec.session, State: supervise.StateWorking,
				Locator: workingPane(spec.token), ActivityAt: reported}, "")
			if err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				m1 = m
			} else {
				m2 = m
			}
		}
		pods := &releasePods{
			sandboxes: []runtime.ProjectSandbox{{Name: podName, Kind: runtime.ProjectSandboxIssue, Issue: issue, Tree: issue,
				PodUID: "uid-208", ConfiguredImage: true}},
			unpushed: &runtime.UnpushedWork{Commits: 1},
		}
		records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1)}
		mark := &projectRelease{}
		r := testReleaser(ctx, mark, records, sup, pods)
		r.reread = 10 * time.Millisecond
		askedCh := make(chan []record.UpdateAsk, 1)
		r.enqueue = func(_ context.Context, gotIssue string, payloads ...record.OutboxPayload) (bool, error) {
			var asks []record.UpdateAsk
			for _, payload := range payloads {
				ask, ok := payload.(record.UpdateAsk)
				if !ok {
					return false, fmt.Errorf("the release wrote %T, want only its asks", payload)
				}
				if gotIssue != issue {
					return false, fmt.Errorf("the ask was queued on %s, want %s", gotIssue, issue)
				}
				asks = append(asks, ask)
				if reach != nil {
					if token, err := ask.ClaimOf("legion", gotIssue); err == nil {
						reach(mark, token)
					}
				}
			}
			askedCh <- asks
			return true, nil
		}
		view, started, err := r.Start(ctx, bound, false)
		if err != nil || !started {
			t.Fatalf("Start = started %v, %v; want the release recorded", started, err)
		}
		return r, records, view.BoundAt, m1, m2, askedCh
	}
	checkAsks := func(t *testing.T, asks []record.UpdateAsk) {
		t.Helper()
		var targets []claim.Token
		for _, ask := range asks {
			if ask.Role != claim.RoleImplementer {
				t.Fatalf("the ask named role %q, want implementer", ask.Role)
			}
			token, err := ask.ClaimOf("legion", issue)
			if err != nil {
				t.Fatalf("ClaimOf(%+v): %v", ask, err)
			}
			targets = append(targets, token)
		}
		slices.Sort(targets)
		if want := []claim.Token{impl1, impl2}; !slices.Equal(targets, want) {
			t.Fatalf("the release's asks targeted %v, want both keyed agents %v", targets, want)
		}
	}
	finishResult := func(t *testing.T, records *releaseRecord, timeout time.Duration) api.ProjectReleaseResult {
		t.Helper()
		select {
		case raw := <-records.finished:
			var res api.ProjectReleaseResult
			if err := json.Unmarshal(raw, &res); err != nil {
				t.Fatalf("decode finished result: %v", err)
			}
			return res
		case <-time.After(timeout):
			t.Fatalf("the release did not finish within %s", timeout)
			return api.ProjectReleaseResult{}
		}
	}
	askByToken := func(t *testing.T, line api.ReleasedSandbox, token claim.Token) api.ReleasedAsk {
		t.Helper()
		i := slices.IndexFunc(line.Asked, func(a api.ReleasedAsk) bool { return a.Token == token })
		if i < 0 {
			t.Fatalf("the pod's line %s has no ask for %s", lineJSON(line), token)
		}
		return line.Asked[i]
	}

	t.Run("an answer from one waits for the other until it answers", func(t *testing.T) {
		t.Parallel()
		r, records, _, m1, m2, askedCh := setup(t, 5*time.Second, func(mark *projectRelease, token claim.Token) {
			if hook := mark.runningHook(); hook != nil {
				hook.reached(token)
			}
		})
		asks := testwait.Receive(t, "the release to enqueue both agents' asks", askedCh)
		checkAsks(t, asks)

		if err := r.Answer(context.Background(), impl1, "ses_impl_1", 1, passedOverHead); err != nil {
			t.Fatalf("first agent's answer: %v", err)
		}
		for _, pair := range []struct {
			m     *supervise.Machine
			token claim.Token
		}{{m1, impl1}, {m2, impl2}} {
			if err := pair.m.Handle(context.Background(), supervise.StreamTurnEnd{Claim: pair.token}); err != nil {
				t.Fatalf("end %s's turn: %v", pair.token, err)
			}
			pair.m.Wait()
		}
		// Neither agent is in a turn now, yet impl2 has not answered, so the release keeps waiting.
		select {
		case raw := <-records.finished:
			t.Fatalf("the release finished after only %s answered, while %s had not: %s", impl1, impl2, raw)
		case <-time.After(60 * time.Millisecond):
		}

		if err := r.Answer(context.Background(), impl2, "ses_impl_2", 1, passedOverHead); err != nil {
			t.Fatalf("second agent's answer: %v", err)
		}
		result := finishResult(t, records, 2*time.Second)
		line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, podName)
		if len(line.Asked) != 2 {
			t.Fatalf("the pod's asked list is %s, want both agents", lineJSON(line))
		}
		for _, token := range []claim.Token{impl1, impl2} {
			a := askByToken(t, line, token)
			if a.Role != claim.RoleImplementer || a.AnsweredAt == nil || a.Bound {
				t.Errorf("the ask of %s is %+v, want implementer answered before the bound", token, a)
			}
		}
	})

	t.Run("an answer from one waits for the other until the bound", func(t *testing.T) {
		t.Parallel()
		const bound = 150 * time.Millisecond
		r, records, boundAt, m1, m2, askedCh := setup(t, bound, func(mark *projectRelease, token claim.Token) {
			if hook := mark.runningHook(); hook != nil {
				hook.reached(token)
			}
		})
		asks := testwait.Receive(t, "the release to enqueue both agents' asks", askedCh)
		checkAsks(t, asks)

		if err := r.Answer(context.Background(), impl1, "ses_impl_1", 1, passedOverHead); err != nil {
			t.Fatalf("first agent's answer: %v", err)
		}
		for _, pair := range []struct {
			m     *supervise.Machine
			token claim.Token
		}{{m1, impl1}, {m2, impl2}} {
			if err := pair.m.Handle(context.Background(), supervise.StreamTurnEnd{Claim: pair.token}); err != nil {
				t.Fatalf("end %s's turn: %v", pair.token, err)
			}
			pair.m.Wait()
		}
		result := finishResult(t, records, 2*time.Second)
		if time.Now().Before(boundAt) {
			t.Fatalf("the release finished before its bound %s while %s had not answered", boundAt, impl2)
		}
		line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, podName)
		if len(line.Asked) != 2 {
			t.Fatalf("the pod's asked list is %s, want both agents", lineJSON(line))
		}
		a1 := askByToken(t, line, impl1)
		if a1.Role != claim.RoleImplementer || a1.AnsweredAt == nil || a1.Bound {
			t.Errorf("the ask of %s is %+v, want implementer answered before the bound", impl1, a1)
		}
		a2 := askByToken(t, line, impl2)
		if a2.Role != claim.RoleImplementer || a2.AnsweredAt != nil || !a2.Bound {
			t.Errorf("the ask of %s is %+v, want implementer unanswered with the bound passed", impl2, a2)
		}
	})

	t.Run("at the bound an unreached agent is dropped while a reached agent of the same role keeps the bound", func(t *testing.T) {
		t.Parallel()
		const bound = 150 * time.Millisecond
		_, records, _, m1, m2, askedCh := setup(t, bound, func(mark *projectRelease, token claim.Token) {
			if token == impl1 {
				if hook := mark.runningHook(); hook != nil {
					hook.reached(token)
				}
			}
		})
		asks := testwait.Receive(t, "the release to enqueue both agents' asks", askedCh)
		checkAsks(t, asks)
		for _, pair := range []struct {
			m     *supervise.Machine
			token claim.Token
		}{{m1, impl1}, {m2, impl2}} {
			if err := pair.m.Handle(context.Background(), supervise.StreamTurnEnd{Claim: pair.token}); err != nil {
				t.Fatalf("end %s's turn: %v", pair.token, err)
			}
			pair.m.Wait()
		}
		result := finishResult(t, records, 2*time.Second)
		line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, podName)
		if len(line.Asked) != 1 || line.Asked[0].Token != impl1 || line.Asked[0].Role != claim.RoleImplementer || !line.Asked[0].Bound {
			t.Fatalf("the pod's asked list at the bound is %s, want %s alone with the bound passed and unreached %s dropped",
				lineJSON(line), impl1, impl2)
		}
	})
}

// heldBy names a keyed claim beside its role ("role (agent)") when its agent name differs from its
// role, so two suspended agents of one role are distinct rather than reading "implementer, implementer".
func TestProjectReleaseHeldByNamesKeyedAgents(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	own := mustClaimToken(t, issue, claim.RoleImplementer)
	impl1, err := claim.AgentToken("legion", issue, claim.Agent("implementer-1"))
	if err != nil {
		t.Fatal(err)
	}
	impl2, err := claim.AgentToken("legion", issue, claim.Agent("implementer-2"))
	if err != nil {
		t.Fatal(err)
	}
	workerA, err := claim.AgentToken("legion", issue, claim.Agent("worker-a"))
	if err != nil {
		t.Fatal(err)
	}
	held := func(token claim.Token, role claim.Role, by supervise.SuspendSource) supervise.ClaimView {
		return supervise.ClaimView{Claim: supervise.Claim{
			Token: token, Project: "legion", Tree: issue, Issue: issue, Role: role,
			State: supervise.StateSuspended, SuspendedBy: by,
		}}
	}
	for _, tc := range []struct {
		name   string
		claims []supervise.ClaimView
		want   string
	}{
		{
			name:   "a role's own claim names the role alone",
			claims: []supervise.ClaimView{held(own, claim.RoleImplementer, supervise.SuspendedByOperator)},
			want:   "an operator suspended its implementer",
		},
		{
			name: "two keyed agents of one role name each agent beside its role",
			claims: []supervise.ClaimView{
				held(impl1, claim.RoleImplementer, supervise.SuspendedByOperator),
				held(impl2, claim.RoleImplementer, supervise.SuspendedByOperator),
			},
			want: "an operator suspended its implementer (implementer-1), implementer (implementer-2)",
		},
		{
			name: "operator and controller holds over keyed agents name each holder and agent",
			claims: []supervise.ClaimView{
				held(impl1, claim.RoleImplementer, supervise.SuspendedByOperator),
				held(workerA, claim.RoleTester, supervise.SuspendedByController),
			},
			want: "an operator suspended its implementer (implementer-1), and the controller suspended its tester (worker-a)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := heldBy(tc.claims); got != tc.want {
				t.Fatalf("heldBy = %q, want %q", got, tc.want)
			}
		})
	}
}

// The update_ask executor publishes a running project release's ask to the Envoy topic of the
// claim named on the row (payload.ClaimOf) and reports that same token to the release's reached
// hook; an ask without Claim still goes to the role's own token.
func TestUpdateAskPublishesToAndReachesTheNamedKeyedClaim(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const issue = "LEGION-208"
	putOutboxIssue(t, pool, records, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: issue, Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	own := mustClaimToken(t, issue, claim.RoleImplementer)
	keyed, err := claim.AgentToken("legion", issue, claim.Agent("implementer-2"))
	if err != nil {
		t.Fatal(err)
	}

	var reached []claim.Token
	mark := &projectRelease{}
	mark.mark()
	mark.recorded(releaseAskHook{
		id:      1,
		bound:   time.Now().Add(time.Minute),
		reached: func(token claim.Token) { reached = append(reached, token) },
	})

	publisher := &outboxPublisher{}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		log: quietLogger(), now: time.Now, release: mark}

	round := projectReleaseRound(1)
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.UpdateAsk{
		Role: claim.RoleImplementer, Claim: keyed, Round: round, Pod: "uid-208", Text: "Push your work.",
	}, time.Now()))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.UpdateAsk{
		Role: claim.RoleImplementer, Round: round, Pod: "uid-208", Text: "Push your work.",
	}, time.Now()))

	if ran := runDue(t, runner, time.Now().UTC()); ran != 2 {
		t.Fatalf("rows run = %d, want 2 asks", ran)
	}
	wantTopics := []string{notify.RoleTopicPrefix + string(keyed), notify.RoleTopicPrefix + string(own)}
	if got := publisher.topics(); !slices.Equal(got, wantTopics) {
		t.Fatalf("updateAsk published to topics %v, want %v", got, wantTopics)
	}
	wantReached := []claim.Token{keyed, own}
	if !slices.Equal(reached, wantReached) {
		t.Fatalf("updateAsk reported reached tokens %v, want %v", reached, wantReached)
	}
}

// A dry run lists every running keyed agent of a pod it would ask with each entry's own claim
// token, and reads the pod through the picked keyed claim.
func TestProjectReleaseDryRunNamesEachKeyedAgentAsked(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	const issue = "LEGION-208"
	const podName = "legion-legion-legion-208"
	impl1, err := claim.AgentToken("legion", issue, claim.Agent("implementer-1"))
	if err != nil {
		t.Fatal(err)
	}
	impl2, err := claim.AgentToken("legion", issue, claim.Agent("implementer-2"))
	if err != nil {
		t.Fatal(err)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	reported := time.Now()
	for _, spec := range []struct {
		token   claim.Token
		session string
	}{{impl1, "ses_impl_1"}, {impl2, "ses_impl_2"}} {
		if _, _, err := sup.Create(ctx, supervise.Claim{Token: spec.token, Project: "legion", Tree: issue, Issue: issue,
			Role: claim.RoleImplementer, Generation: 1, Session: spec.session, State: supervise.StateReady,
			Locator: workingPane(spec.token), ActivityAt: reported}, ""); err != nil {
			t.Fatal(err)
		}
	}
	pods := &releasePods{
		sandboxes: []runtime.ProjectSandbox{{Name: podName, Kind: runtime.ProjectSandboxIssue, Issue: issue, Tree: issue,
			PodUID: "uid-208", ConfiguredImage: true}},
		unpushed: &runtime.UnpushedWork{Commits: 1},
	}
	records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1)}
	view, started, err := testReleaser(ctx, &projectRelease{}, records, sup, pods).Start(ctx, time.Second, true)
	if err != nil || started || !view.DryRun {
		t.Fatalf("dry run Start = %+v, started %v, %v; want a dry run", view, started, err)
	}
	pods.mu.Lock()
	readClaims := slices.Clone(pods.readClaims)
	pods.mu.Unlock()
	if !slices.Equal(readClaims, []claim.Token{impl1}) {
		t.Fatalf("dry run read the pod through %v, want %v", readClaims, []claim.Token{impl1})
	}
	line := releaseLine(t, view, podName)
	wantAsked := []api.ReleasedAsk{
		{Token: impl1, Role: claim.RoleImplementer},
		{Token: impl2, Role: claim.RoleImplementer},
	}
	if !slices.Equal(line.Asked, wantAsked) {
		t.Fatalf("dry run asked = %+v, want %+v", line.Asked, wantAsked)
	}
}
