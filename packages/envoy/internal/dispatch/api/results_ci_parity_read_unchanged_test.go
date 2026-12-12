package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ciParityRecordProbe identifies the backend of the existing mismatch-and-enrollment batch.
// The row holds its enrollment with a real uncommitted ci_heads insert, not with a tracer pause:
// pgx can send an implicit transaction's Sync before reporting any of its individual statements.
type ciParityRecordProbe struct {
	roundTrips
	started chan uint32
}

func (p *ciParityRecordProbe) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		if strings.Contains(query.SQL, "insert into ci_parity_mismatches") {
			select {
			case p.started <- conn.PgConn().PID():
			default:
			}
			break
		}
	}
	return p.roundTrips.TraceBatchStart(ctx, conn, data)
}

// TestTheComparisonChangesNoAnswer: The answer of a read whose copy differs from GitHub, and of
// one whose copy holds nothing of the head, is byte for byte the answer of the same read with the
// comparison left out: the read serves GitHub's answer and never the copy's. A blocked-recorder
// row answers before its existing mismatch-and-enrollment transaction commits, then checks every
// differing field and the absent head's enrollment after release.
func TestTheComparisonChangesNoAnswer(t *testing.T) {
	// Not parallel: the blocked-recorder row holds a real ci_heads row lock and must release it before the record's githubapp.LimitRecordTimeout deadline, within its own three-second response bound.
	rig := newCIParityRig(t)
	standingResultsClock(rig.served)
	issue := rig.issue(t, "The comparison changes no answer")
	const sha = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
	rig.open(t, issue, 8, sha)
	rig.lists(sha, completedRun(51, ciParityRunName, "success"))
	target := "/api/v1/issues/" + issue + "/results"
	// answer is the body of a read of target, which must answer 200 and count outcome once, or
	// nothing where outcome is "".
	answer := func(what, outcome string) string {
		t.Helper()
		response, counted := rig.readAt(t, target)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		want := map[string]int64{}
		if outcome != "" {
			want[outcome] = 1
		}
		if !maps.Equal(counted, want) {
			t.Fatalf("%s counted %v, want %v", what, counted, want)
		}
		return response.Body.String()
	}

	rig.served.ciParity.off = true
	today := answer("the read with the comparison left out", "")
	rig.served.ciParity.off = false
	rig.revise(t, ciParityRevision(sha, 1, delivery.CopiedCheck{CheckRun: cievidence.CheckRun{
		AppID: ciParityAppID, ID: 51, AppSlug: "another-app", Name: ciParityRunName, Status: ciRunCompleted,
		Conclusion: "failure", CompletedAt: ciParityCompletedAt.Add(time.Hour), Output: cievidence.Output{Title: "Broken", Summary: "It broke."},
	}}))
	if differing := answer("the read of a copy that differs in every field", "mismatch"); differing != today {
		t.Fatalf("the read of a copy that differs answered\n%s\nwant the answer with the comparison left out\n%s", differing, today)
	}
	if _, err := rig.database.Pool.Exec(context.Background(), `delete from ci_heads where repo = $1 and head_sha = $2`, ciParityRepo, sha); err != nil {
		t.Fatalf("take the head out of the copy: %v", err)
	}
	if absent := answer("the read of a copy that holds nothing of the head", "head_absent"); absent != today {
		t.Fatalf("the read of a copy that holds nothing of the head answered\n%s\nwant the answer with the comparison left out\n%s", absent, today)
	}

	t.Run("the HTTP answer precedes the blocked recorder's commit", func(t *testing.T) {
		probe := &ciParityRecordProbe{started: make(chan uint32, 1)}
		rig := newCIParityRigWith(t, func(options *testServerOptions) { options.tracer = probe })
		standingResultsClock(rig.served)
		issue := rig.issue(t, "A response that does not wait for its CI record")
		const (
			differing = "b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3"
			absent    = "b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4"
		)
		rig.open(t, issue, 18, differing)
		rig.open(t, issue, 19, absent)
		rig.lists(differing, completedRun(151, ciParityRunName, "success"))
		rig.lists(absent, completedRun(152, ciParityRunName, "success"))
		rig.revise(t, ciParityRevision(differing, 1, delivery.CopiedCheck{CheckRun: cievidence.CheckRun{
			AppID: ciParityAppID, ID: 151, AppSlug: "another-app", Name: ciParityRunName, Status: ciRunCompleted,
			Conclusion: "failure", CompletedAt: ciParityCompletedAt.Add(time.Hour), Output: cievidence.Output{Title: "Broken", Summary: "It broke."},
		}}))
		target := "/api/v1/issues/" + issue + "/results"
		rig.served.ciParity.off = true
		today, counted := rig.readAt(t, target)
		if today.Code != http.StatusOK || len(counted) != 0 {
			t.Fatalf("the comparison-off read answered %d %s and counted %v, want 200 and no comparison",
				today.Code, today.Body.String(), counted)
		}
		rig.served.ciParity.off = false
		// The copy's MVCC read sees no absent head, but its later enrollment must wait on this
		// uncommitted key. Rolling the holder back makes the recorder, not the fixture, enroll it.
		holder, err := rig.database.Pool.Begin(context.Background())
		if err != nil {
			t.Fatalf("begin the enrollment barrier: %v", err)
		}
		testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(context.Background(),
			`insert into ci_heads (repo, head_sha, enrolled_at) values ($1, $2, now())`, ciParityRepo, absent); err != nil {
			t.Fatalf("hold the absent head's enrollment key: %v", err)
		}
		request := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
		answered := make(chan *httptest.ResponseRecorder, 1)
		finished := make(chan struct{})
		// Every failure releases the lock and joins both the handler and its detached record
		// before the rig's registered database teardown can run.
		testcleanup.Add(t, func() {
			_ = holder.Rollback(context.Background())
			testwait.Receive(t, "the blocked-recorder row's handler after release", finished)
			rig.settle(t)
		})
		held, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		go func() {
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, request)
			answered <- response
			close(finished)
		}()
		var pid uint32
		select {
		case pid = <-probe.started:
		case <-held.Done():
			t.Fatal("the mismatch-and-enrollment transaction did not start within the row's three-second hold")
		}
		testwait.WithinPolling(t, time.Second, testwait.Poll, "the recorder's backend to wait on the enrollment barrier", func() bool {
			queued, err := storetest.QueuedBehind(held, holder, pid)
			if err != nil {
				t.Fatalf("inspect the held recorder: %v", err)
			}
			return queued
		})
		var response *httptest.ResponseRecorder
		select {
		case response = <-answered:
		case <-held.Done():
			t.Fatal("the HTTP response waited for the recorder: no answer within the row's three-second hold, shorter than its five-second deadline")
		}
		if queued, err := storetest.QueuedBehind(held, holder, pid); err != nil || !queued {
			t.Fatalf("the recorder was not still blocked when HTTP answered: queued=%t error=%v", queued, err)
		}
		if err := holder.Rollback(context.Background()); err != nil {
			t.Fatalf("release the enrollment barrier before the record deadline: %v", err)
		}
		rig.settle(t)
		if response.Code != http.StatusOK || response.Body.String() != today.Body.String() {
			t.Errorf("the response while recording was blocked was %d %s, want the comparison-off 200 %s",
				response.Code, response.Body.String(), today.Body.String())
		}
		if counted := rig.outcomes(t); !maps.Equal(counted, map[string]int64{"mismatch": 1, "head_absent": 1}) {
			t.Errorf("the nonblocking read counted %v, want one mismatch and one head_absent", counted)
		}
		want := map[string][2]string{
			differing + "/ci.state": {"fail", "pass"}, differing + "/ci.case": {"failure", "success"},
			differing + "/result.verdict":    {"fail", "pass"},
			differing + "/result.observed":   {ciParityObserved("failure", "Broken\nIt broke.", ""), ciParityObserved("success", "", ciRunURL(151))},
			differing + "/result.actor_id":   {"another-app", "github-actions"},
			differing + "/result.created_at": {ciParityCompletedAt.Add(time.Hour).Format(time.RFC3339Nano), ciParityCompletedAt.Format(time.RFC3339Nano)},
			differing + "/run.url":           {"", ciRunURL(151)},
			absent + "/head_absent":          {"", "152 completed success"},
		}
		fields := map[string][2]string{}
		for _, row := range rig.mismatches(t, issue) {
			if row.block != "c1" || row.repo != ciParityRepo || row.count != 1 {
				t.Errorf("the committed record has an unexpected mismatch: %+v", row)
			}
			fields[row.head+"/"+row.field] = [2]string{row.copy, row.github}
		}
		if !maps.Equal(fields, want) {
			t.Errorf("after release the transaction committed fields (copy, GitHub) %q, want every difference %q", fields, want)
		}
		var enrolled, revised bool
		if err := rig.database.Pool.QueryRow(context.Background(),
			`select enrolled_at is not null, revision is not null from ci_heads where repo = $1 and head_sha = $2`,
			ciParityRepo, absent).Scan(&enrolled, &revised); err != nil {
			t.Fatalf("read the enrollment committed by the released recorder: %v", err)
		}
		if !enrolled || revised {
			t.Errorf("the released recorder left the absent head enrolled %t with a revision %t, want enrolled with no revision", enrolled, revised)
		}
	})
}

// TestAFailedCopyReadServesTodaysAnswer: Once the copy's read fails - its table of checks gone
// from under it - the read answers 200 with the answer it gave while the copy could be read, and
// counts copy_unreadable: a failed read of the copy is an outcome of the comparison, never an error
// of the read.
func TestAFailedCopyReadServesTodaysAnswer(t *testing.T) {
	t.Parallel()
	rig := newCIParityRig(t)
	standingResultsClock(rig.served)
	issue := rig.issue(t, "A copy that cannot be read")
	const sha = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
	rig.open(t, issue, 6, sha)
	rig.lists(sha, completedRun(61, ciParityRunName, "success"))
	rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(61, "success")))
	target := "/api/v1/issues/" + issue + "/results"
	read, counted := rig.readAt(t, target)
	if read.Code != http.StatusOK || len(counted) != 1 || counted["match"] != 1 {
		t.Fatalf("the read of a copy that can be read: status=%d counted %v, want 200 and one match: %s", read.Code, counted, read.Body.String())
	}

	if _, err := rig.database.Pool.Exec(context.Background(), `alter table ci_head_checks rename to ci_head_checks_gone`); err != nil {
		t.Fatalf("take the copy's table of checks away: %v", err)
	}
	failed, counted := rig.readAt(t, target)
	if failed.Code != http.StatusOK {
		t.Fatalf("the read of a copy that cannot be read answered %d %s, want 200 with the answer from GitHub", failed.Code, failed.Body.String())
	}
	if failed.Body.String() != read.Body.String() {
		t.Fatalf("the read of a copy that cannot be read answered\n%s\nwant the answer it gave before\n%s", failed.Body.String(), read.Body.String())
	}
	if len(counted) != 1 || counted["copy_unreadable"] != 1 {
		t.Fatalf("the read of a copy that cannot be read counted %v, want one copy_unreadable", counted)
	}
}

// TestTheComparisonAddsOneStatementAndNoGitHubCall: With every cache of the read warm, the read of
// an issue whose check CI proves the copy holds, matching, makes exactly one statement more than the
// same read with the comparison left out - the copy's read - and asks GitHub nothing more. The
// statements counted are the request's own (countedRead), each batch one, and the read with the
// comparison left out makes the same count when read again. On each route, both read-only token
// kinds add zero statements and zero GitHub calls when comparison is enabled.
func TestTheComparisonAddsOneStatementAndNoGitHubCall(t *testing.T) {
	t.Parallel()
	trips := &roundTrips{}
	raw := storetest.Open(t)
	rig := newCIParityRigWithReadTokens(t, func(options *testServerOptions) {
		options.store = &store.Store{Pool: storetest.Traced(t, raw.Pool, trips, nil)}
		// The caller's identity is read on the untraced pool, so the count is the read's own.
		options.identity = headerIdentity(raw)
	})
	issue := rig.issue(t, "One statement more")
	const sha = "e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5"
	rig.open(t, issue, 5, sha)
	rig.lists(sha, completedRun(71, ciParityRunName, "success"))
	rig.revise(t, ciParityRevision(sha, 1, ciCopiedRun(71, "success")))
	awaitSettledDocuments(t, raw)
	target := "/api/v1/issues/" + issue + "/results"
	read := func(what string, off bool) ([]string, int64) {
		t.Helper()
		rig.served.ciParity.off = off
		trips.take()
		asked := rig.github.asked.Load()
		if response := countedGet(t, rig.handler, target); response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		rig.settle(t)
		return trips.take(), rig.github.asked.Load() - asked
	}

	read("the read that warms every cache", false)
	without, askedWithout := read("the read with the comparison left out", true)
	with, askedWith := read("the read with the comparison", false)
	again, askedAgain := read("the read with the comparison left out, again", true)
	if len(again) != len(without) || askedAgain != askedWithout {
		t.Fatalf("the read with the comparison left out made %d statements and %d GitHub calls, then %d and %d: the count is not the read's alone",
			len(without), askedWithout, len(again), askedAgain)
	}
	if askedWith != askedWithout {
		t.Errorf("the read asked GitHub %d times with the comparison and %d without, want no call more", askedWith, askedWithout)
	}
	if len(with) != len(without)+1 {
		t.Fatalf("the read made %d statements with the comparison and %d without, want exactly one more:\nwith: %q\nwithout: %q",
			len(with), len(without), with, without)
	}
	left := map[string]int{}
	for _, statement := range without {
		left[statement]++
	}
	var added []string
	for _, statement := range with {
		if left[statement] > 0 {
			left[statement]--
			continue
		}
		added = append(added, statement)
	}
	if len(added) != 1 || !regexp.MustCompile(`(?is)\bleft\s+join\s+ci_heads\b`).MatchString(added[0]) {
		t.Fatalf("the comparison added the statements %q, want the copy's one read", added)
	}
	if rows := rig.mismatches(t, issue); len(rows) != 0 {
		t.Fatalf("a read whose copy matches recorded %+v, want nothing", rows)
	}

	for _, caller := range rig.readOnlyCallers(t) {
		for _, route := range []string{"/api/v1/issues/%s/results", "/api/v2/issues/%s/checks"} {
			t.Run(caller.who+" on "+fmt.Sprintf(route, "{key}"), func(t *testing.T) {
				target := fmt.Sprintf(route, issue)
				ciStatement := statementOf(`\b(ci_heads|ci_head_checks|ci_head_statuses|ci_parity_mismatches)\b`)
				readOnly := func(what string, off bool) ([]string, int64) {
					t.Helper()
					rig.served.ciParity.off = off
					trips.take()
					asked := rig.github.asked.Load()
					response, counted := rig.readRequest(t, caller.request(t, target))
					if response.Code != http.StatusOK {
						t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
					}
					if len(counted) != 0 {
						t.Errorf("%s counted %v, want no parity outcome", what, counted)
					}
					return trips.take(), rig.github.asked.Load() - asked
				}
				readOnly("the read-only read that warms every cache", true)
				without, askedWithout := readOnly("the read-only read with comparison off", true)
				with, askedWith := readOnly("the read-only read with comparison on", false)
				again, askedAgain := readOnly("the read-only read with comparison off, again", true)
				if len(again) != len(without) || askedAgain != askedWithout {
					t.Fatalf("the comparison-off read-only reads made %d/%d statements and %d/%d GitHub calls, want identical work",
						len(without), len(again), askedWithout, askedAgain)
				}
				if len(with) != len(without) || askedWith != askedWithout {
					t.Errorf("comparison-on read-only work was %d statements and %d GitHub calls, off was %d and %d, want zero added work:\non %q\noff %q",
						len(with), askedWith, len(without), askedWithout, with, without)
				}
				for _, statement := range with {
					if ciStatement.MatchString(statement) {
						t.Errorf("the read-only read sent a CI-copy statement: %s", statement)
					}
				}
			})
		}
	}
}
