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
	name                         string
	creators, commenters, others int
	step, reads                  bool
}

// TestZZTesterThreeWindowsInARow: long reads make the drops of 20270101051002, 20270101051003 and 20270101051004 each wait
// nearly their whole second, one right after the other, beside an earlier build that serves writers. The other cases take
// away the step, the long reads or most of the writers, and so show what each of them adds to the longest request.
func TestZZTesterThreeWindowsInARow(t *testing.T) {
	forEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		for _, c := range []ztWaits{
			{name: "many writers, no step", creators: 12, commenters: 8, others: 4},
			{name: "many writers, a step, no long read", creators: 12, commenters: 8, others: 4, step: true},
			{name: "one writer of each kind, three waits", creators: 1, commenters: 1, others: 1, step: true, reads: true},
			{name: "three writers of each kind, three waits", creators: 3, commenters: 3, others: 2, step: true, reads: true},
		} {
			t.Run(c.name, func(t *testing.T) { ztThreeWaits(t, earlier, c) })
		}
	})
}

func ztThreeWaits(t *testing.T, earlier previousBuild, c ztWaits) {
	const nearly = 900 * time.Millisecond
	b := unmigratedPair(t, earlier)
	old := b.startPrevious(t, nil)
	project := uniqueProjectKey(t, "ZW")
	old.createProject(t, project, "Windows")
	issue := createLegionIssue(t, old, project, "Windows")
	_, document := createDocument(t, old, project, "Edited", "# Edited\n\nEdit 0.\n")
	ztSeed(t, b, project, document)
	ztOthers(t, b)

	var mu sync.Mutex
	var keys, slow []string
	start := time.Now()
	comments := 0
	load := &ztLoad{longest: map[string]time.Duration{}, count: map[string]int{}, stop: make(chan struct{})}
	for n := range c.creators {
		load.each("create issue", func(i int) error {
			began := time.Now()
			key, _, err := old.tryCreateIssueIn(project, fmt.Sprintf("Window %d %d", n, i), "A spec.\n")
			if err == nil {
				mu.Lock()
				keys = append(keys, key)
				if took := time.Since(began); took > 1500*time.Millisecond {
					slow = append(slow, fmt.Sprintf("began %s took %s", began.Sub(start).Round(time.Millisecond), took.Round(time.Millisecond)))
				}
				mu.Unlock()
			}
			return err
		})
	}
	for n := range c.commenters {
		load.each("comment", func(i int) error {
			_, err := old.tryCall(http.MethodPost, "/api/v1/issues/"+issue+"/comments", fmt.Sprintf(`{"body":"Window comment %d %d."}`, n, i), http.StatusCreated)
			if err == nil {
				mu.Lock()
				comments++
				mu.Unlock()
			}
			return err
		})
	}
	for range c.others {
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

	if !c.reads {
		if c.step {
			finishLaneMigrate(t, startLaneMigrate(t, b.executable, b.databaseURL(t), lanePage(t), nil), 0)
		}
		time.Sleep(4 * time.Second)
		load.finish(t, c.name)
		t.Logf("slow creates: %v", slow)
		stop(t, old)
		return
	}
	releaseArtifacts, releaseProjects := ztHold(t, b, "artifacts"), ztHold(t, b, "projects")
	step := startLaneMigrate(t, b.executable, b.databaseURL(t), lanePage(t), nil)
	ztTries(t, b, "artifacts", 1)
	first := time.Now()
	time.Sleep(nearly)
	releaseArtifacts()
	ztTries(t, b, "projects", 1)
	second := time.Now()
	queued, err := pgx.Connect(testwait.Context(t), b.databaseURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = queued.Close(testwait.Context(t)) })
	read := make(chan error, 1)
	go func() {
		_, err := queued.Exec(testwait.Context(t), fmt.Sprintf(`begin; select count(*) from projects; select pg_sleep(%f); commit`, nearly.Seconds()))
		read <- err
	}()
	time.Sleep(nearly)
	releaseProjects()
	testwait.Eventually(t, "20270101051004 to wait for projects", func() bool {
		return ztOne[bool](t, b, `select exists (select from schema_migrations where version = 20270101051003)`) && ztOne[bool](t, b, ztWaiting, "projects")
	})
	third := time.Now()
	if err := testwait.Receive(t, "the queued read", read); err != nil {
		t.Fatal(err)
	}
	finishLaneMigrate(t, step, 0)
	t.Logf("waits began at %s, then %s and %s after it; the step ended %s after it", first.Sub(start), second.Sub(first), third.Sub(first), time.Since(first))
	if gap := third.Sub(second); gap > 2*nearly {
		t.Errorf("the third wait began %s after the second: the windows did not follow each other", gap)
	}
	time.Sleep(time.Second)
	load.finish(t, c.name)
	t.Logf("slow creates: %v", slow)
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
