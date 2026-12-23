package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var followerEventKinds = []string{
	"ask.follower_added", "ask.follower_removed", "thread.follower_added", "thread.follower_removed",
}

func isFollowerEvent(kind string) bool {
	return slices.Contains(followerEventKinds, kind)
}

func eventMayNameFollowers(kind string) bool {
	return kind == "comment.created" || isFollowerEvent(kind)
}

func followerActorNamesSession(actor model.Actor, session string) bool {
	return (actor.Kind == "session" && actor.ID == session) || (actor.Act != nil && actor.Act.Session == session)
}

func redactFollowerActor(actor model.Actor, session string) model.Actor {
	switch {
	case actor.Kind == "session" && actor.ID == session:
		// The envelope requires an actor object. A zero actor identifies no writer.
		return model.Actor{}
	case actor.Act != nil && actor.Act.Session == session:
		actor.Act = nil
	}
	return actor
}

func (s *server) followerTopicVisible(ctx context.Context, session string) (bool, error) {
	public := model.Actor{}
	hidden, err := s.hiddenSessionsOf(ctx, []string{session}, func(ctx context.Context) (model.Viewer, error) {
		return access.RecordedViewer(ctx, s.deps.Store.Pool, public)
	})
	if err != nil || !hidden[session] {
		return err == nil, err
	}
	// Reads hide a session both when it is private and when the listener cannot answer.
	// Confirm a denial with the error-preserving check before dropping a stored copy.
	allowed, err := s.writerJudge(ctx, public, nil, nil)(model.Route{Kind: "session", ID: session})
	if err != nil {
		return false, err
	}
	if allowed {
		return false, fmt.Errorf("follower topic visibility changed during the check")
	}
	return false, nil
}

func (s *server) publicAskSessions(ctx context.Context, sessions []string) ([]string, error) {
	judge := s.writerJudge(ctx, model.Actor{}, nil, nil)
	var visible []string
	for i, id := range sessions {
		allowed, err := judge(model.Route{Kind: "session", ID: id})
		if err != nil {
			return nil, err
		}
		if !allowed && visible == nil {
			visible = make([]string, 0, len(sessions)-1)
			visible = append(visible, sessions[:i]...)
		}
		if allowed && visible != nil {
			visible = append(visible, id)
		}
	}
	if visible == nil {
		return sessions, nil
	}
	return visible, nil
}

// projectFollowerEvents replaces payloads and actors only in the caller-owned event slice.
// The fetched JSON and actors may be shared with the relay and are never changed in place.
func (s *server) projectFollowerEvents(ctx context.Context, events []model.Event, view func(context.Context) (model.Viewer, error)) (present, changed bool, err error) {
	if s.deps.Envoy == nil {
		return false, false, nil
	}
	type followerPayload struct {
		index       int
		session     string
		askSessions []string
	}
	var payloads []followerPayload
	var sessions []string
	for i, event := range events {
		if !eventMayNameFollowers(event.Type) {
			continue
		}
		raw, ok := event.Payload.(json.RawMessage)
		if !ok {
			return present, false, fmt.Errorf("project follower event %d: expected raw JSON", event.ID)
		}
		if event.Type == "comment.created" && !bytes.Contains(raw, []byte(`"ask_sessions"`)) {
			continue
		}
		var destination struct {
			Session     string   `json:"session_id"`
			AskSessions []string `json:"ask_sessions"`
		}
		if err := json.Unmarshal(raw, &destination); err != nil {
			return present, false, fmt.Errorf("decode follower event %d: %w", event.ID, err)
		}
		if event.Type == "comment.created" {
			if len(destination.AskSessions) != 0 {
				payloads = append(payloads, followerPayload{index: i, askSessions: destination.AskSessions})
				sessions = append(sessions, destination.AskSessions...)
			}
			continue
		}
		present = true
		if destination.Session == "" {
			return present, false, fmt.Errorf("project follower event %d: missing session_id", event.ID)
		}
		payloads = append(payloads, followerPayload{index: i, session: destination.Session})
		sessions = append(sessions, destination.Session)
	}
	if len(sessions) == 0 {
		return false, false, nil
	}
	viewer, err := view(asof.WithoutCut(ctx))
	if err != nil || viewerSeesEveryRow(viewer) {
		return present, false, err
	}
	present = true
	hidden, err := s.hiddenSessionsOf(ctx, sessions, func(context.Context) (model.Viewer, error) { return viewer, nil })
	if err != nil {
		return present, false, err
	}
	for _, payload := range payloads {
		if payload.askSessions != nil {
			visible := slices.DeleteFunc(payload.askSessions, func(id string) bool { return hidden[id] })
			if len(visible) == len(payload.askSessions) {
				continue
			}
			event := &events[payload.index]
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(event.Payload.(json.RawMessage), &fields); err != nil {
				return present, changed, fmt.Errorf("decode ask reply event %d: %w", event.ID, err)
			}
			fields["ask_sessions"], err = json.Marshal(visible)
			if err != nil {
				return present, changed, err
			}
			encoded, err := json.Marshal(fields)
			if err != nil {
				return present, changed, err
			}
			event.Payload = json.RawMessage(encoded)
			changed = true
			continue
		}
		if !hidden[payload.session] {
			continue
		}
		event := &events[payload.index]
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(event.Payload.(json.RawMessage), &fields); err != nil {
			return present, changed, fmt.Errorf("decode follower event %d: %w", event.ID, err)
		}
		delete(fields, "session_id")
		if raw, ok := fields["by"]; ok {
			var by model.Actor
			if err := json.Unmarshal(raw, &by); err != nil {
				return present, changed, fmt.Errorf("decode follower event %d by: %w", event.ID, err)
			}
			switch {
			case by.Kind == "session" && by.ID == payload.session:
				delete(fields, "by")
			case by.Act != nil && by.Act.Session == payload.session:
				// Keep the author and their other fields, not the acting session attribution.
				var author map[string]json.RawMessage
				if err := json.Unmarshal(raw, &author); err != nil {
					return present, changed, fmt.Errorf("decode follower event %d by: %w", event.ID, err)
				}
				delete(author, "act")
				encoded, err := json.Marshal(author)
				if err != nil {
					return present, changed, err
				}
				fields["by"] = encoded
			}
		}
		event.Actor = redactFollowerActor(event.Actor, payload.session)
		encoded, err := json.Marshal(fields)
		if err != nil {
			return present, changed, err
		}
		event.Payload = json.RawMessage(encoded)
		changed = true
	}
	return present, changed, nil
}

// readEventResponse shapes the private copy of a page that an HTTP handler is about to write.
// A page that names followers must not be kept under an event-sequence validator.
func (s *server) readEventResponse(w http.ResponseWriter, r *http.Request, who model.Actor, events []model.Event) (bool, bool) {
	ctx := r.Context()
	present, _, err := s.projectFollowerEvents(ctx, events, func(ctx context.Context) (model.Viewer, error) {
		return s.viewerAt(ctx, who)
	})
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false, false
	}
	if present {
		w.Header().Set("Cache-Control", taggedAnswerCacheControl)
	}
	reader := s.readDisplayTrees(ctx, wantsDisplayTrees(r))
	attachEventTrees(events, reader)
	reader.resolve()
	return present, true
}

// Resolve the cache key's sight even when the sight gate has not needed the viewer yet.
// A reader that loses access must not reuse a full event page for the same event sequence.
func (s *server) withIssueEventViewer(w http.ResponseWriter, r *http.Request, who model.Actor) (*http.Request, bool) {
	if s.deps.Envoy == nil {
		return r, true
	}
	r = requestWithViewer(r, who)
	if _, err := s.requestViewer(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return r, false
	}
	return r, true
}

// Only follower-free pages enter this cache, so a hit also proves the metadata validator can
// answer 304. On a miss the handler must inspect the page before comparing its validator.
func (s *server) writeCachedIssueEventPage(w http.ResponseWriter, r *http.Request, key listAnswerKey) bool {
	cache := s.listAnswers
	if s.deps.Envoy == nil {
		return answerNotModified(w, r, key.etag) || cache.answer(w, key)
	}
	if cache == nil {
		return false
	}
	body, ok := cache.Get(key)
	if !ok {
		return false
	}
	if !answerNotModified(w, r, key.etag) {
		writeListAnswerBytes(w, key.gzip, body)
		cache.writes.Add(1)
	}
	return true
}

// writeProjectedEventPage revalidates against this request's projection, never against issue
// metadata or another reader's saved bytes. In particular, membership or roster changes need
// not append an issue event.
func (s *server) writeProjectedEventPage(w http.ResponseWriter, r *http.Request, encoded listAnswerBytes, trees bool) {
	w.Header().Set("Cache-Control", taggedAnswerCacheControl)
	hash := sha256.New()
	_, _ = hash.Write([]byte("follower-event-projection\n"))
	_, _ = hash.Write(encoded)
	if !answerNotModified(w, r, s.listETag(hash, trees)) {
		writeListAnswerBytes(w, false, encoded)
	}
}
