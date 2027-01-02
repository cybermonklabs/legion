package sessionlog

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A reaper's challenge carries the cutoff of its own generation: the log sequence of that
// generation's last committed tool_started, and 0 for a generation that started none. The
// incarnation's watermark is a different number, and a report that carries it is refused.
func TestAChallengeCarriesItsOwnGenerationsLastStart(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "cutoff-exec")
	reporter := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")

	// Generation 1 starts one tool, with unrelated rows interleaved around it, so a count and a
	// sequence cannot be mistaken for each other.
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}),
		mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, Step: 1, Model: "m"}),
		mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: "call-1",
			Name: "bash", Placement: event.PlacementExecutor}))
	first := start
	first.CallID, first.Generation, first.CgroupID = "call-1", 1, 1
	startSeq := mustWrite(t, l, sid, epoch, mustEvent(t, event.KindToolStarted, event.AuthorExecutor, first))[0]
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindModelReply, event.AuthorDriver,
		event.ModelReply{Turn: 1, Step: 2, Model: "m"}))
	if _, err := l.AppendResult(ctx, sid, mustEvent(t, event.KindToolResult, event.AuthorExecutor,
		event.ToolResult{CallID: "call-1", Status: event.StatusOK})); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnEnded, event.AuthorDriver,
		event.TurnEnded{Turn: 1, Code: event.CodeDone}))

	// Generation 1 answers with its own start's sequence, which is not 1.
	request, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-cutoff", Reason: "test"}), AppendOpts{})
	drain, err := l.ConfirmDrained(ctx, sid, reporter, DrainRequest{RequestSeq: request,
		Incarnation: reporter.Incarnation, Generation: 1})
	if err != nil {
		t.Fatalf("the drain of generation 1: %v", err)
	}
	if drain.Cutoff != startSeq || startSeq < 2 {
		t.Fatalf("the challenge carries cutoff %d; want generation 1's start at %d", drain.Cutoff, startSeq)
	}
	ended := func(generation, cutoff int64, drainID uuid.UUID) event.Event {
		return mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor, event.ProcessesEnded{
			Incarnation: event.Incarnation{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation},
			Generation:  generation, RequestSeq: request, Cutoff: cutoff, DrainID: &drainID})
	}
	if _, err := l.AppendEvidence(ctx, sid, reporter, ended(1, startSeq+1, drain.DrainID)); !errors.Is(err, ErrStaleReport) {
		t.Fatalf("an inflated cutoff: %v, want ErrStaleReport", err)
	}
	if _, err := l.AppendEvidence(ctx, sid, reporter, ended(1, 0, drain.DrainID)); !errors.Is(err, ErrStaleReport) {
		t.Fatalf("a stale cutoff: %v, want ErrStaleReport", err)
	}
	if _, err := l.AppendEvidence(ctx, sid, reporter, ended(1, startSeq, drain.DrainID)); err != nil {
		t.Fatalf("generation 1's own cutoff: %v", err)
	}
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindStopComplete, event.AuthorDriver,
		event.StopComplete{RequestSeq: request, DeliveryID: "stop-cutoff"}))

	// Generation 2 opens, starts nothing, and answers 0 - not generation 1's sequence.
	second := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "reaper", Generation: 2,
		CgroupID: 2, LauncherID: uuid.New()}
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, second); err != nil {
		t.Fatalf("generation 2 opened: %v", err)
	}
	if granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, second.AttemptID, second.LauncherID,
		executorForker()); err != nil || !granted {
		t.Fatalf("generation 2's reaper right: %v, %v", granted, err)
	}
	if err := l.HandoffLaunchTicket(ctx, sid, reporter, second.AttemptID, second.LauncherID,
		"reaper", reaperForker()); err != nil {
		t.Fatal(err)
	}
	next, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-cutoff-2", Reason: "test"}), AppendOpts{})
	later, err := l.ConfirmDrained(ctx, sid, reporter, DrainRequest{RequestSeq: next,
		Incarnation: reporter.Incarnation, Generation: 2})
	if err != nil {
		t.Fatalf("the drain of generation 2: %v", err)
	}
	if later.Cutoff != 0 {
		t.Fatalf("the challenge of a generation that started nothing carries %d; want 0", later.Cutoff)
	}
	report := mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor, event.ProcessesEnded{
		Incarnation: event.Incarnation{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation},
		Generation:  2, RequestSeq: next, Cutoff: startSeq, DrainID: &later.DrainID})
	if _, err := l.AppendEvidence(ctx, sid, reporter, report); !errors.Is(err, ErrStaleReport) {
		t.Fatalf("generation 2 reporting generation 1's start: %v, want ErrStaleReport", err)
	}
	if _, err := l.AppendEvidence(ctx, sid, reporter, ended(2, 0, later.DrainID)); !errors.Is(err, ErrStaleReport) {
		t.Fatalf("generation 2 answering the wrong Stop: %v, want ErrStaleReport", err)
	}
	answer := func(group uint64) event.Event {
		return mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor, event.ProcessesEnded{
			Incarnation: event.Incarnation{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation},
			Generation:  2, RequestSeq: next, Scope: "delegated", CgroupID: group, DrainID: &later.DrainID})
	}
	if _, err := l.AppendEvidence(ctx, sid, reporter, answer(1)); !errors.Is(err, ErrStaleReport) {
		t.Fatalf("generation 2 reporting the previous group: %v, want ErrStaleReport", err)
	}
	if _, err := l.AppendEvidence(ctx, sid, reporter, answer(2)); err != nil {
		t.Fatalf("generation 2's own empty report: %v", err)
	}
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindStopComplete, event.AuthorDriver,
		event.StopComplete{RequestSeq: next, DeliveryID: "stop-cutoff-2"}))
}

// A driver's route is authorized by the capability the log issued at acquisition, never by the
// epoch, the owner name or an incarnation, which are public; an executor credential authorizes
// no driver use, and a capability and a credential together are refused.
func TestADriverUseNeedsItsHolderCapability(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "use-exec")
	reporter := reporterOf(t, start)
	driver := uuid.New()
	taken, err := l.AcquireLeaseAs(ctx, sid, "driver", driver, true)
	if err != nil || taken.Holder.Secret == "" {
		t.Fatalf("acquire as a driver process: %+v, %v", taken, err)
	}
	if printed := taken.Holder.String(); strings.Contains(printed, taken.Holder.Secret) {
		t.Fatalf("the capability printed its secret: %s", printed)
	}
	mustWrite(t, l, sid, taken.Epoch,
		mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}),
		mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: "call-1",
			Name: "search", Placement: event.PlacementDriver}))
	use := event.UseBegun{UseID: uuid.New(), CallID: "call-1", Server: "search",
		Via: event.UseViaDriver, DriverIncarnation: &driver}

	// The public identity with no capability, with a wrong one, and with an executor credential.
	for _, bad := range []struct {
		name string
		auth UseAuth
	}{
		{"no capability", UseAuth{Epoch: taken.Epoch}},
		{"a wrong secret", UseAuth{Epoch: taken.Epoch, Holder: HolderCapability{SessionID: sid,
			Epoch: taken.Epoch, Incarnation: driver, Secret: uuid.NewString()}}},
		{"an executor credential", UseAuth{Epoch: taken.Epoch, Reporter: reporter}},
	} {
		if _, err := l.BeginMCPUse(ctx, sid, bad.auth, use); !errors.Is(err, ErrFenced) {
			t.Fatalf("a driver use with %s: %v, want ErrFenced", bad.name, err)
		}
	}
	both := UseAuth{Epoch: taken.Epoch, Reporter: reporter, Holder: taken.Holder}
	if _, err := l.BeginMCPUse(ctx, sid, both, use); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a use presenting both authorities: %v, want ErrForbidden", err)
	}

	auth := UseAuth{Epoch: taken.Epoch, Holder: taken.Holder}
	admitted, err := l.BeginMCPUse(ctx, sid, auth, use)
	if err != nil || !admitted.Fresh || admitted.Seq == 0 || admitted.Credential.Token == "" {
		t.Fatalf("the admitted use: %+v, %v; want a fresh admission with its completion capability", admitted, err)
	}
	// A repeat is a receipt, never leave to send again, and a second use of that call is refused.
	again, err := l.BeginMCPUse(ctx, sid, auth, use)
	if err != nil || again.Fresh || again.Seq != admitted.Seq {
		t.Fatalf("a repeat of the use: %+v, %v; want a receipt at %d", again, err, admitted.Seq)
	}
	other := use
	other.UseID = uuid.New()
	if _, err := l.BeginMCPUse(ctx, sid, auth, other); !errors.Is(err, ErrUseBegun) {
		t.Fatalf("a second use of one call: %v, want ErrUseBegun", err)
	}
	open, err := l.OpenMCPUses(ctx, sid)
	if err != nil || len(open) != 1 || open[0].UseID != use.UseID {
		t.Fatalf("the open uses are %+v, %v; want the one that was begun", open, err)
	}

	// A takeover rotates the capability: the stale one admits nothing, and the completion
	// capability of the use already begun still completes it and begins nothing new.
	if err := l.Release(ctx, sid, taken.Epoch); err != nil {
		t.Fatal(err)
	}
	next, err := l.AcquireLeaseAs(ctx, sid, "second-driver", uuid.New(), true)
	if err != nil {
		t.Fatalf("the takeover: %v", err)
	}
	if next.Holder.Secret == taken.Holder.Secret {
		t.Fatal("the takeover reused the capability of the lease it replaced")
	}
	stale := use
	stale.UseID = uuid.New()
	stale.CallID = ""
	stale.Server = ""
	stale.Hook = &event.UseHook{Key: "k", HookID: "h", SourceKind: "builtin", SourceName: "stop"}
	if _, err := l.BeginMCPUse(ctx, sid, UseAuth{Epoch: next.Epoch, Holder: taken.Holder}, stale); !errors.Is(err, ErrFenced) {
		t.Fatalf("the replaced capability admitted a use: %v, want ErrFenced", err)
	}
	if _, err := l.CompleteDriverUse(ctx, admitted.Credential, sid, use.UseID, event.StatusOK,
		event.CallToolResult{}); err != nil {
		t.Fatalf("the completion of a use begun before the takeover: %v", err)
	}
	if open, err := l.OpenMCPUses(ctx, sid); err != nil || len(open) != 0 {
		t.Fatalf("after the completion the open uses are %+v, %v; want none", open, err)
	}
	wrong := admitted.Credential
	wrong.UseID = uuid.New()
	if _, err := l.CompleteDriverUse(ctx, wrong, sid, wrong.UseID, event.StatusOK,
		event.CallToolResult{}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a completion capability used for another operation: %v, want ErrForbidden", err)
	}
}

// A planted secret through the paths that would leak one: every formatting verb on Taken, JSON,
// a structured log line, and the error of a refused admission, which carries the secret as a
// bound parameter.
func TestAHolderSecretNeverPrints(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid := newSession(t, l)
	const planted = "planted-7f3a9b2c-secret-never-prints"
	taken := Taken{Epoch: 7, Holder: HolderCapability{SessionID: sid, Epoch: 7,
		Incarnation: uuid.New(), Secret: planted}}
	for _, format := range []string{"%v", "%+v", "%#v", "%s"} {
		printed := fmt.Sprintf(format, taken)
		if strings.Contains(printed, planted) {
			t.Fatalf("%s printed the secret: %s", format, printed)
		}
		if !strings.Contains(printed, "elided") {
			t.Fatalf("%s printed no marker where the secret is: %s", format, printed)
		}
	}
	encoded, err := json.Marshal(taken)
	if err != nil || strings.Contains(string(encoded), planted) {
		t.Fatalf("JSON carried the secret: %s, %v", encoded, err)
	}
	var logged testlog.Buffer
	slog.New(slog.NewTextHandler(&logged, nil)).Info("lease", "taken", taken, "holder", taken.Holder)
	if strings.Contains(logged.String(), planted) {
		t.Fatalf("a log line carried the secret: %s", logged.String())
	}
	// The refusal path: the secret reaches the database as a bound parameter of a call that fails.
	use := event.UseBegun{UseID: uuid.New(), Via: event.UseViaDriver, DriverIncarnation: &taken.Holder.Incarnation,
		Hook: &event.UseHook{Key: "k", HookID: "h", SourceKind: "builtin", SourceName: "stop"}}
	_, err = l.BeginMCPUse(ctx, sid, UseAuth{Epoch: taken.Epoch, Holder: taken.Holder}, use)
	if err == nil {
		t.Fatal("a use with a capability of no lease was admitted")
	}
	if strings.Contains(err.Error(), planted) {
		t.Fatalf("the refusal carried the secret: %v", err)
	}
}
