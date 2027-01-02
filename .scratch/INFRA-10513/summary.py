"""Prints, for each position of the proof, what the log says. Usage: summary.py <log>"""
import re,sys
pos=None
for line in open(sys.argv[1],errors="replace"):
    line=re.sub(r"[\x00-\x08\x0b-\x1f]","",line)
    m=re.match(r"=== RUN\s+\S+/(\S+)",line)
    if m: pos=m.group(1); print("##",pos); continue
    if re.match(r"\s*--- |^(ok|FAIL|panic)",line): print(line.rstrip()[:200]); continue
    m=re.match(r"\s*twobuild\w+\.go:\d+: (.*)",line)
    if m and not re.match("solo template|storetest:",m.group(1)):
        t=m.group(1)
        o=re.search(r"open: (.*)$",t)
        if o: t=t[:o.start()]+"%d rows open, begun: %s"%(len(o.group(1).split(", ")) if o.group(1) else 0, ", ".join(x for x in o.group(1).split(", ") if x.endswith("*")) or "none")
        print("  ",t[:420])
