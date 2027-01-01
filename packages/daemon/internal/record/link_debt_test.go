package record_test

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAnOwnRowLinkClaimUsesBothRecordedRevisions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := record.NewStore()
	const key = "LEGION-301"
	inTx(t, st, func(tx pgx.Tx) { seedAt(t, tx, issueFixture(key), phase.Implementing) })
	for _, tc := range []struct {
		name              string
		links, owed, read int64
		want              bool
	}{
		{"equal repairs a loss", 3, 3, 3, true},
		{"newer debt rejects an in-flight read", 3, 4, 3, false},
		{"newer links reject an older read", 4, 0, 3, false},
		{"a migrated record has no link cursor", 0, 0, 5, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inTx(t, st, func(tx pgx.Tx) {
				_, err := tx.Exec(ctx, `update issues set links_seq = $2, links_owed_seq = $3 where key = $1`, key, tc.links, tc.owed)
				must(t, err)
				ok, err := records.ClaimOwnRowLinks(ctx, tx, key, tc.read)
				must(t, err)
				if ok != tc.want {
					t.Fatalf("claim at %d from links %d and debt %d = %t, want %t", tc.read, tc.links, tc.owed, ok, tc.want)
				}
				got, err := records.Issue(ctx, tx, key)
				must(t, err)
				want := tc.links
				if tc.want {
					want = tc.read
				}
				if got.LinksSeq != want || got.LinksOwedSeq != tc.owed {
					t.Fatalf("claim left links %d and debt %d, want %d and %d", got.LinksSeq, got.LinksOwedSeq, want, tc.owed)
				}
			})
		})
	}
}

func TestLinkDebtOnlyRisesForARevisionTheRecordStillOwes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := record.NewStore()
	const key = "LEGION-301"
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issueFixture(key), phase.Implementing)
		_, err := tx.Exec(ctx, `update issues set links_seq = 2 where key = $1`, key)
		must(t, err)
		for _, tc := range []struct {
			rev  int64
			want bool
		}{{0, false}, {2, false}, {5, true}, {4, false}, {5, false}, {6, true}} {
			got, err := records.NoteLinksOwed(ctx, tx, key, tc.rev)
			must(t, err)
			if got != tc.want {
				t.Fatalf("note at %d raised debt=%t, want %t", tc.rev, got, tc.want)
			}
		}
		issue, err := records.Issue(ctx, tx, key)
		must(t, err)
		if issue.LinksSeq != 2 || issue.LinksOwedSeq != 6 {
			t.Fatalf("links=%d debt=%d, want 2 and 6", issue.LinksSeq, issue.LinksOwedSeq)
		}
		owed, err := records.LinksOwed(ctx, tx, issue.Project)
		must(t, err)
		if len(owed) != 1 || owed[0].Key != key || owed[0].Through != 6 {
			t.Fatalf("selected debt = %+v, want only %s at revision 6", owed, key)
		}
	})
}

func TestLegacyLinkTransferInvalidatesTheDisplacedProject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := record.NewStore()
	const old, next = "LEGION-301", "PEER-100"
	link := record.PullRequestLink{Repo: "Acme/Widgets", Number: 8}
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issueFixture(old), phase.Implementing)
		peer := issueFixture(next)
		peer.Project = "PEER"
		seedAt(t, tx, peer, phase.Implementing)
		must(t, records.ReplacePullRequestLinks(ctx, tx, old, []record.PullRequestLink{link}))
		_, err := tx.Exec(ctx, `update issues set links_seq = 3 where key = $1`, old)
		must(t, err)
	})
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.ReplacePullRequestLinks(ctx, tx, next, []record.PullRequestLink{link}))
	})
	inTx(t, st, func(tx pgx.Tx) {
		got, err := records.PullRequestLinkOf(ctx, tx, link.Repo, link.Number)
		must(t, err)
		if got == nil || got.Issue != next {
			t.Fatalf("legacy transfer owner = %+v, want %s", got, next)
		}
		var seq, owed int64
		must(t, tx.QueryRow(ctx, `select links_seq, links_owed_seq from issues where key = $1`, old).Scan(&seq, &owed))
		if seq != 0 || owed != 3 {
			t.Fatalf("displaced owner's link revision and debt = %d and %d, want 0 and 3", seq, owed)
		}
		mark := freedLinkReceipt(t, ctx, tx, "acme/widgets#8")
		if mark <= 0 {
			t.Fatalf("transfer free mark = %d, want a positive sequence", mark)
		}
	})
}

func TestFreeMarksAndReadTicketsUseOneOrderedSequence(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := record.NewStore()
	const key = "LEGION-301"
	link := record.PullRequestLink{Repo: "Acme/Widgets", Number: 8}
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issueFixture(key), phase.Implementing)
		var cacheSize int
		must(t, tx.QueryRow(ctx, `select cache_size from pg_sequences where schemaname = current_schema() and sequencename = 'outbox_id_seq'`).Scan(&cacheSize))
		if cacheSize != 1 {
			t.Fatalf("outbox id sequence cache = %d, want 1", cacheSize)
		}
		_, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ('dispatch', 'acme/widgets#8')`)
		must(t, err)
	})
	free := func() {
		inTx(t, st, func(tx pgx.Tx) {
			must(t, records.ReplacePullRequestLinks(ctx, tx, key, []record.PullRequestLink{link}))
		})
		inTx(t, st, func(tx pgx.Tx) { must(t, records.ReplacePullRequestLinks(ctx, tx, key, nil)) })
	}
	free()
	var first, ticket int64
	inTx(t, st, func(tx pgx.Tx) {
		first = freedLinkReceipt(t, ctx, tx, "acme/widgets#8")
		var err error
		ticket, err = records.LinkReadTicket(ctx, tx)
		must(t, err)
	})
	free()
	inTx(t, st, func(tx pgx.Tx) {
		second := freedLinkReceipt(t, ctx, tx, "acme/widgets#8")
		if first <= 0 || ticket <= first || second <= ticket {
			t.Fatalf("free marks %d and %d do not surround positive read ticket %d", first, second, ticket)
		}
		var mark *int64
		must(t, tx.QueryRow(ctx, `select link_freed_seq from processed_events where source = 'dispatch' and event_id = 'acme/widgets#8'`).Scan(&mark))
		if mark != nil {
			t.Fatalf("free receipt changed the Dispatch receipt to %d", *mark)
		}
	})
}

func freedLinkReceipt(t *testing.T, ctx context.Context, tx pgx.Tx, id string) int64 {
	t.Helper()
	var sequence int64
	must(t, tx.QueryRow(ctx, `select link_freed_seq from processed_events where source = 'pull-request-link-freed' and event_id = $1`, id).Scan(&sequence))
	return sequence
}

func TestOwnLinkReplacementSeesAFreeCommittedWhileItsInsertWaited(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := record.NewStore()
	const requester, holder = "LEGION-301", "LEGION-302"
	link := record.PullRequestLink{Repo: "acme/widgets", Number: 8}
	old := record.PullRequestLink{Repo: "acme/widgets", Number: 9}
	var ticket int64
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issueFixture(requester), phase.Implementing)
		seedAt(t, tx, issueFixture(holder), phase.Implementing)
		must(t, records.ReplacePullRequestLinks(ctx, tx, requester, []record.PullRequestLink{old}))
		must(t, records.ReplacePullRequestLinks(ctx, tx, holder, []record.PullRequestLink{link}))
		var err error
		ticket, err = records.LinkReadTicket(ctx, tx)
		must(t, err)
	})
	free, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	defer free.Rollback(ctx)
	must(t, records.ReplacePullRequestLinks(ctx, free, holder, nil))
	var blockingPID int
	must(t, free.QueryRow(ctx, `select pg_backend_pid()`).Scan(&blockingPID))
	attempt, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	defer attempt.Rollback(ctx)
	var insertingPID int
	must(t, attempt.QueryRow(ctx, `select pg_backend_pid()`).Scan(&insertingPID))
	raised, err := records.NoteLinksOwed(ctx, attempt, requester, 3)
	must(t, err)
	if !raised {
		t.Fatal("the requester owes no revision before the insert")
	}
	save, err := attempt.Begin(ctx)
	must(t, err)
	defer save.Rollback(ctx)
	claimed, err := records.ClaimOwnRowLinks(ctx, save, requester, 3)
	must(t, err)
	if !claimed {
		t.Fatal("claim could not reach the insert")
	}
	type result struct {
		write record.OwnLinkWrite
		err   error
	}
	done := make(chan result, 1)
	go func() {
		write, err := records.ReplaceOwnPullRequestLinks(ctx, save, requester, []record.PullRequestLink{link}, nil, ticket)
		done <- result{write, err}
	}()
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "the requester to wait inside the association insert", func() bool {
		var waiting bool
		must(t, st.Pool().QueryRow(ctx, `select exists(select 1 from pg_stat_activity
			where pid = $1 and $2::int = any(pg_blocking_pids(pid)) and query like '%insert into pull_request_links%')`,
			insertingPID, blockingPID).Scan(&waiting))
		return waiting
	})
	must(t, free.Commit(ctx))
	finished := testwait.Receive(t, "the association insert and its post-insert check", done)
	must(t, finished.err)
	if len(finished.write.Held) != 0 || len(finished.write.Freed) != 1 || finished.write.Freed[0].Repo != link.Repo || finished.write.Freed[0].Number != link.Number {
		t.Errorf("write saw held=%+v and freed=%+v, want the newly freed link", finished.write.Held, finished.write.Freed)
	}
	if len(finished.write.Held)+len(finished.write.Freed) == 0 {
		must(t, save.Commit(ctx))
	} else {
		must(t, save.Rollback(ctx))
	}
	must(t, attempt.Commit(ctx))
	inTx(t, st, func(tx pgx.Tx) {
		links, err := records.PullRequestLinksOf(ctx, tx, requester)
		must(t, err)
		if !reflect.DeepEqual(links, []record.PullRequestLink{{Issue: requester, Repo: old.Repo, Number: old.Number}}) {
			t.Errorf("after the free and stale insert the requester holds %+v, want its original link", links)
		}
		row, err := records.Issue(ctx, tx, requester)
		must(t, err)
		if row.LinksSeq != 0 || row.LinksOwedSeq != 3 {
			t.Errorf("after the rejected write link revision and debt are %d and %d, want 0 and 3", row.LinksSeq, row.LinksOwedSeq)
		}
	})
}

func TestOwnLinkReplacementRefusesRepeatableRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, testpg.Clone(t, "legion_record_test"))
	must(t, err)
	defer conn.Close(ctx)
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	must(t, err)
	defer tx.Rollback(ctx)
	if _, err := record.NewStore().ReplaceOwnPullRequestLinks(ctx, tx, "LEGION-301", nil, nil, 1); err == nil || !strings.Contains(err.Error(), "requires read committed") {
		t.Fatalf("repeatable read returned %v, want the post-insert check to require read committed", err)
	}
}
