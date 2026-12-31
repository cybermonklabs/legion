package calls

import (
	"context"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/search"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/catchup/topics"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyform"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const envoyLanes = "notifications.envoy."

// Searcher looks through the log. *search.Searcher is one.
type Searcher interface {
	Page(ctx context.Context, q search.Question) (search.Page, search.Cleanup, error)
}

// LeftOut is why a message of the topic is not in a page.
type LeftOut string

const (
	// LeftWithheld is a message that the caller may not see now.
	LeftWithheld LeftOut = "withheld"
	// LeftForged is a message whose stated source may not stand on the subject under which it was first stored.
	LeftForged LeftOut = "forged"
	// LeftUnreadable is a message whose text is no envelope, so that nobody gets a copy of it.
	LeftUnreadable LeftOut = "no_envelope"
)

// StoredPage is the answer to a request for stored messages. LeftOut counts the messages of the topic up to Reached
// that are not in it, and Texts has how long each read of a text took.
type StoredPage struct {
	Result  native.SessionReadPageResult
	LeftOut map[LeftOut]int
	Texts   []time.Duration
}

// ReadPage answers the call read for a page of a topic. It judges each message by the subject under which it is stored,
// and brings none of a lane that no follow reaches: those of another session, of a role and of Envoy. A session that the
// caller replaced is another one here, since its direct mail comes through the mailboxes alone. Where a message has
// another first name, both names count. Each page also says what its topic could match and this call does not bring, in the
// words of the call list.
//
// The caller runs the Cleanup once its answer has gone out, also after an error. It is never nil.
func (c *Calls) ReadPage(ctx context.Context, conn *nats.Conn, searcher Searcher, caller Caller, request native.SessionReadRequest) (StoredPage, search.Cleanup, error) {
	nothing := func(context.Context) {}
	if !c.beginSearch(caller.Session) {
		return StoredPage{}, nothing, &lists.TryAgain{Why: "another search of the session is under way"}
	}
	defer c.endSearch(caller.Session)
	store, err := stores.New(conn, c.settings.Places, stores.TopicRead)
	if err != nil {
		return StoredPage{}, nothing, err
	}
	r := &readCall{Calls: c, store: store, conn: conn, caller: caller, request: request}
	viewer := r.viewer(ctx)
	verdict := topics.Judge(caller.Session, caller.Scope, c.settings.MayFollow, viewer.Private, []string{request.Topic})[0]
	if strings.HasPrefix(request.Topic, envoyLanes) {
		verdict.Reason = native.SessionTopicReasonPrivateLane
	}
	switch {
	case verdict.Later:
		return StoredPage{}, nothing, &lists.TryAgain{Why: "the private projects are unread"}
	case verdict.Reason != "":
		return StoredPage{Result: native.SessionReadPageResult{Status: native.SessionReadPageStatusRefused, Reason: verdict.Reason, Instead: verdict.Instead}}, nothing, nil
	}
	question := search.Question{
		Topic: request.Topic, Limit: int(request.Limit), Bytes: answerMaxBytes,
		Judge: func(_ context.Context, subject string) search.Verdict { return r.judgeSubject(viewer, subject) },
	}
	if request.After != nil {
		question.After = &search.Place{LogID: request.After.LogID, Seq: request.After.LogSeq}
	}
	if request.Since != 0 {
		question.Since = time.UnixMilli(int64(request.Since))
	}
	page, cleanup, err := searcher.Page(ctx, question)
	if err != nil {
		return StoredPage{}, cleanup, &lists.TryAgain{Why: "the search has not moved", Err: err}
	}
	if page.OtherLog {
		return StoredPage{Result: native.SessionReadPageResult{Status: native.SessionReadPageStatusOtherLog}}, cleanup, nil
	}
	answer, err := r.answer(r.viewer(ctx), page)
	return answer, cleanup, err
}

func (c *Calls) beginSearch(session string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.searching[session] {
		return false
	}
	c.searching[session] = true
	return true
}

func (c *Calls) endSearch(session string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.searching, session)
}

type readCall struct {
	*Calls
	store   *stores.Store
	conn    *nats.Conn
	caller  Caller
	request native.SessionReadRequest
}

func (r *readCall) viewer(ctx context.Context) copies.Viewer {
	private, channels := r.settings.Private.Look(ctx, r.conn, r.store)
	reader := visible.ReaderOf(r.caller.Session, r.caller.Scope, visible.LimitedMember)
	return copies.Viewer{Reader: reader, Private: private, Channels: channels, MayFollow: r.settings.MayFollow}
}

func (r *readCall) judgeSubject(viewer copies.Viewer, subject string) search.Verdict {
	if !r.reaches(contracts.PublicForm(subject)) {
		return search.Closed
	}
	switch visible.JudgeSubject(viewer.Reader, viewer.Private, subject) {
	case visible.NotNow:
		return search.Unknown
	case visible.Withheld, visible.AnotherSession:
		return search.Closed
	}
	return search.Open
}

func (r *readCall) reaches(subject string) bool {
	if forAnother(r.caller.Session, subject) {
		return false
	}
	if visible.Addressee(subject) != "" {
		return true
	}
	anyRights := mailrules.TopicFacts{Session: r.caller.Session, Allowed: r.settings.MayFollow, Member: "full", ProjectAccess: "open"}
	return mailrules.JudgeTopic(subject, anyRights).Reason == ""
}

func forAnother(session, subject string) bool {
	if to := native.ParseAgentInputSubject(subject); to.Class != native.AgentInputOutside {
		return to.Input.Session != session
	}
	to := visible.Addressee(subject)
	return to != "" && to != session || to == "" && contracts.UnderPerSessionFormPrefix(subject) ||
		strings.HasPrefix(subject, contracts.RoleTopicPrefix) || strings.HasPrefix(subject, envoyLanes) || bus.ListenerOwnLaneOf(subject) != ""
}

type storedMessage struct {
	seq    uint64
	copied native.SessionMailCopy
	left   LeftOut
}

func storedMessageFor(viewer copies.Viewer, logID string, message search.Message) (got storedMessage, known bool) {
	got.seq = message.Seq
	first := bus.KeepOf(message.Subject, message.Header).Origin
	if forAnother(viewer.Reader.Session, contracts.PublicForm(first)) {
		got.left = LeftWithheld
		return got, true
	}
	form, err := copyform.Read(copyform.Message{
		LogID: logID, Seq: message.Seq, StoredAt: message.StoredAt.UnixNano(), Subject: message.Subject, Header: message.Header, Data: message.Data,
	}, first)
	if err != nil {
		got.left = LeftUnreadable
		return got, true
	}
	if copyrules.SourceRefusal(form.Source(), contracts.PublicForm(first)) != "" {
		got.left = LeftForged
		return got, true
	}
	verdict := viewer.Sees(copies.Entry{
		Header: native.CopyHeader{Kind: native.CopyKindMessage}, Body: &native.CopyBody{OriginSubject: message.Subject, Body: string(message.Data)},
	}, first)
	var made copyform.Copy
	switch verdict.Answer {
	case visible.NotNow:
		return got, false
	case visible.Whole:
		made, err = form.Whole()
	case visible.Cut:
		made, err = form.Cut(verdict.Data)
	default:
		got.left = LeftWithheld
		return got, true
	}
	if err != nil {
		got.left = LeftUnreadable
		return got, true
	}
	got.copied = native.SessionMailCopy{
		LogSeq: message.Seq, Kind: made.Kind, MessageID: form.ID(), FirstAt: made.Body.FirstAt, PublicationDigest: made.Body.PublicationDigest,
		Publisher: made.Body.Publisher, MentionDedupeKeys: made.Body.MentionDedupeKeys, OriginSubject: made.Body.OriginSubject,
		OriginProject: made.Body.OriginProject, Body: made.Body.Body,
	}
	return got, true
}

func (r *readCall) answer(viewer copies.Viewer, page search.Page) (StoredPage, error) {
	messages := make([]storedMessage, 0, len(page.Messages))
	for _, message := range page.Messages {
		got, known := storedMessageFor(viewer, page.LogID, message)
		if !known {
			page = page.Before(message.Seq)
			break
		}
		messages = append(messages, got)
	}
	leaves := r.leavesOut()
	answer, size := storedPage(page, messages, leaves), 0
	for {
		var err error
		if size, err = native.SessionReadPageSize(r.request.RequestID, answer.Result); err != nil {
			return StoredPage{}, &lists.TryAgain{Why: "the page is wrong", Err: err}
		}
		if size <= answerMaxBytes || len(answer.Result.Messages) == 0 {
			break
		}
		page = page.Before(answer.Result.Messages[len(answer.Result.Messages)-1].LogSeq)
		answer = storedPage(page, messages, leaves)
	}
	if page.More && page.Reached <= r.begin(page) {
		return StoredPage{}, &lists.TryAgain{Why: "the search has not moved", Err: search.ErrNotMoved}
	}
	return answer, nil
}

func (r *readCall) begin(page search.Page) uint64 {
	switch {
	case page.Expired != nil:
		return page.Expired.To
	case r.request.After != nil:
		return r.request.After.LogSeq
	}
	return 0
}

func (r *readCall) leavesOut() (words []string) {
	for _, gap := range leavesOut(r.caller.Session, r.caller.Scope, listentry.List{Topics: []string{r.request.Topic}}) {
		words = gap.What
	}
	return words
}

func storedPage(page search.Page, messages []storedMessage, leaves []string) StoredPage {
	answer := StoredPage{
		Result:  native.SessionReadPageResult{Status: native.SessionReadPageStatusPage, LogID: page.LogID, Reached: page.Reached, More: page.More, LeavesOut: leaves},
		LeftOut: map[LeftOut]int{},
		Texts:   page.Texts,
	}
	if page.Expired != nil {
		answer.Result.Expired = &native.SessionLogRange{From: page.Expired.From, To: page.Expired.To}
	}
	for _, missing := range page.Unreadable {
		answer.Result.Unreadable = append(answer.Result.Unreadable, native.SessionLogRange{From: missing.From, To: missing.To})
	}
	if len(page.Withheld) != 0 {
		answer.LeftOut[LeftWithheld] = len(page.Withheld)
	}
	for _, message := range messages {
		switch {
		case message.seq > page.Reached:
			return answer
		case message.left != "":
			answer.LeftOut[message.left]++
		default:
			answer.Result.Messages = append(answer.Result.Messages, message.copied)
		}
	}
	return answer
}
