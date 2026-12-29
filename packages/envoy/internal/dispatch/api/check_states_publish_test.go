package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/envoy/testcheckout"
)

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

	t.Run("removal wakes followers while an already published CI pass is unread", func(t *testing.T) {
		t.Parallel()
		remaining := checkStatesBlock("k1", ciCheckOrdinary, "The tester verifies the result.") + "\n" +
			checkStatesBlock("k3", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "CI builds the server.")
		rig := newCheckStatesRig(t, remaining+"\n"+checkStatesBlock("k2", ciCheckOrdinary, "The tester verifies the logs."))
		for _, head := range []struct {
			sha, conclusion string
			pr, run         int
		}{{eachHeadH1, "success", 70, 901}, {eachHeadH3, "failure", 71, 902}} {
			rig.ci.webhook(ciJobRepository, head.sha, checkStatesJob, int64(head.run), "completed", head.conclusion, ciRunCompletedAt)
			writeHead(t, rig.database, ciJobRepository, head.pr, head.sha, "open", rig.issue)
			storedResult(t, rig, "k1", "tester", "pass", head.sha, "")
			storedResult(t, rig, "k2", "tester", "fail", head.sha, "")
		}
		before := settleOwed(t, rig)
		wantCISuccess(t, "CI passed at H1 before the outage", eventsOfCheck(before, "k3", eachHeadH1), eachHeadH1)
		wantEvents(t, "CI failed at H3 before the outage", eventsOfCheck(before, "k3", eachHeadH3),
			stateWant{"k3", eachHeadH3, "no", "fail"})

		rig.settler.evidence = failingCIReader{err: errors.New("the CI record's tables do not answer")}
		rig.upload(t, rig.issue, remaining)
		removed := settleOwed(t, rig)
		wantEventSet(t, "the version that removes k2 during the failure", removed,
			stateWant{"", eachHeadH1, "", ""}, stateWant{"", eachHeadH3, "", ""})
		wantQuiet(t, "the removal can make H1 ready", eventsOfCheck(removed, "", eachHeadH1), false)
		wantQuiet(t, "the removal leaves a published failure at H3", eventsOfCheck(removed, "", eachHeadH3), true)
	})
}

func TestAVersionThatSwapsACheckShowsAFollowerAHeadItMadeReady(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	rig.ci.webhook(ciJobRepository, eachHeadH3, checkStatesJob, 902, "completed", "success", ciRunCompletedAt)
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
	settled, err := rig.settler.publish(ctx, rig.issue, nil, 0, checkStatesComputed{heads: []headStates{good}})
	if err != nil {
		t.Fatalf("publish the corrected settle: %v", err)
	}
	if events := checkStateEventsAfter(t, rig.database, after); settled.events != 1 || len(events) != 1 {
		t.Fatalf("the corrected settle says that it published %d events and left %v in the log, want one check state event", settled.events, eventLines(events))
	}
	if !holdsPublishedSet(t, rig.database, rig.issue, ciJobRepository, eachHeadH1) {
		t.Fatal("the corrected settle stored no set at H1")
	}
	if serial, err := checkStatesSerial(ctx, rig.database.Pool, rig.issue); err != nil || serial != 1 {
		t.Fatalf("serial after the corrected settle = %d, %v; want 1", serial, err)
	}
}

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
		PullRequestRefs: []model.CheckStatePullRequestRef{{Repo: ciJobRepository, Number: 70}},
		State:           &state, Reason: "fail", Roles: []string{}, Results: []string{fail}, CICase: "", Serial: 1,
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("the payload of k1 at H1 is\n%s\nwant\n%s", gotJSON, wantJSON)
	}
	parseWithContractsSchema(t, events[0].Raw)

	t.Run("fork payload", func(t *testing.T) {
		const parent = "acme-upstream/widgets"
		rig := newCheckStatesRig(t, checkStatesWithCI)
		writeHead(t, rig.database, parent, 70, eachHeadH3, "open", rig.issue)
		rig.exec(t, `update pull_request_heads set read_via = $2 where repo = $1 and number = 70`, parent, ciJobRepository)
		settleOwed(t, rig)

		rig.ci.webhook(ciJobRepository, eachHeadH3, checkStatesJob, 961, "completed", "success", ciRunCompletedAt)
		published := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH3)
		wantCISuccess(t, "the fork's success", published, eachHeadH3)
		if want := []model.CheckStatePullRequestRef{{Repo: parent, Number: 70}}; !slices.Equal(published[0].Payload.PullRequestRefs, want) {
			t.Fatalf("the fork's event names pull request refs %v, want %v", published[0].Payload.PullRequestRefs, want)
		}
		parseWithContractsSchema(t, published[0].Raw)
	})
}

var publishContractsBun = sync.OnceValue(func() error {
	install := os.Getenv("LEGION_LAZY_BUN_CHECKOUT_INSTALL")
	publisher := os.Getenv("LEGION_LAZY_BUN_CHECKOUT_TOOL")
	if install == "" && publisher == "" &&
		(os.Getenv("TEST_SRCDIR") == "" || os.Getenv("TEST_WORKSPACE") == "" || os.Getenv("TEST_TARGET") == "") {
		return nil
	}
	root := os.Getenv("LEGION_TEST_CHECKOUT")
	if install == "" || publisher == "" || root == "" {
		return fmt.Errorf("the contract parser needs the declared Bun install, publisher, and source tree")
	}
	output, err := exec.CommandContext(context.Background(), "bash", publisher, "publish", install, root).CombinedOutput()
	if err != nil {
		return fmt.Errorf("publish the declared Bun install: %w\n%s", err, output)
	}
	log.Printf("state-event Bun checkout: %s", strings.TrimSpace(string(output)))
	return nil
})

func parseWithContractsSchema(t *testing.T, payloads ...[]byte) {
	t.Helper()
	if err := publishContractsBun(); err != nil {
		t.Fatal(err)
	}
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
// by a document version, a head moved by delivery.UpsertPullRequestHead, a CI run concluded in
// Dispatch's CI record, success or cancelled, by a batch of the CI lane, which marks the issue
// itself (check_states_owe_commit), two runs of the check's job in one attempt of one suite that
// concluded apart, a check CI proves added after its run ended success, failure or cancelled, and a
// new head whose CI run already ended success. An ordinary check added
// is TestAVersionThatAddsACheckShowsAFollowerNoStateOfNoResult's, and a check removed, which
// publishes the head's new set of checks in the set form, is
// TestAVersionThatRemovesACheckShowsAFollowerOnlyAHeadItMadeReady's. It fails at a settler that
// appends no check.state_changed. A state of no result that replaces a fail or a pass, that
// follows a CI run that ended cancelled, or that reads two runs of the check's job in one attempt
// of one suite ambiguous after its run went on, is not quiet: those cases fail at an events.Quiet
// that reads every state of no result quiet, or every one whose CI case is not ended, and the
// added check whose run ended cancelled also at a settler that marks quiet the state of no result
// of every check that held no state at the head, without asking whether its run ended. The added
// check whose run ended failure is shown too, and the yes of the new head's first state: they fail
// at a settler that marks quiet every state of a check that held no state at the head. The yes of
// the added check whose run ended success is quiet, since a check added alone makes no head ready:
// it fails at a settler that shows it. The first state of a CI run at a new head is quiet: it fails
// at a settler that shows it.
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
		t.Run("CI concluded "+ended.conclusion+" through check_states_owe_commit", func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRig(t, checkStatesWithCI)
			rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "in_progress", "", "")
			writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
			started := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1)
			if len(started) != 1 || started[0].state() != "no" || started[0].Payload.CICase != ciCaseNotCompleted {
				t.Fatalf("k3 at H1 while its run goes on: %v, want one event of no with ci_case %s", eventLines(started), ciCaseNotCompleted)
			}
			wantQuiet(t, "k3 at H1 while its run goes on", started, true)
			rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", ended.conclusion, ciRunCompletedAt)
			events := settleOwed(t, rig)
			wantEvents(t, "k3's run concluded", events, stateWant{"k3", eachHeadH1, ended.state, ended.reason})
			if !slices.Equal(events[0].Payload.Roles, ended.roles) || events[0].Payload.CICase != ended.conclusion {
				t.Fatalf("k3 at H1 once its run concluded: roles %v, ci_case %q, want %v and %s", events[0].Payload.Roles, events[0].Payload.CICase, ended.roles, ended.conclusion)
			}
			wantQuiet(t, "k3's run concluded", events, false)
		})
	}
	t.Run("CI concluded ambiguous through check_states_owe_commit", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesWithCI)
		const suite, start = 900, "2026-11-12T09:51:00Z"
		rig.ci.workflowRun(ciJobRepository, eachHeadH1, suite, ciWorkflowPath, "pull_request", suite, 1, ciAttemptStartedAt)
		rig.ci.actionsRun(ciJobRepository, eachHeadH1, checkStatesJob, 901, suite, "in_progress", "", start, "")
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		started := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1)
		if len(started) != 1 || started[0].state() != "no" || started[0].Payload.CICase != ciCaseNotCompleted {
			t.Fatalf("k3 at H1 while its run goes on: %v, want one event of no with ci_case %s", eventLines(started), ciCaseNotCompleted)
		}
		wantQuiet(t, "k3 at H1 while its run goes on", started, true)
		rig.ci.actionsRun(ciJobRepository, eachHeadH1, checkStatesJob, 901, suite, "completed", "success", start, "2026-11-12T09:55:00Z")
		rig.ci.actionsRun(ciJobRepository, eachHeadH1, checkStatesJob, 902, suite, "completed", "failure", start, "2026-11-12T09:56:00Z")
		events := settleOwed(t, rig)
		wantEvents(t, "k3's two runs concluded apart", events, stateWant{"k3", eachHeadH1, "no", "no_result"})
		if events[0].Payload.CICase != "ambiguous" {
			t.Fatalf("k3 at H1 once its two runs concluded apart: ci_case %q, want ambiguous", events[0].Payload.CICase)
		}
		wantQuiet(t, "k3's two runs concluded apart", events, false)
	})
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
			rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", ended.conclusion, ciRunCompletedAt)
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
		rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		events := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1)
		wantEvents(t, "k3 at the new head H1", events, stateWant{"k3", eachHeadH1, "yes", ""})
		wantQuiet(t, "k3 at the new head H1", events, false)
	})
	t.Run("another CI run passes at the same commit", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesBlock("k3", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "CI builds the server."))
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		for _, id := range []int64{901, 902} {
			rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, id, "completed", "success", ciRunCompletedAt)
			events := settleOwed(t, rig)
			what := fmt.Sprintf("passing CI run %d", id)
			wantCISuccess(t, what, events, eachHeadH1)
			if results := events[0].Payload.Results; !slices.Equal(results, []string{fmt.Sprintf("ci-run:%d", id)}) {
				t.Fatalf("%s published results %v", what, results)
			}
		}
		rig.owe(t, rig.issue)
		wantEvents(t, "the same passing run read again", settleOwed(t, rig))
	})
	t.Run("a published pass while the legacy reader is absent", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesBlock("k3", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "CI builds the server."))
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
		before := settleOwed(t, rig)
		wantCISuccess(t, "the published pass", before, eachHeadH1)

		deps := rig.served.deps
		deps.StagedCI = true
		var eventServing bool
		if err := rig.database.Pool.QueryRow(t.Context(), `select serving from ci_lane_serving`).Scan(&eventServing); err != nil || eventServing {
			t.Fatalf("legacy serving configuration not in effect: serving=%t, err=%v", eventServing, err)
		}
		rig.settler = rig.settlerOf(t, deps, "legacy CI without a bus", checkStatesHooks{})
		if rig.settler.ciRecords != nil {
			t.Fatal("the fixture unexpectedly provided a legacy reader")
		}
		rig.owe(t, rig.issue)
		wantEvents(t, "legacy CI read without a reader", settleOwed(t, rig))
		wantPublished(t, "legacy CI read without a reader", rig, "k3", ciJobRepository, eachHeadH1,
			stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}})
		marks := marksHeld(t, rig.database, rig.issue)
		if len(marks) != 1 || marks[0].failures != 1 {
			t.Fatalf("the unread legacy CI record left retry marks %+v, want one first retry", marks)
		}
	})
	t.Run("CI recovery makes a head ready after its ordinary checks passed", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesWithCI)
		rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
		evidence := rig.settler.evidence
		rig.settler.evidence = failingCIReader{err: errors.New("the CI record's tables do not answer")}
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		storedResult(t, rig, "k1", "tester", "pass", eachHeadH1, "")
		storedResult(t, rig, "k2", "tester", "pass", eachHeadH1, "")
		ordinary := settleOwed(t, rig)
		wantEventSet(t, "ordinary checks passed", ordinary,
			stateWant{"k1", eachHeadH1, "yes", ""}, stateWant{"k2", eachHeadH1, "yes", ""})
		marks := marksHeld(t, rig.database, rig.issue)
		if len(marks) != 1 || marks[0].failures != 1 {
			t.Fatalf("the failure left %v, want one CI retry mark", marks)
		}
		rig.settler.evidence = evidence
		rig.exec(t, `update check_states_owed set due_at = now() where id = $1`, marks[0].id)
		recovered := settleOwed(t, rig)
		wantCISuccess(t, "CI passed on recovery", recovered, eachHeadH1)
		wantQuiet(t, "the recovered check made the head ready", recovered, false)
	})
}

func TestEachKindOfCIChangePublishesTheNewStateInLegacyMode(t *testing.T) {
	t.Parallel()
	for _, ended := range []struct {
		conclusion, state, reason string
		roles                     []string
	}{
		{"success", "yes", "", []string{ciResultRole}},
		{"cancelled", "no", "no_result", []string{}},
	} {
		t.Run("CI settled "+ended.conclusion+" through check_states_owe", func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{})
			owner, name, _ := strings.Cut(ciJobRepository, "/")
			rig.listener.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "in_progress", "", "")
			writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
			started := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1)
			if len(started) != 1 || started[0].state() != "no" || started[0].Payload.CICase != ciCaseNotCompleted {
				t.Fatalf("k3 at H1 while its run goes on: %v, want one event of no with ci_case %s", eventLines(started), ciCaseNotCompleted)
			}
			wantQuiet(t, "k3 at H1 while its run goes on", started, true)
			rig.listener.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "completed", ended.conclusion, time.Now().UTC().Format(time.RFC3339))
			rig.owe(t, rig.issue)
			events := settleOwed(t, rig)
			wantEvents(t, "k3's run concluded", events, stateWant{"k3", eachHeadH1, ended.state, ended.reason})
			if !slices.Equal(events[0].Payload.Roles, ended.roles) || events[0].Payload.CICase != ended.conclusion {
				t.Fatalf("k3 at H1 once its run concluded: roles %v, ci_case %q, want %v and %s", events[0].Payload.Roles, events[0].Payload.CICase, ended.roles, ended.conclusion)
			}
			wantQuiet(t, "k3's run concluded", events, false)
		})
	}
	t.Run("CI settled ambiguous through check_states_owe", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{})
		owner, name, _ := strings.Cut(ciJobRepository, "/")
		const suite, start = 900, "2026-11-12T09:51:00Z"
		rig.listener.workflowRun(owner, name, 70, eachHeadH1, suite, ciWorkflowPath, "pull_request", suite, 1, ciAttemptStartedAt)
		rig.listener.actionsRun(owner, name, 70, eachHeadH1, checkStatesJob, 901, suite, "in_progress", "", start, "")
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		started := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1)
		if len(started) != 1 || started[0].state() != "no" || started[0].Payload.CICase != ciCaseNotCompleted {
			t.Fatalf("k3 at H1 while its run goes on: %v, want one event of no with ci_case %s", eventLines(started), ciCaseNotCompleted)
		}
		wantQuiet(t, "k3 at H1 while its run goes on", started, true)
		rig.listener.actionsRun(owner, name, 70, eachHeadH1, checkStatesJob, 901, suite, "completed", "success", start, "2026-11-12T09:55:00Z")
		rig.listener.actionsRun(owner, name, 70, eachHeadH1, checkStatesJob, 902, suite, "completed", "failure", start, "2026-11-12T09:56:00Z")
		rig.owe(t, rig.issue)
		events := settleOwed(t, rig)
		wantEvents(t, "k3's two runs concluded apart", events, stateWant{"k3", eachHeadH1, "no", "no_result"})
		if events[0].Payload.CICase != "ambiguous" {
			t.Fatalf("k3 at H1 once its two runs concluded apart: ci_case %q, want ambiguous", events[0].Payload.CICase)
		}
		wantQuiet(t, "k3's two runs concluded apart", events, false)
	})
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
			rig := newCheckStatesRigWith(t, checkStatesTwoChecks, checkStatesRigOptions{})
			owner, name, _ := strings.Cut(ciJobRepository, "/")
			rig.listener.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "completed", ended.conclusion, time.Now().UTC().Format(time.RFC3339))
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
		rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{})
		owner, name, _ := strings.Cut(ciJobRepository, "/")
		rig.listener.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "completed", "success", time.Now().UTC().Format(time.RFC3339))
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		events := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1)
		wantEvents(t, "k3 at the new head H1", events, stateWant{"k3", eachHeadH1, "yes", ""})
		wantQuiet(t, "k3 at the new head H1", events, false)
	})
	t.Run("the bus drops and comes back, then a rerun fails", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRigWith(t, checkStatesWithCI, checkStatesRigOptions{})
		owner, name, _ := strings.Cut(ciJobRepository, "/")
		pass := stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}}
		rig.listener.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		wantCISuccess(t, "k3 before the drop", eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1), eachHeadH1)

		records := rig.settler.ciRecords
		conn := testnats.Connect(t, rig.listener.uri)
		rig.settler.ciRecords = rig.listener.open(conn)
		conn.Close()
		rig.owe(t, rig.issue)
		began := databaseNow(t, rig.database.Pool)
		wantEvents(t, "the bus is down", settleOwed(t, rig))
		ended := databaseNow(t, rig.database.Pool)
		wantPublished(t, "the bus is down", rig, "k3", ciJobRepository, eachHeadH1, pass)
		wantRetryDuring(t, marksHeld(t, rig.database, rig.issue), began, ended, rig.settler.schedule.retry)

		rig.settler.ciRecords = records
		rig.exec(t, `update check_states_owed set due_at = now() where issue_key = $1`, rig.issue)
		wantEvents(t, "the bus is back with the same record", settleOwed(t, rig))
		wantPublished(t, "the bus is back with the same record", rig, "k3", ciJobRepository, eachHeadH1, pass)
		if left := marksOf(t, rig.database, rig.issue); left != 0 {
			t.Fatalf("the completed read left %d marks, want none", left)
		}

		rig.listener.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 902, "completed", "failure",
			ciTime(t, ciRunCompletedAt).Add(5*time.Minute).Format(time.RFC3339))
		rig.owe(t, rig.issue)
		failed := settleOwed(t, rig)
		wantEvents(t, "the rerun failed", failed, stateWant{"k3", eachHeadH1, "no", "fail"})
		wantQuiet(t, "the rerun failed", failed, false)
	})
}

func TestAResetOfTheEventLogPublishesNoStateAgain(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesWithCI)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	storedResult(t, rig, "k1", "tester", "pass", eachHeadH1, "")
	storedResult(t, rig, "k2", "tester", "fail", eachHeadH1, "")
	if before := settleOwed(t, rig); len(before) == 0 {
		t.Fatal("the settle before the reset published no event")
	}

	rig.exec(t, `truncate events restart identity cascade`)
	rig.owe(t, rig.issue)
	wantEvents(t, "the first settle after the reset", settleOwed(t, rig))

	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 902, "completed", "failure",
		ciTime(t, ciRunCompletedAt).Add(5*time.Minute).Format(time.RFC3339))
	wantEvents(t, "a run that fails after the reset", settleOwed(t, rig), stateWant{"k3", eachHeadH1, "no", "fail"})
	rig.owe(t, rig.issue)
	wantEvents(t, "the same failure read again", settleOwed(t, rig))
}

func TestOneEventForEachChangeOfAStateOrResultReference(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	settleOwed(t, rig)
	writes := []struct {
		check, role, verdict, what string
		want                       []stateWant
		roles                      []string
	}{
		{"k1", "implementer", "pass", "the implementer's pass of k1", []stateWant{{"k1", eachHeadH1, "yes", ""}}, []string{"implementer"}},
		{"k1", "implementer", "pass", "the implementer's second pass of k1", []stateWant{{"k1", eachHeadH1, "yes", ""}}, []string{"implementer"}},
		{"k1", "tester", "pass", "the tester's pass of k1", []stateWant{{"k1", eachHeadH1, "yes", ""}}, []string{"implementer", "tester"}},
		{"k2", "tester", "fail", "the tester's fail of k2", []stateWant{{"k2", eachHeadH1, "no", "fail"}}, []string{}},
		{"k2", "tester", "fail", "the tester's second fail of k2", []stateWant{{"k2", eachHeadH1, "no", "fail"}}, []string{}},
	}
	var counts []int
	published := make([][]checkStatesEvent, len(writes))
	results := make([]string, len(writes))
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
	if want := []int{1, 1, 1, 1, 1}; !slices.Equal(counts, want) {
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
	for _, i := range []int{1, 4} {
		if refs := published[i][0].Payload.Results; !slices.Equal(refs, []string{results[i]}) {
			t.Fatalf("%s published results %v, want its new result %s", writes[i].what, refs, results[i])
		}
	}
	rig.owe(t, rig.issue)
	wantEvents(t, "settling the same state and result references again", settleOwed(t, rig))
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

// TestTheBacklogStaysQuietWhenItsFirstReadFails: a process starts with a state no event carried yet,
// and its first read of CI fails. The settle that reads it again publishes the state quietly, as the
// backlog it still is. It fails where the failed settle forgets the backlog.
func TestTheBacklogStaysQuietWhenItsFirstReadFails(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesBlock("k3", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "CI builds the server at the head."))
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantCISuccess(t, "k3 at H1", settleOwed(t, rig), eachHeadH1)
	rig.exec(t, `update check_states set event_seq = 0 where issue_key = $1`, rig.issue)
	rig.exec(t, `update check_state_sets set event_seq = 0 where issue_key = $1`, rig.issue)

	started := rig.newSettler(t, "a process that starts while CI cannot be read")
	if err := started.readBacklog(poolguard.WithTransactionTracking(t.Context())); err != nil {
		t.Fatalf("read the backlog at the start: %v", err)
	}
	evidence := started.evidence
	started.evidence = failingCIReader{err: errors.New("the CI record's tables do not answer")}
	rig.owe(t, rig.issue)
	if events := settleOwedBy(t, rig.database, started); len(events) != 0 {
		t.Fatalf("the settle whose CI read failed published %v, want nothing", eventLines(events))
	}
	started.evidence = evidence
	rig.exec(t, `update check_states_owed set due_at = now() where issue_key = $1`, rig.issue)
	events := settleOwedBy(t, rig.database, started)
	wantCISuccess(t, "the settle that reads CI again", events, eachHeadH1)
	wantQuiet(t, "the settle that reads CI again", events, true)
}

// TestAHeadWhoseCICannotBeReadSilencesNoOtherHead: k3 passed at two heads. The read of H1's CI fails
// in the settle that reads a failure of the job at H2. H2 publishes its one no, and H1 publishes
// nothing and keeps its yes. It fails where a failed read counts for the check at every head.
func TestAHeadWhoseCICannotBeReadSilencesNoOtherHead(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesBlock("k3", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "CI builds the server at the head."))
	for index, head := range []string{eachHeadH1, eachHeadH2} {
		rig.ci.webhook(ciJobRepository, head, checkStatesJob, int64(901+index), "completed", "success", ciRunCompletedAt)
		writeHead(t, rig.database, ciJobRepository, 70+index, head, "open", rig.issue)
	}
	wantEvents(t, "k3 at both heads", settleOwed(t, rig), stateWant{"k3", eachHeadH1, "yes", ""}, stateWant{"k3", eachHeadH2, "yes", ""})

	rig.settler.evidence = unreadCI{Reader: rig.settler.evidence, head: eachHeadH1}
	rig.ci.webhook(ciJobRepository, eachHeadH2, checkStatesJob, 903, "completed", "failure", ciTime(t, ciRunCompletedAt).Add(5*time.Minute).Format(time.RFC3339))
	rig.owe(t, rig.issue)
	wantEvents(t, "the settle that reads one head's failure and not the other's CI", settleOwed(t, rig), stateWant{"k3", eachHeadH2, "no", "fail"})
	wantPublished(t, "after it", rig, "k3", ciJobRepository, eachHeadH1, stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}})
}

func TestAReplacedHeadKeepsItsStateWhileCICannotBeRead(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesBlock("k3", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "CI builds the server at the head."))
	heads := []string{eachHeadH1, eachHeadH2}
	writeHeadOf(t, rig.database, ciJobRepository, 70, rig.issue, prEventOf("opened", eachHeadH1, 0))
	writeHeadOf(t, rig.database, ciJobRepository, 70, rig.issue, pushOf(eachHeadH1, eachHeadH2, 10))
	for index, head := range heads {
		rig.ci.webhook(ciJobRepository, head, checkStatesJob, int64(901+index), "completed", "success", ciRunCompletedAt)
	}
	wantEventSet(t, "k3 at the replaced and the current head", settleOwed(t, rig), stateWant{"k3", eachHeadH1, "yes", ""}, stateWant{"k3", eachHeadH2, "yes", ""})

	evidence := rig.settler.evidence
	rig.settler.evidence = unreadCI{Reader: evidence}
	oweNow := func() {
		rig.owe(t, rig.issue)
		rig.exec(t, `update check_states_owed set due_at = now() where issue_key = $1`, rig.issue)
	}
	for range 2 {
		oweNow()
		wantEvents(t, "a settle that cannot read CI", settleOwed(t, rig))
		for _, head := range heads {
			wantPublished(t, "a settle that cannot read CI", rig, "k3", ciJobRepository, head, stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}})
		}
	}

	rig.settler.evidence = evidence
	rig.ci.webhook(ciJobRepository, eachHeadH1, checkStatesJob, 903, "completed", "failure", ciTime(t, ciRunCompletedAt).Add(5*time.Minute).Format(time.RFC3339))
	oweNow()
	wantEvents(t, "the settle that reads CI again", settleOwed(t, rig), stateWant{"k3", eachHeadH1, "no", "fail"})
}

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

func wireQuiet(t *testing.T, event checkStatesEvent) bool {
	t.Helper()
	var stored map[string]any
	if err := json.Unmarshal(event.Raw, &stored); err != nil {
		t.Fatalf("decode %s: %v", event.Raw, err)
	}
	return events.Quiet(model.Event{Type: model.CheckStateChangedEventType, Actor: event.Actor, Payload: stored})
}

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

func wantStoredSeqs(t *testing.T, what string, rig *checkStatesRig, head string, want map[string]int64) {
	t.Helper()
	if got := storedSeqs(t, rig, head); !maps.Equal(got, want) {
		t.Fatalf("%s: the rows at %.6s name the seqs %v, want %v", what, head, got, want)
	}
}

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
