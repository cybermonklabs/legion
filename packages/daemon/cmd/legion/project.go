package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

func newProjectCommand(stdout, stderr io.Writer) *cobra.Command {
	return clicmd.Group(&cobra.Command{Use: "project", Short: "pause or resume the daemon's project, release every pod of it for a move to another cluster, or change its P0 bound"},
		projectCommand("pause", "pause the project: stop every role but the controller and hold their work", projectPause, stdout, stderr),
		projectCommand("resume", "end the project's pause and release held work", projectResume, stdout, stderr),
		newProjectReleaseCommand(stdout, stderr),
		projectCommand("set-p0-bound", "set how many P0 issues may hold a slot outside the cap, or none, with no restart",
			projectSetP0Bound, stdout, stderr),
		projectCommand("clear-p0-bound", "return the P0 bound to legion.yaml's admission_p0_bound", projectClearP0Bound, stdout, stderr),
		projectCommand("flow-holds", "turn the project's flow holds on or off", projectFlowHolds, stdout, stderr),
	)
}

func projectCommand(sub, short string, declare func(c *projectCall) clicmd.Action, stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{Use: sub, Short: short, Args: clicmd.NoArguments}
	cmd.RunE = clicmd.Runs(declare(newProjectCall(cmd, stdout, stderr)))
	return cmd
}

const projectRoute = "/legion/v1/operator/project"

type projectCall struct {
	*operatorCall
	asJSON *bool
}

func newProjectCall(cmd *cobra.Command, stdout, stderr io.Writer) *projectCall {
	c := newOperatorCall(cmd, "file holding the operator bearer the daemon's operator_token_file names (required)", stdout, stderr)
	return &projectCall{operatorCall: c, asJSON: c.flags.Bool("json", false, "print the daemon's answer as it served it")}
}

func (c *projectCall) send(ctx context.Context, path string, body any, print func(io.Writer, []byte) error) int {
	op, ok := c.connect()
	if !ok {
		return 1
	}
	if *c.asJSON {
		print = writeAnswer
	}
	return c.operatorCall.send(ctx, op, http.MethodPost, projectRoute+path, body, print)
}

func projectPause(c *projectCall) clicmd.Action {
	reason := c.flags.String("reason", "", "why the project is paused: the pause records it and the controller is told it (required)")
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check("operator-token-file", "reason"); !ok {
			return code
		}
		return c.send(ctx, "/pause", api.OperatorPauseRequest{Reason: *reason}, printPauseAnswer)
	}
}

func projectResume(c *projectCall) clicmd.Action {
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check("operator-token-file"); !ok {
			return code
		}
		return c.send(ctx, "/resume", nil, printResumeAnswer)
	}
}

func printPauseAnswer(w io.Writer, answer []byte) error {
	var paused api.ProjectPauseResponse
	if err := decodeAnswer(answer, &paused); err != nil {
		return err
	}
	_, err := fmt.Fprintln(w, "project paused: "+pauseWords(paused.Pause))
	return err
}

func printResumeAnswer(w io.Writer, answer []byte) error {
	var resumed api.ProjectResumeResponse
	if err := decodeAnswer(answer, &resumed); err != nil {
		return err
	}
	_, err := fmt.Fprintf(w, "project resumed: %s; %d held rows released\n", endedPauseWords(resumed.Pause), resumed.Released)
	return err
}

func projectSetP0Bound(c *projectCall) clicmd.Action {
	bound := c.flags.Int("bound", 0, "how many P0 issues may hold a slot at once, a whole number from 1 to 2147483647 (this or --none is required)")
	none := c.flags.Bool("none", false, "set no bound, whatever legion.yaml's admission_p0_bound says (this or --bound is required)")
	reason := c.flags.String("reason", "", "why the bound changes: the daemon records it with the change and logs it (required)")
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check("operator-token-file", "reason"); !ok {
			return code
		}
		req := api.OperatorP0BoundRequest{Unbounded: *none, Reason: *reason}
		switch named := c.flags.Changed("bound"); {
		case named && *none:
			return clicmd.Refuse(c.cmd, "--bound and --none name two bounds; give one")
		case !named && !*none:
			return clicmd.Refuse(c.cmd, "--bound <n> or --none is required")
		case named:
			req.Bound = bound
		}
		return c.send(ctx, "/p0-bound", req, printP0BoundAnswer)
	}
}

func projectClearP0Bound(c *projectCall) clicmd.Action {
	reason := c.flags.String("reason", "", "why the bound returns to legion.yaml's: the daemon records it with the change and logs it (required)")
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check("operator-token-file", "reason"); !ok {
			return code
		}
		return c.send(ctx, "/p0-bound/clear", api.OperatorP0BoundClearRequest{Reason: *reason}, printP0BoundAnswer)
	}
}

func projectFlowHolds(c *projectCall) clicmd.Action {
	on := c.flags.Bool("on", false, "enable flow holds")
	off := c.flags.Bool("off", false, "disable flow holds")
	reason := c.flags.String("reason", "", "why the flow holds change (required)")
	return func(ctx context.Context, _ []string) int {
		if code, ok := c.check("operator-token-file", "reason"); !ok {
			return code
		}
		if *on == *off {
			return clicmd.Refuse(c.cmd, "give exactly one of --on or --off")
		}
		return c.send(ctx, "/flow-holds", api.OperatorFlowHoldsRequest{Holds: on, Reason: *reason}, printFlowHoldsAnswer)
	}
}

func printFlowHoldsAnswer(w io.Writer, answer []byte) error {
	var result api.FlowHoldsAnswer
	if err := decodeAnswer(answer, &result); err != nil {
		return err
	}
	switchWord := "off"
	if result.Holds {
		switchWord = "on"
	}
	_, err := fmt.Fprintf(w, "Flow holds: %s\n", switchWord)
	return err
}

func printP0BoundAnswer(w io.Writer, answer []byte) error {
	var bound api.P0BoundView
	if err := decodeAnswer(answer, &bound); err != nil {
		return err
	}
	_, err := fmt.Fprintln(w, "P0 bound: "+p0BoundWords(bound))
	return err
}

func p0BoundWords(view api.P0BoundView) string {
	words := boundCount(view.Bound) + " in force, " + boundCount(view.Configured) + " in legion.yaml"
	if view.Live == nil {
		return words + "; none set while the daemon runs"
	}
	return words + fmt.Sprintf("; set to %s by %s at %s: %s", boundCount(view.Live.Bound), pauseActorWords(view.Live.SetBy),
		view.Live.SetAt.Format(time.RFC3339), terminalText(view.Live.Reason))
}

func boundCount(bound *int) string {
	if bound == nil {
		return "none"
	}
	return strconv.Itoa(*bound)
}

func printFlowLines(w io.Writer, flow *api.FlowAdmission) {
	if flow == nil {
		return
	}
	for _, reading := range flow.Repositories {
		target, limit := "unset", "off"
		if reading.TargetHours != nil {
			target = *reading.TargetHours + "h"
		}
		if reading.Limit != nil {
			limit = *reading.Limit
		}
		fmt.Fprintf(w, "flow %s: %d in flight, %d delivered in 24h, target %s, limit %s, ",
			reading.Repo, reading.InFlight, reading.Delivered, target, limit)
		switch {
		case len(reading.Reasons) != 0:
			fmt.Fprintf(w, "unknown (%s)\n", strings.Join(reading.Reasons, ", "))
		case reading.Holding && reading.Since != nil:
			fmt.Fprintf(w, "holding since %s\n", reading.Since.Format(time.RFC3339))
		case reading.Holding:
			fmt.Fprintln(w, "holding")
		case !flow.Holds:
			fmt.Fprintln(w, "holds off")
		default:
			fmt.Fprintln(w, "not holding")
		}
	}
}

func p0AdmissionLine(admission api.Admission) string {
	if admission.P0Holders == nil || admission.P0Bound == nil {
		return ""
	}
	return fmt.Sprintf("P0: %d of the %d issues holding a slot are P0 and hold it outside the cap of %d; P0 bound %s",
		*admission.P0Holders, len(admission.Active), admission.Cap, p0BoundWords(*admission.P0Bound))
}

func pausedSummary(paused *api.PausedView) string {
	if paused == nil {
		return ""
	}
	line := fmt.Sprintf("paused: pause %d since %s by %s: %s", paused.ID, paused.Since.Format(time.RFC3339),
		pauseActorWords(paused.By), terminalText(paused.Reason))
	if len(paused.WaitsOn) == 0 {
		return line + "; waits on no claim"
	}
	claims := make([]string, len(paused.WaitsOn))
	for i, stop := range paused.WaitsOn {
		claims[i] = api.ClaimName(stop.Issue, stop.Role, stop.Claim)
	}
	noun := "claims"
	if len(claims) == 1 {
		noun = "claim"
	}
	return fmt.Sprintf("%s; waits on %d %s — %s", line, len(claims), noun, strings.Join(claims, ", "))
}

func lastPauseSummary(last *api.PauseView) string {
	if last == nil {
		return ""
	}
	return "last pause: " + endedPauseWords(*last)
}

func pauseWords(p api.PauseView) string {
	return fmt.Sprintf("pause %d since %s by %s: %s", p.ID, p.Since.Format(time.RFC3339), pauseActorWords(p.By), terminalText(p.Reason))
}

func endedPauseWords(p api.PauseView) string {
	if p.EndedAt == nil || p.EndedBy == nil {
		return pauseWords(p)
	}
	return fmt.Sprintf("%s; ended %s by %s", pauseWords(p), p.EndedAt.Format(time.RFC3339), pauseActorWords(*p.EndedBy))
}

func pauseActorWords(by api.PauseActorView) string {
	if by.Session != "" {
		return "the " + by.Kind + " (session " + terminalText(by.Session) + ")"
	}
	return "the " + by.Kind
}

func newProjectReleaseCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "release",
		Short: "release every pod of the project, asking each role with unpushed work to push first, for a move to another cluster",
		Args:  clicmd.NoArguments,
	}
	c := newProjectCall(cmd, stdout, stderr)
	bound := c.flags.Duration("bound", 0, "how long the release waits for the roles it asks before it deletes every pod still waiting (default the daemon's pod_update_grace_minutes)")
	wait := c.flags.Duration("wait", 0, "how long the whole command may take before it ends: once the daemon answered, saying the release goes on, and before that, saying it may not have started or, for a dry run, that it records and starts nothing (default the release's bound plus 30m once the daemon answers, and --bound plus 30m — 30m with no --bound — before the daemon answers and for a dry run)")
	dryRun := c.flags.Bool("dry-run", false, "print what a release would do from the reads now, without the settle of replacement records: read each pod's workspace, and ask, stop and delete nothing")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int {
		return runProjectRelease(ctx, c.operatorCall, *bound, *wait, *dryRun, *c.asJSON)
	})
	return cmd
}

var projectReleasePoll = 5 * time.Second

const projectReleaseWaitBeyondBound = 30 * time.Minute

const releaseGoesOn = "the release goes on in the daemon. Run this command again to read it"

const releaseMayNotHaveStarted = "the release may not have started. Run this command again: it starts the release, or reads the one the daemon started"

const releaseDryRunStartsNothing = "a dry run records and starts nothing"

func runProjectRelease(ctx context.Context, c *operatorCall, bound, wait time.Duration, dryRun, asJSON bool) int {
	if code, ok := c.check("operator-token-file"); !ok {
		return code
	}
	if bound < 0 || wait < 0 {
		return clicmd.Refuse(c.cmd, "--bound and --wait must not be negative")
	}
	op, ok := c.connect()
	if !ok {
		return 1
	}
	began := time.Now()
	c.until = waitUntil(began, wait, bound)
	request := api.ProjectReleaseRequest{DryRun: dryRun}
	if bound > 0 {
		request.Bound = bound.String()
	}
	release, answer, cut, ok := releaseRequest(ctx, c, op, http.MethodPost, request)
	if cut {
		ended := releaseMayNotHaveStarted
		if dryRun {
			ended = releaseDryRunStartsNothing
		}
		fmt.Fprintf(c.stderr, "%s: %s %s was not answered before the command's wait of %s ended; %s\n",
			c.name(), http.MethodPost, redact.URL(op.Base+api.ProjectReleaseRoute), c.until.Sub(began).Round(time.Millisecond), ended)
		return 1
	}
	if !ok {
		return 1
	}
	if release.DryRun {
		return printProjectRelease(c, release, answer, asJSON)
	}
	if dryRun {
		fmt.Fprintf(c.stderr, "%s: the daemon already ran release %d in this process, so it answered the dry run with that release; it is read as the release it is\n",
			c.name(), release.ID)
	}
	if wait == 0 {
		c.until = waitUntil(began, 0, release.BoundAt.Sub(release.StartedAt))
	}
	waitEndedFirst := func() int {
		printProjectRelease(c, release, answer, asJSON)
		fmt.Fprintf(c.stderr, "%s: the command's wait of %s ended before release %d finished; %s\n",
			c.name(), c.until.Sub(began).Round(time.Millisecond), release.ID, releaseGoesOn)
		return 1
	}
	for release.FinishedAt == nil && release.EndedAt == nil {
		left := time.Until(c.until)
		if left <= 0 {
			return waitEndedFirst()
		}
		select {
		case <-ctx.Done():
			return 1
		case <-time.After(min(projectReleasePoll, left)):
		}
		if time.Now().After(c.until) {
			continue
		}
		read, readAnswer, cut, ok := releaseRequest(ctx, c, op, http.MethodGet, nil)
		if cut {
			return waitEndedFirst()
		}
		if !ok {
			return 1
		}
		release, answer = read, readAnswer
	}
	return printProjectRelease(c, release, answer, asJSON)
}

func releaseRequest(ctx context.Context, c *operatorCall, op clicmd.Operator, method string, body any) (release api.ProjectReleaseResponse, answer []byte, cut, ok bool) {
	_, answer, cut, ok = c.requestCut(ctx, op, method, api.ProjectReleaseRoute, body)
	if !ok {
		return api.ProjectReleaseResponse{}, nil, cut, false
	}
	if err := decodeAnswer(answer, &release); err != nil {
		fmt.Fprintf(c.stderr, "%s: read the answer %s served: %v\n", c.name(), redact.URL(op.Base+api.ProjectReleaseRoute), err)
		return api.ProjectReleaseResponse{}, nil, false, false
	}
	return release, answer, false, true
}

func waitUntil(began time.Time, wait, bound time.Duration) time.Time {
	if wait > 0 {
		return began.Add(wait)
	}
	return began.Add(bound + projectReleaseWaitBeyondBound)
}

func printProjectRelease(c *operatorCall, release api.ProjectReleaseResponse, answer []byte, asJSON bool) int {
	if asJSON {
		if err := writeAnswer(c.stdout, answer); err != nil {
			return 1
		}
	} else {
		for _, line := range release.Result.Sandboxes {
			fmt.Fprintln(c.stdout, releasedSandboxLine(line, release.DryRun))
		}
		for _, line := range release.Result.Claims {
			fmt.Fprintln(c.stdout, releasedClaimLine(line, release.DryRun))
		}
	}
	if release.DryRun || release.FinishedAt == nil && release.EndedAt == nil {
		return 0
	}
	code := 0
	if release.Result.Failure != "" {
		fmt.Fprintf(c.stderr, "%s: release %d stopped short: %s\n", c.name(), release.ID, release.Result.Failure)
		code = 1
	}
	if release.FinishedAt == nil {
		fmt.Fprintf(c.stderr, "%s: release %d was ended by a %s before it finished; read the Sandboxes left in the cluster before the project moves\n",
			c.name(), release.ID, orNone(string(release.EndedBy)))
		code = 1
	}
	var left []string
	for _, line := range release.Result.Sandboxes {
		if !line.Deleted() {
			left = append(left, line.Name)
		}
	}
	if len(left) > 0 {
		fmt.Fprintf(c.stderr, "%s: release %d left %d Sandbox(es) of the project: %s; move nothing while one stands (docs/kubernetes.md, \"Releasing a project's pods\")\n",
			c.name(), release.ID, len(left), strings.Join(left, ", "))
		code = 1
	}
	return code
}

func releasedSandboxLine(line api.ReleasedSandbox, dryRun bool) string {
	words := []string{"sandbox", line.Name, string(line.Kind), orNone(line.Issue), string(line.Outcome)}
	var details []string
	if line.Commits != nil {
		changed := "no change"
		if line.WorkingCopyChanged != nil && *line.WorkingCopyChanged {
			changed = "a change"
		}
		read := "the last read"
		if line.Outcome == api.ReleaseDeletedReadRefused {
			read = "an earlier read"
		}
		details = append(details, fmt.Sprintf("the workspace of %s held %d unpushed commit(s) and its working copy %s at %s", orNone(line.Issue), *line.Commits, changed, read))
	}
	if line.Refusal != "" {
		details = append(details, "the shim refused the read: "+line.Refusal)
	}
	if line.Reason != "" {
		why := line.Reason
		if line.Outcome == api.ReleaseLeft {
			why = "left because " + why
		}
		details = append(details, why)
	}
	if line.OtherImage {
		details = append(details, "its pod runs an image other than the daemon's own")
	}
	if len(line.Asked) > 0 {
		asked := make([]string, len(line.Asked))
		for i, ask := range line.Asked {
			who := ask.Token.DisplayName(ask.Role)
			switch {
			case dryRun:
				asked[i] = who
			case ask.AnsweredAt != nil:
				asked[i] = who + " answered at " + ask.AnsweredAt.UTC().Format(time.RFC3339)
			case ask.Bound:
				asked[i] = who + " did not answer by the bound"
			default:
				asked[i] = who + " has not answered yet"
			}
		}
		verb := "asked "
		if dryRun {
			verb = "a release would ask "
		}
		details = append(details, verb+strings.Join(asked, ", "))
	}
	if len(details) == 0 {
		return strings.Join(words, " ")
	}
	return strings.Join(words, " ") + ": " + strings.Join(details, "; ")
}

func releasedClaimLine(line api.ReleasedClaim, dryRun bool) string {
	words := []string{"claim", string(line.Token), orNone(line.Issue), string(line.Role), orNone(line.Session), orNone(string(line.Ended))}
	switch {
	case line.BootStarts && dryRun:
		words = append(words, "(the next boot would start it)")
	case line.BootStarts:
		words = append(words, "(the next boot starts it)")
	case line.Ended != "":
		words = append(words, "(the next boot does not start it)")
	}
	if line.Detail != "" {
		words = append(words, "("+line.Detail+")")
	}
	return strings.Join(words, " ")
}
