package beside

import (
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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire"
)

// asked is what the agent asked of Envoy. It is on the disk, so a change holds when the program starts
// again and in a new conversation of the agent.
type asked struct {
	Topics []string `json:"topics,omitempty"`
	// Leaving are topics that the listener has not removed yet.
	Leaving []string       `json:"leaving,omitempty"`
	Role    string         `json:"role,omitempty"`
	Refused []TopicRefusal `json:"refused,omitempty"`
	// Session is the conversation that the role was claimed for. A new one of the agent takes it over.
	Session string `json:"session,omitempty"`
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

func (s Settings) askedFile() string {
	if s.StateDir == "" {
		return ""
	}
	return filepath.Join(s.StateDir, "envoy-asked.json")
}

// given is which of the roles that the listener lists came from Legion, and not from the agent.
func (a asked) given(listed []string) []string {
	return slices.DeleteFunc(slices.Clone(listed), func(role string) bool {
		return role == a.Role || slices.Contains(a.Leaving, contracts.RoleTopicPrefix+role)
	})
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
	edit(&next)
	if err := next.save(l.askedFile()); err != nil {
		return err
	}
	l.asked = next
	return nil
}

// lose changes what the agent asked, and says once in the conversation why, without a turn for it. An
// empty text says nothing. Both are one write, so no end of the program can lose the news alone.
func (l *link) lose(edit func(*asked), text string) error {
	if text == "" {
		return l.change(edit)
	}
	one := news{ID: "envoy-news:" + id.New(), Text: text}
	if err := l.change(func(a *asked) { edit(a); a.News = append(a.News, one) }); err != nil {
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

// unfollowed ends subscriptions that a person took from the agent in Dispatch. That holds at once, so what the
// agent asks for later builds on it. What it answers tells Dispatch so once it is on the disk: until then a
// program that starts again has them.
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

// givenBack is how long nobody must have Legion's role before the program claims it. When the agent ends, its
// plugin gives the role back a moment before this program ends too, and a claim in that moment would keep the
// plugin's next start waiting for the role. The next look comes after 20 seconds or more.
const givenBack = 10 * time.Second

// claimed is a role of the session with the process that claimed it.
type claimed struct{ role, instance string }

// keepRoles claims the session's roles again where the listener lost them, as it does an hour after it last
// heard of the session. Another agent that has one keeps it. own is what the agent asked before the
// registration: a role that went back in it can still be listed, and Legion did not give it.
func (l *link) keepRoles(ctx context.Context, own asked) error {
	listed, err := l.listed(ctx)
	if err != nil {
		return err
	}
	given := own.given(listed.Roles)
	role := l.given.role
	if len(given) > 0 {
		role, l.missing = given[0], time.Time{}
	}
	if role != "" && (len(given) == 0 || role != l.given.role) {
		holder, err := l.holder(ctx, role)
		switch {
		case err != nil:
			return err
		case holder.Holder == l.session:
			l.given = claimed{role, holder.ClientInstanceID}
		case len(given) == 0 && holder.Holder == "" && (l.missing.IsZero() || time.Since(l.missing) < givenBack):
			if l.missing.IsZero() {
				l.missing = time.Now()
			}
			return errors.New("nobody has the role " + role + ", which Legion gave to this session")
		case len(given) == 0:
			// Under this program's own name, which each registration renews, the plugin's next start would not get
			// it. Once no plugin claims the role at the start, this program makes that claim too, and under its own.
			request := listenerwire.RoleSetRequest{Role: role, ClientInstanceID: l.given.instance}
			if err := l.keepRole(ctx, request, func(*asked) { l.given = claimed{} }); err != nil {
				return err
			}
		}
		l.missing = time.Time{}
	}
	if own.Role == "" {
		return nil
	}
	holder, err := l.holder(ctx, own.Role)
	if err != nil || holder.Holder == l.session && holder.ClientInstanceID == own.Instance {
		return err
	}
	request := listenerwire.RoleSetRequest{Role: own.Role, ClientInstanceID: own.Instance}
	if own.Session != l.session {
		request.PreviousSessionID = own.Session
	}
	if err := l.keepRole(ctx, request, func(a *asked) { a.Role = "" }); err != nil || request.PreviousSessionID == "" {
		return err
	}
	return l.change(func(a *asked) { a.Session = l.session })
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

// keepRole forgets a role that another agent has, and the agent hears of it.
func (l *link) keepRole(ctx context.Context, request listenerwire.RoleSetRequest, forget func(*asked)) error {
	request.Soft = true
	_, err := l.claim(ctx, request)
	var lost *fault
	if !errors.As(err, &lost) || lost.Code != "role_held" && lost.Code != "refused" {
		return err
	}
	return l.lose(forget, "This session no longer has the role "+request.Role+", and the role's mail does not come here any more: "+lost.Text+".")
}
