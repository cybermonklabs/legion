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
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/testcheckout"
)

// TestAStateEventIsPublishedForEachCheckAtEachOpenHead: ACME-1 has the open pull requests #70 at
// H1 and #71 at H3. When the two heads appear, the settler publishes one state of each check at
// each head: no, for no_result. Then the tester records a fail of k1 at H1, and one more event
// comes: k1 at H1, no, for fail. It fails at main, which has no settler.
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
// back the event of the head before it, so the issue's serial stays 0; the corrected settle then
// numbers its one event 1, with no gap.
func TestAHeadWithNoRepositoryConsumesNoCheckStateSerial(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	ctx := t.Context()
	good := headStates{repo: ciJobRepository, head: eachHeadH1, pullRequests: []int{70}, checks: []string{}}
	bad := headStates{head: eachHeadH3, pullRequests: []int{71}, checks: []string{}}
	if _, err := rig.settler.publish(ctx, rig.issue, nil, 0, checkStatesComputed{heads: []headStates{good, bad}}); err == nil {
		t.Fatal("a head without a repository was published, want the settle refused")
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
// read. It fails at main, which has no settler.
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
// and on, in the order the issue's log holds them, with no gap and no repeat, and a test handoff
// written once they are published carries the serial of the newest, which counts them all.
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
	handoff := recordedHandoff(t, rig.handler, rig.issue, "test", `{"tested":"H2"}`)
	if handoff.CheckStatesSerial == nil {
		t.Fatalf("the test handoff carries no check_states_serial, want %d, the count of the issue's state events", len(events))
	}
	if serial := *handoff.CheckStatesSerial; serial != int64(len(events)) {
		t.Fatalf("the test handoff carries check_states_serial %d, want %d, the count of the issue's state events", serial, len(events))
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
// publishes the set form with no check. Every one parses with @legion/contracts' schema, and the
// issue's serials run 1, 2, 3 across the events of both forms with no gap. It fails at main, which
// has no settler.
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
// checks names k1 alone. It fails at main, which has no settler.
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
