package question

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Item is one thing the run read that the answer can link.
type Item struct {
	Kind  string `json:"kind"`
	ID    string `json:"id"`
	Title string `json:"title"`
	Href  string `json:"href"`
}

type citation struct {
	Item
	ref     string
	text    string
	outside bool
}

type issueRead struct {
	Key              string          `json:"key"`
	Title            string          `json:"title"`
	Status           string          `json:"status"`
	Priority         *json.Number    `json:"priority"`
	ResolvedPriority *json.Number    `json:"resolved_priority"`
	Labels           []string        `json:"labels"`
	Parent           *string         `json:"parent"`
	BlockedBy        []string        `json:"blocked_by"`
	Assignee         *string         `json:"assignee"`
	Claim            *claimRead      `json:"claim"`
	Route            *string         `json:"route"`
	DueDate          *string         `json:"due_date"`
	CreatedAt        string          `json:"created_at"`
	ClosedAt         *string         `json:"closed_at"`
	OpenAsks         *json.Number    `json:"open_asks"`
	PrimaryArtifact  string          `json:"primary_artifact_id"`
	Artifacts        []artifactRead  `json:"artifacts"`
	Progress         json.RawMessage `json:"progress"`
}

type claimRead struct {
	Actor actorRead `json:"actor"`
	At    string    `json:"at"`
}

type actorRead struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	Origin *struct {
		SessionTitle string `json:"session_title"`
	} `json:"origin"`
}

func (a actorRead) named() string {
	switch {
	case a.Kind == "session" && a.Origin != nil && a.Origin.SessionTitle != "":
		return fmt.Sprintf("the agent session %q", a.Origin.SessionTitle)
	case a.Kind == "session":
		return "the agent session " + a.ID
	}
	return a.ID
}

type artifactRead struct {
	ID       string  `json:"id"`
	IssueKey *string `json:"issue_key"`
	Project  string  `json:"project"`
	Slug     string  `json:"slug"`
	Name     string  `json:"name"`
	Kind     string  `json:"kind"`
	Primary  bool    `json:"primary"`
	Size     int     `json:"latest_version_size"`
	Version  int     `json:"latest_version"`
	Markdown string  `json:"markdown"`
}

func (a artifactRead) owner() string {
	if a.IssueKey != nil && *a.IssueKey != "" {
		return *a.IssueKey
	}
	return a.Project
}

func (a artifactRead) href() string {
	if a.Primary && a.IssueKey != nil && *a.IssueKey != "" {
		return "dispatch://" + *a.IssueKey + "/spec"
	}
	return "dispatch://" + a.owner() + "/artifact/" + a.Slug
}

func (a artifactRead) title() string {
	if a.Primary && a.IssueKey != nil && *a.IssueKey != "" {
		return "the spec of " + *a.IssueKey
	}
	return a.Name
}

func (a artifactRead) about() string {
	switch {
	case a.Kind == "doc" && !a.Primary:
		return fmt.Sprintf("document %q of %s", a.Name, a.owner())
	case a.Primary:
		return fmt.Sprintf("spec %q of %s", a.Name, a.owner())
	}
	return fmt.Sprintf("file %q of %s", a.Name, a.owner())
}

type commentRead struct {
	ID         string          `json:"id"`
	IssueKey   *string         `json:"issue_key"`
	Author     actorRead       `json:"author"`
	Body       string          `json:"body"`
	CreatedAt  string          `json:"created_at"`
	DeletedAt  *string         `json:"deleted_at"`
	Anchor     *anchorRead     `json:"anchor"`
	Suggestion *suggestionRead `json:"suggestion"`
}

type anchorRead struct {
	Quote string `json:"quote"`
}

type suggestionRead struct {
	ReplaceWith string `json:"replace_with"`
	Accepted    *bool  `json:"accepted"`
}

type askRead struct {
	ID              string    `json:"id"`
	IssueKey        *string   `json:"issue_key"`
	Author          actorRead `json:"author"`
	Question        string    `json:"question"`
	State           string    `json:"state"`
	CreatedAt       string    `json:"created_at"`
	WaitingOnPerson *string   `json:"waiting_on_person"`
	Options         []struct {
		Label string `json:"label"`
	} `json:"options"`
	Answer *struct {
		User     string   `json:"user"`
		Selected []string `json:"selected"`
		Text     *string  `json:"text"`
		At       string   `json:"at"`
	} `json:"answer"`
}

type messageRead struct {
	ID        string        `json:"id"`
	IssueKey  *string       `json:"issue_key"`
	Author    actorRead     `json:"author"`
	Body      string        `json:"body"`
	CreatedAt string        `json:"created_at"`
	Replies   []messageRead `json:"replies"`
}

type eventRead struct {
	Type      string          `json:"type"`
	Actor     actorRead       `json:"actor"`
	CreatedAt string          `json:"created_at"`
	Payload   json.RawMessage `json:"payload"`
}

type list[T any] struct {
	Items []T `json:"items"`
	Total int `json:"total"`
}

type searchRead struct {
	list[hit]
	Degraded string `json:"degraded"`
	Query    struct {
		WordsLeftOut int `json:"words_left_out"`
	} `json:"query"`
}

func (s searchRead) partial() bool { return s.Degraded != "" || s.Query.WordsLeftOut > 0 }

func decode(body []byte, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	return decoder.Decode(into)
}

func issueHref(key string) string { return "dispatch://" + key }

func priorityText(issue issueRead) string {
	priority := issue.Priority
	if priority == nil {
		priority = issue.ResolvedPriority
	}
	if priority == nil {
		return "no priority"
	}
	return "P" + priority.String()
}

func optional(value *string, otherwise string) string {
	if value == nil || *value == "" {
		return otherwise
	}
	return *value
}

func (i issueRead) line() string {
	return fmt.Sprintf("%s · %s, with %s · %s · %s", i.Key, statusWords(i.Status), optional(i.Assignee, "nobody"),
		priorityText(i), i.Title)
}

func (i issueRead) whole(now time.Time, route string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "issue %s: %s\n", i.Key, i.Title)
	fmt.Fprintf(&b, "status %s, with %s; %s; labels %s; parent %s\n", statusWords(i.Status), optional(i.Assignee, "nobody"),
		priorityText(i), joinedOr(i.Labels, "none"), optional(i.Parent, "none"))
	if i.Claim != nil {
		fmt.Fprintf(&b, "claim held by %s since %s\n", i.Claim.Actor.named(), when(i.Claim.At, now))
	} else {
		b.WriteString("claim: nobody holds it\n")
	}
	fmt.Fprintf(&b, "route: %s\n", route)
	if len(i.BlockedBy) > 0 {
		fmt.Fprintf(&b, "blocked by %s\n", strings.Join(i.BlockedBy, ", "))
	}
	if i.DueDate != nil {
		fmt.Fprintf(&b, "due %s\n", when(*i.DueDate, now))
	}
	fmt.Fprintf(&b, "created %s", when(i.CreatedAt, now))
	if i.ClosedAt != nil {
		fmt.Fprintf(&b, "; closed %s", when(*i.ClosedAt, now))
	}
	b.WriteString("\n")
	return b.String()
}

func joinedOr(values []string, otherwise string) string {
	if len(values) == 0 {
		return otherwise
	}
	return strings.Join(values, ", ")
}

var statusText = map[string]string{
	"triage": "triage", "backlog": "backlog", "icebox": "icebox", "todo": "todo", "in_progress": "in progress",
	"testing": "testing", "needs_review": "needs review", "retro": "retro", "done": "done",
}

func statusWords(status string) string {
	if words, known := statusText[status]; known {
		return words
	}
	return status
}

func (c commentRead) whole(issue, by string, now time.Time) string {
	return fmt.Sprintf("comment on %s by %s at %s%s:\n%s\n", issue, by, when(c.CreatedAt, now), c.suggested(), c.Body)
}

func (c commentRead) suggested() string {
	if c.Suggestion == nil {
		return ""
	}
	replaced := ""
	if c.Anchor != nil && c.Anchor.Quote != "" {
		replaced = fmt.Sprintf(" %q", cut(c.Anchor.Quote, suggestedChars))
	}
	state := "open: nobody has accepted or rejected it yet"
	switch {
	case c.Suggestion.Accepted == nil:
	case *c.Suggestion.Accepted:
		state = "accepted, so the document took it and it is not open"
	default:
		state = "rejected, so the document did not take it and it is not open"
	}
	return fmt.Sprintf(", a suggestion to replace%s with %q, %s", replaced, cut(c.Suggestion.ReplaceWith, suggestedChars), state)
}

func (m messageRead) whole(issue, by string, now time.Time) string {
	return fmt.Sprintf("message on %s from %s at %s:\n%s\n", issue, by, when(m.CreatedAt, now), m.Body)
}

func (k askRead) whole(issue, by string, now time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "ask on %s by %s at %s, %s", issue, by, when(k.CreatedAt, now), k.State)
	if k.State == "open" && k.Answer == nil {
		b.WriteString(", and nobody has answered it yet")
	}
	if k.WaitingOnPerson != nil && k.State == "open" {
		fmt.Fprintf(&b, ", addressed to %s, though Dispatch takes an answer from other people too", *k.WaitingOnPerson)
	}
	fmt.Fprintf(&b, ":\n%s\n", k.Question)
	if len(k.Options) > 0 {
		labels := make([]string, len(k.Options))
		for at, option := range k.Options {
			labels[at] = option.Label
		}
		fmt.Fprintf(&b, "options: %s\n", strings.Join(labels, "; "))
	}
	if k.Answer != nil {
		fmt.Fprintf(&b, "answered by %s at %s", k.Answer.User, when(k.Answer.At, now))
		if len(k.Answer.Selected) > 0 {
			fmt.Fprintf(&b, ", choosing %s", strings.Join(k.Answer.Selected, "; "))
		}
		if k.Answer.Text != nil && *k.Answer.Text != "" {
			fmt.Fprintf(&b, ": %s", *k.Answer.Text)
		}
		b.WriteString("\n")
	}
	return b.String()
}

func (e eventRead) whole(now time.Time) string {
	var payload struct {
		Changed  []string `json:"changed"`
		Status   string   `json:"status"`
		Assignee *string  `json:"assignee"`
		Priority *int     `json:"priority"`
	}
	_ = json.Unmarshal(e.Payload, &payload)
	line := fmt.Sprintf("%s %s by %s", when(e.CreatedAt, now), e.Type, e.Actor.named())
	if slices.Contains(payload.Changed, "status") && payload.Status != "" {
		line += ", status " + statusWords(payload.Status)
	}
	return line
}

func when(text string, now time.Time) string {
	thisYear := now.UTC().Year()
	if at, err := time.Parse(time.RFC3339Nano, text); err == nil {
		if at = at.UTC(); at.Year() == thisYear {
			return at.Format("2 January, 15:04 UTC")
		}
		return at.Format("2 January 2006, 15:04 UTC")
	}
	if day, err := time.Parse(time.DateOnly, text); err == nil {
		if day.Year() == thisYear {
			return day.Format("2 January")
		}
		return day.Format("2 January 2006")
	}
	return text
}

func cut(text string, limit int) string {
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	runes := []rune(text)
	return string(runes[:limit]) + "\n[cut: the rest is not given]"
}

func escapedPath(parts ...string) string {
	escaped := make([]string, len(parts))
	for at, part := range parts {
		escaped[at] = url.PathEscape(part)
	}
	return strings.Join(escaped, "/")
}

func query(values map[string]string) string {
	q := url.Values{}
	for name, value := range values {
		q.Set(name, value)
	}
	return q.Encode()
}

func atoi(text string) int {
	number, _ := strconv.Atoi(text)
	return number
}
