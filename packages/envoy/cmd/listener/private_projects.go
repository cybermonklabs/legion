package main

// private_projects.go is the listener's view of the KV bucket envoy_private_projects
// (privatebucket.Bucket): which projects are closing or private, who sees each of them, which
// Slack channels each names, and who is a limited member, as Dispatch last wrote them (D6 of
// dispatch://INFRA-6179). The listener reads the bucket and never writes or creates it, and it
// reads no other source to decide a message: no mode flag, and no call to Dispatch or the broker.

import (
	"context"
	"errors"
	"iter"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/privatebucket"
	"github.com/sjawhar/envoy/listenerwire"
)

// privateProjectsState is what the view knows of the bucket.
type privateProjectsState int

const (
	// privateProjectsStarting is a view that has had no answer yet. It is not current, and both
	// starting gates wait for its first answer (startingGate's needs), so no route meets it.
	privateProjectsStarting privateProjectsState = iota
	// privateProjectsRefused is a hub that refused the bucket under this connection's grant
	// (bus.ErrPublishDenied, read at once from the server's refusal and not by a timeout): no
	// project is closing or private and no person is limited, since the same hub refuses
	// Dispatch's write of the bucket and every access write fails with it (D15). It stands until
	// the next connection, the only time a hub's grants change, when the view opens the bucket
	// again; the view is current throughout. A view whose client connects by an nkey seed settles
	// here without asking (settleBySeed) and stands for good, since every connection of its client
	// presents the same seed.
	privateProjectsRefused
	// privateProjectsMissing is a hub that answered that the bucket does not exist while the
	// view held no key, of its copy or carried: no key exists (D6). The view asks again every
	// privatebucket.ProbeEvery, and each answer is a confirmation. Dispatch creates the bucket
	// before it writes its first key, so a new bucket's first key reaches the view at most
	// ProbeEvery after the bucket's creation.
	privateProjectsMissing
	// privateProjectsWatched is a bucket the view keeps a copy of (kvwatch.New over
	// privateProjectsCopy), confirmed by the view's own probe every ProbeEvery: a STREAM.INFO of
	// KV_envoy_private_projects that answers while the copy follows its bucket, with the stream's
	// last sequence at most the newest revision the copy has applied. So a quiet bucket stays
	// confirmed, and a stalled watch that missed a write does not.
	privateProjectsWatched
	// privateProjectsLost is a hub that answered that the bucket does not exist, or a watch whose
	// stream is gone, while the view held a key, a project's or limited-members, of its copy or
	// carried: the hub lost a bucket Dispatch wrote, so its absence says nothing of which projects
	// are private (dispatch://INFRA-6179/comment/a53f082f-52eb-4c97-ba4e-ce205843d5e7). The view
	// keeps every value it held and carries each key (carried), and is not current, and
	// limited-members reads as forged (limitedMembersForged), so it fails closed as for a silent
	// watch. It asks again every ProbeEvery; Dispatch's reconcile creates the bucket again within
	// privatebucket.ReconcileEvery, and the view is watched again once the first read of a watch of
	// that bucket completes. Dispatch creates the bucket empty and then puts each key, so the view
	// keeps each carried key for one ReconcileEvery after that watch began, whatever the new
	// bucket's first read found (dispatch://INFRA-6179/comment/edd24025-3c0b-402f-a40b-884a70ca0f27).
	privateProjectsLost
)

func (s privateProjectsState) String() string {
	switch s {
	case privateProjectsRefused:
		return "refused"
	case privateProjectsMissing:
		return "missing"
	case privateProjectsWatched:
		return "watched"
	case privateProjectsLost:
		return "lost"
	default:
		return "starting"
	}
}

// privateProjectsUnconfirmedCode is the code (listenerwire.APIError.Code) of the 503 a route
// answers while the view has failed closed: no confirmation of the bucket for longer than
// privatebucket.FailClosedAfter (refuseUnconfirmed).
const privateProjectsUnconfirmedCode = "private_projects_unconfirmed"

// privateProjectsUnconfirmedError is the error sentence of that 503.
const privateProjectsUnconfirmedError = "the listener has had no confirmation of its copy of " + privatebucket.Bucket +
	" for longer than it may serve one, so it takes no message of a project until the next confirmation"

// privateProjectsBySeedLine is the one line a view whose client connects by an nkey seed logs at
// its start (settleBySeed).
const privateProjectsBySeedLine = "private projects: the listener connects by an nkey seed, and a hub that stores a client's seed holds no private project, so the bucket is not asked for: no project is closing or private and no person is limited"

// privateProjectsChange is one change the view applied, as each function onChange registered is
// handed it. Key is the bucket key whose value changed: a project's key, or
// privatebucket.LimitedMembersKey, for a put the copy took above the key's fence, a key the copy
// removed, or a key carried from a lost bucket that the view dropped at the carry's end (endCarry).
// Key is empty when the view changed as a whole: it settled on a refusal or a missing bucket and
// dropped every value it held.
type privateProjectsChange struct {
	Key string
}

// privateProjects is the listener's view of the bucket. Every reader method is safe on a nil view,
// which is an all-public listener that is always current: a test that builds the routes without a
// view.
type privateProjects struct {
	logger *logging.Logger
	// now is the clock confirmations are measured on, which the copy's watcher reads too
	// (kvwatch.WithNow): time.Now, unless a test moves it rather than sleep.
	now func() time.Time
	// readStream is the probe's read of the bucket's stream (bus.KeyValue.ReadStreamState); a
	// test wraps it to make the stream read as ahead of the copy.
	readStream func(bus.KeyValue, context.Context) (bus.StreamState, error)

	// answered is closed at the view's first answer: a refusal, a missing bucket, or the copy's
	// first complete read.
	answered     chan struct{}
	answeredOnce sync.Once
	// reconnected wakes the run loop to open the bucket again after a reconnect.
	reconnected chan struct{}
	// ended is closed by end, which stops the run loop.
	ended   chan struct{}
	endOnce sync.Once

	mu     sync.Mutex
	client *bus.Client
	state  privateProjectsState
	// first is the first answer (answered): its state, and the hub's error that carried it (nil
	// for the copy's first complete read, and for a settle by seed, which asks the hub nothing).
	first struct {
		state privateProjectsState
		err   error
	}
	// confirmedAt is the last confirmation, on now. failedClosed says the view has logged that it
	// failed closed and not yet that it was confirmed again. unanswered says the view has logged
	// a request of the bucket the hub left unanswered and none answered since.
	confirmedAt  time.Time
	failedClosed bool
	unanswered   bool
	// values is the copy of the bucket, and applied the newest revision the copy has applied:
	// each record it took, and the last sequence of each read it completed. values keeps each
	// key's last valid value, nil for a key that has held no valid value since it was last absent:
	// a project key with a nil value is a private project whom nobody sees, and a limited-members
	// key with a nil value is a forged limited-members value (limitedMembersForged). Every reader
	// reads a key through getLocked or allLocked, which add the carried keys.
	values  kvwatch.Copy[privatebucket.Value]
	applied uint64
	// carried is each key, with its last value, that the view held when it lost its bucket
	// (privateProjectsLost) or began a read its watch marks recreated (BeginRead), and carryUntil
	// the end of the carry: one privatebucket.ReconcileEvery after the watch of the bucket found
	// again began, or after that read began. A carried key is a key of the view while the view is
	// lost and until carryUntil (carriedLocked), and the copy's value of a key wins over a carried
	// one; the loop drops the carried keys once the carry has ended (endCarry).
	carried    map[string]privatebucket.Value
	carryUntil time.Time
	watcher    *kvwatch.Watcher
	// stopped is set by end: no watcher starts after it.
	stopped   bool
	listeners []func(privateProjectsChange)
	// pending is the changes applied under mu and not yet handed to the listeners.
	pending []privateProjectsChange
}

// newPrivateProjects is a view that has had no answer yet; start begins it.
func newPrivateProjects(logger *logging.Logger) *privateProjects {
	v := &privateProjects{
		logger:      logger,
		now:         time.Now,
		readStream:  bus.KeyValue.ReadStreamState,
		answered:    make(chan struct{}),
		reconnected: make(chan struct{}, 1),
		ended:       make(chan struct{}),
	}
	v.values = v.emptyCopy()
	return v
}

// emptyCopy is a copy of the bucket that holds no key.
func (v *privateProjects) emptyCopy() kvwatch.Copy[privatebucket.Value] {
	return kvwatch.NewCopy(kvwatch.Rows[privatebucket.Value]{Decode: v.decode, Removed: v.removed})
}

// carriedLocked is the keys the view carries from a lost or recreated bucket while the carry
// lasts, under mu: while the view is lost, and until carryUntil once it has found the bucket again
// or begun the recreated read. It is nil once the carry has ended, though the loop has not dropped
// the keys yet (endCarry).
func (v *privateProjects) carriedLocked() map[string]privatebucket.Value {
	if len(v.carried) == 0 || v.state != privateProjectsLost && !v.now().Before(v.carryUntil) {
		return nil
	}
	return v.carried
}

// getLocked is key's value as the view reads it, under mu: the copy's, else the one the view
// carries from a lost or recreated bucket (carriedLocked).
func (v *privateProjects) getLocked(key string) (privatebucket.Value, bool) {
	if value, held := v.values.Get(key); held {
		return value, true
	}
	value, held := v.carriedLocked()[key]
	return value, held
}

// allLocked yields each key of the view with its value as getLocked reads it, under mu.
func (v *privateProjects) allLocked() iter.Seq2[string, privatebucket.Value] {
	return func(yield func(string, privatebucket.Value) bool) {
		for key, value := range v.values.All() {
			if !yield(key, value) {
				return
			}
		}
		for key, value := range v.carriedLocked() {
			if _, held := v.values.Get(key); !held && !yield(key, value) {
				return
			}
		}
	}
}

// holdsKeyLocked reports whether the view holds a key, a project's or limited-members, of its copy
// or carried (carriedLocked), under mu.
func (v *privateProjects) holdsKeyLocked() bool {
	return v.values.Len() > 0 || len(v.carriedLocked()) > 0
}

// carryLocked records, as the view loses its bucket or begins a recreated read, each key the view
// holds as carried, under mu: each key of its copy, with the copy's value, and each key a carry
// that lasts from an earlier loss or recreated read holds, so a second loss or recreated read
// during the carry keeps both.
func (v *privateProjects) carryLocked() {
	carried := make(map[string]privatebucket.Value, v.values.Len())
	maps.Copy(carried, v.carriedLocked())
	maps.Insert(carried, v.values.All())
	v.carried = carried
}

// endCarry drops the carried keys once the carry has ended (carriedLocked), and tells the
// listeners of each one the copy does not hold, whose removal changes what the view reads. From
// then on the view reads the bucket as Dispatch's reconcile has made it.
func (v *privateProjects) endCarry() {
	v.mu.Lock()
	ended := len(v.carried) > 0 && v.carriedLocked() == nil
	if ended {
		for _, key := range slices.Sorted(maps.Keys(v.carried)) {
			if _, held := v.values.Get(key); !held {
				v.notifyLocked(privateProjectsChange{Key: key})
			}
		}
		v.carried = nil
	}
	v.mu.Unlock()
	if ended {
		v.deliver()
	}
}

// start begins the view on client: it opens the bucket at once, then every
// privatebucket.ProbeEvery asks again (a missing or lost bucket) or probes its copy (a watched
// one), and opens the bucket again after each reconnect of client's connection. A disconnect tells
// the copy it stopped following its bucket, and the drain ends the copy's watcher. A client that
// connects by an nkey seed (bus.Client.ConnectsBySeed) is a user the hub's own configuration
// lists, and a hub that stores a client's seed holds no private project
// (dispatch://INFRA-3862/spec#b-r-envoy-isolation), so it could only refuse the bucket: the view
// asks it for nothing and settles at once (settleBySeed).
func (v *privateProjects) start(client *bus.Client) {
	if client.ConnectsBySeed() {
		v.settleBySeed()
		return
	}
	v.mu.Lock()
	v.client = client
	v.mu.Unlock()
	client.AddDisconnectHook(v.disconnected)
	client.AddReconnectHook(func(context.Context, *nats.Conn) error {
		select {
		case v.reconnected <- struct{}{}:
		default:
		}
		return nil
	})
	client.AddDrainHook(v.end)
	go v.run()
}

// settleBySeed settles the view as a refusal of the bucket settles it (privateProjectsRefused: no
// project is closing or private, no person is limited, and the view is current), without a request
// to the hub, and says so once at INFO (privateProjectsBySeedLine): nothing was refused, so it is
// no WARN.
func (v *privateProjects) settleBySeed() {
	v.mu.Lock()
	v.state = privateProjectsRefused
	v.notifyLocked(privateProjectsChange{})
	v.answerLocked(nil)
	v.mu.Unlock()
	v.logger.Info(privateProjectsBySeedLine, slog.String("bucket", privatebucket.Bucket))
	v.deliver()
}

// answeredCh is closed at the view's first answer, the dependency both starting gates wait on;
// a nil view answered before it was asked.
func (v *privateProjects) answeredCh() <-chan struct{} {
	if v == nil {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	return v.answered
}

// current reports whether the view may be acted on: a refused bucket always, and a missing or
// watched one while its last confirmation is at most privatebucket.FailClosedAfter old. A view
// that has had no answer is not current, and neither is a lost one (privateProjectsLost).
func (v *privateProjects) current() bool {
	if v == nil {
		return true
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.currentLocked()
}

func (v *privateProjects) currentLocked() bool {
	switch v.state {
	case privateProjectsRefused:
		return true
	case privateProjectsMissing, privateProjectsWatched:
		return v.now().Sub(v.confirmedAt) <= privatebucket.FailClosedAfter
	default:
		return false
	}
}

// limitedMembersForged reports whether the limited-members key holds a value that is no record and
// the view has seen no valid value of that key (S6 of dispatch://INFRA-6179), or the view has lost
// its bucket (privateProjectsLost): the relay then holds every frame to a session whose token names
// a person, or that this replica has not admitted, until a valid value arrives or the bucket answers
// again.
func (v *privateProjects) limitedMembersForged() bool {
	if v == nil {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.limitedForgedLocked()
}

// limitedForgedLocked is limitedMembersForged under mu.
func (v *privateProjects) limitedForgedLocked() bool {
	if v.state == privateProjectsLost {
		return true
	}
	limited, held := v.getLocked(privatebucket.LimitedMembersKey)
	return held && limited == nil
}

// private reports whether project is closing or private: the view holds its key, of its copy or
// carried from a lost bucket, with a value valid or not.
func (v *privateProjects) private(project string) bool {
	if v == nil || project == privatebucket.LimitedMembersKey {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	_, held := v.getLocked(project)
	return held
}

// passesPerson reports whether a session whose token names person, "" for a token that names
// none, passes project's person check (D7 of dispatch://INFRA-6179): project's last valid value
// names person, or person is "" and project has a valid value at all, since a token that names no
// person passes the check (dispatch://INFRA-3862/spec#b-r-visibility-rule). A project with no valid
// value is a private project whom nobody sees, a token naming no person among nobody, and a public
// project, which has no value, passes no one: the caller asks private first.
func (v *privateProjects) passesPerson(person, project string) bool {
	if v == nil {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	held, _ := v.getLocked(project)
	value, ok := held.(privatebucket.Project)
	return ok && (person == "" || value.Sees(person))
}

// anyPrivate reports whether the view reads any project as closing or private: it holds a
// project's key, of its copy or carried, valid or not. A nil view, and a refused, missing or empty
// bucket with no carried key, hold none.
func (v *privateProjects) anyPrivate() bool {
	if v == nil {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	for key := range v.allLocked() {
		if key != privatebucket.LimitedMembersKey {
			return true
		}
	}
	return false
}

// limitsAnyone reports whether the limited-members key may hold any person to the projects the
// person sees: its last valid value names at least one person, or the key holds a value that is
// no record and the view has no valid value of that key (limitedMembersForged). An absent key and
// a valid value that names nobody limit no one. While it is true the relay cannot tell an
// unadmitted session's person, so it holds every frame of such a session (privateVerdict).
func (v *privateProjects) limitsAnyone() bool {
	if v == nil {
		return false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.limitedForgedLocked() {
		return true
	}
	held, _ := v.getLocked(privatebucket.LimitedMembersKey)
	value, ok := held.(privatebucket.LimitedMembers)
	return ok && value.NamesAnyone()
}

// limitedProjects is the projects a limited member's session is held to (E of D9 of
// dispatch://INFRA-6179), and whether person is a limited member at all: every project the last
// valid limited-members value names for person, keeping each closing or private one only where the
// session's token lists it and that project's last valid value names person.
func (v *privateProjects) limitedProjects(person string, tokenProjects []string) (projects []string, limited bool) {
	if v == nil || person == "" {
		return nil, false
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	held, _ := v.getLocked(privatebucket.LimitedMembersKey)
	lm, ok := held.(privatebucket.LimitedMembers)
	if !ok {
		return nil, false
	}
	seen, isLimited := lm.Projects(person)
	if !isLimited {
		return nil, false
	}
	allowed := make([]string, 0, len(seen))
	for _, project := range seen {
		projHeld, isPriv := v.getLocked(project)
		if !isPriv {
			allowed = append(allowed, project)
			continue
		}
		val, valid := projHeld.(privatebucket.Project)
		if valid && slices.Contains(tokenProjects, project) && val.Sees(person) {
			allowed = append(allowed, project)
		}
	}
	return allowed, true
}

// slackChannelProject is the closing or private project whose last valid value names Slack
// channel, the first by key when two do (which Dispatch's writes refuse, D4), logged at ERROR.
func (v *privateProjects) slackChannelProject(channel string) (project string, ok bool) {
	if v == nil || channel == "" {
		return "", false
	}
	v.mu.Lock()
	matches := v.slackChannelProjectsLocked(channel)
	v.mu.Unlock()
	return v.pickSlackChannelProject(channel, matches)
}

// slackChannel is slackChannelProject in the signature webhook.SlackHandler takes, failing closed
// with an error when the view is not current (for example, if it failed closed while the request
// body was read).
func (v *privateProjects) slackChannel(channel string) (project string, ok bool, err error) {
	if !v.current() {
		return "", false, errors.New(privateProjectsUnconfirmedError)
	}
	project, ok = v.slackChannelProject(channel)
	return project, ok, nil
}

func (v *privateProjects) slackChannelProjectsLocked(channel string) []string {
	var matches []string
	for key, held := range v.allLocked() {
		value, valid := held.(privatebucket.Project)
		if valid && slices.Contains(value.SlackChannels(), channel) {
			matches = append(matches, key)
		}
	}
	return matches
}

func (v *privateProjects) pickSlackChannelProject(channel string, matches []string) (string, bool) {
	if len(matches) == 0 {
		return "", false
	}
	slices.Sort(matches)
	if len(matches) > 1 && v.logger != nil {
		v.logger.Error("private projects: more than one project names the same Slack channel; taking the first by key",
			slog.String("bucket", privatebucket.Bucket),
			slog.String("channel", channel),
			slog.String("project", matches[0]),
			slog.Any("projects", matches))
	}
	return matches[0], true
}

// onChange has f called with each change the view applies (privateProjectsChange), in order,
// after the view applied it and outside the view's lock. f runs on the goroutine that applied the
// change, the copy's watcher or the view's probe, so it returns at once and hands any work of its
// own to a goroutine it owns.
func (v *privateProjects) onChange(f func(privateProjectsChange)) {
	if v == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.listeners = append(v.listeners, f)
}

// notifyLocked records change for the listeners, under mu; deliver hands it over.
func (v *privateProjects) notifyLocked(change privateProjectsChange) {
	v.pending = append(v.pending, change)
}

// deliver hands every pending change to the listeners, outside mu.
func (v *privateProjects) deliver() {
	v.mu.Lock()
	if len(v.pending) == 0 {
		v.mu.Unlock()
		return
	}
	pending, listeners := v.pending, slices.Clone(v.listeners)
	v.pending = nil
	v.mu.Unlock()
	for _, change := range pending {
		for _, f := range listeners {
			f(change)
		}
	}
}

// run is the view's loop: the first open, then a tick every ProbeEvery and an open after each
// reconnect, until end.
func (v *privateProjects) run() {
	ticker := time.NewTicker(privatebucket.ProbeEvery)
	defer ticker.Stop()
	v.open()
	for {
		select {
		case <-v.ended:
			return
		case <-v.reconnected:
			v.open()
		case <-ticker.C:
			v.tick()
		}
	}
}

// tick is one period of the loop: the end of a carry that has ended (endCarry); nothing for a
// refused bucket, which stands until the next connection; a repair of a watcher that ended or
// needs a read; the probe of a watched copy; and another open of a bucket that is missing, lost or
// has not answered yet. Then it notes a view that has failed closed.
func (v *privateProjects) tick() {
	v.endCarry()
	v.mu.Lock()
	state, watcher := v.state, v.watcher
	v.mu.Unlock()
	switch {
	case state == privateProjectsRefused:
	case watcher != nil && (watcher.Err() != nil || watcher.NeedsRead()):
		v.open()
	case watcher != nil:
		v.probe(watcher)
	default:
		v.open()
	}
	v.noteFailedClosed()
}

// open asks the hub for the bucket on the client's current connection, within
// bus.RequestTimeout: a watched copy moves there (kvwatch.Watcher.Rewatch), and otherwise the
// bucket is opened and, when it exists, watched. A refusal settles the view refused, and a
// missing bucket settles it missing, or lost when the view holds a key (settle); a request the hub
// left unanswered changes nothing.
func (v *privateProjects) open() {
	v.mu.Lock()
	client, watcher := v.client, v.watcher
	v.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), bus.RequestTimeout)
	defer cancel()
	var err error
	if watcher != nil {
		err = watcher.Rewatch(ctx, client.Connection())
	} else {
		var kv bus.KeyValue
		if kv, err = bus.OpenKeyValue(ctx, client.Connection(), client.JS(), privatebucket.Bucket); err == nil {
			v.watch(kv)
			return
		}
	}
	switch {
	case err == nil:
		v.answeredAgain()
	case errors.Is(err, bus.ErrPublishDenied):
		v.settle(privateProjectsRefused, err)
	case bus.BucketMissing(err):
		v.settle(privateProjectsMissing, err)
	default:
		v.unansweredRequest(err)
	}
}

// watch starts a copy of the bucket kv is a handle on. Its first complete read is the view's first
// answer when the view had none, and each read it completes is a confirmation (privateProjectsCopy).
// A lost view stays lost, keeping its values, until that first read completes, and the keys it
// carries last until one privatebucket.ReconcileEvery after this watch began (carryUntil): the
// bucket found again may be one Dispatch's reconcile has created and not yet put every key in.
func (v *privateProjects) watch(kv bus.KeyValue) {
	watcher := kvwatch.New("private projects", kv, privateProjectsCopy{v}, kvwatch.WithLogger(v.logger.Slog()), kvwatch.WithNow(v.now))
	v.mu.Lock()
	if v.stopped {
		v.mu.Unlock()
		return
	}
	v.watcher = watcher
	if v.state == privateProjectsLost {
		v.carryUntil = v.now().Add(privatebucket.ReconcileEvery)
	} else {
		v.state = privateProjectsWatched
	}
	v.unanswered = false
	v.mu.Unlock()
	v.logger.Info("private projects: watching the bucket; a project's key in it makes the project private",
		slog.String("bucket", privatebucket.Bucket))
	watcher.Start()
}

// settle settles the view refused or missing, on the hub's answer cause: the copy's watcher, if
// any, ends, every value goes, carried ones too, and the answer confirms the view (a refused view
// needs none). A missing bucket, or a watch whose stream is gone, while the view holds a key, a
// project's or limited-members, of its copy or carried (carriedLocked), is a bucket the hub lost,
// not one Dispatch never created: the view settles lost (privateProjectsLost) instead, its watcher
// ends, every value stays, each key the view holds is carried (carryLocked), and nothing confirms
// it. A settle that changes the state logs it once: a refusal at WARN, as every request the
// listener's grant refuses is logged (main's grant, natsgrant.Listener, names no bucket), a lost
// bucket at WARN, and a missing bucket at INFO.
func (v *privateProjects) settle(state privateProjectsState, cause error) {
	v.mu.Lock()
	if state == privateProjectsMissing && v.holdsKeyLocked() {
		state = privateProjectsLost
	}
	watcher := v.watcher
	v.watcher = nil
	changed := v.state != state
	switch {
	case state == privateProjectsLost:
		v.carryLocked()
	case watcher != nil || changed || len(v.carried) > 0:
		v.values = v.emptyCopy()
		v.applied = 0
		v.carried = nil
		v.notifyLocked(privateProjectsChange{})
	}
	v.state = state
	restored := false
	if state != privateProjectsLost {
		restored = v.confirmLocked()
	}
	v.unanswered = false
	v.answerLocked(cause)
	v.mu.Unlock()
	if watcher != nil {
		watcher.Stop()
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), bus.RequestTimeout)
			defer cancel()
			watcher.End(ctx)
		}()
	}
	switch {
	case changed && state == privateProjectsRefused:
		v.logger.Warn("private projects: the hub refuses the bucket under this connection's grant, so no project is closing or private and no person is limited; the bucket is opened again at the next connection",
			slog.String("bucket", privatebucket.Bucket), slog.String("error", cause.Error()))
	case changed && state == privateProjectsLost:
		v.logger.Warn("private projects: the bucket is gone while the view held keys of it, so the view fails closed until the bucket answers again; asking again every "+privatebucket.ProbeEvery.String(),
			slog.String("bucket", privatebucket.Bucket), slog.String("error", cause.Error()))
	case changed:
		v.logger.Info("private projects: the bucket does not exist, so no project is closing or private and no person is limited; asking again every "+privatebucket.ProbeEvery.String(),
			slog.String("bucket", privatebucket.Bucket))
	}
	v.logRestored(restored)
	v.deliver()
}

// probe confirms watcher's copy when the bucket's stream answers while the copy follows its
// bucket and the stream's last sequence is at most the newest revision the copy has applied. A
// stream that is gone settles the view missing, or lost when the view holds a key (settle); a read
// the hub left unanswered confirms nothing.
func (v *privateProjects) probe(watcher *kvwatch.Watcher) {
	ctx, cancel := context.WithTimeout(context.Background(), bus.RequestTimeout)
	defer cancel()
	v.mu.Lock()
	read := v.readStream
	v.mu.Unlock()
	stream, err := read(watcher.KV(), ctx)
	switch {
	case bus.BucketMissing(err):
		v.settle(privateProjectsMissing, err)
		return
	case err != nil:
		v.unansweredRequest(err)
		return
	}
	v.mu.Lock()
	v.unanswered = false
	restored := false
	if v.watcher == watcher && watcher.Following() && stream.LastSeq <= v.applied {
		restored = v.confirmLocked()
	}
	v.mu.Unlock()
	v.logRestored(restored)
}

// answeredAgain is an open that moved a watched copy: its read confirms it when it completes.
func (v *privateProjects) answeredAgain() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.unanswered = false
}

// unansweredRequest logs, once for each run of them, a request of the bucket that got no answer:
// nothing is confirmed, and the view fails closed FailClosedAfter after its last confirmation.
func (v *privateProjects) unansweredRequest(err error) {
	v.mu.Lock()
	first := !v.unanswered
	v.unanswered = true
	state := v.state
	v.mu.Unlock()
	if first {
		v.logger.Warn("private projects: the hub did not answer a request of the bucket; the view fails closed if no answer confirms it within "+privatebucket.FailClosedAfter.String(),
			slog.String("bucket", privatebucket.Bucket), slog.String("state", state.String()), slog.String("error", err.Error()))
	}
}

// confirmLocked records a confirmation at now, under mu, and reports whether the view had failed
// closed before it (and had answered once), which the caller logs (logRestored). It tells the
// listeners nothing: a confirmation changes no value a session's filter is built from.
func (v *privateProjects) confirmLocked() bool {
	now := v.now()
	answered := !v.confirmedAt.IsZero()
	restored := answered && v.state != privateProjectsRefused &&
		(v.failedClosed || now.Sub(v.confirmedAt) > privatebucket.FailClosedAfter)
	v.confirmedAt = now
	v.failedClosed = false
	return restored
}

// logRestored logs a confirmation after the view failed closed.
func (v *privateProjects) logRestored(restored bool) {
	if restored {
		v.logger.Info("private projects: the bucket is confirmed again; the routes take a project's messages again",
			slog.String("bucket", privatebucket.Bucket))
	}
}

// noteFailedClosed logs, once until the next confirmation, a view whose last confirmation is
// older than FailClosedAfter. It tells the listeners nothing: failing closed changes no value a
// session's filter is built from, and the relay holds each private frame meanwhile (privateVerdict).
func (v *privateProjects) noteFailedClosed() {
	v.mu.Lock()
	failed := !v.failedClosed && (v.state == privateProjectsMissing || v.state == privateProjectsWatched) && !v.currentLocked()
	if failed {
		v.failedClosed = true
	}
	confirmedAt := v.confirmedAt
	v.mu.Unlock()
	if failed {
		v.logger.Error("private projects: no confirmation of the bucket within "+privatebucket.FailClosedAfter.String()+"; failing closed until the next one",
			slog.String("bucket", privatebucket.Bucket), slog.Time("confirmed_at", confirmedAt))
	}
}

// answerLocked records the view's first answer, under mu, and closes answered; a later answer
// changes neither.
func (v *privateProjects) answerLocked(cause error) {
	v.answeredOnce.Do(func() {
		v.first.state, v.first.err = v.state, cause
		close(v.answered)
	})
}

// disconnected tells the copy its connection was lost (kvwatch.Watcher.Disconnected): it stops
// following its bucket, so the probe confirms nothing until a read after the reconnect completes.
func (v *privateProjects) disconnected() {
	v.mu.Lock()
	watcher := v.watcher
	v.mu.Unlock()
	if watcher != nil {
		watcher.Disconnected()
	}
}

// end stops the view's loop and ends the copy's watcher within ctx, while the connection still
// carries its consumer's delete: the client's drain runs it (bus.Client.AddDrainHook).
func (v *privateProjects) end(ctx context.Context) {
	v.endOnce.Do(func() { close(v.ended) })
	v.mu.Lock()
	watcher := v.watcher
	v.watcher = nil
	v.stopped = true
	v.mu.Unlock()
	if watcher != nil {
		watcher.End(ctx)
	}
}

// decode is the copy's reading of a record (kvwatch.Rows.Decode), called under mu. A value
// privatebucket.Decode takes is the key's value. A value it refuses is logged at ERROR with its
// key and revision, never its bytes, and removes or narrows nothing: the key keeps its last valid
// value, a carried one among them (getLocked), or a nil one when it has had none, so a project key
// with no valid value yet is a private project whom nobody sees. A key that is neither
// limited-members nor a project key names nothing a reader asks of, and is kept as no key.
func (v *privateProjects) decode(entry kvwatch.Entry) (privatebucket.Value, bool, error) {
	value, err := privatebucket.Decode(entry.Key, entry.Value)
	if err == nil {
		return value, true, nil
	}
	v.logger.Error("private projects: a value of the bucket is no record of its key; the key keeps its last valid value",
		slog.String("bucket", privatebucket.Bucket), slog.String("key", entry.Key),
		slog.Uint64("revision", entry.Revision), slog.String("error", err.Error()))
	if entry.Key != privatebucket.LimitedMembersKey && !projectKeyPattern.MatchString(entry.Key) {
		return nil, false, nil
	}
	kept, _ := v.getLocked(entry.Key)
	return kept, true, nil
}

// projectKeyPattern is a whole project key (contracts.ProjectKeyPattern).
var projectKeyPattern = regexp.MustCompile(contracts.ProjectKeyPattern)

// removed records a key the copy removed (kvwatch.Rows.Removed), under mu. A key the view still
// carries from a lost or recreated bucket with the value removed reads the same after the removal,
// so it tells the listeners nothing: endCarry tells them once the carry ends. A removal whose
// carried value differs is told.
func (v *privateProjects) removed(key string, value privatebucket.Value) {
	if carried, held := v.carriedLocked()[key]; held && reflect.DeepEqual(carried, value) {
		return
	}
	v.notifyLocked(privateProjectsChange{Key: key})
}

// privateProjectsCopy is the view as the cache its watcher feeds (kvwatch.Cache).
type privateProjectsCopy struct{ v *privateProjects }

// BeginRead begins a read of the copy's bucket. The first read of a watch begun after the view
// lost its bucket (privateProjectsLost) reads a bucket created again, whose revisions number from 1
// again, so it begins as a recreated bucket's read does: the fence the lost bucket's revisions set
// goes, and so does the newest revision applied, while every value stays until the read completes.
// A read the watch marks recreated by itself (kvwatch.Read.Recreated), while the view holds a key,
// reads a bucket the hub lost and Dispatch created again before the view's own probe found it
// gone: the view carries each key it holds at the read's start (carryLocked) as a lost view does,
// for one privatebucket.ReconcileEvery from the read's start on its own clock (carryUntil), since
// Dispatch may not have put every key in the new bucket yet. A view that holds no key carries
// nothing and reads the new bucket as it is.
func (c privateProjectsCopy) BeginRead(read kvwatch.Read) {
	v := c.v
	v.mu.Lock()
	defer v.mu.Unlock()
	switch {
	case v.state == privateProjectsLost:
		read.Recreated = true
	case read.Recreated && v.holdsKeyLocked():
		v.carryLocked()
		v.carryUntil = v.now().Add(privatebucket.ReconcileEvery)
	}
	v.values.BeginRead(read)
	if read.Recreated {
		v.applied = 0
	}
}

// Apply takes one record the copy's read delivered, and tells the listeners of a put above the
// key's fence, the one record that may change the key's value: a record at or below the fence is
// one the copy took already, as every record a read of the whole bucket delivers again after a
// reconnect is, and a recreated bucket clears the fence, so each of its records is told. A record
// that removes the key is told by removed.
func (c privateProjectsCopy) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	v := c.v
	v.mu.Lock()
	changed := entry.Op == kvwatch.OpPut && entry.Revision > v.values.FenceFor(read.Epoch, entry.Key)
	// decode never answers an error: a value that is no record keeps the key's last valid value.
	_ = v.values.Delivered(entry)
	v.applied = max(v.applied, entry.Revision)
	if changed {
		v.notifyLocked(privateProjectsChange{Key: entry.Key})
	}
	v.mu.Unlock()
	v.deliver()
}

// CompleteRead completes the copy's read: it sweeps what the read did not find, counts the read's
// last sequence as applied, confirms the view, and is the view's first answer when it had none. The
// first read a lost view completes returns it to watched, which it logs at INFO; a key the lost
// bucket held, or the copy held as a recreated read began, that this read did not find is still
// read as carried until the carry ends (carriedLocked), so the sweep's removal of it changes
// nothing a reader reads until then.
func (c privateProjectsCopy) CompleteRead(read kvwatch.Read) {
	v := c.v
	v.mu.Lock()
	returned := v.state == privateProjectsLost
	if returned {
		v.state = privateProjectsWatched
	}
	v.values.CompleteRead()
	v.applied = max(v.applied, read.LastSeq)
	restored := v.confirmLocked()
	v.answerLocked(nil)
	v.mu.Unlock()
	if returned {
		v.logger.Info("private projects: the bucket answers again and the view has read it whole; the routes take a project's messages again",
			slog.String("bucket", privatebucket.Bucket))
	} else {
		v.logRestored(restored)
	}
	v.deliver()
}

// topicProject is the project contracts.SubjectProject reads in topic, and "" for a topic that
// names none: no project's (contracts.NoProject), a GitHub repository's, or no notification topic.
func topicProject(topic string) string {
	project, _, _ := contracts.SubjectProject(topic)
	if project == contracts.NoProject {
		return ""
	}
	return project
}

// heldProject is the one project of a token held to one project (ciphertoken.ProjectScopeNamed)
// that r's caller presented, and "" for any other caller.
func heldProject(r *http.Request) string {
	caller, ok := brokerCaller(r)
	if !ok || caller.ProjectScope != ciphertoken.ProjectScopeNamed || len(caller.Projects) != 1 {
		return ""
	}
	return caller.Projects[0]
}

// refuseUnconfirmed is the one fail-closed answer of the routes that store a project's message:
// while view is not current, it answers w 503 with code private_projects_unconfirmed and
// Retry-After the probe's period, records the refusal on record when the route keeps one (the
// publish and send routes; the Slack route keeps none), and reports true. A current view, and a
// nil one, answer nothing and report false.
func refuseUnconfirmed(w http.ResponseWriter, view *privateProjects, record *requestRecord) bool {
	if view.current() {
		return false
	}
	writeUnconfirmed(w, record)
	return true
}

// writeUnconfirmed answers w the 503 private_projects_unconfirmed with Retry-After the probe's
// period, and records it on record when the route keeps one: refuseUnconfirmed's answer, and the
// claim route's for a claim the view cannot decide yet (privateRoleRefusal).
func writeUnconfirmed(w http.ResponseWriter, record *requestRecord) {
	w.Header().Set("Retry-After", strconv.Itoa(int(privatebucket.ProbeEvery/time.Second)))
	writeJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Code: privateProjectsUnconfirmedCode, Error: privateProjectsUnconfirmedError})
	if record != nil {
		record.write(http.StatusServiceUnavailable, outcomePrivateProjectsUnconfirmed)
	}
}
