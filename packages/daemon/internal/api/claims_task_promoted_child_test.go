package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

const (
	formerRootOfTheChild = "LEGION-200"
	promotedChild        = "LEGION-208"
)

func architectEntryAndSlots(t *testing.T, h *harness) (entry int64, slots int) {
	t.Helper()
	if err := h.store.Pool().QueryRow(t.Context(), `select
		(select coalesce(max(entry), 0) from phases where issue = $1 and role = 'architect'),
		(select count(*) from slots where issue = $1)`, promotedChild).Scan(&entry, &slots); err != nil {
		t.Fatalf("read the architect's entry and the slot of %s: %v", promotedChild, err)
	}
	return entry, slots
}

func childArchitectOfAClosedRoot(t *testing.T, at phase.Phase) (*harness, liveClaim, []intake.Handler) {
	t.Helper()
	h, engine, _ := newWorkflowHarness(t, workflow.Config{Project: testDispatchProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour})
	records, root, approved := record.NewStore(), formerRootOfTheChild, 1
	admission := admit.New(records, engine, 2, testDispatchProject, slog.New(slog.NewTextHandler(io.Discard, nil)))
	handlers := admit.Handlers(records, testDispatchProject, engine, admission)
	h.recordIssue(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: testDispatchProject, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "A", HandedOver: true, LastDispatchSeq: 3})
	h.recordIssue(record.Issue{Key: promotedChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root,
		Project: testDispatchProject, Title: "the child", Phase: at, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "B", HandedOver: true, LastDispatchSeq: 4})
	admitted := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: root, Index: 0, AdmittedAt: admitted}); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: promotedChild, Index: 1, AdmittedAt: admitted}); err != nil {
			return err
		}
		return records.PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26", LatestVersion: 1, ApprovedVersion: &approved})
	}); err != nil {
		t.Fatalf("seed the slots and the gate of %s: %v", root, err)
	}
	token, boot := h.launchIn(root, promotedChild, claim.RoleArchitect)
	session := "ses_architect_LEGION-208"
	architect := liveClaim{h: h, token: token, session: session, secret: h.registered(boot, session).Secret, tree: root, issue: promotedChild}
	machine := machineOf(t, architect)
	if err := machine.Handle(t.Context(), supervise.RequestReady{Claim: token, Generation: machine.Claim().Generation, Session: session}); err != nil {
		t.Fatalf("ready %s: %v", token, err)
	}
	if result, err := intake.ApplyFact(t.Context(), h.store.Pool(), "dispatch", "close-of-the-root", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets",
		Seq: 5, Type: "issue.closed", Status: record.DoneStatus, Title: root, Rank: "A", HandedOver: true, PersonActor: "smoke", StatusChanged: true}, handlers...); err != nil || result.Refusal != nil {
		t.Fatalf("close %s = %+v, %v; want it taken", root, result.Refusal, err)
	}
	child := recordedChild(t, h, promotedChild)
	entry, slots := architectEntryAndSlots(t, h)
	if closed := recordedChild(t, h, root); !closed.Lingers() || child.Tree != root || slots != 1 || entry != 0 || owedEntryStarts(t, h, claim.RoleArchitect) != 0 {
		t.Fatalf("after the close %s lingers %t, and LEGION-208 is in tree %s with %d slots, entry %d and %d architect starts; want a lingering root, its child with its slot, no entry and no start: the case's own premise",
			root, closed.Lingers(), child.Tree, slots, entry, owedEntryStarts(t, h, claim.RoleArchitect))
	}
	return h, architect, handlers
}

// The request reads the issue once, before its transaction, and picks its locks from that read. A root architect's start
// needs the lock of admission, which a child's request does not take, so a promotion that commits between the two must
// leave that start to the next request. A root owes its architect a start only while it holds a slot (workflow
// architectWeighed). A child that carries its run keeps the slot of its finished tree (the carry path of readmit). A
// child with no run to carry gives that slot back (giveBackFinishedTreeSlot), and the case gives the new root a new slot
// in the promotion's transaction.
func TestClaimTaskOfAChildArchitectWhoseIssueBecomesARootQueuesNoStart(t *testing.T) {
	for _, tc := range []struct {
		name      string
		at        phase.Phase
		givesBack bool
	}{
		{name: "a child that carries its run keeps its slot", at: phase.Implementing},
		{name: "a child with no run to carry gives back its slot and gets a new one", at: phase.Admitted, givesBack: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, architect, handlers := childArchitectOfAClosedRoot(t, tc.at)
			answered := make(chan *httptest.ResponseRecorder, 1)
			ask := applyFunc(func(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
				if tc.givesBack {
					records := record.NewStore()
					slots, err := records.Slots(ctx, tx)
					if err != nil {
						return intake.Result{}, err
					}
					if slices.ContainsFunc(slots, func(slot record.Slot) bool { return slot.Issue == architect.issue }) {
						return intake.Result{}, errors.New("the promoted root still holds its closed tree's slot")
					}
					if err := records.PutSlot(ctx, tx, record.Slot{Issue: architect.issue, Index: 1, AdmittedAt: time.Now()}); err != nil {
						return intake.Result{}, err
					}
				}
				go func() {
					answered <- h.requestUnsettled(http.MethodPost, "/legion/v1/claims/task",
						map[string]string{"claimToken": string(architect.token), "sessionId": architect.session, "secret": architect.secret}, nil)
				}()
				testwait.Eventually(t, "the request to wait for the promotion, or to end", func() bool {
					return len(answered) == 1 || h.store.Pool().FactGateWaiting() == 1
				})
				return intake.Result{}, nil
			})
			if result, err := intake.ApplyFact(t.Context(), h.store.Pool(), "dispatch", "todo-of-the-child", intake.DispatchIssue{Key: promotedChild,
				ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "todo", Title: "the child", Parent: formerRootOfTheChild, Rank: "B",
				HandedOver: true, PersonActor: "smoke", StatusChanged: true}, append(handlers, ask)...); err != nil || result.Refusal != nil {
				t.Fatalf("move LEGION-208 to todo = %+v, %v; want it taken", result.Refusal, err)
			}
			got := testwait.Receive(t, "the request to end after the promotion", answered)
			if got.Code != http.StatusOK {
				t.Fatalf("the request was answered %d %s, want 200", got.Code, strings.TrimSpace(got.Body.String()))
			}
			var oldReply taskAnswer
			decodeInto(t, got, &oldReply)
			if oldReply != (taskAnswer{}) {
				t.Fatalf("the promoted child's old request was answered %+v, want no task and no delivery", oldReply)
			}
			entry, slots := architectEntryAndSlots(t, h)
			if promoted, held := recordedChild(t, h, promotedChild), architect.claimNow(t); promoted.Tree != promotedChild || promoted.Generation != 2 || slots != 1 || held.State != supervise.StateReady {
				t.Fatalf("after promotion LEGION-208 is in tree %s at generation %d with %d slots and its architect %s, want its own root at generation 2 with a slot and a ready architect",
					promoted.Tree, promoted.Generation, slots, held.State)
			}
			if starts := owedEntryStarts(t, h, claim.RoleArchitect); starts != 0 || entry != 0 {
				t.Fatalf("the request that read LEGION-208 as a child left %d architect starts queued and the row at entry %d, want none: it did not take the lock of admission", starts, entry)
			}

			if got := architect.task(t); got != (taskAnswer{}) {
				t.Fatalf("the new root's architect was answered %+v, want no task: its first entry's start comes as a delivery", got)
			}
			if starts := owedEntryStarts(t, h, claim.RoleArchitect); starts != 1 {
				t.Fatalf("the next request left %d architect starts queued, want one", starts)
			}
			raised, _ := architectEntryAndSlots(t, h)
			if _, start := queuedStart(t, h, promotedChild, claim.RoleArchitect); raised == 0 || start.Entry != raised || start.Generation != 2 {
				t.Fatalf("the next request raised the row to entry %d and queued %+v, want the row's first entry and that entry's start at generation 2", raised, start)
			}
		})
	}
}

func promotedChildSlot(t *testing.T, h *harness, issue string) record.Slot {
	t.Helper()
	slot := record.Slot{Issue: issue}
	if err := h.store.Pool().QueryRow(t.Context(), `select index, admitted_at from slots where issue = $1`, issue).Scan(&slot.Index, &slot.AdmittedAt); err != nil {
		t.Fatalf("read the admission slot of %s: %v", issue, err)
	}
	return slot
}

func applyChildArchitectFact(t *testing.T, h *harness, id string, fact intake.Fact, handlers ...intake.Handler) {
	t.Helper()
	if result, err := intake.ApplyFact(t.Context(), h.store.Pool(), "dispatch", id, fact, handlers...); err != nil || result.Refusal != nil {
		t.Fatalf("apply %s = %+v, %v; want it taken", id, result.Refusal, err)
	}
}

func childArchitectInRunningTree(t *testing.T, configure ...func(*Options)) (*harness, liveClaim, *admit.Admission, []intake.Handler) {
	t.Helper()
	h, engine, _ := newWorkflowHarnessWith(t, workflow.Config{Project: testDispatchProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, func(options *Options) {
		for _, apply := range configure {
			apply(options)
		}
	})
	records, root := record.NewStore(), formerRootOfTheChild
	admission := admit.New(records, engine, 2, testDispatchProject, slog.New(slog.NewTextHandler(io.Discard, nil)))
	handlers := admit.Handlers(records, testDispatchProject, engine, admission)
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.PutRankState(ctx, tx, testDispatchProject,
			record.RankState{Unread: &record.RankUnread{Reason: record.RankReasonNoRoute, Since: time.Now()}})
	}); err != nil {
		t.Fatalf("record that Dispatch has no rank route: %v", err)
	}
	applyChildArchitectFact(t, h, "todo-of-former-root", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets",
		Seq: 3, Type: "issue.updated", Status: "todo", Title: root, Rank: "A", HandedOver: true, PersonActor: "smoke", StatusChanged: true}, handlers...)
	applyChildArchitectFact(t, h, "admit-former-root", intake.ControllerTick{}, handlers...)
	promotedChildSlot(t, h, root)
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26",
			LatestVersion: 1, ApprovedVersion: new(1)})
	}); err != nil {
		t.Fatalf("record the approved gate of %s: %v", root, err)
	}
	h.recordIssue(record.Issue{Key: promotedChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root,
		Project: testDispatchProject, Title: "the child", Phase: phase.Admitted, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "B", HandedOver: true, LastDispatchSeq: 4})
	applyChildArchitectFact(t, h, "admit-child-in-former-tree", intake.ControllerTick{}, handlers...)
	architect := readyClaimIn(t, h, root, promotedChild, claim.RoleArchitect)
	child := recordedChild(t, h, promotedChild)
	entry, slots := architectEntryAndSlots(t, h)
	if starts := owedEntryStarts(t, h, claim.RoleArchitect); child.Tree != root || child.Phase != phase.Admitted || slots != 1 || entry != 0 || starts != 0 {
		t.Fatalf("after admission %s is in tree %s at phase %s with %d slots, entry %d and %d architect starts; want %s at admitted with one slot, no entry and no start",
			child.Key, child.Tree, child.Phase, slots, entry, starts, root)
	}
	return h, architect, admission, handlers
}

type pauseChildPositionKey struct{}

type pausedChildPosition struct {
	record.Store
	read   chan<- record.Issue
	resume <-chan struct{}
}

func (p *pausedChildPosition) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	issue, err := p.Store.Issue(ctx, tx, key)
	if err != nil || issue == nil || key != promotedChild || ctx.Value(pauseChildPositionKey{}) != p {
		return issue, err
	}
	select {
	case <-p.resume:
		return issue, nil
	default:
	}
	select {
	case p.read <- *issue:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case <-p.resume:
		return issue, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// The task request decides whether it can queue an architect's start using its position read.
// If the child becomes a root after that read, only a fresh request can take the admission lock and queue the start.
func TestClaimTaskOfAChildArchitectInALiveTreeWhoseIssueBecomesARootQueuesNoStart(t *testing.T) {
	read, resume := make(chan record.Issue), make(chan struct{})
	pause := &pausedChildPosition{read: read, resume: resume}
	h, architect, admission, handlers := childArchitectInRunningTree(t, func(options *Options) {
		pause.Store = options.Record
		options.Record = pause
	})
	original := promotedChildSlot(t, h, promotedChild)
	admission.UseTaskAdmission(func(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
		t.Fatalf("unexpected Dispatch admission read of %s during the move", issue)
		return dispatch.WorkflowSnapshot{}, nil
	}, func(string) {})
	body, err := json.Marshal(ClaimTaskRequest{ClaimToken: architect.token, SessionID: architect.session, Secret: architect.secret})
	if err != nil {
		t.Fatalf("encode the architect's task request: %v", err)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	requestCtx := context.WithValue(ctx, pauseChildPositionKey{}, pause)
	req := httptest.NewRequestWithContext(requestCtx, http.MethodPost, "/legion/v1/claims/task", bytes.NewReader(body))
	got, answered := httptest.NewRecorder(), make(chan struct{})
	go func() {
		defer close(answered)
		h.handler.ServeHTTP(got, req)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the architect's request to exit", answered)
	}()
	select {
	case seen := <-read:
		if seen.Tree != formerRootOfTheChild || seen.Generation != 1 {
			t.Fatalf("the request read %s in tree %s at generation %d, want the former tree %s at generation 1",
				seen.Key, seen.Tree, seen.Generation, formerRootOfTheChild)
		}
	case <-answered:
		t.Fatalf("the request answered before reading the child's position: %d %s", got.Code, strings.TrimSpace(got.Body.String()))
	case <-ctx.Done():
		t.Fatalf("wait for the request to read the child's position: %v", ctx.Err())
	}
	applyChildArchitectFact(t, h, "detach-child-from-running-tree", intake.DispatchIssue{Key: promotedChild,
		ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "in_progress", Title: "the child", Rank: "B",
		HandedOver: true, ParentKnown: true, AncestorsKnown: true, PersonActor: "smoke"}, handlers...)
	if promoted := recordedChild(t, h, promotedChild); promoted.Tree != promotedChild || promoted.Generation != 2 {
		t.Fatalf("before releasing the old read %s is in tree %s at generation %d, want the committed root at generation 2",
			promoted.Key, promoted.Tree, promoted.Generation)
	}
	select {
	case <-answered:
		t.Fatalf("the request answered before release after the detach: %d %s", got.Code, strings.TrimSpace(got.Body.String()))
	default:
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("the request expired before release after the detach: %v", err)
	}
	close(resume)
	testwait.Receive(t, "the request to end after the promotion", answered)
	if got.Code != http.StatusOK {
		t.Fatalf("the request was answered %d %s, want 200", got.Code, strings.TrimSpace(got.Body.String()))
	}
	var answer taskAnswer
	decodeInto(t, got, &answer)
	if answer != (taskAnswer{}) {
		t.Fatalf("the request that read the child was answered %+v, want no task", answer)
	}
	entry, slots := architectEntryAndSlots(t, h)
	if promoted, held := recordedChild(t, h, promotedChild), architect.claimNow(t); promoted.Tree != promotedChild || promoted.Generation != 2 || promoted.Parent != nil || slots != 1 || held.State != supervise.StateReady {
		t.Fatalf("after the detach %s is in tree %s at generation %d with parent %v, %d slots and its architect %s; want its own root at generation 2 with no parent, one slot and a ready architect",
			promoted.Key, promoted.Tree, promoted.Generation, promoted.Parent, slots, held.State)
	}
	if kept := promotedChildSlot(t, h, promotedChild); kept.Index != original.Index || !kept.AdmittedAt.Equal(original.AdmittedAt) {
		t.Fatalf("the new root holds slot %+v, want the child's original slot %+v", kept, original)
	}
	if starts := owedEntryStarts(t, h, claim.RoleArchitect); starts != 0 || entry != 0 {
		t.Fatalf("the request that read LEGION-208 as a child left %d architect starts queued and the row at entry %d, want none: it did not take the lock of admission", starts, entry)
	}

	if got := architect.task(t); got != (taskAnswer{}) {
		t.Fatalf("the new root's architect was answered %+v, want no task: its first entry's start comes as a delivery", got)
	}
	if starts := owedEntryStarts(t, h, claim.RoleArchitect); starts != 1 {
		t.Fatalf("the next request left %d architect starts queued, want one", starts)
	}
	raised, _ := architectEntryAndSlots(t, h)
	if _, start := queuedStart(t, h, promotedChild, claim.RoleArchitect); raised == 0 || start.Entry != raised || start.Generation != 2 || start.Tree != promotedChild {
		t.Fatalf("the next request raised the row to entry %d and queued %+v, want the new root's first entry and its start at generation 2", raised, start)
	}
}

func TestClaimTaskOfAChildArchitectFromAFinishedTreeWaitsForAdmission(t *testing.T) {
	h, architect, _, handlers := childArchitectInRunningTree(t)
	original := promotedChildSlot(t, h, promotedChild)
	applyChildArchitectFact(t, h, "close-of-former-root", intake.DispatchIssue{Key: formerRootOfTheChild, ResolvedRepo: "acme/widgets",
		Seq: 5, Type: "issue.closed", Status: record.DoneStatus, Title: formerRootOfTheChild, Rank: "A", HandedOver: true, PersonActor: "smoke", StatusChanged: true}, handlers...)
	if root, child := recordedChild(t, h, formerRootOfTheChild), recordedChild(t, h, promotedChild); !root.Lingers() || child.Tree != root.Key {
		t.Fatalf("after its close %s lingers %t and %s is in %s, want the child still in the lingering tree", root.Key, root.Lingers(), child.Key, child.Tree)
	}
	if kept := promotedChildSlot(t, h, promotedChild); kept.Index != original.Index || !kept.AdmittedAt.Equal(original.AdmittedAt) {
		t.Fatalf("after the close %s holds slot %+v, want its original slot %+v until it moves", promotedChild, kept, original)
	}

	applyChildArchitectFact(t, h, "todo-of-child-of-finished-tree", intake.DispatchIssue{Key: promotedChild, ResolvedRepo: "acme/widgets",
		Seq: 6, Type: "issue.updated", Status: "todo", Title: "the child", Parent: formerRootOfTheChild, Rank: "B",
		HandedOver: true, PersonActor: "smoke", StatusChanged: true}, handlers...)
	if promoted, held := recordedChild(t, h, promotedChild), architect.claimNow(t); promoted.Tree != promotedChild || promoted.Generation != 2 || promoted.Status != "todo" || held.State != supervise.StateReady {
		t.Fatalf("after its todo %s is in tree %s at generation %d with status %s and its architect %s; want its own root waiting at generation 2 with a ready architect",
			promoted.Key, promoted.Tree, promoted.Generation, promoted.Status, held.State)
	}
	entry, slots := architectEntryAndSlots(t, h)
	if starts := owedEntryStarts(t, h, claim.RoleArchitect); slots != 0 || entry != 0 || starts != 0 {
		t.Fatalf("after leaving the finished tree %s has %d slots, architect entry %d and %d queued starts, want none", promotedChild, slots, entry, starts)
	}
	if got := architect.task(t); got != (taskAnswer{}) {
		t.Fatalf("the architect waiting for admission was answered %+v, want no task", got)
	}
	entry, slots = architectEntryAndSlots(t, h)
	if starts := owedEntryStarts(t, h, claim.RoleArchitect); slots != 0 || entry != 0 || starts != 0 {
		t.Fatalf("before admission %s has %d slots, architect entry %d and %d queued starts, want none", promotedChild, slots, entry, starts)
	}

	applyChildArchitectFact(t, h, "admit-child-as-root", intake.ControllerTick{}, handlers...)
	entry, slots = architectEntryAndSlots(t, h)
	if starts := owedEntryStarts(t, h, claim.RoleArchitect); slots != 1 || entry == 0 || starts != 1 {
		t.Fatalf("after admission %s has %d slots, architect entry %d and %d queued starts, want a slot, an entry and one start", promotedChild, slots, entry, starts)
	}
	if _, start := queuedStart(t, h, promotedChild, claim.RoleArchitect); start.Entry != entry || start.Generation != 2 || start.Tree != promotedChild {
		t.Fatalf("admission queued %+v, want the new root's entry %d at generation 2", start, entry)
	}
}
