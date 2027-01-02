package beside

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

const pullRequestsKept = 1024
const supersededRunsKept = 1024

type pullRequestView struct {
	Skip        bool
	Text        string
	Unfollow    []string
	Pull        string
	Position    lifecyclePosition
	Closed      bool
	Reopened    bool
	Settled     string
	HeadAtOffer string
	RunIDs      map[uint64]bool
	Result      shownSettlement
}

type pullRequestHead struct {
	sha      string
	position lifecyclePosition
}

type lifecyclePosition struct {
	at      int64
	arrival uint64
}

func (p lifecyclePosition) after(other lifecyclePosition) bool {
	return p.at > other.at || p.at == other.at && p.arrival > other.arrival
}

type checkResult struct {
	result  checksResult
	failing [sha256.Size]byte
}

type shownSettlement struct {
	checkResult
	order uint64
}

type pullRequests struct {
	clock           uint64
	heads           remembered[pullRequestHead]
	replaced        remembered[struct{}]
	lifecycleEvents remembered[lifecyclePosition]
	reopened        remembered[lifecyclePosition]
	shown           remembered[shownSettlement]
	pending         map[string]map[uint64]checkResult
	superseded      remembered[*supersededRuns]
}

type supersededRuns struct {
	ids   map[uint64]bool
	order []uint64
}

func (s *supersededRuns) add(ids []uint64) {
	for _, id := range ids {
		if id == 0 || id > maxSafeInteger || s.ids[id] {
			continue
		}
		if len(s.order) == supersededRunsKept {
			delete(s.ids, s.order[0])
			s.order = s.order[1:]
		}
		s.ids[id] = true
		s.order = append(s.order, id)
	}
}

type followSnapshot struct {
	topics   []string
	local    []string
	reopened map[string]pullDelivery
}

func viewPullRequest(seen *pullRequests, e listenerwire.Envelope, subject string, follows followSnapshot) pullRequestView {
	pr, ok := readPullRequestTopic(subject)
	if e.Source != "github" || !ok || !pr.viewed() {
		return pullRequestView{}
	}
	if len(pr.rest) == 0 {
		return seen.lifecycle(e, pr, follows)
	}
	if slices.ContainsFunc(follows.topics, func(topic string) bool { return namesExactly(topic, subject) }) {
		return pullRequestView{}
	}
	return seen.settled(e, subject, pr)
}

type pullRequestLifecycle struct {
	Kind      string `json:"kind"`
	Action    string `json:"action"`
	HeadSHA   string `json:"head_sha"`
	Before    string `json:"before"`
	UpdatedAt string `json:"updated_at"`
}

var pullRequestSummary = regexp.MustCompile(`^pr ([a-z_]+): ([^/\s]+)/([^/#\s]+)#([1-9][0-9]*)(?:\s|$)`)

func readPullRequest(e listenerwire.Envelope, pr pullRequestTopic) pullRequestLifecycle {
	var event pullRequestLifecycle
	if json.Unmarshal([]byte(e.Payload), &event) == nil && event.Kind == "pr" && event.Action != "" {
		return event
	}
	match := pullRequestSummary.FindStringSubmatch(e.PayloadSummary)
	if len(match) == 0 || contracts.SanitizeSubjectSegment(match[2]) != pr.owner ||
		contracts.SanitizeSubjectSegment(match[3]) != pr.repo || match[4] != pr.number {
		return pullRequestLifecycle{}
	}
	action := match[1]
	if action == "merged" {
		action = "closed"
	}
	return pullRequestLifecycle{Action: action}
}

func (p *pullRequests) lifecycle(e listenerwire.Envelope, pr pullRequestTopic, follows followSnapshot) pullRequestView {
	event, pull := readPullRequest(e, pr), pr.key()
	at := e.IssuedAt
	if updated, err := time.Parse(time.RFC3339Nano, event.UpdatedAt); err == nil {
		at = updated.UnixMilli()
	}
	p.clock++
	position := lifecyclePosition{at: at, arrival: p.clock}
	replay := false
	if e.EventID != "" {
		key := pull + "@" + e.EventID
		if first, known := p.lifecycleEvents.get(key); known {
			position = first
			replay = true
		}
		p.lifecycleEvents.put(key, position)
	}
	if !replay {
		before := ""
		if event.Action == "synchronize" && event.Before != event.HeadSHA {
			before = event.Before
			if before != "" {
				p.replaced.put(pull+"@"+before, struct{}{})
			}
		}
		if event.HeadSHA != "" {
			p.learnHead(pull, before, event.HeadSHA, position)
		}
	}
	switch event.Action {
	case "closed":
		if p.reopenedSince(pull, position) {
			return pullRequestView{}
		}
		return pullRequestView{
			Pull: pull, Position: position, Closed: true,
			Unfollow: slices.DeleteFunc(slices.Clone(follows.topics), func(topic string) bool { return !pr.namedBy(topic) }),
		}
	case "reopened":
		if reopened, known := p.reopened.get(pull); !known || position.after(reopened) {
			p.reopened.put(pull, position)
		}
		return pullRequestView{Pull: pull, Position: position, Reopened: true}
	case "", "dequeued":
		return pullRequestView{}
	default:
		return pullRequestView{Skip: true}
	}
}

func (p *pullRequests) learnHead(pull, before, sha string, position lifecyclePosition) {
	head, known := p.heads.get(pull)
	key := pull + "@" + sha
	_, replaced := p.replaced.get(key)
	switch {
	case !known || before != "" && head.sha == before || position.at > head.position.at:
		if known && head.sha != sha {
			p.replaced.put(pull+"@"+head.sha, struct{}{})
		}
		p.replaced.remove(key)
		if known {
			position.at = max(position.at, head.position.at)
		}
		p.heads.put(pull, pullRequestHead{sha, position})
	case position.at < head.position.at:
		if head.sha != sha {
			p.replaced.put(key, struct{}{})
		}
	case position.after(head.position) && !replaced:
		p.heads.put(pull, pullRequestHead{sha, position})
	}
}

func (p *pullRequests) reopenedSince(pull string, closed lifecyclePosition) bool {
	reopened, known := p.reopened.get(pull)
	return known && reopened.at >= closed.at
}

func closeCardText(e listenerwire.Envelope, subject string, topics, local []string) string {
	left := without(topics, without(forms(local), local))
	var commands []string
	for _, topic := range left {
		commands = append(commands, "envoy topic follow '"+strings.ReplaceAll(topic, "'", `'\''`)+"'")
	}
	return cardText(e, subject) + "\n\nThis session stops following these topics once the card is saved: " +
		strings.Join(left, ", ") + ". To follow again:\n" + strings.Join(commands, "\n")
}

func (p *pullRequests) settled(e listenerwire.Envelope, subject string, pr pullRequestTopic) pullRequestView {
	pull := pr.key()
	var sum settlement
	if json.Unmarshal([]byte(e.Payload), &sum) != nil || sum.Kind != "checks" && !sum.cut() {
		sum = settlement{truncated: true}
	}
	settled := pull + "@" + sum.SHA
	result, runs, ids := sum.result()
	if sum.cut() {
		result = sum.summaryResult(e.PayloadSummary)
	}
	if sum.SHA != "" && p.obsolete(pull, settled, ids) {
		return pullRequestView{Skip: true}
	}
	names, _ := json.Marshal(sum.failingNames())
	shown := shownSettlement{checkResult: checkResult{result, sha256.Sum256(names)}}
	if sum.SHA == "" || sum.cut() {
		settled = ""
	} else {
		if len(sum.SupersededIDs) != 0 {
			prior, known := p.superseded.get(settled)
			if !known {
				prior = &supersededRuns{ids: make(map[uint64]bool)}
			}
			prior.add(sum.SupersededIDs)
			p.superseded.put(settled, prior)
		}
		if p.shownWithNoChange(settled, shown.checkResult) {
			return pullRequestView{Skip: true}
		}
		p.clock++
		shown.order = p.clock
		if p.pending == nil {
			p.pending = make(map[string]map[uint64]checkResult)
		}
		if p.pending[settled] == nil {
			p.pending[settled] = make(map[uint64]checkResult)
		}
		p.pending[settled][shown.order] = shown.checkResult
	}
	sum.Repo, sum.Number = firstOf(sum.Repo, pr.owner+"/"+pr.repo), pr.number
	e.Payload, e.PayloadSummary = sum.short(result, runs, subject), ""
	if sum.cut() {
		e.Payload += "\nThe settlement text is incomplete. Read the pull request checks on GitHub."
	}
	head, _ := p.heads.get(pull)
	return pullRequestView{Text: cardText(e, subject), Pull: pull, Settled: settled, HeadAtOffer: head.sha, Result: shown, RunIDs: ids}
}

func (p *pullRequests) obsolete(pull, settled string, ids map[uint64]bool) bool {
	if _, replaced := p.replaced.get(settled); replaced {
		head, _ := p.heads.get(pull)
		if pull+"@"+head.sha != settled {
			return true
		}
	}
	if superseded, known := p.superseded.get(settled); known {
		for id := range ids {
			if superseded.ids[id] {
				return true
			}
		}
	}
	return false
}

func (p *pullRequests) canWrite(view pullRequestView) bool {
	head, known := p.heads.get(view.Pull)
	if known && head.sha != view.HeadAtOffer && view.Pull+"@"+head.sha != view.Settled {
		return false
	}
	last, shown := p.shown.get(view.Settled)
	return (!shown || last.checkResult != view.Result.checkResult) && !p.obsolete(view.Pull, view.Settled, view.RunIDs)
}

func (p *pullRequests) shownWithNoChange(key string, result checkResult) bool {
	last, shown := p.shown.get(key)
	if !shown || last.checkResult != result {
		return false
	}
	for order, pending := range p.pending[key] {
		if order > last.order && pending != result {
			return false
		}
	}
	return true
}

func (p *pullRequests) finished(view pullRequestView, shown bool) {
	if view.Settled == "" {
		return
	}
	delete(p.pending[view.Settled], view.Result.order)
	if len(p.pending[view.Settled]) == 0 {
		delete(p.pending, view.Settled)
	}
	if last, known := p.shown.get(view.Settled); shown && (!known || last.order < view.Result.order) {
		p.shown.put(view.Settled, view.Result)
	}
}

type checksResult string

const (
	checksPassed     checksResult = "passed"
	checksFailed     checksResult = "failed"
	checksIncomplete checksResult = "incomplete"
	checksUnknown    checksResult = "unknown"
)

const (
	failingChecksShown = 20
	checkNameMost      = 120
	checkLinkMost      = 256
	repositoryMost     = 256
	commitMost         = 64
)

var runGroups = []string{"passed", "failed", "cancelled", "skipped", "running", "queued"}

var cutMarkers = []string{"payload_omitted", "payload_truncated", "body_truncated"}

type settlement struct {
	Kind          string
	Repo          string
	Number        string
	SHA           string
	Superseded    bool
	SupersededIDs []uint64
	Failing       []failingCheck
	Details       json.RawMessage
	Counts        map[string]int
	CountsOf      string
	GroupCounts   map[string]int
	truncated     bool
}

type failingCheck struct {
	Name string
	URL  string
}

func (s *settlement) UnmarshalJSON(raw []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	*s = settlement{
		Kind: textOf(fields["kind"]), Repo: textOf(fields["repo"]), Number: textOf(fields["number"]), SHA: textOf(fields["sha"]),
		Superseded: textOf(fields["superseded_settlement"]) == "true", Counts: map[string]int{},
	}
	for _, marker := range cutMarkers {
		var flag any
		if json.Unmarshal(fields[marker], &flag) == nil && (flag == true || flag == "true") {
			s.truncated = true
		}
	}
	if !s.truncated {
		s.Details, s.Failing = fields["check_run_details"], failingChecksOf(fields["failing_checks"])
		s.SupersededIDs = runIDsOf(fields["superseded_run_ids"])
	}
	rawCounts := fieldsOf(fields["run_counts"])
	s.CountsOf = "runs"
	if rawCounts == nil || s.cut() {
		s.GroupCounts = make(map[string]int)
		for _, group := range runGroups {
			s.GroupCounts[group] = countOf(fieldsOf(fields[group])["count"])
		}
	}
	if rawCounts == nil {
		s.Counts, s.CountsOf = s.GroupCounts, "checks"
	} else {
		for _, group := range slices.Concat(runGroups, []string{"unresolved"}) {
			s.Counts[group] = countOf(rawCounts[group])
		}
	}
	return nil
}

func (s *settlement) summaryResult(headline string) checksResult {
	if result := resultOfCounts(s.Counts); result != checksUnknown {
		return result
	}
	if s.CountsOf == "runs" {
		if result := resultOfCounts(s.GroupCounts); result != checksUnknown {
			s.Counts, s.CountsOf = s.GroupCounts, "checks"
			return result
		}
	}
	return resultOfHeadline(headline)
}

var checksHeadline = regexp.MustCompile(`^checks settled on [^/\s]+/[^/#\s]+#[1-9][0-9]* @ [[:xdigit:]]{1,7}: `)

func resultOfHeadline(headline string) checksResult {
	prefix := checksHeadline.FindStringIndex(headline)
	if prefix == nil {
		return checksUnknown
	}
	groups, _, _ := strings.Cut(headline[prefix[1]:], ";")
	if strings.HasPrefix(groups, "incomplete, ") {
		return checksIncomplete
	}
	counts := make(map[string]int)
	for _, item := range strings.Split(strings.TrimSuffix(groups, " (re-settled)"), ", ") {
		number, group, found := strings.Cut(item, " ")
		if count, err := strconv.Atoi(number); found && err == nil && count >= 0 && slices.Contains(runGroups, group) {
			counts[group] = count
		}
	}
	result := resultOfCounts(counts)
	if result == checksPassed && strings.HasSuffix(groups, "…") {
		return checksUnknown
	}
	return result
}

func (s settlement) cut() bool {
	return s.truncated
}

func runIDsOf(raw json.RawMessage) []uint64 {
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil {
		return nil
	}
	var ids []uint64
	for _, entry := range entries {
		var id uint64
		if json.Unmarshal(entry, &id) == nil && id > 0 && id <= maxSafeInteger {
			ids = append(ids, id)
		}
	}
	return ids
}

func failingChecksOf(raw json.RawMessage) []failingCheck {
	var listed []json.RawMessage
	if json.Unmarshal(raw, &listed) != nil {
		return nil
	}
	var checks []failingCheck
	for _, one := range listed {
		check := fieldsOf(one)
		if name := textOf(check["name"]); name != "" {
			checks = append(checks, failingCheck{Name: name, URL: textOf(check["url"])})
		}
	}
	return checks
}

func fieldsOf(raw json.RawMessage) map[string]json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	return fields
}

func textOf(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return ""
	}
	return text
}

func countOf(raw json.RawMessage) int {
	var count int
	if json.Unmarshal(raw, &count) != nil || count < 0 {
		return 0
	}
	return count
}

func (s settlement) failingNames() []string {
	var names []string
	for _, check := range s.Failing {
		names = append(names, check.Name)
	}
	slices.Sort(names)
	return names
}

func (s settlement) result() (checksResult, map[string]int, map[uint64]bool) {
	var details []struct {
		Name          string          `json:"name"`
		ID            uint64          `json:"id"`
		Group         string          `json:"group"`
		Disposition   string          `json:"disposition"`
		Status        json.RawMessage `json:"status"`
		Conclusion    json.RawMessage `json:"conclusion"`
		AppID         json.RawMessage `json:"app_id"`
		CheckSuiteID  json.RawMessage `json:"check_suite_id"`
		URL           json.RawMessage `json:"url"`
		Workflow      json.RawMessage `json:"workflow"`
		WorkflowPath  json.RawMessage `json:"workflow_path"`
		WorkflowRunID json.RawMessage `json:"workflow_run_id"`
		WorkflowEvent json.RawMessage `json:"workflow_event"`
		RunAttempt    json.RawMessage `json:"run_attempt"`
	}
	if json.Unmarshal(s.Details, &details) != nil || len(details) == 0 {
		return checksUnknown, nil, nil
	}
	runs := map[string]int{}
	ids := make(map[uint64]bool, len(details))
	for _, run := range details {
		fields := []json.RawMessage{run.Status, run.Conclusion, run.CheckSuiteID, run.URL, run.Workflow, run.WorkflowPath, run.WorkflowRunID, run.WorkflowEvent}
		if run.Name == "" || !slices.Contains(runGroups, run.Group) || run.ID == 0 || run.ID > maxSafeInteger || ids[run.ID] ||
			slices.ContainsFunc(fields, func(raw json.RawMessage) bool { return len(raw) > 0 && raw[0] != '"' }) ||
			!absentOrSafeInteger(run.AppID, false) || !absentOrSafeInteger(run.RunAttempt, true) {
			return checksUnknown, nil, nil
		}
		ids[run.ID] = true
		switch run.Disposition {
		case "current":
			runs[run.Group]++
		case "unresolved":
			runs["unresolved"]++
		default:
			return checksUnknown, nil, nil
		}
	}
	return resultOfCounts(runs), runs, ids
}

func resultOfCounts(counts map[string]int) checksResult {
	switch {
	case counts["unresolved"] > 0:
		return checksIncomplete
	case counts["failed"] > 0 || counts["cancelled"] > 0:
		return checksFailed
	case counts["running"] > 0 || counts["queued"] > 0:
		return checksIncomplete
	case counts["passed"] > 0:
		return checksPassed
	}
	return checksUnknown
}

const maxSafeInteger = 1<<53 - 1

func absentOrSafeInteger(raw json.RawMessage, signed bool) bool {
	if len(raw) == 0 {
		return true
	}
	var number *int64
	return json.Unmarshal(raw, &number) == nil && number != nil && *number >= -maxSafeInteger && *number <= maxSafeInteger &&
		(signed || *number >= 0)
}

func (s settlement) short(result checksResult, runs map[string]int, subject string) string {
	var out strings.Builder
	fmt.Fprintf(&out, "repository: %s\npull_request: %s\nsha: %s\nresult: %s\n",
		oneLine(s.Repo, repositoryMost), oneLine(s.Number, commitMost), oneLine(s.SHA, commitMost), result)
	counted, what := runs, "runs"
	if runs == nil {
		counted, what = s.Counts, s.CountsOf
	}
	var counts []string
	for _, group := range slices.Concat(runGroups, []string{"unresolved"}) {
		if counted[group] > 0 {
			counts = append(counts, fmt.Sprint(counted[group], " ", group))
		}
	}
	if len(counts) > 0 {
		fmt.Fprintf(&out, "%s: %s\n", what, strings.Join(counts, ", "))
	}
	if len(s.Failing) > 0 {
		out.WriteString("failing_checks:\n")
		for _, check := range s.Failing[:min(len(s.Failing), failingChecksShown)] {
			fmt.Fprintf(&out, "- %s: %s\n", oneLine(check.Name, checkNameMost), checkLink(check.URL))
		}
		if omitted := len(s.Failing) - failingChecksShown; omitted > 0 {
			fmt.Fprintf(&out, "failing_checks_omitted: %d\n", omitted)
		}
	}
	if s.Superseded {
		out.WriteString("This result replaces an earlier one for the same commit.\n")
	}
	fmt.Fprintf(&out, "This is the result alone. To get every run, follow the topic by its own name: envoy topic follow %s", subject)
	return out.String()
}

func oneLine(text string, most int) string {
	runes := []rune(strings.Join(strings.Fields(text), " "))
	if len(runes) <= most {
		return string(runes)
	}
	return string(runes[:most-1]) + "…"
}

func checkLink(link string) string {
	if fields := strings.Fields(link); len(fields) == 1 && len([]rune(fields[0])) <= checkLinkMost {
		return fields[0]
	}
	return "no link"
}

var pullRequestKinds = []string{"pr", "pr_workflow", "stream"}

type pullRequestTopic struct {
	owner, repo, kind, number string
	rest                      []string
}

func readPullRequestTopic(topic string) (pullRequestTopic, bool) {
	tokens := strings.Split(strings.TrimPrefix(topic, bus.NotificationTopicPrefix), ".")
	if len(tokens) < 5 || tokens[0] != "github" || !slices.Contains(pullRequestKinds, tokens[3]) || !pullRequestNumber(tokens[4]) ||
		!wellFormed(topic) || slices.ContainsFunc(tokens[1:3], func(token string) bool { return token == "*" || token == ">" }) {
		return pullRequestTopic{}, false
	}
	return pullRequestTopic{owner: tokens[1], repo: tokens[2], kind: tokens[3], number: tokens[4], rest: tokens[5:]}, true
}

func (t pullRequestTopic) key() string {
	return t.owner + "." + t.repo + ".pr." + t.number
}

func (t pullRequestTopic) namedBy(topic string) bool {
	other, ok := readPullRequestTopic(topic)
	return ok && other.owner == t.owner && other.repo == t.repo && other.number == t.number
}

func (t pullRequestTopic) viewed() bool {
	return t.kind == "pr" && (len(t.rest) == 0 || len(t.rest) == 1 && t.rest[0] == "checks")
}

func namesExactly(topic, subject string) bool {
	return strings.TrimSuffix(strings.TrimPrefix(topic, bus.NotificationTopicPrefix), ".>") == strings.TrimPrefix(subject, bus.NotificationTopicPrefix)
}

func pullRequestBase(topic string) (string, bool) {
	t, ok := readPullRequestTopic(topic)
	if !ok || len(t.rest) == 0 {
		return "", false
	}
	return bus.NotificationTopicPrefix + "github." + t.key(), true
}

func namedPullRequestBase(topic string) (string, bool) {
	t, ok := readPullRequestTopic(strings.TrimSuffix(topic, ".>"))
	if !ok || t.kind != "pr" || len(t.rest) != 0 {
		return "", false
	}
	return bus.NotificationTopicPrefix + "github." + t.key(), true
}

func withPullRequests(added, already, had, optedOut []string) ([]string, []string) {
	for _, topic := range slices.Concat(added, already) {
		base, pull := pullRequestBase(topic)
		switch {
		case !pull, slices.Contains(optedOut, base), slices.Contains(added, base), slices.Contains(already, base):
		case slices.Contains(had, base):
			already = append(already, base)
		default:
			added = append(added, base)
		}
	}
	return added, already
}

func pullRequestNumber(text string) bool {
	return text != "" && text[0] != '0' && strings.Trim(text, "0123456789") == ""
}

type remembered[V any] struct {
	values map[string]V
	order  []string
}

func (k *remembered[V]) get(key string) (V, bool) {
	value, there := k.values[key]
	return value, there
}

func (k *remembered[V]) remove(key string) {
	if at := slices.Index(k.order, key); at >= 0 {
		k.order = slices.Delete(k.order, at, at+1)
		delete(k.values, key)
	}
}

func (k *remembered[V]) put(key string, value V) {
	if k.values == nil {
		k.values = map[string]V{}
	}
	if at := slices.Index(k.order, key); at >= 0 {
		k.order = slices.Delete(k.order, at, at+1)
	}
	k.order = append(k.order, key)
	k.values[key] = value
	if len(k.order) > pullRequestsKept {
		delete(k.values, k.order[0])
		k.order = slices.Delete(k.order, 0, 1)
	}
}
