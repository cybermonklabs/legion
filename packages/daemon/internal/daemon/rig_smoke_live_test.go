//go:build e2e

package daemon

import (
	"os"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const rigSmokeTask = "Reply with the one word READY and nothing else. Call no tool."

func (r *rig) registered(assertion string, token claim.Token) (session string) {
	var (
		row     rigSessionRow
		found   bool
		readErr error
	)
	listed := testwait.Holds(3*time.Minute, time.Second, func() bool {
		held, ok := r.heldClaim(token)
		if !ok || held.Session == "" {
			return false
		}
		session = held.Session
		row, found, readErr = r.sessionRow(session)
		return found && row.State == notify.StateLive && row.LastSeen >= r.booted.UnixMilli()
	})
	switch {
	case session == "":
		r.fails(assertion, "%s registered no session with the daemon within 3m of its boot", token)
	case !found:
		r.fails(assertion, "the listener's session list holds no row for session %s of %s within 3m (its last read: %v)", session, token, readErr)
	case !listed:
		r.fails(assertion, "the listener lists session %s of %s as %s, want it live and seen since the daemon's boot at %s",
			session, token, row.raw, clockAt(r.booted))
	}
	r.note("the listener lists %s's session: %s", token, row.raw)
	return session
}

func rigCards(path, text string) []string {
	body, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var cards []string
	for _, card := range sessionsReadTranscript(body).envoy {
		if strings.Contains(card, text) {
			cards = append(cards, card)
		}
	}
	return cards
}
