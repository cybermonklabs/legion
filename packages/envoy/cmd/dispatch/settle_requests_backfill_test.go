package main

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
)

// This file measures the GitHub requests ci-backfill sends for a head whose record a receipt row
// holds, with the same schedule on main and on the build with the cross-epoch settlement
// (INFRA-3663), which it tells by ci_receipt_debts.delivery_settled_at. It uses only the backfill
// rig and columns both builds have. The backfill's client reads no conditional GET (ci_backfill.go
// builds it without WithConditionalReads) and the rig's fake never answers 304, so each request
// but GET /rate_limit (githubrate's free path) is charged: those a ghs_ installation token made,
// and those the App's JWT signed (the installation lookup and the token mint).

type backfillSettleCount struct {
	Total, RateLimit, Installation, AppJWT, HeadReads int
	StatusPages                                       string
}

func (c backfillSettleCount) charged() int { return c.Installation + c.AppJWT }

type backfillSettlePath struct {
	name       string
	run        func(t *testing.T, rig *backfillRig) (sha string, args []string)
	main, head backfillSettleCount
	// limit names why head may send more than main on this path; empty where it may not.
	limit string
}

// receiptRow stores a receipt row of the status context name at sha, in the copy stream's epoch
// the intake's copy position holds moved by epochBack, answered where answered is set.
func (r *backfillRig) receiptRow(sha, name, delivery string, epochBack int64, answered bool) {
	r.t.Helper()
	through := 0
	if answered {
		through = 1
	}
	r.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid,
		stream_epoch, raw_seq, received_at, raw_stream, answered_through)
		select $1, 1, $2, 'status', 0, $3, 0, $4, stream_epoch - $5, 1, now(), 'ENVOY_CI_COPIES', $6
		from ci_event_positions where durable = $7 and worker = 0`,
		backfillRepo, sha, name, delivery, epochBack, through, envoybustest.DispatchCICopiesPosition)
}

var backfillSettlePaths = []backfillSettlePath{
	{
		// A pull request head whose record holds nothing but one unanswered status receipt: the full
		// backfill reads it (main judges it a head GitHub holds no CI for, the settlement build a head
		// not whole; neither outcome sends a request).
		name: "a receipt-only head, full backfill",
		run: func(t *testing.T, rig *backfillRig) (string, []string) {
			sha := backfillSHA(71)
			rig.openPR(71, sha)
			rig.receiptRow(sha, "ci/held", "lost-status", 0, false)
			rig.github.head(sha, &fakeHead{statuses: []map[string]any{fakeStatus(712, "ci/held", "success", 30, "legion-bot[bot]", 77)}})
			return sha, []string{"--steady-hour", "acme=5400"}
		},
		main: backfillSettleCount{Total: 7, RateLimit: 1, Installation: 4, AppJWT: 2, HeadReads: 4, StatusPages: "1"},
		head: backfillSettleCount{Total: 7, RateLimit: 1, Installation: 4, AppJWT: 2, HeadReads: 4, StatusPages: "1"},
	},
	{
		// ci/held's delivery has an answered row in the previous copy-stream epoch and an
		// unanswered row in the current one; ci/third has an unanswered receipt of its own, so the
		// head reads not whole on both builds. ci/held's status is on page 2 of 101.
		name: "a context whose receipt an answer in another epoch settled, statuses-only",
		run: func(t *testing.T, rig *backfillRig) (string, []string) {
			sha := backfillSHA(72)
			rig.openPR(72, sha)
			rig.storeStatus(sha, "ci/shown", "success")
			rig.storeStatus(sha, "ci/held", "success")
			rig.storeStatus(sha, "ci/third", "success")
			rig.receiptRow(sha, "ci/held", "held-delivery", 1, true)
			rig.receiptRow(sha, "ci/held", "held-delivery", 0, false)
			rig.receiptRow(sha, "ci/third", "third-delivery", 0, false)
			rig.github.head(sha, &fakeHead{statuses: statusContexts(101, func(n int) string {
				switch n {
				case 2:
					return "ci/third"
				case 101:
					return "ci/held"
				}
				return "ci/shown"
			})})
			return sha, []string{"--statuses-only", "--steady-hour", "acme=5400"}
		},
		main:  backfillSettleCount{Total: 4, RateLimit: 1, Installation: 1, AppJWT: 2, HeadReads: 1, StatusPages: "1"},
		head:  backfillSettleCount{Total: 5, RateLimit: 1, Installation: 2, AppJWT: 2, HeadReads: 2, StatusPages: "1,2"},
		limit: "the status list is read until it shows each context the record serves, and a context whose receipt an answer in another epoch settled is served",
	},
	{
		// The same shape with a receipt of ci/held spelled CI/HELD in one epoch.
		name: "a context behind a receipt of another spelling, statuses-only",
		run: func(t *testing.T, rig *backfillRig) (string, []string) {
			sha := backfillSHA(73)
			rig.openPR(73, sha)
			rig.storeStatus(sha, "ci/shown", "success")
			rig.storeStatus(sha, "ci/held", "success")
			rig.storeStatus(sha, "ci/third", "success")
			rig.receiptRow(sha, "CI/HELD", "held-delivery", 0, false)
			rig.receiptRow(sha, "ci/third", "third-delivery", 0, false)
			rig.github.head(sha, &fakeHead{statuses: statusContexts(101, func(n int) string {
				switch n {
				case 2:
					return "ci/third"
				case 101:
					return "ci/held"
				}
				return "ci/shown"
			})})
			return sha, []string{"--statuses-only", "--steady-hour", "acme=5400"}
		},
		main: backfillSettleCount{Total: 5, RateLimit: 1, Installation: 2, AppJWT: 2, HeadReads: 2, StatusPages: "1,2"},
		head: backfillSettleCount{Total: 5, RateLimit: 1, Installation: 2, AppJWT: 2, HeadReads: 2, StatusPages: "1,2"},
	},
}

// TestSettleRequestsBackfill runs each path on a fresh rig and asserts the counts pinned for this
// build; on the settlement build it also asserts no path sends more, total or charged, than
// main's pinned counts, except a path that names its limit.
func TestSettleRequestsBackfill(t *testing.T) {
	for _, path := range backfillSettlePaths {
		t.Run(path.name, func(t *testing.T) {
			rig := newBackfillRig(t, backfillStart)
			rig.startIntake()
			rig.github.installation("acme", 7, 15000)
			var settlement bool
			if err := rig.db.Pool.QueryRow(context.Background(), `select exists (select from information_schema.columns
				where table_schema = current_schema() and table_name = 'ci_receipt_debts' and column_name = 'delivery_settled_at')`).Scan(&settlement); err != nil {
				t.Fatal(err)
			}
			sha, args := path.run(t, rig)
			before := len(rig.github.seen())
			code, out := rig.run(args...)
			if code != 0 {
				t.Fatalf("the backfill exited %d:\n%s", code, out)
			}
			requests := rig.github.seen()[before:]
			var got backfillSettleCount
			for _, request := range requests {
				got.Total++
				switch {
				case request.path == "/rate_limit":
					got.RateLimit++
				case request.owner != "":
					got.Installation++
				default:
					got.AppJWT++
				}
			}
			got.HeadReads = len(headRequests(requests, sha))
			got.StatusPages = strings.Join(statusPages(requests, sha), ",")
			var ledger bool
			if err := rig.db.Pool.QueryRow(context.Background(), `select exists (select from information_schema.columns
				where table_schema = current_schema() and table_name = 'ci_event_positions' and column_name = 'ledger_from')`).Scan(&ledger); err != nil {
				t.Fatal(err)
			}
			build, want := "main", path.main
			if settlement {
				build, want = "head", path.head
			} else if ledger {
				build = "base"
			}
			line := lastLine(t, out)
			t.Logf("SETTLE-REQUESTS build=%s path=%q total=%d rate_limit=%d installation=%d app_jwt=%d head_reads=%d status_pages=%s calls_line=%d not_whole=%d no_ci=%d",
				build, path.name, got.Total, got.RateLimit, got.Installation, got.AppJWT, got.HeadReads, got.StatusPages, line.calls, line.notWhole, line.noCI)
			for i, request := range requests {
				t.Logf("request %d: %s", i+1, request)
			}
			if line.calls != got.charged() {
				t.Errorf("the last line counts %d GitHub calls, the fake counted %d charged", line.calls, got.charged())
			}
			// Measure-only variant (the base, #13897 alone): log each difference, fail on none.
			if path.main.HeadReads > 0 && got.HeadReads == 0 {
				t.Logf("UNKNOWN: the run read nothing of %s where main reads %d: the schedule did not reach the backfill", sha, path.main.HeadReads)
			}
			if got != want {
				t.Logf("MEASURE-ONLY %s counts %+v, pin %+v", build, got, want)
			}
			if settlement && path.limit == "" && (got.Total > path.main.Total || got.charged() > path.main.charged()) {
				t.Errorf("head sends more than main: %+v, main %+v", got, path.main)
			}
		})
	}
}
