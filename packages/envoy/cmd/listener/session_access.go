package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/nats-io/nats.go"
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

const withheldRecipientRefused = "recipient_refused"

const withheldRecipientPartHidden = "recipient_part_hidden"

type recipientOutcome uint8

const (
	recipientUndecided recipientOutcome = iota
	recipientRefused
	recipientPartHidden
	recipientAllowed
)

type recipientVerdict struct {
	outcome recipientOutcome
	// judged is whether Dispatch answered for the item, which it is asked only while something is hidden from somebody.
	judged                  bool
	payload, payloadSummary string
	omitInReplyTo           bool
}

func (cfg listenerDeliveryHandlerConfig) judgeRecipient(ctx context.Context, sessionID string, item contracts.Envelope) (recipientVerdict, error) {
	allowed := recipientVerdict{outcome: recipientAllowed}
	if cfg.sessionAccess == nil || item.Source != "dispatch" {
		return allowed, nil
	}
	answer := cfg.privacy.current()
	if answer == "" {
		return recipientVerdict{}, errPrivacyAnswerUnknown
	}
	if answer == bus.PrivacyAnswerRestricted {
		entry, found, err := cfg.sessions.StoredByWriter(ctx, sessionID)
		if err != nil || !found {
			return recipientVerdict{}, err
		}
		credential, recorded := entry.ReceivingCredential()
		verdict, err := cfg.sessionAccess.Request(ctx, bus.DispatchSessionAccessRequest{Session: sessionID, Credential: credential, Item: &item})
		if err != nil {
			return recipientVerdict{}, err
		}
		if !verdict.Allowed {
			switch {
			case !recorded || !cfg.refusalStands(ctx, sessionID, entry, item):
				return recipientVerdict{}, nil
			case verdict.PartHidden:
				return recipientVerdict{outcome: recipientPartHidden}, nil
			}
			return recipientVerdict{outcome: recipientRefused}, nil
		}
		current, found, err := cfg.sessions.StoredByWriter(ctx, sessionID)
		if err != nil || !found || !entry.SameReceivingRegistration(current) {
			return recipientVerdict{}, err
		}
		allowed.judged = true
		allowed.payload, allowed.payloadSummary, allowed.omitInReplyTo = verdict.Payload, verdict.PayloadSummary, verdict.OmitInReplyTo
		if verdict.OmitInReplyTo && verdict.Payload == "" {
			if allowed.payload, err = contracts.WithoutReplyParent(item.Payload); err != nil {
				return recipientVerdict{}, err
			}
		}
	}
	if holds, err := cfg.holdsRoleOf(ctx, sessionID, item); err != nil || !holds {
		return recipientVerdict{}, err
	}
	switch current := cfg.privacy.current(); {
	case current == bus.PrivacyAnswerOpen, current == bus.PrivacyAnswerRestricted && answer == bus.PrivacyAnswerRestricted:
		return allowed, nil
	default:
		return recipientVerdict{}, errPrivacyAnswerUnknown
	}
}

func (cfg listenerDeliveryHandlerConfig) refusalStands(ctx context.Context, sessionID string, asked session.SessionEntry, item contracts.Envelope) bool {
	current, found, err := cfg.sessions.StoredByWriter(ctx, sessionID)
	if err != nil || !found || !asked.SameReceivingRegistration(current) {
		return false
	}
	holds, err := cfg.holdsRoleOf(ctx, sessionID, item)
	return err == nil && holds && cfg.privacy.current() == bus.PrivacyAnswerRestricted
}

func (cfg listenerDeliveryHandlerConfig) holdsRoleOf(ctx context.Context, sessionID string, item contracts.Envelope) (bool, error) {
	role, lane := roleframe.RoleOfTopic(item.Topic)
	if !lane {
		role = item.Role
	}
	if role == "" {
		return true, nil
	}
	holder, _, err := readRoleClaimHolder(ctx, cfg, role)
	return err == nil && holder == sessionID, err
}

func (cfg listenerDeliveryHandlerConfig) recipientAllows(ctx context.Context, sessionID string, item contracts.Envelope) (bool, error) {
	recipient, err := cfg.judgeRecipient(ctx, sessionID, item)
	return err == nil && recipient.outcome == recipientAllowed, err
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
	if msg.Subject == dispatchStartedSubject && item.Topic == dispatchStartedSubject {
		return framePasses()
	}
	recipient, err := m.cfg.judgeRecipient(ctx, sessionID, item)
	switch {
	case recipient.outcome == recipientRefused && strings.HasPrefix(msg.Subject, bus.DispatchTopicPrefix) && !ownPerSessionForm(msg.Subject, sessionID):
		return frameDrops(withheldRecipientRefused)
	case recipient.outcome == recipientPartHidden:
		return frameDrops(withheldRecipientPartHidden)
	case err != nil || recipient.outcome != recipientAllowed:
		return frameGivesBack()
	}
	data, err := rewriteFrame(msg.Data, item, recipient.envelopeFor(item, sessionID))
	if err != nil {
		m.logger.Warn("listener could not put what Dispatch answered into a frame; the consumer delivers it again",
			slog.String("session_id", sessionID), slog.String("event_id", item.EventID), slog.String("error", err.Error()))
		return frameGivesBack()
	}
	if bytes.Equal(data, msg.Data) {
		return framePasses()
	}
	projected := json.RawMessage(data)
	return frameVerdict{action: framePass, projected: &projected}
}

// withoutReferenceCounts takes out of a frame what listeners and Dispatch alone decide by. Data that is no readable Dispatch
// envelope stays, because whoever judged it for a session has refused such an event while anything is hidden.
func withoutReferenceCounts(data []byte) []byte {
	if !bytes.Contains(data, []byte(contracts.ReferenceCountsField)) {
		return data
	}
	var item contracts.Envelope
	if json.Unmarshal(data, &item) != nil || item.Source != "dispatch" {
		return data
	}
	shown := item
	var err error
	if shown.Payload, err = contracts.WithoutReferenceCounts(item.Payload); err != nil {
		return data
	}
	kept, err := rewriteFrame(data, item, shown)
	if err != nil {
		return data
	}
	return kept
}

func ownPerSessionForm(subject, sessionID string) bool {
	form, ok := contracts.PerSessionFormOf(subject)
	return ok && form.Session == sessionID
}

type frameField struct {
	start, value, end int
	first             bool
}

func findFrameField(data []byte, name string) (field frameField, found bool, err error) {
	if _, named, err := roleframe.JSONField(data, name); err != nil || !named {
		return frameField{}, false, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if _, err := decoder.Token(); err != nil {
		return frameField{}, false, err
	}
	opening := int(decoder.InputOffset())
	for start := opening; decoder.More(); {
		key, err := decoder.Token()
		if err != nil {
			return frameField{}, false, err
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return frameField{}, false, err
		}
		end := int(decoder.InputOffset())
		if key == name {
			return frameField{start: start, value: end - len(value), end: end, first: start == opening}, true, nil
		}
		start = end
	}
	return frameField{}, false, nil
}

func replaceFrameField(data []byte, name, text string) ([]byte, error) {
	if text == "" {
		return data, nil
	}
	field, found, err := findFrameField(data, name)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("the frame has no %s to replace", name)
	}
	encoded, err := json.Marshal(text)
	if err != nil {
		return nil, err
	}
	return slices.Concat(data[:field.value], encoded, data[field.end:]), nil
}

// envelopeFor is item as receiver may read it: with the content that Dispatch answered, and with no field that names
// another session beside it. The map of mention keys serves whoever forwards a kept copy, and no receiver reads it.
func (recipient recipientVerdict) envelopeFor(item contracts.Envelope, receiver string) contracts.Envelope {
	if !recipient.judged {
		return item
	}
	if item.SourceSession != "" && recipient.payload != "" && !recipient.showsWriter(contentActorOf(item.Payload)) {
		item.SourceSession = ""
	}
	if recipient.omitInReplyTo {
		item.InReplyTo = ""
	}
	item.Payload = cmp.Or(recipient.payload, item.Payload)
	item.PayloadSummary = cmp.Or(recipient.payloadSummary, item.PayloadSummary)
	item.DedupeKey, item.MentionDedupeKeys = contracts.ReceiverDedupeKey(item.DedupeKey, receiver), nil
	return item
}

// showsWriter decides whether an envelope names writer, the actor of its content as Dispatch published it, once Dispatch
// answered other content. That content is judged already, so its actor tells whether the receiver may see writer.
func (recipient recipientVerdict) showsWriter(writer contentActor) bool {
	shown := contentActorOf(recipient.payload)
	return shown.Kind == "session" && shown.ID == writer.ID
}

type contentActor struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Project string `json:"project"`
	Owner   string `json:"owner"`
}

func contentActorOf(payload string) contentActor {
	var content struct {
		Actor contentActor `json:"actor"`
		Event struct {
			Actor contentActor `json:"actor"`
		} `json:"event"`
	}
	if err := json.Unmarshal([]byte(payload), &content); err != nil {
		return contentActor{}
	}
	return cmp.Or(content.Event.Actor, content.Actor)
}

func rewriteFrame(data []byte, item, shown contracts.Envelope) ([]byte, error) {
	var err error
	for _, field := range []struct{ name, was, is string }{
		{"payload", item.Payload, shown.Payload},
		{"payload_summary", item.PayloadSummary, shown.PayloadSummary},
		{"in_reply_to", item.InReplyTo, shown.InReplyTo},
		{"source_session", item.SourceSession, shown.SourceSession},
		{"dedupe_key", item.DedupeKey, shown.DedupeKey},
	} {
		switch {
		case field.is == field.was:
		case field.is == "":
			data, err = removeFrameField(data, field.name)
		default:
			data, err = replaceFrameField(data, field.name, field.is)
		}
		if err != nil {
			return nil, err
		}
	}
	if len(item.MentionDedupeKeys) == 0 || len(shown.MentionDedupeKeys) != 0 {
		return data, nil
	}
	return removeFrameField(data, "mention_dedupe_keys")
}

func removeFrameField(data []byte, name string) ([]byte, error) {
	field, found, err := findFrameField(data, name)
	if err != nil {
		return nil, err
	}
	if !found {
		return data, nil
	}
	rest := data[field.end:]
	if field.first {
		rest = bytes.TrimPrefix(bytes.TrimLeft(rest, " \t\r\n"), []byte(","))
	}
	return slices.Concat(data[:field.start], rest), nil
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
