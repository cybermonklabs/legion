"""brk.py <repo> <head> <name>: one scratch commit on head with the named breaks; prints it."""
import os,subprocess,sys,tempfile
repo,head,name=sys.argv[1:]
C='packages/envoy/internal/dispatch/api/core/'
X={
'x1':[('packages/envoy/internal/dispatch/api/access/live_subscriptions.go','case "timeline", "measures", "pipeline", "legion":','case "timeline", "measures", "pipeline":'),
      (C+'delivery_live_hub.go','case !slices.Contains(viewer.Sees, view.spec.project):','case false && !slices.Contains(viewer.Sees, view.spec.project):'),
      (C+'delivery_live_hub.go','	spec.key += "\\x00" + string(key) + access.CallerKey(reader)\n','	_ = key\n'),
      (C+'legion_board.go','return slices.Contains(p.private, project) })','return false && slices.Contains(p.private, project) })')],
'x2':[(C+'delivery_live_hub_worker.go','	if _, read := checked.readers[sub]; read {\n		return false\n	}\n','	if _, read := checked.readers[sub]; read || g != nil {\n		return false\n	}\n'),
      (C+'delivery_live_hub_events.go','if event.Type != "project.access_changed" {','if event.Type != "project.access_changed" || g != nil {'),
      (C+'delivery_live_hub_worker.go',' || sub.told == code {',' {'),
      (C+'delivery_live_diff.go','if held.Fields[name] == value.rev {','if held.Fields[name] == value.rev && name == "" {')],
'x3':[(C+'delivery_live_hub_intake.go','signalled(&heard.states, payload)','signalled(&heard.states, payload+"-NONE")'),
      (C+'delivery_live_hub.go','func (spec deliveryLiveSpec) heldTo(ctx context.Context) context.Context {\n	if spec.reader == nil {','func (spec deliveryLiveSpec) heldTo(ctx context.Context) context.Context {\n	if spec.reader == nil || ctx != nil {'),
      (C+'delivery_live_hub.go','func (h *DeliveryHub) contentPool(spec deliveryLiveSpec) *store.Pool {\n	if spec.reader == nil {','func (h *DeliveryHub) contentPool(spec deliveryLiveSpec) *store.Pool {\n	if spec.reader == nil || h != nil {'),
      (C+'delivery_live_hub_worker.go','		if g.ctx.Err() == nil {\n			slog.Warn("dispatch: delivery live recompute failed; retrying"','		if g.ctx.Err() == nil {\n			g.stop()\n			slog.Warn("dispatch: delivery live recompute failed; retrying"')],
}
env=dict(os.environ)
def g(*a,inp=None): return subprocess.run(['git','-C',repo,*a],input=inp,capture_output=True,check=True,env=env).stdout.decode()
d=tempfile.mkdtemp(); env['GIT_INDEX_FILE']=d+'/index'; g('read-tree',head)
texts={}
for p,a,b in X[name]:
    t=texts.get(p) or g('show',f'{head}:{p}'); assert t.count(a)==1,(p,a,t.count(a)); texts[p]=t.replace(a,b)
for p,t in texts.items():
    r=subprocess.run(['gofmt','-l'],input=t.encode(),capture_output=True); assert not r.stdout and not r.stderr,(p,r)
    g('update-index','--cacheinfo',f"100644,{g('hash-object','-w','--stdin',inp=t.encode()).strip()},{p}")
tree=g('write-tree').strip(); os.remove(d+'/index'); os.rmdir(d)
print(g('commit-tree',tree,'-p',head,'-m',f'scratch: the breaks {name} of the live view\n\nOmp-Session: 01a2c9fb-b466-73d9-a41e-8035ff8c9369\nLegion-Role: implementer').strip())
