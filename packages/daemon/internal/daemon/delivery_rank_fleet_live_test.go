//go:build e2e

package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testbuild"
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

func (p *deliveryRankProof) stampedBoard(binary string, env ...string) *rankBoardRig {
	return p.withBoard(startScratchDispatchOn(p.t, scratchDispatchOptions{root: p.root, binary: binary, natsURL: p.broker, log: p.dispatchLog, env: env}))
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
