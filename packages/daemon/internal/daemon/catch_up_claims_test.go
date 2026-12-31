package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// A told catch-up of the same root keeps its row, so no later one takes what it claims: the told case
// with a start seeds the start's hold, and shows the handlers alone.
func TestAnUnreadCatchUpLeavesWhatAnotherRowOrAStartHolds(t *testing.T) {
	t.Parallel()
	later := func(c *publishedCatchUp) (int64, record.DeliveryHold) { return c.next().row.ID, record.DeliveryHold{} }
	start := func(c *publishedCatchUp) (int64, record.DeliveryHold) { return 0, c.startHolds() }
	for name, before := range map[string]func(*publishedCatchUp) (int64, record.DeliveryHold){
		"its answer was lost, then a later catch-up holds what it named": func(c *publishedCatchUp) (int64, record.DeliveryHold) {
			c.losesTheAnswer()
			return later(c)
		},
		"its answer was lost, then a start holds what it named": func(c *publishedCatchUp) (int64, record.DeliveryHold) {
			c.losesTheAnswer()
			return start(c)
		},
		"seeded: it was told, and a start holds what it named": func(c *publishedCatchUp) (int64, record.DeliveryHold) {
			c.losesTheAnswer()
			c.told()
			return start(c)
		},
	} {
		for end, unread := range map[string]func(*publishedCatchUp){
			"the stored notice that it expired":            func(c *publishedCatchUp) { c.ends(listenerwire.ReasonExpired) },
			"the stored notice that its reader refused it": func(c *publishedCatchUp) { c.ends(listenerwire.ReasonRecipientRefused) },
			"the handler of an answer that ends it": func(c *publishedCatchUp) {
				tree := treeSnapshot{}
				tree.root.Key = "INFRA-12"
				if err := c.runner.noticeUnread(c.t.Context(), c.row, c.notice, tree, storedArchitect(c.t, "INFRA-12"), "ended"); err != nil {
					c.t.Fatalf("end the catch-up by the answer to its next send: %v", err)
				}
			},
		} {
			t.Run(name+", then "+end, func(t *testing.T) {
				t.Parallel()
				c := newPublishedCatchUp(t)
				claimed, held := before(c)
				stands := func(when string) {
					t.Helper()
					c.holds(when, "INFRA-12", 2, claimed, held)
					want := keptApprovalRow{approved: c.approval.Approved, latest: c.approval.Latest, claimedBy: claimed,
						heldByClaim: held.Claim, heldByDelivery: held.Delivery}
					if approval, kept := readKeptApproval(t, c.pool, "INFRA-12"); !kept || approval != want {
						t.Fatalf("%s the approval owed is %+v (kept %t), want %+v", when, approval, kept, want)
					}
				}
				stands("UNKNOWN: before its end")
				unread(c)
				stands("after its end")
			})
		}
	}
}

// The catch-up of a root tells the decision on a child, and the daemon fails to forget that decision.
// The child then moves to a tree of its own, which owes the decision and names it to its architect.
func TestAToldDecisionThatMovedKeepsWhoHoldsItThere(t *testing.T) {
	t.Parallel()
	const child = "INFRA-13"
	for holder, take := range map[string]func(*publishedCatchUp) (int64, record.DeliveryHold){
		"the catch-up of its new tree": func(c *publishedCatchUp) (int64, record.DeliveryHold) {
			c.write("queue the catch-up of the child's own tree", func(ctx context.Context, tx pgx.Tx) error {
				return c.runner.engine.CatchUpTheTreesOwed(ctx, tx, []string{child}, c.clock)
			})
			rows := catchUpRows(c.t, c.pool, child)
			if len(rows) != 1 {
				c.t.Fatalf("UNKNOWN: the child's own tree has %d catch-ups queued, want one", len(rows))
			}
			return rows[0].ID, record.DeliveryHold{}
		},
		"the task of a start in its new tree": func(c *publishedCatchUp) (int64, record.DeliveryHold) {
			return 0, c.startHoldsInItsOwnTree(child)
		},
	} {
		for end, unread := range map[string]func(*publishedCatchUp){
			"the stored notice that it expired":            func(c *publishedCatchUp) { c.ends(listenerwire.ReasonExpired) },
			"the stored notice that its reader refused it": func(c *publishedCatchUp) { c.ends(listenerwire.ReasonRecipientRefused) },
			"the answer to its next send": func(c *publishedCatchUp) {
				c.sends(notify.Published{}, &notify.EndedError{Reason: listenerwire.ReasonExpired})
			},
		} {
			t.Run(holder+" holds it, then the first catch-up ends by "+end, func(t *testing.T) {
				t.Parallel()
				c := childsCatchUp(t, child)
				c.tellsAndFailsToForget()
				c.leaves(child)
				claimed, held := take(c)
				c.holds("UNKNOWN: before its end", child, 1, claimed, held)
				unread(c)
				c.holds("after its end", child, 1, claimed, held)
				rows := catchUpRows(t, c.pool, child)
				if claimed != 0 && (len(rows) != 1 || rows[0].ID != claimed) || claimed == 0 && len(rows) != 0 {
					t.Errorf("the child's own tree has %d catch-ups queued, want only the one that names the decision (row %d; 0 for none)", len(rows), claimed)
				}
			})
		}
	}
}

// What a catch-up named comes back once nobody read it only where the daemon forgot it for this catch-up,
// whatever tree a child is in by then.
func TestAnUnreadCatchUpGivesBackWhatWasForgottenForIt(t *testing.T) {
	t.Parallel()
	const child = "INFRA-13"
	for _, tc := range []struct {
		name       string
		onItsWay   func(*publishedCatchUp)
		afterwards func(*publishedCatchUp)
		comesBack  bool
	}{
		{"the child's new tree told its decision while the catch-up was on its way", func(c *publishedCatchUp) {
			c.leaves(child)
			c.tellsInItsOwnTree(child)
		}, func(*publishedCatchUp) {}, false},
		{"the child moved once the catch-up had told its decision", func(*publishedCatchUp) {}, func(c *publishedCatchUp) { c.leaves(child) }, true},
	} {
		for _, end := range []struct {
			name     string
			catchUps int
			unread   func(*publishedCatchUp)
		}{
			{"the stored notice that it expired", 1, func(c *publishedCatchUp) { c.finished(); c.ends(listenerwire.ReasonExpired) }},
			{"the stored notice that its reader refused it", 0, func(c *publishedCatchUp) { c.finished(); c.ends(listenerwire.ReasonRecipientRefused) }},
			{"the answer to its next send", 0, func(c *publishedCatchUp) {
				c.sends(notify.Published{}, &notify.EndedError{Reason: listenerwire.ReasonExpired})
			}},
		} {
			t.Run(tc.name+", then "+end.name, func(t *testing.T) {
				t.Parallel()
				roots := record.ParkedDecision{Issue: "INFRA-12", Ref: "dispatch://INFRA-12/ask/ask-1",
					Decision: record.DecisionAskAnswered, Actor: "user:alice", At: time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)}
				c := childsCatchUp(t, child, roots)
				c.sendsUnfinished(notify.Published{}, nil, func() { tc.onItsWay(c) })
				tc.afterwards(c)
				for _, tree := range []string{"INFRA-12", child} {
					if owed := keptDecisions(t, c.pool, c.runner.records, tree); len(owed) != 0 {
						t.Fatalf("UNKNOWN: %s owes %+v once each decision was told, want nothing", tree, owed)
					}
				}
				c.leaseEnds()
				end.unread(c)
				if owed := keptDecisions(t, c.pool, c.runner.records, "INFRA-12"); len(owed) != 1 || owed[0].Ref != roots.Ref {
					t.Errorf("the root owes %+v, want its own decision %s", owed, roots.Ref)
				}
				owed, queued := keptDecisions(t, c.pool, c.runner.records, child), catchUpRows(t, c.pool, child)
				if !tc.comesBack && (len(owed) != 0 || len(queued) != 0) {
					t.Errorf("the child's tree owes %+v and has %d catch-ups queued, want neither: its own catch-up told the decision", owed, len(queued))
				}
				if tc.comesBack && (len(owed) != 1 || owed[0].Ref != c.answer.Ref || len(queued) != end.catchUps) {
					t.Errorf("the child's tree owes %+v and has %d catch-ups queued, want %s and %d", owed, len(queued), c.answer.Ref, end.catchUps)
				}
			})
		}
	}
	request := func(c *publishedCatchUp) record.KeptDecisions {
		return record.KeptDecisions{Decisions: []record.DecisionMark{c.review.Mark()}}
	}
	for name, tc := range map[string]struct {
		beforeItsSettlement func(*publishedCatchUp)
		owed                func(c *publishedCatchUp, reason string)
	}{
		"another message told the request": {func(c *publishedCatchUp) { c.anotherMessageTells(request(c)) },
			func(c *publishedCatchUp, reason string) { c.owes(reason, c.approval, c.answer) }},
		"another message told the request, and a later request ended the approval that replaced it": {func(c *publishedCatchUp) {
			c.anotherMessageTells(request(c))
			c.approve(9)
			c.requestsChanges(10)
		}, func(c *publishedCatchUp, reason string) { c.owes(reason, record.KeptApproval{}, c.answer) }},
		"another message told all of it": {func(c *publishedCatchUp) { c.anotherMessageTells(*c.notice.CatchUp.Kept) },
			func(c *publishedCatchUp, _ string) { c.owesNothing() }},
	} {
		for _, reason := range keptUnreadReasons {
			t.Run(name+" before its settlement, then "+reason, func(t *testing.T) {
				t.Parallel()
				c := newPublishedCatchUp(t)
				c.told()
				tc.beforeItsSettlement(c)
				c.settled()
				c.ends(reason)
				tc.owed(c, reason)
				c.endsAgain(reason)
			})
		}
	}
}

func (c *publishedCatchUp) anotherMessageTells(kept record.KeptDecisions) {
	c.t.Helper()
	c.write("forget what another message told", func(ctx context.Context, tx pgx.Tx) error {
		_, err := c.runner.records.ForgetKeptDecisions(ctx, tx, "INFRA-12", kept, c.row.ID)
		return err
	})
}

func TestAnUnreadCatchUpGivesBackEverythingHoweverItWasSettled(t *testing.T) {
	t.Parallel()
	tells := func(c *publishedCatchUp) {
		c.sendsUnfinished(notify.Published{}, nil)
		c.leaseEnds()
	}
	for name, settle := range map[string]func(*publishedCatchUp){
		"its settlement ran twice": func(c *publishedCatchUp) { tells(c); tells(c) },
		"its forget failed":        (*publishedCatchUp).tellsAndFailsToForget,
	} {
		for _, reason := range []string{listenerwire.ReasonExpired, listenerwire.ReasonRecipientRefused} {
			t.Run(name+", then "+reason, func(t *testing.T) {
				t.Parallel()
				c := newPublishedCatchUp(t)
				settle(c)
				c.finished()
				c.ends(reason)
				c.owes(reason, c.approval, c.answer, c.review)
			})
		}
	}
}

// A daemon before this record told or settled the catch-up, so nothing says what was forgotten for it.
func TestACatchUpThatAnOlderDaemonSettledGivesBackAllItNamed(t *testing.T) {
	t.Parallel()
	for name, tells := range map[string]func(*publishedCatchUp){
		"an older daemon told it": (*publishedCatchUp).isToldByAnOlderDaemon,
		"this daemon told it, and a rollback came before the settlement": func(c *publishedCatchUp) {
			c.losesTheAnswer()
			c.told()
			c.rollsBackAndForward()
		},
	} {
		for end, unread := range map[string]func(*publishedCatchUp) (reason string){
			"the stored notice that it expired": func(c *publishedCatchUp) string {
				c.finished()
				c.ends(listenerwire.ReasonExpired)
				return listenerwire.ReasonExpired
			},
			"the stored notice that its reader refused it": func(c *publishedCatchUp) string {
				c.finished()
				c.ends(listenerwire.ReasonRecipientRefused)
				return listenerwire.ReasonRecipientRefused
			},
			"the stored notice, once this daemon had sent and settled it again": func(c *publishedCatchUp) string {
				c.sendsUnfinished(notify.Published{}, nil)
				c.finished()
				c.ends(listenerwire.ReasonExpired)
				return listenerwire.ReasonExpired
			},
			"the answer to its next send": func(c *publishedCatchUp) string {
				c.sends(notify.Published{}, &notify.EndedError{Reason: listenerwire.ReasonRecipientRefused})
				return listenerwire.ReasonRecipientRefused
			},
			"the answer to its next send that the message is kept": func(c *publishedCatchUp) string {
				c.sends(notify.Published{Kept: true}, nil)
				return listenerwire.ReasonRecipientRefused
			},
			"the stored notice while its next send is on its way, and the answer to that send": func(c *publishedCatchUp) string {
				c.sends(notify.Published{}, &notify.EndedError{Reason: listenerwire.ReasonExpired}, func() { c.ends(listenerwire.ReasonExpired) })
				return listenerwire.ReasonExpired
			},
		} {
			t.Run(name+", an older daemon settled it, and it is ended by "+end, func(t *testing.T) {
				t.Parallel()
				c := newPublishedCatchUp(t)
				tells(c)
				c.settlesAsAnOlderDaemon()
				reason := unread(c)
				c.owes(reason, c.approval, c.answer, c.review)
				c.tellsWhatIsOwedAgain()
				c.endsOnceMore(reason)
				c.owesNothing()
			})
		}
	}
	for name, later := range map[string]bool{"in the same run of its root": false, "in a later run of its root": true} {
		t.Run("an older daemon told it, and it ends "+name+", which has no gate", func(t *testing.T) {
			t.Parallel()
			c := newPublishedCatchUp(t)
			c.isToldByAnOlderDaemon()
			c.settlesAsAnOlderDaemon()
			c.finished()
			c.losesItsGates()
			approval := c.approval
			if later {
				c.readmit()
				approval = record.KeptApproval{}
			}
			c.ends(listenerwire.ReasonRecipientRefused)
			c.owes(listenerwire.ReasonRecipientRefused, approval, c.answer, c.review)
			c.warnedOnceThatNothingWasRecorded()
		})
	}
	t.Run("an older daemon told it with the approval withheld", func(t *testing.T) {
		t.Parallel()
		c := newPublishedCatchUp(t)
		c.isToldByAnOlderDaemon()
		c.write("mark the approval withheld, and drop it for a newer one", func(ctx context.Context, tx pgx.Tx) error {
			if _, err := c.runner.records.MarkProcessed(ctx, tx, record.KeptApprovalWithheldSource, record.OutboxKey(c.row.ID)); err != nil {
				return err
			}
			return c.runner.records.DropReadmittedApproval(ctx, tx, "INFRA-12")
		})
		c.settlesAsAnOlderDaemon()
		c.finished()
		c.ends(listenerwire.ReasonRecipientRefused)
		c.owes(listenerwire.ReasonRecipientRefused, record.KeptApproval{}, c.answer, c.review)
	})
}

// Without a record all that the catch-up named is a candidate, and it comes back only where it is missing
// and still holds.
func TestACatchUpThatAnOlderDaemonSettledGivesBackNothingThatStandsOrWasReplaced(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		since          func(*publishedCatchUp)
		owed           func(*publishedCatchUp) map[string]record.ParkedDecision
		approval, held bool
	}{
		"the ask has a newer answer": {func(c *publishedCatchUp) {
			c.write("keep a newer answer of the same ask", func(ctx context.Context, tx pgx.Tx) error {
				return c.runner.records.AddParkedDecision(ctx, tx, c.newerAnswer())
			})
		}, func(c *publishedCatchUp) map[string]record.ParkedDecision {
			return map[string]record.ParkedDecision{c.answer.Ref: c.newerAnswer(), c.review.Ref: c.review}
		}, true, false},
		"a start holds the same answer again": {func(c *publishedCatchUp) {
			c.write("keep the same answer again", func(ctx context.Context, tx pgx.Tx) error {
				return c.runner.records.AddParkedDecision(ctx, tx, c.answer)
			})
			c.startHolds()
		}, func(c *publishedCatchUp) map[string]record.ParkedDecision {
			held := c.answer
			held.HeldBy = record.DeliveryHold{Claim: string(storedArchitect(c.t, "INFRA-12")), Delivery: "start-delivery"}
			return map[string]record.ParkedDecision{c.answer.Ref: held, c.review.Ref: c.review}
		}, true, true},
		"a newer approval replaced the request for changes": {func(c *publishedCatchUp) { c.approve(9) },
			func(c *publishedCatchUp) map[string]record.ParkedDecision {
				return map[string]record.ParkedDecision{c.answer.Ref: c.answer}
			}, false, false},
		"a newer approval replaced the request for changes, and the next change began": {func(c *publishedCatchUp) {
			c.approve(9)
			c.generation()
		}, func(c *publishedCatchUp) map[string]record.ParkedDecision {
			return map[string]record.ParkedDecision{c.answer.Ref: c.answer}
		}, false, false},
		"a later request ended the approval that replaced the request for changes": {func(c *publishedCatchUp) {
			c.approve(9)
			c.requestsChanges(10)
		}, func(c *publishedCatchUp) map[string]record.ParkedDecision {
			return map[string]record.ParkedDecision{c.answer.Ref: c.answer, c.review.Ref: c.review}
		}, false, false},
		"a new admission found no gate for the approval's step": {func(c *publishedCatchUp) {
			c.losesItsGates()
			c.readmit()
		}, func(c *publishedCatchUp) map[string]record.ParkedDecision {
			return map[string]record.ParkedDecision{c.answer.Ref: c.answer, c.review.Ref: c.review}
		}, false, false},
	} {
		for _, reason := range []string{listenerwire.ReasonExpired, listenerwire.ReasonRecipientRefused} {
			t.Run(name+", then "+reason, func(t *testing.T) {
				t.Parallel()
				c := newPublishedCatchUp(t)
				c.isToldByAnOlderDaemon()
				c.settlesAsAnOlderDaemon()
				tc.since(c)
				c.finished()
				c.ends(reason)
				want := tc.owed(c)
				owed := keptDecisions(t, c.pool, c.runner.records, "INFRA-12")
				if len(owed) != len(want) {
					t.Fatalf("the root owes %+v, want %+v", owed, want)
				}
				for _, got := range owed {
					if w := want[got.Ref]; !got.At.Equal(w.At) || got.Actor != w.Actor || got.HeldBy != w.HeldBy {
						t.Errorf("the root owes %+v, want %+v", got, w)
					}
				}
				if row, kept := readKeptApproval(t, c.pool, "INFRA-12"); kept != tc.approval {
					t.Errorf("the root is owed an approval: %t (%+v), want %t", kept, row, tc.approval)
				}
				if tc.held {
					c.endsOnceMore(reason)
					return
				}
				c.tellsWhatIsOwedAgain()
				c.endsOnceMore(reason)
				c.owesNothing()
			})
		}
	}
}

func (c *publishedCatchUp) newerAnswer() record.ParkedDecision {
	newer := c.answer
	newer.Actor, newer.At = "user:bob", c.answer.At.Add(time.Hour)
	return newer
}

func (c *publishedCatchUp) isToldByAnOlderDaemon() {
	c.t.Helper()
	c.losesTheAnswer()
	c.write("tell the catch-up as an older daemon", func(ctx context.Context, tx pgx.Tx) error {
		_, err := c.runner.records.MarkProcessed(ctx, tx, record.KeptToldSource, record.OutboxKey(c.row.ID))
		return err
	})
}

func (c *publishedCatchUp) warnedOnceThatNothingWasRecorded() {
	c.t.Helper()
	const warning = "a catch-up ended unread, and no record says what the daemon forgot for it: all that it told is owed again"
	lines := slices.DeleteFunc(c.keyed("WARN", record.OutboxKey(c.row.ID)), func(line map[string]any) bool { return line["msg"] != warning })
	if len(lines) != 1 {
		c.t.Errorf("the daemon warned %d times %q, want once", len(lines), warning)
	}
}

func (c *publishedCatchUp) tellsWhatIsOwedAgain() {
	c.t.Helper()
	c.write("queue a catch-up for what is owed again", func(ctx context.Context, tx pgx.Tx) error {
		return c.runner.engine.CatchUpTheTreesOwed(ctx, tx, []string{"INFRA-12"}, c.clock)
	})
	later := *c
	later.queuedOne()
	later.sends(notify.Published{}, nil)
}

func (c *publishedCatchUp) endsOnceMore(reason string) {
	c.t.Helper()
	c.endsAgain(reason)
	c.warnedOnceThatNothingWasRecorded()
}

func (c *publishedCatchUp) endsAgain(reason string) {
	c.t.Helper()
	owed := func() (owed []string) {
		for _, decision := range keptDecisions(c.t, c.pool, c.runner.records, "INFRA-12") {
			owed = append(owed, fmt.Sprintf("%s at %s, claimed by row %d, held by %+v", decision.Ref, decision.At.UTC(), decision.ClaimedBy, decision.HeldBy))
		}
		if approval, kept := readKeptApproval(c.t, c.pool, "INFRA-12"); kept {
			owed = append(owed, fmt.Sprintf("the approval %+v", approval))
		}
		return append(owed, fmt.Sprintf("%d catch-ups queued", len(catchUpRows(c.t, c.pool, "INFRA-12"))))
	}
	before := owed()
	again := c.storedEnd(reason, c.sent.key)
	again.id = fmt.Sprintf("a-stored-notice-of-a-catch-up-after-%d", len(c.processed()))
	c.acknowledged(c.publish(again))
	if after := owed(); !slices.Equal(after, before) {
		c.t.Errorf("once the catch-up ended again the root owes %q, want what it owed before, %q", after, before)
	}
}

func (c *publishedCatchUp) settlesAsAnOlderDaemon() {
	c.t.Helper()
	c.write("settle the catch-up as a daemon that records nothing it forgets", func(ctx context.Context, tx pgx.Tx) error {
		_, err := c.runner.records.ForgetKeptDecisions(ctx, tx, "INFRA-12", *c.notice.CatchUp.Kept, c.row.ID)
		return err
	})
	if owed := keptDecisions(c.t, c.pool, c.runner.records, "INFRA-12"); len(owed) != 0 {
		c.t.Fatalf("UNKNOWN: the root owes %+v before the end, want nothing", owed)
	}
}

func (c *publishedCatchUp) rollsBackAndForward() {
	c.t.Helper()
	const version = 20261229143831
	block, err := migrations.WayBack(version)
	if err != nil {
		c.t.Fatalf("read the way back of %d: %v", version, err)
	}
	if _, err := c.pool.Exec(c.t.Context(), block); err != nil {
		c.t.Fatalf("run the way back of %d: %v", version, err)
	}
	var up string
	all, err := migrations.All()
	if err != nil {
		c.t.Fatalf("read the migrations: %v", err)
	}
	for _, migration := range all {
		if migration.Version == version {
			up = migration.SQL
		}
	}
	if _, err := c.pool.Exec(c.t.Context(), up); err != nil {
		c.t.Fatalf("run %d again: %v", version, err)
	}
}

// A receipt timeout queues a copy, which goes out and settles under the key of its original, twice.
// What it forgot comes back at the first end alone, whatever happens before the message ends again.
func TestWhatACopyForgotComesBackWhenItsCatchUpEndsUnread(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		beforeTheCopy func(*publishedCatchUp) (answer record.ParkedDecision, untold int)
		afterTheCopy  func(*publishedCatchUp)
	}{
		"it forgot all": {},
		"it forgot a part": {beforeTheCopy: func(c *publishedCatchUp) (record.ParkedDecision, int) {
			newer := c.newerAnswer()
			c.keeps(newer)
			return newer, 1
		}},
		"a later catch-up told a later answer before the end": {afterTheCopy: func(c *publishedCatchUp) {
			later := c.answer
			later.Ref, later.At = "dispatch://INFRA-12/ask/ask-2", c.answer.At.Add(2*time.Hour)
			c.keeps(later)
			c.tellsWhatIsOwedAgain()
		}},
	} {
		for _, reason := range keptUnreadReasons {
			t.Run(name+", then "+reason, func(t *testing.T) {
				t.Parallel()
				whatACopyForgotComesBack(t, reason, tc.beforeTheCopy, tc.afterTheCopy)
			})
		}
	}
}

func (c *publishedCatchUp) keeps(decision record.ParkedDecision) {
	c.t.Helper()
	c.write("keep an answer", func(ctx context.Context, tx pgx.Tx) error {
		return c.runner.records.AddParkedDecision(ctx, tx, decision)
	})
}

func whatACopyForgotComesBack(t *testing.T, reason string, beforeTheCopy func(*publishedCatchUp) (record.ParkedDecision, int), afterTheCopy func(*publishedCatchUp)) {
	t.Helper()
	c := newPublishedCatchUp(t)
	c.sends(notify.Published{}, notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses_infra_architect"})
	copied := *c
	rows := catchUpRows(t, c.pool, "INFRA-12")
	if len(rows) != 1 || c.copiesOf(c.row.ID) != 1 {
		t.Fatalf("UNKNOWN: the outbox holds %d catch-ups, %d of them copies, want the one copy", len(rows), c.copiesOf(c.row.ID))
	}
	copied.row = rows[0]
	if _, err := c.pool.Exec(t.Context(), "update outbox set next_at = $2 where id = $1", copied.row.ID, c.clock); err != nil {
		t.Fatalf("let the copy be due: %v", err)
	}
	answer, untold := c.answer, 0
	if beforeTheCopy != nil {
		answer, untold = beforeTheCopy(c)
	}
	for range 2 {
		copied.sendsUnfinished(notify.Published{}, nil)
		copied.leaseEnds()
	}
	copied.finished()
	if owed := keptDecisions(t, c.pool, c.runner.records, "INFRA-12"); len(owed) != untold {
		t.Fatalf("UNKNOWN: the root owes %+v once the copy told it, want %d decisions", owed, untold)
	}
	if afterTheCopy != nil {
		afterTheCopy(c)
	}
	c.ends(reason)
	c.owes(reason, c.approval, answer, c.review)
	c.endsAgain(reason)
	c.tellsWhatIsOwedAgain()
	c.restarts()
	c.endsAgain(reason)
	c.rollsBackAndForward()
	c.endsAgain(reason)
	c.owesNothing()
}

func (c *publishedCatchUp) leaseEnds() {
	c.t.Helper()
	if _, err := c.pool.Exec(c.t.Context(), "update outbox set lease_until = $2 where id = $1", c.row.ID, c.clock); err != nil {
		c.t.Fatalf("end the lease of the row: %v", err)
	}
}

// The settlement of a catch-up that told a decision forgets it although a start holds it, and the start
// then names it no more (rootTask), so it is told once. An unread end brings it back, held by nobody.
func TestASettledCatchUpTakesWhatItToldFromAStartThatHoldsIt(t *testing.T) {
	t.Parallel()
	const child = "INFRA-13"
	for name, holds := range map[string]func(*publishedCatchUp) record.DeliveryHold{
		"a start of the root's tree": (*publishedCatchUp).startHolds,
		"a start of the tree that the child left and came back from": func(c *publishedCatchUp) record.DeliveryHold {
			c.leaves(child)
			held := c.startHoldsInItsOwnTree(child)
			c.holds("UNKNOWN: in the child's own tree", child, 1, 0, held)
			c.write("bring the child back under the root", func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, "update issues set tree = 'INFRA-12', parent = 'INFRA-12' where key = $1", child)
				return err
			})
			return held
		},
	} {
		for end, unread := range map[string]func(*publishedCatchUp){
			"the stored notice that it expired":            func(c *publishedCatchUp) { c.finished(); c.ends(listenerwire.ReasonExpired) },
			"the stored notice that its reader refused it": func(c *publishedCatchUp) { c.finished(); c.ends(listenerwire.ReasonRecipientRefused) },
			"the answer to its next send": func(c *publishedCatchUp) {
				c.sends(notify.Published{}, &notify.EndedError{Reason: listenerwire.ReasonExpired})
			},
		} {
			t.Run(name+" holds it, then the catch-up is settled and ended by "+end, func(t *testing.T) {
				t.Parallel()
				c := childsCatchUp(t, child)
				var held record.DeliveryHold
				c.sendsUnfinished(notify.Published{}, nil, func() { held = holds(c) })
				c.write("read what the start's task still holds", func(ctx context.Context, tx pgx.Tx) error {
					refs, err := c.runner.records.HeldKeptRefs(ctx, tx, claim.Token(held.Claim), held.Delivery)
					if err == nil && len(refs) != 0 {
						err = fmt.Errorf("the start still holds %v once the root's catch-up told it, want nothing", refs)
					}
					return err
				})
				c.leaseEnds()
				unread(c)
				if owed := keptDecisions(t, c.pool, c.runner.records, "INFRA-12"); len(owed) != 1 || owed[0].Ref != c.answer.Ref || owed[0].HeldBy.Claim != "" {
					t.Errorf("the root's tree owes %+v once nobody read its catch-up, want %s, which no start holds", owed, c.answer.Ref)
				}
			})
		}
	}
}

func (c *publishedCatchUp) startHoldsInItsOwnTree(child string) record.DeliveryHold {
	c.t.Helper()
	holds := record.DeliveryHold{Claim: string(storedArchitect(c.t, child)), Delivery: "start-delivery"}
	c.write("give the child's own architect the task of a start that names the decision", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, delivered_rows)
			values ($1, 'infra', $2, $2, 'architect', 1, 'ses_infra_architect', '', 'ready', 0, 0, 0, 0, '{}')`, holds.Claim, child); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, phase)
			values ($1, $2, 'the start names the decision', $3, 1, 'implementing')`, holds.Claim, holds.Delivery, c.clock); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "update parked_decisions set claimed_by = null, held_by_claim = $1, held_by_delivery = $2 where issue = $3",
			holds.Claim, holds.Delivery, child)
		return err
	})
	return holds
}

// An admission decides on the approval of each step that has a gate, and keeps a stale one for the new run
// anew. Without a gate it decides nothing: what the earlier run owed goes on, and one telling ends it.
func TestASettlementLeavesTheApprovalOfAnotherRunOrTree(t *testing.T) {
	t.Parallel()
	const gone, free = "gone", "free"
	for name, tc := range map[string]struct {
		settledFirst                 bool
		between                      func(*publishedCatchUp)
		root, onceSettled, onceEnded string
	}{
		"admitted again with a gate, then settled": {false, (*publishedCatchUp).readmit, "INFRA-12", free, free},
		"admitted again with a gate, held by a start of the new run, then settled": {false, func(c *publishedCatchUp) {
			c.readmit()
			c.startOfTheNewRunHoldsTheApproval()
		}, "INFRA-12", "held", "held"},
		"settled, admitted again with a gate, then told by a start of the new run": {true, func(c *publishedCatchUp) {
			c.readmit()
			c.write("tell the approval by the start of the new run", func(ctx context.Context, tx pgx.Tx) error {
				return c.runner.records.DropReadmittedApproval(ctx, tx, "INFRA-12")
			})
		}, "INFRA-12", gone, gone},
		"admitted again without a gate, then settled": {false, func(c *publishedCatchUp) {
			c.losesItsGates()
			c.readmit()
		}, "INFRA-12", gone, free},
		"settled, then admitted again without a gate": {true, func(c *publishedCatchUp) {
			c.losesItsGates()
			c.readmit()
		}, "INFRA-12", gone, free},
		"settled, then admitted again with a gate of the criteria alone": {true, func(c *publishedCatchUp) {
			c.losesItsGates()
			c.write("register the criteria, approved at their latest version", func(ctx context.Context, tx pgx.Tx) error {
				latest := 4
				return c.runner.records.PutGate(ctx, tx, record.DesignGate{Issue: "INFRA-12", Step: record.DesignStepCriteria, ArtifactID: "artifact-criteria",
					LatestVersion: latest, ApprovedVersion: &latest, ApprovedMark: record.EventMark{Seq: 4}})
			})
			c.readmit()
		}, "INFRA-12", gone, free},
		"gone under another root that keeps an equal approval, then settled": {false, func(c *publishedCatchUp) {
			putOutboxIssue(c.t, c.pool, c.runner.records, record.Issue{Key: "INFRA-20", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: storedNoticeProject, Tree: "INFRA-20", Title: "Other root", Phase: phase.Planning, Generation: 1, Status: "in_progress"})
			c.write("set the issue under another root, which keeps an equal approval", func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, "update issues set tree = 'INFRA-20', parent = 'INFRA-20' where key = 'INFRA-12'"); err != nil {
					return err
				}
				return c.runner.records.KeepReadmittedApproval(ctx, tx, "INFRA-20", c.approval)
			})
		}, "INFRA-20", free, free},
	} {
		for _, reason := range []string{listenerwire.ReasonExpired, listenerwire.ReasonRecipientRefused} {
			t.Run(name+", then "+reason, func(t *testing.T) {
				t.Parallel()
				c := newPublishedCatchUp(t)
				if tc.settledFirst {
					c.told()
					c.settled()
					tc.between(c)
				} else {
					c.tellsAndFailsToForget()
					tc.between(c)
					c.settled()
				}
				stands := func(when, want string, claimed bool) {
					t.Helper()
					row, kept := readKeptApproval(t, c.pool, tc.root)
					got := gone
					switch {
					case kept && row.heldByClaim != "":
						got = "held"
					case kept && (row.claimedBy == 0 || claimed):
						got = free
					case kept:
						got = fmt.Sprintf("claimed by row %d", row.claimedBy)
					}
					if got != want || kept && (row.approved != c.approval.Approved || row.latest != c.approval.Latest) {
						t.Fatalf("%s the approval kept for %s is %s (%+v), want %s", when, tc.root, got, row, want)
					}
				}
				stands("once settled", tc.onceSettled, false)
				c.ends(reason)
				stands("once ended unread", tc.onceEnded, true)
			})
		}
	}
	readAKeptApprovalOverAnAdmission(t)
	readAKeptApprovalWhoseStartIsReplaced(t)
}

func (c *publishedCatchUp) losesItsGates() {
	c.t.Helper()
	c.write("take the root's gates away", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "delete from design_gates where issue = 'INFRA-12'")
		return err
	})
}

// A third transaction holds the approval until both others wait, so the end of the message always reaches
// it first. If either then needs a decision that the other has locked, PostgreSQL ends one of them.
func TestTheEndOfAnUnreadCatchUpAndTheConfirmationOfAStartDoNotEndEachOther(t *testing.T) {
	t.Parallel()
	const child = "INFRA-13"
	kept := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	answer := func(issue, ask string) record.ParkedDecision {
		return record.ParkedDecision{Issue: issue, Ref: "dispatch://" + issue + "/ask/" + ask, Decision: record.DecisionAskAnswered, Actor: "user:alice", At: kept}
	}
	own, held, rootsOwn := answer("INFRA-12", "ask-1"), answer(child, "ask-3"), answer("INFRA-12", "ask-4")
	stored := func(reason string) func(*publishedCatchUp, chan error) func() error {
		return func(c *publishedCatchUp, _ chan error) func() error {
			c.finished()
			last := c.publish(c.storedEnd(reason, c.sent.key))
			return func() error {
				c.acknowledged(last)
				if logs := c.logs.String(); strings.Contains(logs, "40P01") {
					return fmt.Errorf("the stored notice met a deadlock: %s", logs)
				}
				return nil
			}
		}
	}
	for how, end := range map[string]func(*publishedCatchUp, chan error) (result func() error){
		"the stored notice that it expired":            stored(listenerwire.ReasonExpired),
		"the stored notice that its reader refused it": stored(listenerwire.ReasonRecipientRefused),
		"the answer to its next send": func(c *publishedCatchUp, ended chan error) func() error {
			row, notice := leaseCatchUp(c.t, c.pool, c.runner.records, "INFRA-12", c.clock)
			c.runner.notices = &answeredSend{answer: func(outboxPublish) (notify.Published, error) {
				return notify.Published{}, &notify.EndedError{Reason: listenerwire.ReasonExpired}
			}}
			go func() { ended <- c.runner.notice(context.WithoutCancel(c.t.Context()), row, notice) }()
			return func() error { return <-ended }
		},
	} {
		for where, left := range map[string]bool{"in the root's tree": false, "of a child that left the root's tree": true} {
			t.Run(how+", while a start holds an answer of the root and one "+where, func(t *testing.T) {
				t.Parallel()
				c := childsCatchUp(t, child, own)
				c.tellsAndStops()
				c.write("keep a later answer of each issue and an approval", func(ctx context.Context, tx pgx.Tx) error {
					for _, later := range []record.ParkedDecision{held, rootsOwn} {
						if err := c.runner.records.AddParkedDecision(ctx, tx, later); err != nil {
							return err
						}
					}
					return c.runner.records.KeepReadmittedApproval(ctx, tx, "INFRA-12", record.KeptApproval{
						Step: record.DesignStepSpec, Artifact: "artifact-spec", Approved: 7, Latest: 8})
				})
				start := c.startHolds()
				if left {
					c.leaves(child)
				}
				claims := outboxTreeStore(t, c.pool)
				var result func() error
				ended, confirmed := make(chan error, 1), make(chan error, 1)
				c.write("hold the approval until the end of the message and the confirmation wait", func(ctx context.Context, tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, "select 1 from readmitted_approvals where issue = 'INFRA-12' for update"); err != nil {
						return err
					}
					result = end(c, ended)
					c.awaitBlocked(ctx, "the end of the message waiting", 1, ended)
					go func() {
						confirmed <- claims.PutDelivery(context.WithoutCancel(c.t.Context()), claim.Token(start.Claim), supervise.Delivery{ID: start.Delivery,
							Task: "the start names the decisions", Phase: phase.Implementing, Generation: 1, QueuedAt: c.clock, DeliveredAt: c.clock, ConfirmedAt: c.clock})
					}()
					c.awaitBlocked(ctx, "the end of the message and the confirmation both waiting", 2, ended, confirmed)
					return nil
				})
				if err := <-confirmed; err != nil {
					t.Errorf("confirm the task of the start: %v", err)
				}
				if err := result(); err != nil {
					t.Errorf("end the message: %v", err)
				}
				var owed []string
				for _, root := range []string{"INFRA-12", child} {
					for _, decision := range keptDecisions(t, c.pool, c.runner.records, root) {
						owed = append(owed, decision.Ref)
					}
				}
				slices.Sort(owed)
				want := []string{own.Ref, c.answer.Ref}
				if left {
					want = append(want, held.Ref)
				}
				if !slices.Equal(owed, want) {
					t.Errorf("the two roots owe %q, want %q: what nobody read, and what the start held of a tree that is not its own", owed, want)
				}
				if approval, kept := readKeptApproval(t, c.pool, "INFRA-12"); kept {
					t.Errorf("the root is owed the approval %+v, want none: the start told it", approval)
				}
			})
		}
	}
}

func (c *publishedCatchUp) startOfTheNewRunHoldsTheApproval() {
	c.t.Helper()
	token := string(storedArchitect(c.t, "INFRA-12"))
	c.write("give the architect the task of a start that names the approval", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak, delivered_rows)
			values ($1, 'infra', 'INFRA-12', 'INFRA-12', 'architect', 2, 'ses_infra_architect', '', 'ready', 0, 0, 0, 0, '{}')`, token); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, generation, phase)
			values ($1, 'start-delivery', 'the start names the approval', $2, 2, 'implementing')`, token, c.clock); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "update readmitted_approvals set claimed_by = null, held_by_claim = $1, held_by_delivery = 'start-delivery' where issue = 'INFRA-12'", token)
		return err
	})
}

// The end of a catch-up whose forget failed gives nothing back, and still sees to it that the tree that
// the decision is in by then names it.
func TestAToldDecisionThatMovedIsNamedWhereItIsOnceNobodyReadIt(t *testing.T) {
	t.Parallel()
	const child = "INFRA-13"
	for reason, catchUps := range map[string]int{listenerwire.ReasonExpired: 1, listenerwire.ReasonRecipientRefused: 0} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			c := childsCatchUp(t, child)
			c.tellsAndFailsToForget()
			c.leaves(child)
			c.finished()
			c.ends(reason)
			rows, claimed := catchUpRows(t, c.pool, child), int64(0)
			if len(rows) != catchUps {
				t.Fatalf("the child's own tree has %d catch-ups queued, want %d", len(rows), catchUps)
			}
			if catchUps == 1 {
				claimed = rows[0].ID
			}
			c.holds("after the end", child, 1, claimed, record.DeliveryHold{})
		})
	}
}

func (c *publishedCatchUp) leaves(child string) {
	c.t.Helper()
	c.write("move the child to a tree of its own", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "update issues set tree = key, parent = null where key = $1", child)
		return err
	})
}

func (c *publishedCatchUp) tellsInItsOwnTree(root string) {
	c.t.Helper()
	c.write("queue the catch-up of "+root, func(ctx context.Context, tx pgx.Tx) error {
		return c.runner.engine.CatchUpTheTreesOwed(ctx, tx, []string{root}, c.clock)
	})
	row, notice := leaseCatchUp(c.t, c.pool, c.runner.records, root, c.clock)
	if err := c.runner.toldKept(c.t.Context(), root, record.OutboxKey(row.ID)); err != nil {
		c.t.Fatalf("mark the catch-up of %s told: %v", root, err)
	}
	if err := c.runner.settleTold(c.t.Context(), row, notice); err != nil {
		c.t.Fatalf("settle the catch-up of %s: %v", root, err)
	}
	if _, err := c.pool.Exec(c.t.Context(), "delete from outbox where id = $1", row.ID); err != nil {
		c.t.Fatalf("finish the catch-up of %s: %v", root, err)
	}
}

func childsCatchUp(t *testing.T, child string, beside ...record.ParkedDecision) *publishedCatchUp {
	t.Helper()
	parent := "INFRA-12"
	c := &publishedCatchUp{storedNoticeRig: newStoredNoticeRig(t), answer: record.ParkedDecision{Issue: child, Ref: "dispatch://" + child + "/ask/ask-2",
		Decision: record.DecisionAskAnswered, Actor: "user:alice", At: time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)}}
	c.root(phase.Implementing, "in_progress")
	putOutboxIssue(t, c.pool, c.runner.records, record.Issue{Key: child, Parent: &parent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: storedNoticeProject, Tree: parent, Title: "Child", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	c.gates(record.DesignStepSpec)
	c.write("keep the child's decision and queue the catch-up that names it", func(ctx context.Context, tx pgx.Tx) error {
		for _, decision := range append(beside, c.answer) {
			if err := c.runner.records.AddParkedDecision(ctx, tx, decision); err != nil {
				return err
			}
		}
		return c.runner.engine.CatchUpTheTreesOwed(ctx, tx, []string{parent}, c.clock)
	})
	c.queuedOne()
	c.run(c.connect(), c.handler())
	return c
}

func (c *publishedCatchUp) tellsAndFailsToForget() {
	c.t.Helper()
	const fails = "the database refuses to forget a decision"
	c.write("make each forget fail", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `create function refuse_forget() returns trigger language plpgsql as $$ begin raise exception '`+fails+`'; end $$;
			create trigger refuse_forget before delete on parked_decisions for each row execute function refuse_forget()`)
		return err
	})
	if err := c.sendsOnce(notify.Published{}, nil); err == nil || !strings.Contains(err.Error(), fails) {
		c.t.Fatalf("UNKNOWN: the catch-up was sent and ended with %v, want the error of its forget", err)
	}
	c.write("let a forget pass, and read what the first one left", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "drop trigger refuse_forget on parked_decisions; drop function refuse_forget"); err != nil {
			return err
		}
		told, err := c.runner.records.Processed(ctx, tx, record.KeptToldSource, record.OutboxKey(c.row.ID))
		if err == nil && !told {
			err = errors.New("UNKNOWN: the catch-up has no told mark")
		}
		return err
	})
	c.leaseEnds()
}

func (c *publishedCatchUp) holds(when, tree string, decisions int, claimed int64, held record.DeliveryHold) {
	c.t.Helper()
	owed := keptDecisions(c.t, c.pool, c.runner.records, tree)
	if len(owed) != decisions {
		c.t.Fatalf("%s the decisions owed to %s are %+v, want %d", when, tree, owed, decisions)
	}
	for _, decision := range owed {
		if decision.ClaimedBy != claimed || decision.HeldBy != held {
			c.t.Fatalf("%s the decision %s is claimed by row %d and held by %+v, want row %d and %+v",
				when, decision.Ref, decision.ClaimedBy, decision.HeldBy, claimed, held)
		}
	}
	if held.Claim == "" {
		return
	}
	c.write("read what the start's task still holds", func(ctx context.Context, tx pgx.Tx) error {
		refs, err := c.runner.records.HeldKeptRefs(ctx, tx, claim.Token(held.Claim), held.Delivery)
		if err == nil && len(refs) != decisions {
			err = fmt.Errorf("%s the start's task holds %v, want %d decisions", when, refs, decisions)
		}
		return err
	})
}
