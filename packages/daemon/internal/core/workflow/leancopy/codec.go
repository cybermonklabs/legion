// Package leancopy carries internal/core/workflow's values to its Lean copy and back: the
// internal/core/leancodec writers, readers and marks of the workflow types, each struct's fields in
// the order Go declares them, and the exports of the Lean module Cores.Workflow.Link (link.go, with
// the tags leancopy and cgo). Its archive is lake build Cores.Workflow.Link:archive in
// internal/core/lean. Only tests import this package.
package leancopy

import (
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// The type numbers of Cores/Workflow/Link.lean's roundtrip.
const (
	KindState uint32 = iota
	KindPullRequest
	KindTask
	KindLineStep
	KindRun
	KindRow
	KindApplied
	KindOwed
	KindEvent
	KindReport
	KindEffect
	KindOwe
	KindHandoff
	KindNotice
	KindRefusal
	KindWorkPoint
)

func EncodeState(s workflow.State) []byte {
	var w leancodec.Writer
	PutState(&w, s)
	return w.Bytes()
}

func EncodeEvent(e workflow.Event) []byte {
	var w leancodec.Writer
	PutEvent(&w, e)
	return w.Bytes()
}

// EncodeStep writes a step's answer as the Lean copy's step answers it: the next state, then the
// effect list.
func EncodeStep(s workflow.State, effects []workflow.Effect) []byte {
	var w leancodec.Writer
	PutState(&w, s)
	leancodec.List(&w, effects, PutEffect)
	return w.Bytes()
}

// DecodeStep reads what EncodeStep writes; an empty effect list reads as nil.
func DecodeStep(b []byte) (workflow.State, []workflow.Effect, error) {
	r := leancodec.NewReader(b)
	s := GetState(r)
	effects := leancodec.ReadList(r, GetEffect)
	if err := r.Done(); err != nil {
		return workflow.State{}, nil, err
	}
	return s, effects, nil
}

func PutState(w *leancodec.Writer, s workflow.State) {
	w.String(s.Issue)
	w.String(s.Tree)
	w.Int64(s.Generation)
	w.String(s.Owner)
	w.Bool(s.Lingers)
	w.Bool(s.MergerOwed)
	w.Bool(s.Attests)
	PutPullRequest(w, s.PullRequest)
	w.Int64(int64(s.MovedAt))
	leancodec.List(w, s.Tasks, PutTask)
	leancodec.List(w, s.Runs, PutRun)
	leancodec.List(w, s.Rows, PutRow)
	leancodec.List(w, s.Applied, PutApplied)
	leancodec.List(w, s.Owed, PutOwed)
	w.Int64(int64(s.LastEffect))
}

func GetState(r *leancodec.Reader) workflow.State {
	return workflow.State{Issue: r.String(), Tree: r.String(), Generation: r.Int64(), Owner: r.String(),
		Lingers: r.Bool(), MergerOwed: r.Bool(), Attests: r.Bool(), PullRequest: GetPullRequest(r),
		MovedAt: core.Time(r.Int64()), Tasks: leancodec.ReadList(r, GetTask), Runs: leancodec.ReadList(r, GetRun),
		Rows: leancodec.ReadList(r, GetRow), Applied: leancodec.ReadList(r, GetApplied),
		Owed: leancodec.ReadList(r, GetOwed), LastEffect: core.EffectID(r.Int64())}
}

func MarkState(at int64, s workflow.State) workflow.State {
	return workflow.State{Issue: leancodec.MarkString(at+1, s.Issue), Tree: leancodec.MarkString(at+2, s.Tree),
		Generation: leancodec.MarkInt64(at+3, s.Generation), Owner: leancodec.MarkString(at+4, s.Owner),
		Lingers: leancodec.MarkBool(at+5, s.Lingers), MergerOwed: leancodec.MarkBool(at+6, s.MergerOwed),
		Attests: leancodec.MarkBool(at+7, s.Attests), PullRequest: MarkPullRequest(at+8, s.PullRequest),
		MovedAt: core.Time(leancodec.MarkInt64(at+9, int64(s.MovedAt))),
		Tasks:   leancodec.MarkList(at+10, s.Tasks, MarkTask), Runs: leancodec.MarkList(at+11, s.Runs, MarkRun),
		Rows: leancodec.MarkList(at+12, s.Rows, MarkRow), Applied: leancodec.MarkList(at+13, s.Applied, MarkApplied),
		Owed:       leancodec.MarkList(at+14, s.Owed, MarkOwed),
		LastEffect: core.EffectID(leancodec.MarkInt64(at+15, int64(s.LastEffect)))}
}

func PutPullRequest(w *leancodec.Writer, p workflow.PullRequest) {
	w.String(p.State)
	w.String(p.Head)
}

func GetPullRequest(r *leancodec.Reader) workflow.PullRequest {
	return workflow.PullRequest{State: r.String(), Head: r.String()}
}

func MarkPullRequest(at int64, p workflow.PullRequest) workflow.PullRequest {
	return workflow.PullRequest{State: leancodec.MarkString(at+1, p.State), Head: leancodec.MarkString(at+2, p.Head)}
}

func PutTask(w *leancodec.Writer, t workflow.Task) {
	w.String(t.ID)
	leancodec.List(w, t.Line, PutLineStep)
	w.Int64(t.At)
	w.String(string(t.State))
	w.String(t.StoppedReason)
	w.Int64(t.Pass)
}

func GetTask(r *leancodec.Reader) workflow.Task {
	return workflow.Task{ID: r.String(), Line: leancodec.ReadList(r, GetLineStep), At: r.Int64(),
		State: workflow.TaskState(r.String()), StoppedReason: r.String(), Pass: r.Int64()}
}

func MarkTask(at int64, t workflow.Task) workflow.Task {
	return workflow.Task{ID: leancodec.MarkString(at+1, t.ID), Line: leancodec.MarkList(at+2, t.Line, MarkLineStep),
		At: leancodec.MarkInt64(at+3, t.At), State: workflow.TaskState(leancodec.MarkString(at+4, string(t.State))),
		StoppedReason: leancodec.MarkString(at+5, t.StoppedReason), Pass: leancodec.MarkInt64(at+6, t.Pass)}
}

func PutLineStep(w *leancodec.Writer, l workflow.LineStep) {
	w.String(string(l.Phase))
	w.String(l.Role)
	w.String(l.Claim)
	w.Bool(l.Implements)
}

func GetLineStep(r *leancodec.Reader) workflow.LineStep {
	return workflow.LineStep{Phase: workflow.Phase(r.String()), Role: r.String(), Claim: r.String(),
		Implements: r.Bool()}
}

func MarkLineStep(at int64, l workflow.LineStep) workflow.LineStep {
	return workflow.LineStep{Phase: workflow.Phase(leancodec.MarkString(at+1, string(l.Phase))),
		Role: leancodec.MarkString(at+2, l.Role), Claim: leancodec.MarkString(at+3, l.Claim),
		Implements: leancodec.MarkBool(at+4, l.Implements)}
}

func PutRun(w *leancodec.Writer, u workflow.Run) {
	w.String(u.Task)
	w.Int64(u.Place)
	w.String(u.Role)
	w.String(u.Claim)
	w.Int64(u.Entry)
	w.Bool(u.MovedBack)
	w.Bool(u.Given)
}

func GetRun(r *leancodec.Reader) workflow.Run {
	return workflow.Run{Task: r.String(), Place: r.Int64(), Role: r.String(), Claim: r.String(), Entry: r.Int64(),
		MovedBack: r.Bool(), Given: r.Bool()}
}

func MarkRun(at int64, u workflow.Run) workflow.Run {
	return workflow.Run{Task: leancodec.MarkString(at+1, u.Task), Place: leancodec.MarkInt64(at+2, u.Place),
		Role: leancodec.MarkString(at+3, u.Role), Claim: leancodec.MarkString(at+4, u.Claim),
		Entry: leancodec.MarkInt64(at+5, u.Entry), MovedBack: leancodec.MarkBool(at+6, u.MovedBack),
		Given: leancodec.MarkBool(at+7, u.Given)}
}

func PutRow(w *leancodec.Writer, o workflow.Row) {
	w.String(o.Task)
	w.Int64(o.Place)
	w.String(o.Role)
	w.String(o.Claim)
	w.String(o.Commit)
	w.String(o.Verdict)
	w.String(o.Summary)
	w.String(o.Record)
	w.Int64(o.Version)
	w.String(o.Report)
	w.String(o.Session)
	w.Int64(int64(o.Completed))
	leancodec.List(w, o.FailedTasks, (*leancodec.Writer).String)
	w.String(o.Decision)
	w.String(o.DecisionHead)
	w.Int64(o.Rating)
	w.String(o.Reason)
}

func GetRow(r *leancodec.Reader) workflow.Row {
	return workflow.Row{Task: r.String(), Place: r.Int64(), Role: r.String(), Claim: r.String(),
		Commit: r.String(), Verdict: r.String(), Summary: r.String(), Record: r.String(), Version: r.Int64(),
		Report: r.String(), Session: r.String(), Completed: core.Time(r.Int64()),
		FailedTasks: leancodec.ReadList(r, (*leancodec.Reader).String), Decision: r.String(),
		DecisionHead: r.String(), Rating: r.Int64(), Reason: r.String()}
}

func MarkRow(at int64, o workflow.Row) workflow.Row {
	return workflow.Row{Task: leancodec.MarkString(at+1, o.Task), Place: leancodec.MarkInt64(at+2, o.Place),
		Role: leancodec.MarkString(at+3, o.Role), Claim: leancodec.MarkString(at+4, o.Claim),
		Commit: leancodec.MarkString(at+5, o.Commit), Verdict: leancodec.MarkString(at+6, o.Verdict),
		Summary: leancodec.MarkString(at+7, o.Summary), Record: leancodec.MarkString(at+8, o.Record),
		Version: leancodec.MarkInt64(at+9, o.Version), Report: leancodec.MarkString(at+10, o.Report),
		Session:     leancodec.MarkString(at+11, o.Session),
		Completed:   core.Time(leancodec.MarkInt64(at+12, int64(o.Completed))),
		FailedTasks: leancodec.MarkList(at+13, o.FailedTasks, leancodec.MarkString),
		Decision:    leancodec.MarkString(at+14, o.Decision), DecisionHead: leancodec.MarkString(at+15, o.DecisionHead),
		Rating: leancodec.MarkInt64(at+16, o.Rating), Reason: leancodec.MarkString(at+17, o.Reason)}
}

func PutApplied(w *leancodec.Writer, a workflow.Applied) {
	w.String(a.Key)
	w.String(a.Report)
}

func GetApplied(r *leancodec.Reader) workflow.Applied {
	return workflow.Applied{Key: r.String(), Report: r.String()}
}

func MarkApplied(at int64, a workflow.Applied) workflow.Applied {
	return workflow.Applied{Key: leancodec.MarkString(at+1, a.Key), Report: leancodec.MarkString(at+2, a.Report)}
}

func PutOwed(w *leancodec.Writer, o workflow.Owed) {
	w.Int64(int64(o.Effect))
	w.String(o.Claim)
	w.String(o.Task)
	w.Int64(o.Place)
	w.String(o.Role)
	w.Int64(o.Entry)
}

func GetOwed(r *leancodec.Reader) workflow.Owed {
	return workflow.Owed{Effect: core.EffectID(r.Int64()), Claim: r.String(), Task: r.String(), Place: r.Int64(),
		Role: r.String(), Entry: r.Int64()}
}

func MarkOwed(at int64, o workflow.Owed) workflow.Owed {
	return workflow.Owed{Effect: core.EffectID(leancodec.MarkInt64(at+1, int64(o.Effect))),
		Claim: leancodec.MarkString(at+2, o.Claim), Task: leancodec.MarkString(at+3, o.Task),
		Place: leancodec.MarkInt64(at+4, o.Place), Role: leancodec.MarkString(at+5, o.Role),
		Entry: leancodec.MarkInt64(at+6, o.Entry)}
}

func PutEvent(w *leancodec.Writer, e workflow.Event) {
	w.String(string(e.Kind))
	w.Int64(int64(e.At))
	PutReport(w, e.Report)
	w.Int64(int64(e.Effect))
	PutWorkPoint(w, e.Point)
}

func GetEvent(r *leancodec.Reader) workflow.Event {
	return workflow.Event{Kind: workflow.EventKind(r.String()), At: core.Time(r.Int64()), Report: GetReport(r),
		Effect: core.EffectID(r.Int64()), Point: GetWorkPoint(r)}
}

func MarkEvent(at int64, e workflow.Event) workflow.Event {
	return workflow.Event{Kind: workflow.EventKind(leancodec.MarkString(at+1, string(e.Kind))),
		At: core.Time(leancodec.MarkInt64(at+2, int64(e.At))), Report: MarkReport(at+3, e.Report),
		Effect: core.EffectID(leancodec.MarkInt64(at+4, int64(e.Effect))), Point: MarkWorkPoint(at+5, e.Point)}
}

func PutWorkPoint(w *leancodec.Writer, p workflow.WorkPoint) {
	w.String(p.Kind)
	w.String(p.Subject)
	w.Int64(p.Episode)
}

func GetWorkPoint(r *leancodec.Reader) workflow.WorkPoint {
	return workflow.WorkPoint{Kind: r.String(), Subject: r.String(), Episode: r.Int64()}
}

func MarkWorkPoint(at int64, p workflow.WorkPoint) workflow.WorkPoint {
	return workflow.WorkPoint{Kind: leancodec.MarkString(at+1, p.Kind), Subject: leancodec.MarkString(at+2, p.Subject),
		Episode: leancodec.MarkInt64(at+3, p.Episode)}
}

func PutReport(w *leancodec.Writer, p workflow.Report) {
	w.String(p.Key)
	w.String(p.Claim)
	w.String(p.Role)
	w.String(p.Task)
	w.Int64(p.Generation)
	w.Int64(p.Serving)
	w.Int64(p.Entry)
	w.String(p.Commit)
	w.String(p.Verdict)
	w.String(p.Summary)
	w.Int64(p.ReturnTo)
	leancodec.List(w, p.FailedTasks, (*leancodec.Writer).String)
	w.String(p.Body)
	w.String(string(p.Write))
	w.String(p.Record)
	w.Int64(p.Version)
	w.String(p.Session)
	w.Bool(p.GitHubUnread)
	w.Int64(p.Rating)
	w.String(p.Reason)
	w.Bool(p.MustRate)
}

func GetReport(r *leancodec.Reader) workflow.Report {
	return workflow.Report{Key: r.String(), Claim: r.String(), Role: r.String(), Task: r.String(),
		Generation: r.Int64(), Serving: r.Int64(), Entry: r.Int64(), Commit: r.String(), Verdict: r.String(),
		Summary: r.String(), ReturnTo: r.Int64(), FailedTasks: leancodec.ReadList(r, (*leancodec.Reader).String),
		Body: r.String(), Write: workflow.Write(r.String()), Record: r.String(), Version: r.Int64(),
		Session: r.String(), GitHubUnread: r.Bool(), Rating: r.Int64(), Reason: r.String(), MustRate: r.Bool()}
}

func MarkReport(at int64, p workflow.Report) workflow.Report {
	return workflow.Report{Key: leancodec.MarkString(at+1, p.Key), Claim: leancodec.MarkString(at+2, p.Claim),
		Role: leancodec.MarkString(at+3, p.Role), Task: leancodec.MarkString(at+4, p.Task),
		Generation: leancodec.MarkInt64(at+5, p.Generation), Serving: leancodec.MarkInt64(at+6, p.Serving),
		Entry: leancodec.MarkInt64(at+7, p.Entry), Commit: leancodec.MarkString(at+8, p.Commit),
		Verdict: leancodec.MarkString(at+9, p.Verdict), Summary: leancodec.MarkString(at+10, p.Summary),
		ReturnTo:    leancodec.MarkInt64(at+11, p.ReturnTo),
		FailedTasks: leancodec.MarkList(at+12, p.FailedTasks, leancodec.MarkString),
		Body:        leancodec.MarkString(at+13, p.Body), Write: workflow.Write(leancodec.MarkString(at+14, string(p.Write))),
		Record: leancodec.MarkString(at+15, p.Record), Version: leancodec.MarkInt64(at+16, p.Version),
		Session: leancodec.MarkString(at+17, p.Session), GitHubUnread: leancodec.MarkBool(at+18, p.GitHubUnread),
		Rating: leancodec.MarkInt64(at+19, p.Rating), Reason: leancodec.MarkString(at+20, p.Reason),
		MustRate: leancodec.MarkBool(at+21, p.MustRate)}
}

func PutEffect(w *leancodec.Writer, e workflow.Effect) {
	w.Int64(int64(e.ID))
	w.String(string(e.Kind))
	PutOwe(w, e.Owe)
	PutNotice(w, e.Notice)
	PutRefusal(w, e.Refuse)
	leancodec.PutOpen(w, e.Open)
	leancodec.PutClose(w, e.Close)
	leancodec.PutMoot(w, e.Moot)
}

func GetEffect(r *leancodec.Reader) workflow.Effect {
	return workflow.Effect{ID: core.EffectID(r.Int64()), Kind: workflow.EffectKind(r.String()), Owe: GetOwe(r),
		Notice: GetNotice(r), Refuse: GetRefusal(r), Open: leancodec.GetOpen(r), Close: leancodec.GetClose(r),
		Moot: leancodec.GetMoot(r)}
}

func MarkEffect(at int64, e workflow.Effect) workflow.Effect {
	return workflow.Effect{ID: core.EffectID(leancodec.MarkInt64(at+1, int64(e.ID))),
		Kind: workflow.EffectKind(leancodec.MarkString(at+2, string(e.Kind))), Owe: MarkOwe(at+3, e.Owe),
		Notice: MarkNotice(at+4, e.Notice), Refuse: MarkRefusal(at+5, e.Refuse),
		Open: leancodec.MarkOpen(at+6, e.Open), Close: leancodec.MarkClose(at+7, e.Close),
		Moot: leancodec.MarkMoot(at+8, e.Moot)}
}

func PutOwe(w *leancodec.Writer, o workflow.Owe) {
	w.String(o.Claim)
	w.String(o.Role)
	w.String(o.Task)
	w.Int64(o.Place)
	w.String(string(o.Phase))
	w.Int64(o.Entry)
	w.Bool(o.MovedBack)
	PutHandoff(w, o.Report)
}

func GetOwe(r *leancodec.Reader) workflow.Owe {
	return workflow.Owe{Claim: r.String(), Role: r.String(), Task: r.String(), Place: r.Int64(),
		Phase: workflow.Phase(r.String()), Entry: r.Int64(), MovedBack: r.Bool(), Report: GetHandoff(r)}
}

func MarkOwe(at int64, o workflow.Owe) workflow.Owe {
	return workflow.Owe{Claim: leancodec.MarkString(at+1, o.Claim), Role: leancodec.MarkString(at+2, o.Role),
		Task: leancodec.MarkString(at+3, o.Task), Place: leancodec.MarkInt64(at+4, o.Place),
		Phase: workflow.Phase(leancodec.MarkString(at+5, string(o.Phase))), Entry: leancodec.MarkInt64(at+6, o.Entry),
		MovedBack: leancodec.MarkBool(at+7, o.MovedBack), Report: MarkHandoff(at+8, o.Report)}
}

func PutHandoff(w *leancodec.Writer, h workflow.Handoff) {
	w.String(h.Word)
	w.Int64(h.Version)
	w.String(h.Role)
	w.String(h.Session)
	w.String(h.Head)
	w.String(h.Verdict)
	w.String(h.Summary)
	w.String(h.Body)
}

func GetHandoff(r *leancodec.Reader) workflow.Handoff {
	return workflow.Handoff{Word: r.String(), Version: r.Int64(), Role: r.String(), Session: r.String(),
		Head: r.String(), Verdict: r.String(), Summary: r.String(), Body: r.String()}
}

func MarkHandoff(at int64, h workflow.Handoff) workflow.Handoff {
	return workflow.Handoff{Word: leancodec.MarkString(at+1, h.Word), Version: leancodec.MarkInt64(at+2, h.Version),
		Role: leancodec.MarkString(at+3, h.Role), Session: leancodec.MarkString(at+4, h.Session),
		Head: leancodec.MarkString(at+5, h.Head), Verdict: leancodec.MarkString(at+6, h.Verdict),
		Summary: leancodec.MarkString(at+7, h.Summary), Body: leancodec.MarkString(at+8, h.Body)}
}

func PutNotice(w *leancodec.Writer, n workflow.Notice) {
	w.String(n.To)
	w.String(n.Kind)
	w.String(n.Task)
	w.Int64(n.Place)
	w.String(n.Why)
	w.String(n.Role)
	w.String(string(n.Phase))
	w.String(n.Summary)
	w.String(n.Verdict)
}

func GetNotice(r *leancodec.Reader) workflow.Notice {
	return workflow.Notice{To: r.String(), Kind: r.String(), Task: r.String(), Place: r.Int64(), Why: r.String(),
		Role: r.String(), Phase: workflow.Phase(r.String()), Summary: r.String(), Verdict: r.String()}
}

func MarkNotice(at int64, n workflow.Notice) workflow.Notice {
	return workflow.Notice{To: leancodec.MarkString(at+1, n.To), Kind: leancodec.MarkString(at+2, n.Kind),
		Task: leancodec.MarkString(at+3, n.Task), Place: leancodec.MarkInt64(at+4, n.Place),
		Why: leancodec.MarkString(at+5, n.Why), Role: leancodec.MarkString(at+6, n.Role),
		Phase: workflow.Phase(leancodec.MarkString(at+7, string(n.Phase))), Summary: leancodec.MarkString(at+8, n.Summary),
		Verdict: leancodec.MarkString(at+9, n.Verdict)}
}

func PutRefusal(w *leancodec.Writer, f workflow.Refusal) {
	w.Int64(f.Status)
	w.String(f.Code)
	w.String(f.Words)
}

func GetRefusal(r *leancodec.Reader) workflow.Refusal {
	return workflow.Refusal{Status: r.Int64(), Code: r.String(), Words: r.String()}
}

func MarkRefusal(at int64, f workflow.Refusal) workflow.Refusal {
	return workflow.Refusal{Status: leancodec.MarkInt64(at+1, f.Status), Code: leancodec.MarkString(at+2, f.Code),
		Words: leancodec.MarkString(at+3, f.Words)}
}
