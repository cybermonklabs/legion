// check_states_publish_test.go holds what the settler publishes (check_states.go): one state of
// each `before_merge` check at each open head, one check.state_changed event for each change of a
// state and none where nothing changed, the payload each event carries, the set form of a head
// whose set of checks moved, and the serial. The rig is check_states_test.go's.
package api

//ci:reads packages/contracts/src/** TestTheStateEventNamesTheCheckTheHeadItsPullRequestTheStateAndTheReason and TestTheSetFormNamesAHeadsChecksAndKeepsTheSerialsContiguous run `bun -e` in packages/contracts, importing ./src/index.ts to parse stored check.state_changed payloads with CheckStateChangedEventPayloadSchema
//ci:reads packages/contracts/package.json TestTheStateEventNamesTheCheckTheHeadItsPullRequestTheStateAndTheReason runs bun in packages/contracts, which reads the package's manifest
//ci:reads packages/contracts/tsconfig.json TestTheStateEventNamesTheCheckTheHeadItsPullRequestTheStateAndTheReason runs bun in packages/contracts, which reads its tsconfig

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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
	if _, _, err := rig.settler.publish(ctx, rig.issue, nil, 0, checkStatesComputed{heads: []headStates{good, bad}}, true); err == nil {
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
	events, _, err := rig.settler.publish(ctx, rig.issue, nil, 0, checkStatesComputed{heads: []headStates{good}}, true)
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
// record holds as concluded, whose settlement the test stands in for with check_states_owe, a
// check removed, which publishes the head's new set of checks in the set form, and a read of the
// record that failed, which publishes unknown for read_failed and leaves one mark for a later
// read. It fails at a settler that appends no check.state_changed.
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
		wantEvents(t, "the fail retracted", settleOwed(t, rig), stateWant{"k1", eachHeadH1, "no", "no_result"})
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
	t.Run("CI settled through check_states_owe", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesWithCI)
		owner, name, _ := strings.Cut(ciJobRepository, "/")
		rig.ci.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "in_progress", "", "")
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		started := eventsOfCheck(settleOwed(t, rig), "k3", eachHeadH1)
		if len(started) != 1 || started[0].state() != "no" || started[0].Payload.CICase != ciCaseNotCompleted {
			t.Fatalf("k3 at H1 while its run goes on: %v, want one event of no with ci_case %s", eventLines(started), ciCaseNotCompleted)
		}
		rig.ci.webhook(owner, name, 70, eachHeadH1, checkStatesJob, 901, "completed", "success", time.Now().UTC().Format(time.RFC3339))
		rig.owe(t, rig.issue)
		events := settleOwed(t, rig)
		wantEvents(t, "k3's run concluded", events, stateWant{"k3", eachHeadH1, "yes", ""})
		if !slices.Equal(events[0].Payload.Roles, []string{ciResultRole}) || events[0].Payload.CICase != "success" {
			t.Fatalf("k3 at H1 once its run passed: roles %v, ci_case %q, want [ci] and success", events[0].Payload.Roles, events[0].Payload.CICase)
		}
	})
	t.Run("a removed check", func(t *testing.T) {
		t.Parallel()
		rig := newCheckStatesRig(t, checkStatesTwoChecks)
		writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
		settleOwed(t, rig)
		rig.upload(t, rig.issue, checkStatesBlock("k1", ciCheckOrdinary, "The server records a result against a check."))
		events := settleOwed(t, rig)
		wantEvents(t, "k2 removed", events, stateWant{"", eachHeadH1, "", ""})
		if !slices.Equal(events[0].Payload.Checks, []string{"k1"}) {
			t.Fatalf("the set form names the checks %v, want [k1]", events[0].Payload.Checks)
		}
		if _, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, eachHeadH1, "k2"); held {
			t.Fatal("the state of k2, which the document no longer holds, is still published")
		}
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

// TestTheBacklogAProcessStartedWithIsQuietAndAChangeIsNot: the first start of a release that
// appends check.state_changed publishes each state a release that withheld it stored, none of them
// a change anybody made then, so those events are quiet; a change is not. ACME-1's head H1
// appears and its states settle, k1 and k2 no for no_result. Then the rows of both states and of
// H1's set are written as such a release leaves them, naming no event, and a process starts: its
// settler reads them as its backlog. (1) After the start the tester's fail of k2 at H1 changes
// k2's state. The first settle publishes k1 no for no_result quiet, the backlog's as stored, and
// k2 no for fail not quiet; both carry H1's set, so no set form comes. (2) Such a release, still
// running, stores k1 again with no event after the start: the next settle publishes k1 not quiet,
// since the first settle's commit dropped ACME-1 from the backlog. (3) A process that read no
// backlog marks nothing quiet. Each event is read as its payload holds it and as events.Quiet,
// which the outbox puts on the wire, reads the payload the log stored. It fails at a settler that
// marks no event quiet (k1 in (1)), at one that marks quiet every row no event carried (k2 in (1),
// k1 in (2) and in (3)), and at one that keeps an issue in its backlog after its settle (k1 in (2)).
func TestTheBacklogAProcessStartedWithIsQuietAndAChangeIsNot(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	ctx := poolguard.WithTransactionTracking(t.Context())
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	wantEvents(t, "H1 appears", settleOwed(t, rig), stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"})

	rig.exec(t, `update check_states set event_seq = 0 where issue_key = $1`, rig.issue)
	rig.exec(t, `update check_state_sets set event_seq = 0 where issue_key = $1`, rig.issue)
	started := rig.newSettler(t, "a process that starts after a release that withheld the event")
	if err := started.readBacklog(ctx); err != nil {
		t.Fatalf("read the backlog at the start: %v", err)
	}
	eachHeadResult(t, rig.handler, rig.issue, "k2", "tester", "fail", eachHeadH1)
	first := settleBy(t, rig, started)
	wantEvents(t, "the first settle after the start", first,
		stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "fail"})
	wantQuiet(t, "the first settle after the start", first, true, false)

	rig.exec(t, `update check_states set event_seq = 0 where issue_key = $1 and check_block_id = 'k1'`, rig.issue)
	again := settleBy(t, rig, started)
	wantEvents(t, "the settle of k1 stored with no event after the start", again, stateWant{"k1", eachHeadH1, "no", "no_result"})
	wantQuiet(t, "the settle of k1 stored with no event after the start", again, false)

	rig.exec(t, `update check_states set event_seq = 0 where issue_key = $1 and check_block_id = 'k1'`, rig.issue)
	unread := settleBy(t, rig, rig.settler)
	wantEvents(t, "the settle of a process that read no backlog", unread, stateWant{"k1", eachHeadH1, "no", "no_result"})
	wantQuiet(t, "the settle of a process that read no backlog", unread, false)
}

// TestABacklogWaitsWhileAProcessOfAnotherBuildLives: the outbox's publisher marks an event quiet on
// the wire by its own build's events.Quiet, and a build that withholds check.state_changed reads
// no Quiet of it, so while a process of another build lives, a pass leaves an issue the backlog
// holds. ACME-1's states at H1 settle, and their rows are written as a release that withheld the
// event leaves them. A process of another build is registered live, and a process of this build
// starts. Its pass publishes nothing, and ACME-1 still holds its rows with no event. Once the
// other build's process is gone, the next pass publishes k1 and k2, both quiet. It fails at a pass
// that settles the backlog whatever builds the fleet serves: its first pass publishes both.
func TestABacklogWaitsWhileAProcessOfAnotherBuildLives(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	ctx := poolguard.WithTransactionTracking(t.Context())
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	settleOwed(t, rig)
	rig.exec(t, `update check_states set event_seq = 0 where issue_key = $1`, rig.issue)
	rig.exec(t, `update check_state_sets set event_seq = 0 where issue_key = $1`, rig.issue)
	rig.exec(t, `insert into server_processes (instance, commit, signing_keys, heartbeat_at)
		values (gen_random_uuid(), 'a-build-that-withholds-the-event', '{fingerprint}', now() + interval '1 hour')`)
	started := rig.newSettler(t, "a process that starts while another build lives")
	if err := started.readBacklog(ctx); err != nil {
		t.Fatalf("read the backlog at the start: %v", err)
	}
	after := lastEventID(t, rig.database)
	started.pass(ctx)
	if held := checkStateEventsAfter(t, rig.database, after); len(held) != 0 {
		t.Fatalf("a pass while a process of another build lives published %v, want nothing", eventLines(held))
	}
	if unpublished, err := holdsUnpublishedStates(ctx, rig.database.Pool, rig.issue); err != nil || !unpublished {
		t.Fatalf("%s holds a state no event published: %t (%v), want true", rig.issue, unpublished, err)
	}
	rig.exec(t, `delete from server_processes where commit = 'a-build-that-withholds-the-event'`)
	started.pass(ctx)
	published := checkStateEventsAfter(t, rig.database, after)
	wantEvents(t, "the pass once every process serves this build", published,
		stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"})
	wantQuiet(t, "the pass once every process serves this build", published, true, true)
}

// TestABacklogIsPublishedInBoundedTransactionsEachRowOnceInOrder: the first start of this release
// publishes an issue's backlog in transactions of whole heads, each appending at most the
// schedule's backlogEvents events, and publishes each row of it once, in the order one settle of
// the issue publishes its states. ACME-1 has five open pull requests, each at a head of its own,
// and three checks: its settle publishes fifteen states, k1 to k3 at each head in turn, with the
// serials 1 to 15. Every row is then written as a release that withheld the event leaves it, and a
// process starts. Its passes publish the same fifteen states, quiet, in the same order, with the
// serials 16 to 30; each row then names the seq of its event, and the set at each head the seq of
// that head's k3. No transaction of them appends more than four events, and ACME-1 is left with no
// mark. It fails at a settler that publishes an issue's backlog in one transaction: that one
// transaction appends all fifteen.
func TestABacklogIsPublishedInBoundedTransactionsEachRowOnceInOrder(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesThreeChecks)
	heads := backlogHeads(t, rig, 5)
	var want []stateWant
	for _, head := range heads {
		for _, check := range []string{"k1", "k2", "k3"} {
			want = append(want, stateWant{check, head, "no", "no_result"})
		}
	}
	wantEvents(t, "the settle of the five heads", settleOwed(t, rig), want...)

	started := startWithBacklog(t, rig, checkStatesTestSchedule, false)
	after := lastEventID(t, rig.database)
	passUntilPublished(t, rig, started)
	backlog := checkStateEventsAfter(t, rig.database, after)
	wantEvents(t, "the backlog's passes", backlog, want...)
	wantQuiet(t, "the backlog's passes", backlog, slices.Repeat([]bool{true}, len(backlog))...)
	for index, event := range backlog {
		if event.Payload.Serial != int64(16+index) {
			t.Fatalf("the backlog's event %d, %s, carries the serial %d, want %d", index, event.line(), event.Payload.Serial, 16+index)
		}
	}
	for index, head := range heads {
		at := backlog[3*index : 3*index+3]
		wantStoredSeqs(t, "after the backlog", rig, head, map[string]int64{"k1": at[0].Seq, "k2": at[1].Seq, "k3": at[2].Seq, "": at[2].Seq})
	}
	if sizes := eventTransactionSizes(t, rig, rig.issue, after); len(sizes) < 2 || slices.Max(sizes) > checkStatesTestSchedule.backlogEvents {
		t.Fatalf("the backlog's events committed in transactions of %v events, want more than one of at most %d", sizes, checkStatesTestSchedule.backlogEvents)
	}
	if held := marksOf(t, rig.database, rig.issue); held != 0 {
		t.Fatalf("the backlog's passes left %d marks of %s, want none", held, rig.issue)
	}
}

// TestAWriteToAnIssueWhoseBacklogSettlesWaitsForOneBoundedTransaction: a settle holds its issue's
// owner lock until its transaction ends, so a write to an issue whose backlog the first start of
// this release publishes waits for one of the backlog's bounded transactions at most, never for
// the whole backlog. ACME-1 has five open heads and three checks, its fifteen rows are written as a
// release that withheld the event leaves them, and a process starts. The test holds ACME-1's row
// of k1 at the first head, so the pass's first transaction waits on that row while it holds
// ACME-1's owner lock, and a person's comment on ACME-1 queues behind that transaction. Once the
// hold ends, the comment commits after at most four of the backlog's events, and the passes after
// it publish the other states. It fails at a settler that publishes an issue's backlog in one
// transaction: the comment commits after all fifteen.
func TestAWriteToAnIssueWhoseBacklogSettlesWaitsForOneBoundedTransaction(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesThreeChecks)
	ctx := poolguard.WithTransactionTracking(t.Context())
	heads := backlogHeads(t, rig, 5)
	settleOwed(t, rig)
	started := startWithBacklog(t, rig, checkStatesTestSchedule, false)
	after := lastEventID(t, rig.database)

	hold, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the hold of k1's row: %v", err)
	}
	defer hold.Rollback(context.Background())
	if _, err := hold.Exec(t.Context(), `
		select 1 from check_states where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = 'k1' for update`,
		rig.issue, ciJobRepository, heads[0]); err != nil {
		t.Fatalf("hold k1's row at the first head: %v", err)
	}
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		started.pass(ctx)
	}()
	storetest.WaitForLockWaiters(t, hold, 1)
	// The comment runs on a backend of its own, so the test knows that backend, and not another
	// session, is the one queued behind the settle (docs/testing.md, "A test reads a lock wait from
	// pg_locks").
	commentHandler, commentPID := oneConnectionHandler(t, rig.served.deps)
	commented := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		commented <- dispatchRequest(t, commentHandler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
			map[string]any{"body": "Written while the backlog settles."}, "alice")
	}()
	if response, early := storetest.WaitForQueuedBehind(t, hold, commentPID, commented); early {
		t.Fatalf("the comment answered %d before it queued behind the settle: %s", response.Code, response.Body.String())
	}
	if err := hold.Rollback(t.Context()); err != nil {
		t.Fatalf("end the hold of k1's row: %v", err)
	}
	if response := awaitResponse(t, commented); response.Code != http.StatusCreated {
		t.Fatalf("the comment: status=%d body=%s", response.Code, response.Body.String())
	}
	testwait.Receive(t, "the pass the comment waited on", passed)
	passUntilPublished(t, rig, started)

	var commentSeq int64
	if err := rig.database.Pool.QueryRow(ctx, `
		select seq from events where type = 'comment.created' and issue_key = $1 and id > $2`, rig.issue, after).Scan(&commentSeq); err != nil {
		t.Fatalf("read the comment's event: %v", err)
	}
	var before int
	if err := rig.database.Pool.QueryRow(ctx, `
		select count(*) from events where type = 'check.state_changed' and issue_key = $1 and id > $2 and seq < $3`,
		rig.issue, after, commentSeq).Scan(&before); err != nil {
		t.Fatalf("count the backlog's events before the comment: %v", err)
	}
	if before > checkStatesTestSchedule.backlogEvents {
		t.Fatalf("the comment committed after %d of the backlog's events, want at most one bounded transaction's %d", before, checkStatesTestSchedule.backlogEvents)
	}
	if published := checkStateEventsAfter(t, rig.database, after); len(published) != 15 {
		t.Fatalf("the backlog's passes published %v, want the fifteen states", eventLines(published))
	}
}

// TestABacklogWaitsWhileTheOutboxOwesMoreThanItsBoundAndALiveSettleDoesNot: a pass starts no
// settle of an issue the backlog holds while the outbox owes more events than the schedule's
// backlogOutboxDue, so the backlog never puts a deep queue of events ahead of a live one; an issue
// the backlog does not hold settles all the same. ACME-1 and ACME-2 each have an open head and two
// checks. ACME-1's rows are written as a release that withheld the event leaves them, and a
// process whose outbox publishes starts, with a bound of three events; the rig's outbox has sent
// none of the rig's events. The tester's fail of k2 at ACME-2's head is published by the next pass,
// and ACME-1's states are not: ACME-1 still holds them with no event. Once the outbox has sent
// every event, the next pass publishes ACME-1's k1 and k2, quiet. It fails at a pass that settles
// the backlog whatever the outbox owes: its first pass publishes ACME-1's states too.
func TestABacklogWaitsWhileTheOutboxOwesMoreThanItsBoundAndALiveSettleDoesNot(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	ctx := poolguard.WithTransactionTracking(t.Context())
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	live := rig.fileIssue(t, "A change whose states are live")
	rig.upload(t, live, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 71, eachHeadH3, "open", live)
	settleOwed(t, rig)
	schedule := checkStatesTestSchedule
	schedule.backlogOutboxDue = 3
	started := startWithBacklog(t, rig, schedule, true)
	var owed int
	if err := rig.database.Pool.QueryRow(ctx, `select count(*) from events where published_at is null`).Scan(&owed); err != nil {
		t.Fatalf("count the events the outbox owes: %v", err)
	}
	if owed <= schedule.backlogOutboxDue {
		t.Fatalf("the outbox owes %d events, want more than the bound %d", owed, schedule.backlogOutboxDue)
	}

	eachHeadResult(t, rig.handler, live, "k2", "tester", "fail", eachHeadH3)
	after := lastEventID(t, rig.database)
	started.pass(ctx)
	wantEvents(t, "the pass while the outbox owes more than the bound", checkStateEventsAfter(t, rig.database, after),
		stateWant{"k2", eachHeadH3, "no", "fail"})
	if unpublished, err := holdsUnpublishedStates(ctx, rig.database.Pool, rig.issue); err != nil || !unpublished {
		t.Fatalf("%s holds a state no event published: %t (%v), want true", rig.issue, unpublished, err)
	}

	rig.exec(t, `update events set published_at = now() where published_at is null`)
	after = lastEventID(t, rig.database)
	started.pass(ctx)
	published := checkStateEventsAfter(t, rig.database, after)
	wantEvents(t, "the pass once the outbox has sent every event", published,
		stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"})
	wantQuiet(t, "the pass once the outbox has sent every event", published, true, true)
}

// TestALiveIssueSettlesInEveryPassWhateverTheBacklogHolds: an issue the backlog does not hold takes
// a place of a pass that no issue the backlog holds can take, and settles before them, so neither
// the backlog's pace nor a process of another build delays it. ACME-1's rows are written as a
// release that withheld the event leaves them, and a process starts with a batch of one issue.
// ACME-1 is then marked by a mark that changes nothing, and the tester's fail of k2 at ACME-2's
// head marks ACME-2 after it. The next pass publishes ACME-2's fail alone, ACME-1's mark costing it
// a round that appends nothing, and the pass after it ACME-1's k1 and k2, quiet; while a process
// of another build lives, neither pass publishes anything of ACME-1. It fails at a pass that reads
// the backlog and the other issues in one batch: ACME-1's older mark takes the batch's one place,
// so ACME-2 waits.
func TestALiveIssueSettlesInEveryPassWhateverTheBacklogHolds(t *testing.T) {
	t.Parallel()
	for _, otherBuild := range []bool{false, true} {
		t.Run(fmt.Sprintf("another build lives %t", otherBuild), func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRig(t, checkStatesTwoChecks)
			ctx := poolguard.WithTransactionTracking(t.Context())
			writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
			live := rig.fileIssue(t, "A change whose states are live")
			rig.upload(t, live, checkStatesTwoChecks)
			writeHead(t, rig.database, ciJobRepository, 71, eachHeadH3, "open", live)
			settleOwed(t, rig)
			schedule := checkStatesTestSchedule
			schedule.batch = 1
			started := startWithBacklog(t, rig, schedule, false)
			rig.owe(t, rig.issue)
			if otherBuild {
				rig.exec(t, `insert into server_processes (instance, commit, signing_keys, heartbeat_at)
					values (gen_random_uuid(), 'a-build-that-withholds-the-event', '{fingerprint}', now() + interval '1 hour')`)
			}
			eachHeadResult(t, rig.handler, live, "k2", "tester", "fail", eachHeadH3)

			after := lastEventID(t, rig.database)
			started.pass(ctx)
			first := checkStateEventsAfter(t, rig.database, after)
			wantEvents(t, "the pass", first, stateWant{"k2", eachHeadH3, "no", "fail"})
			wantQuiet(t, "the pass", first, false)
			after = lastEventID(t, rig.database)
			started.pass(ctx)
			var want []stateWant
			var quiet []bool
			if !otherBuild {
				want = []stateWant{{"k1", eachHeadH1, "no", "no_result"}, {"k2", eachHeadH1, "no", "no_result"}}
				quiet = []bool{true, true}
			}
			second := checkStateEventsAfter(t, rig.database, after)
			wantEvents(t, "the pass after it", second, want...)
			wantQuiet(t, "the pass after it", second, quiet...)
		})
	}
}

// TestAChangeOnADrainingBacklogGoesAheadOfItsQuietHeads: a change to an issue the backlog holds
// goes in the next pass, ahead of the issue's quiet events, though the backlog's bounds let the
// backlog through and the change is at the issue's last head. ACME-1 has three open heads of two
// checks, its rows written as a release that withheld the event leaves them, and a process with
// no outbox starts with a bound of four events, so one round could publish the first two heads.
// The tester's fail of k2 at the last head marks ACME-1. The next pass publishes that fail alone,
// not quiet, and leaves ACME-1 no mark; the passes after it publish the other five states, quiet,
// the first head's first. It fails at a round that walks the heads in order for a marked issue,
// which publishes the first two heads and leaves the fail for a later pass.
func TestAChangeOnADrainingBacklogGoesAheadOfItsQuietHeads(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	ctx := poolguard.WithTransactionTracking(t.Context())
	heads := backlogHeads(t, rig, 3)
	settleOwed(t, rig)
	started := startWithBacklog(t, rig, checkStatesTestSchedule, false)
	eachHeadResult(t, rig.handler, rig.issue, "k2", "tester", "fail", heads[2])

	after := lastEventID(t, rig.database)
	started.pass(ctx)
	first := checkStateEventsAfter(t, rig.database, after)
	wantEvents(t, "the pass after the tester's fail", first, stateWant{"k2", heads[2], "no", "fail"})
	wantQuiet(t, "the pass after the tester's fail", first, false)
	if held := marksOf(t, rig.database, rig.issue); held != 0 {
		t.Fatalf("the round of the change left %d marks of %s, want none", held, rig.issue)
	}
	after = lastEventID(t, rig.database)
	passUntilPublished(t, rig, started)
	rest := checkStateEventsAfter(t, rig.database, after)
	wantEvents(t, "the passes after it", rest,
		stateWant{"k1", heads[0], "no", "no_result"}, stateWant{"k2", heads[0], "no", "no_result"},
		stateWant{"k1", heads[1], "no", "no_result"}, stateWant{"k2", heads[1], "no", "no_result"},
		stateWant{"k1", heads[2], "no", "no_result"})
	wantQuiet(t, "the passes after it", rest, true, true, true, true, true)
}

// TestAChangeOnABacklogGoesAheadOfTheSweepsMarks: the issues the backlog holds that hold a due
// mark take a pass's places newest mark first, so a change somebody made goes ahead of the marks
// that the sweep of every issue with an open pull request leaves at a take-over. ACME-1 and ACME-2
// each have one open head of two checks, their rows written as a release that withheld the event
// leaves them, and a process starts with a batch of one issue. A mark that changes nothing marks
// ACME-1, as the sweep does, and then the tester's fail of k2 at ACME-2's head marks ACME-2. The
// next pass publishes ACME-2's fail alone. It fails at a pass that takes the backlog's issues oldest
// mark first: ACME-1 takes the one place, with a round that appends nothing.
func TestAChangeOnABacklogGoesAheadOfTheSweepsMarks(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	ctx := poolguard.WithTransactionTracking(t.Context())
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	second := rig.fileIssue(t, "A second change whose states a withholding release stored")
	rig.upload(t, second, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 71, eachHeadH3, "open", second)
	settleOwed(t, rig)
	schedule := checkStatesTestSchedule
	schedule.batch = 1
	started := startWithBacklog(t, rig, schedule, false, rig.issue, second)
	rig.owe(t, rig.issue)
	eachHeadResult(t, rig.handler, second, "k2", "tester", "fail", eachHeadH3)

	after := lastEventID(t, rig.database)
	started.pass(ctx)
	published := checkStateEventsAfter(t, rig.database, after)
	wantEvents(t, "the pass after the sweep and the tester's fail", published, stateWant{"k2", eachHeadH3, "no", "fail"})
	wantQuiet(t, "the pass after the sweep and the tester's fail", published, false)
}

// TestAChangeOnADrainingBacklogGoesAtOnceAndAMarkThatChangesNothingSendsNoBacklog: while the
// backlog's bounds hold, a pass settles an issue the backlog holds that holds a due mark with a
// round that appends its changes alone. A tester's fail goes at once, not quiet, past both bounds,
// while the issue's quiet events, and every quiet event of an issue a mark that changes nothing
// names, as the sweep of every issue with an open pull request leaves, wait; such a round settles
// its marks. Once the bounds let the backlog through, the quiet events go, at its pace. A round
// that leaves heads leaves no mark of its own while a row of its issue no event carried remains.
// ACME-1 has three open heads, ACME-2 and ACME-3 one each, every issue two checks, their rows
// written as a release that withheld the event leaves them, and a process starts with a bound of
// two events. Its first pass publishes ACME-1's first head, quiet, leaves ACME-1 no mark and starts
// no other settle. The outbox then owes more than its bound; a sweep marks ACME-2, and the tester's
// fail of k2 at ACME-1's last head marks ACME-1 after it. The next pass publishes that fail alone,
// not quiet, and leaves neither issue a mark; the pass after it publishes nothing. Once the outbox
// has sent every event, the passes publish the other seven states, all quiet. It fails at a pass
// that sends a marked issue's quiet events past the bounds, at one that holds a change back with
// them, at a change classed quiet, and at a round that leaves a mark while such a row remains.
func TestAChangeOnADrainingBacklogGoesAtOnceAndAMarkThatChangesNothingSendsNoBacklog(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	ctx := poolguard.WithTransactionTracking(t.Context())
	heads := backlogHeads(t, rig, 3)
	second := rig.fileIssue(t, "A second change whose states a withholding release stored")
	rig.upload(t, second, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 500, eachHeadH3, "open", second)
	third := rig.fileIssue(t, "A third change whose states a withholding release stored")
	rig.upload(t, third, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 501, eachHeadH4, "open", third)
	settleOwed(t, rig)
	schedule := checkStatesTestSchedule
	schedule.backlogEvents = 2
	issues := []string{rig.issue, second, third}
	started := startWithBacklog(t, rig, schedule, false, issues...)

	after := lastEventID(t, rig.database)
	started.pass(ctx)
	first := checkStateEventsAfter(t, rig.database, after)
	wantEvents(t, "the first pass", first, stateWant{"k1", heads[0], "no", "no_result"}, stateWant{"k2", heads[0], "no", "no_result"})
	wantQuiet(t, "the first pass", first, true, true)
	if held := marksOf(t, rig.database, rig.issue); held != 0 {
		t.Fatalf("the first pass left %d marks of %s while its rows no event carried remain, want none", held, rig.issue)
	}

	started.outboxPublishes = true
	started.schedule.backlogOutboxDue = 3
	rig.owe(t, second)
	eachHeadResult(t, rig.handler, rig.issue, "k2", "tester", "fail", heads[2])
	if !started.outboxOwesMore(ctx) {
		t.Fatal("the outbox owes no more than its bound of three, want more")
	}
	after = lastEventID(t, rig.database)
	started.pass(ctx)
	changed := checkStateEventsAfter(t, rig.database, after)
	wantEvents(t, "the pass after the sweep and the tester's fail", changed, stateWant{"k2", heads[2], "no", "fail"})
	wantQuiet(t, "the pass after the sweep and the tester's fail", changed, false)
	for _, issue := range issues {
		if held := marksOf(t, rig.database, issue); held != 0 {
			t.Fatalf("the pass while the bounds hold left %d marks of %s, want none", held, issue)
		}
		if unpublished, err := holdsUnpublishedStates(ctx, rig.database.Pool, issue); err != nil || !unpublished {
			t.Fatalf("%s holds a state no event published: %t (%v), want true", issue, unpublished, err)
		}
	}
	after = lastEventID(t, rig.database)
	started.pass(ctx)
	if held := checkStateEventsAfter(t, rig.database, after); len(held) != 0 {
		t.Fatalf("a pass while the bounds hold and no change is marked published %v, want nothing", eventLines(held))
	}

	// The rig runs no outbox: each pass below finds every event sent, as an outbox that keeps pace
	// leaves them.
	for pass := 0; ; pass++ {
		rig.exec(t, `update events set published_at = now() where published_at is null`)
		owed := false
		for _, issue := range issues {
			unpublished, err := holdsUnpublishedStates(ctx, rig.database.Pool, issue)
			if err != nil {
				t.Fatalf("read whether %s holds a state no event published: %v", issue, err)
			}
			owed = owed || unpublished
		}
		if !owed {
			break
		}
		if pass == 20 {
			t.Fatal("20 passes left the backlog unpublished")
		}
		started.pass(ctx)
	}
	rest := checkStateEventsAfter(t, rig.database, after)
	byIssue := map[string]int{}
	for _, event := range rest {
		byIssue[event.Issue]++
	}
	if want := map[string]int{rig.issue: 3, second: 2, third: 2}; !maps.Equal(byIssue, want) {
		t.Fatalf("the passes once the outbox had sent every event published events by issue %v, want %v", byIssue, want)
	}
	wantQuiet(t, "the passes once the outbox had sent every event", rest, slices.Repeat([]bool{true}, len(rest))...)
}

// TestAPassStartsNoBacklogSettleOnceItHasAppendedItsBound: a pass starts no settle of an issue the
// backlog holds, and nobody changed, once it has appended backlogEvents events for the backlog, and
// an issue the backlog does not hold settles whole, in one transaction, whatever the bound. ACME-1,
// ACME-2 and ACME-3 each have one open head and three checks, their rows are written as a release
// that withheld the event leaves them, and a process starts with a bound of four events. ACME-4's
// two heads then appear, six states the backlog does not hold. One pass publishes ACME-4's six
// states in one transaction, then ACME-1's three, which leave one event of the bound, then ACME-2's
// three, and starts no settle of ACME-3. It fails at a pass that counts nothing against the bound,
// which publishes ACME-3 too, and at one that bounds every settle, which splits ACME-4's.
func TestAPassStartsNoBacklogSettleOnceItHasAppendedItsBound(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesThreeChecks)
	ctx := poolguard.WithTransactionTracking(t.Context())
	backlog := []string{rig.issue}
	for index := range 2 {
		issue := rig.fileIssue(t, fmt.Sprintf("A change whose states a withholding release stored, %d", index))
		rig.upload(t, issue, checkStatesThreeChecks)
		backlog = append(backlog, issue)
	}
	for index, issue := range backlog {
		writeHead(t, rig.database, ciJobRepository, 500+index, fmt.Sprintf("%040x", 0xb0b0+index), "open", issue)
	}
	settleOwed(t, rig)
	started := startWithBacklog(t, rig, checkStatesTestSchedule, false, backlog...)
	live := rig.fileIssue(t, "A change whose states are live")
	rig.upload(t, live, checkStatesThreeChecks)
	writeHead(t, rig.database, ciJobRepository, 600, fmt.Sprintf("%040x", 0xc0c0), "open", live)
	writeHead(t, rig.database, ciJobRepository, 601, fmt.Sprintf("%040x", 0xc0c1), "open", live)

	after := lastEventID(t, rig.database)
	started.pass(ctx)
	byIssue := map[string]int{}
	for _, event := range checkStateEventsAfter(t, rig.database, after) {
		byIssue[event.Issue]++
	}
	if want := map[string]int{live: 6, backlog[0]: 3, backlog[1]: 3}; !maps.Equal(byIssue, want) {
		t.Fatalf("one pass published events by issue %v, want %v: %s's three after the bound was spent", byIssue, want, backlog[2])
	}
	if sizes := eventTransactionSizes(t, rig, live, after); !slices.Equal(sizes, []int{6}) {
		t.Fatalf("%s's six states committed in transactions of %v events, want one of six", live, sizes)
	}
	if unpublished, err := holdsUnpublishedStates(ctx, rig.database.Pool, backlog[2]); err != nil || !unpublished {
		t.Fatalf("%s holds a state no event published: %t (%v), want true", backlog[2], unpublished, err)
	}
}

// TestAnOversizedBacklogHeadDoesNotLeaveAlreadyPublishedHeads: a head that owes no event takes no
// part of a bounded round's events, so it never ends the round. ACME-1's first head owes three
// events, more than the bound of two, and its second head's rows already name events; one settle
// publishes the first head, reaches the last, and leaves ACME-1 no mark and out of the backlog. It
// fails at a round that counts a head owing nothing against the bound and leaves it.
func TestAnOversizedBacklogHeadDoesNotLeaveAlreadyPublishedHeads(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesThreeChecks)
	ctx := poolguard.WithTransactionTracking(t.Context())
	heads := backlogHeads(t, rig, 2)
	settleOwed(t, rig)
	started := startWithBacklog(t, rig, checkStatesTestSchedule, false)
	started.schedule.backlogEvents = 2
	rig.exec(t, `update check_states set event_seq = 1 where issue_key = $1 and head_sha = $2`, rig.issue, heads[1])
	rig.exec(t, `update check_state_sets set event_seq = 1 where issue_key = $1 and head_sha = $2`, rig.issue, heads[1])

	ran, failed, owed, appended := started.settle(ctx, rig.issue, true)
	if !ran || failed || owed || appended != 3 {
		t.Fatalf("the oversized head followed by an unchanged head: ran=%t failed=%t owed=%t appended=%d, want true false false 3",
			ran, failed, owed, appended)
	}
	if held := marksOf(t, rig.database, rig.issue); held != 0 {
		t.Fatalf("the completed backlog left %d marks, want none", held)
	}
	if started.backlog.holds(rig.issue) {
		t.Fatal("the completed backlog still holds the issue")
	}
}

// TestAPartialBacklogKeepsMarksUntilChangedPublishedHeadsAreSettled: a round of the backlog that
// leaves heads keeps every mark, deletes none and leaves no expiry mark; where it read no mark and
// no row of its issue that no event carried remains, it leaves one mark, due now, so the heads it
// left, whose states changed after an event carried them, are settled all the same. ACME-1 has
// three heads; only the first one's rows name no event, and the compute changes a state at each of
// the other two and asks for an expiry mark. Publishing with the bound of two events publishes the
// first head and leaves the others, then publishing again publishes the two changed states and
// leaves no mark, with and without a mark read first. It fails at a round that leaves heads and
// deletes a mark, leaves an expiry mark, or leaves its issue unowed.
func TestAPartialBacklogKeepsMarksUntilChangedPublishedHeadsAreSettled(t *testing.T) {
	t.Parallel()
	for _, marked := range []bool{false, true} {
		t.Run(fmt.Sprintf("initial mark %t", marked), func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRig(t, checkStatesTwoChecks)
			ctx := poolguard.WithTransactionTracking(t.Context())
			heads := backlogHeads(t, rig, 3)
			settleOwed(t, rig)
			started := startWithBacklog(t, rig, checkStatesTestSchedule, false)
			started.schedule.backlogEvents = 2
			rig.exec(t, `update check_states set event_seq = 1 where issue_key = $1 and head_sha <> $2`, rig.issue, heads[0])
			rig.exec(t, `update check_state_sets set event_seq = 1 where issue_key = $1 and head_sha <> $2`, rig.issue, heads[0])
			if marked {
				rig.owe(t, rig.issue)
			}
			read, failures, err := dueMarksOf(ctx, rig.database.Pool, rig.issue)
			if err != nil {
				t.Fatalf("read the initial marks: %v", err)
			}
			computed, err := started.compute(ctx, rig.issue)
			if err != nil {
				t.Fatalf("compute the backlog's heads: %v", err)
			}
			computed.heads[1].states[0].state = "yes"
			computed.heads[1].states[0].reason = ""
			computed.heads[2].states[0].state = "yes"
			computed.heads[2].states[0].reason = ""
			computed.expiresAt = databaseNow(t, rig.database.Pool).Add(time.Hour)
			rig.owe(t, rig.issue)
			written := markIDs(marksHeld(t, rig.database, rig.issue))

			first, left, err := started.publish(ctx, rig.issue, read, failures, computed, true)
			if err != nil || !left || len(first) != 2 {
				t.Fatalf("publish the first head: events=%d left=%t error=%v, want 2 true nil", len(first), left, err)
			}
			if unpublished, err := holdsUnpublishedStates(ctx, rig.database.Pool, rig.issue); err != nil || unpublished {
				t.Fatalf("after the partial round unpublished=%t error=%v, want false nil: only changed published heads remain", unpublished, err)
			}
			held := marksHeld(t, rig.database, rig.issue)
			wantMarks := len(written)
			if !marked {
				wantMarks++
			}
			if len(held) != wantMarks {
				t.Fatalf("partial round kept %v, want %d marks and no retry or expiry mark", held, wantMarks)
			}
			for _, id := range written {
				if !slices.Contains(markIDs(held), id) {
					t.Fatalf("partial round removed mark %d from %v", id, held)
				}
			}
			for _, mark := range held {
				if mark.failures != 0 || mark.dueIn > 0 {
					t.Fatalf("partial round left retry or expiry mark %+v", mark)
				}
			}
			computed.expiresAt = time.Time{}
			read, failures, err = dueMarksOf(ctx, rig.database.Pool, rig.issue)
			if err != nil {
				t.Fatalf("read the continuation's marks: %v", err)
			}
			second, left, err := started.publish(ctx, rig.issue, read, failures, computed, true)
			if err != nil || left || len(second) != 2 {
				t.Fatalf("publish the changed heads: events=%d left=%t error=%v, want 2 false nil", len(second), left, err)
			}
			if held := marksOf(t, rig.database, rig.issue); held != 0 {
				t.Fatalf("final round left %d marks, want none", held)
			}
		})
	}
}

// TestABacklogRoundWhoseCIReadFailedWaitsForItsRetry: a round of the backlog that leaves heads
// after a failed read of a CI record replaces the marks it read with one retry mark, due later,
// as a settle does, and its issue, owed by its rows no event carried, waits for that mark rather
// than reading the record again each pass. ACME-1 has three heads of two checks and a bound of
// two events, and a write marks it. A round whose compute asks for a retry publishes the first
// head and leaves one mark, with one failure, due later; the next pass publishes nothing; once the
// mark falls due, the next pass settles it with a round that finds no change, and the pass after it
// publishes the second head. It fails at a round that keeps the marks it read, and at a pass that
// settles an issue owed by its rows while its retry waits.
func TestABacklogRoundWhoseCIReadFailedWaitsForItsRetry(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	ctx := poolguard.WithTransactionTracking(t.Context())
	heads := backlogHeads(t, rig, 3)
	settleOwed(t, rig)
	schedule := checkStatesTestSchedule
	schedule.backlogEvents = 2
	started := startWithBacklog(t, rig, schedule, false)
	rig.owe(t, rig.issue)
	read, failures, err := dueMarksOf(ctx, rig.database.Pool, rig.issue)
	if err != nil || len(read) == 0 {
		t.Fatalf("read the write's mark: %v %v", read, err)
	}
	computed, err := started.compute(ctx, rig.issue)
	if err != nil {
		t.Fatalf("compute the backlog's heads: %v", err)
	}
	computed.retry = true
	first, left, err := started.publish(ctx, rig.issue, read, failures, computed, true)
	if err != nil || !left || len(first) != 2 {
		t.Fatalf("publish the first head: events=%d left=%t error=%v, want 2 true nil", len(first), left, err)
	}
	if held := marksHeld(t, rig.database, rig.issue); len(held) != 1 || slices.Contains(read, held[0].id) || held[0].failures != 1 || held[0].dueIn <= 0 {
		t.Fatalf("the round that left heads after a failed read left the marks %+v, want one retry mark, due later, in place of %v", held, read)
	}

	after := lastEventID(t, rig.database)
	started.pass(ctx)
	if waiting := checkStateEventsAfter(t, rig.database, after); len(waiting) != 0 {
		t.Fatalf("a pass while the retry waits published %v, want nothing", eventLines(waiting))
	}
	rig.exec(t, `update check_states_owed set due_at = now() where issue_key = $1`, rig.issue)
	// The retry mark, now due, takes the issue past the backlog's bounds for one round, which finds
	// no change and settles it; the pass after it goes on with the backlog.
	started.pass(ctx)
	if held := marksOf(t, rig.database, rig.issue); held != 0 {
		t.Fatalf("the pass once the retry fell due left %d marks, want none", held)
	}
	started.pass(ctx)
	wantEvents(t, "the passes once the retry fell due", checkStateEventsAfter(t, rig.database, after),
		stateWant{"k1", heads[1], "no", "no_result"}, stateWant{"k2", heads[1], "no", "no_result"})
}

// TestALiveIssueOwedByItsRowsWaitsForNoRetry: an issue the backlog does not hold, owed by rows no
// event carried alone, as a release that withholds the event stores them during a rolling deploy,
// settles in the next pass though it holds a retry mark still to fall due: only an issue the
// backlog holds waits for one. ACME-1's states at H1 settle, and a process starts with nothing in
// its backlog. ACME-1's rows are then written as such a release writes them, naming no event, and
// a retry mark due in an hour is left beside them. The next pass publishes k1 and k2, not quiet.
// It fails at a pass that holds back every issue owed by its rows while a retry waits.
func TestALiveIssueOwedByItsRowsWaitsForNoRetry(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	ctx := poolguard.WithTransactionTracking(t.Context())
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	settleOwed(t, rig)
	started := rig.newSettler(t, "a process whose backlog is empty")
	if err := started.readBacklog(ctx); err != nil {
		t.Fatalf("read the backlog at the start: %v", err)
	}
	if started.backlog.holds("") {
		t.Fatal("the process started with a backlog, want none")
	}
	rig.exec(t, `update check_states set event_seq = 0 where issue_key = $1`, rig.issue)
	rig.exec(t, `update check_state_sets set event_seq = 0 where issue_key = $1`, rig.issue)
	rig.exec(t, `insert into check_states_owed (issue_key, due_at, failures) values ($1, now() + interval '1 hour', 1)`, rig.issue)

	after := lastEventID(t, rig.database)
	started.pass(ctx)
	published := checkStateEventsAfter(t, rig.database, after)
	wantEvents(t, "the pass", published, stateWant{"k1", eachHeadH1, "no", "no_result"}, stateWant{"k2", eachHeadH1, "no", "no_result"})
	wantQuiet(t, "the pass", published, false, false)
}

// TestARefusedSettleDoesNotSlowTheBacklog: a pass in which a settle failed comes back a gap later,
// not a retry later, while the backlog still owes events for its pace, so an issue Postgres refuses
// every settle of does not hold the backlog to one pass a retry; once the backlog is published, a
// failed pass waits the retry again. ACME-1 has three open heads of two checks, its rows written as
// a release that withheld the event leaves them, and a process starts with a bound of two events.
// ACME-2 is marked and every settle of it is refused. The first pass publishes ACME-1's first head
// and asks for the next pass within the gap; once ACME-1 is published, a pass asks for the next a
// retry on. It fails at a pass that waits the retry whenever a settle failed.
func TestARefusedSettleDoesNotSlowTheBacklog(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	ctx := poolguard.WithTransactionTracking(t.Context())
	heads := backlogHeads(t, rig, 3)
	refused := rig.fileIssue(t, "A change whose every settle Postgres refuses")
	rig.upload(t, refused, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 71, eachHeadH3, "open", refused)
	settleOwed(t, rig)
	schedule := checkStatesTestSchedule
	schedule.backlogEvents = 2
	started := startWithBacklog(t, rig, schedule, false)
	refuseSettlesOf(t, rig, refused)
	rig.owe(t, refused)

	after := lastEventID(t, rig.database)
	next := started.pass(ctx)
	wantEvents(t, "the first pass", checkStateEventsAfter(t, rig.database, after),
		stateWant{"k1", heads[0], "no", "no_result"}, stateWant{"k2", heads[0], "no", "no_result"})
	if held := marksOf(t, rig.database, refused); held == 0 {
		t.Fatalf("%s's refused settle left it no mark, want its mark kept", refused)
	}
	if wait := time.Until(next); next.IsZero() || wait > schedule.minGap {
		t.Fatalf("the pass with a refused settle and a backlog still owed asked for its next pass in %s, want within the gap %s", wait, schedule.minGap)
	}
	passUntilPublished(t, rig, started)
	if wait := time.Until(started.pass(ctx)); wait < schedule.retry/2 {
		t.Fatalf("a pass with a refused settle and no backlog left asked for its next pass in %s, want the retry %s", wait, schedule.retry)
	}
}

// TestARefusedFinalBacklogRoundKeepsItsMarkAndSerial: a round that reaches the backlog's last head
// and is refused at its commit commits nothing: the issue keeps its mark, its serial and its rows
// no event carried, and the next round publishes them, quiet, numbered on with no gap. ACME-1 has
// two heads and two checks, and a bound of two events: the first round publishes the first head
// and leaves ACME-1 owed by its second head's rows, with no mark. A write then marks ACME-1, every
// settle of ACME-1 is refused, and the final round fails; once the refusal ends, the next round
// publishes the second head with the serials 7 and 8. It fails at a round that commits part of a
// refused settle, deletes its mark, or loses its place in the serial.
func TestARefusedFinalBacklogRoundKeepsItsMarkAndSerial(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	ctx := poolguard.WithTransactionTracking(t.Context())
	heads := backlogHeads(t, rig, 2)
	settleOwed(t, rig)
	started := startWithBacklog(t, rig, checkStatesTestSchedule, false)
	started.schedule.backlogEvents = 2
	if ran, failed, owed, appended := started.settle(ctx, rig.issue, true); !ran || failed || !owed || appended != 2 {
		t.Fatalf("first backlog round: ran=%t failed=%t owed=%t appended=%d, want true false true 2", ran, failed, owed, appended)
	}
	if held := marksOf(t, rig.database, rig.issue); held != 0 {
		t.Fatalf("the first backlog round left %d marks while the second head's rows no event carried remain, want none", held)
	}
	rig.owe(t, rig.issue)
	marks := markIDs(marksHeld(t, rig.database, rig.issue))
	refuseSettlesOf(t, rig, rig.issue)
	after := lastEventID(t, rig.database)
	if ran, failed, _, appended := started.settle(ctx, rig.issue, true); !ran || !failed || appended != 0 {
		t.Fatalf("refused final round: ran=%t failed=%t appended=%d, want true true 0", ran, failed, appended)
	}
	if got := markIDs(marksHeld(t, rig.database, rig.issue)); !slices.Equal(got, marks) || len(got) == 0 {
		t.Fatalf("refused final round kept marks %v, want %v", got, marks)
	}
	if events := checkStateEventsAfter(t, rig.database, after); len(events) != 0 {
		t.Fatalf("refused final round committed %v, want nothing", eventLines(events))
	}
	if unpublished, err := holdsUnpublishedStates(ctx, rig.database.Pool, rig.issue); err != nil || !unpublished {
		t.Fatalf("after the refused final round %s holds a state no event published: %t (%v), want true", rig.issue, unpublished, err)
	}
	if serial, err := checkStatesSerial(ctx, rig.database.Pool, rig.issue); err != nil || serial != 6 {
		t.Fatalf("serial after the refused final round = %d, %v, want 6", serial, err)
	}
	rig.exec(t, `drop trigger refuse_the_settle on check_states_owed`)
	published := settleBy(t, rig, started)
	wantEvents(t, "the corrected final round", published,
		stateWant{"k1", heads[1], "no", "no_result"}, stateWant{"k2", heads[1], "no", "no_result"})
	wantQuiet(t, "the corrected final round", published, true, true)
	if published[0].Payload.Serial != 7 || published[1].Payload.Serial != 8 {
		t.Fatalf("the corrected final round serials are %d and %d, want 7 and 8", published[0].Payload.Serial, published[1].Payload.Serial)
	}
}

// checkStatesThreeChecks is the Verification document of the bounded backlog's tests: k1, k2 and
// k3, three ordinary `before_merge` checks, in that order.
var checkStatesThreeChecks = checkStatesTwoChecks + "\n" +
	checkStatesBlock("k3", ciCheckOrdinary, "The server keeps each result it records.")

// backlogHeads opens n pull requests of the rig's issue in ciJobRepository, each at a head of its
// own, and answers the heads in the order the settler walks them (subjectsOf: by commit).
func backlogHeads(t *testing.T, rig *checkStatesRig, n int) []string {
	t.Helper()
	heads := make([]string, 0, n)
	for index := range n {
		head := fmt.Sprintf("%040x", 0xbac0+index)
		writeHead(t, rig.database, ciJobRepository, 400+index, head, "open", rig.issue)
		heads = append(heads, head)
	}
	return heads
}

// startWithBacklog writes every row of check_states and check_state_sets of issues, the rig's issue
// where none is named, as a release that withheld check.state_changed leaves it, naming no event,
// and answers the settler of a process that starts then, on schedule, with the deps of the rig's
// settler server and an outbox as outbox says (Deps.OutboxPublishes), which has read those rows as
// its backlog.
func startWithBacklog(t *testing.T, rig *checkStatesRig, schedule checkStatesSchedule, outbox bool, issues ...string) *checkStatesSettler {
	t.Helper()
	if len(issues) == 0 {
		issues = []string{rig.issue}
	}
	rig.exec(t, `update check_states set event_seq = 0 where issue_key = any($1)`, issues)
	rig.exec(t, `update check_state_sets set event_seq = 0 where issue_key = any($1)`, issues)
	leases, err := rig.callers.For("a process that starts with a backlog")
	if err != nil {
		t.Fatalf("reserve a lease connection for the started process: %v", err)
	}
	deps := rig.served.deps
	deps.OutboxPublishes = outbox
	started := newCheckStatesSettler(deps, leases, schedule, checkStatesHooks{})
	if err := started.readBacklog(poolguard.WithTransactionTracking(t.Context())); err != nil {
		t.Fatalf("read the backlog at the start: %v", err)
	}
	return started
}

// passUntilPublished runs settler's passes until the rig's issue holds no state no event published,
// failing the test after 20 passes.
func passUntilPublished(t *testing.T, rig *checkStatesRig, settler *checkStatesSettler) {
	t.Helper()
	ctx := poolguard.WithTransactionTracking(t.Context())
	for pass := 0; ; pass++ {
		unpublished, err := holdsUnpublishedStates(ctx, rig.database.Pool, rig.issue)
		if err != nil {
			t.Fatalf("read whether %s holds a state no event published: %v", rig.issue, err)
		}
		if !unpublished {
			return
		}
		if pass == 20 {
			t.Fatalf("20 passes left %s holding a state no event published", rig.issue)
		}
		settler.pass(ctx)
	}
}

// eventTransactionSizes is how many check.state_changed events of issue above id each transaction
// committed, in the order of their ids: the events of one transaction share its xmin.
func eventTransactionSizes(t *testing.T, rig *checkStatesRig, issue string, id int64) []int {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(), `
		select xmin::text from events where type = 'check.state_changed' and issue_key = $1 and id > $2 order by id`, issue, id)
	if err != nil {
		t.Fatalf("read the transactions of the backlog's events: %v", err)
	}
	defer rows.Close()
	var sizes []int
	last := ""
	for rows.Next() {
		var xmin string
		if err := rows.Scan(&xmin); err != nil {
			t.Fatalf("read the transaction of an event: %v", err)
		}
		if xmin != last || len(sizes) == 0 {
			sizes = append(sizes, 0)
			last = xmin
		}
		sizes[len(sizes)-1]++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the transactions of the backlog's events: %v", err)
	}
	return sizes
}

// wantQuiet fails the test unless each of got is quiet as want says, in order: in its payload, and
// as events.Quiet, which the outbox puts on the wire, reads the payload the log stored.
func wantQuiet(t *testing.T, what string, got []checkStatesEvent, want ...bool) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d events %v, want %d", what, len(got), eventLines(got), len(want))
	}
	for i, event := range got {
		var stored map[string]any
		if err := json.Unmarshal(event.Raw, &stored); err != nil {
			t.Fatalf("%s: decode %s: %v", what, event.Raw, err)
		}
		wire := events.Quiet(model.Event{Type: model.CheckStateChangedEventType, Actor: event.Actor, Payload: stored})
		if event.Payload.Quiet != want[i] || wire != want[i] {
			t.Fatalf("%s: %s is quiet %t in its payload and %t on the wire, want %t", what, event.line(), event.Payload.Quiet, wire, want[i])
		}
	}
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
