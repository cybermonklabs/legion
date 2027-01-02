package wirekit

import (
	"bytes"
	"context"

	"encoding/json"

	"io"

	"net/http"

	"os"
	"regexp"
	"slices"
	"strconv"

	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	KeyedAnswerKept = 1 << 20

	KeyedBodyMax     = MaxArtifactBlobSize + 1<<20
	KeyedBookkeeping = 10 * time.Second
)

var RequestKeyPattern = regexp.MustCompile(contracts.IdempotencyKeyPattern)

var ErrRequestKeyTakenOver = &apicode.Refused{Code: apicode.KeyInFlight, RetryAfter: 1,
	Message: "another attempt under this " + contracts.IdempotencyKeyHeader +
		" took the request over before this one ended: ask again under the same key"}

var ReplayKeptMembers = []string{"advice", "ask_waiting_on", "lost", "duplicate", "people", "under"}

type RequestKeyClaim struct {
	Login      string    `json:"-" dispatch:"private"`
	Key        string    `json:"-" dispatch:"private"`
	Logical    string    `json:"-" dispatch:"private"`
	Generation string    `json:"-" dispatch:"private"`
	Attempt    int       `json:"-" dispatch:"private"`
	CreatedAt  time.Time `json:"-" dispatch:"private"`
}

type RequestKeyClaimKey struct{}

type DropKeyedAnswerKey struct{}

func DropKeyedAnswer(ctx context.Context) {
	if drop, ok := ctx.Value(DropKeyedAnswerKey{}).(*atomic.Bool); ok {
		drop.Store(true)
	}
}

type ReadCheckPassedKey struct{}

// MarkReadCheckPassed records that the request may see the resource its answer describes.
func MarkReadCheckPassed(ctx context.Context) {
	if passed, ok := ctx.Value(ReadCheckPassedKey{}).(*atomic.Bool); ok {
		passed.Store(true)
	}
}

type ResolvedCallerKey struct{}

type ResolvedCaller struct {
	Actor model.Actor `json:"-" dispatch:"private"`
	Human bool        `json:"-" dispatch:"private"`
	Err   error       `json:"-" dispatch:"private"`
}

func ResolvedActor(ctx context.Context) (model.Actor, bool) {
	caller, found := ctx.Value(ResolvedCallerKey{}).(ResolvedCaller)
	return caller.Actor, found && caller.Err == nil
}

func ResolvedCredential(ctx context.Context) *model.Credential {
	actor, ok := ResolvedActor(ctx)
	if !ok {
		return nil
	}
	return actor.Credential
}

type ParsedRequestKey struct {
	Logical string `json:"-" dispatch:"private"`
	Wire    string `json:"-" dispatch:"private"`
}

func (key ParsedRequestKey) Echo(w http.ResponseWriter) {
	w.Header().Set(contracts.IdempotencyKeyHeader, key.Wire)
}

const ServiceLoginPrefix = "service:"

type KeyedBody struct {
	Head  []byte   `json:"-" dispatch:"private"`
	Spill *os.File `json:"-" dispatch:"private"`
	Size  int64    `json:"-" dispatch:"private"`
}

func (b *KeyedBody) Reader() (io.Reader, error) {
	if b.Spill == nil {
		return bytes.NewReader(b.Head), nil
	}
	if _, err := b.Spill.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return io.MultiReader(bytes.NewReader(b.Head), b.Spill), nil
}

func (b *KeyedBody) Close() {
	if b == nil || b.Spill == nil {
		return
	}
	name := b.Spill.Name()
	_ = b.Spill.Close()
	_ = os.Remove(name)
}

type FilePickerUpload struct {
	ArtifactID string `json:"-" dispatch:"private"`
	Version    int    `json:"-" dispatch:"private"`
}

// NameSteps adds the invocation's other steps to a refusal's body.
type NameSteps func(*http.Request, http.Header, []byte) ([]byte, bool)

type KeyState int

const (
	KeyExpired KeyState = iota
	KeyReused
	KeyRecovered
	KeyAnswered
	KeyInFlight
	KeyCommitted
	KeyAbandoned
)

// KeptCut is the answer that a repeat gives where a cut of the kept answer stored gives cut: cut, and then the white
// space that ends stored, which the encoder of a cut leaves out, so that the repeat's end does not tell that it was
// cut.
func KeptCut(stored, cut []byte) []byte {
	if bytes.Equal(cut, stored) {
		return cut
	}
	return slices.Concat(cut, stored[len(bytes.TrimRight(stored, " \t\r\n")):])
}

// OutlivingTheClient is a context that a caller who leaves doesn't end. It ends where the server
// refused the request's body.
func OutlivingTheClient(r *http.Request) context.Context {
	if _, keyed := r.Context().Value(RequestKeyClaimKey{}).(RequestKeyClaim); keyed {
		return r.Context()
	}
	if BodyRefused(context.Cause(r.Context())) {
		return r.Context()
	}
	return context.WithoutCancel(r.Context())
}

func KeptRefusalCode(body []byte) string {
	var refusal apirefusal.ErrorBody
	if json.Unmarshal(body, &refusal) != nil {
		return ""
	}
	return refusal.Code
}

const requestKeyAgentToken = "agent-token"

type OutsideWriteMayStandKey struct{}

func OutsideWriteMayStand(ctx context.Context) {
	if stands, ok := ctx.Value(OutsideWriteMayStandKey{}).(*atomic.Bool); ok {
		stands.Store(true)
	}
}

// AnswerTakesPointKey is the context key under which a keyed request holds what AnswerTakesPoint said last.
type AnswerTakesPointKey struct{}

// AnswerTakesPoint says whether the answer of the keyed request of ctx takes the place of the key's recovery point. The
// statement that stores the answer then leaves PointOutside there, and until it runs the point stays.
func AnswerTakesPoint(ctx context.Context, takes bool) {
	if said, ok := ctx.Value(AnswerTakesPointKey{}).(*atomic.Bool); ok {
		said.Store(takes)
	}
}

const PointOutside = "outside"

// PointUnsettled is the member of a recovery point that holds the answer of a write without what a step after its commit
// gives, beside the point of the route where it has one. A repeat answers from it only where the process ended before that
// step did.
const PointUnsettled = "unsettled_answer"

func RequestKeyLogin(actor model.Actor, human bool) string {
	switch {
	case human:
		return model.CanonicalLogin(actor.ID)
	case actor.Credential != nil && actor.Credential.Delegated:
		return "delegation:" + strconv.Quote(actor.Credential.Session) + ":" + strconv.Quote(actor.Credential.ActingSession)
	case actor.Credential != nil && actor.Credential.ResultsOnly && actor.Credential.CI != nil:
		return "ci-run:" + actor.Credential.CI.Repository + "#" + strconv.FormatInt(actor.Credential.CI.CheckRun, 10)
	case actor.Owner != nil:
		return model.CanonicalLogin(*actor.Owner)
	case actor.Service != nil:
		return ServiceLoginPrefix + *actor.Service
	default:
		return requestKeyAgentToken
	}
}

const StoredOwnRefusal = StoredSuccessorValue + "own refusal"

const StoredWriter = StoredSuccessorValue + "writer"

type KeySettlement struct {
	KeepsAnswer, AnsweredBeforeReadCheck, OutsideMayStand, TakesPoint, NeedsPoint bool
}
