package api

import (
	"context"
	"fmt"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pglisten"
)

// answerNamesChannel carries each change that can move what a caller sees of one name the answer
// hold reads (answer_hold.go), so a process drops what it decided of that name alone rather than
// reading every answer's names again. Its payload is `s:<session id>`, `p:<login>`, or empty,
// which drops everything, as a payload of any other shape does (changedName). The triggers of
// migration 20261215143138_answer_names_notify send it; store.AccessChangedChannel, which a
// project's owner, visibility, list or group announces, is a drop of everything too.
const answerNamesChannel = "dispatch_answer_names"

// answerNamesEntryBound is the most decisions one process keeps over every sight. A process that
// reaches it drops them all rather than grow without bound: the next answers read their names
// again, and the bound is high enough that no ordinary deployment reaches it (a decision is a
// session id or a login and a boolean).
const answerNamesEntryBound = 200_000

// AnswerNames is one process's memory of the names the answer hold reads: every session id the
// store knows, and what each sight it has answered sees of the sessions and the persons that have
// appeared in an answer. It makes the hold's fast path possible: an answer that names no known
// session, no login the caller may not see and no project it does not see passes through the hold
// unread and unchanged, and nothing is decided or asked of the database.
//
// It is current because every write that can move a decision notifies: answerNamesChannel names
// the one session or person that changed, and store.AccessChangedChannel drops everything. The
// tables the two rules read are session_projects, route_roster (through
// route_roster_session_projects) and session_projects_filled for a session (access.SessionClause,
// the function session_clause_visible), beside session_owners and session_reached_projects, which
// with the first two decide whether the store knows a session at all (everyKnownSessionStatement);
// and people, projects, project_access and access_group_members for a person
// (access.PersonClause). The first five notify through the migration's triggers; a write of the
// last three announces an access change, which drops everything, and a write of people notifies
// the person it names.
//
// Between a write's commit and its notification reaching this process a decision can be stale by
// the milliseconds the notification takes. That is the race every read has with a write that
// commits just after it: an answer read a moment earlier would have read the same rows. A
// decision read while a notification of its name or a drop of everything was handled is not kept
// (keep), nor is a caller's viewer read while any notification was (rememberViewer), so nothing
// kept is staler than that.
//
// A connection that has gone half-open delivers nothing and reports nothing until a round trip
// finds it, which the listener's own idle ping does up to 35 s after the last one
// (pglisten.DefaultListenIdle and DefaultPingTimeout). So this memory asks the hub to prove a
// round trip every answerNamesProofInterval while it is quiet (pglisten.Hub.OnProven), and is
// trusted only within answerNamesTrustWindow of the last one proven - its LISTEN, a notification,
// a ping. A connection that goes half-open leaves a decision stale for that window at most; past
// it every answer takes the slow path, until a round trip is proven again or the failed ping ends
// the connection and with it everything kept.
//
// While nothing is trusted - before the hub's first connection, after a connection is lost, and
// past the window - nothing is read or kept: every answer reads its names again, and takes every
// session-shaped string for a candidate, since the known set cannot be trusted either. That is
// the slow path the hold ran before this, and it is correct. A server whose Deps carry no
// AnswerNames, which is every test rig and every other binary, runs the same way.
type AnswerNames struct {
	// provenAt is the last round trip of the hub's connection, in Unix nanoseconds, which the
	// trust window is measured from (trustedLocked), and 0 where none is proven.
	provenAt atomic.Int64
	// clock is the time this memory measures that window against; nil is time.Now.
	clock func() time.Time

	mu sync.Mutex
	// listening is that a LISTEN stands on the hub's connection: only then, and within the trust
	// window (trustedLocked), is anything read or kept.
	listening bool
	// known is the snapshot of every session id the store knows that a read is handed
	// (knownSessions): a map nobody writes once it is published, so a scan reads it with no lock
	// while notifications arrive, and nil until a load publishes the first. added is the session
	// ids notified since that the snapshot lacks (addKnownLocked), which the next read merges into
	// a snapshot of its own: a notification copies nothing, and a burst of them costs that read one
	// copy of the set.
	known, added map[string]bool
	// loading is that one load of the known set is running, so no second starts beside it. The
	// ids notified while it runs are kept in added, which that load merges into what it publishes
	// rather than throwing its work away.
	loading bool
	// sequence counts the notifications this process has handled. A decision read while the
	// count stood at one number is kept only where nothing it names, and no drop of everything,
	// has been handled since (changed, dropped).
	sequence uint64
	// changed is, per notified name (`s:<id>`, `p:<login>`), the sequence at which it was last
	// notified, and dropped the sequence of the last drop of everything.
	changed map[string]uint64
	dropped uint64
	// sights is what each sight has decided, by its key (answerSightKey), and entries the
	// decisions they hold together (answerNamesEntryBound).
	sights  map[string]*answerSightNames
	entries int
	// viewers is what each caller's credential last resolved to (rememberViewer), so a read that
	// needs only what a caller sees - the sight a question-map validator binds
	// (questionMapSightAAD) - reads it here rather than resolving it again. Every notification
	// drops it, since each is a write that can move what some caller sees, and a viewer whose
	// resolve a notification crossed is not kept.
	viewers map[string]model.Viewer
}

// answerSightNames is what one sight has decided: whether each session and each person that has
// appeared in an answer is hidden from it.
type answerSightNames struct {
	sessions map[string]bool
	persons  map[string]bool
}

// NewAnswerNames is a memory nothing notifies yet: until it is registered on a listener hub
// (Listen) it keeps nothing, and every answer held through it reads its names again.
func NewAnswerNames() *AnswerNames {
	return &AnswerNames{changed: map[string]uint64{}, sights: map[string]*answerSightNames{}, viewers: map[string]model.Viewer{}}
}

// rememberViewer keeps what credential resolved to, so a read that needs only what that caller
// sees reads it here rather than resolving it again (resolveViewer keeps every viewer it
// resolves). at is the sequence the resolve began at (viewerMark): a notification handled since
// may be a write the resolve read before, so the viewer is kept only where none has been, as keep
// keeps a decision, and the next resolve of that caller reads it again. A memory it cannot trust
// (trustedLocked) keeps nothing, since nothing might drop it; an empty credential, which no
// caller proved, is kept under no name.
func (a *AnswerNames) rememberViewer(credential string, viewer model.Viewer, at uint64) {
	if a == nil || credential == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.trustedLocked() || a.sequence > at {
		return
	}
	a.viewers[credential] = viewer
}

// viewerMark is the sequence a resolve of a caller's viewer begins at, which rememberViewer keeps
// that viewer against. Every notification moves it, and every notification drops each viewer
// kept.
func (a *AnswerNames) viewerMark() uint64 {
	if a == nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sequence
}

// rememberedViewer is what credential last resolved to, and false where this process has not
// resolved it since the last write that could move it, or cannot trust its memory now.
func (a *AnswerNames) rememberedViewer(credential string) (model.Viewer, bool) {
	if a == nil || credential == "" {
		return model.Viewer{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.trustedLocked() {
		return model.Viewer{}, false
	}
	viewer, held := a.viewers[credential]
	return viewer, held
}

// ListenForAnswerNames is a memory registered on hub, which cmd/dispatch does before it runs the
// hub (startup_wakes.go).
func ListenForAnswerNames(hub *pglisten.Hub) *AnswerNames {
	names := NewAnswerNames()
	names.Listen(hub)
	return names
}

// Listen registers this memory's handlers on hub, which must not have started: each notification
// of answerNamesChannel drops what one name decided, each of store.AccessChangedChannel drops
// everything, each connection starts the memory again, a connection lost ends it until the next,
// and each proven round trip of that connection, which the hub is asked for every
// answerNamesProofInterval, is what the trust window is measured from (trustedLocked). Every
// handler runs on the hub's own goroutine and only marks state, as the hub requires.
func (a *AnswerNames) Listen(hub *pglisten.Hub) {
	hub.Handle(answerNamesChannel, a.changedName)
	hub.Handle(store.AccessChangedChannel, func(string) { a.dropAll() })
	hub.OnConnected(a.connected)
	hub.OnDisconnected(a.disconnected)
	hub.OnProven(answerNamesProofInterval, a.proven)
}

// changedName handles one notification of answerNamesChannel: it drops what every sight decided
// of the name it carries, and an empty payload, or one of a shape it does not read, drops
// everything. A session the payload names is recorded for the known set (addKnownLocked), since a
// session becomes known by the write that notifies here, and a session that has stopped being
// known is left in it: the statements answer a name the store no longer knows as hidden from
// nobody, which is what it is.
func (a *AnswerNames) changedName(payload string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sequence++
	// A payload is the kind, a colon and the name: "s:<session id>" or "p:<login>". Any other
	// payload names no one name this memory could drop alone, yet a write sent it, so it drops
	// everything rather than keep what that write may have moved.
	if len(payload) < 3 || payload[1] != ':' || (payload[0] != 's' && payload[0] != 'p') {
		a.dropLocked()
		return
	}
	a.changed[payload] = a.sequence
	name, kind := payload[2:], payload[0]
	if kind == 's' {
		a.addKnownLocked(name)
	}
	a.viewers = map[string]model.Viewer{}
	for _, sight := range a.sights {
		decided := sight.sessions
		if kind == 'p' {
			decided = sight.persons
		}
		if _, held := decided[name]; held {
			delete(decided, name)
			a.entries--
		}
	}
}

// dropAll drops every decision and the known set, which the next answer loads again.
func (a *AnswerNames) dropAll() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sequence++
	a.dropLocked()
}

// dropLocked is dropAll's work with a.mu held. The known set is dropped by publishing no
// snapshot, and the ids notified since the last one with it; the map a read is holding is left as
// it is, since nothing ever writes a published one.
func (a *AnswerNames) dropLocked() {
	a.dropped = a.sequence
	a.known, a.added = nil, nil
	a.sights = map[string]*answerSightNames{}
	a.changed = map[string]uint64{}
	a.viewers = map[string]model.Viewer{}
	a.entries = 0
}

// addKnownLocked records that the store knows the session id, with a.mu held, among the ids the
// next read of the known set merges (knownSessions). It copies nothing: the notification that
// calls it runs on the hub's one goroutine, under the mutex every read takes. An id is recorded
// only where a snapshot stands that lacks it or a load runs; with neither, the next read loads the
// set, which holds the id already, since the write that notified committed before the load began.
func (a *AnswerNames) addKnownLocked(id string) {
	if a.known[id] || (a.known == nil && !a.loading) {
		return
	}
	if a.added == nil {
		a.added = map[string]bool{}
	}
	a.added[id] = true
}

// connected starts the memory again after each LISTEN that succeeds: Postgres replays no
// notification sent while nothing listened, so everything decided before it is dropped.
func (a *AnswerNames) connected() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sequence++
	a.dropLocked()
	a.listening = true
}

// disconnected ends the memory when the connection is lost: nothing is kept until the next
// connection, and every answer reads its names again.
func (a *AnswerNames) disconnected() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sequence++
	a.dropLocked()
	a.listening = false
}

// answerNamesProofInterval is how long the hub's connection may stay quiet before the hub pings it
// for this memory (pglisten.Hub.OnProven), in place of the 30 s it waits for itself
// (pglisten.DefaultListenIdle): one round trip on one connection every two seconds that carries
// no notification.
const answerNamesProofInterval = 2 * time.Second

// answerNamesTrustWindow is how long after a proven round trip of the hub's connection this
// memory is still trusted: the proof interval, the timeout of the ping that falls due then
// (pglisten.DefaultPingTimeout), and a second for the listener's timer. A connection the listener
// still holds healthy - its ping answered within that timeout - is so never past the window. A
// half-open one leaves a decision stale for this long at most: by then its ping has failed, and
// either its close has dropped the memory (disconnected) or the memory is past the window and
// every answer reads its names again until it is.
const answerNamesTrustWindow = answerNamesProofInterval + pglisten.DefaultPingTimeout + time.Second

// proven records a round trip of the hub's connection, which the hub reports for its LISTEN, for
// each notification it carries and for each idle ping it answers.
func (a *AnswerNames) proven(at time.Time) {
	a.provenAt.Store(at.UnixNano())
}

// trustedLocked is whether this memory may be read, with a.mu held: a LISTEN stands and the
// connection it stands on proved a round trip within answerNamesTrustWindow.
func (a *AnswerNames) trustedLocked() bool {
	if !a.listening {
		return false
	}
	at := a.provenAt.Load()
	return at != 0 && a.now().Sub(time.Unix(0, at)) <= answerNamesTrustWindow
}

// now is the clock this memory reads its trust window against, which a test sets.
func (a *AnswerNames) now() time.Time {
	if a.clock != nil {
		return a.clock()
	}
	return time.Now()
}

// everyKnownSessionStatement reads every session id the store knows, the same rule
// hiddenSessionsStatement binds: a session_projects pair, a session_owners pair, a
// session_reached_projects pair or a record of the stored roster names it.
const everyKnownSessionStatement = `
	select session_id from session_projects
	union
	select session_id from session_owners
	union
	select session_id from session_reached_projects
	union
	select record->>'session_id' from route_roster roster cross join lateral jsonb_array_elements(roster.sessions) record
	where record->>'session_id' is not null`

// knownSessions is every session id the store knows and whether the hold may trust the answer.
// The answer is a snapshot nothing writes again, so its caller reads it with no lock while
// notifications arrive: the ids notified since the snapshot was published (added) are merged into
// a new one here, once for however many notifications came. A memory whose LISTEN cannot be
// trusted answers nothing to trust (trusted), and so does a read that finds another load already
// running: one load runs at a time, and the answers that meet it take the slow path rather than
// read the union again. A load merges the ids notified while it ran (added) rather than throwing
// its work away. An answer it cannot trust makes the hold take every session-shaped string for a
// candidate and keep nothing.
func (a *AnswerNames) knownSessions(ctx context.Context, pool store.Queryer) (map[string]bool, bool, error) {
	if a == nil {
		return nil, false, nil
	}
	a.mu.Lock()
	if !a.trustedLocked() {
		a.mu.Unlock()
		return nil, false, nil
	}
	if a.known != nil {
		if len(a.added) > 0 {
			// A copy, since a scan may still be reading the snapshot published before.
			merged := make(map[string]bool, len(a.known)+len(a.added))
			maps.Copy(merged, a.known)
			maps.Copy(merged, a.added)
			a.known, a.added = merged, nil
		}
		known := a.known
		a.mu.Unlock()
		return known, true, nil
	}
	if a.loading {
		a.mu.Unlock()
		return nil, false, nil
	}
	a.loading = true
	at := a.sequence
	a.mu.Unlock()
	loaded, err := everyKnownSession(ctx, pool)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.loading = false
	if err != nil {
		a.added = nil
		return nil, false, err
	}
	if !a.trustedLocked() || a.dropped > at {
		// Everything was dropped while the load ran, so what it read may name a session of a
		// rule that has since moved, or the memory cannot be trusted now: it is not published,
		// and the next answer reads it again.
		a.added = nil
		return nil, false, nil
	}
	// Every id notified while the load ran is merged into what it publishes: a notification only
	// adds a name, so the union it read plus those names is the set as it stands now.
	maps.Copy(loaded, a.added)
	a.known, a.added = loaded, nil
	return loaded, true, nil
}

// everyKnownSession reads the union the store knows.
func everyKnownSession(ctx context.Context, pool store.Queryer) (map[string]bool, error) {
	rows, err := pool.Query(ctx, everyKnownSessionStatement)
	if err != nil {
		return nil, fmt.Errorf("read the sessions the store knows: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the sessions the store knows: %w", err)
	}
	known := make(map[string]bool, len(ids))
	for _, id := range ids {
		known[id] = true
	}
	return known, nil
}

// answerSightKey names one sight among the decisions this process keeps: the viewer as every
// clause binds it (access.VisibilityArgument), and whether the hold reads logins for it, since
// that decides which names it asks about.
func answerSightKey(viewer model.Viewer, persons bool) string {
	key := string(access.VisibilityArgument(viewer))
	if persons {
		return key + "\npersons"
	}
	return key
}

// decided is what this memory already holds of candidates for the sight (viewer, persons): the
// decisions it has, the names it has none of, and the sequence the read of those names begins at
// (keep). A memory it cannot trust (trustedLocked) holds nothing, so every candidate is undecided.
func (a *AnswerNames) decided(viewer model.Viewer, persons bool, candidates answerNames) (hidden answerNames, ask answerAsked, at uint64) {
	hidden = answerNames{sessions: map[string]bool{}, persons: map[string]bool{}, projects: candidates.projects}
	asked := func(sight map[string]bool, from map[string]bool, into map[string]bool) []string {
		var undecided []string
		for name := range from {
			held, known := sight[name]
			switch {
			case !known:
				undecided = append(undecided, name)
			case held:
				into[name] = true
			}
		}
		return undecided
	}
	if a == nil {
		return hidden, answerAsked{
			sessions: asked(nil, candidates.sessions, hidden.sessions),
			persons:  asked(nil, candidates.persons, hidden.persons),
		}, 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	at = a.sequence
	sight := &answerSightNames{}
	if a.trustedLocked() {
		if held := a.sights[answerSightKey(viewer, persons)]; held != nil {
			sight = held
		}
	}
	return hidden, answerAsked{
		sessions: asked(sight.sessions, candidates.sessions, hidden.sessions),
		persons:  asked(sight.persons, candidates.persons, hidden.persons),
	}, at
}

// answerAsked are the names one answer's read asks the database about: those this memory holds no
// decision of.
type answerAsked struct {
	sessions, persons []string
}

// keep stores what one read decided of the names it asked about, for the sight (viewer, persons),
// where nothing has moved since the read began at the sequence at: a notification of one of those
// names, or a drop of everything, leaves it unkept, and the next answer reads it again, and so
// does a memory it cannot trust (trustedLocked). A process whose decisions reach their bound drops
// them all.
func (a *AnswerNames) keep(viewer model.Viewer, persons bool, at uint64, ask answerAsked, hidden answerNames) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.trustedLocked() || a.dropped > at {
		return
	}
	key := answerSightKey(viewer, persons)
	sight := a.sights[key]
	if sight == nil {
		sight = &answerSightNames{sessions: map[string]bool{}, persons: map[string]bool{}}
		a.sights[key] = sight
	}
	for _, kept := range []struct {
		asked    []string
		notified string
		hidden   map[string]bool
		into     map[string]bool
	}{
		{ask.sessions, "s:", hidden.sessions, sight.sessions},
		{ask.persons, "p:", hidden.persons, sight.persons},
	} {
		for _, name := range kept.asked {
			if a.changed[kept.notified+name] > at {
				continue
			}
			if _, held := kept.into[name]; !held {
				a.entries++
			}
			kept.into[name] = kept.hidden[name]
		}
	}
	if a.entries > answerNamesEntryBound {
		a.dropLocked()
	}
}
