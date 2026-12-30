"""targets.py <run's log> <file of labels>...: each label with its result and seconds, and what is missing or failed."""
import re, sys
text = open(sys.argv[1], errors="replace").read()
want = [l.strip() for f in sys.argv[2:] for l in open(f) if l.strip()]
got = {}
for m in re.finditer(r"^(//\S+)\s+(\(cached\) )?(PASSED|FAILED TO BUILD|FAILED|TIMEOUT|NO STATUS|FLAKY)(?: in ([\d.]+)s|.*? in ([\d.]+)s)?", text, re.M):
    got[m[1]] = (m[3], float(m[4] or m[5] or 0))
bad = [(l, got.get(l, ("no result", 0))) for l in want if got.get(l, ("",))[0] != "PASSED"]
print(f"{len(want)} labels, {len(want) - len(bad)} passed")
for l, (r, s) in bad:
    print("NOT PASSED", l, r, s)
for l, (r, s) in sorted(((l, got[l]) for l in want if l in got), key=lambda x: -x[1][1])[:14]:
    print(f"{s:6.1f} s  {r}  {l}")
if "-a" in sys.argv: pass
open("/legion/scratch/tmp/p5work/targets.tsv", "w").write("".join(f"{l}\t{got[l][0]}\t{got[l][1]}\n" for l in want if l in got))
