package api

import (
	"context"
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
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

const closedRootOfTheChild = "LEGION-200"

func architectEntryAndSlots(t *testing.T, h *harness) (entry int64, slots int) {
	t.Helper()
	if err := h.store.Pool().QueryRow(t.Context(), `select
		(select coalesce(max(entry), 0) from phases where issue = 'LEGION-208' and role = 'architect'),
		(select count(*) from slots where issue = 'LEGION-208')`).Scan(&entry, &slots); err != nil {
		t.Fatalf("read the architect's entry and the slot of LEGION-208: %v", err)
	}
	return entry, slots
}

func childArchitectOfAClosedRoot(t *testing.T, at phase.Phase) (*harness, liveClaim, []intake.Handler) {
	t.Helper()
	h, engine, _ := newWorkflowHarness(t, workflow.Config{Project: testDispatchProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour})
	records, root, approved := record.NewStore(), closedRootOfTheChild, 1
	admission := admit.New(records, engine, 2, testDispatchProject, slog.New(slog.NewTextHandler(io.Discard, nil)))
	handlers := admit.Handlers(records, testDispatchProject, engine, admission)
	h.recordIssue(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: testDispatchProject, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "A", HandedOver: true, LastDispatchSeq: 3})
	h.recordIssue(record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Parent: &root,
		Project: testDispatchProject, Title: "the child", Phase: at, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "B", HandedOver: true, LastDispatchSeq: 4})
	admitted := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: root, Index: 0, AdmittedAt: admitted}); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: "LEGION-208", Index: 1, AdmittedAt: admitted}); err != nil {
			return err
		}
		return records.PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26", LatestVersion: 1, ApprovedVersion: &approved})
	}); err != nil {
		t.Fatalf("seed the slots and the gate of %s: %v", root, err)
	}
	token, boot := h.launchIn(root, "LEGION-208", claim.RoleArchitect)
	session := "ses_architect_LEGION-208"
	architect := liveClaim{h: h, token: token, session: session, secret: h.registered(boot, session).Secret, tree: root, issue: "LEGION-208"}
	machine := machineOf(t, architect)
	if err := machine.Handle(t.Context(), supervise.RequestReady{Claim: token, Generation: machine.Claim().Generation, Session: session}); err != nil {
		t.Fatalf("ready %s: %v", token, err)
	}
	if result, err := intake.ApplyFact(t.Context(), h.store.Pool(), "dispatch", "close-of-the-root", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets",
		Seq: 5, Type: "issue.closed", Status: record.DoneStatus, Title: root, Rank: "A", HandedOver: true, PersonActor: "smoke", StatusChanged: true}, handlers...); err != nil || result.Refusal != nil {
		t.Fatalf("close %s = %+v, %v; want it taken", root, result.Refusal, err)
	}
	child := recordedChild(t, h, "LEGION-208")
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
			if result, err := intake.ApplyFact(t.Context(), h.store.Pool(), "dispatch", "todo-of-the-child", intake.DispatchIssue{Key: "LEGION-208",
				ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "todo", Title: "the child", Parent: closedRootOfTheChild, Rank: "B",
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
			if promoted, held := recordedChild(t, h, "LEGION-208"), architect.claimNow(t); promoted.Tree != "LEGION-208" || promoted.Generation != 2 || slots != 1 || held.State != supervise.StateReady {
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
			if _, start := queuedStart(t, h, "LEGION-208", claim.RoleArchitect); raised == 0 || start.Entry != raised || start.Generation != 2 {
				t.Fatalf("the next request raised the row to entry %d and queued %+v, want the row's first entry and that entry's start at generation 2", raised, start)
			}
		})
	}
}
