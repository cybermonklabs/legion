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

// This tree (store.OwnerLockProtocol) serialises an owner's writers on the owner's advisory lock.
// A build before the owner lock (server_processes.owner_lock_protocol 0) serialised them on the
// owner's row instead, and migration 20261218025416_owner_lock_gate_retired refuses its dashboard
// publish and its registration, so it cannot serve beside this tree.
// dispatch_twobuild_previous_test pairs this tree with the newest release, which registers owner
// lock protocol 1, this tree's, and dispatch_twobuild_same_test pairs it with its own build, at the
// same protocol. The first row reads the pairing from the protocol the previous build registers
// (ownerLockPairingOf), never from a target's name, a variable or the build's commit.
//
// The first row runs a process of each build on one database and puts one write of each on one
// issue at once, the previous build's first: the test holds the issue's owner lock on its own
// connection, sends the previous build's write, which queues on that lock, then this build's, and
// lets the lock go. The previous build's write then commits first, and this build's must decide on
// what it wrote. Each direction is one way a write of this build that read the issue before that
// commit goes wrong: this build's write accepted where the previous build's made it a refusal, and
// the previous build's write lost under this build's. The rows after it run the first-rollout
// build (openFirstRolloutBuild), a build at protocol 0, against this tree's schema, and show that
// the database refuses its publish and its registration, and that this tree's migration waits
// while such a build's process is live.

// ownerLockPairing is the case the owner lock rows run, by the owner lock protocol the previous
// build registers (ownerLockPairingOf).
type ownerLockPairing int

const (
	// refusedPairing is a build at protocol 0, whose publish and registration this tree's schema
	// refuses.
	refusedPairing ownerLockPairing = iota + 1
	// sameProtocolPairing is a previous build at this tree's protocol (store.OwnerLockProtocol): its
	// writers take the owner lock first, as this build's do, so neither build takes the owner's row
	// before its write phase.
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

// ownerLockPairingOf is the pairing of a previous build that registers owner lock protocol
// protocol: 0 is refused (refusedPairing), store.OwnerLockProtocol can serve beside this tree
// (sameProtocolPairing). No row states a case for any other protocol, so for one it answers an
// error, which fails the row rather than skipping it.
func ownerLockPairingOf(protocol int) (ownerLockPairing, error) {
	switch protocol {
	case 0:
		return refusedPairing, nil
	case store.OwnerLockProtocol:
		return sameProtocolPairing, nil
	}
	return 0, fmt.Errorf("the previous build registers owner lock protocol %d, and the owner lock rows state a case only for 0, a refused build, and %d, this tree's (store.OwnerLockProtocol)",
		protocol, store.OwnerLockProtocol)
}

// The owner lock rows decide their case from the protocol the previous build reports as it
// registers, and from nothing else: a report of 0 is a refused build, a report of this tree's
// protocol is a build at it, and any other report fails the row that read it. The row runs the
// decision alone, with no build and no database.
func TestTheOwnerLockRowsDecideTheirCaseByThePreviousBuildsProtocol(t *testing.T) {
	t.Parallel()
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
// lock: a read phase's call of public.owner_lock, or a write phase's pg_advisory_xact_lock (store's
// ownersLock and ownerLock).
var ownerLockStatement = regexp.MustCompile(`pg_advisory_xact_lock|public\.owner_lock\(`)

// startNamed starts a process of the previous build (previous) or of this tree, its connections
// named application, and returns once it answers /healthz.
func (b *twoBuilds) startNamed(t *testing.T, previous bool, application string) *dispatchProcess {
	t.Helper()
	options := b.options(nil)
	url := b.databaseURL(t) + "&application_name=" + application
	if previous {
		options.WebDist = b.build.path("web")
		b.a = b.build.executable().start(t, url, options)
		waitTwoBuildHealthy(t, b.a)
		return b.a
	}
	b.b = b.executable.start(t, url, options)
	waitTwoBuildHealthy(t, b.b)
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
// (trySend), so a row receives the answer with awaitAnswer.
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

// awaitAnswer waits for the answer on answered and fails the test naming the write that never
// answered. The failure ends the test, so its deferred rollbacks let go of what the test holds.
func awaitAnswer(t *testing.T, answered <-chan httpAnswer, what string) httpAnswer {
	t.Helper()
	return testwait.Receive(t, what+" to answer", answered)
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

// raceAcrossBuilds holds issue's owner lock on the test's own connection, sends first (the
// previous build's write) and waits for it to queue on that lock, sends second (this build's) and
// waits for it to queue behind the lock too, then lets the lock go, and answers both answers and
// the statement this build's write waited in. It fails the test when either write waits on a lock
// other than an advisory one: neither build takes the issue's row before its write phase.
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
			t.Errorf("the %s's write waits on a %s lock behind the issue's owner lock the test holds, want an advisory lock: neither build takes the issue's row before its write phase",
				queued.name, lockType)
		}
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	return awaitAnswer(t, firstAnswered, "the "+builds.previousName()+"'s write of the race, once the lock on the issue was let go,"),
		awaitAnswer(t, secondAnswered, "this build's write of the race, once the lock on the issue was let go,"),
		waitingOn
}

// A write of each build on one issue at once, the previous build's committing first, decides as if
// the two had run one after the other: this build's PATCH conditional on the issue's sequence
// (expected_sequence) is refused 409 ISSUE_CHANGED once the previous build's PATCH has moved that
// sequence, and the previous build's label survives this build's labels_add. (A close would be
// the plainer refusal, but the previous build's close settles the issue's documents first, before
// its own transaction, so the lock the test holds would queue that settlement rather than the
// close.)
//
// The row reads the pairing from the protocol the previous build's process registers once it
// serves, before this build's process starts, while its row is the registry's only one, and fails
// unless that build can serve beside this tree. Both builds' PATCHes take the issue's owner lock
// first, so each waits on it, an advisory lock, and neither on a row lock. The newest release,
// which dispatch_twobuild_previous_test runs, and this tree's own build, which
// dispatch_twobuild_same_test runs, are such builds.
func TestTwoBuildsSerialiseOneOwnersWritersBothWays(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startNamed(t, true, previousApplication)
	pairing, err := ownerLockPairingOf(registeredOwnerLockProtocol(t, builds.database, previous, builds.previousName()))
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

// ───── a build at owner lock protocol 0 is refused ──────────────────────────

// protocolZeroRefusal is what both refusal triggers say after the table's name (migration
// 20261218025416_owner_lock_gate_retired).
const protocolZeroRefusal = " refuses owner-lock protocol 0; use a build that carries 91be99d7ce57 or later (the rollback floor in packages/envoy/cmd/dispatch/README.md)"

// requireOwnerLockRefusal fails the test unless p, a boot the database refused, exited 1 without
// serving and logged each of want.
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

// requirePublishRefusal waits for p, a protocol-0 build with its web app, to exit, and fails the
// test unless its dashboard publish, the first write of its boot, was refused.
func requirePublishRefusal(t *testing.T, p *dispatchProcess) {
	t.Helper()
	testwait.Receive(t, "the protocol-0 build to exit once its dashboard publish is refused", p.Exited)
	requireOwnerLockRefusal(t, p, "dispatch: publish dashboard assets", "dashboard_builds"+protocolZeroRefusal, "SQLSTATE 23514")
}

// startProtocolZeroBuild starts a process of legacy on the pair's database, serving webDist: the
// build's own web app, which it publishes first, or an empty directory, so it publishes nothing and
// its registration is its first write.
func startProtocolZeroBuild(t *testing.T, builds *twoBuilds, legacy previousBuild, webDist string) *dispatchProcess {
	t.Helper()
	options := builds.options(nil)
	options.WebDist = webDist
	return legacy.executable().start(t, builds.databaseURL(t), options)
}

// A build at owner lock protocol 0 that boots with its web app on this tree's schema is refused at
// its dashboard publish, the first write of its boot, by the trigger
// dashboard_builds_owner_lock_legacy_arrival: it exits 1 without serving and leaves no row in
// dashboard_builds, and this tree's process writes on beside it. The control drops that trigger
// first: the same build then publishes its row.
func TestABuildAtOwnerLockProtocolZeroIsRefusedAtItsPublish(t *testing.T) {
	legacy := openFirstRolloutBuild(t)

	// This row runs only in the two-build targets, so the negative control runs beside it.
	t.Run("control: c-gate-retired without the refusal trigger the build publishes", func(t *testing.T) {
		builds := newTwoBuilds(t)
		ctx := t.Context()
		if _, err := builds.database.Pool.Exec(ctx, `drop trigger dashboard_builds_owner_lock_legacy_arrival on public.dashboard_builds`); err != nil {
			t.Fatalf("drop the dashboard publish refusal trigger: %v", err)
		}
		builds.startCurrent(t, nil)
		p := startProtocolZeroBuild(t, builds, legacy, legacy.path("web"))
		testwait.Until(t, "the protocol-0 build to publish its dashboard with the refusal trigger dropped", func() (withOutput[bool], bool) {
			select {
			case <-p.Exited:
				// Registration can still refuse this boot after it has published.
				if !p.logged("dispatch: register this server process", "server_processes"+protocolZeroRefusal) {
					t.Fatalf("the protocol-0 build exited, and its output holds no record of the expected registration refusal:\n%s", p.Output.String())
				}
			default:
			}
			var published bool
			if err := builds.database.Pool.QueryRow(ctx, `select exists (
				select 1 from dashboard_builds where commit = $1 and owner_lock_protocol = 0
			)`, legacy.commit).Scan(&published); err != nil {
				t.Fatalf("read the protocol-0 build's dashboard publication: %v\n%s", err, p.Output.String())
			}
			return readWith(published, p.Output), published
		})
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

// A build at owner lock protocol 0 that boots with no web app publishes no dashboard, so its
// registration is its first write, and the trigger server_processes_owner_lock_legacy_arrival
// refuses it: it exits 1 without serving and leaves no row in server_processes, while this tree's
// process keeps its heartbeat within the live window. The control drops that trigger first: the
// same build then registers and serves.
func TestABuildAtOwnerLockProtocolZeroIsRefusedAtItsRegistration(t *testing.T) {
	legacy := openFirstRolloutBuild(t)

	// This row runs only in the two-build targets, so the negative control runs beside it.
	t.Run("control: c-gate-retired without the refusal trigger the build registers", func(t *testing.T) {
		builds := newTwoBuilds(t)
		ctx := t.Context()
		if _, err := builds.database.Pool.Exec(ctx, `drop trigger server_processes_owner_lock_legacy_arrival on public.server_processes`); err != nil {
			t.Fatalf("drop the process registration refusal trigger: %v", err)
		}
		builds.startCurrent(t, nil)
		p := startProtocolZeroBuild(t, builds, legacy, t.TempDir())
		waitTwoBuildHealthy(t, p)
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
	if protocol := registeredOwnerLockProtocol(t, builds.database, current, builds.currentName()); protocol != store.OwnerLockProtocol {
		t.Fatalf("this build registered at protocol %d, want %d", protocol, store.OwnerLockProtocol)
	}
	ctx := context.Background()
	var instance string
	if err := builds.database.Pool.QueryRow(ctx, `select instance::text from server_processes`).Scan(&instance); err != nil {
		t.Fatalf("read this build's registration: %v", err)
	}

	refused := startProtocolZeroBuild(t, builds, legacy, t.TempDir())
	testwait.Until(t, "the protocol-0 build to exit once its registration is refused", func() (withOutput[bool], bool) {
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
			return readWith(true, refused.Output), true
		default:
			if refused.logged(refused.listeningLine()) {
				t.Fatalf("the protocol-0 build served instead of refusing registration:\n%s", refused.Output.String())
			}
			return readWith(false, refused.Output), false
		}
	})
	requireOwnerLockRefusal(t, refused, "dispatch: register this server process", "server_processes"+protocolZeroRefusal, "SQLSTATE 23514")

	var registered int
	if err := builds.database.Pool.QueryRow(ctx, `select count(*) from server_processes where owner_lock_protocol = 0`).Scan(&registered); err != nil {
		t.Fatal(err)
	}
	if registered != 0 {
		t.Errorf("server_processes holds %d rows at protocol 0, want none", registered)
	}
}

// A process at owner lock protocol 0 that is live when this tree boots on its database holds off
// the migration that retires the gate: the migration's guard names that process and fails, this
// tree's boot exits 1 without serving, and the protocol-0 process keeps serving its writes. Once it
// has stopped and its dashboard build's last live time is past the guard's hour, this tree's boot
// migrates and serves, and a new boot of the protocol-0 build is refused at its publish.
func TestAProtocolZeroProcessLiveBeforeTheMigrationHoldsOffThisBuild(t *testing.T) {
	legacy := openFirstRolloutBuild(t)
	url := storetest.Empty(t)
	_, nats := multiprocessNATS(t)
	previousOptions := dispatchOptions{NATSURL: nats, SkipProvision: true, SigningKey: multiprocessSigningKey, WebDist: legacy.path("web")}
	previous := legacy.executable().start(t, url, previousOptions)
	waitTwoBuildHealthy(t, previous)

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

	current := currentTwoBuildExecutable(t)
	currentOptions := dispatchOptions{NATSURL: nats, SkipProvision: true, SigningKey: multiprocessSigningKey}
	refused := current.start(t, url, currentOptions)
	testwait.Until(t, "this build's boot to exit once the migration's guard refuses it", func() (withOutput[bool], bool) {
		select {
		case <-refused.Exited:
			return readWith(true, refused.Output), true
		default:
			if refused.logged(refused.listeningLine()) {
				t.Fatalf("this build served beside the protocol-0 build:\n%s", refused.Output.String())
			}
			return readWith(false, refused.Output), false
		}
	})
	requireOwnerLockRefusal(t, refused,
		"dispatch: migrate database",
		"cannot retire the owner lock gate: builds at owner-lock protocol 0 can still return.",
		"server_processes instance "+instance)
	if protocol := registeredOwnerLockProtocol(t, database, previous, "protocol-0 build"); protocol != 0 {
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
	// This build's refused boot applied the last-live trigger (migration 20261130115613) before it
	// reached the retirement migration, so the deregistration stamped the dashboard build's last
	// live time. Age that time past the guard's hour rather than waiting an hour.
	aged, err := database.Pool.Exec(ctx, `update dashboard_builds set last_live_at = now() - interval '61 minutes'
		where build = $1 and last_live_at is not null`, dashboardBuild)
	if err != nil || aged.RowsAffected() != 1 {
		t.Fatalf("age the dashboard build %q stamped by deregistration: updated %d rows, err %v", dashboardBuild, aged.RowsAffected(), err)
	}
	serving := current.start(t, url, currentOptions)
	waitTwoBuildHealthy(t, serving)
	if protocol := registeredOwnerLockProtocol(t, database, serving, "current build"); protocol != store.OwnerLockProtocol {
		t.Fatalf("after the migration the only registered process is at protocol %d, want %d", protocol, store.OwnerLockProtocol)
	}
	requirePublishRefusal(t, legacy.executable().start(t, url, previousOptions))
}
