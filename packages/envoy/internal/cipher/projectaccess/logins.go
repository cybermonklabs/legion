package projectaccess

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	loginTellLimit  = time.Second
	loginTellAgain  = 2 * time.Second
	loginToldWithin = time.Hour
	maxToldLogins   = 4096
)

var errLoginRefused = errors.New("projectaccess: dispatch takes no such login")

// Logins tells Dispatch of each login that names projects, before the broker hands it out. Dispatch then
// hides the agent from whoever may not see one of them, also before the agent's first request there. A
// login that Dispatch could not be told of is handed out all the same: this process tells it again until
// Dispatch has it, and a restarted one at the login's next renewal.
type Logins struct {
	client *Client
	clock  clock.Clock

	mu     sync.Mutex
	told   map[string]bool
	behind []lateLogin
}

type lateLogin struct {
	session, body string
	since         time.Time
}

// NewLogins has client tell Dispatch.
func NewLogins(clk clock.Clock, client *Client) *Logins {
	return &Logins{client: client, clock: clk, told: map[string]bool{}}
}

// Tell returns once Dispatch has login, or after loginTellLimit. While an earlier login still waits to be
// told, it does not wait at all, so that an outage of Dispatch slows no login but its first.
func (l *Logins) Tell(ctx context.Context, login oauthwire.IssuedLogin) {
	body, err := json.Marshal(login)
	if err != nil {
		slog.ErrorContext(ctx, "broker: a login could not be written for Dispatch", "session", login.Session, "error", err)
		return
	}
	late := lateLogin{session: login.Session, body: string(body), since: l.clock.Now()}
	if l.settledOrBehind(late) {
		return
	}
	switch err := l.tell(ctx, late); {
	case err == nil:
		l.remember(late)
	case errors.Is(err, errLoginRefused):
		logUntold(late, err)
	case !errors.Is(err, context.Canceled):
		slog.WarnContext(ctx, "broker: Dispatch was not told of a login before it was handed out; it is told again until it has it",
			"session", late.session, "error", err)
		l.fallBehind(late)
	}
}

func (l *Logins) tell(ctx context.Context, late lateLogin) error {
	ctx, cancel := l.clock.WithTimeout(ctx, loginTellLimit)
	defer cancel()
	answer, err := l.client.read.Post(ctx, l.client.Commit, oauthwire.IssuedLoginPath, []byte(late.body))
	switch {
	case err != nil:
		return err
	case answer.Status == http.StatusNoContent:
		return nil
	case answer.Status == http.StatusBadRequest:
		return fmt.Errorf("%w: %d with the code %q", errLoginRefused, answer.Status, dispatchread.RefusalCode(answer.Body))
	}
	return fmt.Errorf("projectaccess: dispatch answered %s %d with the code %q", oauthwire.IssuedLoginPath, answer.Status, dispatchread.RefusalCode(answer.Body))
}

func (l *Logins) settledOrBehind(late lateLogin) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.told[late.body] {
		return true
	}
	if len(l.behind) == 0 {
		return false
	}
	l.waitLocked(late)
	return true
}

func (l *Logins) remember(late lateLogin) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rememberLocked(late)
}

func (l *Logins) rememberLocked(late lateLogin) {
	if len(l.told) >= maxToldLogins {
		clear(l.told)
	}
	l.told[late.body] = true
}

func (l *Logins) fallBehind(late lateLogin) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.behind) == 0 {
		go l.catchUp()
	}
	l.waitLocked(late)
}

func (l *Logins) waitLocked(late lateLogin) {
	if slices.ContainsFunc(l.behind, func(waits lateLogin) bool { return waits.body == late.body }) {
		return
	}
	l.behind = append(l.behind, late)
}

func (l *Logins) catchUp() {
	ctx := context.Background()
	for l.clock.Sleep(ctx, loginTellAgain) == nil {
		for answered := true; answered; {
			l.mu.Lock()
			late := l.behind[0]
			l.mu.Unlock()
			var left int
			if answered, left = l.settle(late, l.tell(ctx, late)); left == 0 {
				slog.Info("broker: no login waits any longer to be told to Dispatch")
				return
			}
		}
	}
}

// settle takes late, the first login of the list, off it. It puts it last where Dispatch may still take it,
// so that one that Dispatch keeps failing holds up no other.
func (l *Logins) settle(late lateLogin, err error) (answered bool, left int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.behind = l.behind[1:]
	answered = err == nil || errors.Is(err, errLoginRefused)
	switch {
	case err == nil:
		l.rememberLocked(late)
	case answered || l.clock.Now().Sub(late.since) >= loginToldWithin:
		logUntold(late, err)
	default:
		l.behind = append(l.behind, late)
	}
	return answered, len(l.behind)
}

func logUntold(late lateLogin, err error) {
	slog.Warn("broker: Dispatch is not told of a login, so Dispatch learns its projects from the agent's first request",
		"session", late.session, "error", err)
}
