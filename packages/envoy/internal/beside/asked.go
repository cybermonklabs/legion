package beside

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
)

// asked is what the agent asked of Envoy. It is on the disk, so a change holds when the program starts
// again and in a new conversation of the agent.
type asked struct {
	Topics []string `json:"topics,omitempty"`
	// Leaving are topics that the listener has not removed yet.
	Leaving []string `json:"leaving,omitempty"`
	// Role is the one that the agent took. The one from Legion comes with each start of the program.
	Role    string         `json:"role,omitempty"`
	Refused []TopicRefusal `json:"refused,omitempty"`
	// Session is the conversation that the role was claimed for.
	Session string `json:"session,omitempty"`
	// Conversations are the agent's own: the present one, and each earlier one until a claim that named it was
	// answered well.
	Conversations []string `json:"conversations,omitempty"`
	// Lost is the ID of the news that another agent has the role from Legion. Empty: this one has it, or
	// was not told otherwise.
	Lost string `json:"lost,omitempty"`
	// News waits for the conversation to have it.
	News []news `json:"news,omitempty"`
	// Instance names this program to the listener, which gives a role to no second one while the claim of
	// the first is fresh. So it stays the same when the program starts again.
	Instance string `json:"instance,omitempty"`
}

type TopicRefusal struct {
	Topic  string `json:"topic"`
	Reason string `json:"reason"`
}

// news is what the agent must hear of its registration.
type news struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

func readAsked(file string) (asked, error) {
	var a asked
	raw, err := os.ReadFile(file)
	if file == "" || errors.Is(err, os.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	return a, json.Unmarshal(raw, &a)
}

func (a asked) save(file string) error {
	if file == "" {
		return nil
	}
	raw, err := json.Marshal(a)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(file+".new", raw, 0o600); err != nil {
		return err
	}
	return os.Rename(file+".new", file)
}

// begin reads what the agent asked of Envoy earlier, and notes its present conversation. That is before the
// conversation can get a message, so a later one knows it however early this program ends.
func (l *link) begin() {
	var err error
	if l.asked, err = readAsked(l.askedFile()); err != nil {
		l.Log.Error("what the agent asked of Envoy earlier cannot be read", "error", err)
	}
	if l.asked.Instance == "" {
		l.asked.Instance = id.New()
	}
	l.asked.Conversations = append(without(l.asked.Conversations, []string{l.session}), l.session)
	if err := l.asked.save(l.askedFile()); err != nil {
		l.Log.Error("the next start of this program does not know this one, which can cost the agent its role and messages", "error", err)
	}
}

func (s Settings) askedFile() string {
	if s.StateDir == "" {
		return ""
	}
	return filepath.Join(s.StateDir, "envoy-asked.json")
}

// ending is what the listener must take off: what the agent left, without what else it follows.
func (a asked) ending() []string { return without(forms(a.Leaving), forms(a.Topics)) }

func (l *link) wants() asked {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.asked
}

// change saves what the agent asks, before the listener hears of it.
func (l *link) change(edit func(*asked)) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	next := l.asked
	next.Topics, next.Leaving, next.Refused, next.News = slices.Clone(next.Topics), slices.Clone(next.Leaving), slices.Clone(next.Refused), slices.Clone(next.News)
	next.Conversations = slices.Clone(next.Conversations)
	edit(&next)
	if err := next.save(l.askedFile()); err != nil {
		return err
	}
	l.asked = next
	return nil
}

// lose changes what the agent asked, and says once in the conversation why, without a turn for it. An
// empty text says nothing. Both are one write, so no end of the program can lose the news alone. edit finds the
// news as the last of a.News.
func (l *link) lose(edit func(*asked), text string) error {
	if text == "" {
		return l.change(edit)
	}
	one := news{ID: "envoy-news:" + id.New(), Text: text}
	if err := l.change(func(a *asked) { a.News = append(a.News, one); edit(a) }); err != nil {
		return err
	}
	l.say(one)
	return nil
}

func (l *link) say(one news) {
	l.put(Message{ID: one.ID, Blocks: textBlocks(one.Text), Quiet: true}, func(refused string) {
		if refused != "" {
			return
		}
		if err := l.change(func(a *asked) {
			a.News = slices.DeleteFunc(a.News, func(each news) bool { return each.ID == one.ID })
		}); err != nil {
			l.Log.Error("the agent's news stay on the disk", "error", err)
		}
	})
}

// forms are the topics that the listener stores for one: "a.b.>" does not match "a.b" itself.
func forms(topics []string) []string {
	out := []string{}
	for _, topic := range topics {
		if base, tail := strings.CutSuffix(topic, ".>"); tail && !strings.ContainsAny(base, "*>") && !slices.Contains(out, base) {
			out = append(out, base)
		}
		if !slices.Contains(out, topic) {
			out = append(out, topic)
		}
	}
	return out
}

func listedAs(topic string, listed []string) bool {
	return slices.ContainsFunc(forms([]string{topic}), func(form string) bool { return slices.Contains(listed, form) })
}

// refusedTopics takes the topics that the listener refuses for this agent out of what it follows, so
// that all others stay. The agent hears of those that it did not name in this request.
func (l *link) refusedTopics(why error, asking []string) bool {
	var refused *refusal
	var said listenerwire.EdgeRefusal
	if !errors.As(why, &refused) || refused.status != http.StatusForbidden || json.Unmarshal([]byte(refused.body), &said) != nil {
		return false
	}
	var gone []string
	for _, topic := range l.wants().Topics {
		if listedAs(topic, said.Refused) {
			gone = append(gone, topic)
		}
	}
	if len(gone) == 0 {
		return false
	}
	text := ""
	if later := without(gone, asking); len(later) > 0 {
		text = "Envoy refused these topics for this session, which no longer follows them: " + strings.Join(later, ", ") +
			" (" + said.Reason + "). Every other topic stays."
	}
	err := l.lose(func(a *asked) {
		a.Topics = without(a.Topics, gone)
		for _, topic := range gone {
			a.Refused = append(a.Refused, TopicRefusal{topic, said.Reason})
		}
	}, text)
	if err != nil {
		l.Log.Error("a refusal of topics is not on the disk", "error", err)
	}
	return err == nil
}

// leave takes the topics off that the agent or a person ended.
func (l *link) leave(ctx context.Context) error {
	was := l.wants()
	if len(was.Leaving) == 0 {
		return nil
	}
	// To the listener no topics are all topics.
	ending := was.ending()
	if len(ending) == 0 {
		return l.change(func(a *asked) { a.Leaving = without(a.Leaving, was.Leaving) })
	}
	var answer listenerwire.UnsubscribeResponse
	if err := l.call(ctx, http.MethodPost, l.ListenerURL+"/v1/interests/unsubscribe", listenerwire.UnsubscribeRequest{
		SessionID: l.session, Topics: ending, ClientInstanceID: was.Instance,
	}, &answer); err != nil {
		return err
	}
	return l.change(func(a *asked) { a.Leaving = without(a.Leaving, was.Leaving) })
}

// unfollowed ends subscriptions that a person took from the agent in Dispatch.
func (l *link) unfollowed(topics []string) {
	err := l.change(func(a *asked) {
		a.Topics = slices.DeleteFunc(a.Topics, func(topic string) bool { return listedAs(topic, topics) })
		a.Leaving = append(a.Leaving, topics...)
	})
	if err != nil {
		l.Log.Error("a removed subscription is not on the disk", "topics", topics, "error", err)
	}
	l.again()
}

// roleOf is the role that Legion gave the session, or else the one that the agent took.
func (l *link) roleOf(a asked) string { return cmp.Or(l.Role, a.Role) }

// replacedHolds is longer than the listener leaves a role with a session or a process that is gone. Until then
// the one that this one replaced can have the role, and the agent has lost nothing.
const replacedHolds = 6 * time.Minute

// keepRole claims the session's role, and claims it again where the listener lost it, as it does an hour after
// it last heard of the session. Another agent that has the role keeps it, and this one hears of that once. The
// role from Legion stays this session's all the same: the next pass asks for it again. When it comes back, an agent
// that read of the loss reads that too, and one that did not reads of neither.
func (l *link) keepRole(ctx context.Context, own asked) error {
	role := l.roleOf(own)
	if role == "" || l.Role != "" && l.early.Load() {
		return nil
	}
	back, done := l.withhold(own.Lost)
	defer done()
	holder, err := l.holder(ctx, role)
	if err != nil {
		return err
	}
	had := holder.Holder == l.session
	// One claim for each earlier conversation, and at least one where this one does not have the role.
	for err == nil {
		previous := l.before(l.wants(), holder.Holder)
		if previous == "" && holder.Holder == l.session && holder.ClientInstanceID == own.Instance {
			break
		}
		if l.wanting.IsZero() {
			l.wanting = time.Now()
		}
		_, err = l.claim(ctx, listenerwire.RoleSetRequest{Role: role, ClientInstanceID: own.Instance, Soft: true, PreviousSessionID: previous})
		if err == nil && previous != "" {
			err = l.change(func(a *asked) { a.Conversations = without(a.Conversations, []string{previous}) })
		}
		holder.Holder, holder.ClientInstanceID = l.session, own.Instance
	}
	if err == nil {
		l.wanting = time.Time{}
	}
	var lost *fault
	switch {
	case err == nil && own.Session == l.session && own.Lost == "":
		return nil
	case err == nil:
		return l.has(role, own.Lost, back, func(*asked) {})
	case !errors.As(err, &lost) || lost.Code != "role_held" && lost.Code != "refused":
		return err
	}
	news := "This session does not have the role " + role + " now, and the role's mail does not come here: " + lost.Text + "."
	switch {
	case l.Role == "":
		return l.lose(func(a *asked) { a.Role = "" }, news)
	case own.Lost != "":
		return nil
	case (own.Session != l.session || had) && time.Since(l.wanting) < replacedHolds:
		return err
	}
	return l.lose(func(a *asked) { a.Lost = a.News[len(a.News)-1].ID }, news+" It comes back when nobody else has it.")
}

// before is the earlier conversation that the next claim names, or empty. The listener hands its messages over to
// the one that names it, also when it no longer has the role or a registration. A claim names one, and while the
// holder of the role counts as alive, the listener gives the role only to a claim that names that holder. So the
// holder comes first. One that is not the agent's own conversation is never named.
func (l *link) before(own asked, holder string) string {
	earlier := without(own.Conversations, []string{l.session})
	switch {
	case len(earlier) == 0:
		return ""
	case slices.Contains(earlier, holder):
		return holder
	}
	return earlier[len(earlier)-1]
}

// withhold takes the news that the role is lost back while this asks for the role: the role's mail comes with the
// role, and the agent must not read then that it has none. When the role is still lost after that, done says the
// news again.
func (l *link) withhold(lost string) (back bool, done func()) {
	back = lost != "" && l.takeBack(lost)
	return back, func() {
		still := l.wants()
		for _, one := range still.News {
			if back && one.ID == still.Lost {
				l.say(one)
			}
		}
	}
}

// has saves that the session has its role. back: the news lost was taken back, and the agent never reads it. Else
// the agent reads after it that the role is here again.
func (l *link) has(role, lost string, back bool, edit func(*asked)) error {
	text := ""
	if lost != "" && !back {
		text = "This session has the role " + role + " again, and the role's mail comes here."
	}
	return l.lose(func(a *asked) {
		a.Session, a.Lost = l.session, ""
		if back {
			a.News = slices.DeleteFunc(a.News, func(each news) bool { return each.ID == lost })
		}
		edit(a)
	}, text)
}

// holder is empty for a role that nobody has.
func (l *link) holder(ctx context.Context, role string) (listenerwire.RoleHolder, error) {
	var holder listenerwire.RoleHolder
	err := l.call(ctx, http.MethodGet, l.ListenerURL+"/v1/roles/"+url.PathEscape(role), nil, &holder)
	var refused *refusal
	if errors.As(err, &refused) && refused.status == http.StatusNotFound {
		return listenerwire.RoleHolder{}, nil
	}
	return holder, err
}

// giveBack ends the session's registration. Once each listener has seen that, another session that asks for the
// role gets it, and a message to the session or to the role wakes the agent. A listener that has not seen it
// stores the message, and the wake comes when nobody has taken it.
func (l *link) giveBack(ctx context.Context) error {
	// Held to the end of the program, so nothing registers the session again.
	l.changing.Lock()
	// The listener notes where the session is in its messages when the registration ends.
	flushed, stop := context.WithTimeout(ctx, callTimeout)
	defer stop()
	if err := l.hub.FlushWithContext(flushed); err != nil {
		return err
	}
	var answer listenerwire.DeleteSessionResponse
	if err := l.call(ctx, http.MethodDelete, l.ListenerURL+"/v1/sessions/"+url.PathEscape(l.session)+"?client_instance_id="+url.QueryEscape(l.wants().Instance), nil, &answer); err != nil {
		return err
	}
	if answer.Deleted == nil || !*answer.Deleted {
		return errors.New("the session is still registered: " + answer.Reason)
	}
	return nil
}
