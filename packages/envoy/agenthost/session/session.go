// Package session holds a terminal session's registration, subscriptions and role.
package session

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Receiver lets registration wait for the delivery subscription to reach Envoy.
type Receiver interface {
	Subscribe(string) error
	Connected() bool
	Flush(context.Context) error
}

// Config supplies one session's disk state, listener clients and host information.
type Config struct {
	Caller     *listenerclient.Caller
	HTTP       *listenerclient.Client
	Inbound    Receiver
	StateDir   string
	FixedRole  string
	Lookup     func(string) string
	Title      func(ctx context.Context, directory, sessionID string) string
	Sources    func(context.Context) ([]abi.Source, error)
	Status     func() (transport string, build string, connected bool)
	Delivery   func() *listenerwire.SubscribeDelivery
	Registered func(abi.Answer)
	RoleEnded  func(role string)
}

// Registrar serializes listener writes for one session and keeps its heartbeat running.
type Registrar struct {
	config       Config
	gate         chan struct{}
	changed      chan struct{}
	interval     time.Duration
	fixedRole    string
	registration abi.Registration
	asked        asked
	held         roleRecord
	left         []leftRole
	role         string
	last         listenerwire.SubscribeResponse
	trouble      error
	stop         context.CancelFunc
	subscribed   bool
	closing      bool
	ended        bool
}

const offlineText = "not connected to Envoy: this holds from the next connection"

var offline = errors.New(offlineText)

// New prepares an unregistered terminal session.
func New(config Config) (*Registrar, error) {
	if config.Caller == nil || config.HTTP == nil || config.Inbound == nil || config.StateDir == "" {
		return nil, errors.New("terminal registration requires an authenticated listener caller and HTTP client, an inbound receiver, and a state directory")
	}
	if config.Lookup == nil {
		config.Lookup = os.Getenv
	}
	interval := contracts.SessionHeartbeat
	if ms, err := strconv.ParseInt(config.Lookup("ENVOY_HEARTBEAT_MS"), 10, 64); err == nil && ms > 0 && ms <= int64((1<<63-1)/time.Millisecond) {
		interval = time.Duration(ms) * time.Millisecond
	}
	var fixed string
	if config.FixedRole != "" {
		name, err := contracts.RoleClaimOf(config.FixedRole)
		if err != nil || !contracts.ValidRoleName(name.Role) {
			return nil, errors.New("Legion's fixed role has an invalid name")
		}
		fixed = name.Key
	}
	return &Registrar{config: config, gate: make(chan struct{}, 1), changed: make(chan struct{}, 1), interval: interval, fixedRole: fixed}, nil
}

func (r *Registrar) lock(ctx context.Context) error {
	select {
	case r.gate <- struct{}{}:
		if err := ctx.Err(); err != nil {
			r.unlock()
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *Registrar) unlock() { <-r.gate }

func noSession() error {
	return &agentsocket.Error{Code: "no_session", Detail: "the agent has no conversation yet"}
}

func (r *Registrar) active() bool { return r.registration.SessionID != "" && !r.closing }

// Register starts the heartbeat on the first call. Later calls refresh the same session.
func (r *Registrar) Register(ctx context.Context, spec abi.Registration) (abi.Answer, error) {
	if err := r.lock(ctx); err != nil {
		return abi.Answer{}, err
	}
	defer r.unlock()
	if r.closing {
		return abi.Answer{}, noSession()
	}
	id := spec.SessionID
	if !native.ValidSubjectToken(id) || strings.ContainsAny(id, `/\`) || len(id) > 200 {
		return abi.Answer{}, errors.New("the terminal session id is invalid")
	}
	if owner := r.config.Caller.CredentialSession(); owner != "" && owner != id {
		return abi.Answer{}, errors.New("the listener credential belongs to another session")
	}
	first := r.stop == nil
	if !first && (r.registration.SessionID != id || spec.ClientInstanceID != "" && spec.ClientInstanceID != r.registration.ClientInstanceID) {
		return abi.Answer{}, errors.New("the registrar already belongs to another session or process")
	}
	if first {
		r.registration.SessionID = id
		if err := r.loadState(); err != nil {
			r.registration = abi.Registration{}
			return abi.Answer{}, err
		}
		if spec.ClientInstanceID == "" {
			spec.ClientInstanceID = uuid.NewString()
		}
	} else {
		spec.ClientInstanceID = r.registration.ClientInstanceID
	}
	if spec.Delivery == nil {
		spec.Delivery = r.registration.Delivery
	}
	spec.Delivery = copyDelivery(spec.Delivery)
	if spec.Delivery == nil {
		spec.Delivery = &listenerwire.SubscribeDelivery{}
	}
	if spec.Delivery.Epoch == "" {
		if r.registration.Delivery != nil {
			spec.Delivery.Epoch = r.registration.Delivery.Epoch
		} else {
			spec.Delivery.Epoch = uuid.NewString()
		}
	}
	r.registration = spec
	r.registration.Capabilities = slices.Clone(spec.Capabilities)
	r.registration.HolderEpochs = maps.Clone(spec.HolderEpochs)
	r.registration.Topics = nil
	if first {
		r.asked.Topics = unique(append(slices.Clone(r.asked.Topics), spec.Topics...))
	}
	answer, err := r.register(ctx, first)
	retry := err != nil
	if consumerReady(answer) {
		retry = r.keepRole(ctx) != nil || retry
		if first {
			err = nil
		}
	}
	if first {
		work, cancel := context.WithCancel(ctx)
		r.stop = cancel
		go r.heartbeat(work, retry)
	}
	return abi.Answer(answer), err
}

func (r *Registrar) loadState() error {
	var err error
	if r.asked, err = load[asked](r.askedFile()); err != nil {
		return fmt.Errorf("read follows: %w", err)
	}
	if r.held, err = load[roleRecord](r.roleFile()); err != nil {
		return fmt.Errorf("read held role: %w", err)
	}
	if r.left, err = load[[]leftRole](r.leftFile()); err != nil {
		return fmt.Errorf("read pending role give-backs: %w", err)
	}
	return nil
}

// Refresh requests an immediate registration after a reconnect or host state change.
func (r *Registrar) Refresh() {
	select {
	case r.changed <- struct{}{}:
	default:
	}
}

func (r *Registrar) heartbeat(ctx context.Context, failed bool) {
	for {
		wait := r.interval
		if failed {
			wait = min(wait, 20*time.Second)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-r.changed:
			timer.Stop()
		case <-timer.C:
		}
		if err := r.lock(ctx); err != nil {
			return
		}
		if !r.active() {
			r.unlock()
			return
		}
		answer, err := r.register(ctx, false)
		if consumerReady(answer) {
			err = errors.Join(err, r.keepRole(ctx))
		}
		failed = err != nil
		r.unlock()
	}
}

func (r *Registrar) register(ctx context.Context, waitForReceiver bool) (answer listenerwire.SubscribeResponse, err error) {
	defer func() { r.trouble = err }()
	if !waitForReceiver && !r.config.Inbound.Connected() {
		return answer, offline
	}
	if !r.subscribed {
		if err := r.config.Inbound.Subscribe("notifications.envoy.deliver." + r.registration.SessionID); err != nil {
			return answer, err
		}
		r.subscribed = true
	}
	flushing, stop := context.WithTimeout(ctx, contracts.ListenerCallTimeout)
	defer stop()
	if err := r.config.Inbound.Flush(flushing); err != nil {
		return answer, err
	}

	body := listenerwire.SubscribeRequest(r.registration)
	body.SelfSubscribed = true
	if body.Capabilities == nil {
		body.Capabilities = []string{}
	}
	if r.config.Title != nil {
		body.Title = r.config.Title(ctx, body.Dir, body.SessionID)
	}
	r.registration.Title = body.Title
	if r.config.Delivery != nil {
		body.Delivery = r.config.Delivery()
	}
	body.Delivery = copyDelivery(body.Delivery)
	if body.Delivery == nil {
		body.Delivery = copyDelivery(r.registration.Delivery)
	}
	body.Delivery.Consumer, body.Delivery.ConfirmsGap = true, true
	if body.Delivery.Epoch == "" {
		body.Delivery.Epoch = r.registration.Delivery.Epoch
	}
	if r.role != "" && r.held.Epoch != 0 {
		if body.HolderEpochs == nil {
			body.HolderEpochs = make(map[string]uint64)
		} else {
			body.HolderEpochs = maps.Clone(body.HolderEpochs)
		}
		body.HolderEpochs[r.role] = r.held.Epoch
	}
	sources, err := r.sources(ctx)
	if err != nil {
		return answer, err
	}
	for {
		body.Topics = topicForms(r.asked.Topics)
		answer, err = r.subscribe(ctx, body, sources)
		if err == nil {
			break
		}
		changed, saveErr := r.recordRefused(err)
		if saveErr != nil || !changed {
			return answer, errors.Join(err, saveErr)
		}
	}
	if !consumerReady(answer) {
		return answer, errors.New("the listener gives the session no consumer")
	}
	r.last = answer
	if err := r.recordMissing(answer); err != nil {
		return answer, err
	}
	if r.config.Registered != nil {
		delivered := r.last
		delivered.Topics = without(delivered.Topics, topicForms(r.asked.Leaving))
		r.config.Registered(abi.Answer(delivered))
	}
	if err := r.leaveTopics(ctx); err != nil {
		return answer, err
	}
	return r.last, nil
}

func consumerReady(answer listenerwire.SubscribeResponse) bool {
	return answer.Delivery != nil && answer.Delivery.Mode == "consumer"
}

type transcriptSources struct {
	Kind     string    `json:"kind"`
	Sessions *[]string `json:"sessions,omitempty"`
}

func (r *Registrar) sources(ctx context.Context) (transcriptSources, error) {
	var statements []abi.Source
	if r.config.Sources != nil {
		var err error
		statements, err = r.config.Sources(ctx)
		if err != nil {
			return transcriptSources{}, fmt.Errorf("read transcript sources: %w", err)
		}
	}
	complete := len(statements) != 0
	ids := []string{}
	for _, source := range statements {
		complete = complete && (source.Kind == "none" || source.Kind == "sessions")
		for _, id := range source.Sessions {
			if slices.Contains(ids, id) {
				continue
			}
			if id == "" || len(utf16.Encode([]rune(id))) > 200 || len(ids) == 100 {
				complete = false
				continue
			}
			ids = append(ids, id)
		}
	}
	switch {
	case !complete:
		return transcriptSources{Kind: "incomplete", Sessions: &ids}, nil
	case len(ids) == 0:
		return transcriptSources{Kind: "none"}, nil
	default:
		return transcriptSources{Kind: "sessions", Sessions: &ids}, nil
	}
}

func (r *Registrar) subscribe(ctx context.Context, body listenerwire.SubscribeRequest, sources transcriptSources) (listenerwire.SubscribeResponse, error) {
	input := struct {
		listenerwire.SubscribeRequest
		Sources transcriptSources `json:"transcript_sources"`
	}{body, sources}
	var answer listenerwire.SubscribeResponse
	_, err := r.call(ctx, http.MethodPost, "/v1/interests/subscribe", input, &answer)
	return answer, err
}

func (r *Registrar) call(ctx context.Context, method, path string, body, answer any) (int, error) {
	bounded, cancel := context.WithTimeout(ctx, contracts.ListenerCallTimeout)
	defer cancel()
	return r.config.HTTP.Call(bounded, method, path, body, answer)
}

func copyDelivery(v *listenerwire.SubscribeDelivery) *listenerwire.SubscribeDelivery {
	if v == nil {
		return nil
	}
	out := *v
	if v.Resume != nil {
		out.Resume = new(*v.Resume)
		if v.Resume.Seq != nil {
			out.Resume.Seq = new(*v.Resume.Seq)
		}
	}
	if v.ConfirmedGap != nil {
		out.ConfirmedGap = new(*v.ConfirmedGap)
	}
	return &out
}

// Describe reports the last confirmed registry topics and current host state.
func (r *Registrar) Describe(ctx context.Context) (abi.SessionView, error) {
	if err := r.lock(ctx); err != nil {
		return abi.SessionView{}, err
	}
	defer r.unlock()
	if !r.active() {
		return abi.SessionView{}, noSession()
	}
	view := abi.SessionView{Session: r.registration.SessionID, Title: r.registration.Title, MachineID: r.last.MachineID,
		Dir: r.registration.Dir, Role: r.role, Connected: r.config.Inbound.Connected(), Topics: []abi.Topic{},
		Refused: append([]abi.TopicRefusal{}, r.asked.Refused...)}
	if r.config.Status != nil {
		view.Transport, view.Build, view.Connected = r.config.Status()
	}
	if r.trouble != nil {
		view.RegistrationError = r.trouble.Error()
	} else if !view.Connected {
		view.RegistrationError = offlineText
	}
	live := topicForms(r.asked.Topics)
	for _, topic := range unique(r.last.Topics) {
		source := "registry"
		if slices.Contains(live, topic) {
			source = "both"
		}
		view.Topics = append(view.Topics, abi.Topic{Topic: topic, Source: source})
	}
	for _, topic := range without(live, r.last.Topics) {
		view.Topics = append(view.Topics, abi.Topic{Topic: topic, Source: "live"})
	}
	return view, nil
}

// End stops the heartbeat and gives the listener only this process's registration back.
func (r *Registrar) End(ctx context.Context) error {
	if err := r.lock(ctx); err != nil {
		return err
	}
	defer r.unlock()
	if r.registration.SessionID == "" || r.ended {
		return nil
	}
	r.closing = true
	if r.stop != nil {
		r.stop()
	}
	var flushErr error
	if r.config.Inbound.Connected() {
		flushing, stop := context.WithTimeout(ctx, contracts.ListenerCallTimeout)
		defer stop()
		flushErr = r.config.Inbound.Flush(flushing)
	}
	query := url.Values{"client_instance_id": {r.registration.ClientInstanceID}}
	var answer listenerwire.DeleteSessionResponse
	_, err := r.call(ctx, http.MethodDelete, "/v1/sessions/"+url.PathEscape(r.registration.SessionID)+"?"+query.Encode(), nil, &answer)
	if err == nil && (answer.Deleted == nil || !*answer.Deleted) {
		err = fmt.Errorf("the session is still registered: %s", answer.Reason)
	}
	r.ended = err == nil
	return errors.Join(flushErr, err)
}
