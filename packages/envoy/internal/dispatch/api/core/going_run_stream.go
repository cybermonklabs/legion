package core

import (
	"encoding/json"

	"fmt"

	"strings"
	"sync"
)

const (
	goingReadersPerRun    = 4
	goingReadersPerPerson = 20
)

type GoingRunEventSignal struct {
	mu   sync.Mutex
	Runs map[string]*GoingRunWaiters `json:"-" dispatch:"private"`
}

type GoingRunWaiters struct {
	woken   chan struct{}
	waiting int
}

func (g *GoingRunEventSignal) Notify(run string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if waiters := g.Runs[run]; waiters != nil {
		close(waiters.woken)
		delete(g.Runs, run)
	}
}

func (g *GoingRunEventSignal) NotifyRunChanged(run string) {
	g.Notify(run)
	g.Notify("")
}

func (g *GoingRunEventSignal) Wake() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, waiters := range g.Runs {
		close(waiters.woken)
	}
	clear(g.Runs)
}

func (g *GoingRunEventSignal) Wait(run string) (<-chan struct{}, func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	waiters := g.Runs[run]
	if waiters == nil {
		waiters = &GoingRunWaiters{woken: make(chan struct{})}
		g.Runs[run] = waiters
	}
	waiters.waiting++
	return waiters.woken, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		waiters.waiting--
		if waiters.waiting == 0 && g.Runs[run] == waiters {
			delete(g.Runs, run)
		}
	}
}

type goingRunReaders struct {
	mu       sync.Mutex
	byRun    map[string]int
	byPerson map[string]int
}

func (g *goingRunReaders) Admit(run, login string) (func(), string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.byRun == nil {
		g.byRun, g.byPerson = map[string]int{}, map[string]int{}
	}
	switch {
	case g.byRun[run] >= goingReadersPerRun:
		return nil, fmt.Sprintf("this run already has %d streams open; close one before opening another", goingReadersPerRun)
	case g.byPerson[login] >= goingReadersPerPerson:
		return nil, fmt.Sprintf("you already have %d streams open for your runs; close one before opening another", goingReadersPerPerson)
	}
	g.byRun[run]++
	g.byPerson[login]++
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.byRun[run]--; g.byRun[run] == 0 {
			delete(g.byRun, run)
		}
		if g.byPerson[login]--; g.byPerson[login] == 0 {
			delete(g.byPerson, login)
		}
	}, ""
}

func GoingFrameWords(data []byte) (GoingSaid, error) {
	var held any
	if err := json.Unmarshal(data, &held); err != nil {
		return GoingSaid{}, err
	}
	var said GoingSaid
	var words []string
	var read func(string, any)
	read = func(field string, value any) {
		switch value := value.(type) {
		case string:
			words = append(words, value)
			if field != "" && !goingProseFields[field] && goingProjectWhole(value) {
				said.Projects = append(said.Projects, value)
			}
		case []any:
			for _, one := range value {
				read(field, one)
			}
		case map[string]any:
			for name, one := range value {
				if name != "text" {
					words = append(words, name)
				}
				read(name, one)
			}
		}
	}
	read("", held)
	said.Words = strings.Join(words, "\n")
	return said, nil
}
