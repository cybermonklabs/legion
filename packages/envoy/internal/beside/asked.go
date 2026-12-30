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

// tell says once in the conversation what happened to the registration, and starts no turn for it.
func (l *link) tell(text string) error {
	one := news{ID: "envoy-news:" + id.New(), Text: text}
	if err := l.change(func(a *asked) { a.News = append(a.News, one) }); err != nil {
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
	err := l.change(func(a *asked) {
		a.Topics = without(a.Topics, gone)
		for _, topic := range gone {
			a.Refused = append(a.Refused, TopicRefusal{topic, said.Reason})
		}
	})
	if later := without(gone, asking); err == nil && len(later) > 0 {
		err = l.tell("Envoy refused these topics for this session, which no longer follows them: " + strings.Join(later, ", ") +
			" (" + said.Reason + "). Every other topic stays.")
	}
	if err != nil {
		l.Log.Error("a refusal of topics is not on the disk", "error", err)
	}
	return err == nil
}

// leave takes the topics off that the agent or a person ended.
func (l *link) leave(ctx context.Context) error {
	leaving := l.wants().Leaving
	if len(leaving) == 0 {
		return nil
	}
	var answer listenerwire.UnsubscribeResponse
	if err := l.call(ctx, http.MethodPost, l.ListenerURL+"/v1/interests/unsubscribe", listenerwire.UnsubscribeRequest{
		SessionID: l.session, Topics: forms(leaving), ClientInstanceID: l.instance,
	}, &answer); err != nil {
		return err
	}
	return l.change(func(a *asked) { a.Leaving = without(a.Leaving, leaving) })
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

// keepRole claims the agent's role again where the listener lost it. Another agent that has it keeps it.
func (l *link) keepRole(ctx context.Context) error {
	role := l.wants().Role
	if role == "" {
		return nil
	}
	var holder listenerwire.RoleHolder
	err := l.call(ctx, http.MethodGet, l.ListenerURL+"/v1/roles/"+url.PathEscape(role), nil, &holder)
	var refused *refusal
	switch {
	case err == nil && holder.Holder == l.session && holder.ClientInstanceID == l.instance:
		return nil
	case err != nil && (!errors.As(err, &refused) || refused.status != http.StatusNotFound):
		return err
	}
	_, err = l.claim(ctx, role, true)
	var lost *fault
	if !errors.As(err, &lost) {
		return err
	}
	if lost.Code != "role_held" && lost.Code != "refused" {
		return err
	}
	return errors.Join(l.change(func(a *asked) { a.Role = "" }),
		l.tell("This session no longer has the role "+role+", and the role's mail does not come here any more: "+lost.Text+"."))
}
