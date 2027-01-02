import re,sys
p=None
for l in sys.stdin.buffer:
    l=l.decode("utf-8","replace")
    if l.startswith("diff --git"): p=l.split(" b/")[-1].strip()
    elif l[:1]=="+" and not l.startswith("+++") and re.search(r"RetiredDecisions|GATED_STEPS|[gG]atedStepsWithout|'decisions'|\"decisions\"|record\.Decisions|gateStoredSteps|check-narrowings|contract-read-side|design-gate-rows",l) and not re.search(r"\.changes/|CHANGELOG",p): print(p.replace("packages/",""),"|",l[1:170].strip())
