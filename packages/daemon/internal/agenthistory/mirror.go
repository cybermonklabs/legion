package agenthistory

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/registrywrite"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const (
	batchEntries   = 256
	batchBytes     = 1 << 20
	heartbeatEvery = time.Minute
	notFoundRetry  = time.Minute
	failureBackoff = 2 * time.Second
	failureMax     = time.Minute
	registryTime   = "2006-01-02T15:04:05.000Z07:00"
)

var keySafe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// Entry is one registry entry as the listener's write routes take it, the listener's wire type
// (listenerwire.LegionAgentEntry): LegionProject is the Legion project token role tokens carry
// (claim.ProjectToken), never the Dispatch project; StartedAt is RFC 3339 UTC. The mirror leaves
// RecordedAt out, which the listener sets.
type Entry = listenerwire.LegionAgentEntry

func entryOf(row store.AgentConversation) (Entry, string) {
	if !keySafe.MatchString(row.Session) {
		return Entry{}, "its session id is not one the registry can key"
	}
	if !agentTokenOfRole(row.Token, row.Project, row.Issue, row.Role) {
		return Entry{}, fmt.Sprintf("its token %s names no agent of role %s on project %s and issue %s", row.Token, row.Role, row.Project, row.Issue)
	}
	if row.Harness != runtime.BackendOmp && row.Harness != runtime.BackendClaude {
		return Entry{}, fmt.Sprintf("its harness %q is neither omp nor claude", row.Harness)
	}
	return Entry{
		SessionID: row.Session, LegionProject: row.Project, Issue: row.Issue, Role: string(row.Role), RoleToken: string(row.Token),
		Title: Title(row.Role, row.Issue), Harness: string(row.Harness), StartedAt: row.StartedAt.UTC().Format(registryTime),
	}, ""
}

func agentTokenOfRole(token claim.Token, project, issue string, role claim.Role) bool {
	_, agent, ok := token.Cut()
	if !ok || !claim.IsRole(role) {
		return false
	}
	if agent != claim.RoleAgentName(role) {
		if numbered, ok := claim.NumberedAgentRole(string(agent), []claim.Role{role}); !ok || numbered != role {
			return false
		}
	}
	want, err := claim.AgentToken(project, issue, agent)
	return err == nil && token == want
}

// Clock is time as the mirror sees it.
type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// RealClock is the wall clock.
type RealClock struct{}

func (RealClock) Now() time.Time                         { return time.Now() }
func (RealClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// MirrorConfig is what a Mirror is built from.
type MirrorConfig struct {
	BaseURL, Token string
	Project        string
	Answering      bool
	Store          Store
	Clock          Clock
	Log            *slog.Logger
	Client         *http.Client
}

// Mirror writes the project's `answering` key to the listener's Legion agent registry every
// minute, and, with a Store, the history: once Run starts, every recorded conversation of the
// project in batches (each at most 256 entries and 1 MiB), then the registrations Put hands it.
// Nothing it does blocks the boot or a registration. Its writes go through a registrywrite.Writer:
// a route an older listener answers 404 is logged once and tried again each minute; any other
// failure is tried again on a backoff. A write the listener refuses (400 or 409: an entry it
// will never take; or a 500 with the code listenerwire.CodeMalformedRecord: a stored entry of the
// session it cannot decode, which the writer logs once at ERROR and counts) is logged and dropped;
// a refused batch is sent again an entry at a time, so one bad entry costs only itself.
type Mirror struct {
	cfg  MirrorConfig
	wake chan struct{}

	mu   sync.Mutex
	puts []Entry

	writer    *registrywrite.Writer
	booted    bool
	batches   [][]Entry
	writes    lane
	heartbeat lane
}

type lane struct {
	next     time.Time
	failures int
}

// NewMirror builds a mirror that writes nothing until Run.
func NewMirror(cfg MirrorConfig) *Mirror {
	return &Mirror{cfg: cfg, wake: make(chan struct{}, 1), writer: registrywrite.New(cfg.BaseURL, cfg.Token, cfg.Client, cfg.Log)}
}

// Put queues the registration row for one PUT of its session, never waiting on the listener.
func (m *Mirror) Put(row store.AgentConversation) {
	entry, why := entryOf(row)
	if why != "" {
		m.cfg.Log.Warn("legion daemon does not write the conversation to the agent registry: "+why, "session", row.Session, "claim", row.Token)
		return
	}
	m.mu.Lock()
	m.hold(entry)
	m.mu.Unlock()
	m.wakeRun()
}

func (m *Mirror) hold(entry Entry) {
	for i := range m.puts {
		if m.puts[i].SessionID == entry.SessionID {
			m.puts[i] = entry
			return
		}
	}
	m.puts = append(m.puts, entry)
}

func (m *Mirror) wakeRun() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

// Run writes until ctx ends: the heartbeat at once and then each minute, the recorded history in
// batches, and every Put as it comes, each kind on its own schedule (lane), so a route an older
// listener lacks never holds up one it has. Without a Store it writes the heartbeat alone.
func (m *Mirror) Run(ctx context.Context) {
	for {
		now := m.cfg.Clock.Now()
		if !now.Before(m.heartbeat.next) {
			m.beat(ctx, now)
		}
		if !now.Before(m.writes.next) && m.pendingWrites() {
			m.write(ctx, now)
		}
		if ctx.Err() != nil {
			return
		}
		next := m.heartbeat.next
		if m.pendingWrites() && m.writes.next.Before(next) {
			next = m.writes.next
		}
		select {
		case <-ctx.Done():
			return
		case <-m.cfg.Clock.After(max(next.Sub(m.cfg.Clock.Now()), 0)):
		case <-m.wake:
		}
	}
}

func (m *Mirror) pendingWrites() bool {
	if m.cfg.Store == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.booted || len(m.batches) > 0 || len(m.puts) > 0
}

func (m *Mirror) beat(ctx context.Context, now time.Time) {
	answering := m.cfg.Answering
	body := listenerwire.LegionProjectRequest{Answering: &answering, UpdatedAt: now.UTC().Format(registryTime)}
	result := m.writer.Answering(ctx, m.cfg.Project, body)
	m.heartbeat.schedule(now, result, heartbeatEvery)
}

func (m *Mirror) write(ctx context.Context, now time.Time) {
	result := m.writeAll(ctx)
	m.writes.schedule(now, result, 0)
}

func (m *Mirror) writeAll(ctx context.Context) registrywrite.Outcome {
	if !m.booted {
		rows, err := m.cfg.Store.AgentConversations(ctx, m.cfg.Project)
		if err != nil {
			m.cfg.Log.Warn("legion daemon could not read its conversation history for the agent registry; trying again", "error", err)
			return registrywrite.Failed
		}
		batches := m.batchesOf(rows)
		m.mu.Lock()
		m.batches, m.booted = batches, true
		m.mu.Unlock()
	}
	for {
		m.mu.Lock()
		if len(m.batches) == 0 {
			m.mu.Unlock()
			break
		}
		batch := m.batches[0]
		m.mu.Unlock()
		result := m.writer.Batch(ctx, listenerwire.LegionAgentBatch{Entries: batch})
		switch result {
		case registrywrite.Sent:
			m.popBatch(nil)
		case registrywrite.Refused:
			var singles [][]Entry
			if len(batch) > 1 {
				for _, entry := range batch {
					singles = append(singles, []Entry{entry})
				}
			}
			m.popBatch(singles)
		default:
			return result
		}
	}
	for {
		m.mu.Lock()
		if len(m.puts) == 0 {
			m.mu.Unlock()
			return registrywrite.Sent
		}
		entry := m.puts[0]
		m.mu.Unlock()
		result := m.writer.Entry(ctx, entry)
		if result != registrywrite.Sent && result != registrywrite.Refused {
			return result
		}
		m.mu.Lock()
		if len(m.puts) > 0 && m.puts[0] == entry {
			m.puts = m.puts[1:]
		}
		m.mu.Unlock()
	}
}

func (m *Mirror) popBatch(replace [][]Entry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if replace == nil {
		m.batches = m.batches[1:]
		return
	}
	m.batches = append(replace, m.batches[1:]...)
}

func (m *Mirror) entriesOf(rows []store.AgentConversation) []Entry {
	registered := map[claim.Token]time.Time{}
	for _, row := range rows {
		if row.Source == store.ConversationRegistered && row.StartedAt.After(registered[row.Token]) {
			registered[row.Token] = row.StartedAt
		}
	}
	var entries []Entry
	for _, row := range rows {
		if newest, ok := registered[row.Token]; ok && row.Source == store.ConversationScanned && !row.StartedAt.Before(newest) {
			m.cfg.Log.Info("legion daemon does not write a scanned conversation to the agent registry: it would read as its role's newest over a registered one",
				"session", row.Session, "claim", row.Token, "path", row.Location)
			continue
		}
		entry, why := entryOf(row)
		if why != "" {
			m.cfg.Log.Warn("legion daemon does not write the conversation to the agent registry: "+why, "session", row.Session, "claim", row.Token)
			continue
		}
		entries = append(entries, entry)
	}
	return entries
}

func (m *Mirror) batchesOf(rows []store.AgentConversation) [][]Entry {
	var batches [][]Entry
	var batch []Entry
	size := 0
	const envelope = len(`{"entries":[]}`)
	for _, entry := range m.entriesOf(rows) {
		encoded, err := json.Marshal(entry)
		if err != nil || envelope+len(encoded) > batchBytes {
			m.cfg.Log.Warn("legion daemon does not write the conversation to the agent registry: its entry exceeds a batch's 1 MiB bound", "session", entry.SessionID)
			continue
		}
		grown := size + len(encoded)
		if len(batch) > 0 {
			grown++
		}
		if len(batch) == batchEntries || envelope+grown > batchBytes {
			batches = append(batches, batch)
			batch, grown = nil, len(encoded)
		}
		batch, size = append(batch, entry), grown
	}
	if len(batch) > 0 {
		batches = append(batches, batch)
	}
	return batches
}

func (l *lane) schedule(now time.Time, result registrywrite.Outcome, every time.Duration) {
	switch result {
	case registrywrite.Sent, registrywrite.Refused:
		l.failures, l.next = 0, now.Add(every)
		if every == 0 {
			l.next = time.Time{}
		}
	case registrywrite.NotFound:
		l.failures, l.next = 0, now.Add(notFoundRetry)
	default:
		l.failures++
		l.next = now.Add(min(backoff.Wait(failureBackoff, l.failures), failureMax))
	}
}
