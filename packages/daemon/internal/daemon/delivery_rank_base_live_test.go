//go:build e2e

package daemon

import (
	"crypto/tls"
	"debug/buildinfo"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// buildBase takes explicit prebuilt inputs when supplied: DELIVERY_RANK_BASE_LEGION and the
// stand-in admissionStandinEnv names when needDaemon, DELIVERY_RANK_BASE_DISPATCH when
// needDispatch. A prepared bounded run never archives or compiles inside the driver. With
// neither, the standalone proof builds DELIVERY_RANK_BASE_COMMIT, else main's first commit before
// the delivery-rank reader (buildBaseAt).
func (p *deliveryRankProof) buildBase(needDaemon, needDispatch bool) {
	t := p.t
	rev := os.Getenv("DELIVERY_RANK_BASE_COMMIT")
	if needDaemon {
		p.base.legion = os.Getenv("DELIVERY_RANK_BASE_LEGION")
	}
	if needDispatch {
		p.baseDispatch = os.Getenv("DELIVERY_RANK_BASE_DISPATCH")
	}
	if p.base.legion == "" && p.baseDispatch == "" {
		p.buildBaseAt(rev)
		return
	}
	p.baseRoot = p.root
	p.base.standin = os.Getenv(admissionStandinEnv)
	if p.base.legion != "" {
		contracts := strings.Fields(rankRun(t, t.TempDir(), p.base.legion, "version", "--contracts"))
		if len(contracts) < 2 || contracts[0] != "contract" {
			t.Fatalf("archived legion reports no contract: %v", contracts)
		}
		p.base.contract = contracts[1]
	}
	// --base-commit still selects an exact revision with prebuilt inputs. Require their own build
	// identity rather than trusting a filename or silently ignoring the flag.
	if rev == "" {
		return
	}
	rev = rankRun(t, p.root, "git", "rev-parse", "--verify", "--end-of-options", rev+"^{commit}")
	for name, binary := range map[string]string{"legion": p.base.legion, "Dispatch": p.baseDispatch} {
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

// buildBaseAt archives rev and builds its legion and Dispatch, the old processes a step runs
// beside the current build's; an empty rev is main's first commit before the delivery-rank reader.
func (p *deliveryRankProof) buildBaseAt(rev string) {
	t := p.t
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
			// The reader stays on main after its first addition. The parent of
			// that first path change is therefore the first pre-reader commit
			// the backward first-parent walk would reach.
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
	p.base.legion = filepath.Join(work, "legion")
	p.baseDispatch = filepath.Join(work, "dispatch")
	rankRun(t, filepath.Join(p.baseRoot, "packages/daemon"), "go", "build", "-o", p.base.legion, "./cmd/legion")
	rankRun(t, filepath.Join(p.baseRoot, "packages/envoy"), "go", "build", "-o", p.baseDispatch, "./cmd/dispatch")
	p.base.standin = rankStandin(t, p.root, work)
	p.base.contract = rankRun(t, p.baseRoot, "bash", "scripts/daemon-contract.sh")
	p.note("archived %s and built its legion and Dispatch serially in %s", rev, time.Since(started).Round(time.Millisecond))
}

// rankStandin builds the repository's OMP stand-in from root into work, which an archived
// daemon's panes run in place of a model.
func rankStandin(t *testing.T, root, work string) string {
	t.Helper()
	standin := filepath.Join(work, "omp-standin")
	rankRun(t, filepath.Join(root, "packages/daemon"), "go", "build", "-o", standin, "./internal/runtime/tmux/testdata/omp-standin.go")
	return standin
}

// rankDaemonBuild is an archived `legion` a step starts in place of the branch's daemon
// (startLegion): the executable, the plugin contract its archive declares
// (scripts/daemon-contract.sh) and the OMP stand-in its panes run.
type rankDaemonBuild struct {
	legion, contract, standin string
}

func (p *deliveryRankProof) oldBoard() *rankBoardRig {
	if p.baseDispatch == "" {
		p.t.Fatal("DELIVERY_RANK_BASE_DISPATCH must name a prebuilt real Dispatch without the delivery-rank route")
	}
	return p.withBoard(startScratchDispatchOn(p.t, scratchDispatchOptions{
		root: p.baseRoot, binary: p.baseDispatch, natsURL: p.broker, log: p.dispatchLog,
	}))
}

// startBase runs the archived pre-reader executable (buildBase) with the same daemon database the
// new build can open after it stops.
func (p *deliveryRankProof) startBase(r *rankProject) func() {
	if p.base.legion == "" || p.base.standin == "" {
		p.t.Fatalf("this step requires DELIVERY_RANK_BASE_LEGION and %s, both prebuilt, or neither", admissionStandinEnv)
	}
	return p.startLegion(r, p.base)
}

// startLegion runs the archived executable of build for r's project, with r's daemon database
// and configuration, through the released-daemon launcher (releasedDaemon.startBase), on a
// fixture repository of its own (seedReleasedRepository).
func (p *deliveryRankProof) startLegion(r *rankProject, build rankDaemonBuild) func() {
	archivedDatabase(r)
	launcher := releasedDaemon{t: p.t, baseLegion: build.legion, baseStandin: build.standin, baseContract: build.contract,
		broker: p.broker, daemonLog: p.daemonLog}
	seedReleasedRepository(p.t, &launcher)
	return launcher.startBase(r.personHandoverRig)
}

// archivedDatabase moves r's daemon onto an empty database of its own, once, before an archived
// release's daemon first opens it, so that release migrates it to its own schema, as a daemon of
// that release does. A clone of the branch's template holds the branch's later migrations, which
// the archived statements need not read: every daemon of one database moves to a release together
// (docs/rollbacks/20261207052831_step_runs.md), and 20261207052831_step_runs drops
// plan_tasks.part_of, which the reader release's state read selects. The branch's daemon that
// replaces the archived one on that database migrates it forward, as a deployment's roll does.
func archivedDatabase(r *rankProject) {
	if r.ownMigrations {
		return
	}
	r.pool.Close()
	r.useDatabase(testdb.Database(r.t, "legion_rank_archived"))
	r.ownMigrations = true
}

// stopLegion ends a started `legion` with SIGTERM, as a deployment's restart does, kills it after
// 25 s, and returns once it has exited (exited closes when its Wait returns).
func stopLegion(cmd *exec.Cmd, exited <-chan struct{}) {
	_ = cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-exited:
	case <-time.After(25 * time.Second):
		_ = cmd.Process.Kill()
		<-exited
	}
}

// loopbackGitHub gives an archived binary's normal api.github.com client a loopback HTTPS
// stand-in, serving the repositories under gitRoot over Git at head. The fixture trusts only its
// ephemeral certificate and never forwards a CONNECT to the network. answer may serve the caller's
// additional API records. It answers the CONNECT proxy's URL and the certificate's file.
func loopbackGitHub(t *testing.T, gitRoot, head string, answer func(http.ResponseWriter, *http.Request) bool) (string, string) {
	t.Helper()
	cert, pem := githubFixtureCert(t)
	ca := rankWriteFile(t, "github-fixture.pem", string(pem))
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + gitRoot, "GIT_HTTP_EXPORT_ALL=1"}}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "github.com" {
			backend.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if answer != nil && answer(w, r) {
			return
		}
		switch r.URL.Path {
		case "/graphql":
			role := "implement"
			if strings.Contains(r.Header.Get("Authorization"), "ghs_review") {
				role = "review"
			}
			fmt.Fprintf(w, `{"data":{"viewer":{"login":"legion-%s[bot]"},"repository":null}}`, role)
		case "/apps/legion-implement":
			fmt.Fprint(w, `{"id":1,"slug":"legion-implement"}`)
		case "/apps/legion-review":
			fmt.Fprint(w, `{"id":2,"slug":"legion-review"}`)
		case "/users/legion-implement[bot]", "/users/legion-review[bot]":
			fmt.Fprint(w, `{"id":42}`)
		case "/installation/repositories":
			fmt.Fprint(w, `{"total_count":1,"repositories":[{"full_name":"acme/widgets"}]}`)
		case "/repos/acme/widgets":
			fmt.Fprint(w, `{"full_name":"acme/widgets","default_branch":"main","private":true}`)
		case "/repos/acme/widgets/git/ref/heads/main", "/repos/acme/widgets/branches/main":
			fmt.Fprintf(w, `{"object":{"sha":%q},"commit":{"sha":%q}}`, head, head)
		case "/repos/acme/widgets/git/refs":
			var ref struct{ Ref, SHA string }
			if r.Method != http.MethodPost || json.NewDecoder(r.Body).Decode(&ref) != nil ||
				!strings.HasPrefix(ref.Ref, "refs/heads/legion/") || ref.SHA != head {
				http.Error(w, "expected an issue branch at the fixture head", http.StatusBadRequest)
				return
			}
			// The archived daemon fetches the issue branch from Git before provisioning
			// its real tmux workspace. Its REST create and Git fetch must see the same refs.
			cmd := exec.CommandContext(r.Context(), git, "update-ref", ref.Ref, head)
			cmd.Dir = filepath.Join(gitRoot, "acme", "widgets")
			cmd.Env = fixtureenv.Isolated(filepath.Dir(gitRoot))
			if out, err := cmd.CombinedOutput(); err != nil {
				http.Error(w, fmt.Sprintf("create fixture branch: %v: %s", err, out), http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"ref":%q,"object":{"sha":%q}}`, ref.Ref, head)
		case "/rate_limit":
			fmt.Fprint(w, `{"resources":{"core":{"limit":5000,"remaining":4999},"graphql":{"limit":5000,"remaining":4999}}}`)
		default:
			http.Error(w, "fixture does not serve "+r.URL.Path, http.StatusNotFound)
		}
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	t.Cleanup(server.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || (r.Host != "api.github.com:443" && r.Host != "github.com:443") {
			http.Error(w, "only the fixture GitHub address is available", http.StatusBadGateway)
			return
		}
		relayConnect(w, server.Listener.Addr().String(), "fixture GitHub did not answer")
	}))
	t.Cleanup(proxy.Close)
	return proxy.URL, ca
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
	out := rankRun(p.t, p.root, p.stateCommand(p.legion, r, "--json")...)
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
