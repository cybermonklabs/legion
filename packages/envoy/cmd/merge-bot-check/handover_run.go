package main

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

// The run's bounds and poll interval; tests shorten them for a local stand-in. handoverWait bounds
// each wait for a merge or a queue state; handoverWatch is how long a control watches its guarded
// entries before it removes them, longer than the mirrored workflows' hold.
var (
	handoverWait  = 15 * time.Minute
	handoverWatch = 5 * time.Minute
	handoverPoll  = 5 * time.Second
)

// The mirrored workflows. Every merge-group job holds its check for two minutes, so the bot's entries
// are still queued while the ruleset changes and while the rollback drains them.
const (
	handoverCIPath      = ".github/workflows/ci.yaml"
	handoverTitlePath   = ".github/workflows/pr-title-merge-group.yaml"
	handoverHoldCommand = "sleep 120"
)

// handoverCIBefore mirrors ci.yaml before the cutover: ci-ok and pr-title run on pull requests and on
// merge groups.
var handoverCIBefore = `name: ci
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

// handoverCIAfter mirrors ci.yaml after the cutover: no merge_group trigger, so no ci-ok on a merge
// group.
var handoverCIAfter = `name: ci
on:
  pull_request:
permissions:
  contents: read
concurrency:
  group: ci-${{ github.event.pull_request.number }}
  cancel-in-progress: true
jobs:
  pr-title:
    runs-on: ubuntu-24.04
    steps:
      - run: echo "pr-title on a pull request"
  ci-ok:
    runs-on: ubuntu-24.04
    steps:
      - run: echo "ci-ok on a pull request"
`

// handoverTitleAfter is the merge-group form of the title check after the cutover, in a workflow of
// its own with a concurrency key a merge group has.
var handoverTitleAfter = `name: pr-title-merge-group
on:
  merge_group:
permissions:
  contents: read
concurrency:
  group: pr-title-${{ github.ref }}
  cancel-in-progress: false
jobs:
  pr-title:
    runs-on: ubuntu-24.04
    steps:
      - run: echo "pr-title on a merge group"
      - run: ` + handoverHoldCommand + `
`

// gitBlobSHA is the object id git gives a file's content.
func gitBlobSHA(content string) string {
	sum := sha1.Sum(fmt.Appendf(nil, "blob %d\x00%s", len(content), content))
	return hex.EncodeToString(sum[:])
}

// handoverRun drives the scratch repository. c holds GH_TOKEN (App 5341240) for every commit, pull
// request, check run, entry and removal; rc holds GH_RULESET_TOKEN for the ruleset alone.
type handoverRun struct {
	c, rc     *apiClient
	repo      string
	order     string
	r         *handoverRecord
	prefix    string
	rulesetID int64
	rules     ruleset
	role      string
	journal   map[int]bool
	posted    map[string]bool
	groups    map[string][]int
	queue     []queuedEntry
	opened    int
}

func collectHandover(ctx context.Context, c *apiClient, o options, r *handoverRecord) (retErr error) {
	if strings.EqualFold(o.repo, "cybermonklabs/legion") {
		return fmt.Errorf("handover refuses the production repository")
	}
	rc := &apiClient{http: c.http, github: c.github, githubToken: os.Getenv("GH_RULESET_TOKEN")}
	if c.githubToken == "" || rc.githubToken == "" {
		return fmt.Errorf("GH_TOKEN and GH_RULESET_TOKEN are required for the scratch repository's writes")
	}
	r.Repo, r.Order = o.repo, o.order
	rules, err := rc.scratchMergeQueueRuleset(ctx, o.repo, checkQueueShape)
	r.Ruleset = rules
	if err != nil {
		return err
	}
	if err := c.requireMainDefault(ctx, o.repo); err != nil {
		return err
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	h := &handoverRun{c: c, rc: rc, repo: o.repo, order: o.order, r: r, prefix: "merge-bot-handover-" + hex.EncodeToString(nonce[:]), rulesetID: rules.ID, rules: rules, journal: map[int]bool{}, posted: map[string]bool{}, groups: map[string][]int{}}
	// On every exit, remove what the run left queued, from the tail, so no removal rebuilds a group.
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		queue, err := h.c.mergeQueueEntries(cleanup, h.repo)
		if err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("read queue for cleanup: %w", err))
			return
		}
		for i := len(queue) - 1; i >= 0; i-- {
			by := "other"
			if h.journal[queue[i].Number] {
				by = "bot"
			}
			retErr = errors.Join(retErr, h.remove(cleanup, queue[i].Number, by, "cleanup"))
		}
	}()
	if err := h.setRuleset(ctx, requiredBeforeCutover, buildBefore, mergeBefore); err != nil {
		return err
	}
	h.setRole("land")
	if err := h.setup(ctx); err != nil {
		return err
	}
	// The first cycle raises the entries to build alone, the second both sizes.
	for cycle := 1; cycle <= 2; cycle++ {
		done, err := h.cycle(ctx, cycle)
		if err != nil {
			return err
		}
		if done {
			break
		}
	}
	return h.finish(ctx)
}

func (h *handoverRun) step(s handoverStep) {
	s.At = time.Now().UTC()
	h.r.Steps = append(h.r.Steps, s)
}

func (h *handoverRun) pull(number int) (handoverPull, bool) {
	i := slices.IndexFunc(h.r.PullRequests, func(p handoverPull) bool { return p.Number == number })
	if i < 0 {
		return handoverPull{}, false
	}
	return h.r.PullRequests[i], true
}

// setRuleset writes the merge-queue ruleset's required checks and its entries to build and to
// merge, and records them as read back.
func (h *handoverRun) setRuleset(ctx context.Context, want []requiredCheck, build, merge int) error {
	path := fmt.Sprintf("/repos/%s/rulesets/%d", h.repo, h.rulesetID)
	var raw map[string]any
	if err := h.rc.get(ctx, path, &raw); err != nil {
		return err
	}
	rules, ok := raw["rules"].([]any)
	if !ok {
		return fmt.Errorf("ruleset %d has no readable rules", h.rulesetID)
	}
	checks := make([]any, len(want))
	for i, check := range want {
		checks[i] = map[string]any{"context": check.Context, "integration_id": check.App}
	}
	foundChecks, foundQueue := false, false
	for _, rule := range rules {
		rule, ok := rule.(map[string]any)
		if !ok {
			continue
		}
		params, _ := rule["parameters"].(map[string]any)
		switch rule["type"] {
		case "required_status_checks":
			if params == nil {
				params = map[string]any{"strict_required_status_checks_policy": false}
				rule["parameters"] = params
			}
			params["required_status_checks"] = checks
			foundChecks = true
		case "merge_queue":
			if params == nil {
				return fmt.Errorf("ruleset %d's merge queue rule has no parameters", h.rulesetID)
			}
			params["max_entries_to_build"], params["max_entries_to_merge"] = build, merge
			foundQueue = true
		}
	}
	if !foundQueue {
		return fmt.Errorf("ruleset %d has no merge queue rule", h.rulesetID)
	}
	if !foundChecks {
		rules = append(rules, map[string]any{"type": "required_status_checks", "parameters": map[string]any{"strict_required_status_checks_policy": false, "required_status_checks": checks}})
	}
	if err := h.rc.send(ctx, http.MethodPut, path, map[string]any{"rules": rules}, nil); err != nil {
		return err
	}
	var back ruleset
	if err := h.rc.get(ctx, path, &back); err != nil {
		return err
	}
	s := handoverStep{Kind: "ruleset"}
	for _, rule := range back.Rules {
		switch rule.Type {
		case "required_status_checks":
			for _, check := range rule.Parameters.RequiredChecks {
				var app int64
				if check.IntegrationID != nil {
					app = *check.IntegrationID
				}
				s.Required = append(s.Required, requiredCheck{check.Context, app})
			}
		case "merge_queue":
			if rule.Parameters.MaxBuild != nil && rule.Parameters.MaxMerge != nil {
				s.Build, s.Merge = *rule.Parameters.MaxBuild, *rule.Parameters.MaxMerge
			}
		}
	}
	s.Required = sortedRequired(s.Required)
	h.rules = back
	h.step(s)
	if !slices.Equal(s.Required, sortedRequired(want)) || s.Build != build || s.Merge != merge {
		return fmt.Errorf("ruleset %d reads back %v, %d to build and %d to merge after the write, want %v, %d and %d", h.rulesetID, s.Required, s.Build, s.Merge, want, build, merge)
	}
	return nil
}

func (h *handoverRun) setRole(role string) {
	h.role = role
	h.step(handoverStep{Kind: "role", Role: role})
}

// openPull commits files (a nil content deletes the path) on main's current head and opens a pull
// request of them.
func (h *handoverRun) openPull(ctx context.Context, part, name string, files map[string]*string) (handoverPull, error) {
	base, baseTree, err := h.c.mainHead(ctx, h.repo)
	if err != nil {
		return handoverPull{}, err
	}
	paths := mapKeys(files)
	slices.Sort(paths)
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
	read, err := h.c.openScratchPull(ctx, h.repo, base, baseTree, h.prefix+"/"+name, "test: handover "+name, "A pull request of the merge bot's handover run.", entries)
	if err != nil {
		return handoverPull{}, err
	}
	pr := handoverPull{Number: read.Number, Part: part, Head: read.Head, NodeID: read.NodeID}
	h.r.PullRequests = append(h.r.PullRequests, pr)
	return pr, nil
}

// ready posts the bot's merge-bot on each head and waits until every other required check has
// succeeded there, so GitHub admits each entry.
func (h *handoverRun) ready(ctx context.Context, prs ...handoverPull) error {
	var heads []pullRequest
	for _, pr := range prs {
		check, err := h.c.postMeasurementCheck(ctx, h.repo, pr.Head, "merge-bot", "success")
		if err != nil {
			return err
		}
		if check.App.ID != queueWriterAppID {
			return fmt.Errorf("merge-bot on #%d's head comes from App %d, not %d", pr.Number, check.App.ID, queueWriterAppID)
		}
		heads = append(heads, pullRequest{Number: pr.Number, Head: pr.Head})
	}
	return h.c.awaitRequiredChecks(ctx, h.repo, h.rules, heads)
}

func (h *handoverRun) enter(ctx context.Context, pr handoverPull, by string, jump bool) error {
	var answer json.RawMessage
	err := h.c.graphql(ctx, `mutation($id:ID!,$head:GitObjectID!,$jump:Boolean){enqueuePullRequest(input:{pullRequestId:$id,expectedHeadOid:$head,jump:$jump}){mergeQueueEntry{id}}}`, map[string]any{"id": pr.NodeID, "head": pr.Head, "jump": jump}, &answer)
	if err != nil {
		return fmt.Errorf("enter #%d: %w", pr.Number, err)
	}
	h.journal[pr.Number] = by == "bot"
	h.step(handoverStep{Kind: "enter", Number: pr.Number, By: by, Jump: jump})
	return nil
}

func (h *handoverRun) remove(ctx context.Context, number int, by, kind string) error {
	pr, ok := h.pull(number)
	if !ok {
		return fmt.Errorf("the queue holds #%d, which the run did not open", number)
	}
	var answer json.RawMessage
	if err := h.c.graphql(ctx, `mutation($id:ID!){dequeuePullRequest(input:{pullRequestId:$id}){clientMutationId}}`, map[string]any{"id": pr.NodeID}, &answer); err != nil {
		return fmt.Errorf("remove #%d: %w", number, err)
	}
	delete(h.journal, number)
	h.step(handoverStep{Kind: kind, Number: number, By: by})
	return nil
}

// read reads and records the queue. In land mode the bot posts merge-bot on each new merge group:
// success when it made every entry the group holds, failure otherwise.
func (h *handoverRun) read(ctx context.Context) ([]queuedEntry, error) {
	queue, err := h.c.mergeQueueEntries(ctx, h.repo)
	if err != nil {
		return nil, err
	}
	for i, e := range queue {
		if _, ok := h.pull(e.Number); !ok {
			return nil, fmt.Errorf("the scratch queue holds #%d, which the run did not open", e.Number)
		}
		if e.Group == "" {
			continue
		}
		if _, ok := h.groups[e.Group]; !ok {
			h.groups[e.Group] = numbers(queue[:i+1])
		}
		if h.role != "land" || h.posted[e.Group] {
			continue
		}
		conclusion := "success"
		for _, member := range queue[:i+1] {
			if !h.journal[member.Number] {
				conclusion = "failure"
			}
		}
		if _, err := h.c.postMeasurementCheck(ctx, h.repo, e.Group, "merge-bot", conclusion); err != nil {
			return nil, err
		}
		h.posted[e.Group] = true
	}
	h.queue = queue
	h.step(handoverStep{Kind: "queue", Queue: queue})
	return queue, nil
}

// until reads the queue every poll until done holds, within limit. With watch it returns at the
// limit without an error: a control watches its guarded entries that long.
func (h *handoverRun) until(ctx context.Context, what string, limit time.Duration, watch bool, done func([]queuedEntry) (bool, error)) error {
	deadline := time.Now().Add(limit)
	for {
		queue, err := h.read(ctx)
		if err != nil {
			return err
		}
		ok, err := done(queue)
		if err != nil || ok {
			return err
		}
		if time.Now().After(deadline) {
			if watch {
				return nil
			}
			return fmt.Errorf("%s did not happen within %s", what, limit)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(handoverPoll):
		}
	}
}

func (h *handoverRun) merged(ctx context.Context, prs ...handoverPull) (bool, error) {
	for _, pr := range prs {
		read, err := h.c.pullRequest(ctx, h.repo, pr.Number)
		if err != nil {
			return false, err
		}
		if read.MergedAt == nil {
			return false, nil
		}
	}
	return true, nil
}

// started is whether the queue holds want entries, each with its merge group and a check run of
// every required check but the bot's own.
func (h *handoverRun) started(ctx context.Context, queue []queuedEntry, want int) (bool, error) {
	if len(queue) != want {
		return false, nil
	}
	for _, e := range queue {
		if e.Group == "" {
			return false, nil
		}
		runs, err := h.c.checks(ctx, h.repo, e.Group)
		if err != nil {
			return false, err
		}
		for _, rule := range h.rules.Rules {
			if rule.Type != "required_status_checks" {
				continue
			}
			for _, check := range rule.Parameters.RequiredChecks {
				if check.Context != "merge-bot" && !slices.ContainsFunc(runs, func(run checkRun) bool { return run.Name == check.Context }) {
					return false, nil
				}
			}
		}
	}
	return true, nil
}

// waitStarted reads the queue until it holds want entries whose merge groups have started.
func (h *handoverRun) waitStarted(ctx context.Context, what string, want int) error {
	return h.until(ctx, what, handoverWait, false, func(q []queuedEntry) (bool, error) { return h.started(ctx, q, want) })
}

// setup makes the mirrored ci.yaml main's only workflow, through a pull request the queue lands
// under ci-ok and pr-title, unless main already holds exactly that. Any other workflow would be a
// second producer of a required check and hide the one the handover moves.
func (h *handoverRun) setup(ctx context.Context) error {
	_, mainTree, err := h.c.mainHead(ctx, h.repo)
	if err != nil {
		return err
	}
	var tree struct {
		Truncated bool `json:"truncated"`
		Tree      []struct {
			Path string `json:"path"`
			Type string `json:"type"`
			SHA  string `json:"sha"`
		} `json:"tree"`
	}
	if err := h.c.get(ctx, "/repos/"+h.repo+"/git/trees/"+mainTree+"?recursive=1", &tree); err != nil {
		return err
	}
	if tree.Truncated {
		return fmt.Errorf("main's tree is too large to read whole")
	}
	files := map[string]*string{handoverCIPath: new(handoverCIBefore)}
	mirrored := false
	for _, entry := range tree.Tree {
		if entry.Type != "blob" || !strings.HasPrefix(entry.Path, ".github/workflows/") {
			continue
		}
		if entry.Path == handoverCIPath && entry.SHA == gitBlobSHA(handoverCIBefore) {
			mirrored = true
			continue
		}
		files[entry.Path] = nil
	}
	if mirrored {
		if len(files) == 1 {
			return nil
		}
		delete(files, handoverCIPath)
	}
	pr, err := h.openPull(ctx, "setup", "setup", files)
	if err != nil {
		return err
	}
	if err := h.ready(ctx, pr); err != nil {
		return err
	}
	if err := h.enter(ctx, pr, "other", false); err != nil {
		return err
	}
	return h.until(ctx, "the setup pull request's merge", handoverWait, false, func([]queuedEntry) (bool, error) { return h.merged(ctx, pr) })
}

// note opens a one-file pull request of the given part.
func (h *handoverRun) note(ctx context.Context, part string) (handoverPull, error) {
	h.opened++
	name := fmt.Sprintf("%s-%d", part, h.opened)
	return h.openPull(ctx, part, name, map[string]*string{h.prefix + "/" + name + ".txt": new(name + "\n")})
}

// cycle plays one cutover and its rollback: the first cycle raises the entries to build alone,
// the second both sizes. It answers true when a control order ended the run.
func (h *handoverRun) cycle(ctx context.Context, n int) (bool, error) {
	if n > 1 {
		h.setRole("land")
	}
	var bot []handoverPull
	for range 3 {
		pr, err := h.note(ctx, "bot")
		if err != nil {
			return false, err
		}
		bot = append(bot, pr)
	}
	foreign, err := h.note(ctx, "foreign")
	if err != nil {
		return false, err
	}
	cutover, err := h.openPull(ctx, "cutover", fmt.Sprintf("cutover-%d", n), map[string]*string{handoverCIPath: new(handoverCIAfter), handoverTitlePath: new(handoverTitleAfter)})
	if err != nil {
		return false, err
	}
	if err := h.ready(ctx, append(slices.Clone(bot), foreign)...); err != nil {
		return false, err
	}
	for _, pr := range bot {
		if err := h.enter(ctx, pr, "bot", false); err != nil {
			return false, err
		}
	}
	if err := h.enter(ctx, foreign, "other", false); err != nil {
		return false, err
	}
	// The foreign entry's group has its checks before it leaves, as the drain's entries do.
	if err := h.waitStarted(ctx, "the four entries' merge groups and their checks", 4); err != nil {
		return false, err
	}
	// The bot removes the entry it did not make, in land mode, before the ruleset changes.
	if err := h.remove(ctx, foreign.Number, "bot", "remove"); err != nil {
		return false, err
	}
	if err := h.until(ctx, "the foreign entry's removal", handoverWait, false, func(q []queuedEntry) (bool, error) {
		return !slices.Contains(numbers(q), foreign.Number), nil
	}); err != nil {
		return false, err
	}
	if h.order == orderWrong {
		// The cutover pull request enters while ci-ok is still required.
		if err := h.ready(ctx, cutover); err != nil {
			return false, err
		}
		if err := h.enter(ctx, cutover, "bot", false); err != nil {
			return false, err
		}
		return true, h.until(ctx, "", handoverWatch, true, func([]queuedEntry) (bool, error) { return h.merged(ctx, cutover) })
	}
	// The cutover: the required checks first, with the bot's entries queued, then the sizes one at
	// a time.
	if err := h.setRuleset(ctx, requiredAfterCutover, buildBefore, mergeBefore); err != nil {
		return false, err
	}
	if err := h.setRuleset(ctx, requiredAfterCutover, raisedSize, mergeBefore); err != nil {
		return false, err
	}
	if n == 2 {
		if err := h.setRuleset(ctx, requiredAfterCutover, raisedSize, raisedSize); err != nil {
			return false, err
		}
	}
	if err := h.ready(ctx, cutover); err != nil {
		return false, err
	}
	if err := h.enter(ctx, cutover, "bot", false); err != nil {
		return false, err
	}
	if err := h.until(ctx, "the cutover's merge", handoverWait, false, func([]queuedEntry) (bool, error) {
		return h.merged(ctx, append(slices.Clone(bot), cutover)...)
	}); err != nil {
		return false, err
	}
	if done, err := h.rollback(ctx, n); err != nil || done {
		return done, err
	}
	build, merge := buildBefore, mergeBefore
	switch {
	case h.order == orderKeepBuild:
		build = raisedSize
	case h.order == orderKeepMerge && n == 2:
		merge = raisedSize
	}
	if err := h.setRuleset(ctx, requiredBeforeCutover, build, merge); err != nil {
		return false, err
	}
	if build != buildBefore || merge != mergeBefore {
		return true, nil
	}
	return h.revert(ctx, n)
}

// rollback drains the bot's entries from the tail, one per queue read, then goes to stage mode on
// an empty queue; drain-from-head goes to stage mode at once and removes the head instead.
func (h *handoverRun) rollback(ctx context.Context, n int) (bool, error) {
	var drain []handoverPull
	for range 3 {
		pr, err := h.note(ctx, "drain")
		if err != nil {
			return false, err
		}
		drain = append(drain, pr)
	}
	if err := h.ready(ctx, drain...); err != nil {
		return false, err
	}
	for _, pr := range drain {
		if err := h.enter(ctx, pr, "bot", false); err != nil {
			return false, err
		}
	}
	if err := h.waitStarted(ctx, "the drain entries' merge groups and their checks", len(drain)); err != nil {
		return false, err
	}
	h.step(handoverStep{Kind: "rollback"})
	if h.order == orderDrainHead {
		h.setRole("stage")
		if err := h.remove(ctx, h.queue[0].Number, "bot", "remove"); err != nil {
			return false, err
		}
		return true, h.until(ctx, "", handoverWatch, true, func([]queuedEntry) (bool, error) { return false, nil })
	}
	pending := 0
	if err := h.until(ctx, "the drain", handoverWait, false, func(q []queuedEntry) (bool, error) {
		if pending != 0 && slices.Contains(numbers(q), pending) {
			return false, nil
		}
		if len(q) == 0 {
			return true, nil
		}
		tail := q[len(q)-1].Number
		if !h.journal[tail] {
			return false, fmt.Errorf("the queue's tail #%d is not the bot's entry", tail)
		}
		pending = tail
		return false, h.remove(ctx, tail, "bot", "remove")
	}); err != nil {
		return false, err
	}
	h.setRole("stage")
	return false, nil
}

// revert lands the revert as the only entry, after it leaves once unmerged and enters again; the
// entry-ahead control puts another entry ahead of it instead.
func (h *handoverRun) revert(ctx context.Context, n int) (bool, error) {
	revert, err := h.openPull(ctx, "revert", fmt.Sprintf("revert-%d", n), map[string]*string{handoverCIPath: new(handoverCIBefore), handoverTitlePath: nil})
	if err != nil {
		return false, err
	}
	prs := []handoverPull{revert}
	var ahead handoverPull
	if h.order == orderAhead {
		if ahead, err = h.note(ctx, "ahead"); err != nil {
			return false, err
		}
		prs = append(prs, ahead)
	}
	if err := h.ready(ctx, prs...); err != nil {
		return false, err
	}
	if err := h.enter(ctx, revert, "other", false); err != nil {
		return false, err
	}
	if err := h.waitStarted(ctx, "the revert's merge group and its checks", 1); err != nil {
		return false, err
	}
	if h.order == orderAhead {
		if err := h.enter(ctx, ahead, "other", true); err != nil {
			return false, err
		}
		return true, h.until(ctx, "", handoverWatch, true, func([]queuedEntry) (bool, error) { return h.merged(ctx, revert, ahead) })
	}
	if err := h.remove(ctx, revert.Number, "other", "remove"); err != nil {
		return false, err
	}
	if err := h.until(ctx, "the revert's removal", handoverWait, false, func(q []queuedEntry) (bool, error) { return len(q) == 0, nil }); err != nil {
		return false, err
	}
	if err := h.enter(ctx, revert, "other", false); err != nil {
		return false, err
	}
	return false, h.until(ctx, "the revert's merge", handoverWait, false, func([]queuedEntry) (bool, error) { return h.merged(ctx, revert) })
}

// finish records each pull request's head and merge and every check run on each merge group seen.
func (h *handoverRun) finish(ctx context.Context) error {
	for i, pr := range h.r.PullRequests {
		read, err := h.c.pullRequest(ctx, h.repo, pr.Number)
		if err != nil {
			return err
		}
		h.r.PullRequests[i].Head, h.r.PullRequests[i].MergedAt = read.Head, read.MergedAt
	}
	shas := mapKeys(h.groups)
	slices.Sort(shas)
	for _, sha := range shas {
		runs, err := h.c.checks(ctx, h.repo, sha)
		if err != nil {
			return err
		}
		h.r.Groups = append(h.r.Groups, handoverGroup{SHA: sha, Members: h.groups[sha], Checks: runs})
	}
	return nil
}
