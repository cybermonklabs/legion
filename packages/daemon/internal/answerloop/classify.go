package answerloop

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type Kind string

const (
	KindMessage     Kind = "message"
	KindMention     Kind = "mention"
	KindAskReply    Kind = "ask_reply"
	KindThreadReply Kind = "thread_reply"
	KindEnvoy       Kind = "envoy"
)

func answerMark(id string) string { return intake.AnswerMarker + id + " -->" }

var escapedAnswerMarker = `\u003c` + intake.AnswerMarker[1:]

const outboxDedupePrefix = "legion-outbox:"

type Origin struct {
	Kind          Kind
	Identity      string
	Text          string
	Asker         string
	Where         string
	Ref           string
	MayAskNothing bool
	MessageID     string
	CommentID     string
	Target        string
	Attempt       int
	Direct        bool
	Issue         string
	AskID         string
	Thread        string
	Sender        string
	EventID       string
	AnswerOrigin  *listenerwire.AnswerOrigin
}

type Verdict struct {
	Question *Origin
	Delivery *Origin
	Decision *Decision
	Because  string
	wake     handoffWake
}

type handoffWake string

const (
	wakesNobody   handoffWake = ""
	wakesAgent    handoffWake = "agent"
	wakesFollower handoffWake = "follower"
)

type Reader interface {
	AskThread(ctx context.Context, askID string) (dispatch.AskThread, error)
	Thread(ctx context.Context, commentID string) (dispatch.Thread, error)
}

func QuestionID(project, identity, token string) string {
	sum := sha256.Sum256([]byte(project + "\x00" + identity + "\x00" + token))
	return hex.EncodeToString(sum[:16])
}

func Classify(ctx context.Context, h intake.Handoff, conv store.AgentConversation, reader Reader) (Verdict, error) {
	env := h.Envelope
	switch {
	case strings.Contains(env.DedupeKey, record.AnswerKeyPrefix) || env.Source != "dispatch" && (carriesLoopMark(env.PayloadSummary) || carriesLoopMark(env.Payload)):
		if env.Source == "agent" && env.SourceSession != "" && !strings.Contains(env.DedupeKey, record.AnswerKeyPrefix) {
			origin, err := ReadOrigin(h)
			if err != nil {
				return Verdict{}, err
			}
			return Verdict{Delivery: &origin, Because: "the loop's own answer"}, nil
		}
		return Verdict{Because: "the loop's own answer"}, nil
	case strings.HasPrefix(env.DedupeKey, outboxDedupePrefix):
		return Verdict{Because: "the daemon's own notice"}, nil
	case env.Source == "envoy":
		return Verdict{Because: "the broker's own message"}, nil
	case env.Source == "dispatch":
		return classifyDispatch(ctx, h, conv, reader)
	case env.Source == "agent" && env.SourceSession != "":
		origin, err := ReadOrigin(h)
		if err != nil {
			return Verdict{}, err
		}
		return Verdict{Question: &origin}, nil
	default:
		return Verdict{Because: fmt.Sprintf("a message from %q no agent answers", env.Source), wake: wakesAgent}, nil
	}
}

func classifyDispatch(ctx context.Context, h intake.Handoff, conv store.AgentConversation, reader Reader) (Verdict, error) {
	event, err := intake.DispatchOf(h.Envelope)
	if err != nil {
		return Verdict{Because: err.Error()}, nil
	}
	switch {
	case event.Actor.Kind == "session" && (carriesLoopMark(event.Payload.Body) || carriesLoopMark(h.Envelope.PayloadSummary) || carriesLoopMark(h.Envelope.Payload)):
		return Verdict{Because: "the loop's own answer"}, nil
	case strings.HasPrefix(event.Actor.ID, dispatch.DaemonSessionPrefix):
		return Verdict{Because: "the daemon's own post"}, nil
	}
	verdict, err := classifyDispatchEvent(ctx, h, conv, reader, event)
	if err != nil || verdict.Question != nil || verdict.Decision != nil || actedByAgent(h, event) {
		verdict.wake = wakesNobody
	}
	return verdict, err
}

func actedByAgent(h intake.Handoff, event intake.DispatchEvent) bool {
	return event.Actor.Kind == "session" && event.Actor.ID == h.TargetSession
}

const reviewForArchitect = "a review of the agent's document, which reaches its architect as the document's review"

func asksNothing(because string) Verdict { return Verdict{Because: because, wake: wakesAgent} }

func classifyDispatchEvent(ctx context.Context, h intake.Handoff, conv store.AgentConversation, reader Reader, event intake.DispatchEvent) (Verdict, error) {
	ownAsk := func(askID string) (bool, error) {
		ask, err := reader.AskThread(ctx, askID)
		if err != nil {
			return false, fmt.Errorf("read the author of ask %s: %w", askID, err)
		}
		return ask.Author.Kind == "session" && ask.Author.ID == h.TargetSession, nil
	}
	var decision *Decision
	switch event.Type {
	case "message.created":
		if event.Delivery == nil {
			return asksNothing("a message not sent to the agent, with no delivery to answer"), nil
		}
	case "comment.created":
		if event.Delivery != nil && directReply(event.Payload) && len(event.Payload.Deliveries) == 0 {
			return asksNothing("a Define side question, which lists no delivery attempt and which Dispatch sends only to a live session"), nil
		}
		if event.Payload.AskID == nil {
			if because, err := commentSkip(ctx, h, event, reader); err != nil || because != "" {
				return asksNothing(because), err
			}
			break
		}
		own, err := ownAsk(*event.Payload.AskID)
		if err != nil {
			return Verdict{}, err
		}
		switch {
		case own && event.HandsTurnBack():
			if decision, err = decisionFor(event, conv); err != nil {
				return asksNothing(err.Error()), nil
			}
		case !own && event.Delivery == nil:
			return Verdict{Because: "a reply on an ask the agent follows but did not open", wake: wakesFollower}, nil
		}
	case "ask.answered":
		own, err := ownAsk(event.Payload.ID)
		switch {
		case err != nil:
			return Verdict{}, err
		case !own:
			return Verdict{Because: "an answer to an ask the agent did not open", wake: wakesFollower}, nil
		case !event.Actor.Person():
			return asksNothing("an answer no person gave"), nil
		case event.Payload.Kind == record.AskApproval:
			return Verdict{Because: reviewForArchitect, wake: wakesNobody}, nil
		}
		if decision, err = decisionFor(event, conv); err != nil {
			return asksNothing(err.Error()), nil
		}
		if answer := event.Payload.Answer; answer == nil || answer.Text == nil || strings.TrimSpace(*answer.Text) == "" {
			return Verdict{Decision: decision, Because: "a decision whose answer has no text, which asks nothing"}, nil
		}
	case "check_in.changed":
		return Verdict{Because: "a check-in change, which asks the agent nothing", wake: wakesNobody}, nil
	default:
		return asksNothing("a " + event.Type + " event, which asks the agent nothing"), nil
	}
	origin, err := ReadOrigin(h)
	if err != nil {
		return Verdict{Decision: decision, Because: err.Error(), wake: wakesAgent}, nil
	}
	if decision != nil {
		origin.MayAskNothing = true
	}
	return Verdict{Question: &origin, Decision: decision}, nil
}

func commentSkip(ctx context.Context, h intake.Handoff, event intake.DispatchEvent, reader Reader) (string, error) {
	p := event.Payload
	switch {
	case event.Delivery != nil:
		return "", nil
	case p.ReplyTo == nil:
		return "a root comment that does not mention the agent", nil
	case !event.Actor.Person():
		return "a reply in a comment thread that no person wrote", nil
	case len(p.Mentions) > 0:
		return "a reply in a comment thread that mentions someone, answered only as a mention by each agent it mentions", nil
	case eventIssue(event) == "":
		return "a reply in a document's comment thread, which has no issue thread to answer on", nil
	}
	root := *p.ReplyTo
	thread, err := reader.Thread(ctx, root)
	if err != nil {
		return "", fmt.Errorf("read the comment thread of %s: %w", root, err)
	}
	at := slices.IndexFunc(thread.Replies, func(c dispatch.Comment) bool { return c.ID == p.ID })
	if at < 0 {
		return fmt.Sprintf("a reply the comment thread of %s does not hold", root), nil
	}
	answerer, wrote := thread.Root.Author, "root"
	if at > 0 && thread.Replies[at-1].Author.Kind == "session" {
		answerer, wrote = thread.Replies[at-1].Author, "newest comment before the reply"
	}
	switch {
	case answerer.Kind != "session":
		return "a reply in a comment thread whose root and newest comment before the reply no agent wrote", nil
	case answerer.ID != h.TargetSession:
		return fmt.Sprintf("a reply in a comment thread that session %s answers, as the author of its %s", answerer.ID, wrote), nil
	}
	return "", nil
}

func decisionFor(event intake.DispatchEvent, conv store.AgentConversation) (*Decision, error) {
	decided, err := readDecision(event)
	if err != nil {
		return nil, err
	}
	return &Decision{AgentMessageDecision: decided, Conversation: conv}, nil
}

func readDecision(event intake.DispatchEvent) (record.AgentMessageDecision, error) {
	p := event.Payload
	issue := eventIssue(event)
	d := record.AgentMessageDecision{Asker: event.Actor.Kind + ":" + event.Actor.ID, Text: decisionText(event), AskIssue: issue}
	switch event.Type {
	case "ask.answered":
		if event.ID <= 0 || p.ID == "" {
			return record.AgentMessageDecision{}, fmt.Errorf("the Dispatch ask.answered names no event id or ask id")
		}
		d.ID, d.Ref = dispatchEventIdentity(event.ID), itemRef(issue, "ask", p.ID)
		d.Answered, d.AskKind = true, p.Kind
	default:
		if p.ID == "" {
			return record.AgentMessageDecision{}, fmt.Errorf("the Dispatch %s names no comment id", event.Type)
		}
		d.ID, d.Ref = "dispatch:"+p.ID, itemRef(issue, "comment", p.ID)
	}
	return d, nil
}

func decisionText(event intake.DispatchEvent) string {
	answer := event.Payload.Answer
	if event.Type != "ask.answered" {
		return event.Payload.Body
	}
	if answer == nil {
		return ""
	}
	var parts []string
	if len(answer.Selected) > 0 {
		parts = append(parts, "Selected: "+strings.Join(answer.Selected, "; "))
	}
	if answer.Text != nil && strings.TrimSpace(*answer.Text) != "" {
		parts = append(parts, *answer.Text)
	}
	return strings.Join(parts, "\n\n")
}

func dispatchEventIdentity(id int64) string { return "dispatch:" + strconv.FormatInt(id, 10) }

func eventIssue(event intake.DispatchEvent) string {
	switch {
	case event.Payload.IssueKey != nil:
		return *event.Payload.IssueKey
	case event.IssueKey != nil:
		return *event.IssueKey
	}
	return ""
}

func itemRef(issue, kind, id string) string {
	if issue == "" {
		return "dispatch " + kind + " " + id
	}
	return "dispatch://" + issue + "/" + kind + "/" + id
}

func directReply(p intake.DispatchPayload) bool {
	return p.DirectSessionID != nil || p.IssueKey == nil && p.ArtifactID == nil
}

func directIdentity(comment string, attempt int) string {
	return "dispatch:" + comment + "/attempt/" + strconv.Itoa(attempt)
}

func ReadOrigin(h intake.Handoff) (Origin, error) { return readOrigin(h, false) }

func readOrigin(h intake.Handoff, followed bool) (Origin, error) {
	env := h.Envelope
	if env.Source != "dispatch" {
		text := env.Payload
		if text == "" {
			text = env.PayloadSummary
		}
		asker := "session:" + env.SourceSession
		if env.Sender != nil && env.Sender.SessionID == env.SourceSession && env.Sender.Title != "" {
			asker += " (" + env.Sender.Title + ")"
		}
		return Origin{
			Kind: KindEnvoy, Identity: env.DedupeKey, Text: text, Asker: asker,
			Where: "an Envoy message from session " + env.SourceSession, Ref: "envoy:" + env.EventID, MayAskNothing: true,
			Sender: env.SourceSession, EventID: env.EventID,
		}, nil
	}
	event, err := intake.DispatchOf(env)
	if err != nil {
		return Origin{}, err
	}
	p := event.Payload
	if p.ID == "" {
		return Origin{}, fmt.Errorf("the Dispatch %s of %s names no id", event.Type, env.EventID)
	}
	issue := eventIssue(event)
	o := Origin{Identity: "dispatch:" + p.ID, Text: p.Body, Asker: event.Actor.Kind + ":" + event.Actor.ID, Issue: issue}
	switch {
	case event.Type == "message.created" && event.Delivery != nil:
		o.Kind, o.MessageID, o.Attempt, o.Ref = KindMessage, p.ID, event.Delivery.Attempt, itemRef(issue, "message", p.ID)
		if p.Target != nil {
			o.Target = *p.Target
		}
		if issue == "" {
			o.Where = "a message on the agent's Dispatch conversation page"
		} else {
			o.Where = "a Dispatch message on " + issue
		}
	case event.Type == "comment.created" && event.Delivery != nil && directReply(p):
		id := event.Delivery.CommentID
		if id == "" {
			return Origin{}, fmt.Errorf("the Dispatch delivery of %s names no comment", p.ID)
		}
		o.Kind, o.Direct, o.CommentID, o.Target, o.Attempt = KindMention, true, id, event.Delivery.Target, event.Delivery.Attempt
		o.Identity, o.Ref = directIdentity(id, o.Attempt), itemRef("", "comment", id)
		if p.ReplyTo != nil {
			o.Thread = *p.ReplyTo
		}
		if p.DirectSessionID != nil {
			o.Where = "a direct post in the agent's Dispatch conversation"
		} else {
			o.Where = "a Dispatch post to the agent's role"
		}
	case event.Type == "comment.created" && event.Delivery != nil:
		o.Kind, o.CommentID, o.Target, o.Attempt = KindMention, p.ID, event.Delivery.Target, event.Delivery.Attempt
		if p.ReplyTo != nil {
			o.Thread = *p.ReplyTo
			o.MayAskNothing = true
		}
		if p.AskID != nil {
			o.AskID = *p.AskID
		}
		o.Ref = itemRef(issue, "comment", p.ID)
		if issue == "" {
			o.Where = "a Dispatch comment mentioning the agent on a document"
		} else {
			o.Where = "a Dispatch comment mentioning the agent on " + issue
		}
	case event.Type == "comment.created" && p.AskID != nil:
		if issue == "" {
			return Origin{}, fmt.Errorf("the reply %s is on a document's ask, which has no issue thread to answer on", p.ID)
		}
		o.Kind, o.CommentID, o.AskID = KindAskReply, p.ID, *p.AskID
		o.Where, o.Ref = "a reply on "+askWhere(*p.AskID, issue, followed), itemRef(issue, "comment", p.ID)
		o.MayAskNothing = event.HandsTurnBack()
	case event.Type == "comment.created" && event.Delivery == nil && p.AskID == nil && p.ReplyTo != nil:
		if issue == "" {
			return Origin{}, fmt.Errorf("the reply %s is in a document's comment thread, which has no issue thread to answer on", p.ID)
		}
		o.Kind, o.CommentID, o.Thread, o.MayAskNothing = KindThreadReply, p.ID, *p.ReplyTo, true
		o.Where, o.Ref = "a reply in the comment thread of "+*p.ReplyTo+" on "+issue, itemRef(issue, "comment", p.ID)
	case event.Type == "ask.answered":
		if issue == "" {
			return Origin{}, fmt.Errorf("the answer to %s is on a document's ask, which has no issue thread to answer on", p.ID)
		}
		if event.ID <= 0 {
			return Origin{}, fmt.Errorf("the Dispatch ask.answered of %s names no event id", env.EventID)
		}
		o.Kind, o.AskID, o.Identity, o.Text, o.MayAskNothing = KindAskReply, p.ID, dispatchEventIdentity(event.ID), decisionText(event), true
		o.Where, o.Ref = "an answer to "+askWhere(p.ID, issue, followed), itemRef(issue, "ask", p.ID)
	default:
		return Origin{}, fmt.Errorf("a Dispatch %s is no question", event.Type)
	}
	if event.Delivery != nil && o.Attempt < 1 {
		return Origin{}, fmt.Errorf("the Dispatch delivery of %s names no attempt", p.ID)
	}
	if grant := event.AnswerOrigin; grant != nil {
		switch {
		case o.Kind == KindMessage && grant.Route == listenerwire.AnswerMessageReply && grant.Origin == o.MessageID,
			o.Kind == KindMention && grant.Route == listenerwire.AnswerCommentReply && grant.Origin == o.CommentID && grant.Recipient == o.Target:
			o.AnswerOrigin = grant
		default:
			return Origin{}, fmt.Errorf("the Dispatch answer grant of %s names a different reply destination", env.EventID)
		}
	}
	return o, nil
}

func askWhere(ask, issue string, followed bool) string {
	if followed {
		return "ask " + ask + " on " + issue + ", which the agent follows but did not open"
	}
	return "the agent's ask " + ask + " on " + issue
}

var legionFooter = regexp.MustCompile(`<!--\s*legion:\s*(\{[^<>]*\})\s*-->`)

func carriesLoopMark(text string) bool {
	if strings.Contains(text, intake.AnswerMarker) || strings.Contains(text, escapedAnswerMarker) {
		return true
	}
	for _, match := range legionFooter.FindAllStringSubmatch(text, -1) {
		var footer map[string]json.RawMessage
		if json.Unmarshal([]byte(match[1]), &footer) == nil {
			if _, ok := footer["answer"]; ok {
				return true
			}
		}
	}
	return false
}
