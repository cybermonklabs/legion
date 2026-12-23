package contracts

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// GithubCIKind is the kind token, after a repository, under which every CI subject of GitHub's lane
// sits: notifications.github.<owner>.<repo>.ci.>. The copy GitHub's lane carries of a CI delivery
// whole (GithubCICopy), notifications.github.<owner>.<repo>.ci.<event>.<token>, is one of them.
// check_run and check_suite are named by it in githubEventKinds too, and the listener publishes no
// other envelope of either: a pull request's CI folds into the CI store, and a finished Actions job
// is also published as job.<run_id>.completed.
const GithubCIKind = "ci"

// GitHubCICopyTTL leaves the stream's longer retention for evidence that can name an expired copy.
const GitHubCICopyTTL = 12 * time.Hour

// GitHubCIReceiptTTL bounds the recovery evidence while leaving ordinary notifications unchanged.
const GitHubCIReceiptTTL = 24 * time.Hour

const GitHubCIReceiptKind = "receipt"

// GitHubCIReceiptFilter is the exact receipt subject filter for the Dispatch CI consumer.
const GitHubCIReceiptFilter = GithubTopicPrefix + "*.*." + GithubCIKind + "." + GitHubCIReceiptKind

func IsGitHubCIReceiptSubject(subject string) bool {
	rest, ok := strings.CutPrefix(subject, GithubTopicPrefix)
	if !ok {
		return false
	}
	owner, rest, _ := strings.Cut(rest, ".")
	repo, suffix, _ := strings.Cut(rest, ".")
	return owner != "" && repo != "" && suffix == GithubCIKind+"."+GitHubCIReceiptKind
}

type GitHubCIReceiptRepository struct {
	FullName string `json:"full_name"`
	ID       uint64 `json:"id,omitempty"`
}

// GitHubCIReceipt names a raw copy without retaining the signed body past that copy's expiry.
// The broker's receipt timestamp bounds the raw store time from above.
type GitHubCIReceipt struct {
	Repository   GitHubCIReceiptRepository `json:"repository"`
	HeadSHA      string                    `json:"head_sha"`
	Kind         string                    `json:"kind"`
	ObjectID     uint64                    `json:"object_id,omitempty"`
	Context      string                    `json:"context,omitempty"`
	Attempt      uint64                    `json:"attempt,omitempty"`
	DeliveryGUID string                    `json:"-"`
	RawSequence  uint64                    `json:"raw_sequence"`
}

func GitHubCIReceiptDedupeKey(delivery string) string { return "ci-receipt." + delivery }

// GitHubCIReceiptFor names the object of the signed delivery whose raw copy the stream acknowledged.
func GitHubCIReceiptFor(input GithubEnvelopeInput, rawSequence uint64) (Envelope, error) {
	id, context, attempt, head := githubCIObject(input.Event, input.Body)
	switch input.Event {
	case "status":
		id = ""
	case "pull_request":
		// The repository and pull request number together identify a queue entry.
		id = nestedNumberString(input.Body, "pull_request", "number")
		if id == "" {
			id = nestedNumberString(input.Body, "number")
		}
	}
	owner, repo := githubRepo(input.Body)
	fullName := nestedString(input.Body, "repository", "full_name")
	if fullName == "" {
		// Do not promote the raw subject's "unknown" fallback to a repository name.
		login := nestedString(input.Body, "repository", "owner", "login")
		name := nestedString(input.Body, "repository", "name")
		if login != "" && name != "" {
			fullName = login + "/" + name
		}
	}
	objectID, _ := strconv.ParseUint(id, 10, 64)
	runAttempt, _ := strconv.ParseUint(attempt, 10, 64)
	repoID, _ := strconv.ParseUint(nestedNumberString(input.Body, "repository", "id"), 10, 64)
	receipt := GitHubCIReceipt{
		Repository: GitHubCIReceiptRepository{FullName: fullName, ID: repoID},
		HeadSHA:    head, Kind: input.Event, ObjectID: objectID, Context: context, Attempt: runAttempt,
		DeliveryGUID: input.Delivery, RawSequence: rawSequence,
	}
	topic := githubCIReceiptSubject(owner, repo)
	if err := receipt.validate(topic); err != nil {
		return Envelope{}, err
	}
	payload, err := json.Marshal(receipt)
	if err != nil {
		return Envelope{}, err
	}
	item := githubCIEnvelope(input, topic, "CI receipt")
	item.DedupeKey = GitHubCIReceiptDedupeKey(input.Delivery)
	item.Source = "envoy"
	item.Payload = string(payload)
	return item, nil
}

// DecodeGitHubCIReceipt takes the delivery GUID from the envelope instead of repeating it in the
// payload. A consumer must still check its repository grant.
func DecodeGitHubCIReceipt(subject string, envelope Envelope) (GitHubCIReceipt, error) {
	var receipt GitHubCIReceipt
	if !IsGitHubCIReceiptSubject(subject) || envelope.Topic != subject || envelope.Source != "envoy" ||
		envelope.DedupeKey != GitHubCIReceiptDedupeKey(envelope.SourceEventID) {
		return receipt, fmt.Errorf("invalid GitHub CI receipt envelope on %q", subject)
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &receipt); err != nil {
		return GitHubCIReceipt{}, err
	}
	receipt.DeliveryGUID = envelope.SourceEventID
	if err := receipt.validate(subject); err != nil {
		return GitHubCIReceipt{}, err
	}
	return receipt, nil
}

func githubCIReceiptSubject(owner, repo string) string {
	return GithubSubject(owner, repo, GithubCIKind+"."+GitHubCIReceiptKind)
}

var receiptHead = regexp.MustCompile(CommitIDPattern)

func (r GitHubCIReceipt) validate(subject string) error {
	owner, repo, split := strings.Cut(r.Repository.FullName, "/")
	_, kind := githubCICopyActions[r.Kind]
	if !split || owner == "" || repo == "" || strings.Contains(repo, "/") ||
		!strings.EqualFold(subject, githubCIReceiptSubject(owner, repo)) {
		return fmt.Errorf("GitHub CI receipt does not name the subject's repository")
	}
	if !kind || !receiptHead.MatchString(r.HeadSHA) || r.DeliveryGUID == "" || r.RawSequence == 0 {
		return fmt.Errorf("GitHub CI receipt lacks kind, head, delivery or raw sequence")
	}
	if r.Kind == GithubWorkflowRun && r.Attempt == 0 {
		return fmt.Errorf("GitHub CI workflow run receipt must name the exact attempt")
	}
	switch r.Kind {
	case "status":
		if r.Context == "" || r.ObjectID != 0 {
			return fmt.Errorf("GitHub CI status receipt must name a context")
		}
	case "merge_group":
		// GitHub identifies a merge group by its head; it does not send an object ID.
	default:
		if r.ObjectID == 0 || r.Context != "" {
			return fmt.Errorf("GitHub CI receipt must name an object ID")
		}
	}
	return nil
}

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

// githubKindsNamedOnly are the kinds of GitHub's lane a subscriber gets only by naming them: the CI
// kind (GithubCIKind), whose copies carry each CI delivery's body whole, the busiest subjects of the
// lane, and the Event Streams events (GithubEventStreamsKind), which a reader that does not decode them
// would take and give up. A topic or filter of the lane takes their subjects only by naming the kind
// in the kind's place: one with a `*` there or a `>` at or before it takes none of them
// (GithubSessionTopics, GithubFiltersWithoutNamedOnly, IsGithubNamedOnlySubject).
var githubKindsNamedOnly = []string{GithubCIKind, GithubEventStreamsKind}

// GithubKindNamedOnly reports whether kind, a kind token of GitHub's lane, is one a subscriber gets
// only by naming it (githubKindsNamedOnly).
func GithubKindNamedOnly(kind string) bool {
	return slices.Contains(githubKindsNamedOnly, kind)
}

// IsGithubCIKindSubject identifies bodies that use the raw CI representation at the edge.
func IsGithubCIKindSubject(subject string) bool {
	kind, more, ok := githubKindToken(subject)
	return ok && more && kind == GithubCIKind
}

// IsGithubNamedOnlySubject reports whether subject is under a kind of GitHub's lane a subscriber
// gets only by naming it, notifications.github.<owner>.<repo>.ci.> or …stream.>: any subject under
// the kind, a CI delivery's copy or another. The subject index asks it of every subject it matches,
// so it allocates nothing.
func IsGithubNamedOnlySubject(subject string) bool {
	kind, more, ok := githubKindToken(subject)
	return ok && more && GithubKindNamedOnly(kind)
}

// NamesGithubNamedOnlyKind reports whether topic, a session's topic, names a kind a subscriber
// gets only by naming it, literally: notifications.github.<owner>.<repo>.ci or …stream, with any
// tokens after it. A topic that reaches such a subject only through a wildcard at or before the
// kind token does not (GithubSessionTopics).
func NamesGithubNamedOnlyKind(topic string) bool {
	kind, _, ok := githubKindToken(topic)
	return ok && GithubKindNamedOnly(kind)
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

// GithubSessionTopics expands repository and kind wildcards without including kinds that
// sessions must name explicitly. A topic that names a kind keeps its spelling.
func GithubSessionTopics(topic string) []string {
	filters := githubWildcardFilters(topic, false)
	if len(filters) == 0 {
		return []string{topic}
	}
	return filters
}

// GithubNamedOnlyFromWildcard returns the named-only parts removed from a wildcard.
// The session consumer uses them to count messages it passes over when narrowing.
func GithubNamedOnlyFromWildcard(topic string) []string {
	return githubWildcardFilters(topic, true)
}

func githubWildcardFilters(topic string, namedOnly bool) []string {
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
		if namedOnly {
			filters := make([]string, 0, 2*len(githubKindsNamedOnly))
			for _, kind := range githubKindsNamedOnly {
				filter := base + "." + kind
				filters = append(filters, filter, filter+".>")
			}
			return filters
		}
		return GithubFiltersWithoutNamedOnly(base)
	}
	if len(tokens) < 5 || tokens[4] != "*" {
		return nil
	}
	if namedOnly {
		filters := make([]string, 0, len(githubKindsNamedOnly))
		for _, kind := range githubKindsNamedOnly {
			tokens[4] = kind
			filters = append(filters, strings.Join(tokens, "."))
		}
		return filters
	}
	expanded := make([]string, 0, len(GithubTopicKinds))
	for _, kind := range GithubTopicKinds {
		if !GithubKindNamedOnly(kind) {
			tokens[4] = kind
			expanded = append(expanded, strings.Join(tokens, "."))
		}
	}
	return expanded
}

// githubCICopyToken is the token after the event in the subject of the copy of a delivery of event
// whose body is body (GithubCICopySubject), and "" for a delivery that has no copy: an event or an
// action githubCICopyActions does not name, a body that names no token, and a body that holds no
// object named as its event (a status's fields are the body's own). The signature covers the body
// and not X-GitHub-Event, so a signed body sent again under another event would otherwise be
// stored on that event's subject.
func githubCICopyToken(event string, body map[string]any) string {
	actions, carried := githubCICopyActions[event]
	if !carried {
		return ""
	}
	if event == "status" {
		return stringValue(body["state"])
	}
	if _, ok := body[event].(map[string]any); !ok {
		return ""
	}
	action := stringValue(body["action"])
	if actions != nil && !slices.Contains(actions, action) {
		return ""
	}
	return action
}

// GithubCICopyDedupeKey distinguishes a raw CI copy from the normalized envelope of the same
// delivery, while redeliveries of the copy keep one key.
func GithubCICopyDedupeKey(delivery string) string {
	return "github-ci." + delivery
}

// GithubCICopy is the copy GitHub's lane carries of one delivery of a CI event, and whether the
// delivery has one (githubCICopyToken). Its payload is the signed body as GitHub sent it. Its
// dedupe key distinguishes it from the normalized envelope of the same delivery.
func GithubCICopy(input GithubEnvelopeInput, raw []byte) (Envelope, bool) {
	token := githubCICopyToken(input.Event, input.Body)
	if token == "" {
		return Envelope{}, false
	}
	owner, repo := githubRepo(input.Body)
	item := githubCIEnvelope(input, GithubCICopySubject(owner, repo, input.Event, token), githubCISummary(input.Event, token, input.Body))
	item.DedupeKey = GithubCICopyDedupeKey(input.Delivery)
	item.Payload = string(raw)
	return item, true
}

// GithubCICopyMarker is the copy that stands for copied, a delivery's copy (GithubCICopy) the hub
// cannot take whole: on copied's subject and key, its payload a GithubCIMarker naming the delivery
// without its body.
func GithubCICopyMarker(copied Envelope, input GithubEnvelopeInput, bodyBytes int, reason string) Envelope {
	item := githubCIMarkerEnvelope(input, copied.Topic, githubCICopyToken(input.Event, input.Body), bodyBytes, reason)
	item.DedupeKey = copied.DedupeKey
	return item
}

// GithubCIMarker is the payload of a marker envelope (GithubCICopyMarker, GithubCIMarkerEnvelope):
// the delivery it stands for, named without its body. BodyOmitted says why the body is left out; a
// reader that needs a fact of the body reads the named object from GitHub once. Action is GitHub's,
// which a status has none of. ObjectID, ObjectName and HeadSHA are the delivery's object's id, name
// and head commit (githubCIObject): a status's object is its context at its commit, which GitHub
// reads by that name, so ObjectName is the context; every other object is read by its id, and
// ObjectName is left out. RunAttempt is the attempt of the run, or of the job's run, that a
// workflow delivery belongs to: GitHub's read of a run answers its latest attempt, so a reader that
// keys a run by its repository, id and attempt reads the attempt here. CheckRun keeps the fields
// needed to place a check run whose body was omitted. RepositoryID and RepositoryNodeID are
// GitHub's ids of the repository, as every payload of a delivery carries them beside its
// owner/name (githubRepositoryIDs), each left out where GitHub sent none.
type GithubCIMarker struct {
	BodyOmitted      string         `json:"body_omitted"`
	BodyBytes        int            `json:"body_bytes"`
	Event            string         `json:"event"`
	Action           string         `json:"action"`
	Delivery         string         `json:"delivery"`
	Repository       string         `json:"repository"`
	RepositoryID     string         `json:"repository_id,omitempty"`
	RepositoryNodeID string         `json:"repository_node_id,omitempty"`
	ObjectID         string         `json:"object_id"`
	ObjectName       string         `json:"object_name,omitempty"`
	RunAttempt       string         `json:"run_attempt"`
	HeadSHA          string         `json:"head_sha"`
	CheckRun         map[string]any `json:"check_run,omitempty"`
}

// githubCIMarkerEnvelope is the marker of a delivery on topic, whose subject names token: a
// GithubCIMarker naming the delivery, the repository, its object (githubCIObject) and bodyBytes,
// the size of the body GitHub sent, with reason, why the body is left out, and the delivery's own
// summary.
func githubCIMarkerEnvelope(input GithubEnvelopeInput, topic, token string, bodyBytes int, reason string) Envelope {
	owner, repo := githubRepo(input.Body)
	repositoryID, repositoryNodeID := githubRepositoryIDs(input.Body)
	objectID, objectName, runAttempt, headSHA := githubCIObject(input.Event, input.Body)
	marker := GithubCIMarker{
		BodyOmitted:      reason,
		BodyBytes:        bodyBytes,
		Event:            input.Event,
		Action:           stringValue(input.Body["action"]),
		Delivery:         input.Delivery,
		Repository:       owner + "/" + repo,
		RepositoryID:     repositoryID,
		RepositoryNodeID: repositoryNodeID,
		ObjectID:         objectID,
		ObjectName:       objectName,
		RunAttempt:       runAttempt,
		HeadSHA:          headSHA,
	}
	if input.Event == "check_run" {
		if run, ok := input.Body["check_run"].(map[string]any); ok {
			marker.CheckRun = map[string]any{
				"name": run["name"], "status": run["status"], "conclusion": run["conclusion"],
			}
			for _, field := range []string{"app", "check_suite"} {
				if object, ok := run[field].(map[string]any); ok {
					marker.CheckRun[field] = map[string]any{"id": object["id"]}
				}
			}
		}
	}
	// The selected check-run values came from decoded JSON, so they can be encoded again.
	payload, _ := json.Marshal(marker)
	item := githubCIEnvelope(input, topic, fmt.Sprintf("%s; body left out, %d bytes, %s", githubCISummary(input.Event, token, input.Body), bodyBytes, reason))
	item.Payload = string(payload)
	return item
}

// githubCIObject is the id, the name, the run's attempt and the head commit of the object a
// delivery of event names: the object named as the event, but a status's, whose fields are the
// body's own and whose name is its context, and a pull request's head commit, which is its head's
// sha. An object that has none of one, such as a merge group's id, gives "".
func githubCIObject(event string, body map[string]any) (id, name, runAttempt, headSHA string) {
	switch event {
	case "status":
		return nestedNumberString(body, "id"), stringValue(body["context"]), "", stringValue(body["sha"])
	case "pull_request":
		return nestedNumberString(body, event, "id"), "", "", nestedString(body, event, "head", "sha")
	}
	return nestedNumberString(body, event, "id"), "", nestedNumberString(body, event, "run_attempt"), nestedString(body, event, "head_sha")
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

// githubCISummary names a CI delivery of event in one line: its token (githubCICopyToken), its
// repository, and what its object is and where it stands.
func githubCISummary(event, token string, body map[string]any) string {
	owner, repo := githubRepo(body)
	switch event {
	case GithubWorkflowJob:
		return fmt.Sprintf("workflow_job %s %s/%s: %s run %s %s", token, owner, repo,
			first(nestedString(body, event, "name"), 90), nestedNumberString(body, event, "run_id"), githubCIStatus(body, event))
	case GithubWorkflowRun:
		return fmt.Sprintf("workflow_run %s %s/%s: %s run %s attempt %s %s %s", token, owner, repo,
			first(nestedString(body, event, "name"), 90), nestedNumberString(body, event, "id"),
			nestedNumberString(body, event, "run_attempt"), nestedString(body, event, "event"), githubCIStatus(body, event))
	case "check_run":
		return fmt.Sprintf("check_run %s %s/%s: %s check run %s %s", token, owner, repo,
			first(nestedString(body, event, "name"), 90), nestedNumberString(body, event, "id"), githubCIStatus(body, event))
	case "check_suite":
		return fmt.Sprintf("check_suite %s %s/%s: %s check suite %s %s app %s", token, owner, repo,
			first(nestedString(body, event, "head_branch"), 90), nestedNumberString(body, event, "id"),
			githubCIStatus(body, event), nestedString(body, event, "app", "slug"))
	case "status":
		return fmt.Sprintf("status %s %s/%s: %s at %s", token, owner, repo, first(stringValue(body["context"]), 90), stringValue(body["sha"]))
	case "merge_group":
		return fmt.Sprintf("merge_group %s %s/%s: %s", token, owner, repo, nestedString(body, event, "head_ref"))
	}
	return fmt.Sprintf("%s %s %s/%s: #%s", event, token, owner, repo, GithubPRNumber(body["number"]))
}

// githubCIStatus is the status of the object named as event in body, with its conclusion after a
// slash once it has one.
func githubCIStatus(body map[string]any, event string) string {
	status := nestedString(body, event, "status")
	if conclusion := nestedString(body, event, "conclusion"); conclusion != "" {
		status += "/" + conclusion
	}
	return status
}
