import re,sys
want={"reviewer/record.go":None,"inboxsql/gates.go":None,"dispatch-api-documents.ts":None,"src/legion-api.ts":None,"20270101052003_artifacts_decisions_role_cleared.up.sql":None,"projects/project_gated_steps_test.go":None,"issue_design_gate_publish_test.go":None}
path=None;n=0;show=False
for l in open(sys.argv[1],encoding="utf-8",errors="replace"):
    l=l.rstrip("\n")
    if l.startswith("diff --git"): path=l.split(" b/")[-1]; show=any(path.endswith(w) for w in want); continue
    if not show: continue
    if l.startswith("+++"): print("=====",path); continue
    if l.startswith("---") or l.startswith("index") or l.startswith("new file"): continue
    m=re.match(r"@@ -\d+(?:,\d+)? \+(\d+)",l)
    if m: n=int(m.group(1)); print("  ..."); continue
    if l.startswith("-"): print("     -",l[1:150]); continue
    print("%5d%s %s"%(n,l[:1],l[1:190])); n+=1
