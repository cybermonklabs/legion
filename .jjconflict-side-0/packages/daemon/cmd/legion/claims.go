package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/api"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func newClaimsCommand(stdout, stderr io.Writer) *cobra.Command {
	return clicmd.Group(&cobra.Command{Use: "claims", Short: "the operator's hand on the daemon's claims"},
		claimsCommand("spawn", "create a claim on a role of an issue and launch it", claimsSpawn, stdout, stderr),
		claimsCommand("deliver", "give a claim a task", claimsDeliver, stdout, stderr),
		claimsCommand("suspend", "suspend a claim, once the turn its agent is in ends", claimsSuspend, stdout, stderr),
		claimsCommand("resume", "resume a suspended claim", claimRequest("resume"), stdout, stderr),
		claimsCommand("stop", "stop a claim's agent", claimRequest("stop"), stdout, stderr),
		claimsCommand("retry", "retry a failed claim, or every failed claim; a claim with no process whose launch waits its paced turn launches now", claimsRetry, stdout, stderr),
		claimsCommand("compact", "compact a claim's Oh My Pi session and send it the task it owes again", claimsCompact, stdout, stderr),
		claimsCommand("forget-session", "clear a stopped claim's recorded session", claimsForgetSession, stdout, stderr),
		claimsCommand("release-names", "free the names of a claim's other sessions once the secrets broker carries nothing of them", claimsReleaseNames, stdout, stderr),
		claimsCommand("close", "close a tree no workflow issue backs, through its root claim", claimRequest("close"), stdout, stderr),
		claimsCommand("list", "print shown claims, or every claim of one issue", claimsList, stdout, stderr),
	)
}

func claimsCommand(sub, short string, declare func(c *claimsCall) clicmd.Action, stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{Use: sub, Short: short, Args: clicmd.NoArguments}
	cmd.RunE = clicmd.Runs(declare(newClaimsCall(cmd, stdout, stderr)))
	return cmd
}

const claimsRoute = "/legion/v1/operator/claims"

func claimsPagePath(after legionclaim.Token) string {
	query := url.Values{"limit": {strconv.Itoa(store.ClaimsPageLimit)}}
	if after != "" {
		query.Set("after", string(after))
	}
	return claimsRoute + "?" + query.Encode()
}

func claimPages(get func(path string) ([]byte, bool), read func(page int, answer []byte) (next string, err error)) (bool, error) {
	for page, after := 0, ""; ; page++ {
		answer, ok := get(claimsPagePath(legionclaim.Token(after)))
		if !ok {
			return false, nil
		}
		next, err := read(page, answer)
		if err != nil {
			return true, err
		}
		if next == "" {
			return true, nil
		}
		after = next
	}
}

func everyClaimPaged(get func(path string) ([]byte, bool), decode func([]byte, any) error) (api.OperatorClaims, bool, error) {
	var whole api.OperatorClaims
	ok, err := claimPages(get, func(page int, answer []byte) (string, error) {
		var list api.OperatorClaims
		if err := decode(answer, &list); err != nil {
			return "", err
		}
		whole.Claims = append(whole.Claims, list.Claims...)
		if page == 0 {
			whole.PodUpdateRounds = list.PodUpdateRounds
		}
		return list.Next, nil
	})
	if !ok || err != nil {
		return api.OperatorClaims{}, ok, err
	}
	return whole, true, nil
}

type servedClaimsPage struct {
	Claims          []json.RawMessage `json:"claims"`
	PodUpdateRounds json.RawMessage   `json:"pod_update_rounds"`
	Next            string            `json:"next,omitempty"`
}

func everyClaimServed(get func(path string) ([]byte, bool)) ([]byte, bool, error) {
	var first []byte
	var whole servedClaimsPage
	pages := 0
	ok, err := claimPages(get, func(page int, answer []byte) (string, error) {
		var list servedClaimsPage
		if err := json.Unmarshal(answer, &list); err != nil {
			return "", err
		}
		if page == 0 {
			first, whole.PodUpdateRounds = answer, list.PodUpdateRounds
		}
		whole.Claims = append(whole.Claims, list.Claims...)
		pages = page + 1
		return list.Next, nil
	})
	if !ok || err != nil {
		return nil, ok, err
	}
	if pages == 1 {
		return first, true, nil
	}
	answer, err := json.Marshal(whole)
	if err != nil {
		return nil, true, err
	}
	return append(answer, '\n'), true, nil
}

func (c *claimsCall) listPage(ctx context.Context, op clicmd.Operator) func(path string) ([]byte, bool) {
	return func(path string) ([]byte, bool) {
		_, answer, ok := c.request(ctx, op, http.MethodGet, path, nil)
		return answer, ok
	}
}

func (c *claimsCall) everyClaim(ctx context.Context, op clicmd.Operator) (api.OperatorClaims, bool) {
	whole, ok, err := everyClaimPaged(c.listPage(ctx, op), decodeAnswer)
	if err != nil {
		c.unreadList(op, err)
		return api.OperatorClaims{}, false
	}
	return whole, ok
}

func (c *claimsCall) everyClaimAsServed(ctx context.Context, op clicmd.Operator) ([]byte, bool) {
	answer, ok, err := everyClaimServed(c.listPage(ctx, op))
	if err != nil {
		c.unreadList(op, err)
		return nil, false
	}
	return answer, ok
}

func (c *claimsCall) unreadList(op clicmd.Operator, err error) {
	_, _ = fmt.Fprintf(c.stderr, "%s: read the answer %s served: %v\n", c.name(), redact.URL(op.Base+claimsRoute), err)
}

type claimsCall struct {
	*operatorCall
	asJSON *bool
}

func newClaimsCall(cmd *cobra.Command, stdout, stderr io.Writer) *claimsCall {
	c := newOperatorCall(cmd, "file holding the operator bearer the daemon's operator_token_file names (required)", stdout, stderr)
	c.withWait("how long the whole command may take before it refuses with what it was waiting for")
	return &claimsCall{operatorCall: c, asJSON: c.flags.Bool("json", false, "print the daemon's answer as it served it")}
}

func (c *claimsCall) check(required ...string) (code int, ok bool) {
	return c.operatorCall.check(append([]string{"operator-token-file"}, required...)...)
}

func (c *claimsCall) send(ctx context.Context, op clicmd.Operator, method, path string, body any, print func(io.Writer, []byte) error) int {
	return c.operatorCall.send(ctx, op, method, claimsRoute+path, body, c.printer(print))
}

func (c *claimsCall) printer(print func(io.Writer, []byte) error) func(io.Writer, []byte) error {
	if *c.asJSON {
		return writeAnswer
	}
	return print
}

func writeAnswer(w io.Writer, answer []byte) error {
	_, err := w.Write(answer)
	return err
}

func decodeAnswer(answer []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(answer))
	decoder.DisallowUnknownFields()
	return decoder.Decode(into)
}

func printClaim(w io.Writer, answer []byte) error {
	var c api.OperatorClaim
	if err := decodeAnswer(answer, &c); err != nil {
		return err
	}
	writeClaimLine(w, c)
	if c.PhaseNotRestarted != "" {
		fmt.Fprintln(w, c.PhaseNotRestarted)
	}
	return nil
}

func writeClaims(w io.Writer, list api.OperatorClaims) {
	for _, c := range list.Claims {
		writeClaimLine(w, c)
	}
	fmt.Fprintln(w, podUpdateRoundsLine(list.PodUpdateRounds))
}

func podUpdateRoundsLine(rounds *api.PodUpdateRounds) string {
	if rounds == nil {
		return "pod update rounds: this daemon does not report them; it is older than this binary"
	}
	if !rounds.Swept {
		return "pod update rounds: the daemon has not swept yet"
	}
	return fmt.Sprintf("pod update rounds: max open %s, %s a minute; %s; %s; %s",
		limitOrNoLimit(rounds.MaxOpenRounds), limitOrNoLimit(rounds.RoundsPerMinute),
		issuesOrNone("in a round", rounds.InRound),
		issuesOrNone("waiting on the open-round limit", rounds.WaitingOnMaxOpenRounds),
		issuesOrNone("waiting on the limit a minute", rounds.WaitingOnRoundsPerMinute))
}

func limitOrNoLimit(limit *int) string {
	if limit == nil {
		return "no limit"
	}
	return strconv.Itoa(*limit)
}

const namedIssueCap = 20

func issuesOrNone(name string, issues []string) string {
	if len(issues) == 0 {
		return name + ": none"
	}
	named := issues
	if len(named) > namedIssueCap {
		named = append(slices.Clone(named[:namedIssueCap]), fmt.Sprintf("and %d more", len(issues)-namedIssueCap))
	}
	return fmt.Sprintf("%s: %d — %s", name, len(issues), strings.Join(named, ", "))
}

func writeClaimLine(w io.Writer, c api.OperatorClaim) {
	fmt.Fprintf(w, "%s %s %s %s %s %d %d %s %s %s %s\n", c.Token, c.Role, c.Issue, claimStateWord(c), orNone(claimCauseWord(c)),
		c.Generation, c.PluginContract,
		orNone(c.UpdateRound), quotedOrNone(c.UpdateHead), quotedOrNone(openCallWord(c.Step)), quotedOrNone(c.LeakCheckCause))
}

func openCallWord(step *api.StepView) string {
	if step == nil || step.StartedAt == nil || step.EndedAt != nil {
		return ""
	}
	return fmt.Sprintf("%s %s since %s", step.Tool, step.CallID, step.StartedAt.UTC().Format(time.RFC3339))
}

func claimStateWord(c api.OperatorClaim) string {
	if c.State != string(supervise.StateSuspended) {
		return c.State
	}
	switch supervise.SuspendSource(c.SuspendedBy) {
	case supervise.SuspendedByReleased, supervise.SuspendedByProjectRelease, supervise.SuspendedByController:
		return c.State + ":" + c.SuspendedBy
	}
	return c.State
}

func claimCauseWord(c api.OperatorClaim) string {
	if c.Failure == nil {
		return ""
	}
	return string(c.Failure.Cause)
}

func orNone(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

func quotedOrNone(value string) string {
	if value == "" {
		return "-"
	}
	return strconv.Quote(value)
}

func claimsSpawn(c *claimsCall) clicmd.Action {
	tree := c.flags.String("tree", "", "issue key of the tree's root (required)")
	issue := c.flags.String("issue", "", "issue key the claim is on (required)")
	role := c.flags.String("role", "", "role the claim holds on the issue (required)")
	promptFile := c.flags.String("prompt-file", "", "file holding an operator role-prompt override")
	task := c.flags.String("task", "", "the claim's first task, sent once its agent is ready")
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check("tree", "issue", "role"); !ok {
			return code
		}
		op, ok := c.connect()
		if !ok {
			return 1
		}
		prompt := ""
		if *promptFile != "" {
			body, err := os.ReadFile(*promptFile)
			if err != nil {
				fmt.Fprintf(c.stderr, "%s: read the role prompt: %v\n", c.name(), err)
				return 1
			}
			prompt = string(body)
		}
		return c.send(ctx, op, http.MethodPost, "", api.SpawnRequest{
			Tree: *tree, Issue: *issue, Role: legionclaim.Role(*role), Prompt: prompt, Task: *task,
		}, printClaim)
	}
}

func claimsDeliver(c *claimsCall) clicmd.Action {
	token := c.flags.String("claim", "", "the claim's token (required)")
	task := c.flags.String("task", "", "the task (required)")
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check("claim", "task"); !ok {
			return code
		}
		op, ok := c.connect()
		if !ok {
			return 1
		}
		return c.send(ctx, op, http.MethodPost, "/"+url.PathEscape(*token)+"/deliver", api.DeliverRequest{Task: *task}, printClaim)
	}
}

func claimRequest(request string) func(c *claimsCall) clicmd.Action {
	return func(c *claimsCall) clicmd.Action {
		token := c.flags.String("claim", "", "the claim's token (required)")
		return func(ctx context.Context, _ []string) int {
			if code, ok := c.check("claim"); !ok {
				return code
			}
			op, ok := c.connect()
			if !ok {
				return 1
			}
			return c.send(ctx, op, http.MethodPost, "/"+url.PathEscape(*token)+"/"+request, nil, printClaim)
		}
	}
}

func claimsForgetSession(c *claimsCall) clicmd.Action {
	token := c.flags.String("claim", "", "the claim's token (required)")
	session := c.flags.String("session", "", "the claim's recorded session to abandon (required)")
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check("claim", "session"); !ok {
			return code
		}
		op, ok := c.connect()
		if !ok {
			return 1
		}
		return c.send(ctx, op, http.MethodPost, "/"+url.PathEscape(*token)+"/forget-session",
			api.ForgetSessionRequest{Session: *session}, printClaim)
	}
}

func claimsReleaseNames(c *claimsCall) clicmd.Action {
	token := c.flags.String("claim", "", "the claim's token (required)")
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check("claim"); !ok {
			return code
		}
		op, ok := c.connect()
		if !ok {
			return 1
		}
		return c.send(ctx, op, http.MethodPost, "/"+url.PathEscape(*token)+"/release-names", nil, printReleasedNames)
	}
}

func printReleasedNames(w io.Writer, answer []byte) error {
	var released api.ReleasedNames
	if err := decodeAnswer(answer, &released); err != nil {
		return err
	}
	line := fmt.Sprintf("%s: freed %d names of its other sessions; %s", released.Claim, len(released.Freed), released.Checked)
	if released.Abandoned != "" {
		line += "; the abandoned session " + released.Abandoned + " is marked released"
	}
	_, err := fmt.Fprintln(w, line)
	return err
}

func claimsCompact(c *claimsCall) clicmd.Action {
	token := c.flags.String("claim", "", "the claim's token (required)")
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check("claim"); !ok {
			return code
		}
		op, ok := c.connect()
		if !ok {
			return 1
		}
		return c.send(ctx, op, http.MethodPost, "/"+url.PathEscape(*token)+"/compact", nil, printCompaction)
	}
}

func printCompaction(w io.Writer, answer []byte) error {
	var compaction api.CompactResponse
	if err := decodeAnswer(answer, &compaction); err != nil {
		return err
	}
	if compaction.Compacted {
		_, err := fmt.Fprintln(w, "compacted; whatever task the claim owed has gone again")
		return err
	}
	_, err := fmt.Fprintf(w, "not compacted: %s; whatever task the claim owed has gone again\n", orNone(compaction.Reason))
	return err
}

func claimsRetry(c *claimsCall) clicmd.Action {
	token := c.flags.String("claim", "", "the claim's token (this, or --failed)")
	failed := c.flags.Bool("failed", false, "retry every claim the daemon holds failed")
	fresh := c.flags.Bool("fresh-session", false, "start the claim's agent in a new session rather than resuming the recorded one")
	return func(ctx context.Context, _ []string) int { return c.retry(ctx, *token, *failed, *fresh) }
}

func (c *claimsCall) retry(ctx context.Context, token string, failed, fresh bool) int {
	if code, ok := c.check(); !ok {
		return code
	}
	if (token == "") != failed {
		if failed {
			return clicmd.Refuse(c.cmd, "--claim and --failed each name what to retry; give one")
		}
		return clicmd.Refuse(c.cmd, "--claim is required, or --failed")
	}
	op, ok := c.connect()
	if !ok {
		return 1
	}
	var retry any
	if fresh {
		retry = api.RetryRequest{FreshSession: true}
	}
	if !failed {
		return c.send(ctx, op, http.MethodPost, "/"+url.PathEscape(token)+"/retry", retry, printClaim)
	}
	list, ok := c.everyClaim(ctx, op)
	if !ok {
		return 1
	}
	code := 0
	for _, held := range list.Claims {
		if supervise.ClaimState(held.State) != supervise.StateFailed {
			continue
		}
		if c.send(ctx, op, http.MethodPost, "/"+url.PathEscape(string(held.Token))+"/retry", retry, printClaim) != 0 {
			fmt.Fprintf(c.stderr, "%s: %s was not retried\n", c.name(), held.Token)
			code = 1
		}
	}
	return code
}

const suspendPoll = 250 * time.Millisecond

func claimsSuspend(c *claimsCall) clicmd.Action {
	token := c.flags.String("claim", "", "the claim's token (required)")
	return func(ctx context.Context, _ []string) int { return c.suspend(ctx, *token) }
}

func (c *claimsCall) suspend(ctx context.Context, token string) int {
	if code, ok := c.check("claim"); !ok {
		return code
	}
	op, ok := c.connect()
	if !ok {
		return 1
	}
	path := claimsRoute + "/" + url.PathEscape(token) + "/suspend"
	status, answer, ok := c.request(ctx, op, http.MethodPost, path, nil)
	if !ok {
		return 1
	}
	if status == http.StatusAccepted {
		if answer, ok = c.awaitSuspended(ctx, op, legionclaim.Token(token)); !ok {
			return 1
		}
		path = claimsRoute
	}
	return c.printAnswer(op, path, answer, c.printer(printClaim))
}

func (c *claimsCall) awaitSuspended(ctx context.Context, op clicmd.Operator, token legionclaim.Token) ([]byte, bool) {
	for {
		path := claimsRoute + "?" + url.Values{"token": {string(token)}}.Encode()
		_, answer, ok := c.request(ctx, op, http.MethodGet, path, nil)
		if !ok {
			return nil, false
		}
		var list api.OperatorClaims
		if err := decodeAnswer(answer, &list); err != nil {
			c.unreadList(op, err)
			return nil, false
		}
		i := slices.IndexFunc(list.Claims, func(claim api.OperatorClaim) bool { return claim.Token == token })
		if i < 0 {
			fmt.Fprintf(c.stderr, "%s: the daemon no longer holds %s, which was not suspended\n", c.name(), token)
			return nil, false
		}
		seen := list.Claims[i]
		switch supervise.ClaimState(seen.State) {
		case supervise.StateSuspended:
			suspended, err := json.Marshal(seen)
			if err != nil {
				fmt.Fprintf(c.stderr, "%s: %v\n", c.name(), err)
				return nil, false
			}
			return append(suspended, '\n'), true
		case supervise.StateFailed, supervise.StateRetired:
			fmt.Fprintf(c.stderr, "%s: %s is %s, so it will not be suspended\n", c.name(), token, seen.State)
			return nil, false
		}
		if !seen.SuspensionHeld {
			fmt.Fprintf(c.stderr, "%s: the daemon no longer holds the suspension of %s, which is %s: a start run against "+
				"the claim dropped it, or the daemon restarted\n", c.name(), token, seen.State)
			return nil, false
		}
		if !c.until.IsZero() && !c.clock.Now().Add(suspendPoll).Before(c.until) {
			fmt.Fprintf(c.stderr, "%s: %s is still %s after the --wait bound of %s, its suspension held: its agent's turn has not ended, or the "+
				"runtime refused the stop, which is tried again every probe interval\n", c.name(), token, seen.State, c.waited)
			return nil, false
		}
		select {
		case <-ctx.Done():
			fmt.Fprintf(c.stderr, "%s: %v\n", c.name(), ctx.Err())
			return nil, false
		case <-c.clock.After(suspendPoll):
		}
	}
}

func claimsList(c *claimsCall) clicmd.Action {
	issue := c.flags.String("issue", "", "read every claim of this issue, including retired claims")
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check(); !ok {
			return code
		}
		op, ok := c.connect()
		if !ok {
			return 1
		}
		if *issue != "" {
			path := claimsRoute + "?" + url.Values{"issue": {*issue}}.Encode()
			_, answer, ok := c.request(ctx, op, http.MethodGet, path, nil)
			if !ok {
				return 1
			}
			if *c.asJSON {
				return c.printAnswer(op, path, answer, writeAnswer)
			}
			var list api.OperatorClaims
			if err := decodeAnswer(answer, &list); err != nil {
				c.unreadList(op, err)
				return 1
			}
			writeClaims(c.stdout, list)
			return 0
		}
		if *c.asJSON {
			answer, ok := c.everyClaimAsServed(ctx, op)
			if !ok {
				return 1
			}
			return c.printAnswer(op, claimsRoute, answer, writeAnswer)
		}
		list, ok := c.everyClaim(ctx, op)
		if !ok {
			return 1
		}
		writeClaims(c.stdout, list)
		return 0
	}
}
