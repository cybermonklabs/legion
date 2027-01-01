package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

var cutoverWitness = bus.WorkerOutboxReleaseRequest{
	SessionID: "ses_cutover_holder", Expected: listenerwire.ControllerDeliveryState{Epoch: 3, Controller: true},
}

const cutoverProject = "ACME"

const cutoverRefusal = "controller delivery projection cannot be replaced: a worker outbox release is recorded"

type fakeHeldWorker struct {
	id           string
	silent       string
	refuse       string
	stale        string
	census       string
	pending      int
	witness      *bus.WorkerOutboxReleaseRequest
	noWitness    bool
	otherProject bool
}

type cutoverRig struct {
	url      string
	dial     func(*testing.T) *nats.Conn
	mu       sync.Mutex
	subjects []string
}

func startCutoverRig(t *testing.T, workers ...fakeHeldWorker) *cutoverRig {
	t.Helper()
	_, url := testnats.Start(t)
	return startCutoverRigOn(t, url, func(t *testing.T) *nats.Conn { return envoybustest.ConnectFixture(t, url) }, workers...)
}

func startCutoverRigOn(t *testing.T, url string, dial func(*testing.T) *nats.Conn, workers ...fakeHeldWorker) *cutoverRig {
	t.Helper()
	rig := &cutoverRig{url: url, dial: dial}
	for _, worker := range workers {
		rig.serve(t, worker)
	}
	watch := dial(t)
	t.Cleanup(watch.Close)
	_, err := watch.Subscribe(">", func(message *nats.Msg) {
		if !strings.HasPrefix(message.Subject, bus.ControllerProjectionReplyPrefix) {
			rig.mu.Lock()
			defer rig.mu.Unlock()
			rig.subjects = append(rig.subjects, message.Subject)
		}
	})
	require.NoError(t, err)
	require.NoError(t, watch.Flush())
	return rig
}

func (r *cutoverRig) serve(t *testing.T, w fakeHeldWorker) {
	t.Helper()
	conn := r.dial(t)
	t.Cleanup(conn.Close)
	witness := &cutoverWitness
	if w.witness != nil {
		witness = w.witness
	}
	if w.noWitness {
		witness = nil
	}
	census := "digest"
	if w.census != "" {
		census = w.census
	}
	named := func(operation string) string {
		if w.stale != "" && strings.HasPrefix(operation, w.stale) {
			return w.id + "-before-restart"
		}
		return w.id
	}
	project := func(data []byte) string {
		var request bus.ControllerProjectionWitnessRequest
		if err := json.Unmarshal(data, &request); err != nil {
			return ""
		}
		if w.otherProject {
			return request.Project + "OTHER"
		}
		return request.Project
	}
	answers := map[string]func(operation string, data []byte) any{
		bus.ControllerProjectionHeldWorkersOperation: func(string, []byte) any {
			return bus.ControllerProjectionHeldWorker{WorkerID: w.id}
		},
		bus.ControllerProjectionInstallOperationPrefix + w.id: func(operation string, data []byte) any {
			return bus.ControllerProjectionInstallReceipt{
				WorkerID: named(operation), Project: project(data), ChangedSessions: []string{}, MembershipDigest: "digest", Witness: witness,
			}
		},
		bus.ControllerProjectionVerifyOperationPrefix + w.id: func(operation string, data []byte) any {
			return bus.ControllerProjectionVerification{
				WorkerID: named(operation), Project: project(data), CensusDigest: census, MembershipDigest: "digest", PendingClaimChanges: w.pending, Witness: witness,
			}
		},
		bus.WorkerOutboxReleaseOperationPrefix + w.id: func(operation string, data []byte) any {
			var request bus.WorkerOutboxReleaseRequest
			if err := json.Unmarshal(data, &request); err != nil {
				return nil
			}
			return bus.WorkerOutboxReleaseReceipt{WorkerID: named(operation), State: request.Expected}
		},
	}
	for operation, value := range answers {
		_, err := conn.Subscribe(bus.ControllerProjectionOperatorPrefix+operation, func(message *nats.Msg) {
			if w.silent != "" && strings.HasPrefix(operation, w.silent) {
				return
			}
			answer := bus.ControllerDeliveryAnswer{Error: cutoverRefusal}
			if w.refuse == "" || !strings.HasPrefix(operation, w.refuse) {
				encoded, err := json.Marshal(value(operation, message.Data))
				if err != nil {
					return
				}
				answer = bus.ControllerDeliveryAnswer{Value: encoded}
			}
			data, err := json.Marshal(answer)
			if err != nil {
				return
			}
			_ = message.Respond(data)
		})
		require.NoError(t, err)
	}
	require.NoError(t, conn.Flush())
}

func runCutover(t *testing.T, url string, args ...string) (int, string) {
	t.Helper()
	return runCutoverWith(t, map[string]string{"NATS_URLS": url}, args...)
}

func runCutoverWith(t *testing.T, settings map[string]string, args ...string) (int, string) {
	t.Helper()
	env := bootEnvironment(settings)
	var out, errOut bytes.Buffer
	code := runSubcommand(testwait.Context(t), append([]string{"cutover-operator"}, args...), env, &out, &errOut)
	return code, out.String() + errOut.String()
}

func cutoverArgs(step string, expect int) []string {
	return cutoverProjectArgs(step, expect, "--controller-project", cutoverProject)
}

func cutoverProjectArgs(step string, expect int, project ...string) []string {
	return append([]string{step, "--expect-workers", strconv.Itoa(expect), "--find-window", "1s", "--wait", "2s"}, project...)
}

func cutoverLine(output, prefix string) string {
	for line := range strings.Lines(output) {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}

func TestTheCutoverOperatorExitsZeroOnTwoCurrentMatchingSuccesses(t *testing.T) {
	t.Parallel()
	rig := startCutoverRig(t, fakeHeldWorker{id: "held-a"}, fakeHeldWorker{id: "held-b"})
	for _, step := range cutoverSteps {
		code, output := runCutover(t, rig.url, cutoverArgs(step, 2)...)
		require.Zero(t, code, "%s:\n%s", step, output)
	}
	sent := slices.Concat(bus.ControllerProjectionOperatorSubjects("held-a"), bus.ControllerProjectionOperatorSubjects("held-b"))
	rig.mu.Lock()
	defer rig.mu.Unlock()
	require.NotEmpty(t, rig.subjects)
	for _, subject := range rig.subjects {
		require.True(t, slices.Contains(sent, subject), "the cutover operator sent %s, a subject outside bus.ControllerProjectionOperatorSubjects", subject)
	}
}

func TestTheCutoverOperatorExitCodes(t *testing.T) {
	t.Parallel()
	other := bus.WorkerOutboxReleaseRequest{SessionID: cutoverWitness.SessionID, Expected: listenerwire.ControllerDeliveryState{Epoch: 4, Controller: true}}
	two := func(second fakeHeldWorker) []fakeHeldWorker {
		second.id = "held-b"
		return []fakeHeldWorker{{id: "held-a"}, second}
	}
	type exitRow struct {
		name    string
		workers []fakeHeldWorker
		args    []string
		want    int
		says    string
	}
	rows := []exitRow{
		{"no held worker answers", nil, cutoverArgs("verify", 2), cutoverUnreached, "no held worker answered"},
		{"one of two find answers is suppressed", two(fakeHeldWorker{silent: bus.ControllerProjectionHeldWorkersOperation}), cutoverArgs("install", 2), cutoverUnreached, "1 held workers answered"},
		{"an extra held worker answers", append(two(fakeHeldWorker{}), fakeHeldWorker{id: "held-c"}), cutoverArgs("install", 2), cutoverUnreached, "3 held workers answered"},
		{"one of two install replies is suppressed", two(fakeHeldWorker{silent: bus.ControllerProjectionInstallOperationPrefix}), cutoverArgs("install", 2), cutoverUnreached, "install on held-b: no answer"},
		{"one of two verify replies is suppressed", two(fakeHeldWorker{silent: bus.ControllerProjectionVerifyOperationPrefix}), cutoverArgs("verify", 2), cutoverUnreached, "verify on held-b: no answer"},
		{"one of two release replies is suppressed", two(fakeHeldWorker{silent: bus.WorkerOutboxReleaseOperationPrefix}), cutoverArgs("release", 2), cutoverUnreached, "release on held-b: no answer"},
		{"a restarted worker's old install receipt", two(fakeHeldWorker{stale: bus.ControllerProjectionInstallOperationPrefix}), cutoverArgs("install", 2), cutoverUnreached, "install on held-b: the answer does not name that process"},
		{"a restarted worker's old release receipt", two(fakeHeldWorker{stale: bus.WorkerOutboxReleaseOperationPrefix}), cutoverArgs("release", 2), cutoverUnreached, "release on held-b: the answer does not name that process"},
		{"a refusal", two(fakeHeldWorker{refuse: bus.ControllerProjectionInstallOperationPrefix}), cutoverArgs("install", 2), cutoverRefused, "install on held-b refused: " + cutoverRefusal},
		{"the census digest differs from the membership digest", two(fakeHeldWorker{census: "census"}), cutoverArgs("verify", 2), cutoverRefused, "verify on held-b failed: census digest census, membership digest digest"},
		{"a claim change is pending", two(fakeHeldWorker{pending: 1}), cutoverArgs("verify", 2), cutoverRefused, "1 pending claim changes"},
		{"the held workers report two states of the holder", two(fakeHeldWorker{witness: &other}), cutoverArgs("release", 2), cutoverRefused, "do not report one state"},
		{"the named controller role has no holder", []fakeHeldWorker{{id: "held-a", noWitness: true}, {id: "held-b", noWitness: true}}, cutoverArgs("release", 2), cutoverRefused, "verify on held-b failed: the controller role legion-acme-controller of project ACME has no holder"},
		{"verify: the named controller role has no holder", []fakeHeldWorker{{id: "held-a", noWitness: true}, {id: "held-b", noWitness: true}}, cutoverArgs("verify", 2), cutoverRefused, "verify on held-b failed: the controller role legion-acme-controller of project ACME has no holder"},
		{"install: the named controller role has no holder", []fakeHeldWorker{{id: "held-a", noWitness: true}, {id: "held-b", noWitness: true}}, cutoverArgs("install", 2), cutoverSucceeded, "no witness: legion-acme-controller has no holder"},
		{"a worker answers for another project", two(fakeHeldWorker{otherProject: true}), cutoverArgs("install", 2), cutoverUnreached, "install on held-b: the answer does not name that process and its request"},
		{"N is 0", two(fakeHeldWorker{}), cutoverArgs("install", 0), cutoverUnreached, "usage: envoy-dispatch cutover-operator"},
		{"N is missing", two(fakeHeldWorker{}), []string{"install", "--find-window", "1s", "--controller-project", cutoverProject}, cutoverUnreached, "usage: envoy-dispatch cutover-operator"},
	}
	for _, step := range cutoverSteps {
		rows = append(rows, exitRow{step + " without --controller-project", two(fakeHeldWorker{}), cutoverProjectArgs(step, 2), cutoverUnreached, "requires --controller-project"})
		for _, project := range []string{"", "infra", "INFRA.X", "_", "ACMECORPORATE"} {
			rows = append(rows, exitRow{
				fmt.Sprintf("%s with --controller-project %q", step, project), two(fakeHeldWorker{}),
				cutoverProjectArgs(step, 2, "--controller-project="+project), cutoverUnreached, "is not a Dispatch project key",
			})
		}
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := startCutoverRig(t, row.workers...)
			code, output := runCutover(t, rig.url, row.args...)
			require.Equal(t, row.want, code, output)
			require.Contains(t, output, row.says)
		})
	}
}

func TestEveryCutoverReceiptNamesTheProjectTheWitnessAndTheEpoch(t *testing.T) {
	t.Parallel()
	rig := startCutoverRig(t, fakeHeldWorker{id: "held-a"}, fakeHeldWorker{id: "held-b"})
	named := fmt.Sprintf("controller project %s, witness session %s, epoch %d", cutoverProject, cutoverWitness.SessionID, cutoverWitness.Expected.Epoch)
	for step, receipt := range map[string]string{"install": "installed through ", "verify": "verified through ", "release": "released "} {
		code, output := runCutover(t, rig.url, cutoverArgs(step, 2)...)
		require.Zero(t, code, "%s:\n%s", step, output)
		for _, worker := range []string{"held-a", "held-b"} {
			require.Contains(t, cutoverLine(output, receipt+worker), named, "the %s receipt of %s:\n%s", step, worker, output)
		}
	}
}

func cutoverProjectionArgs(step, project string) []string {
	return []string{step, "--expect-workers", "2", "--find-window", "2s", "--wait", "10s", "--controller-project", project}
}

func TestTheCutoverOperatorInstallsVerifiesAndReleasesEveryHeldWorker(t *testing.T) {
	t.Parallel()
	const oldHolder, newHolder, otherHolder = "ses_cutover_old", "ses_cutover_new", "ses_cutover_alpha"
	rig := startProjectionRig(t, oldHolder)
	alpha := contracts.ControllerRoleToken("alpha")
	require.Less(t, alpha, projectionRole, "another project's controller role sorts before the named one")
	_, err := rig.claims.Put(alpha, []byte(`{"holder_session_id":"`+otherHolder+`"}`))
	require.NoError(t, err)
	first := rig.startWorker(t, "cutover-first", true)
	second := rig.startWorker(t, "cutover-second", true)
	rig.startWorker(t, "cutover-unheld", false)
	rig.writeHolder(t, newHolder)
	for _, operation := range []string{installProjection("cutover-first"), bus.ControllerProjectionVerifyOperationPrefix + "cutover-first"} {
		answer := rig.operate(t, operation, bus.ControllerProjectionWitnessRequest{Project: "projection"})
		require.Contains(t, answer.Error, "is not a Dispatch project key", "%s with a lower-case project", operation)
	}
	args := func(step string) []string { return cutoverProjectionArgs(step, projectionProject.Project) }
	code, output := runCutover(t, rig.url, args("verify")...)
	require.Equal(t, cutoverRefused, code, "a holder written past the gate fails verify until the install:\n%s", output)
	for _, step := range cutoverSteps {
		code, output = runCutover(t, rig.url, args(step)...)
		require.Zero(t, code, "%s:\n%s", step, output)
	}
	state := rig.state(t, newHolder)
	require.True(t, state.Controller)
	named := fmt.Sprintf("controller project PROJECTION, witness session %s, epoch %d", newHolder, state.Epoch)
	for _, worker := range []string{"cutover-first", "cutover-second"} {
		require.Contains(t, cutoverLine(output, "released "+worker), named, "the release receipt names the state that the state read returns:\n%s", output)
	}
	requireOutboxReleased(t, first)
	requireOutboxReleased(t, second)
	recorded, worker, session := readRecordedOutboxRelease(t, rig)
	require.True(t, recorded)
	require.Contains(t, []string{"cutover-first", "cutover-second"}, worker)
	require.Equal(t, newHolder, session, "the witness is the holder of the named project's controller role, not of the role that sorts first")
	code, output = runCutover(t, rig.url, args("install")...)
	require.Equal(t, cutoverRefused, code, output)
	require.Contains(t, output, store.ErrControllerProjectionReleased.Error())
}

func TestTheCutoverOperatorReleasesNothingWhenTheNamedControllerRoleHasNoHolder(t *testing.T) {
	t.Parallel()
	rig := startProjectionRig(t, "ses_cutover_projection")
	first := rig.startWorker(t, "cutover-noholder-first", true)
	second := rig.startWorker(t, "cutover-noholder-second", true)
	code, output := runCutover(t, rig.url, cutoverProjectionArgs("release", "NOHOLDER")...)
	require.Equal(t, cutoverRefused, code, output)
	require.Contains(t, output, "cutover-operator: verify on cutover-noholder-second failed: the controller role legion-noholder-controller of project NOHOLDER has no holder\n")
	requireOutboxHeld(t, first)
	requireOutboxHeld(t, second)
	recorded, _, _ := readRecordedOutboxRelease(t, rig)
	require.False(t, recorded)
}

func TestTheCutoverOperatorVerifyFailsWhenTheNamedControllerRoleHasNoHolder(t *testing.T) {
	t.Parallel()
	rig := startProjectionRig(t, "ses_cutover_projection")
	workers := []string{"cutover-noholder-verify-first", "cutover-noholder-verify-second"}
	first := rig.startWorker(t, workers[0], true)
	second := rig.startWorker(t, workers[1], true)
	code, output := runCutover(t, rig.url, cutoverProjectionArgs("verify", "NOHOLDER")...)
	require.Equal(t, cutoverRefused, code, output)
	for _, worker := range workers {
		require.Contains(t, output, "cutover-operator: verify on "+worker+" failed: the controller role legion-noholder-controller of project NOHOLDER has no holder\n", output)
		require.NotContains(t, output, "verified through "+worker, output)
	}
	requireOutboxHeld(t, first)
	requireOutboxHeld(t, second)
}

func TestTheCutoverOperatorNeedsNoRightBeyondTheCutoverOperatorGrant(t *testing.T) {
	t.Parallel()
	operatorSeed, operator := testnats.User(t)
	workerSeed, worker := testnats.User(t)
	cutover := natsgrant.ControllerCutoverOperator()
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: operator, Grant: testnats.Grant{
			Publish: testnats.GrantRules{Allow: cutover.Publish}, Subscribe: testnats.GrantRules{Allow: cutover.Subscribe},
		}},
		testnats.GrantedUser{Public: worker, Grant: testnats.Grant{
			Publish: testnats.GrantRules{Allow: []string{">"}}, Subscribe: testnats.GrantRules{Allow: []string{">"}},
		}},
	)
	dial := func(t *testing.T) *nats.Conn {
		conn, err := bus.Dial("cutover-fake-worker", []string{server.URL()}, testnats.SeedOnly(workerSeed))
		require.NoError(t, err)
		return conn
	}
	rig := startCutoverRigOn(t, server.URL(), dial, fakeHeldWorker{id: "held-a"}, fakeHeldWorker{id: "held-b"})
	for _, step := range cutoverSteps {
		code, output := runCutoverWith(t, map[string]string{"NATS_URLS": rig.url, "NATS_NKEY_SEED": operatorSeed}, cutoverArgs(step, 2)...)
		require.Zero(t, code, "%s as the ControllerCutoverOperator grant:\n%s", step, output)
	}
}

func cutoverAlreadyReleased(workerID, session string, epoch uint64) string {
	return fmt.Sprintf("already released %s: witness session %s, epoch %d\n", workerID, session, epoch)
}

func cutoverReleasedWith(session string, epoch uint64) string {
	return fmt.Sprintf("controller project %s, witness session %s, epoch %d (already released: false)", projectionProject.Project, session, epoch)
}

func TestAReleaseRerunAfterTheWitnessEpochChangesReleasesOnlyTheHeldWorker(t *testing.T) {
	t.Parallel()
	const holder, away = "ses_recovery_epoch_holder", "ses_recovery_epoch_away"
	const first, second = "recovery-epoch-first", "recovery-epoch-second"
	rig := startProjectionRig(t, holder)
	sentFirst, sentSecond := rig.watchReleases(t, first), rig.watchReleases(t, second)
	released := rig.startWorker(t, first, true)
	held := rig.startWorker(t, second, true)
	before := rig.state(t, holder)
	rig.release(t, first, holder)
	requireOutboxReleased(t, released)
	requireOutboxHeld(t, held)

	rig.handOver(t, "recovery-epoch-away", holder, away)
	rig.handOver(t, "recovery-epoch-back", away, holder)
	fresh := rig.state(t, holder)
	require.True(t, fresh.Controller)
	require.Greater(t, fresh.Epoch, before.Epoch, "the witness epoch changed after the partial release")

	code, output := runCutover(t, rig.url, cutoverProjectionArgs("release", projectionProject.Project)...)
	require.Zero(t, code, "a rerun after a partial release and a witness epoch change:\n%s", output)
	require.Equal(t, cutoverAlreadyReleased(first, holder, before.Epoch), cutoverLine(output, "already released "+first), output)
	require.Empty(t, cutoverLine(output, "released "+first), "the rerun sent a release to the released worker:\n%s", output)
	require.Contains(t, cutoverLine(output, "released "+second), cutoverReleasedWith(holder, fresh.Epoch), "the held worker is released with the fresh witness:\n%s", output)
	requireOutboxReleased(t, held)
	require.Equal(t, 1, sentFirst(), "release requests to the worker released before the epoch change")
	require.Equal(t, 1, sentSecond(), "release requests to the held worker")
	recorded, by, session := readRecordedOutboxRelease(t, rig)
	require.True(t, recorded)
	require.Equal(t, first, by, "the durable release record keeps the first release")
	require.Equal(t, holder, session)
}

func TestAReleaseRerunAfterTheOperatorStoppedMidReleaseIsSafe(t *testing.T) {
	t.Parallel()
	const holder, first, second = "ses_recovery_stopped", "recovery-stopped-first", "recovery-stopped-second"
	rig := startProjectionRig(t, holder)
	sentFirst, sentSecond := rig.watchReleases(t, first), rig.watchReleases(t, second)
	released := rig.startWorker(t, first, true)
	held := rig.startWorker(t, second, true)
	witness := rig.state(t, holder)
	rig.release(t, first, holder)
	args := cutoverProjectionArgs("release", projectionProject.Project)

	code, output := runCutover(t, rig.url, args...)
	require.Zero(t, code, "a rerun after the operator stopped with one of two workers released:\n%s", output)
	require.Equal(t, cutoverAlreadyReleased(first, holder, witness.Epoch), cutoverLine(output, "already released "+first), output)
	require.Empty(t, cutoverLine(output, "released "+first), "the rerun sent a release to the released worker:\n%s", output)
	require.Contains(t, cutoverLine(output, "released "+second), cutoverReleasedWith(holder, witness.Epoch), output)
	requireOutboxReleased(t, released)
	requireOutboxReleased(t, held)

	code, output = runCutover(t, rig.url, args...)
	require.Zero(t, code, "a rerun with every worker released:\n%s", output)
	for _, worker := range []string{first, second} {
		require.Equal(t, cutoverAlreadyReleased(worker, holder, witness.Epoch), cutoverLine(output, "already released "+worker), output)
		require.Empty(t, cutoverLine(output, "released "+worker), "the rerun sent a release to the released worker %s:\n%s", worker, output)
	}
	require.Equal(t, 1, sentFirst(), "release requests to the worker released before the operator stopped")
	require.Equal(t, 1, sentSecond(), "release requests to the worker released by the first rerun")
}

func TestAReleaseRerunAfterOneWorkerRestartsReleasesOnlyThatWorker(t *testing.T) {
	t.Parallel()
	const holder = "ses_recovery_restart"
	const first, second, replacement = "recovery-restart-first", "recovery-restart-second", "recovery-restart-replacement"
	rig := startProjectionRig(t, holder)
	sentFirst, sentReplacement := rig.watchReleases(t, first), rig.watchReleases(t, replacement)
	released := rig.startWorker(t, first, true)
	_, stopSecond := rig.bootWorker(t, second, true)
	args := cutoverProjectionArgs("release", projectionProject.Project)
	code, output := runCutover(t, rig.url, args...)
	require.Zero(t, code, "the first release:\n%s", output)
	witness := rig.state(t, holder)
	stopSecond()
	restarted := rig.startWorker(t, replacement, true)
	requireOutboxHeld(t, restarted)

	code, output = runCutover(t, rig.url, args...)
	require.Zero(t, code, "a rerun after one worker restarted:\n%s", output)
	require.Equal(t, cutoverAlreadyReleased(first, holder, witness.Epoch), cutoverLine(output, "already released "+first), output)
	require.Empty(t, cutoverLine(output, "released "+first), "the rerun sent a release to the released worker:\n%s", output)
	require.Contains(t, cutoverLine(output, "released "+replacement), cutoverReleasedWith(holder, witness.Epoch), output)
	requireOutboxReleased(t, released)
	requireOutboxReleased(t, restarted)
	require.Equal(t, 1, sentFirst(), "release requests to the worker that did not restart")
	require.Equal(t, 1, sentReplacement(), "release requests to the restarted worker")
}

func TestAReleaseRerunAfterAWorkerRestartsAcrossAnEpochChangeReleasesItWithTheFreshWitness(t *testing.T) {
	t.Parallel()
	const holder, away = "ses_recovery_reepoch_holder", "ses_recovery_reepoch_away"
	const first, second, replacement = "recovery-reepoch-first", "recovery-reepoch-second", "recovery-reepoch-replacement"
	rig := startProjectionRig(t, holder)
	sentFirst, sentReplacement := rig.watchReleases(t, first), rig.watchReleases(t, replacement)
	released := rig.startWorker(t, first, true)
	_, stopSecond := rig.bootWorker(t, second, true)
	args := cutoverProjectionArgs("release", projectionProject.Project)
	code, output := runCutover(t, rig.url, args...)
	require.Zero(t, code, "the first release:\n%s", output)
	before := rig.state(t, holder)

	rig.handOver(t, "recovery-reepoch-away", holder, away)
	rig.handOver(t, "recovery-reepoch-back", away, holder)
	fresh := rig.state(t, holder)
	require.True(t, fresh.Controller)
	require.Greater(t, fresh.Epoch, before.Epoch, "the witness epoch changed after the first release")
	stopSecond()
	restarted := rig.startWorker(t, replacement, true)
	requireOutboxHeld(t, restarted)

	code, output = runCutover(t, rig.url, args...)
	require.Zero(t, code, "a rerun after a worker restarted across a witness epoch change:\n%s", output)
	require.Equal(t, cutoverAlreadyReleased(first, holder, before.Epoch), cutoverLine(output, "already released "+first), output)
	require.Empty(t, cutoverLine(output, "released "+first), "the rerun sent a release to the released worker:\n%s", output)
	require.Contains(t, cutoverLine(output, "released "+replacement), cutoverReleasedWith(holder, fresh.Epoch), "the restarted worker is released with the fresh witness:\n%s", output)
	requireOutboxReleased(t, released)
	requireOutboxReleased(t, restarted)
	require.Equal(t, 1, sentFirst(), "release requests to the worker that did not restart")
	require.Equal(t, 1, sentReplacement(), "release requests to the restarted worker")
}
