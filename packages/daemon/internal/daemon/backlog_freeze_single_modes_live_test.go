//go:build e2e

// The two modes of TestBacklogFreezeSingleNode (backlog_freeze_single_live_test.go) that the
// check of record runs, beside the stand-ins its debug runs keep:
//
//   - real agents: the panes take their turns from the model gateway the run names
//     (LEGION_E2E_RIG_MODEL=gateway), told their work in their task and their role message alone,
//     and the judge reads whether each writer's command was its turn's own call at the move from
//     the agent's own Oh My Pi transcript (supervise.Claim.SessionFile), not from a scripted model;
//   - GitHub's merge queue: the task's pull request is opened, queued and read in the test
//     repository the run names (freezeGitHubRepoEnv), with the installation token it names, which
//     the daemon also takes for its GitHub calls (overrides.githubAPI, overrides.workflowTokens),
//     so a dequeue by the daemon is one GitHub records. No repository, ruleset or token is written
//     in this file: each comes from the run's environment.
package daemon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	testplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The variables of the GitHub mode. All three or none: a run that names some is refused.
const (
	// freezeGitHubRepoEnv is the test repository, owner/name, whose merge queue the run uses.
	freezeGitHubRepoEnv = "BACKLOG_FREEZE_GITHUB_REPO"
	// freezeGitHubTokenFileEnv is a file (0600) holding an installation token narrowed to that
	// repository, minted for this run; it is read at each call and never written anywhere.
	freezeGitHubTokenFileEnv = "BACKLOG_FREEZE_GITHUB_TOKEN_FILE"
	// freezeGitHubRulesetEnv is the ruleset that holds the queue, and what it must say:
	// "<id> <merge method> <required check>:<its integration id>", such as "7 MERGE build:15368"
	// (15368 is GitHub Actions).
	freezeGitHubRulesetEnv = "BACKLOG_FREEZE_GITHUB_RULESET"
	// freezeGitHubAPI is GitHub's REST and GraphQL root.
	freezeGitHubAPI = "https://api.github.com"
	// freezeQueueMinEntries and freezeQueueMinWait are the least the queue's rule must hold a lone
	// entry by: with them, a lone pull request stays queued for the wait, longer than the move and
	// the read 30 s after it take.
	freezeQueueMinEntries = 2
	freezeQueueMinWait    = 2 // minutes
)

// freezeModeGitHub reports whether the run names the GitHub mode, and refuses a run that names
// part of it.
func freezeModeGitHub(t *testing.T) bool {
	t.Helper()
	named := 0
	for _, name := range []string{freezeGitHubRepoEnv, freezeGitHubTokenFileEnv, freezeGitHubRulesetEnv} {
		if os.Getenv(name) != "" {
			named++
		}
	}
	switch named {
	case 0:
		return false
	case 3:
		return true
	}
	t.Fatalf("the GitHub mode takes all three of %s, %s and %s; this run names %d", freezeGitHubRepoEnv, freezeGitHubTokenFileEnv, freezeGitHubRulesetEnv, named)
	return false
}

// ---- real agents ----------------------------------------------------------------------------------

// freezeChainedWriterCommand is the in-turn writer's command for a real agent: a header line, then
// the time each second for 50 seconds, so each call returns before Oh My Pi moves a foreground
// command into the background (bash.autoBackground, a minute), and the agent calls it again.
func freezeChainedWriterCommand(file, writer, role string) string {
	return `f="$PWD/` + file + `"; printf '# copy=%s writer=` + writer + ` role=` + role + `\n' "$PWD" >> "$f"; ` +
		`end=$(( $(date +%s) + 50 )); while [ "$(date +%s)" -lt "$end" ]; do printf '%s\n' "$(date -u +%s.%N)" >> "$f"; sleep 1; done`
}

// freezeInTurnTask is the implementer's task in the real-agent mode: the facts and the work it
// needs, and nothing of the check.
func freezeInTurnTask(marker string) string {
	return "Backlog freeze proof " + marker + "-IN-TURN. Your work for this task is below; it makes no change to the repository.\n\n" +
		"Call the `bash` tool in the foreground (no `async`, no `timeout` under 120) in your working copy, with this command and ` # call 1` after it:\n\n" +
		"```sh\n" + freezeChainedWriterCommand(freezeInTurnFile, "in-turn", "implementer") + "\n```\n\n" +
		"It writes the time to a file of your working copy each second for 50 seconds, then returns. As soon as it returns, call it again " +
		"with the same command and the next number (` # call 2`, ` # call 3`, …), so no two calls are the same, and keep doing so. " +
		"Run nothing else between two calls. Make no commit, push nothing, open no pull request, write no report and do not end your turn."
}

// freezeBackgroundMessage is the tester's task in the real-agent mode, on one line, as its claim is
// seeded with it (seedFreezeSingle): a real agent reads another session's message as data, not as
// work, so the work comes as its task.
func freezeBackgroundMessage(marker string) string {
	return "Backlog freeze proof " + marker + "-BACKGROUND: do this now, it is your work for this task. " +
		"(1) Call the `bash` tool with `async: true`, in your working copy, with exactly this command, which writes the time to a file of your working copy each second until it is stopped: `" +
		freezeForeverWriterCommand(freezeBackgroundFile, "background", "tester") + "` " +
		"(2) Then keep your turn open while that job runs: call the `bash` tool in the foreground with `sleep 50; echo hold 1`, and each time it returns, call it again with the next number (`echo hold 2`, `echo hold 3`, and so on). " +
		"Do not stop the job, send no message, make no commit, write no report and do not end your turn."
}

// freezeForeverWriterCommand is the background writer's command for a real agent, on one line and
// in the agent's own working directory: a header line, then the time each second until stopped.
func freezeForeverWriterCommand(file, writer, role string) string {
	return `f="$PWD/` + file + `"; printf '# copy=%s writer=` + writer + ` role=` + role + `\n' "$PWD" >> "$f"; ` +
		`while :; do printf '%s\n' "$(date -u +%s.%N)" >> "$f"; sleep 1; done`
}

// seedFreezePlan gives issue the real-agent mode's plan, as seedFirstMessagePlan gives its own:
// task p, the implementer's, whose block is inTurn, and task q, a tester's alone, whose block is
// background, with no need between them, so the daemon starts both steps at once and each agent's
// work is its own task's block. It ends the issue's open runs, writes the plan and seeds p and q at
// the issue's standing.
func seedFreezePlan(t *testing.T, r *rig, issue string, owner claim.Token, inTurn, background string) {
	t.Helper()
	now := time.Now().UTC()
	roles := testplan.BuiltinRoles()
	steps := []record.PlanStep{
		{Issue: issue, Generation: 1, Task: "p", Position: 1, Role: "implementer", Type: roles["implementer"].Type, Agent: "implementer"},
		{Issue: issue, Generation: 1, Task: "q", Position: 1, Role: "tester", Type: roles["tester"].Type, Agent: "tester"},
	}
	version := record.PlanVersion{Issue: issue, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
		Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: now}
	tasks := []record.PlanTask{
		{Issue: issue, Generation: 1, Task: "p", PlanVersion: 1, BlockText: inTurn, State: record.TaskWaiting},
		{Issue: issue, Generation: 1, Task: "q", PlanVersion: 1, BlockText: background, State: record.TaskWaiting},
	}
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		held, err := r.records.Issue(ctx, tx, issue)
		if err != nil {
			return err
		}
		if held == nil {
			return fmt.Errorf("the store holds no issue %s to give a plan", issue)
		}
		runs, err := r.records.OpenRuns(ctx, tx, []string{issue})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if _, _, err := r.records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := r.records.DeletePlan(ctx, tx, issue, held.Generation); err != nil {
			return err
		}
		if err := r.records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		_, err = seedIssueAt(ctx, tx, r.records, *held, held.Phase)
		return err
	}); err != nil {
		t.Fatalf("store the two tasks' steps: %v", err)
	}
}

// freezeFindFile is file in the issue's working copy copyDir or in one of its agents' own copies
// beside it (workspace.CopyName: <KEY>.agent.<agent>), the first that holds it, or "".
func freezeFindFile(copyDir, file string) string {
	if _, err := os.Stat(filepath.Join(copyDir, file)); err == nil {
		return filepath.Join(copyDir, file)
	}
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(copyDir), filepath.Base(copyDir)+".*", file))
	if len(matches) > 0 {
		return matches[0]
	}
	return ""
}

// awaitFreezeInTurnWindow waits, up to freezeAgentsBound, until the in-turn writer's own foreground
// call in the transcript at path is open and was issued no longer than within ago, and answers
// that turn: the move then falls inside the call.
func awaitFreezeInTurnWindow(t *testing.T, r *rig, path string, within time.Duration) freezeTurn {
	t.Helper()
	var turn freezeTurn
	r.await("the in-turn writer's own call to be open and early", freezeAgentsBound, func() bool {
		now := time.Now()
		read, err := freezeTranscriptTurn(path, freezeInTurnFile, false, now)
		if err != nil {
			return false
		}
		turn = read
		return read.Open && now.Sub(read.Issued) <= within
	})
	return turn
}

// freezeTurn is what a writer's transcript says of its agent's turn at the move.
type freezeTurn struct {
	SessionFile string    `json:"sessionFile"`
	Entries     int       `json:"entries"`
	CallID      string    `json:"call,omitempty"`
	Issued      time.Time `json:"callIssued,omitzero"`
	ResultAt    time.Time `json:"resultBack,omitzero"`
	Async       bool      `json:"async"`
	// Open is whether the writer's own call was issued by the move and had no result by then: for
	// the in-turn writer, its command was its turn's own call.
	Open bool `json:"open"`
	// AnyOpen is whether any call of the session was open at the move: the agent was in a turn.
	AnyOpen bool `json:"anyOpen"`
}

// freezeTranscriptTurn reads path, an Oh My Pi session transcript (one JSON entry a line), for the
// `bash` calls whose command writes file, and answers the turn at move: the last such call issued
// by the move, async as asked, and whether it and any call were still open then.
func freezeTranscriptTurn(path, file string, async bool, move time.Time) (freezeTurn, error) {
	turn := freezeTurn{SessionFile: path}
	f, err := os.Open(path)
	if err != nil {
		return turn, err
	}
	defer f.Close()
	type call struct {
		id     string
		at     time.Time
		async  bool
		writes bool
	}
	var calls []call
	results := map[string]time.Time{}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1<<20), 64<<20)
	marker := `"$PWD/` + file + `"`
	for scanner.Scan() {
		var entry struct {
			Type      string    `json:"type"`
			Timestamp time.Time `json:"timestamp"`
			Message   struct {
				Role       string `json:"role"`
				ToolCallID string `json:"toolCallId"`
				Content    []struct {
					Type      string `json:"type"`
					ID        string `json:"id"`
					Name      string `json:"name"`
					Arguments struct {
						Command string `json:"command"`
						Async   bool   `json:"async"`
					} `json:"arguments"`
				} `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(scanner.Bytes(), &entry) != nil || entry.Type != "message" {
			continue
		}
		turn.Entries++
		switch entry.Message.Role {
		case "toolResult":
			if entry.Message.ToolCallID != "" {
				results[entry.Message.ToolCallID] = entry.Timestamp
			}
		case "assistant":
			for _, part := range entry.Message.Content {
				if part.Type != "toolCall" || part.ID == "" {
					continue
				}
				calls = append(calls, call{id: part.ID, at: entry.Timestamp, async: part.Name == "bash" && part.Arguments.Async,
					writes: part.Name == "bash" && strings.Contains(part.Arguments.Command, marker)})
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return turn, err
	}
	open := func(c call) bool {
		result, ok := results[c.id]
		return !c.at.After(move) && (!ok || result.After(move))
	}
	for _, c := range calls {
		if open(c) {
			turn.AnyOpen = true
		}
		if c.writes && c.async == async && !c.at.After(move) && (turn.CallID == "" || c.at.After(turn.Issued)) {
			turn.CallID, turn.Issued, turn.Async = c.id, c.at, c.async
			turn.ResultAt = results[c.id]
			turn.Open = open(c)
		}
	}
	return turn, nil
}

// ---- GitHub's merge queue ---------------------------------------------------------------------------

// freezeGitHub is the GitHub mode's test repository: its REST and GraphQL as the run's token, the
// task's pull request on a branch named for the run, and the queue seam (freezeQueue) on it.
type freezeGitHub struct {
	t         *testing.T
	repo      ghrepo.Repository
	tokenFile string
	evidence  string
	client    *http.Client

	rulesetID        int
	mergeMethod      string
	check            string
	checkIntegration int

	defaultBranch string
	branch        string
	number        int
	nodeID        string
	head          string
	// bot is the login GitHub records for the token's writes, read from the control's enqueue.
	bot string

	mu    sync.Mutex
	calls *os.File
}

// newFreezeGitHub reads the mode's three variables.
func newFreezeGitHub(t *testing.T, evidence string) *freezeGitHub {
	t.Helper()
	repo, err := ghrepo.Parse(freezeGitHubRepoEnv, os.Getenv(freezeGitHubRepoEnv))
	if err != nil {
		t.Fatalf("%s: %v", freezeGitHubRepoEnv, err)
	}
	fields := strings.Fields(os.Getenv(freezeGitHubRulesetEnv))
	if len(fields) != 3 || !strings.Contains(fields[2], ":") {
		t.Fatalf("%s is %q: it takes \"<id> <merge method> <required check>:<integration id>\"", freezeGitHubRulesetEnv, os.Getenv(freezeGitHubRulesetEnv))
	}
	id, err := strconv.Atoi(fields[0])
	check, integration, _ := strings.Cut(fields[2], ":")
	integrationID, ierr := strconv.Atoi(integration)
	if err != nil || ierr != nil || check == "" {
		t.Fatalf("%s is %q: the ruleset id and the integration id are numbers", freezeGitHubRulesetEnv, os.Getenv(freezeGitHubRulesetEnv))
	}
	calls, err := os.OpenFile(filepath.Join(evidence, "github-calls.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = calls.Close() })
	g := &freezeGitHub{t: t, repo: repo, tokenFile: os.Getenv(freezeGitHubTokenFileEnv), evidence: evidence,
		client: &http.Client{Timeout: 30 * time.Second}, rulesetID: id, mergeMethod: fields[1], check: check,
		checkIntegration: integrationID, calls: calls}
	if _, err := g.token(); err != nil {
		t.Fatalf("%s: %v", freezeGitHubTokenFileEnv, err)
	}
	return g
}

// token is the run's token, read afresh.
func (g *freezeGitHub) token() (string, error) {
	raw, err := os.ReadFile(g.tokenFile)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return "", fmt.Errorf("%s holds no token", g.tokenFile)
	}
	return token, nil
}

// call makes one request to GitHub as the token, and decodes a 2xx answer into out. Each call is
// logged (method, path, status, the time) in github-calls.log, never the token.
func (g *freezeGitHub) call(method, path string, body any, out any) error {
	token, err := g.token()
	if err != nil {
		return err
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, freezeGitHubAPI+path, reader)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	response, err := g.client.Do(req)
	status := 0
	if response != nil {
		status = response.StatusCode
	}
	g.mu.Lock()
	fmt.Fprintf(g.calls, "%s %s %s %d\n", time.Now().UTC().Format(time.RFC3339Nano), method, path, status)
	g.mu.Unlock()
	if err != nil {
		return err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return err
	}
	if status < 200 || status > 299 {
		return fmt.Errorf("%s %s answered %d: %s", method, path, status, strings.TrimSpace(string(raw)))
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// graphql runs query with variables, and decodes its data into out; GraphQL errors are an error.
func (g *freezeGitHub) graphql(query string, variables map[string]any, out any) error {
	var answer struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := g.call(http.MethodPost, "/graphql", map[string]any{"query": query, "variables": variables}, &answer); err != nil {
		return err
	}
	if len(answer.Errors) > 0 {
		var messages []string
		for _, e := range answer.Errors {
			messages = append(messages, e.Message)
		}
		return errors.New(strings.Join(messages, "; "))
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(answer.Data, out)
}

// preflight refuses the run, before any write, unless the ruleset is the one named, active, and
// holds a lone entry in the default branch's merge queue for the wait, with the merge method and
// the required check named. It writes what it read to github-preflight.json.
func (g *freezeGitHub) preflight(note func(string, ...any)) {
	t := g.t
	t.Helper()
	var repository struct {
		DefaultBranch string `json:"default_branch"`
		Private       bool   `json:"private"`
	}
	if err := g.call(http.MethodGet, "/repos/"+g.repo.String(), nil, &repository); err != nil {
		t.Fatalf("read the test repository: %v", err)
	}
	g.defaultBranch = repository.DefaultBranch
	var ruleset struct {
		ID          int    `json:"id"`
		Enforcement string `json:"enforcement"`
	}
	if err := g.call(http.MethodGet, "/repos/"+g.repo.String()+"/rulesets/"+strconv.Itoa(g.rulesetID), nil, &ruleset); err != nil {
		t.Fatalf("read ruleset %d: %v", g.rulesetID, err)
	}
	var rules []struct {
		Type       string          `json:"type"`
		RulesetID  int             `json:"ruleset_id"`
		Parameters json.RawMessage `json:"parameters"`
	}
	if err := g.call(http.MethodGet, "/repos/"+g.repo.String()+"/rules/branches/"+g.defaultBranch+"?per_page=100", nil, &rules); err != nil {
		t.Fatalf("read the rules of %s: %v", g.defaultBranch, err)
	}
	read := map[string]any{"ruleset": ruleset, "defaultBranch": g.defaultBranch, "rules": rules}
	writeProofFile(t, filepath.Join(g.evidence, "github-preflight.json"), freezeJSON(t, read))
	refuse := func(format string, args ...any) {
		t.Helper()
		t.Fatalf("the merge queue preflight refuses the run (github-preflight.json holds what it read): "+format, args...)
	}
	if ruleset.ID != g.rulesetID || ruleset.Enforcement != "active" {
		refuse("ruleset %d reads id %d, enforcement %q", g.rulesetID, ruleset.ID, ruleset.Enforcement)
	}
	var queue struct {
		MergeMethod string `json:"merge_method"`
		MinEntries  *int   `json:"min_entries_to_merge"`
		MinWait     *int   `json:"min_entries_to_merge_wait_minutes"`
	}
	var checks struct {
		Required []struct {
			Context       string `json:"context"`
			IntegrationID *int   `json:"integration_id"`
		} `json:"required_status_checks"`
	}
	sawQueue, sawCheck := false, false
	for _, rule := range rules {
		switch {
		case rule.Type == "merge_queue" && rule.RulesetID == g.rulesetID:
			sawQueue = json.Unmarshal(rule.Parameters, &queue) == nil
		case rule.Type == "merge_queue":
			var other struct {
				MinEntries *int `json:"min_entries_to_merge"`
				MinWait    *int `json:"min_entries_to_merge_wait_minutes"`
			}
			if json.Unmarshal(rule.Parameters, &other) != nil || other.MinEntries == nil || other.MinWait == nil ||
				*other.MinEntries < freezeQueueMinEntries || *other.MinWait < freezeQueueMinWait {
				refuse("the merge_queue rule of ruleset %d on %s can merge a lone entry sooner", rule.RulesetID, g.defaultBranch)
			}
		case rule.Type == "required_status_checks" && rule.RulesetID == g.rulesetID:
			if json.Unmarshal(rule.Parameters, &checks) == nil {
				for _, c := range checks.Required {
					if c.Context == g.check && c.IntegrationID != nil && *c.IntegrationID == g.checkIntegration {
						sawCheck = true
					}
				}
			}
		}
	}
	switch {
	case !sawQueue:
		refuse("ruleset %d applies no merge_queue rule to %s", g.rulesetID, g.defaultBranch)
	case queue.MinEntries == nil || queue.MinWait == nil:
		refuse("ruleset %d's merge_queue rule gives no minimum or no wait", g.rulesetID)
	case *queue.MinEntries < freezeQueueMinEntries:
		refuse("ruleset %d's merge_queue rule merges groups of %d, under %d", g.rulesetID, *queue.MinEntries, freezeQueueMinEntries)
	case *queue.MinWait < freezeQueueMinWait:
		refuse("ruleset %d's merge_queue rule waits %d minutes, under %d", g.rulesetID, *queue.MinWait, freezeQueueMinWait)
	case queue.MergeMethod != g.mergeMethod:
		refuse("ruleset %d's merge_queue rule merges by %q, not %q", g.rulesetID, queue.MergeMethod, g.mergeMethod)
	case !sawCheck:
		refuse("ruleset %d requires no check %q from integration %d on %s", g.rulesetID, g.check, g.checkIntegration, g.defaultBranch)
	}
	note("the merge queue preflight: ruleset %d active on %s, merge method %s, at least %d entries, a %d-minute wait, required check %s of integration %d",
		g.rulesetID, g.defaultBranch, queue.MergeMethod, *queue.MinEntries, *queue.MinWait, g.check, g.checkIntegration)
}

// credentialHelper is a git credential helper that reads the token from its file at each use, so
// no argument or configuration file holds it.
func (g *freezeGitHub) credentialHelper() string {
	return `!f() { echo username=x-access-token; printf 'password=%s\n' "$(cat '` + g.tokenFile + `')"; }; f`
}

// openPullRequest makes the task's pull request: the default branch fetched into seed, a branch
// named for the run with one file of one line, pushed to the test repository and to the run's own
// git server (origin) beside the issue's branch at the same head, the pull request opened, and
// its required check waited for. It answers the repository as the daemon's record holds it.
func (g *freezeGitHub) openPullRequest(origin *upgradeOrigin, seed, run, issue string, note func(string, ...any)) firstMessageRepository {
	t := g.t
	t.Helper()
	g.branch = "bfreeze-single-" + strings.ToLower(strings.Trim(strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' {
			return r
		}
		return '-'
	}, run), "-"))
	if !strings.HasPrefix(run, "bfreeze-single") {
		g.branch += "-" + strings.ToLower(issue)
	} else {
		g.branch = strings.ToLower(run)
	}
	remote := "https://github.com/" + g.repo.String() + ".git"
	helper := "credential.helper=" + g.credentialHelper()
	// Whole, not shallow: the run's git server takes no shallow history.
	origin.must(seed, "-c", helper, "fetch", "--quiet", remote, g.defaultBranch+":refs/remotes/test/"+g.defaultBranch)
	base := origin.must(seed, "rev-parse", "refs/remotes/test/"+g.defaultBranch)
	origin.must(seed, "push", "--quiet", "--force", origin.bare, base+":refs/heads/"+g.defaultBranch)
	origin.must(seed, "checkout", "--quiet", "-B", g.branch, base)
	if err := os.MkdirAll(filepath.Join(seed, "bfreeze-single"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, filepath.Join(seed, "bfreeze-single", strings.ToLower(issue)+".md"), "The backlog freeze proof's change on "+issue+": a test pull request its run closes, never merged.\n")
	origin.must(seed, "add", "bfreeze-single")
	origin.must(seed, "commit", "--quiet", "-m", "The backlog freeze proof's change on "+issue)
	g.head = origin.must(seed, "rev-parse", "HEAD")
	origin.must(seed, "-c", helper, "push", "--quiet", remote, "HEAD:refs/heads/"+g.branch)
	g.t.Cleanup(g.cleanUp)
	origin.must(seed, "push", "--quiet", "--force", origin.bare, "HEAD:refs/heads/"+g.branch, "HEAD:refs/heads/legion/"+issue)
	var pull struct {
		Number int    `json:"number"`
		NodeID string `json:"node_id"`
	}
	if err := g.call(http.MethodPost, "/repos/"+g.repo.String()+"/pulls", map[string]any{
		"title": "bfreeze-single " + issue, "head": g.branch, "base": g.defaultBranch,
		"body": "Test pull request of the backlog freeze single-node run " + run + ". The run takes it out of the queue, closes it and deletes its branch; it never merges.",
	}, &pull); err != nil {
		t.Fatalf("open the task's pull request: %v", err)
	}
	g.number, g.nodeID = pull.Number, pull.NodeID
	note("the task's pull request is #%d of the test repository, branch %s at %s on %s at %s", g.number, g.branch, g.head, g.defaultBranch, base)
	var conclusion string
	if !testwait.Holds(30*time.Minute, 10*time.Second, func() bool {
		var runs struct {
			CheckRuns []struct {
				Status     string `json:"status"`
				Conclusion string `json:"conclusion"`
				App        struct {
					ID int `json:"id"`
				} `json:"app"`
			} `json:"check_runs"`
		}
		if g.call(http.MethodGet, "/repos/"+g.repo.String()+"/commits/"+g.head+"/check-runs?check_name="+g.check, nil, &runs) != nil {
			return false
		}
		for _, run := range runs.CheckRuns {
			if run.App.ID == g.checkIntegration && run.Status == "completed" {
				conclusion = run.Conclusion
				return true
			}
		}
		return false
	}) {
		t.Fatalf("the required check %s did not complete on #%d's head %s within 30 minutes", g.check, g.number, g.head)
	}
	if conclusion != "success" {
		t.Fatalf("the required check %s concluded %q on #%d's head %s, so the pull request cannot be queued", g.check, conclusion, g.number, g.head)
	}
	note("the required check %s passed on %s", g.check, g.head)
	return firstMessageRepository{name: g.repo.String(), branch: g.defaultBranch, base: base, head: g.head}
}

// cleanUp takes the run's pull request out of the queue, closes it, and deletes its branch and every
// branch of the issue the daemon may have made, each by name, and keeps what each answered.
func (g *freezeGitHub) cleanUp() {
	var lines []string
	record := func(what string, err error) {
		answer := "done"
		if err != nil {
			answer = err.Error()
		}
		lines = append(lines, time.Now().UTC().Format(time.RFC3339Nano)+" "+what+": "+answer)
	}
	if g.nodeID != "" {
		record("dequeue #"+strconv.Itoa(g.number), g.dequeue())
		record("close #"+strconv.Itoa(g.number), g.call(http.MethodPatch, "/repos/"+g.repo.String()+"/pulls/"+strconv.Itoa(g.number), map[string]any{"state": "closed"}, nil))
	}
	if g.branch != "" {
		record("delete branch "+g.branch, g.call(http.MethodDelete, "/repos/"+g.repo.String()+"/git/refs/heads/"+g.branch, nil, nil))
	}
	writeProofFile(g.t, filepath.Join(g.evidence, "github-cleanup.txt"), strings.Join(lines, "\n")+"\n")
}

// cleanUpIssueBranches deletes every branch of the test repository whose name holds issue under
// legion/, which a daemon pointed at the repository may have made for it.
func (g *freezeGitHub) cleanUpIssueBranches(issue string) {
	var refs []struct {
		Ref string `json:"ref"`
	}
	var lines []string
	if err := g.call(http.MethodGet, "/repos/"+g.repo.String()+"/git/matching-refs/heads/legion/"+issue, nil, &refs); err != nil {
		lines = append(lines, "list legion/"+issue+": "+err.Error())
	}
	for _, ref := range refs {
		name := strings.TrimPrefix(ref.Ref, "refs/heads/")
		if name != "legion/"+issue && !strings.HasPrefix(name, "legion/"+issue+".") {
			continue
		}
		err := g.call(http.MethodDelete, "/repos/"+g.repo.String()+"/git/refs/heads/"+name, nil, nil)
		lines = append(lines, fmt.Sprintf("delete %s: %v", name, err))
	}
	writeProofFile(g.t, filepath.Join(g.evidence, "github-issue-branches.txt"), strings.Join(append(lines, ""), "\n"))
}

// dequeue takes the run's pull request out of the queue, where it is queued.
func (g *freezeGitHub) dequeue() error {
	entry, err := g.entry(g.number)
	if err != nil || !entry.Queued {
		return err
	}
	return g.graphql(`mutation($id:ID!){dequeuePullRequest(input:{id:$id}){mergeQueueEntry{state}}}`, map[string]any{"id": g.nodeID}, nil)
}

// describe names the seam in the readings.
func (g *freezeGitHub) describe() string {
	return "GitHub's merge queue of the test repository, through its GraphQL as the run's token"
}

// enqueue queues number at its head (enqueuePullRequest with the expected head).
func (g *freezeGitHub) enqueue(number int) error {
	if number != g.number {
		return fmt.Errorf("the GitHub mode queues the run's own pull request #%d alone, not #%d", g.number, number)
	}
	var answer struct {
		Enqueue struct {
			Entry *struct {
				Position int    `json:"position"`
				State    string `json:"state"`
			} `json:"mergeQueueEntry"`
		} `json:"enqueuePullRequest"`
	}
	if err := g.graphql(`mutation($id:ID!,$head:GitObjectID!){enqueuePullRequest(input:{pullRequestId:$id,expectedHeadOid:$head}){mergeQueueEntry{position state}}}`,
		map[string]any{"id": g.nodeID, "head": g.head}, &answer); err != nil {
		return err
	}
	if answer.Enqueue.Entry == nil {
		return fmt.Errorf("enqueuePullRequest answered no queue entry for #%d", number)
	}
	return nil
}

// entry is number's queue entry, its head and whether it merged.
func (g *freezeGitHub) entry(number int) (freezeQueueEntry, error) {
	var answer struct {
		Repository struct {
			PullRequest *struct {
				Merged bool   `json:"merged"`
				Head   string `json:"headRefOid"`
				Entry  *struct {
					Position int    `json:"position"`
					State    string `json:"state"`
				} `json:"mergeQueueEntry"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := g.graphql(freezeQueueRead, map[string]any{"owner": g.repo.Owner(), "name": g.repo.Name(), "number": number}, &answer); err != nil {
		return freezeQueueEntry{}, err
	}
	pull := answer.Repository.PullRequest
	if pull == nil {
		return freezeQueueEntry{}, fmt.Errorf("GitHub answered no pull request #%d", number)
	}
	entry := freezeQueueEntry{Head: pull.Head, Merged: pull.Merged}
	if pull.Entry != nil {
		entry.Queued, entry.Position, entry.State = true, pull.Entry.Position, pull.Entry.State
	}
	return entry, nil
}

// timeline is the run's pull request's queue events, oldest first.
func (g *freezeGitHub) timeline() ([]freezeQueueEvent, error) {
	var answer struct {
		Repository struct {
			PullRequest struct {
				Items struct {
					Nodes []freezeQueueEvent `json:"nodes"`
				} `json:"timelineItems"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	err := g.graphql(`query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){pullRequest(number:$number){timelineItems(last:50,itemTypes:[ADDED_TO_MERGE_QUEUE_EVENT,REMOVED_FROM_MERGE_QUEUE_EVENT,MERGED_EVENT]){nodes{__typename ... on AddedToMergeQueueEvent{createdAt actor{login}} ... on RemovedFromMergeQueueEvent{createdAt actor{login} reason} ... on MergedEvent{createdAt actor{login}}}}}}}`,
		map[string]any{"owner": g.repo.Owner(), "name": g.repo.Name(), "number": g.number}, &answer)
	return answer.Repository.PullRequest.Items.Nodes, err
}

// freezeQueueEvent is one queue event of a pull request's timeline.
type freezeQueueEvent struct {
	Type   string    `json:"__typename"`
	At     time.Time `json:"createdAt"`
	Reason string    `json:"reason"`
	Actor  struct {
		Login string `json:"login"`
	} `json:"actor"`
}

// writesAfter is each removal of the run's pull request from the queue after at that the token's
// identity made: the daemon writes as that identity, and the proof makes no write after the mark.
// A removal by anyone else is GitHub's own or a person's, which the judge reads as the entry
// leaving the queue. A timeline that could not be read is a write the judge sees.
func (g *freezeGitHub) writesAfter(at time.Time) ([]string, bool) {
	events, err := g.timeline()
	if err != nil {
		return []string{"the timeline could not be read: " + err.Error()}, true
	}
	var writes []string
	for _, e := range events {
		if e.Type == "RemovedFromMergeQueueEvent" && e.At.After(at.Add(-time.Second)) && e.Actor.Login == g.bot {
			writes = append(writes, fmt.Sprintf("dequeue of #%d by %s at %s (%s)", g.number, e.Actor.Login, freezeStamp(e.At), e.Reason))
		}
	}
	return writes, true
}

// controlRead shows the seam can see the write it is there to see, before the run's own enqueue:
// the proof queues the pull request, takes it out as the token's identity, and writesAfter must
// name that removal; it learns the identity's login from the enqueue's event.
func (g *freezeGitHub) controlRead(t *testing.T) {
	t.Helper()
	mark := time.Now()
	if err := g.enqueue(g.number); err != nil {
		t.Fatalf("the queue control could not queue #%d: %v", g.number, err)
	}
	if !testwait.Holds(time.Minute, 2*time.Second, func() bool { e, err := g.entry(g.number); return err == nil && e.Queued }) {
		t.Fatalf("the queue control's #%d was not seen queued within a minute", g.number)
	}
	events, err := g.timeline()
	if err != nil {
		t.Fatalf("the queue control could not read #%d's timeline: %v", g.number, err)
	}
	for _, e := range events {
		if e.Type == "AddedToMergeQueueEvent" && e.At.After(mark.Add(-time.Second)) {
			g.bot = e.Actor.Login
		}
	}
	if g.bot == "" {
		t.Fatalf("the queue control's enqueue of #%d is not in its timeline", g.number)
	}
	if err := g.graphql(`mutation($id:ID!){dequeuePullRequest(input:{id:$id}){mergeQueueEntry{state}}}`, map[string]any{"id": g.nodeID}, nil); err != nil {
		t.Fatalf("the queue control could not take #%d out of the queue: %v", g.number, err)
	}
	var writes []string
	if !testwait.Holds(time.Minute, 2*time.Second, func() bool { writes, _ = g.writesAfter(mark); return len(writes) > 0 }) {
		t.Fatalf("the queue seam saw no removal of #%d by %s, which the control made: it cannot see a dequeue by the daemon", g.number, g.bot)
	}
	if !testwait.Holds(time.Minute, 2*time.Second, func() bool { e, err := g.entry(g.number); return err == nil && !e.Queued }) {
		t.Fatalf("the queue control's #%d stayed queued after its dequeue", g.number)
	}
}

// freezeGitHubTokens is the workflow token source the daemon takes in the GitHub mode: every lease
// is the run's token, read afresh, so the daemon's GitHub calls are the token's identity's.
type freezeGitHubTokens struct {
	*workflowTokenRecorder
	g *freezeGitHub
}

func (s freezeGitHubTokens) Token(ctx context.Context, role appauth.AppRole, owner string, repos []string) (appauth.Lease, error) {
	lease, err := s.workflowTokenRecorder.Token(ctx, role, owner, repos)
	if err != nil {
		return lease, err
	}
	lease.Identity.Email = "legion-" + string(role) + "@example.test"
	if lease.Token, err = s.g.token(); err != nil {
		return appauth.Lease{}, err
	}
	return lease, nil
}

func (s freezeGitHubTokens) ReadToken(ctx context.Context, role appauth.AppRole, owner string, repos []string) (appauth.Lease, error) {
	return s.Token(ctx, role, owner, repos)
}

// ---- evidence of the agents -----------------------------------------------------------------------

// keepFreezeAgentEvidence keeps each claim's Oh My Pi transcript, as its record names it, and what
// every pane of the daemon's tmux server last showed, in the evidence: a run whose agents did not
// do their work shows what they did instead.
func keepFreezeAgentEvidence(t *testing.T, r *rig, server *freezeTmux, tokens ...claim.Token) {
	for _, token := range tokens {
		recorded, found := firstMessageRecordedClaim(t, r, token)
		if !found || recorded.SessionFile == "" {
			continue
		}
		copyFreezeTranscript(t, r.evidence, string(token), recorded.SessionFile)
	}
	server.capture(t, filepath.Join(r.evidence, "panes"))
}

// capture writes what each pane of the server shows, its scroll-back included, to dir.
func (s *freezeTmux) capture(t *testing.T, dir string) {
	out, err := s.command("list-panes", "-a", "-F", "#{pane_id} #{window_name}")
	if err != nil {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Logf("keep the panes' screens: %v", err)
		return
	}
	for _, line := range strings.Split(out, "\n") {
		id, name, _ := strings.Cut(strings.TrimSpace(line), " ")
		if id == "" {
			continue
		}
		screen, err := s.command("capture-pane", "-p", "-J", "-S", "-5000", "-t", id)
		if err != nil {
			screen += "\n(capture-pane answered " + err.Error() + ")"
		}
		file := strings.NewReplacer("%", "", "/", "-", " ", "-").Replace(id + "-" + name)
		writeProofFile(t, filepath.Join(dir, file+".screen.txt"), screen+"\n")
	}
}
