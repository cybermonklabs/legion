package api

// legion_fence_test.go holds the Legion fence's request check and its raise and read routes
// (legion_fence.go) to their contract.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheLegionEpochHeaderParses holds parseLegionEpoch to the header's grammar, one row
// each, on a write of the FENCEA daemon: each request is read off the wire by net/http
// (http.ReadRequest), so a value is what net/http's own trim of a field line leaves. FENCEA/1,
// FENCEA/2 with a space before and after it, and FENCEA/9223372036854775807 take; no field line is
// a write that names no epoch; and every other value, two field lines, and another project's
// epoch on a FENCEA session each give 400 EPOCH_INPUT.
func TestTheLegionEpochHeaderParses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		lines []string
		// epoch is what the header names, and named whether it names one; refused is a row
		// parseLegionEpoch answers EPOCH_INPUT.
		epoch   int64
		named   bool
		refused bool
	}{
		{name: "FENCEA/1", lines: []string{"FENCEA/1"}, epoch: 1, named: true},
		{name: "FENCEA/2 with a space before and after it", lines: []string{"  FENCEA/2 "}, epoch: 2, named: true},
		{name: "the largest epoch int64 holds", lines: []string{"FENCEA/9223372036854775807"}, epoch: 9223372036854775807, named: true},
		{name: "no field line", lines: nil},
		{name: "an empty value", lines: []string{""}, refused: true},
		{name: "epoch 0", lines: []string{"FENCEA/0"}, refused: true},
		{name: "a negative epoch", lines: []string{"FENCEA/-1"}, refused: true},
		{name: "a sign", lines: []string{"FENCEA/+1"}, refused: true},
		{name: "a leading zero", lines: []string{"FENCEA/01"}, refused: true},
		{name: "an epoch that is no number", lines: []string{"FENCEA/x"}, refused: true},
		{name: "no slash", lines: []string{"FENCEA2"}, refused: true},
		{name: "a second slash", lines: []string{"FENCEA/1/2"}, refused: true},
		{name: "an inner space", lines: []string{"FENCEA /1"}, refused: true},
		{name: "a lower-case project", lines: []string{"fencea/1"}, refused: true},
		{name: "a project of one character", lines: []string{"F/1"}, refused: true},
		{name: "a project over ten characters", lines: []string{"FENCEABCDEFG/1"}, refused: true},
		{name: "an epoch past int64", lines: []string{"FENCEA/9223372036854775808"}, refused: true},
		{name: "two field lines", lines: []string{"FENCEA/1", "FENCEA/2"}, refused: true},
		{name: "a comma list", lines: []string{"FENCEA/1, FENCEA/2"}, refused: true},
		{name: "another project's epoch", lines: []string{"FENCEB/2"}, refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var wire strings.Builder
			wire.WriteString("PATCH /api/v1/issues/FENCEA-1 HTTP/1.1\r\nHost: dispatch.example\r\n")
			for _, line := range row.lines {
				wire.WriteString("Legion-Epoch:" + line + "\r\n")
			}
			wire.WriteString("\r\n")
			request, err := http.ReadRequest(bufio.NewReader(strings.NewReader(wire.String())))
			if err != nil {
				t.Fatalf("read the request off the wire: %v", err)
			}
			epoch, named, err := parseLegionEpoch(request.Header, fenceTestProject)
			if row.refused {
				var refusal *apiError
				if !errors.As(err, &refusal) || refusal.code != apicode.EpochInput {
					t.Fatalf("%q answered epoch %d, named %v, error %v, want 400 EPOCH_INPUT", row.lines, epoch, named, err)
				}
				return
			}
			if err != nil || epoch != row.epoch || named != row.named {
				t.Fatalf("%q answered epoch %d, named %v, error %v, want epoch %d, named %v", row.lines, epoch, named, err, row.epoch, row.named)
			}
		})
	}
}

// The projects of the raise's tests beside fenceTestProject: fenceOtherProject, which has a daemon
// of its own, and fencePrivateProject, which a test makes private, owned by brokerTestPerson.
const (
	fenceOtherProject   = "FENCEB"
	fencePrivateProject = "FENCEP"
)

// fenceVersions are the two mounts of the raise and the read.
var fenceVersions = [...]string{"v1", "v2"}

// fenceOutcomes are the outcomes legionFenceRaisesMetric counts.
var fenceOutcomes = []string{raiseOutcomeRaised, raiseOutcomeUnchanged, raiseOutcomeBusy, raiseOutcomeNotChecked, raiseOutcomeRefused, raiseOutcomeInput}

// earlierBuildAdmit is how the release before the fence registers its process, and writes its row
// again after a lapse or a prune (that release's processes.admit): its server_processes row, whose
// conflict it takes as a heartbeat, and the keyword and excerpt registration rows that row feeds.
// It writes no row in server_process_fence_protocols, so the trigger of migration 20261208055908
// judges it. Its other values are that release's own: owner_lock_protocol, legion_state_intake and
// keyword_spec_vectors 1, commit c0. $1 is the instance.
const earlierBuildAdmit = `
	with registered as (
		insert into server_processes (instance, commit, dashboard_build, signing_keys,
			schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol,
			legion_state_intake)
		values ($1, 'c0', 'build-c0', '{}', 0, 0, '', false, 1, 1)
		on conflict (instance) do update set heartbeat_at = now()
		returning instance
	), keywords as (
		insert into server_process_keyword_spec_vectors (instance, keyword_spec_vectors)
		select instance, 1 from registered
		on conflict (instance) do nothing
	)
	insert into server_process_excerpts_owed_by_document (instance)
	select instance from registered
	on conflict (instance) do nothing`

// fenceBarrier is one of the fence's hooks as a test holds it: the server's (afterFenceGate,
// afterRaiseGate) or a registration's (processes.Instance.AfterFenceRow): the next call that
// reaches the hook once the test arms it waits there until the test releases it, and every other
// call passes.
type fenceBarrier struct{ armed atomic.Pointer[fenceHold] }

// fenceHold is one armed hold: reached closes once a call waits at the hook, and release lets it
// go on.
type fenceHold struct {
	reached chan struct{}
	release <-chan struct{}
}

// pass is the hook the code under test calls.
func (b *fenceBarrier) pass() {
	if hold := b.armed.Swap(nil); hold != nil {
		close(hold.reached)
		<-hold.release
	}
}

// arm holds the next call of the hook. It answers a channel that closes once that call waits
// there, and its release, which the test's cleanup runs too (heldUntilReleased), so a test that
// fails while a call waits leaves none waiting.
func (b *fenceBarrier) arm(t *testing.T) (<-chan struct{}, func()) {
	t.Helper()
	released, release := heldUntilReleased(t)
	hold := &fenceHold{reached: make(chan struct{}), release: released}
	b.armed.Store(hold)
	return hold.reached, release
}

// fenceRig is the fence's tests' server: the broker-token rig, FENCEA and FENCEB, each with one
// issue and its own daemon's broker token (fenceDaemonToken, fenceDaemonTokenOf), the fence's
// counters on a registry of the rig's own, and the server's three barriers: check in
// afterFenceCheck, which holds a daemon's write once it has passed the first check, before its
// handler and so before its first transaction asks for the gate; step in afterFenceGate, which
// holds a daemon write's transaction once its step holds the gate shared and has passed, before its
// COMMIT; and raise in afterRaiseGate, which holds a raise once it holds the gate exclusively,
// before it writes the fence and commits.
type fenceRig struct {
	*brokerTokenRig
	caller             *brokerCaller
	registry           *metrics.Registry
	check, step, raise *fenceBarrier
	issues             map[string]string
	// beatPIDs, when set, receives each beat's backend process id from checkingRegistration.
	beatPIDs chan uint32
}

func newFenceRig(t *testing.T) *fenceRig {
	t.Helper()
	return newFenceRigOn(t, testServerOptions{})
}

// newFenceRigOn is newFenceRig on a server built from serving, whose fence settings and barriers
// the rig sets itself: a test that needs a document settle delay, a file store or a database of its
// own sets them there.
func newFenceRigOn(t *testing.T, serving testServerOptions) *fenceRig {
	t.Helper()
	rig := &fenceRig{
		caller: newBrokerCaller(t), registry: metrics.New(),
		check: &fenceBarrier{}, step: &fenceBarrier{}, raise: &fenceBarrier{}, issues: map[string]string{},
	}
	serving.metrics = rig.registry
	serving.afterFenceCheck, serving.afterFenceGate, serving.afterRaiseGate = rig.check.pass, rig.step.pass, rig.raise.pass
	rig.brokerTokenRig = newBrokerTokenRigOn(t, serving)
	for _, project := range []string{fenceTestProject, fenceOtherProject} {
		rig.createProject(t, project)
		rig.issues[project] = createdIssue(t, "file an issue of "+project, rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "The work of " + project, "force": true,
		})).Key
		rig.broker.Says(fenceDaemonTokenOf(project), fenceDaemonToken(rig.caller.jkt, project))
	}
	return rig
}

// fenceDaemonTokenOf is the token the fence rig's broker answers as project's own daemon's.
func fenceDaemonTokenOf(project string) string { return "the-daemon-token-of-" + project }

// createProject has the test's person create project, public.
func (rig *fenceRig) createProject(t *testing.T, project string) {
	t.Helper()
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", project, created.Code, created.Body.String())
	}
}

// makePrivate makes project private, owned by the test's person, as the route tour does.
func (rig *fenceRig) makePrivate(t *testing.T, project string) {
	t.Helper()
	seedExec(t, rig.database, project+" made private",
		`update projects set owner = $2, visibility = 'private' where key = $1`, project, brokerTestPerson)
}

// raiseRequest is a raise of project's fence to epoch at version as token, with a fresh proof of
// the rig's caller, under key where it is not empty.
func (rig *fenceRig) raiseRequest(t *testing.T, version, project, token string, epoch any, key string) *http.Request {
	t.Helper()
	request := rig.caller.presenting(t, http.MethodPut, "/api/"+version+"/projects/"+project+"/legion/fence", token,
		map[string]any{"epoch": epoch})
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return request
}

// raiseBy is a raise of project's fence to epoch at version by project's own daemon, unkeyed.
func (rig *fenceRig) raiseBy(t *testing.T, version, project string, epoch int64) *http.Request {
	t.Helper()
	return rig.raiseRequest(t, version, project, fenceDaemonTokenOf(project), epoch, "")
}

// personRaise is a raise of project's fence to epoch at version by the test's person at a browser.
func personRaise(t *testing.T, version, project string, epoch int64, login string) *http.Request {
	t.Helper()
	return withPerson(brokerRequest(t, http.MethodPut, "/api/"+version+"/projects/"+project+"/legion/fence",
		map[string]any{"epoch": epoch}, "", ""), login)
}

// publishRequest is the write of project's daemon at Legion-Epoch project/epoch that names session
// the tester of the rig's issue of project, so each write with a session of its own changes the
// set and opens one transaction that writes: PUT /api/v1/issues/{key}/role-holders, which takes no
// key, or, under key, the keyed PUT /api/v2/issues/{key}/role-holder-set.
func (rig *fenceRig) publishRequest(t *testing.T, project string, epoch int64, session, key string) *http.Request {
	t.Helper()
	path := "/api/v1/issues/" + rig.issues[project] + "/role-holders"
	if key != "" {
		path = "/api/v2/issues/" + rig.issues[project] + "/role-holder-set"
	}
	request := rig.caller.presenting(t, http.MethodPut, path, fenceDaemonTokenOf(project), map[string]any{
		"holders": []issueRoleHolder{{Role: "tester", Session: session}},
	})
	request.Header.Set(contracts.LegionEpochHeader, project+"/"+strconv.FormatInt(epoch, 10))
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return request
}

// sent serves request through the rig's server on a goroutine of its own and answers the channel
// its answer arrives on.
func (rig *fenceRig) sent(request *http.Request) <-chan *httptest.ResponseRecorder {
	return sentThrough(rig.handler, request)
}

// sentThrough serves request through handler on a goroutine of its own and answers the channel its
// answer arrives on.
func sentThrough(handler http.Handler, request *http.Request) <-chan *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered
}

// oneConnectionServer is a server of the rig's own on a store of one connection of its own
// (oneConnectionStore), with that connection's backend process id, for a call a test watches wait
// for a lock the rig's server holds at a barrier (awaitFenceLockWait): every statement a request
// sent through it makes on the server's store runs on that backend, so the wait reads that
// request's backend and no other. It is the rig's Deps with the store replaced, as
// oneConnectionHandler builds one, the broker-token verifier, LegionStatusScope and the document
// service among them, and the fence state of the rig's server (serverFenceState): its three
// barriers, and the fence's counters on the rig's registry, which count the request as the rig's
// server counts its own. It registers no metric of its own (Deps.Metrics nil): a second counter
// under the same name would stand beside the rig's in the scrape, and fenceSamples would read one
// of the two.
func (rig *fenceRig) oneConnectionServer(t *testing.T) (http.Handler, uint32) {
	t.Helper()
	callStore, pid := oneConnectionStore(t, rig.deps)
	callDeps := rig.deps
	callDeps.Store, callDeps.Metrics = callStore, nil
	mux := http.NewServeMux()
	served := register(mux, t.Context(), callDeps)
	served.serverFenceState = rig.served.serverFenceState
	// Registered after the store's close and so run before it, as oneConnectionHandler's wait is.
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })
	return mux, pid
}

// fence is project's fence as committed.
func (rig *fenceRig) fence(t *testing.T, project string) legion.Fence {
	t.Helper()
	fence, err := legion.ReadFence(context.Background(), rig.database.Pool, project)
	if err != nil {
		t.Fatalf("read %s's fence: %v", project, err)
	}
	return fence
}

// tester is the session the rig's issue of project stores as its tester, empty for none.
func (rig *fenceRig) tester(t *testing.T, project string) string {
	t.Helper()
	var session string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select coalesce((select session from issue_role_holders where issue_key = $1 and role = 'tester'), '')
	`, rig.issues[project]).Scan(&session); err != nil {
		t.Fatalf("read the tester of %s: %v", rig.issues[project], err)
	}
	return session
}

// earlierFenceBuilds counts the rows of server_processes whose process has no row in
// server_process_fence_protocols at processes.FenceProtocol.
func (rig *fenceRig) earlierFenceBuilds(t *testing.T) int {
	t.Helper()
	var rows int
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select count(*) from server_processes s
		where not exists (select from server_process_fence_protocols f where f.instance = s.instance and f.fence_protocol = $1)`,
		processes.FenceProtocol).Scan(&rows); err != nil {
		t.Fatalf("count the server processes that registered no fence protocol: %v", err)
	}
	return rows
}

// checkingRegistration registers a process of this build on the rig's database with
// processes.Register, as cmd/dispatch's joinRegistry does, its registry's timers on clk, so its
// heartbeat beats only when the test moves clk (fenceTick), and, where admission is not nil,
// admission's hook as its AfterFenceRow. Each beat's bound is past the test binary's run, and,
// when rig.beatPIDs is set, each beat sends its backend process id there. Its cleanup deregisters it.
func (rig *fenceRig) checkingRegistration(t *testing.T, clk *clocktest.Fake, admission *fenceBarrier) *processes.Registration {
	t.Helper()
	instance := processes.Instance{
		Commit: "c1", DashboardBuild: "build-c1", SigningKeys: []string{"k0"}, Clock: clk,
		HeartbeatTimeout: pastTheRun,
	}
	if beatPIDs := rig.beatPIDs; beatPIDs != nil {
		instance.AfterBeatBegin = func(pid uint32) { beatPIDs <- pid }
	}
	if admission != nil {
		instance.AfterFenceRow = admission.pass
	}
	// Registration needs the build's assets published (processes' tryRegister), so publish the row
	// it reads.
	if _, err := rig.database.Pool.Exec(context.Background(), `
		insert into dashboard_builds (build, entry, owner_lock_protocol) values ($1, '', $2)
		on conflict do nothing`, instance.DashboardBuild, store.OwnerLockProtocol); err != nil {
		t.Fatalf("publish the dashboard build %s: %v", instance.DashboardBuild, err)
	}
	registration, err := processes.Register(context.Background(), rig.database.Pool, instance, nil)
	if err != nil {
		t.Fatalf("register a process of this build: %v, want it admitted", err)
	}
	testcleanup.Add(t, func() { _ = registration.Deregister(context.Background()) })
	return registration
}

// fenceTick moves clk to the heartbeat's next tick, once the heartbeat has armed it, which starts
// one beat of the registration (processes' Registration.renew), and answers the tick's moment.
func fenceTick(t *testing.T, clk *clocktest.Fake, what string) time.Time {
	t.Helper()
	tick := clk.AwaitArmed(t, what+": the heartbeat's next tick", 1)[0]
	clk.Set(tick)
	return tick
}

// beatEnded reports whether the beat the tick at started has ended: the heartbeat arms its next
// tick once a beat ends, whatever the beat did.
func beatEnded(clk *clocktest.Fake, at time.Time) bool {
	return slices.ContainsFunc(clk.Armed(), func(deadline time.Time) bool { return deadline.After(at) })
}

// awaitBeatEnded waits for the beat the tick at started to end, and fails the test where the beat
// refused to count the registration's process as live again.
func awaitBeatEnded(t *testing.T, clk *clocktest.Fake, at time.Time, registration *processes.Registration, what string) {
	t.Helper()
	clk.AwaitArmedWhere(t, what+": the beat to end and arm the heartbeat's next tick", func(armed []time.Time) bool {
		return slices.ContainsFunc(armed, func(deadline time.Time) bool { return deadline.After(at) })
	})
	select {
	case refusal := <-registration.Lost():
		t.Fatalf("%s: the heartbeat refused to count the process as live again: %v", what, refusal)
	default:
	}
}

// requireCheckingProcess fails the test unless the process instance is live and has its row of
// server_process_fence_protocols at processes.FenceProtocol.
func (rig *fenceRig) requireCheckingProcess(t *testing.T, instance, what string) {
	t.Helper()
	ctx := context.Background()
	var marked bool
	if err := rig.database.Pool.QueryRow(ctx,
		`select exists (select from server_process_fence_protocols where instance = $1 and fence_protocol = $2)`,
		instance, processes.FenceProtocol).Scan(&marked); err != nil {
		t.Fatalf("%s: read process %s's fence row: %v", what, instance, err)
	}
	if !marked {
		t.Fatalf("%s: process %s has no row in server_process_fence_protocols at %d", what, instance, processes.FenceProtocol)
	}
	live, err := processes.Live(ctx, rig.database.Pool)
	if err != nil {
		t.Fatalf("%s: read the live processes: %v", what, err)
	}
	if !slices.ContainsFunc(live, func(p processes.Process) bool { return p.ID == instance }) {
		t.Fatalf("%s: process %s is not live: its re-admission failed (the heartbeat's log says why)", what, instance)
	}
}

// raiseCounts is each outcome's count of legionFenceRaisesMetric, by "<outcome>" (fenceSamples);
// an outcome no raise has reached is absent, which reads as 0.
func (rig *fenceRig) raiseCounts(t *testing.T) map[string]int64 {
	t.Helper()
	return fenceSamples(t, rig.registry, legionFenceRaisesMetric)
}

// requireRaisesCounted fails unless legionFenceRaisesMetric moved from before by moved, outcome by
// outcome: by one for each raise the raise rows judged, and by nothing for a keyed repeat,
// a caller an outer layer refused, or a read.
func (rig *fenceRig) requireRaisesCounted(t *testing.T, before, moved map[string]int64) {
	t.Helper()
	after := rig.raiseCounts(t)
	for outcome := range after {
		if !slices.Contains(fenceOutcomes, outcome) {
			t.Errorf("%s counts an outcome %q, which is none of %v", legionFenceRaisesMetric, outcome, fenceOutcomes)
		}
	}
	for _, outcome := range fenceOutcomes {
		if got := after[outcome] - before[outcome]; got != moved[outcome] {
			t.Errorf("%s{outcome=%q} moved by %d, want %d", legionFenceRaisesMetric, outcome, got, moved[outcome])
		}
	}
}

// requireFenceAnswer fails unless response is 200 with project's fence at epoch, and answers it.
func requireFenceAnswer(t *testing.T, what string, response *httptest.ResponseRecorder, project string, epoch int64) legionFenceAnswer {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s answered %d %s, want 200 with %s's fence at epoch %d", what, response.Code, response.Body.String(), project, epoch)
	}
	answer := decodeBody[legionFenceAnswer](t, response)
	if answer.Project != project || answer.Epoch != epoch {
		t.Fatalf("%s answered %s, want %s's fence at epoch %d", what, response.Body.String(), project, epoch)
	}
	return answer
}

// requireSameFence fails unless answer is fence, its time and its raiser included.
func requireSameFence(t *testing.T, what string, answer legionFenceAnswer, fence legion.Fence) {
	t.Helper()
	sameTime := (answer.RaisedAt == nil) == (fence.RaisedAt == nil) && (answer.RaisedAt == nil || answer.RaisedAt.Equal(*fence.RaisedAt))
	sameBy := (answer.RaisedBy == nil) == (fence.RaisedBy == nil) && (answer.RaisedBy == nil || *answer.RaisedBy == *fence.RaisedBy)
	if answer.Project != fence.Project || answer.Epoch != fence.Epoch || !sameTime || !sameBy {
		t.Fatalf("%s: the fence is %+v, want %s", what, answer, describeFence(fence))
	}
}

// describeFence is fence as a failure names it.
func describeFence(fence legion.Fence) string {
	at, by := "null", "null"
	if fence.RaisedAt != nil {
		at = fence.RaisedAt.Format(time.RFC3339Nano)
	}
	if fence.RaisedBy != nil {
		by = *fence.RaisedBy
	}
	return fmt.Sprintf("%s at epoch %d, raised at %s by %s", fence.Project, fence.Epoch, at, by)
}

// requireFenceRefusal fails unless response is status with code, its Retry-After retryAfter
// (empty for none), and answers its message.
func requireFenceRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, status int, code, retryAfter string) string {
	t.Helper()
	refusal := decodeBody[refusalAnswer](t, response)
	if response.Code != status || refusal.Code != code {
		t.Fatalf("%s answered %d %s, want %d %s", what, response.Code, response.Body.String(), status, code)
	}
	if got := response.Header().Get("Retry-After"); got != retryAfter {
		t.Fatalf("%s answered Retry-After %q, want %q", what, got, retryAfter)
	}
	return refusal.Error
}

// awaitFenceLockWait waits until backend pid, the one connection the call what names runs on
// (oneConnectionServer's, or a connection the test acquired), waits for one of the fence's
// advisory locks, the one whose first key is namespace (legion.FenceGateNamespace, a project's
// gate, or legion.FenceActivationNamespace, the activation lock): a backend pg_blocking_pids names
// for pid holds that lock, granted, in the test's own database. It is for a lock the server under
// test holds at one of its barriers, of which the test holds no transaction to watch the call
// through (storetest.WaitForQueuedBehind). answered is where the call's answer arrives, which
// fails the test when it comes first, since that call never waited.
func awaitFenceLockWait[T any](t *testing.T, database *store.Store, pid uint32, namespace int32, what string, answered <-chan T) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s (backend %d) to wait for the fence's lock (the backends that block it last read)", what, pid), func() (string, bool) {
		select {
		case answer := <-answered:
			t.Fatalf("%s answered %v and never waited for the fence's lock (backend %d)", what, describeAnswer(answer), pid)
		default:
		}
		var behind bool
		var blockers []int32
		if err := database.Pool.QueryRow(context.Background(), `
			with blocking as (select pg_blocking_pids($1) as pids)
			select exists (
				select from pg_locks held
				where held.pid = any(blocking.pids) and held.granted and held.locktype = 'advisory'
					and held.database = (select oid from pg_database where datname = current_database())
					and held.classid = $2::integer::oid and held.objsubid = 2
			), blocking.pids
			from blocking`, pid, namespace).Scan(&behind, &blockers); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("backend %d blocked by backends %v", pid, blockers), behind
	})
}

// describeAnswer is a call's answer as a failure names it: an HTTP answer's status and body.
func describeAnswer(answer any) string {
	if response, ok := answer.(*httptest.ResponseRecorder); ok {
		return fmt.Sprintf("%d %s", response.Code, response.Body.String())
	}
	return fmt.Sprint(answer)
}

// requireSQLState fails unless err is a refusal of Postgres with SQLSTATE state, and answers that
// refusal's message.
func requireSQLState(t *testing.T, what string, err error, state string) string {
	t.Helper()
	var refusal *pgconn.PgError
	if !errors.As(err, &refusal) || refusal.Code != state {
		t.Fatalf("%s: %v, want SQLSTATE %s", what, err, state)
	}
	return refusal.Message
}

// ageHeartbeat sets the heartbeat of instance's row of server_processes back by age, as the
// processes package's own tests lapse a row.
func (rig *fenceRig) ageHeartbeat(t *testing.T, instance string, age time.Duration) {
	t.Helper()
	tag, err := rig.database.Pool.Exec(context.Background(),
		`update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1`, instance, age.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age process %s's heartbeat by %v: %v (%d rows)", instance, age, err, tag.RowsAffected())
	}
}

// TestOnlyTheProjectsDaemonRaisesItsFence: with FENCEA's fence at 2, raised by its
// daemon at /api/v2 under a key, each of these callers is refused 403 FENCE_WRITER at both
// versions and the fence stays as it was: a person at a browser, the session of FENCEB's daemon,
// and FENCEA's daemon's session on a token that holds no legion-status. The daemon's own login
// (requestKeyLogin: its token's person) on a credential that does not prove its session, a browser
// and a token of another session, sending the key of the daemon's raise at /api/v2, is refused 403
// FENCE_WRITER too, not answered that raise's 200, which the daemon's own repeat of the key is
// answered. A caller an outer layer refuses gets that layer's code and counts no raise: FENCEB's
// daemon at a private project it does not name 403 PROJECT_SCOPE, and a read-only token 403
// READ_ONLY_TOKEN.
func TestOnlyTheProjectsDaemonRaisesItsFence(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	const raiseKey = "the-daemons-raise-to-2"
	first := requireFenceAnswer(t, "the daemon's raise to 2",
		rig.serve(rig.raiseRequest(t, "v2", fenceTestProject, fenceDaemonTokenOf(fenceTestProject), 2, raiseKey)), fenceTestProject, 2)
	stood := rig.fence(t, fenceTestProject)
	requireSameFence(t, "the daemon's raise to 2", first, stood)

	const unscopedToken, otherSessionToken, readOnly = "a-daemon-token-without-legion-status", "a-token-of-another-session", "a-read-only-token"
	unscoped := fenceDaemonToken(rig.caller.jkt, fenceTestProject)
	unscoped.Scope = "dispatch.write"
	rig.broker.Says(unscopedToken, unscoped)
	// The daemon's person, the login its keys are stored under, on a token of a session of its own.
	otherSession := liveNamedToken(rig.caller.jkt)
	otherSession.Projects = []string{fenceTestProject}
	rig.broker.Says(otherSessionToken, otherSession)
	rig.broker.Says(readOnly, readOnlyToken(rig.caller.jkt))
	rig.createProject(t, fencePrivateProject)
	rig.makePrivate(t, fencePrivateProject)

	before := rig.raiseCounts(t)
	refused := int64(0)
	for _, version := range fenceVersions {
		for _, caller := range []struct {
			name    string
			request *http.Request
		}{
			{"a person at a browser", personRaise(t, version, fenceTestProject, 3, brokerTestPerson)},
			{"the session of FENCEB's daemon", rig.raiseRequest(t, version, fenceTestProject, fenceDaemonTokenOf(fenceOtherProject), 3, "")},
			{"FENCEA's daemon's session on a token without legion-status", rig.raiseRequest(t, version, fenceTestProject, unscopedToken, 3, "")},
		} {
			requireFenceRefusal(t, version+": "+caller.name, rig.serve(caller.request), http.StatusForbidden, apicode.FenceWriter.Name(), "")
			refused++
		}
	}

	keyed := personRaise(t, "v2", fenceTestProject, 2, brokerTestPerson)
	keyed.Header.Set(contracts.IdempotencyKeyHeader, raiseKey)
	for _, caller := range []struct {
		name    string
		request *http.Request
	}{
		{"the daemon's person at a browser", keyed},
		{"a token of the daemon's person and another session", rig.raiseRequest(t, "v2", fenceTestProject, otherSessionToken, 2, raiseKey)},
	} {
		response := rig.serve(caller.request)
		requireFenceRefusal(t, caller.name+", under the key of the daemon's raise", response, http.StatusForbidden, apicode.FenceWriter.Name(), "")
		if replayed(response) {
			t.Errorf("%s was answered a replay under the key of the daemon's raise: %s", caller.name, response.Body.String())
		}
		refused++
	}
	// The control: the key holds the daemon's answer, which its own repeat is given.
	repeat := rig.serve(rig.raiseRequest(t, "v2", fenceTestProject, fenceDaemonTokenOf(fenceTestProject), 2, raiseKey))
	requireSameFence(t, "the daemon's repeat of its raise", requireFenceAnswer(t, "the daemon's repeat of its raise", repeat, fenceTestProject, 2), stood)
	if !replayed(repeat) {
		t.Errorf("the daemon's repeat of its raise under %s was not answered as a replay", raiseKey)
	}

	for _, version := range fenceVersions {
		for _, outer := range []struct {
			name, code string
			request    *http.Request
		}{
			{"FENCEB's daemon raising a private project it does not name", apicode.ProjectScope.Name(),
				rig.raiseRequest(t, version, fencePrivateProject, fenceDaemonTokenOf(fenceOtherProject), 1, "")},
			{"a read-only token", contracts.DispatchReadOnlyToken, rig.raiseRequest(t, version, fenceTestProject, readOnly, 3, "")},
		} {
			response := rig.serve(outer.request)
			if code := decodeBody[refusalAnswer](t, response).Code; response.Code != http.StatusForbidden || code != outer.code {
				t.Errorf("%s: %s answered %d %s, want its outer layer's 403 %s", version, outer.name, response.Code, response.Body.String(), outer.code)
			}
		}
	}
	requireSameFence(t, "FENCEA's fence after the refused raises", answerLegionFence(rig.fence(t, fenceTestProject)), stood)
	if private := rig.fence(t, fencePrivateProject); private.Epoch != 0 {
		t.Errorf("the refused raise of %s left its fence %s, want 0", fencePrivateProject, describeFence(private))
	}
	rig.requireRaisesCounted(t, before, map[string]int64{"refused": refused})
}

// TestARaiseInputIsAWholeNumber: an epoch of 0, -1, 1.5 or "x" is 400 FENCE_INPUT
// at both versions and leaves the fence at 0; at /api/v2, under an Idempotency-Key, it stores no
// request_keys row, since the body's check runs before the keyed layer. The control: a raise to 1
// under a key of its own is taken and its key's row stored.
func TestARaiseInputIsAWholeNumber(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	before := rig.raiseCounts(t)
	inputs := []struct {
		name  string
		epoch any
	}{{"0", 0}, {"-1", -1}, {"1.5", 1.5}, {`"x"`, "x"}}
	for _, version := range fenceVersions {
		for index, input := range inputs {
			key := ""
			if version == "v2" {
				key = "an-epoch-that-is-no-whole-number-" + strconv.Itoa(index)
			}
			response := rig.serve(rig.raiseRequest(t, version, fenceTestProject, fenceDaemonTokenOf(fenceTestProject), input.epoch, key))
			requireFenceRefusal(t, version+": a raise to "+input.name, response, http.StatusBadRequest, apicode.FenceInput.Name(), "")
		}
	}
	keyRows := func(pattern string) int {
		t.Helper()
		var rows int
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select count(*) from request_keys where idempotency_key like $1`, pattern).Scan(&rows); err != nil {
			t.Fatalf("count the request_keys rows of %s: %v", pattern, err)
		}
		return rows
	}
	if rows := keyRows("an-epoch-that-is-no-whole-number-%"); rows != 0 {
		t.Errorf("the refused raises at /api/v2 stored %d request_keys rows, want none", rows)
	}
	if fence := rig.fence(t, fenceTestProject); fence.Epoch != 0 || fence.RaisedAt != nil {
		t.Errorf("the refused raises left the fence %s, want 0 with no raise", describeFence(fence))
	}
	requireFenceAnswer(t, "a raise to 1 under a key",
		rig.serve(rig.raiseRequest(t, "v2", fenceTestProject, fenceDaemonTokenOf(fenceTestProject), 1, "a-whole-epoch")), fenceTestProject, 1)
	if rows := keyRows("a-whole-epoch"); rows != 1 {
		t.Errorf("the raise to 1 under a key stored %d request_keys rows, want its one", rows)
	}
	rig.requireRaisesCounted(t, before, map[string]int64{"input": 2 * int64(len(inputs)), "raised": 1})
}

// TestARaiseAtOrBelowTheFenceAnswersAtOnce: a raise to the fence's own epoch and
// one below it each answer 200 with the fence as it stands, change nothing and count unchanged, at
// both versions, in two states. First while an epoch-2 transaction of FENCEA's daemon holds the
// gate, held at afterFenceGate: each raise answers while that transaction still holds it, so it
// never waited for the gate, where it would have waited until the transaction ended or answered
// 503 FENCE_BUSY at its bound. Then with the fence row seeded directly beside a server_processes row
// of a build that does not check the fence (it registered no fence protocol), which would answer a
// raise above the fence 503 FENCE_NOT_CHECKED: the process row is seeded first, since the fence's
// trigger refuses such a row once any fence row exists, and the fence row after it.
func TestARaiseAtOrBelowTheFenceAnswersAtOnce(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	requireFenceAnswer(t, "the raise to 2", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
	stood := rig.fence(t, fenceTestProject)
	before := rig.raiseCounts(t)
	atOrBelow := func(state string, fence legion.Fence) {
		t.Helper()
		for _, version := range fenceVersions {
			for _, epoch := range []int64{fence.Epoch, fence.Epoch - 1} {
				what := fmt.Sprintf("%s: %s, a raise to %d", version, state, epoch)
				answer := requireFenceAnswer(t, what, testwait.Receive(t, what, rig.sent(rig.raiseBy(t, version, fenceTestProject, epoch))), fenceTestProject, fence.Epoch)
				requireSameFence(t, what, answer, fence)
				requireSameFence(t, what+", the stored fence", answerLegionFence(rig.fence(t, fenceTestProject)), fence)
			}
		}
	}

	reached, release := rig.step.arm(t)
	write := rig.sent(rig.publishRequest(t, fenceTestProject, 2, "ses-held-at-the-gate", ""))
	testwait.Receive(t, "the epoch-2 write's transaction to hold the gate", reached)
	atOrBelow("while an epoch-2 transaction holds the gate", stood)
	select {
	case response := <-write:
		t.Fatalf("the epoch-2 write answered %d %s while its transaction was held at the gate", response.Code, response.Body.String())
	default:
	}
	release()
	if response := testwait.Receive(t, "the epoch-2 write", write); response.Code != http.StatusOK {
		t.Fatalf("the epoch-2 write answered %d %s, want 200 once released", response.Code, response.Body.String())
	}

	seedExec(t, rig.database, "no fence, for the process row's insert", `delete from legion_fences`)
	seedExec(t, rig.database, "a process of a build that does not check the fence", earlierBuildAdmit, uuid.NewString())
	seedExec(t, rig.database, "FENCEA's fence at 2 beside it",
		`insert into legion_fences (project_key, epoch, raised_by) values ($1, 2, $2)`, fenceTestProject, fenceTestDaemon)
	if rows := rig.earlierFenceBuilds(t); rows != 1 {
		t.Fatalf("server_processes holds %d rows that registered no fence protocol, want the one seeded", rows)
	}
	atOrBelow("beside a process that registered no fence protocol", rig.fence(t, fenceTestProject))
	rig.requireRaisesCounted(t, before, map[string]int64{"unchanged": 8})
}

// TestARaiseWaitsForATransactionThatHoldsTheGate checks both commit and rollback at both versions.
// First, a transaction of FENCEA's daemon's write at the fence's epoch, held at afterFenceGate once
// its step holds the gate shared, makes a raise to the next epoch wait on the gate (the raise's
// backend waits for the gate behind the held transaction, and the raise has not answered);
// once released, the transaction commits, and only then does the raise answer 200 at the new epoch:
// the write's tester is stored when the raise answers, and the raise's raised_at, by the database's
// clock, is after the release, since the raise writes it under the gate. Second, the same, with the held transaction
// rolled back after its step by a fault the rig injects: while it is held, a repeat's take-over of
// its Idempotency-Key is written as the keyed layer writes one (request_keys' attempt moved on, its
// lease renewed), so the commit mark, which the transaction takes after the fence's step, finds the
// key no longer its own and rolls the transaction back before its COMMIT (errRequestKeyTakenOver,
// 409 KEY_IN_FLIGHT). The raise answers once that rollback is done, and nothing of the write is
// stored. The negative control: with the raise's gate taken out of legion.RaiseFence, the raise
// answers while the transaction holds the gate, and the wait for its lock wait fails.
func TestARaiseWaitsForATransactionThatHoldsTheGate(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	epoch := int64(1)
	requireFenceAnswer(t, "the raise to 1", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, epoch)), fenceTestProject, epoch)
	before := rig.raiseCounts(t)
	// held sends the daemon's write at the fence's epoch under key, holds its transaction at the
	// gate, and sends the raise to the next epoch at version through a server of one connection of
	// its own (oneConnectionServer), whose backend it waits to see waiting for the gate. It answers
	// the write's and the raise's answers, and the hold's release.
	held := func(version, session, key string) (write, raise <-chan *httptest.ResponseRecorder, release func()) {
		t.Helper()
		raiseServer, raisePID := rig.oneConnectionServer(t)
		reached, release := rig.step.arm(t)
		write = rig.sent(rig.publishRequest(t, fenceTestProject, epoch, session, key))
		testwait.Receive(t, fmt.Sprintf("%s: the epoch-%d write's transaction to hold the gate", version, epoch), reached)
		raise = sentThrough(raiseServer, rig.raiseBy(t, version, fenceTestProject, epoch+1))
		awaitFenceLockWait(t, rig.database, raisePID, legion.FenceGateNamespace,
			fmt.Sprintf("%s: the raise to %d while the epoch-%d transaction holds the gate", version, epoch+1, epoch), raise)
		if fence := rig.fence(t, fenceTestProject); fence.Epoch != epoch {
			t.Fatalf("%s: the waiting raise left the fence %s, want it at %d until the transaction ends", version, describeFence(fence), epoch)
		}
		return write, raise, release
	}
	committed := ""
	for _, version := range fenceVersions {
		session := "ses-committed-" + version
		write, raise, release := held(version, session, "")
		var released time.Time
		if err := rig.database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&released); err != nil {
			t.Fatalf("%s: read the database's clock before the release: %v", version, err)
		}
		release()
		answer := requireFenceAnswer(t, version+": the raise once the transaction ends", testwait.Receive(t, version+": the raise", raise), fenceTestProject, epoch+1)
		if answer.RaisedAt == nil || !answer.RaisedAt.After(released) {
			t.Fatalf("%s: the raise to %d answered raised_at %v, want a time after the held transaction's release at %v: the raise's write comes after its wait for the gate", version, epoch+1, answer.RaisedAt, released)
		}
		if got := rig.tester(t, fenceTestProject); got != session {
			t.Fatalf("%s: when the raise to %d answered, the tester stored was %q, want %q: the held transaction had not committed", version, epoch+1, got, session)
		}
		if response := testwait.Receive(t, version+": the held write", write); response.Code != http.StatusOK {
			t.Fatalf("%s: the held write answered %d %s, want 200: its transaction passed its step before the raise", version, response.Code, response.Body.String())
		}
		committed = session
		epoch++

		key := "a-write-rolled-back-at-the-gate-" + version
		write, raise, release = held(version, "ses-rolled-back-"+version, key)
		tag, err := rig.database.Pool.Exec(context.Background(), `
			update request_keys set attempt = attempt + 1, leased_at = now()
			where idempotency_key = $1 and status is null`, key)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s: take the held write's key over: %v (%d rows)", version, err, tag.RowsAffected())
		}
		release()
		requireFenceAnswer(t, version+": the raise once the transaction rolls back", testwait.Receive(t, version+": the raise", raise), fenceTestProject, epoch+1)
		if got := rig.tester(t, fenceTestProject); got != committed {
			t.Fatalf("%s: the rolled-back write left the tester %q, want %q as before it", version, got, committed)
		}
		rolledBack := testwait.Receive(t, version+": the rolled-back write", write)
		if code := decodeBody[refusalAnswer](t, rolledBack).Code; rolledBack.Code != http.StatusConflict || code != apicode.KeyInFlight.Name() {
			t.Fatalf("%s: the write whose key was taken over answered %d %s, want 409 %s", version, rolledBack.Code, rolledBack.Body.String(), apicode.KeyInFlight.Name())
		}
		epoch++
	}
	rig.requireRaisesCounted(t, before, map[string]int64{"raised": 4})
}

// TestARaiseGivesUpAfterFiveSeconds: an epoch-2 transaction of FENCEA's daemon
// held at afterFenceGate past the raise's bound makes a raise to 3 wait on the gate and then answer
// 503 FENCE_BUSY with Retry-After: 1, no sooner than 5 s and sooner than 6.5 s after it was sent, at
// both versions; the fence stays at 2, and the held write commits once released.
//
//nolint:paralleltest // it holds the raise's FENCE_BUSY to between 5 s and 6.5 s after its send, a wall-clock bound the parallel tests' load could make it miss.
func TestARaiseGivesUpAfterFiveSeconds(t *testing.T) {
	rig := newFenceRig(t)
	requireFenceAnswer(t, "the raise to 2", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
	stood := rig.fence(t, fenceTestProject)
	before := rig.raiseCounts(t)
	for _, version := range fenceVersions {
		raiseServer, raisePID := rig.oneConnectionServer(t)
		reached, release := rig.step.arm(t)
		write := rig.sent(rig.publishRequest(t, fenceTestProject, 2, "ses-held-past-the-bound-"+version, ""))
		testwait.Receive(t, version+": the epoch-2 write's transaction to hold the gate", reached)
		sent := time.Now()
		raise := sentThrough(raiseServer, rig.raiseBy(t, version, fenceTestProject, 3))
		awaitFenceLockWait(t, rig.database, raisePID, legion.FenceGateNamespace, version+": the raise to 3 while the epoch-2 transaction holds the gate", raise)
		busy := testwait.Receive(t, version+": the raise to 3", raise)
		waited := time.Since(sent)
		requireFenceRefusal(t, version+": the raise to 3 past its bound", busy, http.StatusServiceUnavailable, contracts.FenceBusyCode, "1")
		// 5 s is the raise's lock wait; the 1.5 s above it is the request's own path around that wait.
		if waited < 5*time.Second || waited >= 6500*time.Millisecond {
			t.Errorf("%s: the raise answered FENCE_BUSY %v after it was sent, want no sooner than 5 s, its lock wait's bound, and sooner than 6.5 s", version, waited)
		}
		requireSameFence(t, version+": the fence after FENCE_BUSY", answerLegionFence(rig.fence(t, fenceTestProject)), stood)
		release()
		if response := testwait.Receive(t, version+": the held write", write); response.Code != http.StatusOK {
			t.Fatalf("%s: the held write answered %d %s, want 200 once released", version, response.Code, response.Body.String())
		}
	}
	rig.requireRaisesCounted(t, before, map[string]int64{"busy": 2})
}

// TestARaiseWaitsForEveryProcessToCheckTheFence: while server_processes holds a
// row of a build that does not check the fence (it registered no fence protocol), live, lapsed past
// the live window, and silent past the prune age but not yet pruned, a raise to a higher epoch
// answers 503 FENCE_NOT_CHECKED with Retry-After: 30, naming the process's instance and build, at
// both versions, and the fence stays at 0. Once the row is deleted, a raise is taken at each version.
func TestARaiseWaitsForEveryProcessToCheckTheFence(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	instance := uuid.NewString()
	seedExec(t, rig.database, "a process of a build that does not check the fence", earlierBuildAdmit, instance)
	before := rig.raiseCounts(t)
	for _, state := range []struct {
		name string
		age  time.Duration
	}{
		{"a live process", 0},
		{"a process lapsed past the live window", processes.LiveWindow + time.Minute},
		{"a process silent past the prune age, not yet pruned", processes.PruneAge + time.Minute},
	} {
		rig.ageHeartbeat(t, instance, state.age)
		for _, version := range fenceVersions {
			what := version + ": a raise to 1 beside " + state.name + " that registered no fence protocol"
			message := requireFenceRefusal(t, what, rig.serve(rig.raiseBy(t, version, fenceTestProject, 1)),
				http.StatusServiceUnavailable, contracts.FenceNotCheckedCode, "30")
			if !strings.Contains(message, instance) || !strings.Contains(message, "commit c0") {
				t.Errorf("%s: the refusal %q names neither the process %s nor its build, commit c0", what, message, instance)
			}
			if fence := rig.fence(t, fenceTestProject); fence.Epoch != 0 || fence.RaisedAt != nil {
				t.Fatalf("%s: the refused raise left the fence %s, want 0", what, describeFence(fence))
			}
		}
	}
	seedExec(t, rig.database, "the earlier build's row deleted", `delete from server_processes where instance = $1`, instance)
	for index, version := range fenceVersions {
		epoch := int64(index + 1)
		requireFenceAnswer(t, fmt.Sprintf("%s: the raise to %d once the row is gone", version, epoch),
			rig.serve(rig.raiseBy(t, version, fenceTestProject, epoch)), fenceTestProject, epoch)
	}
	rig.requireRaisesCounted(t, before, map[string]int64{"not_checked": 6, "raised": 2})
}

// TestNoEarlierBuildRegistersOnceAFenceStands holds the fence's trigger on server_processes
// (legion_fence_activation, migration 20261208055908), which judges the row of a build that does not
// check the fence (it registered no fence protocol) as that build registers it (earlierBuildAdmit).
//
// With no fence, such a registration at REPEATABLE READ is refused LF001 whatever the fences, and
// at READ COMMITTED it is admitted. With FENCEA's fence at 1, a new process's registration is
// refused LF002, its message naming the fence, and so are the re-admission of the pruned instance
// and that of a lapsed row still in the registry through the same insert … on conflict do update;
// the lapsed row is left as it was. This build's registration beside the fence, which writes its
// row of server_process_fence_protocols first in its transaction, is admitted.
//
// Next, concurrent registration and raise in both orders, at both versions, each from a fence of 0.
// The registration first: its transaction, open after its insert, holds the activation lock
// exclusively, so the raise to 1, which takes it shared, queues behind it, and once the
// registration commits it answers 503
// FENCE_NOT_CHECKED naming the process. The raise first: held at afterRaiseGate, past the
// activation lock it holds shared until it commits, it makes the registration's trigger wait for
// that lock; released, the raise answers 200 at 1 and the registration is refused LF002. Never both
// commit: after each order no row at 0 stands beside a fence above 0.
func TestNoEarlierBuildRegistersOnceAFenceStands(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	ctx := context.Background()
	before := rig.raiseCounts(t)

	repeatable, err := rig.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin a repeatable read transaction: %v", err)
	}
	_, err = repeatable.Exec(ctx, earlierBuildAdmit, uuid.NewString())
	requireSQLState(t, "a registration with no fence protocol at REPEATABLE READ, with no fence", err, legion.SQLStateActivationIsolation)
	_ = repeatable.Rollback(ctx)
	pruned := uuid.NewString()
	if _, err := rig.database.Pool.Exec(ctx, earlierBuildAdmit, pruned); err != nil {
		t.Fatalf("a registration with no fence protocol at READ COMMITTED, with no fence: %v, want it admitted", err)
	}
	seedExec(t, rig.database, "the earlier build's row pruned", `delete from server_processes where instance = $1`, pruned)

	requireFenceAnswer(t, "the raise to 1", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 1)), fenceTestProject, 1)
	_, err = rig.database.Pool.Exec(ctx, earlierBuildAdmit, uuid.NewString())
	if message := requireSQLState(t, "a new registration with no fence protocol beside a fence", err, legion.SQLStateActivationBesideAFence); !strings.Contains(message, fenceTestProject) {
		t.Errorf("the refusal %q does not name the fence of %s", message, fenceTestProject)
	}
	_, err = rig.database.Pool.Exec(ctx, earlierBuildAdmit, pruned)
	requireSQLState(t, "the re-admission of a pruned instance with no fence protocol beside a fence", err, legion.SQLStateActivationBesideAFence)

	// A lapsed row of the earlier build still in the registry, seeded with the fence beside it.
	stood := rig.fence(t, fenceTestProject)
	lapsed := uuid.NewString()
	seedExec(t, rig.database, "no fence, for the lapsed row's insert", `delete from legion_fences`)
	seedExec(t, rig.database, "a row of the earlier build", earlierBuildAdmit, lapsed)
	rig.ageHeartbeat(t, lapsed, processes.LiveWindow+time.Minute)
	seedExec(t, rig.database, "FENCEA's fence again beside it",
		`insert into legion_fences (project_key, epoch, raised_at, raised_by) values ($1, $2, $3, $4)`,
		fenceTestProject, stood.Epoch, *stood.RaisedAt, *stood.RaisedBy)
	var heartbeat time.Time
	if err := rig.database.Pool.QueryRow(ctx, `select heartbeat_at from server_processes where instance = $1`, lapsed).Scan(&heartbeat); err != nil {
		t.Fatalf("read the lapsed row's heartbeat: %v", err)
	}
	_, err = rig.database.Pool.Exec(ctx, earlierBuildAdmit, lapsed)
	requireSQLState(t, "the re-admission of a lapsed row with no fence protocol beside a fence", err, legion.SQLStateActivationBesideAFence)
	var after time.Time
	if err := rig.database.Pool.QueryRow(ctx, `select heartbeat_at from server_processes where instance = $1`, lapsed).Scan(&after); err != nil || !after.Equal(heartbeat) {
		t.Errorf("the refused re-admission left the lapsed row's heartbeat %v (%v), want it as it was, %v", after, err, heartbeat)
	}
	seedExec(t, rig.database, "the lapsed row pruned", `delete from server_processes where instance = $1`, lapsed)
	checking := uuid.NewString()
	thisBuild, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin this build's registration: %v", err)
	}
	if _, err := thisBuild.Exec(ctx, `insert into server_process_fence_protocols (instance, fence_protocol) values ($1, $2)`,
		checking, processes.FenceProtocol); err != nil {
		_ = thisBuild.Rollback(ctx)
		t.Fatalf("this build's fence registration beside a fence: %v", err)
	}
	if _, err := thisBuild.Exec(ctx, `
		insert into server_processes (instance, commit, owner_lock_protocol, legion_state_intake)
		values ($1, 'c1', 1, 1)`, checking); err != nil {
		_ = thisBuild.Rollback(ctx)
		t.Fatalf("this build's registration beside a fence: %v, want it admitted", err)
	}
	if err := thisBuild.Commit(ctx); err != nil {
		t.Fatalf("commit this build's registration: %v", err)
	}
	seedExec(t, rig.database, "this build's row deregistered", `delete from server_processes where instance = $1`, checking)
	seedExec(t, rig.database, "this build's fence registration deregistered", `delete from server_process_fence_protocols where instance = $1`, checking)

	for _, version := range fenceVersions {
		seedExec(t, rig.database, version+": a fence of 0", `delete from legion_fences`)
		raiseServer, raisePID := rig.oneConnectionServer(t)
		registration, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: begin the registration: %v", version, err)
		}
		first := uuid.NewString()
		if _, err := registration.Exec(ctx, earlierBuildAdmit, first); err != nil {
			_ = registration.Rollback(ctx)
			t.Fatalf("%s: the registration with no fence protocol and no fence: %v, want it admitted", version, err)
		}
		raise := sentThrough(raiseServer, rig.raiseBy(t, version, fenceTestProject, 1))
		if answer, early := storetest.WaitForQueuedBehind(t, registration, raisePID, raise); early {
			_ = registration.Rollback(ctx)
			t.Fatalf("%s: the raise to 1 answered %s before it queued behind the registration's activation lock (backend %d)",
				version, describeAnswer(answer), raisePID)
		}
		if err := registration.Commit(ctx); err != nil {
			t.Fatalf("%s: commit the registration: %v", version, err)
		}
		message := requireFenceRefusal(t, version+": the raise behind the registration", testwait.Receive(t, version+": the raise", raise),
			http.StatusServiceUnavailable, contracts.FenceNotCheckedCode, "30")
		if !strings.Contains(message, first) {
			t.Errorf("%s: the refusal %q does not name the registered process %s", version, message, first)
		}
		if fence := rig.fence(t, fenceTestProject); fence.Epoch != 0 {
			t.Fatalf("%s: the raise behind the registration left the fence %s, want 0", version, describeFence(fence))
		}
		seedExec(t, rig.database, version+": the registered row deregistered", `delete from server_processes where instance = $1`, first)

		reached, release := rig.raise.arm(t)
		raise = rig.sent(rig.raiseBy(t, version, fenceTestProject, 1))
		testwait.Receive(t, version+": the raise to 1 to hold the gate", reached)
		conn, err := rig.database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("%s: acquire the registration's connection: %v", version, err)
		}
		registrationPID := conn.Conn().PgConn().PID()
		registered := make(chan error, 1)
		go func() {
			defer conn.Release()
			_, err := conn.Exec(ctx, earlierBuildAdmit, uuid.NewString())
			registered <- err
		}()
		awaitFenceLockWait(t, rig.database, registrationPID, legion.FenceActivationNamespace,
			version+": the registration behind the raise's activation lock", registered)
		release()
		requireFenceAnswer(t, version+": the raise ahead of the registration", testwait.Receive(t, version+": the raise", raise), fenceTestProject, 1)
		requireSQLState(t, version+": the registration behind the raise", testwait.Receive(t, version+": the registration", registered),
			legion.SQLStateActivationBesideAFence)
		if rows := rig.earlierFenceBuilds(t); rows != 0 {
			t.Fatalf("%s: %d rows that registered no fence protocol stand beside the fence at 1: both committed", version, rows)
		}
	}
	rig.requireRaisesCounted(t, before, map[string]int64{"raised": 3, "not_checked": 2})
}

// TestACheckingBuildReadmissionSurvivesConcurrentPrune: a process of this build
// (processes.Register) whose heartbeat is older than processes.PruneAge is re-admitted by its
// heartbeat (processes' renew, started by a tick of the registration's fake clock) while the
// registry's prune (processes.Prune) deletes it, in both orders, each held at a barrier.
// Admission first: the admission is held once it has written its fence row and before it upserts
// its server_processes row (processes.Instance.AfterFenceRow), the prune then waits on the row lock
// the admission took first, and, released, the admission commits and the prune reads the heartbeat
// it stamped and prunes nothing. Prune first: the prune's transaction, held after it deleted the
// row and its fence row and before its commit, makes the admission wait on that row; once the prune
// commits, the admission writes the fence row and the row again. After each order neither failed (a
// deadlock, 40P01, among the failures), the process is live with its fence row at 1, no
// server_processes row is without one, and a raise to a higher epoch answers 200 at each version.
//
// Negative control: processes' admit without its row lock (its `select 1 … for update`):
// admission first, the prune deletes the row and its fence row while the admission is held, since
// the fence row's on conflict do nothing locks nothing, and the admission writes the
// server_processes row again with no fence row: the test fails naming that process.
func TestACheckingBuildReadmissionSurvivesConcurrentPrune(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	rig.beatPIDs = make(chan uint32, 1)
	ctx := context.Background()
	clk := clocktest.New(time.Now())
	admission := &fenceBarrier{}
	registration := rig.checkingRegistration(t, clk, admission)
	epoch := int64(0)
	survived := func(what string) {
		t.Helper()
		rig.requireCheckingProcess(t, registration.ID, what)
		if rows := rig.earlierFenceBuilds(t); rows != 0 {
			t.Fatalf("%s: %d server_processes rows have no fence row at %d, want none", what, rows, processes.FenceProtocol)
		}
		for _, version := range fenceVersions {
			epoch++
			requireFenceAnswer(t, fmt.Sprintf("%s: %s: the raise to %d", what, version, epoch),
				rig.serve(rig.raiseBy(t, version, fenceTestProject, epoch)), fenceTestProject, epoch)
		}
	}
	type pruneAnswer struct {
		pruned int64
		err    error
	}

	// Admission first.
	rig.ageHeartbeat(t, registration.ID, processes.PruneAge+time.Second)
	reached, release := admission.arm(t)
	at := fenceTick(t, clk, "admission first")
	beatPID := testwait.Receive(t, "admission first: the beat's backend process id", rig.beatPIDs)
	testwait.Receive(t, "admission first: the re-admission to write its fence row and wait at the barrier", reached)
	conn, err := rig.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("admission first: acquire the prune's connection: %v", err)
	}
	prunePID := conn.Conn().PgConn().PID()
	pruned := make(chan pruneAnswer, 1)
	go func() {
		defer conn.Release()
		count, err := processes.Prune(ctx, conn)
		pruned <- pruneAnswer{count, err}
	}()
	var answer pruneAnswer
	waited := testwait.Until(t, "admission first: the prune to wait on the beat's backend or to answer", func() (bool, bool) {
		select {
		case answer = <-pruned:
			return false, true
		default:
		}
		var blocked bool
		if err := rig.database.Pool.QueryRow(ctx, `select $2::integer = any(pg_blocking_pids($1))`,
			prunePID, beatPID).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
	if !waited {
		t.Errorf("admission first: the prune answered %d rows pruned, %v before it waited on process %s's beat (backend %d); want it queued on that beat before release",
			answer.pruned, answer.err, registration.ID, beatPID)
	}
	release()
	awaitBeatEnded(t, clk, at, registration, "admission first")
	if waited {
		answer = testwait.Receive(t, "admission first: the prune", pruned)
	}
	if answer.err != nil || answer.pruned != 0 {
		t.Errorf("admission first: the prune answered %d rows pruned, %v; want 0 and no error: the re-admission stamped the heartbeat before the prune read the row",
			answer.pruned, answer.err)
	}
	survived("admission first")

	// Prune first.
	rig.ageHeartbeat(t, registration.ID, processes.PruneAge+time.Second)
	pruning, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("prune first: begin the prune: %v", err)
	}
	defer func() { _ = pruning.Rollback(context.Background()) }()
	if count, err := processes.Prune(ctx, pruning); err != nil || count != 1 {
		t.Fatalf("prune first: the held prune answered %d rows pruned, %v; want 1 and no error", count, err)
	}
	at = fenceTick(t, clk, "prune first")
	beatPID = testwait.Receive(t, "prune first: the beat's backend process id", rig.beatPIDs)
	answered := make(chan error, 1)
	go func() {
		answered <- testwait.InHelper("the prune-first beat", "the heartbeat to arm its next tick", func() bool {
			return beatEnded(clk, at)
		})
	}()
	if err, early := storetest.WaitForQueuedBehind(t, pruning, beatPID, answered); early {
		t.Fatalf("prune first: process %s's beat ended before it queued behind the held prune (backend %d, wait error %v)",
			registration.ID, beatPID, err)
	}
	if err := pruning.Commit(ctx); err != nil {
		t.Fatalf("prune first: commit the held prune: %v", err)
	}
	awaitBeatEnded(t, clk, at, registration, "prune first")
	if err := testwait.Receive(t, "prune first: the beat's end", answered); err != nil {
		t.Fatal(err)
	}
	survived("prune first")
}

// TestACheckingBuildRegistersAndReadmitsBesideAFence: with FENCEA's fence already above 0, a
// process of this build registers (processes.Register), and its heartbeat (processes' renew,
// started by a tick of the registration's fake clock) re-admits its row lapsed past
// processes.LiveWindow and its row the registry's prune (processes.Prune) deleted with its fence
// row. After each the process is live with its fence row at 1, and a raise to the next epoch
// answers 200 at each version while it serves.
//
// Negative control: processes' admit writing its fence row after its server_processes row: the
// fence's trigger refuses the registration beside the fence (SQLSTATE LF002), and the test fails at
// Register.
func TestACheckingBuildRegistersAndReadmitsBesideAFence(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	ctx := context.Background()
	requireFenceAnswer(t, "the raise to 1", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 1)), fenceTestProject, 1)
	clk := clocktest.New(time.Now())
	registration := rig.checkingRegistration(t, clk, nil)
	epoch := int64(1)
	serves := func(what string) {
		t.Helper()
		rig.requireCheckingProcess(t, registration.ID, what)
		for _, version := range fenceVersions {
			epoch++
			requireFenceAnswer(t, fmt.Sprintf("%s: %s: the raise to %d", what, version, epoch),
				rig.serve(rig.raiseBy(t, version, fenceTestProject, epoch)), fenceTestProject, epoch)
		}
	}
	serves("the registration beside the fence at 1")

	rig.ageHeartbeat(t, registration.ID, processes.LiveWindow+time.Second)
	awaitBeatEnded(t, clk, fenceTick(t, clk, "the lapsed row"), registration, "the lapsed row")
	serves("the lapsed row re-admitted")

	rig.ageHeartbeat(t, registration.ID, processes.PruneAge+time.Second)
	if count, err := processes.Prune(ctx, rig.database.Pool); err != nil || count != 1 {
		t.Fatalf("the prune of the process's row answered %d rows pruned, %v; want 1 and no error", count, err)
	}
	var marked bool
	if err := rig.database.Pool.QueryRow(ctx, `select exists (select from server_process_fence_protocols where instance = $1)`,
		registration.ID).Scan(&marked); err != nil || marked {
		t.Fatalf("after the prune, the process's fence row is there: %t (%v), want it gone with the row", marked, err)
	}
	awaitBeatEnded(t, clk, fenceTick(t, clk, "the pruned row"), registration, "the pruned row")
	serves("the pruned row re-admitted")
}

// TestARaiseOfOneProjectLeavesAnother tests independent projects and overlapping raises, at both
// versions. First, while a raise of FENCEA's fence is held at afterRaiseGate, holding FENCEA's gate
// exclusively and the activation lock shared, a raise of FENCEB's fence and a write of FENCEB's
// daemon at its new epoch both finish, and FENCEA's fence stays as it was until its own raise is
// released. Second, a raise of FENCEA's fence held at afterRaiseGate, and a raise to a lower epoch
// above the fence queued behind it on the gate: released, the fence is the held raise's, with its
// raised_at and raised_by, and the queued raise answers that fence, counted unchanged.
func TestARaiseOfOneProjectLeavesAnother(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	var distinct bool
	if err := rig.database.Pool.QueryRow(context.Background(), `select hashtext($1) <> hashtext($2)`,
		fenceTestProject, fenceOtherProject).Scan(&distinct); err != nil || !distinct {
		t.Fatalf("%s and %s share a gate (hashtext), which this test's premise rules out: %v", fenceTestProject, fenceOtherProject, err)
	}
	requireFenceAnswer(t, "FENCEA's raise to 2", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
	stood := rig.fence(t, fenceTestProject)
	before := rig.raiseCounts(t)
	for index, version := range fenceVersions {
		other := fenceVersions[1-index]
		epoch, otherEpoch := stood.Epoch+1, int64(index+1)
		reached, release := rig.raise.arm(t)
		held := rig.sent(rig.raiseBy(t, version, fenceTestProject, epoch))
		testwait.Receive(t, version+": FENCEA's raise to hold the gate", reached)
		requireFenceAnswer(t, other+": FENCEB's raise while FENCEA's is held",
			testwait.Receive(t, other+": FENCEB's raise", rig.sent(rig.raiseBy(t, other, fenceOtherProject, otherEpoch))), fenceOtherProject, otherEpoch)
		session := "ses-of-fenceb-" + version
		if response := testwait.Receive(t, "FENCEB's daemon's write", rig.sent(rig.publishRequest(t, fenceOtherProject, otherEpoch, session, ""))); response.Code != http.StatusOK {
			t.Fatalf("%s: FENCEB's daemon's write at FENCEB/%d while FENCEA's raise is held: %d %s, want 200", version, otherEpoch, response.Code, response.Body.String())
		}
		if got := rig.tester(t, fenceOtherProject); got != session {
			t.Fatalf("%s: FENCEB's daemon's write stored the tester %q, want %q", version, got, session)
		}
		requireSameFence(t, version+": FENCEA's fence while its raise is held", answerLegionFence(rig.fence(t, fenceTestProject)), stood)
		release()
		requireFenceAnswer(t, version+": FENCEA's held raise", testwait.Receive(t, version+": FENCEA's raise", held), fenceTestProject, epoch)
		stood = rig.fence(t, fenceTestProject)
		if fence := rig.fence(t, fenceOtherProject); fence.Epoch != otherEpoch {
			t.Fatalf("%s: FENCEB's fence is %s after FENCEA's raise, want its own raise's %d", version, describeFence(fence), otherEpoch)
		}
	}

	for index, version := range fenceVersions {
		other := fenceVersions[1-index]
		high, low := stood.Epoch+2, stood.Epoch+1
		lowServer, lowPID := rig.oneConnectionServer(t)
		reached, release := rig.raise.arm(t)
		highRaise := rig.sent(rig.raiseBy(t, version, fenceTestProject, high))
		testwait.Receive(t, fmt.Sprintf("%s: the raise to %d to hold the gate", version, high), reached)
		lowRaise := sentThrough(lowServer, rig.raiseBy(t, other, fenceTestProject, low))
		awaitFenceLockWait(t, rig.database, lowPID, legion.FenceGateNamespace,
			fmt.Sprintf("%s: the raise to %d behind the held raise to %d", other, low, high), lowRaise)
		release()
		highAnswer := requireFenceAnswer(t, fmt.Sprintf("%s: the raise to %d", version, high), testwait.Receive(t, version+": the held raise", highRaise), fenceTestProject, high)
		stood = rig.fence(t, fenceTestProject)
		requireSameFence(t, fmt.Sprintf("%s: the fence after the raise to %d", version, high), highAnswer, stood)
		lowAnswer := requireFenceAnswer(t, fmt.Sprintf("%s: the queued raise to %d", other, low), testwait.Receive(t, other+": the queued raise", lowRaise), fenceTestProject, high)
		requireSameFence(t, fmt.Sprintf("%s: the queued raise to %d", other, low), lowAnswer, stood)
	}
	rig.requireRaisesCounted(t, before, map[string]int64{"raised": 6, "unchanged": 2})
}

// TestTheFenceRead: GET /projects/{key}/legion/fence at both versions answers
// epoch 0 with raised_at and raised_by null before any raise, and the raised fence after. A raise to
// 2 under a key at /api/v2, then a raise to 3: a repeat under that key answers the first call's
// answer, epoch 2, as a replay that counts nothing, and the GET answers 3. A read counts nothing of
// either counter.
//
// The read holds a private project to the callers that see it, by the request's one read of what
// its caller sees (the sight gate, sightPath, and getLegionFence): its owner at a browser and a
// token of the owner that lists it read its fence; another person at a browser, a token of the
// owner that lists another project, and another project's daemon are each answered 404
// PROJECT_NOT_FOUND, with the body of a key no project holds, as a write's project check answers a
// private project's object as one that does not exist (project_scope.go) and the going POST
// answers such a project (createGoingRequestFrom), and with the code each of those callers gets
// from another read of the project, GET /projects/{key}/artifacts.
func TestTheFenceRead(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	read := func(version, project, token string) *httptest.ResponseRecorder {
		t.Helper()
		path := "/api/" + version + "/projects/" + project + "/legion/fence"
		if token == "" {
			return rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), brokerTestPerson))
		}
		return rig.serve(rig.caller.presenting(t, http.MethodGet, path, token, nil))
	}
	before, checks := rig.raiseCounts(t), fenceCheckSamples(t, rig.registry)
	for _, version := range fenceVersions {
		response := read(version, fenceTestProject, "")
		answer := requireFenceAnswer(t, version+": the read before any raise", response, fenceTestProject, 0)
		members := decodeBody[map[string]any](t, response)
		for _, member := range []string{"raised_at", "raised_by"} {
			if value, held := members[member]; !held || value != nil {
				t.Errorf("%s: the read before any raise answered %s, want %s null", version, response.Body.String(), member)
			}
		}
		requireSameFence(t, version+": the read before any raise", answer, legion.Fence{Project: fenceTestProject})
	}
	const key = "the-raise-to-2"
	first := requireFenceAnswer(t, "the raise to 2 under a key",
		rig.serve(rig.raiseRequest(t, "v2", fenceTestProject, fenceDaemonTokenOf(fenceTestProject), 2, key)), fenceTestProject, 2)
	requireFenceAnswer(t, "the raise to 3", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 3)), fenceTestProject, 3)
	repeat := rig.serve(rig.raiseRequest(t, "v2", fenceTestProject, fenceDaemonTokenOf(fenceTestProject), 2, key))
	again := requireFenceAnswer(t, "the repeat under the raise to 2's key", repeat, fenceTestProject, 2)
	if !replayed(repeat) || !again.RaisedAt.Equal(*first.RaisedAt) || *again.RaisedBy != *first.RaisedBy {
		t.Errorf("the repeat under %s answered %s (replayed %v), want the first call's answer replayed", key, repeat.Body.String(), replayed(repeat))
	}
	stood := rig.fence(t, fenceTestProject)
	for _, version := range fenceVersions {
		requireSameFence(t, version+": the read after the raise to 3", requireFenceAnswer(t, version+": the read after the raise to 3",
			read(version, fenceTestProject, fenceDaemonTokenOf(fenceTestProject)), fenceTestProject, 3), stood)
	}

	rig.createProject(t, fencePrivateProject)
	rig.makePrivate(t, fencePrivateProject)
	const listsIt, listsAnother = "a-token-of-the-owner-listing-the-private-project", "a-token-of-the-owner-listing-another"
	for token, project := range map[string]string{listsIt: fencePrivateProject, listsAnother: fenceOtherProject} {
		answer := liveNamedToken(rig.caller.jkt)
		answer.Projects = []string{project}
		rig.broker.Says(token, answer)
	}
	for _, version := range fenceVersions {
		missing := decodeBody[refusalAnswer](t, wantStatus(t, version+": the read of a project no row holds", read(version, "NOPE", ""), http.StatusNotFound))
		if missing.Code != apicode.ProjectNotFound.Name() {
			t.Fatalf("%s: the read of a project no row holds answered %+v, want 404 PROJECT_NOT_FOUND", version, missing)
		}
		for name, response := range map[string]*httptest.ResponseRecorder{
			"its owner at a browser":          read(version, fencePrivateProject, ""),
			"a token of its owner listing it": read(version, fencePrivateProject, listsIt),
		} {
			requireFenceAnswer(t, version+": "+name+" reading the private project's fence", response, fencePrivateProject, 0)
		}
		documents := "/api/" + version + "/projects/" + fencePrivateProject + "/artifacts"
		for name, as := range map[string]func(path string) *httptest.ResponseRecorder{
			"another person at a browser": func(path string) *httptest.ResponseRecorder {
				return rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), "bob"))
			},
			"a token of its owner listing another project": func(path string) *httptest.ResponseRecorder {
				return rig.serve(rig.caller.presenting(t, http.MethodGet, path, listsAnother, nil))
			},
			"FENCEB's daemon": func(path string) *httptest.ResponseRecorder {
				return rig.serve(rig.caller.presenting(t, http.MethodGet, path, fenceDaemonTokenOf(fenceOtherProject), nil))
			},
		} {
			hidden := decodeBody[refusalAnswer](t, wantStatus(t, version+": "+name+" reading the private project's fence",
				as("/api/"+version+"/projects/"+fencePrivateProject+"/legion/fence"), http.StatusNotFound))
			if hidden != missing {
				t.Errorf("%s: %s reading the private project's fence answered %+v, want the answer of a project no row holds, %+v", version, name, hidden, missing)
			}
			other := decodeBody[refusalAnswer](t, wantStatus(t, version+": "+name+" reading the private project's documents", as(documents), http.StatusNotFound))
			if other.Code != hidden.Code {
				t.Errorf("%s: %s reading the private project's fence answered %s, and its documents (GET %s) %s, want the code of the project's other reads",
					version, name, hidden.Code, documents, other.Code)
			}
		}
	}
	rig.requireRaisesCounted(t, before, map[string]int64{"raised": 2})
	if after := fenceCheckSamples(t, rig.registry); after != checks {
		t.Errorf("the reads and the raises moved %s:\nbefore %q\nafter  %q", legionFenceChecksMetric, checks, after)
	}
}

// fenceCheckSamples is every sample of legionFenceChecksMetric on registry's /metrics, in the
// scrape's order.
func fenceCheckSamples(t *testing.T, registry *metrics.Registry) string {
	t.Helper()
	var samples strings.Builder
	for line := range strings.Lines(scrape(t, registry)) {
		if strings.HasPrefix(line, legionFenceChecksMetric+"{") {
			samples.WriteString(line)
		}
	}
	return samples.String()
}

// fenceSamples is each series of metric on registry's /metrics, read as a scrape reads it and
// keyed by its label values in the order the series names them, joined with "/": a series no
// count has reached is absent, which reads as 0.
func fenceSamples(t *testing.T, registry *metrics.Registry, metric string) map[string]int64 {
	t.Helper()
	counts := map[string]int64{}
	for line := range strings.Lines(scrape(t, registry)) {
		rest, ok := strings.CutPrefix(line, metric+"{")
		if !ok {
			continue
		}
		labels, value, ok := strings.Cut(strings.TrimSpace(rest), "} ")
		count, err := strconv.ParseInt(value, 10, 64)
		if !ok || err != nil {
			t.Fatalf("read the sample %q of %s: %v", line, metric, err)
		}
		var values []string
		for label := range strings.SplitSeq(labels, ",") {
			_, quoted, _ := strings.Cut(label, "=")
			values = append(values, strings.Trim(quoted, `"`))
		}
		counts[strings.Join(values, "/")] = count
	}
	return counts
}

// daemonWrite is a write of FENCEA's daemon at Legion-Epoch FENCEA/epoch: method on path with body,
// on the daemon's own broker token with a fresh proof.
func (rig *fenceRig) daemonWrite(t *testing.T, method, path string, epoch int64, body any) *http.Request {
	t.Helper()
	request := rig.caller.presenting(t, method, path, fenceDaemonTokenOf(fenceTestProject), body)
	request.Header.Set(contracts.LegionEpochHeader, fenceTestProject+"/"+strconv.FormatInt(epoch, 10))
	return request
}

// checkCounts is each series of legionFenceChecksMetric, by "<check>/<outcome>" (fenceSamples); a
// series no check has reached is absent, which reads as 0.
func (rig *fenceRig) checkCounts(t *testing.T) map[string]int64 {
	t.Helper()
	return fenceSamples(t, rig.registry, legionFenceChecksMetric)
}

// requireChecksCounted fails unless legionFenceChecksMetric moved from before by moved, series by
// series: check="request" by one for each daemon write the first check judged, and
// check="transaction" by one for each transaction of a daemon write that wrote, under its outcome,
// and every other series by nothing.
func (rig *fenceRig) requireChecksCounted(t *testing.T, what string, before, moved map[string]int64) {
	t.Helper()
	after := rig.checkCounts(t)
	series := maps.Clone(moved)
	for name := range after {
		series[name] += 0
	}
	for _, name := range slices.Sorted(maps.Keys(series)) {
		if got := after[name] - before[name]; got != moved[name] {
			t.Errorf("%s: %s %s moved by %d, want %d", what, legionFenceChecksMetric, name, got, moved[name])
		}
	}
}

// fenceRouteWrite is one write of FENCEA's daemon at FENCEA/2 that
// TestARaiseRefusesEachDaemonRouteBeforeItCommits sends: the route it is sent to, "<method>
// <pattern>" as the table mounts it, and what it sends, so that the write would store something.
type fenceRouteWrite struct {
	route string
	// also describes an extra fixture; empty for a primary fixture in the route census.
	also string
	// before stores what the write needs to store something beyond the rig's issue (the claim a
	// release gives up, the delivery or the thread a reply answers), before the counters are read;
	// nil for a write that needs nothing more.
	before  func(t *testing.T)
	request func(t *testing.T) *http.Request
	// key is the Idempotency-Key to set on the request, or empty to keep the request's own header.
	key string
	// file is the bytes of the file the write uploads, nil for a write that uploads none.
	file []byte
	// reads is a POST that computes an answer and writes nothing (POST
	// /api/v1/projects/{key}/delivery-rank): its read-only transaction commits unchanged after the
	// raise, so it answers 200 and no transaction of it is counted.
	reads bool
}

// TestARaiseRefusesEachDaemonRouteBeforeItCommits: for each route the Legion daemon's client calls
// (daemonClientWriteRoutes, which the table here is held to), a write of FENCEA's daemon at
// FENCEA/2 that would store something passes the first check under fence 2 and is held there
// (afterFenceCheck), before its first transaction asks for the gate; FENCEA's fence is raised to 3;
// released, the write answers 409 STALE_EPOCH and stores nothing of its own: every row of the
// database is as it stood once the raise had answered (databaseFingerprint). The extra scenarios
// retain the per-role publication at /api/v1, reply in a comment's thread (reply_to) beside the
// primary's reply on an ask (ask_id), send an acceptance PATCH at /api/v1, the by-session
// publication and a message POST at /api/v2 under keys whose rows hold the 409 without a commit
// mark, and upload a file, which leaves at most its object in the file store, which no row names.
// The marked status write at /api/v2 also runs under a key, with a fresh write_id and the issue's
// current sequence, as the daemon sends it. The outage join and the handoff write also run under an
// Idempotency-Key, and their key rows hold the 409 without a commit mark. The delivery rank's POST,
// which the daemon's client sends and which writes nothing, answers 200 once released and stores
// nothing, its read-only transaction counted nowhere. Each other write moves the request counter's
// passed and the transaction counter's stale_epoch by one: its one transaction that wrote was
// refused at its step.
func TestARaiseRefusesEachDaemonRouteBeforeItCommits(t *testing.T) {
	t.Parallel()
	memory := filestest.NewMemory()
	// An hour, so no document of the rig settles on its own between two fingerprints.
	rig := newFenceRigOn(t, testServerOptions{settle: time.Hour, files: memory})
	requireFenceAnswer(t, "the raise to 2", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
	issue := createdIssue(t, "file the issue the daemon writes", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": fenceTestProject, "title": "The work a deposed daemon writes", "spec": "# Spec\n\nThe work.\n", "force": true,
	}))
	daemon := daemonSessionOf(fenceTestProject)
	issuePath := "/api/v1/issues/" + issue.Key
	write := func(method, path string, body any) func(t *testing.T) *http.Request {
		return func(t *testing.T) *http.Request { return rig.daemonWrite(t, method, path, 2, body) }
	}
	publishSessionSet := write(http.MethodPut, "/api/v2/issues/"+issue.Key+"/role-holder-session-set", map[string]any{
		"holders": []issueRoleHolderSetEntry{
			{Role: "tester", Session: "ses-a-deposed-tester"},
			{Role: "tester", Session: "ses-another-deposed-tester"},
		},
		"actor": daemon,
	})
	file := []byte("the bytes a deposed daemon uploads\n")
	var message, mention, ask, root string
	daemonTarget := "session:" + fenceTestDaemon
	writes := []fenceRouteWrite{
		{route: "PATCH /api/v1/issues/{key}", request: write(http.MethodPatch, issuePath, map[string]any{"status": "in_progress", "actor": daemon})},
		{route: "PATCH /api/v1/issues/{key}", also: "under an Idempotency-Key", key: "a-deposed-daemons-keyed-acceptance-status",
			request: func(t *testing.T) *http.Request {
				current := readMarkedIssueState(t, rig.database, issue.Key)
				return rig.daemonWrite(t, http.MethodPatch, issuePath, 2, map[string]any{
					"status": "retro", "expected_sequence": current.lastSeq, "refuse_open_foreign_children": true, "actor": daemon,
				})
			}},
		{route: "POST /api/v2/issues/{key}/status-writes", request: func(t *testing.T) *http.Request {
			current := readMarkedIssueState(t, rig.database, issue.Key)
			writeID := uuid.NewString()
			request := rig.daemonWrite(t, http.MethodPost, markedStatusWritePath("v2", issue.Key), 2, map[string]any{
				"status": "in_progress", "expected_sequence": current.lastSeq, "write_id": writeID, "actor": daemon,
			})
			request.Header.Set(contracts.IdempotencyKeyHeader, markedStatusWriteKey(writeID, current.lastSeq, 0))
			return request
		}},
		{route: "DELETE /api/v1/issues/{key}/claim", before: func(t *testing.T) {
			wantStatus(t, "the daemon's claim of the issue",
				rig.serve(rig.daemonWrite(t, http.MethodPost, issuePath+"/claim", 2, map[string]any{"actor": daemon})), http.StatusOK)
		}, request: write(http.MethodDelete, issuePath+"/claim", map[string]any{"actor": daemon})},
		{route: "PUT /api/v1/projects/{key}/gated-steps", request: write(http.MethodPut, "/api/v1/projects/"+fenceTestProject+"/gated-steps",
			map[string]any{"steps": []string{"spec"}, "actor": daemon})},
		{route: "PUT /api/v1/projects/{key}/controller", request: write(http.MethodPut, "/api/v1/projects/"+fenceTestProject+"/controller",
			map[string]any{"session": "ses-a-deposed-controller", "revision": 1, "actor": daemon})},
		{route: "PUT /api/v1/issues/{key}/design-gates", request: write(http.MethodPut, issuePath+"/design-gates",
			map[string]any{"gates": []map[string]any{{"step": "spec", "artifact_id": issue.PrimaryArtifactID}}, "actor": daemon})},
		{route: "PUT /api/v2/issues/{key}/role-holder-session-set", request: publishSessionSet},
		{route: "PUT /api/v1/issues/{key}/role-holders", also: "the per-role v1 publication", request: write(http.MethodPut, issuePath+"/role-holders",
			map[string]any{"holders": []issueRoleHolder{{Role: "tester", Session: "ses-a-deposed-tester"}}, "actor": daemon})},
		{route: "PUT /api/v1/issues/{key}/steps/{id}", request: write(http.MethodPut, issuePath+"/steps/"+uuid.NewString(), implementerStart(daemon))},
		{route: "PUT /api/v1/issues/{key}/steps/{id}/rating", request: write(http.MethodPut, issuePath+"/steps/"+uuid.NewString()+"/rating",
			withFields(retroIdentity(daemon, 1), map[string]any{"rating": 3, "rating_reason": "The plan fit the work."}))},
		{route: "PUT /api/v1/issues/{key}/steps/{id}/experiment", request: write(http.MethodPut, issuePath+"/steps/"+uuid.NewString()+"/experiment",
			withFields(stepIdentity(daemon), map[string]any{"experiment": "planning", "variant": "b"}))},
		{route: "PUT /api/v1/issues/{key}/steps/{id}/commit-set", request: write(http.MethodPut, issuePath+"/steps/"+uuid.NewString()+"/commit-set",
			withFields(stepIdentity(daemon), map[string]any{"start_commit": headX, "end_commit": headY, "fix_check": "k-ci"}))},
		{route: "PUT /api/v1/issues/{key}/plans/{id}", request: write(http.MethodPut, issuePath+"/plans/"+uuid.NewString(), defaultPlanBody(daemon, 1))},
		{route: "PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}", request: write(http.MethodPut,
			issuePath+"/attestations/1/a/c/1", attestationBody(daemon, uuid.NewString(), "pass"))},
		{route: "POST /api/v1/issues/{key}/messages", request: write(http.MethodPost, issuePath+"/messages",
			map[string]any{"body": "A notice of a deposed daemon.", "actor": daemon})},
		{route: "POST /api/v1/issues/{key}/artifacts", request: write(http.MethodPost, issuePath+"/artifacts",
			map[string]any{"name": "notes.md", "content": "# Notes\n\nWritten by a deposed daemon.\n", "actor": daemon})},
		// Each reply names the daemon's own session, the one its seeded delivery went to: a broker
		// token's body actor must be the session the token proves (bearerSessionActor).
		{route: "POST /api/v1/messages/{id}/reply", before: func(t *testing.T) {
			message = createIssueMessage(t, rig.handler, issue.Key, map[string]any{"body": "A question for the daemon's session."}, brokerTestPerson).ID
			seedExec(t, rig.database, "the message's attempt to the daemon's session", `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state)
				values ($1, 1, 'steer', $2, 'pending')`, message, fenceTestDaemon)
		}, request: func(t *testing.T) *http.Request {
			return rig.daemonWrite(t, http.MethodPost, "/api/v1/messages/"+message+"/reply", 2,
				map[string]any{"actor": daemon, "attempt": 1, "body": "The answer of a deposed daemon."})
		}},
		{route: "POST /api/v1/comments/{id}/reply", before: func(t *testing.T) {
			mention = createThreadComment(t, rig.handler, issue.Key, map[string]any{"body": "A mention of the daemon's session."}, brokerTestPerson).ID
			seedExec(t, rig.database, "the comment's mention of the daemon's session and its attempt", `
				with mention as (
					insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
					values ($1, $2, 'steer', $3)
				)
				insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
				values ($1, $2, 1, 'steer', $3, 'pending')`, mention, daemonTarget, fenceTestDaemon)
		}, request: func(t *testing.T) *http.Request {
			return rig.daemonWrite(t, http.MethodPost, "/api/v1/comments/"+mention+"/reply", 2,
				map[string]any{"actor": daemon, "target": daemonTarget, "attempt": 1, "body": "The answer of a deposed daemon."})
		}},
		{route: "POST /api/v1/issues/{key}/comments", before: func(t *testing.T) {
			ask = createSessionAsk(t, rig.handler, issue.Key, "Which branch does the work land on?")
		}, request: func(t *testing.T) *http.Request {
			return rig.daemonWrite(t, http.MethodPost, issuePath+"/comments", 2,
				map[string]any{"actor": daemon, "body": "A reply of a deposed daemon on the ask.", "ask_id": ask})
		}},
		{route: "POST /api/v1/issues/{key}/comments", also: "a reply in a comment's thread", before: func(t *testing.T) {
			root = createThreadComment(t, rig.handler, issue.Key, map[string]any{"body": "Who owns the rollback?"}, brokerTestPerson).ID
		}, request: func(t *testing.T) *http.Request {
			return rig.daemonWrite(t, http.MethodPost, issuePath+"/comments", 2,
				map[string]any{"actor": daemon, "body": "A reply of a deposed daemon in the thread.", "reply_to": root})
		}},
		{route: "POST /api/v1/projects/{key}/delivery-rank", reads: true, request: write(http.MethodPost, "/api/v1/projects/"+fenceTestProject+"/delivery-rank",
			map[string]any{"returned": []string{}, "starting": []string{issue.Key}})},
		{route: "POST /api/v2/projects/{key}/legion-outages", key: "a-deposed-daemons-outage-join",
			request: write(http.MethodPost, "/api/v2/projects/"+fenceTestProject+"/legion-outages", map[string]any{
				"action": "join", "item": 1, "effect": 1, "kind": "step", "subject": issue.Key + "/task", "episode": 1, "last_error": "launch refused",
			})},
		{route: "POST /api/v1/issues/{key}/handoffs/{phase}", key: "a-deposed-daemons-handoff",
			request: write(http.MethodPost, issuePath+"/handoffs/implement", map[string]any{
				"body": `{"head":"abc"}`, "step_session": "ses-a-deposed-implementer",
			})},
		{route: "POST /api/v2/issues/{key}/messages", also: "under an Idempotency-Key", key: "a-deposed-daemons-keyed-message",
			request: write(http.MethodPost, "/api/v2/issues/"+issue.Key+"/messages", map[string]any{"body": "A keyed notice of a deposed daemon."})},
		{route: "PUT /api/v2/issues/{key}/role-holder-session-set", also: "under an Idempotency-Key", key: "a-deposed-daemons-keyed-role-holder-set",
			request: publishSessionSet},
		{route: "POST /api/v1/issues/{key}/artifacts", also: "a file", file: file, request: func(t *testing.T) *http.Request {
			request := rig.caller.presentingUpload(t, issuePath+"/artifacts", fenceDaemonTokenOf(fenceTestProject), "notes.bin", "application/octet-stream", file)
			request.Header.Set(contracts.LegionEpochHeader, fenceTestProject+"/2")
			return request
		}},
	}
	// Primary fixtures cover each client route once, keyed or not; also marks extra fixtures
	// for other forms and legacy routes, all exercised below.
	var daemonRoutes, primary []string
	for _, route := range daemonClientWriteRoutes(t, rig.served.routes()) {
		daemonRoutes = append(daemonRoutes, route.Name)
	}
	for _, write := range writes {
		if write.also == "" {
			primary = append(primary, write.route)
		}
	}
	slices.Sort(primary)
	if !slices.Equal(primary, daemonRoutes) {
		t.Fatalf("the primary writes are sent to %v, want exactly the routes the daemon's client calls, %v", primary, daemonRoutes)
	}

	for _, write := range writes {
		name := write.route
		if write.also != "" {
			name += ", " + write.also
		}
		t.Run(name, func(t *testing.T) {
			seedExec(t, rig.database, "FENCEA's fence back at 2", `update legion_fences set epoch = 2 where project_key = $1`, fenceTestProject)
			if write.before != nil {
				write.before(t)
			}
			awaitBackgroundWrites(t, rig.served)
			checks, objects := rig.checkCounts(t), memory.Len()
			reached, release := rig.check.arm(t)
			request := write.request(t)
			if write.key != "" {
				request.Header.Set(contracts.IdempotencyKeyHeader, write.key)
			}
			key := request.Header.Get(contracts.IdempotencyKeyHeader)
			answered := rig.sent(request)
			testwait.Receive(t, name+": the write to pass the first check", reached)
			requireFenceAnswer(t, name+": the raise to 3 while the write is held", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 3)), fenceTestProject, 3)
			before := databaseFingerprint(t, rig.database)
			release()
			if write.reads {
				wantStatus(t, name+": the held computation once the fence stands at 3", testwait.Receive(t, name+": the held write", answered), http.StatusOK)
			} else {
				requireFenceRefusal(t, name+": the held write once the fence stands at 3", testwait.Receive(t, name+": the held write", answered),
					http.StatusConflict, contracts.StaleEpochCode, "")
			}
			awaitBackgroundWrites(t, rig.served)
			after := databaseFingerprint(t, rig.database)
			if key != "" {
				var status int
				var response []byte
				var committed bool
				if err := rig.database.Pool.QueryRow(context.Background(),
					`select status, response, committed_at is not null from request_keys where idempotency_key = $1`, key).Scan(&status, &response, &committed); err != nil {
					t.Fatalf("%s: read the key's row: %v", name, err)
				}
				var kept refusalAnswer
				if err := json.Unmarshal(response, &kept); err != nil || status != http.StatusConflict || kept.Code != contracts.StaleEpochCode {
					t.Errorf("%s: the key's row holds %d %s (%v), want the write's 409 %s", name, status, response, err, contracts.StaleEpochCode)
				}
				if committed {
					t.Errorf("%s: the key's row is marked committed, want no commit mark for the refused write", name)
				}
				delete(before, "request_keys")
				delete(after, "request_keys")
			}
			assertUnchanged(t, name, before, after)
			switch stored := memory.Len() - objects; {
			case write.file == nil && stored != 0:
				t.Errorf("%s: the file store holds %d objects more, want none", name, stored)
			case write.file != nil && stored > 1:
				t.Errorf("%s: the file store holds %d objects more, want at most the upload's", name, stored)
			case write.file != nil:
				sha := files.SHA256(write.file)
				if named := countRows(t, rig.database, `select count(*) from artifact_versions where sha256 = $1`, sha); named != 0 {
					t.Errorf("%s: %d versions name the refused upload's object, want none", name, named)
				}
			}
			if write.reads {
				rig.requireChecksCounted(t, name, checks, map[string]int64{"request/passed": 1})
				return
			}
			rig.requireChecksCounted(t, name, checks, map[string]int64{"request/passed": 1, "transaction/stale_epoch": 1})
		})
	}
}

// TestAWriteQueuedBehindARaiseReadsTheRaisedFence: a raise of FENCEA's fence
// from 2 to 3, held at afterRaiseGate once it holds the gate exclusively and before it commits; an
// epoch-2 write of FENCEA's daemon passes the first check, which reads the fence at 2, and its
// transaction's step queues on the gate. Released, the raise commits 3, and the write's step,
// whose read of the fence is a statement of its own after the gate was granted, reads 3: the write
// answers 409 STALE_EPOCH and stores nothing. A step that took the gate and read the fence in one
// statement would read the snapshot it took before its wait, the fence at 2, and store the write.
func TestAWriteQueuedBehindARaiseReadsTheRaisedFence(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	requireFenceAnswer(t, "the raise to 2", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
	checks := rig.checkCounts(t)
	writeServer, writePID := rig.oneConnectionServer(t)
	reached, release := rig.raise.arm(t)
	raise := rig.sent(rig.raiseBy(t, "v1", fenceTestProject, 3))
	testwait.Receive(t, "the raise to 3 to hold the gate", reached)
	write := sentThrough(writeServer, rig.publishRequest(t, fenceTestProject, 2, "ses-queued-behind-the-raise", ""))
	awaitFenceLockWait(t, rig.database, writePID, legion.FenceGateNamespace, "the epoch-2 write's step behind the raise's gate", write)
	release()
	requireFenceAnswer(t, "the raise to 3", testwait.Receive(t, "the raise to 3", raise), fenceTestProject, 3)
	requireFenceRefusal(t, "the epoch-2 write queued behind the raise", testwait.Receive(t, "the queued write", write),
		http.StatusConflict, contracts.StaleEpochCode, "")
	if got := rig.tester(t, fenceTestProject); got != "" {
		t.Errorf("the refused write stored the tester %q, want none", got)
	}
	rig.requireChecksCounted(t, "the queued write", checks, map[string]int64{"request/passed": 1, "transaction/stale_epoch": 1})
}

// TestTheFirstRaiseCutsAnUnfencedWrite: a write of FENCEA's daemon that names no epoch while the
// fence stands at 0 passes the first check unfenced and is held there (afterFenceCheck). The
// project's first raise, to 1, is taken; released, the write's transaction, whose step runs at
// epoch 0, is refused at that step: the write answers 409 STALE_EPOCH and stores nothing.
func TestTheFirstRaiseCutsAnUnfencedWrite(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	checks := rig.checkCounts(t)
	request := rig.publishRequest(t, fenceTestProject, 0, "ses-unfenced-before-the-first-raise", "")
	request.Header.Del(contracts.LegionEpochHeader)
	reached, release := rig.check.arm(t)
	write := rig.sent(request)
	testwait.Receive(t, "the unfenced write to pass the first check", reached)
	requireFenceAnswer(t, "the project's first raise, to 1", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 1)), fenceTestProject, 1)
	release()
	requireFenceRefusal(t, "the unfenced write once the fence stands at 1", testwait.Receive(t, "the held write", write),
		http.StatusConflict, contracts.StaleEpochCode, "")
	if got := rig.tester(t, fenceTestProject); got != "" {
		t.Errorf("the refused unfenced write stored the tester %q, want none", got)
	}
	rig.requireChecksCounted(t, "the unfenced write", checks, map[string]int64{"request/unfenced": 1, "transaction/stale_epoch": 1})
}

// TestAStepsRefusalIsLoggedWithTheProjectTheEpochAndTheFence: an epoch-2 write of FENCEA's daemon
// passes the first check at fence 2 and is held there (afterFenceCheck); FENCEA's fence is raised
// to 3, and released, the write's transaction is refused at its step. That refusal writes one line
// of legionFenceRefusedMessage naming the route, the project, epoch 2, fence 3, STALE_EPOCH and
// check="transaction", as the first check's refusal names its own.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAStepsRefusalIsLoggedWithTheProjectTheEpochAndTheFence(t *testing.T) {
	rig := newFenceRig(t)
	requireFenceAnswer(t, "the raise to 2", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
	logged := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logged, nil))
	reached, release := rig.check.arm(t)
	write := rig.sent(rig.publishRequest(t, fenceTestProject, 2, "ses-refused-at-its-step", ""))
	testwait.Receive(t, "the epoch-2 write to pass the first check", reached)
	requireFenceAnswer(t, "the raise to 3 while the write is held", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 3)), fenceTestProject, 3)
	release()
	requireFenceRefusal(t, "the epoch-2 write once the fence stands at 3", testwait.Receive(t, "the held write", write),
		http.StatusConflict, contracts.StaleEpochCode, "")
	var refusals []map[string]any
	for _, line := range logtest.JSONLines(t, logged.String()) {
		if line["msg"] == legionFenceRefusedMessage {
			refusals = append(refusals, line)
		}
	}
	want := map[string]any{
		"route": "PUT /api/v1/issues/{key}/role-holders", "project": fenceTestProject, "epoch": float64(2), "named": true,
		"fence": float64(3), "code": contracts.StaleEpochCode, "check": fenceCheckTransaction,
	}
	if len(refusals) != 1 || refusals[0]["level"] != "INFO" {
		t.Fatalf("the step's refusal logged %v, want one INFO line holding %v", refusals, want)
	}
	for field, value := range want {
		if refusals[0][field] != value {
			t.Errorf("the step's refusal line holds %s=%v, want %v (the line: %v)", field, refusals[0][field], value, refusals[0])
		}
	}
}

// TestAWriteWhoseBrokerTokenDidNotResolveCountsNoCheck: a write that carries Legion-Epoch on a
// broker-issued token the broker holds no live answer for is not known to be a daemon's or another
// caller's, so the fence's first check counts nothing of it, and the layer that resolves its
// caller refuses it 401. A person's write that carries the header, known to be no daemon's, is
// counted ignored and stored.
func TestAWriteWhoseBrokerTokenDidNotResolveCountsNoCheck(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	path := "/api/v1/issues/" + rig.issues[fenceTestProject]
	body := map[string]any{"status": "in_progress"}

	checks := rig.checkCounts(t)
	unresolved := rig.caller.presenting(t, http.MethodPatch, path, "a-token-the-broker-holds-no-live-answer-for", body)
	unresolved.Header.Set(contracts.LegionEpochHeader, fenceTestProject+"/1")
	if response := rig.serve(unresolved); response.Code != http.StatusUnauthorized {
		t.Fatalf("the write whose broker token did not resolve answered %d %s, want 401", response.Code, response.Body.String())
	}
	rig.requireChecksCounted(t, "the write whose broker token did not resolve", checks, map[string]int64{})

	checks = rig.checkCounts(t)
	person := withPerson(brokerRequest(t, http.MethodPatch, path, body, "", ""), brokerTestPerson)
	person.Header.Set(contracts.LegionEpochHeader, fenceTestProject+"/1")
	wantStatus(t, "the person's write that carries the header", rig.serve(person), http.StatusOK)
	rig.requireChecksCounted(t, "the person's write that carries the header", checks, map[string]int64{"request/ignored": 1})
}

// TestARaiseBetweenTwoTransactionsKeepsTheFirst: a close of an issue whose
// spec owes a settlement (an ask block; the settle delay is an hour, so only the close settles it),
// sent by FENCEA's daemon at FENCEA/2, settles the spec in a transaction of its own
// (settleIssueBeforeClose), which passes its step and commits: the block's ask opened, and a live
// edit made before the close, which no version holds yet, saved at a new version of the spec (its
// pending settlement's row gone). The close is held there (afterCloseSettlement), before its own
// transaction opens. FENCEA's fence is raised to 3; released, the close's transaction is refused at
// its step: the close answers 409 STALE_EPOCH, the issue stays open, and what the settlement
// committed stays, the new version with the edit included.
func TestARaiseBetweenTwoTransactionsKeepsTheFirst(t *testing.T) {
	t.Parallel()
	rig := newFenceRigOn(t, testServerOptions{settle: time.Hour})
	requireFenceAnswer(t, "the raise to 2", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
	issue := createdIssue(t, "file an issue whose spec owes a settlement", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": fenceTestProject, "title": "An issue a deposed daemon closes", "spec": closeDecision, "force": true,
	}))
	spec := issue.PrimaryArtifactID
	versionsOf := func() int64 {
		t.Helper()
		return countRows(t, rig.database, `select count(*) from artifact_versions where artifact_id = $1`, spec)
	}
	versions := versionsOf()
	asksOf := func() int64 {
		t.Helper()
		return countRows(t, rig.database, `select count(*) from asks where issue_key = $1`, issue.Key)
	}
	owed := func() int64 {
		t.Helper()
		return countRows(t, rig.database, `select count(*) from doc_settlements_pending where artifact_id = $1`, spec)
	}
	const edited = "A line only the settlement saves."
	if err := insertLiveBlocks(rig.database, rig.deps.Docs, spec, edited+"\n", model.Actor{Kind: "user", ID: brokerTestPerson}); err != nil {
		t.Fatalf("edit the spec live: %v", err)
	}
	// savedEdit reports whether the spec's newest version holds the live edit.
	savedEdit := func() bool {
		t.Helper()
		var markdown string
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select coalesce(markdown, '') from artifact_versions where artifact_id = $1 order by number desc limit 1`, spec).Scan(&markdown); err != nil {
			t.Fatalf("read the spec's newest version: %v", err)
		}
		return strings.Contains(markdown, edited)
	}
	asks := asksOf()
	if rows, at := owed(), versionsOf(); rows != 1 || at != versions || savedEdit() {
		t.Fatalf("before the close the spec owes %d settlements at %d versions (edit saved: %t), want one owed at %d versions with the edit unsaved", rows, at, savedEdit(), versions)
	}
	reached := make(chan struct{})
	released, release := heldUntilReleased(t)
	var held atomic.Bool
	rig.served.afterCloseSettlement = func(_ context.Context, key string) {
		if key == issue.Key && held.CompareAndSwap(false, true) {
			close(reached)
			<-released
		}
	}
	awaitBackgroundWrites(t, rig.served)
	checks := rig.checkCounts(t)
	closed := rig.sent(rig.daemonWrite(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, 2, map[string]any{
		"status": "done", "actor": daemonSessionOf(fenceTestProject),
	}))
	testwait.Receive(t, "the close to settle the spec", reached)
	settledAsks := asksOf()
	if settledAsks != asks+1 || owed() != 0 || versionsOf() != versions+1 || !savedEdit() {
		t.Fatalf("the close's settlement left the issue with %d asks and the spec owing %d settlements at %d versions (edit saved: %t), want %d asks, none owed, %d versions, the newest holding the edit",
			settledAsks, owed(), versionsOf(), savedEdit(), asks+1, versions+1)
	}
	requireFenceAnswer(t, "the raise to 3 between the settlement and the close", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 3)), fenceTestProject, 3)
	release()
	requireFenceRefusal(t, "the close once the fence stands at 3", testwait.Receive(t, "the close", closed), http.StatusConflict, contracts.StaleEpochCode, "")
	var status string
	var closedAt *time.Time
	if err := rig.database.Pool.QueryRow(context.Background(), `select status, closed_at from issues where key = $1`, issue.Key).Scan(&status, &closedAt); err != nil {
		t.Fatalf("read %s: %v", issue.Key, err)
	}
	if status == "done" || closedAt != nil {
		t.Errorf("the refused close left %s %s, closed at %v, want it open", issue.Key, status, closedAt)
	}
	if afterAsks, afterOwed, after := asksOf(), owed(), versionsOf(); afterAsks != settledAsks || afterOwed != 0 || after != versions+1 || !savedEdit() {
		t.Errorf("after the refused close the issue holds %d asks and the spec owes %d settlements at %d versions (edit saved: %t), want the settlement's %d asks, none owed, %d versions, the newest holding the edit",
			afterAsks, afterOwed, after, savedEdit(), settledAsks, versions+1)
	}
	rig.requireChecksCounted(t, "the close", checks, map[string]int64{"request/passed": 1, "transaction/passed": 1, "transaction/stale_epoch": 1})
}

// TestEveryBookkeepingTransactionOfADaemonWriteIsFenced: no option that a bookkeeping transaction
// of a daemon write takes removes the fence's check; the transactions of admitConditionalEdit and
// insertRelatedChecks each run it, and under a raise each is refused with 409 STALE_EPOCH and
// stores nothing.
//
//   - admitConditionalEdit's (docs' AcquireConditionalEdit), the first transaction of a document
//     edit that names a precondition, POST /api/v1/artifacts/{id}/edits by FENCEA's daemon, writes
//     only rows the store classes as bookkeeping, so its commit runs no step and it runs the
//     fence's check itself (legion.CheckFence): held after the first check, the fence raised from
//     2 to 3, the admission's transaction is refused. The document service's seam between the
//     admission and the request's own transaction (afterConditionalEditAdmission, docs'
//     AfterConditionalEditAdmissionForTest) reads the document's conditional edit queue there and
//     finds no row, so the admission stored nothing, which a row the request's later release clears
//     could not show afterwards; the edit answers 409 STALE_EPOCH, the document is as it was and the
//     queue holds no row of it. An edit at the fence's own epoch, 3, is then stored, its admission
//     and its own transaction each counted passed.
//   - insertRelatedChecks', persistSuggestions' and writeNearCopyCheckApart's, the records of the
//     related-item check, of the issues the check offered and of the near-copy gate, which an
//     issue create writes once its own transaction has committed, the last aside from the
//     request's attempt (store.WithoutAttempt), POST /api/v1/issues by FENCEA's daemon: the
//     create's transaction held at afterFenceGate makes a raise from 3 to 4 wait on the gate,
//     which it takes the moment the create commits, so each record's transaction, which asks for
//     the gate after, reads 4 and is refused with the fence's STALE_EPOCH at its commit step,
//     counted as such: the issue is created with the related issues it offered, its answer
//     standing, and no related_checks, write_suggestions or near_copy_checks row records its checks.
//     Then a create whose records' first attempts wait at the gate behind a raise from 4 to 5 held
//     once it holds the gate (afterRaiseGate), past their bound, so each is retried in the
//     background (retryRecord); released, the raise commits 5, and each retry, which takes the
//     create's fence step over (legion.TransactionStepOf), reads 5 and is refused: no row of either
//     commits after the raise returned.
//
// A control of each at the fence's own epoch, with no raise, stores the edit and the records, so
// each refusal is the fence's.
func TestEveryBookkeepingTransactionOfADaemonWriteIsFenced(t *testing.T) {
	t.Parallel()
	// admissionRows is what the seam after the conditional edit's admission reads of the document's
	// queue, once watchAdmission arms it.
	type admissionRows struct {
		rows int64
		err  error
	}
	var rig *fenceRig
	var watchAdmission atomic.Bool
	atAdmission := make(chan admissionRows, 1)
	// An hour, so the notes document settles only when a write of this test settles it.
	rig = newFenceRigOn(t, testServerOptions{settle: time.Hour, afterConditionalEditAdmission: func(artifactID string) {
		if !watchAdmission.CompareAndSwap(true, false) {
			return
		}
		var seen admissionRows
		seen.err = rig.database.Pool.QueryRow(context.Background(),
			`select count(*) from doc_conditional_edit_queue where artifact_id = $1`, artifactID).Scan(&seen.rows)
		atAdmission <- seen
	}})
	requireFenceAnswer(t, "the raise to 2", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
	daemon := daemonSessionOf(fenceTestProject)

	notes := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issues[fenceTestProject], "notes.md", "before\n").Artifact.ID
	edit := func(t *testing.T, epoch int64, find, with string) *http.Request {
		t.Helper()
		return rig.daemonWrite(t, http.MethodPost, "/api/v1/artifacts/"+notes+"/edits", epoch, map[string]any{
			"ops":          []map[string]string{{"op": "replace", "find": find, "with": with}},
			"precondition": map[string]string{"document": readDocumentPrecondition(t, rig.handler, notes).Token},
			"actor":        daemon,
		})
	}
	queued := func() int64 {
		t.Helper()
		return countRows(t, rig.database, `select count(*) from doc_conditional_edit_queue where artifact_id = $1`, notes)
	}
	awaitBackgroundWrites(t, rig.served)
	checks := rig.checkCounts(t)
	reached, release := rig.check.arm(t)
	edited := rig.sent(edit(t, 2, "before", "refused"))
	testwait.Receive(t, "the conditional edit to pass the first check", reached)
	requireFenceAnswer(t, "the raise to 3 while the edit is held", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 3)), fenceTestProject, 3)
	watchAdmission.Store(true)
	release()
	requireFenceRefusal(t, "the conditional edit once the fence stands at 3", testwait.Receive(t, "the conditional edit", edited),
		http.StatusConflict, contracts.StaleEpochCode, "")
	seen := testwait.Receive(t, "the seam after the conditional edit's admission", atAdmission)
	if seen.err != nil {
		t.Fatalf("read the document's conditional edit queue at the seam after its admission: %v", seen.err)
	}
	if seen.rows != 0 {
		t.Errorf("at the seam after its admission, the document's conditional edit queue holds %d rows of the edit made under the raise, want none: the admission was stored after the raise", seen.rows)
	}
	if text := readDocumentPrecondition(t, rig.handler, notes).Markdown; text != "before\n" {
		t.Errorf("the refused edit left the document %q, want %q as before it", text, "before\n")
	}
	if rows := queued(); rows != 0 {
		t.Errorf("the refused admission left %d rows of the document's conditional edit queue, want none", rows)
	}
	rig.requireChecksCounted(t, "the refused conditional edit", checks, map[string]int64{"request/passed": 1, "transaction/stale_epoch": 1})
	checks = rig.checkCounts(t)
	wantStatus(t, "the daemon's conditional edit at the fence", rig.serve(edit(t, 3, "before", "control")), http.StatusOK)
	rig.requireChecksCounted(t, "the daemon's conditional edit at the fence", checks,
		map[string]int64{"request/passed": 1, "transaction/passed": 2})

	create := func(t *testing.T, title string, epoch int64) *http.Request {
		t.Helper()
		return rig.daemonWrite(t, http.MethodPost, "/api/v1/issues", epoch, map[string]any{
			"project": fenceTestProject, "title": title, "force": true, "actor": daemon,
		})
	}
	recorded := func(key string) int64 {
		t.Helper()
		return countRows(t, rig.database, `select count(*) from related_checks where source_issue_key = $1`, key)
	}
	gated := func(key string) int64 {
		t.Helper()
		return countRows(t, rig.database, `select count(*) from near_copy_checks where issue_key = $1`, key)
	}
	suggested := func(key string) int64 {
		t.Helper()
		return countRows(t, rig.database, `select count(*) from write_suggestions where source_issue_key = $1`, key)
	}
	awaitBackgroundWrites(t, rig.served)
	checks = rig.checkCounts(t)
	control := createdIssue(t, "the daemon's create at the fence", rig.serve(create(t, "A create whose check is recorded", 3)))
	if rows := recorded(control.Key); rows != 1 {
		t.Fatalf("the daemon's create at the fence left %d related_checks rows of %s, want its check's one", rows, control.Key)
	}
	if rows := gated(control.Key); rows != 1 {
		t.Fatalf("the daemon's create at the fence left %d near_copy_checks rows of %s, want the gate's one", rows, control.Key)
	}
	rig.requireChecksCounted(t, "the daemon's create at the fence", checks, map[string]int64{"request/passed": 1, "transaction/passed": 3})
	awaitBackgroundWrites(t, rig.served)
	checks = rig.checkCounts(t)
	raiseServer, raisePID := rig.oneConnectionServer(t)
	reached, release = rig.step.arm(t)
	created := rig.sent(create(t, "A create whose check a raise overtakes", 3))
	testwait.Receive(t, "the create's transaction to hold the gate", reached)
	raise := sentThrough(raiseServer, rig.raiseBy(t, "v1", fenceTestProject, 4))
	awaitFenceLockWait(t, rig.database, raisePID, legion.FenceGateNamespace, "the raise to 4 while the create's transaction holds the gate", raise)
	release()
	answered := testwait.Receive(t, "the create", created)
	var offered struct {
		Advice struct {
			Suggestions struct {
				Related []json.RawMessage `json:"related"`
			} `json:"suggestions"`
		} `json:"advice"`
	}
	if err := json.Unmarshal(answered.Body.Bytes(), &offered); err != nil || len(offered.Advice.Suggestions.Related) == 0 {
		t.Fatalf("the create a raise overtakes answered %s, want the related issues it offered, whose record the raise must refuse", answered.Body.String())
	}
	overtaken := createdIssue(t, "the create a raise overtakes", answered)
	requireFenceAnswer(t, "the raise to 4", testwait.Receive(t, "the raise to 4", raise), fenceTestProject, 4)
	if rows := recorded(overtaken.Key); rows != 0 {
		t.Errorf("the record of %s's check committed %d related_checks rows after the raise to 4 returned, want none", overtaken.Key, rows)
	}
	if rows := suggested(overtaken.Key); rows != 0 {
		t.Errorf("the record of what %s's create offered committed %d write_suggestions rows after the raise to 4 returned, want none", overtaken.Key, rows)
	}
	if rows := gated(overtaken.Key); rows != 0 {
		t.Errorf("the near-copy gate's record of %s committed %d near_copy_checks rows after the raise to 4 returned, want none", overtaken.Key, rows)
	}
	awaitBackgroundWrites(t, rig.served)
	rig.requireChecksCounted(t, "the create a raise overtakes", checks,
		map[string]int64{"request/passed": 1, "transaction/passed": 1, "transaction/stale_epoch": 3})

	checks = rig.checkCounts(t)
	raiseServer, raisePID = rig.oneConnectionServer(t)
	reached, release = rig.step.arm(t)
	created = rig.sent(create(t, "A create whose records are retried behind a raise", 4))
	testwait.Receive(t, "the create's transaction to hold the gate", reached)
	raiseHolds, commitRaise := rig.raise.arm(t)
	raise = sentThrough(raiseServer, rig.raiseBy(t, "v1", fenceTestProject, 5))
	awaitFenceLockWait(t, rig.database, raisePID, legion.FenceGateNamespace, "the raise to 5 while the create's transaction holds the gate", raise)
	release()
	testwait.Receive(t, "the raise to 5 to hold the gate", raiseHolds)
	retried := createdIssue(t, "the create whose records are retried", testwait.Receive(t, "the create", created))
	commitRaise()
	requireFenceAnswer(t, "the raise to 5", testwait.Receive(t, "the raise to 5", raise), fenceTestProject, 5)
	awaitBackgroundWrites(t, rig.served)
	if rows := recorded(retried.Key); rows != 0 {
		t.Errorf("the retried record of %s's check committed %d related_checks rows after the raise to 5 returned, want none", retried.Key, rows)
	}
	if rows := gated(retried.Key); rows != 0 {
		t.Errorf("the near-copy gate's retried record of %s committed %d near_copy_checks rows after the raise to 5 returned, want none", retried.Key, rows)
	}
	if rows := suggested(retried.Key); rows != 0 {
		t.Errorf("the record of what %s's create offered committed %d write_suggestions rows after the raise to 5 returned, want none", retried.Key, rows)
	}
	rig.requireChecksCounted(t, "the create whose records are retried", checks,
		map[string]int64{"request/passed": 1, "transaction/passed": 1, "transaction/stale_epoch": 2})
}

// TestAKeyedDaemonWriteKeepsItsCommitMark: with FENCEA's fence at 2, a keyed
// write of FENCEA's daemon at FENCEA/2 at /api/v2 is stored, and its key is marked committed in its
// own transaction (markRequestKeyCommitted, the commit mark the transaction takes after the fence's
// step) with its answer kept; a repeat under the key is answered that answer, a replay, and runs no
// transaction.
func TestAKeyedDaemonWriteKeepsItsCommitMark(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	requireFenceAnswer(t, "the raise to 2", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
	const key, session = "a-keyed-daemon-write-at-the-fence", "ses-keyed-at-the-fence"
	checks := rig.checkCounts(t)
	first := wantStatus(t, "the keyed write at the fence", rig.serve(rig.publishRequest(t, fenceTestProject, 2, session, key)), http.StatusOK)
	if got := rig.tester(t, fenceTestProject); got != session {
		t.Fatalf("the keyed write stored the tester %q, want %q", got, session)
	}
	var status *int
	var committed bool
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select status, committed_at is not null from request_keys where idempotency_key = $1`, key).Scan(&status, &committed); err != nil {
		t.Fatalf("read the key's row: %v", err)
	}
	if !committed || status == nil || *status != http.StatusOK {
		t.Errorf("the key's row reads committed %v and status %v, want it marked committed with its 200 kept", committed, status)
	}
	repeat := wantStatus(t, "the repeat under the key", rig.serve(rig.publishRequest(t, fenceTestProject, 2, session, key)), http.StatusOK)
	if !replayed(repeat) || repeat.Body.String() != first.Body.String() {
		t.Errorf("the repeat under %s answered %s (replayed %v), want the first answer replayed, %s", key, repeat.Body.String(), replayed(repeat), first.Body.String())
	}
	rig.requireChecksCounted(t, "the keyed write and its repeat", checks, map[string]int64{"request/passed": 2, "transaction/passed": 1})
}

// TestAStaleEpochAtCommitIsAnsweredOnce: a keyed daemon write whose commit the fence refuses
// answers 409 STALE_EPOCH once and runs its handler once. FENCEA's daemon publishes its role
// holders at FENCEA/2 under an Idempotency-Key (PUT /api/v2/issues/{key}/role-holder-set, whose
// handler writes in one transaction); held after the first check, before the keyed layer claims
// the key, the fence is raised from 2 to 3, so the write's transaction is refused at its commit.
// The refusal is the handler's error and no conflict PostgreSQL returned (40001, 40P01), so the
// write attempts do not run the handler again (writeAttempts), however soon another attempt could
// start: the write answers 409 STALE_EPOCH, the key keeps that answer and no commit mark, nothing
// of the write is stored, and the fence counts one transaction refused, one for each run of the
// handler, each of which commits once.
func TestAStaleEpochAtCommitIsAnsweredOnce(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	rig.served.writeAttemptDelay = func() time.Duration { return 0 }
	requireFenceAnswer(t, "the raise to 2", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
	const key, session = "a-keyed-daemon-write-refused-at-its-commit", "ses-refused-at-its-commit"
	checks := rig.checkCounts(t)
	reached, release := rig.check.arm(t)
	written := rig.sent(rig.publishRequest(t, fenceTestProject, 2, session, key))
	testwait.Receive(t, "the keyed write to pass the first check", reached)
	requireFenceAnswer(t, "the raise to 3 while the keyed write is held", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 3)), fenceTestProject, 3)
	release()
	requireFenceRefusal(t, "the keyed write once the fence stands at 3", testwait.Receive(t, "the keyed write", written),
		http.StatusConflict, contracts.StaleEpochCode, "")
	if got := rig.tester(t, fenceTestProject); got != "" {
		t.Errorf("the refused keyed write stored the tester %q, want none", got)
	}
	var status *int
	var committed bool
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select status, committed_at is not null from request_keys where idempotency_key = $1`, key).Scan(&status, &committed); err != nil {
		t.Fatalf("read the key's row: %v", err)
	}
	if committed || status == nil || *status != http.StatusConflict {
		t.Errorf("the key's row reads committed %v and status %v, want no commit mark and its 409 kept", committed, status)
	}
	rig.requireChecksCounted(t, "the keyed write refused at its commit", checks,
		map[string]int64{"request/passed": 1, "transaction/stale_epoch": 1})
}

// TestTheFenceStepRefusesAnotherIsolationLevel: on a server pool each of whose connections starts
// its transactions at REPEATABLE READ (default_transaction_isolation, set on each connection the
// pool hands out once the rig has filed its issues, since an issue's create runs triggers that
// take only READ COMMITTED), with FENCEA's fence at 2 and every write at FENCEA/2:
//
//   - a write whose transaction names no level and writes (PUT /api/v1/issues/{key}/role-holders)
//     is refused at its step: 500, counted isolation, and nothing of it stored;
//   - a write whose transaction names no level and only reads (the release of a claim the issue
//     does not hold, which commits a transaction that changed nothing) commits as it would with no
//     fence, counted nowhere;
//   - a write whose transaction names READ COMMITTED (a status PATCH, writeIssue) is stored and
//     counted passed, so the step judges the transaction's own level, not the database's.
func TestTheFenceStepRefusesAnotherIsolationLevel(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	// A pool of its own, each connection of which, once atRepeatable is set, has its default level
	// set to REPEATABLE READ as the pool hands it out.
	var atRepeatable atomic.Bool
	repeatable := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.PrepareConn = func(ctx context.Context, conn *pgx.Conn) (bool, error) {
			if !atRepeatable.Load() {
				return true, nil
			}
			if _, err := conn.PgConn().Exec(ctx, `set default_transaction_isolation = 'repeatable read'`).ReadAll(); err != nil {
				return false, err
			}
			return true, nil
		}
	})
	rig := newFenceRigOn(t, testServerOptions{store: repeatable})
	atRepeatable.Store(true)
	var level string
	if err := repeatable.Pool.QueryRow(context.Background(), `show transaction_isolation`).Scan(&level); err != nil || level != "repeatable read" {
		t.Fatalf("a connection of the server's pool starts at %q (%v), want repeatable read", level, err)
	}
	requireFenceAnswer(t, "the raise to 2", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
	issue := rig.issues[fenceTestProject]
	checks := rig.checkCounts(t)

	requireFenceRefusal(t, "the role holders written at REPEATABLE READ",
		rig.serve(rig.publishRequest(t, fenceTestProject, 2, "ses-written-at-repeatable-read", "")), http.StatusInternalServerError, apicode.InternalError.Name(), "")
	if got := rig.tester(t, fenceTestProject); got != "" {
		t.Errorf("the refused write stored the tester %q, want none", got)
	}
	rig.requireChecksCounted(t, "the write at REPEATABLE READ", checks, map[string]int64{"request/passed": 1, "transaction/isolation": 1})

	checks = rig.checkCounts(t)
	wantStatus(t, "the release of a claim the issue does not hold, at REPEATABLE READ",
		rig.serve(rig.daemonWrite(t, http.MethodDelete, "/api/v1/issues/"+issue+"/claim", 2, map[string]any{"actor": daemonSessionOf(fenceTestProject)})), http.StatusOK)
	rig.requireChecksCounted(t, "the read-only transaction at REPEATABLE READ", checks, map[string]int64{"request/passed": 1})

	checks = rig.checkCounts(t)
	wantStatus(t, "the status PATCH at READ COMMITTED",
		rig.serve(rig.daemonWrite(t, http.MethodPatch, "/api/v1/issues/"+issue, 2, map[string]any{"status": "in_progress", "actor": daemonSessionOf(fenceTestProject)})), http.StatusOK)
	var status string
	if err := rig.database.Pool.QueryRow(context.Background(), `select status from issues where key = $1`, issue).Scan(&status); err != nil || status != "in_progress" {
		t.Errorf("the PATCH at READ COMMITTED left %s %q (%v), want in_progress", issue, status, err)
	}
	rig.requireChecksCounted(t, "the write at READ COMMITTED", checks, map[string]int64{"request/passed": 1, "transaction/passed": 1})
}

// TestARefusedDocumentWriteLeavesItsRoom: a document of FENCEA's issue whose
// room is live, with a browser connected to it (connectBrowserPeer) whose typed paragraph the room
// has stored and no settlement has versioned (the settle delay is an hour). An upload of the
// document by FENCEA's daemon at FENCEA/2 passes the first check and is held there
// (afterFenceCheck), the fence is raised to 3, and released, the upload writes the document on its
// room's own fork, its commit advances the room's cursor through the versions it appended (docs'
// Ledger.takeRoomCursors), and its transaction is refused at its step before its COMMIT: the upload
// answers 409 STALE_EPOCH, and the room is as it was, the text it and the browser hold, its stored
// updates and its owed settlements, and no room failed (the document service logs each failure,
// failRoomLocked). A paragraph the browser types next is stored, which the append gate admits only
// from a room whose cursor stands at the durable head, and an upload at FENCEA/3 is applied: the room
// and the browser show it, and still no room failed.
func TestARefusedDocumentWriteLeavesItsRoom(t *testing.T) {
	t.Parallel()
	// The document service's line for each room that fails (docs' failRoomLocked), which it writes
	// before the failing call returns.
	const roomFailed = "dispatch: a document room failed"
	logs := &storetest.LockedLog{}
	// An hour, so no settlement versions the document while the test reads it.
	rig := newFenceRigOn(t, testServerOptions{settle: time.Hour, documentSocket: true, documentLogger: slog.New(slog.NewTextHandler(logs, nil))})
	documents, ok := rig.deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the rig's document service is %T, which holds no rooms to read", rig.deps.Docs)
	}
	requireFenceAnswer(t, "the raise to 2", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
	issuePath := "/api/v1/issues/" + rig.issues[fenceTestProject]
	notes := uploadDocument(t, rig.handler, issuePath, "notes.md", "Written before the refusal.\n").Artifact.ID
	upload := func(t *testing.T, epoch int64, content string) *http.Request {
		t.Helper()
		return rig.daemonWrite(t, http.MethodPost, issuePath+"/artifacts", epoch, map[string]any{
			"name": "notes.md", "content": content, "actor": daemonSessionOf(fenceTestProject),
		})
	}
	// storedHistory is what the store holds of the document beside its versions: its stored updates,
	// by count and head, and the settlements it owes.
	type storedHistory struct{ updates, head, owed int64 }
	stored := func() storedHistory {
		t.Helper()
		var history storedHistory
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select count(*), coalesce(max(version), 0), (select count(*) from doc_settlements_pending where artifact_id = $1)
			from doc_updates where artifact_id = $1`, notes).Scan(&history.updates, &history.head, &history.owed); err != nil {
			t.Fatalf("read the stored history of %s: %v", notes, err)
		}
		return history
	}
	liveText := func() string {
		t.Helper()
		text, err := documents.Text(context.Background(), notes)
		if err != nil {
			t.Fatalf("read the live document %s: %v", notes, err)
		}
		return text
	}
	requireNoRoomFailed := func(when string) {
		t.Helper()
		if failed := logs.Lines(roomFailed); failed != "" {
			t.Fatalf("%s, a document room failed:\n%s", when, failed)
		}
	}

	peer := connectBrowserPeer(t, documents, notes)
	seeded := stored()
	peer.appendParagraph(t, "Typed before the refusal.")
	before := testwait.Until(t, "the room to store the browser's paragraph (the stored history last read)", func() (storedHistory, bool) {
		history := stored()
		return history, history.head > seeded.head
	})
	text := liveText()
	if !strings.Contains(text, "Typed before the refusal.") {
		t.Fatalf("the live document reads %q, want the browser's paragraph in it", text)
	}
	peer.barrier(t)
	browserText := renderDocument(t, peer.doc)

	awaitBackgroundWrites(t, rig.served)
	checks := rig.checkCounts(t)
	reached, release := rig.check.arm(t)
	refused := rig.sent(upload(t, 2, "Uploaded by a deposed daemon.\n"))
	testwait.Receive(t, "the upload to pass the first check", reached)
	requireFenceAnswer(t, "the raise to 3 while the upload is held", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 3)), fenceTestProject, 3)
	release()
	requireFenceRefusal(t, "the upload once the fence stands at 3", testwait.Receive(t, "the held upload", refused),
		http.StatusConflict, contracts.StaleEpochCode, "")
	requireNoRoomFailed("once the upload was refused at its step")
	if got := liveText(); got != text {
		t.Errorf("the refused upload left the live document %q, want %q as before it", got, text)
	}
	if got := stored(); got != before {
		t.Errorf("the refused upload left the stored history %+v, want %+v as before it", got, before)
	}
	peer.barrier(t)
	if got := renderDocument(t, peer.doc); got != browserText {
		t.Errorf("the refused upload left the browser's document %q, want %q as before it", got, browserText)
	}
	awaitBackgroundWrites(t, rig.served)
	rig.requireChecksCounted(t, "the refused upload", checks, map[string]int64{"request/passed": 1, "transaction/stale_epoch": 1})

	peer.appendParagraph(t, "Typed after the refusal.")
	testwait.Until(t, "the room to store the paragraph typed after the refusal, or to fail (the stored history last read)", func() (storedHistory, bool) {
		history := stored()
		return history, history.head > before.head || logs.Lines(roomFailed) != ""
	})
	requireNoRoomFailed("once the browser typed after the refusal")

	const uploaded = "Uploaded at the raised fence."
	wantStatus(t, "the upload at FENCEA/3", rig.serve(upload(t, 3, uploaded+"\n")), http.StatusCreated)
	waitForLiveText(t, documents, notes, uploaded)
	peer.barrier(t)
	if got := renderDocument(t, peer.doc); !strings.Contains(got, uploaded) {
		t.Errorf("the browser's document reads %q after the upload at FENCEA/3, want %q in it", got, uploaded)
	}
	requireNoRoomFailed("once the upload at FENCEA/3 was applied")
}
