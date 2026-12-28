package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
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
)

func newClaimsCommand(stdout, stderr io.Writer) *cobra.Command {
	return clicmd.Group(&cobra.Command{Use: "claims", Short: "the operator's hand on the daemon's claims"},
		claimsCommand("spawn", "create a claim on a role of an issue and launch it", claimsSpawn, stdout, stderr),
		claimsCommand("deliver", "give a claim a task", claimsDeliver, stdout, stderr),
		claimsCommand("stop", "stop a claim's agent", claimRequest("stop"), stdout, stderr),
		claimsCommand("retry", "retry a failed claim, or every failed claim; a claim with no process whose launch waits its paced turn launches now", claimsRetry, stdout, stderr),
		claimsCommand("compact", "compact a claim's Oh My Pi session and send it the task it owes again", claimsCompact, stdout, stderr),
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
	whole, ok, err := everyClaimPaged(c.listPage(ctx, op), decodeClaims)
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

// retiredClaimKey is the key a daemon older than daemon API entry leak-check-cause-removed still
// serves on a claim whose launch the shared public leak check refused. This build names no such
// field, so decodeClaim and decodeClaims drop it from each claim, and from nowhere else, before
// their strict decode: a `legion` of this build reads an older daemon's claims during a rollout.
const retiredClaimKey = "leakCheckCause"

func decodeAnswer(answer []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(answer))
	decoder.DisallowUnknownFields()
	return decoder.Decode(into)
}

// decodeClaim reads one operator claim.
func decodeClaim(answer []byte, into *api.OperatorClaim) error {
	claim, err := withoutRetiredClaimKey(answer)
	if err != nil {
		return err
	}
	return decodeAnswer(claim, into)
}

// decodeClaims reads a page of operator claims into an *api.OperatorClaims.
func decodeClaims(answer []byte, into any) error {
	if bytes.Contains(answer, []byte(`"`+retiredClaimKey+`"`)) {
		var page map[string]json.RawMessage
		if err := json.Unmarshal(answer, &page); err != nil {
			return err
		}
		if served, ok := page["claims"]; ok {
			var claims []json.RawMessage
			if err := json.Unmarshal(served, &claims); err != nil {
				return err
			}
			for i, claim := range claims {
				read, err := withoutRetiredClaimKey(claim)
				if err != nil {
					return err
				}
				claims[i] = read
			}
			var err error
			if page["claims"], err = json.Marshal(claims); err != nil {
				return err
			}
			if answer, err = json.Marshal(page); err != nil {
				return err
			}
		}
	}
	return decodeAnswer(answer, into)
}

// withoutRetiredClaimKey returns one claim object less retiredClaimKey, and a claim without the key
// as it is.
func withoutRetiredClaimKey(claim []byte) ([]byte, error) {
	if !bytes.Contains(claim, []byte(`"`+retiredClaimKey+`"`)) {
		return claim, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(claim, &fields); err != nil {
		return nil, err
	}
	if _, ok := fields[retiredClaimKey]; !ok {
		return claim, nil
	}
	delete(fields, retiredClaimKey)
	return json.Marshal(fields)
}

func printClaim(w io.Writer, answer []byte) error {
	var c api.OperatorClaim
	if err := decodeClaim(answer, &c); err != nil {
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
	fmt.Fprintf(w, "%s %s %s %s %s %d %d %s %s %s\n", c.Token, c.Role, c.Issue, claimStateWord(c), orNone(claimCauseWord(c)),
		c.Generation, c.PluginContract,
		orNone(c.UpdateRound), quotedOrNone(c.UpdateHead), quotedOrNone(openCallWord(c.Step)))
}

func openCallWord(step *api.StepView) string {
	if step == nil || step.StartedAt == nil || step.EndedAt != nil {
		return ""
	}
	return fmt.Sprintf("%s %s since %s", step.Tool, step.CallID, step.StartedAt.UTC().Format(time.RFC3339))
}

func claimStateWord(c api.OperatorClaim) string {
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
	task := c.flags.String("task", "", "the claim's first task, sent once its agent is ready")
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check("tree", "issue", "role"); !ok {
			return code
		}
		op, ok := c.connect()
		if !ok {
			return 1
		}
		return c.send(ctx, op, http.MethodPost, "", api.SpawnRequest{
			Tree: *tree, Issue: *issue, Role: legionclaim.Role(*role), Task: *task,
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
	tokens, ok := c.failedClaimTokens(ctx, op)
	if !ok {
		return 1
	}
	code := 0
	for _, failedToken := range tokens {
		if c.send(ctx, op, http.MethodPost, "/"+url.PathEscape(string(failedToken))+"/retry", retry, printClaim) != 0 {
			fmt.Fprintf(c.stderr, "%s: %s was not retried\n", c.name(), failedToken)
			code = 1
		}
	}
	return code
}

func (c *claimsCall) failedClaimTokens(ctx context.Context, op clicmd.Operator) ([]legionclaim.Token, bool) {
	var tokens []legionclaim.Token
	ok, err := claimPages(c.listPage(ctx, op), func(_ int, answer []byte) (string, error) {
		var list struct {
			Claims []struct {
				api.OperatorClaim
				SuspendedBy      string `json:"suspendedBy"`
				SuspensionHeld   bool   `json:"suspensionHeld"`
				SuspensionHeldBy string `json:"suspensionHeldBy"`
			} `json:"claims"`
			PodUpdateRounds *api.PodUpdateRounds `json:"pod_update_rounds"`
			Next            string               `json:"next,omitempty"`
		}
		if err := decodeClaims(answer, &list); err != nil {
			return "", err
		}
		for _, held := range list.Claims {
			if held.State == string(api.ClaimFailedToStart) || held.State == "failed" {
				tokens = append(tokens, held.Token)
			}
		}
		return list.Next, nil
	})
	if err != nil {
		c.unreadList(op, err)
		return nil, false
	}
	return tokens, ok
}

func claimsList(c *claimsCall) clicmd.Action {
	issue := c.flags.String("issue", "", "read every claim of this issue, including those of its closed tree, which the list leaves out")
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
			if err := decodeClaims(answer, &list); err != nil {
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
