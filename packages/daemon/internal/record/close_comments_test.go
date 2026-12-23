package record

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// closeCommentIssue writes the issue a close comment row names, which the table refers to.
func closeCommentIssue(t *testing.T, st *store.Store, key string) {
	t.Helper()
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(context.Background(), `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, $1, 'LEGION', 'closes task pull requests', 'merging', 1, 'in_progress', 'A', 1)`, key)
		must(t, err)
	})
}

// A close comment is sent once: the first admit of its key answers Send with the attempt's time as
// Postgres stored it, and every admit after it, while no outcome is recorded, answers Unresolved
// with that same time, so the caller reads before it sends again. A reattempt moves that time only
// from the time it names. Once the comment is recorded, every admit answers Posted, also of a later
// close of the same pull request with the same comment. An attempt cleared after a refusal admits
// a send again.
func TestAdmitCloseCommentSendsOnceThenReadsFirst(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	closeCommentIssue(t, st, "LEGION-1")
	comment := NewCloseComment("LEGION-1", "acme/widgets", 1, "Merged in #2.")
	t0 := time.Date(2026, 12, 20, 6, 0, 0, 123456789, time.UTC)
	admit := func(c CloseComment, now time.Time) (CloseCommentState, time.Time) {
		t.Helper()
		var admitted CloseCommentAdmission
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			admitted, err = records.AdmitCloseComment(ctx, tx, c, now)
			must(t, err)
		})
		if admitted.Marker != c.Key[:16] {
			t.Fatalf("the admit of %s answered the marker %q, want the key's first 16 digits", c.Key, admitted.Marker)
		}
		return admitted.State, admitted.Attempted
	}

	state, attempted := admit(comment, t0)
	if state != CloseCommentSend || !attempted.Equal(t0.Truncate(time.Microsecond)) {
		t.Fatalf("the first admit = %v at %v, want Send at %v, the time as Postgres stores it", state, attempted, t0.Truncate(time.Microsecond))
	}
	if state, again := admit(comment, t0.Add(time.Minute)); state != CloseCommentUnresolved || !again.Equal(attempted) {
		t.Fatalf("an admit while the first has no outcome = %v at %v, want Unresolved at %v", state, again, attempted)
	}
	inTx(t, st, func(tx pgx.Tx) {
		if _, moved, err := records.ReattemptCloseComment(ctx, tx, comment.Key, attempted.Add(time.Second), t0.Add(4*time.Minute)); err != nil || moved {
			t.Fatalf("a reattempt from a time the row does not hold = %t, %v; want it refused", moved, err)
		}
		moved, ok, err := records.ReattemptCloseComment(ctx, tx, comment.Key, attempted, t0.Add(4*time.Minute))
		if err != nil || !ok || !moved.Equal(t0.Add(4*time.Minute).Truncate(time.Microsecond)) {
			t.Fatalf("a reattempt from the time the row holds = %v, %t, %v; want it moved to %v", moved, ok, err, t0.Add(4*time.Minute))
		}
		attempted = moved
	})
	if state, again := admit(comment, t0.Add(5*time.Minute)); state != CloseCommentUnresolved || !again.Equal(attempted) {
		t.Fatalf("an admit after the reattempt = %v at %v, want Unresolved at %v", state, again, attempted)
	}
	inTx(t, st, func(tx pgx.Tx) { must(t, records.RecordCloseComment(ctx, tx, comment.Key, 42, t0.Add(6*time.Minute))) })
	for _, at := range []time.Duration{7 * time.Minute, 24 * time.Hour} {
		if state, _ := admit(comment, t0.Add(at)); state != CloseCommentPosted {
			t.Fatalf("an admit %v after the first, once the comment is recorded = %v, want Posted", at, state)
		}
	}

	refused := NewCloseComment("LEGION-1", "acme/widgets", 1, "Task b was removed from the plan.")
	state, attempted = admit(refused, t0)
	if state != CloseCommentSend {
		t.Fatalf("the first admit of another comment = %v, want Send", state)
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.ClearCloseCommentAttempt(ctx, tx, refused.Key, attempted.Add(time.Second)))
	})
	if state, _ := admit(refused, t0.Add(time.Second)); state != CloseCommentUnresolved {
		t.Fatalf("an admit after a clear from a time the row does not hold = %v, want Unresolved", state)
	}
	inTx(t, st, func(tx pgx.Tx) { must(t, records.ClearCloseCommentAttempt(ctx, tx, refused.Key, attempted)) })
	if state, _ := admit(refused, t0.Add(2*time.Second)); state != CloseCommentSend {
		t.Fatalf("an admit after the refused attempt was cleared = %v, want Send", state)
	}
}

// Two runs that admit one key whose attempt was cleared at once send it once: transaction A admits
// and holds the row, B admits on another connection and waits for A's lock, A commits, and B reads
// A's attempt. The fault it catches is an admit that takes a row whose attempt another run set.
func TestTwoAdmitsOfOneClearedKeyAdmitOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	closeCommentIssue(t, st, "LEGION-1")
	comment := NewCloseComment("LEGION-1", "acme/widgets", 1, "Merged in #2.")
	t0 := time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		admitted, err := records.AdmitCloseComment(ctx, tx, comment, t0)
		must(t, err)
		must(t, records.ClearCloseCommentAttempt(ctx, tx, comment.Key, admitted.Attempted))
	})

	a, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin A: %v", err)
	}
	defer func() { _ = a.Rollback(ctx) }()
	firstAdmit, err := records.AdmitCloseComment(ctx, a, comment, t0.Add(time.Minute))
	if err != nil {
		t.Fatalf("A's admit: %v", err)
	}
	first := firstAdmit.State
	type admitted struct {
		state CloseCommentState
		err   error
	}
	second := make(chan admitted, 1)
	go func() {
		var state CloseCommentState
		err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			admitted, err := records.AdmitCloseComment(ctx, tx, comment, t0.Add(2*time.Minute))
			state = admitted.State
			return err
		})
		second <- admitted{state, err}
	}()
	var b admitted
	returned := false
	testwait.Eventually(t, "B's admit to wait for A's lock on the row, or to return", func() bool {
		select {
		case b = <-second:
			returned = true
			return true
		default:
		}
		var waiting int
		err := st.Pool().QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting).Scan(&waiting)
		return err == nil && waiting > 0
	})
	if returned {
		t.Fatalf("B's admit answered %v, %v before A committed, want it to wait for A's lock on the row", b.state, b.err)
	}
	if err := a.Commit(ctx); err != nil {
		t.Fatalf("commit A: %v", err)
	}
	b = testwait.Receive(t, "B's admit once A committed", second)
	if b.err != nil {
		t.Fatalf("B's admit: %v", b.err)
	}
	sends := 0
	for _, state := range []CloseCommentState{first, b.state} {
		if state == CloseCommentSend {
			sends++
		}
	}
	if sends != 1 || b.state != CloseCommentUnresolved {
		t.Fatalf("A admitted %v and B %v, want one Send, and B Unresolved behind A's attempt", first, b.state)
	}
}

// A close comment's key is the operation's (its target, its method and its body's digest), which a
// later release reads rows by, so its form never changes: the literal is the key this release
// wrote, and a repository's case changes nothing.
func TestCloseCommentKeyIsStable(t *testing.T) {
	t.Parallel()
	const want = "2b36ee61512d4f598c2a5f31bcd86c813e54e08e4747d174148ad52d90ab8e6d"
	if got := CloseCommentKey("Acme/Widgets", 2, "Merged in #3."); got != want {
		t.Errorf("CloseCommentKey(Acme/Widgets, 2, Merged in #3.) = %s, want %s", got, want)
	}
	if got := CloseCommentKey("acme/widgets", 2, "Merged in #3."); got != want {
		t.Errorf("CloseCommentKey(acme/widgets, 2, Merged in #3.) = %s, want %s", got, want)
	}
	if other := CloseCommentKey("acme/widgets", 3, "Merged in #3."); other == want {
		t.Errorf("the key of #3 = the key of #2, want each pull request its own")
	}
}

// A rename of the repository moves each close comment of the issue onto the new name, its key made
// again of it, so a close after the rename, which names the repository by its new name, finds the
// comment it wrote before as written and writes none again; the row keeps the marker the comment
// was sent with. #4's comment was written under the old name in another spelling. #5's was written
// under the old name too, and a close under the new name already keeps it, unresolved: the rename
// keeps that row, the one later closes read, and drops the old one. Another issue's comment on the
// old name is left as it is. The control: the keys of one comment under the two names differ, so
// with no rename the close after it would write again.
func TestARenameKeepsAWrittenCloseCommentWritten(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const from, to = "sjawhar/legion", "cybermonklabs/legion"
	closeCommentIssue(t, st, "LEGION-1")
	closeCommentIssue(t, st, "LEGION-2")
	t0 := time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)
	posted := func(c CloseComment) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			admitted, err := records.AdmitCloseComment(ctx, tx, c, t0)
			state := admitted.State
			must(t, err)
			if state != CloseCommentSend {
				t.Fatalf("the first admit of %s#%d = %v, want Send", c.Repo, c.Number, state)
			}
			must(t, records.RecordCloseComment(ctx, tx, c.Key, 42, t0))
		})
	}
	posted(NewCloseComment("LEGION-1", "Sjawhar/Legion", 4, "Merged in #2."))
	posted(NewCloseComment("LEGION-1", from, 5, "Merged in #2."))
	posted(NewCloseComment("LEGION-2", from, 6, "Merged in #2."))
	inTx(t, st, func(tx pgx.Tx) {
		admitted, err := records.AdmitCloseComment(ctx, tx, NewCloseComment("LEGION-1", to, 5, "Merged in #2."), t0)
		state := admitted.State
		must(t, err)
		if state != CloseCommentSend {
			t.Fatalf("the admit of #5 under %s before the rename = %v, want Send", to, state)
		}
	})
	if CloseCommentKey(from, 4, "Merged in #2.") == CloseCommentKey(to, 4, "Merged in #2.") {
		t.Fatalf("the key of one comment under %s and %s is one key, want two", from, to)
	}

	inTx(t, st, func(tx pgx.Tx) {
		candidates, err := RenameCandidates(ctx, tx, "LEGION", from, []string{"LEGION-1"})
		must(t, err)
		if len(candidates) != 1 || candidates[0].Rows[RenameTableCloseComments] != 2 {
			t.Fatalf("the rename candidates of LEGION-1 = %+v, want its two close comments on %s", candidates, from)
		}
		written, err := RenameIssueRepository(ctx, tx, "LEGION-1", from, to)
		must(t, err)
		if written.Rows[RenameTableCloseComments] != 2 {
			t.Fatalf("the rename wrote %d close comments, want 2", written.Rows[RenameTableCloseComments])
		}
	})

	inTx(t, st, func(tx pgx.Tx) {
		for _, tc := range []struct {
			comment CloseComment
			want    CloseCommentState
			marker  string
		}{
			{NewCloseComment("LEGION-1", to, 4, "Merged in #2."), CloseCommentPosted, CloseCommentKey("Sjawhar/Legion", 4, "Merged in #2.")[:16]},
			{NewCloseComment("LEGION-1", to, 5, "Merged in #2."), CloseCommentUnresolved, CloseCommentKey(to, 5, "Merged in #2.")[:16]},
			{NewCloseComment("LEGION-2", from, 6, "Merged in #2."), CloseCommentPosted, CloseCommentKey(from, 6, "Merged in #2.")[:16]},
		} {
			admitted, err := records.AdmitCloseComment(ctx, tx, tc.comment, t0.Add(time.Hour))
			must(t, err)
			if admitted.State != tc.want || admitted.Marker != tc.marker {
				t.Errorf("the admit of %s#%d of %s after the rename = %v with the marker %s, want %v with %s",
					tc.comment.Repo, tc.comment.Number, tc.comment.Issue, admitted.State, admitted.Marker, tc.want, tc.marker)
			}
		}
		var rows []string
		got, err := tx.Query(ctx, `select issue || ' ' || repo || ' #' || number from close_comments order by issue, number, repo`)
		must(t, err)
		rows, err = pgx.CollectRows(got, pgx.RowTo[string])
		must(t, err)
		if want := []string{"LEGION-1 " + to + " #4", "LEGION-1 " + to + " #5", "LEGION-2 " + from + " #6"}; !slices.Equal(rows, want) {
			t.Errorf("the close comments after the rename = %q, want %q", rows, want)
		}
	})
}
