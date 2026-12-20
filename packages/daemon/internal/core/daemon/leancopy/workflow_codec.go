package leancopy

import (
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	wfcopy "github.com/sjawhar/legion/daemon/internal/core/workflow/leancopy"
)

// The type numbers of the routed step's round trip (Cores/Daemon/WorkflowLink.lean).
const (
	KindWorkflowState uint32 = iota
	KindWorkflowEvent
	KindWorkflowEffect
	KindWorkflowRun
)

// EncodeWorkflowRun is the state the routed step's copy loads: the limits, then the composed state.
func EncodeWorkflowRun(l daemon.Limits, s daemon.WorkflowState) []byte {
	var w leancodec.Writer
	PutWorkflowRun(&w, WorkflowRun{Limits: l, State: s})
	return w.Bytes()
}

func EncodeWorkflowEvent(e daemon.WorkflowEvent) []byte {
	var w leancodec.Writer
	PutWorkflowEvent(&w, e)
	return w.Bytes()
}

// EncodeWorkflowStep is what the routed step's copy answers: the next state, then the effects.
func EncodeWorkflowStep(s daemon.WorkflowState, effects []daemon.WorkflowEffect) []byte {
	var w leancodec.Writer
	PutWorkflowState(&w, s)
	leancodec.List(&w, effects, PutWorkflowEffect)
	return w.Bytes()
}

// DecodeWorkflowStep reads what EncodeWorkflowStep writes; an empty list reads as nil.
func DecodeWorkflowStep(b []byte) (daemon.WorkflowState, []daemon.WorkflowEffect, error) {
	r := leancodec.NewReader(b)
	s := GetWorkflowState(r)
	effects := leancodec.ReadList(r, GetWorkflowEffect)
	return s, effects, r.Done()
}

func PutWorkflowState(w *leancodec.Writer, s daemon.WorkflowState) {
	PutTable(w, s.Table)
	leancodec.List(w, s.Issues, wfcopy.PutState)
}

func GetWorkflowState(r *leancodec.Reader) daemon.WorkflowState {
	return daemon.WorkflowState{Table: GetTable(r), Issues: leancodec.ReadList(r, wfcopy.GetState)}
}

func MarkWorkflowState(p int64, s daemon.WorkflowState) daemon.WorkflowState {
	return daemon.WorkflowState{Table: MarkTable(p+1, s.Table), Issues: leancodec.MarkList(p+2, s.Issues, wfcopy.MarkState)}
}

func PutWorkflowEvent(w *leancodec.Writer, e daemon.WorkflowEvent) {
	w.String(string(e.Part))
	w.String(e.Issue)
	wfcopy.PutEvent(w, e.Workflow)
	PutTableEvent(w, e.Table)
}

func GetWorkflowEvent(r *leancodec.Reader) daemon.WorkflowEvent {
	return daemon.WorkflowEvent{Part: daemon.Part(r.String()), Issue: r.String(), Workflow: wfcopy.GetEvent(r),
		Table: GetTableEvent(r)}
}

func MarkWorkflowEvent(p int64, e daemon.WorkflowEvent) daemon.WorkflowEvent {
	return daemon.WorkflowEvent{Part: daemon.Part(leancodec.MarkString(p+1, string(e.Part))),
		Issue: leancodec.MarkString(p+2, e.Issue), Workflow: wfcopy.MarkEvent(p+3, e.Workflow),
		Table: MarkTableEvent(p+4, e.Table)}
}

func PutWorkflowEffect(w *leancodec.Writer, e daemon.WorkflowEffect) {
	w.String(string(e.Part))
	w.String(e.Issue)
	wfcopy.PutEffect(w, e.Workflow)
	PutTableEffect(w, e.Table)
}

func GetWorkflowEffect(r *leancodec.Reader) daemon.WorkflowEffect {
	return daemon.WorkflowEffect{Part: daemon.Part(r.String()), Issue: r.String(), Workflow: wfcopy.GetEffect(r),
		Table: GetTableEffect(r)}
}

func MarkWorkflowEffect(p int64, e daemon.WorkflowEffect) daemon.WorkflowEffect {
	return daemon.WorkflowEffect{Part: daemon.Part(leancodec.MarkString(p+1, string(e.Part))),
		Issue: leancodec.MarkString(p+2, e.Issue), Workflow: wfcopy.MarkEffect(p+3, e.Workflow),
		Table: MarkTableEffect(p+4, e.Table)}
}

// WorkflowRun is what the routed step's copy holds between events.
type WorkflowRun struct {
	Limits daemon.Limits
	State  daemon.WorkflowState
}

func PutWorkflowRun(w *leancodec.Writer, run WorkflowRun) {
	PutLimits(w, run.Limits)
	PutWorkflowState(w, run.State)
}

func GetWorkflowRun(r *leancodec.Reader) WorkflowRun {
	return WorkflowRun{Limits: GetLimits(r), State: GetWorkflowState(r)}
}

func MarkWorkflowRun(p int64, run WorkflowRun) WorkflowRun {
	return WorkflowRun{Limits: MarkLimits(p+1, run.Limits), State: MarkWorkflowState(p+2, run.State)}
}
