package calls

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/search"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/catchup/topics"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyform"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	envoyLanes = "notifications.envoy."
	rawCI      = contracts.CITopicPrefix + ">"
	everyCI    = contracts.GithubTopicPrefix + "*.*." + contracts.GithubCIKind + ".>"
)

// Searcher looks through the log. *search.Searcher is one.
type Searcher interface {
	Page(ctx context.Context, conn *nats.Conn, log search.Log, q search.Question) (search.Page, search.Cleanup, error)
}

// LeftOut is why a message of the topic is not in a page.
type LeftOut string

const (
	// LeftWithheld is a message that the caller may not see now.
	LeftWithheld LeftOut = "withheld"
	// LeftForged is a message that copyrules.ReadStoredFrame refuses, whose stated source may not stand on the subject
	// under which it was first stored, or that stands on a topic of CI events and is no reference of that topic. No page
	// says so.
	LeftForged LeftOut = "forged"
	// LeftUnreadable is a message of which nobody can get a copy, for its text or for its subject. The caller may see it,
	// and Result.Unreadable has its place.
	LeftUnreadable LeftOut = "no_envelope"
)

// StoredPage is the answer to a request for stored messages. LeftOut counts the messages of the topic up to Reached
// that are not in it, and Texts has how long each read of a text took, also where the call has failed.
type StoredPage struct {
	Result  native.SessionReadPageResult
	LeftOut map[LeftOut]int
	Texts   []time.Duration
}

// ReadPage answers the call read for a page of a topic. It judges each message by the subject under which it is stored,
// and brings none of a lane that no follow reaches: those of another session, of a role, of Legion's daemons and of
// Envoy, but for the reports on GitHub's API, which are for nobody in particular. A session that the caller replaced is
// another one here, since its direct mail comes through the mailboxes alone. What an event says of that session stays in
// it only once a handover leads from there to the caller. Where a message has another first name, both names count, and
// one whose first name nobody can tell comes only to a session that may see every project. Each page also says what its
// topic could match and this call does not bring, in the words of the call list. A message that the caller may not see,
// or that is forged, takes no place in the request's limit.
//
// Where the topic names the CI events of a repository, each event comes in full, as in ReadOne. One whose text cannot be
// had comes as its reference, with CIEvent. The store of these events has 5 seconds for each answer, with the wait behind
// the other pages of c, and the page search.PageFor for all of its work. After the first question without an answer the
// page asks no more. For the texts that the store lacks it asks once more, a second later, if its time allows that. The
// page ends before an event that its time cuts off while it asks for the text, unless that is its first message. It also
// ends before the next event once a text brings all that it has read of them to mailrules.AnswerMaxBytes.
//
// The caller runs the Cleanup once its answer has gone out, also after an error. It is never nil.
func (c *Calls) ReadPage(ctx context.Context, conns stores.Conns, searcher Searcher, caller Caller, request native.SessionReadRequest) (StoredPage, search.Cleanup, error) {
	nothing := func(context.Context) {}
	if _, busy := c.searches.LoadOrStore(caller.Session, struct{}{}); busy {
		return StoredPage{}, nothing, &lists.TryAgain{Why: "another search of the session is under way", Err: ErrBusy}
	}
	defer c.searches.Delete(caller.Session)
	ends := c.settings.Clock.Now().Add(search.PageFor)
	store, err := stores.New(conns, c.settings.Places, stores.TopicRead, new(bus.LeaderAsks))
	if err != nil {
		return StoredPage{}, nothing, err
	}
	r := &readCall{Calls: c, caller: caller, request: request}
	viewer, err := c.viewer(ctx, conns, store, caller)
	if err != nil {
		return StoredPage{}, nothing, err
	}
	verdict := topics.Judge(caller.Session, caller.Scope, c.settings.MayFollow, []string{topics.EveryTopic}, viewer.Private, []string{request.Topic})[0]
	reason := reasonFor(verdict)
	switch {
	case verdict.Later:
		return StoredPage{}, nothing, &lists.TryAgain{Why: "the private projects are unread", Cause: lists.CausePrivateProjects}
	case reason != "":
		return StoredPage{Result: native.SessionReadPageResult{Status: native.SessionReadPageStatusRefused, Reason: reason, Instead: verdict.Instead}}, nothing, nil
	}
	question := search.Question{
		Topic: request.Topic, Limit: int(request.Limit), Bytes: mailrules.AnswerMaxBytes,
		Judge:     func(_ context.Context, subject string) search.Verdict { return r.judgeSubject(viewer, subject) },
		JudgeText: func(_ context.Context, m search.Message) (search.Verdict, string) { return r.judgeText(viewer, m) },
	}
	if request.After != nil {
		question.After = &search.Place{LogID: request.After.LogID, Seq: request.After.LogSeq}
	}
	if request.Since != 0 {
		question.Since = time.UnixMilli(int64(request.Since))
	}
	page, cleanup, err := searcher.Page(ctx, conns.Log, store, question)
	if err != nil {
		return StoredPage{Texts: page.Texts}, cleanup, r.notMoved(err)
	}
	if page.OtherLog {
		return StoredPage{Result: native.SessionReadPageResult{Status: native.SessionReadPageStatusOtherLog}}, cleanup, nil
	}
	page = r.readEvents(ctx, store.ReadCIEvent, ends, page)
	if viewer, err = c.viewer(ctx, conns, store, caller); err != nil {
		return StoredPage{Texts: page.Texts}, cleanup, err
	}
	answer, err := r.answer(viewer, page)
	answer.Texts = page.Texts
	return answer, cleanup, err
}

type readCall struct {
	*Calls
	caller  Caller
	request native.SessionReadRequest
	events  map[uint64]*ciEvent
	unread  bool
}

func (r *readCall) notMoved(err error) error {
	again := &lists.TryAgain{Why: "the search has not moved", Err: err}
	if r.unread && errors.Is(err, search.ErrNotMoved) {
		again.Cause = lists.CausePrivateProjects
	}
	return again
}

func (c *Calls) viewer(ctx context.Context, conns stores.Conns, store *stores.Store, caller Caller) (copies.Viewer, error) {
	known, err := c.settings.Keeper.Names(ctx, store, caller.Session)
	if err != nil {
		return copies.Viewer{}, err
	}
	reader := visible.ReaderOf(caller.Session, caller.Scope)
	for _, name := range known.Sessions {
		if name.Led {
			reader.Replaced = append(reader.Replaced, name.Session)
		}
	}
	return copies.Viewer{Reader: reader, Private: c.settings.Private.List(ctx, conns), MayFollow: c.settings.MayFollow}, nil
}

func reasonFor(verdict mailrules.TopicVerdict) string {
	if strings.HasPrefix(verdict.Topic, envoyLanes) && mailrules.ClosedLane(verdict.Topic) {
		return native.SessionTopicReasonPrivateLane
	}
	return verdict.Reason
}

func (r *readCall) judgeSubject(viewer copies.Viewer, subject string) search.Verdict {
	if !r.reaches(contracts.PublicForm(subject)) {
		return search.Closed
	}
	switch visible.JudgeSubject(viewer.Reader, viewer.Private, subject) {
	case visible.NotNow:
		r.unread = true
		return search.Unknown
	case visible.Withheld:
		return search.Closed
	}
	return search.Open
}

func (r *readCall) reaches(subject string) bool {
	switch {
	case forAnother(r.caller.Session, subject):
		return false
	case visible.Addressee(subject) != "":
		return true
	}
	covers := func(pattern string) bool { return contracts.FilterCovers(pattern, subject) }
	hiddenCI := covers(rawCI) || covers(everyCI) && !contracts.IsGithubCIKindSubject(r.request.Topic)
	return !mailrules.ClosedLane(subject) && !hiddenCI && slices.ContainsFunc(r.settings.MayFollow, covers)
}

func forAnother(session, subject string) bool {
	if to := native.ParseAgentInputSubject(subject); to.Class != native.AgentInputOutside {
		return to.Input.Session != session
	}
	to := visible.Addressee(subject)
	return to != "" && to != session || to == "" && contracts.UnderPerSessionFormPrefix(subject) ||
		strings.HasPrefix(subject, contracts.RoleTopicPrefix) || strings.HasPrefix(subject, envoyLanes) && mailrules.ClosedLane(subject) ||
		bus.ListenerOwnLaneOf(subject) != ""
}

type storedText struct {
	first string
	frame copyrules.StoredFrame
	shown []byte
	left  LeftOut
}

func (c *Calls) storedTextFor(viewer copies.Viewer, message search.Message) (got storedText, known bool) {
	first, _ := bus.FirstSubject(message.Subject, message.Header)
	if forAnother(viewer.Reader.Session, contracts.PublicForm(cmp.Or(first, message.Subject))) {
		return storedText{left: LeftWithheld}, true
	}
	frame, refusal := copyrules.ReadStoredFrame(message.Subject, message.Data)
	if refusal != "" || c.settings.SourceCheck && first != "" && copyrules.SourceRefusal(frame.Envelope().Source, first) != "" || c.contradictsItsTopic(message) {
		return storedText{left: LeftForged}, true
	}
	shown, sight := textFor(viewer, message.Subject, cmp.Or(first, native.FirstSubjectUnknown), message.Data)
	if sight == seesNothing {
		return storedText{left: LeftWithheld}, true
	}
	return storedText{first: first, frame: frame, shown: shown}, sight == seesText
}

func (r *readCall) judgeText(viewer copies.Viewer, message search.Message) (search.Verdict, string) {
	text, known := r.storedTextFor(viewer, message)
	switch {
	case !known:
		r.unread = true
		return search.Unknown, ""
	case text.left != "":
		return search.Closed, string(text.left)
	}
	return search.Open, ""
}

type storedMessage struct {
	seq    uint64
	copied native.SessionMailCopy
	left   LeftOut
}

func (c *Calls) storedMessageFor(viewer copies.Viewer, logID string, message search.Message) (got storedMessage, known bool) {
	text, known := c.storedTextFor(viewer, message)
	got.seq, got.left = message.Seq, text.left
	if !known || text.left != "" {
		return got, known
	}
	copied, err := copyFrom(viewer, copyform.Message{
		LogID: logID, Seq: message.Seq, StoredAt: message.StoredAt.UnixNano(), Header: message.Header, Frame: text.frame,
	}, text.first, text.shown)
	if err != nil {
		got.left = LeftUnreadable
		return got, true
	}
	got.copied = copied
	return got, true
}

type sight uint8

const (
	seesLater sight = iota
	seesNothing
	seesText
)

func textFor(viewer copies.Viewer, subject, first string, text []byte) (shown []byte, sees sight) {
	protected, _ := frameprojects.ProtectedProjects(text)
	judged := copies.Judge(viewer, copies.Entry{
		Session: viewer.Reader.Session,
		Header:  native.CopyHeader{Kind: native.SessionMailCopyKindMessage, FirstSubject: first},
		Body:    &native.CopyBody{OriginSubject: subject, ProtectedProjects: protected, Body: string(text)},
	})
	switch judged.Disposition {
	case "":
		return nil, seesLater
	case "copy":
		return []byte(judged.Copy.Body), seesText
	}
	return nil, seesNothing
}

func copyFrom(viewer copies.Viewer, message copyform.Message, first string, text []byte) (native.SessionMailCopy, error) {
	form, err := copyform.Read(message, first)
	if err != nil {
		return native.SessionMailCopy{}, err
	}
	made, err := form.Cut(text, nil)
	if err != nil {
		return native.SessionMailCopy{}, err
	}
	return native.SessionMailCopy{
		LogSeq: message.Seq, Kind: made.Kind, MessageID: form.ID(), FirstAt: made.Body.FirstAt, PublicationDigest: made.Body.PublicationDigest,
		Publisher: made.Body.Publisher, MentionDedupeKeys: viewer.OwnMentionKeys(made.Body.MentionDedupeKeys), OriginSubject: made.Body.OriginSubject,
		OriginProject: made.Body.OriginProject, Body: made.Body.Body,
	}, nil
}

func (r *readCall) answer(viewer copies.Viewer, page search.Page) (StoredPage, error) {
	messages := make([]storedMessage, 0, len(page.Messages))
	for _, message := range page.Messages {
		got, known := r.storedMessageFor(viewer, page.LogID, message)
		if known {
			got, known = r.withEvent(viewer, page.LogID, message, got)
		}
		if !known {
			r.unread = true
			page = page.Before(message.Seq)
			break
		}
		messages = append(messages, got)
	}
	var leaves []string
	for _, gap := range leavesOut(r.caller.Session, r.caller.Scope, page.Stored, []string{r.request.Topic}) {
		leaves = append(leaves, gap.What...)
	}
	answer, size := storedPage(page, messages, leaves), 0
	for {
		var err error
		if size, err = native.SessionReadPageSize(r.request.RequestID, answer.Result); err != nil {
			return StoredPage{}, &lists.TryAgain{Why: "the page is wrong", Err: err}
		}
		if size <= mailrules.AnswerMaxBytes || len(answer.Result.Messages) == 0 {
			break
		}
		page = page.Before(answer.Result.Messages[len(answer.Result.Messages)-1].LogSeq)
		answer = storedPage(page, messages, leaves)
	}
	if page.More && page.Reached <= r.begin(page) {
		return StoredPage{}, r.notMoved(search.ErrNotMoved)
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

func storedPage(page search.Page, messages []storedMessage, leaves []string) StoredPage {
	answer := StoredPage{
		Result:  native.SessionReadPageResult{Status: native.SessionReadPageStatusPage, LogID: page.LogID, Reached: page.Reached, More: page.More, LeavesOut: leaves},
		LeftOut: map[LeftOut]int{},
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
	for _, hidden := range page.Hidden {
		answer.LeftOut[LeftOut(hidden.Why)]++
	}
	for _, message := range messages {
		if message.seq > page.Reached {
			break
		}
		if message.left == "" {
			answer.Result.Messages = append(answer.Result.Messages, message.copied)
			continue
		}
		answer.LeftOut[message.left]++
		if message.left == LeftUnreadable {
			answer.Result.Unreadable = append(answer.Result.Unreadable, native.SessionLogRange{From: message.seq, To: message.seq})
		}
	}
	slices.SortFunc(answer.Result.Unreadable, func(a, b native.SessionLogRange) int { return cmp.Compare(a.From, b.From) })
	return answer
}
