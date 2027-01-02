package daemon

import (
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// idleRigRole is what the agents of one role of a pod did, over all launchers and generations of it.
type idleRigRole struct {
	Session string
	// Secret is the boot token of the last start. The controller signs in to the daemon with it.
	Secret        string
	Registered    int
	RegisteredAt  time.Time
	Registrations []idleRigRegistration
	// Turns are the turns that the agent began.
	Turns []idleRigMessage
	// Tasks are the launches that the agent started, as `dispatch task start` does in a turn.
	Tasks []idleRigTaskStart
	// Messages are what Envoy delivered to the agent's session.
	Messages []idleRigMessage
	// Reads are the orders that read the workspace.
	Reads []string
	// Connections are the connections that the daemon acknowledged, by the generation that ran then.
	Connections map[uint64]int
	// Exits are the generations whose agent ended by itself.
	Exits []uint64
}

type idleRigRegistration struct {
	Generation uint64
	Session    string
	Order      shimwire.LauncherStart
}

type idleRigMessage struct {
	ID      string
	Text    string
	At      time.Time
	Session string
}

type idleRigTaskStart struct {
	Launch     shimwire.LauncherTaskLaunch
	Generation uint64
	Text       string
	At         time.Time
}

// idleRigPlan is how an agent of the rig behaves. The zero plan is an agent that ends each turn soon.
type idleRigPlan struct {
	// Background are the kinds of the jobs that run in the agent's background.
	Background []string
	// StayInTurn keeps an open turn open until another plan comes.
	StayInTurn bool
	// WithholdRole keeps the agent from taking its role's name at the listener.
	WithholdRole bool
}

var idleRigReleaseAsk = regexp.MustCompile(`round: \\?"(release:[0-9]+)\\?"`)

type idleRigAgents struct {
	t *testing.T
	// waiting are the open launches of a session at Dispatch, with the work of each.
	waiting func(pod, role, session string) []idleRigTaskStart
	// unlisted says that the rig runs no Envoy listener, so the agents register nowhere.
	unlisted bool

	mu    sync.Mutex
	roles map[string]*idleRigRole
	plans map[string]idleRigPlan
	ends  map[string]uint64
	exits map[string]uint64
}

func newIdleRigAgents(t *testing.T) *idleRigAgents {
	t.Helper()
	return &idleRigAgents{t: t, roles: map[string]*idleRigRole{}, plans: map[string]idleRigPlan{}, ends: map[string]uint64{}, exits: map[string]uint64{}}
}

func idleRigKey(pod, role string) string { return pod + "/" + role }

func (a *idleRigAgents) setPlan(pod, role string, plan idleRigPlan) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.plans[idleRigKey(pod, role)] = plan
}

func (a *idleRigAgents) planOf(pod, role string) idleRigPlan {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.plans[idleRigKey(pod, role)]
}

func (a *idleRigAgents) role(pod, role string) idleRigRole {
	a.mu.Lock()
	defer a.mu.Unlock()
	seen, ok := a.roles[idleRigKey(pod, role)]
	if !ok {
		return idleRigRole{}
	}
	copied := *seen
	copied.Registrations = slices.Clone(seen.Registrations)
	copied.Turns = slices.Clone(seen.Turns)
	copied.Tasks = slices.Clone(seen.Tasks)
	copied.Messages = slices.Clone(seen.Messages)
	copied.Reads = slices.Clone(seen.Reads)
	copied.Exits = slices.Clone(seen.Exits)
	copied.Connections = make(map[uint64]int, len(seen.Connections))
	for generation, count := range seen.Connections {
		copied.Connections[generation] = count
	}
	return copied
}

func (a *idleRigAgents) tasks(pod, role string) []idleRigTaskStart { return a.role(pod, role).Tasks }

func (a *idleRigAgents) messages(pod, role string) []idleRigMessage {
	return a.role(pod, role).Messages
}

func idleRigCount(messages []idleRigMessage, want string) int {
	count := 0
	for _, message := range messages {
		if strings.Contains(message.Text, want) {
			count++
		}
	}
	return count
}

func idleRigTasksWith(tasks []idleRigTaskStart, work string) int {
	count := 0
	for _, task := range tasks {
		if strings.Contains(task.Text, work) {
			count++
		}
	}
	return count
}

func (a *idleRigAgents) saw(pod, role string, record func(*idleRigRole)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	key := idleRigKey(pod, role)
	seen, ok := a.roles[key]
	if !ok {
		seen = &idleRigRole{Connections: map[uint64]int{}}
		a.roles[key] = seen
	}
	record(seen)
}

// nextEnd counts the ends of a session's turns, which go on from one generation to the next.
func (a *idleRigAgents) nextEnd(session string) uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ends[session]++
	return a.ends[session]
}

// exit has the agent of a generation end by itself, as a program that crashes does.
func (a *idleRigAgents) exit(pod, role string, generation uint64) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.exits[idleRigKey(pod, role)] = generation
}

func (a *idleRigAgents) exitOf(pod, role string) uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.exits[idleRigKey(pod, role)]
}
