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

type asked struct {
	Topics        []string       `json:"topics,omitempty"`
	Leaving       []string       `json:"leaving,omitempty"`
	Role          string         `json:"role,omitempty"`
	Refused       []TopicRefusal `json:"refused,omitempty"`
	Session       string         `json:"session,omitempty"`
	Conversations []string       `json:"conversations,omitempty"`
	Lost          string         `json:"lost,omitempty"`
	News          []news         `json:"news,omitempty"`
	Instance      string         `json:"instance,omitempty"`
}

type TopicRefusal struct {
	Topic  string `json:"topic"`
	Reason string `json:"reason"`
}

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
	next.Conversations = slices.Clone(next.Conversations)
	edit(&next)
	if err := next.save(l.askedFile()); err != nil {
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

func (l *link) unfollowed(request string, topics []string) (told func() bool) {
	l.mu.Lock()
	l.asked.Topics = slices.DeleteFunc(slices.Clone(l.asked.Topics), func(topic string) bool { return listedAs(topic, topics) })
	l.asked.Leaving = slices.Concat(l.asked.Leaving, topics)
	l.mu.Unlock()
	l.again()
	return func() bool {
		for err := l.change(func(*asked) {}); err != nil; err = l.change(func(*asked) {}) {
			l.Log.Error("a removed subscription is not on the disk", "topics", topics, "error", err)
			select {
			case <-l.last.Done():
				return false
			case <-time.After(longestWait):
			}
		}
		if l.DispatchURL == "" {
			return true
		}
		reported, _ := l.sent(http.MethodPut, l.DispatchURL+"/api/v2/agents/"+url.PathEscape(l.session)+"/unsubscribe-requests/"+url.PathEscape(request)+"/report", map[string]any{"actor": l.self()})
		return reported
	}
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
	l.changing.Lock()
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
