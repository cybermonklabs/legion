package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestEachActGoesToItsDoer(t *testing.T) {
	t.Parallel()
	t.Run("wake and conflict cannot be combined", func(t *testing.T) {
		valid := record.OutboxRow{ID: 1, Issue: "LEGION-208", Kind: record.OutboxKindRoleMessage,
			Payload: json.RawMessage(`{"role":"legion-legion-legion-208-implementer","body":"act","wake":{"generation":1,"phase":"implementing"}}`)}
		if _, err := record.DecodeOutboxPayload(valid); err != nil { t.Fatalf("refused a waking message without conflict: %v", err) }
		row := record.OutboxRow{ID: 1, Issue: "LEGION-208", Kind: record.OutboxKindRoleMessage,
			Payload: json.RawMessage(`{"role":"legion-legion-legion-208-implementer","body":"act","wake":{"generation":1,"phase":"implementing"},"conflict":{"generation":1,"phase":"implementing","repo":"acme/widgets","number":1,"head":"abc"}}`)}
		if _, err := record.DecodeOutboxPayload(row); err == nil { t.Fatal("accepted a waking role message carrying conflict") }
	})
	for _, tc := range []struct { name string; generation uint64; at phase.Phase }{
		{"generation changed", 2, phase.Implementing},
		{"phase changed", 1, phase.Testing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			publisher := &outboxPublisher{}
			runner, sup, pool := hookRunner(t, publisher)
			implementer := releasedClaim(t, sup, claim.RoleImplementer)
			token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
			queueWakingRoleMessage(t, pool, token, tc.generation, tc.at)
			if err := runner.RunOnce(context.Background()); err != nil { t.Fatal(err) }
			if got := publisher.publishes(); len(got) != 0 { t.Fatalf("stale message published: %+v", got) }
			if !implementer.Claim().Released() { t.Fatal("stale message woke released implementer") }
			if n := outboxRows(t, pool); n != 0 { t.Fatalf("stale message left %d rows", n) }
		})
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleArchitect} {
		t.Run("unconfirmed stop of "+string(role), func(t *testing.T) {
			rig := newBackstopRig(t)
			c := rig.claim(role, "LEGION-230", backstopBound+time.Hour, true)
			stop := supervise.StallBackstopStop{Step: c.Step, LastStep: c.Step.LastStep(), Bound: backstopBound,
				End: supervise.EndFailed, LaunchFailures: 3, StopUnconfirmed: true}
			if !rig.s.tellStallBackstopped(context.Background(), c, stop) { t.Fatal("stall was not recorded") }
			rows := rig.written("LEGION-230")
			var controllers int
			for _, row := range rows {
				if _, ok := row.(record.ControllerNotice); ok { controllers++ }
			}
			if controllers != 1 { t.Fatalf("outbox = %+v, want exactly one controller notice", rows) }
		})
	}
	t.Run("live message wakes the released implementer", func(t *testing.T) {
		publisher := &holderPublisher{}
		runner, sup, pool := hookRunner(t, publisher)
		implementer := recordedReleasedClaim(t, runner, claim.RoleImplementer)
		sessionFile := implementer.Claim().SessionFile
		token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
		queueWakingRoleMessage(t, pool, token, 1, phase.Implementing)
		if err := runner.RunOnce(context.Background()); err != nil { t.Fatal(err) }
		if implementer.Claim().Released() { t.Fatal("the current message did not wake the implementer") }
		if wakes := podResumes(t, pool, "LEGION-208"); wakes != 1 { t.Fatalf("wakes = %d, want 1", wakes) }
		if attempts, _ := publisher.snapshot(); attempts != 0 { t.Fatalf("published %d times before registration", attempts) }
		if n := outboxRows(t, pool); n != 1 { t.Fatalf("waiting rows = %d, want 1", n) }
		sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
		launch := implementer.Claim().Generation
		for _, event := range []supervise.Event{
			supervise.StreamHello{Claim: token, Generation: launch},
			supervise.RequestRegister{Claim: token, Generation: launch, Session: "ses-implementer", SessionFile: sessionFile},
			supervise.RequestReady{Claim: token, Generation: launch, Session: "ses-implementer"},
		} {
			if err := implementer.Handle(context.Background(), event); err != nil { t.Fatalf("register resumed claim: %v", err) }
		}
		publisher.holdBy(func() string { return "ses-implementer" })
		drainAt(t, runner, time.Minute, "deliver to the resumed holder")
		attempts, delivered := publisher.snapshot()
		if attempts != 1 || len(delivered) != 1 || delivered[0].topic != "notifications.role."+string(token) || delivered[0].message != "Open the pull request." {
			t.Fatalf("publishes = %d, delivered = %+v, want the one message to the resumed implementer", attempts, delivered)
		}
		if n := outboxRows(t, pool); n != 0 { t.Fatalf("delivered message left %d rows", n) }
	})
	t.Run("old processed event does not suppress the implementer message", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		seedUnrecorded(t, pool, "handoff")
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := record.NewStore().MarkProcessed(ctx, tx, "github", "pull-request-missing:CAPTURE:CAPTURE-1:1:handoff")
			return err
		}); err != nil { t.Fatal(err) }
		if _, err := pool.Exec(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ('notice', 'CAPTURE-1', '{"kind":"pull-request-missing","role":"architect","reason":"old notice"}', 0, now(), '', '')`); err != nil { t.Fatal(err) }
		publisher := &outboxPublisher{}
		runner := &outbox{dispatchProject: "CAPTURE", project: "capture", pool: pool, records: record.NewStore(),
			trees: outboxTreeStore(t, pool, "CAPTURE-1"), tokens: outboxTokens{}, notices: publisher, now: time.Now, log: quietLogger()}
		if err := runner.RunOnce(t.Context()); err != nil { t.Fatal(err) }
		if got := publisher.publishes(); len(got) != 0 { t.Fatalf("retired notice published: %+v", got) }
		if n := outboxRows(t, pool); n != 0 { t.Fatalf("retired notice left %d rows", n) }
		var listed atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/repos/acme/widgets/pulls" { http.Error(w, "unexpected path", http.StatusNotFound); return }
			listed.Add(1)
			_, _ = w.Write([]byte("[]"))
		}))
		t.Cleanup(server.Close)
		w := readRuntime(pool, server.URL, quietLogger())
		w.readIssuesAtStart(t.Context())
		if listed.Load() != 1 { t.Fatalf("boot listed the branch %d times, want one", listed.Load()) }
		bodies := wakingBodies(t, pool)
		if len(bodies) != 1 || !strings.Contains(bodies[0], "handoff") || !strings.Contains(bodies[0], "legion/CAPTURE-1") {
			t.Fatalf("new implementer messages = %+v, want one naming the branch and handoff", bodies)
		}
	})
}

// queueWakingRoleMessage writes the wire form so the same test compiles on the old daemon.
func queueWakingRoleMessage(t *testing.T, pool *store.Pool, token claim.Token, generation uint64, at phase.Phase) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
		values ('role_message', 'LEGION-208',
		jsonb_build_object('role', $1::text, 'body', 'Open the pull request.',
			'wake', jsonb_build_object('generation', $2::bigint, 'phase', $3::text)),
		0, now() - interval '1 minute', '', '')`, string(token), generation, string(at)); err != nil {
		t.Fatal(err)
	}
}
