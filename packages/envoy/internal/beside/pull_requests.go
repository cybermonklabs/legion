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

type pullRequestView struct {
	Skip       bool
	Text       string
	Unfollow   []string
	Pull       string
	Position   lifecyclePosition
	Closed     bool
	Reopened   bool
	Merged     bool
	Checks     bool
	Full       bool
	Commit     string
	ShortSHA   bool
	OfferedKey string
	Version    settlementVersion
	Result     shownSettlement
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
	order  uint64
	handed uint64
}

type settlementVersion struct {
	generation *uint64
	issuedAt   int64
}

func (v settlementVersion) olderThan(other settlementVersion) bool {
	return v.generation != nil && other.generation != nil && *v.generation < *other.generation &&
		v.issuedAt > 0 && other.issuedAt > 0 && v.issuedAt < other.issuedAt
}

func (v settlementVersion) advances(other settlementVersion) bool {
	return v.generation != nil && (other.generation == nil || *v.generation > *other.generation || v.issuedAt > other.issuedAt)
}

type inFlightSettlement struct {
	key    string
	result shownSettlement
}

type pullRequests struct {
	clock           uint64
	heads           remembered[pullRequestHead]
	replaced        remembered[struct{}]
	commits         remembered[struct{}]
	lifecycleEvents remembered[lifecyclePosition]
	reopened        remembered[lifecyclePosition]
	shown           remembered[shownSettlement]
	latest          remembered[settlementVersion]
	pending         map[string]map[uint64]checkResult
	inFlight        map[string]inFlightSettlement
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
	full := slices.ContainsFunc(follows.topics, func(topic string) bool { return namesExactly(topic, subject) })
	return seen.settled(e, subject, pr, full)
}

type pullRequestLifecycle struct {
	Kind      string          `json:"kind"`
	Action    string          `json:"action"`
	HeadSHA   string          `json:"head_sha"`
	Before    string          `json:"before"`
	UpdatedAt string          `json:"updated_at"`
	Merged    json.RawMessage `json:"merged"`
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
	if match[1] == "merged" {
		return pullRequestLifecycle{Action: "closed", Merged: json.RawMessage("true")}
	}
	return pullRequestLifecycle{Action: match[1]}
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
	if !replay && event.HeadSHA != "" {
		before := ""
		if event.Action == "synchronize" && event.Before != event.HeadSHA {
			before = event.Before
		}
		p.learnHead(pull, before, event.HeadSHA, position)
	}
	switch event.Action {
	case "closed":
		merged := string(event.Merged) == "true" || textOf(event.Merged) == "true"
		if p.reopenedSince(pull, position, merged) {
			return pullRequestView{}
		}
		return pullRequestView{
			Pull: pull, Position: position, Closed: true, Merged: merged,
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
	p.commits.put(pull+"@"+sha, struct{}{})
	head, known := p.heads.get(pull)
	if !known || position.at > head.position.at || position.at == head.position.at && before == head.sha {
		if known && head.sha != sha {
			p.replaced.put(pull+"@"+head.sha, struct{}{})
		}
		if before != "" && before != sha {
			p.replaced.put(pull+"@"+before, struct{}{})
		}
		p.replaced.remove(pull + "@" + sha)
		p.heads.put(pull, pullRequestHead{sha, position})
	} else if position.at < head.position.at && before != "" && before != head.sha {
		p.replaced.put(pull+"@"+before, struct{}{})
	}
}

func (p *pullRequests) reopenedSince(pull string, closed lifecyclePosition, merged bool) bool {
	reopened, known := p.reopened.get(pull)
	return known && reopenedAfterClose(reopened.at, closed.at, merged)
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

func settlementNotice(e listenerwire.Envelope) (listenerwire.Envelope, string, bool) {
	if e.Source != "envoy" {
		return e, "", false
	}
	var notice struct {
		Reason  string `json:"reason"`
		Topic   string `json:"original_topic"`
		EventID string `json:"event_id"`
		Summary string `json:"payload_summary"`
	}
	if json.Unmarshal([]byte(e.Payload), &notice) != nil || notice.Reason != "too_large" {
		return e, "", false
	}
	pr, ok := readPullRequestTopic(notice.Topic)
	if !ok || !pr.viewed() || len(pr.rest) == 0 {
		return e, "", false
	}
	e.Source, e.Topic, e.DedupeKey = "github", notice.Topic, ""
	e.EventID = firstOf(notice.EventID, e.EventID)
	e.Payload, e.PayloadSummary = `{"payload_omitted":true}`, notice.Summary
	return e, notice.Topic, true
}

func (p *pullRequests) settled(e listenerwire.Envelope, subject string, pr pullRequestTopic, full bool) pullRequestView {
	var sum settlement
	if json.Unmarshal([]byte(e.Payload), &sum) != nil || sum.Kind != "checks" && !sum.cut() {
		sum = settlement{truncated: true}
	}
	view := pullRequestView{
		Pull: pr.key(), Checks: true, Full: full && !sum.cut(), Commit: sum.SHA,
		Version: settlementVersion{generation: sum.Generation, issuedAt: e.IssuedAt},
	}
	if sum.SHA == "" && sum.cut() {
		parts := checksHeadline.FindStringSubmatch(e.PayloadSummary)
		if len(parts) != 0 && contracts.SanitizeSubjectSegment(parts[1]) == pr.owner &&
			contracts.SanitizeSubjectSegment(parts[2]) == pr.repo && parts[3] == pr.number {
			sum.SHA = parts[4]
			view.Commit, view.ShortSHA = sum.SHA, true
		}
	}
	key := p.settlementKey(view)
	if !view.ShortSHA && key != "" {
		p.commits.put(key, struct{}{})
	}
	current := p.current(view, key)
	if latest, _ := p.latest.get(key); key != "" && view.Version.advances(latest) {
		p.latest.put(key, view.Version)
	}
	if !current {
		view.Skip = true
		return view
	}
	result, runs := sum.result()
	if sum.cut() {
		result = sum.summaryResult(e.PayloadSummary)
	}
	names, _ := json.Marshal(sum.failingNames())
	p.clock++
	view.Result = shownSettlement{checkResult: checkResult{result, sha256.Sum256(names)}, order: p.clock}
	if key != "" {
		view.OfferedKey = key
		if !view.Full && p.shownWithNoChange(key, view.Result.checkResult) {
			view.Skip = true
			return view
		}
		if p.pending == nil {
			p.pending = make(map[string]map[uint64]checkResult)
		}
		if p.pending[key] == nil {
			p.pending[key] = make(map[uint64]checkResult)
		}
		p.pending[key][view.Result.order] = view.Result.checkResult
	}
	if !view.Full {
		sum.Repo, sum.Number = firstOf(sum.Repo, pr.owner+"/"+pr.repo), pr.number
		if sum.cut() {
			sum.Failing = nil
		}
		e.Payload, e.PayloadSummary = sum.short(result, runs, subject), ""
		if sum.cut() {
			e.Payload += "\nThe settlement text is incomplete. Read the pull request checks on GitHub."
		}
		view.Text = cardText(e, subject)
	}
	return view
}

func (p *pullRequests) settlementKey(view pullRequestView) string {
	if view.Commit == "" {
		return ""
	}
	if !view.ShortSHA {
		return view.Pull + "@" + view.Commit
	}
	head, _ := p.heads.get(view.Pull)
	prefix := strings.ToLower(view.Pull + "@" + view.Commit)
	match := ""
	if key := view.Pull + "@" + head.sha; strings.HasPrefix(strings.ToLower(key), prefix) {
		match = key
	}
	for _, keys := range []map[string]struct{}{p.replaced.values, p.commits.values} {
		for key := range keys {
			if strings.HasPrefix(strings.ToLower(key), prefix) {
				if match != "" && match != key {
					return ""
				}
				match = key
			}
		}
	}
	return match
}

func (p *pullRequests) current(view pullRequestView, key string) bool {
	if key == "" {
		return true
	}
	head, _ := p.heads.get(view.Pull)
	if _, replaced := p.replaced.get(key); replaced && key != view.Pull+"@"+head.sha {
		return false
	}
	latest, _ := p.latest.get(key)
	return !view.Version.olderThan(latest)
}

func (p *pullRequests) beforeWrite(view pullRequestView, id string) bool {
	key := p.settlementKey(view)
	if active, exists := p.inFlight[id]; exists && active.result.order != view.Result.order {
		return false
	}
	if !p.current(view, key) {
		return false
	}
	last, shown := p.lastShown(key, id)
	if !view.Full && key != "" && shown && last.checkResult == view.Result.checkResult {
		return false
	}
	if p.inFlight == nil {
		p.inFlight = make(map[string]inFlightSettlement)
	}
	p.clock++
	view.Result.handed = p.clock
	p.inFlight[id] = inFlightSettlement{key, view.Result}
	return true
}

func (p *pullRequests) lastShown(key, except string) (shownSettlement, bool) {
	last, shown := p.shown.get(key)
	for id, active := range p.inFlight {
		if id != except && active.key == key && (!shown || active.result.handed > last.handed) {
			last, shown = active.result, true
		}
	}
	return last, shown
}

func (p *pullRequests) shownWithNoChange(key string, result checkResult) bool {
	last, shown := p.lastShown(key, "")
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

func (p *pullRequests) failedWrite(view pullRequestView, id string) {
	if active, exists := p.inFlight[id]; exists && active.result.order == view.Result.order {
		delete(p.inFlight, id)
	}
}

func (p *pullRequests) finished(view pullRequestView, id string, shown bool) {
	if queue := p.pending[view.OfferedKey]; queue != nil {
		delete(queue, view.Result.order)
		if len(queue) == 0 {
			delete(p.pending, view.OfferedKey)
		}
	}
	key, result := p.settlementKey(view), view.Result
	if active, exists := p.inFlight[id]; exists && active.result.order == view.Result.order {
		key, result = active.key, active.result
		p.failedWrite(view, id)
	} else if shown {
		p.clock++
		result.handed = p.clock
	}
	if key != "" && shown {
		if last, known := p.shown.get(key); !known || last.handed < result.handed {
			p.shown.put(key, result)
		}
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
	Kind        string
	Repo        string
	Number      string
	SHA         string
	Superseded  bool
	Generation  *uint64
	Failing     []failingCheck
	Details     json.RawMessage
	Counts      map[string]int
	CountsOf    string
	GroupCounts map[string]int
	truncated   bool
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
	if absentOrSafeInteger(fields["generation"], false) {
		_ = json.Unmarshal(fields["generation"], &s.Generation)
	}
	s.Failing = failingChecksOf(fields["failing_checks"])
	if !s.truncated {
		s.Details = fields["check_run_details"]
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

var checksHeadline = regexp.MustCompile(`^checks settled on ([^/\s]+)/([^/#\s]+)#([1-9][0-9]*) @ ([[:xdigit:]]{1,7}): `)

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

func (s settlement) result() (checksResult, map[string]int) {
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
		return checksUnknown, nil
	}
	runs := map[string]int{}
	ids := make(map[uint64]bool, len(details))
	for _, run := range details {
		fields := []json.RawMessage{run.Status, run.Conclusion, run.CheckSuiteID, run.URL, run.Workflow, run.WorkflowPath, run.WorkflowRunID, run.WorkflowEvent}
		if run.Name == "" || !slices.Contains(runGroups, run.Group) || run.ID == 0 || run.ID > maxSafeInteger || ids[run.ID] ||
			slices.ContainsFunc(fields, func(raw json.RawMessage) bool { return len(raw) > 0 && raw[0] != '"' }) ||
			!absentOrSafeInteger(run.AppID, false) || !absentOrSafeInteger(run.RunAttempt, true) {
			return checksUnknown, nil
		}
		ids[run.ID] = true
		switch run.Disposition {
		case "current":
			runs[run.Group]++
		case "unresolved":
			runs["unresolved"]++
		default:
			return checksUnknown, nil
		}
	}
	return resultOfCounts(runs), runs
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
