import sys
d, out = sys.argv[1], sys.argv[2]
s = open(d + "/body-out.md").read()
runs, red = open(d + "/runs.txt").read().strip(), open(d + "/red.txt").read().strip()
assert s.count("@@RUNS@@") == 1 and s.count("@@RED@@") == 1
s = s.replace("@@RUNS@@", runs).replace("@@RED@@", red)
assert "@@" not in s
open(out, "w").write(s)
print(len(s))
