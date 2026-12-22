package daemon

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

type heldTopicResult struct {
	refused  bool
	err      string
	attempts int
	holds    []supervise.Hold
	log      string
}

type unavailableHolds struct{ supervise.Store }

func (unavailableHolds) HoldSessions(context.Context, string, claim.Token, []supervise.Hold) ([]claim.Token, error) {
	return nil, errors.New("hold store unavailable")
}

// overHeldTopicOutcome is what two publishes, or two kept publishes (operation), to the role topic
// of a tester's over claim of LEGION-209 (queued, LEGION-209 done) come to in scenario, with the
// claim's machine kept in memory where keep holds and evicted otherwise: whether the gate refused
// them, the error the publish answered, the listener's attempts, the session names the claim holds
// after them and the outbox's log. The scenarios: no claim is stored (missing), the claim's session
// is free, another claim holds it (held elsewhere), the session's name is no name a hold takes
// (invalid), and the store answers no hold (store failure).
func overHeldTopicOutcome(t *testing.T, keep bool, scenario, operation string) heldTopicResult {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st := openClaimsStore(t, pool)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, keep)
	if scenario == "store failure" {
		sup.deps.Store = unavailableHolds{st}
	}
	putOutboxIssue(t, pool, record.NewStore(), runningRoot("LEGION-209", phase.Implementing))
	token := mustClaimToken(t, "LEGION-209", claim.RoleTester)
	c := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleTester,
		Session: "ses-shared"}
	if scenario == "invalid" {
		c.Session = strings.Repeat("s", claim.MaxSessionNameBytes+1)
	}
	if scenario != "missing" {
		c = putOverClaim(t, st, pool, c)
		if scenario == "held elsewhere" {
			other := mustClaimToken(t, "LEGION-210", claim.RoleTester)
			holders, err := st.HoldSessions(ctx, "legion", other, supervise.RecordedHolds(c.Session, c.SessionFile))
			if err != nil || len(holders) != 1 || holders[0] != other {
				t.Fatalf("hold for another claim: %v %v", holders, err)
			}
		}
		loadOverMachine(t, sup, token)
	}
	requireOverMachines(t, sup, keep && scenario != "missing")
	var logs testlog.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		if a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}))
	publisher := &holderPublisher{}
	publisher.holdBy(func() string { return "ses-listener" })
	runner := &outbox{supervisor: sup, project: "legion", log: log, notices: publisher}
	topic := notify.RoleTopicPrefix + string(token)
	message := ""
	var err error
	for attempt := range 2 {
		if operation == "publish" {
			_, err = runner.publishTo(ctx, topic, "message", "payload", "dedupe")
		} else {
			_, err = runner.publishKept(ctx, topic, "message", "payload", "dedupe")
		}
		current := ""
		if err != nil {
			current = err.Error()
		}
		if attempt != 0 && current != message {
			t.Fatalf("second %s answered %q, first answered %q", operation, current, message)
		}
		message = current
	}
	if !keep && sup.count() != 0 {
		t.Fatalf("publication retained %d machines, want none", sup.count())
	}
	attempts, _ := publisher.snapshot()
	holds, holdErr := st.ClaimHolds(ctx, "legion", token)
	if holdErr != nil {
		t.Fatal(holdErr)
	}
	return heldTopicResult{errors.Is(err, notify.ErrNoHolder), message, attempts, holds, logs.String()}
}

// A publish to an over claim's role topic, kept or not, is held to the session the claim records
// (heldBack) as the claim's machine holds it, whether the daemon keeps that machine or evicted it
// and reads the stored claim (holdsTopicSession): the same refusal, error, publishes, session holds
// and log in each scenario. A session another claim holds, or one whose name no hold takes, is
// refused before any publish with one warning; a store that answers no hold stops the publish with
// its error; and a free session is held to the claim and both publishes go out, as they do where
// no claim is stored.
func TestOverHeldTopicMatchesBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"missing", "free", "held elsewhere", "invalid", "store failure"} {
		for _, operation := range []string{"publish", "publish kept"} {
			t.Run(scenario+"/"+operation, func(t *testing.T) {
				retained := overHeldTopicOutcome(t, true, scenario, operation)
				evicted := overHeldTopicOutcome(t, false, scenario, operation)
				if !reflect.DeepEqual(retained, evicted) {
					t.Fatalf("retained: %+v\nevicted: %+v", retained, evicted)
				}
				if scenario == "held elsewhere" || scenario == "invalid" {
					if !evicted.refused || evicted.attempts != 0 ||
						strings.Count(evicted.log, "outbox: not publishing to a claim") != 1 {
						t.Fatalf("%s: %+v, want refusal before publication and one warning", scenario, evicted)
					}
				} else if scenario == "store failure" {
					if evicted.refused || evicted.attempts != 0 || !strings.Contains(evicted.err, "hold store unavailable") {
						t.Fatalf("%s: %+v, want the store error before publication", scenario, evicted)
					}
				} else if evicted.refused || evicted.attempts != 2 {
					t.Fatalf("%s: %+v, want two publications", scenario, evicted)
				}
				if scenario == "free" {
					want := []supervise.Hold{{Kind: supervise.HoldSessionID, Name: "ses-shared"}}
					if !reflect.DeepEqual(evicted.holds, want) {
						t.Fatalf("free recorded session holds = %+v, want %+v", evicted.holds, want)
					}
				} else if len(evicted.holds) != 0 {
					t.Fatalf("%s: unexpected session holds %+v", scenario, evicted.holds)
				}
			})
		}
	}
}
