package beside

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/id"
	causes "github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/listenerwire"
)

type asked struct {
	Topics        []string       `json:"topics,omitempty"`
	Leaving       []string       `json:"leaving,omitempty"`
	Role          string         `json:"role,omitempty"`
	Refused       []TopicRefusal `json:"refused,omitempty"`
	Session       string         `json:"session,omitempty"`
	Conversations []string       `json:"conversations,omitempty"`
	Lost          string         `json:"lost,omitempty"`
	CutOff        string         `json:"cut_off,omitempty"`
	News          []news         `json:"news,omitempty"`
	Instance      string         `json:"instance,omitempty"`

	Mail   map[string]ownMail `json:"mail,omitempty"`
	Unread bool               `json:"unread,omitempty"`
}

type TopicRefusal struct {
	Topic  string `json:"topic"`
	Reason string `json:"reason"`
}

type news struct {
	ID    string `json:"id"`
	Text  string `json:"text"`
	Wakes bool   `json:"wakes,omitempty"`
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

func (l *link) begin() {
	var err error
	if l.asked, err = readAsked(l.askedFile()); err != nil {
		l.Log.Error("what the agent asked of Envoy earlier cannot be read", "error", err)
		l.asked.Unread = l.NativeLogin != nil
	}
	l.isNew = err == nil && !slices.Contains(l.asked.Conversations, l.session)
	if l.asked.Instance == "" {
		l.asked.Instance = id.New()
	}
	if last := len(l.asked.Conversations) - 1; last >= 0 && l.asked.Conversations[last] != l.session {
		l.asked.forgetPath()
	}
	l.asked.Conversations = append(without(l.asked.Conversations, []string{l.session}), l.session)
	if err := l.store(l.asked); err != nil {
		l.Log.Error("the next start of this program does not know this one, which can cost the agent its role and messages", "error", err)
	}
}

func (l *link) store(a asked) error {
	file := l.askedFile()
	if l.NativeLogin == nil || file == "" {
		return a.save(file)
	}
	raw, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return writeDurably(file, raw)
}

func (s Settings) askedFile() string {
	switch {
	case s.StateDir == "":
		return ""
	case s.Harness != nil:
		return filepath.Join(s.StateDir, "envoy-asked-"+s.Harness.Session+".json")
	}
	return filepath.Join(s.StateDir, "envoy-asked.json")
}

func (a asked) ending() []string { return without(forms(a.Leaving), forms(a.Topics)) }

func (l *link) wants() asked {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.asked
}

func (l *link) change(edit func(*asked)) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	next := l.asked
	next.Topics, next.Leaving, next.Refused, next.News = slices.Clone(next.Topics), slices.Clone(next.Leaving), slices.Clone(next.Refused), slices.Clone(next.News)
	next.Conversations, next.Mail = slices.Clone(next.Conversations), maps.Clone(next.Mail)
	edit(&next)
	if err := l.store(next); err != nil {
		return err
	}
	l.asked = next
	return nil
}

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
	l.mu.Lock()
	if l.saying[one.ID] {
		l.mu.Unlock()
		return
	}
	if l.saying == nil {
		l.saying = map[string]bool{}
	}
	l.saying[one.ID] = true
	l.mu.Unlock()
	l.put(Message{ID: one.ID, Blocks: textBlocks(one.Text), Quiet: !one.Wakes}, func(refused string) {
		l.said(one.ID)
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

func (l *link) said(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.saying, id)
}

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

func (l *link) leave(ctx context.Context) error {
	was := l.wants()
	if len(was.Leaving) == 0 {
		return nil
	}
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

func (l *link) unfollowed(topics []string) {
	if n := l.native.Load(); n != nil {
		n.unfollowed(topics)
		return
	}
	err := l.change(func(a *asked) {
		a.Topics = slices.DeleteFunc(a.Topics, func(topic string) bool { return listedAs(topic, topics) })
		a.Leaving = append(a.Leaving, topics...)
	})
	if err != nil {
		l.Log.Error("a removed subscription is not on the disk", "topics", topics, "error", err)
	}
	l.again()
}

const (
	elsewhereHolds = 15 * time.Minute
	pathNews       = "envoy-path:"
	lostNews       = pathNews + "lost:"
	endedNews      = pathNews + "ended:"
)

var pathRefusals = []string{causes.PathTooOld.String(), causes.PathElsewhere.String(), causes.PathEnded.String()}

func pathRefusal(why error) (said listenerwire.DeliveryRefusal, is bool) {
	var refused *refusal
	if !errors.As(why, &refused) || json.Unmarshal([]byte(refused.body), &said) != nil {
		return said, false
	}
	return said, slices.Contains(pathRefusals, said.Reason)
}

func (l *link) cutOff(why error) bool {
	said, is := pathRefusal(why)
	if !is {
		return false
	}
	ended := said.Reason == causes.PathEnded.String()
	final := said.Reason != causes.PathElsewhere.String()
	if l.elsewhere.IsZero() {
		l.elsewhere = time.Now()
	}
	own := l.wants()
	worse := ended && own.CutOff != "" && !strings.HasPrefix(own.CutOff, endedNews)
	switch {
	case l.early.Load() || own.CutOff == "" && !final && time.Since(l.elsewhere) < elsewhereHolds:
		return false
	case own.CutOff != "" && !worse:
		for _, one := range own.News {
			if one.ID == own.CutOff {
				l.say(one)
			}
		}
		return true
	}
	if worse && !l.forget(own.CutOff) {
		return false
	}
	if worse {
		l.said(own.CutOff)
	}
	if ended {
		l.Log.Warn("the agent gets no messages: the path of its mail has ended", "error", why)
		return l.tellPath("No message from Envoy comes into this conversation any more, also none for this session's role. Envoy says: \""+said.Error+"\".", endedNews)
	}
	l.Log.Warn("the agent gets no messages: its mail is on a path that this program does not read", "error", why)
	return l.tellPath("No message from Envoy comes into this conversation now, also none for this session's role. "+
		"The session's mail moved to another path, or is moving, and the program beside this agent cannot read it there. Envoy says: \""+said.Error+"\". "+
		"This conversation hears when its messages come again.", lostNews)
}

func (l *link) served() {
	l.elsewhere = time.Time{}
	l.reached()
}

func (l *link) reached() {
	if cutOff := l.wants().CutOff; cutOff != "" && l.forget(cutOff) {
		l.said(cutOff)
		l.tellPath("Messages from Envoy come into this conversation again. For a time none came, because Envoy refused this session.", pathNews)
	}
}

func (l *link) tellPath(text, kind string) bool {
	cutOff := kind != pathNews
	one := news{ID: kind + id.New(), Text: text, Wakes: cutOff}
	err := l.change(func(a *asked) {
		a.forgetPath()
		a.News = append(a.News, one)
		if cutOff {
			a.CutOff = one.ID
		}
	})
	if err != nil {
		l.Log.Error("the agent does not hear of the path of its mail", "error", err)
		return false
	}
	l.say(one)
	return true
}

func (a *asked) forgetPath() {
	a.News = slices.DeleteFunc(a.News, func(each news) bool { return strings.HasPrefix(each.ID, pathNews) })
	a.CutOff = ""
}

func (l *link) roleOf(a asked) string { return cmp.Or(l.Role, a.Role) }

const replacedHolds = 6 * time.Minute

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
	for err == nil {
		previous := l.before(l.wants(), holder.Holder)
		if previous == "" && holder.Holder == l.session && holder.ClientInstanceID == own.Instance {
			break
		}
		if l.wanting.IsZero() {
			l.wanting = time.Now()
		}
		fresh := l.Role != "" && previous == "" && own.Session != l.session && own.Lost == ""
		_, err = l.claim(ctx, listenerwire.RoleSetRequest{Role: role, ClientInstanceID: own.Instance, Soft: !fresh, PreviousSessionID: previous})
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
	early := (own.Session != l.session || had) && time.Since(l.wanting) < replacedHolds
	return l.withoutRole(role, own, lost.Text, early, err)
}

func (l *link) withoutRole(role string, own asked, why string, early bool, err error) error {
	news := "This session does not have the role " + role + " now, and the role's mail does not come here: " + why + "."
	switch {
	case l.Role == "":
		return l.lose(func(a *asked) { a.Role = "" }, news)
	case own.Lost != "":
		return nil
	case early:
		return err
	}
	return l.lose(func(a *asked) { a.Lost = a.News[len(a.News)-1].ID }, news+" It comes back when nobody else has it.")
}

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

func (l *link) withhold(lost string) (back bool, done func()) {
	back = lost != "" && l.takeBack(lost)
	if back {
		l.said(lost)
	}
	return back, func() {
		still := l.wants()
		for _, one := range still.News {
			if back && one.ID == still.Lost {
				l.say(one)
			}
		}
	}
}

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

func (l *link) holder(ctx context.Context, role string) (listenerwire.RoleHolder, error) {
	var holder listenerwire.RoleHolder
	err := l.call(ctx, http.MethodGet, l.ListenerURL+"/v1/roles/"+url.PathEscape(role), nil, &holder)
	var refused *refusal
	if errors.As(err, &refused) && refused.status == http.StatusNotFound {
		return listenerwire.RoleHolder{}, nil
	}
	return holder, err
}

func (l *link) giveBack(ctx context.Context) error {
	if n := l.native.Load(); n != nil {
		n.goes()
	}
	l.changing.Lock()
	if n := l.native.Load(); n != nil {
		return n.giveBack()
	}
	flushed, stop := context.WithTimeout(ctx, callTimeout)
	defer stop()
	if err := l.conn().FlushWithContext(flushed); err != nil {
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
