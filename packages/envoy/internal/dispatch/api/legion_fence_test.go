package api

// legion_fence_test.go holds the Legion fence's request check and its raise and read routes
// (dispatch://INFRA-7307, legion_fence.go) to what the spec's R1 and R2 say of them.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheLegionEpochHeaderParses holds parseLegionEpoch to the header's grammar (plan C3), one row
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

// The projects of the raise's tests beside fenceTestProject (the plan's P): fenceOtherProject, the
// plan's Q, which has a daemon of its own, and fencePrivateProject, which a test makes private,
// owned by brokerTestPerson.
const (
	fenceOtherProject   = "FENCEB"
	fencePrivateProject = "FENCEP"
)

// fenceVersions are the two mounts of the raise and the read.
var fenceVersions = [...]string{"v1", "v2"}

// fenceOutcomes are the outcomes legionFenceRaisesMetric counts (plan C12).
var fenceOutcomes = []string{"raised", "unchanged", "busy", "not_checked", "refused", "input"}

// raiseGateLike is the raise's statement that takes its project's gate exclusively
// (legion.RaiseFence) as a LIKE pattern of pg_stat_activity's query: a backend that waits on a lock
// while it runs it is a raise waiting for the gate. A daemon write's step takes the gate with
// pg_advisory_xact_lock_shared, and the activation lock is pg_advisory_xact_lock_shared($1, $2), so
// neither matches.
const raiseGateLike = "%pg_advisory_xact_lock($1, hashtext($2::text))%"

// registrationLike is earlierBuildAdmit as such a LIKE pattern: a registration of an earlier build
// waiting for the fence's activation lock in the trigger, whose own statements pg_stat_activity
// does not show.
const registrationLike = "%insert into server_processes%"

// earlierBuildAdmit is how the release before the fence registers its process, and writes its row
// again after a lapse or a prune (that release's processes.admit): it names no fence_protocol, so
// the row reads the column's default, 0, and the migration's trigger judges it. Its other columns
// are that release's own: owner_lock_protocol and legion_state_intake 1, commit c0. $1 is the
// instance.
const earlierBuildAdmit = `
	insert into server_processes (instance, commit, dashboard_build, signing_keys,
		schema_version, schema_creatable, embedder_identity, file_store, owner_lock_protocol,
		legion_state_intake)
	values ($1, 'c0', 'build-c0', '{}', 0, 0, '', false, 1, 1)
	on conflict (instance) do update set heartbeat_at = now()`

// fenceBarrier is one of the server's fence hooks (afterFenceGate, afterRaiseGate) as a test holds
// it: the next call that reaches the hook once the test arms it waits there until the test
// releases it, and every other call passes.
type fenceBarrier struct{ armed atomic.Pointer[fenceHold] }

// fenceHold is one armed hold: reached closes once a call waits at the hook, and release lets it
// go on.
type fenceHold struct {
	reached chan struct{}
	release <-chan struct{}
}

// pass is the hook the server calls.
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

// fenceRig is the raise's tests' server: the broker-token rig with DISPATCH_LEGION_STATUS_SCOPE on,
// FENCEA and FENCEB, each with one issue and its own daemon's broker token (fenceDaemonToken,
// fenceDaemonTokenOf), the fence's counters on a registry of the rig's own, and the server's two
// barriers: step in afterFenceGate, which holds a daemon write's transaction once its step holds
// the gate shared and has passed, before its COMMIT, and raise in afterRaiseGate, which holds a
// raise once it holds the gate exclusively, before it writes the fence and commits.
type fenceRig struct {
	*brokerTokenRig
	caller      *brokerCaller
	registry    *metrics.Registry
	step, raise *fenceBarrier
	issues      map[string]string
}

func newFenceRig(t *testing.T) *fenceRig {
	t.Helper()
	rig := &fenceRig{
		caller: newBrokerCaller(t), registry: metrics.New(),
		step: &fenceBarrier{}, raise: &fenceBarrier{}, issues: map[string]string{},
	}
	rig.brokerTokenRig = newBrokerTokenRigOn(t, testServerOptions{
		legionStatusScope: true, metrics: rig.registry,
		afterFenceGate: rig.step.pass, afterRaiseGate: rig.raise.pass,
	})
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

// sent serves request on a goroutine of its own and answers the channel its answer arrives on.
func (rig *fenceRig) sent(request *http.Request) <-chan *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.serve(request) }()
	return answered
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

// earlierFenceBuilds counts the rows of server_processes at fence_protocol 0.
func (rig *fenceRig) earlierFenceBuilds(t *testing.T) int {
	t.Helper()
	var rows int
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select count(*) from server_processes where fence_protocol = 0`).Scan(&rows); err != nil {
		t.Fatalf("count the server processes at fence_protocol 0: %v", err)
	}
	return rows
}

// raiseCounts is each outcome's count of legionFenceRaisesMetric, read off the registry's /metrics
// as a scrape reads it; an outcome no raise has reached is absent, which reads as 0.
func (rig *fenceRig) raiseCounts(t *testing.T) map[string]int64 {
	t.Helper()
	counts := map[string]int64{}
	for line := range strings.Lines(scrape(t, rig.registry)) {
		rest, ok := strings.CutPrefix(line, legionFenceRaisesMetric+`{outcome="`)
		if !ok {
			continue
		}
		outcome, value, ok := strings.Cut(strings.TrimSpace(rest), `"} `)
		count, err := strconv.ParseInt(value, 10, 64)
		if !ok || err != nil {
			t.Fatalf("read the sample %q of %s: %v", line, legionFenceRaisesMetric, err)
		}
		counts[outcome] = count
	}
	return counts
}

// requireRaisesCounted fails unless legionFenceRaisesMetric moved from before by moved, outcome by
// outcome (row 21): by one for each raise the raise rows judged, and by nothing for a keyed repeat,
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

// awaitLockWait waits until a backend of database waits on a lock while its statement matches like
// (storetest.CountLockWaits), for a lock the server under test holds and the test cannot hold a
// transaction of: what names the call that waits, and answered is where its answer arrives, which
// fails the test when it comes first, since that call never waited.
func awaitLockWait[T any](t *testing.T, database *store.Store, what, like string, answered <-chan T) {
	t.Helper()
	testwait.Until(t, what+" to wait on its lock (the waiting backends last counted)", func() (int, bool) {
		select {
		case answer := <-answered:
			t.Fatalf("%s answered %v and never waited on its lock", what, describeAnswer(answer))
		default:
		}
		waiting, err := storetest.CountLockWaits(context.Background(), database, like)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})
}

// awaitQueuedBehind waits until a backend queues behind a lock holder's transaction owns, counted
// through holder's own connection as storetest.WaitForLockWaiters counts them, and fails the test
// when answered gives what names the call that should queue an answer first.
func awaitQueuedBehind[T any](t *testing.T, holder pgx.Tx, what string, answered <-chan T) {
	t.Helper()
	testwait.Until(t, what+" to queue behind the held lock (the backends last counted)", func() (int, bool) {
		select {
		case answer := <-answered:
			t.Fatalf("%s answered %v and never queued behind the held lock", what, describeAnswer(answer))
		default:
		}
		waiting, err := storetest.LockWaiters(context.Background(), holder)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})
}

// describeAnswer is a call's answer as a failure names it: an HTTP answer's status and body.
func describeAnswer(answer any) string {
	if response, ok := answer.(*httptest.ResponseRecorder); ok {
		return fmt.Sprintf("%d %s", response.Code, response.Body.String())
	}
	return fmt.Sprint(answer)
}

// requireSQLState fails unless err is a refusal of Postgres with SQLSTATE state.
func requireSQLState(t *testing.T, what string, err error, state string) *pgconn.PgError {
	t.Helper()
	var refusal *pgconn.PgError
	if !errors.As(err, &refusal) || refusal.Code != state {
		t.Fatalf("%s: %v, want SQLSTATE %s", what, err, state)
	}
	return refusal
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

// TestOnlyTheProjectsDaemonRaisesItsFence (c-raise, row 8): with FENCEA's fence at 2, raised by its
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

// TestARaiseInputIsAWholeNumber (c-raise, row 9): an epoch of 0, -1, 1.5 or "x" is 400 FENCE_INPUT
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

// TestARaiseAtOrBelowTheFenceAnswersAtOnce (c-raise, row 10): a raise to the fence's own epoch and
// one below it each answer 200 with the fence as it stands, change nothing and count unchanged, at
// both versions, in two states. First while an epoch-2 transaction of FENCEA's daemon holds the
// gate, held at afterFenceGate: each raise answers while that transaction still holds it, so it
// never waited for the gate, where it would have waited until the transaction ended or answered
// 503 FENCE_BUSY at its bound. Then with the fence row seeded directly beside a server_processes row
// of a build that does not check the fence (fence_protocol 0), which would answer a raise above the
// fence 503 FENCE_NOT_CHECKED: the process row is seeded first, since the migration's trigger
// refuses a row at 0 once any fence row exists, and the fence row after it.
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
		t.Fatalf("server_processes holds %d rows at fence_protocol 0, want the one seeded", rows)
	}
	atOrBelow("beside a process at fence_protocol 0", rig.fence(t, fenceTestProject))
	rig.requireRaisesCounted(t, before, map[string]int64{"unchanged": 8})
}

// TestARaiseWaitsForATransactionThatHoldsTheGate (c-raise, rows 11 and 13), at both versions. Row
// 11: a transaction of FENCEA's daemon's write at the fence's epoch, held at afterFenceGate once its
// step holds the gate shared, makes a raise to the next epoch wait on the gate (the raise's gate
// statement waits on a lock while the transaction is held, and the raise has not answered); once
// released, the transaction commits, and only then does the raise answer 200 at the new epoch: the
// write's tester is stored when the raise answers. Row 13: the same, with the held transaction
// rolled back after its step by a fault the rig injects: while it is held, a repeat's take-over of
// its Idempotency-Key is written as the keyed layer writes one (request_keys' attempt moved on, its
// lease renewed), so the commit mark, which the transaction takes after the fence's step, finds the
// key no longer its own and rolls the transaction back before its COMMIT (errRequestKeyTakenOver,
// 409 KEY_IN_FLIGHT). The raise answers once that rollback is done, and nothing of the write is
// stored. The negative control (c-raise): with the raise's gate taken out of legion.RaiseFence, the
// raise answers while the transaction holds the gate, and the wait for its lock wait fails.
func TestARaiseWaitsForATransactionThatHoldsTheGate(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	epoch := int64(1)
	requireFenceAnswer(t, "the raise to 1", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, epoch)), fenceTestProject, epoch)
	before := rig.raiseCounts(t)
	// held sends the daemon's write at the fence's epoch under key, holds its transaction at the
	// gate, and sends the raise to the next epoch at version, which it waits to see waiting on the
	// gate. It answers the write's and the raise's answers, and the hold's release.
	held := func(version, session, key string) (write, raise <-chan *httptest.ResponseRecorder, release func()) {
		t.Helper()
		reached, release := rig.step.arm(t)
		write = rig.sent(rig.publishRequest(t, fenceTestProject, epoch, session, key))
		testwait.Receive(t, fmt.Sprintf("%s: the epoch-%d write's transaction to hold the gate", version, epoch), reached)
		raise = rig.sent(rig.raiseBy(t, version, fenceTestProject, epoch+1))
		awaitLockWait(t, rig.database, fmt.Sprintf("%s: the raise to %d while the epoch-%d transaction holds the gate", version, epoch+1, epoch), raiseGateLike, raise)
		if fence := rig.fence(t, fenceTestProject); fence.Epoch != epoch {
			t.Fatalf("%s: the waiting raise left the fence %s, want it at %d until the transaction ends", version, describeFence(fence), epoch)
		}
		return write, raise, release
	}
	committed := ""
	for _, version := range fenceVersions {
		session := "ses-committed-" + version
		write, raise, release := held(version, session, "")
		release()
		requireFenceAnswer(t, version+": the raise once the transaction ends", testwait.Receive(t, version+": the raise", raise), fenceTestProject, epoch+1)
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

// TestARaiseGivesUpAfterFiveSeconds (c-raise, row 12): an epoch-2 transaction of FENCEA's daemon
// held at afterFenceGate past the raise's bound makes a raise to 3 wait on the gate and then answer
// 503 FENCE_BUSY with Retry-After: 1, no sooner than legion.RaiseLockTimeout after it was sent, at
// both versions; the fence stays at 2, and the held write commits once released.
func TestARaiseGivesUpAfterFiveSeconds(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	requireFenceAnswer(t, "the raise to 2", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 2)), fenceTestProject, 2)
	stood := rig.fence(t, fenceTestProject)
	before := rig.raiseCounts(t)
	for _, version := range fenceVersions {
		reached, release := rig.step.arm(t)
		write := rig.sent(rig.publishRequest(t, fenceTestProject, 2, "ses-held-past-the-bound-"+version, ""))
		testwait.Receive(t, version+": the epoch-2 write's transaction to hold the gate", reached)
		sent := time.Now()
		raise := rig.sent(rig.raiseBy(t, version, fenceTestProject, 3))
		awaitLockWait(t, rig.database, version+": the raise to 3 while the epoch-2 transaction holds the gate", raiseGateLike, raise)
		busy := testwait.Receive(t, version+": the raise to 3", raise)
		waited := time.Since(sent)
		requireFenceRefusal(t, version+": the raise to 3 past its bound", busy, http.StatusServiceUnavailable, contracts.FenceBusyCode, "1")
		if waited < legion.RaiseLockTimeout {
			t.Errorf("%s: the raise answered FENCE_BUSY %v after it was sent, before its lock wait's bound of %v", version, waited, legion.RaiseLockTimeout)
		}
		requireSameFence(t, version+": the fence after FENCE_BUSY", answerLegionFence(rig.fence(t, fenceTestProject)), stood)
		release()
		if response := testwait.Receive(t, version+": the held write", write); response.Code != http.StatusOK {
			t.Fatalf("%s: the held write answered %d %s, want 200 once released", version, response.Code, response.Body.String())
		}
	}
	rig.requireRaisesCounted(t, before, map[string]int64{"busy": 2})
}

// TestARaiseWaitsForEveryProcessToCheckTheFence (c-raise, row 14): while server_processes holds a
// row of a build that does not check the fence (fence_protocol 0), live, lapsed past the live
// window, and silent past the prune age but not yet pruned, a raise to a higher epoch answers 503
// FENCE_NOT_CHECKED with Retry-After: 30, naming the process's instance and build, at both versions,
// and the fence stays at 0. Once the row is deleted, a raise is taken at each version.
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
			what := version + ": a raise to 1 beside " + state.name + " at fence_protocol 0"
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

// TestNoEarlierBuildRegistersOnceAFenceStands (c-raise, rows 15 and 16) holds the migration's
// trigger on server_processes (legion_fence_activation), which judges a row of a build that does
// not check the fence (fence_protocol 0) as that build registers it (earlierBuildAdmit).
//
// Row 15: with no fence, such a registration at REPEATABLE READ is refused LF001 whatever the
// fences, and at READ COMMITTED it is admitted. With FENCEA's fence at 1, a new process's
// registration is refused LF002, its message naming the fence, and so are the re-admission of the
// pruned instance and that of a lapsed row still in the registry through the same insert … on
// conflict do update; the lapsed row is left as it was. This build's registration (fence_protocol 1)
// beside the fence is admitted.
//
// Row 16, both orders, at both versions, each from a fence of 0. The registration first: its
// transaction, open after its insert, holds the activation lock exclusively, so the raise to 1,
// which takes it shared, queues behind it, and once the registration commits it answers 503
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
	requireSQLState(t, "a registration at fence_protocol 0 at REPEATABLE READ, with no fence", err, legion.SQLStateActivationIsolation)
	_ = repeatable.Rollback(ctx)
	pruned := uuid.NewString()
	if _, err := rig.database.Pool.Exec(ctx, earlierBuildAdmit, pruned); err != nil {
		t.Fatalf("a registration at fence_protocol 0 at READ COMMITTED, with no fence: %v, want it admitted", err)
	}
	seedExec(t, rig.database, "the earlier build's row pruned", `delete from server_processes where instance = $1`, pruned)

	requireFenceAnswer(t, "the raise to 1", rig.serve(rig.raiseBy(t, "v1", fenceTestProject, 1)), fenceTestProject, 1)
	_, err = rig.database.Pool.Exec(ctx, earlierBuildAdmit, uuid.NewString())
	if refusal := requireSQLState(t, "a new registration at fence_protocol 0 beside a fence", err, legion.SQLStateActivationBesideAFence); !strings.Contains(refusal.Message, fenceTestProject) {
		t.Errorf("the refusal %q does not name the fence of %s", refusal.Message, fenceTestProject)
	}
	_, err = rig.database.Pool.Exec(ctx, earlierBuildAdmit, pruned)
	requireSQLState(t, "the re-admission of a pruned instance at fence_protocol 0 beside a fence", err, legion.SQLStateActivationBesideAFence)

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
	requireSQLState(t, "the re-admission of a lapsed row at fence_protocol 0 beside a fence", err, legion.SQLStateActivationBesideAFence)
	var after time.Time
	if err := rig.database.Pool.QueryRow(ctx, `select heartbeat_at from server_processes where instance = $1`, lapsed).Scan(&after); err != nil || !after.Equal(heartbeat) {
		t.Errorf("the refused re-admission left the lapsed row's heartbeat %v (%v), want it as it was, %v", after, err, heartbeat)
	}
	seedExec(t, rig.database, "the lapsed row pruned", `delete from server_processes where instance = $1`, lapsed)
	checking := uuid.NewString()
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into server_processes (instance, commit, owner_lock_protocol, legion_state_intake, fence_protocol)
		values ($1, 'c1', 1, 1, $2)`, checking, processes.FenceProtocol); err != nil {
		t.Fatalf("this build's registration beside a fence: %v, want it admitted", err)
	}
	seedExec(t, rig.database, "this build's row deregistered", `delete from server_processes where instance = $1`, checking)

	for _, version := range fenceVersions {
		seedExec(t, rig.database, version+": a fence of 0", `delete from legion_fences`)
		registration, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("%s: begin the registration: %v", version, err)
		}
		first := uuid.NewString()
		if _, err := registration.Exec(ctx, earlierBuildAdmit, first); err != nil {
			_ = registration.Rollback(ctx)
			t.Fatalf("%s: the registration at fence_protocol 0 with no fence: %v, want it admitted", version, err)
		}
		raise := rig.sent(rig.raiseBy(t, version, fenceTestProject, 1))
		awaitQueuedBehind(t, registration, version+": the raise to 1 behind the registration's activation lock", raise)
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
		registered := make(chan error, 1)
		go func() {
			_, err := rig.database.Pool.Exec(ctx, earlierBuildAdmit, uuid.NewString())
			registered <- err
		}()
		awaitLockWait(t, rig.database, version+": the registration behind the raise's activation lock", registrationLike, registered)
		release()
		requireFenceAnswer(t, version+": the raise ahead of the registration", testwait.Receive(t, version+": the raise", raise), fenceTestProject, 1)
		requireSQLState(t, version+": the registration behind the raise", testwait.Receive(t, version+": the registration", registered),
			legion.SQLStateActivationBesideAFence)
		if rows := rig.earlierFenceBuilds(t); rows != 0 {
			t.Fatalf("%s: %d rows at fence_protocol 0 stand beside the fence at 1: both committed", version, rows)
		}
	}
	rig.requireRaisesCounted(t, before, map[string]int64{"raised": 3, "not_checked": 2})
}

// TestARaiseOfOneProjectLeavesAnother (c-raise, rows 17 and 18), at both versions. Row 17: while a
// raise of FENCEA's fence is held at afterRaiseGate, holding FENCEA's gate exclusively and the
// activation lock shared, a raise of FENCEB's fence and a write of FENCEB's daemon at its new epoch
// both finish, and FENCEA's fence stays as it was until its own raise is released. Row 18: a raise
// of FENCEA's fence held at afterRaiseGate, and a raise to a lower epoch above the fence queued
// behind it on the gate: released, the fence is the held raise's, with its raised_at and raised_by,
// and the queued raise answers that fence, counted unchanged.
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
		reached, release := rig.raise.arm(t)
		highRaise := rig.sent(rig.raiseBy(t, version, fenceTestProject, high))
		testwait.Receive(t, fmt.Sprintf("%s: the raise to %d to hold the gate", version, high), reached)
		lowRaise := rig.sent(rig.raiseBy(t, other, fenceTestProject, low))
		awaitLockWait(t, rig.database, fmt.Sprintf("%s: the raise to %d behind the held raise to %d", other, low, high), raiseGateLike, lowRaise)
		release()
		highAnswer := requireFenceAnswer(t, fmt.Sprintf("%s: the raise to %d", version, high), testwait.Receive(t, version+": the held raise", highRaise), fenceTestProject, high)
		stood = rig.fence(t, fenceTestProject)
		requireSameFence(t, fmt.Sprintf("%s: the fence after the raise to %d", version, high), highAnswer, stood)
		lowAnswer := requireFenceAnswer(t, fmt.Sprintf("%s: the queued raise to %d", other, low), testwait.Receive(t, other+": the queued raise", lowRaise), fenceTestProject, high)
		requireSameFence(t, fmt.Sprintf("%s: the queued raise to %d", other, low), lowAnswer, stood)
	}
	rig.requireRaisesCounted(t, before, map[string]int64{"raised": 6, "unchanged": 2})
}

// TestTheFenceRead (c-raise, row 19): GET /projects/{key}/legion/fence at both versions answers
// epoch 0 with raised_at and raised_by null before any raise, and the raised fence after. A raise to
// 2 under a key at /api/v2, then a raise to 3: a repeat under that key answers the first call's
// answer, epoch 2, as a replay that counts nothing, and the GET answers 3. A read counts nothing of
// either counter.
//
// The read holds a private project to the callers that see it (access.Resolve, getLegionFence): its
// owner at a browser and a token of the owner that lists it read its fence; another person at a
// browser, a token of the owner that lists another project, and another project's daemon are each
// answered 404 PROJECT_NOT_FOUND, with the body of a key no project holds, as a write's project
// check answers a private project's object as one that does not exist (project_scope.go) and the
// going POST answers such a project (createGoingRequestFrom).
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
		missing := decodeBody[refusalAnswer](t, requireStatus(t, version+": the read of a project no row holds", read(version, "NOPE", ""), http.StatusNotFound))
		if missing.Code != apicode.ProjectNotFound.Name() {
			t.Fatalf("%s: the read of a project no row holds answered %+v, want 404 PROJECT_NOT_FOUND", version, missing)
		}
		for name, response := range map[string]*httptest.ResponseRecorder{
			"its owner at a browser":         read(version, fencePrivateProject, ""),
			"a token of its owner listing it": read(version, fencePrivateProject, listsIt),
		} {
			requireFenceAnswer(t, version+": "+name+" reading the private project's fence", response, fencePrivateProject, 0)
		}
		for name, response := range map[string]*httptest.ResponseRecorder{
			"another person at a browser": rig.serve(withPerson(brokerRequest(t, http.MethodGet,
				"/api/"+version+"/projects/"+fencePrivateProject+"/legion/fence", nil, "", ""), "bob")),
			"a token of its owner listing another project": read(version, fencePrivateProject, listsAnother),
			"FENCEB's daemon":                              read(version, fencePrivateProject, fenceDaemonTokenOf(fenceOtherProject)),
		} {
			hidden := decodeBody[refusalAnswer](t, requireStatus(t, version+": "+name+" reading the private project's fence", response, http.StatusNotFound))
			if hidden != missing {
				t.Errorf("%s: %s reading the private project's fence answered %+v, want the answer of a project no row holds, %+v", version, name, hidden, missing)
			}
		}
	}
	rig.requireRaisesCounted(t, before, map[string]int64{"raised": 2})
	if after := fenceCheckSamples(t, rig.registry); after != checks {
		t.Errorf("the reads and the raises moved %s:\nbefore %q\nafter  %q", legionFenceChecksMetric, checks, after)
	}
}

// requireStatus fails unless response is status, and answers it.
func requireStatus(t *testing.T, what string, response *httptest.ResponseRecorder, status int) *httptest.ResponseRecorder {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s answered %d %s, want %d", what, response.Code, response.Body.String(), status)
	}
	return response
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
