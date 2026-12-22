package contracts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// GithubCIKind is the kind token, after a repository, under which every CI subject of GitHub's lane
// sits: notifications.github.<owner>.<repo>.ci.>. The copy GitHub's lane carries of a CI delivery
// whole (GithubCICopy), notifications.github.<owner>.<repo>.ci.<event>.<token>, is one of them.
// GithubTopicKinds holds it whatever the mappers declare, and the listener publishes no other
// envelope of check_run or check_suite: a pull request's CI folds into the CI store, and a finished
// Actions job is also published as job.<run_id>.completed.
const GithubCIKind = "ci"

// GithubWorkflowJob and GithubWorkflowRun are the GitHub events of an Actions job and of a run.
const (
	GithubWorkflowJob = "workflow_job"
	GithubWorkflowRun = "workflow_run"
)

// githubCICopyActions are the GitHub events GitHub's lane carries a copy of, each with the actions
// it carries one for, nil for every action: a pull request's are its moves in and out of the merge
// queue alone.
var githubCICopyActions = map[string][]string{
	GithubWorkflowJob: nil,
	GithubWorkflowRun: nil,
	"check_run":       nil,
	"check_suite":     nil,
	"status":          nil,
	"merge_group":     nil,
	"pull_request":    {"enqueued", "dequeued"},
}

// GithubCICopySubject is the subject of the copy of a delivery of event from owner/repo:
// GithubCIKind after the repository, then the event and token, each one subject token
// (SanitizeSubjectSegment). token is the delivery's action, or a status's state, since GitHub sends
// a status with no action.
func GithubCICopySubject(owner, repo, event, token string) string {
	return GithubSubject(owner, repo, GithubCIKind+"."+SanitizeSubjectSegment(event)+"."+SanitizeSubjectSegment(token))
}

// IsGithubCIKindSubject reports whether subject is under the CI kind on GitHub's lane,
// notifications.github.<owner>.<repo>.ci.>, a copy or any other CI subject. The subject index asks
// it of every subject it matches, so it allocates nothing.
func IsGithubCIKindSubject(subject string) bool {
	kind, more, ok := githubKindToken(subject)
	return ok && more && kind == GithubCIKind
}

// NamesGithubCI reports whether topic, a session's topic, names the CI kind literally:
// notifications.github.<owner>.<repo>.ci, with any tokens after it. A topic that reaches the
// kind only through a wildcard at or before the kind token does not (GithubTopicWithoutCI).
func NamesGithubCI(topic string) bool {
	kind, _, ok := githubKindToken(topic)
	return ok && kind == GithubCIKind
}

// githubKindToken is the kind token, the fifth, of subject on GitHub's lane, whether a token
// follows it, and whether subject has one: false for a subject outside the lane or of fewer than
// five tokens.
func githubKindToken(subject string) (kind string, more, ok bool) {
	rest, ok := strings.CutPrefix(subject, GithubTopicPrefix)
	if !ok {
		return "", false, false
	}
	for range 2 {
		if _, rest, ok = strings.Cut(rest, "."); !ok {
			return "", false, false
		}
	}
	kind, _, more = strings.Cut(rest, ".")
	return kind, more, true
}

// GithubTopicWithoutCI is topic, a session's topic, as the filters that follow it but the CI kind
// (GithubCIKind): a topic of GitHub's lane whose kind token, the fifth, is `*` becomes one topic
// for each kind of GithubTopicKinds but GithubCIKind, the kind in that token's place, and one whose
// kind token is covered by a `>` at or before it becomes, for each such kind, the kind and the kind
// followed by `.>` (GithubFiltersWithoutCI), so every token after the kind is followed. A `>`
// before the kind leaves `*` for each token up to it, since every GitHub subject names an owner and
// a repository. Every other topic, one that names a kind, ci among them, and one outside GitHub's
// lane, is itself. A session follows the CI kind, its copies among it, only by naming the kind.
func GithubTopicWithoutCI(topic string) []string {
	filters := githubWildcardFilters(topic, false)
	if len(filters) == 0 {
		return []string{topic}
	}
	return filters
}

// GithubCIOnlyFromWildcard is the CI part removed when a GitHub wildcard becomes per-kind
// filters. Explicit follows have no such part.
func GithubCIOnlyFromWildcard(topic string) []string {
	return githubWildcardFilters(topic, true)
}

func githubWildcardFilters(topic string, ciOnly bool) []string {
	if !strings.HasPrefix(topic, GithubTopicPrefix) {
		return nil
	}
	tokens := strings.Split(topic, ".")
	full := slices.Index(tokens, ">")
	if full >= 2 && full <= 4 {
		prefix := tokens[:full]
		for len(prefix) < 4 {
			prefix = append(prefix, "*")
		}
		base := strings.Join(prefix, ".")
		if ciOnly {
			ci := base + "." + GithubCIKind
			return []string{ci, ci + ".>"}
		}
		return GithubFiltersWithoutCI(base)
	}
	if len(tokens) < 5 || tokens[4] != "*" {
		return nil
	}
	if ciOnly {
		tokens[4] = GithubCIKind
		return []string{strings.Join(tokens, ".")}
	}
	expanded := make([]string, 0, len(GithubTopicKinds))
	for _, kind := range GithubTopicKinds {
		if kind != GithubCIKind {
			tokens[4] = kind
			expanded = append(expanded, strings.Join(tokens, "."))
		}
	}
	return expanded
}

// githubStatusEvent is a status delivery as GitHub's CI subjects read it: the commit status's id,
// its commit, its context and its state, which are the body's own fields. No mapper maps the
// event, so DecodeGithubEvent decodes it into this struct itself.
type githubStatusEvent struct {
	GithubEventFields
	ID      GithubNumber `json:"id"`
	SHA     string       `json:"sha"`
	Context string       `json:"context"`
	State   string       `json:"state"`
}

// githubCIDelivery is what GitHub's CI subjects read of a CI delivery that DecodeGithubEvent
// decoded: its action, its repository, a status's state, the id, name, run attempt and head commit
// of its object (githubCIDeliveryOf), what its summary says of that object, and the fields of a
// check run its marker keeps (checkRunMarkerFields).
type githubCIDelivery struct {
	action     string
	repository GithubRepository
	state      string
	id         string
	name       string
	runAttempt string
	headSHA    string
	about      string
	checkRun   map[string]any
}

// githubCIDeliveryOf is what GitHub's CI subjects read of body: the object named as the event, but
// a status's, whose fields are the body's own and whose name is its context, and a pull request's
// head commit, which is its head's sha, and its number, which is the body's own. A number field
// reads as decodedText writes it. An object that has none of one, such as a merge group's name,
// gives "", and a body of no CI event gives its action and repository alone.
func githubCIDeliveryOf(body GithubEvent) githubCIDelivery {
	if body == nil {
		return githubCIDelivery{}
	}
	fields := body.githubFields()
	d := githubCIDelivery{action: fields.Action, repository: fields.Repository}
	switch e := body.(type) {
	case *githubWorkflowJobEvent:
		w := e.WorkflowJob
		d.id, d.runAttempt, d.headSHA = w.ID.decodedText(), w.RunAttempt.decodedText(), w.HeadSHA
		d.about = fmt.Sprintf("%s run %s %s", first(w.Name, 90), w.RunID.decodedText(), githubCIStatus(w.Status, w.Conclusion))
	case *workflowRunEvent:
		w := e.WorkflowRun
		d.id, d.runAttempt, d.headSHA = w.ID.decodedText(), w.RunAttempt.decodedText(), w.HeadSHA
		d.about = fmt.Sprintf("%s run %s attempt %s %s %s", first(w.Name, 90), d.id, d.runAttempt, w.Event, githubCIStatus(w.Status, w.Conclusion))
	case *checkRunEvent:
		c := e.CheckRun
		d.id, d.runAttempt, d.headSHA = c.ID.decodedText(), c.RunAttempt.decodedText(), c.HeadSHA
		d.about = fmt.Sprintf("%s check run %s %s", first(c.Name, 90), d.id, githubCIStatus(c.Status, c.Conclusion))
	case *checkSuiteEvent:
		s := e.CheckSuite
		d.id, d.runAttempt, d.headSHA = s.ID.decodedText(), s.RunAttempt.decodedText(), s.HeadSHA
		d.about = fmt.Sprintf("%s check suite %s %s app %s", first(s.HeadBranch, 90), d.id, githubCIStatus(s.Status, s.Conclusion), s.App.Slug)
	case *githubStatusEvent:
		d.state, d.id, d.name, d.headSHA = e.State, e.ID.decodedText(), e.Context, e.SHA
		d.about = fmt.Sprintf("%s at %s", first(e.Context, 90), e.SHA)
	case *mergeGroupEvent:
		g := e.MergeGroup
		d.id, d.runAttempt, d.headSHA, d.about = g.ID.decodedText(), g.RunAttempt.decodedText(), g.HeadSHA, g.HeadRef
	case *pullRequestEvent:
		d.id, d.headSHA = e.PullRequest.ID.decodedText(), e.PullRequest.Head.SHA
		d.about = "#" + e.Number.Whole()
	}
	return d
}

// summary names the delivery of event in one line: its token (githubCICopyToken), its repository,
// and what its object is and where it stands.
func (d githubCIDelivery) summary(event, token string) string {
	owner, repo := d.repository.names()
	return fmt.Sprintf("%s %s %s/%s: %s", event, token, owner, repo, d.about)
}

// githubCIStatus is an object's status, with its conclusion after a slash once it has one.
func githubCIStatus(status, conclusion string) string {
	if conclusion != "" {
		status += "/" + conclusion
	}
	return status
}

// checkRunMarkerFields is what a check run's marker keeps of body, the signed body of a check_run
// delivery: the check run's name, status and conclusion, and the id of its App and of its check
// suite where the body holds each as an object, every value as the body wrote it, a missing one
// null; and nil for a body that holds no check_run object. A reader places a check run whose body
// was omitted by these values, so they are read from the body itself, which keeps a value a typed
// field reads as another (an empty name and a missing one, an App object with no id and none).
func checkRunMarkerFields(body string) map[string]any {
	var top map[string]json.RawMessage
	if json.Unmarshal([]byte(body), &top) != nil {
		return nil
	}
	var run map[string]any
	if json.Unmarshal(top["check_run"], &run) != nil || run == nil {
		return nil
	}
	fields := map[string]any{"name": run["name"], "status": run["status"], "conclusion": run["conclusion"]}
	for _, field := range []string{"app", "check_suite"} {
		if object, ok := run[field].(map[string]any); ok {
			fields[field] = map[string]any{"id": object["id"]}
		}
	}
	return fields
}

// githubCICopyToken is the token after the event in the subject of the copy of a delivery of event
// (GithubCICopySubject), and "" for a delivery that has no copy: an event or an action
// githubCICopyActions does not name, and a body that names no token.
func githubCICopyToken(event string, d githubCIDelivery) string {
	actions, carried := githubCICopyActions[event]
	if !carried {
		return ""
	}
	if event == "status" {
		return d.state
	}
	if actions != nil && !slices.Contains(actions, d.action) {
		return ""
	}
	return d.action
}

// GithubBodyHoldsObject reports whether raw, a webhook body, holds a JSON object under name at its
// top level, as a CI delivery's signed body holds the object named as its event. The decoded body
// (DecodeGithubEvent) cannot say so: its struct reads an absent object and an empty one alike.
func GithubBodyHoldsObject(raw []byte, name string) bool {
	var top map[string]json.RawMessage
	if json.Unmarshal(raw, &top) != nil {
		return false
	}
	value := bytes.TrimLeft(top[name], " \t\r\n")
	return len(value) > 0 && value[0] == '{'
}

// GithubCICopyDedupeKey distinguishes a raw CI copy from the normalized envelope of the same
// delivery, while redeliveries of the copy keep one key.
func GithubCICopyDedupeKey(delivery string) string {
	return "github-ci." + delivery
}

// GithubCICopy is the copy GitHub's lane carries of one delivery of a CI event, and whether the
// delivery has one (githubCICopyToken): raw is the body as GitHub sent it, and input.Body the same
// body decoded (DecodeGithubEvent). A raw that holds no object named as its event has none, but a
// status's, whose fields are the body's own: the signature covers the body and not
// X-GitHub-Event, so a signed body sent again under another event would otherwise be stored on
// that event's subject. Its payload is raw whole. Its dedupe key distinguishes it from the
// normalized envelope of the same delivery.
func GithubCICopy(input GithubEnvelopeInput, raw []byte) (Envelope, bool) {
	d := githubCIDeliveryOf(input.Body)
	token := githubCICopyToken(input.Event, d)
	if token == "" || (input.Event != "status" && !GithubBodyHoldsObject(raw, input.Event)) {
		return Envelope{}, false
	}
	owner, repo := d.repository.names()
	item := githubCIEnvelope(input, GithubCICopySubject(owner, repo, input.Event, token), d.summary(input.Event, token))
	item.DedupeKey = GithubCICopyDedupeKey(input.Delivery)
	item.Payload = string(raw)
	return item, true
}

// GithubCICopyMarker is the copy that stands for copied, a delivery's copy (GithubCICopy) the hub
// cannot take whole: on copied's subject and key, its payload a GithubCIMarker naming the delivery
// without its body. A check run's marker keeps fields of the body copied carries
// (checkRunMarkerFields).
func GithubCICopyMarker(copied Envelope, input GithubEnvelopeInput, bodyBytes int, reason string) Envelope {
	d := githubCIDeliveryOf(input.Body)
	if input.Event == "check_run" {
		d.checkRun = checkRunMarkerFields(copied.Payload)
	}
	item := githubCIMarkerEnvelope(input, d, copied.Topic, githubCICopyToken(input.Event, d), bodyBytes, reason)
	item.DedupeKey = copied.DedupeKey
	return item
}

// GithubCIMarker is the payload of a marker envelope (GithubCICopyMarker, GithubCIMarkerEnvelope):
// the delivery it stands for, named without its body. BodyOmitted says why the body is left out; a
// reader that needs a fact of the body reads the named object from GitHub once. Action is GitHub's,
// which a status has none of. ObjectID, ObjectName and HeadSHA are the delivery's object's id, name
// and head commit (githubCIDeliveryOf): a status's object is its context at its commit, which
// GitHub reads by that name, so ObjectName is the context; every other object is read by its id,
// and ObjectName is left out. RunAttempt is the attempt of the run, or of the job's run, that a
// workflow delivery belongs to: GitHub's read of a run answers its latest attempt, so a reader that
// keys a run by its repository, id and attempt reads the attempt here. CheckRun keeps the fields
// needed to place a check run whose body was omitted.
type GithubCIMarker struct {
	BodyOmitted string         `json:"body_omitted"`
	BodyBytes   int            `json:"body_bytes"`
	Event       string         `json:"event"`
	Action      string         `json:"action"`
	Delivery    string         `json:"delivery"`
	Repository  string         `json:"repository"`
	ObjectID    string         `json:"object_id"`
	ObjectName  string         `json:"object_name,omitempty"`
	RunAttempt  string         `json:"run_attempt"`
	HeadSHA     string         `json:"head_sha"`
	CheckRun    map[string]any `json:"check_run,omitempty"`
}

// githubCIMarkerEnvelope is the marker of d, a delivery of input.Event, on topic, whose subject
// names token: a GithubCIMarker naming the delivery, the repository, its object and bodyBytes, the
// size of the body GitHub sent, with reason, why the body is left out, and the delivery's own
// summary.
func githubCIMarkerEnvelope(input GithubEnvelopeInput, d githubCIDelivery, topic, token string, bodyBytes int, reason string) Envelope {
	owner, repo := d.repository.names()
	marker := GithubCIMarker{
		BodyOmitted: reason,
		BodyBytes:   bodyBytes,
		Event:       input.Event,
		Action:      d.action,
		Delivery:    input.Delivery,
		Repository:  owner + "/" + repo,
		ObjectID:    d.id,
		ObjectName:  d.name,
		RunAttempt:  d.runAttempt,
		HeadSHA:     d.headSHA,
		CheckRun:    d.checkRun,
	}
	// The selected check-run values came from decoded JSON, so they can be encoded again.
	payload, _ := json.Marshal(marker)
	item := githubCIEnvelope(input, topic, fmt.Sprintf("%s; body left out, %d bytes, %s", d.summary(input.Event, token), bodyBytes, reason))
	item.Payload = string(payload)
	return item
}

// githubCIEnvelope is the envelope of one CI delivery on topic, with summary and no payload yet: its
// source is GitHub, its source event id the delivery, and its dedupe key the GitHub lane's.
func githubCIEnvelope(input GithubEnvelopeInput, topic, summary string) Envelope {
	return Envelope{
		EventID:        input.EventID,
		Source:         "github",
		SourceEventID:  input.Delivery,
		Topic:          topic,
		DedupeKey:      "github." + input.Delivery,
		IssuedAt:       NowMillis(),
		PayloadSummary: OneLineSummary(summary),
		TraceID:        input.TraceID,
	}
}
