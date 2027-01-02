package goingkit

import (
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	goingLineKept     = 10 * time.Minute
	goingLinesHeld    = 4096
	goingLineAtSignIn = "sign-in"
)

// GoingLineAnswers keeps, for ten minutes, the answers of the first line's typed decision that the
// command bar's line route read for a person's words on a page, so that a run of the same words on
// the same page takes them as its own first line and asks that decision no more. A reading is its
// reader's as a run is its asker's (goingrun's visibleRun): the person at their own sign-in, however
// they signed in, takes what they read there, and an agent of theirs, such as a personal token,
// takes only what it read itself. It holds the newest 4096 readings; its zero value is ready to use.
type GoingLineAnswers struct {
	mu   sync.Mutex
	held map[goingLineKey]goingLineHeld
}

type goingLineKey struct {
	login, reader, words string
	page                 going.Page
}

type goingLineHeld struct {
	found map[string]agentloop.Decision
	at    time.Time
}

func goingLineKeyOf(reader model.Actor, words string, page going.Page) (goingLineKey, bool) {
	mark := goingLineAtSignIn
	if !access.AtOwnSignIn(reader) {
		mark = access.WriterMark(reader)
	}
	login := model.CanonicalLogin(reader.ID)
	if reader.Kind != "user" || login == "" || mark == "" {
		return goingLineKey{}, false
	}
	page.Path = strings.TrimSpace(page.Path)
	return goingLineKey{login: login, reader: mark, words: strings.TrimSpace(words), page: page}, true
}

// Keep holds found, read at now by reader, as the first line of the person's words on the page: its
// path, its issue and project, and the block and agent session it shows. An empty found is not kept,
// nor is a reading by an agent that no mark names.
func (g *GoingLineAnswers) Keep(reader model.Actor, words string, page going.Page, found map[string]agentloop.Decision, now time.Time) {
	key, named := goingLineKeyOf(reader, words, page)
	if len(found) == 0 || !named {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.held == nil {
		g.held = map[goingLineKey]goingLineHeld{}
	}
	var oldest goingLineKey
	for key, held := range g.held {
		if now.Sub(held.at) > goingLineKept {
			delete(g.held, key)
			continue
		}
		if oldest == (goingLineKey{}) || held.at.Before(g.held[oldest].at) {
			oldest = key
		}
	}
	if len(g.held) >= goingLinesHeld {
		delete(g.held, oldest)
	}
	g.held[key] = goingLineHeld{found: maps.Clone(found), at: now}
}

// Held is the first line that reader kept for the person's words on the same page, as Keep names
// it, nil where none is kept or it was read longer than ten minutes before now.
func (g *GoingLineAnswers) Held(reader model.Actor, words string, page going.Page, now time.Time) map[string]agentloop.Decision {
	key, named := goingLineKeyOf(reader, words, page)
	if !named {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	held, kept := g.held[key]
	if !kept || now.Sub(held.at) > goingLineKept {
		return nil
	}
	return maps.Clone(held.found)
}
