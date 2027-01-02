package workkit

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/callerkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const LegionFenceRaiseMessage = "dispatch: a raise of a Legion fence"

const (
	RaiseOutcomeRefused = "refused"
	RaiseOutcomeInput   = "input"
)

// DaemonWriteProject is the project whose Legion daemon writes with actor's credential, and whether
// a daemon does: one whose session the credential proves, or one that its act names, which acts for
// the session that the credential proves.
func DaemonWriteProject(actor model.Actor) (string, bool) {
	if actor.Credential != nil && actor.Credential.Delegated {
		return strings.CutPrefix(actor.Credential.ActingSession, sightkit.LegionDaemonSessionPrefix)
	}
	if !callerkit.CredentialProvesSession(actor) {
		return "", false
	}
	return strings.CutPrefix(actor.ID, sightkit.LegionDaemonSessionPrefix)
}

type StaleEpochAnsweredKey struct{}

// WithStaleEpochAnswered returns ctx for a request, and answered, which is true once a refusal
// written for that request is STALE_EPOCH. The layer that puts its own refusal in the place of an
// early answer reads it: a deposed daemon learns that it is deposed, whatever its body holds.
func WithStaleEpochAnswered(ctx context.Context) (_ context.Context, answered *atomic.Bool) {
	answered = &atomic.Bool{}
	return context.WithValue(ctx, StaleEpochAnsweredKey{}, answered), answered
}

// KeepFenceRefusal keeps refused, the fence's refusal of a transaction of the write that ctx is
// marked as (WithFencedWrite), for FenceRefusal. Work that outlives the request can call it.
func KeepFenceRefusal(ctx context.Context, refused *legion.StaleEpochError) {
	if write, ok := ctx.Value(sightkit.FencedWriteKey{}).(*sightkit.FencedWrite); ok {
		write.Refused.CompareAndSwap(nil, refused)
	}
}

// FenceRefusal is the first refusal that the fence gave a transaction of the write that ctx is
// marked as, and nil where it refused none. A fence only rises, so the write commits nothing more
// after it. The code that opened the transaction may drop the error: no refusal but this one
// answers the write (WriteError), and a step that can end a write with nothing committed asks for
// it first. It is nil too from the moment that the write's credential is found to have ended
// (ForgetEndedCaller): that refusal then answers the write, and says nothing of a project's fence.
func FenceRefusal(ctx context.Context) error {
	if write, ok := ctx.Value(sightkit.FencedWriteKey{}).(*sightkit.FencedWrite); ok && !write.CallerEnded.Load() {
		if refused := write.Refused.Load(); refused != nil {
			return refused
		}
	}
	return nil
}

// WithFenceRefusalSoFar returns ctx, whose FenceRefusal stays what it is now. A handler answers
// under it where the outcome of its write stands before a record that follows the write: the fence
// still refuses that record, and the refusal does not change the answer.
func WithFenceRefusalSoFar(ctx context.Context) context.Context {
	write, ok := ctx.Value(sightkit.FencedWriteKey{}).(*sightkit.FencedWrite)
	if !ok {
		return ctx
	}
	decided := &sightkit.FencedWrite{Project: write.Project, Epoch: write.Epoch}
	decided.Refused.Store(write.Refused.Load())
	decided.CallerEnded.Store(write.CallerEnded.Load())
	return context.WithValue(ctx, sightkit.FencedWriteKey{}, decided)
}

func StaleAtOwnEpoch(r *http.Request, stale *legion.StaleEpochError) bool {
	if r == nil {
		return false
	}
	own, ok := r.Context().Value(sightkit.FencedWriteKey{}).(*sightkit.FencedWrite)
	return ok && own.Project == stale.Project && own.Epoch == stale.Epoch
}

func StaleTransactionMessage(stale error) string {
	return stale.Error() + "; this write's transaction rolled back"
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
