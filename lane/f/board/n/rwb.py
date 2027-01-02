def one(*ab):
    def f(t):
        for a,b in ab:
            assert t.count(a)==1,a; t=t.replace(a,b)
        return t
    return f
EDIT={'packages/envoy/internal/dispatch/api/core/delivery_live_hub.go':one(
('case !slices.Contains(viewer.Sees, view.spec.project):','case !slices.Contains(viewer.Sees, view.spec.project) && sub.id == "\\x00":'),
('func (h *DeliveryHub) contentPool(spec deliveryLiveSpec) *store.Pool {\n\tif spec.reader == nil {','func (h *DeliveryHub) contentPool(spec deliveryLiveSpec) *store.Pool {\n\tif spec.reader == nil || h != nil {'))}
