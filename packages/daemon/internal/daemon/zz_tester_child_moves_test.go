package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const testerChild = "INFRA-13"

type testerMoves struct {
	*publishedCatchUp
	newTree []string // what the architect of the child's new tree read
}

func newTesterMoves(t *testing.T) *testerMoves {
	t.Helper()
	parent := "INFRA-12"
	c := &testerMoves{publishedCatchUp: &publishedCatchUp{storedNoticeRig: newStoredNoticeRig(t), answer: record.ParkedDecision{Issue: testerChild,
		Ref: "dispatch://INFRA-13/ask/ask-2", Decision: record.DecisionAskAnswered, Actor: "user:alice", At: time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)}}}
	c.root(phase.Implementing, "in_progress")
	putOutboxIssue(t, c.pool, c.runner.records, record.Issue{Key: testerChild, Parent: &parent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: storedNoticeProject, Tree: parent, Title: "Child", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	c.gates(record.DesignStepSpec)
	c.write("keep the child's decision and queue the catch-up that names it", func(ctx context.Context, tx pgx.Tx) error {
		if err := c.runner.records.AddParkedDecision(ctx, tx, c.answer); err != nil {
			return err
		}
		return c.runner.engine.CatchUpTheTreesOwed(ctx, tx, []string{parent}, c.clock)
	})
	c.queuedOne()
	c.run(c.connect(), c.handler())
	return c
}

func (c *testerMoves) moves() {
	c.t.Helper()
	c.write("move the child to a tree of its own", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "update issues set tree = key, parent = null where key = $1", testerChild)
		return err
	})
}

func (c *testerMoves) newTreeQueues() {
	c.t.Helper()
	c.write("queue the new tree's catch-up", func(ctx context.Context, tx pgx.Tx) error {
		return c.runner.engine.CatchUpTheTreesOwed(ctx, tx, []string{testerChild}, c.clock)
	})
	if rows := catchUpRows(c.t, c.pool, testerChild); len(rows) != 1 {
		c.t.Fatalf("PREMISE: the new tree has %d catch-ups queued, want one that names the child's decision", len(rows))
	}
}

// newTreeReads sends every catch-up of the new tree, and its architect reads each. What is given happens while the
// first of them waits for its answer.
func (c *testerMoves) newTreeReads(during ...func()) {
	c.t.Helper()
	before := c.runner.notices
	defer func() { c.runner.notices = before }()
	c.runner.notices = &answeredSend{answer: func(sent outboxPublish) (notify.Published, error) {
		text, err := json.Marshal(sent.payload)
		if err != nil {
			c.t.Fatal(err)
		}
		if strings.Contains(string(text), c.answer.Ref) {
			c.newTree = append(c.newTree, sent.key)
		}
		steps := during
		during = nil
		for _, step := range steps {
			step()
		}
		return notify.Published{}, nil
	}}
	c.runner.owedDelivered, c.runner.corePoint, c.runner.coreNow = tellCoreNothing, refuseCorePoint, c.runner.now
	for range catchUpRows(c.t, c.pool, testerChild) {
		row, notice := leaseCatchUp(c.t, c.pool, c.runner.records, testerChild, c.clock)
		if err := c.runner.notice(c.t.Context(), row, notice); err != nil {
			c.t.Fatalf("send the new tree's catch-up: %v", err)
		}
		if _, err := c.pool.Exec(c.t.Context(), "delete from outbox where id = $1", row.ID); err != nil {
			c.t.Fatal(err)
		}
	}
}

// toldOnce lets the new tree read all that it is owed, and wants the decision told to it once in all.
func (c *testerMoves) toldOnce() {
	c.t.Helper()
	c.newTreeReads()
	if owed := keptDecisions(c.t, c.pool, c.runner.records, testerChild); len(owed) != 0 {
		c.t.Errorf("STILL OWED: the new tree is owed %+v after its architect read all its catch-ups; its next start tells it again", owed)
		c.write("queue what is still owed", func(ctx context.Context, tx pgx.Tx) error {
			return c.runner.engine.CatchUpTheTreesOwed(ctx, tx, []string{testerChild}, c.clock)
		})
		c.newTreeReads()
	}
	if len(c.newTree) != 1 {
		c.t.Errorf("TOLD %d TIMES: the new tree's architect read the decision in %v, want once", len(c.newTree), c.newTree)
	}
}

func TestTesterAChildMovesWhileItsOldTreesCatchUpIsOnItsWay(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{listenerwire.ReasonExpired, listenerwire.ReasonRecipientRefused} {
		for name, drive := range map[string]func(c *testerMoves, reason string){
			"control: no notice comes": func(c *testerMoves, _ string) {
				c.sends(notify.Published{}, nil, c.moves, c.newTreeQueues)
			},
			"told and not settled, the new tree's catch-up queued, then the notice": func(c *testerMoves, reason string) {
				c.told()
				c.moves()
				c.newTreeQueues()
				c.ends(reason)
				c.settled()
			},
			"moved during the send, the new tree's catch-up queued, then the notice": func(c *testerMoves, reason string) {
				c.sends(notify.Published{}, nil, c.moves, c.newTreeQueues)
				c.ends(reason)
			},
			"told and not settled, the notice while the new tree's catch-up is on its way": func(c *testerMoves, reason string) {
				c.told()
				c.moves()
				c.newTreeQueues()
				c.newTreeReads(func() { c.ends(reason) })
				c.settled()
			},
			"moved during the send, the notice while the new tree's catch-up is on its way": func(c *testerMoves, reason string) {
				c.sends(notify.Published{}, nil, c.moves, c.newTreeQueues)
				c.newTreeReads(func() { c.ends(reason) })
			},
			"told and not settled, the new tree told, then the notice and the settlement": func(c *testerMoves, reason string) {
				c.told()
				c.moves()
				c.newTreeQueues()
				c.newTreeReads()
				c.ends(reason)
				c.settled()
			},
			"control: told and not settled, not moved, then the notice": func(c *testerMoves, reason string) {
				c.told()
				c.ends(reason)
				c.settled()
				c.moves()
				c.newTreeQueues()
			},
			"moved during the send, the new tree told, then the notice": func(c *testerMoves, reason string) {
				c.sends(notify.Published{}, nil, c.moves, c.newTreeQueues, func() { c.newTreeReads() })
				c.ends(reason)
			},
			"moved during the send, the new tree told after the answer, then the notice": func(c *testerMoves, reason string) {
				c.sends(notify.Published{}, nil, c.moves, c.newTreeQueues)
				c.newTreeReads()
				c.ends(reason)
			},
			"control: moved after the settlement, then the notice": func(c *testerMoves, reason string) {
				c.sends(notify.Published{}, nil)
				c.moves()
				c.ends(reason)
				if reason == listenerwire.ReasonRecipientRefused {
					c.newTreeQueues()
				}
			},
		} {
			t.Run(reason+", "+name, func(t *testing.T) {
				t.Parallel()
				c := newTesterMoves(t)
				drive(c, reason)
				c.toldOnce()
			})
		}
	}
}
