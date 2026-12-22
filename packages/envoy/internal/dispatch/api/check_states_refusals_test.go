// check_states_refusals_test.go holds what the settler stores at a head of each commit form a pull
// request row can hold (check_states.go): a SHA-256 repository's 64-digit commit is stored as a
// SHA-1 repository's 40-digit one is, and a row Postgres refuses for good (a check_violation or a
// data exception) drops the settle's marks, logged, while a refusal a race can cause (a
// unique_violation or an exclusion_violation) keeps them for the next pass. The rig is
// check_states_test.go's.
package api

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/poolguard"
)

// sha256Head and sha256HeadOther are commits of a SHA-256 repository: 64 lowercase hex digits,
// the head GitHub names for a pull request there.
var (
	sha256Head      = strings.Repeat("f6", 32)
	sha256HeadOther = strings.Repeat("e7", 32)
)

// TestAHeadOfASHA256RepositoryIsStored: ACME-1 has the open pull requests #70 at a SHA-256
// repository's commit and #71 at H1, and an issue with no Verification document has #80 at
// another SHA-256 commit. One settle stores each check's state and each head's set of checks at
// every head, the 64-digit ones as the 40-digit one, appends an event naming each head, and leaves
// no mark. Without migration 20261217175329, check_states and check_state_sets refuse every head
// that is not 40 hex digits, so each settle of either issue is refused and stores nothing.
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

// TestARowRefusedForGoodDropsTheSettlesMarksAndSaysSo: ACME-1's pull request #70 is at a head no
// commit form admits, upper-case hex, which pull_request_heads holds as it was written. The settle
// that computes k1 there is refused by check_states_head_sha_check: it answers no failure and
// nothing owed, stores nothing, deletes every mark it read, and logs at ERROR the issue, the head,
// the check and the constraint. The next pass finds nothing due, so no write is tried again until
// another write marks the issue. A mark written after the round read its marks is left for the next
// round. It fails where the settle answers the refusal as a failure and keeps the marks, so every
// later pass computes and is refused again.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the settler's records.
func TestARowRefusedForGoodDropsTheSettlesMarksAndSaysSo(t *testing.T) {
	rig := newCheckStatesRig(t, checkStatesTwoChecks)
	settleOwed(t, rig)
	refusedHead := strings.ToUpper(eachHeadH1)
	writeHead(t, rig.database, ciJobRepository, 70, refusedHead, "open", rig.issue)
	if marksOf(t, rig.database, rig.issue) == 0 {
		t.Fatal("the head's write marked nothing, want the issue owed")
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)

	ran, failed, owed := rig.settler.settle(poolguard.WithTransactionTracking(t.Context()), rig.issue)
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
	want := map[string]string{
		"issue": rig.issue, "repo": ciJobRepository, "head": refusedHead, "check": "k1",
		"constraint": "check_states_head_sha_check", "code": pgerrcode.CheckViolation,
	}
	const refusalLine = "dispatch: Postgres refused the check states of an issue for good; the settle's marks are dropped"
	if !loggedAtError(records, refusalLine, want) {
		t.Fatalf("no ERROR record names %v; the records are %v", want, recordLines(records))
	}
	rig.settler.pass(poolguard.WithTransactionTracking(t.Context()))
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Fatalf("%d marks of %s are left after the next pass, want none", left, rig.issue)
	}
	refusals := 0
	for _, record := range records.Records() {
		if record.Level == slog.LevelError && record.Message == refusalLine {
			refusals++
		}
	}
	if refusals != 1 {
		t.Fatalf("the refused settle and the next pass logged %d refusals, want one", refusals)
	}

	// A refused round deletes the marks it read and no other: a mark written after the read stays.
	rig.owe(t, rig.issue)
	wroteAfter := false
	rig.settler.hooks.afterMarks = func(issue string) {
		if !wroteAfter {
			wroteAfter = true
			rig.owe(t, issue)
		}
	}
	more, err := rig.settler.settleRound(poolguard.WithTransactionTracking(t.Context()), rig.issue)
	rig.settler.hooks.afterMarks = nil
	if err != nil || !more {
		t.Fatalf("the refused round answered more=%v, %v; want the mark written after its read left due", more, err)
	}
	if left := marksOf(t, rig.database, rig.issue); left != 1 {
		t.Fatalf("%d marks of %s are left after the refused round, want the one written after its read", left, rig.issue)
	}
}

// TestOnlyARefusalForGoodDropsTheMarks: a trigger on check_state_sets raises one SQLSTATE at the
// insert of an issue's first set of checks. A check_violation (23514) and a data exception (class
// 22, here 22P02) drop the marks the settle read, and the settle answers no failure; a
// unique_violation (23505) and an exclusion_violation (23P01), which two writers racing can raise,
// keep every mark and answer a failure, so a later pass tries again. The first half fails where the
// settle keeps marks on every refusal; the second half guards against dropping them on any refusal.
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

			ran, failed, owed := rig.settler.settle(poolguard.WithTransactionTracking(t.Context()), bare)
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

// TestARefusedIssueHoldingUnpublishedStatesIsTriedOnce: ACME-1's states are stored at H1 and then
// read as a release that withheld the event stored them (event_seq 0), so a pass settles the issue
// with no mark (owedIssues, holdsUnpublishedStates). A trigger refuses every write of check_states
// for good (23514) and counts each refusal on a sequence, which no rollback undoes. Three passes try
// the write once: the refused settle holds the issue (refusedIssues), a round with no due mark
// leaves it alone, and owedIssues no longer names it. A mark, a real change, settles it again. It
// fails where the unmarked round and owedIssues read no refused set, whose passes are refused on
// every pass, each an ERROR line in Postgres's log, as every settle refused for good was before
// the settler dropped such a settle's marks.
func TestARefusedIssueHoldingUnpublishedStatesIsTriedOnce(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(t.Context())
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

// TestASettleThatStoresReleasesARefusedIssue: ACME-1's settle is refused for good while its states
// are unpublished (event_seq 0), so the process holds it (refusedIssues). Once Postgres takes the
// rows again, a mark settles it and the settle stores, which releases it: so when a release that
// withholds the event stores its rows with event_seq 0 again, as one rolling beside this release
// or a rollback to it does, the next pass settles them with no mark. It fails where a settle that
// stores leaves the issue held, whose unpublished rows no pass settles until a new mark or a
// restart.
func TestASettleThatStoresReleasesARefusedIssue(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(t.Context())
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

// loggedAtError reports whether records hold an ERROR record of message whose attributes include
// every key of want with its value.
func loggedAtError(records *logtest.Recorder, message string, want map[string]string) bool {
	for _, record := range records.Records() {
		if record.Level != slog.LevelError || record.Message != message {
			continue
		}
		got := map[string]string{}
		record.Attrs(func(attr slog.Attr) bool {
			got[attr.Key] = attr.Value.String()
			return true
		})
		held := true
		for key, value := range want {
			held = held && got[key] == value
		}
		if held {
			return true
		}
	}
	return false
}

// recordLines is each record of records as its level, message and attributes, for a failure.
func recordLines(records *logtest.Recorder) []string {
	var lines []string
	for _, record := range records.Records() {
		line := record.Level.String() + " " + record.Message
		record.Attrs(func(attr slog.Attr) bool {
			line += " " + attr.String()
			return true
		})
		lines = append(lines, line)
	}
	return lines
}
