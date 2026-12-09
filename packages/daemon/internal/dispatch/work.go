package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// The canonical-work routes are Dispatch's /api/v2 alone. No /api/v1 path serves them, and no
// method here falls back to one: a Dispatch without a route answers its router's 404, which a
// capability read reads as no entry and a write or a read returns as the refusal it is.

// workCapabilitiesPath is the route of Dispatch's canonical-work capability.
const workCapabilitiesPath = "/api/v2/work-capabilities"

// WorkCapabilities reads GET /api/v2/work-capabilities, Dispatch's canonical-work protocol and
// entry setting, and answers the entry it grants. It grants entry only where Dispatch answered
// 200 with one JSON object whose protocol_version is WorkProtocolVersion and whose enabled is
// true. Any other answer grants none and names why (WorkEntry.Unavailable): a read that got no
// answer, an answer other than 200, a body that is not one JSON object, an object missing either
// member, another protocol version, and entry off. It is a request over the network, bounded by
// the client's timeout, so its caller reads it with no store transaction open; a member Dispatch
// adds later is not read.
func (c *HTTPClient) WorkCapabilities(ctx context.Context) WorkEntry {
	status, payload, err := c.callKeyed(ctx, http.MethodGet, workCapabilitiesPath, "", nil, true)
	if err != nil {
		var refusal *Error
		switch {
		case errors.As(err, &refusal):
			return workUnavailable(WorkEntryNotOK, "Dispatch answered "+refusalName(refusal)+": "+refusal.Message)
		case errors.Is(err, ErrStoredFile):
			return workUnavailable(WorkEntryMalformed, err.Error())
		}
		return workUnavailable(WorkEntryNoAnswer, err.Error())
	}
	if status != http.StatusOK {
		return workUnavailable(WorkEntryNotOK, "Dispatch answered "+strconv.Itoa(status)+", not 200")
	}
	// A pointer, so that a body of JSON null, which decodes into nothing, reads as no object.
	var answer *workCapabilitiesResponse
	if err := json.Unmarshal(payload, &answer); err != nil {
		return workUnavailable(WorkEntryMalformed, "the answer is not the capability object: "+err.Error())
	}
	if answer == nil {
		return workUnavailable(WorkEntryMalformed, "the answer is JSON null, not the capability object")
	}
	var missing []string
	if answer.ProtocolVersion == nil {
		missing = append(missing, "protocol_version")
	}
	if answer.Enabled == nil {
		missing = append(missing, "enabled")
	}
	if len(missing) > 0 {
		return workUnavailable(WorkEntryMissingMember, "the answer names no "+strings.Join(missing, " and no "))
	}
	if *answer.ProtocolVersion != WorkProtocolVersion {
		return workUnavailable(WorkEntryIncompatible,
			fmt.Sprintf("Dispatch speaks protocol_version %d, and this daemon speaks %d", *answer.ProtocolVersion, WorkProtocolVersion))
	}
	if !*answer.Enabled {
		return workUnavailable(WorkEntryDisabled, "Dispatch's canonical-work entry setting is off (enabled false)")
	}
	return WorkEntry{granted: true}
}

func workUnavailable(reason WorkUnavailableReason, detail string) WorkEntry {
	return WorkEntry{why: WorkUnavailable{Reason: reason, Detail: detail}}
}

// IssueWork reads GET /api/v2/issues/{key}/work: the issue's canonical control state as Dispatch
// holds it now (the type IssueWork). Dispatch answers 404 WORK_NOT_FOUND for an issue, an
// original or a referenced destination the credential cannot see, which passes through as its
// *Error.
func (c *HTTPClient) IssueWork(ctx context.Context, key string) (IssueWork, error) {
	var view IssueWork
	if err := c.request(ctx, http.MethodGet, "/api/v2/issues/"+url.PathEscape(key)+"/work", nil, &view); err != nil {
		return IssueWork{}, err
	}
	return view, nil
}

// WorkOperation reads GET /api/v2/work-operations/{operation}: the durable decision on the
// operation, pending, committed or refused, with its receipt, after the HTTP key of its
// write has expired or the write's answer was lost. Dispatch serves it while entry is off. The
// operation id is opaque, any nonblank text and not only a UUID, and goes on the path escaped as
// one segment; a blank one sends nothing. A refusal of Dispatch's passes through as its *Error:
// 404 WORK_NOT_FOUND for an operation it does not hold, and 403 WORK_UNAUTHORIZED for a caller
// that is neither its writer nor one of its participants.
func (c *HTTPClient) WorkOperation(ctx context.Context, operation string) (WorkReceipt, error) {
	if strings.TrimSpace(operation) == "" {
		return WorkReceipt{}, errors.New("read a Dispatch work operation: no operation id is named")
	}
	var receipt WorkReceipt
	if err := c.request(ctx, http.MethodGet, "/api/v2/work-operations/"+url.PathEscape(operation), nil, &receipt); err != nil {
		return WorkReceipt{}, err
	}
	return receipt, nil
}

// PostWorkSelection writes selection through POST /api/v2/work-selections under requestKey, the
// caller's HTTP Idempotency-Key (IdempotencyKeyHeader), and answers the receipt as workAnswer
// reads it. The body names no actor: the credential proves the session that writes.
//
// The same requestKey replays the answer Dispatch stored for it, less the entries the caller
// cannot see, a 202 among them after another key completed the operation; a fresh key over the
// same body makes Dispatch evaluate the same pending operation again. Dispatch refuses a write
// with its {code, error} envelope, which is the client's *Error: 409 CANONICAL_WORKFLOWS_DISABLED
// while entry is off, with nothing changed. Its caller guards it with WorkGuard.
func (c *HTTPClient) PostWorkSelection(ctx context.Context, requestKey string, selection WorkSelection) (WorkReceipt, error) {
	if selection.SelectedVersions == nil {
		selection.SelectedVersions = []WorkSourceVersion{}
	}
	return c.writeWork(ctx, "/api/v2/work-selections", requestKey, selection)
}

// PostWorkReservation writes reservation, a reservation change of the original workID or an
// acknowledgement of a pending operation, through POST /api/v2/work/{id}/reservations under
// requestKey, as PostWorkSelection writes. workID is a canonical UUID, escaped on the path.
func (c *HTTPClient) PostWorkReservation(ctx context.Context, requestKey, workID string, reservation WorkReservation) (WorkReceipt, error) {
	return c.writeWork(ctx, "/api/v2/work/"+url.PathEscape(workID)+"/reservations", requestKey, reservation)
}

// PostWorkTransition writes transition, a change of the original workID's manager, containing
// workflow or allocation, each one it names, or a disposition it prepares for the selection
// writer, through POST /api/v2/work/{id}/transitions under requestKey, as PostWorkSelection
// writes.
func (c *HTTPClient) PostWorkTransition(ctx context.Context, requestKey, workID string, transition WorkTransition) (WorkReceipt, error) {
	return c.writeWork(ctx, "/api/v2/work/"+url.PathEscape(workID)+"/transitions", requestKey, transition)
}

// writeWork sends body, one canonical-work write, as POST path under requestKey, and answers its
// receipt (workAnswer). An empty key sends nothing: with none the client could not tell the keyed
// layer's answer from any other 2xx (callKeyed).
func (c *HTTPClient) writeWork(ctx context.Context, path, requestKey string, body any) (WorkReceipt, error) {
	if requestKey == "" {
		return WorkReceipt{}, fmt.Errorf("write Dispatch POST %s: a canonical-work write names its %s", path, IdempotencyKeyHeader)
	}
	var receipt WorkReceipt
	status, err := c.requestKeyed(ctx, http.MethodPost, path, requestKey, body, &receipt)
	if err != nil {
		return WorkReceipt{}, err
	}
	return workAnswer(http.MethodPost+" "+path, status, receipt)
}

// workAnswer is the receipt of a canonical-work write that Dispatch answered with status, a 2xx,
// read by that status: 200 is a committed operation and 202 a pending one, and the receipt must
// name the same state. Any other 2xx, or a receipt naming another state, is an error. So a write
// that answers a nil error answers a receipt that is WorkCommitted or WorkPending as Dispatch
// answered it, and a nil error alone never reads as committed.
func workAnswer(request string, status int, receipt WorkReceipt) (WorkReceipt, error) {
	var want WorkStatus
	switch status {
	case http.StatusOK:
		want = WorkCommitted
	case http.StatusAccepted:
		want = WorkPending
	default:
		return WorkReceipt{}, fmt.Errorf("Dispatch answered %s with %d, which is neither 200, a committed operation, nor 202, a pending one", request, status)
	}
	if receipt.Status != want {
		return WorkReceipt{}, fmt.Errorf("Dispatch answered %s with %d and a receipt whose status is %q, not %q", request, status, receipt.Status, want)
	}
	return receipt, nil
}

// CanonicalWork is the Dispatch surface WorkGuard reads and writes through: *HTTPClient.
type CanonicalWork interface {
	WorkCapabilities(ctx context.Context) WorkEntry
	PostWorkSelection(ctx context.Context, requestKey string, selection WorkSelection) (WorkReceipt, error)
	PostWorkReservation(ctx context.Context, requestKey, workID string, reservation WorkReservation) (WorkReceipt, error)
	PostWorkTransition(ctx context.Context, requestKey, workID string, transition WorkTransition) (WorkReceipt, error)
}

var _ CanonicalWork = (*HTTPClient)(nil)

// WorkGuard is the source daemon's guard of each canonical-work write. Before each write it reads
// Dispatch's capability (CanonicalWork.WorkCapabilities), and it sends the write only where that
// read grants entry. Where the read grants none, it sends nothing and answers the read's
// *WorkUnavailable, which its caller holds as a wait and ends by calling again: an unavailable
// read is no permission to activate work. Its caller calls it with no store transaction open,
// since it reads Dispatch over the network. It decides nothing else: what to write, and when, are
// its caller's. Make one with NewWorkGuard.
type WorkGuard struct {
	work CanonicalWork
}

// NewWorkGuard is the guard of the writes work sends.
func NewWorkGuard(work CanonicalWork) WorkGuard { return WorkGuard{work: work} }

// Select sends selection through CanonicalWork.PostWorkSelection where Dispatch grants entry.
func (g WorkGuard) Select(ctx context.Context, requestKey string, selection WorkSelection) (WorkReceipt, error) {
	if err := g.entry(ctx); err != nil {
		return WorkReceipt{}, err
	}
	return g.work.PostWorkSelection(ctx, requestKey, selection)
}

// Reserve sends reservation through CanonicalWork.PostWorkReservation where Dispatch grants entry.
func (g WorkGuard) Reserve(ctx context.Context, requestKey, workID string, reservation WorkReservation) (WorkReceipt, error) {
	if err := g.entry(ctx); err != nil {
		return WorkReceipt{}, err
	}
	return g.work.PostWorkReservation(ctx, requestKey, workID, reservation)
}

// Transition sends transition through CanonicalWork.PostWorkTransition where Dispatch grants entry.
func (g WorkGuard) Transition(ctx context.Context, requestKey, workID string, transition WorkTransition) (WorkReceipt, error) {
	if err := g.entry(ctx); err != nil {
		return WorkReceipt{}, err
	}
	return g.work.PostWorkTransition(ctx, requestKey, workID, transition)
}

// entry is nil where a fresh capability read grants entry, and else why it grants none.
func (g WorkGuard) entry(ctx context.Context) error {
	if entry := g.work.WorkCapabilities(ctx); !entry.Granted() {
		return entry.Unavailable()
	}
	return nil
}
