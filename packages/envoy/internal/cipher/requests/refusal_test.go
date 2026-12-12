package requests

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// recordedAttempt supplies the real answer recorder's context to a private
// machine operation. It defines no handler/status/body contract and mints no ID
// of its own; canonical HTTP assertions remain at the wire integration boundary.
func recordedAttempt(t *testing.T, run func(context.Context) error) (id string, err error) {
	t.Helper()
	answer.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		id = answer.FromContext(r.Context()).ID()
		err = run(r.Context())
	}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "http://broker.example/v1/requests", nil).WithContext(t.Context()))
	if id == "" {
		t.Fatal("the existing answer recorder supplied no identity")
	}
	return id, err
}

type observedRefusal struct {
	id                                      int64
	at                                      time.Time
	kind                                    audit.Kind
	enrollment, request, grant, actor, xact string
	detail                                  audit.RefusalDetail
	facts                                   audit.Facts
}

func refusalsForAnswer(t *testing.T, m *Machine, answerID string) []observedRefusal {
	t.Helper()
	rows, err := m.Store.Pool.Query(t.Context(), `select id, at, kind, coalesce(enrollment_id::text,''),
		coalesce(request_id::text,''), coalesce(grant_id::text,''), actor, xact_id::text, detail, facts
		from audit where detail->>'answer_id'=$1 order by id`, answerID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var observed []observedRefusal
	for rows.Next() {
		var row observedRefusal
		var detail, facts []byte
		if err := rows.Scan(&row.id, &row.at, &row.kind, &row.enrollment, &row.request, &row.grant, &row.actor, &row.xact, &detail, &facts); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(detail, &row.detail); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(facts, &row.facts); err != nil {
			t.Fatal(err)
		}
		observed = append(observed, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return observed
}

func requirePrivateRefusal(t *testing.T, m *Machine, answerID string, kind audit.Kind, code, enrollmentID string) observedRefusal {
	t.Helper()
	rows := refusalsForAnswer(t, m, answerID)
	if len(rows) != 1 {
		t.Fatalf("answer %s has %d rows; want exactly one typed refusal", answerID, len(rows))
	}
	row := rows[0]
	if row.kind != kind || row.enrollment != enrollmentID || row.actor != "session:"+enrollmentID || row.detail.AnswerID != answerID || row.detail.Code != code || row.detail.Stage == "" || row.xact == "" {
		t.Fatalf("persisted refusal = %+v; want %s/%s for caller %s and its recorder's answer", row, kind, code, enrollmentID)
	}
	return row
}

// relayRefusalMachine runs the machine's SQL through the real wire relay on one
// connection, so a test can identify the request's own backend or lose its COMMIT.
func relayRefusalMachine(t *testing.T, m *Machine) *pgrelay.Relay {
	t.Helper()
	original := m.Store.Pool
	server, err := url.Parse(original.Config().ConnString())
	if err != nil {
		t.Fatal("the isolated test database URL does not parse")
	}
	relay := pgrelay.Start(t, server.Host)
	through, err := relay.URL(original.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	relayed, err := store.Open(t.Context(), through, func(cfg *pgxpool.Config) { cfg.MaxConns, cfg.MinConns, cfg.MinIdleConns = 1, 0, 0 })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relayed.Close)
	m.Store.Pool = relayed.Pool
	t.Cleanup(func() { m.Store.Pool = original })
	return relay
}

// installRefusalFault uses the actual INSERT/deferred-COMMIT fixtures or loses
// the real COMMIT on the existing relay. The cut is armed only once a capturing
// refusal INSERT runs, so earlier retained observations and independent cleanup
// commits are not mistaken for the deciding transaction.
func installRefusalFault(t *testing.T, m *Machine, kind audit.Kind, mode string) (requireFired func(), restore func()) {
	t.Helper()
	switch mode {
	case "append", "commit":
		function := `create function private_refusal_fault() returns trigger language plpgsql as $$ begin
			perform nextval('private_refusal_fault_seen'); raise exception 'private refusal audit failure' using errcode='23514'; end $$`
		trigger := fmt.Sprintf(`create trigger private_refusal_fault before insert on audit for each row when (new.kind='%s') execute function private_refusal_fault()`, kind)
		if mode == "commit" {
			trigger = fmt.Sprintf(`create constraint trigger private_refusal_fault after insert on audit deferrable initially deferred for each row when (new.kind='%s') execute function private_refusal_fault()`, kind)
		}
		if _, err := m.Store.Pool.Exec(t.Context(), `create sequence private_refusal_fault_seen;`+function+`;`+trigger); err != nil {
			t.Fatal(err)
		}
		restore = sync.OnceFunc(func() {
			if _, err := m.Store.Pool.Exec(context.Background(), `drop trigger private_refusal_fault on audit; drop function private_refusal_fault()`); err != nil {
				t.Errorf("remove this fixture's refusal fault: %v", err)
			}
		})
		t.Cleanup(restore)
		return func() {
			var fired bool
			if err := m.Store.Pool.QueryRow(t.Context(), `select is_called from private_refusal_fault_seen`).Scan(&fired); err != nil || !fired {
				t.Fatalf("the real %s fault did not fire: %t, %v", mode, fired, err)
			}
		}, restore
	case "before", "after":
		relay := relayRefusalMachine(t, m)
		var target atomic.Uint32
		type report struct {
			cut <-chan pgrelay.Cut
			err error
		}
		reports := make(chan report, 1)
		stop := relay.Steer(func(start pgrelay.StatementStart) pgrelay.Steering {
			if strings.HasSuffix(strings.TrimSpace(start.SQL), "returning at, id") && target.CompareAndSwap(0, start.PID) && mode == "after" {
				cut, err := relay.Arm(start.PID, pgrelay.CommitAnswer)
				reports <- report{cut, err}
			}
			if mode == "before" && start.PID == target.Load() && strings.EqualFold(strings.TrimSpace(start.SQL), "commit") {
				return pgrelay.Steering{Lose: pgrelay.LoseBeforeSend}
			}
			return pgrelay.Steering{}
		})
		t.Cleanup(stop)
		return func() {
			if target.Load() == 0 {
				t.Fatal("no real capturing refusal INSERT reached the fault")
			}
			if mode == "after" {
				report := testwait.Receive(t, "the refusal COMMIT cut to be armed", reports)
				if report.err != nil {
					t.Fatal(report.err)
				}
				if cut := testwait.Receive(t, "the real refusal COMMIT reply to be lost", report.cut); cut.PID != target.Load() || cut.Dropped == 0 {
					t.Fatalf("wrong COMMIT cut: %+v", cut)
				}
			} else {
				steered := relay.Steered()
				if len(steered) != 1 || steered[0].PID != target.Load() || steered[0].Steered != pgrelay.ActionLoseBefore {
					t.Fatalf("the refusal COMMIT was not lost before execution: %+v", steered)
				}
			}
		}, stop
	default:
		t.Fatalf("unknown test fault %q", mode)
		return nil, nil
	}
}

func requireOperationalAuditFailure(t *testing.T, err error, mode string) {
	t.Helper()
	want := store.ErrAuditUnavailable
	if mode == "before" || mode == "after" {
		want = store.ErrAuditOutcomeUnknown
	}
	if !errors.Is(err, want) || IsRefusal(err) {
		t.Fatalf("%s audit failure = %v, IsRefusal=%t; want only operational %v", mode, err, IsRefusal(err), want)
	}
}

func TestPendingRefusalAndBrokerMovedEndsCommitTogether(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"success", "append", "commit", "before", "after"} {
		t.Run(mode, func(t *testing.T) {
			capture, m, enr, key, _ := newGrantLogFixture(t, "private-pending-"+mode)
			verifies, stale := staleAfterOneThatVerifies(t, m, enr, key)
			// Use the real Replay of a new Service, whose first pool Replay prunes,
			// rather than the older fixture's insert-only replay mirror.
			m.Replay = (&enroll.Service{Store: m.Store}).Replay
			expired := uuid.NewString()
			if _, err := m.Store.Pool.Exec(t.Context(), `insert into proof_jtis(jti,expires_at) values($1,now()-interval '1 minute')`, expired); err != nil {
				t.Fatal(err)
			}
			compact := signRequestFor(t, m, key, 600, "DEEL_API_KEY")
			object, err := record.VerifyRequestObject(compact, m.Audience, m.Skew, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			var fired func()
			if mode != "success" {
				fired, _ = installRefusalFault(t, m, audit.KindRequestRefused, mode)
			}
			answerID, err := recordedAttempt(t, func(ctx context.Context) error {
				request, err := m.Create(ctx, enr, compact, "")
				if request.ID != "" || request.GrantID != nil {
					t.Errorf("a refused Create returned a request/grant: %+v", request)
				}
				return err
			})
			if mode == "success" {
				if !errors.Is(err, ErrRequestPending) {
					t.Fatalf("pending conflict = %v", err)
				}
			} else {
				requireOperationalAuditFailure(t, err, mode)
				fired()
			}
			durable := mode == "success" || mode == "after"
			if durable {
				requireEndedAsBrokerMoved(t, m, stale)
				requireStillPending(t, m, verifies, 1)
				row := requirePrivateRefusal(t, m, answerID, audit.KindRequestRefused, "REQUEST_PENDING", enr)
				if row.request != verifies.ID || row.grant != "" {
					t.Fatalf("pending refusal names the wrong rows: %+v", row)
				}
				var cancelledXact string
				if err := m.Store.Pool.QueryRow(t.Context(), `select xact_id::text from audit where request_id=$1 and kind='request.cancelled'`, stale.ID).Scan(&cancelledXact); err != nil || cancelledXact != row.xact {
					t.Fatalf("pending cancellation/refusal transactions = %q/%q, %v", cancelledXact, row.xact, err)
				}
				var sameTerminal bool
				if err := m.Store.Pool.QueryRow(t.Context(), `select xmin::text = (($2::numeric % 4294967296)::bigint)::text from credential_request_events where record_id=$1 and event='cancelled'`, *stale.RecordID, row.xact).Scan(&sameTerminal); err != nil || !sameTerminal {
					t.Fatalf("the terminal event did not join the refusal transaction: %t, %v", sameTerminal, err)
				}
			} else {
				requireStillPending(t, m, stale, 0)
				requireStillPending(t, m, verifies, 0)
				if rows := refusalsForAnswer(t, m, answerID); len(rows) != 0 {
					t.Fatalf("failed pending decision kept refusal rows: %+v", rows)
				}
				if lines := brokerMovedLines(t, capture); len(lines) != 0 {
					t.Fatalf("failed pending decision claimed completed cancellations: %+v", lines)
				}
			}
			var spent int
			var pruned bool
			if err := m.Store.Pool.QueryRow(t.Context(), `select (select count(*) from proof_jtis where jti=$1), not exists(select from proof_jtis where jti=$2)`, object.JTI, expired).Scan(&spent, &pruned); err != nil || spent != 1 || !pruned {
				t.Fatalf("independent Replay effects = spent %d, pruned %t, %v; want both preserved", spent, pruned, err)
			}
			var kept time.Time
			if err := m.Store.Pool.QueryRow(t.Context(), `select expires_at from proof_jtis where jti=$1`, object.JTI).Scan(&kept); err != nil || !kept.Equal(object.Expires.Add(m.Skew+jtiRetentionMargin)) {
				t.Fatalf("the spent body JTI kept %v, %v; want the complete acceptance window", kept, err)
			}
			if _, err := m.Create(t.Context(), enr, compact, ""); !errors.Is(err, record.ErrRequestInvalid) {
				t.Fatalf("the already-spent signed body became reusable: %v", err)
			}
		})
	}
}

func TestCreateRefusalsKeepTheirPolicyOriginCodes(t *testing.T) {
	t.Parallel()
	for _, which := range []string{"unknown", "refused profile", "source served only through profiles"} {
		t.Run(which, func(t *testing.T) {
			m, enr, key, _ := newFixture(t)
			name, code, want := "NO_SUCH_SECRET", "UNKNOWN_SECRET", policy.ErrUnknownSecret
			switch which {
			case "refused profile":
				rollProfiles(t, m, policytest.KindsFile(`{"name":"BROKEN_PROFILE","source":"NO_SUCH_SOURCE","proxy":"example"}`))
				name, code, want = "BROKEN_PROFILE", "PROFILE_REFUSED", policy.ErrProfileRefused
			case "source served only through profiles":
				rollProfiles(t, m, policytest.KindsFile(`{"name":"ONLY_PROFILE","source":"AUTO_TOKEN","proxy":"example"}`))
				name, code, want = "AUTO_TOKEN", "SERVED_ONLY_AS_PROFILES", policy.ErrServedOnlyAsProfiles
			}
			id, err := recordedAttempt(t, func(ctx context.Context) error {
				_, err := m.Create(ctx, enr, signRequest(t, m, key, "read the requested name", name), "")
				return err
			})
			if !errors.Is(err, want) || !errors.Is(err, policy.ErrUnknownSecret) {
				t.Fatalf("Create(%s) = %v; want the actual own-kind and unknown-name error relationship", name, err)
			}
			row := requirePrivateRefusal(t, m, id, audit.KindRequestRefused, code, enr)
			if row.request != "" || row.grant != "" || row.facts.State != "" {
				t.Fatalf("a refused new name fabricated request/grant facts: %+v", row)
			}
			var requests, grants int
			if err := m.Store.Pool.QueryRow(t.Context(), `select (select count(*) from requests), (select count(*) from grants)`).Scan(&requests, &grants); err != nil || requests != 0 || grants != 0 {
				t.Fatalf("refused name left requests=%d grants=%d, %v", requests, grants, err)
			}
		})
	}
}

// memberKindDuring runs during once, on the first member-kind read, before it
// asks the real Dispatch client: an external read that sits between a Create's
// first SQL input snapshot and its deciding transaction.
type memberKindDuring struct {
	*projectaccess.Client
	once   *sync.Once
	during func(context.Context) error
	err    *error
}

func (a memberKindDuring) MemberKind(ctx context.Context, person string) (string, error) {
	a.once.Do(func() { *a.err = a.during(ctx) })
	return a.Client.MemberKind(ctx, person)
}

// TestChangedSQLInputsLeaveNoCompletedDecision changes a selected SQL input, the
// enrollment's withheld names, during an actual external read that follows the
// decision's first snapshot. The revalidation under the existing lock order
// leaves no completed refusal, use, ending or value; the next explicit attempt
// decides on the current inputs.
func TestChangedSQLInputsLeaveNoCompletedDecision(t *testing.T) {
	t.Parallel()
	withhold := func(m *Machine, enr string) func(context.Context) error {
		return func(ctx context.Context) error {
			_, err := m.Store.Pool.Exec(ctx, `insert into withheld_secrets (enrollment_id, name) values ($1, 'SHARED_KEY')`, enr)
			return err
		}
	}
	t.Run("a request refusal", func(t *testing.T) {
		m, enr, key, _ := newFixture(t)
		dispatch := projectaccesstest.NewServer(t, nil, map[string]string{fixtureOperator: projectaccess.MemberFull})
		var duringErr error
		m.Projects = memberKindDuring{Client: projectaccess.New(dispatch.URL, dispatch.Account, nil), once: &sync.Once{}, during: withhold(m, enr), err: &duringErr}
		ask := func(ctx context.Context) error {
			_, err := m.Create(ctx, enr, signRequest(t, m, key, "read the requested name", "NO_SUCH_SECRET"), "")
			return err
		}
		id, err := recordedAttempt(t, ask)
		if duringErr != nil || !errors.Is(err, errDecisionInputsChanged) || IsRefusal(err) {
			t.Fatalf("Create across a changed withheld set = %v (change %v); want only the operational changed-input result", err, duringErr)
		}
		if rows := refusalsForAnswer(t, m, id); len(rows) != 0 {
			t.Fatalf("a changed-input Create kept refusal rows: %+v", rows)
		}
		id, err = recordedAttempt(t, ask)
		if !errors.Is(err, policy.ErrUnknownSecret) {
			t.Fatalf("the next explicit Create = %v; want its decided UNKNOWN_SECRET refusal", err)
		}
		requirePrivateRefusal(t, m, id, audit.KindRequestRefused, "UNKNOWN_SECRET", enr)
	})
	t.Run("a credential release", func(t *testing.T) {
		m, enr, key, _ := newFixture(t)
		_, grant := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
		var duringErr error
		m.Secrets = retagDuringRead{Reader: m.Secrets, once: &sync.Once{}, err: &duringErr, during: withhold(m, enr)}
		id, err := recordedAttempt(t, func(ctx context.Context) error {
			release, err := m.Values(ctx, grant, enr, ReleaseCall{})
			if release.Values != nil || release.Airlock != nil {
				t.Errorf("a changed-input release returned %+v", release)
			}
			return err
		})
		if duringErr != nil || !errors.Is(err, errDecisionInputsChanged) || IsRefusal(err) {
			t.Fatalf("Values across a changed withheld set = %v (change %v); want only the operational changed-input result", err, duringErr)
		}
		if rows := refusalsForAnswer(t, m, id); len(rows) != 0 {
			t.Fatalf("a changed-input release kept refusal rows: %+v", rows)
		}
		if by, ends := endedForGood(t, m, grant); by != "" || ends != 0 || len(grantUsedDetails(t, m, grant)) != 0 {
			t.Fatalf("a changed-input release completed an ending (%q, %d) or a use", by, ends)
		}
		if release, err := m.Values(t.Context(), grant, enr, ReleaseCall{}); err != nil || releasedValue(release, "AUTO_TOKEN") == "" {
			t.Fatalf("the next explicit release = %+v, %v; want the value on the current inputs", release, err)
		}
	})
}

// The reuse search commits an obsolete candidate's ending before deciding a new
// request. A later pending conflict, including a failed refusal audit, cannot
// undo that earlier grant.revoked transaction.
func TestReuseCandidateEndingSurvivesLaterRequestRefusal(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"success", "append", "commit", "before", "after"} {
		t.Run(mode, func(t *testing.T) {
			_, m, enr, key, approver := newGrantLogFixture(t, "private-reuse-"+mode)
			rollProfiles(t, m, kindFile(baseKind, "DEEL_API_KEY"))
			granted, err := m.Create(t.Context(), enr, signRequestFor(t, m, key, 600, "DEEL_API_KEY"), "")
			if err != nil || granted.State != "pending" || granted.RecordID == nil {
				t.Fatalf("prepare the reusable candidate: %+v, %v", granted, err)
			}
			decision, err := m.ApplyDecision(t.Context(), *granted.RecordID, true, approver)
			if err != nil || decision.GrantID == "" {
				t.Fatalf("approve the reusable candidate: %+v, %v", decision, err)
			}
			pending, err := m.Create(t.Context(), enr, signRequestFor(t, m, key, 900, "DEEL_API_KEY"), "")
			if err != nil || pending.State != "pending" || pending.RecordID == nil || pending.ID == granted.ID {
				t.Fatalf("prepare the different pending request: %+v, %v", pending, err)
			}
			rollProfiles(t, m, policytest.KindsFile(`{"name":"DEEL_API_KEY","proxy":"github"}`))
			var fired func()
			if mode != "success" {
				fired, _ = installRefusalFault(t, m, audit.KindRequestRefused, mode)
			}
			id, err := recordedAttempt(t, func(ctx context.Context) error {
				request, err := m.Create(ctx, enr, signRequestFor(t, m, key, 600, "DEEL_API_KEY"), "")
				if request.ID != "" || request.GrantID != nil {
					t.Errorf("the later refusal returned a request or grant: %+v", request)
				}
				return err
			})
			if mode == "success" {
				if !errors.Is(err, ErrRequestPending) {
					t.Fatalf("the later request = %v; want the different request's pending conflict", err)
				}
			} else {
				requireOperationalAuditFailure(t, err, mode)
				fired()
			}

			if by, ends := endedForGood(t, m, decision.GrantID); by != GrantEndedActor || ends != 1 {
				t.Fatalf("the independent candidate ending = by %q, rows %d; want one surviving end", by, ends)
			}
			var endedXact, requestState string
			var revoked, sameGrantWrite bool
			if err := m.Store.Pool.QueryRow(t.Context(), `select a.xact_id::text, g.revoked_at is not null,
				g.xmin::text = ((a.xact_id::text::numeric % 4294967296)::bigint)::text, r.state
				from audit a join grants g on g.id=a.grant_id join requests r on r.id=g.request_id
				where a.kind='grant.revoked' and a.grant_id=$1`, decision.GrantID).
				Scan(&endedXact, &revoked, &sameGrantWrite, &requestState); err != nil || endedXact == "" || !revoked || !sameGrantWrite || requestState != "granted" {
				t.Fatalf("the candidate's committed grant/update/audit/request = %q, revoked %t, same transaction %t, state %q, %v", endedXact, revoked, sameGrantWrite, requestState, err)
			}
			durable := mode == "success" || mode == "after"
			refusals := 0
			if durable {
				refusals = 1
				row := requirePrivateRefusal(t, m, id, audit.KindRequestRefused, "REQUEST_PENDING", enr)
				if row.request != pending.ID || row.grant != "" || row.xact == endedXact {
					t.Fatalf("the later refusal did not remain separate from the candidate ending: %+v, end transaction %s", row, endedXact)
				}
			} else if rows := refusalsForAnswer(t, m, id); len(rows) != 0 {
				t.Fatalf("the failed later refusal kept rows: %+v", rows)
			}
			requireStillPending(t, m, pending, refusals)
			var requests, grants int
			if err := m.Store.Pool.QueryRow(t.Context(), `select (select count(*) from requests), (select count(*) from grants)`).
				Scan(&requests, &grants); err != nil || requests != 2 || grants != 1 {
				t.Fatalf("the later attempt created requests or grants: requests %d, grants %d, %v", requests, grants, err)
			}
		})
	}
}

func TestCreateRefusalKeepsPersonAndProjectObservations(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"success", "append", "commit", "before", "after"} {
		t.Run(mode, func(t *testing.T) {
			m, enr, key, dispatch := newProjectFixture(t, proxyrules.Rules{}, privateTeam(fixtureOperator))
			nameProjects(t, m, enr, teamProject)
			dispatch.SetMemberKind(fixtureOperator, projectaccess.MemberFull)
			now := time.Now().Truncate(time.Microsecond)
			until := now.Add(2 * projectaccess.KeptAnswerTTL)
			dispatch.SetNotHeldUntil(fixtureOperator, until)
			process := newKeptProcess(dispatch, m.Store)
			process.client.UseClock(func() time.Time { return now })
			m.Projects = process.client
			var fired func()
			if mode != "success" {
				fired, _ = installRefusalFault(t, m, audit.KindRequestRefused, mode)
			}
			id, err := recordedAttempt(t, func(ctx context.Context) error {
				request, err := m.Create(ctx, enr, signRequest(t, m, key, "read the named secrets", "TEAM_TOKEN", "NO_SUCH_SECRET"), "")
				if request.ID != "" || request.GrantID != nil {
					t.Errorf("the refused request returned %+v", request)
				}
				return err
			})
			if mode == "success" {
				if !errors.Is(err, policy.ErrUnknownSecret) {
					t.Fatalf("the unknown-name decision = %v", err)
				}
			} else {
				requireOperationalAuditFailure(t, err, mode)
				fired()
			}
			if mode == "success" || mode == "after" {
				requirePrivateRefusal(t, m, id, audit.KindRequestRefused, "UNKNOWN_SECRET", enr)
			} else if rows := refusalsForAnswer(t, m, id); len(rows) != 0 {
				t.Fatalf("the failed decision kept refusal rows: %+v", rows)
			}

			member, found, err := m.Store.KeptMemberKind(t.Context(), fixtureOperator)
			if err != nil || !found || member.Kind != projectaccess.MemberFull || member.AsOf.IsZero() {
				t.Fatalf("the deciding read did not retain its actual full-member row: %+v, %t, %v", member, found, err)
			}
			standing, found, err := m.Store.PersonStanding(t.Context(), fixtureOperator)
			if err != nil || !found || standing.Held || !standing.AsOf.Equal(member.AsOf) || standing.NotHeldUntil == nil || !standing.NotHeldUntil.Equal(until) {
				t.Fatalf("the deciding read did not retain its actual not-held row and deadline: %+v, %t, %v", standing, found, err)
			}
			project, found, err := m.Store.KeptProjectStanding(t.Context(), fixtureOperator, teamProject)
			if err != nil || !found || project.Visibility != projectaccess.VisibilityPrivate || !project.Visible || project.AskedAt.IsZero() {
				t.Fatalf("the deciding read did not retain its actual visible-project row: %+v, %t, %v", project, found, err)
			}
			state, found, err := m.Store.KeptProjectStanding(t.Context(), "", teamProject)
			if err != nil || !found || state.Visibility != projectaccess.VisibilityPrivate || state.AskedAt.IsZero() {
				t.Fatalf("the deciding read did not retain its actual project-state row: %+v, %t, %v", state, found, err)
			}
			dispatch.SetDown(true)
			calls := dispatch.Calls()
			if kind, err := process.client.MemberKind(projectaccess.CachedOnly(t.Context()), fixtureOperator); err != nil || kind != member.Kind {
				t.Fatalf("the failed decision lost its cached member kind: %q, %v", kind, err)
			}
			person, err := process.client.Person(projectaccess.CachedOnly(t.Context()), fixtureOperator)
			if err != nil || person.Held || !person.AsOf.Equal(standing.AsOf) || !person.NotHeldUntil.Equal(until) {
				t.Fatalf("the failed decision lost its cached standing: %+v, %v", person, err)
			}
			if answer, err := process.client.Access(t.Context(), teamProject, fixtureOperator); err != nil || !answer.Visible || answer.Visibility != project.Visibility || !answer.AskedAt.Equal(project.AskedAt) {
				t.Fatalf("the failed decision lost its cached project answer: %+v, %v", answer, err)
			}
			if dispatch.Calls() != calls {
				t.Fatal("the purported cache reads asked Dispatch again")
			}

			// A restarted process proves the rows serve independently of the old
			// cache, and the existing one-hour bound still refuses both answers.
			after := newKeptProcess(dispatch, m.Store)
			young := member.AsOf.Add(projectaccess.CacheTTL + time.Second)
			after.client.UseClock(func() time.Time { return young })
			if kind, err := after.client.MemberKind(t.Context(), fixtureOperator); err != nil || kind != member.Kind {
				t.Fatalf("the retained member row did not serve after restart: %q, %v", kind, err)
			}
			if answer, err := after.client.Access(projectaccess.OrKept(t.Context()), teamProject, fixtureOperator); err != nil || !answer.Visible || answer.Visibility != project.Visibility || !answer.AskedAt.IsZero() {
				t.Fatalf("the retained project row did not serve after restart: %+v, %v", answer, err)
			}
			old := member.AsOf
			if project.AskedAt.After(old) {
				old = project.AskedAt
			}
			old = old.Add(projectaccess.KeptAnswerTTL)
			expired := newKeptProcess(dispatch, m.Store)
			expired.client.UseClock(func() time.Time { return old })
			if kind, err := expired.client.MemberKind(t.Context(), fixtureOperator); err == nil || !projectaccess.Unanswered(err) || kind != "" {
				t.Fatalf("an expired retained member row served: %q, %v", kind, err)
			}
			if answer, err := expired.client.Access(projectaccess.OrKept(t.Context()), teamProject, fixtureOperator); err == nil || !projectaccess.Unanswered(err) {
				t.Fatalf("an expired retained project row served: %+v, %v", answer, err)
			}
		})
	}
}

func TestHeldRefusalKeepsItsIndependentPersonAnswer(t *testing.T) {
	t.Parallel()
	for _, release := range []bool{false, true} {
		for _, mode := range []string{"success", "append", "commit", "before", "after"} {
			t.Run(fmt.Sprintf("release=%t/%s", release, mode), func(t *testing.T) {
				m, enr, _, _ := newFixture(t)
				dispatch := projectaccesstest.NewServer(t, nil, map[string]string{fixtureOperator: projectaccess.MemberFull})
				dispatch.SetHeld(fixtureOperator, true)
				process := newKeptProcess(dispatch, m.Store)
				gate := hold.New(hold.Config{Access: process.client})
				kind := audit.KindRequestRefused
				if release {
					kind = audit.KindGrantReleaseRefused
				}
				var fired func()
				if mode != "success" {
					fired, _ = installRefusalFault(t, m, kind, mode)
				}
				id, err := recordedAttempt(t, func(ctx context.Context) error {
					verdict := gate.Decide(ctx, fixtureOperator)
					if verdict.Kind != hold.Held {
						t.Fatalf("the actual hold gate did not decide held: %+v", verdict)
					}
					_, code, _ := verdict.Refusal()
					if release {
						return m.RecordHeldRelease(ctx, enr, fixtureOperator, code)
					}
					return m.RecordHeldRequest(ctx, enr, fixtureOperator, code)
				})
				if mode == "success" {
					if err != nil {
						t.Fatalf("record the held decision: %v", err)
					}
				} else {
					requireOperationalAuditFailure(t, err, mode)
					fired()
				}
				if mode == "success" || mode == "after" {
					row := requirePrivateRefusal(t, m, id, kind, hold.CodeHeld, enr)
					if row.request != "" || row.grant != "" || row.detail.Stage != "hold" {
						t.Fatalf("the hold refusal fabricated a request or grant: %+v", row)
					}
				} else if rows := refusalsForAnswer(t, m, id); len(rows) != 0 {
					t.Fatalf("the failed hold decision kept refusal rows: %+v", rows)
				}
				member, found, err := m.Store.KeptMemberKind(t.Context(), fixtureOperator)
				if err != nil || !found || member.Kind != projectaccess.MemberFull || member.AsOf.IsZero() {
					t.Fatalf("the hold check did not retain its actual member row: %+v, %t, %v", member, found, err)
				}
				standing, found, err := m.Store.PersonStanding(t.Context(), fixtureOperator)
				if err != nil || !found || !standing.Held || !standing.AsOf.Equal(member.AsOf) || standing.NotHeldUntil != nil {
					t.Fatalf("the hold check did not retain its actual held row: %+v, %t, %v", standing, found, err)
				}
				dispatch.SetDown(true)
				calls := dispatch.Calls()
				person, err := process.client.Person(projectaccess.CachedOnly(t.Context()), fixtureOperator)
				if err != nil || !person.Held || !person.AsOf.Equal(standing.AsOf) || person.Unkept != nil {
					t.Fatalf("the failed refusal lost its cached held answer: %+v, %v", person, err)
				}
				if verdict := gate.Decide(t.Context(), fixtureOperator); verdict.Kind != hold.Held || dispatch.Calls() != calls {
					t.Fatalf("the actual cached hold was lost or refetched: %+v", verdict)
				}
				after := newKeptProcess(dispatch, m.Store)
				later := standing.AsOf.Add(projectaccess.KeptAnswerTTL + time.Second)
				after.client.UseClock(func() time.Time { return later })
				restarted := hold.New(hold.Config{Access: after.client, Now: func() time.Time { return later }})
				if verdict := restarted.Decide(t.Context(), fixtureOperator); verdict.Kind != hold.Held {
					t.Fatalf("the independently retained hold did not survive a restart and an outage: %+v", verdict)
				}
			})
		}
	}
}
