//go:build twobuild_release_one

// The base's reference counts beside release 1's posts (c-rollout step 19b): a base process counts
// no reference whose source is a release-1 direct post, a reply in a moved direct thread or that
// reply's message side, and reads its own kept count of an ask.

package main

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

// releaseOneOpenAsk is an open ask of an issue's read, with its referenced_by_count.
type releaseOneOpenAsk struct {
	ID                string `json:"id"`
	ReferencedByCount *int   `json:"referenced_by_count"`
}

// releaseOneCountsOf is what reader's read of issue key on p answers at each version: the issue's
// referenced_by_count and that of ask among its open_asks.
func releaseOneCountsOf(t *testing.T, p *dispatchProcess, reader releaseOneReader, key, ask string) map[string][2]int {
	t.Helper()
	counts := map[string][2]int{}
	for version, path := range map[string]string{
		"v1": "/api/v1/issues/" + key,
		"v2": "/api/v2/issues/" + key + "?include=referenced_by_count,open_asks",
	} {
		if reader.session != "" {
			path = releaseOneAs(path, reader.session)
		}
		answer := requireReleaseOneStatus(t, reader.name+"'s read of "+key+" at "+version, releaseOneCall(t, p, http.MethodGet, path, nil, reader.header), http.StatusOK)
		var read struct {
			ReferencedByCount *int                `json:"referenced_by_count"`
			OpenAsks          []releaseOneOpenAsk `json:"open_asks"`
		}
		if err := json.Unmarshal(answer.body, &read); err != nil {
			t.Fatalf("decode %s's read of %s at %s: %v: %s", reader.name, key, version, err, answer)
		}
		at := slices.IndexFunc(read.OpenAsks, func(open releaseOneOpenAsk) bool { return open.ID == ask })
		if read.ReferencedByCount == nil || at < 0 || read.OpenAsks[at].ReferencedByCount == nil {
			t.Fatalf("%s's read of %s at %s answers no referenced_by_count of the issue or of its open ask %s: %s", reader.name, key, version, ask, answer)
		}
		counts[version] = [2]int{*read.ReferencedByCount, *read.OpenAsks[at].ReferencedByCount}
	}
	return counts
}

// releaseOnePrivateProject makes the project key through p, with one issue, and makes it alice's
// and private, as c-direct-post's second fixture makes its private project: from then on every
// reader that does not see every row is held to main's sight gate. It answers the issue.
func releaseOnePrivateProject(t *testing.T, p *dispatchProcess, database *store.Store, key string) string {
	t.Helper()
	ctx := testwait.Context(t)
	p.createProject(t, key, "Release one private "+key)
	issue, _ := p.createIssueIn(t, key, "A private issue", "# Spec\n\nA private issue.\n")
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the visibility write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	by := model.Actor{Kind: "user", ID: dispatchTestLogin}
	if _, _, err := access.SetOwner(ctx, tx, events.NewBroker(), key, dispatchTestLogin, by); err != nil {
		t.Fatalf("give %s to %s: %v", key, dispatchTestLogin, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, events.NewBroker(), key, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", key, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the visibility write: %v", err)
	}
	return issue
}

// releaseOneIndexReferences runs release 1's block index from the test, as a pass of a release-1
// process runs it, until each of posts holds a reference written from its comment.
func releaseOneIndexReferences(t *testing.T, database *store.Store, posts ...string) {
	t.Helper()
	service := docs.New(docs.Deps{Store: database, Events: events.NewBroker(), Origins: text.NewOrigins(releaseOneBrokerOrigin), Settle: time.Hour})
	t.Cleanup(func() { _ = service.Shutdown(context.Background()) })
	testwait.Until(t, "release 1's block index to write the references of "+strings.Join(posts, ", "), func() (int, bool) {
		if _, err := service.ReconcileBlockIndex(testwait.Context(t), docs.BlockIndexCursors{}, nil); err != nil {
			t.Fatalf("a pass of release 1's block index: %v", err)
		}
		unindexed := releaseOneCount(t, database, "count the posts with no reference", `
			select count(*) from unnest($1::text[]) post (id)
			where not exists (select 1 from refs r where r.from_kind = 'comment' and r.from_id = post.id)`, posts)
		return unindexed, unindexed == 0
	})
}

// releaseOneShiftKeptCount adds by to the kept count of ask, as only the kept count's worker may
// write it.
func releaseOneShiftKeptCount(t *testing.T, database *store.Store, ask string, by int) {
	t.Helper()
	ctx := testwait.Context(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the kept count's write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select set_config('dispatch.backlink_counts_worker', 'on', true)`); err != nil {
		t.Fatalf("take the kept count's worker's setting: %v", err)
	}
	if written, err := tx.Exec(ctx, `update backlink_counts set count = count + $2 where target_kind = 'ask' and target_id = $1`, ask, by); err != nil || written.RowsAffected() != 1 {
		t.Fatalf("add %d to the kept count of ask %s: %v (%d rows)", by, ask, err, written.RowsAffected())
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the kept count's write: %v", err)
	}
}

// TestABaseProcessCountsNoDirectPostReference: with a private project present, the base counts
// issue K's referenced_by_count and that of K's open ask A, at v1 and v2, for session S, for
// session T outside S's conversation and for bob, a person main's sight rule does not admit to it
// who reads K and A; an issue comment naming both raises each by one. Release 1 then writes a
// direct post to S naming K and A and a reply naming K in S's direct thread that the base started,
// which the mirror keeps as a message too; once release 1's block index has written their
// references, no release-1 process runs, and the test writes by SQL a refs row from the reply's
// message to K, which no build writes for a message of no issue. Marked, A's kept row is counted
// again by the base's own worker, and a base process reads that row: raising its count by SQL
// raises A's count by as much. Every reader's counts on the base are then those the issue comment
// left: the base counts neither post nor the message side's reference.
//
// Production changes that fail it, each a base at RELEASE_ONE_BASE_COMMIT with only that filter of
// the key-rules change's reverted: its reference-count filter, and bob's count of K rises; the
// filter of its ask mention arm or of its kept-table write, and bob's count of A rises by one; the
// filter of a source message of no issue, and the seeded row counts and bob's count of K rises.
func TestABaseProcessCountsNoDirectPostReference(t *testing.T) {
	t.Parallel()
	roll := newReleaseOneRoll(t, true)
	defer roll.logActions(t)
	dispatchSlots.reserve(t, 2)
	ctx := testwait.Context(t)
	base := roll.startBase(t)
	key := roll.makeIssue(t, base, "RBC")
	ask := releaseOneWriterAsk(t, base, key, "Keep the counts?")
	citing, _ := base.createIssueIn(t, roll.project, "The citing issue", "# Spec\n\nIt cites another issue.\n")
	s, outside := releaseOneSessionID(), releaseOneSessionID()

	project := uniqueProjectKey(t, "RBP")
	private := releaseOnePrivateProject(t, base, roll.database, project)
	releaseOneExec(t, roll.database, "the filled session pairs", `insert into session_projects_filled default values`)
	releaseOneExec(t, roll.database, "S's act in the private project", `insert into session_projects (session_id, project_key) values ($1, $2)`, s, project)
	if err := access.TieSession(ctx, roll.database.Pool, s, dispatchTestLogin); err != nil {
		t.Fatalf("tie S to %s: %v", dispatchTestLogin, err)
	}
	bob := releaseOneReader{name: "bob, a person outside S's conversation", header: asUser("bob")}
	if answer := releaseOneCall(t, base, http.MethodGet, "/api/v1/issues/"+private, nil, bob.header); answer.status < 400 || answer.status > 499 {
		t.Fatalf("the base answers bob's read of the private issue %s with %s, want a refusal: the base does not hold bob to main's sight gate", private, answer)
	}
	readers := []releaseOneReader{releaseOneSessionReader(s), releaseOneSessionReader(outside), bob}
	before := map[string]map[string][2]int{}
	for _, reader := range readers {
		before[reader.name] = releaseOneCountsOf(t, base, reader, key, ask)
	}
	names := " dispatch://" + key + " and dispatch://" + key + "/ask/" + ask + "."
	releaseOneMention(t, base, citing, "An issue comment naming"+names)
	want := map[string]map[string][2]int{}
	for _, reader := range readers {
		want[reader.name] = releaseOneCountsOf(t, base, reader, key, ask)
		for version, counts := range want[reader.name] {
			if was := before[reader.name][version]; counts != [2]int{was[0] + 1, was[1] + 1} {
				t.Fatalf("the base's counts of %s and its ask at %s for %s are %v after an issue comment names both, want each one more than %v",
					key, version, reader.name, counts, was)
			}
		}
	}

	moved := releaseOneDirectMessage(t, base, s, "The base's direct message that starts S's thread.", "steer", nil)
	head := roll.startHead(t)
	post := releaseOneDirectPost(t, head, s, "Release 1's direct post naming"+names, "steer", nil)
	reply := releaseOneDirectPost(t, head, s, "Release 1's reply naming dispatch://"+key+".", "steer", &moved)
	stop(t, head)
	if !releaseOneMovedPost(t, roll.database, moved) {
		t.Fatalf("the base's direct message %s has no comment of its id", moved)
	}
	if mirrored := releaseOneCount(t, roll.database, "count the reply's message side",
		`select count(*) from messages where id = $1::uuid and issue_key is null`, reply); mirrored != 1 {
		t.Fatalf("the mirror keeps %d message rows of release 1's reply %s, want one of no issue", mirrored, reply)
	}
	releaseOneIndexReferences(t, roll.database, post, reply)

	var seededAt time.Time
	releaseOneScan(t, roll.database, "read the seed's time", `select clock_timestamp()`, nil, &seededAt)
	releaseOneExec(t, roll.database, "the reply's message side's reference to K",
		`insert into refs (from_kind, from_id, kind, to_kind, to_id) values ('message', $1, 'mentions', 'issue', $2)`, reply, key)
	releaseOneExec(t, roll.database, "a mark of A", `insert into backlink_marks (target_kind, target_id) values ('ask', $1)`, ask)
	releaseOneExec(t, roll.database, "wake the kept count's worker", `select pg_notify('dispatch_backlink_marks', '')`)
	testwait.Until(t, "the base's kept-count worker to count ask "+ask+" again and take its mark, with no pending row left", func() (int, bool) {
		filled := releaseOneCount(t, roll.database, "count A's kept row counted since the seed", `
			select count(*) from backlink_counts c
			where c.target_kind = 'ask' and c.target_id = $1 and c.counted_at > $2
				and not exists (select 1 from backlink_marks m where m.target_kind = 'ask' and m.target_id = $1)
				and not exists (select 1 from backlink_pending)`, ask, seededAt)
		return filled, filled == 1
	})
	kept := releaseOneCountsOf(t, base, bob, key, ask)
	const shift = 7
	releaseOneShiftKeptCount(t, roll.database, ask, shift)
	raised := releaseOneCountsOf(t, base, bob, key, ask)
	releaseOneShiftKeptCount(t, roll.database, ask, -shift)
	for version, counts := range raised {
		if counts[1] != kept[version][1]+shift {
			t.Errorf("the base answers A's count at %s as %d once its kept row holds %d more, want %d: the base does not read its kept row",
				version, counts[1], shift, kept[version][1]+shift)
		}
	}
	if restored := releaseOneCountsOf(t, base, bob, key, ask); !maps.Equal(restored, kept) {
		t.Errorf("the base answers the counts %v once A's kept row is put back, want %v", restored, kept)
	}

	for _, reader := range readers {
		for version, counts := range releaseOneCountsOf(t, base, reader, key, ask) {
			if counts != want[reader.name][version] {
				t.Errorf("the base's counts of %s and of its ask at %s for %s are %v, want %v: it counts release 1's direct post, the reply or the reply's message side",
					key, version, reader.name, counts, want[reader.name][version])
			}
		}
	}
}
