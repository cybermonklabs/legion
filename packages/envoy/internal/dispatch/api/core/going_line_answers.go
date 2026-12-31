package core

import (
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/agentloop"
)

const (
	goingLineKept  = 10 * time.Minute
	goingLinesHeld = 4096
)

// GoingLineAnswers keeps, for ten minutes, the answers of the first line's typed decision that the
// command bar's line route read for a person's words on a page, so that a run of the same words on
// the same page takes them as its own first line and asks that decision no more. It holds the
// newest 4096 readings; its zero value is ready to use.
type GoingLineAnswers struct {
	mu   sync.Mutex
	held map[goingLineKey]goingLineHeld
}

type goingLineKey struct{ login, words, issue, project string }

type goingLineHeld struct {
	found map[string]agentloop.Decision
	at    time.Time
}

func goingLineKeyOf(login, words, issue, project string) goingLineKey {
	return goingLineKey{login: strings.ToLower(strings.TrimSpace(login)), words: strings.TrimSpace(words), issue: issue, project: project}
}

// Keep holds found, read at now, as the first line of the person's words on the page of issue and
// project. An empty found is not kept.
func (g *GoingLineAnswers) Keep(login, words, issue, project string, found map[string]agentloop.Decision, now time.Time) {
	if len(found) == 0 {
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
	g.held[goingLineKeyOf(login, words, issue, project)] = goingLineHeld{found: maps.Clone(found), at: now}
}

// Held is the first line kept for the person's words on the page of issue and project, nil where
// none is kept or it was read longer than ten minutes before now.
func (g *GoingLineAnswers) Held(login, words, issue, project string, now time.Time) map[string]agentloop.Decision {
	g.mu.Lock()
	defer g.mu.Unlock()
	held, kept := g.held[goingLineKeyOf(login, words, issue, project)]
	if !kept || now.Sub(held.at) > goingLineKept {
		return nil
	}
	return maps.Clone(held.found)
}
