//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

// What the case groups ci-counted-events and ci-status-fallback share: the repository's
// `.dispatch/ci-checks.yaml` and its import, the runs, suites and statuses a row makes, and the
// three reads of each state (the event Dispatch published on the bus, Dispatch's check_states, and
// the daemon's store and engine line), the CI record a row reads its runs, suites, events and
// statuses from, and Dispatch's log.

// statesCIChecksYAML is the repository's `.dispatch/ci-checks.yaml` while both groups run: the check
// run named statesExternalJob is the external App statesExternalApp's, every other name GitHub
// Actions', and the trusted CI status identity is statesTrustedCreator.
const statesCIChecksYAML = `apps:
  acme-deploy: 9001
status_creator:
  login: acme-ci
  id: 4242
`

// statesAppOnlyYAML is the file no-identity imports in statesCIChecksYAML's place: it names an App
// whose id is the trusted creator's account id, and no status identity at all.
const statesAppOnlyYAML = `app_id: 4242
apps:
  acme-deploy: 9001
`

// statesExternalApp is the App the file names for statesExternalJob.
const statesExternalApp = 9001

// statesExternalJob is the check run of the external App.
const statesExternalJob = "acme-deploy"

// statesTrustedCreator is the repository's trusted CI status identity, as statesCIChecksYAML names it.
var statesTrustedCreator = statesAccount{login: "acme-ci", id: 4242}

// statesUnreadGrace is cireconcile.UnreadGrace, which this module cannot import: how old a head's
// event must be before the CI reconcile pass takes the head up.
const statesUnreadGrace = 10 * time.Minute

// statesDueSoon is how long after its opened delivery the CI reconcile pass takes up a head of
// old-record-repaired: long enough for the record's first state to be published first.
const statesDueSoon = 40 * time.Second

// statesCICheckAttribute is a `ci_check` attribute of a Verification document.
var statesCICheckAttribute = regexp.MustCompile(`ci_check="([^"]*)"`)

// statesCIChecksOf is every name verification's checks give `ci_check`, in its order.
func statesCIChecksOf(verification string) []string {
	var names []string
	for _, match := range statesCICheckAttribute.FindAllStringSubmatch(verification, -1) {
		names = append(names, match[1])
	}
	return names
}

// statesCIDocument is a Verification document holding one before_merge check, k3, proved by the
// check run or commit status named name.
func statesCIDocument(name string) string {
	return `:::check{#k3 when="before_merge" ci_check="` + name + `" negative_control="A build whose ` + name + ` fails."}
The CI job ` + name + ` passes at the head.
:::
`
}

// group makes a group of rows: the group's line, the import of statesCIChecksYAML (a failure of
// which fails the group and leaves the rows to run on what Dispatch holds), every row in order, each
// whatever the one before did, and the group's last line. It numbers the run's check runs from the
// first row's pull request where no group before it has.
func (r *statesProof) group(name string, order []string, rows map[string]func()) {
	started := time.Now()
	fmt.Printf("== %s\n", name)
	failed := len(r.failed)
	if statesRunIDs == 0 {
		statesRunIDs = int64(r.issues[order[0]][0].number) * 100
	}
	if err := r.importCIChecks(statesCIChecksYAML); err != nil {
		fmt.Printf("FAIL %s at ci-checks-map: %v\n", name, err)
		r.failed = append(r.failed, name+" (ci-checks-map)")
	}
	for _, row := range order {
		r.row(row, rows[row])
	}
	if len(r.failed) > failed {
		fmt.Printf("FAIL %s: %s failed\n", name, strings.Join(r.failed[failed:], ", "))
		return
	}
	fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
}

// importCIChecks commits content as liveRepo's `.dispatch/ci-checks.yaml` on branch main at the
// stand-in and has Dispatch's architecture importer read it, as a person does: an architecture
// source of liveRepo on the run's project, saved through Dispatch's API the first time, and its
// sync. It holds that the sync answers no failure and that Dispatch's ci_check_map_heads then names
// the version of the file's blob for liveRepo.
func (r *statesProof) importCIChecks(content string) error {
	commit, blob := r.github.commitCIChecks(content)
	source := "/api/v1/projects/" + r.cfg.Project + "/architecture-sources/" + liveRepo
	if !r.ciChecksImported {
		if status, answer := r.dispatchAsUser(http.MethodPut, source, map[string]any{"branch": "main"}); status != http.StatusOK {
			return fmt.Errorf("Dispatch answered PUT %s %d %s, want 200", source, status, answer)
		}
	}
	status, answer := r.dispatchAsUser(http.MethodPost, source+"/sync", nil)
	if status != http.StatusOK {
		return fmt.Errorf("Dispatch answered POST %s/sync %d %s, want 200", source, status, answer)
	}
	var synced struct {
		LastError  *string `json:"last_error"`
		LastCommit *string `json:"last_commit"`
	}
	if err := json.Unmarshal(answer, &synced); err != nil {
		return fmt.Errorf("decode Dispatch's answer to the sync: %w", err)
	}
	if synced.LastError != nil {
		return fmt.Errorf("the sync of %s at %.12s recorded the failure %q", liveRepo, commit, *synced.LastError)
	}
	var held string
	if err := r.dispatchDB.QueryRow(context.Background(), `
		select m.blob_sha from ci_check_map_heads h join ci_check_maps m on m.id = h.map_id where h.repo = lower($1)`,
		liveRepo).Scan(&held); err != nil {
		return fmt.Errorf("read the CI checks map head of %s from Dispatch's database: %w", liveRepo, err)
	}
	if held != blob {
		return fmt.Errorf("Dispatch's CI checks map head of %s names the blob %s, want %s, the file at %.12s", liveRepo, held, blob, commit)
	}
	r.ciChecksImported = true
	r.note("Dispatch's architecture importer read .dispatch/ci-checks.yaml of %s at %.12s (blob %.12s), and its CI checks map head names it", liveRepo, commit, blob)
	return nil
}

// dispatchAsUser sends one request to Dispatch as the person the rig acts as and answers its
// status and body, whatever the status.
func (r *statesProof) dispatchAsUser(method, path string, body any) (int, []byte) {
	r.t.Helper()
	var reader *bytes.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			r.t.Fatal(err)
		}
		reader = bytes.NewReader(encoded)
	} else {
		reader = bytes.NewReader(nil)
	}
	request, err := http.NewRequest(method, r.dispatch.base+path, reader)
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", handoffRecordsUser)
	return r.dispatch.do(request)
}

// restartDispatch stops the run's Dispatch, runs whileStopped, starts it again on its database and
// broker, waits until the stand-in knows the new process's CI reconcile pass's token, and answers
// when it started. A row that fails while Dispatch is stopped starts it again on its way out, so
// the rows after it run against a Dispatch.
func (r *statesProof) restartDispatch(whileStopped func()) time.Time {
	r.t.Helper()
	r.dispatch.stop()
	r.note("stopped Dispatch (SIGINT)")
	started := false
	start := func() time.Time {
		r.github.expectNewProcess()
		at := time.Now()
		r.dispatchStarted = at
		r.dispatch.start()
		started = true
		r.note("started Dispatch again on its database and its broker")
		r.github.awaitReconcileToken(at, statesWait)
		r.note("the stand-in of GitHub knows the token of the restarted Dispatch's CI reconcile pass")
		return at
	}
	defer func() {
		if !started {
			start()
		}
	}()
	whileStopped()
	return start()
}

// withVerifyingListener runs body with the run's listener started again with verify-before-announce
// on (ENVOY_CI_VERIFY=on): a head it holds is settled only after Dispatch's verify loop has read it
// whole from GitHub after the listener asked. Afterwards, whatever body did, the listener is started
// again as the run starts it, with verify off, which the other rows are written for.
func (r *statesProof) withVerifyingListener(body func()) {
	r.t.Helper()
	r.listener.stop()
	r.listener.verify = true
	r.listener.start()
	r.note("started the listener again with ENVOY_CI_VERIFY=on (ENVOY_CI_DEBOUNCE=%s)", statesVerifyDebounce)
	defer func() {
		r.listener.stop()
		r.listener.verify = false
		r.listener.start()
		r.note("started the listener again with ENVOY_CI_VERIFY off, as the run starts it")
	}()
	body()
}

// awaitSettlement waits up to statesWait for a settlement of pull request number at head read at
// or after from that names the generation the record holds and the snapshot it keeps as settled
// (settled_hash, which a listener with verify on keeps for each snapshot it settles), and ends the
// row at assertion, naming the settlements and the record, where none comes.
func (r *statesProof) awaitSettlement(number int, head string, from time.Time, after, assertion string) (statesSettlement, statesRecord) {
	r.t.Helper()
	deadline := time.Now().Add(statesWait)
	for {
		record, raw, held, err := r.readRecord(number, head)
		settled := r.bus.settlementsOf(number, from)
		for _, settlement := range settled {
			if err == nil && held && settlement.summary.SHA == head && settlement.summary.Snapshot != "" &&
				settlement.summary.Snapshot == record.SettledHash && settlement.summary.Generation == record.Generation {
				return settlement, record
			}
		}
		if time.Now().After(deadline) {
			r.fail(assertion, "no settlement of #%d at %.12s naming the record's settled generation and snapshot came within %s of %s; the bus carried %d settlements of #%d since then (%+v), and the record holds %s (held %t, %v)",
				number, head, statesWait, after, len(settled), number, settled, raw, held, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// deliver posts one webhook delivery to the listener and ends the row where it does not answer 200.
func (r *statesProof) deliver(event string, body map[string]any) {
	if err := r.listener.send(event, body); err != nil {
		r.fail("delivered", "%v", err)
	}
}

func nextID() int64 {
	statesRunIDs++
	return statesRunIDs
}

// ciRun is a new check run named name of GitHub Actions in suite, in status, with conclusion where
// it is completed.
func ciRun(name, status, conclusion string, suite int64) statesRun {
	run := statesRun{id: nextID(), name: name, status: status, conclusion: conclusion, startedAt: time.Now().Add(-time.Minute), suite: suite}
	if status == "completed" {
		run.completedAt = time.Now()
	}
	return run
}

// workflowRun is the workflow run of suite, started by event, in run's status and conclusion.
func workflowRun(suite int64, event string, run statesRun) statesWorkflowRun {
	return statesWorkflowRun{id: nextID(), suite: suite, event: event, status: run.status, conclusion: run.conclusion}
}

// workflowRunAction is the action of the workflow_run delivery GitHub sends for run's status.
func workflowRunAction(run statesWorkflowRun) string {
	switch run.status {
	case "completed":
		return "completed"
	case "queued":
		return "requested"
	}
	return "in_progress"
}

// checkRunAction is the action of the check_run delivery GitHub sends for run's status.
func checkRunAction(run statesRun) string {
	if run.status == "completed" {
		return "completed"
	}
	return "created"
}

// sendRun posts run's check_run delivery at pull's head.
func (r *statesProof) sendRun(pull statesPull, head string, run statesRun) {
	r.deliver("check_run", checkRunHook(checkRunAction(run), pull, head, run))
}

// sendWorkflowRun posts run's workflow_run delivery at pull's head.
func (r *statesProof) sendWorkflowRun(pull statesPull, head string, run statesWorkflowRun) {
	r.deliver("workflow_run", workflowRunHook(workflowRunAction(run), pull, head, run))
}

// ciStatus is a commit status of context in state, created ago before now, to the second, by
// creator.
func ciStatus(context, state string, ago time.Duration, creator statesAccount) statesStatus {
	return statesStatus{context: context, state: state, createdAt: time.Now().Add(-ago).UTC().Truncate(time.Second), creator: creator}
}

// backdated is GitHub's updated_at of a pull_request delivery the CI reconcile pass takes up at its
// next pass: older than its grace.
func backdated() time.Time { return time.Now().Add(-statesBackdated) }

// awaitCheck waits up to statesWait for an event of check at head of issue read at or after from
// that want holds, and ends the row at assertion, naming the events it read, where none comes.
func (r *statesProof) awaitCheck(issue *statesIssue, check, head string, from time.Time, after, assertion string, want func(statesEvent) bool) statesEvent {
	r.t.Helper()
	deadline := time.Now().Add(statesWait)
	for {
		events := r.bus.statesOf(issue.key, check, head, from)
		for _, event := range events {
			if want(event) {
				return event
			}
		}
		if time.Now().After(deadline) {
			r.fail(assertion, "no state of %s at %.12s of %s that the row waits for came within %s of %s; the bus carried: %s",
				check, head, issue.key, statesWait, after, eventLines(events))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func anyState(statesEvent) bool { return true }

func isAbsent(event statesEvent) bool {
	return event.state == "no" && event.ciCase == "absent" && fromNoCI(event)
}

// decidedAbsent binds a row whose check must not pass to a decision its input caused: it waits for
// a state of check at head of issue published at or after after that is no, CI case absent, on no
// CI result, and holds that Dispatch's check_states and the daemon hold it. A row that only saw no
// yes would pass as well where its input never reached the settler.
func (r *statesProof) decidedAbsent(issue *statesIssue, check, head string, after time.Time, afterWhat, assertion string) statesEvent {
	r.t.Helper()
	event := r.awaitCheck(issue, check, head, after, afterWhat, assertion, isAbsent)
	r.note("read back: %s", event)
	r.heldAs(issue, event, assertion)
	return event
}

// heldAs holds that Dispatch's check_states and the daemon hold event as the newest state of its
// check at its head: check_states its state and CI case, the daemon's store its state, and the
// daemon's engine a line holding that state. It waits up to statesWait, the daemon's intake reading
// the event off its durable as Dispatch's outbox published it.
func (r *statesProof) heldAs(issue *statesIssue, event statesEvent, assertion string) {
	r.t.Helper()
	deadline := time.Now().Add(statesWait)
	for {
		state, reason, ciCase, published := r.publishedState(issue.key, event.check, event.head)
		held, ok := r.daemonHolds(issue.key, event.repo, event.head, event.check)
		lines := r.engineHeld(issue.key, event.check, event.head, event.state)
		if published && state == event.state && ciCase == event.ciCase && ok && held.State == event.state && len(lines) > 0 {
			r.note("read back: Dispatch's check_states holds %s at %.12s of %s %s (%s/%s); the daemon holds %s at Dispatch's sequence %d, and its engine logged %q",
				event.check, event.head, issue.key, state, reason, ciCase, held.State, held.Seq, statesHeldLine)
			return
		}
		if time.Now().After(deadline) {
			r.fail(assertion, "within %s of %s, Dispatch's check_states holds %s at %.12s of %s as %q (%s/%s, held %t) and the daemon as %+v (held %t), with %d engine lines of %s",
				statesWait, event, event.check, event.head, issue.key, state, reason, ciCase, published, held, ok, len(lines), event.state)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// stayed holds that since from no state of check at head of issue other than state reached the
// bus, and that Dispatch's check_states and the daemon hold state there; a case waits statesHold
// before it asks. A daemon that holds no state of the check yet holds no yes, so for a state that is
// not yes its absence holds too.
func (r *statesProof) stayed(issue *statesIssue, check, head string, from time.Time, assertion, state string) {
	r.t.Helper()
	events := r.bus.statesOf(issue.key, check, head, from)
	for _, event := range events {
		if event.state != state {
			r.fail(assertion, "%s at %.12s of %s was published %s since %s, want %s throughout: %s",
				check, head, issue.key, event.state, from.UTC().Format("15:04:05.000"), state, eventLines(events))
		}
	}
	published, reason, ciCase, held := r.publishedState(issue.key, check, head)
	if !held || published != state {
		r.fail(assertion, "Dispatch's check_states holds %s at %.12s of %s as %q (%s/%s, held %t), want %s", check, head, issue.key, published, reason, ciCase, held, state)
	}
	daemon, ok := r.daemonHolds(issue.key, liveRepo, head, check)
	if (ok || state == "yes") && daemon.State != state {
		r.fail(assertion, "the daemon holds %s at %.12s of %s as %+v (held %t), want %s", check, head, issue.key, daemon, ok, state)
	}
	r.note("read back: %s at %.12s of %s stayed %s for %s (%s since then); Dispatch and the daemon hold %s",
		check, head, issue.key, state, statesHold, eventLines(events), state)
}

// neverYes holds that no yes of check at head of issue reached the bus since from, and that
// Dispatch's check_states and the daemon hold no yes there; a case waits statesHold before it asks.
func (r *statesProof) neverYes(issue *statesIssue, check, head string, from time.Time, assertion string) {
	r.t.Helper()
	events := r.bus.statesOf(issue.key, check, head, from)
	if isYesAny(events) {
		r.fail(assertion, "%s at %.12s of %s was published yes: %s", check, head, issue.key, eventLines(events))
	}
	if state, reason, ciCase, held := r.publishedState(issue.key, check, head); held && state == "yes" {
		r.fail(assertion, "Dispatch's check_states holds %s at %.12s of %s yes (%s/%s)", check, head, issue.key, reason, ciCase)
	}
	if held, ok := r.daemonHolds(issue.key, liveRepo, head, check); ok && held.State == "yes" {
		r.fail(assertion, "the daemon holds %s at %.12s of %s yes", check, head, issue.key)
	}
	r.note("read back: %s at %.12s of %s was never published yes (%s); Dispatch and the daemon hold no yes", check, head, issue.key, eventLines(events))
}

// statesRunResult is the id of the result a check run derives (Dispatch's ciResultIDPrefix).
func statesRunResult(id int64) string { return "ci-run:" + strconv.FormatInt(id, 10) }

// statesStatusResultPrefix opens the id of the result a commit status derives, whose rest is the
// status's context, created_at, creator and creator_id, URL-query-encoded.
const statesStatusResultPrefix = "ci-status:"

// fromRun is whether event stands on the result run derives, and on no status.
func fromRun(event statesEvent, run statesRun) bool {
	return slices.Contains(event.results, statesRunResult(run.id)) && !fromAnyStatus(event)
}

// fromAnyStatus is whether event stands on a result a commit status derives.
func fromAnyStatus(event statesEvent) bool {
	return slices.ContainsFunc(event.results, func(result string) bool { return strings.HasPrefix(result, statesStatusResultPrefix) })
}

// fromNoCI is whether event stands on no result CI derives, run or status.
func fromNoCI(event statesEvent) bool {
	return !fromAnyStatus(event) && !slices.ContainsFunc(event.results, func(result string) bool { return strings.HasPrefix(result, "ci-run:") })
}

// wantStatusSource holds that event's answer names its source as status of liveRepo at head: its
// one CI-derived result is the status's, naming its context, its created_at as GitHub wrote it,
// and its creator's login and account id, and the event's repository and head are liveRepo and
// head.
func (r *statesProof) wantStatusSource(event statesEvent, status statesStatus, head, assertion string) {
	r.t.Helper()
	var sources []url.Values
	for _, result := range event.results {
		if encoded, ok := strings.CutPrefix(result, statesStatusResultPrefix); ok {
			values, err := url.ParseQuery(encoded)
			if err != nil {
				r.fail(assertion, "the result %q of %s does not parse: %v", result, event, err)
			}
			sources = append(sources, values)
		} else if strings.HasPrefix(result, "ci-run:") {
			r.fail(assertion, "%s stands on the check run result %s, want only the status's", event, result)
		}
	}
	want := url.Values{"context": {status.context}, "created_at": {status.createdAt.UTC().Format(time.RFC3339)},
		"creator": {status.creator.login}, "creator_id": {strconv.FormatInt(status.creator.id, 10)}}
	if len(sources) != 1 || sources[0].Encode() != want.Encode() {
		r.fail(assertion, "%s names the status sources %v, want exactly %s", event, sources, want.Encode())
	}
	if !strings.EqualFold(event.repo, liveRepo) || event.head != head {
		r.fail(assertion, "%s is of %s at %s, want %s at %s", event, event.repo, event.head, liveRepo, head)
	}
	r.note("read back: %s names its source as the status %s of %s at %.12s", event, want.Encode(), event.repo, event.head)
}

// statesRecord is what a case reads of the CI record of a head: each check name's run and the
// other candidates by suite, the suites, each suite's workflow event, each context's newest
// status, whether a read found the statuses refused, the last event's time, whether a webhook
// wrote it, its settlement generation, the snapshot it last settled (settled_hash), the newest
// revision of its verify request Dispatch answered, and its settlement claim.
type statesRecord struct {
	Checks         map[string]statesRecordRun            `json:"checks"`
	SuiteRuns      map[string]map[string]statesRecordRun `json:"suite_runs"`
	Suites         map[string]json.RawMessage            `json:"suites"`
	SuiteEvents    map[string]string                     `json:"suite_events"`
	Statuses       map[string]statesRecordStatus         `json:"statuses"`
	StatusesUnread bool                                  `json:"statuses_unread"`
	LastEventAt    int64                                 `json:"last_event_at"`
	Webhook        bool                                  `json:"webhook"`
	Generation     uint64                                `json:"generation"`
	SettledHash    string                                `json:"settled_hash"`
	VerifiedRev    uint64                                `json:"verified_rev"`
	Claim          json.RawMessage                       `json:"claim"`
}

// statesRecordRun is one check run of the CI record.
type statesRecordRun struct {
	CheckRunID uint64 `json:"check_run_id"`
	SuiteID    string `json:"suite_id"`
	AppID      string `json:"app_id"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// statesRecordStatus is one commit status of the CI record.
type statesRecordStatus struct {
	State        string `json:"state"`
	CreatedAt    string `json:"created_at"`
	CreatorLogin string `json:"creator_login"`
	CreatorID    int64  `json:"creator_id"`
}

// candidates is every run of name the record holds, the run of Checks first.
func (record statesRecord) candidates(name string) []statesRecordRun {
	var runs []statesRecordRun
	if run, held := record.Checks[name]; held {
		runs = append(runs, run)
	}
	for _, suite := range slices.Sorted(maps.Keys(record.SuiteRuns[name])) {
		runs = append(runs, record.SuiteRuns[name][suite])
	}
	return runs
}

// holdsRun is whether the record holds run of id among name's candidates.
func (record statesRecord) holdsRun(name string, id int64) bool {
	return slices.ContainsFunc(record.candidates(name), func(run statesRecordRun) bool { return run.CheckRunID == uint64(id) })
}

// statesRecordKey is the key the listener writes the record of pull request number at head under
// (cistore.Key).
func statesRecordKey(number int, head string) string {
	owner, name, _ := strings.Cut(liveRepo, "/")
	return fmt.Sprintf("%s.%s.pr%d.%s", owner, name, number, head)
}

// readRecord reads the CI record of pull request number at head, and false where the bucket holds
// none.
func (r *statesProof) readRecord(number int, head string) (statesRecord, []byte, bool, error) {
	entry, err := r.ciRecords.Get(statesRecordKey(number, head))
	switch {
	case errors.Is(err, nats.ErrKeyNotFound):
		return statesRecord{}, nil, false, nil
	case err != nil:
		return statesRecord{}, nil, false, err
	}
	var record statesRecord
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		return statesRecord{}, entry.Value(), true, fmt.Errorf("decode the CI record of #%d at %.12s: %w", number, head, err)
	}
	return record, entry.Value(), true, nil
}

// recordHolds waits up to statesWait for the CI record of pull request number at head to hold what
// judge finds nothing wrong with ("" from judge), and ends the row at assertion, naming judge's
// last word and the record, where it does not.
func (r *statesProof) recordHolds(number int, head, assertion string, judge func(statesRecord) string) statesRecord {
	r.t.Helper()
	deadline := time.Now().Add(statesWait)
	for {
		record, raw, held, err := r.readRecord(number, head)
		wrong := "the bucket holds no record"
		switch {
		case err != nil:
			wrong = err.Error()
		case held:
			wrong = judge(record)
		}
		if wrong == "" {
			return record
		}
		if time.Now().After(deadline) {
			r.fail(assertion, "the CI record of #%d at %.12s: %s; it holds %s", number, head, wrong, raw)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// putRecord writes record as the CI record of pull request number at head, a record an earlier
// writer left in the bucket.
func (r *statesProof) putRecord(number int, head string, record map[string]any) {
	encoded, err := json.Marshal(record)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.ciRecords.Put(statesRecordKey(number, head), encoded); err != nil {
		r.t.Fatalf("write the CI record of #%d at %.12s: %v", number, head, err)
	}
}

// legacyRecord is the record of pull request number at head as the release before this one wrote
// it: its checks and statuses, no suite of any run, no workflow event, and no webhook mark.
func legacyRecord(number int, head string, checks, statuses map[string]any) map[string]any {
	owner, name, _ := strings.Cut(liveRepo, "/")
	record := map[string]any{
		"owner": owner, "repo": name, "number": strconv.Itoa(number), "sha": head,
		"checks": checks, "suites": map[string]any{},
		"last_event_at": time.Now().UnixMilli(), "generation": 1, "emitted_count": 0, "settled_emitted": false, "schema": 1,
	}
	if len(statuses) > 0 {
		record["statuses"] = statuses
	}
	return record
}

// awaitPassRead waits up to within for the CI reconcile pass's read of what the request's path
// ends with (and, for a listing of workflow runs, its head_sha) of head at or after from, and ends
// the row at assertion where none comes.
func (r *statesProof) awaitPassRead(head string, from time.Time, within time.Duration, assertion, what string) statesLoggedRequest {
	r.t.Helper()
	deadline := time.Now().Add(within)
	for {
		for _, request := range r.github.readsOf(head, from) {
			if request.maker != statesMakerReconcile {
				continue
			}
			if strings.HasSuffix(request.path, what) || (what == "/actions/runs" && statesHeadWorkflowRuns(request.path, request.query) == head) {
				return request
			}
		}
		if time.Now().After(deadline) {
			r.fail(assertion, "the CI reconcile pass read no %s of %.12s from GitHub within %s; the stand-in was asked: %s",
				what, head, within, requestLines(r.github.readsOf(head, from)))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// awaitPassListing waits up to statesWait for the CI reconcile pass's listing of the CI-results runs
// at or after from, which a pass sends after the heads it takes up, and ends the row at assertion
// where none comes.
func (r *statesProof) awaitPassListing(from time.Time, assertion string) statesLoggedRequest {
	r.t.Helper()
	deadline := time.Now().Add(statesWait)
	for {
		for _, request := range r.github.since(from) {
			if request.maker == statesMakerReconcile && statesCIResultsListing.MatchString(request.path) {
				return request
			}
		}
		if time.Now().After(deadline) {
			r.fail(assertion, "the CI reconcile pass listed no CI-results runs within %s of %s: %s", statesWait, from.UTC().Format("15:04:05.000"), r.github.summary(from))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// statusReadsOf is each read of a head's commit statuses among requests.
func statusReadsOf(requests []statesLoggedRequest) []statesLoggedRequest {
	var reads []statesLoggedRequest
	for _, request := range requests {
		if strings.HasSuffix(request.path, "/statuses") {
			reads = append(reads, request)
		}
	}
	return reads
}

// awaitDispatchLog waits up to statesWait for a line of Dispatch's log, dispatch.log in the run's
// evidence, that holds every one of words, and answers it; it ends the row at assertion where none
// comes, or where the run keeps no evidence to read.
func (r *statesProof) awaitDispatchLog(assertion string, words ...string) string {
	r.t.Helper()
	if r.evidence == "" {
		r.fail(assertion, "UNKNOWN: the run keeps no evidence directory, so Dispatch's log cannot be read for a line holding %q", words)
	}
	path := filepath.Join(r.evidence, "dispatch.log")
	deadline := time.Now().Add(statesWait)
	for {
		content, err := os.ReadFile(path)
		if err != nil {
			r.fail(assertion, "UNKNOWN: read Dispatch's log %s: %v", path, err)
		}
		for _, line := range strings.Split(string(content), "\n") {
			if !slices.ContainsFunc(words, func(word string) bool { return !strings.Contains(line, word) }) {
				return line
			}
		}
		if time.Now().After(deadline) {
			r.fail(assertion, "Dispatch's log %s holds no line holding all of %q within %s", path, words, statesWait)
		}
		time.Sleep(500 * time.Millisecond)
	}
}
