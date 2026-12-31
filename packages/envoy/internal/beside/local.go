package beside

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	conversationWait = 10 * time.Second
	recentMost       = 50
)

var errNotConnected = errors.New("not connected to Envoy: this holds from the next connection")

// fault is an answer of the local interface that is not a success.
type fault struct {
	status int
	Code   string `json:"code"`
	Text   string `json:"error"`
}

func (f *fault) Error() string { return f.Text }

// local answers the envoy command of the agent. A request names no session and no sender, so it always
// acts for this agent.
type local struct {
	joined chan struct{}
	link   *link
}

func (s *local) serve(ctx context.Context, socket string) error {
	if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	listener, err := new(net.ListenConfig).Listen(ctx, "unix", socket)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /session", s.handle(func(ctx context.Context, l *link, _ *http.Request) (any, error) { return l.describe(ctx), nil }))
	mux.HandleFunc("POST /subscribe", s.handle(topics((*link).subscribe)))
	mux.HandleFunc("POST /unsubscribe", s.handle(topics((*link).unsubscribe)))
	mux.HandleFunc("POST /role", s.handle(func(ctx context.Context, l *link, r *http.Request) (any, error) {
		var body struct {
			Role string `json:"role"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Role == "" {
			return nil, &fault{http.StatusBadRequest, "invalid", `the request must be {"role":"<name>"}`}
		}
		return l.takeRole(ctx, body.Role)
	}))
	mux.HandleFunc("GET /inbox", s.handle(func(_ context.Context, l *link, r *http.Request) (any, error) {
		limit := recentMost
		if asked := r.URL.Query().Get("limit"); asked != "" {
			var err error
			if limit, err = strconv.Atoi(asked); err != nil || limit < 1 {
				return nil, &fault{http.StatusBadRequest, "invalid", "limit must be a number from 1"}
			}
		}
		return map[string]any{"messages": l.mail.Recent(limit)}, nil
	}))
	server := &http.Server{Handler: mux, ReadHeaderTimeout: callTimeout}
	context.AfterFunc(ctx, func() { _ = server.Close() })
	return server.Serve(listener)
}

func topics(act func(*link, context.Context, []string) (any, error)) func(context.Context, *link, *http.Request) (any, error) {
	return func(ctx context.Context, l *link, r *http.Request) (any, error) {
		var body struct {
			Topics []string `json:"topics"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, &fault{http.StatusBadRequest, "invalid", `the request must be {"topics":["<topic>"]}`}
		}
		for _, topic := range body.Topics {
			if !wellFormed(topic) {
				return nil, &fault{http.StatusBadRequest, "invalid", fmt.Sprintf("%q is not a topic", topic)}
			}
		}
		return act(l, ctx, body.Topics)
	}
}

// wellFormed is for the listener, which takes any text as a topic and then registers nothing.
func wellFormed(topic string) bool {
	tokens := strings.Split(topic, ".")
	for i, token := range tokens {
		if token != "*" && (token != ">" || i != len(tokens)-1) && !native.ValidSubjectToken(token) {
			return false
		}
	}
	return true
}

func (s *local) handle(act func(context.Context, *link, *http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var answer any
		err := error(&fault{http.StatusServiceUnavailable, "no_session", "the agent has no conversation yet"})
		select {
		case <-s.joined:
			answer, err = act(r.Context(), s.link, r)
		case <-r.Context().Done():
		case <-time.After(conversationWait):
		}
		status := http.StatusOK
		if err != nil {
			f := &fault{http.StatusInternalServerError, "failed", err.Error()}
			_ = errors.As(err, &f)
			status, answer = f.status, f
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(answer)
	}
}

type followed struct {
	Topic  string `json:"topic"`
	Source string `json:"source"`
}

type sessionAnswer struct {
	Session           string         `json:"session"`
	Title             string         `json:"title"`
	MachineID         string         `json:"machine_id"`
	Dir               string         `json:"dir"`
	Role              string         `json:"role,omitempty"`
	Connected         bool           `json:"connected"`
	Topics            []followed     `json:"topics"`
	Refused           []TopicRefusal `json:"refused"`
	RegistrationError string         `json:"registration_error,omitempty"`
}

func (l *link) describe(ctx context.Context) sessionAnswer {
	before := l.wants().Role
	listed, unsure := l.listed(ctx)
	trouble := l.fault()
	if unsure != nil && trouble == "" {
		trouble = "Envoy does not answer: " + unsure.Error()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	answer := sessionAnswer{
		Session: l.session, Title: l.Title, MachineID: listed.MachineID, Dir: l.Dir,
		Connected: trouble == "" && l.hub.IsConnected(), Topics: []followed{}, Refused: append([]TopicRefusal{}, l.asked.Refused...), RegistrationError: trouble,
	}
	own := l.asked.Role
	switch given := l.asked.given(listed.Roles); {
	// A role that came while the listener answered is newer than its list.
	case own != "" && (unsure != nil || own != before || slices.Contains(listed.Roles, own)):
		answer.Role = own
	case len(given) > 0:
		answer.Role = given[0]
	}
	if own != "" && answer.Role != own {
		// Another agent took it. The registration finds that out and tells the agent.
		l.again()
	}
	following := forms(l.asked.Topics)
	for _, topic := range listed.Topics {
		source := "registry"
		if slices.Contains(following, topic) {
			source = "both"
		}
		answer.Topics = append(answer.Topics, followed{topic, source})
	}
	for _, topic := range following {
		if !slices.Contains(listed.Topics, topic) {
			answer.Topics = append(answer.Topics, followed{topic, "live"})
		}
	}
	return answer
}

func (l *link) listed(ctx context.Context) (listenerwire.SessionInfo, error) {
	var info listenerwire.SessionInfo
	err := l.call(ctx, http.MethodGet, l.ListenerURL+"/v1/registry/"+url.PathEscape(l.session), nil, &info)
	return info, err
}

func (l *link) subscribe(ctx context.Context, topics []string) (any, error) {
	if len(topics) == 0 {
		return nil, &fault{http.StatusBadRequest, "invalid", "name at least one topic"}
	}
	for _, topic := range topics {
		if strings.HasPrefix(topic, contracts.RoleTopicPrefix) {
			return nil, &fault{http.StatusBadRequest, "invalid", topic + " is a role's topic, and its mail goes to who has the role: take the role"}
		}
		if strings.HasPrefix(topic, contracts.AgentTopicPrefix) && topic != contracts.AgentTopicPrefix+l.session {
			return nil, &fault{http.StatusBadRequest, "invalid", topic + " is the inbox of another agent, and its mail goes to that agent only"}
		}
	}
	l.changing.Lock()
	defer l.changing.Unlock()
	added, already := []string{}, []string{}
	err := l.change(func(a *asked) {
		for _, topic := range topics {
			if slices.Contains(a.Topics, topic) {
				already = append(already, topic)
				continue
			}
			added = append(added, topic)
			a.Topics = append(a.Topics, topic)
		}
		a.Leaving = without(a.Leaving, topics)
		a.Refused = slices.DeleteFunc(a.Refused, func(r TopicRefusal) bool { return slices.Contains(topics, r.Topic) })
	})
	if err != nil {
		return nil, err
	}
	warnings, _ := l.registerAsked(ctx, topics)
	answer := struct {
		Added             []string       `json:"added"`
		Already           []string       `json:"already"`
		Refused           []TopicRefusal `json:"refused"`
		Warnings          []string       `json:"warnings"`
		RegistrationError string         `json:"registration_error,omitempty"`
	}{Already: already, Refused: []TopicRefusal{}, Warnings: append([]string{}, warnings...), RegistrationError: l.fault()}
	for _, r := range l.wants().Refused {
		if slices.Contains(topics, r.Topic) {
			answer.Refused = append(answer.Refused, r)
			added = without(added, []string{r.Topic})
		}
	}
	answer.Added = added
	return answer, nil
}

func (l *link) unsubscribe(ctx context.Context, topics []string) (any, error) {
	l.changing.Lock()
	defer l.changing.Unlock()
	listed, unsure := l.listed(ctx)
	mine := l.wants().Topics
	all := slices.Concat(mine, without(listed.Topics, forms(mine)))
	if len(topics) == 0 {
		if unsure != nil {
			return nil, &fault{http.StatusServiceUnavailable, "not_connected", "only Envoy knows every topic of this session, and it does not answer: " + unsure.Error()}
		}
		topics = all
	}
	removed, kept := []string{}, []string{}
	for _, topic := range topics {
		switch {
		case strings.HasPrefix(topic, contracts.AgentTopicPrefix), strings.HasPrefix(topic, contracts.RoleTopicPrefix):
			kept = append(kept, topic)
		case unsure != nil, slices.Contains(all, topic):
			removed = append(removed, topic)
		}
	}
	err := l.change(func(a *asked) {
		a.Topics = without(a.Topics, topics)
		a.Leaving = append(a.Leaving, removed...)
		a.Refused = slices.DeleteFunc(a.Refused, func(r TopicRefusal) bool { return slices.Contains(topics, r.Topic) })
	})
	if err != nil {
		return nil, err
	}
	_, _ = l.registerAsked(ctx, nil)
	return struct {
		Removed           []string `json:"removed"`
		Kept              []string `json:"kept"`
		RegistrationError string   `json:"registration_error,omitempty"`
	}{removed, kept, l.fault()}, nil
}

func (l *link) takeRole(ctx context.Context, asking string) (any, error) {
	// The listener lists a role by this key: "_.infra-lead" is "infra-lead".
	name, err := contracts.RoleClaimOf(asking)
	if err != nil || !native.ValidRole(name.Role) {
		return nil, &fault{http.StatusBadRequest, "invalid", fmt.Sprintf("%q is not a role", asking)}
	}
	role := name.Key
	l.changing.Lock()
	defer l.changing.Unlock()
	listed, err := l.listed(ctx)
	if err != nil {
		return nil, &fault{http.StatusServiceUnavailable, "not_connected", "Envoy does not answer: " + err.Error()}
	}
	taken := struct {
		Role     string   `json:"role"`
		Released string   `json:"released,omitempty"`
		Warnings []string `json:"warnings"`
	}{Role: role, Warnings: []string{}}
	was := l.wants()
	switch given := was.given(listed.Roles); {
	case slices.Contains(given, role):
		return taken, nil
	case len(given) > 0:
		return nil, &fault{http.StatusConflict, "role_fixed", "Legion gave this agent the role " + given[0] + ", and it stays"}
	}
	topic := []string{contracts.RoleTopicPrefix + role}
	if role != was.Role {
		// The listener may give the role without this program hearing or saving that. Then it goes back.
		if err := l.change(func(a *asked) { a.Leaving = append(without(a.Leaving, topic), topic...) }); err != nil {
			return nil, err
		}
	}
	answer, err := l.claim(ctx, asking, false)
	if err == nil {
		err = l.change(func(a *asked) {
			a.Role, a.Session, a.Leaving = role, l.session, without(a.Leaving, topic)
			if was.Role != "" && was.Role != role {
				a.Leaving = append(a.Leaving, contracts.RoleTopicPrefix+was.Role)
			}
		})
	}
	if err != nil {
		// A give-back does nothing at the listener where this agent did not get the role.
		l.again()
		return nil, err
	}
	taken.Warnings = append(taken.Warnings, answer.Warnings...)
	if was.Role != "" && was.Role != role {
		if _, err := l.registerAsked(ctx, nil); err != nil {
			taken.Warnings = append(taken.Warnings, "the role "+was.Role+" goes back as soon as Envoy answers: "+err.Error())
		} else {
			taken.Released = was.Role
		}
	}
	return taken, nil
}

type roleAnswer struct {
	Warnings []string `json:"warnings"`
}

// claim asks the listener for a role. A soft claim, of the role that the agent has, takes none from
// another agent, but from the earlier conversation of this one.
func (l *link) claim(ctx context.Context, role string, soft bool) (roleAnswer, error) {
	var answer roleAnswer
	was, previous := l.wants(), ""
	if soft && was.Session != l.session {
		previous = was.Session
	}
	err := l.call(ctx, http.MethodPost, l.ListenerURL+"/v1/roles/set", listenerwire.RoleSetRequest{
		SessionID: l.session, Role: role, Soft: soft, PreviousSessionID: previous, ClientInstanceID: was.Instance,
	}, &answer)
	var refused *refusal
	switch {
	case err == nil && previous != "":
		return answer, l.change(func(a *asked) { a.Session = l.session })
	case err == nil:
		return answer, nil
	case !errors.As(err, &refused):
		return answer, &fault{http.StatusServiceUnavailable, "not_connected", "Envoy does not answer: " + err.Error()}
	}
	switch refused.status {
	case http.StatusBadRequest:
		return answer, &fault{http.StatusBadRequest, "invalid", refused.text()}
	case http.StatusForbidden:
		return answer, &fault{http.StatusForbidden, "refused", refused.text()}
	case http.StatusConflict:
		return answer, &fault{http.StatusConflict, "role_held", refused.held(role)}
	}
	return answer, &fault{http.StatusServiceUnavailable, "not_connected", refused.text()}
}

// text is the listener's own reason.
func (r *refusal) text() string {
	var said listenerwire.APIError
	if json.Unmarshal([]byte(r.body), &said) == nil && said.Error != "" {
		return said.Error
	}
	return r.Error()
}

func (r *refusal) held(role string) string {
	var said listenerwire.RoleRefusal
	if json.Unmarshal([]byte(r.body), &said) != nil || said.Holder == "" {
		return r.text()
	}
	text := fmt.Sprintf("%s is held by session %s", role, said.Holder)
	if said.LastSeen != nil {
		text += ", last seen " + time.UnixMilli(*said.LastSeen).UTC().Format(time.RFC3339)
	}
	return text
}

func without(from, drop []string) []string {
	return slices.DeleteFunc(slices.Clone(from), func(each string) bool { return slices.Contains(drop, each) })
}
