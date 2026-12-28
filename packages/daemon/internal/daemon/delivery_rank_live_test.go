//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testbuild"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testport"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type deliveryRankProof struct {
	liveProof
	root, broker, legion, baseRoot, baseDispatch string
	base                                         rankDaemonBuild
	daemonLog, dispatchLog                       io.Writer
	builds                                       *rankBuilds
	archives                                     *rankArchives
}

type rankStep struct {
	name string
	base bool
	cli  bool
	run  func(*deliveryRankProof)
}

//nolint:paralleltest // it is a live proof on the one NATS server LEGION_E2E_NATS_URL names, and each selected step owns its daemons until that step's cleanup completes.
func TestDeliveryRankLive(t *testing.T) {
	broker := os.Getenv(liveNATSURLEnv)
	if broker == "" {
		t.Skip("scripts/e2e/delivery-rank.sh supplies the proof's broker")
	}
	root := os.Getenv(testbuild.RootEnv)
	if os.Getenv("LEGION_TEST_BUILD_BAZEL") != "" {
		root = proofCheckoutRoot(t)
	}
	if root == "" {
		t.Fatal("the script must name its repository root")
	}
	p := deliveryRankProof{liveProof: liveProof{t: t}, root: root, broker: broker}
	if log := os.Getenv(liveDaemonLogEnv); log != "" {
		p.daemonLog = evidenceFile(t, log)
		p.dispatchLog = evidenceFile(t, filepath.Join(filepath.Dir(log), "dispatch.log"))
	}
	steps := []rankStep{
		{"c-one-order-admission", false, true, (*deliveryRankProof).oneOrderAdmission},
		{"c-dependencies-other-project", false, false, (*deliveryRankProof).prerequisiteInOtherProject},
		{"c-clients", false, false, (*deliveryRankProof).clients},
	}
	if os.Getenv("DELIVERY_RANK_ROLLBACK") == "1" {
		p.builds = &rankBuilds{root: root, work: t.TempDir()}
		p.archives = newRankArchives(t, root)
		steps = []rankStep{
			{"c-no-setting-reader", false, false, (*deliveryRankProof).noSettingReader},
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
			{"c-event-upgrade", true, false, (*deliveryRankProof).upgrade},
			{"c-event-legacy-during-read", false, false, (*deliveryRankProof).legacyDuringRead},
			{"c-compat-mixed", true, false, (*deliveryRankProof).mixed},
			{"c-scope-expiry", false, true, (*deliveryRankProof).scopeExpiry},
			{"c-release-read-mixed", true, true, func(p *deliveryRankProof) { p.releaseRead("mixed") }},
			{"c-release-read-omitted", true, true, func(p *deliveryRankProof) { p.releaseRead("omitted") }},
			{"c-release-read-stale", false, true, func(p *deliveryRankProof) { p.releaseRead("stale") }},
			{"c-release-read-clear", false, true, func(p *deliveryRankProof) { p.releaseRead("clear") }},
			{"c-release-read-no-list", false, true, func(p *deliveryRankProof) { p.releaseRead("no-list") }},
		}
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
	if slices.ContainsFunc(steps, func(s rankStep) bool { return s.base }) {
		p.archives.start(p.resolveBase(os.Getenv("DELIVERY_RANK_BASE_COMMIT")))
	}
	if slices.ContainsFunc(steps, func(s rankStep) bool { return s.name == "c-event-legacy-during-read" }) {
		p.archives.start(p.resolveBase(dispatchWithoutRankRevisions))
	}
	if slices.ContainsFunc(steps, func(s rankStep) bool { return s.cli }) {
		p.legion = os.Getenv("DELIVERY_RANK_LEGION")
		if p.legion == "" {
			if os.Getenv("LEGION_TEST_BUILD_BAZEL") != "" {
				t.Fatal("the Bazel admission proof requires the declared legion binary")
			}
			p.legion = filepath.Join(t.TempDir(), "legion")
			rankGo(t, filepath.Join(root, "packages/daemon"), []string{"GOFLAGS="}, "build", "-p=1", "-o", p.legion, "./cmd/legion")
		}
	}
	if slices.ContainsFunc(steps, func(s rankStep) bool { return s.base }) {
		p.buildBase()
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
	server   *scratchDispatch
	pool     *pgxpool.Pool
	projects map[string]*rankProject
}

func (p *deliveryRankProof) board() *rankBoardRig {
	options := scratchDispatchOptions{root: p.root, natsURL: p.broker, log: p.dispatchLog}
	if os.Getenv("LEGION_TEST_BUILD_BAZEL") != "" {
		options.binary = testbuild.EnvoyBinary(p.t, "./cmd/dispatch")
	}
	return p.withBoard(startScratchDispatchOn(p.t, options))
}

func (p *deliveryRankProof) withBoard(server *scratchDispatch) *rankBoardRig {
	pool, err := pgxpool.New(p.t.Context(), server.database)
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(pool.Close)
	return &rankBoardRig{p, server, pool, map[string]*rankProject{}}
}

type rankProject struct {
	*personHandoverRig
	board         *rankBoardRig
	spacers       int
	ownMigrations bool
}

func (b *rankBoardRig) project(letter string, cap int) *rankProject {
	return b.projectOn(b.server, letter, cap)
}

func (b *rankBoardRig) projectOn(server *scratchDispatch, letter string, cap int) *rankProject {
	t := b.t
	r := b.createProject(server, letter)
	cfg := workflowConfigOn(t, b.broker, func(*testing.T, string) string { return server.base })
	cfg.Project = r.cfg.Project
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	cfg.AdmissionCap = cap
	cfg.ControllerWakeInterval = time.Hour
	p0Bound := 1
	cfg.AdmissionP0Bound = &p0Bound
	cfg.EnvoyURL = "http://" + testport.Refused(t)
	cfg.StateTokenFile = writeSecret(t, "state-token", "rank-state-"+randomSuffix(t)+randomSuffix(t))
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(server.token+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	r.cfg = cfg
	r.logs, r.github = &syncBuffer{}, admissionIssuesGitHub(t)
	r.architects, r.daemonLog = map[string]rigArchitect{}, b.daemonLog
	r.useDatabase(blockersDatabase(t))
	b.note("project %s: cap %d, its own daemon database", cfg.Project, cap)
	return r
}

func (b *rankBoardRig) createProject(server *scratchDispatch, letter string) *rankProject {
	t := b.t
	key := letter + randomSuffix(t)[:8]
	dispatchCall(t, server.base, http.MethodPost, "/api/v1/projects", map[string]any{"key": key, "name": "Delivery rank " + letter}, nil)
	dispatchCall(t, server.base, http.MethodPut, "/api/v1/projects/"+key+"/default-repository", map[string]string{"repo": "acme/widgets"}, nil)
	r := &rankProject{personHandoverRig: &personHandoverRig{t: t, baseURL: server.base, cfg: config.Config{Project: key}}, board: b}
	b.projects[key] = r
	return r
}

func (r *rankProject) useDatabase(dsn string) {
	raw, err := pgxpool.New(r.t.Context(), dsn)
	if err != nil {
		r.t.Fatal(err)
	}
	pool := testpg.ForProject(raw).(*store.Pool)
	r.t.Cleanup(pool.Close)
	r.cfg.PostgresDSN, r.pool = dsn, pool
}

func (r *rankProject) file(title string, priority int, fields map[string]any) scratchIssue {
	if fields == nil {
		fields = map[string]any{}
	}
	fields["force"] = true
	if priority != 0 {
		fields["priority"] = priority
	}
	if _, ok := fields["parent"]; !ok {
		fields["labels"] = []string{"legion"}
	}
	issue := r.create(asSession, title, fields)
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

func (r *rankProject) takesSlot(want scratchIssue, rivals []scratchIssue, keep ...string) api.State {
	r.t.Helper()
	return r.takesSlotWithin(25*time.Second, want, rivals, keep...)
}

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

func (r *rankProject) launch(key string, role claim.Role) (string, string) {
	token := r.roleToken(key, role)
	r.wait("launch of "+string(token), func(api.State) bool {
		return r.launches(string(token)) > 0
	})
	launch := lastLaunch(r.t, r.rt, token)
	dialShim(r.t, "unix://"+filepath.Join(r.cfg.StateDir, streamSocket), launch.BootToken)
	session, secret := registerLaunch(r.t, r.d, launch)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{ClaimToken: token, SessionID: session, Secret: secret, Generation: launch.Generation}, false)
	if status != http.StatusNoContent {
		r.t.Fatalf("ready %s: %d %s", token, status, body)
	}
	return session, secret
}

func (r *rankProject) workerTask(issue scratchIssue, role claim.Role, at phase.Phase) {
	session, _ := r.launch(issue.Key, role)
	r.wait(fmt.Sprintf("%s's ready %s has its %s task", issue.Key, role, at), func(s api.State) bool {
		worker := s.Issues[issue.Key].Workers[role].Claim
		return worker.Session == session && worker.PendingTask != nil && worker.PendingTask.Phase == at
	})
	r.board.note("%s's %s start is delivered: its ready claim holds the %s task", issue.Key, role, at)
}

func (p *deliveryRankProof) cliState(r *rankProject) api.State {
	p.t.Helper()
	return p.cliStateOf(p.legion, r)
}

func (p *deliveryRankProof) cliStateOf(legion string, r *rankProject) api.State {
	p.t.Helper()
	var state api.State
	if err := json.Unmarshal([]byte(rankRun(p.t, p.root, p.stateCommand(legion, r, "--json")...)), &state); err != nil {
		p.t.Fatalf("legion state --json: %v", err)
	}
	return state
}

func (p *deliveryRankProof) cliTextOf(legion string, r *rankProject) string {
	p.t.Helper()
	return rankRun(p.t, p.root, p.stateCommand(legion, r)...)
}

func (p *deliveryRankProof) stateCommand(legion string, r *rankProject, flags ...string) []string {
	command := []string{"env", "LEGION_DAEMON_URL=" + r.d.base, legion, "state"}
	if legion == p.legion {
		command = append(command, "--operator-token-file", r.cfg.OperatorTokenFile)
	}
	return append(command, flags...)
}

func (p *deliveryRankProof) cliActive(r *rankProject, want ...scratchIssue) {
	p.t.Helper()
	state := p.cliState(r)
	if got, keys := holders(state), slices.Sorted(slices.Values(issueKeys(want))); !slices.Equal(got, keys) {
		p.t.Fatalf("legion state --json admission.active = %v, want %v", got, keys)
	}
	p.note("legion state --json lists %v under admission.active", state.Admission.Active)
}

var rankBandWords = regexp.MustCompile(`\bP[0-3]\b|no priority`)

func (p *deliveryRankProof) cliLine(r *rankProject, order ...scratchIssue) {
	p.t.Helper()
	p.cliLineOf(p.legion, r, record.BoardRankAlone, order...)
}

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
