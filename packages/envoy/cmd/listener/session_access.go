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
	access   *bus.DispatchSessionAccess
	mu       sync.Mutex
	lifetime context.Context
	cancel   context.CancelFunc
	logger   *logging.Logger
	pending  map[string][]listenerwire.SessionCredential
	due      []string
	settled  map[string]listenerwire.SessionCredential
	workers  int
	queued   int
	stopped  bool
}

func newReceivingReports(client *bus.Client, access *bus.DispatchSessionAccess, logger *logging.Logger) *receivingReports {
	lifetime, cancel := context.WithCancel(context.Background())
	reports := &receivingReports{
		access: access, lifetime: lifetime, cancel: cancel, logger: logger,
		pending: make(map[string][]listenerwire.SessionCredential),
		settled: make(map[string]listenerwire.SessionCredential),
	}
	client.AddDrainHook(func(context.Context) { reports.stop() })
	return reports
}

func (r *receivingReports) stop() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stopped = true
	clear(r.settled)
	clear(r.pending)
	r.due, r.queued = nil, 0
	r.cancel()
}

func (r *receivingReports) report(sessionID string, credential listenerwire.SessionCredential, settled bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if prior, found := r.settled[sessionID]; found {
		delete(r.settled, sessionID)
		settled = settled || prior.Equal(credential)
	}
	if settled || r.stopped {
		return settled
	}
	queue := r.pending[sessionID]
	if len(queue) != 0 && queue[len(queue)-1].Equal(credential) {
		return false
	}
	if r.queued == receivingReportLimit {
		r.logger.Warn("listener did not send a receiving use report because its report capacity is full",
			slog.String("session_id", sessionID))
		return false
	}
	r.pending[sessionID] = append(queue, credential.Clone())
	r.queued++
	if len(queue) != 0 {
		return false
	}
	r.due = append(r.due, sessionID)
	if r.workers < receivingReportWorkers {
		r.workers++
		go r.run()
	}
	return false
}

func (r *receivingReports) run() {
	for {
		sessionID, credential, due := r.next()
		if !due {
			return
		}
		answer, err := r.access.Request(r.lifetime, bus.DispatchSessionAccessRequest{Session: sessionID, Credential: &credential})
		if (err != nil || !answer.Allowed) && r.lifetime.Err() == nil {
			level := slog.LevelWarn
			if errors.Is(err, nats.ErrNoResponders) {
				level = slog.LevelDebug
			}
			r.logger.LogEvent(level, "listener did not record a receiving credential use. The next registration can retry",
				slog.String("session_id", sessionID), slog.Any("error", err))
		}
		r.finish(sessionID, credential, err == nil && answer.Allowed && answer.Settled)
	}
}

func (r *receivingReports) next() (sessionID string, credential listenerwire.SessionCredential, due bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.due) == 0 {
		r.workers--
		return "", listenerwire.SessionCredential{}, false
	}
	sessionID, r.due = r.due[0], r.due[1:]
	return sessionID, r.pending[sessionID][0], true
}

func (r *receivingReports) finish(sessionID string, credential listenerwire.SessionCredential, settled bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopped {
		return
	}
	if settled {
		if len(r.settled) == receivingReportLimit {
			for key := range r.settled {
				delete(r.settled, key)
				break
			}
		}
		r.settled[sessionID] = credential
	}
	r.queued--
	if queue := r.pending[sessionID][1:]; len(queue) != 0 {
		r.pending[sessionID], r.due = queue, append(r.due, sessionID)
		return
	}
	delete(r.pending, sessionID)
}

func receivingCredential(r *http.Request) listenerwire.SessionCredential {
	caller, broker := brokerCaller(r)
	credential := listenerwire.SessionCredential{Person: fold.Login(caller.Person), Projects: registeringProjects(r).Named, Broker: broker}
	if (caller.ProjectScope == ciphertoken.ProjectScopeNamed || caller.ResultsOnly) && len(credential.Projects) == 1 {
		credential.HeldTo = credential.Projects[0]
	}
	return credential
}

func (d *listenerDeps) reportReceiving(ctx context.Context, sessionID string, credential listenerwire.SessionCredential) context.Context {
	prior, _ := d.sessions.Lookup(sessionID)
	reported := reportedReceiving{credential: session.ReceivingCredential{Credential: credential.Clone()}, prior: prior}
	if held, known := prior.ReceivingCredential(); known && prior.Receiving.Settled && held.Equal(credential) {
		reported.credential.Settled = true
	}
	if d.receivingReports != nil && d.privacy.everStored() {
		reported.credential.Settled = d.receivingReports.report(sessionID, credential, reported.credential.Settled)
	}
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

var errNoRecipientQuestion = errors.New("the stored privacy answer is restricted and this process has no way to ask Dispatch about an item")

var errRecipientUndecided = errors.New("the listener could not decide whether the role's holder may take the message: the holder's registration records no credential or changed meanwhile")

type recipientVerdict struct {
	outcome                 recipientOutcome
	judged                  bool
	payload, payloadSummary string
	omitInReplyTo, seesAll  bool
	tooLarge                *bus.MessageTooLargeError
}

type recipientAccess struct {
	access  *bus.DispatchSessionAccess
	privacy *privacyAnswer
	atEdge  bool
}

func (cfg listenerDeliveryHandlerConfig) recipientAccess() recipientAccess {
	return recipientAccess{access: cfg.sessionAccess, privacy: cfg.privacy, atEdge: cfg.edge != nil}
}

func (r recipientAccess) stands() bool { return r.access != nil || r.privacy != nil }

func (r recipientAccess) public() bool {
	return !r.stands() || r.privacy.current() == bus.PrivacyAnswerOpen
}

func (r recipientAccess) asks(source string) bool { return source == "dispatch" && !r.public() }

func (r recipientAccess) judge(ctx context.Context, source string, question func(context.Context) (bus.DispatchSessionAccessRequest, bool, error), stands func(context.Context) (bool, error)) (recipientVerdict, error) {
	if !r.stands() || source != "dispatch" {
		return recipientVerdict{outcome: recipientAllowed}, nil
	}
	switch r.privacy.current() {
	case bus.PrivacyAnswerOpen:
		return recipientVerdict{outcome: recipientAllowed}, nil
	case bus.PrivacyAnswerRestricted:
	default:
		return recipientVerdict{}, errPrivacyAnswerUnknown
	}
	if r.access == nil {
		return recipientVerdict{}, errNoRecipientQuestion
	}
	request, asks, err := question(ctx)
	if err != nil || !asks {
		return recipientVerdict{}, err
	}
	verdict, err := r.ask(ctx, request)
	if err != nil {
		return recipientVerdict{}, err
	}
	if holds, err := stands(ctx); err != nil || !holds {
		return recipientVerdict{}, err
	}
	current := r.privacy.current()
	if current == "" || verdict.outcome != recipientAllowed && current != bus.PrivacyAnswerRestricted {
		return recipientVerdict{}, errPrivacyAnswerUnknown
	}
	return verdict, nil
}

func (r recipientAccess) ask(ctx context.Context, request bus.DispatchSessionAccessRequest) (recipientVerdict, error) {
	var tooLarge *bus.MessageTooLargeError
	if request.Item != nil {
		answer, err := r.access.Request(ctx, request)
		if !errors.As(err, &tooLarge) {
			return r.verdictOf(answer, err, request.Item)
		}
		request.Item, request.Named = nil, &listenerwire.SessionAccessItem{
			EventID: request.Item.EventID, SourceEventID: request.Item.SourceEventID, Topic: request.Item.Topic, Role: request.Item.Role,
		}
	}
	if _, ofIssue := contracts.IssueProject(request.Named.IssueKey); !ofIssue && (request.Named.IssueKey != "" || request.Named.EventID == "" || request.Named.SourceEventID == "") {
		return recipientVerdict{}, nil
	}
	answer, err := r.access.Request(ctx, request)
	verdict, err := r.verdictOf(answer, err, nil)
	verdict.tooLarge = tooLarge
	return verdict, err
}

func (r recipientAccess) verdictOf(answer bus.DispatchSessionAccessAnswer, err error, item *contracts.Envelope) (recipientVerdict, error) {
	switch {
	case err != nil:
		return recipientVerdict{}, err
	case !answer.Allowed && answer.PartHidden:
		return recipientVerdict{outcome: recipientPartHidden}, nil
	case !answer.Allowed:
		return recipientVerdict{outcome: recipientRefused}, nil
	}
	verdict := recipientVerdict{outcome: recipientAllowed, judged: true, payload: answer.Payload, payloadSummary: answer.PayloadSummary,
		omitInReplyTo: answer.OmitInReplyTo, seesAll: answer.SeesAll && !r.atEdge}
	if answer.OmitInReplyTo && answer.Payload == "" && item != nil {
		if verdict.payload, err = contracts.WithoutReplyParent(item.Payload); err != nil {
			return recipientVerdict{}, contracts.DecodeFault(err)
		}
	}
	return verdict, nil
}

func (cfg listenerDeliveryHandlerConfig) judgeRecipient(ctx context.Context, sessionID string, item contracts.Envelope) (recipientVerdict, error) {
	return cfg.judgeRegistered(ctx, sessionID, item.Source, itemRole(item.Topic, item.Role), bus.DispatchSessionAccessRequest{Item: &item})
}

func (cfg listenerDeliveryHandlerConfig) judgeNamed(ctx context.Context, sessionID, source string, named listenerwire.SessionAccessItem) (recipientVerdict, error) {
	return cfg.judgeRegistered(ctx, sessionID, source, itemRole(named.Topic, named.Role), bus.DispatchSessionAccessRequest{Named: &named})
}

func itemRole(topic, role string) string {
	if lane, ok := roleframe.RoleOfTopic(topic); ok {
		return lane
	}
	return role
}

func (cfg listenerDeliveryHandlerConfig) judgeRegistered(ctx context.Context, sessionID, source, role string, request bus.DispatchSessionAccessRequest) (recipientVerdict, error) {
	var asked session.SessionEntry
	return cfg.recipientAccess().judge(ctx, source, func(ctx context.Context) (bus.DispatchSessionAccessRequest, bool, error) {
		entry, found, err := cfg.sessions.StoredByWriter(ctx, sessionID)
		credential, recorded := entry.ReceivingCredential()
		asked, request.Session, request.Credential = entry, sessionID, credential
		return request, found && recorded, err
	}, func(ctx context.Context) (bool, error) {
		if holds, err := cfg.holdsRole(ctx, sessionID, role); err != nil || !holds {
			return false, err
		}
		current, found, err := cfg.sessions.StoredByWriter(ctx, sessionID)
		return found && asked.SameReceivingRegistration(current), err
	})
}

func (cfg listenerDeliveryHandlerConfig) holdsRole(ctx context.Context, sessionID, role string) (bool, error) {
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

func (cfg listenerDeliveryHandlerConfig) judgeKeptRecipient(ctx context.Context, sessionID string, item contracts.Envelope, origin string) (recipientOutcome, error) {
	recipient, err := cfg.judgeRecipient(ctx, sessionID, item)
	if recipient.outcome != recipientAllowed {
		return recipient.outcome, err
	}
	return cfg.judgePrivateProjects(sessionID, item, origin)
}

var errProjectCheckStale error = missingAnswer("the session's project check is missing or no longer counts")

func (cfg listenerDeliveryHandlerConfig) judgePrivateProjects(sessionID string, item contracts.Envelope, origin string) (recipientOutcome, error) {
	subject := contracts.LegacyAgentSubject(sessionID)
	record := privateSubject(subject, origin) != ""
	if cfg.private == nil && !record && cfg.recipientAccess().public() {
		return recipientAllowed, nil
	}
	data, err := json.Marshal(item)
	if err != nil {
		return recipientUndecided, err
	}
	scope := copyScopeOf(sessionID, subject, origin, data)
	scope.dispatchJudges = cfg.dispatchJudges()
	verdict := cfg.private.withholds(cfg.sessions, scope)
	switch verdict.action {
	case framePass:
		return recipientAllowed, nil
	case frameDrop:
		return recipientRefused, nil
	}
	if !verdict.unanswered || cfg.private == nil && !record {
		return recipientUndecided, nil
	}
	if cfg.private != nil {
		if _, readable := cfg.private.current(); !readable {
			return recipientUndecided, errPrivateProjectsUnknown
		}
	}
	return recipientUndecided, errProjectCheckStale
}

func (m *sessionRelays) recipientWithholds(ctx context.Context, sessionID string, msg bus.SessionMessage) frameVerdict {
	if !m.cfg.recipientAccess().stands() {
		return framePasses()
	}
	var item contracts.Envelope
	if err := json.Unmarshal(msg.Data, &item); err != nil {
		if m.cfg.privacy.current() == bus.PrivacyAnswerOpen {
			return framePasses()
		}
		source, _, sourceErr := roleframe.Field(msg.Data, "source")
		if sourceErr != nil || source == "dispatch" || strings.HasPrefix(contracts.PublicForm(msg.Subject), bus.DispatchTopicPrefix) {
			return frameGivesBack()
		}
		return framePasses()
	}
	if msg.Subject == dispatchStartedSubject && item.Topic == dispatchStartedSubject {
		return framePasses()
	}
	recipient, err := m.cfg.judgeRecipient(ctx, sessionID, item)
	switch {
	case recipient.outcome == recipientRefused && followsDispatchTopic(sessionID, msg):
		return frameDrops(withheldRecipientRefused)
	case recipient.outcome == recipientPartHidden:
		return frameDrops(withheldRecipientPartHidden)
	case errors.Is(err, bus.ErrAuthorizationAnswerMissing):
		return frameWaits()
	case err != nil || recipient.outcome != recipientAllowed:
		return frameGivesBack()
	case recipient.tooLarge != nil:
		return frameVerdict{action: framePass, tooLarge: recipient.tooLarge}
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

func followsDispatchTopic(sessionID string, msg bus.SessionMessage) bool {
	origin := bus.KeepOf(msg.Subject, msg.Header).Origin
	if origin != msg.Subject && !contracts.UnderPerSessionFormPrefix(origin) {
		return strings.HasPrefix(contracts.PublicForm(origin), bus.DispatchTopicPrefix)
	}
	return strings.HasPrefix(contracts.PublicForm(msg.Subject), bus.DispatchTopicPrefix) && !ownPerSessionForm(msg.Subject, sessionID)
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
	opening := bytes.IndexByte(data, '{') + 1
	start := opening
	_, err = roleframe.TopLevelJSONFields(data, func(key, value []byte) {
		at := roleframe.Offset(data, value)
		end := at + len(value)
		if roleframe.KeyNames(key, name) {
			field, found = frameField{start: start, value: at, end: end, first: start == opening}, true
		}
		start = end
	})
	return field, found, err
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
	if !recipient.seesAll {
		item.DedupeKey, item.MentionDedupeKeys = contracts.ReceiverDedupeKey(item.DedupeKey, receiver), nil
	}
	return item
}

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
