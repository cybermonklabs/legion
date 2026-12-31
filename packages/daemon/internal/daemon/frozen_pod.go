package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	frozenPodHeldSource  = "frozen-pod-held"
	frozenPodAgainSource = "frozen-pod-again"

	frozenAgainHold = "its pod stopped answering twice within 6 hours, so a person has to start it"
)

type frozenPods struct {
	mu         sync.Mutex
	busy       map[string]bool
	life       context.Context
	log        *slog.Logger
	replacer   runtime.FrozenPodReplacer
	supervisor *supervisor
	workflow   *workflowRuntime
	alerts     *fleetalert.Writer
}

func (f *frozenPods) bind(s *supervision, replacer runtime.FrozenPodReplacer, workflow *workflowRuntime) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.life, f.log, f.replacer, f.supervisor, f.workflow, f.alerts = s.supervisor.ctx, s.log, replacer, s.supervisor, workflow, s.alerts
	f.busy = map[string]bool{}
}

func (f *frozenPods) once(key, what string, apply func(context.Context) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.busy == nil || f.busy[key] {
		return
	}
	f.busy[key] = true
	go func() {
		retryUntilApplied(f.life, f.log, alertRetryFirst, alertRetryMost, what, apply)
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.busy, key)
	}()
}

func (f *frozenPods) seen(observation runtime.Observation) {
	issue, ofIssue := observation.Locator.Claim.IssueKey()
	if f == nil || !observation.Frozen || !ofIssue {
		return
	}
	pod := observation.Locator.Sandbox.PodUID
	f.once("replace/"+pod, "replace a frozen pod", func(ctx context.Context) error {
		again, err := f.replacer.ReplaceFrozenPod(ctx, issue, pod)
		if err == nil && again != nil {
			f.holds(issue, *again)
		}
		return err
	})
}

func (f *frozenPods) holds(issue string, holds runtime.FrozenPodHolds) {
	if holds.Again {
		f.once("again/"+holds.PodUID, "hold the agents of an issue whose pod froze twice", func(ctx context.Context) error {
			return f.holdForAPerson(ctx, issue, holds)
		})
		return
	}
	f.once("held/"+holds.PodUID, "tell of a frozen pod that holds its issue back", func(ctx context.Context) error {
		return f.tell(ctx, issue, frozenPodHeldSource, holds, frozenPodHeldNotice(issue, holds))
	})
}

func (f *frozenPods) holdForAPerson(ctx context.Context, issue string, holds runtime.FrozenPodHolds) error {
	told, err := f.told(ctx, frozenPodAgainSource, holds.PodUID)
	if err != nil {
		return err
	}
	if !told {
		held, err := f.stopAgents(ctx, issue, holds.PodUID)
		if err != nil {
			return err
		}
		if err := f.tell(ctx, issue, frozenPodAgainSource, holds, frozenPodAgainNotice(issue, holds, held)); err != nil {
			return err
		}
	}
	return f.replacer.FrozenAgainSettled(ctx, issue, holds.PodUID)
}

func (f *frozenPods) stopAgents(ctx context.Context, issue, podUID string) ([]claim.Token, error) {
	claims, err := f.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		return nil, fmt.Errorf("read the claims of %s: %w", issue, err)
	}
	var held []claim.Token
	for _, c := range claims {
		if !supervise.HoldsRole(c.State) || c.Unstarted() || runsInAnotherPod(c, podUID) {
			continue
		}
		if !c.HeldForAPerson() {
			m, release, found, err := f.supervisor.MachineOf(ctx, c.Token)
			if err != nil {
				return nil, fmt.Errorf("take the machine of %s: %w", c.Token, err)
			}
			if !found {
				continue
			}
			err = m.Handle(pg.Worker(ctx, pg.ClassSupervise), supervise.RequestStop{Claim: c.Token, By: supervise.AskedByDaemon, Hold: frozenAgainHold})
			release()
			if errors.As(err, new(*supervise.RefusedError)) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("stop %s: %w", c.Token, err)
			}
		}
		held = append(held, c.Token)
	}
	return held, nil
}

func runsInAnotherPod(c supervise.Claim, podUID string) bool {
	return c.Locator != nil && c.Locator.Sandbox != nil && c.Locator.Sandbox.PodUID != podUID
}

func (f *frozenPods) told(ctx context.Context, source, event string) (told bool, err error) {
	if f.workflow == nil {
		return false, nil
	}
	err = store.Transact(ctx, f.workflow.pool, func(ctx context.Context, tx pgx.Tx) error {
		told, err = f.workflow.records.Processed(ctx, tx, source, event)
		return err
	})
	return told, err
}

func (f *frozenPods) tell(ctx context.Context, issue, source string, holds runtime.FrozenPodHolds, text string) error {
	if f.workflow == nil {
		f.log.Warn("a frozen pod holds the agents of its issue back", "issue", issue, "pod", holds.PodUID, "node", holds.Node, "again", holds.Again)
		return nil
	}
	r := f.workflow.outboxWake.Load()
	if r == nil {
		return errors.New("the outbox is not attached yet")
	}
	var row record.OutboxRow
	if err := store.Transact(ctx, f.workflow.pool, func(ctx context.Context, tx pgx.Tx) error {
		row = record.OutboxRow{}
		fresh, err := f.workflow.records.MarkProcessed(ctx, tx, source, holds.PodUID)
		if err != nil || !fresh {
			return err
		}
		reader, own, err := r.readerOfFrozenPod(ctx, tx, issue, holds.PodUID)
		if err != nil {
			return err
		}
		to, payload := issue, record.OutboxPayload(record.MessagePost{Body: text})
		if reader != "" {
			to, payload = reader, record.Notice{Kind: record.MessageRefusedNotice, Role: claim.RoleArchitect, Reason: text}
		} else if f.alerts != nil && own != "" {
			f.alerts.Open(fleetalert.ClaimRelaunchRefused, string(own), "issue", issue, "pod", holds.PodUID, "node", holds.Node)
		}
		if row, err = record.NewOutboxRow(to, payload, f.workflow.clockNow().UTC()); err != nil {
			return err
		}
		return f.workflow.records.Enqueue(ctx, tx, row)
	}); err != nil {
		return fmt.Errorf("keep the notice of the frozen pod of %s: %w", issue, err)
	}
	if row.Issue != "" {
		f.workflow.wakeOutbox(row.Issue, row.Kind)
	}
	return nil
}

func (r *outbox) readerOfFrozenPod(ctx context.Context, tx pgx.Tx, key, podUID string) (reader string, own claim.Token, err error) {
	issue, route, err := r.readNoticeRoute(ctx, tx, key, map[string]noticeRoute{})
	if errors.Is(err, errNoticeUnroutable) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	if own, err = claim.NewToken(route.project, key, claim.RoleArchitect); err != nil {
		return "", "", err
	}
	var failed error
	answers := func(token claim.Token) bool {
		held, err := r.heldClaim(ctx, tx, token)
		failed = errors.Join(failed, err)
		return supervise.SaidReady(held.State) && !held.Stopping &&
			(held.Locator == nil || held.Locator.Sandbox == nil || held.Locator.Sandbox.PodUID != podUID)
	}
	to := record.OwningIssue(route.project, route.issues, issue, false, answers)
	architect, err := claim.NewToken(route.project, to, claim.RoleArchitect)
	if err != nil || !answers(architect) {
		to = ""
	}
	return to, own, errors.Join(err, failed)
}

func frozenPodHeldNotice(issue string, holds runtime.FrozenPodHolds) string {
	takeOff := fmt.Sprintf("take the mark off, and the new pod starts by itself:\n\n```\nkubectl annotate sandboxes.agents.x-k8s.io -n %s %s %s-\n```", holds.Namespace, holds.Sandbox, holds.Mark)
	kept := fmt.Sprintf("No agent of %s starts until then, because the old pod could still work on the same files. The agents keep their tasks and their conversations.", issue)
	if holds.Gone {
		return fmt.Sprintf("The pod of %[1]s stopped answering, and the daemon asked for its end. The pod (UID %[2]s) is gone, but nothing proves that its processes ended. %[3]s\n\n"+
			"What to do: make sure that the node %[4]s is gone. Then %[5]s", issue, holds.PodUID, kept, holds.Node, takeOff)
	}
	return fmt.Sprintf("The pod of %[1]s stopped answering, and the daemon asked for its end. The pod (UID %[2]s) is still there. %[3]s\n\n"+
		"What to do: retire the node %[4]s, where the pod runs. When Kubernetes confirms the end of the pod, the new pod starts by itself, and nothing else is needed.\n\n"+
		"If the pod is gone and the new pod still does not start, make sure that the node %[4]s is gone. Then %[5]s", issue, holds.PodUID, kept, holds.Node, takeOff)
}

func frozenPodAgainNotice(issue string, holds runtime.FrozenPodHolds, held []claim.Token) string {
	starts := make([]string, len(held))
	for i, token := range held {
		starts[i] = "legion claims retry --claim " + string(token)
	}
	return fmt.Sprintf("The pod of %[1]s stopped answering for the second time within 6 hours. The daemon ended it (UID %[2]s, node %[3]s). "+
		"It does not start the agents of %[1]s again by itself, and a message, a new task, an event of the issue or a command of the controller does not start them either. The agents keep their tasks and their conversations.\n\n"+
		"What to do: a person has to look at why the pods of this issue stop answering. After that, start each agent:\n\n```\n%[4]s\n```",
		issue, holds.PodUID, holds.Node, strings.Join(starts, "\n"))
}
