package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	imageDriftTask     = "Make the image drift proof's commit on the open step's branch. Push the commit before ending the turn."
	imageDriftImage2   = "ghcr.io/example/worker@sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	imageDriftChange   = "image-drift-change.txt"
	imageDriftReceipt  = "image-drift-commit"
	imageDriftPatience = 2 * time.Minute
)

// The fake cluster owns an ephemeral disk for each pod. Its launchers and the daemon run the
// real workspace read and replacement. Only the agent's turn and the volume's provisioning are
// scripted. The published branch and commit live in a real bare Git origin.
func TestWholeDaemonImageDriftPreservesPublishedAndUnpublishedWork(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	git, jj := fixturegit.CompiledGit(t), fixturegit.CompiledJJ(t)
	origin, seed := filepath.Join(root, "origin.git"), filepath.Join(root, "seed")
	gitRun := fixturegit.Isolated(t, root)
	initBare, initSeed := fixturegit.InitBare(origin, "main"), fixturegit.InitWorkTree(seed, "main")
	initBare[0], initSeed[0] = git, git
	gitRun.Run(root, initBare...)
	gitRun.Run(root, initSeed...)
	gitRun.Run(seed, git, "-c", "user.name=Image drift", "-c", "user.email=drift@example.invalid", "commit", "--allow-empty", "-m", "Base")
	gitRun.Run(seed, git, "push", origin, "refs/heads/main")

	const nameA, nameB = "A", "B"
	volumes := map[string]imageDriftVolume{}
	plans := map[string]idleRigPlan{}
	t.Log("image drift: initialized the real Git origin; preparing the I1 daemon")
	r := newIdleWakeRigWith(t, idleRigOptions{StageBound: imageDriftPatience, BeforeBoot: func(r *idleWakeRig) {
		for _, issue := range r.issues {
			run := imageDriftOpenRun(r, issue)
			disk := filepath.Join(root, issue.name)
			ws, err := workspace.Location(disk, ghrepo.MustParse(liveRepo), issue.key)
			if err != nil {
				t.Fatal(err)
			}
			work := &idleRigImageDrift{Workspace: ws.Dir, Branch: run.Branch, Git: git, JJ: jj, Home: root,
				CommitGate: filepath.Join(root, "commit-"+issue.name), BackgroundFile: filepath.Join(disk, "job.log"),
				Push: issue.name == nameA}
			v := imageDriftVolume{root: disk, origin: origin, clone: ws.Clone, issue: issue.key, work: work}
			if err := v.provision(); err != nil {
				t.Fatal(err)
			}
			volumes[issue.pod] = v
			// The boot's start of each open step leaves the step's task pending on its claim, and
			// the daemon refuses the operator's deliver of the Git turn while an untaken task is
			// pending ("a delivery is already pending"). The role answers that task in a turn of
			// its own on I1, as the rig's ordinary role does (TakeTurn), so the Git task goes once
			// it has. The role outlives the daemon's restart as the shim does (every rig role
			// process redials its worker stream), so the I2 daemon finds each I1 pod's role, its
			// session and its writer still running.
			plans[issue.name] = idleRigPlan{TakeTurn: true, Background: []string{"async-job"}, ImageDrift: work}
			r.pods.mu.Lock()
			r.pods.workspaces[issue.key] = ws.Dir
			r.pods.mu.Unlock()
			t.Logf("image drift: seeded issue %s (%s) with claim %s and Git branch %s", issue.name, issue.key, run.Claim, run.Branch)
		}
		r.kube.mu.Lock()
		r.kube.onPodGone = func(pod string) {
			r.podGone(r.kube, pod)
			if v, ok := volumes[pod]; ok {
				if err := os.RemoveAll(v.root); err != nil {
					t.Errorf("discard the ephemeral disk of %s: %v", pod, err)
				}
			}
		}
		r.kube.onPodReady = func(pod, uid string, roles map[string]string) {
			if v, ok := volumes[pod]; ok {
				if _, err := os.Stat(v.clone); errors.Is(err, os.ErrNotExist) {
					if err := v.provision(); err != nil {
						t.Errorf("provision the new disk of %s: %v", pod, err)
						return
					}
				} else if err != nil {
					t.Errorf("read the disk of %s: %v", pod, err)
					return
				}
			}
			r.podReady(r.kube, pod, uid, roles)
		}
		r.kube.mu.Unlock()
	}}, plans, nameA, nameB)

	a, b := r.issue(nameA), r.issue(nameB)
	old := map[string]string{}
	open := map[string]imageDriftOpenStep{}
	st, err := testpg.OpenStore(t.Context(), r.cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	for _, issue := range []idleRigIssue{a, b} {
		uid, image := imageDriftPod(r, issue)
		if uid == "" || image != idleRigImage {
			t.Fatalf("setup: issue %s has pod %q on %q, want a pod on image I1", issue.name, uid, image)
		}
		old[issue.key] = uid
		writer := volumes[issue.pod].work.BackgroundFile
		r.observeStage("issue "+issue.name+"'s writer to write and report on I1", func(ctx context.Context) (bool, string) {
			c := imageDriftClaim(ctx, r, st, issue)
			size := imageDriftFileSize(writer)
			return c.ActivityBackground && size > 0, fmt.Sprintf("%s, writer bytes=%d", imageDriftClaimStatus(c), size)
		})
		open[issue.key] = imageDriftStep(r, st, issue)
	}

	// A new deployment changes only the configured worker image. It must discover drift on the
	// original pods, not on pods the test edited to simulate the new image.
	t.Log("image drift: stopping the I1 daemon before the image update")
	r.stopDaemon()
	t.Log("image drift: I1 daemon stopped")
	k := *r.cfg.Runtime.Kubernetes
	k.Image = imageDriftImage2
	r.cfg.Runtime.Kubernetes = &k
	t.Log("image drift: restarting the daemon with I2")
	r.restart()
	t.Log("image drift: I2 daemon restarted on the original store and cluster")
	for _, issue := range []idleRigIssue{a, b} {
		r.observeStage("the I2 daemon to mark issue "+issue.name+"'s I1 pod and see its live role", func(ctx context.Context) (bool, string) {
			c := imageDriftClaim(ctx, r, st, issue)
			marks := r.logged(quietMarkedLine, map[string]string{"issue": issue.key, "pod": old[issue.key]})
			return marks == 1 && c.Locator != nil && c.Locator.Sandbox != nil && c.Locator.Sandbox.PodUID == old[issue.key] &&
					(c.State == supervise.StateReady || c.State == supervise.StateIdle) && c.ActivityBackground,
				fmt.Sprintf("%s, marks for %s=%d", imageDriftClaimStatus(c), old[issue.key], marks)
		})
	}

	// A's role runs Git in the turn. Its commit is on origin while the turn is still open.
	turnA := imageDriftStartTurn(r, st, a, old[a.key], plans[nameA].ImageDrift)
	if head := gitRun.Run(root, git, "--git-dir="+origin, "rev-parse", "refs/heads/"+plans[nameA].ImageDrift.Branch); head != turnA.commit {
		t.Fatalf("before issue A's turn ends, origin holds %s, want its pushed commit %s", head, turnA.commit)
	}
	t.Logf("image drift: A's commit %s is on origin while the turn is open", turnA.commit)
	imageDriftEndTurn(r, st, a, old[a.key], turnA, plans[nameA].ImageDrift.BackgroundFile)
	registrationsA := r.agents.role(a.key, string(a.role)).Registered
	planA := plans[nameA]
	planA.Background = nil
	t.Log("image drift: allowing A's writer to stop before the daemon reads the workspace")
	r.agents.setPlan(a.key, string(a.role), planA)
	r.observeStage("issue A to report its writer stopped or leave the old pod", func(ctx context.Context) (bool, string) {
		uid, _ := imageDriftPod(r, a)
		c := imageDriftClaim(ctx, r, st, a)
		return uid != old[a.key] || (!c.ActivityBackground && c.ActivityAt.After(turnA.start)),
			fmt.Sprintf("%s, actual pod=%q", imageDriftClaimStatus(c), uid)
	})
	var newA string
	if !testwait.Holds(imageDriftPatience, idleRigPoll, func() bool {
		uid, image := imageDriftPod(r, a)
		if uid == "" || uid == old[a.key] || image != imageDriftImage2 {
			return false
		}
		newA = uid
		return true
	}) {
		uid, image := imageDriftPod(r, a)
		if uid == old[a.key] && image == idleRigImage {
			t.Fatalf("issue A stayed on image I1 after its background writer stopped: pod=%q image=%q\n%s", uid, image, r.diagnose())
		}
		t.Fatalf("issue A left its original pod but did not return on image I2: pod=%q image=%q\n%s", uid, image, r.diagnose())
	}
	t.Logf("image drift: A returned on I2 as pod %s", newA)
	imageDriftSessionOn(r, st, a, open[a.key], newA, registrationsA+1)
	r.observeStage("issue A's quiet replacement to finish", func(context.Context) (bool, string) {
		count := r.logged(quietReplacedLine, map[string]string{"issue": a.key, "pod": old[a.key]})
		return count == 1, fmt.Sprintf("completed replacements of %s=%d", old[a.key], count)
	})
	if got := gitRun.Run(root, git, "--git-dir="+origin, "rev-parse", "refs/heads/"+planA.ImageDrift.Branch); got != turnA.commit {
		t.Fatalf("after replacement, issue A's branch on origin holds %s, want %s", got, turnA.commit)
	}
	if got, err := os.ReadFile(filepath.Join(planA.ImageDrift.Workspace, imageDriftChange)); err != nil || string(got) != a.key+"\n" {
		t.Fatalf("issue A's replacement did not get the pushed file from origin: %q (%v)", got, err)
	}

	// B's analogous Git commit exists only in the old pod. Remove its last writer and wait for
	// either the kept record or the replacement a missing read would let through.
	turnB := imageDriftStartTurn(r, st, b, old[b.key], plans[nameB].ImageDrift)
	vB := volumes[b.pod]
	if got := gitRun.Run(root, git, "--git-dir="+vB.clone+"/.git", "cat-file", "-t", turnB.commit); got != "commit" {
		t.Fatalf("setup: B's object %s has type %q, want commit", turnB.commit, got)
	}
	if _, err := gitRun.Try(root, git, "--git-dir="+origin, "cat-file", "-e", turnB.commit+"^{commit}"); err == nil {
		t.Fatalf("setup: B's unpublished commit %s exists on origin", turnB.commit)
	}
	t.Logf("image drift: B's commit %s exists only on its I1 disk", turnB.commit)
	imageDriftEndTurn(r, st, b, old[b.key], turnB, vB.work.BackgroundFile)
	registrationsB := r.agents.role(b.key, string(b.role)).Registered
	planB := plans[nameB]
	planB.Background = nil
	t.Log("image drift: allowing B's writer to stop before the daemon reads the workspace")
	r.agents.setPlan(b.key, string(b.role), planB)
	// Keep the no-read control on a behavioral assertion: when B is replaced, inspect its new
	// clone before failing so that a lost commit is observed, not inferred from a missing log.
	if !testwait.Holds(imageDriftPatience, idleRigPoll, func() bool {
		uid, image := imageDriftPod(r, b)
		if uid != "" && uid != old[b.key] && image == imageDriftImage2 && r.pods.starts(b.pod) == 2 {
			gitRun.Run(root, git, "--git-dir="+filepath.Join(vB.clone, ".git"), "rev-parse", "--verify", "refs/remotes/origin/main")
			if _, err := gitRun.Try(root, git, "--git-dir="+vB.clone+"/.git", "cat-file", "-e", turnB.commit+"^{commit}"); err != nil {
				t.Fatalf("issue B was replaced and lost its unpublished commit %s", turnB.commit)
			}
			t.Fatalf("issue B was replaced despite its unpublished commit %s", turnB.commit)
		}
		return r.loggedWhere(quietKeptLine, func(line map[string]any) bool {
			commits, _ := line["workspaceCommits"].([]any)
			return line["issue"] == b.key && line["pod"] == old[b.key] && line["workspaceRead"] == "found work" &&
				line["workspaceCommitCount"] == float64(1) && slices.Contains(commits, any(turnB.commit))
		}) == 1
	}) {
		t.Fatalf("issue B's quiet replacement did not record that the read of the original pod found its unpublished commit %s\n%s", turnB.commit, r.diagnose())
	}
	t.Log("image drift: the workspace read reported B's commit and kept its I1 pod")
	if uid, image := imageDriftPod(r, b); uid != old[b.key] || image != idleRigImage || r.pods.stops(b.pod) != 0 {
		t.Fatalf("issue B did not keep pod %s on image I1: got %s on %s", old[b.key], uid, image)
	}
	decline, err := st.IdleDeclineOf(t.Context(), r.project, b.key)
	if err != nil || decline.PodUID != old[b.key] || !decline.Work || decline.CheckedAt.Before(turnB.start) {
		t.Fatalf("keepPodForRound did not persist the read that kept B's old pod: %+v (%v)", decline, err)
	}
	imageDriftSessionOn(r, st, b, open[b.key], old[b.key], registrationsB)
	if got := gitRun.Run(root, git, "--git-dir="+vB.clone+"/.git", "cat-file", "-t", turnB.commit); got != "commit" {
		t.Fatalf("issue B's kept disk has object type %q for %s, want commit", got, turnB.commit)
	}

	// After checking B, also require A's actual read result. A synthetic zero-value read would
	// look clean but would not carry a real working-copy head.
	if got := r.loggedWhere(quietReplacedLine, func(line map[string]any) bool {
		head, _ := line["workspaceHead"].(string)
		return line["issue"] == a.key && line["pod"] == old[a.key] && line["workspaceRead"] == "found no work" &&
			line["workspaceCommitCount"] == float64(0) && len(head) == 40 && line["keptVolume"] != true
	}); got != 1 {
		t.Fatalf("issue A has %d completed quiet replacements over a real clean read with no kept disk, want one", got)
	}
	var saves int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from outbox where issue in ($1, $2) and kind in ('issue_bundle', 'issue_release')`, a.key, b.key).Scan(&saves); err != nil || saves != 0 {
		t.Fatalf("workspace save or idle release rows for the two live pods: count=%d err=%v", saves, err)
	}
	wantRefs := []string{"refs/heads/main", "refs/heads/" + planA.ImageDrift.Branch}
	slices.Sort(wantRefs)
	if got := gitRun.Run(root, git, "--git-dir="+origin, "for-each-ref", "--format=%(refname)", "refs"); !slices.Equal(strings.Fields(got), wantRefs) {
		t.Fatalf("origin refs after replacement: %q, want only main and A's own pushed branch %q", got, planA.ImageDrift.Branch)
	}
	r.kube.requireServed(t)
}

func imageDriftPod(r *idleWakeRig, issue idleRigIssue) (uid, image string) {
	pod, ok := r.kube.controllerSandboxPodOf(issue.pod)
	if !ok || len(pod.pod.Spec.Containers) == 0 {
		return "", ""
	}
	return pod.uid, pod.pod.Spec.Containers[0].Image
}

func imageDriftClaim(ctx context.Context, r *idleWakeRig, st *store.Store, issue idleRigIssue) supervise.Claim {
	r.t.Helper()
	claim, found, err := st.ReadClaim(ctx, r.token(issue))
	if err != nil || !found {
		r.t.Fatalf("read the claim of issue %s: found=%t err=%v", issue.name, found, err)
	}
	return claim
}

func imageDriftClaimStatus(c supervise.Claim) string {
	pod := ""
	if c.Locator != nil && c.Locator.Sandbox != nil {
		pod = c.Locator.Sandbox.PodUID
	}
	pending := "none"
	if p := c.Pending; p != nil {
		pending = fmt.Sprintf("%s taken=%t", p.ID, !p.ConfirmedAt.IsZero())
	}
	return fmt.Sprintf("claim=%s, generation=%d, pod=%q, session=%q, start=%s, end=%s, activity=%s, writer=%t, pending=%s",
		c.State, c.Generation, pod, c.Session, c.LastTurnStart, c.LastTurnEnd, c.ActivityAt, c.ActivityBackground, pending)
}

func imageDriftOpenRun(r *idleWakeRig, issue idleRigIssue) record.Run {
	r.t.Helper()
	var runs []record.Run
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		runs, err = r.records.OpenRuns(ctx, tx, []string{issue.key})
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	if len(runs) != 1 || runs[0].Claim != r.token(issue) || runs[0].Branch == "" {
		r.t.Fatalf("the open step of issue %s does not name its implementer and branch: %+v", issue.name, runs)
	}
	return runs[0]
}

type imageDriftOpenStep struct {
	run                  record.Run
	session, sessionFile string
}

func imageDriftStep(r *idleWakeRig, st *store.Store, issue idleRigIssue) imageDriftOpenStep {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 15*time.Second)
	defer cancel()
	c := imageDriftClaim(ctx, r, st, issue)
	if c.Session == "" || c.SessionFile == "" {
		r.t.Fatalf("the open step of issue %s has no registered session", issue.name)
	}
	return imageDriftOpenStep{run: imageDriftOpenRun(r, issue), session: c.Session, sessionFile: c.SessionFile}
}

func imageDriftSessionOn(r *idleWakeRig, st *store.Store, issue idleRigIssue, step imageDriftOpenStep, pod string, registrations int) {
	r.t.Helper()
	r.observeStage("the open step of "+issue.name+" to have a ready session", func(ctx context.Context) (bool, string) {
		c := imageDriftClaim(ctx, r, st, issue)
		count := r.agents.role(issue.key, string(issue.role)).Registered
		return c.Locator != nil && c.Locator.Sandbox != nil && c.Locator.Sandbox.PodUID == pod &&
				(c.State == supervise.StateReady || c.State == supervise.StateIdle) && c.UpdateRound == "" && count >= registrations,
			fmt.Sprintf("%s, registrations=%d, want %d on pod %s", imageDriftClaimStatus(c), count, registrations, pod)
	})
	ready := imageDriftStep(r, st, issue)
	seen := r.agents.role(issue.key, string(issue.role))
	if ready.run.Ref != step.run.Ref || ready.session != step.session || ready.sessionFile != step.sessionFile ||
		seen.Session != step.session || seen.Registered != registrations {
		r.t.Fatalf("issue %s's open step or its one session changed: before=%+v after=%+v registrations=%d want=%d", issue.name, step, ready, seen.Registered, registrations)
	}
	if issue.name == "A" && seen.Resumes[registrations-1] != step.sessionFile {
		r.t.Fatalf("issue A's next pod resumed %q, want the open step's saved session %q", seen.Resumes[registrations-1], step.sessionFile)
	}
	ctx, cancel := context.WithTimeout(r.t.Context(), 15*time.Second)
	defer cancel()
	holder, state, err := roleHolderLookup(r.listener.url, listenerCredential{})(ctx, string(step.run.Claim))
	if err != nil || holder != step.session || state != "live" {
		r.t.Fatalf("Envoy holds %q (%s) for issue %s's open step, want live session %q: %v", holder, state, issue.name, step.session, err)
	}
}

type imageDriftOpenTurn struct {
	commit string
	start  time.Time
}

func imageDriftStartTurn(r *idleWakeRig, st *store.Store, issue idleRigIssue, uid string, work *idleRigImageDrift) imageDriftOpenTurn {
	t := r.t
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	before := imageDriftClaim(ctx, r, st, issue)
	pulls := imageDriftQuietPulls(ctx, r, issue)
	t.Logf("image drift: delivering the Git turn to issue %s (%s)", issue.name, before.Token)
	status, body := r.api.requestUnder(ctx, http.MethodPost, "/legion/v1/operator/claims/"+string(before.Token)+"/deliver", api.DeliverRequest{Task: imageDriftTask}, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("start the turn of issue %s: %d %s", issue.name, status, body)
	}
	var turn imageDriftOpenTurn
	r.observeStage("the scheduler to judge issue "+issue.name+" while its turn is held", func(ctx context.Context) (bool, string) {
		imageDriftStillOnI1(r, issue, uid, "its turn ended before its report")
		c := imageDriftClaim(ctx, r, st, issue)
		if c.State != supervise.StateWorking || !c.LastTurnStart.After(before.LastTurnStart) {
			return false, imageDriftClaimStatus(c)
		}
		turn.start = c.LastTurnStart
		judged := imageDriftJudged(ctx, r, issue, uid, pulls)
		return judged, fmt.Sprintf("%s, judged turn on old pod=%t", imageDriftClaimStatus(c), judged)
	})
	t.Logf("image drift: allowing issue %s's held turn to make its Git commit", issue.name)
	if err := os.WriteFile(work.CommitGate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.observeStage("the Git commit of issue "+issue.name+" while its turn is still open", func(ctx context.Context) (bool, string) {
		imageDriftStillOnI1(r, issue, uid, "its turn ended before its report")
		for _, receipt := range r.agents.messages(issue.key, string(issue.role)) {
			if receipt.ID == imageDriftReceipt {
				turn.commit = receipt.Text
				return true, "commit=" + turn.commit
			}
		}
		return false, imageDriftClaimStatus(imageDriftClaim(ctx, r, st, issue))
	})
	last, end := context.WithTimeout(t.Context(), 15*time.Second)
	defer end()
	if c := imageDriftClaim(last, r, st, issue); c.State != supervise.StateWorking || !c.LastTurnStart.Equal(turn.start) || c.LastTurnEnd.After(turn.start) {
		t.Fatalf("issue %s's turn ended before its report: claim now %s, start=%s, end=%s", issue.name, c.State, c.LastTurnStart, c.LastTurnEnd)
	}
	return turn
}

func imageDriftEndTurn(r *idleWakeRig, st *store.Store, issue idleRigIssue, uid string, turn imageDriftOpenTurn, written string) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 15*time.Second)
	defer cancel()
	pulls := imageDriftQuietPulls(ctx, r, issue)
	r.t.Logf("image drift: allowing issue %s's turn-end report with a writer still running", issue.name)
	r.agents.releaseTurn(issue.key, string(issue.role))
	r.observeStage("the scheduler to judge issue "+issue.name+" after its turn ended with a background writer", func(ctx context.Context) (bool, string) {
		imageDriftStillOnI1(r, issue, uid, "its background job was still writing")
		c := imageDriftClaim(ctx, r, st, issue)
		return c.LastTurnStart.Equal(turn.start) && c.LastTurnEnd.After(turn.start) && c.ActivityAt.After(turn.start) &&
				c.ActivityBackground && imageDriftJudged(ctx, r, issue, uid, pulls),
			imageDriftClaimStatus(c)
	})
	size := imageDriftFileSize(written)
	r.observeStage("issue "+issue.name+"'s job to write again after the turn", func(context.Context) (bool, string) {
		imageDriftStillOnI1(r, issue, uid, "its background job was still writing")
		now := imageDriftFileSize(written)
		return now > size, fmt.Sprintf("writer bytes=%d, at the turn end=%d", now, size)
	})
}

func imageDriftQuietPulls(ctx context.Context, r *idleWakeRig, issue idleRigIssue) int64 {
	r.t.Helper()
	var pulls int64
	if err := r.pool.QueryRow(ctx, `select pulls from quiet_replacements where project = $1 and issue = $2`, r.project, issue.key).Scan(&pulls); err != nil {
		r.t.Fatal(err)
	}
	return pulls
}

func imageDriftJudged(ctx context.Context, r *idleWakeRig, issue idleRigIssue, pod string, after int64) bool {
	r.t.Helper()
	var judged bool
	if err := r.pool.QueryRow(ctx, `select exists (select 1 from quiet_replacements where project = $1 and issue = $2 and pod = $3 and pulls > $4 and due > now())`,
		r.project, issue.key, pod, after).Scan(&judged); err != nil {
		r.t.Fatal(err)
	}
	return judged
}

func imageDriftStillOnI1(r *idleWakeRig, issue idleRigIssue, old, why string) {
	r.t.Helper()
	uid, image := imageDriftPod(r, issue)
	if uid != old || image != idleRigImage || r.kube.mode(issue.pod) != "Running" {
		r.t.Fatalf("issue %s: %s. Original pod %s, current pod %s on %s", issue.name, why, old, uid, image)
	}
}

func imageDriftFileSize(name string) int64 {
	if info, err := os.Stat(name); err == nil {
		return info.Size()
	}
	return -1
}

// An ephemeral image-proof volume has a distinct Git object database, even though both pods
// have the same origin. Recreating it clones only what origin holds, never the old pod's files.
type imageDriftVolume struct {
	root, origin, clone, issue string
	work                       *idleRigImageDrift
}

func (v imageDriftVolume) provision() error {
	for _, dir := range []string{filepath.Dir(v.clone), filepath.Dir(v.work.Workspace)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	w := v.work
	if _, err := w.command(v.root, w.Git, "clone", "--no-local", v.origin, v.clone); err != nil {
		return err
	}
	if _, err := w.command(v.clone, w.JJ, "git", "init", "--colocate"); err != nil {
		return err
	}
	base := "main@origin"
	if _, err := w.command(v.clone, w.Git, "show-ref", "--verify", "--quiet", "refs/remotes/origin/"+w.Branch); err == nil {
		base = w.Branch + "@origin"
	} else if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 1 {
		return err
	}
	_, err := w.command(v.clone, w.JJ, "workspace", "add", w.Workspace, "--name", strings.ToLower(v.issue), "--revision", base, "-R", v.clone)
	return err
}

// idleRigImageDrift is passed to the existing role stand-in over its plan route. The agent
// commits and optionally pushes on its own turn, before the harness lets it send agent_end.
type idleRigImageDrift struct {
	Workspace, Branch, Git, JJ, Home string
	CommitGate, BackgroundFile       string
	Push                             bool
}

func (w idleRigImageDrift) command(dir, program string, args ...string) (string, error) {
	cmd := exec.Command(program, args...)
	cmd.Dir = dir
	cmd.Env = append(fixtureenv.Isolated(w.Home), "JJ_USER=Image drift", "JJ_EMAIL=drift@example.invalid")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s %v in %s: %w: %s", program, args, dir, err, stderr.String())
	}
	return strings.TrimSpace(string(out)), nil
}

func (w idleRigImageDrift) writeBackground() error {
	f, err := os.OpenFile(w.BackgroundFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString("background write\n")
	return errors.Join(err, f.Close())
}

func (w idleRigImageDrift) commit(issue string) (string, error) {
	if err := os.WriteFile(filepath.Join(w.Workspace, imageDriftChange), []byte(issue+"\n"), 0o600); err != nil {
		return "", err
	}
	if _, err := w.command(w.Workspace, w.JJ, "commit", "-m", "Image drift proof of "+issue); err != nil {
		return "", err
	}
	if _, err := w.command(w.Workspace, w.JJ, "bookmark", "set", w.Branch, "-r", "@-"); err != nil {
		return "", err
	}
	if w.Push {
		if _, err := w.command(w.Workspace, w.JJ, "git", "push", "--remote", "origin", "--bookmark", w.Branch); err != nil {
			return "", err
		}
	}
	return w.command(w.Workspace, w.JJ, "log", "--no-graph", "--ignore-working-copy", "-r", "@-", "-T", "commit_id")
}

func (p *idleRigRoleProcess) imageDriftTurn(prompt shimwire.Prompt, work idleRigImageDrift) error {
	if err := p.writer.WriteFrame(shimwire.AgentStart{}); err != nil {
		return err
	}
	go func() {
		if err := p.finishImageDriftTurn(prompt, work); err != nil {
			fmt.Fprintf(os.Stderr, "idle rig role process: image drift turn of %s: %v\n", p.pod, err)
		}
	}()
	return nil
}

func (p *idleRigRoleProcess) finishImageDriftTurn(prompt shimwire.Prompt, work idleRigImageDrift) error {
	// Leave the frame loop responsive while the scheduler judges the open turn. Wait for the
	// test's commit gate before making any unpushed work, so that work cannot mask the early cut.
	// The wait asks at the rig's pace and, as before, has no end of its own: this goroutine has no
	// t to fail, and the test's own waits fail by name where the gate never opens.
	var statErr error
	gate := func() bool {
		_, err := os.Stat(work.CommitGate)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			statErr = err
			return true
		}
		return err == nil
	}
	for opened := false; !opened; {
		opened = testwait.Holds(time.Minute, idleRigPoll, gate)
	}
	if statErr != nil {
		return statErr
	}
	commit, err := work.commit(p.pod)
	if err != nil {
		return err
	}
	if err := p.post(p.rig+"/agent/record", map[string]any{
		"pod": p.pod, "role": p.role, "kind": imageDriftReceipt, "id": imageDriftReceipt, "delivery": prompt.DeliveryID, "text": commit,
	}, nil); err != nil {
		return err
	}
	if err := p.post(p.rig+"/agent/turn", map[string]any{"pod": p.pod, "role": p.role}, nil); err != nil {
		return err
	}
	if err := p.writer.WriteFrame(shimwire.AgentEnd{}); err != nil {
		return err
	}
	if err := p.writer.WriteFrame(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true}); err != nil {
		return err
	}
	return p.reportActivity()
}
