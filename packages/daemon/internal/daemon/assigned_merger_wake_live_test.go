package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The live driver's two issues, one tree: the root, whose merger is sent a merge-queue removal,
// and its child, whose merger is woken by a CI settlement.
const (
	assignedWakeRemoval    = "assigned-removal"
	assignedWakeSettlement = "assigned-settlement"
)

// assignedWakeLimit bounds each wait of the driver on a delivery or on a recorded wait, below
// the test binary's deadline on the remote route.
const assignedWakeLimit = 5 * time.Minute

// assignedWakeBackstopMinutes is the release's backstop of this driver: an hour, so no backstop of
// either merger wakes its pod inside a delivery window, where the backstop's own start would bring
// the merger back whatever the gate holds.
const assignedWakeBackstopMinutes = 60

// TestAssignedMergerWakeLive is the live proof of an assigned merger's wake while a changed spec
// waits for approval, on the idle rig (idle_rig_test.go): a real daemon, Postgres, nats-server,
// Envoy listener, and one `legion launcher` per role with scripted agents. Two mergers of one tree
// are seeded at work on their current merging entry, and one pass of the idle tick releases both
// pods. A new version of the tree's spec then closes its design gate, on the record and in
// Dispatch. A merge-queue removal reaches the first merger and a CI settlement the second, each
// through the daemon's intake: each merger's pod comes back and its session receives its message
// while the gate stays closed and neither issue leaves merging. In the same window the first phase
// of an unstarted member and the start of a member's merger entering merging are queued: the
// executor attempts each, records its design-gate wait, and launches neither.
func TestAssignedMergerWakeLive(t *testing.T) {
	t.Parallel()
	github := newAssignedWakeGitHub(t)
	rig := newIdleWakeRigWith(t, idleRigOptions{BackstopMinutes: assignedWakeBackstopMinutes, GitHubURL: github.url,
		Mergers: []string{assignedWakeRemoval, assignedWakeSettlement}}, nil, assignedWakeRemoval, assignedWakeSettlement)
	defer func() {
		if t.Failed() {
			t.Log(rig.diagnose())
		}
	}()
	removal, settled := rig.issue(assignedWakeRemoval), rig.issue(assignedWakeSettlement)
	github.serve(removal.key, settled.key)
	for _, issue := range []idleRigIssue{removal, settled} {
		var serving uint64
		var given, served, entry int64
		if err := rig.pool.QueryRow(context.Background(), `select c.serving_generation, c.given_entry, c.served_entry, p.entry
			from claims c join phases p on p.issue = c.issue and p.role = c.role where c.token = $1`, string(rig.token(issue))).Scan(
			&serving, &given, &served, &entry); err != nil {
			t.Fatalf("read the assignment of %s's merger: %v", issue.key, err)
		}
		if serving != 1 || given != entry || served != entry || entry < 1 {
			t.Fatalf("%s's merger serves run %d, given entry %d and served entry %d beside phases entry %d; want it assigned to entry %d of run 1",
				issue.key, serving, given, served, entry, entry)
		}
		t.Logf("assignment: %s (tree %s) merger %s serves run %d at merging entry %d on pull request %s#%d at %s",
			issue.key, issue.tree, rig.token(issue), serving, served, liveRepo, idleRigPullNumber(issue.key), idleRigHead(issue.key))
	}

	rig.quiet()
	rig.awaitReleased(removal, settled)
	for _, issue := range []idleRigIssue{removal, settled} {
		// The release deletes the pod and its Sandbox before it records itself
		// (outbox.recordPodRelease), so awaitReleased can end before that record exists.
		idleRigEventually(t, "the record of "+issue.key+"'s release", func() bool {
			var recorded bool
			if err := rig.pool.QueryRow(context.Background(), `select exists (select 1 from pod_releases
				where project = $1 and issue = $2)`, rig.project, issue.key).Scan(&recorded); err != nil {
				t.Fatalf("read whether the release of %s is recorded: %v", issue.key, err)
			}
			return recorded
		})
		t.Logf("release: %s's merger %s is %s by %s, its pod released at %s", issue.key, rig.token(issue), supervise.StateSuspended,
			supervise.SuspendedByReleased, rig.newestReleaseAt(issue).UTC().Format(time.RFC3339))
	}
	before := map[string]int{
		removal.key: len(rig.agents.messages(removal.key, string(removal.role))),
		settled.key: len(rig.agents.prompts(settled.key, string(settled.role))),
	}

	assignedWakeCloseGate(t, rig, removal.tree, removal, settled)
	t.Logf("gate: the spec of %s stands at version 2 with version 1 approved, on the record and in Dispatch", removal.tree)
	firstPhase := assignedWakeQueue(t, rig, removal.tree, rig.cfg.Project+"-3", claim.RolePlanner, phase.Planning, phase.Admitted)
	mergerStart := assignedWakeQueue(t, rig, removal.tree, rig.cfg.Project+"-4", claim.RoleMerger, phase.Merging, phase.Reviewing)

	removalEvent := assignedWakePublishRemoval(t, rig, removal)
	t.Logf("event: merge-queue removal %s of %s#%d at %s for %s", removalEvent, liveRepo, idleRigPullNumber(removal.key),
		idleRigHead(removal.key), removal.key)
	rig.publishSettlement(settled)
	t.Logf("event: CI settlement checks-%s of %s#%d at %s for %s", settled.key, liveRepo, idleRigPullNumber(settled.key),
		idleRigHead(settled.key), settled.key)

	removalText := fmt.Sprintf("pull request %s#%d", liveRepo, idleRigPullNumber(removal.key))
	assignedWakeAwait(t, rig, "the removal to reach "+removal.key+"'s resumed merger session while the design gate is closed", removal.key, func() bool {
		return idleRigCount(rig.agents.messages(removal.key, string(removal.role))[before[removal.key]:], removalText) > 0
	})
	if got := rig.agents.messages(removal.key, string(removal.role))[before[removal.key]:]; idleRigCount(got, removalText) != 1 ||
		idleRigCount(got, "names no reason") != 1 {
		t.Fatalf("%s's resumed merger session received %v, want the removal of %s once", removal.key, idleRigTexts(got), removalText)
	}
	t.Logf("assertion: %s's resumed merger session %s received the removal once", removal.key, rig.session(removal))
	assignedWakeStillClosed(t, rig, removal.tree, removal, settled)

	settlementText := "The wake is a CI settlement on your pull request's head: " + idleRigHead(settled.key)[:12] + " passed every check"
	assignedWakeAwait(t, rig, "the settlement to reach "+settled.key+"'s resumed merger session while the design gate is closed", settled.key, func() bool {
		return idleRigCount(rig.agents.prompts(settled.key, string(settled.role))[before[settled.key]:], settlementText) > 0
	})
	if got := rig.agents.prompts(settled.key, string(settled.role))[before[settled.key]:]; idleRigCount(got, settlementText) != 1 {
		t.Fatalf("%s's resumed merger session was given %v, want the settlement's task once", settled.key, idleRigTexts(got))
	}
	t.Logf("assertion: %s's resumed merger session %s received the settlement once", settled.key, rig.session(settled))
	assignedWakeStillClosed(t, rig, removal.tree, removal, settled)

	for _, unstarted := range []assignedWakeUnstarted{firstPhase, mergerStart} {
		var last string
		assignedWakeAwait(t, rig, "the executor to record the design-gate wait of "+unstarted.what, unstarted.key, func() bool {
			if err := rig.pool.QueryRow(context.Background(), `select coalesce(max(last_error), '') from outbox where issue = $1 and kind = $2`,
				unstarted.key, string(record.OutboxKindSupervise)).Scan(&last); err != nil {
				t.Fatalf("read the start of %s: %v", unstarted.what, err)
			}
			return strings.Contains(last, "design gate")
		})
		t.Logf("wait: %s: %s", unstarted.what, last)
		for _, listed := range rig.api.claims() {
			if listed.Token == unstarted.token {
				t.Fatalf("%s holds the claim %+v while the design gate is closed, want no launch", unstarted.what, listed)
			}
		}
		if pod := sandbox.SandboxName(unstarted.token); rig.kube.pod(pod) || rig.kube.sandbox(pod) != nil {
			t.Fatalf("%s has the pod %s while the design gate is closed, want no launch", unstarted.what, pod)
		}
		t.Logf("assertion: %s recorded its design-gate wait and launched nothing", unstarted.what)
	}
	assignedWakeStillClosed(t, rig, removal.tree, removal, settled)
}

// assignedWakeAwait waits for condition within assignedWakeLimit, asking it at the rig's pace, and
// fails naming what it waited for and every outbox row of issue as the wait left it: its kind, its
// tries and what it last waited on, which says what held a message or a start that never came.
func assignedWakeAwait(t *testing.T, rig *idleWakeRig, what, issue string, condition func() bool) {
	t.Helper()
	if testwait.Holds(testwait.Bounded(t, assignedWakeLimit, time.Second), idleRigPoll, condition) {
		return
	}
	rows, err := rig.pool.Query(context.Background(), `select kind, attempts, last_error from outbox where issue = $1 order by id`, issue)
	if err != nil {
		t.Fatalf("timed out waiting for %s, and read none of the outbox rows of %s: %v", what, issue, err)
	}
	defer rows.Close()
	var held []string
	for rows.Next() {
		var kind, last string
		var attempts int
		if err := rows.Scan(&kind, &attempts, &last); err != nil {
			t.Fatalf("timed out waiting for %s, and read none of the outbox rows of %s: %v", what, issue, err)
		}
		held = append(held, fmt.Sprintf("%s after %d tries: %q", kind, attempts, last))
	}
	t.Fatalf("timed out waiting for %s; the outbox rows of %s: %v", what, issue, held)
}

// assignedWakeGitHub is GitHub's REST API as the live driver's daemon reads it: repositoriesGitHub's
// answers, and besides them each pull request the driver serves (serve), open and mergeable at
// its head with no reviews, and an empty list of open pull requests on liveRepo.
type assignedWakeGitHub struct {
	url   string
	mu    sync.Mutex
	pulls map[int]string
}

func newAssignedWakeGitHub(t *testing.T) *assignedWakeGitHub {
	t.Helper()
	g := &assignedWakeGitHub{pulls: map[int]string{}}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		rest, isRepository := strings.CutPrefix(r.URL.Path, "/repos/")
		parts := strings.Split(rest, "/")
		switch {
		case r.Method == http.MethodGet && isRepository && len(parts) == 2:
			_, _ = io.WriteString(w, `{"full_name":"`+parts[0]+"/"+parts[1]+`","default_branch":"main"}`)
			return
		case answerRoleFileRead(w, r):
			return
		case r.Method == http.MethodGet && g.answered(w, r.URL.Path):
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}})
	return g
}

// serve makes GitHub hold the pull request of each issue key, open at its head.
func (g *assignedWakeGitHub) serve(keys ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, key := range keys {
		g.pulls[idleRigPullNumber(key)] = key
	}
}

// answered writes the answer to a GET of path where path is liveRepo's list of pull requests or
// one the driver serves, with its reviews, and says whether it did.
func (g *assignedWakeGitHub) answered(w http.ResponseWriter, path string) bool {
	rest, ours := strings.CutPrefix(path, "/repos/"+liveRepo+"/pulls")
	if !ours {
		return false
	}
	if rest == "" {
		_, _ = io.WriteString(w, `[]`)
		return true
	}
	numbered, tail, _ := strings.Cut(strings.TrimPrefix(rest, "/"), "/")
	number, err := strconv.Atoi(numbered)
	g.mu.Lock()
	key, served := g.pulls[number]
	g.mu.Unlock()
	if err != nil || !served {
		return false
	}
	var answer any
	switch tail {
	case "reviews":
		answer = []any{}
	case "":
		answer = map[string]any{
			"number": number, "state": "open", "merged": false, "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number),
			"mergeable": true, "mergeable_state": "clean", "base": map[string]string{"ref": "main"},
			"head": map[string]string{"ref": "legion/" + key, "sha": idleRigHead(key)},
		}
	default:
		return false
	}
	_ = json.NewEncoder(w).Encode(answer)
	return true
}

// assignedWakeCloseGate records a new version of tree's spec waiting for a person: version 2 over
// version 1 approved, as Dispatch shows it too. Each merger's holders took version 1, so the
// mergers are owed no news of the approved design.
func assignedWakeCloseGate(t *testing.T, rig *idleWakeRig, tree string, mergers ...idleRigIssue) {
	t.Helper()
	approved := 1
	rig.board.approve("spec-"+tree, approved, 2)
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range mergers {
			if err := rig.records.RaiseTold(ctx, tx, issue.key, record.AudienceHolder, "",
				raisedTo(map[record.DesignStep]int{record.DesignStepSpec: approved}), time.Now().UTC()); err != nil {
				return err
			}
		}
		return rig.records.PutGate(ctx, tx, record.DesignGate{Issue: tree, Step: record.DesignStepSpec, ArtifactID: "spec-" + tree,
			LatestVersion: 2, ApprovedVersion: &approved, EverOpened: true})
	}); err != nil {
		t.Fatalf("close the design gate of %s: %v", tree, err)
	}
}

// assignedWakeStillClosed holds that tree's gate still waits on version 2 and that each merger's
// issue still stands in merging.
func assignedWakeStillClosed(t *testing.T, rig *idleWakeRig, tree string, mergers ...idleRigIssue) {
	t.Helper()
	var gates map[record.DesignStep]record.DesignGate
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		gates, err = rig.records.GatesOf(ctx, tx, tree)
		return err
	}); err != nil {
		t.Fatalf("read the design gate of %s: %v", tree, err)
	}
	if spec := gates[record.DesignStepSpec]; record.GateOpen(spec) || spec.LatestVersion != 2 {
		t.Fatalf("the spec gate of %s is %+v, want version 2 still waiting", tree, spec)
	}
	for _, issue := range mergers {
		var at string
		if err := rig.pool.QueryRow(context.Background(), `select phase from issues where key = $1`, issue.key).Scan(&at); err != nil {
			t.Fatalf("read the phase of %s: %v", issue.key, err)
		}
		if at != string(phase.Merging) {
			t.Fatalf("%s stands in %s, want %s", issue.key, at, phase.Merging)
		}
	}
	t.Logf("assertion: the spec gate of %s is closed and %d mergers' issues stand in merging", tree, len(mergers))
}

// assignedWakeUnstarted is one start the driver queued for work that has not started: what names
// it, its issue, and the claim it would launch.
type assignedWakeUnstarted struct {
	what  string
	key   string
	token claim.Token
}

// assignedWakeQueue records key as a child of tree in phase at, its role's phases row raised to
// entry 1 from from, and queues that role's start of the entry: from admitted, the member's first
// phase (firstPhaseStart), and from reviewing, a merger's start into merging, which no claim
// serves yet.
func assignedWakeQueue(t *testing.T, rig *idleWakeRig, tree, key string, role claim.Role, at, from phase.Phase) assignedWakeUnstarted {
	t.Helper()
	status := workflow.PhaseStatus(at)
	rig.board.place(key, status, tree, false)
	parent := tree
	putOutboxIssue(t, rig.pool, rig.records, record.Issue{Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo,
		Project: rig.cfg.Project, Tree: tree, Parent: &parent, Title: "Unstarted work", Phase: at, Generation: 1, Status: status, Rank: "U"})
	task := "Work the " + string(at) + " phase."
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: role, Entry: 1, EntryFrom: from, EntryTask: task,
			EntryRaisedAt: time.Now().UTC()})
	}); err != nil {
		t.Fatalf("record the %s row of %s: %v", role, key, err)
	}
	enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, key, record.SuperviseRequest{Op: "start", Tree: tree, Role: role,
		Generation: 1, Phase: at, Entry: 1, Task: task}, time.Now()))
	token, err := claim.NewToken(rig.project, key, role)
	if err != nil {
		t.Fatal(err)
	}
	return assignedWakeUnstarted{what: fmt.Sprintf("the %s start of %s (entry 1 from %s)", role, key, from), key: key, token: token}
}

// assignedWakePublishRemoval publishes GitHub's `dequeued` of issue's pull request at its head as
// Envoy's listener relays it, and returns its event id.
func assignedWakePublishRemoval(t *testing.T, rig *idleWakeRig, issue idleRigIssue) string {
	t.Helper()
	number := idleRigPullNumber(issue.key)
	payload, err := json.Marshal(map[string]string{
		"kind": "pr", "action": "dequeued", "repo": liveRepo, "number": strconv.Itoa(number),
		"title": "the issue the merge queue let go", "author": "legion-implement[bot]",
		"url":      fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number),
		"head_sha": idleRigHead(issue.key), "before": "", "sender": "github-merge-queue[bot]", "head_ref": claim.IssueBranch(issue.key),
		"head_repo": liveRepo, "base_ref": "main", "merged": "false", "merge_commit_sha": "", "merged_by": "",
		"updated_at": time.Now().UTC().Format(time.RFC3339), "body": "Dispatch: " + issue.key,
	})
	if err != nil {
		t.Fatalf("encode the dequeued payload: %v", err)
	}
	event := "dequeued-" + issue.key
	rig.publish(fmt.Sprintf("notifications.github.%s.pr.%d", strings.ReplaceAll(liveRepo, "/", "."), number), "github", event, string(payload))
	return event
}
