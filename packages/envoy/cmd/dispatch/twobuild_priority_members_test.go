//go:build twobuild

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const issuesMadeAtOnce = 34

func TestTwoBuildsKeepThePriorityMembersEqualToTheWalk(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)

	project := uniqueProjectKey(t, "MEMB")
	previous.createProject(t, project, "Two builds' priority members")
	first, second := strings.ToLower(project)+"-first", strings.ToLower(project)+"-second"
	for _, id := range []string{first, second} {
		previous.call(t, http.MethodPost, "/api/v1/priorities", jsonBody(t, map[string]string{"id": id, "title": "Priority " + id}), http.StatusCreated)
	}
	write := func(w sourceWrite) []byte {
		t.Helper()
		answer, err := w.send(previous)
		if err != nil {
			t.Fatalf("through the %s: %v", builds.previousName(), err)
		}
		return answer
	}
	issue := func(title, parent string) string {
		t.Helper()
		return issueKeyOf(t, write(newIssue(project, title, parent)))
	}
	a := issue("The root", "")
	b := issue("The root's child", a)
	c := issue("The root's grandchild", b)
	d := issue("The root that moves", "")
	e := issue("The child of the root that moves", d)
	q := issue("Work in flight under no priority", "")
	for _, key := range []string{b, q} {
		write(sourceWrite{what: "move " + key + " in flight", method: http.MethodPatch, path: "/api/v1/issues/" + key,
			body: map[string]string{"status": "in_progress"}, status: http.StatusOK})
	}

	targets := []string{"", "project=" + project, "summary=true"}
	priorities := []string{first, second}
	check := func(after string, want ...string) {
		t.Helper()
		requirePriorityMembersEqualTheWalk(t, builds, after)
		requirePriorityMemberRows(t, builds, after, priorities, want...)
		requirePrioritiesAsThePreviousBuilds(t, builds, previous, current, after, targets)
	}

	requirePrioritiesReadTheStoredRow(t, builds, current, []string{"", "summary=true"}, "the pair ("+first+", "+q+"), which no source holds,",
		`insert into priority_members (priority_id, issue_key, own, inherited, project_key, status, closed_at, claimed,
			last_seq, last_event_at, last_event_at_seq, rank, created_at)
		select $1::text, i.key, true, false, i.project_key, i.status, i.closed_at, i.claimed_by is not null,
			i.last_seq, i.last_event_at, i.last_event_at_seq, i.rank, i.created_at
		from issues i where i.key = $2`,
		`delete from priority_members where priority_id = $1 and issue_key = $2`, first, q)

	check("the previous build's creates")
	write(stateAdvances(a, first))
	check("the previous build asserts "+first+" on "+a,
		member(first, a, true, false), member(first, b, false, true), member(first, c, false, true))
	n := issue("A child made under the grandchild", c)
	check("the previous build makes "+n+" under "+c,
		member(first, a, true, false), member(first, b, false, true), member(first, c, false, true), member(first, n, false, true))
	write(moveUnder(d, c))
	check("the previous build moves "+d+" down under "+c,
		member(first, a, true, false), member(first, b, false, true), member(first, c, false, true), member(first, n, false, true),
		member(first, d, false, true), member(first, e, false, true))
	write(stateAdvances(b, first))
	check("the previous build asserts "+first+" on "+b+" below "+a+"'s",
		member(first, a, true, false), member(first, b, true, true), member(first, c, false, true), member(first, n, false, true),
		member(first, d, false, true), member(first, e, false, true))
	write(stateAdvances(e, second))
	check("the previous build asserts "+second+" on "+e,
		member(first, a, true, false), member(first, b, true, true), member(first, c, false, true), member(first, n, false, true),
		member(first, d, false, true), member(first, e, false, true), member(second, e, true, false))
	write(moveUnder(d, ""))
	check("the previous build moves "+d+" up to the root",
		member(first, a, true, false), member(first, b, true, true), member(first, c, false, true), member(first, n, false, true),
		member(second, e, true, false))
	write(stateAdvances(a))
	check("the previous build retracts "+first+" on "+a,
		member(first, b, true, false), member(first, c, false, true), member(first, n, false, true), member(second, e, true, false))
	write(stateAdvances(b))
	check("the previous build retracts "+first+" on "+b, member(second, e, true, false))
	write(stateAdvances(a, first))
	held := []string{member(first, a, true, false), member(first, b, false, true), member(first, c, false, true), member(first, n, false, true),
		member(second, e, true, false)}
	check("the previous build asserts "+first+" on "+a+" again", held...)

	requirePrioritiesReadTheStoredRow(t, builds, current, []string{""}, "the status icebox, which "+b+" does not hold,",
		`update priority_members set status = 'icebox' where priority_id = $1 and issue_key = $2`,
		`update priority_members m set status = i.status from issues i
		where m.priority_id = $1 and m.issue_key = $2 and i.key = m.issue_key`, first, b)
	check("the test wrote b's own status back on its row", held...)

	for _, w := range []sourceWrite{
		moveStatus(c, "in_progress"),
		moveStatus(c, "done"),
		moveStatus(c, "todo"),
		{what: "claim " + c, method: http.MethodPost, path: "/api/v1/issues/" + c + "/claim", body: map[string]any{}, status: http.StatusOK},
		{what: "release " + c, method: http.MethodDelete, path: "/api/v1/issues/" + c + "/claim", body: map[string]any{}, status: http.StatusOK},
	} {
		write(w)
		check("the previous build's "+w.what, held...)
	}

	appendToN := sourceWrite{what: "append to " + n, method: http.MethodPatch, path: "/api/v1/issues/" + n,
		body: map[string]string{"title": "A child made under the grandchild, retitled"}, status: http.StatusOK}
	write(appendToN)
	check("the previous build's "+appendToN.what, held...)
	requireTheNewestEventIsTheAppended(t, builds, previous, current, first, n)

	makeIssuesAtOnce(t, builds, previous, project, [2]string{c, e})
	madeMany := fmt.Sprintf("the previous build makes %d issues at once under %s and %s", issuesMadeAtOnce, c, e)
	requirePriorityMembersEqualTheWalk(t, builds, madeMany)
	requirePrioritiesAsThePreviousBuilds(t, builds, previous, current, madeMany, targets)
}

type sourceWrite struct {
	what         string
	method, path string
	body         any
	status       int
}

func (w sourceWrite) send(p *dispatchProcess) ([]byte, error) {
	body, err := json.Marshal(w.body)
	if err != nil {
		return nil, fmt.Errorf("%s: encode the body: %w", w.what, err)
	}
	answer, err := p.trySend(w.method, w.path, string(body), asUser(dispatchTestLogin))
	if err != nil {
		return nil, fmt.Errorf("%s: %s %s: %w", w.what, w.method, w.path, err)
	}
	if answer.status != w.status {
		return nil, fmt.Errorf("%s: %s %s: status %d, want %d: %s", w.what, w.method, w.path, answer.status, w.status, answer.body)
	}
	return answer.body, nil
}

func newIssue(project, title, parent string) sourceWrite {
	body := map[string]any{"project": project, "title": title, "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	return sourceWrite{what: "make " + title, method: http.MethodPost, path: "/api/v1/issues", body: body, status: http.StatusCreated}
}

func stateAdvances(issue string, priorities ...string) sourceWrite {
	return sourceWrite{what: fmt.Sprintf("state %s's own advances as %q", issue, priorities), method: http.MethodPatch,
		path: "/api/v1/issues/" + issue, body: map[string][]string{"advances": append([]string{}, priorities...)}, status: http.StatusOK}
}

func moveUnder(issue, parent string) sourceWrite {
	var to any
	if parent != "" {
		to = parent
	}
	return sourceWrite{what: fmt.Sprintf("move %s under %q", issue, parent), method: http.MethodPatch,
		path: "/api/v1/issues/" + issue, body: map[string]any{"parent": to}, status: http.StatusOK}
}

func issueKeyOf(t *testing.T, created []byte) string {
	t.Helper()
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" {
		t.Fatalf("read the key of a created issue: %v: %s", err, created)
	}
	return issue.Key
}

func member(priority, issue string, own, inherited bool) string {
	return fmt.Sprintf("%s %s own=%t inherited=%t", priority, issue, own, inherited)
}

func moveStatus(issue, status string) sourceWrite {
	return sourceWrite{what: fmt.Sprintf("move %s to %s", issue, status), method: http.MethodPatch,
		path: "/api/v1/issues/" + issue, body: map[string]string{"status": status}, status: http.StatusOK}
}

type censusReport interface {
	Equal() bool
	Write(io.Writer)
}

func requireCensusEqualTheWalk[P censusReport](table string, census func(context.Context, *store.Store) (P, error)) func(*testing.T, *twoBuilds, string) {
	return func(t *testing.T, builds *twoBuilds, after string) {
		t.Helper()
		report, err := census(context.Background(), builds.database)
		if err != nil {
			t.Fatalf("take the census of %s after %s: %v", table, after, err)
		}
		var lines strings.Builder
		report.Write(&lines)
		if !report.Equal() {
			t.Fatalf("after %s, %s is not the walk over its sources:\n%s", after, table, lines.String())
		}
		t.Logf("after %s:\n%s", after, lines.String())
	}
}

var (
	requirePriorityMembersEqualTheWalk = requireCensusEqualTheWalk("priority_members", graphcensus.CensusPriorityMembers)
	requireIssueResolvedEqualTheWalk   = requireCensusEqualTheWalk("issue_resolved", graphcensus.CensusIssueResolved)
)

func makeIssuesAtOnce(t *testing.T, builds *twoBuilds, previous *dispatchProcess, project string, parents [2]string) {
	t.Helper()
	const makers = 8
	made := make(chan error, makers)
	for maker := range makers {
		go func() {
			for i := maker; i < issuesMadeAtOnce; i += makers {
				if _, err := newIssue(project, fmt.Sprintf("Made at once %d", i), parents[i%2]).send(previous); err != nil {
					made <- err
					return
				}
			}
			made <- nil
		}()
	}
	for range makers {
		if err := testwait.Receive(t, "the previous build's creates of issues at once", made); err != nil {
			t.Fatalf("through the %s: %v", builds.previousName(), err)
		}
	}
}

func requirePriorityMemberRows(t *testing.T, builds *twoBuilds, after string, priorities []string, want ...string) {
	t.Helper()
	rows, err := builds.database.Pool.Query(context.Background(),
		`select priority_id, issue_key, own, inherited from priority_members where priority_id = any($1::text[])`, priorities)
	if err != nil {
		t.Fatalf("read priority_members after %s: %v", after, err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var priority, issue string
		var own, inherited bool
		err := row.Scan(&priority, &issue, &own, &inherited)
		return member(priority, issue, own, inherited), err
	})
	if err != nil {
		t.Fatalf("read priority_members after %s: %v", after, err)
	}
	slices.Sort(held)
	want = slices.Clone(want)
	slices.Sort(want)
	if !slices.Equal(held, want) {
		t.Fatalf("after %s, priority_members holds %q, want %q", after, held, want)
	}
}

func requirePrioritiesAsThePreviousBuilds(t *testing.T, builds *twoBuilds, previous, current *dispatchProcess, after string, targets []string) {
	t.Helper()
	for _, target := range targets {
		path := "/api/v1/priorities?" + target
		type reading struct{ theirs, ours []byte }
		read := testwait.Until(t, "two equal reads of "+path+" by the "+builds.previousName()+" around one by the "+builds.currentName()+", after "+after,
			func() (reading, bool) {
				read := reading{theirs: getJSON(t, previous, path, nil), ours: getJSON(t, current, path, nil)}
				return read, bytes.Equal(read.theirs, getJSON(t, previous, path, nil))
			})
		theirs, err := decodeVersionJSON(read.theirs)
		if err != nil {
			t.Fatalf("after %s, decode the %s's GET %s: %v: %.300s", after, builds.previousName(), path, err, read.theirs)
		}
		ours, err := decodeVersionJSON(read.ours)
		if err != nil {
			t.Fatalf("after %s, decode the %s's GET %s: %v: %.300s", after, builds.currentName(), path, err, read.ours)
		}
		if difference, _ := versionJSONDifference(theirs, ours, acrossBuilds); difference != "" {
			t.Errorf("after %s, GET %s of the %s is not the %s's answer, which the comparison calls the manifest: %s",
				after, path, builds.currentName(), builds.previousName(), difference)
		}
	}
}

// requirePrioritiesReadTheStoredRow shows that the read answers from priority_members: a read that
// walked the sources would pass every other comparison of the test.
func requirePrioritiesReadTheStoredRow(t *testing.T, builds *twoBuilds, current *dispatchProcess, targets []string, planted, plant, restore string, args ...any) {
	t.Helper()
	change := func(statement string) {
		t.Helper()
		if _, err := builds.database.Pool.Exec(context.Background(), statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, target := range targets {
		path := "/api/v1/priorities?" + target
		type reading struct{ without, with []byte }
		read := testwait.Until(t, "two equal reads of "+path+" around one while priority_members holds "+planted, func() (reading, bool) {
			read := reading{without: getJSON(t, current, path, nil)}
			change(plant)
			read.with = getJSON(t, current, path, nil)
			change(restore)
			return read, bytes.Equal(read.without, getJSON(t, current, path, nil))
		})
		if bytes.Equal(read.with, read.without) {
			t.Fatalf("GET %s of the %s answers the same while priority_members holds %s as without it, so the read of the stored row is not shown:\n%.800s",
				path, builds.currentName(), planted, read.with)
		}
	}
}

type newestMemberEvent struct {
	issue string
	seq   int64
	at    time.Time
}

func (e newestMemberEvent) same(other newestMemberEvent) bool {
	return e.issue == other.issue && e.seq == other.seq && e.at.Equal(other.at)
}

func requireTheNewestEventIsTheAppended(t *testing.T, builds *twoBuilds, previous, current *dispatchProcess, priority, appended string) {
	t.Helper()
	ctx := context.Background()
	readEvents := func() newestMemberEvent {
		var newest newestMemberEvent
		if err := builds.database.Pool.QueryRow(ctx, `
			select i.key, e.seq, e.created_at
			from priority_members m
			join issues i on i.key = m.issue_key
			join events e on e.issue_key = i.key and e.seq = i.last_seq
			where m.priority_id = $1
			order by e.created_at desc, i.key collate "C"
			limit 1`, priority).Scan(&newest.issue, &newest.seq, &newest.at); err != nil {
			t.Fatalf("read the newest event under %s from the events: %v", priority, err)
		}
		return newest
	}
	type answered struct {
		at    time.Time
		found bool
	}
	answer := func(p *dispatchProcess) answered {
		var read struct {
			Priorities []struct {
				ID   string `json:"id"`
				Work struct {
					NewestEventAt *time.Time `json:"newest_event_at"`
				} `json:"work"`
			} `json:"priorities"`
		}
		getJSON(t, p, "/api/v1/priorities", &read)
		for _, row := range read.Priorities {
			if row.ID == priority && row.Work.NewestEventAt != nil {
				return answered{at: *row.Work.NewestEventAt, found: true}
			}
		}
		return answered{}
	}
	type reading struct {
		events            newestMemberEvent
		previous, current answered
	}
	got := testwait.Until(t, "two equal reads of the newest event under "+priority+" around one read of each process",
		func() (reading, bool) {
			before := readEvents()
			r := reading{previous: answer(previous), current: answer(current)}
			r.events = readEvents()
			return r, r.events.same(before)
		})
	if got.events.issue != appended {
		t.Fatalf("after the %s's append to %s, the newest event under %s is %s's event %d at %s, want %s's: the case reads no append of the previous build",
			builds.previousName(), appended, priority, got.events.issue, got.events.seq, got.events.at.UTC().Format(time.RFC3339Nano), appended)
	}
	for _, read := range []struct {
		what string
		answered
	}{
		{"this build's read", got.current},
		{"the previous build's read", got.previous},
	} {
		if !read.found || !read.at.Equal(got.events.at) {
			t.Fatalf("after the %s's append to %s, %s answers %s's newest_event_at %s (found %t), want %s, the created_at of %s's event %d",
				builds.previousName(), appended, read.what, priority, read.at.UTC().Format(time.RFC3339Nano), read.found,
				got.events.at.UTC().Format(time.RFC3339Nano), appended, got.events.seq)
		}
	}
	t.Logf("c-members-rollback: the %s appended event %d to %s at %s, the newest under %s; this build's read answers it, as that build's does",
		builds.previousName(), got.events.seq, appended, got.events.at.UTC().Format(time.RFC3339Nano), priority)
}
