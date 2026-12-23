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

const rankEarlierDaemonCommit = "47a8e01774cf45e16632cd7156c2213f4b5af4bb"

const rankEarlierDispatchDefault = "18d523222b3c71b95ad8f762eb41b08d54f19fa0"

const rankFloorTag = "legion-envoy-v30.11.0"

const rankSigningKey = "DISPATCH_SIGNING_KEY=delivery-rank-proof-signing-key"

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

func (p *deliveryRankProof) earlierServer() (string, []string) {
	dir := p.earlierBuild()
	return filepath.Join(dir, "envoy-dispatch"), []string{rankSigningKey, "DISPATCH_WEB_DIST=" + filepath.Join(dir, "web")}
}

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

func (p *deliveryRankProof) stampedBoard(binary string, env ...string) *rankBoardRig {
	return p.withBoard(startScratchDispatchOn(p.t, scratchDispatchOptions{root: p.root, binary: binary, natsURL: p.broker, log: p.dispatchLog, env: env}))
}

func (p *deliveryRankProof) earlierBoard() *rankBoardRig {
	binary, env := p.earlierServer()
	board := p.stampedBoard(binary, env...)
	board.note("the earlier release %s serves the step's database at %s", p.builds.commit, board.server.base)
	return board
}

func (b *rankBoardRig) replace(binary string, env ...string) {
	b.t.Helper()
	b.server.stop()
	b.server.binary, b.server.env = binary, b.processEnv(env)
	b.server.start()
	b.note("replaced the step's Dispatch at %s by %s on the same database", b.server.base, binary)
}

func (b *rankBoardRig) processEnv(env []string) []string {
	all := append(sharedScratchBroker().dispatchEnv(), env...)
	if len(b.server.proofOrigins) > 0 {
		all = append(all, "DISPATCH_PROOF_ORIGINS="+strings.Join(b.server.proofOrigins, ","))
	}
	return all
}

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

func (b *rankBoardRig) cutoverEvents(project string) int {
	b.t.Helper()
	var n int
	if err := b.pool.QueryRow(b.t.Context(), `select count(*) from events where type = 'project.updated' and project_key = $1
		and actor->>'kind' = 'system' and actor->>'id' = 'delivery-rank-cutover'`, project).Scan(&n); err != nil {
		b.t.Fatal(err)
	}
	return n
}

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

func (b *rankBoardRig) cutoverEventID(project string) (string, int64) {
	b.t.Helper()
	var id, seq int64
	if err := b.pool.QueryRow(b.t.Context(), `select e.id, p.last_seq from events e join projects p on p.key = e.project_key
		where e.type = 'project.updated' and e.project_key = $1 and e.actor->>'id' = 'delivery-rank-cutover'`, project).Scan(&id, &seq); err != nil {
		b.t.Fatalf("read %s's cutover event: %v", project, err)
	}
	return fmt.Sprintf("dispatch-%d", id), seq
}

func (r *rankProject) applied(eventID string) {
	r.t.Helper()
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

func (p *deliveryRankProof) noDecision(proxy *rankProxy, upstream string, mark time.Time) {
	p.t.Helper()
	for _, e := range proxy.exchanges() {
		if e.upstream == upstream && e.at.After(mark) && e.status == http.StatusOK {
			p.t.Fatalf("the earlier process at %s answered a decision after the cutover: %s", upstream, e.body)
		}
	}
}

func (p *deliveryRankProof) earlierRanks(base, project string, issues ...scratchIssue) (int, []byte) {
	p.t.Helper()
	return dispatchAnswerWith(p.t, base, http.MethodPost, "/api/v2/projects/"+project+"/delivery-rank", rankRequestBody(issueKeys(issues)...), bearing(scratchAgentToken))
}

func (p *deliveryRankProof) startEarlierDaemon(r *rankProject) func() {
	return p.startLegion(r, p.earlierDaemon())
}

func (p *deliveryRankProof) unstampedBranch() string {
	return testbuild.EnvoyBinary(p.t, "./cmd/dispatch")
}
