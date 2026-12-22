package record_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

// raisedTo is the raise of each step of versions to its version from whatever the row took
// (Postgres.RaiseTold with no From): what a case seeds a told row with.
func raisedTo(versions map[DesignStep]int, spec, criteria string) []NewsItem {
	items := make([]NewsItem, 0, len(versions))
	for step, version := range versions {
		artifact := spec
		if step == DesignStepCriteria {
			artifact = criteria
		}
		items = append(items, NewsItem{Step: step, ArtifactID: artifact, To: version})
	}
	return items
}

// A holder's baseline is written once, at the versions its tree root's gate stands approved at in
// the writing transaction, and a later baseline leaves it as it stands: the work started from those
// versions, and a second baseline would hide the news of every version approved since. A step
// whose row holds no approval is left out, a version the record does not know. What a holder took
// then only rises: a raise takes the greater of each step's two versions, fills a step the row did
// not know and keeps a step the raise does not name. The owed opening is set apart from the
// versions, and owing it to an issue with no row writes one that knows no version. What clears it
// is the opened role message, a close, or a delivery's credit of it: counted while the delivery
// holds its confirmation, and folded into the row once its turn's result says it ran (the claim
// store's design_news_told tests).
func TestToldRowsTakeOneBaselineAndOnlyRise(t *testing.T) {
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
		// The gate moves on, and a second baseline of the same holder is no baseline at all: the
		// row read back below keeps the first one's version and moment.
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
		must(t, records.RaiseTold(ctx, tx, child.Key, AudienceHolder, "", raisedTo(map[DesignStep]int{DesignStepCriteria: 2}, "", "doc-criteria"), at.Add(2*time.Hour)))
		must(t, records.RaiseTold(ctx, tx, child.Key, AudienceHolder, "", raisedTo(map[DesignStep]int{DesignStepSpec: 2, DesignStepCriteria: 1}, "doc-spec", "doc-criteria"), at.Add(3*time.Hour)))
		must(t, records.RaiseTold(ctx, tx, root.Key, AudienceArchitect, "", raisedTo(map[DesignStep]int{DesignStepSpec: 4}, "doc-spec", ""), at.Add(3*time.Hour)))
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

// A `decisions` row an earlier release wrote stays in design_gates, whose step column's check still
// admits the step (`check (step in ('decisions', 'criteria', 'spec'))`,
// migrations/20261105201323_design_gate_step.up.sql), and neither baseline takes a version of it,
// the architect's (BaselineTold) nor a fresh holder agent's from the gate (BaselineAgentTold with
// no record to start from): each told row holds the steps of this release alone, as every read of
// the gate rows does (Postgres.GatesOf), so no news, credit or raise of the row names that step.
func TestABaselineTakesNoVersionOfAnEarlierReleasesDecisionsRow(t *testing.T) {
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

// Each settlement of the gate's opening on a told row gives the row its next opening number
// (DesignTold.Opening), through the one SQL function every writer of the owed opening calls: an
// opening owed to a holder owed news, the opened role message, and the close, which settles every
// row of the tree and no other tree's. So an opening is named by the number its row held when it
// became owed, and a close and a reopening owe one under a new number. A role message to an
// audience with no row writes none, since nothing is owed to it.
func TestEachSettlementOfTheOpeningMovesItsNumber(t *testing.T) {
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

// A version the record does not know is resolved into the told row once, and a fill never moves a
// version the row knows: it writes each step the row does not know, leaves each step it knows as
// it stands whatever the fill names, and keeps the owed opening and its mark. A fill of an audience
// with no row writes one.
func TestAFillWritesOnlyTheVersionsTheToldRowDoesNotKnow(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	root := issueFixture("LEGION-310")
	at := time.Date(2026, 11, 13, 21, 0, 0, 0, time.UTC)
	var settled, rows []DesignTold
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, root, root.Phase)
		must(t, records.PutGate(ctx, tx, DesignGate{Issue: root.Key, Step: DesignStepSpec, ArtifactID: "doc-spec", LatestVersion: 4}))
		must(t, records.PutGate(ctx, tx, DesignGate{Issue: root.Key, Step: DesignStepCriteria, ArtifactID: "doc-criteria", LatestVersion: 2}))
		must(t, records.RaiseTold(ctx, tx, root.Key, AudienceHolder, "", raisedTo(map[DesignStep]int{DesignStepSpec: 4}, "doc-spec", ""), at))
		must(t, records.SettleOpening(ctx, tx, root.Key, AudienceHolder, "", true))
		var err error
		settled, err = records.TreeTold(ctx, tx, root.Key)
		must(t, err)
		must(t, records.FillTold(ctx, tx, root.Key, root.Key, AudienceHolder, "", []ToldVersion{
			{Step: DesignStepSpec, ArtifactID: "doc-spec", Version: 2},
			{Step: DesignStepCriteria, ArtifactID: "doc-criteria", Version: 1},
		}, at.Add(time.Hour)))
		must(t, records.FillTold(ctx, tx, root.Key, root.Key, AudienceArchitect, "", []ToldVersion{
			{Step: DesignStepSpec, ArtifactID: "doc-spec", Version: 3},
		}, at.Add(time.Hour)))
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

func TestAFillOfAnEarlierDocumentDoesNotTellTheReplacement(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	root := issueFixture("LEGION-310")
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, root, root.Phase)
		must(t, records.PutGate(ctx, tx, DesignGate{Issue: root.Key, Step: DesignStepSpec, ArtifactID: "doc-b", LatestVersion: 2, ApprovedVersion: new(2)}))
		must(t, records.FillTold(ctx, tx, root.Key, root.Key, AudienceHolder, "", []ToldVersion{
			{Step: DesignStepSpec, ArtifactID: "doc-a", Version: 8},
		}, time.Now().UTC()))
		rows, err := records.TreeTold(ctx, tx, root.Key)
		must(t, err)
		if got, known := ToldRow(rows, root.Key, AudienceHolder, "").Took(DesignStepSpec); known {
			t.Errorf("after filling the earlier document's version 8, the replacement's version is known as %d; want it unknown", got)
		}
		must(t, records.FillTold(ctx, tx, root.Key, root.Key, AudienceHolder, "", []ToldVersion{
			{Step: DesignStepSpec, ArtifactID: "doc-b", Version: 1},
		}, time.Now().UTC()))
		rows, err = records.TreeTold(ctx, tx, root.Key)
		must(t, err)
		if got, known := ToldRow(rows, root.Key, AudienceHolder, "").Took(DesignStepSpec); !known || got != 1 {
			t.Errorf("after filling the replacement's version 1, it is %d (known %v); want 1", got, known)
		}
	})
}

// One reconcile of a tree's news stands queued at a time: a queue beside one that has not begun to
// run queues nothing, since that one reads the record when it runs, and a queue beside one a lane
// runs now queues another, since the running one may have read the record before the write.
func TestOneReconcileOfATreesNewsStandsQueued(t *testing.T) {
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

// A queue beside a reconcile on the backoff of a failed run queues none and leaves that backoff as
// it stands. The reconcile reads the record when it runs, so it carries the queue's news at its
// next attempt. Its backoff is what rides out a moment's fault of Dispatch over its bounded
// attempts (the daemon's designChangesAttempts), and a queue that made it due at once would spend
// those attempts on the fault.
func TestAQueueOfTheNewsLeavesTheWaitingReconcilesBackoff(t *testing.T) {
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

// A queue holds the reconcile it finds waiting until its writer's transaction ends, so no lane
// claims it before the write it stands for commits. A reconcile claimed between the two read the
// record before the write, found nothing owed and finished, and the write's news waited for the
// sweep.
func TestAReconcileAQueueFindsWaitingIsClaimedOnlyOnceItsWriterEnds(t *testing.T) {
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
	// The queue moves no row: only its read can hold the row.
	must(t, QueueDesignNews(ctx, records, writer, root.Key, now))
	claimHeldBy(t, st, id, "the writer whose queue found it waiting")
	must(t, writer.Commit(ctx))
	if claimed, err := claimRow(st, id); err != nil || !claimed {
		t.Fatalf("a lane's claim of reconcile %d once its writer committed = claimed %t, error %v; want it claimed", id, claimed, err)
	}
}

// A change set is recorded per pair of versions. A pair Dispatch could not answer is recorded
// unavailable with its reason, and a later read replaces it; a pair recorded read is final, since
// two stored versions never change, and a later failure leaves it as it stands. A set whose shape
// the table refuses is refused before the write, naming the pair.
func TestChangeSetsAreRecordedPerPairAndAReadOneIsFinal(t *testing.T) {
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

// A change set is read back as Dispatch answered it: an unchanged pair as unchanged, and each run
// of the text outside every section with the place Dispatch named it at, before the first section
// or after a named `##` section, kept in the sections column beside the `##` sections, which carry
// none. A run recorded with no place, as a Dispatch from before the place names it, reads back with
// none. The control is an ask-only pair, which is not unchanged. An unchanged set that is
// unavailable, or ask-only too, is refused before the write, naming the pair.
func TestAChangeSetKeepsWhetherItIsUnchangedAndWhereEachRunStands(t *testing.T) {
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

// A review history the reconcile could not read is recorded per question, apart from every
// version: a later failure of the same question replaces its reason and time, the read that answers
// clears it, and a clear of a question with nothing recorded deletes nothing. A row whose shape the
// table refuses, with no reason or of no version, is refused before the write, naming the question.
func TestAnUnreadReviewHistoryIsRecordedPerQuestionUntilItIsRead(t *testing.T) {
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

// A generation's clear takes what its holders took of the gate with the gate itself: an issue's
// told rows go with the generation, so the next generation's work takes its own baseline. A tree's
// clear takes every member's rows, and an issue's own clear takes its rows alone.
func TestClearGenerationTakesTheToldRowsWithTheGate(t *testing.T) {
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
			must(t, records.RaiseTold(ctx, tx, issue, AudienceHolder, "", raisedTo(map[DesignStep]int{DesignStepSpec: 3}, "doc-spec", ""), at))
		}
		must(t, records.RaiseTold(ctx, tx, root.Key, AudienceArchitect, "", raisedTo(map[DesignStep]int{DesignStepSpec: 3}, "doc-spec", ""), at))
		must(t, records.RaiseTold(ctx, tx, other.Key, AudienceHolder, "", raisedTo(map[DesignStep]int{DesignStepSpec: 1}, "doc-other", ""), at))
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

	// The clear runs forget over what it is owed before it deletes the gates; nothing is kept here,
	// so the forget has nothing to delete.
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

// A member's pull request has merged, for its news, only where its merge is the member's own: one
// that merged into another issue's branch (PullRequest.MergedIntoIssueBase) is no merge of the
// member, which stays where it stands, so the facts every reader of the tree's news reads
// (TreeNewsFacts) hold it unmerged and it is owed the version its holder has not taken. A member
// whose pull request merged into the default branch, the control, is merged and owed nothing
// (UntoldMerged), which is the one member the root architect's summary tells that merged work
// never moves back.
func TestTheNewsFactsReadAMergeIntoAnotherIssuesBranchAsNoMergeOfTheMember(t *testing.T) {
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
			must(t, records.RaiseTold(ctx, tx, issue, AudienceHolder, "", raisedTo(map[DesignStep]int{DesignStepSpec: 4}, "doc-spec", ""), at))
		}
		must(t, records.RaiseTold(ctx, tx, root.Key, AudienceArchitect, "", raisedTo(map[DesignStep]int{DesignStepSpec: 5}, "doc-spec", ""), at))
		intoRoot := pullRequest(stacked, 43, "legion/"+root.Key)
		intoRoot.MergedIntoIssueBase = true
		must(t, records.PutPullRequest(ctx, tx, intoRoot))
		must(t, records.PutPullRequest(ctx, tx, pullRequest(merged, 44, merged.DefaultBranch)))
	})
	var facts NewsFacts
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		facts, err = TreeNewsFacts(ctx, records, tx, []DesignStep{DesignStepSpec}, root.Key)
		must(t, err)
	})
	if want := map[string]bool{root.Key: false, stacked.Key: false, merged.Key: true}; !reflect.DeepEqual(facts.Merged, want) {
		t.Fatalf("the merged members of %s's tree = %v, want %v: a merge into another issue's branch is no merge of the member",
			root.Key, facts.Merged, want)
	}
	news := OwedNews(facts)
	if got := news.Untold[merged.Key]; got != UntoldMerged {
		t.Fatalf("why %s is owed nothing = %q, want %q: its own pull request merged", merged.Key, got, UntoldMerged)
	}
	if why, untold := news.Untold[stacked.Key]; untold {
		t.Fatalf("%s is owed nothing (%q), want it owed spec version 5: its pull request merged into another issue's branch", stacked.Key, why)
	}
	owed := false
	for _, member := range news.Members {
		owed = owed || member.Issue == stacked.Key && len(member.Items) == 1 && member.Items[0].Step == DesignStepSpec && member.Items[0].To == 5
	}
	if !owed {
		t.Fatalf("the news owed to %s's members = %+v, want %s owed spec version 5", root.Key, news.Members, stacked.Key)
	}
}
