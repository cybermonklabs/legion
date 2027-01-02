package bus

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ControllerDeliveryEpochHeader names the recipient's membership generation at admission.
const ControllerDeliveryEpochHeader = "Envoy-Controller-Delivery-Epoch"

const (
	ControllerDeliveryRoutine   = contracts.ControllerDeliveryRoutine
	ControllerDeliverySearch    = contracts.ControllerDeliverySearch
	ControllerDeliveryArchitect = contracts.ControllerDeliveryArchitect
)

// RequiresControllerDeliveryClass identifies Dispatch copies addressed to one session.
// Controller feeds use their own exact role and receipt protocol.
func RequiresControllerDeliveryClass(subject string, item contracts.Envelope) bool {
	if item.Source != "dispatch" {
		return false
	}
	if !controllerDeliverySessionSubject(subject) {
		return false
	}
	_, feed := ControllerFeedOf(item)
	return !feed
}

func controllerDeliverySessionSubject(subject string) bool {
	form, perSession := contracts.PerSessionFormOf(subject)
	return strings.HasPrefix(subject, contracts.AgentTopicPrefix) ||
		strings.HasPrefix(subject, native.SessionMailboxPrefix) ||
		strings.HasPrefix(subject, native.SessionLivePrefix) ||
		perSession && form.Kind == contracts.PerSessionFormDispatch
}

// ControllerDeliveryClassError identifies the producer of a refused copy.
func ControllerDeliveryClassError(subject string, item contracts.Envelope) error {
	return fmt.Errorf("controller delivery classification %q refused from source %q session %q event %q to %q",
		item.DispatchDeliveryClass(), item.Source, item.SourceSession, item.EventID, subject)
}

func marshalDeliveryEnvelope(subject string, item contracts.Envelope) ([]byte, error) {
	if err := validateDeliveryClass(subject, item); err != nil {
		return nil, err
	}
	return json.Marshal(item.ForBroker())
}

func validateDeliveryClass(subject string, item contracts.Envelope) error {
	if err := item.ValidateDispatchDeliveryClass(); err != nil {
		return errors.Join(ControllerDeliveryClassError(subject, item), err)
	}
	if RequiresControllerDeliveryClass(subject, item) {
		switch item.DispatchDeliveryClass() {
		case contracts.ControllerDeliveryDeliberate, ControllerDeliveryRoutine, ControllerDeliverySearch, ControllerDeliveryArchitect:
		default:
			return ControllerDeliveryClassError(subject, item)
		}
	}
	return nil
}

// ControllerDeliveryDuplicates carries proof of a prior commit with the same message ID and epoch.
const ControllerDeliveryDuplicates = KeptTopicPrefix + "delivery-duplicate."

const (
	ControllerDeliveryStateOperation         = "state"
	ControllerDeliveryReserveOperation       = "reserve"
	ControllerDeliveryFinishOperation        = "finish"
	ControllerDeliveryBeginClaimOperation    = "begin-claim"
	ControllerDeliveryPendingClaimsOperation = "pending-claims"
	ControllerDeliveryCompleteOperation      = "complete-claim"
)

// ControllerProjectionInstallOperationPrefix addresses one worker's install-projection under
// ControllerProjectionOperatorPrefix by its process ID.
const ControllerProjectionInstallOperationPrefix = "install-projection-"

// ControllerProjectionVerifyOperationPrefix addresses one worker's verify-projection under
// ControllerProjectionOperatorPrefix by its process ID.
const ControllerProjectionVerifyOperationPrefix = "verify-projection-"

// ControllerProjectionHeldWorkersOperation asks, under ControllerProjectionOperatorPrefix, every worker
// that runs with the outbox hold setting on for its process ID. Each such worker answers, so the asker
// collects the answers for a while; it is no queue group.
const ControllerProjectionHeldWorkersOperation = "held-workers"

// ControllerProjectionOperatorSubjects lists every subject the cutover operator sends for the held
// worker workerID: the held-workers request, and the install, verify and release requests to workerID.
func ControllerProjectionOperatorSubjects(workerID string) []string {
	return []string{
		ControllerProjectionOperatorPrefix + ControllerProjectionHeldWorkersOperation,
		ControllerProjectionOperatorPrefix + ControllerProjectionInstallOperationPrefix + workerID,
		ControllerProjectionOperatorPrefix + ControllerProjectionVerifyOperationPrefix + workerID,
		ControllerProjectionOperatorPrefix + WorkerOutboxReleaseOperationPrefix + workerID,
	}
}

// ControllerProjectionHeldWorker is one held worker's answer to ControllerProjectionHeldWorkersOperation.
// Released reports that the worker's outbox is released, and Witness is then the release request
// that released it; Witness is nil while the outbox is held.
type ControllerProjectionHeldWorker struct {
	WorkerID string                      `json:"worker_id"`
	Released bool                        `json:"released"`
	Witness  *WorkerOutboxReleaseRequest `json:"witness,omitempty"`
}

// ControllerProjectionWitnessRequest is the body of the install-projection and verify-projection
// requests. Project is the Dispatch project key whose controller role's holder the answer names as
// the release witness (ControllerProjectionWitnessRole), and the answer names Project again.
type ControllerProjectionWitnessRequest struct {
	Project string `json:"project"`
}

var controllerProjectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

// ControllerProjectionWitnessRole is the controller role whose holder witnesses the outbox release
// for the Dispatch project key project. It refuses a value that is not a whole project key
// (contracts.ProjectKeyPattern).
func ControllerProjectionWitnessRole(project string) (string, error) {
	if !controllerProjectKey.MatchString(project) {
		return "", fmt.Errorf("the controller project %q is not a Dispatch project key: %s", project, contracts.ProjectKeyRule)
	}
	return contracts.ControllerRoleToken(strings.ToLower(project)), nil
}

// ErrOutboxReleaseMoved answers a release sent on the old subject under ControllerDeliveryServicePrefix.
var ErrOutboxReleaseMoved = errors.New("release-outbox moved to " + ControllerProjectionOperatorPrefix + "; only the cutover operator may release")

// ControllerProjectionInstallReceipt names the worker that replaced the controller memberships, the
// sessions whose membership changed and the digest of the memberships it left. Project is the
// requested Dispatch project key, and Witness the state of the holder of its controller role after the
// install; it is nil when that role has no holder.
type ControllerProjectionInstallReceipt struct {
	WorkerID         string                      `json:"worker_id"`
	Project          string                      `json:"project"`
	ChangedSessions  []string                    `json:"changed_sessions"`
	MembershipDigest string                      `json:"membership_digest"`
	Witness          *WorkerOutboxReleaseRequest `json:"witness,omitempty"`
}

// ControllerProjectionVerification compares the digest of a fresh census of the role bucket with the
// digest of the stored controller memberships, and counts the pending claim changes. WorkerID names
// the process that answered, and Project the requested Dispatch project key. Witness is the release
// request that carries the current state of the holder of that project's controller role in the
// census (ControllerProjectionWitnessRole); it is nil when that role has no holder.
type ControllerProjectionVerification struct {
	WorkerID            string                      `json:"worker_id"`
	Project             string                      `json:"project"`
	CensusDigest        string                      `json:"census_digest"`
	MembershipDigest    string                      `json:"membership_digest"`
	PendingClaimChanges int                         `json:"pending_claim_changes"`
	Witness             *WorkerOutboxReleaseRequest `json:"witness,omitempty"`
}

// ErrAutomaticDeliveryIneligible reports that a session currently holds a controller role.
var ErrAutomaticDeliveryIneligible = errors.New("the recipient holds a controller role")

// ErrAutomaticDeliveryNotStarted marks a failure before the automatic effect was sent.
var ErrAutomaticDeliveryNotStarted = errors.New("automatic delivery was not sent")

// ControllerDeliveryStateRequest looks up the generation of an exact recipient session.
type ControllerDeliveryStateRequest struct {
	SessionID string `json:"session_id"`
}

// WorkerOutboxReleaseRequest carries the membership witness checked before starting a held outbox.
type WorkerOutboxReleaseRequest struct {
	SessionID string                               `json:"session_id"`
	Expected  listenerwire.ControllerDeliveryState `json:"expected"`
}

// WorkerOutboxReleaseReceipt identifies the process and state at its first successful release.
type WorkerOutboxReleaseReceipt struct {
	WorkerID        string                               `json:"worker_id"`
	State           listenerwire.ControllerDeliveryState `json:"state"`
	AlreadyReleased bool                                 `json:"already_released"`
}

// ControllerDeliveryReserveRequest requests permission to write against a known recipient generation.
type ControllerDeliveryReserveRequest struct {
	SessionID string         `json:"session_id"`
	Epoch     uint64         `json:"epoch"`
	Permit    DeliveryPermit `json:"permit"`
}

// ControllerDeliveryFinishRequest records an observed terminal broker result.
type ControllerDeliveryFinishRequest struct {
	Permit DeliveryPermit       `json:"permit"`
	Result DeliveryPermitResult `json:"result"`
}

// ControllerDeliveryCompleteRequest reports the holder proved by the fixed claim compare-and-set.
type ControllerDeliveryCompleteRequest struct {
	Role           string `json:"role"`
	OperationID    string `json:"operation_id"`
	ObservedHolder string `json:"observed_holder"`
}

// ControllerDeliveryRequest invokes a typed operation on the durable reservation authority.
func ControllerDeliveryRequest[T any](ctx context.Context, client *Client, operation string, request any) (T, error) {
	answer, err := client.CallControllerDelivery(ctx, operation, request)
	return decodeControllerDeliveryAnswer[T](operation, answer, err)
}

// ControllerProjectionRequest sends one cutover operator request to
// ControllerProjectionOperatorPrefix+operation, with a reply under ControllerProjectionReplyPrefix,
// once, and decodes its answer as ControllerDeliveryRequest does.
func ControllerProjectionRequest[T any](ctx context.Context, client *Client, operation string, request any) (T, error) {
	answer, err := client.RequestControllerDeliveryRPC(ctx, ControllerProjectionOperatorPrefix+operation, ControllerProjectionReplyPrefix, request)
	return decodeControllerDeliveryAnswer[T](operation, answer, err)
}

func decodeControllerDeliveryAnswer[T any](operation string, answer ControllerDeliveryAnswer, err error) (T, error) {
	var result T
	if err != nil {
		return result, err
	}
	if answer.Error != "" {
		if answer.Code == "ineligible" {
			return result, fmt.Errorf("%w: %s", ErrAutomaticDeliveryIneligible, answer.Error)
		}
		return result, fmt.Errorf("controller delivery %s: %s", operation, answer.Error)
	}
	if err := json.Unmarshal(answer.Value, &result); err != nil {
		return result, fmt.Errorf("decode controller delivery %s value: %w", operation, err)
	}
	return result, nil
}

// ControllerDeliveryState reads the recipient's current durable controller membership.
func (c *Client) ControllerDeliveryState(ctx context.Context, session string) (listenerwire.ControllerDeliveryState, error) {
	return ControllerDeliveryRequest[listenerwire.ControllerDeliveryState](ctx, c, ControllerDeliveryStateOperation, ControllerDeliveryStateRequest{SessionID: session})
}

// FinishControllerDelivery records a broker result before a waiting claim can proceed.
func (c *Client) FinishControllerDelivery(ctx context.Context, permit DeliveryPermit, result DeliveryPermitResult) error {
	_, err := ControllerDeliveryRequest[struct{}](ctx, c, ControllerDeliveryFinishOperation, ControllerDeliveryFinishRequest{Permit: permit, Result: result})
	return err
}

// StoreAutomaticDelivery reserves and commits a session-bound effect before releasing the claim.
func (c *Client) StoreAutomaticDelivery(ctx context.Context, session string, effect nats.Msg) (StoredAck, error) {
	return c.storeAutomaticDelivery(ctx, session, effect, false, nil, time.Time{}, nil)
}

func (c *Client) storeAutomaticDelivery(ctx context.Context, session string, effect nats.Msg, epochMessageID bool, fit func(*nats.Msg) error, forwardDeadline time.Time, beforePublish func() error) (StoredAck, error) {
	admission := ctx
	if !forwardDeadline.IsZero() {
		var cancel context.CancelFunc
		admission, cancel = context.WithDeadline(ctx, forwardDeadline)
		defer cancel()
	}
	state, err := c.ControllerDeliveryState(admission, session)
	if err != nil {
		return StoredAck{}, fmt.Errorf("%w: %w", ErrAutomaticDeliveryNotStarted, err)
	}
	if state.Controller {
		return StoredAck{}, ErrAutomaticDeliveryIneligible
	}
	if state.Epoch == 0 || state.Pending {
		return StoredAck{}, fmt.Errorf("%w: %w: the recipient's delivery epoch is not ready", ErrAutomaticDeliveryNotStarted, ErrDeliveryPermitLost)
	}
	permit, err := c.PrepareDeliveryPermit(admission, uuid.NewString())
	if err != nil {
		return StoredAck{}, fmt.Errorf("%w: %w", ErrAutomaticDeliveryNotStarted, err)
	}
	_, err = ControllerDeliveryRequest[struct{}](admission, c, ControllerDeliveryReserveOperation, ControllerDeliveryReserveRequest{
		SessionID: session, Epoch: state.Epoch, Permit: permit,
	})
	if err != nil {
		record, cancel := context.WithTimeout(context.WithoutCancel(ctx), PublishBound)
		defer cancel()
		if result, resolveErr := c.ResolveDeliveryPermit(record, permit); resolveErr == nil {
			_ = c.FinishControllerDelivery(record, permit, result)
		}
		return StoredAck{}, fmt.Errorf("%w: %w", ErrAutomaticDeliveryNotStarted, err)
	}
	effect.Header = maps.Clone(effect.Header)
	if effect.Header == nil {
		effect.Header = make(nats.Header)
	}
	epoch := strconv.FormatUint(state.Epoch, 10)
	effect.Header.Set(ControllerDeliveryEpochHeader, epoch)
	if messageID := effect.Header.Get(nats.MsgIdHdr); epochMessageID && messageID != "" {
		effect.Header.Set(nats.MsgIdHdr, messageID+":epoch:"+epoch)
	}
	duplicate := automaticDeliveryDuplicate(session, effect)
	ack, sendErr := c.commitDeliveryPermit(ctx, permit, effect, duplicate, fit, forwardDeadline, beforePublish)
	record, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*PublishBound)
	defer cancel()
	result := DeliveryPermitCommitted
	if sendErr != nil {
		result, err = c.ResolveDeliveryPermit(record, permit)
		if err != nil {
			return StoredAck{}, errors.Join(ErrUnacknowledged, sendErr, err)
		}
		if result == DeliveryPermitCommitted {
			ack, sendErr = c.readCommittedDelivery(record, permit, effect)
		}
	}
	if err := c.FinishControllerDelivery(record, permit, result); err != nil {
		c.log().Warn("controller delivery reservation awaits settlement", "permit", permit.ID, "error", err)
	}
	if result == DeliveryPermitCanceled && errors.Is(sendErr, ErrUnacknowledged) {
		sendErr = canceledAfter(sendErr)
	}
	if result == DeliveryPermitCanceled && duplicate != "" {
		sequence, marked, err := c.markedEffect(record, duplicate, permit)
		if err == nil && marked {
			ack, sendErr = c.readDeliveryEffect(record, sequence, effect, true)
		} else if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
			sendErr = errors.Join(ErrUnacknowledged, sendErr, err)
		} else if StoredByAnotherWrite(sendErr) {
			ack, sendErr = c.readStoredDuplicate(record, session, effect, sendErr)
		}
	}
	if result == DeliveryPermitCanceled && errors.Is(sendErr, ErrDeliveryPermitLost) {
		current, err := c.ControllerDeliveryState(record, session)
		if err == nil && current.Controller {
			sendErr = errors.Join(ErrAutomaticDeliveryIneligible, sendErr)
		}
	}
	return ack, sendErr
}

func automaticDeliveryDuplicate(session string, effect nats.Msg) string {
	messageID := effect.Header.Get(nats.MsgIdHdr)
	if messageID == "" {
		return ""
	}
	key, _ := json.Marshal([]string{session, effect.Subject, effect.Header.Get(ControllerDeliveryEpochHeader), messageID})
	return fmt.Sprintf("%s%x", ControllerDeliveryDuplicates, sha256.Sum256(key))
}

type permitCanceledError struct {
	cause  error
	denied error
}

func canceledAfter(sendErr error) error {
	canceled := &permitCanceledError{cause: sendErr}
	if denied := (*publishDenied)(nil); errors.As(sendErr, &denied) {
		canceled.denied = denied
	}
	return canceled
}

func (e *permitCanceledError) Error() string {
	return fmt.Sprintf("%v: canceled after %v", ErrDeliveryPermitLost, e.cause)
}

func (e *permitCanceledError) Unwrap() []error {
	if e.denied == nil {
		return []error{ErrDeliveryPermitLost}
	}
	return []error{ErrDeliveryPermitLost, e.denied}
}

func (c *Client) readCommittedDelivery(ctx context.Context, permit DeliveryPermit, effect nats.Msg) (StoredAck, error) {
	witness, err := c.LastStoredMessage(ctx, ControllerDeliveryPermits+permit.ID)
	if err != nil {
		return StoredAck{}, fmt.Errorf("%w: read committed delivery permit: %w", ErrUnacknowledged, err)
	}
	if witness.Sequence <= permit.Sequence || string(witness.Data) != string(DeliveryPermitCommitted) {
		return StoredAck{}, ErrDeliveryPermitLost
	}
	sequence, err := committedEffectSequence(witness)
	if err != nil {
		return StoredAck{}, err
	}
	return c.readDeliveryEffect(ctx, sequence, effect, false)
}

func (c *Client) readDeliveryEffect(ctx context.Context, sequence uint64, effect nats.Msg, duplicate bool) (StoredAck, error) {
	request := struct {
		Sequence uint64 `json:"seq"`
	}{Sequence: sequence}
	stored, err := c.storedMessage(ctx, request, leaderReadTry)
	header, headerErr := nats.DecodeHeadersMsg(stored.HeaderBlock)
	if err != nil || headerErr != nil || stored.Subject != effect.Subject ||
		stored.MsgID != effect.Header.Get(nats.MsgIdHdr) || header.Get(ControllerDeliveryEpochHeader) != effect.Header.Get(ControllerDeliveryEpochHeader) {
		return StoredAck{}, fmt.Errorf("%w: confirm the effect at sequence %d: %v", ErrUnacknowledged, sequence, errors.Join(err, headerErr))
	}
	if !sameDeliveryEffect(stored.Data, effect.Data, duplicate) {
		unconfirmed := fmt.Errorf("%w: confirm the effect at sequence %d: the stream holds another message there", ErrUnacknowledged, sequence)
		if duplicate {
			return StoredAck{}, errors.Join(unconfirmed, &StoredAnotherEffectError{Sequence: stored.Sequence})
		}
		return StoredAck{}, unconfirmed
	}
	return StoredAck{Sequence: stored.Sequence, Duplicate: duplicate}, nil
}

func sameDeliveryEffect(stored, attempted []byte, duplicate bool) bool {
	if bytes.Equal(stored, attempted) {
		return true
	}
	if !duplicate {
		return false
	}
	var first, retry contracts.Envelope
	if json.Unmarshal(stored, &first) != nil || json.Unmarshal(attempted, &retry) != nil {
		return false
	}
	return first.DedupeKey != "" && first.DedupeKey == retry.DedupeKey &&
		first.Source == retry.Source && first.SourceSession == retry.SourceSession &&
		first.DispatchDeliveryClass() == retry.DispatchDeliveryClass() &&
		first.SourceEventID == retry.SourceEventID && first.Topic == retry.Topic && first.Payload == retry.Payload
}

// PublishAutomaticEnvelope stores an ordinary-only Dispatch notification on its recipient's subject.
func (c *Client) PublishAutomaticEnvelope(ctx context.Context, session, subject string, item contracts.Envelope, messageID string, keep Keep) (StoredAck, error) {
	return c.publishAutomaticEnvelope(ctx, session, subject, item, messageID, keep, time.Time{}, nil)
}

// PublishAutomaticEnvelopeWithin bounds admission and forwarding together, excluding broker staging.
// The caller's context and PublishBound still limit staging.
func (c *Client) PublishAutomaticEnvelopeWithin(ctx context.Context, session, subject string, item contracts.Envelope, messageID string, keep Keep, forwardBound time.Duration) (StoredAck, error) {
	return c.publishAutomaticEnvelope(ctx, session, subject, item, messageID, keep, time.Now().Add(forwardBound), nil)
}

// PublishAutomaticEnvelopeUntil checks the current forwarding deadline at each broker write.
func (c *Client) PublishAutomaticEnvelopeUntil(ctx context.Context, session, subject string, item contracts.Envelope, messageID string, keep Keep, deadline func() time.Time) (StoredAck, error) {
	check := c.automaticDeliveryDeadline(deadline)
	if err := check(); err != nil {
		return StoredAck{}, unsentBy(err)
	}
	return c.publishAutomaticEnvelope(ctx, session, subject, item, messageID, keep, time.Time{}, check)
}

func (c *Client) automaticDeliveryDeadline(deadline func() time.Time) func() error {
	return func() error {
		if deadline != nil && !c.windowClock.Now().Before(deadline()) {
			return ErrWindowDeadline
		}
		return nil
	}
}

func (c *Client) publishAutomaticEnvelope(ctx context.Context, session, subject string, item contracts.Envelope, messageID string, keep Keep, forwardDeadline time.Time, beforePublish func() error) (StoredAck, error) {
	switch item.ControllerDelivery {
	case ControllerDeliveryRoutine, ControllerDeliverySearch, ControllerDeliveryArchitect:
	default:
		return StoredAck{}, ControllerDeliveryClassError(subject, item)
	}
	data, err := marshalDeliveryEnvelope(subject, item)
	if err != nil {
		return StoredAck{}, err
	}
	header, err := c.envelopeHeader(subject, item, messageID, keep.WriterCopy, keep.header())
	if err != nil {
		return StoredAck{}, err
	}
	laterCopy := item.KeptAt != nil || keep.Origin != ""
	return c.storeAutomaticDelivery(ctx, session, nats.Msg{Subject: subject, Header: header, Data: data}, item.ControllerDelivery == ControllerDeliveryArchitect, func(message *nats.Msg) error {
		if err := c.fitForward(message, item, keep.OriginDropped); err != nil {
			return err
		}
		return windowSendTooLarge(message, laterCopy, c.payloadLimit())
	}, forwardDeadline, beforePublish)
}

const automaticDuplicateProbe = ControllerDeliveryDuplicates + "probe"

// StoredByAnotherWrite reports whether err is the refusal of an effect whose message ID the stream
// holds from another write, with no copy of the effect under it (errStoredByAnotherWrite).
func StoredByAnotherWrite(err error) bool {
	return errors.Is(err, errStoredByAnotherWrite)
}

// StoredOnAnotherSubjectError reports that the stream already holds the message id on another subject.
type StoredOnAnotherSubjectError struct {
	Sequence uint64
	Subject  string
}

func (e *StoredOnAnotherSubjectError) Error() string {
	return fmt.Sprintf("bus: the stream holds the message id at sequence %d on %q", e.Sequence, e.Subject)
}

// StoredAnotherEffectError reports that the stream holds another message under the effect's
// message id, subject and epoch at Sequence, so the effect itself was not stored.
type StoredAnotherEffectError struct {
	Sequence uint64
}

func (e *StoredAnotherEffectError) Error() string {
	return fmt.Sprintf("bus: the stream holds another message under the message id at sequence %d", e.Sequence)
}

func (c *Client) readStoredDuplicate(ctx context.Context, session string, effect nats.Msg, refusal error) (StoredAck, error) {
	messageID := effect.Header.Get(nats.MsgIdHdr)
	probe := nats.Header{}
	probe.Set(nats.MsgIdHdr, messageID)
	probe.Set(nats.ExpectedStreamHdr, Stream)
	probe.Set(nats.ExpectedLastMsgIdHdr, automaticDuplicateProbe+"."+uuid.NewString())
	held, err := c.publishStoredRaw(ctx, automaticDuplicateProbe, nil, probe)
	if err != nil || !held.Duplicate {
		return StoredAck{}, errors.Join(refusal, err)
	}
	stored, err := c.storedMessage(ctx, struct {
		Sequence uint64 `json:"seq"`
	}{Sequence: held.Sequence}, leaderReadTry)
	if err != nil {
		return StoredAck{}, errors.Join(refusal, err)
	}
	header, err := nats.DecodeHeadersMsg(stored.HeaderBlock)
	if err != nil || stored.MsgID != messageID {
		return StoredAck{}, errors.Join(refusal, err)
	}
	plain := stored.Subject == effect.Subject && header.Get(ControllerDeliveryEpochHeader) == ""
	if !plain && !c.admittedOnOtherForm(ctx, session, stored, header, effect) {
		if stored.Subject != effect.Subject {
			return StoredAck{}, errors.Join(refusal, &StoredOnAnotherSubjectError{Sequence: stored.Sequence, Subject: stored.Subject})
		}
		return StoredAck{}, refusal
	}
	return StoredAck{Sequence: stored.Sequence, Duplicate: true}, nil
}

func (c *Client) admittedOnOtherForm(ctx context.Context, session string, stored StoredMessage, header nats.Header, effect nats.Msg) bool {
	epoch := effect.Header.Get(ControllerDeliveryEpochHeader)
	if epoch == "" || header.Get(ControllerDeliveryEpochHeader) != epoch || !otherSessionForm(stored.Subject, effect.Subject, session) {
		return false
	}
	other := effect
	other.Subject = stored.Subject
	sequence, marked, err := c.markedEffect(ctx, automaticDeliveryDuplicate(session, other), DeliveryPermit{})
	return err == nil && marked && sequence == stored.Sequence
}

func otherSessionForm(stored, subject, session string) bool {
	agent := contracts.LegacyAgentSubject(session)
	return stored == agent && contracts.DispatchFormFor(subject, session) || subject == agent && contracts.DispatchFormFor(stored, session)
}
