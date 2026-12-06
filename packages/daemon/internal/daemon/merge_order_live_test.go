//go:build e2e

// The live proof's driver of the merge order in the merge window (the issue's checks
// c-merge-order and c-guidance-order, and the root's checks c-explicit-order and
// c-order-grouping), which scripts/e2e/merge-order.sh builds with `-tags e2e` and runs on the
// daemon's live-proof rig (RIG.md) through scripts/e2e/lib/live-rig.sh.
//
// What is real: the daemon (run) on its store; the scratch Dispatch, built from this checkout by
// the driver with its commit stamped (-X github.com/sjawhar/envoy/internal/buildversion.commit), so
// the merge window's evaluator names a build and the window's coverage can be enforced, with
// DISPATCH_MERGE_WINDOW_REPOS naming the stand-in's repository and its real reconcile, rules
// observation, evaluator, receipts and API; the conflict worker, built from
// packages/envoy/cmd/merge-window the same way, which fetches the stand-in's git origin
// (MERGE_WINDOW_ORIGIN); and the rig's NATS and pinned Envoy listener. What stands in is GitHub
// (orderGitHub, merge_order_github_live_test.go), whose merge queue takes a pull request only on a
// success of the merge-window check of the App its rules bind.
//
// Every run first holds the rig to what every case stands on (theWindowIsEnforced): the stand-in's
// rules make the window's coverage of its repository enforced, so Dispatch takes a merge_after
// write, and a check run reaches the stand-in for an approved pull request, which then enters the
// queue and lands. Each case MERGE_ORDER_CASES selects (selectedMergeOrderCases) then runs as one
// subtest and one checkpoint, `== order-<case>` and `ok order-<case>` or
// `FAIL order-<case>: <the first step that failed>`, its steps each `== <case>.<step>` and
// `ok <case>.<step> (<s>s)` or `FAIL <case>.<step> at <assertion> (<s>s)`. The script reads the
// checkpoints back (-merge-order-verdict) and prints `checkpoint order-<case> pass` for each case
// that passed.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	// mergeOrderCasesEnv is the pattern of the cases a run makes (selectedMergeOrderCases).
	mergeOrderCasesEnv = "MERGE_ORDER_CASES"
	// mergeOrderScript is the driver's entry script, which a rig missing an input names.
	mergeOrderScript = "scripts/e2e/merge-order.sh"
	// mergeOrderWait bounds a wait on Dispatch's merge window: the reconcile reads GitHub at least
	// every five minutes, and the evaluator judges each pass the reconcile's writes wake.
	mergeOrderWait = 7 * time.Minute
	// mergeOrderPoll is how often a wait reads Dispatch or the stand-in again.
	mergeOrderPoll = 2 * time.Second
	// mergeOrderPerson is the account the run's requests to Dispatch name, through the identity
	// header the scratch server trusts.
	mergeOrderPerson = "merge-order"
)

// mergeOrderPlanOnly is -merge-order-plan: the driver prints the plan of the cases
// MERGE_ORDER_CASES selects and runs none, so the script reads the plan from the driver itself.
var mergeOrderPlanOnly = flag.Bool("merge-order-plan", false, "print the plan of the merge-order cases MERGE_ORDER_CASES selects, and run none of them")

// mergeOrderVerdictOf is -merge-order-verdict: the driver reads the output of a run, the file it
// names, holds its checkpoints to the cases MERGE_ORDER_CASES selects, prints
// `checkpoint order-<case> pass` for each that passed, and fails naming each that did not.
var mergeOrderVerdictOf = flag.String("merge-order-verdict", "", "read a merge-order run's output from this file, print the checkpoint of each case that passed, and fail for each selected case that did not")

// mergeOrderLiveCases is each case the driver runs, by name. TestExplicitOrderCasesCoverEveryCheckCase
// (merge_order_cases_test.go) reads its keys from this file's source and holds them to the cases
// the checks name.
var mergeOrderLiveCases = map[string]func(*mergeOrderLive){
	"merge-order":        (*mergeOrderLive).mergeOrder,
	"merge-completion":   (*mergeOrderLive).mergeCompletion,
	"remove-order":       (*mergeOrderLive).removeOrder,
	"read-gap":           (*mergeOrderLive).readGap,
	"architect-order":    (*mergeOrderLive).architectOrder,
	"fold-order":         (*mergeOrderLive).foldOrder,
	"merger-waits":       (*mergeOrderLive).mergerWaits,
	"three-pr-cycle":     (*mergeOrderLive).threePRCycle,
	"two-pr-cycle":       (*mergeOrderLive).twoPRCycle,
	"chain":              (*mergeOrderLive).chain,
	"unread-predecessor": (*mergeOrderLive).unreadPredecessor,
	"late-order":         (*mergeOrderLive).lateOrder,
	"board-kept":         (*mergeOrderLive).boardKept,
	"shared-head-order":  (*mergeOrderLive).sharedHeadOrder,
	"different-orders":   (*mergeOrderLive).differentOrders,
	"shared-head-unread": (*mergeOrderLive).sharedHeadUnread,
	"stack-run-order":    (*mergeOrderLive).stackRunOrder,
	"inside-run":         (*mergeOrderLive).insideRun,
	"unsatisfiable-head": (*mergeOrderLive).unsatisfiableHead,
	"queued-alias":       (*mergeOrderLive).queuedAlias,
}

// mergeOrderLive is one run: the rig, the GitHub stand-in, the conflict worker, the commit the
// builds are stamped with, the steps of the case that runs now, and, on a run with a model case,
// what its sessions run on (startModelRig).
type mergeOrderLive struct {
	*rig
	github *orderGitHub
	worker *orderWorker
	head   string
	// pulls is the number of the last pull request the run opened.
	pulls int
	// failed is the first step of the running case that failed, as its FAIL line names it.
	failed string

	// sessionsMu guards sessions: each claim whose launch runs a real Oh My Pi session on the
	// model gateway, read at each launch. Every other claim of a run with a model case launches a
	// placeholder that runs no agent.
	sessionsMu sync.Mutex
	sessions   map[claim.Token]bool
	// basePrompts is the directory holding the files of each commit architect-order's control
	// runs on, one directory a commit (MERGE_ORDER_BASE_PROMPTS, architectControls), and baseArm
	// the commit whose prompts, legion-architect skill and dispatch CLI the next boot gives the
	// sessions, "" for this checkout's (startModelRig's beforePanes).
	basePrompts, baseArm string
}

// TestMergeOrderLive runs the cases MERGE_ORDER_CASES selects on the rig, after the step every run
// makes first (theWindowIsEnforced). With -merge-order-plan it prints the plan of the cases, and,
// where architect-order is among them, `plan base <commit>` for each commit its control runs on
// (architectControls), whose prompt files and skill the script extracts and whose dispatch CLI it
// bundles; with -merge-order-verdict it prints the verdict of a run's output; either starts
// nothing.
func TestMergeOrderLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does
	// (fixtureenv.Live, which startRig calls first).
	selected, err := selectedMergeOrderCases(os.Getenv(mergeOrderCasesEnv))
	switch {
	case *mergeOrderPlanOnly:
		if err != nil {
			fmt.Printf("plan refused: %v\n", err)
			return
		}
		for _, c := range selected {
			model := "standin"
			if c.model {
				model = "gateway"
			}
			fmt.Printf("plan case %s %s %d\n", c.name, model, c.minutes)
		}
		if slices.ContainsFunc(selected, func(c mergeOrderCase) bool { return c.name == "architect-order" }) {
			for _, control := range architectControls {
				fmt.Printf("plan base %s\n", control.commit)
			}
		}
		return
	case *mergeOrderVerdictOf != "":
		if err != nil {
			t.Fatal(err)
		}
		mergeOrderVerdictRead(t, selected, *mergeOrderVerdictOf)
		return
	case err != nil:
		t.Fatal(err)
	}
	m := startMergeOrderLive(t, selected)
	m.rig.step("the-window-is-enforced", m.theWindowIsEnforced)
	for _, c := range selected {
		m.runCase(c)
	}
	m.note("the stand-in answered no route for: %v", m.github.unservedRequests())
}

// mergeOrderVerdictRead is -merge-order-verdict: the checkpoints of the run whose output file
// holds, each selected case that passed printed `checkpoint order-<case> pass`, and each that did
// not failing the test, named.
func mergeOrderVerdictRead(t *testing.T, selected []mergeOrderCase, file string) {
	t.Helper()
	output, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read the run's output: %v", err)
	}
	passed, failed := mergeOrderVerdict(selected, mergeOrderCheckpoints(output))
	for _, name := range passed {
		fmt.Printf("checkpoint order-%s pass\n", name)
	}
	for _, line := range failed {
		t.Errorf("%s", line)
	}
}

// startMergeOrderLive builds Dispatch and the conflict worker from this checkout with its commit
// stamped, starts the GitHub stand-in and the worker, and starts the rig with its scratch Dispatch
// on them: its App reads the stand-in, its merge window runs for the stand-in's repository, and
// its evaluator asks the worker. It makes Dispatch's project, on the stand-in's repository, with
// the daemon's own project key, points the daemon at that Dispatch, and boots the daemon.
func startMergeOrderLive(t *testing.T, selected []mergeOrderCase) *mergeOrderLive {
	t.Helper()
	root := proofCheckoutRoot(t)
	head := strings.TrimSpace(fixturegit.Isolated(t, t.TempDir()).Run(root, fixturegit.CompiledGit(t), "rev-parse", "HEAD"))
	if !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(head) {
		t.Fatalf("the checkout %s stands at %q, which is no commit: the builds are stamped with it, and %s runs from a clone", root, head, mergeOrderScript)
	}
	evidence := t.TempDir()
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		evidence = filepath.Dir(daemonLog)
	}
	builds := t.TempDir()
	dispatchBinary := buildMergeOrderCommand(t, root, builds, "./cmd/dispatch", head)
	workerBinary := buildMergeOrderCommand(t, root, builds, "./cmd/merge-window", head)
	github := newOrderGitHub(t, map[string]string{
		"README.md":         "# widgets\n",
		"src/widgets.go":    "package widgets\n\n// Count is how many widgets there are.\nconst Count = 1\n",
		"src/gadgets.go":    "package widgets\n\n// Gadgets is how many gadgets there are.\nconst Gadgets = 1\n",
		"src/sprockets.go":  "package widgets\n\n// Sprockets is how many sprockets there are.\nconst Sprockets = 1\n",
		"docs/order.md":     "The order of the widgets.\n",
		"docs/contents.txt": "widgets\n",
	})
	worker := startOrderWorker(t, workerBinary, github.originURL(), evidence)
	model := rigModelEither
	if slices.ContainsFunc(selected, func(c mergeOrderCase) bool { return c.model }) {
		model = rigModelGateway
	}
	r := startRig(t, rigOptions{script: mergeOrderScript, model: model, dispatch: true, githubAPI: github.url, scratch: scratchDispatchOptions{
		binary: dispatchBinary, github: github.url, log: evidenceFile(t, filepath.Join(evidence, "dispatch.log")),
		env: []string{"DISPATCH_MERGE_WINDOW_REPOS=" + orderRepo, "DISPATCH_MERGE_WINDOW_WORKER_URL=" + worker.url},
	}})
	m := &mergeOrderLive{rig: r, github: github, worker: worker, head: head}
	m.note("Dispatch and the conflict worker built from %s at %s, each stamped with it (buildversion.commit)", root, head)
	m.note("the conflict worker at %s fetches %s; Dispatch's merge window runs for %s against the stand-in at %s", worker.url, github.originURL(), orderRepo, github.url)
	if model == rigModelGateway {
		m.startModelRig(selected)
	}
	ctx := context.Background()
	// The listener's CI record bucket, made as the listener's own store makes it (envoy's
	// cistore.Open: file storage, one replica, a week's TTL): the pinned listener the rig runs takes
	// no GitHub webhook and so opens no CI store, and the stand-in writes each head's record there as
	// the listener's webhook route would (orderGitHub.settle), which Dispatch's window reconcile reads.
	ci, err := r.nats.js.CreateOrUpdateKeyValue(ctx, jetstream.KeyValueConfig{
		Bucket: orderCIBucket, Replicas: 1, Storage: jetstream.FileStorage, TTL: 7 * 24 * time.Hour,
	})
	if err != nil {
		t.Fatalf("make the listener's CI record bucket %s on the rig's NATS: %v", orderCIBucket, err)
	}
	github.ci = ci
	github.publish = func(subject, eventID, payload string) error {
		envelope, err := json.Marshal(map[string]any{
			"event_id": eventID, "source": "github", "source_event_id": eventID, "topic": subject, "dedupe_key": eventID,
			"issued_at": time.Now().UnixMilli(), "payload_summary": subject, "payload": payload, "trace_id": eventID,
		})
		if err != nil {
			return err
		}
		publishCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err = r.nats.js.Publish(publishCtx, subject, envelope)
		return err
	}
	m.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": r.cfg.Project, "name": "Merge order"}, http.StatusCreated, nil)
	m.person(http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/default-repository", map[string]any{"repo": orderRepo}, http.StatusOK, nil)
	r.cfg.DispatchURL = r.scratch.base
	writeProofFile(t, r.cfg.DispatchTokenFile, r.scratch.token+"\n")
	r.boot()
	m.note("Dispatch project %s on %s; the daemon reads that Dispatch (%s)", r.cfg.Project, orderRepo, r.scratch.base)
	return m
}

// buildMergeOrderCommand builds command of root's envoy module into dir, stamped with head as its
// commit (buildversion.commit), as the image build stamps it, and answers the binary.
func buildMergeOrderCommand(t *testing.T, root, dir, command, head string) string {
	t.Helper()
	binary := filepath.Join(dir, path.Base(command))
	started := time.Now()
	build := exec.Command("go", "build", "-ldflags", "-X github.com/sjawhar/envoy/internal/buildversion.commit="+head, "-o", binary, command)
	build.Dir = filepath.Join(root, "packages", "envoy")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build %s in %s: %v\n%s", command, build.Dir, err, out)
	}
	t.Logf("built %s with buildversion.commit=%s in %s", command, head, time.Since(started).Round(time.Second))
	return binary
}

// runCase runs c as one subtest of the run and one checkpoint, between `== order-<case>` and
// `ok order-<case>`, or `FAIL order-<case>: <the first step that failed>`. A case the driver has no
// entry for fails at once, naming itself.
func (m *mergeOrderLive) runCase(c mergeOrderCase) {
	fmt.Printf("== order-%s\n", c.name)
	run, built := mergeOrderLiveCases[c.name]
	parent := m.t
	m.failed = ""
	passed := parent.Run(c.name, func(t *testing.T) {
		m.t = t
		m.rt.t, m.d.t, m.nats.t = t, t, t
		defer func() {
			m.t = parent
			m.rt.t, m.d.t, m.nats.t = parent, parent, parent
		}()
		if !built {
			m.failed = "the driver has no case " + c.name
			t.Fatalf("%s: mergeOrderLiveCases holds no entry for it", m.failed)
		}
		run(m)
	})
	switch {
	case passed:
		fmt.Printf("ok order-%s\n", c.name)
	case m.failed != "":
		fmt.Printf("FAIL order-%s: %s\n", c.name, m.failed)
	default:
		fmt.Printf("FAIL order-%s: none of its steps (the case itself)\n", c.name)
	}
}

// step runs one step of the running case as the rig runs a step (rig.step), named
// `<case>.<name>`, and keeps the first that failed for the case's FAIL line.
func (m *mergeOrderLive) step(name string, body func()) {
	full := strings.TrimPrefix(m.t.Name(), "TestMergeOrderLive/") + "." + name
	before := m.t.Failed()
	m.rig.step(full, body)
	if !before && m.t.Failed() && m.failed == "" {
		at := m.failedAt
		if at == "" {
			at = "none of its named assertions"
		}
		m.failed = full + " at " + at
	}
}

// ---- the step every run makes first --------------------------------------------------------------

// theWindowIsEnforced holds the rig to what every case stands on. A pull request of an issue,
// approved at its head with its CI passed, gets the merge-window check run Dispatch posts to the
// stand-in, a success. The stand-in's rules, which require merge-window bound to the stand-in App,
// make Dispatch's rules observation of the repository enforced (GET /api/v1/merge-window/rules):
// the trunk the window read, merge-window required, bound to the App the evaluator posts as, the
// evaluator's build this checkout's commit. So Dispatch takes a merge_after write, and the order
// reads back. The pull request then enters the stand-in's queue, which takes it on that success,
// and lands once the window passes its merge group; and the order is cleared, so no case starts
// with one.
func (m *mergeOrderLive) theWindowIsEnforced() {
	key := m.issue("the widgets count themselves")
	pull := m.open(key, "the widgets count themselves", map[string]string{"src/widgets.go": "package widgets\n\n// Count is how many widgets there are.\nconst Count = 2\n"})
	m.github.settle(pull.number)
	m.github.approve(pull.number)
	m.note("opened #%d of %s at %s, its CI passed and approved at its head", pull.number, key, pull.head[:8])
	run := m.awaitRun(pull.head, "the merge-window run Dispatch posts at #"+strconv.Itoa(pull.number)+"'s head, a success", func(run orderCheckRun) bool {
		return run.conclusion == "success"
	})
	m.note("Dispatch posted merge-window run %d at %s: %s, %q", run.id, pull.head[:8], run.conclusion, run.title)

	var rules mergeOrderRules
	testwait.WithinPolling(m.t, mergeOrderWait, mergeOrderPoll, "GET /api/v1/merge-window/rules to answer "+orderRepo+" enforced", func() bool {
		rules = m.rules()
		return rules.Coverage.Enforced
	})
	o := rules.Observation
	if o == nil || o.Trunk != "refs/heads/main" || !o.RequiredCheck || o.IntegrationID != orderAppID || o.WriterAppID != orderAppID || o.WriterRevision != m.head {
		m.fails("rules-observation", "the rules observation of %s is %+v, want refs/heads/main with merge-window required, bound to App %d, written by App %d at %s", orderRepo, o, orderAppID, orderAppID, m.head)
	}
	m.note("GET /api/v1/merge-window/rules: %s on %s enforced; merge-window required, bound to App %d, written by App %d at %s, read %s",
		rules.Repo, rules.WindowTrunk, o.IntegrationID, o.WriterAppID, o.WriterRevision, clockAt(*o.ObservedAt))

	predecessor := m.issue("the predecessor")
	dependent := m.issue("the dependent")
	if status, body := m.dispatch(http.MethodPatch, "/api/v1/issues/"+dependent, map[string]any{"merge_after": []string{predecessor}}); status != http.StatusOK {
		m.fails("merge-after-write", "PATCH %s merge_after [%s] = %d %s, want 200 on a window that enforces merge order", dependent, predecessor, status, body)
	}
	if got := m.mergeAfter(dependent); !slices.Equal(got, []string{predecessor}) {
		m.fails("merge-after-write", "%s's merge_after reads %v after the write, want [%s]", dependent, got, predecessor)
	}
	m.note("Dispatch took merge_after [%s] on %s, and it reads back", predecessor, dependent)
	if status, body := m.dispatch(http.MethodPatch, "/api/v1/issues/"+dependent, map[string]any{"merge_after": []string{}}); status != http.StatusOK {
		m.fails("merge-after-cleared", "PATCH %s merge_after [] = %d %s, want 200", dependent, status, body)
	}

	if err := m.github.enqueue(pull.number); err != nil {
		m.fails("enqueue", "the stand-in's queue refused #%d on the window's success: %v", pull.number, err)
	}
	queued := m.github.pullOf(pull.number)
	m.note("#%d entered the queue, its merge group %s", pull.number, queued.group[:8])
	m.awaitLanded(pull.number)
	m.note("#%d landed: main is %s, after the window passed its merge group", pull.number, m.github.pullOf(pull.number).merge[:8])
}

// ---- the run's reads and writes ------------------------------------------------------------------

// issue creates an issue of the run's project titled title in Dispatch, and answers its key.
func (m *mergeOrderLive) issue(title string) string {
	m.t.Helper()
	var created struct {
		Key string `json:"key"`
	}
	m.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": m.cfg.Project, "title": title}, http.StatusCreated, &created)
	if created.Key == "" {
		m.fails("issue", "Dispatch made no key for %q", title)
	}
	return created.Key
}

// open opens the run's next pull request, of issue, on the stand-in, from the daemon's branch of
// the issue (legion/<issue>).
func (m *mergeOrderLive) open(issue, title string, files map[string]string) orderPull {
	m.t.Helper()
	return m.openOn(issue, "legion/"+issue, title, files)
}

// openOn is open from branch, which names issue's key.
func (m *mergeOrderLive) openOn(issue, branch, title string, files map[string]string) orderPull {
	m.t.Helper()
	return m.openWith(orderOpening{issue: issue, branch: branch, title: title, files: files})
}

// openWith opens the run's next pull request on the stand-in as o says: over another commit, into
// another base, or at a head another pull request is at already.
func (m *mergeOrderLive) openWith(o orderOpening) orderPull {
	m.t.Helper()
	m.pulls++
	return *m.github.open(m.pulls, o)
}

// awaitRun waits for the newest merge-window run Dispatch posted at head to be one hold holds for,
// and answers it; the wait's failure names what it waited for and the run it last read.
func (m *mergeOrderLive) awaitRun(head, what string, hold func(orderCheckRun) bool) orderCheckRun {
	m.t.Helper()
	var last orderCheckRun
	var found bool
	if !testwait.Holds(mergeOrderWait, mergeOrderPoll, func() bool {
		last, found = m.github.latestRun(head)
		return found && hold(last)
	}) {
		m.fails("check-run", "no %s within %s: the newest run there is %+v (found %v)", what, mergeOrderWait, last, found)
	}
	return last
}

// awaitLanded waits for the stand-in to merge number.
func (m *mergeOrderLive) awaitLanded(number int) {
	m.t.Helper()
	if !testwait.Holds(mergeOrderWait, mergeOrderPoll, func() bool { return m.github.pullOf(number).merged }) {
		pull := m.github.pullOf(number)
		run, _ := m.github.latestRun(pull.group)
		m.fails("landed", "#%d did not land within %s: queued %v, its merge group %s, the newest window run there %+v", number, mergeOrderWait, pull.queued, pull.group, run)
	}
}

// mergeOrderRules is the stand-in repository's entry of GET /api/v1/merge-window/rules.
type mergeOrderRules struct {
	Repo        string `json:"repo"`
	WindowTrunk string `json:"window_trunk"`
	Observation *struct {
		Trunk          string     `json:"trunk"`
		Known          bool       `json:"known"`
		Unread         string     `json:"unread"`
		RequiredCheck  bool       `json:"required_check"`
		IntegrationID  int64      `json:"integration_id"`
		ObservedAt     *time.Time `json:"observed_at"`
		WriterAppID    int64      `json:"writer_app_id"`
		WriterRevision string     `json:"writer_revision"`
		WriterSeenAt   *time.Time `json:"writer_seen_at"`
	} `json:"observation"`
	Coverage struct {
		Enforced bool   `json:"enforced"`
		Reason   string `json:"reason"`
	} `json:"coverage"`
}

// rules is the stand-in repository's entry of GET /api/v1/merge-window/rules now.
func (m *mergeOrderLive) rules() mergeOrderRules {
	m.t.Helper()
	var answer struct {
		Repositories []mergeOrderRules `json:"repositories"`
	}
	m.person(http.MethodGet, "/api/v1/merge-window/rules", nil, http.StatusOK, &answer)
	for _, repository := range answer.Repositories {
		if repository.Repo == orderRepo {
			return repository
		}
	}
	m.fails("rules", "GET /api/v1/merge-window/rules names no %s: %+v", orderRepo, answer.Repositories)
	return mergeOrderRules{}
}

// mergeAfter is issue's merge_after as Dispatch reads it now.
func (m *mergeOrderLive) mergeAfter(issue string) []string {
	m.t.Helper()
	var read struct {
		MergeAfter []string `json:"merge_after"`
	}
	m.person(http.MethodGet, "/api/v1/issues/"+issue, nil, http.StatusOK, &read)
	return read.MergeAfter
}

// person sends one request to Dispatch as the run's person, requires want, and decodes the answer
// into into when it is not nil.
func (m *mergeOrderLive) person(method, route string, body any, want int, into any) {
	m.t.Helper()
	status, answer := m.dispatch(method, route, body)
	if status != want {
		m.fails("dispatch", "%s %s = %d %s, want %d", method, route, status, answer, want)
	}
	if into != nil {
		if err := json.Unmarshal(answer, into); err != nil {
			m.fails("dispatch", "decode %s %s: %v: %s", method, route, err, answer)
		}
	}
}

// dispatch sends body to Dispatch as JSON, as the run's person, and answers the status and the
// body.
func (m *mergeOrderLive) dispatch(method, route string, body any) (int, []byte) {
	m.t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			m.t.Fatal(err)
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, m.scratch.base+route, reader)
	if err != nil {
		m.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", mergeOrderPerson)
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(request)
	if err != nil {
		m.fails("dispatch", "%s %s: %v", method, route, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		m.fails("dispatch", "read %s %s: %v", method, route, err)
	}
	return response.StatusCode, answer
}

// ---- the conflict worker -------------------------------------------------------------------------

// orderWorker is the conflict worker the run starts: where it serves, and its process.
type orderWorker struct {
	url string
	cmd *exec.Cmd
}

// startOrderWorker starts the conflict worker binary on a loopback port, fetching from origin into a
// git directory of the run's own, its log in logDir's worker.log, the run's mark in its environment
// so the teardown names it, and answers once GET /livez answers 200. The test's cleanup ends its
// process group.
func startOrderWorker(t *testing.T, binary, origin, logDir string) *orderWorker {
	t.Helper()
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("take a port for the conflict worker: %v", err)
	}
	address := probe.Addr().String()
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	log := evidenceFile(t, filepath.Join(logDir, "worker.log"))
	cmd := exec.Command(binary)
	git := filepath.Dir(fixturegit.CompiledGit(t))
	cmd.Env = []string{"PATH=" + git + string(os.PathListSeparator) + os.Getenv("PATH"), "HOME=" + t.TempDir(),
		"MERGE_WINDOW_LISTEN=" + address, "MERGE_WINDOW_GIT_DIR=" + t.TempDir(), "MERGE_WINDOW_ORIGIN=" + origin, "MERGE_WINDOW_PARALLEL=2"}
	if run := os.Getenv(rigRunEnv); run != "" {
		cmd.Env = append(cmd.Env, rigRunEnv+"="+run)
	}
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the conflict worker: %v", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			<-exited
		}
	})
	w := &orderWorker{url: "http://" + address, cmd: cmd}
	if !testwait.Holds(30*time.Second, 100*time.Millisecond, func() bool {
		select {
		case <-exited:
			return false
		default:
		}
		response, err := pollClient.Get(w.url + "/livez")
		if err != nil {
			return false
		}
		response.Body.Close()
		return response.StatusCode == http.StatusOK
	}) {
		t.Fatalf("the conflict worker at %s did not answer /livez within 30s; see %s", w.url, log.Name())
	}
	return w
}
