package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
)

// The handover (spec, "The cutover and its rollback"; verification c-handover): the cutover is one
// write of the ruleset that removes its merge_queue rule and adds merge-bot from App 5341240, and the
// rollback is one write back to the captured rules, with ci-ok and pr-title required at each moment
// and no workflow file changed. The run plays both in a scratch repository whose workflows mirror
// ci.yaml's merge_group trigger, with other pull requests open; the check reads the run's record.

// The control orders: each plants one fault in the run. The first six are c-handover's negative
// control; role-in-flight exercises t-cutover's pause.
const (
	orderEntryLeft       = "entry-left"
	orderEarlyMerge      = "early-merge"
	orderKeepSuccess     = "keep-success"
	orderNoQueueReturn   = "no-queue-return"
	orderWrongParameters = "wrong-parameters"
	orderEarlyRevoke     = "early-revoke"
	orderRoleInFlight    = "role-in-flight"
)

// handoverOrders is each order's flag and its help.
var handoverOrders = []struct{ name, help string }{
	{orderEntryLeft, "leave one entry in the queue at the cutover's write (c-handover's negative control)"},
	{orderEarlyMerge, "call the merge API as the bot before the cutover's write (c-handover's negative control)"},
	{orderKeepSuccess, "leave the stopped group's merge-bot success standing, which another token then merges (c-handover's negative control)"},
	{orderNoQueueReturn, "leave the merge_queue rule out of the rollback's write (c-handover's negative control)"},
	{orderWrongParameters, "return merge_queue with max_entries_to_build one above the captured one (c-handover's negative control)"},
	{orderEarlyRevoke, "post the failures and the rollback's write while the stack's merge-async call reads pending (c-handover's negative control)"},
	{orderRoleInFlight, "have GH_AGENT_TOKEN enter a pull request as the pause starts, and write with it standing, the run waiting for its own entries alone (t-cutover's pause)"},
}

// The ruleset's rule types and the required check the cutover adds.
const (
	ruleMergeQueue     = "merge_queue"
	ruleRequiredChecks = "required_status_checks"
	mergeBotContext    = "merge-bot"
)

func pinned(context string, app int64) requiredCheck {
	return requiredCheck{Context: context, IntegrationID: &app}
}

// requiredBeforeCutover is legion's required set before the cutover; setup makes the scratch
// ruleset require it.
var requiredBeforeCutover = []requiredCheck{pinned("ci-ok", githubActionsAppID), pinned("pr-title", githubActionsAppID)}

// handoverRecord is what the run did and read, in order.
type handoverRecord struct {
	Repo string `json:"repo"`
	// Order is the control order the run played, empty for the handover itself.
	Order string `json:"order,omitempty"`
	// Ruleset is the scratch merge-queue ruleset as the guard found it.
	Ruleset ruleset `json:"ruleset"`
	// SetupWroteCI is whether setup wrote the mirror to main's ci.yaml, which held none; setup never
	// writes over another ci.yaml, and nothing writes a workflow from the capture to the cleanup.
	SetupWroteCI bool            `json:"setup_wrote_ci_yaml"`
	PullRequests []handoverPull  `json:"pull_requests"`
	Steps        []handoverStep  `json:"steps"`
	Groups       []handoverGroup `json:"groups"`
}

// handoverPull is one pull request the run opened, as it was when the run ended. Part names its
// role: setup (the mirrored workflows), queued (landed by the queue before the cutover), left (the
// entry-left control's entry), early (the early-merge control's target), role (the entry a role's
// token makes as the pause starts), plain (landed by the bot after the cutover), stopped (the
// stopped group), layer (a layer of the stack) or after (landed after the rollback).
type handoverPull struct {
	Number   int        `json:"number"`
	Part     string     `json:"part"`
	Head     string     `json:"head"`
	NodeID   string     `json:"node_id,omitempty"`
	MergedAt *time.Time `json:"merged_at"`
}

// handoverStep is one call through the recording client or one read or mark of the run. Kind is:
//   - call: an HTTP call, with the client's token (app, ruleset or agent), its method, path and
//     GitHub's status, a write's body, or a GraphQL call's operation;
//   - measure: the measured run starts, and setup's steps come before it;
//   - capture: the ruleset's rules before the cutover;
//   - ruleset: the rules read back after a write;
//   - workflows: main's workflow files, path to blob, at main's commit;
//   - open: the open pull requests;
//   - queue: a read of the queue; enter: an entry, by the token that made it;
//   - pause: the roles' queue steps pause before the cutover;
//   - main: a read of main before a post;
//   - merge-async: a merge-async call's answer or a read of its result, with the stack's layers;
//   - end: the measured run ends; the cleanup after it is no step of the run.
type handoverStep struct {
	At     time.Time         `json:"at"`
	Kind   string            `json:"kind"`
	Token  string            `json:"token,omitempty"`
	Method string            `json:"method,omitempty"`
	Path   string            `json:"path,omitempty"`
	Op     string            `json:"op,omitempty"`
	Body   json.RawMessage   `json:"body,omitempty"`
	Status int               `json:"status,omitempty"`
	Rules  []rulesetRule     `json:"rules,omitempty"`
	Files  map[string]string `json:"files,omitempty"`
	Open   []int             `json:"open,omitempty"`
	Queue  []queuedEntry     `json:"queue,omitempty"`
	Number int               `json:"number,omitempty"`
	By     string            `json:"by,omitempty"`
	SHA    string            `json:"sha,omitempty"`
	UUID   string            `json:"uuid,omitempty"`
	Result string            `json:"result,omitempty"`
	Layers []int             `json:"layers,omitempty"`
}

// handoverGroup is one merge group the run read, with every check run on it and the workflow runs
// GitHub lists for it, read after the run. A nil list was not read.
type handoverGroup struct {
	SHA     string        `json:"sha"`
	Members []int         `json:"members"`
	Checks  []checkRun    `json:"checks"`
	Runs    []workflowRun `json:"runs"`
}

// rulesetRule is one rule of a ruleset with every parameter as GitHub answers it.
type rulesetRule struct {
	Type       string                     `json:"type"`
	Parameters map[string]json.RawMessage `json:"parameters,omitempty"`
}

func ruleIndex(rules []rulesetRule, kind string) int {
	return slices.IndexFunc(rules, func(r rulesetRule) bool { return r.Type == kind })
}

func hasRule(rules []rulesetRule, kind string) bool { return ruleIndex(rules, kind) >= 0 }

func cloneRules(rules []rulesetRule) []rulesetRule {
	out := make([]rulesetRule, len(rules))
	for i, rule := range rules {
		out[i] = rulesetRule{Type: rule.Type, Parameters: maps.Clone(rule.Parameters)}
	}
	return out
}

// requiredChecks is the required checks of the rules' required_status_checks rule, none without one.
func requiredChecks(rules []rulesetRule) ([]requiredCheck, error) {
	i := ruleIndex(rules, ruleRequiredChecks)
	if i < 0 {
		return nil, nil
	}
	raw, ok := rules[i].Parameters[ruleRequiredChecks]
	if !ok {
		return nil, nil
	}
	var checks []requiredCheck
	if err := json.Unmarshal(raw, &checks); err != nil {
		return nil, fmt.Errorf("the required checks are unreadable")
	}
	return checks, nil
}

// withRequired is rules with checks as the required checks, in a required_status_checks rule added
// with GitHub's defaults if the rules hold none.
func withRequired(rules []rulesetRule, checks []requiredCheck) ([]rulesetRule, error) {
	out := cloneRules(rules)
	raw, err := json.Marshal(checks)
	if err != nil {
		return nil, err
	}
	i := ruleIndex(out, ruleRequiredChecks)
	if i < 0 {
		out = append(out, rulesetRule{Type: ruleRequiredChecks, Parameters: map[string]json.RawMessage{"strict_required_status_checks_policy": json.RawMessage("false")}})
		i = len(out) - 1
	}
	if out[i].Parameters == nil {
		out[i].Parameters = map[string]json.RawMessage{}
	}
	out[i].Parameters[ruleRequiredChecks] = raw
	return out, nil
}

// cutoverRules is the cutover's one write: the captured rules without the merge_queue rule, and with
// merge-bot from App 5341240 required beside the captured checks.
func cutoverRules(captured []rulesetRule) ([]rulesetRule, error) {
	checks, err := requiredChecks(captured)
	if err != nil {
		return nil, err
	}
	out, err := withRequired(captured, append(slices.Clone(checks), pinned(mergeBotContext, queueWriterAppID)))
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(out, func(r rulesetRule) bool { return r.Type == ruleMergeQueue }), nil
}

// rollbackRules is the rollback's one write: the captured rules, but for the fault a control order
// plants in it.
func rollbackRules(captured []rulesetRule, order string) ([]rulesetRule, error) {
	out := cloneRules(captured)
	switch order {
	case orderNoQueueReturn:
		out = slices.DeleteFunc(out, func(r rulesetRule) bool { return r.Type == ruleMergeQueue })
	case orderWrongParameters:
		i := ruleIndex(out, ruleMergeQueue)
		var build int
		if i < 0 || json.Unmarshal(out[i].Parameters["max_entries_to_build"], &build) != nil {
			return nil, fmt.Errorf("the captured merge_queue rule has no readable max_entries_to_build")
		}
		out[i].Parameters["max_entries_to_build"] = json.RawMessage(fmt.Sprint(build + 1))
	}
	return out, nil
}

// ruleChange is one difference between two rule lists: a rule one of them lacks (param empty, and
// want or got nil), or one parameter of a rule both hold (want or got nil where it is absent).
type ruleChange struct {
	rule, param string
	want, got   json.RawMessage
}

// ruleChanges names each difference from want to got, rule by rule in want's order, then the rules
// only got holds, and parameter by parameter in name order. Required checks compare as a set.
func ruleChanges(want, got []rulesetRule) []ruleChange {
	var out []ruleChange
	present := json.RawMessage("{}")
	for _, w := range want {
		i := ruleIndex(got, w.Type)
		if i < 0 {
			out = append(out, ruleChange{rule: w.Type, want: present})
			continue
		}
		g := got[i]
		names := map[string]json.RawMessage{}
		maps.Copy(names, w.Parameters)
		maps.Copy(names, g.Parameters)
		for _, name := range slices.Sorted(maps.Keys(names)) {
			wv, wok := w.Parameters[name]
			gv, gok := g.Parameters[name]
			if wok && gok && sameParameter(w.Type, name, wv, gv) {
				continue
			}
			change := ruleChange{rule: w.Type, param: name}
			if wok {
				change.want = wv
			}
			if gok {
				change.got = gv
			}
			out = append(out, change)
		}
	}
	for _, g := range got {
		if !hasRule(want, g.Type) {
			out = append(out, ruleChange{rule: g.Type, got: present})
		}
	}
	return out
}

func sameParameter(rule, name string, a, b json.RawMessage) bool {
	if rule == ruleRequiredChecks && name == ruleRequiredChecks {
		var x, y []requiredCheck
		if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
			return bytes.Equal(a, b)
		}
		return sameChecks(x, y)
	}
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return bytes.Equal(a, b)
	}
	return reflect.DeepEqual(x, y)
}

func checkKey(c requiredCheck) string {
	if c.IntegrationID == nil {
		return c.Context
	}
	return fmt.Sprintf("%s@%d", c.Context, *c.IntegrationID)
}

func sameChecks(a, b []requiredCheck) bool {
	keys := func(checks []requiredCheck) []string {
		out := make([]string, len(checks))
		for i, c := range checks {
			out[i] = checkKey(c)
		}
		slices.Sort(out)
		return out
	}
	return slices.Equal(keys(a), keys(b))
}

func checksText(checks []requiredCheck) string {
	parts := make([]string, len(checks))
	for i, c := range checks {
		parts[i] = checkKey(c)
	}
	slices.Sort(parts)
	return "[" + strings.Join(parts, " ") + "]"
}

func numbers(entries []queuedEntry) []int {
	out := make([]int, len(entries))
	for i, e := range entries {
		out[i] = e.Number
	}
	return out
}

// handoverKinds is every kind of step a record may hold.
var handoverKinds = []string{"call", "measure", "capture", "ruleset", "workflows", "open", "queue", "enter", "pause", "main", "merge-async", "end"}

var (
	rulesetWritePath = regexp.MustCompile(`/rulesets/\d+$`)
	mergeCallPath    = regexp.MustCompile(`/pulls/(\d+)/(merge|merge-async)$`)
)

// mergeCall is a call of GitHub's merge API, PUT .../pulls/<n>/merge or merge-async: its pull
// request, the head its body pins, and whether it is merge-async.
func mergeCall(s handoverStep) (number int, sha string, async, ok bool) {
	m := mergeCallPath.FindStringSubmatch(s.Path)
	if s.Kind != "call" || s.Method != http.MethodPut || m == nil {
		return 0, "", false, false
	}
	number, _ = strconv.Atoi(m[1])
	var body struct {
		SHA string `json:"sha"`
	}
	_ = json.Unmarshal(s.Body, &body)
	return number, body.SHA, m[2] == "merge-async", true
}

// mergeBotPost is the head and conclusion of a merge-bot check run the bot (the App's token) tried to
// post, and whether GitHub took it.
func mergeBotPost(s handoverStep) (head, conclusion string, taken, ok bool) {
	if s.Kind != "call" || s.Token != "app" || s.Method != http.MethodPost || !strings.HasSuffix(s.Path, "/check-runs") {
		return "", "", false, false
	}
	var body struct {
		Name       string `json:"name"`
		HeadSHA    string `json:"head_sha"`
		Conclusion string `json:"conclusion"`
	}
	if json.Unmarshal(s.Body, &body) != nil || body.Name != mergeBotContext {
		return "", "", false, false
	}
	return body.HeadSHA, body.Conclusion, s.Status/100 == 2, true
}

func isRulesetWrite(s handoverStep) bool {
	return s.Kind == "call" && s.Method == http.MethodPut && rulesetWritePath.MatchString(s.Path)
}

// handoverJudge reads a record's measured run: the steps from its measure step up to its end step.
type handoverJudge struct {
	r          *handoverRecord
	out        result
	seen       map[string]bool
	pulls      map[int]handoverPull
	heads      map[string]int
	start, end int
	// captured is the rules before the cutover; cut and back are the indexes of the cutover's and
	// the rollback's write calls, back -1 without one.
	captured  []rulesetRule
	cut, back int
}

func (j *handoverJudge) fail(format string, args ...any) {
	if message := fmt.Sprintf(format, args...); !j.seen[message] {
		j.seen[message] = true
		j.out.fail("%s", message)
	}
}

func (j *handoverJudge) unread(format string, args ...any) {
	if message := fmt.Sprintf(format, args...); !j.seen[message] {
		j.seen[message] = true
		j.out.unread("%s", message)
	}
}

func (j *handoverJudge) at(i int) string { return j.r.Steps[i].At.Format(time.RFC3339Nano) }

// pullOf names the pull request whose head is head.
func (j *handoverJudge) pullOf(head string) string {
	if n, ok := j.heads[head]; ok {
		return fmt.Sprintf("#%d", n)
	}
	return "the pull request"
}

func checkHandover(r *handoverRecord, _ options) result {
	j := &handoverJudge{r: r, seen: map[string]bool{}, pulls: map[int]handoverPull{}, heads: map[string]int{}, back: -1}
	if len(r.Steps) == 0 {
		j.unread("the run recorded no step")
		return j.out
	}
	checkScratchEnforcement(r.Ruleset, &j.out)
	if len(r.PullRequests) == 0 {
		j.unread("the record holds no pull request")
	}
	for _, p := range r.PullRequests {
		j.pulls[p.Number] = p
		j.heads[p.Head] = p.Number
	}
	for i, s := range r.Steps {
		switch {
		case !slices.Contains(handoverKinds, s.Kind):
			j.unread("the step at %s has kind %q", j.at(i), s.Kind)
		case s.Kind == "call" && !slices.Contains([]string{"app", "ruleset", "agent"}, s.Token):
			j.unread("the call %s %s at %s names token %q", s.Method, s.Path, j.at(i), s.Token)
		}
	}
	if !j.measured() || !j.writes() {
		return j.out
	}
	j.queueAtCutover()
	j.nothingBeforeCutover()
	j.landed()
	j.openAtWrites()
	j.workflows()
	if j.back >= 0 {
		j.pendingResolved()
		j.noSuccessStands()
		j.afterRollback()
	}
	return j.out
}

// measured finds the measured run and its captured ruleset, which must hold the merge_queue rule,
// require ci-ok and pr-title, and not yet require merge-bot.
func (j *handoverJudge) measured() bool {
	j.start = slices.IndexFunc(j.r.Steps, func(s handoverStep) bool { return s.Kind == "measure" })
	if j.start < 0 {
		j.unread("the record marks no start of the measured run")
		return false
	}
	j.end = len(j.r.Steps)
	if i := slices.IndexFunc(j.r.Steps[j.start:], func(s handoverStep) bool { return s.Kind == "end" }); i >= 0 {
		j.end = j.start + i
	}
	i := slices.IndexFunc(j.r.Steps[j.start:j.end], func(s handoverStep) bool { return s.Kind == "capture" })
	if i < 0 || len(j.r.Steps[j.start+i].Rules) == 0 {
		j.unread("the record holds no ruleset captured before the cutover's write")
		return false
	}
	j.captured = j.r.Steps[j.start+i].Rules
	checks, err := requiredChecks(j.captured)
	switch {
	case err != nil:
		j.unread("the captured ruleset's %v", err)
	case !hasRule(j.captured, ruleMergeQueue):
		j.unread("the captured ruleset holds no merge_queue rule")
	case slices.ContainsFunc(checks, func(c requiredCheck) bool { return c.Context == mergeBotContext }):
		j.unread("the captured ruleset already requires merge-bot, so the run made no cutover")
	default:
		j.requires("before the cutover's write", checks)
		return true
	}
	return false
}

// requires fails each of ci-ok and pr-title that checks lacks.
func (j *handoverJudge) requires(when string, checks []requiredCheck) {
	for _, name := range []string{"ci-ok", "pr-title"} {
		if !slices.ContainsFunc(checks, func(c requiredCheck) bool { return c.Context == name }) {
			j.fail("%s was not required %s", name, when)
		}
	}
}

// writes finds the cutover's and the rollback's writes, the measured run's only two, each with the
// rules read back after it, and judges each against the captured rules.
func (j *handoverJudge) writes() bool {
	var calls, backs []int
	for i := j.start; i < j.end; i++ {
		switch s := j.r.Steps[i]; {
		case isRulesetWrite(s):
			calls = append(calls, i)
		case s.Kind == "ruleset":
			backs = append(backs, i)
		}
	}
	switch {
	case len(calls) != len(backs):
		j.unread("the ruleset was written %d times and read back %d times in the run", len(calls), len(backs))
		return false
	case len(calls) == 0:
		j.fail("the record holds no cutover's write")
		return false
	case len(calls) == 1:
		j.fail("the record holds no rollback's write")
	case len(calls) > 2:
		j.fail("the run wrote the ruleset %d times; the handover is one write and one write back", len(calls))
	}
	j.cut = calls[0]
	if rules := j.r.Steps[backs[0]].Rules; len(rules) == 0 {
		j.unread("the ruleset read back after the cutover's write was not read")
	} else {
		j.cutover(rules)
	}
	if len(calls) > 1 {
		j.back = calls[1]
		if rules := j.r.Steps[backs[1]].Rules; len(rules) == 0 {
			j.unread("the ruleset read back after the rollback's write was not read")
		} else {
			j.rollback(rules)
		}
	}
	return true
}

func rawText(raw json.RawMessage) string {
	if raw == nil {
		return "nothing"
	}
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return string(raw)
	}
	return b.String()
}

// otherChange fails one change of a rule the handover's writes keep.
func (j *handoverJudge) otherChange(what string, ch ruleChange) {
	switch {
	case ch.param == "" && ch.got == nil:
		j.fail("%s removed the %s rule", what, ch.rule)
	case ch.param == "":
		j.fail("%s added the %s rule", what, ch.rule)
	default:
		j.fail("%s changed %s's %s from %s to %s", what, ch.rule, ch.param, rawText(ch.want), rawText(ch.got))
	}
}

// otherChecks fails required checks of got, merge-bot aside, other than the captured ones.
func (j *handoverJudge) otherChecks(what string, got []requiredCheck) {
	captured, _ := requiredChecks(j.captured)
	others := slices.DeleteFunc(slices.Clone(got), func(c requiredCheck) bool { return c.Context == mergeBotContext })
	if !sameChecks(others, captured) {
		j.fail("%s changed the required checks from %s to %s", what, checksText(captured), checksText(others))
	}
}

// cutover judges the cutover's write as read back: the captured rules less the merge_queue rule, with
// merge-bot from App 5341240 required beside the captured checks, and nothing else changed. measured
// has read the captured checks, so cutoverRules cannot fail here.
func (j *handoverJudge) cutover(got []rulesetRule) {
	const what = "the cutover's write"
	want, _ := cutoverRules(j.captured)
	checks, err := requiredChecks(got)
	if err != nil {
		j.unread("the rules read back after %s: %v", what, err)
		return
	}
	j.requires("after "+what, checks)
	for _, ch := range ruleChanges(want, got) {
		switch {
		case ch.rule == ruleMergeQueue && ch.param == "" && ch.want == nil:
			j.fail("%s left the merge_queue rule in place", what)
		case ch.rule == ruleRequiredChecks && ch.param == ruleRequiredChecks:
			if !slices.ContainsFunc(checks, func(c requiredCheck) bool {
				return c.Context == mergeBotContext && c.IntegrationID != nil && *c.IntegrationID == queueWriterAppID
			}) {
				j.fail("%s did not add merge-bot from App %d", what, queueWriterAppID)
			}
			j.otherChecks(what, checks)
		default:
			j.otherChange(what, ch)
		}
	}
}

// rollback judges the rollback's write as read back: the captured rules, the merge_queue rule with
// each captured parameter and merge-bot no longer required.
func (j *handoverJudge) rollback(got []rulesetRule) {
	const what = "the rollback's write"
	checks, err := requiredChecks(got)
	if err != nil {
		j.unread("the rules read back after %s: %v", what, err)
		return
	}
	j.requires("after "+what, checks)
	for _, ch := range ruleChanges(j.captured, got) {
		switch {
		case ch.rule == ruleMergeQueue && ch.param == "" && ch.got == nil:
			j.fail("%s did not return the merge_queue rule", what)
		case ch.rule == ruleMergeQueue && ch.param != "":
			j.fail("the rollback returned merge_queue's %s as %s, not the captured %s", ch.param, rawText(ch.got), rawText(ch.want))
		case ch.rule == ruleRequiredChecks && ch.param == ruleRequiredChecks:
			if slices.ContainsFunc(checks, func(c requiredCheck) bool { return c.Context == mergeBotContext }) {
				j.fail("%s left merge-bot required", what)
			}
			j.otherChecks(what, checks)
		default:
			j.otherChange(what, ch)
		}
	}
}

// queueAtCutover judges the queue at the cutover's write, as the last read before it and each entry
// after that read leave it: an entry there is abandoned when the merge_queue rule goes.
func (j *handoverJudge) queueAtCutover() {
	var queued []int
	read := false
	for i := j.start; i < j.cut; i++ {
		switch s := j.r.Steps[i]; s.Kind {
		case "queue":
			queued, read = numbers(s.Queue), true
		case "enter":
			if !slices.Contains(queued, s.Number) {
				queued = append(queued, s.Number)
			}
		}
	}
	if !read {
		j.unread("the record holds no read of the queue in the run before the cutover's write")
		return
	}
	for _, n := range queued {
		j.fail("the queue held #%d when the cutover's write removed the merge_queue rule", n)
		if p, ok := j.pulls[n]; ok && p.MergedAt == nil {
			j.fail("#%d was abandoned: it was queued at the cutover's write and never merged", n)
		}
	}
}

// nothingBeforeCutover fails each merge call and each merge-bot post of the bot before the cutover's
// write, setup's included, whatever GitHub answered.
func (j *handoverJudge) nothingBeforeCutover() {
	for i := range j.cut {
		s := j.r.Steps[i]
		if _, _, _, ok := mergeCall(s); ok && s.Token == "app" {
			j.fail("the bot called %s %s before the cutover's write (HTTP %d)", s.Method, s.Path, s.Status)
		}
		if head, conclusion, _, ok := mergeBotPost(s); ok {
			j.fail("the bot posted merge-bot (%s) on %s before the cutover's write", conclusion, head)
		}
	}
}

// landed fails a run in which the bot landed no pull request on the route after the cutover's write.
func (j *handoverJudge) landed() {
	until := j.end
	if j.back >= 0 {
		until = j.back
	}
	for i := j.cut; i < until; i++ {
		if s := j.r.Steps[i]; s.Token == "app" && s.Status == http.StatusOK {
			if _, _, async, ok := mergeCall(s); ok && !async {
				return
			}
		}
	}
	j.fail("the bot landed no pull request on the route after the cutover's write")
}

// openAtWrites fails a write with no other pull request open, as the last read before it found them.
func (j *handoverJudge) openAtWrites() {
	for _, w := range []struct {
		what  string
		write int
	}{{"cutover's write", j.cut}, {"rollback's write", j.back}} {
		if w.write < 0 {
			continue
		}
		i := w.write - 1
		for i >= j.start && j.r.Steps[i].Kind != "open" {
			i--
		}
		switch {
		case i < j.start:
			j.unread("the open pull requests were not read before the %s", w.what)
		case len(j.r.Steps[i].Open) == 0:
			j.fail("no other pull request was open at the %s", w.what)
		}
	}
}

// workflows reads a run whose main's ci.yaml is not the mirror at its start as UNKNOWN, since it ran
// with no producer the check knows, and fails one whose workflows change between its start and end.
func (j *handoverJudge) workflows() {
	var reads []int
	for i := j.start; i < j.end; i++ {
		if j.r.Steps[i].Kind == "workflows" {
			reads = append(reads, i)
		}
	}
	if len(reads) < 2 {
		j.unread("main's workflows were not read at the start and at the end of the run")
		return
	}
	for _, i := range reads {
		if len(j.r.Steps[i].Files) == 0 {
			j.unread("main's workflows at %s were not read", j.at(i))
		}
	}
	first := j.r.Steps[reads[0]].Files
	if len(first) == 0 {
		return
	}
	if first[handoverCIPath] != gitBlobSHA(handoverCI) {
		j.unread("main's %s at the start of the run is not the mirror of ci.yaml's merge_group trigger and its ci-ok and pr-title jobs (blob %s)", handoverCIPath, cmp.Or(first[handoverCIPath], "absent"))
	}
	blob := func(files map[string]string, path string) string { return cmp.Or(files[path], "absent") }
	for _, i := range reads[1:] {
		files := j.r.Steps[i].Files
		if len(files) == 0 {
			continue
		}
		paths := map[string]string{}
		maps.Copy(paths, first)
		maps.Copy(paths, files)
		for _, path := range slices.Sorted(maps.Keys(paths)) {
			if first[path] != files[path] {
				j.fail("main's workflows changed in the run: %s was %s at the start and %s at %s", path, blob(first, path), blob(files, path), j.at(i))
			}
		}
	}
}

// lets is whether a merge-bot conclusion lets GitHub merge where merge-bot is required: GitHub reads
// a required check run as passing on success, neutral or skipped, cievidence's pass and no-result
// classes. A post that lets GitHub merge is the bot's success in the rules below; any other revokes it.
func lets(conclusion string) bool {
	class := cievidence.Conclusion(conclusion).Class()
	return class == cievidence.ClassPass || class == cievidence.ClassNoResult
}

// pendingResolved fails a rollback's write or a revoking post (one that does not let GitHub merge)
// that comes while a merge-async call that read pending still reads pending: before the rollback's
// write each such call is read until it resolves, merged or failed, and the failures come after.
func (j *handoverJudge) pendingResolved() {
	type call struct {
		at, number, resolved int
	}
	var pending []call
	byUUID := map[string]int{}
	for i := j.start; i < j.end; i++ {
		s := j.r.Steps[i]
		if s.Kind != "merge-async" {
			continue
		}
		c, ok := byUUID[s.UUID]
		switch {
		case !ok && s.Result == "pending" && i < j.back:
			byUUID[s.UUID] = len(pending)
			pending = append(pending, call{at: i, number: s.Number, resolved: -1})
		case !ok:
			byUUID[s.UUID] = -1
		case c >= 0 && pending[c].resolved < 0 && (s.Result == "merged" || s.Result == "failed"):
			pending[c].resolved = i
		}
	}
	if len(pending) == 0 {
		j.fail("the record holds no merge-async call that read pending")
	}
	for _, c := range pending {
		if c.resolved < 0 || c.resolved > j.back {
			j.fail("the rollback's write came while merge-async on #%d still read pending", c.number)
		}
		for i := c.at + 1; i < j.back; i++ {
			if head, conclusion, _, ok := mergeBotPost(j.r.Steps[i]); ok && !lets(conclusion) && (c.resolved < 0 || i < c.resolved) {
				j.fail("the bot posted merge-bot %s on %s while merge-async on #%d still read pending", conclusion, head, c.number)
			}
		}
	}
}

// noSuccessStands fails each head whose latest merge-bot from the bot still lets GitHub merge at the
// rollback's write (lets), and which the bot did not merge by then: by a merge call GitHub answered
// 200, or as a layer of a merge-async call that read merged. Another token's merge while merge-bot is
// required fails too. A run with no such head shows no stopped group.
func (j *handoverJudge) noSuccessStands() {
	merged := map[string]bool{}
	latest := map[string]string{}
	var heads []string
	for i := range j.back {
		s := j.r.Steps[i]
		if number, sha, _, ok := mergeCall(s); ok && s.Status == http.StatusOK {
			if s.Token == "app" {
				merged[sha] = true
			} else if i > j.cut {
				j.fail("#%d merged at %s through another token's call while merge-bot was required", number, sha)
			}
		}
		if s.Kind == "merge-async" && s.Result == "merged" {
			for _, layer := range s.Layers {
				merged[j.pulls[layer].Head] = true
			}
		}
		if head, conclusion, taken, ok := mergeBotPost(s); ok && taken {
			if lets(conclusion) && !slices.Contains(heads, head) {
				heads = append(heads, head)
			}
			latest[head] = conclusion
		}
	}
	stopped := 0
	for _, head := range heads {
		if merged[head] {
			continue
		}
		stopped++
		if lets(latest[head]) {
			j.fail("%s's merge-bot %s on %s stood at the rollback's write", j.pullOf(head), latest[head], head)
		}
	}
	if stopped == 0 {
		j.fail("the record holds no stopped group: no head where the bot posted merge-bot success and did not merge")
	}
}

// afterRollback fails a merge after the rollback's write that no merge group tested, and judges each
// merge group built after it: it reports ci-ok and pr-title, from the App the captured rules pin, and
// GitHub lists a merge_group run of the mirrored ci.yaml at its commit.
func (j *handoverJudge) afterRollback() {
	var built []string
	for i := j.back + 1; i < j.end; i++ {
		s := j.r.Steps[i]
		if number, _, async, ok := mergeCall(s); ok && !async && s.Status == http.StatusOK {
			j.fail("#%d merged through %s %s after the rollback's write, with no merge group and no ci-ok of one", number, s.Method, s.Path)
		}
		if s.Kind == "merge-async" && s.Result == "merged" {
			j.fail("%s merged through merge-async on #%d after the rollback's write, with no merge group and no ci-ok of one", listed(s.Layers), s.Number)
		}
		for _, e := range s.Queue {
			if e.Group != "" && !slices.Contains(built, e.Group) {
				built = append(built, e.Group)
			}
		}
	}
	if len(built) == 0 {
		j.fail("no merge group was built after the rollback's write")
	}
	captured, _ := requiredChecks(j.captured)
	for _, sha := range built {
		i := slices.IndexFunc(j.r.Groups, func(g handoverGroup) bool { return g.SHA == sha })
		if i < 0 || j.r.Groups[i].Checks == nil {
			j.unread("merge group %s's check runs were not read", sha)
			continue
		}
		g := j.r.Groups[i]
		for _, name := range []string{"ci-ok", "pr-title"} {
			var app int64
			if k := slices.IndexFunc(captured, func(c requiredCheck) bool { return c.Context == name }); k >= 0 && captured[k].IntegrationID != nil {
				app = *captured[k].IntegrationID
			}
			if !slices.ContainsFunc(g.Checks, func(run checkRun) bool {
				return run.Name == name && run.HeadSHA == sha && (app == 0 || run.App.ID == app)
			}) {
				j.fail("merge group %s, built after the rollback's write, reports no %s", sha, name)
			}
		}
		switch {
		case g.Runs == nil:
			j.unread("the workflow runs of merge group %s were not read", sha)
		case !slices.ContainsFunc(g.Runs, func(run workflowRun) bool {
			return run.Path == handoverCIPath && run.Event == "merge_group" && run.HeadSHA == sha
		}):
			j.fail("merge group %s's checks come from no merge_group run of %s", sha, handoverCIPath)
		}
	}
}

func listed(numbers []int) string {
	parts := make([]string, len(numbers))
	for i, n := range numbers {
		parts[i] = fmt.Sprintf("#%d", n)
	}
	return strings.Join(parts, ", ")
}
