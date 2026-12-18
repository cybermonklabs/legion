package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// The run's bound for each wait and its poll interval; tests shorten them for a local stand-in.
var (
	handoverWait = 15 * time.Minute
	handoverPoll = 5 * time.Second
)

const (
	handoverCIPath      = ".github/workflows/ci.yaml"
	handoverHoldCommand = "sleep 120"
)

// handoverCI mirrors ci.yaml's triggers and its two required jobs: ci-ok and pr-title run on pull
// requests and on merge groups. Each merge-group job holds its check for two minutes, so an entry
// stays queued while the run acts.
const handoverCI = `name: ci
on:
  pull_request:
  merge_group:
permissions:
  contents: read
concurrency:
  group: ci-${{ github.event.pull_request.number || github.ref }}
  cancel-in-progress: ${{ github.event_name == 'pull_request' }}
jobs:
  pr-title:
    runs-on: ubuntu-24.04
    steps:
      - run: echo "pr-title on ${{ github.event_name }}"
      - if: github.event_name == 'merge_group'
        run: ` + handoverHoldCommand + `
  ci-ok:
    runs-on: ubuntu-24.04
    steps:
      - run: echo "ci-ok on ${{ github.event_name }}"
      - if: github.event_name == 'merge_group'
        run: ` + handoverHoldCommand + `
`

// handoverRunner drives the scratch repository. c holds GH_TOKEN (App 5341240) for commits, pull
// requests, check runs, queue entries and merges; rc holds GH_RULESET_TOKEN for the ruleset alone;
// ac holds GH_AGENT_TOKEN, a role's token with no checks write, for the queue entry a role makes and
// the merges another actor tries. Each client copies the guarded client, whose transport records
// every call in the record's steps.
type handoverRunner struct {
	c, rc, ac   *apiClient
	repo, order string
	r           *handoverRecord
	mu          sync.Mutex
	prefix      string
	rulesetID   int64
	// captured is the rules before the cutover, current the rules as last read back; required is
	// the required checks as last read, which awaitRequiredChecks waits for.
	captured, current []rulesetRule
	required          []requiredCheck
	groups            map[string][]int
	posted            []string // each head the bot posted merge-bot success on, once, in order
	opened            int
	ended             bool
}

func collectHandover(ctx context.Context, c *apiClient, o options, r *handoverRecord) (retErr error) {
	if strings.EqualFold(o.repo, productionRepo) {
		return fmt.Errorf("handover refuses the production repository")
	}
	rulesetToken, agentToken := os.Getenv("GH_RULESET_TOKEN"), os.Getenv("GH_AGENT_TOKEN")
	if c.githubToken == "" || rulesetToken == "" || agentToken == "" {
		return fmt.Errorf("GH_TOKEN, GH_RULESET_TOKEN and GH_AGENT_TOKEN are required for the scratch repository's writes")
	}
	r.Repo, r.Order = o.repo, o.order
	h := &handoverRunner{repo: o.repo, order: o.order, r: r, groups: map[string][]int{}}
	transport := http.DefaultTransport
	if c.http != nil && c.http.Transport != nil {
		transport = c.http.Transport
	}
	h.c = h.recording(c, c.githubToken, "app", transport)
	if err := h.c.guardScratchRepository(ctx, o.repo); err != nil {
		return err
	}
	// The other clients copy the guarded client, so neither follows a redirected write either.
	h.rc = h.recording(h.c, rulesetToken, "ruleset", transport)
	h.ac = h.recording(h.c, agentToken, "agent", transport)
	found, err := h.rc.scratchMergeQueueRuleset(ctx, o.repo, func(ruleset) result { return result{} })
	r.Ruleset = found
	if err != nil {
		return err
	}
	h.rulesetID = found.ID
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	h.prefix = "merge-bot-handover-" + hex.EncodeToString(nonce[:])
	defer func() { retErr = errors.Join(retErr, h.cleanup(ctx)) }()
	if err := h.setup(ctx); err != nil {
		return err
	}
	return h.measure(ctx)
}

// recording is a client of token on a copy of c's HTTP client whose transport records each call.
func (h *handoverRunner) recording(c *apiClient, token, label string, base http.RoundTripper) *apiClient {
	client := http.Client{}
	if c.http != nil {
		client = *c.http
	}
	client.Transport = &recordingTransport{base: base, label: label, h: h}
	return &apiClient{http: &client, github: c.github, githubToken: token}
}

// recordingTransport records every request it sends as a call step: the token's label, the method,
// the path, GitHub's status (0 for no answer), a GraphQL call's operation, and the body of any other
// write but a git data write's, whose blobs no rule reads.
type recordingTransport struct {
	base  http.RoundTripper
	label string
	h     *handoverRunner
}

func (t *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	s := handoverStep{Kind: "call", Token: t.label, Method: req.Method, Path: req.URL.Path}
	if req.URL.RawQuery != "" {
		s.Path += "?" + req.URL.RawQuery
	}
	if req.Method != http.MethodGet && req.GetBody != nil {
		if body, err := req.GetBody(); err == nil {
			b, _ := io.ReadAll(body)
			_ = body.Close()
			if strings.HasSuffix(req.URL.Path, "/graphql") {
				for _, op := range []string{"enqueuePullRequest", "dequeuePullRequest", "mergeQueue"} {
					if strings.Contains(string(b), op) {
						s.Op = op
						break
					}
				}
			} else if !strings.Contains(req.URL.Path, "/git/") && json.Valid(b) {
				s.Body = b
			}
		}
	}
	resp, err := t.base.RoundTrip(req)
	if resp != nil {
		s.Status = resp.StatusCode
	}
	t.h.step(s)
	return resp, err
}

func (h *handoverRunner) step(s handoverStep) {
	h.mu.Lock()
	defer h.mu.Unlock()
	s.At = time.Now().UTC()
	h.r.Steps = append(h.r.Steps, s)
}

// readRules reads the ruleset's rules with every parameter.
func (h *handoverRunner) readRules(ctx context.Context) ([]rulesetRule, error) {
	var raw json.RawMessage
	if err := h.rc.get(ctx, fmt.Sprintf("/repos/%s/rulesets/%d", h.repo, h.rulesetID), &raw); err != nil {
		return nil, err
	}
	var read struct {
		Rules []rulesetRule `json:"rules"`
	}
	if err := json.Unmarshal(raw, &read); err != nil || len(read.Rules) == 0 {
		return nil, fmt.Errorf("ruleset %d has no readable rules", h.rulesetID)
	}
	required, err := requiredChecks(read.Rules)
	if err != nil {
		return nil, fmt.Errorf("ruleset %d's %w", h.rulesetID, err)
	}
	h.required = required
	return read.Rules, nil
}

// write makes rules the ruleset's in one write and records the rules read back after it.
func (h *handoverRunner) write(ctx context.Context, rules []rulesetRule) error {
	if err := h.rc.send(ctx, http.MethodPut, fmt.Sprintf("/repos/%s/rulesets/%d", h.repo, h.rulesetID), map[string]any{"rules": rules}, nil); err != nil {
		return err
	}
	back, err := h.readRules(ctx)
	if err != nil {
		return err
	}
	h.current = back
	h.step(handoverStep{Kind: "ruleset", Rules: back})
	return nil
}

// setup confirms main's ci.yaml before any write: another text, or a file it cannot read, ends the
// run UNKNOWN with nothing written. It then makes the scratch ruleset require ci-ok and pr-title from
// App 15368, as legion's does before the cutover, leaving its merge_queue rule as found. Where main
// holds no ci.yaml it writes the mirror through a pull request the queue lands, reads it back, and
// notes the write in the record. It keeps every other workflow, since other drills of the repository
// run them; the check reads the mirror's own merge_group run, which a second producer cannot stand
// for. Its steps come before the measure step, and no workflow is written after it.
func (h *handoverRunner) setup(ctx context.Context) error {
	text, found, err := h.mainCI(ctx)
	if err != nil {
		return err
	}
	if found && text != handoverCI {
		return fmt.Errorf("main's %s differs from the mirror at %s; the run writes no workflow over it", handoverCIPath, firstDifference(text, handoverCI))
	}
	rules, err := h.readRules(ctx)
	if err != nil {
		return err
	}
	h.current = rules
	checks, err := requiredChecks(rules)
	if err != nil {
		return err
	}
	if !sameChecks(checks, requiredBeforeCutover) {
		next, err := withRequired(rules, requiredBeforeCutover)
		if err != nil {
			return err
		}
		if err := h.write(ctx, next); err != nil {
			return err
		}
	}
	if found {
		return nil
	}
	pr, err := h.openPull(ctx, "setup", "setup", nil, map[string]*string{handoverCIPath: new(handoverCI)})
	if err != nil {
		return err
	}
	h.r.SetupWroteCI = true
	if err := h.c.awaitRequiredChecks(ctx, h.repo, h.required, []pullRequest{{Number: pr.Number, Head: pr.Head}}); err != nil {
		return err
	}
	if err := h.enter(ctx, h.c, "app", pr); err != nil {
		return err
	}
	if err := h.until(ctx, "the setup pull request's merge", func(q []queuedEntry) (bool, error) { return h.merged(ctx, pr) }); err != nil {
		return err
	}
	if text, found, err = h.mainCI(ctx); err != nil {
		return err
	}
	if !found || text != handoverCI {
		return fmt.Errorf("main's %s does not read back as the mirror after setup wrote it", handoverCIPath)
	}
	return nil
}

// mainCI reads main's ci.yaml whole, and whether main holds one: GitHub's 404 is none.
func (h *handoverRunner) mainCI(ctx context.Context) (string, bool, error) {
	var file struct {
		SHA      string `json:"sha"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	err := h.c.get(ctx, "/repos/"+h.repo+"/contents/"+handoverCIPath+"?ref=main", &file)
	var answer *statusError
	if errors.As(err, &answer) && answer.status == http.StatusNotFound {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if file.Encoding != "base64" {
		return "", false, fmt.Errorf("GitHub sent no content for %s on main (encoding %q)", handoverCIPath, file.Encoding)
	}
	text, err := base64.StdEncoding.DecodeString(file.Content)
	if err != nil {
		return "", false, fmt.Errorf("%s on main is not valid base64", handoverCIPath)
	}
	if blob := gitBlobSHA(string(text)); blob != file.SHA {
		return "", false, fmt.Errorf("GitHub sent %s on main whose git blob hash is %s, not its sha %s", handoverCIPath, blob, file.SHA)
	}
	return string(text), true, nil
}

// firstDifference names the first line where got differs from want.
func firstDifference(got, want string) string {
	g, w := strings.Split(got, "\n"), strings.Split(want, "\n")
	line := func(lines []string, i int) string {
		if i < len(lines) {
			return fmt.Sprintf("%q", lines[i])
		}
		return "nothing"
	}
	for i := range max(len(g), len(w)) {
		if i >= len(g) || i >= len(w) || g[i] != w[i] {
			return fmt.Sprintf("line %d: it holds %s, the mirror %s", i+1, line(g, i), line(w, i))
		}
	}
	return "no line"
}

// measure is the measured run: the queue lands pull requests and empties, the cutover's one write,
// the bot's route with a landed group, a stopped group and a stack's merge-async call, the bot's
// waits and failures, the rollback's one write, and a merge group after it.
func (h *handoverRunner) measure(ctx context.Context) error {
	h.step(handoverStep{Kind: "measure"})
	if err := h.workflows(ctx); err != nil {
		return err
	}
	captured, err := h.readRules(ctx)
	if err != nil {
		return err
	}
	h.captured = captured
	h.step(handoverStep{Kind: "capture", Rules: captured})
	var queued, plain []handoverPull
	for range 2 {
		pr, err := h.note(ctx, "queued")
		if err != nil {
			return err
		}
		queued = append(queued, pr)
		if pr, err = h.note(ctx, "plain"); err != nil {
			return err
		}
		plain = append(plain, pr)
	}
	stopped, err := h.note(ctx, "stopped")
	if err != nil {
		return err
	}
	layers, err := h.openStack(ctx, 2)
	if err != nil {
		return err
	}
	after, err := h.note(ctx, "after")
	if err != nil {
		return err
	}
	var extra handoverPull
	switch h.order {
	case orderEntryLeft:
		extra, err = h.note(ctx, "left")
	case orderEarlyMerge:
		extra, err = h.note(ctx, "early")
	case orderRoleInFlight:
		extra, err = h.note(ctx, "role")
	}
	if err != nil {
		return err
	}
	var heads []pullRequest
	for _, pr := range h.r.PullRequests {
		if pr.Part != "setup" {
			heads = append(heads, pullRequest{Number: pr.Number, Head: pr.Head})
		}
	}
	if err := h.c.awaitRequiredChecks(ctx, h.repo, h.required, heads); err != nil {
		return err
	}
	// Before the cutover the queue lands pull requests, each merge group with ci-ok and pr-title.
	for _, pr := range queued {
		if err := h.enter(ctx, h.c, "app", pr); err != nil {
			return err
		}
	}
	if h.order == orderEarlyMerge {
		// The bot's merge call before the cutover's write, whether or not GitHub refuses it.
		if _, err := h.merge(ctx, h.c, extra); err != nil {
			return err
		}
	}
	// The roles' queue steps pause; the run then reads the queue until it holds no entry. In
	// role-in-flight a role's token enters a pull request once a read after the pause shows the run's
	// own merge groups built, so GitHub builds the role's group after theirs and it outlasts them, and
	// the run waits for its own entries alone, so it writes with the role's entry standing.
	h.step(handoverStep{Kind: "pause"})
	if h.order == orderRoleInFlight {
		own := func(e queuedEntry) bool {
			return slices.ContainsFunc(queued, func(p handoverPull) bool { return p.Number == e.Number })
		}
		if err := h.until(ctx, "the run's own merge groups", func(q []queuedEntry) (bool, error) {
			return !slices.ContainsFunc(q, func(e queuedEntry) bool { return e.Group == "" && own(e) }), nil
		}); err != nil {
			return err
		}
		if err := h.enter(ctx, h.ac, "agent", extra); err != nil {
			return err
		}
	}
	if err := h.until(ctx, "an empty queue", func(q []queuedEntry) (bool, error) {
		if len(q) > 0 && h.order != orderRoleInFlight {
			return false, nil
		}
		return h.merged(ctx, queued...)
	}); err != nil {
		return err
	}
	if h.order == orderEntryLeft {
		if err := h.enter(ctx, h.c, "app", extra); err != nil {
			return err
		}
		if err := h.until(ctx, "the left entry in the queue", func(q []queuedEntry) (bool, error) {
			return slices.Contains(numbers(q), extra.Number), nil
		}); err != nil {
			return err
		}
	}
	if err := h.openPulls(ctx); err != nil {
		return err
	}
	if err := h.workflows(ctx); err != nil {
		return err
	}
	last, err := h.read(ctx)
	if err != nil {
		return err
	}
	// The role's entry must stand at the write, or the fault was never planted: a pass would then
	// measure nothing.
	if h.order == orderRoleInFlight && !slices.Contains(numbers(last), extra.Number) {
		return fmt.Errorf("--role-in-flight: the role's entry #%d left the queue before the cutover's write; the plant did not land", extra.Number)
	}
	cutover, err := cutoverRules(captured)
	if err != nil {
		return err
	}
	if err := h.write(ctx, cutover); err != nil {
		return err
	}
	// The route: a group landed one pull request at a time, a group stopped after its post, and a
	// stack's one merge-async call.
	for _, pr := range plain {
		if err := h.land(ctx, pr); err != nil {
			return err
		}
	}
	if err := h.readMain(ctx); err != nil {
		return err
	}
	if err := h.postSuccess(ctx, stopped.Head); err != nil {
		return err
	}
	if err := h.readMain(ctx); err != nil {
		return err
	}
	for _, layer := range layers {
		if err := h.postSuccess(ctx, layer.Head); err != nil {
			return err
		}
	}
	call, err := h.mergeAsync(ctx, layers)
	if err != nil {
		return err
	}
	// Before the rollback's write: the pending call resolves, then each standing success fails.
	if h.order != orderEarlyRevoke {
		if err := h.resolve(ctx, call); err != nil {
			return err
		}
	}
	if err := h.revoke(ctx, stopped); err != nil {
		return err
	}
	// Another actor's token tries the stopped group's head.
	if _, err := h.merge(ctx, h.ac, stopped); err != nil {
		return err
	}
	if err := h.openPulls(ctx); err != nil {
		return err
	}
	if err := h.workflows(ctx); err != nil {
		return err
	}
	back, err := rollbackRules(captured, h.order)
	if err != nil {
		return err
	}
	if err := h.write(ctx, back); err != nil {
		return err
	}
	if h.order == orderEarlyRevoke {
		if err := h.resolve(ctx, call); err != nil {
			return err
		}
	}
	// After the rollback a merge group lands a pull request; with no queue another actor merges it.
	if hasRule(h.current, ruleMergeQueue) {
		if err := h.enter(ctx, h.c, "app", after); err != nil {
			return err
		}
		if err := h.until(ctx, "the merge after the rollback", func([]queuedEntry) (bool, error) { return h.merged(ctx, after) }); err != nil {
			return err
		}
	} else if merged, err := h.merge(ctx, h.ac, after); err != nil || !merged {
		return errors.Join(err, fmt.Errorf("#%d did not merge with no queue after the rollback", after.Number))
	}
	if err := h.workflows(ctx); err != nil {
		return err
	}
	if err := h.finish(ctx); err != nil {
		return err
	}
	h.step(handoverStep{Kind: "end"})
	h.ended = true
	return nil
}

// cleanup, on every exit, ends the measured run, removes the entries of its own it left queued from
// the tail, leaving any other's, and writes the captured rules back where GitHub holds others. It
// reads the rules afresh: a write whose read-back failed may still have changed them.
func (h *handoverRunner) cleanup(ctx context.Context) error {
	if h.current == nil {
		return nil
	}
	if !h.ended {
		h.step(handoverStep{Kind: "end"})
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	now, errs := h.readRules(ctx)
	if errs == nil && hasRule(now, ruleMergeQueue) {
		queue, err := h.c.mergeQueueEntries(ctx, h.repo)
		if err != nil {
			errs = fmt.Errorf("read queue for cleanup: %w", err)
		}
		for i := len(queue) - 1; i >= 0; i-- {
			if _, ours := h.pull(queue[i].Number); ours {
				errs = errors.Join(errs, h.dequeue(ctx, queue[i].Number))
			}
		}
	}
	if h.captured != nil && (now == nil || len(ruleChanges(h.captured, now)) > 0) {
		errs = errors.Join(errs, h.write(ctx, h.captured))
	}
	return errs
}

func (h *handoverRunner) pull(number int) (handoverPull, bool) {
	i := slices.IndexFunc(h.r.PullRequests, func(p handoverPull) bool { return p.Number == number })
	if i < 0 {
		return handoverPull{}, false
	}
	return h.r.PullRequests[i], true
}

// layerBelow is the head commit and the branch of the stack layer a pull request goes on.
type layerBelow struct{ head, branch string }

// openPull commits files (a nil content deletes the path) and opens a pull request of them: on
// main's head against main, or on the layer below against its branch.
func (h *handoverRunner) openPull(ctx context.Context, part, name string, below *layerBelow, files map[string]*string) (handoverPull, error) {
	var target, base, baseTree string
	var err error
	if below == nil {
		target = "main"
		base, baseTree, err = h.c.mainHead(ctx, h.repo)
	} else {
		target, base = below.branch, below.head
		baseTree, err = h.c.tree(ctx, h.repo, base)
	}
	if err != nil {
		return handoverPull{}, err
	}
	paths := slices.Sorted(maps.Keys(files))
	entries := make([]any, 0, len(paths))
	for _, path := range paths {
		entry := map[string]any{"path": path, "mode": "100644", "type": "blob"}
		if files[path] == nil {
			entry["sha"] = nil
		} else {
			entry["content"] = *files[path]
		}
		entries = append(entries, entry)
	}
	read, err := h.c.openScratchPull(ctx, h.repo, base, baseTree, h.prefix+"/"+name, target, "test: handover "+name, "A pull request of the merge bot's handover run.", entries)
	if err != nil {
		return handoverPull{}, err
	}
	pr := handoverPull{Number: read.Number, Part: part, Head: read.Head, NodeID: read.NodeID}
	h.r.PullRequests = append(h.r.PullRequests, pr)
	return pr, nil
}

// note opens a one-file pull request of the given part.
func (h *handoverRunner) note(ctx context.Context, part string) (handoverPull, error) {
	h.opened++
	name := fmt.Sprintf("%s-%d", part, h.opened)
	return h.openPull(ctx, part, name, nil, map[string]*string{h.prefix + "/" + name + ".txt": new(name + "\n")})
}

// openStack opens layers one-file pull requests, each on the one below it and the first on main,
// and makes them a GitHub stack.
func (h *handoverRunner) openStack(ctx context.Context, layers int) ([]handoverPull, error) {
	var stack []handoverPull
	var below *layerBelow
	for range layers {
		h.opened++
		name := fmt.Sprintf("layer-%d", h.opened)
		pr, err := h.openPull(ctx, "layer", name, below, map[string]*string{h.prefix + "/" + name + ".txt": new(name + "\n")})
		if err != nil {
			return nil, err
		}
		stack, below = append(stack, pr), &layerBelow{head: pr.Head, branch: h.prefix + "/" + name}
	}
	numbers := make([]int, len(stack))
	for i, pr := range stack {
		numbers[i] = pr.Number
	}
	if err := h.c.send(ctx, http.MethodPost, "/repos/"+h.repo+"/stacks", map[string]any{"pull_requests": numbers}, nil); err != nil {
		return nil, err
	}
	return stack, nil
}

// enter enters pr in the queue with c, whose token by names.
func (h *handoverRunner) enter(ctx context.Context, c *apiClient, by string, pr handoverPull) error {
	var answer json.RawMessage
	if err := c.graphql(ctx, `mutation($id:ID!,$head:GitObjectID!){enqueuePullRequest(input:{pullRequestId:$id,expectedHeadOid:$head}){mergeQueueEntry{id}}}`, map[string]any{"id": pr.NodeID, "head": pr.Head}, &answer); err != nil {
		return fmt.Errorf("enter #%d: %w", pr.Number, err)
	}
	h.step(handoverStep{Kind: "enter", Number: pr.Number, By: by})
	return nil
}

func (h *handoverRunner) dequeue(ctx context.Context, number int) error {
	pr, ok := h.pull(number)
	if !ok {
		return fmt.Errorf("the queue holds #%d, which the run did not open", number)
	}
	var answer json.RawMessage
	if err := h.c.graphql(ctx, `mutation($id:ID!){dequeuePullRequest(input:{pullRequestId:$id}){clientMutationId}}`, map[string]any{"id": pr.NodeID}, &answer); err != nil {
		return fmt.Errorf("remove #%d: %w", number, err)
	}
	return nil
}

// read reads and records the queue, and each merge group it shows with the entries up to it. An
// entry the run did not open, a role's, is recorded too: the pause waits for it, and no step of the
// run removes it.
func (h *handoverRunner) read(ctx context.Context) ([]queuedEntry, error) {
	queue, err := h.c.mergeQueueEntries(ctx, h.repo)
	if err != nil {
		return nil, err
	}
	for i, e := range queue {
		if _, ok := h.groups[e.Group]; e.Group != "" && !ok {
			h.groups[e.Group] = numbers(queue[:i+1])
		}
	}
	h.step(handoverStep{Kind: "queue", Queue: queue})
	return queue, nil
}

// until reads the queue every poll until done holds, within handoverWait.
func (h *handoverRunner) until(ctx context.Context, what string, done func([]queuedEntry) (bool, error)) error {
	deadline := time.Now().Add(handoverWait)
	for {
		queue, err := h.read(ctx)
		if err != nil {
			return err
		}
		if ok, err := done(queue); err != nil || ok {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s did not happen within %s", what, handoverWait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(handoverPoll):
		}
	}
}

func (h *handoverRunner) merged(ctx context.Context, prs ...handoverPull) (bool, error) {
	for _, pr := range prs {
		read, err := h.c.pullRequest(ctx, h.repo, pr.Number)
		if err != nil || read.MergedAt == nil {
			return false, err
		}
	}
	return true, nil
}

// mainWorkflows reads main's head and its workflow files, each path to its blob.
func (h *handoverRunner) mainWorkflows(ctx context.Context) (string, map[string]string, error) {
	head, tree, err := h.c.mainHead(ctx, h.repo)
	if err != nil {
		return "", nil, err
	}
	var read struct {
		Truncated bool `json:"truncated"`
		Tree      []struct {
			Path string `json:"path"`
			Type string `json:"type"`
			SHA  string `json:"sha"`
		} `json:"tree"`
	}
	if err := h.c.get(ctx, "/repos/"+h.repo+"/git/trees/"+tree+"?recursive=1", &read); err != nil {
		return "", nil, err
	}
	if read.Truncated {
		return "", nil, fmt.Errorf("main's tree is too large to read whole")
	}
	files := map[string]string{}
	for _, entry := range read.Tree {
		if entry.Type == "blob" && strings.HasPrefix(entry.Path, ".github/workflows/") {
			files[entry.Path] = entry.SHA
		}
	}
	return head, files, nil
}

func (h *handoverRunner) workflows(ctx context.Context) error {
	head, files, err := h.mainWorkflows(ctx)
	if err != nil {
		return err
	}
	h.step(handoverStep{Kind: "workflows", SHA: head, Files: files})
	return nil
}

// openPulls records the open pull requests.
func (h *handoverRunner) openPulls(ctx context.Context) error {
	open, err := pageList[struct {
		Number int `json:"number"`
	}](ctx, h.c, "/repos/"+h.repo+"/pulls?state=open", "")
	if err != nil {
		return err
	}
	s := handoverStep{Kind: "open"}
	for _, pr := range open {
		s.Open = append(s.Open, pr.Number)
	}
	h.step(s)
	return nil
}

func (h *handoverRunner) readMain(ctx context.Context) error {
	head, _, err := h.c.mainHead(ctx, h.repo)
	if err != nil {
		return err
	}
	h.step(handoverStep{Kind: "main", SHA: head})
	return nil
}

// post posts the bot's merge-bot on head from App 5341240.
func (h *handoverRunner) post(ctx context.Context, head, conclusion string) error {
	check, err := h.c.postMeasurementCheck(ctx, h.repo, head, mergeBotContext, conclusion)
	if err != nil {
		return err
	}
	if check.App.ID != queueWriterAppID {
		return fmt.Errorf("merge-bot on %s comes from App %d, not %d", head, check.App.ID, queueWriterAppID)
	}
	return nil
}

// postSuccess posts the bot's merge-bot success on head and notes the head, which revoke later fails
// unless it merged.
func (h *handoverRunner) postSuccess(ctx context.Context, head string) error {
	if err := h.post(ctx, head, "success"); err != nil {
		return err
	}
	if !slices.Contains(h.posted, head) {
		h.posted = append(h.posted, head)
	}
	return nil
}

// merge squash-merges pr with c at its head, and answers whether GitHub merged it. A refusal is
// GitHub's answer, recorded as the call's status, not an error.
func (h *handoverRunner) merge(ctx context.Context, c *apiClient, pr handoverPull) (bool, error) {
	var answer struct {
		Merged bool `json:"merged"`
	}
	err := c.send(ctx, http.MethodPut, fmt.Sprintf("/repos/%s/pulls/%d/merge", h.repo, pr.Number), map[string]string{"merge_method": "squash", "sha": pr.Head}, &answer)
	var refused *statusError
	if errors.As(err, &refused) && refused.status < 500 {
		return false, nil
	}
	return err == nil && answer.Merged, err
}

// land lands pr on the route: a read of main, merge-bot success on its head, then its squash merge
// with the head pinned.
func (h *handoverRunner) land(ctx context.Context, pr handoverPull) error {
	if err := h.readMain(ctx); err != nil {
		return err
	}
	if err := h.postSuccess(ctx, pr.Head); err != nil {
		return err
	}
	merged, err := h.merge(ctx, h.c, pr)
	if err != nil {
		return err
	}
	if !merged {
		return fmt.Errorf("GitHub refused the bot's merge of #%d", pr.Number)
	}
	return nil
}

// handoverAsyncAnswer is merge-async's answer and its result endpoint's.
type handoverAsyncAnswer struct {
	Status  string `json:"status"`
	Details struct {
		UUID string `json:"uuid"`
	} `json:"details"`
}

// mergeAsync makes the stack's one merge-async call on its top layer, squash with the top layer's
// head pinned, and records GitHub's answer.
func (h *handoverRunner) mergeAsync(ctx context.Context, stack []handoverPull) (handoverStep, error) {
	top := stack[len(stack)-1]
	var answer handoverAsyncAnswer
	if err := h.c.send(ctx, http.MethodPut, fmt.Sprintf("/repos/%s/pulls/%d/merge-async", h.repo, top.Number), map[string]string{"merge_method": "squash", "sha": top.Head}, &answer); err != nil {
		return handoverStep{}, err
	}
	if answer.Status == "" || answer.Details.UUID == "" {
		return handoverStep{}, fmt.Errorf("merge-async on #%d answered no status or request id", top.Number)
	}
	s := handoverStep{Kind: "merge-async", Number: top.Number, UUID: answer.Details.UUID, Result: answer.Status}
	for _, layer := range stack {
		s.Layers = append(s.Layers, layer.Number)
	}
	h.step(s)
	return s, nil
}

// resolve reads the call's result every poll until it reads merged or failed, within handoverWait.
func (h *handoverRunner) resolve(ctx context.Context, call handoverStep) error {
	deadline := time.Now().Add(handoverWait)
	for {
		var answer handoverAsyncAnswer
		if err := h.c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d/merge-async/%s", h.repo, call.Number, call.UUID), &answer); err != nil {
			return err
		}
		if answer.Status == "" {
			return fmt.Errorf("merge request %s of #%d has no readable status", call.UUID, call.Number)
		}
		h.step(handoverStep{Kind: "merge-async", Number: call.Number, UUID: call.UUID, Result: answer.Status, Layers: call.Layers})
		if answer.Status == "merged" || answer.Status == "failed" {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("merge request %s of #%d still reads %s after %s", call.UUID, call.Number, answer.Status, handoverWait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(handoverPoll):
		}
	}
}

// revoke posts merge-bot failure on each head where the bot posted success and whose pull request
// did not merge, as the bot reads each; keep-success leaves the stopped group's head standing.
func (h *handoverRunner) revoke(ctx context.Context, stopped handoverPull) error {
	for _, head := range h.posted {
		i := slices.IndexFunc(h.r.PullRequests, func(p handoverPull) bool { return p.Head == head })
		if i < 0 {
			return fmt.Errorf("the bot posted on %s, the head of no pull request of the run", head)
		}
		pr := h.r.PullRequests[i]
		read, err := h.c.pullRequest(ctx, h.repo, pr.Number)
		if err != nil {
			return err
		}
		if read.MergedAt != nil || h.order == orderKeepSuccess && pr.Number == stopped.Number {
			continue
		}
		if err := h.post(ctx, head, "failure"); err != nil {
			return err
		}
	}
	return nil
}

// finish records each pull request's head and merge, and each merge group's check runs and the
// merge_group workflow runs GitHub lists for it.
func (h *handoverRunner) finish(ctx context.Context) error {
	for i, pr := range h.r.PullRequests {
		read, err := h.c.pullRequest(ctx, h.repo, pr.Number)
		if err != nil {
			return err
		}
		h.r.PullRequests[i].Head, h.r.PullRequests[i].MergedAt = read.Head, read.MergedAt
	}
	shas := slices.Sorted(maps.Keys(h.groups))
	for _, sha := range shas {
		checks, err := h.c.checks(ctx, h.repo, sha)
		if err != nil {
			return err
		}
		runs, err := pageList[workflowRun](ctx, h.c, "/repos/"+h.repo+"/actions/runs?event=merge_group&head_sha="+sha, "workflow_runs")
		if err != nil {
			return err
		}
		if checks == nil {
			checks = []checkRun{}
		}
		if runs == nil {
			runs = []workflowRun{}
		}
		h.r.Groups = append(h.r.Groups, handoverGroup{SHA: sha, Members: h.groups[sha], Checks: checks, Runs: runs})
	}
	return nil
}
