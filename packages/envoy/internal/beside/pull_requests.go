package beside

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

const pullRequestsKept = 1024

type pullRequestView struct {
	Skip     bool
	Text     string
	Unfollow []string
	Pull     string
	ClosedAt int64
	Settled  string
	Result   shownSettlement
}

type pullRequestHead struct {
	sha string
	at  int64
}

type shownSettlement struct {
	result     checksResult
	failing    [sha256.Size]byte
	at         int64
	generation *uint64
}

func (s shownSettlement) follows(previous shownSettlement) bool {
	if s.generation != nil && previous.generation != nil {
		return *s.generation > *previous.generation
	}
	return s.at >= previous.at
}

type pullRequests struct {
	heads      remembered[pullRequestHead]
	knownHeads remembered[int64]
	reopened   remembered[int64]
	shown      remembered[shownSettlement]
}

type followSnapshot struct {
	topics []string
	local  []string
}

func viewPullRequest(seen *pullRequests, e listenerwire.Envelope, subject string, follows followSnapshot, every bool) pullRequestView {
	pr, ok := readPullRequestTopic(subject)
	if e.Source != "github" || !ok || pr.kind != "pr" || len(pr.rest) > 1 || (len(pr.rest) == 1 && pr.rest[0] != "checks") {
		return pullRequestView{}
	}
	if len(pr.rest) == 0 {
		return seen.lifecycle(e, subject, pr, follows, every)
	}
	if every || slices.ContainsFunc(follows.topics, func(topic string) bool { return namesExactly(topic, subject) }) {
		return pullRequestView{}
	}
	return seen.settled(e, subject, pr)
}

type pullRequestLifecycle struct {
	Kind      string `json:"kind"`
	Action    string `json:"action"`
	HeadSHA   string `json:"head_sha"`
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

func (p *pullRequests) lifecycle(e listenerwire.Envelope, subject string, pr pullRequestTopic, follows followSnapshot, every bool) pullRequestView {
	event, pull := readPullRequest(e, pr), pr.key()
	at := e.IssuedAt
	if updated, err := time.Parse(time.RFC3339Nano, event.UpdatedAt); err == nil {
		at = updated.UnixMilli()
	}
	if event.HeadSHA != "" {
		key := pull + "@" + event.HeadSHA
		if previous, known := p.knownHeads.get(key); !known || previous < at {
			p.knownHeads.put(key, at)
		}
		if head, known := p.heads.get(pull); !known || head.at <= at {
			p.heads.put(pull, pullRequestHead{event.HeadSHA, at})
		}
	}
	switch event.Action {
	case "closed":
		if reopened, known := p.reopened.get(pull); known && reopened > at {
			return pullRequestView{}
		}
		return closedView(e, subject, pr, at, follows)
	case "reopened":
		if reopened, known := p.reopened.get(pull); !known || reopened < at {
			p.reopened.put(pull, at)
		}
		return pullRequestView{}
	case "", "dequeued":
		return pullRequestView{}
	default:
		return pullRequestView{Skip: !every}
	}
}

func closedView(e listenerwire.Envelope, subject string, pr pullRequestTopic, at int64, follows followSnapshot) pullRequestView {
	view := pullRequestView{Pull: pr.key(), ClosedAt: at, Unfollow: slices.DeleteFunc(slices.Clone(follows.topics), func(topic string) bool {
		return !pr.namedBy(topic)
	})}
	if len(view.Unfollow) == 0 {
		return view
	}
	left := without(view.Unfollow, without(forms(follows.local), follows.local))
	var commands []string
	for _, topic := range left {
		commands = append(commands, "envoy topic follow '"+strings.ReplaceAll(topic, "'", `'\''`)+"'")
	}
	view.Text = cardText(e, subject) + "\n\nThis session stops following these topics once the card is saved: " +
		strings.Join(left, ", ") + ". To follow again:\n" + strings.Join(commands, "\n")
	return view
}

func (p *pullRequests) settled(e listenerwire.Envelope, subject string, pr pullRequestTopic) pullRequestView {
	pull := pr.key()
	var sum settlement
	if json.Unmarshal([]byte(e.Payload), &sum) != nil || sum.Kind != "checks" {
		sum = settlement{truncated: true}
	}
	settled := pull + "@" + sum.SHA
	seenAt, wasHead := p.knownHeads.get(settled)
	if head, known := p.heads.get(pull); sum.SHA != "" && wasHead && known && head.sha != sum.SHA && seenAt < head.at {
		return pullRequestView{Skip: true}
	}
	result, runs := sum.result()
	names, _ := json.Marshal(sum.failingNames())
	shown := shownSettlement{result: result, failing: sha256.Sum256(names), at: e.IssuedAt, generation: sum.Generation}
	if sum.SHA == "" || sum.cut() {
		settled = ""
	} else if last, before := p.shown.get(settled); before && (!shown.follows(last) || last.result == shown.result && last.failing == shown.failing) {
		return pullRequestView{Skip: true}
	}
	sum.Repo, sum.Number = firstOf(sum.Repo, pr.owner+"/"+pr.repo), pr.number
	e.Payload, e.PayloadSummary = sum.short(result, runs, subject), ""
	if sum.cut() {
		e.Payload += "\nThe settlement text is incomplete. Read the pull request checks on GitHub."
	}
	return pullRequestView{Text: cardText(e, subject), Settled: settled, Result: shown}
}

func (p *pullRequests) accepted(view pullRequestView) {
	if last, known := p.shown.get(view.Settled); view.Settled != "" && (!known || view.Result.follows(last)) {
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
	Kind       string
	Repo       string
	Number     string
	SHA        string
	Generation *uint64
	Superseded bool
	Failing    []failingCheck
	Details    json.RawMessage
	Counts     map[string]int
	CountsOf   string
	truncated  bool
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
	if json.Unmarshal(fields["generation"], &s.Generation) != nil {
		s.Generation = nil
	}
	for _, marker := range cutMarkers {
		var flag any
		if json.Unmarshal(fields[marker], &flag) == nil && (flag == true || flag == "true") {
			s.truncated = true
		}
	}
	if !s.truncated {
		s.Details, s.Failing = fields["check_run_details"], failingChecksOf(fields["failing_checks"])
	}
	counts, of := fieldsOf(fields["run_counts"]), "runs"
	if counts == nil {
		counts, of = map[string]json.RawMessage{}, "checks"
		for _, group := range runGroups {
			counts[group] = fieldsOf(fields[group])["count"]
		}
	}
	s.CountsOf = of
	for _, group := range slices.Concat(runGroups, []string{"unresolved"}) {
		s.Counts[group] = countOf(counts[group])
	}
	return nil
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
		Name        string `json:"name"`
		ID          uint64 `json:"id"`
		Group       string `json:"group"`
		Disposition string `json:"disposition"`
	}
	if json.Unmarshal(s.Details, &details) != nil || len(details) == 0 {
		return checksUnknown, nil
	}
	runs, current := map[string]int{}, 0
	for _, run := range details {
		switch {
		case run.Name == "" || !slices.Contains(runGroups, run.Group) || run.ID == 0:
			return checksUnknown, nil
		case run.Disposition == "current":
			runs[run.Group]++
			current++
		case run.Disposition == "unresolved":
			runs["unresolved"]++
		default:
			return checksUnknown, nil
		}
	}
	switch {
	case runs["unresolved"] > 0:
		return checksIncomplete, runs
	case runs["failed"] > 0 || runs["cancelled"] > 0:
		return checksFailed, runs
	case runs["running"] > 0 || runs["queued"] > 0:
		return checksIncomplete, runs
	case runs["passed"] > 0 && runs["passed"]+runs["skipped"] == current:
		return checksPassed, runs
	}
	return checksUnknown, runs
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

func withPullRequests(added, already, had []string) ([]string, []string) {
	for _, topic := range slices.Concat(added, already) {
		base, pull := pullRequestBase(topic)
		switch {
		case !pull, slices.Contains(added, base), slices.Contains(already, base):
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
