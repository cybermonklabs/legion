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
	"time"

	"github.com/nats-io/nats.go/jetstream"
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
				revision := ""
				for _, setting := range info.Settings {
					if setting.Key == "vcs.revision" {
						revision = setting.Value
					}
				}
				if revision != rev {
					t.Fatalf("prebuilt %s revision %q, want --base-commit %s; build it from that checkout with VCS stamping", name, revision, rev)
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
	p.baseStandin = filepath.Join(work, "omp-standin")
	rankRun(t, filepath.Join(p.root, "packages/daemon"), "go", "build", "-o", p.baseStandin, "./internal/runtime/tmux/testdata/omp-standin.go")
	p.baseContract = rankRun(t, p.baseRoot, "bash", "scripts/daemon-contract.sh")
	p.note("archived %s and built its legion and Dispatch serially in %s", rev, time.Since(started).Round(time.Millisecond))
}

func (p *deliveryRankProof) oldBoard() *rankBoardRig {
	if p.baseDispatch == "" {
		p.t.Fatal("DELIVERY_RANK_BASE_DISPATCH must name a prebuilt real Dispatch without the delivery-rank route")
	}
	return p.withBoard(startScratchDispatchOn(p.t, scratchDispatchOptions{
		root: p.baseRoot, binary: p.baseDispatch, natsURL: p.broker, log: p.dispatchLog,
	}))
}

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

func (p *deliveryRankProof) upgrade() {
	a := p.board().project("A", rankPriority, 1)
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
