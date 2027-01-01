package core

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const legionFenceRaiseMessage = "dispatch: a raise of a Legion fence"

const (
	raiseOutcomeRefused = "refused"
	raiseOutcomeInput   = "input"
)

// JudgedRaise counts and logs one raise of project's Legion fence by its outcome.
func (s *Server) JudgedRaise(project, outcome string, attrs ...any) {
	s.LegionFenceRaises.Inc([2]string{"outcome", outcome})
	slog.Info(legionFenceRaiseMessage, append([]any{"project", project, "outcome", outcome}, attrs...)...)
}

// DaemonSessionProject is the project whose Legion daemon actor's credential proves the session
// of, and whether it proves one.
func DaemonSessionProject(actor model.Actor) (string, bool) {
	if !CredentialProvesSession(actor) {
		return "", false
	}
	return strings.CutPrefix(actor.ID, LegionDaemonSessionPrefix)
}

// DaemonWriteProject is the project whose Legion daemon writes with actor's credential, and whether
// a daemon does: one whose session the credential proves, or one that its act names, which acts for
// the session that the credential proves.
func DaemonWriteProject(actor model.Actor) (string, bool) {
	if actor.Credential != nil && actor.Credential.Delegated {
		return strings.CutPrefix(actor.Credential.ActingSession, LegionDaemonSessionPrefix)
	}
	return DaemonSessionProject(actor)
}

type fencedWriteKey struct{}

type fencedWrite struct {
	project     string
	epoch       int64
	refused     atomic.Pointer[legion.StaleEpochError]
	callerEnded atomic.Bool
}

type staleEpochAnsweredKey struct{}

// WithStaleEpochAnswered returns ctx for a request, and answered, which is true once a refusal
// written for that request is STALE_EPOCH. The layer that puts its own refusal in the place of an
// early answer reads it: a deposed daemon learns that it is deposed, whatever its body holds.
func WithStaleEpochAnswered(ctx context.Context) (_ context.Context, answered *atomic.Bool) {
	answered = &atomic.Bool{}
	return context.WithValue(ctx, staleEpochAnsweredKey{}, answered), answered
}

// WithFencedWrite marks ctx as a write that the fence of project let through at epoch.
func WithFencedWrite(ctx context.Context, project string, epoch int64) context.Context {
	return context.WithValue(ctx, fencedWriteKey{}, &fencedWrite{project: project, epoch: epoch})
}

// KeepFenceRefusal keeps refused, the fence's refusal of a transaction of the write that ctx is
// marked as (WithFencedWrite), for FenceRefusal. Work that outlives the request can call it.
func KeepFenceRefusal(ctx context.Context, refused *legion.StaleEpochError) {
	if write, ok := ctx.Value(fencedWriteKey{}).(*fencedWrite); ok {
		write.refused.CompareAndSwap(nil, refused)
	}
}

// FenceRefusal is the first refusal that the fence gave a transaction of the write that ctx is
// marked as, and nil where it refused none. A fence only rises, so the write commits nothing more
// after it. The code that opened the transaction may drop the error: no refusal but this one
// answers the write (WriteError), and a step that can end a write with nothing committed asks for
// it first. It is nil too from the moment that the write's credential is found to have ended
// (ForgetEndedCaller): that refusal then answers the write, and says nothing of a project's fence.
func FenceRefusal(ctx context.Context) error {
	if write, ok := ctx.Value(fencedWriteKey{}).(*fencedWrite); ok && !write.callerEnded.Load() {
		if refused := write.refused.Load(); refused != nil {
			return refused
		}
	}
	return nil
}

// WithFenceRefusalSoFar returns ctx, whose FenceRefusal stays what it is now. A handler answers
// under it where the outcome of its write stands before a record that follows the write, such as
// the sweep of a closed issue's asks: the fence still refuses that record, and the refusal does not
// change the answer.
func WithFenceRefusalSoFar(ctx context.Context) context.Context {
	write, ok := ctx.Value(fencedWriteKey{}).(*fencedWrite)
	if !ok {
		return ctx
	}
	decided := &fencedWrite{project: write.project, epoch: write.epoch}
	decided.refused.Store(write.refused.Load())
	decided.callerEnded.Store(write.callerEnded.Load())
	return context.WithValue(ctx, fencedWriteKey{}, decided)
}

func forgetFenceRefusal(ctx context.Context) {
	if write, ok := ctx.Value(fencedWriteKey{}).(*fencedWrite); ok {
		write.callerEnded.Store(true)
	}
}

func staleAtOwnEpoch(r *http.Request, stale *legion.StaleEpochError) bool {
	if r == nil {
		return false
	}
	own, ok := r.Context().Value(fencedWriteKey{}).(*fencedWrite)
	return ok && own.project == stale.Project && own.epoch == stale.Epoch
}

func writeFenceRefusal(w http.ResponseWriter, r *http.Request, instead apicode.Code) bool {
	if r == nil {
		return false
	}
	if instead == apicode.StaleEpoch {
		if answered, ok := r.Context().Value(staleEpochAnsweredKey{}).(*atomic.Bool); ok {
			answered.Store(true)
		}
		return false
	}
	refused := FenceRefusal(r.Context())
	if refused == nil {
		return false
	}
	w.Header().Del("Retry-After")
	w.Header().Del("WWW-Authenticate")
	WriteError(w, r, apicode.StaleEpoch, staleTransactionMessage(refused))
	return true
}

func staleTransactionMessage(stale error) string {
	return stale.Error() + "; this write's transaction rolled back"
}

func refusesFenceRaiser(_ *Server, r *http.Request, actor model.Actor, _ bool) bool {
	daemon := LegionDaemonSessionPrefix + r.PathValue(CallerKindFactsOf(routing.CallerFenceRaiser).Path)
	return !CredentialProvesSession(actor) || !OwnDaemonCaller(actor, daemon)
}

func (s *Server) refuseFenceRaiser(w http.ResponseWriter, r *http.Request, rule routing.Caller) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	project := r.PathValue(CallerKindFactsOf(rule.Kind).Path)
	s.JudgedRaise(project, raiseOutcomeRefused, "caller", actor.ID, "code", CallerRuleRefusalCode(rule).Name())
	WriteError(w, r, CallerRuleRefusalCode(rule), "only the Legion daemon of "+project+" raises its fence: a credential that proves the session "+
		LegionDaemonSessionPrefix+project+", holds the "+model.ScopeLegionStatus+" scope and does not hold "+model.ScopePerson+
		"; the fence stays as it stood")
}

func (s *Server) refuseFenceInput(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if input := V2Body[PutLegionFenceInput](r); input.Epoch < 1 {
			s.JudgedRaise(r.PathValue("key"), raiseOutcomeInput, "code", apicode.FenceInput.Name())
			WriteError(w, r, apicode.FenceInput, "epoch must be a whole number from 1 to 9223372036854775807")
			return
		}
		handler(w, r)
	}
}

type PutLegionFenceInput struct {
	Epoch fenceEpoch `json:"epoch" required:"true"`
}

type fenceEpoch int64

// UnmarshalJSON reads data, any JSON value, as an epoch: an integer literal that int64 holds and
// that is 1 or more is that epoch, and every other value is 0. It refuses nothing.
func (e *fenceEpoch) UnmarshalJSON(data []byte) error {
	value, err := strconv.ParseInt(string(data), 10, 64)
	if err != nil || value < 1 {
		value = 0
	}
	*e = fenceEpoch(value)
	return nil
}

// JSONSchemaBytes is the schema the OpenAPI emitter writes for the epoch (jsonschema-go's
// RawExposer): an integer of 1 or more. refuseFenceInput holds a value to less than the schema
// says, an integer literal that int64 holds (UnmarshalJSON), so 1.0, 1e0 and a value past
// 9223372036854775807 answer 400 FENCE_INPUT too.
func (fenceEpoch) JSONSchemaBytes() ([]byte, error) {
	return []byte(`{"type":"integer","minimum":1}`), nil
}

// InlineJSONSchema marks the schema to be written where the epoch stands rather than declared
// under a name of its own (jsonschema-go's SchemaInliner): an epoch is an integer, and no client
// imports a name for it.
func (fenceEpoch) InlineJSONSchema() {}
