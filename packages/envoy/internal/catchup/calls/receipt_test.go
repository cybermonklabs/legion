package calls

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestACallThatIsOvertakenReadsAnewThreeTimesAtMost(t *testing.T) {
	t.Parallel()
	changed := fmt.Errorf("the record: %w", lists.ErrChanged)
	for _, row := range []struct {
		name  string
		fails []error
		tries int
		err   error
	}{
		{"at once", nil, 1, nil},
		{"after two others", []error{changed, changed}, 3, nil},
		{"never", []error{changed, changed, changed}, 3, lists.ErrChanged},
		{"another failure", []error{stores.ErrNoPlace}, 1, stores.ErrNoPlace},
		{"others were first at two records", []error{errors.Join(changed, changed)}, 2, nil},
		{"another was first at one record, and one was not read", []error{errors.Join(changed, &lists.TryAgain{Err: stores.ErrNoPlace, Crowded: true})}, 1, stores.ErrNoPlace},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			tries := 0
			got, err := readAnew(func() (string, error) {
				tries++
				if tries <= len(row.fails) {
					return "", row.fails[tries-1]
				}
				return "done", nil
			})
			require.Equal(t, row.tries, tries)
			require.ErrorIs(t, err, row.err)
			require.Equal(t, row.err == nil, got == "done")
			if errors.Is(err, lists.ErrChanged) {
				var again *lists.TryAgain
				require.ErrorAs(t, err, &again)
			}
		})
	}
}

func TestAWayThatCountsInTwoLogsSaysSo(t *testing.T) {
	t.Parallel()
	link := func(session, to, log string) lists.Link {
		return lists.Link{HandoverNode: mailrules.HandoverNode{Session: session, Known: true, OnNewPath: true, To: to, Number: 1}, Entry: mailrules.ListEntry{LogID: log}}
	}
	way := map[string]lists.Link{"ses_far": link("ses_far", "ses_near", "log-a"), "ses_near": link("ses_near", "ses_a", "log-b"), "ses_a": link("ses_a", "", "log-b")}
	far := replaced{Session: "ses_far"}
	require.ErrorIs(t, far.leads(lists.State{Session: "ses_a"}, way), ErrTwoLogs)
}

func TestAReceiptChangesTheNumbersOfOneMailbox(t *testing.T) {
	t.Parallel()
	const mailbox = "mail-a.v1"
	place := func(seq uint64) mailrules.Position {
		return mailrules.Position{Seq: seq, LogID: "log-a.v1", LogSeq: seq * 10}
	}
	late := func(givenAt int64, seq uint64) mailrules.LateCopy {
		return mailrules.LateCopy{Position: place(seq), GivenAt: givenAt}
	}
	state := lists.State{Session: "ses_a", Log: stores.Identity{Name: "log-a.v1"}, Mailboxes: stores.Identity{Name: mailbox}}
	state.Row = native.FanoutRow{MailboxID: mailbox, Copy: 8, Steps: []uint64{7, 5, 4, 2}}
	own := mailrules.ReceiptMailbox{Session: "ses_a", Newest: 8, Read: true}
	ofReplaced := own
	ofReplaced.Replaced = true
	names := func(seq uint64) []mailrules.MailboxPlace {
		return []mailrules.MailboxPlace{{Session: "ses_a", Position: place(seq)}}
	}
	stretch := &mailrules.ReplayStretch{Session: "ses_a", MailboxID: mailbox, Next: 2, To: 5, GivenAt: 77}
	four := []mailrules.NumberRange{{From: 4, To: 4}}

	for _, row := range []struct {
		name    string
		mailbox mailrules.ReceiptMailbox
		before  mailrules.MailboxNumbers
		said    mailrules.Receipt
		after   mailrules.MailboxNumbers
		passed  int
	}{
		{"a place passes its copies and their refused numbers", own,
			mailrules.MailboxNumbers{Place: place(2), Refused: []mailrules.RefusalReservation{{Seq: 5, Told: true}, {Seq: 7}, {Seq: 8}}}, mailrules.Receipt{Places: names(7)},
			mailrules.MailboxNumbers{Place: place(7), Refused: []mailrules.RefusalReservation{{Seq: 8}}}, 2},
		{"a lower place", own, mailrules.MailboxNumbers{Place: place(7)}, mailrules.Receipt{Places: names(4)}, mailrules.MailboxNumbers{Place: place(7)}, 0},
		{"a withheld copy", own, mailrules.MailboxNumbers{Withheld: four}, mailrules.Receipt{Places: names(5)},
			mailrules.MailboxNumbers{Place: place(5), PassedUnseen: &mailrules.UnseenCopy{Seq: 4}}, 2},
		{"a withheld copy of a replaced session", ofReplaced, mailrules.MailboxNumbers{Withheld: four}, mailrules.Receipt{Places: names(5)},
			mailrules.MailboxNumbers{OthersPlace: place(5), Withheld: four, OthersPassedUnseen: &mailrules.UnseenCopy{Seq: 4, By: "ses_n"}}, 2},
		{"the first place of others is the highest of three", ofReplaced, mailrules.MailboxNumbers{Place: place(5)}, mailrules.Receipt{Places: names(4)},
			mailrules.MailboxNumbers{Place: place(5), OthersPlace: place(5)}, 0},
		{"no place for a replaced session", ofReplaced, mailrules.MailboxNumbers{Place: place(5)}, mailrules.Receipt{}, mailrules.MailboxNumbers{Place: place(5)}, 0},
		{"older rights", own, mailrules.MailboxNumbers{GivenAgain: stretch, Late: []mailrules.LateCopy{late(77, 4)}},
			mailrules.Receipt{ContextID: "older", Places: names(7), GivenAgain: []mailrules.ReplayReceipt{{GivenAt: 77, Session: "ses_a", Seq: 4}}},
			mailrules.MailboxNumbers{GivenAgain: &mailrules.ReplayStretch{Session: "ses_a", MailboxID: mailbox, Next: 5, To: 5, GivenAt: 77}}, 0},
		{"an earlier giving", own, mailrules.MailboxNumbers{GivenAgain: stretch, Late: []mailrules.LateCopy{late(77, 4)}},
			mailrules.Receipt{GivenAgain: []mailrules.ReplayReceipt{{GivenAt: 66, Session: "ses_a", Seq: 4}}},
			mailrules.MailboxNumbers{GivenAgain: stretch, Late: []mailrules.LateCopy{late(77, 4)}}, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			said := row.said
			said.MailboxID = mailbox
			if said.ContextID == "" {
				said.ContextID = rightsHash
			}
			call := &receiptCall{session: "ses_n", said: said}
			got := row.before
			require.Equal(t, row.passed, call.confirm(&got, state, row.mailbox, rightsHash))
			if len(got.Late) == 0 {
				got.Late = nil
			}
			require.Equal(t, row.after, got)
		})
	}
}
