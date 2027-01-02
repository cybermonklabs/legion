package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const (
	rigSessionBeat  = time.Minute
	rigSessionRead  = 2 * time.Second
	rigSessionCall  = 5 * time.Second
	rigSessionAgain = time.Second
	rigSessionSpan  = time.Minute
)

type idleRigEnvelope struct {
	EventID        string `json:"event_id"`
	PayloadSummary string `json:"payload_summary"`
	Payload        string `json:"payload"`
}

func (e idleRigEnvelope) text() string {
	if e.Payload != "" {
		return e.Payload
	}
	return e.PayloadSummary
}

type rigSession struct {
	bus         *nats.Conn
	id, process string
	given       func(idleRigEnvelope) error

	ctx     context.Context
	stop    context.CancelFunc
	running sync.WaitGroup
	beating sync.Once
	ending  sync.Once
	mail    jetstream.ConsumeContext
	wake    chan struct{}

	reading sync.Mutex
	taking  sync.Mutex
	taken   map[string]bool

	mu    sync.Mutex
	lives bool
	roles map[string]native.HeldRole
}

func newRigSession(bus *nats.Conn, id string, given func(idleRigEnvelope) error) *rigSession {
	ctx, stop := context.WithCancel(context.Background())
	return &rigSession{bus: bus, id: id, process: strings.TrimPrefix(nats.NewInbox(), nats.InboxPrefix), given: given,
		ctx: ctx, stop: stop, wake: make(chan struct{}, 1), taken: map[string]bool{}, roles: map[string]native.HeldRole{}}
}

func (s *rigSession) until(what string, attempt func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(s.ctx, rigSessionSpan)
	defer cancel()
	for {
		call, done := context.WithTimeout(ctx, rigSessionCall)
		err := attempt(call)
		done()
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s cannot %s: %w", s.id, what, err)
		case <-time.After(rigSessionAgain):
		}
	}
}

func (s *rigSession) open(reads bool) error {
	js, err := jetstream.New(s.bus)
	if err != nil {
		return err
	}
	var queue jetstream.Consumer
	err = s.until("make its queue", func(ctx context.Context) (err error) {
		queue, err = js.CreateOrUpdateConsumer(ctx, "ENVOY_NOTIFICATIONS", jetstream.ConsumerConfig{
			Durable: "rig-" + s.id, FilterSubject: "notifications.agent." + s.id, AckPolicy: jetstream.AckExplicitPolicy,
		})
		return err
	})
	if err != nil || !reads {
		return err
	}
	if _, err := s.bus.Subscribe(native.SessionLivePrefix+s.id+".*", func(*nats.Msg) { s.wakes() }); err != nil {
		return err
	}
	if s.mail, err = queue.Consume(s.takeMail); err != nil {
		return fmt.Errorf("read the queue of %s: %w", s.id, err)
	}
	s.running.Add(1)
	go s.readRoles()
	return s.bus.Flush()
}

func (s *rigSession) says(what string, err error) {
	if err != nil && s.ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "rig session %s: %s: %v\n", s.id, what, err)
	}
}

func (s *rigSession) beat() error {
	s.mu.Lock()
	s.lives = true
	s.mu.Unlock()
	s.beating.Do(func() {
		s.running.Add(1)
		go func() {
			defer s.running.Done()
			ticker := time.NewTicker(rigSessionBeat)
			defer ticker.Stop()
			for {
				select {
				case <-s.ctx.Done():
					return
				case <-ticker.C:
					s.says("say that it lives", s.until("say that it lives", s.present))
				}
			}
		}()
	})
	return s.until("say that it lives", s.present)
}

func (s *rigSession) present(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.lives {
		return nil
	}
	_, err := presence.Write(ctx, s.bus, s.id, native.Presence{SessionID: s.id, ClientInstanceID: s.process,
		Plugin: "idle-rig", PluginVersion: "0", MachineID: "idle-rig", Host: "127.0.0.1", Dir: "/legion", Title: "idle rig",
		Capabilities: []string{"prompt_async"}})
	return err
}

func (s *rigSession) take(key string, body []byte) error {
	s.taking.Lock()
	defer s.taking.Unlock()
	if s.taken[key] {
		return nil
	}
	var item idleRigEnvelope
	if err := json.Unmarshal(body, &item); err != nil {
		return fmt.Errorf("decode message %s: %w", key, err)
	}
	if err := s.given(item); err != nil {
		return err
	}
	s.taken[key] = true
	return nil
}

func (s *rigSession) takeMail(message jetstream.Msg) {
	stored, err := message.Metadata()
	if err == nil {
		err = s.take(strconv.FormatUint(stored.Sequence.Stream, 10), message.Data())
	}
	if err == nil {
		ctx, cancel := context.WithTimeout(s.ctx, rigSessionCall)
		defer cancel()
		err = message.DoubleAck(ctx)
	}
	if err != nil {
		s.says("take a message", err)
		_ = message.NakWithDelay(rigSessionAgain)
	}
}

func (s *rigSession) wakes() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *rigSession) readRoles() {
	defer s.running.Done()
	again := time.NewTicker(rigSessionRead)
	defer again.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.wake:
		case <-again.C:
		}
		s.says("read the mail of its roles", s.readHeld())
	}
}

func (s *rigSession) held() []native.HeldRole {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Collect(maps.Values(s.roles))
}

func (s *rigSession) lost(role native.HeldRole) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.roles[role.Role] == role {
		delete(s.roles, role.Role)
	}
}

func (s *rigSession) readHeld() error {
	s.reading.Lock()
	defer s.reading.Unlock()
	var failed error
	for _, role := range s.held() {
		failed = errors.Join(failed, s.readRole(role))
	}
	return failed
}

func (s *rigSession) readRole(role native.HeldRole) error {
	for after, more := uint64(0), true; more; {
		page, err := askRoleService(s, role.Project, native.RoleCallVerbCatchup, native.RoleCatchupRequest{HeldRole: role, After: after},
			native.EncodeRoleCatchupRequest, native.DecodeRoleCatchupAnswer)
		switch {
		case err != nil:
			return err
		case page.Result == native.RoleCatchupResultUnavailable:
			return fmt.Errorf("the role service cannot read the mail of %s now", role.Role)
		case page.Result != native.RoleCatchupResultPage:
			s.lost(role)
			return nil
		}
		for _, message := range page.Copies {
			if err := s.take(message.Copy, []byte(message.Body)); err != nil {
				return err
			}
			receipt, err := askRoleService(s, role.Project, native.RoleCallVerbReceipt,
				native.RoleReceiptRequest{HeldRole: role, Copy: message.Copy, Seq: message.Seq},
				native.EncodeRoleReceiptRequest, native.DecodeRoleEndAnswer)
			if err != nil {
				return err
			}
			if receipt.Result == native.RoleEndResultUnavailable {
				return fmt.Errorf("the role service cannot take the receipt of %s for %s now", message.Copy, role.Role)
			}
		}
		after, more = page.Next, page.More
	}
	return nil
}

func (s *rigSession) claim(role string) error {
	token, ok := claim.Token(role).Project()
	if !ok {
		return fmt.Errorf("the role %s names no project", role)
	}
	project := strings.ToUpper(token)
	return s.until("claim "+role, func(context.Context) error {
		answer, err := askRoleService(s, project, native.RoleCallVerbClaim,
			native.RoleClaimRequest{Role: role, Project: project, ClientInstanceID: s.process, Mode: native.RoleClaimModeHard},
			native.EncodeRoleClaimRequest, native.DecodeRoleClaimAnswer)
		if err != nil {
			return err
		}
		if answer.Result != native.RoleClaimResultHeld {
			return fmt.Errorf("the role service answers %+v", answer)
		}
		s.mu.Lock()
		s.roles[role] = native.HeldRole{Role: role, Project: project, HolderEpoch: answer.HolderEpoch}
		s.mu.Unlock()
		s.wakes()
		return nil
	})
}

func (s *rigSession) release() error {
	s.reading.Lock()
	defer s.reading.Unlock()
	for _, role := range s.held() {
		err := s.until("release "+role.Role, func(context.Context) error {
			answer, err := askRoleService(s, role.Project, native.RoleCallVerbRelease,
				native.RoleReleaseRequest{HeldRole: role, Mode: native.RoleReleaseModeRelease},
				native.EncodeRoleReleaseRequest, native.DecodeRoleEndAnswer)
			if err == nil && answer.Result == native.RoleEndResultUnavailable {
				err = errors.New("the role service cannot do it now")
			}
			return err
		})
		if err != nil {
			return err
		}
		s.lost(role)
	}
	return nil
}

func (s *rigSession) leave() error {
	released := s.release()
	s.mu.Lock()
	lived := s.lives
	s.lives = false
	s.mu.Unlock()
	if !lived {
		return released
	}
	return errors.Join(released, s.until("say that it ended", func(ctx context.Context) error {
		return presence.End(ctx, s.bus, s.id, s.process)
	}))
}

func (s *rigSession) end() error {
	var left error
	s.ending.Do(func() {
		left = s.leave()
		s.stop()
		if s.mail != nil {
			s.mail.Stop()
			<-s.mail.Closed()
		}
		s.running.Wait()
	})
	return left
}

func rigSessionScope(project string) native.CanonicalScope {
	return native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{project}, Owner: "owner-1", OnBehalfOf: "person:ada@example.com"}
}

func askRoleService[Q, A any](s *rigSession, project, verb string, question Q, encode func(Q) ([]byte, error), decode func([]byte) (A, error)) (A, error) {
	var none A
	request, err := encode(question)
	if err != nil {
		return none, err
	}
	ctx, cancel := context.WithTimeout(s.ctx, rigSessionCall)
	defer cancel()
	said, err := callRoleService(ctx, s.bus, s.id, project, verb, request)
	if err != nil {
		return none, err
	}
	return decode(said)
}

func callRoleService(ctx context.Context, bus *nats.Conn, session, project, verb string, request []byte) ([]byte, error) {
	scope := rigSessionScope(project)
	contextID, err := scope.ContextID(session)
	if err != nil {
		return nil, err
	}
	subject, err := native.RoleCallSubject(verb, session, contextID)
	if err != nil {
		return nil, err
	}
	replies, err := native.RoleServiceReplyPrefix(native.RoleCallerSession, session, contextID)
	if err != nil {
		return nil, err
	}
	authority, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &scope})
	if err != nil {
		return nil, err
	}
	answers, err := bus.SubscribeSync(replies + "." + strings.TrimPrefix(nats.NewInbox(), nats.InboxPrefix))
	if err != nil {
		return nil, err
	}
	defer func() { _ = answers.Unsubscribe() }()
	if err := bus.PublishMsg(&nats.Msg{Subject: subject, Reply: answers.Subject, Header: nats.Header{native.RoleAuthorityHeader: {string(authority)}}, Data: request}); err != nil {
		return nil, err
	}
	answer, err := answers.NextMsgWithContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("the role service does not answer the %s of %s: %w", verb, session, err)
	}
	return answer.Data, nil
}
