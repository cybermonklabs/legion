//go:build twobuild

package main

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// ───── one owner's writers across the two builds ───────────────────────────

// ownerLockPairing is the case the owner lock rows run, by the owner lock protocol the previous
// build registers (ownerLockPairingOf).
type ownerLockPairing int

const (
	// refusedPairing is a build whose publish and registration are refused at protocol 0.
	refusedPairing ownerLockPairing = iota + 1
	// sameProtocolPairing is a previous build at this tree's protocol (store.OwnerLockProtocol): its
	// writers take the owner lock first, as this build's do.
	sameProtocolPairing
)

func (p ownerLockPairing) String() string {
	switch p {
	case refusedPairing:
		return "a build refused at owner lock protocol 0"
	case sameProtocolPairing:
		return "a build at this tree's owner lock protocol"
	}
	return fmt.Sprintf("ownerLockPairing(%d)", int(p))
}

// ownerLockPairingOf classifies the protocol the previous build registers: 0 is refused and
// store.OwnerLockProtocol can serve beside this tree. Any other protocol fails the row.
func ownerLockPairingOf(protocol int) (ownerLockPairing, error) {
	switch protocol {
	case 0:
		return refusedPairing, nil
	case store.OwnerLockProtocol:
		return sameProtocolPairing, nil
	}
	return 0, fmt.Errorf("the previous build registers owner lock protocol %d, and the owner lock rows state a case only for 0 (refused) and %d (this tree's protocol)",
		protocol, store.OwnerLockProtocol)
}

// The pairing depends on the protocol, not the build's commit or the job that runs it.
func TestTheOwnerLockRowsDecideTheirCaseByThePreviousBuildsProtocol(t *testing.T) {
	for _, report := range []struct {
		protocol int
		pairing  ownerLockPairing
	}{
		{protocol: 0, pairing: refusedPairing},
		{protocol: store.OwnerLockProtocol, pairing: sameProtocolPairing},
	} {
		pairing, err := ownerLockPairingOf(report.protocol)
		if err != nil {
			t.Errorf("a previous build at owner lock protocol %d fails its row: %v; want %s", report.protocol, err, report.pairing)
			continue
		}
		if pairing != report.pairing {
			t.Errorf("a previous build at owner lock protocol %d is %s, want %s", report.protocol, pairing, report.pairing)
		}
	}
	if pairing, err := ownerLockPairingOf(store.OwnerLockProtocol + 1); err == nil {
		t.Errorf("a previous build at owner lock protocol %d, for which no row states a case, is %s; want an error that fails the row", store.OwnerLockProtocol+1, pairing)
	}
}

// The application_name each build's connections carry, so the test tells their backends apart
// in pg_stat_activity.
const (
	previousApplication = "dispatch-previous-build"
	currentApplication  = "dispatch-current-build"
)

// previousWriters and currentWriters are the application_names a write of each build shows:
// its connections' startup name or, inside an issue write's transaction under the test hooks,
// api.IssuePatchApplicationName. Both builds' writes share that transaction-local name, so
// raceAcrossBuilds tells them apart by send order and by excluding the first write's pid.
var (
	previousWriters = []string{previousApplication, api.IssuePatchApplicationName}
	currentWriters  = []string{currentApplication, api.IssuePatchApplicationName}
)

// ownerLockStatement matches a statement of a build at this tree's protocol that takes an owner
// lock: a read phase's call of public.owner_lock, or a write phase's pg_advisory_xact_lock
// (the statements of advisorystore.OwnerLocks and advisorystore.OwnerWrite).
var ownerLockStatement = regexp.MustCompile(`pg_advisory_xact_lock|public\.owner_lock\(`)

// startNamed starts a process of the previous build (previous) or of this tree, its connections
// named application, and returns once it answers /healthz.
func (b *twoBuilds) startNamed(t *testing.T, previous bool, application string) *dispatchProcess {
	t.Helper()
	options := b.options(nil)
	url := b.databaseURL(t) + "&application_name=" + application
	if previous {
		options.Binary, options.WebDist = b.build.path("envoy-dispatch"), b.build.path("web")
		b.a = startDispatchProcessWith(t, url, options)
		b.a.waitHealthy(t)
		return b.a
	}
	options.Binary = b.binary
	b.b = startDispatchProcessWith(t, url, options)
	b.b.waitHealthy(t)
	return b.b
}

// queuedBackend waits up to within for a backend whose application_name is one of applications,
// whose PID is not in except and whose current statement matches statement, to queue behind a
// lock holder holds (storetest.QueuedBehind), and answers its process id and statement.
func queuedBackend(t *testing.T, database *store.Store, holder pgx.Tx, applications []string, statement *regexp.Regexp, within time.Duration, except ...uint32) (uint32, string) {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(within)
	for {
		rows, err := database.Pool.Query(ctx, `
			select pid, query from pg_stat_activity
			where datname = current_database() and application_name = any($1) and `+lockwaittest.Waiting, applications)
		if err != nil {
			t.Fatal(err)
		}
		type backend struct {
			PID   uint32
			Query string
		}
		backends, err := pgx.CollectRows(rows, pgx.RowToStructByPos[backend])
		if err != nil {
			t.Fatal(err)
		}
		for _, candidate := range backends {
			if slices.Contains(except, candidate.PID) || !statement.MatchString(candidate.Query) {
				continue
			}
			if queued, err := storetest.QueuedBehind(ctx, holder, candidate.PID); err != nil {
				t.Fatal(err)
			} else if queued {
				return candidate.PID, candidate.Query
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no backend of %v running a statement matching %s, excluding PIDs %v, queued behind the lock the test holds within %s; its backends waiting on a lock: %+v",
				applications, statement, except, within, backends)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// crossBuildWrite is one HTTP request a race sends.
type crossBuildWrite struct {
	process      *dispatchProcess
	method, path string
	body         string
}

// send sends w on another goroutine and delivers its answer. Nothing bounds the request
// (trySend), so a row receives the answer with answerWithin.
func (w crossBuildWrite) send() <-chan httpAnswer {
	answered := make(chan httpAnswer, 1)
	go func() {
		answer, err := w.process.trySend(w.method, w.path, w.body, asUser(dispatchTestLogin))
		if err != nil {
			answer = httpAnswer{status: -1, body: []byte(err.Error())}
		}
		answered <- answer
	}()
	return answered
}

// answerBound is how long a row waits for a write's answer: far longer than any write takes once
// nothing the test holds keeps it waiting, and far shorter than the suite's -timeout of 30
// minutes, so a write that never answers fails its row rather than hanging the test binary.
const answerBound = 60 * time.Second

// answerWithin waits up to within for the answer on answered, and fails the test naming what, the
// write that never answered, when within passes first. The failure ends the test, so its deferred
// rollbacks let go of what the test holds and its cleanups stop each process.
func answerWithin(t *testing.T, answered <-chan httpAnswer, within time.Duration, what string) httpAnswer {
	t.Helper()
	select {
	case answer := <-answered:
		return answer
	case <-time.After(within):
		t.Fatalf("%s never answered within %s", what, within)
		return httpAnswer{}
	}
}

// awaitedLockType is the type of the lock the backend pid waits on (pg_locks.locktype): advisory
// for an owner lock, tuple or transactionid for a row another transaction holds.
func awaitedLockType(t *testing.T, database *store.Store, pid uint32) string {
	t.Helper()
	var lockType string
	if err := database.Pool.QueryRow(context.Background(), `select locktype from pg_locks where pid = $1 and not granted`, pid).Scan(&lockType); err != nil {
		t.Fatalf("read the lock backend %d waits on: %v", pid, err)
	}
	return lockType
}

// raceAcrossBuilds holds issue's owner lock, sends the previous build's write, waits for it to
// queue on that advisory lock, then does the same for this build's write. It releases the lock
// and returns both answers and the statement this build's write waited in.
func raceAcrossBuilds(t *testing.T, builds *twoBuilds, issue string, first, second crossBuildWrite) (httpAnswer, httpAnswer, string) {
	t.Helper()
	ctx := context.Background()
	holder, err := builds.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(issue)); err != nil {
		t.Fatalf("hold the issue's owner lock: %v", err)
	}
	firstAnswered := first.send()
	firstPID, _ := queuedBackend(t, builds.database, holder, previousWriters, ownerLockStatement, 20*time.Second)
	secondAnswered := second.send()
	secondPID, waitingOn := queuedBackend(t, builds.database, holder, currentWriters, ownerLockStatement, 20*time.Second, firstPID)
	if secondPID == firstPID {
		t.Fatalf("both writes queued on backend %d, want different backends", firstPID)
	}
	for _, queued := range []struct {
		pid  uint32
		name string
	}{{firstPID, builds.previousName()}, {secondPID, builds.currentName()}} {
		if lockType := awaitedLockType(t, builds.database, queued.pid); lockType != "advisory" {
			t.Errorf("the %s's write waits on a %s lock behind the issue's owner lock the test holds, want an advisory lock",
				queued.name, lockType)
		}
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	return answerWithin(t, firstAnswered, answerBound, "the "+builds.previousName()+"'s write of the race, once the lock on the issue was let go,"),
		answerWithin(t, secondAnswered, answerBound, "this build's write of the race, once the lock on the issue was let go,"),
		waitingOn
}

// A write of each build on one issue at once, the previous build's committing first, decides as if
// the two had run one after the other: this build's PATCH conditional on the issue's sequence
// (expected_sequence) is refused 409 ISSUE_CHANGED once the previous build's PATCH has moved that
// sequence, and the previous build's label survives this build's labels_add. (A close would be
// the plainer refusal, but the previous build's close settles the issue's documents first, on the
// issue's row, before its own transaction, so the row the test holds would queue that settlement
// rather than the close.)
//
// The two builds register the same owner lock protocol. Neither takes the issue's row before
// its write phase, so both PATCHes wait on its advisory lock, not a row lock.
func TestTwoBuildsSerialiseOneOwnersWritersBothWays(t *testing.T) {
	builds := newTwoBuilds(t)
	previous := builds.startNamed(t, true, previousApplication)
	pairing, err := ownerLockPairingOf(registeredOwnerLockProtocol(t, builds.database, previous, builds.previousName(), 30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if pairing != sameProtocolPairing {
		t.Fatalf("the %s is %s; want a build that can serve beside this tree", builds.previousName(), pairing)
	}
	current := builds.startNamed(t, false, currentApplication)
	project := uniqueProjectKey(t, "OWN")
	current.createProject(t, project, "Owner locks")

	t.Run("this build's conditional PATCH beside the previous build's PATCH", func(t *testing.T) {
		issue, _ := current.createIssueIn(t, project, "Retitled by both builds", "A spec.\n")
		var sequence int64
		if err := builds.database.Pool.QueryRow(context.Background(), `select last_seq from issues where key = $1`, issue).Scan(&sequence); err != nil {
			t.Fatal(err)
		}
		const previousTitle, currentTitle = "Retitled by the previous build", "Retitled by this build"
		first, second, waitingOn := raceAcrossBuilds(t, builds, issue,
			crossBuildWrite{process: previous, method: http.MethodPatch, path: "/api/v1/issues/" + issue, body: `{"title":"` + previousTitle + `"}`},
			crossBuildWrite{process: current, method: http.MethodPatch, path: "/api/v1/issues/" + issue,
				body: fmt.Sprintf(`{"title":%q,"expected_sequence":%d}`, currentTitle, sequence)})
		t.Logf("this build's PATCH waited in %q", waitingOn)
		if first.status != http.StatusOK {
			t.Fatalf("the %s's PATCH answered %s", builds.previousName(), first)
		}
		if second.status != http.StatusConflict || second.code() != "ISSUE_CHANGED" {
			t.Errorf("this build's PATCH conditional on sequence %d, sent while the %s's PATCH that moved it was under way, answered %s; want 409 ISSUE_CHANGED, as it answers once that PATCH has committed",
				sequence, builds.previousName(), second)
		}
		var title string
		if err := builds.database.Pool.QueryRow(context.Background(), `select title from issues where key = $1`, issue).Scan(&title); err != nil {
			t.Fatal(err)
		}
		if title != previousTitle {
			t.Errorf("the issue's title is %q, want the %s's %q: this build read the sequence before that PATCH committed and wrote over it",
				title, builds.previousName(), previousTitle)
		}
	})

	t.Run("the previous build's label beside this build's labels_add", func(t *testing.T) {
		issue, _ := current.createIssueIn(t, project, "Labelled by both builds", "A spec.\n")
		first, second, waitingOn := raceAcrossBuilds(t, builds, issue,
			crossBuildWrite{process: previous, method: http.MethodPatch, path: "/api/v1/issues/" + issue, body: `{"labels_add":["previous-build"]}`},
			crossBuildWrite{process: current, method: http.MethodPatch, path: "/api/v1/issues/" + issue, body: `{"labels_add":["current-build"]}`})
		t.Logf("this build's labels_add waited in %q", waitingOn)
		if first.status != http.StatusOK || second.status != http.StatusOK {
			t.Fatalf("the %s's PATCH answered %s and this build's %s", builds.previousName(), first, second)
		}
		var labels []string
		if err := builds.database.Pool.QueryRow(context.Background(), `select labels from issues where key = $1`, issue).Scan(&labels); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(labels, "previous-build") || !slices.Contains(labels, "current-build") {
			t.Errorf("the issue's labels are %v; want the %s's and this build's both: this build read the labels before the %s's commit and wrote over them",
				labels, builds.previousName(), builds.previousName())
		}
	})
}

// The protocol-0 release bounds dashboard publication at 60 seconds. On a migrated lane the
// entire boot must exit within that bound, before it can do any work that follows publication.
const protocolZeroPublishBound = 60 * time.Second

const protocolZeroRefusal = " refuses owner-lock protocol 0; use a build that carries 91be99d7ce57 or later (the rollback floor in packages/envoy/cmd/dispatch/README.md)"

func requireOwnerLockRefusal(t *testing.T, p *dispatchProcess, want ...string) {
	t.Helper()
	output := p.Output.String()
	if strings.Contains(output, p.listeningLine()) {
		t.Fatalf("the boot started serving before it was refused:\n%s", output)
	}
	if code := p.Cmd.ProcessState.ExitCode(); code != 1 {
		t.Fatalf("the refused boot exited %d, want 1:\n%s", code, output)
	}
	for _, part := range want {
		if !strings.Contains(output, part) {
			t.Errorf("the refused boot did not log %q:\n%s", part, output)
		}
	}
}

func requirePublishRefusal(t *testing.T, p *dispatchProcess) {
	t.Helper()
	select {
	case <-p.Exited:
	case <-time.After(protocolZeroPublishBound):
		t.Fatalf("the protocol-0 build did not exit within its %s publish bound:\n%s", protocolZeroPublishBound, p.Output.String())
	}
	requireOwnerLockRefusal(t, p, "dispatch: publish dashboard assets", "dashboard_builds"+protocolZeroRefusal, "SQLSTATE 23514")
}

func startProtocolZeroBuild(t *testing.T, builds *twoBuilds, legacy previousBuild, webDist string) *dispatchProcess {
	t.Helper()
	options := builds.options(nil)
	options.Binary, options.WebDist = legacy.path("envoy-dispatch"), webDist
	return startDispatchProcessWith(t, builds.databaseURL(t), options)
}

func TestABuildAtOwnerLockProtocolZeroIsRefusedAtItsPublish(t *testing.T) {
	legacy := openFirstRolloutBuild(t)

	// This row runs only in CI's two-build job, so the negative control runs beside it.
	t.Run("control: c-gate-retired without the refusal trigger the build publishes", func(t *testing.T) {
		builds := newTwoBuilds(t)
		ctx := t.Context()
		if _, err := builds.database.Pool.Exec(ctx, `drop trigger dashboard_builds_owner_lock_legacy_arrival on public.dashboard_builds`); err != nil {
			t.Fatalf("drop the dashboard publish refusal trigger: %v", err)
		}
		builds.startCurrent(t, nil)
		p := startProtocolZeroBuild(t, builds, legacy, legacy.path("web"))
		ctx, cancel := context.WithTimeout(ctx, protocolZeroPublishBound)
		defer cancel()
		if !testwait.Holds(protocolZeroPublishBound, 100*time.Millisecond, func() bool {
			select {
			case <-p.Exited:
				// Registration can still refuse this boot after it has published.
				if !p.logged("dispatch: register this server process", "server_processes"+protocolZeroRefusal) {
					t.Fatalf("the protocol-0 build exited without reaching registration:\n%s", p.Output.String())
				}
			default:
			}
			var published bool
			if err := builds.database.Pool.QueryRow(ctx, `select exists (
				select 1 from dashboard_builds where commit = $1 and owner_lock_protocol = 0
			)`, legacy.commit).Scan(&published); err != nil {
				t.Fatalf("read the protocol-0 build's dashboard publication: %v\n%s", err, p.Output.String())
			}
			return published
		}) {
			t.Fatalf("the protocol-0 build did not publish within %s:\n%s", protocolZeroPublishBound, p.Output.String())
		}
	})

	builds := newTwoBuilds(t)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "PUB")
	current.createProject(t, project, "Protocol zero publication")
	before, _ := current.createIssueIn(t, project, "Before the refused publish", "A spec.\n")

	requirePublishRefusal(t, startProtocolZeroBuild(t, builds, legacy, legacy.path("web")))

	ctx := context.Background()
	var published int
	if err := builds.database.Pool.QueryRow(ctx, `select count(*) from dashboard_builds where commit = $1`, legacy.commit).Scan(&published); err != nil {
		t.Fatal(err)
	}
	if published != 0 {
		t.Errorf("dashboard_builds holds %d rows of the refused build, want none", published)
	}
	after, _ := current.createIssueIn(t, project, "After the refused publish", "Another spec.\n")
	var committed int
	if err := builds.database.Pool.QueryRow(ctx, `select count(*) from issues where key in ($1, $2)`, before, after).Scan(&committed); err != nil {
		t.Fatal(err)
	}
	if committed != 2 {
		t.Errorf("found %d of the current build's issues, want both %s and %s committed", committed, before, after)
	}
}

func TestABuildAtOwnerLockProtocolZeroIsRefusedAtItsRegistration(t *testing.T) {
	legacy := openFirstRolloutBuild(t)

	// This row runs only in CI's two-build job, so the negative control runs beside it.
	t.Run("control: c-gate-retired without the refusal trigger the build registers", func(t *testing.T) {
		builds := newTwoBuilds(t)
		ctx := t.Context()
		if _, err := builds.database.Pool.Exec(ctx, `drop trigger server_processes_owner_lock_legacy_arrival on public.server_processes`); err != nil {
			t.Fatalf("drop the process registration refusal trigger: %v", err)
		}
		builds.startCurrent(t, nil)
		p := startProtocolZeroBuild(t, builds, legacy, "")
		if err := p.healthyWithin(answerBound); err != nil {
			t.Fatal(err)
		}
		var registered bool
		if err := builds.database.Pool.QueryRow(ctx, `select exists (
			select 1 from server_processes where owner_lock_protocol = 0
		)`).Scan(&registered); err != nil {
			t.Fatalf("read the protocol-0 build's registration: %v", err)
		}
		if !registered {
			t.Fatalf("server_processes holds no row at protocol 0:\n%s", p.Output.String())
		}
		stop(t, p)
	})

	builds := newTwoBuilds(t)
	current := builds.startCurrent(t, nil)
	if protocol := registeredOwnerLockProtocol(t, builds.database, current, builds.currentName(), 30*time.Second); protocol != store.OwnerLockProtocol {
		t.Fatalf("this build registered at protocol %d, want %d", protocol, store.OwnerLockProtocol)
	}
	ctx := context.Background()
	var instance string
	if err := builds.database.Pool.QueryRow(ctx, `select instance::text from server_processes`).Scan(&instance); err != nil {
		t.Fatalf("read this build's registration: %v", err)
	}

	// With no web files the old binary skips publishing and reaches registration.
	refused := startProtocolZeroBuild(t, builds, legacy, "")
	if !testwait.Holds(answerBound, 100*time.Millisecond, func() bool {
		var live bool
		if err := builds.database.Pool.QueryRow(ctx, `
			select exists (select 1 from server_processes where instance = $1::uuid
				and heartbeat_at > clock_timestamp() - make_interval(secs => $2))`,
			instance, processes.LiveWindow.Seconds()).Scan(&live); err != nil {
			t.Fatalf("read this build's heartbeat: %v", err)
		}
		if !live {
			t.Fatalf("this build's process %s no longer has a heartbeat within %s", instance, processes.LiveWindow)
		}
		select {
		case <-refused.Exited:
			return true
		default:
			if refused.logged(refused.listeningLine()) {
				t.Fatalf("the protocol-0 build served instead of refusing registration:\n%s", refused.Output.String())
			}
			return false
		}
	}) {
		t.Fatalf("the protocol-0 build did not exit within %s:\n%s", answerBound, refused.Output.String())
	}
	requireOwnerLockRefusal(t, refused, "dispatch: register this server process", "server_processes"+protocolZeroRefusal, "SQLSTATE 23514")

	var registered int
	if err := builds.database.Pool.QueryRow(ctx, `select count(*) from server_processes where owner_lock_protocol = 0`).Scan(&registered); err != nil {
		t.Fatal(err)
	}
	if registered != 0 {
		t.Errorf("server_processes holds %d rows at protocol 0, want none", registered)
	}
}

func TestAProtocolZeroProcessLiveBeforeTheMigrationHoldsOffThisBuild(t *testing.T) {
	legacy := openFirstRolloutBuild(t)
	url := storetest.Empty(t)
	_, nats := multiprocessNATS(t)
	previousOptions := dispatchOptions{
		NATSURL: nats, SigningKey: multiprocessSigningKey,
		Binary: legacy.path("envoy-dispatch"), WebDist: legacy.path("web"),
	}
	previous := startDispatchProcessWith(t, url, previousOptions)
	previous.waitHealthy(t)

	ctx := context.Background()
	database, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Pool.Close)
	var instance, dashboardBuild string
	if err := database.Pool.QueryRow(ctx, `select instance::text, dashboard_build from server_processes`).Scan(&instance, &dashboardBuild); err != nil {
		t.Fatalf("read the protocol-0 process registered on its own schema: %v", err)
	}
	if dashboardBuild == "" {
		t.Fatal("the protocol-0 process registered without a dashboard build")
	}

	currentOptions := dispatchOptions{NATSURL: nats, SigningKey: multiprocessSigningKey}
	refused := startDispatchProcessWith(t, url, currentOptions)
	testwait.Until(t, "the current boot to exit after the migration refuses", func() (fmt.Stringer, bool) {
		select {
		case <-refused.Exited:
			return refused.Output, true
		default:
			if refused.logged(refused.listeningLine()) {
				t.Fatalf("the current build served beside the protocol-0 build:\n%s", refused.Output.String())
			}
			return refused.Output, false
		}
	})
	requireOwnerLockRefusal(t, refused,
		"dispatch: migrate database",
		"cannot retire the owner lock gate: builds at owner-lock protocol 0 can still return.",
		"server_processes instance "+instance)
	if protocol := registeredOwnerLockProtocol(t, database, previous, "protocol-0 build", 30*time.Second); protocol != 0 {
		t.Fatalf("after the failed migration the only registered process is at protocol %d, want 0", protocol)
	}
	project := uniqueProjectKey(t, "OLD")
	previous.createProject(t, project, "Protocol zero before the migration")
	issue, _ := previous.createIssueIn(t, project, "Written by the only serving build", "A spec.\n")
	var committed bool
	if err := database.Pool.QueryRow(ctx, `select exists (select 1 from issues where key = $1)`, issue).Scan(&committed); err != nil || !committed {
		t.Fatalf("read the protocol-0 build's committed issue %s: present %t, err %v", issue, committed, err)
	}

	stop(t, previous)
	// The current boot applied the last-live trigger before reaching the retirement migration.
	// Age the time the trigger stamped at deregistration, rather than waiting an hour.
	aged, err := database.Pool.Exec(ctx, `update dashboard_builds set last_live_at = now() - interval '61 minutes'
		where build = $1 and last_live_at is not null`, dashboardBuild)
	if err != nil || aged.RowsAffected() != 1 {
		t.Fatalf("age the dashboard build %q stamped by deregistration: updated %d rows, err %v", dashboardBuild, aged.RowsAffected(), err)
	}
	current := startDispatchProcessWith(t, url, currentOptions)
	current.waitHealthy(t)
	if protocol := registeredOwnerLockProtocol(t, database, current, "current build", 30*time.Second); protocol != store.OwnerLockProtocol {
		t.Fatalf("after the migration the only registered process is at protocol %d, want %d", protocol, store.OwnerLockProtocol)
	}
	requirePublishRefusal(t, startDispatchProcessWith(t, url, previousOptions))
}
