package daemon

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testport"
)

// publishFailures are the failed publishes that are no answer of the listener's own: a listener
// the daemon cannot reach, one that drops the connection before it answers, and one a proxy in
// front of it answers with a 5xx other than the 504 of receipt_timeout and delivery_failed, as a
// listener's rollout or outage makes them. Each is a failed publish of a row in scope that keeps
// the row (dispatch://INFRA-4131/spec#b-r-capped,
// dispatch://INFRA-4131/comment/19e7d9e9-97a3-42a1-b0eb-38aaa8e2f502).
var publishFailures = []string{"listener unreachable", "listener drops the connection", "listener answers 503"}

// longOutagePage is the failure of a publish that a proxy in front of the listener answers 503
// with an error page, as a listener outage can make one, longer than the store keeps of a far
// side's error (storetext.FarSideErrorRunes, 2,048 runes) and shorter than notify keeps of a
// refusal's body (4,096 bytes): the role wait's error carries all of it, so settle logs it whole
// (outboxErrorInFull).
const longOutagePage = "proxy answers 503 with a long error page"

// longOutagePageBody is that error page: 2,950 runes.
var longOutagePageBody = strings.Repeat("upstream connect error or disconnect/reset before headers. ", 50)

// failingListener is the URL of the listener the failure name names: one the daemon cannot reach,
// whose port the test holds and nothing listens on (testport.Refused); one that drops each
// connection before it answers; and one a proxy in front of it answers 503 for, with a short body,
// or with a long one for longOutagePage.
func failingListener(t *testing.T, name string) string {
	t.Helper()
	answer := func(handler http.HandlerFunc) string {
		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)
		return server.URL
	}
	unavailable := func(body string) string {
		return answer(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, body, http.StatusServiceUnavailable)
		})
	}
	switch name {
	case "listener unreachable":
		return "http://" + testport.Refused(t)
	case "listener drops the connection":
		return answer(func(w http.ResponseWriter, _ *http.Request) {
			hijacker, ok := w.(http.Hijacker)
			if !ok {
				t.Errorf("the test server's writer %T cannot be hijacked", w)
				return
			}
			conn, _, err := hijacker.Hijack()
			if err != nil {
				t.Errorf("hijack the request's connection: %v", err)
				return
			}
			_ = conn.Close()
		})
	case "listener answers 503":
		return unavailable("upstream connect error or disconnect/reset before headers. reset reason: connection failure")
	case longOutagePage:
		return unavailable(longOutagePageBody)
	}
	t.Fatalf("unknown publish failure %q", name)
	return ""
}

// publishFailure is the error the daemon's own publisher (notify.HTTPPublisher) answers for the
// failure name names, made by a real publish against the listener that failure describes
// (failingListener).
func publishFailure(t *testing.T, name string) error {
	t.Helper()
	_, err := notify.New(failingListener(t, name), "").Publish(context.Background(), notify.RoleTopicPrefix+"legion-legion-legion-208-merger",
		"the failure's publish", nil, record.OutboxKey(1))
	if err == nil {
		t.Fatalf("the publish to a %s answered no error", name)
	}
	return err
}

// R2 and R4: a row of each of the eight kinds whose role's claim is ready, and whose every publish
// fails without reaching the listener or is answered by a 5xx other than 504, waits on the capped
// backoff like any other failed publish that keeps its row: publishes at 0, 1, 3, 7, 15, 31, 63,
// 127, 255 and 511 s, then every 300 s, not every 64 s. It logs its wait once when it starts and
// once at Error when it has waited 30 minutes, each line naming the failure as the listener's last
// answer, and every other run at Debug: no `outbox row failed` at each attempt.
func TestRoleWaitCapAndLoggedOnceForAPublishThatDoesNotReachTheListener(t *testing.T) {
	t.Parallel()
	for _, tc := range roleWaitCases {
		t.Run(string(tc.kind), func(t *testing.T) {
			t.Parallel()
			for _, failure := range publishFailures {
				t.Run(failure, func(t *testing.T) {
					t.Parallel()
					h := newRoleWaitHarness(t, tc, publishFailure(t, failure))
					h.claim(supervise.StateWorking, nil)
					rig := h.queue()

					rig.runTo(roleWaitRuns)
					got := publishOffsets(h.publisher.publishes, h.start)
					if len(got) != roleWaitRuns {
						t.Fatalf("publishes = %d over %d runs, want one at each run", len(got), roleWaitRuns)
					}
					if !slices.Equal(got[:10], roleWaitFirstTen) {
						t.Fatalf("first 10 publish offsets = %v, want %v", got[:10], roleWaitFirstTen)
					}
					for i := 10; i < len(got); i++ {
						if gap := got[i] - got[i-1]; gap != record.RoleWaitBackoffMost {
							t.Fatalf("gap between publish %d and %d = %s, want %s (offsets %v)", i-1, i, gap, record.RoleWaitBackoffMost, got)
						}
					}
					wantWaitLogged(t, rig.logs.String(), rig.id, "LEGION-208", tc.kind, rig.runs, waitLog{level: slog.LevelError,
						attempts: roleWaitLongAttempts, waitsFor: []any{"role", string(h.token)}, answer: true})
				})
			}
		})
	}
}

// holderUnreadPublisher is h's publisher (roleWaitPublisher) whose listener fails every role
// lookup: each lookup is the daemon's own (notify.HTTPPublisher.RoleHolder) against listener, and
// is recorded at the clock moment it was asked.
type holderUnreadPublisher struct {
	*roleWaitPublisher
	listener *notify.HTTPPublisher
	lookups  []time.Time
}

func (p *holderUnreadPublisher) RoleHolder(ctx context.Context, role string) (string, string, error) {
	p.lookups = append(p.lookups, p.clock.Now())
	return p.listener.RoleHolder(ctx, role)
}

// R2, R4 and R5: a controller notice asks the listener who holds the controller's role before it
// publishes (controllerHolds), and that read is the listener's answer in the notice's publish
// route (dispatch://INFRA-4131/comment/19e7d9e9-97a3-42a1-b0eb-38aaa8e2f502). A notice under
// `controller: daemon`, its controller registered and its controller's claim ready, whose every
// read fails, the listener out of reach, dropping the connection or behind a proxy that answers
// 503, publishes nothing and waits on the capped backoff: it reads at 0, 1, 3, 7, 15, 31, 63, 127,
// 255 and 511 s, then every 300 s, not on the outbox's own backoff. It logs its wait once when it
// starts and once at Error when it has waited 30 minutes, each line naming the read's failure as
// the listener's last answer, and every other run at Debug: no `outbox row failed` at each
// attempt.
func TestRoleWaitCapAndLoggedOnceForAControllerNoticeWhoseHolderReadFails(t *testing.T) {
	t.Parallel()
	tc := roleWaitCase{kind: record.OutboxKindControllerNotice, role: claim.RoleController, controllerLaunched: true}
	for _, failure := range publishFailures {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			h := newRoleWaitHarness(t, tc, nil)
			reads := &holderUnreadPublisher{roleWaitPublisher: h.publisher, listener: notify.New(failingListener(t, failure), "")}
			h.runner.notices = reads
			h.claim(supervise.StateWorking, nil)
			rig := h.queue()

			rig.runTo(roleWaitRuns)
			if got := h.publisher.count(); got != 0 {
				t.Errorf("the controller notice published %d times while every read of its role's holder failed, want none", got)
			}
			got := make([]time.Duration, len(reads.lookups))
			for i, at := range reads.lookups {
				got[i] = at.Sub(h.start)
			}
			if len(got) != roleWaitRuns || !slices.Equal(got[:10], roleWaitFirstTen) {
				t.Errorf("the reads of the controller role's holder came at %v, want one at each of %d runs, the first ten at %v", got, roleWaitRuns, roleWaitFirstTen)
			} else {
				for i := 10; i < len(got); i++ {
					if gap := got[i] - got[i-1]; gap != record.RoleWaitBackoffMost {
						t.Errorf("gap between read %d and %d = %s, want %s (offsets %v)", i-1, i, gap, record.RoleWaitBackoffMost, got)
					}
				}
			}
			if failed := loggedMessages(t, rig.logs.String(), "outbox row failed"); len(failed) != 0 {
				t.Errorf("the controller notice logged `outbox row failed` %d times, want none: its failed read is a wait, logged by its wait", len(failed))
			}
			wantWaitLogged(t, rig.logs.String(), rig.id, "LEGION-208", tc.kind, rig.runs, waitLog{level: slog.LevelError,
				attempts: roleWaitLongAttempts, waitsFor: []any{"role", string(h.token)}, answer: true})
			read := "look up the holder of role " + string(h.token)
			for _, line := range rowLines(t, rig.logs.String(), rig.id) {
				if line["msg"] != wantWaitStartLine && line["msg"] != wantTookNothingLine {
					continue
				}
				if answer, _ := line["answer"].(string); !strings.Contains(answer, read) {
					t.Errorf("the wait line %v names the listener's answer %q, want the read's failure (%q)", line, answer, read)
				}
			}
		})
	}
}
