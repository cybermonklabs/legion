//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type deliveryRankProof struct {
	liveProof
	root, broker, legion, baseRoot, baseDispatch string
	base                                         rankDaemonBuild
	daemonLog, dispatchLog                       io.Writer
	// builds are the releases before this change and the branch's stamped Dispatch that the
	// c-no-setting steps and c-scope-expiry run, each built on the first step that needs it
	// (delivery_rank_fleet_live_test.go).
	builds *rankBuilds
}

// rankStep is one step of the proof. Its name starts with the id of the check it serves: the
// checks of this change's Verification document (c-one-order, c-returned, c-own-place,
// c-dependencies, c-across, c-rank-readers, c-clients, c-rank-source, c-unread, c-no-setting), and the reader release's own checks it still
// proves (c-event, c-unread, c-compat, c-scope, c-release). base asks for the archived pre-reader
// build (buildBase), and cli for the branch's `legion` executable.
type rankStep struct {
	name string
	base bool
	cli  bool
	run  func(*deliveryRankProof)
}

// TestDeliveryRankLive runs each selected step with a fresh line, and stops at the first failure.
func TestDeliveryRankLive(t *testing.T) {
	// Not parallel: it is a live proof on the one NATS server LEGION_E2E_NATS_URL names, and each selected step owns its daemons until that step's cleanup completes.
	broker := os.Getenv(liveNATSURLEnv)
	if broker == "" {
		t.Skip("scripts/e2e/delivery-rank.sh starts the proof's broker")
	}
	root := os.Getenv(testbuild.RootEnv)
	if root == "" {
		t.Fatal("the script must name its repository root")
	}
	p := deliveryRankProof{liveProof: liveProof{t: t}, root: root, broker: broker, builds: &rankBuilds{root: root, work: t.TempDir()}}
	if log := os.Getenv(liveDaemonLogEnv); log != "" {
		p.daemonLog = evidenceFile(t, log)
		p.dispatchLog = evidenceFile(t, filepath.Join(filepath.Dir(log), "dispatch.log"))
	}
	steps := []rankStep{
		// c-one-order: one board order across projects orders the line and the merge window, not priority.
		{"c-one-order-admission", false, true, (*deliveryRankProof).oneOrderAdmission},
		{"c-one-order-window", false, false, (*deliveryRankProof).oneOrderWindow},
		// c-returned: the work that came back goes first, oldest first.
		{"c-returned-new-work", false, true, (*deliveryRankProof).returnedNewWork},
		{"c-returned-oldest-first", false, true, (*deliveryRankProof).returnedOldestFirst},
		// c-own-place: a new start and a pull request rank by their own place, never their tree root's.
		{"c-own-place-admission", false, false, (*deliveryRankProof).ownPlaceAdmission},
		{"c-own-place-window", false, false, (*deliveryRankProof).ownPlaceWindow},
		// c-dependencies: an unfinished start prerequisite inherits the rank of each issue it blocks.
		{"c-dependencies-chain", false, false, (*deliveryRankProof).chain},
		{"c-dependencies-other-project", false, false, (*deliveryRankProof).prerequisiteInOtherProject},
		{"c-dependencies-window", false, false, (*deliveryRankProof).dependenciesWindow},
		{"c-dependencies-stack", false, false, (*deliveryRankProof).dependenciesStack},
		{"c-dependencies-dependant", false, false, (*deliveryRankProof).dependenciesDependant},
		{"c-dependencies-holders", false, true, (*deliveryRankProof).orderHolders},
		{"c-dependencies-p0", false, false, (*deliveryRankProof).p0},
		// c-across: Dispatch's answer for issues of any projects.
		{"c-across-order", false, false, (*deliveryRankProof).acrossOrder},
		{"c-across-tie", false, false, (*deliveryRankProof).acrossTie},
		{"c-across-inheritance", false, false, (*deliveryRankProof).acrossInheritance},
		{"c-across-scope", false, false, (*deliveryRankProof).acrossScope},
		// c-rank-readers: numeric levels order none of the public-project rank readers.
		{"c-rank-readers-levels", false, true, (*deliveryRankProof).readersLevels},
		{"c-rank-readers-cap", false, false, (*deliveryRankProof).readersCap},
		{"c-rank-readers-tie", false, false, (*deliveryRankProof).readersTie},
		{"c-rank-readers-edit", false, true, (*deliveryRankProof).readersEdit},
		{"c-rank-readers-chain", false, false, (*deliveryRankProof).readersChain},
		// c-clients: the Codex plugin's dispatch tool and a session's own dispatch command read the rank as Dispatch answers it.
		{"c-clients", false, false, (*deliveryRankProof).clients},
		// c-rank-source: exact dependency explanations, private done boundaries and stored stack lending.
		{"c-rank-source-chain", false, false, (*deliveryRankProof).sourceChain},
		{"c-rank-source-private-boundary", false, false, (*deliveryRankProof).sourcePrivateBoundary},
		{"c-rank-source-stack", false, false, (*deliveryRankProof).sourceStack},
		{"c-rank-source-two-repositories", false, false, (*deliveryRankProof).sourceTwoRepositories},
		{"c-rank-source-hidden-stack-lending", false, false, (*deliveryRankProof).sourceHiddenStackLending},
		// c-unread: a rank the merge window cannot read frees nothing.
		{"c-unread-window", false, false, (*deliveryRankProof).unreadWindow},
		// c-no-setting: no project has a rank setting, and the one rule starts at the cutover, beside
		// the daemon of the reader release and Dispatch of the release before this change.
		{"c-no-setting-reader", false, false, (*deliveryRankProof).noSettingReader},
		{"c-no-setting-project", false, false, (*deliveryRankProof).noSettingProject},
		{"c-no-setting-upgrade", false, false, (*deliveryRankProof).noSettingUpgrade},
		{"c-no-setting-rolling", false, false, (*deliveryRankProof).noSettingRolling},
		{"c-no-setting-no-legion-setting", false, false, (*deliveryRankProof).noSettingNoLegionSetting},
		{"c-no-setting-early-read", false, false, (*deliveryRankProof).noSettingEarlyRead},
		{"c-no-setting-commit-read", false, false, (*deliveryRankProof).noSettingCommitRead},
		{"c-no-setting-lapse", false, false, (*deliveryRankProof).noSettingLapse},
		{"c-no-setting-new-project-earlier", false, false, (*deliveryRankProof).noSettingNewProjectEarlier},
		{"c-no-setting-new-project-of-this-change", false, false, (*deliveryRankProof).noSettingNewProjectOfThisChange},
		{"c-no-setting-old-project", false, false, (*deliveryRankProof).noSettingOldProject},
		{"c-no-setting-window-stand-down", false, false, (*deliveryRankProof).noSettingWindowStandDown},
		{"c-no-setting-window-in-flight", false, false, (*deliveryRankProof).noSettingWindowInFlight},
		{"c-no-setting-two-builds", false, false, (*deliveryRankProof).noSettingTwoBuilds},
		// The reader release's own checks, on the one order.
		{"c-event-upgrade", true, false, (*deliveryRankProof).upgrade},
		{"c-event-unrelated-during-read", false, false, (*deliveryRankProof).unrelatedDuringRead},
		{"c-event-legacy-during-read", false, false, (*deliveryRankProof).legacyDuringRead},
		{"c-event-ancestor-during-read", false, false, (*deliveryRankProof).ancestorDuringRead},
		{"c-unread-refusal", false, true, (*deliveryRankProof).refusal},
		{"c-unread-move", false, false, (*deliveryRankProof).moveDuringRead},
		{"c-unread-return", false, false, (*deliveryRankProof).returnDuringRead},
		{"c-unread-link", false, true, (*deliveryRankProof).linkDuringRead},
		{"c-unread-holder", false, true, (*deliveryRankProof).holderDuringRead},
		{"c-unread-waiting", false, true, (*deliveryRankProof).waitingDuringRead},
		{"c-compat-mixed", true, false, (*deliveryRankProof).mixed},
		{"c-compat-first-read", false, true, (*deliveryRankProof).firstRead},
		{"c-compat-old-dispatch", true, false, (*deliveryRankProof).oldDispatch},
		{"c-compat-write", false, false, (*deliveryRankProof).projectWrite},
		{"c-scope-refused", false, false, (*deliveryRankProof).scopeRefused},
		{"c-scope-hidden", false, false, (*deliveryRankProof).scopeHidden},
		{"c-scope-expiry", false, true, (*deliveryRankProof).scopeExpiry},
		{"c-release-read-mixed", true, true, func(p *deliveryRankProof) { p.releaseRead("mixed") }},
		{"c-release-read-omitted", true, true, func(p *deliveryRankProof) { p.releaseRead("omitted") }},
		{"c-release-read-stale", false, true, func(p *deliveryRankProof) { p.releaseRead("stale") }},
		{"c-release-read-clear", false, true, func(p *deliveryRankProof) { p.releaseRead("clear") }},
		{"c-release-read-no-list", false, true, func(p *deliveryRankProof) { p.releaseRead("no-list") }},
	}
	if filter := os.Getenv("DELIVERY_RANK_STEPS"); filter != "" {
		picks := strings.Split(filter, ",")
		matches := func(name, pick string) bool { return name == pick || strings.HasPrefix(name, pick+"-") }
		for _, pick := range picks {
			if !slices.ContainsFunc(steps, func(step rankStep) bool { return matches(step.name, strings.TrimSpace(pick)) }) {
				t.Fatalf("FAIL step selection: no delivery-rank step matches %q", pick)
			}
		}
		steps = slices.DeleteFunc(steps, func(step rankStep) bool {
			return !slices.ContainsFunc(picks, func(pick string) bool { return matches(step.name, strings.TrimSpace(pick)) })
		})
	}
	if slices.ContainsFunc(steps, func(s rankStep) bool { return s.cli }) {
		p.legion = os.Getenv(admissionCurrentBinaryEnv)
		if p.legion == "" {
			p.legion = filepath.Join(t.TempDir(), "legion")
			rankRun(t, filepath.Join(root, "packages/daemon"), "env", "GOFLAGS=", "go", "build", "-p=1", "-o", p.legion, "./cmd/legion")
		}
	}
	if slices.ContainsFunc(steps, func(s rankStep) bool { return s.base }) {
		needDispatch := slices.ContainsFunc(steps, func(s rankStep) bool { return s.name == "c-compat-old-dispatch" })
		needDaemon := slices.ContainsFunc(steps, func(s rankStep) bool { return s.base && s.name != "c-compat-old-dispatch" })
		p.buildBase(needDaemon, needDispatch)
	}
	for _, step := range steps {
		ok := t.Run(step.name, func(t *testing.T) {
			run := p
			run.liveProof = liveProof{t: t}
			run.step(step.name, func() { step.run(&run) })
		})
		if !ok {
			t.Fatalf("FAIL %s: see the step's assertions and the daemon and Dispatch logs", step.name)
		}
	}
}

type rankBoardRig struct {
	*deliveryRankProof
	server *scratchDispatch
	pool   *pgxpool.Pool
	// projects is each project of the step on this Dispatch, by key, for the moves and spacers
	// that place an issue in its own project (order).
	projects map[string]*rankProject
}

func (p *deliveryRankProof) board(env ...string) *rankBoardRig {
	binary := os.Getenv(admissionDispatchBinaryEnv)
	return p.withBoard(startScratchDispatchOn(p.t, scratchDispatchOptions{root: p.root, binary: binary, natsURL: p.broker, log: p.dispatchLog, env: env}))
}

func (p *deliveryRankProof) withBoard(server *scratchDispatch) *rankBoardRig {
	pool, err := pgxpool.New(p.t.Context(), server.database)
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(pool.Close)
	return &rankBoardRig{p, server, pool, map[string]*rankProject{}}
}

// rankProject uses the handover rig's API calls, on this step's shared Dispatch and its own daemon database.
type rankProject struct {
	*personHandoverRig
	board   *rankBoardRig
	spacers int
	agents  *stepRecordsRig
	// ownMigrations is true once r's daemon database is one an archived release migrated itself
	// (archivedDatabase).
	ownMigrations bool
}

// project creates project letter followed by a random suffix on the step's Dispatch, with its own
// daemon's configuration and database and an admission cap of cap. No project has a delivery-rank
// setting: Dispatch ranks every project by the one board order.
func (b *rankBoardRig) project(letter string, cap int) *rankProject {
	return b.projectOn(b.server, letter, cap)
}

// projectOn is project created through the project route of server, a Dispatch process of the
// step's database, which the project's daemon and the rig's calls address.
func (b *rankBoardRig) projectOn(server *scratchDispatch, letter string, cap int) *rankProject {
	t := b.t
	cfg := workflowConfigOn(t, b.broker, func(*testing.T, string) string { return server.base })
	cfg.Project = letter + randomSuffix(t)[:8]
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	cfg.AdmissionCap = cap
	cfg.ControllerWakeInterval = time.Hour
	cfg.EnvoyURL = "http://" + testport.Refused(t)
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(server.token+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dispatchCall(t, server.base, http.MethodPost, "/api/v1/projects", map[string]any{"key": cfg.Project, "name": "Delivery rank " + letter}, nil)
	dispatchCall(t, server.base, http.MethodPut, "/api/v1/projects/"+cfg.Project+"/default-repository", map[string]string{"repo": "acme/widgets"}, nil)
	r := &rankProject{personHandoverRig: &personHandoverRig{t: t, baseURL: server.base, cfg: cfg, logs: &syncBuffer{}, github: admissionIssuesGitHub(t), architects: map[string]rigArchitect{}, daemonLog: b.daemonLog}, board: b}
	r.useDatabase(blockersDatabase(t))
	b.projects[cfg.Project] = r
	b.note("project %s: cap %d, its own daemon database", cfg.Project, cap)
	return r
}

// boot uses the handover rig's real daemon and the shared protocol-speaking agents.
func (r *rankProject) boot() {
	st, err := store.Open(r.t.Context(), r.cfg.PostgresDSN)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(st.Close)
	project, err := claim.ProjectToken(r.cfg.Project)
	if err != nil {
		r.t.Fatal(err)
	}
	r.agents = &stepRecordsRig{liveProof: liveProof{t: r.t, cfg: r.cfg, st: st, project: project, records: record.NewStore()},
		claims: map[claim.Token]*stepClaimant{}, logs: r.logs}
	tune := r.tune
	r.tune = func(o *overrides) {
		if tune != nil {
			tune(o)
		}
		o.taskConfirmedApplied = r.agents.confirmations.add
	}
	r.personHandoverRig.boot()
	r.agents.d, r.agents.rt = r.d, r.rt
	r.agents.built = &built{address: "unix://" + filepath.Join(r.cfg.StateDir, streamSocket)}
}

// useDatabase makes dsn the project's daemon database: the one its daemon's configuration names
// and the one the rig's own reads open.
func (r *rankProject) useDatabase(dsn string) {
	raw, err := pgxpool.New(r.t.Context(), dsn)
	if err != nil {
		r.t.Fatal(err)
	}
	pool := store.NewPool(raw)
	r.t.Cleanup(pool.Close)
	r.cfg.PostgresDSN, r.pool = dsn, pool
}

func (r *rankProject) file(title string, priority int, fields map[string]any) scratchIssue {
	if fields == nil {
		fields = map[string]any{}
	}
	// These are independent fixture issues, even when they use the same template spec.
	fields["force"] = true
	if priority != 0 {
		fields["priority"] = priority
	}
	if _, ok := fields["parent"]; !ok {
		fields["labels"] = []string{"legion"}
	}
	issue := r.create(asSession, title, fields)
	// The shared fixture token cannot set P0; the dashboard person can. A priority-only
	// patch does not hand the new root to the daemon before the proof sets it todo.
	if priority == 0 {
		issue = r.patch(issue.Key, asPerson, map[string]any{"priority": 0})
	}
	r.board.note("filed %s (%s), P%d", issue.Key, title, priority)
	return issue
}

func (r *rankProject) before(key, neighbor string) scratchIssue {
	r.board.note("moved %s immediately before %s on the board", key, neighbor)
	return r.patch(key, asPerson, map[string]any{"rank": map[string]string{"before": neighbor}})
}

// rankPlace is an issue's own rank as Dispatch reads it back: its board rank, compared as bytes,
// then its creation time, then its key.
type rankPlace struct {
	Key       string    `json:"key"`
	Rank      string    `json:"rank"`
	CreatedAt time.Time `json:"created_at"`
}

func (a rankPlace) above(b rankPlace) bool {
	if a.Rank != b.Rank {
		return a.Rank < b.Rank
	}
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.Before(b.CreatedAt)
	}
	return a.Key < b.Key
}

func (b *rankBoardRig) place(key string) rankPlace {
	b.t.Helper()
	var read rankPlace
	dispatchCall(b.t, b.server.base, http.MethodGet, "/api/v1/issues/"+key, nil, &read)
	if read.Rank == "" || read.CreatedAt.IsZero() {
		b.t.Fatalf("Dispatch answered %s with no board rank or creation time: %+v", key, read)
	}
	return read
}

// places holds that issues stand in the one board order in the order given, highest first, as
// each issue's board rank, creation time and key read back from Dispatch place it, and notes them.
func (b *rankBoardRig) places(issues ...scratchIssue) []rankPlace {
	b.t.Helper()
	read := make([]rankPlace, len(issues))
	var shown []string
	for i, issue := range issues {
		read[i] = b.place(issue.Key)
		shown = append(shown, fmt.Sprintf("%s (rank %q, created %s)", read[i].Key, read[i].Rank, read[i].CreatedAt.Format(time.RFC3339Nano)))
		if i > 0 && !read[i-1].above(read[i]) {
			b.t.Fatalf("the one board order does not put %s above %s: %s", read[i-1].Key, read[i].Key, strings.Join(shown, ", "))
		}
	}
	b.note("one board order, highest first: %s", strings.Join(shown, ", "))
	return read
}

// order places issues, of any projects, in the one board order in the order given, highest first,
// strictly by board rank, through Dispatch's own moves, and reads the order back (places).
// Dispatch moves an issue only among the issues of its own project: a neighbour of another project
// is 400 RANK_INPUT. So each issue in turn moves to the end of its own project's board (PATCH rank
// {}), and where that end does not rank below the issue placed before it, a spacer filed at the
// end of the project pushes the end down before the issue moves there again.
func (b *rankBoardRig) order(issues ...scratchIssue) []rankPlace {
	b.t.Helper()
	var floor string
	for _, issue := range issues {
		project, _, _ := strings.Cut(issue.Key, "-")
		r := b.projects[project]
		if r == nil {
			b.t.Fatalf("no project of this step holds %s", issue.Key)
		}
		for {
			var moved rankPlace
			dispatchCallAs(b.t, b.server.base, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"rank": map[string]string{}}, &moved, asPerson)
			if moved.Rank > floor {
				floor = moved.Rank
				break
			}
			r.spacer()
		}
		b.note("moved %s to the end of its project's board, at rank %q", issue.Key, floor)
	}
	return b.places(issues...)
}

// spacer files an issue at the end of the project's board that no daemon reads: it stays in
// triage and carries no legion label.
func (r *rankProject) spacer() {
	r.t.Helper()
	r.spacers++
	if r.spacers > 64 {
		r.t.Fatalf("%s needed more than 64 spacers to place an issue", r.cfg.Project)
	}
	issue := r.create(asSession, fmt.Sprintf("Board spacer %d of %s", r.spacers, r.cfg.Project), map[string]any{"force": true})
	r.board.note("filed spacer %s at the end of %s's board", issue.Key, r.cfg.Project)
}

func (r *rankProject) todo(issues ...scratchIssue) {
	for _, issue := range issues {
		r.setStatus(issue.Key, "todo")
		r.board.note("set %s todo", issue.Key)
	}
}

func (r *rankProject) wait(what string, want func(api.State) bool) api.State {
	r.t.Helper()
	return r.waitWithin(25*time.Second, what, want)
}

// waitWithin is wait with the bound of its own: the reads of a daemon whose rank reads failed
// back off for up to 32 s each (backoff.Wait).
func (r *rankProject) waitWithin(bound time.Duration, what string, want func(api.State) bool) api.State {
	r.t.Helper()
	var s api.State
	if !testwait.Holds(testwait.Bounded(r.t, bound, 5*time.Second), 50*time.Millisecond, func() bool { s = r.d.state(); return want(s) }) {
		r.t.Fatalf("waited for %s: %s, active %v, waiting %v, blocked %v", what, rankStateText(s), s.Admission.Active, s.Admission.Waiting, s.Admission.Blocked)
	}
	r.board.note("%s: active %v, waiting %v, %s", what, s.Admission.Active, s.Admission.Waiting, rankStateText(s))
	return s
}

func rankStateText(s api.State) string {
	if s.Admission.Rank == nil {
		return "no rank object"
	}
	rank := s.Admission.Rank
	return fmt.Sprintf("setting %q order %v readAt %v unread %+v", rank.Setting, rank.Order, rank.ReadAt, rank.Unread)
}

func issueKeys(issues []scratchIssue) []string {
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		keys = append(keys, issue.Key)
	}
	return keys
}

// rankCurrent says whether the daemon holds a current decision, under board rank alone, that
// orders its line as order.
func rankCurrent(s api.State, order ...string) bool {
	rank := s.Admission.Rank
	return rank != nil && rank.Setting == record.BoardRankAlone && rank.ReadAt != nil && rank.Unread == nil && slices.Equal(rank.Order, order)
}

func (r *rankProject) line(issues ...scratchIssue) api.State {
	keys := issueKeys(issues)
	return r.wait("current rank line "+fmt.Sprint(keys), func(s api.State) bool { return rankCurrent(s, keys...) })
}

func (r *rankProject) slot(winner scratchIssue, other ...string) api.State {
	want := append(append([]string{}, other...), winner.Key)
	slices.Sort(want)
	return r.wait("slot for "+winner.Key, func(s api.State) bool { return slices.Equal(holders(s), want) })
}

// takesSlot waits for the free slot to go to want or to one of rivals, each holding it beside the
// slots of keep alone, and fails the step naming the rival that took it. It then waits for
// Dispatch to show want in_progress.
func (r *rankProject) takesSlot(want scratchIssue, rivals []scratchIssue, keep ...string) api.State {
	r.t.Helper()
	return r.takesSlotWithin(25*time.Second, want, rivals, keep...)
}

// takesSlotWithin is takesSlot with the bound of its own (waitWithin).
func (r *rankProject) takesSlotWithin(bound time.Duration, want scratchIssue, rivals []scratchIssue, keep ...string) api.State {
	r.t.Helper()
	candidates := append([]scratchIssue{want}, rivals...)
	holding := func(s api.State, issue scratchIssue) bool {
		return slices.Equal(holders(s), slices.Sorted(slices.Values(append(slices.Clone(keep), issue.Key))))
	}
	s := r.waitWithin(bound, "the free slot to go to one of "+fmt.Sprint(issueKeys(candidates)), func(s api.State) bool {
		return slices.ContainsFunc(candidates, func(issue scratchIssue) bool { return holding(s, issue) })
	})
	for _, rival := range rivals {
		if holding(s, rival) {
			r.t.Fatalf("%s takes the free slot ahead of %s: active %v, waiting %v", rival.Key, want.Key, s.Admission.Active, s.Admission.Waiting)
		}
	}
	awaitDispatchStatus(r.t, r.baseURL, want.Key, "in_progress")
	r.board.note("%s takes the free slot; Dispatch shows it in_progress", want.Key)
	return s
}

func (r *rankProject) putHolder(title string) scratchIssue {
	issue := r.file(title, 2, nil)
	r.todo(issue)
	r.newWinner(issue)
	return issue
}

func (r *rankProject) free(holder scratchIssue, status string) {
	r.setStatus(holder.Key, status)
	r.board.note("freed %s's slot by moving it to %s in Dispatch", holder.Key, status)
}

func (r *rankProject) newWinner(issue scratchIssue, other ...string) {
	r.slot(issue, other...)
	awaitDispatchStatus(r.t, r.baseURL, issue.Key, "in_progress")
	r.board.note("Dispatch shows %s in_progress", issue.Key)
}

// seedTree leaves a live root with its architect due a launch, as admission_issues_live_test.go does.
func (r *rankProject) seedTree(issue scratchIssue, at phase.Phase) {
	t := r.t
	t.Helper()
	status := "in_progress"
	if at == phase.Accepting {
		status = "needs_review"
	}
	shown := r.setStatus(issue.Key, status)
	var dispatchRow struct {
		Rank     string `json:"rank"`
		Priority *int   `json:"priority"`
	}
	dispatchCall(t, r.baseURL, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, &dispatchRow)
	priority, _ := record.DispatchPriority(dispatchRow.Priority)
	r.approve(issue.PrimaryArtifactID)
	st, err := store.Open(t.Context(), r.cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate the daemon store before seeding: %v", err)
	}
	p, err := claim.ProjectToken(r.cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	records := record.NewStore()
	ctx := t.Context()
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: issue.Key, Tree: issue.Key, Project: r.cfg.Project, Title: issue.Key, Repo: liveRepo, GitHubRepo: liveRepo, DefaultBranch: "main", Phase: at, Generation: 1, Status: status, DispatchStatus: status, Rank: dispatchRow.Rank, Priority: priority, LastDispatchSeq: shown.LastSeq, HandedOver: true}, at); err != nil {
			return err
		}
		if _, err := treelifecycle.Open(ctx, tx, string(p), issue.Key, treelifecycle.AuthorityWorkflow); err != nil {
			return err
		}
		approved := 1
		if err := records.PutGate(ctx, tx, record.DesignGate{
			Issue: issue.Key, ArtifactID: issue.PrimaryArtifactID,
			LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true,
		}); err != nil {
			return err
		}
		if at != phase.Accepting {
			return nil
		}
		_, suffix, _ := strings.Cut(issue.Key, "-")
		number, err := strconv.Atoi(suffix)
		if err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: liveRepo, Number: number, Branch: "legion/" + issue.Key, HeadSHA: admissionIssuesHead, CheckedHead: admissionIssuesHead, CheckRuns: []record.AttemptRun{{Name: admissionIssuesCheck, ID: 1}}}); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, Claim: "seeded-implementer", HandoffCommit: "implement-1"}); err != nil {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleReviewer, Claim: "seeded-reviewer", HandoffRecord: "review-1", HandoffVersion: 1, Summary: "reviewed", Decision: &record.ReviewDecision{State: "approved", Head: admissionIssuesHead}})
	}); err != nil {
		t.Fatal(err)
	}
	token := r.architectToken(issue.Key)
	if _, err := st.AdmitClaim(ctx, supervise.Claim{Token: token, Project: p, Tree: issue.Key, Issue: issue.Key, Role: claim.RoleArchitect, Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t))}); err != nil {
		t.Fatal(err)
	}
	writePrompt(t, r.cfg, token)
	r.board.note("seeded %s at %s through the daemon's store, with no slot", issue.Key, at)
}

// firstAdmissionReturn represents work whose first worker task is owed but whose run has
// never been admitted. The project already completed cutover, so phase is not legacy evidence.
func (r *rankProject) firstAdmissionReturn(issue scratchIssue) {
	var cutOver bool
	if err := r.pool.QueryRow(r.t.Context(), `select exists(select 1 from run_permit_cutovers where project = $1)`, r.cfg.Project).Scan(&cutOver); err != nil {
		r.t.Fatal(err)
	}
	if !cutOver {
		r.t.Fatal("first-admission fixture must be created after this project's actual cutover")
	}
	r.seedTree(issue, phase.Implementing)
	generation := r.record(issue.Key).Generation
	now := time.Now().UTC()
	token := r.roleToken(issue.Key, claim.RoleImplementer)
	task := "Begin " + issue.Key + "'s first implementing task."
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer,
			Claim: token, Entry: 1, EntryTask: task, EntryRaisedAt: now}); err != nil {
			return err
		}
		return workflow.StartOrOwe(ctx, tx, records, issue.Key, record.SuperviseRequest{
			Op: "start", Tree: issue.Key, Role: claim.RoleImplementer, Phase: phase.Implementing,
			Generation: generation, Entry: 1, Task: task}, now)
	}); err != nil {
		r.t.Fatal(err)
	}
	changed := r.patch(issue.Key, asPerson, map[string]any{"title": issue.Key + " first task is ready"})
	r.waitIssueApplied(changed)
	r.wait("an unpermitted first task in the returned rank band", func(s api.State) bool {
		line := s.Issues[issue.Key].WaitingLine
		return line != nil && line.Kind == "returning" && slices.Contains(s.Admission.Waiting, issue.Key)
	})
	r.noNewStart(issue)
}

func (r *rankProject) runPermit(key string) record.RunPermit {
	issue := r.record(key)
	if !record.Continues(issue) {
		r.t.Fatalf("%s has no continuation permit: %+v", key, issue.RunPermit)
	}
	return *issue.RunPermit
}

func (r *rankProject) sameRun(key string, slot api.SlotView, permit record.RunPermit) {
	current := r.d.state().Issues[key].Slot
	if current == nil || current.Index != slot.Index || !current.AdmittedAt.Equal(slot.AdmittedAt) ||
		r.runPermit(key) != permit {
		r.t.Fatalf("%s changed its counted row or permit: slot %+v, want %+v and %+v", key, current, slot, permit)
	}
}

func (r *rankProject) noNewStart(issue scratchIssue) {
	if got := r.record(issue.Key); record.Continues(got) || r.d.state().Issues[issue.Key].Slot != nil {
		r.t.Fatalf("new run %s started while admission held it: permit %+v", issue.Key, got.RunPermit)
	}
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue.Key {
			r.t.Fatalf("new run %s reached the runtime while admission held it", issue.Key)
		}
	}
}

func (r *rankProject) launch(key string, role claim.Role) (string, string) {
	r.agents.walkIssue = walkIssue{key: r.record(key).Tree}
	c := r.agents.workerOf(key, role)
	return c.session, c.secret
}

// sendBack returns issue from accepting through its architect's own request_backward_move. The
// run the daemon started keeps its permit and its counted row: it waits on no free slot.
func (r *rankProject) sendBack(issue scratchIssue) {
	before := r.wait(issue.Key+" at accepting with its counted row", func(s api.State) bool {
		return s.Issues[issue.Key].Phase == phase.Accepting && s.Issues[issue.Key].Slot != nil
	}).Issues[issue.Key].Slot
	permit := r.runPermit(issue.Key)
	session, secret := r.launch(issue.Key, claim.RoleArchitect)
	grant := sessionGrants(r.t, r.d, session, secret, issue.Key)
	code, body := r.d.request(http.MethodPost, "/legion/v1/phase/backward", api.PhaseBackwardRequest{GrantID: grant(), Issue: issue.Key, To: phase.Implementing, Reason: "Acceptance asks for one more change"}, false)
	if code != http.StatusOK {
		r.t.Fatalf("return %s: %d %s", issue.Key, code, body)
	}
	r.wait(issue.Key+" continues implementing on the same row", func(s api.State) bool {
		return s.Issues[issue.Key].Phase == phase.Implementing && s.Issues[issue.Key].Slot != nil
	})
	r.sameRun(issue.Key, *before, permit)
	r.board.note("architect's backward request for %s answered 200; its permit and counted row are unchanged", issue.Key)
}

// continues holds that issue, a run the daemon started that came back, holds its row beside the
// rows of others, with no free slot and no rank decision, and that its implementer's start is
// delivered.
func (r *rankProject) continues(issue scratchIssue, others ...string) {
	r.slot(issue, others...)
	r.workerTask(issue, claim.RoleImplementer, phase.Implementing)
}

// returnedWinner holds that issue, an unpermitted run whose work came back, takes the free slot
// ahead of rivals and that its implementer's start is delivered.
func (r *rankProject) returnedWinner(issue scratchIssue, rivals ...scratchIssue) {
	r.takesSlot(issue, rivals)
	r.workerTask(issue, claim.RoleImplementer, phase.Implementing)
}

func (r *rankProject) workerTask(issue scratchIssue, role claim.Role, at phase.Phase) {
	session, _ := r.launch(issue.Key, role)
	c := r.agents.claims[r.roleToken(issue.Key, role)]
	prompt := c.take()
	r.wait(fmt.Sprintf("%s's %s took its actual %s task", issue.Key, role, at), func(s api.State) bool {
		worker := s.Issues[issue.Key].Workers[role].Claim
		return worker.Session == session && worker.PendingTask != nil && worker.PendingTask.Phase == at
	})
	r.board.note("%s received delivery %s: %s", c.token, prompt.DeliveryID, prompt.Message)
	c.endTurn()
}

// cliState is `legion state --json` of r's daemon, read with the branch's `legion`.
func (p *deliveryRankProof) cliState(r *rankProject) api.State {
	p.t.Helper()
	return p.cliStateOf(p.legion, r)
}

// cliStateOf is `legion state --json` of r's daemon, read with the executable legion.
func (p *deliveryRankProof) cliStateOf(legion string, r *rankProject) api.State {
	p.t.Helper()
	var state api.State
	if err := json.Unmarshal([]byte(rankRun(p.t, p.root, p.stateCommand(legion, r, "--json")...)), &state); err != nil {
		p.t.Fatalf("legion state --json: %v", err)
	}
	return state
}

// cliText is `legion state` of r's daemon, read with the branch's `legion`.
func (p *deliveryRankProof) cliText(r *rankProject) string {
	p.t.Helper()
	return p.cliTextOf(p.legion, r)
}

// cliTextOf is `legion state` of r's daemon, read with the executable legion.
func (p *deliveryRankProof) cliTextOf(legion string, r *rankProject) string {
	p.t.Helper()
	return rankRun(p.t, p.root, p.stateCommand(legion, r)...)
}

// stateCommand is the command that runs `legion state` of r's daemon with legion. The branch's
// `legion` presents the daemon's operator bearer (--operator-token-file), which every state read
// of a daemon of this release needs (api's stateReader); a `legion` of an earlier release reads
// that release's daemon, which takes a state read with no credential, and knows no such flag.
func (p *deliveryRankProof) stateCommand(legion string, r *rankProject, flags ...string) []string {
	command := []string{"env", "LEGION_DAEMON_URL=" + r.d.base, legion, "state"}
	if legion == p.legion {
		command = append(command, "--operator-token-file", r.cfg.OperatorTokenFile)
	}
	return append(command, flags...)
}

// cliActive holds that `legion state --json` lists exactly want under admission.active.
func (p *deliveryRankProof) cliActive(r *rankProject, want ...scratchIssue) {
	p.t.Helper()
	state := p.cliState(r)
	if got, keys := holders(state), slices.Sorted(slices.Values(issueKeys(want))); !slices.Equal(got, keys) {
		p.t.Fatalf("legion state --json admission.active = %v, want %v", got, keys)
	}
	p.note("legion state --json lists %v under admission.active", state.Admission.Active)
}

// rankBandWords is what a waiting line reason says where it names a priority band: "at P1",
// "with no priority", "It has no priority, so it waits after every issue at P0 to P3."
var rankBandWords = regexp.MustCompile(`\bP[0-3]\b|no priority`)

// cliLine holds that `legion state --json` and `legion state` of r show the daemon's current
// decision under board rank alone ordering its line as order, with exactly order waiting in that
// order, and that neither names a priority band in any member's reason.
func (p *deliveryRankProof) cliLine(r *rankProject, order ...scratchIssue) {
	p.t.Helper()
	p.cliLineOf(p.legion, r, record.BoardRankAlone, order...)
}

// cliLineOf is cliLine read with the executable legion, under setting: under board rank alone no
// member's reason names a priority band, and under priority first the first member's reason and
// its line in `legion state` name the band it waits in.
func (p *deliveryRankProof) cliLineOf(legion string, r *rankProject, setting record.RankSetting, order ...scratchIssue) {
	p.t.Helper()
	keys := issueKeys(order)
	state := p.cliStateOf(legion, r)
	rank := state.Admission.Rank
	if rank == nil || rank.Setting != setting || rank.ReadAt == nil || rank.Unread != nil || !slices.Equal(rank.Order, keys) {
		p.t.Fatalf("legion state --json rank = %s, want %s, read, ordering %v", rankStateText(state), setting, keys)
	}
	if !slices.Equal(state.Admission.Waiting, keys) {
		p.t.Fatalf("legion state --json admission.waiting = %v, want %v", state.Admission.Waiting, keys)
	}
	banded := setting == record.PriorityFirst
	for i, key := range keys {
		line := state.Issues[key].WaitingLine
		switch {
		case line == nil:
			p.t.Fatalf("legion state --json: %s has no waiting line", key)
		case !banded && (line.Priority != nil || rankBandWords.MatchString(line.Reason)):
			p.t.Fatalf("legion state --json: %s's waiting line names a priority band: %+v", key, line)
		case banded && i == 0 && (line.Priority == nil || !rankBandWords.MatchString(line.Reason)):
			p.t.Fatalf("legion state --json: %s, first in the line, names no priority band: %+v", key, line)
		}
		p.note("legion state --json: %s: %q", key, line.Reason)
	}
	text := p.cliTextOf(legion, r)
	said := "rank: " + strings.ReplaceAll(string(setting), "_", " ") + ", read "
	var saying, block bool
	var listed []string
	for line := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(line, said) {
			saying = true
			p.note("legion state: %s", line)
		}
		if strings.HasPrefix(line, "waiting line: ") {
			block = true
			p.note("legion state: %s", line)
			continue
		}
		member, indented := strings.CutPrefix(line, "  ")
		if block = block && indented; !block {
			continue
		}
		if names := rankBandWords.MatchString(member); !banded && names || banded && len(listed) == 0 && !names {
			p.t.Fatalf("legion state's waiting line under %s: %q", setting, line)
		}
		key, _, _ := strings.Cut(member, " ")
		listed = append(listed, key)
		p.note("legion state: %s", line)
	}
	if !saying || !slices.Equal(listed, keys) {
		p.t.Fatalf("legion state did not say %q and list %v in that order (listed %v):\n%s", said, keys, listed, text)
	}
}

func (p *deliveryRankProof) orderHolders() {
	board := p.board()
	r := board.project("A", 2)
	proxy := newRankProxy(p.t, board.server.base, nil)
	r.cfg.DispatchURL = proxy.url
	r.boot()
	h := r.putHolder("H: prerequisite holding a slot")
	g := r.file("G: independent holder", 2, nil)
	r.before(h.Key, g.Key)
	r.todo(g)
	r.newWinner(g, h.Key)

	z := r.file("Z: P0 blocked by H", 0, map[string]any{"blocked_by": []string{h.Key}})
	w := r.file("W: first issue waiting for a slot", 1, nil)
	r.before(w.Key, h.Key)
	r.before(z.Key, w.Key)
	r.todo(z, w)
	r.line(z, w)
	cli := p.checkHolderSlots(r, w.Key, 1, h.Key, g.Key)
	if !slices.Equal(blockedBy(cli, z.Key), []string{h.Key}) {
		p.t.Fatalf("Z (%s) does not wait on H (%s): %v", z.Key, h.Key, cli.Admission.Blocked)
	}
	// Dispatch assigns rank strings, so assert the relative board places 30 < 50 < 60 < 90.
	board.places(z, w, h, g)
	decision := p.rankAt(proxy, *cli.Admission.Rank.ReadAt)
	if decision.First != w.Key || !belowFirst(decision, g.Key) || belowFirst(decision, h.Key) {
		p.t.Fatalf("Dispatch answers first %q and holders %+v, want first W (%s), G (%s) below it and H (%s) not",
			decision.First, decision.Holders, w.Key, g.Key, h.Key)
	}
	p.note("Dispatch's answer at %s names %s first, %s below it, and %s not below it", decision.ReadAt, w.Key, g.Key, h.Key)
}

// belowFirst says whether Dispatch's decision puts holder below its first waiting key.
func belowFirst(decision record.RankDecision, holder string) bool {
	i := slices.IndexFunc(decision.Holders, func(h record.RankHolder) bool { return h.Issue == holder })
	return i >= 0 && decision.Holders[i].BelowFirst
}

// checkHolderSlots checks the CLI's summary and the individual slots it reports in JSON.
// JSON identifies the holders and the waiter, but does not say which holders it counted below.
func (p *deliveryRankProof) checkHolderSlots(r *rankProject, first string, below int, holding ...string) api.State {
	p.t.Helper()
	state := p.cliState(r)
	slots := state.Admission.Slots
	want := record.BelowFirstWaiting{Count: below, First: first}
	if slots == nil || slots.BelowFirstWaiting == nil || *slots.BelowFirstWaiting != want || slots.P0 != 0 ||
		slots.Cap != len(holding) || slots.InUse != len(holding) {
		p.t.Fatalf("legion state --json slots = %+v, want %+v and %d of %d in use (0 P0)", slots, want, len(holding), len(holding))
	}
	if got := holders(state); !slices.Equal(got, slices.Sorted(slices.Values(holding))) {
		p.t.Fatalf("legion state --json active = %v, want %v", got, holding)
	}
	for _, key := range holding {
		if slot := state.Issues[key].Slot; slot == nil || slot.State == "" {
			p.t.Fatalf("legion state --json: %s has no slot entry with a state: %+v", key, slot)
		}
	}
	if issue := state.Issues[first]; issue.Slot != nil || issue.WaitingLine == nil ||
		!strings.Contains(issue.WaitingLine.Reason, "in Dispatch's delivery rank") {
		p.t.Fatalf("legion state --json: %s's slot = %+v and waiting line = %+v, want a slotless start in Dispatch's delivery rank", first, issue.Slot, issue.WaitingLine)
	}
	reason := fmt.Sprintf("%d holders rank below %s, which waits for a slot.", below, first)
	if below == 1 {
		reason = fmt.Sprintf("1 holder ranks below %s, which waits for a slot.", first)
	}
	text := p.cliText(r)
	prefix := fmt.Sprintf("slots: %d of %d in use (0 P0): ", len(holding), len(holding))
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, prefix) && strings.HasSuffix(line, reason) && line == slots.Line {
			p.note("legion state: %s", line)
			p.note("legion state --json: %s: %q", first, state.Issues[first].WaitingLine.Reason)
			return state
		}
	}
	p.t.Fatalf("legion state did not print the JSON slots line with prefix %q and reason %q:\n%s", prefix, reason, text)
	return api.State{}
}

// checkUncountedSlots checks that with no current decision the slots line of `legion state` gives
// no count of holders below a first waiter and says that the count waits for Dispatch's decision,
// and that `legion state --json` names no first waiter.
func (p *deliveryRankProof) checkUncountedSlots(r *rankProject) {
	p.t.Helper()
	state := p.cliState(r)
	slots := state.Admission.Slots
	if slots == nil || slots.BelowFirstWaiting != nil {
		p.t.Fatalf("legion state --json slots = %+v, want no first waiter and no count without a current decision", slots)
	}
	const waits = "The count of holders below the first waiting issue waits for Dispatch's delivery rank decision."
	text := p.cliText(r)
	for line := range strings.SplitSeq(text, "\n") {
		if line = strings.TrimSpace(line); !strings.HasPrefix(line, "slots: ") {
			continue
		}
		if line != slots.Line || !strings.HasSuffix(line, ". "+waits) || strings.Contains(line, "which waits for a slot") {
			p.t.Fatalf("legion state slots line = %q, want the JSON line %q, with no count and ending %q", line, slots.Line, waits)
		}
		p.note("legion state: %s", line)
		return
	}
	p.t.Fatalf("legion state printed no slots line:\n%s", text)
}
