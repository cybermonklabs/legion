package apitest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/presence"
)

const envoyQuestions = "/__envoy/"

// EnvoyQuestions answers what a built Dispatch asks at the address of DISPATCH_TEST_ENVOY_STAND_IN. Without
// Sends it takes no message to a session, and without Roles it answers nothing about a role.
type EnvoyQuestions struct {
	Sessions envoy.SessionsClient
	Sends    envoy.PublisherClient
	Roles    interface {
		envoy.RoleServiceClient
		envoy.RoleReadClient
	}
}

// EachBuildsEnvoy answers a build that has DISPATCH_TEST_ENVOY_STAND_IN from stand, and one that asks an Envoy
// listener from listener. EachBuildsSettings gives a build its address.
func EachBuildsEnvoy(stand *envoytest.Envoy, listener http.Handler) http.Handler {
	questions := EnvoyQuestions{Sessions: stand.Sessions(nil), Sends: stand.Stream(nil), Roles: stand.RoleRequests(nil)}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, envoyQuestions) {
			questions.ServeHTTP(w, r)
			return
		}
		listener.ServeHTTP(w, r)
	})
}

// EachBuildsSettings has a build of any release ask at url, where EachBuildsEnvoy answers. A build ignores the
// setting that it does not have.
func EachBuildsSettings(url string) map[string]string {
	return map[string]string{"ENVOY_URL": url, "DISPATCH_TEST_ENVOY_STAND_IN": url}
}

func (q EnvoyQuestions) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	answer, err := q.answer(r)
	var unavailable *envoybus.ErrUnavailable
	var acted *envoybus.ErrMayHaveActed
	switch {
	case err == nil:
		_ = json.NewEncoder(w).Encode(answer)
	case errors.As(err, &unavailable):
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": err.Error(), "reason": unavailable.Reason, "retry_after_ms": unavailable.RetryAfter.Milliseconds(),
		})
	case errors.As(err, &acted), errors.Is(err, envoybus.ErrUnacknowledged):
		w.WriteHeader(http.StatusGatewayTimeout)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
	default:
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
	}
}

func (q EnvoyQuestions) answer(r *http.Request) (any, error) {
	ctx := r.Context()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	question := strings.TrimPrefix(r.URL.Path, envoyQuestions)
	if q.Roles != nil {
		switch question {
		case "role-read":
			return roleAnswer(q.Roles.Read(ctx, "", body))
		case "role-holders":
			return roleAnswer(q.Roles.Holders(ctx, "", body))
		case "role-send":
			return roleAnswer(q.Roles.Request(ctx, body, nil))
		}
	}
	if q.Sends != nil {
		switch question {
		case "resolve":
			var request listenerwire.SendsResolveRequest
			if err := json.Unmarshal(body, &request); err != nil {
				return nil, err
			}
			return q.Sessions.Resolve(ctx, request, nil)
		case "store":
			var message struct {
				PublicationID string                `json:"publication_id"`
				Subject       string                `json:"subject"`
				Envelope      listenerwire.Envelope `json:"envelope"`
			}
			if err := json.Unmarshal(body, &message); err != nil {
				return nil, err
			}
			ack, err := q.Sends.PublishStoredAck(ctx, message.Subject, message.Envelope, message.PublicationID)
			return ack.Duplicate, err
		}
	}
	return q.answerAboutSessions(ctx, question, body)
}

func (q EnvoyQuestions) answerAboutSessions(ctx context.Context, question string, body []byte) (any, error) {
	var asked struct {
		SessionID  string   `json:"session_id"`
		SessionIDs []string `json:"session_ids"`
		Subject    string   `json:"subject"`
		Topics     []string `json:"topics"`
	}
	if err := json.Unmarshal(body, &asked); err != nil {
		return nil, err
	}
	switch question {
	case "unfollow":
		return q.Sessions.Unfollow(ctx, asked.SessionID, asked.Topics, listenerwire.UnfollowAsker{Kind: listenerwire.UnfollowAskerPerson})
	case "follows":
		return q.Sessions.Follows(ctx, asked.Subject)
	case "roles":
		return q.Sessions.Roles(ctx)
	case "read":
		var request listenerwire.SendsResolveReadRequest
		if err := json.Unmarshal(body, &request); err != nil {
			return nil, err
		}
		return q.Sessions.Read(ctx, request)
	case "present":
		held, err := q.Sessions.Present(ctx, asked.SessionIDs)
		return presenceRows(maps.Values(held)), err
	case "every-session":
		held, err := q.Sessions.EverySession(ctx)
		return presenceRows(slices.Values(held)), err
	}
	return nil, fmt.Errorf("nothing here answers the question %q", question)
}

func roleAnswer(answer envoybus.RoleServiceAnswer, err error) (any, error) {
	if err == nil && len(answer.Body) == 0 {
		err = fmt.Errorf("the role service answered with %v alone", answer.Headers)
	}
	return json.RawMessage(answer.Body), err
}

func presenceRows(held iter.Seq[presence.SessionPresence]) []map[string]any {
	rows := []map[string]any{}
	for session := range held {
		for _, entry := range session.Entries {
			if entry.Record != nil {
				rows = append(rows, map[string]any{
					"session_id": session.SessionID, "stored_at": entry.StoredAt.UnixMilli(), "record": entry.Record,
				})
			}
		}
	}
	return rows
}
