package hooks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// A Decision's status: how the hook's run went.
const (
	StatusOK      = "ok"
	StatusDenied  = "denied"
	StatusFailed  = "failed"
	StatusTimeout = "timeout"
)

// A Decision's verdict: what the hook decided about the act it ran before.
const (
	VerdictAllow    = "allow"
	VerdictDeny     = "deny"
	VerdictContinue = "continue"
	VerdictNone     = "none"
)

// Decision is what one run of a hook decided, or, from Combine, what every hook of a point did.
type Decision struct {
	// Status is ok, denied, failed or timeout; Verdict allow or deny on PreToolUse, continue or
	// none on Stop, and none on every other event.
	Status, Verdict string
	// Reason is a PreToolUse refusal's reason or a Stop continuation's; Context is the text the
	// hook adds to the model's context.
	Reason, Context string
	// Ignored names each field the hook set that the harness does not carry out and that cannot
	// stop an act, such as PostToolUse's updatedToolOutput.
	Ignored []string
	// Hook is the spec's ID and Source its source's name: Combine names each text by them.
	Hook, Source string
}

// hookOutput is the JSON output of a hook (https://code.claude.com/docs/en/hooks.md#json-output
// and each event's decision control), the fields the harness reads.
type hookOutput struct {
	Continue *bool           `json:"continue"`
	Decision string          `json:"decision"`
	Reason   string          `json:"reason"`
	Specific *specificOutput `json:"hookSpecificOutput"`
}

type specificOutput struct {
	HookEventName            string          `json:"hookEventName"`
	PermissionDecision       string          `json:"permissionDecision"`
	PermissionDecisionReason string          `json:"permissionDecisionReason"`
	AdditionalContext        string          `json:"additionalContext"`
	UpdatedInput             json.RawMessage `json:"updatedInput"`
	UpdatedToolOutput        json.RawMessage `json:"updatedToolOutput"`
	UpdatedMCPToolOutput     json.RawMessage `json:"updatedMCPToolOutput"`
	InitialUserMessage       json.RawMessage `json:"initialUserMessage"`
	SessionTitle             json.RawMessage `json:"sessionTitle"`
	WatchPaths               json.RawMessage `json:"watchPaths"`
	ReloadSkills             json.RawMessage `json:"reloadSkills"`
}

func (o *hookOutput) specific() specificOutput {
	if o == nil || o.Specific == nil {
		return specificOutput{}
	}
	return *o.Specific
}

// present is a field the output set to something other than null.
func present(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}

// readStdout reads a hook's stdout as Claude Code does
// (https://code.claude.com/docs/en/hooks.md#exit-code-0): one JSON object with only whitespace
// around it is JSON output; stdout that does not start with { is plain text, and so is stdout that
// starts with { and does not end with }, and several lines that
// each parse unless one is an object that sets a field. Anything else that starts with { is a
// parse failure, the error, and on PreToolUse so is any stdout that starts with { and is not one
// JSON object. JSON whose fields have the wrong type or name another event is a parse failure too,
// as a failed schema check is.
func readStdout(ev Event, stdout []byte, cut bool) (*hookOutput, error) {
	trimmed := bytes.TrimSpace(stdout)
	if !bytes.HasPrefix(trimmed, []byte("{")) {
		return nil, nil
	}
	if cut {
		return nil, fmt.Errorf("its stdout starts with { and is longer than %d bytes", MaxStdout)
	}
	if !bytes.HasSuffix(trimmed, []byte("}")) {
		if ev == PreToolUse {
			return nil, fmt.Errorf("its stdout starts with { and is no JSON object")
		}
		return nil, nil
	}
	var out hookOutput
	if err := json.Unmarshal(trimmed, &out); err != nil {
		if ev != PreToolUse && jsonLines(trimmed) {
			return nil, nil
		}
		return nil, fmt.Errorf("its stdout is not one JSON object: %v", err)
	}
	if name := out.specific().HookEventName; name != "" && name != string(ev) {
		return nil, fmt.Errorf("its hookSpecificOutput is for %s", name)
	}
	switch out.specific().PermissionDecision {
	case "", "allow", "deny", "ask", "defer":
	default:
		return nil, fmt.Errorf("permissionDecision %q is none of allow, deny, ask and defer", out.specific().PermissionDecision)
	}
	switch {
	case out.Decision == "", out.Decision == "block", out.Decision == "approve" && ev == PreToolUse:
	default:
		return nil, fmt.Errorf("decision %q is not block", out.Decision)
	}
	return &out, nil
}

// jsonLines reports stdout that is two or more lines, each JSON of its own, none an object with a
// field: Claude Code reads that as plain text.
func jsonLines(stdout []byte) bool {
	lines := bytes.Split(stdout, []byte("\n"))
	if len(lines) < 2 {
		return false
	}
	for _, line := range lines {
		var v any
		if err := json.Unmarshal(line, &v); err != nil {
			return false
		}
		if object, ok := v.(map[string]any); ok && len(object) > 0 {
			return false
		}
	}
	return true
}

// Parse reads one run of the hook s at event ev by Claude Code's output rules
// (https://code.claude.com/docs/en/hooks.md#exit-code-output and #decision-control), with the
// harness's rule for PreToolUse: a run that fails, as Claude Code's onFailure "block" counts
// failures, or that asks for what the harness does not do (ask, defer, updatedInput, continue
// false), refuses the call. A failed run of a PostToolUse spec with BlockOnFailure adds its failure
// as text, as exit 2 there does (#block-the-action-when-a-hook-fails); on Stop the field changes
// nothing, as that section says.
func Parse(ev Event, s Spec, out Output) Decision {
	d := Decision{Status: StatusOK, Verdict: VerdictNone, Hook: s.ID, Source: s.Source.Name}
	if ev == PreToolUse {
		return parsePreToolUse(s, out, d)
	}
	fail := func(status, detail string) Decision {
		d.Status = status
		if ev == PostToolUse && s.BlockOnFailure {
			d.Context = "failed: " + detail
		}
		return d
	}
	stderr := strings.TrimSpace(string(out.Stderr))
	switch {
	case out.StartFailed:
		return fail(StatusFailed, "it did not start: "+stderr)
	case out.TimedOut:
		return fail(StatusTimeout, "it timed out after "+s.deadline().String())
	}
	// An exit 2 acts whatever stdout holds: its text is stderr unless valid JSON beside it gives a
	// block reason, and on Stop a continue false still ends the turn
	// (https://code.claude.com/docs/en/hooks.md#exit-code-2). So only another exit makes stdout
	// that does not parse a failure.
	o, err := readStdout(ev, out.Stdout, out.StdoutCut)
	if err != nil && out.Exit != 2 {
		return fail(StatusFailed, err.Error())
	}
	sp := o.specific()
	switch ev {
	case PostToolUse:
		// Claude Code counts an exit other than 0 and 2 of an onFailure "block" hook as a failure
		// even beside valid JSON.
		if out.Exit != 0 && out.Exit != 2 && (o == nil || s.BlockOnFailure) {
			return fail(StatusFailed, exitDetail(out.Exit, stderr))
		}
		reason := ""
		if o != nil && o.Decision == "block" {
			reason = o.Reason
		} else if out.Exit == 2 {
			reason = stderr
		}
		d.Context = joinText(reason, sp.AdditionalContext)
		d.Ignored = ignored(map[string]bool{
			"updatedToolOutput":    present(sp.UpdatedToolOutput),
			"updatedMCPToolOutput": present(sp.UpdatedMCPToolOutput),
			"continue":             o != nil && o.Continue != nil && !*o.Continue,
		})
	case Stop:
		if o != nil && o.Continue != nil && !*o.Continue {
			return d
		}
		switch {
		case out.Exit == 2 && len(bytes.TrimSpace(out.Stdout)) == 0 && missingScript(stderr):
			return fail(StatusFailed, "its script is missing: "+stderr)
		case out.Exit != 0 && out.Exit != 2 && o == nil:
			return fail(StatusFailed, exitDetail(out.Exit, stderr))
		case out.Exit != 2 && o != nil && o.Decision == "block" && o.Reason == "":
			return fail(StatusFailed, "it blocked with no reason")
		}
		switch {
		case o != nil && o.Decision == "block":
			d.Reason = o.Reason
		case out.Exit == 2:
			d.Reason = firstText(stderr, "it exited 2 and gave no reason")
		}
		d.Context = sp.AdditionalContext
		if (o != nil && o.Decision == "block") || out.Exit == 2 || d.Context != "" {
			d.Verdict = VerdictContinue
		}
	case SessionStart, SubagentStart:
		if out.Exit != 0 && o == nil {
			d.Status = StatusFailed
			return d
		}
		d.Context = sp.AdditionalContext
		if o == nil && ev == SessionStart {
			d.Context = strings.TrimRight(string(out.Stdout), "\n")
		}
		d.Ignored = ignored(map[string]bool{
			"initialUserMessage": present(sp.InitialUserMessage),
			"sessionTitle":       present(sp.SessionTitle),
			"watchPaths":         present(sp.WatchPaths),
			"reloadSkills":       present(sp.ReloadSkills),
			"continue":           o != nil && o.Continue != nil && !*o.Continue,
		})
	}
	return d
}

// parsePreToolUse is Parse of a PreToolUse run, which allows the call only when the hook ran,
// exited 0 or printed valid JSON, and allowed it or said nothing.
func parsePreToolUse(s Spec, out Output, d Decision) Decision {
	fail := func(status, detail string) Decision {
		d.Status, d.Verdict = status, VerdictDeny
		d.Reason = fmt.Sprintf("%s hook %s (%s) failed: %s; the call was refused", PreToolUse, s.ID, s.Source.Name, detail)
		return d
	}
	deny := func(reason, fallback string) Decision {
		if reason == "" {
			reason = fallback
		}
		d.Status, d.Verdict, d.Reason = StatusDenied, VerdictDeny, reason
		return d
	}
	stderr := strings.TrimSpace(string(out.Stderr))
	switch {
	case out.StartFailed:
		return fail(StatusFailed, "it did not start: "+stderr)
	case out.TimedOut:
		return fail(StatusTimeout, "it timed out after "+s.deadline().String())
	}
	o, err := readStdout(PreToolUse, out.Stdout, out.StdoutCut)
	sp := o.specific()
	if out.Exit == 2 {
		reason := stderr
		if o != nil && (sp.PermissionDecision == "deny" || o.Decision == "block") {
			reason = firstText(sp.PermissionDecisionReason, o.Reason)
		}
		return deny(reason, "it exited 2 and gave no reason")
	}
	switch {
	case err != nil:
		return fail(StatusFailed, err.Error())
	case out.Exit != 0:
		return fail(StatusFailed, exitDetail(out.Exit, stderr))
	case o == nil:
		d.Verdict = VerdictAllow
		return d
	}
	for _, asked := range []struct {
		set  bool
		what string
	}{
		{sp.PermissionDecision == "ask", `permissionDecision "ask"`},
		{sp.PermissionDecision == "defer", `permissionDecision "defer"`},
		{present(sp.UpdatedInput), "updatedInput"},
		{o.Continue != nil && !*o.Continue, "continue false"},
	} {
		if asked.set {
			return fail(StatusFailed, "it asked for "+asked.what+", which the harness does not do")
		}
	}
	if sp.PermissionDecision == "deny" || o.Decision == "block" {
		return deny(firstText(sp.PermissionDecisionReason, o.Reason), "it denied the call and gave no reason")
	}
	d.Verdict = VerdictAllow
	d.Context = sp.AdditionalContext
	return d
}

// missingScript is Claude Code's reading of an exit 2 with blank stdout on Stop: stderr that says
// the shell found no script means the hook did not run, which keeps no turn going.
func missingScript(stderr string) bool {
	lower := strings.ToLower(stderr)
	return strings.Contains(lower, "no such file") || strings.Contains(lower, "can't open")
}

func exitDetail(exit int, stderr string) string {
	detail := fmt.Sprintf("it exited %d", exit)
	if exit < 0 {
		detail = "a signal or an error ended it"
	}
	if stderr != "" {
		detail += ": " + stderr
	}
	return detail
}

func firstText(texts ...string) string {
	for _, t := range texts {
		if t != "" {
			return t
		}
	}
	return ""
}

func joinText(texts ...string) string {
	var kept []string
	for _, t := range texts {
		if t != "" {
			kept = append(kept, t)
		}
	}
	return strings.Join(kept, "\n")
}

func ignored(fields map[string]bool) []string {
	var out []string
	for _, name := range []string{"updatedToolOutput", "updatedMCPToolOutput", "initialUserMessage", "sessionTitle", "watchPaths", "reloadSkills", "continue"} {
		if fields[name] {
			out = append(out, name)
		}
	}
	return out
}

// Combine is the decision of every hook that ran at one point, ds in configuration order. A
// PreToolUse call runs only when every hook allowed it; a Stop continues when any hook continues
// it. Each reason and each added text is named by its hook: "<event> hook <id> (<source>): ",
// except a PreToolUse failure's reason, which names its hook already. Status is the first that is
// not ok, or ok.
func Combine(ev Event, ds []Decision) Decision {
	out := Decision{Status: StatusOK, Verdict: VerdictNone}
	if ev == PreToolUse {
		out.Verdict = VerdictAllow
	}
	var reasons, contexts []string
	for _, d := range ds {
		if out.Status == StatusOK {
			out.Status = d.Status
		}
		label := fmt.Sprintf("%s hook %s (%s): ", ev, d.Hook, d.Source)
		switch {
		case ev == PreToolUse && d.Verdict != VerdictAllow:
			out.Verdict = VerdictDeny
			if d.Status == StatusFailed || d.Status == StatusTimeout {
				reasons = append(reasons, d.Reason)
			} else {
				reasons = append(reasons, label+d.Reason)
			}
		case ev == Stop && d.Verdict == VerdictContinue:
			out.Verdict = VerdictContinue
			if d.Reason != "" {
				reasons = append(reasons, label+d.Reason)
			}
		}
		if d.Context != "" {
			contexts = append(contexts, label+d.Context)
		}
		out.Ignored = append(out.Ignored, d.Ignored...)
	}
	out.Reason = strings.Join(reasons, "\n")
	out.Context = strings.Join(contexts, "\n")
	return out
}
