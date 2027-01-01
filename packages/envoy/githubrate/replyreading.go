package githubrate

import (
	"log/slog"
	"maps"
	"sync"
	"time"
)

// ReadingIdentity is what a program's list of its App's installations names of one installation,
// for the installation's reading lines (Write).
type ReadingIdentity struct {
	AppID, AppSlug, Owner string
	// Installations is how many installations the list held, suspended ones included.
	Installations int
	Permissions   map[string]string
}

// ReplyReadings writes each installation's github_rate_reading lines from GitHub's answers to the
// process's own calls (Counter.OnReply), and sends no request of its own. A reply writes a line
// where the installation has had none for Interval, and where it is the installation's first reply
// in the last minute before one of its counters resets, which marks the line before_reset. A line
// names a counter's count only from a recent reply on that counter: one within Interval, and for a
// counter in its last minute, one within that minute. Any other counter it names with no count,
// limit 0, as Counter.Observe names a reset it holds no count of. An installation with no recent
// reply has no line, as a reading that could not be read.
type ReplyReadings struct {
	Counter                   *Counter
	Log                       *slog.Logger
	Program, Process, Project string
	// Identify names the installation as the program's installation list last named it, and
	// answers false where the list did not name it: such an installation has no line.
	Identify func(installation string) (ReadingIdentity, bool)
	// Unlisted, where set, is told of each reply under an installation Identify does not name, on
	// the replying call's goroutine, so it must not block.
	Unlisted func(installation string)

	mu   sync.Mutex
	held map[string]*replyState
}

type replyState struct {
	line time.Time
	// latest is the installation's latest reply on each counter.
	latest map[string]Reply
	// lastMinute is, for each counter, the reset whose last minute a line has already been
	// written in.
	lastMinute map[string]time.Time
}

// Start has the counter tell the readings of each reply.
func (r *ReplyReadings) Start() {
	r.Counter.OnReply(r.reply)
}

func (r *ReplyReadings) reply(reply Reply) {
	identity, listed := r.Identify(reply.Installation)
	at := reply.At
	r.mu.Lock()
	if r.held == nil {
		r.held = map[string]*replyState{}
	}
	state := r.held[reply.Installation]
	if state == nil {
		state = &replyState{latest: map[string]Reply{}, lastMinute: map[string]time.Time{}}
		r.held[reply.Installation] = state
	}
	state.latest[reply.Resource] = reply
	if !listed {
		r.mu.Unlock()
		if r.Unlisted != nil {
			r.Unlisted(reply.Installation)
		}
		return
	}
	known := map[string]Reply{}
	for counter, latest := range state.latest {
		if stands(latest, at) {
			known[counter] = latest
		}
	}
	first := false
	for counter, latest := range known {
		if InLastMinute(at, latest.Reading.Reset) && !sameWindow(state.lastMinute[counter], latest.Reading.Reset) {
			first = true
		}
	}
	if !first && !state.line.IsZero() && at.Sub(state.line) < Interval {
		r.mu.Unlock()
		return
	}
	state.line = at
	for counter, latest := range known {
		if InLastMinute(at, latest.Reading.Reset) {
			state.lastMinute[counter] = latest.Reading.Reset
		}
	}
	r.mu.Unlock()
	r.write(reply.Installation, identity, known, at)
}

// stands reports whether a reply's reading still names its counter's count at at: it names a
// count, its reset has not passed, it came within Interval, and where the counter is in its last
// minute, it came within that minute.
func stands(reply Reply, at time.Time) bool {
	reset := reply.Reading.Reset
	if reply.Reading.Limit <= 0 || !reset.After(at) || at.Sub(reply.At) > Interval {
		return false
	}
	return !InLastMinute(at, reset) || !reply.At.Before(reset.Add(-LastMinute))
}

// sameWindow reports whether two resets name one window: GitHub names one counter's reset up to
// seconds apart across answers.
func sameWindow(a, b time.Time) bool {
	if a.IsZero() || b.IsZero() {
		return false
	}
	return a.Sub(b) <= resetDrift && b.Sub(a) <= resetDrift
}

func (r *ReplyReadings) write(installation string, identity ReadingIdentity, known map[string]Reply, at time.Time) {
	reading := Reading{Program: r.Program, Process: r.Process, Project: r.Project,
		AppID: identity.AppID, AppSlug: identity.AppSlug, Owner: identity.Owner, InstallationID: installation,
		Installations: identity.Installations, Permissions: identity.Permissions}
	core, coreKnown := known[Core]
	graphQL, graphQLKnown := known[GraphQL]
	reading.BeforeReset = coreKnown && InLastMinute(at, core.Reading.Reset) || graphQLKnown && InLastMinute(at, graphQL.Reading.Reset)
	reading.Core, reading.GraphQL, reading.GraphQLPoints, reading.GraphQLPointsBound = r.Counter.replyCounts(installation, core, coreKnown, graphQL, graphQLKnown)
	reading.AppJWT = r.Counter.AppJWT()
	for _, counter := range []string{Core, GraphQL} {
		if reply, ok := known[counter]; ok && reply.Conflict != nil {
			WriteConflict(r.Log, &reading, counter, &reply.Answer, reply.Conflict)
		}
	}
	Write(r.Log, reading)
}

// replyCounts is what a reply reading names of installation's counters: for each known one, its
// reply's reading with the largest used count GitHub has named for that reset since, and the own
// calls of the counter's established window; for each other one, no count and no own calls. The
// GraphQL points are the established GraphQL window's, as a sampled reading names them.
func (c *Counter) replyCounts(installation string, core Reply, coreKnown bool, graphQL Reply, graphQLKnown bool) (Bucket, Bucket, map[string]int, map[string]int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	counts := func(resource string, reply Reply, known bool) Bucket {
		if !known {
			return Bucket{}
		}
		held := reply.Reading
		if r := ownReset(c.resets[window{installation: installation, counter: resource}], held.Reset); r != nil && r.used > held.Used {
			held.Used = r.used
		}
		held.Own = c.own(installation, resource)
		return held
	}
	points, bound := map[string]int{}, map[string]int{}
	if counted := c.established(installation, GraphQL); counted != nil {
		maps.Copy(points, counted.points)
		maps.Copy(bound, counted.bound)
	}
	return counts(Core, core, coreKnown), counts(GraphQL, graphQL, graphQLKnown), points, bound
}
