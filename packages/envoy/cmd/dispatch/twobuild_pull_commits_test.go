//go:build twobuild && testhooks

package main

import (
	"strings"
	"testing"
	"time"
)

const replacedCommitsOfThePulls = `
	select coalesce(string_agg(format('#%s left %s at minute %s', number, left(head_sha, 4), minute), E'\n' order by number, minute), '')
	from (select distinct number, head_sha, extract(minute from left_event_at)::int as minute from pull_request_item_heads where repo = $1 and left_at is not null) replaced`

type pullCommitsRoll struct{ *pullsRoll }

func TestTwoBuildsNameTheEarlierCommitsOfAPullRequest(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	forEachEarlierBuild(t, func(t *testing.T, earlier previousBuild) {
		r := pullCommitsRoll{newPullsRoll(t, earlier, time.Hour)}
		commit := func(digit string) string { return strings.Repeat(digit, 40) }
		old := r.serve(r.startPrevious(t, r.env))
		r.deadlocks = rollDeadlocks(t, r.database)

		r.push(t, 7, "opened", commit("1"))
		r.push(t, 7, "synchronize", commit("2"))
		page := lanePage(t)
		step := startLaneMigrate(t, r.executable, r.databaseURL(t), page, nil)
		r.push(t, 7, "synchronize", commit("3"))
		requireLaneMigrate(t, r.database, page, step)
		r.push(t, 7, "synchronize", commit("4"))
		r.require(t, "the older build took each push", "#7 left 1111 at minute 2", "#7 left 2222 at minute 3", "#7 left 3333 at minute 4")

		current := r.serve(r.startCurrent(t, r.env))
		r.push(t, 7, "synchronize", commit("5"))
		r.push(t, 8, "opened", commit("a"))
		r.push(t, 8, "synchronize", commit("b"))
		both := []string{"#7 left 1111 at minute 2", "#7 left 2222 at minute 3", "#7 left 3333 at minute 4", "#7 left 4444 at minute 5"}
		r.require(t, "both builds ran", append(both, "#8 left aaaa at minute 7")...)
		r.push(t, 8, "closed", commit("b"))
		r.push(t, 8, "reopened", commit("b"))
		r.require(t, "#8 was closed and opened again", both...)

		stop(t, old)
		r.push(t, 7, "synchronize", commit("1"))
		r.push(t, 7, "synchronize", commit("6"))
		r.require(t, "the newer build alone took a push back to the first commit and one away from it",
			"#7 left 2222 at minute 3", "#7 left 3333 at minute 4", "#7 left 4444 at minute 5", "#7 left 5555 at minute 10", "#7 left 1111 at minute 11")

		old = r.serve(r.startPrevious(t, r.env))
		stop(t, current)
		r.push(t, 7, "synchronize", commit("7"))
		r.require(t, "the older build alone took a push",
			"#7 left 2222 at minute 3", "#7 left 3333 at minute 4", "#7 left 4444 at minute 5", "#7 left 5555 at minute 10", "#7 left 1111 at minute 11", "#7 left 6666 at minute 12")

		stop(t, old)
		r.requireNoErrors(t)
	})
}

func (r pullCommitsRoll) push(t *testing.T, number int, action, head string) {
	t.Helper()
	r.send(t, pullEvent{number: number, action: action, head: head, title: "The work"})
}

func (r pullCommitsRoll) require(t *testing.T, when string, want ...string) {
	t.Helper()
	var replaced string
	if err := r.database.Pool.QueryRow(t.Context(), replacedCommitsOfThePulls, windowOffRepo).Scan(&replaced); err != nil {
		t.Fatalf("once %s: read the replaced commits: %v", when, err)
	}
	if wanted := strings.Join(want, "\n"); replaced != wanted {
		t.Errorf("once %s, the items say\n%s\nwant\n%s", when, replaced, wanted)
	}
	var apart int
	if err := r.database.Pool.QueryRow(t.Context(), `select count(*) from pull_request_former_heads_apart()`).Scan(&apart); err != nil || apart != 0 {
		t.Errorf("once %s, the two places disagree about %d commits (%v), want none", when, apart, err)
	}
}
