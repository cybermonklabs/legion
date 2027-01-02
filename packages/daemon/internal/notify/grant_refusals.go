package notify

import (
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

// GrantRefusalLasts bounds how long the daemon takes a subject as outside its login's grant without asking the server
// again. A new login asks at once, and the bound is for a server that changes the grant of a login that stands.
const GrantRefusalLasts = 15 * time.Minute

type grantRefusals struct {
	now func() time.Time

	mu      sync.Mutex
	refused map[string]grantRefusal
}

type grantRefusal struct {
	conn  *nats.Conn
	login uint64
	until time.Time
	err   error
}

func (g *grantRefusals) standing(conn *nats.Conn, subject string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	known, ok := g.refused[subject]
	if !ok || known.conn != conn || known.login != conn.Stats().Reconnects || !g.now().Before(known.until) {
		return nil
	}
	return known.err
}

func (g *grantRefusals) keep(conn *nats.Conn, login uint64, subject string, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.refused == nil {
		g.refused = map[string]grantRefusal{}
	}
	g.refused[subject] = grantRefusal{conn: conn, login: login, until: g.now().Add(GrantRefusalLasts), err: err}
}
