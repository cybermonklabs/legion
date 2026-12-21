package api

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// eventLines are the frame's lines that carry message whole as their msg at level, each also
// holding every one of attributes, as a deployment's log-match alert reads them.
func (f removalFrame) eventLines(level, message string, attributes ...string) []string {
	var lines []string
	for line := range strings.SplitSeq(f.logs.String(), "\n") {
		if !strings.Contains(line, "level="+level+" msg=\""+message+"\"") {
			continue
		}
		held := true
		for _, attribute := range attributes {
			held = held && strings.Contains(line, attribute)
		}
		if held {
			lines = append(lines, line)
		}
	}
	return lines
}

// requireNoAccessLineCarries fails where a request's access-log line carries message as its msg.
func (f removalFrame) requireNoAccessLineCarries(t *testing.T, message string) {
	t.Helper()
	for line := range strings.SplitSeq(f.logs.String(), "\n") {
		if strings.Contains(line, `msg="dispatch: request"`) && strings.Contains(line, `msg="`+message+`"`) {
			t.Fatalf("an access-log line carries the event's message: %s", line)
		}
	}
}

// Each subscription.remove_refused writes exactly one line with the refused message at ERROR, with
// its code: catch-up's refusal of a subscriber DELETE, R7's scope refusal that the sweep ends, and
// R7's retry by the same credential, which ends the record sooner. A step-off legacy failure's 502
// and a permission refusal's 503 write none. Where the retry and a sweep pass both read the record
// as pending, and one is held before the refusal's transaction until the other has committed its
// append, one line and one count are written (race); a refusal whose commit fails once writes its
// line only for the attempt that commits (commit_fails_once). Each message is fit for a log-match
// filter: a space, and no backslash, double quote, apostrophe or RE2 metacharacter but the dot.
func TestEachRefusedRemovalWritesItsErrorLineWithItsCode(t *testing.T) {
	t.Parallel()
	for _, message := range []string{followRemovalRefusedLine, followRemovalNoRespondersLine, followRemovalOverdueLine} {
		if !strings.Contains(message, " ") || strings.ContainsAny(message, "\\\"'^$*+?()[]{}|") {
			t.Errorf("message %q is no fit for a log-match filter", message)
		}
	}
	unproven := model.Actor{Kind: "session", ID: "planner"}

	t.Run("catch_up_refusal", func(t *testing.T) {
		t.Parallel()
		frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
		frame.follow("planner")
		frame.removal.answeringErr(&NativeRefusedError{Code: "bad_request", Reason: "refused"})
		requireAnswer(t, "the refused DELETE", frame.remove(t, "v1", "planner"), http.StatusBadGateway, apicode.EnvoyUnsubscribeFailed.Name())
		if lines := frame.eventLines("ERROR", followRemovalRefusedLine, "code=bad_request"); len(lines) != 1 {
			t.Fatalf("%d refused lines with code bad_request, want one:\n%s", len(lines), frame.logs.String())
		}
		frame.requireNoAccessLineCarries(t, followRemovalRefusedLine)
	})
	t.Run("scope_refusal_by_the_sweep", func(t *testing.T) {
		t.Parallel()
		frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
		frame.seedRequest(t, "planner", unproven, false)
		frame.sweep(t)
		if lines := frame.eventLines("ERROR", followRemovalRefusedLine, "code=OAUTH_SCOPE_REQUIRED"); len(lines) != 1 {
			t.Fatalf("%d refused lines with code OAUTH_SCOPE_REQUIRED, want one", len(lines))
		}
	})
	t.Run("scope_refusal_by_the_retry", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		frame := newRemovalFrame(t, removalFrameOptions{database: database})
		token := personalTokenHolding(t, database)
		frame.follow("planner")
		frame.failingListener(true)
		path := "/api/v1/issues/" + frame.key + "/subscribers/planner"
		requireAnswer(t, "the step-off DELETE", agentRequest(t, frame.handler, http.MethodDelete, path, namingSession("planner", nil), token),
			http.StatusBadGateway, apicode.EnvoyUnsubscribeFailed.Name())
		if lines := frame.eventLines("ERROR", followRemovalRefusedLine); len(lines) != 0 {
			t.Fatalf("the step-off legacy failure wrote %d refused lines, want none", len(lines))
		}
		writeTurnOnRecord(t, database)
		requireAnswer(t, "the retry", agentRequest(t, frame.handler, http.MethodDelete, path, namingSession("planner", nil), token),
			http.StatusForbidden, apicode.OAuthScopeRequired.Name())
		if lines := frame.eventLines("ERROR", followRemovalRefusedLine, "code=OAUTH_SCOPE_REQUIRED"); len(lines) != 1 {
			t.Fatalf("%d refused lines with code OAUTH_SCOPE_REQUIRED, want one", len(lines))
		}
		frame.requireNoAccessLineCarries(t, followRemovalRefusedLine)
	})
	t.Run("permission", func(t *testing.T) {
		t.Parallel()
		frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
		frame.follow("planner")
		frame.removal.answeringErr(ErrNativePermission)
		requireAnswer(t, "the refused request", frame.remove(t, "v1", "planner"), http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
		if lines := frame.eventLines("ERROR", followRemovalRefusedLine); len(lines) != 0 {
			t.Fatalf("a permission refusal wrote %d refused lines, want none", len(lines))
		}
	})
	t.Run("race", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		var calls atomic.Int32
		entered, release := make(chan struct{}), make(chan struct{})
		frame := newRemovalFrame(t, removalFrameOptions{database: database, hooks: removalHooks{
			beforeRefusal: func(context.Context, pendingRemoval) {
				if calls.Add(1) == 1 {
					close(entered)
					<-release
				}
			},
		}})
		testcleanup.Add(t, func() {
			select {
			case <-release:
			default:
				close(release)
			}
		})
		token := personalTokenHolding(t, database)
		frame.follow("planner")
		frame.failingListener(true)
		path := "/api/v1/issues/" + frame.key + "/subscribers/planner"
		requireAnswer(t, "the step-off DELETE", agentRequest(t, frame.handler, http.MethodDelete, path, namingSession("planner", nil), token),
			http.StatusBadGateway, apicode.EnvoyUnsubscribeFailed.Name())
		writeTurnOnRecord(t, database)
		retried := make(chan int, 1)
		go func() {
			retried <- agentRequest(t, frame.handler, http.MethodDelete, path, namingSession("planner", nil), token).Code
		}()
		testwait.Receive(t, "the retry to reach the refusal", entered)
		frame.sweep(t)
		close(release)
		if code := testwait.Receive(t, "the retry's answer", retried); code != http.StatusForbidden {
			t.Fatalf("the retry answered %d, want 403", code)
		}
		lines := frame.eventLines("ERROR", followRemovalRefusedLine, "code=OAUTH_SCOPE_REQUIRED")
		if refused, counted := frame.count(t, "subscription.remove_refused"), frame.counter(removalsRefusedMetric, `{code="OAUTH_SCOPE_REQUIRED"}`); refused != 1 || counted != 1 || len(lines) != 1 {
			t.Fatalf("%d subscription.remove_refused, %d counted and %d lines, want one of each", refused, counted, len(lines))
		}
	})
	t.Run("commit_fails_once", func(t *testing.T) {
		t.Parallel()
		frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
		ctx := context.Background()
		for _, statement := range []string{
			`create sequence refusal_commit_failures`,
			`create function refusal_commit_fails_once() returns trigger language plpgsql as $$
			begin
				if nextval('refusal_commit_failures') = 1 then
					raise exception 'the first refusal commit fails';
				end if;
				return null;
			end $$`,
			`create constraint trigger refusal_commit_fails_once after insert on events deferrable initially deferred
				for each row when (new.type = 'subscription.remove_refused') execute function refusal_commit_fails_once()`,
		} {
			if _, err := frame.database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		record := frame.seedRequest(t, "planner", unproven, false)
		step, err := ReadTurnOnRecord(ctx, frame.database.Pool)
		if err != nil {
			t.Fatalf("read the turn-on record: %v", err)
		}
		if _, err := frame.served.advanceRemoval(ctx, step, record, record.By, removalSweepBounds); err == nil || !strings.Contains(err.Error(), "the first refusal commit fails") {
			t.Fatalf("the first attempt: %v, want the trigger's error from its commit", err)
		}
		if refused := frame.count(t, "subscription.remove_refused"); refused != 0 {
			t.Fatalf("after the failed commit the store holds %d subscription.remove_refused, want none", refused)
		}
		if _, err := frame.served.advanceRemoval(ctx, step, record, record.By, removalSweepBounds); err != nil {
			t.Fatalf("the second attempt: %v", err)
		}
		var calls int64
		if err := frame.database.Pool.QueryRow(ctx, `select last_value from refusal_commit_failures`).Scan(&calls); err != nil {
			t.Fatalf("read the trigger's sequence: %v", err)
		}
		lines := frame.eventLines("ERROR", followRemovalRefusedLine, "code=OAUTH_SCOPE_REQUIRED")
		if refused, counted := frame.count(t, "subscription.remove_refused"), frame.counter(removalsRefusedMetric, `{code="OAUTH_SCOPE_REQUIRED"}`); refused != 1 || counted != 1 || len(lines) != 1 || calls != 2 {
			t.Fatalf("%d subscription.remove_refused, %d counted, %d lines and the trigger fired %d times, want one, one, one and two",
				refused, counted, len(lines), calls)
		}
	})
}

// Each 503 that no responders causes writes exactly one line with the no-responders message at
// WARN; a permission refusal's 503, catch-up's unavailable with a retry, and a timeout write none.
func TestEachNoRespondersAnswerWritesItsWarnLine(t *testing.T) {
	t.Parallel()
	frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
	answers := map[string]error{
		"noresponders": ErrNoResponders, "permission": ErrNativePermission,
		"unavailable": &NativeUnavailableError{RetryAfter: 2500000000}, "timeout": ErrNativeTimeout,
	}
	frame.removal.answering(func(_ context.Context, request NativeRemovalRequest, _ int) (NativeRemovalResult, error) {
		return NativeRemovalResult{}, answers[request.SessionID]
	})
	for session := range answers {
		frame.follow(session)
		requireAnswer(t, session, frame.remove(t, "v1", session), http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
	}
	for session := range answers {
		want := 0
		if session == "noresponders" {
			want = 1
		}
		if lines := frame.eventLines("WARN", followRemovalNoRespondersLine, "session="+session); len(lines) != want {
			t.Fatalf("%s: %d no-responders lines, want %d", session, len(lines), want)
		}
	}
	if lines := frame.eventLines("WARN", followRemovalNoRespondersLine); len(lines) != 1 {
		t.Fatalf("%d no-responders lines in all, want one", len(lines))
	}
	frame.requireNoAccessLineCarries(t, followRemovalNoRespondersLine)
}

// A removal still pending one sweep interval after its first answer writes exactly one line with
// the overdue message at WARN, after its attempt in the first pass past that interval; a later pass
// writes none, and the DELETE's own 503 none.
func TestEachOverdueRemovalWritesItsWarnLine(t *testing.T) {
	t.Parallel()
	frame := newRemovalFrame(t, removalFrameOptions{stepOn: true})
	frame.follow("planner")
	frame.removal.answeringErr(&NativeUnavailableError{})
	requireAnswer(t, "the DELETE", frame.remove(t, "v1", "planner"), http.StatusServiceUnavailable, apicode.EnvoyUnavailable.Name())
	if lines := frame.eventLines("WARN", followRemovalOverdueLine); len(lines) != 0 {
		t.Fatalf("the DELETE's own 503 wrote %d overdue lines, want none", len(lines))
	}
	frame.ageAttempts(t)
	frame.sweep(t)
	if lines := frame.eventLines("WARN", followRemovalOverdueLine, "session=planner"); len(lines) != 1 {
		t.Fatalf("%d overdue lines after the first pass past the interval, want one", len(lines))
	}
	frame.sweep(t)
	if lines := frame.eventLines("WARN", followRemovalOverdueLine); len(lines) != 1 {
		t.Fatalf("%d overdue lines after a later pass, want still one", len(lines))
	}
	frame.requireNoAccessLineCarries(t, followRemovalOverdueLine)
}
