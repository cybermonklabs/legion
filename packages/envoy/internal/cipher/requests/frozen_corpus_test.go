package requests

import (
	"context"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func frozenReuseMatrix() reuseSeedGroup {
	return reuseSeedGroup{
		copies:     1,
		states:     []string{"granted", "denied", "pending", "cancelled", "expired"},
		lifetimes:  []string{"null", "900", "43200", "pre13"},
		nameSets:   []string{"", "ALPHA", "ALPHA,BETA", "GAMMA"},
		grantKinds: []string{"", "live", "live_session", "revoked", "revoked_session", "revoked_expired", "expired", "live,live_session", "live,revoked"},
	}
}

// frozenPendingRows runs the original complete statement, including every join
// and visibility fact it reads. Only the id, primary order and state are used for
// the equality assertion; no alternate SQL statement supplies the oracle.
func frozenPendingRows(t testing.TB, m *Machine, query, login string, states PendingStates) []PendingSummary {
	t.Helper()
	args := []any{login, record.AnyoneApprover, m.groupApprovers(login, true)}
	if states != (PendingStates{}) {
		args = append(args, states.Pending, states.Expired)
	}
	rows, err := m.Store.Pool.Query(t.Context(), query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []PendingSummary
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, PendingSummary{RecordID: values[0].(string), RequestedAt: values[4].(time.Time), State: values[7].(string)})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// pendingPrimaryCompare follows the complete statements' order, without an id tie-breaker.
func pendingPrimaryCompare(a, b PendingSummary, byState bool) int {
	if byState && (a.State == "expired") != (b.State == "expired") {
		if a.State == "expired" {
			return 1
		}
		return -1
	}
	return b.RequestedAt.Compare(a.RequestedAt)
}

// pendingPrimaryLess adds the page statements' unique id tie-breaker.
func pendingPrimaryLess(a, b PendingSummary, byState bool) bool {
	if order := pendingPrimaryCompare(a, b, byState); order != 0 {
		return order < 0
	}
	return a.RecordID > b.RecordID
}

// requirePendingEquality checks complete answers by membership, primary order and tie sets.
// Explicit pages must match the baseline sorted by the full unique key, exactly in order.
func requirePendingEquality(t testing.TB, m *Machine, baseline map[string]string, login string) {
	t.Helper()
	ids := func(rows []PendingSummary) []string {
		out := make([]string, len(rows))
		for i, row := range rows {
			out[i] = row.RecordID + "=" + row.State
		}
		return out
	}
	for _, states := range []PendingStates{{}, {Pending: true}, {Expired: true}, {Pending: true, Expired: true}} {
		byState := states != (PendingStates{})
		name := "pendingForApproverQuery"
		if byState {
			name = "pendingOrExpiredForApproverQuery"
		}
		primary := func(a, b PendingSummary) int { return pendingPrimaryCompare(a, b, byState) }
		want := frozenPendingRows(t, m, baseline[name], login, states)
		// Timestamp ties had no order in the previous statement. Keep its primary
		// order, then impose the unique tie-breaker for the exact page comparison.
		if !slices.IsSortedFunc(want, primary) {
			t.Fatal("baseline changed its primary order")
		}
		sort.Slice(want, func(i, j int) bool { return pendingPrimaryLess(want[i], want[j], byState) })
		complete, err := m.PendingForApprover(t.Context(), login, states)
		if err != nil {
			t.Fatal(err)
		}
		// Check primary order before sorting a copy. Comparing the full keys and ids
		// then proves each primary-key run contains exactly the baseline's tie set.
		if !slices.IsSortedFunc(complete, primary) {
			t.Fatalf("states %+v: complete answer left the primary order: %v", states, ids(complete))
		}
		completeUnique := slices.Clone(complete)
		sort.Slice(completeUnique, func(i, j int) bool {
			return pendingPrimaryLess(completeUnique[i], completeUnique[j], byState)
		})
		if !slices.EqualFunc(completeUnique, want, func(a, b PendingSummary) bool {
			return a.RecordID == b.RecordID && a.State == b.State && a.RequestedAt.Equal(b.RequestedAt)
		}) {
			t.Fatalf("states %+v: complete membership or ties differ: complete=%v baseline=%v", states, ids(complete), ids(want))
		}
		var paged []PendingSummary
		after := ""
		for {
			page, next, err := m.PendingPageForApprover(t.Context(), login, states, 100, after)
			if err != nil {
				t.Fatal(err)
			}
			if next == nil {
				t.Fatal("initialized fixture answered through the legacy fallback")
			}
			paged = append(paged, page...)
			if *next == "" {
				break
			}
			if len(paged) > len(want) || *next == after {
				t.Fatal("pending traversal did not advance")
			}
			after = *next
		}
		if !slices.Equal(ids(paged), ids(want)) {
			t.Fatalf("states %+v: pages=%v baseline=%v", states, ids(paged), ids(want))
		}
	}
}

func TestTheNewQueriesAnswerWhatTodaysAnswer(t *testing.T) {
	t.Parallel()
	baseline := baselineReadQueries(t)
	m, holder, key, login := newFixture(t)
	other, _ := newEnrollment(t, m.Store, "session", "frozen-other", new(fixtureOperator), nil)
	initReuseSeedSequence(t, t.Context(), m.Store.Pool)
	origin := time.Now().UTC().Add(-24 * time.Hour)
	for _, id := range []string{holder, other} {
		seedReuseGroup(t, t.Context(), m.Store.Pool, id, origin, frozenReuseMatrix())
	}
	statement := captureReuseLookupQuery(t, m.Store, "00000000-0000-4000-8000-000000000000")
	diffs, count := reuseLookupDifferences(t, context.Background(), m.Store.Pool, baseline["reuseLookupQuery"], statement, []namedEnrollment{{"holder", holder}, {"other", other}}, []*int{nil, new(900), new(43200), new(600)})
	if count == 0 || len(diffs) > 0 {
		t.Fatalf("reuse oracle rows=%d differences=%v", count, diffs)
	}
	request, err := m.Create(t.Context(), holder, signRequest(t, m, key, "read the deployment key", "DEEL_API_KEY"), "")
	if err != nil || request.RecordID == nil {
		t.Fatalf("create pending record: %+v %v", request, err)
	}
	ids := storetest.ClonePendingRecords(t, m.Store, *request.RecordID, 251)
	// Disjoint primary categories retain the shared timestamp ties: 51 clock
	// expiries, 11 sweep expiries, 10 cancellations before and 11 after their
	// deadline, 13 live judge holds, 7 dismissed expiries and 148 ordinary rows.
	for _, row := range []struct {
		sql string
		ids []string
	}{
		{`update requests set pending_expires_at=now()-interval '1 hour' where record_id=any($1::text[])`, ids[:51]},
		{`update requests set state='expired',pending_expires_at=now()-interval '1 hour',decided_at=now() where record_id=any($1::text[])`, ids[51:62]},
		{`update requests set state='cancelled',pending_expires_at=now()+interval '1 hour',decided_at=now() where record_id=any($1::text[])`, ids[62:72]},
		{`update requests set state='cancelled',pending_expires_at=now()-interval '1 hour',decided_at=now() where record_id=any($1::text[])`, ids[72:83]},
		{`update requests set judge_until=now()+interval '1 hour' where record_id=any($1::text[])`, ids[83:96]},
		{`update requests set state='expired',pending_expires_at=now()-interval '1 hour',decided_at=now() where record_id=any($1::text[])`, ids[96:103]},
		{`insert into credential_request_dismissals (record_id,dismissed_by) select unnest($1::text[]),'broker'`, ids[96:103]},
	} {
		if _, err := m.Store.Pool.Exec(t.Context(), row.sql, row.ids); err != nil {
			t.Fatal(err)
		}
	}
	var total, timestampGroups, clockExpired, sweepExpired, cancelledBefore, cancelledAfter, held, dismissed, ordinary int
	if err := m.Store.Pool.QueryRow(t.Context(), `with corpus as (
		select req.state,req.decided_at,req.judge_until,cr.created_at,
			coalesce(req.pending_expires_at,cr.expires_at) as deadline,
			exists(select 1 from credential_request_dismissals d where d.record_id=cr.id) as dismissed
		from credential_requests cr join requests req on req.record_id=cr.id where cr.id=any($1::text[])
	)
	select count(*),count(distinct created_at),
		count(*) filter(where not dismissed and state='pending' and deadline<=now() and coalesce(judge_until<=now(),true)),
		count(*) filter(where not dismissed and state='expired' and deadline<=now()),
		count(*) filter(where not dismissed and state='cancelled' and decided_at<deadline),
		count(*) filter(where not dismissed and state='cancelled' and decided_at>=deadline),
		count(*) filter(where not dismissed and state='pending' and deadline>now() and judge_until>now()),
		count(*) filter(where dismissed and state='expired' and deadline<=now()),
		count(*) filter(where not dismissed and state='pending' and deadline>now() and coalesce(judge_until<=now(),true))
	from corpus`, ids).Scan(&total, &timestampGroups, &clockExpired, &sweepExpired, &cancelledBefore, &cancelledAfter, &held, &dismissed, &ordinary); err != nil {
		t.Fatal(err)
	}
	if got, want := [9]int{total, timestampGroups, clockExpired, sweepExpired, cancelledBefore, cancelledAfter, held, dismissed, ordinary}, [9]int{251, 1, 51, 11, 10, 11, 13, 7, 148}; got != want {
		t.Fatalf("corpus [total timestamp-groups clock-expired sweep-expired cancelled-before cancelled-after held dismissed ordinary] = %v, want %v", got, want)
	}
	requirePendingEquality(t, m, baseline, login)
}
