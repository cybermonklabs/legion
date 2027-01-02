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
	Skip         bool
	Text         string
	Unfollow     []string
	Pull         string
	Position     lifecyclePosition
	Closed       bool
	Reopened     bool
	Merged       bool
	Checks       bool
	Named        bool
	Commit       string
	ShortSHA     bool
	Result       shownSettlement
	Short        checkResult
	Full         *checkResult
	RestoredHead string
}

type pullRequestHead struct {
	headAt     int64
	replacedAt int64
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
	issued int64
	handed uint64
}

type shownChecks struct {
	last        shownSettlement
	confirmedAt int64
}

type checksDecision uint8

const (
	checksShow checksDecision = iota
	checksSkip
	checksReplaced
	checksConfirm
	checksWait
)

type inFlightSettlement struct {
	key    string
	result shownSettlement
}

type queuedSettlement struct {
	key     string
	fullKey string
	result  checkResult
}

type pullRequests struct {
	clock           uint64
	heads           map[string]pullRequestHead
	lifecycleEvents remembered[lifecyclePosition]
	reopened        remembered[lifecyclePosition]
	shown           remembered[shownChecks]
	pending         map[uint64]queuedSettlement
	inFlight        map[string]inFlightSettlement
}

type followSnapshot struct {
	topics   []string
	local    []string
	since    map[string]int64
	reopened map[string]pullDelivery
}

func (f followSnapshot) namesChecks(topic string) bool {
	return slices.ContainsFunc(f.topics, func(follow string) bool { return namesExactly(follow, topic) })
}

func (f followSnapshot) removedByClose(topics []string, issuedAt int64) []string {
	kept := slices.DeleteFunc(slices.Clone(f.local), func(topic string) bool {
		return listedAs(topic, topics) && !followRequestedAfterClose(f.since[topic], issuedAt)
	})
	keptForms := forms(kept)
	return slices.DeleteFunc(slices.Clone(topics), func(topic string) bool {
		return !slices.Contains(f.topics, topic) || slices.Contains(keptForms, topic)
	})
}

func viewPullRequest(seen *pullRequests, e listenerwire.Envelope, subject string, follows followSnapshot) pullRequestView {
	pr, ok := readPullRequestTopic(subject)
	if e.Source != "github" || !ok || !pr.viewed() {
		return pullRequestView{}
	}
	if len(pr.rest) == 0 {
		return seen.lifecycle(e, pr, follows)
	}
	view := seen.settled(e, subject, pr)
	view.followMode(follows.namesChecks(subject))
	return view
}

type pullRequestLifecycle struct {
	Kind      string          `json:"kind"`
	Action    string          `json:"action"`
	HeadSHA   string          `json:"head_sha"`
	After     string          `json:"after"`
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
	var at int64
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
	view := pullRequestView{}
	if !replay {
		view.RestoredHead = p.learnHeads(pull, event, at)
	}
	switch event.Action {
	case "closed":
		merged := string(event.Merged) == "true" || textOf(event.Merged) == "true"
		if !p.reopenedSince(pull, position, merged) {
			view.Pull, view.Position, view.Closed, view.Merged = pull, position, true, merged
			view.Unfollow = slices.DeleteFunc(slices.Clone(follows.topics), func(topic string) bool { return !pr.namedBy(topic) })
		}
	case "reopened":
		if reopened, known := p.reopened.get(pull); !known || position.after(reopened) {
			p.reopened.put(pull, position)
		}
		view.Pull, view.Position, view.Reopened = pull, position, true
	case "", "dequeued":
	default:
		view.Skip = true
	}
	return view
}

func (p *pullRequests) learnHeads(pull string, event pullRequestLifecycle, at int64) string {
	headSHA := event.HeadSHA
	if event.Action == "synchronize" {
		headSHA = firstOf(headSHA, event.After)
	}
	key := pull + "@" + headSHA
	wasReplaced := p.replaced(key)
	if (headSHA != "" || event.Action == "synchronize" && event.Before != "") && p.heads == nil {
		p.heads = make(map[string]pullRequestHead)
	}
	if headSHA != "" {
		head := p.heads[key]
		head.headAt = max(head.headAt, at)
		p.heads[key] = head
	}
	if event.Action == "synchronize" && event.Before != "" {
		key := pull + "@" + event.Before
		head := p.heads[key]
		head.replacedAt = max(head.replacedAt, at)
		p.heads[key] = head
	}
	if headSHA != "" && wasReplaced && !p.replaced(key) {
		return key
	}
	return ""
}

func (p *pullRequests) replaced(key string) bool {
	head := p.heads[key]
	return head.replacedAt > head.headAt
}

func (p *pullRequests) reopenedSince(pull string, closed lifecyclePosition, merged bool) bool {
	reopened, known := p.reopened.get(pull)
	return known && reopenedAfterClose(reopened.at, closed.at, merged)
}

func closeCardText(e listenerwire.Envelope, subject string, topics []string, follows followSnapshot) string {
	left := without(follows.removedByClose(topics, e.IssuedAt), without(forms(follows.local), follows.local))
	if len(left) == 0 {
		return cardText(e, subject)
	}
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

func (p *pullRequests) settled(e listenerwire.Envelope, subject string, pr pullRequestTopic) pullRequestView {
	var sum settlement
	if json.Unmarshal([]byte(e.Payload), &sum) != nil || sum.Kind != "checks" && !sum.cut() {
		sum = settlement{truncated: true}
	}
	view := pullRequestView{Pull: pr.key(), Checks: true, Commit: sum.SHA}
	if sum.SHA == "" && sum.cut() {
		parts := checksHeadline.FindStringSubmatch(e.PayloadSummary)
		if len(parts) != 0 && contracts.SanitizeSubjectSegment(parts[1]) == pr.owner &&
			contracts.SanitizeSubjectSegment(parts[2]) == pr.repo && parts[3] == pr.number {
			sum.SHA = parts[4]
			view.Commit, view.ShortSHA = sum.SHA, true
		}
	}
	result, runs := sum.result()
	if sum.cut() {
		result = sum.summaryResult(e.PayloadSummary)
		sum.Failing = nil
	}
	view.Short = sum.fingerprint(result, false)
	if !sum.cut() {
		view.Full = new(sum.fingerprint(result, true))
	}
	p.clock++
	view.Result = shownSettlement{checkResult: view.Short, order: p.clock, issued: e.IssuedAt}
	sum.Repo, sum.Number = firstOf(sum.Repo, pr.owner+"/"+pr.repo), pr.number
	e.Payload, e.PayloadSummary = sum.short(result, runs, subject), ""
	if sum.cut() {
		e.Payload += "\nThe settlement text is incomplete. Read the pull request checks on GitHub."
	}
	view.Text = cardText(e, subject)
	return view
}

func (s *settlement) fingerprint(result checksResult, full bool) checkResult {
	names, _ := json.Marshal(s.failingNames(full))
	return checkResult{result, sha256.Sum256(names)}
}

func (v *pullRequestView) followMode(named bool) {
	v.Named, v.Result.checkResult = named, v.Short
	if named && v.Full != nil {
		v.Result.checkResult = *v.Full
	}
}

func (v pullRequestView) checksText(e listenerwire.Envelope, subject string) string {
	if v.Named && v.Full != nil {
		return cardText(e, subject)
	}
	return v.Text
}

func (p *pullRequests) beforeQueue(view pullRequestView, key string) checksDecision {
	shown, known := p.shown.get(key)
	decision := p.againstShown(view, key, shown, known)
	if decision == checksConfirm && p.pendingChange(key, view.Result.checkResult) {
		return checksShow
	}
	return decision
}

func (p *pullRequests) queue(view pullRequestView, key string) {
	if p.pending == nil {
		p.pending = make(map[uint64]queuedSettlement)
	}
	queued := queuedSettlement{key: key, result: view.Short}
	if !view.ShortSHA {
		queued.fullKey = key
	}
	p.pending[view.Result.order] = queued
}

func (p *pullRequests) againstShown(view pullRequestView, key string, shown shownChecks, known bool) checksDecision {
	if view.Named || key == "" {
		return checksShow
	}
	if p.replaced(key) {
		return checksReplaced
	}
	if known && shown.last.checkResult == view.Result.checkResult {
		return checksConfirm
	}
	if issuedBefore(view.Result.issued, shown.confirmedAt) {
		return checksSkip
	}
	return checksShow
}

func (p *pullRequests) settlementKey(view pullRequestView) string {
	if view.Commit == "" {
		return ""
	}
	if !view.ShortSHA {
		return view.Pull + "@" + view.Commit
	}
	prefix := strings.ToLower(view.Pull + "@" + view.Commit)
	match := ""
	uniquelyMatches := func(key string) bool {
		if strings.HasPrefix(strings.ToLower(key), prefix) {
			if match != "" && match != key {
				return false
			}
			match = key
		}
		return true
	}
	for key := range p.heads {
		if !uniquelyMatches(key) {
			return ""
		}
	}
	for key := range p.shown.values {
		if !uniquelyMatches(key) {
			return ""
		}
	}
	for _, active := range p.inFlight {
		if !uniquelyMatches(active.key) {
			return ""
		}
	}
	for _, queued := range p.pending {
		if !uniquelyMatches(queued.fullKey) {
			return ""
		}
	}
	return match
}

func issuedBefore(issued, latest int64) bool {
	return issued > 0 && issued < latest
}

func (p *pullRequests) beforeWrite(view pullRequestView, id string) checksDecision {
	key := p.settlementKey(view)
	if active, exists := p.inFlight[id]; exists && active.result.order != view.Result.order {
		return checksWait
	}
	if !view.Named && key != "" {
		shown, known := p.shown.get(key)
		decision := p.againstShown(view, key, shown, known)
		if decision == checksReplaced || decision == checksSkip {
			return decision
		}
		last := shown.last
		lastInFlight := false
		for other, active := range p.inFlight {
			if other == id || active.key != key {
				continue
			}
			if issuedBefore(view.Result.issued, active.result.issued) &&
				(decision != checksConfirm || active.result.checkResult != view.Result.checkResult) {
				return checksWait
			}
			if active.result.handed > last.handed {
				last, lastInFlight = active.result, true
			}
		}
		if last.checkResult == view.Result.checkResult {
			if lastInFlight {
				return checksWait
			}
			if known {
				return checksConfirm
			}
		}
	}
	if p.inFlight == nil {
		p.inFlight = make(map[string]inFlightSettlement)
	}
	p.clock++
	view.Result.handed = p.clock
	p.inFlight[id] = inFlightSettlement{key, view.Result}
	return checksShow
}

func (p *pullRequests) failedWrite(view pullRequestView, id string) bool {
	if active, exists := p.inFlight[id]; exists && active.result.order == view.Result.order {
		delete(p.inFlight, id)
		return true
	}
	return false
}

func (p *pullRequests) displayed(view pullRequestView, id string) (string, shownChecks) {
	key, result := p.settlementKey(view), view.Result
	if active, exists := p.inFlight[id]; exists && active.result.order == view.Result.order {
		key, result = active.key, active.result
	} else {
		p.clock++
		result.handed = p.clock
	}
	settled, _ := p.shown.get(key)
	settled.confirmedAt = max(settled.confirmedAt, result.issued)
	if settled.last.handed < result.handed {
		settled.last = result
	}
	return key, settled
}

func (p *pullRequests) finished(view pullRequestView, id string) {
	delete(p.pending, view.Result.order)
	p.failedWrite(view, id)
}

func (p *pullRequests) pendingChange(key string, result checkResult) bool {
	for _, pending := range p.pending {
		if (pending.key == key || pending.key == "") && pending.result != result {
			return true
		}
	}
	return false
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

func (s settlement) failingNames(full bool) []string {
	checks := s.Failing
	if !full {
		checks = checks[:min(len(checks), failingChecksShown)]
	}
	var names []string
	for _, check := range checks {
		name := check.Name
		if !full {
			name = oneLine(name, checkNameMost)
		}
		names = append(names, name)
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
	t, ok := readPullRequestTopic(topic)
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
