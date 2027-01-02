import sys,subprocess; sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr,put
C='packages/envoy/internal/dispatch/api/core/'
def main(p): wr(p,subprocess.run(['git','show','c4421d02896a:'+p],capture_output=True,text=True,check=True).stdout)
def cut(p,a,b):
    s=rd(p); assert s.count(a)==1,(p,a,s.count(a)); i=s.index(a); j=s.index(b,i+len(a)); wr(p,s[:i]+s[j:])
f=C+'delivery_live_hub.go'; main(f)
put(f,'''	Visible       []string
''','')
put(f,'''	if refusal == nil && spec.kind == LegionBoardView {
		refusal = spec.seenBy(frame.Visible)
	}
''','')
put(f,'''	change  delivery.ChangeCursor
	waiting map[int64]struct{}
	epoch   int64
''','''	change delivery.ChangeCursor
	epoch  int64
''')
put(f,'''	reading               bool
	heardIssues           map[string]struct{}
''','')
put(f,'''	readingSeq            int64
''','')
put(f,'''	issues, ancestors     map[string]struct{}
''','')
put(f,'''	visible []string
''','')
cut(f,'func (spec *deliveryLiveSpec) seenBy','func (spec *deliveryLiveSpec) forReader')
put(f,'''	if spec.kind == LegionBoardView {
		spec.key, spec.visible = LegionBoardView+"|"+spec.project+"|", nil
		_ = spec.seenBy(viewer.Sees)
	}
''','')
put(f,'''			code, message := apicode.ProjectNotFound, "project not found"
			if view.spec.kind == legionIssueView {
				code, message = apicode.NotFound, "not found"
			}
			if sub.told != code {
				sub.conn.Send(LiveRefusal(sub.id, code, message))
			}
''','''			if sub.told != apicode.NotFound {
				sub.conn.Send(LiveRefusal(sub.id, apicode.NotFound, "not found"))
			}
''')
f=C+'delivery_live_hub_events.go'; main(f)
put(f,'''	switch event.Type {
	case "issue.created", "issue.updated", "issue.closed", "issue.claimed", "issue.released":
		if event.IssueKey != nil {
			h.dirtyIssueLocked(g, *event.IssueKey, now)
		}
	case "project.access_changed":
		var access model.ProjectAccessEventPayload
		payload, _ := event.Payload.(json.RawMessage)
		if err := json.Unmarshal(payload, &access); err == nil && access.Change == model.AccessVisibilityChanged {
			h.dirtyLegionProjectLocked(g, access.Project, now, deliveryMarkEvent)
			h.dirtyBoardsShowingLocked(g, access.Project, now)
		}
	}
}
''','''	if event.Type != "project.access_changed" {
		return
	}
	var access model.ProjectAccessEventPayload
	payload, _ := event.Payload.(json.RawMessage)
	if err := json.Unmarshal(payload, &access); err == nil && access.Change == model.AccessVisibilityChanged {
		h.dirtyLegionProjectLocked(g, access.Project, now, deliveryMarkEvent)
	}
}
''')
s=rd(f); wr(f,s[:s.index('\nfunc (h *DeliveryHub) dirtyIssueLocked')])
put(f,"select id, created_at, type, issue_key, case when","select id, created_at, type, case when")
put(f,"&event.Type, &event.IssueKey, &payload","&event.Type, &payload")
f=C+'delivery_live_hub_intake.go'; main(f)
put(f,'''	_, refused, err := h.Server.DeliveryChanges.Move(ctx)
	if err != nil {
		return err
	}
	var waiting []delivery.WaitingChange
	if refused {
		if waiting, err = delivery.WaitingChanges(ctx, pool); err != nil {
			return err
		}
	}
	h.markWaiting(g, waiting)
''','''	if _, _, err := h.Server.DeliveryChanges.Move(ctx); err != nil {
		return err
	}
''')
put(f,'''		now := h.Clock.Now()
		h.mu.Lock()
		h.markChangesLocked(g, changes, now)
''','''		h.mu.Lock()
''')
cut(f,'func (h *DeliveryHub) markChangesLocked','func (h *DeliveryHub) markDirtyLocked')
s=rd(f); wr(f,s[:s.index('\nfunc (view *deliveryView) touchedBy')])
f=C+'delivery_live_hub_view.go'; main(f)
put(f,'view.kind must be legion or legion_issue','view.kind must be legion_issue')
put(f,'	"strings"\n','')
cut(f,'func parseLegionLiveView','func parseLegionIssueLiveView')
f=C+'delivery_live_hub_worker.go'; main(f)
put(f,'''	seq               int64
	changedAt         *time.Time
	body              deliveryLiveEncoded
	issues, ancestors map[string]struct{}
	times             deliveryRecomputeTimes
	marks             map[string]int
''','''	seq       int64
	changedAt *time.Time
	body      deliveryLiveEncoded
	times     deliveryRecomputeTimes
	marks     map[string]int
''')
put(f,'	view.computing, view.readingSeq = false, 0\n','	view.computing = false\n')
put(f,'		view.issues, view.ancestors = read.issues, read.ancestors\n','')
put(f,'	h.recheckHeardLocked(g, view, now)\n','')
put(f,'	view.readingSeq, view.reading = read.seq, true\n','')
put(f,'	now := h.Clock.Now()\n	started = time.Now()\n	body, err := spec.classes().read(h, ctx, spec, now, &read)\n	read.times.read += time.Since(started) - read.times.compute\n','	started = time.Now()\n	body, err := spec.classes().read(h, ctx, spec)\n	read.times.read += time.Since(started)\n')
cut(f,'func (h *DeliveryHub) readLegionBoardView','func (h *DeliveryHub) readLegionIssueView')
put(f,'readLegionIssueView(ctx context.Context, spec deliveryLiveSpec, now time.Time, read *deliveryViewRead) (any, error) {','readLegionIssueView(ctx context.Context, spec deliveryLiveSpec) (any, error) {')
put(f,'''	read, compute, encode, revision, diff time.Duration
	board                                 legionBoardReadTimes
''','''	read, encode, revision, diff time.Duration
''')
put(f,'''	board := times.board
	other := times.read - board.cards - board.priority - board.telemetry
''','')
put(f,' compute_ms=%.1f',''); put(f,' read_cards_ms=%.1f read_priority_ms=%.1f read_telemetry_ms=%.1f read_wait_ms=%.1f read_other_ms=%.1f','')
put(f,'''ms(times.read), ms(times.compute), ms''','''ms(times.read), ms''')
put(f,'''		ms(board.cards), ms(board.priority), ms(board.telemetry), ms(board.wait), ms(other),
''','')
f=C+'live_frames.go'; main(f)
put(f,'''	switch {
	case errors.Is(err, legion.ErrNoSettings):
		return apicode.LegionNotConfigured, LegionNotConfigured(ApiV2), true
	case errors.As(err, &answered):
		return answered.Code, answered.Message, true
	}
''','''	if errors.As(err, &answered) {
		return answered.Code, answered.Message, true
	}
''')
