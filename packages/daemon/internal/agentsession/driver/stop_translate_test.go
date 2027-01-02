package driver

import (
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

func TestTranslateStopFacts(t *testing.T) {
	t.Parallel()
	id := uuid.New()
	inc := event.Incarnation{ExecutorID: "executor", Incarnation: id}
	ci := core.Incarnation{Executor: "executor", ID: id.String()}
	cases := []struct {
		kind event.Kind
		body any
		want core.Event
	}{
		{event.KindStopRequested, event.StopRequested{Origins: []uuid.UUID{id}}, core.StopRequested{Seq: 7, Origins: []string{id.String()}}},
		{event.KindStopChildren, event.StopChildren{RequestSeq: 3, Children: []event.ChildAsked{{Child: id, ChildRequestSeq: 4}}}, core.ChildrenStopping{Seq: 7, Request: 3, Children: []core.ChildAsk{{Child: id.String(), Request: 4}}}},
		{event.KindChildStopped, event.ChildStopped{Child: id, ChildRequestSeq: 4}, core.ChildStopped{Seq: 7, Child: id.String(), Request: 4}},
		{event.KindStopComplete, event.StopComplete{RequestSeq: 3}, core.StopComplete{Seq: 7, Request: 3}},
		{event.KindHoldSet, event.HoldSet{Origins: []uuid.UUID{id}}, core.HoldSet{Seq: 7, Origins: []string{id.String()}}},
		{event.KindHoldReleased, event.HoldReleased{Origin: id}, core.HoldReleased{Seq: 7, Origin: id.String()}},
		{event.KindLaunchReserved, event.LaunchReserved{AttemptID: uuid.New(), Incarnation: inc, Generation: 1, LaunchKind: "call", CallID: "call"}, core.LaunchReserved{Seq: 7, Incarnation: ci}},
		{event.KindProcessesEnded, event.ProcessesEnded{Incarnation: inc, Generation: 2, Cutoff: 5}, core.ProcessesEnded{Seq: 7, Incarnation: ci, Generation: 2, Cutoff: 5}},
		{event.KindProcessesEnded, event.ProcessesEnded{Incarnation: inc, Generation: 2, Cutoff: 5, DrainID: &id}, nil},
		{event.KindEvidenceSettled, event.EvidenceSettled{Incarnation: inc, CoveredThrough: 9, Basis: event.BasisGenerations}, core.ProcessesEnded{Seq: 7, Incarnation: ci, Cutoff: 9}},
		{event.KindEvidenceSettled, event.EvidenceSettled{Incarnation: inc, CoveredThrough: 9, Basis: event.BasisSessionCgroup}, core.ProcessesEnded{Seq: 7, Incarnation: ci, Cutoff: 9, Scope: core.ScopeSessionCgroup}},
		{event.KindProcessesLost, event.ProcessesLost{Incarnation: inc}, core.ProcessesLost{Seq: 7, Incarnation: ci}},
		{event.KindCallsFenced, event.CallsFenced{Incarnation: inc}, core.CallsFenced{Seq: 7, Incarnation: ci}},
		{event.KindEvidenceAsked, event.EvidenceAsked{RequestSeq: 3, Unresolved: []event.Incarnation{inc}}, core.EvidenceAsked{Seq: 7, Request: 3, Unresolved: []core.Incarnation{ci}}},
		{event.KindCompactionFailed, event.CompactionFailed{Reason: event.ReasonStopping}, core.CompactFailed{Stopping: true}},
		{event.KindCompactionFailed, event.CompactionFailed{Reason: event.ReasonStopping, RequestSeq: 3}, nil},
		{event.KindCompactionFailed, event.CompactionFailed{Reason: event.ReasonInterrupted}, core.CompactFailed{Interrupted: true}},
		{event.KindCompactRequested, event.CompactRequested{DeliveryID: "manual", Method: event.MethodSoft}, nil},
	}
	for _, tc := range cases {
		t.Run(string(tc.kind), func(t *testing.T) {
			ev, err := event.New(tc.kind, event.AuthorDriver, tc.body)
			if err != nil {
				t.Fatal(err)
			}
			ev.Seq = 7
			got, err := (&session{}).translate(replayEvent{Event: ev}, event.RefusalStreak{})
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("translate %s = %#v, %v; want %#v", tc.kind, got, err, tc.want)
			}
		})
	}
}

func TestSendResultOnlyOfferedToChild(t *testing.T) {
	t.Parallel()
	registry, err := tools.NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	s := &session{d: &Driver{tools: registry}}
	if names := s.allowed([]string{tools.Bash}); slices.Contains(names, tools.SendResult) {
		t.Fatalf("root offered send_result: %v", names)
	}
	parent := uuid.New()
	s.head.Spec.Parent = &parent
	if names := s.allowed([]string{tools.Bash}); !slices.Contains(names, tools.SendResult) {
		t.Fatalf("child omitted send_result: %v", names)
	}
	s.bound = []string{tools.Bash}
	if names := s.allowed([]string{tools.Bash}); slices.Contains(names, tools.SendResult) {
		t.Fatalf("child ignored the overlay restriction: %v", names)
	}
}
