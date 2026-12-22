package contracts

import (
	"slices"
	"strings"
)

// GithubEvent is a decoded GitHub body. Each mapper's declaration supplies its decoder; only
// structs in this package implement it. DecodeGithubEvent preserves malformed optional-field
// tolerance, and timestamps remain strings so their exact text reaches subscribers.
type GithubEvent interface{ githubFields() *GithubEventFields }

// GithubEventFields are the delivery fields shared by event structs.
type GithubEventFields struct {
	Action     string           `json:"action"`
	Repository GithubRepository `json:"repository"`
	Sender     GithubUser       `json:"sender"`
}

func (e *GithubEventFields) githubFields() *GithubEventFields { return e }

// GithubRepository is the repository identity and default branch a mapper reads, and the time of
// the push a push event names (PushedAt).
type GithubRepository struct {
	ID            GithubNumber `json:"id"`
	Name          string       `json:"name"`
	FullName      string       `json:"full_name"`
	Owner         GithubUser   `json:"owner"`
	DefaultBranch string       `json:"default_branch"`
	PushedAt      GithubTime   `json:"pushed_at"`
}

// GithubUser is an account as a mapper reads it.
type GithubUser struct {
	ID    GithubNumber `json:"id"`
	Login string       `json:"login"`
	Type  string       `json:"type"`
}

// names is the delivery's repository owner and name. It prefers full_name, which names the
// canonical repository and is also the payload's repo (fullName): the topic and the payload must
// agree, or Dispatch's intake treats the message as a former-name copy. Where full_name does not
// split into two non-empty parts, owner.login and name supply the answer, with "unknown" for each
// part still missing.
func (r GithubRepository) names() (owner, repo string) {
	owner, repo, _ = strings.Cut(r.FullName, "/")
	if owner == "" || repo == "" {
		owner, repo = r.Owner.Login, r.Name
	}
	if owner == "" {
		owner = "unknown"
	}
	if repo == "" {
		repo = "unknown"
	}
	return
}
func (r GithubRepository) fullName() string {
	if r.FullName != "" {
		return r.FullName
	}
	owner, repo := r.names()
	if owner != "unknown" && repo != "unknown" {
		return owner + "/" + repo
	}
	return ""
}

// GithubEnvelopeInput is one decoded delivery and the ids assigned to its envelopes.
type GithubEnvelopeInput struct {
	Event    string
	Delivery string
	Body     GithubEvent
	EventID  string
	TraceID  string
}

// DecodeGithubEvent decodes the fields read by event's mappers, using the event's own declaration.
// A workflow_job and a status, which no envelope mapper maps, decode into the fields the CI lane
// and GitHub's CI copies read (githubWorkflowJobEvent, githubStatusEvent). Other unknown events are
// decoded for valid JSON and delivery logging but have no mapper.
func DecodeGithubEvent(event string, raw []byte) (GithubEvent, error) {
	for _, d := range githubMappers[event] {
		return d.Decode(raw)
	}
	switch event {
	case GithubWorkflowJob:
		return decodeGithub[githubWorkflowJobEvent](raw)
	case "status":
		return decodeGithub[githubStatusEvent](raw)
	}
	return decodeGithub[GithubEventFields](raw)
}
func decodeGithub[T any](raw []byte) (GithubEvent, error) {
	body := new(T)
	event := any(body).(GithubEvent)
	return event, decodeBody(raw, body)
}
func typedGithub[T any](d githubDelivery) (*T, error) {
	if d.Parsed != nil {
		return any(d.Parsed).(*T), nil
	}
	body := new(T)
	return body, decodeBody(d.Body, body)
}

// Action and Sender expose the signed fields the receiver logs, without a second body decode.
func GithubAction(body GithubEvent) string     { return body.githubFields().Action }
func GithubSender(body GithubEvent) GithubUser { return body.githubFields().Sender }

// GithubCommentEvent reports whether this event's declaration carries comment or review text,
// whose author is logged by the receiver and whose created/submitted delivery may mention agents.
func GithubCommentEvent(event string) bool {
	for _, declaration := range githubMappers[event] {
		if declaration.Text == commentText || declaration.Text == reviewText {
			return true
		}
	}
	return false
}

func deliveryOf(input GithubEnvelopeInput, trigger string) githubDelivery {
	return githubDelivery{Event: input.Event, ID: input.Delivery, Parsed: input.Body, EventID: input.EventID, TraceID: input.TraceID, MentionTrigger: trigger}
}
func (a githubActions) accepts(action string) bool {
	if a.every {
		return true
	}
	for _, name := range a.names {
		if action == name {
			return true
		}
	}
	return false
}

// GithubEnvelopes returns publishable envelopes in publish order. Mention copies and a workflow's
// default-branch copy precede their base envelope; CI observations never become raw envelopes.
func GithubEnvelopes(input GithubEnvelopeInput, trigger string) []Envelope {
	if input.Body == nil {
		return nil
	}
	for _, d := range githubMappers[input.Event] {
		mapper, ok := d.Map.(envelopeMapper)
		if !ok || !d.Actions.accepts(GithubAction(input.Body)) {
			continue
		}
		items, _ := mapper(deliveryOf(input, trigger))
		out := items[:0]
		for _, item := range items {
			if item.Topic != "" && item.Payload != "" {
				out = append(out, item)
			}
		}
		return out
	}
	return nil
}

// GithubEnvelope returns the base envelope of a mapped delivery, without publication-only filters.
func GithubEnvelope(input GithubEnvelopeInput) Envelope {
	if input.Body == nil {
		return Envelope{}
	}
	for _, declaration := range githubMappers[input.Event] {
		if mapper, ok := declaration.Map.(envelopeMapper); ok {
			delivery := deliveryOf(input, "")
			delivery.BaseOnly = true
			items, _ := mapper(delivery)
			if len(items) > 0 {
				return items[len(items)-1]
			}
		}
	}
	return Envelope{}
}

// GithubCIObservations extracts the CI observations declared for this decoded event.
func GithubCIObservations(event string, body GithubEvent, verdictAppID string) []CIObservation {
	if body == nil {
		return nil
	}
	for _, d := range githubMappers[event] {
		mapper, ok := d.Map.(observationMapper)
		if !ok || !d.Actions.accepts(GithubAction(body)) {
			continue
		}
		items, _ := mapper(githubDelivery{Event: event, Parsed: body, VerdictAppID: verdictAppID})
		return items
	}
	return nil
}

// GithubCIUnattributed maps a check_run or check_suite delivery that names no pull request
// (neither its pull_requests list nor a refs/pull/<n>/head head branch) to the observation
// GithubCIObservations would map it to for a pull request, under the same verdict and suite
// rules, with Number "": the listener records it onto the records it already holds of that commit
// (cistore.Store.RecordHeld). ok is false where the delivery names a pull request, which
// GithubCIObservations takes, and where it carries nothing recordable.
func GithubCIUnattributed(event string, body GithubEvent, verdictAppID string) (CIObservation, bool) {
	if body == nil {
		return CIObservation{}, false
	}
	for _, d := range githubMappers[event] {
		mapper, ok := d.Map.(observationMapper)
		if !ok || !d.Actions.accepts(GithubAction(body)) {
			continue
		}
		items, _ := mapper(githubDelivery{Event: event, Parsed: body, VerdictAppID: verdictAppID, Unattributed: true})
		if len(items) != 1 {
			return CIObservation{}, false
		}
		return items[0], true
	}
	return CIObservation{}, false
}
func githubItem(d githubDelivery, topic, summary string, payload map[string]string) Envelope {
	return Envelope{EventID: d.EventID, Source: "github", SourceEventID: d.ID, Topic: topic, DedupeKey: "github." + d.ID,
		IssuedAt: NowMillis(), PayloadSummary: OneLineSummary(summary), Payload: payloadJSON(payload), TraceID: d.TraceID}
}
func resourceTopic(r GithubRepository, parent, kind, number string) string {
	owner, repo := r.names()
	if number != "" {
		if parent != kind {
			kind = parent + "." + number + "." + kind
		} else {
			kind += "." + number
		}
	}
	return GithubSubject(owner, repo, kind)
}
func mentionCopies(d githubDelivery, r GithubRepository, parent, number, text string, item Envelope) []Envelope {
	if !ContainsMention(text, d.MentionTrigger) {
		return []Envelope{item}
	}
	owner, repo := r.names()
	out := make([]Envelope, 0, 3)
	if number != "" {
		copy := item
		copy.Topic = GithubSubject(owner, repo, parent+"."+number+".mention")
		out = append(out, copy)
	}
	copy := item
	copy.Topic = GithubSubject(owner, repo, "mention")
	return append(out, copy, item)
}

// GithubEventStreamsKind separates cipher's Event Streams from webhook deliveries.
const GithubEventStreamsKind = "stream"

// GithubTopicKinds lists the kinds after a GitHub topic's owner and repository, in sorted order:
// ci (GithubCIKind), the checks settlements' and the CI copies' kind, mention, cipher's Event
// Streams (GithubEventStreamsKind), and the tokens declareMapper adds for each event, sorted and
// unique.
var GithubTopicKinds = []string{GithubCIKind, githubMentionKind, GithubEventStreamsKind}

// retiredGithubTopicKinds are kinds no mapper publishes any more whose messages an earlier
// listener may have left in the stream: the retention durable's filters keep covering them, as
// they did when the stream's generation was pinned.
var retiredGithubTopicKinds = []string{"sub_issue"}

// GithubFiltersWithoutCI keeps normal GitHub events, including Event Streams and a retired kind,
// without the raw CI copies: each kind but ci and the subtree under it, after prefix, the subject
// up to the kind token without its trailing dot (GithubTopicPrefix+"*.*" for every repository).
func GithubFiltersWithoutCI(prefix string) []string {
	return githubFiltersWithoutCI(prefix, true)
}

// GithubWebhookFiltersWithoutCI is for consumers that read only the listener's webhook events
// and settlement topics, not cipher's Event Streams.
func GithubWebhookFiltersWithoutCI(prefix string) []string {
	return githubFiltersWithoutCI(prefix, false)
}

func githubFiltersWithoutCI(prefix string, streams bool) []string {
	kinds := slices.Concat(GithubTopicKinds, retiredGithubTopicKinds)
	slices.Sort(kinds)
	kinds = slices.Compact(kinds)
	filters := make([]string, 0, 2*len(kinds))
	for _, kind := range kinds {
		if kind != GithubCIKind && (streams || kind != GithubEventStreamsKind) {
			filter := prefix + "." + kind
			filters = append(filters, filter, filter+".>")
		}
	}
	return filters
}

const githubJobKind = "job"
const githubMentionKind = "mention"
const githubDefaultBranchKind = "default_branch"

// These workflow paths are relayed even when GitHub lists pull requests on the run.
const CIResultsPath = ".github/workflows/ci-results.yaml"
const CIResultsPushPath = ".github/workflows/ci-results-push.yaml"

func IsCIResultsPath(path string) bool { return path == CIResultsPath || path == CIResultsPushPath }

// githubIssue and githubPullRequest contain only fields read by their event mappers, and a pull
// request's id, which the marker of its CI copy names (githubCIDeliveryOf).
type githubIssue struct {
	Number            GithubNumber `json:"number"`
	Title             string       `json:"title"`
	Body              string       `json:"body"`
	HTMLURL           string       `json:"html_url"`
	User              GithubUser   `json:"user"`
	AuthorAssociation string       `json:"author_association"`
	PullRequest       jsonPresent  `json:"pull_request"`
}

func (i githubIssue) author() GithubTextAuthor {
	return GithubTextAuthor{Author: i.User.Login, AuthorAssociation: i.AuthorAssociation}
}

type githubPullRequest struct {
	ID                GithubNumber `json:"id"`
	Number            GithubNumber `json:"number"`
	Title             string       `json:"title"`
	Body              string       `json:"body"`
	HTMLURL           string       `json:"html_url"`
	User              GithubUser   `json:"user"`
	AuthorAssociation string       `json:"author_association"`
	Head              githubBranch `json:"head"`
	Base              githubBranch `json:"base"`
	State             string       `json:"state"`
	Draft             bool         `json:"draft"`
	Merged            bool         `json:"merged"`
	MergeCommitSHA    string       `json:"merge_commit_sha"`
	MergedAt          string       `json:"merged_at"`
	MergedBy          GithubUser   `json:"merged_by"`
	UpdatedAt         string       `json:"updated_at"`
	Stack             *struct {
		Number   GithubNumber `json:"number"`
		Position GithubNumber `json:"position"`
		Size     GithubNumber `json:"size"`
		Base     struct {
			Ref string `json:"ref"`
		} `json:"base"`
	} `json:"stack"`
}
type githubBranch struct {
	Ref  string           `json:"ref"`
	SHA  string           `json:"sha"`
	Repo GithubRepository `json:"repo"`
}
type githubComment struct {
	Body              string       `json:"body"`
	User              GithubUser   `json:"user"`
	AuthorAssociation string       `json:"author_association"`
	HTMLURL           string       `json:"html_url"`
	Path              string       `json:"path"`
	Line              GithubNumber `json:"line"`
	OriginalLine      GithubNumber `json:"original_line"`
}

func (c githubComment) author() GithubTextAuthor {
	return GithubTextAuthor{Author: c.User.Login, AuthorAssociation: c.AuthorAssociation}
}
func (c githubComment) line() string {
	if s := c.Line.Text(); s != "" {
		return s
	}
	return c.OriginalLine.Text()
}
