package agenthistory

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"regexp"
	"slices"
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
	// The registry stores a batch one entry after the other, with up to three synced writes each,
	// and answers when all are stored. The whole batch has to fit registrywrite's request timeout.
	batchEntries   = 64
	batchBytes     = 1 << 20
	heartbeatEvery = time.Minute
	notFoundRetry  = time.Minute
	failureBackoff = 2 * time.Second
	failureMax     = time.Minute
	registryTime   = "2006-01-02T15:04:05.000Z07:00"
)

var keySafe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

type Entry = listenerwire.LegionAgentEntry

func entryOf(row store.AgentConversation) (Entry, string) {
	if !keySafe.MatchString(row.Session) {
		return Entry{}, "its session id is not one the registry can key"
	}
	if !agentTokenOfRole(row.Token, row.Project, row.Issue, row.Role) {
		return Entry{}, fmt.Sprintf("its token %s names no agent of role %s on project %s and issue %s", row.Token, row.Role, row.Project, row.Issue)
	}
	switch row.Harness {
	case runtime.BackendOmp, runtime.BackendClaude, runtime.BackendCodex:
	default:
		return Entry{}, fmt.Sprintf("its harness %q is unsupported", row.Harness)
	}
	return Entry{
		SessionID: row.Session, LegionProject: row.Project, Issue: row.Issue, Role: string(row.Role), RoleToken: string(row.Token),
		Title: Title(row.Role, row.Issue), Harness: string(row.Harness), StartedAt: row.StartedAt.UTC().Format(registryTime),
	}, ""
}

// entryOf is the package's entryOf with the capabilities the mirror declares.
func (m *Mirror) entryOf(row store.AgentConversation) (Entry, string) {
	entry, why := entryOf(row)
	if why == "" && len(m.cfg.Capabilities) > 0 {
		entry.Capabilities = slices.Clone(m.cfg.Capabilities)
	}
	return entry, why
}

// sameEntry compares two entries field by field: Capabilities makes Entry a type that == refuses.
func sameEntry(a, b Entry) bool {
	capsA, capsB := a.Capabilities, b.Capabilities
	a.Capabilities, b.Capabilities = nil, nil
	return reflect.DeepEqual(a, b) && slices.Equal(capsA, capsB)
}

func agentTokenOfRole(token claim.Token, project, issue string, role claim.Role) bool {
	if role == claim.RoleController {
		return issue == "" && token == claim.ControllerToken(project)
	}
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

type Clock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

type RealClock struct{}

func (RealClock) Now() time.Time                         { return time.Now() }
func (RealClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

type MirrorConfig struct {
	BaseURL, Token string
	Project        string
	Answering      bool
	Store          Store
	Clock          Clock
	Log            *slog.Logger
	Transport      http.RoundTripper

	// Capabilities are declared on each entry the mirror writes. A daemon whose answers loop is on
	// declares listenerwire.AnswerKeyCapability: its reply path sends answer_key on a granted reply.
	Capabilities []string
}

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

func NewMirror(cfg MirrorConfig) *Mirror {
	return &Mirror{cfg: cfg, wake: make(chan struct{}, 1), writer: registrywrite.New(cfg.BaseURL, cfg.Token, cfg.Transport, cfg.Log)}
}

func (m *Mirror) Put(row store.AgentConversation) {
	entry, why := m.entryOf(row)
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

// Run mirrors known rows while history is being restored. It advertises configured
// answering once the mirror has published the restored snapshot. A nil restored
// channel starts with the history available.
func (m *Mirror) Run(ctx context.Context, restored <-chan struct{}) {
	answering := false
	if restored != nil && ctx.Err() == nil {
		m.beat(ctx, m.cfg.Clock.Now(), false)
	}
	for ctx.Err() == nil {
		now := m.cfg.Clock.Now()
		select {
		case <-restored:
			restored = nil
			m.booted = false
			m.writes.next = time.Time{}
		default:
		}
		if !now.Before(m.writes.next) && m.pendingWrites() {
			if result := m.write(ctx, now); result == registrywrite.Sent && restored == nil && m.cfg.Answering && !answering {
				answering = true
				m.heartbeat.next = time.Time{}
			}
		}
		if ctx.Err() != nil {
			return
		}
		if now := m.cfg.Clock.Now(); !now.Before(m.heartbeat.next) {
			m.beat(ctx, now, answering)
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
		case <-restored:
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

func (m *Mirror) beat(ctx context.Context, now time.Time, answering bool) {
	body := listenerwire.LegionProjectRequest{Answering: &answering, UpdatedAt: now.UTC().Format(registryTime)}
	result := m.writer.Answering(ctx, m.cfg.Project, body)
	m.heartbeat.schedule(now, result, heartbeatEvery)
}

func (m *Mirror) write(ctx context.Context, now time.Time) registrywrite.Outcome {
	result := m.writeAll(ctx)
	m.writes.schedule(now, result, 0)
	return result
}

func (m *Mirror) writeAll(ctx context.Context) registrywrite.Outcome {
	if !m.booted {
		rows, err := m.cfg.Store.AgentConversations(ctx, m.cfg.Project)
		if err != nil {
			if ctx.Err() == nil {
				m.cfg.Log.Warn("legion daemon could not read its conversation history for the agent registry; trying again", "error", err)
			}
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
		if len(m.puts) > 0 && sameEntry(m.puts[0], entry) {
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
		entry, why := m.entryOf(row)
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
	case registrywrite.NotFound, registrywrite.CredentialRefused:
		l.failures, l.next = 0, now.Add(notFoundRetry)
	default:
		l.failures++
		l.next = now.Add(min(backoff.Wait(failureBackoff, l.failures), failureMax))
	}
}
