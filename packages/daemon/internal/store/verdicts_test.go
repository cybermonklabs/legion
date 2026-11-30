package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// N9: an outside pull request's current head is its newest sighting by GitHub's own clock of the
// pull request's last change, the event's updated_at, and not by the order the daemon recorded the
// sightings in: a synchronize delivered late, older than the sighting before it, does not take the
// head back. A sighting that carries no clock sorts as the oldest, and two of one clock are ordered
// as they were recorded.
func TestTheOutsidePullRequestsHeadIsItsNewestSightingByGitHubsClock(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	widgets := ghrepo.MustParse("acme/widgets")
	at := time.Date(2026, 11, 22, 18, 0, 0, 0, time.UTC)
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, sighted := range []OutsidePullRequest{
			{Number: 42, Head: "h2", UpdatedAt: at.Add(2 * time.Minute)},
			{Number: 42, Head: "h1", UpdatedAt: at.Add(time.Minute)},
			{Number: 42, Head: "h0"},
			{Number: 43, Head: "t1", UpdatedAt: at},
			{Number: 43, Head: "t2", UpdatedAt: at},
			{Number: 44, Head: "u1"},
			{Number: 44, Head: "u2"},
		} {
			sighted.Repository, sighted.RecordedAt = widgets, at.Add(10*time.Minute)
			if _, err := RecordOutsidePullRequestTx(ctx, tx, sighted); err != nil {
				return err
			}
		}
		for number, want := range map[int]OutsidePullRequest{
			42: {Head: "h2", UpdatedAt: at.Add(2 * time.Minute)},
			43: {Head: "t2", UpdatedAt: at},
			44: {Head: "u2"},
		} {
			pr, found, err := OutsidePullRequestTx(ctx, tx, widgets, number)
			if err != nil {
				return err
			}
			if !found || pr.Head != want.Head || !pr.UpdatedAt.Equal(want.UpdatedAt) {
				t.Errorf("the outside pull request %d reads %+v (found %v), want it at %s, of GitHub's clock %v", number, pr, found, want.Head, want.UpdatedAt)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("the store: %v", err)
	}
}

// The outside pull requests at a head are those whose newest sighting by GitHub's clock stands
// there open: one that moved on, or closed, since it was sighted there is not among them, one that
// reopened there is, and one sighted late at an older head is still at its newest. The open ones
// of a repository are each whose newest sighting is open, wherever it stands. Each reads with
// whether its head is a fork's, and another repository's at the same head is none of them.
func TestTheOutsidePullRequestsAtAHeadAreTheOpenOnesStandingThere(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	widgets, gadgets := ghrepo.MustParse("acme/widgets"), ghrepo.MustParse("acme/gadgets")
	at := time.Date(2026, 11, 22, 18, 0, 0, 0, time.UTC)
	minute := func(n int) time.Time { return at.Add(time.Duration(n) * time.Minute) }
	numbers := func(sighted []OutsidePullRequest) map[int]bool {
		read := map[int]bool{}
		for _, pr := range sighted {
			read[pr.Number] = pr.Fork
		}
		return read
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, sighted := range []OutsidePullRequest{
			{Repository: widgets, Number: 50, Head: "h", Fork: true, UpdatedAt: minute(1)},
			{Repository: widgets, Number: 51, Head: "h", UpdatedAt: minute(1)},
			{Repository: widgets, Number: 51, Head: "h2", UpdatedAt: minute(2)},
			{Repository: widgets, Number: 52, Head: "h", Fork: true, UpdatedAt: minute(1)},
			{Repository: widgets, Number: 52, Head: "h", Fork: true, Closed: true, UpdatedAt: minute(2)},
			{Repository: widgets, Number: 53, Head: "h", UpdatedAt: minute(1)},
			{Repository: widgets, Number: 53, Head: "h", Closed: true, UpdatedAt: minute(2)},
			{Repository: widgets, Number: 53, Head: "h", UpdatedAt: minute(3)},
			{Repository: widgets, Number: 54, Head: "h", UpdatedAt: minute(2)},
			{Repository: widgets, Number: 54, Head: "h0", UpdatedAt: minute(1)},
			{Repository: gadgets, Number: 60, Head: "h", Fork: true, UpdatedAt: minute(1)},
		} {
			sighted.RecordedAt = minute(10)
			if _, err := RecordOutsidePullRequestTx(ctx, tx, sighted); err != nil {
				return err
			}
		}
		atHead, err := OutsidePullRequestsAtTx(ctx, tx, ghrepo.MustParse("Acme/Widgets"), "h")
		if err != nil {
			return err
		}
		if got, want := numbers(atHead), map[int]bool{50: true, 53: false, 54: false}; !reflect.DeepEqual(got, want) {
			t.Errorf("the outside pull requests at h read %v (number: fork), want %v", got, want)
		}
		open, err := OpenOutsidePullRequestsTx(ctx, tx, widgets)
		if err != nil {
			return err
		}
		if got, want := numbers(open), map[int]bool{50: true, 51: false, 53: false, 54: false}; !reflect.DeepEqual(got, want) {
			t.Errorf("the open outside pull requests read %v (number: fork), want %v", got, want)
		}
		if pr, found, err := OutsidePullRequestTx(ctx, tx, widgets, 52); err != nil || !found || !pr.Closed || !pr.Fork || pr.Head != "h" {
			t.Errorf("the outside pull request 52 reads %+v (found %v, %v), want its closing at h, a fork's", pr, found, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("the store: %v", err)
	}
}

// The five tables of the daemon's writes of legion-verdict (migration 20261129230834_verdicts) keep
// what the store writes in them. Each row written through the store's write reads back through
// its read with every field as it was written, the id the write answered and the repository's own
// spelling included. A read keyed on a pull request, a pull request's head or a repository's head
// answers that key's rows and no other's, whatever case the repository is spelled in, since GitHub
// spells a repository as its owner does: the rows written last, and so the newest of all, each
// differ from a key read below in one part of the key alone. The reads of the newest row answer
// the later of two rows of their key, a refusal over an approval among them, and every other read
// answers each row of its key in the order the rows were written: each later row of a key carries
// an earlier time, so the order is the rows' ids and never their times. A key no row holds reads
// as none. A review GitHub gave no submission time is stored with none, a null.
func TestTheVerdictTablesRoundTrip(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	widgets := ghrepo.MustParse("Acme/Widgets")
	gadgets := ghrepo.MustParse("acme/gadgets")
	spelledOtherwise := ghrepo.MustParse("acme/WIDGETS")
	at := time.Date(2026, 11, 20, 18, 55, 21, 123456000, time.UTC)
	minute := func(n int) time.Time { return at.Add(time.Duration(n) * time.Minute) }

	firstHead := OutsidePullRequest{Repository: widgets, Number: 42, Head: "h1", RecordedAt: minute(1)}
	movedHead := OutsidePullRequest{Repository: widgets, Number: 42, Head: "h2", Fork: true, RecordedAt: minute(0)}
	approval := VerdictReview{Repository: widgets, Number: 42, GitHubID: 5001, Head: "h2", Author: "a-writer",
		AuthorCanWrite: true, State: "approved", SubmittedAt: minute(3), RecordedAt: minute(4)}
	ciRefusal := VerdictReview{Repository: widgets, Number: 42, GitHubID: 5002, Head: "h2", Author: "example-ci-review[bot]",
		State: "changes_requested", RecordedAt: minute(2)}
	firstNamed := SideReviewer{Repository: widgets, Number: 42, Head: "h2", Session: "ses-first", RecordedAt: minute(6)}
	namedAgain := SideReviewer{Repository: widgets, Number: 42, Head: "h2", Session: "ses-second", RecordedAt: minute(5)}
	sideApproval := Verdict{Repository: widgets, Number: 42, Head: "h2", Verdict: VerdictApprove, Session: "ses-second",
		RecordedAt: minute(9)}
	sideRefusal := Verdict{Repository: widgets, Number: 42, Head: "h2", Verdict: VerdictChanges, Session: "ses-second",
		RecordedAt: minute(8)}
	ownRun := VerdictWrite{Repository: widgets, Head: "h2", Kind: VerdictWriteCheckRun, GitHubID: 900001,
		Conclusion: VerdictConclusionSuccess, WrittenAt: minute(11)}
	overForeignStatus := VerdictWrite{Repository: widgets, Head: "h2", Kind: VerdictWriteStatus, GitHubID: 900002, NodeID: "SC_kwDOAToIks8AAAAOAdQl1w",
		Conclusion: VerdictConclusionFailure, ForeignID: 700001, WrittenAt: minute(10)}

	written := func(id int64, err error) int64 {
		t.Helper()
		if err != nil {
			t.Fatalf("write a row of the verdict tables: %v", err)
		}
		return id
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		firstHead.ID = written(RecordOutsidePullRequestTx(ctx, tx, firstHead))
		movedHead.ID = written(RecordOutsidePullRequestTx(ctx, tx, movedHead))
		approval.ID = written(RecordVerdictReviewTx(ctx, tx, approval))
		ciRefusal.ID = written(RecordVerdictReviewTx(ctx, tx, ciRefusal))
		firstNamed.ID = written(RecordSideReviewerTx(ctx, tx, firstNamed))
		namedAgain.ID = written(RecordSideReviewerTx(ctx, tx, namedAgain))
		sideApproval.ID = written(RecordVerdictTx(ctx, tx, sideApproval))
		sideRefusal.ID = written(RecordVerdictTx(ctx, tx, sideRefusal))
		ownRun.ID = written(RecordVerdictWriteTx(ctx, tx, ownRun))
		overForeignStatus.ID = written(RecordVerdictWriteTx(ctx, tx, overForeignStatus))

		// Each differs from a key read below in its repository, its number or its head alone.
		for _, pr := range []OutsidePullRequest{
			{Repository: gadgets, Number: 42, Head: "h2", RecordedAt: minute(-1)},
			{Repository: widgets, Number: 43, Head: "h2", RecordedAt: minute(-1)},
		} {
			written(RecordOutsidePullRequestTx(ctx, tx, pr))
		}
		for _, r := range []VerdictReview{
			{Repository: gadgets, Number: 42, GitHubID: 5003, Head: "h2", State: "approved", RecordedAt: minute(-1)},
			{Repository: widgets, Number: 43, GitHubID: 5004, Head: "h2", State: "approved", RecordedAt: minute(-1)},
		} {
			written(RecordVerdictReviewTx(ctx, tx, r))
		}
		for _, n := range []SideReviewer{
			{Repository: gadgets, Number: 42, Head: "h2", Session: "ses-gadgets", RecordedAt: minute(-1)},
			{Repository: widgets, Number: 43, Head: "h2", Session: "ses-43", RecordedAt: minute(-1)},
			{Repository: widgets, Number: 42, Head: "h1", Session: "ses-h1", RecordedAt: minute(-1)},
		} {
			written(RecordSideReviewerTx(ctx, tx, n))
		}
		for _, v := range []Verdict{
			{Repository: gadgets, Number: 42, Head: "h2", Verdict: VerdictChanges, Session: "ses-gadgets", RecordedAt: minute(-1)},
			{Repository: widgets, Number: 43, Head: "h2", Verdict: VerdictChanges, Session: "ses-43", RecordedAt: minute(-1)},
			{Repository: widgets, Number: 42, Head: "h1", Verdict: VerdictChanges, Session: "ses-h1", RecordedAt: minute(-1)},
		} {
			written(RecordVerdictTx(ctx, tx, v))
		}
		for _, w := range []VerdictWrite{
			{Repository: gadgets, Head: "h2", Kind: VerdictWriteCheckRun, GitHubID: 900003, Conclusion: VerdictConclusionSuccess, WrittenAt: minute(-1)},
			{Repository: widgets, Head: "h1", Kind: VerdictWriteCheckRun, GitHubID: 900004, Conclusion: VerdictConclusionFailure, WrittenAt: minute(-1)},
		} {
			written(RecordVerdictWriteTx(ctx, tx, w))
		}
		return nil
	}); err != nil {
		t.Fatalf("write the rows of the verdict tables: %v", err)
	}
	// A later write of a key appends a row of its own: it never takes the earlier row's place.
	for _, ids := range [][2]int64{{firstHead.ID, movedHead.ID}, {firstNamed.ID, namedAgain.ID}, {sideApproval.ID, sideRefusal.ID}} {
		if ids[0] >= ids[1] {
			t.Fatalf("a later row of one key was written as row %d after row %d, want a row of its own with a higher id", ids[1], ids[0])
		}
	}

	// pgx reads a timestamptz back in the local zone, and one moment in two zones is two values to
	// reflect.DeepEqual, so each time read is put back in UTC, as the rows were written, before
	// the compare.
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		pr, ok, err := OutsidePullRequestTx(ctx, tx, spelledOtherwise, 42)
		if err != nil {
			return err
		}
		pr.RecordedAt = pr.RecordedAt.UTC()
		if !ok || !reflect.DeepEqual(pr, movedHead) {
			t.Errorf("the outside pull request %s#42 reads %+v (found %v), want the newer of its two rows, %+v", spelledOtherwise, pr, ok, movedHead)
		}
		if pr, ok, err := OutsidePullRequestTx(ctx, tx, widgets, 44); err != nil || ok {
			t.Errorf("the outside pull request %s#44, which no row records, reads %+v (found %v, %v), want none", widgets, pr, ok, err)
		}

		reviews, err := VerdictReviewsTx(ctx, tx, spelledOtherwise, 42)
		if err != nil {
			return err
		}
		for i := range reviews {
			reviews[i].SubmittedAt = reviews[i].SubmittedAt.UTC()
			reviews[i].RecordedAt = reviews[i].RecordedAt.UTC()
		}
		if want := []VerdictReview{approval, ciRefusal}; !reflect.DeepEqual(reviews, want) {
			t.Errorf("the reviews of %s#42 read %+v, want its two rows, oldest first: %+v", spelledOtherwise, reviews, want)
		}
		for review, wantNull := range map[int64]bool{approval.ID: false, ciRefusal.ID: true} {
			var null bool
			if err := tx.QueryRow(ctx, `select submitted_at is null from verdict_reviews where id = $1`, review).Scan(&null); err != nil {
				return err
			}
			if null != wantNull {
				t.Errorf("the review row %d holds a null submission time: %v, want %v", review, null, wantNull)
			}
		}

		named, ok, err := SideReviewerTx(ctx, tx, spelledOtherwise, 42, "h2")
		if err != nil {
			return err
		}
		named.RecordedAt = named.RecordedAt.UTC()
		if !ok || !reflect.DeepEqual(named, namedAgain) {
			t.Errorf("the side reviewer of %s#42 at h2 reads %+v (found %v), want the later of its two namings, %+v", spelledOtherwise, named, ok, namedAgain)
		}

		// The newest verdict at a head is its newest row: the side reviewer's later refusal at h2.
		for _, want := range []Verdict{sideRefusal} {
			got, ok, err := VerdictTx(ctx, tx, spelledOtherwise, want.Number, want.Head)
			if err != nil {
				return err
			}
			got.RecordedAt = got.RecordedAt.UTC()
			if !ok || !reflect.DeepEqual(got, want) {
				t.Errorf("the verdict on %s#%d at %s reads %+v (found %v), want the newest of its rows, %+v",
					spelledOtherwise, want.Number, want.Head, got, ok, want)
			}
		}

		writes, err := VerdictWritesTx(ctx, tx, spelledOtherwise, "h2")
		if err != nil {
			return err
		}
		for i := range writes {
			writes[i].WrittenAt = writes[i].WrittenAt.UTC()
		}
		if want := []VerdictWrite{ownRun, overForeignStatus}; !reflect.DeepEqual(writes, want) {
			t.Errorf("the writes of legion-verdict on %s at h2 read %+v, want its two rows, oldest first: %+v", spelledOtherwise, writes, want)
		}

		if named, ok, err := SideReviewerTx(ctx, tx, widgets, 42, "h9"); err != nil || ok {
			t.Errorf("the side reviewer of %s#42 at h9, which no row names, reads %+v (found %v, %v), want none", widgets, named, ok, err)
		}
		if v, ok, err := VerdictTx(ctx, tx, widgets, 42, "h9"); err != nil || ok {
			t.Errorf("the verdict on %s#42 at h9, which no row records, reads %+v (found %v, %v), want none", widgets, v, ok, err)
		}
		if reviews, err := VerdictReviewsTx(ctx, tx, widgets, 44); err != nil || len(reviews) != 0 {
			t.Errorf("the reviews of %s#44, which no row records, read %+v (%v), want none", widgets, reviews, err)
		}
		if writes, err := VerdictWritesTx(ctx, tx, widgets, "h9"); err != nil || len(writes) != 0 {
			t.Errorf("the writes of legion-verdict on %s at h9, which no row records, read %+v (%v), want none", widgets, writes, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the rows of the verdict tables: %v", err)
	}
}

// The verdict tables keep the shape their migration gives them (20261129230834_verdicts): no table
// holds a key, a check or another constraint, none has a unique index, and every column a row must
// fill has a default. A daemon build from before them then runs on them however it inserts. The
// five tables and their columns are counted first, so a catalog read that finds none of them fails
// rather than reading as a pass.
func TestTheVerdictTablesHoldNoConstraintAndNoUniqueIndex(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	tables := []string{"outside_pull_requests", "verdict_reviews", "side_reviewers", "verdicts", "verdict_writes"}
	const relations = `select c.oid from pg_class c where c.relname = any($1) and c.relnamespace = current_schema()::regnamespace`
	var found, columns int
	if err := st.Pool().QueryRow(ctx, `select count(*), (select count(*) from pg_attribute
		where attrelid in (`+relations+`) and attnum > 0 and not attisdropped)
		from (`+relations+`) r`, tables).Scan(&found, &columns); err != nil {
		t.Fatalf("count the verdict tables: %v", err)
	}
	if found != len(tables) || columns == 0 {
		t.Fatalf("the catalog holds %d of the %d verdict tables, with %d columns: the reads below would see nothing", found, len(tables), columns)
	}
	for _, check := range []struct{ what, sql string }{
		// Postgres 18 records each column's not null as a constraint of kind n; a default fills it.
		{"constraint", `select conrelid::regclass || ' ' || conname from pg_constraint
			where conrelid in (` + relations + `) and contype <> 'n' order by 1`},
		{"unique index", `select indexrelid::regclass::text from pg_index
			where indrelid in (` + relations + `) and indisunique order by 1`},
		{"column a row must fill with no default", `select attrelid::regclass || '.' || attname from pg_attribute
			where attrelid in (` + relations + `) and attnum > 0 and not attisdropped and attnotnull and not atthasdef order by 1`},
	} {
		rows, err := st.Pool().Query(ctx, check.sql, tables)
		if err != nil {
			t.Fatalf("read each %s of the verdict tables: %v", check.what, err)
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read each %s of the verdict tables: %v", check.what, err)
		}
		if len(names) > 0 {
			t.Errorf("the verdict tables hold a %s: %v, want none", check.what, names)
		}
	}
}

// A write of the verdict tables refuses a row that leaves out what the row is about, or that
// carries a word the table's reader does not know: the tables hold no constraint of their own
// (20261129230834_verdicts says why), so the write's own refusal is what keeps such a row out. A
// write that let one through records it, and the test names the row it wrote.
func TestTheVerdictTableWritesRefuseAnIncompleteRow(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	widgets := ghrepo.MustParse("acme/widgets")
	at := time.Date(2026, 11, 20, 18, 55, 21, 0, time.UTC)
	pr := OutsidePullRequest{Repository: widgets, Number: 42, Head: "h1", RecordedAt: at}
	review := VerdictReview{Repository: widgets, Number: 42, Head: "h1", State: "approved", RecordedAt: at}
	named := SideReviewer{Repository: widgets, Number: 42, Head: "h1", Session: "ses-side", RecordedAt: at}
	verdict := Verdict{Repository: widgets, Number: 42, Head: "h1", Verdict: VerdictApprove, Session: "ses-side", RecordedAt: at}
	written := VerdictWrite{Repository: widgets, Head: "h1", Kind: VerdictWriteCheckRun, GitHubID: 1, Conclusion: VerdictConclusionSuccess, WrittenAt: at}
	for _, tc := range []struct {
		row   string
		write func(tx pgx.Tx) (int64, error)
		want  string
	}{
		{"an outside pull request of no repository", func(tx pgx.Tx) (int64, error) {
			p := pr
			p.Repository = ghrepo.Repository{}
			return RecordOutsidePullRequestTx(ctx, tx, p)
		}, "repository"},
		{"an outside pull request of no number", func(tx pgx.Tx) (int64, error) {
			p := pr
			p.Number = 0
			return RecordOutsidePullRequestTx(ctx, tx, p)
		}, "number"},
		{"an outside pull request of no head", func(tx pgx.Tx) (int64, error) {
			p := pr
			p.Head = ""
			return RecordOutsidePullRequestTx(ctx, tx, p)
		}, "head"},
		{"an outside pull request of no time", func(tx pgx.Tx) (int64, error) {
			p := pr
			p.RecordedAt = time.Time{}
			return RecordOutsidePullRequestTx(ctx, tx, p)
		}, "time"},
		{"a review of no state", func(tx pgx.Tx) (int64, error) {
			r := review
			r.State = ""
			return RecordVerdictReviewTx(ctx, tx, r)
		}, "state"},
		{"a review of no head", func(tx pgx.Tx) (int64, error) {
			r := review
			r.Head = ""
			return RecordVerdictReviewTx(ctx, tx, r)
		}, "head"},
		{"a side reviewer of no session", func(tx pgx.Tx) (int64, error) {
			n := named
			n.Session = ""
			return RecordSideReviewerTx(ctx, tx, n)
		}, "session"},
		{"a side reviewer of a number below one", func(tx pgx.Tx) (int64, error) {
			n := named
			n.Number = -1
			return RecordSideReviewerTx(ctx, tx, n)
		}, "number"},
		{"a verdict of a word no reader knows", func(tx pgx.Tx) (int64, error) {
			v := verdict
			v.Verdict = "pass"
			return RecordVerdictTx(ctx, tx, v)
		}, `"pass"`},
		{"a verdict of no session", func(tx pgx.Tx) (int64, error) {
			v := verdict
			v.Session = ""
			return RecordVerdictTx(ctx, tx, v)
		}, "session"},
		{"a verdict of no head", func(tx pgx.Tx) (int64, error) {
			v := verdict
			v.Head = ""
			return RecordVerdictTx(ctx, tx, v)
		}, "head"},
		{"a step verdict that names its issue and task and no step", func(tx pgx.Tx) (int64, error) {
			v := verdict
			v.Issue, v.Task = "LEGION-1", "default"
			return RecordVerdictTx(ctx, tx, v)
		}, "step"},
		{"a step verdict that names its task and step and no issue", func(tx pgx.Tx) (int64, error) {
			v := verdict
			v.Task, v.Step = "default", 4
			return RecordVerdictTx(ctx, tx, v)
		}, "issue"},
		{"a verdict that names a step and no task", func(tx pgx.Tx) (int64, error) {
			v := verdict
			v.Step = 4
			return RecordVerdictTx(ctx, tx, v)
		}, "step"},
		{"a verdict that names an issue and no task", func(tx pgx.Tx) (int64, error) {
			v := verdict
			v.Issue = "LEGION-1"
			return RecordVerdictTx(ctx, tx, v)
		}, "step"},
		{"a write of no repository", func(tx pgx.Tx) (int64, error) {
			w := written
			w.Repository = ghrepo.Repository{}
			return RecordVerdictWriteTx(ctx, tx, w)
		}, "repository"},
		{"a write of no head", func(tx pgx.Tx) (int64, error) {
			w := written
			w.Head = ""
			return RecordVerdictWriteTx(ctx, tx, w)
		}, "head"},
		{"a write of a kind no reader knows", func(tx pgx.Tx) (int64, error) {
			w := written
			w.Kind = "comment"
			return RecordVerdictWriteTx(ctx, tx, w)
		}, `"comment"`},
		{"a write of a conclusion no reader knows", func(tx pgx.Tx) (int64, error) {
			w := written
			w.Conclusion = "neutral"
			return RecordVerdictWriteTx(ctx, tx, w)
		}, `"neutral"`},
		{"a write of no GitHub id", func(tx pgx.Tx) (int64, error) {
			w := written
			w.GitHubID = 0
			return RecordVerdictWriteTx(ctx, tx, w)
		}, "GitHub's id"},
		{"a write over a foreign id below zero", func(tx pgx.Tx) (int64, error) {
			w := written
			w.ForeignID = -1
			return RecordVerdictWriteTx(ctx, tx, w)
		}, "foreign"},
		{"a write of no time", func(tx pgx.Tx) (int64, error) {
			w := written
			w.WrittenAt = time.Time{}
			return RecordVerdictWriteTx(ctx, tx, w)
		}, "time"},
	} {
		if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if id, err := tc.write(tx); err == nil {
				t.Errorf("%s was written as row %d, want it refused", tc.row, id)
			} else if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s was refused with %q, want the refusal to name %s", tc.row, err, tc.want)
			}
			return nil
		}); err != nil {
			t.Fatalf("write %s: %v", tc.row, err)
		}
	}
}

// Each review step of a Legion issue's task gives its own verdict at a head, and the writer reads
// the newest verdict of each step at the head it decides (StepVerdictTx): the newest row of that
// step at that head, whatever another step, another head or the side reviewer's verdict says, and
// none for a step that gave none there. The read of the side reviewer's verdict at a head
// (VerdictTx) reads only rows of no step (task is null), so a step verdict written after it at the
// same head is not read as the side reviewer's; and a row written with none of the step's columns,
// as the release before this one writes the side reviewer's, reads as the side reviewer's.
func TestEachReviewStepsVerdictIsReadByItsStep(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	widgets := ghrepo.MustParse("acme/widgets")
	at := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	given := func(head, task string, step int, word VerdictWord, session string) Verdict {
		v := Verdict{Repository: widgets, Number: 42, Head: head, Task: task, Step: step, Verdict: word, Session: session, RecordedAt: at}
		if task != "" {
			v.Issue = "LEGION-1"
		}
		return v
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, v := range []Verdict{
			given("h1", "", 0, VerdictApprove, "ses-side"),
			given("h1", "default", 4, VerdictChanges, "reviewer"),
			given("h1", "default", 4, VerdictApprove, "reviewer"),
			given("h1", "default", 5, VerdictChanges, "architect"),
			given("h2", "default", 5, VerdictApprove, "architect"),
		} {
			if _, err := RecordVerdictTx(ctx, tx, v); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `insert into verdicts (repository, number, head, verdict, session, recorded_at)
			values ('acme/widgets', 43, 'h1', 'approve', 'ses-old', $1)`, at); err != nil {
			return err
		}
		for _, tc := range []struct {
			head    string
			step    int
			want    VerdictWord
			session string
		}{
			{"h1", 4, VerdictApprove, "reviewer"},
			{"h1", 5, VerdictChanges, "architect"},
			{"h2", 5, VerdictApprove, "architect"},
			{"h2", 4, "", ""},
		} {
			v, found, err := StepVerdictTx(ctx, tx, ghrepo.MustParse("Acme/Widgets"), 42, tc.head, "default", tc.step)
			if err != nil {
				return err
			}
			if found != (tc.want != "") || v.Verdict != tc.want || v.Session != tc.session || found && (v.Issue != "LEGION-1" || v.Task != "default" || v.Step != tc.step) {
				t.Errorf("the verdict of step %d at %s = %+v (found %v), want %q by %q", tc.step, tc.head, v, found, tc.want, tc.session)
			}
		}
		side, found, err := VerdictTx(ctx, tx, widgets, 42, "h1")
		if err != nil {
			return err
		}
		if !found || side.Session != "ses-side" || side.Issue != "" || side.Task != "" || side.Step != 0 {
			t.Errorf("the side reviewer's verdict at h1 = %+v (found %v), want its own, of no step, beneath the step verdicts written after it", side, found)
		}
		if side, found, err := VerdictTx(ctx, tx, widgets, 42, "h2"); err != nil || found {
			t.Errorf("the side reviewer's verdict at h2 = %+v (found %v, %v), want none: only a step verdict stands there", side, found, err)
		}
		old, found, err := VerdictTx(ctx, tx, widgets, 43, "h1")
		if err != nil {
			return err
		}
		if !found || old.Session != "ses-old" || old.Task != "" || old.Step != 0 {
			t.Errorf("a row written with no step reads %+v (found %v), want the side reviewer's verdict of no step", old, found)
		}
		return nil
	}); err != nil {
		t.Fatalf("the store: %v", err)
	}
}
