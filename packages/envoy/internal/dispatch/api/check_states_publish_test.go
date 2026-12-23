// check_states_publish_test.go holds what the settler publishes (check_states.go): one state of
// each `before_merge` check at each open head, one check.state_changed event for each change of a
// state and none where nothing changed, the payload each event carries, the set form of a head
// whose set of checks moved, and the serial. The rig is check_states_test.go's.
package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/envoy/testcheckout"
)

// TestAStateEventIsPublishedForEachCheckAtEachOpenHead: ACME-1 has the open pull requests #70 at
// H1 and #71 at H3. When the two heads appear, the settler publishes one state of each check at
// each head: no, for no_result. Then the tester records a fail of k1 at H1, and one more event
// comes: k1 at H1, no, for fail. It fails at a settler that appends no check.state_changed.
func TestAStateEventIsPublishedForEachCheckAtEachOpenHead(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	if events := settleOwed(t, rig); len(events) != 0 {
		t.Fatalf("with no open head, the settler published %v, want nothing", eventLines(events))
	}
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	writeHead(t, rig.database, ciJobRepository, 71, eachHeadH3, "open", rig.issue)
	wantEventSet(t, "the two heads appear", settleOwed(t, rig),
		stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"},
		stateWant{"k1", eachHeadH3, "no", "no_result"}, stateWant{"k2", eachHeadH3, "no", "no_result"})

	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "fail", eachHeadH1)
	wantEvents(t, "the tester's fail of k1 at H1", settleOwed(t, rig), stateWant{"k1", eachHeadH1, "no", "fail"})
}

// TestAPushShowsAFollowerNoCheckThatHoldsNoResult: ACME-1's Verification document holds five
// `before_merge` checks, and its pull request #70 opens at H1, where the implementer passes k1. A
// push moves #70 to H2, and the settle publishes the five checks' states at H2, each no for
// no_result: every one of them is quiet as the outbox puts it on the wire (events.Quiet of the
// payload the log stored), so a session that follows ACME-1's topic, its owner among them, is shown
// none of them as a card. Then the tester's pass of k1 at H2 and fail of k2 there each publish one
// event, and neither is quiet. It fails at a settler that marks no state of no result quiet, where
// the push shows a follower all five events.
func TestAPushShowsAFollowerNoCheckThatHoldsNoResult(t *testing.T) {
	t.Parallel()
	checks := []string{"k1", "k2", "k3", "k4", "k5"}
	var verification strings.Builder
	for _, check := range checks {
		verification.WriteString(checkStatesBlock(check, ciCheckOrdinary, "The server keeps the rule "+check+" names.") + "\n")
	}
	rig := newCheckStatesRig(t, verification.String())
	pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
	settleOwed(t, rig)
	eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
	wantEvents(t, "the implementer's pass of k1 at H1", settleOwed(t, rig), stateWant{"k1", eachHeadH1, "yes", ""})

	pushHead(t, rig.database, ciJobRepository, 70, eachHeadH1, eachHeadH2, rig.issue, formerSecond(10))
	pushed := settleOwed(t, rig)
	reset := make([]stateWant, 0, len(checks))
	for _, check := range checks {
		reset = append(reset, stateWant{check, eachHeadH2, "no", "no_result"})
	}
	wantEventSet(t, "the push to H2", pushed, reset...)
	if shown := shownToFollowers(t, pushed); len(shown) != 0 {
		t.Fatalf("the push to H2 shows a follower of %s %d of its %d events, want none: %v", rig.issue, len(shown), len(pushed), eventLines(shown))
	}

	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH2)
	eachHeadResult(t, rig.handler, rig.issue, "k2", "tester", "fail", eachHeadH2)
	tested := settleOwed(t, rig)
	wantEventSet(t, "the tester's pass of k1 and fail of k2 at H2", tested,
		stateWant{"k1", eachHeadH2, "yes", ""}, stateWant{"k2", eachHeadH2, "no", "fail"})
	if shown := shownToFollowers(t, tested); len(shown) != len(tested) {
		t.Fatalf("the tester's results at H2 show a follower %d of their %d events, want each: %v", len(shown), len(tested), eventLines(shown))
	}
}

// TestAVersionThatAddsACheckShowsAFollowerNoStateOfNoResult: ACME-1's Verification document holds
// k1 and k2, its pull requests #70 at H1, #71 at H3 and #72 at H4 are open, each head holds the
// states of both, and the implementer has passed k1 at H1. One version of the document adds k3,
// removes k2 and moves k1's words. The settle publishes k3's state at each of the three heads, no
// for no_result, each naming the head's new set of checks, [k1 k3], with no set form beside it,
// and the log holds each of them, but each is quiet as the outbox puts it on the wire, so a
// session that follows ACME-1's topic, its owner among them, is shown none of them as a card: no
// head became ready, since each waits on k3. The same settle takes back the implementer's pass of
// k1 at H1, and that event is shown. Then the tester's pass of k3 at H3 publishes one event, which
// is shown too. It fails at a settler that shows the state of no result of a check added at a head
// that holds states, where one version shows a follower one card for each open head.
func TestAVersionThatAddsACheckShowsAFollowerNoStateOfNoResult(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	writeHead(t, rig.database, ciJobRepository, 71, eachHeadH3, "open", rig.issue)
	writeHead(t, rig.database, ciJobRepository, 72, eachHeadH4, "open", rig.issue)
	eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
	settleOwed(t, rig)

	rig.upload(t, rig.issue, checkStatesBlock("k1", ciCheckOrdinary, "The server records a result against a check, named by its block id.")+"\n"+
		checkStatesBlock("k3", ciCheckOrdinary, "The server answers a read of one check."))
	versioned := settleOwed(t, rig)
	wantEventSet(t, "the version that adds k3, removes k2 and moves k1's words", versioned,
		stateWant{"k1", eachHeadH1, "no", "no_result"},
		stateWant{"k3", eachHeadH1, "no", "no_result"}, stateWant{"k3", eachHeadH3, "no", "no_result"}, stateWant{"k3", eachHeadH4, "no", "no_result"})
	added := slices.DeleteFunc(slices.Clone(versioned), func(event checkStatesEvent) bool { return event.check() != "k3" })
	for _, event := range added {
		if !slices.Equal(event.Payload.Checks, []string{"k1", "k3"}) {
			t.Fatalf("the event %s names the checks %v, want [k1 k3]", event.line(), event.Payload.Checks)
		}
	}
	wantQuiet(t, "k3 added at the three heads", added, true, true, true)
	wantQuiet(t, "the implementer's pass of k1 at H1 taken back", eventsOfCheck(versioned, "k1", eachHeadH1), false)

	eachHeadResult(t, rig.handler, rig.issue, "k3", "tester", "pass", eachHeadH3)
	tested := settleOwed(t, rig)
	wantEvents(t, "the tester's pass of k3 at H3", tested, stateWant{"k3", eachHeadH3, "yes", ""})
	wantQuiet(t, "the tester's pass of k3 at H3", tested, false)
}

// TestAVersionThatRemovesACheckShowsAFollowerOnlyAHeadItMadeReady: ACME-1's Verification document
// holds k1, k2 and k3, and its pull requests #70 at H1, #71 at H3 and #72 at H4 are open. At H1
// k1 and k2 pass and k3 fails; at H3 k1 passes, k2 holds no result and k3 fails; at H4 all three
// pass. A version of the document removes k3, and the settle publishes the set form of each of
// the three heads, [k1 k2], and deletes k3's state there; the log holds each set form. Only H1's
// is shown, since the removal made H1 ready: every state it still holds is yes, and k3, which it
// lost, failed there. H3's is quiet, since k2 still holds no result there, and so is H4's, which
// was ready before the version as after it. A session that follows ACME-1's topic is shown one
// card, not one for each open head. It fails at a settler that shows the set form of every head
// whose set lost a check.
func TestAVersionThatRemovesACheckShowsAFollowerOnlyAHeadItMadeReady(t *testing.T) {
	t.Parallel()
	threeChecks := checkStatesTwoChecks + "\n" + checkStatesBlock("k3", ciCheckOrdinary, "The server answers a read of one check.")
	rig := newCheckStatesRig(t, threeChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	writeHead(t, rig.database, ciJobRepository, 71, eachHeadH3, "open", rig.issue)
	writeHead(t, rig.database, ciJobRepository, 72, eachHeadH4, "open", rig.issue)
	for _, result := range []struct{ check, verdict, head string }{
		{"k1", "pass", eachHeadH1}, {"k2", "pass", eachHeadH1}, {"k3", "fail", eachHeadH1},
		{"k1", "pass", eachHeadH3}, {"k3", "fail", eachHeadH3},
		{"k1", "pass", eachHeadH4}, {"k2", "pass", eachHeadH4}, {"k3", "pass", eachHeadH4},
	} {
		eachHeadResult(t, rig.handler, rig.issue, result.check, "tester", result.verdict, result.head)
	}
	settleOwed(t, rig)

	rig.upload(t, rig.issue, checkStatesTwoChecks)
	removed := settleOwed(t, rig)
	wantEventSet(t, "the version that removes k3", removed,
		stateWant{"", eachHeadH1, "", ""}, stateWant{"", eachHeadH3, "", ""}, stateWant{"", eachHeadH4, "", ""})
	for _, event := range removed {
		if !slices.Equal(event.Payload.Checks, []string{"k1", "k2"}) {
			t.Fatalf("the set form %s names the checks %v, want [k1 k2]", event.line(), event.Payload.Checks)
		}
	}
	if _, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH3, "k3"); held {
		t.Fatal("the state of k3 at H3, which the document no longer holds, is still published")
	}
	wantQuiet(t, "H1, which the removal made ready", eventsOfCheck(removed, "", eachHeadH1), false)
	wantQuiet(t, "H3, where k2 still holds no result", eventsOfCheck(removed, "", eachHeadH3), true)
	wantQuiet(t, "H4, ready before the version as after it", eventsOfCheck(removed, "", eachHeadH4), true)
}

// TestAVersionThatSwapsACheckShowsAFollowerAHeadItMadeReady: ACME-1's Verification document holds
// k1 and k2, its pull requests #70 at H1 and #71 at H3 are open, and the CI job k3 will name has
// succeeded at both. The tester passes k1 at both heads and k2 at H3 alone. A version replaces k2
// with k3, a check CI proves, so k3's first state at each head is yes. At H1 that version made the
// head ready: k1 and k3 are yes, and k2, which it lost, held no result. So k3's event at H1, which
// carries H1's new set, is shown. At H3, ready before the version as after it, k3's yes is quiet.
// It fails at a settler that marks an added check's yes quiet without asking whether the same
// version's removal made the head ready.
func TestAVersionThatSwapsACheckShowsAFollowerAHeadItMadeReady(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	owner, name, _ := strings.Cut(ciJobRepository, "/")
	at := time.Now().UTC().Format(time.RFC3339)
	rig.ci.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "completed", "success", at)
	rig.ci.webhook(owner, name, 71, eachHeadH3, checkStatesJob, 902, "completed", "success", at)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	writeHead(t, rig.database, ciJobRepository, 71, eachHeadH3, "open", rig.issue)
	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH3)
	eachHeadResult(t, rig.handler, rig.issue, "k2", "tester", "pass", eachHeadH3)
	settleOwed(t, rig)

	rig.upload(t, rig.issue, checkStatesBlock("k1", ciCheckOrdinary, "The server records a result against a check.")+"\n"+
		checkStatesBlock("k3", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "CI builds the server at the head."))
	swapped := settleOwed(t, rig)
	wantEventSet(t, "the version that replaces k2 with k3", swapped,
		stateWant{"k3", eachHeadH1, "yes", ""}, stateWant{"k3", eachHeadH3, "yes", ""})
	wantQuiet(t, "k3 at H1, which the version made ready", eventsOfCheck(swapped, "k3", eachHeadH1), false)
	wantQuiet(t, "k3 at H3, ready before the version as after it", eventsOfCheck(swapped, "k3", eachHeadH3), true)
}

// TestAHeadWithNoRepositoryConsumesNoCheckStateSerial: a settle whose computed heads include one
// that names no repository is refused before that head takes a serial, and the transaction rolls
// back the event and the set of the head before it, so the issue's log holds no new
// check.state_changed, no set is stored at that head and the issue's serial stays 0; the corrected
// settle then numbers its one event 1, with no gap, and stores the head's set.
func TestAHeadWithNoRepositoryConsumesNoCheckStateSerial(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	ctx := t.Context()
	good := headStates{repo: ciJobRepository, head: eachHeadH1, pullRequests: []int{70}, checks: []string{}}
	bad := headStates{head: eachHeadH3, pullRequests: []int{71}, checks: []string{}}
	after := lastEventID(t, rig.database)
	if _, err := rig.settler.publish(ctx, rig.issue, nil, 0, checkStatesComputed{heads: []headStates{good, bad}}); err == nil {
		t.Fatal("a head without a repository was published, want the settle refused")
	}
	if events := checkStateEventsAfter(t, rig.database, after); len(events) != 0 {
		t.Fatalf("the refused settle left %v in the log, want the event of the head before the one with no repository rolled back", eventLines(events))
	}
	if holdsPublishedSet(t, rig.database, rig.issue, ciJobRepository, eachHeadH1) {
		t.Fatal("the refused settle stored the set of the head before the one with no repository, want it rolled back")
	}
	if serial, err := checkStatesSerial(ctx, rig.database.Pool, rig.issue); err != nil || serial != 0 {
		t.Fatalf("serial after the refused settle = %d, %v; want 0", serial, err)
	}
	events, err := rig.settler.publish(ctx, rig.issue, nil, 0, checkStatesComputed{heads: []headStates{good}})
	if err != nil {
		t.Fatalf("publish the corrected settle: %v", err)
	}
	if len(events) != 1 || events[0].Type != model.CheckStateChangedEventType {
		t.Fatalf("corrected settle returned %v, want one check state event", events)
	}
	if !holdsPublishedSet(t, rig.database, rig.issue, ciJobRepository, eachHeadH1) {
		t.Fatal("the corrected settle stored no set at H1")
	}
	if serial, err := checkStatesSerial(ctx, rig.database.Pool, rig.issue); err != nil || serial != 1 {
		t.Fatalf("serial after the corrected settle = %d, %v; want 1", serial, err)
	}
}

// TestAChangeOfStatePublishesOneCheckStateChangedEvent: the tester's pass of k1 at H1 moves its
// state from no to yes, and the event log of ACME-1 then holds exactly one new event beside the
// pass's result.recorded: one check.state_changed on ACME-1, by the system actor of the check
// states. The tester's session takes its role before the log is read, since giving a session a
// role publishes issue.role_holders_changed, which is the set-up of the pass and not an event the
// pass appends.
func TestAChangeOfStatePublishesOneCheckStateChangedEvent(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	holdRole(t, rig.handler, rig.issue, "tester", "ses-tester")
	settleOwed(t, rig)
	after := lastEventID(t, rig.database)

	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
	settleOwed(t, rig)
	var types []string
	rows, err := rig.database.Pool.Query(context.Background(),
		`select type from events where issue_key = $1 and id > $2 and type <> 'result.recorded' order by id`, rig.issue, after)
	if err != nil {
		t.Fatalf("read the new events of %s: %v", rig.issue, err)
	}
	defer rows.Close()
	for rows.Next() {
		var eventType string
		if err := rows.Scan(&eventType); err != nil {
			t.Fatalf("read an event type: %v", err)
		}
		types = append(types, eventType)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the new events: %v", err)
	}
	rows.Close()
	if !slices.Equal(types, []string{model.CheckStateChangedEventType}) {
		t.Fatalf("the pass of k1 at H1 appended %v on %s beside its result.recorded, want exactly one %s", types, rig.issue, model.CheckStateChangedEventType)
	}
	events := checkStateEventsAfter(t, rig.database, after)
	wantEvents(t, "the tester's pass of k1 at H1", events, stateWant{"k1", eachHeadH1, "yes", ""})
	if events[0].Issue != rig.issue || events[0].Actor != model.CheckStatesActor {
		t.Fatalf("the event is on %s by %+v, want on %s by %+v", events[0].Issue, events[0].Actor, rig.issue, model.CheckStatesActor)
	}
}

// TestTheStateEventNamesTheCheckTheHeadItsPullRequestTheStateAndTheReason: the tester records a
// fail of k1 at H1 before the first settle. The event of k1 names the check and its version, the
// repository and the head H1, the pull requests [70], the state no and the reason fail, the
// result that decides the state, the list [k1, k2], an empty ci_case and the serial 1, and
// @legion/contracts' CheckStateChangedEventPayloadSchema parses the payload as stored.
func TestTheStateEventNamesTheCheckTheHeadItsPullRequestTheStateAndTheReason(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	settleOwed(t, rig)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	fail := eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "fail", eachHeadH1)
	version := checkOf(t, readResults(t, rig.handler, rig.issue), "k1").Version

	events := eventsOfCheck(settleOwed(t, rig), "k1", eachHeadH1)
	if len(events) != 1 {
		t.Fatalf("the settle published %d events of k1 at H1, want one", len(events))
	}
	got := events[0].Payload
	artifact, check, state := rig.verification, "k1", "no"
	want := model.CheckStateChangedEventPayload{
		Issue: rig.issue, CheckArtifactID: &artifact, Repo: ciJobRepository, Head: eachHeadH1,
		PullRequests: []int{70}, Checks: []string{"k1", "k2"}, Check: &check, CheckVersion: &version,
		State: &state, Reason: "fail", Roles: []string{}, Results: []string{fail}, CICase: "", Serial: 1,
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("the payload of k1 at H1 is\n%s\nwant\n%s", gotJSON, wantJSON)
	}
	parseWithContractsSchema(t, events[0].Raw)
}

// parseWithContractsSchema parses each payload, as the event log stores it, with
// @legion/contracts' CheckStateChangedEventPayloadSchema, through bun, and fails the test where
// the schema refuses one. bun is required, with packages/contracts' dependencies installed: under
// Bazel the test's tools give both (bun, and the install bun_checkout publishes), and a plain `go
// test` needs bun on PATH and `bun install` run at the repository's root.
func parseWithContractsSchema(t *testing.T, payloads ...[]byte) {
	t.Helper()
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("bun is not on PATH, and the stored payload must be parsed with @legion/contracts' schema: %v", err)
	}
	encoded, err := json.Marshal(func() []json.RawMessage {
		raw := make([]json.RawMessage, len(payloads))
		for index, payload := range payloads {
			raw[index] = payload
		}
		return raw
	}())
	if err != nil {
		t.Fatalf("encode the payloads: %v", err)
	}
	file := filepath.Join(t.TempDir(), "payloads.json")
	if err := os.WriteFile(file, encoded, 0o600); err != nil {
		t.Fatalf("write the payloads: %v", err)
	}
	// packages/contracts in this package's tree (testcheckout): under Bazel the declared files the
	// target copies into a tree of real files, with the install bun_checkout publishes there.
	contracts := testcheckout.In(t, filepath.Join("..", "..", "..", "..", "contracts"))
	cmd := exec.CommandContext(t.Context(), bun, "-e", `import { CheckStateChangedEventPayloadSchema } from "./src/index.ts";
const payloads = JSON.parse(await Bun.file(process.env.CHECK_STATE_PAYLOADS).text());
for (const payload of payloads) CheckStateChangedEventPayloadSchema.parse(payload);
console.log("parsed " + payloads.length);`)
	cmd.Dir = contracts
	cmd.Env = append(os.Environ(), "CHECK_STATE_PAYLOADS="+file)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "parsed ") {
		t.Fatalf("CheckStateChangedEventPayloadSchema refuses a stored payload of %s: %v\n%s", encoded, err, out)
	}
}

// TestEachKindOfChangePublishesTheNewState: each kind of write that can change a state publishes
// it, each in a rig of its own: a result recorded, a result retracted, the words of a check moved
// by a document version, a head moved by delivery.UpsertPullRequestHead, a CI run the listener's
// record holds as concluded, success or cancelled, whose settlement the test stands in for with
// check_states_owe, a check CI proves added after its run ended success, failure or cancelled, a
// new head whose CI run already ended success, and a read of the record that failed, which
// publishes unknown for read_failed and leaves one mark for a later read. An ordinary check added
// is TestAVersionThatAddsACheckShowsAFollowerNoStateOfNoResult's, and a check removed, which
// publishes the head's new set of checks in the set form, is
// TestAVersionThatRemovesACheckShowsAFollowerOnlyAHeadItMadeReady's. It fails at a settler that
// appends no check.state_changed. A state of no result that replaces a fail or a pass, or that
// follows a CI run that ended cancelled, is not quiet: those cases fail at an events.Quiet that
// reads every state of no result quiet, and the added check whose run ended cancelled also at a
// settler that marks quiet the state of no result of every check that held no state at the head,
// without asking whether its run ended. The added check whose run ended failure is shown too, and
// the yes of the new head's first state: they fail at a settler that marks quiet every state of a
// check that held no state at the head. The yes of the added check whose run ended success is
// quiet, since a check added alone makes no head ready: it fails at a settler that shows it. The
// first state of a CI run at a new head is quiet: it fails at a settler that shows it.
func TestEachKindOfChangePublishesTheNewState(t *testing.T) {
	t.Parallel()
	t.Run("recorded", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesTwoChecks)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		settleOwed(t, rig)
		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "fail", eachHeadH1)
		wantEvents(t, "a recorded fail", settleOwed(t, rig), stateWant{"k1", eachHeadH1, "no", "fail"})
	})
	t.Run("retracted", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesTwoChecks)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		fail := eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "fail", eachHeadH1)
		settleOwed(t, rig)
		if retracted := retractAsPerson(t, rig.handler, fail, "The run was against the wrong build."); retracted.Code != http.StatusCreated {
			t.Fatalf("retract the fail: status=%d body=%s", retracted.Code, retracted.Body.String())
		}
		events := settleOwed(t, rig)
		wantEvents(t, "the fail retracted", events, stateWant{"k1", eachHeadH1, "no", "no_result"})
		wantQuiet(t, "the fail retracted", events, false)
	})
	t.Run("words moved through a document version", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesTwoChecks)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		writeHead(t, rig.database, ciJobRepository, 71, eachHeadH3, "open", rig.issue)
		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
		eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH3)
		settleOwed(t, rig)
		before := checkOf(t, readResults(t, rig.handler, rig.issue), "k1").Version
		rig.upload(t, rig.issue, checkStatesBlock("k1", ciCheckOrdinary, "The server records a result against a check, named by its block id.")+"\n"+
			checkStatesBlock("k2", ciCheckOrdinary, "The server answers a read of the results."))
		version := checkOf(t, readResults(t, rig.handler, rig.issue), "k1").Version
		if version == before {
			t.Fatalf("the new words left k1 at version %d", version)
		}
		events := settleOwed(t, rig)
		wantEventSet(t, "k1's words moved", events, stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k1", eachHeadH3, "no", "no_result"})
		for _, event := range events {
			if event.Payload.CheckVersion == nil || *event.Payload.CheckVersion != version {
				t.Fatalf("the event %s names version %v of k1, want %d", event.line(), event.Payload.CheckVersion, version)
			}
		}
		wantQuiet(t, "k1's words moved", events, false, false)
	})
	t.Run("head moved through delivery.UpsertPullRequestHead", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesTwoChecks)
		pushHead(t, rig.database, ciJobRepository, 70, "", eachHeadH1, rig.issue, formerSecond(0))
		settleOwed(t, rig)
		pushHead(t, rig.database, ciJobRepository, 70, eachHeadH1, eachHeadH2, rig.issue, formerSecond(10))
		wantEventSet(t, "a push that moves #70 to H2", settleOwed(t, rig),
			stateWant{"k1", eachHeadH2, "no", "no_result"}, stateWant{"k2", eachHeadH2, "no", "no_result"})
		// H1 is a former head of #70, which is still open, and its tester may have tested H1 while
		// #70 moved on: the settler keeps H1's states, and publishes nothing new there, since no
		// state of H1 changed (TestAFormerHeadOfAnOpenPullRequestKeepsItsStates).
		if _, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1"); !held {
			t.Fatal("the state of k1 at H1, a former head of #70, which is still open, is no longer published")
		}
	})
	for _, ended := range []struct {
		conclusion, state, reason string
		roles                     []string
	}{
		{"success", "yes", "", []string{ciResultRole}},
		{"cancelled", "no", "no_result", []string{}},
	} {
		t.Run("CI settled "+ended.conclusion+" through check_states_owe", func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRig(t, checkStatesWithCI)
			owner, name, _ := strings.Cut(ciJobRepository, "/")
			rig.ci.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "in_progress", "", "")
			writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
			started := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1)
			if len(started) != 1 || started[0].state() != "no" || started[0].Payload.CICase != ciCaseNotCompleted {
				t.Fatalf("k3 at H1 while its run goes on: %v, want one event of no with ci_case %s", eventLines(started), ciCaseNotCompleted)
			}
			wantQuiet(t, "k3 at H1 while its run goes on", started, true)
			rig.ci.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "completed", ended.conclusion, time.Now().UTC().Format(time.RFC3339))
			rig.owe(t, rig.issue)
			events := settleOwed(t, rig)
			wantEvents(t, "k3's run concluded", events, stateWant{"k3", eachHeadH1, ended.state, ended.reason})
			if !slices.Equal(events[0].Payload.Roles, ended.roles) || events[0].Payload.CICase != ended.conclusion {
				t.Fatalf("k3 at H1 once its run concluded: roles %v, ci_case %q, want %v and %s", events[0].Payload.Roles, events[0].Payload.CICase, ended.roles, ended.conclusion)
			}
			wantQuiet(t, "k3's run concluded", events, false)
		})
	}
	for _, ended := range []struct {
		conclusion, state, reason string
		quiet                     bool
	}{
		{"success", "yes", "", true},
		{"failure", "no", "fail", false},
		{"cancelled", "no", "no_result", false},
	} {
		t.Run("an added CI check whose run already ended "+ended.conclusion, func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRig(t, checkStatesTwoChecks)
			owner, name, _ := strings.Cut(ciJobRepository, "/")
			rig.ci.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "completed", ended.conclusion, time.Now().UTC().Format(time.RFC3339))
			writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
			settleOwed(t, rig)
			rig.upload(t, rig.issue, checkStatesWithCI)
			events := settleOwed(t, rig)
			what := "k3 added after its run ended " + ended.conclusion
			wantEvents(t, what, events, stateWant{"k3", eachHeadH1, ended.state, ended.reason})
			if events[0].Payload.CICase != ended.conclusion {
				t.Fatalf("%s: the event names ci_case %q, want %s", what, events[0].Payload.CICase, ended.conclusion)
			}
			wantQuiet(t, what, events, ended.quiet)
		})
	}
	t.Run("a new head whose CI run already ended success", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesWithCI)
		owner, name, _ := strings.Cut(ciJobRepository, "/")
		rig.ci.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "completed", "success", time.Now().UTC().Format(time.RFC3339))
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		events := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1)
		wantEvents(t, "k3 at the new head H1", events, stateWant{"k3", eachHeadH1, "yes", ""})
		wantQuiet(t, "k3 at the new head H1", events, false)
	})
	t.Run("a read that failed", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesWithCI)
		owner, name, _ := strings.Cut(ciJobRepository, "/")
		rig.ci.put(owner, name, 70, eachHeadH1, "not a record")
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		began := databaseNow(t, rig.database.Pool)
		events := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1)
		ended := databaseNow(t, rig.database.Pool)
		wantEvents(t, "a record that does not decode", events, stateWant{"k3", eachHeadH1, "unknown", "read_failed"})
		marks := marksHeld(t, rig.database, rig.issue)
		wantRetryDuring(t, marks, began, ended, rig.settler.schedule.retry)
	})
}

// TestOneEventForEachChangeOfAStateAndNoneWhenAResultChangesNoState: the settler settles after
// each write. The implementer's pass of k1 at H1 publishes one event, yes from the implementer; a
// second pass of the implementer, which leaves the state yes from the implementer, publishes none,
// while the result that decides the state is now the second pass; the tester's pass changes the
// roles to the implementer and the tester and publishes one; a fail of k2 publishes one, no for
// fail, and a second fail of k2 none. The list of counts is asserted first, then what each event
// and the state after the second pass hold.
func TestOneEventForEachChangeOfAStateAndNoneWhenAResultChangesNoState(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	settleOwed(t, rig)
	writes := []struct {
		check, role, verdict, what string
		want                       []stateWant
		roles                      []string // the roles of the event want names
	}{
		{"k1", "implementer", "pass", "the implementer's pass of k1", []stateWant{{"k1", eachHeadH1, "yes", ""}}, []string{"implementer"}},
		{"k1", "implementer", "pass", "the implementer's second pass of k1", nil, nil},
		{"k1", "tester", "pass", "the tester's pass of k1", []stateWant{{"k1", eachHeadH1, "yes", ""}}, []string{"implementer", "tester"}},
		{"k2", "tester", "fail", "the tester's fail of k2", []stateWant{{"k2", eachHeadH1, "no", "fail"}}, []string{}},
		{"k2", "tester", "fail", "the tester's second fail of k2", nil, nil},
	}
	var counts []int
	published := make([][]checkStatesEvent, len(writes))
	results := make([]string, len(writes))
	// After the implementer's second pass: the stored state of k1 at H1, and the one Dispatch
	// computes there.
	var stays publishedState
	var staysHeld bool
	var computed checkStateAt
	for i, write := range writes {
		results[i] = eachHeadResult(t, rig.handler, rig.issue, write.check, write.role, write.verdict, eachHeadH1)
		published[i] = settleOwed(t, rig)
		counts = append(counts, len(published[i]))
		if i == 1 {
			stays, staysHeld = publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1")
			computed, _ = computedState(t, rig.settler, rig.issue, ciJobRepository, eachHeadH1, "k1")
		}
	}
	if want := []int{1, 0, 1, 1, 0}; !slices.Equal(counts, want) {
		t.Fatalf("the writes published %v events, want %v", counts, want)
	}
	for i, write := range writes {
		wantEvents(t, write.what, published[i], write.want...)
		for _, event := range published[i] {
			if !sameStringSet(event.Payload.Roles, write.roles) {
				t.Fatalf("%s: the event %s names the roles %v, want %v", write.what, event.line(), event.Payload.Roles, write.roles)
			}
		}
	}
	if first := published[0][0].Payload.Results; !slices.Equal(first, []string{results[0]}) {
		t.Fatalf("the event of the implementer's first pass names the results %v, want that pass, %s", first, results[0])
	}
	if !staysHeld || stays.state != "yes" || stays.reason != "" || !sameStringSet(stays.roles, []string{"implementer"}) {
		t.Fatalf("after the implementer's second pass the stored state of k1 at H1 is %s/%s roles %v (held %v), want yes from the implementer",
			stays.state, stays.reason, stays.roles, staysHeld)
	}
	if computed.state != "yes" || computed.reason != "" || !sameStringSet(computed.roles, []string{"implementer"}) ||
		!slices.Equal(computed.results, []string{results[1]}) {
		t.Fatalf("after the implementer's second pass Dispatch computes k1 at H1 %s/%s roles %v from the results %v, want yes from the implementer, decided by the second pass, %s",
			computed.state, computed.reason, computed.roles, computed.results, results[1])
	}
}

// TestTheSerialCountsEachStateEventOfTheIssue: the events of two heads carry the serials 1, 2, 3
// and on, in the order the issue's log holds them, with no gap and no repeat, and the issue's
// check_state_serials row holds the serial of the newest, which counts them all.
func TestTheSerialCountsEachStateEventOfTheIssue(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	writeHead(t, rig.database, ciJobRepository, 71, eachHeadH3, "open", rig.issue)
	settleOwed(t, rig)
	eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "pass", eachHeadH1)
	settleOwed(t, rig)
	eachHeadResult(t, rig.handler, rig.issue, "k2", "tester", "fail", eachHeadH3)
	settleOwed(t, rig)
	writeHead(t, rig.database, ciJobRepository, 71, eachHeadH2, "open", rig.issue)
	settleOwed(t, rig)
	events := checkStateEventsAfter(t, rig.database, 0)
	wantContiguousSerials(t, events, 8)
	if serial, err := checkStatesSerial(t.Context(), rig.database.Pool, rig.issue); err != nil || serial != int64(len(events)) {
		t.Fatalf("the check states serial of %s is %d (%v), want %d, the count of the issue's state events", rig.issue, serial, err, len(events))
	}
}

// wantContiguousSerials fails the test unless events, an issue's state events, are at least least
// and carry the serials 1 to their count in the order of the issue's log.
func wantContiguousSerials(t *testing.T, events []checkStatesEvent, least int) {
	t.Helper()
	slices.SortFunc(events, func(a, b checkStatesEvent) int { return int(a.Seq - b.Seq) })
	var serials []int64
	for _, event := range events {
		serials = append(serials, event.Payload.Serial)
	}
	if len(serials) < least {
		t.Fatalf("the heads published %d events, want at least %d: %v", len(serials), least, eventLines(events))
	}
	for index, serial := range serials {
		if serial != int64(index+1) {
			t.Fatalf("the serials in the log's order are %v, want 1 to %d", serials, len(serials))
		}
	}
}

// TestTheSetFormNamesAHeadsChecksAndKeepsTheSerialsContiguous: a head of an issue with no
// Verification document publishes the set form, which names no check and no document; a head
// whose set of checks moved with no check's state moving (k2 removed) publishes the set form,
// naming k1 alone; and a head whose set is empty once its last check is reworded to `after_merge`
// publishes the set form with no check. Every one parses with @legion/contracts' schema, and each
// issue's serials run on from 1 across the events of both forms with no gap: the bare issue's set
// form carries 1, and the issue's four events, H1's two states and its two set forms, carry 1 to 4.
// It fails at a settler that appends no check.state_changed.
func TestTheSetFormNamesAHeadsChecksAndKeepsTheSerialsContiguous(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	bare := rig.fileIssue(t, "With no Verification document")
	writeHead(t, rig.database, ciJobRepository, 80, eachHeadH4, "open", bare)
	events := settleOwed(t, rig)
	wantEvents(t, "a head of an issue with no Verification document", events, stateWant{"", eachHeadH4, "", ""})
	if got := events[0].Payload; got.CheckArtifactID != nil || len(got.Checks) != 0 || got.CheckVersion != nil ||
		!slices.Equal(got.PullRequests, []int{80}) || got.Repo != ciJobRepository || got.Serial != 1 {
		t.Fatalf("the set form of %s is %s, want no document, no check, #80 at %s, serial 1", bare, events[0].Raw, ciJobRepository)
	}
	if !strings.Contains(string(events[0].Raw), `"checks": []`) && !strings.Contains(string(events[0].Raw), `"checks":[]`) {
		t.Fatalf("the stored set form %s does not write checks as an empty list", events[0].Raw)
	}
	parsed := []json.RawMessage{events[0].Raw}

	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	settleOwed(t, rig)
	rig.upload(t, rig.issue, checkStatesBlock("k1", ciCheckOrdinary, "The server records a result against a check."))
	events = settleOwed(t, rig)
	wantEvents(t, "k2 removed", events, stateWant{"", eachHeadH1, "", ""})
	if got := events[0].Payload; !slices.Equal(got.Checks, []string{"k1"}) || got.CheckArtifactID == nil || *got.CheckArtifactID != rig.verification {
		t.Fatalf("the set form after k2's removal is %s, want the checks [k1] of %s", events[0].Raw, rig.verification)
	}
	parsed = append(parsed, events[0].Raw)
	rig.upload(t, rig.issue, ":::check{#k1 when=\"after_merge\" "+ciCheckOrdinary+"}\nProduction answers at the merged commit.\n:::\n")
	events = settleOwed(t, rig)
	wantEvents(t, "k1 moved to after_merge", events, stateWant{"", eachHeadH1, "", ""})
	if got := events[0].Payload; len(got.Checks) != 0 {
		t.Fatalf("the set form of a head with no `before_merge` check is %s, want no check", events[0].Raw)
	}
	if _, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k1"); held {
		t.Fatal("the state of k1, now an after_merge check, is still published")
	}
	parsed = append(parsed, events[0].Raw)
	all := checkStateEventsAfter(t, rig.database, 0)
	var own []checkStatesEvent
	for _, event := range all {
		if event.Issue == rig.issue {
			own = append(own, event)
		}
	}
	wantContiguousSerials(t, own, 4)
	raws := make([][]byte, len(parsed))
	for index, raw := range parsed {
		raws[index] = raw
	}
	parseWithContractsSchema(t, raws...)
}

// TestACheckThatIsNotBeforeMergeHasNoState: an `after_merge` and a `default_branch` check beside
// k1 publish no state at an open head, whatever results they hold there, and the head's set of
// checks names k1 alone. It fails at a settler that appends no check.state_changed.
func TestACheckThatIsNotBeforeMergeHasNoState(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesBlock("k1", ciCheckOrdinary, "The server records a result against a check.")+"\n"+
		":::check{#k8 when=\"after_merge\" "+ciCheckOrdinary+"}\nProduction answers at the merged commit.\n:::\n\n"+
		":::check{#k9 when=\"default_branch\" "+ciCheckOrdinary+"}\nThe default branch builds.\n:::\n")
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	storedResult(t, rig, "k8", "tester", "pass", eachHeadH1, "")
	storedResult(t, rig, "k9", "tester", "fail", eachHeadH1, "")
	events := settleOwed(t, rig)
	wantEvents(t, "a head with three checks of three kinds", events, stateWant{"k1", eachHeadH1, "no", "no_result"})
	if !slices.Equal(events[0].Payload.Checks, []string{"k1"}) {
		t.Fatalf("the head's set of checks is %v, want [k1]", events[0].Payload.Checks)
	}
	for _, check := range []string{"k8", "k9"} {
		if _, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, check); held {
			t.Fatalf("a state of %s, which is no before_merge check, is published", check)
		}
	}
}

// TestAStateNoEventCarriedIsPublishedByTheNextPassWithNoMark: a release that withheld
// check.state_changed stored each state with no event (event_seq 0), and this release publishes
// such a row at its next pass, with no mark owed. ACME-1's head H1 appears, and its states settle
// as k1 and k2 no for no_result, carried by events of the serials 1 and 2. (1) The rows of both
// states and of H1's set are then written as such a release writes them, naming no event, with k1
// stored yes, a state the settle no longer computes, and no mark owed. One pass publishes k1 and k2
// no for no_result, in that order, with the serials 3 and 4 and no set form, since each state event
// carries H1's set; each state's row then names its event's seq, the set's row k2's, and ACME-1
// owes no mark. (2) Only H1's set row is written so: the next pass publishes the set form at H1
// alone, serial 5, and the set's row names it. (3) With every row carried by an event, a pass
// publishes nothing. It fails at a settler that settles only the issues that hold a due mark, whose
// passes never reach ACME-1, and at one that takes event_seq for no part of a row's state, whose
// passes publish only k1's change; at a settler that appends no check.state_changed, no event comes.
func TestAStateNoEventCarriedIsPublishedByTheNextPassWithNoMark(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	ctx := poolguard.WithTransactionTracking(t.Context())
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	appeared := settleOwed(t, rig)
	wantEvents(t, "H1 appears", appeared, stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"})
	wantContiguousSerials(t, appeared, 2)

	rig.exec(t, `update check_states set event_seq = 0 where issue_key = $1`, rig.issue)
	rig.exec(t, `update check_states set state = 'yes', reason = '' where issue_key = $1 and check_block_id = 'k1'`, rig.issue)
	rig.exec(t, `update check_state_sets set event_seq = 0 where issue_key = $1`, rig.issue)
	if held := marksOf(t, rig.database, rig.issue); held != 0 {
		t.Fatalf("%s holds %d marks before the pass, want none: the pass must find it by its rows", rig.issue, held)
	}
	after := lastEventID(t, rig.database)
	rig.settler.pass(ctx)
	published := checkStateEventsAfter(t, rig.database, after)
	wantEvents(t, "the pass after H1's rows were stored with no event", published,
		stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"})
	if published[0].Payload.Serial != 3 || published[1].Payload.Serial != 4 {
		t.Fatalf("the serials of the two events are %d and %d, want 3 and 4", published[0].Payload.Serial, published[1].Payload.Serial)
	}
	wantStoredSeqs(t, "after the pass", rig, eachHeadH1, map[string]int64{"k1": published[0].Seq, "k2": published[1].Seq, "": published[1].Seq})
	if held := marksOf(t, rig.database, rig.issue); held != 0 {
		t.Fatalf("the pass left %d marks of %s, want none", held, rig.issue)
	}

	rig.exec(t, `update check_state_sets set event_seq = 0 where issue_key = $1`, rig.issue)
	after = lastEventID(t, rig.database)
	rig.settler.pass(ctx)
	set := checkStateEventsAfter(t, rig.database, after)
	wantEvents(t, "the pass after H1's set alone was stored with no event", set, stateWant{"", eachHeadH1, "", ""})
	if got := set[0].Payload; got.Serial != 5 || !slices.Equal(got.Checks, []string{"k1", "k2"}) {
		t.Fatalf("the set form is %s, want the checks [k1 k2] and the serial 5", set[0].Raw)
	}
	wantStoredSeqs(t, "after the set form", rig, eachHeadH1, map[string]int64{"k1": published[0].Seq, "k2": published[1].Seq, "": set[0].Seq})

	after = lastEventID(t, rig.database)
	rig.settler.pass(ctx)
	if events := checkStateEventsAfter(t, rig.database, after); len(events) != 0 {
		t.Fatalf("a pass with every row carried by an event published %v, want nothing", eventLines(events))
	}
}

// An older settler used the live draft even in a gated project. Its published rows
// can outlive the migration and review marks it consumed, even when the head's set
// of check IDs never changed.
func TestAPassRepairsLiveDraftCheckStatesAfterTheirMarksWereDrained(t *testing.T) {
	t.Parallel()
	const check = "receipt"
	rig := newCheckStatesRig(t, checkStatesBlock(check, ciCheckOrdinary, "The command exits successfully."))
	approveVersion(t, rig.handler, rig.verification, "alice", 1)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	eachHeadResult(t, rig.handler, rig.issue, check, "tester", "pass", eachHeadH1)
	wantEvents(t, "the v1 pass", settleOwed(t, rig), stateWant{check, eachHeadH1, "yes", ""})

	// Leave the project ungated while publishing v2 to get the old build's
	// live-draft rows from a real settle, without writing those rows in the test.
	rig.upload(t, rig.issue, checkStatesBlock(check, ciCheckOrdinary, "The command exits successfully and prints a receipt."))
	draft := settleOwed(t, rig)
	wantEvents(t, "the live draft invalidated the v1 pass", draft, stateWant{check, eachHeadH1, "no", "no_result"})
	if version := draft[0].Payload.CheckVersion; version == nil || *version != 2 {
		t.Fatalf("the live draft published %s, want check version 2", draft[0].Raw)
	}

	publishGatedSteps(t, rig.handler, ciJobProject, []string{model.GatedStepSpec})
	if held := marksOf(t, rig.database, rig.issue); held == 0 {
		t.Fatal("before emulating the old settler: want a project gate mark to drain")
	}
	// The old build would clear these marks and leave the live-draft rows as they were.
	rig.exec(t, `delete from check_states_owed where issue_key = $1`, rig.issue)
	if held := marksOf(t, rig.database, rig.issue); held != 0 {
		t.Fatalf("before the new settler's pass: %d marks remain, want none", held)
	}
	if seqs := storedSeqs(t, rig, eachHeadH1); draft[0].Seq <= 0 || seqs[check] != draft[0].Seq || seqs[""] <= 0 {
		t.Fatalf("before the pass: check and set events = %v, want the v2 check event and an already published set", seqs)
	}
	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, check); !held || row.state != "no" || row.reason != "no_result" {
		t.Fatalf("before the pass: stored state = %+v (found %t), want the live draft's no/no_result", row, held)
	}

	after := lastEventID(t, rig.database)
	rig.settler.pass(poolguard.WithTransactionTracking(t.Context()))

	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, check); !held || row.state != "yes" || row.reason != "" {
		t.Fatalf("after one pass with no marks: stored state = %+v (found %t), want yes for the approved v1, not no/no_result for the live v2", row, held)
	}
	repaired := checkStateEventsAfter(t, rig.database, after)
	wantEvents(t, "the pass restored the approved check at the same head", repaired, stateWant{check, eachHeadH1, "yes", ""})
	if version := repaired[0].Payload.CheckVersion; version == nil || *version != 1 {
		t.Fatalf("the repair published %s, want check version 1", repaired[0].Raw)
	}

	approveVersion(t, rig.handler, rig.verification, "alice", 2)
	if held := marksOf(t, rig.database, rig.issue); held == 0 {
		t.Fatal("before emulating the old settler: want a review mark to drain")
	}
	rig.exec(t, `delete from check_states_owed where issue_key = $1`, rig.issue)
	after = lastEventID(t, rig.database)
	rig.settler.pass(poolguard.WithTransactionTracking(t.Context()))
	wantEvents(t, "the pass found the new approval without an ordinary mark",
		checkStateEventsAfter(t, rig.database, after), stateWant{check, eachHeadH1, "no", "no_result"})
}

func TestALegacyPublicationWithTheSameApprovalRepairsOnceWithoutWritingSets(t *testing.T) {
	t.Parallel()
	const check = "receipt"
	rig := newCheckStatesRig(t, checkStatesBlock(check, ciCheckOrdinary, "The command exits successfully."))
	publishGatedSteps(t, rig.handler, ciJobProject, []string{model.GatedStepSpec})
	approveVersion(t, rig.handler, rig.verification, "alice", 1)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantEvents(t, "the approved check", settleOwed(t, rig), stateWant{check, eachHeadH1, "no", "no_result"})
	setWrite := func() string {
		t.Helper()
		var xid string
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select xmin::text from check_state_sets where issue_key = $1 and head_sha = $2
		`, rig.issue, eachHeadH1).Scan(&xid); err != nil {
			t.Fatal(err)
		}
		return xid
	}
	before := setWrite()
	after := lastEventID(t, rig.database)
	// The previous build can publish a state event without writing the set of checks.
	rig.exec(t, `update check_state_serials set serial = serial + 1 where issue_key = $1`, rig.issue)
	if held := marksOf(t, rig.database, rig.issue); held != 0 {
		t.Fatalf("before repair: %d ordinary marks, want none", held)
	}
	repairs := 0
	rig.settler.hooks.afterCompute = func(issue string) {
		if issue == rig.issue {
			repairs++
		}
	}
	ctx := poolguard.WithTransactionTracking(t.Context())
	rig.settler.pass(ctx)
	rig.settler.pass(ctx)
	if repairs != 1 {
		t.Errorf("settles after only the publication serial advanced = %d, want exactly one", repairs)
	}
	if events := checkStateEventsAfter(t, rig.database, after); len(events) != 0 {
		t.Errorf("repair of unchanged states published %v, want no events", eventLines(events))
	}
	if got := setWrite(); got != before {
		t.Errorf("repair rewrote the unchanged set (transaction %s -> %s), want only the issue's publication stamp updated", before, got)
	}
}

// TestTheBacklogAProcessStartedWithIsQuietAndAChangeIsNot: the first start of a release that
// appends check.state_changed publishes each state a release that withheld it stored, none of them
// a change anybody made then, so those events are quiet; a change is not. ACME-1's head H1
// appears and its states settle, k1 and k2 no for no_result, and the implementer's pass of k1 at
// H1 then settles k1 yes. Then the rows of both states and of H1's set are written as such a
// release leaves them, naming no event, and a process starts: its settler reads them as its
// backlog. (1) After the start the tester's fail of k2 at H1 changes k2's state. The first settle
// publishes k1 yes quiet, the backlog's as stored, and k2 no for fail not quiet; both carry H1's
// set, so no set form comes. (2) Such a release, still running, stores k1 again with no event
// after the start: the next settle publishes k1 not quiet, since the first settle's commit dropped
// ACME-1 from the backlog. (3) A process that read no backlog marks nothing quiet. k1 holds a pass,
// so no event here is a state of no result, which the settler marks quiet by another rule. Each
// event is read as its payload holds it and as events.Quiet, which the outbox puts on the wire,
// reads the payload the log stored. It fails at a settler that marks no event quiet (k1 in (1)),
// at one that marks quiet every row no event carried (k2 in (1), k1 in (2) and in (3)), and at one
// that keeps an issue in its backlog after its settle (k1 in (2)).
func TestTheBacklogAProcessStartedWithIsQuietAndAChangeIsNot(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	ctx := poolguard.WithTransactionTracking(t.Context())
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantEvents(t, "H1 appears", settleOwed(t, rig), stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"})
	eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
	wantEvents(t, "the implementer's pass of k1 at H1", settleOwed(t, rig), stateWant{"k1", eachHeadH1, "yes", ""})

	rig.exec(t, `update check_states set event_seq = 0 where issue_key = $1`, rig.issue)
	rig.exec(t, `update check_state_sets set event_seq = 0 where issue_key = $1`, rig.issue)
	started := rig.newSettler(t, "a process that starts after a release that withheld the event")
	if err := started.readBacklog(ctx); err != nil {
		t.Fatalf("read the backlog at the start: %v", err)
	}
	eachHeadResult(t, rig.handler, rig.issue, "k2", "tester", "fail", eachHeadH1)
	first := settleBy(t, rig, started)
	wantEvents(t, "the first settle after the start", first,
		stateWant{"k1", eachHeadH1, "yes", ""}, stateWant{"k2", eachHeadH1, "no", "fail"})
	wantQuiet(t, "the first settle after the start", first, true, false)

	rig.exec(t, `update check_states set event_seq = 0 where issue_key = $1 and check_block_id = 'k1'`, rig.issue)
	again := settleBy(t, rig, started)
	wantEvents(t, "the settle of k1 stored with no event after the start", again, stateWant{"k1", eachHeadH1, "yes", ""})
	wantQuiet(t, "the settle of k1 stored with no event after the start", again, false)

	rig.exec(t, `update check_states set event_seq = 0 where issue_key = $1 and check_block_id = 'k1'`, rig.issue)
	unread := settleBy(t, rig, rig.settler)
	wantEvents(t, "the settle of a process that read no backlog", unread, stateWant{"k1", eachHeadH1, "yes", ""})
	wantQuiet(t, "the settle of a process that read no backlog", unread, false)
}

// TestABacklogWaitsWhileAProcessOfAnotherBuildLives: the outbox's publisher marks an event quiet on
// the wire by its own build's events.Quiet, and a build that withholds check.state_changed reads
// no Quiet of it, so while a process of another build lives, a pass leaves an issue the backlog
// holds. ACME-1's states at H1 settle, the implementer's pass of k1 settles k1 yes, and their rows
// are written as a release that withheld the event leaves them. A process of another build is
// registered live, and a process of this build starts. Its pass publishes nothing, and ACME-1
// still holds its rows with no event. Once the other build's process is gone, the next pass
// publishes k1 yes and k2 no for no_result, both quiet; k1 holds a pass, so only the backlog marks
// it quiet. It fails at a pass that settles the backlog whatever builds the fleet serves: its
// first pass publishes both; and at a settler that marks no backlog state quiet (k1).
func TestABacklogWaitsWhileAProcessOfAnotherBuildLives(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	ctx := poolguard.WithTransactionTracking(t.Context())
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	settleOwed(t, rig)
	eachHeadResult(t, rig.handler, rig.issue, "k1", "implementer", "pass", eachHeadH1)
	wantEvents(t, "the implementer's pass of k1 at H1", settleOwed(t, rig), stateWant{"k1", eachHeadH1, "yes", ""})
	rig.exec(t, `update check_states set event_seq = 0 where issue_key = $1`, rig.issue)
	rig.exec(t, `update check_state_sets set event_seq = 0 where issue_key = $1`, rig.issue)
	rig.exec(t, `insert into server_processes (instance, commit, signing_keys, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), 'a-build-that-withholds-the-event', '{fingerprint}', now() + interval '1 hour', $1)`, store.OwnerLockProtocol)
	started := rig.newSettler(t, "a process that starts while another build lives")
	if err := started.readBacklog(ctx); err != nil {
		t.Fatalf("read the backlog at the start: %v", err)
	}
	after := lastEventID(t, rig.database)
	started.pass(ctx)
	if held := checkStateEventsAfter(t, rig.database, after); len(held) != 0 {
		t.Fatalf("a pass while a process of another build lives published %v, want nothing", eventLines(held))
	}
	if unpublished, err := holdsCheckStatesToPublish(ctx, rig.database.Pool, rig.issue); err != nil || !unpublished {
		t.Fatalf("%s holds a state no event published: %t (%v), want true", rig.issue, unpublished, err)
	}
	rig.exec(t, `delete from server_processes where commit = 'a-build-that-withholds-the-event'`)
	started.pass(ctx)
	published := checkStateEventsAfter(t, rig.database, after)
	wantEvents(t, "the pass once every process serves this build", published,
		stateWant{"k1", eachHeadH1, "yes", ""}, stateWant{"k2", eachHeadH1, "no", "no_result"})
	wantQuiet(t, "the pass once every process serves this build", published, true, true)
}

// wantQuiet fails the test unless each of got is quiet as want says, in order: in its payload, and
// on the wire (wireQuiet).
func wantQuiet(t *testing.T, what string, got []checkStatesEvent, want ...bool) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d events %v, want %d", what, len(got), eventLines(got), len(want))
	}
	for i, event := range got {
		if wire := wireQuiet(t, event); event.Payload.Quiet != want[i] || wire != want[i] {
			t.Fatalf("%s: %s is quiet %t in its payload and %t on the wire, want %t", what, event.line(), event.Payload.Quiet, wire, want[i])
		}
	}
}

// wireQuiet is events.Quiet of event as the outbox reads it, from the payload the log stored:
// whether the outbox puts it on the wire quiet, so that no session that follows the issue's topic
// is shown it as a card.
func wireQuiet(t *testing.T, event checkStatesEvent) bool {
	t.Helper()
	var stored map[string]any
	if err := json.Unmarshal(event.Raw, &stored); err != nil {
		t.Fatalf("decode %s: %v", event.Raw, err)
	}
	return events.Quiet(model.Event{Type: model.CheckStateChangedEventType, Actor: event.Actor, Payload: stored})
}

// shownToFollowers is the events of got that the outbox puts on the wire not quiet (wireQuiet):
// those a session that follows the issue's topic is shown as cards.
func shownToFollowers(t *testing.T, got []checkStatesEvent) []checkStatesEvent {
	t.Helper()
	var shown []checkStatesEvent
	for _, event := range got {
		if !wireQuiet(t, event) {
			shown = append(shown, event)
		}
	}
	return shown
}

// wantStoredSeqs fails the test unless the rows of the rig's issue at head name exactly the event
// seqs of want (storedSeqs).
func wantStoredSeqs(t *testing.T, what string, rig *checkStatesRig, head string, want map[string]int64) {
	t.Helper()
	if got := storedSeqs(t, rig, head); !maps.Equal(got, want) {
		t.Fatalf("%s: the rows at %.6s name the seqs %v, want %v", what, head, got, want)
	}
}

// storedSeqs is the event_seq of each row of check_states of the rig's issue at head of
// ciJobRepository, by check, and of its row of check_state_sets there, under "".
func storedSeqs(t *testing.T, rig *checkStatesRig, head string) map[string]int64 {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(), `
		select check_block_id, event_seq from check_states where issue_key = $1 and repo = $2 and head_sha = $3
		union all
		select '', event_seq from check_state_sets where issue_key = $1 and repo = $2 and head_sha = $3`,
		rig.issue, ciJobRepository, head)
	if err != nil {
		t.Fatalf("read the stored seqs at %.6s: %v", head, err)
	}
	seqs := map[string]int64{}
	for rows.Next() {
		var check string
		var seq int64
		if err := rows.Scan(&check, &seq); err != nil {
			t.Fatalf("read a stored seq at %.6s: %v", head, err)
		}
		seqs[check] = seq
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored seqs at %.6s: %v", head, err)
	}
	return seqs
}
