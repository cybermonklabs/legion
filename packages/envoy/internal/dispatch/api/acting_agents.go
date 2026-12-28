package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// actMembers each hold an object that names, in its member session, the agent that acted for a person: the act of an
// actor or of an answer, the token an answer came through, and the agent that wrote a definition. Such an object says no
// kind, so redactHiddenActors does not see it, and it does not see the act of an actor who is a person.
var actMembers = [...][]byte{[]byte(`"act"`), []byte(`"through_token"`), []byte(`"agent"`)}

// placedAgent is a place of an encoded answer that tells of the agent id, and the JSON that a reader gets there who may
// not see that agent.
type placedAgent struct {
	id         string
	start, end int
	hidden     string
}

// actingAgents finds each agent that a member of actMembers names in encoded, at any depth, in the order of encoded. A
// hidden one becomes Dispatch and loses its proof. Without the act, the person would seem to have acted themselves.
func actingAgents(encoded []byte) []placedAgent {
	var found []placedAgent
	for _, name := range actMembers {
		for at := 0; ; {
			next := bytes.Index(encoded[at:], name)
			if next < 0 {
				break
			}
			at += next + len(name)
			value, member := bytes.CutPrefix(bytes.TrimLeft(encoded[at:], jsonSpace), []byte(":"))
			value = bytes.TrimLeft(value, jsonSpace)
			if member && bytes.HasPrefix(value, []byte("{")) {
				found = appendActingAgent(found, value, len(encoded)-len(value))
			}
		}
	}
	slices.SortFunc(found, func(a, b placedAgent) int { return a.start - b.start })
	return found
}

func appendActingAgent(found []placedAgent, act []byte, start int) []placedAgent {
	decoder := jsontext.NewDecoder(bytes.NewBuffer(act), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	if _, err := decoder.ReadToken(); err != nil {
		return found
	}
	first, agent := len(found), ""
	for decoder.PeekKind() == jsontext.KindString {
		name, err := decoder.ReadValue()
		if err != nil {
			break
		}
		hidden := ""
		switch string(name) {
		case `"session"`:
			hidden = `"` + contracts.DispatchHiddenWorkflowActorID + `"`
		case `"session_proven"`:
			hidden = `false`
		}
		value, err := decoder.ReadValue()
		if err != nil {
			break
		}
		if hidden == "" {
			continue
		}
		if value.Kind() == jsontext.KindString {
			unquoted, _ := jsontext.AppendUnquote(nil, value)
			agent = string(unquoted)
		}
		end := start + int(decoder.InputOffset())
		found = append(found, placedAgent{start: end - len(value), end: end, hidden: hidden})
	}
	if agent == "" || agent == contracts.DispatchHiddenWorkflowActorID {
		return found[:first]
	}
	for index := range found[first:] {
		found[first+index].id = agent
	}
	return found
}

func blankAgentPlaces(encoded []byte, found []placedAgent, hides func(id string) bool) ([]byte, bool) {
	size := len(encoded)
	for _, place := range found {
		size += max(0, len(place.hidden)-(place.end-place.start))
	}
	var shown []byte
	at := 0
	for _, place := range found {
		if !hides(place.id) {
			continue
		}
		if shown == nil {
			shown = make([]byte, 0, size)
		}
		shown = append(append(shown, encoded[at:place.start]...), place.hidden...)
		at = place.end
	}
	if shown == nil {
		return encoded, false
	}
	return append(shown, encoded[at:]...), true
}

func agentsAt(found []placedAgent) []string {
	agents := make([]string, len(found))
	for index, place := range found {
		agents[index] = place.id
	}
	slices.Sort(agents)
	return slices.Compact(agents)
}

// hidesAgent reports whether reader may not see the agent. A daemon's id names its project, which seen, the agents that
// Dispatch lets reader see, does not judge.
func hidesAgent(id string, reader model.Viewer, seen map[string]bool, sees func(project string) bool) bool {
	return id != reader.Session &&
		(!seen[id] || contracts.DispatchWorkflowActor{Kind: "session", ID: id}.HiddenFrom("", sees))
}

type namedAgentsKey struct{}

// namedAgents are the agents that a request names in its body. Its answer keeps them: a hidden one must read as one that
// does not exist.
type namedAgents struct {
	mu  sync.Mutex
	ids []string
}

func withNamedAgents(ctx context.Context) context.Context {
	return context.WithValue(ctx, namedAgentsKey{}, &namedAgents{})
}

func noteNamedAgent(ctx context.Context, id string) {
	if named, _ := ctx.Value(namedAgentsKey{}).(*namedAgents); named != nil {
		named.mu.Lock()
		defer named.mu.Unlock()
		named.ids = append(named.ids, id)
	}
}

func agentsNamedBy(r *http.Request) []string {
	ids := []string{r.PathValue("session_id"), strings.TrimSpace(requestSessionSent(r))}
	if named, _ := r.Context().Value(namedAgentsKey{}).(*namedAgents); named != nil {
		named.mu.Lock()
		defer named.mu.Unlock()
		ids = append(ids, named.ids...)
	}
	return ids
}

// hideActs hides the agents that acted for a person in the answer to r and that ctx's viewer may not see.
func (s *server) hideActs(ctx context.Context, r *http.Request, encoded []byte) ([]byte, bool, error) {
	if !viewerHidesRows(ctx) {
		return encoded, false, nil
	}
	found := actingAgents(encoded)
	if len(found) == 0 {
		return encoded, false, nil
	}
	viewer, _ := viewerFrom(ctx)
	seen, err := s.projectVisibleSessions(asof.WithoutCut(ctx), agentsAt(found), viewer)
	if err != nil {
		return nil, false, err
	}
	named, sees := agentsNamedBy(r), referenceSeen(ctx)
	shown, hidden := blankAgentPlaces(encoded, found, func(id string) bool {
		return !slices.Contains(named, id) && hidesAgent(id, viewer, seen, sees)
	})
	return shown, hidden, nil
}

// writeListOfActs answers a list in which an agent acts for a person, for a reader from whom something is hidden. Neither
// a kept list nor its tag says whether its reader sees that agent, so this one is not kept and its tag is of what remains.
func (s *server) writeListOfActs(w http.ResponseWriter, encoded []byte) bool {
	answer := actorAnswerBelow(w)
	if answer == nil || !viewerHidesRows(answer.request.Context()) || len(actingAgents(encoded)) == 0 {
		return false
	}
	shown, _, err := s.hideActs(answer.request.Context(), answer.request, encoded)
	if err != nil {
		w.Header().Del("ETag")
		s.writeHandlerError(w, answer.request, fmt.Errorf("hide who acted for the people of a list: %w", err))
		return true
	}
	sum := sha256.Sum256(shown)
	if !answerNotModified(w, answer.request, quotedTag(sum[:])) {
		writeListAnswerBytes(w, false, shown)
	}
	return true
}

func actorAnswerBelow(w http.ResponseWriter) *actorAnswer {
	for {
		if answer, ok := w.(*actorAnswer); ok {
			return answer
		}
		wrapped, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		w = wrapped.Unwrap()
	}
}

func hiddenAct(act model.ActorAct) *model.ActorAct {
	act.Session, act.SessionProven = contracts.DispatchHiddenWorkflowActorID, false
	return &act
}

func eventActingAgents(event model.Event) []string {
	raw, _ := event.Payload.(json.RawMessage)
	agents := agentsAt(actingAgents(raw))
	if act := event.Actor.Act; act != nil && act.Session != "" {
		agents = append(agents, act.Session)
	}
	return agents
}

// hideActs hides the agents that acted for the event's actor and for the people in its payload.
func (reader eventReader) hideActs(event *model.Event, payload json.RawMessage) (json.RawMessage, bool) {
	hides := func(id string) bool { return hidesAgent(id, reader.viewer, reader.acting, reader.sees) }
	shown, hidden := blankAgentPlaces(payload, actingAgents(payload), hides)
	if act := event.Actor.Act; act != nil && act.Session != "" && hides(act.Session) {
		event.Actor.Act, hidden = hiddenAct(*act), true
	}
	return shown, hidden
}

// hideIssueActs hides the agents that acted for the people whom a streamed list of issues names. It asks q, since the
// list's transaction is still open.
func hideIssueActs(ctx context.Context, q store.Queryer, issues []displaymodel.IssueSummary) error {
	if !viewerHidesRows(ctx) {
		return nil
	}
	var people []**model.Actor
	var agents []string
	for index := range issues {
		for _, person := range [...]**model.Actor{&issues[index].CreatedBy, &issues[index].MovedBy} {
			if *person != nil && (*person).Act != nil && (*person).Act.Session != "" {
				people, agents = append(people, person), append(agents, (*person).Act.Session)
			}
		}
	}
	if len(agents) == 0 {
		return nil
	}
	viewer, _ := viewerFrom(ctx)
	seen, err := projectVisibleSessionsOn(ctx, q, agents, viewer)
	if err != nil {
		return err
	}
	sees := referenceSeen(ctx)
	for index, person := range people {
		if hidesAgent(agents[index], viewer, seen, sees) {
			shown := **person
			shown.Act = hiddenAct(*shown.Act)
			*person = &shown
		}
	}
	return nil
}
