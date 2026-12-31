//go:build e2e

package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testbuild"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const rankEarlierDaemonCommit = "47a8e01774cf45e16632cd7156c2213f4b5af4bb"

const rankSigningKey = "DISPATCH_SIGNING_KEY=delivery-rank-proof-signing-key"

type rankBuilds struct {
	root, work string
	daemon     *rankDaemonBuild
}

func (b *rankBuilds) fullHistory(t *testing.T) {
	t.Helper()
	if rankRun(t, b.root, "git", "rev-parse", "--is-shallow-repository") == "true" {
		rankRunLong(t, b.root, "env", "GIT_ALLOW_PROTOCOL=https:file", "git", "fetch", "--quiet", "--no-tags", "--filter=blob:none",
			"--unshallow", "origin", rankRun(t, b.root, "git", "rev-parse", "HEAD"))
	}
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
		rankGo(t, filepath.Join(tree, "packages/daemon"), nil, "build", "-o", legion, "./cmd/legion")
		contract := rankRun(t, tree, "bash", "scripts/daemon-contract.sh")
		standin, seedRepo, seedSHA := rankStandinAndSeed(t, b.root, filepath.Join(b.work, "daemon-earlier-fixtures"))
		b.daemon = &rankDaemonBuild{legion: legion, contract: contract, standin: standin, seedRepo: seedRepo, seedSHA: seedSHA}
		p.note("archived %s (the reader release's merge) and built its legion (contract %s) in %s", rankEarlierDaemonCommit, contract, time.Since(started).Round(time.Millisecond))
	}
	return *b.daemon
}

func (p *deliveryRankProof) branchStamped() string {
	b, t := p.builds, p.t
	t.Helper()
	started := time.Now()
	stamp := rankRun(t, b.root, "git", "rev-parse", "HEAD")
	branch := filepath.Join(b.work, "dispatch-branch")
	rankGo(t, filepath.Join(b.root, "packages/envoy"), nil, "build", "-tags", "testhooks", "-ldflags", "-X main.buildCommit="+stamp, "-o", branch, "./cmd/dispatch")
	p.note("built the branch's Dispatch stamped %s in %s", stamp, time.Since(started).Round(time.Millisecond))
	return branch
}

func (p *deliveryRankProof) stampedBoard(binary string, env ...string) *rankBoardRig {
	return p.withBoard(startScratchDispatchOn(p.t, scratchDispatchOptions{root: p.root, binary: binary, natsURL: p.broker, log: p.dispatchLog, env: env}))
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

type rankDecisionWire struct {
	Project string  `json:"project"`
	Setting *string `json:"rank_order"`
	Bands   []struct {
		Band     string   `json:"band"`
		Returned []string `json:"returned"`
		Starting []string `json:"starting"`
	} `json:"bands"`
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

func (p *deliveryRankProof) startEarlierDaemon(r *rankProject) func() {
	return p.startLegion(r, p.earlierDaemon())
}

func (p *deliveryRankProof) unstampedBranch() string {
	return testbuild.EnvoyBinary(p.t, "./cmd/dispatch")
}
