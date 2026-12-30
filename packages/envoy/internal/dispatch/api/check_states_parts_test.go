package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func partsHead(n int) string { return fmt.Sprintf("%040x", n) }

func partsBlocks(ids ...string) string {
	var blocks strings.Builder
	for _, id := range ids {
		blocks.WriteString(checkStatesBlock(id, ciCheckOrdinary, "The server keeps the rule "+id+" names.") + "\n")
	}
	return blocks.String()
}

func numberedChecks(count int) []string {
	ids := make([]string, count)
	for index := range ids {
		ids[index] = fmt.Sprintf("n%02d", index+1)
	}
	return ids
}

func storeResults(t *testing.T, rig *checkStatesRig, checks, verdict, head string) {
	t.Helper()
	rig.exec(t, `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, commit_sha, verdict, failed, actor)
		select $1, $1, artifact_id, block_id, changed_version, text_sha256, 'tester', $2, $3::text,
			case when $3::text = 'fail' then 1 else 0 end, '{"kind":"user","id":"alice"}'::jsonb
		from document_blocks where artifact_id = $4::uuid and block_id like $5`,
		rig.issue, head, verdict, rig.verification, checks)
}

func newManyHeadsRig(t *testing.T, heads, checks int) *checkStatesRig {
	t.Helper()
	rig := newCheckStatesRig(t, partsBlocks(numberedChecks(checks)...))
	for n := 1; n <= heads; n++ {
		writeHead(t, rig.database, ciJobRepository, 100+n, partsHead(n), "open", rig.issue)
		if n%2 == 0 {
			storeResults(t, rig, "n%", "pass", partsHead(n))
		}
	}
	return rig
}

const (
	partsStillEmpty     = 1
	partsFailed         = 2
	partsMadeReady      = 3
	partsReadyBefore    = 4
	partsReadyBeforeToo = 6
	partsBacklog        = 7
	partsLeft           = 8

	partsChangedStates = 141
)

func newChangedSetRig(t *testing.T) *checkStatesRig {
	t.Helper()
	rig := newCheckStatesRig(t, partsBlocks("a01", "removed"))
	for n := partsStillEmpty; n <= partsLeft; n++ {
		writeHead(t, rig.database, ciJobRepository, 100+n, partsHead(n), "open", rig.issue)
	}
	for _, n := range []int{partsMadeReady, partsReadyBefore, partsReadyBeforeToo, partsBacklog, partsLeft} {
		storeResults(t, rig, "a01", "pass", partsHead(n))
	}
	for _, n := range []int{partsReadyBefore, partsReadyBeforeToo} {
		storeResults(t, rig, "removed", "pass", partsHead(n))
	}
	settleOwed(t, rig)
	rig.exec(t, `update check_states set event_seq = 0 where issue_key = $1 and head_sha = $2 and check_block_id = 'a01'`,
		rig.issue, partsHead(partsBacklog))
	rig.exec(t, `update check_state_sets set verification_serial = null where issue_key = $1 and head_sha = $2`,
		rig.issue, partsHead(partsReadyBeforeToo))

	rig.upload(t, rig.issue, partsBlocks(append([]string{"a01"}, numberedChecks(20)...)...))
	storeResults(t, rig, "n%", "fail", partsHead(partsFailed))
	for _, n := range []int{partsMadeReady, partsReadyBefore, partsReadyBeforeToo} {
		storeResults(t, rig, "n%", "pass", partsHead(n))
	}
	writeHead(t, rig.database, ciJobRepository, 100+partsLeft, partsHead(partsLeft), "closed", rig.issue)
	return rig
}

func startedSettler(t *testing.T, rig *checkStatesRig, caller string) *checkStatesSettler {
	t.Helper()
	settler := rig.newSettler(t, caller)
	if err := settler.readBacklog(poolguard.WithTransactionTracking(t.Context())); err != nil {
		t.Fatalf("read the backlog at the start: %v", err)
	}
	return settler
}

func partsRecord(t *testing.T, database *store.Store, issue string) []string {
	t.Helper()
	const eventSerial = `(select e.payload->>'serial' from events e
		where e.issue_key = held.issue_key and e.seq = held.event_seq and e.type = 'check.state_changed')`
	var record []string
	for _, read := range []string{
		`select concat_ws(' ', 'event', payload->>'serial', ltrim(payload->>'head', '0'), coalesce(payload->>'check', '(set)'),
			payload->>'check_version', payload->>'state', payload->>'reason', payload->>'ci_case', payload->'roles', payload->'checks',
			payload->'pull_requests', jsonb_array_length(payload->'results'), 'quiet', coalesce(payload->>'quiet', 'false'))
		from events where issue_key = $1 and type = 'check.state_changed' order by id`,
		`select concat_ws(' ', 'state', ltrim(head_sha, '0'), check_block_id, check_version, state, reason, roles, ci_case,
			'serial', ` + eventSerial + `)
		from check_states held where issue_key = $1 order by head_sha, check_block_id`,
		`select concat_ws(' ', 'set', ltrim(head_sha, '0'), checks, pull_requests, 'serial', ` + eventSerial + `,
			'stamp', coalesce(verification_serial::text, 'none'))
		from check_state_sets held where issue_key = $1 order by head_sha`,
		`select concat_ws(' ', 'issue', 'serial', serial, 'stamp', coalesce(verification_serial::text, 'none'),
			'basis owed', basis_owed is not null, 'parent basis owed', parent_verification_owed is not null)
		from check_state_serials where issue_key = $1`,
		`select concat_ws(' ', 'mark', failures, 'due', due_at <= now()) from check_states_owed where issue_key = $1 order by id`,
	} {
		rows, err := database.Pool.Query(testwait.Context(t), read, issue)
		if err != nil {
			t.Fatalf("read the record of the settle: %v", err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the record of the settle: %v", err)
		}
		record = append(record, lines...)
	}
	return record
}

func wantSameRecord(t *testing.T, what string, got, want []string) {
	t.Helper()
	missing := slices.DeleteFunc(slices.Clone(want), func(line string) bool { return slices.Contains(got, line) })
	more := slices.DeleteFunc(slices.Clone(got), func(line string) bool { return slices.Contains(want, line) })
	if slices.Equal(got, want) {
		return
	}
	t.Errorf("%s: the settle left %d lines, want the %d of a settle that did not stop\nmissing %d:\n%s\nmore %d:\n%s", what, len(got), len(want),
		len(missing), strings.Join(missing[:min(len(missing), 6)], "\n"), len(more), strings.Join(more[:min(len(more), 6)], "\n"))
}

func mostEventsOfATransaction(t *testing.T, database *store.Store, after int64) int {
	t.Helper()
	var most int
	if err := database.Pool.QueryRow(testwait.Context(t), `
		select coalesce(max(written), 0) from (
			select count(*) as written from events where type = 'check.state_changed' and id > $1 group by xmin
		) transactions`, after).Scan(&most); err != nil {
		t.Fatalf("read the most events that one transaction wrote: %v", err)
	}
	return most
}

func TestALargeSettleLetsOtherEventsPassBetweenItsParts(t *testing.T) {
	t.Parallel()
	const heads, checks = 25, 20
	rig := newManyHeadsRig(t, heads, checks)
	hold := newHoldOnce(t)
	rig.settler.hooks.afterPart = hold.hook
	after := lastEventID(t, rig.database)
	settled := make(chan [3]bool, 1)
	go func() {
		ran, failed, owed := rig.settler.settle(poolguard.WithTransactionTracking(t.Context()), rig.issue)
		settled <- [3]bool{ran, failed, owed}
	}()
	results := func() string {
		return dispatchRequest(t, rig.handler, "GET", "/api/v1/issues/"+rig.issue+"/results", nil, "alice").Body.String()
	}

	var outcome [3]bool
	var between string
	select {
	case outcome = <-settled:
		t.Error("the settle ended before an event of another issue could pass the safe horizon")
	case <-hold.reached:
		rig.fileIssue(t, "Another issue")
		other := lastEventID(t, rig.database)
		if safe, err := events.NewHorizon(rig.database.Pool).Await(testwait.Context(t)); err != nil || safe < other {
			t.Errorf("the safe horizon between two parts is %d, %v; want at least %d, the other issue's event", safe, err, other)
		}
		if written := len(checkStateEventsAfter(t, rig.database, after)); written >= heads*checks {
			t.Errorf("the settle had written %d of its %d events when the other issue's event passed, want fewer", written, heads*checks)
		}
		between = results()
		hold.release()
		outcome = testwait.Receive(t, "the settle to end", settled)
	}
	if outcome != [3]bool{true, false, false} {
		t.Fatalf("the settle answered ran, failed, owed = %v, want one that ran and left nothing", outcome)
	}
	if most := mostEventsOfATransaction(t, rig.database, after); most > 50 {
		t.Errorf("one transaction of the settle wrote %d events, want at most 50", most)
	}
	if written := len(checkStateEventsAfter(t, rig.database, after)); written != heads*checks {
		t.Errorf("the settle published %d events, want %d", written, heads*checks)
	}
	if ended := results(); between != "" && between != ended {
		t.Errorf("the results of %s between two parts are\n%s\nwant those after the settle\n%s", rig.issue, between, ended)
	}
}

func TestASettleThatStopsBetweenPartsEndsAsOneThatDidNot(t *testing.T) {
	t.Parallel()
	whole := newChangedSetRig(t)
	after := lastEventID(t, whole.database)
	startedSettler(t, whole, "a settler that does not stop").pass(poolguard.WithTransactionTracking(t.Context()))
	changed := checkStateEventsAfter(t, whole.database, after)
	if len(changed) != partsChangedStates {
		t.Fatalf("the settle that did not stop published %d events, want %d", len(changed), partsChangedStates)
	}
	for _, at := range []struct {
		head  int
		quiet bool
	}{{partsFailed, false}, {partsMadeReady, false}, {partsReadyBefore, true}, {partsReadyBeforeToo, true}, {partsBacklog, true}} {
		for _, event := range eventsAt(changed, ciJobRepository, partsHead(at.head)) {
			wantQuiet(t, fmt.Sprintf("head %d", at.head), []checkStatesEvent{event}, at.quiet)
		}
	}
	setNumbers := fmt.Sprintf("set %d ", partsMadeReady)
	recordOf := func(rig *checkStatesRig) []string {
		record := partsRecord(t, rig.database, rig.issue)
		for index, line := range record {
			if strings.HasPrefix(line, setNumbers) {
				before, serial, _ := strings.Cut(line, " serial ")
				_, stamp, _ := strings.Cut(serial, " ")
				record[index] = before + " " + stamp
			}
		}
		return record
	}
	basisAlone := newChangedSetRig(t)
	leaveOnlyBasisOwed(t, basisAlone)
	startedSettler(t, basisAlone, "a settler that does not stop").pass(poolguard.WithTransactionTracking(t.Context()))

	for _, row := range []struct {
		name    string
		parts   int
		prepare func(t *testing.T, rig *checkStatesRig)
		want    []string
	}{
		{"inside a head", 1, nil, recordOf(whole)},
		{"after a head's last state", 2, nil, recordOf(whole)},
		{"in a settle that only basis_owed owes", 1, leaveOnlyBasisOwed, recordOf(basisAlone)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newChangedSetRig(t)
			if row.prepare != nil {
				row.prepare(t, rig)
			}
			owed := func() string {
				t.Helper()
				var basis string
				if err := rig.database.Pool.QueryRow(testwait.Context(t), `
					select coalesce(basis_owed::text, '') from check_state_serials where issue_key = $1`, rig.issue).Scan(&basis); err != nil {
					t.Fatalf("read what %s owes: %v", rig.issue, err)
				}
				return fmt.Sprintf("marks %v, basis_owed %q", markIDs(marksHeld(t, rig.database, rig.issue)), basis)
			}
			owedBefore := owed()
			if written := len(settleParts(t, rig, startedSettler(t, rig, "a settler that stops"), row.parts)); written != 50*row.parts {
				t.Fatalf("the settle that stopped after %d parts published %d events, want %d", row.parts, written, 50*row.parts)
			}
			if left := owed(); left != owedBefore {
				t.Errorf("the settle that stopped left %s, want what was owed before it: %s", left, owedBefore)
			}
			for _, gone := range []struct {
				head  int
				check string
			}{{partsLeft, "a01"}, {partsLeft, "removed"}, {partsReadyBeforeToo, "removed"}} {
				if _, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, partsHead(gone.head), gone.check); !held {
					t.Errorf("the row of %s at head %d went before its head's turn", gone.check, gone.head)
				}
			}
			if _, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, partsHead(partsStillEmpty), "removed"); held {
				t.Errorf("the row of the check that left head %d stayed after the list that does not name it was stored", partsStillEmpty)
			}
			if !holdsPublishedSet(t, rig.database, rig.issue, ciJobRepository, partsHead(partsLeft)) {
				t.Error("the set of the head that left went before the last part")
			}

			startedSettler(t, rig, "a settler that starts again").pass(poolguard.WithTransactionTracking(t.Context()))
			wantSameRecord(t, "once it ran again", recordOf(rig), row.want)
		})
	}
}

func leaveNothingOwed(t *testing.T, rig *checkStatesRig) {
	t.Helper()
	rig.exec(t, `delete from check_states_owed where issue_key = $1`, rig.issue)
	rig.exec(t, `delete from check_state_pull_scope_owed where issue_key = $1`, rig.issue)
	rig.exec(t, `update check_states set event_seq = 1 where issue_key = $1 and event_seq = 0`, rig.issue)
	rig.exec(t, `update check_state_sets set verification_serial = 1 where issue_key = $1 and verification_serial is null`, rig.issue)
	rig.exec(t, `update check_state_serials set verification_serial = null, basis_owed = null, parent_verification_owed = null where issue_key = $1`, rig.issue)
	wantOwed(t, rig, "with every cause removed", false)
}

func leaveOnlyBasisOwed(t *testing.T, rig *checkStatesRig) {
	t.Helper()
	leaveNothingOwed(t, rig)
	approveVersion(t, rig.handler, rig.verification, "alice", 2)
	rig.exec(t, `delete from check_states_owed where issue_key = $1`, rig.issue)
	wantOwed(t, rig, "once version 2 is approved", true)
}

func wantOwed(t *testing.T, rig *checkStatesRig, when string, want bool) {
	t.Helper()
	if owed, err := holdsCheckStatesToPublish(t.Context(), rig.database.Pool, rig.issue); err != nil || owed != want {
		t.Fatalf("%s: a settle of %s is owed = %v, %v; want %v", when, rig.issue, owed, err, want)
	}
}

func settleParts(t *testing.T, rig *checkStatesRig, settler *checkStatesSettler, parts int) []checkStatesEvent {
	t.Helper()
	ctx, stop := context.WithCancel(poolguard.WithTransactionTracking(t.Context()))
	defer stop()
	settler.hooks.afterPart = func(string) {
		if parts--; parts == 0 {
			stop()
		}
	}
	defer func() { settler.hooks.afterPart = nil }()
	before := lastEventID(t, rig.database)
	settler.settle(ctx, rig.issue)
	return checkStateEventsAfter(t, rig.database, before)
}

func settleOnePart(t *testing.T, rig *checkStatesRig) {
	t.Helper()
	written := settleParts(t, rig, startedSettler(t, rig, "a settler that stops after one part"), 1)
	if len(written) != 50 || len(eventsAt(written, ciJobRepository, partsHead(partsMadeReady))) != 10 {
		t.Fatalf("precondition: the settle that stopped published %v, want 50 events, the last 10 at head %d", eventLines(written), partsMadeReady)
	}
}

func TestChecksThatChangeBackAfterASettleStoppedInsideAHeadAreSentAgain(t *testing.T) {
	t.Parallel()
	rig := newChangedSetRig(t)
	settleOnePart(t, rig)
	stopped := lastEventID(t, rig.database)
	rig.upload(t, rig.issue, partsBlocks("a01", "removed"))
	startedSettler(t, rig, "the next settler").pass(poolguard.WithTransactionTracking(t.Context()))
	sent := eventsAt(checkStateEventsAfter(t, rig.database, stopped), ciJobRepository, partsHead(partsMadeReady))
	if len(sent) == 0 {
		t.Fatalf("the next settle sent nothing at head %d, whose readers hold the list that changed back", partsMadeReady)
	}
	if list := sent[len(sent)-1].Payload.Checks; !sameStringSet(list, []string{"a01", "removed"}) {
		t.Errorf("the next settle's last event at head %d names the checks %v, want a01 and removed", partsMadeReady, list)
	}
}

func TestAFailingCheckThatComesBackAfterASettleStoppedIsSentAgain(t *testing.T) {
	t.Parallel()
	const inside, finished = 2, 1
	rig := newCheckStatesRig(t, partsBlocks("gone", "n01", "n02", "n03"))
	rig.settler.schedule.part = 6
	for head := finished; head <= 3; head++ {
		writeHead(t, rig.database, ciJobRepository, 100+head, partsHead(head), "open", rig.issue)
		storeResults(t, rig, "gone", "fail", partsHead(head))
	}
	settleOwed(t, rig)

	four := []string{"n01", "n02", "n03", "n04"}
	rig.upload(t, rig.issue, partsBlocks(four...))
	for head := finished; head <= 3; head++ {
		storeResults(t, rig, "n%", "pass", partsHead(head))
	}
	first := settleParts(t, rig, rig.settler, 1)
	if len(eventsAt(first, ciJobRepository, partsHead(finished))) != 4 || len(eventsAt(first, ciJobRepository, partsHead(inside))) != 2 {
		t.Fatalf("precondition: the settle that stopped published %v, want head %d whole and 2 states of head %d", eventLines(first), finished, inside)
	}

	rig.upload(t, rig.issue, partsBlocks(append(four, "gone")...))
	published := settleOwed(t, rig)
	for _, head := range []int{finished, inside} {
		sent := eventsOfCheck(published, "gone", partsHead(head))
		wantEvents(t, fmt.Sprintf("the check that came back at head %d", head), sent, stateWant{"gone", partsHead(head), "no", "fail"})
		wantQuiet(t, fmt.Sprintf("its failure at head %d", head), sent, false)
	}
}

func TestANewHeadsShorterListIsSentWhileCICannotBeRead(t *testing.T) {
	t.Parallel()
	ci := checkStatesBlock("c1", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "CI runs the unit tests.") + "\n"
	rig := newCheckStatesRig(t, ci+partsBlocks("n01", "n02", "n03", "n04"))
	rig.settler.schedule.part = 3
	rig.settler.evidence = unreadCI{Reader: rig.settler.evidence}
	writeHead(t, rig.database, ciJobRepository, 101, partsHead(1), "open", rig.issue)
	if sent := settleParts(t, rig, rig.settler, 1); len(sent) != 3 {
		t.Fatalf("precondition: the settle that stopped inside the new head published %v, want 3 states", eventLines(sent))
	}

	rig.upload(t, rig.issue, ci+partsBlocks("n01", "n02", "n03"))
	published := settleOwed(t, rig)
	if len(published) == 0 || !sameStringSet(published[len(published)-1].Payload.Checks, []string{"c1", "n01", "n02", "n03"}) {
		t.Errorf("while CI cannot be read the next settle published %v, want the list without n04", eventLines(published))
	}
}

func TestAHeadThatBecomesReadyAcrossAStoppedSettleWakesItsFollowers(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, partsBlocks("failing", "reworded"))
	rig.settler.schedule.part = 1
	writeHead(t, rig.database, ciJobRepository, 101, partsHead(1), "open", rig.issue)
	storeResults(t, rig, "failing", "fail", partsHead(1))
	storeResults(t, rig, "reworded", "pass", partsHead(1))
	settleOwed(t, rig)

	added := partsBlocks("added")
	rig.upload(t, rig.issue, added+checkStatesBlock("reworded", ciCheckOrdinary, "The server keeps another rule."))
	storeResults(t, rig, "added", "pass", partsHead(1))
	sent := settleParts(t, rig, rig.settler, 1)
	wantEvents(t, "the settle that stopped before the reworded check", sent, stateWant{"added", partsHead(1), "yes", ""})
	rig.upload(t, rig.issue, added)
	sent = append(sent, settleOwed(t, rig)...)
	if list := sent[len(sent)-1].Payload.Checks; !slices.Equal(list, []string{"added"}) {
		t.Fatalf("precondition: the last event names the checks %v, want the one that passes", list)
	}
	if !slices.ContainsFunc(sent, func(event checkStatesEvent) bool { return !event.Payload.Quiet }) {
		t.Errorf("the head became ready, and each of its events is quiet: %v", eventLines(sent))
	}
}

func TestAListThatNoEventCarriedGoesOutOnceAcrossAStoppedSettle(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, partsBlocks("n01", "n02"))
	rig.settler.schedule.part = 1
	writeHead(t, rig.database, ciJobRepository, 101, partsHead(1), "open", rig.issue)
	settleOwed(t, rig)
	rig.exec(t, `update check_state_sets set event_seq = 0 where issue_key = $1`, rig.issue)

	storeResults(t, rig, "n%", "pass", partsHead(1))
	wantEvents(t, "the settle that stopped before n02", settleParts(t, rig, rig.settler, 1), stateWant{"n01", partsHead(1), "yes", ""})
	rig.exec(t, `delete from check_results where check_issue_key = $1 and check_block_id = 'n02'`, rig.issue)
	rig.owe(t, rig.issue)
	if again := settleOwed(t, rig); len(again) != 0 {
		t.Errorf("with n02's result taken back, the next settle published %v, want nothing", eventLines(again))
	}
}

func TestASetWithNoStampThatASettleStoppedInsideOfIsStillOwed(t *testing.T) {
	t.Parallel()
	rig := newChangedSetRig(t)
	after := lastEventID(t, rig.database)
	leaveNothingOwed(t, rig)
	rig.exec(t, `update check_state_sets set verification_serial = null where issue_key = $1 and head_sha = $2`, rig.issue, partsHead(partsMadeReady))
	settleOnePart(t, rig)
	wantOwed(t, rig, "after a stop inside the head whose set has no stamp", true)
	startedSettler(t, rig, "the next settler").pass(poolguard.WithTransactionTracking(t.Context()))
	wantEachStateOnce(t, rig, after, partsChangedStates-1)
	wantOwed(t, rig, "after the next settle", false)
}

func wantEachStateOnce(t *testing.T, rig *checkStatesRig, after int64, want int) {
	t.Helper()
	times := map[string]int{}
	for _, event := range checkStateEventsAfter(t, rig.database, after) {
		times[event.check()+"@"+event.Payload.Head]++
	}
	if len(times) != want {
		t.Errorf("after the next settle %d states are published, want %d", len(times), want)
	}
	for state, published := range times {
		if published != 1 {
			t.Errorf("%s was published %d times, want once", state, published)
		}
	}
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Errorf("the next settle left %d marks, want none", left)
	}
}

func TestEachPartOfASettleWaitsForItsTurnWithoutAConnection(t *testing.T) {
	t.Parallel()
	const states = 6
	owned := func(t *testing.T) (*checkStatesRig, func(ctx context.Context) error, *checkStatesSettler) {
		rig := newManyHeadsRig(t, 2, 3)
		settler := startedSettler(t, rig, "a settler that waits")
		settler.schedule.part = 2
		return rig, func(ctx context.Context) error {
			if ran, failed, owed := settler.settle(poolguard.WithTransactionTracking(ctx), rig.issue); !ran || failed || owed {
				return fmt.Errorf("the settle answered ran=%v failed=%v owed=%v", ran, failed, owed)
			}
			return nil
		}, settler
	}
	requireOnce := func(t *testing.T, rig *checkStatesRig, after int64, published <-chan model.Event) {
		t.Helper()
		wantEachStateOnce(t, rig, after, states)
		if sent := len(published); sent != states {
			t.Errorf("the broker's subscriber holds %d events, want each of the %d states once", sent, states)
		}
	}
	t.Run("the first", func(t *testing.T) {
		t.Parallel()
		rig, settle, _ := owned(t)
		published, unsubscribe := rig.served.deps.Events.Subscribe()
		defer unsubscribe()
		after := lastEventID(t, rig.database)
		storetest.RequireWaitWithoutConnection(t, rig.database, store.IssueOwner(rig.issue), "the settle", settle)
		requireOnce(t, rig, after, published)
	})
	t.Run("a later one", func(t *testing.T) {
		t.Parallel()
		rig, settle, settler := owned(t)
		published, unsubscribe := rig.served.deps.Events.Subscribe()
		defer unsubscribe()
		after := lastEventID(t, rig.database)
		busy := make(chan pgx.Tx, 1)
		parts := 0
		settler.hooks.afterPart = func(string) {
			if parts++; parts != 1 {
				return
			}
			holder, err := rig.database.Pool.BeginInTurn(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
				return store.LockOwner(ctx, tx, store.IssueOwner(rig.issue))
			})
			if err != nil {
				t.Errorf("hold the turn of %s after the first part: %v", rig.issue, err)
			}
			busy <- holder
		}
		settled := make(chan error, 1)
		go func() { settled <- settle(context.Background()) }()
		holder := testwait.Receive(t, "a write to take the issue after the first part", busy)
		if holder == nil {
			t.FailNow()
		}
		defer holder.Rollback(context.Background())
		testwait.Until(t, "the second part to wait in memory with no connection", func() (string, bool) {
			waiting, connections := rig.database.Pool.WritersInMemoryForTest(), rig.database.Pool.Stat().AcquiredConns()
			return fmt.Sprintf("%d writers wait in memory, and the holder and others use %d connections", waiting, connections),
				waiting == 1 && connections == 1
		})
		if sent := len(published); sent != settler.schedule.part {
			t.Errorf("the settle published %d events before its second part, want the %d of the first", sent, settler.schedule.part)
		}
		if err := holder.Rollback(context.Background()); err != nil {
			t.Fatalf("end the write that holds %s: %v", rig.issue, err)
		}
		if err := testwait.Receive(t, "the settle to end once the issue is free", settled); err != nil {
			t.Fatal(err)
		}
		requireOnce(t, rig, after, published)
	})
}

// TestASettleStopsOnceItLostItsLeaseOrItsSerialMoved: between two parts of a settle another process
// takes the issue's lease, or another settle moves the serial. The settle stops with its first part
// published, and the next one publishes each state that is left once. Only a settler writes the
// serial, and one that lost its lease is refused before the serial is read, so the serial's row is
// for a server of a release whose settler does not fence its writes, which runs beside this one
// during a deploy.
func TestASettleStopsOnceItLostItsLeaseOrItsSerialMoved(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		disturb func(t *testing.T, rig *checkStatesRig)
	}{
		{"another process took its lease", func(t *testing.T, rig *checkStatesRig) {
			lease := checkStatesLeasePrefix + rig.issue
			dutytest.LoseLease(t, rig.database.Pool, lease)
			if !duty.ExclusiveFenced(t.Context(), nil, rig.newSettler(t, "the lease's next holder").leases, lease, time.Time{}, 0, func(context.Context) {}) {
				t.Fatalf("no other process could take the lease of %s", rig.issue)
			}
		}},
		{"another settle moved the serial", func(t *testing.T, rig *checkStatesRig) {
			rig.exec(t, `update check_state_serials set serial = serial + 1 where issue_key = $1`, rig.issue)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newChangedSetRig(t)
			settler := startedSettler(t, rig, "a settler that is disturbed")
			parts := 0
			settler.hooks.afterPart = func(string) {
				if parts++; parts == 1 {
					row.disturb(t, rig)
				}
			}
			published, unsubscribe := rig.served.deps.Events.Subscribe()
			defer unsubscribe()
			marks, after := markIDs(marksHeld(t, rig.database, rig.issue)), lastEventID(t, rig.database)
			if _, failed, _ := settler.settle(poolguard.WithTransactionTracking(t.Context()), rig.issue); !failed {
				t.Error("the disturbed settle answered no failure, want one that says that it stopped")
			}
			if written := len(checkStateEventsAfter(t, rig.database, after)); written != 50 {
				t.Errorf("the disturbed settle published %d events, want the 50 of its first part", written)
			}
			if sent := len(published); sent != 50 {
				t.Errorf("the broker's subscriber holds %d events, want the 50 of the part that committed", sent)
			}
			if left := markIDs(marksHeld(t, rig.database, rig.issue)); !slices.Equal(left, marks) {
				t.Errorf("the disturbed settle left the marks %v, want %v", left, marks)
			}

			startedSettler(t, rig, "the next settler").pass(poolguard.WithTransactionTracking(t.Context()))
			wantEachStateOnce(t, rig, after, partsChangedStates)
		})
	}
}

func TestAWriteBetweenTwoPartsIsPublishedInTheNextRound(t *testing.T) {
	t.Parallel()
	rig := newChangedSetRig(t)
	head := partsHead(partsReadyBeforeToo)
	parts := 0
	rig.settler.hooks.afterPart = func(string) {
		if parts++; parts == 1 {
			eachHeadResult(t, rig.handler, rig.issue, "n05", "tester", "fail", head)
		}
	}
	published := eventsOfCheck(settleBy(t, rig, rig.settler), "n05", head)
	wantEvents(t, "n05, whose fail came after the settle computed its pass", published,
		stateWant{"n05", head, "yes", ""}, stateWant{"n05", head, "unknown", "pass_and_fail"})
	wantPublishedIsComputed(t, "after the next round", rig, "n05", head)
}

func TestARowRefusedForGoodInALaterPartLeavesThePartsBeforeItPublished(t *testing.T) {
	t.Parallel()
	rig := newChangedSetRig(t)
	rig.exec(t, `
		create function refuse_check_state() returns trigger language plpgsql as $$
		begin
			raise exception 'refused by the test' using errcode = 'check_violation';
		end $$`)
	rig.exec(t, fmt.Sprintf(`create trigger refuse_check_state before insert on check_states
		for each row when (new.check_block_id = 'n05' and new.head_sha = '%s') execute function refuse_check_state()`, partsHead(partsReadyBefore)))
	tracked := poolguard.WithTransactionTracking(t.Context())
	started := func(caller string) (*checkStatesSettler, *int) {
		settler, computed := startedSettler(t, rig, caller), new(int)
		settler.hooks.afterCompute = func(string) { *computed++ }
		return settler, computed
	}
	after := lastEventID(t, rig.database)
	wantFirstPartAlone := func(when string) {
		t.Helper()
		if written := len(checkStateEventsAfter(t, rig.database, after)); written != 50 {
			t.Fatalf("%s: %d events are published, want the 50 of the part before the refused row's", when, written)
		}
		if left := marksOf(t, rig.database, rig.issue); left != 0 {
			t.Fatalf("%s: %d marks are left, want none", when, left)
		}
	}

	first, firstComputed := started("a settler that is refused")
	if ran, failed, owed := first.settle(tracked, rig.issue); !ran || failed || owed {
		t.Fatalf("the refused settle answered ran=%v failed=%v owed=%v, want ran, no failure and nothing owed", ran, failed, owed)
	}
	wantFirstPartAlone("after the refused settle")
	second, secondComputed := started("a settler that starts later")
	for range 2 {
		first.pass(tracked)
		second.pass(tracked)
	}
	wantFirstPartAlone("after two passes of each settler")
	if *firstComputed != 1 || *secondComputed != 1 {
		t.Errorf("the refused issue was settled %d times by the first settler and %d by the second, want once by each", *firstComputed, *secondComputed)
	}

	rig.exec(t, `drop trigger refuse_check_state on check_states`)
	rig.owe(t, rig.issue)
	first.pass(tracked)
	wantEachStateOnce(t, rig, after, partsChangedStates)
	if owed, err := holdsCheckStatesToPublish(t.Context(), rig.database.Pool, rig.issue); err != nil || owed {
		t.Errorf("once Postgres takes the row the issue still has states to publish = %v, %v; want none", owed, err)
	}
}

func TestASettleInPartsKeepsTheStatesOfAHeadWhoseCIReadFailed(t *testing.T) {
	t.Parallel()
	const heads, checks, readRerun, unread = 4, 20, 2, 3
	jobs := []struct{ check, job string }{{"c1", checkStatesJob}, {"c2", "acme-lint"}}
	var ciBlocks strings.Builder
	for _, ci := range jobs {
		ciBlocks.WriteString(checkStatesBlock(ci.check, ciCheckOrdinary+` ci_check="`+ci.job+`"`, "CI runs "+ci.job+".") + "\n")
	}
	rig := newCheckStatesRig(t, ciBlocks.String())
	for n := 1; n <= heads; n++ {
		for index, ci := range jobs {
			rig.ci.webhook(ciJobRepository, partsHead(n), ci.job, int64(900+10*n+index), "completed", "success", ciRunCompletedAt)
		}
		writeHead(t, rig.database, ciJobRepository, 100+n, partsHead(n), "open", rig.issue)
	}
	if baseline := settleOwed(t, rig); len(baseline) != heads*len(jobs) {
		t.Fatalf("the settle before the change published %v, want the success of %d jobs at %d heads", eventLines(baseline), len(jobs), heads)
	}
	keptBefore := storedSeqs(t, rig, partsHead(unread))

	rig.upload(t, rig.issue, ciBlocks.String()+partsBlocks(numberedChecks(checks)...))
	var changed []stateWant
	for n := 1; n <= heads; n++ {
		storeResults(t, rig, "n%", "fail", partsHead(n))
		for _, check := range numberedChecks(checks) {
			changed = append(changed, stateWant{check, partsHead(n), "no", "fail"})
		}
	}
	rerunAt := ciTime(t, ciRunCompletedAt).Add(5 * time.Minute).Format(time.RFC3339)
	for _, n := range []int{readRerun, unread} {
		rig.ci.webhook(ciJobRepository, partsHead(n), checkStatesJob, int64(1900+n), "completed", "failure", rerunAt)
	}
	changed = append(changed, stateWant{"c1", partsHead(readRerun), "no", "fail"})

	evidence := rig.settler.evidence
	rig.settler.evidence = unreadCI{Reader: evidence, head: partsHead(unread)}
	marks, after := markIDs(marksHeld(t, rig.database, rig.issue)), lastEventID(t, rig.database)
	parts := 0
	rig.settler.hooks.afterPart = func(string) {
		parts++
		if held := markIDs(marksHeld(t, rig.database, rig.issue)); !slices.Equal(held, marks) {
			t.Errorf("before the last part the marks are %v, want %v and no retry mark", held, marks)
		}
	}
	began := databaseNow(t, rig.database.Pool)
	published := settleOwed(t, rig)
	ended := databaseNow(t, rig.database.Pool)
	rig.settler.hooks.afterPart = nil
	wantEventSet(t, "while one head's CI is not read", published, changed...)
	if most := mostEventsOfATransaction(t, rig.database, after); parts != 1 || most != 50 {
		t.Errorf("the settle committed %d parts before its last and at most %d events in one, want 1 and 50", parts, most)
	}
	keptAfter := storedSeqs(t, rig, partsHead(unread))
	for _, ci := range jobs {
		row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, partsHead(unread), ci.check)
		if !held || row.state != "yes" || keptAfter[ci.check] != keptBefore[ci.check] {
			t.Errorf("%s at the head whose CI was not read is %+v (held %v) from event %d, want its pass from event %d",
				ci.check, row, held, keptAfter[ci.check], keptBefore[ci.check])
		}
	}
	retry := marksHeld(t, rig.database, rig.issue)
	wantRetryDuring(t, retry, began, ended, rig.settler.schedule.retry)

	rig.settler.evidence = evidence
	rig.exec(t, `update check_states_owed set due_at = now() where id = $1`, retry[0].id)
	wantEvents(t, "once the head's CI is read", settleOwed(t, rig), stateWant{"c1", partsHead(unread), "no", "fail"})
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Errorf("the settle after the recovery left %d marks, want none", left)
	}
}

func TestTheRowsOfWhatLeftAnIssueGoInOneStatementOfEachTable(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	for n := 1; n <= 4; n++ {
		writeHead(t, rig.database, ciJobRepository, 100+n, partsHead(n), "open", rig.issue)
	}
	settleOwed(t, rig)
	for n := 2; n <= 4; n++ {
		writeHead(t, rig.database, ciJobRepository, 100+n, partsHead(n), "closed", rig.issue)
	}
	settler, statements := rig.countedSettler(t, "a counted settle")
	since := statements.mark()
	if events := settleBy(t, rig, settler); len(events) != 0 {
		t.Fatalf("three heads that left published %v, want nothing", eventLines(events))
	}
	if heads := publishedHeads(t, rig.database, rig.issue); !slices.Equal(heads, []string{ciJobRepository + "@" + partsHead(1)}) {
		t.Errorf("the published heads are %v, want the one that stayed", heads)
	}
	for n := 2; n <= 4; n++ {
		wantNoStateAt(t, "a head that left", rig.database, rig.issue, ciJobRepository, partsHead(n), "k1", "k2")
	}
	for _, table := range []string{"check_states", "check_state_sets"} {
		if sent := statements.count(since, "delete from "+table+" ", rig.issue); sent != 1 {
			t.Errorf("the settle sent %d deletes of %s, want one for all three heads", sent, table)
		}
	}
}

//nolint:paralleltest // logtest.SetDefault changes the process's default logger
func TestASettleLogsHowLongItHeldTheLogAndWhyItsCIReadFailed(t *testing.T) {
	var lines logtest.Recorder
	logtest.SetDefault(t, &lines)
	const heads = 26
	rig := newCheckStatesRig(t, checkStatesWithCI)
	for n := 1; n <= heads; n++ {
		writeHead(t, rig.database, ciJobRepository, 100+n, partsHead(n), "open", rig.issue)
	}
	rig.served.deps.CIEvidence = failingCIReader{err: errors.New("the CI record's tables do not answer")}
	published := settleBy(t, rig, rig.newSettler(t, "a settler with no CI record"))

	attrsOf := func(message string) map[string]slog.Value {
		attrs := map[string]slog.Value{}
		for _, record := range lines.Records() {
			if record.Message == message {
				record.Attrs(func(attr slog.Attr) bool {
					attrs[attr.Key] = attr.Value
					return true
				})
			}
		}
		return attrs
	}
	settled, unread := attrsOf("dispatch: check states settled"), attrsOf("dispatch: check states CI read failed")
	for _, want := range []struct {
		field string
		value int64
	}{{"events", int64(len(published))}, {"heads", heads}, {"parts", 2}} {
		if got, held := settled[want.field]; !held || got.Int64() != want.value {
			t.Errorf("the settle's line says %s=%v, want %d", want.field, got, want.value)
		}
	}
	longest := settled["longest_transaction"]
	if longest.Kind() != slog.KindDuration || longest.Duration() <= 0 || longest.Duration() > time.Hour {
		t.Errorf("the settle's line says longest_transaction=%v, want how long its longest transaction took", longest)
	}
	t.Logf("the longest transaction of a settle of %d events took %v", len(published), longest)
	if failure := unread["error"].String(); !strings.Contains(failure, "the CI record's tables do not answer") {
		t.Errorf("the settle's warning says error=%q, want the error of the failed read", failure)
	}
}
