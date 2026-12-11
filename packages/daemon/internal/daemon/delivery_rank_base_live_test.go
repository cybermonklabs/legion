//go:build e2e

package daemon

import (
	"debug/buildinfo"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// buildBase takes explicit prebuilt inputs when supplied. The standalone proof keeps its
// source-build route; prepared bounded runs never archive or compile inside the driver.
func (p *deliveryRankProof) buildBase(needDaemon, needDispatch bool) {
	t := p.t
	rev := os.Getenv("DELIVERY_RANK_BASE_COMMIT")
	if needDaemon {
		p.baseLegion = os.Getenv("DELIVERY_RANK_BASE_LEGION")
	}
	if needDispatch {
		p.baseDispatch = os.Getenv("DELIVERY_RANK_BASE_DISPATCH")
	}
	if p.baseLegion != "" || p.baseDispatch != "" {
		p.baseRoot = p.root
		p.baseStandin = os.Getenv(admissionStandinEnv)
		if p.baseLegion != "" {
			contracts := strings.Fields(rankRun(t, t.TempDir(), p.baseLegion, "version", "--contracts"))
			if len(contracts) < 2 || contracts[0] != "contract" {
				t.Fatalf("archived legion reports no contract: %v", contracts)
			}
			p.baseContract = contracts[1]
		}
		// --base-commit still selects an exact revision with prebuilt inputs. Require their
		// own build identity rather than trusting a filename or silently ignoring the flag.
		if rev != "" {
			rev = rankRun(t, p.root, "git", "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
			for name, binary := range map[string]string{"legion": p.baseLegion, "Dispatch": p.baseDispatch} {
				if binary == "" {
					continue
				}
				info, err := buildinfo.ReadFile(binary)
				if err != nil {
					t.Fatal(err)
				}
				if err := rankBaseBuildIdentity(info.Settings, rev); err != nil {
					t.Fatalf("prebuilt %s %v; build it from that checkout with VCS stamping", name, err)
				}
			}
		}
		return
	}

	started := time.Now()
	if rev == "" {
		main := "refs/remotes/origin/main"
		shallow := rankRun(t, p.root, "git", "rev-parse", "--is-shallow-repository") == "true"
		if shallow || exec.Command("git", "-C", p.root, "show-ref", "--verify", "--quiet", main).Run() != nil {
			fetch := []string{"env", "GIT_ALLOW_PROTOCOL=https:file", "git", "fetch", "--quiet", "--no-tags", "--filter=blob:none"}
			if shallow {
				fetch = append(fetch, "--unshallow", "origin", rankRun(t, p.root, "git", "rev-parse", "HEAD"))
			} else {
				fetch = append(fetch, "origin")
			}
			rankRun(t, p.root, append(fetch, "refs/heads/main:"+main)...)
		}
		rev = rankRun(t, p.root, "git", "merge-base", "HEAD", main)
		const reader = "packages/envoy/internal/dispatch/deliveryrank"
		if exec.Command("git", "-C", p.root, "cat-file", "-e", rev+":"+reader).Run() == nil {
			history := rankRun(t, p.root, "git", "rev-list", "--first-parent", "--reverse", main, "--", reader)
			added, _, _ := strings.Cut(history, "\n")
			if added == "" {
				t.Fatal("main has no first-parent history for the delivery rank reader")
			}
			rev = added + "^1"
		}
	}
	rev = rankRun(t, p.root, "git", "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	work := t.TempDir()
	p.baseRoot = filepath.Join(work, "base")
	if err := os.Mkdir(p.baseRoot, 0700); err != nil {
		t.Fatal(err)
	}
	rankRun(t, p.root, "env", "GIT_ALLOW_PROTOCOL=https:file", "bash", "-o", "pipefail", "-c",
		`git archive "$1" | tar -xf - -C "$2"`, "archive", rev, p.baseRoot)
	p.baseLegion = filepath.Join(work, "legion")
	p.baseDispatch = filepath.Join(work, "dispatch")
	rankRun(t, filepath.Join(p.baseRoot, "packages/daemon"), "go", "build", "-o", p.baseLegion, "./cmd/legion")
	rankRun(t, filepath.Join(p.baseRoot, "packages/envoy"), "go", "build", "-o", p.baseDispatch, "./cmd/dispatch")
	p.baseStandin, p.seedRepo, p.seedSHA = rankStandinAndSeed(t, p.root, work)
	p.baseContract = rankRun(t, p.baseRoot, "bash", "scripts/daemon-contract.sh")
	p.note("archived %s and built its legion and Dispatch serially in %s", rev, time.Since(started).Round(time.Millisecond))
}

// rankStandinAndSeed builds the repository's OMP stand-in from root, which an archived daemon's
// panes run in place of a model, and the fixture seed each such daemon's repository fetches, a
// commit made in work without relying on objects in the proof checkout.
func rankStandinAndSeed(t *testing.T, root, work string) (standin, seedRepo, seedSHA string) {
	t.Helper()
	standin = filepath.Join(work, "omp-standin")
	rankRun(t, filepath.Join(root, "packages/daemon"), "go", "build", "-o", standin, "./internal/runtime/tmux/testdata/omp-standin.go")
	seedRepo = filepath.Join(work, "seed")
	git := fixturegit.Isolated(t, work).With("GIT_ALLOW_PROTOCOL=file")
	git.Run(work, fixturegit.InitWorkTree(seedRepo, "main")...)
	if err := os.WriteFile(filepath.Join(seedRepo, "README"), []byte("Delivery rank fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git.Run(seedRepo, "git", "add", "README")
	tree := git.Run(seedRepo, "git", "write-tree")
	seedSHA = git.Run(seedRepo, "git", "commit-tree", tree, "-m", "Seed delivery rank fixture")
	git.Run(seedRepo, "git", "update-ref", "refs/heads/main", seedSHA)
	return standin, seedRepo, seedSHA
}

// rankDaemonBuild is an archived legion, its plugin contract, OMP stand-in and fixture seed.
type rankDaemonBuild struct {
	legion, contract, standin, seedRepo, seedSHA string
}

func (p *deliveryRankProof) oldBoard() *rankBoardRig {
	if p.baseDispatch == "" {
		p.t.Fatal("DELIVERY_RANK_BASE_DISPATCH must name a prebuilt real Dispatch without the delivery-rank route")
	}
	return p.withBoard(startScratchDispatchOn(p.t, scratchDispatchOptions{
		root: p.baseRoot, binary: p.baseDispatch, natsURL: p.broker, log: p.dispatchLog,
	}))
}

// startBase runs the archived pre-reader executable with the same daemon database the new build
// can open after it stops, through the shared released-daemon launcher.
func (p *deliveryRankProof) startBase(r *rankProject) func() {
	if p.baseLegion == "" || p.baseStandin == "" {
		p.t.Fatalf("this step requires DELIVERY_RANK_BASE_LEGION and %s, both prebuilt", admissionStandinEnv)
	}
	launcher := releasedDaemon{t: p.t, baseLegion: p.baseLegion, baseStandin: p.baseStandin,
		baseContract: p.baseContract,
		broker:       p.broker, daemonLog: p.daemonLog}
	seedReleasedRepository(p.t, &launcher)
	return launcher.startBase(r.personHandoverRig)
}

// startLegion runs build unmodified over r's database through the shared released-daemon launcher.
func (p *deliveryRankProof) startLegion(r *rankProject, build rankDaemonBuild) func() {
	launcher := releasedDaemon{t: p.t, baseLegion: build.legion, baseStandin: build.standin,
		baseContract: build.contract, seedRepo: build.seedRepo, seedSHA: build.seedSHA,
		broker: p.broker, daemonLog: p.daemonLog}
	return launcher.startBase(r.personHandoverRig)
}

func (p *deliveryRankProof) upgrade() {
	a := p.board().project("A", 1)
	stop := p.startBase(a)
	pulse := a.file("Cursor advance", 2, nil)
	a.patch(pulse.Key, asPerson, map[string]any{"title": "Cursor advances again"})
	js := workflowJetStream(p.t, p.broker)
	name := "legion-go-" + a.cfg.Project + "-dispatch"
	consumer, err := js.Consumer(p.t.Context(), "ENVOY_NOTIFICATIONS", name)
	if err != nil {
		p.t.Fatal(err)
	}
	var before *jetstream.ConsumerInfo
	testwait.WithinPolling(p.t, 15*time.Second, 50*time.Millisecond, "base durable to acknowledge a Dispatch event", func() bool {
		before, err = consumer.Info(p.t.Context())
		return err == nil && before.AckFloor.Consumer > 0 && before.NumAckPending == 0
	})
	subject := "notifications.dispatch.project." + a.cfg.Project + ".project.updated"
	if slices.Contains(before.Config.FilterSubjects, subject) {
		p.t.Fatal("base durable already has the project subject; use a pre-reader base")
	}
	p.note("base durable %s created %s, ack floor %+v", name, before.Created, before.AckFloor)
	stop()
	a.boot()
	p.waitProjectSubject(js, a, a.cfg.Project)
	after, err := consumer.Info(p.t.Context())
	if err != nil {
		p.t.Fatal(err)
	}
	if !after.Created.Equal(before.Created) || after.AckFloor.Stream < before.AckFloor.Stream || after.AckFloor.Consumer < before.AckFloor.Consumer {
		p.t.Fatalf("durable %s was replaced or rewound: before %s %+v, after %s %+v", name, before.Created, before.AckFloor, after.Created, after.AckFloor)
	}
	p.note("branch daemon uses the same durable, with ack floor %+v and project subject", after.AckFloor)
}

func (p *deliveryRankProof) cliRank(r *rankProject) json.RawMessage {
	out := rankRun(p.t, p.root, "env", "LEGION_DAEMON_URL="+r.d.base, p.legion, "state", "--json")
	var s struct {
		Admission struct {
			Rank json.RawMessage `json:"rank"`
		} `json:"admission"`
	}
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		p.t.Fatalf("legion state output: %v", err)
	}
	return s.Admission.Rank
}
