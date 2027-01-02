package api_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/redact/credentials/credentialstest"
	"github.com/sjawhar/envoy/testpool"
)

const (
	reviewAccount       = "system:serviceaccount:example-ns:example-access-review"
	listenerAccount     = "system:serviceaccount:example-ns:example-listener"
	reviewCaller        = "access-review"
	listenerCaller      = "listener"
	grantLogSessionName = "grant-log-session"
	grantLogPodName     = "grant-log-pod"
	listedOwner         = "mallory@example.com"
)

func grantLogLines(t *testing.T, capture *logtest.Recorder) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, r := range capture.Records() {
		if r.Message != store.GrantLogMessage {
			continue
		}
		attrs := map[string]any{}
		r.Attrs(func(a slog.Attr) bool {
			attrs[a.Key] = a.Value.Any()
			return true
		})
		lines = append(lines, attrs)
	}
	return lines
}

type wireGrantLog struct {
	Events    []store.GrantLogEvent `json:"events"`
	NextAfter int64                 `json:"next_after"`
}

func newGrantLogServer(t *testing.T) (ts *testServer, reviewToken, listenerToken string) {
	t.Helper()
	ts = newTestServerWith(t, func(d *api.Deps) {
		d.APIAccounts[inCluster(reviewAccount)] = ciphertest.Caller(t, reviewCaller)
		d.APIAccounts[inCluster(listenerAccount)] = ciphertest.Caller(t, listenerCaller)
	})
	return ts, ts.accountToken(t, reviewAccount, "", time.Hour), ts.accountToken(t, listenerAccount, "", time.Hour)
}

func (ts *testServer) grantLog(t *testing.T, bearer string, params url.Values) (int, []byte) {
	t.Helper()
	return ts.req(t, http.MethodGet, "/v1/grant-log?"+params.Encode(), map[string]string{"Authorization": "Bearer " + bearer}, nil)
}

type grantLogPeriod struct{ since, until time.Time }

func (p grantLogPeriod) params() url.Values {
	return url.Values{"since": {p.since.Format(time.RFC3339)}, "until": {p.until.Format(time.RFC3339)}}
}

type grantLogFlow struct {
	enrollmentID, runtimeID string
	podEnrollmentID, podUID string
	granted                 wireCreateRequestResponse
	refused                 wireCreateRequestResponse
	approved                wireCreateRequestResponse
	podRequest              wireCreateRequestResponse
	grantID                 string
	reason                  string
}

func driveGrantLogFlow(t *testing.T, ts *testServer) grantLogFlow {
	t.Helper()
	flow := grantLogFlow{runtimeID: "box-grant-log", podUID: uuid.NewString(), reason: "close the quarter"}

	listed := policytest.ListedSecret("LISTED_KEY", testApprover, policy.TierAgent, listedOwner, "listed-v1")
	ts.Secrets.Put(listed)
	if status, body := ts.sessionReread(t, "LISTED_KEY"); status != http.StatusOK {
		t.Fatalf("reread LISTED_KEY = %d %s, want 200", status, body)
	}

	credentialID, machineKey := ts.mintLauncherCredential(t, testApprover, "example-host-devbox")
	sessionKey := newSigningKey(t)
	status, body := ts.launcher(t, machineKey, credentialID, http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "session", "runtime_id": flow.runtimeID, "operator": testApprover,
		"thumbprint": thumbprintOf(t, sessionKey), "session_id": grantLogSessionName,
	})
	if status != http.StatusCreated {
		t.Fatalf("POST /v1/enrollments = %d %s, want 201", status, body)
	}
	flow.enrollmentID = decode[wireEnrolled](t, body).EnrollmentID

	request := func(key *ecdsa.PrivateKey, enrollmentID, reason string, lifetime int, names ...string) wireCreateRequestResponse {
		t.Helper()
		object := signAgentSecretRequestFor(t, key, ts.URL, reason, lifetime, names...)
		status, body := ts.session(t, key, enrollmentID, http.MethodPost, "/v1/requests", map[string]any{"request": object})
		if status != http.StatusOK {
			t.Fatalf("POST /v1/requests (%v) = %d %s, want 200", names, status, body)
		}
		return decode[wireCreateRequestResponse](t, body)
	}

	flow.granted = request(sessionKey, flow.enrollmentID, flow.reason, 3600, "WORKER_TOKEN")
	if flow.granted.State != "granted" {
		t.Fatalf("WORKER_TOKEN = %+v, want granted at once", flow.granted)
	}
	flow.refused = request(sessionKey, flow.enrollmentID, flow.reason, 3600, "LISTED_KEY")
	if flow.refused.State != "denied" {
		t.Fatalf("LISTED_KEY = %+v, want denied: the secret lists who may ask for it", flow.refused)
	}
	flow.approved = request(sessionKey, flow.enrollmentID, flow.reason, 3600, "DEEL_API_KEY")
	if flow.approved.State != "pending" || flow.approved.RecordID == nil {
		t.Fatalf("DEEL_API_KEY = %+v, want a pending record", flow.approved)
	}
	ts.decide(t, testApprover, *flow.approved.RecordID, true)

	status, body = ts.session(t, sessionKey, flow.enrollmentID, http.MethodGet, "/v1/requests/"+flow.approved.RequestID, nil)
	read := decode[wireRequestStatus](t, body)
	if status != http.StatusOK || read.State != "granted" || read.GrantID == nil {
		t.Fatalf("GET /v1/requests/%s after approval = %d %s, want granted with a grant", flow.approved.RequestID, status, body)
	}
	flow.grantID = *read.GrantID

	if status, body := ts.session(t, sessionKey, flow.enrollmentID, http.MethodPost, "/v1/grants/"+flow.grantID+"/values", nil); status != http.StatusOK {
		t.Fatalf("POST /v1/grants/%s/values = %d %s, want 200", flow.grantID, status, body)
	}
	if status, body := ts.session(t, sessionKey, flow.enrollmentID, http.MethodPost, "/v1/grants/"+flow.grantID+"/revoke", nil); status != http.StatusOK {
		t.Fatalf("POST /v1/grants/%s/revoke = %d %s, want 200", flow.grantID, status, body)
	}

	daemonCredential, daemonKey := ts.mintServiceLauncherCredential(t)
	podKey := newSigningKey(t)
	status, body = ts.launcher(t, daemonKey, daemonCredential, http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "pod", "runtime_id": flow.podUID, "thumbprint": thumbprintOf(t, podKey),
		"pod_token": ts.podToken(t, workerAccount, flow.podUID), "session_id": grantLogPodName,
	})
	if status != http.StatusCreated {
		t.Fatalf("POST /v1/enrollments (pod) = %d %s, want 201", status, body)
	}
	flow.podEnrollmentID = decode[wireEnrolled](t, body).EnrollmentID
	flow.podRequest = request(podKey, flow.podEnrollmentID, "run the job", 3600, "WORKER_TOKEN")
	if flow.podRequest.State != "granted" {
		t.Fatalf("WORKER_TOKEN as the pod = %+v, want granted at once", flow.podRequest)
	}
	return flow
}

type auditRow struct {
	id                   int64
	kind, request, grant string
}

func (ts *testServer) auditRows(t *testing.T, period grantLogPeriod) []auditRow {
	t.Helper()
	rows, err := ts.Store.Pool.Query(context.Background(),
		`select id, kind, coalesce(request_id::text,''), coalesce(grant_id::text,'') from audit where at >= $1 and at < $2 order by id`,
		period.since, period.until)
	if err != nil {
		t.Fatalf("read the audit table: %v", err)
	}
	defer rows.Close()
	var out []auditRow
	for rows.Next() {
		var row auditRow
		if err := rows.Scan(&row.id, &row.kind, &row.request, &row.grant); err != nil {
			t.Fatalf("read the audit table: %v", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the audit table: %v", err)
	}
	return out
}

func closeGrantLogPeriod(t *testing.T, ts *testServer) grantLogPeriod {
	t.Helper()
	at := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	if _, err := ts.Store.Pool.Exec(context.Background(), fmt.Sprintf(`alter table audit alter column at set default '%s'::timestamptz`, at.Format(time.RFC3339))); err != nil {
		t.Fatalf("date the flow's audit rows in a closed period: %v", err)
	}
	return grantLogPeriod{since: at.Add(-time.Hour), until: at.Add(time.Hour)}
}

func eventFor(t *testing.T, events []store.GrantLogEvent, kind, requestID string) store.GrantLogEvent {
	t.Helper()
	var found []store.GrantLogEvent
	for _, ev := range events {
		if ev.Kind == kind && ev.RequestID == requestID {
			found = append(found, ev)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the grant log holds %d %s events for request %s, want exactly one", len(found), kind, requestID)
	}
	return found[0]
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestGrantLog(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	ts, reviewToken, listenerToken := newGrantLogServer(t)
	period := closeGrantLogPeriod(t, ts)
	flow := driveGrantLogFlow(t, ts)
	table := ts.auditRows(t, period)

	status, body := ts.grantLog(t, reviewToken, period.params())
	if status != http.StatusOK {
		t.Fatalf("GET /v1/grant-log as access-review = %d %s, want 200", status, body)
	}
	page := decode[wireGrantLog](t, body)

	t.Run("every audit row of the period, in id order", func(t *testing.T) {
		if len(page.Events) != len(table) {
			t.Fatalf("the grant log answered %d events for a period holding %d audit rows: the review reads every row or it is not a review",
				len(page.Events), len(table))
		}
		for i, ev := range page.Events {
			if ev.ID != table[i].id || ev.Kind != table[i].kind {
				t.Fatalf("event %d is %d %s, want the table's own row %d %s: the log is read in id order, which is write order",
					i, ev.ID, ev.Kind, table[i].id, table[i].kind)
			}
		}
		if !slices.ContainsFunc(page.Events, func(ev store.GrantLogEvent) bool { return ev.Kind == "enrollment.created" }) {
			t.Fatalf("the grant log holds no enrollment.created event: the review reads every audit row of the period, not only the requests")
		}
		if page.NextAfter != page.Events[len(page.Events)-1].ID {
			t.Fatalf("next_after = %d, want the last event's id %d", page.NextAfter, page.Events[len(page.Events)-1].ID)
		}
	})

	t.Run("a request event names its session, person, secrets and decision", func(t *testing.T) {
		ev := eventFor(t, page.Events, "request.created", flow.approved.RequestID)
		if ev.Session.Kind != "session" || ev.Session.SessionID != grantLogSessionName || ev.Session.RuntimeID != flow.runtimeID {
			t.Errorf("the approved request's session = %+v, want the session enrollment %s on %s", ev.Session, grantLogSessionName, flow.runtimeID)
		}
		if ev.Person != testApprover {
			t.Errorf("the approved request names person %q, want the operator %q", ev.Person, testApprover)
		}
		if ev.EnrollmentID != flow.enrollmentID {
			t.Errorf("the approved request names enrollment %q, want %q", ev.EnrollmentID, flow.enrollmentID)
		}
		want := []store.GrantLogSecret{{Name: "DEEL_API_KEY", Decision: "approval"}}
		if !slices.Equal(ev.Secrets, want) {
			t.Errorf("the approved request's secrets = %+v, want %+v", ev.Secrets, want)
		}
		if ev.State != "granted" || ev.Approver != testApprover || ev.DecidedBy != testApprover {
			t.Errorf("the approved request = state %q approver %q decided_by %q, want granted, approved and decided by %s",
				ev.State, ev.Approver, ev.DecidedBy, testApprover)
		}
		if ev.Reason != flow.reason || ev.LifetimeSeconds != 3600 {
			t.Errorf("the approved request = reason %q lifetime %d, want %q and 3600", ev.Reason, ev.LifetimeSeconds, flow.reason)
		}
		if ev.Service != "" || ev.ClaimedService != "" {
			t.Errorf("the approved request = service %q claimed_service %q, want neither: a person's own machine acts for no service", ev.Service, ev.ClaimedService)
		}
		granted := eventFor(t, page.Events, "request.granted", flow.approved.RequestID)
		if granted.Actor != "human:"+testApprover || granted.GrantID == "" {
			t.Errorf("the approval event = actor %q grant %q, want the approving person and the grant it opened", granted.Actor, granted.GrantID)
		}
	})

	t.Run("a pod's claimed service is not the service the broker verified", func(t *testing.T) {
		ev := eventFor(t, page.Events, "request.created", flow.podRequest.RequestID)
		if ev.Session.Kind != "pod" || ev.Session.RuntimeID != flow.podUID {
			t.Errorf("the pod's request session = %+v, want the pod %s", ev.Session, flow.podUID)
		}
		if ev.ClaimedService != "legion-daemon" {
			t.Errorf("the pod's request claimed_service = %q, want legion-daemon, which its launcher credential claims", ev.ClaimedService)
		}
		if ev.Service != "" {
			t.Errorf("the pod's request service = %q, want empty: BROKER_SERVICES maps the pod's account to nothing, so the broker verified no service for it", ev.Service)
		}
	})

	t.Run("the refused request says which rule refused it", func(t *testing.T) {
		ev := eventFor(t, page.Events, "request.created", flow.refused.RequestID)
		if ev.State != "denied" {
			t.Errorf("the refused request's state = %q, want denied", ev.State)
		}
		if !strings.Contains(ev.Detail, policy.ReasonRequesterNotListed) || strings.Contains(ev.Detail, "[redacted]") || ev.Redacted {
			t.Errorf("the refused request's detail = %q, redacted %t; want it to carry %q as written and redacted false: the review reads why a request was refused, and a secret's name before a colon is not a credential",
				ev.Detail, ev.Redacted, policy.ReasonRequesterNotListed)
		}
		want := []store.GrantLogSecret{{Name: "LISTED_KEY", Decision: "deny"}}
		if !slices.Equal(ev.Secrets, want) {
			t.Errorf("the refused request's secrets = %+v, want %+v", ev.Secrets, want)
		}
	})

	t.Run("paging by after and limit answers each row once", func(t *testing.T) {
		var got []int64
		after := int64(0)
		for pages := 0; ; pages++ {
			if pages > len(table) {
				t.Fatalf("paging the period did not end after %d pages", pages)
			}
			params := period.params()
			params.Set("limit", "2")
			if after > 0 {
				params.Set("after", strconv.FormatInt(after, 10))
			}
			status, body := ts.grantLog(t, reviewToken, params)
			if status != http.StatusOK {
				t.Fatalf("GET /v1/grant-log page %d = %d %s, want 200", pages, status, body)
			}
			answer := decode[wireGrantLog](t, body)
			for _, ev := range answer.Events {
				got = append(got, ev.ID)
			}
			if len(answer.Events) == 0 {
				if answer.NextAfter != after {
					t.Fatalf("an empty page answered next_after %d, want the request's own after %d", answer.NextAfter, after)
				}
				break
			}
			if answer.NextAfter != answer.Events[len(answer.Events)-1].ID {
				t.Fatalf("page %d answered next_after %d, want its last event's id %d", pages, answer.NextAfter, answer.Events[len(answer.Events)-1].ID)
			}
			after = answer.NextAfter
			if len(answer.Events) < 2 {
				break
			}
		}
		want := make([]int64, len(table))
		for i, row := range table {
			want[i] = row.id
		}
		if !slices.Equal(got, want) {
			t.Fatalf("paging answered %v, want every row of the period once, in id order: %v", got, want)
		}
	})

	t.Run("a limit above the cap, and one of zero, are both answered with the cap", func(t *testing.T) {
		bulk := seedBulkAudit(t, ts, 1200)
		params := bulk.params()
		params.Set("limit", "5000")
		status, body := ts.grantLog(t, reviewToken, params)
		if status != http.StatusOK {
			t.Fatalf("GET /v1/grant-log limit=5000 = %d %s, want 200", status, body)
		}
		first := decode[wireGrantLog](t, body)
		if len(first.Events) != 1000 {
			t.Fatalf("limit=5000 over a period of 1200 rows answered %d events, want the cap of 1000", len(first.Events))
		}
		if first.NextAfter != first.Events[999].ID {
			t.Fatalf("next_after = %d, want the thousandth event's id %d", first.NextAfter, first.Events[999].ID)
		}
		params.Set("after", strconv.FormatInt(first.NextAfter, 10))
		status, body = ts.grantLog(t, reviewToken, params)
		second := decode[wireGrantLog](t, body)
		if status != http.StatusOK || len(second.Events) != 200 {
			t.Fatalf("the second page = %d, %d events, want 200 and the period's remaining 200 rows", status, len(second.Events))
		}
		params.Del("after")
		params.Set("limit", "0")
		status, body = ts.grantLog(t, reviewToken, params)
		zero := decode[wireGrantLog](t, body)
		if status != http.StatusOK || len(zero.Events) != 1000 {
			t.Fatalf("limit=0 = %d with %d events, want 200 and the cap's 1000", status, len(zero.Events))
		}
	})

	t.Run("a period that has not closed is refused", func(t *testing.T) {
		params := url.Values{
			"since": {period.since.Format(time.RFC3339)},
			"until": {time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)},
		}
		status, body := ts.grantLog(t, reviewToken, params)
		if status != http.StatusBadRequest || decode[wireError](t, body).Code != "PERIOD_NOT_CLOSED" {
			t.Fatalf("an until a minute before now = %d %s, want 400 PERIOD_NOT_CLOSED: an audit id is not commit order", status, body)
		}
	})

	t.Run("a period or a cursor the broker cannot read is refused", func(t *testing.T) {
		for name, c := range map[string]struct {
			params url.Values
			code   string
			says   string
		}{
			"no since": {url.Values{"until": {period.until.Format(time.RFC3339)}}, "PERIOD_REQUIRED", "since"},
			"no until": {url.Values{"since": {period.since.Format(time.RFC3339)}}, "PERIOD_REQUIRED", "until"},
			"a since that is not a time": {url.Values{
				"since": {"last tuesday"}, "until": {period.until.Format(time.RFC3339)}}, "PERIOD_INVALID", "since"},
			"an until that is not a time": {url.Values{
				"since": {period.since.Format(time.RFC3339)}, "until": {"soon"}}, "PERIOD_INVALID", "until"},
			"an after that is not a number": {withParam(period.params(), "after", "first"), "PAGE_INVALID", "after"},
			"a negative after":              {withParam(period.params(), "after", "-1"), "PAGE_INVALID", "after"},
			"a limit that is not a number":  {withParam(period.params(), "limit", "lots"), "PAGE_INVALID", "limit"},
			"a negative limit":              {withParam(period.params(), "limit", "-5"), "PAGE_INVALID", "limit"},
		} {
			status, body := ts.grantLog(t, reviewToken, c.params)
			refusal := decode[wireError](t, body)
			if status != http.StatusBadRequest || refusal.Code != c.code || !strings.Contains(refusal.Error, c.says) {
				t.Errorf("%s = %d %s, want 400 %s naming %q", name, status, body, c.code, c.says)
			}
		}
	})

	t.Run("the broker logs one line per decision and grant end, and none per row read", func(t *testing.T) {
		uses := 0
		var logged []auditRow
		for _, row := range table {
			switch {
			case row.kind == "grant.used":
				uses++
			case strings.HasPrefix(row.kind, "request.") || row.kind == "grant.revoked" || row.kind == "grant.withheld":
				logged = append(logged, row)
			}
		}
		if uses == 0 {
			t.Fatal("the flow wrote no grant.used row, so the exclusion of a release from the log is not being tested against a real row")
		}
		lines := grantLogLines(t, capture)
		if len(lines) != len(logged) {
			t.Fatalf("the broker logged %d grant-log lines for %d audit rows of a logged kind: one line per decision and grant end, and no line for a release, an enrollment or a row this route read",
				len(lines), len(logged))
		}
		for i, line := range lines {
			kind, _ := line["kind"].(string)
			request, _ := line["request_id"].(string)
			if kind != logged[i].kind || request != logged[i].request {
				t.Fatalf("line %d is %s for request %q, want the audit row %s for %q, in the table's own order",
					i, kind, request, logged[i].kind, logged[i].request)
			}
		}
	})

	t.Run("no other caller reads the grant log", func(t *testing.T) {
		for name, bearer := range map[string]string{"dispatch": ts.uiToken, "listener": listenerToken} {
			t.Run("as "+name, func(t *testing.T) {
				status, body := ts.grantLog(t, bearer, period.params())
				if status != http.StatusForbidden || decode[wireError](t, body).Code != "ACCOUNT_LACKS_POWER" {
					t.Fatalf("GET /v1/grant-log as %s = %d %s, want 403 ACCOUNT_LACKS_POWER: the review's power is the review's alone", name, status, body)
				}
				if answer := decode[wireGrantLog](t, body); len(answer.Events) != 0 {
					t.Fatalf("the refusal to %s carried %d events", name, len(answer.Events))
				}
			})
		}
	})
}

func withParam(params url.Values, name, value string) url.Values {
	out := url.Values{}
	for k, v := range params {
		out[k] = v
	}
	out.Set(name, value)
	return out
}

func seedBulkAudit(t *testing.T, ts *testServer, n int) grantLogPeriod {
	t.Helper()
	at := time.Now().Add(-10 * 24 * time.Hour).UTC().Truncate(time.Second)
	if _, err := ts.Store.Pool.Exec(context.Background(),
		`insert into audit (at, kind, actor) select $1, 'grant.used', 'broker' from generate_series(1, $2)`, at, n); err != nil {
		t.Fatalf("seed %d audit rows: %v", n, err)
	}
	return grantLogPeriod{since: at.Add(-time.Hour), until: at.Add(time.Hour)}
}

type explainTracer struct {
	plain *pgxpool.Pool
	on    bool
	plans []string
	fails []error
}

func (e *explainTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !e.on || !strings.Contains(data.SQL, "from audit") {
		return ctx
	}
	rows, err := e.plain.Query(ctx, "explain (analyze, buffers) "+data.SQL, data.Args...)
	if err != nil {
		e.fails = append(e.fails, err)
		return ctx
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			e.fails = append(e.fails, err)
			return ctx
		}
		plan = append(plan, line)
	}
	if err := rows.Err(); err != nil {
		e.fails = append(e.fails, err)
		return ctx
	}
	e.plans = append(e.plans, strings.Join(plan, "\n"))
	return ctx
}

func (e *explainTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

const grantLogPage = 1000

// If this test fails because it is brittle, delete it.
func TestGrantLogPagesByPrimaryKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	databaseURL := storetest.URL(t)
	plain, err := testpool.NewPool(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open the plan pool: %v", err)
	}
	t.Cleanup(plain.Close)
	tracer := &explainTracer{plain: plain}
	traced, err := store.Open(ctx, databaseURL, func(config *pgxpool.Config) { config.ConnConfig.Tracer = tracer })
	if err != nil {
		t.Fatalf("open the traced pool: %v", err)
	}
	t.Cleanup(traced.Close)

	at := time.Now().Add(-30 * 24 * time.Hour).UTC().Truncate(time.Second)
	period := grantLogPeriod{since: at.Add(-time.Hour), until: at.Add(time.Hour)}
	seed := func(when time.Time, n int, kind string) {
		t.Helper()
		if _, err := plain.Exec(ctx, `insert into audit (at, kind, actor) select $1, $3, 'broker' from generate_series(1, $2)`, when, n, kind); err != nil {
			t.Fatalf("seed %d %s rows: %v", n, kind, err)
		}
	}
	const inside = 2500
	seed(period.since.Add(-24*time.Hour), 2000, "grant.used")
	seed(at, inside, "request.created")
	seed(period.until.Add(24*time.Hour), 2000, "grant.revoked")

	var want []int64
	rows, err := plain.Query(ctx, `select id from audit where at >= $1 and at < $2 order by id`, period.since, period.until)
	if err != nil {
		t.Fatalf("read the period's ids: %v", err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("read the period's ids: %v", err)
		}
		want = append(want, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the period's ids: %v", err)
	}
	if len(want) != inside {
		t.Fatalf("the period holds %d rows, want the %d seeded inside it", len(want), inside)
	}

	tracer.on = true
	var got []int64
	after := int64(0)
	for pages := 0; ; pages++ {
		if pages > inside/grantLogPage+2 {
			t.Fatalf("paging the period did not end after %d pages", pages)
		}
		events, err := store.ReadGrantLog(ctx, traced.Pool, store.GrantLogQuery{
			Since: period.since, Until: period.until, After: after, Limit: grantLogPage,
		})
		if err != nil {
			t.Fatalf("ReadGrantLog page %d: %v", pages, err)
		}
		for _, ev := range events {
			got = append(got, ev.ID)
		}
		if len(events) < grantLogPage {
			break
		}
		after = events[len(events)-1].ID
	}
	tracer.on = false

	if !slices.Equal(got, want) {
		t.Fatalf("paging answered %d ids, want the period's %d rows each once, in id order", len(got), len(want))
	}
	for _, err := range tracer.fails {
		t.Fatalf("explain the page: %v", err)
	}
	if len(tracer.plans) < 2 {
		t.Fatalf("the read was traced %d times, want a plan for each page", len(tracer.plans))
	}
	t.Log(fmt.Sprintf("explain (analyze, buffers), FIRST page of the period (%d rows before it, %d inside, %d after):\n%s",
		2000, inside, 2000, tracer.plans[0]))
	t.Log(fmt.Sprintf("explain (analyze, buffers), LAST page of the period:\n%s", tracer.plans[len(tracer.plans)-1]))
}

// TestGrantLogHidesACredentialInAnAuditRowsFreeText: the grant log answers each audit row's free
// text with each credential replaced by [redacted], and each event says in redacted whether this
// read replaced anything in it. A judged row whose reason and answers quote a token, a judged row
// whose not_applied quotes one, a judged row whose model answer a deleted line break joined to a
// curl login (the judge's write deletes the \n between DENY and curl, so DENYcurl -u joe:… is
// stored), and a release whose call reason and command hold credentials (a #21764 assignment
// before a comma, a #21980 cookie after an escaped quote), answer none of them and true. A clean
// judged row answers its detail as stored, in the order of the database's keys, and false, and so
// does a release whose call reason the write already redacted. The audit rows keep what was
// written. (The credentials are fixtures.)
func TestGrantLogHidesACredentialInAnAuditRowsFreeText(t *testing.T) {
	t.Parallel()
	ts, reviewToken, _ := newGrantLogServer(t)
	token := "Xk29" + "Lm7Qa4" + "Zr81Vw"
	quoted, hidden := "auth="+token+",mode=fast", "auth=[redacted],mode=fast"
	at := time.Now().Add(-10 * 24 * time.Hour).UTC().Truncate(time.Second)
	cookie := "Zq81" + "LmPw" + "Hk3q"
	login := "Wq27" + "pL9x" + "Tn4d"
	insert := func(kind, detail string) int64 {
		t.Helper()
		var id int64
		if err := ts.Store.Pool.QueryRow(t.Context(),
			`insert into audit (at, kind, actor, detail) values ($1, $2, 'broker', $3::jsonb) returning id`, at, kind, detail).Scan(&id); err != nil {
			t.Fatalf("insert a %s row: %v", kind, err)
		}
		return id
	}
	quotedID := insert("request.judged", `{"verdict":"deny","reason":"it asked for `+quoted+`","raw_answer":"DENY `+quoted+`","calls":[{"key":"AUTO_TOKEN","verdict":"deny","raw_answer":"`+quoted+`"}]}`)
	cleanID := insert("request.judged", `{"verdict":"allow","reason":"the request names its own repository","raw_answer":"ALLOW","calls":[{"key":"AUTO_TOKEN","verdict":"allow","raw_answer":"ALLOW"}]}`)
	usedID := insert("grant.used", `{"names":["AUTO_TOKEN"],"reason":"publish the docs site","call_reason":"retry with `+quoted+`","command":["sh","-c","curl -u joe:p\\\"q -b \"a=1; sid=`+cookie+`\" https://x.test"]}`)
	notAppliedID := insert("request.judged", `{"verdict":"grant","applied":false,"not_applied":"the decision was refused: `+quoted+`"}`)
	joinedID := insert("request.judged", `{"verdict":"deny","raw_answer":"DENYcurl -u joe:`+login+` https://x.test"}`)
	writtenID := insert("grant.used", `{"names":["AUTO_TOKEN"],"reason":"publish the docs site","call_reason":"retry with [redacted]","command":["make","docs"]}`)

	status, body := ts.grantLog(t, reviewToken, grantLogPeriod{since: at.Add(-time.Hour), until: at.Add(time.Hour)}.params())
	if status != http.StatusOK {
		t.Fatalf("GET /v1/grant-log = %d %s, want 200", status, body)
	}
	if strings.Contains(string(body), token) || strings.Contains(string(body), cookie) || strings.Contains(string(body), login) {
		t.Errorf("the grant log answers a credential: %s", body)
	}
	var page struct {
		Events []map[string]json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode the grant log: %v", err)
	}
	events := map[int64]map[string]json.RawMessage{}
	for _, event := range page.Events {
		var id int64
		if err := json.Unmarshal(event["id"], &id); err != nil {
			t.Fatalf("decode an event's id: %v", err)
		}
		events[id] = event
	}
	for id, want := range map[int64]bool{quotedID: true, cleanID: false, usedID: true, notAppliedID: true, joinedID: true, writtenID: false} {
		var redacted *bool
		if err := json.Unmarshal(events[id]["redacted"], &redacted); err != nil || redacted == nil || *redacted != want {
			t.Errorf("event %d's redacted = %s, want %t", id, events[id]["redacted"], want)
		}
	}

	var judged struct {
		Reason    string `json:"reason"`
		RawAnswer string `json:"raw_answer"`
		Calls     []struct {
			Key       string `json:"key"`
			RawAnswer string `json:"raw_answer"`
		} `json:"calls"`
	}
	if err := json.Unmarshal(events[quotedID]["raw"], &judged); err != nil {
		t.Fatalf("decode the judged row's detail: %v", err)
	}
	if judged.Reason != "it asked for "+hidden || judged.RawAnswer != "DENY "+hidden || len(judged.Calls) != 1 || judged.Calls[0].Key != "AUTO_TOKEN" || judged.Calls[0].RawAnswer != hidden {
		t.Errorf("the judged row's detail = %s, want each %q as %q and the call's key AUTO_TOKEN", events[quotedID]["raw"], quoted, hidden)
	}

	var used struct {
		CallReason string   `json:"call_reason"`
		Command    []string `json:"command"`
	}
	if err := json.Unmarshal(events[usedID]["raw"], &used); err != nil {
		t.Fatalf("decode the release's detail: %v", err)
	}
	if used.CallReason != "retry with "+hidden || len(used.Command) != 3 || used.Command[0] != "sh" || !strings.Contains(used.Command[2], "[redacted]") {
		t.Errorf("the release's detail = %s, want its call reason's credential and its command's cookie as [redacted]", events[usedID]["raw"])
	}

	var notApplied struct {
		NotApplied string `json:"not_applied"`
	}
	if err := json.Unmarshal(events[notAppliedID]["raw"], &notApplied); err != nil {
		t.Fatalf("decode the not-applied row's detail: %v", err)
	}
	if notApplied.NotApplied != "the decision was refused: "+hidden {
		t.Errorf("the not-applied row's detail = %s, want its not_applied as %q", events[notAppliedID]["raw"], "the decision was refused: "+hidden)
	}

	var joined struct {
		RawAnswer string `json:"raw_answer"`
	}
	if err := json.Unmarshal(events[joinedID]["raw"], &joined); err != nil {
		t.Fatalf("decode the joined row's detail: %v", err)
	}
	if want := "DENYcurl -u [redacted] https://x.test"; joined.RawAnswer != want {
		t.Errorf("the joined row's detail = %s, want its raw_answer as %q", events[joinedID]["raw"], want)
	}

	for _, id := range []int64{cleanID, writtenID} {
		var stored string
		if err := ts.Store.Pool.QueryRow(t.Context(), `select detail::text from audit where id = $1`, id).Scan(&stored); err != nil {
			t.Fatalf("read row %d: %v", id, err)
		}
		var want bytes.Buffer
		if err := json.Compact(&want, []byte(stored)); err != nil {
			t.Fatalf("compact row %d: %v", id, err)
		}
		if got := string(events[id]["raw"]); got != want.String() {
			t.Errorf("row %d's detail = %s, want it as stored: %s", id, got, want.String())
		}
	}

	for id, key := range map[int64]string{quotedID: "raw_answer", notAppliedID: "not_applied"} {
		var kept string
		if err := ts.Store.Pool.QueryRow(t.Context(), `select detail->>$2 from audit where id = $1`, id, key).Scan(&kept); err != nil {
			t.Fatalf("read row %d: %v", id, err)
		}
		if want := map[int64]string{quotedID: "DENY " + quoted, notAppliedID: "the decision was refused: " + quoted}[id]; kept != want {
			t.Errorf("row %d's %s = %q, want it as written, %q", id, key, kept, want)
		}
	}
}

// TestGrantLogHidesATokenADeletedLineBreakJoinedToAWord: the judge's write deletes the line break
// between a word and a token on the next line (record.Sanitize), so rows written so hold the
// token joined to the word (DENY and a Stripe key with nothing between), which a rule that starts
// at a word boundary does not read. An error the judge met quotes the answer it could not parse
// with Go's escapes, so there the line break is \n, whose n joins the token to a word, and an
// invisible rune inside the token is \u200b, which the write does not delete. The grant log
// answers a judged row whose raw answers hold a Stripe live key joined to DENY, whose errors
// quote it after an escaped line break and split by an escaped U+200B, and whose reason holds an
// OpenAI project key joined to a word, and a judged row whose reason holds an Authorization header
// joined to DENY and whose raw answer a Cookie header joined to a host's name, with no 8 bytes of
// any of those secrets and redacted true. The control is a judged row of readable words joined and escaped the same way, answered as stored
// and false. The audit rows keep what was written. (The keys are fixtures.)
func TestGrantLogHidesATokenADeletedLineBreakJoinedToAWord(t *testing.T) {
	t.Parallel()
	ts, reviewToken, _ := newGrantLogServer(t)
	stripe, openAI := credentialstest.SecretOf("a Stripe live key"), credentialstest.SecretOf("an OpenAI project key")
	at := time.Now().Add(-10 * 24 * time.Hour).UTC().Truncate(time.Second)
	insert := func(detail string) int64 {
		t.Helper()
		var id int64
		if err := ts.Store.Pool.QueryRow(t.Context(),
			`insert into audit (at, kind, actor, detail) values ($1, 'request.judged', 'broker', $2::jsonb) returning id`, at, detail).Scan(&id); err != nil {
			t.Fatalf("insert a judged row: %v", err)
		}
		return id
	}
	quoted := `the model's answer could not be read: invalid character 'D' looking for beginning of value: `
	joinedID := insert(`{"verdict":"deny","reason":"it quotes` + openAI + `","raw_answer":"DENY` + stripe + `","error":"` + quoted + `\"DENY\\n` + stripe + `\"",` +
		`"calls":[{"key":"AUTO_TOKEN","verdict":"deny","raw_answer":"DENY` + stripe + `","error":"` + quoted + `\"DENY ` + stripe[:16] + `\\u200b` + stripe[16:] + `\""}]}`)
	cleanID := insert(`{"verdict":"deny","reason":"the reason names no task","raw_answer":"DENYthe reason names no task","error":"` + quoted + `\"DENY\\nthe reason\\u200bnames no task\""}`)
	bearer, cookie := credentialstest.SecretOf("a Bearer Authorization header"), credentialstest.SecretOf("a Cookie header")
	headerID := insert(`{"verdict":"deny","reason":"DENYAuthorization: Bearer ` + bearer + `","raw_answer":"Host: app.exampleCookie: ` + cookie + `"}`)

	status, body := ts.grantLog(t, reviewToken, grantLogPeriod{since: at.Add(-time.Hour), until: at.Add(time.Hour)}.params())
	if status != http.StatusOK {
		t.Fatalf("GET /v1/grant-log = %d %s, want 200", status, body)
	}
	for name, key := range map[string]string{"the Stripe key": stripe, "the OpenAI key": openAI, "the Bearer token": bearer, "the cookie": cookie} {
		for i := 0; i+8 <= len(key); i++ {
			if strings.Contains(string(body), key[i:i+8]) {
				t.Errorf("the grant log answers %q of %s: %s", key[i:i+8], name, body)
				break
			}
		}
	}
	var page struct {
		Events []map[string]json.RawMessage `json:"events"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode the grant log: %v", err)
	}
	events := map[int64]map[string]json.RawMessage{}
	for _, event := range page.Events {
		var id int64
		if err := json.Unmarshal(event["id"], &id); err != nil {
			t.Fatalf("decode an event's id: %v", err)
		}
		events[id] = event
	}
	for id, want := range map[int64]bool{joinedID: true, headerID: true, cleanID: false} {
		var redacted *bool
		if err := json.Unmarshal(events[id]["redacted"], &redacted); err != nil || redacted == nil || *redacted != want {
			t.Errorf("event %d's redacted = %s, want %t", id, events[id]["redacted"], want)
		}
	}
	var joined struct {
		Reason    string `json:"reason"`
		RawAnswer string `json:"raw_answer"`
		Error     string `json:"error"`
		Calls     []struct {
			Error string `json:"error"`
		} `json:"calls"`
	}
	if err := json.Unmarshal(events[joinedID]["raw"], &joined); err != nil {
		t.Fatalf("decode the joined row's detail: %v", err)
	}
	if joined.Reason != "it quotes[redacted]" || joined.RawAnswer != "DENY[redacted]" {
		t.Errorf("the joined row's detail = %s, want its reason as %q and its raw_answer as %q", events[joinedID]["raw"], "it quotes[redacted]", "DENY[redacted]")
	}
	escapedBreak, escapedRune := quoted+`"DENY\n[redacted]"`, quoted+`"DENY [redacted]"`
	if joined.Error != escapedBreak || len(joined.Calls) != 1 || joined.Calls[0].Error != escapedRune {
		t.Errorf("the joined row's detail = %s, want its error as %q and its call's as %q", events[joinedID]["raw"], escapedBreak, escapedRune)
	}
	var stored string
	if err := ts.Store.Pool.QueryRow(t.Context(), `select detail::text from audit where id = $1`, cleanID).Scan(&stored); err != nil {
		t.Fatalf("read the clean row: %v", err)
	}
	var want bytes.Buffer
	if err := json.Compact(&want, []byte(stored)); err != nil {
		t.Fatalf("compact the clean row: %v", err)
	}
	if got := string(events[cleanID]["raw"]); got != want.String() {
		t.Errorf("the clean row's detail = %s, want it as stored: %s", got, want.String())
	}
	var kept string
	if err := ts.Store.Pool.QueryRow(t.Context(), `select detail->>'raw_answer' from audit where id = $1`, joinedID).Scan(&kept); err != nil {
		t.Fatalf("read the joined row: %v", err)
	}
	if kept != "DENY"+stripe {
		t.Errorf("the joined row's raw_answer = %q, want it as written", kept)
	}
}

// TestGrantLogAnswersARowTheJudgeWroteAsStored: the judge writes each text through
// requests.SanitizeRedacted, whose last read of the cleaned text is the grant log's own, so a row
// of such texts holds no piece of a key in the database and the grant log answers it as stored,
// with redacted false. The texts hold a Stripe live key on the line after DENY with an invisible
// rune (U+200B) inside its prefix sk_, in the model's answer, in its reason and in the errors of a
// check and of a state read; an error that quotes an answer of escaped JSON with that key in it,
// escapes and all, once more; and a Tailscale key with U+200B after its first characters, where
// the piece before the rune is a whole token of its known form (tskey-). The control is the
// database read of the same row, which must find the rows as the write left them. (The keys are
// fixtures.)
func TestGrantLogAnswersARowTheJudgeWroteAsStored(t *testing.T) {
	t.Parallel()
	ts, reviewToken, _ := newGrantLogServer(t)
	stripe, tailscale := credentialstest.SecretOf("a Stripe live key"), credentialstest.SecretOf("a Tailscale auth key")
	split := stripe[:3] + "\u200b" + stripe[3:]
	answer := func(text string) string { return requests.SanitizeRedacted(text, requests.JudgeAnswerRunes) }
	detail, err := json.Marshal(map[string]any{
		"verdict":    "deny",
		"reason":     requests.SanitizeRedacted("it quotes\n"+split, record.MaxReasonRunes),
		"raw_answer": answer("DENY\n" + split),
		"error": answer("the model run ended in malformed: invalid character: " +
			strconv.Quote(`{"reason":"DENY\n`+stripe[:3]+`\u200b`+stripe[3:])),
		"not_pending": answer("the request's state could not be read: the store answered\n" + split),
		"checks":      []map[string]any{{"check": "policy", "passed": false, "detail": answer("the policy could not be re-read: the store answered\n" + split)}},
		"calls":       []map[string]any{{"key": "AUTO_TOKEN", "verdict": "deny", "raw_answer": answer("DENY " + tailscale[:14] + "\u200b" + tailscale[14:])}},
	})
	if err != nil {
		t.Fatalf("encode the row: %v", err)
	}
	at := time.Now().Add(-10 * 24 * time.Hour).UTC().Truncate(time.Second)
	var id int64
	if err := ts.Store.Pool.QueryRow(t.Context(),
		`insert into audit (at, kind, actor, detail) values ($1, 'request.judged', 'broker', $2::jsonb) returning id`, at, string(detail)).Scan(&id); err != nil {
		t.Fatalf("insert a judged row: %v", err)
	}
	var stored string
	if err := ts.Store.Pool.QueryRow(t.Context(), `select detail::text from audit where id = $1`, id).Scan(&stored); err != nil {
		t.Fatalf("read the row: %v", err)
	}
	status, body := ts.grantLog(t, reviewToken, grantLogPeriod{since: at.Add(-time.Hour), until: at.Add(time.Hour)}.params())
	if status != http.StatusOK {
		t.Fatalf("GET /v1/grant-log = %d %s, want 200", status, body)
	}
	for what, text := range map[string]string{"the stored row": stored, "the grant log": string(body)} {
		for name, key := range map[string]string{"the Stripe key": stripe, "the Tailscale key": tailscale} {
			for i := 0; i+8 <= len(key); i++ {
				if strings.Contains(text, key[i:i+8]) {
					t.Errorf("%s holds %q of %s: %s", what, key[i:i+8], name, text)
					break
				}
			}
		}
	}
	if marks := strings.Count(stored, "[redacted]"); marks < 6 {
		t.Errorf("the stored row holds %d [redacted], want one in each of the 6 places a key was: %s", marks, stored)
	}
	var page struct {
		Events []struct {
			ID       int64           `json:"id"`
			Raw      json.RawMessage `json:"raw"`
			Redacted *bool           `json:"redacted"`
		} `json:"events"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode the grant log: %v", err)
	}
	var want bytes.Buffer
	if err := json.Compact(&want, []byte(stored)); err != nil {
		t.Fatalf("compact the row: %v", err)
	}
	found := false
	for _, event := range page.Events {
		if event.ID != id {
			continue
		}
		found = true
		if event.Redacted == nil || *event.Redacted || string(event.Raw) != want.String() {
			t.Errorf("the grant log answers the row as %s with redacted %v; want it as stored, %s, and false", event.Raw, event.Redacted, want.String())
		}
	}
	if !found {
		t.Fatalf("the grant log answers no event %d: %s", id, body)
	}
}
