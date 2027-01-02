H='packages/envoy/internal/dispatch/api/core/'
def one(a,b):
    def f(t):
        assert t.count(a)==1,a; return t.replace(a,b)
    return f
EDIT={H+'delivery_live_hub.go':one('case !slices.Contains(viewer.Sees, view.spec.project):','case !slices.Contains(viewer.Sees, view.spec.project) && sub.id == "\\x00":'),
H+'delivery_live_hub_worker.go':one('''		if !view.dirty {
			view.dirty, view.firstDirty, view.cause = true, now, cause
		}
		view.lastDirty, view.notBefore = now, now.Add(deliveryLiveRetry)
''','')}
