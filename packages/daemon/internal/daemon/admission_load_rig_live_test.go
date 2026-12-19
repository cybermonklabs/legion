//go:build e2e

// The parts of the admission-pass load rig that admission_load_live_test.go's modes run on: the
// inputs scripts/e2e/admission-pass-load.sh hands the driver, the seed generated from INFRA's
// shape, the round-trip delay between the daemon and PostgreSQL, the arm's `legion` started as a
// process (as delivery_rank_base_live_test.go's startBase starts the archived base), the
// publishers of Dispatch, GitHub and wake envelopes, and the reads the modes take of the daemon's
// log, its state route, its database, pg_stat_statements and JetStream.
//
// The driver is built once from the head and run once per arm with that arm's binary, so both
// arms are seeded and driven by the same code, from the same seed, at the same rates. The seed is
// written with the head's store and record writers into a database the head's migrations made;
// the script refuses a run whose two arms' migrations differ, so the base reads the same schema.

package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The driver's inputs, which scripts/e2e/admission-pass-load.sh sets for each arm's run.
const (
	// loadLegionEnv names the arm's `legion` executable, built from the arm's own tree.
	loadLegionEnv = "ADMISSION_LOAD_LEGION"
	// loadArmEnv is the arm's name, base or head, which the report records.
	loadArmEnv = "ADMISSION_LOAD_ARM"
	// loadStandinEnv names the OMP stand-in (internal/runtime/tmux/testdata/omp-standin.go) every
	// launch runs.
	loadStandinEnv = "ADMISSION_LOAD_STANDIN"
	// loadContractEnv is the arm's daemon API contract (scripts/daemon-contract.sh in its tree),
	// which the stand-in's plugin manifests declare.
	loadContractEnv = "ADMISSION_LOAD_CONTRACT"
	// loadOutEnv names the directory the arm's report, its raw series and the daemon's log go to.
	loadOutEnv = "ADMISSION_LOAD_OUT"
	// loadDelayEnv is the round-trip delay, in whole milliseconds, between the daemon and
	// PostgreSQL (0 for none; 1 in the rig's model).
	loadDelayEnv = "ADMISSION_LOAD_DELAY_MS"
	// loadLiveIssuesSleepEnv is Y, the sleep, a Go duration, that each live records read of the
	// arm's daemon takes after its query, for every caller (record.liveIssuesSleep of
	// scripts/e2e/admission-pass-load-read-sleeps.patch), which the driver hands the daemon as
	// loadLiveIssuesSleepDaemonEnv; 0 sleeps nothing.
	loadLiveIssuesSleepEnv = "ADMISSION_LOAD_LIVE_ISSUES_SLEEP"
	// loadPassReadSleepEnv is X, the sleep, a Go duration, that each pass's read (admit's readPass)
	// takes after its reads (admit.passReadSleep of the same patch), which the driver hands the
	// daemon as loadPassReadSleepDaemonEnv; 0 sleeps nothing.
	loadPassReadSleepEnv = "ADMISSION_LOAD_PASS_READ_SLEEP"
	// loadSleepPatchEnv is the sha256 of that patch as the script applied it to both arms' trees.
	loadSleepPatchEnv = "ADMISSION_LOAD_SLEEP_PATCH"
	// loadTurnPatchEnv is the sha256 of the temporary rig-only patch that logs each fact holding the
	// fact turn long, as the script applied it to this arm's tree after the sleeps (LOAD_TURN_PATCH),
	// or none where this arm runs without it.
	loadTurnPatchEnv = "ADMISSION_LOAD_TURN_PATCH"
	// loadTurnHoldLongEnv is how long a fact holds the turn before the turn patch logs it, a Go
	// duration: 5 s, and 50 ms in a smoke, which the driver hands the daemon as
	// loadTurnHoldLongDaemonEnv.
	loadTurnHoldLongEnv = "ADMISSION_LOAD_TURN_HOLD_LONG"
	// loadRankPatchEnv is the sha256 of the temporary rig-only patch that logs each ask the rank
	// reader takes, as the script applied it to this arm's tree after the turn patch
	// (LOAD_RANK_PATCH), or none where this arm runs without it.
	loadRankPatchEnv = "ADMISSION_LOAD_RANK_PATCH"
	// loadCommitEnv is the commit the arm's tree was archived from, which every result names.
	loadCommitEnv = "ADMISSION_LOAD_COMMIT"
	// loadScaleEnv is the seed's size as a share of INFRA's (1 for 3,600 live issues).
	loadScaleEnv = "ADMISSION_LOAD_SCALE"
	// loadWindowEnv, a Go duration, replaces the mode's own load window where it is set.
	loadWindowEnv = "ADMISSION_LOAD_WINDOW"
	// loadNATSPIDEnv is the pid of the arm's nats-server, which the smoke stops at its end to read
	// the daemon's account of a consumer it cannot read.
	loadNATSPIDEnv = "ADMISSION_LOAD_NATS_PID"
	// loadReportsEnv names the directory holding each arm's reports (base/ and head/), which the
	// judge reads.
	loadReportsEnv = "ADMISSION_LOAD_REPORTS"
	// loadModeEnv is the script's mode (c-keeps-up-9x, say), which sets the stated rates
	// (loadModeRates).
	loadModeEnv = "ADMISSION_LOAD_MODE"
	// loadGitHubMixEnv names the measured GitHub mix scripts/e2e/github_mix.py wrote
	// (LOAD_GITHUB_MIX_FILE), which c-keeps-up-9x and c-hot-tree require.
	loadGitHubMixEnv = "ADMISSION_LOAD_GITHUB_MIX_FILE"
	// loadAckPatchEnv is the sha256 of the rig-only patch that logs each acknowledgement, which
	// c-hot-tree's daemon runs with (scripts/e2e/admission-pass-load-ack.patch), or none.
	loadAckPatchEnv = "ADMISSION_LOAD_ACK_PATCH"
	// loadHotTreeStopEnv set to burst-end is c-hot-tree's stop-before-drain control
	// (LOAD_HOT_TREE_STOP): the publishers stop with the burst and the daemon stops at once, with no
	// drain wait.
	loadHotTreeStopEnv = "ADMISSION_LOAD_HOT_TREE_STOP"
)

// loadProject is the seeded project, the placeholder the fixtures captured from the rig name.
const loadProject = "ACME"

// The variables the rig's builds of `legion` read the two sleeps from, Y inside each live records
// read (the patch's record.liveIssuesSleep) and X inside each pass's read (admit.passReadSleep),
// the turn patch its threshold (intake.turnHolderLong), and a hot-tree control's scratch commit
// the file c-hot-tree writes its burst's start to, RFC 3339 (loadBurstStartFile), once it is known.
const (
	loadLiveIssuesSleepDaemonEnv = "LEGION_RIG_LIVE_ISSUES_SLEEP"
	loadPassReadSleepDaemonEnv   = "LEGION_RIG_PASS_READ_SLEEP"
	loadTurnHoldLongDaemonEnv    = "LEGION_RIG_TURN_HOLD_LONG"
	loadBurstStartDaemonEnv      = "LEGION_RIG_BURST_START_FILE"
)

// loadBurstStartFile is where c-hot-tree writes its burst's start, beside the run's daemon.log.
func (r *loadRig) loadBurstStartFile() string { return filepath.Join(r.in.out, "burst-start") }

// loadPoolConns is the daemon's pool size, INFRA's: its deployment builds its DSN with
// pool_max_conns=32, where pgxpool's default is the machine's CPU count.
const loadPoolConns = 32

// loadControllerWake is the controller's wake interval, INFRA's: controller_wake_interval_seconds'
// default (config/keytable.go), which INFRA's rendered legion.yaml leaves unset. The daemon's
// first tick comes a minute after its runtime starts (daemon's firstControllerTick), and the next
// an hour after that, so a run sees one tick a boot (loadRig.awaitFirstTick).
const loadControllerWake = time.Hour

// loadRateFloor is the share of a stated rate a run must reach to count.
const loadRateFloor = 0.95

// loadInputs is one run's inputs (loadInputsOf).
type loadInputs struct {
	legion, arm, standin, contract, out string
	// mode is the driver's mode (loadModeEnv), and dispatchRate, githubRate and wakeRate its stated
	// rates a second (loadModeRates), the GitHub rate replaced by the measured mix's where one is
	// given: nine times it in c-keeps-up-9x, once in c-hot-tree.
	mode                               string
	dispatchRate, githubRate, wakeRate float64
	// githubMix is the measured GitHub mix (loadGitHubMixEnv), nil where none is given.
	githubMix *loadGitHubMix
	delay     time.Duration
	// liveIssuesSleep is Y and passReadSleep X (loadLiveIssuesSleepEnv, loadPassReadSleepEnv), and
	// turnHoldLong the turn line's threshold (loadTurnHoldLongEnv).
	liveIssuesSleep, passReadSleep, turnHoldLong time.Duration
	sleepPatch, turnPatch, rankPatch, commit     string
	scale                                        float64
	window                                       time.Duration
	natsURL                                      string
	natsPID                                      int
	adminDSN                                     string
}

// loadInputsOf reads the run's inputs, skipping where LEGION_E2E_NATS_URL is unset, which is a run
// outside the script (`go vet -tags e2e` and a plain `go test -tags e2e` compile it and skip), and
// failing on any other input the run cannot use.
func loadInputsOf(t *testing.T) loadInputs {
	t.Helper()
	in := loadInputs{natsURL: os.Getenv(liveNATSURLEnv)}
	if in.natsURL == "" {
		t.Skipf("%s is unset; scripts/e2e/admission-pass-load.sh starts the rig's PostgreSQL and nats-server and runs this driver", liveNATSURLEnv)
	}
	in.mode = os.Getenv(loadModeEnv)
	rates := loadModeRates(in.mode)
	in.dispatchRate, in.githubRate, in.wakeRate = rates.dispatch, rates.github, rates.wake
	if path := os.Getenv(loadGitHubMixEnv); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read the GitHub mix %s: %v", path, err)
		}
		if in.githubMix, err = readGitHubMix(data); err != nil {
			t.Fatalf("read the GitHub mix %s: %v", path, err)
		}
		switch in.mode {
		case "c-keeps-up-9x":
			in.githubRate = 9 * in.githubMix.Rate
		case "c-hot-tree":
			in.githubRate = in.githubMix.Rate
		}
	} else if in.mode == "c-keeps-up-9x" || in.mode == "c-hot-tree" {
		t.Fatalf("%s runs the measured GitHub mix: %s is required", in.mode, loadGitHubMixEnv)
	}
	if in.githubMix != nil && in.mode != "c-keeps-up-9x" && in.mode != "c-hot-tree" {
		t.Fatalf("%s names a GitHub mix, which only c-keeps-up-9x and c-hot-tree read; the %q mode runs its own rates", loadGitHubMixEnv, in.mode)
	}
	for _, required := range []struct {
		name string
		into *string
	}{{loadLegionEnv, &in.legion}, {loadArmEnv, &in.arm}, {loadStandinEnv, &in.standin}, {loadContractEnv, &in.contract},
		{loadOutEnv, &in.out}, {loadSleepPatchEnv, &in.sleepPatch}, {loadTurnPatchEnv, &in.turnPatch}, {loadRankPatchEnv, &in.rankPatch},
		{loadCommitEnv, &in.commit}, {"LEGION_TEST_PG_DSN", &in.adminDSN}} {
		if *required.into = os.Getenv(required.name); *required.into == "" {
			t.Fatalf("%s is required", required.name)
		}
	}
	if in.arm != "base" && in.arm != "head" {
		t.Fatalf("%s is %q, want base or head", loadArmEnv, in.arm)
	}
	delay, err := strconv.Atoi(cmp.Or(os.Getenv(loadDelayEnv), "0"))
	if err != nil || delay < 0 {
		t.Fatalf("%s is %q, want whole milliseconds", loadDelayEnv, os.Getenv(loadDelayEnv))
	}
	in.delay = time.Duration(delay) * time.Millisecond
	for _, sleep := range []struct {
		name, fallback string
		into           *time.Duration
	}{{loadLiveIssuesSleepEnv, "0s", &in.liveIssuesSleep}, {loadPassReadSleepEnv, "0s", &in.passReadSleep}, {loadTurnHoldLongEnv, "5s", &in.turnHoldLong}} {
		if *sleep.into, err = time.ParseDuration(cmp.Or(os.Getenv(sleep.name), sleep.fallback)); err != nil || *sleep.into < 0 {
			t.Fatalf("%s is %q, want a Go duration of 0 or more", sleep.name, os.Getenv(sleep.name))
		}
	}
	if in.scale, err = strconv.ParseFloat(cmp.Or(os.Getenv(loadScaleEnv), "1"), 64); err != nil || in.scale <= 0 || in.scale > 1 {
		t.Fatalf("%s is %q, want a share of INFRA's size in (0, 1]", loadScaleEnv, os.Getenv(loadScaleEnv))
	}
	if raw := os.Getenv(loadWindowEnv); raw != "" {
		if in.window, err = time.ParseDuration(raw); err != nil || in.window <= 0 {
			t.Fatalf("%s is %q, want a positive Go duration", loadWindowEnv, raw)
		}
	}
	if raw := os.Getenv(loadNATSPIDEnv); raw != "" {
		if in.natsPID, err = strconv.Atoi(raw); err != nil {
			t.Fatalf("%s is %q, want a pid", loadNATSPIDEnv, raw)
		}
	}
	if err := os.MkdirAll(in.out, 0o755); err != nil {
		t.Fatal(err)
	}
	return in
}

// ---- the seed -----------------------------------------------------------------------------------

// loadClass is the class of an issue an event is published on, as event-mix.json's class shares
// name them.
type loadClass string

const (
	classLine           loadClass = "line-root"
	classHolder         loadClass = "slot-holder"
	classOther          loadClass = "recorded-other"
	classOutOfTodo      loadClass = "unrecorded-out-of-todo"
	classTodoUnlabelled loadClass = "unrecorded-todo-unlabelled"
	classNewRoot        loadClass = "new-labelled-root"
)

// loadShape is the size of a seed: the issues the daemon records live, those of them waiting in
// the line, the roots holding a slot (P0 among them), the admission cap, the non-P0 slots left free
// under it, the roots whose planner's claim is mid-launch for a completion, the slot holders in
// reviewing, and the issues Dispatch holds that the daemon records not, of each of the two
// unrecorded classes.
type loadShape struct {
	live, line, holders, p0Holders, cap, free, completions, reviewers, unrecorded int
}

// infraShape is INFRA's admission at scale, read from the state route of 2026-12-09: a cap of 157
// and no P0 bound, 157 non-P0 slot holders and 227 P0 holders above the cap, 300 roots waiting
// (the spec's R3, beside the 282 the reading held), and 3,600 live records in all; 20 roots whose
// planner completes during a run and 5 holders whose review is approved. free is the non-P0 slots
// a mode leaves open under the cap (0 is INFRA's).
func infraShape(scale float64, free int) loadShape {
	of := func(n, least int) int { return max(least, int(math.Round(float64(n)*scale))) }
	s := loadShape{live: of(3600, 120), line: of(300, 12), cap: of(157, 6), p0Holders: of(227, 4),
		completions: of(20, 3), reviewers: of(5, 2), unrecorded: of(200, 20), free: free}
	s.holders = s.cap - free + s.p0Holders
	return s
}

// loadIssue is one issue of the seed: what the daemon records of it (where it is recorded) and
// what Dispatch's board holds.
type loadIssue struct {
	key, parent, tree string
	class             loadClass
	phase             phase.Phase
	status            string
	role              claim.Role
	p0, handed        bool
	recorded          bool
	rank              string
	seq               int64
	pr                int
	// head is the commit at the head of the issue's pull request, one of the seed repository's
	// commits on legion/<key> (seedRepository), "" for an issue with no pull request.
	head       string
	completion bool
	session    string
	// blockers is the open issues the root's blocked_by links name: each root of the seeded line
	// waits on one, so only the roots a step mints compete for the free slots. Every event of the
	// root carries them unchanged, and nil is an issue that names none.
	blockers []string
}

// loadSeed is the generated list both the records and the board are seeded from, and the next key
// a new issue takes.
type loadSeed struct {
	shape  loadShape
	issues []*loadIssue
	byKey  map[string]*loadIssue
	// line, holders, others, outOfTodo and unlabelled are the keys of each class, in seed order;
	// completions the holders whose planner completes, reviewers the holders in reviewing.
	line, holders, others, outOfTodo, unlabelled, completions, reviewers []string
	next                                                                 int
}

// loadHolderPhases is the phase each non-completion slot holder takes, in turn, and the worker
// whose claim the seed records for it. Each is a phase that keeps its slot with no binding: a
// holder in merging keeps one only with a live binding of its review approval (record.MainRule),
// which the seed holds none of, so the boot would give that slot back and the free count at the
// boot's settle would not be the seed's.
var loadHolderPhases = []struct {
	at   phase.Phase
	role claim.Role
}{
	{phase.Implementing, claim.RoleImplementer}, {phase.Testing, claim.RoleTester},
	{phase.Implementing, claim.RoleImplementer}, {phase.Testing, claim.RoleTester},
	{phase.Implementing, claim.RoleImplementer}, {phase.Testing, claim.RoleTester},
}

// newLoadSeed generates the seed of shape. The keys are ACME-1 and on, in this order: the slot
// holders (the P0 holders first, then the completion roots, the reviewers, and the rest), the line,
// the children of the running trees, and the two unrecorded pools.
func newLoadSeed(shape loadShape) *loadSeed {
	s := &loadSeed{shape: shape, byKey: map[string]*loadIssue{}}
	add := func(i *loadIssue) *loadIssue {
		s.next++
		i.key = fmt.Sprintf("%s-%d", loadProject, s.next)
		i.seq = 1
		i.rank = fmt.Sprintf("M%06d", s.next)
		if i.tree == "" && i.recorded {
			i.tree = i.key
		}
		s.issues = append(s.issues, i)
		s.byKey[i.key] = i
		return i
	}
	for n := range shape.holders {
		i := &loadIssue{class: classHolder, status: "in_progress", handed: true, recorded: true, p0: n < shape.p0Holders}
		switch rest := n - shape.p0Holders; {
		case rest >= 0 && rest < shape.completions:
			i.phase, i.role, i.completion = phase.Planning, claim.RolePlanner, true
		case rest >= shape.completions && rest < shape.completions+shape.reviewers:
			i.phase, i.role = phase.Reviewing, claim.RoleReviewer
		default:
			step := loadHolderPhases[n%len(loadHolderPhases)]
			i.phase, i.role = step.at, step.role
		}
		add(i)
		i.pr = 10000 + s.next
		s.holders = append(s.holders, i.key)
		if i.completion {
			s.completions = append(s.completions, i.key)
		}
		if i.phase == phase.Reviewing {
			s.reviewers = append(s.reviewers, i.key)
		}
	}
	for range shape.line {
		i := add(&loadIssue{class: classLine, phase: phase.Admitted, status: "todo", handed: true, recorded: true})
		s.line = append(s.line, i.key)
	}
	// A parent with open children waits in awaiting_children; it must not also be one of the
	// leaf holders whose phase the load completes. Keep the running subtrees separate from
	// those leaves, as the daemon's children-first rule requires.
	remaining := max(0, shape.live-shape.holders-shape.line)
	roots := make([]*loadIssue, 0, min(remaining/2, max(1, int(math.Round(210*float64(shape.live)/3600)))))
	for range cap(roots) {
		root := add(&loadIssue{class: classOther, phase: phase.AwaitingChildren, status: "in_progress",
			role: claim.RoleArchitect, recorded: true, handed: true})
		roots = append(roots, root)
		s.others = append(s.others, root.key)
	}
	for n := range remaining - len(roots) {
		root := roots[n%len(roots)]
		i := add(&loadIssue{class: classOther, parent: root.key, tree: root.key, phase: phase.Implementing, status: "in_progress",
			role: claim.RoleImplementer, recorded: true})
		s.others = append(s.others, i.key)
	}
	// The background line waits on running work that no step finishes, so the scripted roots
	// alone compete for the free slots, while every pass still reads and judges the whole line.
	for n, key := range s.line {
		s.byKey[key].blockers = []string{s.others[n%len(s.others)]}
	}
	for range shape.unrecorded {
		s.outOfTodo = append(s.outOfTodo, add(&loadIssue{class: classOutOfTodo, status: "in_progress"}).key)
		s.unlabelled = append(s.unlabelled, add(&loadIssue{class: classTodoUnlabelled, status: "todo"}).key)
	}
	for _, i := range s.issues {
		if i.role != "" {
			i.session = fmt.Sprintf("ses-%s-%s", strings.ToLower(i.key), i.role)
		}
	}
	return s
}

// newRoot mints a labelled root in todo with no parent, which the daemon records not yet, at the
// end of the board's rank, P0 where p0 asks.
func (s *loadSeed) newRoot(p0 bool) *loadIssue {
	s.next++
	i := &loadIssue{key: fmt.Sprintf("%s-%d", loadProject, s.next), class: classNewRoot, status: "todo", handed: true, p0: p0,
		rank: fmt.Sprintf("M%06d", s.next)}
	s.issues = append(s.issues, i)
	s.byKey[i.key] = i
	return i
}

// ---- the round-trip delay -----------------------------------------------------------------------

// delayProxy is a TCP proxy between the daemon and PostgreSQL that holds every chunk the daemon
// sends for delay before it passes it on, and passes the server's answers on at once, so each round
// trip the daemon makes takes delay longer and the bytes keep their order. Chunks are held by their
// arrival time, not one after another, so a burst of pipelined messages waits delay once.
type delayProxy struct {
	ln     net.Listener
	target string
	delay  time.Duration
	wg     sync.WaitGroup
}

func startDelayProxy(t *testing.T, target string, delay time.Duration) *delayProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &delayProxy{ln: ln, target: target, delay: delay}
	p.wg.Go(p.serve)
	t.Cleanup(func() { _ = ln.Close(); p.wg.Wait() })
	return p
}

func (p *delayProxy) addr() string { return p.ln.Addr().String() }

func (p *delayProxy) serve() {
	for {
		client, err := p.ln.Accept()
		if err != nil {
			return
		}
		go p.pipe(client)
	}
}

// pipe carries one connection: the client's bytes through the held queue, the server's straight
// back. Either side closing closes both.
func (p *delayProxy) pipe(client net.Conn) {
	server, err := net.DialTimeout("tcp", p.target, 5*time.Second)
	if err != nil {
		_ = client.Close()
		return
	}
	done := make(chan struct{}, 2)
	go func() {
		_, _ = io.Copy(client, server)
		done <- struct{}{}
	}()
	go func() {
		p.held(server, client)
		done <- struct{}{}
	}()
	<-done
	_ = client.Close()
	_ = server.Close()
	<-done
}

// held copies from src to dst, each chunk written delay after it was read.
func (p *delayProxy) held(dst io.Writer, src io.Reader) {
	if p.delay == 0 {
		_, _ = io.Copy(dst, src)
		return
	}
	type chunk struct {
		data []byte
		due  time.Time
	}
	queue := make(chan chunk, 4096)
	go func() {
		defer close(queue)
		buf := make([]byte, 64<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				queue <- chunk{data: slices.Clone(buf[:n]), due: time.Now().Add(p.delay)}
			}
			if err != nil {
				return
			}
		}
	}()
	for c := range queue {
		time.Sleep(time.Until(c.due))
		if _, err := dst.Write(c.data); err != nil {
			for range queue {
			}
			return
		}
	}
}

// ---- the rig ------------------------------------------------------------------------------------

// loadRig is one arm's run: its inputs, its seed, the stand-ins around the daemon (the board,
// Envoy's listener, GitHub), the daemon's database read directly and through the delay, the
// daemon's process, and the series the run writes as it goes.
type loadRig struct {
	t    *testing.T
	in   loadInputs
	seed *loadSeed
	// seedMu holds the seed's map and the draw's source, which the publishers share.
	seedMu  sync.Mutex
	rng     *rand.Rand
	board   *liveDispatch
	notices *noticeListener
	// reviews is the reviews the daemon's review submission route creates on GitHub's stand-in.
	reviews  githubReviews
	js       jetstream.JetStream
	stream   jetstream.Stream
	observer *loadEventObserver

	database string
	pool     *pgxpool.Pool
	admin    *pgxpool.Pool
	proxy    *delayProxy

	home, stateDir, config, logPath, envoyURL string
	// seedRepo is the repository every issue's repository starts from, and seedSHA the commit its
	// main stands at (seedRepository).
	seedRepo, seedSHA string
	// standinLog is the stand-ins' stderr, which the run's output keeps (standinOMP).
	standinLog   string
	env          []string
	ln           *net.TCPListener
	base         string
	client       *http.Client
	projectToken string
	cap          int
	// tail is the daemon's log as read so far (readLog).
	tail loadLogTail
	// liveQuery is pg_stat_statements' queryid of the live records read, found once
	// (liveIssuesSample).
	liveQuery int64

	mu     sync.Mutex
	proc   *exec.Cmd
	exited chan struct{}
	boots  int
	// booted is when the last boot's `legion start` was started.
	booted time.Time
	// published counts each kind's envelopes.
	published map[string]int
	// series is the raw readings the run writes as it goes, by file name.
	series map[string]*os.File
	// reports is each stand-in's report, by its claim token.
	reports map[string]standinReport
}

type loadEventRef struct {
	tree string
	fact bool
}

type loadEventObserver struct {
	mu     sync.Mutex
	events []loadObservedEvent
}

func (o *loadEventObserver) add(event loadObservedEvent) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, event)
}

func (o *loadEventObserver) snapshot() []loadObservedEvent {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.events)
}

// unfinished is how many published envelopes have no completion yet (loadObservedEvent.completed).
func (o *loadEventObserver) unfinished() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := 0
	for _, event := range o.events {
		if event.completed().IsZero() {
			n++
		}
	}
	return n
}

// loadHotTreeDrain bounds c-hot-tree's wait, after its window, for the envelopes published by the
// window's end to complete: twelve times the 10 s an other tree's fact may take at p99, so an
// envelope still unfinished then is not one the window cut short.
const loadHotTreeDrain = 2 * time.Minute

func (r *loadRig) observeEvents(ctx context.Context) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		r.observeEventPoll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// observeEventPoll is one poll of the hot-tree observer. A fact envelope completes at the first
// poll that finds its processed_events row, which a transaction makes visible only at its commit;
// the row's processed_at, the transaction's start, is never read here (recordProcessedAt reads it
// once after the window, as evidence). Each poll asks for at most the 5,000 oldest envelopes still
// waiting for a row. An envelope with no fact transaction completes at its acknowledgement, which
// the rig's acknowledgement record names by stream sequence. So does an envelope the rig labels a
// fact that the daemon acknowledged over 1 s ago with no row, such as a settlement of a pull
// request no issue records, which the daemon acknowledges with no fact transaction: a row is
// committed before its envelope is acknowledged, so such a row would already have been found, and
// the envelope leaves the polled set. Each consumer's acknowledgement floor is recorded as context
// only: it is the completed prefix, so it lags behind any unfinished earlier message.
func (r *loadRig) observeEventPoll(ctx context.Context) {
	polled := time.Now()
	events := r.observer.snapshot()
	slices.SortFunc(events, func(a, b loadObservedEvent) int { return a.Published.Compare(b.Published) })
	var ids []string
	for _, event := range events {
		if len(ids) == 5000 {
			break
		}
		if event.Fact && event.Committed.IsZero() && (event.Acknowledged.IsZero() || polled.Sub(event.Acknowledged) < time.Second) {
			ids = append(ids, event.ID)
		}
	}
	seen := map[string]bool{}
	if len(ids) != 0 {
		rows, err := r.pool.Query(ctx, "select source, event_id from processed_events where event_id = any($1)", ids)
		if err != nil {
			if ctx.Err() == nil {
				r.t.Errorf("observe committed events: %v", err)
			}
			return
		}
		for rows.Next() {
			var source, id string
			if err := rows.Scan(&source, &id); err != nil {
				rows.Close()
				r.t.Errorf("observe committed events: %v", err)
				return
			}
			seen[source+"\x00"+id] = true
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			r.t.Errorf("observe committed events: %v", err)
			return
		}
	}
	at := time.Now()
	acks := make(map[uint64]time.Time)
	for _, ack := range r.readLog().Acks {
		if _, ok := acks[ack.Sequence]; !ok {
			acks[ack.Sequence] = ack.At
		}
	}
	floors := make(map[string]uint64)
	for n, name := range loadConsumers {
		consumer, err := r.js.Consumer(ctx, "ENVOY_NOTIFICATIONS", name)
		if err != nil {
			continue
		}
		info, err := consumer.Info(ctx)
		if err == nil {
			floors[[]string{"dispatch", "github", "envoy"}[n]] = info.AckFloor.Stream
		}
	}
	floorAt := time.Now()
	r.observer.mu.Lock()
	defer r.observer.mu.Unlock()
	for n := range r.observer.events {
		event := &r.observer.events[n]
		if event.Committed.IsZero() && seen[event.Source+"\x00"+event.ID] {
			event.Committed = at
		}
		if event.Acknowledged.IsZero() {
			event.Acknowledged = acks[event.Sequence]
		}
		if event.Floor.IsZero() && floors[event.Source] >= event.Sequence {
			event.Floor = floorAt
		}
	}
}

// recordProcessedAt reads, once after the window, the processed_at of every fact envelope's
// processed_events row onto its ProcessedAt: evidence only, the time its transaction started, so a
// fact held between its start and its commit shows an early processed_at beside a late completion.
// It never sets a completion.
func (r *loadRig) recordProcessedAt(ctx context.Context) {
	events := r.observer.snapshot()
	var ids []string
	for _, event := range events {
		if event.Fact {
			ids = append(ids, event.ID)
		}
	}
	rows, err := r.pool.Query(ctx, "select source, event_id, processed_at from processed_events where event_id = any($1)", ids)
	if err != nil {
		r.t.Errorf("read the facts' processed_at: %v", err)
		return
	}
	at := map[string]time.Time{}
	for rows.Next() {
		var source, id string
		var processed time.Time
		if err := rows.Scan(&source, &id, &processed); err != nil {
			rows.Close()
			r.t.Errorf("read the facts' processed_at: %v", err)
			return
		}
		at[source+"\x00"+id] = processed
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		r.t.Errorf("read the facts' processed_at: %v", err)
		return
	}
	r.observer.mu.Lock()
	defer r.observer.mu.Unlock()
	for n := range r.observer.events {
		event := &r.observer.events[n]
		event.ProcessedAt = at[event.Source+"\x00"+event.ID]
	}
}

// loadLogTail is the daemon's log read up to offset: every whole line before it, read once, and
// the line the daemon was still writing there.
type loadLogTail struct {
	mu      sync.Mutex
	offset  int64
	partial []byte
	log     loadLog
}

// standinReport is what the OMP stand-in wrote of its launch (omp-standin.go's Report): the
// session, the claim and the secret a driver acts as it with.
type standinReport struct {
	Pid        int    `json:"pid"`
	SessionID  string `json:"sessionId"`
	ClaimToken string `json:"claimToken"`
	Secret     string `json:"secret"`
}

// startLoadRig seeds the arm's database and the board from shape, starts every stand-in and the
// delay, and writes the daemon's configuration; boot starts the daemon.
func startLoadRig(t *testing.T, in loadInputs, shape loadShape) *loadRig {
	t.Helper()
	r := &loadRig{t: t, in: in, seed: newLoadSeed(shape), rng: rand.New(rand.NewPCG(8673, 1)), cap: shape.cap,
		published: map[string]int{}, series: map[string]*os.File{}, reports: map[string]standinReport{},
		client: &http.Client{Timeout: 2 * time.Minute}}
	var err error
	if r.projectToken, err = claim.ProjectToken(loadProject); err != nil {
		t.Fatal(err)
	}
	r.note("arm %s: %s, seed of %d live issues (%d waiting, %d holding slots, %d of them P0), cap %d, delay %s, Y %s in each live records read, X %s in each pass's read",
		in.arm, in.legion, shape.live, shape.line, shape.holders, shape.p0Holders, shape.cap, in.delay, in.liveIssuesSleep, in.passReadSleep)
	r.openDatabase()
	r.openStream()
	r.startBoard()
	r.seedRepo, r.seedSHA = r.seedRepository()
	r.seedRecords()
	r.writeConfig()
	r.seedBootWork()
	return r
}

// seedBootWork writes what a production daemon's records hold of the boot's own work, with the
// engine the arm's configuration builds (engineConfig), on the direct connection, never through
// the delay proxy. The engine's own boot pass over the runs no start counted
// (workflow.Engine.OpenUncountedRuns), in one transaction, which opens none: the seed writes the
// step_starts row of every run it stands in (seedRecords' recordtest.SeedAt), as a production
// daemon holds one for each run in progress. And the once-only record of the cutover merger repair
// (event id cutover-merger-repair:<project>, which a production daemon's processed_events holds
// since its first boot of that release): the real fact, applied once through the engine, as the
// daemon's repairCutoverMergers applies it. This engine holds no pod records (Config.Pods), so its
// repair owes no merger; the daemon's would owe none either, since the repair owes only a merger
// the idle release suspended and every seeded claim is operator-suspended. Without these records
// every boot opens a run for each running issue and repairs the whole project, work no production
// boot does; with them each boot opens none and takes the repair as a duplicate, as a production
// boot does.
// The boot's other steps up to the consumers' start keep no once-only record: they run at every
// boot, as production's do.
func (r *loadRig) seedBootWork() {
	t := r.t
	ctx := t.Context()
	cfg, err := config.LoadForValidation(r.config, nil)
	if err != nil {
		t.Fatalf("load the arm's configuration %s: %v", r.config, err)
	}
	engine := workflow.New(record.NewStore(), engineConfig(cfg, "", nil), quietLogger(), workflowtest.Core)
	st, err := store.Open(ctx, r.dsnFor(r.in.adminDSN, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	started := time.Now()
	opened := 0
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		opened, err = engine.OpenUncountedRuns(ctx, tx)
		return err
	}); err != nil {
		t.Fatalf("open the seeded runs: %v", err)
	}
	r.note("the seed's runs: the engine's own pass opened %d in %s", opened, time.Since(started).Round(time.Millisecond))
	started = time.Now()
	result, err := intake.ApplyFact(ctx, st.Pool(), "daemon", cutoverRepairEventID, intake.CutoverMergerRepair{}, engine)
	if err != nil {
		t.Fatalf("apply the cutover merger repair once: %v", err)
	}
	r.note("the seed's cutover merger repair: applied once (duplicate %t) in %s", result.Duplicate, time.Since(started).Round(time.Millisecond))
}

// cutoverRepairEventID is the one event id the project keeps for the cutover merger repair
// (internal/daemon's repairCutoverMergers).
const cutoverRepairEventID = "cutover-merger-repair:" + loadProject

// checkBootSteps fails the run where the boot after before, the log as it stood before the boot,
// did once-only work no production boot does: it opened runs no start counted (loadOpenedRunsMsg),
// or it ran the cutover merger repair rather than taking it as a duplicate (loadCutoverRepairMsg),
// or it wrote no line of the repair at all.
func (r *loadRig) checkBootSteps(before loadLog) {
	log := r.readLog()
	opened, repairs, duplicates := 0, 0, 0
	for _, o := range log.OpenedRuns[len(before.OpenedRuns):] {
		opened += o.Count
	}
	for _, c := range log.Repairs[len(before.Repairs):] {
		if c.Duplicate {
			duplicates++
		} else {
			repairs++
		}
	}
	r.note("boot %d opened %d run(s) no start of this release counted; the cutover merger repair ran %d time(s) and was a duplicate %d time(s)",
		r.boots, opened, repairs, duplicates)
	switch {
	case opened > 0:
		r.t.Fatalf("boot %d opened %d run(s) no start of this release counted, which no production boot does: the seed lacks their step_starts rows", r.boots, opened)
	case repairs > 0:
		r.t.Fatalf("boot %d ran the cutover merger repair rather than taking it as a duplicate, which no production boot does: the seed lacks its once-only record", r.boots)
	case duplicates == 0:
		r.t.Fatalf("boot %d wrote no line of the cutover merger repair, so the rig cannot tell whether it ran", r.boots)
	}
}

// note prints what the run drove or read under the running step.
func (r *loadRig) note(format string, args ...any) {
	fmt.Printf("   "+format+"\n", args...)
}

// step runs one part of a mode between `== name` and `ok name (<s>s)`.
func (r *loadRig) step(name string, body func()) {
	started := time.Now()
	fmt.Printf("== %s\n", name)
	body()
	fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
}

// openDatabase creates the arm's database on the PostgreSQL LEGION_TEST_PG_DSN names, by file copy
// and with JIT off as production's Cloud SQL database has it (docs/testing.md, "A database a Go
// test creates"; the rig's server runs with jit=off too), migrates it with this build's
// migrations, and opens the delay in front of it for the daemon.
func (r *loadRig) openDatabase() {
	t := r.t
	ctx := t.Context()
	admin, err := pgxpool.New(ctx, r.in.adminDSN)
	if err != nil {
		t.Fatalf("open the admin database: %v", err)
	}
	t.Cleanup(admin.Close)
	r.admin = admin
	r.database = "legion_admission_load"
	if _, err := admin.Exec(ctx, "drop database if exists "+r.database+" with (force)"); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "create database "+r.database+" strategy file_copy"); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, testdb.WithoutJIT(r.database)); err != nil {
		t.Fatal(err)
	}
	direct := r.dsnFor(r.in.adminDSN, "")
	st, err := store.Open(ctx, direct)
	if err != nil {
		t.Fatalf("open the arm's database: %v", err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the arm's database: %v", err)
	}
	st.Close()
	if r.pool, err = pgxpool.New(ctx, direct); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.pool.Close)
	parsed, err := url.Parse(r.in.adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	r.proxy = startDelayProxy(t, parsed.Host, r.in.delay)
}

// dsnFor is admin's DSN on the arm's database, at host where it is given (the delay's address).
func (r *loadRig) dsnFor(admin, host string) string {
	parsed, err := url.Parse(admin)
	if err != nil {
		r.t.Fatal(err)
	}
	parsed.Path = "/" + r.database
	if host != "" {
		parsed.Host = host
	}
	return parsed.String()
}

// openStream makes the stream the daemon's intake consumes.
func (r *loadRig) openStream() {
	r.js = workflowJetStream(r.t, r.in.natsURL)
	r.stream = testnats.CreateStream(r.t, r.js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
}

// startBoard starts the board (dispatch_board_test.go's liveDispatch) with every seeded issue on it,
// in front of the listing filters a whole daemon reads it with, and Envoy's listener. The board also
// stores each Dispatch event the publishers send and answers the daemon's read-back of it
// (publishIssue), in this process, so a run measures no Dispatch API time for that read.
func (r *loadRig) startBoard() {
	t := r.t
	r.board = &liveDispatch{t: t, project: loadProject, lists: true, issues: map[string]liveDispatchIssue{}, handoffs: map[string]map[string]any{},
		steps: map[string]map[string]any{}, plans: map[string]map[string]any{}}
	for _, i := range r.seed.issues {
		r.placeOnBoard(i)
	}
	// A build that refuses the shared bearer is on dispatch_token_broker (writeConfig), and its boot
	// reads whoami and publishes its controller with the token it trades at the package's broker.
	server := httptest.NewServer(sharedScratchBroker().answersWhoami(http.HandlerFunc(r.serveBoard)))
	t.Cleanup(server.Close)
	r.board.url = server.URL
	r.notices = newNoticeListener()
	envoy := httptest.NewServer(r.notices)
	t.Cleanup(envoy.Close)
	r.envoyURL = envoy.URL
}

// placeOnBoard puts i on the board as the seed or its last event left it.
func (r *loadRig) placeOnBoard(i *loadIssue) {
	r.board.place(i.key, i.status, i.parent, i.handed)
	r.board.sequence(i.key, i.rank, i.seq)
	if i.blockers != nil {
		r.board.block(i.key, i.blockers)
	}
	level := i.priorityLevel()
	r.board.prioritize(i.key, liveDispatchPriority{own: &level, resolved: &level, from: i.key})
}

// priorityLevel is i's Dispatch priority level: 0 for a P0, 2 for every other issue of the seed.
func (i *loadIssue) priorityLevel() int {
	if i.p0 {
		return 0
	}
	return 2
}

// serveBoard answers the listings a whole daemon makes that the board answers whole (every issue,
// whatever the query asks), the children of an issue and the parked labelled roots, by the query,
// and hands every other request to the board.
func (r *loadRig) serveBoard(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet || req.URL.Path != "/api/v1/issues" {
		r.board.ServeHTTP(w, req)
		return
	}
	query := req.URL.Query()
	if query.Get("project") == loadProject && query.Get("parent") == "" && query.Get("label") == "" && query.Get("status") == "" {
		r.board.ServeHTTP(w, req)
		return
	}
	r.board.mu.Lock()
	listed := []map[string]any{}
	for key, issue := range r.board.issues {
		switch {
		case query.Get("parent") != "" && issue.parent != query.Get("parent"):
			continue
		case query.Get("label") != "" && !(query.Get("label") == "legion" && issue.handed):
			continue
		case query.Get("status") != "" && !slices.Contains(query["status"], issue.status):
			continue
		}
		listed = append(listed, r.board.issueBody(key))
	}
	r.board.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(listed); err != nil && !clientGone(req, err) {
		r.t.Errorf("write the board's filtered listing: %v", err)
	}
}

// seedRecords writes every recorded issue of the seed into the arm's database as the daemon holds
// it at its boot, each standing at its phase as the workflow leaves it there (recordtest.SeedAt):
// each slot holder its tree's root with its slot, its lifecycle open, its pull request and its
// worker's claim on the open run of its step, operator-suspended with its session kept (the boot
// resumes no such claim), and each reviewer's entry on its run (recordtest.SeedEntry); a
// completion root's planner mid-launch with its start's task pending, so the boot starts its
// stand-in; each running child's implementer operator-suspended; each parent of running children
// in awaiting_children, its wait holding its task's start of implementing; each root of the line
// in todo. Phase rows match the seeded claims, so the boot owes no entry repair.
func (r *loadRig) seedRecords() {
	t := r.t
	ctx := t.Context()
	records := record.NewStore()
	started := time.Now()
	blocking := map[string]bool{}
	for _, key := range r.seed.line {
		for _, blocker := range r.seed.byKey[key].blockers {
			blocking[blocker] = true
		}
	}
	// The state directory is a short directory of its own: the worker stream's unix socket is
	// bound under it, and a socket path is bounded at 108 bytes (shortTempDir).
	r.home, r.stateDir = shortTempDir(t), shortTempDir(t)
	if err := os.MkdirAll(filepath.Join(r.stateDir, "prompts"), 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, r.dsnFor(r.in.adminDSN, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	slot := 0
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		slot = 0
		for _, i := range r.seed.issues {
			if !i.recorded {
				continue
			}
			parent := record.ParentOf(i.parent)
			priority := record.P2
			if i.p0 {
				priority = record.P0
			}
			issue := record.Issue{
				Key: i.key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Project: loadProject, Tree: i.tree, Parent: parent,
				Title: i.key, Phase: i.phase, Generation: 1, Status: i.status, DispatchStatus: i.status, Rank: i.rank,
				LastDispatchSeq: i.seq, HandedOver: i.handed, Priority: priority, Resolved: record.Resolved{Priority: priority, From: i.key, Known: true},
			}
			// WriteIssue writes a new issue at admitted. An issue the seed stands at a working phase
			// (planning, implementing, testing, reviewing) is seeded there with its default plan and
			// the open run of its place, as the workflow's entry into the phase writes them: the
			// engine reads a planner or reviewer of an issue at admitted as having no open step, and
			// gives it no phase task.
			switch i.phase {
			case phase.Admitted, phase.AwaitingChildren:
				if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
					return err
				}
			default:
				if _, err := recordtest.SeedAt(ctx, tx, records, issue, i.phase); err != nil {
					return err
				}
			}
			if i.phase == phase.AwaitingChildren {
				// A wait on children holds the start of one task of the issue's own plan at its
				// generation, which owns it (record.ChildrenWait.Owner): the seed writes that plan,
				// one running implementation task, and the wait after it.
				v := record.PlanVersion{Issue: i.key, Generation: 1, Version: 1, ArtifactID: "plan-" + i.key, Source: record.PlanSourceOwner,
					GivenBy: mustClaimToken(t, i.key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
				task := record.PlanTask{Issue: i.key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Continue " + i.key + ".", State: record.TaskRunning}
				steps := []record.PlanStep{{Issue: i.key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation"}}
				if err := records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
					return err
				}
				owner, err := recordtest.TaskOf(ctx, tx, records, i.key, 1, "a")
				if err != nil {
					return err
				}
				since := time.Now().Add(-time.Hour)
				issue.ChildrenWaitedAt = &since
				issue.ChildrenWait = &record.ChildrenWait{Owner: owner, Start: phase.Implementing, Task: "Continue " + i.key,
					Reason: "the seeded tree waits for its open children", Since: since}
				if err := records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: phase.AwaitingChildren}); err != nil {
					return err
				}
			}
			// What Dispatch says of a blocked root and of its blocker, as the blockers mirror
			// writes it from an event: the boot listing and every later event say the same.
			if len(i.blockers) > 0 || blocking[i.key] {
				if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: i.key, Project: loadProject, Seq: i.seq,
					Status: record.Carry(i.status), Parent: record.Carry(i.parent), Blockers: record.Carry(slices.Clone(i.blockers))}); err != nil {
					return err
				}
			}
			if i.role != "" {
				if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: i.key, Role: i.role, Claim: r.token(i.key, i.role)}); err != nil {
					return err
				}
			}
			if i.role == claim.RoleReviewer {
				if _, err := recordtest.SeedEntry(ctx, tx, records, i.key, claim.RoleReviewer, record.RunEntry{Entry: 1, Task: "Review " + i.key},
					time.Now().Add(-time.Hour)); err != nil {
					return err
				}
			}
			if i.class != classHolder {
				continue
			}
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: i.key, Index: slot, AdmittedAt: time.Now()}); err != nil {
				return err
			}
			slot++
			if i.pr != 0 && !i.completion {
				if err := records.PutPullRequest(ctx, tx, record.PullRequest{
					Issue: i.key, Repo: liveRepo, Number: i.pr, Branch: "legion/" + i.key, HeadSHA: i.head,
					HeadUpdatedAt: time.Now().Add(-time.Hour).UTC(), State: record.PullRequestOpen,
				}); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the records: %v", err)
	}
	claims := 0
	for _, i := range r.seed.issues {
		if !i.recorded {
			continue
		}
		if i.parent == "" && i.phase != phase.Admitted {
			if _, err := st.OpenTreeLifecycle(ctx, r.projectToken, i.key, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatalf("open the lifecycle of %s: %v", i.key, err)
			}
		}
		if i.role == "" {
			continue
		}
		token := r.token(i.key, i.role)
		held := supervise.Claim{Token: token, Project: r.projectToken, Tree: i.tree, Issue: i.key, Role: i.role, Generation: 1,
			State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator, Session: i.session,
			SessionFile:   filepath.Join(r.home, "sessions", i.session+".jsonl"),
			BootTokenHash: supervise.HashBootToken("seeded-" + i.key), ServingGeneration: 1}
		if i.role == claim.RoleReviewer {
			held.GivenEntry, held.ServedEntry = 1, 1
		}
		// Each completion root's planner and each reviewer stand in a launch the previous daemon did
		// not finish, which the boot launches again: the load completes the planners and approves
		// each reviewer's pull request with the session its stand-in registers. An operator-suspended
		// claim is one nothing wakes (Job admission-pass-load-d9rnd: no reviewer stand-in registered
		// within 5 minutes on either arm).
		if i.completion || i.role == claim.RoleReviewer {
			held.State, held.SuspendedBy, held.Session, held.SessionFile = supervise.StateLaunching, "", "", ""
			held.BootTokenHash = supervise.HashBootToken("interrupted-" + i.key)
		}
		if _, err := st.AdmitClaim(ctx, held); err != nil {
			t.Fatalf("record the claim %s: %v", token, err)
		}
		claims++
		if !i.completion {
			continue
		}
		if err := st.PutDelivery(ctx, token, supervise.Delivery{
			ID: "seeded-start-" + i.key, Task: "Plan it.", Generation: 1, Phase: phase.Planning, QueuedAt: time.Now(),
		}); err != nil {
			t.Fatalf("record the start of %s left pending: %v", token, err)
		}
		if err := os.WriteFile(filepath.Join(r.stateDir, "prompts", string(token)+".md"), []byte("Plan it."), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r.note("seeded %d records, %d slots and %d claims in %s", len(r.seed.byKey)-2*r.seed.shape.unrecorded, slot, claims,
		time.Since(started).Round(time.Millisecond))
}

// token is the claim token of role on key.
func (r *loadRig) token(key string, role claim.Role) claim.Token {
	token, err := claim.NewToken(r.projectToken, key, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

// writeConfig writes the daemon's legion.yaml and its environment: runtime tmux with the OMP
// stand-in, the board as Dispatch, the listener as Envoy, the loopback GitHub through its CONNECT
// proxy, the arm's database through the delay with INFRA's pool of 32 connections, the held API
// socket, the controller's wake at INFRA's interval (loadControllerWake), and the two sleeps, Y
// inside each live records read and X inside each pass's read.
func (r *loadRig) writeConfig() {
	t := r.t
	var wrapper string
	wrapper, r.standinLog = standinOMP(t, r.home, r.in.contract, r.in.standin)
	seedRepo, seedSHA := r.seedRepo, r.seedSHA
	gitRoot := filepath.Join(r.home, "git")
	local := filepath.Join(gitRoot, "acme", "widgets")
	if err := os.MkdirAll(filepath.Dir(local), 0o700); err != nil {
		t.Fatal(err)
	}
	git := fixturegit.Isolated(t, r.home).With("GIT_ALLOW_PROTOCOL=file")
	git.Run(r.home, fixturegit.InitBare(local, "main")...)
	// A full fetch, not --depth=1: git refuses a clone's refs from a shallow origin ("shallow roots
	// are not allowed to be updated"), so the daemon's `jj git clone` would track no main, and every
	// launch's workspace would be refused for an untracked main@origin. Every branch, so each pull
	// request's head is a commit the daemon can fetch.
	git.Run(local, "git", "fetch", seedRepo, "refs/heads/*:refs/heads/*")
	proxy, ca := loopbackGitHub(t, gitRoot, seedSHA, r.serveGitHub)
	ln, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	r.ln = ln.(*net.TCPListener)
	t.Cleanup(func() { _ = r.ln.Close() })
	host, port, _ := net.SplitHostPort(r.ln.Addr().String())
	r.base = "http://" + r.ln.Addr().String()
	files := t.TempDir()
	operator := filepath.Join(files, "operator-token")
	dispatchToken := filepath.Join(files, "dispatch-token")
	for path, body := range map[string]string{operator: testOperatorToken + "\n", dispatchToken: workflowDispatchToken + "\n"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	app := func(role string) string {
		release := fmt.Sprintf(`{"installations":{"acme":{"installation_id":77,"token":"ghs_%s_fixture","expires_at":%q}}}`, role, time.Now().Add(6*time.Hour).UTC().Format(time.RFC3339))
		return `printf '%s\n' ` + shellQuote(release)
	}
	r.config = filepath.Join(files, "legion.yaml")
	dsn, err := url.Parse(r.dsnFor(r.in.adminDSN, r.proxy.addr()))
	if err != nil {
		t.Fatal(err)
	}
	query := dsn.Query()
	query.Set("pool_max_conns", strconv.Itoa(loadPoolConns))
	dsn.RawQuery = query.Encode()
	// Each arm's build says how its daemon presents itself to Dispatch: a build carrying the boot's
	// refusal of the shared bearer trades at the package's broker, and an older one keeps the
	// bearer, which it may not take the broker beside under tmux.
	broker := ""
	if archivedRefusesTheSharedBearer(t, r.in.legion) {
		broker = "dispatch_token_broker: true\n"
	}
	body := fmt.Sprintf(`project: %s
bind: %s
port: %s
daemon_url: %q
postgres_dsn: %q
state_dir: %q
operator_token_file: %q
dispatch_url: %q
dispatch_token_file: %q
%senvoy_url: %q
nats_urls: [%q]
admission_cap: %d
worker_wakes_per_minute: 0
controller_wake_interval_seconds: %d
projects: {%s: {}}
omp_invocation: %q
github_apps:
  implement: {app_id: "1", token_command: %q}
  review: {app_id: "2", token_command: %q}
`, loadProject, host, port, r.base, dsn.String(), r.stateDir, operator, r.board.url, dispatchToken, broker, r.envoyURL,
		r.in.natsURL, r.cap, int(loadControllerWake.Seconds()), loadProject, wrapper, app("implement"), app("review"))
	if err := os.WriteFile(r.config, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	r.env = append(archivedDaemonEnv(r.home, r.stateDir, r.in.legion, wrapper, proxy, ca),
		loadLiveIssuesSleepDaemonEnv+"="+r.in.liveIssuesSleep.String(), loadPassReadSleepDaemonEnv+"="+r.in.passReadSleep.String(),
		loadTurnHoldLongDaemonEnv+"="+r.in.turnHoldLong.String(), loadBurstStartDaemonEnv+"="+r.loadBurstStartFile())
	if broker != "" {
		r.env = sharedScratchBroker().withDaemonIdentity(r.env)
	}
	r.note("the %s arm's legion %s: dispatch_token_broker %t", r.in.arm, r.in.legion, broker != "")
	r.logPath = filepath.Join(r.in.out, "daemon.log")
	t.Cleanup(func() {
		cleanup := exec.Command("tmux", "-L", "legion-"+strings.ToLower(loadProject), "kill-server")
		cleanup.Env = r.env
		_ = cleanup.Run()
	})
}

// seedRepository makes the one commit every issue's repository starts from, in a repository of
// the run's own, and one commit on it for each issue's pull request, on legion/<key>: a reviewer's
// launch reads its pull request's base and head commits from GitHub and fetches both
// (readReviewBase, workspace.PrepareReviewObjects), so neither may be a made-up ID.
func (r *loadRig) seedRepository() (string, string) {
	work := r.t.TempDir()
	repo := filepath.Join(work, "seed")
	git := fixturegit.Isolated(r.t, work).With("GIT_ALLOW_PROTOCOL=file")
	git.Run(work, fixturegit.InitWorkTree(repo, "main")...)
	if err := os.WriteFile(filepath.Join(repo, "README"), []byte("Admission load fixture\n"), 0o600); err != nil {
		r.t.Fatal(err)
	}
	git.Run(repo, "git", "add", "README")
	tree := git.Run(repo, "git", "write-tree")
	sha := git.Run(repo, "git", "commit-tree", tree, "-m", "Seed the admission load fixture")
	git.Run(repo, "git", "update-ref", "refs/heads/main", sha)
	for _, i := range r.seed.issues {
		if i.pr == 0 {
			continue
		}
		i.head = git.Run(repo, "git", "commit-tree", tree, "-p", sha, "-m", "The work of "+i.key)
		git.Run(repo, "git", "update-ref", "refs/heads/legion/"+i.key, i.head)
	}
	return repo, sha
}

// serveGitHub serves the seeded pull requests' real read surfaces and the reviews the daemon
// creates. In particular an approval cannot settle while the daemon's merge-state read gets 404,
// even though its event was applied.
func (r *loadRig) serveGitHub(w http.ResponseWriter, req *http.Request) bool {
	if r.reviews.serve(w, req) {
		return true
	}
	number, pull := strings.CutPrefix(req.URL.Path, "/repos/"+liveRepo+"/pulls/")
	if !pull || req.Method != http.MethodGet || strings.Contains(number, "/") {
		return false
	}
	n, err := strconv.Atoi(number)
	if err != nil {
		return false
	}
	issue := r.issue(fmt.Sprintf("%s-%d", loadProject, n-10000))
	if issue == nil || issue.pr != n {
		return false
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"number": n, "state": "open", "merged": false, "draft": false,
		"mergeable": true, "mergeable_state": "clean",
		"head": map[string]any{"ref": "legion/" + issue.key, "sha": issue.head,
			"repo": map[string]string{"full_name": liveRepo}},
		"base":                map[string]any{"ref": "main", "sha": r.seedSHA, "repo": map[string]string{"full_name": liveRepo}},
		"requested_reviewers": []any{}, "requested_teams": []any{},
	})
	return true
}

// ---- the daemon ---------------------------------------------------------------------------------

// boot starts the arm's `legion start` on the held socket, its log appended to the run's
// daemon.log, and returns once /healthz answers 200.
func (r *loadRig) boot() {
	t := r.t
	t.Helper()
	fd, err := r.ln.File()
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	logs, err := os.OpenFile(r.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	before := r.readLog()
	cmd := exec.Command(r.in.legion, "start", "--config", r.config)
	cmd.Dir, cmd.Env, cmd.ExtraFiles = r.home, r.env, []*os.File{fd}
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); logs.Close(); close(exited) }()
	r.mu.Lock()
	r.proc, r.exited = cmd, exited
	r.boots++
	r.booted = time.Now()
	r.mu.Unlock()
	t.Cleanup(r.stop)
	started := time.Now()
	if !testwait.Holds(10*time.Minute, 100*time.Millisecond, func() bool {
		select {
		case <-exited:
			t.Fatalf("the daemon exited at its boot: %s", cmd.ProcessState)
		default:
		}
		resp, err := pollClient.Get(r.base + "/healthz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}) {
		t.Fatalf("the daemon did not serve /healthz within 10 minutes; see %s", r.logPath)
	}
	r.note("boot %d: legion start serves %s at %s after %s", r.boots, loadProject, r.base, time.Since(started).Round(time.Millisecond))
	r.checkBootSteps(before)
}

// stop ends the daemon with SIGTERM, as a deployment's restart does, and kills it after 25 s.
func (r *loadRig) stop() {
	r.mu.Lock()
	cmd, exited := r.proc, r.exited
	r.proc = nil
	r.mu.Unlock()
	if cmd != nil {
		stopLegion(cmd, exited)
	}
}

// request sends one request to the daemon as the operator, and returns the status and the body.
func (r *loadRig) request(method, path string, body any) (int, []byte) {
	r.t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			r.t.Fatal(err)
		}
		reader = strings.NewReader(string(encoded))
	}
	req, err := http.NewRequestWithContext(r.t.Context(), method, r.base+path, reader)
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testOperatorToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		r.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	answered, err := io.ReadAll(resp.Body)
	if err != nil {
		r.t.Fatalf("read the answer to %s %s: %v", method, path, err)
	}
	return resp.StatusCode, answered
}

// state is GET /legion/v1/state's body; any other answer than 200 fails the run.
func (r *loadRig) state() []byte {
	body, refused := r.stateAnswer()
	if refused != "" {
		r.t.Fatalf("GET /legion/v1/state = %s", refused)
	}
	return body
}

// stateAnswer is GET /legion/v1/state's body, or where the route answered other than 200, its
// status and body as refused. The route answers 500 `state unavailable` once its read waits out
// its own bound (api's stateReadBound), which it does while every connection of the daemon's pool
// waits behind a fact that holds the fact lock.
func (r *loadRig) stateAnswer() (body []byte, refused string) {
	status, body := r.request(http.MethodGet, "/legion/v1/state", nil)
	if status != http.StatusOK {
		return nil, fmt.Sprintf("%d %s", status, strings.TrimSpace(string(body)))
	}
	return body, ""
}

// setP0Bound sets the project's P0 bound through the operator's route (api's p0_bound.go).
func (r *loadRig) setP0Bound(bound int) {
	status, body := r.request(http.MethodPost, "/legion/v1/operator/project/p0-bound", api.OperatorP0BoundRequest{Bound: &bound, Reason: "the admission load rig sets the P0 bound"})
	if status != http.StatusOK {
		r.t.Fatalf("set the P0 bound to %d = %d %s", bound, status, body)
	}
}

// readLog reads the daemon's log as it stands: each whole line written since the last read, once,
// onto every line read before (loadLogTail), so a wait that reads it every 250 ms decodes each
// line once. Before the first boot there is no log, and it reads nothing.
func (r *loadRig) readLog() loadLog {
	r.t.Helper()
	tail := &r.tail
	tail.mu.Lock()
	defer tail.mu.Unlock()
	file, err := os.Open(r.logPath)
	if os.IsNotExist(err) {
		return tail.log
	}
	if err != nil {
		r.t.Fatalf("open the daemon's log: %v", err)
	}
	defer file.Close()
	if _, err := file.Seek(tail.offset, io.SeekStart); err != nil {
		r.t.Fatalf("seek the daemon's log %s: %v", r.logPath, err)
	}
	written, err := io.ReadAll(file)
	if err != nil {
		r.t.Fatalf("read the daemon's log %s: %v", r.logPath, err)
	}
	tail.offset += int64(len(written))
	unread := append(tail.partial, written...)
	end := bytes.LastIndexByte(unread, '\n') + 1
	tail.partial = slices.Clone(unread[end:])
	if err := tail.log.read(bytes.NewReader(unread[:end])); err != nil {
		r.t.Fatalf("read the daemon's log %s: %v", r.logPath, err)
	}
	return tail.log
}

// awaitLog waits up to bound for the daemon's log to hold what holds reads, and answers the log
// it last read and whether it held.
func (r *loadRig) awaitLog(bound time.Duration, holds func(loadLog) bool) (loadLog, bool) {
	var log loadLog
	held := testwait.Holds(bound, 250*time.Millisecond, func() bool {
		log = r.readLog()
		return holds(log)
	})
	return log, held
}

// passesSince is each pass line of log that began at or after since.
func passesSince(log loadLog, since time.Time) []loadPass {
	var passes []loadPass
	for _, p := range log.Passes {
		if !p.Began.Before(since) {
			passes = append(passes, p)
		}
	}
	return passes
}

// ---- the publishers -----------------------------------------------------------------------------

// count records one publish of kind.
func (r *loadRig) count(kind string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.published[kind]++
}

// publish puts one Envoy envelope on the stream in the fixtures' shape (intake/testdata), and
// answers its event id.
func (r *loadRig) publish(kind, subject, source, eventID, summary, payload string, observation ...loadEventRef) string {
	r.t.Helper()
	now := time.Now()
	envelope, err := json.Marshal(map[string]any{
		"event_id": eventID, "source": source, "source_event_id": eventID, "topic": subject, "dedupe_key": eventID,
		"issued_at": now.UnixMilli(), "payload_summary": summary, "payload": payload, "trace_id": eventID,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(r.t.Context(), 30*time.Second)
	defer cancel()
	ack, err := r.js.Publish(ctx, subject, envelope)
	if err != nil {
		r.t.Fatalf("publish %s: %v", subject, err)
	}
	if r.observer != nil {
		ref := loadEventRef{}
		if len(observation) != 0 {
			ref = observation[0]
		}
		r.observer.add(loadObservedEvent{ID: eventID, Source: source, Tree: ref.tree, Fact: ref.fact, Sequence: ack.Sequence, Published: now})
	}
	r.count(kind)
	return eventID
}

// publishIssue publishes Dispatch's issue.updated event of i, with the issue's next sequence, in
// the event log's shape (intake/testdata/dispatch-events), after moving the board with it as
// Dispatch's board moves, and answers its event id. As Dispatch does before it publishes, the board
// stores the event under the next global id (liveDispatch.storeNext), and the envelope's event_id
// is the dispatch-<id> it returns: the daemon reads each Dispatch event back by that id before it
// applies it, and drops one the board does not store. The event is newer than the issue's record,
// so it writes records wherever the daemon records the issue.
func (r *loadRig) publishIssue(i *loadIssue) string {
	r.t.Helper()
	r.mu.Lock()
	i.seq++
	seq := i.seq
	r.mu.Unlock()
	r.placeOnBoard(i)
	var parent any
	ancestors := []string{}
	if i.parent != "" {
		parent, ancestors = i.parent, []string{i.parent}
	}
	level := i.priorityLevel()
	number, _ := strconv.Atoi(strings.TrimPrefix(i.key, loadProject+"-"))
	now := time.Now().UTC().Format(time.RFC3339Nano)
	labels := liveDispatchLabels(i.handed)
	// Every event keeps the issue's links as seeded: no step unblocks a background root.
	blockedBy := append([]string{}, i.blockers...)
	stored, eventID := r.board.storeNext(map[string]any{
		"issue_key": i.key, "artifact_id": nil, "project": loadProject, "seq": seq, "type": "issue.updated",
		"actor": map[string]any{"kind": "user", "id": "operator"}, "notify": true, "created_at": now,
		"payload": map[string]any{
			"key": i.key, "rank": i.rank, "claim": nil, "labels": labels, "number": number, "parent": parent, "status": i.status,
			"changed": []string{"updated_at"}, "project": loadProject, "last_seq": seq, "priority": level, "resolved_priority": level,
			"priority_from": i.key, "ancestors": ancestors, "closed_at": nil, "blocked_by": blockedBy, "created_at": now,
			"updated_at": now, "resolved_repo": liveRepo, "title": i.key,
		},
	})
	return r.publish("dispatch", "notifications.dispatch.issue."+i.key+".issue.updated", "dispatch",
		eventID, i.key+" issue updated", string(stored), loadEventRef{tree: cmp.Or(i.tree, i.key), fact: true})
}

// publishProjectUpdated publishes Dispatch's project.updated event of the project, stored on the
// board under the next global id first as publishIssue's are (the daemon reads a project event back
// from Dispatch's global log, which the board serves), and answers the id its processed_events row
// takes: a project event's id is scoped by the daemon's own project (intake's rankEventID), since
// every daemon whose rank read the project's setting hears it.
func (r *loadRig) publishProjectUpdated(seq int64) string {
	stored, eventID := r.board.storeNext(map[string]any{"type": "project.updated", "project": loadProject, "seq": seq,
		"payload": map[string]any{"key": loadProject}, "created_at": time.Now().UTC().Format(time.RFC3339Nano)})
	id := r.publish("project", "notifications.dispatch.project."+loadProject+".project.updated", "dispatch",
		eventID, loadProject+" project updated", string(stored))
	return "rank:" + loadProject + ":" + id
}

// publishChecks publishes the CI settlement of holder's pull request at its head, as Envoy relays
// GitHub's check report (intake/testdata/github/checks.json), settled for the n-th time.
func (r *loadRig) publishChecks(holder *loadIssue, n int) string {
	return r.publishChecksID(holder, n, fmt.Sprintf("checks-%s-%d", holder.key, n), "github")
}

func (r *loadRig) publishChecksID(holder *loadIssue, n int, id, kind string) string {
	group := func(names ...string) map[string]any {
		return map[string]any{"count": len(names), "checks": append([]string{}, names...)}
	}
	payload, err := json.Marshal(map[string]any{
		"kind": "checks", "repo": liveRepo, "number": strconv.Itoa(holder.pr), "sha": holder.head,
		"check_runs": []map[string]any{{"name": "unit", "id": 73}}, "generation": n,
		"snapshot": fmt.Sprintf("%s-settled-%d", holder.key, n), "settled_at": time.Now().UnixMilli(),
		"failed": group(), "passed": group("unit"), "running": group(), "queued": group(), "cancelled": group(), "skipped": group(),
		"failing_checks": []any{},
	})
	if err != nil {
		r.t.Fatal(err)
	}
	subject := fmt.Sprintf("notifications.github.%s.pr.%d.checks", strings.ReplaceAll(liveRepo, "/", "."), holder.pr)
	return r.publish(kind, subject, "github", id,
		fmt.Sprintf("checks settled on %s#%d", liveRepo, holder.pr), string(payload), loadEventRef{tree: holder.tree, fact: true})
}

func (r *loadRig) publishPush(holder *loadIssue, n int) string {
	return r.publishBranchPush("legion/"+holder.key, holder.head, n)
}

func (r *loadRig) publishBasePush(n int) string {
	return r.publishBranchPush("unrecorded-base", fmt.Sprintf("%040x", n+1), n)
}

func (r *loadRig) publishBranchPush(branch, head string, n int) string {
	payload, err := json.Marshal(loadPushPayload(liveRepo, branch, head))
	if err != nil {
		r.t.Fatal(err)
	}
	subject := fmt.Sprintf("notifications.github.%s.push.branch.%s", strings.ReplaceAll(liveRepo, "/", "."), branch)
	tree := strings.TrimPrefix(branch, "legion/")
	if tree == branch {
		tree = ""
	}
	return r.publish("github", subject, "github", fmt.Sprintf("push-%d", n), "branch push", string(payload), loadEventRef{tree: tree, fact: true})
}

// publishGitHubKind publishes one GitHub envelope of a measured mix's kind (loadGitHubMixKinds):
// a settlement, an issue-branch push or a base push on the seed as the fixed-rate publishers make
// them, and every other kind on an unrecorded pull request, run, branch or issue
// (loadMixedGitHubEnvelope), as most of what GitHub sends names.
func (r *loadRig) publishGitHubKind(kind string, n int) {
	holder := func() *loadIssue {
		return r.drawHolder(func(i *loadIssue) bool { return i.pr != 0 && !i.completion })
	}
	switch kind {
	case "settlement":
		r.publishChecks(holder(), n+1)
		return
	case "issue_push":
		r.publishPush(holder(), n)
		return
	case "base_push":
		r.publishBasePush(n)
		return
	}
	subject, payload, err := loadMixedGitHubEnvelope(kind, n, liveRepo)
	if err != nil {
		r.t.Fatal(err)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		r.t.Fatal(err)
	}
	r.publish("github", subject, "github", fmt.Sprintf("mixed-%s-%d", kind, n), "GitHub "+kind, string(data))
}

// submitApproval is reviewer's approval of its pull request's head, submitted as its reviewer
// does, with the session and secret its stand-in reported: a grant, and POST
// /legion/v1/reviews/submit, which posts the review as the review App at the head the record
// holds and applies it with its record as the reviewer's.
func (r *loadRig) submitApproval(reviewer *loadIssue) {
	r.t.Helper()
	report := r.standin(r.token(reviewer.key, claim.RoleReviewer))
	status, body := r.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{SessionID: report.SessionID, Secret: report.Secret, Tree: reviewer.tree, Issue: reviewer.key})
	if status != http.StatusOK {
		r.t.Fatalf("the grant of %s's reviewer = %d %s", reviewer.key, status, body)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(body, &granted); err != nil {
		r.t.Fatal(err)
	}
	status, body = r.request(http.MethodPost, "/legion/v1/reviews/submit", api.ReviewSubmitRequest{
		GrantID: granted.GrantID, Event: record.ReviewApprove, Body: "Approved: the head is the code this review read.",
	})
	if status != http.StatusOK {
		r.t.Fatalf("the reviewer's approval of %s#%d = %d %s", liveRepo, reviewer.pr, status, body)
	}
}

// publishWake publishes one wake report of the Envoy listener (intake/decode.go's
// decodeListenerWake): its `listener_ready`, or a role message on the claim of holder.
func (r *loadRig) publishWake(n int, holder *loadIssue) string {
	report := map[string]any{"kind": "listener_ready", "at": time.Now().UnixMilli()}
	if holder != nil {
		report = map[string]any{"kind": "role_message", "role": string(r.token(holder.key, holder.role)), "at": time.Now().UnixMilli()}
	}
	payload, err := json.Marshal(report)
	if err != nil {
		r.t.Fatal(err)
	}
	tree := ""
	if holder != nil {
		tree = holder.tree
	}
	return r.publish("wake", "notifications.legion.wake", "envoy", fmt.Sprintf("wake-%d-%d", r.boots, n), "listener wake", string(payload), loadEventRef{tree: tree, fact: true})
}

// loadMixOf reads the committed mix of one hour of INFRA's Dispatch events (readLoadMix), from the
// package's testdata (loadFixture): the driver runs in its package's directory, as go test runs a
// test.
func loadMixOf(t *testing.T) loadMix {
	t.Helper()
	mix, err := readLoadMix(loadFixture(t, "event-mix.json"))
	if err != nil {
		t.Fatal(err)
	}
	return mix
}

// drawIssue is an issue of class, drawn from the seed: a new labelled root is minted. The seed and
// the draw are shared by the publishers, so each draw holds seedMu.
func (r *loadRig) drawIssue(class loadClass) *loadIssue {
	r.seedMu.Lock()
	defer r.seedMu.Unlock()
	pick := func(keys []string) *loadIssue { return r.seed.byKey[keys[r.rng.IntN(len(keys))]] }
	switch class {
	case classLine:
		return pick(r.seed.line)
	case classHolder:
		return pick(r.seed.holders)
	case classOther:
		return pick(r.seed.others)
	case classOutOfTodo:
		return pick(r.seed.outOfTodo)
	case classTodoUnlabelled:
		return pick(r.seed.unlabelled)
	default:
		return r.seed.newRoot(false)
	}
}

// drawHolder is a slot holder drawn from the seed for which take holds.
func (r *loadRig) drawHolder(take func(*loadIssue) bool) *loadIssue {
	r.seedMu.Lock()
	defer r.seedMu.Unlock()
	for {
		if holder := r.seed.byKey[r.seed.holders[r.rng.IntN(len(r.seed.holders))]]; take(holder) {
			return holder
		}
	}
}

// issue is the seed's issue key, under seedMu.
func (r *loadRig) issue(key string) *loadIssue {
	r.seedMu.Lock()
	defer r.seedMu.Unlock()
	return r.seed.byKey[key]
}

// drawClass draws a class by the mix's shares.
func (r *loadRig) drawClass(mix loadMix) loadClass {
	classes := slices.Sorted(maps.Keys(mix.Classes))
	total := 0.0
	for _, class := range classes {
		total += mix.Classes[class]
	}
	r.seedMu.Lock()
	at := r.rng.Float64() * total
	r.seedMu.Unlock()
	for _, class := range classes {
		if at -= mix.Classes[class]; at < 0 {
			return loadClass(class)
		}
	}
	return loadClass(classes[len(classes)-1])
}

// pace runs send every 1/rate seconds until ctx ends, the n-th call sent at the n-th tick from
// start so a slow send is caught up rather than stretching the interval.
func pace(ctx context.Context, rate float64, send func(n int)) {
	interval := time.Duration(float64(time.Second) / rate)
	start := time.Now()
	for n := 0; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(start.Add(time.Duration(n) * interval))):
		}
		send(n)
	}
}

// load is the steady load of the run's mode for window, at its stated rates (loadInputs): Dispatch
// issue events by the mix's class shares; GitHub envelopes, either check settlements on the slot
// holders' pull requests with the first of every tenth of the window an approval of a reviewer's
// head while any is left, or, with a measured GitHub mix, each envelope of a kind drawn by the
// mix's shares (publishGitHubKind); and listener wakes, every other one a role message on a seeded
// claim. Each interval of read onTick runs, and completions, the completion roots' planners, are
// spread over the window. It answers when the window has passed and every publisher stopped.
func (r *loadRig) load(window time.Duration, mix loadMix, completions []*loadIssue, read time.Duration, onTick func()) []loadCompletionTiming {
	ctx, cancel := context.WithTimeout(r.t.Context(), window)
	defer cancel()
	started := time.Now()
	var wg sync.WaitGroup
	var failedMu sync.Mutex
	failed := ""
	// A helper's Fatalf on one of these goroutines ends that goroutine alone. The first to end so
	// is recorded under failedMu, and its end stops every other one, so the mode fails after the
	// wait rather than running out its window and writing a report.
	run := func(name string, body func()) {
		wg.Go(func() {
			defer func() {
				if r.t.Failed() {
					failedMu.Lock()
					failed = cmp.Or(failed, name)
					failedMu.Unlock()
					cancel()
				}
			}()
			body()
		})
	}
	run("Dispatch publisher", func() {
		pace(ctx, r.in.dispatchRate, func(int) { r.publishIssue(r.drawIssue(r.drawClass(mix))) })
	})
	// Only the GitHub publisher takes approvals, and only where no measured mix is given: a measured
	// mix draws each envelope's kind by its shares (loadMixKind).
	approvals := slices.Clone(r.seed.reviewers)
	run("GitHub publisher", func() {
		pace(ctx, r.in.githubRate, func(n int) {
			if r.in.githubMix != nil {
				r.seedMu.Lock()
				draw := r.rng.Float64()
				r.seedMu.Unlock()
				r.publishGitHubKind(loadMixKind(r.in.githubMix.Shares, draw), n)
				return
			}
			if len(approvals) > 0 && n%max(1, int(window.Seconds()*r.in.githubRate/10)) == 0 {
				reviewer := r.issue(approvals[0])
				approvals = approvals[1:]
				r.submitApproval(reviewer)
				return
			}
			r.publishChecks(r.drawHolder(func(i *loadIssue) bool { return i.pr != 0 && !i.completion }), n+1)
		})
	})
	run("wake publisher", func() {
		pace(ctx, r.in.wakeRate, func(n int) {
			var holder *loadIssue
			if n%2 == 1 {
				holder = r.drawHolder(func(i *loadIssue) bool { return !i.completion })
			}
			r.publishWake(n, holder)
		})
	})
	if onTick != nil {
		run("reader", func() {
			ticker := time.NewTicker(read)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					onTick()
				}
			}
		})
	}
	// Only the completions' goroutine appends to timings, which the wait hands back.
	var timings []loadCompletionTiming
	if len(completions) > 0 {
		gap := window / time.Duration(len(completions)+1)
		run("completions", func() {
			for n, root := range completions {
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Until(started.Add(time.Duration(n+1) * gap))):
				}
				timing := r.complete(root)
				timings = append(timings, timing)
				r.note("completion %d of %d: %s answered %d after %s, next start %s", n+1, len(completions), root.key, timing.Status,
					timing.Answered.Sub(timing.Sent).Round(time.Millisecond), timing.startLatency())
			}
		})
	}
	wg.Wait()
	if failed != "" {
		r.t.Fatalf("the load stopped: its %s failed first (its error is above)", failed)
	}
	return timings
}

// rates is each publisher's rate reached, against its stated rate, over window.
func (r *loadRig) rates(window time.Duration) []loadRateReading {
	r.mu.Lock()
	defer r.mu.Unlock()
	stated := map[string]float64{"dispatch": r.in.dispatchRate, "github": r.in.githubRate, "wake": r.in.wakeRate}
	var readings []loadRateReading
	for _, kind := range []string{"dispatch", "github", "wake"} {
		sent := r.published[kind]
		reached := float64(sent) / window.Seconds()
		readings = append(readings, loadRateReading{Kind: kind, Sent: sent, Window: window.Seconds(), Stated: stated[kind],
			Reached: reached, Met: reached >= loadRateFloor*stated[kind]})
	}
	return readings
}

// resetRates starts every publisher's count again, for a window that begins now.
func (r *loadRig) resetRates() {
	r.mu.Lock()
	r.published = map[string]int{}
	r.mu.Unlock()
}

// loadRateReading is one publisher's rate over a window.
type loadRateReading struct {
	Kind    string  `json:"kind"`
	Sent    int     `json:"sent"`
	Window  float64 `json:"windowSeconds"`
	Stated  float64 `json:"stated"`
	Reached float64 `json:"reached"`
	Met     bool    `json:"met"`
}

// ---- completions --------------------------------------------------------------------------------

// loadCompletionTiming is one completion the run drove: the issue, when its request was sent and
// answered, the answer's status, the next start's outbox row and the issue's slot grant, and the
// start's latency, the later of the two less the request's send.
type loadCompletionTiming struct {
	Issue    string    `json:"issue"`
	Sent     time.Time `json:"sent"`
	Answered time.Time `json:"answered"`
	Status   int       `json:"status"`
	Code     string    `json:"code,omitempty"`
	StartRow time.Time `json:"startRow,omitzero"`
	Granted  time.Time `json:"granted,omitzero"`
	Latency  float64   `json:"latencySeconds"`
	Started  bool      `json:"started"`
}

func (c loadCompletionTiming) startLatency() string {
	if !c.Started {
		return "none"
	}
	return fmt.Sprintf("%.3fs", c.Latency)
}

// standin is the report of the stand-in that registered as token's claim, waited for: the boot
// launches each completion root's planner, and its stand-in writes the report under the claim's
// workspace once it registers.
func (r *loadRig) standin(token claim.Token) standinReport {
	r.t.Helper()
	var report standinReport
	if !testwait.Holds(5*time.Minute, 500*time.Millisecond, func() bool {
		r.eachReport(func(found standinReport) {
			r.mu.Lock()
			r.reports[found.ClaimToken] = found
			r.mu.Unlock()
		})
		r.mu.Lock()
		defer r.mu.Unlock()
		var ok bool
		report, ok = r.reports[string(token)]
		return ok
	}) {
		r.t.Fatalf("no stand-in registered as %s within 5 minutes", token)
	}
	return report
}

// complete completes root's planning as its planner does: a grant, and POST
// /legion/v1/handoff/complete with its plan report (handoff_records_live_test.go's
// handoffClaimant.complete), with the session and secret its stand-in reported, which the daemon
// writes to the board as the plan record. It reads the next start's outbox row and the slot's
// grant from the database as the answer comes.
func (r *loadRig) complete(root *loadIssue) loadCompletionTiming {
	r.t.Helper()
	report := r.standin(r.token(root.key, claim.RolePlanner))
	status, body := r.request(http.MethodPost, "/legion/v1/grants", api.GrantRequest{SessionID: report.SessionID, Secret: report.Secret, Tree: root.key, Issue: root.key})
	if status != http.StatusOK {
		r.t.Fatalf("the grant of %s's planner = %d %s", root.key, status, body)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(body, &granted); err != nil {
		r.t.Fatal(err)
	}
	timing := loadCompletionTiming{Issue: root.key, Sent: time.Now()}
	status, body = r.request(http.MethodPost, "/legion/v1/handoff/complete", api.HandoffCompleteRequest{
		GrantID: granted.GrantID, Summary: "The plan is written.", Report: handoffReport(root.key, report.SessionID, "plan"),
	})
	timing.Answered, timing.Status = time.Now(), status
	if status != http.StatusOK {
		var failure api.Failure
		_ = json.Unmarshal(body, &failure)
		timing.Code = failure.Code
		return timing
	}
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		var row, slot *time.Time
		if err := r.pool.QueryRow(r.t.Context(), `select (select min(created_at) from outbox where issue = $1 and kind = 'supervise'
			and payload->>'op' = 'start' and payload->>'role' = 'implementer' and created_at >= $2),
			(select admitted_at from slots where issue = $1)`, root.key, timing.Sent.Add(-time.Second)).Scan(&row, &slot); err != nil {
			r.t.Fatalf("read the next start of %s: %v", root.key, err)
		}
		if row != nil && slot != nil {
			timing.StartRow, timing.Granted, timing.Started = *row, *slot, true
			latest := timing.StartRow
			if timing.Granted.After(latest) {
				latest = timing.Granted
			}
			timing.Latency = latest.Sub(timing.Sent).Seconds()
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	r.writeSeries("completions.jsonl", timing)
	return timing
}

// ---- reads --------------------------------------------------------------------------------------

// writeSeries appends one reading to the run's series file name, as one JSON line.
func (r *loadRig) writeSeries(name string, reading any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	file := r.series[name]
	if file == nil {
		var err error
		if file, err = os.OpenFile(filepath.Join(r.in.out, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err != nil {
			r.t.Errorf("open the series %s: %v", name, err)
			return
		}
		r.series[name] = file
		r.t.Cleanup(func() { file.Close() })
	}
	encoded, err := json.Marshal(reading)
	if err != nil {
		r.t.Errorf("encode a reading of %s: %v", name, err)
		return
	}
	_, _ = file.Write(append(encoded, '\n'))
}

// statements is pg_stat_statements' rows of the issues reads now (loadStatementsQuery).
func (r *loadRig) statements() []loadStatement {
	return r.queryStatements(loadStatementsQuery)
}

// queryStatements takes the four pg_stat_statements columns the readers share.
func (r *loadRig) queryStatements(query string) []loadStatement {
	rows, err := r.admin.Query(r.t.Context(), query)
	if err != nil {
		r.t.Fatalf("read pg_stat_statements: %v", err)
	}
	defer rows.Close()
	var read []loadStatement
	for rows.Next() {
		var s loadStatement
		var millis float64
		if err := rows.Scan(&s.Calls, &millis, &s.Rows, &s.Query); err != nil {
			r.t.Fatal(err)
		}
		s.TotalTime = time.Duration(millis * float64(time.Millisecond))
		read = append(read, s)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return read
}

// liveIssueCalls is the live records read's calls and total time now, 0 before its first call; a
// reading where more than one statement holds liveIssuesMark fails the run (liveIssuesStatement).
func (r *loadRig) liveIssueCalls() (int64, time.Duration) {
	rows := r.statements()
	if !slices.ContainsFunc(rows, func(s loadStatement) bool { return strings.Contains(s.Query, liveIssuesMark) }) {
		return 0, 0
	}
	found, err := liveIssuesStatement(rows)
	if err != nil {
		r.t.Fatalf("read the live records read's counter: %v", err)
	}
	return found.Calls, found.TotalTime
}

// liveIssuesSample is the live records read's calls and total time now, read by the statement's
// queryid, found once among pg_stat_statements' texts by liveIssuesMark, so each sample reads one
// statement's counters and no text; 0 before the read's first call.
func (r *loadRig) liveIssuesSample(ctx context.Context) (int64, time.Duration, error) {
	if r.liveQuery == 0 {
		rows, err := r.admin.Query(ctx, "select queryid from pg_stat_statements where query like '%' || $1 || '%'", liveIssuesMark)
		if err != nil {
			return 0, 0, fmt.Errorf("find the live records read in pg_stat_statements: %w", err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return 0, 0, fmt.Errorf("find the live records read in pg_stat_statements: %w", err)
		}
		switch len(ids) {
		case 0:
			return 0, 0, nil
		case 1:
			r.liveQuery = ids[0]
		default:
			return 0, 0, fmt.Errorf("%d statements hold %q, want the one live records read", len(ids), liveIssuesMark)
		}
	}
	var calls int64
	var millis float64
	if err := r.admin.QueryRow(ctx, "select coalesce(sum(calls), 0)::bigint, coalesce(sum(total_exec_time), 0) from pg_stat_statements(false) where queryid = $1",
		r.liveQuery).Scan(&calls, &millis); err != nil {
		return 0, 0, fmt.Errorf("read the live records read's counter: %w", err)
	}
	return calls, time.Duration(millis * float64(time.Millisecond)), nil
}

// resetStatements empties pg_stat_statements, so a window counts its own calls alone.
func (r *loadRig) resetStatements() {
	if _, err := r.admin.Exec(r.t.Context(), "select pg_stat_statements_reset()"); err != nil {
		r.t.Fatalf("reset pg_stat_statements: %v", err)
	}
}

// loadStatementSample is one reading of the live records read's counter.
type loadStatementSample struct {
	At        time.Time `json:"at"`
	Calls     int64     `json:"calls"`
	TotalTime float64   `json:"totalMs"`
}

// sampleStatements reads the live records read's counter (liveIssuesSample) every interval until
// ctx ends, into the series statements.jsonl, and answers every reading, and the error that ended
// the sampling where one did.
func (r *loadRig) sampleStatements(ctx context.Context, interval time.Duration) func() ([]loadStatementSample, error) {
	var samples []loadStatementSample
	var failed error
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			calls, total, err := r.liveIssuesSample(r.t.Context())
			if err != nil {
				failed = err
				return
			}
			sample := loadStatementSample{At: time.Now(), Calls: calls, TotalTime: float64(total) / float64(time.Millisecond)}
			samples = append(samples, sample)
			r.writeSeries("statements.jsonl", sample)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() ([]loadStatementSample, error) {
		<-done
		return samples, failed
	}
}

// loadConsumerReading is one consumer's reading from JetStream: its pending count (waiting to be
// delivered and delivered unacknowledged) and the age of its next message.
type loadConsumerReading struct {
	At         time.Time `json:"at"`
	Consumer   string    `json:"consumer"`
	Pending    uint64    `json:"pending"`
	AckPending int       `json:"ackPending"`
	NextAge    float64   `json:"nextAgeSeconds"`
	Error      string    `json:"error,omitempty"`
}

// loadConsumers is the daemon's three durable consumers.
var loadConsumers = []string{"legion-go-" + loadProject + "-dispatch", "legion-go-" + loadProject + "-github", "legion-go-" + loadProject + "-wake"}

// jetStreamReadings reads each consumer's pending count and the age of its next message from
// JetStream.
func (r *loadRig) jetStreamReadings() []loadConsumerReading {
	var readings []loadConsumerReading
	for _, name := range loadConsumers {
		reading := loadConsumerReading{Consumer: name}
		var oldest time.Time
		ctx, cancel := context.WithTimeout(r.t.Context(), 10*time.Second)
		consumer, err := r.js.Consumer(ctx, "ENVOY_NOTIFICATIONS", name)
		var info *jetstream.ConsumerInfo
		if err == nil {
			info, err = consumer.Info(ctx)
		}
		if err != nil {
			reading.Error = err.Error()
		} else {
			reading.Pending, reading.AckPending = info.NumPending+uint64(info.NumAckPending), info.NumAckPending
			filters := info.Config.FilterSubjects
			if info.Config.FilterSubject != "" {
				filters = append(filters, info.Config.FilterSubject)
			}
			for _, filter := range filters {
				msg, err := r.stream.GetMsg(ctx, info.AckFloor.Stream+1, jetstream.WithGetMsgSubject(filter))
				if errors.Is(err, jetstream.ErrMsgNotFound) {
					continue
				}
				if err != nil {
					reading.Error = fmt.Sprintf("read the next message: %v", err)
					break
				}
				if oldest.IsZero() || msg.Time.Before(oldest) {
					oldest = msg.Time
				}
			}
		}
		cancel()
		// A publisher can send while the reads run. Use the completed read's time, not the
		// start of the sample, or a newly pending message can appear to have a negative age.
		reading.At = time.Now()
		if !oldest.IsZero() && reading.Pending > 0 {
			reading.NextAge = reading.At.Sub(oldest).Seconds()
		}
		readings = append(readings, reading)
	}
	return readings
}

// readConsumers reads each consumer from JetStream (jetStreamReadings), the daemon's own account
// of them from the state route, and pg_stat_statements' issues reads, into the series
// consumers.jsonl, state-consumers.jsonl and statement-reads.jsonl; a refusal of the state route
// is that series' reading.
func (r *loadRig) readConsumers() []loadConsumerReading {
	now := time.Now()
	readings := r.jetStreamReadings()
	for _, reading := range readings {
		r.writeSeries("consumers.jsonl", reading)
	}
	if body, refused := r.stateAnswer(); refused != "" {
		r.writeSeries("state-consumers.jsonl", map[string]any{"at": now, "refused": refused})
	} else if consumers, err := readLoadConsumers(body); err == nil {
		r.writeSeries("state-consumers.jsonl", map[string]any{"at": now, "consumers": consumers})
	}
	r.writeSeries("statement-reads.jsonl", map[string]any{
		"at": now, "issues": r.statements(),
		"topByExecutionTime": r.queryStatements("select calls, total_exec_time, rows, query from pg_stat_statements order by total_exec_time desc limit 5"),
	})
	return readings
}

// processedAt is when the daemon's processed_events row of eventID was written (the start of the
// transaction that applied it), and whether it is there.
func (r *loadRig) processedAt(source, eventID string) (time.Time, bool) {
	var at time.Time
	err := r.pool.QueryRow(r.t.Context(), "select processed_at from processed_events where source = $1 and event_id = $2", source, eventID).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false
	}
	if err != nil {
		r.t.Fatalf("read the processed event %s: %v", eventID, err)
	}
	return at, true
}

// awaitProcessed waits up to bound for each of eventIDs' processed_events rows, reading the ones
// still left in one query a sweep, and answers when the last was seen (zero where one never came).
func (r *loadRig) awaitProcessed(source string, bound time.Duration, eventIDs ...string) time.Time {
	left := slices.Clone(eventIDs)
	if !testwait.Holds(bound, 20*time.Millisecond, func() bool {
		rows, err := r.pool.Query(r.t.Context(), "select event_id from processed_events where source = $1 and event_id = any($2)", source, left)
		if err != nil {
			r.t.Fatalf("read the processed %s events: %v", source, err)
		}
		applied, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			r.t.Fatalf("read the processed %s events: %v", source, err)
		}
		left = slices.DeleteFunc(left, func(id string) bool { return slices.Contains(applied, id) })
		return len(left) == 0
	}) {
		r.note("%d of %d %s events were not applied within %s, the first %s", len(left), len(eventIDs), source, bound, left[0])
		return time.Time{}
	}
	return time.Now()
}

// slotted says whether key holds a slot now.
func (r *loadRig) slotted(key string) bool {
	var held bool
	if err := r.pool.QueryRow(r.t.Context(), "select exists(select 1 from slots where issue = $1)", key).Scan(&held); err != nil {
		r.t.Fatal(err)
	}
	return held
}

// terminatePasses ends, until stop says to (given the backends ended so far) or bound has passed,
// every backend of the daemon's database running the live records read (liveIssuesMark), and
// answers how many it ended and when the last one's read began (its query_start). PostgreSQL
// starts with track_activity_query_size large enough to retain the marker at the end of that query.
// It looks every 2 ms and asks stop at most every 250 ms and after each backend it ended.
func (r *loadRig) terminatePasses(bound time.Duration, stop func(ended int) bool) (int, time.Time) {
	ended := 0
	var began time.Time
	deadline := time.Now().Add(bound)
	asked := time.Time{}
	for time.Now().Before(deadline) {
		var n int
		var started *time.Time
		if err := r.admin.QueryRow(r.t.Context(), `select count(pg_terminate_backend(pid)), max(query_start) from pg_stat_activity
			where datname = $1 and state = 'active'
			and query like '%`+liveIssuesMark+`%'
			and pid <> pg_backend_pid()`, r.database).Scan(&n, &started); err != nil {
			r.t.Fatalf("end the backends running the live records read: %v", err)
		}
		ended += n
		if n > 0 {
			if started != nil {
				began = *started
			}
			r.note("ended %d backend(s) running the live records read at %s", n, time.Now().UTC().Format(time.RFC3339Nano))
		}
		if n > 0 || time.Since(asked) > 250*time.Millisecond {
			if stop(ended) {
				break
			}
			asked = time.Now()
		}
		time.Sleep(2 * time.Millisecond)
	}
	return ended, began
}

// lockSlots takes the slots table's ACCESS EXCLUSIVE lock in a transaction of the driver's own on
// the arm's database, so every read of the live records waits, running, until the answered release
// rolls the transaction back.
func (r *loadRig) lockSlots() func() {
	ctx := r.t.Context()
	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		r.t.Fatalf("take a connection to lock the slots: %v", err)
	}
	tx, err := conn.Begin(ctx)
	if err == nil {
		_, err = tx.Exec(ctx, "lock table slots in access exclusive mode")
	}
	if err != nil {
		conn.Release()
		r.t.Fatalf("lock the slots: %v", err)
	}
	locked := time.Now()
	return func() {
		_ = tx.Rollback(ctx)
		conn.Release()
		r.note("held the slots locked for %s", time.Since(locked).Round(time.Millisecond))
	}
}

// stopNATS ends the arm's nats-server (the smoke's last step) with SIGTERM, waits up to 30 s for it
// to go, and answers whether the signal was sent. A server the script has not reaped yet still
// answers signal 0, so its going is read, not required.
func (r *loadRig) stopNATS() bool {
	if r.in.natsPID == 0 {
		return false
	}
	process, err := os.FindProcess(r.in.natsPID)
	if err != nil || process.Signal(syscall.SIGTERM) != nil {
		return false
	}
	gone := testwait.Holds(30*time.Second, 100*time.Millisecond, func() bool { return process.Signal(syscall.Signal(0)) != nil })
	r.note("sent SIGTERM to the nats-server (pid %d) at %s; gone within 30 s: %t", r.in.natsPID, time.Now().UTC().Format(time.RFC3339), gone)
	return true
}

// writeReport writes the mode's report into the run's output.
func (r *loadRig) writeReport(mode string, report any) {
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		r.t.Fatal(err)
	}
	path := filepath.Join(r.in.out, mode+".json")
	if err := os.WriteFile(path, append(encoded, '\n'), 0o644); err != nil {
		r.t.Fatal(err)
	}
	r.note("wrote %s", path)
}

// copyStandinLog keeps the stand-ins' stderr beside the daemon's log.
func (r *loadRig) copyStandinLog() {
	if raw, err := os.ReadFile(r.standinLog); err == nil {
		_ = os.WriteFile(filepath.Join(r.in.out, "omp-standin.log"), raw, 0o644)
	}
}

// launched counts the stand-ins that registered (eachReport).
func (r *loadRig) launched() int {
	n := 0
	r.eachReport(func(standinReport) { n++ })
	return n
}

// eachReport runs fn on each report a stand-in wrote (`standin-<pid>.json`, in its pane's working
// directory) under the run's home or the daemon's state directory, where the workspaces are.
func (r *loadRig) eachReport(fn func(standinReport)) {
	for _, root := range []string{r.home, r.stateDir} {
		_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasPrefix(entry.Name(), "standin-") || !strings.HasSuffix(entry.Name(), ".json") {
				return nil
			}
			raw, err := os.ReadFile(path)
			var found standinReport
			if err == nil && json.Unmarshal(raw, &found) == nil && found.ClaimToken != "" {
				fn(found)
			}
			return nil
		})
	}
}
