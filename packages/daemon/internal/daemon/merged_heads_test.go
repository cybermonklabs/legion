package daemon

// A squash merge leaves a pull request's final head on no branch of origin once GitHub deletes the
// branch, while the pod's clone keeps it visible, so the daemon sends every read of an issue's
// workspace the merged heads the issue's record names (store.Store.MergedHeads), which the read
// leaves out with their ancestors. These are the daemon's callers of that read — the idle
// release's check through a role, the read of a pod no claim owns, the read of every head of a
// disk a pause held, a pod update round's read and a launch's spec — each sending what the record
// names, and the decline's and the keep's lines naming the commits the read found and the heads it
// was sent. The fake runtime records what each read was sent (fake.Call.MergedHeads).

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// snapshotHead is the head of the merge snapshot the tests' records name.
var snapshotHead = strings.Repeat("9", 40)

func recordMergeSnapshot(t *testing.T, pool *store.Pool, records record.Store, issue string, number int, head string) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.PutMergeSnapshot(ctx, tx, issue, record.Merge{Number: number, Head: head, SHA: strings.Repeat("e", 40),
			Base: "main", Repo: "acme/widgets"})
		return err
	}); err != nil {
		t.Fatalf("record the merge of %s: %v", issue, err)
	}
}

func recordPullRequest(t *testing.T, pool *store.Pool, records record.Store, issue, branch string, number int, head string, state record.PullRequestState) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: state, Issue: issue, Repo: "acme/widgets", Number: number,
			Branch: branch, HeadSHA: head, Failing: []string{}}, record.PullRequestWritePut)
	}); err != nil {
		t.Fatalf("record pull request #%d of %s: %v", number, issue, err)
	}
}

// The release of a pod no claim owns reads the disk through the pod's launcher, and sends that
// read the merged heads the record names, the merge snapshot's head here, and none where the
// record names none.
func TestALaunchersReadOfAPodSendsTheMergedHeadsTheRecordNames(t *testing.T) {
	t.Parallel()
	for _, read := range []struct {
		name  string
		leave func(t *testing.T, rig *idleRig)
	}{
		{name: "a pod no claim owns", leave: func(t *testing.T, rig *idleRig) { rig.stoppedImplementer(t, false) }},
	} {
		for _, named := range []struct {
			name string
			want []string
		}{
			{name: "a merge snapshot", want: []string{snapshotHead}},
			{name: "no merged head"},
		} {
			t.Run(read.name+"/"+named.name, func(t *testing.T) {
				t.Parallel()
				rig := newIdleRig(t)
				if named.want != nil {
					recordMergeSnapshot(t, rig.pool, rig.issues, rig.issue.Key, 7, snapshotHead)
				}
				read.leave(t, rig)

				rig.w.releaseUnownedPods(context.Background())
				rig.drain(t)

				calls := rig.rt.CallsOf("PodWorkspaceWork")
				if len(calls) != 1 || !slices.Equal(calls[0].MergedHeads, named.want) {
					t.Fatalf("the launcher's reads = %+v, want one read sent the merged heads %q", calls, named.want)
				}
			})
		}
	}
}

// mergedHeadsRefused is the store as the outbox runs it, whose read of the merged heads fails.
type mergedHeadsRefused struct {
	outboxTrees
}

func (mergedHeadsRefused) MergedHeads(context.Context, string, string) ([]string, error) {
	return nil, errors.New("the store refused the read")
}

// A release whose read of the merged heads fails makes no read of the workspace — one without them
// could count a merged pull request's final head as work — and declines the release as a read
// that could not be made: the pod stays, held under unowned_workspace_unread, and the hold record
// says the merged heads could not be read.
func TestAFailedReadOfTheMergedHeadsKeepsThePodAsAnUnreadDecline(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newIdleRig(t)
	rig.stoppedImplementer(t, false)
	rig.runner.trees = mergedHeadsRefused{outboxTrees: rig.st}

	rig.w.releaseUnownedPods(ctx)
	rig.drain(t)

	if read, suspended := rig.rt.CallsOf("PodWorkspaceWork"), suspendedPods(rig); len(read) != 0 || suspended != 0 {
		t.Fatalf("the workspace was read %d times and %d pods were taken, want no read and the pod kept", len(read), suspended)
	}
	var reason string
	if err := rig.pool.QueryRow(ctx, `select reason from idle_release_declines where issue = $1`, rig.issue.Key).Scan(&reason); err != nil ||
		reason != pods.DeclineWorkspaceUnread {
		t.Fatalf("the recorded decline = %q, %v; want %s", reason, err, pods.DeclineWorkspaceUnread)
	}
	holds := rig.records(t).Holds
	if len(holds) != 1 || holds[0].Reason != workflow.IdleHoldUnownedWorkspaceUnread.String() ||
		!strings.Contains(holds[0].Detail, "merged heads") || !strings.Contains(holds[0].Detail, "the store refused the read") {
		t.Fatalf("holds = %+v, want one %s whose detail says the merged heads could not be read, and why", holds, workflow.IdleHoldUnownedWorkspaceUnread)
	}
}

// The log line of a declined release and its hold record (pod_holds.detail) name the work
// commits the read answered, the listed ones and the whole count, which is more than the read
// lists, and the merged heads its frame carried, so a reader can tell which commits held the pod
// and against which heads. The control is a record that names no merged head, whose line says so.
func TestADeclinedReleaseNamesItsCommitsAndTheMergedHeadsItsReadWasSent(t *testing.T) {
	t.Parallel()
	first, second, head := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	for _, tc := range []struct {
		name   string
		merged bool
		heads  string
	}{
		{name: "a record that names a merged head", merged: true, heads: "[" + snapshotHead + "]"},
		{name: "a record that names none", heads: "none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIdleRig(t)
			rig.stoppedImplementer(t, false)
			var logs syncBuffer
			rig.runner.log = slog.New(slog.NewJSONHandler(&logs, nil))
			if tc.merged {
				recordMergeSnapshot(t, rig.pool, rig.issues, rig.issue.Key, 7, snapshotHead)
			}
			rig.rt.ScriptWorkspaceWork(rig.issue.Key, runtime.WorkspaceWork{Head: head, Commits: []string{first, second}, Count: 25})

			rig.w.releaseUnownedPods(context.Background())
			rig.drain(t)

			want := fmt.Sprintf("25 commit(s) not on origin, working-copy change false, head %s, commits [%s %s], merged heads sent %s",
				head, first, second, tc.heads)
			lines := loggedMessages(t, logs.String(), "outbox: the release of an issue's pod is declined")
			if len(lines) != 1 || lines[0]["reason"] != want {
				t.Fatalf("the decline's lines = %v, want one whose reason is %q", lines, want)
			}
			if holds := rig.records(t).Holds; len(holds) != 1 || holds[0].Reason != workflow.IdleHoldUnownedUnpushedWork.String() || holds[0].Detail != want {
				t.Fatalf("holds = %+v, want one %s whose detail is %q", holds, workflow.IdleHoldUnownedUnpushedWork, want)
			}
		})
	}
}

// A pod update round reads the workspace before its replacement and sends that read the merged
// heads the record names: the merge snapshot's head, and none where the record names none. A round
// that does not break the pod, the one the project's controller asks for, keeps a pod whose read
// found work, and the keep's line names the work commits, their whole count and the heads the read
// was sent (workspaceRead.attrs), so a reader can tell which commits kept the pod and against which
// heads.
func TestAPodUpdateRoundSendsTheMergedHeadsAndItsKeepNamesThem(t *testing.T) {
	t.Parallel()
	first, second := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for _, tc := range []struct {
		name string
		want []string
	}{
		{name: "a record whose merge snapshot names a head", want: []string{snapshotHead}},
		{name: "a record that names no merged head"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			if tc.want != nil {
				recordMergeSnapshot(t, rig.pool, rig.records, podUpdateIssue, 7, snapshotHead)
			}
			rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{first, second}, Count: 25})

			rig.answerControllersRound(roles...)
			rig.roundEndsKept("over a workspace that holds unpushed commits", roles...)

			calls := rig.rt.CallsOf("WorkspaceWork")
			if len(calls) != 1 || !slices.Equal(calls[0].MergedHeads, tc.want) {
				t.Fatalf("the round's reads = %+v, want one read sent the merged heads %q", calls, tc.want)
			}
			lines := loggedMessages(t, rig.logs.String(), "supervise: the read of this update round's pod found work")
			if len(lines) != 1 {
				t.Fatalf("the keep's lines = %v, want one", lines)
			}
			line := lines[0]
			commits, _ := line["workspaceCommits"].([]any)
			heads, _ := line["workspaceMergedHeads"].([]any)
			if !slices.Equal(commits, []any{first, second}) || line["workspaceCommitCount"] != float64(25) || len(heads) != len(tc.want) ||
				(len(tc.want) == 1 && heads[0] != tc.want[0]) {
				t.Fatalf("the keep's line = %v, want the commits %s and %s of 25, and the merged heads %q", line, first, second, tc.want)
			}
		})
	}
}

// podlessRuntime is a runtime whose processes run in no pod, as tmux's do: it has runtime.Runtime's
// methods alone, so it is no runtime.PodWorkspaceReader, whatever runtime it wraps.
type podlessRuntime struct{ runtime.Runtime }

// A worker's launch carries the merged heads its issue's record names
// (runtime.SpawnSpec.MergedHeads), read from the daemon's store by the reader boot wires
// (launchMergedHeads) under a runtime that sends them with the read before the launch's own
// replacement of the issue's pod (runtime.PodWorkspaceReader, the Sandbox runtime's launchTaken;
// here the fake runtime): the merge snapshot's head, and none where the record names none. Under a
// runtime that is no runtime.PodWorkspaceReader, tmux's among them, boot wires no reader, so the
// launch of an issue whose record names a merged head reads no store and carries none. A read of
// them that fails fails the launch, naming the claim, as a failed read of the repository does.
func TestAWorkerLaunchCarriesTheMergedHeadsItsRecordNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	st := outboxTreeStore(t, pool)
	for _, key := range []string{"S1-2", "S1-3"} {
		putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "S1", Tree: "S1-1", Title: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	}
	recordMergeSnapshot(t, pool, records, "S1-2", 7, snapshotHead)
	launch := func(s specs, issue string) (runtime.SpawnSpec, claim.Token, error) {
		token, err := claim.NewToken("s1", issue, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		spec, err := s.SpawnSpec(ctx, supervise.Claim{Token: token, Issue: issue, Tree: "S1-1", Role: claim.RoleImplementer})
		return spec, token, err
	}

	s := specs{stateDir: t.TempDir(), project: "s1", prompts: composer, appOwners: noAppOwners, mergedHeads: launchMergedHeads(fake.NewRuntime(), st, "s1")}
	for issue, want := range map[string][]string{"S1-2": {snapshotHead}, "S1-3": nil} {
		if spec, _, err := launch(s, issue); err != nil || !slices.Equal(spec.MergedHeads, want) || (want == nil) != (spec.MergedHeads == nil) {
			t.Fatalf("the launch of %s carries the merged heads %q, %v; want %q", issue, spec.MergedHeads, err, want)
		}
	}

	s.mergedHeads = launchMergedHeads(podlessRuntime{fake.NewRuntime()}, st, "s1")
	if s.mergedHeads != nil {
		t.Fatal("launchMergedHeads answers a read of the store under a runtime that is no runtime.PodWorkspaceReader")
	}
	if spec, _, err := launch(s, "S1-2"); err != nil || spec.MergedHeads != nil {
		t.Fatalf("the launch of S1-2 under a runtime that is no runtime.PodWorkspaceReader carries the merged heads %q, %v; want none", spec.MergedHeads, err)
	}

	s.mergedHeads = func(context.Context, string) ([]string, error) { return nil, errors.New("the database refused") }
	if _, token, err := launch(s, "S1-2"); err == nil || !strings.Contains(err.Error(), "the merged heads of "+string(token)) ||
		!strings.Contains(err.Error(), "the database refused") {
		t.Fatalf("a launch whose merged heads cannot be read = %v, want its refusal naming the claim and the read", err)
	}
}
