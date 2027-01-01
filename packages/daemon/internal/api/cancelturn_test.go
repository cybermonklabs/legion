package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

type fakeOrders struct {
	turn   string
	done   bool
	reason string
	err    error
	given  []string

	generation func() uint64
}

func (o *fakeOrders) OpenTurn(claim.Token) string { return o.turn }

func (o *fakeOrders) CancelTurn(_ context.Context, token claim.Token, generation uint64, turn string) (bool, error) {
	if generation != o.generation() {
		return false, errors.New("the order is for another generation than the one that was checked")
	}
	o.given = append(o.given, "cancel "+turn+" of "+string(token))
	return o.done, o.err
}

func (o *fakeOrders) Compact(_ context.Context, token claim.Token, generation uint64, instructions string) (bool, string, error) {
	if generation != o.generation() {
		return false, "", errors.New("the order is for another generation than the one that was checked")
	}
	o.given = append(o.given, "compact "+string(token)+": "+instructions)
	return o.done, o.reason, o.err
}

// orderHarness has a ready implementer whose program the launcher runs, on Claude Code.
func orderHarness(t *testing.T, orders *fakeOrders) (*harness, claim.Token) {
	t.Helper()
	h := newHarness(t)
	token := freshSessionToken(t, "LEGION-209", claim.RoleImplementer)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
		Handlers:    []intake.Handler{&phaseRestarter{}},
		Backend:     func(claim.Role) runtime.Backend { return runtime.BackendClaude },
		AgentRun:    func(asked claim.Token, generation uint64) bool { return asked == token && generation == 1 },
		AgentOrders: orders,
	}).Handler
	if got := readyImplementer(t, h); got != token {
		t.Fatalf("the implementer is %s, want %s", got, token)
	}
	orders.generation = func() uint64 {
		machine, _ := h.supervisor.Machine(token)
		return machine.Claim().Generation
	}
	return h, token
}

func cancelTurnOf(t *testing.T, h *harness, issue string, role claim.Role, turn string) *httptest.ResponseRecorder {
	t.Helper()
	return h.request(http.MethodPost, cancelTurnPath, CancelTurnRequest{
		ClaimRequest: ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: issue, Role: string(role)}, Turn: turn}, nil)
}

func TestACompactionOfAnAgentThatTheLauncherRunsGoesToTheLauncher(t *testing.T) {
	t.Parallel()
	for _, want := range []CompactResponse{{Compacted: true}, {Reason: "too short"}} {
		for _, door := range compactDoors() {
			t.Run(door.name+" "+want.Reason, func(t *testing.T) {
				orders := &fakeOrders{done: want.Compacted, reason: want.Reason}
				h, token := orderHarness(t, orders)
				conn := connected(h, token)

				recorder := door.ask(t, h, "LEGION-209", claim.RoleImplementer)

				if answer := decodeCompaction(t, recorder); answer != want {
					t.Errorf("the compaction answered %+v, want %+v", answer, want)
				}
				if len(orders.given) != 1 || !strings.HasPrefix(orders.given[0], "compact "+string(token)+": Write the summary as text.") {
					t.Errorf("the launcher got %q, want one compaction of the agent that asks for a text summary", orders.given)
				}
				if got := len(conn.Compactions()); got != 0 {
					t.Errorf("the shim was asked for %d compactions, want none", got)
				}
			})
		}
	}
}

func TestACancelReachesTheTurnThatItNames(t *testing.T) {
	t.Parallel()
	for name, cancelled := range map[string]bool{"the turn runs": true, "the turn has ended": false} {
		t.Run(name, func(t *testing.T) {
			orders := &fakeOrders{done: cancelled}
			h, token := orderHarness(t, orders)

			recorder := cancelTurnOf(t, h, "LEGION-209", claim.RoleImplementer, "turn-1")

			if recorder.Code != http.StatusOK {
				t.Fatalf("the cancel = %d, want 200; body %s", recorder.Code, recorder.Body)
			}
			var answer CancelTurnResponse
			decodeInto(t, recorder, &answer)
			if answer.Cancelled != cancelled {
				t.Errorf("the cancel answered %+v, want cancelled %t", answer, cancelled)
			}
			if want := []string{"cancel turn-1 of " + string(token)}; !slices.Equal(orders.given, want) {
				t.Errorf("the launcher got %q, want %q", orders.given, want)
			}
		})
	}
}

func TestACancelWithoutATurnNamesTheTurnThatRuns(t *testing.T) {
	t.Parallel()
	for turn, want := range map[string]string{"turn-7": "turn turn-7 runs now", "": "no turn runs now"} {
		t.Run(want, func(t *testing.T) {
			orders := &fakeOrders{turn: turn}
			h, token := orderHarness(t, orders)

			refusedSaying(t, cancelTurnOf(t, h, "LEGION-209", claim.RoleImplementer, ""), http.StatusBadRequest, turnRequired,
				"name the turn of "+string(token)+" to cancel: "+want)

			if len(orders.given) != 0 {
				t.Errorf("the launcher got %q, want nothing", orders.given)
			}
		})
	}
}

func TestAnAgentOfTheShimTakesNoCancel(t *testing.T) {
	t.Parallel()
	orders := &fakeOrders{}
	h, _ := orderHarness(t, orders)
	token, _ := h.launch("LEGION-208", claim.RoleArchitect)
	h.ready(token, "ses_architect", 1)

	message := refused(t, cancelTurnOf(t, h, "LEGION-208", claim.RoleArchitect, "turn-1"), http.StatusConflict, orderNotTaken)

	if !strings.Contains(message, "nothing of the agent changed") {
		t.Errorf("the refusal says %q, want it to say that nothing changed", message)
	}
	if len(orders.given) != 0 {
		t.Errorf("the launcher got %q, want nothing", orders.given)
	}
}

func TestAnOrderThatTheAgentDidNotFollowSaysWhyAndWhatTheControllerCanDo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		code string
		says []string
	}{
		{"no conversation is open", runtime.ErrAgentNotOpen, claimUnsettled, []string{"has no open conversation", "If it is starting, wait"}},
		{"the launcher does not take the order", runtime.ErrOrderNotTaken, orderNotTaken, []string{"does not take this order", "nothing of the agent changed"}},
		{"a turn runs", &shimwire.LauncherOrderError{Code: shimwire.OrderBusy, Message: "turn turn-7 runs"}, claimInATurn,
			[]string{"turn turn-7 runs", "Wait until that turn has ended, and ask again"}},
		{"the agent was replaced", &shimwire.LauncherOrderError{Code: shimwire.OrderStale, Message: "not open"}, claimUnsettled,
			[]string{"moved while the request was made", "nothing of it changed", wantAskAgainLater}},
		{"the program confirmed nothing", &shimwire.LauncherOrderError{Code: shimwire.OrderNotKnown, Message: "no confirmation in time"}, orderOutcomeNotKnown,
			[]string{"is not known", "no confirmation in time", wantAskAgainLater}},
		{"the connection broke", errors.Join(runtime.ErrOrderUnanswered, errors.New("connection closed")), orderOutcomeNotKnown,
			[]string{"is not known", "connection closed", wantAskAgainLater}},
	} {
		orders := map[string]func(*testing.T, *harness) *httptest.ResponseRecorder{
			"cancel": func(t *testing.T, h *harness) *httptest.ResponseRecorder {
				t.Helper()
				return cancelTurnOf(t, h, "LEGION-209", claim.RoleImplementer, "turn-1")
			},
		}
		for _, door := range compactDoors() {
			orders[door.name] = func(t *testing.T, h *harness) *httptest.ResponseRecorder {
				t.Helper()
				return door.ask(t, h, "LEGION-209", claim.RoleImplementer)
			}
		}
		for order, ask := range orders {
			t.Run(tc.name+": "+order, func(t *testing.T) {
				h, token := orderHarness(t, &fakeOrders{err: tc.err})

				message := refused(t, ask(t, h), http.StatusConflict, tc.code)

				for _, part := range append(tc.says, string(token)) {
					if !strings.Contains(message, part) {
						t.Errorf("the refusal says %q, want it to say %q", message, part)
					}
				}
			})
		}
	}
}

func TestARefusalInATurnNamesTheTurnAndTheTwoWaysOn(t *testing.T) {
	t.Parallel()
	doors := map[string]func(*testing.T, *harness) *httptest.ResponseRecorder{}
	for _, door := range compactDoors() {
		doors[door.name] = func(t *testing.T, h *harness) *httptest.ResponseRecorder {
			t.Helper()
			return door.ask(t, h, "LEGION-209", claim.RoleImplementer)
		}
	}
	for _, door := range freshSessionDoors() {
		doors[door.name] = func(t *testing.T, h *harness) *httptest.ResponseRecorder {
			t.Helper()
			return door.ask(t, h, "LEGION-209", claim.RoleImplementer, nil)
		}
	}
	for name, ask := range doors {
		t.Run(name, func(t *testing.T) {
			orders := &fakeOrders{turn: "turn-7", err: &shimwire.LauncherOrderError{Code: shimwire.OrderBusy, Message: "turn turn-7 runs"}}
			h, token := orderHarness(t, orders)
			m, _ := h.supervisor.Machine(token)
			if err := m.Handle(h.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
				t.Fatalf("start %s's turn: %v", token, err)
			}

			message := refused(t, ask(t, h), http.StatusConflict, claimInATurn)

			want := "Turn turn-7 runs. Wait until it has ended, or cancel it with `legion controller cancel-turn --claim " +
				string(token) + " --turn turn-7`, and ask again"
			if !strings.Contains(message, want) {
				t.Errorf("the refusal says %q, want it to say %q", message, want)
			}
		})
	}
}
