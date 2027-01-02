"""breaks.py <n>: writes edits for tools/ce.py: each break of mutant commit n."""
C='packages/envoy/internal/dispatch/api/core/'; L='packages/envoy/internal/dispatch/legion/'
I=C+'delivery_live_hub_intake.go'; H=C+'delivery_live_hub.go'; W=C+'delivery_live_hub_worker.go'; E=C+'delivery_live_hub_events.go'; R=C+'legion_issue.go'; D=C+'delivery_live_diff.go'
EARLY='	case oldest > 0 && seq < oldest-1:'
SETS={
1:[
 (I,'h.dirtyAllLocked(g, now, deliveryMarkCursorLost)','_ = now'),
 (E,'h.dirtyAllLocked(g, now, deliveryMarkEventsReset)','_ = now'),
 (I,'	if heard.connected {\n		h.dirtyAll(g, deliveryMarkConnected)\n	}','	if heard.connected {\n		h.showsView(g)\n	}'),
 (H,'	viewReadsAtOnce   = 3','	viewReadsAtOnce   = 4'),
 (W,'if sub.awaitsRead || h.joinedUncheckedLocked(g, sub, checked, now) || sub.told == code {','if h.joinedUncheckedLocked(g, sub, checked, now) {'),
 (H,EARLY,'	case oldest > 0 && seq < 0:'),
 (W,'''		if g.ctx.Err() == nil {
			slog.Warn("dispatch: delivery live recompute failed; retrying"''','''		g.stop()
		if g.ctx.Err() == nil {
			slog.Warn("dispatch: delivery live recompute failed; retrying"'''),
 (I,'''		if polls.Sleep(g.ctx, pglisten.RedialBackoff(attempt)) != nil {
			return false
		}''','''		_ = polls
		time.Sleep(pglisten.RedialBackoff(attempt))
		if g.ctx.Err() != nil {
			return false
		}'''),
 (L+'store.go',"is distinct from coalesce(found.value, 'null'::jsonb)\n","is distinct from coalesce(found.value, 'null'::jsonb) and found.value is not null\n"),
 (L+'whole_read.go','		read.failure = ErrNoStateSeq\n','		read.failure, read.observed = ErrNoStateSeq, false\n'),
 (L+'whole_read.go','refused.failure, refused.observed = fmt.Errorf("record: %w", err), false','refused.failure, refused.observed = nil, false'),
 (R,'select newest.read_at, coalesce(owed.ok, newest.ok),','select newest.read_at, newest.ok,'),
 (L+'issue.go',"where newest.project = $1 and newest.value <> 'null'::jsonb","where $1::text <> '' and newest.value <> 'null'::jsonb"),
 (L+'issue.go','return s.inTurn[role] || state == claimWorking','return state == claimWorking'),
 (L+'phase_work.go','if RoleSessionWorks(titles[one.session], one.issue) {','if titles[one.session] != "" {'),
 (R,'	state.Needs = state.BlockedBy\n',''),
 (R,'if state == nil || !ViewerHidesRows(ctx) {','if state == nil || !ViewerHidesRows(ctx) || key != "" {'),
 (R,'if misses && read.failure != nil {','if misses && read.failure != nil && project == "" {'),
 (R,"kind = 'read' or projects <@ $3::text[]","kind <> '' or projects <@ $3::text[]"),
],
2:[
 (E,'if err := json.Unmarshal(payload, &access); err == nil && access.Change == model.AccessVisibilityChanged {','if err := json.Unmarshal(payload, &access); err == nil && access.Change == model.AccessVisibilityChanged && now.IsZero() {'),
 (I,'if everyProject || slices.Contains(projects, view.spec.project) {','if (everyProject || slices.Contains(projects, view.spec.project)) && now.IsZero() {'),
 (I,'func(heard *hubHeard) { heard.changes = true }','func(heard *hubHeard) { heard.changes = false }'),
 ('packages/envoy/internal/dispatch/api/access/live_subscriptions.go','case "timeline", "measures", "pipeline", "legion":','case "timeline", "measures", "pipeline":'),
 ('packages/envoy/cmd/dispatch/startup_late_background.go','''	if !state.runner.allows(jobEventStoreMigrations) {
		return
''','''	if !state.runner.allows(jobEventStoreMigrations) {
		go runEventStore(state.ctx, state.boot.ClickHouse, state.database, state.wakes.eventStore)
		return
'''),
 ('packages/envoy/cmd/dispatch/shutdown.go','joins := startJoins(c, drained, steps)','joins := startJoins(c, drained, steps[:0])'),
 (L+'apply.go','readKindEvents, nil, projects, StateChannel); err != nil','readKindEvents, nil, projects, "dispatch_elsewhere"); err != nil'),
 (L+'store.go','readKindRead, reason, nil, StateChannel); err != nil','readKindRead, reason, nil, "dispatch_elsewhere"); err != nil'),
 ('packages/contracts/fixtures/live/legion_issue_delta.json','"state": {','"phase": {'),
 ('packages/contracts/fixtures/live/legion_issue_snapshot.json','"runs_revision": 7','"runs_rev": 7'),
 ('packages/dispatch/web/src/api/live-socket.ts','code: frame.code,','code: "NOT_FOUND",'),
 ('packages/pi-legion/scripts/skill-scenarios/rebuild-case.ts','refine(({ world }) => world.task !== "catch-up", {','refine(({ world }) => world.task !== "none", {'),
 ('packages/pi-legion/scripts/skill-scenarios/dispatch-capture.ts','[400, DISPATCH_AS_OF_NOT_SERVED],','[401, DISPATCH_AS_OF_NOT_SERVED],'),
],
3:[
 (H,'''func (h *DeliveryHub) holdSubsLocked(g *hubGeneration, view *deliveryView, checked checkedSubs, now time.Time) {
''','''func (h *DeliveryHub) holdSubsLocked(g *hubGeneration, view *deliveryView, checked checkedSubs, now time.Time) {
	if !now.IsZero() {
		return
	}
'''),
 (R,'if carried && !viewer.Reads(answer.Project) {','if carried && !viewer.Reads(answer.Project) && key == "" {'),
 (D,'if held.Fields[name] == value.rev {','if held.Fields[name] == value.rev && name == "" {'),
 (I,'if _, _, err := h.Server.DeliveryChanges.Move(ctx); err != nil {','if err := ctx.Err(); err != nil {'),
 (H,'if reader.Viewer == nil || access.SeesEveryRow(*reader.Viewer) {','if reader.Viewer == nil {'),
 ('packages/envoy/internal/dispatch/api/server.go','		{kind: "hub", work: &s.DeliveryHub.Running},\n',''),
 ('packages/dispatch/web/src/api/applyDelta.ts','return { ...body, ...delta.set };','return { ...delta.set, ...body };'),
],
4:[
 (W,'''	h.markDirtyLocked(g, sub.view, now, deliveryCauseSubscribe)
	return true
''','''	return now.IsZero()
'''),
 (E,'''	if event.Type != "project.access_changed" {
		return
''','''	if event.Type != "project.access_changed" {
		h.dirtyAllLocked(g, now, deliveryMarkEvent)
		return
'''),
 (W,'view.body, view.seq, view.changedAt = &read.body, read.seq, read.changedAt\n','view.body, view.seq, view.changedAt = &read.body, read.seq, read.changedAt\n		view.dirty, view.immediate = false, false\n'),
 (H,'''		g.stop()
		h.generation = nil
		h.inbox.Store(nil)
''','''		h.inbox.Store(g.inbox)
'''),
 (H,'''		h.inbox.Store(nil)
		stop()
		return nil
''','''		go h.intake(g)
'''),
 ('packages/envoy/internal/dispatch/api/documents/reviews.go','''input CreatePlanReviewInput) {
	actor, ok := s.RequireActor(w, r, input.Actor)
''','''input CreatePlanReviewInput) {
	if _, err := core.LoadArtifactRowByID(r.Context(), s.Deps.Store.Pool, r.PathValue("id")); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
'''),
 (H,'spec.key += "\\x00" + string(key) + access.CallerKey(reader)','_, _ = key, access.CallerKey(reader)'),
],
}
def edits(n):
    out={}
    for p,a,b in SETS[n]:
        out.setdefault(p,[]).append((a,b))
    def mk(p,l):
        def f(t):
            for a,b in l:
                assert t.count(a)==1,(p,a[:90],t.count(a)); t=t.replace(a,b)
            return t
        return f
    return {p:mk(p,l) for p,l in out.items()}
