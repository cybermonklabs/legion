C='packages/envoy/internal/dispatch/api/core/legion_issue.go'; W='packages/envoy/internal/dispatch/legion/whole_read.go'
def one(a,b):
    def f(t):
        assert t.count(a)==1,(a,t.count(a)); return t.replace(a,b)
    return f
EDIT={C:one('BlockedBy: current.Admission.BlockersOf(key), WaitingOn','BlockedBy: nil, WaitingOn'),W:one('fmt.Errorf("record: %w", err)','fmt.Errorf("store: %w", err)')}
