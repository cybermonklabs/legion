//go:build twobuild && testhooks

package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const readingsOfThePulls = `
	select coalesce(string_agg(format('#%s at %s names %s, which claims it: %s', i.number, i.commit_reading_head, l.keys, l.keys <@ i.item_claim_issue_keys), E'\n' order by i.number), '')
	from pull_request_items i cross join lateral pull_request_item_reading_list(i.commit_reading_head, i.commit_reading_trailer_keys, i.own_inputs, 'CommitTrailerKeys') l(keys)
	where i.repo = $1`

type pullKeysRoll struct {
	*pullsRoll
	names map[int]string
}

func TestTwoBuildsKeepTheKeysOfTheCommits(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	forEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		r := pullKeysRoll{newPullsRoll(t, earlier, time.Second), map[int]string{}}
		old := r.serve(r.startPrevious(t, r.env))
		old.createProject(t, "ACME", "Acme")
		if _, err := r.database.Pool.Exec(t.Context(), `with held as (update projects set default_repo = $1 where key = 'ACME')
			insert into project_repository_ids (project, repo, repository_id) values ('ACME', $1, 1)`, windowOffRepo); err != nil {
			t.Fatalf("record the repository of the project, without which no refresh reads a list of commits: %v", err)
		}
		for range 9 {
			old.createIssueIn(t, "ACME", "The work", "The work.")
		}
		r.deadlocks = rollDeadlocks(t, r.database)

		r.read(t, 7, "opened", "ACME-1")
		r.read(t, 8, "opened", "ACME-2")
		page := lanePage(t)
		step := startLaneMigrate(t, r.executable, r.databaseURL(t), page, nil)
		r.read(t, 7, "synchronize", "ACME-3")
		requireLaneMigrate(t, r.database, page, step)
		r.require(t, "the older build served the migrations")
		r.read(t, 8, "synchronize", "ACME-4")
		r.require(t, "the older build wrote after the migrations")

		current := r.serve(r.startCurrent(t, r.env))
		r.read(t, 7, "synchronize", "ACME-5")
		r.read(t, 8, "synchronize", "ACME-6")
		r.require(t, "both builds ran")

		stop(t, old)
		r.read(t, 7, "synchronize", "ACME-7")
		r.require(t, "the newer build ran alone")

		old = r.serve(r.startPrevious(t, r.env))
		stop(t, current)
		listed := r.listed.Load()
		r.send(t, pullEvent{number: 7, action: "edited", head: r.heads[7], title: "The same work"})
		if asked := r.listed.Load() - listed; asked != 0 {
			t.Errorf("the older build asked for the commits of #7 %d times, want none beside the keys that the newer build stored", asked)
		}
		r.read(t, 8, "synchronize", "ACME-8")
		r.require(t, "the older build ran alone")

		current = r.serve(r.startCurrent(t, r.env))
		stop(t, old)
		r.read(t, 7, "synchronize", "ACME-9")
		r.require(t, "the newer build came back")

		stop(t, current)
		r.requireNoErrors(t)
	})
}

func (r pullKeysRoll) read(t *testing.T, number int, action, issue string) {
	t.Helper()
	head := fmt.Sprintf("%040x", r.sent+1)
	r.send(t, pullEvent{number: number, action: action, head: head, title: "The work", message: "the work\n\nDispatch: " + issue})
	r.names[number] = issue
	if _, err := r.database.Pool.Exec(t.Context(), `update pull_request_heads set checked_at = null where repo = $1 and number = $2`, windowOffRepo, number); err != nil {
		t.Fatalf("owe the read of #%d: %v", number, err)
	}
	testwait.Until(t, fmt.Sprintf("the keys of #%d at %s", number, head), func() (string, bool) {
		var stored string
		err := r.database.Pool.QueryRow(t.Context(), `select coalesce(commit_keys_head, '') || case when checked_at is null then ' unread' else '' end
			from pull_request_heads where repo = $1 and number = $2`, windowOffRepo, number).Scan(&stored)
		return fmt.Sprintf("%s, %v", stored, err), err == nil && stored == head
	})
}

func (r pullKeysRoll) require(t *testing.T, when string) {
	t.Helper()
	if err := r.database.SettleItemClaimMarks(t.Context(), ""); err != nil {
		t.Fatalf("once %s: settle the marks: %v", when, err)
	}
	var want []string
	for _, number := range []int{7, 8} {
		want = append(want, fmt.Sprintf("#%d at %s names {%s}, which claims it: t", number, r.heads[number], r.names[number]))
	}
	var stored string
	if err := r.database.Pool.QueryRow(t.Context(), readingsOfThePulls, windowOffRepo).Scan(&stored); err != nil {
		t.Fatalf("once %s: read the readings: %v", when, err)
	}
	if wanted := strings.Join(want, "\n"); stored != wanted {
		t.Errorf("once %s, the items say\n%s\nwant\n%s", when, stored, wanted)
	}
	var apart int
	if err := r.database.Pool.QueryRow(t.Context(), `select count(*) from pull_request_commit_readings_apart()`).Scan(&apart); err != nil || apart != 0 {
		t.Errorf("once %s, the two places say different readings of %d pull requests (%v), want none", when, apart, err)
	}
}
