//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The c-no-setting steps run the releases before this change beside the branch: the Legion daemon
// of the reader release, which takes the setting and the bands from Dispatch's answer and compares
// nothing of its own (record.OrderLine), and Dispatch of the release before this change, which
// ranks each project by its row of project_rank_orders and refuses a value it does not know. Each
// step runs one database that the earlier release migrates first, as production's is, and the
// branch's Dispatch rolls in beside it or replaces it. The cutover is the branch's own
// (api.DeliveryRankCutover), made by the startup announcer when every live server process serves
// the branch's stamped commit, so every branch process of these steps is a stamped build.
// c-scope-expiry reuses the earlier Dispatch release alone, beside the branch's daemon, as the
// release that still answers hidden_inputs (scopeExpiry). rankBuilds builds each of them once per
// run, on the first step that needs it.

// rankEarlierDaemonCommit is the reader release's merge commit, the release of the daemons
// production runs.
const rankEarlierDaemonCommit = "47a8e01774cf45e16632cd7156c2213f4b5af4bb"

// rankEarlierDispatchDefault selects the earlier Dispatch release when
// DELIVERY_RANK_EARLIER_DISPATCH_COMMIT is unset. The selected commit must be an ancestor of HEAD
// and carry the reader's per-project rank route, project_rank_orders and the merge window's
// stand-down on an unreadable setting. For each migration file it holds, the text HEAD's runner
// records as applied for that version must be that file's text or one its replaces lines name,
// since a release refuses a database that records, for a version, a text the release neither holds
// nor names; HEAD's runner records, for a file edited after it shipped, an earlier text of the
// version with the same statements (pgmigrate.Migration.AppliedChecksum), so a comment edit keeps
// this true. HEAD's file of the version must also accept that file's text, its own or one a
// replaces line names, for the steps whose earlier release migrates the database first
// (internal/pgmigrate/doc.go, "Recording versions and identities" and "Limits of identity checking
// and the versions command"). A migration HEAD adds after it, this change's own and main's later
// ones (20261217064910_drop_search_items_bm25_counts, say), is a version the earlier release does
// not hold, and its runner leaves that row as it is (pgmigrate.Reconcile).
// build-dispatch-build.sh also requires a commit no older than rankFloorTag.
const rankEarlierDispatchDefault = "18d523222b3c71b95ad8f762eb41b08d54f19fa0"

// rankFloorTag is the oldest release build-dispatch-build.sh builds, which it reads by its tag.
const rankFloorTag = "legion-envoy-v30.11.0"

// rankSigningKey is the one DISPATCH_SIGNING_KEY every Dispatch process of a c-no-setting step
// carries, as the earlier release does wherever it serves (earlierServer), c-scope-expiry
// included: two processes of one database refuse each other's registration unless their keys are
// shared (docs/site/src/content/docs/dispatch/server/processes.md).
const rankSigningKey = "DISPATCH_SIGNING_KEY=delivery-rank-proof-signing-key"

// rankBuilds holds the builds of the c-no-setting steps, the earlier Dispatch release among them,
// which c-scope-expiry reuses, each made on its first use and kept for the run's later steps: the
// work directory is the whole run's, not a step's.
type rankBuilds struct {
	root, work string
	history    bool
	commit     string
	daemon     *rankDaemonBuild
	earlier    string
	held       string
	stamp      string
	branch     string
	hooked     string
}

// earlierCommit is the earlier Dispatch release's commit, DELIVERY_RANK_EARLIER_DISPATCH_COMMIT or
// rankEarlierDispatchDefault, resolved to its full id.
func (b *rankBuilds) earlierCommit(t *testing.T) string {
	t.Helper()
	if b.commit == "" {
		rev := os.Getenv("DELIVERY_RANK_EARLIER_DISPATCH_COMMIT")
		if rev == "" {
			rev = rankEarlierDispatchDefault
		}
		b.fullHistory(t)
		b.commit = rankRun(t, b.root, "git", "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	}
	return b.commit
}

// fullHistory gives a shallow checkout, as CI's is, the history and the tag the earlier builds
// read: build-dispatch-build.sh builds only an ancestor of HEAD no older than rankFloorTag.
func (b *rankBuilds) fullHistory(t *testing.T) {
	t.Helper()
	if b.history {
		return
	}
	fetch := []string{"env", "GIT_ALLOW_PROTOCOL=https:file", "git", "fetch", "--quiet", "--no-tags", "--filter=blob:none"}
	if rankRun(t, b.root, "git", "rev-parse", "--is-shallow-repository") == "true" {
		rankRunLong(t, b.root, append(fetch, "--unshallow", "origin", rankRun(t, b.root, "git", "rev-parse", "HEAD"))...)
	}
	if exec.Command("git", "-C", b.root, "rev-parse", "--verify", "--quiet", "refs/tags/"+rankFloorTag).Run() != nil {
		rankRunLong(t, b.root, append(fetch, "origin", "refs/tags/"+rankFloorTag+":refs/tags/"+rankFloorTag)...)
	}
	b.history = true
}

// archive extracts the tree of commit into a directory of the run's own named dir.
func (b *rankBuilds) archive(t *testing.T, commit, dir string) string {
	t.Helper()
	tree := filepath.Join(b.work, dir)
	if err := os.Mkdir(tree, 0o700); err != nil {
		t.Fatal(err)
	}
	rankRun(t, b.root, "env", "GIT_ALLOW_PROTOCOL=https:file", "bash", "-o", "pipefail", "-c",
		`git archive "$1" | tar -xf - -C "$2"`, "archive", commit, tree)
	return tree
}

// earlierDaemon is the `legion` of rankEarlierDaemonCommit, archived and built as buildBase builds
// the pre-reader base, with the plugin contract its archive declares, the OMP stand-in its panes
// run and the fixture seed. The executable is named legion in a directory of its own, which
// startLegion puts first on the daemon's PATH.
func (p *deliveryRankProof) earlierDaemon() rankDaemonBuild {
	b, t := p.builds, p.t
	t.Helper()
	if b.daemon == nil {
		started := time.Now()
		b.fullHistory(t)
		tree := b.archive(t, rankEarlierDaemonCommit, "daemon-earlier")
		bin := filepath.Join(b.work, "legion-earlier")
		if err := os.Mkdir(bin, 0o700); err != nil {
			t.Fatal(err)
		}
		legion := filepath.Join(bin, "legion")
		rankRunLong(t, filepath.Join(tree, "packages/daemon"), "go", "build", "-o", legion, "./cmd/legion")
		contract := rankRun(t, tree, "bash", "scripts/daemon-contract.sh")
		standin, seedRepo, seedSHA := rankStandinAndSeed(t, b.root, filepath.Join(b.work, "daemon-earlier-fixtures"))
		b.daemon = &rankDaemonBuild{legion: legion, contract: contract, standin: standin, seedRepo: seedRepo, seedSHA: seedSHA}
		p.note("archived %s (the reader release's merge) and built its legion (contract %s) in %s", rankEarlierDaemonCommit, contract, time.Since(started).Round(time.Millisecond))
	}
	return *b.daemon
}

// earlierBuild is the directory packages/envoy/scripts/build-dispatch-build.sh writes for the
// earlier Dispatch release: its server, stamped with its commit, its web app, its `dispatch`
// command and the test data, as the two-build test reads it (DISPATCH_PREVIOUS_BUILD). It is
// DELIVERY_RANK_EARLIER_DISPATCH_BUILD where that names one, which the script leaves as it is when
// it holds a complete build of the commit, and a directory of the run's own otherwise.
func (p *deliveryRankProof) earlierBuild() string {
	b, t := p.builds, p.t
	t.Helper()
	if b.earlier == "" {
		started := time.Now()
		commit := b.earlierCommit(t)
		dir := os.Getenv("DELIVERY_RANK_EARLIER_DISPATCH_BUILD")
		if dir == "" {
			dir = filepath.Join(b.work, "dispatch-earlier")
		}
		rankRunLong(t, b.root, "env", "GIT_ALLOW_PROTOCOL=https:file", "bash", "packages/envoy/scripts/build-dispatch-build.sh", "--commit", commit, "--out", dir)
		if built, err := os.ReadFile(filepath.Join(dir, "COMMIT")); err != nil || strings.TrimSpace(string(built)) != commit {
			t.Fatalf("%s holds no complete build of %s: COMMIT %q (%v)", dir, commit, built, err)
		}
		b.earlier = dir
		p.note("the earlier Dispatch release is %s, built by build-dispatch-build.sh in %s (%s)", commit, dir, time.Since(started).Round(time.Millisecond))
	}
	return b.earlier
}

// earlierServer is the earlier release's envoy-dispatch and the settings it serves with: its own
// web app and the step's signing key.
func (p *deliveryRankProof) earlierServer() (string, []string) {
	dir := p.earlierBuild()
	return filepath.Join(dir, "envoy-dispatch"), []string{rankSigningKey, "DISPATCH_WEB_DIST=" + filepath.Join(dir, "web")}
}

// The window hold of the earlier release (earlierHeld): a test hook that holds one pass of the
// window's evaluator after it read the settings and judged every head, before it posts a check
// run, until the proof lets it go. It holds the first pass whose every verdict is a pass or a hold
// of the conflict rule, writes that pass's prepared verdicts to <DELIVERY_RANK_WINDOW_HOLD>/arrived
// and waits for <DELIVERY_RANK_WINDOW_HOLD>/release, for three minutes at most. It is source the
// proof writes into its own archive of the earlier release and builds there, never a switch of a
// release.
const (
	rankWindowHoldAnchor = "\tverdicts := evaluation.Heads\n"
	rankWindowHoldCall   = rankWindowHoldAnchor + "\tdeliveryRankWindowHold(verdicts)\n"
	rankWindowHoldFunc   = `
// deliveryRankWindowHold is the delivery-rank proof's hold of one pass (delivery_rank_fleet_live_test.go).
func deliveryRankWindowHold(verdicts []HeadVerdict) {
	dir := os.Getenv("DELIVERY_RANK_WINDOW_HOLD")
	if dir == "" || len(verdicts) < 2 {
		return
	}
	for _, v := range verdicts {
		if v.Conclusion != "success" && !strings.HasPrefix(v.Title, "Held by ") {
			return
		}
	}
	arrived := filepath.Join(dir, "arrived")
	if _, err := os.Stat(arrived); err == nil {
		return
	}
	prepared, err := json.Marshal(verdicts)
	if err != nil || os.WriteFile(arrived, prepared, 0o600) != nil {
		return
	}
	for deadline := time.Now().Add(3 * time.Minute); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
			return
		}
	}
}
`
)

// earlierHeld is the earlier release's envoy-dispatch with the window hold, stamped with its
// commit, built from an archive of its own.
func (p *deliveryRankProof) earlierHeld() string {
	b, t := p.builds, p.t
	t.Helper()
	if b.held == "" {
		started := time.Now()
		commit := b.earlierCommit(t)
		tree := b.archive(t, commit, "dispatch-earlier-held")
		rankPatch(t, filepath.Join(tree, "packages/envoy/internal/dispatch/mergewindow/evaluator.go"), "", rankWindowHoldFunc,
			"import (\n", "import (\n\t\"os\"\n\t\"path/filepath\"\n", rankWindowHoldAnchor, rankWindowHoldCall)
		b.held = filepath.Join(b.work, "dispatch-earlier-held", "envoy-dispatch")
		rankRunLong(t, filepath.Join(tree, "packages/envoy"), "go", "build", "-tags", "testhooks", "-ldflags", "-X main.buildCommit="+commit, "-o", b.held, "./cmd/dispatch")
		p.note("built %s with the proof's window hold in its evaluator in %s", commit, time.Since(started).Round(time.Millisecond))
	}
	return b.held
}

// rankPatch rewrites the Go file path: each pair of edits replaces its first string, which the
// file must hold once, with its second; tail is appended. The result is written to out, or over
// path where out is "".
func rankPatch(t *testing.T, path, out, tail string, edits ...string) {
	t.Helper()
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	for i := 0; i < len(edits); i += 2 {
		if n := strings.Count(text, edits[i]); n != 1 {
			t.Fatalf("%s holds %q %d times, want once: the proof's hook no longer fits the file", path, edits[i], n)
		}
		text = strings.Replace(text, edits[i], edits[i+1], 1)
	}
	if out == "" {
		out = path
	}
	if err := os.WriteFile(out, []byte(text+tail), 0o600); err != nil {
		t.Fatal(err)
	}
}

// branchStamp is the commit the branch's Dispatch of these steps is stamped with, the checkout's
// HEAD: another commit than the earlier release's, so the registry shows two builds while both
// serve.
func (p *deliveryRankProof) branchStamp() string {
	b, t := p.builds, p.t
	t.Helper()
	if b.stamp == "" {
		b.stamp = rankRun(t, b.root, "git", "rev-parse", "HEAD")
		if b.stamp == b.earlierCommit(t) {
			t.Fatalf("the checkout's HEAD is the earlier release %s; the proof needs the branch", b.stamp)
		}
	}
	return b.stamp
}

// branchStamped is the branch's envoy-dispatch stamped as the image build stamps it
// (-X main.buildCommit), so the startup announcer names its commit and makes the cutover.
func (p *deliveryRankProof) branchStamped() string {
	b, t := p.builds, p.t
	t.Helper()
	if b.branch == "" {
		started := time.Now()
		b.branch = filepath.Join(b.work, "dispatch-branch")
		rankRunLong(t, filepath.Join(b.root, "packages/envoy"), "go", "build", "-tags", "testhooks", "-ldflags", "-X main.buildCommit="+p.branchStamp(), "-o", b.branch, "./cmd/dispatch")
		p.note("built the branch's Dispatch stamped %s in %s", b.stamp, time.Since(started).Round(time.Millisecond))
	}
	return b.branch
}

// The cutover hold of the branch (branchHooked): a test hook in the startup announcer that holds
// its transaction after the cutover's hook (Deps.Agreed) has made the cutover and recorded its
// events, and before the transaction commits, until the proof lets it go. It writes
// <DELIVERY_RANK_CUTOVER_HOLD>/arrived and waits for <DELIVERY_RANK_CUTOVER_HOLD>/release, for a
// minute at most, and the announcing transaction's bound becomes two minutes, so the hold does
// not end it. The branch's source is not changed: the hooked build reads a copy of started.go
// through go build's -overlay.
const (
	rankCutoverHoldTimeout = "const statementTimeout = 3 * time.Second\n"
	rankCutoverHoldAnchor  = "\t\t\t\tif committed, err = a.deps.Agreed(ctx, tx); err != nil {\n\t\t\t\t\treturn false, fmt.Errorf(\"act on every live server process serving %s: %w\", commit, err)\n\t\t\t\t}\n"
	rankCutoverHoldFunc    = `
// deliveryRankCutoverHold is the delivery-rank proof's hold of the cutover's transaction
// (delivery_rank_fleet_live_test.go).
func deliveryRankCutoverHold() {
	dir := os.Getenv("DELIVERY_RANK_CUTOVER_HOLD")
	if dir == "" || os.WriteFile(filepath.Join(dir, "arrived"), nil, 0o600) != nil {
		return
	}
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
			return
		}
	}
}
`
)

// branchHooked is branchStamped with the cutover hold.
func (p *deliveryRankProof) branchHooked() string {
	b, t := p.builds, p.t
	t.Helper()
	if b.hooked == "" {
		started := time.Now()
		original := filepath.Join(b.root, "packages/envoy/internal/dispatch/startup/started.go")
		copied := filepath.Join(b.work, "started.go")
		rankPatch(t, original, copied, rankCutoverHoldFunc,
			"import (\n", "import (\n\t\"os\"\n\t\"path/filepath\"\n",
			rankCutoverHoldTimeout, "const statementTimeout = 2 * time.Minute\n",
			rankCutoverHoldAnchor, rankCutoverHoldAnchor+"\t\t\t\tif committed != nil {\n\t\t\t\t\tdeliveryRankCutoverHold()\n\t\t\t\t}\n")
		overlay, err := json.Marshal(map[string]map[string]string{"Replace": {original: copied}})
		if err != nil {
			t.Fatal(err)
		}
		path := rankWriteFile(t, "overlay.json", string(overlay))
		b.hooked = filepath.Join(b.work, "dispatch-branch-hooked")
		rankRunLong(t, filepath.Join(b.root, "packages/envoy"), "go", "build", "-tags", "testhooks", "-overlay", path, "-ldflags", "-X main.buildCommit="+p.branchStamp(), "-o", b.hooked, "./cmd/dispatch")
		p.note("built the branch's Dispatch stamped %s with the proof's cutover hold in %s", b.stamp, time.Since(started).Round(time.Millisecond))
	}
	return b.hooked
}

// stampedBoard starts the step's Dispatch from binary on a database of its own, with env.
func (p *deliveryRankProof) stampedBoard(binary string, env ...string) *rankBoardRig {
	return p.withBoard(startScratchDispatchOn(p.t, scratchDispatchOptions{root: p.root, binary: binary, natsURL: p.broker, log: p.dispatchLog, env: env}))
}

// earlierBoard starts the step's Dispatch from the earlier release on a database of its own, which
// that release migrates first.
func (p *deliveryRankProof) earlierBoard() *rankBoardRig {
	binary, env := p.earlierServer()
	board := p.stampedBoard(binary, env...)
	board.note("the earlier release %s serves the step's database at %s", p.builds.commit, board.server.base)
	return board
}

// replace stops the board's first process and starts binary in its place, on its database and its
// port, with env: a Dispatch replaced by another build on the same database.
func (b *rankBoardRig) replace(binary string, env ...string) {
	b.t.Helper()
	b.server.stop()
	b.server.binary, b.server.env = binary, b.processEnv(env)
	b.server.start()
	b.note("replaced the step's Dispatch at %s by %s on the same database", b.server.base, binary)
}

// processEnv is env with what each process of the board's Dispatch reads beside it: the package's
// broker, where a daemon on dispatch_token_broker trades for its token (sharedScratchBroker), and
// the origins of the step's proxies it takes a proof for (acceptProofsAt).
func (b *rankBoardRig) processEnv(env []string) []string {
	all := append(sharedScratchBroker().dispatchEnv(), env...)
	if len(b.server.proofOrigins) > 0 {
		all = append(all, "DISPATCH_PROOF_ORIGINS="+strings.Join(b.server.proofOrigins, ","))
	}
	return all
}

// beside starts another Dispatch process from binary on the board's database, its NATS and its
// App, with env and the shared signing key: a process of a roll, serving beside the first.
func (b *rankBoardRig) beside(binary string, env ...string) *scratchDispatch {
	t := b.t
	t.Helper()
	first := b.server
	d := &scratchDispatch{
		t: t, binary: binary, dir: first.dir, webDist: first.webDist, database: first.database, natsURL: first.natsURL,
		token: first.token, home: filepath.Join(t.TempDir(), "home"), log: first.log, env: b.processEnv(append([]string{rankSigningKey}, env...)),
		github: first.github, proofOrigins: slices.Clone(first.proofOrigins),
	}
	if d.github != "" {
		d.env = append([]string{"DISPATCH_GITHUB_API_BASE=" + d.github, "DISPATCH_APP_CLIENT_ID=Iv1.scratch", "DISPATCH_APP_PEM_B64=" + scratchAppKey(t)}, d.env...)
	}
	if err := os.MkdirAll(d.home, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.stop() })
	d.start()
	b.note("started %s beside it on the same database at %s", binary, d.base)
	return d
}

// lapse holds the process the registry names under commit out of the registry for good while it
// still serves: a trigger of the step's database refuses every write of its row, its heartbeat's
// renew and its return alike, and the proof prunes the row, as the registry's prune loop deletes a
// row its process left behind (processes.PruneAge). Its heartbeat fails from then on and its routes
// answer as before; the fleet agrees without it.
func (b *rankBoardRig) lapse(commit string) {
	b.t.Helper()
	ctx := b.t.Context()
	rows, err := b.pool.Query(ctx, `select instance::text from server_processes where commit = $1`, commit)
	if err != nil {
		b.t.Fatal(err)
	}
	instances, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(instances) != 1 {
		b.t.Fatalf("the registry names %v under %s (%v), want one process", instances, commit, err)
	}
	instance := instances[0]
	if !regexp.MustCompile(`^[0-9a-f-]{36}$`).MatchString(instance) {
		b.t.Fatalf("the registry's instance %q is no uuid", instance)
	}
	for _, statement := range []string{
		`create or replace function delivery_rank_proof_lapse() returns trigger language plpgsql as $f$
		begin raise exception 'the delivery-rank proof holds this server process out of the registry'; end $f$`,
		`create trigger delivery_rank_proof_lapse before insert or update on server_processes for each row
		when (new.instance::text = '` + instance + `') execute function delivery_rank_proof_lapse()`,
		`delete from server_processes where instance::text = '` + instance + `'`,
	} {
		if _, err := b.pool.Exec(ctx, statement); err != nil {
			b.t.Fatalf("hold %s out of the registry: %v", instance, err)
		}
	}
	b.note("the process of %s (instance %s) can no longer write its registry row, and the proof pruned the row", commit, instance)
}

// cutoverEvents counts the project.updated events of the cutover's actor of project.
func (b *rankBoardRig) cutoverEvents(project string) int {
	b.t.Helper()
	var n int
	if err := b.pool.QueryRow(b.t.Context(), `select count(*) from events where type = 'project.updated' and project_key = $1
		and actor->>'kind' = 'system' and actor->>'id' = 'delivery-rank-cutover'`, project).Scan(&n); err != nil {
		b.t.Fatal(err)
	}
	return n
}

// rankCutoverRead is what the step's database says of the cutover: the default of
// project_rank_orders.rank_order as the catalog prints it, the projects whose row holds another
// value than one_board_order or none, and the projects with no row.
type rankCutoverRead struct {
	defaulted       string
	others, missing []string
}

func (b *rankBoardRig) readCutover() rankCutoverRead {
	b.t.Helper()
	var read rankCutoverRead
	if err := b.pool.QueryRow(b.t.Context(), `
		select coalesce((select pg_get_expr(d.adbin, d.adrelid) from pg_attribute a
			join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
			where a.attrelid = 'project_rank_orders'::regclass and a.attname = 'rank_order'), ''),
		       coalesce((select array_agg(r.project_key || '=' || coalesce(r.rank_order, 'null') order by r.project_key)
			from project_rank_orders r where r.rank_order is distinct from 'one_board_order'), '{}'),
		       coalesce((select array_agg(p.key order by p.key) from projects p
			where not exists (select from project_rank_orders r where r.project_key = p.key)), '{}')`).Scan(&read.defaulted, &read.others, &read.missing); err != nil {
		b.t.Fatal(err)
	}
	return read
}

// cutover waits for the cutover: one_board_order is the column's default and no row of
// project_rank_orders holds another value or none, or each project of told has a project.updated
// of the cutover's actor. Either is the cutover's own commit, which writes both, so a step reads
// what each control leaves out of it (the rows, a project with no row, the events) from the daemon
// and the processes, after this wait.
func (b *rankBoardRig) cutover(told ...*rankProject) {
	b.t.Helper()
	var read rankCutoverRead
	counts := map[string]int{}
	if !testwait.Holds(testwait.Bounded(b.t, 60*time.Second, 5*time.Second), 100*time.Millisecond, func() bool {
		read = b.readCutover()
		events := len(told) > 0
		for _, r := range told {
			counts[r.cfg.Project] = b.cutoverEvents(r.cfg.Project)
			events = events && counts[r.cfg.Project] > 0
		}
		return events || len(read.others) == 0 && read.defaulted == "'one_board_order'::text"
	}) {
		b.t.Fatalf("waited for the cutover: default %q, rows of another value %v, cutover events %v", read.defaulted, read.others, counts)
	}
	b.note("the cutover is made: default %q, rows of another value than one_board_order %v, projects with no row %v, cutover events %v", read.defaulted, read.others, read.missing, counts)
}

// noCutover holds for the length of a span, while the processes serving the board's database
// disagree, that a client of the earlier process at earlier reads no one_board_order in its
// project reads, and that the database shows no cutover: no default of
// project_rank_orders.rank_order of one_board_order, no row holding it, and no event of the
// cutover's actor.
func (b *rankBoardRig) noCutover(span time.Duration, earlier string, told ...*rankProject) {
	b.t.Helper()
	deadline := time.Now().Add(span)
	for time.Now().Before(deadline) {
		for _, path := range []string{"/api/v1/projects", "/api/v2/projects"} {
			if status, read := dispatchAnswerAs(b.t, earlier, http.MethodGet, path, nil, asPerson); status != http.StatusOK || strings.Contains(string(read), "one_board_order") {
				b.t.Fatalf("while two builds serve, the earlier process's GET %s answered HTTP %d %s, want 200 with no one_board_order", path, status, read)
			}
		}
		var stored int
		if err := b.pool.QueryRow(b.t.Context(), `select count(*) from project_rank_orders where rank_order = 'one_board_order'`).Scan(&stored); err != nil {
			b.t.Fatal(err)
		}
		read := b.readCutover()
		if read.defaulted != "" || stored != 0 {
			b.t.Fatalf("a cutover was made while two builds serve: default %q, %d rows hold one_board_order", read.defaulted, stored)
		}
		for _, r := range told {
			if n := b.cutoverEvents(r.cfg.Project); n != 0 {
				b.t.Fatalf("%s has %d cutover events while two builds serve", r.cfg.Project, n)
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	b.note("for %s while both builds serve: the earlier process's project reads carry no one_board_order, no default of project_rank_orders.rank_order, no row holds one_board_order, no cutover event", span)
}

// rankRow is the value project's row of project_rank_orders holds: "null" for a row holding none,
// "no row" for none.
func (b *rankBoardRig) rankRow(project string) string {
	b.t.Helper()
	var value *string
	err := b.pool.QueryRow(b.t.Context(), `select rank_order from project_rank_orders where project_key = $1`, project).Scan(&value)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "no row"
	case err != nil:
		b.t.Fatal(err)
	case value == nil:
		return "null"
	}
	return *value
}

// cutoverEventID is the id of project's one cutover event, as the daemon's processed_events names
// a Dispatch event (dispatch-<id>), and the project's sequence the event moved it to.
func (b *rankBoardRig) cutoverEventID(project string) (string, int64) {
	b.t.Helper()
	var id, seq int64
	if err := b.pool.QueryRow(b.t.Context(), `select e.id, p.last_seq from events e join projects p on p.key = e.project_key
		where e.type = 'project.updated' and e.project_key = $1 and e.actor->>'id' = 'delivery-rank-cutover'`, project).Scan(&id, &seq); err != nil {
		b.t.Fatalf("read %s's cutover event: %v", project, err)
	}
	return fmt.Sprintf("dispatch-%d", id), seq
}

// applied waits until r's daemon has applied the Dispatch event eventID (processed_events), which
// it records under the event's own id, or for a project.updated, a rank input more than one
// daemon applies, as rank:<its project>:<id> (intake's rankEventID).
func (r *rankProject) applied(eventID string) {
	r.t.Helper()
	// The daemon's DSN carries pgxpool's own parameters (pool_max_conns), which a plain connection
	// would send to the server.
	pool, err := pgxpool.New(r.t.Context(), r.cfg.PostgresDSN)
	if err != nil {
		r.t.Fatal(err)
	}
	defer pool.Close()
	testwait.WithinPolling(r.t, 30*time.Second, 50*time.Millisecond, "the daemon of "+r.cfg.Project+" to apply "+eventID, func() bool {
		var taken bool
		if err := pool.QueryRow(r.t.Context(), `select exists(select 1 from processed_events where source = 'dispatch'
			and event_id in ($1, 'rank:' || $2 || ':' || $1))`, eventID, r.cfg.Project).Scan(&taken); err != nil {
			r.t.Fatal(err)
		}
		return taken
	})
	r.board.note("the daemon of %s applied %s", r.cfg.Project, eventID)
}

// rankDecisionWire is a decision of the per-project rank route as it crosses the wire.
type rankDecisionWire struct {
	Project string  `json:"project"`
	Setting *string `json:"rank_order"`
	Bands   []struct {
		Band     string   `json:"band"`
		Returned []string `json:"returned"`
		Starting []string `json:"starting"`
	} `json:"bands"`
	ReadSet struct {
		Projects map[string]int64 `json:"projects"`
	} `json:"read_set"`
	ReadAt time.Time `json:"read_at"`
}

func (d rankDecisionWire) order() []string {
	var order []string
	for _, band := range d.Bands {
		order = append(append(order, band.Returned...), band.Starting...)
	}
	return order
}

func (d rankDecisionWire) setting() string {
	if d.Setting == nil {
		return "none"
	}
	return *d.Setting
}

func rankDecodeDecision(t *testing.T, e rankExchange) rankDecisionWire {
	t.Helper()
	var d rankDecisionWire
	if err := json.Unmarshal(e.body, &d); err != nil {
		t.Fatalf("decode the rank answer %s: %v", e.body, err)
	}
	return d
}

// answered waits for the first answer of the rank route that the process at upstream gives the
// proxy after mark, and answers it.
func (p *deliveryRankProof) answered(proxy *rankProxy, upstream string, mark time.Time) rankExchange {
	p.t.Helper()
	var found rankExchange
	testwait.WithinPolling(p.t, 40*time.Second, 50*time.Millisecond, "an answer of the rank route from "+upstream, func() bool {
		for _, e := range proxy.exchanges() {
			if e.upstream == upstream && e.at.After(mark) {
				found = e
				return true
			}
		}
		return false
	})
	return found
}

// noDecision holds that the process at upstream answered every rank read after mark with no
// decision.
func (p *deliveryRankProof) noDecision(proxy *rankProxy, upstream string, mark time.Time) {
	p.t.Helper()
	for _, e := range proxy.exchanges() {
		if e.upstream == upstream && e.at.After(mark) && e.status == http.StatusOK {
			p.t.Fatalf("the earlier process at %s answered a decision after the cutover: %s", upstream, e.body)
		}
	}
}

// earlierRanks asks the process at base for project's decision on its issues, as a daemon asks,
// and answers the status and the body.
func (p *deliveryRankProof) earlierRanks(base, project string, issues ...scratchIssue) (int, []byte) {
	p.t.Helper()
	return dispatchAnswerWith(p.t, base, http.MethodPost, "/api/v2/projects/"+project+"/delivery-rank", rankRequestBody(issueKeys(issues)...), bearing(scratchAgentToken))
}

// startEarlierDaemon starts the daemon of rankEarlierDaemonCommit for r's project.
func (p *deliveryRankProof) startEarlierDaemon(r *rankProject) func() {
	return p.startLegion(r, p.earlierDaemon())
}

// unstampedBranch is the branch's envoy-dispatch as testbuild builds it, with no stamp, so the
// startup announcer never names its commit.
func (p *deliveryRankProof) unstampedBranch() string {
	return testbuild.EnvoyBinary(p.t, "./cmd/dispatch")
}
