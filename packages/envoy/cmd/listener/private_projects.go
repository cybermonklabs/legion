package main

// private_projects.go is the listener's view of the KV bucket envoy_private_projects
// (privatebucket.Bucket): which projects are closing or private, who sees each of them, which
// Slack channels each names, and who is a limited member, as Dispatch last wrote them. The
// listener reads the bucket and never writes or creates it, and it reads no other source to
// decide a message: no mode flag, and no call to Dispatch or the broker.

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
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
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/privatebucket"
)

// privateProjectsState is what the view knows of the bucket.
type privateProjectsState int

const (
	// privateProjectsStarting is a view that has had no answer yet. It is not current, and both
	// starting gates wait for its first answer (startingGate's needs), so no route meets it.
	privateProjectsStarting privateProjectsState = iota
	// privateProjectsRefused is a hub that refused the bucket under this connection's grant
	// (bus.ErrPublishDenied, read at once from the server's refusal and not by a timeout) while the
	// view held no key: no project is closing or private and no person is limited, since the same
	// hub refuses Dispatch's write of the bucket and every access write fails with it. It stands
	// until the next connection, the only time a hub's grants change, when the view opens the
	// bucket again; the view is current throughout. A view whose client connects by an nkey seed
	// settles here without asking (settleBySeed) and stands for good, since every connection of its
	// client presents the same seed.
	privateProjectsRefused
	// privateProjectsMissing is a hub that answered that the bucket does not exist while the view
	// held no key, of its copy, carried or in the held set: no key exists. The view asks again
	// every privatebucket.ProbeEvery, and each answer is a confirmation. Dispatch creates the
	// bucket before it writes its first key, so a new bucket's first key reaches the view at most
	// ProbeEvery after the bucket's creation.
	privateProjectsMissing
	// privateProjectsWatched is a bucket the view keeps a copy of (kvwatch.New over
	// privateProjectsCopy), confirmed by the view's own probe every ProbeEvery: a STREAM.INFO of
	// KV_envoy_private_projects that answers while the copy follows its bucket, with the stream's
	// last sequence at most the newest revision the copy has applied. So a quiet bucket stays
	// confirmed, and a stalled watch that missed a write does not.
	privateProjectsWatched
	// privateProjectsLost is a hub that refused the bucket or answered that it does not exist, or a
	// watch whose stream is gone, while the view held a key, a project's or limited-members, of its
	// copy, carried or in the held set: the hub lost a bucket Dispatch wrote, or the grant that read
	// it, so its absence says nothing of which projects are private. The view
	// keeps every value it held and carries each key (carried), and is not current, so every
	// project answers unknown, as for a silent watch, and a person's limitation follows the last
	// valid limited-members value the view holds, unknown where it holds none (limitation). It
	// asks again every ProbeEvery; Dispatch's reconcile creates the bucket again within
	// privatebucket.ReconcileEvery, and the view is watched again once the first read of a watch of
	// that bucket completes. Dispatch creates the bucket and then puts its key list and each key, so
	// the view keeps each carried key for one ReconcileEvery after that watch began, whatever the
	// new bucket's first read found, and past that each carried key the new bucket does not hold
	// until a key list of the new bucket leaves it out or a marker removes it (lost).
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
// answers while the view answers unknown for the message's project (refuseUnknown), or, on the
// Slack route, for any project, and the claim route for a claim it cannot decide yet, and the one
// apiAuth answers a broker token that names a person whose limitation the view cannot tell.
const privateProjectsUnconfirmedCode = listenerwire.CodePrivateProjectsUnconfirmed

// privateProjectsUnconfirmedError is the error sentence of that 503.
const privateProjectsUnconfirmedError = "the listener cannot yet tell from its copy of " + privatebucket.Bucket +
	" whether the project is private (the copy is unconfirmed or lost, or holds the project's key with no valid value), so it takes no message of that project until it can"

// privateProjectsBySeedLine is the one line a view whose client connects by an nkey seed logs at
// its start (settleBySeed).
const privateProjectsBySeedLine = "private projects: the listener connects by an nkey seed, and a hub that stores a client's seed holds no private project, so the bucket is not asked for: no project is closing or private and no person is limited"

// privateProjectsChange is one change the view applied, as each function onChange registered is
// handed it. Key is the bucket key whose answer may have changed: a project's key, or
// privatebucket.LimitedMembersKey, for a put the copy took above the key's fence, a key the copy
// removed or lost, a lost key a marker or a key list resolved, a key one key list names and the
// list before it did not, or a key carried from a lost bucket that the view dropped at the carry's
// end (endCarry). Key is empty when the view changed as a whole: it settled on a refusal or a
// missing bucket and dropped every value it held, or its copy gained or lost its key list, which
// decides every project's answer (listMissingLocked).
type privateProjectsChange struct {
	Key string
}

// privateProjects is the listener's view of the bucket. It answers two questions, each under its
// lock: whether a project is public, private or unknown (project), and whether a person is a
// limited member, and to which projects (limitation). Every reader of the view asks one of them,
// and decides nothing from the view by a rule of its own. The view is a required value: there is
// no nil view, and every holder of one is handed it where it is built.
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
	// each record it took, and the last sequence of each read it completed, so applied above 0 says
	// the bucket's stream has stored a message (listMissingLocked). values keeps each
	// key's last valid value, nil for a key that has held no valid value since it was last absent:
	// a project key with a nil value, and a limited-members key with a nil value, answer unknown,
	// and a key list key with a nil value answers as no list. Beside each value it keeps the times a
	// person began to be owed the project's private messages, and the span the copy applied it in
	// (heldValue).
	values  kvwatch.Copy[heldValue]
	applied uint64
	// read counts non-retired completed reads across watcher replacements, starting at 1.
	read uint64
	// completed is the greatest completed (copy generation, stream read) pair, not necessarily
	// the last to finish: overlapping attempts can install and complete out of start order.
	completed privateProjectsRead
	// completedChanged is made only by a blocked waitReadAfter, then closed and cleared when
	// completed advances. Reads allocate no channel when nobody waits.
	completedChanged chan struct{}
	// span numbers the stretches in which the view applied every record of its bucket as the
	// bucket stored it: it moves at each gap (gapLocked), and the view's one gap test
	// (unbrokenLocked) reads it. It starts at 1, so the zero span, of a value the view did not
	// apply itself (decode), is never the view's.
	span uint64
	// held is each key, a project's or limited-members, the view has held since it last saw that
	// key go: a key enters it when the copy stores it, and leaves it only once the view saw it go: a
	// delete or purge marker the watch applied, or a key list the view applied after it lost the key
	// that does not name it (lost); a key the view carries leaves it at the end of the carry once one
	// of those has resolved it (endCarry). A complete read that does not find a key, with no marker,
	// loses the key and keeps it here (removed). So it holds every key of the copy, every carried
	// one and every lost one, and never the key list's key. While a key is in it, it never answers
	// public or no one limited, whatever the view's state, so a settle, a lost bucket, a recreated
	// one or a purged stream can never turn a project public that the view did not see made public.
	held map[string]struct{}
	// lost is each key of the held set that the view lost and nothing has resolved since: a key a
	// complete read did not find, with no delete or purge marker the watch applied (removed while
	// sweeping), and a key the copy held when the view began a carry (carryLocked). A key leaves it
	// when the copy stores it again (stored), at a marker of it the watch applies (removed, Apply),
	// or at a key list the view applies after the loss that does not name it (listAppliedLocked).
	// Each holds listMark as it stood at the loss, so a list of the read that found the loss, or one
	// read again, resolves nothing.
	lost map[string]listMark
	// listMark is the newest valid key list record the view applied (listAppliedLocked).
	listMark listMark
	// sweeping is set while the copy's complete read removes each key it did not find
	// (CompleteRead), so removed tells that loss from a marker's removal.
	sweeping bool
	// carried is each key, with its last value, that the view held when it lost its bucket
	// (privateProjectsLost) or began a read its watch marks recreated (BeginRead), and carryUntil
	// the end of the carry: one privatebucket.ReconcileEvery after the watch of the bucket found
	// again began, or after that read began. A carried key stays in the held set, so it answers
	// unknown until the copy holds it with a valid value, or the carry ends after the view saw it go
	// (lost); its carried value is the last valid value a record of no valid value keeps (decode).
	// The loop drops the carried values once the carry has ended (endCarry).
	carried    map[string]heldValue
	carryUntil time.Time
	watcher    *kvwatch.Watcher
	// generation moves each time the view retires its watcher (retireLocked): at each settle and
	// at end. A watcher's copy holds the generation the view installed it in (watch), and a
	// callback of a copy whose generation the view has moved past changes nothing in the view
	// (privateProjectsCopy.retiredLocked): a callback that waited on mu while the view retired its
	// watcher lands after it.
	generation uint64
	// stopped is set by end: no watcher starts after it.
	stopped   bool
	listeners []func(privateProjectsChange)
	// pending is the changes applied under mu and not yet handed to the listeners.
	pending []privateProjectsChange
	// waiting is what the listener's writers deferred until the view answers a project public or
	// private (whenAnswered), by the key each waits under.
	waiting map[string]answerWait
}

// privateProjectsRead identifies an attempt within the view, across watcher replacements.
type privateProjectsRead struct {
	generation uint64
	streamRead uint64
}

// after reports whether r began after the sampled boundary, including a later copy generation.
func (r privateProjectsRead) after(generation, streamRead uint64) bool {
	return r.generation > generation || r.generation == generation && r.streamRead > streamRead
}

// waitReadAfter waits for a completed read that began after the sampled boundary. The identity
// and change channel are read together under mu, so neither an early completion nor a later
// completion of an older overlapping attempt can hide a qualifying read.
func (v *privateProjects) waitReadAfter(ctx context.Context, generation, streamRead uint64) error {
	for {
		v.mu.Lock()
		if v.completed.after(generation, streamRead) {
			v.mu.Unlock()
			return nil
		}
		if v.completedChanged == nil {
			v.completedChanged = make(chan struct{})
		}
		changed := v.completedChanged
		v.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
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
		held:        map[string]struct{}{},
		lost:        map[string]listMark{},
		span:        1,
	}
	v.values = v.emptyCopy()
	return v
}

// heldValue is a key's value as the view holds it, with what the rewind rule reads of it
// (privateFilter, owedSinceLocked): namedAt, for each person the value names whom the view saw a
// value of the key begin to name, the stored time (kvwatch.Entry.Created, on the clock of the
// server that stored it) of the put the copy applied that named them, and span, the view's span
// the copy applied the value in. A session of any other person, and a token that names no person,
// was owed the project's private messages from the value's own privatebucket.Project.PrivateSince:
// Dispatch stores the project's events in the private form from the key's first put on, and
// writes that put's time unchanged at each later put. decode records a person's time only where
// the copy applied the key's previous valid value itself and the view has had no gap since
// (unbrokenLocked), keeps it at each later put that still names them, takes the time of the put
// that names them again after a removal, and drops it from a value that no longer names them. A
// named-at time taken across a gap could be a later put's than the one that began to name the
// person, and lose what the session was owed between the two; private_since can only repeat
// messages. A record that is no value of its key keeps the value it replaced with no span. A key
// that has held no valid value since the view last saw it absent holds no value, and firstRecord,
// the stored time of the first record of it the copy applied: the earliest moment the view knew
// the key, from which the project's messages may be stored in the private form, and with no
// private_since to read, the time a write that gives the project's private form restarts from.
type heldValue struct {
	value       privatebucket.Value
	namedAt     map[string]time.Time
	span        uint64
	firstRecord time.Time
}

// emptyCopy is a copy of the bucket that holds no key. Each key it stores enters the held set.
func (v *privateProjects) emptyCopy() kvwatch.Copy[heldValue] {
	return kvwatch.NewCopy(kvwatch.Rows[heldValue]{Decode: v.decode, Stored: v.stored, Removed: v.removed})
}

// carriedLocked is the keys the view carries from a lost or recreated bucket while the carry
// lasts, under mu: while the view is lost, and until carryUntil once it has found the bucket again
// or begun the recreated read. It is nil once the carry has ended, though the loop has not dropped
// the keys yet (endCarry).
func (v *privateProjects) carriedLocked() map[string]heldValue {
	if len(v.carried) == 0 || v.state != privateProjectsLost && !v.now().Before(v.carryUntil) {
		return nil
	}
	return v.carried
}

// getLocked is key's last value as the view holds it, under mu: the copy's, else the one the view
// carries from a lost or recreated bucket (carriedLocked).
func (v *privateProjects) getLocked(key string) (heldValue, bool) {
	if held, ok := v.values.Get(key); ok {
		return held, true
	}
	held, ok := v.carriedLocked()[key]
	return held, ok
}

// holdsKeyLocked reports whether the view holds a key, a project's or limited-members, of its copy,
// carried, or in the held set, under mu: the held set holds each key of the other two, so a view
// whose held set is empty has never held a key, or has seen each one go.
func (v *privateProjects) holdsKeyLocked() bool {
	return len(v.held) > 0
}

// carryLocked records, as the view loses its bucket or begins a recreated read, each key the view
// holds as carried, under mu: each key of its copy, with the copy's value, and each key an earlier
// loss or recreated read carries still, whether or not that carry has ended, so a second loss or
// recreated read keeps both. Each key of the copy is lost from here (lost), as of the newest key
// list the view applied, until the new bucket holds it, a marker removes it or a list after this
// one leaves it out; the end of this carry (endCarry) takes out of the held set each carried key
// the copy does not hold and one of those resolved. The key list itself is no key the view holds,
// and is not carried.
func (v *privateProjects) carryLocked() {
	carried := make(map[string]heldValue, v.values.Len()+len(v.carried))
	maps.Copy(carried, v.carried)
	for key, held := range v.values.All() {
		if key == privatebucket.KeyListKey {
			continue
		}
		carried[key] = held
		if _, lost := v.lost[key]; !lost {
			v.lost[key] = v.listMark
		}
	}
	v.carried = carried
}

// endCarry drops the carried keys once the carry has ended (carriedLocked), takes each one the copy
// does not hold and nothing left lost out of the held set, and tells the listeners of it, whose
// removal changes what the view reads. A carried key still lost stays in the held set, answering
// unknown, until Dispatch writes it, a marker removes it or a key list leaves it out: a carry's end
// is no sight of the key going. From then on the view reads the bucket as Dispatch's reconcile has
// made it.
func (v *privateProjects) endCarry() {
	v.mu.Lock()
	ended := len(v.carried) > 0 && v.carriedLocked() == nil
	if ended {
		for _, key := range slices.Sorted(maps.Keys(v.carried)) {
			_, copied := v.values.Get(key)
			_, lost := v.lost[key]
			if !copied && !lost {
				delete(v.held, key)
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

// resolveLocked records, under mu, that the view saw key go after it lost it or as its copy
// removed it: a marker the watch applied, or a key list applied after the loss that does not name
// it. The key is lost no more, and leaves the held set, unless the view carries it, whose carry's
// end then takes it out (endCarry).
func (v *privateProjects) resolveLocked(key string) {
	delete(v.lost, key)
	if _, carried := v.carried[key]; !carried {
		delete(v.held, key)
	}
}

// listMark names one key list record the view applied: the stream it was read from
// (kvwatch.Read.Stream, the stream's creation time) and its revision.
type listMark struct {
	stream   time.Time
	revision uint64
}

// after reports whether m is a record the view applied after the one at: of another stream (a
// bucket created again, whose revisions number from 1 again), or later in the same one. A record
// read again, as every read of the whole bucket delivers it, is not after itself.
func (m listMark) after(at listMark) bool {
	return !m.stream.Equal(at.stream) || m.revision > at.revision
}

// listLocked is the valid key list the copy holds, under mu, and false where it holds none: no
// record of the key list's key, or none valid since the copy last lacked the key. A list the view
// carries counts for nothing here: only the bucket the view reads now names what Dispatch holds.
func (v *privateProjects) listLocked() (privatebucket.KeyList, bool) {
	held, _ := v.values.Get(privatebucket.KeyListKey)
	list, ok := held.value.(privatebucket.KeyList)
	return list, ok
}

// listedLocked reports, under mu, whether the copy's valid key list names key: a key Dispatch
// holds, which answers unknown while the copy lacks it.
func (v *privateProjects) listedLocked(key string) bool {
	list, ok := v.listLocked()
	return ok && list.Names(key)
}

// listMissingLocked reports, under mu, whether the bucket's stream has stored a message (applied
// above 0) while the copy holds no valid key list: Dispatch writes the list from its first write
// of the bucket, so the copy cannot tell which keys Dispatch holds, as after a purge of the stream,
// which leaves no marker. Every project then answers unknown and no person is taken as no limited
// member. A stream that has stored nothing answers as it did before the list.
func (v *privateProjects) listMissingLocked() bool {
	_, ok := v.listLocked()
	return v.applied > 0 && !ok
}

// start begins the view on client: it opens the bucket at once, then every
// privatebucket.ProbeEvery asks again (a missing or lost bucket) or probes its copy (a watched
// one), and opens the bucket again after each reconnect of client's connection. A disconnect tells
// the copy it stopped following its bucket, and the drain ends the copy's watcher. A client that
// connects by an nkey seed (bus.Client.ConnectsBySeed) is a user the hub's own configuration
// lists, and a hub that stores a client's seed holds no private project, so it could only refuse
// the bucket: the view asks it for nothing and settles at once (settleBySeed).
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

// answeredCh is closed at the view's first answer, the dependency both starting gates wait on.
func (v *privateProjects) answeredCh() <-chan struct{} {
	return v.answered
}

// currentLocked reports whether the view may be acted on, under mu: a refused bucket always, and a
// missing or watched one while its last confirmation is at most privatebucket.FailClosedAfter old.
// A view that has had no answer is not current, and neither is a lost one (privateProjectsLost).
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

// projectState is the view's answer for one project (projectAnswer).
type projectState uint8

const (
	// projectUnknown is a project the view cannot tell public or private now: the view has had no
	// answer yet, or is not current, or holds the project's key with no valid value, or holds it in
	// its held set alone (carried from a lost or recreated bucket, lost from a complete read with no
	// marker, or not yet seen to go), or its copy's key list names the key and the copy lacks it, or
	// the bucket's stream has stored a message and the copy holds no key list. A message
	// of such a project is stored in its private form, or refused 503, and never in its public
	// form. It is the zero value, so an answer nothing filled in fails closed.
	projectUnknown projectState = iota
	// projectPublic is a project whose messages take the public form: the view is current, holds no
	// key of it and has not held one since it last saw that key go, and its copy's key list does not
	// name it, or the bucket's stream has stored nothing; or the view never held any key and the hub
	// refused the bucket or holds none, so nothing is private.
	projectPublic
	// projectPrivate is a closing or private project: the view is current and its copy holds the
	// project's key with a valid value.
	projectPrivate
)

func (s projectState) String() string {
	switch s {
	case projectPublic:
		return "public"
	case projectPrivate:
		return "private"
	default:
		return "unknown"
	}
}

// projectAnswer is the view's one answer for a project (privateProjects.project): its state and,
// for a private project, the valid value its key holds.
type projectAnswer struct {
	project string
	state   projectState
	value   privatebucket.Project
}

// public reports whether the project's messages take the public form.
func (a projectAnswer) public() bool { return a.state == projectPublic }

// unknown reports whether the view cannot tell the project public or private now, so nothing of it
// is stored where only one form is read (whenAnswered).
func (a projectAnswer) unknown() bool { return a.state == projectUnknown }

// form is subject, a notification subject in its public form, in the form of the project's
// messages: subject itself for a public project, and its private form,
// private.<project>.<subject> (contracts.PrivateSubject), for a private or an unknown one.
func (a projectAnswer) form(subject string) string {
	if a.public() {
		return subject
	}
	return contracts.PrivateSubject(a.project, subject)
}

// seenBy reports whether a session whose verified token lists projects, for person ("" for a
// token that names none), sees the project: its token lists it, and the project is public, or
// private with a value that names person. A token that names no person passes a private
// project's value, since the person check holds only a person to a project's people. No session
// sees an unknown project.
func (a projectAnswer) seenBy(projects []string, person string) bool {
	if !slices.Contains(projects, a.project) {
		return false
	}
	switch a.state {
	case projectPublic:
		return true
	case projectPrivate:
		return person == "" || a.value.Sees(person)
	default:
		return false
	}
}

// project is the view's one answer for project (projectAnswer), read under mu.
func (v *privateProjects) project(project string) projectAnswer {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.projectLocked(project)
}

// filterAnswer is the view's answer for a project's private form in a session's consumer filter
// (privateProjects.privateFilter): whether the filter carries it; the time a write that gives the
// consumer that form restarts it from, zero where such a write restarts nothing; and waits, whether
// the view answers the project unknown and holds no value of its key, valid or not, so no write may
// give a consumer the project's private form yet, by its name or by "*".
type filterAnswer struct {
	filters   bool
	restartAt time.Time
	waits     bool
}

// privateFilter is project's private form in the consumer filter of a session whose token, or
// stored record, lists projects, for person ("" for one that names none), read under mu: the one
// answer both the filter rule (sessionDelivery.privateFilterProjects) and the rewind rule
// (sessionDelivery.gainedKeys) read, so a filter never gains a project's private form that no
// write could restart the consumer for.
//
// A project projects does not list is in no filter, and neither is one the view answers public.
// A project the view answers private is in the filter of a session that sees it
// (projectAnswer.seenBy), and a write that gives the form restarts the consumer from the latest
// moment from which the session was owed the project's private messages (owedSinceLocked).
//
// A project the view answers unknown is in the filter, with that same restart, only where the last
// valid value the view holds of its key, of its copy or carried (getLocked), names person, or
// person is "": its frames reach the relay, which holds them until the view can tell the project
// (sessionRelays.privateVerdict), and the view may have applied that value and gone unknown before
// the write. Where that value does not name person, the answer is no filter and no restart: the
// view may meanwhile have missed a put that names the person, and a form gained then without a
// restart would be in the filter already when the view applies that put, so no later write would
// restart the consumer for what it passed over since. The form is added, with its restart, by the
// write once the view names the person.
//
// Where the view holds the key with no valid value, as a key whose only records are no record of
// it, the form is in the filter, and a write that gives it restarts the consumer at the stored time
// of the first such record the view applied (heldValue.firstRecord): there is no private_since to
// read, and the project's messages may be stored in the private form from that moment on. Where the
// view holds no value of the key at all, as for a key put while the copy did not follow, the answer
// waits: the form stays out of the filter until the view can tell the project, and the write that
// gives it then restarts the consumer.
func (v *privateProjects) privateFilter(project string, projects []string, person string) filterAnswer {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !slices.Contains(projects, project) {
		return filterAnswer{}
	}
	answer := v.projectLocked(project)
	held, _ := v.getLocked(project)
	switch answer.state {
	case projectPrivate:
		if !answer.seenBy(projects, person) {
			return filterAnswer{}
		}
		return filterAnswer{filters: true, restartAt: v.owedSinceLocked(held, answer.value, person)}
	case projectUnknown:
		value, valid := held.value.(privatebucket.Project)
		switch {
		case !valid && held.firstRecord.IsZero():
			return filterAnswer{waits: true}
		case !valid:
			return filterAnswer{filters: true, restartAt: held.firstRecord}
		case person != "" && !value.Sees(person):
			return filterAnswer{}
		}
		return filterAnswer{filters: true, restartAt: v.owedSinceLocked(held, value, person)}
	default:
		return filterAnswer{}
	}
}

// owedSinceLocked is the latest moment from which a session of person ("" for a token that names
// none) was owed the private messages of the project whose valid value held holds, under mu: the
// time of the put that began to name person (heldValue.namedAt) where the view recorded one and
// has had no gap since it applied held (unbrokenLocked), and the value's private_since otherwise,
// which can only hand the session again what it was handed already.
func (v *privateProjects) owedSinceLocked(held heldValue, value privatebucket.Project, person string) time.Time {
	if at, named := held.namedAt[person]; named && v.unbrokenLocked(held) {
		return at
	}
	return value.PrivateSince()
}

// unbrokenLocked is the view's one gap test, under mu: whether held is a value the copy applied
// itself in the view's current span, which no gap has ended since (gapLocked), and the view is
// current. The copy's watch then delivered every record of the key after held, in the order the
// bucket stored them, so a value of the key it applies next follows held with no put between
// them, and a person that value names whom held does not was first named by its put.
func (v *privateProjects) unbrokenLocked(held heldValue) bool {
	return held.span == v.span && v.currentLocked()
}

// gapLocked records a gap in what the view applied, under mu: every value it holds keeps the span
// it was applied in, which unbrokenLocked no longer reads as the view's, so every person of every
// key is owed from the value's private_since until the view sees a value begin to name them again.
// A gap is each watcher the view retires (retireLocked) or each read it begins (BeginRead), the
// read of a bucket found again or created again among them; a disconnect, after which the copy
// does not follow its bucket (disconnected); and a confirmation after the view was not current
// (confirmLocked). Each carry begins at one of them (carryLocked).
func (v *privateProjects) gapLocked() {
	v.span++
}

// projectLocked is project's answer, under mu. A view that is not current answers unknown. A
// refused or missing bucket, a current view's states besides watched, answers public: the view is
// in either only while it holds no key, of its copy, carried or in the held set, since a refusal
// or a missing bucket met while it holds one settles it lost (settle), which is not current. A
// watched copy answers unknown for every project while it holds no key list of a stream that has
// stored a message (listMissingLocked); otherwise private for a key with a valid value, unknown for
// a key with none, for a key of the held set the copy does not hold and for a key the key list
// names that the copy does not hold, and public for every other project.
func (v *privateProjects) projectLocked(project string) projectAnswer {
	answer := projectAnswer{project: project}
	if !v.currentLocked() {
		return answer
	}
	if v.state != privateProjectsWatched {
		answer.state = projectPublic
		return answer
	}
	if v.listMissingLocked() {
		return answer
	}
	if held, ok := v.values.Get(project); ok {
		if valid, ok := held.value.(privatebucket.Project); ok {
			answer.state, answer.value = projectPrivate, valid
		}
		return answer
	}
	if _, held := v.held[project]; held || v.listedLocked(project) {
		return answer
	}
	answer.state = projectPublic
	return answer
}

// answersLocked reports, under mu, whether any project answers private, and whether any answers
// unknown: a project the view holds no key of (the answer of "", which is no key), which answers
// unknown only where every project does, and otherwise each project of the held set, which holds
// every key the copy holds or the view carries or lost, and each key the copy's key list names.
func (v *privateProjects) answersLocked() (anyPrivate, anyUnknown bool) {
	note := func(project string) {
		if project == privatebucket.LimitedMembersKey {
			return
		}
		switch v.projectLocked(project).state {
		case projectPrivate:
			anyPrivate = true
		case projectUnknown:
			anyUnknown = true
		}
	}
	note("")
	if anyUnknown {
		return false, true
	}
	for key := range v.held {
		note(key)
	}
	if list, ok := v.listLocked(); ok {
		for _, key := range list.Keys() {
			note(key)
		}
	}
	return anyPrivate, anyUnknown
}

// answers is answersLocked under the view's lock.
func (v *privateProjects) answers() (anyPrivate, anyUnknown bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.answersLocked()
}

// limitState is the view's answer for whether a person is a limited member (limitation).
type limitState uint8

const (
	// limitUnknown is a view that holds no valid limited-members value to answer by: it has had no
	// answer yet, or is lost and neither its copy nor its carry holds a valid value of the key, or
	// the key holds a value that is no record and the view has seen no valid value of it, or the
	// key is in the held set alone, or its copy's key list names the key and the copy lacks it. It
	// is also a person a valid value does not name, and a token that names no person, while the
	// bucket's stream has stored a message and the copy holds no key list (listMissingLocked). It is
	// the zero value.
	limitUnknown limitState = iota
	// limitNone is a person the view knows is no limited member: a view, neither starting nor lost,
	// that holds no limited-members key, in its copy, its carry or its held set (one that never held
	// a key and met a refused or missing bucket among them), and whose key list does not name the
	// key, or a valid value that does not name the person, while the copy holds a key list or its
	// stream has stored nothing. A token that names no person answers limitNone in those states
	// alone; in every other it answers limitUnknown, as every person does.
	limitNone
	// limitLimited is a person the last valid limited-members value names, held to projects.
	limitLimited
)

// limitation is the view's one answer for a person (privateProjects.limitation): its state, the
// projects a limited member is held to, whether the last valid limited-members value names
// anyone at all, which a reader that cannot tell a session's person asks, and whether the view
// was current when it answered (currentLocked). While it is not, a limited member is held to each
// project the value names for it whose last record in the view the session sees (lastSeenLocked),
// and the relay holds each frame of its session (privateVerdict), since the view can tell none of
// those projects then.
type limitation struct {
	state       limitState
	projects    []string
	namesAnyone bool
	current     bool
}

// limitation is the view's one answer for person ("" for a token that names none) on a session
// whose token lists tokenProjects, read under mu, in every state from the last valid
// limited-members value the view holds, its copy's, else the one it carries from a lost or
// recreated bucket (getLocked), current or not. A person that value names is a limited member.
// While the view is current it is held to each project the value names for the person that
// answers public, and to each that answers private and that the session sees
// (projectAnswer.seenBy); a project that answers unknown holds the member to nothing. While the
// view is not current it is held to each project the value names for the person whose last
// record in the view the session sees (lastSeenLocked). A person it does not name is no limited
// member, unless the bucket's stream has stored a message and the copy holds no key list, when the
// view cannot tell whether Dispatch wrote a value since that names the person. A view that holds no
// value of the key, does not hold it in its held set and has no key list that names it limits no
// one, unless it has had no answer yet, is lost, or holds no key list of a stream that stored a
// message: a lost view whose copy and carry hold no valid value of the key, and a view that has had
// no answer, cannot tell who is limited.
func (v *privateProjects) limitation(person string, tokenProjects []string) limitation {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.limitationLocked(person, tokenProjects)
}

func (v *privateProjects) limitationLocked(person string, tokenProjects []string) limitation {
	answer := limitation{current: v.currentLocked()}
	if v.state == privateProjectsStarting {
		return answer
	}
	kept, ok := v.getLocked(privatebucket.LimitedMembersKey)
	missing := v.listMissingLocked()
	if !ok {
		if _, held := v.held[privatebucket.LimitedMembersKey]; !held && v.state != privateProjectsLost &&
			!missing && !v.listedLocked(privatebucket.LimitedMembersKey) {
			answer.state = limitNone
		}
		return answer
	}
	members, valid := kept.value.(privatebucket.LimitedMembers)
	if !valid {
		return answer
	}
	answer.namesAnyone = members.NamesAnyone()
	named, limited := members.Projects(person)
	if person == "" || !limited {
		if !missing {
			answer.state = limitNone
		}
		return answer
	}
	answer.state, answer.projects = limitLimited, make([]string, 0, len(named))
	for _, project := range named {
		if answer.current {
			if seen := v.projectLocked(project); seen.public() || seen.seenBy(tokenProjects, person) {
				answer.projects = append(answer.projects, project)
			}
		} else if v.lastSeenLocked(project, tokenProjects, person) {
			answer.projects = append(answer.projects, project)
		}
	}
	return answer
}

// lastSeenLocked reports, under mu, whether a session whose token lists tokenProjects, for person,
// sees project by the view's last record of it, whatever the view's state: the view holds no key
// of it, in its copy, its carry or its held set, its copy's key list does not name it, and the copy
// holds a key list or its stream has stored nothing, so it was public; or the last valid value the
// view holds of its key (getLocked) is a project the session sees (projectAnswer.seenBy). A key
// the view holds with no valid value, or in its held set or its key list alone, is seen by no
// session.
func (v *privateProjects) lastSeenLocked(project string, tokenProjects []string, person string) bool {
	held, ok := v.getLocked(project)
	if !ok {
		_, inHeld := v.held[project]
		return !inHeld && !v.listedLocked(project) && !v.listMissingLocked()
	}
	value, valid := held.value.(privatebucket.Project)
	return valid && projectAnswer{project: project, state: projectPrivate, value: value}.seenBy(tokenProjects, person)
}

// owesFollowedWake is the view's answer for whether a follower of a message stored in project's
// private form is owed that message's followed-topic wake (reportFollowedWakes, followedWakeSees),
// read under mu. recorded says whether the follower has a session record; a record lists projects
// for person ("" for one that names none). A follower with no record is owed the wake: a released
// session has none, and the report is stored only in the project's private form
// (reportFollowedWakes), which only the project's readers read. A follower whose record exists is
// owed it where the record sees the project as the view answers it (projectAnswer.seenBy), and,
// while the view answers the project unknown, where the record lists the project and sees it by the
// view's last record of it (lastSeenLocked).
func (v *privateProjects) owesFollowedWake(project string, recorded bool, projects []string, person string) bool {
	if !recorded {
		return true
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if answer := v.projectLocked(project); !answer.unknown() {
		return answer.seenBy(projects, person)
	}
	return slices.Contains(projects, project) && v.lastSeenLocked(project, projects, person)
}

// slackChannel is the closing or private project whose valid value names Slack channel, in the
// signature webhook.SlackHandler takes: the first by key when two do (which Dispatch's writes
// refuse), logged at ERROR, and none for a channel no private project names, whose event is
// public. While any project answers unknown it answers the unconfirmed error, since the channel
// may be that project's: the Slack route stores no event until the view can tell each channel's
// project.
func (v *privateProjects) slackChannel(channel string) (project string, ok bool, err error) {
	v.mu.Lock()
	matches, err := v.slackChannelLocked(channel)
	v.mu.Unlock()
	return v.slackMatch(channel, matches, err)
}

// slackChannelLocked is each closing or private project whose valid value names Slack channel, or
// the unconfirmed error while any project answers unknown (slackChannel), under mu.
func (v *privateProjects) slackChannelLocked(channel string) ([]string, error) {
	if _, unknown := v.answersLocked(); unknown {
		return nil, webhook.ErrChannelProjectUnconfirmed
	}
	var matches []string
	for key := range v.values.All() {
		if answer := v.projectLocked(key); answer.state == projectPrivate && slices.Contains(answer.value.SlackChannels(), channel) {
			matches = append(matches, key)
		}
	}
	return matches, nil
}

// limitedSlackChannel is the project of Slack channel by which a limited member's topic of that
// channel is judged (limitedTopicRule), read under mu: slackChannel's answer while no project
// answers unknown, and while any does (answersLocked: a view that is not current, or a key it
// holds with no valid value), the closing or private project whose last valid value the view holds
// of its key (getLocked) names channel, as the member's limitation reads each project by its last
// record while the view is not current (lastSeenLocked). So a limited member's Slack follow stays
// on its row while the view cannot tell each channel's project; the relay holds the member's Slack
// frames meanwhile (limitedFrameVerdict, on slackChannel's unconfirmed answer), and the Slack route
// stores no event (slackChannel).
func (v *privateProjects) limitedSlackChannel(channel string) (project string, ok bool, err error) {
	v.mu.Lock()
	matches, err := v.slackChannelLocked(channel)
	if errors.Is(err, webhook.ErrChannelProjectUnconfirmed) {
		matches, err = nil, nil
		for key := range v.held {
			held, _ := v.getLocked(key)
			if value, valid := held.value.(privatebucket.Project); valid && slices.Contains(value.SlackChannels(), channel) {
				matches = append(matches, key)
			}
		}
	}
	v.mu.Unlock()
	return v.slackMatch(channel, matches, err)
}

// slackMatch is the answer of a read of Slack channel's project that found matches, the keys whose
// values name it, or err: none for no match, else the first by key, logged at ERROR when there is
// more than one.
func (v *privateProjects) slackMatch(channel string, matches []string, err error) (string, bool, error) {
	if err != nil {
		return "", false, err
	}
	if len(matches) == 0 {
		return "", false, nil
	}
	slices.Sort(matches)
	if len(matches) > 1 {
		v.logger.Error("private projects: more than one project names the same Slack channel; taking the first by key",
			slog.String("bucket", privatebucket.Bucket),
			slog.String("channel", channel),
			slog.String("project", matches[0]),
			slog.Any("projects", matches))
	}
	return matches[0], true, nil
}

// onChange has f called with each change the view applies (privateProjectsChange), in order,
// after the view applied it and outside the view's lock. f runs on the goroutine that applied the
// change, the copy's watcher or the view's probe, so it returns at once and hands any work of its
// own to a goroutine it owns.
func (v *privateProjects) onChange(f func(privateProjectsChange)) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.listeners = append(v.listeners, f)
}

// notifyLocked records change for the listeners, under mu; deliver hands it over.
func (v *privateProjects) notifyLocked(change privateProjectsChange) {
	v.pending = append(v.pending, change)
}

// deliver hands every pending change to the listeners, outside mu, and then runs what waited for
// an answer the view now gives (whenAnswered). Every step that can turn a project from unknown to
// public or private ends here: a change of a key, a settle, the end of a carry, a read the copy
// completed and a probe that confirmed it.
func (v *privateProjects) deliver() {
	v.mu.Lock()
	if len(v.pending) == 0 && len(v.waiting) == 0 {
		v.mu.Unlock()
		return
	}
	pending := v.pending
	v.pending = nil
	var listeners []func(privateProjectsChange)
	if len(pending) > 0 {
		listeners = slices.Clone(v.listeners)
	}
	answered := v.answeredLocked()
	v.mu.Unlock()
	for _, change := range pending {
		for _, f := range listeners {
			f(change)
		}
	}
	if len(answered) > 0 {
		go func() {
			for _, run := range answered {
				run()
			}
		}()
	}
}

// answerWaitLimit is how many waits the view holds at once (whenAnswered). What waits is one entry
// for each role whose kept lane or takeover record holds a copy of a project the view cannot tell,
// and one for each wake report and delivery exception deferred meanwhile, so the limit is far
// above what the view's fail-closed time gathers. Past it a wait is refused and logged.
const answerWaitLimit = 4096

// answerWait is one thing a writer deferred until the view can tell project (whenAnswered).
type answerWait struct {
	project string
	run     func()
}

// whenAnswered runs run once the view answers project public or private, on a goroutine that is
// not the caller's: at once when the view answers it now, and otherwise after the change or the
// confirmation from which it does (deliver). It is how a writer defers a copy whose reader reads
// one form only, which it must not store in either form while the view cannot tell the project:
// run makes the copy again from the view's answer then, and defers it again should the view have
// stopped answering meanwhile. key names what waits, so the same thing deferred twice waits once,
// under its latest run. Nothing here outlasts the process: what a restart loses is a wake report
// or a delivery exception, and a kept lane's walk, which every listener's sweep makes again
// (sweepKeptRoleLanes). It reports false, having logged it, for a wait past answerWaitLimit, which
// is not held.
func (v *privateProjects) whenAnswered(project, key string, run func()) bool {
	v.mu.Lock()
	if !v.projectLocked(project).unknown() {
		v.mu.Unlock()
		go run()
		return true
	}
	if _, waits := v.waiting[key]; !waits && len(v.waiting) >= answerWaitLimit {
		v.mu.Unlock()
		v.logger.Error("private projects: too many copies wait for the view to tell their project, so one more is not held",
			slog.String("bucket", privatebucket.Bucket), slog.String("project", project), slog.String("waiting", key), slog.Int("limit", answerWaitLimit))
		return false
	}
	if v.waiting == nil {
		v.waiting = map[string]answerWait{}
	}
	v.waiting[key] = answerWait{project: project, run: run}
	v.mu.Unlock()
	return true
}

// answeredLocked takes out of the waits, under mu, each one whose project the view answers public
// or private now, and returns what they run, in the order of their keys. A view that is not
// current answers every project unknown, so it takes none.
func (v *privateProjects) answeredLocked() []func() {
	if !v.currentLocked() {
		return nil
	}
	var keys []string
	for key, wait := range v.waiting {
		if !v.projectLocked(wait.project).unknown() {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	answered := make([]func(), 0, len(keys))
	for _, key := range keys {
		answered = append(answered, v.waiting[key].run)
		delete(v.waiting, key)
	}
	return answered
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
// bucket is opened and, when it exists, watched. A refusal settles the view refused and a missing
// bucket settles it missing, each lost instead when the view holds a key (settle); a request the
// hub left unanswered changes nothing.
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
	v.mu.Lock()
	if v.stopped {
		v.mu.Unlock()
		return
	}
	cache := privateProjectsCopy{v: v, generation: v.generation}
	watcher := kvwatch.New("private projects", kv, cache,
		kvwatch.WithLogger(v.logger.Slog()), kvwatch.WithNow(v.now), kvwatch.WithReadStart(cache.readStarting))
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
// any, is retired (retireLocked) and ends, every value goes, carried ones too, and the answer
// confirms the view (a refused view needs none). A refusal or a missing bucket, or a watch whose
// stream is gone, while the view holds a key, a project's or limited-members, of its copy, carried
// or in the held set (holdsKeyLocked), says nothing of which projects are private: the hub lost a
// bucket Dispatch wrote, or a grant that read it no longer does. The view settles lost
// (privateProjectsLost) instead, its watcher is retired and ends, every value stays, each key the
// view holds is carried (carryLocked), and nothing confirms it, so it fails closed until the
// bucket answers again. A settle that changes the state logs it once: a
// refusal at WARN, as every request the listener's grant refuses is logged (main's grant,
// natsgrant.Listener, names no bucket), a lost bucket at WARN, and a missing bucket at INFO.
func (v *privateProjects) settle(state privateProjectsState, cause error) {
	v.mu.Lock()
	if v.holdsKeyLocked() {
		state = privateProjectsLost
	}
	watcher := v.retireLocked()
	changed := v.state != state
	switch {
	case state == privateProjectsLost:
		v.carryLocked()
	case watcher != nil || changed:
		v.values = v.emptyCopy()
		v.applied = 0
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
		v.logger.Warn("private projects: the hub refuses the bucket or holds it no longer while the view held keys of it, so the view fails closed until the bucket answers again; asking again every "+privatebucket.ProbeEvery.String(),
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
// the hub left unanswered confirms nothing. A confirmation changes no key, so it tells the
// listeners nothing, and it runs what waited for the view to answer again (deliver).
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
	v.deliver()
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
// closed before it (and had answered once), which the caller logs (logRestored). A confirmation
// after the view was not current ends a gap (gapLocked): the copy may have missed records
// meanwhile. It tells the listeners nothing: a confirmation changes no value a session's filter is
// built from.
func (v *privateProjects) confirmLocked() bool {
	now := v.now()
	answered := !v.confirmedAt.IsZero()
	silent := answered && (v.failedClosed || now.Sub(v.confirmedAt) > privatebucket.FailClosedAfter)
	if silent {
		v.gapLocked()
	}
	restored := silent && v.state != privateProjectsRefused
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
// following its bucket, so the probe confirms nothing until a read after the reconnect completes,
// and the view records a gap (gapLocked).
func (v *privateProjects) disconnected() {
	v.mu.Lock()
	watcher := v.watcher
	v.gapLocked()
	v.mu.Unlock()
	if watcher != nil {
		watcher.Disconnected()
	}
}

// end stops the view's loop, retires the copy's watcher (retireLocked) and ends it within ctx,
// while the connection still carries its consumer's delete: the client's drain runs it
// (bus.Client.AddDrainHook).
func (v *privateProjects) end(ctx context.Context) {
	v.endOnce.Do(func() { close(v.ended) })
	v.mu.Lock()
	watcher := v.retireLocked()
	v.stopped = true
	v.mu.Unlock()
	if watcher != nil {
		watcher.End(ctx)
	}
}

// retireLocked takes the view's watcher away, under mu, and returns it, nil when it had none, for
// the caller to end, and records a gap (gapLocked). It moves the generation, so each callback of
// that watcher's copy from here on changes nothing in the view, one that waited on mu meanwhile
// among them (privateProjectsCopy).
func (v *privateProjects) retireLocked() *kvwatch.Watcher {
	watcher := v.watcher
	v.watcher = nil
	v.generation++
	v.gapLocked()
	return watcher
}

// decode is the copy's reading of a record (kvwatch.Rows.Decode), called under mu. A value
// privatebucket.Decode takes is the key's value, applied in the view's span, with the named-at
// times of its people (namedAtLocked). A value it refuses is logged at ERROR with its key and
// revision, never its bytes, and removes or narrows nothing: the key keeps its last valid value
// and that value's named-at times, a carried one among them, or a nil one when it has had none, so
// a key with no valid value yet answers unknown, with the stored time of the first such record the
// view took (heldValue.firstRecord). The kept value holds no span: the refused record may be a put
// that began to name a person, so the next valid value takes no named-at time over it. A key that
// is neither limited-members, the key list's key nor a project key names nothing a reader asks of,
// and is kept as no key. A key list record that is no record keeps the last valid list, or answers
// as no list where the copy has held none since it last lacked the key (listMissingLocked).
func (v *privateProjects) decode(entry kvwatch.Entry) (heldValue, bool, error) {
	value, err := privatebucket.Decode(entry.Key, entry.Value)
	kept, held := v.getLocked(entry.Key)
	if err == nil {
		return heldValue{value: value, namedAt: v.namedAtLocked(kept, value, entry.Created), span: v.span}, true, nil
	}
	v.logger.Error("private projects: a value of the bucket is no record of its key; the key keeps its last valid value",
		slog.String("bucket", privatebucket.Bucket), slog.String("key", entry.Key),
		slog.Uint64("revision", entry.Revision), slog.String("error", err.Error()))
	if entry.Key != privatebucket.LimitedMembersKey && entry.Key != privatebucket.KeyListKey && !projectKeyPattern.MatchString(entry.Key) {
		return heldValue{}, false, nil
	}
	if !held {
		kept.firstRecord = entry.Created
	}
	kept.span = 0
	return kept, true, nil
}

// namedAtLocked is the named-at times (heldValue.namedAt) of value, a valid value of its key put
// at created, which the copy applies over kept, the value the view holds of the key (getLocked),
// under mu. Where the view applied kept itself and has had no gap since (unbrokenLocked), each
// person value names keeps kept's time for them where kept names them too, and takes created
// where kept does not: value's put began to name them. Elsewhere it is none, so each person is
// owed from the value's private_since. A person value does not name has no time.
func (v *privateProjects) namedAtLocked(kept heldValue, value privatebucket.Value, created time.Time) map[string]time.Time {
	project, isProject := value.(privatebucket.Project)
	previous, valid := kept.value.(privatebucket.Project)
	if !isProject || !valid || !v.unbrokenLocked(kept) {
		return nil
	}
	var namedAt map[string]time.Time
	for _, person := range project.People() {
		at, named := kept.namedAt[person]
		switch {
		case named:
		case previous.Sees(person):
			continue
		default:
			at = created
		}
		if namedAt == nil {
			namedAt = map[string]time.Time{}
		}
		namedAt[person] = at
	}
	return namedAt
}

// projectKeyPattern is a whole project key (contracts.ProjectKeyPattern).
var projectKeyPattern = regexp.MustCompile(contracts.ProjectKeyPattern)

// stored records a key the copy stored (kvwatch.Rows.Stored) in the held set, under mu: Dispatch
// wrote it, so it is lost no more. The key list's key is no key the view holds.
func (v *privateProjects) stored(key string, _ heldValue) {
	if key == privatebucket.KeyListKey {
		return
	}
	v.held[key] = struct{}{}
	delete(v.lost, key)
}

// removed records a key the copy removed (kvwatch.Rows.Removed), under mu, and tells the
// listeners of it. A removal by the complete read's sweep (sweeping) is no sight of the key going:
// the bucket's stream holds no record of it, as after a purge, which leaves no marker, so the key
// is lost (lost) and stays in the held set, answering unknown; a key the view carries keeps the
// state its carry gave it. Any other removal is a delete or purge marker the watch applied, the
// view seeing the key go (resolveLocked), which takes it out of the held set unless the view
// carries it, whose carry's end then does (endCarry). The key list's removal changes the answer of
// every project (listMissingLocked).
func (v *privateProjects) removed(key string, _ heldValue) {
	switch {
	case key == privatebucket.KeyListKey:
		v.notifyLocked(privateProjectsChange{})
		return
	case !v.sweeping:
		v.resolveLocked(key)
	default:
		_, carried := v.carried[key]
		if _, lost := v.lost[key]; !lost && !carried {
			v.lost[key] = v.listMark
		}
	}
	v.notifyLocked(privateProjectsChange{Key: key})
}

// listAppliedLocked takes the key list record at mark, which the copy has just applied over
// before, the valid list the copy held before it (the zero list for none), under mu; missing says
// the copy answered as on no list before it (listMissingLocked). A record that is no key list
// keeps the last valid one (decode), which the copy then holds with no span, and changes nothing
// here; a valid one holds the view's span. A valid list is the newest the view applied
// (listMark), and each lost key it does not name that it was applied after the loss
// (listMark.after) resolves (resolveLocked): Dispatch writes the list from its committed tables,
// so a list written after the loss that leaves a key out says the key left. The listeners hear of
// each key whose answer the list may change: every project where the copy answered as on no list
// before (Key empty), and otherwise each key one list names and the other does not.
func (v *privateProjects) listAppliedLocked(before privatebucket.KeyList, missing bool, mark listMark) {
	held, _ := v.values.Get(privatebucket.KeyListKey)
	list, valid := held.value.(privatebucket.KeyList)
	if !valid || held.span != v.span {
		return
	}
	v.listMark = mark
	for _, key := range slices.Sorted(maps.Keys(v.lost)) {
		if !list.Names(key) && mark.after(v.lost[key]) {
			v.resolveLocked(key)
			v.notifyLocked(privateProjectsChange{Key: key})
		}
	}
	if missing {
		v.notifyLocked(privateProjectsChange{})
		return
	}
	for _, key := range before.Keys() {
		if !list.Names(key) {
			v.notifyLocked(privateProjectsChange{Key: key})
		}
	}
	for _, key := range list.Keys() {
		if !before.Names(key) {
			v.notifyLocked(privateProjectsChange{Key: key})
		}
	}
}

// privateProjectsCopy is the view as the cache its watcher feeds (kvwatch.Cache): the view, and
// the generation the view installed the watcher in (watch). Each callback reads, under mu, whether
// the view has retired that watcher since (retiredLocked), and changes nothing in the view when
// it has: a settle, or end, may retire it while a callback waits on mu, and a key that callback
// put in the copy the settle emptied would stand in a view that answers every project public.
type privateProjectsCopy struct {
	v          *privateProjects
	generation uint64
}

// retiredLocked reports, under mu, whether the view has retired the watcher that feeds c
// (retireLocked).
func (c privateProjectsCopy) retiredLocked() bool {
	return c.generation != c.v.generation
}

// readStarting logs the attempt before its stream read or subscription. Logging under the
// view's lock orders it against retirement, so a retired copy writes no start line.
// The watcher calls it without its own locks held.
func (c privateProjectsCopy) readStarting(streamRead uint64) {
	v := c.v
	v.mu.Lock()
	defer v.mu.Unlock()
	if c.retiredLocked() {
		return
	}
	v.logger.Info("private projects: bucket read starting",
		slog.String("bucket", privatebucket.Bucket),
		slog.Uint64("generation", c.generation),
		slog.Uint64("stream_read", streamRead))
}

// BeginRead begins a read of the copy's bucket, a gap in what the view applied (gapLocked): a read
// of the whole bucket delivers each key's last record, not the puts before it. The first read of a
// watch begun after the view lost its bucket (privateProjectsLost) reads a bucket created again,
// whose revisions number from 1 again, so it begins as a recreated bucket's read does: the fence
// the lost bucket's revisions set goes, and so does the newest revision applied, while every value
// stays until the read completes. A read the watch marks recreated by itself
// (kvwatch.Read.Recreated), while the view holds a key, reads a bucket the hub lost and Dispatch
// created again before the view's own probe found it gone: the view carries each key it holds at
// the read's start (carryLocked) as a lost view does, for one privatebucket.ReconcileEvery from the
// read's start on its own clock (carryUntil), since Dispatch may not have put every key in the new
// bucket yet. A view that holds no key carries nothing and reads the new bucket as it is.
func (c privateProjectsCopy) BeginRead(read kvwatch.Read) {
	v := c.v
	v.mu.Lock()
	defer v.mu.Unlock()
	if c.retiredLocked() {
		return
	}
	v.gapLocked()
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
// that removes a key the copy holds is told by removed. A delete or purge marker above the fence
// of a key the copy does not hold is the view seeing a lost key go (resolveLocked): the copy's
// sweep took the key's entry, so no removal reaches removed for it. A key list put above its fence
// is taken by listAppliedLocked.
func (c privateProjectsCopy) Apply(entry kvwatch.Entry, read kvwatch.Read) {
	v := c.v
	v.mu.Lock()
	if c.retiredLocked() {
		v.mu.Unlock()
		return
	}
	fresh := entry.Revision > v.values.FenceFor(read.Epoch, entry.Key)
	_, copied := v.values.Get(entry.Key)
	before, _ := v.listLocked()
	missing := v.listMissingLocked()
	// decode never answers an error: a value that is no record keeps the key's last valid value.
	_ = v.values.Delivered(entry)
	v.applied = max(v.applied, entry.Revision)
	switch {
	case !fresh:
	case entry.Key == privatebucket.KeyListKey:
		if entry.Op == kvwatch.OpPut {
			v.listAppliedLocked(before, missing, listMark{stream: read.Stream, revision: entry.Revision})
		}
	case entry.Op == kvwatch.OpPut:
		v.notifyLocked(privateProjectsChange{Key: entry.Key})
	case !copied:
		if _, lost := v.lost[entry.Key]; lost {
			v.resolveLocked(entry.Key)
			v.notifyLocked(privateProjectsChange{Key: entry.Key})
		}
	}
	v.mu.Unlock()
	v.deliver()
}

// CompleteRead completes the copy's read: it sweeps what the read did not find, counts the read's
// last sequence as applied, confirms the view, and is the view's first answer when it had none. The
// first read a lost view completes returns it to watched, which it logs at INFO. A key the read did
// not find, with no marker the watch applied, is lost, not removed (removed while sweeping): it
// stays in the held set and answers unknown until Dispatch writes it, a marker removes it or a key
// list applied after the loss leaves it out, whether the copy held it or the view carries it from a
// lost bucket or from the copy as a recreated read began (endCarry). A read that lost keys, or that
// leaves the copy of a stream that has stored a message with no key list, logs it at WARN: every
// such project answers unknown until Dispatch's reconcile writes the bucket again.
// It publishes the completed identity only after that work, and captures the completion event
// under mu before logging it after unlocking. Older overlapping completions never lower the
// identity a waiter can observe, though each non-retired completion advances the read count.
func (c privateProjectsCopy) CompleteRead(read kvwatch.Read) {
	v := c.v
	v.mu.Lock()
	if c.retiredLocked() {
		v.mu.Unlock()
		return
	}
	returned := v.state == privateProjectsLost
	if returned {
		v.state = privateProjectsWatched
	}
	lostBefore := len(v.lost)
	v.sweeping = true
	v.values.CompleteRead()
	v.sweeping = false
	v.applied = max(v.applied, read.LastSeq)
	lost, missing := len(v.lost)-lostBefore, v.listMissingLocked()
	restored := v.confirmLocked()
	v.answerLocked(nil)
	v.read++
	readNumber := v.read
	keys, held := v.values.Len(), len(v.held)
	keyList := "missing"
	if value, exists := v.values.Get(privatebucket.KeyListKey); exists {
		keyList = "invalid"
		if _, valid := value.value.(privatebucket.KeyList); valid {
			keyList = "present"
		}
	}
	identity := privateProjectsRead{generation: c.generation, streamRead: read.StreamRead}
	if identity.after(v.completed.generation, v.completed.streamRead) {
		v.completed = identity
		if v.completedChanged != nil {
			close(v.completedChanged)
			v.completedChanged = nil
		}
	}
	v.mu.Unlock()
	v.logger.Info("private projects: bucket read completed",
		slog.String("bucket", privatebucket.Bucket),
		slog.Uint64("read", readNumber),
		slog.Uint64("generation", c.generation),
		slog.Uint64("stream_read", read.StreamRead),
		slog.Uint64("last_seq", read.LastSeq),
		slog.Int("keys", keys),
		slog.Int("held", held),
		slog.Int("lost", lost),
		slog.String("key_list", keyList))
	if lost > 0 || missing {
		v.logger.Warn("private projects: a complete read of the bucket did not find keys the view held, with no delete or purge marker, or found no key list in a stream that has stored messages, as after a purge of the bucket's stream; each such project answers unknown, and no person is taken as no limited member while the list is missing, until Dispatch writes the keys and the list again",
			slog.String("bucket", privatebucket.Bucket), slog.Int("lost_keys", lost), slog.Bool("key_list_missing", missing))
	}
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

// refuseUnknown is the one fail-closed answer of the routes that store a message of a project:
// while the view answers the project unknown (answer), it answers w 503 with code
// private_projects_unconfirmed and Retry-After the probe's period, records the refusal on record
// when the route keeps one (the publish and send routes), and reports true. A public or private
// answer answers nothing and reports false.
func refuseUnknown(w http.ResponseWriter, answer projectAnswer, record *requestRecord) bool {
	if !answer.unknown() {
		return false
	}
	writeUnconfirmed(w, record)
	return true
}

// writeUnconfirmed answers w the 503 private_projects_unconfirmed with Retry-After the probe's
// period, and records it on record when the route keeps one: refuseUnknown's answer, the Slack
// route's while any project answers unknown, the claim route's for a claim the view cannot
// decide yet (privateRoleRefusal), and apiAuth's for a broker token that names a person whose
// limitation the view cannot tell.
func writeUnconfirmed(w http.ResponseWriter, record *requestRecord) {
	w.Header().Set("Retry-After", strconv.Itoa(int(privatebucket.ProbeEvery/time.Second)))
	writeJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Code: privateProjectsUnconfirmedCode, Error: privateProjectsUnconfirmedError})
	if record != nil {
		record.write(http.StatusServiceUnavailable, outcomePrivateProjectsUnconfirmed)
	}
}
