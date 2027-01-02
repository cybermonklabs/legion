//go:build twobuild && testhooks

package main

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

type ztWaits struct {
	name   string
	step   bool
	before bool
	after  time.Duration
}

const ztPeriod = 3 * time.Second

// TestZZTesterThreeWindowsInARow: long reads make both drops that wait for projects each wait nearly their whole 500 ms,
// one right after the other, beside an earlier build. That build serves the busiest load of production
// in one project: eight creates at once every three seconds, and one writer of each other kind. The cases differ in when a
// burst begins, and the first one has no migrate step.
func TestZZTesterThreeWindowsInARow(t *testing.T) {
	ztEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		for _, c := range []ztWaits{
			{name: "no step"},
			{name: "a burst as the step starts", step: true, before: true},
			{name: "a burst as the first wait begins", step: true},
			{name: "a burst 500 ms into the waits", step: true, after: 500 * time.Millisecond},
			{name: "a burst 1 s into the waits", step: true, after: time.Second},
		} {
			t.Run(c.name, func(t *testing.T) { ztThreeWaits(t, earlier, c) })
		}
	})
	t.Run("fails on purpose so that Bazel prints the times", func(t *testing.T) { t.Error("not a finding") })
}

func ztThreeWaits(t *testing.T, earlier previousBuild, c ztWaits) {
	const nearly = 400 * time.Millisecond
	b := ztPair(t, earlier)
	old := b.startPrevious(t, nil)
	project := uniqueProjectKey(t, "ZW")
	old.createProject(t, project, "Windows")
	issue := createLegionIssue(t, old, project, "Windows")
	_, document := createDocument(t, old, project, "Edited", "# Edited\n\nEdit 0.\n")
	ztSeed(t, b, project, document)
	ztOthers(t, b)

	var mu sync.Mutex
	var keys, bursts []string
	start := time.Now()
	comments := 0
	load := &ztLoad{longest: map[string]time.Duration{}, count: map[string]int{}, stop: make(chan struct{})}
	burst := func(n int) {
		began := time.Now()
		load.running.Go(func() {
			var burst sync.WaitGroup
			var longest time.Duration
			for i := range 8 {
				burst.Go(func() {
					key, _, err := old.tryCreateIssueIn(project, fmt.Sprintf("Window %d %d", n, i), "A spec.\n")
					took := time.Since(began)
					mu.Lock()
					defer mu.Unlock()
					longest = max(longest, took)
					load.mu.Lock()
					defer load.mu.Unlock()
					load.count["create issue"]++
					load.longest["create issue"] = max(load.longest["create issue"], took)
					if err != nil {
						load.failed = append(load.failed, fmt.Sprintf("create issue %d %d after %s: %v", n, i, took, err))
						return
					}
					keys = append(keys, key)
				})
			}
			burst.Wait()
			mu.Lock()
			defer mu.Unlock()
			bursts = append(bursts, fmt.Sprintf("burst %d at %s: longest %s", n, began.Sub(start).Round(time.Millisecond), longest.Round(time.Millisecond)))
		})
	}
	{
		load.each("comment", func(i int) error {
			_, err := old.tryCall(http.MethodPost, "/api/v1/issues/"+issue+"/comments", fmt.Sprintf(`{"body":"Window comment %d."}`, i), http.StatusCreated)
			if err == nil {
				mu.Lock()
				comments++
				mu.Unlock()
			}
			return err
		})
	}
	{
		load.each("read projects", func(int) error {
			_, err := old.tryCall(http.MethodGet, "/api/v1/projects", "", http.StatusOK)
			return err
		})
		load.each("read issue", func(int) error {
			_, err := old.tryCall(http.MethodGet, "/api/v1/issues/"+issue, "", http.StatusOK)
			return err
		})
	}
	load.each("project default repository", func(i int) error {
		_, err := old.tryCall(http.MethodPatch, "/api/v2/projects/"+project, fmt.Sprintf(`{"default_repository":"acme/window-%d"}`, i%7), http.StatusOK)
		return err
	})
	edits := 0
	load.each("edit", func(i int) error {
		token, err := ztToken(old, document)
		if err != nil {
			return err
		}
		answer, err := ztEdit(old, document, token, fmt.Sprintf("Edit %d.", i), fmt.Sprintf("Edit %d.", i+1))
		if err == nil && answer.status != http.StatusOK {
			err = fmt.Errorf("%s", answer)
		}
		if err == nil {
			edits = i + 1
		}
		return err
	})
	time.Sleep(time.Second)
	burst(0)
	time.Sleep(ztPeriod)
	burst(1)
	if !c.step {
		for n := range 4 {
			time.Sleep(ztPeriod)
			burst(2 + n)
		}
		time.Sleep(ztPeriod)
		load.finish(t, c.name)
		t.Logf("%v", bursts)
		stop(t, old)
		return
	}
	releaseProjects := ztHold(t, b, "projects")
	queued, err := pgx.Connect(testwait.Context(t), b.databaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = queued.Close(testwait.Context(t)) })
	time.Sleep(ztPeriod - 500*time.Millisecond)
	later := func(from time.Time, after time.Duration) {
		load.running.Go(func() {
			for n := range 3 {
				time.Sleep(time.Until(from.Add(after + time.Duration(n)*ztPeriod)))
				burst(2 + n)
			}
		})
	}
	if c.before {
		later(time.Now(), 0)
	}
	step := startLaneMigrate(t, b.executable, b.databaseURL(t), lanePage(t), nil)
	ztTries(t, b, "projects", 1)
	first := time.Now()
	if !c.before {
		later(first, c.after)
	}
	read := make(chan error, 1)
	go func() {
		_, err := queued.Exec(testwait.Context(t), fmt.Sprintf(`begin; select count(*) from projects; select pg_sleep(%f); commit`, nearly.Seconds()))
		read <- err
	}()
	time.Sleep(nearly)
	releaseProjects()
	waited := false
	testwait.Eventually(t, "20270101142004 to wait for projects or to be applied", func() bool {
		waited = ztOne[bool](t, b, `select exists (select from schema_migrations where version = 20270101142003)`) && ztOne[bool](t, b, ztWaiting, "projects")
		return waited || ztOne[bool](t, b, `select exists (select from schema_migrations where version = 20270101142004)`)
	})
	second := time.Now()
	if err := testwait.Receive(t, "the queued read", read); err != nil {
		t.Fatal(err)
	}
	finishLaneMigrate(t, step, 0)
	t.Logf("waits began at %s, then %s after it; the step ended %s after it", first.Sub(start), second.Sub(first), time.Since(first))
	if !waited {
		t.Logf("NO SECOND WAIT SEEN: the first one ran into its 500 ms and was tried again behind the queued read, or the second one ended between two looks")
	} else if gap := second.Sub(first); gap > 2*nearly {
		t.Errorf("the second wait began %s after the first: the windows did not follow each other", gap)
	}
	time.Sleep(2*ztPeriod + time.Second)
	load.finish(t, c.name)
	t.Logf("%v", bursts)
	if stand := ztStanding(t, b); stand != 0 {
		t.Errorf("%d tables stand", stand)
	}
	ztCleanLog(t, "earlier build over three windows", old)

	current := b.startCurrent(t, nil)
	stop(t, old, current)
	finishLaneMigrate(t, startLaneMigrate(t, b.build.executable(), b.databaseURL(t), b.build.path("web"), nil), 0)
	again := b.startPrevious(t, nil)
	for _, key := range keys {
		again.call(t, http.MethodGet, "/api/v1/issues/"+key, "", http.StatusOK)
	}
	if stored := ztOne[int](t, b, `select count(*) from comments where body like 'Window comment %'`); stored != comments {
		t.Errorf("%d comments stored, want the %d that were answered 201", stored, comments)
	}
	want := fmt.Sprintf("Edit %d.", edits)
	testwait.Eventually(t, "the last edit", func() bool {
		text, err := again.tryDocumentText(testwait.Context(t), document)
		return err == nil && strings.Contains(text, want)
	})
	t.Logf("alone again, the earlier build reads %d issues and the document at %s; %d comments stand", len(keys), want, comments)
	stop(t, again)
	ztCleanLog(t, "earlier build alone again", again)
}
