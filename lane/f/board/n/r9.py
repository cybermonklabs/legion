import sys; sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr,put
I='packages/envoy/internal/dispatch/'
put(I+'legion/state_wire_generated.go','}\n\n}\n\ntype WaitDetail','}\n\ntype WaitDetail')
put(I+'api/apitest/delivery_live_diff.go','''
type LiveApplied struct {
	Kind string
	Body map[string]any
}
''','')
