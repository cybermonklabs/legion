package daemon

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The database refuses the final logical end, after the relay, hand-over or lifecycle write.
// A failed report must leave every preceding write in the same state as before the report.
func TestANoticeReportSettlementIsAtomic(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"stopped_tree", "spent_report", "no_reader"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			var pool *store.Pool
			var runner *outbox
			var reported reportedNotice
			var rig *noReaderReholdRig
			var wantKept record.ParkedDecision
			if name == "no_reader" {
				rig = newNoReaderReholdRig(t, true, &holderPublisher{})
				rig.stopArchitect(t)
				pool, runner = rig.pool, rig.runner
				reported = reportedNotice{issue: "LEGION-1", notice: rig.notice, row: rig.row,
					architect: mustClaimToken(t, "LEGION-1", claim.RoleArchitect)}
			} else {
				pool = isolatedOutboxPool(t)
				records := record.NewStore()
				noticeTree(t, pool, records, name == "stopped_tree")
				sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
				state := supervise.StateWorking
				if name == "stopped_tree" {
					state = supervise.StateSuspended
				}
				architectClaim(t, sup, "LEGION-1", state)
				at := time.Now().UTC().Truncate(time.Microsecond)
				now := func() time.Time { return at }
				runner = &outbox{log: quietLogger(), pool: pool, records: records, supervisor: sup,
					project: "legion", now: now, engine: wakeEngine(records, nil, now)}
				notice := record.Notice{Kind: "design-approved", Ref: "dispatch://LEGION-1/spec", Version: 3, Actor: "user:alice"}
				wantKept = record.ParkedDecision{Issue: "LEGION-1", Ref: notice.Ref,
					Decision: record.DecisionDesignApproved, Actor: notice.Actor, At: at, Version: notice.Version}
				if name == "spent_report" {
					ref := "dispatch://LEGION-1/ask/ask-atomic"
					keepDecision(t, pool, records, "LEGION-1", ref, at)
					wantKept = record.ParkedDecision{Issue: "LEGION-1", Ref: ref,
						Decision: record.DecisionAskAnswered, Actor: "user:alice", At: at}
					notice = record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "the tree of LEGION-1",
						Resends: len(noticeReholdDelays), CatchUp: &record.CatchUp{Generation: 1, Launch: 1, Decided: ref,
							Kept: &record.KeptDecisions{Decisions: []record.DecisionMark{{Issue: "LEGION-1", Ref: ref, At: at}}}}}
				}
				reported = reportedNotice{issue: "LEGION-1", notice: notice, row: 78,
					architect: mustClaimToken(t, "LEGION-1", claim.RoleArchitect)}
			}
			failNoticeReportEnd(t, pool)
			before := noticeReportSettlementState(t, pool)
			if err := runner.reholdNotice(ctx, reported, "delivery_failed", "ses_arch"); err == nil || !strings.Contains(err.Error(), "test refuses notice end") {
				t.Fatalf("report = %v, want the database's injected final-write failure", err)
			}
			if after := noticeReportSettlementState(t, pool); after != before {
				t.Fatalf("the failed report committed a partial settlement:\nbefore:\n%s\nafter:\n%s", before, after)
			}
			// Once the database accepts the end, retrying the same report commits the whole
			// settlement. The failure must not leave a processed mark that suppresses this try.
			if _, err := pool.Exec(ctx, `drop trigger refuse_notice_report_end on processed_events`); err != nil {
				t.Fatal(err)
			}
			if err := runner.reholdNotice(ctx, reported, "delivery_failed", "ses_arch"); err != nil {
				t.Fatalf("retry the report after the database accepts its end: %v", err)
			}
			switch name {
			case "stopped_tree":
				want := record.ControllerNotice{Kind: record.ParkedDecisionNotice, Decision: record.DecisionDesignApproved,
					Root: "LEGION-1", Ref: reported.notice.Ref, Actor: "user:alice", Version: 3}
				if got := parkedDecisions(t, pool); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
					t.Fatalf("controller notices = %#v, want exactly one %#v", got, want)
				}
				if rows := catchUpRows(t, pool, "LEGION-1"); len(rows) != 0 {
					t.Fatalf("catch-ups = %#v, want none for the stopped architect", rows)
				}
			case "spent_report":
				rows := catchUpRows(t, pool, "LEGION-1")
				if len(rows) != 1 {
					t.Fatalf("catch-ups = %#v, want one fresh catch-up for the kept answer", rows)
				}
				payload, err := record.DecodeOutboxPayload(rows[0])
				if err != nil {
					t.Fatalf("decode the hand-over's catch-up: %v", err)
				}
				fresh, ok := payload.(record.Notice)
				if !ok || fresh.CatchUp == nil {
					t.Fatalf("hand-over payload = %#v, want a catch-up notice", payload)
				}
				// The supervisor fixture stores claims in memory, so ArchitectLaunches reads no
				// persisted launch and the fresh catch-up uses launch zero, not the spent copy's one.
				if fresh.Kind != "catch-up" || fresh.Role != claim.RoleArchitect || fresh.Resends != 0 || fresh.ResendOf != 0 ||
					fresh.CatchUp.Generation != 1 || fresh.CatchUp.Launch != 0 || fresh.CatchUp.Relaunch != "" {
					t.Fatalf("hand-over = %#v, catch-up = %#v, want a fresh architect notice at generation 1, launch 0",
						fresh, fresh.CatchUp)
				}
				wantKept.ClaimedBy = rows[0].ID
				named := &record.KeptDecisions{Decisions: []record.DecisionMark{wantKept.Mark()}}
				if !reflect.DeepEqual(fresh.CatchUp.Kept, named) || !strings.Contains(fresh.CatchUp.Decided, wantKept.Ref) {
					t.Fatalf("catch-up names %q, kept %#v, want the exact answer %#v",
						fresh.CatchUp.Decided, fresh.CatchUp.Kept, named)
				}
				if got := parkedDecisions(t, pool); len(got) != 0 {
					t.Fatalf("controller notices = %#v, want the answer handed to the architect only", got)
				}
			case "no_reader":
				rig.wantOutcome(t, "after the accepted report", "not delivered: its architect stopped with its finished tree", time.Time{})
				if copies := rig.copies(t); copies != 0 {
					t.Fatalf("copies of the no-reader notice = %d, want none for the stopped architect", copies)
				}
			}
			if rig == nil {
				kept := keptDecisions(t, pool, runner.records, "LEGION-1")
				if len(kept) != 1 {
					t.Fatalf("kept decisions = %#v, want exactly one %#v", kept, wantKept)
				}
				got := kept[0]
				if got.Issue != wantKept.Issue || got.Ref != wantKept.Ref || got.Decision != wantKept.Decision ||
					got.Actor != wantKept.Actor || !got.At.Equal(wantKept.At) || got.Seq != wantKept.Seq ||
					got.Artifact != wantKept.Artifact || got.Version != wantKept.Version ||
					got.ClaimedBy != wantKept.ClaimedBy || got.HeldBy != wantKept.HeldBy {
					t.Fatalf("kept decision = %#v, want %#v", got, wantKept)
				}
			}
			var state record.OutboxSendState
			processed := true
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				state, err = record.NoticeSendState(ctx, tx, reported.row)
				if err != nil {
					return err
				}
				switch name {
				case "stopped_tree":
					processed, err = runner.records.Processed(ctx, tx, parkedDecisionSource, record.OutboxKey(reported.row))
				case "no_reader":
					processed, err = runner.records.Processed(ctx, tx, reholdMarks,
						reholdMark(record.OutboxKey(reported.row), reported.notice.Resends))
				}
				return err
			}); err != nil {
				t.Fatalf("read the accepted report's terminal and processed marks: %v", err)
			}
			if !state.Ended || !processed {
				t.Fatalf("accepted report: logical end = %t, processed = %t, want both true", state.Ended, processed)
			}
		})
	}
}

// Each test owns its database. This trigger is the only failure hook, and is never product code.
func failNoticeReportEnd(t *testing.T, pool *store.Pool) {
	t.Helper()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `create function refuse_notice_report_end() returns trigger language plpgsql as $$
			begin
				if new.source = 'outbox-notice-ended' then
					raise exception 'test refuses notice end';
				end if;
				return new;
			end $$;
			create trigger refuse_notice_report_end before insert on processed_events
			for each row execute function refuse_notice_report_end()`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func noticeReportSettlementState(t *testing.T, pool *store.Pool) string {
	t.Helper()
	var lifecycle string
	if err := pool.QueryRow(t.Context(), `select coalesce(string_agg(to_jsonb(o)::text, E'\n' order by architect_outbox_id), '')
		from workspace_no_reader_observations o`).Scan(&lifecycle); err != nil {
		t.Fatal(err)
	}
	return keptSettlementState(t, pool) + "\n" + lifecycle
}
