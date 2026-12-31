//go:build testhooks

package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The merge bot's takeover rehearsals that run on the runtime harness (INFRA-7964). 1a: a group
// lands whole, and main's tree is compared with the member's staging commit after each merge, not
// only at the end. 1e: Dispatch is killed in the middle of a landing, and the restarted process
// lands the rest. Each rehearsal can fail: a source control (-control, runtimeControls) or a GitHub
// fault (-rehearsal-fault, planted through runtimeScenario.GitHub) makes the assertion it names fail.

var mergeBotRehearsalFault = flag.String("rehearsal-fault", os.Getenv("LEGION_MERGE_BOT_REHEARSAL_FAULT"), "plant one GitHub fault of a merge-bot rehearsal (see rehearsalFaults)")

// rehearsalFaults are the GitHub faults a rehearsal plants, each with its test and the assertion it
// must make fail.
var rehearsalFaults = map[string]struct{ Test, Fails string }{
	// GitHub's squash of the second member writes one file more than that member's staging commit
	// holds, and its squash of the third takes the file out again: main ends at the tested tree, so
	// only the comparison after each merge sees the second merge's tree.
	"tree-drift": {"TestMergeBotRehearsal1aGroupLandsWhole", "merge-2-holds-its-staging-commits-tree"},
}

const rehearsalDriftFile = "rehearsal-tree-drift.txt"

func init() {
	runtimeControls["rehearsal-1a-skip-merge"] = runtimeControl{"rehearsal-1a", "", "server", []runtimeMutation{{runtimeBot + "landing.go",
		"commit, err := l.writes.SquashMerge(",
		"if len(unit) > 0 {\n\t\treturn false, \"\", nil\n\t}\n\tcommit, err := l.writes.SquashMerge("}}}
	// After a restart the landing finds the member in flight merged on GitHub and confirms it in
	// landed; the control never confirms it there.
	runtimeControls["rehearsal-1e-no-confirm-after-restart"] = runtimeControl{"rehearsal-1e", "", "server", []runtimeMutation{{runtimeBot + "landing.go",
		"if err := l.store.ConfirmMerge(ctx, id, layers, found); err != nil {",
		"if len(unit) > 0 {\n\t\treturn unitOpen, \"\", pulls, nil\n\t}\n\tif err := l.store.ConfirmMerge(ctx, id, layers, found); err != nil {"}}}
	// After a restart the landing withdraws the success it posted on a head that did not merge, then
	// merges that head again; the control never withdraws it, so the landing waits.
	runtimeControls["rehearsal-1e-no-failure-post"] = runtimeControl{"rehearsal-1e", "request-lost", "server", []runtimeMutation{{runtimeBot + "landing.go",
		"done, err := b.failUnmerged(ctx, store, reads, writes, repo, a.ID, layers, reason, sentEarlier)",
		"done, err := reason == \"\\x00\", error(nil)"}}}
}

// rehearsalSkip skips a rehearsal case that the planted fault is not for, and stops a run that
// cannot rehearse: a skip without the database would read as a pass.
func rehearsalSkip(t *testing.T, subtest, scenario string) {
	t.Helper()
	if *mergeBotRehearsalFault != "" && *mergeBotRuntimeControl != "" {
		t.Fatalf("plant one fault: -control %s and -rehearsal-fault %s are both set", *mergeBotRuntimeControl, *mergeBotRehearsalFault)
	}
	if *mergeBotRuntimeControl != "" && !runtimeSelect(t, subtest, scenario) {
		t.Skipf("control %s plants no fault in this case", *mergeBotRuntimeControl)
	}
	if *mergeBotRehearsalFault != "" {
		fault, ok := rehearsalFaults[*mergeBotRehearsalFault]
		if !ok {
			t.Fatalf("unknown -rehearsal-fault %q", *mergeBotRehearsalFault)
		}
		if test, _, _ := strings.Cut(t.Name(), "/"); test != fault.Test {
			t.Skipf("fault %s is planted in %s", *mergeBotRehearsalFault, fault.Test)
		}
	}
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatal(storetest.DatabaseURLEnv + " must be set: a rehearsal runs the whole process, and a skip would read as a pass")
	}
}

func TestMergeBotRehearsal1aGroupLandsWhole(t *testing.T) {
	t.Parallel()
	rehearsalSkip(t, "rehearsal-1a", "land")
	var github func(*mergeBotRuntime, *http.Request, []byte, func() (int, []byte)) (int, []byte)
	if *mergeBotRehearsalFault == "tree-drift" {
		github = rehearsalTreeDrift
	}
	h := startMergeBotRuntime(t, "land", runtimeScenario{Name: "rehearsal-1a", BuildService: true, GitHub: github})
	staging := h.acceptBuildPassForLanding()
	landed, state := h.rehearsalLandingEnd(staging, 2*time.Minute)
	h.assert("group-lands-whole", "rehearsal-1a", []string{"rehearsal-1a-skip-merge"}, state.whole(h, staging, landed), map[string]any{"landed": landed, "landing": state})
	h.rehearsalCheckMerges(staging, landed)
}

func TestMergeBotRehearsal1eRestartMidLanding(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"request-lost", "reply-lost", "after-reply"} {
		t.Run(at, func(t *testing.T) {
			rehearsalSkip(t, "rehearsal-1e", at)
			t.Parallel()
			rehearsalRestart(t, at)
		})
	}
}

// rehearsalRestart kills Dispatch at one point of the first merge and starts it again:
// request-lost, when the bot sends the merge and before GitHub gets it; reply-lost, after GitHub
// merged and before the bot reads the answer; after-reply, when the bot reads the squash GitHub
// returned and before it confirms the merge.
func rehearsalRestart(t *testing.T, at string) {
	kill := &rehearsalKill{at: at, killed: make(chan struct{})}
	h := startMergeBotRuntime(t, "land", runtimeScenario{Name: "rehearsal-1e-" + at, BuildService: true, GitHub: kill.github})
	first := h.process
	kill.arm(first)
	staging := h.acceptBuildPassForLanding()
	_, killed := testwait.Within[struct{}](kill.killed, 2*time.Minute)
	merged, killedAt := kill.facts()
	want := 1
	if at == "request-lost" {
		want = 0
	}
	h.assert("dispatch-is-killed-mid-landing", "rehearsal-restart", nil, killed && merged == want && want < len(staging.Members),
		map[string]any{"killed": killed, "merged_at_kill": merged, "want": want, "members": len(staging.Members)})
	h.startServer()
	h.assert("a-new-process-serves", "rehearsal-restart", nil, h.process != first && len(h.processes) == 2, len(h.processes))
	landed, state := h.rehearsalLandingEnd(staging, 2*time.Minute)
	h.assert("group-lands-whole-after-the-restart", "rehearsal-restart", []string{"rehearsal-1e-no-confirm-after-restart", "rehearsal-1e-no-failure-post"},
		state.whole(h, staging, landed), map[string]any{"landed": landed, "landing": state})
	h.rehearsalCheckMerges(staging, landed)
	inFlight := staging.Members[0]
	var confirmed *time.Time
	err := h.database.Pool.QueryRow(t.Context(), `select max(a.confirmed_at) from merge_bot_merges a cross join lateral jsonb_array_elements(a.layers) l
		where a.repo=$1 and a.staging=$2 and (l->>'number')::integer=$3 and a.confirmed_at is not null`, runtimeRepo, staging.ID, inFlight.Number).Scan(&confirmed)
	h.expect("the-restarted-process-confirms-the-member-in-flight", "rehearsal-restart", []string{"rehearsal-1e-no-confirm-after-restart"},
		err == nil && confirmed != nil && confirmed.After(killedAt), map[string]any{"confirmed_at": confirmed, "killed_at": killedAt, "error": err})
	if at == "request-lost" {
		posts := h.rehearsalBotPosts(inFlight.Head, killedAt)
		withdrawn := len(posts) >= 2 && posts[0] == "failure" && slices.Contains(posts[1:], "success")
		h.expect("the-unmerged-success-is-withdrawn-before-the-next", "rehearsal-restart", []string{"rehearsal-1e-no-failure-post"}, withdrawn, posts)
	} else {
		posts := h.rehearsalBotPosts(inFlight.Head, killedAt)
		h.expect("no-post-on-the-merged-member-after-the-restart", "rehearsal-restart", nil, len(posts) == 0, posts)
	}
}

type rehearsalKill struct {
	at       string
	killed   chan struct{}
	mu       sync.Mutex
	process  *dispatchProcess
	reply    string
	fired    bool
	merged   int
	killedAt time.Time
}

func (k *rehearsalKill) arm(p *dispatchProcess) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.process = p
}

func (k *rehearsalKill) facts() (int, time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.merged, k.killedAt
}

// github plants the kill: it runs in the stand-in's handler, so it kills the process directly and
// waits for it to exit before the request is answered.
func (k *rehearsalKill) github(h *mergeBotRuntime, r *http.Request, _ []byte, next func() (int, []byte)) (int, []byte) {
	k.mu.Lock()
	armed, reply := k.process != nil && !k.fired, k.reply
	k.mu.Unlock()
	if !armed {
		return next()
	}
	merge := r.Method == http.MethodPut && runtimeMergePath.MatchString(r.URL.Path)
	lost := []byte(`{"message":"the rehearsal killed Dispatch before this answer"}`)
	switch k.at {
	case "request-lost":
		if merge {
			k.fire(h)
			return http.StatusBadGateway, lost
		}
	case "reply-lost":
		if merge {
			status, answer := next()
			if status == http.StatusOK {
				k.fire(h)
			}
			return status, answer
		}
	case "after-reply":
		if reply != "" && r.Method == http.MethodGet && strings.Contains(r.URL.Path, reply) {
			k.fire(h)
			return http.StatusBadGateway, lost
		}
		status, answer := next()
		var merged struct {
			SHA string `json:"sha"`
		}
		if merge && status == http.StatusOK && json.Unmarshal(answer, &merged) == nil && merged.SHA != "" {
			k.mu.Lock()
			k.reply = merged.SHA
			k.mu.Unlock()
		}
		return status, answer
	}
	return next()
}

func (k *rehearsalKill) fire(h *mergeBotRuntime) {
	k.mu.Lock()
	if k.fired {
		k.mu.Unlock()
		return
	}
	k.fired = true
	p := k.process
	k.mu.Unlock()
	h.mu.Lock()
	merged := 0
	for _, pull := range h.pulls {
		if pull.Merged {
			merged++
		}
	}
	h.mu.Unlock()
	if err := p.Cmd.Process.Kill(); err != nil {
		h.t.Errorf("kill Dispatch at %s: %v", k.at, err)
	}
	if _, exited := testwait.Within[struct{}](p.Exited, 30*time.Second); !exited {
		h.t.Errorf("Dispatch did not exit within 30 s of its kill at %s", k.at)
	}
	k.mu.Lock()
	k.merged, k.killedAt = merged, time.Now().UTC()
	k.mu.Unlock()
	close(k.killed)
}

// rehearsalTreeDrift is the tree-drift fault (rehearsalFaults).
func rehearsalTreeDrift(h *mergeBotRuntime, r *http.Request, _ []byte, next func() (int, []byte)) (int, []byte) {
	status, answer := next()
	if r.Method != http.MethodPut || !runtimeMergePath.MatchString(r.URL.Path) || status != http.StatusOK {
		return status, answer
	}
	var reply map[string]any
	if json.Unmarshal(answer, &reply) != nil {
		return status, answer
	}
	old, _ := reply["sha"].(string)
	h.mu.Lock()
	defer h.mu.Unlock()
	merged := 0
	for _, p := range h.pulls {
		if p.Merged {
			merged++
		}
	}
	if merged != 2 && merged != 3 {
		return status, answer
	}
	rewritten, err := h.rehearsalRewriteSquash(old, merged == 2)
	if err != nil {
		h.t.Errorf("tree-drift fault at merge %d: %v", merged, err)
		return status, answer
	}
	for i := range h.pulls {
		if h.pulls[i].MergeCommit == old {
			h.pulls[i].MergeCommit = rewritten
		}
	}
	reply["sha"] = rewritten
	b, _ := json.Marshal(reply)
	return status, b
}

// rehearsalRewriteSquash replaces main's tip, the squash old, with a commit of the same parent and
// message whose tree has the drift file added (add) or taken out.
func (h *mergeBotRuntime) rehearsalRewriteSquash(old string, add bool) (string, error) {
	listing, err := h.rehearsalGit("", "ls-tree", old+"^{tree}")
	if err != nil {
		return "", err
	}
	var entries []string
	for line := range strings.Lines(listing) {
		if line = strings.TrimSuffix(line, "\n"); line != "" && !strings.HasSuffix(line, "\t"+rehearsalDriftFile) {
			entries = append(entries, line)
		}
	}
	if add {
		blob, err := h.rehearsalGit("GitHub wrote a file that the group did not test.\n", "hash-object", "-w", "--stdin")
		if err != nil {
			return "", err
		}
		entries = append(entries, "100644 blob "+strings.TrimSpace(blob)+"\t"+rehearsalDriftFile)
	}
	tree, err := h.rehearsalGit(strings.Join(entries, "\n")+"\n", "mktree")
	if err != nil {
		return "", err
	}
	parent, err := h.rehearsalGit("", "rev-parse", old+"^")
	if err != nil {
		return "", err
	}
	message, err := h.rehearsalGit("", "show", "-s", "--format=%B", old)
	if err != nil {
		return "", err
	}
	commit, err := h.rehearsalGit(message, "commit-tree", strings.TrimSpace(tree), "-p", strings.TrimSpace(parent), "-F", "-")
	if err != nil {
		return "", err
	}
	commit = strings.TrimSpace(commit)
	if _, err := h.rehearsalGit("", "update-ref", "refs/heads/main", commit, old); err != nil {
		return "", err
	}
	return commit, nil
}

func (h *mergeBotRuntime) rehearsalGit(stdin string, args ...string) (string, error) {
	command := exec.Command("git", append([]string{"--git-dir=" + h.bare, "-c", "user.name=Runtime", "-c", "user.email=runtime@example.com"}, args...)...)
	command.Env = h.origin.Environment()
	command.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		return "", fmt.Errorf("git %v: %w: %s", args, err, stderr.String())
	}
	return string(out), nil
}

type rehearsalLanding struct {
	Ended, Discarded, TimedOut bool
	Failure, Error             string
}

func (s rehearsalLanding) whole(h *mergeBotRuntime, staging mergebot.Staging, landed []runtimeLanded) bool {
	h.mu.Lock()
	pulls := len(h.pulls)
	h.mu.Unlock()
	return s.Ended && !s.Discarded && s.Failure == "" && s.Error == "" && len(staging.Members) == pulls && len(landed) == len(staging.Members)
}

// rehearsalLandingEnd waits until the landing ends or fails, or limit passes, and returns what landed:
// unlike awaitLanded, it returns a landing that did not end, so the rehearsal's assertion names it.
func (h *mergeBotRuntime) rehearsalLandingEnd(staging mergebot.Staging, limit time.Duration) ([]runtimeLanded, rehearsalLanding) {
	h.t.Helper()
	until := time.Now().Add(limit)
	var landed []runtimeLanded
	var state rehearsalLanding
	testwait.Until(h.t, "the landing to end or fail, or the rehearsal's limit", func() (withOutput[string], bool) {
		landed, state = h.rehearsalLanded(staging)
		state.TimedOut = time.Now().After(until)
		return readWith(fmt.Sprintf("landed=%+v landing=%+v", landed, state), h.process.Output), state.Ended || state.Failure != "" || state.TimedOut
	})
	return landed, state
}

func (h *mergeBotRuntime) rehearsalLanded(staging mergebot.Staging) ([]runtimeLanded, rehearsalLanding) {
	ctx := h.t.Context()
	h.mu.Lock()
	pulls := slices.Clone(h.pulls)
	h.mu.Unlock()
	var state rehearsalLanding
	if err := h.database.Pool.QueryRow(ctx, `select ended_at is not null, discarded_at is not null, coalesce(landing_failure,'') from merge_bot_stagings where repo=$1 and id=$2`,
		runtimeRepo, staging.ID).Scan(&state.Ended, &state.Discarded, &state.Failure); err != nil {
		state.Error = err.Error()
	}
	var landed []runtimeLanded
	for _, m := range staging.Members {
		var journal int64
		var commit string
		read := h.database.Pool.QueryRow(ctx, `select a.id,l->>'commit' from merge_bot_merges a cross join lateral jsonb_array_elements(a.layers) l
			where a.repo=$1 and a.staging=$2 and (l->>'number')::integer=$3 and l->>'head'=$4 and a.confirmed_at is not null`, runtimeRepo, staging.ID, m.Number, m.Head).Scan(&journal, &commit)
		i := slices.IndexFunc(pulls, func(p runtimePull) bool { return p.Number == m.Number })
		if read == nil && i >= 0 && pulls[i].Merged && pulls[i].Head == m.Head && pulls[i].MergeCommit == commit {
			landed = append(landed, runtimeLanded{Number: m.Number, Head: m.Head, Commit: commit, Journal: journal})
		}
	}
	return landed, state
}

// rehearsalCheckMerges compares each merge with what the group tested: the member and head, one
// commit on the last merge, and main's tree after that merge with the member's staging commit;
// then main at the end, and GitHub's merge calls (one merge a member, no call after it merged).
func (h *mergeBotRuntime) rehearsalCheckMerges(staging mergebot.Staging, landed []runtimeLanded) {
	h.t.Helper()
	h.assert("staging-holds-one-commit-a-member", "rehearsal-tree", nil, len(staging.Commits) == len(staging.Members), staging.Commits)
	parent := staging.BaseSHA
	for i, merge := range landed {
		member := staging.Members[i]
		h.assert(fmt.Sprintf("merge-%d-is-member-%d-at-its-tested-head", i+1, member.Number), "rehearsal-tree", nil,
			merge.Number == member.Number && merge.Head == member.Head, map[string]any{"merge": merge, "member": member})
		parents, err := h.bareGit("show", "-s", "--format=%P", merge.Commit)
		h.expect(fmt.Sprintf("merge-%d-is-one-commit-on-the-last", i+1), "rehearsal-tree", nil, err == nil && parents == parent,
			map[string]any{"commit": merge.Commit, "parents": parents, "want": parent, "error": err})
		got, gotErr := h.bareGit("rev-parse", merge.Commit+"^{tree}")
		want, wantErr := h.bareGit("rev-parse", staging.Commits[i]+"^{tree}")
		h.expect(fmt.Sprintf("merge-%d-holds-its-staging-commits-tree", i+1), "rehearsal-tree", []string{"tree-drift"}, gotErr == nil && wantErr == nil && got == want,
			map[string]any{"merge": merge.Commit, "tree": got, "staging_commit": staging.Commits[i], "tested_tree": want, "errors": []any{gotErr, wantErr}})
		parent = merge.Commit
	}
	head, _ := h.bareGit("rev-parse", "refs/heads/main")
	tree, _ := h.bareGit("rev-parse", "refs/heads/main^{tree}")
	h.expect("main-ends-at-the-last-merge-with-the-tested-tree", "rehearsal-tree", nil, len(landed) > 0 && head == landed[len(landed)-1].Commit && tree == staging.Tree,
		map[string]string{"main": head, "tree": tree, "tested": staging.Tree})
	merged, after := map[int]int{}, map[int][]string{}
	for _, call := range h.recorder.all() {
		path := strings.SplitN(call.URL, "?", 2)[0]
		if call.Method != http.MethodPut || !runtimeMergePath.MatchString(path) {
			continue
		}
		var number int
		if _, err := fmt.Sscanf(strings.TrimPrefix(path, runtimeRepoPath+"/pulls/"), "%d/", &number); err != nil {
			h.t.Errorf("read the pull request of merge call %s: %v", path, err)
			continue
		}
		if merged[number] > 0 {
			after[number] = append(after[number], fmt.Sprintf("%s %d %s", call.At.Format(time.RFC3339Nano), call.Status, call.Answer))
		}
		if call.Status == http.StatusOK {
			merged[number]++
		}
	}
	once := true
	for _, m := range staging.Members {
		once = once && merged[m.Number] == 1
	}
	h.expect("each-member-merged-by-one-call", "rehearsal-merges", nil, once && len(merged) == len(staging.Members), merged)
	h.expect("no-merge-call-after-a-member-merged", "rehearsal-merges", nil, len(after) == 0, after)
}

// rehearsalBotPosts lists the conclusions of the merge-bot check runs Dispatch created on head after
// since, in order.
func (h *mergeBotRuntime) rehearsalBotPosts(head string, since time.Time) []string {
	var posts []string
	for _, call := range h.recorder.all() {
		if call.Method != http.MethodPost || strings.SplitN(call.URL, "?", 2)[0] != runtimeRepoPath+"/check-runs" || !call.At.After(since) {
			continue
		}
		var check runtimeCheck
		if json.Unmarshal([]byte(call.Body), &check) == nil && check.Name == "merge-bot" && check.Head == head {
			posts = append(posts, check.Conclusion)
		}
	}
	return posts
}
