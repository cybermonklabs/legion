package beside

import (
	"context"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

const roleWait = 8 * time.Second

var roleAgain = 20 * time.Second

type taking struct {
	role string
	word chan nativeclient.Word
}

func roleAt(key string) (nativeclient.Role, error) {
	name, err := contracts.RoleClaimOf(key)
	return nativeclient.Role{Project: name.Project, Name: name.Role}, err
}

func keyOf(role nativeclient.Role) string { return contracts.RoleClaimKey(role.Project, role.Name) }

func (n *nativeSide) Tell(word nativeclient.Word) {
	switch word.Kind {
	case nativeclient.WordHeld, nativeclient.WordLost, nativeclient.WordNotAllowed:
		n.mu.Lock()
		defer n.mu.Unlock()
		if word.Kind != nativeclient.WordHeld {
			n.takeBack(func(g *given) bool { return g.item.Mail == nil && g.item.Role == word.Role })
		}
		n.enqueue(&given{word: &word})
		return
	case nativeclient.WordProjectGone:
		n.mu.Lock()
		defer n.mu.Unlock()
		n.losesProject(word.Project)
	case nativeclient.WordRightsWanted:
		go n.renewRights()
	case nativeclient.WordPending, nativeclient.WordMoves, nativeclient.WordMailMoves, nativeclient.WordTopicsAnswered:
		n.l.Log.Info("the native path", "word", word.Kind, "role", keyOf(word.Role), "topics", word.Topics)
		return
	}
	n.l.Log.Warn("the native path", "word", word.Kind, "role", keyOf(word.Role), "reason", word.Reason, "since", word.Since, "message", word.MessageID, "topics", word.Topics, "project", word.Project)
}

func (n *nativeSide) renewRights() {
	for {
		err := n.p.askAgain(context.Background())
		if err == nil {
			return
		}
		n.l.Log.Warn("the session's rights are not renewed yet", "error", err)
		select {
		case <-n.over:
			return
		case <-time.After(20*time.Second + rand.N(20*time.Second)):
		}
	}
}

func (n *nativeSide) claim() {
	own := n.l.wants()
	wanted := n.l.roleOf(own)
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.leaving || n.taking != nil {
		return
	}
	for _, topic := range own.Leaving {
		key, is := strings.CutPrefix(topic, contracts.RoleTopicPrefix)
		if _, known := n.dropping[key]; !is || known || key == wanted {
			continue
		}
		n.dropping[key] = !n.claims(key, false)
	}
	if wanted == "" || n.l.Role != "" && n.l.early.Load() || n.claimed == wanted || time.Now().Before(n.again) {
		return
	}
	n.claimed = wanted
	n.claims(wanted, false)
}

func (n *nativeSide) claims(key string, byForce bool) bool {
	role, err := roleAt(key)
	if err == nil {
		err = n.session.Claim(role, byForce)
	}
	if err != nil {
		n.l.Log.Error("a role cannot be claimed", "role", key, "error", err)
	}
	return err == nil
}

func (n *nativeSide) release(key string) {
	if role, err := roleAt(key); err == nil {
		n.session.Release(role)
		n.takeBack(func(g *given) bool { return g.item.Mail == nil && g.item.Role == role })
	}
	n.dropping[key] = true
}

func (n *nativeSide) releases(key string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.release(key)
}

func (n *nativeSide) drop() {
	held := n.heldRoles()
	n.mu.Lock()
	var gone []string
	for key, isReleased := range n.dropping {
		if isReleased && !slices.Contains(held, key) {
			gone = append(gone, contracts.RoleTopicPrefix+key)
			delete(n.dropping, key)
		}
	}
	n.mu.Unlock()
	if len(gone) == 0 {
		return
	}
	if err := n.l.change(func(a *asked) { a.Leaving = without(a.Leaving, gone) }); err != nil {
		n.l.Log.Error("the roles that the session gave back stay on the disk", "error", err)
	}
}

func (n *nativeSide) hear(word nativeclient.Word) {
	key := keyOf(word.Role)
	n.mu.Lock()
	if n.leaving {
		n.mu.Unlock()
		return
	}
	if n.taking != nil && n.taking.role == key {
		select {
		case n.taking.word <- word:
		default:
		}
		n.mu.Unlock()
		return
	}
	if isReleased, is := n.dropping[key]; is {
		if !isReleased && word.Kind == nativeclient.WordHeld {
			n.release(key)
		}
		n.dropping[key] = true
		n.mu.Unlock()
		n.l.again()
		return
	}
	n.mu.Unlock()
	if key != n.l.roleOf(n.l.wants()) {
		return
	}
	switch word.Kind {
	case nativeclient.WordHeld:
		n.isHeld(key)
	case nativeclient.WordNotAllowed:
		n.isRefused(key, "Envoy does not let this session have it ("+word.Reason+")")
	case nativeclient.WordLost:
		n.isLost(key, word.Holder)
	}
}

func (n *nativeSide) isHeld(key string) {
	n.since, n.forced, n.unheld = time.Time{}, "", false
	n.mu.Lock()
	n.claimed, n.again = key, time.Time{}
	n.mu.Unlock()
	own := n.l.wants()
	if own.Session == n.l.session && own.Lost == "" {
		return
	}
	back, done := n.l.withhold(own.Lost)
	defer done()
	if err := n.l.has(key, own.Lost, back, func(*asked) {}); err != nil {
		n.l.Log.Error("that the session has the role is not on the disk", "role", key, "error", err)
	}
}

func (n *nativeSide) isLost(key string, holder *native.RoleLeaseHolder) {
	switch {
	case holder == nil && !n.unheld:
		n.unheld = true
		n.claims(key, false)
		return
	case holder == nil:
		n.isRefused(key, key+" is held by another session")
		return
	case n.forced != holder.Session && slices.Contains(n.l.wants().Conversations, holder.Session):
		n.forced = holder.Session
		n.claims(key, true)
		return
	}
	n.isRefused(key, heldBy(key, holder.Session, holder.LastSeen))
}

func (n *nativeSide) isRefused(key, why string) {
	wait := roleAgain + rand.N(roleAgain)
	n.mu.Lock()
	n.claimed, n.again = "", time.Now().Add(wait)
	n.mu.Unlock()
	time.AfterFunc(wait, n.l.again)
	n.forced, n.unheld = "", false
	if n.since.IsZero() {
		n.since = time.Now()
	}
	n.l.Log.Warn("the session does not have its role", "role", key, "why", why, "again_after", wait)
	own := n.l.wants()
	early := own.Session != n.l.session && time.Since(n.since) < replacedHolds
	if err := n.l.withoutRole(key, own, why, early, nil); err != nil {
		n.l.Log.Error("that the session does not have its role is not on the disk", "role", key, "error", err)
	}
}

func (n *nativeSide) takeRole(ctx context.Context, key string) (roleAnswer, error) {
	answer := roleAnswer{Warnings: []string{}}
	taken := &taking{role: key, word: make(chan nativeclient.Word, 1)}
	n.mu.Lock()
	before := n.claimed
	n.taking, n.claimed = taken, key
	delete(n.dropping, key)
	isSent := !n.leaving && n.claims(key, true)
	n.mu.Unlock()
	var word nativeclient.Word
	if isSent {
		late := time.NewTimer(roleWait)
		defer late.Stop()
		select {
		case word = <-taken.word:
		case <-ctx.Done():
		case <-n.over:
		case <-late.C:
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.taking = nil
	if word.Kind == nativeclient.WordHeld {
		n.again = time.Time{}
		return answer, nil
	}
	switch {
	case key != before:
		n.claimed = before
		n.release(key)
	case word.Kind != "":
		n.claimed = ""
	}
	switch word.Kind {
	case nativeclient.WordLost:
		text := key + " is held by another session"
		if word.Holder != nil {
			text = heldBy(key, word.Holder.Session, word.Holder.LastSeen)
		}
		return answer, &fault{http.StatusConflict, "role_held", text}
	case nativeclient.WordNotAllowed:
		return answer, &fault{http.StatusForbidden, "refused", "Envoy does not let this session have " + key + " (" + word.Reason + ")"}
	}
	return answer, &fault{http.StatusServiceUnavailable, "not_connected", "Envoy does not answer"}
}
