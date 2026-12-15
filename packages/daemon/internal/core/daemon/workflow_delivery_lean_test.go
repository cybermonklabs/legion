package daemon_test

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/daemon/leancopy"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	deliverycopy "github.com/sjawhar/legion/daemon/internal/core/delivery/leancopy"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

type workflowDeliveryStep func(daemon.Limits, delivery.Limits, daemon.WorkflowDeliveryState, daemon.WorkflowDeliveryEvent) (daemon.WorkflowDeliveryState, []daemon.WorkflowDeliveryEffect)

func workflowDeliveryCompare(step workflowDeliveryStep, initial daemon.WorkflowDeliveryState, events []daemon.WorkflowDeliveryEvent) error {
	limits, dl := daemon.DefaultLimits(), delivery.Defaults()
	h, err := leancopy.WorkflowDelivery.Load(leancopy.EncodeWorkflowDeliveryRun(limits, dl, initial))
	if err != nil {
		return err
	}
	defer h.Close()
	s := initial
	for i, e := range events {
		next, effects := step(limits, dl, s, e)
		got, err := h.Step(leancopy.EncodeWorkflowDeliveryEvent(e))
		if err != nil {
			return fmt.Errorf("event %d (%s): %w", i, e.Part, err)
		}
		want := leancopy.EncodeWorkflowDeliveryStep(next, effects)
		if !bytes.Equal(got, want) {
			actual, actualEffects, err := leancopy.DecodeWorkflowDeliveryStep(got)
			if err != nil {
				return fmt.Errorf("event %d: decoding Lean: %w", i, err)
			}
			if d, ok := wfFirstDifference("State", reflect.ValueOf(next), reflect.ValueOf(actual)); ok {
				return fmt.Errorf("event %d: %s", i, d.String())
			}
			if d, ok := wfFirstDifference("effects", reflect.ValueOf(effects), reflect.ValueOf(actualEffects)); ok {
				return fmt.Errorf("event %d: %s", i, d.String())
			}
			return fmt.Errorf("event %d: encodings differ", i)
		}
		s = next
	}
	return nil
}

func workflowDeliverySequence(t testing.TB, seed uint64) (daemon.WorkflowDeliveryState, []daemon.WorkflowDeliveryEvent) {
	t.Helper()
	line := []workflow.LineStep{{Phase: workflow.StepPhase, Role: "auditor", Claim: wfClaim("auditor")},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: wfClaim(workflow.Implementer), Implements: true}}
	issue := wfAt(1, line)
	if seed%2 != 0 {
		issue.Issue = "LÉG-7"
	}
	initial := daemon.WorkflowDeliveryState{Workflow: wfOpened(daemon.DefaultLimits(), issue),
		Delivery: delivery.State{Sessions: []delivery.Session{{Agent: wfOwner, Known: true, Up: true, Launch: 1,
			Facts: delivery.Facts{Launch: 1, Ready: true, Recipient: true}}}}}
	s := initial
	var events []daemon.WorkflowDeliveryEvent
	add := func(e daemon.WorkflowDeliveryEvent) []daemon.WorkflowDeliveryEffect {
		events = append(events, e)
		var effects []daemon.WorkflowDeliveryEffect
		s, effects = daemon.StepWorkflowDelivery(daemon.DefaultLimits(), delivery.Defaults(), s, e)
		return effects
	}
	out := add(daemon.WorkflowDeliveryWorkflowEvent(daemon.WorkflowCoreEvent(issue.Issue,
		workflow.NewReport(5000, wfReport("auditor", workflow.VerdictFail, "")))))
	var published delivery.Publish
	var publishID core.EffectID
	for _, f := range out {
		if f.Part == daemon.PartDelivery && f.Delivery.Kind == delivery.EffectPublish {
			published, publishID = f.Delivery.Publish, f.Delivery.ID
		}
	}
	if len(s.Notices) != 1 || published.Notice == "" || publishID == 0 {
		t.Fatalf("stop did not open and publish one bound notice: bindings=%+v effects=%+v", s.Notices, out)
	}
	ref := s.Notices[0].Ref
	raw := add(daemon.WorkflowDeliveryWorkflowEvent(daemon.WorkflowTableEvent(daemon.NoticeCarriedEvent(5001, ref))))
	if !slices.ContainsFunc(raw, func(f daemon.WorkflowDeliveryEffect) bool {
		return f.Part == daemon.PartRoute && f.Route.Kind == daemon.RefuseExternalNoticeCarried
	}) {
		t.Fatalf("external carry was not refused: %+v", raw)
	}
	wrong := add(daemon.WorkflowDeliveryDeliveryEvent(delivery.NewNoticeShown(5002, delivery.NoticeShown{Notice: published.Notice, Agent: published.Recipient, Launch: published.Launch, Attempt: published.Attempt + 1})))
	if slices.ContainsFunc(wrong, func(f daemon.WorkflowDeliveryEffect) bool {
		return f.Part == daemon.PartDelivery && f.Delivery.Kind == delivery.EffectNoticeCarried
	}) {
		t.Fatalf("wrong attempt was carried: %+v", wrong)
	}
	if _, found := wfFind(s.Workflow.Table, ref); !found {
		t.Fatalf("wrong attempt ended obligation %+v", ref)
	}
	begun := add(daemon.WorkflowDeliveryDeliveryEvent(delivery.NewBegin(5003, publishID)))
	if slices.ContainsFunc(begun, func(f daemon.WorkflowDeliveryEffect) bool { return f.Part == daemon.PartRoute }) {
		t.Fatalf("bound publish begin was refused: %+v", begun)
	}
	unrelated := add(daemon.WorkflowDeliveryDeliveryEvent(delivery.NewBegin(5003, publishID+1)))
	if !slices.ContainsFunc(unrelated, func(f daemon.WorkflowDeliveryEffect) bool {
		return f.Part == daemon.PartRoute && f.Route.Kind == daemon.RefuseDeliveryEvent
	}) {
		t.Fatalf("unrelated publish begin was not refused: %+v", unrelated)
	}
	add(daemon.WorkflowDeliveryDeliveryEvent(delivery.NewPublished(5003, publishID, delivery.PublishAccepted)))
	add(daemon.WorkflowDeliveryDeliveryEvent(delivery.NewNoticeShown(5004, delivery.NoticeShown{Notice: "unrelated", Agent: published.Recipient, Launch: published.Launch, Attempt: published.Attempt})))
	add(daemon.WorkflowDeliveryDeliveryEvent(delivery.NewNoticeShown(5005, delivery.NoticeShown{Notice: published.Notice, Agent: published.Recipient, Launch: published.Launch, Attempt: published.Attempt})))
	// The turn end of the launch that showed the notice carries it, and the route takes that event
	// only for a launch whose turn showed one of its own notices (route_workflow_delivery.go:110-123).
	carried := add(daemon.WorkflowDeliveryDeliveryEvent(delivery.NewTurnEnded(5006,
		delivery.Turn{Agent: published.Recipient, Launch: published.Launch, Obs: delivery.Obs{Conn: 1, Frame: 1}})))
	if !slices.ContainsFunc(carried, func(f daemon.WorkflowDeliveryEffect) bool {
		return f.Part == daemon.PartDelivery && f.Delivery.Kind == delivery.EffectNoticeCarried && f.Delivery.NoticeCarried.Notice == published.Notice
	}) {
		t.Fatalf("matching notice was not carried at the turn end: %+v", carried)
	}
	if _, found := wfFind(s.Workflow.Table, ref); found {
		t.Fatalf("matching carry left obligation %+v open", ref)
	}
	rng := rand.New(rand.NewPCG(seed, 6532))
	for i := range 32 {
		at := core.Time(6000 + i*100)
		var e delivery.Event
		kind := rng.IntN(7)
		if i < 7 {
			kind = i
		}
		switch kind {
		case 0:
			e = delivery.NewTick(at)
		case 1:
			e = delivery.NewRestart(at)
		case 2:
			e = delivery.NewUp(at, delivery.Up{Agent: wfOwner, Launch: 1})
		case 3:
			e = delivery.NewDown(at, delivery.Down{Agent: wfOwner, Launch: 1})
		case 4:
			e = delivery.NewFacts(at, wfOwner, delivery.Facts{Launch: 1, Ready: true, Recipient: true})
		case 5:
			e = delivery.NewTaskReady(at, delivery.TaskReady{Task: "other", Agent: wfOwner})
		default:
			e = delivery.NewBegin(at, core.EffectID(rng.IntN(9)))
		}
		add(daemon.WorkflowDeliveryDeliveryEvent(e))
	}
	return initial, events
}

func TestWorkflowDeliveryStepAgreesWithLean(t *testing.T) {
	wfRequireLean(t)
	for seed := range uint64(48) {
		initial, events := workflowDeliverySequence(t, seed)
		if err := workflowDeliveryCompare(daemon.StepWorkflowDelivery, initial, events); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
	}
}

func FuzzWorkflowDeliveryStepAgreesWithLean(f *testing.F) {
	wfRequireLean(f)
	for seed := range uint64(8) {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, seed uint64) {
		initial, events := workflowDeliverySequence(t, seed)
		if err := workflowDeliveryCompare(daemon.StepWorkflowDelivery, initial, events); err != nil {
			t.Fatal(err)
		}
	})
}

func TestWorkflowDeliveryComparisonRejectsDroppedRefusal(t *testing.T) {
	wfRequireLean(t)
	initial, events := workflowDeliverySequence(t, 0)
	broken := func(l daemon.Limits, dl delivery.Limits, s daemon.WorkflowDeliveryState, e daemon.WorkflowDeliveryEvent) (daemon.WorkflowDeliveryState, []daemon.WorkflowDeliveryEffect) {
		next, effects := daemon.StepWorkflowDelivery(l, dl, s, e)
		if e.Part == daemon.PartTable && e.Workflow.Table.Kind == daemon.TableNoticeCarried {
			return next, nil
		}
		return next, effects
	}
	if err := workflowDeliveryCompare(daemon.StepWorkflowDelivery, initial, events); err != nil {
		t.Fatalf("unchanged: %v", err)
	}
	if err := workflowDeliveryCompare(broken, initial, events); err == nil ||
		!strings.Contains(err.Error(), "event 1:") || !strings.Contains(err.Error(), "effects[0]") {
		t.Fatalf("dropped refusal should differ at event 1 effects[0], got %v", err)
	}
}

func TestWorkflowDeliveryCodecRoundTrip(t *testing.T) {
	wfRequireLean(t)
	types := []any{
		daemon.WorkflowDeliveryNotice{}, daemon.WorkflowDeliveryPublish{}, daemon.WorkflowDeliveryState{},
		daemon.WorkflowDeliveryEvent{}, daemon.WorkflowDeliveryRefusal{}, daemon.WorkflowDeliveryEffect{},
		leancopy.WorkflowDeliveryRun{},
	}
	for kind, sample := range types {
		values := deliverycopy.Values(16, uint64(6532+kind), sample)
		if len(values) == 0 {
			t.Fatalf("type %d produced no values", kind)
		}
		for i, value := range values {
			got, err := leancopy.WorkflowDelivery.RoundTrip(uint32(kind), deliverycopy.Encode(value))
			if err != nil {
				t.Fatalf("type %d value %d: %v", kind, i, err)
			}
			r := leancodec.NewReader(got)
			actual := deliverycopy.GetAs(r, value)
			if err := r.Done(); err != nil {
				t.Fatalf("type %d value %d: %v", kind, i, err)
			}
			if want := deliverycopy.Mark(1, value); !reflect.DeepEqual(actual, want) {
				t.Fatalf("type %d value %d: got %+v, want %+v", kind, i, actual, want)
			}
		}
	}
	t.Run("swapped ID fields", func(t *testing.T) {
		value := daemon.WorkflowDeliveryNotice{Notice: "notice", Ref: daemon.ID{Kind: "kind", Subject: "subject", Episode: 7}}
		broken := value
		broken.Ref.Kind, broken.Ref.Subject = broken.Ref.Subject, broken.Ref.Kind
		got, err := leancopy.WorkflowDelivery.RoundTrip(0, deliverycopy.Encode(broken))
		if err != nil {
			t.Fatal(err)
		}
		r := leancodec.NewReader(got)
		actual := deliverycopy.Get[daemon.WorkflowDeliveryNotice](r)
		if err := r.Done(); err != nil {
			t.Fatal(err)
		}
		if reflect.DeepEqual(actual, deliverycopy.Mark(1, value)) {
			t.Fatal("round trip missed swapped ID fields")
		}
	})
}
