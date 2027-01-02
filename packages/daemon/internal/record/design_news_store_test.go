package record_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	. "github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func raisedTo(versions map[DesignStep]int) []NewsItem {
	items := make([]NewsItem, 0, len(versions))
	for step, version := range versions {
		items = append(items, NewsItem{Step: step, To: version})
	}
	return items
}

func TestToldRowsTakeOneBaselineAndOnlyRise(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	root := issueFixture("LEGION-300")
	child := issueFixture("LEGION-301")
	child.Tree = root.Key
	sibling := issueFixture("LEGION-302")
	sibling.Tree, sibling.Phase = root.Key, phase.Admitted
	at := time.Date(2026, 11, 13, 21, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []Issue{root, child, sibling} {
			seedAt(t, tx, issue, issue.Phase)
		}
		must(t, records.PutGate(ctx, tx, DesignGate{Issue: root.Key, Step: DesignStepSpec, ArtifactID: "doc-spec", LatestVersion: 3, ApprovedVersion: new(3)}))
		must(t, records.PutGate(ctx, tx, DesignGate{Issue: root.Key, Step: DesignStepCriteria, ArtifactID: "doc-criteria", LatestVersion: 2}))
		must(t, records.BaselineAgentTold(ctx, tx, child.Key, ToldAgent{}, root.Key, at))
		must(t, records.PutGate(ctx, tx, DesignGate{Issue: root.Key, Step: DesignStepSpec, ArtifactID: "doc-spec", LatestVersion: 4, ApprovedVersion: new(4)}))
		must(t, records.BaselineAgentTold(ctx, tx, child.Key, ToldAgent{}, root.Key, at.Add(time.Hour)))
	})
	toldOf := func(issue string, audience DesignAudience) DesignTold {
		t.Helper()
		var rows []DesignTold
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			rows, err = records.TreeTold(ctx, tx, root.Key)
			must(t, err)
		})
		for _, row := range rows {
			if row.Issue == issue && row.Audience == audience {
				return row
			}
		}
		t.Fatalf("the told rows of %s = %+v, want one of %s's %s", root.Key, rows, issue, audience)
		return DesignTold{}
	}
	if got, want := toldOf(child.Key, AudienceHolder), (DesignTold{Issue: child.Key, Audience: AudienceHolder,
		Versions: map[DesignStep]int{DesignStepSpec: 3}, ToldAt: at}); !reflect.DeepEqual(got, want) {
		t.Fatalf("%s's baseline = %+v, want %+v: the spec at the version approved when it was taken, the criteria unknown", child.Key, got, want)
	}

	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.RaiseTold(ctx, tx, child.Key, AudienceHolder, "", raisedTo(map[DesignStep]int{DesignStepCriteria: 2}), at.Add(2*time.Hour)))
		must(t, records.RaiseTold(ctx, tx, child.Key, AudienceHolder, "", raisedTo(map[DesignStep]int{DesignStepSpec: 2, DesignStepCriteria: 1}), at.Add(3*time.Hour)))
		must(t, records.RaiseTold(ctx, tx, root.Key, AudienceArchitect, "", raisedTo(map[DesignStep]int{DesignStepSpec: 4}), at.Add(3*time.Hour)))
	})
	if got := toldOf(child.Key, AudienceHolder).Versions; !reflect.DeepEqual(got, map[DesignStep]int{DesignStepSpec: 3, DesignStepCriteria: 2}) {
		t.Fatalf("%s's versions after the raises = %v, want spec 3 kept against a lower raise and criteria filled at 2", child.Key, got)
	}
	if got := toldOf(root.Key, AudienceArchitect).Versions; !reflect.DeepEqual(got, map[DesignStep]int{DesignStepSpec: 4}) {
		t.Fatalf("the architect's versions after a raise of no row = %v, want the row written at spec 4", got)
	}

	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.SettleOpening(ctx, tx, child.Key, AudienceHolder, "", true))
		must(t, records.SettleOpening(ctx, tx, sibling.Key, AudienceHolder, "", true))
	})
	if got := toldOf(child.Key, AudienceHolder); !got.OpeningOwed || got.Versions[DesignStepSpec] != 3 {
		t.Fatalf("%s's row once the opening is owed = %+v, want the opening owed and its versions kept", child.Key, got)
	}
	if got := toldOf(sibling.Key, AudienceHolder); !got.OpeningOwed || len(got.Versions) != 0 || !got.ToldAt.IsZero() {
		t.Fatalf("%s's row once the opening is owed = %+v, want a row that owes the opening and knows no version", sibling.Key, got)
	}
}

func TestABaselineTakesNoVersionOfAnEarlierReleasesDecisionsRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	root := issueFixture("LEGION-310")
	child := issueFixture("LEGION-311")
	child.Tree = root.Key
	at := time.Date(2026, 11, 13, 21, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []Issue{root, child} {
			seedAt(t, tx, issue, issue.Phase)
		}
		must(t, records.PutGate(ctx, tx, DesignGate{Issue: root.Key, Step: DesignStepSpec, ArtifactID: "doc-spec", LatestVersion: 3, ApprovedVersion: new(3)}))
		if _, err := tx.Exec(ctx, `insert into design_gates (issue, step, artifact_id, latest_version, approved_version)
			values ($1, 'decisions', 'doc-decisions', 2, 2)`, root.Key); err != nil {
			t.Fatalf("store the decisions row of %s as an earlier release wrote it: %v", root.Key, err)
		}
		must(t, records.BaselineTold(ctx, tx, root.Key, root.Key, at))
		must(t, records.BaselineAgentTold(ctx, tx, child.Key, ToldAgent{}, root.Key, at))
	})
	var rows []DesignTold
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		rows, err = records.TreeTold(ctx, tx, root.Key)
		must(t, err)
	})
	for _, row := range []struct {
		issue    string
		audience DesignAudience
	}{{root.Key, AudienceArchitect}, {child.Key, AudienceHolder}} {
		if got, want := ToldRow(rows, row.issue, row.audience, ""), (DesignTold{Issue: row.issue, Audience: row.audience,
			Versions: map[DesignStep]int{DesignStepSpec: 3}, ToldAt: at}); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s's %s baseline = %+v, want %+v: the spec's version alone, and none of the decisions row", row.issue, row.audience, got, want)
		}
	}
}

func TestEachSettlementOfTheOpeningMovesItsNumber(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	root := issueFixture("LEGION-320")
	child := issueFixture("LEGION-321")
	child.Tree = root.Key
	other := issueFixture("LEGION-330")
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []Issue{root, child, other} {
			seedAt(t, tx, issue, issue.Phase)
		}
	})
	read := func() map[string]DesignTold {
		t.Helper()
		rows := map[string]DesignTold{}
		inTx(t, st, func(tx pgx.Tx) {
			for _, tree := range []string{root.Key, other.Key} {
				told, err := records.TreeTold(ctx, tx, tree)
				must(t, err)
				for _, row := range told {
					rows[row.Issue+"/"+string(row.Audience)] = row
				}
			}
		})
		return rows
	}
	want := func(when string, key string, owed bool, opening int) {
		t.Helper()
		got, held := read()[key]
		if !held || got.OpeningOwed != owed || got.Opening != opening {
			t.Fatalf("%s: %s's row = %+v (held %t), want the opening owed %t under number %d", when, key, got, held, owed, opening)
		}
	}

	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.SettleOpening(ctx, tx, child.Key, AudienceHolder, "", true))
		must(t, records.SettleOpening(ctx, tx, root.Key, AudienceArchitect, "", false))
		must(t, records.SettleOpening(ctx, tx, other.Key, AudienceHolder, "", true))
	})
	want("at the first opening", child.Key+"/holder", true, 1)
	want("at the first opening", other.Key+"/holder", true, 1)
	if row, held := read()[root.Key+"/architect"]; held {
		t.Fatalf("the architect told by the opened message holds a row %+v, want none: nothing is owed to it", row)
	}

	inTx(t, st, func(tx pgx.Tx) { must(t, records.CloseOpenings(ctx, tx, root.Key)) })
	want("at the close", child.Key+"/holder", false, 2)
	want("at the close of another tree", other.Key+"/holder", true, 1)

	inTx(t, st, func(tx pgx.Tx) { must(t, records.SettleOpening(ctx, tx, child.Key, AudienceHolder, "", true)) })
	want("at the reopening", child.Key+"/holder", true, 3)

	inTx(t, st, func(tx pgx.Tx) { must(t, records.SettleOpening(ctx, tx, child.Key, AudienceHolder, "", false)) })
	want("at an opened message", child.Key+"/holder", false, 4)
}

func TestAFillWritesOnlyTheVersionsTheToldRowDoesNotKnow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	root := issueFixture("LEGION-310")
	at := time.Date(2026, 11, 13, 21, 0, 0, 0, time.UTC)
	var settled, rows []DesignTold
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, root, root.Phase)
		must(t, records.RaiseTold(ctx, tx, root.Key, AudienceHolder, "", raisedTo(map[DesignStep]int{DesignStepSpec: 4}), at))
		must(t, records.SettleOpening(ctx, tx, root.Key, AudienceHolder, "", true))
		var err error
		settled, err = records.TreeTold(ctx, tx, root.Key)
		must(t, err)
		must(t, records.FillTold(ctx, tx, root.Key, AudienceHolder, "", map[DesignStep]int{DesignStepSpec: 2, DesignStepCriteria: 1}, at.Add(time.Hour)))
		must(t, records.FillTold(ctx, tx, root.Key, AudienceArchitect, "", map[DesignStep]int{DesignStepSpec: 3}, at.Add(time.Hour)))
		rows, err = records.TreeTold(ctx, tx, root.Key)
		must(t, err)
	})
	if len(settled) != 1 || settled[0].OpeningMark == 0 {
		t.Fatalf("the told rows after the settlement = %+v, want the holder's row with the mark of its opening", settled)
	}
	want := []DesignTold{
		{Issue: root.Key, Audience: AudienceArchitect, Versions: map[DesignStep]int{DesignStepSpec: 3}, ToldAt: at.Add(time.Hour)},
		{Issue: root.Key, Audience: AudienceHolder, Versions: map[DesignStep]int{DesignStepSpec: 4, DesignStepCriteria: 1}, OpeningOwed: true, Opening: 1,
			OpeningMark: settled[0].OpeningMark, ToldAt: at},
	}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("the told rows after the fills = %+v, want %+v: the known spec kept at 4, the unknown criteria filled at 1, the opening still owed, and the architect's row written", rows, want)
	}
}

func TestOneReconcileOfATreesNewsStandsQueued(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	root := issueFixture("LEGION-320")
	now := time.Date(2026, 11, 13, 21, 0, 0, 0, time.UTC)
	count := func() int {
		t.Helper()
		var rows int
		inTx(t, st, func(tx pgx.Tx) {
			must(t, tx.QueryRow(ctx, `select count(*) from outbox where kind = $1 and issue = $2`, string(OutboxKindDesignChanges), root.Key).Scan(&rows))
		})
		return rows
	}
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, root, root.Phase)
		must(t, QueueDesignNews(ctx, records, tx, root.Key, now))
		must(t, QueueDesignNews(ctx, records, tx, root.Key, now))
	})
	if got := count(); got != 1 {
		t.Fatalf("design_changes rows after two queues = %d, want one: the second finds the first still to run", got)
	}
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, `update outbox set lease_token = 'a-lane', lease_until = $2 where kind = $1`,
			string(OutboxKindDesignChanges), now.Add(time.Minute))
		must(t, err)
		must(t, QueueDesignNews(ctx, records, tx, root.Key, now))
	})
	if got := count(); got != 2 {
		t.Fatalf("design_changes rows after a queue beside a running one = %d, want two", got)
	}
}

func TestAQueueOfTheNewsLeavesTheWaitingReconcilesBackoff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	root := issueFixture("LEGION-320")
	now := time.Date(2026, 11, 13, 21, 0, 0, 0, time.UTC)
	dueAt := func() []time.Time {
		t.Helper()
		var due []time.Time
		inTx(t, st, func(tx pgx.Tx) {
			rows, err := tx.Query(ctx, `select next_at from outbox where kind = $1 and issue = $2 order by id`, string(OutboxKindDesignChanges), root.Key)
			must(t, err)
			due, err = pgx.CollectRows(rows, pgx.RowTo[time.Time])
			must(t, err)
		})
		return due
	}
	backoff := now.Add(time.Minute)
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, root, root.Phase)
		must(t, QueueDesignNews(ctx, records, tx, root.Key, now))
		_, err := tx.Exec(ctx, `update outbox set attempts = 1, next_at = $3 where kind = $1 and issue = $2`,
			string(OutboxKindDesignChanges), root.Key, backoff)
		must(t, err)
	})
	change := now.Add(time.Second)
	inTx(t, st, func(tx pgx.Tx) { must(t, QueueDesignNews(ctx, records, tx, root.Key, change)) })
	if due := dueAt(); len(due) != 1 || !due[0].Equal(backoff) {
		t.Fatalf("the reconciles of %s after a queue at %s beside one on its backoff to %s = due at %v, want the one, still due at its backoff",
			root.Key, change, backoff, due)
	}
}

func TestAReconcileAQueueFindsWaitingIsClaimedOnlyOnceItsWriterEnds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	root := issueFixture("LEGION-320")
	now := time.Now().UTC().Truncate(time.Microsecond)
	var id int64
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, root, root.Phase)
		must(t, QueueDesignNews(ctx, records, tx, root.Key, now))
		must(t, tx.QueryRow(ctx, `select id from outbox where kind = $1 and issue = $2`, string(OutboxKindDesignChanges), root.Key).Scan(&id))
	})
	writer, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	defer func() { _ = writer.Rollback(ctx) }()
	must(t, QueueDesignNews(ctx, records, writer, root.Key, now))
	claimHeldBy(t, st, id, "the writer whose queue found it waiting")
	must(t, writer.Commit(ctx))
	if claimed, err := claimRow(st, id); err != nil || !claimed {
		t.Fatalf("a lane's claim of reconcile %d once its writer committed = claimed %t, error %v; want it claimed", id, claimed, err)
	}
}

// A transaction that holds the waiting reconcile may ask for a claim next that this one has locked, so this one does not
// wait for it.
func TestAQueueOfTheNewsDoesNotWaitForAnotherWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	root := issueFixture("LEGION-320")
	now := time.Now().UTC().Truncate(time.Microsecond)
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, root, root.Phase)
		must(t, QueueDesignNews(ctx, records, tx, root.Key, now))
	})
	writer, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	defer func() { _ = writer.Rollback(ctx) }()
	must(t, QueueDesignNews(ctx, records, writer, root.Key, now))
	var rows int
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, `set local lock_timeout = '5s'`)
		must(t, err)
		must(t, QueueDesignNews(ctx, records, tx, root.Key, now))
		must(t, tx.QueryRow(ctx, `select count(*) from outbox where kind = $1 and issue = $2`, string(OutboxKindDesignChanges), root.Key).Scan(&rows))
	})
	if rows != 2 {
		t.Fatalf("%d reconciles wait after a queue beside a writer that holds the first, want two", rows)
	}
}

func TestChangeSetsAreRecordedPerPairAndAReadOneIsFinal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	pair := VersionPair{ArtifactID: "doc-spec", From: 3, To: 5}
	other := VersionPair{ArtifactID: "doc-spec", From: 0, To: 2}
	at := time.Date(2026, 11, 13, 21, 0, 0, 0, time.UTC)
	read := DesignChanges{VersionPair: pair, State: DesignChangesRead, ReadAt: at.Add(time.Hour),
		Sections: []SectionChange{{Heading: "Requirements", Change: "changed"}},
		Blocks:   []BlockChange{{ID: "r2", Type: "requirement", Change: "added"}}}
	recorded := func() map[VersionPair]DesignChanges {
		t.Helper()
		var sets map[VersionPair]DesignChanges
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			sets, err = records.DesignChangesOf(ctx, tx, []VersionPair{pair, other})
			must(t, err)
		})
		return sets
	}

	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutDesignChanges(ctx, tx, DesignChanges{VersionPair: pair, State: DesignChangesUnavailable,
			Reason: "dispatch has no changes route: 404", ReadAt: at}))
	})
	if got := recorded(); len(got) != 1 || got[pair].State != DesignChangesUnavailable || got[pair].Reason == "" {
		t.Fatalf("the change sets after an unreadable pair = %+v, want that pair alone, unavailable with its reason", got)
	}

	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutDesignChanges(ctx, tx, read))
		must(t, records.PutDesignChanges(ctx, tx, DesignChanges{VersionPair: pair, State: DesignChangesUnavailable,
			Reason: "three reads failed", ReadAt: at.Add(2 * time.Hour)}))
	})
	if got := recorded(); !reflect.DeepEqual(got, map[VersionPair]DesignChanges{pair: read}) {
		t.Fatalf("the change sets after a read and a later failure = %+v, want the read kept", got)
	}

	inTx(t, st, func(tx pgx.Tx) {
		for _, refused := range []DesignChanges{
			{VersionPair: other, State: DesignChangesRead, Reason: "a read has no reason", ReadAt: at},
			{VersionPair: other, State: DesignChangesUnavailable, ReadAt: at},
			{VersionPair: VersionPair{ArtifactID: "doc-spec", From: 5, To: 5}, State: DesignChangesRead, ReadAt: at},
			{VersionPair: other, State: "skimmed", ReadAt: at},
		} {
			if err := records.PutDesignChanges(ctx, tx, refused); err == nil {
				t.Fatalf("recording %+v was taken, want it refused", refused)
			}
		}
		if sets, err := records.DesignChangesOf(ctx, tx, nil); err != nil || len(sets) != 0 {
			t.Fatalf("the change sets of no pairs = %+v, %v, want none", sets, err)
		}
	})
}

func TestAChangeSetKeepsWhetherItIsUnchangedAndWhereEachRunStands(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 15, 6, 0, 0, 0, time.UTC)
	unchanged := DesignChanges{VersionPair: VersionPair{ArtifactID: "doc-spec", From: 4, To: 5}, State: DesignChangesRead, Unchanged: true,
		ReadAt: at}
	decisionOnly := DesignChanges{VersionPair: VersionPair{ArtifactID: "doc-spec", From: 5, To: 6}, State: DesignChangesRead, DecisionOnly: true,
		ReadAt: at}
	placed := DesignChanges{VersionPair: VersionPair{ArtifactID: "doc-spec", From: 6, To: 7}, State: DesignChangesRead, ReadAt: at,
		Sections: []SectionChange{
			{Heading: "", Change: "changed", Place: "before_first_section"},
			{Heading: "Design", Change: "changed"},
			{Heading: "", Change: "moved", Place: "after_section", AfterHeading: "Notes", AfterOccurrence: 1},
			{Heading: "", Change: "removed", Place: "after_section", AfterHeading: "", AfterOccurrence: 1},
			{Heading: "", Change: "added"},
		}}
	inTx(t, st, func(tx pgx.Tx) {
		for _, changes := range []DesignChanges{unchanged, decisionOnly, placed} {
			must(t, records.PutDesignChanges(ctx, tx, changes))
		}
	})
	var got map[VersionPair]DesignChanges
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		got, err = records.DesignChangesOf(ctx, tx, []VersionPair{unchanged.VersionPair, decisionOnly.VersionPair, placed.VersionPair})
		must(t, err)
	})
	if !got[unchanged.VersionPair].Unchanged || got[decisionOnly.VersionPair].Unchanged {
		t.Fatalf("unchanged read back = %t for the unchanged pair and %t for the ask-only one, want true and false",
			got[unchanged.VersionPair].Unchanged, got[decisionOnly.VersionPair].Unchanged)
	}
	if !reflect.DeepEqual(got[placed.VersionPair].Sections, placed.Sections) {
		t.Fatalf("the sections read back = %+v, want %+v, each run at its place", got[placed.VersionPair].Sections, placed.Sections)
	}
	if !got[unchanged.VersionPair].WorkUnchanged() || !got[decisionOnly.VersionPair].WorkUnchanged() || got[placed.VersionPair].WorkUnchanged() {
		t.Fatalf("work unchanged = %t, %t, %t for the unchanged, ask-only and placed pairs, want true, true and false",
			got[unchanged.VersionPair].WorkUnchanged(), got[decisionOnly.VersionPair].WorkUnchanged(), got[placed.VersionPair].WorkUnchanged())
	}

	inTx(t, st, func(tx pgx.Tx) {
		other := VersionPair{ArtifactID: "doc-spec", From: 7, To: 8}
		for _, refused := range []DesignChanges{
			{VersionPair: other, State: DesignChangesUnavailable, Unchanged: true, Reason: "dispatch has no changes route: 404", ReadAt: at},
			{VersionPair: other, State: DesignChangesRead, Unchanged: true, DecisionOnly: true, ReadAt: at},
		} {
			if err := records.PutDesignChanges(ctx, tx, refused); err == nil || !strings.Contains(err.Error(), "unchanged") {
				t.Fatalf("recording %+v = %v, want it refused as an unchanged pair the table does not hold", refused, err)
			}
		}
	})
}

func TestAnUnreadReviewHistoryIsRecordedPerQuestionUntilItIsRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	question := DesignHistoryQuestion{ArtifactID: "doc-spec", To: 5}
	other := DesignHistoryQuestion{ArtifactID: "doc-spec", To: 6}
	at := time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)
	recorded := func() map[DesignHistoryQuestion]DesignHistoryUnread {
		t.Helper()
		var unread map[DesignHistoryQuestion]DesignHistoryUnread
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			unread, err = records.DesignHistoryUnreadOf(ctx, tx, []DesignHistoryQuestion{question, other})
			must(t, err)
		})
		return unread
	}

	later := DesignHistoryUnread{DesignHistoryQuestion: question, ReadAt: at.Add(time.Hour),
		Reason: "Dispatch failed 3 reads of the document's review history, the last with: 503 SERVICE_UNAVAILABLE"}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutDesignHistoryUnread(ctx, tx, DesignHistoryUnread{DesignHistoryQuestion: question, ReadAt: at,
			Reason: "Dispatch failed 3 reads of the document's review history, the last with: 502 BAD_GATEWAY"}))
		must(t, records.PutDesignHistoryUnread(ctx, tx, later))
	})
	if got := recorded(); !reflect.DeepEqual(got, map[DesignHistoryQuestion]DesignHistoryUnread{question: later}) {
		t.Fatalf("the unread histories after two failures = %+v, want the question alone, with the later failure's reason and time", got)
	}

	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.ClearDesignHistoryUnread(ctx, tx, other))
	})
	if got := recorded(); !reflect.DeepEqual(got, map[DesignHistoryQuestion]DesignHistoryUnread{question: later}) {
		t.Fatalf("the unread histories after a clear of a question with none recorded = %+v, want the other question's row kept", got)
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.ClearDesignHistoryUnread(ctx, tx, question))
	})
	if got := recorded(); len(got) != 0 {
		t.Fatalf("the unread histories after the read that answered = %+v, want none", got)
	}

	inTx(t, st, func(tx pgx.Tx) {
		for _, refused := range []DesignHistoryUnread{
			{DesignHistoryQuestion: other, ReadAt: at},
			{DesignHistoryQuestion: DesignHistoryQuestion{ArtifactID: "doc-spec"}, Reason: "a failed read", ReadAt: at},
		} {
			err := records.PutDesignHistoryUnread(ctx, tx, refused)
			if err == nil {
				t.Fatalf("recording %+v was taken, want it refused", refused)
			}
			if named := fmt.Sprintf("%+v", refused.DesignHistoryQuestion); !strings.Contains(err.Error(), named) {
				t.Fatalf("the refusal of %+v = %v, want it to name the question %s", refused, err, named)
			}
		}
		if unread, err := records.DesignHistoryUnreadOf(ctx, tx, nil); err != nil || len(unread) != 0 {
			t.Fatalf("the unread histories of no questions = %+v, %v, want none", unread, err)
		}
	})
}

func TestClearGenerationTakesTheToldRowsWithTheGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	root := issueFixture("LEGION-310")
	child := issueFixture("LEGION-311")
	child.Tree = root.Key
	other := issueFixture("LEGION-320")
	at := time.Date(2026, 11, 13, 21, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []Issue{root, child, other} {
			seedAt(t, tx, issue, issue.Phase)
		}
		must(t, records.PutGate(ctx, tx, DesignGate{Issue: root.Key, Step: DesignStepSpec, ArtifactID: "doc-spec", LatestVersion: 3, ApprovedVersion: new(3)}))
		must(t, records.PutGate(ctx, tx, DesignGate{Issue: other.Key, Step: DesignStepSpec, ArtifactID: "doc-other", LatestVersion: 1, ApprovedVersion: new(1)}))
		for _, issue := range []string{root.Key, child.Key} {
			must(t, records.RaiseTold(ctx, tx, issue, AudienceHolder, "", raisedTo(map[DesignStep]int{DesignStepSpec: 3}), at))
		}
		must(t, records.RaiseTold(ctx, tx, root.Key, AudienceArchitect, "", raisedTo(map[DesignStep]int{DesignStepSpec: 3}), at))
		must(t, records.RaiseTold(ctx, tx, other.Key, AudienceHolder, "", raisedTo(map[DesignStep]int{DesignStepSpec: 1}), at))
	})
	count := func(tree string) int {
		t.Helper()
		var rows []DesignTold
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			rows, err = records.TreeTold(ctx, tx, tree)
			must(t, err)
		})
		return len(rows)
	}

	inTx(t, st, func(tx pgx.Tx) {
		_, err := records.ClearGeneration(ctx, tx, child, forgetNothing)
		must(t, err)
	})
	if got := count(root.Key); got != 2 {
		t.Fatalf("the told rows of %s after its child's clear = %d, want the root's two left", root.Key, got)
	}
	inTx(t, st, func(tx pgx.Tx) {
		_, err := records.ClearTreeGeneration(ctx, tx, root.Key, root.Generation, forgetNothing)
		must(t, err)
	})
	if got := count(root.Key); got != 0 {
		t.Fatalf("the told rows of %s after its tree's clear = %d, want none: they went with the gate", root.Key, got)
	}
	if got := count(other.Key); got != 1 {
		t.Fatalf("the told rows of %s after another tree's clear = %d, want its own one kept", other.Key, got)
	}
}

func TestTheNewsFactsReadAMergeIntoAnyBaseAsTheMembersMerge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	root := issueFixture("LEGION-330")
	stacked := issueFixture("LEGION-331")
	stacked.Tree = root.Key
	merged := issueFixture("LEGION-332")
	merged.Tree = root.Key
	at := time.Date(2026, 11, 13, 21, 0, 0, 0, time.UTC)
	pullRequest := func(issue Issue, number int, base string) PullRequest {
		return PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: number, Branch: "legion/" + issue.Key, Base: base,
			HeadSHA: fmt.Sprintf("head-%d", number), MergeSHA: fmt.Sprintf("merge-%d", number), Failing: []string{}, State: PullRequestMerged}
	}
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []Issue{root, stacked, merged} {
			seedAt(t, tx, issue, issue.Phase)
		}
		must(t, records.PutGate(ctx, tx, DesignGate{Issue: root.Key, Step: DesignStepSpec, ArtifactID: "doc-spec", LatestVersion: 5,
			ApprovedVersion: new(5), EverOpened: true}))
		for _, issue := range []string{root.Key, stacked.Key, merged.Key} {
			must(t, records.RaiseTold(ctx, tx, issue, AudienceHolder, "", raisedTo(map[DesignStep]int{DesignStepSpec: 4}), at))
		}
		must(t, records.RaiseTold(ctx, tx, root.Key, AudienceArchitect, "", raisedTo(map[DesignStep]int{DesignStepSpec: 5}), at))
		must(t, records.PutPullRequest(ctx, tx, pullRequest(stacked, 43, "legion/"+root.Key)))
		_, err := tx.Exec(ctx, `update pull_requests set merged_into_issue_base = true where number = 43`)
		must(t, err)
		must(t, records.PutPullRequest(ctx, tx, pullRequest(merged, 44, merged.DefaultBranch)))
	})
	var facts NewsFacts
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		facts, err = TreeNewsFacts(ctx, records, tx, []DesignStep{DesignStepSpec}, root.Key)
		must(t, err)
	})
	if want := map[string]bool{root.Key: false, stacked.Key: true, merged.Key: true}; !reflect.DeepEqual(facts.Merged, want) {
		t.Fatalf("the merged members of %s's tree = %v, want %v: a merge into any base is the member's merge",
			root.Key, facts.Merged, want)
	}
	news := OwedNews(facts)
	for _, member := range []string{stacked.Key, merged.Key} {
		if got := news.Untold[member]; got != UntoldMerged {
			t.Fatalf("why %s is owed nothing = %q, want %q: its own pull request merged", member, got, UntoldMerged)
		}
	}
	owed := false
	for _, member := range news.Members {
		owed = owed || member.Issue == root.Key && len(member.Items) == 1 && member.Items[0].Step == DesignStepSpec && member.Items[0].To == 5
	}
	if !owed {
		t.Fatalf("the news owed to %s's members = %+v, want %s owed spec version 5", root.Key, news.Members, root.Key)
	}
}
