package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// The credential_requests list view: the reader's own credential requests, as GET
// /api/v1/credential-requests answers them to that reader. No Dispatch event moves the list: the
// secrets broker holds it, and a decision on the broker's own page reaches Dispatch only through
// its next read of the list. So a process keeps one broker reader for each login that holds a
// view there (credentialBrokerReader), which serves every view of that login: it reads the
// broker's list as the login's first view starts, again credentialBrokerPeriod after each read
// began, and again at once after the login decides or dismisses a request through Dispatch. That
// last comes from the deciding process at once (credentialBrokerReaders.decided), and to every
// other process as a notification on CredentialsDecidedChannel, sent on work of its own that the
// decision's answer does not wait for, which each process hears through its shared listener hub
// (cmd/dispatch registers CredentialDecisions on it) and its broker readers take while any of
// them runs. A read whose rows or whose answer moved marks every view of its login
// (listHub.mark), and a view's read takes the rows its login's reader holds, so the reader counts
// its broker reads itself (listHub.countRead). The kind has no floor: how often the broker is read
// is the reader's rule.

const (
	// credentialRequestsBound is how many rows a credential_requests view holds whole. The view's
	// total counts every row the broker listed.
	credentialRequestsBound = 200
	// credentialBrokerPeriod is how long a broker reader waits from the start of one read of the
	// broker's list to its next, when no decision asks for one sooner.
	credentialBrokerPeriod = 15 * time.Second
	// credentialsDecidedNotifyBound bounds the notification a decision sends, which runs on past
	// the request, since the decision went through whether or not its page still waits.
	credentialsDecidedNotifyBound = 5 * time.Second
)

// CredentialsDecidedChannel is the channel a decision through Dispatch is announced on
// (credentialBrokerReaders.decided), which every process with a broker LISTENs on through its
// shared listener hub. A notification's payload is JSON (credentialsDecided): the deciding
// person's canonical login, and the id of the process that sent it (CredentialDecisions.process).
// The process that holds that login's broker reader reads the list again at once, unless it sent
// the notification itself, whose decision read the list there already.
const CredentialsDecidedChannel = "dispatch_credentials_decided"

// credentialsDecided is a notification's payload on CredentialsDecidedChannel.
type credentialsDecided struct {
	Login   string `json:"login"`
	Process string `json:"process"`
}

// CredentialDecisions is what a process heard on CredentialsDecidedChannel, kept for its broker
// readers: cmd/dispatch's shared listener hub hands it each notification's payload (Note) and each
// LISTEN on a new connection (Connected), on the hub's own goroutine, which must not block, and the
// broker readers take what it holds (take) as it wakes them. It keeps each login a notification
// named until a take, and whether any of them came from another process: those read the login's
// list again, and the process's own read nothing more. Nothing heard is dropped, and neither side
// waits on the other. A nil one, as a process with no broker and every test that wires no hub
// has, holds nothing and announces nothing, and a decision then reaches only the process that made
// it.
type CredentialDecisions struct {
	// process is this process's id on CredentialsDecidedChannel: the notifications it sends carry
	// it (credentialBrokerReaders.decided), and Note tells them from another process's by it.
	process string
	// wake holds at most one pending signal: something was noted since the last take.
	wake chan struct{}

	mu sync.Mutex
	// heard holds each login a notification named since the last take, true once one of them
	// came from another process.
	heard map[string]bool
	// again is set by a LISTEN on a new connection: a notification sent while the hub had none
	// reached nobody, so every broker reader reads again.
	again bool
}

// NewCredentialDecisions is an empty CredentialDecisions, with a process id of its own.
func NewCredentialDecisions() *CredentialDecisions {
	return &CredentialDecisions{process: uuid.NewString(), wake: make(chan struct{}, 1), heard: map[string]bool{}}
}

// Note keeps the login payload names, a notification on CredentialsDecidedChannel, and whether
// another process sent it, until the broker readers take it; a payload that does not decode is
// dropped with a WARN. It never blocks.
func (d *CredentialDecisions) Note(payload string) {
	var decided credentialsDecided
	if err := json.Unmarshal([]byte(payload), &decided); err != nil || decided.Login == "" || decided.Process == "" {
		slog.Warn("dispatch: drop a credential decision notification that does not decode", "payload", payload, "error", err)
		return
	}
	d.mu.Lock()
	d.heard[decided.Login] = d.heard[decided.Login] || decided.Process != d.process
	d.mu.Unlock()
	signal(d.wake)
}

// Connected notes a LISTEN on a new connection, after which every broker reader reads again. It
// never blocks.
func (d *CredentialDecisions) Connected() {
	d.mu.Lock()
	d.again = true
	d.mu.Unlock()
	signal(d.wake)
}

// take answers each login a notification named since the last take, true where one came from
// another process, nil when none came, and whether a LISTEN came meanwhile, and forgets them.
func (d *CredentialDecisions) take() (heard map[string]bool, again bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.heard) > 0 {
		heard, d.heard = d.heard, map[string]bool{}
	}
	again, d.again = d.again, false
	return heard, again
}

// What a credential_requests view's body says of the broker (credentialRequestsLiveBody.Broker).
const (
	credentialBrokerAnswered    = "answered"
	credentialBrokerUnavailable = "unavailable"
	credentialBrokerNone        = "none"
)

// credentialRequestsKind is the credential_requests list view kind, whose source is s's broker
// readers (s.brokerReaders, which register makes first).
func (s *server) credentialRequestsKind() listKind {
	return listKind{
		classes: listLiveKinds[credentialRequestsLiveView],
		parse:   parseCredentialRequestsView,
		read:    s.brokerReaders.read,
		start:   s.brokerReaders.start,
	}
}

// parseCredentialRequestsView admits a credential_requests view of a credential that acts as its
// person, as GET /api/v1/credential-requests admits one (actingPerson), and refuses any other with
// that route's own code, OAUTH_SCOPE_REQUIRED, by the name /api/v1 gives it, as startAgentView
// refuses an agent view. Every view of the kind is one per reader, so its scope is empty.
func parseCredentialRequestsView(actor model.Actor, _ LiveView) (string, *LiveError) {
	if !actor.Credential.Holds(model.ScopePerson) {
		refusal := liveRefusal("", apicode.OAuthScopeRequired.V1Name(), "this socket's credential does not hold the "+
			model.ScopePerson+" scope, which a credential_requests view requires")
		return "", &refusal
	}
	return "", nil
}

// credentialLogin is the login a credential_requests view of actor lists the requests of: the
// person actor acts for (actingPersonOf), in the canonical form resolveApproverMe sends the broker.
// It is "" for a credential that does not act as a person, which the kind refuses (parse).
func credentialLogin(actor model.Actor) string {
	person, err := actingPersonOf(actor)
	if err != nil {
		return ""
	}
	return model.CanonicalLogin(person.ID)
}

// credentialBrokerReaders is one process's broker readers, one for each login that holds a
// credential_requests view on the process, and their intake of the decisions made through
// Dispatch on any process (Deps.CredentialDecisions), which runs while any reader does.
type credentialBrokerReaders struct {
	server *server
	// work counts each reader's loop and the intake, which waitBackground waits out.
	work duty.Work
	// observe, when set, is told of each read and each decision heard; tests set it before any
	// view starts.
	observe func(credentialReaderNote)

	mu      sync.Mutex
	readers map[string]*credentialBrokerReader
	// moved is closed, and replaced, as each read ends: a view's read waits on it while its login's
	// reader has not yet read.
	moved chan struct{}
	// stopIntake ends the intake of the decisions heard; nil while it does not run.
	stopIntake context.CancelFunc
}

// credentialBrokerReader reads one login's list from the broker for every view of that login on
// the process. login, reader, ctx, cancel and kick are set as it is made; the rest is under the
// readers' lock.
type credentialBrokerReader struct {
	login string
	// reader is the reader its views are read for (listReader), which its reads are counted under
	// and its marks name.
	reader string
	// ctx ends once the login's last view on the process has (cancel), and with it the loop and a
	// read under way.
	ctx    context.Context
	cancel context.CancelFunc
	// kick holds at most one pending word to read again now: the period's timer, or a decision.
	kick chan struct{}

	views int
	// readOnce is set once a read has ended. rows are every row the last read that found an answer
	// listed, in the view's order, and encoded their JSON, which the next read's rows are compared
	// with; broker is what the last read found: answered or unavailable.
	readOnce bool
	rows     []wire.PendingEntry
	encoded  []byte
	broker   string
}

// credentialReaderNote is one thing the broker readers did, for a test's observe: "read", one read
// of the broker's list for login ended (failed when it found no answer) and marked what it moved;
// "heard", the notifications of one or more decisions of login came, taken together (kicked when
// one came from another process and made a read).
type credentialReaderNote struct {
	what           string
	login          string
	failed, kicked bool
}

func newCredentialBrokerReaders(s *server) *credentialBrokerReaders {
	return &credentialBrokerReaders{server: s, readers: map[string]*credentialBrokerReader{}, moved: make(chan struct{})}
}

// read is a credential_requests view's read: the rows its login's broker reader holds, the first
// credentialRequestsBound of them, with the count of every row and what the broker answered. A
// view whose login's reader has not read yet waits for that read, which the view's start begins. A
// Dispatch with no broker answers no rows, as GET /api/v1/credential-requests answers null, and
// reads nothing.
func (b *credentialBrokerReaders) read(ctx context.Context, view *listView) (listViewAnswer, error) {
	if b.server.deps.AgentSecrets == nil {
		return listViewAnswer{body: credentialRequestsLiveBody{Broker: credentialBrokerNone}}, nil
	}
	login := credentialLogin(view.actor)
	for {
		b.mu.Lock()
		reader, moved := b.readers[login], b.moved
		if reader != nil && reader.readOnce {
			body := reader.bodyLocked()
			b.mu.Unlock()
			return listViewAnswer{body: body}, nil
		}
		b.mu.Unlock()
		select {
		case <-moved:
		case <-ctx.Done():
			return listViewAnswer{}, ctx.Err()
		}
	}
}

// bodyLocked is a view's body of the reader's rows, with the readers' lock held. Each read keeps a
// new slice of rows, so the body shares the one it holds.
func (r *credentialBrokerReader) bodyLocked() credentialRequestsLiveBody {
	pending := r.rows[:min(len(r.rows), credentialRequestsBound)]
	if pending == nil {
		pending = []wire.PendingEntry{}
	}
	return credentialRequestsLiveBody{Pending: pending, Total: len(r.rows), Broker: r.broker}
}

// start counts view on its login's broker reader, making and starting that reader for the login's
// first view on the process, and the intake of the decisions heard with the first reader, and
// answers what stops it: the login's last view stops its reader, and the last reader the intake. A
// Dispatch with no broker starts nothing.
func (b *credentialBrokerReaders) start(view *listView) func() {
	if b.server.deps.AgentSecrets == nil {
		return nil
	}
	login := credentialLogin(view.actor)
	b.mu.Lock()
	defer b.mu.Unlock()
	reader := b.readers[login]
	if reader == nil {
		if len(b.readers) == 0 {
			b.takeDecisionsLocked()
		}
		ctx, cancel := context.WithCancel(b.server.lifetime)
		reader = &credentialBrokerReader{login: login, reader: view.reader, ctx: ctx, cancel: cancel, kick: make(chan struct{}, 1)}
		b.readers[login] = reader
		b.work.Go(func() { b.run(reader) })
	}
	reader.views++
	return func() { b.leave(reader) }
}

// leave counts one view of reader's login less, and stops the reader with the login's last view,
// and the intake with the last reader.
func (b *credentialBrokerReaders) leave(reader *credentialBrokerReader) {
	b.mu.Lock()
	defer b.mu.Unlock()
	reader.views--
	if reader.views > 0 {
		return
	}
	reader.cancel()
	delete(b.readers, reader.login)
	if len(b.readers) == 0 && b.stopIntake != nil {
		b.stopIntake()
		b.stopIntake = nil
	}
}

// run is reader's loop, until its context ends: it reads the broker's list at once, then again
// once credentialBrokerPeriod has passed on the hub's clock since that read began, or a decision
// asks, whichever comes first. A word that comes during a read reads once more after it, since the
// read may have begun before the decision the word carries.
func (b *credentialBrokerReaders) run(reader *credentialBrokerReader) {
	clock := b.server.listHub.clock
	var timer hubTimer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for {
		began := clock.Now()
		b.readBroker(reader)
		if timer != nil {
			timer.Stop()
		}
		if reader.ctx.Err() != nil {
			return
		}
		timer = clock.At(began.Add(credentialBrokerPeriod), func() { signal(reader.kick) })
		select {
		case <-reader.ctx.Done():
			return
		case <-reader.kick:
		}
	}
}

// readBroker reads reader's login's list from the broker once, counts the read, and keeps its rows
// in the view's order. A read that finds no answer (the broker's refusal, relayed as a
// *cipher.Error, no answer within cipher.CallTimeout, or JSON that does not decode as
// wire.PendingResponse) keeps the rows of the read before and says the broker is unavailable.
// A read whose rows or answer moved marks every view of the login; the first marks none, since
// each view's first read waits for it.
func (b *credentialBrokerReaders) readBroker(reader *credentialBrokerReader) {
	raw, err := b.server.deps.AgentSecrets.Pending(reader.ctx, reader.login)
	if reader.ctx.Err() != nil {
		return
	}
	hub := b.server.listHub
	hub.countRead(credentialRequestsLiveView, listSourceBroker, reader.reader)
	var rows []wire.PendingEntry
	var encoded []byte
	if err == nil {
		var answer wire.PendingResponse
		if err = json.Unmarshal(raw, &answer); err == nil {
			rows = answer.Pending
			sortCredentialRequests(rows)
			encoded, err = json.Marshal(rows)
		}
	}
	b.mu.Lock()
	first := !reader.readOnce
	before := reader.broker
	moved := false
	if err == nil {
		moved = before != credentialBrokerAnswered || !bytes.Equal(encoded, reader.encoded)
		reader.rows, reader.encoded, reader.broker = rows, encoded, credentialBrokerAnswered
	} else {
		moved = before != credentialBrokerUnavailable
		reader.broker = credentialBrokerUnavailable
	}
	reader.readOnce = true
	close(b.moved)
	b.moved = make(chan struct{})
	b.mu.Unlock()
	if err != nil && before != credentialBrokerUnavailable {
		slog.Warn("dispatch: a credential_requests view's read of the secrets broker failed; its views keep their rows and say the broker is unavailable", "error", err)
	}
	if moved && !first {
		hub.mark(credentialRequestsLiveView, func(view *listView) bool { return view.reader == reader.reader })
	}
	b.note(credentialReaderNote{what: "read", login: reader.login, failed: err != nil})
}

// sortCredentialRequests sorts rows in a credential_requests view's order, by the keys the web app
// sorts a merged delta by (ORDERS.pending): pending rows, a row with no state among them, before
// expired ones, each newest first, then by record id.
func sortCredentialRequests(rows []wire.PendingEntry) {
	expired := func(row wire.PendingEntry) int {
		if row.State == "expired" {
			return 1
		}
		return 0
	}
	slices.SortFunc(rows, func(a, b wire.PendingEntry) int {
		return cmp.Or(
			cmp.Compare(expired(a), expired(b)),
			b.RequestedAt.Compare(a.RequestedAt),
			strings.Compare(a.RecordID, b.RecordID),
		)
	})
}

// takeDecisionsLocked starts the intake of the decisions this process hears
// (Deps.CredentialDecisions), with the readers' lock held, for the first reader; a process that
// hears none has no intake. What was heard while no reader ran is dropped first: every reader that
// starts now reads the broker as it starts.
func (b *credentialBrokerReaders) takeDecisionsLocked() {
	decisions := b.server.deps.CredentialDecisions
	if decisions == nil {
		return
	}
	decisions.take()
	ctx, stop := context.WithCancel(b.server.lifetime)
	b.stopIntake = stop
	b.work.Go(func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-decisions.wake:
			}
			heard, again := decisions.take()
			if again {
				b.connected()
			}
			for login, elsewhere := range heard {
				b.heard(login, elsewhere)
			}
		}
	})
}

// connected takes a LISTEN of the listener hub on a new connection, after which every reader reads
// again, since a decision announced while the hub had no connection reached nobody.
func (b *credentialBrokerReaders) connected() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, reader := range b.readers {
		signal(reader.kick)
	}
}

// heard reads login's list again at once when elsewhere, a notification of a decision that went
// through Dispatch on another process came for it (CredentialsDecidedChannel). One this process
// sent reads nothing more: its decision read the list here already (decided).
func (b *credentialBrokerReaders) heard(login string, elsewhere bool) {
	b.mu.Lock()
	reader := b.readers[login]
	kicked := elsewhere && reader != nil
	if kicked {
		signal(reader.kick)
	}
	b.mu.Unlock()
	b.note(credentialReaderNote{what: "heard", login: login, kicked: kicked})
}

// decided reads login's list again at once on this process, once a decision or a dismissal login
// made through Dispatch has had the broker's answer, and tells every other process to read it again
// too: a notification on CredentialsDecidedChannel that names this process, heard by the process
// that holds login's broker reader. The notification runs on the server's detached work, which the
// request's answer does not wait for. A process that hears none announces none
// (Deps.CredentialDecisions). A server a test builds directly has no readers, and a nil one does
// nothing.
func (b *credentialBrokerReaders) decided(ctx context.Context, login string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	if reader := b.readers[login]; reader != nil {
		signal(reader.kick)
	}
	b.mu.Unlock()
	decisions, database := b.server.deps.CredentialDecisions, b.server.deps.Store
	if decisions == nil || database == nil {
		return
	}
	// The hold mark is the goroutine's own: the request's may still hold a connection of the pool
	// while the notification runs (store.ErrNestedAcquire).
	notifying := poolguard.ForConcurrentWorker(detachedFrom(ctx))
	b.server.detached.Go(func() {
		ctx, cancel := context.WithTimeout(notifying, credentialsDecidedNotifyBound)
		defer cancel()
		if _, err := database.Pool.Exec(ctx, `select pg_notify($1, json_build_object('login', $2::text, 'process', $3::text)::text)`,
			CredentialsDecidedChannel, login, decisions.process); err != nil {
			slog.Warn("dispatch: could not tell the other processes of a credential decision; their credential_requests views read it at their next period", "error", err)
		}
	})
}

// wait returns once every reader's loop and the intake have, after the lifetime ended.
func (b *credentialBrokerReaders) wait() { b.work.Wait() }

func (b *credentialBrokerReaders) note(n credentialReaderNote) {
	if b.observe != nil {
		b.observe(n)
	}
}
