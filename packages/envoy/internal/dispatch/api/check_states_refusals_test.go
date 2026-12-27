package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

var (
	sha256Head      = strings.Repeat("f6", 32)
	sha256HeadOther = strings.Repeat("e7", 32)
)

func TestAHeadOfASHA256RepositoryIsStored(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	bare := rig.fileIssue(t, "With no Verification document")
	writeHead(t, rig.database, ciJobRepository, 70, sha256Head, "open", rig.issue)
	writeHead(t, rig.database, ciJobRepository, 71, eachHeadH1, "open", rig.issue)
	writeHead(t, rig.database, ciJobRepository, 80, sha256HeadOther, "open", bare)
	events := settleOwed(t, rig)
	named := map[string]bool{}
	for _, event := range events {
		named[wantOf(event).head] = true
	}
	for _, at := range []struct {
		what, issue, head string
		checks            []string
	}{
		{"the SHA-256 head", rig.issue, sha256Head, []string{"k1", "k2"}},
		{"the SHA-1 head beside it", rig.issue, eachHeadH1, []string{"k1", "k2"}},
		{"the SHA-256 head of the issue with no Verification document", bare, sha256HeadOther, nil},
	} {
		for _, check := range at.checks {
			if row, held := publishedRow(t, rig.database, at.issue, ciJobRepository, at.head, check); !held || row.state != "no" || row.reason != "no_result" {
				t.Errorf("%s: the stored state of %s is %+v (held %v), want no/no_result", at.what, check, row, held)
			}
		}
		if !holdsPublishedSet(t, rig.database, at.issue, ciJobRepository, at.head) {
			t.Errorf("%s: no set of checks is stored", at.what)
		}
		if !named[at.head] {
			t.Errorf("%s: no check.state_changed event names %s", at.what, at.head)
		}
		if left := marksOf(t, rig.database, at.issue); left != 0 {
			t.Errorf("%s: %d marks of %s are left", at.what, left, at.issue)
		}
	}
}

func TestARowRefusedForGoodDropsTheSettlesMarksAndSaysSo(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	settleOwed(t, rig)
	refusedHead := strings.ToUpper(eachHeadH1)
	writeHead(t, rig.database, ciJobRepository, 70, refusedHead, "open", rig.issue)
	if marksOf(t, rig.database, rig.issue) == 0 {
		t.Fatal("the head's write marked nothing, want the issue owed")
	}

	ran, failed, owed := rig.settler.settle(poolguard.WithTransactionTracking(store.WithSystemWork(t.Context())), rig.issue)
	if !ran || failed || owed {
		t.Fatalf("the refused settle answered ran=%v failed=%v owed=%v, want ran, no failure and nothing owed", ran, failed, owed)
	}
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Fatalf("%d marks of %s are left after the refused settle, want none", left, rig.issue)
	}
	if _, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, refusedHead, "k1"); held {
		t.Fatal("the refused settle stored a state of k1, want nothing stored")
	}
	if holdsPublishedSet(t, rig.database, rig.issue, ciJobRepository, refusedHead) {
		t.Fatal("the refused settle stored a set of checks, want nothing stored")
	}
	rig.settler.pass(poolguard.WithTransactionTracking(store.WithSystemWork(t.Context())))
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Fatalf("%d marks of %s are left after the next pass, want none", left, rig.issue)
	}

	rig.owe(t, rig.issue)
	wroteAfter := false
	rig.settler.hooks.afterMarks = func(issue string) {
		if !wroteAfter {
			wroteAfter = true
			rig.owe(t, issue)
		}
	}
	more, err := rig.settler.settleRound(poolguard.WithTransactionTracking(store.WithSystemWork(t.Context())), rig.issue)
	rig.settler.hooks.afterMarks = nil
	if err != nil || !more {
		t.Fatalf("the refused round answered more=%v, %v; want the mark written after its read left due", more, err)
	}
	if left := marksOf(t, rig.database, rig.issue); left != 1 {
		t.Fatalf("%d marks of %s are left after the refused round, want the one written after its read", left, rig.issue)
	}
}

func TestOnlyARefusalForGoodDropsTheMarks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		code    string
		dropped bool
	}{
		{pgerrcode.CheckViolation, true},
		{pgerrcode.InvalidTextRepresentation, true},
		{pgerrcode.UniqueViolation, false},
		{pgerrcode.ExclusionViolation, false},
	} {
		t.Run(row.code, func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRig(t, checkStatesTwoChecks)
			bare := rig.fileIssue(t, "With no Verification document")
			settleOwed(t, rig)
			rig.exec(t, fmt.Sprintf(`
				create function refuse_check_state_sets() returns trigger language plpgsql as $$
				begin
					raise exception 'refused by the test' using errcode = '%s';
				end $$`, row.code))
			rig.exec(t, `create trigger refuse_check_state_sets before insert on check_state_sets
				for each row execute function refuse_check_state_sets()`)
			writeHead(t, rig.database, ciJobRepository, 80, eachHeadH4, "open", bare)
			before := marksOf(t, rig.database, bare)
			if before == 0 {
				t.Fatal("the head's write marked nothing, want the issue owed")
			}

			ran, failed, owed := rig.settler.settle(poolguard.WithTransactionTracking(store.WithSystemWork(t.Context())), bare)
			left := marksOf(t, rig.database, bare)
			switch {
			case !ran || owed:
				t.Fatalf("the settle answered ran=%v owed=%v, want one that ran and left nothing due", ran, owed)
			case row.dropped && (failed || left != 0):
				t.Fatalf("after a refusal for good the settle answered failed=%v with %d marks left, want no failure and none left", failed, left)
			case !row.dropped && (!failed || left != before):
				t.Fatalf("after a refusal a race can cause the settle answered failed=%v with %d of %d marks left, want a failure and every mark kept", failed, left, before)
			}
			if holdsPublishedSet(t, rig.database, bare, ciJobRepository, eachHeadH4) {
				t.Fatal("the refused settle stored a set of checks, want nothing stored")
			}
		})
	}
}

func TestARefusedIssueHoldingUnpublishedStatesIsTriedOnce(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(store.WithSystemWork(t.Context()))
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	settleOwed(t, rig)
	rig.exec(t, `update check_states set event_seq = 0 where issue_key = $1`, rig.issue)
	rig.exec(t, `create sequence refused_check_state_writes`)
	rig.exec(t, `
		create function refuse_check_states() returns trigger language plpgsql as $$
		begin
			perform nextval('refused_check_state_writes');
			raise exception 'refused by the test' using errcode = '`+pgerrcode.CheckViolation+`';
		end $$`)
	rig.exec(t, `create trigger refuse_check_states before insert or update on check_states
		for each row execute function refuse_check_states()`)
	refusals := func() int64 {
		t.Helper()
		var n int64
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select case when is_called then last_value else 0 end from refused_check_state_writes`).Scan(&n); err != nil {
			t.Fatalf("read the refusals: %v", err)
		}
		return n
	}

	for range 3 {
		rig.settler.pass(ctx)
	}
	if got := refusals(); got != 1 {
		t.Fatalf("three passes over an issue whose unpublished states Postgres refuses made %d refused writes, want 1", got)
	}
	owed, err := rig.settler.owedIssues(ctx)
	if err != nil {
		t.Fatalf("read the owed issues: %v", err)
	}
	if slices.Contains(owed, rig.issue) {
		t.Fatalf("owedIssues names the refused %s with no mark of it (%v), want it left out", rig.issue, owed)
	}
	if ran, failed, _ := rig.settler.settle(ctx, rig.issue); !ran || failed {
		t.Fatalf("a settle of the held %s with no mark answered ran=%v failed=%v, want one that ran and did not fail", rig.issue, ran, failed)
	}
	if got := refusals(); got != 1 {
		t.Fatalf("a settle of the held %s with no mark made %d refused writes in all, want 1", rig.issue, got)
	}

	rig.owe(t, rig.issue)
	rig.settler.pass(ctx)
	if got := refusals(); got != 2 {
		t.Fatalf("a pass after a new mark of %s made %d refused writes in all, want 2: a mark settles a refused issue again", rig.issue, got)
	}
}

func TestASettleThatStoresReleasesARefusedIssue(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(store.WithSystemWork(t.Context()))
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
	settleOwed(t, rig)
	unpublished := func() int64 {
		t.Helper()
		var n int64
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select count(*) from check_states where issue_key = $1 and event_seq = 0`, rig.issue).Scan(&n); err != nil {
			t.Fatalf("count the unpublished states: %v", err)
		}
		return n
	}
	rig.exec(t, `update check_states set event_seq = 0 where issue_key = $1`, rig.issue)
	rig.exec(t, `
		create function refuse_check_states() returns trigger language plpgsql as $$
		begin
			raise exception 'refused by the test' using errcode = '`+pgerrcode.CheckViolation+`';
		end $$`)
	rig.exec(t, `create trigger refuse_check_states before insert or update on check_states
		for each row execute function refuse_check_states()`)
	rig.settler.pass(ctx)
	if !rig.settler.refused.holds(rig.issue) {
		t.Fatalf("a settle refused for good left %s unheld, want it held as refused", rig.issue)
	}

	rig.exec(t, `drop trigger refuse_check_states on check_states`)
	rig.owe(t, rig.issue)
	rig.settler.pass(ctx)
	if n := unpublished(); n != 0 {
		t.Fatalf("a marked settle once Postgres takes the rows left %d unpublished states of %s, want 0", n, rig.issue)
	}

	rig.exec(t, `update check_states set event_seq = 0 where issue_key = $1`, rig.issue)
	rig.settler.pass(ctx)
	if n := unpublished(); n != 0 {
		t.Fatalf("a pass with no mark after %s's settle stored left %d unpublished states, want 0: the store did not release it", rig.issue, n)
	}
}
