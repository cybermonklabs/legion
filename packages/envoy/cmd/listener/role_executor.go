package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nuid"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

const roleExecutorMaxInFlight = 64

const roleExecutorEvidenceWindow = bus.RequestTimeout

const roleExecutorEvidenceRetry = 50 * time.Millisecond

const roleExecutorAttemptWindow = roleExecutorEvidenceWindow + roleKeepPublishWindow + 2*time.Second

type roleExecutor struct {
	cfg   listenerDeliveryHandlerConfig
	turns *roleturn.Runner
}

type roleExecutionDigestKey struct{}

func startRoleExecutor(lifetime context.Context, machine string, cfg listenerDeliveryHandlerConfig) (func(), error) {
	if cfg.edge != nil {
		return func() {}, nil
	}
	if cfg.roleTurns == nil {
		return nil, errors.New("role executor: role turns are required")
	}
	id := bus.ListenerSpelling(machine)
	ceiling := native.CanonicalScope{Scope: "all", Projects: []string{}}
	cctx, err := native.ListenerContextID(id, ceiling)
	if err != nil {
		return nil, err
	}
	subject, err := native.RoleCompletionSubject(id, cctx)
	if err != nil {
		return nil, err
	}
	prefix, err := native.RoleServiceReplyPrefix("listener", id, cctx)
	if err != nil {
		return nil, err
	}
	conn := cfg.client.Connection()
	if conn.Opts.AllowReconnect || conn.Opts.ReconnectBufSize >= 0 {
		return nil, errors.New("role executor: connection requires NoReconnect and ReconnectBufSize(-1)")
	}
	ctx, cancel := context.WithCancel(lifetime)
	lost := bus.CurrentLife(conn)
	gate := bus.NewHubGate(natsversion.ServiceRoleService, func() *nats.Conn { return conn })
	if err := gate.Serving(ctx); err != nil {
		cancel()
		return nil, err
	}
	executor := roleExecutor{cfg: cfg, turns: cfg.roleTurns}
	slots := make(chan struct{}, roleExecutorMaxInFlight)
	var pending inflight
	var admission sync.Mutex
	reply := func(msg *nats.Msg, body []byte) {
		admission.Lock()
		defer admission.Unlock()
		if ctx.Err() != nil || !conn.IsConnected() {
			return
		}
		select {
		case <-lost:
			return
		default:
		}
		_ = conn.Publish(msg.Reply, body)
	}

	sub, err := cfg.client.SubscribeCoreChecked(native.RoleExecuteSubject, native.RoleExecuteQueue, func(msg *nats.Msg) {
		if !strings.HasPrefix(msg.Reply, natsgrant.RoleStorageInbox+".") || len(msg.Reply) == len(natsgrant.RoleStorageInbox)+1 {
			return
		}
		if ctx.Err() != nil || !conn.IsConnected() {
			return
		}
		if err := gate.Serving(ctx); err != nil {
			cancel()
			conn.Close()
			return
		}
		action, err := native.DecodeRoleExecuteRequest(msg.Data)
		if err != nil {
			reply(msg, []byte(err.Error()))
			return
		}
		select {
		case slots <- struct{}{}:
		default:
			reply(msg, []byte("role executor: busy"))
			return
		}
		started := pending.TryGo(func() {
			defer func() { <-slots }()
			attempt, stopAttempt := context.WithTimeout(ctx, roleExecutorAttemptWindow)
			defer stopAttempt()
			completion, err := executor.execute(attempt, action)
			if err != nil {
				reply(msg, []byte(err.Error()))
				return
			}
			completion.Authority = native.RoleRequestAuthority{Ceiling: &ceiling}
			body, err := native.EncodeRoleCompletionRequest(completion)
			if err == nil {
				var response *nats.Msg
				response, err = executorCompletion(attempt, conn, subject, prefix, body)
				if err == nil {
					var answer native.RoleCompletionAnswer
					answer, err = native.DecodeRoleCompletionAnswer(response.Data)
					if err == nil && answer.Outcome != "accepted" {
						err = fmt.Errorf("role executor: completion %s", answer.Outcome)
					}
				}
			}
			if err != nil {
				reply(msg, []byte(err.Error()))
				return
			}
			reply(msg, nil)
		})
		if !started {
			<-slots
			reply(msg, []byte("role executor: shutting down"))
		}
	})
	if err != nil {
		pending.CloseAdmission()
		cancel()
		pending.Wait()
		return nil, err
	}
	stop := sync.OnceFunc(func() {
		admission.Lock()
		pending.CloseAdmission()
		cancel()
		admission.Unlock()
		_ = cfg.client.UnsubscribeCore(sub)
		pending.Wait()
	})
	go func() {
		select {
		case <-lost:
		case <-cfg.client.Done():
		case <-ctx.Done():
		}
		stop()
	}()
	return stop, nil
}

func executorCompletion(ctx context.Context, conn *nats.Conn, subject, prefix string, body []byte) (*nats.Msg, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !conn.IsConnected() {
		return nil, nats.ErrConnectionClosed
	}
	inbox := strings.TrimSuffix(prefix, ".") + "." + nuid.Next()
	sub, err := conn.SubscribeSync(inbox)
	if err != nil {
		return nil, err
	}
	defer sub.Unsubscribe()
	if err := conn.PublishMsg(&nats.Msg{Subject: subject, Reply: inbox, Data: body}); err != nil {
		return nil, err
	}
	return sub.NextMsgWithContext(ctx)
}

func executorRecord(a native.RoleExecuteRequest) rolelease.SendRecord {
	var holder *rolelease.HolderSnapshot
	if a.Holder != nil {
		holder = &rolelease.HolderSnapshot{
			Session: a.Holder.Session,
			Process: a.Holder.Process,
			State:   rolelease.HolderState(a.Holder.HolderState),
		}
	}
	var caller *rolelease.SendingCaller
	if rolelease.CallerKind(a.SenderKind) == rolelease.CallerOperator {
		caller = &rolelease.SendingCaller{Kind: rolelease.CallerOperator}
	}
	return rolelease.SendRecord{
		State:         rolelease.SendAccepting,
		PublicationID: a.PublicationID,
		OriginSubject: a.OriginSubject,
		StatedSender:  a.StatedSender,
		SenderKind:    rolelease.CallerKind(a.SenderKind),
		Caller:        caller,
		Role:          a.Role,
		Project:       a.Project,
		Path:          rolelease.PathAction,
		CreatedAt:     a.CreatedAt,
		Action: &rolelease.LegacyAction{
			Kind:        rolelease.ActionKind(a.Kind),
			Target:      a.Target,
			Envelope:    string(a.Envelope),
			MessageID:   a.MessageID,
			Mode:        rolelease.SendMode(a.DeliveryMode),
			Holder:      holder,
			IDForm:      rolelease.ForwardIDForm(a.IDForm),
			NonceSuffix: a.NonceSuffix,
		},
	}
}

func executorEnvelope(a native.RoleExecuteRequest) (contracts.Envelope, error) {
	var item contracts.Envelope
	if err := json.Unmarshal(a.Envelope, &item); err != nil {
		return item, err
	}
	switch a.Kind {
	case "forward":
		if a.Holder == nil || a.Target != contracts.LegacyAgentSubject(a.Holder.Session) {
			return item, errors.New("role executor: forward target differs from recorded holder")
		}
		item.DedupeKey = contracts.RoleForwardDedupeKey(item, a.Holder.Session)
		if a.IDForm == "legacy" && a.MessageID != bus.ForwardMsgID(item.DedupeKey, a.Target) {
			return item, errors.New("role executor: recorded forward id differs from its holder-specific key")
		}
	case "keep":
		lane, ok := keptLaneOf(a.Target)
		topicRole, okTopic := roleframe.RoleOfTopic(item.Topic)
		_, bareTopic := contracts.ParseRoleClaimKey(topicRole)
		_, bareAction := contracts.ParseRoleClaimKey(a.Role)
		if !ok || lane.role != a.Role || a.MsgID != bus.KeptMsgID(bus.MsgIDKey(item).String(), a.Role) || !okTopic || bareTopic != bareAction {
			return item, errors.New("role executor: keep target or id differs from recorded role lane")
		}
	}
	return item, nil
}

func (e roleExecutor) execute(ctx context.Context, a native.RoleExecuteRequest) (native.RoleCompletionRequest, error) {
	result := native.RoleCompletionRequest{Action: a, Outcome: "not_sent"}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if !time.Now().Before(a.Deadline) {
		return result, nil
	}
	item, err := executorEnvelope(a)
	if err != nil {
		return result, err
	}
	turnCtx, cancel := context.WithDeadline(ctx, a.Deadline)
	defer cancel()
	streamID, err := e.cfg.client.StreamID(turnCtx)
	if err != nil {
		return result, err
	}
	runner := *e.turns
	runner.Duration = roleExecutorEvidenceWindow + roleKeepPublishWindow + time.Second
	turn, err := runner.Acquire(turnCtx, a.Role)
	if err != nil {
		if errors.Is(err, roleturn.ErrLeased) {
			result.Outcome = "turn_refused"
			return result, nil
		}
		return result, err
	}
	defer func() {
		releaseErr := turn.Release(turnCtx)
		if releaseErr != nil && !bus.IsCASConflict(releaseErr) && !errors.Is(releaseErr, rolelease.ErrConditionFailed) && e.cfg.logger != nil {
			e.cfg.logger.Warn("role executor failed to release turn",
				slog.String("role", a.Role),
				slog.Uint64("turn_sequence", turn.Sequence),
				slog.String("error", releaseErr.Error()))
		}
	}()
	evidenceCtx, cancelEvidence := context.WithTimeout(turnCtx, roleExecutorEvidenceWindow)
	record := executorRecord(a)
	ev, decision, err := e.decide(evidenceCtx, a, item, record, rolelease.StreamPosition{StreamID: streamID, Sequence: turn.Sequence})
	cancelEvidence()
	if err != nil {
		return result, err
	}
	act, cancelAct := context.WithTimeout(turnCtx, roleKeepPublishWindow)
	defer cancelAct()
	headers := turn.Headers(native.Headers{
		{Name: native.HeaderOriginSubject, Value: a.OriginSubject},
		{Name: native.HeaderPublicationDigest, Value: a.PublicationDigest},
	})
	act = bus.WithPublishHeaders(act, nats.Header(headers.Map()))
	act = context.WithValue(act, rolePayloadStepKey{}, &rolePayloadStep{role: a.Role, turn: turn})
	act = context.WithValue(act, roleExecutionDigestKey{}, a.PublicationDigest)
	if decision.Step == rolelease.ActPublish {
		var ack bus.StoredAck
		if a.Kind == "keep" {
			lane, _ := keptLaneOf(a.Target)
			kept, keepErr := storeKeptRoleCopy(act, e.cfg, a.Role, item, e.cfg.keepPublish, bus.KeepFor(lane.keepFor, item.DedupeKey))
			ack, err = bus.StoredAck{Sequence: kept.sequence, Duplicate: kept.repeat}, keepErr
		} else {
			ack, err = publishPastInProcess(act, e.cfg.clk(), func() (bus.StoredAck, error) {
				pending, startErr := e.cfg.client.StartRequestStoredWithin(act, a.Target, item, a.MsgID, bus.Keep{})
				if startErr != nil {
					return bus.StoredAck{}, startErr
				}
				return pending.Wait()
			})
		}
		switch {
		case err == nil:
			stored, readErr := e.cfg.client.NextStoredMessage(act, ">", ack.Sequence)
			if readErr != nil || stored.Sequence != ack.Sequence {
				result.Outcome = "uncertain"
				return result, nil
			}
			copyEv, readErr := e.copyEvidence(act, streamID, a, item, stored)
			if readErr != nil {
				return result, readErr
			}
			ev = rolelease.ExecutionEvidence{Published: true, Copies: []rolelease.EvidenceCopy{copyEv}}
		case executionTooLarge(err):
			ev.TooLarge = true
		default:
			result.Outcome = classifyExecutionPublishError(a.Kind, err)
			return result, nil
		}
		decision, err = rolelease.DecideAct(record, ev)
		if err != nil {
			return result, err
		}
		if ack.Duplicate && (decision.Step == rolelease.ActOwnCopy || decision.Step == rolelease.ActBind) {
			result.DuplicateAt = time.Now().UTC()
		}
	}
	switch decision.Step {
	case rolelease.ActOwnCopy:
		result.Outcome = "own_copy"
		c := decision.Copy
		result.Copy = &native.RoleExecutionCopy{
			StreamID:  c.StreamID,
			Sequence:  c.Sequence,
			StoredAt:  c.StoredAt,
			KeepUntil: c.KeepUntil,
		}
	case rolelease.ActBind, rolelease.ActSettle:
		body, err := rolelease.EncodeFenceBinding(*decision.Binding)
		if err != nil {
			return result, err
		}
		if decision.Step == rolelease.ActBind {
			ack, err := e.cfg.client.PublishRetained(act, roleturn.BindingSubject(a.PublicationDigest), body, "role-binding:"+a.PublicationDigest)
			if err != nil {
				if bus.IsCASConflict(err) {
					result.Outcome = "turn_refused"
					return result, nil
				}
				return result, err
			}
			stored, err := e.cfg.client.NextStoredMessage(act, roleturn.BindingSubject(a.PublicationDigest), ack.Sequence)
			if err != nil || stored.Sequence != ack.Sequence || stored.Subject != roleturn.BindingSubject(a.PublicationDigest) {
				return result, errors.New("role executor: binding acknowledgement has no verified stored copy")
			}
			binding, err := rolelease.DecodeFenceBinding(stored.Data)
			if err != nil || binding.Digest != a.PublicationDigest {
				return result, errors.New("role executor: stored binding differs from action")
			}
			body = stored.Data
		}
		result.Outcome, result.Binding = "binding", body
	case rolelease.ActPreempt:
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return result, err
		}
		result.Outcome, result.Nonce = "preempt", hex.EncodeToString(nonce[:])
	default:
		return result, fmt.Errorf("role executor: unexpected act step %q", decision.Step)
	}
	return result, nil
}

func classifyExecutionPublishError(kind string, err error) string {
	switch {
	case mayHaveStored(err):
		return "uncertain"
	case bus.IsCASConflict(err):
		return "turn_refused"
	case errors.Is(err, nats.ErrNoResponders):
		return "no_responders"
	case errors.Is(err, bus.ErrSubjectNotDeployed), errors.Is(err, nats.ErrNoStreamResponse):
		return "uncaptured_subject"
	case kind == "forward" && forwardMayHaveStored(err):
		return "uncertain"
	default:
		return "not_sent"
	}
}

// A publish under the same message id that was still in process may yet store its copy, so a size
// refusal that follows it does not show that nothing is stored.
func executionTooLarge(err error) bool {
	if mayHaveStored(err) || earlierAttemptInProcess(err) {
		return false
	}
	refused, answered := errors.AsType[*nats.APIError](err)
	return errors.Is(err, bus.ErrTooLarge) ||
		answered && refused.ErrorCode == nats.ErrorCode(jetstream.JSErrCodeStreamMessageExceedsMaximum)
}

func (e roleExecutor) decide(ctx context.Context, a native.RoleExecuteRequest, item contracts.Envelope, record rolelease.SendRecord, turn rolelease.StreamPosition) (rolelease.ExecutionEvidence, rolelease.ActDecision, error) {
	for {
		ev, err := e.evidence(ctx, a, item)
		if err != nil {
			return ev, rolelease.ActDecision{}, err
		}
		ev.Turn = turn
		decision, err := rolelease.DecideAct(record, ev)
		if !errors.Is(err, rolelease.ErrReadBehind) {
			return ev, decision, err
		}
		retry := time.NewTimer(roleExecutorEvidenceRetry)
		select {
		case <-ctx.Done():
			retry.Stop()
			return ev, decision, err
		case <-retry.C:
		}
	}
}

func (e roleExecutor) evidence(ctx context.Context, a native.RoleExecuteRequest, item contracts.Envelope) (rolelease.ExecutionEvidence, error) {
	ev := rolelease.ExecutionEvidence{}
	mailbox := listenerRoleMailbox{client: e.cfg.client}
	binding, bound, err := mailbox.lastAt(ctx, roleturn.BindingSubject(a.PublicationDigest))
	if err == nil {
		b, err := rolelease.DecodeFenceBinding(binding.Body)
		if err != nil {
			return ev, err
		}
		ev.Binding = &b
		return ev, nil
	}
	if !errors.Is(err, rolelease.ErrNotFound) {
		return ev, err
	}
	last, at, err := mailbox.subject(ctx, a.Target)
	if err != nil {
		return ev, err
	}
	since, reached := a.CreatedAt.Add(-time.Hour), uint64(0)
	stored, err := e.cfg.client.FirstStoredMessageSince(ctx, a.Target, since)
	for err == nil {
		reached = stored.Sequence
		if a.Kind == "keep" || stored.MsgID == a.MsgID {
			copyEv, copyErr := e.copyEvidence(ctx, at.StreamID, a, item, stored)
			if copyErr != nil {
				return ev, copyErr
			}
			if a.Kind == "forward" || copyEv.Stamp == a.PublicationDigest {
				ev.Copies = append(ev.Copies, copyEv)
			}
		}
		stored, err = e.cfg.client.NextStoredMessage(ctx, a.Target, stored.Sequence+1)
	}
	if !errors.Is(err, nats.ErrMsgNotFound) {
		return ev, err
	}
	if len(ev.Copies) > 0 {
		return ev, nil
	}
	missed := false
	if last.Listed && reached < last.Seq {
		stored, err := e.cfg.client.NextStoredMessage(ctx, a.Target, last.Seq)
		if err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
			return ev, err
		}
		missed = err == nil && !stored.Time.Before(since)
	}
	if bound.StreamID == at.StreamID && !missed {
		ev.Read = rolelease.StreamPosition{StreamID: at.StreamID, Sequence: min(bound.Sequence, at.Sequence)}
	}
	if a.DeliveryMode == string(rolelease.ModeConnectedOnly) || a.SenderKind == string(rolelease.CallerDaemon) {
		if e.cfg.executorHolder == nil {
			return ev, errors.New("role executor: attempt holder-policy reader is required")
		}
		resolved, err := e.cfg.executorHolder(ctx, a.Role)
		if err != nil {
			return ev, err
		}
		if resolved.Holder != "" {
			state := rolelease.HolderState(resolved.HolderState)
			if resolved.State == roles.Live {
				state = rolelease.HolderLive
			}
			if resolved.HolderHandedBack {
				state = rolelease.HolderStopped
			}
			ev.Holder = &rolelease.HolderSnapshot{
				Session: resolved.Holder,
				Process: resolved.HolderClientInstanceID,
				State:   state,
			}
		}
	}
	return ev, nil
}

func (e roleExecutor) copyEvidence(ctx context.Context, streamID string, a native.RoleExecuteRequest, item contracts.Envelope, stored bus.StoredMessage) (rolelease.EvidenceCopy, error) {
	digestOK := sameEnvelopeIgnoringTransport(stored.Data, item)
	stamp := stored.Headers.Get(native.HeaderPublicationDigest)
	same := digestOK
	var keepUntil time.Time
	if a.Kind == "keep" {
		lane, ok := keptLaneOf(stored.Subject)
		same = ok && lane.role == a.Role && (stored.MsgID == a.MsgID || strings.HasPrefix(stored.MsgID, a.MsgID+":after:"))
		if same && stamp != a.PublicationDigest {
			cursor, err := e.cfg.client.ReadKeptRoleCursorAt(ctx, a.Role, lane.cursorSubject())
			if err != nil {
				return rolelease.EvidenceCopy{}, err
			}
			same = !keptCopyExpired(time.Now(), stored) && stored.Sequence > cursor.Cursor.Kept
		}
		keepUntil = keptCopyDeadline(stored)
		if keepUntil.Before(stored.Time) {
			keepUntil = stored.Time
		}
	} else {
		keepUntil = stored.Time.Add(rolelease.CopyWindow)
	}
	return rolelease.EvidenceCopy{
		Copy: rolelease.StoredCopy{
			StreamID:  streamID,
			Sequence:  stored.Sequence,
			StoredAt:  stored.Time,
			KeepUntil: keepUntil,
		},
		Stamp:       stamp,
		SubjectOK:   stored.Subject == a.Target,
		DigestOK:    digestOK,
		SameMessage: same,
	}, nil
}

func sameEnvelopeIgnoringTransport(raw []byte, want contracts.Envelope) bool {
	var got contracts.Envelope
	if json.Unmarshal(raw, &got) != nil {
		return false
	}
	dropEpoch(&got)
	dropEpoch(&want)
	got.KeptAt, want.KeptAt = nil, nil
	gotJSON, err := json.Marshal(got)
	if err != nil {
		return false
	}
	wantJSON, err := json.Marshal(want)
	if err != nil {
		return false
	}
	return bytes.Equal(gotJSON, wantJSON)
}
