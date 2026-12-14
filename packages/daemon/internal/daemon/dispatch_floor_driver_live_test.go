//go:build e2e

// The floor proof's own driver. scripts/e2e/dispatch-floor.sh's negative control lays this file
// and dispatch_floor_live_test.go, and no other, over a `git archive` of daemon 47a8e017 and runs
// TestDispatchFloorLive there. So every helper the floor proof takes from the delivery-rank proof
// is copied here under a floor name, as it was when the control last passed, and the delivery-rank
// suite stays free to change. This file names no symbol that 47a8e017's tree lacks.

package daemon

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	floorPriority   = string(record.PriorityFirst)
	floorBoardOrder = string(record.BoardRankAlone)
)

type floorProof struct {
	liveProof
	root, broker, legion, baseRoot, baseLegion, baseDispatch string
	baseStandin, baseContract, seedRepo, seedSHA             string
	daemonLog, dispatchLog                                   io.Writer
}

func newFloorProof(t *testing.T, script string) floorProof {
	t.Helper()
	broker := os.Getenv(liveNATSURLEnv)
	if broker == "" {
		t.Skipf("%s starts the proof's broker", script)
	}
	root := os.Getenv(testbuild.RootEnv)
	if root == "" {
		t.Fatal("the script must name its repository root")
	}
	p := floorProof{liveProof: liveProof{t: t}, root: root, broker: broker}
	if log := os.Getenv(liveDaemonLogEnv); log != "" {
		p.daemonLog = evidenceFile(t, log)
		p.dispatchLog = evidenceFile(t, filepath.Join(filepath.Dir(log), "dispatch.log"))
	}
	return p
}

type floorBoardRig struct {
	*floorProof
	server *scratchDispatch
	pool   *pgxpool.Pool
}

func (p *floorProof) withBoard(server *scratchDispatch) *floorBoardRig {
	pool, err := pgxpool.New(p.t.Context(), server.database)
	if err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(pool.Close)
	return &floorBoardRig{p, server, pool}
}

// floorProject uses the handover rig's API calls, on this step's shared Dispatch and its own daemon database.
type floorProject struct {
	*personHandoverRig
	board *floorBoardRig
}

func (b *floorBoardRig) project(letter, setting string, cap int) *floorProject {
	t := b.t
	cfg := workflowConfigOn(t, b.broker, func(*testing.T, string) string { return b.server.base })
	cfg.Project = letter + randomSuffix(t)[:8]
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	cfg.PostgresDSN = blockersDatabase(t)
	cfg.AdmissionCap = cap
	cfg.ControllerWakeInterval = time.Hour
	p0Bound := 1
	cfg.AdmissionP0Bound = &p0Bound
	cfg.EnvoyURL = "http://" + testport.Refused(t)
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(b.server.token+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dispatchCall(t, b.server.base, http.MethodPost, "/api/v1/projects", map[string]any{"key": cfg.Project, "name": "Delivery rank " + letter}, nil)
	dispatchCall(t, b.server.base, http.MethodPut, "/api/v1/projects/"+cfg.Project+"/default-repository", map[string]string{"repo": "acme/widgets"}, nil)
	raw, err := pgxpool.New(t.Context(), cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	pool := store.NewPool(raw)
	t.Cleanup(pool.Close)
	r := &floorProject{personHandoverRig: &personHandoverRig{t: t, baseURL: b.server.base, cfg: cfg, pool: pool, logs: &syncBuffer{}, github: admissionIssuesGitHub(t), architects: map[string]rigArchitect{}, daemonLog: b.daemonLog}, board: b}
	if setting == floorBoardOrder {
		r.setOrder(setting)
	}
	b.note("project %s: cap %d, setting %s, its own daemon database", cfg.Project, cap, setting)
	return r
}

// setOrder stores the project's delivery-rank setting in Dispatch's project_rank_orders, as no
// route writes it. The table has no foreign key to projects, so the insert reads the setting's
// project from projects and stores no row for a key no project holds.
func (r *floorProject) setOrder(setting string) {
	tag, err := r.board.pool.Exec(r.t.Context(), `
		insert into project_rank_orders (project_key, rank_order)
		select key, $1::text from projects where key = $2
		on conflict (project_key) do update set rank_order = excluded.rank_order`, setting, r.cfg.Project)
	if err != nil || tag.RowsAffected() != 1 {
		r.t.Fatalf("set rank_order of %s: %s %v", r.cfg.Project, tag, err)
	}
}

func (r *floorProject) file(title string, priority int, fields map[string]any) scratchIssue {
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

func (r *floorProject) todo(issues ...scratchIssue) {
	for _, issue := range issues {
		r.setStatus(issue.Key, "todo")
		r.board.note("set %s todo", issue.Key)
	}
}

func (r *floorProject) wait(what string, want func(api.State) bool) api.State {
	r.t.Helper()
	var s api.State
	if !testwait.Holds(testwait.Bounded(r.t, 25*time.Second, 5*time.Second), 50*time.Millisecond, func() bool { s = r.d.state(); return want(s) }) {
		r.t.Fatalf("waited for %s: %s, active %v, waiting %v, blocked %v", what, floorStateText(s), s.Admission.Active, s.Admission.Waiting, s.Admission.Blocked)
	}
	r.board.note("%s: active %v, waiting %v, %s", what, s.Admission.Active, s.Admission.Waiting, floorStateText(s))
	return s
}

func floorStateText(s api.State) string {
	if s.Admission.Rank == nil {
		return "no rank object"
	}
	rank := s.Admission.Rank
	return fmt.Sprintf("setting %q order %v readAt %v unread %+v", rank.Setting, rank.Order, rank.ReadAt, rank.Unread)
}

func (r *floorProject) slot(winner scratchIssue, other ...string) api.State {
	want := append(append([]string{}, other...), winner.Key)
	slices.Sort(want)
	return r.wait("slot for "+winner.Key, func(s api.State) bool { return slices.Equal(holders(s), want) })
}

func (r *floorProject) newWinner(issue scratchIssue, other ...string) {
	r.slot(issue, other...)
	awaitDispatchStatus(r.t, r.baseURL, issue.Key, "in_progress")
	r.board.note("Dispatch shows %s in_progress", issue.Key)
}

func floorRun(t *testing.T, dir string, argv ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v\n%s", strings.Join(argv, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// prepareBaseDispatch prepares the historical server; cached names a complete Dispatch build, or is empty to build it.
func (p *floorProof) prepareBaseDispatch(cached string) (work, rev string) {
	t := p.t
	started := time.Now()
	rev = os.Getenv("DELIVERY_RANK_BASE_COMMIT")
	if rev == "" {
		main := "refs/remotes/origin/main"
		shallow := floorRun(t, p.root, "git", "rev-parse", "--is-shallow-repository") == "true"
		if shallow || exec.Command("git", "-C", p.root, "show-ref", "--verify", "--quiet", main).Run() != nil {
			fetch := []string{"env", "GIT_ALLOW_PROTOCOL=https:file", "git", "fetch", "--quiet", "--no-tags", "--filter=blob:none"}
			if shallow {
				fetch = append(fetch, "--unshallow", "origin", floorRun(t, p.root, "git", "rev-parse", "HEAD"))
			} else {
				fetch = append(fetch, "origin")
			}
			floorRun(t, p.root, append(fetch, "refs/heads/main:"+main)...)
		}
		rev = floorRun(t, p.root, "git", "merge-base", "HEAD", main)
		const reader = "packages/envoy/internal/dispatch/deliveryrank"
		if exec.Command("git", "-C", p.root, "cat-file", "-e", rev+":"+reader).Run() == nil {
			// The reader stays on main after its first addition. The parent of
			// that first path change is therefore the first pre-reader commit
			// the backward first-parent walk would reach.
			history := floorRun(t, p.root, "git", "rev-list", "--first-parent", "--reverse", main, "--", reader)
			added, _, _ := strings.Cut(history, "\n")
			if added == "" {
				t.Fatal("main has no first-parent history for the delivery rank reader")
			}
			rev = added + "^1"
		}
	}
	rev = floorRun(t, p.root, "git", "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	work = t.TempDir()
	p.baseRoot = filepath.Join(work, "base")
	if err := os.Mkdir(p.baseRoot, 0700); err != nil {
		t.Fatal(err)
	}
	archive := []string{"env", "GIT_ALLOW_PROTOCOL=https:file", "bash", "-o", "pipefail", "-c",
		`git archive "$1" "${@:3}" | tar -xf - -C "$2"`, "archive", rev, p.baseRoot}
	if cached != "" {
		// oldBoard uses packages/envoy as the server's cwd, including its checkout config.
		// Migrations are embedded; web/dist is absent from a source archive in either path.
		archive = append(archive, "packages/envoy")
	}
	floorRun(t, p.root, archive...)
	if cached != "" {
		commit, err := os.ReadFile(filepath.Join(cached, "COMMIT"))
		if err != nil || strings.TrimSpace(string(commit)) != rev {
			t.Fatalf("DELIVERY_RANK_BASE_DISPATCH_BUILD must hold a complete build of %s: COMMIT %q, %v", rev, commit, err)
		}
		p.baseDispatch = filepath.Join(cached, "envoy-dispatch")
		info, err := os.Stat(p.baseDispatch)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			t.Fatalf("DELIVERY_RANK_BASE_DISPATCH_BUILD has no executable envoy-dispatch: %v", err)
		}
	} else {
		p.baseDispatch = filepath.Join(work, "dispatch")
		floorRun(t, filepath.Join(p.baseRoot, "packages/envoy"), "go", "build", "-o", p.baseDispatch, "./cmd/dispatch")
	}
	p.note("prepared Dispatch %s in %s", rev, time.Since(started).Round(time.Millisecond))
	return work, rev
}

func (p *floorProof) oldBoard() *floorBoardRig {
	return p.withBoard(startScratchDispatchOn(p.t, scratchDispatchOptions{
		root: p.baseRoot, binary: p.baseDispatch, natsURL: p.broker, log: p.dispatchLog,
	}))
}
