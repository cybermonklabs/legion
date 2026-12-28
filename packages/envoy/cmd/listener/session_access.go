package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type reportedReceivingKey struct{}

type reportedReceiving struct {
	credential session.ReceivingCredential
	prior      session.SessionEntry
}

const (
	receivingReportWorkers = 16
	receivingReportLimit   = 1024
)

type receivingReports struct {
	mu       sync.Mutex
	lifetime context.Context
	cancel   context.CancelFunc
	logger   *logging.Logger
	pending  map[string][]listenerwire.SessionCredential
	settled  map[string]listenerwire.SessionCredential
	queued   int
	stopped  bool
}

func (d *listenerDeps) initReceivingReports(logger *logging.Logger) {
	if d.receivingReports != nil {
		return
	}
	lifetime, cancel := context.WithCancel(context.Background())
	reports := &receivingReports{
		lifetime: lifetime, cancel: cancel, logger: logger,
		pending: make(map[string][]listenerwire.SessionCredential),
		settled: make(map[string]listenerwire.SessionCredential),
	}
	d.receivingReports = reports
	if d.client != nil {
		d.client.AddDrainHook(func(context.Context) { reports.stop() })
	}
}

func (r *receivingReports) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
	clear(r.settled)
	r.cancel()
}

func (r *receivingReports) report(access *bus.DispatchSessionAccess, sessionID string, credential listenerwire.SessionCredential, settled bool) bool {
	r.mu.Lock()
	if prior, found := r.settled[sessionID]; found {
		delete(r.settled, sessionID)
		settled = settled || prior.Equal(credential)
	}
	if settled || access == nil || r.stopped {
		r.mu.Unlock()
		return settled
	}
	queue := r.pending[sessionID]
	if len(queue) != 0 && queue[len(queue)-1].Equal(credential) {
		r.mu.Unlock()
		return false
	}
	if r.queued == receivingReportLimit || len(queue) == 0 && len(r.pending) == receivingReportWorkers {
		r.mu.Unlock()
		r.logger.Warn("listener did not send a receiving use report because its report capacity is full",
			slog.String("session_id", sessionID))
		return false
	}
	r.pending[sessionID] = append(queue, credential.Clone())
	r.queued++
	if len(queue) == 0 {
		go r.run(access, sessionID)
	}
	r.mu.Unlock()
	return false
}

func (r *receivingReports) run(access *bus.DispatchSessionAccess, sessionID string) {
	for {
		r.mu.Lock()
		credential := r.pending[sessionID][0]
		r.mu.Unlock()
		answer, err := access.Request(r.lifetime, bus.DispatchSessionAccessRequest{Session: sessionID, Credential: &credential})
		if (err != nil || !answer.Allowed) && r.lifetime.Err() == nil {
			level := slog.LevelWarn
			if errors.Is(err, nats.ErrNoResponders) {
				level = slog.LevelDebug
			}
			r.logger.LogEvent(level, "listener did not record a receiving credential use. The next registration can retry",
				slog.String("session_id", sessionID), slog.Any("error", err))
		}
		r.mu.Lock()
		queue := r.pending[sessionID]
		queue[0] = listenerwire.SessionCredential{}
		queue = queue[1:]
		r.queued--
		if r.stopped {
			r.queued -= len(queue)
			delete(r.pending, sessionID)
			r.mu.Unlock()
			return
		}
		if err == nil && answer.Allowed && answer.Settled {
			if len(r.settled) == receivingReportLimit {
				for key := range r.settled {
					delete(r.settled, key)
					break
				}
			}
			r.settled[sessionID] = credential
		}
		if len(queue) == 0 {
			delete(r.pending, sessionID)
			r.mu.Unlock()
			return
		}
		r.pending[sessionID] = queue
		r.mu.Unlock()
	}
}

func receivingCredential(r *http.Request) listenerwire.SessionCredential {
	caller, broker := brokerCaller(r)
	credential := listenerwire.SessionCredential{Person: fold.Login(caller.Person), Projects: registeringProjects(r), Broker: broker}
	if (caller.ProjectScope == ciphertoken.ProjectScopeNamed || caller.ResultsOnly) && len(caller.Projects) == 1 {
		credential.HeldTo = caller.Projects[0]
	}
	return credential
}

func (d *listenerDeps) reportReceiving(ctx context.Context, sessionID string, credential listenerwire.SessionCredential) context.Context {
	prior, _ := d.sessions.Lookup(sessionID)
	reported := reportedReceiving{credential: session.ReceivingCredential{Credential: credential.Clone()}, prior: prior}
	if held, known := prior.ReceivingCredential(); known && prior.Receiving.Settled && held.Equal(credential) {
		reported.credential.Settled = true
	}
	reported.credential.Settled = d.receivingReports.report(d.sessionAccess, sessionID, credential, reported.credential.Settled)
	return context.WithValue(ctx, reportedReceivingKey{}, reported)
}

func (d *listenerDeps) writeReceiving(ctx context.Context, sessionID string, required bool, write func(context.Context) error) error {
	if required {
		return write(ctx)
	}
	writeCtx, cancel := clock.WithShownTimeout(d.clk(), ctx, sendRequestBound(sendSessionReadTimeout))
	err := write(writeCtx)
	cancel()
	if err == nil || d.sessionAccess == nil || d.privacy.current() != bus.PrivacyAnswerOpen {
		return err
	}
	d.receivingReports.logger.Warn("listener did not store a receiving credential while the stored privacy answer is open",
		slog.String("session_id", sessionID), slog.Any("error", err))
	return nil
}

func receivingFromContext(ctx context.Context) *session.ReceivingCredential {
	reported, ok := ctx.Value(reportedReceivingKey{}).(reportedReceiving)
	if !ok {
		return nil
	}
	credential := reported.credential
	return &credential
}

func receivingChanged(ctx context.Context) bool {
	reported, ok := ctx.Value(reportedReceivingKey{}).(reportedReceiving)
	if !ok {
		return false
	}
	prior, known := reported.prior.ReceivingCredential()
	return !known || !prior.Equal(reported.credential.Credential)
}

func (d *listenerDeps) knownReceivingCredential(r *http.Request) []listenerwire.SessionCredential {
	if d.sessionAccess == nil {
		return nil
	}
	return []listenerwire.SessionCredential{receivingCredential(r)}
}

func (cfg listenerDeliveryHandlerConfig) recipientAllows(ctx context.Context, sessionID string, item contracts.Envelope) (bool, error) {
	if cfg.sessionAccess == nil || item.Source != "dispatch" {
		return true, nil
	}
	answer := cfg.privacy.current()
	if answer == "" {
		return false, errPrivacyAnswerUnknown
	}
	if answer == bus.PrivacyAnswerRestricted {
		entry, found, err := cfg.sessions.StoredByWriter(ctx, sessionID)
		if err != nil || !found {
			return false, err
		}
		credential, _ := entry.ReceivingCredential()
		verdict, err := cfg.sessionAccess.Request(ctx, bus.DispatchSessionAccessRequest{Session: sessionID, Credential: credential, Item: &item})
		if err != nil || !verdict.Allowed {
			return false, err
		}
		current, found, err := cfg.sessions.StoredByWriter(ctx, sessionID)
		if err != nil || !found || !entry.SameReceivingRegistration(current) {
			return false, err
		}
	}
	role, lane := roleframe.RoleOfTopic(item.Topic)
	if !lane {
		role = item.Role
	}
	if role != "" {
		holder, _, err := readRoleClaimHolder(ctx, cfg, role)
		if err != nil || holder != sessionID {
			return false, err
		}
	}
	switch current := cfg.privacy.current(); {
	case current == bus.PrivacyAnswerOpen, current == bus.PrivacyAnswerRestricted && answer == bus.PrivacyAnswerRestricted:
		return true, nil
	default:
		return false, errPrivacyAnswerUnknown
	}
}

func (cfg listenerDeliveryHandlerConfig) keptRecipientAllows(ctx context.Context, sessionID string, item contracts.Envelope, origin string) (bool, error) {
	if allowed, err := cfg.recipientAllows(ctx, sessionID, item); err != nil || !allowed {
		return false, err
	}
	if cfg.private == nil {
		return true, nil
	}
	data, err := json.Marshal(item)
	if err != nil {
		return false, err
	}
	relays := &sessionRelays{sessions: cfg.sessions, private: cfg.private}
	verdict := relays.privateWithholds(sessionID, bus.SessionMessage{
		Subject: contracts.LegacyAgentSubject(sessionID),
		Header:  nats.Header{native.HeaderOriginSubject: {origin}},
		Data:    data,
	})
	return verdict.action == framePass, nil
}

func (m *sessionRelays) recipientWithholds(ctx context.Context, sessionID string, msg bus.SessionMessage) frameVerdict {
	if m.cfg.sessionAccess == nil {
		return framePasses()
	}
	var item contracts.Envelope
	if err := json.Unmarshal(msg.Data, &item); err != nil {
		if m.cfg.privacy.current() == bus.PrivacyAnswerOpen {
			return framePasses()
		}
		source, _, sourceErr := roleframe.Field(msg.Data, "source")
		if sourceErr != nil || source == "dispatch" || strings.HasPrefix(msg.Subject, bus.DispatchTopicPrefix) {
			return frameGivesBack()
		}
		return framePasses()
	}
	if allowed, err := m.cfg.recipientAllows(ctx, sessionID, item); err != nil || !allowed {
		return frameGivesBack()
	}
	return framePasses()
}

func writeSessionAccessRegistration(ctx context.Context, w http.ResponseWriter, r *http.Request, d *listenerDeps, sessionID string) {
	if d.dispatchPrincipal == "" || verifiedPrincipal(r) != d.dispatchPrincipal {
		writeJSONError(w, http.StatusForbidden, "only Dispatch can read a session's receiving credential")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	entry, found, err := d.sessions.StoredByWriter(ctx, sessionID)
	if err != nil {
		writeBusUnavailable(w, err)
		return
	}
	if found && d.sessions.EntryState(entry) != session.Gone {
		credential, _ := entry.ReceivingCredential()
		if entry.AdmissionToken == "" {
			credential = nil
		}
		writeJSON(w, http.StatusOK, listenerwire.SessionAccessRegistration{SessionID: sessionID, Credential: credential, Registration: entry.AdmissionToken})
		return
	}
	_, known, err := d.known.Read(ctx, sessionID)
	if err != nil {
		writeBusUnavailable(w, err)
		return
	}
	if !known {
		writeJSON(w, http.StatusNotFound, unknownSession(sessionID))
		return
	}
	writeJSON(w, http.StatusOK, listenerwire.SessionAccessRegistration{SessionID: sessionID})
}
