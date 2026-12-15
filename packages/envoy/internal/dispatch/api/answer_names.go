package api

import (
	"context"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pglisten"
)

// answerNamesChannel carries each change that can move what a caller sees of one name the answer
// hold reads (answer_hold.go), so a process drops what it decided of that name alone rather than
// reading every answer's names again. Its payload is `s:<session id>`, `p:<login>`, or empty,
// which drops everything. The triggers of migration 20261215143138_answer_names_notify send it;
// store.AccessChangedChannel, which a project's owner, visibility, list or group announces, is a
// drop of everything too.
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
// tables the two rules read are session_projects, session_owners, route_roster (through
// route_roster_session_projects) and session_projects_filled for a session
// (access.SessionClause, the function session_clause_visible), and people, projects,
// project_access and access_group_members for a person (access.PersonClause). The first four
// notify through the migration's triggers; a write of the last three announces an access change,
// which drops everything, and a write of people notifies the person it names.
//
// Between a write's commit and its notification reaching this process a decision can be stale by
// the milliseconds the notification takes. That is the race every read has with a write that
// commits just after it: an answer read a moment earlier would have read the same rows.
//
// While no LISTEN stands - before the hub's first connection, and after a connection is lost -
// nothing is kept: every answer reads its names again, and takes every session-shaped string for a
// candidate, since the known set cannot be trusted either. That is the slow path the hold ran
// before this, and it is correct. A server whose Deps carry no AnswerNames, which is every test
// rig and every other binary, runs the same way.
type AnswerNames struct {
	mu sync.Mutex
	// listening is that a LISTEN stands on the hub's connection: only then is anything kept.
	listening bool
	// known is every session id the store knows, loaded once and kept current by the
	// notifications; nil until it is loaded.
	known map[string]bool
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
	// drops it, since each is a write that can move what some caller sees.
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
// resolves). A memory with no standing LISTEN keeps nothing, since nothing would drop it; an
// empty credential, which no caller proved, is kept under no name.
func (a *AnswerNames) rememberViewer(credential string, viewer model.Viewer) {
	if a == nil || credential == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.listening {
		return
	}
	a.viewers[credential] = viewer
}

// rememberedViewer is what credential last resolved to, and false where this process has not
// resolved it since the last write that could move it.
func (a *AnswerNames) rememberedViewer(credential string) (model.Viewer, bool) {
	if a == nil || credential == "" {
		return model.Viewer{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.listening {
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
// everything, each connection starts the memory again, and a connection lost ends it until the
// next. Every handler runs on the hub's own goroutine and only marks state, as the hub requires.
func (a *AnswerNames) Listen(hub *pglisten.Hub) {
	hub.Handle(answerNamesChannel, a.changedName)
	hub.Handle(store.AccessChangedChannel, func(string) { a.dropAll() })
	hub.OnConnected(a.connected)
	hub.OnDisconnected(a.disconnected)
}

// changedName handles one notification of answerNamesChannel: it drops what every sight decided
// of the name it carries, and an empty payload drops everything. A session the payload names is
// added to the known set, since a session becomes known by the write that notifies here, and a
// session that has stopped being known is left in it: the statements answer a name the store no
// longer knows as hidden from nobody, which is what it is.
func (a *AnswerNames) changedName(payload string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sequence++
	if payload == "" {
		a.dropLocked()
		return
	}
	a.changed[payload] = a.sequence
	name, kind := payload[1:], payload[0]
	if kind == 's' && a.known != nil {
		a.known[name] = true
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

// dropLocked is dropAll's work with a.mu held.
func (a *AnswerNames) dropLocked() {
	a.dropped = a.sequence
	a.known = nil
	a.sights = map[string]*answerSightNames{}
	a.changed = map[string]uint64{}
	a.viewers = map[string]model.Viewer{}
	a.entries = 0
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

// everyKnownSessionStatement reads every session id the store knows, the same rule
// hiddenSessionsStatement binds: a session_projects pair, a session_owners pair or a record of the
// stored roster names it.
const everyKnownSessionStatement = `
	select session_id from session_projects
	union
	select session_id from session_owners
	union
	select record->>'session_id' from route_roster roster cross join lateral jsonb_array_elements(roster.sessions) record
	where record->>'session_id' is not null`

// knownSessions is every session id the store knows and whether the hold may trust the answer: a
// memory with no standing LISTEN answers nothing to trust, and so does a load a notification
// arrived during, which is read again on the next answer. An answer it cannot trust makes the
// hold take every session-shaped string for a candidate and keep nothing.
func (a *AnswerNames) knownSessions(ctx context.Context, pool store.Queryer) (map[string]bool, bool, error) {
	if a == nil {
		return nil, false, nil
	}
	a.mu.Lock()
	if !a.listening {
		a.mu.Unlock()
		return nil, false, nil
	}
	if a.known != nil {
		known := a.known
		a.mu.Unlock()
		return known, true, nil
	}
	at := a.sequence
	a.mu.Unlock()
	rows, err := pool.Query(ctx, everyKnownSessionStatement)
	if err != nil {
		return nil, false, fmt.Errorf("read the sessions the store knows: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, false, fmt.Errorf("read the sessions the store knows: %w", err)
	}
	known := make(map[string]bool, len(ids))
	for _, id := range ids {
		known[id] = true
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.listening || a.sequence != at {
		// A notification arrived while this read ran, so what it answers may already be old: it
		// is not kept, and the next answer reads it again.
		return nil, false, nil
	}
	a.known = known
	return known, true, nil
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
// (keep). A memory with no standing LISTEN holds nothing, so every candidate is undecided.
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
	if a.listening {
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
// names, or a drop of everything, leaves it unkept, and the next answer reads it again. A process
// whose decisions reach their bound drops them all.
func (a *AnswerNames) keep(viewer model.Viewer, persons bool, at uint64, ask answerAsked, hidden answerNames) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.listening || a.dropped > at {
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
