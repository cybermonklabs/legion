//go:build e2e

// The GitHub the merge order's live proof stands on (orderGitHub): one repository, acme/widgets,
// whose merge queue takes a pull request only on the merge-window check of the App its rules bind,
// as GitHub's queue takes an entry only on its required checks. Dispatch's App reads and writes it
// as it reads and writes GitHub: the App itself (GET /app), its installation and its token mint;
// the window reconcile's reads (the merge queue, the search of approved pull requests, the direct
// read of numbered ones, the branch's rules with merge-window required and bound to the stand-in
// App's id), in the shapes of packages/envoy/internal/dispatch/mergewindow/mergewindowtest's fake
// and of the captured fixtures under packages/envoy/internal/dispatch/delivery/testdata; the check
// runs the evaluator posts and reads back; and a git origin of real commits the conflict worker
// fetches from (MERGE_WINDOW_ORIGIN, file://). Every fact reaches Dispatch and the daemon only as
// production's do: an Envoy envelope on the rig's NATS (notifications.github.…), in the fields
// the listener's normalizer gives each GitHub event, and, for a head's CI, the listener's CI
// record in its bucket (envoy_ci_state) beside the settlement it publishes.
//
// Its queue (enqueue) refuses a pull request that is not approved at its head, or whose newest
// merge-window run of the bound App at that head is not a success, in GitHub's words for it; it
// takes any other, makes the merge group's commit on main, sends the merge_group envelope, and
// once the window posts its success on that commit, moves main there and sends the push and the
// close of the pull request, merged, unless the driver holds that land (holdLand) until it
// releases it (releaseLand). It can stop answering reads for a set time (silence), the read gap of
// the read-gap case. The driver opens pull requests over main, over another commit (a stack's
// upper layer over the layer below), or at a head another pull request is at already (open); makes
// layers a GitHub stack (stack), which the reconcile reads and the pr envelopes carry; pushes a
// pull request's branch on (push), retargets one (retarget) and closes one (close).
//
// A session of a case with a model turn reaches the same repository through the real gh, as
// GitHub Enterprise at a loopback host over TLS (startPane, servePane): its REST reads under
// /api/v3 are the reads Dispatch makes, and its GraphQL (paneGraphQL) answers the pull request
// and merge queue reads the merger's prompt makes, and takes enqueuePullRequest and
// dequeuePullRequest on a pull request's node id, enqueuing through the same queue (enqueue), so a
// failed merge-window run refuses the session's enqueue in GitHub's words. For a pull request the
// driver names (relayWindow), each merge-window run Dispatch posts at its head is reported back as
// a settlement of the head's checks, as GitHub's check_run events reach the listener and it
// settles the head again, so the daemon tells the issue's roles of the window's verdict.
package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	// orderOwner, orderName and orderRepo are the stand-in's one repository.
	orderOwner = "acme"
	orderName  = "widgets"
	orderRepo  = orderOwner + "/" + orderName
	// orderRepoID is the repository's id, which a scoped token mint names it by.
	orderRepoID = 41
	// orderAppID and orderAppSlug are the App Dispatch posts the check as (GET /app), and the App
	// the branch's rules bind merge-window to; orderInstallationID is its one installation.
	orderAppID          = 7889
	orderAppSlug        = "dispatch-merge-order"
	orderInstallationID = 88
	// orderCheck is the window's check, orderCI the repository's other required check.
	orderCheck = "merge-window"
	orderCI    = "ci-ok"
	// orderReviewer is the account with write access whose approvals the queue and the window
	// count.
	orderReviewer = stepRecordsPerson
	// orderCIBucket is the listener's CI record bucket (envoy's bus.CIStateBucket), which Dispatch's
	// window reconcile reads each approved head's checks from.
	orderCIBucket = "envoy_ci_state"
)

// orderGitHub is the stand-in: its server, its git origin, and the state of its one repository.
type orderGitHub struct {
	t   *testing.T
	url string
	// origin is the server root the worker fetches from (orderRepo's bare repository is
	// origin/acme/widgets.git); work is a working repository the stand-in inits and commits in,
	// with that bare repository as its origin remote.
	origin, work string
	git          fixturegit.Runner
	// publish puts one envelope on the rig's NATS, and ci is the listener's bucket that settle
	// writes a head's CI record into; startMergeOrderLive sets both once the rig's NATS runs.
	publish func(subject, eventID, payload string) error
	ci      jetstream.KeyValue

	mu    sync.Mutex
	main  string
	pulls map[int]*orderPull
	runs  []*orderCheckRun
	// nextRun numbers each check run Dispatch posts; events numbers each envelope.
	nextRun int64
	events  int
	// silentUntil is the end of a read gap (silence), refusedReads the reads it refused.
	silentUntil  time.Time
	refusedReads int
	// unserved is each request no route answered, by method and path.
	unserved []string
	// ciRuns is the ci-ok run settle reported at each head.
	ciRuns map[string]int64

	// pane is the server a session's gh reaches (startPane), and paneCert the file holding its
	// certificate, which that gh trusts.
	pane     *httptest.Server
	paneCert string
	// relayed is each pull request whose merge-window runs are settled back (relayWindow), and
	// relays counts the settlements sent at each head.
	relayed map[int]bool
	relays  map[string]int
	// paneCalls is each request a session's gh sent, and mutations each queue mutation among them.
	paneCalls []string
	mutations []orderMutation
}

// orderMutation is one queue mutation a session's gh sent: enqueue or dequeue of number, when it
// came, and GitHub's refusal of it ("" where it was taken).
type orderMutation struct {
	kind    string
	number  int
	at      time.Time
	refusal string
}

// orderPull is one pull request as GitHub holds it. stack is the GitHub stack it is a layer of (0
// for none), on main, at stackPosition (1 for the bottom layer) of stackSize layers. holdLand keeps
// the queue from landing its merge group once the window passes the group, and groupPassed says
// the window passed it meanwhile (holdLand, releaseLand).
type orderPull struct {
	number                   int
	title, branch, base      string
	head                     string
	reviews                  []orderReview
	queued                   bool
	group                    string
	merged, closed           bool
	merge                    string
	openedAt, mergedAt       time.Time
	stack                    int
	stackPosition, stackSize int
	holdLand, groupPassed    bool
}

// orderReview is one review of a pull request: who gave it, at which commit, its state, id and time.
type orderReview struct {
	id               int64
	reviewer, commit string
	state            string
	writeAccess      bool
	submittedAt      time.Time
}

// orderCheckRun is one check run Dispatch posted, with every patch of its output applied.
type orderCheckRun struct {
	id                               int64
	head, conclusion, title, summary string
	completedAt, postedAt            time.Time
	patches                          int
}

// newOrderGitHub starts the stand-in with main at one commit holding files, in an origin under
// the test's temporary directory.
func newOrderGitHub(t *testing.T, files map[string]string) *orderGitHub {
	t.Helper()
	home := t.TempDir()
	g := &orderGitHub{t: t, origin: t.TempDir(), work: filepath.Join(t.TempDir(), "work"),
		git:   fixturegit.Isolated(t, home),
		pulls: map[int]*orderPull{}, nextRun: 3000,
		ciRuns: map[string]int64{}, relayed: map[int]bool{}, relays: map[string]int{}}
	bare := g.repositoryPath()
	git := fixturegit.CompiledGit(t)
	g.git.Run(g.origin, append([]string{git}, fixturegit.InitBare(bare, "main")[1:]...)...)
	g.git.Run(bare, git, "config", "uploadpack.allowFilter", "true")
	g.git.Run(bare, git, "config", "uploadpack.allowAnySHA1InWant", "true")
	g.git.Run(filepath.Dir(g.work), append([]string{git}, fixturegit.InitWorkTree(g.work, "main")[1:]...)...)
	g.git.Run(g.work, git, "remote", "add", "origin", bare)
	g.main = g.commitOn("", "the widgets", files)
	g.pushRef(g.main, "refs/heads/main")
	g.url = githubtest.Server(t, githubtest.Spec{Handle: g.serve})
	t.Logf("github stand-in for %s at %s, its origin %s, main at %s", orderRepo, g.url, g.originURL(), g.main)
	return g
}

// originURL is MERGE_WINDOW_ORIGIN: the server the worker fetches orderRepo from.
func (g *orderGitHub) originURL() string { return "file://" + g.origin }

// repositoryPath is orderRepo's bare repository under the origin.
func (g *orderGitHub) repositoryPath() string {
	return filepath.Join(g.origin, orderOwner, orderName+".git")
}

// ---- git -----------------------------------------------------------------------------------------

// gitTry runs git in the work clone and answers its trimmed output and error; it fails nothing,
// since the queue calls it from the goroutine that lands a merge group.
func (g *orderGitHub) gitTry(args ...string) (string, error) {
	out, err := g.git.Try(g.work, append([]string{fixturegit.CompiledGit(g.t)}, args...)...)
	return strings.TrimSpace(out), err
}

// gitRun is gitTry for the driver's own goroutine, failing the test on an error.
func (g *orderGitHub) gitRun(args ...string) string {
	g.t.Helper()
	out, err := g.gitTry(args...)
	if err != nil {
		g.t.Fatalf("git %s in the stand-in's clone: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// commitOn makes a commit of files over parent ("" for the first commit) and answers its SHA; the
// commit is in the work clone alone until a push names it.
func (g *orderGitHub) commitOn(parent, message string, files map[string]string) string {
	g.t.Helper()
	if parent == "" {
		g.gitRun("checkout", "--quiet", "--orphan", "orphan-"+strconv.Itoa(len(files)))
		g.gitRun("rm", "-r", "-q", "--cached", "--ignore-unmatch", ".")
	} else {
		g.gitRun("checkout", "--quiet", "--detach", parent)
	}
	names := slices.Sorted(maps.Keys(files))
	for _, name := range names {
		path := filepath.Join(g.work, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			g.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(files[name]), 0o600); err != nil {
			g.t.Fatal(err)
		}
	}
	g.gitRun(append([]string{"add", "--"}, names...)...)
	g.gitRun("commit", "--quiet", "--allow-empty", "-m", message)
	return g.gitRun("rev-parse", "HEAD")
}

// pushRef points ref of the origin at sha.
func (g *orderGitHub) pushRef(sha, ref string) {
	g.t.Helper()
	g.gitRun("push", "--quiet", "--force", "origin", sha+":"+ref)
}

// mergeGroupCommit is the commit GitHub's queue makes for a pull request at head entering at
// base: a merge of head into base, or an error where the two conflict.
func (g *orderGitHub) mergeGroupCommit(base, head string, number int) (string, error) {
	if out, err := g.gitTry("checkout", "--quiet", "--detach", base); err != nil {
		return "", fmt.Errorf("check out %s: %v: %s", base, err, out)
	}
	if out, err := g.gitTry("merge", "--quiet", "--no-ff", "--no-edit", "-m", fmt.Sprintf("Merge pull request #%d", number), head); err != nil {
		_, _ = g.gitTry("merge", "--abort")
		return "", fmt.Errorf("merge %s into %s: %v: %s", head, base, err, out)
	}
	sha, err := g.gitTry("rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if out, err := g.gitTry("push", "--quiet", "--force", "origin", sha+":"+queuedGroupRef(number, head)); err != nil {
		return "", fmt.Errorf("push the merge group %s: %v: %s", sha, err, out)
	}
	return sha, nil
}

// ---- the driver's acts ---------------------------------------------------------------------------

// orderOpening is a pull request the driver opens from branch, titled title, into base
// (main where ""), its head either head, a commit the origin holds already, as a second pull
// request at one head is opened, or else a commit of files over parent (main's head where ""), as
// a stack's upper layer is made over the layer below it.
type orderOpening struct {
	branch, title, base, parent, head string
	files                             map[string]string
}

// open opens pull request number as o says, and sends the push of its branch and GitHub's opened.
// Dispatch attributes it by the issue key its branch names (legion/<issue>, the daemon's own branch
// of the issue, or any other that holds the key).
func (g *orderGitHub) open(number int, o orderOpening) *orderPull {
	g.t.Helper()
	g.mu.Lock()
	parent := cmp.Or(o.parent, g.main)
	g.mu.Unlock()
	head := o.head
	if head == "" {
		head = g.commitOn(parent, o.title, o.files)
	}
	g.pushRef(head, "refs/heads/"+o.branch)
	now := time.Now().UTC()
	pull := &orderPull{number: number, title: o.title, branch: o.branch, base: cmp.Or(o.base, "main"), head: head, openedAt: now}
	g.mu.Lock()
	g.pulls[number] = pull
	g.mu.Unlock()
	g.send(g.pushPayload(o.branch, parent, head), "push.branch."+o.branch)
	g.send(g.pullPayload(pull, "opened"), fmt.Sprintf("pr.%d", number))
	return pull
}

// push moves number's head to a commit of files over parent, and sends the push of its branch and
// GitHub's synchronize, as an implementer's push of the branch: each review stays at the commit it
// was given on. It answers the new head.
func (g *orderGitHub) push(number int, parent, message string, files map[string]string) string {
	g.t.Helper()
	head := g.commitOn(parent, message, files)
	branch := g.pullOf(number).branch
	g.pushRef(head, "refs/heads/"+branch)
	g.mu.Lock()
	pull := g.pull(number)
	before := pull.head
	pull.head = head
	synchronized := g.pullPayload(pull, "synchronize")
	g.mu.Unlock()
	g.send(g.pushPayload(branch, before, head), "push.branch."+branch)
	g.send(synchronized, fmt.Sprintf("pr.%d", number))
	return head
}

// stack makes layers, bottom first, the layers of GitHub stack number on main, each based on the
// branch of the one below it (the bottom on main), as GitHub shows a stack once its layers are
// opened on one another, and sends each layer's edit, which carries the stack as the listener
// relays it (stack_number, stack_base_ref, stack_position, stack_size). The reconcile reads the
// same stack on each layer (stack{number baseRefName}).
func (g *orderGitHub) stack(number int, layers ...int) {
	g.t.Helper()
	g.mu.Lock()
	edits := make([]map[string]string, len(layers))
	for k, n := range layers {
		pull := g.pull(n)
		pull.stack, pull.stackPosition, pull.stackSize = number, k+1, len(layers)
		edits[k] = g.pullPayload(pull, "edited")
	}
	g.mu.Unlock()
	for k, n := range layers {
		g.send(edits[k], fmt.Sprintf("pr.%d", n))
	}
}

// retarget bases number on base and takes it out of its stack, as GitHub retargets the next layer
// of a stack onto the trunk once the layer below it merged, and sends its edit.
func (g *orderGitHub) retarget(number int, base string) {
	g.t.Helper()
	g.mu.Lock()
	pull := g.pull(number)
	pull.base, pull.stack, pull.stackPosition, pull.stackSize = base, 0, 0, 0
	edited := g.pullPayload(pull, "edited")
	g.mu.Unlock()
	g.send(edited, fmt.Sprintf("pr.%d", number))
}

// close closes number unmerged and sends GitHub's closed; a pull request merged, closed or queued
// already is left as it is.
func (g *orderGitHub) close(number int) {
	g.t.Helper()
	g.mu.Lock()
	pull := g.pull(number)
	if pull.merged || pull.closed || pull.queued {
		g.mu.Unlock()
		return
	}
	pull.closed = true
	closed := g.pullPayload(pull, "closed")
	g.mu.Unlock()
	g.send(closed, fmt.Sprintf("pr.%d", number))
}

// holdLand keeps the queue from landing number's merge group when the window passes it, until
// releaseLand: the pull request stays queued, as a group GitHub has not yet merged, so a case can
// judge a queued pull request for as long as it needs.
func (g *orderGitHub) holdLand(number int) {
	g.t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pull(number).holdLand = true
}

// releaseLand ends holdLand: a merge group the window passed meanwhile lands now, and one it has
// not passed lands once it does.
func (g *orderGitHub) releaseLand(number int) {
	g.t.Helper()
	g.mu.Lock()
	pull := g.pull(number)
	pull.holdLand = false
	passed := pull.groupPassed
	g.mu.Unlock()
	if passed {
		g.land(number)
	}
}

// groupPassedOf is whether the window passed number's merge group while holdLand kept it.
func (g *orderGitHub) groupPassedOf(number int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pulls[number] != nil && g.pulls[number].groupPassed
}

// mainHead is main's head now.
func (g *orderGitHub) mainHead() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.main
}

// approve is orderReviewer's approval of number at its head: GitHub holds it first, as the
// reviewer's latest opinion with write access, then sends the review's event.
func (g *orderGitHub) approve(number int) {
	g.t.Helper()
	g.mu.Lock()
	pull := g.pull(number)
	g.events++
	review := orderReview{id: int64(1000 + g.events), reviewer: orderReviewer, commit: pull.head, state: "APPROVED", writeAccess: true,
		submittedAt: time.Now().UTC()}
	pull.reviews = append(slices.DeleteFunc(pull.reviews, func(r orderReview) bool { return r.reviewer == orderReviewer }), review)
	payload := map[string]string{
		"kind": "review", "action": "submitted", "repo": orderRepo, "number": strconv.Itoa(number), "state": "approved",
		"author": orderReviewer, "review_id": strconv.FormatInt(review.id, 10), "submitted_at": review.submittedAt.Format(time.RFC3339),
		"commit_id": review.commit, "head_sha": pull.head, "body": "Approved.", "body_truncated": "false",
	}
	g.mu.Unlock()
	g.send(payload, fmt.Sprintf("pr.%d.review", number))
}

// settle is CI's pass of number at its head: ci-ok succeeded. The listener's CI record of the head
// goes into its bucket, as its webhook route writes it, and its settlement onto the bus.
func (g *orderGitHub) settle(number int) {
	g.t.Helper()
	g.mu.Lock()
	pull := g.pull(number)
	head := pull.head
	g.events++
	run := int64(900000 + g.events)
	g.ciRuns[head] = run
	g.mu.Unlock()
	now := time.Now().UTC()
	record := map[string]any{
		"owner": orderOwner, "repo": orderName, "number": strconv.Itoa(number), "sha": head,
		"checks": map[string]any{orderCI: map[string]any{"name": orderCI, "check_run_id": run, "url": fmt.Sprintf("https://github.com/%s/runs/%d", orderRepo, run),
			"status": "completed", "conclusion": "success", "observed_at": now.Format(time.RFC3339Nano)}},
		"suites": map[string]any{}, "last_event_at": now.UnixMilli(), "generation": 1, "emitted_count": 1, "settled_emitted": true,
		"webhook": true, "webhook_at": now.UnixMilli(),
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		g.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	key := fmt.Sprintf("%s.%s.pr%d.%s", orderOwner, orderName, number, head)
	if _, err := g.ci.Put(ctx, key, encoded); err != nil {
		g.t.Fatalf("write the CI record of #%d at %s into %s: %v", number, head, orderCIBucket, err)
	}
	g.send(checksSettlement(number, head, 1, run, []orderSettledRun{{orderCI, run, "success"}}), fmt.Sprintf("pr.%d.checks", number))
}

// orderSettledRun is one check run a settlement of a head's checks names: its name, id and
// conclusion.
type orderSettledRun struct {
	name       string
	id         int64
	conclusion string
}

// checksSettlement is the listener's settlement of number's checks at head, its generation-th of
// that head, named for the run snapshot names: each of runs by its conclusion, passed or failed.
func checksSettlement(number int, head string, generation int, snapshot int64, runs []orderSettledRun) map[string]any {
	group := func(names ...string) map[string]any {
		return map[string]any{"count": len(names), "checks": append([]string{}, names...)}
	}
	listed := make([]any, 0, len(runs))
	var passed, failed []string
	for _, run := range runs {
		listed = append(listed, map[string]any{"name": run.name, "id": run.id, "conclusion": run.conclusion})
		if run.conclusion == "success" {
			passed = append(passed, run.name)
		} else {
			failed = append(failed, run.name)
		}
	}
	return map[string]any{
		"kind": "checks", "repo": orderRepo, "number": strconv.Itoa(number), "sha": head, "check_runs": listed,
		"generation": generation, "snapshot": fmt.Sprintf("snapshot-%s-%d", head[:8], snapshot), "settled_at": time.Now().UTC().UnixMilli(),
		"passed": group(passed...), "failed": group(failed...), "cancelled": group(), "running": group(), "queued": group(), "skipped": group(),
		"failing_checks": append([]string{}, failed...),
	}
}

// enqueue is enqueuePullRequest of number, as GitHub's queue takes it: refused with GitHub's words
// where the pull request is not approved at its head by a writer or its newest merge-window run of
// the bound App at that head is not a success, and otherwise queued, its merge group made on main
// and announced (merge_group), to land once the window posts its success on that group.
func (g *orderGitHub) enqueue(number int) error {
	g.t.Helper()
	g.mu.Lock()
	pull := g.pull(number)
	switch {
	case pull.merged:
		g.mu.Unlock()
		return errors.New("Pull request is already merged")
	case pull.queued:
		g.mu.Unlock()
		return errors.New("Pull request is already queued to merge")
	}
	var missing []string
	if !slices.ContainsFunc(pull.reviews, func(r orderReview) bool { return r.writeAccess && r.state == "APPROVED" && r.commit == pull.head }) {
		missing = append(missing, "At least 1 approving review is required by reviewers with write access.")
	}
	switch run, found := g.latestRunLocked(pull.head); {
	case !found:
		missing = append(missing, fmt.Sprintf("Required status check %q is expected.", orderCheck))
	case run.conclusion != "success":
		missing = append(missing, fmt.Sprintf("Required status check %q has failed.", orderCheck))
	}
	if len(missing) > 0 {
		g.mu.Unlock()
		return errors.New("Pull request is not mergeable: " + strings.Join(missing, " "))
	}
	base, head := g.main, pull.head
	g.mu.Unlock()
	group, err := g.mergeGroupCommit(base, head, number)
	if err != nil {
		return fmt.Errorf("the merge group of #%d: %w", number, err)
	}
	g.mu.Lock()
	pull.queued, pull.group = true, group
	enqueued := g.pullPayload(pull, "enqueued")
	g.mu.Unlock()
	g.send(enqueued, fmt.Sprintf("pr.%d", number))
	g.send(map[string]string{"kind": "merge_group", "action": "checks_requested", "repo": orderRepo, "head_sha": group,
		"head_ref": queuedGroupRef(number, head), "base_sha": base, "base_ref": "refs/heads/main"}, "merge_group")
	return nil
}

// land merges number's merge group once the window posted its success on it: main moves to the
// group's commit, and GitHub sends the push of main and the close of the pull request, merged.
func (g *orderGitHub) land(number int) {
	g.mu.Lock()
	pull := g.pulls[number]
	if pull == nil || !pull.queued || pull.merged {
		g.mu.Unlock()
		return
	}
	before, group := g.main, pull.group
	g.mu.Unlock()
	if out, err := g.gitTry("push", "--quiet", "--force", "origin", group+":refs/heads/main"); err != nil {
		g.t.Errorf("land #%d: push main to %s: %v: %s", number, group, err, out)
		return
	}
	g.mu.Lock()
	g.main = group
	pull.queued, pull.merged, pull.closed, pull.merge, pull.mergedAt = false, true, true, group, time.Now().UTC()
	closed := g.pullPayload(pull, "closed")
	g.mu.Unlock()
	if err := g.sendErr(g.pushPayload("main", before, group), "push.branch.main"); err != nil {
		g.t.Errorf("land #%d: %v", number, err)
	}
	if err := g.sendErr(closed, fmt.Sprintf("pr.%d", number)); err != nil {
		g.t.Errorf("land #%d: %v", number, err)
	}
}

// silence makes GitHub answer none of the reconcile's reads (its GraphQL queries and its REST reads
// of rules and pull requests) for d, as GitHub answers a read it cannot serve: each is refused at
// once with a 502, so no reader waits on it. The App, its token mint and the check runs, read and
// written, stay answered, as the writes of the window's give-way need them.
func (g *orderGitHub) silence(d time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.silentUntil = time.Now().Add(d)
}

// silent reports whether a read gap runs now, and counts the read it refuses.
func (g *orderGitHub) silent() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if time.Now().Before(g.silentUntil) {
		g.refusedReads++
		return true
	}
	return false
}

// refusedReadCount is how many reads the read gaps refused.
func (g *orderGitHub) refusedReadCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.refusedReads
}

// pullOf is a copy of number as GitHub holds it now.
func (g *orderGitHub) pullOf(number int) orderPull {
	g.t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	return *g.pull(number)
}

// latestRun is the newest merge-window run Dispatch posted at head, with its patches applied, and
// whether there is one.
func (g *orderGitHub) latestRun(head string) (orderCheckRun, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.latestRunLocked(head)
}

// latestRunLocked is latestRun; its caller holds g.mu. GitHub's queue reads the newest run by its
// completion, and two of one second by their ids.
func (g *orderGitHub) latestRunLocked(head string) (orderCheckRun, bool) {
	var latest *orderCheckRun
	for _, run := range g.runs {
		if run.head != head {
			continue
		}
		if latest == nil || run.completedAt.After(latest.completedAt) || run.completedAt.Equal(latest.completedAt) && run.id > latest.id {
			latest = run
		}
	}
	if latest == nil {
		return orderCheckRun{}, false
	}
	return *latest, true
}

// runsAt is every merge-window run Dispatch posted at head, oldest first.
func (g *orderGitHub) runsAt(head string) []orderCheckRun {
	g.mu.Lock()
	defer g.mu.Unlock()
	var runs []orderCheckRun
	for _, run := range g.runs {
		if run.head == head {
			runs = append(runs, *run)
		}
	}
	return runs
}

// unservedRequests is each request no route answered, in order.
func (g *orderGitHub) unservedRequests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.unserved)
}

// pull is number; its caller holds g.mu. A number the stand-in does not hold fails the test.
func (g *orderGitHub) pull(number int) *orderPull {
	pull, held := g.pulls[number]
	if !held {
		g.t.Fatalf("the stand-in holds no pull request #%d", number)
	}
	return pull
}

// ---- the envelopes -------------------------------------------------------------------------------

// pullPayload is GitHub's pull_request event of pull with action, as the listener's normalizer
// relays it, with its stack where it is a layer of one. Its caller holds g.mu, or holds the pull
// request alone.
func (g *orderGitHub) pullPayload(pull *orderPull, action string) map[string]string {
	state := "open"
	if pull.closed {
		state = "closed"
	}
	payload := map[string]string{
		"kind": "pr", "action": action, "repo": orderRepo, "number": strconv.Itoa(pull.number), "title": pull.title,
		"author": "legion-implementer[bot]", "url": fmt.Sprintf("https://github.com/%s/pull/%d", orderRepo, pull.number),
		"head_sha": pull.head, "head_ref": pull.branch, "head_repo": orderRepo, "base_ref": pull.base, "state": state,
		"draft": "false", "stack_read": "true", "merged": strconv.FormatBool(pull.merged), "merge_commit_sha": pull.merge,
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	}
	if pull.merged {
		payload["merged_at"], payload["merged_by"] = pull.mergedAt.Format(time.RFC3339), "github-merge-queue[bot]"
	}
	if pull.stack > 0 {
		payload["stack_number"], payload["stack_base_ref"] = strconv.Itoa(pull.stack), "main"
		payload["stack_position"], payload["stack_size"] = strconv.Itoa(pull.stackPosition), strconv.Itoa(pull.stackSize)
	}
	return payload
}

// pushPayload is GitHub's push of branch from before to after, as the listener relays it.
func (g *orderGitHub) pushPayload(branch, before, after string) map[string]string {
	return map[string]string{
		"kind": "push", "repo": orderRepo, "ref": "refs/heads/" + branch, "before": before, "after": after,
		"forced": "false", "pusher": "legion-implementer[bot]", "sender": "legion-implementer[bot]", "commit_count": "1",
		"changed_paths": "src/widgets.go", "changed_paths_truncated": "false", "head_subject": "the widgets",
	}
}

// send publishes payload on notifications.github.acme.widgets.<tail>, failing the test where the
// bus refuses it.
func (g *orderGitHub) send(payload any, tail string) {
	g.t.Helper()
	if err := g.sendErr(payload, tail); err != nil {
		g.t.Fatal(err)
	}
}

// sendErr is send answering the error, for the goroutine that lands a merge group.
func (g *orderGitHub) sendErr(payload any, tail string) error {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	g.mu.Lock()
	g.events++
	id := fmt.Sprintf("merge-order-%d-%d", time.Now().UnixNano(), g.events)
	g.mu.Unlock()
	subject := "notifications.github." + orderOwner + "." + orderName + "." + tail
	if g.publish == nil {
		return fmt.Errorf("publish %s: the stand-in has no bus yet", subject)
	}
	if err := g.publish(subject, id, string(encoded)); err != nil {
		return fmt.Errorf("publish %s: %w", subject, err)
	}
	return nil
}

// ---- what GitHub answers -------------------------------------------------------------------------

// serve is the stand-in's switch.
func (g *orderGitHub) serve(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	repoPath := "/repos/" + orderRepo
	read := r.Method == http.MethodPost && path == "/graphql" ||
		r.Method == http.MethodGet && (strings.HasPrefix(path, repoPath+"/rules/") || strings.HasPrefix(path, repoPath+"/pulls"))
	if read && g.silent() {
		g.write(w, http.StatusBadGateway, map[string]any{"message": "Server Error"})
		return
	}
	switch {
	case r.Method == http.MethodGet && path == "/app":
		g.write(w, http.StatusOK, map[string]any{"id": orderAppID, "slug": orderAppSlug, "name": "Dispatch merge order"})
	case r.Method == http.MethodGet && path == "/app/installations":
		g.write(w, http.StatusOK, []any{orderInstallation()})
	case r.Method == http.MethodGet && (path == "/app/installations/"+strconv.Itoa(orderInstallationID) || path == repoPath+"/installation"):
		g.write(w, http.StatusOK, orderInstallation())
	case r.Method == http.MethodPost && path == "/app/installations/"+strconv.Itoa(orderInstallationID)+"/access_tokens":
		g.mint(w, r)
	case r.Method == http.MethodGet && path == "/installation/repositories":
		g.write(w, http.StatusOK, map[string]any{"total_count": 1, "repositories": []any{orderRepository()}})
	case r.Method == http.MethodGet && strings.EqualFold(path, repoPath):
		g.write(w, http.StatusOK, orderRepository())
	case r.Method == http.MethodGet && strings.HasPrefix(path, repoPath+"/rules/branches/"):
		g.rules(w, strings.TrimPrefix(path, repoPath+"/rules/branches/"))
	case r.Method == http.MethodPost && path == "/graphql":
		g.graphQL(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(path, repoPath+"/commits/") && strings.HasSuffix(path, "/check-runs"):
		g.listRuns(w, r, strings.TrimSuffix(strings.TrimPrefix(path, repoPath+"/commits/"), "/check-runs"))
	case r.Method == http.MethodPost && path == repoPath+"/check-runs":
		g.createRun(w, r)
	case r.Method == http.MethodPatch && strings.HasPrefix(path, repoPath+"/check-runs/"):
		g.patchRun(w, r, strings.TrimPrefix(path, repoPath+"/check-runs/"))
	case r.Method == http.MethodGet && path == repoPath+"/pulls":
		g.listPulls(w, r)
	case r.Method == http.MethodGet && strings.HasPrefix(path, repoPath+"/pulls/"):
		g.pullRoute(w, strings.TrimPrefix(path, repoPath+"/pulls/"))
	default:
		g.mu.Lock()
		g.unserved = append(g.unserved, r.Method+" "+r.URL.RequestURI())
		g.mu.Unlock()
		g.write(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	}
}

// orderInstallation is the App's one installation, on acme, with what it may do there: read what
// Dispatch reads, and write check runs.
func orderInstallation() map[string]any {
	return map[string]any{"id": orderInstallationID, "app_id": orderAppID, "app_slug": orderAppSlug, "account": map[string]any{"login": orderOwner},
		"repository_selection": "selected", "permissions": orderPermissions()}
}

// orderPermissions is the installation's grant.
func orderPermissions() map[string]string {
	return map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read", "checks": "write", "statuses": "read", "actions": "read"}
}

// orderRepository is the repository as GitHub answers it, with the merge settings the merger reads.
func orderRepository() map[string]any {
	return map[string]any{"id": orderRepoID, "node_id": "R_kgDOmergeorder", "full_name": orderRepo, "name": orderName,
		"owner": map[string]any{"login": orderOwner}, "default_branch": "main", "private": false,
		"allow_merge_commit": true, "allow_squash_merge": true, "squash_merge_commit_title": "PR_TITLE", "squash_merge_commit_message": "PR_BODY"}
}

// mint answers a token mint: a token of the installation, scoped to the repository with the one
// permission asked where the mint names the repository, as GitHub mints the window's scoped
// tokens, and refused for a permission the installation does not grant.
func (g *orderGitHub) mint(w http.ResponseWriter, r *http.Request) {
	var grant struct {
		RepositoryIDs []int64           `json:"repository_ids"`
		Permissions   map[string]string `json:"permissions"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&grant); err != nil {
			g.write(w, http.StatusUnprocessableEntity, map[string]any{"message": "Invalid request."})
			return
		}
	}
	allowed := orderPermissions()
	permissions := grant.Permissions
	if len(permissions) == 0 {
		permissions = allowed
	}
	for name, access := range permissions {
		if most := allowed[name]; most != access && !(most == "write" && access == "read") {
			g.write(w, http.StatusUnprocessableEntity, map[string]any{"message": "The permissions requested are not granted to this installation."})
			return
		}
	}
	token, scope := "ghs_merge_order_installation", []any(nil)
	if len(grant.RepositoryIDs) > 0 {
		if len(grant.RepositoryIDs) != 1 || grant.RepositoryIDs[0] != orderRepoID {
			g.write(w, http.StatusUnprocessableEntity, map[string]any{"message": "There is at least one repository that does not exist or is not accessible to the parent installation."})
			return
		}
		names := make([]string, 0, len(permissions))
		for name, access := range permissions {
			names = append(names, name+"-"+access)
		}
		slices.Sort(names)
		token, scope = "ghs_merge_order_"+strings.Join(names, "_"), []any{map[string]any{"id": orderRepoID, "full_name": orderRepo}}
	}
	answer := map[string]any{"token": token, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "permissions": permissions,
		"repository_selection": "selected"}
	if scope != nil {
		answer["repositories"] = scope
	}
	g.write(w, http.StatusCreated, answer)
}

// rules answers the read of a branch's rules: on main, ci-ok bound to GitHub Actions and
// merge-window bound to the stand-in App, and the merge queue, in the shape of the captured
// fixture window_rules_bound.json; no rule on any other branch.
func (g *orderGitHub) rules(w http.ResponseWriter, branch string) {
	if branch != "main" {
		g.write(w, http.StatusOK, []any{})
		return
	}
	source := map[string]any{"ruleset_source_type": "Repository", "ruleset_source": orderRepo, "ruleset_id": 7889001}
	rule := func(kind string, parameters map[string]any) map[string]any {
		entry := map[string]any{"type": kind}
		maps.Copy(entry, source)
		if parameters != nil {
			entry["parameters"] = parameters
		}
		return entry
	}
	g.write(w, http.StatusOK, []any{
		rule("deletion", nil),
		rule("non_fast_forward", nil),
		rule("required_status_checks", map[string]any{"strict_required_status_checks_policy": false, "do_not_enforce_on_create": false,
			"required_status_checks": []any{
				map[string]any{"context": orderCI, "integration_id": queuedActionsApp},
				map[string]any{"context": orderCheck, "integration_id": orderAppID},
			}}),
		rule("merge_queue", map[string]any{"merge_method": "MERGE", "max_entries_to_build": 5, "min_entries_to_merge": 1, "max_entries_to_merge": 1,
			"min_entries_to_merge_wait_minutes": 0, "grouping_strategy": "ALLGREEN", "check_response_timeout_minutes": 60}),
	})
}

// graphQL answers the window reconcile's queries: the merge queue, the search of approved open
// pull requests, a further page of one pull request's reviews, and the direct read of numbered
// ones. A read of reviews that asks for the writers' alone (writersOnly:true) is answered those
// alone, as GitHub counts no approval of an account that cannot write.
func (g *orderGitHub) graphQL(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		g.write(w, http.StatusBadRequest, map[string]any{"message": "Problems parsing JSON"})
		return
	}
	writersOnly := strings.Contains(body.Query, "writersOnly:true")
	g.mu.Lock()
	defer g.mu.Unlock()
	data := map[string]any{"rateLimit": map[string]any{"cost": 1, "remaining": 4999}}
	var errs []any
	switch {
	case strings.Contains(body.Query, "mergeQueue"):
		entries := []any{}
		for _, pull := range g.sortedLocked() {
			if pull.queued {
				entries = append(entries, map[string]any{"headCommit": map[string]any{"oid": pull.group},
					"pullRequest": map[string]any{"number": pull.number, "headRefOid": pull.head}})
			}
		}
		data["repository"] = map[string]any{"nameWithOwner": orderRepo, "defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": g.main}},
			"mergeQueue": map[string]any{"entries": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": entries}}}
	case strings.Contains(body.Query, "search("):
		nodes := []any{}
		for _, pull := range g.sortedLocked() {
			if !pull.closed && slices.ContainsFunc(pull.reviews, func(v orderReview) bool { return v.writeAccess && v.state == "APPROVED" }) {
				nodes = append(nodes, pull.node(writersOnly))
			}
		}
		data["search"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes}
	case strings.Contains(body.Query, "pullRequest(number:$number)"):
		data["repository"] = map[string]any{"pullRequest": map[string]any{"latestOpinionatedReviews": map[string]any{
			"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}}}
	case strings.Contains(body.Query, "baseRefOid"):
		// The daemon decodes repository as a map of pulls, so no repository metadata belongs here.
		repository := map[string]any{}
		for _, match := range orderDaemonPull.FindAllStringSubmatch(body.Query, -1) {
			alias := match[1]
			number, _ := strconv.Atoi(match[2])
			if pull, found := g.pulls[number]; found {
				repository[alias] = g.daemonNode(pull)
				continue
			}
			repository[alias] = nil
			errs = append(errs, map[string]any{"type": "NOT_FOUND", "message": fmt.Sprintf("Could not resolve to a PullRequest with the number of %d.", number),
				"path": []any{"repository", alias}})
		}
		data["repository"] = repository
	default:
		repository := map[string]any{"nameWithOwner": orderRepo}
		for i := 0; ; i++ {
			n, ok := body.Variables[fmt.Sprintf("n%d", i)].(float64)
			if !ok {
				break
			}
			alias := fmt.Sprintf("p%d", i)
			if pull, found := g.pulls[int(n)]; found {
				repository[alias] = pull.node(writersOnly)
				continue
			}
			repository[alias] = nil
			errs = append(errs, map[string]any{"type": "NOT_FOUND", "message": fmt.Sprintf("Could not resolve to a PullRequest with the number of %d.", int(n)),
				"path": []any{"repository", alias}})
		}
		data["repository"] = repository
	}
	answer := map[string]any{"data": data}
	if errs != nil {
		answer["errors"] = errs
	}
	g.write(w, http.StatusOK, answer)
}

// node is pull as the reconcile's selection reads a pull request: with the writers' reviews alone
// where the read asks GitHub for them, and its stack, on main, where it is a layer of one.
func (pull *orderPull) node(writersOnly bool) map[string]any {
	reviews := []any{}
	for _, review := range pull.reviews {
		if writersOnly && !review.writeAccess {
			continue
		}
		reviews = append(reviews, map[string]any{"databaseId": review.id, "state": review.state, "submittedAt": review.submittedAt.Format(time.RFC3339Nano),
			"author": map[string]any{"login": review.reviewer}, "commit": map[string]any{"oid": review.commit}})
	}
	state := "OPEN"
	switch {
	case pull.merged:
		state = "MERGED"
	case pull.closed:
		state = "CLOSED"
	}
	var stack any
	if pull.stack > 0 {
		stack = map[string]any{"number": pull.stack, "baseRefName": "main"}
	}
	return map[string]any{"number": pull.number, "state": state, "headRefOid": pull.head, "headRefName": pull.branch, "baseRefName": pull.base,
		"isCrossRepository": false, "isDraft": false, "isInMergeQueue": pull.queued, "stack": stack, "title": pull.title,
		"labels":                   map[string]any{"nodes": []any{}},
		"latestOpinionatedReviews": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": reviews}}
}

// daemonNode is pull as the daemon's chunkQuery reads it (graphQLPull), including the current
// base head and the counts of the head's check runs. The stand-in completes every check it posts
// and holds no outstanding review request or commit status. Its caller holds g.mu.
func (g *orderGitHub) daemonNode(pull *orderPull) map[string]any {
	node := g.paneNode(pull, pullRequestFields)
	base := g.main
	if pull.base != "main" {
		latest := 0
		for number, other := range g.pulls {
			if other.branch == pull.base && number > latest {
				base, latest = other.head, number
			}
		}
	}
	node["baseRefOid"] = base
	node["reviewRequests"] = map[string]any{"totalCount": 0}
	checks := 0
	if _, settled := g.ciRuns[pull.head]; settled {
		checks++
	}
	if _, found := g.latestRunLocked(pull.head); found {
		checks++
	}
	var rollup any
	if checks > 0 {
		rollup = map[string]any{"contexts": map[string]any{
			"checkRunCountsByState":      []stateCount{{State: "COMPLETED", Count: checks}},
			"statusContextCountsByState": []stateCount{},
		}}
	}
	node["commits"] = map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{"oid": pull.head, "statusCheckRollup": rollup}}}}
	return node
}

// sortedLocked is every pull request in number order; its caller holds g.mu.
func (g *orderGitHub) sortedLocked() []*orderPull {
	pulls := slices.AppendSeq(make([]*orderPull, 0, len(g.pulls)), maps.Values(g.pulls))
	slices.SortFunc(pulls, func(a, b *orderPull) int { return a.number - b.number })
	return pulls
}

// listRuns answers the check runs of a commit: those Dispatch posted, of the check and App the
// query names, the newest alone under filter=latest, paged 100 to a page, each with the output it
// holds now.
func (g *orderGitHub) listRuns(w http.ResponseWriter, r *http.Request, head string) {
	query := r.URL.Query()
	name, app := query.Get("check_name"), query.Get("app_id")
	g.mu.Lock()
	defer g.mu.Unlock()
	var runs []*orderCheckRun
	if (name == "" || name == orderCheck) && (app == "" || app == strconv.Itoa(orderAppID)) {
		for _, run := range g.runs {
			if run.head == head {
				runs = append(runs, run)
			}
		}
	}
	if query.Get("filter") == "latest" && len(runs) > 0 {
		latest, _ := g.latestRunLocked(head)
		runs = []*orderCheckRun{&latest}
	}
	page, _ := strconv.Atoi(query.Get("page"))
	page = max(page, 1)
	start, end := min((page-1)*100, len(runs)), min(page*100, len(runs))
	if end < len(runs) {
		next := *r.URL
		values := next.Query()
		values.Set("page", strconv.Itoa(page+1))
		next.RawQuery = values.Encode()
		w.Header().Set("Link", fmt.Sprintf(`<%s%s>; rel="next"`, g.url, next.RequestURI()))
	}
	listed := []any{}
	for _, run := range runs[start:end] {
		listed = append(listed, map[string]any{"id": run.id, "name": orderCheck, "head_sha": run.head, "status": "completed",
			"conclusion": run.conclusion, "completed_at": run.completedAt.Format(time.RFC3339), "app": map[string]any{"id": orderAppID, "slug": orderAppSlug},
			"output": map[string]any{"title": run.title, "summary": run.summary}})
	}
	g.write(w, http.StatusOK, map[string]any{"total_count": len(runs), "check_runs": listed})
}

// createRun takes a check run Dispatch posts: it must be the window's check, completed, at a full
// commit. A success on the merge group of a queued pull request lands that pull request, or, while
// holdLand keeps it, marks the group passed, to land at releaseLand. A run at the head of a pull
// request the driver named (relayWindow) is settled back with the head's other checks
// (relaySettlement).
func (g *orderGitHub) createRun(w http.ResponseWriter, r *http.Request) {
	var run struct {
		Name, Status, Conclusion string
		HeadSHA                  string    `json:"head_sha"`
		CompletedAt              time.Time `json:"completed_at"`
		Output                   struct{ Title, Summary string }
	}
	if err := json.NewDecoder(r.Body).Decode(&run); err != nil || run.Name != orderCheck || run.Status != "completed" || len(run.HeadSHA) != 40 {
		g.write(w, http.StatusUnprocessableEntity, map[string]any{"message": fmt.Sprintf("Invalid request: %+v %v", run, err)})
		return
	}
	g.mu.Lock()
	g.nextRun++
	posted := &orderCheckRun{id: g.nextRun, head: run.HeadSHA, conclusion: run.Conclusion, title: run.Output.Title, summary: run.Output.Summary,
		completedAt: run.CompletedAt, postedAt: time.Now()}
	if posted.completedAt.IsZero() {
		posted.completedAt = posted.postedAt
	}
	g.runs = append(g.runs, posted)
	landing := 0
	var relay []int
	for _, pull := range g.pulls {
		if pull.queued && pull.group == run.HeadSHA && run.Conclusion == "success" {
			if pull.holdLand {
				pull.groupPassed = true
				continue
			}
			landing = pull.number
		}
		if g.relayed[pull.number] && pull.head == run.HeadSHA && !pull.merged && !pull.closed {
			relay = append(relay, pull.number)
		}
	}
	g.write(w, http.StatusCreated, map[string]any{"id": posted.id, "name": orderCheck, "head_sha": posted.head, "status": "completed",
		"conclusion": posted.conclusion})
	g.mu.Unlock()
	g.t.Logf("github stand-in: Dispatch posted merge-window run %d at %s: %s %q", posted.id, posted.head[:8], posted.conclusion, posted.title)
	if landing != 0 {
		go g.land(landing)
	}
	for _, number := range relay {
		g.relaySettlement(number, *posted)
	}
}

// patchRun takes a patch of a run's output.
func (g *orderGitHub) patchRun(w http.ResponseWriter, r *http.Request, id string) {
	var patch struct {
		Output struct{ Title, Summary string }
	}
	number, err := strconv.ParseInt(id, 10, 64)
	if err == nil {
		err = json.NewDecoder(r.Body).Decode(&patch)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, run := range g.runs {
		if err == nil && run.id == number {
			run.title, run.summary = patch.Output.Title, patch.Output.Summary
			run.patches++
			g.write(w, http.StatusOK, map[string]any{"id": run.id, "head_sha": run.head, "conclusion": run.conclusion})
			return
		}
	}
	g.write(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
}

// listPulls answers the open pull requests (or the state the query names), of the head branch the
// query names where it names one (`owner:branch`).
func (g *orderGitHub) listPulls(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if page := query.Get("page"); page != "" && page != "1" {
		g.write(w, http.StatusOK, []any{})
		return
	}
	state := query.Get("state")
	if state == "" {
		state = "open"
	}
	_, branch, named := strings.Cut(query.Get("head"), ":")
	g.mu.Lock()
	defer g.mu.Unlock()
	listed := []any{}
	for _, pull := range g.sortedLocked() {
		if state == "open" && pull.closed || state == "closed" && !pull.closed || named && pull.branch != branch {
			continue
		}
		listed = append(listed, pull.rest())
	}
	g.write(w, http.StatusOK, listed)
}

// pullRoute answers the REST read of one pull request, its commits and its reviews.
func (g *orderGitHub) pullRoute(w http.ResponseWriter, tail string) {
	number, rest, _ := strings.Cut(tail, "/")
	n, err := strconv.Atoi(number)
	g.mu.Lock()
	defer g.mu.Unlock()
	pull, held := g.pulls[n]
	switch {
	case err != nil || !held:
		g.write(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	case rest == "":
		g.write(w, http.StatusOK, pull.rest())
	case rest == "commits":
		at := pull.openedAt.Format(time.RFC3339)
		g.write(w, http.StatusOK, []any{map[string]any{"sha": pull.head, "commit": map[string]any{"message": pull.title,
			"author": map[string]any{"date": at}, "committer": map[string]any{"date": at}}}})
	case rest == "reviews":
		g.write(w, http.StatusOK, []any{})
	default:
		g.write(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	}
}

// rest is pull as GitHub's REST API answers it.
func (pull *orderPull) rest() map[string]any {
	answer := map[string]any{
		"number": pull.number, "title": pull.title, "body": "", "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", orderRepo, pull.number),
		"user": map[string]any{"login": "legion-implementer[bot]"}, "labels": []any{}, "draft": false,
		"state": "open", "merged": false, "merged_at": nil, "closed_at": nil, "merge_commit_sha": nil,
		"mergeable": true, "mergeable_state": "clean", "created_at": pull.openedAt.Format(time.RFC3339), "updated_at": time.Now().UTC().Format(time.RFC3339),
		"head": map[string]any{"ref": pull.branch, "sha": pull.head, "repo": map[string]any{"full_name": orderRepo}},
		"base": map[string]any{"ref": pull.base, "repo": map[string]any{"full_name": orderRepo}},
	}
	if pull.closed {
		answer["state"], answer["closed_at"], answer["mergeable_state"] = "closed", time.Now().UTC().Format(time.RFC3339), "unknown"
	}
	if pull.merged {
		merged := pull.mergedAt.Format(time.RFC3339)
		answer["merged"], answer["merged_at"], answer["closed_at"], answer["merge_commit_sha"] = true, merged, merged, pull.merge
	}
	return answer
}

// write answers value as JSON with status.
func (g *orderGitHub) write(w http.ResponseWriter, status int, value any) {
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil && !errors.Is(err, http.ErrHandlerTimeout) {
		g.t.Logf("github stand-in: write an answer: %v", err)
	}
}

// ---- what a session's gh reaches -------------------------------------------------------------------

// orderPaneToken is the token a session's gh sends the pane (GH_ENTERPRISE_TOKEN); the pane reads
// none, as no route of the stand-in does.
const orderPaneToken = "ghs_merge_order_pane"

var (
	// orderPullID matches a pull request's node id (orderPullNodeID), its number the group.
	orderPullID = regexp.MustCompile(`PR_kwDOmergeorder(\d+)`)
	// orderExpectedHead matches a head a mutation names: a variable that is a whole commit, or an
	// expectedHeadOid written into the query.
	orderExpectedHead = regexp.MustCompile(`(?:^|expectedHeadOid:\s*")([0-9a-f]{40})`)
	// orderPullNumber matches a pull request read by a number written into the query.
	orderPullNumber = regexp.MustCompile(`pullRequest\(\s*number:\s*(\d+)`)
	// orderDaemonPull matches the inline aliases and numbers of the daemon's chunkQuery.
	orderDaemonPull = regexp.MustCompile(`\b(p\d+):\s*pullRequest\(\s*number:\s*(\d+)\s*\)`)
)

// orderPullNodeID is number's node id, which enqueuePullRequest and dequeuePullRequest name it by.
func orderPullNodeID(number int) string { return "PR_kwDOmergeorder" + strconv.Itoa(number) }

// startPane starts, once, the server a session's gh reaches: the repository over TLS at GitHub
// Enterprise's paths, its certificate in a file the gh is told to trust (SSL_CERT_FILE). It answers
// the server's host, 127.0.0.1:<port>, which the gh is told as GH_HOST, and that file.
func (g *orderGitHub) startPane() (host, cert string) {
	g.t.Helper()
	g.mu.Lock()
	pane, cert := g.pane, g.paneCert
	g.mu.Unlock()
	if pane == nil {
		pane = httptest.NewTLSServer(http.HandlerFunc(g.servePane))
		g.t.Cleanup(pane.Close)
		cert = filepath.Join(g.t.TempDir(), "pane-cert.pem")
		if err := os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: pane.Certificate().Raw}), 0o600); err != nil {
			g.t.Fatalf("write the pane's certificate: %v", err)
		}
		g.mu.Lock()
		g.pane, g.paneCert = pane, cert
		g.mu.Unlock()
	}
	return strings.TrimPrefix(pane.URL, "https://"), cert
}

// servePane answers a session's gh as GitHub Enterprise answers it: GraphQL at /api/graphql
// (paneGraphQL), and every REST read under /api/v3 as the stand-in answers Dispatch (serve).
func (g *orderGitHub) servePane(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/api/graphql":
		g.paneGraphQL(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/v3/"):
		g.mu.Lock()
		g.paneCalls = append(g.paneCalls, r.Method+" "+strings.TrimPrefix(r.URL.RequestURI(), "/api/v3"))
		g.mu.Unlock()
		rest := r.Clone(r.Context())
		rest.URL.Path, rest.URL.RawPath = strings.TrimPrefix(r.URL.Path, "/api/v3"), ""
		g.serve(w, rest)
	default:
		g.mu.Lock()
		g.unserved = append(g.unserved, "the pane's "+r.Method+" "+r.URL.RequestURI())
		g.mu.Unlock()
		g.write(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	}
}

// paneGraphQL answers a session's GraphQL: enqueuePullRequest and dequeuePullRequest on a pull
// request's node id, a read of the repository (the pull request a number names, the merge queue),
// and the viewer. Any other query is answered an error and kept among the unserved requests.
func (g *orderGitHub) paneGraphQL(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		g.write(w, http.StatusBadRequest, map[string]any{"message": "Problems parsing JSON"})
		return
	}
	call := "GraphQL " + strings.Join(strings.Fields(body.Query), " ")
	if len(call) > 160 {
		call = call[:160] + "…"
	}
	g.mu.Lock()
	g.paneCalls = append(g.paneCalls, call)
	g.mu.Unlock()
	switch {
	case strings.Contains(body.Query, "enqueuePullRequest"):
		g.paneEnqueue(w, body.Query, body.Variables)
	case strings.Contains(body.Query, "dequeuePullRequest"):
		g.paneDequeue(w, body.Query, body.Variables)
	case strings.Contains(body.Query, "repository("):
		g.paneRepository(w, body.Query, body.Variables)
	case strings.Contains(body.Query, "viewer"):
		g.write(w, http.StatusOK, map[string]any{"data": map[string]any{"viewer": map[string]any{"login": "legion-implementer[bot]"}}})
	default:
		g.mu.Lock()
		g.unserved = append(g.unserved, "the pane's "+call)
		g.mu.Unlock()
		g.write(w, http.StatusOK, map[string]any{"errors": []any{map[string]any{"message": "the stand-in answers no such query"}}})
	}
}

// paneMatch is the last group of pattern's first match in a string variable of variables, in name
// order, or else in query, and "" where neither holds one.
func paneMatch(query string, variables map[string]any, pattern *regexp.Regexp) string {
	names := slices.Sorted(maps.Keys(variables))
	for _, name := range names {
		if value, ok := variables[name].(string); ok {
			if match := pattern.FindStringSubmatch(value); match != nil {
				return match[len(match)-1]
			}
		}
	}
	if match := pattern.FindStringSubmatch(query); match != nil {
		return match[len(match)-1]
	}
	return ""
}

// paneNumber is the pull request a read names: the number variable gh's own reads and the
// merger's watch send (pr_number, number), or a number written into the query; 0 for none.
func paneNumber(query string, variables map[string]any) int {
	for _, name := range []string{"pr_number", "number"} {
		switch value := variables[name].(type) {
		case float64:
			return int(value)
		case string:
			if n, err := strconv.Atoi(value); err == nil {
				return n
			}
		}
	}
	if match := orderPullNumber.FindStringSubmatch(query); match != nil {
		n, _ := strconv.Atoi(match[1])
		return n
	}
	return 0
}

// paneRefuse answers a mutation field GitHub refused, with GitHub's error shape.
func (g *orderGitHub) paneRefuse(w http.ResponseWriter, field, kind, message string) {
	g.write(w, http.StatusOK, map[string]any{"data": map[string]any{field: nil}, "errors": []any{map[string]any{
		"type": kind, "path": []any{field}, "locations": []any{map[string]any{"line": 1, "column": 1}}, "message": message}}})
}

// paneEnqueue is enqueuePullRequest of the pull request a node id names, at the head the mutation
// names where it names one: GitHub's queue (enqueue) takes it or refuses it in GitHub's words, and
// a head other than the pull request's is refused. Each is kept among the mutations.
func (g *orderGitHub) paneEnqueue(w http.ResponseWriter, query string, variables map[string]any) {
	number, _ := strconv.Atoi(paneMatch(query, variables, orderPullID))
	g.mu.Lock()
	pull, held := g.pulls[number]
	head := ""
	if held {
		head = pull.head
	}
	g.mu.Unlock()
	refusal := ""
	switch expected := paneMatch(query, variables, orderExpectedHead); {
	case !held:
		refusal = "Could not resolve to a PullRequest with the node id the mutation names."
	case expected != "" && expected != head:
		refusal = fmt.Sprintf("The pull request's head is %s, not the expected head %s.", head, expected)
	default:
		if err := g.enqueue(number); err != nil {
			refusal = err.Error()
		}
	}
	g.mu.Lock()
	g.mutations = append(g.mutations, orderMutation{kind: "enqueue", number: number, at: time.Now(), refusal: refusal})
	g.mu.Unlock()
	g.t.Logf("github stand-in: a session's enqueuePullRequest of #%d: %s", number, cmp.Or(refusal, "taken"))
	if refusal != "" {
		g.paneRefuse(w, "enqueuePullRequest", "UNPROCESSABLE", refusal)
		return
	}
	g.write(w, http.StatusOK, map[string]any{"data": map[string]any{"enqueuePullRequest": map[string]any{
		"mergeQueueEntry": map[string]any{"id": "MQE_merge_order_" + strconv.Itoa(number), "position": 1, "state": "QUEUED"}}}})
}

// paneDequeue is dequeuePullRequest of the pull request a node id names: a queued one leaves the
// queue, its merge group dropped, and GitHub sends its dequeued; any other is refused. Each is kept
// among the mutations.
func (g *orderGitHub) paneDequeue(w http.ResponseWriter, query string, variables map[string]any) {
	number, _ := strconv.Atoi(paneMatch(query, variables, orderPullID))
	g.mu.Lock()
	pull, held := g.pulls[number]
	refusal := ""
	var dequeued map[string]string
	switch {
	case !held:
		refusal = "Could not resolve to a PullRequest with the node id the mutation names."
	case !pull.queued:
		refusal = "The pull request is not in the merge queue."
	default:
		pull.queued, pull.group = false, ""
		dequeued = g.pullPayload(pull, "dequeued")
	}
	g.mutations = append(g.mutations, orderMutation{kind: "dequeue", number: number, at: time.Now(), refusal: refusal})
	g.mu.Unlock()
	g.t.Logf("github stand-in: a session's dequeuePullRequest of #%d: %s", number, cmp.Or(refusal, "taken"))
	if refusal != "" {
		g.paneRefuse(w, "dequeuePullRequest", "UNPROCESSABLE", refusal)
		return
	}
	if err := g.sendErr(dequeued, fmt.Sprintf("pr.%d", number)); err != nil {
		g.t.Errorf("dequeue #%d: %v", number, err)
	}
	g.write(w, http.StatusOK, map[string]any{"data": map[string]any{"dequeuePullRequest": map[string]any{
		"mergeQueueEntry": map[string]any{"id": "MQE_merge_order_" + strconv.Itoa(number), "position": 1, "state": "QUEUED"}}}})
}

// paneRepository answers a read of the repository: the pull request the read names (paneNumber),
// as paneNode reads it, and of the repository's own fields each the query names, the merge queue's
// entries among them.
func (g *orderGitHub) paneRepository(w http.ResponseWriter, query string, variables map[string]any) {
	number := paneNumber(query, variables)
	g.mu.Lock()
	defer g.mu.Unlock()
	entries := []any{}
	for _, pull := range g.sortedLocked() {
		if pull.queued {
			entries = append(entries, map[string]any{"position": len(entries) + 1, "state": "AWAITING_CHECKS",
				"pullRequest": map[string]any{"number": pull.number}, "headCommit": map[string]any{"oid": pull.group}})
		}
	}
	repository := map[string]any{
		"id": "R_kgDOmergeorder", "name": orderName, "nameWithOwner": orderRepo, "owner": map[string]any{"login": orderOwner},
		"defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": g.main}},
		"mergeQueue":       map[string]any{"entries": map[string]any{"totalCount": len(entries), "nodes": entries}},
	}
	maps.DeleteFunc(repository, func(field string, _ any) bool {
		return field != "id" && !strings.Contains(query, field)
	})
	answer := map[string]any{"data": map[string]any{"repository": repository}}
	if number != 0 {
		if pull, held := g.pulls[number]; held {
			repository["pullRequest"] = g.paneNode(pull, query)
		} else {
			repository["pullRequest"] = nil
			answer["errors"] = []any{map[string]any{"type": "NOT_FOUND", "path": []any{"repository", "pullRequest"},
				"message": fmt.Sprintf("Could not resolve to a PullRequest with the number of %d.", number)}}
		}
	}
	g.write(w, http.StatusOK, answer)
}

// paneNode is pull as a session's GraphQL reads it, each field the query names: its node id, its
// state, refs and head, its merge state (CLEAN once it is approved at its head and the newest
// merge-window run there is a success, BLOCKED until then), whether it is in the merge queue and
// its entry there, and its review decision. Its caller holds g.mu.
func (g *orderGitHub) paneNode(pull *orderPull, query string) map[string]any {
	state := "OPEN"
	switch {
	case pull.merged:
		state = "MERGED"
	case pull.closed:
		state = "CLOSED"
	}
	approved := slices.ContainsFunc(pull.reviews, func(r orderReview) bool { return r.writeAccess && r.state == "APPROVED" && r.commit == pull.head })
	run, found := g.latestRunLocked(pull.head)
	merge, decision := "BLOCKED", "REVIEW_REQUIRED"
	switch {
	case pull.merged || pull.closed:
		merge = "UNKNOWN"
	case approved && found && run.conclusion == "success":
		merge = "CLEAN"
	}
	if approved {
		decision = "APPROVED"
	}
	var entry, mergedAt any
	if pull.queued {
		entry = map[string]any{"state": "AWAITING_CHECKS", "position": 1, "headCommit": map[string]any{"oid": pull.group}, "baseCommit": map[string]any{"oid": g.main}}
	}
	if pull.merged {
		mergedAt = pull.mergedAt.Format(time.RFC3339)
	}
	node := map[string]any{
		"id": orderPullNodeID(pull.number), "number": pull.number, "title": pull.title,
		"url": fmt.Sprintf("https://github.com/%s/pull/%d", orderRepo, pull.number), "state": state, "closed": pull.closed,
		"merged": pull.merged, "mergedAt": mergedAt, "isDraft": false, "baseRefName": pull.base, "headRefName": pull.branch,
		"headRefOid": pull.head, "mergeStateStatus": merge, "mergeable": "MERGEABLE", "autoMergeRequest": nil,
		"isInMergeQueue": pull.queued, "mergeQueueEntry": entry, "reviewDecision": decision, "body": "",
		"author": map[string]any{"login": "legion-implementer"}, "timelineItems": map[string]any{"nodes": []any{}},
	}
	maps.DeleteFunc(node, func(field string, _ any) bool {
		return field != "id" && field != "number" && !strings.Contains(query, field)
	})
	return node
}

// relayWindow settles back each merge-window run Dispatch posts at number's head from now on
// (relaySettlement), as GitHub's check_run event of the run reaches the listener, which settles the
// head's checks again.
func (g *orderGitHub) relayWindow(number int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.relayed[number] = true
}

// relaySettlement sends the settlement of number's checks once Dispatch posted run at its head:
// ci-ok as settle reported it, and run as merge-window, each in a generation of the head's after
// settle's own.
func (g *orderGitHub) relaySettlement(number int, run orderCheckRun) {
	g.mu.Lock()
	g.relays[run.head]++
	generation := 1 + g.relays[run.head]
	ci, settled := g.ciRuns[run.head]
	g.mu.Unlock()
	runs := []orderSettledRun{{orderCheck, run.id, run.conclusion}}
	if settled {
		runs = append([]orderSettledRun{{orderCI, ci, "success"}}, runs...)
	}
	if err := g.sendErr(checksSettlement(number, run.head, generation, run.id, runs), fmt.Sprintf("pr.%d.checks", number)); err != nil {
		g.t.Errorf("settle #%d's checks after merge-window run %d: %v", number, run.id, err)
	}
}

// paneMutations is each queue mutation a session's gh sent, in order.
func (g *orderGitHub) paneMutations() []orderMutation {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.mutations)
}

// paneCallsMade is each request a session's gh sent, in order, from the first'th on.
func (g *orderGitHub) paneCallsMade(first int) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.paneCalls[min(first, len(g.paneCalls)):])
}

// The daemon's chunkQuery names inline pull request numbers under p<number> aliases, unlike the
// window reconcile's $n0 variables. Its repository decodes as a map of pull requests alone, and
// each node carries the refs, merge state, review count and head rollup the daemon reads.
func TestMergeOrderGitHubAnswersTheDaemonsChunkQuery(t *testing.T) {
	t.Parallel()
	main, head := strings.Repeat("a", 40), strings.Repeat("b", 40)
	g := &orderGitHub{t: t, main: main,
		pulls: map[int]*orderPull{
			2: {number: 2, title: "the dependent", branch: "legion/ACME-2", base: "main", head: head},
			7: {number: 7, title: "merged", branch: "legion/ACME-7", base: "main", head: main, merged: true, closed: true},
		},
		ciRuns: map[string]int64{head: 1},
		runs:   []*orderCheckRun{{id: 2, head: head, conclusion: "failure"}},
	}
	body, err := json.Marshal(map[string]any{"query": chunkQuery([]int{2, 7, 99}), "variables": map[string]any{"owner": orderOwner, "name": orderName}})
	if err != nil {
		t.Fatal(err)
	}
	answer := httptest.NewRecorder()
	g.graphQL(answer, httptest.NewRequest(http.MethodPost, "/graphql", bytes.NewReader(body)))
	var got struct {
		Data struct {
			Repository map[string]*graphQLPull `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Type string   `json:"type"`
			Path []string `json:"path"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode the stand-in's answer as the daemon does: %v\n%s", err, answer.Body.String())
	}
	open, merged := got.Data.Repository["p2"], got.Data.Repository["p7"]
	if len(got.Data.Repository) != 3 || open == nil || merged == nil || got.Data.Repository["p99"] != nil {
		t.Fatalf("the daemon's aliases were not answered: %s", answer.Body.String())
	}
	if open.Number != 2 || open.State != "OPEN" || open.HeadRefOid != head || open.HeadRefName != "legion/ACME-2" ||
		open.BaseRefName != "main" || open.BaseRefOid != main || open.Mergeable != "MERGEABLE" || open.MergeStateStatus != "BLOCKED" ||
		open.ReviewRequests == nil || open.ReviewRequests.TotalCount != 0 || open.headChecks() != record.HeadChecksConcluded {
		t.Errorf("the daemon's open pull request differs from the stand-in: %+v\n%s", open, answer.Body.String())
	}
	if len(open.Commits.Nodes) != 1 || open.Commits.Nodes[0].Commit.OID != head || open.Commits.Nodes[0].Commit.StatusCheckRollup == nil {
		t.Fatalf("the head's rollup is missing: %s", answer.Body.String())
	}
	contexts := open.Commits.Nodes[0].Commit.StatusCheckRollup.Contexts
	if contexts == nil || len(contexts.CheckRuns) != 1 || contexts.CheckRuns[0] != (stateCount{State: "COMPLETED", Count: 2}) || contexts.Statuses == nil {
		t.Errorf("the head's two completed checks and empty commit statuses were not read: %s", answer.Body.String())
	}
	if merged.State != "MERGED" || merged.MergeStateStatus != "UNKNOWN" {
		t.Errorf("the merged pull request differs from the stand-in: %+v", merged)
	}
	if len(got.Errors) != 1 || got.Errors[0].Type != "NOT_FOUND" || !slices.Equal(got.Errors[0].Path, []string{"repository", "p99"}) {
		t.Errorf("the missing pull request did not name its alias in the error: %s", answer.Body.String())
	}
}
