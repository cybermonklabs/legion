// Package actorrequests serves the operators' requests for the daemon's own actors: POST
// /v1/requests beside the worker stream, with the ops of the actor owner's routes. The route admits
// each request by two SubjectAccessReviews that name the actor's atespace, the same reviews as the
// session watch's route (agent-infra sessions/actor/requests.go), so the Roles in
// agent-session-control decide at the daemon and at the watch alike. The daemon keeps no rule of
// its own about who may make which request.
package actorrequests

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

// Op names one request of the route. It is the SubjectAccessReview verb on
// actors.authorization.theorem.dev/sessions that admits its caller (Reviews).
type Op string

const (
	// Path is the route, as the session watch serves it.
	Path = "/v1/requests"
	// ResultTrailer ends a streamed result as "complete" only when its op finished it. A stream
	// without it is partial, and its client discards it.
	ResultTrailer     = "Theorem-Request-Result"
	StreamContentType = "application/octet-stream"

	OpSuspend     Op = "suspend"
	OpResume      Op = "resume"
	OpReachResume Op = "reach-resume"
	OpRescue      Op = "rescue"
	OpMove        Op = "move"
	OpReturn      Op = "return"
)

// Ops is every request the route serves.
var Ops = []Op{OpSuspend, OpResume, OpReachResume, OpRescue, OpMove, OpReturn}

var (
	// ErrDenied is the one refusal of a caller the reviews do not admit, or of an actor the daemon
	// does not own, so a refused caller learns nothing about other actors.
	ErrDenied = errors.New("not allowed to make this owner request")
	// ErrNotOwned is the answer of Actors.Owned for an actor that is not a live actor of the daemon.
	ErrNotOwned = errors.New("the daemon owns no such actor")
	// ErrRefused is an admitted request that the actor's state or the daemon's setup does not
	// allow, answered 409.
	ErrRefused = errors.New("the owner refuses the request")
	// ErrBadRequest is a request whose form is wrong, answered 400.
	ErrBadRequest = errors.New("invalid owner request")
)

// Request names its actor by its atespace and UID: a Legion actor has no session.
type Request struct {
	Op       Op              `json:"op"`
	Atespace string          `json:"atespace"`
	ActorUID string          `json:"actor_uid"`
	Body     json.RawMessage `json:"body,omitempty"`
}

// Answer is the body of every answer but a streamed result.
type Answer struct {
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// Caller is the authenticated identity of one request. Nothing in the request body sets it.
type Caller struct {
	Username string
	// Review asks the op's two access reviews for an actor in atespace: mayCall is the op's
	// review's answer, operator the operators review's. The route refuses a Caller without it.
	Review func(ctx context.Context, atespace string) (mayCall, operator bool, err error)
}

// Authenticator binds a bearer token to a Caller for one op, or refuses it with ErrDenied.
type Authenticator func(ctx context.Context, token string, op Op) (Caller, error)

// StreamResult is an op's result too large to answer as JSON, such as an archive. The route sends
// what it writes as a 200 answer of type StreamContentType, then ResultTrailer if it returns nil.
// If it fails before it writes, the route answers its error as JSON, as for an op's error.
type StreamResult func(w io.Writer) error

// Actors are the daemon's own actors.
type Actors interface {
	// Owned answers nil for a live actor of the daemon's whose UID is uid in atespace, and an
	// error that wraps ErrNotOwned for any other actor.
	Owned(ctx context.Context, atespace, uid string) error
	// Serve runs an admitted op on that actor. Its result may be a StreamResult.
	Serve(ctx context.Context, op Op, atespace, uid string, body json.RawMessage) (any, error)
}

// Handler serves POST Path. It answers a request only after both of its reviews, made with the
// request's atespace before the daemon looks the actor up, allowed the caller: the operators
// review (operate on operators) and the op's own (the op on sessions). Then it serves the request
// only for a live actor of the daemon's in that atespace with that UID.
func Handler(auth Authenticator, actors Actors, log *slog.Logger) (http.Handler, error) {
	if auth == nil || actors == nil {
		return nil, errors.New("the operator route needs an authenticator and the daemon's actors")
	}
	if log == nil {
		log = slog.Default()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, hr *http.Request) {
		if hr.URL.Path != Path {
			http.NotFound(w, hr)
			return
		}
		if hr.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			answer(w, http.StatusMethodNotAllowed, nil, errors.New("use POST"))
			return
		}
		token, found := strings.CutPrefix(hr.Header.Get("Authorization"), "Bearer ")
		if !found || token == "" {
			answer(w, http.StatusUnauthorized, nil, errors.New("authentication required"))
			return
		}
		data, err := io.ReadAll(http.MaxBytesReader(w, hr.Body, 64<<10))
		var req Request
		if err != nil || strictJSON(data, &req) != nil || !validRequest(req) {
			answer(w, http.StatusBadRequest, nil, ErrBadRequest)
			return
		}
		if !slices.Contains(Ops, req.Op) {
			answer(w, http.StatusBadRequest, nil, fmt.Errorf("unknown owner operation %q", req.Op))
			return
		}
		caller, err := auth(hr.Context(), token, req.Op)
		switch {
		case errors.Is(err, ErrDenied):
			answer(w, http.StatusForbidden, nil, ErrDenied)
			return
		case err != nil || caller.Username == "":
			if err != nil && hr.Context().Err() == nil {
				log.Warn("operator route: UNKNOWN: the caller's token could not be reviewed", "op", req.Op, "atespace", req.Atespace, "actor", req.ActorUID, "error", err)
			}
			answer(w, http.StatusUnauthorized, nil, errors.New("authentication refused"))
			return
		}
		if caller.Review == nil {
			answer(w, http.StatusForbidden, nil, ErrDenied)
			return
		}
		mayCall, operator, err := caller.Review(hr.Context(), req.Atespace)
		if err != nil {
			if !errors.Is(err, ErrDenied) && hr.Context().Err() == nil {
				log.Warn("operator route: UNKNOWN: the access reviews could not be read", "op", req.Op, "caller", caller.Username, "atespace", req.Atespace, "actor", req.ActorUID, "error", err)
			}
			answer(w, http.StatusForbidden, nil, ErrDenied)
			return
		}
		if !operator || !mayCall {
			answer(w, http.StatusForbidden, nil, ErrDenied)
			return
		}
		if err := actors.Owned(hr.Context(), req.Atespace, req.ActorUID); err != nil {
			if !errors.Is(err, ErrNotOwned) && hr.Context().Err() == nil {
				log.Warn("operator route: UNKNOWN: the daemon's actor could not be read", "op", req.Op, "caller", caller.Username, "atespace", req.Atespace, "actor", req.ActorUID, "error", err)
			}
			answer(w, http.StatusForbidden, nil, ErrDenied)
			return
		}
		log.Info("operator route: serving a request", "op", req.Op, "caller", caller.Username, "atespace", req.Atespace, "actor", req.ActorUID)
		result, err := actors.Serve(hr.Context(), req.Op, req.Atespace, req.ActorUID, req.Body)
		finish(w, req, result, err, log)
	}), nil
}

// finish answers an op's result: a StreamResult as a stream, anything else as JSON.
func finish(w http.ResponseWriter, req Request, result any, err error, log *slog.Logger) {
	if stream, ok := result.(StreamResult); ok {
		result = nil
		if err == nil {
			out := &trailerStream{w: w}
			if err = stream(out); err == nil {
				out.complete()
			}
			if out.started {
				if err != nil {
					log.Error("operator route: a streamed result failed after it began, and its client holds a partial result",
						"op", req.Op, "atespace", req.Atespace, "actor", req.ActorUID, "error", err)
				}
				return
			}
		}
	}
	switch {
	case err == nil:
		answer(w, http.StatusOK, result, nil)
	case errors.Is(err, ErrBadRequest):
		answer(w, http.StatusBadRequest, nil, err)
	case errors.Is(err, ErrRefused):
		answer(w, http.StatusConflict, result, err)
	default:
		answer(w, http.StatusInternalServerError, result, err)
	}
}

func strictJSON(data []byte, into any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(into); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return ErrBadRequest
	}
	return nil
}

var canonicalUUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func validRequest(req Request) bool {
	return req.Op != "" && canonicalUUID.MatchString(req.ActorUID) && len(validation.IsDNS1123Label(req.Atespace)) == 0
}

func answer(w http.ResponseWriter, status int, result any, err error) {
	var a Answer
	if result != nil {
		data, marshalErr := json.Marshal(result)
		if marshalErr != nil {
			status, err = http.StatusInternalServerError, marshalErr
		} else {
			a.Result = data
		}
	}
	if err != nil {
		a.Error = err.Error()
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(a)
}

// trailerStream sends a streamed answer whose trailer reads "complete" only once complete is
// called: a client that does not read it holds a partial stream.
type trailerStream struct {
	w       http.ResponseWriter
	started bool
}

func (s *trailerStream) start() {
	if !s.started {
		s.w.Header().Set("Content-Type", StreamContentType)
		s.w.Header().Set("Trailer", ResultTrailer)
		s.started = true
	}
}

// Write sends nothing for an empty p: an archive writer's first header flushes zero bytes before it
// validates, and starting the answer then would turn the op's later error into an empty 200.
func (s *trailerStream) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	s.start()
	return s.w.Write(p)
}

func (s *trailerStream) complete() {
	s.start()
	s.w.Header().Set(ResultTrailer, "complete")
}
