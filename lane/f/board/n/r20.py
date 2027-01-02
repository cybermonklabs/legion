import sys; sys.path.insert(0,'/legion/scratch/tmp/i10462/f/board/n')
from r1 import rd,wr,put
f='packages/envoy/cmd/dispatch/shutdown_test.go'
put(f,'create the project whose board the page asks for','create the project of the issue that the page asks for')
put(f,'"sub": "board", "view": map[string]string{"kind": "legion", "project": "HUB"}}','"sub": "issue", "view": map[string]string{"kind": "legion_issue", "issue": "HUB-1"}}')
put(f,'''	if refusal.Sub != "board" || refusal.Code != "LEGION_NOT_CONFIGURED" {
		t.Fatalf("delivery hub answer = %+v, want LEGION_NOT_CONFIGURED for board", refusal)''','''	if refusal.Sub != "issue" || refusal.Code != "NOT_FOUND" {
		t.Fatalf("delivery hub answer = %+v, want NOT_FOUND for the issue that no project has", refusal)''')
